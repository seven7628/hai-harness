package main

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/provider"
)

// zenModelsBody OpenCode Zen 的 GET /models 实测形状（2026-11）：每条带 cost + limit +
// modalities + reasoning —— 也就是「拉取模型列表」过去整段丢掉的字段。
const zenModelsBody = `{"object":"list","data":[
  {"id":"deepseek-v4.1-flash","limit":{"context":1000000,"output":384000},
   "modalities":{"input":["text","image/png"]},
   "capabilities":{"reasoning":{"supported":true}},
   "cost":{"text":{"input":{"price":0.15,"cache":{"read":0.003}},"output":{"price":0.6}}}},
  {"id":"glm-5.3-flash","limit":{"context":1000000,"output":131072},
   "modalities":{"input":["text"]},
   "cost":{"text":{"input":{"price":0.15,"cache":{"read":0.03}},"output":{"price":0.5}}}}
]}`

// TestListModelsCarriesEndpointPrices 回归：端点自报价在「拉取模型列表」时就要落到
// 注册表（记账即刻生效）并下发给前端（价格编辑器回显 + 来源徽标），而不是等用户再点
// 一次「从价源补价」去赌 models.dev 的端点判定。
func TestListModelsCarriesEndpointPrices(t *testing.T) {
	srv := respondJSON(t, zenModelsBody)
	pc := &providerConfig{
		baseURL: map[string]string{"opencodeq": srv.URL},
		apiKey:  map[string]string{"opencodeq": "sk-test"},
		models:  map[string]map[string]int64{"opencodeq": {}},
	}
	m, buf := priceRefreshTestEnv(t, pc)

	m.dispatch(cmd(1, "list_models", map[string]any{"provider": "opencodeq"}))
	lines := readLines(buf)
	if len(lines) == 0 {
		t.Fatal("list_models 无响应")
	}
	l := lines[len(lines)-1]
	ok, _ := l["ok"].(bool)
	errMsg, _ := l["error"].(string)
	if !ok {
		t.Fatalf("list_models 失败: %s", errMsg)
	}
	data, _ := l["data"].(map[string]any)
	models, _ := data["models"].([]any)
	if len(models) != 2 {
		t.Fatalf("models = %v, want 2", models)
	}

	// ① capabilities 带端点价 + 来源（自定义 provider 不在预设表里，以前这里恒空）
	caps, _ := data["capabilities"].(map[string]any)
	ds, _ := caps["deepseek-v4.1-flash"].(map[string]any)
	if ds["cost_source"] != "endpoint" {
		t.Fatalf("cost_source = %v, want endpoint", ds["cost_source"])
	}
	cost, _ := ds["cost"].(map[string]any)
	if cost["input"].(float64) != 0.15 || cost["output"].(float64) != 0.6 {
		t.Fatalf("端点价 = %v, want 0.15/0.6", cost)
	}
	// 端点自描述的窗口/上限不能丢（此前新模型一律 128000/8192，拉完还得手改）
	if ds["context_window"].(float64) != 1_000_000 || ds["max_tokens"].(float64) != 384_000 {
		t.Fatalf("窗口/上限 = %v/%v, want 1e6/384000", ds["context_window"], ds["max_tokens"])
	}
	if inputs, _ := ds["inputs"].([]any); len(inputs) != 2 || inputs[1] != "image" {
		t.Fatalf("inputs = %v, want [text image]", ds["inputs"])
	}

	// ② 记账同源：注册表立刻按端点价查得到（FillUsageCost 走这里）
	p, okp := pc.registry.PriceFor("opencodeq", "deepseek-v4.1-flash")
	if !okp || !samePrice(p, provider.ModelPrice{Input: 0.15, CacheRead: 0.003, Output: 0.6}) {
		t.Fatalf("注册表价 = %+v ok=%v, want 0.15/0.003/0.6", p, okp)
	}

	// ③ 落盘 payload：与内置价不同的部分随响应下发（前端 providerSave 写 settings.prices）
	prices, _ := data["prices"].(map[string]any)
	if _, has := prices["deepseek-v4.1-flash"]; !has {
		t.Fatalf("prices 应含端点自报价: %v", prices)
	}
	if data["price_source"] != "endpoint" {
		t.Fatalf("price_source = %v, want endpoint", data["price_source"])
	}
}

