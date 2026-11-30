package provider

import (
	"testing"
	"time"
)

// TestCNWorkday 日历的两端都要钉住，两个方向都曾在「只按星期判」的实现里出错：
//   - 法定节假日落在周一到周五（国庆/春节）→ 必须判**非**工作日（否则峰值多算一倍）
//   - 调休上班的周六/周日 → 必须判工作日（否则峰值少算一倍，报表里看不出来）
//
// 数据来自国务院办公厅通知（见 price_calendar.go 的链接）。
func TestCNWorkday(t *testing.T) {
	cases := []struct {
		date string
		want bool
		why  string
	}{
		{"2026-11-30", true, "普通周一"},
		{"2026-11-28", false, "普通周六"},
		{"2026-11-29", false, "普通周日"},
		{"2026-10-01", false, "国庆（周四）"},
		{"2026-10-08", true, "国庆假期后第一个工作日（周四）"},
		{"2026-02-15", false, "春节（周日，本就非工作日）"},
		{"2026-02-17", false, "春节（周二）"},
		{"2026-01-04", true, "元旦调休上班（周日）"},
		{"2025-10-11", true, "国庆调休上班（周六）"},
		{"2027-01-31", true, "春节调休上班（周日）"},
		{"2028-10-02", true, "未收录年份退化为周一到周五（周一）"},
		{"2028-10-07", false, "未收录年份退化为周一到周五（周六）"},
	}
	for _, c := range cases {
		d, err := time.Parse("2006-01-02", c.date)
		if err != nil {
			t.Fatal(err)
		}
		if got := CNWorkday(d.Add(2 * time.Hour)); got != c.want {
			t.Errorf("CNWorkday(%s 02:00Z) = %v, want %v（%s）", c.date, got, c.want, c.why)
		}
	}
	// 时刻不影响判定：同一天的任何时刻结论一致（时段窗口由 Hours 管，不在这里）。
	d, _ := time.Parse("2006-01-02", "2026-11-30")
	for _, h := range []int{0, 3, 7, 13, 23} {
		if !CNWorkday(d.Add(time.Duration(h) * time.Hour)) {
			t.Fatalf("2026-11-30 %02d:00Z 应仍是工作日", h)
		}
	}
	// 零值：没有可信时刻 → 非工作日（时间条件在 MatchesContext 里整体不命中）。
	if CNWorkday(time.Time{}) {
		t.Fatal("零值 time 不应判为工作日")
	}
}

// TestPriceMatchIgnoresTimeRulesWithoutClock 没有可信请求时刻时，一切时间条件都不命中。
//
// 零值 time 是 1970-01-01（周四）：如果不守这条，「工作日 01-04/06-10 UTC」会**恰好命中**
// 并把价格凭空翻倍 —— 历史回放（TierAt 之外的路径）和只按规模选档的调用都会踩到。
func TestPriceMatchIgnoresTimeRulesWithoutClock(t *testing.T) {
	zero := time.Time{}
	// 时间条件：零时刻不命中
	for name, m := range map[string]PriceMatch{
		"days":        {Days: []time.Weekday{time.Monday}},
		"hours":       {Hours: []HourRange{{From: 0, To: 24 * 60}}},
		"cn_workday":  {CNWorkday: true},
		"date window": {DateFrom: "2026-01-01"},
	} {
		if m.MatchesContext(PriceContext{At: zero}) {
			t.Errorf("%s: 零时刻不应命中时间条件", name)
		}
		if !m.MatchesContext(PriceContext{At: time.Date(2026, 11, 30, 0, 30, 0, 0, time.UTC)}) {
			t.Errorf("%s: 有真实时刻时应命中", name)
		}
	}
	// 非时间条件不受影响：阶梯阈值、服务档位、子条件树
	if !(PriceMatch{MinPromptTokens: 1000}).MatchesContext(PriceContext{At: zero, PromptTokens: 2000}) {
		t.Error("规模条件与时刻无关，零时刻也应命中")
	}
	if !(PriceMatch{ServiceTier: "flex"}).MatchesContext(PriceContext{At: zero, Tier: "flex"}) {
		t.Error("档位条件与时刻无关，零时刻也应命中")
	}
	if (PriceMatch{Any: []PriceMatch{{Hours: []HourRange{{From: 0, To: 60}}}}}).MatchesContext(PriceContext{At: zero}) {
		t.Error("子条件里的时间条件同样不该在零时刻命中")
	}
}
