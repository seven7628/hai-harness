// 节点渲染会话 / 渲染决策的**纯模型**（P1-B，计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md
// §3.1.4–3.1.5 / §4.3.2–4.3.3 / §4.4.3 / §4.5.2，不变量 I1 / I5 / I8 / I11 / I15）。
//
// 为什么不 import React / Electron / store：
// 这一层回答的全是**判定**问题 —— 「这张卡片这一帧该挂原生视图、还是显示快照、还是只画
// 标题条」「快照该按几倍 dpr 取」「有浮层压上来时原生视图该隐藏还是挪开」「这个迟到回包还
// 算不算数」。判定错了，用户看到的是「点了没反应」「LIVE 徽标亮着但画面是旧的」「浮层下面
// 的页面还在抢点击」—— 这类 bug 在真窗口里复现一次很贵（要真视图、真遮挡、真崩溃），
// 而判定本身只是几个数值区间的比较。抽成纯函数后 scripts/test-render-session.mjs 能在
// Node 里把阈值表、遮挡表、转移矩阵逐格钉住（与 liveView-test.ts 同一套纪律）。
//
// —— 与 liveView.ts 的分工（本文件最容易读错的地方）——
//   · lib/liveView.ts 管**会话**：一块板一个 LiveView 标签，13 态；回答「返回条还在不在、
//     这个标签还能不能回去、闲置够久该不该休眠」。
//   · lib/renderSession.ts（本文件）管**节点这一帧画什么**：9 态 + 5 种渲染模式；回答
//     「要不要为这个节点挂一个原生视图、挂在哪、现在该不该可见」。
// 两者都有 epoch，但语义不同、也不共享：
//   · liveView 的 epoch 是**会话世代**（进标签 / 切节点时推进，useBoardStore 的 liveEpochSeq）；
//   · 这里的 epoch 是**一次挂载的生命周期**（MOUNT / RETRY / KEY_CHANGED / 释放 / 关闭 都会推进），
//     迟到回包靠它丢弃（§4.3.3「期间 epoch+1，旧回包一律丢弃」）。
// 本层**不读** liveView，liveView **不读**本层；接线时由 coordinator 把 LiveTarget 映射成
// 这里的输入（同一节点两边 epoch 不相等是正常的，不是 bug）。
//
// 四个**同名不同义**的词，接线时最容易接错，先在这里钉死：
//   · `ready`：liveView 是"回到 Board 但视图还活着（徽标仍算 live）"；本层是"有快照、
//     就等挂载（什么都没挂）"。本层的 ready 只表示**快照可用**。
//   · `mounting`：liveView 是"标签已开、等 view 创建"；本层是"这个节点的视图正在建
//     （或该建了）"。一个板只有一个 liveView 会话，却可能有 N 个节点在测量/取图。
//   · `live`：两边都是"视图可用"，但 liveView 的 live 是**标签在前台**，本层的是
//     **原生视图可见**。用户在板上一滚轮缩出档位时，本层离开 live、liveView 仍是 live。
//   · `epoch`：见上（会话世代 vs 挂载生命周期）。
// 徽标的取值口径以本层的 `mode`/`reason` 为准（节点角上到底画着什么），liveView 的
// `liveBadgeOf` 继续负责返回条与"这个标签还能不能回去"。
//
// 三条全局纪律：
//   1. 失败必须有 code（I11）：进 degraded/crashed 的转移会带上 error.code，不允许停在
//      「看起来在加载」。只有"遮挡"这一种降级没有 error —— 它不是失败，是仲裁。
//   2. 降级必须可见（I11 / §3.1.4）：mode='snapshot' 但 reason='scale-out' 时 UI 要显示
//      「◍ 快照 · 放大到 100% 可交互」；本文件只给 reason，文案在 i18n。
//   3. 遮挡只**隐藏**、不缩小不移动（I8）：decideRender 返回 liveVisible=false 且
//      liveAlive=true（**已经有视图时**），调用方 setVisible(false)，浮层关掉后 120ms 恢复。

import { snapshotKeyFor, snapshotViewportOf, type ArtifactViewport } from './board'
import { clampZoom } from './whiteboard'

// —— 阈值（计划 §3.1.4 / §4.4.3 / §4.5.3 / §3.1.5）——

/**
 * live 的显示比例区间：`s = frame.w × k / viewport.w`（含端点）。
 *
 * 取 0.85/1.15 的理由（§3.1.4）：低于 0.85 时 CSS px 与屏幕像素的比例失真已经肉眼可见
 * （1px 边框变成半像素），高于 1.15 文字先糊；这个区间还能容纳「100% ± 一次滚轮档位
 * （≈10%）」的手感，用户轻轻一滚不会掉出 live。区间是 §4.4.3 的**保底**取值：缩放原语
 * spike（S1）若证明等比缩放可用，放宽上限也是改这两个常量，不是改判定结构。
 */
export const LIVE_SCALE_MIN = 0.85
export const LIVE_SCALE_MAX = 1.15

/**
 * 节点小于这个边长（屏幕 px，**宽高各自**）就只画标题条与角标，连快照都不请求
 * （§3.1.4 的 placeholder）。
 *
 * 为什么是"各自 ≥120"而不是"面积 ≥14400"：1000×100 的细条乘积远超 14400，但它在屏幕上
 * 既点不准也读不出内容 —— 按面积判会把最该省掉的请求发出去。
 */
export const MIN_LIVE_NODE_SIDE = 120

/** 快照 dpr 的三档（§4.5.3：**不做连续 DPR**，1.37 这种只会让缓存爆炸）。 */
export const SNAPSHOT_DPRS = [1, 2, 3] as const
export type SnapshotDpr = (typeof SNAPSHOT_DPRS)[number]

/** `s < 0.35` → dpr=1（缩略图，省内存）。 */
export const DPR_LOW_SCALE_MAX = 0.35
/** `0.35 ≤ s < 1.2` → dpr=2；`s ≥ 1.2` → dpr=3（§4.5.3）。 */
export const DPR_MID_SCALE_MAX = 1.2

