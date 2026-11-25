#!/usr/bin/env electron
// canvas_fullpage_e2e.cjs — 全页快照画布（P0-D）的 Electron 原生 e2e：真 Electron、真 IPC
// 截图、真 DOM 几何。不用 Playwright，也不 mock 任何一层。
//
// 为什么必须有一条真的（单测证明不了的三件事）：
//   1. 「整页」只有 Chromium 的 Page.getLayoutMetrics + captureBeyondViewport 能证明 ——
//      纯单测只能说"尺寸算得对"，说不了"下半页真的在像素里"；
//   2. frame 与整页图的比例、object-fit: contain（不是 cover）、画布缩放只走父级
//      transform 而**不重排/不重截**，这三条都是渲染 + 布局事实；
//   3. schema 2 的 artifact.viewport 能不能活着穿过「保存 → 版本库 → 重开」这条链路，
//      只有真 bridge + 真版本库能证明（前端单测里文档只是内存对象）。
//
// 覆盖（计划 §3.1.5 快照显示合同 / §4.6.8 截图格式 / §5.2 P0 / §6 E2E-1 + 几何验收）：
//   ① 两个真实 HTML 产物并排在一块 schema 2 的板上：桌面 1440×900 视口、整页 4200；
//      手机 390×844 视口、整页 5000。frame 就是各自整页比例（360×1050 / 195×2500），
//      显式 viewport {w,h,dpr:1,fit:responsive,capture:full}，不自动撑满画布；
//   ② <img> 的 naturalWidth/Height == viewport.w × documentHeight × dpr —— 整页，不是首屏；
//   ③ 把快照 data URL 解码进 canvas 做像素断言：顶部/底部色带的**颜色与行数**都对
//      （24px 的带子 ⇒ 24 行像素），中间是填充色。既证明截到了下半页，也证明没被拉伸；
//   ④ object-fit: contain（绝不 cover）、frame 保留各自整页宽高比、两个 frame 并排且都
//      不等于画布尺寸；改窗口大小 frame 一格不动（不会"自动撑满画布"）；
//   ⑤ 画布 50% / 100% / 200%：两张图都还在、宽高比不变、世界坐标 frame 不动；
//      「适配画布」后两个节点都完整落在画布可视区内；
//   ⑥ 方向键微移 → 自动保存 → 按 board_get 的读序读回：schema 仍是 2、两个节点的
//      artifact.viewport 原样；关板重开：两张快照仍是整页尺寸（没有退回 frame 尺寸）；
//   ⑦ P2-B 断点矩阵：一个 2 成员的风格组点「矩阵」→ 4 列 × 2 行 = 8 个 artifact 节点，
//      组头 axis=matrix / 网格 4x2，视口自动 fit（k 变小、8 格全在可视区内）；整理后
//      4 个不同 x / 2 个不同 y、列行 gap 都是 24；board.json 落盘为 matrix + 8 members +
//      每格双坐标；Cmd+Z 回到 2 成员的风格组；再展开后关板重开，矩阵仍然活着。
//
// 为什么不用 Playwright：与 artifact_board_e2e / artifact_snapshot_e2e 同一口径 —— 这里
// 要的是 Electron 主进程的 artifact:snapshot IPC 与渲染进程的真实布局，换一套运行时看到
// 的是另一件事。窗口尺寸用 setContentSize 走真窗口（改尺寸是用户动作，不是测试特权）。
//
// 用法（先构建三个产物）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   (cd ../.. && CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
//   npm run e2e:canvas-fullpage:native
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
    // 窗口被遮挡时 capturePage 可能拿到上一帧合成结果（实测：刚点完「适配画布」拍到的
    // 还是菜单打开、缩放胶囊写着 100% 的旧帧）。DOM 断言不受影响，但既然要留证据，
    // 就先请求一次重绘再等一帧 —— 截图里显示的必须是断言看到的那个状态。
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

async function realClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  return { x: px, y: py }
}

async function realDoubleClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  await sleep(40)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 2 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 2 })
  await sleep(100)
}

async function realKey(win, keyCode) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode })
  wc.sendInputEvent({ type: 'keyUp', keyCode })
  await sleep(80)
}

/** 真组合键（Cmd/Ctrl 由平台决定；Electron 的 modifiers 用 meta）。 */
async function realCombo(win, keyCode, modifiers = []) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  wc.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
  await sleep(100)
}

/** ⇧ 点：选中第二个节点而不替换选区。 */
async function realShiftClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py, modifiers: ['shift'] })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1, modifiers: ['shift'] })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1, modifiers: ['shift'] })
  await sleep(80)
  return { x: px, y: py }
}

async function typeText(win, text) {
  for (const ch of text) {
    win.webContents.sendInputEvent({ type: 'char', keyCode: ch })
    await sleep(12)
  }
}

