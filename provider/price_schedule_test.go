package provider

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// at 构造 UTC 时刻（用例全用 UTC，免得本机时区影响分时判定）。
func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// zenCostBody 用**线上实测**的三种 multipliers 形状（2026-11，OpenCode Zen）：
//
//   - deepseek-v4.1-flash：工作日两个时段 ×2（utc_days + any/all/utc_hours）；
//   - gpt-5.4：service_tier=flex 时 ×0.5，priority 时 ×2；
//   - gemini-4-argon：2026-12-01 之前 ×0.5；
//   - claude-opus-4-8：按模态分档的 factor 对象（{"text": 2}）；
//   - bogus：未知谓词（应整条丢弃并留痕）。
const zenCostBody = `{"data":[
 {"id":"ds-flash","cost":{"text":{"input":{"price":0.15,"cache":{"read":0.003}},"output":{"price":0.6}},
   "multipliers":[{"when":{"utc_days":{"in":["mon","tue","wed","thu","fri"]},
     "any":[{"all":[{"utc_hours":{"gte":"01:00"}},{"utc_hours":{"lt":"04:00"}}]},
            {"all":[{"utc_hours":{"gte":"06:00"}},{"utc_hours":{"lt":"10:00"}}]}]},"factor":2}]}},
 {"id":"gpt-flex","cost":{"text":{"input":{"price":1.0},"output":{"price":8.0}},
   "multipliers":[{"when":{"service_tier":{"equals":"flex"}},"factor":{"text":0.5}},
                  {"when":{"service_tier":{"equals":"priority"}},"factor":{"text":2}}]}},
 {"id":"gemini-promo","cost":{"text":{"input":{"price":4},"output":{"price":20}},
   "multipliers":[{"when":{"date":{"lt":"2026-12-01"}},"factor":0.5}]}},
 {"id":"gpt-6.2-sol","cost":{"text":{"input":{"price":2},"output":{"price":10}},
   "multipliers":[{"when":{"service_tier":{"equals":"ultrafast"},"date":{"lt":"2027-03-01"}},"factor":{"text":6}}]}},
 {"id":"bogus","cost":{"text":{"input":{"price":1},"output":{"price":1}},
   "multipliers":[{"when":{"region":{"equals":"eu"}},"factor":2}]}}
]}`

// TestPriceScheduleTimeWindow 分时价：工作日 01:00–04:00 / 06:00–10:00 UTC 翻倍。
// 忽略这条 = 高峰时段少算 50%（这正是 P2 要修的口径）。
func TestPriceScheduleTimeWindow(t *testing.T) {
	entries, err := parseModelCatalog([]byte(zenCostBody))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	ds := findEntry(t, entries, "ds-flash")
	if ds.Cost == nil || !ds.Cost.HasRules() {
		t.Fatalf("应解析出条件规则: %+v", ds.Cost)
	}
	cases := []struct {
		at     string
		factor float64
		why    string
	}{
		{"2026-11-30T02:00:00Z", 2, "周一 02:00 在第一个窗口内（UTC）"},
		{"2026-11-30T07:30:00Z", 2, "周一 07:30 在第二个窗口内"},
		{"2026-11-30T05:00:00Z", 1, "周一 05:00 在两个窗口之间"},
		{"2026-11-30T00:30:00Z", 1, "周一 00:30 早于窗口"},
		{"2026-11-30T04:00:00Z", 1, "窗口右端不含（[from,to) 半开）"},
		{"2026-11-29T02:00:00Z", 1, "周日不在 utc_days.in 里"},
		{"2026-12-05T02:00:00Z", 1, "周六不在 utc_days.in 里"},
	}
	for _, c := range cases {
		if got := ds.Cost.MultiplierAt(at(c.at), ""); got != c.factor {
			t.Errorf("%s → ×%v, want ×%v（%s）", c.at, got, c.factor, c.why)
		}
	}
	// 展开后的单价：0.15 / 0.003 / 0.6 × 2
	p := ds.Cost.At(at("2026-11-30T02:00:00Z"), "")
	if p.Input != 0.3 || p.CacheRead != 0.006 || p.Output != 1.2 {
		t.Errorf("高峰价 = %+v, want 0.3/0.006/1.2", p)
	}
	if len(p.Rules) != 0 {
		t.Errorf("At() 返回值不应带 Rules（否则再 At 一次会重复乘）: %+v", p.Rules)
	}
}

