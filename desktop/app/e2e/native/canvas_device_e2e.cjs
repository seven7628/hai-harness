#!/usr/bin/env electron
// canvas_device_e2e.cjs — 设备 / 视口 UI（P0-E）的 Electron 原生 e2e：真 Electron、真 IPC
// 截图、真鼠标 / 真键盘、真 Go 版本库。不用 Playwright，也不 mock 任何一层。
//
// 为什么必须有一条真的（单测证明不了的五件事）：
//   1. 「添加产物选择器里选了 iPhone 16」→ 节点真的以 393×852 的设计视口建出来 ——
//      中间穿过 React 受控 <select>、store、board.json、真 bridge 发布链路；
//   2. 整页快照的像素尺寸 = viewport.w × documentHeight（×dpr），而且页面是**按新宽度
//      重新排版**过的（同一份源码在两档高度不同：窄 2600 / 宽 1400）。拉旧图造不出另一种
//      高度，所以「解码后数色带行数」是重排的硬证据，不是"我们调了个函数"；
//   3. 拖手柄的两种语义只有真指针能证明：默认拖只改画框、视口与快照键都不动；
//      ⌥ 拖才把设计宽度改成画框宽度 → 重截 → 页面真的换了断点；
//   4. 「一次点击 = 一条历史」：换预设 / ⌥ 拖各自只需**一次** ⌘Z 就回到原样（frame 与
//      viewport 同时回滚），这是手势收敛的事，单测里只有内存对象；
//   5. 顶栏回归（P0-D 的独立发现）：超长副标题在 1440 与更窄窗口下都不能把
//      close / export / Ask 挤出窗口 —— hitSelf 只有真窗口 + 真布局能判。
//
// 覆盖（计划 §2.2 设备预设 / §3.1.1–3.1.3 取景与 ⌥ 缩放 / §5.2 P0 第 3–4 条 / §6.3 E2E-2）：
//   ① 空板 + 一个真实产物 → 走真实「添加产物」选择器，用键盘把设备从 Desktop 切到
//      iPhone 16（393×852）→ 断言卡头标签 `iPhone 16 · 393×2600 · 整页`、
//      快照 naturalWidth 393×dpr、naturalHeight 2600 > 852（整页不是首屏）、
//      frame 宽高比 == 整页图比例（不是视口比例）；
//   ② 选中后用选区工具条的「设备」把预设换成 Desktop 1440×900 → 版本库里读回
//      viewport 确实变成 1440×900（一次保存），快照重截成 1440 宽、整页 1400；
//      一次 ⌘Z 把视口还原成 393×852，卡头标签也回到 iPhone 16；
//   ③ 真鼠标拖东手柄：画框变、视口不变、快照 src 一格不动（没有重截）；
//      ⌥ + 拖：画框宽度成为新的设计宽度、视口 w = 画框 w、页面换到宽档（1400 高）、
//      一次 ⌘Z 同时回滚画框与视口（一条历史）→ ⌘⇧Z 再回来；
//   ④ 取景三档是纯 CSS：Fill → object-fit: cover；Responsive → contain 且顶对齐；
//      改取景不动 frame / viewport，也不重截；
//   ⑤ 超长副标题：1440 与 1100 两个宽度下 close / export / Ask 都 hitSelf 且在窗口内；
//   ⑥ 关板重开：⌥ 拖出来的自定义视口（≈640×852）、fit=fill、schema 2 全部活着
//      （版本库那份与源码树那份都是 2）。
//
// 用法（先构建三个产物）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   (cd ../.. && CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge)
//   npm run e2e:canvas-device-ui:native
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
    // 窗口被遮挡时 capturePage 可能拿到上一帧合成结果：先请求重绘再等一帧，
    // 截图里显示的必须是断言看到的那个状态。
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

// —— 真实输入（与 artifact_board_e2e / canvas_fullpage_e2e 同一套 helper）——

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

async function realKey(win, keyCode, modifiers = []) {
  win.webContents.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  win.webContents.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
}

/**
 * 拖动，**松手前**可以跑一次 probe。
 *
 * 两个用处：
 *   · 缩放中的中间态（⌥ 提示）只在按下期间存在，一步到位的拖动查不到；
 *   · modifiers 同时打进事件和"按住修饰键"两条路 —— Electron 的 sendInputEvent
 *     在部分组合下只认其中一条（见 artifact_board_e2e 的 withShift 注释）。
 */
async function realDrag(win, from, to, { steps = 10, modifiers = [], probe = null } = {}) {
  const wc = win.webContents
  const x1 = Math.round(from.x)
  const y1 = Math.round(from.y)
  const x2 = Math.round(to.x)
  const y2 = Math.round(to.y)
  const held = []
  const holds = modifiers.includes('alt') ? ['Alt'] : []
  for (const k of holds) {
    wc.sendInputEvent({ type: 'keyDown', keyCode: k, modifiers })
    held.push(k)
  }
  wc.sendInputEvent({ type: 'mouseMove', x: x1, y: y1, modifiers })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: x1, y: y1, button: 'left', clickCount: 1, modifiers })
  for (let i = 1; i <= steps; i++) {
    await sleep(18)
    wc.sendInputEvent({
      type: 'mouseMove',
      x: Math.round(x1 + (x2 - x1) * i / steps),
      y: Math.round(y1 + (y2 - y1) * i / steps),
      button: 'left',
      buttons: 1,
      modifiers,
    })
  }
  await sleep(80)
  const seen = probe ? await probe() : null
  wc.sendInputEvent({ type: 'mouseUp', x: x2, y: y2, button: 'left', clickCount: 1, modifiers })
  for (const k of held) wc.sendInputEvent({ type: 'keyUp', keyCode: k })
  return seen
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

// —— 应用内导航（与 artifact_board_e2e 同一套 DOM 口径）——

/** 按文字/aria-label 找到控件中心（不点第一个匹配 —— 左栏第一项不是「产物」）。 */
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
    // 左栏动画/收起态偶发点不到：导航不是被测行为，退化成程序化 click。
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
  // 落地判据用顶栏入口的 disabled：ready=false 时「添加产物」是禁用的。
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

// —— 画布读数（一次读全，断言之间不漂移）——

