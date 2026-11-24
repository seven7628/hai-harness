// 节点状态轴（P0-F1；计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md §3.4.1–3.4.4）。
//
// 为什么**不是**一条线性状态机：17 个基态两两之间最多 272 条有向边，其中绝大多数非法
// （"生成中"不可能是"版本已回收"，"离线"不可能同时"正在发布"）。这里拆成三条基态轴
// 加一条装饰轴，合成由一条固定顺序的优先级链裁决：
//
//   render   empty | placeholder | loading | snapshot | live | stream
//   activity idle | generating | editing | publishing | complete
//   health   ok | stale | newer | version-gone | entry-missing | offline | read-only | error
//   social   none | hover | selected | focused（`multi` 是 selected 的**修饰位**，不是第 4 个装饰）
//
// 17 个基态 = render 6 + activity 4 + health 7；`idle` / `ok` 是轴默认值，不单独成态。
//
// 三条纪律（与 canvasLive / canvasDesign 同一条）：
//   ① 本文件**只做判定**：不读 store、不碰 DOM、不引 i18n —— 组件、样式与 e2e 共用这一份结论；
//   ② 轴值对不上一律 fail safe：降级到"卡片在、画面未知"的 `placeholder`，绝不抛错，
//      也绝不把未知当成 `snapshot`（那会让一张空卡片看起来"有图"）；
//   ③ `complete` 是瞬态叠加（§3.4.3）：只在"画面已就绪"的基态上把**展示态**换成它，
//      `base` 仍保留真实基态 —— 否则一次"已更新"的高亮会把真正的错误盖掉。

// —— 轴（§3.4.1，值集合就是契约；顺序与文档一致）——

export const RENDER_AXIS = ['empty', 'placeholder', 'loading', 'snapshot', 'live', 'stream'] as const
export const ACTIVITY_AXIS = ['idle', 'generating', 'editing', 'publishing', 'complete'] as const
export const HEALTH_AXIS = ['ok', 'stale', 'newer', 'version-gone', 'entry-missing', 'offline', 'read-only', 'error'] as const
export const SOCIAL_AXIS = ['none', 'hover', 'selected', 'focused', 'multi'] as const

export type RenderAxis = (typeof RENDER_AXIS)[number]
export type ActivityAxis = (typeof ACTIVITY_AXIS)[number]
export type HealthAxis = (typeof HEALTH_AXIS)[number]
export type SocialAxis = (typeof SOCIAL_AXIS)[number]

/** 三条装饰态（`multi` 不是第四条：它是 selected 的修饰位，见 `data-multi`）。 */
export const DECORATION_AXIS = ['selected', 'hover', 'focused'] as const
export type NodeDecoration = (typeof DECORATION_AXIS)[number] | 'none'

/**
 * 17 个可视觉化的基态（顺序 = §3.4.3 状态表的顺序）。
 *
 * 这是 `data-state` 的**闭集**：组件只许写这里的值，CSS 只为这里的值写规则，
 * e2e 用它做逐态截图。新增值必须先改这张表，否则 `resolveNodeState` 永远产不出来。
 */
export const BASE_STATES = [
  // render（6）
  'empty', 'placeholder', 'loading', 'snapshot', 'live', 'stream',
  // activity（4；idle 是默认值不算基态）
  'generating', 'editing', 'publishing', 'complete',
  // health（7；ok 是默认值不算基态）
  'stale', 'newer', 'version-gone', 'entry-missing', 'offline', 'read-only', 'error',
] as const
export type NodeBaseState = (typeof BASE_STATES)[number]

/** 契约常量：测试钉住这两个数（17 / 3），改动必须是显式的设计决定。 */
export const BASE_STATE_COUNT = 17
export const DECORATION_COUNT = 3

/** 优先级链（自上而下）—— 文档、测试与代码共用这一张表。 */
export const NODE_STATE_PRIORITY = [
  'error',
  'version-gone',
  'entry-missing',
  'offline',
  'generating',
  'editing',
  'publishing',
  'live',
  'stream',
  'stale',
  'newer',
  'read-only',
  'snapshot',
  'loading',
  'placeholder',
  'empty',
] as const satisfies readonly NodeBaseState[]

