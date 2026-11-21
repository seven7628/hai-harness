package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 快照/差集测试（设计文档 §8.3.3、R11）。这些用例是「发现」通道的地基：
// 任何一条挂了，bash/构建/脚本写出来的文件就会从产出清单里消失，而界面上看不出区别。

// setSnapshotMaxEntries 临时下调条目上限（跑完还原），供降级路径用。
func setSnapshotMaxEntries(t *testing.T, n int) {
	t.Helper()
	old := snapshotMaxEntries
	snapshotMaxEntries = n
	t.Cleanup(func() { snapshotMaxEntries = old })
}

func mustWrite(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
	return p
}

func mustSnapshot(t *testing.T, root string, opts SnapshotOpts) Snapshot {
	t.Helper()
	s, err := CaptureSnapshot(root, opts)
	if err != nil {
		t.Fatalf("CaptureSnapshot(%s): %v", root, err)
	}
	return s
}

func changeMap(changes []Change) map[string]Change {
	out := make(map[string]Change, len(changes))
	for _, c := range changes {
		out[c.Path] = c
	}
	return out
}

// TestSnapshotDetectsSameSizeSameMtimeRewrite 同大小 + 同 mtime 的快速改写必须靠 hash 检出
// （R11 的单测：「mtime 变即捕获」是弱版本，这里钉的是强版本）。
func TestSnapshotDetectsSameSizeSameMtimeRewrite(t *testing.T) {
	root := t.TempDir()
	p := mustWrite(t, root, "report.md", "AAAA\n")

	old := mustSnapshot(t, root, SnapshotOpts{})
	if old.Entries["report.md"].Hash == "" {
		t.Fatalf("文本小文件应算出 hash：%+v", old.Entries["report.md"])
	}

	// 同大小（5 字节），并把 mtime 拨回原值 —— 只有内容 hash 能区分。
	if err := os.WriteFile(p, []byte("BBBB\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mt := time.Unix(0, old.Entries["report.md"].MTime)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}

	fresh := mustSnapshot(t, root, SnapshotOpts{})
	if fresh.Entries["report.md"].MTime != old.Entries["report.md"].MTime {
		t.Fatalf("mtime 替换失败，用例前提不成立")
	}
	changes := changeMap(DiffSnapshots(old, fresh))
	c, ok := changes["report.md"]
	if !ok || c.Kind != ChangeModified {
		t.Fatalf("同大小同 mtime 的改写未被检出：%+v", DiffSnapshots(old, fresh))
	}
}

// TestSnapshotSkipsNoise 忽略表：噪声目录（含 V2 新增的 .artifacts/.scratch/.venv 等）、
// 隐藏文件、临时后缀、原子写中间文件都不入快照；符号链接记链接本身但不跟随。
func TestSnapshotSkipsNoise(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "artifacts/demo/index.html", "<html></html>")
	mustWrite(t, root, "notes.txt", "hi")

	for _, dir := range []string{
		".git", "node_modules", "vendor", "dist", "build", ".cache", ".next", "__pycache__",
		".venv", "target", "out", "coverage", ".artifacts", ".scratch",
	} {
		mustWrite(t, root, dir+"/inner.txt", "noise")
	}
	mustWrite(t, root, ".DS_Store", "hidden")
	mustWrite(t, root, "out.log", "log")
	mustWrite(t, root, "draft.tmp", "tmp")
	mustWrite(t, root, "backup.bak", "bak")
	mustWrite(t, root, ".atomic-1234.html", "<html>")

	// 符号链接：链到工作区外，若被跟随会把外部文件算成产物（也是逃逸面）。
	outside := t.TempDir()
	target := mustWrite(t, outside, "secret.md", "outside")
	if err := os.Symlink(target, filepath.Join(root, "link.md")); err != nil {
		t.Skipf("平台不支持符号链接：%v", err)
	}

	snap := mustSnapshot(t, root, SnapshotOpts{})
	for _, p := range []string{
		"artifacts/demo/index.html", "notes.txt", "link.md",
	} {
		if _, ok := snap.Entries[p]; !ok {
			t.Errorf("应采集 %s，实际条目：%v", p, keysOf(snap.Entries))
		}
	}
	for p := range snap.Entries {
		switch {
		case p == "artifacts/demo/index.html" || p == "notes.txt" || p == "link.md":
		default:
			t.Errorf("不应采集 %s", p)
		}
	}
	// 链接条目 = 链接本身（size 是链接目标路径长度），不是被链文件的内容。
	if e, ok := snap.Entries["link.md"]; ok && e.Hash != "" {
		t.Errorf("符号链接不应算内容 hash：%+v", e)
	}
}

// TestSnapshotPartialOverLimit 超限 → 只扫 artifacts/ 前缀并标 Partial，不报错。
func TestSnapshotPartialOverLimit(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "artifacts/keep.html", "<html>")
	for i := 0; i < 6; i++ {
		mustWrite(t, root, fmt.Sprintf("scratch/f%d.txt", i), "x")
	}
	setSnapshotMaxEntries(t, 3)

	snap := mustSnapshot(t, root, SnapshotOpts{})
	if !snap.Partial {
		t.Fatalf("超限应标 Partial")
	}
	if _, ok := snap.Entries["artifacts/keep.html"]; !ok {
		t.Fatalf("降级后应保留 artifacts/ 前缀：%v", keysOf(snap.Entries))
	}
	for p := range snap.Entries {
		if p != "artifacts/keep.html" {
			t.Errorf("降级后不应采集 %s", p)
		}
	}
}

