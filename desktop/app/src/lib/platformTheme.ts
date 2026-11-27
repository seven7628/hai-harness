// 产物 Shell 的主题同步：把应用当前的 design tokens 映射成 Shell 的 `--open-artifact-*`
// 变量，连同 scheme/accent 一起交给主进程（见 electron/platform/artifact-view.ts）。
//
// 为什么需要映射而不只是发 scheme：Shell 自带一套中性灰调色板（dark canvas #1a1a19），
// 只发 scheme/accent 时产物页仍是「偏灰」的另一套视觉，和应用的暖黑/亮纸主题割裂
// （2026-11-27 用户报障）。色板变量覆盖在 main 侧注入，`!important` 压过 Shell 的
// `:root[data-theme=…]` 规则。
//
// 依赖边界：这里只读 DOM 计算值，不 import store —— App 的 effect 在 applyTheme/
// applyAppearance 之后调用它，时序才有保证（先落 token，再读）。
import { bridge } from './bridge'

/** Shell 变量 → 应用 token。顺序即注入顺序。 */
const TOKEN_MAP: Record<string, string> = {
  '--open-artifact-canvas': '--paper',
  '--open-artifact-surface': '--paper-2',
  '--open-artifact-surface-2': '--paper-3',
  '--open-artifact-line': '--ink-line',
  '--open-artifact-line-strong': '--ink-line-2',
  // hover 是低透明度前景：用线条色（同为低 alpha 的墨色）近似，避免 Shell 那套中性白。
  '--open-artifact-hover': '--ink-line',
  '--open-artifact-fg': '--ink',
  '--open-artifact-fg-muted': '--ink-2',
  '--open-artifact-fg-subtle': '--ink-3',
  '--open-artifact-accent': '--cinnabar',
  // 实心强调块上的文字：深色主题用纸色（深）压亮朱砂，亮色主题反过来 —— 正好都对。
  '--open-artifact-accent-fg': '--paper',
  '--open-artifact-accent-soft': '--accent-weak',
  '--open-artifact-select': '--cinnabar-2',
  '--open-artifact-danger': '--crimson',
  '--open-artifact-warning': '--ochre',
  '--open-artifact-success': '--bamboo',
}

export interface PlatformThemePayload {
  scheme: 'dark' | 'light'
  accent: string
  vars: Record<string, string>
}

export function platformThemePayload(): PlatformThemePayload | null {
  // 无 DOM 的宿主（node 里的 store 单测/恢复路径）没有主题可读：直接不推，别让
  // `document is not defined` 把恢复标签这类**纯状态**逻辑一起带崩。
  if (typeof document === 'undefined') return null
  const root = document.documentElement
  const cs = getComputedStyle(root)
  const vars: Record<string, string> = {}
  for (const [shellVar, token] of Object.entries(TOKEN_MAP)) {
    const v = cs.getPropertyValue(token).trim()
    if (v) vars[shellVar] = v
  }
  const accent = cs.getPropertyValue('--cinnabar').trim()
  return {
    scheme: root.getAttribute('data-theme') === 'paper' ? 'light' : 'dark',
    accent: /^#[0-9a-f]{6}$/i.test(accent) ? accent : '',
    vars,
  }
}

/** 把当前主题推给产物平台（失败不打扰用户：daemon 没起来时下次打开产物再推）。
 *  返回 Promise 是给「打开产物」用的：必须**先**落色板再 view.open，
 *  否则 Shell 的 shell_hello 可能早于 host_hello/注入。 */
export function syncPlatformTheme(): Promise<void> {
  const p = bridge?.platform
  if (!p?.theme) return Promise.resolve()
  const payload = platformThemePayload()
  if (!payload) return Promise.resolve()
  return p.theme(payload).then(() => undefined, () => undefined)
}