/**
 * 建议态只对"有画面 / 正等画面"的渲染态成立：`empty` 没有可建议的对象
 * （一张没有引用的空卡片谈不上"画面待更新"）。
 */
const ADVISORY_RENDER: ReadonlySet<RenderAxis> = new Set<RenderAxis>(['snapshot', 'loading', 'placeholder'])

/** `complete` 只叠加在"画面已就绪"的基态上；建议态与错误态都不许被它盖掉。 */
const COMPLETE_OVER_BASE: ReadonlySet<NodeBaseState> = new Set<NodeBaseState>(['snapshot', 'live', 'stream'])

/** `aria-busy` 的判据（§3.4.3 a11y 列）：正在取画面 / 正在生成 / 正在发布。 */
export const BUSY_STATES: ReadonlySet<NodeBaseState> = new Set<NodeBaseState>(['loading', 'generating', 'publishing'])

const RENDER_SET: ReadonlySet<string> = new Set<string>(RENDER_AXIS)
const ACTIVITY_SET: ReadonlySet<string> = new Set<string>(ACTIVITY_AXIS)
const HEALTH_SET: ReadonlySet<string> = new Set<string>(HEALTH_AXIS)
const SOCIAL_SET: ReadonlySet<string> = new Set<string>(SOCIAL_AXIS)

function normOf<T extends string>(allowed: ReadonlySet<string>, v: unknown, fallback: T): T {
  return typeof v === 'string' && allowed.has(v) ? (v as T) : fallback
}

/** fail safe 的默认渲染态：卡片在、画面未知（不是 snapshot —— 别声称有图）。 */
export const DEFAULT_RENDER_AXIS: RenderAxis = 'placeholder'

export interface NodeStateInput {
  render?: RenderAxis | string | null
  activity?: ActivityAxis | string | null
  health?: HealthAxis | string | null
  /** 装饰轴；`multi` 等价于"selected + 修饰位"。 */
  social?: SocialAxis | string | null
  /** `multi` 修饰位（组件传"这一节点在多选里"）。只在 selected/focused 时成立。 */
  multi?: boolean | null
}

export interface NodeState {
  /** 最终 `data-state`（BASE_STATES 之一）。 */
  state: NodeBaseState
  /** 忽略 `complete` 叠加后的真实基态（诊断 / 兜底样式 / 断言用）。 */
  base: NodeBaseState
  render: RenderAxis
  activity: ActivityAxis
  health: HealthAxis
  decoration: NodeDecoration
  multi: boolean
}

/**
 * 基态裁决：**按 NODE_STATE_PRIORITY 自上而下**，第一条命中的赢。
 *
 * 为什么 health 的拦截态排在最前而不是"最后兜底"：版本已回收 / 入口失效 / 离线时，
 * 卡片上的画面**不是**这条引用指向的东西 —— 这时"正在生成"或"LIVE"都是假象，
 * 先把"引用坏了"说清楚，用户才不会去点一个注定打不开的页面。
 */
function baseStateOf(render: RenderAxis, activity: ActivityAxis, health: HealthAxis): NodeBaseState {
  if (health === 'error') return 'error'
  if (health === 'version-gone') return 'version-gone'
  if (health === 'entry-missing') return 'entry-missing'
  if (health === 'offline') return 'offline'
  if (activity === 'generating') return 'generating'
  if (activity === 'editing') return 'editing'
  if (activity === 'publishing') return 'publishing'
  // live 压过建议态：用户正看着真实页面，`stale` 只是"这张图待刷新"，不该把 LIVE 盖掉；
  // 它仍然留在 `data-health` 上，角标照旧能显示。
  if (render === 'live') return 'live'
  if (render === 'stream') return 'stream'
  const advisory = ADVISORY_RENDER.has(render)
  if (advisory && health === 'stale') return 'stale'
  if (advisory && health === 'newer') return 'newer'
  if (advisory && health === 'read-only') return 'read-only'
  if (render === 'snapshot') return 'snapshot'
  if (render === 'loading') return 'loading'
  if (render === 'empty') return 'empty'
  return 'placeholder'
}

