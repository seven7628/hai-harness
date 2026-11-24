// 画布内 hot live 的**纯**决策层（P1-C1，计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md
// §3.1.4–3.1.5 / §4.3 / §4.5 / §4.6.2，不变量 I1/I7/I8/I11/I15）。
//
// 分工（三块，不许互相偷做）：
//   1. **P1-B**（`lib/renderSession.ts`）：显示比例、档位、dpr、遮挡、9 态转移、epoch、点击意图。
//      —— 本文件**不**复制任何阈值（0.85/1.15、4px、120ms 全部 import）。
//   2. **本文件**：把 P1-B 的结论落到"画布的一个节点"上，补齐 P1-B 不知道的两件事：
//        · **页面区**（frame 减去卡头/描边）在屏幕上的矩形 —— 原生视图只许盖这里（I15/I7）；
//        · **I7 的 100% 闸**：页面区屏幕尺寸必须 ≡ 设计视口（±2 CSS px）。P1-A 没有
//          metrics/scale 原语，`bounds ≠ viewport` 就是**重排**，所以宁可退回快照，
//          也不许让 0.85 / 1.15 的画布缩放把页面重排一次。
//   3. **store**（`useBoardStore`）：意图/世代/会话 id 的唯一写入口（见 `applyCanvasLive`）。
//      **只存状态，不发 IPC、不读 DOM** —— 这两个副作用在 `BoardCanvasLive.tsx` 里。
//
// 为什么把"算一个矩形"也做成纯函数：这条链上最容易错的是坐标系（世界 → 屏幕 → 窗口
// client px，再被主进程 × zoomFactor 换成 DIP）。它只在真窗口 + 真缩放下才现形，
// 而那正是"每次都要起 Electron 才能测"的那种 bug；纯函数能在 Node 里逐格钉住。
import type { ArtifactViewport } from './board'
import {
  LIVE_SCALE_MIN,
  LIVE_SCALE_MAX,
  decideRender,
  renderKeyOf,
  shouldHideLive,
  zoomToFitScale,
  type RenderMode,
  type RenderRect,
  type RenderReason,
  type RenderSession,
  type RenderSize,
  type SnapshotDpr,
} from './renderSession'

// —— 常量（P1-C1 新增的只有两个：I7 的像素宽容度与 rect 节流）——

/** 页面区屏幕尺寸与设计视口的允许误差（CSS px）。
 *  1px 描边会让页面区比 frame 窄 2px（左右各 1），所以 0 是不可能的；2 是"肉眼不可见"的上限。 */
export const LIVE_VIEWPORT_TOLERANCE_CSS_PX = 2

/** 矩形变化超过它才发 `render:rect`（§4.5.4：只在变化 > 1px 时同步）。 */
export const LIVE_RECT_MIN_DELTA_PX = 1

/** `render:rect` 的最小间隔：rAF 合并 + 33ms ≈ 30Hz（§4.5.4 的"每 2 帧一次"）。 */
export const LIVE_RECT_MIN_INTERVAL_MS = 33

// —— 坐标系 ——

/** 画布根节点在**窗口 client** 坐标系里的左上角（= getBoundingClientRect 的 left/top）。 */
export interface CanvasOrigin {
  left: number
  top: number
}

/** Board 的画布视口（与 whiteboard.ts 的 WhiteboardViewport 同形：屏幕像素 + 缩放）。 */
export interface CanvasViewport {
  x: number
  y: number
  k: number
}

/**
 * 节点页面区在窗口 client 坐标系里的矩形（**世界 → 屏幕**，不含 DOM 测量）。
 *
 * `head` = 卡头高度 + 描边（世界坐标 px；与 board.css 的 .board-node / .board-node-head 同口径）。
 * 真实运行时不拿它当唯一事实源 —— 控制器优先用 `.board-node-shot` 的
 * `getBoundingClientRect()`（CSS 改了也不用同步改常量）；这个函数是**回退**，
 * 也是纯测试里钉坐标系的那一支。
 */
export function canvasPageAreaOf(input: {
  canvas: CanvasOrigin | null | undefined
  viewport: CanvasViewport | null | undefined
  frame: RenderSize | null | undefined
  head: { top: number; bottom: number; side: number } | null | undefined
}): RenderRect | null {
  const ox = fin(input.canvas?.left)
  const oy = fin(input.canvas?.top)
  const vx = fin(input.viewport?.x)
  const vy = fin(input.viewport?.y)
  const k = fin(input.viewport?.k)
  const fx = fin((input.frame as { x?: number } | null)?.x)
  const fy = fin((input.frame as { y?: number } | null)?.y)
  const fw = fin(input.frame?.w)
  const fh = fin(input.frame?.h)
  const top = fin(input.head?.top)
  const bottom = fin(input.head?.bottom)
  const side = fin(input.head?.side)
  if (![ox, oy, vx, vy, k, fx, fy, fw, fh, top, bottom, side].every(Number.isFinite)) return null
  if (k <= 0 || fw <= 0 || fh <= 0) return null
  const w = (fw - side * 2) * k
  const h = (fh - top - bottom) * k
  if (!(w > 0) || !(h > 0)) return null
  return { x: ox + vx + (fx + side) * k, y: oy + vy + (fy + top) * k, w, h }
}

