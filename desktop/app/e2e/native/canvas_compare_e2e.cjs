#!/usr/bin/env electron
// canvas_compare_e2e.cjs — 「端口/手柄命中区」（P2-5）与「对比模式交互补全」（P2-A 缺口）
// 的 Electron 原生 e2e：真 Electron、真鼠标（sendInputEvent 走 Chromium 输入管线）、
// 真 DOM 几何、真 Go 版本库。不用 Playwright，也不 mock 任何一层。
//
// 为什么必须有一条真的（单测证明不了的四件事）：
//   1. 命中区是**浏览器算出来的**：::after 的 inset、z-index、反缩放 calc(px / var(--wb-k))
//      三者相乘之后到底谁在某个坐标上、elementFromPoint 返回谁 —— 只有真布局能回答；
//   2. 「重叠区的点击只会产生一种手势」是**输入管线**的事实：mouseDown 落在哪个元素上，
//      决定了拖出来的是缩放框还是要建的边；
//   3. 粗指针（@media (pointer: coarse)）在单测里根本不存在：靠 CDP 的 media 模拟
//      把 pointer 翻成 coarse，再扫一遍同一批坐标；
//   4. ⌥+点击 → 建 style 组 → 进对比 → 设基准 → ⌘Z 这条链穿过 store、commitBoard、
//      board.json 与真版本库；"进对比不新开 live、动画不改最终几何"也是渲染事实。
//
// 覆盖（任务 A + B）：
//   ① P2-5 细指针：沿底边中点逐 0.5px 扫，手柄段 → 端口段**首尾相接**（不留缝 = 不会掉到
//      空白上取消选中），接缝在底边外 +5px（= 端口命中区内边）；
//   ② P2-5 真手势：+4px 处按下=缩放手柄（改高度、无预览线）；+6px 处按下=拉线（有预览线、
//      不改 frame）；接缝两个方向都只产生一种手势，绝不"两种一起"；
//   ③ P2-5 粗指针：CDP 模拟 pointer:coarse → 手柄**整个视觉框**（±6）都归手柄，
//      端口中心推到 +20，接缝 +6；
//   ④ ⌥+点击第二个 artifact → 建 style 组 + 进对比（一条历史：⌘Z 后组消失、节点还在）；
//   ⑤ 进对比的 180ms 视口动画：animationName/duration 对得上；模拟 prefers-reduced-motion
//      后 animationName=none，且**最终 transform 与有动画时逐位相同**；
//   ⑥ 对比条键盘：←/→ 移动成员（焦点 + 选中，画布节点不被微移）、Enter 设基准、⌘Z 撤销；
//   ⑦ 节点右键菜单：「设为基准」「与当前对比」只在 artifact 上有；无对比时禁用且 title
//      说清原因；对比中设基准可点并落盘；
//   ⑧ Esc 层级不变：先退对比并恢复进入前视口。
//
// 用法（先构建三个产物）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   (cd ../.. && CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
//   npm run e2e:canvas-compare:native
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

// —— 真输入（全部走 sendInputEvent：Chromium 自己合成 pointerdown → pointermove → pointerup）——

async function realClick(win, x, y, modifiers = []) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py, modifiers })
  await sleep(50)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1, modifiers })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1, modifiers })
  await sleep(70)
  return { x: px, y: py }
}

async function realDoubleClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(50)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  await sleep(40)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 2 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 2 })
  await sleep(120)
}

async function realRightClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(50)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'right', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'right', clickCount: 1 })
  await sleep(120)
}

/** 按下 → 分步移动 → （可选）松手前探测 → 松手。 */
async function realDrag(win, from, to, { steps = 8, probe = null } = {}) {
  const wc = win.webContents
  const x1 = Math.round(from.x)
  const y1 = Math.round(from.y)
  const x2 = Math.round(to.x)
  const y2 = Math.round(to.y)
  wc.sendInputEvent({ type: 'mouseMove', x: x1, y: y1 })
  await sleep(50)
  wc.sendInputEvent({ type: 'mouseDown', x: x1, y: y1, button: 'left', clickCount: 1 })
  for (let i = 1; i <= steps; i++) {
    await sleep(16)
    wc.sendInputEvent({
      type: 'mouseMove',
      x: Math.round(x1 + (x2 - x1) * i / steps),
      y: Math.round(y1 + (y2 - y1) * i / steps),
      button: 'left',
      buttons: 1,
    })
  }
  await sleep(80)
  const seen = probe ? await probe() : null
  wc.sendInputEvent({ type: 'mouseUp', x: x2, y: y2, button: 'left', clickCount: 1 })
  await sleep(120)
  return seen
}

async function realKey(win, keyCode, modifiers = []) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  wc.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
  await sleep(90)
}

/**
 * 在某个坐标右键出 Board 自己的菜单。
 *
 * 为什么带兜底：`sendInputEvent` 的右键在部分 macOS 组合下不会合成 contextmenu，
 * 而"右键菜单里有哪两项"是要断言的东西 —— 兜底只补这一种情况（同参数的 DOM 事件）。
 */
async function openNodeMenu(win, pt) {
  await realRightClick(win, pt.x, pt.y)
  if (await hostDom(win)(`return !!document.querySelector('[data-board-ctx-menu]')`)) return true
  await hostDom(win)(`
    const el = document.elementFromPoint(${'${pt.x}'}, ${'${pt.y}'})
    const target = el && el.closest('[data-board-node-id]')
    if (!target) return false
    target.dispatchEvent(new MouseEvent('contextmenu', {
      bubbles: true, cancelable: true, button: 2, buttons: 2,
      clientX: ${'${pt.x}'}, clientY: ${'${pt.y}'},
    }))
    return true
  `)
  return await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-ctx-menu]')`), {
    label: '右键菜单',
    timeout: 6000,
  })
}

async function clickEl(win, selector, label) {
  const r = await waitFor(() => hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
  `), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
}

async function clickMatch(win, selector, re, label) {
  const r = await waitFor(() => hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})]
      .find((x) => re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
  `), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
}