/** 装饰轴：focused > selected > hover；`multi` 只修饰"选中"（含聚焦中的多选）。 */
function decorationOf(social: SocialAxis, multi: boolean | null | undefined): { decoration: NodeDecoration; multi: boolean } {
  if (social === 'focused') return { decoration: 'focused', multi: multi === true }
  if (social === 'selected' || social === 'multi') return { decoration: 'selected', multi: multi === true || social === 'multi' }
  if (social === 'hover') return { decoration: 'hover', multi: false }
  return { decoration: 'none', multi: false }
}

/**
 * 纯合成：轴 → 基态。未知轴值一律 fail safe（render→placeholder、activity→idle、
 * health→ok、social→none），绝不抛错 —— 渲染层不该因为一条脏数据整块白屏。
 */
export function resolveNodeState(input?: NodeStateInput | null): NodeState {
  const render = normOf<RenderAxis>(RENDER_SET, input?.render, DEFAULT_RENDER_AXIS)
  const activity = normOf<ActivityAxis>(ACTIVITY_SET, input?.activity, 'idle')
  const health = normOf<HealthAxis>(HEALTH_SET, input?.health, 'ok')
  const social = normOf<SocialAxis>(SOCIAL_SET, input?.social, 'none')
  const base = baseStateOf(render, activity, health)
  const state: NodeBaseState = activity === 'complete' && COMPLETE_OVER_BASE.has(base) ? 'complete' : base
  const { decoration, multi } = decorationOf(social, input?.multi)
  return { state, base, render, activity, health, decoration, multi }
}

/**
 * `data-state` 的取值（= `resolveNodeState(...).state` 的简写）。
 *
 * 单独导出是为了让 e2e / 样式清单不必构造整个 NodeState；它和组件写进 DOM 的值
 * 是同一个函数算出来的，不会出现"测试里的表"和"页面上的值"两套。
 */
export function dataState(input?: NodeStateInput | null): NodeBaseState {
  return resolveNodeState(input).state
}

// —— data-* 契约（§3.4.4；任务口径：装饰合并成 data-decoration + data-multi）——

export interface NodeStateAttributes {
  'data-state': NodeBaseState
  /** 原始渲染轴（诊断 / CSS 兜底；`data-state` 被建议态占走时仍能知道画面是什么）。 */
  'data-render-mode': RenderAxis
  'data-activity': ActivityAxis
  'data-health': HealthAxis
  'data-decoration'?: NodeDecoration
  'data-multi'?: '1'
}

/**
 * 组件直接把返回值展开到根节点上：**只有这一处**拼属性名，e2e/样式/测试不会各写一份。
 *
 * 为什么把 §3.4.4 的 `data-selected/hover/focused` 三个 0/1 合并成 `data-decoration`：
 * 三者互斥（一个卡片同一时刻只有一个装饰），三份布尔必然有两个是噪音，且总有人漏更新。
 */
export function nodeStateAttributes(s: NodeState): NodeStateAttributes {
  return {
    'data-state': s.state,
    'data-render-mode': s.render,
    'data-activity': s.activity,
    'data-health': s.health,
    ...(s.decoration === 'none' ? {} : { 'data-decoration': s.decoration }),
    ...(s.multi ? { 'data-multi': '1' as const } : {}),
  }
}

/** `aria-busy`：正在取画面/生成/发布（§3.4.3 a11y 列）。 */
export function nodeStateBusy(s: NodeState | null | undefined): boolean {
  return !!s && BUSY_STATES.has(s.state)
}

