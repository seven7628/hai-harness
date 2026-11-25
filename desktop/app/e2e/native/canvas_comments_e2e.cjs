#!/usr/bin/env electron
// canvas_comments_e2e.cjs — 板级评论（P2-D，board.json schema 3）的 Electron 原生 e2e：
// 真 Electron、真 IPC、真鼠标 / 真键盘、真 Go 版本库。不用 Playwright，也不 mock 任何一层。
//
// 为什么必须有一条真的（单测证明不了的六件事）：
//   1. 「工具条按钮 → 评论模式 → 点空白 → 打字 → ⌘↵ 保存」这条链穿过 React 受控
//      textarea、store 临时态、commitBoard、board.json 与真 bridge 发布链路；
//   2. 钉点是**世界坐标**的：点击位置 → screenToWorld → 文档 → 再画回世界层，只有真画布
//      （带 viewport transform）能证明它落在点的地方；
//   3. schema 2 的旧板**打开不改写**（不因为读到一个旧板就自动存盘），而第一次保存升 3 ——
//      这两件事在磁盘字节上见分晓，单测里只有内存对象；
//   4. 解决/重开的状态穿透"关板重开"（版本库 → board_get → boardFromWire → 面板）；
//   5. 删光评论后 `comments` 键**从字节里消失**（空数组省略），而不是留一个 `"comments":[]`；
//   6. 评论模式下点节点仍然只是选中（不新建评论），Esc 退出模式（不误删/误清）。
//
// 覆盖（契约 §2）：
//   ① seed 一块 schema 2 板 → 打开 → 磁盘不变（version 1 / schema 2 / 无 comments 键）；
//   ② 工具条进评论模式（aria-pressed）→ 点节点只选中 → 点空白出草稿 → 真打字 → ⌘↵ 保存；
//   ③ 钉点出现（世界坐标 = 点击处）× 面板 1 条 × 磁盘 schema 3 + comments 落盘；
//   ④ 解决 → 钉点按默认隐藏、面板已解决 1 条 → 重开（评论）→ 钉点回来 → 再解决 →
//      关板重开 → 仍是已解决；
//   ⑤ 删除（面板内两步确认）→ 磁盘 comments 键消失、schema 仍是 3；
//   ⑥ 关板重开 → 空评论、schema 3，Esc 退出评论模式。
//
// 用法（先构建三个产物）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   (cd ../.. && CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
//   npm run e2e:canvas-comments:native
// 可选：GO_CODE_DESKTOP_BIN=... 覆盖 bridge 二进制；HAI_E2E_SHOTS=/tmp/xxx 留截图。
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist-electron / dist / hai-bridge / go）。
const { app } = require('electron')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// Go 工具链要用真实的 HOME（模块缓存/GOCACHE）：应用那边才换成临时 HOME。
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

const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
async function shot(win, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    try { win.webContents.invalidate() } catch { /* 老 Electron 没有这个方法 */ }
    await sleep(180)
    const img = await win.webContents.capturePage()
    if (!img.isEmpty()) fs.writeFileSync(path.join(SHOT_DIR, name + '.png'), img.toPNG())
  } catch (e) {
    console.log(`  · 截图 ${name} 失败：${e.message}`)
  }
}

function makeTemp(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

async function waitFor(fn, { timeout = 30000, label = '条件', interval = 150 } = {}) {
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

function hostDom(win) {
  return (expr) => evalIn(win.webContents, expr)
}

async function waitForWindow() {
  return await waitFor(() => require('electron').BrowserWindow.getAllWindows()[0] || null, {
    label: '主窗口',
    timeout: 30000,
  })
}

async function waitForLoad(win) {
  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
}

// —— 真实输入（与 canvas_device_e2e / artifact_board_e2e 同一套 helper）——

async function realClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  await sleep(120)
  return { x: px, y: py }
}

/** 真拖动（节点搬到别处）：按下 → 分步移动 → 松手。 */
async function realDrag(win, from, to, { steps = 10 } = {}) {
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
  await sleep(80)
  wc.sendInputEvent({ type: 'mouseUp', x: x2, y: y2, button: 'left', clickCount: 1 })
  await sleep(200)
}

/** 真组合键（Cmd/Ctrl 由平台决定；Electron 的 modifiers 用 meta）。 */
async function realCombo(win, keyCode, modifiers = []) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  wc.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
  await sleep(120)
}

async function realKey(win, keyCode) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode })
  wc.sendInputEvent({ type: 'keyUp', keyCode })
  await sleep(120)
}

