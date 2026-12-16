// 会话展示成本的口径（唯一实现）。
//
// 为什么不是「会话累计实收 > 0 ? 累计实收 : 累计清单价」（2026-12-14 报障）：那是一条按
// **累计值**求值的判据，会话中途会换基准 —— 配额端点（上游每笔自报 0）跑出 $23 清单价
// 之后，一笔本地折算的失败轮（$0.0418 实收）把整栏读数换成 $0.04 并卡在那里，用户读到的
// 是「切换 Provider/模型后 cost 从 0 开始计费」。
//
// 逐笔回落保证单调：这笔真扣了钱按实收，没扣钱按它值多少钱（清单价），只会加不会减。
// 实收 / 清单价本身仍各自独立记账（tooltip 两个数），这里只算**状态栏那一个数**。

/** 单笔调用的展示金额（USD）。 */
export function shownCostDelta(paid: number, list: number): number {
  return paid > 0 ? paid : list
}

/**
 * 从 checkpoint 还原展示值。
 *
 * 旧 record（bridge 升级前写入）没有 shown_cost_usd，逐笔历史也已不可得 —— 取实收/清单价
 * 的**较大者**：既不会把配额会话塌成那笔零星实收（本 bug 的现场），也不会把真扣费会话
 * 抬到它实际付的钱之上。Go 侧 view_reducer.Restore 用同一条回退，两边读数才不会在
 * 升级后的第一次提交里互相打架。
 */
export function shownCostFromCheckpoint(cp: {
  shown_cost_usd?: number
  cost_usd?: number
  list_cost_usd?: number
}): number {
  if (typeof cp.shown_cost_usd === 'number') return cp.shown_cost_usd
  const paid = cp.cost_usd ?? 0
  return Math.max(paid, cp.list_cost_usd ?? paid)
}
