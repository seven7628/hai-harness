// Hub 会话（DM / 群）的 Agent 活动追踪：纯归约 + 选择器（不依赖 React/DOM/store 运行时）。
//
// 背景：Hub 的 store 原先只维护 `running[agentId]` 一个布尔（外加当前会话的
// runLog），左栏/群头只能显示「在跑」这个事实，看不出此刻在干什么。桌面主会话的
// 活动口径在 lib/agentActivity.ts（优先级 / 文案 / tool 分类 / topActivity）；这里只补
// Hub 自己的事件源：
//   - session_id 是 hub.<agent>.dm 或 hub.<agent>.g.<group>（groupStream.ts 解析）；
//     Project 会话（s_…）与其它会话一律忽略；
//   - root agent_start → active + thinking 相位；root agent_end → 整个 tracker 删除；
//     子 run 的 agent_end 只摘掉它自己的工具（runId 记在 Activity 上）；
//   - tool_run_start/end → classifyToolActivity（含子 run 的工具；root 自己的工具开始
//     时清掉上一轮 LLM 相位，否则「输出中」与工具并发会虚增计数/残留旧相位）；
//     嵌套调用（parent_call_id 非空）忽略；
//   - content_chunk / reasoning_chunk → 仅 root run 更新 output / thinking 相位；
//     同一相位重复 chunk 返回原 state 引用（高频 chunk 不引发渲染抖动）；
//   - compress_start/end → 压缩活动（rank 60）；
//   - llm_error{will_retry} → 重试活动（rank 90，含 attempt/max_attempts）；下一次
//     llm_start / chunk / llm_end 清掉；
//   - 等待用户不在 tracker 里：needs 由 store 管（hub_need / loadNeeds），
//     hubActivitySummary 把匹配作用域的 pending need（approval / question / handoff）
//     合并进同一份 topActivity（rank 100 最高）；failure / budget 是告警，不算「等你」；
//   - hub_agent_status idle/deleted → 清掉该 agent 的所有会话 tracker。
//
// 优先级完全沿用 lib/agentActivity.ts 的 ACTIVITY_RANK / topActivity（同一套环与字形）。
import {
  ACTIVITY_RANK,
  classifyToolActivity,
  topActivity,
  type Activity,
  type ActivitySummary,
} from '../lib/agentActivity'
import { dmScopeFromSession, groupScopeFromSession } from './groupStream'
import type { HubNeed } from './types'

export interface HubActivityTracker {
  /** 根 run id（root agent_start 记下；子 run 的事件按它判断是不是根）。 */
  rootRunId: string
  /** 根 run 是否活跃（root agent_start → true；root agent_end 直接删 tracker）。 */
  active: boolean
  /** 根 run 当前 LLM 相位（thinking / output）。同相位重复事件复用对象。 */
  phase?: Activity
  /** 在途工具：toolId → Activity（含子 run 的工具；runId 记在 Activity 上）。 */
  tools: Record<string, Activity>
  /** 上下文压缩（compress_start → compress_end）。 */
  compress?: Activity
  /** LLM 失败后的自动重试等待（llm_error{will_retry:true}）。 */
  retry?: Activity
}

/** key = Hub 会话 id（hub.<agent>.dm / hub.<agent>.g.<group>）。 */
export type HubActivityMap = Record<string, HubActivityTracker>

/** store 事件里与活动追踪相关的字段（事件是 JSON，全部可选）。 */
export interface HubActivityEvent {
  event_type?: string
  session_id?: string
  agent_id?: string
  run_id?: string
  parent_run_id?: string
  depth?: number
  id?: string
  name?: string
  arguments?: string
  timestamp?: string
  content?: string
  text?: string
  delta?: string
  parent_call_id?: string
  status?: string
  will_retry?: boolean
  attempt?: number
  max_attempts?: number
}

export interface HubActivityScope {
  agentId: string
  /** 省略 / '' = DM；非空 = 群 id */
  groupId?: string
}