/**
 * 热切换的宽限（§3.1.5 第 1 条：点中另一个节点后**120ms 内**把 hot live 切过去）。
 *
 * 名字保持计划正文的写法（camelCase），便于与 §3.1.5 / §4.5.2 的「120ms」对照 grep。
 * 它与下面的 `selectionMovementThresholdPx` 一起构成本层唯一两个"时间/距离"契约；
 * 别的常量都是比例/尺寸。
 */
export const hotSwitchDelayMs = 120

/** 按下到抬起移动**小于**它才算"点选"，否则按画布拖动处理（§3.1.5 第 4 条）。 */
export const selectionMovementThresholdPx = 4

/**
 * 浮层关掉后多久恢复 live 视图（§4.5.2）。与热切换的 120ms 数值相同但**是两件事**：
 * 那个是"用户换目标"的宽限，这个是"遮挡消失"的宽限，改一个不该带走另一个。
 */
export const occluderRestoreDelayMs = 120

// —— 几何 ——

export interface RenderSize {
  w: number
  h: number
}

/** 屏幕坐标系（画布视口的 CSS px）里的矩形；与 getBoundingClientRect 同坐标系。 */
export interface RenderRect {
  x: number
  y: number
  w: number
  h: number
}

function num(v: unknown): number {
  const n = Number(v)
  return Number.isFinite(n) ? n : NaN
}

function rectIsMeasurable(r: RenderRect | null | undefined): r is RenderRect {
  return !!r
    && Number.isFinite(r.x) && Number.isFinite(r.y)
    && Number.isFinite(r.w) && Number.isFinite(r.h)
    && r.w > 0 && r.h > 0
}

/**
 * 显示比例：`frame.w × canvasK / viewport.w`。**宽度规则**，不是高度规则。
 *
 * 为什么按宽（计划 §3.1.4 的表格用的就是它）：
 *   · 用户在意的是"这个页面在这一档缩放下文字还清不清楚"，而排版保真度由**宽度**决定
 *     （viewport.w 就是页面的排版宽度：手机 393 / 桌面 1440）；
 *   · 画布展示的是**整页**图，高度是 `documentHeight`（每个产物、每次发布都不同），
 *     高度规则 `frame.h × k / documentHeight` 会让同一个 node 的 s 随内容长度漂移；
 *   · frame 与整页图比例不同时只 letterbox（I13）。若用高度规则，用户只把 frame 拉高
 *     （宽不变、排版没变）就会把节点踢出/拉进 live —— 这是纯粹的手柄抖动，不是缩放意图。
 * 两条规则在「frame 宽高比 == 页面宽高比」时数值相同，此时测试里可以互相校验。
 *
 * 非法输入（缺 viewport / k≤0 / NaN）返回 0 = 不在任何区间里 → 一律不进 live（fail closed）。
 */
export function displayScale(
  frame: Pick<RenderSize, 'w'> | null | undefined,
  canvasK: number,
  viewport: Pick<ArtifactViewport, 'w'> | null | undefined,
): number {
  const fw = num(frame?.w)
  const k = num(canvasK)
  const vw = num(viewport?.w)
  if (!Number.isFinite(fw) || !Number.isFinite(k) || !Number.isFinite(vw)) return 0
  if (fw <= 0 || k <= 0 || vw <= 0) return 0
  return (fw * k) / vw
}

/** 显示比例是否落在 live 区间（含 0.85 / 1.15 两个端点）。 */
export function inLiveScaleBand(scale: number): boolean {
  const s = num(scale)
  return Number.isFinite(s) && s >= LIVE_SCALE_MIN && s <= LIVE_SCALE_MAX
}

/**
 * 该用哪一档快照 dpr（§4.5.3）：
 *   `s < 0.35` → 1（缩略图，避免解码大图）；`0.35 ≤ s < 1.2` → 2；`s ≥ 1.2` → 3。
 *
 * 「cap by plan」= 最多 3：§4.5.3 的表只有 1/2/3 三档（`393×852@2` = 786×1704 已经够）；
 * 非法/非正比例一律回 1（宁可糊一点，也不要在 s 算错时请求一张 3 倍整页图）。
 *
 * 注意：dpr **在 RenderKey 里**，所以跨档 = 换缓存条目、旧图留着（§4.3.4）。P0-C1 为了
 * 内存把整页图钉在 1x；接线时是否启用 2/3 档是 coordinator 的显式选择，不是本函数的事。
 */
export function chooseSnapshotDpr(scale: number): SnapshotDpr {
  const s = num(scale)
  if (!Number.isFinite(s) || s <= 0) return 1
  if (s < DPR_LOW_SCALE_MAX) return 1
  if (s < DPR_MID_SCALE_MAX) return 2
  return 3
}

/**
 * 两个矩形是否相交（**半边开区间**：贴着边不算相交）。
 *
 * 用严格不等号是有意的：浮层贴着节点的边（x 方向恰好 = 节点右缘）时，像素上没有重叠，
 * 把这种情况判成遮挡会让"把面板拖到紧贴节点"永远恢复不了 live。非法矩形一律 false
 * ——这是纯几何谓词，而"量不出来就隐藏"是 shouldHideLive 的**策略**，不在这里。
 */
export function rectsIntersect(a: RenderRect | null | undefined, b: RenderRect | null | undefined): boolean {
  if (!rectIsMeasurable(a) || !rectIsMeasurable(b)) return false
  return a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h
}

/**
 * 这些浮层里有没有一个该把 live 视图**隐藏**掉（I8）。
 *
 * 三条口径（都不是"缩小/移动"，I8 明确禁止那两种）：
 *   1. **任一**相交即隐藏 —— 不是取最大那个、不是算遮挡比；原生视图是独立窗口，
 *      DOM 盖不住它，只压住一角也会露出错位的页面（用户会以为是渲染坏了）。
 *   2. 浮层开着但**矩形量不出来**（`null` / 非有限数）：按遮挡处理。这是唯一能失败的
 *      方向 —— 猜"没遮挡"的代价是原生视图浮在模态框上面抢点击，而且用户没法自救。
 *   3. 量出来是**零面积**（w/h ≤ 0）：不算遮挡。这是一个**确定的事实**，不是"不知道"；
 *      把它当成遮挡会让"面板刚打开还没布局"的那一帧永远卡住恢复（§4.5.2 的 120ms 恢复）。
 * z-order 不建模：浮层按定义都在节点之上，节点之间的层级由画布自己管。
 */
