package builtin

// artifact_lint_tools_test.go —— artifact_lint 的契约（D3-A Slice 4，实施计划 §4）。
//
// 五条承诺：注册且只读/plan 可见；报告平铺返回（`ok` 表示"没有问题"，不是"调用成功"）；
// 设计系统的 token 值与 var() 被豁免；非 design / 缺产物 / 缺版本有稳定码；
// 发布响应带 lint 摘要（advisory）。

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// lintHarness 发布一份 design 产物（画板正文与设计系统由参数给）。
func lintHarness(t *testing.T, board, ds string) (*artifactHarness, string) {
	t.Helper()
	h := newArtifactHarness(t)
	h.write(t, "artifacts/studio/index.html", "<!DOCTYPE html><html><body>cover</body></html>")
	h.write(t, "artifacts/studio/design.json", `{"schema":1,"default_board":"home"}`)
	h.write(t, "artifacts/studio/boards/home.html", board)
	if ds != "" {
		h.write(t, "artifacts/studio/design-system.json", ds)
	}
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

// 工具必须注册，且只读 + plan 安全。
func TestArtifactLintRegisteredAndReadOnly(t *testing.T) {
	h := newArtifactHarness(t)
	tl, ok := h.tools["artifact_lint"]
	if !ok {
		t.Fatalf("缺少工具 artifact_lint（NewArtifactTools 没注册）")
	}
	ro, okRO := tl.(interface{ ReadOnly() bool })
	if !okRO || !ro.ReadOnly() {
		t.Fatalf("artifact_lint 必须声明 ReadOnly")
	}
	ps, okPS := tl.(interface{ PlanSafe() bool })
	if !okPS || !ps.PlanSafe() {
		t.Fatalf("artifact_lint 必须 PlanSafe（plan 模式下可见）")
	}
}

// 报告平铺：ok=false 表示"发现了 error"，仍然是一次成功的调用（没有 code 字段）。
func TestArtifactLintReportsIssues(t *testing.T) {
	h, id := lintHarness(t, "<!DOCTYPE html>\n<html><body>\n<h1 style=\"color: #ff0000\">Hi</h1>\n</body></html>\n", "")
	res := h.call(t, "artifact_lint", map[string]any{"artifact_id": id})
	if _, has := res["code"]; has {
		t.Fatalf("lint 报告不该带失败码（这是一次成功的检查）: %v", res)
	}
	if res["ok"] != false {
		t.Fatalf("有 error 时 ok 必须是 false: %v", res)
	}
	if res["artifact_id"] != id || res["boards"] == nil || res["tokens"] == nil {
		t.Fatalf("报告头部字段不全: %v", res)
	}
	counts, _ := res["counts"].(map[string]any)
	if counts["error"] != float64(1) || counts["warn"] != float64(1) {
		t.Fatalf("counts 不对: %v", counts)
	}
	issues, _ := res["issues"].([]any)
	if len(issues) != 2 {
		t.Fatalf("应报 L1+L4: %v", res["issues"])
	}
	var l1 map[string]any
	for _, raw := range issues {
		is, _ := raw.(map[string]any)
		if is["rule"] == artifacts.LintRuleColorLiteral {
			l1 = is
		}
	}
	if l1 == nil || l1["severity"] != artifacts.LintSeverityError {
		t.Fatalf("必须有一条 L1 error: %v", issues)
	}
	warnings, _ := res["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "no design system") {
		t.Fatalf("没有设计系统时只该有一条 warning: %v", res["warnings"])
	}
}

// token 值与 var() 豁免：干净的版本 ok=true。
func TestArtifactLintCleanWithTokens(t *testing.T) {
	h, id := lintHarness(t,
		"<!DOCTYPE html>\n<html><body>\n<h1 style=\"color: var(--color-bg); padding: 16px\">Hi</h1>\n</body></html>\n",
		`{"schema":1,"tokens":{"color":{"bg":"#0f1115"},"spacing":{"md":"16px"}}}`)
	res := h.call(t, "artifact_lint", map[string]any{"artifact_id": id})
	if res["ok"] != true {
		t.Fatalf("token 值与 var() 应全部豁免: %v", res["issues"])
	}
	tokens, _ := res["tokens"].(map[string]any)
	if len(tokens) != len(artifacts.DesignTokenCategories) {
		t.Fatalf("六个分类恒在: %v", tokens)
	}
}

// 失败码：缺产物 / 非 design / 缺版本 / 缺参数。
func TestArtifactLintToolErrors(t *testing.T) {
	h, id := lintHarness(t, "<!DOCTYPE html>\n<html><body>\n<h1>Hi</h1>\n</body></html>\n", "")

	if res := h.call(t, "artifact_lint", map[string]any{"artifact_id": "art_nope"}); res["code"] != codeArtifactNotFound {
		t.Fatalf("缺产物应回 ARTIFACT_NOT_FOUND: %v", res)
	}
	if res := h.call(t, "artifact_lint", map[string]any{"artifact_id": id, "version": 99}); res["code"] != codeVersionGone {
		t.Fatalf("缺版本应回 VERSION_GONE: %v", res)
	}
	if res := h.call(t, "artifact_lint", map[string]any{}); res["code"] != codeInvalidArg {
		t.Fatalf("缺 artifact_id 应回 INVALID_ARG: %v", res)
	}

	plain := newArtifactHarness(t)
	plain.write(t, "artifacts/landing/index.html", "<h1>hello</h1>")
	pub := plain.call(t, "artifact_publish", map[string]any{"entry": "artifacts/landing/index.html"})
	if pub["ok"] != true {
		t.Fatalf("publish html failed: %v", pub)
	}
	docID, _ := pub["artifact_id"].(string)
	if res := plain.call(t, "artifact_lint", map[string]any{"artifact_id": docID}); res["code"] != codeUnsupported {
		t.Fatalf("非 design 应回 UNSUPPORTED: %v", res)
	}
}

// 发布响应带 lint 摘要（advisory：发布本身仍然 ok=true）。
func TestArtifactPublishCarriesLint(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/studio/index.html", "<!DOCTYPE html><html><body>cover</body></html>")
	h.write(t, "artifacts/studio/design.json", `{"schema":1,"default_board":"home"}`)
	h.write(t, "artifacts/studio/boards/home.html",
		"<!DOCTYPE html>\n<html><body>\n<h1 style=\"margin: 8px\">Hi</h1>\n</body></html>\n")
	res := h.call(t, "artifact_publish", map[string]any{
		"entry": "artifacts/studio/boards/home.html", "type": artifacts.TypeDesign,
	})
	if res["ok"] != true {
		t.Fatalf("lint 有问题也不能让发布失败: %v", res)
	}
	lint, ok := res["lint"].(map[string]any)
	if !ok {
		t.Fatalf("design 发布应带 lint 摘要: %v", res)
	}
	counts, _ := lint["counts"].(map[string]any)
	if counts["warn"] != float64(2) { // L2（8px）+ L4（style 属性）
		t.Fatalf("lint counts 不对: %v", lint)
	}
	if lint["truncated"] != false {
		t.Fatalf("truncated 不对: %v", lint)
	}
}
