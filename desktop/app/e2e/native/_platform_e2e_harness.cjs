// 产物平台原生 e2e 的共享壳：临时 HOME/OA home、本地 Shell、假 bridge seam、DOM 操作。
// 不启动真 OA/真 daemon；协议由 Go 侧测试覆盖，这里只钉 Electron 的视图/布局/关闭路径。
const { app, BrowserWindow, dialog, webContents } = require('electron')
const fs = require('node:fs')
const http = require('node:http')
const os = require('node:os')
const path = require('node:path')

const APP = path.resolve(__dirname, '..', '..')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

function makeChecks() {
  const fails = []
  const check = (label, cond, detail = '') => {
    if (cond) console.log(`  ✅ ${label}`)
    else {
      fails.push(label)
      console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
    }
  }
  return { fails, check }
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

const evalIn = (wc, expr) => wc.executeJavaScript(`(async () => { ${expr} })()`, true)
const rectOf = (win, sel) => evalIn(win.webContents, `
  const el = document.querySelector(${JSON.stringify(sel)});
  if (!el) return null;
  const r = el.getBoundingClientRect();
  if (!r.width || !r.height) return null;
  return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) };
`)
const boxOf = (win, sel) => evalIn(win.webContents, `
  const el = document.querySelector(${JSON.stringify(sel)});
  if (!el) return null;
  const r = el.getBoundingClientRect();
  return { x: Math.round(r.left), y: Math.round(r.top), width: Math.round(r.width), height: Math.round(r.height) };
`)

/** 真拖拽（mouseDown → 多步 mouseMove → mouseUp）：面板分隔条只认真实指针序列。 */
async function realDrag(win, from, to, steps = 8) {
  const wc = win.webContents
  const x1 = Math.round(from.x)
  const y1 = Math.round(from.y)
  const x2 = Math.round(to.x)
  const y2 = Math.round(to.y)
  wc.sendInputEvent({ type: 'mouseMove', x: x1, y: y1 })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: x1, y: y1, button: 'left', clickCount: 1 })
  for (let i = 1; i <= steps; i++) {
    await sleep(18)
    wc.sendInputEvent({
      type: 'mouseMove',
      x: Math.round(x1 + (x2 - x1) * i / steps),
      y: Math.round(y1 + (y2 - y1) * i / steps),
      button: 'left',
      buttons: 1,
    })
  }
  await sleep(40)
  wc.sendInputEvent({ type: 'mouseUp', x: x2, y: y2, button: 'left', clickCount: 1 })
  return { x1, y1, x2, y2 }
}

async function click(win, sel) {
  const p = await waitFor(() => rectOf(win, sel), { label: sel })
  win.webContents.sendInputEvent({ type: 'mouseMove', x: p.x, y: p.y })
  await sleep(30)
  win.webContents.sendInputEvent({ type: 'mouseDown', x: p.x, y: p.y, button: 'left', clickCount: 1 })
  win.webContents.sendInputEvent({ type: 'mouseUp', x: p.x, y: p.y, button: 'left', clickCount: 1 })
}

/** 原生 input/select 的受控组件：必须走原型 setter + input/change，React 才看得到。 */
async function setControl(win, sel, value, kind = 'input') {
  return evalIn(win.webContents, `
    const el = document.querySelector(${JSON.stringify(sel)});
    if (!el) return false;
    const proto = ${kind === 'select' ? 'HTMLSelectElement' : 'HTMLInputElement'}.prototype;
    Object.getOwnPropertyDescriptor(proto, 'value').set.call(el, ${JSON.stringify(value)});
    el.dispatchEvent(new Event(${JSON.stringify(kind === 'select' ? 'change' : 'input')}, { bubbles: true }));
    return true;
  `)
}

function artifactWebContents(id = 'art_demodeck01') {
  return webContents.getAllWebContents().find((wc) => !wc.isDestroyed() && new RegExp(`/a/${id}\\?oa_view=`).test(wc.getURL()))
}

/**
 * 启动一个 e2e 实例。**必须在 app ready 之前调用**（main 在模块顶层注册
 * `protocol.registerSchemesAsPrivileged`）。seed(oaHome, { wsDir }) 负责写 records。
 *
 * 返回 `{ listening, ready }`：listening 在本地 Shell 端口就绪时 resolve，
 * ready 在主窗口 renderer 可交互时 resolve。
 */
function boot({ seed, title = 'platform-e2e' } = {}) {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), `hai-${title}-`))
  const oaHome = path.join(dataDir, '.agents', 'open-artifact')
  const wsDir = fs.mkdtempSync(path.join(os.tmpdir(), `hai-${title}-ws-`))
  seed(oaHome, { wsDir })

  const server = http.createServer((_req, res) => {
    res.writeHead(200, { 'content-type': 'text/html; charset=utf-8' })
    res.end('<!doctype html><html><body><h1 id="oa-shell">OA fake shell</h1></body></html>')
  })
  const listening = new Promise((resolve, reject) => {
    server.once('error', reject)
    server.listen(0, '127.0.0.1', () => {
      process.env.FAKE_PLATFORM_PORT = String(server.address().port)
      resolve()
    })
  })

  process.env.HOME = dataDir
  process.env.HAI_DATA_DIR = dataDir
  process.env.HAI_E2E = '1'
  process.env.HAI_PLATFORM_V3 = '1'
  process.env.HAI_PLATFORM_NO_DAEMON = '1'
  process.env.HAI_PLATFORM_FAKE = '1'
  process.env.HAI_PLATFORM_ROOTS_BASE = dataDir
  // e2e 从 e2e/native 启动时 appPath 不是应用根：类型清单必须显式指到 resources。
  process.env.HAI_PLATFORM_RUNTIME_DIR = path.join(APP, 'resources', 'open-artifact')
  process.env.OPEN_ARTIFACT_HOME = oaHome

  // 隔离 userData：否则会继承真实安装里的标签/会话（曾经把旧 embed 标签的 attach
  // 带进 e2e，日志里出现与断言无关的 [EMBED]），也会和正在运行的 HAI 抢单例。
  app.setPath('userData', path.join(dataDir, 'userData'))
  dialog.showOpenDialog = async () => ({ canceled: false, filePaths: [wsDir] })
  require(path.join(APP, 'dist-electron', 'main.js'))

  const ready = (async () => {
    const win = await waitFor(() => BrowserWindow.getAllWindows()[0], { label: '主窗口' })
    await waitFor(() => evalIn(win.webContents, `return (document.body?.innerText || '').length > 20`), { label: 'renderer' })
    return win
  })()

  return { app, server, listening, ready, dataDir, oaHome, wsDir }
}

/** 统一入口：点「选择工作区」→ 左栏「产物」→ 等卡片。 */
async function openLibrary(win) {
  const picked = await evalIn(win.webContents, `const b=[...document.querySelectorAll('button')].find((x)=>(x.textContent||'').includes('选择工作区')); if(!b) return false; b.click(); return true`)
  if (!picked) throw new Error('没有「选择工作区」按钮')
  await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('button[aria-label="产物"]')`), { label: '左栏产物入口' })
  await click(win, 'button[aria-label="产物"]')
  await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.library-card')`), { label: 'library card' })
}

function finish(server, code) {
  server.close()
  try { app.exit(code) } catch { process.exit(code) }
}

module.exports = { realDrag, APP, sleep, makeChecks, waitFor, evalIn, rectOf, boxOf, click, setControl, artifactWebContents, boot, openLibrary, finish }
