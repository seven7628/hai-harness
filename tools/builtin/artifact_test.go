package builtin

// 产物 Agent 工具的单测（Artifacts V2 §6.1 / §6.3 / §6.4 / §6.5 / §28.2-1）。
//
// 覆盖的是**协议行为**而不是实现细节：正常发布、四类失败码、幂等短路、promote 不覆盖、
// edit 的唯一匹配/三种错误码/上限、source_get 越界、source_find 空结果、plan 模式可见性。
// 每条断言都对应规格里的一句可观测承诺 —— 改实现时这些句子必须仍然成立。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/agents"
	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/tools"
)

// artifactHarness 一个工作区 + 已打开的版本库 + 六个工具。
type artifactHarness struct {
	// root 是**全局产物根**（源码与版本库都在这下面，entry 全局相对）。
	// ws 是工作区根（只给 `.scratch`：promote 的来源）。
	root  string
	ws    string
	store *artifacts.Store
	tools map[string]tools.Tool
	deps  ArtifactDeps
}

func newArtifactHarness(t *testing.T) *artifactHarness {
	t.Helper()
	return newArtifactHarnessWithEval(t, nil)
}

// newArtifactHarnessWithEval 同 newArtifactHarness，但注入运行时求值通道
// （preview_locate / preview_inspect 需要它；nil = 没有通道，工具应回 PROBE_UNAVAILABLE）。
func newArtifactHarnessWithEval(t *testing.T, eval func(ctx context.Context, srcPath, expr string) (json.RawMessage, error)) *artifactHarness {
	t.Helper()
	root := t.TempDir()
	ws := t.TempDir()
	st, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	h := &artifactHarness{
		root:  root,
		ws:    ws,
		store: st,
		tools: map[string]tools.Tool{},
		deps: ArtifactDeps{
			Root:          ws,
			ArtifactsRoot: root,
			WSKey:         ws,
			Store:         st,
			Session:       func() string { return "s-1" },
			Eval:          eval,
		},
	}
	for _, tl := range NewArtifactTools(h.deps) {
		h.tools[tl.Name()] = tl
	}
	return h
}

