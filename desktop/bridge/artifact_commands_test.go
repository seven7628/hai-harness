package main

// artifact_commands_test.go —— 产物命令面（A6，§6.6）的契约测试。
//
// 覆盖五条命令的**行为**，以及四条容易退化的边界：
//   - 只读闸（第二实例 READONLY）不能让读命令也失效，也不能让导出失效；
//   - 陈旧锁（持有者已死 / 内容坏）必须被下一个写者自动接管；
//   - delete 默认不删源码；
//   - publish 的入口必须在产物区（artifacts/）且存在，错误码要准（ENTRY_OUTSIDE / ENTRY_MISSING）。

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// artifactTestManager 与 testManager 同一套隔离，但收尾时关掉本进程打开的版本库实例。
//
// 为什么必须关：版本库有后台 goroutine（journal 刷盘 + GC）。不关的话 t.TempDir()
// 先被删、goroutine 后到，会在已删目录上写盘并刷 stderr —— 这是跨用例 flaky 的典型来源。
func artifactTestManager(t *testing.T) (*manager, *syncBuf) {
	t.Helper()
	m, buf := testManager(t)
	t.Cleanup(func() {
		m.artifactMu.Lock()
		stores := make([]*artifacts.Store, 0, len(m.artifactStores))
		for _, s := range m.artifactStores {
			stores = append(stores, s)
		}
		hosts := make([]*PreviewHost, 0, len(m.previewHosts))
		for _, h := range m.previewHosts {
			hosts = append(hosts, h)
		}
		m.artifactStores = map[string]*artifacts.Store{}
		m.previewHosts = nil
		m.artifactMu.Unlock()
		// 顺序：**先关宿主再关库**。宿主的 SSE goroutine 会读库，反着关会在已关的库上读。
		for _, h := range hosts {
			_ = h.Close()
		}
		for _, s := range stores {
			_ = s.Close()
		}
	})
	return m, buf
}

// artifactWorkspaceFixture 造一个工作区并写入一个产物（artifacts/<name>/ 下的常规文件）。
func artifactWorkspaceFixture(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	writeArtifactFile(t, ws, "artifacts/landing/index.html", "<h1>hello</h1>")
	writeArtifactFile(t, ws, "artifacts/landing/app.js", "console.log(1)")
	return ws
}

func writeArtifactFile(t *testing.T, ws, rel, content string) {
	t.Helper()
	p := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// artifactCall 发一条产物命令并返回响应（ok/error/code/data 都在里面）。
func artifactCall(t *testing.T, m *manager, buf *syncBuf, typ string, payload map[string]any) map[string]any {
	t.Helper()
	m.dispatch(cmd(1, typ, payload))
	resp, found := lastResp(t, buf)
	if !found {
		t.Fatalf("%s 没有响应", typ)
	}
	return resp
}

func artifactRespData(t *testing.T, resp map[string]any) map[string]any {
	t.Helper()
	if resp["ok"] != true {
		t.Fatalf("命令失败: %v (code=%v)", resp["error"], resp["code"])
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil {
		t.Fatalf("响应缺 data: %v", resp)
	}
	return data
}

func artifactCode(resp map[string]any) string {
	s, _ := resp["code"].(string)
	return s
}

// 发布 → 列表 → 详情：一条完整链路（管理页打开一屏靠的就是这三步）。
func TestArtifactPublishListGet(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)

	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	if id == "" || pub["version"] != float64(1) || pub["version_id"] == "" {
		t.Fatalf("publish 响应不完整: %v", pub)
	}
	// Phase 1 闭包 = 入口目录（必须回给调用方，不能假装是完整依赖闭包）。
	if pub["closure"] != "phase1-dir" || pub["file_count"] != float64(2) {
		t.Fatalf("publish 闭包/文件数不对: %v", pub)
	}

	list := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws}))
	items, _ := list["items"].([]any)
	if len(items) != 1 || list["total"] != float64(1) || list["nextCursor"] != "" {
		t.Fatalf("list 结果不对: %v", list)
	}
	first, _ := items[0].(map[string]any)
	if first["id"] != id || first["entry"] != "artifacts/landing/index.html" ||
		first["type"] != "html" || first["title"] != "landing" {
		t.Fatalf("列表项字段不对: %v", first)
	}

	get := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{"workspace": ws, "id": id}))
	art, _ := get["artifact"].(map[string]any)
	if art["id"] != id {
		t.Fatalf("get.artifact 不对: %v", art)
	}
	versions, _ := get["versions"].([]any)
	if len(versions) != 1 {
		t.Fatalf("get.versions 应有 1 条: %v", versions)
	}
	files, _ := get["files"].(map[string]any)
	if len(files) != 2 || files["artifacts/landing/index.html"] == nil {
		t.Fatalf("get.files 不对: %v", files)
	}
	// verify 缺失必须是空数组，不是 null（前端直接 .map() 会崩）。
	verify, ok := get["verify"].([]any)
	if !ok || len(verify) != 0 {
		t.Fatalf("get.verify 必须是空数组: %#v", get["verify"])
	}
	if get["version"] != float64(1) {
		t.Fatalf("get.version 不对: %v", get["version"])
	}
}

