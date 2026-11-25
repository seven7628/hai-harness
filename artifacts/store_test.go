package artifacts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// newStore 打开一个隔离的版本库（关掉后台 GC：GC 会删版本目录，会让"读"类用例
// 变成"和后台抢时序"的测试）。
func newStore(t *testing.T, opts ...Option) *Store {
	t.Helper()
	root := filepath.Join(t.TempDir(), ".artifacts")
	all := append([]Option{WithGCInterval(0)}, opts...)
	s, err := Open(root, all...)
	if err != nil {
		t.Fatalf("Open(%s): %v", root, err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// crashStore 模拟"进程被杀"：停后台、关句柄，但**不**写快照、不清 journal。
//
// 为什么必须能模拟：`Close` 会压缩（index.json 全量 + journal 清空），如果所有
// 回放用例都先 Close 再重开，测的就只是"快照能读"，journal 回放一行都没跑过。
func crashStore(t *testing.T, s *Store) {
	t.Helper()
	s.bgCancel()
	s.bgWG.Wait()
	s.jmu.Lock()
	if s.journal != nil {
		_ = s.journal.Sync()
		_ = s.journal.Close()
		s.journal = nil
	}
	s.jmu.Unlock()
}

// waitAudit 等启动对账的后台段跑完。Open 只同步修"本次回放触碰到的"那批产物，
// 其余由后台审计修（§20.6 指标 1：全量同步对账在 1 万产物上要 2.8s，超门槛）。
func waitAudit(t *testing.T, s *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.WaitAudit(ctx); err != nil {
		t.Fatalf("等待启动对账: %v", err)
	}
}

// logSink 可并发使用的日志落地（给 WithLogger 用）。
//
// 为什么必须同步：Open 返回之后，启动对账的后台段（auditLoop）仍然在 logf，而测试
// 也会读它。裸的 `var logs []string` + `append` 在 -race 下就是真实数据竞争
// （append 换掉底层数组时，读者会读到旧数组）。P1 把逐产物对账挪进后台之后，这类
// 竞争从"几乎不触发"变成了"必然触发"，所以统一用它。
type logSink struct {
	mu   sync.Mutex
	msgs []string
}

func (l *logSink) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, fmt.Sprintf(format, args...))
}

func (l *logSink) has(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range l.msgs {
		if strings.Contains(m, sub) {
			return true
		}
	}
	return false
}

func (l *logSink) all() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.msgs...)
}

func publish(t *testing.T, s *Store, wsKey, entry string, files map[string]string, opts ...func(*PublishRequest)) (Artifact, ArtifactVersion) {
	t.Helper()
	req := PublishRequest{WSKey: wsKey, Entry: entry, Files: map[string][]byte{}}
	for p, c := range files {
		req.Files[p] = []byte(c)
	}
	for _, o := range opts {
		o(&req)
	}
	a, v, err := s.Publish(req)
	if err != nil {
		t.Fatalf("Publish(%s/%s): %v", wsKey, entry, err)
	}
	return a, v
}

// ——————————————————————————— 哈希 ———————————————————————————

// 版本哈希必须**顺序无关**（§5.5）：map 遍历顺序随机，若不排序，同内容会产出不同
// 哈希 → publish 幂等短路失效 → 每次发布都多一个"什么都没改"的版本。
func TestVersionIDIsOrderIndependent(t *testing.T) {
	a := map[string]string{"a.html": "h1", "css/site.css": "h2", "img/logo.svg": "h3"}
	b := map[string]string{"img/logo.svg": "h3", "a.html": "h1", "css/site.css": "h2"}
	if VersionID(a) == "" || VersionID(a) != VersionID(b) {
		t.Fatalf("同内容不同遍历顺序得到的版本哈希不同: %s vs %s", VersionID(a), VersionID(b))
	}
	// 单文件变动必须改变哈希（否则"改了内容"会被当成"没改"）。
	c := map[string]string{"a.html": "h1", "css/site.css": "h2-CHANGED", "img/logo.svg": "h3"}
	if VersionID(a) == VersionID(c) {
		t.Fatal("单文件变动没有改变版本哈希")
	}
	// 文件名与内容必须都参与摘要：path/hash 换个位置不能撞。
	d := map[string]string{"a.html": "h2", "css/site.css": "h1", "img/logo.svg": "h3"}
	if VersionID(a) == VersionID(d) {
		t.Fatal("哈希对调后版本哈希未变（path 与 hash 没有分别参与摘要）")
	}
}

// ArtifactID 由 (wsKey, entry) 派生：同输入同 id，任一不同即不同 id（§22 R1）。
func TestArtifactIDDerivesFromWSKeyAndEntry(t *testing.T) {
	if NewArtifactID("ws-a", "artifacts/x/index.html") != NewArtifactID("ws-a", "artifacts/x/index.html") {
		t.Fatal("同 (wsKey,entry) 的 ArtifactID 不稳定")
	}
	if NewArtifactID("ws-a", "artifacts/x/index.html") == NewArtifactID("ws-b", "artifacts/x/index.html") {
		t.Fatal("不同工作区的同名产物拿到了同一个 id（R1 会串读）")
	}
	if NewArtifactID("ws-a", "artifacts/x/index.html") == NewArtifactID("ws-a", "artifacts/y/index.html") {
		t.Fatal("不同入口拿到了同一个 id")
	}
	id := NewArtifactID("ws-a", "artifacts/x/index.html")
	if !strings.HasPrefix(string(id), "art_") || len(id) != len("art_")+8 {
		t.Fatalf("ArtifactID 形如 art_<8hex>，实际 %q", id)
	}
}

