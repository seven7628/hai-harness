import { useCallback, useEffect, useRef, useState } from 'react'
import { LEFT_YIELD_INITIAL, leftYieldNext, rightShareOfWindow } from './layout'
import type { LeftYieldState } from './layout'

// 右栏让位（右栏太宽 → 左栏自动收起）的 React 接线：规则本体是 lib/layout 的纯函数
// （leftYieldNext：60/52 死区 + 「这次收起是不是规则干的」，有单测），这里只管
// 「什么时候量、把动作变成面板操作」。
//
// 为什么单独抽一层而不是全写在 App：跨过几十次无关重渲也要记住「左栏是不是我收的」——
// 组件 state 会跟着重渲重置，ref 才不会；抽出来之后 e2e 探针（e2e/verify_left_yield.mjs）
// 挂的是**同一份**实现，而不是照着 App 抄一份「长得像」的复制品。
export type LeftYieldWiring = {
  /** Hub / 右栏最大化期间规则休眠（这两处有自己的左右栏编排）。 */
  suppressed: boolean
  /** 左栏被固定（pin）：用户要求不自动折叠。 */
  pinned: boolean
  /** 左栏此刻**真实**是否展开（不是 store 意图：空间不足时库会拒绝 expand）。 */
  leftExpanded: boolean
  /**
   * 右栏此刻的像素宽。**必须在 effect 阶段读**（PassiveEffect 前 DOM 已提交）：
   * Group.onLayoutChanged 回调里读的是上一次布局的宽度（实测：resize('70%') 的回调里
   * getSize() 还是旧的 360px，规则会拿旧值判成「不宽」而静默不触发）。
   */
  rightPx: () => number
  /** 收起左栏（App 传 applyLeftPanelState(true)：同步镜像 + store）。 */
  collapse: () => void
  /** 展开左栏（App 传 restoreLeftPanel(true)：含「库拒绝 expand」时的回写核对）。 */
  restore: () => void
}

/**
 * 返回「报告一次布局变化」的回调：每次 Group.onLayoutChanged 都调一次（用户拖拽、
 * rightSize/预设比例、窗口约束都算）。回调本身不带数据 —— 真正要量的宽度在 effect 里读，
 * 那时 DOM 才是新的。
 */
export function useLeftYield(w: LeftYieldWiring): () => void {
  const { suppressed, pinned, leftExpanded, rightPx, collapse, restore } = w
  const state = useRef<LeftYieldState>(LEFT_YIELD_INITIAL)
  const [tick, setTick] = useState(0)
  const note = useCallback((): void => setTick((t) => t + 1), [])
  useEffect(() => {
    if (!tick) return
    const { state: next, action } = leftYieldNext(state.current, {
      rightShare: rightShareOfWindow(rightPx(), window.innerWidth),
      leftExpanded,
      pinned,
      suppressed,
    })
    // 先落状态再动手：collapse/restore 会同步改 leftExpanded，本 effect 随即重跑一次，
    // 那一次的判据必须是「规则已经执行过」而不是「正要执行」。
    state.current = next
    if (action === 'collapse') collapse()
    else if (action === 'restore') restore()
  }, [tick, suppressed, pinned, leftExpanded, rightPx, collapse, restore])
  return note
}
