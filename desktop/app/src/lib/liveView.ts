// LiveView 的纯模型（计划 docs/LIVEVIEW_TECH_PLAN_2026-11-21.md §3 / §15.3）。
//
// 为什么单独一个文件、且不 import React/Electron/store：
// 这一层要回答的都是**判定**问题 —— 「这个事件能不能把会话从 A 推到 B」「这个板/节点
// 的会话键是什么」「徽标该显示什么」「这个会话闲置够久了吗」。判定错了，用户看到的是
// 「点了没反应」「返回条不见了」「崩溃了但界面还说 LIVE」，而这类 bug 在真浏览器里
// 要复现一次很贵（要真视图、真崩溃、真 TTL）。把判定抽成纯函数后，`liveView-test.ts`
// 能在 Node 里把整张转移表钉住（§12.1）。
//
// 单例键 = boardId（§3.3）：同一块板同一时刻至多一个非 closed 会话。**不是** artifactId
// —— 同一产物允许 latest + pinned 两个标签并存（Q6），按产物判重会把并排对照误判成切换。
// 也**不是** nodeId：切节点是「同一个会话换目标」（epoch+1），不是新建一个会话。

/** 会话状态（§3.1，顺序与文档一致：进入 → 用 → 闲置 → 终态）。 */
export type LiveState =
  | 'idle' | 'mounting' | 'loading' | 'ready' | 'activating' | 'live'
  | 'editing' | 'publishing' | 'reloading'
  | 'stale' | 'pruned' | 'crashed' | 'closed'

/** 会话目标：一次 LiveView 到底在看「哪块板上的哪个节点引用的哪一版」。 */
export interface LiveTarget {
  /** Board 的 artifactId（= BoardSource.artifactId）。会话键就是它。 */
  boardId: string
  /** ArtifactNode.id（板内唯一）。 */
  nodeId: string
  artifactId: string
  /** 文档里的引用：>0 pinned；0 = follow latest。 */
  version: number
  /** 打开时解析出的真实版本（必须 >0）。 */
  resolvedVersion: number
  entry: string
  /** artifactSrcPath(artifactId, resolvedVersion)：标签身份，也是视图池的去重键。 */
  srcPath: string
  /** 会话分域：与 artifactDesign[srcPath].sid 同源。 */
  sid: string
}

export interface LiveSession {
  target: LiveTarget
  state: LiveState
  /**
   * 每次进入/切换 +1；异步回包必须带同一个 epoch 才允许落地。
   *
   * 没有它就会出现「用户快速点 A→B，A 的 openArtifactTab 回包晚到，把 B 的会话写成
   * A 的视图」—— 界面上是「点了 B 却显示 A」，而且返回条指向错节点。
   */
  epoch: number
  /** 视图池 id（t12）；mounting 期间为空。 */
  viewId?: string
  /** 进入当前状态的单调时间（性能指标 / 超时兜底）。 */
  since: number
  error?: { code: string; message: string; at: number }
}

export type LiveEvent =
  | { type: 'ENTER'; target: LiveTarget }
  | { type: 'VIEW_CREATED'; viewId: string }
  | { type: 'DOC_COMMITTED' } | { type: 'LOAD_FAIL'; error: string }
  | { type: 'SHOW' } | { type: 'HIDE' }
  | { type: 'DESIGN_ON' } | { type: 'DESIGN_OFF' }
  | { type: 'APPLY' } | { type: 'PUBLISHED'; version: number } | { type: 'RELOAD' }
  | { type: 'VERSION_GONE' } | { type: 'PROCESS_GONE'; reason: string }
  | { type: 'TAB_CLOSED' } | { type: 'BOARD_CLOSED' }

/** 返回 Board 后多久允许把视图休眠（§3.3 / Q3 的 10min）。 */
export const LIVE_SLEEP_AFTER_MS = 10 * 60_000

/**
 * 转移表（§15.3 逐条照抄）。
 *
 * 两处补充（都是文档正文已经写明、表里漏了出边的情形）：
 *
 *  1. `activating` 一行：§3.3 明确描述了它的用法（同 srcPath 复用 → activateEmbedTarget
 *     → activating），但表里没有它的出边 —— 不补的话会话一进 activating 就再也出不来
 *    （所有事件返回 null）。补的四条沿用同名事件在相邻状态上的语义：加载完成 = ready，
 *     显示 = live，崩溃 = crashed，关闭 = closed。
 *  2. `mounting` / `loading` 的 `HIDE`：§10.3 给了明确出口「打开超 8s → 取消 = exitLive
 *     回板」。用户在页面还没落定时按返回条必须能回板（状态回 ready，视图保活），
 *     否则会话卡在 loading，返回条与徽标永远停在"打开中"。
 */