// 全局坐标系（GLOBAL_ARTIFACTS_MIGRATION_2026-11-24 §2）：id 只由 entry 派生，
// **与工作区无关**；同一个 entry 在所有工作区/窗口里是同一个产物。
func TestNewArtifactIDForEntry(t *testing.T) {
	entry := "landing/index.html"
	id := NewArtifactIDForEntry(entry)
	if !strings.HasPrefix(string(id), "art_") || len(id) != len("art_")+8 {
		t.Fatalf("全局 ArtifactID 形如 art_<8hex>，实际 %q", id)
	}
	// 归一化后同一个坐标必须同一个 id（`.//`、尾随空格都是"看起来没变"的写法差异）。
	for _, same := range []string{"landing/./index.html", "landing//index.html", " landing/index.html ", `landing\index.html`} {
		if got := NewArtifactIDForEntry(same); got != id {
			t.Fatalf("NewArtifactIDForEntry(%q) = %q，应与 %q 的 %q 相同", same, got, entry, id)
		}
	}
	if NewArtifactIDForEntry("landing/main.html") == id {
		t.Fatal("不同 entry 拿到了同一个全局 id")
	}
	// 它必须与旧派生**不同**：否则一个 entry 上两份坐标系的记录会互相当成对方。
	if NewArtifactIDForEntry(entry) == NewArtifactID("ws-a", entry) {
		t.Fatal("全局派生与工作区派生撞了（坐标系必须是两套键）")
	}
}

// ——————————————————— 全局坐标系（Phase 1，§2） ———————————————————

// globalScope 把一次测试发布标成全局坐标系（id 只由 entry 派生）。
func globalScope(req *PublishRequest) { req.Scope = ScopeGlobal }

// 同一个 entry 从两个工作区发布：同一个 id、来源工作区保留第一位发布者、版本递增。
func TestGlobalScopeSharesIDAcrossWorkspaces(t *testing.T) {
	s := newStore(t)
	entry := "landing/index.html"
	aA, vA := publish(t, s, "ws-a", entry, map[string]string{entry: "<h1>A</h1>"}, globalScope)
	if aA.ID != NewArtifactIDForEntry(entry) {
		t.Fatalf("ScopeGlobal 的 id 应由 entry 派生: got %q want %q", aA.ID, NewArtifactIDForEntry(entry))
	}
	if aA.WSKey != "ws-a" || vA.Version != 1 {
		t.Fatalf("首次全局发布: ws=%q v=%d want ws-a v1", aA.WSKey, vA.Version)
	}
	// 第二个工作区发同一个 entry：同一个产物、新版本、来源不覆盖（§2）。
	aB, vB := publish(t, s, "ws-b", entry, map[string]string{entry: "<h1>B</h1>"}, globalScope)
	if aB.ID != aA.ID {
		t.Fatalf("跨工作区发布同一个 entry 得到了不同 id: %q vs %q", aB.ID, aA.ID)
	}
	if vB.Version != 2 || aB.Latest != 2 {
		t.Fatalf("跨工作区发布应落在同一个产物的新版本上: v=%d latest=%d", vB.Version, aB.Latest)
	}
	if aB.WSKey != "ws-a" {
		t.Fatalf("来源工作区应保留第一位的发布者，实际 %q", aB.WSKey)
	}
	// 旧坐标系逐字不变：同 entry 不同 wsKey → 不同 id（Phase 1 不切换任何调用点）。
	wA, _ := publish(t, s, "ws-a", "legacy/index.html", map[string]string{"legacy/index.html": "x"})
	if wA.ID != NewArtifactID("ws-a", "legacy/index.html") {
		t.Fatalf("ScopeWorkspace（零值）的 id 必须还是旧的派生: %q", wA.ID)
	}
	wB, _ := publish(t, s, "ws-b", "legacy/index.html", map[string]string{"legacy/index.html": "x"})
	if wB.ID == wA.ID {
		t.Fatal("旧坐标系里两个工作区的同名产物共用了 id（wsKey 隔离被破坏）")
	}
}

// ListAll 跨来源工作区；List(wsKey) 保留为"按来源工作区筛选"（§3）。
func TestListAllSpansWorkspaces(t *testing.T) {
	s := newStore(t)
	aA, _ := publish(t, s, "ws-a", "landing/index.html", map[string]string{"landing/index.html": "<h1/>"}, globalScope)
	aB, _ := publish(t, s, "ws-b", "notes/index.md", map[string]string{"notes/index.md": "# n"})

	all, err := s.ListAll()
	if err != nil {
		t.Fatalf("ListAll: %v", err)
	}
	ids := map[ArtifactID]bool{}
	for _, a := range all {
		ids[a.ID] = true
	}
	if len(all) != 2 || !ids[aA.ID] || !ids[aB.ID] {
		t.Fatalf("ListAll 应跨工作区列出两条，实际 %+v", all)
	}
	// 排序口径与 List 一致：updated desc、id asc。
	for i := 1; i < len(all); i++ {
		if all[i-1].UpdatedAt.Before(all[i].UpdatedAt) {
			t.Fatalf("ListAll 未按 updated desc 排序: %v", all)
		}
		if all[i-1].UpdatedAt.Equal(all[i].UpdatedAt) && all[i-1].ID > all[i].ID {
			t.Fatalf("ListAll 同时间戳未按 id asc 排序: %v", all)
		}
	}
	// 旧 List 仍按**来源**过滤：全局产物只出现在第一位发布者的桶里（§3 的已知口径）。
	listA, err := s.List("ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(listA) != 1 || listA[0].ID != aA.ID {
		t.Fatalf("List(ws-a) 应只有来源是 ws-a 的那条，实际 %+v", listA)
	}
	listB, err := s.List("ws-b")
	if err != nil {
		t.Fatal(err)
	}
	if len(listB) != 1 || listB[0].ID != aB.ID {
		t.Fatalf("List(ws-b) 应只有来源是 ws-b 的那条，实际 %+v", listB)
	}
	// 从 ws-b 再发 ws-a 的全局产物：来源不覆盖，桶也不变。
	publish(t, s, "ws-b", "landing/index.html", map[string]string{"landing/index.html": "<h1>2</h1>"}, globalScope)
	if got, err := s.List("ws-b"); err != nil || len(got) != 1 || got[0].ID != aB.ID {
		t.Fatalf("跨工作区发布会污染来源分桶: %+v (err %v)", got, err)
	}
}

