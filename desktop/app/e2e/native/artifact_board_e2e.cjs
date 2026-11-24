// artifact_board_e2e.cjs —— Design Workbench Board / FocusView 的 Electron 原生 e2e（不用 Playwright）。
//
// 覆盖：
//   1. 临时 HOME + 临时工作区，seed 一个已发布的 HTML 产物 + 一个引用它的 Board；
//   2. 产物卡片 → Board 画布（DOM，不是 WebContentsView）；
//   3. ArtifactNode 显示固定版本，双击 → 现有 Artifact 标签（FocusView）→ Design Mode；
//   4. 在预览里改 h1 → 发布 v2 → 返回 Board，节点版本更新并落盘；
//   5. 关闭/重开 Board，节点版本与普通卡片位置仍在。
//
// 为什么不用 Playwright：与白板 e2e 同一口径。这里的最后一段是 pointer/dblclick 与
// WebContentsView 的真实输入；Electron 的 sendInputEvent 走 Chromium 输入管线，
// 比在 renderer 里派发 DOM 事件更接近用户。
//
// 用法：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   go build -o desktop/app/dist/hai-bridge ./desktop/bridge
//   GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-board-e2e \
//     npm run e2e:artifact-board:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
const { app, webContents } = require('electron')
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
const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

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

async function realRightClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'right', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'right', clickCount: 1 })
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
  return { x: px, y: py }
}

async function realDrag(win, from, to, steps = 8) {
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
  await sleep(40)
  wc.sendInputEvent({ type: 'mouseUp', x: x2, y: y2, button: 'left', clickCount: 1 })
  return { x1, y1, x2, y2 }
}

async function typeText(win, text) {
  for (const ch of text) {
    win.webContents.sendInputEvent({ type: 'char', keyCode: ch })
    await sleep(12)
  }
}

/**
 * 拖动，但**在松手前**跑一次 probe。
 *
 * 框选矩形/手势中的中间态只在鼠标按下期间存在，realDrag 一步到位就查不到；
 * probe 里也可以按 Esc（测「框选途中取消」）。
 */
async function realDragProbe(win, from, to, probe, steps = 10, modifiers = []) {
  const wc = win.webContents
  const x1 = Math.round(from.x)
  const y1 = Math.round(from.y)
  const x2 = Math.round(to.x)
  const y2 = Math.round(to.y)
  wc.sendInputEvent({ type: 'mouseMove', x: x1, y: y1 })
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
  return seen
}

/**
 * 带 Shift 的拖动/点击。
 *
 * MouseInputEvent 的类型定义里没有 modifiers，但运行时和键盘事件走同一套修饰键状态，
 * 所以两手都用上：先按住 Shift（Chromium 记住状态），事件里再显式带 modifiers。
 */
async function withShift(win, fn) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode: 'Shift', modifiers: ['shift'] })
  try {
    return await fn()
  } finally {
    wc.sendInputEvent({ type: 'keyUp', keyCode: 'Shift' })
  }
}

async function realCombo(win, keyCode, modifiers = []) {
  const wc = win.webContents
  wc.sendInputEvent({ type: 'keyDown', keyCode, modifiers })
  wc.sendInputEvent({ type: 'keyUp', keyCode, modifiers })
}

async function rectOf(win, selector) {
  return await hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `)
}

/**
 * 节点当前的屏幕中心（CSS px）。
 *
 * 几何编辑（缩放/对齐/微移）和视口变化都会让节点换位置，缓存下来的坐标会落空；
 * 而且 `boardState().box` 的 `x/y` 是左上角（那是 resize 手柄的位置），
 * 点/双击要用 `cx/cy`。所以凡是「点节点」的地方都现取一次。
 */
async function nodeCenter(win, id) {
  return await hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="' + ${JSON.stringify(id)} + '"], .wb-el[data-el-id="' + ${JSON.stringify(id)} + '"]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { cx: Math.round(r.left + r.width / 2), cy: Math.round(r.top + r.height / 2) }
  `)
}

async function rectOfMatch(win, selector, re, attr = 'aria-label') {
  return await hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})]
      .find((x) => re.test(x.getAttribute(${JSON.stringify(attr)}) || '') || re.test((x.textContent || '').trim()))
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `)
}

async function clickEl(win, selector, label) {
  const r = await waitFor(() => rectOf(win, selector), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
}

async function clickMatch(win, selector, re, label) {
  const r = await waitFor(() => rectOfMatch(win, selector, re), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
}

function seedBoard(ws) {
  try {
    const out = execFileSync('go', ['run', './desktop/app/e2e/native/seed_board', ws], {
      cwd: REPO,
      encoding: 'utf8',
      env: goEnv,
      stdio: ['ignore', 'pipe', 'pipe'],
    })
    const line = out.trim().split('\n').filter(Boolean).pop() ?? ''
    const parsed = JSON.parse(line)
    if (!parsed.board?.id || !parsed.page?.id) throw new Error(`种子没有回 board/page：${line}`)
    return parsed
  } catch (e) {
    throw new Precondition(`种 Board 产物失败：${e.message}`)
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
    // 最大化覆盖层/收起态动画偶发点不到左栏：导航不是本用例被测行为，退化成程序化 click。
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

function boardState(win) {
  return hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const box = (el) => {
      if (!el) return null
      const r = el.getBoundingClientRect()
      return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height), cx: Math.round(r.left + r.width / 2), cy: Math.round(r.top + r.height / 2) }
    }
    const nodes = [...document.querySelectorAll('[data-board-node-id], .wb-el[data-el-id]')].map((el) => ({
      id: el.getAttribute('data-board-node-id') || el.getAttribute('data-el-id') || '',
      artifactId: el.getAttribute('data-artifact-id') || '',
      version: Number(el.getAttribute('data-artifact-version') || 0) || 0,
      selected: el.classList.contains('is-selected'),
      text: (el.textContent || '').trim().slice(0, 200),
      left: el.style.left, top: el.style.top,
      // 世界坐标尺寸（style 上的 px）：缩放断言用它，别用 getBoundingClientRect
      // ——后者跟着视口 k 变，k≠1 时对不上 board.json。
      w: parseFloat(el.style.width) || 0,
      h: parseFloat(el.style.height) || 0,
      box: box(el),
    }))
    const artifact = nodes.find((n) => n.artifactId)
    const addArtifact = q('[data-board-add-artifact]')
    const kind = q('.board-page [data-doc-kind], [data-board="1"] [data-doc-kind]')
    return {
      page: !!q('[data-board="1"]'),
      title: (q('[data-board-title]')?.textContent || '').trim(),
      docKind: kind?.getAttribute('data-doc-kind') || '',
      docKindText: (kind?.textContent || '').trim(),
      // 「从产物添加」必须是一条**看得见文字**的顶栏入口（只有图标时用户找不到它）。
      addArtifact: addArtifact
        ? {
          text: (addArtifact.innerText || addArtifact.textContent || '').trim(),
          visible: (() => {
            const r = addArtifact.getBoundingClientRect()
            const st = getComputedStyle(addArtifact)
            return r.width > 0 && r.height > 0 && st.visibility !== 'hidden' && st.display !== 'none'
          })(),
          disabled: !!addArtifact.disabled,
        }
        : null,
      nodes,
      artifact,
      zoom: (q('.board-zoom')?.textContent || '').trim(),
      returnVisible: !!q('[data-board-return]'),
      pageText: (q('[data-board="1"]')?.innerText || '').slice(0, 2000),
    }
  `)
}

async function closeBoard(win) {
  await clickMatch(win, '[data-board-close], .board-topbar-actions button', /关闭白板|关闭画板|关闭 Board|Close board/, '关闭 Board')
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board="1"]')`), {
    label: 'Board 页面关闭',
    timeout: 15000,
  })
}