/** `.board-node-shot` 的实测矩形 → 页面区（与 canvasPageAreaOf 同坐标系，但来自 DOM）。 */
export function pageAreaFromDom(shot: { left: number; top: number; width: number; height: number } | null | undefined): RenderRect | null {
  if (!shot) return null
  const { left, top, width, height } = shot
  if (![left, top, width, height].every((v) => Number.isFinite(v))) return null
  if (!(width > 0) || !(height > 0)) return null
  return { x: left, y: top, w: width, h: height }
}

// —— I7：100% 闸（页面区 ≡ 设计视口）——

export interface CanvasLiveGate {
  /** 可以挂原生视图（页面区宽度 ≡ 设计视口宽度，且高度够）。 */
  ok: boolean
  /** ok=false 的原因；ok=true 时是 'live'。 */
  reason: RenderReason | 'viewport-mismatch'
  /** 原生视图矩形（CSS px）：**尺寸恒等于设计视口**，原点 = 页面区左上角。 */
  rect: RenderRect | null
  /** 卡片分给页面的宽度 − 设计视口宽（>0 = 卡片更宽）。诊断/文案用。 */
  dw: number
  /** 页面区高 − 设计视口高（>0 = 卡片比首屏更高，这是整页卡片的常态）。 */
  dh: number
}

/**
 * 这条闸是 P1-C1 对 I7 的**唯一**落点：
 *
 *   · **宽度**必须 ≡ 设计视口（±`tolerance`）。宽度决定排版，差得多就是"卡片被缩放显示"，
 *     而原生视图永远按 100% 排版 —— 挂上去就和下面的快照对不上；
 *   · **高度**只要 **≥** 设计视口（− tolerance）：整页卡片的页面区比首屏高得多，原生视图
 *     只盖**首屏那一段**（§12.2.9 约束 4："live 只是设计视口，不是整页可交互"），
 *     下面继续显示快照。卡片比首屏还矮时才不许 live（那会变成"页面被容器截断"）。
 *
 * **宽度为什么要用「卡片分给页面的宽度」而不是 `.board-node-shot` 的量测**：
 * 卡片有 1px 描边，`frame.w × k − 2k` 才是 shot 的宽度。若直接拿 shot 宽度比视口，
 * 那么只要 k ≠ 1（例如 frame.w=240 的手机节点 ⌘0 后 k=1.625），描边就被放大成 3.25px，
 * 于是"明明已经回到 100%"却永远挂不上。卡片**分给页面的外框宽度** = `frame.w × k`，
 * 在 s=1 时恒等于设计视口宽（0 误差，与 frame 多宽无关）。
 * 原生矩形仍以 shot 的左上角为原点：s=1 时它的右边缘正好落在卡片外框的右边缘
 *（左描边 1px 留在外面可见），永远不会盖住卡头，也永远不会越出节点。
 *
 * 返回的 `rect` **尺寸恒等于 viewport**（不是页面区尺寸）：主进程的 `matchesViewport`
 * 比的是 bounds ≡ viewport.w/h，用页面区尺寸会让 1px 描边永远判成"不是 100%"。
 */
export function canvasLiveGateOf(input: {
  pageArea: RenderRect | null | undefined
  viewport: Pick<ArtifactViewport, 'w' | 'h'> | null | undefined
  /** 节点 frame（世界坐标）与画布 k：用来还原"卡片分给页面的外框宽度"。 */
  frame?: RenderSize | null
  canvasK?: number
  tolerancePx?: number
}): CanvasLiveGate {
  const tol = Number.isFinite(input.tolerancePx) ? Math.max(0, Number(input.tolerancePx)) : LIVE_VIEWPORT_TOLERANCE_CSS_PX
  const vw = fin(input.viewport?.w)
  const vh = fin(input.viewport?.h)
  const a = input.pageArea
  if (!(vw > 0) || !(vh > 0) || !a || !measurable(a)) {
    return { ok: false, reason: 'viewport-unknown', rect: null, dw: NaN, dh: NaN }
  }
  const k = fin(input.canvasK)
  const fw = fin(input.frame?.w)
  // 卡片分给页面的宽度：有 frame+k 时用外框（含描边），否则退回量测到的 shot 宽度。
  const layoutW = Number.isFinite(k) && k > 0 && Number.isFinite(fw) && fw > 0
    ? Math.max(a.w, fw * k)
    : a.w
  const dw = layoutW - vw
  const dh = a.h - vh
  // 用 1e-6 的余量：s=1 时 layoutW 恒为 viewport.w，浮点误差不该把"刚好过关"判成不过。
  const eps = 1e-6
  if (Math.abs(dw) > tol + eps) return { ok: false, reason: 'viewport-mismatch', rect: null, dw, dh }
  if (dh < -tol - eps) return { ok: false, reason: 'viewport-mismatch', rect: null, dw, dh }
  // 整数化到 CSS px 的十分位：主进程再 ×zoomFactor 取整，这里的舍入决定了不会 1px 抖。
  return {
    ok: true,
    reason: 'live',
    rect: {
      x: round1(a.x),
      y: round1(a.y),
      // 尺寸**不用**页面区的：I7 要求 bounds ≡ viewport，1px 描边的差由 rect 自己承担。
      w: round1(vw),
      h: round1(vh),
    },
    dw,
    dh,
  }
}