// LookupEntry：全局 entry 反查，热路径靠 L1、冷启动靠 L2 分片，删除后必须消失。
func TestLookupEntryAcrossColdStart(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("Open(%s): %v", root, err)
	}
	t.Cleanup(func() { _ = s.Close() })

	entry := "landing/index.html"
	a, _ := publish(t, s, "ws-a", entry, map[string]string{entry: "<h1/>"}, globalScope)
	if id, ok := s.LookupEntry(entry); !ok || id != a.ID {
		t.Fatalf("L1 LookupEntry = %q,%v want %q", id, ok, a.ID)
	}
	if _, ok := s.LookupEntry("landing/missing.html"); ok {
		t.Fatal("不存在的 entry 不应命中")
	}
	// 归一化后同一坐标：调用方多写一层 `./` 不该查不到。
	if id, ok := s.LookupEntry("./landing/index.html"); !ok || id != a.ID {
		t.Fatalf("LookupEntry 应归一化 entry: %q,%v want %q", id, ok, a.ID)
	}

	// 冷路径：清掉 L1 的 byEntry，只剩 L2 分片（模拟"另一实例刚 publish"）。
	s.mu.Lock()
	s.byEntry = map[string]ArtifactID{}
	s.mu.Unlock()
	if id, ok := s.LookupEntry(entry); !ok || id != a.ID {
		t.Fatalf("L2 分片 LookupEntry = %q,%v want %q", id, ok, a.ID)
	}

	// 冷启动（新建实例）：index.json + journal 回放后照样命中（byEntry 必须被 load 维护）。
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("重新 Open: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if id, ok := reopened.LookupEntry(entry); !ok || id != a.ID {
		t.Fatalf("冷启动 LookupEntry = %q,%v want %q", id, ok, a.ID)
	}
	// 旧入口在同一个实例上不受影响（两套坐标并存）。
	if id, ok3 := reopened.LookupPath("ws-a", entry); !ok3 || id != a.ID {
		t.Fatalf("LookupPath 仍应可用: %q,%v want %q", id, ok3, a.ID)
	}
	// 删除后 L1 与 L2 都要失效，否则管理页会点开一个已经不存在的产物。
	if err := reopened.Delete(a.ID, false, nil); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := reopened.LookupEntry(entry); ok {
		t.Fatal("删除后 LookupEntry 仍命中")
	}
}

// 分片文件被写成 `null`（合法 JSON → nil map）时不能让下一次 publish 崩掉进程：
// 分片是磁盘上的派生数据，用户/脚本改坏它是可预期的。
func TestNullShardDoesNotPanicOnPublish(t *testing.T) {
	s := newStore(t)
	entry := "landing/index.html"
	// 两套分片都写成 null：旧坐标系的 bypath + 全局的 byentry。
	publish(t, s, "ws-a", entry, map[string]string{entry: "<h1>1</h1>"}, globalScope)
	for _, p := range []string{
		s.shardPath("ws-a", entry),
		s.entryShardPath(entry),
	} {
		if err := os.WriteFile(p, []byte("null"), 0o600); err != nil {
			t.Fatalf("写坏分片 %s: %v", p, err)
		}
	}
	// 不 panic 且确实写回了：两套分片都能再读出一个键。
	publish(t, s, "ws-a", entry, map[string]string{entry: "<h1>2</h1>"}, globalScope)
	if shard, err := s.readShard("ws-a", entry); err != nil || len(shard) != 1 {
		t.Fatalf("bypath 分片没被重写: %v %v", shard, err)
	}
	if shard, err := s.readEntryShard(entry); err != nil || len(shard) != 1 {
		t.Fatalf("byentry 分片没被重写: %v %v", shard, err)
	}
}

// 全局 entry 分片只由全局发布写：ScopeWorkspace 的发布不新增任何文件（Phase 1 的
// 加性保证），因此另一个实例的 LookupEntry 冷路径看不到旧坐标系的产物。
func TestLookupEntrySkipsWorkspaceScopeColdPath(t *testing.T) {
	s := newStore(t)
	entry := "legacy/index.html"
	a, _ := publish(t, s, "ws-a", entry, map[string]string{entry: "x"}) // 不带 Scope
	s.mu.Lock()
	s.byEntry = map[string]ArtifactID{}
	s.mu.Unlock()
	if id, ok := s.LookupEntry(entry); ok {
		t.Fatalf("旧坐标系的产物不该出现在全局 entry 分片里，实际命中 %q（%q）", id, a.ID)
	}
}

