// Board 画布：网格背景、世界层 transform、手势（平移 / 缩放 / 拖动 / 缩放节点 / 框选）、选择、快捷键。
//
// 坐标约定与白板一致：`viewport.{x,y}` 是屏幕像素偏移、`k` 是缩放；世界层用
// `translate(x,y) scale(k)` 一次变换，因此节点/箭头/手柄都只写世界坐标。
//
// 与 WhiteboardCanvas 的差别（Phase 2A 的边界 + P0-1 几何编辑）：
//   · 没有工具条与就地编辑以外的编辑面：元素渲染仍复用白板视图；
//   · 多一类节点：ArtifactNode（产物卡片，双击进产物标签）；
//   · 几何编辑：8 个缩放手柄（保持屏幕 8px，靠 --wb-k 反缩放）、空白拖拽框选、
//     方向键微移、8px 网格 + 相邻边缘/中线吸附；
//   · 拖动/缩放只改热路径（moveNode / setNodeFrame），pointerup 时由 endGesture
//     把整段手势合并成**一条**历史，并落盘；
//   · 连线（P0-2）：选中节点上的 4 个端口拖出预览线、落到另一节点建边；点边/键盘选中、
//     双击改标签、Delete 删除。线的渲染在 BoardEdges，本文件只管手势与「选中谁」。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { useLang, useT } from '../../i18n'
import { useAppStore } from '../../store/useAppStore'
import {
  syncBoardSize,
  useBoardStore,
  type BoardFrameUpdate,
  type BoardMoveUpdate,
} from '../../store/useBoardStore'
import {
  boardHeadWidth,
  isArtifactNode,
  type BoardElement,
  type BoardFrame,
  type BoardNode,
  type BoardViewport,
} from '../../lib/board'
import type { BoardOp } from '../../lib/boardOps'
import { BOARD_ARTIFACT_MIME, boardDropPoint, parseBoardDrag } from '../../lib/boardDrag'
import { keyIntentOf, type KeyFocusKind } from '../../lib/boardKeys'
import { ctxMenuPoint } from '../../lib/boardMenu'
import {
  pinchBaseAt,
  pinchViewport,
  pointerKindOf,
  resolveGesture,
  type ActivePointer,
  type GestureOwner,
  type GestureSurface,
  type PinchBase,
  type PointerKind,
} from '../../lib/boardGesture'
import { overlayCount, useOverlayOpen } from '../../lib/boardOverlay'
import { isSelectionTap } from '../../lib/renderSession'
import { canvasLiveBlocksEscape } from '../../lib/canvasLive'
import {
  arrowEndpoints,
  rectEdgePoint,
  screenToWorld,
  zoomViewportAt,
} from '../../lib/whiteboard'
import WhiteboardElementView, { type EditField } from '../whiteboard/WhiteboardElementView'
import ArtifactNodeView from './ArtifactNodeView'
import { findGroup, groupBounds } from '../../lib/variantGroup'
import { compareBaseMember, compareFailKey, planComparePair, type ComparePairPlan } from '../../lib/variantCompare'
import { pendingSlots } from '../../lib/boardGenerate'
import { matrixGrid } from '../../lib/variantMatrix'
import GroupHead from './GroupHead'
import BoardCompareBar from './BoardCompareBar'
import BoardComments from './BoardComments'
import BoardCanvasLive from './BoardCanvasLive'
import BoardEdges, { EdgeLabelEditor } from './BoardEdges'
import { useMenuKeys } from './useMenuKeys'
import './boardEdges.css'

type Rect = BoardFrame
type ResizeHandle = 'nw' | 'n' | 'ne' | 'e' | 'se' | 's' | 'sw' | 'w'

interface DragState {
  pointerId: number
  sx: number
  sy: number
  ids: string[]
  origins: Map<string, Rect>
  /** 手势开始时的选区包围盒：吸附以它为准，避免每帧累积误差。 */
  box: Rect
  moved: boolean
  /** 按下的那个节点（收拢选区用）与这次按下是不是 Shift 追加。 */
  pressedId: string
  additive: boolean
  /**
   * 「按下的是多选里的一个」：按下时**不能**立刻收拢（否则整组拖动就废了），
   * 等 pointerup 发现没拖动再收拢成单选。
   */
  collapse: boolean
  /**
   * 按下的是**页面区**（快照）而不是卡头/描边：位移 < 4px 时按 §3.6.1 的口径
   * "选中 + 热切换（几何允许时）"，≥ 4px 仍是普通拖动。
   */
  pageArea: boolean
}

interface ResizeState {
  pointerId: number
  handle: ResizeHandle
  sx: number
  sy: number
  ids: string[]
  origins: Map<string, Rect>
  mins: Map<string, { w: number; h: number }>
  box: Rect
  /** 该轴允许的最小缩放比（多选时取最紧的那个，保证谁都缩不到最小尺寸以下）。 */
  minSx: number
  minSy: number
  moved: boolean
  /**
   * `⌥` 是否按下（按下时记一次，拖动中跟着 pointermove 更新）。
   *
   * 它决定这次缩放**怎么被解释**：默认只缩 frame（快照等比 contain，viewport 不变）；
   * `⌥` = 把 frame 宽度当成新的设计宽度（reflow + 重截，计划 §3.1.3）。
   * 判定在松手时做一次（viewportAfterAltResize），拖的过程中 viewport 不动 ——
   * 否则每帧都是一次文档编辑。
   */
  alt: boolean
}

interface MarqueeState {
  pointerId: number
  /** 起点：相对画布左上角的屏幕 px（框选矩形也按屏幕画，不吃 k）。 */
  sx: number
  sy: number
  base: string[]
  additive: boolean
  moved: boolean
}

interface PanState {
  pointerId: number
  sx: number
  sy: number
  vx: number
  vy: number
}

/** 从端口拉线：起点固定是 `from`，终点跟着指针走。 */
interface ConnectState {
  pointerId: number
  from: string
  sx: number
  sy: number
  /** 2px 死区：点一下端口不该留下一条 0 长度的预览线。 */
  moved: boolean
}

interface ConnectPreview {
  from: string
  /** 指针的世界坐标（预览线终点）。 */
  x: number
  y: number
  /** 指针正下方的落点节点（null = 空白/自身，松手即取消）。 */
  target: string | null
}

const GRID_LINE = 120
const GRID_DOT = 24
const HANDLES: readonly ResizeHandle[] = ['nw', 'n', 'ne', 'e', 'se', 's', 'sw', 'w']
/** 吸附网格：世界坐标 8px（board.json 里的坐标因此始终是 8 的倍数附近，便于对齐）。 */
const SNAP_GRID = 8
/** 相邻节点边缘/中线吸附阈值：**屏幕** 6px，换算世界单位要除以 k。 */
const SNAP_SCREEN = 6
/** 触屏长按弹菜单的时长（T3）：与移动端「长按 = 上下文菜单」的肌肉记忆对齐。 */
const LONG_PRESS_MS = 500
/** 长按期间允许的抖动：超过就当成拖动/框选，不再弹菜单。 */
const LONG_PRESS_SLOP = 8
/** 复制节点的偏移（世界坐标）：完全重叠的副本用户看不见也点不中。 */

/**
 * 指针捕获的防御（P2-13 T7）。
 *
 * `setPointerCapture` 对**合成** PointerEvent（测试/调试里 dispatchEvent 造的）会抛
 * NotFoundError：那个 pointerId 根本没有对应的真实指针。捕获失败只是「指针拖出画布后
 * 收不到续帧」，不该让整条手势路径炸掉 —— 所以一律 try/catch，不当错误处理。
 */
function capturePointer(el: Element | null, pointerId: number): void {
  try {
    el?.setPointerCapture(pointerId)
  } catch {
    /* 合成指针 / 指针已消失：没有捕获也能继续 */
  }
}

function releasePointer(el: Element | null, pointerId: number): void {
  try {
    if (el?.hasPointerCapture(pointerId)) el.releasePointerCapture(pointerId)
  } catch {
    /* 同上 */
  }
}

/** 最小尺寸：产物卡片要留得下标题栏 + 一张看得清的封面；普通元素是白板卡片的下限。 */
const MIN_ARTIFACT = { w: 240, h: 160 }
const MIN_ELEMENT = { w: 120, h: 80 }

const HANDLE_LABEL: Record<ResizeHandle, { zh: string; en: string }> = {
  nw: { zh: '缩放：左上角', en: 'Resize: top-left' },
  n: { zh: '缩放：上边', en: 'Resize: top' },
  ne: { zh: '缩放：右上角', en: 'Resize: top-right' },
  e: { zh: '缩放：右边', en: 'Resize: right' },
  se: { zh: '缩放：右下角', en: 'Resize: bottom-right' },
  s: { zh: '缩放：下边', en: 'Resize: bottom' },
  sw: { zh: '缩放：左下角', en: 'Resize: bottom-left' },
  w: { zh: '缩放：左边', en: 'Resize: left' },
}

/**
 * 连接端口：方向 → 卡片边框上的锚点。端口是**画布级**覆盖层（与缩放手柄同一套），
 * 节点视图保持只读 —— 把拉线塞进 ArtifactNodeView / WhiteboardElementView 会让两个
 * 视图各写一遍手势，而且「从哪个节点出发」在多选时说不清，所以只在单选时出现。
 */
const PORTS = ['top', 'right', 'bottom', 'left'] as const
type PortDir = (typeof PORTS)[number]

const PORT_LABEL: Record<PortDir, { zh: string; en: string }> = {
  top: { zh: '从此处拉线（上）', en: 'Drag a connection (top)' },
  right: { zh: '从此处拉线（右）', en: 'Drag a connection (right)' },
  bottom: { zh: '从此处拉线（下）', en: 'Drag a connection (bottom)' },
  left: { zh: '从此处拉线（左）', en: 'Drag a connection (left)' },
}

const EDGE_COPY = {
  /** 同 from/to 只留一条：两条完全重叠的线用户既看不见也点不中第二条。 */
  dup: { zh: '这两个节点之间已有连线', en: 'These nodes are already connected' },
}

/** 上下文菜单的固定条目顺序（与 `bd.ctx.*` 一一对应）。 */
const CTX_ACTIONS = ['open', 'select', 'delete', 'copy'] as const

/**
 * 菜单项（P2-5 起不再是"一个常量数组"）：产物节点在「打开」之后多两项对比动作，
 * 禁用时**文案或 title 说清为什么**，而不是灰一个没解释的按钮。
 */
type CtxAction = (typeof CTX_ACTIONS)[number] | 'setBase' | 'compare'

interface CtxItem {
  action: CtxAction
  label: string
  hint: string
  disabled: boolean
  danger?: boolean
}

/** 节点在世界层的矩形：ArtifactNode 用 frame，普通元素是平铺的 x/y/w/h。 */
function nodeRect(n: BoardNode): Rect {
  return isArtifactNode(n) ? n.frame : { x: n.x, y: n.y, w: n.w, h: n.h }
}

function minSizeOf(n: BoardNode): { w: number; h: number } {
  return isArtifactNode(n) ? MIN_ARTIFACT : MIN_ELEMENT
}

function unionRect(rects: readonly Rect[]): Rect | null {
  if (!rects.length) return null
  let x1 = Infinity
  let y1 = Infinity
  let x2 = -Infinity
  let y2 = -Infinity
  for (const r of rects) {
    x1 = Math.min(x1, r.x)
    y1 = Math.min(y1, r.y)
    x2 = Math.max(x2, r.x + r.w)
    y2 = Math.max(y2, r.y + r.h)
  }
  if (!Number.isFinite(x1)) return null
  return { x: x1, y: y1, w: Math.max(1, x2 - x1), h: Math.max(1, y2 - y1) }
}

/** 相交即选中（不要求完全包含）：与白板/常见画布工具一致，小节点也能被框住。 */
function rectsIntersect(a: Rect, b: Rect): boolean {
  return a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h
}

function snapGrid(v: number): number {
  return Math.round(v / SNAP_GRID) * SNAP_GRID
}