// TestPriceScheduleServiceTier 档位价：**只有请求真的用了该档位**才生效。
// 本 Harness 目前从不发 service_tier → 必须恒为基础价，绝不能当时间条件一律乘上去。
func TestPriceScheduleServiceTier(t *testing.T) {
	entries, _ := parseModelCatalog([]byte(zenCostBody))
	m := findEntry(t, entries, "gpt-flex")
	if m.Cost == nil || !m.Cost.HasRules() {
		t.Fatal("应解析出档位规则")
	}
	if got := m.Cost.MultiplierAt(at("2026-11-30T02:00:00Z"), ""); got != 1 {
		t.Errorf("未使用任何档位 → ×%v, want ×1（基础价）", got)
	}
	if got := m.Cost.MultiplierAt(at("2026-11-30T02:00:00Z"), "flex"); got != 0.5 {
		t.Errorf("flex → ×%v, want ×0.5", got)
	}
	if got := m.Cost.MultiplierAt(at("2026-11-30T02:00:00Z"), "priority"); got != 2 {
		t.Errorf("priority → ×%v, want ×2", got)
	}
	if got := m.Cost.MultiplierAt(at("2026-11-30T02:00:00Z"), "Flex"); got != 0.5 {
		t.Errorf("档位比较应大小写不敏感, got ×%v", got)
	}
}

// TestPriceScheduleDateWindow 限期价：2026-12-01 之前半价（现在生效 → 不乘就多算一倍）。
func TestPriceScheduleDateWindow(t *testing.T) {
	entries, _ := parseModelCatalog([]byte(zenCostBody))
	m := findEntry(t, entries, "gemini-promo")
	if got := m.Cost.MultiplierAt(at("2026-11-30T23:59:00Z"), ""); got != 0.5 {
		t.Errorf("2026-11-30 → ×%v, want ×0.5", got)
	}
	if got := m.Cost.MultiplierAt(at("2026-12-01T00:00:00Z"), ""); got != 1 {
		t.Errorf("右端不含：2026-12-01 → ×%v, want ×1", got)
	}
}

// TestPriceScheduleConjunction 同一 when 里 service_tier ∧ date 必须**同时**满足。
func TestPriceScheduleConjunction(t *testing.T) {
	entries, _ := parseModelCatalog([]byte(zenCostBody))
	m := findEntry(t, entries, "gpt-6.2-sol")
	if got := m.Cost.MultiplierAt(at("2026-11-30T02:00:00Z"), "ultrafast"); got != 6 {
		t.Errorf("档位+日期都满足 → ×%v, want ×6", got)
	}
	if got := m.Cost.MultiplierAt(at("2026-11-30T02:00:00Z"), ""); got != 1 {
		t.Errorf("档位不满足 → ×%v, want ×1", got)
	}
	if got := m.Cost.MultiplierAt(at("2027-03-02T02:00:00Z"), "ultrafast"); got != 1 {
		t.Errorf("过了日期窗 → ×%v, want ×1", got)
	}
}

// TestPriceScheduleUnknownPredicateDropped 未知谓词整条丢弃并留痕：宁可少算也不按猜的倍率算。
func TestPriceScheduleUnknownPredicateDropped(t *testing.T) {
	entries, _ := parseModelCatalog([]byte(zenCostBody))
	m := findEntry(t, entries, "bogus")
	if m.Cost == nil {
		t.Fatal("基础价仍应解析出来")
	}
	if m.Cost.HasRules() {
		t.Errorf("未知条件应丢弃, got %+v", m.Cost.Rules)
	}
	if m.Unmodeled == "" {
		t.Error("丢弃必须留痕（Unmodeled），否则用户看不到「成本是估算」")
	}
}

