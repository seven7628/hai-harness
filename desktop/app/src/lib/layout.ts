// 右栏布局换算（PR-01；2026-11 收口成「右重 + 自定义」两态）。
//
// 口径：ratio = 右栏占「除左栏实际宽度之外」的百分比；bias 是预设，拖拽后变 custom。
// 注意：左栏实际宽度由 leftExpanded 决定（rail 44 / 展开 236），**不是** leftPinned——
// 2026-09 的修复明确「预览不收左栏」，所以这里只接受调用方传入的真实左栏像素。
//
// 为什么删掉「平分 / 居中」两个预设：用户 2026-11 拍板右栏只有一种默认形态 ——
// 展开就是右重（64%），要别的宽度自己拖。留着两个按不中的按钮只会让「默认是哪个」
// 变成每次都要重新判断的问题。
export type RightBias = 'right' | 'custom'
export type RightLayout =
  | { open: false }
  | { open: true; bias: RightBias; ratio: number } // ratio = 右栏占「除左栏外」的百分比

// 只作文档/测试用的现状常量（布局换算已改成纯百分比，不再需要像素常量做分母）。
// 左栏宽度以 index.css --rail-w(44) 与 App collapsedSize(44)/defaultSize(236) 为准。
export const PX = {
  leftRail: 44,
  leftExpanded: 236,
} as const

export const BIAS_RATIO: Record<Exclude<RightBias, 'custom'>, number> = {
  right: 64,
}

const clamp = (v: number, lo: number, hi: number) => Math.max(lo, Math.min(hi, v))

/** 展开布局：默认（也是唯一预设）右重。 */
export function expand(bias: Exclude<RightBias, 'custom'> = 'right'): RightLayout {
  return { open: true, bias, ratio: BIAS_RATIO[bias] }
}

export const collapse: RightLayout = { open: false }

/**
 * 拖拽后换算：入参是 `react-resizable-panels` 的 layout 百分比（所有 panel 的 offsetWidth 之和为 100）。
 * 用百分比而不是像素——库的 layout% 与 `getSize().inPixels` 分母不同（后者不含 8px 分隔条），
 * 混用会把窄拖拽当抖动丢掉。ratio 仍然定义为「右栏占除左栏外的百分比」。
 */
export function afterDrag(rightPct: number, leftPct: number): RightLayout {
  const avail = Math.max(1, 100 - leftPct)
  const ratio = clamp(Math.round((rightPct / avail) * 100), 0, 100)
  return { open: true, bias: biasOfRatio(ratio), ratio }
}

/** 百分比 → 预设 bias（±1 容差），否则 custom */
export function biasOfRatio(ratio: number): RightBias {
  const known = (Object.entries(BIAS_RATIO) as [Exclude<RightBias, 'custom'>, number][]).find(
    ([, r]) => Math.abs(r - ratio) <= 1,
  )
  return known?.[0] ?? 'custom'
}

// —— 右栏让位：右栏太宽时左栏自动收成图标条 ——
//
// 口径（2026-12 用户提的优化点）：右栏占**整体界面宽度**达到 60% 时，左栏自动收成图标条；
// 右栏回落到 52% 以下再自动恢复。
//
// 为什么是 60% 而不是「一半」：右重预设是**除左栏外**可用宽度的 64%（BIAS_RATIO.right），
// 1280 窗口下已经是窗口的 51.8% —— 阈值取 50% 会让「打开标签自动展开右栏」每次都把左栏
// 收掉，导航凭空消失。60% 正好是文件标签的默认宽度（store 的 `innerWidth * 0.6`），也就是
// 「右栏要一整块屏幕来看东西」的那种状态。
//
// 为什么要死区（Schmitt），不是「一到线就收」：手动展开左栏会把右栏挤回 ~59%，如果按水平判，
// 下一秒就又收回去 —— ⌘B 看起来失灵。所以：>=60 进入「宽」区、<=52 才离开，中间这段状态
// 不变；一次让位只在**进入**时发生，用户随后怎么动左栏都不会被顶掉。
//
// 可达性：中栏 minSize=300px 是硬下限，所以「左栏 236 + 中栏 300」把右栏上限压到
// (窗口 - 244 - 300)：窗口窄于 ~1370 时右栏物理上到不了窗口的 60%（1280 下上限 57.5%），
// 规则自然不触发 —— 那不是 60% 太大，而是那个时候右栏确实占不到半屏以上。
//
// 恢复阈值比收起阈值低 8pp：恢复会让左栏从 44 涨到 236，右栏占比随之再掉 ~4pp，
// 两个阈值相同就会在线上反复「收→恢复→收」。
export const LEFT_YIELD = {
  collapseAt: 60,
  restoreAt: 52,
} as const

