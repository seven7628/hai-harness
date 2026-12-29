import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Face } from '../Face'
import { FoldIcon } from '../FoldIcon'
import { fmtRun } from '../../../lib/duration'
import { activeElapsed, settlePause } from '../../../lib/activeElapsed'
import { useNow } from '../../../lib/useNow'
import { useAppStore, type MsgBlock } from '../../../store/useAppStore'
import { useT } from '../../../i18n'
import { ActivityRing } from '../../activity/ActivityRing'
import { agentRunStateFromView, type ViewAgentBlock, type ViewRunNode } from '../../../lib/agentTree'
import {
  ACTIVITY_RANK,
  activityText,
  activityTooltip,
  deriveScopeActivity,
  deriveSessionActivity,
  type Activity,
} from '../../../lib/agentActivity'
import './live-panel.css'

/* The working block: one header line for the whole run (AgentStart → AgentEnd)
   and, inside it, the run's actual content — thoughts, the narration between
   calls, the tool rows, subagent rows. Concise does not *change* what a turn
   contains; it puts the same thing in a box and folds the box at AgentEnd.
   Detailed mode renders the very same children without the box.

   Design: `.cy-live` head (ui.components.css:2101-2133) with the phase label on
   the right; the window underneath is capped so a long run cannot push the
   reply off the screen — the cap is ours, the header is the design's.

   规格（2026-10）补的两件事，都在这个头上：
     · 等待输入/授权时要**说出来**（Waiting for input / approval），而不是继续报
       "thinking" —— 那一刻模型什么都没做；
     · 那个钟必须是活跃执行时长：等待期间停住（见 lib/activeElapsed.ts），
       否则「等了 10 分钟才批准」会被读成「模型跑了 10 分钟」。 */

const actOf = (items: MsgBlock[]): string => {
  for (let i = items.length - 1; i >= 0; i--) {
    const b = items[i]
    // hook 正在这个工具上跑：先说 hook，别把等待算成「模型在思考」或「命令还在跑」。
    if (b.kind === 'tool' && b.hookRunning) return `running automation “${b.hookRunning}”`
    // 已摘离为后台任务（promoted）的工具不是「现在在跑的调用」—— 任务还在跑但它属于
    // 任务自己的生命周期（同 lib/agentActivity 的排除口径），别让整段显示成还在跑命令。
    if (b.kind === 'tool' && b.status === 'running' && !b.promoted) return 'running a command'
    if (b.kind === 'agent' && (b.status === 'running' || b.status === 'interrupting')) return 'thinking'
  }
  return 'thinking'
}

export type Waiting = 'approval' | 'input' | null

// 等待态的合成活动（盾牌 = 审批 / 问号 = 提问，needsUser 让环停在琥珀静止态）。
const WAITING_ACTIVITIES: Record<Exclude<Waiting, null>, Activity> = {
  approval: {
    id: 'waiting:approval',
    kind: 'waiting',
    glyph: 'shield',
    rank: ACTIVITY_RANK.wait,
    labelKey: 'activity.approval',
    shortKey: 'activity.approval.short',
    needsUser: true,
  },
  input: {
    id: 'waiting:input',
    kind: 'waiting',
    glyph: 'question',
    rank: ACTIVITY_RANK.wait,
    labelKey: 'activity.askUser',
    shortKey: 'activity.askUser.short',
    needsUser: true,
  },
}