// publish 幂等：内容没变时再发一次不能新建版本（§5.5 + §5.7）。
func TestArtifactPublishIdempotent(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	payload := map[string]any{"workspace": ws, "entry": "artifacts/landing/index.html"}
	first := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", payload))
	second := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", payload))
	if first["version_id"] != second["version_id"] || second["version"] != float64(1) {
		t.Fatalf("重复发布产生了新版本: %v → %v", first, second)
	}
	// 改一个文件 → 新版本（内容哈希变了就是新版本，不是"又发了一次"）。
	writeArtifactFile(t, ws, "artifacts/landing/app.js", "console.log(2)")
	third := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", payload))
	if third["version"] != float64(2) {
		t.Fatalf("内容变了没有新版本: %v", third)
	}
}

// 入口三种拒绝：产物区外 / 不存在 / 工作区外逃逸（§6.7）。
func TestArtifactPublishRejectsBadEntry(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	writeArtifactFile(t, ws, "reports/note.md", "# hi")

	resp := artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{"workspace": ws, "entry": "reports/note.md"})
	if resp["ok"] == true || artifactCode(resp) != "ENTRY_OUTSIDE" {
		t.Fatalf("产物区外的文件应 ENTRY_OUTSIDE: %v", resp)
	}
	resp = artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{"workspace": ws, "entry": "artifacts/nope/index.html"})
	if resp["ok"] == true || artifactCode(resp) != "ENTRY_MISSING" {
		t.Fatalf("不存在的入口应 ENTRY_MISSING: %v", resp)
	}
	resp = artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{"workspace": ws, "entry": "../../etc/passwd"})
	if resp["ok"] == true || artifactCode(resp) != "ENTRY_OUTSIDE" {
		t.Fatalf("逃出工作区的入口应 ENTRY_OUTSIDE: %v", resp)
	}
	// 空 entry / 空 workspace 是请求形状错误。
	if resp := artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{"workspace": ws}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("空 entry 应 BAD_REQUEST: %v", resp)
	}
	if resp := artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("空 workspace 应 BAD_REQUEST: %v", resp)
	}
}

