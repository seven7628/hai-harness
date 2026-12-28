import { ActivityRing } from '../components/activity/ActivityRing'
import { useT } from '../i18n'
import { activityTooltip, type ActivitySummary } from '../lib/agentActivity'

// Hub 内的活动芯片（左栏行 / 会话头 / 群成员条共用）：环 = 状态，文字 = 正在做什么。
//
// 环是装饰性的（ActivityRing 不传 label → aria-hidden）：旁边就是活动文字，重复朗读
// 只会吵。title 给完整 tooltip（含并发 +N，口径见 lib/agentActivity.activityTooltip）；
// 视觉截断交给 hub.css 的 ellipsis（窄栏/手机不撑破行）。
export interface HubActivityChipProps {
  summary: ActivitySummary
  /** 环外径（左栏 16 / 头部 18–20） */
  size?: number
  /** true = 短标签（activity.*.short）；false = 完整动词 */
  short?: boolean
  /** 是否显示参数摘要（detail） */
  detail?: boolean
  /** 根节点 class（左栏传 hub-preview，沿用既有字号/截断/布局口径） */
  className?: string
}

export default function HubActivityChip({
  summary,
  size = 16,
  short = true,
  detail = true,
  className,
}: HubActivityChipProps) {
  const t = useT()
  const { top } = summary
  const label = t(short ? top.shortKey : top.labelKey)
  const detailText = detail ? (top.detail ?? '') : ''
  const tip = activityTooltip(top, t, summary)
  return (
    <span
      className={`hub-activity-chip${className ? ` ${className}` : ''}`}
      title={tip}
      data-activity-kind={top.kind}
    >
      <ActivityRing activity={top} size={size} />
      <span className="hub-activity-chip-text">
        <span className="hub-activity-label">{label}</span>
        {detailText ? <span className="hub-activity-detail">{detailText}</span> : null}
      </span>
    </span>
  )
}