export function shouldHideLive(
  rect: RenderRect | null | undefined,
  overlays: readonly (RenderRect | null | undefined)[] | null | undefined,
): boolean {
  if (!overlays || overlays.length === 0) return false
  // 没有可隐藏的矩形（节点还没量出来/尺寸为 0）：隐藏一个不存在的东西没有意义。
  if (!rectIsMeasurable(rect)) return false
  for (const o of overlays) {
    if (!o) return true
    if (!Number.isFinite(o.x) || !Number.isFinite(o.y) || !Number.isFinite(o.w) || !Number.isFinite(o.h)) return true
    if (o.w <= 0 || o.h <= 0) continue
    if (rectsIntersect(rect, o)) return true
  }
  return false
}

export interface RenderGeometryInput {
  frame: RenderSize
  /** 画布缩放 k（世界 → 屏幕）。 */
  canvasK: number
  /** 设计视口（页面按多宽排版）；缺省时按无效处理（显示比例 0）。 */
  viewport: Pick<ArtifactViewport, 'w' | 'h'> | null | undefined
  /** 节点左上角在屏幕坐标系里的位置；缺省 (0,0)。遮挡判定必须给真实的。 */
  origin?: { x: number; y: number } | null
}

export interface RenderGeometry {
  displayScale: number
  snapshotDpr: SnapshotDpr
  /** 节点在屏幕上的矩形（worldToScreen 的结果，不是 getBoundingClientRect 的实时读数）。 */
  screenRect: RenderRect
  /** 宽或高（屏幕 px）小于 MIN_LIVE_NODE_SIDE。 */
  tooSmall: boolean
}

/** 几何只有一个出口：显示比例、dpr、屏幕矩形、是否太小 —— 别在调用点各算一遍。 */
export function renderGeometryOf(input: RenderGeometryInput): RenderGeometry {
  const scale = displayScale(input.frame, input.canvasK, input.viewport)
  const k = num(input.canvasK)
  const fw = num(input.frame?.w)
  const fh = num(input.frame?.h)
  // 屏幕尺寸只由 frame × k 决定；任何一项非法就归 0（= 太小 → placeholder），
  // 不让 NaN 流进矩形比较里（NaN 的每一次比较都是 false，遮挡判定会静默变成"没遮挡"）。
  const w = Number.isFinite(k) && k > 0 && Number.isFinite(fw) ? Math.max(0, fw * k) : 0
  const h = Number.isFinite(k) && k > 0 && Number.isFinite(fh) ? Math.max(0, fh * k) : 0
  const x = num(input.origin?.x)
  const y = num(input.origin?.y)
  return {
    displayScale: scale,
    snapshotDpr: chooseSnapshotDpr(scale),
    screenRect: { x: Number.isFinite(x) ? x : 0, y: Number.isFinite(y) ? y : 0, w, h },
    tooSmall: !(w >= MIN_LIVE_NODE_SIDE && h >= MIN_LIVE_NODE_SIDE),
  }
}

// —— 渲染键 ——

/** 稳定渲染键（= board.snapshotKeyFor 的输出）；空串 = 不可缓存/不可请求。 */
export type RenderKey = string

export interface RenderKeyParts {
  artifactId: string
  /** **解析后**的版本（follow latest 由调用方先解析）；≤0 = 还没解析出来。 */
  version: number
  entry: string
  viewport: ArtifactViewport | null | undefined
  scheme: 'light' | 'dark'
}

/**
 * 渲染键：artifact / 解析后版本 / 入口 / 视口（含 dpr/capture/scrollY）/ 配色。
 *
 * 直接复用 `board.snapshotKeyFor`（I5 的唯一实现处），**不复制**一份键格式：
 *   · frame **不进键** —— 改节点大小只改 CSS 显示，不重截（I5）；
 *   · viewport 进键 —— 换设备预设 / `⌥` 拖拽改设计宽度必须重截（I5）；
 *   · 版本必须是 effective（0 = follow latest → 键为空串，不发请求），否则所有跟随最新
 *     的节点会共用一个 `v0` 槽位（I3）。
 */
export function renderKeyOf(parts: RenderKeyParts | null | undefined): RenderKey {
  if (!parts) return ''
  return snapshotKeyFor(parts)
}

/** 快照请求用的视口：先过 snapshotViewportOf 的"整页"规则，再把 dpr 换成显示档位。 */
export function snapshotViewportForScale(
  viewport: ArtifactViewport,
  scale: number,
): ArtifactViewport {
  // 这里的 dpr 来自**画布显示比例**，不是文档里存的"视口截图 2x"。所以顺序是：
  // 先用 board 的整页规则（capture 一律 full、视口截图回 1x），再按档位覆盖 dpr。
  return { ...snapshotViewportOf(viewport), dpr: chooseSnapshotDpr(scale) }
}

/**
 * ⌘0 / 点 badge 的"回到 100%"：把画布 k 调到让 `s = 1`（即 `k = viewport.w / frame.w`）。
 *
 * **这是独立命令，不是决策的副作用**（§3.1.4 badge 点击、§3.1.5 第 2 条双击）。把它放在
 * 这里是为了让"决策层永远不改用户的缩放"这句话有一个可被 grep 到的落点：decideRender
 * 的返回里没有任何 k / viewport 字段。clampZoom 复用白板的 0.1–4 限制。
 */
export function zoomToFitScale(
  frame: Pick<RenderSize, 'w'> | null | undefined,
  viewport: Pick<ArtifactViewport, 'w'> | null | undefined,
): number {
  const fw = num(frame?.w)
  const vw = num(viewport?.w)
  if (!Number.isFinite(fw) || !Number.isFinite(vw) || fw <= 0 || vw <= 0) return 1
  return clampZoom(vw / fw)
}

// —— 会话状态机（§4.3.3）——

/**
 * 9 态。与 §4.3.3 的图逐条对应；**没有** placeholder 态：
 * 「太小」不是一个生命周期，它是 `idle` 的一种显示结论（见 decideRender）。多一个状态
 * 只会让"谁负责释放快照"多一处需要记得写的地方。
 */