// list 的过滤/排序/分页（§20.1 管理页 list：过滤/排序/分页边界）。
func TestArtifactListFilterSortPaging(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	names := []string{"alpha", "bravo", "charlie", "delta", "echo"}
	for _, n := range names {
		writeArtifactFile(t, ws, "artifacts/"+n+"/index.html", "<h1>"+n+"</h1>")
		if _, err := os.Stat(filepath.Join(ws, "artifacts", n)); err != nil {
			t.Fatal(err)
		}
		resp := artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
			"workspace": ws, "entry": "artifacts/" + n + "/index.html",
		})
		artifactRespData(t, resp)
	}
	// markdown 类型：用 .md 入口验证 type 过滤（type 由扩展名推导）。
	writeArtifactFile(t, ws, "artifacts/post/index.md", "# post")
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/post/index.md",
	}))

	all := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws}))
	if all["total"] != float64(6) {
		t.Fatalf("总数 = %v, want 6", all["total"])
	}
	// 默认 updated desc：最后发布的（post）在最前。
	items, _ := all["items"].([]any)
	if len(items) != 6 {
		t.Fatalf("默认 limit=60 应一次给全 6 条: %v", len(items))
	}
	if head := items[0].(map[string]any); head["title"] != "post" {
		t.Fatalf("默认排序应是 updated desc（最新在前），实际首条 %v", head)
	}

	// q 过滤（大小写不敏感，命中 title 或 entry）
	q := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws, "q": "ALPH"}))
	if q["total"] != float64(1) {
		t.Fatalf("q 过滤结果 = %v, want 1", q["total"])
	}
	// type 过滤
	typ := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws, "type": "markdown"}))
	if typ["total"] != float64(1) {
		t.Fatalf("type=markdown 过滤结果 = %v, want 1", typ["total"])
	}
	// 标题排序（asc）
	byTitle := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws, "sort": "title_asc"}))
	titles := make([]string, 0, 6)
	for _, it := range byTitle["items"].([]any) {
		titles = append(titles, it.(map[string]any)["title"].(string))
	}
	if !sortedAsc(titles) || titles[0] != "alpha" {
		t.Fatalf("title_asc 排序不对: %v", titles)
	}
	// 非法 sort → BAD_REQUEST（不能静默退回默认排序）
	if resp := artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws, "sort": "bogus"}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("非法 sort 应 BAD_REQUEST: %v", resp)
	}

	// 分页：limit=2 三页取全，且无重复/遗漏。
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < 10; page++ {
		payload := map[string]any{"workspace": ws, "limit": 2}
		if cursor != "" {
			payload["cursor"] = cursor
		}
		d := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", payload))
		if d["total"] != float64(6) {
			t.Fatalf("分页时 total 应恒为过滤后总数: %v", d["total"])
		}
		for _, it := range d["items"].([]any) {
			id := it.(map[string]any)["id"].(string)
			if seen[id] {
				t.Fatalf("分页重复返回了 %s", id)
			}
			seen[id] = true
		}
		next, _ := d["nextCursor"].(string)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(seen) != 6 {
		t.Fatalf("分页只覆盖了 %d 条，want 6", len(seen))
	}
	// 坏游标 → BAD_REQUEST（不许猜一个 offset 继续）
	if resp := artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws, "cursor": "@@@"}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("坏游标应 BAD_REQUEST: %v", resp)
	}
}

func sortedAsc(v []string) bool {
	for i := 1; i < len(v); i++ {
		if v[i-1] > v[i] {
			return false
		}
	}
	return true
}

// rename：只改标题；空标题 BAD_REQUEST；重启（新 manager）仍在。
func TestArtifactRename(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)

	if resp := artifactCall(t, m, buf, "artifact_cmd_rename", map[string]any{"workspace": ws, "id": id, "title": "   "}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("空标题应 BAD_REQUEST: %v", resp)
	}
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_rename", map[string]any{"workspace": ws, "id": id, "title": "落地页"}))

	// 新 manager = 重启：标题必须还在（meta.json + journal）。
	m2, buf2 := artifactTestManager(t)
	get := artifactRespData(t, artifactCall(t, m2, buf2, "artifact_cmd_get", map[string]any{"workspace": ws, "id": id}))
	art := get["artifact"].(map[string]any)
	if art["title"] != "落地页" {
		t.Fatalf("重启后标题丢了: %v", art["title"])
	}
	// 未知 id → NOT_FOUND
	if resp := artifactCall(t, m2, buf2, "artifact_cmd_get", map[string]any{"workspace": ws, "id": "art_00000000"}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("未知 id 应 NOT_FOUND: %v", resp)
	}
}

// delete 默认只删版本库，源码留在盘上（§20.3）。
func TestArtifactDeleteKeepsSource(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_delete", map[string]any{"workspace": ws, "id": id}))

	if _, err := os.Stat(filepath.Join(ws, "artifacts", "landing", "index.html")); err != nil {
		t.Fatalf("默认删除动了源码: %v", err)
	}
	list := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws}))
	if list["total"] != float64(0) {
		t.Fatalf("删除后列表还有 %v 条", list["total"])
	}
}

