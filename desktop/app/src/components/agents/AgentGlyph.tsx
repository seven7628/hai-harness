// AgentGlyph —— 智能体身份图标（单色 currentColor，viewBox 0 0 16 16）。
//
// 规范（docs/EXTERNAL_AGENT_AND_ACP_PLAN_2026-12-28.md §6.3）：
//   · 16×16 单色（深浅主题自动适配），不内嵌品牌色；图标**从不单独承载身份** ——
//     调用点必须同时给出名称文字 +「外部」pill（见 ExternalAgentBadge / 各卡片 label）。
//   · 认不出的自定义 agent → 中性 monogram 方块（--paper-2 底 + --ink-2 字，不用彩虹色）。
//   · aria-hidden：读屏的可访问名来自旁边的名称文字（图标本身不报名字）。
//
// 这里不 import .svg 文件（项目没有 svgr）：每个 glyph 是一段内联 JSX，逐一维护。
import type { ReactElement } from 'react'
import { agentGlyphKey, agentMonogram } from '../../lib/externalAgents'
import type { AgentGlyphKey } from '../../lib/externalAgents'

export interface AgentGlyphProps {
  /** 智能体 id（也接受内置 glyph 键，如 'hai' / 'codex'）。 */
  id: string
  /** 显示名（monogram 兜底用；同时让调用点的可访问名有据可依）。 */
  name?: string
  /** 可选 icon 字段（bridge 配置里的 icon，优先于 id 归一）。 */
  icon?: string
  size?: number
  className?: string
}

const GLYPHS: Record<AgentGlyphKey, ReactElement> = {
  // HAI：实心 H 标记（与品牌字标同一识别物，不画整幅 wordmark）
  hai: (
    <path
      fill="currentColor"
      stroke="none"
      d="M3.8 3.2h1.7v3.6h5V3.2h1.7v9.6h-1.7V8.5h-5v4.3H3.8z"
    />
  ),
  // Claude：放射状星芒（8 条射线，圆头）
  claude: (
    <>
      <path d="M8 2.1v3.7M8 10.2v3.7M2.1 8h3.7M10.2 8h3.7" />
      <path d="M3.9 3.9 6.3 6.3M9.7 9.7l2.4 2.4M12.1 3.9 9.7 6.3M6.3 9.7l-2.4 2.4" />
    </>
  ),
  // Codex：六边形 + 终端提示符（代码执行型智能体）
  codex: (
    <>
      <path d="M8 1.9 13.3 4.9v6.2L8 14.1 2.7 11.1V4.9z" />
      <path d="M6.1 6.5 8.2 8 6.1 9.5" />
      <path d="M8.8 10.1h2.2" />
    </>
  ),
  // Antigravity：星球 + 轨道弧（反重力）
  antigravity: (
    <>
      <circle cx="8" cy="9.4" r="3.3" />
      <path d="M3.2 4.6c2.4-1.7 7.2-1.5 9.6.4" />
      <path d="M11.2 3.2v2.1h-2.1" />
    </>
  ),
  // DSH（DeepSeek Harness）：D 字 + 底部水波
  dsh: (
    <>
      <path d="M3.6 3.6h3.2a4.1 4.1 0 0 1 0 7.4H3.6z" />
      <path d="M2.4 13.2c1.1-.8 2.2-.8 3.3 0s2.2.8 3.3 0 2.2-.8 3.3 0 1.9.7 2.9.1" />
    </>
  ),
  // Gemini：四芒星
  gemini: (
    <path
      fill="currentColor"
      stroke="none"
      d="M8 1.5c.5 3.2 2.6 5.3 5.8 6.5-3.2 1.2-5.3 3.3-5.8 6.5-.5-3.2-2.6-5.3-5.8-6.5C5.4 6.8 7.5 4.7 8 1.5z"
    />
  ),
  // OpenCode：圆角终端框 + 提示符
  opencode: (
    <>
      <rect x="2.1" y="2.6" width="11.8" height="10.8" rx="2.2" />
      <path d="M5.3 6.1 7.4 8l-2.1 1.9" />
      <path d="M8.7 10h2.3" />
    </>
  ),
  // Cursor：指针箭头（实心）
  cursor: (
    <path
      fill="currentColor"
      stroke="none"
      d="M4 2.1c0-.6.6-.9 1.1-.6l7.4 5.2c.5.3.4 1.1-.2 1.2l-3.2.6 1.4 3.4c.2.5-.1 1-.6 1.2l-.7.3c-.5.2-1 0-1.2-.5L6.6 9.7l-2 1.8c-.4.4-1.1.1-1.1-.5z"
    />
  ),
  // Copilot：护目镜（两镜片）
  copilot: (
    <>
      <rect x="2.3" y="4.4" width="11.4" height="7.2" rx="3.4" />
      <circle cx="6" cy="8" r="1.15" fill="currentColor" stroke="none" />
      <circle cx="10" cy="8" r="1.15" fill="currentColor" stroke="none" />
    </>
  ),
  // 通用外部智能体：外链（盒子 + 右上箭头）
  external: (
    <>
      <path d="M9 2.4h4.6V7" />
      <path d="M13.6 2.4 7.5 8.5" />
      <path d="M11.4 9.4v2.8c0 .8-.6 1.4-1.4 1.4H3.8c-.8 0-1.4-.6-1.4-1.4V5.6c0-.8.6-1.4 1.4-1.4h2.8" />
    </>
  ),
}

/** 智能体图标：内置 glyph 或中性 monogram 方块（组件永远 aria-hidden）。 */
export function AgentGlyph({ id, name, icon, size = 14, className = '' }: AgentGlyphProps) {
  // 归一判据在 lib（icon 优先、其次 id）；认不出 → monogram 方块。
  const key = agentGlyphKey({ id, ...(icon ? { icon } : {}) })
  if (key) {
    return (
      <svg
        width={size}
        height={size}
        viewBox="0 0 16 16"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
        className={`agent-glyph ${className}`.trim()}
        aria-hidden="true"
        focusable="false"
        data-agent-glyph={key}
      >
        {GLYPHS[key]}
      </svg>
    )
  }
  return (
    <span
      className={`agent-glyph agent-glyph-mono ${className}`.trim()}
      style={{ width: size, height: size, fontSize: Math.max(7, Math.round(size * 0.5)) }}
      aria-hidden="true"
      data-agent-glyph="monogram"
    >
      {agentMonogram(name, id)}
    </span>
  )
}

export default AgentGlyph