// write 在工作区里落一个文件（自动建父目录）。
func (h *artifactHarness) write(t *testing.T, rel, content string) {
	t.Helper()
	abs := filepath.Join(h.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeScratch 在工作区（不是全局根）里落一个草稿文件（promote 的来源）。
func (h *artifactHarness) writeScratch(t *testing.T, rel, content string) {
	t.Helper()
	abs := filepath.Join(h.ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// call 调一个工具并解出 JSON 结果对象。
func (h *artifactHarness) call(t *testing.T, name string, args map[string]any) map[string]any {
	t.Helper()
	tl := h.tools[name]
	if tl == nil {
		t.Fatalf("tool %s not built", name)
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, cerr := tl.Call(context.Background(), name, string(raw))
	if cerr != nil {
		t.Fatalf("%s returned Go error %v (protocol says never throw)", name, cerr)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("%s result is not JSON: %q", name, out)
	}
	return res
}

func (h *artifactHarness) publishOK(t *testing.T, entry string) map[string]any {
	t.Helper()
	res := h.call(t, "artifact_publish", map[string]any{"entry": entry})
	if res["ok"] != true {
		t.Fatalf("publish %s failed: %v", entry, res)
	}
	return res
}

// TestArtifactPublishClosureAndResult §6.3：闭包 = 入口所在目录的常规文件（跳过噪声），
// 响应必须带 closure:"phase1-dir" 与版本三件套。
func TestArtifactPublishClosureAndResult(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "report/index.html", "<h1>hi</h1>")
	h.write(t, "report/style.css", "body{}")
	h.write(t, "report/app.js", "1")
	h.write(t, "report/.DS_Store", "junk")
	h.write(t, "report/index.html.bak", "junk")
	h.write(t, "report/shared/util.css", "nested") // 子目录：Phase 1 不收
	h.write(t, "other/x.html", "other")            // 别的产物：不收

	res := h.publishOK(t, "report/index.html")
	if res["closure"] != "phase1-dir" {
		t.Fatalf("closure = %v, want phase1-dir", res["closure"])
	}
	if got := res["files"]; got != float64(3) {
		t.Fatalf("files = %v, want 3 (index.html + style.css + app.js)", got)
	}
	if res["artifact_id"] == "" || res["version_id"] == "" {
		t.Fatalf("result must carry artifact_id/version_id: %v", res)
	}
	if got := res["version"]; got != float64(1) {
		t.Fatalf("first publish version = %v, want 1", got)
	}
}

// TestArtifactPublishIdempotent §6.3 步骤 3.5：同内容重复 publish 不新建版本。
func TestArtifactPublishIdempotent(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "p/index.html", "same")
	first := h.publishOK(t, "p/index.html")
	second := h.publishOK(t, "p/index.html")
	if first["version_id"] != second["version_id"] {
		t.Fatalf("version_id changed on identical republish: %v vs %v", first["version_id"], second["version_id"])
	}
	if first["version"] != second["version"] {
		t.Fatalf("version bumped on identical republish: %v -> %v", first["version"], second["version"])
	}
	// 内容变了才允许新版本。
	h.write(t, "p/index.html", "changed")
	third := h.publishOK(t, "p/index.html")
	if third["version"] != float64(2) {
		t.Fatalf("content change must create v2, got %v", third["version"])
	}
}

// TestArtifactPublishEntryGuards ENTRY_MISSING / ENTRY_OUTSIDE 两条输入闸门。
func TestArtifactPublishEntryGuards(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "p/index.html", "x")

	cases := []struct {
		name  string
		entry string
		code  string
	}{
		{"不存在的入口", "p/nope.html", codeEntryMissing},
		{"不在产物区", "index.html", codeEntryOutside},
		{"点头逃出产物区", "../secret.html", codeEntryOutside},
		{"绝对路径越界", "/etc/hosts", codeEntryOutside},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := h.call(t, "artifact_publish", map[string]any{"entry": c.entry})
			if res["ok"] != false {
				t.Fatalf("want ok=false, got %v", res)
			}
			if res["code"] != c.code {
				t.Fatalf("code = %v, want %s (message=%v)", res["code"], c.code, res["message"])
			}
			if res["message"] == "" {
				t.Fatal("失败必须带一句人话（§6.2）")
			}
		})
	}
}

// TestArtifactPromoteNeverOverwrites NOT_IN_SCRATCH / TARGET_EXISTS。
func TestArtifactPromoteNeverOverwrites(t *testing.T) {
	h := newArtifactHarness(t)
	h.writeScratch(t, ".scratch/draft/index.html", "<p>draft</p>")
	h.writeScratch(t, ".scratch/draft/a.css", "x")

	out := h.call(t, "artifact_promote", map[string]any{"from": "p/index.html"})
	if out["code"] != codeNotInScratch {
		t.Fatalf("from outside .scratch/ → %v, want NOT_IN_SCRATCH", out["code"])
	}

	res := h.call(t, "artifact_promote", map[string]any{"from": ".scratch/draft"})
	if res["ok"] != true {
		t.Fatalf("promote failed: %v", res)
	}
	if _, err := os.Stat(filepath.Join(h.root, "draft", "index.html")); err != nil {
		t.Fatalf("promoted file missing: %v", err)
	}

	again := h.call(t, "artifact_promote", map[string]any{"from": ".scratch/draft"})
	if again["code"] != codeTargetExists {
		t.Fatalf("second promote → %v, want TARGET_EXISTS", again["code"])
	}
}

