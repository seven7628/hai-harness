#!/usr/bin/env electron
// canvas_live_layer_e2e.cjs — 画布单 hot live 层（P1-A）的原生 e2e：真 Electron、真 bridge、
// 真预览宿主 cookie、真 WebContentsView。不用 Playwright，也不 mock 任何一层。
//
// 为什么必须有一条真的（单测证明不了的四件事）：
//   1. **cookie**：预览内容的鉴权是「视图 Cookie + SameSite=Strict」
//      （desktop/bridge/preview_host.go）。单测里的 URL 只是一张字符串，只有真的用
//      `persist:gocode-browser` 这个 partition 加载、真的被预览宿主下发 `hai_art_*`，
//      才能证明「画布 live 视图能进得去」；
//   2. **原生视图的矩形**：`setBounds` 越界不报错，只会把视图画到别处。只有真的
//      `WebContentsView` 才能读到 `getBounds()` 并和窗口内容区对账；
//   3. **可见性确实落到了原生 API**：Electron 的 `View` 只有 `setVisible` 没有 getVisible，
//      所以这里在创建主窗口之前**包一层** `WebContentsView.prototype.setVisible/setBounds`，
//      断言「隐藏 = 真的调了 setVisible(false)」，而不是只看我们自己的状态字符串；
//   4. **IPC 信任闸**：`render:open` 只认主窗口主 frame。这条用一个**另一个窗口**的
//      真 IPC 往返来证明（它必须拿到 FORBIDDEN）。
//
// 覆盖（计划 §4.5.1 几何 / §4.6.2 协议 / §4.6.7 事件 / §4.8 安全 / I1 / I7 / I9）：
//   ① 用真预览 URL 打开 → mounting → live；页面标题是 fixture 的（真加载了那一版）；
//   ② 视图 bounds = 请求的整数 DIP；且整个窗口只有 **1 个** live 视图（I1）；
//   ③ 越界矩形只画交集（视图不越出窗口）；完全在外 ⇒ 隐藏 + setVisible(false)；
//   ④ hide 之后**不会**自动恢复（restore only when asked）；
//   ⑤ close 之后视图仍活着（复用语义），再 open 同一个 webContents；
//   ⑥ 未签发的 URL / file:// / 目标不一致 / 已有 live 目标 各自的错误码；
//   ⑦ 另一个窗口发 render:open ⇒ FORBIDDEN（isTrustedIpcSender 真的在拦）。
//
// 用法（先构建三个产物）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   (cd ../.. && CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
//   npm run e2e:canvas-live-layer:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist-electron / dist / hai-bridge / go）。
const { app, BrowserWindow, WebContentsView, session } = require('electron')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const goEnv = { ...process.env, HOME: ORIG_HOME }

class Precondition extends Error {}

let checks = 0
const fails = []
function check(label, cond, detail = '') {
  checks += 1
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}
function info(label, value) {
  console.log(`  · ${label}：${typeof value === 'string' ? value : JSON.stringify(value)}`)
}

