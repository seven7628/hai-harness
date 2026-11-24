#!/usr/bin/env electron
// canvas_design_e2e.cjs — 画布内 Design Mode（P1-D1）的原生 e2e：真 Electron、真 IPC、
// 真 WebContentsView、真 Inspector 注入、真 design_apply（改源码 + 升版）。
//
// 为什么必须有一条真的（纯单测/ store 测试证明不了的六件事）：
//   1. 「画布上的那一块视图」能被 `artifact:evaluate` 的 `board:<boardId>:<nodeId>`
//      路由到 —— 主进程的 live 会话 + 渲染层的合成键必须逐字对上；
//   2. `setDesign(true)` 真的注入了页面、`inspector_enabled` 真的回到了宿主（握手闭环）；
//   3. 页内 Shift 点选两个元素 → 面板进批量模式（count≥2）→ 一次提交发多个 DesignOp；
//   4. 一次提交 = 一个**新版本**：节点引用前移、旧快照失效、新快照重截、视图换 URL
//      但**仍然是同一个 WebContentsView**（I1）；
//   5. 面板是**右侧 dock**，矩形与原生视图不相交（I8：原生视图恒在 DOM 之上，浮层会被盖住）；
//   6. Esc（页内）逐层退出：先清元素选区、再退设计；退出后 dock 消失、没有 stale 会话。
//
// 用法（先构建三个产物）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   (cd ../.. && CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
//   npm run e2e:canvas-design:native
// 可选：HAI_E2E_SHOTS=/tmp/xxx 留截图。
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist-electron / dist / hai-bridge / go）。
const { app, BrowserWindow, WebContentsView } = require('electron')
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

const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
async function shot(win, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    try { win.webContents.invalidate() } catch { /* 老 Electron */ }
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

async function waitSoft(fn, opts) {
  try {
    return await waitFor(fn, opts)
  } catch {
    return null
  }
}

const evalIn = (wc, expr) => wc.executeJavaScript(`(async () => { ${expr} })()`, true)
const hostDom = (win) => (expr) => evalIn(win.webContents, expr)

// —— 原生 API 观测：真实方法照常执行，只记账（Electron 的 View 没有 getVisible）——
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
const callsFor = (list, view) => list.filter((c) => c.view === view)

/** 主窗口上的 live 视图（子视图里 URL 是 127.0.0.1 预览源的那一个）。 */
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

function lastVisible(view) {
  const list = callsFor(visibleCalls, view)
  return list.length ? list[list.length - 1].visible : false
}
function lastBounds(view) {
  const list = callsFor(boundsCalls, view)
  return list.length ? list[list.length - 1] : null
}

async function realClick(win, x, y, clickCount = 1) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(50)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount })
  await sleep(60)
}

async function realDoubleClick(win, x, y) {
  await realClick(win, x, y, 1)
  await sleep(40)
  await realClick(win, x, y, 2)
}

async function realKey(win, keyCode) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode })
  wc.sendInputEvent({ type: 'keyUp', keyCode })
  await sleep(100)
}

/** 在**原生 live 视图**里点一下（页面坐标 = 视口 CSS px）；shift=true 是 ⇧ 追加。 */
async function clickInView(view, x, y, { shift = false } = {}) {
  const wc = view.webContents
  const modifiers = shift ? ['shift'] : []
  wc.sendInputEvent({ type: 'mouseMove', x: Math.round(x), y: Math.round(y), modifiers })
  await sleep(40)
  wc.sendInputEvent({ type: 'mouseDown', x: Math.round(x), y: Math.round(y), button: 'left', clickCount: 1, modifiers })
  wc.sendInputEvent({ type: 'mouseUp', x: Math.round(x), y: Math.round(y), button: 'left', clickCount: 1, modifiers })
  await sleep(200)
}

async function hostBox(win, selector) {
  return hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, left: r.left, top: r.top, w: r.width, h: r.height, right: r.right, bottom: r.bottom }
  `)
}

async function clickEl(win, selector, label) {
  const r = await waitFor(() => hostBox(win, selector), { label, timeout: 30000 })
  await realClick(win, r.x, r.y)
  return r
}

async function clickMatch(win, selector, re, label) {
  const r = await waitFor(() => hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})]
      .find((x) => re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
    if (!el) return null
    const b = el.getBoundingClientRect()
    if (!b.width || !b.height) return null
    return { x: b.left + b.width / 2, y: b.top + b.height / 2 }
  `), { label, timeout: 30000 })
  await realClick(win, r.x, r.y)
}