/** 原生视图矩形 → 传输层（`RenderRect` 是 {x,y,width,height}）。 */
export function liveRectWire(rect: RenderRect | null | undefined): { x: number; y: number; width: number; height: number } | null {
  if (!rect || !measurable(rect)) return null
  return { x: Math.round(rect.x), y: Math.round(rect.y), width: Math.round(rect.w), height: Math.round(rect.h) }
}

/** 两个矩形是否值得再发一次 IPC（任一坐标/尺寸变化 > minDelta）。null 与 null 视为没变。 */
export function liveRectChanged(
  prev: RenderRect | null | undefined,
  next: RenderRect | null | undefined,
  minDelta = LIVE_RECT_MIN_DELTA_PX,
): boolean {
  if (!prev && !next) return false
  if (!prev || !next) return true
  const d = Math.max(0, Number(minDelta) || 0)
  return (
    Math.abs(prev.x - next.x) > d ||
    Math.abs(prev.y - next.y) > d ||
    Math.abs(prev.w - next.w) > d ||
    Math.abs(prev.h - next.h) > d
  )
}

// —— 决策：P1-B 的结论 + I7 闸 + 会话 ——

export type CanvasLiveReason =
  | RenderReason
  /** 页面区屏幕尺寸 ≠ 设计视口（I7）：先"放大到 100%"或换设备预设，不许重排页面。 */
  | 'viewport-mismatch'
  /** 老主进程/浏览器 mock 没有 `render:*`：留在快照档，不是坏了。 */
  | 'unsupported'
  /** 主进程把 bounds 裁进了窗口内容区（节点被拖到可视区外）：不缩不挪，藏起来。 */
  | 'clipped'
  /** P1-A 报的 hidden 原因：窗口失焦 / 最小化。**不自动恢复**（要等用户再碰一下）。 */
  | 'window-blur'
  | 'window-minimize'
  /** 用户退出（Esc / 点另一个节点 / 关板）。 */
  | 'escape'
  | 'board-closed'
  | 'board-switched'
  | 'workspace-changed'
  | 'node-gone'
  | 'replaced'
  /** FocusView（产物标签）接手：画布上的原生视图必须让位，否则两个视图抢同一块屏幕。 */
  | 'focus-view'
  /** 进入对比模式（P2-A）：对比墙是快照模式，原生视图必须先让位。 */
  | 'compare'
  /** 还没选目标。 */
  | 'idle'

/** 原生会话的现状（`exists` 是判别位：不存在时不该带状态）。 */
export type CanvasLiveSessionFacts =
  /** `reason` 只在 degraded 时有意义（崩溃 / 失焦 / 遮挡），决定"保不保活"。 */
  | { exists: true; state: 'mounting' | 'live' | 'degraded'; reason?: CanvasLiveReason }
  | { exists: false }

/** P1-B 认得的原因（其余一律按"可恢复的遮挡"处理：只藏不毁）。 */
const RENDER_REASON_SET = new Set<string>([
  'live', 'mounting', 'not-target', 'scale-out', 'viewport-unknown', 'snapshot-pending',
  'session-closed', 'stale-key', 'node-too-small', 'version-unresolved', 'occluded',
  'pending-overlay', 'mount-failed', 'capture-failed', 'process-gone',
])

/** 本层的 reason → P1-B 的 reason（只影响"保不保活"，不改可见性）。 */
export function renderReasonOf(reason: CanvasLiveReason | null | undefined): RenderReason {
  if (!reason) return 'occluded'
  return RENDER_REASON_SET.has(reason) ? (reason as RenderReason) : 'occluded'
}

export interface CanvasLiveInput {
  target: boolean
  nodeId: string
  frame: RenderSize
  canvasK: number
  /** 实测的页面区（优先）或按 frame 算的（回退）；null = 量不出来。 */
  pageArea: RenderRect | null
  viewport: Pick<ArtifactViewport, 'w' | 'h'> | null | undefined
  /** RenderKey 的原料（解析后的版本必须是 > 0）。 */
  key: { artifactId: string; version: number; entry: string; viewport: ArtifactViewport | null | undefined; scheme?: 'light' | 'dark' }
  occluders?: readonly (RenderRect | null)[] | null
  pendingOverlay?: boolean
  /** 控制器自己的"按住不恢复"闸（窗口失焦）：非 null 时一律按遮挡处理。 */
  hold?: CanvasLiveReason | null
  /**
   * 底下有没有这张**整页快照**（I15）。没有就不挂：原生视图加载要几百毫秒，
   * 那段时间底下必须是图，不能是白卡片。
   */
  snapshotReady?: boolean
  /**
   * 原生会话的现状。
   *   · `exists` = 已经有 sessionId（视图已建）；
   *   · `state` = 'mounting'（首帧还没提交，报「挂载中…」）/ 'live'（已提交）/
   *     'degraded'（崩溃或降级：保不活，几何一变就该收掉）。
   *
   * 为什么不传整个 P1-B `RenderSession`：那个状态机（9 态 18 事件）属于快照/挂载协同，
   * P1-C1 只需要这三个事实；把中间态疏进来会让"遮挡恢复"依赖一条我们没在跑的状态机。
   */
  session?: CanvasLiveSessionFacts | null
}