/** 规则状态：右栏是否在「宽」区（死区里保持不变）+ 这次收起是不是规则干的（才能自动恢复）。 */
export type LeftYieldState = { wide: boolean; auto: boolean }
export const LEFT_YIELD_INITIAL: LeftYieldState = { wide: false, auto: false }
/** 本轮要执行的动作；none = 只记账。 */
export type LeftYieldAction = 'none' | 'collapse' | 'restore'
export type LeftYieldEvent = {
  /** 右栏占整体界面宽度的百分比（用 rightShareOfWindow 从真实像素算，别传 layout%）。 */
  rightShare: number
  /** 左栏此刻是否真的展开（不是 store 意图 —— 空间不足时库会拒绝 expand）。 */
  leftExpanded: boolean
  /** 左栏被「固定」：用户明确要求不自动折叠。 */
  pinned: boolean
  /** Hub / 右栏最大化期间规则休眠（这两处有自己的左右栏编排，且都是临时视图）。 */
  suppressed: boolean
}

/**
 * 右栏占**整体界面宽度**的百分比。
 *
 * 不能直接拿 Group.onLayoutChanged 的 layout 百分比来比阈值：那个百分比的分母是「三栏可用宽」
 * = 窗口宽 − 两条 4px 分隔条，同一块面板按它算会偏大 0.2~0.6pp —— 右栏实际 59.8% 时被判成
 * 60.4%，规则就提前让位了。用面板真实像素 ÷ 窗口宽，边界才和眼睛看到的一致
 *（文件标签的默认宽度 `innerWidth * 0.6` 正好落在 60.0%，达线即让位）。
 */
export function rightShareOfWindow(rightPx: number, windowPx: number): number {
  return windowPx > 0 ? (rightPx / windowPx) * 100 : 0
}

/**
 * 右栏让位规则本体（纯函数，App 通过 useLeftYield 使用）。
 *
 * 次序固定，别调换：
 *   ① 先更新「宽」区状态（Schmitt：>=60 进、<=52 出，中间死区不变）；
 *   ② 被规则收起的左栏又被展开了 = 用户（或 Hub）接管 → 交还控制权，别再自动恢复；
 *   ③ 这一次「进入」宽区 → 左栏让位；这一次「离开」宽区 → 恢复（只恢复规则自己收的）。
 */
export function leftYieldNext(
  st: LeftYieldState,
  ev: LeftYieldEvent,
): { state: LeftYieldState; action: LeftYieldAction } {
  // 休眠期间状态整个冻结：进出 Hub 会把右栏收成 44px 再撑开，那不是用户对宽度的表态。
  if (ev.suppressed) return { state: st, action: 'none' }
  const s = clamp(ev.rightShare, 0, 100)
  const state: LeftYieldState = { ...st }
  if (state.wide) {
    if (s <= LEFT_YIELD.restoreAt) state.wide = false
  } else if (s >= LEFT_YIELD.collapseAt) {
    state.wide = true
  }
  const entered = !st.wide && state.wide
  const exited = st.wide && !state.wide
  if (state.auto && ev.leftExpanded) state.auto = false // ②
  if (entered && ev.leftExpanded && !ev.pinned) {
    state.auto = true
    return { state, action: 'collapse' } // ③
  }
  if (exited && state.auto && !ev.leftExpanded) {
    state.auto = false
    return { state, action: 'restore' } // ③
  }
  return { state, action: 'none' }
}

/**
 * 老数据归一化（会话视图从磁盘恢复的路径）。
 *
 * `even` / `center` 是已下线的预设：恢复成它们会让「打开就是右重」在**老会话**上悄悄失效
 *（新会话对、老会话不对，是最难复现的那类 bug）。所以这里把两者都迁到 right；
 * custom 原样保留 —— 用户亲手拖出来的宽度不该被一次改版抹掉。
 */
export function normalizeLayout(layout: RightLayout | undefined, rightExpanded: boolean): RightLayout {
  if (layout) {
    if (!layout.open) return layout
    return layout.bias === 'custom' ? layout : expand('right')
  }
  return rightExpanded ? expand('right') : collapse
}
