package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// Anthropic 兼容端点（new-api 转译层，实测 t.100credit.cn·brgroup）的两个事实：
//   - 响应里的 thinking 块**不带 signature**（Anthropic 官方才签）；
//   - 端点不按我们的选择默认思考，只有请求体带 thinking/effort 才生效。
//
// 上游是 OpenAI 协议的 DeepSeek/MiMo（RequiresReasoningContent 族），工具调用轮要求把
// 推理回传；此前实现在 signature 上直接丢光历史 reasoning，并把 thinking 参数整块省略。

const compatDeepSeekModel = "deepseek-v4.1-flash-1214"

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// minimalAnthropicSSE 最小可消费的 Messages 流（纯文本、正常结束）。
func minimalAnthropicSSE() string {
	return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"role\":\"assistant\",\"model\":\"x\",\"content\":[],\"usage\":{\"input_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
}

// captureCompatReqBody 起一个非官方端点（httptest，compat 模式）捕获一次 Stream 的请求体。
func captureCompatReqBody(t *testing.T, req *provider.StreamRequest) map[string]any {
	t.Helper()
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, minimalAnthropicSSE())
	}))
	defer srv.Close()
	p := NewAnthropicProvider(provider.Dependencies{Registry: provider.NewRegistry(), HTTPClient: srv.Client()}, srv.URL, "k")
	if !p.compat {
		t.Fatalf("httptest URL 应判 compat 模式: %s", srv.URL)
	}
	if err := p.Stream(context.Background(), req, func(provider.StreamEvent) error { return nil }); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if body == nil {
		t.Fatal("未捕获到请求体")
	}
	return body
}

// captureOfficialReqBody 用注入的 RoundTripper 模拟 api.anthropic.com（compat=false）并捕获请求体。
func captureOfficialReqBody(t *testing.T, req *provider.StreamRequest) map[string]any {
	t.Helper()
	var body map[string]any
	rt := rtFunc(func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(minimalAnthropicSSE())),
			Request:    r,
		}, nil
	})
	p := NewAnthropicProvider(provider.Dependencies{
		Registry:   provider.NewRegistry(),
		HTTPClient: &http.Client{Transport: rt},
	}, "https://api.anthropic.com", "k")
	if p.compat {
		t.Fatal("api.anthropic.com 应判官方端点（compat=false）")
	}
	if err := p.Stream(context.Background(), req, func(provider.StreamEvent) error { return nil }); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if body == nil {
		t.Fatal("未捕获到请求体")
	}
	return body
}