// 启动对账（reconcile）从磁盘收编的产物也必须进 byEntry：索引丢了靠 meta.json 收编，
// 这条路径不经过 publish —— 漏一处维护就是"重启后按路径找不到产物"。
func TestLookupEntryAfterReconcileAdoption(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("Open(%s): %v", root, err)
	}
	entry := "landing/index.html"
	a, _ := publish(t, s, "ws-a", entry, map[string]string{entry: "<h1/>"}, globalScope)
	// 模拟"索引丢了、磁盘还在"：不写快照就关，再把 index / journal / L2 分片都删掉。
	crashStore(t, s)
	for _, p := range []string{filepath.Join(root, indexFile), filepath.Join(root, journalFile), filepath.Join(root, byEntryDir)} {
		if err := os.RemoveAll(p); err != nil {
			t.Fatalf("删 %s: %v", p, err)
		}
	}
	reopened, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("重新 Open: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	waitAudit(t, reopened)

	// 只剩 <id>/meta.json：L1 与 L2 都空，必须是由 reconcile 收编后建起来的索引。
	reopened.mu.RLock()
	got, ok := reopened.byEntry[entry]
	reopened.mu.RUnlock()
	if !ok || got != a.ID {
		t.Fatalf("收编后 byEntry[%q] = %q,%v want %q", entry, got, ok, a.ID)
	}
	if id, ok := reopened.LookupEntry(entry); !ok || id != a.ID {
		t.Fatalf("收编后 LookupEntry = %q,%v want %q", id, ok, a.ID)
	}
}

// ——————————————————————————— 隔离与去重 ———————————————————————————

// wsKey 隔离：两个工作区里同名同内容的两份产物必须**互不可见**（§20.1「wsKey 隔离」）。
func TestWSKeyIsolation(t *testing.T) {
	s := newStore(t)
	files := map[string]string{"artifacts/landing/index.html": "<h1>hi</h1>"}
	aA, _ := publish(t, s, "ws-a", "artifacts/landing/index.html", files)
	aB, _ := publish(t, s, "ws-b", "artifacts/landing/index.html", files)
	if aA.ID == aB.ID {
		t.Fatal("两个工作区的同名产物共用了同一个 id")
	}
	listA, err := s.List("ws-a")
	if err != nil {
		t.Fatal(err)
	}
	if len(listA) != 1 || listA[0].ID != aA.ID {
		t.Fatalf("ws-a 的列表串进了别的工作区: %+v", listA)
	}
	if _, err := s.Get(aB.ID); err != nil {
		t.Fatalf("ws-b 的产物应当可 Get: %v", err)
	}
	// 反向索引同样必须按 wsKey 分片/分键。
	if id, ok := s.LookupPath("ws-a", "artifacts/landing/index.html"); !ok || id != aA.ID {
		t.Fatalf("LookupPath(ws-a) = %q,%v want %q", id, ok, aA.ID)
	}
	if id, ok := s.LookupPath("ws-b", "artifacts/landing/index.html"); !ok || id != aB.ID {
		t.Fatalf("LookupPath(ws-b) = %q,%v want %q", id, ok, aB.ID)
	}
	// 冷路径（L2 分片）也不能串：清掉产物目录后仅靠分片读。
	s.mu.Lock()
	s.byPath = map[string]ArtifactID{}
	s.mu.Unlock()
	if id, ok := s.LookupPath("ws-b", "artifacts/landing/index.html"); !ok || id != aB.ID {
		t.Fatalf("L2 分片串工作区: %q,%v want %q", id, ok, aB.ID)
	}
}

// blob 去重：两份产物里的同一个文件只能有一个 blob 文件（内容寻址的意义）。
func TestBlobDedupe(t *testing.T) {
	s := newStore(t)
	shared := "<html>same bytes</html>"
	publish(t, s, "ws", "artifacts/a/index.html", map[string]string{"artifacts/a/index.html": shared})
	publish(t, s, "ws", "artifacts/b/index.html", map[string]string{"artifacts/b/index.html": shared})
	if n := countBlobs(t, s.root); n != 1 {
		t.Fatalf("同内容产生了 %d 个 blob 文件，want 1", n)
	}
}

// 写放大：publish 一次（50 文件、其中 1 个改动）新增**常规文件** ≤3（§20.6 指标 2）。
//
// 只数"新出现的路径"：journal 是 append、meta/index 分片是覆盖写，它们不改文件数。
func TestPublishWriteAmplification(t *testing.T) {
	s := newStore(t)
	files := map[string]string{}
	for i := 0; i < 50; i++ {
		files[filepath.ToSlash(filepath.Join("artifacts/site", "f", string(rune('a'+i%26))+string(rune('0'+i/26))+".html"))] = strings.Repeat("x", 100+i)
	}
	entry := "artifacts/site/f/a0.html"
	if _, ok := files[entry]; !ok {
		entry = "artifacts/site/f/b0.html"
	}
	publish(t, s, "ws", entry, files)
	before := listRegularFiles(t, s.root)
	// 只改一个文件的内容 → 期望：新 blob + 新 manifest。
	files[entry] = "changed content"
	publish(t, s, "ws", entry, files)
	after := listRegularFiles(t, s.root)
	created := 0
	for p := range after {
		if _, ok := before[p]; !ok {
			created++
		}
	}
	if created > 3 {
		t.Fatalf("单次 publish 新增了 %d 个文件（门槛 ≤3）: %v", created, diffKeys(before, after))
	}
	if created == 0 {
		t.Fatal("publish 没有落任何新文件（写路径没跑？）")
	}
}

// ——————————————————————————— 幂等 ———————————————————————————

