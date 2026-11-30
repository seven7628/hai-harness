// 产物平台的 IPC 接线：只做校验、映射和错误码，不实现视图/扫描逻辑。
// 视图在 artifact-view.ts，daemon 在 supervisor.ts，扫描在 library-index.ts。
import { ipcMain, shell, type BrowserWindow } from 'electron'
import {
  activateArtifactView,
  artifactViewState,
  captureArtifactView,
  closeArtifactView,
  isValidRect,
  MAX_LIVE,
  openArtifactView,
  setArtifactBounds,
  setArtifactPalette,
  setArtifactSaved,
  setArtifactSink,
  setArtifactVisible,
  shouldConfirmClose,
  type PlatformViewEvent,
  type SavedState,
} from './artifact-view'
import type { LibraryItem } from './library-index'
import { daemonFilePath, ensureDaemon, getDaemonState, readDaemonFile } from './supervisor'
import { uploadArtifactThumbnail } from './thumb-upload'

export type BridgeReply = {
  ok: boolean
  code?: string
  error?: string
  data?: Record<string, unknown>
}

export interface PlatformIpcDeps {
  window: () => BrowserWindow | null
  bridgeRequest: (type: string, payload?: Record<string, unknown>, timeoutMs?: number) => Promise<BridgeReply>
  send: (channel: string, payload: unknown) => void
  home: () => string
  /** 库扫描结果（library-index 的 LibraryItem[]；ipc 层只回填 owner 的 live）。 */
  listLibrary: () => Promise<LibraryItem[]>
}

let deps: PlatformIpcDeps | null = null
let registered = false

// —— 封面（P0-11 收尾）：daemon 不生成封面，得由能看见页面的一侧截。
// 页面加载完 / 重新可见后等 1.2s（编辑器第一帧还要排版），同一视图 10s 内只截一次；
// 失败只记日志 —— 封面是锦上添花，不能影响打开/编辑。
const THUMB_DELAY_MS = 1200
const THUMB_MIN_INTERVAL_MS = 10_000
const thumbTimers = new Map<string, ReturnType<typeof setTimeout>>()
const thumbAt = new Map<string, number>()

function scheduleThumb(poolId: string): void {
  if (FAKE) return
  if (thumbTimers.has(poolId)) return
  if (Date.now() - (thumbAt.get(poolId) ?? 0) < THUMB_MIN_INTERVAL_MS) return
  const t = setTimeout(() => {
    thumbTimers.delete(poolId)
    void captureAndUploadThumb(poolId)
  }, THUMB_DELAY_MS)
  t.unref?.()
  thumbTimers.set(poolId, t)
}

async function captureAndUploadThumb(poolId: string): Promise<void> {
  const shot = await captureArtifactView(poolId)
  if (!shot || !deps) return
  const df = readDaemonFile(daemonFilePath(deps.home()))
  if (!df) return
  const r = await uploadArtifactThumbnail({
    baseUrl: `http://127.0.0.1:${df.port}`,
    token: df.token,
    id: shot.artifactId,
    jpeg: shot.jpeg,
  })
  if (r.ok) {
    thumbAt.set(poolId, Date.now())
    // daemon 把 jpg 写进 <home>/thumbnails，library 的 watcher 会自己推 library:changed。
  } else {
    console.error(`[platform] 封面上传失败（${shot.artifactId}）：${r.code} ${r.error}`)
  }
}

const tabToView = new Map<string, string>()
const viewToTab = new Map<string, string>()
const tabArtifact = new Map<string, string>()

const ARTIFACT_ID = /^art_[0-9a-z]{10,40}$/
const FAKE = process.env.HAI_PLATFORM_FAKE === '1'

function fail(code: string, error: string): { ok: false; code: string; error: string } {
  return { ok: false, code, error }
}

function viewOfTab(tabId: unknown): string | null {
  return typeof tabId === 'string' ? tabToView.get(tabId) ?? null : null
}

function bind(tabId: string, artifactId: string, poolId: string): void {
  const old = tabToView.get(tabId)
  if (old) viewToTab.delete(old)
  tabToView.set(tabId, poolId)
  viewToTab.set(poolId, tabId)
  tabArtifact.set(tabId, artifactId)
}

