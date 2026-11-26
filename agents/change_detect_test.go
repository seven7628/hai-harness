package agents

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

// 检测通道测试（设计文档 §8.3.8）。覆盖「工具 hook 看不见的写入」——
// bash 重定向、脚本落盘、rm、mv、外部改写 —— 这些正是 V2 换源的理由（§1.1.1）。
//
// 模拟方式：真实地写/删/改名文件，然后走 CaptureSnapshot → DiffSnapshots →
// absorbChanges → collect 这一条**与生产完全相同**的路径。不 mock 文件系统：
// 这套机制的全部价值就在真实磁盘行为上（mtime 精度、inode、改名），mock 掉等于不测。

// detectHarness 一次「run」的检测现场：根目录 + 开始快照 + 采集器。
type detectHarness struct {
	t    *testing.T
	root string
	snap Snapshot
	col  *artifactCollector
}

func newDetectHarness(t *testing.T) *detectHarness {
	t.Helper()
	root := t.TempDir()
	col := newArtifactCollector(root)
	snap, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("开始快照失败: %v", err)
	}
	return &detectHarness{t: t, root: root, snap: snap, col: col}
}

// observeHook 模拟工具 hook 记录一条归因 delta（write_file/edit_file 的路径）。
func (h *detectHarness) observeHook(path string, created bool, added, removed int, content string) {
	h.t.Helper()
	h.col.observe(&events.ToolResponse{
		Name: "write_file",
		Diff: &core.FileDiff{
			Path:    path,
			Created: created,
			Added:   added,
			Removed: removed,
			Size:    int64(len(content)),
			Lines:   int64(len(content)),
			SHA256:  "hook-hash",
		},
	})
}

// settle 收尾：全树快照 → diff → 吸收 → 汇总（生产路径的等价调用）。
func (h *detectHarness) settle() []core.Artifact {
	h.t.Helper()
	return h.settleWith(SnapshotOpts{})
}

func (h *detectHarness) settleWith(opts SnapshotOpts) []core.Artifact {
	h.t.Helper()
	rescan, err := CaptureSnapshot(h.root, opts)
	if err != nil {
		h.t.Fatalf("收尾快照失败: %v", err)
	}
	h.col.absorbChanges(DiffSnapshots(h.snap, rescan), h.root)
	items, _ := h.col.collect()
	return items
}

func artifactByPath(items []core.Artifact, p string) *core.Artifact {
	for i := range items {
		if items[i].Path == p {
			return &items[i]
		}
	}
	return nil
}

func pathsOf(items []core.Artifact) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Path)
	}
	return out
}

