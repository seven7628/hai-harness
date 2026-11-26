import type { Highlighter, ShikiTransformer } from 'shiki'
import type { ElementContent } from 'hast'
import type { ResolvedTheme } from '../lib/useTheme'
import { codeThemeOf } from '../lib/appearance'

// shiki 按需加载单例：首次出现代码块时才动态 import 并初始化语法集，
// 避免初始 bundle 拖入全部语言（shiki 本体 + 语法解析器较大，走独立 chunk）。
// 预载两套默认主题（亮 one-light / 暗 github-dark）让首屏不为高亮等第二次往返；
// 其余主题在**外观设置里被选中时**用 loadTheme() 现载（见 codeToHtml 的 ensureTheme）。
const DEFAULT_THEMES = ['one-light', 'github-dark'] as const
const LANGS = [
  'go',
  'typescript',
  'tsx',
  'javascript',
  'jsx',
  'json',
  'yaml',
  'sql',
  'python',
  'rust',
  'html',
  'css',
  'vue',
  'vue-html',
  'markdown',
  'diff',
  'shellscript', // shiki 归一化 bash → shellscript
]

let p: Promise<Highlighter> | null = null

/**
 * Response.prototype.bytes 的兼容垫片（**必须在 import('shiki') 之前安装**）。
 *
 * shiki 的 Oniguruma wasm 入口在**模块顶层**执行
 * `new Response(new Blob([...]).stream().pipeThrough(new DecompressionStream('gzip'))).bytes()`。
 * Electron 33（Chromium 130）还没有 `Response.prototype.bytes` —— 实测其为 undefined，
 * 顶层调用直接抛 `TypeError: (intermediate value).bytes is not a function`，`import('shiki')`
 * 被拒；调用方的 catch 把每一块代码都降级成 `plainCodeHtml`，表现就是「语法高亮从来没有生效」。
 * 浏览器（新版 Chromium）自带这个方法，所以浏览器探针全绿、只有桌面端是坏的 —— 这正是
 * 2026-11 用户报障「没有对代码文件进行有效的渲染」的根因之一。
 *
 * 垫片只做一件事：arrayBuffer → Uint8Array（与标准语义一致）。幂等，不改已有实现。
 */
export function ensureResponseBytes(): void {
  if (typeof Response === 'undefined') return
  const proto = Response.prototype as unknown as { bytes?: () => Promise<Uint8Array> }
  if (typeof proto.bytes === 'function') return
  proto.bytes = function bytes(this: Response): Promise<Uint8Array> {
    return this.arrayBuffer().then((b) => new Uint8Array(b))
  }
}

function get(): Promise<Highlighter> {
  // 初始化失败 **不缓存**（与 surfaces/preview/loader.ts 的「失败不缓存」同一口径）。
  // 2026-11 用户报障「点预览右侧看不到内容」：这条 promise 一旦被缓存成 rejected，
  // 本场会话里**每一次**高亮都会走 catch 外的静默路径（调用方只挂 then），
  // 表现就是所有代码面（右栏文件预览、对话里的代码块）永久空白、且没有任何提示。
  // 一次 chunk 加载失败（dev 重建后旧的 hash 404）不该让整场会话失去代码渲染。
  if (!p) {
    // 先垫，后 import：wasm-inlined 的顶层调用发生在 import 求值那一刻。
    ensureResponseBytes()
    p = import('shiki')
      .then((m) => m.createHighlighter({ langs: LANGS, themes: [...DEFAULT_THEMES] }))
      .catch((e: unknown) => {
        p = null // 下次调用重新 import + 初始化
        throw e
      })
  }
  return p
}

// 主题名可能来自 localStorage（形状校验已做，但名字不一定被当前 shiki 版本认识）：
// 未知名字退回该主题的默认，避免 codeToHtml 直接抛错把代码块打回无高亮。
// 语言同理：LANGS 只是**首屏常用集**。codeLang.ts 能识别几十种扩展名，逐种塞进
// createHighlighter 会让首次高亮把整本语法书都载进来；这里按需 loadLanguage，
// 未知 id（shiki 没收录）回退 text —— 有等宽样式与主题前景色，只是没有语法色。
async function ensureLang(h: Highlighter, lang: string): Promise<string> {
  if (!lang || lang === 'text') return 'text'
  const loaded = h.getLoadedLanguages() as string[]
  if (loaded.includes(lang)) return lang
  try {
    await h.loadLanguage(lang as never)
    return lang
  } catch {
    return 'text'
  }
}

