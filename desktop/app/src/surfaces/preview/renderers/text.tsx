// text 渲染器：纯文本 / 代码 / 等宽视图（原 FilePreview「最终文件」的最后那条分支）
//
// 所有权边界：**只负责把内容摆成代码面**，不读文件、不管分页、不管行号（行号是 shiki 的
// lineNumbersTransformer 产物，与对话区代码块共用同一实现）。
// html 的两条来源见 types.PreviewProps：文件面板传现成的（它自己要拿它当定位锚），
// 独立预览面板不传 → 这里自己算（同一份 useCodeHtml，不会两套配色）。
import { useCodeHtml } from '../useCodeHtml'
import type { PreviewProps } from '../types'

/**
 * 调用方给的 html 是否**真的可用**。
 *
 * 这里必须是「非空字符串」而不是「!= null」（2026-11 用户报障「点预览右侧看不到内容！」）：
 * 上游 `useCodeHtml` 在「还没来得及算」与「算失败了」两种情况下给的都是**空串**。旧判据
 * `html == null` 把空串当成「已提供」→ 本组件既不用它（空）也不再自己算（`enabled=false`）
 * → `.fp-code` 是一块彻底空白、连一句说明都没有的盒子。判据改成「有内容才算给了」，
 * 空串一律自算，自己那份失败时 useCodeHtml 还会降级成无高亮原文。
 */
export function hasProvidedHtml(html?: string): boolean {
  return typeof html === 'string' && html.length > 0
}

export default function TextPreview({ file, content, html }: PreviewProps) {
  const provided = hasProvidedHtml(html)
  const own = useCodeHtml(content, file.path, !provided)
  return <div className="fp-code" dangerouslySetInnerHTML={{ __html: provided ? (html as string) : own }} />
}