function makeTemp(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

async function waitFor(fn, { timeout = 30000, label = '条件', interval = 120 } = {}) {
  const end = Date.now() + timeout
  let last
  while (Date.now() < end) {
    try {
      const v = await fn()
      if (v) return v
      last = v
    } catch (e) {
      last = e
    }
    await sleep(interval)
  }
  throw new Error(`等待超时：${label}${last instanceof Error ? `（${last.message}）` : ''}`)
}

async function waitForWindow() {
  return await waitFor(() => BrowserWindow.getAllWindows()[0] || null, { label: '主窗口', timeout: 30000 })
}

async function evalIn(wc, expr) {
  return wc.executeJavaScript(`(async () => { ${expr} })()`, true)
}

// —— 原生 API 观测：在应用创建窗口**之前**包一层 prototype ——
// 这不是 mock（真实方法照常执行），只是记账。Electron 的 View 没有 getVisible，
// 不记账就只能相信我们自己的状态字符串。
const visibleCalls = []
const boundsCalls = []
const origSetVisible = WebContentsView.prototype.setVisible
const origSetBounds = WebContentsView.prototype.setBounds
WebContentsView.prototype.setVisible = function (v) {
  visibleCalls.push({ view: this, visible: v === true, at: Date.now() })
  return origSetVisible.call(this, v)
}
WebContentsView.prototype.setBounds = function (b) {
  boundsCalls.push({ view: this, x: b.x, y: b.y, width: b.width, height: b.height, at: Date.now() })
  return origSetBounds.call(this, b)
}
/** 只看挂在**这一个**视图上的调用（主窗口自己的 content view 也会调 setVisible）。 */
const callsFor = (list, view) => list.filter((c) => c.view === view)

/** 主窗口上的 live 视图（= 子视图里 URL 是 127.0.0.1 预览源的那一个）。 */
function liveViews(win) {
  let children = []
  try {
    children = win.contentView.children || []
  } catch {
    return []
  }
  return children.filter((v) => {
    try {
      const wc = v && v.webContents
      return !!wc && !wc.isDestroyed() && /^http:\/\/127\.0\.0\.1:/.test(wc.getURL())
    } catch {
      return false
    }
  })
}

/** 换掉预览 URL 的路径签名段（形状仍然合法，但没被签发过）。 */
function withSignature(raw, sig) {
  const u = new URL(raw)
  const segs = u.pathname.split('/') // ['', slug, id, version, sig, ...rel]
  segs[4] = sig
  u.pathname = segs.join('/')
  return u.href
}

function seedTool() {
  const bin = path.join(makeTemp('hai-live-e2e-bin-'), 'seed_canvas')
  execFileSync('go', ['build', '-o', bin, './desktop/app/e2e/native/seed_canvas'], {
    cwd: REPO, env: goEnv, stdio: ['ignore', 'pipe', 'pipe'],
  })
  return bin
}

function runSeed(bin, args, label) {
  try {
    const out = execFileSync(bin, args, { cwd: REPO, encoding: 'utf8', env: goEnv })
    const line = out.trim().split('\n').filter(Boolean).pop() ?? ''
    return JSON.parse(line)
  } catch (e) {
    throw new Precondition(`${label}失败：${e.message}`)
  }
}

// —— 前置检查：缺产物就 2（不是断言失败，别让人以为是产品坏了）——
const dataDir = makeTemp('hai-live-e2e-data-')
const ws = makeTemp('hai-live-e2e-ws-')
const BRIDGE = process.env.GO_CODE_DESKTOP_BIN || path.join(APP, 'dist', 'hai-bridge')

const missing = []
if (!fs.existsSync(path.join(APP, 'dist-electron', 'main.js'))) missing.push('dist-electron/main.js（先 npm run build:electron）')
if (!fs.existsSync(path.join(APP, 'dist-electron', 'live-layer.js'))) missing.push('dist-electron/live-layer.js（先 npm run build:electron）')
if (!fs.existsSync(path.join(APP, 'dist', 'index.html'))) missing.push('dist/index.html（先 npx vite build）')
if (!fs.existsSync(BRIDGE)) missing.push(`${BRIDGE}（先 go build -o desktop/app/dist/hai-bridge ./desktop/bridge）`)
if (missing.length) {
  console.error('前置不满足：\n  · ' + missing.join('\n  · '))
  app.exit(2)
}

process.env.GO_CODE_DESKTOP_BIN = BRIDGE
process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
process.env.HAI_E2E = '1'
// 采集/测试窗口的关闭不该把进程带走（与 artifact_snapshot_e2e 同一口径）。
app.on('window-all-closed', () => { /* 由脚本自己决定何时退出 */ })

const RECT = { x: 120, y: 140, width: 520, height: 380 }
const VIEWPORT = { w: RECT.width, h: RECT.height }

const winPromise = waitForWindow()
require(path.join(APP, 'dist-electron', 'main.js'))

let mainWin = null
winPromise.then((w) => { mainWin = w })

async function main(win) {
  const seeded = runSeed(seedTool(), [ws], '种画布产物')
  info('seeded', { id: seeded.desktop.id, version: seeded.desktop.version, entry: seeded.desktop.entry })
  console.log(`  · 工作区 ${ws}`)

  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron */ }

  // 主进程侧的事件出口观测：证明 render:state 真的经 sendToRenderer 发给了渲染层。
  const sent = []
  const origSend = win.webContents.send.bind(win.webContents)
  win.webContents.send = (channel, ...args) => {
    if (channel === 'render:state') sent.push(args[0])
    return origSend(channel, ...args)
  }

  const e2e = await waitFor(() => globalThis.__haiLiveE2E || null, { label: '__haiLiveE2E 钩子', timeout: 20000 })
  const layer = await waitFor(() => e2e.layer(), { label: 'live 层实例', timeout: 20000 })
  const events = []
  layer.onEvent((ev) => events.push(ev))

  console.log('\n[1] 真预览 URL → open → mounting → live')
  const preview = await e2e.mintPreview({ workspace: ws, id: seeded.desktop.id, version: seeded.desktop.version, entry: seeded.desktop.entry })
  check('artifact:preview 拿到签名 URL', preview.ok === true && typeof preview.url === 'string' && preview.url.startsWith('http://127.0.0.1:'))
  if (!preview.ok) throw new Precondition(`预览 URL 失败：${preview.error}`)
  check('预览 URL 的版本 = seed 的那一版', preview.version === seeded.desktop.version, `${preview.version} vs ${seeded.desktop.version}`)

  const opened = layer.open({
    workspace: ws,
    artifactId: seeded.desktop.id,
    version: seeded.desktop.version,
    entry: seeded.desktop.entry,
    srcPath: `artifact:${seeded.desktop.id}@v${seeded.desktop.version}`,
    boardId: seeded.board.id,
    nodeId: 'n-desktop',
    url: preview.url,
    viewport: VIEWPORT,
    rect: RECT,
  })
  check('open 成功且回 mounting', opened.ok === true && opened.state === 'mounting', JSON.stringify(opened))
  check('open 回执里的 bounds = 请求的整数 DIP', JSON.stringify(opened.bounds) === JSON.stringify(RECT), JSON.stringify(opened.bounds))
  check('挂载中已经有视图 setVisible(true)', visibleCalls.some((c) => c.visible === true))
  check('setBounds 收到的是整数矩形', boundsCalls.some((b) => b.x === RECT.x && b.y === RECT.y && b.width === RECT.width && b.height === RECT.height))

  const liveEv = await waitFor(() => events.find((e) => e.state === 'live'), { label: 'live 状态', timeout: 25000 })
  check('did-finish-load → live', liveEv.reason === 'document-committed', liveEv.reason)
  check('事件带 sessionId / viewId=lv1 / epoch>0', !!liveEv.sessionId && liveEv.viewId === 'lv1' && liveEv.epoch > 0, JSON.stringify({ s: liveEv.sessionId, v: liveEv.viewId, e: liveEv.epoch }))
  check('viewportMatch=true（bounds ≡ 设计视口，I7 的 100% 态）', liveEv.viewportMatch === true, String(liveEv.viewportMatch))
  check('scale=1', liveEv.scale === 1, String(liveEv.scale))
  check('render:state 真的发给了渲染层（sendToRenderer 被调用）', sent.some((e) => e.state === 'live'), `sent=${sent.length}`)

  console.log('\n[2] 原生视图：只有 1 个、bounds 与回执一致、页面真的是那一版')
  const views = liveViews(win)
  check('主窗口上恰好 1 个 live 视图（I1）', views.length === 1, `实际 ${views.length}`)
  const view = views[0]
  if (!view) throw new Error('没有 live 视图，后续断言无法进行')
  const nativeBounds = view.getBounds()
  check('原生 getBounds() = 请求的整数矩形', JSON.stringify(nativeBounds) === JSON.stringify(RECT), JSON.stringify(nativeBounds))
  const content = win.getContentBounds()
  check(
    '视图完全落在窗口内容区内（不越界）',
    nativeBounds.x >= 0 && nativeBounds.y >= 0 && nativeBounds.x + nativeBounds.width <= content.width && nativeBounds.y + nativeBounds.height <= content.height,
    JSON.stringify({ nativeBounds, content: { w: content.width, h: content.height } }),
  )
  const title = await view.webContents.executeJavaScript('document.title', true)
  check('live 视图里真的是 fixture 那一版页面', title === 'Canvas Fixture · Desktop 1440', String(title))
  const marker = await view.webContents.executeJavaScript('(document.body.innerText || "").slice(0, 200)', true)
  check('页面正文里有 fixture 的顶部标记', String(marker).includes('DESKTOP 1440'), String(marker).slice(0, 80))

  const cookies = await session.fromPartition('persist:gocode-browser').cookies.get({ url: preview.url })
  const viewCookie = cookies.find((c) => String(c.name).startsWith('hai_art_'))
  check('预览宿主下发了视图 Cookie（hai_art_*，鉴权真的走通了）', !!viewCookie, `cookies=${cookies.map((c) => c.name).join(',') || '无'}`)
  check('视图 Cookie 是 HttpOnly + SameSite=Strict', !!viewCookie && viewCookie.httpOnly === true && (viewCookie.sameSite === 'strict' || viewCookie.sameSite === 'Strict'), JSON.stringify(viewCookie && { h: viewCookie.httpOnly, s: viewCookie.sameSite, p: viewCookie.path }))

  console.log('\n[3] 几何：越界只画交集；完全在外 ⇒ 隐藏（原生 setVisible(false)）')
  const clippedRect = { x: -80, y: -40, width: 400, height: 300 }
  const r1 = layer.setRect(clippedRect, 1, { seq: 1 })
  const expected = { x: 0, y: 0, width: 320, height: 260 }
  check('越界矩形被夹到窗口内容区', r1.ok === true && JSON.stringify(r1.bounds) === JSON.stringify(expected), JSON.stringify(r1.bounds))
  check('原生 bounds 同步为交集（视图不画到窗口外）', JSON.stringify(view.getBounds()) === JSON.stringify(expected), JSON.stringify(view.getBounds()))

  const hiddenBefore = callsFor(visibleCalls, view).filter((c) => c.visible === false).length
  const outside = layer.setRect({ x: -9000, y: -9000, width: 400, height: 300 }, 1, { seq: 2 })
  check('完全在窗口外 → visible=false', outside.ok === true && outside.visible === false, JSON.stringify(outside))
  check('状态变成 hidden，reason=outside-window', layer.status().state === 'hidden' && layer.status().reason === 'outside-window', `${layer.status().state}/${layer.status().reason}`)
  check('原生 setVisible(false) 被调用了（不是只改状态字符串）', callsFor(visibleCalls, view).filter((c) => c.visible === false).length > hiddenBefore)
  check('隐藏时 bounds 不会被设成窗口外的矩形', view.getBounds().x >= 0 && view.getBounds().y >= 0, JSON.stringify(view.getBounds()))

  // 迟到的旧矩形（seq 更小）必须被丢弃
  const stale = layer.setRect({ x: 10, y: 10, width: 100, height: 100 }, 1, { seq: 1 })
  check('seq 更小的矩形被丢弃（stale=true）', stale.ok === true && stale.stale === true, JSON.stringify(stale))

  console.log('\n[4] 隐藏之后不自动恢复；显式 rect 才回来')
  layer.setRect(RECT, 1, { seq: 3 })
  check('重新给合法矩形 → live', layer.status().state === 'live', layer.status().state)
  layer.hide('window-blur')
  check('hide(window-blur) → hidden', layer.status().state === 'hidden' && layer.status().reason === 'window-blur', `${layer.status().state}/${layer.status().reason}`)
  await sleep(250)
  check('等待 250ms 也不会自己冒出来（restore only when asked）', layer.status().state === 'hidden', layer.status().state)
  // visible 是三态：省略 = 保持当前意图（这里仍是 hidden），true = 显式恢复。
  layer.setRect(RECT, 1, { seq: 4 })
  check('只给 rect（visible 省略）不会偷偷恢复', layer.status().state === 'hidden', layer.status().state)
  layer.setRect(RECT, 1, { seq: 5, visible: true })
  check('显式 visible:true 后才恢复 live', layer.status().state === 'live', layer.status().state)

  console.log('\n[5] 单目标 / 复用：换目标要 replace，close 后视图仍活着')
  const busy = layer.open({
    workspace: ws,
    artifactId: seeded.desktop.id,
    version: seeded.desktop.version,
    entry: seeded.desktop.entry,
    nodeId: 'n-other',
    url: preview.url,
    viewport: VIEWPORT,
    rect: RECT,
  })
  check('另一个目标不带 replace → LIVE_BUSY', busy.ok === false && busy.code === 'LIVE_BUSY', JSON.stringify(busy))
  check('LIVE_BUSY 回执带当前 sessionId', busy.ok === false && busy.sessionId === layer.status().sessionId)

  const beforeClose = view.webContents.id
  const closed = layer.close()
  check('close 成功', closed.ok === true && closed.closed === true, JSON.stringify(closed))
  check('close 之后没有会话（status.state = idle）', layer.status().state === 'idle' && layer.status().sessionId === null, JSON.stringify(layer.status().state))
  check('close 不销毁视图（复用比重建快）', !view.webContents.isDestroyed(), '视图已被销毁')
  check('close 之后原生视图不可见', callsFor(visibleCalls, view).at(-1)?.visible === false)

  const reopened = layer.open({
    workspace: ws,
    artifactId: seeded.desktop.id,
    version: seeded.desktop.version,
    entry: seeded.desktop.entry,
    nodeId: 'n-desktop',
    url: preview.url,
    viewport: VIEWPORT,
    rect: RECT,
  })
  check('再 open 成功', reopened.ok === true, JSON.stringify(reopened))
  const again = await waitFor(() => reopened.ok && events.find((e) => e.state === 'live' && e.sessionId === reopened.sessionId), { label: '第二次 live', timeout: 25000 })
  check('第二次 live 用同一个 webContents（一个视图，不新建）', liveViews(win).length === 1 && liveViews(win)[0].webContents.id === beforeClose, `${liveViews(win).length}/${liveViews(win)[0]?.webContents.id} vs ${beforeClose}`)
  check('第二次 live 的事件是新的 sessionId', again.sessionId !== liveEv.sessionId, `${again.sessionId} vs ${liveEv.sessionId}`)

  console.log('\n[6] 安全闸：未签发 / file:// / 目标不一致')
  const forged = withSignature(preview.url, 'ZzYyXxWwVvUuTtSsRrQqPp')
  const rForged = layer.open({
    workspace: ws,
    artifactId: seeded.desktop.id,
    version: seeded.desktop.version,
    entry: seeded.desktop.entry,
    url: forged,
    viewport: VIEWPORT,
    rect: RECT,
    replace: true,
  })
  check('形状合法但未签发的 URL → URL_NOT_ISSUED', rForged.ok === false && rForged.code === 'URL_NOT_ISSUED', JSON.stringify(rForged))

  const rFile = layer.open({
    workspace: ws,
    artifactId: seeded.desktop.id,
    version: seeded.desktop.version,
    entry: seeded.desktop.entry,
    url: 'file:///etc/passwd',
    viewport: VIEWPORT,
    rect: RECT,
    replace: true,
  })
  check('file:// → URL_NOT_ALLOWED', rFile.ok === false && rFile.code === 'URL_NOT_ALLOWED', JSON.stringify(rFile))

  const rMismatch = layer.open({
    workspace: ws,
    artifactId: seeded.desktop.id,
    version: seeded.desktop.version + 1,
    entry: seeded.desktop.entry,
    url: preview.url,
    viewport: VIEWPORT,
    rect: RECT,
    replace: true,
  })
  check('请求版本与 URL 版本不一致 → TARGET_MISMATCH', rMismatch.ok === false && rMismatch.code === 'TARGET_MISMATCH', JSON.stringify(rMismatch))
  check('被拒绝的 open 不会把现有会话挤掉', layer.status().state === 'live' && layer.status().sessionId === again.sessionId, `${layer.status().state}/${layer.status().sessionId}`)

  console.log('\n[7] IPC 信任闸：另一个窗口发 render:open ⇒ FORBIDDEN')
  const scratch = new BrowserWindow({
    show: false,
    webPreferences: {
      preload: path.join(APP, 'dist-electron', 'preload.js'),
      contextIsolation: true,
      nodeIntegration: false,
      sandbox: false,
    },
  })
  try {
    await scratch.loadURL('about:blank')
    const reply = await evalIn(scratch.webContents, `
      const claim = window.__haiClaimHostApi
      if (typeof claim !== 'function') return { ok: false, error: 'no-preload-claim' }
      const api = claim()
      if (!api) return { ok: false, error: 'claim-null' }
      return await api.renderOpen({
        workspace: ${JSON.stringify(ws)},
        artifactId: ${JSON.stringify(seeded.desktop.id)},
        version: ${seeded.desktop.version},
        entry: ${JSON.stringify(seeded.desktop.entry)},
        url: ${JSON.stringify(preview.url)},
        viewport: ${JSON.stringify(VIEWPORT)},
        rect: ${JSON.stringify(RECT)},
      })
    `)
    check('非主窗口发 render:open → FORBIDDEN', reply && reply.ok === false && reply.code === 'FORBIDDEN', JSON.stringify(reply))
    check('被拒绝后主窗口的 live 会话没被动过', layer.status().sessionId === again.sessionId, `${layer.status().sessionId}`)
  } finally {
    if (!scratch.isDestroyed()) scratch.destroy()
  }

  console.log('\n[8] 收尾：dispose 把视图从窗口上摘掉')
  layer.dispose()
  check('dispose 之后视图不再挂在主窗口上', liveViews(win).length === 0, `实际 ${liveViews(win).length}`)
  check('dispose 是幂等的', (() => { try { layer.dispose(); return true } catch { return false } })())
  check('事件里有 closed/disposed', events.some((e) => e.state === 'closed' && e.reason === 'disposed'))

  console.log('\n—— 关键数字 ——')
  info('几何', { 请求: RECT, 窗口内容: { w: content.width, h: content.height }, 交集: expected })
  info('状态事件', events.map((e) => `${e.state}:${e.reason}`).join(' → '))
  info('原生调用', { setVisible: visibleCalls.length, setBounds: boundsCalls.length, liveViews: liveViews(win).length })
  info('cookie', viewCookie && { name: viewCookie.name, path: viewCookie.path, httpOnly: viewCookie.httpOnly, sameSite: viewCookie.sameSite })

  console.log(`\n${fails.length ? '❌' : '✅'} canvas live layer e2e：${checks - fails.length}/${checks} 通过${fails.length ? `，${fails.length} 失败` : ''}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

app.whenReady().then(async () => {
  let code = 1
  try {
    code = await main(await winPromise)
  } catch (e) {
    if (e instanceof Precondition) {
      console.error(`\n⛔ 前置不满足：${e.message}`)
      code = 2
    } else {
      console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
      if (mainWin && !mainWin.isDestroyed()) {
        try {
          const dump = await mainWin.webContents.executeJavaScript(`({
            text: (document.body.innerText || '').slice(0, 800),
            views: 0,
          })`)
          console.error('[debug]', JSON.stringify(dump, null, 2))
        } catch { /* ignore */ }
      }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