// 内容没变时 publish 必须**幂等短路**：不新建版本目录、不多写 journal 行。
func TestPublishIsIdempotent(t *testing.T) {
	s := newStore(t)
	files := map[string]string{"artifacts/x/index.html": "<h1>1</h1>", "artifacts/x/app.js": "console.log(1)"}
	a1, v1 := publish(t, s, "ws", "artifacts/x/index.html", files)
	a2, v2 := publish(t, s, "ws", "artifacts/x/index.html", files)
	if a1.Latest != 1 || a2.Latest != 1 {
		t.Fatalf("重复发布产生了新版本: %d → %d", a1.Latest, a2.Latest)
	}
	if v1.VersionID != v2.VersionID {
		t.Fatalf("同内容版本哈希不同: %s vs %s", v1.VersionID, v2.VersionID)
	}
	if n := len(s.versionsOnDisk(a1.ID)); n != 1 {
		t.Fatalf("磁盘上有 %d 个版本目录，want 1", n)
	}
}

// Publish 的"meta.json 优先"闸门：崩溃停在"meta 已落、journal 行没落"时 L1 会落后于
// 磁盘，此时若照 L1 的 Latest 算下一个版本号，writeManifest（rename）会**覆盖**已经
// 提交的 v(N+1)/manifest.json —— 静默丢一个版本。
//
// 这个闸门是 P1 从启动对账搬到写路径的（Open 不再逐产物读 meta，见 store.go 的
// reconcile 注释），所以必须有自己的回归用例：把 L1 打回旧值，看下一次 publish 是否
// 还落在旧版本号上。
func TestPublishDoesNotClobberCommittedVersion(t *testing.T) {
	s := newStore(t)
	files := map[string]string{"artifacts/x/index.html": "v1"}
	a1, v1 := publish(t, s, "ws", "artifacts/x/index.html", files)
	files["artifacts/x/index.html"] = "v2"
	_, v2 := publish(t, s, "ws", "artifacts/x/index.html", files)
	if v2.Version != 2 {
		t.Fatalf("第二次发布 = v%d, want v2", v2.Version)
	}

	// 模拟回放后的落后面：L1 只剩 v1 那一刻的记录（meta.json 仍然写着 Latest=2）。
	s.mu.Lock()
	stale := a1
	stale.Latest = 1
	s.byID[a1.ID] = &stale
	s.mu.Unlock()
	if got, err := s.Get(a1.ID); err != nil || got.Latest != 1 {
		t.Fatalf("用例前提被破坏：L1 latest = %d err=%v", got.Latest, err)
	}

	files["artifacts/x/index.html"] = "v3"
	a3, v3 := publish(t, s, "ws", "artifacts/x/index.html", files)
	if v3.Version != 3 {
		t.Fatalf("新版本落在 v%d（Publish 用了落后的 L1 Latest，会覆盖 v2 的 manifest）", v3.Version)
	}
	if a3.Latest != 3 {
		t.Fatalf("latest = %d, want 3", a3.Latest)
	}
	// v2 的清单必须还是 v2：版本目录一旦提交就不再改写。
	mv, err := s.readManifest(a1.ID, 2)
	if err != nil {
		t.Fatalf("v2 manifest: %v", err)
	}
	if mv.VersionID != v2.VersionID {
		t.Fatalf("v2 的 manifest 被覆盖了: %s → %s", v2.VersionID, mv.VersionID)
	}
	if b, err := s.ReadVersionFile(a1.ID, 2, "artifacts/x/index.html"); err != nil || string(b) != "v2" {
		t.Fatalf("v2 的内容被改写了: %q %v", b, err)
	}
	if b, err := s.ReadVersionFile(a1.ID, 1, "artifacts/x/index.html"); err != nil || string(b) != "v1" {
		t.Fatalf("v1 的内容变了（%s）: %q %v", v1.VersionID, b, err)
	}
}

// ——————————————————————————— journal 回放 ———————————————————————————

