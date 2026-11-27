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
    check('产物标签出现', await waitFor(() => evalIn(win.webContents, `return !!document.querySelector('.artifact-tabbar')`), { label: 'tabbar' }))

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