function unbind(tabId: string): void {
  const old = tabToView.get(tabId)
  if (old) viewToTab.delete(old)
  tabToView.delete(tabId)
  tabArtifact.delete(tabId)
}

/**
 * 渲染层刷新：旧页面的 tabId 全部作废（新页面从 t1 重新发号），而池里的
 * WebContentsView 还在主进程里 —— 必须立刻隐藏 + 解绑。
 *
 * 不这么做的症状（2026-11-27 用户报）：右栏收起着刷新，旧视图仍按刷新前的矩形浮在
 * 新页面上，压住主界面；新的 renderer 没有对应的 ArtifactSurface，也就永远不会去 hide 它。
 * **不清池**：restore 按 artifactId 复用同一个视图（编辑态留住），新票由 platform:open 换。
 */
export function resetArtifactBindings(): void {
  for (const poolId of new Set(tabToView.values())) {
    try {
      setArtifactVisible(poolId, false)
    } catch {
      // 窗口/视图已销毁：隐藏没有意义，映射照样要清。
    }
  }
  tabToView.clear()
  viewToTab.clear()
  tabArtifact.clear()
}

/** daemon 的 viewId 是 ticket 的身份；池里的 tab 映射要反查（bridge 事件只带前者）。 */
function tabOfDaemonView(viewId: string): string | null {
  if (!viewId) return null
  for (const [tabId, poolId] of tabToView) {
    const s = artifactViewState(poolId)
    if (s.ok && s.data.viewId === viewId) return tabId
  }
  return null
}

export function configurePlatformIpc(d: PlatformIpcDeps): void {
  deps = d
  setArtifactSink((e: PlatformViewEvent) => {
    if (e.type === 'library' || e.type === 'open') {
      d.send('platform:event', e)
      return
    }
    if (e.type === 'evicted') {
      // 池满 LRU 淘汰：标签**留着**，只解绑视图（`tabArtifact` 必须保留 —— 切回来时
      // platform:reopen 要靠它重新开票）。渲染层据此把标签标成 evicted，激活时再加载。
      const tabId = viewToTab.get(e.tabId) ?? ''
      if (tabId) {
        tabToView.delete(tabId)
        viewToTab.delete(e.tabId)
        const pending = thumbTimers.get(e.tabId)
        if (pending) { clearTimeout(pending); thumbTimers.delete(e.tabId) }
        thumbAt.delete(e.tabId)
        d.send('platform:event', { type: 'evicted', tabId })
      }
      return
    }
    if (e.type === 'ready') scheduleThumb(e.tabId)
    const tabId = viewToTab.get(e.tabId) ?? e.tabId
    d.send('platform:event', { ...e, tabId })
  })
}

/**
 * bridge 的 `platform_event` → 渲染层 `platform:event`。
 *
 * 两条路：带 viewId 且已映射到标签 → 原事件（补 tabId）；没有标签（host.open 的
 * open/activate、重连 reopen）→ 交给渲染层建/复用标签后走 platform:adopt。
 */