export interface CanvasLiveView {
  /** P1-B 的结论（snapshot / mounting / live / degraded / placeholder）。 */
  mode: RenderMode
  reason: CanvasLiveReason
  /** `已降级`/`快照` 的判据：只有"本来能 live 却没成"才算降级。 */
  badge: CanvasLiveBadge
  displayScale: number
  /** 页面区屏幕矩形（可达时）。 */
  pageArea: RenderRect | null
  /** 原生视图矩形（mode ∈ live/mounting/degraded 且几何达标时才非 null）。 */
  rect: RenderRect | null
  viewportMatch: boolean
  snapshotDpr: SnapshotDpr
  liveVisible: boolean
  liveAlive: boolean
  /** 页面区宽 − 设计视口宽（诊断/文案）。 */
  dw: number
  dh: number
}

export type CanvasLiveBadge = 'snapshot' | 'mounting' | 'live' | 'degraded'

/**
 * 这一帧该画什么（原生视图该不该存在/可见，以及它的矩形）。
 *
 * 为什么分两步合成而不是把遮挡也交给 `decideRender`：P1-B 的遮挡判据是**节点矩形**
 * （它不知道卡头），而原生视图只盖**页面区**。直接用节点矩形会让"菜单压在卡片下半截的
 * 快照上"也把首屏 live 藏掉。所以：
 *   ① `decideRender`（关掉遮挡）先判：尺寸 / 版本 / 档位 / 会话状态 —— 阈值与降级阶梯全部来自 P1-B；
 *   ② I7 闸：页面区屏幕尺寸 ≠ 设计视口 ⇒ **销毁视图**（不是藏，否则恢复时页面已按旧 bounds 重排）；
 *   ③ 遮挡 / 未决浮层 / 粘滞闸：只把**可见性**翻成 false（视图保活，I8 只许隐藏）。
 */
export function canvasLiveOf(input: CanvasLiveInput): CanvasLiveView {
  const pageArea = input.pageArea && measurable(input.pageArea) ? input.pageArea : null
  const gate = canvasLiveGateOf({ pageArea, viewport: input.viewport, frame: input.frame, canvasK: input.canvasK })
  const session = input.session ?? null
  // ① 几何 + 会话（**不含**遮挡）：阈值/次序全部来自 P1-B。
  //    没有会话时合成 P1-B 的 'ready'（= 有快照、条件都满足、**现在**该挂）或 'idle'
  //    （= 快照还没到手，先别挂，I15）。有会话时就用它的真实状态（mounting / live / 保活）。
  const p1b: RenderSession = session?.exists
    ? {
        state: session.state === 'mounting' ? 'mounting' : session.state === 'degraded' ? 'degraded' : 'live',
        // 会话里记的原因只用于"保不保活"（occluded / pending-overlay 才保活；
        // 崩溃/挂载失败保不活 → liveAlive=false → 控制器收会话）。
        reason: session.state === 'degraded' ? renderReasonOf(session.reason) : undefined,
        epoch: 0,
      }
    : { state: input.snapshotReady ? 'ready' : 'idle', epoch: 0 }
  const decision = decideRender({
    target: input.target,
    frame: input.frame,
    canvasK: input.canvasK,
    key: { scheme: 'light', ...input.key },
    origin: pageArea ? { x: pageArea.x, y: pageArea.y } : null,
    occluders: null,
    pendingOverlay: false,
    session: p1b,
  })
  const hold = input.hold ?? null
  const pending = input.pendingOverlay === true

  // ② I7 闸：几何不达标 ⇒ **不许有视图**（不是藏：恢复时页面已按旧 bounds 重排）。
  const gateBlocks = !gate.ok && decision.mode !== 'snapshot' && decision.mode !== 'placeholder'
  const mode0: RenderMode = gateBlocks
    ? decision.mode === 'placeholder' ? 'placeholder' : 'snapshot'
    : decision.mode
  const reason0: CanvasLiveReason = gateBlocks ? gate.reason : decision.reason
  const exists = gate.ok && (decision.mode === 'live' || decision.mode === 'mounting' || decision.liveAlive)
  const rect = exists ? gate.rect : null

  // ③ 可见性只由**几何 + 遮挡 + 粘滞闸**决定，**不**信任（可能滞后的）会话状态：
  //    浮层撤走之后必须能原地亮回来，否则 120ms 的恢复永远不发生（§4.5.2）。
  let mode: RenderMode = mode0
  let reason: CanvasLiveReason = reason0
  let visible = false
  if (rect) {
    if (hold) {
      mode = 'degraded'
      reason = hold
    } else if (pending) {
      mode = 'degraded'
      reason = 'pending-overlay'
    } else if (shouldHideLive(rect, input.occluders ?? null)) {
      mode = 'degraded'
      reason = 'occluded'
    } else if (!session?.exists || session.state === 'mounting') {
      // 还没挂 / 首帧还没提交：报 mounting（I11：不许提前亮 LIVE）。
      mode = 'mounting'
      reason = 'mounting'
    } else {
      mode = 'live'
      reason = 'live'
      visible = true
    }
  }

  return {
    mode,
    reason,
    badge: canvasLiveBadgeOf({ mode, reason }),
    displayScale: decision.displayScale,
    pageArea,
    rect,
    viewportMatch: gate.ok,
    snapshotDpr: decision.snapshotDpr,
    liveVisible: visible,
    liveAlive: exists,
    dw: gate.dw,
    dh: gate.dh,
  }
}