// TestArtifactEditRules §6.4：唯一匹配 + 三种错误码 + edits 上限 + 成功即新版本。
func TestArtifactEditRules(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "doc/index.html", "<h1>Hello</h1>\n<p>Hello</p>\n<p>World</p>")
	pub := h.publishOK(t, "doc/index.html")
	id := pub["artifact_id"].(string)
	base := int(pub["version"].(float64))

	// 0 次匹配 → OLD_STR_NOT_FOUND
	res := h.call(t, "artifact_edit", map[string]any{
		"artifact_id": id, "base_version": base,
		"edits": []map[string]any{{"file": "index.html", "old_str": "Absent", "new_str": "x"}},
	})
	if res["code"] != codeOldStrNotFound {
		t.Fatalf("0 matches → %v, want OLD_STR_NOT_FOUND", res["code"])
	}

	// >1 次匹配 → OLD_STR_NOT_UNIQUE
	res = h.call(t, "artifact_edit", map[string]any{
		"artifact_id": id, "base_version": base,
		"edits": []map[string]any{{"file": "index.html", "old_str": "Hello", "new_str": "x"}},
	})
	if res["code"] != codeOldStrNotUnique {
		t.Fatalf("2 matches → %v, want OLD_STR_NOT_UNIQUE", res["code"])
	}

	// 超过 20 条 → EDITS_TOO_MANY
	edits := make([]map[string]any, 0, maxArtifactEditOps+1)
	for i := 0; i <= maxArtifactEditOps; i++ {
		edits = append(edits, map[string]any{"file": "index.html", "old_str": "World", "new_str": "W"})
	}
	res = h.call(t, "artifact_edit", map[string]any{"artifact_id": id, "base_version": base, "edits": edits})
	if res["code"] != codeEditsTooMany {
		t.Fatalf("%d edits → %v, want EDITS_TOO_MANY", len(edits), res["code"])
	}

	// 成功：唯一匹配 → 源码改完再 publish，版本 +1
	res = h.call(t, "artifact_edit", map[string]any{
		"artifact_id": id, "base_version": base,
		"edits": []map[string]any{{"file": "index.html", "old_str": "<p>World</p>", "new_str": "<p>Earth</p>"}},
	})
	if res["ok"] != true {
		t.Fatalf("edit failed: %v", res)
	}
	if res["version"] != float64(base+1) {
		t.Fatalf("version = %v, want %d", res["version"], base+1)
	}
	src, err := os.ReadFile(filepath.Join(h.root, "doc", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if want := "<p>Earth</p>"; !containsStr(string(src), want) {
		t.Fatalf("source not written before publish: %q", string(src))
	}

	// 过期 base（内容已变）→ VERSION_CONFLICT + current_version
	res = h.call(t, "artifact_edit", map[string]any{
		"artifact_id": id, "base_version": base,
		"edits": []map[string]any{{"file": "index.html", "old_str": "Earth", "new_str": "Mars"}},
	})
	if res["code"] != codeVersionConflict {
		t.Fatalf("stale base → %v, want VERSION_CONFLICT", res["code"])
	}
	if res["current_version"] != float64(base+1) {
		t.Fatalf("VERSION_CONFLICT must carry current_version, got %v", res)
	}
}

// TestArtifactEditUnsupportedForReact §6.4 例外：*.tsx/*.jsx 不走字符串替换。
func TestArtifactEditUnsupportedForReact(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "app/index.tsx", "export default () => null")
	pub := h.publishOK(t, "app/index.tsx")
	res := h.call(t, "artifact_edit", map[string]any{
		"artifact_id": pub["artifact_id"], "base_version": pub["version"],
		"edits": []map[string]any{{"file": "index.tsx", "old_str": "null", "new_str": "1"}},
	})
	if res["code"] != codeUnsupported {
		t.Fatalf("react edit → %v, want UNSUPPORTED", res["code"])
	}
}

// TestArtifactRefsGetEmptyNilsInjection 无注入（nil）= 空列表，不是报错。
func TestArtifactRefsGetEmptyNilsInjection(t *testing.T) {
	h := newArtifactHarness(t)
	res := h.call(t, "artifact_refs_get", map[string]any{})
	if res["ok"] != true {
		t.Fatalf("refs_get failed: %v", res)
	}
	refs, okArr := res["refs"].([]any)
	if !okArr || len(refs) != 0 {
		t.Fatalf("refs = %v, want empty array", res["refs"])
	}
}

