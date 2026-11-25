#!/usr/bin/env electron
// global_artifacts_e2e.cjs —— 「全局产物库」的跨工作区原生 e2e（真 Electron / 真鼠标 / 真 IPC）。
//
// 这是 Phase 3b 唯一一条**跨工作区**的用例：其他 e2e 都是"一个工作区 + 一个产物"，验不出
// 迁移的核心承诺 —— 产物库不再属于工作区。覆盖（对应 GLOBAL_ARTIFACTS_PHASE3B §5）：
//
//   1. 临时 HOME；两个工作区 A / B（目录都在临时根下）；
//   2. 用 seed_board 在**全局根**造两个已发布产物（`board-page/index.html`、`board-demo/board.json`），
//      来源工作区 = A；断言两个工作区里都没有 `artifacts/` 也没有 `.artifacts/`；
//   3. 打开应用（A 活跃）→ 产物页看到两张卡，来源 badge 指向 A，卡片入口是**全局相对**路径；
//   4. 真鼠标点卡片 → 右栏原生预览加载成功，页面内容来自全局 `<slug>/…` 源码（URL 是签名路由，不暴露 entry；不得出现旧 artifacts/ 前缀）；
//   5. **真鼠标点左栏 B 的工作区头**切到 B（不重启 app）→ 产物页仍是那两张卡、badge 仍是 A，
//      并且能在 B 里打开 A 发布的产物（跨工作区读）；
//   6. 在 B 里经真实 IPC（artifact:board-save，与 UI 保存同一条命令）发布 v2 —— 版本推进，
//      来源仍是 A（provenance 不覆盖，§2）；
//   7. 切回 A → 刷新列表 → latest 变成 v2、badge 仍是 A；磁盘 `<root>/board-demo/board.json`
//      真的换了内容（不是只改了索引）；
//   8. 收尾断言：全局根在临时 HOME 下，两个工作区里没有任何旧产物库目录。
//
// 为什么"B 改稿"走 board-save 而不是 seed：
//   发布必须经过**正在运行的 bridge**，否则它缓存的索引看不见外部写的新版本（旧 e2e 里
//   那条"换一个 bridge 还没打开过的工作区"就是为了绕开这一点）。board-save 是 UI 保存
//   Board 的同一条命令，既能真的推进版本，又不必为此拉起一轮模型。
//
// 前置（与其它 native e2e 同一套）：
//   cd desktop/app && npx vite build && npm run build:electron
//   cd ../.. && go build -o desktop/app/dist/hai-bridge ./desktop/bridge
// 用法：
//   cd desktop/app
//   GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-global-artifacts \
//     npm run e2e:global-artifacts:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
const { app, webContents } = require('electron')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const art = require('./_artifacts_root.cjs')
const seed = require('./_seed.cjs')

const APP = path.resolve(__dirname, '..', '..')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

class Precondition extends Error {}
const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

function info(label, value) {
  console.log(`  · ${label} ${typeof value === 'string' ? value : JSON.stringify(value)}`)
}

const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
async function shot(win, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    const img = await win.webContents.capturePage()
    if (!img.isEmpty()) fs.writeFileSync(path.join(SHOT_DIR, `${name}.png`), img.toPNG())
  } catch (e) {
    console.log(`  · 截图 ${name} 失败：${e.message}`)
  }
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

function evalIn(wc, expr) {
  return wc.executeJavaScript(`(async () => { ${expr} })()`, true)
}
const hostDom = (win) => (expr) => evalIn(win.webContents, expr)

async function waitForWindow() {
  return await waitFor(() => require('electron').BrowserWindow.getAllWindows()[0] || null, {
    label: '主窗口',
    timeout: 30000,
  })
}

// —— 真鼠标 ——

async function realClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(50)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  return { x: px, y: py }
}

const rectOf = (win, selector) => hostDom(win)(`
  const el = document.querySelector(${JSON.stringify(selector)})
  if (!el) return null
  const r = el.getBoundingClientRect()
  if (!r.width || !r.height) return null
  return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + Math.min(r.height / 2, 18)) }
`)