/** 在候选坐标里找最近的一处吸附（返回位移），阈值外返回 null。 */
function edgeDelta(edges: readonly number[], targets: readonly number[], tol: number): number | null {
  let best = Infinity
  for (const e of edges) {
    for (const t of targets) {
      const d = t - e
      if (Math.abs(d) <= tol && Math.abs(d) < Math.abs(best)) best = d
    }
  }
  return Number.isFinite(best) ? best : null
}

/** 单条边吸附：优先相邻节点边缘/中线，没有命中就落 8px 网格。 */
function snapEdge(v: number, targets: readonly number[], tol: number): number {
  const d = edgeDelta([v], targets, tol)
  return d === null ? snapGrid(v) : v + d
}

/** 其它节点的左/中/右、上/中/下：吸附的候选线。 */
function snapTargets(nodes: readonly BoardNode[], skip: readonly string[]): { xs: number[]; ys: number[] } {
  const xs: number[] = []
  const ys: number[] = []
  for (const n of nodes) {
    if (skip.includes(n.id)) continue
    const r = nodeRect(n)
    xs.push(r.x, r.x + r.w / 2, r.x + r.w)
    ys.push(r.y, r.y + r.h / 2, r.y + r.h)
  }
  return { xs, ys }
}

/**
 * 拖动的最终位移：先看相邻节点的边/中线（6px 屏幕内），没命中就落 8px 网格。
 * 输入输出都是世界坐标 —— 阈值在调用方换算成世界单位（6 / k）。
 */
function snapMoveDelta(
  box: Rect,
  dx: number,
  dy: number,
  xs: readonly number[],
  ys: readonly number[],
  tol: number,
): { dx: number; dy: number } {
  const rawX = box.x + dx
  const rawY = box.y + dy
  const ex = edgeDelta([rawX, rawX + box.w / 2, rawX + box.w], xs, tol)
  const ey = edgeDelta([rawY, rawY + box.h / 2, rawY + box.h], ys, tol)
  const nx = ex === null ? snapGrid(rawX) : rawX + ex
  const ny = ey === null ? snapGrid(rawY) : rawY + ey
  return { dx: nx - box.x, dy: ny - box.y }
}

/**
 * 缩放的最终矩形（世界坐标）。
 *
 * 只吸「正在拖的那条边」：拖右下角时左上角必须钉死，否则整块会漂。缩到最小尺寸以下
 * 时把**被拖的那条边**推回去，而不是把对边拉过来（对边是用户的锚点）。
 * 多选按包围盒的缩放比等比换算每个节点，并各自再夹一次最小值。
 */
function resizedRects(
  rs: Pick<ResizeState, 'handle' | 'box' | 'origins' | 'mins' | 'minSx' | 'minSy'>,
  dx: number,
  dy: number,
  xs: readonly number[],
  ys: readonly number[],
  tol: number,
): Map<string, Rect> {
  const box = rs.box
  const west = rs.handle.includes('w')
  const east = rs.handle.includes('e')
  const north = rs.handle.includes('n')
  const south = rs.handle.includes('s')
  let left = box.x
  let right = box.x + box.w
  let top = box.y
  let bottom = box.y + box.h
  if (west) left = snapEdge(box.x + dx, xs, tol)
  if (east) right = snapEdge(box.x + box.w + dx, xs, tol)
  if (north) top = snapEdge(box.y + dy, ys, tol)
  if (south) bottom = snapEdge(box.y + box.h + dy, ys, tol)
  // 最小尺寸：按包围盒换算成缩放比的下限，再把被拖的那条边推回去。
  const minW = box.w * rs.minSx
  const minH = box.h * rs.minSy
  if (right - left < minW) {
    if (west) left = right - minW
    else if (east) right = left + minW
  }
  if (bottom - top < minH) {
    if (north) top = bottom - minH
    else if (south) bottom = top + minH
  }
  const sx = right > left ? (right - left) / box.w : 1
  const sy = bottom > top ? (bottom - top) / box.h : 1
  const rects = new Map<string, Rect>()
  for (const [id, o] of rs.origins) {
    const min = rs.mins.get(id) ?? MIN_ELEMENT
    rects.set(id, {
      x: Math.round(left + (o.x - box.x) * sx),
      y: Math.round(top + (o.y - box.y) * sy),
      w: Math.max(min.w, Math.round(o.w * sx)),
      h: Math.max(min.h, Math.round(o.h * sy)),
    })
  }
  return rects
}

/**
 * 按 key 缓存「每个节点一个」的回调（P2-11）。
 *
 * `onPointerDown={onNodePointerDown(node.id)}` 每帧都是新闭包：节点组件加了 `memo` 也
 * 一样被打穿，拖一个节点会让其余 499 个跟着重渲 —— 比 store 通知本身还贵。
 *
 * 缓存里的壳子只做一件事：转发给**最新一次 render** 的 `build(key)`。所以命中缓存
 * 不会拿到旧 state（闭包读的是 store / ref，不是 render 期快照）。
 */
function useKeyedCallback<K, A extends unknown[], R>(
  build: (key: K) => (...args: A) => R,
): (key: K) => (...args: A) => R {
  const cache = useRef(new Map<K, (...args: A) => R>())
  const buildRef = useRef(build)
  buildRef.current = build
  return useCallback((key: K) => {
    // 键是节点 id（只增不减）：一块板开很久、Agent 反复加删节点时会攒壳子。
    // 超过上限就整体丢弃 —— 代价只是那一帧多渲一次，不会影响正确性。
    if (cache.current.size > 4096) cache.current.clear()
    let fn = cache.current.get(key)
    if (!fn) {
      fn = (...args: A): R => buildRef.current(key)(...args)
      cache.current.set(key, fn)
    }
    return fn
  }, [])
}

