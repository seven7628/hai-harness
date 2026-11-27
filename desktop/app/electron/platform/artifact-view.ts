// electron/platform/artifact-view.ts — 产物 Shell 的独立视图池（P0-09）。
//
// **为什么不复用 `electron/embed.ts`**（V3 §7.2）：那是浏览器/CDP 池 —— `EmbedEntry.adapter`
// 非可选、`did-finish-load` 强制 attach debugger、LRU 是「休眠销毁」、partition 与预览共用。
// 产物 Shell 的每一条都相反：不接调试器（它是第三方页面，不是给 Agent 操作的对象）、
// 不能休眠（休眠 = 编辑器里的未保存内容消失）、要独立 partition（见 platform-session.ts）。
// 硬塞进 embed.ts 要改 10+ 个耦合点，还会威胁现有浏览器预览。所以这里是**第二个、更小的池**。
//
// 三条硬约束：
//   1. sandbox + contextIsolation + 无 preload：产物页是**第三方内容**，主进程不向它注入
//      任何 API。Harness 与它的通道是 daemon 的 WebSocket，不是 window.hai。
//   2. 导航只允许 daemon origin。Shell 内部的 `/`、`/a/<id>` 走 Harness 自己的标签，
//      外链交给系统浏览器 —— 绝不让产物页把用户带到一个"看起来像 Harness"的页面里。
//   3. 上限 MAX_LIVE 个（每窗口）。牺牲者只能是 `saved === 'saved' && !leaveLosesWork`
//      的**最久未用**者；找不到就 NEED_CLOSE 让用户自己关 —— 池满绝不能悄悄丢工作。
//
// 纯函数（`pickEvictionVictim` / `classifyNavigation` / `classifyWindowOpen` / `isValidRect` /
// `shouldConfirmClose`）与 electron 无关，`artifact-view-test.ts` 在纯 Node 里跑；
// electron 只在真正建视图时才 require（同 supervisor.ts 的取舍）。
import type { BrowserWindow, WebContentsView } from 'electron'
import type { EmbedRect } from '../embed'
import { OPEN_ARTIFACT_PARTITION } from './platform-session'

/** 产物页的主题色板：应用 design tokens 映射后的 `--open-artifact-*` 变量。 */
export interface ArtifactPalette {
  scheme: 'dark' | 'light'
  vars: Record<string, string>
}

/** 只接受颜色字面量（hex / rgb(a) / hsl(a)）：palette 来自渲染层的计算值，
 *  但主进程拼 CSS 前必须再挡一次 —— 一条注入通道不能靠信任上游。 */