// ---------------------------------------------------------------------------
// 会话键 / 作用域
// ---------------------------------------------------------------------------

/** Hub 会话 id：传 groupId = 群会话，不传 = DM。 */
export function hubSessionKey(agentId: string, groupId?: string | null): string {
  return groupId ? `hub.${agentId}.g.${groupId}` : `hub.${agentId}.dm`
}

/** 从 session_id 解析 Hub 作用域；非 Hub 会话（含 Project 的 s_…）返回 null。 */
export function hubSessionScope(sessionId: string | undefined | null): HubActivityScope | null {
  const dm = dmScopeFromSession(sessionId ?? undefined)
  if (dm) return { agentId: dm.agentId, groupId: '' }
  const g = groupScopeFromSession(sessionId ?? undefined)
  if (g) return { agentId: g.agentId, groupId: g.groupId }
  return null
}

// ---------------------------------------------------------------------------
// 活动构造函数
// ---------------------------------------------------------------------------

function str(v: string | undefined | null): string {
  return typeof v === 'string' ? v.trim() : ''
}

function parseTime(ts: string | undefined): number | undefined {
  if (!ts) return undefined
  const n = Date.parse(ts)
  return Number.isFinite(n) ? n : undefined
}

function clipText(s: string | undefined, max: number): string | undefined {
  const line = str(s).replace(/\s+/g, ' ')
  if (!line) return undefined
  return line.length > max ? `${line.slice(0, max - 1)}…` : line
}

function rootTag(runId: string): string {
  return runId || 'root'
}

function thinkingActivity(runId: string, startedAt?: number): Activity {
  return {
    id: `thinking:${rootTag(runId)}`,
    kind: 'thinking',
    glyph: 'brain',
    rank: ACTIVITY_RANK.thinking,
    labelKey: 'activity.thinking',
    shortKey: 'activity.thinking.short',
    ...(runId ? { runId } : {}),
    ...(startedAt != null ? { startedAt } : {}),
  }
}

function outputActivity(runId: string, startedAt?: number): Activity {
  return {
    id: `output:${rootTag(runId)}`,
    kind: 'output',
    glyph: 'output',
    rank: ACTIVITY_RANK.output,
    labelKey: 'activity.output',
    shortKey: 'activity.output.short',
    ...(runId ? { runId } : {}),
    ...(startedAt != null ? { startedAt } : {}),
  }
}

/** running[agentId] 为真但 tracker 里没有任何活动时的兜底（mock / 只有状态事件）。 */
export const FALLBACK_RUNNING_ID = 'fallback:running'

export function fallbackThinkingActivity(): Activity {
  return {
    id: FALLBACK_RUNNING_ID,
    kind: 'thinking',
    glyph: 'brain',
    rank: ACTIVITY_RANK.thinking,
    labelKey: 'activity.thinking',
    shortKey: 'activity.thinking.short',
  }
}

function emptyTracker(runId: string): HubActivityTracker {
  return { rootRunId: runId, active: false, tools: {} }
}

// ---------------------------------------------------------------------------
// 不可变更新 helpers
// ---------------------------------------------------------------------------

function updateTracker(
  map: HubActivityMap,
  key: string,
  next: HubActivityTracker | undefined,
): HubActivityMap {
  const cur = map[key]
  if (next === undefined) {
    if (!cur) return map
    const out = { ...map }
    delete out[key]
    return out
  }
  if (cur === next) return map
  return { ...map, [key]: next }
}

/** 非活动且没有任何可见活动 → 从表里摘掉（避免空 tracker 常驻）。 */
function pruneTracker(t: HubActivityTracker): HubActivityTracker | undefined {
  if (t.active) return t
  if (t.phase || t.compress || t.retry) return t
  if (Object.keys(t.tools).length > 0) return t
  return undefined
}

