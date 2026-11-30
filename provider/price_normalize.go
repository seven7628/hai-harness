// price_normalize.go —— 把各价源的「结构化定价」归一成 ModelPrice（基础价 + 规则）。
//
// 输入形状只有两类（2026-11 实测）：
//
//	models.dev  cost.tiers[]         每条 = 完整四段 + tier.size（阈值，type 目前只有 context）
//	            cost.context_over_200k 同义（812 个模型与 tiers 重复，tiers 优先）
//	            cost.reasoning       思考 token 独立价（标量，USD/1M）
//	openrouter  pricing.overrides[]  min_prompt_tokens + 每 token 四段
//
// 输出统一成 `PriceRule{Match.MinPromptTokens, Tier}` —— 求值只有一条路
// （ModelPrice.AtContext 的 Select 阶段），不为每个价源写一套判断。
package provider

import "sort"

// CatalogTier 一个上下文档位（阈值 + 该档的完整四段价）。
type CatalogTier struct {
	// MinPromptTokens 输入 token ≥ 该值才用这一档（左闭）。
	MinPromptTokens int64
	Input           float64
	CacheRead       float64
	CacheWrite      float64
	Output          float64
	Reasoning       *float64
}

// WithTiers 把阶梯价挂成 Tier 规则（按阈值升序，保证输出确定性）。
// 全 0 的档位跳过 —— 「端点没报价」不等于「免费」，不能把成本压成 0。
func (p ModelPrice) WithTiers(tiers []CatalogTier) ModelPrice {
	if len(tiers) == 0 {
		return p
	}
	rules := make([]PriceRule, 0, len(tiers))
	for _, t := range tiers {
		if t.MinPromptTokens <= 0 {
			continue // 无阈值 = 不是阶梯（调用方应写进基础价）
		}
		if t.Input <= 0 && t.Output <= 0 {
			continue
		}
		rules = append(rules, PriceRule{
			Match: PriceMatch{MinPromptTokens: t.MinPromptTokens},
			Tier: &PriceTier{
				Input: t.Input, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite,
				Output: t.Output, Reasoning: t.Reasoning,
			},
		})
	}
	if len(rules) == 0 {
		return p
	}
	sort.SliceStable(rules, func(i, j int) bool {
		return rules[i].Match.MinPromptTokens < rules[j].Match.MinPromptTokens
	})
	out := p
	out.Rules = append(append([]PriceRule{}, p.Rules...), rules...)
	return out
}

// ScaleTiers 按「用户价 / 价源基础价」的比例缩放阶梯与思考价。
//
// 用途：用户手填了单价（settings.prices）时，价源给的阶梯是**绝对**价，直接套用会把
// 用户价架空；按段缩放保住「阶梯形状」——「我改的是单价，不改变阶梯结构」。
// 任一基础价为 0（无从算比例）时丢弃阶梯：宁可按基础价算，也不按错误的比例算。
func ScaleTiers(base, user ModelPrice) []PriceRule {
	if len(base.Rules) == 0 {
		return nil
	}
	ratio := func(b, u float64) float64 {
		if b <= 0 || u <= 0 {
			return 0
		}
		return u / b
	}
	rIn, rOut := ratio(base.Input, user.Input), ratio(base.Output, user.Output)
	rCR, rCW := ratio(base.CacheRead, user.CacheRead), ratio(base.CacheWrite, user.CacheWrite)
	if rIn == 0 || rOut == 0 {
		return nil
	}
	out := make([]PriceRule, 0, len(base.Rules))
	for _, r := range base.Rules {
		if r.Tier == nil {
			out = append(out, r) // 相对倍率与基础价无关，原样保留
			continue
		}
		t := *r.Tier
		t.Input *= rIn
		t.Output *= rOut
		if t.CacheRead > 0 && rCR > 0 {
			t.CacheRead *= rCR
		}
		if t.CacheWrite > 0 && rCW > 0 {
			t.CacheWrite *= rCW
		}
		if t.Reasoning != nil && base.Reasoning != nil && user.Reasoning != nil && *base.Reasoning > 0 {
			v := *t.Reasoning * (*user.Reasoning / *base.Reasoning)
			t.Reasoning = &v
		}
		out = append(out, PriceRule{Match: r.Match, Tier: &t})
	}
	return out
}
