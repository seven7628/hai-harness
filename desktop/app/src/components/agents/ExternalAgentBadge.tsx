// ExternalAgentBadge —— 外部智能体的可复用身份展示（**图标从不单独表意**）。
//
// 三个变体：
//   · full   = [glyph] 名称 +「外部」胶囊（设置页 / 选择器 / 会话头）
//   · pill   = 只要「外部」胶囊（标签里已经包含名称的地方：任务卡、树、审批卡标题行）
//   · inline = [glyph] 名称（不再重复胶囊，例如已在外层给出胶囊的场合）
//
// 「外部」胶囊是中性样式（--paper-2 底 + --ink-line 边框 + --ink-3 文字，12px sentence case），
// 与「运行中 / 失败」等语义状态色分属两类，不混用（§6.3）。
import { useT } from '../../i18n'
import { agentDisplayName } from '../../lib/externalAgents'
import { AgentGlyph } from './AgentGlyph'

export type ExternalAgentBadgeVariant = 'full' | 'pill' | 'inline'

export interface ExternalAgentBadgeProps {
  agentId: string
  /** 显示名；缺省回退 agentId（调用方通常会从 store 的 externalAgents 查好传入）。 */
  name?: string
  /** 可选 icon 字段（传给 AgentGlyph 归一）。 */
  icon?: string
  variant?: ExternalAgentBadgeVariant
  size?: number
  className?: string
}

export function ExternalAgentBadge({
  agentId,
  name,
  icon,
  variant = 'full',
  size = 13,
  className = '',
}: ExternalAgentBadgeProps) {
  const t = useT()
  const label = agentDisplayName({ id: agentId, name })
  const pill = <span className="ext-agent-pill">{t('externalAgents.badge')}</span>
  if (variant === 'pill') {
    return <span className={`ext-agent-pill-wrap ${className}`.trim()}>{pill}</span>
  }
  const glyph = <AgentGlyph id={agentId} name={label} {...(icon ? { icon } : {})} size={size} className="ext-agent-glyph" />
  if (variant === 'inline') {
    return (
      <span className={`ext-agent-inline ${className}`.trim()}>
        {glyph}
        <span className="ext-agent-name">{label}</span>
      </span>
    )
  }
  return (
    <span className={`ext-agent-badge ${className}`.trim()}>
      {glyph}
      <span className="ext-agent-name">{label}</span>
      {pill}
    </span>
  )
}

export default ExternalAgentBadge
