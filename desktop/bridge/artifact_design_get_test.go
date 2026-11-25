package main

// artifact_design_get_test.go —— 设计系统读命令（D3-A Slice 3，实施计划 §5）的契约。
//
// 覆盖的是**命令面承诺**：
//   - 无选择器 → 全量 tokens + components（六个分类恒在、空数组是 []）；
//   - token / component 选择器 → 只回那一条；三种写法（分类.名 / CSS 变量 / 裸名）；
//   - 失败有码：NOT_FOUND（无产物 / 无文件）、DESIGN_SYSTEM_INVALID、TOKEN_NOT_FOUND、
//     COMPONENT_NOT_FOUND、BAD_REQUEST（两个选择器同时给 / 裸名歧义）；
//   - 发布 fail closed：坏文件让 publish 回 DESIGN_SYSTEM_INVALID，且不落版本；
//   - artifact_cmd_get 带上摘要（其余字段不变）；
//   - 手机白名单默认拒绝（读命令也不在移动端的日常动作里）。

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

const designSystemStudioJSON = `{
  "schema": 1,
  "tokens": {
    "color":   { "bg": "#0f1115", "fg": "#e6e9ef", "sm": "#111111" },
    "spacing": { "sm": "8px", "md": "16px" },
    "radius":  { "md": "8px" },
    "font":    { "body": "14px/1.6 -apple-system" },
    "shadow":  { "card": "0 1px 2px rgba(0,0,0,.2)" },
    "z":       { "modal": 100 }
  },
  "components": [
    { "id": "card", "name": "卡片", "usage": "容器", "props": ["title", "cover"] }
  ]
}`

// designSystemStudioFixture designStudioFixture + 一份设计系统文件。
func designSystemStudioFixture(t *testing.T) string {
	t.Helper()
	root := artifactTestRoot(t)
	ws := designStudioFixture(t)
	writeArtifactFile(t, root, "studio/design-system.json", designSystemStudioJSON)
	return ws
}

// designGet 发一条 artifact_cmd_design_get 并返回原始响应。
func designGet(t *testing.T, m *manager, buf *syncBuf, ws, id string, extra map[string]any) map[string]any {
	t.Helper()
	payload := map[string]any{"workspace": ws, "id": id}
	for k, v := range extra {
		payload[k] = v
	}
	return artifactCall(t, m, buf, "artifact_cmd_design_get", payload)
}

// 无选择器：全量读模型 + 摘要；六个分类恒在、空数组不是 null。
func TestArtifactDesignGetFull(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designSystemStudioFixture(t)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)

	data := artifactRespData(t, designGet(t, m, buf, ws, id, nil))
	if data["artifact_id"] != id || data["schema"] != float64(1) {
		t.Fatalf("信封字段不对: %v", data)
	}
	if data["path"] != "studio/design-system.json" {
		t.Fatalf("path = %v", data["path"])
	}
	if data["token_count"] != float64(9) || data["component_count"] != float64(1) {
		t.Fatalf("计数不对: %v", data)
	}
	if data["truncated"] != false {
		t.Fatalf("小文件不该截断: %v", data)
	}
	if w, ok := data["warnings"].([]any); !ok || len(w) != 0 {
		t.Fatalf("warnings 必须是空数组: %v", data["warnings"])
	}
	tokens, _ := data["tokens"].(map[string]any)
	for _, cat := range artifacts.DesignTokenCategories {
		if tokens[cat] == nil {
			t.Fatalf("分类 %s 缺失（空也要是 {}）: %v", cat, tokens)
		}
	}
	color, _ := tokens["color"].(map[string]any)
	if color["bg"] != "#0f1115" {
		t.Fatalf("color.bg = %v", color["bg"])
	}
	if z, _ := tokens["z"].(map[string]any); z["modal"] != float64(100) {
		t.Fatalf("z.modal 应原样是数字: %v", z["modal"])
	}
	comps, ok := data["components"].([]any)
	if !ok || len(comps) != 1 {
		t.Fatalf("components 不对: %v", data["components"])
	}
	first, _ := comps[0].(map[string]any)
	if first["id"] != "card" || first["name"] != "卡片" {
		t.Fatalf("组件字段不对: %v", first)
	}
	// 摘要 hash 与规范字节一致（缓存口径 §17.9）。
	if data["hash"] != artifacts.DesignSystemHash([]byte(designSystemStudioJSON)) {
		t.Fatalf("hash 不对: %v", data["hash"])
	}
}

