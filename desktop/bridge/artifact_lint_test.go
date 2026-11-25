package main

// artifact_lint_test.go —— tokens lint 命令面（D3-A Slice 4，实施计划 §4）。
//
// 覆盖命令面承诺：只读报告的形状（ok/counts/issues/tokens/warnings）、版本缺省 =
// Latest、非 design 回 UNSUPPORTED、缺版本回 VERSION_GONE、发布/详情带上 lint 摘要，
// 以及手机白名单默认拒绝（新增产物命令不自动对移动端开放）。

import (
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// lintDesignFixture 两块板的 design 产物，home 板带一处硬编码颜色。
func lintDesignFixture(t *testing.T) string {
	t.Helper()
	root := artifactTestRoot(t)
	ws := designStudioFixture(t)
	writeArtifactFile(t, root, "studio/boards/home.html",
		"<!DOCTYPE html>\n<html><body>\n<h1 style=\"color: #ff0000\">Hello</h1>\n</body></html>\n")
	return ws
}

func lintCall(t *testing.T, m *manager, buf *syncBuf, ws, id string, extra map[string]any) map[string]any {
	t.Helper()
	payload := map[string]any{"workspace": ws, "id": id}
	for k, v := range extra {
		payload[k] = v
	}
	return artifactCall(t, m, buf, "artifact_cmd_lint", payload)
}

// TestArtifactLintCommand 只读报告的形状与内容（没有设计系统 → 一条 warning、tokens 是 {}）。
func TestArtifactLintCommand(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := lintDesignFixture(t)
	id, ver := publishDesignStudio(t, m, buf, ws, designStudioEntry)

	data := artifactRespData(t, lintCall(t, m, buf, ws, id, nil))
	if data["artifact_id"] != id || intVal(data, "version", 0) != ver || data["version_id"] == "" {
		t.Fatalf("信封字段不对: %v", data)
	}
	if data["kind"] != artifacts.KindStamp {
		t.Fatalf("kind 应透传版本的 kind: %v", data["kind"])
	}
	if data["ok"] != false {
		t.Fatalf("有 error 时报告的 ok 必须是 false: %v", data)
	}
	counts, _ := data["counts"].(map[string]any)
	if counts["error"] != float64(1) || counts["warn"] != float64(1) {
		t.Fatalf("counts 不对（L1 error + L4 warn）: %v", counts)
	}
	issues, ok := data["issues"].([]any)
	if !ok || len(issues) != 2 {
		t.Fatalf("issues 不对: %v", data["issues"])
	}
	rules := map[string]bool{}
	for _, raw := range issues {
		is, _ := raw.(map[string]any)
		rules[is["rule"].(string)] = true
		if is["file"] != "studio/boards/home.html" || is["line"] == nil || is["snippet"] == nil {
			t.Fatalf("issue 字段不全: %v", is)
		}
	}
	if !rules[artifacts.LintRuleColorLiteral] || !rules[artifacts.LintRuleInlineStyle] {
		t.Fatalf("应同时有 L1 与 L4: %v", rules)
	}
	if boards, _ := data["boards"].([]any); len(boards) != 2 {
		t.Fatalf("boards 应有两块（home/pricing）: %v", data["boards"])
	}
	if data["truncated"] != false {
		t.Fatalf("小产物不该截断: %v", data["truncated"])
	}
	tokens, ok := data["tokens"].(map[string]any)
	if !ok || len(tokens) != 0 {
		t.Fatalf("没有设计系统时 tokens 是空对象: %v", data["tokens"])
	}
	warnings, ok := data["warnings"].([]any)
	if !ok || len(warnings) != 1 {
		t.Fatalf("没有设计系统时只该有一条 warning: %v", data["warnings"])
	}
}

// TestArtifactLintTokens 版本里的 design-system.json 会豁免 token 值（不报 L1/L2/L6）。
func TestArtifactLintTokens(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := designStudioFixture(t)
	writeArtifactFile(t, root, "studio/boards/home.html",
		"<!DOCTYPE html>\n<html><body>\n<h1 style=\"color: var(--color-bg); padding: 16px\">Hello</h1>\n</body></html>\n")
	writeArtifactFile(t, root, "studio/design-system.json",
		`{"schema":1,"tokens":{"color":{"bg":"#0f1115"},"spacing":{"md":"16px"}}}`)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)

	data := artifactRespData(t, lintCall(t, m, buf, ws, id, nil))
	if data["ok"] != true {
		t.Fatalf("token 值与 var() 应全部豁免: %v", data["issues"])
	}
	counts, _ := data["counts"].(map[string]any)
	if counts["error"] != float64(0) || counts["warn"] != float64(1) {
		t.Fatalf("只剩 L4 一条 warn: %v", counts)
	}
	tokens, _ := data["tokens"].(map[string]any)
	if len(tokens) != len(artifacts.DesignTokenCategories) || tokens["color"] != float64(1) {
		t.Fatalf("tokens 应给出六个分类的计数: %v", tokens)
	}
}