async function hostBox(win, selector) {
  return await hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `)
}

async function clickEl(win, selector, label) {
  const r = await waitFor(() => hostBox(win, selector), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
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
  return await realClick(win, r.x, r.y)
}

// —— 期望值（独立于 seed：fixture 的尺寸是 e2e 的合同，改了就两边一起红）——

const DPR = 1
/** 与 `artifacts.BoardSchema` / `lib/board.ts` 的 BOARD_SCHEMA 同步（P2-D 起为 3）。 */
const BOARD_SCHEMA = 3
const EXPECT = {
  'n-desktop': {
    name: 'desktop',
    viewport: { w: 1440, h: 900 },
    documentHeight: 4200,
    frame: { x: 120, y: 200, w: 360, h: 1050 },
    topColor: [29, 78, 216], // #1d4ed8
    bottomColor: [255, 0, 255], // #ff00ff
    topStrip: 20,
    bottomStrip: 24,
  },
  'n-phone': {
    name: 'phone',
    viewport: { w: 390, h: 844 },
    documentHeight: 5000,
    frame: { x: 560, y: 200, w: 195, h: 2500 },
    topColor: [15, 118, 110], // #0f766e
    bottomColor: [0, 255, 102], // #00ff66
    topStrip: 16,
    bottomStrip: 20,
  },
}
const NODE_IDS = Object.keys(EXPECT)

// —— 画布几何快照（一次读全，避免断言之间状态漂移）——

function boardGeo(win) {
  return hostDom(win)(`
    const box = (el) => {
      const r = el.getBoundingClientRect()
      return { x: r.left, y: r.top, w: r.width, h: r.height, right: r.right, bottom: r.bottom }
    }
    const world = document.querySelector('.wb-world')
    const canvas = document.querySelector('[data-board-canvas]')
    const kVar = world ? parseFloat(getComputedStyle(world).getPropertyValue('--wb-k')) : NaN
    const tf = world ? getComputedStyle(world).transform : 'none'
    let kMatrix = NaN
    if (tf && tf.startsWith('matrix(')) kMatrix = parseFloat(tf.slice(7).split(',')[0])
    const nodes = [...document.querySelectorAll('[data-board-node-id]')].map((el) => {
      const img = el.querySelector('img[data-board-node-snapshot-img]')
      const shot = el.querySelector('.board-node-shot')
      const cs = img ? getComputedStyle(img) : null
      return {
        id: el.getAttribute('data-board-node-id'),
        artifactId: el.getAttribute('data-artifact-id') || '',
        version: Number(el.getAttribute('data-artifact-version') || 0) || 0,
        snapshotState: el.getAttribute('data-board-node-snapshot') || '',
        health: el.getAttribute('data-board-node-health') || '',
        scaled: el.hasAttribute('data-board-node-snapshot-scaled'),
        selected: el.classList.contains('is-selected'),
        worldFrame: {
          x: parseFloat(el.style.left) || 0,
          y: parseFloat(el.style.top) || 0,
          w: parseFloat(el.style.width) || 0,
          h: parseFloat(el.style.height) || 0,
        },
        box: box(el),
        shotBox: shot ? box(shot) : null,
        shotOverflowY: shot ? shot.scrollHeight - shot.clientHeight : 0,
        img: img ? {
          complete: img.complete,
          naturalWidth: img.naturalWidth,
          naturalHeight: img.naturalHeight,
          objectFit: cs.objectFit,
          objectPosition: cs.objectPosition,
          inlineObjectFit: img.style.objectFit || '',
          box: box(img),
          src: img.src,
        } : null,
      }
    })
    return {
      page: !!document.querySelector('[data-board="1"]'),
      title: (document.querySelector('[data-board-title]')?.textContent || '').trim(),
      zoomText: (document.querySelector('.board-zoom')?.textContent || '').trim(),
      k: Number.isFinite(kVar) ? kVar : kMatrix,
      kMatrix,
      canvas: canvas ? box(canvas) : null,
      nodes,
    }
  `)
}

/** P0-F2：变体组 DOM 契约（组框 / 组头 / 节点坐标胶囊 / 工具条入口）。 */
function groupGeo(win) {
  return hostDom(win)(`
    const box = (el) => {
      if (!el) return null
      const r = el.getBoundingClientRect()
      return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height), right: Math.round(r.right), bottom: Math.round(r.bottom) }
    }
    const heads = [...document.querySelectorAll('.board-group-head[data-board-group-id]')].map((el) => ({
      id: el.getAttribute('data-board-group-id') || '',
      axis: el.getAttribute('data-board-group-axis') || '',
      mode: el.getAttribute('data-board-group-mode') || '',
      title: (el.querySelector('.board-group-title')?.textContent || '').trim(),
      members: Number(el.querySelector('.board-group-count')?.getAttribute('data-board-group-count') || 0) || 0,
      // P2-B：矩阵组头的 4x2 网格钩子（一维组没有这个属性）。
      grid: el.querySelector('[data-board-group-grid]')?.getAttribute('data-board-group-grid') || '',
      box: box(el),
    }))
    const outlines = [...document.querySelectorAll('[data-board-group-outline]')].map((el) => ({
      id: el.getAttribute('data-board-group-outline') || '',
      box: box(el),
    }))
    const chips = [...document.querySelectorAll('[data-board-node-id]')].map((el) => {
      const chip = el.querySelector('[data-board-node-variant]')
      return {
      id: el.getAttribute('data-board-node-id') || '',
      variant: chip?.getAttribute('data-board-node-variant') || '',
      group: chip?.getAttribute('data-board-node-group') || '',
      selected: el.classList.contains('is-selected'),
      // P2-B：快照是否就绪（等 8 张图落定再整理，几何才稳定）。
      snapshot: el.getAttribute('data-board-node-snapshot') || '',
      box: box(el),
      worldFrame: {
        x: parseFloat(el.style.left) || 0,
        y: parseFloat(el.style.top) || 0,
        w: parseFloat(el.style.width) || 0,
        h: parseFloat(el.style.height) || 0,
      },
      }
    })
    const createStyle = document.querySelector('[data-board-group-create="1"]')
    const createBreakpoint = document.querySelector('[data-board-group-create="breakpoint"]')
    const toolbarArrange = document.querySelector('.board-selbar [data-board-group-arrange="1"]')
    const world = document.querySelector('.wb-world')
    const kVar = world ? parseFloat(getComputedStyle(world).getPropertyValue('--wb-k')) : NaN
    return {
      heads,
      outlines,
      chips,
      canvas: box(document.querySelector('[data-board-canvas]')),
      k: Number.isFinite(kVar) ? kVar : NaN,
      createStyle: !!createStyle,
      createBreakpoint: !!createBreakpoint,
      toolbarArrange: toolbarArrange ? box(toolbarArrange) : null,
      selected: chips.filter((c) => c.selected).map((c) => c.id),
    }
  `)
}

/** P2-A：对比模式的 DOM 契约（视口 / 条 / 成员 / 降透明 / chip 状态）。 */
function compareGeo(win) {
  return hostDom(win)(`
    const box = (el) => {
      if (!el) return null
      const r = el.getBoundingClientRect()
      return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height), bottom: Math.round(r.bottom) }
    }
    const canvasEl = document.querySelector('[data-board-canvas]')
    const world = document.querySelector('.wb-world')
    const tf = world ? getComputedStyle(world).transform : 'none'
    let tx = NaN, ty = NaN, kMatrix = NaN
    if (tf && tf.startsWith('matrix(')) {
      const p = tf.slice(7).split(',')
      kMatrix = parseFloat(p[0]); tx = parseFloat(p[4]); ty = parseFloat(p[5])
    }
    const kVar = world ? parseFloat(getComputedStyle(world).getPropertyValue('--wb-k')) : NaN
    const nodes = [...document.querySelectorAll('[data-board-node-id]')].map((el) => ({
      id: el.getAttribute('data-board-node-id') || '',
      member: el.getAttribute('data-board-compare-member') || '',
      hover: el.getAttribute('data-board-compare-hover') || '',
      opacity: Number(getComputedStyle(el).opacity),
      selected: el.classList.contains('is-selected'),
    }))
    const card = document.querySelector('.wb-el')
    const bar = document.querySelector('[data-board-compare-bar]')
    const chips = [...document.querySelectorAll('.board-compare-chip[data-board-compare-member]')].map((el) => ({
      id: el.getAttribute('data-board-compare-member') || '',
      text: (el.querySelector('.board-compare-chip-text')?.textContent || '').trim(),
      pressed: el.getAttribute('aria-pressed') === 'true',
      current: el.getAttribute('aria-current') === 'true',
      base: el.classList.contains('is-base'),
      hovered: el.classList.contains('is-hover'),
      baseMark: (el.querySelector('.board-compare-base-mark')?.textContent || '').trim(),
      box: box(el),
    }))
    return {
      active: !!document.querySelector('[data-board-canvas][data-board-compare-active="1"]'),
      k: Number.isFinite(kVar) ? kVar : kMatrix,
      kMatrix, tx, ty,
      canvas: box(canvasEl),
      bar: box(bar),
      barAria: bar ? bar.getAttribute('aria-label') : '',
      nodes,
      chips,
      cardOpacity: card ? Number(getComputedStyle(card).opacity) : null,
      exitBtn: !!document.querySelector('[data-board-compare-exit]'),
      baseDisabled: document.querySelector('[data-board-compare-base]')?.disabled ?? null,
      eliminateDisabled: document.querySelector('[data-board-compare-eliminate]')?.disabled ?? null,
    }
  `)
}

async function waitBothSnapshots(win, label, timeout = 90000) {
  return await waitFor(async () => {
    const g = await boardGeo(win)
    if (!g.page) return null
    const ready = NODE_IDS.every((id) => {
      const n = g.nodes.find((x) => x.id === id)
      return n && n.snapshotState === 'ok' && n.img && n.img.complete && n.img.naturalWidth > 0
    })
    return ready ? g : null
  }, { label, timeout })
}

/**
 * 解码快照 data URL → canvas → 沿 x=75% 从最上/最下一行数同色行。
 *
 * 为什么不用 nativeImage：主进程的 nativeImage 在 macOS 上不解 webp（返回空图），而整页
 * 快照首选格式就是 webp。canvas 走 Chromium 的图片解码，与用户看到的像素同一条路径。
 * 为什么数**行数**而不只是看颜色：色带高度是 fixture 的确定值（20/24、16/20 CSS px，dpr=1
 * ⇒ 同样多的像素行）。只判"底部有洋红"证明不了比例没被拉伸；行数能。
 */
function decodeShotPixels(win) {
  const spec = {}
  for (const id of NODE_IDS) {
    spec[id] = {
      topColor: EXPECT[id].topColor,
      bottomColor: EXPECT[id].bottomColor,
    }
  }
  return hostDom(win)(`
    const spec = ${JSON.stringify(spec)}
    const near = (a, b, tol = 40) =>
      Array.isArray(a) && a.length >= 3 &&
      Math.abs(a[0] - b[0]) <= tol && Math.abs(a[1] - b[1]) <= tol && Math.abs(a[2] - b[2]) <= tol
    const out = {}
    for (const id of Object.keys(spec)) {
      const s = spec[id]
      const img = document.querySelector('[data-board-node-id="' + id + '"] img[data-board-node-snapshot-img]')
      if (!img || !img.naturalWidth) { out[id] = { error: 'no-snapshot-image' }; continue }
      const c = document.createElement('canvas')
      c.width = img.naturalWidth
      c.height = img.naturalHeight
      const ctx = c.getContext('2d', { willReadFrequently: true })
      ctx.drawImage(img, 0, 0)
      const at = (x, y) => Array.from(ctx.getImageData(Math.round(x), Math.round(y), 1, 1).data)
      const x = Math.floor(c.width * 0.75)
      const scanDown = (color) => {
        let n = 0
        for (let y = 0; y < c.height; y++) { if (near(at(x, y), color)) n++; else break }
        return n
      }
      const scanUp = (color) => {
        let n = 0
        for (let y = c.height - 1; y >= 0; y--) { if (near(at(x, y), color)) n++; else break }
        return n
      }
      const topRows = scanDown(s.topColor)
      const bottomRows = scanUp(s.bottomColor)
      const middle = at(x, Math.floor(c.height / 2))
      out[id] = {
        width: c.width,
        height: c.height,
        topSample: at(x, 3),
        bottomSample: at(x, c.height - 4),
        middleSample: middle,
        topRows,
        bottomRows,
        bottomBandStartRow: c.height - bottomRows,
        middleNearTop: near(middle, s.topColor),
        middleNearBottom: near(middle, s.bottomColor),
      }
    }
    return out
  `)
}

/** 缩放菜单：点 .board-zoom → 点菜单项（文字完全匹配）。真鼠标，不用 store 内部 API。 */
async function pickZoom(win, label) {
  await clickEl(win, '.board-zoom', '缩放菜单按钮')
  const r = await waitFor(() => hostDom(win)(`
    const items = [...document.querySelectorAll('.wb-zoom-menu .wb-zoom-item')]
    const el = items.find((x) => (x.textContent || '').trim() === ${JSON.stringify(label)})
    if (!el) return null
    const b = el.getBoundingClientRect()
    if (!b.width || !b.height) return null
    return { x: b.left + b.width / 2, y: b.top + b.height / 2 }
  `), { label: `缩放菜单项 ${label}`, timeout: 10000 })
  await realClick(win, r.x, r.y)
  await waitFor(() => hostDom(win)(`return !document.querySelector('.wb-zoom-menu .wb-zoom-item')`), {
    label: '缩放菜单关闭', timeout: 10000,
  })
}

async function waitZoom(win, k, timeout = 8000) {
  return await waitFor(async () => {
    const g = await boardGeo(win)
    return Math.abs(g.k - k) <= 0.02 ? g : null
  }, { label: `画布缩放到 ${Math.round(k * 100)}%`, timeout })
}

function aspectOf(w, h) {
  return h > 0 ? w / h : 0
}

/** computed 的 object-position 会归一化（top center → "50% 0%"）：只看纵向分量。 */
function isTopAligned(pos) {
  const parts = String(pos || '').trim().split(/\s+/)
  const y = parts[parts.length - 1] || ''
  return y === 'top' || y === '0%' || y === '0px' || y === '0'
}

function overlapFraction(box, area) {
  const x1 = Math.max(box.x, area.x)
  const y1 = Math.max(box.y, area.y)
  const x2 = Math.min(box.x + box.w, area.x + area.w)
  const y2 = Math.min(box.y + box.h, area.y + area.h)
  const iw = Math.max(0, x2 - x1)
  const ih = Math.max(0, y2 - y1)
  const areaNode = box.w * box.h
  return areaNode > 0 ? (iw * ih) / areaNode : 0
}

// —— 应用内导航（与 artifact_board_e2e 同一套 DOM 口径）——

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

async function closeBoard(win) {
  // 关闭不是本用例的被测行为（被测的是「重开读回来的文档」）。所以这里先真鼠标点，
  // 点不掉就退化成程序化 click —— 与 artifact_board_e2e 对导航的处理同一口径。
  // 点不掉时把 elementFromPoint 与窗口/顶栏尺寸打出来 —— 实测过的一种形态是
  // 「顶栏右侧动作组被挤出窗口」（长副标题时发生，关闭按钮落到 innerWidth 之外），
  // 那种情况下 elementFromPoint 会回 null。
  const probe = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('[data-board-close]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    const cx = r.left + r.width / 2
    const cy = r.top + r.height / 2
    const hit = document.elementFromPoint(cx, cy)
    const topbar = document.querySelector('.wb-topbar')
    const tb = topbar ? topbar.getBoundingClientRect() : null
    return {
      x: cx, y: cy,
      hitSelf: !!hit && !!hit.closest('[data-board-close]'),
      hitTag: hit ? hit.tagName : 'none',
      win: {
        innerW: window.innerWidth, innerH: window.innerHeight,
        clientW: document.documentElement.clientWidth,
        scrollW: document.documentElement.scrollWidth,
        scrollX: Math.round(window.scrollX),
      },
      topbar: tb ? { left: Math.round(tb.left), right: Math.round(tb.right), w: Math.round(tb.width) } : null,
    }
  `), { label: '关闭画板按钮', timeout: 20000 })
  info('关闭按钮', probe)

  await realClick(win, probe.x, probe.y)
  const closed = await waitSoft(() => hostDom(win)(`return !document.querySelector('[data-board="1"]')`), {
    label: 'Board 页面关闭', timeout: 6000,
  })
  if (!closed) {
    console.log('  · 真鼠标没关掉画布：退化成程序化 click（关闭动作不在断言范围内）')
    await hostDom(win)(`
      const el = document.querySelector('[data-board-close]')
      if (!el) return false
      el.click(); return true
    `)
    await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board="1"]')`), {
      label: 'Board 页面关闭（程序化）', timeout: 15000,
    })
  }
}

