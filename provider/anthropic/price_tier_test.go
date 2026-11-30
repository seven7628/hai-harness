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

// TestAnthropicTierUsesTotalInput 跨协议不变量：**上下文阶梯的阈值按总输入判**。
//
// Anthropic 官方语义里 `input_tokens` 只是**未命中**部分，总输入 =
// input_tokens + cache_read + cache_creation；而 OpenAI/Responses 的 prompt_tokens
// 本来就含缓存。finalizeUsage 把两者归一成「总输入」再交给计费 —— 这条不变量如果破了，
// 长上下文档位在 anthropic 协议下会**永远选不中**（阈值按未命中部分比，永远偏小）。
//
// 这是「没有真实客户端也要保证支持」的那一类用例：协议无法联调，就用 fixture 钉住
// 归一后的形状与档位选择。
func TestAnthropicTierUsesTotalInput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":1000}}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
		// 第三方兼容层形状：缓存字段只在 message_delta 回来
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":1000,\"cache_read_input_tokens\":600,\"cache_creation_input_tokens\":400,\"output_tokens\":100}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	reg := provider.NewRegistry()
	reg.Override(provider.ModelInfo{
		Provider: "deepseek", ID: "deepseek-v4-flash",
		Cost: provider.ModelPrice{
			Input: 1, Output: 1,
			Rules: []provider.PriceRule{{
				Match: provider.PriceMatch{MinPromptTokens: 1500}, // 总输入 2000 ≥ 1500 → 命中
				Tier:  &provider.PriceTier{Input: 10, Output: 10},
			}},
		},
	})

	p := NewAnthropicProvider(provider.Dependencies{Registry: reg, HTTPClient: srv.Client()}, srv.URL, "k")
	var end *provider.LLMEndEvent
	err := p.Stream(context.Background(), &provider.StreamRequest{
		Provider: "deepseek", Model: "deepseek-v4-flash",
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
	// 归一：Input 是总输入（1000 未命中 + 600 读 + 400 写）
	if end.Usage.Input != 2000 {
		t.Fatalf("Input = %d, want 2000（总输入口径；阶梯阈值按它判）", end.Usage.Input)
	}
	if end.Usage.Cost.Rule != "tier≥1500" {
		t.Fatalf("Cost.Rule = %q, want tier≥1500（总输入 2000 应命中）", end.Usage.Cost.Rule)
	}
	// 未命中 1000 × 档位价 10 = 10000 µUSD
	if end.Usage.Cost.Input != 10_000 {
		t.Fatalf("输入成本 = %d, want 10000（按档位价 10）", end.Usage.Cost.Input)
	}
}