async function openDesign(win) {
  // Phase 5：产物顶栏已移除，Design 入口收进标签右键菜单（用户口径「做到 tab 上」）。
  const tab = await rectOf(win, '.rtab.on')
  if (!tab) throw new Error('没有激活的 Artifact 标签')
  await realRightClick(win, tab.x, tab.y)
  await sleep(250)
  const menuOpen = await hostDom(win)(`return !!document.querySelector('[data-ctx-design]')`)
  if (!menuOpen) {
    // Electron 的 sendInputEvent 右键在部分 macOS 组合下不会合成 contextmenu；
    // 菜单本身不是被测核心，补一次 DOM contextmenu（仍由 React 的 onContextMenu 处理）。
    await hostDom(win)(`
      const el = document.querySelector('.rtab.on')
      if (!el) return false
      const r = el.getBoundingClientRect()
      el.dispatchEvent(new MouseEvent('contextmenu', {
        bubbles: true, cancelable: true, button: 2, buttons: 2,
        clientX: r.left + r.width / 2, clientY: r.top + r.height / 2,
      }))
      return true
    `)
  }
  await waitFor(() => hostDom(win)(`const b=document.querySelector('[data-ctx-design]'); return !!b && !b.disabled`), {
    label: '标签菜单「Design 模式」可用',
    timeout: 15000,
  })
  await clickEl(win, '[data-ctx-design]', '标签菜单 Design 模式')
  // Phase 5 收口：Design Mode **没有宿主 dock** 可等（整条状态条已删）。判据只能是
  // "页面自己的 inspector 进了 design" —— 那才是唯一常驻 UI 在页面里的直接证据。
  const wc = await waitFor(() => {
    const w = webContents.getAllWebContents().find((x) => !x.isDestroyed() && /^http:\/\/127\.0\.0\.1:/.test(x.getURL()))
    return w || null
  }, { label: '预览 WebContents', timeout: 30000 })
  await waitFor(async () => {
    try {
      return (await evalIn(wc, `return window.__HAI_INSPECTOR__?.isDesign?.() === true`)) === true ? true : null
    } catch {
      return null // 求值前一刻被销毁：下一轮重新找
    }
  }, { label: '页面 inspector 进入 design', timeout: 20000 })
  await sleep(300)
  return wc
}

