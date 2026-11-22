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
