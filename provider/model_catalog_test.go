package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestParseModelCatalogZenShape 端点自报价（OpenCode Zen 形状）：cost.text.input.price +
// cache.read + limit + modalities + reasoning。这三个字段正是「拉模型列表」以前丢掉的：
// 价只能等目录补，窗口/上限只能手改。
func TestParseModelCatalogZenShape(t *testing.T) {
	const body = `{"object":"list","data":[
	  {"id":"deepseek-v4.1-flash","limit":{"context":1000000,"output":384000},
	   "modalities":{"input":["text","image/jpeg"],"output":["text"]},
	   "capabilities":{"reasoning":{"supported":true}},
	   "cost":{"text":{"input":{"price":0.15,"cache":{"read":0.003}},"output":{"price":0.6}},
	           "multipliers":[{"factor":2}]}},
	  {"id":"glm-5.3-flash","limit":{"context":1000000,"output":131072},
	   "modalities":{"input":["text"]},
	   "cost":{"text":{"input":{"price":0.15,"cache":{"read":0.03}},"output":{"price":0.5}}}},
	  {"id":"free-model","cost":{"text":{"input":{"price":0},"output":{"price":0}}}}
	]}`
	got, err := parseModelCatalog([]byte(body))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("entries = %d, want 3", len(got))
	}
	// 按 id 排序保证确定性
	ds := got[0]
	if ds.ID != "deepseek-v4.1-flash" || ds.ContextWindow != 1_000_000 || ds.MaxTokens != 384_000 || !ds.Reasoning {
		t.Fatalf("自描述字段丢失: %+v", ds)
	}
	if ds.Inputs == nil || len(ds.Inputs) != 2 || ds.Inputs[1] != "image" {
		t.Fatalf("模态归一 = %v, want [text image]", ds.Inputs)
	}
	if ds.Cost == nil || !approxF(ds.Cost.Input, 0.15) || !approxF(ds.Cost.CacheRead, 0.003) || !approxF(ds.Cost.Output, 0.6) {
		t.Fatalf("价 = %+v, want 0.15/0.003/0.6", ds.Cost)
	}
	// 全 0 条目 = 端点没报价（不是免费）：保持 nil，避免把「无价」记成「0 元」
	for _, e := range got {
		if e.ID == "free-model" && e.Cost != nil {
			t.Fatalf("全 0 价应保持 nil: %+v", e)
		}
	}
	if got[1].ID != "free-model" {
		t.Fatalf("排序应为 deepseek-v4.1-flash/free-model/glm-5.3-flash, got %v", []string{got[0].ID, got[1].ID, got[2].ID})
	}
}

// TestParseModelCatalogOpenRouterShape OpenRouter 自报价是 pricing 里**每 token** 的字符串
// → 必须 ×1e6 换成 USD/1M（否则成本低估六个数量级）。
func TestParseModelCatalogOpenRouterShape(t *testing.T) {
	const body = `{"data":[{"id":"deepseek/deepseek-v4-pro",
	  "pricing":{"prompt":"0.0000011154","completion":"0.0000033462","input_cache_read":"0.00000003718"}}]}`
	got, err := parseModelCatalog([]byte(body))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(got) != 1 || got[0].Cost == nil {
		t.Fatalf("应解析出价: %+v", got)
	}
	c := got[0].Cost
	if !approxF(c.Input, 1.1154) || !approxF(c.Output, 3.3462) || !approxF(c.CacheRead, 0.03718) {
		t.Fatalf("价 = %+v, want 1.1154/3.3462/0.03718（每 token ×1e6）", c)
	}
}

// TestParseModelCatalogToleratesFlavours 裸数组信封 + 数字字符串价 + 不可解析字段：
// 价目是锦上添花，模型列表本身不能因为一个怪字段就整表失败。
func TestParseModelCatalogToleratesFlavours(t *testing.T) {
	got, err := parseModelCatalog([]byte(`[{"id":"a","cost":{"text":{"input":{"price":"0.2"},"output":{"price":"0.8"}}}}]`))
	if err != nil {
		t.Fatalf("裸数组应可解析: %v", err)
	}
	if len(got) != 1 || got[0].Cost == nil || !approxF(got[0].Cost.Input, 0.2) || !approxF(got[0].Cost.Output, 0.8) {
		t.Fatalf("字符串价 = %+v, want 0.2/0.8", got)
	}
}

func approxF(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

// TestParseModelCatalogServiceTiers 端点自报的服务档位（Zen：capabilities.service_tier）。
// 它是 service_tier 是否发送的**唯一**依据：没声明就不发（严格端点对未知字段可能 400）。
func TestParseModelCatalogServiceTiers(t *testing.T) {
	const body = `{"data":[
	  {"id":"claude-opus-4-8","capabilities":{"reasoning":{"supported":true},"service_tier":["fast"]},
	   "cost":{"text":{"input":{"price":5},"output":{"price":25}}}},
	  {"id":"plain","capabilities":{"reasoning":{"supported":false}}}
	]}`
	got, err := parseModelCatalog([]byte(body))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if tiers := findEntry(t, got, "claude-opus-4-8").ServiceTiers; len(tiers) != 1 || tiers[0] != "fast" {
		t.Fatalf("service_tier = %v, want [fast]", tiers)
	}
	if tiers := findEntry(t, got, "plain").ServiceTiers; len(tiers) != 0 {
		t.Fatalf("未声明时不应有档位: %v", tiers)
	}
}

// TestListModelsSendsBothAuthHeaders 「拉模型列表 / 测试连接」对 Anthropic 兼容端点
// （MiniMax /anthropic/v1/models）也要能通：它只认 x-api-key，而 OpenAI 阵营只认
// Authorization: Bearer。同一把 key 双发，各家读自己认识的那个头。
func TestListModelsSendsBothAuthHeaders(t *testing.T) {
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		if r.URL.Path != "/anthropic/v1/models" {
			t.Errorf("path = %q, want /anthropic/v1/models", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"MiniMax-M4"}]}`))
	}))
	defer srv.Close()

	gotEntry, err := ListModelsCatalog(context.Background(), srv.URL+"/anthropic", "sk-mm", MinimalOpenAICompatCapabilities())
	if err != nil {
		t.Fatalf("ListModelsCatalog: %v", err)
	}
	if len(gotEntry) != 1 || gotEntry[0].ID != "MiniMax-M4" {
		t.Fatalf("entries = %+v", gotEntry)
	}
	if v := got.Get("Authorization"); v != "Bearer sk-mm" {
		t.Errorf("Authorization = %q", v)
	}
	if v := got.Get("x-api-key"); v != "sk-mm" {
		t.Errorf("x-api-key = %q", v)
	}
}