export type RenderState =
  | 'idle'        // 不在视口 / 尺寸不够 / 尚未测量：没有任何请求在途
  | 'measuring'   // 在视口且尺寸够，正在组 key（解析版本）
  | 'capturing'   // key 已定，正在取快照（缓存命中或截图）
  | 'ready'       // 有快照，可以显示；等被选中/档位合适才挂视图
  | 'mounting'    // 已请求挂原生视图，DOC_COMMITTED 之前
  | 'live'        // 视图已提交且可见
  | 'degraded'    // 想 live 但此刻不行（遮挡/未决浮层/版本未解析/挂载失败）
  | 'crashed'     // 视图进程没了（PROCESS_GONE），等重载
  | 'closed'      // 会话已释放（关板/删节点），终态

export type RenderMode =
  /** 显示缓存快照（可能带"◍ 快照 · 放大到 100% 可交互"角标）。 */
  | 'snapshot'
  /** 快照在下面，原生视图正在创建/加载（或「该挂了」：ready 收到 MOUNT 的时机，I15）。 */
  | 'mounting'
  /** 原生视图可见、可交互。 */
  | 'live'
  /** 想 live 但此刻不可用/不健康：仍显示快照 + 明确角标（I11）。 */
  | 'degraded'
  /** 只画标题条与角标，不请求快照（节点太小）。 */
  | 'placeholder'

/**
 * 结论原因。每个值都要能在 UI 上落成一句文案或一个角标（I11）：
 * 静默降级 = 用户不知道"为什么点不动"。
 */
export type RenderReason =
  | 'live'
  | 'mounting'
  | 'not-target'          // 不是当前 live 目标：快照是对的，不是降级
  | 'scale-out'           // 显示比例出 [0.85,1.15]：快照 + 「放大到 100% 可交互」
  | 'viewport-unknown'    // 算不出显示比例（viewport 缺失）：按快照处理，不挂视图
  | 'snapshot-pending'    // 条件够了但快照还没好：等图，先别挂视图（I15）
  | 'session-closed'      // 会话已释放：只剩快照
  | 'stale-key'           // 会话挂的是旧 key（版本/视口换了）：必须先重挂，不能报 live
  | 'node-too-small'      // placeholder
  | 'version-unresolved'  // follow latest 还没解析出版本（I3）
  | 'occluded'            // 浮层压住（I8）：隐藏视图，不缩小不移动
  | 'pending-overlay'     // 有量不出矩形的未决浮层/手势，按遮挡处理
  | 'mount-failed'        // 视图创建/加载失败
  | 'capture-failed'      // 快照取不到（超时/空图/超大）
  | 'process-gone'        // 渲染进程消失（崩溃）

export interface RenderSession {
  state: RenderState
  /**
   * 挂载生命周期世代：MOUNT / RETRY / KEY_CHANGED / 释放 / 关闭 都会推进。
   * 异步回包必须带着**它出发时**的 epoch；对不上就不是这一轮的结果（见 isStaleEpoch）。
   */
  epoch: number
  /** 进入当前状态的时刻（毫秒）。纯函数不读时钟：由调用方在 step 时传入。 */
  since?: number
  /** degraded / crashed 的成因（决定徽标文案与"能不能自动恢复"）。 */
  reason?: RenderReason
  /** 失败的机器可读原因（I11：进 degraded/crashed 必须有 code）。遮挡不带 error。 */
  error?: { code: string; message?: string }
  /** 当前渲染键；与 decideRender 算出的键不同 = 视图挂的是旧版本/旧视口。 */
  key?: RenderKey
}

export interface RenderEventBase {
  /** 产生该事件的那一轮挂载；与 session.epoch 不同 = 迟到回包，必须丢弃。 */
  epoch?: number
  /** 顺带把新 key 记进会话（KEY_CHANGED / MEASURED / MOUNT 常用）。 */
  key?: RenderKey
}

export type RenderEvent = RenderEventBase & (
  // —— 进入测量与取图 ——
  | { type: 'MEASURE' }          // 进入视口且尺寸够
  | { type: 'MEASURED' }         // key 定稿（版本已解析）
  | { type: 'UNRESOLVED' }       // 版本解析失败（follow latest 拿不到）
  | { type: 'CAPTURED' }         // 命中缓存 / 写入新图
  | { type: 'CAPTURE_FAILED'; code?: string; message?: string }
  | { type: 'KEY_CHANGED' }      // 版本 / 视口 / 配色变了 → 重新取图
  // —— live 挂载 ——
  | { type: 'MOUNT' }            // 满足 live 条件，开始建/换视图
  | { type: 'DOC_COMMITTED' }    // 视图首帧提交
  | { type: 'MOUNT_FAILED'; code?: string; message?: string }
  | { type: 'PROCESS_GONE'; code?: string; message?: string }
  // —— 仲裁与释放 ——
  | { type: 'SCALE_OUT' }        // 显示比例出区间 / 不再满足 live 条件
  | { type: 'OCCLUDED' }         // 浮层压上来
  | { type: 'UNOCCLUDED' }       // 浮层收走（120ms 后可恢复）
  | { type: 'DESELECT' }         // 不再是被选中的 live 目标
  | { type: 'TOO_SMALL' }        // 缩小到 120×120 以下
  | { type: 'LEAVE_VIEWPORT' }   // 离开可视区
  | { type: 'RETRY' }            // 用户点重试 / coordinator 决定重来
  | { type: 'CLOSE' }            // 关板 / 删节点：释放一切
)

