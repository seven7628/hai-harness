package builtin

// artifact_design_tools_test.go —— designsystem_get 的契约（D3-A Slice 3，§17.4 / §17.9）。
//
// 五条承诺：注册与只读声明（plan 模式可见）、无选择器给全量（六个分类恒在）、
// 三种 token 选择器、四类失败码（NOT_FOUND / DESIGN_SYSTEM_INVALID / TOKEN_NOT_FOUND /
// COMPONENT_NOT_FOUND）、以及"发布坏文件 fail closed"对工具发布路径同样成立。

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

const toolDesignSystemJSON = `{
  "schema": 1,
  "tokens": {
    "color":   { "bg": "#0f1115", "sm": "#111111" },
    "spacing": { "sm": "8px", "md": "16px" },
    "z":       { "modal": 100 }
  },
  "components": [
    { "id": "card", "name": "卡片", "usage": "容器", "props": ["title"] }
  ]
}`

// designHarness 一份可发布的 design 产物（入口页 + design.json + 一块画板 + 设计系统）。
func designHarness(t *testing.T) (*artifactHarness, string) {
	t.Helper()
	h := newArtifactHarness(t)
	h.write(t, "artifacts/studio/index.html", "<!DOCTYPE html><html><body>cover</body></html>")
	h.write(t, "artifacts/studio/design.json", `{"schema":1,"default_board":"home"}`)
	h.write(t, "artifacts/studio/boards/home.html", "<!DOCTYPE html>\n<html><body>\n<h1>Hello</h1>\n</body></html>\n")
	h.write(t, "artifacts/studio/design-system.json", toolDesignSystemJSON)
	res := h.call(t, "artifact_publish", map[string]any{
		"entry": "artifacts/studio/boards/home.html", "type": artifacts.TypeDesign,
	})
	if res["ok"] != true {
		t.Fatalf("publish design failed: %v", res)
	}
	id, _ := res["artifact_id"].(string)
	if id == "" {
		t.Fatalf("publish 没回 artifact_id: %v", res)
	}
	return h, id
}

// 工具必须注册，且声明为只读 + plan 安全（写类工具在 plan 模式必须不可见）。
func TestDesignSystemGetRegisteredAndReadOnly(t *testing.T) {
	h := newArtifactHarness(t)
	tl, ok := h.tools["designsystem_get"]
	if !ok {
		t.Fatalf("缺少工具 designsystem_get（NewArtifactTools 没注册）")
	}
	ro, okRO := tl.(interface{ ReadOnly() bool })
	if !okRO || !ro.ReadOnly() {
		t.Fatalf("designsystem_get 必须声明 ReadOnly")
	}
	ps, okPS := tl.(interface{ PlanSafe() bool })
	if !okPS || !ps.PlanSafe() {
		t.Fatalf("designsystem_get 必须 PlanSafe（plan 模式下可见）")
	}
}

// 无选择器：全量 tokens + components；六个分类恒在、warnings 是 []。
func TestDesignSystemGetFull(t *testing.T) {
	h, id := designHarness(t)
	res := h.call(t, "designsystem_get", map[string]any{"artifact_id": id})
	if res["ok"] != true {
		t.Fatalf("designsystem_get failed: %v", res)
	}
	if res["artifact_id"] != id || res["schema"] != float64(1) {
		t.Fatalf("信封不对: %v", res)
	}
	if res["path"] != "artifacts/studio/design-system.json" {
		t.Fatalf("path = %v", res["path"])
	}
	if res["token_count"] != float64(5) || res["component_count"] != float64(1) {
		t.Fatalf("计数不对: %v", res)
	}
	if res["truncated"] != false {
		t.Fatalf("小文件不该截断: %v", res)
	}
	if w, ok := res["warnings"].([]any); !ok || len(w) != 0 {
		t.Fatalf("warnings 必须是空数组: %v", res["warnings"])
	}
	tokens, _ := res["tokens"].(map[string]any)
	for _, cat := range artifacts.DesignTokenCategories {
		if tokens[cat] == nil {
			t.Fatalf("分类 %s 缺失（空也要是 {}）: %v", cat, tokens)
		}
	}
	if z, _ := tokens["z"].(map[string]any); z["modal"] != float64(100) {
		t.Fatalf("z.modal 应原样是数字: %v", z["modal"])
	}
	if comps, ok := res["components"].([]any); !ok || len(comps) != 1 {
		t.Fatalf("components 不对: %v", res["components"])
	}
}

// 选择器：分类.名 / CSS 变量 / 裸名；组件按 id。
func TestDesignSystemGetSelectors(t *testing.T) {
	h, id := designHarness(t)
	for _, sel := range []string{"color.bg", "--color-bg", "bg"} {
		res := h.call(t, "designsystem_get", map[string]any{"artifact_id": id, "token": sel})
		tok, _ := res["token"].(map[string]any)
		if res["ok"] != true || tok["name"] != "bg" || tok["var"] != "--color-bg" {
			t.Fatalf("token(%s) = %v", sel, res)
		}
		if res["tokens"] != nil || res["components"] != nil {
			t.Fatalf("单条查询不该回全量: %v", res)
		}
	}
	res := h.call(t, "designsystem_get", map[string]any{"artifact_id": id, "component": "card"})
	comp, _ := res["component"].(map[string]any)
	if res["ok"] != true || comp["id"] != "card" {
		t.Fatalf("component 查询不对: %v", res)
	}
}