// TestPriceScheduleZeroCostKeepsUnmodeled 全 0 价（= 端点没报价）时仍要保留留痕。
func TestPriceScheduleZeroCostKeepsUnmodeled(t *testing.T) {
	const body = `{"data":[{"id":"x","cost":{"text":{"input":{"price":0},"output":{"price":0}},
	  "multipliers":[{"when":{"region":{"equals":"eu"}},"factor":2}]}}]}`
	entries, _ := parseModelCatalog([]byte(body))
	if entries[0].Cost != nil {
		t.Fatalf("全 0 价应保持 nil: %+v", entries[0].Cost)
	}
	if entries[0].Unmodeled == "" {
		t.Error("Unmodeled 不应因为无价而丢失")
	}
}

// TestFillUsageCostAppliesSchedule 计费入口必须展开倍率（唯一入口 FillUsageCostAt）。
func TestFillUsageCostAppliesSchedule(t *testing.T) {
	reg := NewRegistry()
	price := ModelPrice{
		Input: 0.15, CacheRead: 0.003, Output: 0.6,
		Rules: []PriceRule{{
			Factor: 2,
			Match: PriceMatch{
				Days:  []time.Weekday{time.Monday},
				Hours: []HourRange{{From: 60, To: 240}},
			},
		}},
	}
	reg.Override(ModelInfo{Provider: "zen", ID: "ds", Cost: price})

	u := &core.Usage{Input: 3000, CacheRead: 2000, Output: 500}
	reg.FillUsageCostAt("zen", "ds", u, at("2026-11-30T02:00:00Z"), "")
	// µUSD = tokens × 单价（USD/1M）：1000×0.3 + 2000×0.006 + 500×1.2
	if u.Cost.Input != 300 || u.Cost.CacheRead != 12 || u.Cost.Output != 600 || u.Cost.Total != 912 {
		t.Fatalf("高峰成本 = %+v, want 300/12/600/912", u.Cost)
	}
	if !u.Cost.Priced {
		t.Error("应标记 Priced")
	}

	u2 := &core.Usage{Input: 3000, CacheRead: 2000, Output: 500}
	reg.FillUsageCostAt("zen", "ds", u2, at("2026-11-30T05:00:00Z"), "")
	if u2.Cost.Total != 456 {
		t.Fatalf("平峰成本 = %+v, want 456（基础价）", u2.Cost)
	}
}

func findEntry(t *testing.T, entries []ModelCatalogEntry, id string) ModelCatalogEntry {
	t.Helper()
	for _, e := range entries {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("目录里没有 %s", id)
	return ModelCatalogEntry{}
}

// ---- P1：两阶段管线（Select → Adjust）----

// tieredPrice 基础 1/1，128k 档 2/2，272k 档 4/4。
func tieredPrice() ModelPrice {
	return ModelPrice{
		Input: 1, Output: 1,
		Rules: []PriceRule{
			{Match: PriceMatch{MinPromptTokens: 128_000}, Tier: &PriceTier{Input: 2, Output: 2}},
			{Match: PriceMatch{MinPromptTokens: 272_000}, Tier: &PriceTier{Input: 4, Output: 4}},
		},
	}
}

// TestPriceTierSelect 按输入规模选档：阈值左闭、取最大命中阈值、规模不足回基础价。
func TestPriceTierSelect(t *testing.T) {
	p := tieredPrice()
	cases := []struct {
		prompt int64
		want   float64
		note   string
	}{
		{0, 1, ""},
		{127_999, 1, ""},
		{128_000, 2, "tier≥128000"},
		{271_999, 2, "tier≥128000"},
		{272_000, 4, "tier≥272000"},
		{500_000, 4, "tier≥272000"},
	}
	for _, c := range cases {
		got, note := p.AtContext(PriceContext{At: time.Now(), PromptTokens: c.prompt})
		if got.Input != c.want || got.Output != c.want {
			t.Errorf("prompt=%d → %v/%v, want %v", c.prompt, got.Input, got.Output, c.want)
		}
		if note != c.note {
			t.Errorf("prompt=%d note = %q, want %q", c.prompt, note, c.note)
		}
	}
}

// TestPriceTierThenFactor 顺序不可交换：先选档（4/4）再乘倍率（×2）= 8，不是 4×2 后再选档。
func TestPriceTierThenFactor(t *testing.T) {
	p := tieredPrice()
	p.Rules = append(p.Rules, PriceRule{
		Match:  PriceMatch{Days: []time.Weekday{time.Monday}, Hours: []HourRange{{From: 60, To: 240}}},
		Factor: 2,
	})
	peak := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC) // 周一 02:00
	got, note := p.AtContext(PriceContext{At: peak, PromptTokens: 300_000})
	if got.Input != 8 {
		t.Fatalf("300k + 周一高峰 = %v, want 8（4 × 2）", got.Input)
	}
	if note != "tier≥272000 + ×2" {
		t.Fatalf("note = %q", note)
	}
}

