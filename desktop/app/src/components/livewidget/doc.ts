// Live widget 的文档构建（86-live-widget-v2-plan.md §3.3 / §3.6 / 附录 A）：
//   · shell 文档（流式期，只挂一次）：baseCss + theme + 空 root/style + 探针；
//   · final 文档（settle）：模型原文 + CSP + base/theme + 探针（脚本此时才执行）。
// 以及 CSP 的计算（离线优先；font-src 只放行本地资产所在源）。
import { BASE_CSS } from './baseCss'
import { buildProbeScript } from './probe'
import { themeCss } from './tokenBridge'

/** CSP：默认全禁；inline script/style 放行（模型代码 + 探针）；网络一律禁。 */
export function cspContent(): string {
  let fontSrc = 'data:'
  try {
    if (typeof location !== 'undefined') {
      const origin = location.protocol === 'file:' ? 'file:' : location.origin
      if (origin && origin !== 'null') fontSrc += ' ' + origin
    }
  } catch {
    /* noop */
  }
  return (
    "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; " +
    `img-src data: blob:; media-src data: blob:; font-src ${fontSrc} hai-font:; ` +
    "connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'"
  )
}

export interface DocThemeInput {
  /** 'ink' = 深色（默认）；'paper' = 亮色（useResolvedTheme 的取值）。 */
  theme: 'ink' | 'paper'
  vars?: Record<string, string>
}

function headInject(theme: 'ink' | 'paper', vars?: Record<string, string>, complete = false): string {
  const dark = theme !== 'paper'
  // 完整文档（作者写了 <html>）：保留「作者自己的画布」——撤回宿主对 body 的底色/文字色
  // 与 color-scheme（老契约：作者假定白底时不能在深色主题下变成深底导致文字看不见）。
  // 片段：由宿主主题画布接管（body 底色/文字色来自 token）。
  const scope = complete
    ? `<style id="hai-doc">:root{color-scheme:revert}body{background:revert;color:revert;margin:revert;padding:revert}</style>`
    : ''
  return (
    `<meta http-equiv="Content-Security-Policy" content="${cspContent()}">` +
    `<style id="hai-base">${BASE_CSS}</style>` +
    `<style id="hai-theme">${themeCss(dark, vars)}</style>` +
    scope +
    `<style id="hai-theme-vars"></style>`
  )
}

/** 流式壳：只挂一次，不含任何模型脚本；root 先 inert。 */
export function buildShellDoc(theme: 'ink' | 'paper'): string {
  return (
    `<!doctype html><html data-hai-streaming="1"><head><meta charset="utf-8">` +
    headInject(theme) +
    `<style id="hai-style"></style></head><body><div id="hai-root" inert></div>` +
    buildProbeScript({ streaming: true }) +
    `</body></html>`
  )
}

/** settle 的最终文档：模型原文（含脚本，脚本此时才执行）+ 注入。 */
export function buildFinalDoc(code: string, opts: { uiId: string; theme: 'ink' | 'paper'; vars?: Record<string, string> }): string {
  const src = typeof code === 'string' ? code : ''
  const complete = /<html[\s>]/i.test(src)
  let doc = complete ? src : `<!doctype html><html><head><meta charset="utf-8"></head><body>${src}</body></html>`
  // 探针必须**先于模型脚本**执行（模型脚本常直接用 `window.hai`）→ 注入 head，而不是
  // 放在 </body> 前（那会排在模型自己的 <script> 后面）。探针自身对 body 缺失是容错的。
  const inject = headInject(opts.theme, opts.vars, complete) + buildProbeScript({ uiId: opts.uiId })
  if (/<head[^>]*>/i.test(doc)) {
    doc = doc.replace(/<head[^>]*>/i, (m) => m + inject)
  } else {
    doc = doc.replace(/<html[^>]*>/i, (m) => `${m}<head>${inject}</head>`)
  }
  return doc
}
