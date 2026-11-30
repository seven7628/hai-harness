package anthropic

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// TestAnthropicServiceTierEchoDrivesPricing Anthropic 的档位回显能进计费。
//
// 两个协议的 service_tier **同名不同义**（OpenAI 是价格档，Anthropic 是「允不允许走
// 优先容量」），所以请求侧我们从不发这个字段（见 anthropic.go MessageNewParams 处的
// 注释）。但**响应**侧它会回来：`message.usage.service_tier` = standard|priority。
// 这个回显必须一路走到计费 —— 否则有朝一日价表真按 priority 改价时，请求端不改一行，
// 账单却仍按默认价算（每笔少算一倍，报表里看不出来）。
//
// 用例形状：官方 SDK 已建模该字段（不是 ExtraFields），事件序列与官方流一致。
func TestAnthropicServiceTierEchoDrivesPricing(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, err := io.ReadAll(r.Body); err == nil {
			gotBody = string(b)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// message_start 就带 usage.service_tier（官方端点如此；priority = 落到优先容量）
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":1000,\"output_tokens\":0,\"service_tier\":\"priority\"}}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n")
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":1000,\"output_tokens\":100}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()

	reg := provider.NewRegistry()
	reg.Override(provider.ModelInfo{
		Provider: "anthropic", ID: "claude-opus-4-7",
		Cost: provider.ModelPrice{
			Input: 1, Output: 2,
			Rules: []provider.PriceRule{{
				// 价源里 priority 档 = ×2（OpenCode Zen 的 flex 档就是这个形状）
				Match:  provider.PriceMatch{ServiceTier: "priority"},
				Factor: 2,
			}},
		},
	})

	// 刻意**不注入** HTTPClient：这条路径下 Transport 是 SDK 默认的，尾部回看不生效，
	// 档位只能来自协议结构体字段（= bridge 不注入 client 时的真实路径）。
	p := NewAnthropicProvider(provider.Dependencies{Registry: reg}, srv.URL, "k")
	var end *provider.LLMEndEvent
	err := p.Stream(context.Background(), &provider.StreamRequest{
		Provider: "anthropic", Model: "claude-opus-4-7",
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
	// 1000 × 1µ × 2 = 2000 µUSD（按 priority 档）
	if end.Usage.Cost.Input != 2000 {
		t.Fatalf("输入成本 = %d, want 2000（基础 1000 × priority ×2）", end.Usage.Cost.Input)
	}
	if !strings.Contains(end.Usage.Cost.Rule, "×2") {
		t.Fatalf("Cost.Rule = %q, want 含 ×2（说明按档位计费）", end.Usage.Cost.Rule)
	}

	// 请求侧仍必须**不发** service_tier：两个协议同名字段不同义，混用会把
	// standard_only 当成价格档发出去（严格端点 400）。
	if strings.Contains(gotBody, "service_tier") {
		t.Fatalf("请求体不应包含 service_tier：%s", gotBody)
	}
}
