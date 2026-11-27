#!/usr/bin/env electron
// P0 真机冒烟：真 utilityProcess daemon + 真 Go bridge + 真 WebContentsView。
// 不设 HAI_PLATFORM_FAKE / NO_DAEMON；用临时 HOME 与 OA home，不碰用户数据。
// 运行：npm run build:bridge && npm run build:electron && npx vite build
//       npx electron e2e/native/platform_real_smoke.cjs
const { app, BrowserWindow, dialog, webContents } = require('electron')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')
const { makeChecks, waitFor, evalIn, click, rectOf, sleep, openLibrary } = require('./_platform_e2e_harness.cjs')

const APP = path.resolve(__dirname, '..', '..')
const { fails, check } = makeChecks()

function seed(home) {
  const id = 'art_realsmoke01'
  const root = path.join(home, 'roots', id)
  const proj = path.join(home, 'work', id)
  fs.mkdirSync(path.join(root, 'project', 'slides'), { recursive: true })
  fs.mkdirSync(path.join(root, 'history'), { recursive: true })
  fs.mkdirSync(proj, { recursive: true })
  fs.writeFileSync(path.join(root, '.artifact.json'), JSON.stringify({ type: 'slides', id, release: '0.17.0' }))
  fs.writeFileSync(path.join(root, 'project', 'deck.json'), JSON.stringify({
    v: 5,
    createdOnFiles: { v: 1, at: new Date().toISOString() },
    lists: 'css',
    title: 'Real smoke deck',
    cover: 'cover',
    order: ['cover'],
    sections: {},
    faces: {},
    designSystems: [],
    attachments: {},
  }))
  fs.writeFileSync(path.join(root, 'project', 'slides', 'cover.html'),
    '<!doctype html><html><body><section id="cover"><h1>Real smoke</h1></section></body></html>')
  fs.writeFileSync(path.join(root, 'history', 'index.json'), JSON.stringify({ format: 1, next: 2, base: {}, versions: [], notices: [] }))
  const now = new Date().toISOString()
  fs.mkdirSync(path.join(home, 'artifacts'), { recursive: true })
  fs.writeFileSync(path.join(home, 'artifacts', `${id}.json`), JSON.stringify({
    id, root, type: 'slides', title: 'Real smoke deck', project: proj,
    createdAt: now, updatedAt: now, contentAt: now, owner: null,
  }))
}

const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'hai-real-'))
const oaHome = path.join(dataDir, '.agents', 'open-artifact')
const wsDir = fs.mkdtempSync(path.join(os.tmpdir(), 'hai-real-ws-'))
seed(oaHome)
delete process.env.HAI_PLATFORM_FAKE
delete process.env.HAI_PLATFORM_NO_DAEMON
process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
process.env.HAI_E2E = '1'
process.env.HAI_PLATFORM_V3 = '1'
process.env.HAI_PLATFORM_ROOTS_BASE = dataDir
process.env.HAI_PLATFORM_RUNTIME_DIR = path.join(APP, 'resources', 'open-artifact')
process.env.OPEN_ARTIFACT_HOME = oaHome
app.setPath('userData', path.join(dataDir, 'userData'))
dialog.showOpenDialog = async () => ({ canceled: false, filePaths: [wsDir] })
require(path.join(APP, 'dist-electron', 'main.js'))