async function rectOf(win, selector) {
  return await hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height, left: r.left, top: r.top, right: r.right, bottom: r.bottom }
  `)
}

async function clickEl(win, selector, label) {
  const r = await waitFor(() => rectOf(win, selector), { label: `元素 ${label} 可点`, timeout: 15000 })
  await realClick(win, r.x, r.y)
  return r
}

/**
 * 命中测试：元素中心的 elementFromPoint 是不是它自己（或它的子节点）。
 *
 * 这是"看得见 ≠ 点得到"的硬判据：DOM 顺序/层叠一旦把它压在节点卡片下面，中心点就会
 * 命中另一张卡片，真鼠标点下去会选中节点而不是按钮。e2e 里对每个评论层的按钮都跑一遍。
 */
async function hitSelf(win, selector) {
  return await hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    const top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
    if (!top) return false
    return el === top || el.contains(top) ? true : (top.className || top.tagName || '?')
  `)
}

/** 按文字/aria-label 找到控件中心（不点第一个匹配）。 */
async function matchRect(win, selector, re) {
  return await hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})].find((x) =>
      re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `)
}

/** 真打字：char → insertText → keyDown 三条通道，probe 判整段一致（不是"非空"）。 */
async function typeInto(win, text, probe) {
  const wc = win.webContents
  wc.focus()
  for (const ch of text) {
    wc.sendInputEvent({ type: 'char', keyCode: ch })
    await sleep(14)
  }
  await sleep(140)
  if (await probe()) return 'char'
  try {
    wc.insertText(text)
    await sleep(160)
    if (await probe()) return 'insertText'
  } catch { /* 老版本没有 insertText：继续往下兜底 */ }
  for (const ch of text) {
    wc.sendInputEvent({ type: 'keyDown', keyCode: ch })
    wc.sendInputEvent({ type: 'keyUp', keyCode: ch })
    await sleep(14)
  }
  await sleep(140)
  return (await probe()) ? 'keyDown' : 'none'
}

// —— 应用内导航（与 canvas_device_e2e 同一套 DOM 口径）——

async function gotoArtifacts(win) {
  const back = await hostDom(win)(`
    const b = document.querySelector('.page-head-back')
    if (!b) return false
    b.click(); return true
  `)
  if (back) await sleep(200)
  const left = await waitFor(() => matchRect(win, '.nav-item, .rbtn', /产物|Artifacts/), {
    label: '左栏「产物」入口', timeout: 15000,
  }).catch(() => null)
  if (left) {
    await realClick(win, left.x, left.y)
  } else {
    const clicked = await hostDom(win)(`
      const re = /产物|Artifacts/
      const el = [...document.querySelectorAll('.nav-item, .rbtn')]
        .find((x) => re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
      if (!el) return false
      el.click(); return true
    `)
    if (!clicked) throw new Error('找不到左栏「产物」入口')
  }
  await waitFor(() => hostDom(win)(`return document.querySelectorAll('.art-card[data-artifact-id]').length > 0`), {
    label: '产物卡片',
    timeout: 30000,
  })
}

async function openBoardCard(win, id) {
  await clickEl(win, `.art-card[data-artifact-id="${id}"]`, `Board 卡片 ${id}`)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board="1"]')`), {
    label: 'Board 页面',
    timeout: 30000,
  })
  await waitFor(() => hostDom(win)(`
    const b = document.querySelector('[data-board-add-artifact]')
    return !!b && !b.disabled ? true : null
  `), { label: 'Board 文档落地（添加产物可用）', timeout: 30000 })
}

async function closeBoard(win) {
  await clickEl(win, '[data-board-close]', '关闭画板')
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board="1"]') ? true : null`), {
    label: 'Board 页面关闭',
    timeout: 15000,
  })
}

// —— 评论层的读数（一次读全，断言之间不漂移）——