// TestArtifactRefsGetPassesSessionRefs 注入后必须原样投影，且带会话 id。
func TestArtifactRefsGetPassesSessionRefs(t *testing.T) {
	h := newArtifactHarness(t)
	var gotSID string
	h.deps.Refs = func(sid string) []SelectionRef {
		gotSID = sid
		return []SelectionRef{{ArtifactID: "art_1", VersionID: "v1", Kind: "element", Selector: "#hero"}}
	}
	for _, tl := range NewArtifactTools(h.deps) {
		h.tools[tl.Name()] = tl
	}
	res := h.call(t, "artifact_refs_get", map[string]any{})
	if gotSID != "s-1" {
		t.Fatalf("Refs got session %q, want s-1", gotSID)
	}
	refs := res["refs"].([]any)
	if len(refs) != 1 {
		t.Fatalf("refs = %v", refs)
	}
	first := refs[0].(map[string]any)
	if first["artifact_id"] != "art_1" || first["version_id"] != "v1" || first["selector"] != "#hero" {
		t.Fatalf("ref projection mismatch: %v", first)
	}
}

// TestSourceGetRanges source_get：正常片段 + 越界 OUT_OF_RANGE + 产物区外拒绝。
func TestSourceGetRanges(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "s/index.html", "l1\nl2\nl3\nl4")

	res := h.call(t, "source_get", map[string]any{"path": "s/index.html", "line": 2, "context_lines": 1})
	if res["ok"] != true {
		t.Fatalf("source_get failed: %v", res)
	}
	if res["snippet"] != "l1\nl2\nl3" {
		t.Fatalf("snippet = %q", res["snippet"])
	}
	if res["total_lines"] != float64(4) {
		t.Fatalf("total_lines = %v", res["total_lines"])
	}

	res = h.call(t, "source_get", map[string]any{"path": "s/index.html", "line": 99})
	if res["code"] != codeOutOfRange {
		t.Fatalf("line 99 → %v, want OUT_OF_RANGE", res["code"])
	}

	res = h.call(t, "source_get", map[string]any{"path": "README.md", "line": 1})
	if res["code"] != codeEntryOutside {
		t.Fatalf("outside artifacts/ → %v, want ENTRY_OUTSIDE", res["code"])
	}
}

// TestSourceFindCandidates source_find：命中 ≤5 + 空结果是成功而非错误。
func TestSourceFindCandidates(t *testing.T) {
	h := newArtifactHarness(t)
	for i := 0; i < 8; i++ {
		h.write(t, filepath.ToSlash(filepath.Join("many", namespaced(i))), "needle here\n")
	}
	res := h.call(t, "source_find", map[string]any{"query": "needle"})
	if res["ok"] != true {
		t.Fatalf("source_find failed: %v", res)
	}
	cands := res["candidates"].([]any)
	if len(cands) != maxArtifactSourceFindCandidates {
		t.Fatalf("candidates = %d, want %d", len(cands), maxArtifactSourceFindCandidates)
	}
	if res["truncated"] != true {
		t.Fatalf("8 matches must report truncated=true: %v", res)
	}

	empty := h.call(t, "source_find", map[string]any{"query": "no-such-text-anywhere"})
	if empty["ok"] != true {
		t.Fatalf("empty result must still be ok:true, got %v", empty)
	}
	if got := empty["candidates"].([]any); len(got) != 0 {
		t.Fatalf("candidates = %v, want empty", got)
	}
}

// TestArtifactToolsPlanVisibility §6.5 第 2/3 道闸门：写类在 plan 模式不可见，
// 只读三个可见（用 agents.PlanMode 的真实判据断言，而不是自己复述规则）。
func TestArtifactToolsPlanVisibility(t *testing.T) {
	h := newArtifactHarness(t)
	plan := agents.PlanMode()

	readOnly := map[string]bool{
		"artifact_export":   true,
		"artifact_refs_get": true,
		"source_get":        true,
		"source_find":       true,
	}
	writers := []string{"artifact_publish", "artifact_promote", "artifact_edit"}

	for _, name := range writers {
		tl := h.tools[name]
		if tl == nil {
			t.Fatalf("tool %s not built", name)
		}
		if plan.AllowTool(tl) {
			t.Fatalf("plan 模式不得看见写类工具 %s", name)
		}
		if _, ok := tl.(agents.PlanSafeTool); ok && tl.(agents.PlanSafeTool).PlanSafe() {
			t.Fatalf("写类工具 %s 不得声明 PlanSafe", name)
		}
	}
	for name := range readOnly {
		tl := h.tools[name]
		if tl == nil {
			t.Fatalf("tool %s not built", name)
		}
		if !plan.AllowTool(tl) {
			t.Fatalf("plan 模式必须看见只读工具 %s", name)
		}
		ps, isPlanSafe := tl.(agents.PlanSafeTool)
		if !isPlanSafe || !ps.PlanSafe() {
			t.Fatalf("只读工具 %s 必须声明 PlanSafe", name)
		}
	}
}