/**
 * 角标：只允许四个值（`快照` / `挂载中…` / `LIVE` / `已降级`）。
 *
 * "档位不对/几何不达标"不是降级 —— 它是**正确答案**（计划 §3.1.4：这时候该显示快照 +
 * 「放大到 100% 可交互」），报"已降级"会让用户以为坏了。反过来，挂载失败、被遮挡、
 * 崩溃、被裁切都是"本来能 live" → 必须显式说降级（I11）。
 */
export function canvasLiveBadgeOf(input: { mode: RenderMode; reason: CanvasLiveReason }): CanvasLiveBadge {
  if (input.mode === 'live') return 'live'
  if (input.mode === 'mounting') return 'mounting'
  if (input.mode === 'degraded') return 'degraded'
  return 'snapshot'
}

/**
 * reason → i18n key 后缀。
 *
 * 只做**映射**不做文案：i18n 里 `bd.canvasLive.reason.<key>` 必须每个都有一条（I11：
 * 降级必须说清原因，不许只亮一个颜色）。未知值落到 `other`，不会渲染成空字符串。
 */
export function canvasLiveReasonKey(reason: CanvasLiveReason): string {
  switch (reason) {
    case 'live': return 'live'
    case 'mounting': return 'mounting'
    case 'idle': return 'idle'
    case 'not-target': return 'idle'
    case 'scale-out': return 'scaleOut'
    case 'viewport-mismatch': return 'viewportMismatch'
    case 'viewport-unknown': return 'viewportUnknown'
    case 'version-unresolved': return 'versionUnresolved'
    case 'node-too-small': return 'tooSmall'
    case 'snapshot-pending': return 'snapshotPending'
    case 'session-closed': return 'sessionClosed'
    case 'stale-key': return 'staleKey'
    case 'occluded': return 'occluded'
    case 'pending-overlay': return 'pendingOverlay'
    case 'mount-failed': return 'mountFailed'
    case 'capture-failed': return 'captureFailed'
    case 'process-gone': return 'processGone'
    case 'unsupported': return 'unsupported'
    case 'clipped': return 'clipped'
    case 'window-blur': return 'windowBlur'
    case 'window-minimize': return 'windowMinimized'
    case 'escape': return 'exit'
    case 'board-closed': return 'boardClosed'
    case 'board-switched': return 'boardSwitched'
    case 'workspace-changed': return 'workspaceChanged'
    case 'node-gone': return 'nodeGone'
    case 'replaced': return 'replaced'
    case 'focus-view': return 'focusView'
    default: return 'other'
  }
}

/** 该不该给"放大到 100% 可交互"的提示（只有几何类原因才给；遮挡/失败给了会误导）。 */
export function canvasLiveHintsZoom(reason: CanvasLiveReason): boolean {
  return reason === 'scale-out'
    || reason === 'viewport-mismatch'
    || reason === 'viewport-unknown'
    || reason === 'node-too-small'
}

/**
 * 粘滞类原因：这些状态下**不许**自动恢复（必须等用户动作，P1-A 的「restore only when asked」）。
 *
 * 只有"用户离开了这个窗口"算粘滞：失焦/最小化之后自己冒出来会盖住用户此刻在做的事。
 * 遮挡、档位、被裁切都是**几何事实**，条件一恢复就该回来（§4.5.2 的 120ms 恢复）。
 */
export function canvasLiveHoldsRestore(reason: CanvasLiveReason): boolean {
  return reason === 'window-blur' || reason === 'window-minimize'
}

// —— 会话（store 的 `canvasLive` 切片；纯转移，便于逐格断言）——

export type CanvasLiveState = 'idle' | 'mounting' | 'live' | 'hidden' | 'degraded' | 'closed'

export interface CanvasLiveSession {
  /** 当前 live 目标（同时最多一个，I1）。 */
  nodeId?: string
  /** 主进程会话 id（`render:open` 的回执）；`closed` 之后由控制器收。 */
  sessionId?: string
  /**
   * 目标世代：切换/退出/关板/换工作区都会推进。
   * 迟到的 preview/renderOpen/状态事件带着旧 epoch → **原样丢弃**（不许把徽标点回 LIVE）。
   */
  epoch: number
  state: CanvasLiveState
  reason: CanvasLiveReason
  /** 已下发的原生矩形（CSS px）。诊断与 e2e 用；组件订阅时不要读它（30Hz）。 */
  rect?: RenderRect
}

export function initialCanvasLive(): CanvasLiveSession {
  return { epoch: 1, state: 'idle', reason: 'idle' }
}

