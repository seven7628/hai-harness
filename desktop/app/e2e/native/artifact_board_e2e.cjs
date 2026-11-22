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
      box: box(el),
    }))
    const artifact = nodes.find((n) => n.artifactId)
    return {
      page: !!q('[data-board="1"]'),
      title: (q('[data-board-title]')?.textContent || '').trim(),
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
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-design-dock]')`), {
    label: 'Design dock 出现',
    timeout: 15000,
  })
  await sleep(700)
  return await waitFor(() => {
    const wc = webContents.getAllWebContents().find((w) => !w.isDestroyed() && /^http:\/\/127\.0\.0\.1:/.test(w.getURL()))
    return wc || null
  }, { label: '预览 WebContents', timeout: 30000 })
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
  await shot(win, 'board-open')

  console.log('\n[1.2/6] 从产物添加节点 → Delete 删除')
  await clickEl(win, '[data-board-add-artifact]', '添加产物')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-picker] .board-picker-item')`), {
    label: '产物选择器列表',
    timeout: 15000,
  })
  const pickerCount = await hostDom(win)(`return document.querySelectorAll('[data-board-picker] .board-picker-item').length`)
  check('产物选择器列出可添加产物', pickerCount > 0, String(pickerCount))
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

  console.log('\n[2/6] 真鼠标双击 ArtifactNode → FocusView')
  const node = first.artifact
  if (!node?.box) throw new Error('ArtifactNode 没有可点击 box')
  await realDoubleClick(win, node.box.cx, node.box.cy)
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board="1"]') && !!document.querySelector('.rtab.on')`), {
    label: 'FocusView（Artifact 标签）',
    timeout: 30000,
  })
  check('双击后离开 Board，进入现有 Artifact 标签', true)

  console.log('\n[3/6] FocusView → Design Mode → 选中 h1')
  const pwc = await openDesign(win)
  const selected = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1') || false`)
  check('Design Mode 里选中 h1', selected === true)
  const panel = await waitFor(() => hostDom(win)(`
    const el = document.querySelector('.art-design-panel')
    const ta = el?.querySelector('textarea')
    return ta ? { value: ta.value, disabled: ta.disabled } : null
  `), { label: '设计属性面板', timeout: 20000 })
  check('面板读模型是 h1 的文案', panel.value === 'Board Page v1', panel.value)

  // 聚光层：四块遮罩、无 glow 阴影、选区内部不铺蓝底；滚动后遮罩跟着元素走。
  const spot = await evalIn(pwc, `
    const i = window.__HAI_INSPECTOR__
    const info = i && i.overlayInfo ? i.overlayInfo() : { spots: 0, glow: 0, firstTop: null, selBg: '' }
    info.h1Top = document.querySelector('h1')?.getBoundingClientRect().top ?? null
    return info
  `)
  check('聚光层是四块遮罩（上/下/左/右）', spot.spots === 4, JSON.stringify(spot))
  check('没有 spot-glow 阴影层', spot.glow === 0, JSON.stringify(spot))
  check('选区内部不是蓝色蒙版', !/rgba?\(47,\s*123,\s*214/.test(spot.selBg), spot.selBg)
  await evalIn(pwc, `document.body.style.minHeight = '2000px'; window.scrollBy(0, 80); return true`)
  await sleep(250)
  const scrolled = await evalIn(pwc, `
    const info = window.__HAI_INSPECTOR__?.overlayInfo?.() || { spots: 0, glow: 0, firstTop: null, selBg: '' }
    info.h1Top = document.querySelector('h1')?.getBoundingClientRect().top ?? null
    return info
  `)
  check('滚动后聚光遮罩跟随元素（不是留在原地）',
    scrolled.firstTop !== null && spot.firstTop !== null && scrolled.firstTop !== spot.firstTop,
    JSON.stringify({ before: spot, after: scrolled }))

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
  await waitFor(() => hostDom(win)(`
    return !document.querySelector('[data-board="1"]')
      && !!document.querySelector('[data-design-dock]')
  `), { label: '从画布直接进入 Design dock', timeout: 30000 })
  check('画布选区条「设计」直接打开 FocusView + Design Mode', true)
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
