package anthropic

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// TestAssistantBlocksPreserveInterleavedThinking 流解析必须保留 thinking / text /
// tool_use 的**原始顺序**与逐块 signature（MiniMax M4/M3.1 的 interleaved thinking：
// 工具调用之间继续思考；官方文档要求把 response.content 原样回传）。
func TestAssistantBlocksPreserveInterleavedThinking(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		write := func(s string) { fmt.Fprint(w, s) }
		write("event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"role\":\"assistant\",\"model\":\"MiniMax-M4\",\"content\":[],\"usage\":{\"input_tokens\":10}}}\n\n")
		write("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"first\",\"signature\":\"sig-1\"}}\n\n")
		write("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"-more\"}}\n\n")
		write("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"call_1\",\"name\":\"bash\",\"input\":{}}}\n\n")
		write("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"command\\\":\\\"pwd\\\"}\"}}\n\n")
		write("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"second\",\"signature\":\"sig-2\"}}\n\n")
		write("event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":3,\"content_block\":{\"type\":\"text\",\"text\":\"done\"}}\n\n")
		write("event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":5}}\n\n")
		write("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	p := NewAnthropicProvider(provider.Dependencies{Registry: provider.NewRegistry(), HTTPClient: srv.Client()}, srv.URL, "k")
	var end *provider.LLMEndEvent
	err := p.Stream(context.Background(), &provider.StreamRequest{
		Provider: "minimax", Model: "MiniMax-M4",
		Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
	}, func(e provider.StreamEvent) error {
		if v, ok := e.(provider.LLMEndEvent); ok {
			ev := v
			end = &ev
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if end == nil {
		t.Fatal("未收到 LLMEndEvent")
	}
	want := []struct{ typ, text, sig string }{
		{"thinking", "first-more", "sig-1"},
		{"tool_use", "", ""},
		{"thinking", "second", "sig-2"},
		{"text", "done", ""},
	}
	if len(end.AssistantBlocks) != len(want) {
		t.Fatalf("blocks = %d, want %d: %+v", len(end.AssistantBlocks), len(want), end.AssistantBlocks)
	}
	for i, w := range want {
		b := end.AssistantBlocks[i]
		if b.Type != w.typ || (w.text != "" && b.Text != w.text) || (w.sig != "" && b.Signature != w.sig) {
			t.Errorf("block[%d] = %+v, want type=%s text=%q sig=%q", i, b, w.typ, w.text, w.sig)
		}
	}
	if end.AssistantBlocks[1].ToolCallID != "call_1" || end.AssistantBlocks[1].ToolArguments != `{"command":"pwd"}` {
		t.Errorf("tool_use block = %+v", end.AssistantBlocks[1])
	}

	// 回放：同一模型 + 全签名 → 按原顺序输出（thinking, tool_use, thinking, text）。
	msgs := []core.Message{{
		Role: core.Assistant, Model: "MiniMax-M4",
		AssistantBlocks: end.AssistantBlocks,
	}}
	_, out := translateMessages(msgs, "MiniMax-M4")
	if len(out) != 1 || len(out[0].Content) != 4 {
		t.Fatalf("回放块数 = %d, want 4: %+v", len(out), out)
	}
	if out[0].Content[0].OfThinking == nil || out[0].Content[0].OfThinking.Signature != "sig-1" {
		t.Errorf("首块应为 thinking sig-1: %+v", out[0].Content[0])
	}
	if out[0].Content[1].OfToolUse == nil || out[0].Content[1].OfToolUse.ID != "call_1" {
		t.Errorf("第二块应为 tool_use call_1: %+v", out[0].Content[1])
	}
	if out[0].Content[2].OfThinking == nil || out[0].Content[2].OfThinking.Thinking != "second" {
		t.Errorf("第三块应为 second thinking: %+v", out[0].Content[2])
	}
	if out[0].Content[3].OfText == nil || out[0].Content[3].OfText.Text != "done" {
		t.Errorf("第四块应为 text done: %+v", out[0].Content[3])
	}
}

// TestAssistantBlocksFallbackWithoutSignature 缺 signature 时不得原样回放 thinking
// （严格端点会 400）；回退到扁平路径，仅保留文本与工具调用。
func TestAssistantBlocksFallbackWithoutSignature(t *testing.T) {
	msgs := []core.Message{{
		Role: core.Assistant, Model: "MiniMax-M4",
		Content: []core.Content{{Type: "text", Content: "done"}},
		AssistantBlocks: []core.AssistantBlock{
			{Type: "thinking", Text: "unsigned"},
			{Type: "text", Text: "done"},
		},
	}}
	_, out := translateMessages(msgs, "MiniMax-M4")
	if len(out) != 1 || len(out[0].Content) != 1 || out[0].Content[0].OfText == nil {
		t.Fatalf("应回退为单个 text 块，got %+v", out)
	}
}