/** 在页面上按 selector 找元素并**真鼠标**点它的中心。 */
async function clickSelector(win, selector, label) {
  const p = await waitFor(() => rectOf(win, selector), { label: `${label}（可点）`, timeout: 30000 })
  await realClick(win, p.x, p.y)
  return p
}

// —— 产物页探针 ——

/** 产物页上的卡片（id → 卡片的文本与 outerHTML）。 */
function cardsOn(win) {
  return hostDom(win)(`
    return [...document.querySelectorAll('.art-card[data-artifact-id]')].map((c) => ({
      id: c.getAttribute('data-artifact-id'),
      text: (c.textContent || '').replace(/\\s+/g, ' ').trim(),
      html: c.outerHTML,
      entry: (c.querySelector('.art-card-entry')?.textContent || '').trim(),
    }))
  `)
}

/** 某张卡片的 DOM 里有没有提到 workspace 路径（badge 可能是文字，也可能只在 title 里）。 */
function mentions(card, wsPath) {
  const base = path.basename(wsPath)
  return { byPath: card.html.includes(wsPath), byBase: base.length > 2 && card.html.includes(base), base }
}

/**
 * 点左栏「产物」进列表页。
 *
 * 底栏图标条平时是收起的 rail（`.left-bottom` 不带 `open` 时按钮没有可点面积），所以先
 * 用真鼠标在左栏上晃一下把它展开 —— 这跟用户第一次点图标走的是同一条路径。位置仍拿不到
 * （极窄窗口 / CSS 差异）才退回 DOM click，并在日志里说明用过兜底。
 */
async function enterArtifactsNav(win) {
  const RECT = `(() => {
    const b = [...document.querySelectorAll('.left-bottom .nav-item')]
      .find((x) => /产物|Artifacts/i.test(x.getAttribute('aria-label') || ''))
    if (!b) return null
    const r = b.getBoundingClientRect()
    return r.width > 4 && r.height > 4 ? { x: r.left + r.width / 2, y: r.top + r.height / 2 } : null
  })()`
  let p = await hostDom(win)(`return ${RECT}`).catch(() => null)
  if (!p) {
    win.webContents.sendInputEvent({ type: 'mouseMove', x: 24, y: 420 })
    await sleep(500)
    p = await hostDom(win)(`return ${RECT}`).catch(() => null)
  }
  if (p) {
    await realClick(win, p.x, p.y)
    return 'mouse'
  }
  info('产物入口', '真鼠标点不到（底栏未展开）→ 退回 DOM click')
  await hostDom(win)(`
    const b = [...document.querySelectorAll('.left-bottom .nav-item')]
      .find((x) => /产物|Artifacts/i.test(x.getAttribute('aria-label') || ''))
    if (b) b.click(); return !!b
  `)
  return 'dom'
}

async function gotoArtifactsPage(win) {
  await enterArtifactsNav(win)
  await waitFor(() => hostDom(win)(`
    return !!document.querySelector('.artifacts-page')
      && document.querySelectorAll('.art-card[data-artifact-id]').length > 0
  `), { label: '产物列表页（有卡片）', timeout: 30000 })
}

async function leaveArtifactsPage(win) {
  await clickSelector(win, '.artifacts-page .page-head-back', '列表页返回')
  await waitFor(() => hostDom(win)(`return !document.querySelector('.artifacts-page')`), { label: '列表页已退出', timeout: 15000 })
}

async function refreshList(win) {
  await clickSelector(win, '.artifacts-page .ap-icon-btn', '列表刷新')
  await sleep(600)
}

// —— 操作 ——

function ipcHandler(channel) {
  try {
    const map = require('electron').ipcMain._invokeHandlers
    const h = map && typeof map.get === 'function' ? map.get(channel) : null
    return typeof h === 'function' ? h : null
  } catch {
    return null
  }
}

