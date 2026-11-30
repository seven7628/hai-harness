package provider

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// 协议依据：OpenAI Chat Completions 的请求体顶层 `service_tier`（auto/default/flex/priority），
// 响应体回显同名字段。本文件全部是**离线**用例（httptest 假端点）—— 目前没有能真实ping通的
// provider，所以断言必须钉在「线上协议长什么样」，而不是「某个厂商实际怎么回」。

// TestResolveServiceTier 门控：宁可不发，也不发端点不认识的值。
func TestResolveServiceTier(t *testing.T) {
	cases := []struct {
		name             string
		want             string
		declared, compat []string
		tier, note       string
	}{
		{"没选就不发", "", []string{"priority"}, nil, "", ""},
		{"端点声明了且命中", "priority", []string{"priority", "flex"}, nil, "priority", ""},
		{"大小写不敏感并回填声明值", "PRIORITY", []string{"priority"}, nil, "priority", ""},
		{"端点声明里没有 → 不发并说明", "ultrafast", []string{"priority", "flex"}, nil, "", "不在该模型声明"},
		{"端点没声明 → 不发并说明", "priority", nil, nil, "", "未声明支持服务档位"},
		{"端点不自描述时用 compat 配置", "fast", nil, []string{"fast"}, "fast", ""},
		{"声明优先于 compat", "fast", []string{"fast"}, []string{"priority"}, "fast", ""},
		{"声明里没有但 compat 有 → 仍以声明为准", "priority", []string{"fast"}, []string{"priority"}, "", "不在该模型声明"},
	}
	for _, c := range cases {
		tier, note := ResolveServiceTier(c.want, c.declared, c.compat)
		if tier != c.tier {
			t.Errorf("%s: tier = %q, want %q", c.name, tier, c.tier)
		}
		if c.note == "" && note != "" {
			t.Errorf("%s: 不该有 note, got %q", c.name, note)
		}
		if c.note != "" && note == "" {
			t.Errorf("%s: 应有 note 说明为何不发", c.name)
		}
	}
}

// tierRegistry 造一个声明了档位、且带档位倍率的注册表。
func tierRegistry() *Registry {
	reg := NewRegistry()
	reg.Override(ModelInfo{
		Provider: "zen", ID: "tier-model",
		ServiceTiers: []string{"priority", "flex"},
		Cost: ModelPrice{
			Input: 1, Output: 1,
			Rules: []PriceRule{
				{Match: PriceMatch{ServiceTier: "priority"}, Factor: 2},
				{Match: PriceMatch{ServiceTier: "flex"}, Factor: 0.5},
			},
		},
	})
	return reg
}