// —— CDP：模拟 media feature（粗指针 / prefers-reduced-motion）——

function cdpSession(win) {
  const dbg = win.webContents.debugger
  if (!dbg.isAttached()) dbg.attach('1.3')
  return (method, params) => dbg.sendCommand(method, params)
}

/** features 传 [{name,value}]；传 [] 清空（回到真实环境的取值）。 */
async function emulateMedia(win, features) {
  const send = cdpSession(win)
  await send('Emulation.setEmulatedMedia', { media: '', features })
  await sleep(120)
}

/**
 * 粗指针（触屏）：CDP 的 `Emulation.setEmulatedMedia` **不认 pointer 这个特性**
 *（实测传 pointer:coarse 之后 matchMedia 仍是 false），而 `setTouchEmulationEnabled`
 * 会真的把 Blink 的 primary pointer type 翻成 coarse（连带 hover:none / any-pointer:coarse）。
 * 所以粗指针走这一条；断言仍然直接问 matchMedia，证明它真生效了。
 */
async function emulateCoarse(win, on) {
  const send = cdpSession(win)
  await send('Emulation.setTouchEmulationEnabled', { enabled: on, maxTouchPoints: on ? 5 : 1 })
  await sleep(150)
}

// —— 页面导航 ——

function seedCompare(ws) {
  try {
    const out = execFileSync('go', ['run', './desktop/app/e2e/native/seed_compare', ws], {
      cwd: REPO,
      encoding: 'utf8',
      env: goEnv,
      stdio: ['ignore', 'pipe', 'pipe'],
    })
    const line = out.trim().split('\n').filter(Boolean).pop() ?? ''
    const parsed = JSON.parse(line)
    if (!parsed.board?.id || !parsed.a?.id || !parsed.b?.id) throw new Error(`种子没有回 board/a/b：${line}`)
    return parsed
  } catch (e) {
    throw new Precondition(`种对比板失败：${e.message}`)
  }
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
    timeout: 30000,
  })
}

async function openBoardCard(win, id) {
  await clickEl(win, `.art-card[data-artifact-id="${id}"]`, `Board 卡片 ${id}`)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board="1"]')`), {
    label: 'Board 页面',
    timeout: 30000,
  })
}

// —— 断言用的读取器 ——

function boardGeo(win) {
  return hostDom(win)(`
    const canvas = document.querySelector('[data-board-canvas]')
    const world = document.querySelector('.wb-world')
    const kVar = world ? parseFloat(getComputedStyle(world).getPropertyValue('--wb-k')) : NaN
    const tf = world ? getComputedStyle(world).transform : 'none'
    let m = null
    if (tf && tf.startsWith('matrix(')) {
      const p = tf.slice(7, -1).split(',').map(Number)
      m = { a: p[0], d: p[3], e: p[4], f: p[5] }
    }
    const nodes = [...document.querySelectorAll('[data-board-node-id]')].map((el) => {
      const r = el.getBoundingClientRect()
      return {
        id: el.getAttribute('data-board-node-id'),
        selected: el.classList.contains('is-selected'),
        member: el.getAttribute('data-board-compare-member') === '1',
        live: el.classList.contains('is-canvas-live'),
        left: r.left, top: r.top, right: r.right, bottom: r.bottom, w: r.width, h: r.height,
        frame: {
          x: parseFloat(el.style.left) || 0,
          y: parseFloat(el.style.top) || 0,
          w: parseFloat(el.style.width) || 0,
          h: parseFloat(el.style.height) || 0,
        },
      }
    })
    return {
      page: !!document.querySelector('[data-board="1"]'),
      compareActive: !!document.querySelector('[data-board-canvas][data-board-compare-active="1"]'),
      vpEnter: world ? world.getAttribute('data-board-vp-enter') : null,
      animName: world ? getComputedStyle(world).animationName : '',
      animDur: world ? getComputedStyle(world).animationDuration : '',
      inlineTransform: world ? world.style.transform : '',
      k: kVar,
      m,
      canvas: canvas ? { x: canvas.getBoundingClientRect().left, y: canvas.getBoundingClientRect().top, w: canvas.clientWidth, h: canvas.clientHeight } : null,
      nodes,
      chips: [...document.querySelectorAll('.board-compare-chip[data-board-compare-member]')].map((el) => ({
        id: el.getAttribute('data-board-compare-member'),
        base: el.getAttribute('data-board-compare-chip-base') === '1',
        current: el.getAttribute('aria-current') === 'true',
        pressed: el.getAttribute('aria-pressed') === 'true',
        focused: document.activeElement === el,
      })),
      groupHeads: [...document.querySelectorAll('.board-group-head')].map((el) => ({
        id: el.getAttribute('data-board-group-head') || '',
        axis: el.getAttribute('data-board-group-axis') || '',
        text: (el.textContent || '').trim(),
      })),
      ctx: [...document.querySelectorAll('[data-board-ctx]')].map((el) => ({
        action: el.getAttribute('data-board-ctx'),
        label: (el.textContent || '').trim(),
        disabled: !!el.disabled,
        title: el.getAttribute('title') || '',
      })),
      preview: !!document.querySelector('[data-board-edge-preview]'),
      edges: document.querySelectorAll('[data-board-edge-id]').length,
    }
  `)
}

/**
 * 命中归属探针（P2-5 的核心断言）：以节点底边的中点为原点，
 * 对给定的一组 [dx, dy] 逐个问 elementFromPoint「这里归谁」。
 *
 * 只读 DOM / 不写任何状态，因此可以在同一个状态里连扫细指针与粗指针两遍。
 */