export function LivePanel({
  items,
  startedAt,
  waiting = null,
  tail,
  open = true,
  onToggle,
  children,
}: {
  /** 完整这一段（头部计数 / 正在做什么读它，不受盒内窗口影响）。 */
  items: MsgBlock[]
  /** 当前渲染窗口的**最后一块**。钉底只看它：盒内「加载更早」是在顶部前插，
   *  不能让 useLayoutEffect 把用户从刚加载的位置拽回底部。 */
  tail?: MsgBlock
  startedAt?: number
  /** 正在等用户：审批 / 提问。等待期间时钟停住，阶段标签改成 Waiting for … */
  waiting?: Waiting
  /** 极简档：头也可以折叠（点开/收起这一段的正文）。缺省展开。 */
  open?: boolean
  /** 传入时头变成可点击的折叠行（极简档）；缺省保持原来的静止标题行。 */
  onToggle?: () => void
  children?: ReactNode
}) {
  // 设计里时钟 100ms 一跳（ui.js: setInterval(..., 100)）
  const now = useNow(true, 100)
  const t = useT()
  // 头部右侧「正在做什么」：与左栏 / 运行条共用同一份活动模型（环 = 状态，字形 = 动作）。
  // 聚焦子会话时只看它那个 run 子树；否则看整个主会话（含子 run / 等待态 / hook）。
  const view = useAppStore((s) => (s.activeSessionId ? s.views[s.activeSessionId] : undefined))
  const focused = useAppStore((s) => s.focusedAgent)
  const summary = useMemo(() => {
    if (!view) return undefined
    if (focused) {
      const cards = [...view.blocks, ...(view.agentDetached ?? [])]
        .filter((b) => b.kind === 'agent') as ViewAgentBlock[]
      const state = agentRunStateFromView(cards, view.runNodes as ViewRunNode[], focused)
      return deriveScopeActivity(view, state.runId ?? focused.runId)
    }
    return deriveSessionActivity(view)
  }, [view, focused])
  // 非工具 hook（PreToolUse / UserPromptSubmit / SessionStart）没有工具行可挂、也还没进
  // 活动汇总时的兜底（有汇总时 activeHook 本身就是其中一条 hook 活动，不再重复写）。
  const activeHook = view?.activeHook
  const hookAct = activeHook
    ? `running automation “${activeHook.name}” · ${fmtRun(Math.max(0, now - activeHook.startedAt))}`
    : undefined
  const waitingAct = waiting
    ? (summary?.top.needsUser ? summary.top : WAITING_ACTIVITIES[waiting])
    : undefined
  const top = waitingAct ?? summary?.top
  const actTip = top && summary && top === summary.top
    ? activityTooltip(summary.top, t, summary)
    : top
      ? activityTooltip(top, t)
      : undefined
  // 等待段的记账：结束的并进 pausedMs，正在等的那一段由 activeElapsed 扣掉
  const [pausedMs, setPausedMs] = useState(0)
  const waitStartRef = useRef<number | null>(null)
  useEffect(() => {
    if (waiting) {
      if (waitStartRef.current == null) waitStartRef.current = Date.now()
    } else if (waitStartRef.current != null) {
      setPausedMs((p) => settlePause(p, waitStartRef.current ?? undefined, Date.now()))
      waitStartRef.current = null
    }
  }, [waiting])
  const elapsed = activeElapsed({ now, startedAt, pausedMs, ...(waitStartRef.current != null ? { waitingSince: waitStartRef.current } : {}) })
  const calls = items.filter((b) => b.kind === 'tool').length

  // 内容在底部滚动：读的是最新几行，不是开头。
  // 必须 layout effect：post-paint 的 useEffect 会让重挂后的盒子先画在顶部
  // （scrollTop=0），下一帧才跳到底部 —— 切换时盒内上下跳的直接来源。
  //
  // 依赖是**尾部那一块**而不是 items 数组：盒内「加载更早」在顶部前插时
  // 尾部对象不变 → 不钉底（否则用户刚点开的内容立刻被拽走）。
  const tailBlock = tail ?? items[items.length - 1]
  const bodyRef = useRef<HTMLDivElement>(null)
  /* 用户是否还贴着盒内底部。点「加载更早」/上翻阅读时必须为 false：
     否则下一个 chunk 到达就把人从刚点开的内容拽回底部（盒内的按钮就白点了）。 */
  const stickRef = useRef(true)
  useLayoutEffect(() => {
    const el = bodyRef.current
    if (el && stickRef.current) el.scrollTop = el.scrollHeight
  }, [tailBlock])
  const onBodyScroll = () => {
    const el = bodyRef.current
    if (!el) return
    stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 48
  }

  const head = (
    <>
      {/* 等待时不转：状态脸给 'work'（在等一个外部回应），跑起来才是 'run' */}
      <Face state={waiting ? 'work' : 'run'} />
      <span className="lv-lbl">{waiting ? 'Waiting' : 'Working'}</span>
      <span className="lv-clock">{fmtRun(elapsed)}</span>
      <span className="lv-sep">·</span>
      <span className="lv-n">{calls} {calls === 1 ? 'call' : 'calls'}</span>
      <span className="lv-act" data-waiting={waiting ?? undefined} title={actTip}>
        {top ? (
          <>
            <ActivityRing activity={top} size={14} glyphSize={8} />
            <span className="lv-act-text">{activityText(top, t)}</span>
          </>
        ) : (
          <span className="lv-act-text">{hookAct ?? actOf(items)}</span>
        )}
      </span>
      {onToggle ? <FoldIcon open={open} /> : null}
    </>
  )
  return (
    <div className="cy-live" data-waiting={waiting ?? undefined} data-collapsed={!open || undefined}>
      {onToggle ? (
        <button
          type="button"
          className="cy-live-head cy-live-head-btn"
          aria-expanded={open}
          onClick={onToggle}
        >
          {head}
        </button>
      ) : (
        <div className="cy-live-head">{head}</div>
      )}
      {/* 只有头、没有内容（hook 在第一次 LLM 调用之前跑）或极简档收起时：不要画
          空的滚动区，46vh 的盒子会留下一段莫名其妙的空白。 */}
      {open && children ? (
        <div className="rt-work-body" ref={bodyRef} onScroll={onBodyScroll}>
          {children}
        </div>
      ) : null}
    </div>
  )
}