function commentGeo(win) {
  return hostDom(win)(`
    const num = (el, attr) => {
      const v = el.getAttribute(attr)
      return v === null ? null : Number(v)
    }
    const pins = [...document.querySelectorAll('[data-board-comment-pin]')].map((el) => ({
      id: el.getAttribute('data-board-comment-pin'),
      left: Number.parseFloat(el.style.left),
      top: Number.parseFloat(el.style.top),
      no: (el.textContent || '').trim(),
      resolved: el.hasAttribute('data-board-comment-pin-resolved'),
      active: el.getAttribute('aria-pressed') === 'true',
      w: el.getBoundingClientRect().width,
    }))
    const panel = document.querySelector('[data-board-comments-panel]')
    const items = [...document.querySelectorAll('[data-board-comment-item]')].map((el) => ({
      id: el.getAttribute('data-board-comment-item'),
      text: (el.textContent || '').trim().replace(/\\s+/g, ' '),
    }))
    const modeBtn = document.querySelector('[data-board-comment-mode]')
    const draft = document.querySelector('[data-board-comment-draft]')
    const card = document.querySelector('[data-board-comment-card]')
    const input = document.querySelector('[data-board-comment-input]')
    const el = document.querySelector('.wb-el')
    return {
      mode: modeBtn ? modeBtn.getAttribute('aria-pressed') : null,
      modeOn: modeBtn ? modeBtn.classList.contains('on') : false,
      badge: (document.querySelector('[data-board-comment-count]') || {}).textContent || '',
      panel: !!panel,
      openCount: num(document.querySelector('[data-board-comments-count]') || { getAttribute: () => null }, 'data-board-comments-count'),
      resolvedCount: num(document.querySelector('[data-board-comment-resolved-count]') || { getAttribute: () => null }, 'data-board-comment-resolved-count'),
      showResolved: !!(document.querySelector('[data-board-comments-show-resolved]') || {}).checked,
      empty: !!document.querySelector('[data-board-comments-empty]'),
      items,
      pins,
      draftOpen: !!draft,
      draftText: input ? input.value : null,
      focused: !!input && document.activeElement === input,
      card: card ? card.getAttribute('data-board-comment-card') : null,
      cardBody: card ? (card.querySelector('[data-board-comment-body]') || {}).textContent || '' : '',
      error: (document.querySelector('[data-board-comment-error]') || {}).textContent || '',
      nodeSelected: el ? el.getAttribute('aria-pressed') : null,
      // —— 诊断字段（几何不一致时一眼看出是"哪个缩放"在起作用）——
      worldTransform: (() => {
        const w = document.querySelector('.wb-world')
        return w ? getComputedStyle(w).transform : null
      })(),
      rootZoom: (() => {
        const r = document.getElementById('root')
        return r ? getComputedStyle(r).zoom : null
      })(),
      pinCss: (() => {
        const p = document.querySelector('[data-board-comment-pin]')
        if (!p) return null
        const cs = getComputedStyle(p)
        return { width: cs.width, height: cs.height, transform: cs.transform }
      })(),
      nodeBox: (() => {
        const n = document.querySelector('.wb-el')
        if (!n) return null
        const r = n.getBoundingClientRect()
        return { styleW: n.style.width, styleH: n.style.height, w: r.width, h: r.height }
      })(),
      canvas: (() => {
        const c = document.querySelector('[data-board-canvas]')
        if (!c) return null
        const r = c.getBoundingClientRect()
        return { left: r.left, top: r.top, w: r.width, h: r.height }
      })(),
    }
  `)
}

// —— 临时工作区 + 真实发布链路（seed_comments 是 test-only 的 Go 助手）——

