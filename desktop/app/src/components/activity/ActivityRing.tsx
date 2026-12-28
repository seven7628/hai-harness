import type { ReactNode } from 'react'
import { activityState, type Activity, type ActivityState } from '../../lib/agentActivity'
import { ActivityGlyph } from './ActivityGlyph'

// 活动指示器：外环 = 状态（运行靛蓝旋转 / 等用户琥珀静止 / 重试朱红旋转），
// 内嵌字形 = 正在做什么（Bash / 读文件 / 思考…）。
//
// 视觉规则来自 docs/icon-research/README.md：
//   · 环只画弧（28% 旋转 1.6s linear；等待 72% 静止），无呼吸光晕/二级动画；
//   · 颜色只来自设计令牌（--indigo / --ochre / --crimson），字形统一 --ink-2；
//   · prefers-reduced-motion 时停转，保留 12 点方向的静态弧；
//   · 只做 transform 动画（GPU 友好）。
//
// 三种用法：
//   · 行内小环（左栏 / 树节点）：<ActivityRing activity size={16} label={...} />
//   · 条内（运行条 / LivePanel）：size 20 + glyphSize 11，decorative（旁边有文字）
//   · 头像环（Hub）：size 56 + children=头像 + badge + 18px 角标字形
export interface ActivityRingProps {
  activity: Pick<Activity, 'glyph' | 'needsUser' | 'kind'>
  /** 外径（px） */
  size?: number
  /** 中心字形尺寸；缺省按外径自动取（16→9 / 20→11 / 28→14） */
  glyphSize?: number
  /** 覆盖默认状态推导（极少用） */
  state?: ActivityState
  /** 无障碍名 / title；不传则视为装饰性（aria-hidden），由旁边文案承担语义 */
  label?: string
  /** 隐藏中心字形（只画环） */
  showGlyph?: boolean
  /** 环内放自定义内容（如 Hub 头像） */
  children?: ReactNode
  /** 在右下角挂一个字形角标（配合 children 用） */
  badge?: boolean
  className?: string
}


export function ActivityRing({
  activity,
  size = 16,
  glyphSize,
  state,
  label,
  showGlyph = true,
  children,
  badge = false,
  className,
}: ActivityRingProps) {
  const st = state ?? activityState(activity)
  const gs = glyphSize ?? (size >= 48 ? 18 : size >= 26 ? Math.round(size * 0.5) : size >= 20 ? 11 : 9)
  const pxStroke = size >= 48 ? 2.6 : size >= 26 ? 2 : size <= 12 ? 1.25 : 1.5
  const userStroke = (pxStroke * 24) / Math.max(1, size)
  const cls = `activity-ring${className ? ` ${className}` : ''}`
  const a11y = label ? { role: 'img', 'aria-label': label, title: label } : { 'aria-hidden': true as const }
  return (
    <span
      className={cls}
      data-state={st}
      style={{ width: size, height: size }}
      {...a11y}
    >
      <svg className="activity-ring-svg" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
        <circle className="activity-ring-track" cx="12" cy="12" r="10" fill="none" strokeWidth={userStroke} />
        <circle
          className="activity-ring-arc"
          cx="12"
          cy="12"
          r="10"
          fill="none"
          strokeWidth={userStroke}
          pathLength={100}
          transform="rotate(-90 12 12)"
        />
      </svg>
      {children ? (
        <span className="activity-ring-content">{children}</span>
      ) : showGlyph ? (
        <span className="activity-ring-glyph">
          <ActivityGlyph glyph={activity.glyph} size={gs} />
        </span>
      ) : null}
      {badge && (
        <span className="activity-ring-badge" style={{ width: gs + 8, height: gs + 8 }}>
          <ActivityGlyph glyph={activity.glyph} size={gs} />
        </span>
      )}
    </span>
  )
}