// assistantBlocksOf 取请求体里第 2 条消息（assistant）的 content 块。
func assistantBlocksOf(t *testing.T, body map[string]any) []map[string]any {
	t.Helper()
	msgs, _ := body["messages"].([]any)
	if len(msgs) < 2 {
		t.Fatalf("请求体缺 assistant 消息: %v", body["messages"])
	}
	am, _ := msgs[1].(map[string]any)
	raw, _ := am["content"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, b := range raw {
		if m, ok := b.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// unsignedThinkingHistory 复刻 brgroup 会话里的历史形状：assistant 消息有 Reasoning 与
// AssistantBlocks(thinking 无 signature + tool_use)，Content 是 engines 写的空 text 块。
func unsignedThinkingHistory(model string) []core.Message {
	return []core.Message{
		core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "inspect"}),
		{
			Role:      core.Assistant,
			Model:     model,
			Reasoning: "previous chain of thought",
			Content:   []core.Content{{Type: core.ContentTypeText, Content: ""}},
			AssistantBlocks: []core.AssistantBlock{
				{Type: "thinking", Text: "previous chain of thought"},
				{Type: "tool_use", ToolCallID: "call_1", ToolName: "bash", ToolArguments: `{"command":"ls"}`},
			},
			ToolCalls: []core.ToolCall{{Id: "call_1", Name: "bash", Arguments: `{"command":"ls"}`}},
		},
		core.NewToolMessage("call_1", "ok"),
	}
}

func findBlock(blocks []map[string]any, typ string) map[string]any {
	for _, b := range blocks {
		if b["type"] == typ {
			return b
		}
	}
	return nil
}

// TestCompatReplaysUnsignedThinking 兼容端点 + RequiresReasoningContent 模型：无 signature
// 的 thinking 块必须按原顺序回传（上游 DeepSeek 工具轮要求 reasoning 回传）；同时不得
// 把空 text 块发出去。
func TestCompatReplaysUnsignedThinking(t *testing.T) {
	body := captureCompatReqBody(t, &provider.StreamRequest{
		Provider: "brgroup", Model: compatDeepSeekModel,
		Messages: unsignedThinkingHistory(compatDeepSeekModel),
	})
	blocks := assistantBlocksOf(t, body)
	if len(blocks) != 2 {
		t.Fatalf("assistant 块数 = %d, want 2（thinking + tool_use）: %v", len(blocks), blocks)
	}
	th := blocks[0]
	if th["type"] != "thinking" || th["thinking"] != "previous chain of thought" {
		t.Errorf("首块应为回传的 thinking: %v", th)
	}
	if _, has := th["signature"]; has {
		t.Errorf("无 signature 的 thinking 不应发空 signature 字段: %v", th)
	}
	if blocks[1]["type"] != "tool_use" || blocks[1]["name"] != "bash" {
		t.Errorf("第二块应为 tool_use bash: %v", blocks[1])
	}
	for _, b := range blocks {
		if b["type"] == "text" && b["text"] == "" {
			t.Errorf("空 text 块不应进入请求体: %v", blocks)
		}
	}
}

// TestCompatReplaysUnsignedThinkingFlatFallback 旧消息（无 AssistantBlocks，只有
// Reasoning）走扁平路径时同样要回传无 signature 的 thinking。
func TestCompatReplaysUnsignedThinkingFlatFallback(t *testing.T) {
	msgs := []core.Message{
		core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "inspect"}),
		{
			Role:      core.Assistant,
			Model:     compatDeepSeekModel,
			Reasoning: "legacy chain of thought",
			ToolCalls: []core.ToolCall{{Id: "call_1", Name: "bash", Arguments: `{"command":"ls"}`}},
		},
		core.NewToolMessage("call_1", "ok"),
	}
	body := captureCompatReqBody(t, &provider.StreamRequest{
		Provider: "brgroup", Model: compatDeepSeekModel, Messages: msgs,
	})
	blocks := assistantBlocksOf(t, body)
	if th := findBlock(blocks, "thinking"); th == nil || th["thinking"] != "legacy chain of thought" {
		t.Fatalf("扁平回退路径应回传 thinking: %v", blocks)
	}
}

// TestCompatUnsignedThinkingNeedsReasoningRequirement 非 deepseek/mimo 族（Copilot 的
// Claude 代理）保持原行为：无 signature 的 thinking 不回放（不扩大放宽面）。
func TestCompatUnsignedThinkingNeedsReasoningRequirement(t *testing.T) {
	const model = "claude-sonnet-4.6"
	body := captureCompatReqBody(t, &provider.StreamRequest{
		Provider: "github-copilot", Model: model,
		Messages: unsignedThinkingHistory(model),
	})
	blocks := assistantBlocksOf(t, body)
	if th := findBlock(blocks, "thinking"); th != nil {
		t.Fatalf("未声明 RequiresReasoningContent 的兼容端点不应回放无 signature thinking: %v", blocks)
	}
	if findBlock(blocks, "tool_use") == nil {
		t.Fatalf("tool_use 应保留: %v", blocks)
	}
}

