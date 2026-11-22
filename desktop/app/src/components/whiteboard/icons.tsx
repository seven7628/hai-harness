// 白板自用图标：16 视口、描边风格，与右栏其它图标同一视觉重量（1.4px 描边、圆角端点）。
// 单独一份而不是塞进 components/icons.tsx：白板是独立页面，图标只服务它，避免动共享文件。
import type { ReactNode, SVGProps } from 'react'

interface IconProps extends SVGProps<SVGSVGElement> {
  size?: number
}

function Icon({ size = 16, children, ...rest }: IconProps & { children: ReactNode }) {
  return (
    <svg
      viewBox="0 0 16 16"
      width={size}
      height={size}
      fill="none"
      stroke="currentColor"
      strokeWidth={1.4}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
      {...rest}
    >
      {children}
    </svg>
  )
}

/** 右栏入口按钮用的网格图标（白板）。 */
export function GridIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <rect x="2.6" y="2.6" width="4.6" height="4.6" rx="1.2" />
      <rect x="8.8" y="2.6" width="4.6" height="4.6" rx="1.2" />
      <rect x="2.6" y="8.8" width="4.6" height="4.6" rx="1.2" />
      <rect x="8.8" y="8.8" width="4.6" height="4.6" rx="1.2" />
    </Icon>
  )
}

export function CursorIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M4.2 3.3 12 7.2l-3.4 1.2-1.2 3.4z" />
    </Icon>
  )
}

export function HandIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M5.9 7.6V4.5a.95.95 0 0 1 1.9 0v2.9" />
      <path d="M7.8 7.2V3.5a.95.95 0 0 1 1.9 0v3.7" />
      <path d="M9.7 7.4V4.4a.95.95 0 0 1 1.9 0v4.9c0 2.2-1.5 3.7-3.7 3.7S5.2 11.3 5.2 9.1v-.4l-1.3.9a.9.9 0 0 1-1.1-1.4L5.9 6" />
    </Icon>
  )
}

export function TextIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M4 4h8M8 4v8M6.2 12h3.6" />
    </Icon>
  )
}

export function CardIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <rect x="2.5" y="3.4" width="11" height="9.2" rx="1.7" />
      <path d="M5 6.4h6M5 9.4h3.8" />
    </Icon>
  )
}

export function NoteIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M3 3.6h7.2L13 6.4v6H3z" />
      <path d="M10.2 3.6v2.8H13" />
    </Icon>
  )
}

export function ShapeIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <rect x="3" y="3" width="10" height="10" rx="1.3" />
    </Icon>
  )
}

export function ArrowIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M3 8h9.4M9.6 5.1 12.5 8l-2.9 2.9" />
    </Icon>
  )
}

export function CommentIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M3.2 4.6a1.2 1.2 0 0 1 1.2-1.2h7.2a1.2 1.2 0 0 1 1.2 1.2v5a1.2 1.2 0 0 1-1.2 1.2H7.6L4.8 13v-2.2h-.4a1.2 1.2 0 0 1-1.2-1.2z" />
    </Icon>
  )
}

export function MoreIcon(p: IconProps) {
  return (
    <Icon {...p} strokeWidth={2.1}>
      <path d="M3.6 8h.01M8 8h.01M12.4 8h.01" />
    </Icon>
  )
}

export function SparkleIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M7 2.6l1.2 3 3 1.2-3 1.2L7 11l-1.2-3-3-1.2 3-1.2z" />
      <path d="M11.8 9.6l.6 1.5 1.5.6-1.5.6-.6 1.5-.6-1.5-1.5-.6 1.5-.6z" />
    </Icon>
  )
}

export function PlusIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M8 3.4v9.2M3.4 8h9.2" />
    </Icon>
  )
}

export function FitIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M3 6.2V3h3.2M9.8 3H13v3.2M13 9.8V13H9.8M6.2 13H3V9.8" />
    </Icon>
  )
}

export function ShareIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M8 2.4v7.8M5.3 5.1 8 2.4l2.7 2.7" />
      <path d="M3.4 9.2v3.4h9.2V9.2" />
    </Icon>
  )
}

export function CloseIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M4.2 4.2l7.6 7.6M11.8 4.2l-7.6 7.6" />
    </Icon>
  )
}

export function UndoIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M5.6 3.6 2.9 6.3l2.7 2.7" />
      <path d="M3 6.3h5.3a4 4 0 0 1 0 8H6" />
    </Icon>
  )
}

export function RedoIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="m10.4 3.6 2.7 2.7-2.7 2.7" />
      <path d="M13 6.3H7.7a4 4 0 0 0 0 8H10" />
    </Icon>
  )
}

export function CopyIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <rect x="5.4" y="5.4" width="8" height="8" rx="1.6" />
      <path d="M10.6 5.4V3.6A1.6 1.6 0 0 0 9 2H3.6A1.6 1.6 0 0 0 2 3.6V9a1.6 1.6 0 0 0 1.6 1.6h1.8" />
    </Icon>
  )
}

export function TrashIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M2.8 4.4h10.4M6 4.4V2.9h4v1.5M4.3 4.4l.7 8.2h6l.7-8.2" />
      <path d="M6.6 7v3.6M9.4 7v3.6" />
    </Icon>
  )
}

export function ChevronDownIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="m4 6.2 4 4 4-4" />
    </Icon>
  )
}

export function LockIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <rect x="3.4" y="7" width="9.2" height="6.2" rx="1.5" />
      <path d="M5.6 7V5.2a2.4 2.4 0 0 1 4.8 0V7" />
    </Icon>
  )
}
/**
 * 历史 / 时间线图标（Board 的版本 popover，P0-4）：时钟 + 逆时针回拨箭头。
 *
 * 为什么不用「撤销」那个弯箭头：撤销是"改回去一步"，历史是"看整条时间线"，
 * 两个动作在同一个顶栏里相邻，图标必须一眼能分开。
 */
export function HistoryIcon(p: IconProps) {
  return (
    <Icon {...p}>
      <path d="M2.9 8a5.1 5.1 0 1 0 1.6-3.7" />
      <path d="M2.6 2.9v2.6h2.6" />
      <path d="M8 5.1V8l2.1 1.3" />
    </Icon>
  )
}