// journal 回放：崩溃（无快照、无 Close）后重开，产物必须都在；末尾撕裂的半条记录
// 必须被丢弃并修复（§5.7 失败回滚表最后一行）。
func TestJournalReplayDropsTornTail(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	first, _ := publish(t, s, "ws", "artifacts/a/index.html", map[string]string{"artifacts/a/index.html": "A"})
	second, _ := publish(t, s, "ws", "artifacts/b/index.html", map[string]string{"artifacts/b/index.html": "B"})
	// 第三个产物只补一条 journal 记录（模拟"journal 写完、L1 更新前崩溃"）。
	third := Artifact{
		ID: NewArtifactID("ws", "artifacts/c/index.html"), WSKey: "ws", Title: "c",
		Entry: "artifacts/c/index.html", Type: TypeHTML, Latest: 1, FileCount: 1,
		DeclaredBy: DeclaredByTool, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	rec, err := json.Marshal(journalRecord{Op: opPut, ID: third.ID, Artifact: &third, TS: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	crashStore(t, s)

	jp := filepath.Join(root, journalFile)
	f, err := os.OpenFile(jp, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(append(rec, '\n')); err != nil {
		t.Fatal(err)
	}
	// 撕裂：一行合法 JSON 的前半截，且没有行尾换行。
	if _, err := f.WriteString(`{"op":"put","id":"art_dead`); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := os.Stat(filepath.Join(root, indexFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("用例前提被破坏：崩溃前不该有快照（%v）", err)
	}

	sink := &logSink{}
	re, err := Open(root, WithGCInterval(0), WithLogger(sink.logf))
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	for _, want := range []ArtifactID{first.ID, second.ID, third.ID} {
		if _, err := re.Get(want); err != nil {
			t.Fatalf("回放丢了产物 %s: %v", want, err)
		}
	}
	// 残行修复在 Open 内同步完成（同步段），这里读日志不必等后台段。
	if !sink.has("journal_repaired") {
		t.Fatalf("丢弃残行没有记 journal_repaired 日志: %v", sink.all())
	}
	// 修复后 journal 必须只含合法行（否则每次启动都要重丢一遍）。
	raw, err := os.ReadFile(jp)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "art_dead") {
		t.Fatalf("残行没有被清理:\n%s", raw)
	}
}

// ——————————————————————————— 启动对账 ———————————————————————————

// 对账：Latest 的 manifest 不存在（用户 git checkout / 手动删）→ 回退到最大的存在版本，
// 而不是让"打开产物"永远 404。
func TestReconcileRollsBackLatest(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"artifacts/x/index.html": "v1"}
	a, _ := publish(t, s, "ws", "artifacts/x/index.html", files)
	files["artifacts/x/index.html"] = "v2"
	a, _ = publish(t, s, "ws", "artifacts/x/index.html", files)
	if a.Latest != 2 {
		t.Fatalf("latest = %d, want 2", a.Latest)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// 模拟"磁盘领先/落后"：v2 的 manifest 不见了。
	if err := os.Remove(s.manifestPath(a.ID, 2)); err != nil {
		t.Fatal(err)
	}
	sink := &logSink{}
	re, err := Open(root, WithGCInterval(0), WithLogger(sink.logf))
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	// 回退发生在后台对账段（Open 不再逐产物读 meta/manifest），所以要等它跑完。
	waitAudit(t, re)
	got, err := re.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Latest != 1 {
		t.Fatalf("对账后 latest = %d, want 1（应回退到最大的存在版本）", got.Latest)
	}
	if !sink.has("rolled back") {
		t.Fatalf("回退没有记 warn 日志: %v", sink.all())
	}
	// 回退要持久化：再开一次不能又跳回 2。
	_ = re.Close()
	re2, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	defer re2.Close()
	waitAudit(t, re2)
	if got2, err := re2.Get(a.ID); err != nil || got2.Latest != 1 {
		t.Fatalf("回退没有落到 meta.json: latest=%d err=%v", got2.Latest, err)
	}
	// 版本 1 仍可打开（不是静默 404）。
	if _, err := re2.ReadManifest(a.ID, 1); err != nil {
		t.Fatalf("回退后的 latest 读不出来: %v", err)
	}
}

// 对账的惰性（§5.1-1，P1 换来的契约）：manifest 在、blob 缺 → Open 不报错、启动
// 对账也不判坏；损坏由**读路径**（read.go 的哈希复核）发现并 markCorrupt。
//
// 取代旧的 TestReconcileMarksCorruptVersion（它要求"启动时逐 blob stat 就能标坏"）：
// 20 次 stat/产物 × min(回放行数,4096) 装不进 §20.6 #1 的预算（见 store.go reconcile
// 的注释）。这里用 waitAudit 等**整个后台审计**跑完再断言"仍然没标坏"，因为后台段
// 也不该 stat blob —— 惰性是对启动路径（同步段 + 后台段）整体说的，不是只对同步段。
func TestReconcileIsLazy(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	a, v := publish(t, s, "ws", "artifacts/x/index.html", map[string]string{
		"artifacts/x/index.html": "<h1>x</h1>",
		"artifacts/x/app.css":    "h1{}",
	})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// version 目录与 manifest 都完好，只把其中一个 blob 拿掉（磁盘损坏/用户手删）。
	if err := os.Remove(s.blobPath(v.Files["artifacts/x/app.css"])); err != nil {
		t.Fatal(err)
	}

	re, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatalf("Open 不该因为缺 blob 失败: %v", err)
	}
	defer re.Close()
	waitAudit(t, re) // 后台段跑完：它也不 stat blob
	if re.VersionCorrupt(a.ID, v.Version) {
		t.Fatal("启动对账把 blob 逐个 stat 了（惰性校验被破坏）")
	}
	// 产物本身仍然可见可列（静默消失比报错更糟）。
	if list, err := re.List("ws"); err != nil || len(list) != 1 {
		t.Fatalf("缺 blob 让产物从列表消失了: %v %v", list, err)
	}
	// 没缺的那个文件照常读得出来（惰性 ≠ 整个版本不可用）。
	if b, err := re.ReadVersionFile(a.ID, v.Version, "artifacts/x/index.html"); err != nil || string(b) != "<h1>x</h1>" {
		t.Fatalf("完好的文件读不出来: %q %v", b, err)
	}
	// 读到缺的那个文件时才报损坏，并且**这一次**要贴上标记（管理页据此置灰）。
	if _, err := re.ReadVersionFile(a.ID, v.Version, "artifacts/x/app.css"); !errors.Is(err, ErrVersionCorrupt) {
		t.Fatalf("缺 blob 应返回 ErrVersionCorrupt，实际 %v", err)
	}
	if !re.VersionCorrupt(a.ID, v.Version) {
		t.Fatal("读路径发现损坏后没有 markCorrupt")
	}
	// "打开产物"（ReadManifest）仍然当场校验全量 blob —— 那是用户显式打开这一版的
	// 时刻，20 次 stat 值得；只有**启动**不再做这件事。
	if _, err := re.ReadManifest(a.ID, v.Version); !errors.Is(err, ErrVersionCorrupt) {
		t.Fatalf("ReadManifest 应返回 ErrVersionCorrupt，实际 %v", err)
	}
}

// ——————————————————————————— 改名 / 删除 ———————————————————————————

// 改名只改 Title，且要活过重启（管理页"重命名后重启仍在"，§20.3）。
func TestRenamePersists(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := publish(t, s, "ws", "artifacts/x/index.html", map[string]string{"artifacts/x/index.html": "x"})
	if err := s.Rename(a.ID, "  落地页  "); err != nil {
		t.Fatal(err)
	}
	if err := s.Rename(a.ID, "   "); err == nil {
		t.Fatal("空标题应被拒绝")
	}
	// 重新发布不能把用户起的名字冲掉。
	publish(t, s, "ws", "artifacts/x/index.html", map[string]string{"artifacts/x/index.html": "x2"})
	got, err := s.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "落地页" {
		t.Fatalf("标题被 publish 冲掉了: %q", got.Title)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	re, err := Open(root, WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	defer re.Close()
	got, err = re.Get(a.ID)
	if err != nil || got.Title != "落地页" {
		t.Fatalf("重启后标题丢了: %q err=%v", got.Title, err)
	}
}

// 删除默认**不删源码**：用户点删除通常只想让卡片消失（§6.6 / §20.3）。
func TestDeleteKeepsSourceByDefault(t *testing.T) {
	ws := t.TempDir()
	srcDir := filepath.Join(ws, "artifacts", "x")
	if err := os.MkdirAll(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(srcDir, "index.html")
	if err := os.WriteFile(entry, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(filepath.Join(ws, ".artifacts"), WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, _ := publish(t, s, ws, "artifacts/x/index.html", map[string]string{
		"artifacts/x/index.html": "hi",
		"artifacts/x/app.js":     "js",
	})
	if err := s.Delete(a.ID, false, func(rel string) error {
		t.Fatalf("deleteFiles=false 却回调了 removeSource(%s)", rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(entry); err != nil {
		t.Fatalf("默认删除动了源码: %v", err)
	}
	if _, err := s.Get(a.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("删除后仍能 Get: %v", err)
	}
	if list, _ := s.List(ws); len(list) != 0 {
		t.Fatalf("删除后列表仍有 %d 条", len(list))
	}
	if n := countBlobs(t, s.root); n != 0 {
		t.Fatalf("删除后 blob 没有回收（引用计数为 0 应删）: %d", n)
	}
}

// deleteFiles=true 时按文件集合回调宿主删源码；回调报错则**不动版本库**。
func TestDeleteWithFilesCallsRemoveSource(t *testing.T) {
	ws := t.TempDir()
	s, err := Open(filepath.Join(ws, ".artifacts"), WithGCInterval(0))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a, _ := publish(t, s, ws, "artifacts/x/index.html", map[string]string{
		"artifacts/x/index.html": "hi",
		"artifacts/x/app.js":     "js",
	})
	var seen []string
	err = s.Delete(a.ID, true, func(rel string) error {
		seen = append(seen, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(seen) != 2 {
		t.Fatalf("removeSource 回调了 %v，want 2 个文件", seen)
	}
	if _, err := s.Get(a.ID); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("删除失败: %v", err)
	}

	// 回调失败：版本库必须留着，否则用户既看不到卡片、也不知道文件没删掉。
	a2, _ := publish(t, s, "ws", "artifacts/y/index.html", map[string]string{"artifacts/y/index.html": "y"})
	if err := s.Delete(a2.ID, true, func(string) error { return errors.New("boom") }); err == nil {
		t.Fatal("removeSource 失败应返回错误")
	}
	if _, err := s.Get(a2.ID); err != nil {
		t.Fatalf("removeSource 失败却删了版本库: %v", err)
	}
}

// 保留策略：最近 N 版 + 被引用版本；GC 单次预算内完成、可重复调用（§5.7）。
func TestGCPrunesOldVersionsButKeepsReferenced(t *testing.T) {
	s := newStore(t, WithRetainedVersions(2))
	files := map[string]string{"artifacts/x/index.html": "v1"}
	a, _ := publish(t, s, "ws", "artifacts/x/index.html", files)
	s.SetVersionReferenced(a.ID, 1, true)
	for i := 2; i <= 5; i++ {
		files["artifacts/x/index.html"] = "v" + string(rune('0'+i))
		publish(t, s, "ws", "artifacts/x/index.html", files)
	}
	s.runGC(5 * time.Second) // 预算放大：这里要的是"结果"，不是"分片"
	left := s.versionsOnDisk(a.ID)
	if len(left) != 3 { // v1（被引用）+ v4 + v5（最近 2 版）
		t.Fatalf("保留策略留下 %v，want [1 4 5]", left)
	}
	if left[0] != 1 {
		t.Fatalf("被引用版本被回收了: %v", left)
	}
	// 被引用版本的文件必须在：打开它不能 404。
	if _, err := s.ReadManifest(a.ID, 1); err != nil {
		t.Fatalf("被引用版本读不出来: %v", err)
	}
}

// ——————————————————————————— 封面 ———————————————————————————

// 封面存在 `<id>/v<N>/cover.<ext>` 且不进版本哈希（§5.2 / §15.3）。
func TestCoverDoesNotLeakIntoManifest(t *testing.T) {
	s := newStore(t)
	a, v := publish(t, s, "ws", "artifacts/x/index.html", map[string]string{"artifacts/x/index.html": "x"})
	png := []byte("\x89PNG\r\n\x1a\ncover-bytes")
	hash, err := s.PutCover(a.ID, v.Version, png, "png")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.CoverVersion != 1 || got.CoverHash != hash {
		t.Fatalf("封面元信息没落: %+v", got)
	}
	p, ok := s.CoverPath(a.ID, 1)
	if !ok || filepath.Ext(p) != ".png" {
		t.Fatalf("CoverPath = %q,%v", p, ok)
	}
	b, err := s.CoverBytes(a.ID, 1)
	if err != nil || string(b) != string(png) {
		t.Fatalf("封面字节不对: %q err=%v", b, err)
	}
	mv, err := s.ReadManifest(a.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := mv.Files[p]; ok {
		t.Fatal("封面被算进了版本文件集合（会污染版本哈希）")
	}
	if mv.VersionID != VersionID(mv.Files) {
		t.Fatal("加了封面后版本哈希变了")
	}
}

// CoverFilePath 是写入方（bridge 的 artifact_cmd_cover_put）的**唯一**路径实现：
// 它必须给出 `<root>/<id>/v<N>/cover.<ext>`，并且拒绝一切会逃出 root 的 id。
func TestCoverFilePathIsCanonicalAndBounded(t *testing.T) {
	s := newStore(t)
	a, v := publish(t, s, "ws", "artifacts/x/index.html", map[string]string{"artifacts/x/index.html": "x"})

	want := filepath.Join(s.Root(), string(a.ID), "v1", "cover.png")
	got, ok := s.CoverFilePath(a.ID, v.Version, "png")
	if !ok || got != want {
		t.Fatalf("CoverFilePath = %q,%v，want %q", got, ok, want)
	}
	// 扩展名归一化（调用方常带点、常大写）。
	if p, ok := s.CoverFilePath(a.ID, 1, ".PNG"); !ok || p != want {
		t.Fatalf("扩展名归一化失败: %q,%v", p, ok)
	}
	// 同一个路径写进去之后，CoverPath 必须能找到它（两份实现不能漂）。
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, []byte("\x89PNG\r\n\x1a\nx"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, ok := s.CoverPath(a.ID, 1); !ok || p != want {
		t.Fatalf("CoverPath 没找到 CoverFilePath 写的位置: %q,%v", p, ok)
	}

	// 拒绝：未知扩展名、版本 < 1、非 art_ id、带路径分隔符的 id。
	for _, tc := range []struct {
		name    string
		id      ArtifactID
		version int
		ext     string
	}{
		{"未知扩展名", a.ID, 1, "gif"},
		{"空扩展名", a.ID, 1, ""},
		{"版本 0", a.ID, 0, "png"},
		{"负版本", a.ID, -1, "png"},
		{"空 id", "", 1, "png"},
		{"非 art_ 前缀", "landing", 1, "png"},
		{"只有前缀", ArtifactID(artifactIDPrefix), 1, "png"},
		{"带斜杠", ArtifactID("art_../../etc"), 1, "png"},
		{"带反斜杠", ArtifactID(`art_..\..\etc`), 1, "png"},
	} {
		if p, ok := s.CoverFilePath(tc.id, tc.version, tc.ext); ok {
			t.Fatalf("%s 应该被拒，却给了 %q", tc.name, p)
		}
	}
}

// ——————————————————————————— 性能（§20.6 指标 1） ———————————————————————————

// BenchmarkOpen1k 冷启动建索引：1k 产物、journal 压缩后只剩快照 + 少量行。
//
// 门槛是 150ms/1 万产物（线性外推 ≈15ms/1k）；这里记录实测值，超了就说明索引结构
// 退化了（例如启动时开始扫 blobs 目录）。
func BenchmarkOpen1k(b *testing.B) {
	root := filepath.Join(b.TempDir(), ".artifacts")
	s, err := Open(root, WithGCInterval(0))
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		entry := filepath.ToSlash(filepath.Join("artifacts", "p"+string(rune('a'+i%26))+string(rune('0'+i/26)), "index.html"))
		_, _, err := s.Publish(PublishRequest{
			WSKey: "ws:bench", Entry: entry,
			Files: map[string][]byte{entry: []byte(strings.Repeat("x", 512))},
		})
		if err != nil {
			b.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	var total time.Duration
	for i := 0; i < b.N; i++ {
		start := time.Now()
		st, err := Open(root, WithGCInterval(0))
		if err != nil {
			b.Fatal(err)
		}
		total += time.Since(start)
		if err := st.Close(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(total.Milliseconds())/float64(b.N), "open-ms")
	b.StopTimer()
	b.Logf("Open 1k artifacts: %v/op (p50 ≈ 见 open-ms)", total/time.Duration(b.N))
}

// ——————————————————————————— 测试小工具 ———————————————————————————

// listRegularFiles 收集根目录下所有常规文件（相对路径集）。
func listRegularFiles(t *testing.T, root string) map[string]struct{} {
	t.Helper()
	out := map[string]struct{}{}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			rel, _ := filepath.Rel(root, p)
			out[filepath.ToSlash(rel)] = struct{}{}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func diffKeys(before, after map[string]struct{}) []string {
	var out []string
	for p := range after {
		if _, ok := before[p]; !ok {
			out = append(out, p)
		}
	}
	return out
}

// countBlobs 数 blobs/ 下的内容文件（分片目录不算）。
func countBlobs(t *testing.T, root string) int {
	t.Helper()
	n := 0
	shards, err := os.ReadDir(filepath.Join(root, blobsDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		t.Fatal(err)
	}
	for _, sh := range shards {
		if !sh.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, blobsDir, sh.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f.Type().IsRegular() {
				n++
			}
		}
	}
	return n
}