function boardGeo(win) {
  return hostDom(win)(`
    const box = (el) => {
      if (!el) return null
      const r = el.getBoundingClientRect()
      return { x: r.left, y: r.top, top: r.top, left: r.left, w: r.width, h: r.height,
        right: r.right, bottom: r.bottom, cx: r.left + r.width / 2, cy: r.top + r.height / 2 }
    }
    const world = document.querySelector('.wb-world')
    const canvas = document.querySelector('[data-board-canvas]')
    const kVar = world ? parseFloat(getComputedStyle(world).getPropertyValue('--wb-k')) : NaN
    const tf = world ? getComputedStyle(world).transform : 'none'
    const kMatrix = tf && tf.startsWith('matrix(') ? parseFloat(tf.slice(7).split(',')[0]) : NaN
    const nodes = [...document.querySelectorAll('[data-board-node-id]')].map((el) => {
      const img = el.querySelector('img[data-board-node-snapshot-img]')
      const shot = el.querySelector('.board-node-shot')
      const chip = el.querySelector('[data-board-device-trigger="chip"]')
      const fitBadge = el.querySelector('[data-board-node-fit-label]')
      const cs = img ? getComputedStyle(img) : null
      return {
        id: el.getAttribute('data-board-node-id'),
        artifactId: el.getAttribute('data-artifact-id') || '',
        version: Number(el.getAttribute('data-artifact-version') || 0) || 0,
        snapshotState: el.getAttribute('data-board-node-snapshot') || '',
        scaled: el.hasAttribute('data-board-node-snapshot-scaled'),
        health: el.getAttribute('data-board-node-health') || '',
        size: el.getAttribute('data-board-node-size') || '',
        fit: el.getAttribute('data-board-node-fit') || '',
        fitBadge: fitBadge ? fitBadge.getAttribute('data-board-node-fit-label') : '',
        selected: el.classList.contains('is-selected'),
        chipText: (chip?.textContent || '').trim(),
        chipBox: chip ? box(chip) : null,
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
    const selbar = document.querySelector('[data-board-device-trigger="bar"]')
    return {
      page: !!document.querySelector('[data-board="1"]'),
      title: (document.querySelector('[data-board-title]')?.textContent || '').trim(),
      subtitle: (document.querySelector('.board-subtitle-main')?.textContent || '').trim(),
      ready: (() => { const b = document.querySelector('[data-board-add-artifact]'); return !!b && !b.disabled })(),
      zoomText: (document.querySelector('.board-zoom')?.textContent || '').trim(),
      k: Number.isFinite(kVar) ? kVar : kMatrix,
      kMatrix,
      canvas: canvas ? box(canvas) : null,
      nodes,
      selection: nodes.filter((n) => n.selected).map((n) => n.id),
      deviceBar: selbar ? { text: (selbar.textContent || '').trim(), box: box(selbar) } : null,
    }
  `)
}

/** 等到「唯一节点」的快照是 ok 且天然尺寸等于期望（不含 dpr 猜测）。 */
async function waitShot(win, want, label, timeout = 90000) {
  return await waitFor(async () => {
    const g = await boardGeo(win)
    const n = g.nodes[0]
    if (!n || n.snapshotState !== 'ok' || !n.img || !n.img.complete) return null
    if (want.width !== undefined && n.img.naturalWidth !== want.width) return null
    if (want.height !== undefined && n.img.naturalHeight !== want.height) return null
    return g
  }, { label, timeout, interval: 200 })
}

// —— 顶栏探针（P0-D 回归）——

function topbarProbe(win) {
  return hostDom(win)(`
    const probe = (sel) => {
      const el = document.querySelector(sel)
      if (!el) return null
      const r = el.getBoundingClientRect()
      const cx = Math.round(r.left + r.width / 2)
      const cy = Math.round(r.top + r.height / 2)
      const hit = document.elementFromPoint(cx, cy)
      return {
        left: Math.round(r.left), right: Math.round(r.right), top: Math.round(r.top), bottom: Math.round(r.bottom),
        w: Math.round(r.width), h: Math.round(r.height),
        hitSelf: !!hit && (hit === el || el.contains(hit)),
        hit: hit ? (hit.tagName.toLowerCase() + (hit.className && typeof hit.className === 'string' ? '.' + hit.className.trim().split(/\\s+/)[0] : '')) : '',
        disabled: !!el.disabled,
      }
    }
    const sub = document.querySelector('.board-subtitle-main')
    return {
      innerW: window.innerWidth,
      innerH: window.innerHeight,
      close: probe('[data-board-close]'),
      exp: probe('[data-board-export]'),
      ask: probe('[data-board-ask]'),
      sub: sub ? { text: (sub.textContent || '').trim(), scrollW: sub.scrollWidth, clientW: sub.clientWidth } : null,
    }
  `)
}

// —— 快照像素：解码 → canvas → 竖着数色带行数 ——
//
// 为什么不只看 naturalHeight：高度能证明"整页"，证明不了**哪一档排版**。色带是两档
// 各自独有的（窄 #7c3aed 2400 行 / 宽 #ea580c 1200 行），数行数同时验证了三件事：
// 断点真的换了、整页真的截全了、比例没被拉伸（行数 = CSS px × dpr）。
const C = {
  topColor: '#1d4ed8',
  bottomColor: '#ff00ff',
  narrowColor: '#7c3aed',
  wideColor: '#ea580c',
}
function hexRgb(hex) {
  const h = hex.replace('#', '')
  return [parseInt(h.slice(0, 2), 16), parseInt(h.slice(2, 4), 16), parseInt(h.slice(4, 6), 16)]
}

function decodeBands(win, tops) {
  const spec = {
    top: hexRgb(C.topColor),
    bottom: hexRgb(C.bottomColor),
    narrow: hexRgb(C.narrowColor),
    wide: hexRgb(C.wideColor),
    bandTop: tops.bandTop,
  }
  return hostDom(win)(`
    const spec = ${JSON.stringify(spec)}
    // 容差 60：快照是有损 webp（色度子采样），20px 高的色带边缘与纯色会被推偏几个单位
    // （实测 #ff00ff → 233,51,249）。四种色相彼此差 > 70，60 不会串色。
    const near = (a, b, tol = 60) => Array.isArray(a) && a.length >= 3 &&
      Math.abs(a[0] - b[0]) <= tol && Math.abs(a[1] - b[1]) <= tol && Math.abs(a[2] - b[2]) <= tol
    const img = document.querySelector('[data-board-node-id] img[data-board-node-snapshot-img]')
    if (!img || !img.naturalWidth) return { error: 'no-snapshot-image' }
    const c = document.createElement('canvas')
    c.width = img.naturalWidth
    c.height = img.naturalHeight
    const ctx = c.getContext('2d', { willReadFrequently: true })
    ctx.drawImage(img, 0, 0)
    const at = (x, y) => Array.from(ctx.getImageData(Math.round(x), Math.round(y), 1, 1).data)
    const x = Math.floor(c.width / 2)
    /**
     * 从 from 起在 ±win 行内找第一处匹配。
     *
     * 为什么不在期望行号上直接开扫：色带与文字块之间还有 1–3 行过渡像素（实测 393 宽的
     * 整页图里色带从第 100 行"开始"，但 100/101 两行是过渡色）。从过渡行开扫会数出 0 行，
     * 那是**测法**的误差，不是产品的问题 —— 找到真实起点再数，才有意义。
     */
    const find = (from, color, win = 10) => {
      for (let d = 0; d <= win; d++) {
        for (const y of [from - d, from + d]) {
          if (y >= 0 && y < c.height && near(at(x, y), color)) return y
        }
      }
      return -1
    }
    const countDown = (y0, color) => {
      let n = 0
      for (let y = y0; y < c.height; y++) { if (near(at(x, y), color)) n++; else break }
      return n
    }
    const countUp = (y0, color) => {
      let n = 0
      for (let y = y0; y >= 0; y--) { if (near(at(x, y), color)) n++; else break }
      return n
    }
    const topStart = find(0, spec.top)
    const narrowStart = find(spec.bandTop, spec.narrow)
    const wideStart = find(spec.bandTop, spec.wide)
    const bottomStart = find(c.height - 1, spec.bottom)
    return {
      width: c.width,
      height: c.height,
      topStart,
      topRows: topStart >= 0 ? countDown(topStart, spec.top) : 0,
      bandStart: narrowStart,
      narrowRows: narrowStart >= 0 ? countDown(narrowStart, spec.narrow) : 0,
      wideStart,
      wideRows: wideStart >= 0 ? countDown(wideStart, spec.wide) : 0,
      bottomStart,
      bottomRows: bottomStart >= 0 ? countUp(bottomStart, spec.bottom) : 0,
      sampleTop: at(x, 3),
      sampleBand: at(x, Math.min(c.height - 1, spec.bandTop + 6)),
      sampleBottom: at(x, c.height - 3),
    }
  `)
}

// —— 临时工作区 + 真实发布链路（seed_canvas 是 test-only 的 Go 助手）——