// 失败路径：每一条都有稳定码（与 bridge 逐字相同）。
func TestDesignSystemGetErrors(t *testing.T) {
	h, id := designHarness(t)

	// 跨分类重名（color.sm 与 spacing.sm）→ 歧义 INVALID_ARG + 候选。
	amb := h.call(t, "designsystem_get", map[string]any{"artifact_id": id, "token": "sm"})
	if amb["ok"] != false || amb["code"] != codeInvalidArg {
		t.Fatalf("歧义裸名应 INVALID_ARG: %v", amb)
	}
	if cands, _ := amb["candidates"].([]any); len(cands) != 2 {
		t.Fatalf("歧义要回候选: %v", amb)
	}
	// 两个选择器同时给 → INVALID_ARG。
	if r := h.call(t, "designsystem_get", map[string]any{"artifact_id": id, "token": "color.bg", "component": "card"}); r["code"] != codeInvalidArg {
		t.Fatalf("同时给 token/component 应 INVALID_ARG: %v", r)
	}
	// 空 artifact_id → INVALID_ARG。
	if r := h.call(t, "designsystem_get", map[string]any{}); r["code"] != codeInvalidArg {
		t.Fatalf("缺 artifact_id 应 INVALID_ARG: %v", r)
	}
	// 不存在的 token / 组件。
	if r := h.call(t, "designsystem_get", map[string]any{"artifact_id": id, "token": "color.nope"}); r["code"] != codeTokenNotFound {
		t.Fatalf("缺 token 应 TOKEN_NOT_FOUND: %v", r)
	}
	if r := h.call(t, "designsystem_get", map[string]any{"artifact_id": id, "component": "nope"}); r["code"] != codeComponentNotFound {
		t.Fatalf("缺组件应 COMPONENT_NOT_FOUND: %v", r)
	}
	// 不存在的产物 → NOT_FOUND。
	if r := h.call(t, "designsystem_get", map[string]any{"artifact_id": "art_00000000"}); r["code"] != codeNotFound {
		t.Fatalf("未知产物应 NOT_FOUND: %v", r)
	}
	// 产物在、没有设计系统 → NOT_FOUND（文案要说清是"没有文件"）。
	h.write(t, "artifacts/plain/index.html", "<h1>hi</h1>")
	pub := h.call(t, "artifact_publish", map[string]any{"entry": "artifacts/plain/index.html"})
	plainID, _ := pub["artifact_id"].(string)
	r := h.call(t, "designsystem_get", map[string]any{"artifact_id": plainID})
	if r["code"] != codeNotFound {
		t.Fatalf("html 产物应 NOT_FOUND: %v", r)
	}
	if msg, _ := r["message"].(string); !strings.Contains(msg, "not a design artifact") {
		t.Fatalf("文案要说清原因: %v", msg)
	}
	// 文件坏了 → DESIGN_SYSTEM_INVALID（读路径同样 fail closed）。
	h.write(t, "artifacts/studio/design-system.json", `{"schema":1,"tokens":{"color":{"bg":["#fff"]}}}`)
	bad := h.call(t, "designsystem_get", map[string]any{"artifact_id": id})
	if bad["code"] != codeDesignSystemInvalid {
		t.Fatalf("坏文件应 DESIGN_SYSTEM_INVALID: %v", bad)
	}
	if msg, _ := bad["message"].(string); !strings.Contains(msg, "artifacts/studio/design-system.json") {
		t.Fatalf("错误里要带路径: %v", msg)
	}
}

// 工具发布路径同样 fail closed：坏设计系统让 artifact_publish 回 DESIGN_SYSTEM_INVALID。
func TestDesignSystemPublishFailsClosedFromTool(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/studio/index.html", "<!DOCTYPE html><html><body>cover</body></html>")
	h.write(t, "artifacts/studio/design.json", `{"schema":1}`)
	h.write(t, "artifacts/studio/boards/home.html", "<!DOCTYPE html>\n<html><body>\n<h1>x</h1>\n</body></html>\n")
	h.write(t, "artifacts/studio/design-system.json", `{"schema":9,"tokens":{}}`)
	res := h.call(t, "artifact_publish", map[string]any{
		"entry": "artifacts/studio/boards/home.html", "type": artifacts.TypeDesign,
	})
	if res["ok"] != false || res["code"] != codeDesignSystemInvalid {
		t.Fatalf("坏设计系统应让 publish 失败（DESIGN_SYSTEM_INVALID）: %v", res)
	}
}