// TestArtifactToolsCallableFromScript §6.5 第 4 道闸门：六个都可被 CodeMode 脚本调用。
func TestArtifactToolsCallableFromScript(t *testing.T) {
	h := newArtifactHarness(t)
	for name, tl := range h.tools {
		if !tools.CallableFromScript(tl) {
			t.Fatalf("%s 必须可被脚本调用（exposure=direct）", name)
		}
		if !tools.DeclaredToModel(tl) {
			t.Fatalf("%s 必须声明给模型", name)
		}
		if got := tools.ToolExposureOf(tl); got != tools.ExposureDirect {
			t.Fatalf("%s exposure = %v, want direct", name, got)
		}
	}
}

// TestArtifactExportHTML §16：读类工具导出的是**版本快照**，落在
// <ws>/.artifacts/exports/，且 HTML 已剥离预览宿主的注入痕迹。
func TestArtifactExportHTML(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "report/index.html", `<!doctype html>
<html><head><link rel="stylesheet" href="style.css"></head>
<body><h1>Report</h1>
<div data-src="report/index.html" data-nid="n_ab12cd"></div>
<script src="/__inspector.js"></script></body></html>`)
	h.write(t, "report/style.css", "h1{color:#333}")
	pub := h.publishOK(t, "report/index.html")
	id, _ := pub["artifact_id"].(string)
	if id == "" {
		t.Fatalf("publish 没有返回 artifact_id: %v", pub)
	}
	// 发布后改源码：导出必须仍取快照（§16.2 约束 1）。
	h.write(t, "report/index.html", "<h1>CHANGED</h1>")

	res := h.call(t, "artifact_export", map[string]any{"artifact_id": id, "format": "html"})
	if res["ok"] != true {
		t.Fatalf("export failed: %v", res)
	}
	path, _ := res["path"].(string)
	// 全局库：exports 在全局根下，且按 `<id>-v<N>/` 分子目录（跨工作区同名标题不互相覆盖）。
	wantDir := filepath.Join(h.root, "exports", fmt.Sprintf("%s-v1", id))
	if !filepath.IsAbs(path) || filepath.Dir(path) != wantDir {
		t.Fatalf("path = %q, want absolute path under %q", path, wantDir)
	}
	if res["format"] != "html" || res["version"] != float64(1) {
		t.Fatalf("回执字段不对: %v", res)
	}
	warns, ok := res["warnings"].([]any)
	if !ok || len(warns) != 0 {
		t.Fatalf("warnings 必须是空数组（不是 null）: %#v", res["warnings"])
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if res["bytes"] != float64(len(b)) || len(b) == 0 {
		t.Fatalf("bytes = %v, file = %d", res["bytes"], len(b))
	}
	got := string(b)
	if !strings.Contains(got, "Report") || strings.Contains(got, "CHANGED") {
		t.Fatalf("导出的不是发布时的快照:\n%s", got)
	}
	for _, banned := range []string{"data-src", "data-nid", "__inspector"} {
		if strings.Contains(got, banned) {
			t.Fatalf("导出的 HTML 仍含注入痕迹 %q:\n%s", banned, got)
		}
	}
	if !strings.Contains(got, "h1{color:#333") {
		t.Fatalf("本地样式没有内联:\n%s", got)
	}
}