function seedTool() {
  const bin = path.join(makeTemp('hai-device-e2e-bin-'), 'seed_canvas')
  try {
    execFileSync('go', ['build', '-o', bin, './desktop/app/e2e/native/seed_canvas'], {
      cwd: REPO, env: goEnv, stdio: ['ignore', 'pipe', 'pipe'],
    })
  } catch (e) {
    throw new Precondition(`构建 seed_canvas 失败：${e.message}`)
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

/** 按 board_get 的读序读回版本库里最新那份 board.json（schema / viewport / frame）。 */
function readBoard(bin, wsDir, boardId, entry) {
  const doc = runSeed(bin, ['read', wsDir, boardId, entry], '读回 board.json')
  const node = (doc.nodes ?? [])[0] ?? null
  return {
    version: doc.version,
    schema: doc.schema,
    sourceSchema: doc.sourceSchema,
    node: node
      ? {
        id: node.id,
        frame: node.frame,
        viewport: node.artifact?.viewport ?? null,
        version: node.artifact?.version ?? 0,
        entry: node.artifact?.entry ?? '',
      }
      : null,
    nodes: doc.nodes ?? [],
  }
}

/** 等版本库里出现期望的视口（保存是 1200ms 去抖 + bridge 往返，只能轮询）。 */
async function waitSavedViewport(bin, wsDir, boardId, entry, want, label, timeout = 30000) {
  return await waitFor(() => {
    const doc = readBoard(bin, wsDir, boardId, entry)
    const vp = doc.node?.viewport
    if (!vp) return null
    if (Number(vp.w) !== want.w || Number(vp.h) !== want.h) return null
    if (want.fit && vp.fit !== want.fit) return null
    return doc
  }, { label, timeout, interval: 250 })
}

// —— 选择器里的设备下拉：真键盘 ——
//
// <select> 的原生弹层是 Chromium 自己的控件（不在 DOM 里，也不吃合成鼠标），所以
// 「点开再挑一项」在 e2e 里既看不到也点不到。这里走**同一条真实键道路径**：
// Tab 聚焦 → 输入型号名开头（select 的 type-ahead）→ 受控 select 的 onChange →
// React state → 节点的设计视口。实测（Electron 33 / macOS）：方向键在闭合的
// menulist 上不生效，type-ahead 有效，但**按下一次输入后 1s 内会累积前缀**
// （"idesk" 不匹配任何项）—— 所以每次输入前先空转 1.3s，再一次性打完。
async function pickPickerDevice(win, presetId, label) {
  await waitFor(() => hostDom(win)(`
    return document.activeElement?.matches('[data-board-picker-search]') ? true : null
  `), { label: '选择器搜索框自动聚焦', timeout: 10000 })
  // DOM 顺序：搜索框 → 设备下拉。Tab 一次就到（不点：点开只会弹出原生弹层）。
  await realKey(win, 'Tab')
  await waitFor(() => hostDom(win)(`
    return document.activeElement?.matches('[data-board-picker-device]') ? true : null
  `), { label: '焦点落到设备下拉', timeout: 8000 })
  const state = await hostDom(win)(`
    const s = document.querySelector('[data-board-picker-device]')
    if (!s) return null
    return { value: s.value, opts: [...s.options].map((o) => o.value), labels: [...s.options].map((o) => (o.textContent || '').trim()) }
  `)
  if (!state) throw new Error('找不到选择器的设备下拉')
  if (!state.opts.includes(presetId)) throw new Error(`设备下拉里没有 ${presetId}：${JSON.stringify(state.opts)}`)
  if (state.value === presetId) return state
  // 型号名就是 type-ahead 的搜索串（"iPhone 16" → "iphone 16"）。
  const prefix = String(label || '').trim().toLowerCase()
  if (!prefix) throw new Error(`没有给 ${presetId} 的型号名（type-ahead 需要）`)
  await sleep(1300) // 让 Blink 的 type-ahead 前缀缓冲过期，避免和上一次输入拼在一起
  for (const ch of prefix) {
    win.webContents.sendInputEvent({ type: 'char', keyCode: ch })
    await sleep(40)
  }
  await waitFor(() => hostDom(win)(`
    return document.querySelector('[data-board-picker-device]')?.getAttribute('data-board-picker-device') === ${JSON.stringify(presetId)}
      ? true : null
  `), { label: `设备下拉切到 ${presetId}（type-ahead "${prefix}"）`, timeout: 8000 })
  return state
}

// —— 选区工具条的「设备」菜单 ——

async function openDeviceMenu(win) {
  await clickEl(win, '[data-board-device-trigger="bar"]', '选区「设备」按钮')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-device-menu]') ? true : null`), {
    label: '设备菜单打开', timeout: 10000,
  })
}

async function applyDevicePreset(win, presetId) {
  await openDeviceMenu(win)
  await clickEl(win, `[data-board-device-preset="${presetId}"]`, `预设 ${presetId}`)
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-device-menu]') ? true : null`), {
    label: '预设点击后菜单收起', timeout: 10000,
  })
}

async function applyFit(win, fit) {
  await openDeviceMenu(win)
  await clickEl(win, `[data-board-fit-option="${fit}"]`, `取景 ${fit}`)
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-device-menu]') ? true : null`), {
    label: '取景点击后菜单收起', timeout: 10000,
  })
}

/** 缩放菜单 → 「适配画布」：让整张（很长的）卡片与手柄进可视区，全部用真鼠标。 */
async function fitToView(win) {
  await clickEl(win, '.board-zoom', '缩放胶囊')
  const r = await waitFor(() => hostDom(win)(`
    const items = [...document.querySelectorAll('.wb-zoom-menu .wb-zoom-item')]
    const el = items.find((x) => /适配|Fit/.test((x.textContent || '').trim()))
    if (!el) return null
    const b = el.getBoundingClientRect()
    if (!b.width || !b.height) return null
    return { x: b.left + b.width / 2, y: b.top + b.height / 2 }
  `), { label: '缩放菜单「适配画布」', timeout: 10000 })
  await realClick(win, r.x, r.y)
  await waitFor(() => hostDom(win)(`return !document.querySelector('.wb-zoom-menu .wb-zoom-item') ? true : null`), {
    label: '缩放菜单关闭', timeout: 10000,
  })
  await sleep(250)
}

/** computed 的 object-position 会归一化（top center → "50% 0%"）：只看纵向分量。 */
function isTopAligned(pos) {
  const parts = String(pos || '').trim().split(/\s+/)
  const y = parts[parts.length - 1] || ''
  return y === 'top' || y === '0%' || y === '0px' || y === '0'
}

function aspectOf(w, h) {
  return h > 0 ? w / h : 0
}

// ————————————————————————————————— 主体 —————————————————————————————————

const PHONE = { preset: 'iphone-16', label: 'iPhone 16', w: 393, h: 852 }
const DESKTOP = { preset: 'desktop', label: 'Desktop', w: 1440, h: 900 }
/** 新节点首帧宽 = artifactFrameWidth(viewportW) = clamp(round(w × 0.82), 240, 400)。 */
const frameWidth = (viewportW) => Math.min(400, Math.max(240, Math.round(viewportW * 0.82)))

