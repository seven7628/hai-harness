// view_reducer_shown_cost_test.go —— 会话展示成本的口径（2026-12-14 报障）。
//
// 用户报障原文：「为何某个会话切换 Provider 或者模型之后该会话的 cost 就从 0 开始计费了」。
// 现场（会话 s-1796892874480385000-1，18,372 次调用）：
//
//	实收 cost_usd      = $0.04184  ← 只有 1 笔：一次上游中断的失败调用，本地按用户价表折算
//	清单价 list_cost_usd = $22.98    ← 18,308 笔成功调用，上游每笔自报 Total=0（Zen Go 配额制）
//
// 旧口径把「实收 > 0 ? 实收 : 清单价」按**会话累计**求值：那笔失败轮之前实收恰好恒为 0，
// 状态栏显示清单价 ≈$23；之后实收 = $0.0418 > 0，整栏读数变成 $0.04 并卡在那里 ——
// 用户读到的是「cost 从 0 开始计费」。
//
// 三条契约（本文件钉住）：
//  1. 失败尝试的成本照旧记账（2026-09-23「失败尝试也要记账」，2026-12-14 用户再次确认：
//     「失败轮如果有计费肯定要记录」）—— 实收与清单价两侧都要进；
//  2. ShownCostUSD 是**逐笔回落**的展示值：Σ(每笔 实收 > 0 ? 实收 : 清单价)，
//     因此一笔本地折算的失败轮不可能把整栏读数从 $23 换成 $0.04；
//  3. 真扣费会话（上游自报金额）的展示值就是实收；中途换端点只加不减。
package main

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// 报告现场的量级：-$0.000188（一笔配额调用的清单价）与 $0.04184（一次失败轮的本地折算价）。
func approxUSD(t *testing.T, name string, got, want, eps float64) {
	t.Helper()
	if got < want-eps || got > want+eps {
		t.Fatalf("%s = %v, want %v (±%v)", name, got, want, eps)
	}
}

// TestShownCostSurvivesLocallyPricedFailure 用户报障现场：配额会话里冒出一笔本地折算的
// 失败轮，展示值必须继续按清单价往上走，而不是塌到那笔实收。
func TestShownCostSurvivesLocallyPricedFailure(t *testing.T) {
	ts := time.Now().Add(-time.Minute)
	r := NewViewReducer()
	meta := EventMeta{Provider: "opencodeqq"}

	// 配额端点的成功调用：上游自报实收 0，清单价按用户价目算（现场量级：两笔 ≈$22.98）。
	okUsage := &core.Usage{
		Input: 11947, Output: 214, CacheRead: 11776,
		Cost: core.Cost{Total: 0, ListTotal: 11_492_223, Priced: true, Source: core.CostSourceUpstream},
	}
	apply := func(ev events.Event) {
		t.Helper()
		if err := r.Apply(ev, meta); err != nil {
			t.Fatal(err)
		}
	}
	apply(evLLMStart(t, "r1", "q1", "deepseek-v4.1-flash", ts))
	apply(evLLMEnd(t, "r1", "q1", "deepseek-v4.1-flash", "ok", okUsage, ts.Add(time.Second)))
	apply(evLLMStart(t, "r1", "q2", "deepseek-v4.1-flash", ts.Add(2*time.Second)))
	apply(evLLMEnd(t, "r1", "q2", "deepseek-v4.1-flash", "ok", okUsage, ts.Add(3*time.Second)))

	before := r.Snapshot()
	approxUSD(t, "两笔成功后的实收", before.CostUSD, 0, 1e-9)
	approxUSD(t, "两笔成功后的清单价", before.ListCostUSD, 22.984446, 1e-6)
	approxUSD(t, "两笔成功后的展示值（=清单价）", before.ShownCostUSD, 22.984446, 1e-6)

	// 失败轮：上游中断、没给钱数，宿主按用户价表折算 $0.04184（Source=override）。
	failUsage := &core.Usage{
		Input: 276329, Output: 653,
		Cost: core.Cost{Total: 41840, ListTotal: 41840, Priced: true, Source: core.CostSourceOverride},
	}
	apply(evLLMStart(t, "r2", "q3", "deepseek-v4.1-flash", ts.Add(4*time.Second)))
	apply(evLLMError("r2", "q3", "deepseek-v4.1-flash", 1, false, "permanent", failUsage, ts.Add(5*time.Second)))

	cp := r.Snapshot()
	// 1) 失败轮照记（不能因为「本地折算」就当没发生）
	approxUSD(t, "失败轮后的实收", cp.CostUSD, 0.04184, 1e-9)
	// 2) 清单价同样要记（此前 llm_error 只进实收，缺了约 $0.0418 的清单价）
	approxUSD(t, "失败轮后的清单价", cp.ListCostUSD, 22.984446+0.04184, 1e-6)
	// 3) 展示值不得倒退：它继续按清单价走，并把那笔真实消耗加进来。
	//    旧口径（按会话累计求值：实收 > 0 ? 实收 : 清单价）这时会显示 $0.04184 ——
	//    正是用户报障的读数，所以这里的期望值必须显著大于它。
	approxUSD(t, "失败轮后的展示值", cp.ShownCostUSD, 22.984446+0.04184, 1e-6)
	if cp.ShownCostUSD < 1 {
		t.Fatalf("展示值塌到实收了（%v）：这就是报障现场", cp.ShownCostUSD)
	}
	if cp.ShownCostUSD < before.ShownCostUSD {
		t.Fatalf("展示值倒退：%v → %v（用户读到「cost 从 0 开始计费」）", before.ShownCostUSD, cp.ShownCostUSD)
	}
	if cp.ShownCostUSD < cp.CostUSD {
		t.Fatalf("展示值不能低于实收：shown=%v paid=%v", cp.ShownCostUSD, cp.CostUSD)
	}
}

