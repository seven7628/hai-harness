// artifact_whiteboard_e2e.cjs —— 结构化白板（whiteboard.json）的 Electron 原生 e2e（**不用 Playwright**）。
//
// 测的是"用户真的能用白板"这条链路：产物卡片 → DOM 白板页（不是 WebContentsView）→
// 拖动 / 缩放 / 就地编辑 / Ask 选区 / 自动保存 → 关掉重开还在，以及**P0 串号回归**
// （A 的迟到保存不许写进 B）。
//
// 为什么不用 Playwright：这条链路的最后一公里是**真鼠标手势**。Electron 主进程自带
// `webContents.sendInputEvent`，事件从 Chromium 的输入管线进入页面（与用户点击同一条路），
// 不需要外部驱动库；Playwright 的 `_electron` 最后仍要回到 `evaluate` 派发 DOM 事件，
// 那测不到 pointer capture、滚轮缩放锚点、双击进入编辑这些"只有真事件才会发生"的行为。
//
// 断言判据全部来自**产品自己的 DOM**（类名 / data-el-id / 内联 style / aria）与**磁盘**
// （<root>/wb-*/whiteboard.json，全局根下），不额外注入测试钩子：
//   · 白板身份：`.wb-page` / `.wb-canvas` 存在，且 embed 视图池里没有这个 srcPath
//     （whiteboard 分支必须走 DOM 编辑器，绝不能悄悄退回 WebContentsView）；
//   · 拖动：卡片 `.wb-el[data-el-id]` 的 inline `style.left/top` 真的变了，
//     并且箭头 `<path d>` 跟着重算（箭头是几何派生，卡片没动它不会变）；
//   · 缩放：`.wb-world` 的 inline `transform` 里的 `scale(...)` 与 `.wb-zoom` 的百分比同时变；
//   · 编辑：双击标题后出现 textarea（就地编辑态），⌘Enter/失焦后卡片文案变化；
//   · Ask：`.wb-ask` 出现、`.wb-ask-chip` 报「已选 2 个」，且**不发请求**（输入为空 → 发送键 disabled）；
//   · 保存：等磁盘上的 whiteboard.json 真的变了（自动保存落盘），再关掉重开。
//
// P0 串号回归（本文件最重要的一段，见 [9/10] / [10/10]）：
//   打开 A → 改一张卡 → **不等保存回执**立刻关闭 → 打开 B
//   期望：B 里是 Beta 文案，一个 Alpha 字样都没有；再关掉重开 B 仍然是 Beta；
//   最后打开 A：刚才那次"关页触发的保存"必须落在 **A**（版本号推进 + 文案在 A 里）。
//   当前实现如果失败，这里只报 ❌ 与复现路径，**不改业务代码** —— 这条用例本身就是
//   Phase 0 修复的验收标准。
//
// 截图（HAI_E2E_SHOTS=<dir>，不设则不写）：whiteboard-open / whiteboard-drag /
// whiteboard-edit / whiteboard-ask / whiteboard-b。截图时刻都紧跟某条断言成立的瞬间。
//
// 用法：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   go build -o desktop/app/dist/hai-bridge ./desktop/bridge        # 仓库根
//   GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-wb-e2e \
//     npm run e2e:artifact-whiteboard:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 桥起不来 / 种子失败）。
const { app } = require('electron')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const art = require('./_artifacts_root.cjs')
const seed = require('./_seed.cjs')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用自己要把 HOME 指到临时数据根（bridge 读写 <HOME>/.go-code）；但 `go` 不该跟着丢
// 模块缓存 —— 否则 e2e 会在离线/弱网机器上卡在 `go: downloading ...`。
// `go run`/`go build` 只出现在 _seed.cjs：构建用真实 HOME（Go 模块缓存），运行用
// 临时 HOME（全局库根 = <dataDir>/.go-code/artifacts）。e2e 自己不再拼 goEnv。

class Precondition extends Error {}
const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

// 视觉验收：设 HAI_E2E_SHOTS=<dir> 时把宿主窗口在关键节点截下来（不依赖 Playwright）。
const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
async function shot(win, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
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

// 软等待：超时返回 null 而不是抛。用于"失败也要继续跑完并留证据"的关键断言（P0 段）。
async function waitSoft(fn, { timeout = 8000, interval = 120 } = {}) {
  try {
    return await waitFor(fn, { timeout, interval })
  } catch {
    return null
  }
}

// 种两块白板（A=Alpha / B=Beta）。id / version / entry 从种子回读 —— 断言的期望值来自
// "版本库里真的有什么"，而不是脚本里再抄一遍。
function seedWhiteboard(ws) {
  try {
    const parsed = seed.run('seed_whiteboard', [ws])
    if (!parsed.a || !parsed.a.id || !parsed.b || !parsed.b.id) throw new Error(`种子没有回两块板：${JSON.stringify(parsed)}`)
    if (!parsed.a.version || !parsed.b.version) throw new Error(`种子没有回版本号：${JSON.stringify(parsed)}`)
    return parsed
  } catch (e) {
    throw new Precondition(`种 whiteboard 产物失败：${e.message}`)
  }
}

// 主进程里没有 Playwright 的 page.evaluate；这就是它的替代：直接问 webContents。
function evalIn(wc, expr) {
  return wc.executeJavaScript(`(async () => { ${expr} })()`, true)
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

function hostDom(win) {
  return (expr) => evalIn(win.webContents, expr)
}

// —— 真鼠标：宿主 DOM ——
// 只发**输入事件**，不调用 el.click()。坐标取元素中心；点之前先 mouseMove（与真人一致，
// 也让 CSS :hover 生效）。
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

// 真双击：第二下必须带 clickCount=2，Chromium 才会合成 dblclick（与真人双击同一条路）。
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
  return { x: px, y: py }
}

// 真拖拽：按下后**逐帧**移动（白板用 requestAnimationFrame 批处理 pointermove，
// 一口气跳到终点只会得到一次 move 事件，测不出"拖动过程"）。最后在终点抬起。
async function realDrag(win, from, to, steps = 8) {
  const wc = win.webContents
  const x1 = Math.round(from.x)
  const y1 = Math.round(from.y)
  const x2 = Math.round(to.x)
  const y2 = Math.round(to.y)
  wc.sendInputEvent({ type: 'mouseMove', x: x1, y: y1 })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: x1, y: y1, button: 'left', clickCount: 1 })
  await sleep(50)
  for (let i = 1; i <= steps; i++) {
    wc.sendInputEvent({
      type: 'mouseMove',
      x: Math.round(x1 + ((x2 - x1) * i) / steps),
      y: Math.round(y1 + ((y2 - y1) * i) / steps),
    })
    await sleep(20)
  }
  wc.sendInputEvent({ type: 'mouseUp', x: x2, y: y2, button: 'left', clickCount: 1 })
  return { x1, y1, x2, y2 }
}

