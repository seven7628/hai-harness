package main

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// tiersFixture models.dev 形状：基础价 + 两档上下文阶梯 + 思考独立价。
// 这是 P2 的核心输入（实测 models.dev 里 1011 个模型带 tiers、127 个带非 0 reasoning）。
const tiersFixture = `{
  "acme": {
    "api": "https://api.acme.com/v1",
    "models": {
      "big-model": {
        "cost": {
          "input": 1, "output": 10, "cache_read": 0.1,
          "reasoning": 5,
          "tiers": [
            {"input": 2, "output": 20, "cache_read": 0.2, "tier": {"type": "context", "size": 128000}},
            {"input": 4, "output": 40, "cache_read": 0.4, "tier": {"type": "context", "size": 272000}}
          ]
        }
      },
      "over-200k-only": {
        "cost": {
          "input": 3, "output": 30,
          "context_over_200k": {"input": 6, "output": 60}
        }
      }
    }
  }
}`

func tiersPC() *providerConfig {
	return &providerConfig{
		baseURL: map[string]string{"acme": "https://api.acme.com/v1"},
		models: map[string]map[string]int64{"acme": {
			"big-model":      1_000_000,
			"over-200k-only": 1_000_000,
		}},
	}
}

func fakeModelsDevBody(t *testing.T, body string) {
	t.Helper()
	srv := respondJSON(t, body)
	modelsDevPricesURL = srv.URL
	t.Cleanup(func() { modelsDevPricesURL = "https://models.dev/api.json" })
}

// TestRefreshPricesCarriesTiersAndReasoning 刷新后阶梯与思考价进注册表，并且真的按
// 档位计费（长上下文整单改价）—— 这是 P2 的主路径。
func TestRefreshPricesCarriesTiersAndReasoning(t *testing.T) {
	assertNoUserPrices(t)
	fakeModelsDevBody(t, tiersFixture)
	pc := tiersPC()
	m, buf := priceRefreshTestEnv(t, pc)

	if _, ok, errMsg := refreshResp(t, m, buf, map[string]any{"provider": "acme"}); !ok {
		t.Fatalf("refresh_prices 失败: %s", errMsg)
	}
	p, ok := pc.registry.PriceFor("acme", "big-model")
	if !ok {
		t.Fatal("应有价")
	}
	if p.Input != 1 || p.Output != 10 {
		t.Fatalf("基础价 = %+v, want 1/10", p)
	}
	if p.Reasoning == nil || *p.Reasoning != 5 {
		t.Fatalf("思考独立价 = %v, want 5", p.Reasoning)
	}
	if len(p.Rules) != 2 {
		t.Fatalf("阶梯规则 = %d 条, want 2", len(p.Rules))
	}

	// 300k 输入 → 命中 ≥272000 那档（4/40），思考 50 × 5，正文 50 × 40
	u := &core.Usage{Input: 300_000, Output: 100, Reasoning: 50}
	pc.registry.FillUsageCostAt("acme", "big-model", u, time.Now(), "")
	if u.Cost.Input != 1_200_000 {
		t.Fatalf("输入成本 = %d, want 1,200,000（300k × 4）", u.Cost.Input)
	}
	if u.Cost.Output != 2_250 { // 50×40 + 50×5
		t.Fatalf("输出成本 = %d, want 2250（正文 2000 + 思考 250）", u.Cost.Output)
	}
	if u.Cost.Rule != "tier≥272000" {
		t.Fatalf("Cost.Rule = %q", u.Cost.Rule)
	}

	// 小上下文仍走基础价
	u2 := &core.Usage{Input: 1000, Output: 10}
	pc.registry.FillUsageCostAt("acme", "big-model", u2, time.Now(), "")
	if u2.Cost.Input != 1000 || u2.Cost.Rule != "" {
		t.Fatalf("小上下文 = %+v, want 基础价且无规则", u2.Cost)
	}

	// 旧字段 context_over_200k 在没有 tiers 时等价于一条 200k 档
	po, ok := pc.registry.PriceFor("acme", "over-200k-only")
	if !ok || len(po.Rules) != 1 || po.Rules[0].Match.MinPromptTokens != 200_000 || po.Rules[0].Tier.Input != 6 {
		t.Fatalf("context_over_200k 未归一: %+v", po)
	}
}

// TestDirectoryTiersScaleWithUserPrice 用户手填基础价时，目录阶梯按比例缩放 ——
// 保住阶梯形状，不把用户价架空。
func TestDirectoryTiersScaleWithUserPrice(t *testing.T) {
	assertNoUserPrices(t)
	fakeModelsDevBody(t, tiersFixture)
	pc := tiersPC()
	m, buf := priceRefreshTestEnv(t, pc)
	if _, ok, errMsg := refreshResp(t, m, buf, map[string]any{"provider": "acme"}); !ok {
		t.Fatalf("refresh 失败: %s", errMsg)
	}
	// 用户把输入价改成 2×（1 → 2），输出价保持 10
	pc.setPrices("acme", map[string]provider.ModelPrice{"big-model": {Input: 2, Output: 10}})
	pc.syncRegistry()

	p, _ := pc.registry.PriceFor("acme", "big-model")
	if p.Input != 2 {
		t.Fatalf("基础价应听用户的: %+v", p)
	}
	var tier272 *provider.PriceRule
	for i := range p.Rules {
		if p.Rules[i].Tier != nil && p.Rules[i].Match.MinPromptTokens == 272_000 {
			tier272 = &p.Rules[i]
		}
	}
	if tier272 == nil {
		t.Fatalf("阶梯丢了: %+v", p.Rules)
	}
	// 原 4 × (2/1) = 8
	if tier272.Tier.Input != 8 {
		t.Fatalf("缩放后阶梯 = %v, want 8（4 × 用户价/基础价）", tier272.Tier.Input)
	}
}

