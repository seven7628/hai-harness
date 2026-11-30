// price_schedule.go —— 条件单价：端点自报价里的 multipliers（分时 / 限期 / 服务档位）。
//
// 为什么不能只存一个扁平四元组：实测（2026-11）端点自报价里混着**三种语义完全不同**的条件，
// 全部塞进「单价」会让账单错得没有痕迹：
//
//	① 分时价（OpenCode Zen go：deepseek-v4.1-flash / deepseek-v4-pro）
//	   {"when":{"utc_days":{"in":["mon"…]},"any":[{"all":[{"utc_hours":{"gte":"01:00"}},
//	   {"utc_hours":{"lt":"04:00"}}]}]},"factor":2}
//	   → 工作日 01:00–04:00、06:00–10:00 UTC **翻倍**。忽略 = 高峰时段少算 50%。
//
//	② 服务档位价（OpenCode Zen：claude-opus / gpt-5.x / gpt-6.x 共 28 个模型）
//	   {"when":{"service_tier":{"equals":"flex"}},"factor":{"text":0.5}}
//	   → 只有**请求真的用了该档位**才生效。本 Harness 目前从不发 service_tier，
//	   所以这些规则必须判「不命中」（基础价即正确），绝不能当成时间条件一律乘上去。
//
//	③ 限期价（OpenCode Zen：gemini-3.6/3.7/3.8-flash、gemini-4-argon/carbon）
//	   {"when":{"date":{"lt":"2026-12-01"}},"factor":0.5}
//	   → 某日之前半价 / 某日之后涨价。忽略 = 现在多算一倍。
//
// 归一化目标不是「认识这三种形状」，而是**一棵条件树**：`All`（∧）/ `Any`（∨）/
// 标量谓词（星期、时段、日期、档位）。解析在 provider/model_catalog.go（贴着端点的
// JSON 形状），求值只在这里 —— 以后端点换写法，只改解析，不动计费。
package provider

import (
	"reflect"
	"strings"
	"time"
)

// HourRange 一天内的半开区间 [From, To)（分钟，UTC）。-1 = 该端不限。
// From > To 表示跨零点（22:00–02:00）。
type HourRange struct {
	From int `json:"from"`
	To   int `json:"to"`
}

// PriceMatch 一个合取条件（标量谓词全部满足 ∧ All 全部满足 ∧（Any 为空或任一满足））。
type PriceMatch struct {
	// Days 生效的星期（UTC）。空 = 不限。
	Days []time.Weekday `json:"days,omitempty"`
	// Hours 生效时段（UTC），多个之间是**并集**。空 = 不限。
	Hours []HourRange `json:"hours,omitempty"`
	// DateFrom / DateTo 生效日期（UTC，"2006-01-02"，含 From、不含 To）。空 = 不限。
	DateFrom string `json:"date_from,omitempty"`
	DateTo   string `json:"date_to,omitempty"`
	// ServiceTier 仅在**请求真的用了**该档位时生效（priority/flex/fast/…）。
	ServiceTier string `json:"service_tier,omitempty"`
	// All 合取子条件（端点用 `all:[…]` 表达「相同时段区间的两端」）。
	All []PriceMatch `json:"all,omitempty"`
	// Any 析取子条件（端点用 `any:[…]` 表达多个时段窗口）。
	Any []PriceMatch `json:"any,omitempty"`
}

// PriceRule 条件满足时按 Factor 乘到基础价上。
type PriceRule struct {
	Match  PriceMatch `json:"match"`
	Factor float64    `json:"factor"`
}

// Matches 在 at（UTC）与本次请求的档位 tier 下，条件是否成立。
func (m PriceMatch) Matches(at time.Time, tier string) bool {
	at = at.UTC()
	if len(m.Days) > 0 && !containsWeekday(m.Days, at.Weekday()) {
		return false
	}
	if len(m.Hours) > 0 && !inHourRanges(m.Hours, at.Hour()*60+at.Minute()) {
		return false
	}
	if m.DateFrom != "" || m.DateTo != "" {
		day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
		if m.DateFrom != "" {
			if from, ok := parseUTCDate(m.DateFrom); ok && day.Before(from) {
				return false
			}
		}
		if m.DateTo != "" {
			if to, ok := parseUTCDate(m.DateTo); ok && !day.Before(to) {
				return false
			}
		}
	}
	// 档位：请求没用到该档位 = 不命中（**不是**「忽略这条规则」—— 时间条件仍要判）。
	if m.ServiceTier != "" && !strings.EqualFold(strings.TrimSpace(m.ServiceTier), strings.TrimSpace(tier)) {
		return false
	}
	for i := range m.All {
		if !m.All[i].Matches(at, tier) {
			return false
		}
	}
	if len(m.Any) > 0 {
		hit := false
		for i := range m.Any {
			if m.Any[i].Matches(at, tier) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	return true
}

// MultiplierAt 该时刻生效的倍率（无命中规则 = 1）。多条同时命中取**最大**值：
// 宁可高估也不低估（账单少算比多算更难发现）。
func (p ModelPrice) MultiplierAt(at time.Time, tier string) float64 {
	factor := 1.0
	matched := false
	for _, r := range p.Rules {
		if r.Factor <= 0 {
			continue
		}
		if !r.Match.Matches(at, tier) {
			continue
		}
		// 折扣（<1）同样要生效：不能拿 1.0 当初值去比大小，否则 0.5 永远输给 1。
		if !matched || r.Factor > factor {
			factor = r.Factor
		}
		matched = true
	}
	return factor
}

// At 该时刻生效的单价（倍率展开到四段；无规则/未命中 = 原值）。
// 返回值不带 Rules —— 否则调用方再 At 一次就会重复乘。
func (p ModelPrice) At(at time.Time, tier string) ModelPrice {
	factor := p.MultiplierAt(at, tier)
	out := ModelPrice{Input: p.Input, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Output: p.Output}
	if factor == 1 {
		return out
	}
	out.Input *= factor
	out.CacheRead *= factor
	out.CacheWrite *= factor
	out.Output *= factor
	return out
}

// HasRules 该价是否带条件倍率（展示层据此标注「分时价」）。
func (p ModelPrice) HasRules() bool { return len(p.Rules) > 0 }

// Equal 逐字段相等（含条件规则）。ModelPrice 含切片后不再可比较，`==` 会编译失败 ——
// 需要比较两处价表的地方一律用它。
func (p ModelPrice) Equal(o ModelPrice) bool {
	if p.Input != o.Input || p.CacheRead != o.CacheRead || p.CacheWrite != o.CacheWrite || p.Output != o.Output {
		return false
	}
	return reflect.DeepEqual(p.Rules, o.Rules)
}

func containsWeekday(days []time.Weekday, d time.Weekday) bool {
	for _, x := range days {
		if x == d {
			return true
		}
	}
	return false
}

// inHourRanges 分钟数是否落在任一区间（-1 = 开区间端；From>To = 跨零点）。
func inHourRanges(ranges []HourRange, minute int) bool {
	for _, r := range ranges {
		from, to := r.From, r.To
		if from < 0 && to < 0 {
			return true
		}
		if from < 0 {
			if minute < to {
				return true
			}
			continue
		}
		if to < 0 {
			if minute >= from {
				return true
			}
			continue
		}
		if from <= to {
			if minute >= from && minute < to {
				return true
			}
		} else if minute >= from || minute < to { // 跨零点
			return true
		}
	}
	return false
}

func parseUTCDate(s string) (time.Time, bool) {
	t, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(s), time.UTC)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