// TestArtifactExportErrors 工具面的失败形状：{ok:false, code, message}，
// 三个协议码必须是 UNSUPPORTED / VERSION_GONE / ARTIFACT_NOT_FOUND。
func TestArtifactExportErrors(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "report/index.html", "<h1>hi</h1>")
	pub := h.publishOK(t, "report/index.html")
	id, _ := pub["artifact_id"].(string)

	cases := []struct {
		name string
		args map[string]any
		code string
	}{
		{"不支持的格式", map[string]any{"artifact_id": id, "format": "pdf"}, codeUnsupported},
		{"版本已回收", map[string]any{"artifact_id": id, "version": 99, "format": "html"}, codeVersionGone},
		{"未知产物", map[string]any{"artifact_id": "art_00000000", "format": "html"}, codeArtifactNotFound},
		{"缺少 format", map[string]any{"artifact_id": id}, codeInvalidArg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := h.call(t, "artifact_export", tc.args)
			if res["ok"] != false {
				t.Fatalf("应失败却成功了: %v", res)
			}
			if res["code"] != tc.code {
				t.Fatalf("code = %v, want %s (res=%v)", res["code"], tc.code, res)
			}
			if msg, _ := res["message"].(string); msg == "" {
				t.Fatalf("失败结果缺 message: %v", res)
			}
		})
	}
}

func namespaced(i int) string {
	return "f" + string(rune('a'+i)) + ".html"
}

func containsStr(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (haystack == needle ||
		len(needle) == 0 || indexOf(haystack, needle) >= 0)
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}

// TestArtifactPublishDesignRecursiveAndStamped D3-A Slice 1：design 的发布走
// 递归闭包 + stamping，非 design 仍然只收入口目录（两条口径同一份实现）。
//
// 为什么在工具层再钉一遍：bridge 与工具是两个调用点，闭包口径分叉的表现是
// "Agent 发布的画板打不开 CSS、用户点发布的正常"——单看任何一侧都测不出来。
func TestArtifactPublishDesignRecursiveAndStamped(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "studio/index.html", "<!DOCTYPE html><html><body><div id=\"cover\">c</div></body></html>")
	h.write(t, "studio/design.json", `{"schema":1,"default_board":"home"}`)
	h.write(t, "studio/boards/home.html", "<!DOCTYPE html><html><body><h1 class=\"hero\">Hi</h1></body></html>")
	h.write(t, "studio/boards/assets/app.css", "body{}")
	h.write(t, "studio/node_modules/x.js", "junk")

	res := h.call(t, "artifact_publish", map[string]any{
		"entry": "studio/boards/home.html", "type": artifacts.TypeDesign,
	})
	if res["ok"] != true {
		t.Fatalf("design publish failed: %v", res)
	}
	if res["closure"] != "design-recursive" {
		t.Fatalf("closure = %v，want design-recursive", res["closure"])
	}
	if res["kind"] != artifacts.KindStamp {
		t.Fatalf("首次发布应分配 nid（kind=stamp），得到 %v", res["kind"])
	}
	// 入口页 + design.json + 一块板 + css = 4（node_modules 不收）。
	if got := res["files"]; got != float64(4) {
		t.Fatalf("files = %v，want 4（递归产物根）", got)
	}
	// 版本 blob 带 data-nid，磁盘不带。
	id := artifacts.ArtifactID(res["artifact_id"].(string))
	ver := int(res["version"].(float64))
	blob, err := h.store.ReadVersionFile(id, ver, "studio/boards/home.html")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob), "data-nid=") {
		t.Fatalf("版本 blob 里没有 data-nid:\n%s", blob)
	}
	disk, err := os.ReadFile(filepath.Join(h.root, "studio", "boards", "home.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(disk), "data-nid=") {
		t.Fatalf("stamp 写到了磁盘源码上:\n%s", disk)
	}

	// artifact_edit 改**画板**（入口在产物根的另一条路径上）：编辑范围是产物根。
	edited := h.call(t, "artifact_edit", map[string]any{
		"artifact_id":  string(id),
		"base_version": ver,
		"edits": []any{map[string]any{
			"file":    "boards/home.html",
			"old_str": `class="hero">Hi<`,
			"new_str": `class="hero">Hi v2<`,
		}},
	})
	if edited["ok"] != true {
		t.Fatalf("artifact_edit 改画板失败: %v", edited)
	}
	if int(edited["version"].(float64)) != ver+1 {
		t.Fatalf("改稿应产生新版本: %v", edited["version"])
	}
}