// TestDetectBashRedirectWrite `bash "echo hi > a.html"`：不经过任何工具 hook，必须检出。
func TestDetectBashRedirectWrite(t *testing.T) {
	h := newDetectHarness(t)
	if err := os.WriteFile(filepath.Join(h.root, "a.html"), []byte("<h1>hi</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := h.settle()
	got := artifactByPath(items, "a.html")
	if got == nil {
		t.Fatalf("bash 重定向写入未检出：%v", pathsOf(items))
	}
	if got.Kind != core.ArtifactKindCreated {
		t.Fatalf("新建应为 created：%+v", *got)
	}
	if got.Size == 0 {
		t.Fatalf("size 应以盘为准（非 0）：%+v", *got)
	}
	if got.Lines != 0 {
		t.Fatalf("快照不知道行数，lines 必须是 0（未知）而不是猜值：%+v", *got)
	}
}

// TestDetectScriptWriteUndeclared run_python 未声明 outputs 的写入同样只能靠文件系统发现。
func TestDetectScriptWriteUndeclared(t *testing.T) {
	h := newDetectHarness(t)
	p := filepath.Join(h.root, "artifacts", "site", "style.css")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("body{margin:0}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := h.settle()
	if artifactByPath(items, "artifacts/site/style.css") == nil {
		t.Fatalf("脚本落盘未检出：%v", pathsOf(items))
	}
}

// TestDetectDeleteNotInListing rm 的路径参与判定但不进清单（卡片回答「生成了什么」）。
func TestDetectDeleteNotInListing(t *testing.T) {
	h := newDetectHarness(t)
	doomed := filepath.Join(h.root, "old.html")
	if err := os.WriteFile(doomed, []byte("<html>old</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 开始快照必须包含它（模拟「run 之前就存在的文件」）
	snap, err := CaptureSnapshot(h.root, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	h.snap = snap

	if err := os.Remove(doomed); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.root, "new.html"), []byte("<html>new</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := h.settle()
	if artifactByPath(items, "old.html") != nil {
		t.Fatalf("删除的路径不应进产出清单：%v", pathsOf(items))
	}
	if artifactByPath(items, "new.html") == nil {
		t.Fatalf("同轮的其它新建不应被删除判定影响：%v", pathsOf(items))
	}
}

// TestDetectMoveNotDuplicated mv（同 inode）→ 清单里只有新路径一条。
func TestDetectMoveNotDuplicated(t *testing.T) {
	h := newDetectHarness(t)
	oldPath := filepath.Join(h.root, "draft.html")
	if err := os.WriteFile(oldPath, []byte("<html>v1</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := CaptureSnapshot(h.root, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	h.snap = snap
	if !snap.Entries["draft.html"].HasIno {
		t.Skip("本平台无 (dev,ino)：改名为「删一条 + 增一条」是已知降级（见最终报告的 DEVIATION）")
	}
	if err := os.Rename(oldPath, filepath.Join(h.root, "final.html")); err != nil {
		t.Fatal(err)
	}
	items := h.settle()
	if artifactByPath(items, "draft.html") != nil {
		t.Fatalf("改名后旧路径不应留在清单：%v", pathsOf(items))
	}
	got := artifactByPath(items, "final.html")
	if got == nil {
		t.Fatalf("改名后的新路径应进清单：%v", pathsOf(items))
	}
	if got.Kind != core.ArtifactKindCreated {
		t.Fatalf("moved 折叠后按 created 记：%+v", *got)
	}
}

// TestDetectSameSizeSameMtimeRewrite 同大小同 mtime 的快速改写靠小文件 hash 检出（R11）。
func TestDetectSameSizeSameMtimeRewrite(t *testing.T) {
	h := newDetectHarness(t)
	p := filepath.Join(h.root, "page.md")
	if err := os.WriteFile(p, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := CaptureSnapshot(h.root, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	h.snap = snap

	if err := os.WriteFile(p, []byte("v2\n"), 0o644); err != nil { // 同 3 字节
		t.Fatal(err)
	}
	mt := time.Unix(0, snap.Entries["page.md"].MTime)
	if err := os.Chtimes(p, mt, mt); err != nil {
		t.Fatal(err)
	}
	got := artifactByPath(h.settle(), "page.md")
	if got == nil || got.Kind != core.ArtifactKindModified {
		t.Fatalf("同大小同 mtime 改写未检出：%v", pathsOf(h.settle()))
	}
}

// TestDetectIgnoresNoiseWrite 忽略目录/隐藏文件里的写入不检出（否则 node_modules 会淹没清单）。
func TestDetectIgnoresNoiseWrite(t *testing.T) {
	h := newDetectHarness(t)
	for _, rel := range []string{
		"node_modules/pkg/index.js", "dist/out.html", "build/a.css",
		".venv/lib/x.py", "target/debug/y", "coverage/lcov.info", "out/gen.html",
		".hidden.txt", "tmp.tmp", ".atomic-42.html",
	} {
		p := filepath.Join(h.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("noise"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if items := h.settle(); len(items) != 0 {
		t.Fatalf("忽略表失效：%v", pathsOf(items))
	}
}

// TestDetectWithoutWatcher watcher 起不来（纯快照模式）时仍能检出（R22）。
func TestDetectWithoutWatcher(t *testing.T) {
	h := newDetectHarness(t)
	w, err := NewChangeWatch("", WatchOpts{}) // 空根 = 必定降级
	if err != nil {
		t.Fatalf("降级不应报错: %v", err)
	}
	defer w.Close()
	if !w.Degraded() {
		t.Fatalf("用例前提：应对降级 watcher")
	}
	if err := os.WriteFile(filepath.Join(h.root, "a.html"), []byte("<html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 降级路径的生产行为：opts.OnlyDirs 保持空 → 全树 rescan
	items := h.settleWith(SnapshotOpts{OnlyDirs: w.DirtyDirs()})
	if artifactByPath(items, "a.html") == nil {
		t.Fatalf("纯快照模式未检出：%v", pathsOf(items))
	}
}

// TestDetectEventOverflowFallsBackToFullScan 事件溢出后收尾必须全树 rescan，不能丢改动（R22）。
func TestDetectEventOverflowFallsBackToFullScan(t *testing.T) {
	h := newDetectHarness(t)
	w, err := NewChangeWatch(h.root, WatchOpts{MaxEvents: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	// 写一个工作区深处（未被任何 watch 覆盖也没关系）的文件，制造事件溢出。
	for i := 0; i < 5; i++ {
		p := filepath.Join(h.root, "sub", "f"+string(rune('0'+i))+".html")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("<html>"+string(rune('0'+i))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !w.Degraded() {
		waitFor(t, "事件溢出标记", func() bool { return w.Dropped() })
	}

	opts := SnapshotOpts{}
	if !w.Degraded() && !w.Dropped() {
		opts.OnlyDirs = w.DirtyDirs() // 生产逻辑：只有健康且未溢出才用脏目录
	}
	if opts.OnlyDirs != nil {
		t.Fatalf("溢出/降级后不得只扫脏目录（会漏）：%v", opts.OnlyDirs)
	}
	items := h.settleWith(opts)
	for i := 0; i < 5; i++ {
		rel := "sub/f" + string(rune('0'+i)) + ".html"
		if artifactByPath(items, rel) == nil {
			t.Fatalf("溢出兜底漏了 %s：%v", rel, pathsOf(items))
		}
	}
}

// TestDetectArtifactsDirSelfWrite 写 .artifacts/（版本库）自己不检出自激。
func TestDetectArtifactsDirSelfWrite(t *testing.T) {
	h := newDetectHarness(t)
	p := filepath.Join(h.root, ".artifacts", "versions", "a1", "index.html")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("<html>version</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if items := h.settle(); len(items) != 0 {
		t.Fatalf(".artifacts/ 自身写入不应检出：%v", pathsOf(items))
	}
}

// TestDetectMergesHookAndSnapshot 合并规则：同一路径 hook 与快照各有一条 →
// 一条记录、created 取并集、Added/Removed 保留 hook、size/hash 以盘为准。
func TestDetectMergesHookAndSnapshot(t *testing.T) {
	h := newDetectHarness(t)
	// hook 先记（工具自己报的 ±行数 + 内存里的 size）
	h.observeHook("site/index.html", false, 12, 3, "<html>hook</html>")

	p := filepath.Join(h.root, "site", "index.html")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	disk := "<html>on disk, longer than the hook saw</html>"
	if err := os.WriteFile(p, []byte(disk), 0o644); err != nil {
		t.Fatal(err)
	}

	items := h.settle()
	if len(items) != 1 {
		t.Fatalf("同路径应合并成一条：%v", pathsOf(items))
	}
	got := items[0]
	if got.Added != 12 || got.Removed != 3 {
		t.Fatalf("hook 的 ±行数应保留：%+v", got)
	}
	if got.Size != int64(len(disk)) {
		t.Fatalf("size 应以盘为准：got %d want %d", got.Size, len(disk))
	}
	if got.SHA256 == "hook-hash" {
		t.Fatalf("hash 应以盘为准（快照值覆盖 hook 值）：%+v", got)
	}
	if got.Kind != core.ArtifactKindCreated {
		t.Fatalf("created 取并集：快照判定为新增 → created：%+v", got)
	}
}

// TestDetectHookCreatedWins 反方向：hook 说新建、快照只看到大小变化 → 仍为 created。
func TestDetectHookCreatedWins(t *testing.T) {
	h := newDetectHarness(t)
	p := filepath.Join(h.root, "made.html")
	// 开始快照之后才出现（快照必然判 created），此处让 hook 也说 created，
	// 关键断言是「并集不因两个通道冲突而降级为 modified」。
	h.observeHook("made.html", true, 1, 0, "x")
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := h.settle()
	got := artifactByPath(items, "made.html")
	if got == nil || got.Kind != core.ArtifactKindCreated {
		t.Fatalf("created 应取并集：%+v", items)
	}
}

// TestDetectPathCanonicalization 同一文件的绝对路径 hook 记录与相对路径快照要合成一条。
func TestDetectPathCanonicalization(t *testing.T) {
	h := newDetectHarness(t)
	abs := filepath.Join(h.root, "out", "index.html")
	h.observeHook(abs, false, 5, 0, "<html>") // 模型写的是绝对路径
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte("<html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	items := h.settle()
	if len(items) != 1 {
		t.Fatalf("绝对/相对路径未归一，同一文件落成两条：%v", pathsOf(items))
	}
	if items[0].Path != "out/index.html" {
		t.Fatalf("路径应归一为工作区根相对 posix：%q", items[0].Path)
	}
	if items[0].Added != 5 {
		t.Fatalf("hook 的 ±行数应保留：%+v", items[0])
	}
}

// TestDetectPartialSnapshotKeepsArtifacts partial 快照（超限降级）仍应看见 artifacts/ 内的新产物。
func TestDetectPartialSnapshotKeepsArtifacts(t *testing.T) {
	h := newDetectHarness(t)
	setSnapshotMaxEntries(t, 2)
	for i := 0; i < 8; i++ {
		p := filepath.Join(h.root, "misc", "f"+string(rune('0'+i))+".txt")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := filepath.Join(h.root, "artifacts", "site", "index.html")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("<html>keep</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	rescan, err := CaptureSnapshot(h.root, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if !rescan.Partial {
		t.Fatalf("用例前提：应触发 partial 降级")
	}
	h.col.absorbChanges(DiffSnapshots(h.snap, rescan), h.root)
	items, _ := h.col.collect()
	if artifactByPath(items, "artifacts/site/index.html") == nil {
		t.Fatalf("partial 快照丢了 artifacts/ 内的产物：%v", pathsOf(items))
	}
	for _, it := range items {
		if it.Path != "artifacts/site/index.html" {
			t.Fatalf("partial 快照只应贡献 artifacts/ 前缀的路径：%v", pathsOf(items))
		}
	}
}

// TestCollectCapUnchanged 50 条上限与 schema 不变（§8.3.6 的注）。
func TestCollectCapUnchanged(t *testing.T) {
	h := newDetectHarness(t)
	for i := 0; i < maxArtifacts+10; i++ {
		p := filepath.Join(h.root, "artifacts", "many", "f"+string(rune('a'+i%26))+string(rune('0'+i/26))+".html")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("<html>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rescan, err := CaptureSnapshot(h.root, SnapshotOpts{})
	if err != nil {
		t.Fatal(err)
	}
	h.col.absorbChanges(DiffSnapshots(h.snap, rescan), h.root)
	items, truncated := h.col.collect()
	if len(items) != maxArtifacts || !truncated {
		t.Fatalf("上限/截断标志变了：len=%d truncated=%v", len(items), truncated)
	}
}

// fakeBashTool 模拟「bash 里的重定向/脚本落盘」：**直接写盘**，不返回任何结构化
// Diff（tools 的产物白名单也不会认它）。它是本功能存在的理由：这条写入在 hook
// 通道里完全是隐形的，只有文件系统 diff 能看见。
type fakeBashTool struct {
	root string
	rel  string
	body string
}

func (t fakeBashTool) Name() string                                      { return "bash" } // 与生产同名：写工具窗口按工具名登记
func (t fakeBashTool) Description() string                               { return "write a file directly, like a shell redirect" }
func (t fakeBashTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (t fakeBashTool) CanParallel() bool                                 { return false }
func (t fakeBashTool) ValidParams(context.Context, string, string) error { return nil }
func (t fakeBashTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (t fakeBashTool) Call(context.Context, string, string) (string, error) {
	p := filepath.Join(t.root, filepath.FromSlash(t.rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, []byte(t.body), 0o644); err != nil {
		return "", err
	}
	return "wrote " + t.rel, nil
}
func (t fakeBashTool) AfterCall(context.Context, core.ToolCall) {}

// TestDetectWiringEndToEnd 接线冒烟：走**真实的 RunStream**（不是手工调 DiffSnapshots），
// 确认 AgentEnd.Artifacts 里出现 bash 类工具直写的文件。这条用例守的是 B3 那几行接线
// —「快照拍在 collector 创建处、diff 在 collect 之前」——写错位置的代价是整条发现通道
// 静默失效，而 helper 级单测（diff/absorb）抓不到这种错位。
func TestDetectWiringEndToEnd(t *testing.T) {
	root := t.TempDir()
	p := &mockProvider{rounds: []func(handler func(e provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{
				FinishReason: core.FinishReasonToolCall,
				ToolCalls:    []core.ToolCall{{Id: "c1", Name: "bash", Arguments: `{}`}},
			})
		},
		func(handler func(e provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
		},
	}}

	engine := tools.NewToolEngine(tools.WithMaxParallel(1))
	engine.RegisterTool(context.Background(), fakeBashTool{root: root, rel: "artifacts/page/index.html", body: "<html>shell</html>"})

	loop := NewAgentLoop(
		WithProvider(p),
		WithToolEngine(engine),
		WithModel("mock-model"),
		WithMaxIterations(3),
		WithWorkingDir(root),
	)
	handler, list := collectEvents()
	loop.Run(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "生成页面"})}, handler)

	var end *events.AgentEnd
	for _, e := range *list {
		if ae, ok := e.(*events.AgentEnd); ok {
			end = ae
		}
	}
	if end == nil {
		t.Fatalf("未收到 AgentEnd")
	}
	if artifactByPath(end.Artifacts, "artifacts/page/index.html") == nil {
		t.Fatalf("bash 类工具的直写没进 AgentEnd.Artifacts：%v", pathsOf(end.Artifacts))
	}
}

// captureDetectLog 截获 logArtifactDetect 的输出（它直接写 os.Stderr，见 artifacts.go）。
// 只在这个用例里临时换掉 os.Stderr：包内测试串行执行，且这是唯一一处需要读诊断
// 日志的地方 —— 检测通道的「降级/不完整」只要能观测，就必须有测试钉住，
// 否则「日志里写一句」这种修复下次重构会被悄悄删掉。
func captureDetectLog(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	old := os.Stderr
	os.Stderr = w
	got := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		got <- string(b)
	}()
	fn()
	os.Stderr = old
	_ = w.Close()
	out := <-got
	_ = r.Close()
	return out
}

// TestDetectPartialSnapshotLogged 走**真实的 RunStream**：起始快照被条目上限截断
// （Partial）+ 收尾做全量，是本轮最容易被误读成「这一轮什么都没改」的组合
// （验收报告 §6.3-3 / §6.3-4）。
//
// 要同时成立三件事：
//  1. 既有文件不能变成「本轮新增」（old.Partial 也参与 created 判定）；
//  2. 范围内真实新增仍要在清单里（降级不等于什么都不要）；
//  3. detection 日志必须说明「这一轮没看全」——不新增事件、不改前端契约。
func TestDetectPartialSnapshotLogged(t *testing.T) {
	root := t.TempDir()
	// 开始快照之前就把上限压到 1，并铺好「本来就存在」的文件：
	// 于是起始快照只扫 artifacts/ 且 Partial（>2 万条工作区的真实成因）。
	orig := snapshotMaxEntries
	snapshotMaxEntries = 1
	t.Cleanup(func() { snapshotMaxEntries = orig })
	for _, rel := range []string{"notes.txt", "keep.md"} {
		if err := os.WriteFile(filepath.Join(root, rel), []byte(rel), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	p := &mockProvider{rounds: []func(handler func(e provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{
				FinishReason: core.FinishReasonToolCall,
				ToolCalls:    []core.ToolCall{{Id: "c1", Name: "bash", Arguments: `{}`}},
			})
		},
		func(handler func(e provider.StreamEvent) error) error {
			// 收尾一侧恢复默认上限（= 全量），并在根目录留下一次「外部写入」：
			// 根目录脏 → 收尾走全树，与本用例的前提（起始截断 + 收尾全量）一致。
			snapshotMaxEntries = orig
			_ = os.WriteFile(filepath.Join(root, "late.md"), []byte("late"), 0o644)
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
		},
	}}

	engine := tools.NewToolEngine(tools.WithMaxParallel(1))
	engine.RegisterTool(context.Background(), fakeBashTool{root: root, rel: "artifacts/page/index.html", body: "<html>shell</html>"})

	loop := NewAgentLoop(
		WithProvider(p),
		WithToolEngine(engine),
		WithModel("mock-model"),
		WithMaxIterations(3),
		WithWorkingDir(root),
	)
	handler, list := collectEvents()
	logOut := captureDetectLog(t, func() {
		loop.Run(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "生成页面"})}, handler)
	})

	var end *events.AgentEnd
	for _, e := range *list {
		if ae, ok := e.(*events.AgentEnd); ok {
			end = ae
		}
	}
	if end == nil {
		t.Fatalf("未收到 AgentEnd")
	}
	// ① 范围内真实新增仍在清单里（bash 直写，只有快照通道能看见）。
	if artifactByPath(end.Artifacts, "artifacts/page/index.html") == nil {
		t.Fatalf("artifacts/ 下的真新增被一起牺牲了：%v", pathsOf(end.Artifacts))
	}
	// ② 起始快照没扫到的既有文件不得变成「本轮新增」。
	for _, p := range []string{"notes.txt", "keep.md"} {
		if got := artifactByPath(end.Artifacts, p); got != nil {
			t.Fatalf("起始快照截断后既有文件被误报新增：%s（全部：%v）", p, pathsOf(end.Artifacts))
		}
	}
	// ③ detection 标注必须说明「没看全」。
	if !strings.Contains(logOut, "快照覆盖不完整") || !strings.Contains(logOut, "old.Partial=true") {
		t.Fatalf("快照覆盖不完整没有任何痕迹（上层只能看到一份「干净」清单）：%q", logOut)
	}
}

// fakeReadTool 只读工具：不落盘。用来复现「只读 run + 外部写入」的归属场景。
type fakeReadTool struct{}

func (fakeReadTool) Name() string                                      { return "fake_read" }
func (fakeReadTool) Description() string                               { return "read only, no filesystem writes" }
func (fakeReadTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (fakeReadTool) CanParallel() bool                                 { return false }
func (fakeReadTool) ValidParams(context.Context, string, string) error { return nil }
func (fakeReadTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (fakeReadTool) Call(context.Context, string, string) (string, error) { return "read ok", nil }
func (fakeReadTool) AfterCall(context.Context, core.ToolCall)             {}
