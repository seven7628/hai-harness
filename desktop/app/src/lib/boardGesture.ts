// Board 的手势仲裁（P2-13）：指针集合 + 当前手势 → 这一下该起哪个手势。
//
// 为什么把仲裁抽成纯函数：多指手势的 bug 几乎全是"状态组合"错 —— 第二根手指落下时
// 前一个手势还在不在、鼠标拖动中途来了根手指、三根手指里抬起一根……这些在浏览器里
// 要真触屏才能复现，但判定本身是纯逻辑。`scripts/test-board-gesture.mjs` 把组合钉住，
// 画布只负责执行决定（真正改 DOM / 写视口）。
//
// 三条口径：
//   ① 单指触屏空白 = **框选**（不是平移）：Board 是编辑面，不是看图器；
//   ② 两根触屏 = pinch（k' = k0·dist/dist0，锚点 = 两指中点）+ 中点平移；
//   ③ 已有手势时新指针**只登记**，不启动新手势 —— 唯一的例外是"触屏单指手势被第二根
//      触屏手指升级成 pinch"（鼠标/笔的手势永远不被打断，否则鼠标拖一半被手掌碰一下就废）。
import type { BoardViewport } from './board'
import { zoomViewportAt } from './whiteboard'

export type PointerKind = 'touch' | 'mouse' | 'pen'

/** 一根还按着的指针（activePointersRef 的值）。坐标是**画布相对**屏幕 px。 */
export interface ActivePointer {
  id: number
  x: number
  y: number
  type: PointerKind
}

export type GestureKind = 'pan' | 'pinch' | 'marquee' | 'drag' | 'resize' | 'connect' | 'none'

/** 指针落下的位置属于哪一类目标（决定单指针起什么手势）。 */
export type GestureSurface = 'blank' | 'node' | 'handle' | 'port' | 'edge'

/** 正在跑的手势 + 它属于哪根指针 / 哪种设备。 */
export interface GestureOwner {
  kind: GestureKind
  pointerId: number
  type: PointerKind
}

export interface GesturePhase {
  surface: GestureSurface
  active?: GestureOwner | null
  /** MouseEvent.button：1 = 中键平移；5 = 笔的橡皮/桶键（也走平移）。 */
  button?: number
  /** 空格临时抓手。 */
  space?: boolean
}

export interface GestureDecision {
  kind: GestureKind
  /** 进 pinch 时把已有的单指手势取消掉（drag/resize 要 endGesture，marquee 要收框）。 */
  cancelActive: boolean
  /** pinch 的两根手指（id 升序）；其它手势为 null。 */
  pinchIds: [number, number] | null
}

const NONE: GestureDecision = { kind: 'none', cancelActive: false, pinchIds: null }

function decision(kind: GestureKind, extra: Partial<GestureDecision> = {}): GestureDecision {
  return { ...NONE, kind, ...extra }
}

/** 触屏指针按 id 升序：pinch 的两根手指要稳定（不能因为事件顺序每帧对调）。 */
function touchPointers(pointers: readonly ActivePointer[]): ActivePointer[] {
  return pointers.filter((p) => p.type === 'touch').sort((a, b) => a.id - b.id)
}

function pinchOf(touches: readonly ActivePointer[], cancelActive: boolean): GestureDecision {
  return decision('pinch', {
    cancelActive,
    pinchIds: [touches[0].id, touches[1].id],
  })
}

/**
 * 这一下指针按下（或移动）该干什么。
 *
 * 注意 `phase.active` 必须是**当前真的在跑**的手势：指针已经抬起的手势要由调用方清掉，
 * 否则这里会一直返回旧手势（"拖完了还在 drag"）。
 */
export function resolveGesture(
  pointers: readonly ActivePointer[],
  phase: GesturePhase,
): GestureDecision {
  const touches = touchPointers(pointers)
  const active = phase.active ?? null

  // ① 已有手势：先看第二根触屏手指能不能把它升级成 pinch。
  if (active) {
    if (touches.length >= 2 && active.type === 'touch' && active.kind !== 'pinch') {
      // 触屏单指（框选 / 拖节点 / 缩放 / 拉线）被第二根手指接管：这是**唯一**允许
      // 打断已有手势的情形，也是触屏用户唯一的缩放入口。
      return pinchOf(touches, true)
    }
    // 鼠标/笔的手势、已经在 pinch 的手势：新指针只登记（T5）。
    return decision(active.kind)
  }

  // ② 没有手势：两根手指同时落下 → 直接进 pinch（不需要先有单指手势）。
  if (touches.length >= 2) return pinchOf(touches, false)

  // ③ 单指针：先看"强制平移"（空格 / 中键 / 笔的侧键），再看落点。
  if (phase.space || phase.button === 1 || phase.button === 5) return decision('pan')
  switch (phase.surface) {
    case 'handle': return decision('resize')
    case 'port': return decision('connect')
    case 'node': return decision('drag')
    case 'edge': return decision('none')
    default:
      // 单指触屏空白 = 框选（不是平移）；鼠标空白也是框选。
      return decision('marquee')
  }
}

/** 指针类型的窄化：React 的 pointerType 是 string。 */
export function pointerKindOf(raw: string | undefined | null): PointerKind {
  return raw === 'touch' || raw === 'pen' ? raw : 'mouse'
}

// —— pinch 数学 ——

/** pinch 起点：按下第二根手指那一刻的视口、中点、两指距离。 */
export interface PinchBase {
  viewport: BoardViewport
  /** 两指中点（画布相对屏幕 px）。 */
  mid: { x: number; y: number }
  /** 两指距离（屏幕 px）。 */
  dist: number
}

export function pinchBaseAt(
  viewport: BoardViewport,
  a: { x: number; y: number },
  b: { x: number; y: number },
): PinchBase {
  return {
    viewport,
    mid: { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 },
    dist: Math.hypot(a.x - b.x, a.y - b.y),
  }
}

/**
 * 两指缩放 + 中点平移：`k' = k0 · dist/dist0`，锚点 = 两指中点。
 *
 * 两件事必须同时成立，否则手感是"缩放时画布乱跑"：
 *   ① 起始中点下方的世界点，缩放后仍在起始中点下方（zoomViewportAt 的锚点语义）；
 *   ② 中点自身移动了多少屏幕像素，视口就跟着平移多少（双指拖动画布）。
 * 距离为 0（两指完全重合）时按不缩放处理 —— 除以 0 会让 k 变成 Infinity/NaN。
 */
export function pinchViewport(
  base: PinchBase,
  a: { x: number; y: number },
  b: { x: number; y: number },
): BoardViewport {
  const mid = { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 }
  const dist = Math.hypot(a.x - b.x, a.y - b.y)
  const ratio = base.dist > 0 && dist > 0 ? dist / base.dist : 1
  const vp = zoomViewportAt(base.viewport, base.mid, base.viewport.k * ratio)
  return { x: vp.x + (mid.x - base.mid.x), y: vp.y + (mid.y - base.mid.y), k: vp.k }
}
