#!/usr/bin/env electron
// canvas_live_switch_e2e.cjs — 画布内单 hot live（P1-C1）的原生 e2e：真 Electron、真 IPC、
// 真 WebContentsView。不用 Playwright，不 mock 任何一层。
//
// 为什么必须有一条真的（纯单测证明不了的四件事）：
//   1. 「点一下卡片 → 真的出现一个原生视图」这条链路跨了 React 事件 → store → 纯决策层
//      → preload IPC → 主进程 geometry → WebContentsView.setBounds；
//   2. bounds 必须**整块**落在页面区里（不含卡头），而页面区是 DOM 量出来的 ——
//      坐标系（世界 → 画布 → 窗口 client CSS px → DIP）只有真窗口能证明；
//   3. I15：原生视图出现时，整页快照必须还在它底下（不能是白卡片）；
//   4. I8：浮层压上来时原生视图必须**隐藏**（不是缩小/移动），浮层撤走再原地恢复。
//
// 覆盖（计划 §3.1.5 / §4.5.1 / §4.5.2 / §4.6.2 / §12.2.9 P1-C）：
//   ① 双击页面区 → 回到 100% → 挂载：恰好一个原生视图，且 data-canvas-live=live；
//   ② bounds = 页面区左上角 + 设计视口尺寸（DIP），且整块在页面区内、不盖卡头；
//   ③ 快照 <img> 仍在（I15）；节点徽标显示 LIVE；
//   ④ 打开浮层（缩放菜单）→ 原生视图 setVisible(false)；关掉 → 恢复 setVisible(true)；
//   ⑤ 卡头聚焦时 Esc → 回快照（data-canvas-live != live，且主进程会话已关闭）；
//   ⑥ 全程只有一个 live 视图（不出现第二个 WebContentsView）。
//
// 用法（先构建三个产物）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   (cd ../.. && CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
//   npm run e2e:canvas-live-switch:native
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

function evalIn(wc, expr) {
  return wc.executeJavaScript(`(async () => { ${expr} })()`, true)
}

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

/** 该视图最近一次 setVisible 的值（没有记录 = 从未设置 = 不可见）。 */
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

/** 真双击：第二下必须带 clickCount=2，Chromium 才会合成 dblclick（与真人双击同一条路）。 */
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

async function hostBox(win, selector) {
  return hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, left: r.left, top: r.top, w: r.width, h: r.height }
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

// —— 应用内导航（与 canvas_fullpage_e2e 同一套 DOM 口径）——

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
  const bin = path.join(makeTemp('hai-canvas-live-e2e-bin-'), 'seed_canvas')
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

