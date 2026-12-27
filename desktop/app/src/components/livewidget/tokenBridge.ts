// 宿主 → iframe 的样式桥（86-live-widget-v2-plan.md §4.1-§4.3）：
//   ① 读宿主真实 token（getComputedStyle，不抄 hex）→ 解析值写进 `<style id="hai-theme">`；
//   ② 本地 IBM Plex 字体（Vite 资产 URL）的 @font-face（opaque origin 不继承宿主字体）；
//   ③ 主题热更新走 `__haitheme`（改 style 文本，不重载 iframe）。

export const LIVE_TOKEN_NAMES = [
  '--paper',
  '--paper-2',
  '--paper-3',
  '--ink',
  '--ink-2',
  '--ink-3',
  '--ink-line',
  '--ink-line-2',
  '--cinnabar',
  '--cinnabar-2',
  '--accent-solid',
  '--accent-hover',
  '--accent-weak',
  '--accent-border',
  '--bamboo',
  '--ochre',
  '--indigo',
  '--crimson',
  '--danger-solid',
  '--code-bg',
  '--r-sm',
  '--r-md',
  '--r-lg',
  '--radius',
  '--ease',
  '--focus-ring',
  '--font-ui',
  '--font-mono',
  '--card-2',
  '--shadow-card',
] as const

const DARK_FALLBACK: Record<string, string> = {
  '--paper': '#1a1614',
  '--paper-2': '#231d1a',
  '--paper-3': '#2e2622',
  '--ink': '#f0e9e4',
  '--ink-2': '#ada19a',
  '--ink-3': '#857a73',
  '--ink-line': '#332b26',
  '--ink-line-2': '#42382f',
  '--cinnabar': '#e68c74',
  '--cinnabar-2': '#d97a66',
  '--accent-solid': '#b8492f',
  '--accent-hover': '#ce5b3f',
  '--accent-weak': 'rgba(217, 122, 102, 0.14)',
  '--accent-border': 'rgba(217, 122, 102, 0.45)',
  '--bamboo': '#7bc199',
  '--ochre': '#d9ae5e',
  '--indigo': '#9daed2',
  '--crimson': '#e4746a',
  '--danger-solid': '#b33a31',
  '--code-bg': '#120f0d',
  '--r-sm': '8px',
  '--r-md': '10px',
  '--r-lg': '16px',
  '--radius': '8px',
  '--ease': 'cubic-bezier(0.2, 0.8, 0.2, 1)',
  '--focus-ring': 'var(--indigo)',
  '--font-ui': "'IBM Plex Sans', -apple-system, 'PingFang SC', sans-serif",
  '--font-mono': "'IBM Plex Mono', 'SF Mono', Menlo, monospace",
  '--card-2': 'var(--paper-2)',
  '--shadow-card': 'none',
}

const LIGHT_FALLBACK: Record<string, string> = {
  ...DARK_FALLBACK,
  '--paper': '#fdfcfb',
  '--paper-2': '#ffffff',
  '--paper-3': '#f5f2f0',
  '--ink': '#1b1917',
  '--ink-2': '#5e5955',
  '--ink-3': '#918b86',
  '--ink-line': '#eae5e1',
  '--ink-line-2': '#d9d2cc',
  '--cinnabar': '#9e2c22',
  '--cinnabar-2': '#b23a2c',
  '--accent-solid': '#b23a2c',
  '--accent-hover': '#9e2c22',
  '--accent-weak': 'rgba(178, 58, 44, 0.09)',
  '--accent-border': 'rgba(178, 58, 44, 0.42)',
  '--bamboo': '#1b7a45',
  '--ochre': '#8a6414',
  '--indigo': '#4a5aa8',
  '--crimson': '#c0392b',
  '--danger-solid': '#c0392b',
  '--code-bg': '#f7f4f2',
}

/** legacy 别名 → 主 token（注入的是解析值，不是 var() 链）。 */
const LEGACY_ALIASES: Record<string, string> = {
  '--bg': '--paper',
  '--surface': '--paper-2',
  '--elevated': '--paper-3',
  '--border': '--ink-line',
  '--border-strong': '--ink-line-2',
  '--text': '--ink',
  '--text-2': '--ink-2',
  '--text-3': '--ink-3',
  '--accent': '--cinnabar-2',
  '--accent-strong': '--cinnabar',
  '--success': '--bamboo',
  '--warning': '--ochre',
  '--error': '--crimson',
  '--danger': '--crimson',
  '--running': '--indigo',
}