function hitProbe(win, nodeId, points) {
  return hostDom(win)(`
    const nodeEl = document.querySelector('[data-board-node-id="' + ${JSON.stringify(nodeId)} + '"]')
    if (!nodeEl) return null
    const nr = nodeEl.getBoundingClientRect()
    const handle = document.querySelector('[data-board-resize="s"]')
    const port = document.querySelector('[data-board-port="bottom"]')
    const hr = handle ? handle.getBoundingClientRect() : null
    const pr = port ? port.getBoundingClientRect() : null
    // 探针原点取整：鼠标事件只能是整数坐标，几何断言必须和手势用同一个原点。
    const bx = Math.round(nr.left + nr.width / 2)
    const by = Math.round(nr.bottom)
    const owner = (dx, dy) => {
      const el = document.elementFromPoint(bx + dx, by + dy)
      if (!el || !el.closest) return 'blank'
      if (el.closest('[data-board-resize]')) return 'handle'
      if (el.closest('[data-board-port]')) return 'port'
      if (el.closest('[data-board-node-id]')) return 'node'
      if (el.closest('[data-board-canvas]')) return 'canvas'
      return 'other'
    }
    return {
      bx, by,
      hasHandle: !!handle, hasPort: !!port,
      handleBox: hr ? { w: hr.width, h: hr.height, cx: hr.left + hr.width / 2, cy: hr.top + hr.height / 2 } : null,
      portBox: pr ? { w: pr.width, h: pr.height, cx: pr.left + pr.width / 2, cy: pr.top + pr.height / 2 } : null,
      // 端口中心相对节点底边的距离（世界/屏幕同一口径：k=1 的 seed 上应当等于 --bd-port-out）
      portOut: pr ? Math.round((pr.top + pr.height / 2 - nr.bottom) * 100) / 100 : null,
      owners: ${JSON.stringify(points)}.map(([dx, dy]) => [dx, dy, owner(dx, dy)]),
    }
  `)
}

/** 连续扫描：返回压缩后的 [dy, owner] 段列表（同 owner 合并）。 */
function scanSegments(owners) {
  const segs = []
  for (const [dx, dy, o] of owners) {
    if (dx !== 0) continue
    const last = segs[segs.length - 1]
    if (last && last.owner === o && Math.abs(dy - last.to - 0.5) < 1e-6) last.to = dy
    else segs.push({ owner: o, from: dy, to: dy })
  }
  return segs
}