// TestPriceAtLegacyIgnoresTier 老入口 At()（不知道规模）永远拿基础价 —— 阶梯不能误伤
// 没传 prompt 的调用方（历史 JSONL 回放等）。
func TestPriceAtLegacyIgnoresTier(t *testing.T) {
	p := tieredPrice()
	if got := p.At(time.Now(), ""); got.Input != 1 {
		t.Fatalf("At() 无规模信息应回基础价, got %v", got.Input)
	}
}

// TestFillUsageCostReasoningPrice 思考有独立价时按 token 拆分：Output 价只作用于正文，
// 思考按自己的价；Total 只加一次 Output 段（不双计）。
func TestFillUsageCostReasoningPrice(t *testing.T) {
	reg := NewRegistry()
	reasoning := 3.0
	reg.Override(ModelInfo{Provider: "qwen", ID: "qwen3.5-plus", Cost: ModelPrice{
		Input: 1, Output: 10, Reasoning: &reasoning,
	}})
	u := &core.Usage{Input: 0, Output: 1000, Reasoning: 400}
	reg.FillUsageCostAt("qwen", "qwen3.5-plus", u, time.Now(), "")
	// 正文 600 × 10 = 6000；思考 400 × 3 = 1200
	if u.Cost.Output != 7200 || u.Cost.Reasoning != 1200 {
		t.Fatalf("Output/Reasoning = %d/%d, want 7200/1200", u.Cost.Output, u.Cost.Reasoning)
	}
	if u.Cost.Total != 7200 {
		t.Fatalf("Total = %d, want 7200（思考的钱已在 Output 段里）", u.Cost.Total)
	}
}

// TestFillUsageCostReasoningViewWithoutPrice 无独立价时 Reasoning 仍是拆分视图（不参与求和）。
func TestFillUsageCostReasoningViewWithoutPrice(t *testing.T) {
	reg := NewRegistry()
	reg.Override(ModelInfo{Provider: "x", ID: "m", Cost: ModelPrice{Input: 1, Output: 10}})
	u := &core.Usage{Output: 1000, Reasoning: 400}
	reg.FillUsageCostAt("x", "m", u, time.Now(), "")
	if u.Cost.Output != 10000 || u.Cost.Reasoning != 4000 || u.Cost.Total != 10000 {
		t.Fatalf("视图口径 = %+v, want Output 10000 / Reasoning 4000 / Total 10000", u.Cost)
	}
}

