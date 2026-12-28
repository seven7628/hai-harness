import { memo, useRef } from 'react'
import { useAppStore } from '../store/useAppStore'
import type { ActivitySummary } from '../lib/agentActivity'
import { activityTooltip } from '../lib/agentActivity'
import { ActivityRing } from './activity/ActivityRing'
import { derivedSessionActivity, summaryOfActivity, thinkingActivity } from './activityModel'
import { useT } from '../i18n'

// 左栏会话行的状态槽（两条会话行渲染路径共用）：
//   · 忙（busySids 有它）→ 16px 活动环（字形 = 正在做什么，环色 = 运行/等你/重试）；
//   · 空闲 → 旧的 6px 圆点（当前查看 = active，其余 = done）。
// 两态同占 16px 槽宽（.session-dot-slot），跑起来/结束行不横向抖动。
//
// 性能：每行自己订阅一个**字符串**（`1` + 活动键；空闲 = ''）—— 流式 chunk 换新视图
// 但键不变时 zustand 不触发重渲染；空闲行连 derive 都不跑（selector 先看 busySids）。
export const SessionActivitySlot = memo(function SessionActivitySlot({
  sid,
  active,
}: {
  sid: string
  active: boolean
}) {
  const t = useT()
  const raw = useAppStore((s) => {
    if (!s.busySids.has(sid)) return ''
    return `1${derivedSessionActivity(s.views[sid]).key}`
  })
  const cache = useRef<{ sid: string; key: string; summary?: ActivitySummary }>({ sid: '', key: '\u0000' })
  if (raw) {
    const key = raw.slice(1)
    if (cache.current.sid !== sid || cache.current.key !== key) {
      // 键变了才回头取完整汇总（tooltip 要 all 列表）；键没变则沿用上次那份。
      const summary = derivedSessionActivity(useAppStore.getState().views[sid]).summary
        ?? summaryOfActivity(thinkingActivity(sid))
      cache.current = { sid, key, summary }
    }
  }
  const summary = raw ? cache.current.summary : undefined
  return (
    <span className="session-dot-slot">
      {raw && summary ? (
        <ActivityRing
          activity={summary.top}
          size={16}
          glyphSize={9}
          label={activityTooltip(summary.top, t, summary)}
        />
      ) : (
        <span className={`dot ${active ? 'active' : 'done'}`} aria-hidden="true" />
      )}
    </span>
  )
})
