package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// responses 协议此前**没有任何测试**（provider/responses 下零 _test.go）。定价相关的
// 风险点只有一个，但很关键：**usage 口径**。
//
// Responses 的 `input_tokens` **已含** cached_tokens（与 chat-completions 的 prompt_tokens
// 同语义），所以上下文阶梯的阈值直接拿 u.Input 判就是对的 —— 但这条不变量没有任何用例
// 守着。破了它的表现是「长上下文请求永远选不中档位」，静默少算。
//
// 这里用 SDK 官方 fixture 的同一套事件形状（response.created / output_text.delta /
// response.completed）跑完整流，钉住：Input 含缓存、档位命中、按档位价计费。
func TestResponsesTierUsesInclusiveInput(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept = %q, want text/event-stream", r.Header.Get("Accept"))
		}
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.created\n"+
			"data: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"in_progress\",\"model\":\"m\",\"output\":[]}}\n\n")
		fmt.Fprint(w, "event: response.output_text.delta\n"+
			"data: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":\"hi\"}\n\n")
		// usage.input_tokens = 总输入（含 cached_tokens），与 OpenAI 协议同语义
		fmt.Fprint(w, "event: response.completed\n"+
			"data: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"m\",\"output\":[],\"output_text\":\"hi\",\"usage\":{\"input_tokens\":2000,\"output_tokens\":100,\"total_tokens\":2100,\"input_tokens_details\":{\"cached_tokens\":600}}}}\n\n")
	}))
	defer srv.Close()

	reg := provider.NewRegistry()
	reg.Override(provider.ModelInfo{
		Provider: "openai", ID: "resp-model",
		ServiceTiers: []string{"priority", "flex"},
		Cost: provider.ModelPrice{
			Input: 1, Output: 1,
			Rules: []provider.PriceRule{{
				Match: provider.PriceMatch{MinPromptTokens: 1500}, // 总输入 2000 ≥ 1500 → 命中
				Tier:  &provider.PriceTier{Input: 10, Output: 10},
			}},
		},
	})

	p := NewResponsesProvider(provider.Dependencies{Registry: reg, HTTPClient: srv.Client()}, srv.URL, "k")
	var end *provider.LLMEndEvent
	err := p.Stream(context.Background(), &provider.StreamRequest{
		Provider: "openai", Model: "resp-model",
		Config:   &provider.RequestConfig{ServiceTier: "priority"},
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
	if end.Content != "hi" {
		t.Fatalf("Content = %q, want hi（流式增量拼装）", end.Content)
	}
	// 官方字段真发出去了（SDK 的 CreateResponseRequest.ServiceTier）
	if gotBody["service_tier"] != "priority" {
		t.Fatalf("请求体 service_tier = %v, want priority", gotBody["service_tier"])
	}
	// 总输入 2000 已含 600 缓存命中
	if end.Usage.Input != 2000 || end.Usage.CacheRead != 600 {
		t.Fatalf("usage = %+v, want Input 2000 / CacheRead 600", end.Usage)
	}
	if end.Usage.Cost.Rule != "tier≥1500" {
		t.Fatalf("Cost.Rule = %q, want tier≥1500（阈值按总输入判）", end.Usage.Cost.Rule)
	}
	// 未命中 1400 × 档位价 10 = 14000 µUSD
	if end.Usage.Cost.Input != 14_000 {
		t.Fatalf("输入成本 = %d, want 14000", end.Usage.Cost.Input)
	}
}
