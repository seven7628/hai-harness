package main

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// TestReducerKeepsListCost 订阅/额度端点（实收恒 0）的会话必须同时记住**清单价**，
// 否则状态栏只剩 `cost $0`，用户配的价目等于白填（2026-11-30 报障）。
//
// 两条路径都要守住：
//  1. 正常路径：宿主在 EventMeta 里给出 ListCostUSD（与 cost_usd 同源）；
//  2. 重放路径：record 损坏后用事件日志重建 —— EventMeta 只有 Provider，清单价只能
//     从 usage 自带的 Cost.ListTotal 取回。少了这条，重建之后历史轮次的「≈」会整段消失。
func TestReducerKeepsListCost(t *testing.T) {
	ts := time.Now().Add(-time.Minute)
	u := &core.Usage{
		Input: 100_000, Output: 10_000,
		Cost: core.Cost{Total: 0, ListTotal: 21_000, Priced: true, Source: core.CostSourceUpstream},
	}
	apply := func(r *ViewReducer, meta EventMeta) {
		t.Helper()
		if err := r.Apply(evLLMStart(t, "r1", "q1", "deepseek-v4.1-flash", ts), meta); err != nil {
			t.Fatal(err)
		}
		if err := r.Apply(evLLMEnd(t, "r1", "q1", "deepseek-v4.1-flash", "hi", u, ts.Add(time.Second)), meta); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("宿主注解", func(t *testing.T) {
		r := NewViewReducer()
		apply(r, EventMeta{Provider: "opencodeqq", ListCostUSD: 0.021})
		cp := r.Snapshot()
		if cp.CostUSD != 0 {
			t.Fatalf("实收应为 0（订阅内）：%v", cp.CostUSD)
		}
		if cp.ListCostUSD < 0.0209 || cp.ListCostUSD > 0.0211 {
			t.Fatalf("清单价 = %v, want 0.021", cp.ListCostUSD)
		}
	})

	t.Run("重放（只有 Provider）", func(t *testing.T) {
		r := NewViewReducer()
		apply(r, EventMeta{Provider: "opencodeqq"})
		cp := r.Snapshot()
		if cp.ListCostUSD < 0.0209 || cp.ListCostUSD > 0.0211 {
			t.Fatalf("重放后清单价丢了：%v（应从 usage.Cost.ListTotal 取回）", cp.ListCostUSD)
		}
	})

	t.Run("无清单价的旧数据", func(t *testing.T) {
		r := NewViewReducer()
		u2 := &core.Usage{Input: 1000, Output: 100}
		meta := EventMeta{Provider: "opencode", CostUSD: 0.00021}
		if err := r.Apply(evLLMStart(t, "r1", "q1", "glm-5.1", ts), meta); err != nil {
			t.Fatal(err)
		}
		if err := r.Apply(evLLMEnd(t, "r1", "q1", "glm-5.1", "hi", u2, ts.Add(time.Second)), meta); err != nil {
			t.Fatal(err)
		}
		cp := r.Snapshot()
		// 没有 ListTotal → 清单价 = 实收（不是 0）
		if cp.ListCostUSD < 0.0002 || cp.ListCostUSD > 0.00022 {
			t.Fatalf("无 ListTotal 时应等于实收，got %v", cp.ListCostUSD)
		}
	})
}