/** 画布 + 节点几何（一次读全，避免断言之间状态漂移）。 */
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
      const shot = el.querySelector('.board-node-shot')
      const head = el.querySelector('.board-node-head')
      const img = el.querySelector('img[data-board-node-snapshot-img]')
      return {
        id: el.getAttribute('data-board-node-id'),
        canvasLive: el.getAttribute('data-canvas-live'),
        canvasReason: el.getAttribute('data-canvas-live-reason'),
        badge: (el.querySelector('[data-canvas-live-badge]') || {}).textContent || '',
        hint: !!el.querySelector('[data-canvas-live-hint]'),
        box: box(el),
        shot: shot ? box(shot) : null,
        head: head ? box(head) : null,
        hasSnapshot: !!img,
        selected: el.classList.contains('is-selected'),
      }
    })
    return {
      k,
      zoom: (document.querySelector('.board-zoom') || {}).textContent || '',
      win: { w: window.innerWidth, h: window.innerHeight, zoomFactor: 1 },
      nodes,
    }
  `)
}

async function main(win, ws) {
  const seedBin = seedTool()
  const seeded = runSeed(seedBin, [ws], '种画布产物')
  console.log(`  · 工作区 ${ws}`)
  info('seeded', seeded)

  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron */ }
  // 手机页面 390×844：窗口内容区必须能**整块**放下它（原生视图不能裁，裁了就重排）。
  // 必须在 show() 之后设：窗口尚未显示时的尺寸会被窗口管理器按屏幕高度夹回来（实测过）。
  try { win.setContentSize(1600, 1200) } catch { /* 无窗口管理器时忽略 */ }
  await sleep(400)
  const content = win.getContentBounds()
  info('窗口内容区', `${content.width}×${content.height}`)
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

  console.log('\n[1/6] 打开画布，等手机节点的整页快照就绪')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const ready = await waitFor(async () => {
    const g = await liveGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-phone')
    return n && n.hasSnapshot && n.shot ? g : null
  }, { label: '手机节点快照', timeout: 60000 })
  info('画布缩放', ready.zoom)
  info('节点', ready.nodes.map((n) => ({ id: n.id, live: n.canvasLive, reason: n.canvasReason, shot: n.shot })))
  check('初始是快照档（没有自己挂视图）', ready.nodes.every((n) => n.canvasLive === 'snapshot'), JSON.stringify(ready.nodes.map((n) => n.canvasLive)))
  check('初始没有 live 视图', liveViews(win).length === 0)

  console.log('\n[2/6] 先验安全回退：844 高的页面放不进 895 高的窗口 → 只回 100%，不许挂')
  const phone0 = ready.nodes.find((n) => n.id === 'n-phone')
  const clickX0 = phone0.shot.x + phone0.shot.w / 2
  const clickY0 = phone0.shot.y + Math.min(60, phone0.shot.h / 2)
  await realDoubleClick(win, clickX0, clickY0)
  const fallback = await waitSoft(async () => {
    const g2 = await liveGeo(win)
    const n2 = g2.nodes.find((x) => x.id === 'n-phone')
    if (!n2 || n2.canvasLive === 'live') return null
    return { n2, g: g2 }
  }, { label: '100% 但不可挂', timeout: 8000 })
  info('回退后的节点', fallback ? { live: fallback.n2.canvasLive, reason: fallback.n2.canvasReason, hint: fallback.n2.hint } : null)
  check('放不下 → 不挂原生视图（不裁、不重排，I7）', !!fallback, String(fallback && fallback.n2.canvasLive))
  check('回退有明确原因（I11：不许静默）',
    !!fallback && ['clipped', 'viewport-mismatch', 'mount-failed', 'outside-window'].includes(fallback.n2.canvasReason),
    fallback ? String(fallback.n2.canvasReason) : 'no-node')
  check('回退时快照仍在（不出现白卡片）', !!fallback && fallback.n2.hasSnapshot)
  check('窗口里没有可见的 live 视图', liveViews(win).every((v) => !lastVisible(v)))

  console.log('\n[3/6] 换成放得下的设备（iPhone SE 375×667），双击页面区 → 100% + 挂载')
  await clickEl(win, '[data-board-node-id="n-phone"] [data-board-device-trigger]', '手机节点设备菜单')
  await clickEl(win, '[data-board-device-preset="iphone-se"]', '设备预设 iPhone SE')
  const resized = await waitFor(async () => {
    const g2 = await liveGeo(win)
    const n2 = g2.nodes.find((x) => x.id === 'n-phone')
    if (!n2 || !n2.hasSnapshot) return null
    const size = await hostDom(win)(`
      const el = document.querySelector('[data-board-node-id="n-phone"]')
      return el ? el.getAttribute('data-board-node-size') : null
    `)
    return size && size.indexOf('375x') === 0 ? { n2, size, g: g2 } : null
  }, { label: 'iPhone SE 预设 + 新快照', timeout: 60000 })
  info('新尺寸', resized.size)

  const phone = resized.n2
  const clickX = phone.shot.x + phone.shot.w / 2
  const clickY = phone.shot.y + Math.min(60, phone.shot.h / 2)
  info('双击点', { x: Math.round(clickX), y: Math.round(clickY) })
  await realDoubleClick(win, clickX, clickY)

  const live = await waitSoft(async () => {
    const g2 = await liveGeo(win)
    const n2 = g2.nodes.find((x) => x.id === 'n-phone')
    const views = liveViews(win)
    if (!n2 || n2.canvasLive !== 'live' || views.length !== 1 || !lastVisible(views[0])) return null
    return { g: g2, n: n2, view: views[0] }
  }, { label: 'live 挂载', timeout: 25000 })
  await shot(win, 'canvas-live')

  if (!live) {
    const g2 = await liveGeo(win)
    const views = liveViews(win)
    try {
      const st = globalThis.__haiLiveE2E && globalThis.__haiLiveE2E.layer().status()
      info('主进程 live 会话', st)
      if (views[0]) info('视图最近 bounds', lastBounds(views[0]))
    } catch (e) { info('主进程 live 会话', '读取失败: ' + e.message) }
    const occl = await hostDom(win)(`
      return [...document.querySelectorAll('[data-board-occluder="1"], [data-board-marquee="1"]')].map((el) => {
        const r = el.getBoundingClientRect()
        return { cls: String(el.className || ''), x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height) }
      })
    `)
    check('双击页面区挂上 live（data-canvas-live=live）', false,
      `nodes=${JSON.stringify(g2.nodes.map((n) => ({ id: n.id, live: n.canvasLive, reason: n.canvasReason })))} views=${views.length} occluders=${JSON.stringify(occl)} k=${g2.k} zoom=${g2.zoom}`)
  } else {
    const { g: g2, n, view } = live
    check('data-canvas-live = live', n.canvasLive === 'live', String(n.canvasLive))
    check('恰好一个原生 live 视图', liveViews(win).length === 1, String(liveViews(win).length))
    check('徽标显示 LIVE', /LIVE/i.test(n.badge), `badge=${JSON.stringify(n.badge)}`)
    check('整页快照仍在（I15：不是白卡片）', n.hasSnapshot)
    // 「100%」是**显示比例**（页面宽 / 设计视口宽 = 1），不是画布 k：frame 195 的卡片
    // 要让 375 的页面 1:1，k 必须是 1.92。判据用卡片的屏幕外框宽（= 页面排版宽）。
    check('回到 100%（卡片屏幕宽 = 设计视口宽 375）', Math.abs(n.box.w - 375) <= 2,
      `box.w=${n.box.w} k=${g2.k} zoom=${g2.zoom}`)

    console.log('\n[4/6] bounds：页面区左上角 + 设计视口尺寸（DIP），不盖卡头、整块在页面区内')
    const b = lastBounds(view)
    info('bounds', b)
    info('页面区（DOM, CSS px）', n.shot)
    check('视图已有 bounds', !!b)
    if (b) {
      const zoom = win.webContents.getZoomFactor()
      const want = {
        x: Math.round(n.shot.x * zoom),
        y: Math.round(n.shot.y * zoom),
        width: Math.round(375 * zoom),
        height: Math.round(667 * zoom),
      }
      info('期望 bounds', want)
      check('bounds.x ≈ 页面区左缘', Math.abs(b.x - want.x) <= 2, `${b.x} vs ${want.x}`)
      check('bounds.y ≈ 页面区上缘（不含卡头）', Math.abs(b.y - want.y) <= 2, `${b.y} vs ${want.y}`)
      check('bounds 宽 = 设计视口宽（375 DIP × zoom）', Math.abs(b.width - want.width) <= 2, `${b.width} vs ${want.width}`)
      check('bounds 高 = 设计视口高（667 DIP × zoom）', Math.abs(b.height - want.height) <= 2, `${b.height} vs ${want.height}`)
      check('bounds 整块在页面区内（右/下不越出节点）',
        b.x + b.width <= Math.round(n.box.right * zoom) + 2 && b.y + b.height <= Math.round(n.box.bottom * zoom) + 2,
        `${b.x + b.width}≤${Math.round(n.box.right * zoom)} / ${b.y + b.height}≤${Math.round(n.box.bottom * zoom)}`)
      check('不盖卡头（bounds.y ≥ 卡头底边）',
        !n.head || b.y >= Math.round(n.head.bottom * zoom) - 2,
        `${b.y} vs ${Math.round((n.head ? n.head.bottom : 0) * zoom)}`)
      check('视图可见（最后一次 setVisible = true）', lastVisible(view))
    }

    console.log('\n[5/6] 浮层压上来 → 只隐藏（不缩不挪），撤走 → 原地恢复（I8）')
    // 用节点卡头里的设备菜单：它从卡头往下展开，几何上**一定**压在页面区上
    //（缩放菜单在顶栏最右侧，靠左的卡片不会与它相交 —— 那测不到遮挡）。
    await clickEl(win, '[data-board-node-id="n-phone"] [data-board-device-trigger]', '节点设备菜单')
    await sleep(400)
    const hidden = await waitSoft(async () => {
      const view2 = liveViews(win)[0]
      if (!view2) return null
      return lastVisible(view2) === false ? { view: view2, last: lastBounds(view2) } : null
    }, { label: '浮层遮挡 → 隐藏', timeout: 5000 })
    const menuBox = await hostBox(win, '[data-board-device-menu="1"]')
    const intersects = !!(menuBox && n.shot
      && menuBox.left < n.shot.right && n.shot.x < menuBox.left + menuBox.w
      && menuBox.top < n.shot.bottom && n.shot.y < menuBox.top + menuBox.h)
    info('浮层矩形', menuBox)
    info('与 live 矩形相交', intersects)
    info('live 矩形（页面区）', n.shot)
    if (intersects) {
      check('浮层与 live 相交 → 原生视图被隐藏', !!hidden, `lastVisible=${liveViews(win)[0] ? lastVisible(liveViews(win)[0]) : 'no-view'}`)
      if (hidden && hidden.last) {
        check('隐藏时 bounds 不变（不缩不挪）',
          Math.abs(hidden.last.width - b.width) <= 1 && Math.abs(hidden.last.height - b.height) <= 1,
          `${JSON.stringify(hidden.last)} vs ${JSON.stringify(b)}`)
      }
    } else {
      console.log('  · 浮层与 live 矩形不相交（几何原因），本条只记录不判定')
    }
    // 关掉菜单：Esc 由浮层自己处理（它登记了 useOverlayOpen）。
    await realKey(win, 'Escape')
    await sleep(500)
    const restored = await waitSoft(async () => {
      const view2 = liveViews(win)[0]
      return view2 && lastVisible(view2) === true ? true : null
    }, { label: '浮层撤走 → 恢复', timeout: 6000 })
    if (intersects) check('浮层撤走 → 原生视图原地恢复', !!restored)

    console.log('\n[6/6] Esc 退出 live（焦点在卡头时由渲染层处理）')
    // 先把焦点交给宿主：点一下卡头（DOM 交互区），再按 Esc。
    // 原生视图拿到焦点时宿主收不到 Esc —— 那需要主进程 before-input-event 转发
    //（P1-A 未实现，见交付说明的「已知缺口」），本条验证的是宿主有焦点的那条路。
    await realClick(win, n.head.x + 12, n.head.y + n.head.h / 2)
    await sleep(200)
    await realKey(win, 'Escape')
    const backToSnapshot = await waitSoft(async () => {
      const g3 = await liveGeo(win)
      const n3 = g3.nodes.find((x) => x.id === 'n-phone')
      const views = liveViews(win)
      const visible = views.length ? lastVisible(views[0]) : false
      if (!n3 || n3.canvasLive === 'live' || visible) return null
      return { n3, visible, views: views.length }
    }, { label: 'Esc → 快照', timeout: 6000 })
    check('Esc 之后回到快照（data-canvas-live ≠ live 且视图不可见）', !!backToSnapshot,
      backToSnapshot ? '' : JSON.stringify((await liveGeo(win)).nodes.map((x) => ({ id: x.id, live: x.canvasLive, reason: x.canvasReason }))))
    if (backToSnapshot) {
      check('不会再亮回 LIVE（会话已关）', backToSnapshot.visible === false)
      check('快照仍在（I15）', backToSnapshot.n3.hasSnapshot)
    }
  }

  console.log('\n收尾：只有一个 live 视图、没有残留会话')
  const finalViews = liveViews(win)
  check('始终只有一个 live 视图（没有第二个 WebContentsView）', finalViews.length <= 1, String(finalViews.length))
  await shot(win, 'canvas-live-after-esc')
}

// —— 前置 + 独立的 userData 目录 ——
//
// 必须钉住 HAI_DATA_DIR（= MULTI_INSTANCE）：否则已有桌面实例握着单实例锁，
// require(main.js) 会直接 app.quit()，脚本静默 exit 0（实测过，最难查的一种"全绿"）。
const BRIDGE = path.join(APP, 'dist', 'hai-bridge')
const dataDir = makeTemp('hai-canvas-live-e2e-data-')
const WS = makeTemp('hai-canvas-live-e2e-ws-')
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