// 真键盘：组合键（⌘Enter / ⌘A ...）。
async function realCombo(win, keyCode, modifiers) {
  win.webContents.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  win.webContents.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
}

async function realKey(win, keyCode) {
  win.webContents.sendInputEvent({ type: 'keyDown', keyCode })
  win.webContents.sendInputEvent({ type: 'keyUp', keyCode })
}

// 真打字：先走 char 事件（Electron 的"输入字符"通道，会经过 Chromium 的编辑管线，
// React 的受控输入照常收到 input 事件）；若这台机器上 char 不进输入框，退回 keyDown/keyUp。
// 返回实际生效的通道，让报告里能看出用的是哪一条。
async function typeInto(win, text, probe) {
  const wc = win.webContents
  for (const ch of text) {
    wc.sendInputEvent({ type: 'char', keyCode: ch })
    await sleep(18)
  }
  await sleep(120)
  if (await probe()) return 'char'
  for (const ch of text) {
    wc.sendInputEvent({ type: 'keyDown', keyCode: ch })
    wc.sendInputEvent({ type: 'keyUp', keyCode: ch })
    await sleep(18)
  }
  await sleep(120)
  return 'keyDown'
}

async function rectOf(win, selector, nth = 0) {
  return await hostDom(win)(`
    const els = [...document.querySelectorAll(${JSON.stringify(selector)})]
    const el = els[${nth}]
    if (!el) return null
    el.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return {
      x: r.left + r.width / 2, y: r.top + r.height / 2,
      w: r.width, h: r.height,
      text: (el.textContent || '').trim().slice(0, 60),
      label: el.getAttribute('aria-label') || el.getAttribute('title') || '',
    }
  `)
}

async function clickEl(win, selector, { nth = 0, label = selector, timeout = 15000 } = {}) {
  const r = await waitFor(() => rectOf(win, selector, nth), { label: `${label} 可点`, timeout })
  const at = await realClick(win, r.x, r.y)
  return { ...r, ...at }
}

// 按 aria-label（或文本）正则找按钮：左栏「产物」/「关闭白板」这类入口的 label 是本地化的，
// 写死中文会在英文环境里点空。找到后仍然用真鼠标点它的中心。
async function rectOfMatch(win, selector, re, attr = 'aria-label') {
  return await hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})]
      .find((x) => re.test(x.getAttribute(${JSON.stringify(attr)}) || ''))
    if (!el) return null
    el.scrollIntoView({ block: 'nearest', inline: 'nearest' })
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return {
      x: r.left + r.width / 2, y: r.top + r.height / 2,
      w: r.width, h: r.height,
      label: el.getAttribute(${JSON.stringify(attr)}) || '',
    }
  `)
}

async function clickMatch(win, selector, re, { label = String(re), attr = 'aria-label', timeout = 15000 } = {}) {
  const r = await waitFor(() => rectOfMatch(win, selector, re, attr), { label: `${label} 可点`, timeout })
  const at = await realClick(win, r.x, r.y)
  return { ...r, ...at }
}

// —— 白板 DOM 快照 ——
// 一次求值拿全：多次往返会读到跨帧的混合状态（拖动/缩放的中间帧）。
function wbState(win) {
  return hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const page = q('.wb-page')
    const world = q('.wb-world')
    const visible = (el) => {
      if (!el) return false
      const r = el.getBoundingClientRect()
      if (!r.width || !r.height) return false
      const st = getComputedStyle(el)
      return st.visibility !== 'hidden' && st.display !== 'none' && Number(st.opacity) > 0.05
    }
    const box = (el) => {
      if (!el) return null
      const r = el.getBoundingClientRect()
      return {
        x: Math.round(r.left), y: Math.round(r.top),
        w: Math.round(r.width), h: Math.round(r.height),
        cx: Math.round(r.left + r.width / 2), cy: Math.round(r.top + r.height / 2),
      }
    }
    const cards = [...document.querySelectorAll('.wb-el[data-el-type="card"]')].map((el) => ({
      id: el.getAttribute('data-el-id') || '',
      title: (el.querySelector('.wb-card-title')?.textContent || '').trim(),
      body: (el.querySelector('.wb-card-body')?.textContent || '').trim(),
      left: el.style.left, top: el.style.top,
      selected: el.classList.contains('is-selected'),
      box: box(el),
    }))
    const arrows = [...document.querySelectorAll('.wb-arrows g[data-arrow-id]')].map((g) => ({
      id: g.getAttribute('data-arrow-id') || '',
      d: g.querySelector('path.wb-arrow')?.getAttribute('d') || '',
      visible: visible(g.querySelector('path.wb-arrow')),
    }))
    const editor = q('.wb-page textarea')
    const kind = q('.wb-page [data-doc-kind]')
    const newCanvasBtn = q('[data-whiteboard-new-canvas]')
    return {
      hasPage: !!page,
      hasCanvas: !!q('.wb-canvas'),
      docKind: kind?.getAttribute('data-doc-kind') || '',
      docKindText: (kind?.textContent || '').trim(),
      docKindVisible: visible(kind),
      newCanvas: newCanvasBtn
        ? {
          text: (newCanvasBtn.innerText || newCanvasBtn.textContent || '').trim(),
          visible: visible(newCanvasBtn),
          disabled: !!newCanvasBtn.disabled,
        }
        : null,
      headTitle: (q('.wb-head-title')?.textContent || '').trim(),
      headSub: (q('.wb-head-sub')?.textContent || '').trim(),
      topbarTitle: (q('.wb-title-text')?.textContent || '').trim(),
      worldInline: world ? world.style.transform : '',
      zoom: (q('.wb-zoom')?.textContent || '').trim(),
      zoomVisible: visible(q('.wb-zoom')),
      toolbarVisible: visible(q('.wb-toolbar')),
      canvas: box(q('.wb-canvas')),
      askOpen: !!q('.wb-ask'),
      askChip: (q('.wb-ask-chip')?.textContent || '').trim(),
      askBtnPressed: q('.wb-ask-btn')?.getAttribute('aria-pressed') || '',
      askSendDisabled: !!q('.wb-ask-send')?.disabled,
      cards,
      arrows,
      selection: document.querySelectorAll('.wb-el.is-selected').length,
      editing: editor ? { tag: editor.tagName, value: editor.value, cls: editor.className } : null,
      status: (q('.wb-status')?.textContent || '').trim(),
      pageText: (page?.innerText || '').slice(0, 2000),
      maximized: q('.right')?.getAttribute('data-maximized') || '',
    }
  `)
}

const cardSel = (id) => `.wb-el[data-el-id="${id}"]`
const cardTitleSel = (id) => `.wb-el[data-el-id="${id}"] .wb-card-title`

function scaleOf(transform) {
  const m = /scale\(([-\d.]+)\)/.exec(String(transform || ''))
  return m ? Number(m[1]) : NaN
}
function pctOf(text) {
  return Number(String(text || '').replace(/[^0-9]/g, '')) || 0
}