/**
 * 转移表（§4.3.3 的图 + 本文档列出的补齐）。
 *
 * 读法：`表[当前状态][事件] = 下一状态`；**自环**（A→A）表示"这个状态下收到该事件是
 * 合法但无动作"，不是错误（例如 ready 收到 OCCLUDED：快照本来就盖得住，不该记 warn）。
 * 缺失 = 这个状态不接受这个事件，调用方应记一条日志而不是抛错（与 liveView 一致）。
 *
 * —— 与 §4.3.3 的图的差异（逐条说明，改一条要改这里的理由）——
 *   ① 图上 `stale_wait` / `failed` 两个态并入 `degraded`：它们是"同一个结论的不同成因"，
 *      而任务要求的是 9 态；拆开会让每条失败边都要写两遍，且 Decide 还得再合并回来。
 *      成因放 `session.reason` + `error.code`（I11 要求的机器可读原因）。
 *   ② `mounting --MOUNT_FAILED--> degraded`（图上画的是 `→ ready`）：ready 是"有图、正常"
 *      的无角标态，挂载失败必须有可见角标与错误码（I11），而且要能 `RETRY`。图上的
 *      "失败/超时 → 回快照"这一**意图**由 `SCALE_OUT / DESELECT / KEY_CHANGED → ready` 覆盖。
 *   ③ `mounting` 的 `SCALE_OUT / DESELECT / LEAVE_VIEWPORT → ready`：图上只画了 live→ready。
 *      挂载中也要能退出，否则用户一缩画布就永远停在"打开中"。
 *   ④ `mounting --KEY_CHANGED--> ready`：挂载途中版本被 rebase / 换了设备预设 —— 这一次
 *      挂载的目标已经不对了，丢掉重来，不要拿新 key 去提交旧视图。
 *   ⑤ `degraded --UNOCCLUDED--> live`（§4.5.2 浮层关掉 120ms 后原地恢复）与
 *      `degraded --RETRY--> measuring`（降级阶梯可以从任何一段重来）；只有 crashed 才是
 *      §4.3.3 的 `--RETRY--> mounting`（视图还在池里，换 URL 即可，省一次冷启动）。
 *   ⑥ `TOO_SMALL / LEAVE_VIEWPORT → idle`：节点离开可视区或小到 120×120 以下时必须释放
 *      捕获与视图（§4.3.2 的预算表），不能只靠"看不见就不管"。
 *   ⑦ `closed` 是终态（I12：关板/删节点释放一切）；重建请开一个新会话。
 *
 * `degraded + UNOCCLUDED → live` 只对"遮挡型降级"成立，成因守卫在 stepRenderSession 里；
 * 直接调 nextRenderState 拿到的是**表**的结论（用于钉矩阵），不是最终结论。
 * "预算允许"这一条（§4.3.2：同时只有 1 个 live）不在这里：它由 target/I1 在 coordinator
 * 一层收口（liveConflicts 提供判定式）。
 */
const TRANSITIONS: Record<RenderState, Partial<Record<RenderEvent['type'], RenderState>>> = {
  idle: {
    MEASURE: 'measuring',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle',
    CLOSE: 'closed',
  },
  measuring: {
    MEASURED: 'capturing',
    CAPTURED: 'ready',
    UNRESOLVED: 'degraded',
    KEY_CHANGED: 'measuring',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle',
    CLOSE: 'closed',
  },
  capturing: {
    CAPTURED: 'ready',
    CAPTURE_FAILED: 'degraded',
    UNRESOLVED: 'degraded',
    KEY_CHANGED: 'capturing',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle',
    CLOSE: 'closed',
  },
  ready: {
    MOUNT: 'mounting',
    KEY_CHANGED: 'capturing',
    SCALE_OUT: 'ready',
    DESELECT: 'ready',
    OCCLUDED: 'ready',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle',
    CLOSE: 'closed',
  },
  mounting: {
    DOC_COMMITTED: 'live',
    MOUNT_FAILED: 'degraded',
    PROCESS_GONE: 'crashed',
    SCALE_OUT: 'ready',
    DESELECT: 'ready',
    OCCLUDED: 'degraded',
    KEY_CHANGED: 'ready',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'ready',
    CLOSE: 'closed',
  },
  live: {
    SCALE_OUT: 'ready',
    DESELECT: 'ready',
    OCCLUDED: 'degraded',
    UNOCCLUDED: 'live',
    MOUNT_FAILED: 'degraded',
    PROCESS_GONE: 'crashed',
    KEY_CHANGED: 'capturing',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'ready',
    CLOSE: 'closed',
  },
  degraded: {
    UNOCCLUDED: 'live',
    RETRY: 'measuring',
    DESELECT: 'ready',
    CAPTURED: 'ready',
    KEY_CHANGED: 'capturing',
    PROCESS_GONE: 'crashed',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle',
    CLOSE: 'closed',
  },
  crashed: {
    RETRY: 'mounting',
    PROCESS_GONE: 'crashed',
    DESELECT: 'ready',
    TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle',
    CLOSE: 'closed',
  },
  closed: {},
}

/**
 * 会推进 epoch 的事件：它们**作废**之前那一轮的一切在途结果。
 *
 * 分界线是"原生视图的身份有没有变"：
 *   · MOUNT / RETRY —— 新建一轮挂载；
 *   · KEY_CHANGED —— 换的是另一张图/另一个视口，旧捕获的图不能落到新键上；
 *   · SCALE_OUT / DESELECT / LEAVE_VIEWPORT / TOO_SMALL —— 视图被**释放**，之前发出的
 *     DOC_COMMITTED 晚到时不能再把会话点亮（否则会出现"已经回快照了但徽标又亮 LIVE"）；
 *   · PROCESS_GONE —— 崩溃后旧视图的任何回包都属于上一世；
 *   · CLOSE —— 终态，之后一律丢弃。
 * 反之 MEASURE/MEASURED/CAPTURED/CAPTURE_FAILED/UNRESOLVED/OCCLUDED/UNOCCLUDED/
 * DOC_COMMITTED/MOUNT_FAILED 都属于**当前**这一轮，不推进（推进了会把正在等的结果一起作废）。
 */
const EPOCH_BUMPING: ReadonlySet<RenderEvent['type']> = new Set<RenderEvent['type']>([
  'MOUNT', 'RETRY', 'KEY_CHANGED', 'SCALE_OUT', 'DESELECT', 'LEAVE_VIEWPORT', 'TOO_SMALL', 'PROCESS_GONE', 'CLOSE',
])

/** 新会话：epoch 从 1 起（0/undefined 永远不是一个合法世代，避免"没带 epoch"被当成匹配）。 */
export function initialRenderSession(): RenderSession {
  return { state: 'idle', epoch: 1 }
}

/** 纯转移：只查表，**不做** epoch 校验与成因守卫。落地请用 stepRenderSession。 */
export function nextRenderState(cur: RenderState, ev: RenderEvent): RenderState | null {
  const row = TRANSITIONS[cur]
  if (!row) return null
  return row[ev.type] ?? null
}