function seedTool() {
  const bin = path.join(makeTemp('hai-comments-e2e-bin-'), 'seed_comments')
  try {
    execFileSync('go', ['build', '-o', bin, './desktop/app/e2e/native/seed_comments'], {
      cwd: REPO, env: goEnv, stdio: ['ignore', 'pipe', 'pipe'],
    })
  } catch (e) {
    throw new Precondition(`构建 seed_comments 失败：${e.message}`)
  }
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

/** 按 board_get 的同一读序读回版本库里最新那份 board.json。 */
function readBoard(bin, wsDir, boardId, entry) {
  return runSeed(bin, ['read', wsDir, boardId, entry], '读回 board.json')
}

async function waitSaved(bin, wsDir, boardId, entry, pred, label, timeout = 30000) {
  return await waitFor(() => {
    const doc = readBoard(bin, wsDir, boardId, entry)
    return pred(doc) ? doc : null
  }, { label, timeout, interval: 250 })
}

// —— 前置检查 + 启动 ——

const dataDir = makeTemp('hai-comments-e2e-data-')
const ws = makeTemp('hai-comments-e2e-ws-')
const BRIDGE = process.env.GO_CODE_DESKTOP_BIN || path.join(APP, 'dist', 'hai-bridge')

const missing = []
if (!fs.existsSync(path.join(APP, 'dist-electron', 'main.js'))) missing.push('dist-electron/main.js（先 npm run build:electron）')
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

async function main(win) {
  const seedBin = seedTool()
  const seeded = runSeed(seedBin, [ws], '种 schema 2 板')
  const boardId = seeded.board.id
  const boardEntry = seeded.board.entry
  const read = () => readBoard(seedBin, ws, boardId, boardEntry)
  const before = read()

  console.log(`  · 工作区 ${ws}`)
  info('seeded', { board: `${boardId} v${seeded.board.version} @ ${boardEntry}`, schema: before.schema })
  check('seed 的板是 schema 2（旧板）', before.schema === 2, String(before.schema))
  check('seed 的板没有 comments 键', before.hasComments === false, String(before.hasComments))

  await waitForLoad(win)
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron */ }
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(JSON.stringify({ paths: [ws], active: ws }))}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn') ? true : null`), { label: '应用壳' })
  await hostDom(win)(`
    const b = document.querySelector('.new-session-btn')
    if (!b) return false
    b.click(); return true
  `)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.session-item.active') ? true : null`), {
    label: '活跃会话', timeout: 60000,
  })
  win.setContentSize(1440, 900)
  await sleep(400)

  // ————————————————— [1/6] 打开 schema 2 旧板：不改写 —————————————————
  console.log('\n[1/6] 打开 seed 的 schema 2 板：不崩、不改写（版本库仍是 2、没有 comments 键）')
  await gotoArtifacts(win)
  await openBoardCard(win, boardId)
  const opened = await commentGeo(win)
  check('打开旧板：评论层 0 个钉点', opened.pins.length === 0, JSON.stringify(opened.pins))
  check('打开旧板：评论模式默认关（aria-pressed=false）', opened.mode === 'false', String(opened.mode))
  check('打开旧板：评论面板默认折叠', opened.panel === false, String(opened.panel))
  check('打开旧板：卡片在画布上（seed 的 c1）', opened.nodeSelected !== null, JSON.stringify(opened.nodeSelected))
  // 保存是 1200ms 去抖：等过一个防抖窗口再读盘，"打开没有偷偷存盘"才有说服力。
  await sleep(1700)
  const untouched = read()
  check(`打开旧板不改写：版本仍是 v${before.version}`, untouched.version === before.version, `v${untouched.version}`)
  check('打开旧板不改写：版本库 schema 仍是 2', untouched.schema === 2, String(untouched.schema))
  check('打开旧板不改写：源码树那份 schema 仍是 2', untouched.sourceSchema === 2, String(untouched.sourceSchema))
  check('打开旧板不改写：没有 comments 键', untouched.hasComments === false, String(untouched.hasComments))
  await shot(win, 'comments-old-board')

  // ————————————————— [2/6] 评论模式：点节点只选中，点空白出草稿 —————————————————
  console.log('\n[2/6] 工具条进评论模式 → 点节点只选中 → 点空白出草稿 → 真打字 → ⌘↵ 保存')
  await clickEl(win, '[data-board-comment-mode]', '评论模式按钮')
  const modeOn = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.mode === 'true' && g.panel ? g : null
  }, { label: '评论模式打开 + 面板展开', timeout: 8000 })
  check('工具条按钮进入评论模式（aria-pressed=true）', modeOn.mode === 'true', String(modeOn.mode))
  check('进模式时评论面板自动展开', modeOn.panel === true, String(modeOn.panel))
  check('面板初始是空的（文案提示先进模式）', modeOn.empty === true, JSON.stringify(modeOn.items))
  await shot(win, 'comments-mode-on')

  const canvas = modeOn.canvas
  check('画布矩形可读（后面按世界坐标点它）', !!canvas && canvas.w > 300 && canvas.h > 300, JSON.stringify(canvas))

  // ② 点节点：只选中，不新建评论（契约 §2.3）。
  const nodeRect = await rectOf(win, '.wb-el')
  check('画布上有 seed 的卡片节点', !!nodeRect, JSON.stringify(nodeRect))
  await realClick(win, nodeRect.x, nodeRect.y)
  await sleep(200)
  const afterNodeClick = await commentGeo(win)
  check('评论模式下点节点：节点被选中（aria-pressed=true）', afterNodeClick.nodeSelected === 'true', String(afterNodeClick.nodeSelected))
  check('评论模式下点节点：不新建草稿', afterNodeClick.draftOpen === false, String(afterNodeClick.draftOpen))

  // ③ 点空白：世界坐标 = (screen - canvas - viewport) / k。seed 的 viewport 是 {40,40,1}。
  const CLICK = { dx: 140, dy: 520 }
  const want = { x: CLICK.dx - 40, y: CLICK.dy - 40 }
  await realClick(win, canvas.left + CLICK.dx, canvas.top + CLICK.dy)
  const draft = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.draftOpen ? g : null
  }, { label: '新建评论气泡', timeout: 8000 })
  check('点空白出新建气泡', draft.draftOpen === true, String(draft.draftOpen))
  check('气泡里的输入框自动聚焦（键盘用户不必再 Tab）', draft.focused === true, String(draft.focused))
  check('点空白不会顺手选中/取消节点（选区保持原样）', draft.nodeSelected === 'true', String(draft.nodeSelected))

  const draftHit = await hitSelf(win, '[data-board-comment-save]')
  check('气泡的「保存」按钮命中自己（没被节点卡片盖住）', draftHit === true, JSON.stringify(draftHit))
  const inputHit = await hitSelf(win, '[data-board-comment-input]')
  check('气泡的输入框命中自己（能点进去改字）', inputHit === true, JSON.stringify(inputHit))

  const BODY = '这里留白太多，往左收 8px'
  const typed = await typeInto(win, BODY, async () => {
    const g = await commentGeo(win)
    return g.draftText === BODY
  })
  check(`真打字进了草稿（通道 ${typed}）`, typed !== 'none', typed)
  check('草稿正文整段一致（不是"非空"就算）', (await commentGeo(win)).draftText === BODY, (await commentGeo(win)).draftText)

  // ⌘↵ = 保存（与面板里的「保存」按钮同一条 action，只是不经过指针）。
  await realCombo(win, 'Enter', ['meta'])
  await sleep(300)
  const afterSave = await commentGeo(win)
  check('⌘↵ 保存后气泡关闭', afterSave.draftOpen === false, String(afterSave.draftOpen))

  // ————————————————— [3/6] 落盘：schema 3 + comments —————————————————
  console.log('\n[3/6] 钉点 × 面板 × 磁盘：schema 3 + comments 落盘（第一次保存就升版）')
  const saved = await waitSaved(seedBin, ws, boardId, boardEntry,
    (d) => d.schema === 3 && d.hasComments === true && d.comments.length === 1, '评论落盘')
  const cm0 = saved.comments[0]
  info('落盘评论', cm0)
  check('磁盘 schema 升到 3（旧板第一次保存就升级）', saved.schema === 3, String(saved.schema))
  check('源码树那份也是 schema 3（没有降级写回）', saved.sourceSchema === 3, String(saved.sourceSchema))
  check('评论正文逐字落盘', cm0.body === BODY, cm0.body)
  check(`钉点世界坐标 = 点击处（${want.x},${want.y}）`,
    Math.abs(cm0.x - want.x) <= 1 && Math.abs(cm0.y - want.y) <= 1, `${cm0.x},${cm0.y}`)
  check('锚点记下了当时选中的那张卡片（nodeId=c1）', cm0.nodeId === 'c1', String(cm0.nodeId))
  check('createdAt 是正的 epoch 毫秒', Number.isInteger(cm0.createdAt) && cm0.createdAt > 0, String(cm0.createdAt))
  check('未解决的评论没有 resolvedAt', cm0.resolvedAt === null || cm0.resolvedAt === undefined, JSON.stringify(cm0.resolvedAt))

  const painted = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.pins.length === 1 ? g : null
  }, { label: '画布上的钉点', timeout: 8000 })
  info('几何诊断', { world: painted.worldTransform, zoom: painted.rootZoom, pin: painted.pinCss, node: painted.nodeBox })
  check('画布上出现 1 个钉点', painted.pins.length === 1, JSON.stringify(painted.pins))
  check('钉点编号是 1', painted.pins[0].no === '1', painted.pins[0].no)
  check(`钉点位置是世界坐标（${want.x},${want.y}）`,
    Math.abs(painted.pins[0].left - want.x) <= 1 && Math.abs(painted.pins[0].top - want.y) <= 1,
    `${painted.pins[0].left},${painted.pins[0].top}`)
  check('钉点在屏幕上是可点的尺寸（>=16px，不是被画布缩掉的点）', painted.pins[0].w >= 16, String(painted.pins[0].w))
  check('面板里 1 条未解决', painted.items.length === 1 && painted.openCount === 1,
    `items=${painted.items.length} open=${painted.openCount}`)
  check('工具条角标 = 1（未解决条数）', painted.badge === '1', painted.badge)
  check('保存后评论卡打开（用户能看到自己刚写的那条）', painted.card === painted.pins[0].id, String(painted.card))
  await shot(win, 'comments-saved')

  // 钉点 → 评论卡（点钉点打开正文）。**真鼠标**点关闭：这一步同时验证卡片没被节点盖住。
  await clickEl(win, '[data-board-comment-card-close]', '评论卡「关闭」')
  await sleep(150)
  await clickEl(win, `[data-board-comment-pin="${painted.pins[0].id}"]`, '钉点')
  const card = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.card ? g : null
  }, { label: '评论卡（点钉点打开）', timeout: 8000 })
  check('点钉点打开评论卡', card.card === painted.pins[0].id, String(card.card))
  const pinHit = await hitSelf(win, `[data-board-comment-pin="${painted.pins[0].id}"]`)
  check('钉点命中自己（没被卡片节点盖住）', pinHit === true, JSON.stringify(pinHit))
  const cardHit = await hitSelf(win, '[data-board-comment-card-close]')
  check('评论卡的关闭按钮命中自己（卡片在节点之上）', cardHit === true, JSON.stringify(cardHit))
  check('评论卡里是那条正文', card.cardBody === BODY, card.cardBody)
  await shot(win, 'comments-card')

  // —— 遮挡回归：把卡片节点拖到**钉点正上方**，钉点/评论卡必须仍然点得到 ——
  //
  // 为什么必须真拖一次：`pointer-events` 与 z-index 在单测里看不见。评论层如果被插在
  // 节点之前（世界层第一个孩子），后画的卡片就会盖住钉点 —— 看起来在，点下去是选中节点。
  console.log('  · 遮挡回归：把节点拖到钉点上方，再点钉点')
  // 先收起评论卡：钉点是 toggle（开着时再点 = 收起），下面那一下必须是从"没卡"到"开卡"。
  await clickEl(win, '[data-board-comment-card-close]', '评论卡「关闭」（遮挡回归前）')
  await waitFor(async () => !(await commentGeo(win)).card, { label: '评论卡收起', timeout: 8000 })
  const pinScreen = {
    x: canvas.left + CLICK.dx,
    y: canvas.top + CLICK.dy,
  }
  const nodeNow = await rectOf(win, '.wb-el')
  check('遮挡回归前：卡片与钉点不重叠（前提成立）',
    !(Math.abs(nodeNow.x - pinScreen.x) < 40 && Math.abs(nodeNow.y - pinScreen.y) < 40),
    JSON.stringify({ node: nodeNow, pin: pinScreen }))
  await realDrag(win, { x: nodeNow.x, y: nodeNow.y }, pinScreen)
  const nodeOver = await rectOf(win, '.wb-el')
  const covered = nodeOver
    && pinScreen.x > nodeOver.left && pinScreen.x < nodeOver.right
    && pinScreen.y > nodeOver.top && pinScreen.y < nodeOver.bottom
  check('卡片已经被拖到钉点正上方（真的盖住了）', covered === true, JSON.stringify({ node: nodeOver, pin: pinScreen }))
  const pinHitWhenCovered = await hitSelf(win, `[data-board-comment-pin="${painted.pins[0].id}"]`)
  check('被节点盖住时钉点仍命中自己（评论层在节点之上）', pinHitWhenCovered === true, JSON.stringify(pinHitWhenCovered))
  // 真鼠标点它：这一步会选中节点还是打开评论卡，是"点得到"的最终判据。
  await realClick(win, pinScreen.x, pinScreen.y)
  const coveredCard = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.card ? g : null
  }, { label: '被遮挡时点钉点仍能打开评论卡', timeout: 8000 })
  check('被节点盖住时点钉点：打开的仍是评论卡（不是选中节点）', coveredCard.card === painted.pins[0].id, String(coveredCard.card))
  const cardHitCovered = await hitSelf(win, '[data-board-comment-card-close]')
  check('被节点盖住时评论卡的按钮仍命中自己', cardHitCovered === true, JSON.stringify(cardHitCovered))
  await shot(win, 'comments-occlusion')
  // 收拾现场：先收起评论卡（它正压在节点中心上，不收起来那一下拖拽会点在卡片上），
  // 再把卡片拖回原处 —— 并断言真的回去了（否则后面的用例都在"节点压在钉点上"的现场里跑）。
  await clickEl(win, '[data-board-comment-card-close]', '评论卡「关闭」（收拾现场）')
  await waitFor(async () => !(await commentGeo(win)).card, { label: '评论卡收起（收拾现场）', timeout: 8000 })
  // 起点不能取节点中心 —— 那正是钉点所在处，按下去会命中钉点（按钮），拖不动节点。
  // 从节点内部偏左上的一点抓，位移量与原计划一致。
  const grab = { x: nodeOver.left + 40, y: nodeOver.top + 30 }
  const target = { x: grab.x + (nodeNow.x - nodeOver.x), y: grab.y + (nodeNow.y - nodeOver.y) }
  await realDrag(win, grab, target)
  const nodeBack = await rectOf(win, '.wb-el')
  check('卡片已拖回原处（后续用例不在"节点压在钉点上"的现场里跑）',
    !!nodeBack && Math.abs(nodeBack.x - nodeNow.x) < 24 && Math.abs(nodeBack.y - nodeNow.y) < 24,
    JSON.stringify({ now: nodeNow, back: nodeBack }))

  // ————————————————— [4/6] 解决 / 重开 / 关板重开 —————————————————
  console.log('\n[4/6] 解决 → 钉点默认隐藏 → 重开（评论）→ 再解决 → 关板重开仍是已解决')
  // 面板在右上角，最容易和节点卡片重叠：先做命中测试，再用真鼠标点（clickEl）。
  const resolveHit = await hitSelf(win, '[data-board-comment-resolve]')
  check('面板「解决」命中自己（面板在节点之上）', resolveHit === true, JSON.stringify(resolveHit))
  const deleteHit = await hitSelf(win, '[data-board-comment-delete]')
  check('面板「删除」命中自己', deleteHit === true, JSON.stringify(deleteHit))
  await clickEl(win, '[data-board-comment-resolve]', '面板「解决」')
  const resolved = await waitSaved(seedBin, ws, boardId, boardEntry,
    (d) => d.comments.length === 1 && d.comments[0].resolvedAt > 0, '解决落盘')
  check('解决落盘（resolvedAt > 0）', resolved.comments[0].resolvedAt > 0, String(resolved.comments[0].resolvedAt))
  const hidden = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.pins.length === 0 ? g : null
  }, { label: '已解决的钉点默认隐藏', timeout: 8000 })
  check('解决后钉点默认隐藏（画布 0 个钉点）', hidden.pins.length === 0, JSON.stringify(hidden.pins))
  check('面板：未解决 0 / 已解决 1', hidden.openCount === 0 && hidden.resolvedCount === 1,
    `open=${hidden.openCount} resolved=${hidden.resolvedCount}`)
  check('没勾「显示已解决」时，已解决条目不出现在列表里', hidden.items.length === 0, JSON.stringify(hidden.items))
  const sections = await hostDom(win)(`
    const sec = (name) => {
      const el = document.querySelector('[data-board-comment-section="' + name + '"]')
      return el ? (el.textContent || '').trim() : null
    }
    return { open: sec('open'), resolved: sec('resolved'), list: document.querySelectorAll('[data-board-comments-list]').length }
  `)
  info('面板分区', sections)
  check('面板有两段语义：未解决段在位、已解决段随「显示已解决」出现',
    sections.list === 1 && /未解决|open/i.test(sections.open || '') && sections.resolved === null,
    JSON.stringify(sections))
  check('工具条角标消失（没有未解决）', hidden.badge === '', hidden.badge)

  // 打开「显示已解决」：钉点回来（虚线灰化）。
  await clickEl(win, '[data-board-comments-show-resolved]', '「显示已解决」')
  const shown = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.pins.length === 1 ? g : null
  }, { label: '显示已解决后钉点回来', timeout: 8000 })
  check('勾上「显示已解决」：钉点回来且标记为已解决', shown.pins[0].resolved === true, JSON.stringify(shown.pins[0]))
  check('勾上「显示已解决」：面板列出 1 条', shown.items.length === 1, JSON.stringify(shown.items))
  const sectionsShown = await hostDom(win)(`
    const el = document.querySelector('[data-board-comment-section="resolved"]')
    return el ? (el.textContent || '').trim() : null
  `)
  check('勾上「显示已解决」：出现「已解决」分区标题', /已解决|resolved/i.test(sectionsShown || ''), String(sectionsShown))
  await shot(win, 'comments-resolved')

  // 重开（评论）：resolvedAt 清掉、钉点回到未解决样式。
  await clickEl(win, '[data-board-comment-reopen]', '面板「重开」')
  const reopened = await waitSaved(seedBin, ws, boardId, boardEntry,
    (d) => d.comments.length === 1 && (d.comments[0].resolvedAt === null || d.comments[0].resolvedAt === undefined), '重开落盘')
  check('重开落盘（resolvedAt 被清掉）',
    reopened.comments[0].resolvedAt === null || reopened.comments[0].resolvedAt === undefined,
    JSON.stringify(reopened.comments[0].resolvedAt))
  const back = await commentGeo(win)
  check('重开后钉点不再是"已解决"样式', back.pins.length === 1 && back.pins[0].resolved === false, JSON.stringify(back.pins))
  check('重开后未解决计数回到 1', back.openCount === 1, String(back.openCount))

  // 再解决一次，然后关板重开：状态必须活着（穿透 board_get）。
  await clickEl(win, '[data-board-comment-resolve]', '面板「解决」（第二次）')
  await waitSaved(seedBin, ws, boardId, boardEntry, (d) => d.comments[0]?.resolvedAt > 0, '再解决落盘')
  await closeBoard(win)
  await gotoArtifacts(win)
  await openBoardCard(win, boardId)
  await clickEl(win, '[data-board-comment-mode]', '评论模式按钮（重开后）')
  const afterReopen = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.panel ? g : null
  }, { label: '重开后的评论面板', timeout: 10000 })
  check('关板重开：面板显示已解决 1 条', afterReopen.resolvedCount === 1, String(afterReopen.resolvedCount))
  check('关板重开：未解决 0 条', afterReopen.openCount === 0, String(afterReopen.openCount))
  check('关板重开：钉点仍按默认隐藏', afterReopen.pins.length === 0, JSON.stringify(afterReopen.pins))
  await shot(win, 'comments-reopened')

  // ————————————————— [5/6] 删除（两步确认）→ comments 键消失 —————————————————
  console.log('\n[5/6] 取消一次删除（不删）→ 确认删除 → 磁盘 comments 键消失、schema 仍是 3')
  await clickEl(win, '[data-board-comments-show-resolved]', '「显示已解决」（为了能看到条目）')
  await waitFor(async () => (await commentGeo(win)).items.length === 1, { label: '面板条目可见', timeout: 8000 })
  // 先点一次「删除」再「取消」：两步确认的取消分支不能把评论删掉。
  await clickEl(win, '[data-board-comment-delete]', '面板「删除」')
  await waitFor(() => rectOf(win, '[data-board-comment-delete-cancel]'), { label: '取消按钮', timeout: 8000 })
  await clickEl(win, '[data-board-comment-delete-cancel]', '面板「取消删除」')
  await sleep(300)
  const cancelState = read()
  check('取消删除：评论还在（版本库 comments 仍 1 条）', cancelState.comments.length === 1, String(cancelState.comments.length))

  // 真删：删除 → 确认删除。
  await clickEl(win, '[data-board-comment-delete]', '面板「删除」')
  await clickEl(win, '[data-board-comment-delete-confirm]', '面板「确认删除」')
  const deleted = await waitSaved(seedBin, ws, boardId, boardEntry,
    (d) => d.hasComments === false, '删评论落盘（comments 键消失）')
  check('删光评论：磁盘上 comments 键消失（空数组省略）', deleted.hasComments === false, String(deleted.hasComments))
  check('删光评论：评论数组为空', deleted.comments.length === 0, String(deleted.comments.length))
  check('删光评论：schema 仍是 3（不是回退）', deleted.schema === 3, String(deleted.schema))
  check('删光评论：源码树那份也没有 comments 键', deleted.sourceHasComments === false, String(deleted.sourceHasComments))
  const cleared = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.pins.length === 0 ? g : null
  }, { label: '钉点消失', timeout: 8000 })
  check('删光评论：画布 0 个钉点', cleared.pins.length === 0, JSON.stringify(cleared.pins))
  check('删光评论：面板回空态', cleared.empty === true, JSON.stringify(cleared.items))
  await shot(win, 'comments-deleted')

  // ————————————————— [6/6] 关板重开 + Esc 退出评论模式 —————————————————
  console.log('\n[6/6] 关板重开：空评论、schema 3；Esc 退出评论模式')
  await closeBoard(win)
  await gotoArtifacts(win)
  await openBoardCard(win, boardId)
  await clickEl(win, '[data-board-comment-mode]', '评论模式按钮（第二次重开）')
  const finalOpen = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.panel ? g : null
  }, { label: '最后的面板', timeout: 10000 })
  check('重开后仍是 0 个钉点', finalOpen.pins.length === 0, JSON.stringify(finalOpen.pins))
  check('重开后评论模式是开的（按钮 aria-pressed=true）', finalOpen.mode === 'true', String(finalOpen.mode))

  // Esc：先关面板层的东西，再退模式。这里没有草稿/卡片，所以一次 Esc 就退模式。
  await realKey(win, 'Escape')
  const afterEsc = await waitFor(async () => {
    const g = await commentGeo(win)
    return g.mode === 'false' ? g : null
  }, { label: 'Esc 退出评论模式', timeout: 8000 })
  check('Esc 退出评论模式（aria-pressed=false）', afterEsc.mode === 'false', String(afterEsc.mode))
  check('Esc 退出后钉点/草稿都没有（没有误建评论）', afterEsc.pins.length === 0 && afterEsc.draftOpen === false,
    JSON.stringify({ pins: afterEsc.pins.length, draft: afterEsc.draftOpen }))

  const last = read()
  info('最终版本库', { version: last.version, schema: last.schema, hasComments: last.hasComments, sourceSchema: last.sourceSchema })
  check('最终 schema 仍是 3', last.schema === 3, String(last.schema))
  check('最终没有 comments 键', last.hasComments === false, String(last.hasComments))
  check('最终源码树那份也是 schema 3', last.sourceSchema === 3, String(last.sourceSchema))
  await shot(win, 'comments-final')

  console.log('\n—— 关键数字 ——')
  info('磁盘', `v${before.version}（schema ${before.schema}）→ v${last.version}（schema ${last.schema}），` +
    `comments 键：${before.hasComments} → ${last.hasComments}`)
  info('评论', `正文 ${BODY.length} 字，钉点世界坐标 (${want.x},${want.y})，落盘 (${cm0.x},${cm0.y})，` +
    `编号 ${painted.pins[0].no}，已解决/未解决的两条路径都走过`)

  console.log(`\n${fails.length ? '❌' : '✅'} canvas comments e2e：${checks - fails.length}/${checks} 通过${fails.length ? `，${fails.length} 失败` : ''}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

const winPromise = waitForWindow()
require(path.join(APP, 'dist-electron', 'main.js'))
let mainWin = null
winPromise.then((w) => { mainWin = w })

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
            text: (document.body.innerText || '').slice(0, 1200),
            board: !!document.querySelector('[data-board="1"]'),
            mode: (document.querySelector('[data-board-comment-mode]') || {}).getAttribute
              ? document.querySelector('[data-board-comment-mode]').getAttribute('aria-pressed') : null,
            panel: !!document.querySelector('[data-board-comments-panel]'),
            pins: [...document.querySelectorAll('[data-board-comment-pin]')].map((el) => ({
              id: el.getAttribute('data-board-comment-pin'), left: el.style.left, top: el.style.top,
            })),
            draft: !!document.querySelector('[data-board-comment-draft]'),
            card: !!document.querySelector('[data-board-comment-card]'),
            error: (document.querySelector('[data-board-comment-error]') || {}).textContent || '',
            toast: [...document.querySelectorAll('.toast, .toast-item, [role="status"]')].map((x) => (x.textContent || '').trim()).slice(0, 6),
          })`)
          console.error('[debug]', JSON.stringify(dump, null, 2))
        } catch { /* ignore */ }
      }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