// deleteFiles=true 时删掉 artifacts/<name>/ 目录（入口父目录为界）。
func TestArtifactDeleteWithFiles(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	resp := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_delete", map[string]any{
		"workspace": ws, "id": id, "deleteFiles": true,
	}))
	if resp["deletedFiles"] != true {
		t.Fatalf("deleteFiles 回执不对: %v", resp)
	}
	if _, err := os.Stat(filepath.Join(ws, "artifacts", "landing")); !os.IsNotExist(err) {
		t.Fatalf("deleteFiles=true 应删掉入口目录: %v", err)
	}
	// 产物区根目录必须还在（"以入口的父目录为界"，不许连带删 artifacts/）
	if _, err := os.Stat(filepath.Join(ws, "artifacts")); err != nil {
		t.Fatalf("产物区根目录被删掉了: %v", err)
	}
}

// 只读闸（R13 简化）：LOCK 里是**活着的**别人的 pid → 写命令 READONLY，读命令照常。
//
// 用真实子进程当"另一个实例"（不是 Getpid()+N）：后者可能碰巧不存在（那测的是陈旧锁），
// 也可能碰巧是别的进程 —— 结果随机。这条用例要的是确定的"活着但不是自己"。
func TestArtifactWriteGateReadOnly(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)

	// 模拟"另一个实例持有写锁"
	writeLock(t, ws, otherLivePid(t))
	for _, tc := range []struct {
		typ     string
		payload map[string]any
	}{
		{"artifact_cmd_publish", map[string]any{"workspace": ws, "entry": "artifacts/landing/index.html"}},
		{"artifact_cmd_rename", map[string]any{"workspace": ws, "id": id, "title": "x"}},
		{"artifact_cmd_delete", map[string]any{"workspace": ws, "id": id}},
	} {
		resp := artifactCall(t, m, buf, tc.typ, tc.payload)
		if resp["ok"] == true || artifactCode(resp) != "READONLY" {
			t.Fatalf("%s 在只读实例上应 READONLY: %v", tc.typ, resp)
		}
	}
	// 读命令不受影响（只读实例的管理页要看得到东西）。
	if list := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws})); list["total"] != float64(1) {
		t.Fatalf("只读实例的 list 失效了: %v", list)
	}
	// 导出也是读类（只读版本快照 + exports/ 原子 rename）：**不该**被另一个实例挡住。
	// 挡住它等于"另一个窗口开着就永远导不出"，而导出根本不碰版本库的写路径。
	if exp := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_export", map[string]any{
		"workspace": ws, "id": id, "format": "html",
	})); exp["path"] == "" {
		t.Fatalf("导出被写锁挡住了: %v", exp)
	}
	// 活着的写者也不能被抢：LOCK 内容必须原样。
	if pid, ok := readArtifactLockPid(lockPathOf(ws)); !ok || pid == os.Getpid() {
		t.Fatalf("只读实例改动了别人的锁: pid=%d ok=%v", pid, ok)
	}
}

// 陈旧锁（持有者已死）必须被自动接管：这是用户实际踩到的那条 —— LOCK 里是一个
// 已经不存在的 pid，之后每次「新建画布」都报「另一个窗口正在写入产物库」。
func TestArtifactWriteGateTakesOverDeadLock(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	dead := deadPid(t)
	writeLock(t, ws, dead)

	// 写命令要成功（而不是 READONLY），并且 LOCK 被改成**本进程** pid。
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	if pid, ok := readArtifactLockPid(lockPathOf(ws)); !ok || pid != os.Getpid() {
		t.Fatalf("陈旧锁没有被接管: pid=%d ok=%v（死 pid=%d）", pid, ok, dead)
	}
}

// 内容坏 / 空（用户手改、写到一半被杀）同样按陈旧锁接管，而不是"永久只读"。
func TestArtifactWriteGateTakesOverCorruptLock(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content string
	}{
		{"空文件", ""},
		{"非数字", "not-a-pid\n"},
		{"零", "0\n"},
		{"负数", "-7\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, buf := artifactTestManager(t)
			ws := artifactWorkspaceFixture(t)
			if err := os.MkdirAll(filepath.Dir(lockPathOf(ws)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(lockPathOf(ws), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
				"workspace": ws, "entry": "artifacts/landing/index.html",
			}))
			if pid, ok := readArtifactLockPid(lockPathOf(ws)); !ok || pid != os.Getpid() {
				t.Fatalf("坏锁没有被接管: pid=%d ok=%v", pid, ok)
			}
		})
	}
}