/** 这个事件在当前会话上算不算迟到回包（epoch 对不上）。没带 epoch 的同步事件不算。 */
export function isStaleEpoch(session: RenderSession | null | undefined, epoch: number | null | undefined): boolean {
  if (!session) return true
  const e = Number(epoch)
  if (epoch === null || epoch === undefined || !Number.isFinite(e)) return false
  return Math.floor(e) !== session.epoch
}

export type RenderStep =
  /** 合法且已落地。 */
  | { status: 'applied'; session: RenderSession; from: RenderState }
  /** epoch 对不上：**结果必须丢弃**，会话一个字节都不动。 */
  | { status: 'stale'; session: RenderSession }
  /** 该状态不接受这个事件（含 degraded 的成因不符）。保持原样，调用方记日志。 */
  | { status: 'ignored'; session: RenderSession }

/** 哪些降级是"瞬时"的（视图保活、只隐藏；恢复走 UNOCCLUDED）。 */
function isTransientDegrade(reason: RenderReason | undefined): boolean {
  return reason === 'occluded' || reason === 'pending-overlay'
}

/**
 * 落地一次事件（epoch 校验 + 成因守卫 + reason/error 收口）。
 *
 * `at` 是"现在"（毫秒），只在状态真的变了时写进 since；不传就沿用旧值 —— 纯函数不读时钟，
 * 否则测试只能对着真实时间断言（liveView 里 shouldSleep 就是这么留出注入点的）。
 */
export function stepRenderSession(cur: RenderSession, ev: RenderEvent, at?: number): RenderStep {
  if (isStaleEpoch(cur, ev.epoch)) return { status: 'stale', session: cur }
  const next = nextRenderState(cur.state, ev)
  if (!next) return { status: 'ignored', session: cur }
  // 成因守卫：只有"遮挡型降级"能靠 UNOCCLUDED 直接回到 live。
  // 挂载失败/版本未解析的会话收到 UNOCCLUDED 必须无动作 —— 否则一次浮层开合就会把
  // 一个从没挂成功过的节点标成 LIVE（§4.3.2 的阶梯只能从上往下走，不能凭空往上跳）。
  if (cur.state === 'degraded' && ev.type === 'UNOCCLUDED' && !isTransientDegrade(cur.reason)) {
    return { status: 'ignored', session: cur }
  }

  const keyChanged = typeof ev.key === 'string' && ev.key !== '' && ev.key !== cur.key
  const session: RenderSession = { state: next, epoch: cur.epoch }
  // 推进 epoch 的两种情形：① 换了生命周期/释放了视图（见 EPOCH_BUMPING）；② KEY_CHANGED
  // 且 key 真的变了 —— 后者常是自环（measuring→measuring、capturing→capturing），但它必须
  // 作废在途的那次捕获，否则旧图会落到新键上（I3/I5）。其他自环（ready 收 SCALE_OUT）
  // 不推进：平移缩放每帧都会发一次，推进会让 epoch 变成噪声。
  if ((next !== cur.state && EPOCH_BUMPING.has(ev.type)) || (ev.type === 'KEY_CHANGED' && keyChanged)) {
    session.epoch = cur.epoch + 1
  }
  if (cur.since !== undefined) session.since = cur.since
  const now = Number(at)
  if (next !== cur.state && Number.isFinite(now)) session.since = now
  const key = typeof ev.key === 'string' && ev.key ? ev.key : cur.key
  if (key) session.key = key

  // reason / error：进 degraded/crashed 必须写清成因；离开时清掉（不留陈旧错误）。
  switch (ev.type) {
    case 'UNRESOLVED':
      session.reason = 'version-unresolved'
      session.error = { code: 'VERSION_UNRESOLVED' }
      break
    case 'CAPTURE_FAILED':
      session.reason = 'capture-failed'
      session.error = {
        code: codeOf(ev.code, 'CAPTURE_FAILED'),
        ...(ev.message ? { message: ev.message } : {}),
      }
      break
    case 'MOUNT_FAILED':
      session.reason = 'mount-failed'
      session.error = {
        code: codeOf(ev.code, 'MOUNT_FAILED'),
        ...(ev.message ? { message: ev.message } : {}),
      }
      break
    case 'PROCESS_GONE':
      session.reason = 'process-gone'
      session.error = {
        code: codeOf(ev.code, 'PROCESS_GONE'),
        ...(ev.message ? { message: ev.message } : {}),
      }
      break
    case 'OCCLUDED':
      // 遮挡不是失败：不写 error（否则 UI 会把它当"页面坏了"报出来）。
      session.reason = 'occluded'
      break
    case 'RETRY':
      // 重来的那一轮不再带着上一次的成因；失败会由新的事件重新写。
      break
    default:
      if (cur.state === next && (next === 'degraded' || next === 'crashed')) {
        if (cur.reason) session.reason = cur.reason
        if (cur.error) session.error = cur.error
      }
      break
  }
  // 到了 live 一律标 reason='live'（DOC_COMMITTED 与"遮挡恢复"两条路都走这里）。
  if (next === 'live') session.reason = 'live'
  return { status: 'applied', session, from: cur.state }
}

function codeOf(code: string | undefined, fallback: string): string {
  const c = String(code ?? '').trim()
  return c || fallback
}

// —— 决策（§3.1.4 / §4.3.2 的降级阶梯）——

export interface RenderDecisionInput {
  /** 该节点是不是板上**唯一**的 live 目标（谁被选中是 store 的事，本层只做判定）。 */
  target: boolean
  frame: RenderSize
  canvasK: number
  /** RenderKey 的原料：解析后版本 / 入口 / 视口 / 配色。 */
  key: RenderKeyParts
  /** 节点左上角在屏幕坐标系里的位置（遮挡判定要用真实值）。 */
  origin?: { x: number; y: number } | null
  /** 打开中的浮层矩形；`null` 元素 = 开着但还没量出来（保守按遮挡处理，I8）。 */
  occluders?: readonly (RenderRect | null)[] | null
  /** 没有矩形可登记的未决浮层/手势（框选进行中、窗口失焦）：一律按遮挡处理。 */
  pendingOverlay?: boolean
  session?: RenderSession | null
}

