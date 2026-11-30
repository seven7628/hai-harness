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
	"strconv"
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
	// CNWorkday 中国工作日（周一到周五，**排除法定节假日、含调休上班的周末**）。
	// 只有 DeepSeek 直连的分时价用得到：官方原文就是「工作日」而不是「一到五」
	// （见 price_calendar.go）。日历没收录的年份退化为周一到周五。
	CNWorkday bool `json:"cn_workday,omitempty"`
	// MinPromptTokens 本次输入 token ≥ 该值才命中（上下文阶梯阈值，左闭）。
	// 0 = 不限规模。判定用**总输入**（含缓存命中/写入），不是未命中部分。
	MinPromptTokens int64 `json:"min_prompt_tokens,omitempty"`
	// All 合取子条件（端点用 `all:[…]` 表达「相同时段区间的两端」）。
	All []PriceMatch `json:"all,omitempty"`
	// Any 析取子条件（端点用 `any:[…]` 表达多个时段窗口）。
	Any []PriceMatch `json:"any,omitempty"`
}

// PriceRule 条件满足时的效果。两种效果互斥：
//
//   - Factor != 0：**相对**倍率（分时 / 限期 / 服务档位），乘到基础价上；
//   - Tier != nil：**绝对**改价（上下文阶梯：命中即整单换成另一套四段价）。
//
// 为什么不合并成一个「乘数」：阶梯价不是基础价的整数倍（实测 qwen3-vl-plus 是
// 1.5× / 3×，grok-4.7 是 2×），用倍率表达会在别的模型上算错。
type PriceRule struct {
	Match  PriceMatch `json:"match"`
	Factor float64    `json:"factor,omitempty"`
	Tier   *PriceTier `json:"tier,omitempty"`
}

// PriceTier 阶梯价（USD/1M）：命中即**整单**按这套价计，不是只对超出部分加价。
// 依据：models.dev 的 tier 条目本身就是完整四段、OpenRouter 的 overrides 同样是完整价，
// 与 OpenAI 官方 >272k 政策一致（见 docs/PRICING_UNIFIED_MODEL_2026-11-30.md §10）。
type PriceTier struct {
	Input      float64  `json:"input"`
	CacheRead  float64  `json:"cache_read"`
	CacheWrite float64  `json:"cache_write"`
	Output     float64  `json:"output"`
	Reasoning  *float64 `json:"reasoning,omitempty"`
}

// Matches 在 at（UTC）与本次请求的档位 tier 下，条件是否成立（不看规模）。
// 规模条件请用 MatchesContext —— 保持旧签名，避免所有调用点被迫传 prompt。
func (m PriceMatch) Matches(at time.Time, tier string) bool {
	return m.MatchesContext(PriceContext{At: at, Tier: tier})
}