// TestListModelsEndpointPriceBeatsBuiltin 同一 host 多条产品线价不同：端点自报价必须
// 盖住内置表（内置 opencode = 0.15，而这个端点实测收 0.12）。
func TestListModelsEndpointPriceBeatsBuiltin(t *testing.T) {
	const body = `{"data":[{"id":"deepseek-v4.1-flash",
	  "cost":{"text":{"input":{"price":0.12,"cache":{"read":0.0024}},"output":{"price":0.48}}}}]}`
	srv := respondJSON(t, body)
	pc := &providerConfig{
		baseURL: map[string]string{"opencode": srv.URL},
		apiKey:  map[string]string{"opencode": "sk-test"},
		models:  map[string]map[string]int64{"opencode": {"deepseek-v4.1-flash": 1_000_000}},
	}
	m, buf := priceRefreshTestEnv(t, pc)

	m.dispatch(cmd(1, "list_models", map[string]any{"provider": "opencode"}))
	lines := readLines(buf)
	l := lines[len(lines)-1]
	if ok, _ := l["ok"].(bool); !ok {
		t.Fatalf("list_models 失败: %v", l["error"])
	}
	if p, ok := pc.registry.PriceFor("opencode", "deepseek-v4.1-flash"); !ok || p.Input != 0.12 || p.Output != 0.48 {
		t.Fatalf("价 = %+v, want 端点自报价 0.12/0.48（内置 0.15/0.6 应被盖住）", p)
	}
	// 用户手填价仍然最高：端点价不得覆盖显式配置
	pc.setPrices("opencode", map[string]provider.ModelPrice{"deepseek-v4.1-flash": {Input: 9, Output: 9}})
	pc.syncRegistry()
	if p, _ := pc.registry.PriceFor("opencode", "deepseek-v4.1-flash"); p.Input != 9 {
		t.Fatalf("手填价被端点价盖掉: %+v", p)
	}
}

// TestRefreshPricesKeepsEndpointPrices 端点价已落盘后，目录补价（overwrite=false）既不能
// 覆盖它，回传的整表也不能把它**丢掉** —— 前端按整表替换写 settings.prices，少一条就是
// 删一条（端点价 0.12 会被目录价 0.15 顶掉，或直接消失）。
func TestRefreshPricesKeepsEndpointPrices(t *testing.T) {
	assertNoUserPrices(t)
	fakeModelsDev(t) // opencode-go 目录价：0.15/0.6/0.003
	pc := &providerConfig{
		baseURL: map[string]string{"opencode": "https://opencode.ai/zen/go/v1"},
		models:  map[string]map[string]int64{"opencode": {"deepseek-v4.1-flash": 1_000_000}},
	}
	m, buf := priceRefreshTestEnv(t, pc)
	pc.setEndpointCatalog("opencode", []provider.ModelCatalogEntry{{
		ID:   "deepseek-v4.1-flash",
		Cost: &provider.ModelPrice{Input: 0.12, CacheRead: 0.0024, Output: 0.48},
	}})

	data, ok, errMsg := refreshResp(t, m, buf, map[string]any{"provider": "opencode", "overwrite": false})
	if !ok {
		t.Fatalf("refresh_prices 失败: %s", errMsg)
	}
	if data["filled_count"].(float64) != 0 {
		t.Fatalf("端点价在，目录不应再填: %v", data["filled"])
	}
	prices, _ := data["prices"].(map[string]any)
	row, _ := prices["deepseek-v4.1-flash"].(map[string]any)
	if row == nil || row["input"].(float64) != 0.12 {
		t.Fatalf("回传整表丢掉了端点价: %v", prices)
	}
}

// TestUserPriceKeepsEndpointSchedule 基础价与倍率归属不同：
// 用户（或自动补价）覆盖了单价，端点的分时规则**仍然生效** —— 否则「拉完列表自动回填」
// 这一步会把分时规则盖掉，高峰时段从第二天起又少算一半。
func TestUserPriceKeepsEndpointSchedule(t *testing.T) {
	pc := &providerConfig{
		baseURL: map[string]string{"opencode": "https://opencode.ai/zen/go/v1"},
		models:  map[string]map[string]int64{"opencode": {"deepseek-v4.1-flash": 1_000_000}},
	}
	_, _ = priceRefreshTestEnv(t, pc)
	peak := provider.ModelPrice{
		Input: 0.15, Output: 0.6,
		Rules: []provider.PriceRule{{
			Factor: 2,
			Match:  provider.PriceMatch{Days: []time.Weekday{time.Monday}, Hours: []provider.HourRange{{From: 60, To: 240}}},
		}},
	}
	pc.setEndpointCatalog("opencode", []provider.ModelCatalogEntry{{
		ID: "deepseek-v4.1-flash", Cost: &peak,
	}})
	// 用户手填更低的单价（模拟「自动补价」写进 settings.prices 的数字）
	pc.setPrices("opencode", map[string]provider.ModelPrice{"deepseek-v4.1-flash": {Input: 0.10, Output: 0.5}})
	pc.syncRegistry()

	p, ok := pc.registry.PriceFor("opencode", "deepseek-v4.1-flash")
	if !ok || p.Input != 0.10 || p.Output != 0.5 {
		t.Fatalf("基础价应听用户的: %+v ok=%v", p, ok)
	}
	if !p.HasRules() {
		t.Fatal("端点的条件倍率被用户价盖掉了")
	}
	if got := p.MultiplierAt(time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC), ""); got != 2 {
		t.Fatalf("高峰倍率 = ×%v, want ×2", got)
	}
}