const COLOR_VALUE = /^(#[0-9a-f]{3,8}|rgba?\([0-9.,%\s/]+\)|hsla?\([0-9.,%\s/]+\))$/i

let palette: ArtifactPalette | null = null
const paletteKeys = new Map<string, string>()

/** paletteCSS 纯函数：壳变量白名单 + 颜色字面量校验 → 一条 `!important` 覆盖规则。
 *  用 `:root` 三态是因为 Shell 自己的 `:root[data-theme=…]` 特异性更高，必须 !important 压过。 */
export function paletteCSS(vars: Record<string, string> | null | undefined): string {
  if (!vars) return ''
  const decls: string[] = []
  for (const [k, v] of Object.entries(vars)) {
    if (!k.startsWith('--open-artifact-')) continue
    const val = String(v ?? '').trim()
    if (!COLOR_VALUE.test(val)) continue
    decls.push(`${k}: ${val} !important;`)
  }
  if (!decls.length) return ''
  const canvas = String(vars['--open-artifact-canvas'] ?? '').trim()
  const okCanvas = COLOR_VALUE.test(canvas)
  // Shell 的 `index.html` 里有**内联的 preboot 样式**（`html, body { background:
  // var(--oa-preboot-canvas) }`，中性灰 #1a1a19），引导结束后不摘除，特异性又压过
  // `body{background:var(--open-artifact-canvas)}` —— 只改 open-artifact 变量时页面
  // 底色仍是灰的（2026-11-27 用户报「产物页背景不跟主题、偏灰」）。所以：
  //   · `--oa-preboot-canvas` 一起改（加载中不闪灰）；
  //   · `html, body` 直接给一条 !important 底色（压过内联 preboot 规则）。
  if (okCanvas) {
    decls.push(`--oa-preboot-canvas: ${canvas} !important;`)
    decls.push(`--oa-preboot-surface: ${canvas} !important;`)
  }
  const root = `:root, :root[data-theme="dark"], :root[data-theme="light"] { ${decls.join(' ')} }`
  return okCanvas ? `${root}\nhtml, body { background-color: ${canvas} !important; }` : root
}

/** 子帧的色板注入脚本。
 *  类型编辑器（slides / sheets / whiteboard…）是**独立端口**上的 cross-origin iframe：
 *  自定义属性不跨文档继承，`insertCSS` 也只打到主帧。主进程可以进任意子帧执行，于是把
 *  同一批变量按 inline+important 落到子帧的 html/body 上（连带它的 preboot 底色变量）。 */
function framePaletteJS(vars: Record<string, string>, scheme: 'dark' | 'light'): string {
  const v = JSON.stringify(vars)
  const canvas = String(vars['--open-artifact-canvas'] ?? '')
  return `(() => {
    try {
      const d = document.documentElement
      if (!d) return false
      const b = document.body
      const v = ${v}
      for (const k in v) {
        d.style.setProperty(k, v[k], 'important')
        if (b) b.style.setProperty(k, v[k], 'important')
      }
      const canvas = ${JSON.stringify(canvas)}
      if (canvas) {
        d.style.setProperty('--oa-preboot-canvas', canvas, 'important')
        d.style.setProperty('background-color', canvas, 'important')
        if (b) {
          b.style.setProperty('--oa-preboot-canvas', canvas, 'important')
          b.style.setProperty('background-color', canvas, 'important')
        }
      }
      d.style.colorScheme = ${JSON.stringify(scheme)}
      return true
    } catch {
      return false
    }
  })()`
}

/** 把色板落进所有子帧（跨域也进得去：这是主进程侧的注入，不是页面内脚本）。 */
async function applyFramePalette(wc: Electron.WebContents): Promise<void> {
  if (!palette) return
  const vars = palette.vars
  if (!vars || !Object.keys(vars).length) return
  let mainFrame: Electron.WebFrameMain
  try {
    mainFrame = wc.mainFrame
  } catch {
    return
  }
  let frames: Electron.WebFrameMain[]
  try {
    frames = mainFrame.framesInSubtree.filter((f) => f !== mainFrame)
  } catch {
    return
  }
  if (!frames.length) return
  const js = framePaletteJS(vars, palette.scheme)
  await Promise.all(frames.map((f) => f.executeJavaScript(js).catch(() => undefined)))
}

/** 把当前主题注入一个视图（加载完成/主题变化时都走这里）。 */
async function applyPalette(v: ArtifactView): Promise<void> {
  if (!palette) return
  const css = paletteCSS(palette.vars)
  if (!css) return
  try {
    const wc = v.view.webContents
    if (wc.isDestroyed()) return
    const key = await wc.insertCSS(css, { cssOrigin: 'user' })
    const old = paletteKeys.get(v.id)
    paletteKeys.set(v.id, key)
    if (old) void wc.removeInsertedCSS(old).catch(() => {})
    const canvas = palette.vars['--open-artifact-canvas']
    if (canvas && /^#[0-9a-f]{6}$/i.test(canvas)) v.view.setBackgroundColor(canvas)
    await applyFramePalette(wc)
  } catch {
    // 视图已销毁/正在导航：下一次 did-finish-load 会再注入。
  }
}

/** setArtifactPalette 更新全局色板并重注入所有视图；返回是否至少一个视图可注入。 */
export async function setArtifactPalette(next: ArtifactPalette): Promise<void> {
  palette = next
  await Promise.all([...views.values()].map((v) => applyPalette(v)))
}

/** 每窗口同时存活的产物视图上限。超过就按 LRU 淘汰（标签留着，切回来再开票加载）。 */
export const MAX_LIVE = 6
/** Shell 的底色：dark 主题的 paper-2 附近。加载中不该闪白。 */
const BACKGROUND = '#16171b'
/** 还没有量到 rect 时的占位：1x1 不可见，避免 setBounds 收到 0 宽高。 */
const PLACEHOLDER_BOUNDS: EmbedRect = { x: 0, y: 0, width: 1, height: 1 }
/** `did-fail-load` 的 ERR_ABORTED：我们自己换 URL / 关标签时的正常中断，不是错误。 */
const ERR_ABORTED = -3

/** Shell 上报的保存态（Go 侧 `shell.event` 里的 saved）。 */
export type SavedState = 'saved' | 'saving' | 'unsaved' | 'reconnecting' | 'readonly' | null

export interface ArtifactView {
  /** Harness 侧 tabId：`t1`/`t2`… */
  id: string
  artifactId: string
  /** daemon 的 view ticket id（`platform_close` 要用它）。 */
  viewId: string
  win: BrowserWindow
  view: WebContentsView
  visible: boolean
  bounds: EmbedRect | null
  saved: SavedState
  leaveLosesWork: boolean
  /** 单调递增的使用序号；越大越新。 */
  lastUsed: number
  crashed: boolean
}

/** main → renderer（`platform:event`）的视图侧事件。 */
export type PlatformViewEvent =
  | { type: 'ready'; tabId: string }
  /** 池满被 LRU 淘汰：标签还在，视图没了 —— 切回来时按 artifactId 重新开票加载。 */
  | { type: 'evicted'; tabId: string }
  | { type: 'crashed'; tabId: string; reason: string }
  | { type: 'library' }
  | { type: 'open'; artifactId: string }
  | { type: 'error'; tabId: string; code: string; message: string }

export interface OpenArtifactParams {
  artifactId: string
  viewId: string
  /** daemon 给的 `embed_url`（带 `oa_view` ticket）。必须是 http(s)。 */
  embedUrl: string
  /** 渲染层量的坑位（CSS px）。 */
  bounds?: EmbedRect
  /** 窗口 webContents 的缩放（外观「字体大小」）；bounds 按它换成 DIP。 */
  zoom?: number
}

// —— 纯函数 ——

/**
 * 渲染层矩形（CSS px）→ WebContentsView.setBounds 用的 DIP。
 *
 * 外观「字体大小」走 `webContents.setZoomFactor`（原生缩放），此时 1 CSS px = z DIP。
 * 不换算的症状与 embed.ts 里记录的一致：视图比坑位小一圈（z>1）或溢出压住别处（z<1）；
 * 只有 x/y 与 DOM 对不上（右边/下边露底）而宽高看起来还“差不多”，最难在第一眼发现。
 */
export function toArtifactDip(rect: EmbedRect, zoom: number): EmbedRect {
  const z = Number.isFinite(zoom) && zoom > 0 ? zoom : 1
  if (z === 1) return rect
  return {
    x: Math.round(rect.x * z),
    y: Math.round(rect.y * z),
    width: Math.round(rect.width * z),
    height: Math.round(rect.height * z),
  }
}

/** rect 合法性：IPC 来的四个数可能是 NaN / 0 / 负数，`setBounds` 收到会抛或画出鬼影。 */
export function isValidRect(rect: Partial<EmbedRect> | null | undefined): rect is EmbedRect {
  if (!rect) return false
  const { x, y, width, height } = rect
  if (typeof x !== 'number' || typeof y !== 'number' || typeof width !== 'number' || typeof height !== 'number') return false
  if (![x, y, width, height].every((n) => Number.isFinite(n))) return false
  return width > 0 && height > 0
}

/**
 * embed_url 的 origin。只认 http(s)：`file:` / `javascript:` / `data:` 一律 null ——
 * 这条判断在 open 之前，所以「daemon 返回了奇怪 URL」不会变成一个能加载本地文件的视图。
 */
export function daemonOriginOf(embedUrl: string): string | null {
  try {
    const u = new URL(embedUrl)
    if (u.protocol !== 'http:' && u.protocol !== 'https:') return null
    return u.origin
  } catch {
    return null
  }
}

export type NavigationDecision =
  | { action: 'allow' }
  | { action: 'library' }
  | { action: 'open'; artifactId: string }
  | { action: 'external'; url: string }
  | { action: 'deny' }

const ARTIFACT_PATH = /^\/a\/(art_[A-Za-z0-9_-]+)/

/**
 * `will-navigate` 的判定（§8.2）：
 *   · origin 必须是 daemon origin —— 否则 `external`（http/https 交给系统浏览器）或 `deny`；
 *   · 同源的 `/` 是「产物库」→ `library`（Harness 自己的页面，不该在 Shell 里显示）；
 *   · 同源的 `/a/art_x` 是「打开某个产物」→ `open`（同样交给 Harness 的标签，不在这里导航）；
 *   · 同源的其它路径 → `allow`（Shell 自己的路由）。
 *
 * 注意 `library` / `open` 都要 `preventDefault`：它们是**给 renderer 的信号**，不是页面跳转。
 * 否则用户在 Shell 里点一下产物卡片，整个 Shell 就跳走了，Harness 的标签还停在原地。
 */
export function classifyNavigation(rawUrl: string, daemonOrigin: string): NavigationDecision {
  let u: URL
  try {
    u = new URL(rawUrl)
  } catch {
    return { action: 'deny' }
  }
  const isHttp = u.protocol === 'http:' || u.protocol === 'https:'
  if (!isHttp) return { action: 'deny' }
  if (!daemonOrigin || u.origin !== daemonOrigin) return { action: 'external', url: u.toString() }
  if (u.pathname === '/' || u.pathname === '') return { action: 'library' }
  const m = ARTIFACT_PATH.exec(u.pathname)
  if (m) return { action: 'open', artifactId: m[1] }
  return { action: 'allow' }
}

export type WindowOpenDecision = { action: 'external'; url: string } | { action: 'deny' }

/**
 * `window.open` / `target=_blank`：只把 http(s) 交给系统浏览器。
 * 真的在应用里开一个新窗口需要完整的窗口生命周期（尺寸、主题、关闭、池归属），
 * 而 `shell.openExternal` 满足 99% 的真实需求 —— 这也让 `javascript:` 之类无从借道。
 */
export function classifyWindowOpen(rawUrl: string): WindowOpenDecision {
  try {
    const u = new URL(rawUrl)
    if (u.protocol === 'http:' || u.protocol === 'https:') return { action: 'external', url: u.toString() }
  } catch {
    /* fallthrough → deny */
  }
  return { action: 'deny' }
}

export interface EvictionCandidate {
  id: string
  saved: SavedState
  leaveLosesWork: boolean
  lastUsed: number
}

/**
 * 池满时的牺牲者：`saved === 'saved' | 'readonly'` 且 `!leaveLosesWork` 里 `lastUsed`
 * 最小的那个。没有候选 → null（调用方抛 NEED_CLOSE，让用户自己选要关哪个）。
 * 纯函数的好处：这条「绝不给未保存的视图判死刑」的规则可以被单测穷举。
 *
 * `readonly` 也放进来：只读页没有可丢的编辑，关掉它不会让任何人丢工作；旧规则把它挡在
 * 外面，结果是「开了 4 个只读产物后第 5 个永远打不开，且没有任何可选牺牲者」。
 */
export function pickEvictionVictim(candidates: readonly EvictionCandidate[]): string | null {
  // 纯 LRU，只有两条红线：
  //   1) `leaveLosesWork` —— Shell 说关掉会丢工作，就永远不选它（这是唯一真正会丢编辑的情况）；
  //   2) `saving` / `reconnecting` —— 正在写盘，别在写一半时拔电源。
  // 其余（saved / readonly / unsaved / 还没报到状态的）一视同仁按 lastUsed 挑最老的：
  // 用户要的是「最久没看的先走，切回来再加载」，不是按保存状态分三六九等。
  // 全都在写盘 → null（调用方重试/报错），那几秒钟里真的没有安全的目标。
  const usable = candidates.filter((c) => !c.leaveLosesWork && c.saved !== 'saving' && c.saved !== 'reconnecting')
  let victim: EvictionCandidate | null = null
  for (const c of usable) if (!victim || c.lastUsed < victim.lastUsed) victim = c
  return victim ? victim.id : null
}

export interface ArtifactViewStateData {
  id: string
  artifactId: string
  viewId: string
  saved: SavedState
  leaveLosesWork: boolean
  crashed: boolean
  visible: boolean
  bounds: EmbedRect | null
  active: boolean
}

export type ArtifactViewState = { ok: true; data: ArtifactViewStateData } | { ok: false; code: 'NOT_FOUND' }

/** 关闭前是否需要用户确认（`platform:close` 的 NEEDS_CONFIRM 判据）。 */
export function shouldConfirmClose(v: Pick<ArtifactViewStateData, 'saved' | 'leaveLosesWork'>): boolean {
  return v.saved === 'saving' || v.leaveLosesWork
}

// —— 池状态 ——

const views = new Map<string, ArtifactView>()
/**
 * 每个窗口自己的「当前激活」。用 Map 而不是一个全局 activeId：两个窗口各有一个产物标签时，
 * 在 A 窗口切标签不该把 B 窗口的视图 `setVisible(false)`（症状是「另一个窗口白屏」）。
 */
const activeByWindow = new Map<number, string>()
let seq = 0
let targetSeq = 0
let sink: (e: PlatformViewEvent) => void = () => {}

export function setArtifactSink(fn: (e: PlatformViewEvent) => void): void {
  sink = fn
}

function emit(e: PlatformViewEvent): void {
  try {
    sink(e)
  } catch {
    // sink 是 renderer 通道（窗口可能正在销毁）：它的异常不该打断导航处理或事件循环。
  }
}

type ElectronApi = typeof import('electron')

function electron(): ElectronApi {
  return require('electron') as ElectronApi
}

function liveViews(win?: BrowserWindow): ArtifactView[] {
  const all = [...views.values()]
  return win ? all.filter((v) => v.win === win) : all
}

function syncVisibility(win: BrowserWindow): void {
  const active = activeByWindow.get(win.id) ?? null
  for (const e of views.values()) {
    if (e.win !== win) continue
    try {
      e.view.setVisible(e.id === active && e.visible)
    } catch {
      // 视图/窗口已销毁：可见性已经没有意义，条目由 close 路径清理。
    }
  }
}

// —— open ——

/**
 * 打开（或复用）一个产物视图。
 *
 * 复用规则：同一窗口里同一 artifactId 的**未崩溃**视图直接激活 —— 产物是「一个 artifact
 * 一个标签」，重复 open 不该让 Shell 重新加载（丢掉编辑器里的草稿）。崩溃的视图不复用：
 * 渲染进程没了，里面不存在可保留的状态，重开一次（§8.5 的「重开一次」就是这条路径）。
 *
 * 抛错（带 `code`，供 IPC 映射）：
 *   · `BAD_EMBED_URL` —— 不是 http(s)；
 *   · `NEED_CLOSE` —— 池满且没有可牺牲的 saved 视图。
 */
export function openArtifactView(win: BrowserWindow, p: OpenArtifactParams): ArtifactView {
  const origin = daemonOriginOf(p.embedUrl)
  if (!origin) throw Object.assign(new Error(`bad embed url: ${p.embedUrl}`), { code: 'BAD_EMBED_URL' })

  const reusable = liveViews(win).find((v) => v.artifactId === p.artifactId && !v.crashed)
  if (reusable) {
    // 同一个 artifact 的 ticket 会换（每次 view.open 一个新 view_id），URL 里带着它。
    if (reusable.view.webContents.getURL() !== p.embedUrl) {
      void reusable.view.webContents.loadURL(p.embedUrl).catch(() => {})
    }
    reusable.viewId = p.viewId
    activateArtifactView(reusable.id)
    return reusable
  }
  // 同一 artifact 的崩溃条目先清掉，否则它会占着 MAX_LIVE 的名额却永远不可用。
  for (const v of liveViews(win)) if (v.artifactId === p.artifactId && v.crashed) closeArtifactView(v.id)

  while (liveViews(win).length >= MAX_LIVE) {
    const victim = pickEvictionVictim(liveViews(win))
    if (!victim) {
      throw Object.assign(new Error(`同时最多打开 ${MAX_LIVE} 个产物页：先关掉一个产物标签再试`), { code: 'NEED_CLOSE' })
    }
    // 先发事件再销毁：ipc 要用「淘汰前的 viewToTab」把池 id 换回标签 id，并保留
    // tabArtifact —— 切回来时靠它重新开票（platform:reopen）。
    emit({ type: 'evicted', tabId: victim })
    closeArtifactView(victim)
  }

  const { session, WebContentsView: WebContentsViewCtor, shell } = electron()
  const id = `t${++targetSeq}`
  const view = new WebContentsViewCtor({
    webPreferences: {
      session: session.fromPartition(OPEN_ARTIFACT_PARTITION),
      nodeIntegration: false,
      contextIsolation: true,
      sandbox: true,
      webSecurity: true,
      // 后台标签保持完整帧率：产物 Shell 有 SSE / 自动保存 / 协作光标，节流会让「切回来
      // 一看还在原地」变成常态（§8.1 明确要求 true）。
      backgroundThrottling: true,
      // 不挂 preload、不许 <webview>：Shell 是第三方页面，主进程不向它注入任何东西。
      webviewTag: false,
      spellcheck: false,
    },
  })
  view.setBackgroundColor(BACKGROUND)

  view.webContents.setWindowOpenHandler(({ url }) => {
    const d = classifyWindowOpen(url)
    if (d.action === 'external') void shell.openExternal(d.url).catch(() => {})
    return { action: 'deny' }
  })

  view.webContents.on('will-navigate', (details, legacyUrl) => {
    // Electron 45 把 URL 放进了 details；旧形态仍作为第二参数给（留着做兼容，不靠它）。
    const raw = details.url || legacyUrl
    const d = classifyNavigation(raw, origin)
    switch (d.action) {
      case 'allow':
        return
      case 'library':
        details.preventDefault()
        emit({ type: 'library' })
        return
      case 'open':
        details.preventDefault()
        emit({ type: 'open', artifactId: d.artifactId })
        return
      case 'external':
        details.preventDefault()
        void shell.openExternal(d.url).catch(() => {})
        return
      case 'deny':
        details.preventDefault()
        return
    }
  })

  const entry: ArtifactView = {
    id,
    artifactId: p.artifactId,
    viewId: p.viewId,
    win,
    view,
    visible: false,
    bounds: isValidRect(p.bounds) ? p.bounds : null,
    saved: null,
    leaveLosesWork: false,
    lastUsed: 0,
    crashed: false,
  }

  view.webContents.on('did-finish-load', () => {
    // 加载成功即视为可用：上一次的 did-fail-load / 崩溃标记不能永久毒化这个条目
    // （否则一次网络抖动就让该 artifact 永远走「关掉重建」，丢掉编辑器里的草稿）。
    entry.crashed = false
    void applyPalette(entry)
    emit({ type: 'ready', tabId: id })
  })
  // 类型编辑器的 iframe 是 Shell 加载完才创建的（跨域、独立端口），did-finish-load 那一次
  // 还看不到它 —— 子帧每次加载完成都补一遍色板。
  view.webContents.on('did-frame-finish-load', () => { void applyFramePalette(view.webContents) })
  view.webContents.on('did-fail-load', (_e, code, desc, _url, isMainFrame) => {
    if (!isMainFrame) return
    if (code === ERR_ABORTED) return
    emit({ type: 'error', tabId: id, code: String(code), message: desc })
    // 主框架加载失败 = 这个标签没法用；标成 crashed 让下一次 open 走「重开一次」而不是
    // 复用一个永远白屏的视图。
    entry.crashed = true
  })
  view.webContents.on('render-process-gone', (_e, details) => {
    entry.crashed = true
    entry.visible = false
    emit({ type: 'crashed', tabId: id, reason: details?.reason ?? 'unknown' })
  })

  win.contentView.addChildView(view)
  view.setBounds(toArtifactDip(entry.bounds ?? PLACEHOLDER_BOUNDS, p.zoom ?? 1))
  view.setVisible(false)
  views.set(id, entry)
  void view.webContents.loadURL(p.embedUrl).catch(() => {
    // 失败详情由 did-fail-load 上报（这里再抛一次只会变成 unhandled rejection）。
  })
  activateArtifactView(id)
  return entry
}

// —— activate / bounds / visible / saved / close ——

export function activateArtifactView(id: string): void {
  const v = views.get(id)
  if (!v) return
  activeByWindow.set(v.win.id, id)
  v.lastUsed = ++seq
  syncVisibility(v.win)
}

/** 只改 rect：**不 reload**、不换 URL（右栏 ↔ 放大只是摆放变化，§7.2 的验收点）。
 *  `rect` 是渲染层的 CSS px；`zoom` 换算成 DIP 后才下发（bounds 状态保留 CSS px，
 *  诊断/e2e 才能直接和 DOM 的 getBoundingClientRect 比）。 */
export function setArtifactBounds(id: string, rect: Partial<EmbedRect>, zoom = 1): boolean {
  const v = views.get(id)
  if (!v) return false
  if (!isValidRect(rect)) return false
  try {
    v.view.setBounds(toArtifactDip(rect, zoom))
  } catch {
    return false
  }
  v.bounds = rect
  return true
}

/** 只有「本窗口激活 + 自己 visible」的视图才会真的显示 —— 两层条件缺一个就会串台。 */
export function setArtifactVisible(id: string, on: boolean): void {
  const v = views.get(id)
  if (!v) return
  v.visible = on
  syncVisibility(v.win)
}

export function setArtifactSaved(id: string, saved: SavedState, leaveLosesWork: boolean): void {
  const v = views.get(id)
  if (!v) return
  v.saved = saved
  v.leaveLosesWork = leaveLosesWork
}

export function closeArtifactView(id: string): void {
  const v = views.get(id)
  if (!v) return
  views.delete(id)
  paletteKeys.delete(id)
  if (activeByWindow.get(v.win.id) === id) activeByWindow.delete(v.win.id)
  try {
    v.win.contentView.removeChildView(v.view)
  } catch {
    // 窗口已经销毁（或视图已不在 contentView 里）。
  }
  try {
    v.view.webContents.close()
  } catch {
    // 渲染进程已 gone 时 close 会抛。
  }
}

/** 窗口关闭时由 main 调用：池的生命周期跟着窗口走（否则 daemon 侧会留下孤儿 view ticket）。 */
export function closeArtifactViewsForWindow(win: BrowserWindow): number {
  const doomed = liveViews(win).map((v) => v.id)
  for (const id of doomed) closeArtifactView(id)
  activeByWindow.delete(win.id)
  return doomed.length
}

/**
 * 截一张当前视图的 JPEG（封面用）。不可见/崩溃/空白一律返回 null：
 *   · 不可见的视图截出来是空帧或旧帧，传上去比没有更糟；
 *   · 小于 64px 的是占位帧（还没排版），不是封面。
 * 截图质量 78：封面在卡片里只有 ~200px 宽，再高只是白白变大。
 */
export async function captureArtifactView(id: string): Promise<{ artifactId: string; jpeg: Buffer } | null> {
  const v = views.get(id)
  if (!v || v.crashed || !v.visible) return null
  const wc = v.view.webContents
  if (wc.isDestroyed()) return null
  try {
    const img = await wc.capturePage()
    if (img.isEmpty()) return null
    const size = img.getSize()
    if (size.width < 64 || size.height < 64) return null
    const jpeg = img.toJPEG(78)
    if (!jpeg || jpeg.length < 4) return null
    return { artifactId: v.artifactId, jpeg }
  } catch {
    return null
  }
}

export function artifactViewState(id: string): ArtifactViewState {
  const v = views.get(id)
  if (!v) return { ok: false, code: 'NOT_FOUND' }
  return {
    ok: true,
    data: {
      id: v.id,
      artifactId: v.artifactId,
      viewId: v.viewId,
      saved: v.saved,
      leaveLosesWork: v.leaveLosesWork,
      crashed: v.crashed,
      visible: v.visible,
      bounds: v.bounds,
      active: activeByWindow.get(v.win.id) === v.id,
    },
  }
}

/** 诊断 / `platform:status` 用：不带 BrowserWindow / WebContentsView 的摘要。 */
export function listArtifactViews(win?: BrowserWindow): ArtifactViewStateData[] {
  const out: ArtifactViewStateData[] = []
  for (const v of liveViews(win)) {
    const s = artifactViewState(v.id)
    if (s.ok) out.push(s.data)
  }
  return out
}