// TestSnapshotMovedByInode 改名（不是删+建）必须折叠成一条 moved，且带 OldPath。
func TestSnapshotMovedByInode(t *testing.T) {
	root := t.TempDir()
	oldPath := mustWrite(t, root, "old/name.html", "<html>body</html>")
	old := mustSnapshot(t, root, SnapshotOpts{})
	if !old.Entries["old/name.html"].HasIno {
		t.Skip("本平台无 (dev,ino)：改名为「删一条+增一条」是已知降级")
	}

	newPath := filepath.Join(root, "new-name.html")
	if err := os.Rename(oldPath, newPath); err != nil {
		t.Fatal(err)
	}
	fresh := mustSnapshot(t, root, SnapshotOpts{})

	changes := DiffSnapshots(old, fresh)
	var moved *Change
	for i := range changes {
		if changes[i].Kind == ChangeMoved {
			moved = &changes[i]
		}
		if changes[i].Kind == ChangeCreated || changes[i].Kind == ChangeDeleted {
			t.Errorf("改名不应再各报一条 create/delete：%+v", changes[i])
		}
	}
	if moved == nil {
		t.Fatalf("未判定为 moved：%+v", changes)
	}
	if moved.Path != "new-name.html" || moved.OldPath != "old/name.html" {
		t.Fatalf("moved 路径错误：%+v", *moved)
	}
}

// TestSnapshotOnlyDirsNoFalseDelete 只扫脏目录的快照不能让范围外的旧条目变成删除。
func TestSnapshotOnlyDirsNoFalseDelete(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "artifacts/a/index.html", "a")
	mustWrite(t, root, "artifacts/b/index.html", "b")
	full := mustSnapshot(t, root, SnapshotOpts{})

	// 只 rescan a/，b/ 的原文件没动。
	mustWrite(t, root, "artifacts/a/index.html", "a2")
	scoped := mustSnapshot(t, root, SnapshotOpts{OnlyDirs: []string{"artifacts/a"}})
	if _, ok := scoped.Entries["artifacts/b/index.html"]; ok {
		t.Fatalf("OnlyDirs 应限制扫描范围")
	}

	changes := DiffSnapshots(full, scoped)
	for _, c := range changes {
		if c.Kind == ChangeDeleted {
			t.Fatalf("范围外路径被误报删除：%+v", c)
		}
	}
	if cm := changeMap(changes); cm["artifacts/a/index.html"].Kind != ChangeModified {
		t.Fatalf("范围内的改写未检出：%+v", changes)
	}
}

// TestSnapshotPartialNoFalseDelete Partial 快照的「没有」不等于「被删」。
func TestSnapshotPartialNoFalseDelete(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "notes.txt", "hi")
	mustWrite(t, root, "artifacts/keep.html", "<html>")
	full := mustSnapshot(t, root, SnapshotOpts{})

	partial := Snapshot{
		Entries: map[string]SnapEntry{"artifacts/keep.html": full.Entries["artifacts/keep.html"]},
		Partial: true,
		scope:   []string{"artifacts"},
	}
	for _, c := range DiffSnapshots(full, partial) {
		if c.Kind == ChangeDeleted {
			t.Fatalf("Partial 快照误报删除：%+v", c)
		}
	}
}

// TestSnapshotDeletedDetected 真删除仍要检出（上一条的对照组，防止「不误报」变成「从不报」）。
func TestSnapshotDeletedDetected(t *testing.T) {
	root := t.TempDir()
	p := mustWrite(t, root, "artifacts/x.html", "<html>")
	mustWrite(t, root, "keep.txt", "k")
	old := mustSnapshot(t, root, SnapshotOpts{})

	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	fresh := mustSnapshot(t, root, SnapshotOpts{OnlyDirs: []string{"artifacts"}})
	cm := changeMap(DiffSnapshots(old, fresh))
	if cm["artifacts/x.html"].Kind != ChangeDeleted {
		t.Fatalf("删除未检出：%+v", DiffSnapshots(old, fresh))
	}
}