// TestShownCostFollowsActualCharge 真扣费的端点：展示值就是实收（2026-11-30 决策不变），
// 中途切到配额端点后继续累加，不换基准、不倒退。
func TestShownCostFollowsActualCharge(t *testing.T) {
	ts := time.Now().Add(-time.Minute)
	r := NewViewReducer()

	// 上游自报 $0.021 的一笔。
	paidUsage := &core.Usage{
		Input: 100000, Output: 10000,
		Cost: core.Cost{Input: 15000, Output: 6000, Total: 21000, ListTotal: 21000, Priced: true, Source: core.CostSourceUpstream},
	}
	mustApply(t, r, evLLMStart(t, "r1", "q1", "deepseek-chat", ts))
	mustApply(t, r, evLLMEnd(t, "r1", "q1", "deepseek-chat", "ok", paidUsage, ts.Add(time.Second)))
	cp := r.Snapshot()
	approxUSD(t, "实收", cp.CostUSD, 0.021, 1e-9)
	approxUSD(t, "展示值（=实收）", cp.ShownCostUSD, 0.021, 1e-9)

	// 切到配额端点：这笔没扣钱，但值 $0.000188 → 展示值继续加。
	quotaUsage := &core.Usage{
		Input: 11947, Output: 214,
		Cost: core.Cost{Total: 0, ListTotal: 188, Priced: true, Source: core.CostSourceUpstream},
	}
	mustApply(t, r, evLLMStart(t, "r1", "q2", "deepseek-v4.1-flash", ts.Add(2*time.Second)))
	mustApply(t, r, evLLMEnd(t, "r1", "q2", "deepseek-v4.1-flash", "ok", quotaUsage, ts.Add(3*time.Second)))
	cp = r.Snapshot()
	approxUSD(t, "切换后的实收", cp.CostUSD, 0.021, 1e-9)
	approxUSD(t, "切换后的清单价", cp.ListCostUSD, 0.021188, 1e-6)
	approxUSD(t, "切换后的展示值（单调）", cp.ShownCostUSD, 0.021188, 1e-6)
}

// TestShownCostResetOnClear clear 只重置当前代际的展示值（lifetime 不变），与 cost_usd 一致。
func TestShownCostResetOnClear(t *testing.T) {
	ts := time.Now().Add(-time.Minute)
	r := NewViewReducer()
	u := &core.Usage{
		Input: 100000, Output: 10000,
		Cost: core.Cost{Total: 21000, ListTotal: 21000, Priced: true, Source: core.CostSourceUpstream},
	}
	mustApply(t, r, evLLMStart(t, "r1", "q1", "deepseek-chat", ts))
	mustApply(t, r, evLLMEnd(t, "r1", "q1", "deepseek-chat", "ok", u, ts.Add(time.Second)))
	r.Clear()
	cp := r.Snapshot()
	approxUSD(t, "clear 后展示值", cp.ShownCostUSD, 0, 1e-12)
	approxUSD(t, "clear 后实收", cp.CostUSD, 0, 1e-12)
}

// TestShownCostMigrationFromOldRecord 旧 record（bridge 升级前写入）没有 shown_cost_usd：
// 迁移取实收/清单价的较大者。缺了这条，升级后第一次提交会把前端按同一回退算出的读数
// 覆盖成「只剩升级后新调用」的 $0 —— 又是一次读数塌陷。
func TestShownCostMigrationFromOldRecord(t *testing.T) {
	old := &Checkpoint{
		CostUSD:     0.04184, // 那笔本地折算失败轮的实收
		ListCostUSD: 22.98,   // 18k 笔配额调用的清单价
		Usage:       Usage{Input: 3181510438, Output: 11610836},
	}
	r := NewViewReducer()
	if err := r.Restore(old); err != nil {
		t.Fatal(err)
	}
	cp := r.Snapshot()
	approxUSD(t, "迁移后的实收", cp.CostUSD, 0.04184, 1e-9)
	approxUSD(t, "迁移后的展示值", cp.ShownCostUSD, 22.98, 1e-6)

	// 全新会话（两项都是 0）迁移后仍为 0 —— 不能凭空造一个数出来。
	r2 := NewViewReducer()
	if err := r2.Restore(&Checkpoint{}); err != nil {
		t.Fatal(err)
	}
	approxUSD(t, "空 record 的展示值", r2.Snapshot().ShownCostUSD, 0, 1e-12)
}