/** 某个 run 结束：只摘它名下的工具（子 agent 结束不清根 run 的相位）。 */
function dropRunTools(
  map: HubActivityMap,
  key: string,
  cur: HubActivityTracker,
  runId: string,
): HubActivityMap {
  if (!runId) return map
  let removed = false
  const tools: Record<string, Activity> = {}
  for (const [id, a] of Object.entries(cur.tools)) {
    if (a.runId === runId) {
      removed = true
      continue
    }
    tools[id] = a
  }
  if (!removed) return map
  return updateTracker(map, key, pruneTracker({ ...cur, tools }))
}

/** hub_agent_status idle/deleted：清掉该 agent 在所有会话（DM / 群）的 tracker。 */
function clearAgentTrackers(map: HubActivityMap, agentId: string): HubActivityMap {
  let changed = false
  const next: HubActivityMap = {}
  for (const [key, tracker] of Object.entries(map)) {
    const scope = hubSessionScope(key)
    if (scope && scope.agentId === agentId) {
      changed = true
      continue
    }
    next[key] = tracker
  }
  return changed ? next : map
}

/**
 * 相位类事件（llm_start / chunk / llm_error）是不是根 run 的。
 * 子 agent 的 run_id 与 root 不同 → 不能覆盖根的思考/输出相位。
 */
function rootRunMatches(tracker: HubActivityTracker | undefined, runId: string | undefined): boolean {
  const evRun = runId || ''
  if (!tracker || !tracker.rootRunId) return true
  return !evRun || evRun === tracker.rootRunId
}

function toolKey(ev: HubActivityEvent): string {
  if (ev.id) return ev.id
  if (!ev.name) return ''
  // 没有调用 id 时只能按 run+工具名兜底（真 bridge 的 tool_run_start/end 都带 id）。
  return `${ev.run_id ?? ''}:${ev.name}`
}

// ---------------------------------------------------------------------------
// 归约：事件 → tracker map
// ---------------------------------------------------------------------------

/**
 * 归约一条 Hub 事件。**没有可见变化时返回入参同一个 map 引用**（Zustand 零通知）。
 * `now` 仅在没有事件时间戳时给 startedAt 用（测试可注入固定值）。
 */