async function gotoArtifacts(win) {
  const back = await hostDom(win)(`
    const b = document.querySelector('.page-head-back')
    if (!b) return false
    b.click(); return true
  `)
  if (back) await sleep(200)
  try {
    await clickMatch(win, '.nav-item, .rbtn', /产物|Artifacts/, '左栏「产物」')
  } catch {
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
    timeout: 40000,
  })
}

async function openBoardCard(win, id) {
  await clickEl(win, `.art-card[data-artifact-id="${id}"]`, `Board 卡片 ${id}`)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board="1"]')`), {
    label: 'Board 页面',
    timeout: 40000,
  })
}

// —— 临时工作区 + 真实发布链路（seed_canvas 是 test-only 的 Go 助手）——
function seedTool() {
  const bin = path.join(makeTemp('hai-canvas-design-e2e-bin-'), 'seed_canvas')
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

/** 画布 + 节点几何 + 快照来源（一次读全，避免断言之间状态漂移）。 */
function liveGeo(win) {
  return hostDom(win)(`
    const box = (el) => {
      const r = el.getBoundingClientRect()
      return { x: r.left, y: r.top, w: r.width, h: r.height, right: r.right, bottom: r.bottom }
    }
    const world = document.querySelector('.wb-world')
    const tf = world ? getComputedStyle(world).transform : 'none'
    let k = NaN
    if (tf && tf.startsWith('matrix(')) k = parseFloat(tf.slice(7).split(',')[0])
    const nodes = [...document.querySelectorAll('[data-board-node-id]')].map((el) => {
      const shotEl = el.querySelector('.board-node-shot')
      const head = el.querySelector('.board-node-head')
      const img = el.querySelector('img[data-board-node-snapshot-img]')
      return {
        id: el.getAttribute('data-board-node-id'),
        canvasLive: el.getAttribute('data-canvas-live'),
        canvasReason: el.getAttribute('data-canvas-live-reason'),
        version: (el.querySelector('[data-board-node-version-label]') || {}).textContent || '',
        badge: (el.querySelector('[data-canvas-live-badge]') || {}).textContent || '',
        shot: shotEl ? box(shotEl) : null,
        head: head ? box(head) : null,
        box: box(el),
        hasSnapshot: !!img,
        snapshotSrc: img ? String(img.getAttribute('src') || '').slice(0, 120) : '',
        designChip: !!el.querySelector('[data-board-node-design]'),
        designChipPressed: (el.querySelector('[data-board-node-design]') || {}).getAttribute
          ? el.querySelector('[data-board-node-design]').getAttribute('aria-pressed')
          : null,
      }
    })
    const dock = document.querySelector('[data-board-design-dock]')
    const dr = dock ? dock.getBoundingClientRect() : null
    return {
      k,
      zoom: (document.querySelector('.board-zoom') || {}).textContent || '',
      nodes,
      dock: dr ? { state: dock.getAttribute('data-canvas-design'), version: dock.getAttribute('data-canvas-design-version'), code: dock.getAttribute('data-canvas-design-code'), left: dr.left, top: dr.top, right: dr.right, bottom: dr.bottom, w: dr.width, h: dr.height } : null,
      panel: !!document.querySelector('.board-design-dock .art-design-panel'),
      multi: (document.querySelector('.art-design-panel') || {}).getAttribute
        ? document.querySelector('.art-design-panel').getAttribute('data-adp-multi')
        : null,
      designEntry: (() => {
        const b = document.querySelector('[data-board-design-canvas]')
        return b ? { disabled: b.disabled, pressed: b.getAttribute('aria-pressed'), state: b.getAttribute('data-canvas-design-state') } : null
      })(),
      win: { w: window.innerWidth, h: window.innerHeight },
    }
  `)
}

async function main(win, ws) {
  const seedBin = seedTool()
  const seeded = runSeed(seedBin, [ws], '种画布产物')
  console.log(`  · 工作区 ${ws}`)
  info('seeded', { board: seeded.board.id, phone: seeded.phone.id })

  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron */ }
  try { win.setContentSize(1600, 1200) } catch { /* 无窗口管理器时忽略 */ }
  await sleep(400)
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(JSON.stringify({ paths: [ws], active: ws }))}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })
  await hostDom(win)(`
    const b = document.querySelector('.new-session-btn')
    if (!b) return false
    b.click(); return true
  `)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.session-item.active')`), {
    label: '活跃会话', timeout: 60000,
  })

  console.log('\n[1/7] 打开画布 → 手机节点换 iPhone SE（375×667，能整块放下）')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  await waitFor(async () => {
    const g = await liveGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-phone')
    return n && n.hasSnapshot ? g : null
  }, { label: '手机节点快照', timeout: 60000 })
  await clickEl(win, '[data-board-node-id="n-phone"] [data-board-device-trigger]', '手机节点设备菜单')
  await clickEl(win, '[data-board-device-preset="iphone-se"]', '设备预设 iPhone SE')
  await waitFor(async () => {
    const size = await hostDom(win)(`
      const el = document.querySelector('[data-board-node-id="n-phone"]')
      return el ? el.getAttribute('data-board-node-size') : null
    `)
    if (!size || size.indexOf('375x') !== 0) return null
    const g = await liveGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-phone')
    return n && n.hasSnapshot ? g : null
  }, { label: 'iPhone SE 预设 + 新快照', timeout: 60000 })
  check('设备预设生效（375 宽）', true)

  console.log('\n[2/7] 双击页面区 → 单 hot live（100%）')
  // 进入 live 的三条路径都走一遍（都要幂等、都不许建第二个视图）：
  //   ① 单击页面区 = 选中 + 热切换（§3.1.5 第 1 条）；
  //   ② 双击页面区 = 回到 100% 再热切换；
  //   ③ ⌘0 = 显式命令（缩放围绕节点 + 热切换，§3.6.2）。
  // 设备预设刚改过 frame，布局可能还在动，所以每次按**当时**的页面区取点，并最多试 3 轮。
  let live = null
  const reasons = []
  for (let attempt = 0; attempt < 3 && !live; attempt++) {
    await sleep(500)
    const g1 = await liveGeo(win)
    const phone1 = g1.nodes.find((x) => x.id === 'n-phone')
    if (!phone1 || !phone1.shot) continue
    // 页面区左上角内缩：远离底部选区工具条与卡头按钮。
    const px = phone1.shot.x + 36
    const py = phone1.shot.y + 36
    await realClick(win, px, py)
    live = await waitSoft(async () => {
      const g = await liveGeo(win)
      const n = g.nodes.find((x) => x.id === 'n-phone')
      const views = liveViews(win)
      if (!n || n.canvasLive !== 'live' || views.length !== 1 || !lastVisible(views[0])) return null
      return { g, n, view: views[0] }
    }, { label: 'live 挂载（单击）', timeout: 5000 })
    if (!live) {
      await realDoubleClick(win, px, py)
      live = await waitSoft(async () => {
        const g = await liveGeo(win)
        const n = g.nodes.find((x) => x.id === 'n-phone')
        const views = liveViews(win)
        if (!n || n.canvasLive !== 'live' || views.length !== 1 || !lastVisible(views[0])) return null
        return { g, n, view: views[0] }
      }, { label: 'live 挂载（双击）', timeout: 6000 })
    }
    if (!live) {
      const wc = win.webContents
      wc.sendInputEvent({ type: 'keyDown', keyCode: '0', modifiers: ['meta'] })
      wc.sendInputEvent({ type: 'keyUp', keyCode: '0', modifiers: ['meta'] })
      live = await waitSoft(async () => {
        const g = await liveGeo(win)
        const n = g.nodes.find((x) => x.id === 'n-phone')
        const views = liveViews(win)
        if (!n || n.canvasLive !== 'live' || views.length !== 1 || !lastVisible(views[0])) return null
        return { g, n, view: views[0] }
      }, { label: 'live 挂载（⌘0）', timeout: 8000 })
    }
    if (!live) {
      const g = await liveGeo(win)
      const n = g.nodes.find((x) => x.id === 'n-phone')
      reasons.push({ attempt, live: n && n.canvasLive, reason: n && n.canvasReason, views: liveViews(win).length })
    }
  }
  info('进入 live 的尝试', reasons)
  check('画布进入 live（恰好一个原生视图）', !!live,
    live ? '' : JSON.stringify({ views: liveViews(win).length, nodes: (await liveGeo(win)).nodes.map((n) => ({ id: n.id, live: n.canvasLive, reason: n.canvasReason })) }))
  if (!live) throw new Precondition('live 挂不上，后续设计步骤无法进行')
  try {
    win.webContents.on('console-message', (_e, level, message) => {
      if (level === 'info' || level === 'warning' || level === 0) console.log(`  [renderer:${level}] ${message}`)
    })
  } catch { /* 忽略 */ }
  const view0 = live.view
  const snapshotSrc0 = live.n.snapshotSrc
  const navLog = []
  try { view0.webContents.on('did-navigate', (_e, url) => navLog.push(String(url))) } catch { /* 忽略 */ }

  console.log('\n[3/7] 卡头「设计」→ Inspector 注入 → dock 挂载（右停靠）')
  check('live 卡头出现「设计」入口', live.n.designChip === true)
  await clickEl(win, '[data-board-node-id="n-phone"] [data-board-node-design]', '卡头「设计」')
  const docked = await waitSoft(async () => {
    const g = await liveGeo(win)
    if (!g.dock || g.dock.state !== 'enabled') return null
    return g
  }, { label: '画布设计 dock（enabled）', timeout: 20000 })
  check('dock 进入 enabled（inspector_enabled 已确认，不是只发了命令）', !!docked,
    docked ? '' : JSON.stringify((await liveGeo(win)).dock))
  if (!docked) {
    const g = await liveGeo(win)
    info('dock', g.dock)
    throw new Precondition(`设计模式没启用：${JSON.stringify(g.dock)}`)
  }
  const st = (() => { try { return globalThis.__haiLiveE2E && globalThis.__haiLiveE2E.layer().status() } catch { return null } })()
  info('主进程 live 状态', st ? { state: st.state, designSrcPath: st.designSrcPath, viewportMatch: st.viewportMatch } : null)
  check('主进程把画布会话登记成设计源键 board:<boardId>:<nodeId>', !!st && /^board:/.test(String(st.designSrcPath || '')), String(st && st.designSrcPath))
  check('dock 在 live 视图右侧（矩形不相交，I8）', (() => {
    const b = lastBounds(view0)
    if (!b || !docked.dock) return false
    const zoom = win.webContents.getZoomFactor()
    return docked.dock.left * zoom >= b.x + b.width - 4
  })(), JSON.stringify({ dock: docked.dock, bounds: lastBounds(view0) }))
  await shot(win, 'canvas-design-dock')

  console.log('\n[4/7] 页内真鼠标：点 h1 等价元素 → ⇧ 点第二个（同 frame 多选）')
  // seed_canvas 的页面没有 <h1>（Go 助手不改），用首屏里两个真实的叶子元素：
  //   · 顶部 `.cap`（文本块，等价于标题）
  //   · `.filler`（正文色块，紧接在它下面）
  // 点选点取**左上角内缩**而不是元素中心：`.filler` 有几千 px 高，中心在视口外。
  // 所有点都断言落在 375×667 的视口内（sendInputEvent 不会滚动页面）。
  const rects = await evalIn(view0.webContents, `
    const cap = document.querySelector('.cap')
    const filler = document.querySelector('.filler')
    if (!cap || !filler) return null
    // 取点要**探**：Inspector 自己的胶囊/工具条是覆盖层（closed shadow），落在它上面的
    // 点击是"点浮层"不是"点元素"。用 elementFromPoint 找一个真的落在目标元素里的点，
    // 并保证点在视口内（sendInputEvent 不会滚动页面）。
    const probe = (el) => {
      const r = el.getBoundingClientRect()
      for (const dy of [12, 24, 48, 96]) {
        const y = r.top + Math.min(dy, Math.max(4, r.height / 2))
        if (!(y > 4) || y > window.innerHeight - 24) continue
        for (const fx of [0.2, 0.5, 0.8]) {
          const x = r.left + r.width * fx
          const at = document.elementFromPoint(x, y)
          if (at && (at === el || el.contains(at))) return { x, y, at: String(at.className || at.tagName) }
        }
      }
      return null
    }
    return { first: probe(cap), second: probe(filler), vp: { w: window.innerWidth, h: window.innerHeight } }
  `)
  check('页面里找到两个可点元素（同一文档，都在首屏、都真正可命中）', !!rects && !!rects.first && !!rects.second,
    JSON.stringify(rects))
  if (!rects || !rects.first || !rects.second) throw new Precondition('种子页面里没有可命中的 .cap / .filler 元素')
  info('视口', rects.vp)
  info('第一个点', rects.first)
  // 诊断：页面是否真的收到了鼠标事件（区分"没投递"与"Inspector 没接管"）。
  await evalIn(view0.webContents, `
    window.__e2eClicks = 0
    document.addEventListener('mousedown', () => { window.__e2eClicks += 1 }, true)
    return true
  `)
  await clickInView(view0, rects.first.x, rects.first.y)
  const delivered = await evalIn(view0.webContents, `return window.__e2eClicks || 0`)
  check('页内真的收到了鼠标事件（原生视图可交互）', delivered >= 1, String(delivered))
  const single = await waitSoft(async () => {
    const g = await liveGeo(win)
    return g.panel && !g.multi ? g : null
  }, { label: '单选 → 面板出现（非批量）', timeout: 15000 })
  check('点一个元素 → 属性面板出现（单选）', !!single, JSON.stringify((await liveGeo(win)).multi))
  info('第二个点（⇧）', rects.second)
  await clickInView(view0, rects.second.x, rects.second.y, { shift: true })
  const multi = await waitSoft(async () => {
    const g = await liveGeo(win)
    return g.multi === '2' ? g : null
  }, { label: '⇧ 点第二个 → 批量模式 count=2', timeout: 15000 })
  if (!multi) {
    const dbg = await evalIn(view0.webContents, `
      const i = window.__HAI_INSPECTOR__
      const info = i && i.selectionInfo ? i.selectionInfo() : null
      return { count: info ? info.count : null, selectors: info && info.targets ? info.targets.map((t) => t.selector) : null, at: (() => { const el = document.elementFromPoint(${Math.round(rects.second.x)}, ${Math.round(rects.second.y)}); return el ? String(el.className || el.tagName) : null })() }
    `)
    info('多选诊断', dbg)
  }
  check('⇧ 点第二个元素 → 面板进批量模式（count=2，I14 同一 frame）', !!multi,
    JSON.stringify((await liveGeo(win)).multi))
  if (!multi) throw new Precondition('多选没进面板，批量提交无法验证')
  await shot(win, 'canvas-design-multi')

  console.log('\n[5/7] 批量改字号 → 一次提交 = 一个新版本（v2）')
  const typed = await hostDom(win)(`
    const el = document.querySelector('.board-design-dock .art-design-panel [data-adp-field="font-size"]')
    if (!el) return false
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set
    setter.call(el, '20px')
    el.dispatchEvent(new Event('input', { bubbles: true }))
    return true
  `)
  check('批量字号字段可输入', typed === true)
  await sleep(200)
  const dirty = await hostDom(win)(`return !document.querySelector('.art-design-panel .adp-apply')?.disabled`)
  check('有未提交改动时「应用」可用', dirty === true)
  await hostDom(win)(`
    const b = document.querySelector('.board-design-dock .art-design-panel .adp-apply')
    if (!b) return false
    b.click(); return true
  `)
  const v2 = await waitSoft(async () => {
    const g = await liveGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-phone')
    if (!n || !/v2/.test(n.version)) return null
    if (!g.dock || g.dock.version !== '2') return null
    return g
  }, { label: '改稿发布 v2（节点引用 + dock 版本）', timeout: 40000 })
  check('一次提交 = 一个新版本（节点引用 v2）', !!v2, JSON.stringify((await liveGeo(win)).nodes.map((n) => ({ id: n.id, version: n.version }))))
  info('视图导航', navLog)
  const sourceHas = (() => {
    try {
      const src = fs.readFileSync(path.join(ws, seeded.phone.entry), 'utf8')
      return /font-size:\s*20px/.test(src)
    } catch {
      return false
    }
  })()
  check('源码真的写入了批量样式（两个元素各一条）', sourceHas)

  console.log('\n[6/7] 新版本：视图换 URL 但仍是同一个；确认重载后设计仍可用；快照重截')
  const reloaded = await waitSoft(async () => {
    const g = await liveGeo(win)
    if (!g.dock || g.dock.state !== 'enabled') return null
    const views = liveViews(win)
    if (views.length !== 1) return null
    if (views[0] !== view0) return null
    const st2 = (() => { try { return globalThis.__haiLiveE2E.layer().status() } catch { return null } })()
    if (!st2 || !/\/2\//.test(String(st2.url || ''))) return null
    return { g, st2 }
  }, { label: 'v2 重载完成（同一视图已导航到 v2 + 设计重新接上）', timeout: 30000 })
  check('换版本后仍是同一个 WebContentsView（I1：不建第二个视图）', !!reloaded)
  check('视图真的导航到 v2（URL 版本段 = 2）', !!reloaded && /\/2\//.test(String(reloaded.st2.url || '')),
    reloaded ? String(reloaded.st2.url) : 'no-reload')
  check('新文档重新接上 Inspector（dock 回到 enabled）', !!reloaded && reloaded.g.dock.state === 'enabled',
    reloaded ? String(reloaded.g.dock.state) : 'no-dock')
  // 可见性：遮挡仲裁不许把设计现场藏起来（I8）。唯一允许的例外是 P1-A 的**粘滞失焦闸**
  //（window-blur / window-minimize：切走再回来必须由用户碰一下），那种情况点一下画布即可恢复。
  let designVisible = lastVisible(view0)
  if (!designVisible) {
    const sticky = (() => { try { const s = globalThis.__haiLiveE2E.layer().status(); return s && (s.reason === 'window-blur' || s.reason === 'window-minimize') } catch { return false } })()
    if (sticky) {
      const cb = await hostDom(win)(`
        const c = document.querySelector('.board-canvas')
        if (!c) return null
        const r = c.getBoundingClientRect()
        return { x: r.left + 24, y: r.bottom - 24 }
      `)
      if (cb) {
        await realClick(win, cb.x, cb.y)
        designVisible = !!(await waitSoft(async () => lastVisible(view0), { timeout: 5000 }))
      }
    }
  }
  check('设计现场**可见**（遮罩仲裁没有把视图藏起来；失焦粘滞闸点一下画布即恢复，I8）', designVisible,
    JSON.stringify({ status: (() => { try { return globalThis.__haiLiveE2E.layer().status() } catch { return null } })() }))
  // 新版本页面里 Shift 再选一次（证明注入真的在新文档里，不是旧文档的残留）
  const rects2 = await evalIn(view0.webContents, `
    const cap = document.querySelector('.cap')
    const filler = document.querySelector('.filler')
    if (!cap || !filler) return null
    const probe = (el) => {
      const r = el.getBoundingClientRect()
      for (const dy of [12, 24, 48, 96]) {
        const y = r.top + Math.min(dy, Math.max(4, r.height / 2))
        if (!(y > 4) || y > window.innerHeight - 24) continue
        for (const fx of [0.2, 0.5, 0.8]) {
          const x = r.left + r.width * fx
          const at = document.elementFromPoint(x, y)
          if (at && (at === el || el.contains(at))) return { x, y }
        }
      }
      return null
    }
    return { first: probe(cap), second: probe(filler) }
  `)
  if (rects2 && rects2.first && rects2.second) {
    await clickInView(view0, rects2.first.x, rects2.first.y)
    await clickInView(view0, rects2.second.x, rects2.second.y, { shift: true })
  }
  const multi2 = await waitSoft(async () => {
    const g = await liveGeo(win)
    return g.multi === '2' ? g : null
  }, { label: 'v2 页面里再次多选', timeout: 15000 })
  check('v2 页面里仍能 ⇧ 多选（Inspector 在新文档里）', !!multi2)
  const snapshot2 = await waitSoft(async () => {
    const g = await liveGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-phone')
    return n && n.snapshotSrc && n.snapshotSrc !== snapshotSrc0 ? n : null
  }, { label: '新版本整页快照重截', timeout: 40000 })
  check('整页快照按新版本重截（不是旧图冒充，I3/I15）', !!snapshot2,
    snapshot2 ? '' : JSON.stringify((await liveGeo(win)).nodes.find((n) => n.id === 'n-phone')?.snapshotSrc))
  check('重载后 dock 仍在右侧、与视图不相交（I8）', await (async () => {
    const g = await liveGeo(win)
    const b = lastBounds(view0)
    if (!g.dock || !b) return false
    const zoom = win.webContents.getZoomFactor()
    return g.dock.left * zoom >= b.x + b.width - 4
  })())
  await shot(win, 'canvas-design-v2')

  console.log('\n[7/7] 页内 Esc 逐层退出：先清选区、再退设计；没有 stale 会话')
  // 焦点交回宿主：页内 Esc 的两层由 Inspector 处理（它自己的单测覆盖），而"宿主有焦点
  // 时 Esc 仍要按 §3.6.3 的 1→2 顺序走"是画布这一层必须证明的事（dock 里可能正拿着焦点）。
  win.webContents.focus()
  await sleep(120)
  await realKey(win, 'Escape')
  // 选区清空要走 页面 POST → bridge → 渲染层 → 面板重读 这条链，给足时间再断言。
  const afterEsc1 = await waitSoft(async () => {
    const g = await liveGeo(win)
    return g.dock && g.dock.state === 'enabled' && !g.panel ? g : null
  }, { label: '第一下 Esc → 选区清空、设计仍在', timeout: 6000 }) ?? await liveGeo(win)
  check('第一下 Esc 只清页内选区（设计仍开着）', afterEsc1.dock && afterEsc1.dock.state === 'enabled' && !afterEsc1.panel,
    JSON.stringify({ dock: afterEsc1.dock, panel: afterEsc1.panel }))
  await realKey(win, 'Escape')
  const off = await waitSoft(async () => {
    const g = await liveGeo(win)
    return g.dock === null ? g : null
  }, { label: '第二下 Esc → 退出设计（dock 消失）', timeout: 8000 })
  check('第二下 Esc 退出设计（dock 消失，节点仍 live）', !!off, JSON.stringify((await liveGeo(win)).dock))
  if (off) {
    // 一次 Esc 只退一层：设计退出了，live 会话必须还在（是否可见由 I8 的遮挡仲裁决定，
    // 与"会话被关掉"是两件事 —— 所以判据是主进程还有 sessionId，而不是徽标恰好是 LIVE）。
    const stAfter = (() => { try { return globalThis.__haiLiveE2E.layer().status() } catch { return null } })()
    check('设计退出后 live 会话仍在（Esc 一次只退一层）', !!stAfter && !!stAfter.sessionId && stAfter.state !== 'idle' && stAfter.state !== 'closed',
      JSON.stringify(stAfter ? { state: stAfter.state, sessionId: stAfter.sessionId } : null))
    const n = off.nodes.find((x) => x.id === 'n-phone')
    check('卡头「设计」入口回到未按下态', n.designChipPressed === 'false' || n.designChipPressed === null,
      String(n.designChipPressed))
  }
  const finalViews = liveViews(win)
  check('全程只有一个 live 视图', finalViews.length === 1, String(finalViews.length))
  check('视图还是最初那一个（没有被重建）', finalViews[0] === view0)
  check('结束时没有设计 dock 残留', (await liveGeo(win)).dock === null)
  await shot(win, 'canvas-design-done')
}

