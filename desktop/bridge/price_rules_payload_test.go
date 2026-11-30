package main

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/provider"
)

// TestPriceRulesPayload 条件规则的**明细**下发（编辑器据此写「什么时候 ×2」，而不是只给一个数字）。
//
// 两个不变量：
//  1. active 与实际计价同源 —— 徽标说「此刻生效」时，MultiplierAt 必须真的乘了；
//     两边各算一套，用户就会看到「标着生效但账单没变」这种最伤信任的组合。
//  2. 阶梯规则**不报** active —— 它取决于本次请求的输入规模，服务端在「此刻」不该下结论。
func TestPriceRulesPayload(t *testing.T) {
	p, ok := provider.NewRegistry().PriceFor("deepseek", "deepseek-v4-flash")
	if !ok || !p.HasRules() {
		t.Fatal("deepseek-v4-flash 应带内置分时规则")
	}
	peak := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC)     // 周一 02:00 UTC：峰值窗内
	offPeak := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) // 同一工作日的中午

	for _, c := range []struct {
		at     time.Time
		factor float64
		active bool
		why    string
	}{
		{peak, 2, true, "峰值窗"},
		{offPeak, 1, false, "非峰值"},
	} {
		m := priceMapAt(p, c.at)
		if got, _ := m["multiplier"].(float64); got != c.factor {
			t.Fatalf("%s multiplier = %v, want %v", c.why, got, c.factor)
		}
		rules, _ := m["rules"].([]map[string]any)
		if len(rules) == 0 {
			t.Fatalf("%s 应下发规则明细", c.why)
		}
		if got, _ := rules[0]["active"].(bool); got != c.active {
			t.Fatalf("%s active = %v, want %v（与实际倍率同源）", c.why, got, c.active)
		}
		match, _ := rules[0]["match"].(provider.PriceMatch)
		if !match.CNWorkday {
			t.Fatalf("%s 规则应保留「工作日」语义（节假日/调休靠它，不能退化成星期列表）", c.why)
		}
		if len(match.Hours) != 2 {
			t.Fatalf("%s 规则应带两个峰值窗，got %+v", c.why, match.Hours)
		}
	}

	// 阶梯规则：给 tier，不给 active
	tiered := provider.ModelPrice{Input: 1, Output: 10, Rules: []provider.PriceRule{{
		Match: provider.PriceMatch{MinPromptTokens: 200_000},
		Tier:  &provider.PriceTier{Input: 2, Output: 20},
	}}}
	rules, _ := priceMapAt(tiered, peak)["rules"].([]map[string]any)
	if len(rules) != 1 {
		t.Fatalf("应下发 1 条阶梯规则, got %d", len(rules))
	}
	if _, has := rules[0]["active"]; has {
		t.Fatal("阶梯规则的生效与否取决于请求规模，服务端不该在这时下结论")
	}
	tier, _ := rules[0]["tier"].(*provider.PriceTier)
	if tier == nil || tier.Input != 2 || tier.Output != 20 {
		t.Fatalf("tier 形状不对: %+v", rules[0]["tier"])
	}
}