async function main(win) {
  const seeded = seedBoard(ws)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · Board ${seeded.board.id} v${seeded.board.version}；Page ${seeded.page.id} v${seeded.page.version}`)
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

  console.log('\n[1/6] 产物页 → Board 画布')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const first = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.nodes.length >= 2 ? st : null
  }, { label: 'Board 节点渲染', timeout: 30000 })
  check('打开的是 Board DOM 页面', first.page === true)
  check('Board 标题正确', first.title.includes('Board 演示'), first.title)
  check('ArtifactNode 显示 seed 的固定版本', first.artifact?.version === seeded.page.version,
    JSON.stringify(first.artifact))
  check('普通卡片与 ArtifactNode 同屏', first.nodes.some((n) => !n.artifactId && /Board 卡片/.test(n.text)))
  // 类型辨识 + 入口可见性（本次修复）：Board 页自己说清"我是画布"，
  // 且「从产物添加」是一条带文字的按钮 —— 只有图标时用户根本找不到这个入口。
  check('顶栏有类型标识且 data-doc-kind=board', first.docKind === 'board',
    JSON.stringify({ kind: first.docKind, text: first.docKindText }))
  check('类型标识写的是「画布」', /画布|canvas/i.test(first.docKindText), first.docKindText)
  check('顶栏「从产物添加」可见且带文字',
    !!first.addArtifact && first.addArtifact.visible
      && /从产物添加|Add from artifacts/i.test(first.addArtifact.text),
    JSON.stringify(first.addArtifact))
  await shot(win, 'board-open')

  console.log('\n[1.2/6] 从产物添加节点 → Delete 删除')
  await clickEl(win, '[data-board-add-artifact]', '添加产物')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-picker] .board-picker-item')`), {
    label: '产物选择器列表',
    timeout: 15000,
  })
  const pickerCount = await hostDom(win)(`return document.querySelectorAll('[data-board-picker] .board-picker-item').length`)
  check('产物选择器列出可添加产物', pickerCount > 0, String(pickerCount))

  // P1-5 的视觉留档（搜索 / 版本菜单 / 拖入高亮）：这里只截图，不加断言 ——
  // 搜索过滤与落点换算的验收在 scripts/test-board.mjs（纯函数）与 test-board-store.mjs
  // （版本语义）里，E2E 不为它们再写一遍（同一件事两处断言只会两边漂移）。
  await shot(win, 'board-picker')
  await hostDom(win)(`
    const el = document.querySelector('[data-board-picker-search]')
    if (!el) return false
    el.focus(); el.select(); return true
  `)
  await typeText(win, 'Board')
  await sleep(150)
  await shot(win, 'board-picker-search')
  await win.webContents.sendInputEvent({ type: 'keyDown', keyCode: 'A', modifiers: ['meta'] })
  await win.webContents.sendInputEvent({ type: 'keyUp', keyCode: 'A', modifiers: ['meta'] })
  await win.webContents.sendInputEvent({ type: 'keyDown', keyCode: 'Backspace' })
  await win.webContents.sendInputEvent({ type: 'keyUp', keyCode: 'Backspace' })
  await sleep(150)
  await clickEl(win, '[data-board-picker-version]', '产物选择器版本按钮')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-picker-version-opt]')`), {
    label: '版本菜单（跟随最新 / 固定版本）', timeout: 10000,
  })
  await shot(win, 'board-picker-version')
  await win.webContents.sendInputEvent({ type: 'keyDown', keyCode: 'Escape' })
  await win.webContents.sendInputEvent({ type: 'keyUp', keyCode: 'Escape' })
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-picker-version-opt]')`), {
    label: '版本菜单关闭（Esc 只关菜单不关选择器）', timeout: 10000,
  })
  // 拖入高亮：只派发 dragstart + dragover（**不 drop**），截一张画布高亮的图后 dragend。
  await hostDom(win)(`
    const row = document.querySelector('[data-board-picker] .board-picker-item')
    const canvas = document.querySelector('[data-board-canvas]')
    if (!row || !canvas) return false
    const dt = new DataTransfer()
    row.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: dt }))
    const r = canvas.getBoundingClientRect()
    canvas.dispatchEvent(new DragEvent('dragover', {
      bubbles: true, cancelable: true, dataTransfer: dt,
      clientX: r.left + r.width * 0.62, clientY: r.top + r.height * 0.58,
    }))
    window.__boardDropHighlight = !!document.querySelector('[data-board-drop-active]')
    return true
  `)
  const dropHighlight = await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-drop-active]')`), {
    label: '拖入画布高亮', timeout: 10000,
  })
  check('拖拽产物经过画布时出现落点高亮', !!dropHighlight)
  await shot(win, 'board-picker-drag-highlight')
  await hostDom(win)(`
    const row = document.querySelector('[data-board-picker] .board-picker-item')
    const canvas = document.querySelector('[data-board-canvas]')
    if (row) row.dispatchEvent(new DragEvent('dragend', { bubbles: true, cancelable: true }))
    // 离开画布：relatedTarget 在画布外，高亮必须收掉（否则下一张截图里还挂着提示条）。
    if (canvas) canvas.dispatchEvent(new DragEvent('dragleave', { bubbles: true, dataTransfer: new DataTransfer(), relatedTarget: document.body }))
    return true
  `)
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-drop-active]')`), {
    label: '拖拽离开后高亮收掉', timeout: 10000,
  })
  await clickEl(win, '[data-board-picker] .board-picker-item', '产物选择器第一项')
  const added = await waitFor(async () => {
    const st = await boardState(win)
    return st.nodes.length === 3 ? st : null
  }, { label: '新增 ArtifactNode', timeout: 15000 })
  check('从产物添加后节点数 +1', added.nodes.length === 3)
  await win.webContents.sendInputEvent({ type: 'keyDown', keyCode: 'Delete' })
  await win.webContents.sendInputEvent({ type: 'keyUp', keyCode: 'Delete' })
  const removed = await waitFor(async () => {
    const st = await boardState(win)
    return st.nodes.length === 2 ? st : null
  }, { label: 'Delete 删除节点', timeout: 10000 })
  check('Delete 删除节点（连带边）', removed.nodes.length === 2)

  console.log('\n[1.5/6] 双击普通卡片标题 → 就地编辑 → ⌘Enter')
  const cardTitle = await rectOf(win, '.wb-el[data-el-id="c1"] .wb-card-title')
  if (!cardTitle) throw new Error('普通卡片标题不可点')
  await realDoubleClick(win, cardTitle.x, cardTitle.y)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.wb-canvas textarea')`), { label: 'Board 就地编辑 textarea' })
  await typeText(win, ' EDIT')
  await realCombo(win, 'Return', ['meta'])
  const edited = await waitFor(() => hostDom(win)(`
    const t = document.querySelector('.wb-el[data-el-id="c1"] .wb-card-title')?.textContent || ''
    return t.includes('EDIT') ? t : null
  `), { label: 'Board 卡片标题已提交', timeout: 5000 })
  check('Board 普通元素可就地编辑并提交', /Board 卡片 EDIT/.test(edited), edited)

  console.log('\n[1.8/6] P0-1 几何编辑：手柄缩放 / 框选 / 方向键 / 对齐 / 层级')
  const selectedIds = async () => (await boardState(win)).nodes.filter((n) => n.selected).map((n) => n.id)
  const domOrder = () => hostDom(win)(`
    return [...document.querySelectorAll('[data-board-node-id], .wb-el[data-el-id]')]
      .map((el) => el.getAttribute('data-board-node-id') || el.getAttribute('data-el-id'))
  `)
  const nodeById = async (id) => (await boardState(win)).nodes.find((n) => n.id === id)

  // ① 8 个手柄（ArtifactNode）
  const artBox = await rectOf(win, '[data-board-node-id="n-page"]')
  await realClick(win, artBox.x, artBox.y)
  const handles = await waitFor(() => hostDom(win)(`
    const hs = [...document.querySelectorAll('[data-board-resize]')]
    if (hs.length !== 8) return null
    return {
      values: hs.map((h) => h.getAttribute('data-board-resize')).sort().join(','),
      labelled: hs.every((h) => !!(h.getAttribute('aria-label') || '') && !!(h.getAttribute('title') || '')),
      size: Math.round(hs[0].getBoundingClientRect().width),
    }
  `), { label: 'ArtifactNode 的 8 个缩放手柄', timeout: 15000 })
  check('选中 ArtifactNode 出现 8 个手柄（nw,n,ne,e,se,s,sw,w）', handles.values === 'e,n,ne,nw,s,se,sw,w', handles.values)
  check('缩放手柄有 aria-label 与 title', handles.labelled === true)
  check('手柄屏幕尺寸约 8px', handles.size >= 6 && handles.size <= 10, `${handles.size}px`)

  // ② 最小尺寸：产物卡片 ≥ 240×160
  const artBefore = await nodeById('n-page')
  const artSe = await rectOf(win, '[data-board-resize="se"]')
  const artBoxNow = artBefore.box
  await realDrag(win, { x: artSe.x, y: artSe.y }, { x: artBoxNow.x + 14, y: artBoxNow.y + 14 }, 10)
  const artMin = await waitFor(async () => {
    const n = await nodeById('n-page')
    return n && n.w < artBefore.w ? n : null
  }, { label: '产物卡片缩到最小', timeout: 10000 })
  check('ArtifactNode 缩不到 240×160 以下', artMin.w >= 240 && artMin.h >= 160, `${artMin.w}×${artMin.h}`)
  await realCombo(win, 'Z', ['meta'])
  const artRestored = await waitFor(async () => {
    const n = await nodeById('n-page')
    return n && Math.round(n.w) === Math.round(artBefore.w) ? n : null
  }, { label: '一次 undo 复原产物卡片尺寸', timeout: 8000 })
  check('一次手势 = 一条历史（一次 undo 复原尺寸）',
    Math.round(artRestored.w) === Math.round(artBefore.w) && Math.round(artRestored.h) === Math.round(artBefore.h),
    `${artRestored.w}×${artRestored.h}`)

  // ③ 8 个手柄（BoardElement）+ 放大 + 最小尺寸 120×80
  const cardClick = await rectOf(win, '.wb-el[data-el-id="c1"]')
  await realClick(win, cardClick.x, cardClick.y)
  const elHandles = await hostDom(win)(`return document.querySelectorAll('[data-board-resize]').length`)
  check('选中 BoardElement 也有 8 个手柄', elHandles === 8, String(elHandles))
  const cardBefore = await nodeById('c1')
  const elSe = await rectOf(win, '[data-board-resize="se"]')
  await realDrag(win, { x: elSe.x, y: elSe.y }, { x: elSe.x + 96, y: elSe.y + 64 }, 10)
  const cardBig = await waitFor(async () => {
    const n = await nodeById('c1')
    return n && n.w > cardBefore.w + 8 ? n : null
  }, { label: 'SE 手柄放大 BoardElement', timeout: 10000 })
  check('SE 手柄放大 BoardElement（宽高都变大）',
    cardBig.w > cardBefore.w && cardBig.h > cardBefore.h, `${cardBefore.w}×${cardBefore.h} → ${cardBig.w}×${cardBig.h}`)
  const elSe2 = await rectOf(win, '[data-board-resize="se"]')
  const cardBigBox = (await nodeById('c1')).box
  await realDrag(win, { x: elSe2.x, y: elSe2.y }, { x: cardBigBox.x + 12, y: cardBigBox.y + 12 }, 10)
  const cardMin = await waitFor(async () => {
    const n = await nodeById('c1')
    return n && n.w < cardBig.w ? n : null
  }, { label: 'BoardElement 缩到最小', timeout: 10000 })
  check('普通元素缩不到 120×80 以下', cardMin.w >= 120 && cardMin.h >= 80, `${cardMin.w}×${cardMin.h}`)
  // 两段缩放 = 两条历史：撤两次回到初始尺寸
  await realCombo(win, 'Z', ['meta'])
  await realCombo(win, 'Z', ['meta'])
  await waitFor(async () => {
    const n = await nodeById('c1')
    return n && Math.round(n.w) === Math.round(cardBefore.w) ? n : null
  }, { label: '两次 undo 回到初始尺寸', timeout: 8000 })
  check('缩放只进历史一条/次（两次 undo 复原）', true)

  // ④ 层级：重排 board.nodes 顺序（DOM 顺序就是层级）
  check('初始层级 c1 在 n-page 之后', JSON.stringify(await domOrder()) === JSON.stringify(['n-page', 'c1']),
    JSON.stringify(await domOrder()))
  await clickEl(win, '[data-board-layer="back"]', '层级：置底')
  await waitFor(async () => (await domOrder())[0] === 'c1', { label: '置底后排到最前', timeout: 8000 })
  check('置底把节点排到 nodes 最前', (await domOrder())[0] === 'c1', JSON.stringify(await domOrder()))
  await clickEl(win, '[data-board-layer="front"]', '层级：置顶')
  await waitFor(async () => (await domOrder()).slice(-1)[0] === 'c1', { label: '置顶后排到最后', timeout: 8000 })
  check('置顶把节点排到 nodes 最后', (await domOrder()).slice(-1)[0] === 'c1', JSON.stringify(await domOrder()))

  // ⑤ 框选：拖出 data-board-marquee，相交节点被选中；松手后的 click 不清空
  await realCombo(win, 'Escape')
  await waitFor(async () => (await selectedIds()).length === 0, { label: 'Esc 清空选区', timeout: 5000 })
  const canvasRect = await hostDom(win)(`
    const r = document.querySelector('[data-board-canvas]').getBoundingClientRect()
    return { left: r.left, top: r.top, right: r.right, bottom: r.bottom }
  `)
  const boxes = (await boardState(win)).nodes.map((n) => n.box)
  const mStart = {
    x: Math.max(canvasRect.left + 4, Math.min(...boxes.map((b) => b.x)) - 16),
    y: Math.max(canvasRect.top + 4, Math.min(...boxes.map((b) => b.y)) - 16),
  }
  const mEnd = {
    x: Math.min(canvasRect.right - 4, Math.max(...boxes.map((b) => b.x + b.w)) + 16),
    y: Math.min(canvasRect.bottom - 4, Math.max(...boxes.map((b) => b.y + b.h)) + 16),
  }
  const marqueeSeen = await realDragProbe(win, mStart, mEnd, async () => {
    // 框选矩形是 pointermove 里的 React 状态；系统忙时 80ms 的默认探测窗口会赶在
    // 首帧提交之前。拖拽期间矩形本来就一直存在，多等一帧不改变判据。
    await sleep(250)
    return await hostDom(win)(`
      const m = document.querySelector('[data-board-marquee]')
      if (!m) return null
      const r = m.getBoundingClientRect()
      return { w: Math.round(r.width), h: Math.round(r.height) }
    `)
  })
  check('拖拽空白出现 data-board-marquee 矩形', !!marqueeSeen && marqueeSeen.w > 20 && marqueeSeen.h > 20,
    JSON.stringify(marqueeSeen))
  const marqueed = await waitFor(async () => {
    const ids = await selectedIds()
    return ids.length === 2 ? ids : null
  }, { label: '框选选中相交节点', timeout: 8000 })
  check('框选选中相交的 2 个节点', marqueed.length === 2, JSON.stringify(marqueed))
  await sleep(150)
  check('框选结束后的 click 不清空选区', (await selectedIds()).length === 2,
    JSON.stringify(await selectedIds()))

  // ⑥ Shift 追加：先单选产物，再 Shift 框住卡片 → 两个都选中
  // 点节点**中心**（cx/cy）：box 的 x/y 是左上角，那里正好是选中包围盒的 resize 手柄，
  // pointerdown 会被手柄吃掉、选区不变。坐标每次现取，别用几何编辑之前的缓存。
  const artAt = await waitFor(() => nodeCenter(win, 'n-page'), { label: '产物节点中心', timeout: 15000 })
  await realClick(win, artAt.cx, artAt.cy)
  check('单击产物节点只选中它', JSON.stringify(await selectedIds()) === JSON.stringify(['n-page']),
    JSON.stringify(await selectedIds()))
  const cardBox2 = (await nodeById('c1')).box
  await withShift(win, () => realDragProbe(
    win,
    { x: Math.max(canvasRect.left + 4, cardBox2.x - 12), y: Math.max(canvasRect.top + 4, cardBox2.y - 12) },
    { x: Math.min(canvasRect.right - 4, cardBox2.x + cardBox2.w + 12), y: Math.min(canvasRect.bottom - 4, cardBox2.y + cardBox2.h + 12) },
    null,
    10,
    ['shift'],
  ))
  const appended = await waitFor(async () => {
    const ids = await selectedIds()
    return ids.length === 2 ? ids : null
  }, { label: 'Shift 框选追加', timeout: 8000 })
  check('Shift 框选追加到已有选区', appended.length === 2, JSON.stringify(appended))

  // ⑦ 框选途中 Esc = 取消这次框选，选区不变
  const escSeen = await realDragProbe(
    win,
    { x: Math.max(canvasRect.left + 4, mStart.x), y: mStart.y },
    { x: mStart.x + 120, y: mStart.y + 90 },
    async () => {
      await realCombo(win, 'Escape')
      await sleep(80)
      return await hostDom(win)(`return !document.querySelector('[data-board-marquee]')`)
    },
  )
  check('框选途中 Esc 取消矩形', escSeen === true)
  check('框选取消后选区不变', (await selectedIds()).length === 2, JSON.stringify(await selectedIds()))

  // ⑧ 方向键微移：1px / Shift 10px（连按合并成一条历史）
  const cardSolo = await rectOf(win, '.wb-el[data-el-id="c1"]')
  await realClick(win, cardSolo.x, cardSolo.y)
  const x0 = parseFloat((await nodeById('c1')).left)
  await realCombo(win, 'Right')
  const x1 = await waitFor(async () => {
    const n = await nodeById('c1')
    const v = parseFloat(n.left)
    return v !== x0 ? v : null
  }, { label: '方向键微移 1px', timeout: 5000 })
  check('方向键微移 1px', Math.abs(x1 - x0 - 1) < 0.01, `${x0} → ${x1}`)
  await realCombo(win, 'Right', ['shift'])
  const x2 = await waitFor(async () => {
    const v = parseFloat((await nodeById('c1')).left)
    return Math.abs(v - x1 - 10) < 0.01 ? v : null
  }, { label: 'Shift+方向键微移 10px', timeout: 5000 })
  check('Shift+方向键微移 10px', Math.abs(x2 - x1 - 10) < 0.01, `${x1} → ${x2}`)
  await realCombo(win, 'Z', ['meta'])
  await waitFor(async () => Math.abs(parseFloat((await nodeById('c1')).left) - x0) < 0.01,
    { label: '一次 undo 撤销整段微移', timeout: 5000 })
  check('连按微移合并成一条历史（一次 undo 回到原位）', true)

  // ⑨ Cmd+A 全选 → 对齐 → 分布按钮在 2 个节点时置灰
  await realCombo(win, 'A', ['meta'])
  const allSel = await waitFor(async () => {
    const ids = await selectedIds()
    return ids.length === 2 ? ids : null
  }, { label: 'Cmd+A 全选', timeout: 5000 })
  check('Cmd/Ctrl+A 全选', allSel.length === 2)
  const alignBtns = await hostDom(win)(`
    const vals = [...document.querySelectorAll('[data-board-align]')].map((b) => b.getAttribute('data-board-align')).sort()
    const dist = [...document.querySelectorAll('[data-board-distribute]')].map((b) => ({ axis: b.getAttribute('data-board-distribute'), disabled: b.disabled }))
    return { vals: vals.join(','), dist }
  `)
  check('多选出现 6 个对齐按钮', alignBtns.vals === 'bottom,center,left,middle,right,top', alignBtns.vals)
  check('多选出现水平/垂直分布按钮（2 个节点时置灰）',
    alignBtns.dist.length === 2 && alignBtns.dist.every((d) => d.disabled === true), JSON.stringify(alignBtns.dist))
  await clickEl(win, '[data-board-align="left"]', '左对齐')
  const aligned = await waitFor(async () => {
    const st = await boardState(win)
    const ls = st.nodes.map((n) => Math.round(parseFloat(n.left)))
    return new Set(ls).size === 1 ? ls : null
  }, { label: '左对齐后左边缘一致', timeout: 8000 })
  check('左对齐把 2 个节点的左边缘对齐', new Set(aligned).size === 1, JSON.stringify(aligned))
  await realCombo(win, 'Z', ['meta'])
  await waitFor(async () => {
    const st = await boardState(win)
    return new Set(st.nodes.map((n) => Math.round(parseFloat(n.left)))).size === 2
  }, { label: '一次 undo 撤销对齐', timeout: 5000 })
  check('对齐进历史一条（一次 undo 复原）', true)

  // ⑩ 手柄尺寸不随视口缩放（--wb-k 反缩放）；最后把视口还原成 100%
  const artAt2 = await waitFor(() => nodeCenter(win, 'n-page'), { label: '产物节点中心', timeout: 15000 })
  await realClick(win, artAt2.cx, artAt2.cy)
  await clickEl(win, '.board-zoom', '缩放菜单')
  await clickMatch(win, '.wb-zoom-item', /^50%$/, '缩放 50%')
  await sleep(150)
  const zoomedSize = await hostDom(win)(`
    const hs = [...document.querySelectorAll('[data-board-resize]')]
    return hs.length ? Math.round(hs[0].getBoundingClientRect().width) : 0
  `)
  check('50% 缩放下手柄仍是约 8px', zoomedSize >= 6 && zoomedSize <= 10, `${zoomedSize}px`)
  await clickEl(win, '.board-zoom', '缩放菜单')
  await clickMatch(win, '.wb-zoom-item', /^100%$/, '缩放 100%')
  await realCombo(win, 'Escape')
  // 视口/节点位置在几何编辑段里变过：第 1 步抓的 box 已经过期，后面要用的地方
  // 各自重新取一次（别在这里改写 first.artifact.box —— 那个形状没有 cx/cy）。
  await shot(win, 'board-geometry')

  console.log('\n[2/6] 真鼠标双击**卡头** → FocusView')
  // P1-C1 起双击的语义按 §3.6.1 分工：**双击卡头** = 打开焦点视图（FocusView），
  // 双击页面区 = 回到 100% 并热切换成画布内 live。这条用例验的是 FocusView 回路，
  // 所以点卡头（靠左的留白，不落在「打开」按钮上）。
  // 坐标**现取**：几何编辑段动过位置，第 1 步抓的 box 已经过期。
  const headBox = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="n-page"] .board-node-head')
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + 4, y: r.top + r.height / 2 }
  `), { label: 'ArtifactNode 卡头位置', timeout: 15000 })
  await realDoubleClick(win, headBox.x, headBox.y)
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board="1"]') && !!document.querySelector('.rtab.on')`), {
    label: 'FocusView（Artifact 标签）',
    timeout: 30000,
  })
  check('双击后离开 Board，进入现有 Artifact 标签', true)
  // A0/A1：LiveView 会话是 FocusView 的唯一真值；宿主 aside 必须带 data-live-view/state，
  // 返回条必须同时出现（用户不会因为标签开出来晚一点就丢掉回路）。
  const liveHost = await waitFor(() => hostDom(win)(`
    const r = document.querySelector('.right[data-live-view="1"]')
    const ret = document.querySelector('[data-board-return]')
    const state = r ? r.getAttribute('data-live-state') : ''
    return r && ret && (state === 'live' || state === 'editing') ? { state, ret: true } : null
  `), { label: 'LiveView 宿主标记 + 返回条（live）', timeout: 30000 })
  check('FocusView 宿主带 data-live-view=1 且返回条可见', liveHost.ret === true)
  check('LiveView 会话进入 live（不是 mounting/closed）', liveHost.state === 'live' || liveHost.state === 'editing', String(liveHost.state))

  console.log('\n[3/6] FocusView → Design Mode → 选中 h1')
  const pwc = await openDesign(win)
  // 属性面板只在「文本」工具下出现（Phase 5 收口：宿主不再常驻渲染它）。先切工具，
  // 再选中 h1 —— 与用户"点文本工具 → 点元素"是同一条路（setTool 也是工具条按钮的出口）。
  const toText = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.setTool?.('text') || ''`)
  check('切到文本工具（属性面板的入口）', toText === 'text', String(toText))
  const selected = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1') || false`)
  check('Design Mode 里选中 h1', selected === true)
  const panel = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('.art-design-panel')
    const ta = el?.querySelector('textarea')
    return ta ? { value: ta.value, disabled: ta.disabled } : null
  `), { label: '设计属性面板', timeout: 20000 })
  check('面板读模型是 h1 的文案', panel.value === 'Board Page v1', panel.value)

  // 选区视觉：**没有外部遮罩**（spots 恒 0）。四块磨砂遮罩会把选区右侧的内容也糊掉，
  // 用户明确否掉；现在只在选区内部画半透明蓝 + 1.5px 描边 + 呼吸灯，外部完全不 blur/dim。
  const spot = await evalIn(pwc, `
    const i = window.__HAI_INSPECTOR__
    const info = i && i.overlayInfo ? i.overlayInfo() : { spots: 0, glow: 0, firstTop: null, selBg: '' }
    info.h1Top = document.querySelector('h1')?.getBoundingClientRect().top ?? null
    return info
  `)
  console.log(`  · 选区视觉 ${JSON.stringify(spot)}`)
  check('没有外部遮罩（spots === 0，四块磨砂已删除）', spot.spots === 0, JSON.stringify(spot))
  check('也没有 spot-glow 阴影层', spot.glow === 0, JSON.stringify(spot))
  check('选区高亮只有一个（.sel）', spot.selCount === 1, String(spot.selCount))
  // 呼吸灯在跑：背景 alpha 在 .06–.14 之间摆动，所以判"是 rgba(138,160,255,α) 且 α 在这个区间"。
  const bgParts = (function () {
    const m = /^rgba?\(([^)]+)\)$/.exec(String(spot.selBg || '').trim())
    return m ? m[1].split(',').map((x) => parseFloat(x)) : []
  })()
  check('选区内部是半透明蓝底（rgba(138,160,255,.06–.14)）',
    bgParts.length === 4 && bgParts[0] === 138 && bgParts[1] === 160 && bgParts[2] === 255 &&
    bgParts[3] > 0.05 && bgParts[3] < 0.16,
    spot.selBg)
  check('描边是 accent 1.5px',
    /rgba\(138,\s*160,\s*255/.test(spot.selBorder || '') && parseFloat(spot.selBorderWidth) === 1.5,
    JSON.stringify({ color: spot.selBorder, width: spot.selBorderWidth }))
  check('呼吸灯在跑（hai-breathe 2.4s）',
    /hai-breathe/.test(spot.selAnimation || '') && /2\.4s/.test(spot.selAnimation || ''),
    spot.selAnimation)
  await evalIn(pwc, `document.body.style.minHeight = '2000px'; window.scrollBy(0, 80); return true`)
  // 滚动事件 → inspector 重算 overlay 是异步的；固定 250ms 在系统忙时会读早一帧
  // （h1 已经 -32，selTop 还是 48）。这里等"高亮真的贴住 h1"再断言，超时后仍用
  // 最后一次读数走原判据，失败信息不变。
  const readScrolled = () => evalIn(pwc, `
    const info = window.__HAI_INSPECTOR__?.overlayInfo?.() || { spots: 0, glow: 0, firstTop: null, selBg: '' }
    info.h1Top = document.querySelector('h1')?.getBoundingClientRect().top ?? null
    return info
  `)
  let scrolled = await readScrolled()
  try {
    scrolled = await waitFor(async () => {
      const v = await readScrolled()
      return v.selTop !== null && v.h1Top !== null && Math.abs(v.selTop - v.h1Top) < 2 ? v : null
    }, { label: '滚动后高亮跟随元素', timeout: 4000 })
  } catch {
    scrolled = await readScrolled()
  }
  check('滚动后高亮跟随元素（sel rect top 与 h1 一起移动）',
    scrolled.selTop !== null && spot.selTop !== null &&
    Math.abs(scrolled.selTop - spot.selTop) > 10 &&
    scrolled.h1Top !== null && Math.abs(scrolled.selTop - scrolled.h1Top) < 2,
    JSON.stringify({ before: { selTop: spot.selTop, h1Top: spot.h1Top }, after: { selTop: scrolled.selTop, h1Top: scrolled.h1Top } }))

  console.log('\n[4/6] 改文案 → 发布 v2')
  const typed = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel textarea')
    if (!el) return false
    const setter = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, 'value').set
    setter.call(el, 'Board Page v2')
    el.dispatchEvent(new Event('input', { bubbles: true }))
    return true
  `)
  check('输入新文案', typed === true)
  await sleep(200)
  await hostDom(win)(`
    const el = document.querySelector('.art-design-panel textarea')
    if (!el) return false
    el.focus()
    el.dispatchEvent(new FocusEvent('focusout', { bubbles: true }))
    el.blur(); return true
  `)
  const v2 = await waitFor(async () => {
    const ver = await hostDom(win)(`return document.querySelector('.rtab.on .rtab-t')?.textContent?.trim() || ''`)
    if (!/v2/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, seeded.page.entry), 'utf8')
    return disk.includes('Board Page v2') ? ver : null
  }, { label: '设计修改发布 v2 并落盘', timeout: 30000 })
  check('Design Mode 修改产生 v2', /v2/.test(v2), v2)
  check('页面源码真的写入新文案', fs.readFileSync(path.join(ws, seeded.page.entry), 'utf8').includes('Board Page v2'))
  await shot(win, 'board-focus-design')

  console.log('\n[4.5/6] 标签右键菜单：Design / 三种导出格式')
  const activeTab = await rectOf(win, '.rtab.on')
  if (!activeTab) throw new Error('没有激活标签')
  await realRightClick(win, activeTab.x, activeTab.y)
  await sleep(200)
  if (!(await hostDom(win)(`return !!document.querySelector('[data-ctx-design]')`))) {
    await hostDom(win)(`
      const el = document.querySelector('.rtab.on')
      if (!el) return false
      const r = el.getBoundingClientRect()
      el.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2, buttons: 2, clientX: r.left + r.width / 2, clientY: r.top + r.height / 2 }))
      return true
    `)
  }
  const exports = await waitFor(() => hostDom(win)(`
    const xs = [...document.querySelectorAll('[data-ctx-export]')].map((x) => x.getAttribute('data-ctx-export'))
    return xs.length ? xs : null
  `), { label: '标签菜单三种导出格式', timeout: 10000 })
  check('标签菜单提供 HTML / Markdown / ZIP 三种导出', JSON.stringify(exports.sort()) === JSON.stringify(['html', 'markdown', 'zip']), JSON.stringify(exports))
  check('标签菜单提供 Design 模式入口', await hostDom(win)(`return !!document.querySelector('[data-ctx-design]')`))
  await realCombo(win, 'Escape')
  await sleep(200)

  console.log('\n[4.7/6] FocusView Ask 占布局高度（不被原生视图盖住）')
  await clickEl(win, '[data-board-focus-ask]', 'FocusView Ask 按钮')
  const askBox = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('[data-board-ask-panel]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)
    return { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height), visible: !!at && (at === el || el.contains(at)) }
  `), { label: 'FocusView Ask 面板', timeout: 10000 })
  check('FocusView Ask 面板有尺寸且可命中', askBox.w > 200 && askBox.h > 40 && askBox.visible, JSON.stringify(askBox))
  await sleep(300)
  await shot(win, 'board-focus-ask')
  await clickEl(win, '[data-board-ask-close]', '关闭 FocusView Ask')
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-ask-panel]')`), { label: 'FocusView Ask 收起', timeout: 5000 })

  console.log('\n[5/6] 返回 Board → 节点版本更新')
  await clickEl(win, '[data-board-return]', '返回画板')
  const back = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.artifact?.version === 2 ? st : null
  }, { label: '返回 Board 且 ArtifactNode 版本 = v2', timeout: 30000 })
  check('返回 Board 页面', back.page === true)
  check('ArtifactNode 版本更新为 v2', back.artifact.version === 2, JSON.stringify(back.artifact))
  check('Board 没有丢掉普通卡片', back.nodes.some((n) => !n.artifactId && /Board 卡片/.test(n.text)))
  // A0：返回 Board 只隐藏视图、不结束会话（Q4）。节点必须保留 live 痕迹（data-live-state），
  // 否则用户从画板上看不到「刚才那块产物还开着」。
  const liveBack = await waitFor(() => hostDom(win)(`
    const n = document.querySelector('[data-board-node-id="n-page"]')
    return n ? { state: n.getAttribute('data-live-state') } : null
  `), { label: '返回 Board 后节点的 live 会话痕迹', timeout: 10000 })
  check('返回 Board 后 live 会话保留（节点 data-live-state=ready）', liveBack.state === 'ready', String(liveBack.state))
  const card = back.nodes.find((n) => !n.artifactId)
  let movedLeft = ''
  if (card?.box) {
    const beforeLeft = card.left
    await realDrag(win, { x: card.box.cx, y: card.box.cy }, { x: card.box.cx + 80, y: card.box.cy + 50 })
    const moved = await waitFor(async () => {
      const st = await boardState(win)
      const c = st.nodes.find((n) => n.id === card.id)
      return c && c.left !== beforeLeft ? c : null
    }, { label: '拖动普通卡片', timeout: 10000 })
    movedLeft = moved?.left || ''
    check('真鼠标拖动 Board 普通节点', !!moved && moved.left !== beforeLeft, `${beforeLeft} → ${moved?.left}`)
    // 等一次去抖保存落盘，再关闭；否则"重开后位置还在"会依赖关页保存的时序。
    await sleep(1400)
  } else {
    check('普通卡片有可拖动 box', false)
  }
  const boardDisk = await waitFor(() => {
    const raw = fs.readFileSync(path.join(ws, seeded.board.entry), 'utf8')
    return /"version":\s*2/.test(raw) ? raw : null
  }, { label: 'board.json 保存节点 version=2', timeout: 20000 })
  check('board.json 落盘后引用 version=2', true, boardDisk.slice(0, 500))
  await shot(win, 'board-returned')

  console.log('\n[5.2/6] 多版本同屏：版本菜单 → 并排 v1')
  const art2 = back.nodes.find((n) => n.version === 2 && n.artifactId)
  if (!art2?.box) throw new Error('v2 ArtifactNode 没有可点击 box')
  await realClick(win, art2.box.cx, art2.box.cy)
  await waitFor(() => hostDom(win)(`
    return !!document.querySelector('[data-board-design-node]')
      && !!document.querySelector('[data-board-versions]')
  `), { label: '选区条「设计 / 版本」入口', timeout: 10000 })
  check('选区条提供「设计」与「版本」入口', true)
  await clickEl(win, '[data-board-versions]', '版本菜单')
  const verRows = await waitFor(() => hostDom(win)(`
    const rows = [...document.querySelectorAll('[data-board-version-row]')]
    if (rows.length < 2) return null
    return rows.map((r) => ({
      version: Number(r.getAttribute('data-board-version-row')),
      current: !!r.querySelector('.board-ver-tag:not(.latest)'),
      latest: !!r.querySelector('.board-ver-tag.latest'),
      canAdd: !!r.querySelector('[data-board-version-add]'),
    }))
  `), { label: '版本菜单列出 v1/v2', timeout: 15000 })
  check('版本菜单列出 v1 与 v2', verRows.some((r) => r.version === 1) && verRows.some((r) => r.version === 2), JSON.stringify(verRows))
  check('当前版本标为 v2', verRows.find((r) => r.version === 2)?.current === true, JSON.stringify(verRows))
  check('最新版本标为 v2', verRows.find((r) => r.version === 2)?.latest === true, JSON.stringify(verRows))
  check('每个版本都能并排添加', verRows.every((r) => r.canAdd), JSON.stringify(verRows))
  await clickEl(win, '[data-board-version-add="1"]', '并排添加 v1')
  const multi = await waitFor(async () => {
    const st = await boardState(win)
    const arts = st.nodes.filter((n) => n.artifactId)
    return arts.length === 2 && new Set(arts.map((n) => n.version)).size === 2 ? st : null
  }, { label: '同一产物两个版本同屏', timeout: 15000 })
  const multiArts = multi.nodes.filter((n) => n.artifactId)
  check('同一产物在画布上有两个节点', new Set(multiArts.map((n) => n.artifactId)).size === 1 && multiArts.length === 2, JSON.stringify(multiArts.map((n) => [n.id, n.version])))
  check('两个节点分别钉住 v1 / v2', multiArts.some((n) => n.version === 1) && multiArts.some((n) => n.version === 2), JSON.stringify(multiArts.map((n) => n.version)))
  check('并排添加的节点在右侧且被选中', multiArts.find((n) => n.version === 1)?.selected === true
    && parseFloat(multiArts.find((n) => n.version === 1)?.left || '0') > parseFloat(multiArts.find((n) => n.version === 2)?.left || '0'),
    JSON.stringify(multiArts.map((n) => [n.version, n.left, n.selected])))
  await shot(win, 'board-multi-version')
  // 清掉并排节点，后续「关闭/重开」仍按单节点断言。
  await clickEl(win, '[data-board-delete]', '删除并排节点')
  await waitFor(async () => {
    const st = await boardState(win)
    return st.nodes.filter((n) => n.artifactId).length === 1
  }, { label: '并排节点已删除', timeout: 10000 })
  check('删除并排节点后回到单节点', true)

  console.log('\n[5.4/6] 选区条「设计」直接进 Design Mode')
  await realClick(win, art2.box.cx, art2.box.cy)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-design-node]')`), {
    label: '选区条「设计」按钮', timeout: 10000,
  })
  await clickEl(win, '[data-board-design-node]', '设计按钮')
  // Phase 5 收口：没有 `[data-design-dock]` 可等 —— Design Mode 的 chrome 只在页面内工具条上。
  // 判据是"离开 Board 画布 + 预览页自己进了 design"（宿主不再画任何常驻部件）。
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board="1"]')`), {
    label: '离开 Board 画布（进 FocusView）', timeout: 30000,
  })
  await waitFor(async () => {
    const wc = webContents.getAllWebContents().find((x) => !x.isDestroyed() && /^http:\/\/127\.0\.0\.1:/.test(x.getURL()))
    if (!wc) return null
    try {
      return (await evalIn(wc, `return window.__HAI_INSPECTOR__?.isDesign?.() === true`)) === true ? true : null
    } catch {
      return null
    }
  }, { label: '页面 inspector 进入 design', timeout: 30000 })
  const fromCanvas = await hostDom(win)(`
    return {
      dock: document.querySelectorAll('[data-design-dock], .design-dock').length,
      board: !!document.querySelector('[data-board="1"]'),
    }
  `)
  // 属性面板此刻可能还开着（[3/6] 用文本工具打开过，FocusView 是同一个标签）—— 它是
  // 临时面板，不是常驻 chrome，所以这里只判"没有 dock、离开了画布"。
  check('画布选区条「设计」直接打开 FocusView + Design Mode（宿主无 dock）',
    fromCanvas.dock === 0 && fromCanvas.board === false, JSON.stringify(fromCanvas))
  await clickEl(win, '[data-board-return]', '返回画板')
  await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.artifact?.version === 2 ? st : null
  }, { label: '从 Design 返回画板', timeout: 30000 })
  check('从 Design 返回画板且节点版本仍是 v2', true)

  console.log('\n[6/6] 关闭/重开 Board，版本仍在')
  await closeBoard(win)
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const reopened = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.artifact?.version === 2 ? st : null
  }, { label: '重开 Board 后 ArtifactNode 仍 v2', timeout: 30000 })
  check('重开 Board 标题正确', reopened.title.includes('Board 演示'), reopened.title)
  check('重开 Board 后 ArtifactNode 仍是 v2', reopened.artifact.version === 2, JSON.stringify(reopened.artifact))
  check('重开 Board 后普通卡片仍在', reopened.nodes.some((n) => !n.artifactId && /Board 卡片/.test(n.text)))
  if (movedLeft) {
    const card2 = reopened.nodes.find((n) => !n.artifactId)
    check('重开 Board 后普通卡片位置已落盘', card2?.left === movedLeft, `${movedLeft} → ${card2?.left}`)
  }
  await closeBoard(win)

  console.log('\n[7/8] P1-10：标题编辑 / 模板 / 复制画板')
  await gotoArtifacts(win)
  const cardsBefore = await hostDom(win)(`return document.querySelectorAll('.art-card[data-artifact-id]').length`)
  await openBoardCard(win, seeded.board.id)
  await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.nodes.length > 0 ? st : null
  }, { label: '重开 Board（P1-10 段落）', timeout: 30000 })

  // —— 标题就地编辑：点击 → 输入 → Enter → 落盘 → 重开仍在 ——
  await clickEl(win, '[data-board-title]', '标题（进入编辑）')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-title-input="title"]')`), {
    label: '标题输入框', timeout: 10000,
  })
  await hostDom(win)(`
    const el = document.querySelector('[data-board-title-input="title"]')
    if (!el) return false
    el.focus(); el.select(); return true
  `)
  await typeText(win, 'Board E2E 标题')
  await win.webContents.sendInputEvent({ type: 'keyDown', keyCode: 'Return' })
  await win.webContents.sendInputEvent({ type: 'keyUp', keyCode: 'Return' })
  const titled = await waitFor(async () => {
    const st = await boardState(win)
    return st.title.includes('Board E2E 标题') ? st : null
  }, { label: '标题即时生效', timeout: 10000 })
  check('标题就地编辑：Enter 提交后顶栏立即显示新标题', titled.title.includes('Board E2E 标题'), titled.title)
  // 等防抖保存（1.2s）+ 发布：close 本身也会保存，但这里要覆盖"防抖到点自己保存"的路径。
  await sleep(2200)
  await closeBoard(win)
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const retitled = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.title.includes('Board E2E 标题') ? st : null
  }, { label: '重开后标题仍在', timeout: 30000 })
  check('标题保存后重开仍在（走 board save 产生新版本）', retitled.title.includes('Board E2E 标题'), retitled.title)
  await shot(win, 'board-title-edited')

  // —— 模板：非空板先确认 → 应用「产品评审」→ undo 回原内容 ——
  const beforeTpl = (await boardState(win)).nodes.length
  await clickEl(win, '[data-board-templates]', '模板菜单')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-template-menu]')`), {
    label: '模板菜单', timeout: 10000,
  })
  await shot(win, 'board-template-menu')
  await clickEl(win, '[data-board-template="review"]', '产品评审模板')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.modal-hint.open .confirm-card')`), {
    label: '模板确认弹窗（非空板）', timeout: 10000,
  })
  check('非空板应用模板前要确认', true)
  await clickEl(win, '.modal-hint.open .btn.primary', '确认应用模板')
  const applied = await waitFor(async () => {
    const st = await boardState(win)
    return st.nodes.length === 5 ? st : null
  }, { label: '模板应用后 5 个节点', timeout: 10000 })
  check('应用「产品评审」模板：节点数变成 5（整份替换）', applied.nodes.length === 5, String(applied.nodes.length))
  check('模板保留标题（不替用户改名）', applied.title.includes('Board E2E 标题'), applied.title)
  await shot(win, 'board-template-applied')
  await clickEl(win, '[data-board-undo]', '撤销模板')
  const undone = await waitFor(async () => {
    const st = await boardState(win)
    return st.nodes.length === beforeTpl ? st : null
  }, { label: 'undo 回到模板前', timeout: 10000 })
  check('模板进撤销栈：undo 回到应用前的节点数', undone.nodes.length === beforeTpl, `${beforeTpl} → ${undone.nodes.length}`)

  // —— 复制画板：新产物（列表 +1）→ 打开副本 → 原件标题不被覆盖 ——
  const beforeDup = await boardState(win)
  await clickEl(win, '[data-board-duplicate]', '复制画板')
  const dup = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.title.includes('副本') ? st : null
  }, { label: '复制后打开新板', timeout: 30000 })
  check('复制画板：自动打开副本（标题带「副本」）', dup.title.includes('副本'), dup.title)
  check('复制画板：副本节点数与原件一致', dup.nodes.length === beforeDup.nodes.length, `${beforeDup.nodes.length} → ${dup.nodes.length}`)
  await shot(win, 'board-duplicated')
  await closeBoard(win)
  await gotoArtifacts(win)
  const cardsAfter = await hostDom(win)(`return document.querySelectorAll('.art-card[data-artifact-id]').length`)
  check('复制画板：产物列表多了一张（新 artifact id，不是覆盖原件）', cardsAfter === cardsBefore + 1, `${cardsBefore} → ${cardsAfter}`)
  await openBoardCard(win, seeded.board.id)
  const orig = await waitFor(async () => {
    const st = await boardState(win)
    return st.page ? st : null
  }, { label: '重开原件', timeout: 30000 })
  check('复制画板：原件标题没有被副本覆盖', orig.title.includes('Board E2E 标题') && !orig.title.includes('副本'), orig.title)
  await closeBoard(win)

  console.log('\n[8/8] 多画布 MVP：切换器 / 产物页新建画布 / 画布模式')

  // —— 8.1 顶栏画布切换器：列出当前板 + 新建空白画布 → 新板 → 切回原板 ——
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  // 等**文档标题**就绪再读切换器：board 页面先挂载、文档随后到，早读会拿到回退文案。
  await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.title.includes('Board E2E 标题') ? st : null
  }, { label: '重开 Board 且文档标题就绪（多画布段落）', timeout: 30000 })
  const switcher = await waitFor(() => hostDom(win)(`
    const b = document.querySelector('[data-board-canvas-switcher]')
    if (!b) return null
    const r = b.getBoundingClientRect()
    return { label: (b.textContent || '').trim(), w: Math.round(r.width), h: Math.round(r.height) }
  `), { label: '顶栏画布切换器', timeout: 15000 })
  check('顶栏显示画布切换器（当前画布名）', switcher.label.length > 0 && switcher.w > 40 && switcher.h > 10,
    JSON.stringify(switcher))
  // P1 回归：7/8 把**文档标题**改成了「Board E2E 标题」（产物标题没变）。切换器按钮
  // 必须显示文档标题 —— 否则用户改完名，切换器还显示旧产物名，看起来像没改成功。
  check('切换器按钮显示 Board 文档标题（不是旧产物名）', switcher.label.includes('Board E2E 标题'),
    switcher.label)

  await clickEl(win, '[data-board-canvas-switcher]', '打开画布切换器')
  const menu = await waitFor(() => hostDom(win)(`
    const m = document.querySelector('[data-board-canvas-menu]')
    if (!m) return null
    const items = [...m.querySelectorAll('[data-board-canvas-item]')].map((x) => ({
      id: x.getAttribute('data-board-canvas-item'),
      checked: x.getAttribute('aria-checked') === 'true',
      title: (x.textContent || '').trim(),
    }))
    const newBtn = m.querySelector('[data-board-canvas-new]')
    return { items, hasNew: !!newBtn, newDisabled: !!newBtn && newBtn.disabled }
  `), { label: '画布切换器菜单', timeout: 15000 })
  check('切换器列出当前画布', menu.items.some((x) => x.id === seeded.board.id), JSON.stringify(menu.items))
  check('当前画布在菜单里被标记为选中', menu.items.find((x) => x.id === seeded.board.id)?.checked === true,
    JSON.stringify(menu.items))
  check('切换器菜单的当前项也显示文档标题', (menu.items.find((x) => x.id === seeded.board.id)?.title || '').includes('Board E2E 标题'),
    JSON.stringify(menu.items))
  check('切换器有「新建空白画布」且可点（可写工作区）', menu.hasNew === true && menu.newDisabled === false,
    JSON.stringify({ hasNew: menu.hasNew, disabled: menu.newDisabled }))
  await shot(win, 'board-canvas-switcher')

  await clickEl(win, '[data-board-canvas-new]', '新建空白画布')
  const blank = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.nodes.length === 0 ? st : null
  }, { label: '新建空白画布后打开新板', timeout: 30000 })
  check('新建空白画布：新板打开且没有节点', blank.page === true && blank.nodes.length === 0, String(blank.nodes.length))

  await clickEl(win, '[data-board-canvas-switcher]', '重新打开画布切换器')
  const afterNew = await waitFor(() => hostDom(win)(`
    const items = [...document.querySelectorAll('[data-board-canvas-item]')].map((x) => ({
      id: x.getAttribute('data-board-canvas-item'),
      checked: x.getAttribute('aria-checked') === 'true',
    }))
    return items.length >= 2 ? { items } : null
  `), { label: '切换器里出现第二块画布', timeout: 20000 })
  const newId = afterNew.items.find((x) => x.checked)?.id || ''
  check('新建画布后切换器列出第二块板', afterNew.items.length >= 2, JSON.stringify(afterNew.items))
  check('当前项切到新画布（不再是原板）', !!newId && newId !== seeded.board.id, String(newId))
  await shot(win, 'board-canvas-new')

  await clickEl(win, `[data-board-canvas-item="${seeded.board.id}"]`, '切回原画布')
  const switchedBack = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.nodes.length >= 2 ? st : null
  }, { label: '切回原画布（节点回来）', timeout: 30000 })
  check('点击切换器列表项切回原画布', switchedBack.nodes.length >= 2, String(switchedBack.nodes.length))
  check('切回后仍是原板的文档标题', switchedBack.title.includes('Board E2E 标题'), switchedBack.title)
  await shot(win, 'board-canvas-switched-back')
  await closeBoard(win)

  // —— 8.2 产物页「新建画布」：成功后关闭产物页，Board 必须可见 ——
  // 回归的正是验收缺陷：Board 在产物页**下面**打开，不关页就永远被盖住。
  await gotoArtifacts(win)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.artifacts-page')`), {
    label: '产物页', timeout: 20000,
  })
  await clickEl(win, '[data-artifacts-new-canvas]', '产物页「新建画布」')
  const closed = await waitFor(async () => {
    const v = await hostDom(win)(`
      return {
        artifacts: !!document.querySelector('.artifacts-page'),
        board: !!document.querySelector('[data-board="1"]'),
      }
    `)
    return v && !v.artifacts && v.board ? v : null
  }, { label: '新建画布后产物页关闭且 Board 可见', timeout: 30000 })
  check('产物页「新建画布」：页面关闭，Board 可见', closed.artifacts === false && closed.board === true,
    JSON.stringify(closed))
  await shot(win, 'artifacts-new-canvas')
  await closeBoard(win)

  // —— 8.3 产物标签右键「画布模式」：新画布包含该产物节点（版本 = 标签上那一版） ——
  await gotoArtifacts(win)
  await clickEl(win, `.art-card[data-artifact-id="${seeded.page.id}"]`, 'HTML 产物卡片')
  const tabInfo = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('.rtab.on')
    if (!el) return null
    const text = (el.textContent || '').trim()
    const m = /v([0-9]+)/.exec(text)
    return { text, version: m ? Number(m[1]) : 0 }
  `), { label: 'HTML 产物标签', timeout: 30000 })
  const tab = await waitFor(() => rectOf(win, '.rtab.on'), { label: '激活标签的位置', timeout: 15000 })
  await realRightClick(win, tab.x, tab.y)
  await sleep(250)
  if (!(await hostDom(win)(`return !!document.querySelector('[data-ctx-canvas]')`))) {
    // 与 openDesign 同一个兜底：sendInputEvent 的右键在部分 macOS 组合下不合成 contextmenu。
    await hostDom(win)(`
      const el = document.querySelector('.rtab.on')
      if (!el) return false
      const r = el.getBoundingClientRect()
      el.dispatchEvent(new MouseEvent('contextmenu', {
        bubbles: true, cancelable: true, button: 2, buttons: 2,
        clientX: r.left + r.width / 2, clientY: r.top + r.height / 2,
      }))
      return true
    `)
  }
  await waitFor(() => hostDom(win)(`
    const b = document.querySelector('[data-ctx-canvas]')
    return !!b && !b.disabled
  `), { label: '标签菜单「画布模式」', timeout: 15000 })
  await shot(win, 'board-ctx-canvas-menu')
  await clickEl(win, '[data-ctx-canvas]', '画布模式')
  const wrapped = await waitFor(async () => {
    const st = await boardState(win)
    const arts = st.nodes.filter((n) => n.artifactId)
    return st.page && arts.length === 1 && arts[0].artifactId === seeded.page.id ? st : null
  }, { label: '画布模式打开新板且包含该产物', timeout: 30000 })
  const wrappedArt = wrapped.nodes.filter((n) => n.artifactId)
  check('画布模式：新画布只包含被右键的那一个产物节点', wrappedArt.length === 1 && wrappedArt[0].artifactId === seeded.page.id,
    JSON.stringify(wrappedArt.map((n) => n.artifactId)))
  check('画布模式：节点钉住的是标签上那一版',
    tabInfo.version > 0 ? wrappedArt[0]?.version === tabInfo.version : (wrappedArt[0]?.version || 0) > 0,
    `tab=${tabInfo.text} node=v${wrappedArt[0]?.version}`)
  check('画布模式：新板标题带「画布」后缀', wrapped.title.includes('画布'), wrapped.title)
  await shot(win, 'board-canvas-mode')
  await closeBoard(win)

  console.log(`\n${fails.length ? '❌' : '✅'} Board e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

const dataDir = makeTemp('hai-board-e2e-data-')
const ws = makeTemp('hai-board-e2e-ws-')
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
    console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
    if (mainWin && !mainWin.isDestroyed()) {
      try {
        const dump = await mainWin.webContents.executeJavaScript(`({
          text: (document.body.innerText || '').slice(0, 2000),
          board: !!document.querySelector('[data-board="1"]'),
          tabs: [...document.querySelectorAll('.rtab')].map((x) => x.textContent.trim().slice(0, 30)),
        })`)
        console.error('[debug]', JSON.stringify(dump, null, 2))
      } catch { /* ignore */ }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