// BenchmarkCaptureSnapshot20k 2 万条目预算 80ms（R23）。
func BenchmarkCaptureSnapshot20k(b *testing.B) {
	root := b.TempDir()
	// 铺 2 万个文件（略低于上限，测正常路径）。
	for i := 0; i < 19900; i++ {
		dir := filepath.Join(root, "artifacts", fmt.Sprintf("d%02d", i%50))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		p := filepath.Join(dir, fmt.Sprintf("f%05d.html", i))
		if err := os.WriteFile(p, []byte("<html>body</html>"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		snap, err := CaptureSnapshot(root, SnapshotOpts{})
		if err != nil || snap.Partial {
			b.Fatalf("快照失败或意外 partial：%v", err)
		}
		if len(snap.Entries) < 19900 {
			b.Fatalf("条目数不对：%d", len(snap.Entries))
		}
	}
}

func keysOf(m map[string]SnapEntry) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestSnapshotNoiseScopeScansNothing OnlyDirs 落到忽略表里的目录时不扫、也**不断言删除**
// （否则一次误传的 node_modules 会同时产生噪声条目和一整片「已删除」）。
func TestSnapshotNoiseScopeScansNothing(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "node_modules/pkg/i.js", "x")
	mustWrite(t, root, "notes.txt", "k")
	full := mustSnapshot(t, root, SnapshotOpts{})

	scoped := mustSnapshot(t, root, SnapshotOpts{OnlyDirs: []string{"node_modules"}})
	if len(scoped.Entries) != 0 {
		t.Fatalf("忽略表内的范围不应扫描：%v", keysOf(scoped.Entries))
	}
	for _, c := range DiffSnapshots(full, scoped) {
		t.Fatalf("范围未覆盖时不应有任何变更（尤其不能报删除）：%+v", c)
	}
}

// TestDiffZeroSnapshotAssumesFull diff 用的零值 Snapshot（scope=nil）表示「我知道全部」，
// 删除判定照常成立 —— 与「非 nil 空范围 = 什么都没扫」必须区分开。
func TestDiffZeroSnapshotAssumesFull(t *testing.T) {
	old := Snapshot{Entries: map[string]SnapEntry{"a.txt": {MTime: 1, Size: 1}}}
	if changes := DiffSnapshots(old, Snapshot{Entries: map[string]SnapEntry{}}); len(changes) != 1 ||
		changes[0].Kind != ChangeDeleted {
		t.Fatalf("零值快照应按全树判定删除：%+v", changes)
	}
	empty := Snapshot{Entries: map[string]SnapEntry{}, scope: []string{}}
	if changes := DiffSnapshots(old, empty); len(changes) != 0 {
		t.Fatalf("空范围快照不得断言删除：%+v", changes)
	}
}

// TestSnapshotPartialSignalSurfaces 快照的覆盖度必须能从「变更集」一起带出来
// （验收报告 §6.3-3：Partial 以前只在内层抑制删除，上层拿到的是干净清单，
// 于是「这一轮什么都没改」和「没看全」在日志/卡片上无法区分）。
func TestSnapshotPartialSignalSurfaces(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "notes.txt", "hi")
	mustWrite(t, root, "src/app.js", "1")
	mustWrite(t, root, "artifacts/keep.html", "<html>")

	full := mustSnapshot(t, root, SnapshotOpts{})
	if full.Partial {
		t.Fatalf("用例前提：默认上限下不该 Partial：%+v", full.Entries)
	}

	// 真实的降级路径（不是手工塞 Partial 字段）：上限压到 1 → 只扫 artifacts/。
	orig := snapshotMaxEntries
	snapshotMaxEntries = 1
	t.Cleanup(func() { snapshotMaxEntries = orig })
	partial := mustSnapshot(t, root, SnapshotOpts{})
	if !partial.Partial {
		t.Fatal("条目超限必须标 Partial")
	}
	if len(partial.scope) != 1 || partial.scope[0] != "artifacts" {
		t.Fatalf("截断后应只声明扫过 artifacts/：%v", partial.scope)
	}
	snapshotMaxEntries = orig // 收尾一侧做全量

	// 三种组合的信号必须都对得上（否则调用方还是会误判成「没变」）。
	if d := DiffSnapshotsDetail(partial, full); !d.Partial() || !d.OldPartial || d.NewPartial {
		t.Fatalf("old 截断时必须带出 OldPartial：%+v", d)
	}
	if d := DiffSnapshotsDetail(full, partial); !d.Partial() || d.OldPartial || !d.NewPartial {
		t.Fatalf("new 截断时必须带出 NewPartial：%+v", d)
	}
	if d := DiffSnapshotsDetail(full, full); d.Partial() {
		t.Fatalf("两侧都完整时不该标 Partial：%+v", d)
	}
	// 只有清单的老接口不能和 Detail 说两套话（同一个 diff，同一批变更）。
	if a, b := DiffSnapshots(partial, full), DiffSnapshotsDetail(partial, full).Changes; len(a) != len(b) {
		t.Fatalf("DiffSnapshots 与 Detail 的变更集不一致：%d vs %d", len(a), len(b))
	}
}