// 产物页：退出再进（列表在挂载时刷新 —— 这是拿到最新版本号的唯一可靠方式，
// 与用户"退出来再点进去"看到的一致）。
async function gotoArtifacts(win) {
  const back = await hostDom(win)(`
    const b = document.querySelector('.page-head-back')
    if (!b) return false
    b.click(); return true
  `)
  if (back) await sleep(200)
  try {
    await clickMatch(win, '.nav-item, .rbtn', /产物|Artifacts/, { label: '左栏「产物」' })
  } catch (e) {
    // 真鼠标点不到左栏入口时（最大化覆盖层/收起态动画的偶发时序），退化成一次
    // 程序化 click：导航本身不是本用例的被测行为，产物页之后的打开/编辑/保存才是。
    // 把现场打出来，避免把真正的布局回归藏成"测试自己好了"。
    const info = await hostDom(win)(`
      const re = /产物|Artifacts/
      return [...document.querySelectorAll('.nav-item, .rbtn')].map((x) => {
        const r = x.getBoundingClientRect()
        return {
          label: x.getAttribute('aria-label') || '',
          text: (x.textContent || '').trim().slice(0, 20),
          cls: x.className,
          x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height),
        }
      }).filter((x) => re.test(x.label) || re.test(x.text))
    `)
    console.warn(`[nav] 真鼠标点「产物」失败（${e.message}），现场 ${JSON.stringify(info)}；改用程序化 click`)
    const clicked = await hostDom(win)(`
      const re = /产物|Artifacts/
      const el = [...document.querySelectorAll('.nav-item, .rbtn')]
        .find((x) => re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
      if (!el) return false
      el.click(); return true
    `)
    if (!clicked) throw e
  }
  await waitFor(() => hostDom(win)(`return document.querySelectorAll('.art-card[data-artifact-id]').length > 0`), {
    label: '产物卡片',
    timeout: 30000,
  })
}

async function cardVersion(win, id) {
  return await hostDom(win)(`
    const c = document.querySelector(${JSON.stringify(`.art-card[data-artifact-id="${id}"]`)})
    if (!c) return 0
    const t = c.querySelector('.art-badge.ver')?.textContent || ''
    return Number(t.replace(/[^0-9]/g, '')) || 0
  `)
}

// 等某张卡片的版本推进到 min：列表可能是在发布之前拉的，所以每轮都**重新进页**再读，
// 而不是在一个不会自动刷新的列表上干等。
async function waitCardVersion(win, id, min, { label = `卡片 ${id} 版本 >= v${min}`, timeout = 40000 } = {}) {
  const end = Date.now() + timeout
  let last = 0
  while (Date.now() < end) {
    await gotoArtifacts(win)
    last = await cardVersion(win, id)
    if (last >= min) return last
    await sleep(300)
  }
  throw new Error(`等待超时：${label}（当前 v${last}）`)
}

async function openCard(win, id, label) {
  const at = await clickEl(win, `.art-card[data-artifact-id="${id}"]`, { label: `${label} 产物卡片`, timeout: 30000 })
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.wb-page .wb-canvas')`), {
    label: `${label} 白板页（.wb-page/.wb-canvas）`,
    timeout: 30000,
  })
  return at
}

// 关闭白板：顶栏最后一个图标按钮，label 随语言变（关闭白板 / Close whiteboard）。
async function closeWhiteboard(win, label = '关闭白板') {
  await clickMatch(win, '.wb-topbar-actions button', /关闭白板|Close whiteboard/, { label })
  await waitFor(() => hostDom(win)(`return !document.querySelector('.wb-page')`), {
    label: `${label} 后白板页消失`,
    timeout: 15000,
  })
}

// 点画布空白处：清选区（tool=select 的 pointerdown 就会 clearSelection），
// 也是"提交就地编辑"的失焦兜底。落点取左下角 —— 工具条居中、缩放钮在右下，都不挡。
async function clickCanvasEmpty(win) {
  const st = await wbState(win)
  const c = st.canvas
  if (!c) throw new Error('点空白失败：画布不存在')
  return await realClick(win, c.x + 40, c.y + c.h - 100)
}

// 双击卡片标题进入就地编辑（真双击 → textarea）。
async function startEdit(win, id, label) {
  const t = await waitFor(() => rectOf(win, cardTitleSel(id)), { label: `${label} 标题可点`, timeout: 15000 })
  await realDoubleClick(win, t.x, t.y)
  const ed = await waitSoft(() => hostDom(win)(`
    const ta = document.querySelector('.wb-page textarea')
    if (!ta) return null
    return { tag: ta.tagName, value: ta.value, cls: ta.className, focused: document.activeElement === ta }
  `), { timeout: 6000 })
  return { ...t, editor: ed }
}

// 提交就地编辑：先 ⌘Enter（InlineEditor 的提交键），不行再 Ctrl+Enter，最后点空白失焦。
async function commitEdit(win) {
  const gone = () => hostDom(win)(`return !document.querySelector('.wb-page textarea')`)
  await realCombo(win, 'Return', ['meta'])
  if (await waitSoft(gone, { timeout: 1500 })) return 'meta+Enter'
  await realCombo(win, 'Return', ['control'])
  if (await waitSoft(gone, { timeout: 1500 })) return 'ctrl+Enter'
  const st = await wbState(win)
  const c = st.canvas
  if (!c) throw new Error('提交编辑失败：画布不见了')
  await realClick(win, c.x + 40, c.y + c.h - 100)
  if (await waitSoft(gone, { timeout: 3000 })) return 'blur'
  throw new Error('提交编辑失败：⌘Enter / Ctrl+Enter / 失焦都没退出编辑态')
}

// 磁盘上的场景文件（自动保存的落点）：源码在全局根下，`<root>/<slug>/whiteboard.json`。
// 工作区里既没有 `artifacts/` 也没有 `.artifacts/`，这里也就没有 ws 参数可传。
function sceneFile(root, entry) {
  return art.sourcePath(root, entry)
}
function fileHas(p, needle) {
  try {
    return fs.readFileSync(p, 'utf8').includes(needle)
  } catch {
    return false
  }
}

// 前置产物自检：缺东西时给一句能照做的提示（退出码 2），而不是让 e2e 在
// "桥起不来"上耗到超时。
function assertPrereqs() {
  const missing = []
  if (!fs.existsSync(path.join(APP, 'dist', 'index.html'))) missing.push('dist/index.html（npx vite build）')
  if (!fs.existsSync(path.join(APP, 'dist-electron', 'main.js'))) missing.push('dist-electron/main.js（npm run build:electron）')
  // main.ts 的解析顺序：GO_CODE_DESKTOP_BIN（存在才用）→ dist/hai-bridge。
  const bins = [process.env.GO_CODE_DESKTOP_BIN, path.join(APP, 'dist', 'hai-bridge')].filter(Boolean)
  if (!bins.some((p) => fs.existsSync(p))) missing.push('dist/hai-bridge（go build -o desktop/app/dist/hai-bridge ./desktop/bridge）')
  if (missing.length) throw new Precondition(`前置产物缺失：${missing.join('；')}`)
}

