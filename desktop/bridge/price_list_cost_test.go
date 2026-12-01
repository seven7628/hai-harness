package main

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// TestUpstreamZeroKeepsConfiguredListPrice 用户报障的现场（2026-11-30）：
//
//	自定义 provider（opencodeqq → opencode.ai/zen/go/v1）+ 手填价目
//	→ 状态栏 cost 恒 $0，尽管价目确实存在。
//
// 真因不是价目丢了：Zen 的 Go 计划是**配额制**，每笔响应都回 cost=0，于是「上游自报
// 优先」把 0 当成了实收（Source=upstream, Total=0），价目一条都没参与。
//
// 正确口径是两个数各归各：实收 0（账单事实），清单价按用户价目算（这些 token 值多少）。
// 这条用例走完整链路：userPriceTable → overrideRegistryLocked → registry.ApplyUsageCost。
func TestUpstreamZeroKeepsConfiguredListPrice(t *testing.T) {
	assertNoUserPrices(t)
	setUserPrice("opencodeqq", map[string]provider.ModelPrice{
		"deepseek-v4.1-flash": {Input: 0.15, CacheRead: 0.003, Output: 0.6},
	})
	t.Cleanup(func() { setUserPrice("opencodeqq", nil) })

	pc := &providerConfig{
		registry: provider.NewRegistry(),
		baseURL:  map[string]string{"opencodeqq": "https://opencode.ai/zen/go/v1"},
		models:   map[string]map[string]int64{"opencodeqq": {"deepseek-v4.1-flash": 1_000_000}},
	}
	pc.overrideRegistryLocked("opencodeqq")

	// 价目确实进了注册表（前置条件：否则下面测的是「无价」而不是「订阅端点」）
	if p, ok := pc.registry.PriceFor("opencodeqq", "deepseek-v4.1-flash"); !ok || p.Input != 0.15 {
		t.Fatalf("用户价未进注册表: %+v ok=%v", p, ok)
	}

	u := &core.Usage{Input: 100_000, Output: 10_000}
	up := provider.NewUpstreamCost()
	up.SetMicro(0) // 订阅内：上游说这一笔没扣钱
	pc.registry.ApplyUsageCost("opencodeqq", "deepseek-v4.1-flash", u, up)

	if u.Cost.Source != core.CostSourceUpstream || u.Cost.Total != 0 {
		t.Fatalf("实收应保持 0 且标 upstream：%+v", u.Cost)
	}
	// 100k × 0.15 + 10k × 0.6 = 15000 + 6000 = 21000 µUSD（$0.021）
	if u.Cost.ListTotal != 21_000 {
		t.Fatalf("清单价 = %d, want 21000（按用户价目）", u.Cost.ListTotal)
	}
	// 前端拿到的两个字段（llm_end extras）：实收 0、清单价 0.021
	if got := costUsd("opencodeqq", "deepseek-v4.1-flash", *u); got != 0 {
		t.Fatalf("cost_usd = %v, want 0（账单事实）", got)
	}
	if got := listCostUsd(*u); got < 0.0209 || got > 0.0211 {
		t.Fatalf("list_cost_usd = %v, want 0.021", got)
	}
}

// TestUpstreamChargedKeepsBothSame 上游真的收费时，清单价与实收并列但**不覆盖**实收
// （OpenRouter 这类按量计费的端点：用户不该看到两套互相矛盾的钱）。
func TestUpstreamChargedKeepsBothSame(t *testing.T) {
	assertNoUserPrices(t)
	setUserPrice("opencodeqq", map[string]provider.ModelPrice{
		"deepseek-v4.1-flash": {Input: 0.15, Output: 0.6},
	})
	t.Cleanup(func() { setUserPrice("opencodeqq", nil) })
	pc := &providerConfig{
		registry: provider.NewRegistry(),
		baseURL:  map[string]string{"opencodeqq": "https://opencode.ai/zen/go/v1"},
		models:   map[string]map[string]int64{"opencodeqq": {"deepseek-v4.1-flash": 1_000_000}},
	}
	pc.overrideRegistryLocked("opencodeqq")

	u := &core.Usage{Input: 100_000, Output: 10_000}
	up := provider.NewUpstreamCost()
	up.SetMicro(99_000) // 上游说实际扣了 $0.099
	pc.registry.ApplyUsageCost("opencodeqq", "deepseek-v4.1-flash", u, up)
	if u.Cost.Total != 99_000 {
		t.Fatalf("实收被覆盖了：%+v", u.Cost)
	}
	if u.Cost.ListTotal != 21_000 {
		t.Fatalf("清单价应并行给出 21000, got %d", u.Cost.ListTotal)
	}
}

// TestMetricsHistoricUpstreamZeroGetsListValue 历史行（没有 ListTotal 的旧数据）在报表里
// 也要有清单价：订阅端点的旧行全是 upstream/Total=0，不按价目重算的话，用户翻历史
// 只会看到「这辈子一分钱没花」。
func TestMetricsHistoricUpstreamZeroGetsListValue(t *testing.T) {
	assertNoUserPrices(t)
	setUserPrice("opencodeqq", map[string]provider.ModelPrice{
		"deepseek-v4.1-flash": {Input: 0.15, Output: 0.6},
	})
	t.Cleanup(func() { setUserPrice("opencodeqq", nil) })

	s := testStore(t)
	day := time.Date(2026, 11, 30, 10, 0, 0, 0, time.Local)
	// 旧行：上游实收 0、没有 ListTotal（当时还没有这个概念）
	mustRecord(t, s, day, "/ws", "s1", "opencodeqq", "deepseek-v4.1-flash", core.Usage{
		Input: 100_000, Output: 10_000,
		Cost: core.Cost{Total: 0, Priced: true, Source: core.CostSourceUpstream},
	})
	rep, err := s.Aggregate(MetricsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Total.CostUsd != 0 {
		t.Fatalf("实收应保持 0（账单事实）：%v", rep.Total.CostUsd)
	}
	// 100k×0.15 + 10k×0.6 = 0.021
	if abs(rep.Total.ListCostUsd-0.021) > 1e-9 {
		t.Fatalf("历史行的清单价 = %v, want 0.021", rep.Total.ListCostUsd)
	}
}