export default function BoardCanvas() {
  const t = useT()
  const lang = useLang()
  const board = useBoardStore((s) => s.board)
  const viewport = useBoardStore((s) => s.viewport)
  const selection = useBoardStore((s) => s.selection)
  const ready = useBoardStore((s) => s.ready)
  // P2-A 对比模式：只订阅切片引用（hover 变化会换对象 → 只有成员的 data-* 会变）。
  const compare = useBoardStore((s) => s.compare)
  /**
   * P2-5：进对比的那一次视口过渡（180ms，CSS 动画，见 board.css 的 bd-vp-settle）。
   *
   * 只在 `compare.groupId` **变化**时换一份起点：进入 → 记下"进入前的视口"；
   * 退出 → 清空（下一次进入会重新记）。用 render 期的条件 setState（React 的
   * "props 变了就调整 state"）而不是 useEffect：世界层必须与新的 transform 在
   * **同一帧**拿到起点变量，否则会先闪一帧终点再跳回起点。
   */
  const [vpEnter, setVpEnter] = useState<{ groupId: string | null; from: BoardViewport | null }>({
    groupId: null,
    from: null,
  })
  const compareGroupId = compare?.groupId ?? null
  if (vpEnter.groupId !== compareGroupId) {
    setVpEnter({ groupId: compareGroupId, from: compareGroupId && compare ? compare.savedViewport : null })
  }
  const vpFrom = vpEnter.from
  const vpEnterVars = vpFrom
    ? ({
        '--vp-fx': `${vpFrom.x}px`,
        '--vp-fy': `${vpFrom.y}px`,
        '--vp-fk': vpFrom.k,
      } as React.CSSProperties)
    : null
  // P2-C 生成意图：**临时态**，只用来画一层占位覆盖（不是 BoardNode）。
  const generation = useBoardStore((s) => s.generation)

  const rootRef = useRef<HTMLDivElement>(null)
  const panRef = useRef<PanState | null>(null)
  const dragRef = useRef<DragState | null>(null)
  const resizeRef = useRef<ResizeState | null>(null)
  const marqueeRef = useRef<MarqueeState | null>(null)
  const connectRef = useRef<ConnectState | null>(null)
  /** 边选中的 ref 镜像：window 键盘监听只挂一次，读 state 会读到闭包里的旧值。 */
  const edgeSelRef = useRef<string | null>(null)
  const noteTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const rafRef = useRef(0)
  const pendingRef = useRef<{ dx: number; dy: number } | null>(null)
  const pendingResizeRef = useRef<Map<string, Rect> | null>(null)
  const spaceRef = useRef(false)
  /**
   * 视口写入的 rAF 合并（P2-11）：wheel / 中键平移每个事件都直接 setViewport 会让整块
   * 画布（含网格背景）按事件频率重渲 —— trackpad 一秒能发几百个事件，而屏幕只有 60 帧。
   * 这里把「下一帧要写的视口」攒在 ref 里，一帧只写一次；手势结束（pointerup）与卸载时
   * 显式收尾，所以最终落点不依赖"最后一次事件刚好被渲染"。
   */
  const vpRef = useRef<BoardViewport | null>(null)
  const vpRafRef = useRef(0)
  /**
   * 还按着的指针（T1）：pointerdown 登记、pointerup/pointercancel 删除。
   * 坐标是**画布相对**屏幕 px（与 viewport.x/y 同一空间），两指 pinch 直接拿它算中点。
   */
  const activePointersRef = useRef(new Map<number, ActivePointer>())
  /** 正在跑的 pinch（两根手指 + 起点）：null = 没在 pinch（T2）。 */
  const pinchRef = useRef<{ ids: [number, number]; base: PinchBase } | null>(null)
  /** 长按菜单的计时器（T3）：移动 >8px 或抬起即取消。 */
  const longPressRef = useRef<{ x: number; y: number; id: string; timer: ReturnType<typeof setTimeout> } | null>(null)
  /**
   * 手柄/端口子树里是否有焦点（K6）。卸载时浏览器不保证补发 blur，所以只能记「刚才焦点
   * 在里面」，等选区变化后的那一帧再判断它是不是已经没了。
   */
  const innerFocusRef = useRef(false)
  const handlesRef = useRef<HTMLDivElement>(null)
  const portsRef = useRef<HTMLDivElement>(null)
  const ctxRef = useRef<HTMLDivElement>(null)

  const [panning, setPanning] = useState(false)
  const [space, setSpace] = useState(false)
  /** `⌥` 缩放的即时提示（松手就消失）：用户得看得出这次是"改设计宽度"而不是"放大卡片"。 */
  const [altResize, setAltResize] = useState(false)
  const [marquee, setMarquee] = useState<Rect | null>(null)
  const [editing, setEditing] = useState<{ id: string; field: EditField } | null>(null)
  const [connect, setConnect] = useState<ConnectPreview | null>(null)
  const [edgeSel, setEdgeSel] = useState<string | null>(null)
  const [edgeEdit, setEdgeEdit] = useState<{ id: string; value: string } | null>(null)
  const [edgeNote, setEdgeNote] = useState('')
  /** 正在把产物拖到画布上（P1-5）：只做视觉提示，不写文档。 */
  const [dropActive, setDropActive] = useState(false)
  /** 上下文菜单（T3）：右键与触屏长按共用；坐标是画布相对屏幕 px。 */
  // `pair` 在**右键那一刻**算好（见 openCtxMenuAt）：右键会先把选区换成被点的节点，
  // 换完再算 "与当前对比" 就永远只有一个节点了（P2-5）。
  const [ctxMenu, setCtxMenu] = useState<{ x: number; y: number; id: string; pair: ComparePairPlan } | null>(null)
  // 菜单打开时画布不接管键盘（K4）：否则 Esc 先清选区、↑↓ 会微移节点。
  useOverlayOpen(!!ctxMenu)

  /** 边选中：与节点选中**互斥**（选边就清节点；选节点时由 onNodePointerDown 反向清）。 */
  const selectEdge = useCallback((id: string | null): void => {
    edgeSelRef.current = id
    setEdgeSel(id)
    if (id) useBoardStore.getState().clearSelection()
  }, [])

  /** 画布内的轻提示（重复连线等）：不占用 store 的 note —— 那条通道属于保存/冲突。 */
  const showNote = useCallback((msg: string): void => {
    setEdgeNote(msg)
    if (noteTimer.current) clearTimeout(noteTimer.current)
    noteTimer.current = setTimeout(() => setEdgeNote(''), 2600)
  }, [])

  useEffect(() => () => {
    if (noteTimer.current) clearTimeout(noteTimer.current)
  }, [])

  const deleteEdge = useCallback((id: string): void => {
    useBoardStore.getState().applyOps([{ op: 'disconnect', edgeId: id }])
    if (edgeSelRef.current === id) selectEdge(null)
  }, [selectEdge])

  /** 世界坐标下的落点节点：按 nodes 顺序**倒着**找（末尾 = 画在最上），跳过起点自身。 */
  const dropTargetAt = (world: { x: number; y: number }, from: string): string | null => {
    const st = useBoardStore.getState()
    for (let i = st.board.nodes.length - 1; i >= 0; i--) {
      const n = st.board.nodes[i]
      if (n.id === from) continue
      const r = nodeRect(n)
      if (world.x >= r.x && world.x <= r.x + r.w && world.y >= r.y && world.y <= r.y + r.h) return n.id
    }
    return null
  }

  const connectNodes = (from: string, to: string): void => {
    const st = useBoardStore.getState()
    if (from === to) return
    if (st.board.edges.some((e) => e.from === from && e.to === to)) {
      showNote(EDGE_COPY.dup[lang])
      return
    }
    // 走 applyOps：一条 op = 一条历史 + 一次落盘（与 Ask 的 ops 同一条写入口）。
    st.applyOps([{ op: 'connect', from, to }])
  }

  /**
   * 标签提交：同一批里 disconnect 同 id + connect 同 id（connect 的 edgeId 是追加字段，
   * 正是为了这种「原地重建」）。一条历史、一次落盘，Agent 侧看到的 op 集合没有新增种类。
   * 空标签 = 不带 label 的 connect，等价于删掉标签。
   */
  const commitEdgeLabel = (id: string, raw: string): void => {
    setEdgeEdit(null)
    const st = useBoardStore.getState()
    const edge = st.board.edges.find((e) => e.id === id)
    if (!edge) return
    const next = raw.trim()
    if (next === (edge.label ?? '').trim()) return // 没改：不留一条空历史
    const ops: BoardOp[] = [
      { op: 'disconnect', edgeId: id },
      {
        op: 'connect',
        from: edge.from,
        to: edge.to,
        edgeId: id,
        ...(next ? { label: next } : {}),
        ...(edge.dashed ? { dashed: true } : {}),
      },
    ]
    st.applyOps(ops)
  }

  // BoardEdges 是 memo 的：这个回调必须稳定，否则每帧都重算整层连线路径。
  const openEdgeLabel = useCallback((id: string): void => {
    const edge = useBoardStore.getState().board.edges.find((e) => e.id === id)
    if (!edge) return
    selectEdge(id) // 先选中：提交后接着按 Delete 就是删这条
    setEdgeEdit({ id, value: edge.label ?? '' })
  }, [selectEdge])

  /**
   * 把攒下的视口同步写进 store（手势结束 / 卸载前收尾，也供 rAF 回调）。
   * 幂等：没有待写值时什么都不做，所以可以无脑在 pointerup 里调。
   */
  const flushViewport = useCallback((): void => {
    if (vpRafRef.current) {
      cancelAnimationFrame(vpRafRef.current)
      vpRafRef.current = 0
    }
    const vp = vpRef.current
    vpRef.current = null
    if (vp) useBoardStore.getState().setViewport(vp)
  }, [])

  /** 排一帧：同一帧内多次调用只保留最后一个视口（后到的事件更接近用户的最终位置）。 */
  const queueViewport = useCallback((vp: BoardViewport): void => {
    vpRef.current = vp
    if (!vpRafRef.current) vpRafRef.current = requestAnimationFrame(flushViewport)
  }, [flushViewport])

  // 卸载时**丢弃**待写视口而不是 flush：画布已经没了，写进去的只会是上一块板的视口
  // （换板时 store 刚被重置，这一下会把新板推回旧位置）。
  useEffect(() => () => {
    if (vpRafRef.current) cancelAnimationFrame(vpRafRef.current)
    vpRafRef.current = 0
    vpRef.current = null
  }, [])

  // —— 尺寸：fit 与「以中心缩放」都依赖它 ——
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const measure = (): void => {
      const r = el.getBoundingClientRect()
      syncBoardSize({ w: r.width, h: r.height })
    }
    measure()
    const ro = new ResizeObserver(measure)
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  // —— 滚轮：默认平移；Ctrl/Cmd+滚轮以指针为锚缩放（trackpad 捏合也是 ctrl+wheel）——
  useEffect(() => {
    const el = rootRef.current
    if (!el) return
    const onWheel = (e: WheelEvent): void => {
      e.preventDefault()
      const r = el.getBoundingClientRect()
      const anchor = { x: e.clientX - r.left, y: e.clientY - r.top }
      // 基准取「还没写进 store 的那一帧」：连发事件若各自从同一个旧 k 算，整段捏合会被
      // 缩成一次（滚 10 格只放大一格）。pending 优先，没有才读 store。
      const base = vpRef.current ?? useBoardStore.getState().viewport
      if (e.ctrlKey || e.metaKey) {
        const factor = Math.exp(-e.deltaY * 0.0022)
        queueViewport(zoomViewportAt(base, anchor, base.k * factor))
      } else {
        queueViewport({ x: base.x - e.deltaX, y: base.y - e.deltaY, k: base.k })
      }
    }
    el.addEventListener('wheel', onWheel, { passive: false })
    return () => el.removeEventListener('wheel', onWheel)
  }, [queueViewport])

  // —— 键盘：空格临时抓手 / 方向键微移 / Cmd+A 全选 / Esc / Delete / Cmd+Z ——
  useEffect(() => {
    const isTyping = (target: EventTarget | null): boolean => {
      const el = target as HTMLElement | null
      if (!el || !el.tagName) return false
      return el.tagName === 'INPUT' || el.tagName === 'TEXTAREA' || el.isContentEditable
    }
    // 按钮/链接上的空格是**激活**：抢掉会让键盘用户按不了顶栏按钮。
    // `[role="button"]` 必须显式算进来（K1）：节点/元素/连线都是 role=button 的 div/g，
    // 它们自己用空格切换选中 —— 画布再抢一次就变成"在节点上按空格 → 抓手"。
    const isInteractive = (target: EventTarget | null): boolean => {
      const el = target as HTMLElement | null
      if (!el || !el.tagName) return false
      const tag = el.tagName
      if (tag === 'BUTTON' || tag === 'A' || tag === 'SELECT' || tag === 'SUMMARY' || el.isContentEditable) return true
      return !!el.closest?.('[role="button"],[role="menuitem"],[role="menuitemradio"],[role="link"]')
    }

    /** 焦点落在哪类对象上：键盘意图（keyIntentOf）的判据之一。 */
    const focusKindOf = (target: EventTarget | null): KeyFocusKind => {
      const el = target as HTMLElement | null
      if (!el || !el.closest) return 'canvas'
      if (el.closest('[data-board-node-id]')) return 'node'
      if (el.closest('[data-el-id]')) return 'element'
      if (el.closest('[data-board-edge-id]')) return 'edge'
      if (el === rootRef.current || el === document.body) return 'canvas'
      return 'other'
    }

    const onKeyDown = (e: KeyboardEvent): void => {
      if (isTyping(e.target)) return
      // K4：有浮层（缩放/版本/历史/导出/右键菜单）时画布一条键都不接 ——
      // Esc 也留给浮层自己（它才知道关什么、焦点还给谁）。Ask 停靠条**不**登记浮层
      // （P1-3）：它是非模态的，开着也要能继续编辑画布。
      if (overlayCount() > 0) return
      const st = useBoardStore.getState()
      const mod = e.metaKey || e.ctrlKey
      // K1：节点/元素上的空格 = 切换选中（由视图自己处理并 stopPropagation）；
      // 画布只在焦点不在交互控件上时把空格当临时抓手。
      if (e.key === ' ' && !e.repeat) {
        if (isInteractive(e.target)) return
        spaceRef.current = true
        setSpace(true)
        e.preventDefault()
        return
      }
      if (mod && (e.key === 'z' || e.key === 'Z')) {
        e.preventDefault()
        if (e.shiftKey) st.redo()
        else st.undo()
        return
      }
      if (mod && e.key === '0') {
        // ⌘0 = 回到 100%（§3.1.4 / §3.6.2）。选了产物节点就围绕它缩放并热切换；
        // 否则只把画布缩到 k=1（不偷偷改用户的缩放是单击的纪律，⌘0 是显式命令）。
        e.preventDefault()
        const single = st.selection.length === 1 ? st.board.nodes.find((n) => n.id === st.selection[0]) : undefined
        const target = single && single.kind === 'artifact' ? single.id : st.canvasLive.nodeId
        st.zoomToActualSize(target)
        if (target) st.enterCanvasLive(target, { force: st.canvasLive.nodeId !== target })
        return
      }
      if (mod && (e.key === 'a' || e.key === 'A')) {
        // 全选只在板上有节点时接管：空板按 Cmd+A 应该是「选页面文字」的默认行为。
        if (!st.board.nodes.length) return
        e.preventDefault()
        st.setSelection(st.board.nodes.map((n) => n.id))
        return
      }
      if (e.key === 'Escape') {
        // P1-D1 / §3.6.3 层级 1-2：画布设计开着时，Esc 先清页内选区、再退设计。
        // 页面自己有焦点时这两层由 Inspector 处理（宿主的 window 监听收不到键）；
        // 焦点在右侧 dock / 面板输入框以外的地方时，由宿主补齐同一顺序。
        const cd = useAppStore.getState().canvasDesign
        if (cd.nodeId && cd.state !== 'idle' && st.canvasLive.nodeId === cd.nodeId) {
          e.preventDefault()
          const info = useAppStore.getState().artifactSelectionInfo[cd.srcPath]
          if ((info?.count ?? 0) > 0) useAppStore.getState().clearCanvasDesignSelection()
          else useAppStore.getState().exitCanvasDesign('escape')
          return
        }
        // P1-C1 / §3.6.3 层级 3：live 中 Esc = 退出 live，回快照。
        // 放在拉线/框选/选区之前：正在 live 的那一页是用户此刻的"当前位置"，
        // 一次 Esc 只退一层。浮层开着时上面已经 return（层级 4 由浮层自己处理）。
        //
        // 判据是"屏幕上真的有东西可退"（有会话 / live / mounting / hidden），**不是**
        // "有没有 live 目标"：点一下卡片但几何不达标时只会留下一个**意图**（快照 +
        // 角标），那种状态必须让 Esc 继续往下走 —— 否则"Esc 清空选区"会失效
        //（artifact_board_e2e 的 [1.8] 就是这条）。
        if (canvasLiveBlocksEscape(st.canvasLive)) {
          e.preventDefault()
          st.exitCanvasLive('escape')
          return
        }
        // P2-A / §3.6.3 层级 6：对比模式 Esc = 退出对比并恢复进入前的视口。
        // 放在 live 之后是因为"对比中不挂 live"（enterCompare 已收会话），两者不会同时
        // 存在；但顺序仍按计划写，一次 Esc 只退一层。
        if (st.compare) {
          e.preventDefault()
          st.exitCompare()
          return
        }
        // 拉线途中 Esc = 放弃这条线：预览消失，松手也不会建边。
        if (connectRef.current) {
          e.preventDefault()
          connectRef.current = null
          setConnect(null)
          return
        }
        // 框选途中 Esc = 放弃这次框选，选区回到拖拽前（不是清空）。
        const m = marqueeRef.current
        if (m) {
          e.preventDefault()
          marqueeRef.current = null
          setMarquee(null)
          st.setSelection(m.base)
          return
        }
        // 边选中与节点选中互斥，所以「先清谁」不会打架。
        if (edgeSelRef.current) {
          e.preventDefault()
          selectEdge(null)
          return
        }
        if (st.selection.length) {
          e.preventDefault()
          st.clearSelection()
        }
        return
      }
      if (e.key === 'Delete' || e.key === 'Backspace') {
        // 边优先：选中边时节点选区一定是空的（互斥），不会被节点删除抢走。
        if (edgeSelRef.current) {
          e.preventDefault()
          deleteEdge(edgeSelRef.current)
          return
        }
        if (st.selection.length) {
          // 与白板/画布类应用一致：Delete 删节点并连带删线；输入框里的 Delete 由
          // isTyping 提前挡掉，不会误删正在编辑的文字。
          e.preventDefault()
          st.removeNodes(st.selection)
        }
        return
      }
      // 方向键微移：步长 1px / Shift 10px，判据与其它键同在 keyIntentOf（纯函数、可测）。
      const intent = keyIntentOf({
        key: e.key,
        shiftKey: e.shiftKey,
        metaKey: e.metaKey,
        ctrlKey: e.ctrlKey,
        selectionLen: st.selection.length,
        focusKind: focusKindOf(e.target),
        overlayOpen: false,
      })
      if (intent.kind === 'nudge') {
        e.preventDefault()
        st.nudge(intent.dx, intent.dy)
      }
    }
    const onKeyUp = (e: KeyboardEvent): void => {
      if (e.key === ' ') {
        spaceRef.current = false
        setSpace(false)
      }
    }
    const onBlur = (): void => {
      spaceRef.current = false
      setSpace(false)
    }
    window.addEventListener('keydown', onKeyDown)
    window.addEventListener('keyup', onKeyUp)
    window.addEventListener('blur', onBlur)
    return () => {
      window.removeEventListener('keydown', onKeyDown)
      window.removeEventListener('keyup', onKeyUp)
      window.removeEventListener('blur', onBlur)
    }
    // selectEdge / deleteEdge 是 useCallback([]) 的稳定引用：不会反复重挂监听。
  }, [deleteEdge, selectEdge])

  // 撤销/远端 ops 可能让「当前选中的边」凭空消失：选中态和标签输入必须跟着消失，
  // 否则下一次 Delete 会去删一条已经不存在的 id，输入框会浮在空气里。
  useEffect(() => {
    if (edgeSelRef.current && !board.edges.some((e) => e.id === edgeSelRef.current)) selectEdge(null)
    if (edgeEdit && !board.edges.some((e) => e.id === edgeEdit.id)) setEdgeEdit(null)
  }, [board.edges, edgeEdit, selectEdge])

  // 「节点选中 / 边选中互斥」的兜底：选区还能从 Cmd+A、添加节点、远端 ops 改到，
  // 逐个调用点去清一遍迟早漏一个 —— 这里按不变式收口（selectEdge(null) 不会再改选区，
  // 所以不会来回抖）。
  useEffect(() => {
    if (edgeSelRef.current && selection.length) selectEdge(null)
  }, [selection, selectEdge])

  /**
   * K6：选区变化会让手柄层/端口层整块卸载（选 0 个、或从单选变多选）。
   *
   * 焦点如果在被卸载的子树里，浏览器**不会**补发 blur，`document.activeElement` 直接
   * 掉到 body —— 之后按 Tab 从页面开头重走一遍。这里把焦点送回画布根（它本来就
   * tabIndex=0、role=application，是这块板的"当前位置"）。
   */
  useEffect(() => {
    if (!innerFocusRef.current) return
    const ae = document.activeElement
    const stillInside = (handlesRef.current?.contains(ae) ?? false) || (portsRef.current?.contains(ae) ?? false)
    if (stillInside) return
    innerFocusRef.current = false
    rootRef.current?.focus()
  }, [selection])

  /** 手柄/端口子树里出现焦点（K6 的判据）。 */
  const onInnerFocus = (): void => {
    innerFocusRef.current = true
  }
  /** 焦点正常离开（Tab 走 / 点了别处）：不算"被卸载"，不用还焦。 */
  const onInnerBlur = (e: React.FocusEvent<HTMLElement>): void => {
    if (e.currentTarget.contains(e.relatedTarget as Node | null)) return
    innerFocusRef.current = false
  }

  // —— 上下文菜单（T3）：右键 / 触屏长按共用 ——

  const onCanvasContextMenu = (e: React.MouseEvent<HTMLDivElement>): void => {
    // 以前这里只 preventDefault（右键什么都不发生，连系统菜单都没有）。现在右键 =
    // 打开 Board 自己的菜单；点在空白处则关掉已打开的菜单。
    e.preventDefault()
    const id = nodeIdAt(e.target)
    if (!id) {
      setCtxMenu(null)
      return
    }
    openCtxMenuAt(e.clientX, e.clientY, id)
  }

  const ctxAction = (action: CtxAction): void => {
    const menu = ctxMenu
    if (!menu) return
    setCtxMenu(null)
    const st = useBoardStore.getState()
    const node = st.board.nodes.find((n) => n.id === menu.id)
    if (!node) return
    // P2-5：两个对比项。设基准 = 一次 commitBoard（一条历史，⌘Z 可撤销）；
    // 与当前对比 = 走和 ⌥+点击同一条链路（可能顺带建一个 style 组）。
    if (action === 'setBase') {
      if (!st.setCompareBase(node.id)) useAppStore.getState().showToast(t('cv.compare.err.unknown'), 'error')
      return
    }
    if (action === 'compare') {
      const r = st.compareWithSelection(node.id)
      if (!r.ok && r.error !== 'no-pair') useAppStore.getState().showToast(t(compareFailKey(r.error)), 'error')
      return
    }
    if (action === 'open') {
      if (isArtifactNode(node)) st.focusNode(node.id)
      else setEditing({ id: node.id, field: node.type === 'card' ? 'title' : node.type === 'shape' ? 'label' : 'text' })
      return
    }
    if (action === 'select') {
      st.select(node.id)
      return
    }
    if (action === 'delete') {
      st.removeNodes([node.id])
      return
    }
    // 复制：P0-F2 起**统一**走 store.duplicateNode。
    //
    // 旧实现直接 `applyOps(add_node)` 拿源节点浅拷贝一份：artifact 的 `variant` 会被
    // 原样带过去，而 members 里没有它 —— 那就是幽灵变体，保存时整块板被 Go 判
    // BOARD_INVALID。duplicateNode 走 lib/variantGroup.duplicateArtifactNode：组内副本
    // 同步 members（style 组）或在冲突时明确留在组外（breakpoint 组）。
    // 元素节点也走它（内部仍是偏移 24px 的副本），一条历史 + 一次落盘。
    st.duplicateNode(node.id)
  }

  // 菜单的键盘模式（K5）：↑↓ 循环 / Home / End / Esc 关闭并把焦点还给画布。
  const ctxKeys = useMenuKeys({
    open: !!ctxMenu,
    menuRef: ctxRef,
    onClose: () => setCtxMenu(null),
    triggerRef: rootRef,
  })

  /**
   * P2-3：菜单把自己登记成浮层，画布的 window keydown 会整段返回 —— 所以 Delete /
   * Backspace 只能在这里补：右键/长按弹出菜单后按 Delete，用户期待的就是「删掉菜单指向
   * 的那个对象」。删之前先把焦点还给画布：菜单紧接着就卸载，焦点留在里面会掉到 body。
   */
  const onCtxKeyDown = (e: React.KeyboardEvent<HTMLElement>): void => {
    if (e.key === 'Delete' || e.key === 'Backspace') {
      if (!ctxMenu) return
      e.preventDefault()
      e.stopPropagation()
      const id = ctxMenu.id
      ctxKeys.closeAndRestore()
      useBoardStore.getState().removeNodes([id])
      return
    }
    ctxKeys.onKeyDown(e)
  }

  // 点菜单外面 / 按 Esc 关掉它。捕获阶段监听：菜单里的按钮点完自己会关，这里只兜底。
  useEffect(() => {
    if (!ctxMenu) return
    const onDown = (e: PointerEvent): void => {
      if ((e.target as HTMLElement | null)?.closest?.('[data-board-ctx-menu]')) return
      setCtxMenu(null)
    }
    window.addEventListener('pointerdown', onDown, true)
    return () => window.removeEventListener('pointerdown', onDown, true)
  }, [ctxMenu])

  /**
   * 菜单项（P2-5）：固定四项，产物节点在「打开」之后多两项对比动作。
   *
   * 纪律：**禁用必须说明理由** —— 每一项的 title 都写清"为什么现在点不了"
   *（没进对比 / 不在这个组里 / 已经是基准 / 缺对手 / 对手在别的组），
   * 只灰一个不解释的按钮等于把问题丢回给用户。
   */
  const buildCtxItems = (menu: NonNullable<typeof ctxMenu>): CtxItem[] => {
    const node = board.nodes.find((n) => n.id === menu.id)
    const group = compare ? findGroup(board, compare.groupId) : undefined
    const member = !!node && !!group && group.members.includes(node.id)
    const isBase = compareBaseMember(board, group)?.id === menu.id
    const pair = menu.pair
    const sameGroup = pair.kind === 'enter' && pair.groupId === compare?.groupId
    let pairLabel = t('cv.compare.menu.compare')
    let pairHint = t('cv.compare.menu.compareHint')
    let pairOff = false
    if (sameGroup) {
      pairLabel = t('cv.compare.menu.inCompare')
      pairHint = t('cv.compare.menu.inCompare')
      pairOff = true
    } else if (pair.kind === 'enter') {
      pairHint = t('cv.compare.menu.enterGroup')
    } else if (pair.kind === 'select') {
      pairHint = t('cv.compare.menu.needPartner')
      pairOff = true
    } else if (pair.kind === 'blocked') {
      pairHint = t(compareFailKey(pair.reason))
      pairOff = true
    }
    const baseOffHint = !compare
      ? t('cv.compare.menu.baseOff')
      : !member
        ? t('cv.compare.menu.baseNotMember')
        : t('cv.compare.menu.baseIsBase')

    const items: CtxItem[] = []
    for (const action of CTX_ACTIONS) {
      items.push({ action, label: t(`bd.ctx.${action}`), hint: '', disabled: false, danger: action === 'delete' })
      if (action !== 'open' || !node || !isArtifactNode(node)) continue
      // 禁用的那一项用**原因**当 title（"先进入对比"/"不在这个组里"/"已经是基准"），
      // 能点的才用操作说明 —— 灰按钮配一句"这是什么"等于没解释。
      const baseOff = !compare || !member || isBase
      items.push({
        action: 'setBase',
        label: t('cv.compare.menu.setBase'),
        hint: baseOff ? baseOffHint : t('cv.compare.menu.setBaseHint'),
        disabled: baseOff,
      })
      items.push({ action: 'compare', label: pairLabel, hint: pairHint, disabled: pairOff })
    }
    return items
  }

  /**
   * 一帧一次的世界层写入：拖动与缩放共用（谁在手势里就写谁）。
   *
   * rAF 已经把帧合并掉了，但**每个节点**还是各自一次 set —— 一次拖 50 个节点就是 50 次
   * 通知 + 50 次全量 nodes.map。批量动作（moveNodes / setNodeFrames）把它们收成一次，
   * 语义不变：吸附与最小尺寸在上游算好，undo 仍由 endGesture 合并成一条。
   */
  const flushGesture = useCallback((): void => {
    rafRef.current = 0
    const st = useBoardStore.getState()
    const rects = pendingResizeRef.current
    pendingResizeRef.current = null
    if (rects) {
      const updates: BoardFrameUpdate[] = []
      for (const [id, frame] of rects) updates.push({ id, frame })
      st.setNodeFrames(updates)
      return
    }
    const d = dragRef.current
    const p = pendingRef.current
    pendingRef.current = null
    if (!d || !p) return
    const updates: BoardMoveUpdate[] = []
    for (const id of d.ids) {
      const o = d.origins.get(id)
      if (!o) continue
      updates.push({ id, x: o.x + p.dx, y: o.y + p.dy })
    }
    st.moveNodes(updates)
  }, [])

  const startPan = (e: React.PointerEvent<HTMLDivElement>): void => {
    e.preventDefault()
    // 先把攒着的那一帧落下来：平移的基准必须是用户眼前的位置，否则按下瞬间会跳一下。
    flushViewport()
    const st = useBoardStore.getState()
    capturePointer(rootRef.current, e.pointerId)
    panRef.current = { pointerId: e.pointerId, sx: e.clientX, sy: e.clientY, vx: st.viewport.x, vy: st.viewport.y }
    setPanning(true)
  }

  // —— P2-13：指针登记与手势仲裁 ——

  const pointerTypeOf = (id: number): PointerKind => activePointersRef.current.get(id)?.type ?? 'mouse'

  /** 当前正在跑的手势 + 它的 owner（仲裁要看"这个手势是谁的、什么设备"）。 */
  const activeGestureOwner = (): GestureOwner | null => {
    const p = pinchRef.current
    if (p) return { kind: 'pinch', pointerId: p.ids[0], type: 'touch' }
    const d = dragRef.current
    if (d) return { kind: 'drag', pointerId: d.pointerId, type: pointerTypeOf(d.pointerId) }
    const rs = resizeRef.current
    if (rs) return { kind: 'resize', pointerId: rs.pointerId, type: pointerTypeOf(rs.pointerId) }
    const m = marqueeRef.current
    if (m) return { kind: 'marquee', pointerId: m.pointerId, type: pointerTypeOf(m.pointerId) }
    const pan = panRef.current
    if (pan) return { kind: 'pan', pointerId: pan.pointerId, type: pointerTypeOf(pan.pointerId) }
    const c = connectRef.current
    if (c) return { kind: 'connect', pointerId: c.pointerId, type: pointerTypeOf(c.pointerId) }
    return null
  }

  /**
   * T5：已有手势时**新**指针只登记，不启动新手势。
   * 同一根指针自己的后续事件（比如按下后的 pointerdown 冒泡）不算"新指针"。
   */
  const blockedByGesture = (pointerId: number): boolean => {
    const owner = activeGestureOwner()
    return !!owner && owner.pointerId !== pointerId
  }

  const clearLongPress = useCallback((): void => {
    const lp = longPressRef.current
    if (!lp) return
    clearTimeout(lp.timer)
    longPressRef.current = null
  }, [])

  /**
   * 收干净所有单指手势（进 pinch / 长按弹菜单前用）。
   *
   * 顺序要紧：**先**把攒着的那一帧落下去（flushGesture 读 dragRef），**再**清 ref ——
   * 反过来的话拖了一半的节点会停在上一个 rAF 的位置，用户看到"松手回弹"。
   */
  const cancelGestures = useCallback((): void => {
    if (rafRef.current) {
      cancelAnimationFrame(rafRef.current)
      rafRef.current = 0
      flushGesture()
    }
    if (dragRef.current) {
      dragRef.current = null
      useBoardStore.getState().endGesture()
    }
    if (resizeRef.current) {
      resizeRef.current = null
      useBoardStore.getState().endGesture()
    }
    if (marqueeRef.current) {
      marqueeRef.current = null
      setMarquee(null)
    }
    if (panRef.current) {
      panRef.current = null
      flushViewport()
      setPanning(false)
    }
    if (connectRef.current) {
      connectRef.current = null
      setConnect(null)
    }
    clearLongPress()
  }, [clearLongPress, flushGesture, flushViewport])

  /**
   * P2-1：指针表原本只靠画布根的 pointerup / pointercancel 清理。指针在画布**外**抬起、
   * 窗口失焦、切到后台时浏览器不会再给根节点发事件 —— 表里就留下一根"永远按着"的触屏，
   * 下一次单指触摸被仲裁当成第二根手指：单指直接变 pinch，画布莫名跳一下。
   *
   * 兜底三件事：失焦 / 隐藏 → 清空指针表 + pinch 起点 + 收干净手势（宁可收掉正在跑的
   * 拖动，也不要留一个跟着"幽灵手指"跑的节点）；全局 pointerup / pointercancel 只注销
   * 那根指针，**不**收手势 —— 正常收尾（建边、合并历史）仍由画布根的 endPointer 负责。
   */
  useEffect(() => {
    const resetPointers = (): void => {
      activePointersRef.current.clear()
      pinchRef.current = null
      cancelGestures()
    }
    const onVisibility = (): void => {
      if (document.visibilityState === 'hidden') resetPointers()
    }
    const onPointerEnd = (e: PointerEvent): void => {
      activePointersRef.current.delete(e.pointerId)
    }
    window.addEventListener('blur', resetPointers)
    document.addEventListener('visibilitychange', onVisibility)
    window.addEventListener('pointerup', onPointerEnd)
    window.addEventListener('pointercancel', onPointerEnd)
    return () => {
      window.removeEventListener('blur', resetPointers)
      document.removeEventListener('visibilitychange', onVisibility)
      window.removeEventListener('pointerup', onPointerEnd)
      window.removeEventListener('pointercancel', onPointerEnd)
    }
  }, [cancelGestures])

  /** 指针落点的类别（单指手势的判据）：手柄 > 端口 > 节点 > 边 > 空白。 */
  const surfaceOf = (target: EventTarget | null): GestureSurface => {
    const el = target as HTMLElement | null
    if (!el || !el.closest) return 'blank'
    if (el.closest('[data-board-resize]')) return 'handle'
    if (el.closest('[data-board-port]')) return 'port'
    if (el.closest('[data-board-node-id],[data-el-id]')) return 'node'
    if (el.closest('[data-board-edge-id]')) return 'edge'
    return 'blank'
  }

  /** 指针下方的节点 id（产物卡片与普通元素两种 data 属性）。 */
  const nodeIdAt = (target: EventTarget | null): string | null => {
    const el = target as HTMLElement | null
    const hit = el?.closest?.('[data-board-node-id],[data-el-id]') as HTMLElement | null
    return hit?.getAttribute('data-board-node-id') || hit?.getAttribute('data-el-id') || null
  }

  const openCtxMenuAt = (clientX: number, clientY: number, id: string): void => {
    // P2-4：画布 overflow:hidden，菜单贴着右/下边缘会有一半被裁掉、点不中「删除」。
    // 夹取规则在 lib/boardMenu.ts（纯函数，Node 里钉住边界）。
    const at = ctxMenuPoint(rootRef.current?.getBoundingClientRect(), { x: clientX, y: clientY })
    const st = useBoardStore.getState()
    // P2-5：先算「与当前对比」的计划，再改选区 —— 反过来的话计划里的对手已经没了。
    const pair = planComparePair(st.board, st.selection, id)
    // 右键也先选中：菜单里的删除/复制作用于"当前对象"，不该悄悄作用在别的节点上。
    st.select(id)
    setCtxMenu({ x: at.x, y: at.y, id, pair })
  }

  /**
   * 长按弹菜单（T3）：只有**触屏**、且按在节点/元素上才计时。
   * 移动超过 LONG_PRESS_SLOP 或抬起由 pointermove / endPointer 取消（见 clearLongPress）。
   */
  const startLongPress = (e: React.PointerEvent<HTMLDivElement>): void => {
    if (pointerKindOf(e.pointerType) !== 'touch') return
    // 节点内部的按钮（刷新 / 移除 / 打开）自己就是动作：长按它们不该弹菜单。
    if ((e.target as HTMLElement | null)?.closest?.('button, a, input, textarea')) return
    const id = nodeIdAt(e.target)
    if (!id) return
    clearLongPress()
    longPressRef.current = {
      x: e.clientX,
      y: e.clientY,
      id,
      timer: setTimeout(() => {
        longPressRef.current = null
        // 长按这 500ms 里可能已经起了拖动：先收干净再弹菜单，否则菜单一关节点还在跟着手指跑。
        cancelGestures()
        openCtxMenuAt(e.clientX, e.clientY, id)
      }, LONG_PRESS_MS),
    }
  }

  /**
   * 捕获阶段的 pointerdown：**所有**指针都在这里登记（T1），并且在这里决定要不要进
   * pinch（T2）。放在捕获阶段是因为节点/手柄/端口的 handler 都会 stopPropagation ——
   * 冒泡阶段收不到它们，多指就永远凑不齐两根。
   */
  const onPointerDownCapture = (e: React.PointerEvent<HTMLDivElement>): void => {
    const r = rootRef.current?.getBoundingClientRect()
    const map = activePointersRef.current
    map.set(e.pointerId, {
      id: e.pointerId,
      x: e.clientX - (r?.left ?? 0),
      y: e.clientY - (r?.top ?? 0),
      type: pointerKindOf(e.pointerType),
    })
    const decision = resolveGesture([...map.values()], {
      surface: surfaceOf(e.target),
      active: activeGestureOwner(),
      button: e.button,
      space: spaceRef.current,
    })
    if (decision.kind === 'pinch') {
      // P2-2：第三根手指落下时 pinch 已经在跑（pinchIds 为 null）—— 仍然**不能**往下
      // 走长按：捏合途中弹出上下文菜单是最容易被误触的那一类 bug。
      if (decision.pinchIds) {
        if (decision.cancelActive) cancelGestures()
        const a = map.get(decision.pinchIds[0])
        const b = map.get(decision.pinchIds[1])
        if (a && b) {
          pinchRef.current = { ids: decision.pinchIds, base: pinchBaseAt(useBoardStore.getState().viewport, a, b) }
        }
      }
      return
    }
    // 评论模式（P2-D）：长按 = 上下文菜单，而评论模式下点空白是"在这里新建一条评论"。
    // 两者抢同一个手势时，弹出菜单是最容易被误触的那一个，所以这里直接不登记长按。
    if (useBoardStore.getState().commentMode) return
    startLongPress(e)
  }

  const onCanvasPointerDown = (e: React.PointerEvent<HTMLDivElement>): void => {
    // T5：已经在跑的手势（含 pinch）优先，新指针只登记。
    if (blockedByGesture(e.pointerId)) return
    if (e.button === 1 || spaceRef.current) {
      startPan(e)
      return
    }
    if (e.button !== 0) return
    // 画布里的按钮（空态的「新建卡片」等）自己吃这次点击：指针捕获会把后续 click
    // 重定向到画布根节点，按钮就永远点不动了。
    const target = e.target as HTMLElement | null
    if (target?.closest('button, a, input, textarea, select, [contenteditable="true"]')) return
    // 评论模式（P2-D）：空白点击 = 在该处新建一条评论（世界坐标钉点）。
    // 早退是必须的 —— 不然后面那段会把这次按下当成"开始框选"，松手时还会清掉选区。
    // 节点点击不走这里（节点自己的 handler 会 stopPropagation），所以"点节点 = 选中"
    // 在评论模式下照旧（契约 §2.3）。
    const st = useBoardStore.getState()
    if (st.commentMode) {
      const box = rootRef.current?.getBoundingClientRect()
      st.openCommentDraft(screenToWorld(st.viewport, {
        x: e.clientX - (box?.left ?? 0),
        y: e.clientY - (box?.top ?? 0),
      }))
      return
    }
    // 空白拖拽 = 框选。**不在这里清选中**：单击（没拖动）在 pointerup 时清，
    // 否则框选刚开始就把用户原有选区抹掉，Shift 追加也没得追加。
    const r = rootRef.current?.getBoundingClientRect()
    marqueeRef.current = {
      pointerId: e.pointerId,
      sx: e.clientX - (r?.left ?? 0),
      sy: e.clientY - (r?.top ?? 0),
      base: st.selection,
      additive: e.shiftKey,
      moved: false,
    }
    capturePointer(rootRef.current, e.pointerId)
  }

  const onNodePointerDown = useKeyedCallback((id: string) => (e: React.PointerEvent<HTMLDivElement>): void => {
    e.stopPropagation()
    if (blockedByGesture(e.pointerId)) return
    // 空格 / 中键在**节点上**也要能平移：节点 stopPropagation 了，根节点收不到。
    if (spaceRef.current || e.button === 1) {
      startPan(e)
      return
    }
    if (e.button !== 0) return
    // P2-5：⌥+点击产物节点 = 「和当前选中的那一个进对比」，**不是**多选。
    // 放在选中/拖动之前：进了对比就没有"这次按下要拖谁"可言（对比墙是快照模式）。
    if (e.altKey) {
      const r = useBoardStore.getState().compareWithSelection(id)
      // 进了对比：这次按下到此为止（不拖、不改选区 —— 对比条负责选成员）。
      if (r.ok) return
      // 凑不成一对（只选了一个 / 点的不是产物…）：静默退回下面的普通点击（选中 + 可拖）。
      if (r.error !== 'no-pair') {
        useAppStore.getState().showToast(t(compareFailKey(r.error)), 'error')
        return
      }
    }
    // 选中节点 = 放弃边选中（两者互斥，永远只有一个「当前对象」）。
    if (edgeSelRef.current) selectEdge(null)
    const st = useBoardStore.getState()
    const additive = e.shiftKey
    const already = st.selection.includes(id)
    if (additive) st.select(id, true)
    else if (!already) st.select(id)

    const ids = useBoardStore.getState().selection
    if (!ids.length) return
    const origins = new Map<string, Rect>()
    for (const node of useBoardStore.getState().board.nodes) {
      if (!ids.includes(node.id)) continue
      origins.set(node.id, nodeRect(node))
    }
    const box = unionRect([...origins.values()])
    if (!box) return
    useBoardStore.getState().beginGesture()
    capturePointer(rootRef.current, e.pointerId)
    dragRef.current = {
      pointerId: e.pointerId,
      sx: e.clientX,
      sy: e.clientY,
      ids,
      origins,
      box,
      moved: false,
      pressedId: id,
      additive,
      // 多选里按下其中一个：先保持整组（要能一起拖），没拖动就在 pointerup 收拢成单选。
      collapse: !additive && already && ids.length > 1,
      // 页面区 = 快照那块（卡头/描边/端口/手柄都不算）：双击卡头仍是"打开产物"。
      pageArea: !!((e.target as HTMLElement | null)?.closest?.('.board-node-shot')),
    }
  })

  // 节点上的其余回调同样按 id 缓存（见 useKeyedCallback）：节点组件是 memo 的，
  // 每次 render 新建闭包等于把 memo 关掉。
  const onNodeOpen = useKeyedCallback((id: string) => (): void => {
    useBoardStore.getState().focusNode(id)
  })

  /**
   * 双击页面区 = 先回到 100% 再热切换（§3.1.5 第 2 条）。
   *
   * 与单击的分工：单击**不**改用户的缩放（能挂就挂、不能挂只提示）；双击是显式命令，
   * 所以允许改缩放。缩放围绕节点中心，然后由控制器在下一帧按新几何挂载。
   */
  const onNodeLive = useKeyedCallback((id: string) => (): void => {
    const st = useBoardStore.getState()
    // P2-A：对比墙是快照模式 —— 双击成员 = 先退出对比（恢复原视口），再按原逻辑进 live。
    // 不这么做会留下"live 视图挂在对比条下面"的状态：Esc 第一层退 live、第二层才退对比，
    // 用户看到的是一次 Esc 只关掉一半。
    if (st.compare) st.exitCompare()
    st.zoomToActualSize(id)
    st.enterCanvasLive(id, { force: st.canvasLive.nodeId !== id })
  })

  const onNodeEditStart = useKeyedCallback((id: string) => (field: EditField): void => {
    setEditing({ id, field })
  })

  const onNodeEditCommit = useKeyedCallback(
    (id: string) => (field: EditField, value: string): void => {
      // Phase 3 的最小就地编辑：只走 BoardStore.applyOps（统一写入口），
      // 不直接改 board 对象；提交后由 store 记历史 + 防抖保存。
      const patch = field === 'title' ? { title: value }
        : field === 'body' ? { body: value }
          : field === 'text' ? { text: value }
            : { label: value }
      useBoardStore.getState().applyOps([{ op: 'update_element', id, patch }])
      setEditing(null)
    },
  )

  /** 取消是全员同一个动作（不读节点）：一个引用就够了。 */
  const onNodeEditCancel = useCallback((): void => {
    setEditing(null)
  }, [])

  // —— 普通元素的键盘可达性（K2）：与节点同一套 keyed 缓存，别打穿 memo ——
  const onElementSelect = useKeyedCallback((id: string) => (additive: boolean): void => {
    useBoardStore.getState().select(id, additive)
  })

  const onElementFocusSelect = useKeyedCallback((id: string) => (): void => {
    // 焦点即选中（K1）：只读选区，不进历史。
    useBoardStore.getState().select(id)
  })

  const onElementDelete = useKeyedCallback((id: string) => (): void => {
    const st = useBoardStore.getState()
    st.removeNodes(st.selection.includes(id) ? st.selection : [id])
  })

  /**
   * 手柄按下：捕获指针 + 记下起始矩形。
   *
   * 手柄是画布的**子元素**（不是节点内部的 DOM）：节点视图是只读渲染，把缩放塞进去
   * 会让 ArtifactNodeView / WhiteboardElementView 各写一遍手势；而且多选要缩的是
   * 「整个选区」，只有一个包围盒。
   */
  const onResizePointerDown = (handle: ResizeHandle) => (e: React.PointerEvent<HTMLButtonElement>): void => {
    if (e.button !== 0) return
    if (blockedByGesture(e.pointerId)) return
    e.stopPropagation()
    e.preventDefault()
    const st = useBoardStore.getState()
    const ids = st.selection
    if (!ids.length) return
    const origins = new Map<string, Rect>()
    const mins = new Map<string, { w: number; h: number }>()
    let minSx = 0
    let minSy = 0
    for (const node of st.board.nodes) {
      if (!ids.includes(node.id)) continue
      const r = nodeRect(node)
      const min = minSizeOf(node)
      origins.set(node.id, r)
      mins.set(node.id, min)
      minSx = Math.max(minSx, min.w / Math.max(1, r.w))
      minSy = Math.max(minSy, min.h / Math.max(1, r.h))
    }
    const box = unionRect([...origins.values()])
    if (!box) return
    st.beginGesture()
    capturePointer(rootRef.current, e.pointerId)
    resizeRef.current = {
      pointerId: e.pointerId,
      handle,
      sx: e.clientX,
      sy: e.clientY,
      ids: [...origins.keys()],
      origins,
      mins,
      box,
      minSx,
      minSy,
      moved: false,
      // ⌥ 必须在按下那一刻就记下来（用户常常先按住 ⌥ 再拖），拖动中还会跟着更新。
      alt: e.altKey === true,
    }
    if (e.altKey) setAltResize(true)
  }

  /** 指针的 client 坐标 → 世界坐标（先减画布左上角，再按 viewport 反变换）。 */
  const pointerWorld = (e: { clientX: number; clientY: number }): { x: number; y: number } => {
    const r = rootRef.current?.getBoundingClientRect()
    const st = useBoardStore.getState()
    return screenToWorld(st.viewport, { x: e.clientX - (r?.left ?? 0), y: e.clientY - (r?.top ?? 0) })
  }

  /**
   * 端口按下：记起点并立刻挂上预览线，**不**碰 dragRef / marqueeRef。
   *
   * 端口是画布的子元素，不 stopPropagation 就会被根节点的框选接管；捕获指针放在根节点上，
   * 是为了拖到节点外（甚至画布外）时仍能收到 pointermove/pointerup —— 与拖动/缩放同一套。
   */
  const onPortPointerDown = (from: string) => (e: React.PointerEvent<HTMLButtonElement>): void => {
    if (e.button !== 0) return
    if (blockedByGesture(e.pointerId)) return
    e.stopPropagation()
    e.preventDefault()
    if (edgeSelRef.current) selectEdge(null)
    capturePointer(rootRef.current, e.pointerId)
    connectRef.current = { pointerId: e.pointerId, from, sx: e.clientX, sy: e.clientY, moved: false }
    // 预览从按下那一刻就存在（0 长度，屏幕上只是端口上的一点）：松手前它必须已经在 DOM 里。
    setConnect({ from, ...pointerWorld(e), target: null })
  }

  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>): void => {
    // T1：坐标每帧更新（pinch 的中点/距离从这里读，不依赖事件目标是谁）。
    const rec = activePointersRef.current.get(e.pointerId)
    if (rec) {
      const r = rootRef.current?.getBoundingClientRect()
      rec.x = e.clientX - (r?.left ?? 0)
      rec.y = e.clientY - (r?.top ?? 0)
    }
    // T3：长按期间手指动了 >8px 就不是"按住不动"，取消计时（接下来交给拖动/框选）。
    const lp = longPressRef.current
    if (lp && Math.abs(e.clientX - lp.x) + Math.abs(e.clientY - lp.y) > LONG_PRESS_SLOP) clearLongPress()

    // T2：两指 pinch —— 缩放与中点平移一起算，一帧只写一次视口（P2-11 的队列）。
    const pinch = pinchRef.current
    if (pinch) {
      const a = activePointersRef.current.get(pinch.ids[0])
      const b = activePointersRef.current.get(pinch.ids[1])
      if (a && b) queueViewport(pinchViewport(pinch.base, a, b))
      return
    }

    // —— 从端口拉线（预览只画，不写 board）——
    const c = connectRef.current
    if (c && c.pointerId === e.pointerId) {
      const dx = e.clientX - c.sx
      const dy = e.clientY - c.sy
      // 2px 死区只挡「建边」，不挡预览：手抖 1px 不该落一条边，但线要跟着走。
      if (!c.moved && Math.abs(dx) + Math.abs(dy) >= 2) c.moved = true
      const w = pointerWorld(e)
      setConnect({ from: c.from, x: w.x, y: w.y, target: dropTargetAt(w, c.from) })
      return
    }
    const pan = panRef.current
    if (pan && pan.pointerId === e.pointerId) {
      // 基准是按下那一刻的视口 + 累计位移：与帧率无关，合并多少帧都不会少走一段。
      queueViewport({
        x: pan.vx + (e.clientX - pan.sx),
        y: pan.vy + (e.clientY - pan.sy),
        k: useBoardStore.getState().viewport.k,
      })
      return
    }

    // —— 框选 ——
    const m = marqueeRef.current
    if (m && m.pointerId === e.pointerId) {
      const r = rootRef.current?.getBoundingClientRect()
      const cx = e.clientX - (r?.left ?? 0)
      const cy = e.clientY - (r?.top ?? 0)
      // 3px 死区：单击不应该留下一闪而过的框选矩形。
      if (!m.moved && Math.abs(cx - m.sx) + Math.abs(cy - m.sy) < 3) return
      m.moved = true
      const box = {
        x: Math.min(m.sx, cx),
        y: Math.min(m.sy, cy),
        w: Math.abs(cx - m.sx),
        h: Math.abs(cy - m.sy),
      }
      setMarquee(box)
      const st = useBoardStore.getState()
      const a = screenToWorld(st.viewport, { x: box.x, y: box.y })
      const b = screenToWorld(st.viewport, { x: box.x + box.w, y: box.y + box.h })
      const world: Rect = { x: a.x, y: a.y, w: b.x - a.x, h: b.y - a.y }
      const hit = st.board.nodes.filter((n) => rectsIntersect(nodeRect(n), world)).map((n) => n.id)
      // 框选一开动就放弃边选中：否则「节点选中 + 边选中」会同时存在。
      if (edgeSelRef.current) selectEdge(null)
      st.setSelection(m.additive ? [...new Set([...m.base, ...hit])] : hit)
      return
    }

    // —— 缩放 ——
    const rs = resizeRef.current
    if (rs && rs.pointerId === e.pointerId) {
      const st = useBoardStore.getState()
      const k = st.viewport.k || 1
      if (!rs.moved && Math.abs(e.clientX - rs.sx) + Math.abs(e.clientY - rs.sy) < 2) return
      rs.moved = true
      // ⌥ 可以在拖动中途按下/松开：以最后一次移动为准（松手时按这个值决定要不要 reflow）。
      if (rs.alt !== (e.altKey === true)) {
        rs.alt = e.altKey === true
        setAltResize(rs.alt)
      }
      const { xs, ys } = snapTargets(st.board.nodes, rs.ids)
      pendingResizeRef.current = resizedRects(
        rs,
        (e.clientX - rs.sx) / k,
        (e.clientY - rs.sy) / k,
        xs,
        ys,
        SNAP_SCREEN / k,
      )
      if (!rafRef.current) rafRef.current = requestAnimationFrame(flushGesture)
      return
    }

    // —— 拖动节点 ——
    const d = dragRef.current
    if (!d || d.pointerId !== e.pointerId) return
    const dxScreen = e.clientX - d.sx
    const dyScreen = e.clientY - d.sy
    // 2px 死区：双击/单击不应该产生一条「移动了 0.3px」的历史。
    if (!d.moved && Math.abs(dxScreen) + Math.abs(dyScreen) < 2) return
    d.moved = true
    const st = useBoardStore.getState()
    const k = st.viewport.k || 1
    const { xs, ys } = snapTargets(st.board.nodes, d.ids)
    pendingRef.current = snapMoveDelta(d.box, dxScreen / k, dyScreen / k, xs, ys, SNAP_SCREEN / k)
    if (!rafRef.current) rafRef.current = requestAnimationFrame(flushGesture)
  }

  const endPointer = (e: React.PointerEvent<HTMLDivElement>, cancelled = false): void => {
    // T1：抬起/取消即注销这根指针。先注销再收手势：pinch 收尾要读两根手指的最后一帧，
    // 而那一刻已经算"结束了"，不该再被 pointermove 续上。
    activePointersRef.current.delete(e.pointerId)
    clearLongPress()
    const pinch = pinchRef.current
    if (pinch && (pinch.ids[0] === e.pointerId || pinch.ids[1] === e.pointerId)) {
      // 一根手指抬起 = pinch 结束（剩下那根不再接管任何手势，等它自己抬起）。
      flushViewport()
      pinchRef.current = null
    }

    // —— 拉线松手：落在节点上才建边；空白/自身 = 静默取消 ——
    const c = connectRef.current
    if (c && c.pointerId === e.pointerId) {
      connectRef.current = null
      setConnect(null)
      if (!cancelled && c.moved) {
        const target = dropTargetAt(pointerWorld(e), c.from)
        if (target) connectNodes(c.from, target)
      }
    }

    const pan = panRef.current
    if (pan && pan.pointerId === e.pointerId) {
      // 手势结束前把最后一帧落下去：pointerup 之后不该再有一帧视口在飞（E2E 与用户
      // 读到的位置必须是最终位置，而不是「差一帧」的位置）。
      flushViewport()
      panRef.current = null
      setPanning(false)
    }

    const m = marqueeRef.current
    if (m && m.pointerId === e.pointerId) {
      marqueeRef.current = null
      setMarquee(null)
      // 没拖动 = 空白处单击：这时才清选中（框选结束后那一下 click 不会清掉刚选中的）。
      if (!m.moved && !cancelled && !m.additive) {
        useBoardStore.getState().clearSelection()
        selectEdge(null)
      }
    }

    const rs = resizeRef.current
    if (rs && rs.pointerId === e.pointerId) {
      if (rafRef.current) {
        cancelAnimationFrame(rafRef.current)
        flushGesture()
      }
      resizeRef.current = null
      // ⌥ 缩放：画框宽度就是新的设计宽度（reflow + 重截）。必须在 endGesture 之前做 ——
      // 这样 frame 与 viewport 的变化合成**一条**历史（撤销一次回到原样）。
      // fromW 用按下时的矩形：只拉高/拉低（宽度没变）时不该把视口改成画框宽度。
      if (rs.alt) {
        const origins = [...rs.origins.entries()].map(([id, r]) => ({ id, fromW: r.w }))
        useBoardStore.getState().applyAltResizeViewports(origins)
      }
      setAltResize(false)
      useBoardStore.getState().endGesture()
    }

    const d = dragRef.current
    if (d && d.pointerId === e.pointerId) {
      if (rafRef.current) {
        cancelAnimationFrame(rafRef.current)
        flushGesture()
      }
      dragRef.current = null
      const st = useBoardStore.getState()
      // 多选里「按下→没拖动→抬起」= 点选：收拢成只选这一个。只在没拖动、
      // 非 Shift、且按下时确实是多选的情况下做，拖动仍然整组移动（见 collapse 注释）。
      // 只改选区：不进历史、不落盘（board 没变）。
      if (!d.moved && !cancelled && !d.additive && d.collapse) st.select(d.pressedId)
      // P1-C1：页面区上"按下→抬起"位移 < 4px = 点选 + 热切换（§3.1.5 第 1 条）。
      // 阈值来自 P1-B 的 isSelectionTap（不在这里另写一个 4）；能不能真的挂由控制器
      // 量完页面区再判（I7），判不过就只选中 + 角标提示「放大到 100% 可交互」。
      if (d.pageArea && !cancelled && isSelectionTap(e.clientX - d.sx, e.clientY - d.sy)) {
        st.enterCanvasLive(d.pressedId)
      }
      // 一次拖动 = 一条历史（beginGesture 的快照 vs 现在的板）。
      st.endGesture()
    }

    releasePointer(rootRef.current, e.pointerId)
  }

  // 网格随世界移动/缩放；线宽保持 1px，密度过低时退化成纯色。
  const gridStyle = useMemo(() => {
    const { x, y, k } = viewport
    const images: string[] = []
    const sizes: string[] = []
    const positions: string[] = []
    const line = GRID_LINE * k
    if (line >= 24) {
      const stroke = 'color-mix(in srgb, var(--ink-line) 66%, transparent)'
      images.push(`linear-gradient(to right, ${stroke} 1px, transparent 1px)`)
      images.push(`linear-gradient(to bottom, ${stroke} 1px, transparent 1px)`)
      sizes.push(`${line}px ${line}px`, `${line}px ${line}px`)
      positions.push(`${x}px ${y}px`, `${x}px ${y}px`)
    }
    if (k >= 0.55) {
      const dot = 'color-mix(in srgb, var(--ink-3) 18%, transparent)'
      const step = GRID_DOT * k
      images.push(`radial-gradient(${dot} 1px, transparent 1px)`)
      sizes.push(`${step}px ${step}px`)
      positions.push(`${x}px ${y}px`)
    }
    return {
      backgroundImage: images.join(', '),
      backgroundSize: sizes.join(', '),
      backgroundPosition: positions.join(', '),
    }
  }, [viewport])

  // 板头（标题/副标题）的宽度仍要按世界坐标量：它跟着世界层一起平移缩放。
  // 只统计非 Artifact 元素（与 boardToWhiteboard 的 elements 同一口径）；以前为了这一个
  // 数字每帧把整块板转换一遍，500 节点时那是每帧 500 次对象展开 + 一次数组分配。
  const headW = useMemo(() => boardHeadWidth(board.nodes), [board.nodes])

  // 选区包围盒：单选就是一个节点的矩形，多选是它们的并集（手柄只画一套）。
  const selBox = useMemo(() => {
    if (!selection.length) return null
    const byId = new Map(board.nodes.map((n) => [n.id, n]))
    const rects: Rect[] = []
    for (const id of selection) {
      const n = byId.get(id)
      if (n) rects.push(nodeRect(n))
    }
    return unionRect(rects)
  }, [board, selection])

  // 选中集合：500 节点 × 50 选中，逐节点 `selection.includes` 是每帧 25000 次字符串比较。
  const selectedIds = useMemo(() => new Set(selection), [selection])

  /** 所有节点的世界矩形：连线端点、落点命中、端口位置共用这一份读法。 */
  const nodeRects = useMemo(() => {
    const m = new Map<string, Rect>()
    for (const n of board.nodes) m.set(n.id, nodeRect(n))
    return m
  }, [board])

  // 端口只画在**单选**的节点上：「从哪个节点出发」在多选里说不清，宁可不给入口。
  const portNode = selection.length === 1 ? board.nodes.find((n) => n.id === selection[0]) : undefined
  const portRect = portNode ? nodeRects.get(portNode.id) : undefined

  /** 预览线：起点取节点边缘（与最终连线同一套算法），终点是指针。 */
  const previewD = useMemo(() => {
    if (!connect) return null
    const r = nodeRects.get(connect.from)
    if (!r) return null
    const p = rectEdgePoint(r, { x: connect.x, y: connect.y })
    return `M${p.x} ${p.y} L${connect.x} ${connect.y}`
  }, [connect, nodeRects])

  /** 标签输入框挂在边的中点（与 SVG 里的标签同一个位置）。 */
  const edgeEditPoint = useMemo(() => {
    if (!edgeEdit) return null
    const e = board.edges.find((x) => x.id === edgeEdit.id)
    if (!e) return null
    const a = nodeRects.get(e.from)
    const b = nodeRects.get(e.to)
    if (!a || !b) return null
    const { mx, my } = arrowEndpoints(a, b)
    return { mx, my }
  }, [edgeEdit, board.edges, nodeRects])

  const cursorCls = panning ? 'is-panning' : space ? 'is-hand' : marquee ? 'is-selecting' : ''
  const worldStyle = {
    transform: `translate(${viewport.x}px, ${viewport.y}px) scale(${viewport.k})`,
    ['--wb-k' as string]: viewport.k,
    // 进对比的那个 180ms：起点变量（终点就是上面这行 transform，见 board.css 的 keyframes）。
    ...vpEnterVars,
  } as React.CSSProperties

  const addCardAtCenter = (): void => {
    const st = useBoardStore.getState()
    const at = st.size.w > 40
      ? screenToWorld(st.viewport, { x: st.size.w / 2, y: st.size.h / 2 })
      : { x: 320, y: 260 }
    st.addCard(at)
  }

  /**
   * 产物拖入（P1-5）。
   *
   * 三个判据都只在**拖动期间**可见，所以必须分开处理：
   *   · dragover：只有载荷带我们的 MIME 才 preventDefault（否则浏览器会把 drop 判成
   *     不允许，画布也收不到 drop）；types 里能读到 MIME，但 getData 在 dragover 阶段
   *     是空的 —— 这是规范行为，不是 bug。
   *   · dragleave：指针移到子元素上也会触发，只有 relatedTarget 不在画布内才算真的离开。
   *   · drop：先 parse 载荷（坏载荷安全忽略），再用**同一套** client → 世界坐标换算落点；
   *     越界（落在画布外）返回 null，什么都不做。
   */
  const onCanvasDragOver = (e: React.DragEvent<HTMLDivElement>): void => {
    if (!Array.from(e.dataTransfer.types).includes(BOARD_ARTIFACT_MIME)) return
    e.preventDefault()
    e.dataTransfer.dropEffect = 'copy'
    if (!dropActive) setDropActive(true)
  }

  const onCanvasDragLeave = (e: React.DragEvent<HTMLDivElement>): void => {
    if (e.currentTarget.contains(e.relatedTarget as Node | null)) return
    setDropActive(false)
  }

  const onCanvasDrop = (e: React.DragEvent<HTMLDivElement>): void => {
    setDropActive(false)
    const raw = e.dataTransfer.getData(BOARD_ARTIFACT_MIME)
    // 不是产物拖拽（文件/文本/链接）：不拦，交给浏览器默认行为。
    if (!raw) return
    e.preventDefault()
    const payload = parseBoardDrag(raw)
    const at = boardDropPoint(
      useBoardStore.getState().viewport,
      rootRef.current?.getBoundingClientRect() ?? null,
      { x: e.clientX, y: e.clientY },
    )
    if (!payload || !at) return
    const id = useBoardStore.getState().addArtifactNode(
      { artifactId: payload.artifactId, version: payload.version, entry: payload.entry },
      at,
    )
    if (!id) useAppStore.getState().showToast(t('bd.picker.addFail'), 'error')
  }

  return (
    <div
      ref={rootRef}
      className={`wb-canvas board-canvas ${cursorCls}${dropActive ? ' is-drop-target' : ''}`}
      style={gridStyle}
      data-board-canvas="1"
      {...(dropActive ? { 'data-board-drop-active': '1' } : {})}
      {...(compare ? { 'data-board-compare-active': '1' } : {})}
      role="application"
      aria-label={t('bd.canvas')}
      tabIndex={0}
      onPointerDownCapture={onPointerDownCapture}
      onPointerDown={onCanvasPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={endPointer}
      onPointerCancel={(e) => endPointer(e, true)}
      onContextMenu={onCanvasContextMenu}
      onDragOver={onCanvasDragOver}
      onDragLeave={onCanvasDragLeave}
      onDrop={onCanvasDrop}
    >
      {/* 画布内单 hot live 的控制器（P1-C1）：不渲染 DOM，只把"谁在 live"接到 IPC/几何上。 */}
      <BoardCanvasLive canvasRef={rootRef} />
      {/* 对比条（P2-A）：屏幕坐标、绝对定位顶部居中；不登记 overlay（Esc 由画布按
          §3.6.3 的层级处理），只声明 data-board-occluder 让原生视图让位。 */}
      <BoardCompareBar />
      <div className="wb-world board-world" style={worldStyle} data-board-vp-enter={vpFrom ? '1' : undefined}>
        <div className="wb-head" style={{ width: headW }}>
          <h1 className="wb-head-title">{board.title}</h1>
          {board.subtitle ? <div className="wb-head-sub">{board.subtitle}</div> : null}
        </div>

        {/* 连线层：与白板箭头共用 .wb-* 类名（视觉一致），另外多一条宽透明 hit path
            与 role=button 的 <g>（可点、可 Tab、可 Delete）。 */}
        <BoardEdges
          edges={board.edges}
          rects={nodeRects}
          selectedId={edgeSel}
          editingId={edgeEdit?.id ?? null}
          lang={lang}
          onSelect={selectEdge}
          onEdit={openEdgeLabel}
          onDelete={deleteEdge}
        />

        {/* 变体组框（P0-F2，计划 §3.2）：世界坐标、虚线 accent、pointer-events:none。
            **只画框，不吃指针** —— 节点点击 / 拖拽 / 框选必须原样穿透（组头单独可点）。
            放在节点之前渲染 = 框永远在卡片下面，不会挡住卡头或手柄。 */}
        {(board.groups ?? []).map((g) => {
          const b = groupBounds(board, g.id)
          if (!b) return null
          return (
            <div
              key={`go_${g.id}`}
              className="board-group-outline"
              data-board-group-outline={g.id}
              data-board-group-axis={g.axis}
              {...(compare && compare.groupId === g.id ? { 'data-board-group-active': '1' } : {})}
              style={{ left: b.x, top: b.y, width: b.w, height: b.h }}
              aria-hidden="true"
            />
          )
        })}

        {/* 生成意图的占位格（P2-C）：世界坐标、随缩放，**不吃指针** —— 它盖在画布上，
            但不能挡住框选/平移/拖拽（pointer-events:none 写在 board.css 里）。
            不是节点 = 不进文档、不进撤销、不参与框选/连线/删除；落位后由真节点接管
            同一块位置（frame 完全相同，用户看不到跳变）。 */}
        {generation
          ? pendingSlots(generation).map((slot) => (
            <div
              key={`gen_${generation.id}_${slot.index}`}
              className="board-gen-slot"
              data-board-gen-slot={slot.index}
              data-board-gen-intent={generation.id}
              data-index={slot.index}
              data-state="generating"
              data-board-gen-label={slot.label}
              style={{ left: slot.frame.x, top: slot.frame.y, width: slot.frame.w, height: slot.frame.h }}
              role="img"
              aria-label={t('bd.gen.slotAria').replace('{n}', String(slot.index + 1))}
            >
              <div className="board-gen-slot-head">
                <span className="board-gen-slot-dot" aria-hidden="true" />
                <span className="board-gen-slot-label">{slot.label}</span>
              </div>
              <div className="board-gen-slot-body" aria-hidden="true">
                <span className="board-gen-slot-shimmer" />
              </div>
            </div>
          ))
          : null}

        {/* 按 board.nodes 顺序渲染：数组顺序就是层级（置顶/置底重排它）。
            元素与产物卡片混排在同一层，不再分两段渲染，否则层级按钮点下去没反应。 */}
        {board.nodes.map((node) => (isArtifactNode(node) ? (
          <ArtifactNodeView
            key={node.id}
            node={node}
            selected={selectedIds.has(node.id)}
            onPointerDown={onNodePointerDown(node.id)}
            onOpen={onNodeOpen(node.id)}
            onLive={onNodeLive(node.id)}
            compareMember={!!compare && node.variant?.groupId === compare.groupId}
            compareHover={!!compare && compare.hoverNodeId === node.id}
          />
        ) : (
          <WhiteboardElementView
            key={node.id}
            el={node as BoardElement}
            selected={selectedIds.has(node.id)}
            editingField={editing?.id === node.id ? editing.field : null}
            onPointerDown={onNodePointerDown(node.id)}
            onEditStart={onNodeEditStart(node.id)}
            onEditCommit={onNodeEditCommit(node.id)}
            onEditCancel={onNodeEditCancel}
            onSelect={onElementSelect(node.id)}
            onFocusSelect={onElementFocusSelect(node.id)}
            onDelete={onElementDelete(node.id)}
            typeLabel={t(`bd.el.${(node as BoardElement).type}`)}
          />
        )))}

        {/* 组头（P0-F2）：贴在组框上方，**唯一可点的组元素**。点组名 = 选中整组，
            双击 = 改名；整理/解散也在这里（计划 §3.2.4）。 */}
        {(board.groups ?? []).map((g) => {
          const b = groupBounds(board, g.id)
          if (!b) return null
          // 矩阵组的网格标签（P2-B）：只给 matrix 算（matrixGrid 会遍历 members，一维组没必要）。
          const grid = g.axis === 'matrix'
            ? (() => {
              const m = matrixGrid(board, g.id)
              return m ? { cols: m.columns.length, rows: m.rows.length } : null
            })()
            : null
          return (
            <GroupHead
              key={`gh_${g.id}`}
              group={g}
              left={b.x}
              top={b.y}
              compareActive={!!compare && compare.groupId === g.id}
              grid={grid}
            />
          )
        })}

        {/* 板级评论（P2-D）：钉点/气泡/评论卡在世界层（世界坐标），面板反解成屏幕坐标。
            契约 §0 的并行边界只允许插这一个入口，所以四块 UI 都在这一个组件里。

            **位置很关键**：放在节点与组头之后、缩放手柄层之前。DOM 顺序就是绘制顺序 ——
            插在 head 之前（世界层第一个孩子）时，后画的节点卡片会盖住钉点/评论卡/面板，
            面板上的按钮就成了"看得见点不到"。z-index 只是第二道保险，不能替代顺序：
            节点的 z-index 一旦被将来某次重排抬高，单一 z-index 就守不住了。 */}
        <BoardComments />

        {/* 缩放手柄层：盖在节点之上，只有 8 个手柄吃指针（框体本身 pointer-events:none）。 */}
        {selBox && (
          <div
            ref={handlesRef}
            className="board-resize"
            style={{ left: selBox.x, top: selBox.y, width: selBox.w, height: selBox.h }}
            data-board-resize-box="1"
            onFocusCapture={onInnerFocus}
            onBlurCapture={onInnerBlur}
          >
            {HANDLES.map((h) => (
              <button
                key={h}
                type="button"
                className={`board-resize-h h-${h}`}
                data-board-resize={h}
                aria-label={HANDLE_LABEL[h][lang]}
                title={HANDLE_LABEL[h][lang]}
                onPointerDown={onResizePointerDown(h)}
              />
            ))}
            {/* ⌥ 缩放的即时提示：这次松手会把设计宽度改成画框宽度（reflow + 重截）。 */}
            {altResize ? (
              <span className="board-resize-alt" data-board-resize-alt="1" role="status">
                {t('bd.resize.alt')}
              </span>
            ) : null}
          </div>
        )}

        {/* 连接端口层：同样盖在节点之上，只有 4 个端口吃指针。
            单选才出现 —— 多选时「从哪个节点出发」没有唯一答案。 */}
        {portNode && portRect && (
          <div
            ref={portsRef}
            className="board-ports"
            style={{ left: portRect.x, top: portRect.y, width: portRect.w, height: portRect.h }}
            data-board-ports={portNode.id}
            onFocusCapture={onInnerFocus}
            onBlurCapture={onInnerBlur}
          >
            {PORTS.map((dir) => (
              <button
                key={dir}
                type="button"
                className={`board-port p-${dir}`}
                data-board-port={dir}
                aria-label={PORT_LABEL[dir][lang]}
                title={PORT_LABEL[dir][lang]}
                onPointerDown={onPortPointerDown(portNode.id)}
              />
            ))}
          </div>
        )}

        {/* 拉线预览：画在世界层里，跟着平移缩放走；落点合法时变实线 + 朱红。 */}
        {previewD && (
          <svg className="board-edge-preview-layer" aria-hidden="true">
            <path
              className={`board-edge-preview${connect?.target ? ' is-valid' : ''}`}
              data-board-edge-preview="1"
              d={previewD}
              markerEnd="url(#bd-ah-sel)"
            />
          </svg>
        )}

        {/* 边标签输入：HTML 层，位置与字号按 --wb-k 反缩放，任何缩放下都可读。 */}
        {edgeEdit && edgeEditPoint && (
          <EdgeLabelEditor
            key={edgeEdit.id}
            value={edgeEdit.value}
            lang={lang}
            style={{ left: edgeEditPoint.mx, top: edgeEditPoint.my }}
            onCommit={(v) => commitEdgeLabel(edgeEdit.id, v)}
            onCancel={() => setEdgeEdit(null)}
          />
        )}
      </div>

      {/* 框选矩形按屏幕坐标画：世界层是 scale 过的，画在里面会跟着缩放变粗变细。 */}
      {marquee && (
        <div
          className="board-marquee"
          data-board-marquee="1"
          aria-hidden="true"
          style={{ left: marquee.x, top: marquee.y, width: marquee.w, height: marquee.h }}
        />
      )}

      {/* 上下文菜单（T3）：桌面右键 + 触屏长按共用。屏幕坐标，不吃缩放。 */}
      {ctxMenu && (
        <div
          ref={ctxRef}
          className="board-ctx"
          data-board-occluder="1"
          role="menu"
          aria-label={t('bd.menu')}
          data-board-ctx-menu="1"
          style={{ left: ctxMenu.x, top: ctxMenu.y }}
          onPointerDown={(e) => e.stopPropagation()}
          onContextMenu={(e) => e.preventDefault()}
          onKeyDown={onCtxKeyDown}
        >
          {buildCtxItems(ctxMenu).map((item) => (
            <button
              key={item.action}
              type="button"
              role="menuitem"
              className={`board-ctx-item${item.danger ? ' is-danger' : ''}`}
              data-board-ctx={item.action}
              disabled={item.disabled}
              aria-disabled={item.disabled || undefined}
              title={item.hint || undefined}
              onClick={() => ctxAction(item.action)}
            >
              {item.label}
            </button>
          ))}
        </div>
      )}

      {/* 「不能建重复边」这类手势提示：贴在画布顶部，2.6s 自动消失，不吃指针。 */}
      {edgeNote && (
        <div className="board-edge-note" data-board-edge-note="1" role="status">
          {edgeNote}
        </div>
      )}

      {/* 拖入提示（P1-5）：只说明"松手会放在指针处"，落点本身由指针决定，不画假目标框。 */}
      {dropActive && (
        <div className="board-drop-hint" data-board-drop-hint="1" role="status">
          {t('bd.drop.hint')}
        </div>
      )}

      {ready && board.nodes.length === 0 && (
        <div className="board-empty" data-board-empty="1">
          <h2 className="board-empty-title">{t('bd.empty.title')}</h2>
          <p className="board-empty-hint">{t('bd.empty.hint')}</p>
          <div className="board-empty-actions">
            <button type="button" className="board-empty-primary" onClick={addCardAtCenter}>
              {t('bd.empty.addCard')}
            </button>
            {/* 产物选择器是 Phase 2B：先如实置灰并说明原因，不做假入口。 */}
            <button type="button" className="board-empty-ghost" disabled title={t('bd.empty.hint')}>
              {t('bd.empty.addArtifact')}
            </button>
          </div>
        </div>
      )}
    </div>
  )
}