async function main(win) {
  const seeded = seedCompare(ws)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · Board ${seeded.board.id} v${seeded.board.version}；产物 ${seeded.a.id} / ${seeded.b.id}`)
  const boardFile = path.join(ws, seeded.board.entry)
  const readBoard = () => {
    try {
      return JSON.parse(fs.readFileSync(boardFile, 'utf8'))
    } catch {
      return null
    }
  }

  await waitForLoad(win)
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron */ }

  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(JSON.stringify({ paths: [ws], active: ws }))}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })
  await hostDom(win)(`
    const b = document.querySelector('.new-session-btn')
    if (!b) return false
    b.click(); return true
  `)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.session-item.active')`), { label: '活跃会话', timeout: 40000 })

  console.log('\n[1/8] 打开 Board：两个 artifact 节点并排、k=1、未分组')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const opened = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.page && g.nodes.length === 2 && Math.abs(g.k - 1) < 1e-6 ? g : null
  }, { label: 'Board + 2 个节点', timeout: 30000 })
  check('两个 artifact 节点都渲染了', opened.nodes.length === 2, JSON.stringify(opened.nodes.map((n) => n.id)))
  check('种子里的组是空的（还没分组）', opened.groupHeads.length === 0 && !opened.compareActive,
    JSON.stringify({ heads: opened.groupHeads.length, compare: opened.compareActive }))
  const disk0 = await waitFor(() => {
    const d = readBoard()
    return d && (d.nodes || []).length === 2 ? d : null
  }, { label: 'board.json 可读', timeout: 20000 })
  check('board.json 里没有 groups 键（未分组）', (disk0.groups || []).length === 0, JSON.stringify(disk0.groups || []))
  await shot(win, 'compare-open')

  // P2-5：还没分组、也没有第二个选中时的右键菜单 —— 两项都必须"禁用 + 说明原因"。
  const aPt0 = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-a"]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `), { label: 'n-a 中心（右键用）', timeout: 15000 })
  await openNodeMenu(win, aPt0)
  const menuFresh = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.ctx.length ? g : null
  }, { label: '未分组时的右键菜单', timeout: 8000 })
  info('菜单项（未分组 / 没有对手）', menuFresh.ctx)
  const freshBase = menuFresh.ctx.find((c) => c.action === 'setBase')
  const freshPair = menuFresh.ctx.find((c) => c.action === 'compare')
  check('未分组时菜单也有「设为基准」「与当前对比」两项', !!freshBase && !!freshPair,
    JSON.stringify(menuFresh.ctx.map((c) => c.action)))
  check('没进对比时「设为基准」禁用，title = 先进入对比模式',
    freshBase.disabled === true && freshBase.title.includes('对比'), JSON.stringify(freshBase))
  check('没有对手 / 没有组时「与当前对比」禁用，title = 先选中另一个产物节点',
    freshPair.disabled === true && freshPair.title.length > 0, JSON.stringify(freshPair))
  await realKey(win, 'Escape')
  await waitFor(async () => !(await boardGeo(win)).ctx.length, { label: '菜单已关闭', timeout: 6000 })

  console.log('\n[2/8] P2-5 细指针：手柄段 → 端口段首尾相接（底边中点，0.5px 步长）')
  const aCenter = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-a"]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `), { label: 'n-a 中心', timeout: 15000 })
  await realClick(win, aCenter.x, aCenter.y)
  const selectedA = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.nodes.find((n) => n.id === 'n-a')?.selected ? g : null
  }, { label: 'n-a 选中（手柄 + 端口出现）', timeout: 8000 })
  check('选中 n-a 后手柄与端口都在（同一次选中里两套命中区共存）', selectedA.nodes.filter((n) => n.selected).length === 1)

  const scanPts = []
  for (let dy = -14; dy <= 34.0001; dy += 0.5) scanPts.push([0, Math.round(dy * 10) / 10])
  scanPts.push([11, 3], [-11, 3], [10, 14], [-10, 14], [0, 44])
  const fine = await waitFor(() => hitProbe(win, 'n-a', scanPts), { label: '命中探针（细指针）', timeout: 8000 })
  check('手柄（24px 命中）与端口（18px 命中）都渲染出来了',
    fine.hasHandle && fine.hasPort, JSON.stringify({ handle: fine.hasHandle, port: fine.hasPort }))
  check('端口中心在底边外 14px（--bd-port-out，细指针）', fine.portOut === 14, String(fine.portOut))
  check('手柄视觉 8px、端口视觉 10px（屏幕像素，与 k 无关）',
    Math.abs(fine.handleBox.w - 8) < 0.01 && Math.abs(fine.portBox.w - 10) < 0.01,
    JSON.stringify({ handle: fine.handleBox.w, port: fine.portBox.w }))
  const segs = scanSegments(fine.owners)
  info('底边中点的命中段（dx=0）', segs)
  const handleSeg = segs.find((s) => s.owner === 'handle')
  const portSeg = segs.find((s) => s.owner === 'port')
  {
    const owners = segs.map((x) => x.owner)
    const iH = owners.indexOf('handle')
    const iP = owners.indexOf('port')
    check('手柄段、端口段各只有一段且紧邻（没有交替，也没有第三种归属夹在中间）',
      iH >= 0 && iH === owners.lastIndexOf('handle') && iP >= 0 && iP === owners.lastIndexOf('port') && iP === iH + 1,
      JSON.stringify(owners))
  }
  check('两段首尾相接（缝 ≤ 1px：点边框外不会掉到空白上取消选中）',
    !!handleSeg && !!portSeg && portSeg.from - handleSeg.to <= 1,
    JSON.stringify({ handleTo: handleSeg && handleSeg.to, portFrom: portSeg && portSeg.from }))
  info('P2-5 接缝（细指针）', { 手柄止于: handleSeg && handleSeg.to, 端口起于: portSeg && portSeg.from, 预测: 5 })
  check('接缝就在底边外 +5px（= 端口命中区内边 = 手柄命中区外边）',
    !!handleSeg && Math.abs(handleSeg.to - 5) <= 1 && !!portSeg && Math.abs(portSeg.from - 5) <= 1,
    JSON.stringify({ handleTo: handleSeg && handleSeg.to, portFrom: portSeg && portSeg.from }))
  const own = new Map(fine.owners.map(([dx, dy, o]) => [`${dx},${dy}`, o]))
  check('底边外 +4.75px 归手柄（手柄不再被端口的命中区盖住）', own.get('0,4.5') === 'handle' || own.get('0,5') === 'handle',
    JSON.stringify([...own].filter(([k]) => k.startsWith('0,'))))
  check('端口可见圆点中心（+14）归端口', own.get('0,14') === 'port', String(own.get('0,14')))
  check('端口命中区的横向边界是 ±9（±10 之外不归端口）',
    own.get('10,14') !== 'port' && own.get('-10,14') !== 'port', JSON.stringify({ r: own.get('10,14'), l: own.get('-10,14') }))

  console.log('\n[3/8] P2-5 真手势：+4 缩放 / +6 拉线，各只触发一种')
  const baseFrame = (await boardGeo(win)).nodes.find((n) => n.id === 'n-a').frame
  const probePreview = () => hostDom(win)(`return {
    preview: !!document.querySelector('[data-board-edge-preview]'),
    edges: document.querySelectorAll('[data-board-edge-id]').length,
  }`)
  // ① 从底边外 +4px（手柄收窄后的命中区、已不在 8px 视觉框里）往下拖 60px = 缩放高度。
  const duringResize = await realDrag(
    win,
    { x: fine.bx, y: fine.by + 4 },
    { x: fine.bx, y: fine.by + 64 },
    { probe: probePreview },
  )
  check('+4px 处按下拖拽不出现拉线预览（这一格归手柄）', duringResize && duringResize.preview === false,
    JSON.stringify(duringResize))
  const resized = await waitFor(async () => {
    const g = await boardGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-a')
    return n && Math.abs(n.frame.h - baseFrame.h) > 20 ? g : null
  }, { label: '拖手柄改了高度', timeout: 8000 })
  const resizedH = resized.nodes.find((n) => n.id === 'n-a').frame.h
  info('拖手柄', { from: baseFrame.h, to: resizedH })
  check('+4px 处拖拽 = 缩放（高度变大，宽度不变）',
    resizedH > baseFrame.h + 20 && Math.abs(resized.nodes.find((n) => n.id === 'n-a').frame.w - baseFrame.w) < 1,
    JSON.stringify({ w: resized.nodes.find((n) => n.id === 'n-a').frame, base: baseFrame }))
  check('缩放不建边（还是 0 条）', resized.edges === 0, String(resized.edges))
  await realKey(win, 'z', ['meta'])
  const undone = await waitFor(async () => {
    const g = await boardGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-a')
    return n && Math.abs(n.frame.h - baseFrame.h) < 1 ? g : null
  }, { label: '⌘Z 撤销缩放', timeout: 8000 })
  check('⌘Z 把高度还回去（缩放是一次历史）', Math.abs(undone.nodes.find((n) => n.id === 'n-a').frame.h - baseFrame.h) < 1,
    String(undone.nodes.find((n) => n.id === 'n-a').frame.h))

  // ③ 角手柄不受收边影响：拖东南角 → 宽高一起变大（"四角仍可拖"这条不能靠推理）。
  const cornerPt = await hostDom(win)(`
    const el = document.querySelector('[data-board-resize="se"]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `)
  await realDrag(win, cornerPt, { x: cornerPt.x + 48, y: cornerPt.y + 48 })
  const cornerResized = await waitFor(async () => {
    const g = await boardGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-a')
    return n && n.frame.w > baseFrame.w + 20 && n.frame.h > baseFrame.h + 20 ? g : null
  }, { label: '拖东南角手柄', timeout: 8000 })
  const cornerFrame = cornerResized.nodes.find((n) => n.id === 'n-a').frame
  info('拖角手柄', { from: baseFrame, to: cornerFrame })
  check('四角手柄仍可拖（东南角：宽高一起变大）',
    cornerFrame.w > baseFrame.w + 20 && cornerFrame.h > baseFrame.h + 20, JSON.stringify(cornerFrame))
  check('拖角手柄不建边', cornerResized.edges === 0, String(cornerResized.edges))
  await realKey(win, 'z', ['meta'])
  const cornerUndone = await waitFor(async () => {
    const g = await boardGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-a')
    return n && Math.abs(n.frame.w - baseFrame.w) < 1 && Math.abs(n.frame.h - baseFrame.h) < 1 ? g : null
  }, { label: '⌘Z 撤销角手柄缩放', timeout: 8000 })
  check('⌘Z 撤销角手柄缩放（一条历史）', Math.abs(cornerUndone.nodes.find((n) => n.id === 'n-a').frame.w - baseFrame.w) < 1,
    JSON.stringify(cornerUndone.nodes.find((n) => n.id === 'n-a').frame))

  // ② 从端口可见圆点的中心拉线到 n-b = 建边；期间节点 frame 一格不动。
  const portCenter = { x: Math.round(fine.portBox.cx), y: Math.round(fine.portBox.cy) }
  const bCenter = await hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-b"]')
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `)
  const duringConnect = await realDrag(win, portCenter, bCenter, { probe: probePreview })
  check('端口中心拖拽出现拉线预览（这一格归端口）', duringConnect && duringConnect.preview === true,
    JSON.stringify(duringConnect))
  const connected = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.edges === 1 ? g : null
  }, { label: '松手建边', timeout: 8000 })
  check('松手建成 1 条边', connected.edges === 1, String(connected.edges))
  check('拉线不改节点 frame', Math.abs(connected.nodes.find((n) => n.id === 'n-a').frame.h - baseFrame.h) < 1,
    JSON.stringify(connected.nodes.find((n) => n.id === 'n-a').frame))
  await realKey(win, 'z', ['meta'])
  await waitFor(async () => (await boardGeo(win)).edges === 0, { label: '⌘Z 撤销新建的边', timeout: 8000 })
  check('⌘Z 撤掉新建的边（对比/连线都只走既有历史）', true)

  console.log('\n[4/8] P2-5 粗指针：整个手柄视觉框都归手柄')
  await emulateCoarse(win, true)
  const coarseMatched = await hostDom(win)(`return matchMedia('(pointer: coarse)').matches && matchMedia('(hover: none)').matches`)
  check('CDP 把 pointer 模拟成 coarse（媒体查询真的生效）', coarseMatched === true, String(coarseMatched))
  const coarsePts = []
  for (let dy = -14; dy <= 40.0001; dy += 0.5) coarsePts.push([0, Math.round(dy * 10) / 10])
  const coarse = await waitFor(() => hitProbe(win, 'n-a', coarsePts), { label: '命中探针（粗指针）', timeout: 8000 })
  check('粗指针：手柄视觉 12px、端口视觉 14px（放大了但仍是屏幕像素）',
    Math.abs(coarse.handleBox.w - 12) < 0.01 && Math.abs(coarse.portBox.w - 14) < 0.01,
    JSON.stringify({ handle: coarse.handleBox.w, port: coarse.portBox.w }))
  check('粗指针：端口中心推到 +20px（28px 命中区内边 = +6）', coarse.portOut === 20, String(coarse.portOut))
  const cSegs = scanSegments(coarse.owners)
  info('粗指针的命中段（dx=0）', cSegs)
  const cHandle = cSegs.find((s) => s.owner === 'handle')
  const cPort = cSegs.find((s) => s.owner === 'port')
  info('P2-5 接缝（粗指针）', { 手柄止于: cHandle && cHandle.to, 端口起于: cPort && cPort.from, 预测: 6 })
  check('粗指针：手柄段覆盖整个视觉框（±6 都归手柄）', !!cHandle && cHandle.to >= 5.5 && cHandle.from <= -5.5,
    JSON.stringify(cHandle))
  check('粗指针：接缝在 +6（= 手柄视觉下沿 = 端口命中区内边）',
    !!cHandle && Math.abs(cHandle.to - 6) <= 1 && !!cPort && Math.abs(cPort.from - 6) <= 1,
    JSON.stringify({ handleTo: cHandle && cHandle.to, portFrom: cPort && cPort.from }))
  check('粗指针：两段仍然首尾相接（缝 ≤ 1px）',
    !!cHandle && !!cPort && cPort.from - cHandle.to <= 1,
    JSON.stringify({ handleTo: cHandle && cHandle.to, portFrom: cPort && cPort.from }))
  await shot(win, 'compare-p25-coarse')
  await emulateCoarse(win, false)
  const fineAgain = await hostDom(win)(`return matchMedia('(pointer: coarse)').matches`)
  check('清掉模拟后回到细指针', fineAgain === false, String(fineAgain))

  console.log('\n[5/8] ⌥+点击两个未分组的 artifact → 建 style 组 + 进对比')
  // 先把视口记下来（进对比前的），退出时要比。
  const preCompare = await boardGeo(win)
  // 只有一个选中（n-a）时 ⌥+点 n-b：这不是多选，是"拿它俩比"。
  const bPt = await hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-b"]')
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `)
  await realClick(win, bPt.x, bPt.y, ['alt'])
  const compared = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.compareActive && g.chips.length === 2 ? g : null
  }, { label: '⌥+点击进入对比', timeout: 15000 })
  check('⌥+点击第二个 artifact → 进入对比（对比条 + 2 个 chip）',
    compared.compareActive && compared.chips.length === 2,
    JSON.stringify(compared.chips.map((c) => c.id)))
  check('⌥+点击先建了 style 组（组头出现、2 个成员）',
    compared.groupHeads.length === 1, JSON.stringify(compared.groupHeads))
  check('进对比不新开 live（成员上没有 is-canvas-live）',
    compared.nodes.every((n) => !n.live), JSON.stringify(compared.nodes.map((n) => [n.id, n.live])))
  check('对比墙统一到 k=1', Math.abs(compared.k - 1) < 1e-6, String(compared.k))
  const memberNodes = compared.nodes.filter((n) => n.member)
  check('两个成员都标了 data-board-compare-member=1', memberNodes.length === 2,
    JSON.stringify(memberNodes.map((n) => n.id)))
  // 180ms 的视口动画还在跑：几何断言说的是**最终位置**，先让它落定。
  await sleep(320)
  const geo = await boardGeo(win)
  const members2 = geo.nodes.filter((n) => n.member)
  const memberTop = Math.min(...members2.map((n) => n.top))
  check('成员顶部落在画布顶部 +96（COMPARE_TOP，不被对比条压住）',
    Math.abs(memberTop - (geo.canvas.y + 96)) <= 1.5,
    JSON.stringify({ memberTop, canvasTop: geo.canvas.y, gap: memberTop - geo.canvas.y }))
  const groupLeft = Math.min(...members2.map((n) => n.left))
  const groupRight = Math.max(...members2.map((n) => n.right))
  check('成员水平居中（左右留白差 ≤2px）',
    Math.abs((groupLeft - geo.canvas.x) - (geo.canvas.x + geo.canvas.w - groupRight)) <= 2,
    JSON.stringify({ left: groupLeft - geo.canvas.x, right: geo.canvas.x + geo.canvas.w - groupRight }))
  check('基准默认是第一个成员（createVariantGroup 的 base = 首个成员）',
    compared.chips[0]?.base === true && compared.chips[1]?.base === false,
    JSON.stringify(compared.chips))
  const diskGroup = await waitFor(() => {
    const d = readBoard()
    const g = (d?.groups || [])[0]
    return g && (g.members || []).length === 2 ? d : null
  }, { label: '建组落盘（board.json groups）', timeout: 20000 })
  check('建组写进 board.json：1 个 style 组 / 2 个成员 / 带 base',
    diskGroup.groups.length === 1 && diskGroup.groups[0].axis === 'style'
      && diskGroup.groups[0].members.length === 2 && !!diskGroup.groups[0].base,
    JSON.stringify(diskGroup.groups[0]))
  await shot(win, 'compare-entered')

  console.log('\n[6/8] 进对比的 180ms 视口动画 + prefers-reduced-motion')
  check('世界层带 data-board-vp-enter=1（动画只挂在这一次进入上）', compared.vpEnter === '1', String(compared.vpEnter))
  check('animationName = bd-vp-settle、duration = 0.18s',
    compared.animName === 'bd-vp-settle' && compared.animDur === '0.18s',
    JSON.stringify({ name: compared.animName, dur: compared.animDur }))
  // 等动画走完：最终 transform 必须等于世界层自己的 inline transform（动画只是过渡）。
  await sleep(320)
  const settled = await boardGeo(win)
  const inline = /translate\(([-\d.]+)px,\s*([-\d.]+)px\)\s*scale\(([-\d.]+)\)/.exec(settled.inlineTransform || '')
  const expX = inline ? Number(inline[1]) : NaN
  const expY = inline ? Number(inline[2]) : NaN
  const expK = inline ? Number(inline[3]) : NaN
  check('动画结束后 transform 回到 inline 值（逐位相同）',
    !!settled.m && Math.abs(settled.m.e - expX) < 0.01 && Math.abs(settled.m.f - expY) < 0.01
      && Math.abs(settled.m.a - expK) < 1e-6,
    JSON.stringify({ m: settled.m, inline: { expX, expY, expK } }))
  const t1 = settled.m
  // prefers-reduced-motion: reduce → 同一次进入不带动画，最终几何必须和 t1 完全一致。
  await realKey(win, 'Escape')
  const exited = await waitFor(async () => {
    const g = await boardGeo(win)
    return !g.compareActive ? g : null
  }, { label: 'Esc 退出对比', timeout: 8000 })
  check('Esc 退出对比（对比条消失）', !exited.compareActive && exited.chips.length === 0)
  check('退出后视口回到进入前的 k', Math.abs(exited.k - preCompare.k) < 1e-6, `${exited.k} vs ${preCompare.k}`)
  await emulateMedia(win, [{ name: 'prefers-reduced-motion', value: 'reduce' }])
  const reduced = await hostDom(win)(`return matchMedia('(prefers-reduced-motion: reduce)').matches`)
  check('CDP 模拟 prefers-reduced-motion: reduce 生效', reduced === true, String(reduced))
  await realClick(win, bPt.x, bPt.y, ['alt'])
  const reentered = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.compareActive && g.chips.length === 2 ? g : null
  }, { label: 'reduced-motion 下再进对比', timeout: 10000 })
  check('reduce 下没有视口动画（animationName = none）', reentered.animName === 'none', reentered.animName)
  check('reduce 下最终 k 仍是 1', Math.abs(reentered.k - 1) < 1e-6, String(reentered.k))
  const settled2 = await boardGeo(win)
  check('有动画 / 无动画的最终 transform 逐位相同（动画不改变几何）',
    !!settled2.m && Math.abs(settled2.m.e - t1.e) < 0.01 && Math.abs(settled2.m.f - t1.f) < 0.01
      && Math.abs(settled2.m.a - t1.a) < 1e-6,
    JSON.stringify({ withAnim: t1, reduced: settled2.m }))
  await emulateMedia(win, [])

  console.log('\n[7/8] 对比条键盘：←/→ 移动成员、Enter 设基准、⌘Z 撤销')
  const chipsFocused = await hostDom(win)(`
    const el = document.querySelector('.board-compare-chip[data-board-compare-member="n-a"]')
    if (!el) return null
    el.focus()
    return { id: document.activeElement?.getAttribute('data-board-compare-member') || '' }
  `)
  check('可以把焦点放到第一个 chip 上', chipsFocused?.id === 'n-a', JSON.stringify(chipsFocused))
  const beforeNudge = (await boardGeo(win)).nodes.map((n) => ({ id: n.id, frame: n.frame }))
  await realKey(win, 'Right')
  const afterRight = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.chips.find((c) => c.focused) ? g : null
  }, { label: '→ 移动 chip 焦点', timeout: 6000 })
  check('→ 把焦点移到第二个 chip', afterRight.chips.find((c) => c.focused)?.id === 'n-b',
    JSON.stringify(afterRight.chips.map((c) => [c.id, c.focused])))
  check('→ 同时把选中一起移过去（chip 的 aria-pressed 跟着走）',
    afterRight.chips.find((c) => c.id === 'n-b')?.pressed === true
      && afterRight.nodes.find((n) => n.id === 'n-b')?.selected === true,
    JSON.stringify(afterRight.chips.map((c) => [c.id, c.pressed])))
  check('←/→ 不会顺手微移节点（画布的 window 方向键被 chip 挡住）',
    JSON.stringify(afterRight.nodes.map((n) => ({ id: n.id, frame: n.frame }))) === JSON.stringify(beforeNudge),
    JSON.stringify({ before: beforeNudge, after: afterRight.nodes.map((n) => ({ id: n.id, frame: n.frame })) }))
  await realKey(win, 'Left')
  const afterLeft = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.chips.find((c) => c.focused)?.id === 'n-a' ? g : null
  }, { label: '← 回到第一个 chip', timeout: 6000 })
  check('← 回到第一个 chip（焦点与选中一起回来）', afterLeft.chips.find((c) => c.focused)?.id === 'n-a')
  // Enter = 设基准（本项目选定：Enter 切基准，不切"聚焦节点"——聚焦节点由 ←/→ + 选中承担）
  await realKey(win, 'Right')
  await waitFor(async () => (await boardGeo(win)).chips.find((c) => c.focused)?.id === 'n-b',
    { label: '焦点在 n-b', timeout: 6000 })
  await realKey(win, 'Return')
  const baseSet = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.chips.find((c) => c.id === 'n-b')?.base ? g : null
  }, { label: 'Enter 把 n-b 设为基准', timeout: 8000 })
  check('Enter = 设为基准（chip 的 data-board-compare-chip-base 换到 n-b）',
    baseSet.chips.find((c) => c.id === 'n-b')?.base === true
      && baseSet.chips.find((c) => c.id === 'n-a')?.base === false
      && baseSet.chips.filter((c) => c.current).length === 1,
    JSON.stringify(baseSet.chips))
  const diskBase = await waitFor(() => {
    const d = readBoard()
    const g = (d?.groups || [])[0]
    return g && g.base && g.base.artifactId === seeded.b.id ? d : null
  }, { label: '新基准落盘', timeout: 20000 })
  check('设基准写进 board.json（groups[0].base = b 那一版）',
    diskBase.groups[0].base.artifactId === seeded.b.id && Number(diskBase.groups[0].base.version) === seeded.b.version,
    JSON.stringify(diskBase.groups[0].base))
  await realKey(win, 'z', ['meta'])
  const baseUndone = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.chips.find((c) => c.id === 'n-a')?.base ? g : null
  }, { label: '⌘Z 撤销基准', timeout: 8000 })
  check('⌘Z 撤销基准（回到 n-a，一次 commitBoard 一条历史）',
    baseUndone.chips.find((c) => c.id === 'n-a')?.base === true, JSON.stringify(baseUndone.chips))
  await shot(win, 'compare-chips-keyboard')

  console.log('\n[8/8] 节点右键菜单：「设为基准」「与当前对比」')
  // 先把对比退出去，验"无对比时两项的禁用与文案"。
  await realKey(win, 'Escape')
  await waitFor(async () => !(await boardGeo(win)).compareActive, { label: '退出对比', timeout: 8000 })
  const bMid = await hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-b"]')
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `)
  await realKey(win, 'Escape') // 清掉选区，右键时"没有对手"
  await waitFor(async () => (await boardGeo(win)).nodes.every((n) => !n.selected), { label: '清空选区', timeout: 6000 })
  await openNodeMenu(win, bMid)
  const menuOff = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.ctx.length ? g : null
  }, { label: '右键菜单', timeout: 8000 })
  info('菜单项（无对比）', menuOff.ctx)
  const ctxBase = menuOff.ctx.find((c) => c.action === 'setBase')
  const ctxPair = menuOff.ctx.find((c) => c.action === 'compare')
  check('artifact 节点的菜单多了「设为基准」「与当前对比」两项',
    !!ctxBase && !!ctxPair && ctxBase.label.length > 0 && ctxPair.label.length > 0,
    JSON.stringify(menuOff.ctx.map((c) => c.action)))
  check('无对比时「设为基准」禁用且 title 说明原因（先进入对比）',
    ctxBase.disabled === true && ctxBase.title.length > 0, JSON.stringify(ctxBase))
  check('节点已有组时「与当前对比」可用，title 指向"进入它的组"（不需要第二个选中）',
    ctxPair.disabled === false && ctxPair.title.includes('组'), JSON.stringify(ctxPair))
  await shot(win, 'compare-ctx-off')
  await realKey(win, 'Escape')
  // 选中 n-a 再右键 n-b：「与当前对比」应当可用（两个都在组里 → 直接进那个组）。
  const aMid = await hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-a"]')
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `)
  await realClick(win, aMid.x, aMid.y)
  await waitFor(async () => (await boardGeo(win)).nodes.find((n) => n.id === 'n-a')?.selected, { label: '选中 n-a', timeout: 6000 })
  await openNodeMenu(win, bMid)
  const menuOn = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.ctx.length ? g : null
  }, { label: '右键菜单（有对手）', timeout: 8000 })
  info('菜单项（选中 n-a、右键 n-b）', menuOn.ctx)
  const pairOn = menuOn.ctx.find((c) => c.action === 'compare')
  check('选中另一个产物后「与当前对比」可点', pairOn.disabled === false && pairOn.title.length > 0,
    JSON.stringify(pairOn))
  await clickEl(win, '[data-board-ctx="compare"]', '菜单项「与当前对比」')
  const viaMenu = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.compareActive && g.chips.length === 2 ? g : null
  }, { label: '菜单进入对比', timeout: 12000 })
  check('「与当前对比」也走同一条链路（进对比 + 2 个 chip）',
    viaMenu.compareActive && viaMenu.chips.length === 2, JSON.stringify(viaMenu.chips.map((c) => c.id)))
  // 对比中：设为基准可点，点完基准换人；「与当前对比」自己变成"已在对比中"。
  const bMid2 = await hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-b"]')
    const r = el.getBoundingClientRect()
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `)
  await openNodeMenu(win, bMid2)
  const menuIn = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.ctx.length ? g : null
  }, { label: '对比中的右键菜单', timeout: 8000 })
  info('菜单项（对比中）', menuIn.ctx)
  const baseIn = menuIn.ctx.find((c) => c.action === 'setBase')
  const pairIn = menuIn.ctx.find((c) => c.action === 'compare')
  check('对比中「设为基准」可点（n-b 不是基准）', baseIn.disabled === false, JSON.stringify(baseIn))
  check('对比中「与当前对比」自禁并改成"已在对比中"的文案', pairIn.disabled === true && pairIn.label !== '', JSON.stringify(pairIn))
  await clickEl(win, '[data-board-ctx="setBase"]', '菜单项「设为基准」')
  const baseByMenu = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.chips.find((c) => c.id === 'n-b')?.base ? g : null
  }, { label: '菜单设基准', timeout: 10000 })
  check('菜单「设为基准」= setCompareBase（一条历史，chip 上换基准）',
    baseByMenu.chips.find((c) => c.id === 'n-b')?.base === true, JSON.stringify(baseByMenu.chips))
  await realKey(win, 'z', ['meta'])
  await waitFor(async () => (await boardGeo(win)).chips.find((c) => c.id === 'n-a')?.base,
    { label: '⌘Z 撤销菜单设的基准', timeout: 8000 })
  check('⌘Z 撤销菜单设的基准（与 Enter 同一条历史入口）', true)
  await shot(win, 'compare-ctx-on')

  console.log('\n[收尾] 既有行为：Esc 层级 / 双击成员先退对比')
  const beforeDbl = await boardGeo(win)
  await realKey(win, 'Escape')
  const afterEsc = await waitFor(async () => {
    const g = await boardGeo(win)
    return !g.compareActive ? g : null
  }, { label: 'Esc 退出对比', timeout: 8000 })
  check('Esc 先退对比（层级不变：live → 对比 → 拉线/框选 → 选区）', !afterEsc.compareActive)
  check('退出后视口恢复（k / x / y 都回到**第一次进对比前**的种子视口）',
    Math.abs(afterEsc.k - preCompare.k) < 1e-6
      && !!afterEsc.m && !!preCompare.m
      && Math.abs(afterEsc.m.e - preCompare.m.e) < 0.5
      && Math.abs(afterEsc.m.f - preCompare.m.f) < 0.5,
    JSON.stringify({ k: afterEsc.k, m: afterEsc.m, before: preCompare.m }))
  // 再进一次，然后双击成员：对比必须**先**退掉（否则 live 会挂在对比条下面）。
  await realKey(win, 'z', ['meta'])
  await sleep(200)
  const again = await boardGeo(win)
  if (!again.compareActive) {
    await realClick(win, aMid.x, aMid.y)
    await realClick(win, bMid2.x, bMid2.y, ['alt'])
  }
  const backInCompare = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.compareActive ? g : null
  }, { label: '再进对比', timeout: 12000 })
  check('再进对比（Esc 之间没有留下脏状态）', backInCompare.compareActive)
  const memberNow = await hostDom(win)(`
    const el = document.querySelector('[data-board-node-id][data-board-compare-member="1"]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { id: el.getAttribute('data-board-node-id'), x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `)
  await realDoubleClick(win, memberNow.x, memberNow.y)
  const afterDbl = await waitFor(async () => {
    const g = await boardGeo(win)
    return !g.compareActive ? g : null
  }, { label: '双击成员先退出对比', timeout: 10000 })
  check('双击成员先 exitCompare（再进 live）', !afterDbl.compareActive,
    JSON.stringify({ compare: afterDbl.compareActive, live: afterDbl.nodes.map((n) => [n.id, n.live]) }))

  console.log('\n—— 关键数字 ——')
  info('P2-5 细指针接缝', { 手柄命中区: '24 × 17（外侧收到 +5）', 端口命中区: '18 × 18 @ 中心 +14', 接缝: 5 })
  info('P2-5 粗指针接缝', { 手柄命中区: '24 × 18（外侧收到 +6）', 端口命中区: '28 × 28 @ 中心 +20', 接缝: 6 })
  info('对比条', compared.chips.map((c) => c.id).join(' / '))

  console.log(`\n${fails.length ? '❌' : '✅'} canvas compare e2e：${checks - fails.length}/${checks} 通过${fails.length ? `，${fails.length} 失败` : ''}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 前置检查：缺产物就 2（不是断言失败，别让人以为是产品坏了）——

const dataDir = makeTemp('hai-canvas-compare-data-')
const ws = makeTemp('hai-canvas-compare-ws-')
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
            compare: !!document.querySelector('[data-board-compare-active="1"]'),
            nodes: [...document.querySelectorAll('[data-board-node-id]')].map((el) => ({
              id: el.getAttribute('data-board-node-id'),
              sel: el.classList.contains('is-selected'),
              frame: [el.style.left, el.style.top, el.style.width, el.style.height].join(' '),
            })),
            handles: [...document.querySelectorAll('[data-board-resize]')].length,
            ports: [...document.querySelectorAll('[data-board-port]')].length,
          })`)
          console.error('[debug]', JSON.stringify(dump, null, 2))
        } catch { /* ignore */ }
      }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