async function run(win) {
  assertPrereqs()
  const ROOT = art.root()
  check('全局库根在临时 HOME 下', ROOT === path.join(dataDir, '.go-code', 'artifacts'), ROOT)
  const seeded = seedWhiteboard(ws)
  const A = seeded.a
  const B = seeded.b
  const fileA = sceneFile(ROOT, A.entry)
  const fileB = sceneFile(ROOT, B.entry)
  check('两个白板源码都在全局根下、工作区里没有旧产物库',
    fs.existsSync(fileA) && fs.existsSync(fileB)
    && !fs.existsSync(path.join(ws, 'artifacts')) && !fs.existsSync(path.join(ws, '.artifacts')),
    `${fileA} / ${ws}`)
  console.log('\n[1/10] 种两块 whiteboard 产物 + 启动真应用')
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · A ${A.id} v${A.version} entry=${A.entry}`)
  console.log(`  · B ${B.id} v${B.version} entry=${B.entry}`)
  check('种子回了两块不同的产物（id 不同）', A.id !== B.id, JSON.stringify([A.id, B.id]))
  check('A 入口是 wb-a/whiteboard.json（全局相对，无 artifacts/ 前缀）', A.entry === 'wb-a/whiteboard.json', A.entry)
  check('B 入口是 wb-b/whiteboard.json（全局相对，无 artifacts/ 前缀）', B.entry === 'wb-b/whiteboard.json', B.entry)
  check('A 场景文件里有 Alpha 文案', fileHas(fileA, 'Alpha 白板') && fileHas(fileA, 'A1'), fileA)
  check('B 场景文件里有 Beta 文案', fileHas(fileB, 'Beta 白板') && fileHas(fileB, 'B1'), fileB)

  await waitForLoad(win)
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }

  console.log('\n[2/10] 注入工作区并重启渲染层')
  const projects = JSON.stringify({ paths: [ws], active: ws })
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(projects)}); return true`)
  await win.webContents.reload()
  const shell = await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), {
    label: '应用壳（.new-session-btn）',
  })
  check('应用进入工作区（不是 BootScreen）', shell === true)
  const clickedNew = await hostDom(win)(`
    const b = document.querySelector('.new-session-btn')
    if (!b) return false
    b.click(); return true
  `)
  check('点「新建会话」', clickedNew === true)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.session-item.active')`), {
    label: '活跃会话',
    timeout: 40000,
  })

  console.log('\n[3/10] 真鼠标：产物页 → A 卡片 → DOM 白板')
  await gotoArtifacts(win)
  const ids = await hostDom(win)(`
    return [...document.querySelectorAll('.art-card[data-artifact-id]')].map((c) => c.getAttribute('data-artifact-id'))
  `)
  check('产物页列出两块白板', ids.includes(A.id) && ids.includes(B.id), JSON.stringify(ids))
  const openedAt = await openCard(win, A.id, 'A')
  console.log(`  · A 卡片 @ (${openedAt.x}, ${openedAt.y})`)
  const first = await waitFor(async () => {
    const st = await wbState(win)
    return st.cards.length === 3 && st.headTitle === 'Alpha 白板' ? st : null
  }, { label: 'A 的场景渲染（3 张卡 + 标题）', timeout: 30000 })
  check('打开的是 DOM 白板页（.wb-page + .wb-canvas）', first.hasPage && first.hasCanvas)
  // whiteboard 分支必须走 DOM 编辑器：视图池里不该有它的 WebContentsView。
  let embedTargets = null
  try {
    const m = require(path.join(APP, 'dist-electron', 'embed.js'))
    embedTargets = m.embedStatus().targets.filter((t) => String(t.srcPath || '').startsWith(`artifact:${A.id}`))
  } catch (e) {
    console.log(`  · WebContentsView 探针不可用（${e.message}）—— 只按 DOM 判据`)
  }
  if (embedTargets) check('whiteboard 分支没有建 WebContentsView', embedTargets.length === 0, JSON.stringify(embedTargets))
  check('右栏进入最大化（白板整页形态）', first.maximized === '1', first.maximized)
  check('标题是 Alpha 白板（不是上一块板的残留）', first.headTitle === 'Alpha 白板', first.headTitle)
  check('顶栏标题也是 Alpha 白板', first.topbarTitle === 'Alpha 白板', first.topbarTitle)
  check('3 张卡片都在（a1/a2/a3）',
    ['a1', 'a2', 'a3'].every((id) => first.cards.some((c) => c.id === id)),
    JSON.stringify(first.cards.map((c) => c.id)))
  check('卡片文案是 A1/A2/A3',
    JSON.stringify(first.cards.map((c) => c.title)) === JSON.stringify(['A1', 'A2', 'A3']),
    JSON.stringify(first.cards.map((c) => c.title)))
  check('箭头 SVG 存在（1 条，且路径有 d）',
    first.arrows.length === 1 && /^M[-\d.]+ [-\d.]+ L[-\d.]+ [-\d.]+$/.test(first.arrows[0].d), JSON.stringify(first.arrows))
  check('工具条 .wb-toolbar 可见', first.toolbarVisible === true)
  check('缩放 .wb-zoom 可见', first.zoomVisible === true, first.zoom)
  check('初始缩放是 100%（场景自带 viewport，打开不 fit）', pctOf(first.zoom) === 100, first.zoom)
  // 类型辨识（本次修复的主线）：白板页必须自己说清"我是白板"，并在顶栏给出一条**看得见
  // 文字**的「新建画布」入口 —— 用户此前把它当成画布，于是既找不到新建画布、也找不到
  // 「从产物添加」（白板本来就不支持产物节点）。判据只读产品自己的 DOM 钩子。
  check('顶栏有类型标识且 data-doc-kind=whiteboard',
    first.docKind === 'whiteboard' && first.docKindVisible === true,
    JSON.stringify({ kind: first.docKind, text: first.docKindText, visible: first.docKindVisible }))
  check('类型标识写的是「白板」（不是画布）', /白板|Whiteboard/i.test(first.docKindText), first.docKindText)
  check('顶栏有带文字的「新建画布」按钮',
    !!first.newCanvas && first.newCanvas.visible && /新建画布|New canvas/i.test(first.newCanvas.text),
    JSON.stringify(first.newCanvas))
  await shot(win, 'whiteboard-open')

  console.log('\n[4/10] 真鼠标拖动卡片')
  const before = await wbState(win)
  const dragCard = before.cards.find((c) => c.id === 'a2')
  const arrowBefore = before.arrows[0].d
  const dxScreen = 150
  const dyScreen = 60
  const moved = await realDrag(win, { x: dragCard.box.cx, y: dragCard.box.cy },
    { x: dragCard.box.cx + dxScreen, y: dragCard.box.cy + dyScreen })
  console.log(`  · 拖动 (${moved.x1},${moved.y1}) → (${moved.x2},${moved.y2})`)
  const afterDrag = await waitFor(async () => {
    const st = await wbState(win)
    const c = st.cards.find((x) => x.id === 'a2')
    return c && (c.left !== dragCard.left || c.top !== dragCard.top) ? st : null
  }, { label: 'a2 位置变化', timeout: 10000 })
  const a2 = afterDrag.cards.find((c) => c.id === 'a2')
  const ddx = parseFloat(a2.left) - parseFloat(dragCard.left)
  const ddy = parseFloat(a2.top) - parseFloat(dragCard.top)
  console.log(`  · a2 left/top ${dragCard.left}/${dragCard.top} → ${a2.left}/${a2.top}（Δ ${ddx},${ddy} 世界坐标）`)
  check('拖动后 a2 的 style.left/top 变化', a2.left !== dragCard.left || a2.top !== dragCard.top,
    JSON.stringify({ before: [dragCard.left, dragCard.top], after: [a2.left, a2.top] }))
  check('位移量与鼠标位移一致（k=1，±12px）', Math.abs(ddx - dxScreen) <= 12 && Math.abs(ddy - dyScreen) <= 12,
    JSON.stringify({ ddx, ddy }))
  check('拖动后箭头仍然存在', afterDrag.arrows.length === 1, JSON.stringify(afterDrag.arrows))
  check('箭头路径跟着重算（端点取自元素边缘）', afterDrag.arrows[0].d !== arrowBefore,
    JSON.stringify({ before: arrowBefore, after: afterDrag.arrows[0].d }))
  check('拖动只动了一张卡（其余两张原地）',
    afterDrag.cards.filter((c) => c.id !== 'a2').every((c) => {
      const b = before.cards.find((x) => x.id === c.id)
      return b && c.left === b.left && c.top === b.top
    }),
    JSON.stringify(afterDrag.cards.map((c) => `${c.id}:${c.left},${c.top}`)))
  await shot(win, 'whiteboard-drag')

  console.log('\n[5/10] Ctrl+滚轮在卡片中心缩放')
  const beforeZoom = await wbState(win)
  const zoomCard = beforeZoom.cards.find((c) => c.id === 'a1')
  const zoomAt = { x: zoomCard.box.cx, y: zoomCard.box.cy }
  const wc = win.webContents
  // 只读探针：记一次页面**真实收到**的 wheel 事件（不参与缩放逻辑，用完就摘）。
  // 为什么需要它：Electron sendInputEvent 的 `deltaY` 与 DOM `wheel.deltaY` 的符号在不同
  // 平台/滚动设置下会相反（本机实测：发 -120，页面收到 +120 → 缩小）。断言必须落在产品
  // 语义"往放大方向滚就放大"上，而不是落在某个平台的符号约定上；业务缩放公式一行不动。
  await hostDom(win)(`
    const cv = document.querySelector('.wb-canvas')
    window.__wbWheel = null
    window.__wbWheelOff = () => cv.removeEventListener('wheel', onWheel, { capture: true })
    function onWheel(e) {
      if (!window.__wbWheel) window.__wbWheel = { deltaY: e.deltaY, deltaX: e.deltaX, ctrlKey: !!e.ctrlKey, metaKey: !!e.metaKey }
    }
    cv.addEventListener('wheel', onWheel, { capture: true })
    return true
  `)
  const wheel = async (deltaY) => {
    wc.sendInputEvent({ type: 'mouseMove', x: Math.round(zoomAt.x), y: Math.round(zoomAt.y) })
    await sleep(80)
    wc.sendInputEvent({
      type: 'mouseWheel', x: Math.round(zoomAt.x), y: Math.round(zoomAt.y),
      deltaX: 0, deltaY, modifiers: ['control'],
    })
  }
  const scaleChangedFrom = (base) => waitSoft(async () => {
    const st = await wbState(win)
    return Math.abs(scaleOf(st.worldInline) - base) > 0.02 ? st : null
  }, { timeout: 3000 })
  const scale0 = scaleOf(beforeZoom.worldInline)
  const pct0 = pctOf(beforeZoom.zoom)

  // ① 探一次：页面收到的 deltaY 符号 + ctrlKey 是否到位。
  await wheel(-120)
  let probe = await waitSoft(() => hostDom(win)(`return window.__wbWheel`), { timeout: 4000 })
  let z1 = await scaleChangedFrom(scale0)
  if (!z1) {
    // 有些平台只认显式 canScroll；补一次更明显的滚动量再判断。
    wc.sendInputEvent({
      type: 'mouseWheel', x: Math.round(zoomAt.x), y: Math.round(zoomAt.y),
      deltaX: 0, deltaY: -240, modifiers: ['control'], canScroll: true,
    })
    probe = probe || (await waitSoft(() => hostDom(win)(`return window.__wbWheel`), { timeout: 3000 }))
    z1 = await scaleChangedFrom(scale0)
  }
  const scale1 = z1 ? scaleOf(z1.worldInline) : scaleOf((await wbState(win)).worldInline)
  const pct1 = z1 ? pctOf(z1.zoom) : pctOf((await wbState(win)).zoom)
  console.log(`  · 发 deltaY=-120 → 页面收到 wheel.deltaY=${probe ? probe.deltaY : '?'} ctrlKey=${probe ? probe.ctrlKey : '?'}`
    + `；scale ${scale0} → ${scale1}，缩放 ${pct0}% → ${pct1}%`)
  check('.wb-world 的 transform 含 scale(...)', /scale\(/.test(beforeZoom.worldInline), beforeZoom.worldInline)
  check('Ctrl 修饰键到了页面（wheel.ctrlKey=true）', !!probe && probe.ctrlKey === true, JSON.stringify(probe))
  check('Ctrl+滚轮改变了世界层缩放', Math.abs(scale1 - scale0) > 0.02, JSON.stringify({ scale0, scale1 }))
  check('缩放百分比跟着变', pct1 !== pct0, JSON.stringify({ pct0, pct1 }))

  // ② 按"放大"方向再滚一次：想让页面收到负的 deltaY，就把发送符号翻过来。
  const inDelta = probe && probe.deltaY > 0 ? 120 : -120
  await wheel(inDelta)
  const z2 = await waitSoft(async () => {
    const st = await wbState(win)
    return scaleOf(st.worldInline) > scale1 + 0.02 ? st : null
  }, { timeout: 3000 })
  const scale2 = z2 ? scaleOf(z2.worldInline) : scaleOf((await wbState(win)).worldInline)
  const pct2 = z2 ? pctOf(z2.zoom) : pctOf((await wbState(win)).zoom)
  console.log(`  · 发 deltaY=${inDelta}（页面语义 = 放大方向）→ scale ${scale1} → ${scale2}，缩放 ${pct1}% → ${pct2}%`)
  check('Ctrl+滚轮往放大方向滚会放大世界层', scale2 > scale1 + 0.02, JSON.stringify({ scale1, scale2 }))
  check('缩放百分比跟着变大', pct2 > pct1, JSON.stringify({ pct1, pct2 }))
  check('缩放后 3 张卡片还在', (z2 || (await wbState(win))).cards.length === 3)
  await hostDom(win)(`window.__wbWheelOff(); delete window.__wbWheel; return true`)

  console.log('\n[6/10] 双击标题 → 就地编辑 → ⌘Enter 提交')
  const edit = await startEdit(win, 'a1', 'a1')
  console.log(`  · 双击标题 @ (${edit.x}, ${edit.y})`)
  check('双击标题出现 textarea（编辑态）', !!edit.editor && edit.editor.tag === 'TEXTAREA',
    JSON.stringify(edit.editor))
  check('textarea 聚焦（可以直接打字）', !!edit.editor && edit.editor.focused === true, JSON.stringify(edit.editor))
  check('编辑框里是原标题 A1', !!edit.editor && edit.editor.value === 'A1', edit.editor && edit.editor.value)
  const typed = await typeInto(win, ' EDIT', async () => {
    const st = await wbState(win)
    return !!st.editing && st.editing.value.includes('EDIT')
  })
  console.log(`  · 打字通道 ${typed}`)
  const typedState = await wbState(win)
  check('输入的新文案进了编辑框', !!typedState.editing && typedState.editing.value.includes('EDIT'),
    JSON.stringify(typedState.editing))
  const how = await commitEdit(win)
  console.log(`  · 提交方式 ${how}`)
  const edited = await waitFor(async () => {
    const st = await wbState(win)
    const c = st.cards.find((x) => x.id === 'a1')
    return c && c.title.includes('EDIT') && !st.editing ? st : null
  }, { label: 'a1 文案更新', timeout: 8000 })
  const a1Title = edited.cards.find((c) => c.id === 'a1').title
  console.log(`  · a1 标题 ${JSON.stringify(a1Title)}`)
  check('提交后卡片文案变成 "A1 EDIT"', a1Title === 'A1 EDIT', a1Title)
  check('提交后编辑框消失', edited.editing === null, JSON.stringify(edited.editing))
  check('编辑没有破坏其它卡片', edited.cards.length === 3, JSON.stringify(edited.cards.map((c) => c.id)))
  await shot(win, 'whiteboard-edit')

  console.log('\n[7/10] Ask 输入条 + Shift 多选（只验 UI 上下文，不调模型）')
  // 先点空白清选区：拖动/双击都会留下选区，不清掉 chip 就不是"整块白板"了。
  await clickCanvasEmpty(win)
  const cleared = await waitFor(async () => {
    const st = await wbState(win)
    return st.selection === 0 ? st : null
  }, { label: '空白处点击清空选区', timeout: 8000 })
  check('点画布空白清空选区', cleared.selection === 0, String(cleared.selection))
  await clickEl(win, '.wb-ask-btn', { label: 'Ask 按钮' })
  const ask = await waitFor(async () => {
    const st = await wbState(win)
    return st.askOpen ? st : null
  }, { label: 'Ask 输入条出现', timeout: 10000 })
  check('点 .wb-ask-btn 出现 .wb-ask 输入条', ask.askOpen === true)
  check('Ask 按钮 aria-pressed=true', ask.askBtnPressed === 'true', ask.askBtnPressed)
  check('没选元素时 chip 说"整块白板"', /整块白板|whole board/.test(ask.askChip), ask.askChip)
  check('发送键是禁用的（没输入就不会发请求）', ask.askSendDisabled === true)
  // 选中两张卡：普通点击 a2，Shift+点击 a3。
  const s2 = await wbState(win)
  const c2 = s2.cards.find((c) => c.id === 'a2').box
  const c3 = s2.cards.find((c) => c.id === 'a3').box
  await realClick(win, c2.cx, c2.cy)
  await sleep(150)
  const one = await wbState(win)
  check('点 a2 选中 1 个', one.selection === 1, String(one.selection))
  const wc2 = win.webContents
  wc2.sendInputEvent({ type: 'mouseMove', x: Math.round(c3.cx), y: Math.round(c3.cy) })
  await sleep(60)
  wc2.sendInputEvent({ type: 'mouseDown', x: Math.round(c3.cx), y: Math.round(c3.cy), button: 'left', clickCount: 1, modifiers: ['shift'] })
  wc2.sendInputEvent({ type: 'mouseUp', x: Math.round(c3.cx), y: Math.round(c3.cy), button: 'left', clickCount: 1, modifiers: ['shift'] })
  const two = await waitFor(async () => {
    const st = await wbState(win)
    return st.selection === 2 ? st : null
  }, { label: 'Shift+点击选中 2 个', timeout: 8000 })
  check('Shift+点击 a3 后选中 2 个', two.selection === 2, String(two.selection))
  check('Ask chip 报「已选 2 个」', /已选 2 个|2 selected/.test(two.askChip), two.askChip)
  check('Ask chip 带元素类型（卡片）', /卡片|card/.test(two.askChip), two.askChip)
  check('Ask 输入框存在且为空（没有真的发问）',
    (await hostDom(win)(`const t = document.querySelector('.wb-ask-input'); return !!t && t.value === ''`)) === true)
  check('仍然没有发出请求（发送键 disabled）', two.askSendDisabled === true)
  await shot(win, 'whiteboard-ask')
  // 收起输入条，回到干净状态继续后面的保存用例。
  await clickEl(win, '.wb-ask .wb-ico-btn', { label: 'Ask 关闭' })
  await waitFor(() => hostDom(win)(`return !document.querySelector('.wb-ask')`), { label: 'Ask 收起', timeout: 8000 })

  console.log('\n[8/10] 自动保存（落盘）→ 关闭 → 回产物页 → 重开 A')
  const saveEdit = await startEdit(win, 'a3', 'a3')
  check('a3 进入编辑态', !!saveEdit.editor)
  await typeInto(win, ' SAVED', async () => {
    const st = await wbState(win)
    return !!st.editing && st.editing.value.includes('SAVED')
  })
  await commitEdit(win)
  const savedInDom = await waitFor(async () => {
    const st = await wbState(win)
    const c = st.cards.find((x) => x.id === 'a3')
    return c && c.title.includes('SAVED') ? st : null
  }, { label: 'a3 文案更新（保存前）', timeout: 8000 })
  check('a3 文案变成 A3 SAVED', savedInDom.cards.find((c) => c.id === 'a3').title === 'A3 SAVED',
    savedInDom.cards.find((c) => c.id === 'a3').title)
  // 自动保存（1200ms 去抖 + 桥写盘）：等**磁盘**上的 whiteboard.json 真的变了。
  const wrote = await waitSoft(() => fileHas(fileA, 'A3 SAVED'), { timeout: 20000, interval: 250 })
  check('自动保存把新文案写进了 <root>/wb-a/whiteboard.json', wrote === true, fileA)
  await closeWhiteboard(win)
  const vA = await waitCardVersion(win, A.id, 2, { label: 'A 卡片版本 >= v2（保存产生了新版本）' })
  console.log(`  · A 现在 v${vA}`)
  check('A 的卡片版本推进到 v2+', vA >= 2, String(vA))
  await openCard(win, A.id, 'A（重开）')
  const reopened = await waitFor(async () => {
    const st = await wbState(win)
    return st.headTitle === 'Alpha 白板' && st.cards.length === 3 ? st : null
  }, { label: 'A 重开后场景就位', timeout: 30000 })
  check('重开 A 标题仍是 Alpha 白板', reopened.headTitle === 'Alpha 白板', reopened.headTitle)
  check('重开 A 后 a1 的编辑还在', reopened.cards.find((c) => c.id === 'a1').title === 'A1 EDIT',
    reopened.cards.find((c) => c.id === 'a1').title)
  check('重开 A 后 a3 的自动保存文案还在', reopened.cards.find((c) => c.id === 'a3').title === 'A3 SAVED',
    reopened.cards.find((c) => c.id === 'a3').title)
  check('重开 A 后箭头还在', reopened.arrows.length === 1, JSON.stringify(reopened.arrows))

  console.log('\n[9/10] P0 串号回归：改 A → 不等保存立刻关 → 打开 B')
  // 关闭按钮的坐标提前算好：提交之后只发输入事件，把"编辑 → 关闭"压到去抖窗口内。
  const closeAt = await rectOfMatch(win, '.wb-topbar-actions button', /关闭白板|Close whiteboard/)
  if (!closeAt) throw new Error('找不到关闭白板按钮')
  const p0Edit = await startEdit(win, 'a2', 'a2')
  check('a2 进入编辑态（P0 用例）', !!p0Edit.editor)
  await typeInto(win, ' P0', async () => {
    const st = await wbState(win)
    return !!st.editing && st.editing.value.includes('P0')
  })
  const t0 = Date.now()
  await realCombo(win, 'Return', ['meta'])
  const committed = await waitSoft(async () => {
    const st = await wbState(win)
    const c = st.cards.find((x) => x.id === 'a2')
    return c && c.title.includes('P0') && !st.editing ? st : null
  }, { timeout: 2000, interval: 25 })
  check('a2 文案已提交（A2 P0）', !!committed && committed.cards.find((c) => c.id === 'a2').title === 'A2 P0',
    committed && committed.cards.find((c) => c.id === 'a2').title)
  // 立刻关闭：不等保存回执，也不等去抖。
  await realClick(win, closeAt.x, closeAt.y)
  const closeMs = Date.now() - t0
  await waitFor(() => hostDom(win)(`return !document.querySelector('.wb-page')`), { label: 'A 立刻关闭', timeout: 15000 })
  console.log(`  · 提交 → 关闭用时 ${closeMs}ms（去抖 ${1200}ms）`)
  check('在 1.2s 去抖窗口内关闭（保存由"关页"触发，不等回执）', closeMs < 1200, `${closeMs}ms`)
  const aBeforeB = await wbState(win)
  check('关闭后白板页已卸载', aBeforeB.hasPage === false)

  await gotoArtifacts(win)
  await openCard(win, B.id, 'B')
  const beta = await waitSoft(async () => {
    const st = await wbState(win)
    return st.headTitle === 'Beta 白板' && st.cards.length === 3 ? st : null
  }, { timeout: 20000 })
  const betaState = beta || (await wbState(win))
  console.log(`  · B 标题 ${JSON.stringify(betaState.headTitle)} 卡片 ${JSON.stringify(betaState.cards.map((c) => c.title))}`)
  check('P0：B 打开后标题是 Beta 白板（不是 A 的 Alpha）', betaState.headTitle === 'Beta 白板', betaState.headTitle)
  check('P0：B 的 3 张卡是 B1/B2/B3',
    JSON.stringify(betaState.cards.map((c) => c.title)) === JSON.stringify(['B1', 'B2', 'B3']),
    JSON.stringify(betaState.cards.map((c) => c.title)))
  check('P0：B 的元素 id 是 b1/b2/b3',
    JSON.stringify(betaState.cards.map((c) => c.id).sort()) === JSON.stringify(['b1', 'b2', 'b3']),
    JSON.stringify(betaState.cards.map((c) => c.id)))
  check('P0：B 的页面上没有任何 Alpha 文案（含 EDIT/P0 残留）',
    !/Alpha|A1|A2|A3|EDIT|P0/.test(betaState.pageText), betaState.pageText.slice(0, 200))
  check('P0：B 的副标题是 Beta 的', /Beta only/.test(betaState.headSub), betaState.headSub)
  check('P0：B 的箭头是 b-arrow',
    betaState.arrows.length === 1 && betaState.arrows[0].id === 'b-arrow', JSON.stringify(betaState.arrows))
  await shot(win, 'whiteboard-b')

  console.log('\n[10/10] B 关掉重开仍是 Beta；A 的那次迟到保存落在 A')
  await closeWhiteboard(win)
  await gotoArtifacts(win)
  await openCard(win, B.id, 'B（重开）')
  const beta2 = await waitSoft(async () => {
    const st = await wbState(win)
    return st.headTitle === 'Beta 白板' && st.cards.length === 3 ? st : null
  }, { timeout: 20000 })
  const beta2State = beta2 || (await wbState(win))
  check('重开 B 标题仍是 Beta 白板', beta2State.headTitle === 'Beta 白板', beta2State.headTitle)
  check('重开 B 卡片仍是 B1/B2/B3',
    JSON.stringify(beta2State.cards.map((c) => c.title)) === JSON.stringify(['B1', 'B2', 'B3']),
    JSON.stringify(beta2State.cards.map((c) => c.title)))
  check('重开 B 仍然没有 Alpha 文案（B 没有被 A 覆盖）',
    !/Alpha|A1|A2|A3|EDIT|P0/.test(beta2State.pageText), beta2State.pageText.slice(0, 200))
  await closeWhiteboard(win)

  // A 的那次"关页触发保存"必须落在 A：版本推进 + 文案在 A 里。
  const vA2 = await waitCardVersion(win, A.id, vA + 1, { label: `A 卡片版本 > v${vA}（关页保存产生的新版本）` })
  console.log(`  · A 现在 v${vA2}`)
  check('A 的版本推进了（关页触发的保存真的发布了）', vA2 > vA, JSON.stringify({ before: vA, after: vA2 }))
  await openCard(win, A.id, 'A（P0 后重开）')
  const alphaBack = await waitFor(async () => {
    const st = await wbState(win)
    return st.headTitle === 'Alpha 白板' && st.cards.length === 3 ? st : null
  }, { label: 'A 重开后场景就位', timeout: 30000 })
  check('A 仍是 Alpha 白板', alphaBack.headTitle === 'Alpha 白板', alphaBack.headTitle)
  check('P0：A 的迟到保存写进了 A（a2 = A2 P0）',
    alphaBack.cards.find((c) => c.id === 'a2').title === 'A2 P0',
    JSON.stringify(alphaBack.cards.map((c) => `${c.id}:${c.title}`)))
  check('A 的其它编辑都还在（a1 = A1 EDIT / a3 = A3 SAVED）',
    alphaBack.cards.find((c) => c.id === 'a1').title === 'A1 EDIT'
      && alphaBack.cards.find((c) => c.id === 'a3').title === 'A3 SAVED',
    JSON.stringify(alphaBack.cards.map((c) => `${c.id}:${c.title}`)))
  check('A 的磁盘场景也含 P0 文案（写的是 wb-a 那个文件）', fileHas(fileA, 'A2 P0'), fileA)
  check('B 的磁盘场景没被污染（不含 Alpha/P0）', !fileHas(fileB, 'Alpha') && !fileHas(fileB, 'P0'), fileB)

  // [11] 白板 →「新建画布」→ 一块空白 Board。放在**最后**跑：它会新建产物并离开白板页，
  // 前面那些白板断言（场景 / 保存 / 串号）都不该被它影响。
  //
  // 判据同样是产品自己的 DOM：
  //   · 离开白板页 = `.wb-page` 变成 `.board-page`（同一套外壳，靠 data-board 分辨）；
  //   · 「新板是空的」= 板上没有任何节点钩子（data-board-node-id / data-el-id）；
  //   · 就绪探针用顶栏「从产物添加」的 disabled —— 它等于 store 的 ready，
  //     不读它就会在 loading 的第一帧里"空板"通过（假绿）。
  console.log('\n[11] 白板顶栏「新建画布」→ 空白 Board（不把当前白板塞成节点）')
  const canvasEntry = await wbState(win)
  check('新建画布前仍在白板页', canvasEntry.hasPage === true && canvasEntry.docKind === 'whiteboard')
  await clickEl(win, '[data-whiteboard-new-canvas]', { label: '白板顶栏「新建画布」' })
  const freshBoard = await waitFor(() => hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const page = q('.board-page')
    if (!page) return null
    const add = q('[data-board-add-artifact]')
    // ready 之前 add-artifact 是 disabled：等它可用 = 文档真的加载完了。
    if (!add || add.disabled) return null
    const kind = q('.board-page [data-doc-kind]')
    const nodes = [...document.querySelectorAll('.board-page [data-board-node-id], .board-page .wb-el[data-el-id]')]
    return {
      hasBoardPage: true,
      docKind: kind?.getAttribute('data-doc-kind') || '',
      docKindText: (kind?.textContent || '').trim(),
      addArtifactText: (add.innerText || add.textContent || '').trim(),
      nodes: nodes.length,
      nodeIds: nodes.map((el) => el.getAttribute('data-board-node-id') || el.getAttribute('data-el-id') || ''),
      whiteboardGone: !q('.wb-page:not(.board-page)'),
      title: (q('.board-page .wb-title-text, .board-page [data-field="title"]')?.textContent || '').trim(),
    }
  `), { label: '新建画布后进入 Board 页且文档就绪', timeout: 30000 })
  check('点「新建画布」后进入的是 Board 页（不是留在白板）',
    freshBoard.hasBoardPage === true && freshBoard.whiteboardGone === true,
    JSON.stringify({ board: freshBoard.hasBoardPage, wbGone: freshBoard.whiteboardGone }))
  check('新板顶栏类型标识是 board', freshBoard.docKind === 'board',
    JSON.stringify({ kind: freshBoard.docKind, text: freshBoard.docKindText }))
  check('新画布是空白的（0 个节点，当前白板没有被塞成节点）',
    freshBoard.nodes === 0, JSON.stringify({ nodes: freshBoard.nodes, ids: freshBoard.nodeIds }))
  check('新板顶栏「从产物添加」是带文字的按钮',
    /从产物添加|Add from artifacts/i.test(freshBoard.addArtifactText), freshBoard.addArtifactText)
  await shot(win, 'whiteboard-new-canvas')

  console.log(`\n${fails.length ? '❌' : '✅'} 白板 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 主进程入口：临时 HOME 必须在 require main 之前设好 ——
// main 模块求值时就决定 cfgDir / userData（HAI_DATA_DIR 多实例模式），晚一步就会
// 写到用户真实的 ~/.go-code 里。
const dataDir = makeTemp('hai-wb-e2e-data-')
const ws = makeTemp('hai-wb-e2e-ws-')
process.env.HOME = dataDir
process.env.HAI_DATA_DIR = dataDir
process.env.HAI_E2E = '1'
const winPromise = waitForWindow()
require(path.join(APP, 'dist-electron', 'main.js'))
let mainWin = null
winPromise.then((w) => { mainWin = w })

// 只在这一条脚本里接管主进程：main.js 已经注册了 whenReady，本脚本的 then 排在它后面。
app.whenReady().then(async () => {
  let code = 1
  try {
    code = await run(await winPromise)
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
    if (mainWin && !mainWin.isDestroyed()) {
      try {
        const dump = await mainWin.webContents.executeJavaScript(`({
          text: document.body.innerText.slice(0, 1800),
          wb: (() => {
            const p = document.querySelector('.wb-page')
            if (!p) return null
            return {
              title: document.querySelector('.wb-head-title')?.textContent || '',
              cards: [...document.querySelectorAll('.wb-el[data-el-id]')].map((x) => (x.textContent || '').trim().slice(0, 30)),
              world: document.querySelector('.wb-world')?.style.transform || '',
              zoom: document.querySelector('.wb-zoom')?.textContent || '',
              status: document.querySelector('.wb-status')?.textContent || '',
            }
          })(),
          toasts: [...document.querySelectorAll('.toast, [class*=toast]')].map((x) => (x.textContent || '').trim()).slice(0, 6),
          cards: [...document.querySelectorAll('.art-card[data-artifact-id]')].map((x) => x.getAttribute('data-artifact-id')),
        })`, true)
        console.error('\n[debug] ' + JSON.stringify(dump, null, 2))
      } catch (de) { console.error('[debug] dump failed: ' + de.message) }
    }
    code = e instanceof Precondition ? 2 : 1
  }
  // before-quit 里可能有脏文档确认框；e2e 明确结束，直接退出。
  // app.exit 之外再兜一层 process.exit：桥/原生视图偶发把事件循环挂住时，不能让 CI 永久等。
  setTimeout(() => {
    app.exit(code)
    setTimeout(() => process.exit(code), 800)
  }, 200)
})