export function forwardPlatformBridgeEvent(raw: unknown): void {
  if (!raw || typeof raw !== 'object' || !deps) return
  const e = raw as Record<string, unknown>
  const type = String(e.type ?? '')
  const viewId = String(e.viewId ?? '')
  const tabId = tabOfDaemonView(viewId)
  const send = (payload: Record<string, unknown>): void => deps!.send('platform:event', payload)
  if (type === 'external') {
    if (typeof e.url === 'string' && /^https?:\/\//.test(e.url)) void shell.openExternal(e.url)
    return
  }
  if (type === 'open' || type === 'activate' || type === 'reopen') {
    if (!e.artifactId) return
    send({
      type,
      artifactId: String(e.artifactId),
      viewId,
      oldViewId: e.oldViewId ? String(e.oldViewId) : undefined,
      embedUrl: e.embedUrl ? String(e.embedUrl) : '',
      title: e.title ? String(e.title) : '',
      session: e.session ? String(e.session) : undefined,
    })
    return
  }
  if (type === 'disconnected' || type === 'connected') {
    // 所有产物标签一起进入/退出「重连中」：单条事件没有 viewId。
    for (const [tab, viewId] of tabToView) {
      setArtifactSaved(viewId, type === 'disconnected' ? 'reconnecting' : null, false)
      send({ type: type === 'disconnected' ? 'saved' : 'ready', tabId: tab, state: type === 'disconnected' ? 'reconnecting' : null, leaveLosesWork: false })
    }
    return
  }
  // Shell 请宿主「接住这次对话」：Ask HAI 按钮发 open_session（→ session + action=open），
  // 空产物页的「Start a session」发 new_session（→ session + action=new，带 prompt），
  // 评论面板发 comment_summon（→ ask）。这三条以前落到下面的 switch default 被**静默
  // 丢弃** —— 用户看到的就是「Ask HAI 点了没反应」（2026-12 用户报，所有产物类型通用）。
  //
  // 不过 `if (!tabId) return`：池里没有对应标签时（host.open 后标签被关、另一窗口开的
  // view）会话仍然该打开 —— 这一类的去处是 session/workspace，不是标签。
  if (type === 'session' || type === 'ask') {
    send({
      type,
      tabId,
      artifactId: String(e.artifactId ?? ''),
      title: String(e.title ?? ''),
      session: String(e.session ?? ''),
      workspace: String(e.workspace ?? ''),
      harness: String(e.harness ?? ''),
      action: String(e.action ?? ''),
      prompt: String(e.prompt ?? ''),
      text: String(e.text ?? ''),
    })
    return
  }
  if (!tabId) return
  switch (type) {
    case 'ready':
      send({ type: 'ready', tabId })
      break
    case 'saved': {
      const state = (e.state ?? null) as SavedState
      const leaveLosesWork = e.leaveLosesWork === true
      // 视图池的 LRU 靠这两个字段挑牺牲者（`leaveLosesWork` 是红线，见 artifact-view.ts）。
      // 只在渲染层转一手等于没记 —— 必须落进池里。
      const viewId = viewOfTab(tabId)
      if (viewId) setArtifactSaved(viewId, state, leaveLosesWork)
      send({ type: 'saved', tabId, state, leaveLosesWork })
      break
    }
    case 'place':
      send({ type: 'place', tabId, hash: String(e.hash ?? '') })
      break
    case 'close':
      send({ type: 'close', tabId })
      break
    case 'crashed':
      send({ type: 'crashed', tabId, reason: String(e.message ?? '') })
      break
    case 'error':
      send({ type: 'error', tabId, code: String(e.code ?? ''), message: String(e.message ?? '') })
      break
    default:
      break
  }
}

export function registerPlatformIpc(): void {
  if (registered) return
  if (!deps) throw new Error('configurePlatformIpc() first')
  registered = true
  const d = deps

  ipcMain.handle('platform:status', async () => {
    if (FAKE) return { ok: true, data: { state: 'ready', version: '0.17.0-fake' } }
    try {
      const s = await ensureDaemon()
      if (s.kind === 'ready') return { ok: true, data: { state: 'ready', version: s.version } }
      return { ok: false, code: s.kind === 'failed' ? s.code : 'PLATFORM_STARTING', error: s.kind === 'failed' ? s.message : 'daemon 正在启动' }
    } catch (e) {
      const s = getDaemonState()
      return { ok: false, code: 'PLATFORM_FAILED', error: (e as Error).message, data: s }
    }
  })

  ipcMain.handle('platform:open', async (_e, raw: unknown) => {
    const p = raw as { tabId?: unknown; artifactId?: unknown; rect?: unknown }
    if (typeof p?.tabId !== 'string' || typeof p.artifactId !== 'string' || !ARTIFACT_ID.test(p.artifactId)) {
      return fail('BAD_INPUT', 'tabId/artifactId 形状不对')
    }
    const tabId = p.tabId
    const artifactId = p.artifactId
    let viewId: string
    let embedUrl: string
    let title: string
    if (FAKE) {
      viewId = 'v1'
      embedUrl = `http://127.0.0.1:${process.env.FAKE_PLATFORM_PORT || '0'}/a/${artifactId}?oa_view=fake`
      // 不要编一个标题：假 bridge 回 artifactId 会把 renderer 里正确的产物标题
      // （来自库记录）覆盖成 `art_xxx`。空串 = 让调用方保留自己的标题。
      title = ''
    } else {
      // 首次打开可能正好撞上 daemon 启动：supervisor 先兜住，bridge 用短重试等它连上。
      const st = await ensureDaemon()
      if (st.kind !== 'ready') {
        return fail(st.kind === 'failed' ? st.code : 'PLATFORM_STARTING', st.kind === 'failed' ? st.message : 'daemon 正在启动')
      }
      let r = await d.bridgeRequest('platform_open', { artifact_id: artifactId }, 15_000)
      for (let i = 0; i < 5 && !r.ok && (r.code === 'PLATFORM_DOWN' || r.code === 'PLATFORM_STARTING'); i++) {
        await new Promise((res) => setTimeout(res, 400))
        r = await d.bridgeRequest('platform_open', { artifact_id: artifactId }, 15_000)
      }
      if (!r.ok || !r.data) return fail(r.code ?? 'BRIDGE_DOWN', r.error ?? 'bridge failed')
      viewId = String(r.data.view_id ?? '')
      embedUrl = String(r.data.embed_url ?? '')
      title = String(r.data.title ?? '')
    }
    const win = d.window()
    if (!win || win.isDestroyed()) return fail('NO_WINDOW', '窗口未就绪')
    try {
      const bounds = isValidRect(p.rect as never) ? (p.rect as { x: number; y: number; width: number; height: number }) : undefined
      // NEED_CLOSE = 池满且当下没有可牺牲的视图。常见成因不是「真的满」而是**刚连着开了几个**：
      // 先打开的几个还在加载，`saved` 还是 null，谁都不能牺牲。等它们报到 saved 再试一次，
      // 比让用户看到「最多 4 个」更接近他的意图。
      let v: ReturnType<typeof openArtifactView> | null = null
      for (let attempt = 0; attempt < 4 && !v; attempt++) {
        try {
          v = openArtifactView(win, { artifactId, viewId, embedUrl, bounds, zoom: win.webContents.getZoomFactor() })
        } catch (e) {
          const err = e as Error & { code?: string }
          if (err.code !== 'NEED_CLOSE' || attempt === 3) throw e
          await new Promise((res) => setTimeout(res, 700))
        }
      }
      if (!v) return fail('NEED_CLOSE', `同时最多打开 ${MAX_LIVE} 个产物页：先关掉一个产物标签再试`)
      bind(tabId, artifactId, v.id)
      return { ok: true, data: { tabId, viewId: v.id, title } }
    } catch (e) {
      const err = e as Error & { code?: string }
      return fail(err.code ?? 'VIEW_OPEN_FAILED', err.message)
    }
  })

  ipcMain.handle('platform:adopt', async (_e, raw: unknown) => {
    const p = raw as { tabId?: unknown; artifactId?: unknown; viewId?: unknown; embedUrl?: unknown; title?: unknown }
    if (typeof p?.tabId !== 'string' || typeof p.artifactId !== 'string' || !ARTIFACT_ID.test(p.artifactId)) {
      return fail('BAD_INPUT', 'tabId/artifactId 形状不对')
    }
    if (typeof p.viewId !== 'string' || !p.viewId || typeof p.embedUrl !== 'string' || !/^https?:\/\//.test(p.embedUrl)) {
      return fail('BAD_INPUT', 'viewId/embedUrl 形状不对')
    }
    const win = d.window()
    if (!win || win.isDestroyed()) return fail('NO_WINDOW', '窗口未就绪')
    try {
      // 采用（不是新建）：ticket 是 daemon 已经签好的，这里再 view.open 会让前一张票作废。
      const v = openArtifactView(win, { artifactId: p.artifactId, viewId: p.viewId, embedUrl: p.embedUrl })
      bind(p.tabId, p.artifactId, v.id)
      return { ok: true, data: { viewId: v.id, title: typeof p.title === 'string' ? p.title : '' } }
    } catch (e) {
      const err = e as Error & { code?: string }
      return fail(err.code ?? 'VIEW_OPEN_FAILED', err.message)
    }
  })

  ipcMain.handle('platform:close', async (_e, raw: unknown) => {
    const p = raw as { tabId?: unknown; force?: unknown }
    const tabId = typeof p?.tabId === 'string' ? p.tabId : ''
    const poolId = viewOfTab(tabId)
    // 视图可能已经被池淘汰（LRU）：标签关掉时 `tabArtifact` 也要清，否则它会让
    // 「已关闭的标签」还能被 reopen。
    if (!poolId) { unbind(tabId); return { ok: true } }
    const s = artifactViewState(poolId)
    if (!s.ok) { unbind(tabId); return { ok: true } }
    if (!p?.force && shouldConfirmClose(s.data)) return fail('NEEDS_CONFIRM', '有未保存内容')
    closeArtifactView(poolId)
    const pending = thumbTimers.get(poolId)
    if (pending) { clearTimeout(pending); thumbTimers.delete(poolId) }
    thumbAt.delete(poolId)
    unbind(tabId)
    if (!FAKE) await d.bridgeRequest('platform_close', { view_id: s.data.viewId }, 5_000)
    return { ok: true }
  })

  ipcMain.handle('platform:activate', async (_e, raw: unknown) => {
    const poolId = viewOfTab((raw as { tabId?: unknown })?.tabId)
    if (!poolId) return fail('NOT_FOUND', 'tab 没有产物视图')
    activateArtifactView(poolId)
    return { ok: true }
  })

  ipcMain.handle('platform:rect', async (_e, raw: unknown) => {
    const p = raw as { tabId?: unknown; rect?: unknown }
    const poolId = viewOfTab(p?.tabId)
    if (!poolId) return fail('NOT_FOUND', 'tab 没有产物视图')
    if (!isValidRect(p.rect as never)) return fail('BAD_RECT', 'rect 非法')
    const win = d.window()
    if (!win || win.isDestroyed()) return fail('NO_WINDOW', '窗口未就绪')
    // rect 是渲染层量的 CSS px；缩放过的主窗口（外观字体大小）必须换 DIP 再 setBounds。
    setArtifactBounds(poolId, p.rect as { x: number; y: number; width: number; height: number }, win.webContents.getZoomFactor())
    return { ok: true }
  })

  ipcMain.handle('platform:visible', async (_e, raw: unknown) => {
    const p = raw as { tabId?: unknown; visible?: unknown }
    const poolId = viewOfTab(p?.tabId)
    if (!poolId) return fail('NOT_FOUND', 'tab 没有产物视图')
    setArtifactVisible(poolId, !!p.visible)
    if (p.visible === true) scheduleThumb(poolId)
    return { ok: true }
  })

  ipcMain.handle('platform:reopen', async (_e, raw: unknown) => {
    const tabId = (raw as { tabId?: unknown })?.tabId
    if (typeof tabId !== 'string') return fail('BAD_INPUT', 'tabId')
    const artifactId = tabArtifact.get(tabId)
    if (!artifactId) return fail('NOT_FOUND', 'tab 没有 artifactId')
    const win = d.window()
    if (!win || win.isDestroyed()) return fail('NO_WINDOW', '窗口未就绪')
    try {
      let viewId = 'v1'
      let embedUrl = `http://127.0.0.1:${process.env.FAKE_PLATFORM_PORT || '0'}/a/${artifactId}?oa_view=fake`
      if (!FAKE) {
        // 崩溃重试常在 daemon 刚死/重启时发生：先探活，再让 bridge 短等连接。
        const st = await ensureDaemon()
        if (st.kind !== 'ready') {
          return fail(st.kind === 'failed' ? st.code : 'PLATFORM_STARTING', st.kind === 'failed' ? st.message : 'daemon 正在启动')
        }
        let r = await d.bridgeRequest('platform_open', { artifact_id: artifactId }, 15_000)
        for (let i = 0; i < 5 && !r.ok && (r.code === 'PLATFORM_DOWN' || r.code === 'PLATFORM_STARTING'); i++) {
          await new Promise((res) => setTimeout(res, 400))
          r = await d.bridgeRequest('platform_open', { artifact_id: artifactId }, 15_000)
        }
        if (!r.ok || !r.data) return fail(r.code ?? 'BRIDGE_DOWN', r.error ?? 'bridge failed')
        viewId = String(r.data.view_id ?? '')
        embedUrl = String(r.data.embed_url ?? '')
      }
      const v = openArtifactView(win, { artifactId, viewId, embedUrl })
      bind(tabId, artifactId, v.id)
      return { ok: true, data: { viewId: v.id } }
    } catch (e) {
      return fail('VIEW_OPEN_FAILED', (e as Error).message)
    }
  })

  ipcMain.handle('platform:sessions', async () => {
    if (FAKE) return { ok: true, data: { items: [] } }
    const r = await d.bridgeRequest('platform_sessions', {}, 10_000)
    return r.ok ? { ok: true, data: r.data } : fail(r.code ?? 'BRIDGE_DOWN', r.error ?? 'bridge failed')
  })

  // 选「这个产物的对话在哪个会话」：三种 mode 都由 bridge 执行（回执带 session_id/workspace）
  //   artifact  建/复用产物专属会话并 adopt（**唯一绑定**：没有"基于产物再新建"这一说）
  //   owner     回到产出它的会话
  //   session   把指定会话（payload.sessionId）认领成该产物的对话会话
  // 未知 mode 一律当 artifact（旧渲染层不会传新值，但白名单必须是显式的）。
  ipcMain.handle('platform:session-pick', async (_e, raw: unknown) => {
    const p = raw as { artifactId?: unknown; mode?: unknown; title?: unknown; sessionId?: unknown }
    const id = typeof p?.artifactId === 'string' ? p.artifactId.trim() : ''
    if (!id) return fail('INVALID_ARG', 'artifactId 为空')
    const rawMode = typeof p?.mode === 'string' ? p.mode : ''
    const mode = rawMode === 'owner' || rawMode === 'session' ? rawMode : 'artifact'
    if (FAKE) return { ok: true, data: { sessionId: 's-fake', title: p?.title ?? '', mode } }
    const r = await d.bridgeRequest('platform_session_pick', {
      artifact_id: id,
      mode,
      ...(typeof p?.title === 'string' && p.title ? { title: p.title } : {}),
      ...(typeof p?.sessionId === 'string' && p.sessionId ? { session_id: p.sessionId } : {}),
    }, 20_000)
    if (!r.ok) return fail(r.code ?? 'BRIDGE_DOWN', r.error ?? 'bridge failed')
    const data = (r.data ?? {}) as Record<string, unknown>
    return {
      ok: true,
      data: {
        sessionId: typeof data.session_id === 'string' ? data.session_id : '',
        title: typeof data.title === 'string' ? data.title : '',
        workspace: typeof data.workspace === 'string' ? data.workspace : '',
        mode: typeof data.mode === 'string' ? data.mode : mode,
      },
    }
  })

  ipcMain.handle('platform:theme', async (_e, raw: unknown) => {
    const p = raw as { scheme?: unknown; accent?: unknown; vars?: unknown }
    const scheme = p?.scheme === 'light' ? 'light' : 'dark'
    // 色板只来自渲染层的计算值：主进程再过滤一次（见 paletteCSS 的白名单/颜色校验）。
    const vars = p?.vars && typeof p.vars === 'object' ? (p.vars as Record<string, string>) : {}
    if (FAKE) return { ok: true }
    await setArtifactPalette({ scheme, vars }).catch(() => undefined)
    const r = await d.bridgeRequest('platform_set_theme', { scheme, accent: p?.accent }, 5_000)
    return r.ok ? { ok: true } : fail(r.code ?? 'BRIDGE_DOWN', r.error ?? 'bridge failed')
  })

  ipcMain.handle('platform:library:list', async () => {
    try {
      const items = await d.listLibrary()
      // owner 的「在线/离线」由 bridge 回填（扫描只读磁盘，恒 false —— 见 library-index 的注释）。
      // 拿不到 live 列表就保持 false：宁可显示离线，也不给一个假的绿点。
      const live = new Set<string>()
      try {
        const r = await d.bridgeRequest('platform_sessions', {}, 5_000)
        const list = (r.data as { live?: unknown } | undefined)?.live
        if (Array.isArray(list)) for (const id of list) if (typeof id === 'string') live.add(id)
      } catch { /* 列表降级：owner 全部按离线显示 */ }
      return {
        ok: true,
        data: { items: items.map((it) => (it.owner ? { ...it, owner: { ...it.owner, live: live.has(it.owner.session) } } : it)) },
      }
    } catch (e) {
      return fail('LIBRARY_SCAN_FAILED', (e as Error).message)
    }
  })
}
