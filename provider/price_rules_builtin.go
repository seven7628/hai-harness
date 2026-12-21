// price_rules_builtin.go —— 内置价的**策划规则**（providers.json 只存数字）。
//
// 为什么规则不写进 providers.json：那里是「模型元数据」（窗口/上限/模态/单价），
// 规则是「这个厂商此刻怎么卖」，两者变更节奏不同；而且 providers.json 的 days 字段
// 需要人类可读的 "mon" 而不是数字 1，改动 schema 的收益不抵风险。
//
// 目前三条：DeepSeek 直连的分时价，MiniMax 转售 DeepSeek-Flash 的同口径分时价，
// 以及 MiniMax-M3 的上下文阶梯 + priority 档位价。
//
// 依据（2026-11-30 取官方文档 https://api-docs.deepseek.com/quick_start/pricing）：
//
//	"Off-peak rates are half of the peak rates. Peak hours are 01:00 - 04:00 and
//	 06:00 - 10:00 UTC, Monday through Friday, excluding Chinese public holidays.
//	 All other hours are off-peak, including weekends and Chinese public holidays in full."
//
// 官方价格表同页：deepseek-flash cache hit $0.003 / miss $0.15 / output $0.6（off-peak），
// 峰值 $0.006 / $0.3 / $1.2 —— 正好 2×。我们内置表存的是 **off-peak**（刷新口径
// 「分时取 off-peak」），所以规则是「峰值时段 ×2」。
//
// 「工作日」按官方语义判，不是「一到五」：法定节假日整段算 off-peak，调休上班的周末
// 算 peak（见 price_calendar.go）。日历只收录已由国务院办公厅公布的年份，未收录的年份
// 退化为周一到周五 —— 方向是保守的（可能多算，不静默少算）。
package provider

// deepseekPeakRules DeepSeek 直连的峰值时段（工作日 01:00–04:00、06:00–10:00 UTC）。
// 基础价 = off-peak，峰值 ×2。
var deepseekPeakRules = []PriceRule{{
	Match: PriceMatch{
		CNWorkday: true,
		Hours:     []HourRange{{From: 60, To: 240}, {From: 360, To: 600}},
	},
	Factor: 2,
}}

// BuiltinPriceRules 给内置价挂策划规则（导出：宿主价表镜像要与之逐字段一致）。返回副本：调用方可能 append（目录阶梯），
// 共享底层数组会互相污染。
func BuiltinPriceRules(provider, model string) []PriceRule {
	switch provider {
	case "deepseek":
		out := make([]PriceRule, len(deepseekPeakRules))
		copy(out, deepseekPeakRules)
		return out
	case "minimax", "minimax-token-plan":
		// MiniMax 官方转售的 DeepSeek-Flash（当前即 DeepSeek-V4.1-Flash-1214）沿用
		// DeepSeek 官方分时价口径（官方 pricing 页原文：Peak 01:00–04:00 / 06:00–10:00
		// UTC Mon–Fri，其余时段 Off-peak 五折）。内置价存的是 off-peak，峰值 ×2。
		if model == "DeepSeek-Flash" {
			out := make([]PriceRule, len(deepseekPeakRules))
			copy(out, deepseekPeakRules)
			return out
		}
		return minimaxPriceRules(model)
	}
	return nil
}

// minimaxPriceRules MiniMax 的两个条件维度（官方价目表
// https://platform.minimax.io/docs/pricing/overview，2026-12 抓取）：
//
//  1. 上下文阶梯（MiniMax-M3）：输入 ≤512k 为 0.30/1.20（cache 0.06），>512k 整单
//     0.60/2.40（cache 0.12）。阶梯是**整单改价**，由 ModelPrice.selectTier 处理。
//  2. 服务档位（MiniMax-M3）：priority 为标准的 1.5×（0.45/1.80；>512k 0.90/3.60）。
//     只有请求/响应回显真的用了 priority 才生效 —— 本 Harness 的 anthropic 协议不发
//     service_tier，规则不会误乘；外部客户端报进来的档位仍能按实收计。
//
// M4 / M3.1-Flash 官方价目只有单一档，不挂规则。
func minimaxPriceRules(model string) []PriceRule {
	if model != "MiniMax-M3" {
		return nil
	}
	return []PriceRule{
		{
			Match: PriceMatch{MinPromptTokens: 512000},
			Tier: &PriceTier{
				Input: 0.6, CacheRead: 0.12, CacheWrite: 0, Output: 2.4,
			},
		},
		{Match: PriceMatch{ServiceTier: "priority"}, Factor: 1.5},
	}
}