export function applyHubActivityEvent(
  map: HubActivityMap,
  ev: HubActivityEvent,
  now: number = Date.now(),
): HubActivityMap {
  const type = ev.event_type || ''
  if (!type) return map

  // hub_agent_status 没有 session_id：按 agent_id 清它所有 Hub 会话的 tracker。
  if (type === 'hub_agent_status') {
    const agentId = ev.agent_id || ''
    const status = ev.status || ''
    if (!agentId || (status !== 'idle' && status !== 'deleted')) return map
    return clearAgentTrackers(map, agentId)
  }

  const scope = hubSessionScope(ev.session_id)
  if (!scope) return map
  const key = hubSessionKey(scope.agentId, scope.groupId)
  const cur = map[key]
  const ts = parseTime(ev.timestamp)

  switch (type) {
    case 'agent_start': {
      // 子 agent 的 agent_start 不建相位（它的具体工作由工具事件表达）。
      const isRoot = (ev.parent_run_id ?? '') === '' && (ev.depth ?? 0) === 0
      if (!isRoot) return map
      const runId = ev.run_id || ''
      // 同一根 run 的重复 agent_start（重投）不能把已累积的工具/tracker 重置。
      if (runId && cur && cur.active && cur.rootRunId === runId) return map
      return updateTracker(map, key, {
        rootRunId: runId,
        active: true,
        phase: thinkingActivity(runId, ts ?? now),
        tools: {},
      })
    }

    case 'agent_end': {
      if (!cur) return map
      const isRoot = (ev.parent_run_id ?? '') === '' && (ev.depth ?? 0) === 0
      const runId = ev.run_id || ''
      if (!isRoot) return dropRunTools(map, key, cur, runId)
      // 新根 run 已经开始时，旧根 run 的迟到 agent_end 只能摘它自己的工具。
      if (cur.active && cur.rootRunId && runId && cur.rootRunId !== runId) {
        return dropRunTools(map, key, cur, runId)
      }
      return updateTracker(map, key, undefined)
    }

    case 'llm_start': {
      if (!rootRunMatches(cur, ev.run_id)) return map
      const rid = cur?.rootRunId || ev.run_id || ''
      if (cur && cur.phase?.kind === 'thinking' && !cur.retry && cur.rootRunId === rid) return map
      if (!cur) {
        return updateTracker(map, key, {
          rootRunId: rid,
          active: false,
          phase: thinkingActivity(rid, ts ?? now),
          tools: {},
        })
      }
      const next: HubActivityTracker = {
        ...cur,
        rootRunId: cur.rootRunId || rid,
        phase: cur.phase?.kind === 'thinking' ? cur.phase : thinkingActivity(rid, ts ?? now),
      }
      delete next.retry
      return updateTracker(map, key, next)
    }

    case 'reasoning_chunk':
    case 'content_chunk': {
      const piece = ev.content ?? ev.text ?? ev.delta ?? ''
      if (!piece) return map
      if (!rootRunMatches(cur, ev.run_id)) return map
      const rid = cur?.rootRunId || ev.run_id || ''
      const kind: 'thinking' | 'output' = type === 'content_chunk' ? 'output' : 'thinking'
      if (cur && cur.phase?.kind === kind && !cur.retry && cur.rootRunId === rid) return map
      const base = cur ?? emptyTracker(rid)
      const prev = base.phase
      const startedAt = prev && prev.kind === kind ? prev.startedAt : (ts ?? now)
      const phase = kind === 'output'
        ? outputActivity(rid, startedAt)
        : thinkingActivity(rid, startedAt)
      const next: HubActivityTracker = {
        ...base,
        rootRunId: base.rootRunId || rid,
        phase,
      }
      delete next.retry
      return updateTracker(map, key, next)
    }

    case 'llm_error': {
      if (!rootRunMatches(cur, ev.run_id)) return map
      const rid = cur?.rootRunId || ev.run_id || ''
      if (ev.will_retry !== true) {
        if (!cur?.retry) return map
        const next: HubActivityTracker = { ...cur }
        delete next.retry
        return updateTracker(map, key, next)
      }
      const attempt = typeof ev.attempt === 'number' && ev.attempt > 0 ? Math.floor(ev.attempt) : 0
      const maxAttempts = typeof ev.max_attempts === 'number' && ev.max_attempts > 0
        ? Math.floor(ev.max_attempts)
        : 0
      const detail = attempt ? `${attempt}${maxAttempts ? `/${maxAttempts}` : ''}` : undefined
      const existing = cur?.retry
      if (
        existing
        && (existing.detail ?? '') === (detail ?? '')
        && (existing.runId ?? '') === rid
      ) return map
      const retry: Activity = {
        id: `retry:${rootTag(rid)}`,
        kind: 'retry',
        glyph: 'retry',
        rank: ACTIVITY_RANK.retry,
        labelKey: 'activity.retry',
        shortKey: 'activity.retry.short',
        ...(detail ? { detail } : {}),
        ...(ts != null ? { startedAt: ts } : {}),
        ...(rid ? { runId: rid } : {}),
      }
      const base = cur ?? emptyTracker(rid)
      return updateTracker(map, key, { ...base, rootRunId: base.rootRunId || rid, retry })
    }

    case 'llm_end': {
      if (!cur?.retry) return map
      const next: HubActivityTracker = { ...cur }
      delete next.retry
      return updateTracker(map, key, next)
    }

    case 'tool_run_start': {
      // 嵌套子调用（codemode 内部第 N 次调用）不是独立活动。
      if (ev.parent_call_id) return map
      const toolId = toolKey(ev)
      if (!toolId) return map
      const base = cur ?? emptyTracker('')
      if (base.tools[toolId]) return map
      const activity = classifyToolActivity({
        id: toolId,
        name: ev.name || '',
        args: ev.arguments,
        startedAt: ts ?? now,
        ...(ev.run_id ? { runId: ev.run_id } : {}),
      })
      const next: HubActivityTracker = {
        ...base,
        tools: { ...base.tools, [toolId]: activity },
      }
      // 根 run 自己的工具开始 = 上一轮 LLM 的输出/思考已经结束；子 run 的工具不动根相位。
      if (ev.run_id && ev.run_id === base.rootRunId) delete next.phase
      return updateTracker(map, key, next)
    }

    case 'tool_run_end': {
      if (ev.parent_call_id) return map
      if (!cur) return map
      const toolId = toolKey(ev)
      if (!toolId || !cur.tools[toolId]) return map
      const tools = { ...cur.tools }
      delete tools[toolId]
      let next: HubActivityTracker = { ...cur, tools }
      // 工具全部收尾、根 run 仍在跑：回到「思考中」（等工具结果 / 组装下一轮）。
      if (
        next.active
        && !next.phase
        && !next.compress
        && !next.retry
        && Object.keys(tools).length === 0
      ) {
        next = { ...next, phase: thinkingActivity(next.rootRunId, ts ?? now) }
      }
      return updateTracker(map, key, pruneTracker(next))
    }

    case 'compress_start': {
      if (cur?.compress) return map
      const base = cur ?? emptyTracker('')
      const runId = ev.run_id || base.rootRunId
      const compress: Activity = {
        id: `compress:${rootTag(runId)}`,
        kind: 'compress',
        glyph: 'compress',
        rank: ACTIVITY_RANK.compress,
        labelKey: 'activity.compress',
        shortKey: 'activity.compress.short',
        ...(ts != null ? { startedAt: ts } : {}),
        ...(runId ? { runId } : {}),
      }
      return updateTracker(map, key, { ...base, compress })
    }

    case 'compress_end': {
      if (!cur?.compress) return map
      const next: HubActivityTracker = { ...cur }
      delete next.compress
      // 压缩结束、根 run 仍在跑且没有别的可见活动：回到「思考中」（接着跑下一轮）。
      if (next.active && !next.phase && !next.retry && Object.keys(next.tools).length === 0) {
        next.phase = thinkingActivity(next.rootRunId, ts ?? now)
      }
      return updateTracker(map, key, pruneTracker(next))
    }

    default:
      return map
  }
}

