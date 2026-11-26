// 文本渲染器的 shiki 高亮（**唯一实现**：文件面板与独立预览面板共用）
//
// 为什么抽成 hook：同一段高亮本来只在 FilePreview 里算一次（附加用途是「定位到读过的行」的
// 就绪信号）。R08a 把纯文本路径搬进渲染器后，两条路都需要同一份产物 —— 各写一遍必然漂移
// （实测过的代价：右侧栏预览曾经在「外观 → 代码主题」切换时纹丝不动，就是因为依赖数组里
// 只有亮/暗、没有具体主题名，见下面 codeTheme 的注释）。
import { useEffect, useState } from 'react'
import { codeToHtml, plainCodeHtml } from '../../components/highlight'
import { useResolvedTheme } from '../../lib/useTheme'
import { useAppearance } from '../../lib/appearance'
import { langFromPath } from '../../lib/codeLang'

/**
 * 调用方给的 html 是否**真的可用**（text 渲染器的判据，见该文件的使用点）。
 *
 * 必须是「非空字符串」而不是「!= null」（2026-11 用户报障「点预览右侧看不到内容！」）：
 * 上游 useCodeHtml 在「还没来得及算」与「算失败了」两种情况下给的都是**空串**。
 * 按 `!= null` 判会把空串当成「已提供」→ 渲染器既不用它（空）也不再自己算 → `.fp-code`
 * 是一块彻底空白、连一句说明都没有的盒子。空串一律当「没给」，让下游自算（失败还会降级）。
 */
export function hasProvidedHtml(html?: string): boolean {
  return typeof html === 'string' && html.length > 0
}

/**
 * content → 高亮 HTML（'' = 还没好 / 不需要）。
 *
 * `enabled=false` 时不启动高亮（渲染器已从调用方拿到现成 html，或该文件是二进制）。
 * 依赖里的 `codeTheme` 不是摆设：高亮结果是**字符串**，不像 CSS 变量会自动跟着主题走，
 * 「外观 → 代码主题」改到同侧另一个主题时必须重算一次（见文件顶部注释）。
 */
export interface CodeHtmlOptions {
  /** 行号 gutter 是否由 shiki transformer 生成（默认 true：文件/最终文件视图）。 */
  lineNumbers?: boolean
  /** 防抖毫秒：编辑器逐键输入时用 ~180ms，预览传 0（内容不变，没必要等）。 */
  debounceMs?: number
  /** shiki <pre> 的 tabindex；编辑器高亮层传 false（不可交互，不该进 Tab 序列）。 */
  tabindex?: number | false
}

export function useCodeHtml(
  content: string | undefined,
  path: string | undefined,
  enabled = true,
  opts?: CodeHtmlOptions,
): string {
  const resolved = useResolvedTheme()
  const ap = useAppearance()
  const codeTheme = resolved === 'paper' ? ap.codeThemeLight : ap.codeThemeDark
  const lineNumbers = opts?.lineNumbers ?? true
  const debounceMs = opts?.debounceMs ?? 0
  const tabindex = opts?.tabindex ?? 0
  const [html, setHtml] = useState('')
  useEffect(() => {
    let alive = true
    if (!enabled || content == null) { setHtml(''); return }
    // 换内容先清空：上一份高亮是**另一段文本**，留在屏上会和新文本错位（编辑器把 textarea
    // 文字设为透明后，错位的色块比没有高亮更难读）。调用方用 plainCodeHtml 兜住这段空窗。
    setHtml('')
    const run = () => {
      void codeToHtml(content, langFromPath(path ?? ''), resolved, lineNumbers, undefined, tabindex)
        .then((h) => { if (alive) setHtml(h) })
        // 高亮失败（shiki 初始化/主题载入失败）→ 退成**无高亮原文**。
        // 空白是不可接受的失败态：文件内容明明已经读到（行数都显示了），面板却一个字都没有，
        // 用户只会认为「预览坏了」。降级后至少能读、能搜、能复制（见 plainCodeHtml 的注释）。
        .catch(() => { if (alive) setHtml(plainCodeHtml(content)) })
    }
    if (debounceMs > 0) {
      const timer = setTimeout(run, debounceMs)
      return () => { alive = false; clearTimeout(timer) }
    }
    run()
    return () => { alive = false }
  }, [enabled, content, path, resolved, codeTheme, lineNumbers, debounceMs, tabindex])
  return html
}