/** 读宿主当前真实 token（解析值）；无 document（SSR/单测）时用主题兜底表。 */
export function readLiveTokens(dark: boolean): Record<string, string> {
  const fb = dark ? DARK_FALLBACK : LIGHT_FALLBACK
  const hasDom = typeof document !== 'undefined' && typeof getComputedStyle === 'function'
  const cs = hasDom ? getComputedStyle(document.documentElement) : null
  const out: Record<string, string> = {}
  for (const name of LIVE_TOKEN_NAMES) {
    const raw = cs ? cs.getPropertyValue(name).trim() : ''
    out[name] = raw || fb[name] || ''
  }
  if (!out['--card-2']) out['--card-2'] = 'var(--paper-2)'
  if (!out['--shadow-card']) out['--shadow-card'] = 'none'
  if (!out['--focus-ring']) out['--focus-ring'] = 'var(--indigo)'
  for (const [alias, base] of Object.entries(LEGACY_ALIASES)) out[alias] = out[base] ?? ''
  // 兼容既有 canvasCss 的 6 个 `--hai-*`（旧文档/旧 snippet 仍在用）
  out['--hai-bg'] = out['--paper']
  out['--hai-surface'] = out['--paper-2']
  out['--hai-text'] = out['--ink']
  out['--hai-text-2'] = out['--ink-2']
  out['--hai-line'] = out['--ink-line-2']
  out['--hai-accent'] = out['--cinnabar-2']
  return out
}

/** 把 token 表序列化成 `:root{...}` 规则（值里若含 `;{}` 会被剥掉 —— 防止样式注入）。 */
export function varsCss(vars: Record<string, string>, colorScheme?: 'dark' | 'light'): string {
  let css = ':root{'
  if (colorScheme) css += `color-scheme:${colorScheme};`
  for (const [k, v] of Object.entries(vars)) {
    if (!/^--[a-z0-9-]+$/i.test(k)) continue
    css += `${k}:${String(v).replace(/[;{}]/g, '')};`
  }
  return css + '}'
}

/** 一条 8 位 hex（sha 太远，这里只需要一个短标识）。 */
function hashHex(s: string): string {
  let h = 0x811c9dc5
  for (let i = 0; i < s.length; i++) {
    h ^= s.charCodeAt(i)
    h = Math.imul(h, 0x01000193)
  }
  return (h >>> 0).toString(16).padStart(8, '0')
}

/**
 * 字体 URL 的选择（纯函数，单测覆盖）：
 *   · 打包后的 Electron 渲染进程是 `file://` 文档 → srcdoc iframe（opaque origin）加载
 *     file:// 字体被 Chromium 拒（"Not allowed to load local resource"）→ 走主进程注册的
 *     `hai-font://` 自定义协议（electron/font-protocol.ts，带 CORS 头）；
 *   · 开发/探针页是 http(s) → 用 Vite 的资产 URL（vite dev server 需开 CORS，见
 *     vite.config.ts 的 server.cors）。
 */
export function fontAssetUrl(name: string, protocol: string, metaUrl = ''): string {
  if (protocol === 'file:') return `hai-font://${name}`
  if (!metaUrl) return ''
  try {
    return new URL(`../../assets/fonts/${name}`, metaUrl).href
  } catch {
    return ''
  }
}

/** 本地字体 @font-face（Vite 资产 URL / hai-font://，见 fontAssetUrl）。 */
export function fontFaceCss(): string {
  const protocol = typeof location !== 'undefined' ? location.protocol : ''
  const metaUrl = typeof import.meta !== 'undefined' && import.meta ? import.meta.url : ''
  const asset = (name: string): string => fontAssetUrl(name, protocol, metaUrl)
  const rules: string[] = []
  const sans = asset('ibm-plex-sans-latin.woff2')
  if (sans) {
    rules.push(
      `@font-face{font-family:'IBM Plex Sans';font-style:normal;font-weight:400 600;font-display:swap;src:url("${sans}") format("woff2")}`,
    )
  }
  for (const [file, weight] of [
    ['ibm-plex-mono-400.woff2', '400'],
    ['ibm-plex-mono-500.woff2', '500'],
    ['ibm-plex-mono-600.woff2', '600'],
  ] as const) {
    const u = asset(file)
    if (u) {
      rules.push(
        `@font-face{font-family:'IBM Plex Mono';font-style:normal;font-weight:${weight};font-display:swap;src:url("${u}") format("woff2")}`,
      )
    }
  }
  return rules.join('\n')
}

/** `#hai-theme` 的完整样式文本（token + 字体）。 */
export function themeCss(dark: boolean, vars?: Record<string, string>): string {
  const v = vars ?? readLiveTokens(dark)
  return `${varsCss(v, dark ? 'dark' : 'light')}\n${fontFaceCss()}`
}

/** 一个可断言的小指纹（主题变化时提示/对比用）。 */
export function themeFingerprint(vars: Record<string, string>): string {
  return hashHex(JSON.stringify(vars))
}