export type CanvasLiveEvent =
  /** 选目标（单击/双击/键盘）。同节点重复 = 幂等（不重开）。 */
  | { type: 'target'; epoch: number; nodeId: string }
  /** 控制器测完几何后的结论：能不能挂、原因、矩形。 */
  | { type: 'gate'; epoch: number; ok: boolean; reason: CanvasLiveReason; rect?: RenderRect | null }
  /** `render:open` 成功：记会话 id。 */
  | { type: 'opened'; epoch: number; sessionId: string }
  /** 主进程状态事件（mounting / live / hidden / crashed / closed）。 */
  | { type: 'native'; epoch: number; sessionId?: string; state: CanvasLiveState; reason: CanvasLiveReason; rect?: RenderRect | null }
  /**
   * 控制器每一帧的结论（视图该不该存在 / 该不该可见）。
   *
   * `visible: false` 只表示"藏起来"（视图保活，I8 的 120ms 原地恢复靠它）；
   * `alive: false` 才表示"该销毁"（几何越界 / 目标没了）。
   */
  | { type: 'view'; epoch: number; alive: boolean; visible: boolean; reason: CanvasLiveReason; rect?: RenderRect | null }
  /** 本地失败（preview 失败 / open 失败 / 老主进程）：必须带原因（I11）。 */
  | { type: 'degrade'; epoch: number; reason: CanvasLiveReason }
  /** 矩形同步（只更新诊断字段）。 */
  | { type: 'rect'; epoch: number; rect: RenderRect | null }
  /** 退出（Esc/点别的节点/关板）：推进 epoch、state=closed，**保留** sessionId 等控制器收尾。 */
  | { type: 'exit'; epoch: number; reason: CanvasLiveReason }
  /** 控制器已 render:close 完毕：清 id、回 idle。 */
  | { type: 'released'; epoch: number; reason: CanvasLiveReason }
  /** 关板/换板/换工作区/删节点：推进 epoch 并清空一切（不保留 sessionId）。 */
  | { type: 'cleanup'; epoch: number; reason: CanvasLiveReason }

/** 这个事件是不是迟到的（epoch 对不上）。没带 epoch 的同步事件不算。 */
export function isCanvasLiveStale(cur: CanvasLiveSession | null | undefined, epoch: number | null | undefined): boolean {
  if (!cur) return true
  if (epoch === null || epoch === undefined) return false
  const e = Number(epoch)
  if (!Number.isFinite(e)) return false
  return Math.floor(e) !== cur.epoch
}

/**
 * Esc 该不该被本层"吃掉"（§3.6.3 的层级 3：live 中 → 退出 live）。
 *
 * 判据是**屏幕上真的有东西可退**，而不是"有没有目标"：
 *   · `sessionId` 存在 = 原生视图已建（可见 / 挂着首帧 / 被遮挡藏起来）→ 吃；
 *   · `state` ∈ live / mounting / hidden → 同上（会话 id 还没回填的那几百毫秒也算）；
 *   · `degraded` / `closed` / `idle` 且没有会话 → 画布上**只有快照与角标**，本层没有
 *     任何层可退。这时必须让 Esc 落到下游（清选区 / 关浮层），否则"点过卡片之后
 *     Esc 就再也清不掉选区"—— 这是把 live 目标（一次点击的**意图**）当成了"打开的层"。
 *
 * 为什么不顺带把降级目标清掉：那是"意图"不是"层"，它会在几何恢复后自动重挂；Esc 的
 * 语义是一次只退一层，退不到意图这一层（与 §3.6.3 的严格顺序一致）。
 */
export function canvasLiveBlocksEscape(sess: CanvasLiveSession | null | undefined): boolean {
  if (!sess) return false
  if (sess.sessionId) return true
  return sess.state === 'live' || sess.state === 'mounting' || sess.state === 'hidden'
}

/**
 * 会话转移（**纯函数**）。所有异步路径都必须过它 —— 这是"恰好一个 live 目标"（I1）与
 * "迟到回包不许改状态"（P1-B 的 epoch 纪律）的唯一落点。
 */
