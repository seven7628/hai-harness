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