// —— 临时工作区 + 真实发布链路（seed_canvas 是 test-only 的 Go 助手）——

function seedTool() {
  const bin = path.join(makeTemp('hai-canvas-e2e-bin-'), 'seed_canvas')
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

async function main(win) {
  const seedBin = seedTool()
  const seeded = runSeed(seedBin, [ws], '种画布产物')
  console.log(`  · 工作区 ${ws}`)
  info('seeded', seeded)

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
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.session-item.active')`), {
    label: '活跃会话', timeout: 60000,
  })

  console.log('\n[1/6] 打开画布：两个节点的整页快照都加载出来')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const first = await waitBothSnapshots(win, '两个节点的快照图')
  check('画布渲染出两个 ArtifactNode', first.nodes.length === 2, JSON.stringify(first.nodes.map((n) => n.id)))
  check('节点 id 与 seed 一致（n-desktop / n-phone）',
    NODE_IDS.every((id) => first.nodes.some((n) => n.id === id)),
    JSON.stringify(first.nodes.map((n) => n.id)))
  check('节点钉住 seed 的那一版（不跟随最新）',
    first.nodes.every((n) => n.version > 0 && n.version === (n.id === 'n-desktop' ? seeded.desktop.version : seeded.phone.version)),
    JSON.stringify(first.nodes.map((n) => `${n.id}=v${n.version}`)))
  check('两个节点健康（没有 pruned/stale 误报）',
    first.nodes.every((n) => n.health === 'ok'), JSON.stringify(first.nodes.map((n) => n.health)))
  await shot(win, 'canvas-open')

  console.log('\n[2/6] 断言 1：naturalWidth/Height == 视口宽 × 整页高（× dpr），不是首屏')
  const dims = {}
  for (const id of NODE_IDS) {
    const n = first.nodes.find((x) => x.id === id)
    const e = EXPECT[id]
    const wantW = e.viewport.w * DPR
    const wantH = e.documentHeight * DPR
    dims[id] = {
      naturalWidth: n.img.naturalWidth,
      naturalHeight: n.img.naturalHeight,
      wantW,
      wantH,
      firstViewportHeight: e.viewport.h * DPR,
    }
    info(`${e.name} 快照像素`, `${n.img.naturalWidth}×${n.img.naturalHeight}（期望 ${wantW}×${wantH}）`)
    check(`${e.name}：快照宽 == viewport.w × dpr（${wantW}）`, n.img.naturalWidth === wantW, String(n.img.naturalWidth))
    check(`${e.name}：快照高 == documentHeight × dpr（${wantH}）`, n.img.naturalHeight === wantH, String(n.img.naturalHeight))
    check(`${e.name}：整页高 > 首屏高（${wantH} > ${e.viewport.h * DPR}）`,
      n.img.naturalHeight > e.viewport.h * DPR, `${n.img.naturalHeight} vs ${e.viewport.h * DPR}`)
    check(`${e.name}：没有被降级缩放（无 data-board-node-snapshot-scaled）`, n.scaled === false)
  }
  check('桌面与手机的整页高度差 > 1.15 倍（两个 fixture 确实不一样高）',
    Math.abs(dims['n-desktop'].wantH - dims['n-phone'].wantH) / Math.min(dims['n-desktop'].wantH, dims['n-phone'].wantH) > 0.15,
    `${dims['n-desktop'].wantH} vs ${dims['n-phone'].wantH}`)

  console.log('\n[3/6] 断言 2：解码快照做像素断言 —— 页面底部真的在像素里')
  const px = await decodeShotPixels(win)
  for (const id of NODE_IDS) {
    const e = EXPECT[id]
    const p = px[id]
    if (!p || p.error) {
      check(`${e.name}：快照可解码`, false, JSON.stringify(p))
      continue
    }
    info(`${e.name} 像素探针`, {
      解码尺寸: `${p.width}×${p.height}`,
      顶部色带行数: p.topRows,
      顶部首行色: p.topSample,
      底部色带行数: p.bottomRows,
      底部末行色: p.bottomSample,
      底部色带起始行: p.bottomBandStartRow,
      中间行色: p.middleSample,
    })
    check(`${e.name}：解码尺寸 == 快照像素尺寸`,
      p.width === dims[id].naturalWidth && p.height === dims[id].naturalHeight,
      `${p.width}×${p.height}`)
    check(`${e.name}：顶部标记色在第 3 行像素里`, Array.isArray(p.topSample) && Math.abs(p.topSample[0] - e.topColor[0]) <= 40
      && Math.abs(p.topSample[1] - e.topColor[1]) <= 40 && Math.abs(p.topSample[2] - e.topColor[2]) <= 40,
      JSON.stringify(p.topSample))
    check(`${e.name}：顶部色带行数 ≈ ${e.topStrip}（±2）`,
      Math.abs(p.topRows - e.topStrip * DPR) <= 2, `${p.topRows} 行`)
    // 底部标记是"截到了下半页"的唯一硬证据：它只存在于页面最后 ~24px。
    check(`${e.name}：底部标记色在最后一行像素里`, Array.isArray(p.bottomSample) && Math.abs(p.bottomSample[0] - e.bottomColor[0]) <= 40
      && Math.abs(p.bottomSample[1] - e.bottomColor[1]) <= 40 && Math.abs(p.bottomSample[2] - e.bottomColor[2]) <= 40,
      JSON.stringify(p.bottomSample))
    check(`${e.name}：底部色带行数 ≈ ${e.bottomStrip}（±2，比例没被拉伸）`,
      Math.abs(p.bottomRows - e.bottomStrip * DPR) <= 2, `${p.bottomRows} 行`)
    check(`${e.name}：底部色带位于首屏之下（起始行 > ${e.viewport.h * DPR}）`,
      p.bottomBandStartRow > e.viewport.h * DPR, `起始行 ${p.bottomBandStartRow}`)
    check(`${e.name}：页面中段是填充色（不是被拉长的首屏/尾屏）`,
      !p.middleNearTop && !p.middleNearBottom, JSON.stringify(p.middleSample))
  }
  await shot(win, 'canvas-fullpage')

  console.log('\n[4/6] 断言 3：contain 不是 cover、frame 保留各自整页比例、都不撑满画布')
  const geo1 = await boardGeo(win)
  const canvas0 = geo1.canvas
  info('画布可视区', `${Math.round(canvas0.w)}×${Math.round(canvas0.h)}`)
  info('画布缩放', `${Math.round(geo1.k * 100)}%（--wb-k=${geo1.k} / matrix=${geo1.kMatrix}）`)
  check('画布缩放变量与 transform 矩阵一致（缩放只走父级 transform）',
    Number.isFinite(geo1.kMatrix) && Math.abs(geo1.kMatrix - geo1.k) < 0.001, `${geo1.k} vs ${geo1.kMatrix}`)

  const frames = {}
  for (const id of NODE_IDS) {
    const e = EXPECT[id]
    const n = geo1.nodes.find((x) => x.id === id)
    frames[id] = n.worldFrame
    check(`${e.name}：img 计算样式 object-fit === contain（禁止 cover）`, n.img.objectFit === 'contain', n.img.objectFit)
    check(`${e.name}：没有内联 object-fit 覆盖（contain 来自 board.css）`, n.img.inlineObjectFit === '', n.img.inlineObjectFit)
    check(`${e.name}：object-position 纵向顶部对齐（${n.img.objectPosition}）`, isTopAligned(n.img.objectPosition), n.img.objectPosition)
    check(`${e.name}：img 盒子不溢出画面容器（不裁切）`,
      n.img.box.w <= n.shotBox.w + 0.5 && n.img.box.h <= n.shotBox.h + 0.5 && n.shotOverflowY <= 1,
      JSON.stringify({ img: n.img.box, shot: n.shotBox, overflowY: n.shotOverflowY }))
    check(`${e.name}：frame（世界坐标）与 seed 一致 ${e.frame.w}×${e.frame.h}`,
      Math.abs(n.worldFrame.w - e.frame.w) < 0.5 && Math.abs(n.worldFrame.h - e.frame.h) < 0.5 && Math.abs(n.worldFrame.x - e.frame.x) < 0.5,
      JSON.stringify(n.worldFrame))
    // frame 的宽高比 == 整页图的宽高比：这就是"frame 保留页面自己的比例"。
    const frameAspect = aspectOf(n.worldFrame.w, n.worldFrame.h)
    const imgAspect = aspectOf(n.img.naturalWidth, n.img.naturalHeight)
    check(`${e.name}：frame 宽高比 == 整页图宽高比（${imgAspect.toFixed(5)}）`,
      Math.abs(frameAspect - imgAspect) / imgAspect < 0.002,
      `frame=${frameAspect.toFixed(5)} img=${imgAspect.toFixed(5)}`)
    check(`${e.name}：节点屏幕尺寸 == frame × k（缩放不改 frame）`,
      Math.abs(n.box.w - n.worldFrame.w * geo1.k) < 1.5 && Math.abs(n.box.h - n.worldFrame.h * geo1.k) < 1.5,
      `${n.box.w.toFixed(1)}×${n.box.h.toFixed(1)} vs ${(n.worldFrame.w * geo1.k).toFixed(1)}×${(n.worldFrame.h * geo1.k).toFixed(1)}`)
    check(`${e.name}：frame 不等于画布尺寸（没有撑满画布）`,
      Math.abs(n.worldFrame.w - canvas0.w) > 1 && Math.abs(n.worldFrame.h - canvas0.h) > 1 && n.worldFrame.w < canvas0.w,
      JSON.stringify({ frame: n.worldFrame, canvas: { w: canvas0.w, h: canvas0.h } }))
  }
  const desktopAspect = aspectOf(frames['n-desktop'].w, frames['n-desktop'].h)
  const phoneAspect = aspectOf(frames['n-phone'].w, frames['n-phone'].h)
  check('两个 frame 的比例差异巨大（桌面≈0.343 / 手机≈0.078）',
    Math.abs(desktopAspect - phoneAspect) > 0.2, `${desktopAspect.toFixed(4)} vs ${phoneAspect.toFixed(4)}`)
  check('两个节点并排（同一 y，水平不重叠）',
    Math.abs(frames['n-desktop'].y - frames['n-phone'].y) < 0.5
      && frames['n-desktop'].x + frames['n-desktop'].w <= frames['n-phone'].x,
    JSON.stringify(frames))

  // 改窗口 = 画布可视区变化：frame 一格不动才叫"不随画布自动撑满"。
  const beforeResize = geo1.canvas
  win.setContentSize(1100, 780)
  await sleep(500)
  const shrunk = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.canvas && Math.abs(g.canvas.w - beforeResize.w) > 20 ? g : null
  }, { label: '画布可视区随窗口变小', timeout: 10000 })
  const resizedSame = NODE_IDS.every((id) => {
    const n = shrunk.nodes.find((x) => x.id === id)
    const f = frames[id]
    return n && Math.abs(n.worldFrame.w - f.w) < 0.5 && Math.abs(n.worldFrame.h - f.h) < 0.5
      && n.img && n.img.naturalWidth === dims[id].naturalWidth && n.img.naturalHeight === dims[id].naturalHeight
  })
  check(`窗口变小（画布 ${Math.round(beforeResize.w)} → ${Math.round(shrunk.canvas.w)}）后两个 frame 与两张快照都不变`,
    resizedSame, JSON.stringify(shrunk.nodes.map((n) => ({ id: n.id, f: n.worldFrame, nat: n.img && [n.img.naturalWidth, n.img.naturalHeight] }))))
  win.setContentSize(1440, 900)
  await sleep(500)
  await waitBothSnapshots(win, '窗口复原后快照仍在', 30000)

  console.log('\n[5/6] 断言 5（上）：微移一次 → 自动保存 → 按 board_get 的读序读回，schema 原样')
  // 此刻画布还是 seed 的视口（k=1，节点就在可视区里），所以版本胶囊点得到。
  // 选桌面节点按一次 →（+1px）：这是最小的"用户编辑"，会触发自动保存（不需要测试钩子）。
  const pill = await hostBox(win, '[data-board-node-id="n-desktop"] .board-node-ver')
  if (!pill) throw new Error('找不到 desktop 节点的版本胶囊')
  await realClick(win, pill.x, pill.y)
  await waitFor(async () => {
    const g = await boardGeo(win)
    return g.nodes.find((n) => n.id === 'n-desktop')?.selected ? g : null
  }, { label: '选中 desktop 节点', timeout: 8000 })
  await realKey(win, 'Right')
  const nudged = await waitFor(async () => {
    const g = await boardGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-desktop')
    return n && Math.abs(n.worldFrame.x - (EXPECT['n-desktop'].frame.x + 1)) < 0.5 ? g : null
  }, { label: '方向键微移 1px', timeout: 8000 })
  check('方向键把节点右移 1px（frame.x 120 → 121）',
    Math.abs(nudged.nodes.find((n) => n.id === 'n-desktop').worldFrame.x - (EXPECT['n-desktop'].frame.x + 1)) < 0.5,
    String(nudged.nodes.find((n) => n.id === 'n-desktop').worldFrame.x))

  const saved = await waitFor(async () => {
    const doc = await waitSoft(async () => runSeed(seedBin, ['read', ws, seeded.board.id], '读回 board.json'), { timeout: 15000, interval: 400 })
    return doc && doc.version > seeded.board.version ? doc : null
  }, { label: '自动保存出版本库新版本', timeout: 45000, interval: 500 })
  info('读回的 board.json', { version: saved.version, schema: saved.schema, sourceSchema: saved.sourceSchema })
  check(`保存确实产生了新版本（v${seeded.board.version} → v${saved.version}）`, saved.version > seeded.board.version)
  check(`读回的文档 schema === ${BOARD_SCHEMA}（没有降级成 1）`, saved.schema === BOARD_SCHEMA, String(saved.schema))
  check(`源码树的 board.json 也是 schema ${BOARD_SCHEMA}`, saved.sourceSchema === BOARD_SCHEMA, String(saved.sourceSchema))
  check('读回后仍是两个节点（没有丢节点）', Array.isArray(saved.nodes) && saved.nodes.length === 2,
    JSON.stringify((saved.nodes || []).map((n) => n.id)))
  for (const id of NODE_IDS) {
    const e = EXPECT[id]
    const n = (saved.nodes || []).find((x) => x.id === id)
    const vp = n?.artifact?.viewport
    check(`${e.name}：读回的 artifact.viewport 原样（${e.viewport.w}×${e.viewport.h} dpr1 responsive/full）`,
      !!vp && vp.w === e.viewport.w && vp.h === e.viewport.h && vp.dpr === DPR && vp.fit === 'responsive' && vp.capture === 'full',
      JSON.stringify(vp))
    check(`${e.name}：读回的 frame 宽高不变、x 就是微移后的值`,
      !!n && Math.abs(n.frame.w - e.frame.w) < 0.5 && Math.abs(n.frame.h - e.frame.h) < 0.5
        && Math.abs(n.frame.x - (id === 'n-desktop' ? e.frame.x + 1 : e.frame.x)) < 0.5,
      JSON.stringify(n?.frame))
    check(`${e.name}：读回的 artifact 引用仍是 seed 的那一版`,
      n?.artifact?.version === (id === 'n-desktop' ? seeded.desktop.version : seeded.phone.version),
      String(n?.artifact?.version))
  }

  console.log('\n[6/6] 断言 4：画布 50% / 100% / 200% 保住两张图与比例，节点不自动放大')
  const zoomRows = []
  // 先适配画布：fit 是唯一"由画布尺寸决定"的布局操作 —— 它只该改 viewport，不该改 frame。
  await pickZoom(win, '适配画布')
  const fit = await waitFor(async () => {
    const g = await boardGeo(win)
    if (!g.canvas) return null
    const all = g.nodes.map((n) => overlapFraction(n.box, g.canvas))
    return all.every((f) => f > 0.999) ? g : null
  }, { label: '适配画布后两个节点都完整可见', timeout: 12000 })
  const fitFrac = fit.nodes.map((n) => Number(overlapFraction(n.box, fit.canvas).toFixed(4)))
  info('适配画布', `k=${fit.k.toFixed(3)}（胶囊 ${fit.zoomText}），可见比例 ${JSON.stringify(fitFrac)}`)
  check(`适配画布后两个节点都完整落在可视区（${JSON.stringify(fitFrac)}）`, fitFrac.every((f) => f > 0.999), JSON.stringify(fitFrac))
  check('适配画布没有改 frame（只改 viewport）',
    NODE_IDS.every((id) => {
      const n = fit.nodes.find((x) => x.id === id)
      return Math.abs(n.worldFrame.w - frames[id].w) < 0.5 && Math.abs(n.worldFrame.h - frames[id].h) < 0.5
    }), JSON.stringify(fit.nodes.map((n) => n.worldFrame)))
  check('适配画布后两张图仍在（naturalWidth 不变）',
    NODE_IDS.every((id) => {
      const n = fit.nodes.find((x) => x.id === id)
      return n.img && n.img.naturalWidth === dims[id].naturalWidth && n.img.naturalHeight === dims[id].naturalHeight
    }))
  await shot(win, 'canvas-fit')

  for (const pct of ['50%', '100%', '200%']) {
    await pickZoom(win, pct)
    const k = parseInt(pct, 10) / 100
    const g = await waitZoom(win, k)
    const row = { pct, k: g.k, zoomText: g.zoomText, nodes: [] }
    let ok = true
    for (const id of NODE_IDS) {
      const n = g.nodes.find((x) => x.id === id)
      const sameImage = !!(n && n.img && n.img.complete
        && n.img.naturalWidth === dims[id].naturalWidth && n.img.naturalHeight === dims[id].naturalHeight)
      const sameFrame = !!(n && Math.abs(n.worldFrame.w - frames[id].w) < 0.5 && Math.abs(n.worldFrame.h - frames[id].h) < 0.5)
      const sameAspect = !!(n && Math.abs(aspectOf(n.worldFrame.w, n.worldFrame.h) - aspectOf(dims[id].naturalWidth, dims[id].naturalHeight)) < 0.002)
      // 屏幕坐标 = 世界坐标 × k：只有父级 transform 在缩放，节点自己没有重排。
      const scaled = !!(n && Math.abs(n.box.w - n.worldFrame.w * g.k) < 1.5 && Math.abs(n.box.h - n.worldFrame.h * g.k) < 1.5)
      const contain = !!(n && n.img && n.img.objectFit === 'contain')
      row.nodes.push({
        id,
        natural: n && n.img ? `${n.img.naturalWidth}×${n.img.naturalHeight}` : '',
        frame: n ? `${n.worldFrame.w}×${n.worldFrame.h}` : '',
        onScreen: n ? `${Math.round(n.box.w)}×${Math.round(n.box.h)}` : '',
        objectFit: n && n.img ? n.img.objectFit : '',
      })
      ok = ok && sameImage && sameFrame && sameAspect && scaled && contain
    }
    check(`画布 ${pct}：两张图都在、frame 与宽高比不变、屏幕尺寸 == frame × k、仍是 contain`, ok, JSON.stringify(row.nodes))
    zoomRows.push(row)
    await shot(win, `canvas-zoom-${parseInt(pct, 10)}`)
  }
  const at200 = await boardGeo(win)
  check('200% 时两个区域仍各自独立（不是合成一张被拉伸的大图）',
    at200.nodes.length === 2
      && aspectOf(at200.nodes[0].worldFrame.w, at200.nodes[0].worldFrame.h) > 0.3
      && aspectOf(at200.nodes[1].worldFrame.w, at200.nodes[1].worldFrame.h) < 0.1,
    JSON.stringify(at200.nodes.map((n) => aspectOf(n.worldFrame.w, n.worldFrame.h).toFixed(4))))

  console.log('\n[6/6] 断言 5（下）：关板 → 从产物卡片重开，viewport 没退回 frame 尺寸')
  // 重开的文档是**重新读**的（bridge 的 artifact_cmd_board_get）。如果 schema 2 的 viewport
  // 在读回时丢了，快照就会按 frame 宽（360 / 195）重新请求 —— naturalWidth 立刻变成 360 / 195，
  // 这是本段要抓的回归。
  await closeBoard(win)
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const reopened = await waitBothSnapshots(win, '重开后两个节点的快照图')
  check('重开后两个节点都在', reopened.nodes.length === 2, JSON.stringify(reopened.nodes.map((n) => n.id)))
  for (const id of NODE_IDS) {
    const e = EXPECT[id]
    const n = reopened.nodes.find((x) => x.id === id)
    check(`${e.name}：重开后快照仍是整页尺寸 ${e.viewport.w}×${e.documentHeight}（viewport 没退回 frame 尺寸）`,
      !!n && !!n.img && n.img.naturalWidth === e.viewport.w * DPR && n.img.naturalHeight === e.documentHeight * DPR,
      n && n.img ? `${n.img.naturalWidth}×${n.img.naturalHeight}` : 'no-image')
    check(`${e.name}：重开后 frame 与保存的一致（x=${id === 'n-desktop' ? e.frame.x + 1 : e.frame.x}）`,
      !!n && Math.abs(n.worldFrame.w - e.frame.w) < 0.5 && Math.abs(n.worldFrame.h - e.frame.h) < 0.5
        && Math.abs(n.worldFrame.x - (id === 'n-desktop' ? e.frame.x + 1 : e.frame.x)) < 0.5,
      JSON.stringify(n && n.worldFrame))
    check(`${e.name}：重开后仍是 contain`, !!(n && n.img && n.img.objectFit === 'contain'), n && n.img ? n.img.objectFit : '')
  }
  await shot(win, 'canvas-reopened')

  console.log('\n[7/7] P0-F2 变体组：建组 → 整理 → 改名 → 落盘 → 重开 → 解散 / 撤销')
  // 选择两个节点的**版本胶囊**（不是页面区）：点击卡头按钮只选中节点，不会进入 live。
  const vp1 = await hostBox(win, '[data-board-node-id="n-desktop"] .board-node-ver')
  if (!vp1) throw new Error('找不到 desktop 节点的版本胶囊')
  await realClick(win, vp1.x, vp1.y)
  await waitFor(async () => (await groupGeo(win)).selected.length === 1, {
    label: '选中 desktop 节点', timeout: 8000,
  })
  const vp2 = await hostBox(win, '[data-board-node-id="n-phone"] .board-node-ver')
  if (!vp2) throw new Error('找不到 phone 节点的版本胶囊')
  await realShiftClick(win, vp2.x, vp2.y)
  const picked = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.selected.length === 2 ? g : null
  }, { label: '⇧ 点选中两个产物节点', timeout: 8000 })
  check('两个产物节点都被选中，工具条出现「建组」',
    picked.createStyle && picked.createBreakpoint, JSON.stringify(picked))
  check('未分组时没有组框 / 组头 / 坐标胶囊',
    picked.heads.length === 0 && picked.outlines.length === 0
      && picked.chips.every((c) => !c.variant), JSON.stringify(picked))

  await clickEl(win, '[data-board-group-create="1"]', '建组（风格组）')
  const grouped = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.heads.length === 1 && g.outlines.length === 1
      && g.chips.filter((c) => c.variant).length === 2 ? g : null
  }, { label: '组框 + 组头 + 两个坐标胶囊', timeout: 10000 })
  const g0 = grouped.heads[0]
  const o0 = grouped.outlines[0]
  info('建组后的组头', g0)
  check('组头显示 2 个成员（与 members 一致）', g0.members === 2, String(g0.members))
  check('组头 axis=style，默认 title 为空（渲染层回落「风格组」）',
    g0.axis === 'style' && g0.title === '风格组', JSON.stringify({ axis: g0.axis, title: g0.title }))
  check('两个节点的坐标胶囊都在，且指向同一个组',
    grouped.chips.filter((c) => c.variant && c.group === g0.id).length === 2,
    JSON.stringify(grouped.chips))
  check('组框覆盖两个节点（不是只框住第一个）',
    o0.box && o0.box.w > 0 && o0.box.h > 0
      && o0.box.w >= Math.max(...grouped.chips.map((c) => c.worldFrame.w)) - 1,
    JSON.stringify(o0))
  await shot(win, 'canvas-group-created')

  // 整理：row、gap=24，保持每个成员自己的 frame 宽高（绝不动 viewport / 不重截）。
  const beforeArrange = new Map(grouped.chips.map((c) => [c.id, { ...c.worldFrame }]))
  await clickEl(win, '.board-group-head [data-board-group-arrange="1"]', '组头「整理」')
  const arranged = await waitFor(async () => {
    const g = await groupGeo(win)
    const ws = g.chips.filter((c) => c.variant).map((c) => c.worldFrame)
    if (ws.length !== 2) return null
    const byX = [...ws].sort((a, b) => a.x - b.x)
    return Math.abs((byX[1].x - (byX[0].x + byX[0].w)) - 24) < 1.5 ? g : null
  }, { label: '整理后水平间距 = 24', timeout: 10000 })
  const byX = [...arranged.chips].filter((c) => c.variant).sort((a, b) => a.worldFrame.x - b.worldFrame.x)
  info('整理后的世界坐标', byX.map((c) => ({ id: c.id, ...c.worldFrame })))
  check('整理后同一 y、水平间距 24、宽高不变',
    Math.abs(byX[0].worldFrame.y - byX[1].worldFrame.y) < 0.5
      && Math.abs(byX[0].worldFrame.w - beforeArrange.get(byX[0].id).w) < 0.5
      && Math.abs(byX[1].worldFrame.h - beforeArrange.get(byX[1].id).h) < 0.5,
    JSON.stringify(byX.map((c) => c.worldFrame)))
  await shot(win, 'canvas-group-arranged')

  // 改名：双击组名 → 输入 → Enter。标题只存一份在 group 上，节点不重复存。
  const headTitle = await hostBox(win, '.board-group-head .board-group-title')
  if (!headTitle) throw new Error('找不到组名')
  await realDoubleClick(win, headTitle.x, headTitle.y)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-group-name-input]')`), {
    label: '双击组名后出现输入框', timeout: 5000,
  })
  // 真键盘逐字符输入在宿主繁忙时会丢字符（本机实测丢了 "iants"）。改用 Chromium 的
  // insertText（仍进入真实输入框 + 触发 React onChange），并在 Enter 前钉住输入值。
  await hostDom(win)(`document.querySelector('[data-board-group-name-input]')?.select(); return true`)
  await win.webContents.insertText('Hero variants')
  await waitFor(() => hostDom(win)(`return document.querySelector('[data-board-group-name-input]')?.value === 'Hero variants'`), {
    label: '组名输入框收到完整文本', timeout: 5000,
  })
  await realKey(win, 'Return')
  const renamed = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.heads[0]?.title === 'Hero variants' ? g : null
  }, { label: '组名提交后显示 Hero variants', timeout: 8000 })
  check('组名改名成功且没有解散/丢成员', renamed.heads[0].members === 2, JSON.stringify(renamed.heads[0]))

  // 落盘：等自动保存出版本库新版本，再按 board_get 的读序读回 groups / variant。
  const groupSaved = await waitFor(async () => {
    const doc = await waitSoft(async () => runSeed(seedBin, ['read', ws, seeded.board.id], '读回 board.json'), { timeout: 15000, interval: 400 })
    return doc && Array.isArray(doc.groups) && doc.groups.length === 1
      && doc.groups[0].title === 'Hero variants' && doc.groups[0].members.length === 2 ? doc : null
  }, { label: '变体组落盘并可读回', timeout: 45000, interval: 500 })
  info('读回的 groups', groupSaved.groups)
  check(`board.json schema 仍是 ${BOARD_SCHEMA}`, groupSaved.schema === BOARD_SCHEMA, String(groupSaved.schema))
  check('读回的组 axis=style、两个 members',
    groupSaved.groups[0].axis === 'style' && groupSaved.groups[0].members.length === 2,
    JSON.stringify(groupSaved.groups[0]))
  check('两个节点的 variant.groupId 与组一致、style 非空',
    groupSaved.nodes.filter((n) => n.variant && n.variant.groupId === groupSaved.groups[0].id && n.variant.style).length === 2,
    JSON.stringify(groupSaved.nodes.map((n) => ({ id: n.id, variant: n.variant }))))
  await shot(win, 'canvas-group-saved')

  // 关板重开：组头/组框/胶囊必须从 bridge 读回的文档重建（内存态无法冒充）。
  await closeBoard(win)
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  await waitBothSnapshots(win, '重开后两个节点的快照图')
  const regroups = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.heads.length === 1 && g.heads[0].title === 'Hero variants' && g.chips.filter((c) => c.variant).length === 2 ? g : null
  }, { label: '重开后变体组仍在', timeout: 15000 })
  check('重开后组头 / 组框 / 两个坐标胶囊都在（组随板持久化）',
    regroups.heads.length === 1 && regroups.outlines.length === 1
      && regroups.chips.filter((c) => c.variant).length === 2,
    JSON.stringify({ heads: regroups.heads, outlines: regroups.outlines.length, chips: regroups.chips.map((c) => c.variant) }))
  await shot(win, 'canvas-group-reopened')

  // 解散 → 组框/组头/胶囊同时消失；Cmd+Z 一起回来。
  await clickEl(win, '.board-group-head [data-board-group-dissolve="1"]', '组头「解散」')
  const dissolved = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.heads.length === 0 && g.outlines.length === 0 && g.chips.every((c) => !c.variant) ? g : null
  }, { label: '解散后组与坐标胶囊都消失', timeout: 8000 })
  check('解散只删组，不删节点', dissolved.chips.length === 2, JSON.stringify(dissolved.chips.map((c) => c.id)))
  await hostDom(win)(`document.querySelector('[data-board-canvas]')?.focus(); return true`)
  await realCombo(win, 'z', ['meta'])
  const undone = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.heads.length === 1 && g.chips.filter((c) => c.variant).length === 2 ? g : null
  }, { label: 'Cmd+Z 撤销解散，组与胶囊一起回来', timeout: 8000 })
  check('撤销解散后组名仍是 Hero variants、成员仍是 2',
    undone.heads[0].title === 'Hero variants' && undone.heads[0].members === 2,
    JSON.stringify(undone.heads[0]))
  await shot(win, 'canvas-group-undone')

  console.log('\n[8/8] P2-A 对比模式：进对比 → chip / 基准 / 淘汰 → 撤销 → Esc 恢复视口')
  // 对比的"非成员降 30%"必须对着一个**真实非成员**断言：先加一张卡片。
  await clickEl(win, '.wb-topbar [aria-label="新增卡片"]', '新增卡片')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.wb-el')`), {
    label: '非成员卡片出现', timeout: 8000,
  })
  // 进对比前先缩到 50%：退出后的"恢复视口"断言才有区分度（对比墙恒为 100%）。
  await pickZoom(win, '50%')
  const beforeCompare = await waitFor(async () => {
    const g = await compareGeo(win)
    return Math.abs(g.k - 0.5) <= 0.02 ? g : null
  }, { label: '画布 50%（进对比前的视口）', timeout: 8000 })
  info('进对比前的视口', { k: beforeCompare.k, tx: beforeCompare.tx, ty: beforeCompare.ty })

  await clickEl(win, '.board-group-head .board-group-title', '组头（选中整组）')
  await waitFor(async () => (await groupGeo(win)).selected.length === 2, {
    label: '点组头选中整组', timeout: 8000,
  })
  const enterBtn = await hostDom(win)(`return !!document.querySelector('.board-selbar [data-board-compare-enter]')`)
  check('选中变体组后工具条出现「对比」', enterBtn === true)
  await clickEl(win, '.board-selbar [data-board-compare-enter]', '工具条「对比」')

  const compared = await waitFor(async () => {
    const g = await compareGeo(win)
    // P2-5 起进入对比有一次 180ms 的视口过渡：`--wb-k` 立刻是 1，而**矩阵**要到动画
    // 结束才等于 1。等两者对上，才是"对比墙真的统一到 100%"（下面那条断言说的就是它）。
    return g.active && g.bar && g.bar.w > 0 && Math.abs(g.k - 1) <= 0.02 && Math.abs(g.kMatrix - 1) <= 0.02 ? g : null
  }, { label: '进入对比（active + 对比条 + k=1，视口过渡落定）', timeout: 12000 })
  check('画布根标 data-board-compare-active=1，对比条可见',
    compared.active && compared.bar.w > 0 && compared.bar.h > 0, JSON.stringify(compared.bar))
  check('对比条贴在画布顶部（不挡组头/节点区域的下半屏）',
    compared.bar.y - compared.canvas.y >= 0 && compared.bar.bottom < compared.canvas.y + 120,
    JSON.stringify({ bar: compared.bar, canvas: compared.canvas }))
  check('对比墙统一到 k=1（对比前是 50%）',
    Math.abs(compared.k - 1) <= 0.02 && Math.abs(compared.kMatrix - compared.k) <= 0.02,
    `${compared.k} / ${beforeCompare.k}`)
  const memberNodes = compared.nodes.filter((n) => n.member === '1')
  check('两个组内成员都标了 data-board-compare-member=1、不透明度 1',
    memberNodes.length === 2 && memberNodes.every((n) => Math.abs(n.opacity - 1) < 0.02),
    JSON.stringify(memberNodes))
  // 降透明带 120ms 过渡：等它落定再读（读第一帧只会读到 1）。
  const dimmed = await waitFor(async () => {
    const g = await compareGeo(win)
    return g.cardOpacity !== null && Math.abs(g.cardOpacity - 0.3) < 0.06 ? g : null
  }, { label: '非成员卡片降到 30%', timeout: 4000 })
  check('非成员卡片降到 ~30%（不隐身、保留空间感）',
    Math.abs(dimmed.cardOpacity - 0.3) < 0.06, String(dimmed.cardOpacity))
  check('对比条有 2 个成员 chip，顺序 = 组的规范顺序（desktop → phone），文案非空',
    compared.chips.length === 2
      && compared.chips[0].id === 'n-desktop' && compared.chips[1].id === 'n-phone'
      && compared.chips.every((c) => c.text.length > 0),
    JSON.stringify(compared.chips.map((c) => ({ id: c.id, text: c.text }))))
  check('当前基准 chip 带「基准」标记（aria-current，组内唯一）',
    compared.chips.filter((c) => c.current && c.base).length === 1
      && compared.chips.find((c) => c.current)?.baseMark.length > 0,
    JSON.stringify(compared.chips.map((c) => ({ id: c.id, current: c.current, mark: c.baseMark }))))

  // hover chip → 对应节点高亮（data-board-compare-hover），离开即消失。
  // 现查 chip 的实时矩形（进对比后画布/工具条可能变过，快照里的坐标不能当锚点）。
  const chipProbe = await waitFor(() => hostDom(win)(`
    const all = [...document.querySelectorAll('.board-compare-bar .board-compare-chip[data-board-compare-member="n-phone"]')]
    const el = all[0]
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return {
      x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2),
      bars: document.querySelectorAll('[data-board-compare-bar]').length,
      canvases: document.querySelectorAll('[data-board-canvas]').length,
      chips: all.length,
    }
  `), { label: '实时 chip 矩形', timeout: 8000 })
  info('chip 探针', chipProbe)
  // 真鼠标移动：先移到条外再进来，浏览器才会派发 mouseover/mouseenter（边界事件）。
  win.webContents.sendInputEvent({ type: 'mouseMove', x: chipProbe.x, y: chipProbe.y + 120 })
  await sleep(80)
  win.webContents.sendInputEvent({ type: 'mouseMove', x: chipProbe.x, y: chipProbe.y })
  await sleep(80)
  const hitProbe = await hostDom(win)(`
    const el = document.elementFromPoint(${chipProbe.x}, ${chipProbe.y})
    return {
      tag: el ? el.tagName : '',
      cls: el ? String(el.className || '').slice(0, 80) : '',
      chip: !!(el && el.closest && el.closest('.board-compare-chip[data-board-compare-member="n-phone"]')),
      chipHover: !!document.querySelector('.board-compare-chip[data-board-compare-member="n-phone"].is-hover'),
    }
  `)
  info('hover 探针', hitProbe)
  const phoneChip = { box: { x: chipProbe.x, y: chipProbe.y } }
  const hovered = await waitFor(async () => {
    const g = await compareGeo(win)
    const n = g.nodes.find((x) => x.id === 'n-phone')
    return n && n.hover === '1' ? g : null
  }, { label: 'hover chip → 节点高亮', timeout: 8000 })
  check('hover 命中 chip 元素（elementFromPoint）', hitProbe.chip === true, JSON.stringify(hitProbe))
  check('hover 成员 chip 高亮对应节点（且只高亮它）',
    hovered.nodes.filter((n) => n.hover === '1').length === 1
      && hovered.nodes.find((n) => n.id === 'n-phone').hover === '1',
    JSON.stringify(hovered.nodes.map((n) => ({ id: n.id, hover: n.hover }))))

  await realClick(win, phoneChip.box.x, phoneChip.box.y)
  const chipSelected = await waitFor(async () => {
    const g = await compareGeo(win)
    const sel = g.nodes.filter((n) => n.selected).map((n) => n.id)
    return sel.length === 1 && sel[0] === 'n-phone' ? g : null
  }, { label: '点 chip 选中该节点', timeout: 8000 })
  check('点成员 chip 选中该节点；chip 的 aria-pressed 只对它为 true',
    chipSelected.chips.find((c) => c.id === 'n-phone').pressed
      && !chipSelected.chips.find((c) => c.id === 'n-desktop').pressed,
    JSON.stringify(chipSelected.chips.map((c) => ({ id: c.id, pressed: c.pressed }))))

  // 设为基准：写回 groups[0].base（bridge → 真版本库），并转移「基准」标记。
  await clickEl(win, '[data-board-compare-base]', '「设为基准」')
  const baseSaved = await waitFor(async () => {
    const doc = await waitSoft(async () => runSeed(seedBin, ['read', ws, seeded.board.id], '读回 board.json'), { timeout: 15000, interval: 400 })
    const base = doc && doc.groups && doc.groups[0] && doc.groups[0].base
    return base && base.artifactId === seeded.phone.id && base.version === seeded.phone.version ? doc : null
  }, { label: 'groups[0].base 写回 phone 的产物版本', timeout: 45000, interval: 500 })
  info('读回的 base', baseSaved.groups[0].base)
  check('设基准写回 board.json（artifactId + version 指向 phone）',
    baseSaved.groups[0].base.artifactId === seeded.phone.id
      && baseSaved.groups[0].base.version === seeded.phone.version,
    JSON.stringify(baseSaved.groups[0].base))
  const baseMoved = await waitFor(async () => {
    const g = await compareGeo(win)
    const chip = g.chips.find((c) => c.id === 'n-phone')
    return chip && chip.current ? g : null
  }, { label: '「基准」标记转移到 phone', timeout: 8000 })
  check('「基准」标记从 desktop 转移到 phone',
    !baseMoved.chips.find((c) => c.id === 'n-desktop').current
      && baseMoved.chips.find((c) => c.id === 'n-phone').current,
    JSON.stringify(baseMoved.chips.map((c) => ({ id: c.id, current: c.current }))))

  // 淘汰：删节点、产物留档、组 prune；撤销一起回来。
  // 产物版本库在 <ws>/.artifacts/<artifactId>/v<N>/manifest.json（与 readBack 同一口径）。
  const artifactDir = path.join(ws, '.artifacts', seeded.phone.id)
  const artifactBefore = fs.existsSync(path.join(artifactDir, `v${seeded.phone.version}`, 'manifest.json'))
  await clickEl(win, '[data-board-compare-eliminate]', '「淘汰」')
  const eliminated = await waitFor(async () => {
    const g = await compareGeo(win)
    const rest = g.nodes.map((n) => n.id)
    return g.active && rest.length === 1 && rest[0] === 'n-desktop' ? g : null
  }, { label: '淘汰后只剩 desktop 节点（对比仍在）', timeout: 10000 })
  check('淘汰只删节点：画布剩 1 个成员，对比条还在',
    eliminated.active && eliminated.nodes.length === 1 && eliminated.chips.length === 1,
    JSON.stringify({ nodes: eliminated.nodes.map((n) => n.id), chips: eliminated.chips.map((c) => c.id) }))
  const afterEliminate = await waitFor(async () => {
    const doc = await waitSoft(async () => runSeed(seedBin, ['read', ws, seeded.board.id], '读回 board.json'), { timeout: 15000, interval: 400 })
    // 注意：板上还有一张对比用的非成员卡片，所以数的是 artifact 节点（不是 nodes 总数）。
    const arts = (doc && Array.isArray(doc.nodes) ? doc.nodes : []).filter((n) => n.kind === 'artifact')
    return doc && arts.length === 1 && arts[0].id === 'n-desktop'
      && doc.groups && doc.groups[0] && doc.groups[0].members.length === 1
      && doc.groups[0].members[0] === 'n-desktop' ? doc : null
  }, { label: '淘汰后 board.json 只剩 1 个 artifact / 1 个成员', timeout: 45000, interval: 500 })
  info('淘汰后读回的 board', { nodes: afterEliminate.nodes.map((n) => n.id), members: afterEliminate.groups[0].members })
  const artifactsLeft = afterEliminate.nodes.filter((n) => n.kind === 'artifact')
  check('淘汰后 board.json：artifact 节点 1 个、组 members 1 个（不是整个组被删）',
    artifactsLeft.length === 1 && artifactsLeft[0].id === 'n-desktop'
      && afterEliminate.groups[0].members.length === 1,
    JSON.stringify({ nodes: afterEliminate.nodes.map((n) => n.id), members: afterEliminate.groups[0].members }))
  check('淘汰不删产物：版本库里的 v' + seeded.phone.version + ' manifest 仍在',
    artifactBefore && fs.existsSync(path.join(artifactDir, `v${seeded.phone.version}`, 'manifest.json')),
    artifactDir)
  await shot(win, 'canvas-compare-eliminated')

  await hostDom(win)(`document.querySelector('[data-board-canvas]')?.focus(); return true`)
  await realCombo(win, 'z', ['meta'])
  const restored = await waitFor(async () => {
    const g = await compareGeo(win)
    return g.active && g.nodes.length === 2 && g.chips.length === 2 ? g : null
  }, { label: 'Cmd+Z 撤销淘汰（节点与成员一起回来）', timeout: 10000 })
  check('撤销淘汰：节点与 chips 都回到 2 个，对比仍在',
    restored.nodes.length === 2 && restored.chips.length === 2,
    JSON.stringify(restored.chips.map((c) => c.id)))

  // Esc：退出对比并**原样恢复**进入前的视口（50% + 相同的平移）。
  await realKey(win, 'Escape')
  const exited = await waitFor(async () => {
    const g = await compareGeo(win)
    return !g.active && !g.bar ? g : null
  }, { label: 'Esc 退出对比（条消失、active 清掉）', timeout: 8000 })
  check('Esc 退出对比：对比条消失、data-board-compare-active 清掉', !exited.active && exited.bar === null)
  check('Esc 退出后视口原样恢复（k=0.5，平移与进入前一致）',
    Math.abs(exited.k - beforeCompare.k) <= 0.02
      && Math.abs(exited.tx - beforeCompare.tx) <= 1.5
      && Math.abs(exited.ty - beforeCompare.ty) <= 1.5,
    JSON.stringify({ before: { k: beforeCompare.k, tx: beforeCompare.tx, ty: beforeCompare.ty }, after: { k: exited.k, tx: exited.tx, ty: exited.ty } }))
  await shot(win, 'canvas-compare-exit')

  console.log('\n[9/9] P2-B 矩阵：风格组 → 4 列 × 2 行矩阵 → 整理 → 落盘 → 撤销 → 重开')
  // 对比已退出、视口回到 50%；此时板上是一个 2 成员的风格组 + 一张非成员卡片。
  await clickEl(win, '.board-group-head .board-group-title', '组头（选中整组）')
  const beforeMatrix = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.selected.length === 2 && g.heads[0]?.axis === 'style' ? g : null
  }, { label: '选中 2 成员的风格组', timeout: 8000 })
  check('展开前：组头 axis=style、2 个成员、没有网格标签',
    beforeMatrix.heads[0].axis === 'style' && beforeMatrix.heads[0].members === 2 && beforeMatrix.heads[0].grid === '',
    JSON.stringify(beforeMatrix.heads[0]))
  const toolbarMatrixBtn = await hostDom(win)(`return !!document.querySelector('.board-selbar [data-board-group-expand-matrix]')`)
  const toolbarRowToggle = await hostDom(win)(`return !!document.querySelector('.board-selbar [data-board-group-mode]')`)
  check('选中风格组：工具条出现「矩阵」，横排/纵排也还在（F2 行为不变）',
    toolbarMatrixBtn === true && toolbarRowToggle === true,
    JSON.stringify({ matrixBtn: toolbarMatrixBtn, rowToggle: toolbarRowToggle }))
  await shot(win, 'canvas-matrix-before')

  const kBeforeMatrix = beforeMatrix.k
  await clickEl(win, '.board-selbar [data-board-group-expand-matrix]', '工具条「矩阵」')
  // 展开 = 2 行 × 4 列 = 8 个 artifact 节点；新列在旧视口之外，store 会顺手 fit 一次。
  const expanded = await waitFor(async () => {
    const g = await groupGeo(win)
    const arts = g.chips.filter((c) => c.variant)
    return g.heads.length === 1 && g.heads[0].axis === 'matrix' && arts.length === 8 ? g : null
  }, { label: '展开成矩阵（8 个 artifact + axis=matrix）', timeout: 60000 })
  const expandedArts = expanded.chips.filter((c) => c.variant)
  info('展开后的组头', expanded.heads[0])
  check('展开后：组头 data-board-group-axis=matrix、mode=matrix',
    expanded.heads[0].axis === 'matrix' && expanded.heads[0].mode === 'matrix',
    JSON.stringify({ axis: expanded.heads[0].axis, mode: expanded.heads[0].mode }))
  check('展开后：8 个成员、组头网格文案 = 4x2（data-board-group-grid）',
    expanded.heads[0].members === 8 && expanded.heads[0].grid === '4x2',
    JSON.stringify({ members: expanded.heads[0].members, grid: expanded.heads[0].grid }))
  check('展开后：8 个节点的坐标胶囊都是「风格 @ 断点」（双坐标）',
    expandedArts.every((c) => /@\d+/.test(c.variant)) && expandedArts.every((c) => c.variant.includes(' · ')),
    JSON.stringify(expandedArts.map((c) => c.variant)))
  check('展开后：画布 k 变小（整面矩阵进视口，不是把节点建在右边看不见）',
    Number.isFinite(expanded.k) && expanded.k < kBeforeMatrix - 0.02,
    JSON.stringify({ before: kBeforeMatrix, after: expanded.k }))
  const outsideCanvas = expandedArts.filter((c) => !c.box
    || c.box.x < expanded.canvas.x - 2 || c.box.y < expanded.canvas.y - 2
    || c.box.right > expanded.canvas.right + 2 || c.box.bottom > expanded.canvas.bottom + 2)
  check('展开后：8 个节点都落在画布可视区内（fit 生效）',
    outsideCanvas.length === 0,
    JSON.stringify({ canvas: expanded.canvas, outside: outsideCanvas.map((c) => ({ id: c.id, box: c.box })) }))
  const stillRowToggle = await hostDom(win)(`return !!document.querySelector('.board-selbar [data-board-group-mode]')`)
  const stillMatrixBtn = await hostDom(win)(`return !!document.querySelector('.board-selbar [data-board-group-expand-matrix]')`)
  check('矩阵组：工具条不再显示横排/纵排与「矩阵」（不能改 row/column、不能再展开）',
    stillRowToggle === false && stillMatrixBtn === false,
    JSON.stringify({ rowToggle: stillRowToggle, matrixBtn: stillMatrixBtn }))
  await shot(win, 'canvas-matrix-expanded')

  // 8 张快照落定后再整理：applyInitialSnapshotAspect 会把"仍是自动首帧"的卡片按整页比例
  // 调高，图没落定就整理，读到的行高会变（几何断言就变成和快照赛跑）。
  const settled = await waitSoft(async () => {
    const g = await groupGeo(win)
    const arts = g.chips.filter((c) => c.variant)
    return arts.length === 8 && arts.every((c) => c.snapshot === 'ok') ? g : null
  }, { label: '8 个矩阵格子的快照都就绪', timeout: 60000, interval: 400 })
  info('矩阵快照就绪', settled ? '8/8' : '部分（继续断言几何）')
  await clickEl(win, '.board-selbar [data-board-group-arrange="1"]', '工具条「整理」')
  const arrangedMatrix = await waitFor(async () => {
    const g = await groupGeo(win)
    const arts = g.chips.filter((c) => c.variant)
    if (arts.length !== 8) return null
    const xs = [...new Set(arts.map((c) => Math.round(c.worldFrame.x)))].sort((a, b) => a - b)
    const ys = [...new Set(arts.map((c) => Math.round(c.worldFrame.y)))].sort((a, b) => a - b)
    return xs.length === 4 && ys.length === 2 ? g : null
  }, { label: '整理后 4 个不同 x / 2 个不同 y', timeout: 12000 })
  const gridArts = arrangedMatrix.chips.filter((c) => c.variant)
  const xs = [...new Set(gridArts.map((c) => Math.round(c.worldFrame.x)))].sort((a, b) => a - b)
  const ys = [...new Set(gridArts.map((c) => Math.round(c.worldFrame.y)))].sort((a, b) => a - b)
  // 列宽 = 该列成员的最大 w；行高 = 该行成员的最大 h（与 lib/variantMatrix 同一口径）。
  const colW = xs.map((x) => Math.max(...gridArts.filter((c) => Math.round(c.worldFrame.x) === x).map((c) => c.worldFrame.w)))
  const rowH = ys.map((y) => Math.max(...gridArts.filter((c) => Math.round(c.worldFrame.y) === y).map((c) => c.worldFrame.h)))
  const colGaps = xs.slice(1).map((x, i) => Math.round(x - (xs[i] + colW[i])))
  const rowGaps = ys.slice(1).map((y, i) => Math.round(y - (ys[i] + rowH[i])))
  info('矩阵几何', { xs, ys, colW: colW.map(Math.round), rowH: rowH.map(Math.round), colGaps, rowGaps })
  check('整理后：4 列 × 2 行（4 个不同 x、2 个不同 y）', xs.length === 4 && ys.length === 2, JSON.stringify({ xs, ys }))
  check('整理后：列间距 = 24、行间距 = 24', colGaps.every((g) => g === 24) && rowGaps.every((g) => g === 24),
    JSON.stringify({ colGaps, rowGaps }))
  check('整理后：同一列 4 个成员 x 相同（两行对齐）',
    xs.every((x) => gridArts.filter((c) => Math.round(c.worldFrame.x) === x).length === 2),
    JSON.stringify(xs.map((x) => gridArts.filter((c) => Math.round(c.worldFrame.x) === x).length)))
  check('整理后：同一行 2 个成员 y 相同、每行 4 格',
    ys.every((y) => gridArts.filter((c) => Math.round(c.worldFrame.y) === y).length === 4),
    JSON.stringify(ys.map((y) => gridArts.filter((c) => Math.round(c.worldFrame.y) === y).length)))
  await shot(win, 'canvas-matrix-arranged')

  // 落盘：groups[0].axis=matrix + 8 members + 每格双坐标（Go 的 ValidateBoardDoc 真跑过）。
  const matrixSaved = await waitFor(async () => {
    const doc = await waitSoft(async () => runSeed(seedBin, ['read', ws, seeded.board.id], '读回 board.json'), { timeout: 15000, interval: 400 })
    const g = doc && doc.groups && doc.groups[0]
    if (!g || g.axis !== 'matrix' || !Array.isArray(g.members) || g.members.length !== 8) return null
    const arts = (doc.nodes || []).filter((n) => n.kind === 'artifact')
    const ok = arts.length === 8 && arts.every((n) => n.variant && String(n.variant.style || '').trim() && n.variant.breakpoint > 0)
    return ok ? doc : null
  }, { label: 'board.json 落盘为 matrix / 8 members / 双坐标', timeout: 45000, interval: 500 })
  const savedGroup = matrixSaved.groups[0]
  const savedArts = matrixSaved.nodes.filter((n) => n.kind === 'artifact')
  info('落盘的矩阵组', { axis: savedGroup.axis, layout: savedGroup.layout, members: savedGroup.members.length })
  check('board.json：groups[0].axis=matrix、layout.mode=matrix、gap=24',
    savedGroup.axis === 'matrix' && savedGroup.layout.mode === 'matrix' && savedGroup.layout.gap === 24,
    JSON.stringify({ axis: savedGroup.axis, layout: savedGroup.layout }))
  check('board.json：8 个成员、每个 variant 的 style 与 breakpoint 都非空',
    savedGroup.members.length === 8
      && savedArts.every((n) => n.variant && String(n.variant.style || '').trim() !== '' && Number.isInteger(n.variant.breakpoint) && n.variant.breakpoint > 0),
    JSON.stringify(savedArts.map((n) => n.variant)))
  check('board.json：4 个断点列（390/744/1280/1440）',
    JSON.stringify([...new Set(savedArts.map((n) => n.variant.breakpoint))].sort((a, b) => a - b)) === JSON.stringify([390, 744, 1280, 1440]),
    JSON.stringify([...new Set(savedArts.map((n) => n.variant.breakpoint))]))
  const byStyle = new Map()
  for (const n of savedArts) {
    const key = n.variant.style
    if (!byStyle.has(key)) byStyle.set(key, new Set())
    byStyle.get(key).add(n.artifact.artifactId)
  }
  check('board.json：每一行复用同一份产物（2 行 × 每行 1 个 artifactId）',
    byStyle.size === 2 && [...byStyle.values()].every((v) => v.size === 1),
    JSON.stringify([...byStyle.entries()].map(([k, v]) => [k, [...v]])))

  // 撤销：回到 2 个节点的风格组（整理若是空操作，一条 Cmd+Z 就够；多按几次兜住"整理
  // 真的动过坐标"的情况，最多 3 次）。
  let matrixUndone = null
  let undoPresses = 0
  for (let i = 0; i < 3 && !matrixUndone; i++) {
    undoPresses += 1
    await hostDom(win)(`document.querySelector('[data-board-canvas]')?.focus(); return true`)
    await realCombo(win, 'z', ['meta'])
    matrixUndone = await waitSoft(async () => {
      const g = await groupGeo(win)
      const arts = g.chips.filter((c) => c.variant)
      return g.heads.length === 1 && g.heads[0].axis === 'style' && arts.length === 2 ? g : null
    }, { timeout: 6000 })
  }
  info('撤销次数', undoPresses)
  check('Cmd+Z 撤销展开：group.axis 回到 style、members=2、板上 2 个节点',
    !!matrixUndone,
    matrixUndone ? JSON.stringify(matrixUndone.heads[0]) : '3 次撤销后仍不是 2 成员的风格组')
  if (matrixUndone) {
    check('撤销后组头网格标签消失（不再是 4x2）', matrixUndone.heads[0].grid === '', JSON.stringify(matrixUndone.heads[0]))
    await shot(win, 'canvas-matrix-undone')
  }

  // 再展开一次（不是一次性动作），然后关板重开：矩阵必须从 board.json 活着回来。
  await clickEl(win, '.board-group-head .board-group-title', '组头（选中整组）')
  await waitFor(async () => (await groupGeo(win)).selected.length === 2, { label: '撤销后重新选中整组', timeout: 8000 })
  await clickEl(win, '.board-selbar [data-board-group-expand-matrix]', '工具条「矩阵」（第二次）')
  await waitFor(async () => {
    const g = await groupGeo(win)
    return g.heads[0]?.axis === 'matrix' && g.chips.filter((c) => c.variant).length === 8 ? g : null
  }, { label: '第二次展开仍得到 8 个格子', timeout: 30000 })
  await closeBoard(win)
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const reopenedMatrix = await waitFor(async () => {
    const g = await groupGeo(win)
    return g.heads.length === 1 && g.heads[0].axis === 'matrix' && g.chips.filter((c) => c.variant).length === 8 ? g : null
  }, { label: '重开后矩阵组还在（8 个格子）', timeout: 30000 })
  check('关板重开：矩阵组仍在（axis=matrix、8 个成员、网格 4x2）',
    reopenedMatrix.heads[0].axis === 'matrix' && reopenedMatrix.heads[0].members === 8 && reopenedMatrix.heads[0].grid === '4x2',
    JSON.stringify(reopenedMatrix.heads[0]))
  await shot(win, 'canvas-matrix-reopened')

  console.log('\n—— 关键数字 ——')
  info('fixture（期望 = 实测）', {
    desktop: { viewport: '1440×900', document: `${dims['n-desktop'].naturalHeight}px`, frame: '360×1050' },
    phone: { viewport: '390×844', document: `${dims['n-phone'].naturalHeight}px`, frame: '195×2500' },
  })
  info('画布缩放', zoomRows.map((r) => `${r.pct}（胶囊 ${r.zoomText}）→k=${r.k.toFixed(2)}，${r.nodes.map((n) => `${n.id}:${n.onScreen}`).join(' / ')}`))
  info('像素证据', {
    desktop: `顶部色带 ${px['n-desktop']?.topRows} 行 / 底部色带 ${px['n-desktop']?.bottomRows} 行（期望 20 / 24）`,
    phone: `顶部色带 ${px['n-phone']?.topRows} 行 / 底部色带 ${px['n-phone']?.bottomRows} 行（期望 16 / 20）`,
  })
  info('版本库', `board v${seeded.board.version} → v${saved.version}，schema=${saved.schema}，sourceSchema=${saved.sourceSchema}`)

  console.log(`\n${fails.length ? '❌' : '✅'} canvas fullpage e2e：${checks - fails.length}/${checks} 通过${fails.length ? `，${fails.length} 失败` : ''}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 前置检查：缺产物就 2（不是断言失败，别让人以为是产品坏了）——

const dataDir = makeTemp('hai-canvas-e2e-data-')
const ws = makeTemp('hai-canvas-e2e-ws-')
const BRIDGE = process.env.GO_CODE_DESKTOP_BIN || path.join(APP, 'dist', 'hai-bridge')

const missing = []
if (!fs.existsSync(path.join(APP, 'dist-electron', 'main.js'))) missing.push('dist-electron/main.js（先 npm run build:electron）')
if (!fs.existsSync(path.join(APP, 'dist', 'index.html'))) missing.push('dist/index.html（先 npx vite build）')
if (!fs.existsSync(BRIDGE)) missing.push(`${BRIDGE}（先 go build -o desktop/app/dist/hai-bridge ./desktop/bridge）`)
if (missing.length) {
  console.error('前置不满足：\n  · ' + missing.join('\n  · '))
  app.exit(2)
}

// 应用的 bridge 优先级：packaged → GO_CODE_DESKTOP_BIN → <app>/dist/hai-bridge。
// 显式钉住我们验证过的那一个，别让 mtime 判定在 e2e 里偷偷 go build。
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
            text: (document.body.innerText || '').slice(0, 1500),
            board: !!document.querySelector('[data-board="1"]'),
            nodes: [...document.querySelectorAll('[data-board-node-id]')].map((el) => ({
              id: el.getAttribute('data-board-node-id'),
              state: el.getAttribute('data-board-node-snapshot'),
              health: el.getAttribute('data-board-node-health'),
              w: el.style.width, h: el.style.height,
            })),
          })`)
          console.error('[debug]', JSON.stringify(dump, null, 2))
        } catch { /* ignore */ }
      }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
