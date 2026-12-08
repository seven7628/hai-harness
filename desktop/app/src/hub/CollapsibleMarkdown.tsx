import type { ReactNode } from 'react'
import CollapsibleBody from '../components/collapse/CollapsibleBody'
import { Markdown } from '../components/markdown'
import { PROMPT_MAX_LINES, PROMPT_MIN_EXTRA_LINES } from '../lib/collapse'

// Hub 消息正文的「超长限高 + 查看完整详情」入口。壳本身在 components/collapse/
// CollapsibleBody.tsx —— 会话页的用户块用的也是同一个壳，两面的差别只有阈值：
//
//   · answer（智能体回答）：长期口径是**按像素**封顶 420px。回答是这一屏的正文，
//     收得太早会把「读到一半的答案」截断；420 是既有口径，不动。
//   · prompt（用户输入）：按**行**折（lib/collapse.ts 的 PROMPT_MAX_LINES）。
//     用户的消息是「我知道我发了什么」，2~18 行的长度里，420px 只在大段粘贴时
//     才触发；改成行数口径后，十几行的长 prompt 也会收起来，但 ≤11 行一律不折，
//     不会为一段普通输入多出一个按钮。
//
// 为什么是壳而不是改 Markdown：Markdown 是全局组件（叙述区、文件预览、产物弹窗
// 都在用），「消息太长要收起」只是消息区的产品口径，不能下沉成全局语义。
// 这里只包一层，正文仍是同一个 <Markdown>，html 围栏照旧走 HtmlPreviewBlock。

/** 智能体回答的折叠阈值（px）：正文实际高度**高于**它才折叠（419/420 不折，421 折）。
 *  max-height 也取这个值（由 CollapsibleBody 内联下发），CSS 里不再写死数字。 */
export const COLLAPSE_HEIGHT = 420

export default function CollapsibleMarkdown({
  text,
  streaming = false,
  className = '',
  ariaLabel,
  renderMention,
  variant = 'answer',
}: {
  text: string
  /** 流式增长中：不折叠（高度每帧都在变），也不测量。 */
  streaming?: boolean
  className?: string
  /** 触发按钮的无障碍名字（通常是作者名）：一屏有多条折叠消息时能分清是哪一条。 */
  ariaLabel?: string
  /** 群消息的 @ 徽章渲染器，原样透传给 Markdown（DM 不传）。 */
  renderMention?: (id: string, children: ReactNode) => ReactNode
  /** answer = 智能体回答（按像素封顶）；prompt = 人写的那句话（按行折叠）。 */
  variant?: 'answer' | 'prompt'
}) {
  // 空正文不渲染壳：只有附件的消息不该多出一块空白。
  if (text.trim().length === 0) return null
  const byPrompt = variant === 'prompt'
  return (
    <CollapsibleBody
      className={className}
      ariaLabel={ariaLabel}
      streaming={streaming}
      maxLines={byPrompt ? PROMPT_MAX_LINES : undefined}
      maxHeightPx={byPrompt ? undefined : COLLAPSE_HEIGHT}
      minExtraLines={byPrompt ? PROMPT_MIN_EXTRA_LINES : 0}
      // 人写的那句话按 ⏎ 分行的意思要留到弹窗里（见 collapse.css 的 .cm-pre）。
      fullClassName={byPrompt ? 'cm-pre' : ''}
      // 弹窗**不传** streaming：能点开「完整内容」说明这条消息已经落定，
      // 这里要的是整段渲染（也不会出现流式骨架/分片）。
      full={<Markdown text={text} renderMention={renderMention} />}
    >
      {/* streaming 必须透传：它决定 Markdown 的分片解析路径、缓存 key，以及
          html 围栏渲染 iframe 还是「正在生成」骨架。吞掉它 = 流式正文按整段
          重解析 + 半截 HTML 直接挂 iframe（见 markdown.tsx 的 HtmlPreviewBlock 注释）。 */}
      <Markdown text={text} streaming={streaming} renderMention={renderMention} />
    </CollapsibleBody>
  )
}