// MatchesContext 同 Matches，但把输入规模也纳入判定（上下文阶梯）。
// PromptTokens=0 时 MinPromptTokens 规则**不命中** —— 老调用方（不知道规模的）
// 因此永远拿到基础价，不会被阶梯误伤。
func (m PriceMatch) MatchesContext(c PriceContext) bool {
	// 没有可信的请求时刻 → 一切时间条件都不命中。零值 time 是 1970-01-01（周四），
	// 若不守这里，「工作日 01-04/06-10 UTC」会恰好命中并**凭空翻倍**（历史回放、
	// 只按规模选档的调用都会踩到）。规模/档位条件不受影响。
	if c.At.IsZero() && m.hasTimeCondition() {
		return false
	}
	at := c.At.UTC()
	if m.CNWorkday && !CNWorkday(at) {
		return false
	}
	if m.MinPromptTokens > 0 && c.PromptTokens < m.MinPromptTokens {
		return false
	}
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
	if m.ServiceTier != "" && !strings.EqualFold(strings.TrimSpace(m.ServiceTier), strings.TrimSpace(c.Tier)) {
		return false
	}
	for i := range m.All {
		if !m.All[i].MatchesContext(c) {
			return false
		}
	}
	if len(m.Any) > 0 {
		hit := false
		for i := range m.Any {
			if m.Any[i].MatchesContext(c) {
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

// PriceContext 一轮请求的计价上下文（求值的全部输入）。
type PriceContext struct {
	// At 计价时刻（UTC）。分时/限期规则按它判。
	At time.Time
	// Tier 本轮**实际生效**的服务档位（响应回显优先；空 = 默认档）。
	Tier string
	// PromptTokens 本轮输入总量（含缓存命中/写入）。上下文阶梯按它选档。
	PromptTokens int64
}

// MultiplierAt 该时刻生效的倍率（无命中规则 = 1）。多条同时命中取**最大**值：
// 宁可高估也不低估（账单少算比多算更难发现）。
func (p ModelPrice) MultiplierAt(at time.Time, tier string) float64 {
	return p.multiplierAtContext(PriceContext{At: at, Tier: tier})
}

// multiplierAtContext 只考虑**相对**规则（Tier != nil 的绝对改价由 selectTier 处理）。
func (p ModelPrice) multiplierAtContext(c PriceContext) float64 {
	factor := 1.0
	matched := false
	for _, r := range p.Rules {
		if r.Factor <= 0 || r.Tier != nil {
			continue
		}
		if !r.Match.MatchesContext(c) {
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

// selectTier 第一阶段：按输入规模选档（绝对改价）。命中多条取**阈值最大**的那条
// （同阈值取规则表里靠后的）。返回空 = 不选档，用基础价。
func (p ModelPrice) selectTier(c PriceContext) (PriceTier, string, bool) {
	best := PriceTier{}
	bestThreshold := int64(-1)
	found := false
	for _, r := range p.Rules {
		if r.Tier == nil {
			continue
		}
		if !r.Match.MatchesContext(c) {
			continue
		}
		th := r.Match.MinPromptTokens
		if !found || th >= bestThreshold {
			best, bestThreshold, found = *r.Tier, th, true
		}
	}
	if !found {
		return PriceTier{}, "", false
	}
	return best, tierNote(bestThreshold), true
}

func tierNote(minTokens int64) string {
	if minTokens <= 0 {
		return "tier"
	}
	return "tier≥" + strconv.FormatInt(minTokens, 10)
}

// TierAt 只做**规模选档**（不碰时间/档位规则）。
//
// 用途：历史记录回放（metrics 的 costUsd 回退）。那些数据没有可信的请求时刻，
// 套分时倍率只会引入新的误差；而阶梯只依赖 token 数，可以安全应用。
func (p ModelPrice) TierAt(promptTokens int64) ModelPrice {
	out := ModelPrice{Input: p.Input, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Output: p.Output, Reasoning: p.Reasoning}
	if tier, _, ok := p.selectTier(PriceContext{PromptTokens: promptTokens}); ok {
		out.Input, out.CacheRead, out.CacheWrite, out.Output = tier.Input, tier.CacheRead, tier.CacheWrite, tier.Output
		if tier.Reasoning != nil {
			out.Reasoning = tier.Reasoning
		}
	}
	return out
}

// TierNote 返回 TierAt 会命中的那一档的说明（形如 "tier≥200000"），空串 = 基础价。
// 与 TierAt 严格同源（同一个 selectTier），供指标/展示回答「这笔按哪档算的」。
func (p ModelPrice) TierNote(promptTokens int64) string {
	if _, note, ok := p.selectTier(PriceContext{PromptTokens: promptTokens}); ok {
		return note
	}
	return ""
}

// At 该时刻生效的单价（只按时间/档位展开倍率；**不含**上下文阶梯 —— 不知道规模）。
// 返回值不带 Rules —— 否则调用方再 At 一次就会重复乘。
func (p ModelPrice) At(at time.Time, tier string) ModelPrice {
	out, _ := p.AtContext(PriceContext{At: at, Tier: tier})
	return out
}

// AtContext 两阶段求值：① 按规模选档（绝对改价）→ ② 按时机/档位乘倍率。
// 顺序不可交换：先乘后选会选错档（倍增后的价再去套另一档价，结果无意义）。
//
// 返回的 note 是本轮命中的规则摘要（"tier≥272k" / "tier≥272k + priority×2"），
// 供 core.Cost.Rule 记录 —— 回答「这一笔为什么是这个价」。
// 返回值不带 Rules，避免调用方二次展开。
func (p ModelPrice) AtContext(c PriceContext) (ModelPrice, string) {
	out := ModelPrice{Input: p.Input, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Output: p.Output, Reasoning: p.Reasoning}
	note := ""
	if tier, n, ok := p.selectTier(c); ok {
		out.Input, out.CacheRead, out.CacheWrite, out.Output = tier.Input, tier.CacheRead, tier.CacheWrite, tier.Output
		if tier.Reasoning != nil {
			out.Reasoning = tier.Reasoning
		}
		note = n
	}
	if factor := p.multiplierAtContext(c); factor != 1 {
		out.Input *= factor
		out.CacheRead *= factor
		out.CacheWrite *= factor
		out.Output *= factor
		if out.Reasoning != nil {
			v := *out.Reasoning * factor
			out.Reasoning = &v
		}
		note = joinNote(note, "×"+trimFloat(factor))
	}
	return out, note
}

// joinNote 拼接规则摘要（空值不产生多余分隔）。
func joinNote(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + " + " + b
	}
}

// trimFloat 倍率的紧凑写法（2 → "2"，2.5 → "2.5"）。
func trimFloat(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// HasRules 该价是否带条件倍率（展示层据此标注「分时价」）。
func (p ModelPrice) HasRules() bool { return len(p.Rules) > 0 }

// Equal 逐字段相等（含条件规则）。ModelPrice 含切片后不再可比较，`==` 会编译失败 ——
// 需要比较两处价表的地方一律用它。
func (p ModelPrice) Equal(o ModelPrice) bool {
	if p.Input != o.Input || p.CacheRead != o.CacheRead || p.CacheWrite != o.CacheWrite || p.Output != o.Output {
		return false
	}
	if (p.Reasoning == nil) != (o.Reasoning == nil) {
		return false
	}
	if p.Reasoning != nil && *p.Reasoning != *o.Reasoning {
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
// hasTimeCondition 该条件是否依赖请求时刻（决定零时刻能否求值）。
func (m PriceMatch) hasTimeCondition() bool {
	return len(m.Days) > 0 || len(m.Hours) > 0 || m.CNWorkday || m.DateFrom != "" || m.DateTo != ""
}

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