async function main(win) {
  const seedBin = seedTool()
  const seeded = runSeed(seedBin, ['device', ws], '种设备视口产物')
  const boardId = seeded.board.id
  const boardEntry = seeded.board.entry
  const read = () => readBoard(seedBin, ws, boardId, boardEntry)
  const docH = seeded.docHeight

  console.log(`  · 工作区 ${ws}`)
  info('seeded', {
    board: `${boardId} v${seeded.board.version} @ ${boardEntry}`,
    page: `${seeded.page.id} v${seeded.page.version} @ ${seeded.page.entry}`,
    breakpoint: seeded.breakpoint,
    docHeight: docH,
    band: seeded.band,
    subtitleChars: seeded.subtitle.length,
  })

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
  // P0-D 出问题的那个宽度：1440 内容区（与 artifact_board_e2e / canvas_fullpage_e2e 同口径）。
  win.setContentSize(1440, 900)
  await sleep(400)

  // ——————————————————————— [1/7] 空板 ———————————————————————
  console.log('\n[1/7] 打开 seed 的空板（节点必须由真实选择器加进来）')
  await gotoArtifacts(win)
  await openBoardCard(win, boardId)
  const empty = await boardGeo(win)
  check('空板：0 个节点', empty.nodes.length === 0, String(empty.nodes.length))
  check('空板：标题来自 seed', empty.title.length > 0, empty.title)
  check('空板：副标题就是 seed 的超长文案（P0-D 回归的输入）',
    empty.subtitle === seeded.subtitle, `${(empty.subtitle || '').length} vs ${seeded.subtitle.length}`)
  await shot(win, 'device-empty-board')

  // ————————————————— [2/7] 添加产物选择器 + iPhone 16 —————————————————
  console.log('\n[2/7] 真实「添加产物」选择器：设备选 iPhone 16（393×852）→ 加节点')
  await clickEl(win, '[data-board-add-artifact]', '添加产物')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-picker] .board-picker-item') ? true : null`), {
    label: '产物选择器列表', timeout: 15000,
  })
  const picker = await hostDom(win)(`
    const s = document.querySelector('[data-board-picker-device]')
    return {
      defaultDevice: s ? s.getAttribute('data-board-picker-device') : '',
      options: s ? [...s.options].map((o) => ({ value: o.value, label: (o.textContent || '').trim() })) : [],
      rows: document.querySelectorAll('[data-board-picker] .board-picker-item').length,
    }
  `)
  info('选择器', picker)
  check('选择器默认设备是 Desktop（加节点的老缺省不变）', picker.defaultDevice === 'desktop', picker.defaultDevice)
  const phoneOpt = picker.options.find((o) => o.value === PHONE.preset)
  check('设备下拉里有 iPhone 16 · 393×852',
    !!phoneOpt && phoneOpt.label.includes(PHONE.label) && phoneOpt.label.includes(`${PHONE.w}×${PHONE.h}`),
    JSON.stringify(phoneOpt))
  await pickPickerDevice(win, PHONE.preset, PHONE.label)
  const afterPick = await hostDom(win)(`
    const s = document.querySelector('[data-board-picker-device]')
    return s ? { attr: s.getAttribute('data-board-picker-device'), value: s.value } : null
  `)
  check('真键盘把设备切到 iPhone 16（受控 select 的 state 跟着变）',
    afterPick?.attr === PHONE.preset && afterPick?.value === PHONE.preset, JSON.stringify(afterPick))
  await shot(win, 'device-picker-iphone')

  await clickEl(win, `[data-board-picker-add="${seeded.page.id}"]`, '选择器里的「添加」')
  await waitFor(() => hostDom(win)(`return document.querySelectorAll('[data-board-node-id]').length === 1 ? true : null`), {
    label: '节点出现在画布上', timeout: 15000,
  })
  const created = await boardGeo(win)
  const prefetch = created.nodes[0]
  check('节点一出现就被选中（选区工具条可直接用）', created.selection.length === 1, JSON.stringify(created.selection))
  // 卡头这一格此刻可能已经是整页高（快照够快）也可能还是视口高：两者都以 393 开头。
  // 只断言"宽 = 选择器里选的 393"—— 它证明预设穿过了选择器 → store → 节点这条链路。
  check('新节点的设计视口宽 = 选择器里选的 393（不是默认桌面 1440）',
    prefetch.size.startsWith(`${PHONE.w}x`), prefetch.size)
  check('卡头尺寸胶囊里写着型号 iPhone 16', prefetch.chipText.startsWith(PHONE.label), prefetch.chipText)

  const node = await waitShot(win, { width: PHONE.w, height: docH.narrow }, '手机整页快照（393 × 2600）')
  const n1 = node.nodes[0]
  const savedPhone = await waitSavedViewport(seedBin, ws, boardId, boardEntry, { w: PHONE.w, h: PHONE.h }, '手机视口落盘')
  info('手机快照', `${n1.img.naturalWidth}×${n1.img.naturalHeight}`)
  info('落盘的手机视口', savedPhone.node.viewport)
  info('frame（世界坐标）', n1.worldFrame)

  check('快照 naturalWidth == viewport.w × dpr（393）', n1.img.naturalWidth === PHONE.w * savedPhone.node.viewport.dpr,
    `${n1.img.naturalWidth} vs ${PHONE.w * savedPhone.node.viewport.dpr}`)
  check('快照 naturalHeight == documentHeight（2600，整页不是首屏）',
    n1.img.naturalHeight === docH.narrow, `${n1.img.naturalHeight} vs ${docH.narrow}`)
  check('整页高 > 首屏高（2600 > 852）', n1.img.naturalHeight > PHONE.h * savedPhone.node.viewport.dpr,
    `${n1.img.naturalHeight} vs ${PHONE.h}`)
  check('没有被降级缩放（无 data-board-node-snapshot-scaled）', n1.scaled === false)

  // 卡头标签：型号 · 宽×整页高 · 整页（i18n 两种都接受，不硬编码某一语言）
  const chipParts = n1.chipText.split('·').map((s) => s.trim())
  check('卡头标签是三段：型号 / 宽×整页高 / 整页',
    chipParts.length === 3 && chipParts[0] === PHONE.label && chipParts[1] === `${PHONE.w}×${docH.narrow}`
      && /^(整页|Full page)$/.test(chipParts[2] || ''),
    n1.chipText)
  check('卡头尺寸属性（data-board-node-size）= 宽×documentHeight（不是 frame 尺寸）',
    n1.size === `${PHONE.w}x${docH.narrow}`, n1.size)
  check('取景属性 = responsive（新节点缺省）', n1.fit === 'responsive', n1.fit)

  // 像素证据：窄档那条紫色带在、宽档那条橙色带不在（断点生效 + 整页截全）
  const bandTopRow = seeded.topStrip + 84
  const px1 = await decodeBands(win, { bandTop: bandTopRow })
  info('手机快照像素', {
    解码: `${px1.width}×${px1.height}`,
    顶部色带: `${px1.topRows} 行（起点 ${px1.topStart}，色 ${px1.sampleTop}）`,
    窄档色带: `${px1.narrowRows} 行（起点 ${px1.bandStart}，色 ${px1.sampleBand}）`,
    宽档色带: `${px1.wideRows} 行`,
    底部色带: `${px1.bottomRows} 行（起点 ${px1.bottomStart}，色 ${px1.sampleBottom}）`,
  })
  check('快照可解码且尺寸一致', px1.width === n1.img.naturalWidth && px1.height === n1.img.naturalHeight,
    `${px1.width}×${px1.height}`)
  check(`顶部色带行数 ≈ ${seeded.topStrip}（整页图没被拉伸）`, Math.abs(px1.topRows - seeded.topStrip) <= 2, `${px1.topRows} 行`)
  check(`底部色带行数 ≈ ${seeded.bottomStrip}（真的截到了页面底部）`,
    Math.abs(px1.bottomRows - seeded.bottomStrip) <= 4, `${px1.bottomRows} 行`)
  check(`393 宽下走窄档排版：色带从第 ${bandTopRow} 行开始、≈ ${seeded.band.narrow} 行`,
    Math.abs(px1.bandStart - bandTopRow) <= 4, `起点 ${px1.bandStart}`)
  check(`393 宽下窄档色带行数 ≈ ${seeded.band.narrow}`, Math.abs(px1.narrowRows - seeded.band.narrow) <= 4,
    `${px1.narrowRows} 行`)
  check('393 宽下没有宽档色带', px1.wideRows === 0, `${px1.wideRows} 行`)

  // 首帧比例：跟着整页图，不跟着视口高
  const f1 = n1.worldFrame
  check(`首帧宽 = artifactFrameWidth(393) = ${frameWidth(PHONE.w)}（不撑满画布）`,
    Math.abs(f1.w - frameWidth(PHONE.w)) <= 1, String(f1.w))
  check(`首帧高按整页比例（≈${Math.round(frameWidth(PHONE.w) * docH.narrow / PHONE.w)}），不是视口比例（≈${Math.round(frameWidth(PHONE.w) * PHONE.h / PHONE.w)}）`,
    Math.abs(f1.h - Math.round(frameWidth(PHONE.w) * docH.narrow / PHONE.w)) <= 2,
    `${f1.h}（视口比例会是 ${Math.round(frameWidth(PHONE.w) * PHONE.h / PHONE.w)}）`)
  const frameAspect1 = aspectOf(f1.w, f1.h)
  const imgAspect1 = aspectOf(n1.img.naturalWidth, n1.img.naturalHeight)
  check(`frame 宽高比 == 整页图宽高比（${imgAspect1.toFixed(5)}）`,
    Math.abs(frameAspect1 - imgAspect1) / imgAspect1 < 0.005, `frame=${frameAspect1.toFixed(5)}`)
  check('frame 宽高比 != 视口宽高比（393:852）——「整页」不是「首屏」',
    Math.abs(frameAspect1 - aspectOf(PHONE.w, PHONE.h)) > 0.1,
    `frame=${frameAspect1.toFixed(5)} viewport=${aspectOf(PHONE.w, PHONE.h).toFixed(5)}`)
  await shot(win, 'device-phone-node')

  // 很长的一张卡：先「适配画布」，让手柄 / 选区工具条都落在可视区（用户也会这么做）。
  await fitToView(win)
  const fitted = await boardGeo(win)
  info('适配画布后', { k: fitted.k, canvas: fitted.canvas, node: fitted.nodes[0].box })
  check('适配画布后整张卡片（含东手柄那一列）落在画布可视区内',
    fitted.nodes[0].box.top >= fitted.canvas.top - 1 && fitted.nodes[0].box.bottom <= fitted.canvas.bottom + 1,
    JSON.stringify({ node: fitted.nodes[0].box, canvas: fitted.canvas }))
  check('适配画布后选区工具条可见（设备菜单的入口）', !!fitted.deviceBar, JSON.stringify(fitted.deviceBar))

  // ——————————— [3/7] 设备菜单 → Desktop 1440×900（一次保存 / 一次撤销）———————————
  console.log('\n[3/7] 选区「设备」→ Desktop 1440×900：视口落盘 → 重截 → 一次 ⌘Z 回到手机')
  const vBefore = read()
  info('换预设前版本库', { version: vBefore.version, viewport: vBefore.node.viewport, frame: vBefore.node.frame })
  await applyDevicePreset(win, DESKTOP.preset)
  const savedDesktop = await waitSavedViewport(seedBin, ws, boardId, boardEntry, { w: DESKTOP.w, h: DESKTOP.h }, '桌面视口落盘')
  info('换预设后版本库', {
    version: savedDesktop.version,
    viewport: savedDesktop.node.viewport,
    frame: savedDesktop.node.frame,
  })
  check('保存后版本号前进（换预设是一次真实保存）', savedDesktop.version > vBefore.version,
    `v${vBefore.version} → v${savedDesktop.version}`)
  check(`版本库里 viewport = ${DESKTOP.w}×${DESKTOP.h}`,
    savedDesktop.node.viewport.w === DESKTOP.w && savedDesktop.node.viewport.h === DESKTOP.h,
    JSON.stringify(savedDesktop.node.viewport))
  check('换预设保留了 dpr / fit / capture（只改 w/h）',
    savedDesktop.node.viewport.dpr === 1 && savedDesktop.node.viewport.fit === 'responsive'
      && savedDesktop.node.viewport.capture === 'full',
    JSON.stringify(savedDesktop.node.viewport))

  const nodeDesktop = await waitShot(win, { width: DESKTOP.w, height: docH.wide }, '桌面整页快照（1440 × 1400）')
  const n2 = nodeDesktop.nodes[0]
  info('桌面快照', `${n2.img.naturalWidth}×${n2.img.naturalHeight}`)
  info('桌面 frame', n2.worldFrame)
  check(`新快照 naturalWidth == ${DESKTOP.w}（页面真的按 1440 重排了）`, n2.img.naturalWidth === DESKTOP.w,
    String(n2.img.naturalWidth))
  check(`新快照整页高 == ${docH.wide}（宽档排版，不是把 2600 的图拉宽）`,
    n2.img.naturalHeight === docH.wide, String(n2.img.naturalHeight))
  check('卡头尺寸 = 1440×1400', n2.size === `${DESKTOP.w}x${docH.wide}`, n2.size)
  check('卡头型号变成 Desktop', n2.chipText.startsWith(DESKTOP.label), n2.chipText)
  check(`frame 宽高比跟新的整页图（1440:${docH.wide}）`,
    Math.abs(aspectOf(n2.worldFrame.w, n2.worldFrame.h) - aspectOf(n2.img.naturalWidth, n2.img.naturalHeight)) < 0.005,
    JSON.stringify({ frame: n2.worldFrame, img: [n2.img.naturalWidth, n2.img.naturalHeight] }))

  const px2 = await decodeBands(win, { bandTop: bandTopRow })
  info('桌面快照像素', {
    解码: `${px2.width}×${px2.height}`,
    宽档色带: `${px2.wideRows} 行（起点 ${px2.wideStart}，色 ${px2.sampleBand}）`,
    窄档色带: `${px2.narrowRows} 行`,
    底部色带: `${px2.bottomRows} 行（色 ${px2.sampleBottom}）`,
  })
  check(`1440 宽下走宽档排版：色带从第 ${bandTopRow} 行开始`, Math.abs(px2.wideStart - bandTopRow) <= 4,
    `起点 ${px2.wideStart}`)
  check(`1440 宽下宽档色带行数 ≈ ${seeded.band.wide}`, Math.abs(px2.wideRows - seeded.band.wide) <= 4,
    `${px2.wideRows} 行`)
  check('1440 宽下没有窄档色带', px2.narrowRows === 0, `${px2.narrowRows} 行`)
  check(`桌面整页仍然截到页底（底部色带 ${seeded.bottomStrip} 行）`,
    Math.abs(px2.bottomRows - seeded.bottomStrip) <= 4, `${px2.bottomRows} 行`)
  await shot(win, 'device-desktop-node')

  // 一次 ⌘Z：frame 与 viewport 一起回滚（换预设 = 一条历史）。
  await fitToView(win)
  await realKey(win, 'z', ['meta'])
  const undone = await waitSavedViewport(seedBin, ws, boardId, boardEntry, { w: PHONE.w, h: PHONE.h }, '一次撤销后回到手机视口')
  info('一次 ⌘Z 后版本库', { version: undone.version, viewport: undone.node.viewport, frame: undone.node.frame })
  check('一次 ⌘Z 就把视口还原成 393×852（换预设 = 一条历史 / 一次保存单元）',
    undone.node.viewport.w === PHONE.w && undone.node.viewport.h === PHONE.h,
    JSON.stringify(undone.node.viewport))
  check('一次 ⌘Z 也把画框还原（frame 与视口是同一个撤销单元）',
    Math.abs(undone.node.frame.w - frameWidth(PHONE.w)) <= 1, JSON.stringify(undone.node.frame))
  const backPhone = await waitShot(win, { width: PHONE.w, height: docH.narrow }, '撤销后重新截回手机整页图')
  const n3 = backPhone.nodes[0]
  check('撤销后卡头回到 iPhone 16 · 393×2600', n3.chipText.startsWith(PHONE.label) && n3.size === `${PHONE.w}x${docH.narrow}`,
    `${n3.chipText} / ${n3.size}`)
  await shot(win, 'device-phone-after-undo')

  // ——————————————— [4/7] 真鼠标拖手柄：默认只改画框，⌥ 改设计宽度 ———————————————
  console.log('\n[4/7] 真鼠标拖东手柄：默认只改画框 → ⌥ 拖改设计宽度并重截')
  await fitToView(win)
  const geoA = await boardGeo(win)
  const kNow = geoA.k
  const frameBefore = geoA.nodes[0].worldFrame
  const vpBefore = read().node.viewport
  const srcBefore = geoA.nodes[0].img.src
  const handle = await rectOf(win, '[data-board-resize="e"]')
  info('东手柄', { handle, k: kNow, frame: frameBefore })
  check('选中节点后出现东手柄', !!handle, JSON.stringify(handle))

  const dragWorld = 120
  await realDrag(win, { x: handle.x, y: handle.y }, { x: handle.x + dragWorld * kNow, y: handle.y })
  await sleep(700)
  const afterPlain = await boardGeo(win)
  const plainFrame = afterPlain.nodes[0].worldFrame
  const plainSaved = await waitFor(() => {
    const d = read()
    return d.node && Math.abs(Number(d.node.frame.w) - plainFrame.w) <= 2 ? d : null
  }, { label: '普通拖动的画框落盘', timeout: 30000, interval: 250 })
  info('普通拖动后', { frame: plainFrame, viewport: plainSaved.node.viewport })
  check('默认拖手柄改了画框宽度（322 → ≈442）',
    plainFrame.w > frameBefore.w + dragWorld * 0.6 && Math.abs(plainFrame.w - (frameBefore.w + dragWorld)) <= 6,
    `${frameBefore.w} → ${plainFrame.w}`)
  check('默认拖手柄不改设计视口（版本库里仍是 393×852）',
    Number(plainSaved.node.viewport.w) === PHONE.w && Number(plainSaved.node.viewport.h) === PHONE.h,
    JSON.stringify(plainSaved.node.viewport))
  check('默认拖手柄不重截（快照 src 一格没动）', afterPlain.nodes[0].img.src === srcBefore,
    afterPlain.nodes[0].img.src === srcBefore ? '' : 'src 变了')
  check('默认拖手柄不重截（天然宽度仍是 393，没有变成 442）',
    afterPlain.nodes[0].img.naturalWidth === PHONE.w, String(afterPlain.nodes[0].img.naturalWidth))
  check('默认拖手柄不动卡头尺寸信息（393×2600）',
    afterPlain.nodes[0].size === `${PHONE.w}x${docH.narrow}`, afterPlain.nodes[0].size)
  check('总宽 - 视口宽 的差就是"画框变了、设计宽度没变"',
    Math.abs(plainFrame.w - vpBefore.w) > 40, `${plainFrame.w} vs ${vpBefore.w}`)
  await shot(win, 'device-plain-drag')

  // ⌥ 拖：画框宽度成为新的设计宽度（>= 600 才会换到宽档排版）。
  const targetW = 640
  const handleAlt = await rectOf(win, '[data-board-resize="e"]')
  const kAlt = (await boardGeo(win)).k
  const altHint = await realDrag(
    win,
    { x: handleAlt.x, y: handleAlt.y },
    { x: handleAlt.x + (targetW - plainFrame.w) * kAlt, y: handleAlt.y },
    {
      steps: 12,
      modifiers: ['alt'],
      // 松手前：⌥ 提示必须已经出现（证明修饰键真的传到了 pointer 事件里）。
      probe: () => hostDom(win)(`return !!document.querySelector('[data-board-resize-alt]') ? true : null`),
    },
  )
  info('⌥ 拖动中途', { altHintVisible: !!altHint })
  check('⌥ 拖动期间出现「会把设计宽度改成画框宽度」的即时提示', !!altHint)
  await sleep(900)
  const afterAlt = await boardGeo(win)
  const altFrame = afterAlt.nodes[0].worldFrame
  const altSaved = await waitFor(() => {
    const d = read()
    const vp = d.node?.viewport
    if (!vp || !d.node) return null
    return Number(vp.w) === Math.round(altFrame.w) ? d : null
  }, { label: '⌥ 拖动后视口 = 画框宽度（落盘）', timeout: 30000, interval: 250 })
  info('⌥ 拖动后', { frame: altFrame, viewport: altSaved.node.viewport })
  check(`⌥ 拖动把画框拉到宽档（≈${targetW}，>= ${seeded.breakpoint}）`, altFrame.w >= seeded.breakpoint,
    String(altFrame.w))
  check('⌥ 拖动把设计宽度改成画框宽度（viewport.w == frame.w）',
    Number(altSaved.node.viewport.w) === Math.round(altFrame.w), `${altSaved.node.viewport.w} vs ${altFrame.w}`)
  check('⌥ 拖动不动最小视口高（viewport.h 仍是 852）',
    Number(altSaved.node.viewport.h) === PHONE.h, String(altSaved.node.viewport.h))
  check('⌥ 拖动保留 fit=responsive（不是被重置成别的档）',
    altSaved.node.viewport.fit === 'responsive', altSaved.node.viewport.fit)

  const newW = Math.round(altFrame.w)
  const nodeAlt = await waitShot(win, { width: newW, height: docH.wide }, `⌥ 拖动后重截（${newW} × ${docH.wide}）`)
  const n4 = nodeAlt.nodes[0]
  info('⌥ 拖动后的快照', `${n4.img.naturalWidth}×${n4.img.naturalHeight}`)
  check(`重截后的快照宽 == 新设计宽度（${newW}）`, n4.img.naturalWidth === newW, String(n4.img.naturalWidth))
  check(`重截后的整页高 == 宽档 ${docH.wide}（页面真的按新宽度重排了）`,
    n4.img.naturalHeight === docH.wide, String(n4.img.naturalHeight))
  check('⌥ 拖会换掉快照（src 与普通拖动前的那张不同）', n4.img.src !== srcBefore)
  const px4 = await decodeBands(win, { bandTop: bandTopRow })
  info('⌥ 拖后的快照像素', {
    宽档色带: `${px4.wideRows} 行（起点 ${px4.wideStart}）`,
    窄档色带: `${px4.narrowRows} 行`,
    底部色带: `${px4.bottomRows} 行`,
  })
  check(`⌥ 拖后走宽档排版：色带行数 ≈ ${seeded.band.wide}`, Math.abs(px4.wideRows - seeded.band.wide) <= 4,
    `${px4.wideRows} 行`)
  check('⌥ 拖后没有窄档色带', px4.narrowRows === 0, `${px4.narrowRows} 行`)
  await shot(win, 'device-alt-resize')

  // ⌥ 拖是**一条**历史：一次 ⌘Z 同时回滚画框与视口 → 一次 ⌘⇧Z 再回来。
  await realKey(win, 'z', ['meta'])
  const altUndone = await waitSavedViewport(seedBin, ws, boardId, boardEntry, { w: PHONE.w, h: PHONE.h }, '⌥ 拖后一次撤销回到 393')
  info('⌥ 拖后一次 ⌘Z', { viewport: altUndone.node.viewport, frame: altUndone.node.frame })
  check('一次 ⌘Z 同时回滚 ⌥ 拖的画框与视口（手势 = 一条历史）',
    Math.abs(Number(altUndone.node.frame.w) - Math.round(plainFrame.w)) <= 2,
    JSON.stringify(altUndone.node.frame))
  await realKey(win, 'Z', ['meta', 'shift'])
  const altRedone = await waitSavedViewport(seedBin, ws, boardId, boardEntry, { w: newW, h: PHONE.h }, '⌘⇧Z 回到 ⌥ 拖的结果')
  info('⌘⇧Z 之后', { viewport: altRedone.node.viewport, frame: altRedone.node.frame })
  check('⌘⇧Z 回到 ⌥ 拖的结果（重做也是一条历史）',
    Number(altRedone.node.viewport.w) === newW && Math.abs(Number(altRedone.node.frame.w) - newW) <= 2,
    JSON.stringify({ vp: altRedone.node.viewport, frame: altRedone.node.frame }))
  await waitShot(win, { width: newW, height: docH.wide }, '重做后快照仍是新宽度')

  // ———————————————————— [5/7] 取景三档（纯 CSS）————————————————————
  console.log('\n[5/7] 取景：Fill → cover；Responsive → contain + 顶对齐（只改 CSS，不重截）')
  await fitToView(win)
  const beforeFit = await boardGeo(win)
  const srcFit = beforeFit.nodes[0].img.src
  const frameFit = beforeFit.nodes[0].worldFrame
  await applyFit(win, 'fill')
  const fill = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.nodes[0].fit === 'fill' ? g : null
  }, { label: '取景切到 fill', timeout: 15000 })
  const nFill = fill.nodes[0]
  info('Fill', { fit: nFill.fit, objectFit: nFill.img.objectFit, objectPosition: nFill.img.objectPosition })
  check('Fill：data-board-node-fit = fill', nFill.fit === 'fill', nFill.fit)
  check('Fill：computed object-fit === cover', nFill.img.objectFit === 'cover', nFill.img.objectFit)
  check('Fill：object-position 仍是顶对齐（裁切保留页面顶部）', isTopAligned(nFill.img.objectPosition), nFill.img.objectPosition)
  check('Fill：没有内联 object-fit 覆盖（cover 来自 board.css）', nFill.img.inlineObjectFit === '', nFill.img.inlineObjectFit)
  check('Fill：改取景不重截（src 没变）', nFill.img.src === srcFit)
  check('Fill：改取景不动画框', Math.abs(nFill.worldFrame.w - frameFit.w) <= 0.5 && Math.abs(nFill.worldFrame.h - frameFit.h) <= 0.5,
    JSON.stringify({ now: nFill.worldFrame, before: frameFit }))

  await applyFit(win, 'responsive')
  const resp = await waitFor(async () => {
    const g = await boardGeo(win)
    return g.nodes[0].fit === 'responsive' ? g : null
  }, { label: '取景切到 responsive', timeout: 15000 })
  const nResp = resp.nodes[0]
  info('Responsive', { fit: nResp.fit, objectFit: nResp.img.objectFit, objectPosition: nResp.img.objectPosition })
  check('Responsive：computed object-fit === contain', nResp.img.objectFit === 'contain', nResp.img.objectFit)
  check('Responsive：object-position 顶对齐（top center）', isTopAligned(nResp.img.objectPosition), nResp.img.objectPosition)
  check('Responsive：img 盒子不溢出画面容器（letterbox 不裁切）',
    nResp.img.box.w <= nResp.shotBox.w + 0.5 && nResp.img.box.h <= nResp.shotBox.h + 0.5 && nResp.shotOverflowY <= 1,
    JSON.stringify({ img: nResp.img.box, shot: nResp.shotBox, overflowY: nResp.shotOverflowY }))
  check('Responsive：改取景不重截（src 仍没变）', nResp.img.src === srcFit)
  const vpAfterFit = await waitSavedViewport(seedBin, ws, boardId, boardEntry, { w: newW, h: PHONE.h }, '取景改动后视口不变')
  check('改取景不改视口（版本库里仍是 ⌥ 拖出来的宽度）',
    Number(vpAfterFit.node.viewport.w) === newW && Number(vpAfterFit.node.viewport.h) === PHONE.h,
    JSON.stringify(vpAfterFit.node.viewport))
  check('先前的 fit 是落在文档里的（此时是 responsive）', vpAfterFit.node.viewport.fit === 'responsive',
    vpAfterFit.node.viewport.fit)
  // 显式钉住 Fill：它不是缺省值，重开之后还能读回 Fill 才说明"取景真的进了 schema 2"。
  await applyFit(win, 'fill')
  const fillSaved = await waitSavedViewport(seedBin, ws, boardId, boardEntry, { w: newW, h: PHONE.h, fit: 'fill' }, 'Fill 落盘')
  info('Fill 落盘', fillSaved.node.viewport)
  check('显式 Fill 写进了版本库（fit=fill）', fillSaved.node.viewport.fit === 'fill', fillSaved.node.viewport.fit)
  await shot(win, 'device-fit-fill')

  // ———————————————————— [6/7] 超长副标题下的顶栏 ————————————————————
  console.log('\n[6/7] 超长副标题：1440 与更窄窗口下 close / export / Ask 仍在窗口内且点得到')
  const probeAt = async (w, h, tag) => {
    win.setContentSize(w, h)
    await sleep(500)
    const p = await waitFor(async () => {
      const r = await topbarProbe(win)
      return Math.abs(r.innerW - w) <= 2 ? r : null
    }, { label: `窗口 ${w} 宽下的顶栏读数`, timeout: 10000 })
    info(`顶栏 @${w}（${tag}）`, {
      innerW: p.innerW,
      close: p.close,
      export: p.exp,
      ask: p.ask,
      subtitle: p.sub ? `${p.sub.text.length} 字 / scroll ${p.sub.scrollW} / client ${p.sub.clientW}` : null,
    })
    return p
  }
  const p1440 = await probeAt(1440, 900, 'P0-D 出问题的宽度')
  check('副标题确实很长（> 200 字）', (p1440.sub?.text.length ?? 0) > 200, String(p1440.sub?.text.length ?? 0))
  check('副标题在 1440 下真的被省略号裁掉了（scrollWidth > clientWidth）',
    !!p1440.sub && p1440.sub.scrollW > p1440.sub.clientW + 20,
    p1440.sub ? `${p1440.sub.scrollW} vs ${p1440.sub.clientW}` : 'no-subtitle')
  for (const [name, b] of [['关闭', p1440.close], ['导出', p1440.exp], ['Ask', p1440.ask]]) {
    check(`1440：${name}按钮存在于顶栏`, !!b)
    if (!b) continue
    check(`1440：${name}按钮右缘在窗口内（${b.right} <= ${p1440.innerW}）`, b.right <= p1440.innerW, `${b.right} > ${p1440.innerW}`)
    check(`1440：${name}按钮左缘不在窗口外（${b.left} >= 0）`, b.left >= 0, String(b.left))
    check(`1440：${name}按钮 hitSelf（点得到的中心就是它自己）`, b.hitSelf, b.hit)
    check(`1440：${name}按钮没有被禁用`, b.disabled === false)
  }
  // 顶栏动作组的视觉顺序是 Ask → 导出 → 关闭（DOM 顺序同）：三块互不重叠。
  check('1440：三个动作按钮互不重叠（Ask 右缘 <= 导出左缘 <= 关闭左缘）',
    !!p1440.exp && !!p1440.ask && !!p1440.close
      && p1440.ask.right <= p1440.exp.left + 1 && p1440.exp.right <= p1440.close.left + 1,
    JSON.stringify({ askR: p1440.ask?.right, expL: p1440.exp?.left, expR: p1440.exp?.right, closeL: p1440.close?.left }))
  check('1440：动作组整体在窗口右侧（没有把左组的文字挤出去换位置）',
    !!p1440.close && p1440.close.right <= p1440.innerW && p1440.close.right > p1440.innerW - 80,
    String(p1440.close?.right))
  await shot(win, 'device-topbar-1440')

  const pNarrow = await probeAt(1100, 900, '更窄的窗口')
  check(`更窄窗口：内容区确实变窄了（${pNarrow.innerW} < ${p1440.innerW}）`, pNarrow.innerW < p1440.innerW - 100,
    `${pNarrow.innerW}`)
  for (const [name, b] of [['关闭', pNarrow.close], ['导出', pNarrow.exp], ['Ask', pNarrow.ask]]) {
    check(`窄窗：${name}按钮右缘在窗口内（${b?.right} <= ${pNarrow.innerW}）`, !!b && b.right <= pNarrow.innerW,
      b ? `${b.right} > ${pNarrow.innerW}` : 'missing')
    check(`窄窗：${name}按钮 hitSelf`, !!b && b.hitSelf, b ? b.hit : 'missing')
  }
  await shot(win, 'device-topbar-narrow')
  win.setContentSize(1440, 900)
  await sleep(400)

  // ——————————————————————— [7/7] 关板重开 ———————————————————————
  console.log('\n[7/7] 关板重开：自定义视口 + 取景 + schema 2 全部幸存')
  const beforeClose = read()
  info('关板前版本库', { version: beforeClose.version, schema: beforeClose.schema, node: beforeClose.node })
  check('关板前 schema = 2（版本库）', beforeClose.schema === 2, String(beforeClose.schema))
  check('关板前源码树那份也是 schema 2（保存没降级）', beforeClose.sourceSchema === 2, String(beforeClose.sourceSchema))

  await closeBoard(win)
  // 关掉画板 = 关掉那个 Artifact 标签，落回会话页 —— 必须重新导航回产物库再点卡片。
  await gotoArtifacts(win)
  await openBoardCard(win, boardId)
  const reopened = await waitShot(win, { width: newW, height: docH.wide }, '重开后快照仍是自定义宽度')
  const n5 = reopened.nodes[0]
  info('重开后', {
    size: n5.size,
    fit: n5.fit,
    chip: n5.chipText,
    frame: n5.worldFrame,
    natural: `${n5.img.naturalWidth}×${n5.img.naturalHeight}`,
    objectFit: n5.img.objectFit,
  })
  check('重开后卡头尺寸仍是自定义宽度 × 整页高', n5.size === `${newW}x${docH.wide}`, n5.size)
  check('重开后型号显示为「自定义」（不是退回 iPhone 16 / Desktop）',
    /自定义|Custom/.test(n5.chipText) && !n5.chipText.startsWith(PHONE.label) && !n5.chipText.startsWith(DESKTOP.label),
    n5.chipText)
  check('重开后取景仍是 Fill（显式值穿过 schema 2）', n5.fit === 'fill', n5.fit)
  check('重开后 object-fit 仍是 cover', n5.img.objectFit === 'cover', n5.img.objectFit)
  check(`重开后快照仍是 ${newW}×${docH.wide}（没有退回 frame 尺寸）`,
    n5.img.naturalWidth === newW && n5.img.naturalHeight === docH.wide,
    `${n5.img.naturalWidth}×${n5.img.naturalHeight}`)
  check('重开后画框仍是自定义宽度（frame.w == viewport.w）', Math.abs(n5.worldFrame.w - newW) <= 2, String(n5.worldFrame.w))

  const afterReopen = await waitFor(() => {
    const d = read()
    return d.node && Number(d.node.viewport.w) === newW && d.node.viewport.fit === 'fill' ? d : null
  }, { label: '重开后版本库读数', timeout: 20000, interval: 250 })
  info('重开后版本库', { version: afterReopen.version, schema: afterReopen.schema, viewport: afterReopen.node.viewport })
  check('重开后 schema 仍是 2（版本库）', afterReopen.schema === 2, String(afterReopen.schema))
  check('重开后源码树那份仍是 schema 2', afterReopen.sourceSchema === 2, String(afterReopen.sourceSchema))
  check('重开后 viewport 原样：宽 = 自定义宽度 / 高 = 852 / dpr 1 / capture full',
    Number(afterReopen.node.viewport.w) === newW && Number(afterReopen.node.viewport.h) === PHONE.h
      && Number(afterReopen.node.viewport.dpr) === 1 && afterReopen.node.viewport.capture === 'full',
    JSON.stringify(afterReopen.node.viewport))
  await shot(win, 'device-reopen')

  console.log('\n—— 关键数字 ——')
  info('视口变化', [
    `新节点 iPhone 16: ${PHONE.w}×${PHONE.h}（整页 ${docH.narrow}，frame ${frameWidth(PHONE.w)}×${Math.round(frameWidth(PHONE.w) * docH.narrow / PHONE.w)}）`,
    `换预设 Desktop: ${DESKTOP.w}×${DESKTOP.h}（整页 ${docH.wide}）`,
    `一次撤销: ${undone.node.viewport.w}×${undone.node.viewport.h}`,
    `普通拖手柄: frame ${frameBefore.w} → ${plainFrame.w}，视口仍是 ${plainSaved.node.viewport.w}`,
    `⌥ 拖: frame ${plainFrame.w} → ${altFrame.w}，视口 ${altSaved.node.viewport.w}，整页 ${n4.img.naturalHeight}`,
    `取景: fill → ${nFill.img.objectFit} / responsive → ${nResp.img.objectFit} / 重开 → ${n5.img.objectFit}`,
  ])
  info('版本库', `board v${seeded.board.version} → v${afterReopen.version}，schema=${afterReopen.schema}，sourceSchema=${afterReopen.sourceSchema}`)

  console.log(`\n${fails.length ? '❌' : '✅'} canvas device e2e：${checks - fails.length}/${checks} 通过${fails.length ? `，${fails.length} 失败` : ''}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 前置检查：缺产物就 2（不是断言失败，别让人以为是产品坏了）——

const dataDir = makeTemp('hai-device-e2e-data-')
const ws = makeTemp('hai-device-e2e-ws-')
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
            text: (document.body.innerText || '').slice(0, 1200),
            board: !!document.querySelector('[data-board="1"]'),
            picker: !!document.querySelector('[data-board-picker]'),
            deviceMenu: !!document.querySelector('[data-board-device-menu]'),
            nodes: [...document.querySelectorAll('[data-board-node-id]')].map((el) => ({
              id: el.getAttribute('data-board-node-id'),
              size: el.getAttribute('data-board-node-size'),
              fit: el.getAttribute('data-board-node-fit'),
              state: el.getAttribute('data-board-node-snapshot'),
              chip: (el.querySelector('[data-board-device-trigger="chip"]')?.textContent || '').trim(),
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