/** 需要 `role=alert` 的基态（只有真错误 —— 版本已回收不是"出错了"）。 */
export function nodeStateAlert(s: NodeState | null | undefined): boolean {
  return !!s && (s.state === 'error' || s.state === 'offline')
}

/**
 * 卡片上的状态胶囊文案（i18n 键）。返回 null = 该基态不需要额外文案：
 * 它已经由现有的骨架 / 占位面板 / 角标 / LIVE 徽标说清楚了（重复一遍只会变成噪音）。
 */
export function nodeStateChipKey(state: NodeBaseState): string | null {
  switch (state) {
    case 'generating': return 'bd.state.generating'
    case 'editing': return 'bd.state.editing'
    case 'publishing': return 'bd.state.publishing'
    case 'complete': return 'bd.state.complete'
    case 'offline': return 'bd.state.offline'
    case 'read-only': return 'bd.state.readOnly'
    case 'stream': return 'bd.state.stream'
    default: return null
  }
}

// —— 当前数据源 → 轴 ——
//
// 这一层只做**映射**：store 里的事实（artifactNodeHealth / LiveView 会话 / 画布 live /
// 画布设计 / 快照三态）各说各的语言，判定链只认四条轴。把它单独写出来，是为了让
// "为什么这张卡片现在是 stale" 能在测试里逐格钉住，而不是散在 654 行组件里。

/** 整页快照的三态（组件里的 shotState / pruned）。 */
export type SnapshotPhase = 'ok' | 'loading' | 'fail' | 'none'

export interface NodeStateFacts {
  /** 有产物引用；false = 空卡片（`empty`）。ArtifactNodeView 永远是 true（见"缺口"）。 */
  hasReference?: boolean
  /** artifactNodeHealth.version */
  version?: 'ok' | 'unknown' | 'pruned' | string | null
  /** artifactNodeHealth.entry */
  entry?: 'ok' | 'missing' | 'unknown' | string | null
  /** artifactNodeHealth.cover */
  cover?: 'fresh' | 'stale' | 'unknown' | string | null
  /** 别处发布了新版本（live.error NEW_VERSION）；>0 才算。 */
  newerVersion?: number | null
  /** 整页快照三态。 */
  snapshot?: SnapshotPhase | string | null
  /** 快照失败时有没有兜底封面（有 = 仍是"占位画面"，不是错误）。 */
  hasFallback?: boolean | null
  /** liveView.ts 的 LiveState 原值（本节点是会话目标时才有）。 */
  liveState?: string | null
  /** canvasLive.ts 的 CanvasLiveState（本节点是目标时才有）。 */
  canvasLiveState?: string | null
  /** canvasDesign.ts 的 CanvasDesignState（本节点是设计目标时才有）。 */
  canvasDesignState?: string | null
  /** P2 生成意图（P0 不产生，留轴位）。 */
  generating?: boolean | null
  /** 一次性「已更新」瞬态（3s）。 */
  complete?: boolean | null
  /** P2 帧流（P0 不产生，留轴位）。 */
  stream?: boolean | null
  /** 网络不可用（当前 store 不提供；见测试里的"缺口"清单）。 */
  offline?: boolean | null
  /** 能力上只读（当前只由设计会话 blocked 推出）。 */
  readOnly?: boolean | null
  /** 显式错误（快照服务失败码 / 视图崩溃）。 */
  error?: boolean | null
  // 装饰
  selected?: boolean | null
  hover?: boolean | null
  focused?: boolean | null
  /** 是否在多选里（`selection.length > 1`，由组件算）。 */
  multi?: boolean | null
}

export interface NodeStateAxes {
  render: RenderAxis
  activity: ActivityAxis
  health: HealthAxis
  social: SocialAxis
  multi: boolean
}

/** liveView.ts 里"视图真的在屏幕上"的那几个状态（mounting/activating/reloading 都还不算）。 */
const LIVE_ON_SCREEN: ReadonlySet<string> = new Set(['ready', 'live', 'editing', 'publishing'])
/** liveView.ts 里"正在发布"的状态。 */
const LIVE_PUBLISHING: ReadonlySet<string> = new Set(['publishing', 'reloading'])