/** 从主进程侧直调被注册的 IPC handler（与渲染层真实调用同形，sender 指向主窗口）。 */
async function callIpc(win, channel, req) {
  const h = ipcHandler(channel)
  if (!h) return null
  return await h({ sender: win.webContents, senderFrame: win.webContents.mainFrame }, req)
}

/**
 * 切到另一个工作区：**真鼠标点左栏的工作区头**，不重启 app。
 *
 * 工作区头靠 `.wname`（= 目录名）区分；`title` 只放"点击切换"的提示文案，不能拿来定位。
 */
async function switchWorkspace(win, wsPath) {
  const base = path.basename(wsPath)
  const RECT = `(() => {
    const heads = [...document.querySelectorAll('.left .ws-head')].filter((x) => !x.classList.contains('plugin'))
    const el = heads.find((x) => (x.textContent || '').includes(${JSON.stringify(base)}))
    if (!el) return null
    const r = el.getBoundingClientRect()
    return r.width > 4 && r.height > 4 ? { x: r.left + r.width / 2, y: r.top + r.height / 2 } : null
  })()`
  const p = await waitFor(() => hostDom(win)(`return ${RECT}`).catch(() => null), {
    label: `左栏工作区 ${base}`, timeout: 20000,
  })
  await realClick(win, p.x, p.y)
  await waitFor(() => hostDom(win)(`
    const el = [...document.querySelectorAll('.left .ws-head.active')].find((x) => !x.classList.contains('plugin'))
    return !!el && (el.textContent || '').includes(${JSON.stringify(base)})
  `), { label: `工作区已切到 ${base}`, timeout: 30000 })
}

// —— 主流程 ——