// 三种 token 写法都能取到同一条；组件按 id 取。
func TestArtifactDesignGetSelectors(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designSystemStudioFixture(t)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)

	for _, sel := range []string{"color.bg", "--color-bg", "bg"} {
		data := artifactRespData(t, designGet(t, m, buf, ws, id, map[string]any{"token": sel}))
		tok, _ := data["token"].(map[string]any)
		if tok["category"] != "color" || tok["name"] != "bg" || tok["value"] != "#0f1115" {
			t.Fatalf("token(%s) = %v", sel, tok)
		}
		if tok["var"] != "--color-bg" {
			t.Fatalf("var 名不对: %v", tok["var"])
		}
		if data["tokens"] != nil || data["components"] != nil {
			t.Fatalf("单条查询不该回全量: %v", data)
		}
	}
	data := artifactRespData(t, designGet(t, m, buf, ws, id, map[string]any{"component": "card"}))
	comp, _ := data["component"].(map[string]any)
	if comp["id"] != "card" || comp["usage"] != "容器" {
		t.Fatalf("component 查询不对: %v", comp)
	}
}

// 失败路径：每一条都有稳定码。
func TestArtifactDesignGetErrors(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designSystemStudioFixture(t)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)

	// 裸名跨分类重名（color.sm 与 spacing.sm）→ BAD_REQUEST + 候选。
	amb := designGet(t, m, buf, ws, id, map[string]any{"token": "sm"})
	if artifactCode(amb) != "BAD_REQUEST" {
		t.Fatalf("歧义裸名应 BAD_REQUEST，得到 %v", amb)
	}
	cands, _ := amb["data"].(map[string]any)["candidates"].([]any)
	if len(cands) != 2 {
		t.Fatalf("歧义要回候选: %v", amb)
	}
	// 两个选择器同时给 → BAD_REQUEST。
	if r := designGet(t, m, buf, ws, id, map[string]any{"token": "color.bg", "component": "card"}); artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("同时给 token/component 应 BAD_REQUEST: %v", r)
	}
	// 不存在的 token / 组件。
	if r := designGet(t, m, buf, ws, id, map[string]any{"token": "color.nope"}); artifactCode(r) != "TOKEN_NOT_FOUND" {
		t.Fatalf("缺 token 应 TOKEN_NOT_FOUND: %v", r)
	}
	if r := designGet(t, m, buf, ws, id, map[string]any{"component": "nope"}); artifactCode(r) != "COMPONENT_NOT_FOUND" {
		t.Fatalf("缺组件应 COMPONENT_NOT_FOUND: %v", r)
	}
	// 不存在的产物。
	if r := designGet(t, m, buf, ws, "art_00000000", nil); artifactCode(r) != "NOT_FOUND" {
		t.Fatalf("未知产物应 NOT_FOUND: %v", r)
	}
	// 产物在、但根下没有 design-system.json → NOT_FOUND（§17.4）。
	// 全局库：同一个根下 "studio" 可能已被上一个 fixture 写过设计系统文件，先清掉。
	_ = os.Remove(filepath.Join(artifactTestRoot(t), "studio", "design-system.json"))
	plain := designStudioFixture(t)
	pid, _ := publishDesignStudio(t, m, buf, plain, designStudioEntry)
	if r := designGet(t, m, buf, plain, pid, nil); artifactCode(r) != "NOT_FOUND" {
		t.Fatalf("没有设计系统应 NOT_FOUND: %v", r)
	}
	// 非 design 产物（html）→ NOT_FOUND。
	htmlWS, root := artifactWorkspaceFixture(t)
	hpub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": htmlWS, "entry": "landing/index.html",
	}))
	if r := designGet(t, m, buf, htmlWS, hpub["artifact_id"].(string), nil); artifactCode(r) != "NOT_FOUND" {
		t.Fatalf("html 产物应 NOT_FOUND: %v", r)
	}
	// 文件在但坏了 → DESIGN_SYSTEM_INVALID（**不**回退到镜像：坏文件是事实）。
	writeArtifactFile(t, root, "studio/design-system.json", `{"schema":1,"tokens":{"color":{"bg":["#fff"]}}}`)
	r := designGet(t, m, buf, ws, id, nil)
	if artifactCode(r) != "DESIGN_SYSTEM_INVALID" {
		t.Fatalf("坏文件应 DESIGN_SYSTEM_INVALID: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "studio/design-system.json") {
		t.Fatalf("错误里要带路径: %v", r)
	}
}

// 源码缺失时回退 store 镜像（同一份设计系统仍然可读）。
func TestArtifactDesignGetFallsBackToMirror(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designSystemStudioFixture(t)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)
	if err := os.Remove(filepath.Join(artifactTestRoot(t), filepath.FromSlash("studio/design-system.json"))); err != nil {
		t.Fatal(err)
	}
	data := artifactRespData(t, designGet(t, m, buf, ws, id, nil))
	if data["token_count"] != float64(9) {
		t.Fatalf("镜像兜底读不到 token: %v", data)
	}
}

// 发布 fail closed：坏文件 → publish 回 DESIGN_SYSTEM_INVALID，且不落版本。
func TestArtifactPublishDesignSystemInvalidFailsClosed(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := designStudioFixture(t)
	writeArtifactFile(t, root, "studio/design-system.json", `{"schema":2,"tokens":{}}`)
	resp := artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": designStudioEntry, "type": artifacts.TypeDesign,
	})
	if artifactCode(resp) != "DESIGN_SYSTEM_INVALID" {
		t.Fatalf("坏设计系统应让 publish 失败（DESIGN_SYSTEM_INVALID）: %v", resp)
	}
	list := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws}))
	if items, _ := list["items"].([]any); len(items) != 0 {
		t.Fatalf("失败的发布不该留下产物: %v", items)
	}
}