// TestEndpointServiceTiersReachRegistry 端点自报的 service_tier 能力必须进注册表：
// 请求侧门控（provider.ResolveServiceTier）读的就是它 —— 没进去就等于永远不发。
func TestEndpointServiceTiersReachRegistry(t *testing.T) {
	pc := &providerConfig{
		baseURL: map[string]string{"zen": "https://opencode.ai/zen/v1"},
		models:  map[string]map[string]int64{"zen": {"claude-opus-4-8": 200_000}},
		apiKey:  map[string]string{},
		compat:  map[string]provider.OpenAICompatCapabilities{},
	}
	_, _ = priceRefreshTestEnv(t, pc)
	pc.setEndpointCatalog("zen", []provider.ModelCatalogEntry{{
		ID: "claude-opus-4-8", ServiceTiers: []string{"fast"},
		Cost: &provider.ModelPrice{Input: 5, Output: 25},
	}})
	if tiers := pc.registry.ServiceTiersFor("zen", "claude-opus-4-8"); len(tiers) != 1 || tiers[0] != "fast" {
		t.Fatalf("注册表档位 = %v, want [fast]", tiers)
	}
	// 端点不自描述时，compat 配置是唯一来源
	pc.setCompat("zen2", provider.OpenAICompatCapabilities{ServiceTiers: []string{"flex"}})
	if tiers := pc.compatServiceTiers("zen2"); len(tiers) != 1 || tiers[0] != "flex" {
		t.Fatalf("compat 档位 = %v, want [flex]", tiers)
	}
}

// TestListModelsReportsUnmodeled 端点报了本 Harness 没建模的定价条件时，**不能静默**：
// 这些模型只能按基础价估（成本偏低），前端要能说清「哪几个模型」—— 只给个计数等于
// 让用户自己去翻日志，而日志在打包后的桌面端里根本看不到。
func TestListModelsReportsUnmodeled(t *testing.T) {
	// 第二个模型：基础价 + 未知谓词（region）→ 规则整条丢弃，留痕
	// 第三个模型：全 0 价 + 未知谓词 → 无价（nil），同样留痕
	const body = `{"object":"list","data":[
	  {"id":"ok-model","limit":{"context":128000},
	   "cost":{"text":{"input":{"price":1},"output":{"price":2}}}},
	  {"id":"region-model","limit":{"context":128000},
	   "cost":{"text":{"input":{"price":1},"output":{"price":2}},
	           "multipliers":[{"when":{"region":{"equals":"eu"}},"factor":2}]}},
	  {"id":"zero-only","limit":{"context":128000},
	   "cost":{"text":{"input":{"price":0},"output":{"price":0}},
	           "multipliers":[{"when":{"region":{"equals":"eu"}},"factor":2}]}}
	]}`
	srv := respondJSON(t, body)
	pc := &providerConfig{
		baseURL: map[string]string{"unmod": srv.URL},
		apiKey:  map[string]string{"unmod": "sk-test"},
		models:  map[string]map[string]int64{"unmod": {}},
	}
	m, buf := priceRefreshTestEnv(t, pc)
	m.dispatch(cmd(1, "list_models", map[string]any{"provider": "unmod"}))
	lines := readLines(buf)
	if len(lines) == 0 {
		t.Fatal("list_models 无响应")
	}
	data, _ := lines[len(lines)-1]["data"].(map[string]any)
	n, _ := data["unmodeled_count"].(float64)
	if n != 2 {
		t.Fatalf("unmodeled_count = %v, want 2（region-model / zero-only）", data["unmodeled_count"])
	}
	ids, _ := data["unmodeled_models"].([]any)
	if len(ids) != 2 || ids[0] != "region-model" || ids[1] != "zero-only" {
		t.Fatalf("unmodeled_models = %v, want [region-model zero-only]", data["unmodeled_models"])
	}
	// 有基础价的模型仍要下发价（只是规则被丢）：用户看到的价不是 0
	caps, _ := data["capabilities"].(map[string]any)
	rm, _ := caps["region-model"].(map[string]any)
	cost, _ := rm["cost"].(map[string]any)
	if cost["input"] != 1.0 || cost["output"] != 2.0 {
		t.Fatalf("region-model 基础价 = %v, want 1/2", cost)
	}
	if _, has := cost["rules"]; has {
		t.Fatal("未知谓词的规则不得下发（否则 UI 会显示一条并不生效的价）")
	}
}