export function applyCanvasLive(cur: CanvasLiveSession, ev: CanvasLiveEvent): CanvasLiveSession {
  switch (ev.type) {
    case 'target': {
      // 同节点同世代 = 重复点击：不重开（重开会让页面重新加载一次，闪一下）。
      const same = cur.nodeId === ev.nodeId && cur.epoch === ev.epoch
      if (same && cur.state !== 'closed' && cur.state !== 'idle') return cur
      return { nodeId: ev.nodeId, epoch: ev.epoch, state: 'mounting', reason: 'mounting' }
    }
    case 'cleanup':
      // 关板/换板：目标立即作废，但**会话 id 必须留着** —— 原生视图还没 close，
      // 控制器要靠它发最后一条 render:close（丢掉 = 一个视图泄漏在屏幕上，I12）。
      // 关闭完成后控制器发 `released`，那一步才真正清空。
      return {
        nodeId: undefined,
        sessionId: cur.sessionId,
        epoch: ev.epoch,
        state: cur.sessionId ? 'closed' : 'idle',
        reason: ev.reason,
        rect: undefined,
      }
    case 'exit':
      // 与 target/cleanup 一样，这里的 epoch 是**新**世代（调用方推进后再发），不做过期判定。
      return { ...cur, epoch: ev.epoch, state: 'closed', reason: ev.reason, rect: undefined }
    default:
      break
  }
  if (isCanvasLiveStale(cur, ev.epoch)) return cur
  switch (ev.type) {
    case 'gate': {
      if (!cur.nodeId) return cur
      if (!ev.ok) {
        // 几何不达标 = 现在不该有视图；sessionId 必须留着（控制器要先 close 再松手）。
        return { ...cur, state: cur.sessionId ? 'closed' : 'degraded', reason: ev.reason, rect: undefined }
      }
      return {
        ...cur,
        state: cur.sessionId ? (cur.state === 'live' ? 'live' : cur.state) : 'mounting',
        reason: ev.reason,
        ...(ev.rect ? { rect: ev.rect } : {}),
      }
    }
    case 'opened':
      if (!cur.nodeId) return cur
      return { ...cur, sessionId: ev.sessionId, state: 'mounting', reason: 'mounting' }
    case 'native': {
      // 会话 id 必须**逐字相等**：对不上就是换目标之后的旧事件（P1-A 在 replace 时会给
      // 旧会话发 closed），迟到的那条不许把徽标点回 LIVE，也不许把新会话标成 closed。
      if (!cur.sessionId || !ev.sessionId || ev.sessionId !== cur.sessionId) return cur
      if (ev.state === 'closed') {
        return { ...cur, sessionId: undefined, state: cur.nodeId ? 'degraded' : 'idle', reason: ev.reason, rect: undefined }
      }
      return { ...cur, state: ev.state, reason: ev.reason, ...(ev.rect ? { rect: ev.rect } : {}) }
    }
    case 'view': {
      if (!cur.nodeId) return cur
      if (!ev.alive) return { ...cur, state: 'closed', reason: ev.reason, rect: undefined }
      if (!ev.visible) {
        return { ...cur, state: cur.state === 'live' || cur.state === 'hidden' ? 'hidden' : cur.state, reason: ev.reason, ...(ev.rect ? { rect: ev.rect } : {}) }
      }
      // 还在挂载就别急着报 live（I11：等主进程的 document-committed）。
      const state: CanvasLiveState = cur.state === 'mounting' ? 'mounting' : 'live'
      return { ...cur, state, reason: state === 'mounting' ? 'mounting' : 'live', ...(ev.rect ? { rect: ev.rect } : {}) }
    }
    case 'degrade':
      if (!cur.nodeId) return cur
      return { ...cur, state: 'degraded', reason: ev.reason, rect: undefined }
    case 'rect':
      return { ...cur, rect: ev.rect ?? undefined }
    case 'released': {
      // 用户明确离开（Esc / 进 FocusView / 板没了 / 节点没了）→ 目标也一起清掉，
      // 绝不能"过一会儿自己又亮起来"。
      const detached = ev.reason === 'escape' || ev.reason === 'focus-view' || ev.reason === 'node-gone'
        || ev.reason === 'board-closed' || ev.reason === 'board-switched' || ev.reason === 'workspace-changed'
      if (detached) return { nodeId: undefined, sessionId: undefined, epoch: ev.epoch, state: 'idle', reason: ev.reason }
      // 几何类退出（scale-out / 被裁切 / 崩溃）→ 目标留着：条件恢复后可以自动重挂。
      return { ...cur, sessionId: undefined, state: 'degraded', reason: ev.reason, rect: undefined }
    }
    default:
      return cur
  }
}

/** 主进程的 render:state → 会话状态。reason 里的 P1-A 专有值在这里收口成可显示的原因。 */
export function canvasLiveNativeEvent(input: {
  epoch: number
  sessionId: string
  state: 'mounting' | 'live' | 'hidden' | 'closed' | 'crashed'
  reason?: string
  rect?: RenderRect | null
}): CanvasLiveEvent {
  const r = String(input.reason ?? '')
  const reason: CanvasLiveReason = (() => {
    if (input.state === 'hidden') {
      if (r === 'window-blur') return 'window-blur'
      if (r === 'window-minimize') return 'window-minimize'
      if (r === 'outside-window' || r === 'no-rect') return 'clipped'
      if (r === 'renderer-reload') return 'board-switched'
      // 这一条是我们自己发下去的 viewport-mismatch（I7 硬失败）回执：必须原样认出来，
      // 否则会被归成"浮层开着"，文案就骗人了（I11）。
      if (r === 'viewport-mismatch') return 'viewport-mismatch'
      if (r === 'occluded') return 'occluded'
      // P1-A 自己的 hide 原因（caller / occluded / …）：都归到"被挡住"。
      return 'occluded'
    }
    if (input.state === 'crashed') return 'process-gone'
    if (input.state === 'live') return 'live'
    if (input.state === 'mounting') return 'mounting'
    // closed
    if (r === 'replaced') return 'replaced'
    if (r === 'disposed' || r === 'closed') return 'board-closed'
    return 'session-closed'
  })()
  const state: CanvasLiveState =
    input.state === 'live' ? 'live'
      : input.state === 'hidden' ? 'hidden'
        : input.state === 'mounting' ? 'mounting'
          : input.state === 'crashed' ? 'degraded'
            : 'degraded'
  return { type: 'native', epoch: input.epoch, sessionId: input.sessionId, state, reason, rect: input.rect ?? null }
}

// —— 挂载编排（preview → render:open）：只在这里，且 URL **只**来自 preview ——

export interface CanvasLiveTarget {
  workspace: string
  boardId?: string
  nodeId: string
  artifactId: string
  /** 解析后的真实版本，必须 > 0（0 = follow latest 必须由调用方先解析）。 */
  version: number
  /** 工作区相对的入口路径。 */
  entry: string
  viewport: { w: number; h: number }
}

export type CanvasLiveResolveResult =
  | { ok: true; target: CanvasLiveTarget }
  | { ok: false; reason: CanvasLiveReason; code?: string }

export interface CanvasLivePreviewReply {
  ok: boolean
  url?: string
  /** bridge 解析后的真实版本（follow latest 时是当时的 latest）。 */
  version?: number
  code?: string
  error?: string
}

/** `render:open` 的形状（与 transport/types.ts 的 RenderOpenRequest 同形；这里不 import 它，
 *  是为了让纯层不依赖 Electron 侧类型 —— 两边的字段名由测试逐字钉住）。 */