const TRANSITIONS: Partial<Record<LiveState, Partial<Record<LiveEvent['type'], LiveState>>>> = {
  idle: { ENTER: 'mounting' },
  mounting: { VIEW_CREATED: 'loading', HIDE: 'ready', VERSION_GONE: 'pruned', LOAD_FAIL: 'crashed', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  loading: { DOC_COMMITTED: 'ready', HIDE: 'ready', LOAD_FAIL: 'crashed', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  ready: { SHOW: 'live', HIDE: 'ready', DESIGN_ON: 'editing', RELOAD: 'reloading', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  activating: { DOC_COMMITTED: 'ready', SHOW: 'live', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  live: { HIDE: 'ready', DESIGN_ON: 'editing', RELOAD: 'reloading', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  editing: { APPLY: 'publishing', DESIGN_OFF: 'live', HIDE: 'ready', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  publishing: { PUBLISHED: 'reloading', LOAD_FAIL: 'crashed', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  reloading: { DOC_COMMITTED: 'live', LOAD_FAIL: 'crashed', PROCESS_GONE: 'crashed', VERSION_GONE: 'pruned', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  stale: { RELOAD: 'reloading', SHOW: 'live', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  pruned: { TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  crashed: { RELOAD: 'reloading', TAB_CLOSED: 'closed', BOARD_CLOSED: 'closed' },
  closed: {},
}

/**
 * 归约器：返回下一状态；**null = 非法转移**。
 *
 * 调用方拿到 null 要 assert + 打日志，不能静默吞掉 —— 静默吞掉的后果是「界面停在旧
 * 状态」而事件已经被消费，比抛错更难查（§15.3 的注释口径）。
 */
export function nextLiveState(cur: LiveState, ev: LiveEvent): LiveState | null {
  const row = TRANSITIONS[cur]
  if (!row) return null
  return row[ev.type] ?? null
}

/** 会话键（§3.3：键 = boardId）。空 boardId 返回空串 = 不能建会话。 */
export function liveKeyOf(t: Pick<LiveTarget, 'boardId'>): string {
  return String(t?.boardId ?? '').trim()
}

export type LiveBadge = 'live' | 'opening' | 'stale' | 'pruned' | 'crashed'

/**
 * 徽标（§12.1 的 mounting/live/editing/error 四态映射；pruned/stale 各自独立）。
 *
 * `null` = 不显示徽标（没有会话 / 已关闭）。注意 ready（回到 Board 但视图还活着）
 * **仍然算 live**：会话没结束，用户随时能回去。
 */
export function liveBadgeOf(s: LiveState | undefined): LiveBadge | null {
  switch (s) {
    case 'mounting':
    case 'loading':
    case 'reloading':
    case 'activating':
      return 'opening'
    case 'ready':
    case 'live':
    case 'editing':
    case 'publishing':
      return 'live'
    case 'stale':
      return 'stale'
    case 'pruned':
      return 'pruned'
    case 'crashed':
      return 'crashed'
    default:
      return null
  }
}

/** 会话是否还占着这个板（返回条要不要在）：除 closed 之外都算。 */
export function isLiveActive(s: LiveState | undefined): boolean {
  return !!s && s !== 'closed' && s !== 'idle'
}

/**
 * 闲置够久可以休眠了吗（Q3：TTL 10min）。
 *
 * 三条口径：
 *  1. 只有**闲置态**（ready/stale/pruned）才休眠 —— 用户正在看的、正在发布的、正在
 *     编辑的一律不动（把 editing 的视图休眠 = 用户面前那块页面凭空消失）；
 *  2. crashed **永不**休眠：崩溃现场是证据，睡掉之后「重载」就变成了「重建」，用户
 *     再也看不出刚才为什么白屏；
 *  3. `since` 缺失/非法时返回 false（宁可多留一个视图，也不按 0 时间戳误睡）。
 *
 * 真正的休眠由 `electron/embed.ts` 的空闲扫描执行（§16.1-3：不新增 IPC）；这里只做判定。
 */
export function shouldSleep(session: LiveSession | undefined, now: number, ttl = LIVE_SLEEP_AFTER_MS): boolean {
  if (!session) return false
  const s = session.state
  if (s !== 'ready' && s !== 'stale' && s !== 'pruned') return false
  const since = Number(session.since)
  if (!Number.isFinite(since) || since <= 0) return false
  if (!Number.isFinite(now)) return false
  return now - since >= Math.max(0, ttl)
}

// —— Esc 分层（计划 §11.1 / §16.1-5）——

/** 宿主侧 Esc 该由谁消费。null = 这条链不管（让事件继续走）。 */
export type EscLayer = 'design-panel' | 'ask' | 'exit-live'

/**
 * 决定这一次 Esc 归哪一层。
 *
 * 为什么是纯函数：顺序错了的表现是「按 Esc 退出了 LiveView，而菜单/属性面板还开着」，
 * 这种缺陷在真浏览器里要靠"菜单开着时按一下"才能复现，而判定本身只是几个布尔的组合。
 * 把它抽出来，`liveView-test.ts` 就能把顺序钉死。
 *
 * 四条口径（§11.1 的宿主段，页面内的评论 composer / 选区由 inspector.js 自己处理）：
 *  1. **宿主浮层优先**：任何 `role=menu` / 光标浮层 / 弹窗开着时这条链整体让位 —— 那些层
 *     的 Esc 语义是"关掉自己"。这一条必须在最前面：捕获阶段早于 React 的冒泡 onKeyDown，
 *     宿主链抢在前面退出 LiveView 会让用户的菜单永远关不掉（而界面已经换页了）。
 *  2. 属性面板 → 先收面板（页面选区保持不变）。
 *  3. Ask dock → 先收 Ask，**不**退出 LiveView。
 *  4. 退出 LiveView → 回画板。
 */
export function escLayerOf(input: {
  /** 宿主有浮层开着（菜单 / 光标浮层 / 弹窗）：整条链让位。 */
  hostPopupOpen: boolean
  /** 有 live 会话且没关（返回条在）。 */
  liveActive: boolean
  /** 属性面板开着（按 artifactId 存的那个）。 */
  designPanelOpen: boolean
  /** Ask dock 开着。 */
  askOpen: boolean
}): EscLayer | null {
  if (input.hostPopupOpen) return null
  if (input.designPanelOpen) return 'design-panel'
  if (input.askOpen) return 'ask'
  if (input.liveActive) return 'exit-live'
  return null
}