// TestSnapshotPartialOldNoFalseCreated 起始快照被截断 + 收尾全量 ⇒ 不能把**本来就存在**
// 的文件报成「本轮新增」（§6.3-4：20000 条以上的工作区会一次性冒出上万条假产物）。
func TestSnapshotPartialOldNoFalseCreated(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "notes.txt", "hi")
	mustWrite(t, root, "src/app.js", "1")
	mustWrite(t, root, "src/lib.css", "a{}")
	mustWrite(t, root, "artifacts/keep.html", "<html>")

	orig := snapshotMaxEntries
	snapshotMaxEntries = 2 // 截断：只扫 artifacts/
	t.Cleanup(func() { snapshotMaxEntries = orig })
	old := mustSnapshot(t, root, SnapshotOpts{})
	if !old.Partial {
		t.Fatal("用例前提：起始快照应被截断")
	}
	snapshotMaxEntries = orig
	new := mustSnapshot(t, root, SnapshotOpts{})

	diff := DiffSnapshotsDetail(old, new)
	if !diff.OldPartial || diff.NewPartial {
		t.Fatalf("前提：只有 old 该是 Partial：%+v", diff)
	}
	for _, c := range diff.Changes {
		if c.Kind == ChangeCreated {
			t.Fatalf("起始快照没扫到的既有文件被误报新增：%+v", c)
		}
	}
	// 对照组：范围内**真的**新增仍要检出（不能因为 old 截断就把这张卡片的意义也牺牲掉）。
	mustWrite(t, root, "artifacts/new.html", "<html>new")
	fresh := mustSnapshot(t, root, SnapshotOpts{})
	cm := changeMap(DiffSnapshotsDetail(old, fresh).Changes)
	if cm["artifacts/new.html"].Kind != ChangeCreated {
		t.Fatalf("artifacts/ 下真实新增必须检出：%+v", DiffSnapshotsDetail(old, fresh).Changes)
	}
	if _, ok := cm["notes.txt"]; ok {
		t.Fatalf("范围外路径不应出现在变更集里：%+v", DiffSnapshotsDetail(old, fresh).Changes)
	}
}

// TestSnapshotPartialNilScopeNoCreated 声明了 Partial 却给不出扫描范围 = 什么都没看全：
// 一律不当 created 的证据（宁可漏报新增，也不要把既有文件报成新产物）。
func TestSnapshotPartialNilScopeNoCreated(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, root, "a.txt", "a")
	mustWrite(t, root, "b.txt", "b")
	full := mustSnapshot(t, root, SnapshotOpts{})

	blind := Snapshot{Entries: map[string]SnapEntry{}, Partial: true} // scope = nil
	if d := DiffSnapshotsDetail(blind, full); len(d.Changes) != 0 || !d.Partial() {
		t.Fatalf("无范围的 Partial 快照不得断言 created：%+v", d)
	}
	// 非 partial 的零值快照仍是「我知道全部」（与 TestDiffZeroSnapshotAssumesFull 对称）。
	known := Snapshot{Entries: map[string]SnapEntry{}}
	if d := DiffSnapshotsDetail(known, full); len(d.Changes) != 2 {
		t.Fatalf("非 partial 的空快照应按全树判定 created：%+v", d.Changes)
	}
}

// TestSnapshotDoubleTruncationNoCreated artifacts/ 自己也超限时不能假装「这个范围我扫全了」：
// 否则那些没扫到的产物会在收尾时全变成「本轮新增」（§6.3-4 的极端形态）。
func TestSnapshotDoubleTruncationNoCreated(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"artifacts/a.html", "artifacts/b.html", "artifacts/c.html"} {
		mustWrite(t, root, rel, "<html>")
	}
	orig := snapshotMaxEntries
	snapshotMaxEntries = 1 // 全树超限 → 退到 artifacts/，artifacts/ 也超限
	t.Cleanup(func() { snapshotMaxEntries = orig })
	blind := mustSnapshot(t, root, SnapshotOpts{})
	if !blind.Partial {
		t.Fatal("超限必须标 Partial")
	}
	if blind.scope == nil || len(blind.scope) != 0 {
		t.Fatalf("二次超限后范围必须收成空集（没有路径能当证据），实际 %v", blind.scope)
	}
	snapshotMaxEntries = orig
	full := mustSnapshot(t, root, SnapshotOpts{})
	for _, c := range DiffSnapshotsDetail(blind, full).Changes {
		if c.Kind == ChangeCreated {
			t.Fatalf("二次截断后既有产物被误报新增：%+v", c)
		}
	}
}