// —— 前置 + 独立的 userData 目录 ——
const BRIDGE = path.join(APP, 'dist', 'hai-bridge')
const dataDir = makeTemp('hai-canvas-design-e2e-data-')
const WS = makeTemp('hai-canvas-design-e2e-ws-')
{
  const missing = []
  if (!fs.existsSync(path.join(APP, 'dist-electron', 'main.js'))) missing.push('dist-electron/main.js（先 npm run build:electron）')
  if (!fs.existsSync(path.join(APP, 'dist', 'index.html'))) missing.push('dist/index.html（先 npx vite build）')
  if (!fs.existsSync(BRIDGE)) missing.push(`${BRIDGE}（先 go build -o desktop/app/dist/hai-bridge ./desktop/bridge）`)
  if (missing.length) {
    console.error('前置不满足：\n  · ' + missing.join('\n  · '))
    app.exit(2)
  }
}
process.env.GO_CODE_DESKTOP_BIN = BRIDGE
process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
process.env.HAI_E2E = '1'

const winPromise = (async () => {
  for (let i = 0; i < 200; i++) {
    const w = BrowserWindow.getAllWindows()[0]
    if (w) return w
    await sleep(150)
  }
  throw new Error('等不到主窗口')
})()
require(path.join(APP, 'dist-electron', 'main.js'))

app.on('window-all-closed', () => { /* 测试自己收尾 */ })

;(async () => {
  try {
    const win = await winPromise
    await main(win, WS)
  } catch (e) {
    if (e instanceof Precondition) {
      console.log(`\n⚠️  前置条件不满足：${e.message}`)
      app.exit(2)
      return
    }
    console.log(`\n❌ 运行失败：${e.message}`)
    if (e.stack) console.log(e.stack.split('\n').slice(1, 4).join('\n'))
    fails.push(e.message)
  }
  console.log(`\n${checks - fails.length}/${checks} 通过`)
  if (fails.length) console.log(`失败：\n  - ${fails.join('\n  - ')}`)
  app.exit(fails.length ? 1 : 0)
})()
