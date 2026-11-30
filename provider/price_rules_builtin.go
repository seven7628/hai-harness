// price_rules_builtin.go —— 内置价的**策划规则**（providers.json 只存数字）。
//
// 为什么规则不写进 providers.json：那里是「模型元数据」（窗口/上限/模态/单价），
// 规则是「这个厂商此刻怎么卖」，两者变更节奏不同；而且 providers.json 的 days 字段
// 需要人类可读的 "mon" 而不是数字 1，改动 schema 的收益不抵风险。
//
// 目前只有一条：DeepSeek 直连的分时价。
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
// 已知偏差：**中国法定节假日**无法建模（没有节假日日历），节假日当天这 7 小时会按峰值
// 多算一倍。宁可多算且可解释，也不静默少算（少算在报表里看不出来）。
package provider

import "time"

// deepseekPeakRules DeepSeek 直连的峰值时段（工作日 01:00–04:00、06:00–10:00 UTC）。
// 基础价 = off-peak，峰值 ×2。
var deepseekPeakRules = []PriceRule{{
	Match: PriceMatch{
		Days:  []time.Weekday{time.Monday, time.Tuesday, time.Wednesday, time.Thursday, time.Friday},
		Hours: []HourRange{{From: 60, To: 240}, {From: 360, To: 600}},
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
	}
	return nil
}