export interface RenderDecision {
  mode: RenderMode
  reason: RenderReason
  /** 会话状态（没有会话时是 'idle'）。 */
  state: RenderState
  key: RenderKey
  displayScale: number
  snapshotDpr: SnapshotDpr
  /** 原生视图此刻应当**可见**（= mode === 'live'）。 */
  liveVisible: boolean
  /**
   * 原生视图应当**存在**（可见或暂时隐藏）。
   *
   * 「要 live」（live / mounting，含还没挂上的 ready）→ true；遮挡 / 未决浮层 / stale-key
   * 且**已经**有视图 → true —— 这类降级要的是"先藏起来/原地重载"，不是销毁重建：
   * 关掉浮层 120ms 内原地恢复，销毁的代价是白屏一次（I8 / I15）。
   * 还没挂就被挡住 → false：不该为了隐藏它先去建一个渲染进程。非目标节点一律 false
   *（同一块板最多一个视图，I1）。
   */
  liveAlive: boolean
}

/** live 资格：与 §3.1.4 的"节点状态"表一一对应（target 不在这里，它是选择语义）。 */
export interface LiveEligibility {
  ok: boolean
  /** ok=false 时是**第一个**不满足的条件；ok=true 时是 'live'。 */
  reason: RenderReason
  displayScale: number
  snapshotDpr: SnapshotDpr
  tooSmall: boolean
  occluded: boolean
}

interface Evaluation extends LiveEligibility {
  key: RenderKey
  screenRect: RenderRect
}

const FAIL_MODES: Partial<Record<RenderReason, RenderMode>> = {
  'node-too-small': 'placeholder',
  'version-unresolved': 'degraded',
  'viewport-unknown': 'snapshot',
  'scale-out': 'snapshot',
  'pending-overlay': 'degraded',
  occluded: 'degraded',
}

/**
 * 判定次序（决定"多个条件同时不满足时报哪一个"）：
 * 尺寸 → 版本 → 视口 → 档位 → 未决浮层 → 遮挡。
 *
 * 理由：越靠前越"用户自己就能看懂并修好"（把节点拉大、等版本、把画布放大），遮挡是最
 * 容易自己消失的（关掉面板），所以放最后 —— 面板一关就该回到"档位不对"的提示，而不是
 * 一直说"被遮挡"。
 */
function evaluate(input: RenderDecisionInput): Evaluation {
  const geo = renderGeometryOf({
    frame: input.frame,
    canvasK: input.canvasK,
    viewport: input.key?.viewport ?? null,
    origin: input.origin,
  })
  const key = renderKeyOf(input.key)
  const base = {
    key,
    screenRect: geo.screenRect,
    displayScale: geo.displayScale,
    snapshotDpr: geo.snapshotDpr,
    tooSmall: geo.tooSmall,
  }
  if (geo.tooSmall) return { ...base, ok: false, reason: 'node-too-small', occluded: false }
  if (!(Number(input.key?.version) > 0)) {
    return { ...base, ok: false, reason: 'version-unresolved', occluded: false }
  }
  if (!(geo.displayScale > 0)) return { ...base, ok: false, reason: 'viewport-unknown', occluded: false }
  if (!inLiveScaleBand(geo.displayScale)) return { ...base, ok: false, reason: 'scale-out', occluded: false }
  if (input.pendingOverlay) return { ...base, ok: false, reason: 'pending-overlay', occluded: false }
  const occluded = shouldHideLive(geo.screenRect, input.occluders)
  if (occluded) return { ...base, ok: false, reason: 'occluded', occluded: true }
  return { ...base, ok: true, reason: 'live', occluded: false }
}

/** live 资格（不含 target / 不含会话状态）：coordinator 用它决定"该不该发起挂载"。 */
export function liveEligibilityOf(input: RenderDecisionInput): LiveEligibility {
  const { ok, reason, displayScale: scale, snapshotDpr, tooSmall, occluded } = evaluate(input)
  return { ok, reason, displayScale: scale, snapshotDpr, tooSmall, occluded }
}

/**
 * 这个节点这一帧该画什么。
 *
 * 六条 live 条件（§3.1.4，全部满足才是候选）：是 live 目标、`s ∈ [0.85,1.15]`、节点屏幕
 * 面积 ≥120×120、无遮挡、目标版本 >0、无未决浮层。任一不满足就落到 snapshot / placeholder
 * / degraded 三档之一（§4.3.2 的降级阶梯，不许发明新的）。
 *
 * 三条容易写错的口径：
 *   1. **会话状态是最后一道闸**：几何条件满足但快照还没到手时给 'snapshot'
 *      （reason='snapshot-pending'，先别挂，I15：视图底下必须先有图）；只有 ready 才是
 *      "现在该挂"（'mounting'）；会话是 crashed 时给 'degraded'（不能因为"条件都满足"
 *      就报 live —— 那会让徽标亮着而画面是白的）。这也保证 coordinator 只在转移表允许的
 *      时机发 MOUNT（idle 收 MOUNT 是非法的）。
 *   2. **不信任滞后的会话**：几何条件已经不满足时（缩出档位、被遮挡），即使会话还写着
 *      'live' 也只报 snapshot/degraded。事件顺序不该决定用户看到什么；随后 coordinator
 *      会用 SCALE_OUT / OCCLUDED 把会话拉回来。
 *   3. **不改缩放**：返回里没有任何 k / viewport 字段。⌘0 是 zoomToFitScale 这个独立命令。
 */