// TestEndpointTiersBeatDirectory 端点自报的阶梯优先于目录：两个价系混算会错。
func TestEndpointTiersBeatDirectory(t *testing.T) {
	pc := &providerConfig{
		baseURL: map[string]string{"zen": "https://opencode.ai/zen/v1"},
		models:  map[string]map[string]int64{"zen": {"m": 1_000_000}},
		apiKey:  map[string]string{},
		compat:  map[string]provider.OpenAICompatCapabilities{},
	}
	_, _ = priceRefreshTestEnv(t, pc)
	pc.setEndpointCatalog("zen", []provider.ModelCatalogEntry{{
		ID: "m",
		Cost: &provider.ModelPrice{
			Input: 1, Output: 1,
			Rules: []provider.PriceRule{{
				Match: provider.PriceMatch{MinPromptTokens: 100_000},
				Tier:  &provider.PriceTier{Input: 9, Output: 9},
			}},
		},
	}})
	pc.setDirectoryPrices("zen", map[string]provider.ModelPrice{"m": {
		Input: 1, Output: 1,
		Rules: []provider.PriceRule{{
			Match: provider.PriceMatch{MinPromptTokens: 272_000},
			Tier:  &provider.PriceTier{Input: 4, Output: 4},
		}},
	}})

	p, _ := pc.registry.PriceFor("zen", "m")
	if len(p.Rules) != 1 || p.Rules[0].Match.MinPromptTokens != 100_000 || p.Rules[0].Tier.Input != 9 {
		t.Fatalf("应以端点阶梯为准: %+v", p.Rules)
	}
}

// TestDirectorySnapshotSeedsTiersAcrossRestart 重启后目录阶梯仍在（快照回灌）。
func TestDirectorySnapshotSeedsTiersAcrossRestart(t *testing.T) {
	_, _ = testManager(t)
	dirPrice := provider.ModelPrice{
		Input: 1, Output: 10,
		Rules: []provider.PriceRule{{
			Match: provider.PriceMatch{MinPromptTokens: 272_000},
			Tier:  &provider.PriceTier{Input: 4, Output: 40},
		}},
	}
	saveDirectorySnapshot("acme", "https://api.acme.com/v1", "models.dev:acme",
		map[string]provider.ModelPrice{"big-model": dirPrice})

	pc := &providerConfig{
		baseURL: map[string]string{"acme": "https://api.acme.com/v1"},
		models:  map[string]map[string]int64{"acme": {"big-model": 1_000_000}},
		apiKey:  map[string]string{},
		compat:  map[string]provider.OpenAICompatCapabilities{},
	}
	pc.seedEndpointPricesFromCache()

	p, ok := pc.registry.PriceFor("acme", "big-model")
	if !ok || len(p.Rules) != 1 {
		t.Fatalf("重启后阶梯应回灌: %+v ok=%v", p, ok)
	}
	u := &core.Usage{Input: 300_000}
	pc.registry.FillUsageCostAt("acme", "big-model", u, time.Now(), "")
	if u.Cost.Input != 1_200_000 {
		t.Fatalf("回灌后按档计价 = %d, want 1,200,000", u.Cost.Input)
	}
}

// TestOpenRouterOverridesBecomeTiers OpenRouter 的 pricing.overrides（每 token）也要归一成
// 阶梯 —— 88/472 个模型用它表达长上下文加价。
func TestOpenRouterOverridesBecomeTiers(t *testing.T) {
	assertNoUserPrices(t)
	srv := respondJSON(t, `{"data":[{"id":"openai/gpt-6.2-astra-pro","pricing":{
	  "prompt":"0.000002","completion":"0.00001",
	  "overrides":[{"min_prompt_tokens":272000,"prompt":"0.000016","completion":"0.00006"}]}}]}`)
	openRouterPricesURL = srv.URL
	t.Cleanup(func() { openRouterPricesURL = "https://openrouter.ai/api/v1/models" })

	pc := &providerConfig{
		baseURL: map[string]string{"openrouter": "https://openrouter.ai/api/v1"},
		models:  map[string]map[string]int64{"openrouter": {"openai/gpt-6.2-astra-pro": 1_000_000}},
	}
	m, buf := priceRefreshTestEnv(t, pc)
	if _, ok, errMsg := refreshResp(t, m, buf, map[string]any{"provider": "openrouter"}); !ok {
		t.Fatalf("refresh 失败: %s", errMsg)
	}
	p, ok := pc.registry.PriceFor("openrouter", "openai/gpt-6.2-astra-pro")
	if !ok {
		t.Fatal("应有价")
	}
	if p.Input != 2 || p.Output != 10 {
		t.Fatalf("基础价 = %+v, want 2/10（每 token ×1e6）", p)
	}
	if len(p.Rules) != 1 || p.Rules[0].Match.MinPromptTokens != 272_000 || p.Rules[0].Tier.Input != 16 {
		t.Fatalf("overrides 未归一成阶梯: %+v", p.Rules)
	}
}