app.whenReady().then(async () => {
  let code = 1
  try {
    const win = await waitFor(() => BrowserWindow.getAllWindows()[0], { label: '主窗口' })
    await waitFor(() => evalIn(win.webContents, `return (document.body?.innerText || '').length > 20`), { label: 'renderer' })
    win.show()
    win.focus()

    const { ensureDaemon } = require(path.join(APP, 'dist-electron', 'platform', 'supervisor.js'))
    const st = await ensureDaemon()
    check('真 daemon ready', st.kind === 'ready', JSON.stringify(st))
    if (st.kind !== 'ready') throw new Error('daemon 未就绪')

    await openLibrary(win)
    await click(win, '.library-card')
    const wc = await waitFor(() => webContents.getAllWebContents().find((x) => !x.isDestroyed() && x.getURL().includes('/a/art_realsmoke01')), { label: '真 WebContentsView', timeout: 30000 })
    const url = wc.getURL()
    check('ticket 来自真 daemon', !url.includes('fake') && /^http:\/\/127\.0\.0\.1:\d+\//.test(url), url)
    const title = await waitFor(() => wc.executeJavaScript('document.title || ""', true), { label: 'Shell 文档可执行' })
    check('Shell 页面已加载（有 title/可执行 JS）', typeof title === 'string')
    check('产物标签出现', await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.rtab[data-artifact-id]')`), { label: 'artifact tab' }))

    // 封面（P0-11 收尾）：daemon 不自己生成，必须由我们截 Shell 上传。
    // 上传后 daemon 写 <home>/thumbnails/<id>.jpg + <id>.json（v = 缓存键）。
    const cover = path.join(oaHome, 'thumbnails', 'art_realsmoke01.jpg')
    const coverMeta = path.join(oaHome, 'thumbnails', 'art_realsmoke01.json')
    let coverOk = true
    try {
      await waitFor(() => fs.existsSync(cover) && fs.existsSync(coverMeta), { label: '封面落盘', timeout: 10000 })
    } catch { coverOk = false }
    check('封面已生成（截 Shell 并上传）', coverOk && fs.statSync(cover).size > 1024, coverOk ? `${fs.statSync(cover).size} bytes` : 'missing')
    const stamp = coverOk ? JSON.parse(fs.readFileSync(coverMeta, 'utf8'))?.v : ''
    check('封面的内容戳写进 sidecar（缓存键会变）', typeof stamp === 'string' && stamp.length > 0, String(stamp))

    // Shell 的排版视口必须与原生视图 bounds 一致（I7）：否则内容按旧宽度排版，
    // 表现为「页面没跟着面板自适应」——左边/右边露出宿主底色。
    const { artifactViewState } = require(path.join(APP, 'dist-electron', 'platform', 'artifact-view.js'))
    const poolId = await evalIn(win.webContents, `return document.querySelector('.artifact-surface')?.dataset.viewId || ''`)
    const b0 = artifactViewState(poolId)
    const inner0 = await wc.executeJavaScript('({ w: window.innerWidth, h: window.innerHeight, dpr: devicePixelRatio })', true)
    console.log('[shell-layout]', JSON.stringify({ bounds: b0.ok ? b0.data.bounds : b0, inner: inner0 }))
    check('Shell 排版视口 = 视图 bounds（宽）', b0.ok && b0.data.bounds && Math.abs(b0.data.bounds.width - inner0.w) <= 2,
      JSON.stringify({ bounds: b0.ok ? b0.data.bounds : b0, inner: inner0 }))

    // 背景跟随应用主题：Shell 的 --open-artifact-canvas ← 应用 --paper（用户 2026-11-27 报
    // 「产物页背景偏灰、不跟我们的主题」）。色板由 renderer 在 open 之前推给 main 注入。
    const appPaper = await evalIn(win.webContents, `return getComputedStyle(document.documentElement).getPropertyValue('--paper').trim()`)
    const shellCanvas = await wc.executeJavaScript(`getComputedStyle(document.documentElement).getPropertyValue('--open-artifact-canvas').trim()`, true)
    const shellBodyBg = await wc.executeJavaScript(`getComputedStyle(document.body).backgroundColor`, true)
    const hexRgb = (h) => { const m = /^#([0-9a-f]{6})$/i.exec(h || ''); if (!m) return ''; const n = parseInt(m[1], 16); return `rgb(${(n >> 16) & 255}, ${(n >> 8) & 255}, ${n & 255})` }
    check('Shell 的 canvas 变量 = 应用 --paper', !!appPaper && shellCanvas === appPaper, JSON.stringify({ appPaper, shellCanvas }))
    // 只改变量还不够：Shell 的 index.html 里有一条内联 preboot 样式把 html/body 底色钉在
    // 中性灰 #1a1a19（用户 2026-11-27 报「产物页背景偏灰」）。这条断言钉住真实底色。
    check('Shell 页面底色 = 应用 --paper（不是 Shell 的中性灰）', shellBodyBg === hexRgb(appPaper), JSON.stringify({ appPaper, shellBodyBg, want: hexRgb(appPaper) }))

    // 类型编辑器是 cross-origin iframe（独立端口）：变量不跨界继承，主进程必须单独注入。
    const frameTheme = await waitFor(async () => {
      let frames = []
      try { frames = wc.mainFrame.framesInSubtree.filter((f) => f !== wc.mainFrame) } catch { return null }
      for (const f of frames) {
        const v = await f.executeJavaScript(
          `getComputedStyle(document.documentElement).getPropertyValue('--open-artifact-canvas').trim() + '|' + getComputedStyle(document.body).backgroundColor`,
          true).catch(() => '')
        if (v) return v
      }
      return null
    }, { label: '编辑器 iframe 主题注入', timeout: 10000 })
    const [frameCanvas, frameBodyBg] = String(frameTheme).split('|')
    check('编辑器 iframe 也跟随应用主题', frameCanvas === appPaper && frameBodyBg === hexRgb(appPaper),
      JSON.stringify({ frameCanvas, frameBodyBg, want: hexRgb(appPaper) }))

    // 拖宽右栏：视图 rect、Shell 排版视口、DOM 坑位三者必须一起变（用户 2026-11-27 报
    // 「挪动会话区放大右侧后产物页没自适应」）。用 CDP 真指针：sendInputEvent 在
    // react-resizable-panels 上只挪 2px。
    {
      const sep = await evalIn(win.webContents, `
        const els = [...document.querySelectorAll('.resize-handle')];
        const el = els[els.length - 1];
        const r = el.getBoundingClientRect();
        return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }`)
      const dbg = win.webContents.debugger
      if (!dbg.isAttached()) dbg.attach('1.3')
      await dbg.sendCommand('Input.dispatchMouseEvent', { type: 'mousePressed', x: sep.x, y: sep.y, button: 'left', buttons: 1, clickCount: 1 })
      for (let i = 1; i <= 10; i++) {
        await dbg.sendCommand('Input.dispatchMouseEvent', { type: 'mouseMoved', x: sep.x - 12 * i, y: sep.y, button: 'left', buttons: 1 })
      }
      await dbg.sendCommand('Input.dispatchMouseEvent', { type: 'mouseReleased', x: sep.x - 120, y: sep.y, button: 'left', buttons: 0, clickCount: 1 })
      // 收敛断言（后台窗口的 rAF 会被暂停、setInterval 被节流到 1s，固定 sleep 会假失败）。
      const box = await waitFor(async () => {
        const b = await evalIn(win.webContents, `const r=document.querySelector('.artifact-surface')?.getBoundingClientRect(); return r && {x:Math.round(r.x),y:Math.round(r.y),w:Math.round(r.width),h:Math.round(r.height)}`)
        const st = artifactViewState(await evalIn(win.webContents, `return document.querySelector('.artifact-surface')?.dataset.viewId || ''`))
        const bd = st.ok ? st.data.bounds : null
        return bd && Math.abs(bd.x - b.x) <= 1 && Math.abs(bd.width - b.w) <= 2 ? b : null
      }, { label: '拖宽后视图与坑位对齐', timeout: 6000 })
      const poolNow = await evalIn(win.webContents, `return document.querySelector('.artifact-surface')?.dataset.viewId || ''`)
      const b1 = artifactViewState(poolNow)
      // 视图 bounds 一改，WebContents 的排版视口要等下一帧才跟上 —— 等到两者一致再看结果。
      const inner1 = await waitFor(async () => {
        const i = await wc.executeJavaScript('({ w: window.innerWidth, h: window.innerHeight })', true)
        return b1.ok && b1.data.bounds && Math.abs(i.w - b1.data.bounds.width) <= 2 ? i : null
      }, { label: '拖宽后 Shell 视口 = 视图宽', timeout: 6000 })
      console.log('[shell-layout-after-drag]', JSON.stringify({ poolBefore: poolId, poolNow, box, bounds: b1.ok ? b1.data.bounds : b1, inner: inner1 }))
      check('拖宽右栏后 Shell 排版视口跟着变', b1.ok && b1.data.bounds && Math.abs(b1.data.bounds.width - inner1.w) <= 2,
        JSON.stringify({ bounds: b1.ok ? b1.data.bounds : b1, inner: inner1 }))
      check('拖宽右栏后视图 = DOM 坑位', b1.ok && b1.data.bounds && box &&
        Math.abs(b1.data.bounds.x - box.x) <= 1 && Math.abs(b1.data.bounds.width - box.w) <= 2,
        JSON.stringify({ box, bounds: b1.ok ? b1.data.bounds : b1 }))
    }

    code = fails.length ? 1 : 0
    console.log(fails.length ? `\n❌ ${fails.length} failed` : '\n✅ platform real smoke passed')
  } catch (e) {
    console.error(`\n❌ 真机冒烟中断：${e?.stack ?? e}`)
    try {
      const w = BrowserWindow.getAllWindows()[0]
      if (w) console.error('[debug]', await evalIn(w.webContents, `return (document.body?.innerText||'').slice(0,800)`))
      console.error('[urls]', webContents.getAllWebContents().map((x) => ({ url: x.getURL(), title: x.getTitle() })))
    } catch {}
  } finally {
    try { app.exit(code) } catch { process.exit(code) }
  }
})
