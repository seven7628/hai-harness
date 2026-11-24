// 画布浮层与画布快捷键的仲裁（P2-12 K4）。
//
// 画布的键盘监听挂在 window 上（拖动/微移/删除都要在焦点不在画布时也生效），所以浮层
// 一打开就会跟画布抢键：在缩放菜单里按方向键会微移节点、按 Delete 会删节点、按 Esc 会
// 先清画布选区而不是关菜单。
//
// 这里只维护一个**计数**（不是布尔）：缩放菜单、版本菜单、历史、导出、右键菜单
// 可以叠着开，关掉其中一个不该把画布的键盘还回去。计数是模块级的外部状态，不放进
// zustand —— 它每开一次浮层就会通知一次，不该引起整块画布重渲；画布的 keydown 直接
// 读 `overlayCount()`（事件发生时读，天然是最新值）。
//
// **只登记会挡住画布的浮层**：Ask 停靠条是非模态的（开着也能继续编辑画布），所以它
// 不登记（P1-3）—— 登记的结果是开一条条子就把 Cmd+Z / Cmd+A / Delete 全锁死。
//
// —— P1-C1 增量：几何遮挡（I8）——
//
// 原生 live 视图是**独立窗口**，压在所有 DOM 之上（计划 §4.2.6）：DOM 浮层盖不住它，
// 只能把它藏起来。所以除了"抢不抢键"，还要能回答"这个浮层此刻的矩形在哪"。
// 两件事的判据**不同**，因此不共用一份数据：
//   · 抢键：`useOverlayOpen(open)`（计数，非模态浮层不登记）；
//   · 遮挡：`data-board-occluder="1"` 标注 + `scanOccluders()`（几何，非模态的 Ask
//     条**要**标注 —— 它虽然不抢键，但被原生视图盖住就点不动了）。
//
// 为什么不建第二套注册表（一张 Map<id, rect>）：浮层的位置会随 resize/滚动/内容变化，
// 注册时量的矩形很快就过期。这里的唯一事实源是**那一刻的 DOM**（`getBoundingClientRect`），
// 所以在用的时候量，不缓存。本文件同时拥有"哪个浮层算遮挡"的选择器，仲裁仍只有一个出口。
import { useEffect } from 'react'

let count = 0

/** 当前打开的浮层数（>0 时画布不接管任何键）。 */
export function overlayCount(): number {
  return count
}

/**
 * 登记一个浮层，返回注销函数。
 *
 * 幂等：同一个调用点重复 acquire 会多计数，所以**必须**在组件里配 useEffect
 * （挂载 +1 / 卸载 -1），不要手动在事件回调里调。测试里可用它验证计数不泄漏。
 */
export function acquireOverlay(): () => void {
  count++
  let released = false
  return () => {
    if (released) return
    released = true
    count = Math.max(0, count - 1)
  }
}

/** 浮层组件用：`open` 为真时占用一个名额，关闭/卸载时归还。 */
export function useOverlayOpen(open: boolean): void {
  useEffect(() => {
    if (!open) return
    return acquireOverlay()
  }, [open])
}

// —— 几何遮挡（P1-C1 / I8）——

/**
 * 标在「打开时会压住画布」的浮层根元素上。
 *
 * 与服务端/持久化无关，纯 DOM 契约：`scanOccluders()` 只认这个属性，
 * 组件不需要 ref、不需要注册/注销（浮层卸载 = 元素消失 = 遮挡消失）。
 */
export const BOARD_OCCLUDER_ATTR = 'data-board-occluder'

/** 手势型遮挡：框选矩形存在的那几十毫秒里，原生视图必须让位（§3.3.5）。 */
const GESTURE_OCCLUDER_SELECTOR = '[data-board-marquee="1"]'

/** 屏幕坐标系（窗口 client CSS px）里的浮层矩形，与 getBoundingClientRect 同口径。 */
export interface OccluderRect {
  x: number
  y: number
  w: number
  h: number
}

export interface OccluderScan {
  /** 量得出来的浮层矩形（含 `null` 之外的确定事实；零面积的不会进来）。 */
  rects: OccluderRect[]
  /**
   * 有浮层开着，但一个矩形都没量到。
   *
   * 这不是"没遮挡"，是"不知道" —— I8 允许失败的方向只有"多藏一次"，所以调用方要按
   * 遮挡处理（与 P1-B `shouldHideLive` 对 `null` 的口径一致）。
   */
  pending: boolean
}

/** 单个元素 → 屏幕矩形；量不出来/零面积返回 null（零面积是确定事实，不当遮挡）。 */
export function rectOfElement(el: Element | null | undefined): OccluderRect | null {
  if (!el || typeof (el as Element).getBoundingClientRect !== 'function') return null
  let r: DOMRect
  try {
    r = (el as Element).getBoundingClientRect()
  } catch {
    return null
  }
  if (!r || !Number.isFinite(r.left) || !Number.isFinite(r.top)) return null
  if (!(r.width > 0) || !(r.height > 0)) return null
  return { x: r.left, y: r.top, w: r.width, h: r.height }
}

/**
 * 量出此刻所有会与画布抢像素的浮层（含框选手势）。
 *
 * `doc` 可注入：单测在 Node 里用假的 querySelectorAll/getBoundingClientRect 驱动，
 * 不需要浏览器。
 */
export function scanOccluders(doc: Document | null | undefined): OccluderScan {
  const rects: OccluderRect[] = []
  if (!doc || typeof doc.querySelectorAll !== 'function') {
    // 没有 DOM 就量不出来：只要还有浮层开着，就必须按"未决遮挡"处理。
    return { rects, pending: overlayCount() > 0 }
  }
  let found = 0
  // 两个选择器可能命中同一个元素（既标注了浮层、又是框选矩形）：只量一次，
  // 否则同一个矩形进两次会让"是不是有遮挡"看起来像两件事。
  const seen = new Set<Element>()
  for (const sel of [`[${BOARD_OCCLUDER_ATTR}="1"]`, GESTURE_OCCLUDER_SELECTOR]) {
    let list: ArrayLike<Element>
    try {
      list = doc.querySelectorAll(sel)
    } catch {
      continue
    }
    for (let i = 0; i < list.length; i++) {
      const el = list[i]
      if (seen.has(el)) continue
      seen.add(el)
      found++
      const r = rectOfElement(el)
      if (r) rects.push(r)
    }
  }
  // 开着但一个都没量到（还没布局 / 挂在别的容器里 / 忘了标注）→ 保守按遮挡处理。
  const pending = rects.length === 0 && (found > 0 || overlayCount() > 0)
  return { rects, pending }
}
