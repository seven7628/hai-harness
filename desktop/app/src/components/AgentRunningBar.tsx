import { memo } from 'react'
import { useAppStore, mainRunActive } from '../store/useAppStore'
import { useClock } from '../lib/useNow'
import { fmtRun } from './ui'
import { useT } from '../i18n'
import { agentRunStateFromView } from '../lib/agentTree'
import type { ViewAgentBlock, ViewRunNode } from '../lib/agentTree'
import { activityText, activityTooltip, deriveScopeActivity, deriveSessionActivity } from '../lib/agentActivity'
import { ActivityRing } from './activity/ActivityRing'

// AgentRunningBar：输入框上方的「Agent 正在做什么」状态条。
//
// 作用域与 Composer 的停止按钮同源：
//   · 主会话视图 → mainRunActive（顶层 run running，且未被用户中断）；
//   · 子会话视图 → **那个子 agent 当前这一轮**的 running/startedAt（agentRunStateFromView）。
//
// 2026-11 用户报障：切到子智能体后，这条仍显示主 Session 的「Agent 运行中 36s」。
// 旧实现只读 mainRunActive，子会话复用了同一个 Composer，于是把主会话的运行态也带进来了。
// 子会话不是主会话的附庸：它没在跑就不显示这条，在跑就只显示它自己的时长。
//
// 文案 / 图标来自共享活动模型（lib/agentActivity）：环 = 状态（运行靛蓝 / 等你琥珀 / 重试朱红），
// 字形 + 文案 = 正在做什么（运行 Python · pytest -q / 读取文件 · app.ts …）。完整活动与
// 「+N 项进行中」在 title 上。
// inline：把这条状态条交给**输入框上沿那一行**的左槽（待办页签在右槽，同一行）。
// 只改布局（左对齐、20px、不居中），语义/DOM/aria 一个字节都没动 —— 运行状态该有的
// role=status、data-agent-scope、计时来源都不变，变的只是它站哪一行。
export const AgentRunningBar = memo(function AgentRunningBar({ inline = false }: { inline?: boolean } = {}) {
  const view = useAppStore((s) => (s.activeSessionId ? s.views[s.activeSessionId] : undefined))
  const focused = useAppStore((s) => s.focusedAgent)
  const t = useT()
  // 主会话：mainRunActive + 顶层 run 的 startedAt。
  const mainActive = mainRunActive(view) && !view?.aborted
  // 子会话：按 taskId 解析当前 run（agent_resume 后 focused.runId 可能过期）。
  const sub = focused && view
    ? agentRunStateFromView(
        [...view.blocks, ...(view.agentDetached ?? [])].filter((b) => b.kind === 'agent') as ViewAgentBlock[],
        view.runNodes as ViewRunNode[],
        focused,
      )
    : undefined
  const active = focused ? Boolean(sub?.running) : mainActive
  const startAt = focused
    ? sub?.startedAt
    : view?.runNodes.find((n) => n.kind === 'run' && !n.parentId && n.status === 'running')?.startedAt
  const desktopTool = focused ? undefined : view?.desktopTool // 子会话的 computer_* 不在这里冒充主会话
  const live = useClock(startAt, active)
  if (!active) return null

  // 当前活动：主会话聚合全部并发（主 run + 子 run + 等待态 + hook）；聚焦子会话只看那个 run 子树。
  const summary = focused
    ? deriveScopeActivity(view, sub?.runId ?? focused.runId)
    : deriveSessionActivity(view)
  const top = summary?.top
  const full = top
    ? activityText(top, t)
    : desktopTool ? t('composer.runningDesktop') : t('composer.running')
  // 短档只留短活动名（含 desktop：安全相关信号不降级，仍说「操作桌面」）
  const short = top
    ? activityText(top, t, { short: true, detail: false })
    : t(desktopTool ? 'composer.runningDesktopShort' : 'composer.runningShort')
  const tip = top && summary ? activityTooltip(top, t, summary) : full
  // 两档文案都在 DOM 里，由容器宽度决定显示哪一个（index.css 的 @container composer-strip）：
  // 宽档说清「在做什么」，窄档只回答「还在跑吗 + 是什么事」—— 两段都 nowrap，任何宽度不会被拆成竖字。
  return (
    <div
      className={inline ? 'agent-running-bar inline' : 'agent-running-bar'}
      role="status"
      aria-live="polite"
      aria-label={top ? tip : t('composer.runningAria')}
      title={tip}
      data-agent-scope={focused ? 'subagent' : 'main'}
      data-agent-task={sub?.taskId || focused?.taskId || focused?.nodeId || undefined}
    >
      {top ? (
        <ActivityRing activity={top} size={16} glyphSize={9} />
      ) : (
        <span className="agent-running-dot" aria-hidden="true" />
      )}
      <span className="agent-running-label">
        <span className="agent-running-label-full">{full}</span>
        <span className="agent-running-label-short">{short}</span>
      </span>
      {startAt != null && <span className="agent-running-ms mono">{fmtRun(live)}</span>}
    </div>
  )
})
