#!/usr/bin/env electron
// P0 产物平台打开/布局 e2e：假 bridge + 本地 Shell 页 + 临时 OA home。
// 不启动真 OA；真协议由 platform/oa_e2e 覆盖。
const { app, BrowserWindow, dialog, webContents } = require('electron')
const fs = require('node:fs')
const http = require('node:http')
const os = require('node:os')
const path = require('node:path')
const { seedOpenArtifact } = require('./_seed_open_artifact.cjs')

const APP = path.resolve(__dirname, '..', '..')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'hai-platform-e2e-'))
const oaHome = path.join(dataDir, '.agents', 'open-artifact')
const wsDir = fs.mkdtempSync(path.join(os.tmpdir(), 'hai-platform-ws-'))
seedOpenArtifact(oaHome, { id: 'art_demodeck01', title: 'Demo deck', type: 'slides', next: 8 })

const server = http.createServer((_req, res) => {
  res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' })
  res.end('<!doctype html><html><body><h1 id="oa-shell">OA fake shell</h1></body></html>')
})
server.listen(0, '127.0.0.1', () => {
  const port = server.address().port
  process.env.FAKE_PLATFORM_PORT = String(port)
  process.env.HOME = dataDir
  process.env.HAI_DATA_DIR = dataDir
  process.env.HAI_E2E = '1'
  process.env.HAI_PLATFORM_V3 = '1'
  process.env.HAI_PLATFORM_NO_DAEMON = '1'
  process.env.HAI_PLATFORM_FAKE = '1'
  process.env.HAI_PLATFORM_RUNTIME_DIR = path.join(APP, 'resources', 'open-artifact')
  process.env.HAI_PLATFORM_ROOTS_BASE = dataDir
  process.env.OPEN_ARTIFACT_HOME = oaHome
  process.env.GO_CODE_DESKTOP_BIN = path.join(APP, 'dist', 'hai-bridge')
  dialog.showOpenDialog = async () => ({ canceled: false, filePaths: [wsDir] })
  require(path.join(APP, 'dist-electron', 'main.js'))
})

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

const evalIn = (wc, expr) => wc.executeJavaScript(`(async () => { ${expr} })()`, true)
const rectOf = (win, sel) => evalIn(win.webContents, `
  const el = document.querySelector(${JSON.stringify(sel)});
  if (!el) return null;
  const r = el.getBoundingClientRect();
  if (!r.width || !r.height) return null;
  return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
`)

async function click(win, sel) {
  const p = await waitFor(() => rectOf(win, sel), { label: sel })
  win.webContents.sendInputEvent({ type: 'mouseMove', x: p.x, y: p.y })
  await sleep(30)
  win.webContents.sendInputEvent({ type: 'mouseDown', x: p.x, y: p.y, button: 'left', clickCount: 1 })
  win.webContents.sendInputEvent({ type: 'mouseUp', x: p.x, y: p.y, button: 'left', clickCount: 1 })
}

function artifactWebContents() {
  return webContents.getAllWebContents().find((wc) => !wc.isDestroyed() && /\/a\/art_demodeck01\?oa_view=/.test(wc.getURL()))
}

let debugWin = null
app.whenReady().then(async () => {
  let code = 1
  try {
    const win = await waitFor(() => BrowserWindow.getAllWindows()[0], { label: '主窗口' })
    debugWin = win
    await waitFor(() => evalIn(win.webContents, `return (document.body?.innerText || '').length > 20`), { label: 'renderer' })

    const picked = await evalIn(win.webContents, `const b=[...document.querySelectorAll('button')].find((x)=>(x.textContent||'').includes('选择工作区')); if(!b) return false; b.click(); return true`)
    check('选择工作区按钮', picked === true)
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('button[aria-label="产物"]')`), { label: '左栏产物入口' })
    await click(win, 'button[aria-label="产物"]')
    await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.library-card')`), { label: 'library card' })
    const card = await evalIn(win.webContents, `return document.querySelector('.library-card')?.innerText || ''`)
    check('卡片有 v7', card.includes('v7'), card)
    check('卡片有入口', card.includes('project/deck.json'), card)

    await click(win, '.library-card')
    const wc = await waitFor(artifactWebContents, { label: 'artifact WebContentsView', timeout: 15000 })
    const url = wc.getURL()
    check('WebContentsView 带 ticket', url.includes('oa_view=fake'), url)
    const h1 = await waitFor(() => evalIn(wc, `return document.querySelector('#oa-shell')?.textContent || ''`), { label: 'shell page' })
    check('Shell 页面渲染', h1 === 'OA fake shell', h1)

    let loads = 0
    wc.on('did-start-loading', () => { loads++ })
    await click(win, '.artifact-tabbar__actions button[title^="放大"]')
    await sleep(500)
    check('放大不 reload', loads === 0, `loads=${loads}`)
    check('放大后 URL 不变', artifactWebContents()?.getURL() === url)

    code = fails.length ? 1 : 0
    console.log(fails.length ? `\n❌ ${fails.length} failed` : '\n✅ platform open e2e passed')
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e?.stack ?? e}`)
    if (debugWin && !debugWin.isDestroyed()) {
      console.error('[debug] url=', debugWin.webContents.getURL(), 'title=', debugWin.webContents.getTitle(), 'crashed=', debugWin.webContents.isCrashed())
      try {
        const d = await evalIn(debugWin.webContents, `return ({ url: location.href, ready: document.readyState, text: (document.body?.innerText||'').slice(0,1500), html: (document.documentElement?.outerHTML||'').slice(0,1500) })`)
        console.error('[debug]', JSON.stringify(d, null, 2))
      } catch (x) { console.error('[debug failed]', x?.message ?? x) }
    }
  } finally {
    server.close()
    try { app.exit(code) } catch { process.exit(code) }
  }
})