// ---------------------------------------------------------------------------
// 等待用户（needs）→ Activity
// ---------------------------------------------------------------------------

const WAITING_NEED_KINDS = new Set(['approval', 'question', 'handoff'])

/**
 * 一条 pending need → 等待活动；failure / budget 是告警不是「等你」，返回 undefined。
 * 文案 key 复用 i18n 的 activity.approval / activity.askUser（与桌面主会话同一口径）。
 */
export function needActivity(need: HubNeed | null | undefined): Activity | undefined {
  if (!need || !need.id) return undefined
  const kind = need.kind ?? ''
  if (!WAITING_NEED_KINDS.has(kind)) return undefined
  const approval = kind === 'approval'
  const detail = clipText(need.title || need.body, approval ? 44 : 40)
  const startedAt = parseTime(need.created_at)
  return {
    id: `need:${need.id}`,
    kind: 'waiting',
    glyph: approval ? 'shield' : 'question',
    rank: ACTIVITY_RANK.wait,
    labelKey: approval ? 'activity.approval' : 'activity.askUser',
    shortKey: approval ? 'activity.approval.short' : 'activity.askUser.short',
    ...(detail ? { detail } : {}),
    ...(startedAt != null ? { startedAt } : {}),
    ...(need.run_id ? { runId: need.run_id } : {}),
    needsUser: true,
  }
}

