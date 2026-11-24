// text 渲染器：纯文本 / 代码 / 等宽视图（原 FilePreview「最终文件」的最后那条分支）
//
// 所有权边界：**只负责把内容摆成代码面**，不读文件、不管分页、不管行号（行号是 shiki 的
// lineNumbersTransformer 产物，与对话区代码块共用同一实现）。
// html 的两条来源见 types.PreviewProps：文件面板传现成的（它自己要拿它当定位锚），
// 独立预览面板不传 → 这里自己算（同一份 useCodeHtml，不会两套配色）。
import { hasProvidedHtml, useCodeHtml } from '../useCodeHtml'
import type { PreviewProps } from '../types'

export default function TextPreview({ file, content, html }: PreviewProps) {
  // 判据见 hasProvidedHtml：空串 = 上游「还没算好 / 算失败」，必须自己算 —— 否则整块空白。
  const provided = hasProvidedHtml(html)
  const own = useCodeHtml(content, file.path, !provided)
  return <div className="fp-code" dangerouslySetInnerHTML={{ __html: provided ? (html as string) : own }} />
}