// TestStreamSendsServiceTierWhenDeclared 端到端：声明支持 + 用户选了 → 请求体真带
// `service_tier`，且**计费按该档位的倍率**（priority ×2）。
func TestStreamSendsServiceTierWhenDeclared(t *testing.T) {
	srv, gotBody := sseServer(t, []map[string]any{
		{"id": "req-1", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": "hi"}}}},
		{
			"id": "req-1", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			// 响应回显档位（OpenAI 规范）；流式只有收尾帧带
			"service_tier": "priority",
			"usage":        map[string]any{"prompt_tokens": 1000, "completion_tokens": 10, "total_tokens": 1010},
		},
	})
	defer srv.Close()

	p := NewOpenAIProviderWithDeps(Dependencies{Registry: tierRegistry()}, srv.URL, "k", FullOpenAICompatCapabilities())
	var end *LLMEndEvent
	err := p.Stream(context.Background(), &StreamRequest{
		Provider: "zen", Model: "tier-model",
		Config:   &RequestConfig{ServiceTier: "priority"},
		Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
	}, func(e StreamEvent) error {
		if v, ok := e.(LLMEndEvent); ok {
			ev := v
			end = &ev
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if got := gotBody["service_tier"]; got != "priority" {
		t.Fatalf("请求体 service_tier = %v, want priority（OpenAI 规范顶层字段）", got)
	}
	if end == nil {
		t.Fatal("未收到 LLMEndEvent")
	}
	// 1000 输入 token × 基础价 1 → 1000 µUSD；priority ×2 → 2000
	if end.Usage.Cost.Source != core.CostSourceOverride {
		t.Fatalf("价源 = %q, want override", end.Usage.Cost.Source)
	}
	if end.Usage.Cost.Input != 2000 {
		t.Fatalf("priority 输入成本 = %d, want 2000（基础价 1000 × 2）", end.Usage.Cost.Input)
	}
}

// TestStreamOmitsServiceTierWhenUndeclared 反面：端点没声明 → 请求体**不得**出现该字段
// （严格端点对未知字段可能 400；少发一次只是没折扣，多发一次可能整轮失败）。
func TestStreamOmitsServiceTierWhenUndeclared(t *testing.T) {
	srv, gotBody := sseServer(t, []map[string]any{
		{
			"id": "req-1", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
			"usage": map[string]any{"prompt_tokens": 10, "completion_tokens": 1, "total_tokens": 11},
		},
	})
	defer srv.Close()

	p := NewOpenAIProviderWithDeps(Dependencies{Registry: NewRegistry()}, srv.URL, "k", FullOpenAICompatCapabilities())
	err := p.Stream(context.Background(), &StreamRequest{
		Provider: "unknown", Model: "plain-model",
		Config:   &RequestConfig{ServiceTier: "priority"}, // 用户选了，但端点没声明
		Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
	}, func(StreamEvent) error { return nil })
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if v, exists := gotBody["service_tier"]; exists {
		t.Fatalf("未声明支持的端点不得收到 service_tier, got %v", v)
	}
}

// TestStreamSendsCompatDeclaredTier 端点不自描述（官方 /models 不带 capabilities）时，
// 用 settings.openai_compat.service_tiers 显式声明才发。
func TestStreamSendsCompatDeclaredTier(t *testing.T) {
	srv, gotBody := sseServer(t, []map[string]any{
		{"id": "req-1", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}},
	})
	defer srv.Close()

	caps := FullOpenAICompatCapabilities()
	caps.ServiceTiers = []string{"flex"}
	p := NewOpenAIProviderWithDeps(Dependencies{Registry: NewRegistry()}, srv.URL, "k", caps)
	if err := p.Stream(context.Background(), &StreamRequest{
		Provider: "openai", Model: "gpt-x",
		Config:   &RequestConfig{ServiceTier: "flex"},
		Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
	}, func(StreamEvent) error { return nil }); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if got := gotBody["service_tier"]; got != "flex" {
		t.Fatalf("compat 声明的档位应发出, got %v", got)
	}
}

// TestApplyUsageCostUsesEchoedTier 计费用**响应回显**的档位，不是用户选的：
// 服务端可能把 priority 降级成 default（容量不足时），或把 auto 落成具体档位。
func TestApplyUsageCostUsesEchoedTier(t *testing.T) {
	reg := tierRegistry()
	up := NewUpstreamCost()
	up.SetRequestedTier("priority")
	up.record([]byte(`{"id":"x","service_tier":"flex"}`)) // 服务端回显 flex（降级/折扣档）

	u := &core.Usage{Input: 1000, Output: 10}
	reg.ApplyUsageCost("zen", "tier-model", u, up)
	if u.Cost.Input != 500 { // 1000 × 1 × 0.5（flex 半价），不是 priority 的 ×2
		t.Fatalf("应按回显档位 flex 计价: %+v", u.Cost)
	}
}

// TestApplyUsageCostFallsBackToRequestedTier 响应不回显时按请求时记录的档位计
// （服务端不回显 ≠ 没生效；按默认价算就是每笔少算一倍）。
func TestApplyUsageCostFallsBackToRequestedTier(t *testing.T) {
	reg := tierRegistry()
	up := NewUpstreamCost()
	up.SetRequestedTier("priority")

	u := &core.Usage{Input: 1000, Output: 10}
	reg.ApplyUsageCost("zen", "tier-model", u, up)
	if u.Cost.Input != 2000 {
		t.Fatalf("无回显时应按请求档位计价: %+v", u.Cost)
	}
}

// TestServiceTierEmptyMeansDefault 没选档位 → 倍率规则不命中（基础价）。
func TestServiceTierEmptyMeansDefault(t *testing.T) {
	reg := tierRegistry()
	u := &core.Usage{Input: 1000, Output: 10}
	reg.ApplyUsageCost("zen", "tier-model", u, NewUpstreamCost())
	if u.Cost.Input != 1000 {
		t.Fatalf("未使用档位应按基础价: %+v", u.Cost)
	}
}

// TestStreamSendsServiceTierOnMinimalChannel minimal 通道（自建请求体、绕 SDK）同样要带
// 该字段 —— 两条通道共用同一个 ChatCompletionRequest 结构，但 minimal 走的是自己的
// JSON 拼装，必须单独钉一次（盲写最容易漏的就是这条旁路）。
func TestStreamSendsServiceTierOnMinimalChannel(t *testing.T) {
	srv, gotBody := sseServer(t, []map[string]any{
		{"id": "req-1", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}},
	})
	defer srv.Close()

	caps := OpenAICompatCapabilities{Minimal: true, ServiceTiers: []string{"flex"}}
	p := NewOpenAIProviderWithDeps(Dependencies{Registry: NewRegistry()}, srv.URL, "k", caps)
	if err := p.Stream(context.Background(), &StreamRequest{
		Provider: "openai", Model: "gpt-x",
		Config:   &RequestConfig{ServiceTier: "flex"},
		Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
	}, func(StreamEvent) error { return nil }); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if got := gotBody["service_tier"]; got != "flex" {
		t.Fatalf("minimal 通道 service_tier = %v, want flex", got)
	}
}

// TestServiceTierReportedBeatsRequested 响应结构体回显 > 请求时记录（尾部回看 > 两者）。
//
// Anthropic 把档位放在 `usage.service_tier`（SDK 已建模字段），而不是 OpenAI 的顶层
// `service_tier`：只有 Transport 被包装时尾部回看才看得到，而 bridge 不注入 client 的
// 那条路径下 Transport 就是 SDK 默认的。所以「协议层读到就显式上报」是必需的 ——
// 否则一笔真的跑了优先容量的请求会被记成默认档，按默认价入账。
func TestServiceTierReportedBeatsRequested(t *testing.T) {
	c := NewUpstreamCost()
	if got := c.ServiceTier(); got != "" {
		t.Fatalf("空槽位 ServiceTier = %q, want 空（基础价）", got)
	}
	c.SetRequestedTier("priority")
	c.SetReportedTier("standard") // 服务端说：这次没落到优先容量
	if got := c.ServiceTier(); got != "standard" {
		t.Fatalf("回显应盖过请求值, got %q", got)
	}
	// 空值忽略：别把「字段缺失」写成「档位是空串」而盖掉已有信息
	c.SetReportedTier("  ")
	if got := c.ServiceTier(); got != "standard" {
		t.Fatalf("空回显不该清空已记录的档位, got %q", got)
	}
	// 尾部（流里最后一个回显，最新）优先于结构体字段
	c.record([]byte(`{"type":"message_delta","usage":{"service_tier":"priority"}}`))
	if got := c.ServiceTier(); got != "priority" {
		t.Fatalf("尾部回显应最新优先, got %q", got)
	}
	// nil 槽位安全
	var nilCost *UpstreamCost
	if got := nilCost.ServiceTier(); got != "" {
		t.Fatalf("nil 槽位 = %q, want 空", got)
	}
	nilCost.SetReportedTier("priority") // 不应 panic
}