function needMatchesScope(need: HubNeed, agentId: string, groupId: string): boolean {
  // Hub 自己的会话：session_id 是权威（同一 agent 的 DM 与各群是不同会话）。
  const fromSession = hubSessionScope(need.session_id)
  if (fromSession) return fromSession.agentId === agentId && fromSession.groupId === groupId
  // 非 Hub 会话的 need（Project 会话 s_… 的审批/提问挂在 hub_task 的 origin 上）：
  // 按归属字段命中发起它的 DM/群 —— 与 HubInlineNeeds.needScopeMatch 同口径。
  const owner = need.origin_agent_id || need.agent_id || ''
  if (owner !== agentId) return false
  return (need.group_id || '') === groupId
}

/** 作用域内 pending 的「等你」need（新→旧按 needs 数组顺序；过滤 resolved/expired）。 */
export function pendingNeedsForScope(
  needs: readonly HubNeed[],
  scope: HubActivityScope,
): HubNeed[] {
  const agentId = scope.agentId || ''
  const groupId = scope.groupId || ''
  if (!agentId) return []
  const out: HubNeed[] = []
  for (const need of needs) {
    if (!need || !need.id) continue
    if (need.status && need.status !== 'pending') continue
    if (!needActivity(need)) continue
    if (!needMatchesScope(need, agentId, groupId)) continue
    out.push(need)
  }
  return out
}

// ---------------------------------------------------------------------------
// 汇总（tracker + needs + running 兜底）
// ---------------------------------------------------------------------------

/** tracker 里所有可见活动（工具 / 相位 / 压缩 / 重试）。 */
export function trackerActivities(tracker: HubActivityTracker): Activity[] {
  const out: Activity[] = []
  for (const a of Object.values(tracker.tools)) out.push(a)
  if (tracker.phase) out.push(tracker.phase)
  if (tracker.compress) out.push(tracker.compress)
  if (tracker.retry) out.push(tracker.retry)
  return out
}

/**
 * 一个 Hub 会话的活动摘要：tracker 的活动 + 匹配的等待 need（rank 100 最高）+ 可选
 * running 兜底（tracker 为空但 running=true 时给一条合成 thinking，保持旋转环有意义）。
 */
export function hubActivitySummary(
  tracker: HubActivityTracker | undefined | null,
  pendingNeed?: HubNeed | readonly HubNeed[] | null,
  opts: { running?: boolean } = {},
): ActivitySummary | undefined {
  const acts: Activity[] = []
  if (tracker) acts.push(...trackerActivities(tracker))
  const needs: readonly HubNeed[] = pendingNeed == null
    ? []
    : Array.isArray(pendingNeed)
      ? pendingNeed
      : [pendingNeed as HubNeed]
  for (const need of needs) {
    const a = needActivity(need)
    if (a) acts.push(a)
  }
  const summary = topActivity(acts)
  if (summary) return summary
  if (opts.running) return topActivity([fallbackThinkingActivity()])
  return undefined
}

/** 群聚合（左栏群行 / 群头）：成员各自的 group-session 摘要再取最高一条。 */
export function groupActivitySummary(
  map: HubActivityMap,
  needs: readonly HubNeed[],
  groupId: string,
  memberIds: readonly string[],
): ActivitySummary | undefined {
  if (!groupId) return undefined
  const acts: Activity[] = []
  for (const id of memberIds) {
    if (!id) continue
    // 不拿全局 running 兜底：running 是 agent 级布尔，成员在 DM/别的群里跑时
    // 会在每个群都冒出一条假的「思考中」。群活动只认该群会话自己的 tracker/need。
    const summary = hubActivitySummary(
      map[hubSessionKey(id, groupId)],
      pendingNeedsForScope(needs, { agentId: id, groupId }),
    )
    if (summary) acts.push(...summary.all)
  }
  return topActivity(acts)
}