async function ensureTheme(h: Highlighter, name: string, fallback: string): Promise<string> {
  const loaded = h.getLoadedThemes() as string[]
  if (loaded.includes(name)) return name
  try {
    await h.loadTheme(name as never)
    return name
  } catch {
    if (loaded.includes(fallback)) return fallback
    await h.loadTheme(fallback as never).catch(() => { /* 默认主题也载不动：交给 shiki 抛原始错误 */ })
    return fallback
  }
}

// codeToHtml 高亮单段代码；未知语言回退 text（无高亮，纯样式）。
// resolved 主题由调用方经 useResolvedTheme() 传入（代码块需随主题切换重渲）。
// lineNumbers 为 true 时每行加行号 gutter（对话代码块与右侧文件栏共用同一实现，
// 与 `file_path:line_number` 引用契约对齐——行号即文件中真实行号）。
// themeOverride 供外观设置里的主题预览卡指定具体主题（不吃全局偏好）。
export async function codeToHtml(
  code: string,
  lang: string,
  resolved: ResolvedTheme = 'ink',
  lineNumbers = false,
  themeOverride?: string,
  tabindex: number | false = 0,
): Promise<string> {
  const h = await get()
  const safe = await ensureLang(h, lang)
  const fallback = resolved === 'paper' ? 'one-light' : 'github-dark'
  const theme = await ensureTheme(h, themeOverride ?? codeThemeOf(resolved), fallback)
  return h.codeToHtml(code, {
    lang: safe,
    theme,
    // 编辑器高亮层传 false：它 aria-hidden 且不可交互，不能进 Tab 序列（否则焦点会停在
    // 一层看不见的 <pre> 上）；预览/对话代码块保留 0，让键盘能聚焦后滚动。
    tabindex,
    transformers: lineNumbers ? [lineNumbersTransformer] : [],
  })
}

/**
 * 无高亮的兜底 HTML：原文按行包成 `<pre class="shiki fp-plain">`，逐行转义。
 *
 * 为什么要它（2026-11 用户报障「点预览右侧看不到内容！」）：shiki 是懒加载的，初始化/高亮
 * 失败时 `codeToHtml` 只会 reject —— 调用方若只挂 `then`，`.fp-code` 就是一个**什么都没有、
 * 也没有一句说明**的空盒子（04 §4.3「不许白屏」的反面）。高亮是锦上添花，读文件才是主功能，
 * 所以失败时退回「有字可读的原文」，而不是空面。
 *
 * 代价如实说：没有语法配色、也没有 `.fp-ln` 行号（那是 shiki transformer 的产物），
 * 因此「定位到第 N 行」的滚动会失效 —— 但内容可读、可搜索、可复制。
 */
export function plainCodeHtml(code: string): string {
  const esc = (s: string) => s.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;')
  // 空行给一个不换行空格：pre 里空 span 不占行高，整行会塌陷成 0（与 lineNumbersTransformer 同处理）
  const body = code.split('\n').map((l) => `<span class="line">${l ? esc(l) : '\u00A0'}</span>`).join('\n')
  return `<pre class="shiki fp-plain"><code>${body}</code></pre>`
}

// 行号 transformer：给每个 <span class="line"> 前插一个行号 gutter span。
// 用 CSS counter 渲染数字（每个 .shiki 容器独立计数，多文件互不影响），
// 数字右侧 1ch 空格与代码首列对齐；复制选区时 gutter 通过
// user-select:none 自动排除（浏览器复制仅含可选文本）。行号列不占
// code 内容宽度 → 无需负 margin，横向滚动条按内容宽度计算。
// data-line：真实行号（1-based），供「最终文件」按 read_file start_line 定位滚动。
const lineNumbersTransformer = {
  name: 'go-code:line-numbers',
  line(hast, line) {
    const gutter = {
      type: 'element' as const,
      tagName: 'span',
      properties: { className: ['fp-ln'], 'data-line': line },
      children: [] as ElementContent[],
    }
    if (hast.children.length === 0) {
      // 空行：占位符保等高（pre 内行高由字体决定，空 span 无内容会塌陷）
      hast.children.push({ type: 'text', value: '\u00A0' })
    }
    hast.children.unshift(gutter)
  },
} satisfies ShikiTransformer