// 本进程 pid → 放行（同一个 bridge 内反复写），且不改动锁。
func TestArtifactWriteGateOwnPidPasses(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	writeLock(t, ws, os.Getpid())
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_rename", map[string]any{
		"workspace": ws, "id": id, "title": "again",
	}))
	if pid, ok := readArtifactLockPid(lockPathOf(ws)); !ok || pid != os.Getpid() {
		t.Fatalf("放行路径改动了锁: pid=%d ok=%v", pid, ok)
	}
}

// 正常退出（shutdownAll → releaseArtifactLocks）：只删**自己的**锁，别的活进程的锁
// 绝不能碰 —— 那是它写索引的依据，删掉等于给第三个实例开门。
func TestReleaseArtifactLocksOnlyRemovesOwn(t *testing.T) {
	m, buf := artifactTestManager(t)
	own := artifactWorkspaceFixture(t)
	other := artifactWorkspaceFixture(t)
	// 两个工作区各发布一次：让版本库实例真的打开（releaseArtifactLocks 要遍历它们）。
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": own, "entry": "artifacts/landing/index.html",
	}))
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": other, "entry": "artifacts/landing/index.html",
	}))
	writeLock(t, own, os.Getpid())
	otherPid := otherLivePid(t)
	writeLock(t, other, otherPid)

	m.releaseArtifactLocks()

	if _, err := os.Stat(lockPathOf(own)); !os.IsNotExist(err) {
		t.Fatalf("退出时没删自己的锁: %v", err)
	}
	if pid, ok := readArtifactLockPid(lockPathOf(other)); !ok || pid != otherPid {
		t.Fatalf("退出时删/改了别人的锁: pid=%d ok=%v（want %d）", pid, ok, otherPid)
	}
	m.artifactMu.Lock()
	n := len(m.artifactStores)
	m.artifactMu.Unlock()
	if n != 0 {
		t.Fatalf("退出后版本库实例还剩 %d 个", n)
	}
}

// lockPathOf 写类命令用的锁文件路径（与 artifactWriteGate 同一口径）。
func lockPathOf(ws string) string {
	return filepath.Join(ws, ".artifacts", artifactLockFile)
}

// writeLock 造一把"别人持有"的锁。
func writeLock(t *testing.T, ws string, pid int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(lockPathOf(ws)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lockPathOf(ws), []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// otherLivePid 起一个真实的子进程当"另一个活着的实例"，测试结束 kill + wait（不留孤儿）。
func otherLivePid(t *testing.T) int {
	t.Helper()
	pid, stop := spawnSleep(t)
	t.Cleanup(stop)
	return pid
}

// deadPid 造一个"确定已经不存在"的 pid：起 sleep → kill → wait，拿到刚被回收的 pid。
func deadPid(t *testing.T) int {
	t.Helper()
	pid, stop := spawnSleep(t)
	stop()
	if artifactPidAlive(pid) {
		t.Skipf("pid %d 回收后立刻被复用，本机无法构造确定的死 pid", pid)
	}
	return pid
}

// spawnSleep 起 `sleep 30` 并返回 pid 与（幂等的）收尾函数。
func spawnSleep(t *testing.T) (int, func()) {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("起不了 sleep 子进程（%v）：本用例需要真实进程", err)
	}
	var once sync.Once
	stop := func() {
		once.Do(func() {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		})
	}
	t.Cleanup(stop)
	return cmd.Process.Pid, stop
}


// 两个工作区的同名产物互不可见（R1 的端到端回归：命令面这一层）。
func TestArtifactCommandsAreWorkspaceScoped(t *testing.T) {
	m, buf := artifactTestManager(t)
	wsA := artifactWorkspaceFixture(t)
	wsB := artifactWorkspaceFixture(t)
	pubA := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": wsA, "entry": "artifacts/landing/index.html",
	}))
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": wsB, "entry": "artifacts/landing/index.html",
	}))
	// wsB 里查 wsA 的 id：版本库分两棵，必须 NOT_FOUND（而不是串读到同名产物）。
	if resp := artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": wsB, "id": pubA["artifact_id"],
	}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("跨工作区读到了别人的产物: %v", resp)
	}
	// 两个工作区各自一个 store 实例。
	m.artifactMu.Lock()
	n := len(m.artifactStores)
	m.artifactMu.Unlock()
	if n != 2 {
		t.Fatalf("产物库实例数 = %d, want 2（按工作区隔离）", n)
	}
}