// artifact_cmd_get 带摘要，且其余字段语义不变（非 design 是 null）。
func TestArtifactGetIncludesDesignSystemSummary(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designSystemStudioFixture(t)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)
	get := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{"workspace": ws, "id": id}))
	ref, _ := get["design_system"].(map[string]any)
	if ref == nil {
		t.Fatalf("design_system 摘要缺失: %v", get)
	}
	if ref["schema"] != float64(1) || ref["tokens"] != float64(9) || ref["components"] != float64(1) ||
		ref["path"] != "studio/design-system.json" || ref["hash"] == "" {
		t.Fatalf("摘要字段不对: %v", ref)
	}
	counts, _ := ref["token_counts"].(map[string]any)
	if counts["color"] != float64(3) || counts["z"] != float64(1) {
		t.Fatalf("token_counts 不对: %v", counts)
	}
	// 原有字段仍在（boards/files/versions）。
	if get["boards"] == nil || get["files"] == nil || get["versions"] == nil {
		t.Fatalf("原有字段被改动了: %v", get)
	}

	// 非 design：design_system 为 null，不凭空出现摘要。
	htmlWS, _ := artifactWorkspaceFixture(t)
	hpub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": htmlWS, "entry": "landing/index.html",
	}))
	hget := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": htmlWS, "id": hpub["artifact_id"].(string),
	}))
	if v, ok := hget["design_system"]; !ok || v != nil {
		t.Fatalf("非 design 的 design_system 必须是 null（字段要在，值不编造）: %v", hget["design_system"])
	}
}

// 手机端默认拒绝：白名单是显式允许表，新命令不在里面。
func TestArtifactDesignGetNotAllowedOnMobile(t *testing.T) {
	if mobileAllowedCommands[CmdArtifactDesignGet] {
		t.Fatalf("%s 不该进手机白名单（默认拒绝）", CmdArtifactDesignGet)
	}
}

// 镜像本身也要能被 store 读到（发布 → 读镜像），且非 design 不写。
func TestArtifactDesignSystemMirror(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designSystemStudioFixture(t)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)
	st := artifactOnlyStore(t, m)
	if st == nil {
		t.Fatalf("版本库没有打开")
	}
	b, err := st.ReadDesignSystemMirror(artifacts.ArtifactID(id))
	if err != nil {
		t.Fatalf("ReadDesignSystemMirror: %v", err)
	}
	if string(b) != designSystemStudioJSON {
		t.Fatalf("镜像字节与规范文件不一致")
	}
	// 非 design 产物：镜像不存在。
	htmlWS, _ := artifactWorkspaceFixture(t)
	hpub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": htmlWS, "entry": "landing/index.html",
	}))
	hst := artifactOnlyStore(t, m)
	if _, err := hst.ReadDesignSystemMirror(artifacts.ArtifactID(hpub["artifact_id"].(string))); !errors.Is(err, artifacts.ErrDesignSystemNotFound) {
		t.Fatalf("非 design 不该有镜像，得到 %v", err)
	}
}

// TestArtifactGetDesignSystemSummaryFollowsSelectedVersion 摘要必须跟着抽屉选中的版本走。
//
// a.DesignSystem 是 Latest 的派生缓存；回看 v1 时拿它会把 v2 的 tokens 冒充成 v1 的。
func TestArtifactGetDesignSystemSummaryFollowsSelectedVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := designSystemStudioFixture(t)
	id, v1 := publishDesignStudio(t, m, buf, ws, designStudioEntry)
	v2JSON := `{"schema":1,"tokens":{"color":{"bg":"#ffffff"},"z":{"modal":5}}}`
	writeArtifactFile(t, root, "studio/design-system.json", v2JSON)
	_, v2 := publishDesignStudio(t, m, buf, ws, designStudioEntry)
	if v2 <= v1 {
		t.Fatalf("夹具前提不成立: v1=%d v2=%d", v1, v2)
	}
	get1 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": ws, "id": id, "version": v1,
	}))
	ref1, _ := get1["design_system"].(map[string]any)
	if ref1 == nil || ref1["tokens"] != float64(9) {
		t.Fatalf("v1 摘要被 v2 覆盖了: %v", ref1)
	}
	get2 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": ws, "id": id, "version": v2,
	}))
	ref2, _ := get2["design_system"].(map[string]any)
	if ref2 == nil || ref2["tokens"] != float64(2) {
		t.Fatalf("v2 摘要不对: %v", ref2)
	}
	if ref1["hash"] == ref2["hash"] {
		t.Fatalf("两版 design-system hash 不该相同: %v", ref1)
	}
}