// TestArtifactLintErrors 非 design / 缺产物 / 缺版本 / 缺 id 各自的稳定码。
func TestArtifactLintErrors(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "landing/index.html",
	}))
	docID, _ := pub["artifact_id"].(string)

	if resp := lintCall(t, m, buf, ws, docID, nil); resp["ok"] != false || resp["code"] != codeArtifactUnsupported {
		t.Fatalf("非 design 应回 UNSUPPORTED: %v", resp)
	}
	if resp := lintCall(t, m, buf, ws, "art_nope", nil); resp["code"] != codeArtifactNotFound {
		t.Fatalf("缺产物应回 NOT_FOUND: %v", resp)
	}
	designWS := lintDesignFixture(t)
	designID, _ := publishDesignStudio(t, m, buf, designWS, designStudioEntry)
	if resp := lintCall(t, m, buf, designWS, designID, map[string]any{"version": 99}); resp["code"] != codeArtifactVersionGone {
		t.Fatalf("缺版本应回 VERSION_GONE: %v", resp)
	}
	if resp := lintCall(t, m, buf, designWS, "", nil); resp["code"] != codeArtifactBadRequest {
		t.Fatalf("缺 id 应回 BAD_REQUEST: %v", resp)
	}
}

// TestArtifactPublishAndGetCarryLint 发布/详情带 lint 摘要（advisory，不影响发布成功）。
func TestArtifactPublishAndGetCarryLint(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := lintDesignFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": designStudioEntry, "type": artifacts.TypeDesign,
	}))
	id, _ := pub["artifact_id"].(string)
	lint, ok := pub["lint"].(map[string]any)
	if !ok {
		t.Fatalf("design 发布应带 lint 摘要: %v", pub)
	}
	counts, _ := lint["counts"].(map[string]any)
	if counts["error"] != float64(1) {
		t.Fatalf("发布摘要的 counts 不对: %v", lint)
	}
	if lint["truncated"] != false {
		t.Fatalf("truncated 不对: %v", lint)
	}

	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{"workspace": ws, "id": id}))
	gl, ok := data["lint"].(map[string]any)
	if !ok {
		t.Fatalf("artifact_cmd_get 应带 lint 摘要: %v", data["lint"])
	}
	gc, _ := gl["counts"].(map[string]any)
	if gc["error"] != float64(1) {
		t.Fatalf("详情摘要的 counts 不对: %v", gl)
	}

	// 非 design 发布不带 lint（前端不渲染这一块）。
	plain, _ := artifactWorkspaceFixture(t)
	ppub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": plain, "entry": "landing/index.html",
	}))
	if _, has := ppub["lint"]; has {
		t.Fatalf("非 design 发布不该带 lint: %v", ppub)
	}
}

// TestArtifactLintMobileDenied 手机白名单默认拒绝（新增能力要显式加，不能自动开放）。
func TestArtifactLintMobileDenied(t *testing.T) {
	if mobileAllowedCommands[CmdArtifactLint] {
		t.Fatal("artifact_cmd_lint 不该出现在手机白名单里")
	}
}