// TestFillUsageCostRecordsRule 命中的规则写进 Cost.Rule（回答「为什么是这个价」）。
func TestFillUsageCostRecordsRule(t *testing.T) {
	reg := NewRegistry()
	reg.Override(ModelInfo{Provider: "x", ID: "m", Cost: tieredPrice()})
	u := &core.Usage{Input: 300_000, Output: 10}
	reg.FillUsageCostAt("x", "m", u, time.Now(), "")
	if u.Cost.Rule != "tier≥272000" {
		t.Fatalf("Cost.Rule = %q, want tier≥272000", u.Cost.Rule)
	}
	if u.Cost.Input != 1_200_000 { // 300k × 4
		t.Fatalf("输入成本 = %d, want 1,200,000", u.Cost.Input)
	}
}

// TestTierNoteMatchesTierAt 「按哪档算」与「算成多少」必须同源：指标/展示读 note，
// 计费读价格，两者一旦分叉，报表就会说「这笔按档位算的」却收了基础价的钱。
func TestTierNoteMatchesTierAt(t *testing.T) {
	p := ModelPrice{Input: 1, Output: 10, Rules: []PriceRule{
		{Match: PriceMatch{MinPromptTokens: 128000}, Tier: &PriceTier{Input: 2, Output: 20}},
		{Match: PriceMatch{MinPromptTokens: 272000}, Tier: &PriceTier{Input: 4, Output: 40}},
	}}
	cases := []struct {
		tokens int64
		note   string
		input  float64
	}{
		{0, "", 1},
		{127_999, "", 1},
		{128_000, "tier≥128000", 2}, // 阈值 >=：恰好命中
		{200_000, "tier≥128000", 2},
		{272_000, "tier≥272000", 4}, // 取最大命中档，不是叠加
	}
	for _, c := range cases {
		if got := p.TierNote(c.tokens); got != c.note {
			t.Fatalf("TierNote(%d) = %q, want %q", c.tokens, got, c.note)
		}
		if got := p.TierAt(c.tokens).Input; got != c.input {
			t.Fatalf("TierAt(%d).Input = %v, want %v（note=%q 必须与价格同源）", c.tokens, got, c.input, c.note)
		}
	}
	// 不带规则的基础价永远 note 为空 —— 别让「基础价」被当成一种规则。
	if got := (ModelPrice{Input: 1}).TierNote(1_000_000); got != "" {
		t.Fatalf("无规则时 TierNote = %q, want 空", got)
	}
}

// TestCacheWriteCost 缓存写入段：5m 档用价表价，**1h extended TTL 是 2× 基础输入价**。
//
// Anthropic 官方两个档位定价不同（5m = 1.25× 输入价，1h = 2× 输入价），而价表只有
// 一个 `cache_write`。这条 2× 以前在 anthropic provider 收尾时"事后加价"，metrics
// 重算历史时拿不到 —— 于是报表比账单便宜一截。现在只有这一个实现，两端共用。
func TestCacheWriteCost(t *testing.T) {
	p := ModelPrice{Input: 5, CacheRead: 0.5, CacheWrite: 6.25, Output: 25}
	cases := []struct {
		name     string
		cw, cw1h int64
		want     int64
		why      string
	}{
		{"全 5m", 1000, 0, 6250, "1000 × 6.25"},
		{"全 1h", 1000, 1000, 10000, "1000 × 2×5（不是 6.25）"},
		{"混合", 1000, 400, 7750, "600×6.25 + 400×10"},
		{"1h 计数异常", 1000, 5000, 10000, "cw1h 超过总量时按总量封顶（不凭空多算）"},
		{"无写入", 0, 0, 0, "没有写入就没有成本"},
	}
	for _, c := range cases {
		if got := CacheWriteCost(p, c.cw, c.cw1h); got != c.want {
			t.Errorf("%s: CacheWriteCost(%d,%d) = %d, want %d（%s）", c.name, c.cw, c.cw1h, got, c.want, c.why)
		}
	}
	// 价表没给输入价（只有 cache_write）→ 1h 回落到 cache_write，不能白送
	if got := CacheWriteCost(ModelPrice{CacheWrite: 6.25}, 1000, 1000); got != 6250 {
		t.Fatalf("无输入价时 1h 应回落 cache_write, got %d", got)
	}
}
