package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// captureMiniMaxReqBody 起一个兼容端点（httptest，非 api.anthropic.com）捕获请求体。
//
// MiniMax 的 Anthropic 兼容端点支持 adaptive thinking + output_config.effort；
// 但它不是官方端点（compat=true），旧实现把所有 force-on 模型的 thinking 整块省略，
// 于是档位永远发不出去。这里钉住「声明了 compat_adaptive_thinking 的模型才发」。
func captureMiniMaxReqBody(t *testing.T, req *provider.StreamRequest) map[string]any {
	t.Helper()
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"role\":\"assistant\",\"model\":\"x\",\"content\":[],\"usage\":{\"input_tokens\":1}}}\n\n"))
		_, _ = w.Write([]byte("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n"))
		_, _ = w.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	}))
	defer srv.Close()

	p := NewAnthropicProvider(provider.Dependencies{Registry: provider.NewRegistry(), HTTPClient: srv.Client()}, srv.URL, "k")
	if !p.compat {
		t.Fatalf("httptest URL 应判 compat 模式: %s", srv.URL)
	}
	_ = p.Stream(context.Background(), req, func(provider.StreamEvent) error { return nil })
	if body == nil {
		t.Fatal("未捕获到请求体")
	}
	return body
}

func thinkingOf(body map[string]any) map[string]any {
	th, _ := body["thinking"].(map[string]any)
	return th
}

func effortOf(body map[string]any) string {
	oc, _ := body["output_config"].(map[string]any)
	s, _ := oc["effort"].(string)
	return s
}

// TestMiniMaxAdaptiveThinkingCompat MiniMax M4 / M3.1-Flash / M3 在兼容端点上的
// 线上形状（官方文档 https://platform.minimax.io/docs/api-reference/text-anthropic-api）：
//
//   - M4 / M3.1-Flash：always think（disabled = 400），effort 走 output_config.effort；
//   - M3：默认关，adaptive 开启，toggle-only（无 effort）；
//   - 其它兼容端点（Copilot 的 claude-*.x）没有声明 → 仍省略 thinking，不发 adaptive。
func TestMiniMaxAdaptiveThinkingCompat(t *testing.T) {
	msgs := []core.Message{core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "hi"})}
	off := false

	// ① M4：默认（未指定档位）→ adaptive + effort=high；不出现 display（兼容端点不发）
	body := captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "minimax", Model: "MiniMax-M4", Messages: msgs,
	})
	if th := thinkingOf(body); th["type"] != "adaptive" {
		t.Errorf("M4 thinking = %+v, want adaptive", body["thinking"])
	} else if _, has := th["display"]; has {
		t.Errorf("兼容端点不该发 thinking.display（官方扩展字段）: %+v", th)
	}
	if got := effortOf(body); got != "high" {
		t.Errorf("M4 effort = %q, want high（默认档位）", got)
	}

	// ② M4 显式关思考：force-on → 仍 adaptive（发 disabled 会 400）
	body = captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "minimax", Model: "MiniMax-M4",
		Config: &provider.RequestConfig{Thinking: &off}, Messages: msgs,
	})
	if th := thinkingOf(body); th["type"] != "adaptive" {
		t.Errorf("M4 关思考应被忽略（force-on）→ adaptive: %+v", body["thinking"])
	}

	// ③ M3.1-Flash + max 档位 → 原样透传
	body = captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "minimax", Model: "MiniMax-M3.1-Flash",
		Config: &provider.RequestConfig{Effort: provider.ReasoningEffortLevelMax}, Messages: msgs,
	})
	if got := effortOf(body); got != "max" {
		t.Errorf("M3.1-Flash effort = %q, want max", got)
	}

	// ④ Token Plan 预设（另一条 provider 记录）同样生效
	body = captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "minimax-token-plan", Model: "MiniMax-M4",
		Config: &provider.RequestConfig{Effort: provider.ReasoningEffortLevelLow}, Messages: msgs,
	})
	if th := thinkingOf(body); th["type"] != "adaptive" {
		t.Errorf("Token Plan M4 thinking = %+v, want adaptive", body["thinking"])
	}
	if got := effortOf(body); got != "low" {
		t.Errorf("Token Plan M4 effort = %q, want low", got)
	}

	// ⑤ M3：adaptive 开启但没有 effort（toggle-only）
	body = captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "minimax", Model: "MiniMax-M3", Messages: msgs,
	})
	if th := thinkingOf(body); th["type"] != "adaptive" {
		t.Errorf("M3 thinking = %+v, want adaptive", body["thinking"])
	}
	if got := effortOf(body); got != "" {
		t.Errorf("M3 不该发 effort（toggle-only）: %q", got)
	}

	// ⑥ M3 显式关思考：允许，发 disabled
	body = captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "minimax", Model: "MiniMax-M3",
		Config: &provider.RequestConfig{Thinking: &off}, Messages: msgs,
	})
	if th := thinkingOf(body); th["type"] != "disabled" {
		t.Errorf("M3 关思考应发 disabled: %+v", body["thinking"])
	}

	// ⑦ 未声明 compat_adaptive_thinking 的兼容端点（Copilot 的 Claude 模型）：
	// 不发明 adaptive —— 省略 thinking，依赖端点默认。
	body = captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "github-copilot", Model: "claude-sonnet-4.6", Messages: msgs,
	})
	if _, has := body["thinking"]; has {
		t.Errorf("未声明的兼容端点不该发 thinking: %+v", body["thinking"])
	}
	if got := effortOf(body); got != "" {
		t.Errorf("未声明的兼容端点不该发 effort: %q", got)
	}

	// ⑧ 缓存断点：M4/M3.1/M3 用 MiniMax 的**自动前缀缓存**，官方 Messages API 明确
	// 不支持 cache_control（发 markers 会 400）；M2.7 时代的显式缓存仍可发。
	tool := []core.ToolSchema{{Name: "read_file", Parameters: map[string]any{"type": "object"}}}
	for _, model := range []string{"MiniMax-M4", "MiniMax-M3.1-Flash", "MiniMax-M3"} {
		body = captureMiniMaxReqBody(t, &provider.StreamRequest{
			Provider: "minimax", Model: model, Tools: tool, Messages: msgs,
		})
		tools, _ := body["tools"].([]any)
		if len(tools) == 0 {
			t.Fatalf("%s: tools 未发出: %+v", model, body)
		}
		if first, _ := tools[0].(map[string]any); first["cache_control"] != nil {
			t.Errorf("%s：自动缓存模型不得发 cache_control: %+v", model, first)
		}
	}
	body = captureMiniMaxReqBody(t, &provider.StreamRequest{
		Provider: "minimax", Model: "MiniMax-M2.7", Tools: tool, Messages: msgs,
	})
	tools, _ := body["tools"].([]any)
	if len(tools) == 0 {
		t.Fatalf("M2.7: tools 未发出: %+v", body)
	}
	if first, _ := tools[0].(map[string]any); first["cache_control"] == nil {
		t.Errorf("M2.7 仍应支持显式 cache_control 断点: %+v", first)
	}
}
