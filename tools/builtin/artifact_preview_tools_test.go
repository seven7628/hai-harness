package builtin

// preview_locate / preview_inspect 的契约：没有运行时通道 → PROBE_UNAVAILABLE（不是空结果），
// 有通道 → 表达式里带的是 JSON 编码后的参数（防注入），返回值原样透传。

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func newProbeHarness(t *testing.T, eval func(ctx context.Context, srcPath, expr string) (json.RawMessage, error)) *artifactHarness {
	t.Helper()
	return newArtifactHarnessWithEval(t, eval)
}

// TestPreviewToolsRegistered 两个工具必须真的注册（否则模型看不到 schema）。
func TestPreviewToolsRegistered(t *testing.T) {
	h := newArtifactHarness(t)
	for _, name := range []string{"preview_locate", "preview_inspect"} {
		if _, ok := h.tools[name]; !ok {
			t.Fatalf("缺少工具 %s（NewArtifactTools 没注册）", name)
		}
	}
}

func TestPreviewToolsUnavailableWithoutEval(t *testing.T) {
	h := newProbeHarness(t, nil)
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"preview_locate", map[string]any{"selector": "#hero"}},
		{"preview_inspect", map[string]any{"nid": "n_ab12cd"}},
	} {
		res := h.call(t, tc.tool, tc.args)
		if res["ok"] != false || res["code"] != "PROBE_UNAVAILABLE" {
			t.Fatalf("%s 在没有运行时通道时必须回 PROBE_UNAVAILABLE（不能假装成功）: %v", tc.tool, res)
		}
		if msg, _ := res["message"].(string); !strings.Contains(msg, "打开") {
			t.Fatalf("%s 的提示要告诉模型下一步（先在右栏打开产物）: %q", tc.tool, msg)
		}
	}
}

func TestPreviewToolsPassArgumentsAsJSON(t *testing.T) {
	var gotExpr string
	var gotSrc string
	h := newProbeHarness(t, func(_ context.Context, srcPath, expr string) (json.RawMessage, error) {
		gotExpr = expr
		gotSrc = srcPath
		return json.RawMessage(`{"ok":true,"found":true,"nid":"n_ab12cd","tag":"h1","text":"标题","rect":{"x":1,"y":2,"width":3,"height":4}}`), nil
	})
	// 故意用带引号的 selector：拼接会破表达式，JSON 编码不会。
	res := h.call(t, "preview_locate", map[string]any{
		"selector": `h1[data-x="a b"]`, "src_path": "artifact:art_1@v2",
	})
	if res["ok"] != true || res["nid"] != "n_ab12cd" {
		t.Fatalf("locate 结果不对: %v", res)
	}
	if gotSrc != "artifact:art_1@v2" {
		t.Fatalf("src_path 没透传: %q", gotSrc)
	}
	if !strings.Contains(gotExpr, `"h1[data-x=\"a b\"]"`) {
		t.Fatalf("selector 必须 JSON 编码后拼进表达式（防注入）: %s", gotExpr)
	}
	if !strings.Contains(gotExpr, "querySelector") || !strings.Contains(gotExpr, "data-nid") {
		t.Fatalf("表达式应查 querySelector 并返回 data-nid: %s", gotExpr)
	}

	// inspect：nid 与 selector 都进表达式；白名单属性在脚本里。
	res = h.call(t, "preview_inspect", map[string]any{"nid": "n_ab12cd"})
	if res["ok"] != true {
		t.Fatalf("inspect 结果不对: %v", res)
	}
	if !strings.Contains(gotExpr, `"n_ab12cd"`) || !strings.Contains(gotExpr, "getComputedStyle") {
		t.Fatalf("inspect 表达式不对: %s", gotExpr)
	}
}

func TestPreviewToolsSurfaceEvalErrors(t *testing.T) {
	h := newProbeHarness(t, func(_ context.Context, _, _ string) (json.RawMessage, error) {
		return nil, errors.New("no matching preview view")
	})
	res := h.call(t, "preview_locate", map[string]any{"selector": "#hero"})
	if res["ok"] != false || res["code"] != "PROBE_UNAVAILABLE" {
		t.Fatalf("视图缺失要翻译成可行动的提示（先打开预览）: %v", res)
	}
	h2 := newProbeHarness(t, func(_ context.Context, _, _ string) (json.RawMessage, error) {
		return nil, errors.New("boom: page threw")
	})
	res = h2.call(t, "preview_locate", map[string]any{"selector": "#hero"})
	if res["ok"] != false || res["code"] != "PROBE_FAILED" {
		t.Fatalf("其它失败要原样带回原因: %v", res)
	}
}
