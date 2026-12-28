// Agent 活动的轻量派生辅助（桌面端主会话 / 子智能体 / 运行条 / LivePanel 共用）。
//
// 为什么不复用 lib/agentActivity 的 derive* 直接算：左栏会话行是**每一行一个订阅**，
// 流式 chunk 每秒几十次换新 SessionView —— selector 必须返回稳定的原始值（字符串），
// 否则每行都会跟着重渲染。这里按视图对象缓存派生结果（store 每次变更都换新对象），
// 把「同一份视图只算一次 + 键不变就不重渲染」两件事收在一处。
import type { SessionView } from '../store/useAppStore'
import { ACTIVITY_RANK, deriveSessionActivity } from '../lib/agentActivity'
import type { Activity, ActivitySummary } from '../lib/agentActivity'

/** 兜底「思考中」：busy 但没有可推导活动（视图被 LRU 淘汰 / 缺 runNode）时也要转起来。 */
export function thinkingActivity(runId?: string, startedAt?: number): Activity {
  return {
    id: `state:${runId || 'fallback'}`,
    kind: 'thinking',
    glyph: 'brain',
    rank: ACTIVITY_RANK.thinking,
    labelKey: 'activity.thinking',
    shortKey: 'activity.thinking.short',
    needsUser: false,
    ...(startedAt != null ? { startedAt } : {}),
    ...(runId ? { runId } : {}),
  }
}

export function summaryOfActivity(a: Activity): ActivitySummary {
  return { top: a, count: 1, all: [a] }
}

/** 活动汇总 → 紧凑字符串键。只覆盖界面用到的字段（top + tooltip 前 4 条 + count）：
 *  id/rank/kind/glyph/labelKey/shortKey/detail/startedAt/needsUser/runId。 */
export function activitySummaryKey(s: ActivitySummary): string {
  const one = (a: Activity) => [
    a.id,
    a.rank,
    a.kind,
    a.glyph,
    a.labelKey,
    a.shortKey,
    a.detail ?? '',
    a.startedAt ?? '',
    a.needsUser ? 1 : 0,
    a.runId ?? '',
  ].join('\u0001')
  return `${s.count}\u0002${s.all.slice(0, 4).map(one).join('\u0002')}`
}

const derivedByView = new WeakMap<SessionView, { summary?: ActivitySummary; key: string }>()

/** 会话级活动（带按视图对象缓存）。 */
export function derivedSessionActivity(v: SessionView | undefined): { summary?: ActivitySummary; key: string } {
  if (!v) return { key: '' }
  const hit = derivedByView.get(v)
  if (hit) return hit
  const summary = deriveSessionActivity(v)
  const next = { summary, key: summary ? activitySummaryKey(summary) : '' }
  derivedByView.set(v, next)
  return next
}