export function decideRender(input: RenderDecisionInput): RenderDecision {
  const ev = evaluate(input)
  const session = input.session ?? null
  const state: RenderState = session?.state ?? 'idle'
  const { mode, reason } = modeOf(input, ev, session, state)
  // 视图是否已经存在（或正在建）。只有"已经有一个视图"才谈得上"保活、只隐藏"：
  // 被浮层挡住时不该为了隐藏它而先去建一个 —— 建视图 = 一个渲染进程 + 一次页面加载。
  const holdsView = state === 'mounting' || state === 'live'
    || (state === 'degraded' && isTransientDegrade(session?.reason))
  // 这三种降级要的是"先把视图藏起来/换成新 URL"，不是"销毁重建"：
  // 遮挡与未决浮层是瞬时的（I8 / §4.5.2 的 120ms 恢复），stale-key 是换版本后的原地重载。
  const keepExisting = reason === 'occluded' || reason === 'pending-overlay' || reason === 'stale-key'
  return {
    state,
    key: ev.key,
    displayScale: ev.displayScale,
    snapshotDpr: ev.snapshotDpr,
    mode,
    reason,
    liveVisible: mode === 'live',
    // 「该有一个视图」：要 live（含还没挂上的）→ true；上面三种降级 → 沿用已有的那个；
    // 其余（失败/档位越界/非目标/太小）→ false，调用方该收就收（I12）。
    liveAlive: !input.target
      ? false
      : mode === 'live' || mode === 'mounting'
        ? true
        : mode === 'degraded' && keepExisting
          ? holdsView
          : false,
  }
}

/** 模式判定（不含 visible/alive 两个派生位）。 */
function modeOf(
  input: RenderDecisionInput,
  ev: Evaluation,
  session: RenderSession | null,
  state: RenderState,
): { mode: RenderMode; reason: RenderReason } {
  if (ev.tooSmall) return { mode: 'placeholder', reason: 'node-too-small' }
  if (!input.target) {
    // 非目标：快照就是正确答案，不是"降级"。它自己的快照失败由节点本地的角标负责
    //（ArtifactNodeView 已有），不该借用 live 的 degraded 通道。
    return { mode: 'snapshot', reason: 'not-target' }
  }
  if (!ev.ok) return { mode: FAIL_MODES[ev.reason] ?? 'snapshot', reason: ev.reason }
  // 会话挂的是另一个 key（版本被 rebase / 换设备预设）：不能报 live，先重挂。
  if (session?.key && ev.key && session.key !== ev.key) return { mode: 'degraded', reason: 'stale-key' }
  switch (state) {
    case 'live':
      return { mode: 'live', reason: 'live' }
    case 'mounting':
      return { mode: 'mounting', reason: 'mounting' }
    case 'crashed':
      return { mode: 'degraded', reason: 'process-gone' }
    case 'degraded':
      return { mode: 'degraded', reason: reasonOf(session) }
    case 'closed':
      return { mode: 'snapshot', reason: 'session-closed' }
    case 'ready':
      // 有快照了 + 条件满足 = **现在**该挂视图（coordinator 收到 MOUNT 的时机）。
      return { mode: 'mounting', reason: 'mounting' }
    default:
      // idle / measuring / capturing：条件够了，但快照还没好。挂视图要等它（I15：视图底下
      // 必须先有图，否则挂载那几百毫秒就是白卡片）。会话表也只允许 ready --MOUNT--> mounting，
      // 这里报 'mounting' 会让 coordinator 发一个必被忽略的 MOUNT。
      return { mode: 'snapshot', reason: 'snapshot-pending' }
  }
}

/** degraded 会话的原因回填：会话没记（老数据/手工构造）时按挂载失败算，绝不留在"加载中"。 */
function reasonOf(session: RenderSession | null): RenderReason {
  const r = session?.reason
  if (!r || r === 'live' || r === 'mounting') return 'mount-failed'
  return r
}

/**
 * I1 的判定式：一组节点的决策里最多一个 `mode === 'live'`。
 *
 * 返回**第二个及以后** live 的 nodeId（空数组 = 合规）。放在纯层是因为接线阶段最容易
 * 出错的地方是"切节点时新目标先亮了、旧目标还没收到 DESELECT"，而那种状态在 UI 上只
 * 表现为"两个页面都能点"，肉眼很难发现。
 */
export function liveConflicts(
  decisions: ReadonlyArray<{ nodeId: string; mode: RenderMode }>,
): string[] {
  const out: string[] = []
  let seen = 0
  for (const d of decisions) {
    if (d?.mode !== 'live') continue
    seen++
    if (seen > 1) out.push(String(d.nodeId))
  }
  return out
}

// —— 点击 / 热切换（§3.1.5 的 1~5 条）——

/** 按下到抬起的位移算不算"点选"（`< 4px` 才是；`≥ 4px` 按画布拖动处理）。 */
export function isSelectionTap(dx: number, dy: number): boolean {
  const x = num(dx)
  const y = num(dy)
  if (!Number.isFinite(x) || !Number.isFinite(y)) return false
  return Math.hypot(x, y) < selectionMovementThresholdPx
}

export interface TapIntentInput {
  /** pointerdown → pointerup 的位移（屏幕 px）。 */
  dx: number
  dy: number
  /** 这一刻该节点的决策（只用到"能不能切 live"）。 */
  decision: Pick<RenderDecision, 'mode' | 'reason' | 'liveAlive'>
  /** 是否双击（第二次点击）。 */
  doubleTap?: boolean
}

export interface TapIntent {
  /** 这次手势是不是"点选"（而不是拖动）。 */
  tap: boolean
  /** 选中该节点（tap 时恒为 true）。 */
  select: boolean
  /** 在 hotSwitchDelayMs 内把 hot live 切到该节点。 */
  hotSwitch: boolean
  /** 把画布缩放到 s=1 并热切换 —— **只**在双击且当前不可交互时为 true。 */
  zoomToFit: boolean
}

/**
 * 点一下这个节点会发生什么（§3.1.5 第 1/2/4 条）：
 *   · 位移 ≥4px → 交给画布拖动，什么都没发生；
 *   · 单击 + 现在能交互 → 选中 + 热切换（120ms 宽限由调用方的定时器执行）；
 *   · 单击 + 档位不对 → **只选中**，不许偷偷改用户的缩放（"放大到 100% 可交互"的提示
 *     由节点的角标给）；双击（或点提示）才 zoomToFit 并热切换。
 */
export function tapIntentOf(input: TapIntentInput): TapIntent {
  if (!isSelectionTap(input.dx, input.dy)) {
    return { tap: false, select: false, hotSwitch: false, zoomToFit: false }
  }
  const switchable = input.decision?.liveAlive === true
  if (input.doubleTap) {
    return { tap: true, select: true, hotSwitch: false, zoomToFit: !switchable }
  }
  return { tap: true, select: true, hotSwitch: switchable, zoomToFit: false }
}