async function run(win) {
  const ROOT = art.root()
  const WS_A = wsA
  const WS_B = wsB

  console.log('\n[1/8] 全局根与两个工作区')
  info('全局库根', ROOT)
  info('工作区 A', WS_A)
  info('工作区 B', WS_B)
  check('全局根在临时 HOME 下（$HOME/.go-code/artifacts）',
    ROOT === path.join(dataDir, '.go-code', 'artifacts'), `${ROOT} vs ${dataDir}`)
  check('全局根不在两个工作区里',
    !ROOT.startsWith(WS_A + path.sep) && !ROOT.startsWith(WS_B + path.sep), ROOT)

  console.log('\n[2/8] seed：两个产物落在全局根，来源 = A')
  const seeded = mustSeed(WS_A)
  info('seeded', seeded)
  check('种子的根就是全局根', seeded.root === ROOT, String(seeded.root))
  check('种子记录的来源工作区是 A', seeded.workspace === fs.realpathSync(WS_A), String(seeded.workspace))
  const srcPage = art.sourcePath(ROOT, seeded.page.entry)
  const srcBoard = art.sourcePath(ROOT, seeded.board.entry)
  check('源码在 <root>/<slug>/ 下（全局相对 entry）',
    fs.existsSync(srcPage) && fs.existsSync(srcBoard), `${srcPage} / ${srcBoard}`)
  check('入口没有 artifacts/ 前缀',
    !seeded.page.entry.includes('artifacts/') && !seeded.board.entry.includes('artifacts/'),
    `${seeded.page.entry} / ${seeded.board.entry}`)
  const legacy = [
    path.join(WS_A, 'artifacts'), path.join(WS_A, '.artifacts'),
    path.join(WS_B, 'artifacts'), path.join(WS_B, '.artifacts'),
  ]
  check('两个工作区都没有旧产物库（artifacts/ 与 .artifacts/）',
    legacy.every((p) => !fs.existsSync(p)), legacy.join(', '))

  console.log('\n[3/8] 启动应用（A 活跃）→ 产物页：两张卡、来源 badge = A')
  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }
  const projects = JSON.stringify({ paths: [WS_A, WS_B], active: WS_A })
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(projects)}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })
  await waitFor(() => hostDom(win)(`
    const el = document.querySelector('.sb-bridge')
    return !!el && /^Code/.test((el.textContent || '').trim())
  `), { label: 'bridge 就绪', timeout: 90000 })

  await gotoArtifactsPage(win)
  await shot(win, '01-list-ws-a')
  const cardsA = await cardsOn(win)
  info('卡片（A）', cardsA.map((c) => ({ id: c.id, entry: c.entry })))
  check('产物页有两张卡（全局库不按工作区过滤）', cardsA.length === 2, String(cardsA.length))
  const pageCard = cardsA.find((c) => c.id === seeded.page.id)
  const boardCard = cardsA.find((c) => c.id === seeded.board.id)
  check('两张卡就是 seed 出来的两个产物', !!pageCard && !!boardCard,
    JSON.stringify({ want: [seeded.page.id, seeded.board.id], got: cardsA.map((c) => c.id) }))
  const pageMention = pageCard ? mentions(pageCard, WS_A) : { byPath: false, byBase: false, base: '' }
  check('卡片来源 badge 指向工作区 A',
    !!pageCard && (pageMention.byPath || pageMention.byBase),
    pageCard ? pageCard.html.slice(0, 300) : '没有卡片')
  check('卡片入口显示全局相对路径（不是 artifacts/...）',
    !!pageCard && pageCard.entry.length > 0 && !pageCard.entry.includes('artifacts/')
      && pageCard.entry.includes(seeded.page.entry.split('/')[0]),
    pageCard ? pageCard.entry : '没有卡片')

  console.log('\n[4/8] A 里打开产物 → 右栏原生预览用全局 entry')
  await clickSelector(win, `.art-card[data-artifact-id="${seeded.page.id}"]`, '点产物卡片')
  const previewWC = await waitFor(findPreviewWC, { label: '产物预览 WebContentsView', timeout: 40000 })
  const urlA = previewWC.getURL()
  info('预览 URL', urlA)
  check('预览 URL 是签名路由且不含旧 artifacts/ 前缀（内容来自全局 <slug>/…）',
    !urlA.includes('/artifacts/') && !urlA.includes('.artifacts/'), urlA)
  const bodyA = await previewWC.executeJavaScript('document.body.innerText').catch(() => '')
  check('预览真的渲染出了页面内容（不是空白/错误页）', /Board Page/i.test(String(bodyA)), String(bodyA).slice(0, 120))
  await shot(win, '02-preview-ws-a')
  await waitFor(() => hostDom(win)(`return !document.querySelector('.artifacts-page')`), { label: '列表页已退出（点卡片会进标签）', timeout: 15000 })

  console.log('\n[5/8] 真鼠标切到工作区 B（不重启 app）→ 同一条产物仍在、来源仍是 A')
  await switchWorkspace(win, WS_B)
  const wsNowB = await hostDom(win)(`return !!document.querySelector('.left .ws-head.active')`)
  check('左栏活跃工作区切换成功（没有 reload）', wsNowB === true)
  await gotoArtifactsPage(win)
  const cardsB = await cardsOn(win)
  info('卡片（B）', cardsB.map((c) => ({ id: c.id, entry: c.entry })))
  check('切到 B 后仍然看到同样的两张卡（全局可见）',
    cardsB.length === 2 && cardsB.some((c) => c.id === seeded.page.id) && cardsB.some((c) => c.id === seeded.board.id),
    JSON.stringify(cardsB.map((c) => c.id)))
  const pageCardB = cardsB.find((c) => c.id === seeded.page.id)
  const bMention = pageCardB ? mentions(pageCardB, WS_A) : { byPath: false, byBase: false, base: '' }
  const bOwn = pageCardB ? mentions(pageCardB, WS_B) : { byPath: true, byBase: true, base: '' }
  check('B 里卡的来源 badge 仍是 A（来源不是当前工作区）',
    !!pageCardB && (bMention.byPath || bMention.byBase) && !(bOwn.byPath || bOwn.byBase),
    pageCardB ? pageCardB.html.slice(0, 400) : '没有卡片')
  await shot(win, '03-list-ws-b')
  // 跨工作区读：B 里打开 A 发布的产物，预览照样能加载。
  await clickSelector(win, `.art-card[data-artifact-id="${seeded.page.id}"]`, 'B 里点同一张卡片')
  const previewB = await waitFor(findPreviewWC, { label: 'B 里的预览视图', timeout: 40000 })
  const bodyB = await previewB.executeJavaScript('document.body.innerText').catch(() => '')
  check('B 里能打开 A 发布的产物（跨工作区读，§3）', /Board Page/i.test(String(bodyB)), String(bodyB).slice(0, 120))

  console.log('\n[6/8] 在 B 里发布新版（真 IPC：artifact:board-save，与 UI 保存同一条命令）')
  const got = await callIpc(win, 'artifact:board-get', { workspace: WS_B, id: seeded.board.id })
  check('board-get 在 B 里能读到板', !!got && got.ok === true, JSON.stringify(got && { ok: got.ok, error: got.error }))
  if (!got || !got.ok) throw new Precondition('bridge 的 artifact:board-get 不可用（旧 bridge？）')
  const boardDoc = got.board || {}
  const movedNode = { ...(boardDoc.nodes || [])[0], frame: { ...((boardDoc.nodes || [])[0] || {}).frame, y: 260 } }
  const saved = await callIpc(win, 'artifact:board-save', {
    workspace: WS_B,
    id: seeded.board.id,
    baseVersion: got.version,
    board: { ...boardDoc, nodes: [movedNode, ...(boardDoc.nodes || []).slice(1)] },
  })
  info('board-save 回执', saved && { ok: saved.ok, version: saved.version, entry: saved.entry, error: saved.error })
  check('B 里的保存发布了新版本（v2）', !!saved && saved.ok === true && saved.version === seeded.board.version + 1,
    JSON.stringify(saved))
  const meta = art.readMeta(ROOT, seeded.board.id)
  check('版本库的 latest 推进到 v2', !!meta && meta.latest === seeded.board.version + 1, JSON.stringify(meta && { latest: meta.latest }))
  check('来源工作区仍是 A（ScopeGlobal 的 provenance 不覆盖，§2）',
    !!meta && String(meta.ws_key || meta.wsKey || '') === fs.realpathSync(WS_A),
    String(meta && (meta.ws_key || meta.wsKey)))
  const onDisk = art.readBoardLatest(ROOT, seeded.board.id, seeded.board.entry)
  check('磁盘 <root>/board-demo/board.json 真的换了内容（不是只改索引）',
    !!onDisk && Math.round(Number(onDisk.nodes?.[0]?.frame?.y)) === 260,
    JSON.stringify(onDisk && onDisk.nodes?.[0]?.frame))
  await shot(win, '04-published-in-ws-b')

  console.log('\n[7/8] 切回 A → 刷新列表 → latest 变成 v2，来源仍是 A')
  await switchWorkspace(win, WS_A)
  await gotoArtifactsPage(win)
  await refreshList(win)
  const cardsA2 = await cardsOn(win)
  const boardCard2 = cardsA2.find((c) => c.id === seeded.board.id)
  info('卡片（回到 A）', cardsA2.map((c) => ({ id: c.id, text: c.text.slice(0, 80) })))
  check('回到 A 后仍能看到那张板', !!boardCard2, JSON.stringify(cardsA2.map((c) => c.id)))
  check('回到 A 后卡片显示新版本 v2',
    !!boardCard2 && /v2|V2/.test(boardCard2.text), boardCard2 ? boardCard2.text : '没有卡片')
  const aMention2 = boardCard2 ? mentions(boardCard2, WS_A) : { byPath: false, byBase: false, base: '' }
  const aOwn2 = boardCard2 ? mentions(boardCard2, WS_B) : { byPath: true, byBase: true, base: '' }
  check('回到 A 后来源 badge 仍是 A（B 发布没有抢走来源）',
    !!boardCard2 && (aMention2.byPath || aMention2.byBase) && !(aOwn2.byPath || aOwn2.byBase),
    boardCard2 ? boardCard2.html.slice(0, 400) : '没有卡片')
  check('全局库里仍然只有这两个产物（没有按工作区分裂成四张卡）', cardsA2.length === 2, String(cardsA2.length))
  await shot(win, '05-back-to-ws-a')
  await leaveArtifactsPage(win)

  console.log('\n[8/8] 收尾：全局根在临时 HOME，两工作区仍无旧产物库')
  check('全局根仍在临时 HOME 下', art.root() === path.join(dataDir, '.go-code', 'artifacts'), art.root())
  check('两个工作区里始终没有 artifacts/ 与 .artifacts/',
    legacy.every((p) => !fs.existsSync(p)), legacy.map((p) => `${p}=${fs.existsSync(p)}`).join(' '))
  const versionDir = art.versionDir(ROOT, seeded.board.id, 2)
  check('版本库在全局根下（<root>/<id>/v2）', fs.existsSync(versionDir), versionDir)
  info('库根内容', art.describe(ROOT))

  console.log(`\n${fails.length ? '❌' : '✅'} 全局产物库跨工作区 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 前置自检 ——

function assertPrereqs() {
  const missing = []
  if (!fs.existsSync(path.join(APP, 'dist', 'index.html'))) missing.push('dist/index.html（npx vite build）')
  if (!fs.existsSync(path.join(APP, 'dist-electron', 'main.js'))) missing.push('dist-electron/main.js（npm run build:electron）')
  if (!fs.existsSync(process.env.GO_CODE_DESKTOP_BIN || path.join(APP, 'dist', 'hai-bridge'))) {
    missing.push('dist/hai-bridge（go build -o desktop/app/dist/hai-bridge ./desktop/bridge）')
  }
  return missing
}

function mustSeed(ws) {
  try {
    return seedBoard(ws)
  } catch (e) {
    console.error(`E2E-PRECONDITION: ${e instanceof Error ? e.message : e}`)
    process.exit(2)
  }
}

function seedBoard(ws) {
  try {
    const parsed = seed.run('seed_board', [ws])
    if (!parsed.board?.id || !parsed.page?.id) throw new Error(`种子没有回 board/page：${JSON.stringify(parsed)}`)
    return parsed
  } catch (e) {
    throw new Precondition(`种 Board 产物失败：${e.message}`)
  }
}

function findPreviewWC() {
  return webContents.getAllWebContents()
    .filter((w) => !w.isDestroyed())
    .find((w) => { try { return /^http:\/\/127\.0\.0\.1:/.test(w.getURL()) } catch { return false } }) || null
}

// —— 入口：临时 HOME 必须在 require main 之前设好 ——
//
// main 模块求值时就决定 cfgDir / userData（HAI_DATA_DIR 多实例模式），晚一步就会写到用户
// 真实的 ~/.go-code 里；全局产物库根也是从 HOME 推出来的。
const dataDir = makeTemp('hai-global-artifacts-data-')
const wsA = makeTemp('hai-global-artifacts-ws-a-')
const wsB = makeTemp('hai-global-artifacts-ws-b-')
process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
process.env.HAI_E2E = '1'

const missing = assertPrereqs()
if (missing.length) {
  console.error(`前置不满足（${missing.join('、')}）`)
  app.exit(2)
} else {
  const winPromise = waitForWindow()
  require(path.join(APP, 'dist-electron', 'main.js'))
  winPromise.then(async (win) => {
    let code = 1
    try {
      code = await run(win)
    } catch (e) {
      if (e instanceof Precondition) {
        console.error(`E2E-PRECONDITION: ${e.message}`)
        code = 2
      } else {
        console.error(`E2E 失败：${e instanceof Error ? (e.stack || e.message) : e}`)
        code = 1
      }
    } finally {
      try { app.exit(code) } catch { process.exit(code) }
    }
  }).catch((e) => {
    console.error(`E2E 启动失败：${e instanceof Error ? e.message : e}`)
    try { app.exit(1) } catch { process.exit(1) }
  })
}