/**
 * store 事实 → 四条轴。
 *
 * 健康轴的收敛顺序与优先级链一致（error/crashed > version-gone > entry-missing > offline >
 * 快照硬失败（error） > stale > newer > read-only > ok）；这里只保留**一个**值，所以同时
 * 出现多个建议态时留下更"关于当前画面"的那个（画面过期 > 有新版本 > 能力只读）。
 */
export function nodeStateAxes(facts?: NodeStateFacts | null): NodeStateAxes {
  const f = facts ?? {}
  const liveState = typeof f.liveState === 'string' ? f.liveState : ''
  const designState = typeof f.canvasDesignState === 'string' ? f.canvasDesignState : ''
  const snapshot = typeof f.snapshot === 'string' ? f.snapshot : ''
  const newer = Math.floor(Number(f.newerVersion) || 0)
  // 快照失败且**没有**兜底封面 = 真错误（连"当时长什么样"都拿不到）；
  // 有兜底封面时只是占位画面 —— 别给一张能看的封面套红框。
  const snapshotFailedHard = snapshot === 'fail' && f.hasFallback !== true

  // —— health ——
  // 顺序就是优先级链的顺序。`snapshotFailedHard` 排在三个"引用坏了/取不到"的拦截态
  // **之后**：版本已回收的节点必然也拿不到快照，若在这里抢先判 error，
  // 用户会看到"出错了"而不是"这一版没了"（两者的修复动作完全不同）。
  const health: HealthAxis = (() => {
    if (f.error === true || liveState === 'crashed') return 'error'
    if (f.version === 'pruned' || liveState === 'pruned') return 'version-gone'
    if (f.entry === 'missing') return 'entry-missing'
    if (f.offline === true) return 'offline'
    if (snapshotFailedHard) return 'error'
    if (f.cover === 'stale' || liveState === 'stale') return 'stale'
    if (newer > 0) return 'newer'
    if (f.readOnly === true || designState === 'blocked') return 'read-only'
    return 'ok'
  })()

  // —— activity ——
  // 顺序：生成 > 发布 > 编辑 > 完成。`complete` 排最后：它只是一次瞬态高亮，
  // 不许把"正在生成/发布"这种真正的动作盖掉。
  const activity: ActivityAxis = (() => {
    if (f.generating === true) return 'generating'
    if (LIVE_PUBLISHING.has(liveState)) return 'publishing'
    if (designState === 'reloading') return 'publishing'
    if (liveState === 'editing') return 'editing'
    if (designState === 'enabling' || designState === 'enabled') return 'editing'
    if (f.complete === true) return 'complete'
    return 'idle'
  })()

  // —— render ——
  // 快照三态没给（undefined / 空串）时按**默认快照**处理：这一层是"store 事实→轴"，
  // 没给快照事实的调用方（测试、P2 的生成预览）默认看到的就是一张已经就绪的快照卡片。
  const render: RenderAxis = (() => {
    if (f.hasReference === false) return 'empty'
    if (LIVE_ON_SCREEN.has(liveState)) return 'live'
    if (f.canvasLiveState === 'live') return 'live'
    if (f.stream === true) return 'stream'
    if (snapshot === 'ok') return 'snapshot'
    if (snapshot === 'fail') return 'placeholder'
    if (snapshot === 'loading' || snapshot === 'none') return 'loading'
    return 'snapshot'
  })()

  // —— social ——
  const social: SocialAxis = f.focused === true
    ? 'focused'
    : f.selected === true
      ? (f.multi === true ? 'multi' : 'selected')
      : f.hover === true ? 'hover' : 'none'

  return { render, activity, health, social, multi: f.multi === true }
}

/** 一步到位：store 事实 → 最终态（组件只调这一个）。 */
export function boardNodeState(facts?: NodeStateFacts | null): NodeState {
  return resolveNodeState(nodeStateAxes(facts))
}
