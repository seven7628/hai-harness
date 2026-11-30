package provider

import (
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// TestDeepseekPeakRules 内置表存的是 **off-peak**（官方分时取折扣价），
// 峰值时段（工作日 01:00–04:00、06:00–10:00 UTC）按 ×2 计。
// 依据：api-docs.deepseek.com/quick_start/pricing（2026-11-30 抓取原文见
// price_rules_builtin.go 的注释）。
func TestDeepseekPeakRules(t *testing.T) {
	reg := NewRegistry()
	p, ok := reg.PriceFor("deepseek", "deepseek-v4-flash")
	if !ok {
		t.Fatal("应有内置价")
	}
	if p.Input != 0.15 || p.Output != 0.6 {
		t.Fatalf("基础价 = %+v, want off-peak 0.15/0.6", p)
	}
	if len(p.Rules) == 0 {
		t.Fatal("应挂上分时规则")
	}
	cases := []struct {
		at     string
		factor float64
		why    string
	}{
		{"2026-11-30T02:00:00Z", 2, "周一 02:00 在第一个峰值窗"},
		{"2026-11-30T07:00:00Z", 2, "周一 07:00 在第二个峰值窗"},
		{"2026-11-30T05:00:00Z", 1, "周一 05:00 两窗之间 = off-peak"},
		{"2026-11-30T12:00:00Z", 1, "工作日其余时段 = off-peak"},
		{"2026-11-29T02:00:00Z", 1, "周日全天 off-peak"},
		{"2026-12-05T07:00:00Z", 1, "周六全天 off-peak"},
		// 官方原文的「excluding Chinese public holidays」—— 只按星期判就会在这里多算一倍。
		{"2026-10-01T02:00:00Z", 1, "国庆（周四）整段 off-peak"},
		{"2026-02-17T02:00:00Z", 1, "春节（周二）整段 off-peak"},
		// 反向：调休上班的周末算工作日，只按星期判会在这里少算一倍。
		{"2025-10-11T02:00:00Z", 2, "调休上班的周六 = 工作日"},
		{"2027-01-31T02:00:00Z", 2, "调休上班的周日 = 工作日"},
		// 日历未收录的年份：退化为周一到周五（保守方向：宁多算，不少算）。
		{"2028-10-02T02:00:00Z", 2, "未收录年份按周一算（节假日不建模）"},
	}
	for _, c := range cases {
		if got := p.MultiplierAt(at(c.at), ""); got != c.factor {
			t.Errorf("%s → ×%v, want ×%v（%s）", c.at, got, c.factor, c.why)
		}
	}
	// 计费端到端：峰值 1M 输入 = 0.30 USD = 300,000 µUSD
	u := &core.Usage{Input: 1_000_000}
	reg.FillUsageCostAt("deepseek", "deepseek-v4-flash", u, at("2026-11-30T02:00:00Z"), "")
	if u.Cost.Input != 300_000 {
		t.Fatalf("峰值输入成本 = %d, want 300000（0.15 × 2 × 1M）", u.Cost.Input)
	}
	if u.Cost.Rule == "" {
		t.Fatal("应记录命中的规则")
	}
	// off-peak 同量 = 150,000
	u2 := &core.Usage{Input: 1_000_000}
	reg.FillUsageCostAt("deepseek", "deepseek-v4-flash", u2, at("2026-11-30T12:00:00Z"), "")
	if u2.Cost.Input != 150_000 {
		t.Fatalf("off-peak 输入成本 = %d, want 150000", u2.Cost.Input)
	}
}