// store 的 root 必须落在 <ws>/.artifacts（§5.3 布局是磁盘契约）。
func TestArtifactStoreRootIsWorkspaceLocal(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	m.artifactMu.Lock()
	st := m.artifactStores[ws]
	m.artifactMu.Unlock()
	if st == nil {
		t.Fatal("发布后没有建立版本库实例")
	}
	if want := filepath.Join(ws, ".artifacts"); st.Root() != want {
		t.Fatalf("版本库 root = %s, want %s", st.Root(), want)
	}
	// 索引文件与 blob 目录必须真的在磁盘上（不是内存假象）。
	for _, rel := range []string{"index.journal", "blobs", "idx/bypath"} {
		if _, err := os.Stat(filepath.Join(ws, ".artifacts", filepath.FromSlash(rel))); err != nil {
			t.Fatalf("版本库缺 %s: %v", rel, err)
		}
	}
}

// artifact_cmd_get 必须回「这一版的入口 + manifest 键」（P1-6 生命周期）。
//
// 为什么这条要在 Go 侧钉住：Board 节点判「入口已失效」用的是 `entries`，而这个字段是
// **所选版本**的清单 —— 一旦有人把 entries 改成 Latest 的键，钉在旧版的节点就会集体
// 误报（"入口没了"，其实只是新版删了那块板）。entry/entries 与 version 必须同源。
func TestArtifactGetEntryKeysArePerVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)

	get := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{"workspace": ws, "id": id}))
	if get["entry"] != "artifacts/landing/index.html" {
		t.Fatalf("get.entry = %v, want 入口路径", get["entry"])
	}
	entries, ok := get["entries"].([]any)
	if !ok || len(entries) != 2 {
		t.Fatalf("get.entries 应是 2 个键的数组: %#v", get["entries"])
	}
	// 排序是截断确定性的前提（见 manifestKeys 的注释）。
	if entries[0] != "artifacts/landing/app.js" || entries[1] != "artifacts/landing/index.html" {
		t.Fatalf("get.entries 未排序: %v", entries)
	}

	// v2 多一个文件：v1 的 entries 不能被 v2 的清单污染。
	writeArtifactFile(t, ws, "artifacts/landing/extra.css", "body{}")
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	v1 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": ws, "id": id, "version": 1,
	}))
	if v1["version"] != float64(1) {
		t.Fatalf("显式要 v1 却拿到 %v", v1["version"])
	}
	if got, _ := v1["entries"].([]any); len(got) != 2 {
		t.Fatalf("v1 的 entries 应仍是 2 个键: %#v", v1["entries"])
	}
	v2 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{"workspace": ws, "id": id}))
	if got, _ := v2["entries"].([]any); len(got) != 3 {
		t.Fatalf("最新版 entries 应是 3 个键: %#v", v2["entries"])
	}

	// 回收/不存在的版本：仍然是 VERSION_GONE，而不是"空 entries" —— 前端靠这个码判
	// 「版本已回收」，静默回空清单会让节点显示成"入口已失效"，那是另一种误导。
	if resp := artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": ws, "id": id, "version": 99,
	}); artifactCode(resp) != "VERSION_GONE" {
		t.Fatalf("缺版本应回 VERSION_GONE: %v", resp)
	}
}

// manifestKeys：排序 + 上限 + 空清单给空数组（不是 nil，前端直接 .map()）。
func TestManifestKeysSortedAndCapped(t *testing.T) {
	if got := manifestKeys(nil, 10); got == nil || len(got) != 0 {
		t.Fatalf("空 manifest 应回空数组: %#v", got)
	}
	files := map[string]string{
		"artifacts/a/c.html": "",
		"artifacts/a/a.html": "",
		"artifacts/a/b.html": "",
	}
	got := manifestKeys(files, 2)
	if len(got) != 2 || got[0] != "artifacts/a/a.html" || got[1] != "artifacts/a/b.html" {
		t.Fatalf("截断必须先排序再取前 N 条: %v", got)
	}
	if all := manifestKeys(files, 0); len(all) != 3 || all[2] != "artifacts/a/c.html" {
		t.Fatalf("max<=0 应回全量: %v", all)
	}
}