export interface CanvasLiveOpenRequest {
  boardId?: string
  nodeId: string
  workspace: string
  artifactId: string
  version: number
  entry: string
  srcPath: string
  url: string
  viewport: { w: number; h: number }
  rect: { x: number; y: number; width: number; height: number }
  visible: boolean
  replace: boolean
}

export interface CanvasLiveOpenReply {
  ok: boolean
  sessionId?: string
  state?: string
  epoch?: number
  code?: string
  message?: string
}

export interface CanvasLiveOpenDeps {
  /** 解析目标（版本/入口/视口）。**不许**在这里造 URL。 */
  resolve: () => Promise<CanvasLiveResolveResult>
  /** `transport.artifactPreview`：URL 的唯一来源。 */
  preview: (target: CanvasLiveTarget) => Promise<CanvasLivePreviewReply>
  /** `transport.renderOpen`。 */
  open: (req: CanvasLiveOpenRequest) => Promise<CanvasLiveOpenReply>
}

export type CanvasLiveOpenResult =
  | { ok: true; sessionId: string; state: string; request: CanvasLiveOpenRequest }
  | { ok: false; reason: CanvasLiveReason; code?: string; message?: string }

/**
 * 一次挂载：**解析 → 取签名 URL → render:open**。
 *
 * 三条硬纪律（都有测试）：
 *   1. 版本必须 > 0。0 = follow latest，交给 `resolve` 解析；解析不出来就退快照 +
 *      `version-unresolved`（I3/I11），绝不发一个 `@v0`；
 *   2. `url` **只**用 `preview()` 的返回值，一个字符都不拼（主进程有「本进程签发」登记表，
 *      自造 URL 会被 URL_NOT_ISSUED 拒掉 —— 在这里造只是在制造一次必然失败）；
 *   3. `rect` 是**页面区**的左上角 + 设计视口尺寸（I7）；`replace: true` = 单视图就地切换（I1）。
 */
export async function openCanvasLive(deps: CanvasLiveOpenDeps, req: { rect: RenderRect }): Promise<CanvasLiveOpenResult> {
  const resolved = await deps.resolve()
  if (!resolved.ok) return { ok: false, reason: resolved.reason, code: resolved.code }
  const target = resolved.target
  const version = Math.floor(Number(target.version) || 0)
  if (version <= 0) return { ok: false, reason: 'version-unresolved', code: 'NO_VERSION' }
  const vw = Math.floor(Number(target.viewport?.w) || 0)
  const vh = Math.floor(Number(target.viewport?.h) || 0)
  if (vw <= 0 || vh <= 0) return { ok: false, reason: 'viewport-unknown', code: 'NO_VIEWPORT' }
  if (!target.workspace || !target.artifactId || !target.entry) {
    return { ok: false, reason: 'mount-failed', code: 'BAD_TARGET' }
  }

  const preview = await deps.preview(target)
  // `!preview.url` 也在这里挡住：没有 URL 就去 open 等于让主进程报一个更难懂的错。
  if (!preview.ok || !preview.url) {
    return { ok: false, reason: 'mount-failed', code: preview.code ?? 'PREVIEW_FAILED', message: preview.error }
  }
  const url = preview.url
  // 用 preview 回执里的版本（URL 里签的就是它）；缺省才退回解析值。
  const shown = Math.floor(Number(preview.version) || 0) > 0 ? Math.floor(Number(preview.version)) : version

  const request: CanvasLiveOpenRequest = {
    ...(target.boardId ? { boardId: target.boardId } : {}),
    nodeId: target.nodeId,
    workspace: target.workspace,
    artifactId: target.artifactId,
    version: shown,
    entry: target.entry,
    srcPath: `artifact:${target.artifactId}@v${shown}`,
    url,
    viewport: { w: vw, h: vh },
    rect: liveRectWire(req.rect) as { x: number; y: number; width: number; height: number },
    visible: true,
    // 单视图：换目标就地切换（P1-A 复用同一个 WebContentsView，§4.3.2）。
    replace: true,
  }
  const opened = await deps.open(request)
  if (!opened.ok || !opened.sessionId) {
    return { ok: false, reason: 'mount-failed', code: opened.code ?? 'OPEN_FAILED', message: opened.message }
  }
  return { ok: true, sessionId: opened.sessionId, state: String(opened.state ?? 'mounting'), request }
}

/** 复用的 P1-B 出口：让调用方/测试不必再 import renderSession（减少"第二个阈值源"）。 */
export const canvasLiveConstants = {
  LIVE_SCALE_MIN,
  LIVE_SCALE_MAX,
  LIVE_VIEWPORT_TOLERANCE_CSS_PX,
  LIVE_RECT_MIN_DELTA_PX,
  LIVE_RECT_MIN_INTERVAL_MS,
} as const

export { renderKeyOf, shouldHideLive, zoomToFitScale }

// —— 小工具 ——

function fin(v: unknown): number {
  const n = Number(v)
  return Number.isFinite(n) ? n : NaN
}

function measurable(r: RenderRect): boolean {
  return Number.isFinite(r.x) && Number.isFinite(r.y) && Number.isFinite(r.w) && Number.isFinite(r.h) && r.w > 0 && r.h > 0
}

function round1(v: number): number {
  return Math.round(v * 10) / 10
}