// TestOfficialAnthropicThinkingReplay 官方端点行为不变：
//   - 无 signature 的 thinking 不回放（严格校验）；
//   - 有 signature 的 thinking 连同 signature 原样回放；
//   - 空 text 块不发送。
func TestOfficialAnthropicThinkingReplay(t *testing.T) {
	const model = "claude-opus-4-7"
	msgs := unsignedThinkingHistory(model)
	body := captureOfficialReqBody(t, &provider.StreamRequest{
		Provider: "anthropic", Model: model, Messages: msgs,
	})
	blocks := assistantBlocksOf(t, body)
	if th := findBlock(blocks, "thinking"); th != nil {
		t.Errorf("官方端点不得回放无 signature 的 thinking: %v", th)
	}
	for _, b := range blocks {
		if b["type"] == "text" && b["text"] == "" {
			t.Errorf("空 text 块不应进入请求体: %v", blocks)
		}
	}

	msgs[1].AssistantBlocks[0].Signature = "sig-1"
	body = captureOfficialReqBody(t, &provider.StreamRequest{
		Provider: "anthropic", Model: model, Messages: msgs,
	})
	th := findBlock(assistantBlocksOf(t, body), "thinking")
	if th == nil || th["signature"] != "sig-1" || th["thinking"] != "previous chain of thought" {
		t.Errorf("官方端点有 signature 的 thinking 应原样回放: %v", th)
	}
}

// TestCompatDeepSeekSendsThinkingConfig 兼容端点上的 RequiresReasoningContent 模型：
// thinking 开关/档位不得被静默丢弃 —— 请求体发 thinking.enabled + budget_tokens，
// 档位映射到 output_config.effort（不带 display 扩展）；关思考仍发 disabled；
// 未声明 RequiresReasoningContent 的兼容端点维持省略。
func TestCompatDeepSeekSendsThinkingConfig(t *testing.T) {
	msgs := []core.Message{core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "hi"})}
	for _, tc := range []struct {
		effort provider.ReasoningEffortLevel
		want   string
	}{
		{provider.ReasoningEffortLevelLow, "low"},
		{provider.ReasoningEffortLevelHigh, "high"},
		{provider.ReasoningEffortLevelMax, "max"},
	} {
		body := captureCompatReqBody(t, &provider.StreamRequest{
			Provider: "brgroup", Model: compatDeepSeekModel, Messages: msgs,
			Config: &provider.RequestConfig{Effort: tc.effort},
		})
		th, ok := body["thinking"].(map[string]any)
		if !ok || th["type"] != "enabled" {
			t.Fatalf("%s: 兼容 DeepSeek 端点应发 thinking.type=enabled, got %v", tc.effort, body["thinking"])
		}
		if _, has := th["display"]; has {
			t.Errorf("%s: 兼容端点不应发 thinking.display: %v", tc.effort, th)
		}
		if budget, _ := th["budget_tokens"].(float64); budget < 1024 {
			t.Errorf("%s: budget_tokens = %v, want >= 1024", tc.effort, th["budget_tokens"])
		}
		oc, _ := body["output_config"].(map[string]any)
		if oc["effort"] != tc.want {
			t.Errorf("%s: output_config.effort = %v, want %q", tc.effort, oc["effort"], tc.want)
		}
	}

	off := false
	body := captureCompatReqBody(t, &provider.StreamRequest{
		Provider: "brgroup", Model: compatDeepSeekModel, Messages: msgs,
		Config: &provider.RequestConfig{Thinking: &off},
	})
	if th, _ := body["thinking"].(map[string]any); th["type"] != "disabled" {
		t.Errorf("关思考应仍发 thinking.type=disabled: %v", body["thinking"])
	}

	body = captureCompatReqBody(t, &provider.StreamRequest{
		Provider: "github-copilot", Model: "claude-sonnet-4.6", Messages: msgs,
		Config: &provider.RequestConfig{Effort: provider.ReasoningEffortLevelMax},
	})
	if _, has := body["thinking"]; has {
		t.Errorf("未声明 RequiresReasoningContent 的兼容端点不应发 thinking: %v", body["thinking"])
	}
	if _, has := body["output_config"]; has {
		t.Errorf("未声明 RequiresReasoningContent 的兼容端点不应发 output_config: %v", body["output_config"])
	}
}
