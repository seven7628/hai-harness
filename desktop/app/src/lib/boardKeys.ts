// Board 的键盘意图（P2-12 K1）：把「按了哪个键 + 焦点在哪」翻译成一个动作。
//
// 为什么是纯函数：键盘语义是这一轮唯一"看不见"的东西 —— 焦点、浮层、选中数三者的组合
// 在浏览器里很难覆盖（要真键盘、真焦点、真浮层），而它恰好是纯组合逻辑。抽出来之后
// `scripts/test-board-a11y.mjs` 能把整张真值表钉住，画布只管按 intent 执行。
//
// 三条口径（与 BoardCanvas 的 window 监听一一对应）：
//   ① 浮层打开时画布**不接管任何键**（Esc 也交给浮层自己：它才知道关什么、焦点还给谁）；
//   ② Cmd/Ctrl 组合一律不认（撤销/全选归画布自己的分支，输入法/系统快捷键不抢）；
//   ③ 空格只在节点/元素上是「切换选中」，在画布上仍是临时抓手 —— 判据是 focusKind，
//      不是"谁调的 handler"。

/** 焦点落在哪一类东西上（画布根 / 产物卡片 / 普通元素 / 连线 / 别的控件）。 */
export type KeyFocusKind = 'canvas' | 'node' | 'element' | 'edge' | 'other'

export type KeyIntentKind = 'select' | 'open' | 'delete' | 'nudge' | 'escape' | null

/** 微移步长：方向键 1px、Shift+方向键 10px（世界坐标，与白板的同一口径）。 */
export const NUDGE_STEP = 1
export const NUDGE_STEP_SHIFT = 10

export interface KeyInput {
  key: string
  shiftKey?: boolean
  metaKey?: boolean
  ctrlKey?: boolean
  /** 当前选中节点数：0 时 Delete / 方向键不该有副作用。 */
  selectionLen?: number
  focusKind?: KeyFocusKind
  /** 有浮层（缩放菜单 / 版本菜单 / 历史 / Ask / 导出 / 右键菜单）打开。 */
  overlayOpen?: boolean
}

export interface KeyIntent {
  kind: KeyIntentKind
  /** 仅 nudge 有意义：世界坐标步长（已带符号）。 */
  dx: number
  dy: number
  /** 仅 select 有意义：Shift 追加（而不是替换）。 */
  additive: boolean
}

const NONE: KeyIntent = { kind: null, dx: 0, dy: 0, additive: false }

function intent(kind: KeyIntentKind, extra: Partial<KeyIntent> = {}): KeyIntent {
  return { ...NONE, kind, ...extra }
}

/** 方向键 → 位移（不是方向键返回 null）。 */
function arrowDelta(key: string, shift: boolean): { dx: number; dy: number } | null {
  const step = shift ? NUDGE_STEP_SHIFT : NUDGE_STEP
  switch (key) {
    case 'ArrowLeft': return { dx: -step, dy: 0 }
    case 'ArrowRight': return { dx: step, dy: 0 }
    case 'ArrowUp': return { dx: 0, dy: -step }
    case 'ArrowDown': return { dx: 0, dy: step }
    default: return null
  }
}

/**
 * 一次 keydown 的意图。
 *
 * 判据顺序是有意的：浮层 > 修饰键 > Esc > 删除 > 微移 > 空格/回车。前面命中的直接返回，
 * 后面的分支不会"再补一刀"（否则 Esc 关浮层的同时又清一次选区）。
 */
export function keyIntentOf(input: KeyInput): KeyIntent {
  const {
    key,
    shiftKey = false,
    metaKey = false,
    ctrlKey = false,
    selectionLen = 0,
    focusKind = 'canvas',
    overlayOpen = false,
  } = input

  // ① 浮层优先：画布一条都不接。Esc 仍要报出去 —— 浮层自己监听 Esc，这条 intent 只用于
  //    断言"浮层期间画布没抢键"，画布不会执行它。
  if (overlayOpen) return key === 'Escape' ? intent('escape') : NONE

  // ② 带 Cmd/Ctrl 的组合留给各自的实现（撤销/重做/全选），这里不产生画布动作。
  if (metaKey || ctrlKey) return NONE

  if (key === 'Escape') return intent('escape')

  if (key === 'Delete' || key === 'Backspace') {
    return selectionLen > 0 ? intent('delete') : NONE
  }

  const d = arrowDelta(key, shiftKey)
  if (d) {
    if (!selectionLen) return NONE
    return intent('nudge', d)
  }

  const onItem = focusKind === 'node' || focusKind === 'element'
  if (key === ' ' || key === 'Spacebar') {
    // 画布上的空格是临时抓手（由画布自己的分支处理），这里只认节点/元素。
    return onItem ? intent('select') : NONE
  }

  if (key === 'Enter') {
    if (!onItem) return NONE
    // Shift+Enter = 追加选中（多选时不误开新标签页）；Enter = 打开/就地编辑。
    return shiftKey ? intent('select', { additive: true }) : intent('open')
  }

  return NONE
}
