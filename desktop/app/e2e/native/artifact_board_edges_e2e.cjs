// artifact_board_edges_e2e.cjs —— P0-2「Board 连线手势」的 Electron 原生 e2e（不用 Playwright）。
//
// 单独成文件而不是塞进 artifact_board_e2e.cjs：那边是「产物 ↔ Board ↔ FocusView」的主线，
// 连线手势有自己的 seed 前置、自己的恢复收尾，混在一条 900 行的脚本里谁都改不动。
//
// 覆盖（全部是用户真实输入：sendInputEvent 走 Chromium 输入管线）：
//   1. seed 的 e1 渲染成可交互连线（data-board-edge-id / role=button / tabIndex / aria-label）；
//   2. 点边选中：选中样式 + 箭头 marker 变色 + 与节点选中互斥（双向）；
//   3. 键盘：聚焦边 → Enter 选中 → Esc 清选中；
//   4. 双击边 → 标签内联编辑（data-board-edge-label-input）→ Enter 提交 → 落盘（引用 → 依赖）；
//   5. Delete 删除选中边（applyOps disconnect）→ Cmd+Z 恢复（标签一并回来）；
//   6. 端口拖拽：选中节点出现 4 个端口 → 拖出 data-board-edge-preview → 松手建边 → 落盘；
//      方向必须是 **c1 → n-page**（seed 的 e1 就是 n-page → c1，反着拉会被判成重复边）；
//      再拖一次同样的 c1 → n-page：不建重复边，给出可见提示；
//   7. 收尾：删掉新建的那条边、清选区，board.json 回到 1 条边（e1 · 标签「依赖」）。
//
// 用法（不需要改 package.json）：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-board-edges \
//     npx electron e2e/native/artifact_board_edges_e2e.cjs
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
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
  return { x: px, y: py }
}

async function realDrag(win, from, to, steps = 10) {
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

/** 拖动，但**在松手前**跑一次 probe：预览线只存在于按下期间，松手后就查不到了。 */
async function realDragProbe(win, from, to, probe, steps = 10) {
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
  const seen = probe ? await probe() : null
  wc.sendInputEvent({ type: 'mouseUp', x: x2, y: y2, button: 'left', clickCount: 1 })
  return seen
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

async function clickEl(win, selector, label) {
  const r = await waitFor(() => rectOf(win, selector), { label, timeout: 30000 })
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
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `), { label, timeout: 30000 })
  return await realClick(win, r.x, r.y)
}

/** 受控 input 的正确写法：绕过 React 的 value 追踪，再派发原生 input 事件。 */
async function setInputValue(win, selector, value) {
  return await hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return false
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set
    setter.call(el, ${JSON.stringify(value)})
    el.dispatchEvent(new Event('input', { bubbles: true }))
    return true
  `)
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
      selected: el.classList.contains('is-selected'),
      text: (el.textContent || '').trim().slice(0, 200),
      box: box(el),
    }))
    return {
      page: !!q('[data-board="1"]'),
      title: (q('[data-board-title]')?.textContent || '').trim(),
      nodes,
      edges: document.querySelectorAll('[data-board-edge-id]').length,
      edgeIds: [...document.querySelectorAll('[data-board-edge-id]')].map((el) => el.getAttribute('data-board-edge-id')),
      note: (q('[data-board-edge-note]')?.textContent || '').trim(),
      labelInput: !!q('[data-board-edge-label-input]'),
    }
  `)
}

/** 一条边的全部可断言信息；x/y 是**路径中点**的屏幕坐标（视口/缩放变了也准）。 */
function edgeGeom(win, id) {
  return hostDom(win)(`
    const id = ${JSON.stringify(id)}
    const g = document.querySelector('[data-board-edge-id="' + id + '"]')
    if (!g) return null
    const hit = g.querySelector('.board-edge-hit')
    const line = g.querySelector('.board-edge-line')
    if (!hit || !line) return null
    const len = hit.getTotalLength()
    const pt = hit.getPointAtLength(len / 2)
    const m = hit.getScreenCTM()
    return {
      x: Math.round(m.a * pt.x + m.c * pt.y + m.e),
      y: Math.round(m.b * pt.x + m.d * pt.y + m.f),
      label: (g.querySelector('text')?.textContent || '').trim(),
      selected: g.getAttribute('data-board-edge-selected') === '1',
      role: g.getAttribute('role'),
      tabIndex: Number(g.getAttribute('tabindex')),
      aria: g.getAttribute('aria-label') || '',
      marker: line.getAttribute('marker-end') || '',
      hitWidth: getComputedStyle(hit).strokeWidth,
    }
  `)
}

function selectedNodeIds(win) {
  return hostDom(win)(`
    return [...document.querySelectorAll('[data-board-node-id].is-selected, .wb-el[data-el-id].is-selected')]
      .map((el) => el.getAttribute('data-board-node-id') || el.getAttribute('data-el-id'))
  `)
}

async function nodeCenter(win, id) {
  return await hostDom(win)(`
    const id = ${JSON.stringify(id)}
    const el = document.querySelector('[data-board-node-id="' + id + '"], .wb-el[data-el-id="' + id + '"]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { cx: Math.round(r.left + r.width / 2), cy: Math.round(r.top + r.height / 2) }
  `)
}

async function main(win) {
  const seeded = seedBoard(ws)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · Board ${seeded.board.id} v${seeded.board.version}；Page ${seeded.page.id} v${seeded.page.version}`)
  // board.json 的源文件：落盘断言直接读它（保存 = 发布新版本，源文件会被重写）。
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

  console.log('\n[1/7] 打开 Board：seed 的 e1 渲染成可交互连线')
  await gotoArtifacts(win)
  await openBoardCard(win, seeded.board.id)
  const opened = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.nodes.length >= 2 && st.edges === 1 ? st : null
  }, { label: 'Board + 一条连线', timeout: 30000 })
  check('Board 打开且渲染 1 条边', opened.edges === 1, JSON.stringify(opened.edgeIds))
  const e1 = await waitFor(() => edgeGeom(win, 'e1'), { label: 'e1 渲染', timeout: 15000 })
  check('边带 data-board-edge-id / role=button / tabIndex=0',
    e1.role === 'button' && e1.tabIndex === 0, JSON.stringify({ role: e1.role, tabIndex: e1.tabIndex }))
  check('aria-label 带 from → to 与标签', /n-page → c1/.test(e1.aria) && e1.aria.includes('引用'), e1.aria)
  check('seed 标签「引用」画在线上', e1.label === '引用', e1.label)
  check('命中区是宽透明 path（≈16px，不是 1.25px 的线）',
    parseFloat(e1.hitWidth) >= 12, e1.hitWidth)
  await shot(win, 'edges-open')

  console.log('\n[2/7] 点边选中：样式 / 箭头 marker / 与节点选中互斥')
  const pageC = await nodeCenter(win, 'n-page')
  await realClick(win, pageC.cx, pageC.cy)
  const nodeSel = await waitFor(async () => {
    const ids = await selectedNodeIds(win)
    return ids.length === 1 ? ids : null
  }, { label: '先选中节点', timeout: 8000 })
  check('点节点 → 节点选中', nodeSel[0] === 'n-page', JSON.stringify(nodeSel))
  await realClick(win, e1.x, e1.y)
  const sel = await waitFor(async () => {
    const g = await edgeGeom(win, 'e1')
    return g?.selected ? g : null
  }, { label: 'e1 选中', timeout: 8000 })
  check('点击边 → data-board-edge-selected=1', sel.selected === true)
  check('选中后箭头 marker 换成选中色', sel.marker === 'url(#bd-ah-sel)', sel.marker)
  const noNode = await selectedNodeIds(win)
  check('选中边时节点选区被清空（互斥）', noNode.length === 0, JSON.stringify(noNode))
  await realClick(win, pageC.cx, pageC.cy)
  const flipped = await waitFor(async () => {
    const g = await edgeGeom(win, 'e1')
    const nodes = await selectedNodeIds(win)
    return !g.selected && nodes.length === 1 ? { g, nodes } : null
  }, { label: '点节点后边取消选中', timeout: 8000 })
  check('再选节点 → 边取消选中（互斥反向也成立）',
    flipped.nodes[0] === 'n-page', JSON.stringify(flipped.nodes))

  console.log('\n[3/7] 键盘：聚焦边 → Enter 选中 → Esc 清选中')
  const focusable = await hostDom(win)(`
    const g = document.querySelector('[data-board-edge-id="e1"]')
    if (!g) return false
    g.focus()
    return document.activeElement === g
  `)
  check('边可被聚焦（tabIndex 在 SVG 上生效）', focusable === true)
  await realCombo(win, 'Return')
  const viaKey = await waitFor(async () => {
    const g = await edgeGeom(win, 'e1')
    return g?.selected ? g : null
  }, { label: 'Enter 选中边', timeout: 6000 })
  check('焦点在边上按 Enter 选中', viaKey.selected === true)
  await realCombo(win, 'Escape')
  await waitFor(async () => {
    const g = await edgeGeom(win, 'e1')
    return g && !g.selected
  }, { label: 'Esc 清边选中', timeout: 6000 })
  check('Esc 清掉边选中', true)

  console.log('\n[4/7] 双击边 → 标签内联编辑 → Enter 提交 → 落盘')
  const at = await edgeGeom(win, 'e1')
  await realDoubleClick(win, at.x, at.y)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-edge-label-input]')`), {
    label: '标签输入框',
    timeout: 10000,
  })
  const prefilled = await hostDom(win)(`
    const el = document.querySelector('[data-board-edge-label-input]')
    return {
      value: el.value,
      allSelected: el.selectionStart === 0 && el.selectionEnd === el.value.length,
      focused: document.activeElement === el,
    }
  `)
  check('双击边打开输入框，预填旧标签并全选', prefilled.value === '引用' && prefilled.allSelected === true, JSON.stringify(prefilled))
  check('输入框自动获得焦点', prefilled.focused === true)
  await setInputValue(win, '[data-board-edge-label-input]', '依赖')
  await realCombo(win, 'Return')
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-edge-label-input]')`), {
    label: '输入框关闭',
    timeout: 6000,
  })
  const relabeled = await waitFor(async () => {
    const g = await edgeGeom(win, 'e1')
    return g?.label === '依赖' ? g : null
  }, { label: '标签已提交', timeout: 6000 })
  check('Enter 提交新标签', relabeled.label === '依赖', relabeled.label)
  check('提交后该边仍选中（可以直接 Delete）', relabeled.selected === true)
  const diskLabel = await waitFor(() => {
    const d = readBoard()
    return d && (d.edges || []).some((e) => e.id === 'e1' && e.label === '依赖') ? d : null
  }, { label: 'board.json 落盘新标签', timeout: 20000 })
  check('改标签已落盘到 board.json', true,
    JSON.stringify((diskLabel.edges || []).map((e) => [e.id, e.label])))
  check('改标签没有多出边（仍是同一条 e1）', (diskLabel.edges || []).length === 1,
    String((diskLabel.edges || []).length))
  await shot(win, 'edges-labeled')

  console.log('\n[5/7] Delete 删除选中边 → Cmd+Z 恢复（含标签）')
  await realCombo(win, 'Delete')
  await waitFor(async () => (await boardState(win)).edges === 0, { label: '边已删除', timeout: 8000 })
  check('Delete 删除选中边', true)
  const diskGone = await waitFor(() => {
    const d = readBoard()
    return d && (d.edges || []).length === 0 ? d : null
  }, { label: '删除已落盘', timeout: 20000 })
  check('删除落盘：board.json edges 为空', (diskGone.edges || []).length === 0)
  await realCombo(win, 'Z', ['meta'])
  const undone = await waitFor(async () => {
    const g = await edgeGeom(win, 'e1')
    return g?.label === '依赖' ? g : null
  }, { label: 'undo 恢复边', timeout: 8000 })
  check('Cmd+Z 恢复边，标签一并回来', undone.label === '依赖', undone.label)
  check('undo 后不残留选中（避免下一次 Delete 误删）', undone.selected === false)

  console.log('\n[6/7] 端口拖拽建边 / 重复边拒绝')
  // 方向很关键：seed 的 e1 就是 n-page → c1，从 n-page 拉过去会被判成重复边（产品行为正确）。
  // 所以建边用例从 **c1** 的端口拖到 n-page，顺带验证「反向不算重复」。
  const cardC = await nodeCenter(win, 'c1')
  await realClick(win, cardC.cx, cardC.cy)
  const ports = await waitFor(() => hostDom(win)(`
    const ps = [...document.querySelectorAll('[data-board-port]')]
    if (ps.length !== 4) return null
    return ps.map((p) => {
      const r = p.getBoundingClientRect()
      return { dir: p.getAttribute('data-board-port'), x: r.left + r.width / 2, y: r.top + r.height / 2, size: Math.round(r.width) }
    })
  `), { label: '4 个连接端口', timeout: 10000 })
  check('单选节点出现 4 个端口 top/right/bottom/left',
    ports.map((p) => p.dir).sort().join(',') === 'bottom,left,right,top', JSON.stringify(ports.map((p) => p.dir)))
  check('端口屏幕尺寸 ≈10px（--wb-k 反缩放）',
    ports.every((p) => Math.abs(p.size - 10) <= 1), JSON.stringify(ports.map((p) => p.size)))
  // c1 的 left 端口正对 n-page，且在两个节点之间的空隙里（不与 e1 的命中区、缩放手柄重叠）。
  const portL = ports.find((p) => p.dir === 'left')
  const pageC2 = await nodeCenter(win, 'n-page')
  const preview = await realDragProbe(win, { x: portL.x, y: portL.y }, { x: pageC2.cx, y: pageC2.cy }, () => hostDom(win)(`
    const p = document.querySelector('[data-board-edge-preview]')
    if (!p) return null
    return { d: p.getAttribute('d') || '', len: Math.round(p.getTotalLength()), valid: p.classList.contains('is-valid') }
  `))
  check('从端口拖出预览线 data-board-edge-preview', !!preview && preview.len > 30, JSON.stringify(preview))
  check('预览线在合法落点上变成可建边态', preview?.valid === true, JSON.stringify(preview))
  const created = await waitFor(async () => {
    const st = await boardState(win)
    return st.edges === 2 ? st : null
  }, { label: '新边创建', timeout: 10000 })
  check('松手建边：边数 1 → 2', created.edges === 2, JSON.stringify(created.edgeIds))
  const newId = created.edgeIds.find((x) => x !== 'e1')
  const fresh = await edgeGeom(win, newId)
  check('新边方向是 c1 → n-page', /c1 → n-page/.test(fresh?.aria ?? ''), String(fresh?.aria))
  check('新边没有标签（端口拖拽不带 label）', (fresh?.label ?? 'x') === '', String(fresh?.label))
  const diskTwo = await waitFor(() => {
    const d = readBoard()
    return d && (d.edges || []).length === 2 ? d : null
  }, { label: '新边落盘', timeout: 20000 })
  check('新边已落盘：board.json edges=2', true,
    JSON.stringify((diskTwo.edges || []).map((e) => [e.id, e.from, e.to])))
  check('新边 from/to 正确（c1 → n-page，反向不算重复）',
    (diskTwo.edges || []).some((e) => e.from === 'c1' && e.to === 'n-page' && e.id !== 'e1'),
    JSON.stringify(diskTwo.edges))

  const portL2 = await waitFor(() => hostDom(win)(`
    const p = document.querySelector('[data-board-port="left"]')
    if (!p) return null
    const r = p.getBoundingClientRect()
    return { x: r.left + r.width / 2, y: r.top + r.height / 2 }
  `), { label: '端口仍在（建边后节点保持选中）', timeout: 8000 })
  await realDrag(win, { x: portL2.x, y: portL2.y }, { x: pageC2.cx, y: pageC2.cy })
  const dup = await waitFor(() => hostDom(win)(`
    const n = document.querySelector('[data-board-edge-note]')
    if (!n) return null
    return { text: (n.textContent || '').trim(), edges: document.querySelectorAll('[data-board-edge-id]').length }
  `), { label: '重复连线提示', timeout: 8000 })
  check('同 from/to（c1 → n-page）不再建边，仍是 2 条', dup.edges === 2, String(dup.edges))
  check('重复连线给出可见提示', dup.text.length > 0, dup.text)
  await shot(win, 'edges-duplicate-note')

  console.log('\n[7/7] 收尾：删掉新建的边 / 清选区（e1 与它的标签留在板上）')
  const newGeom = await edgeGeom(win, newId)
  await realClick(win, newGeom.x, newGeom.y)
  const picked = await waitFor(async () => {
    const g = await edgeGeom(win, newId)
    return g?.selected ? g : null
  }, { label: '选中新建的边', timeout: 8000 })
  check('两条重合的边里点中最新那条', picked.selected === true)
  await realCombo(win, 'Delete')
  await waitFor(async () => (await boardState(win)).edges === 1, { label: '新边已删除', timeout: 8000 })
  check('删除新建的边，回到 1 条', true)

  await realCombo(win, 'Escape')
  await waitFor(() => hostDom(win)(`
    return document.querySelectorAll('[data-board-node-id].is-selected, .wb-el[data-el-id].is-selected').length === 0
      && !document.querySelector('[data-board-edge-selected]')
      && !document.querySelector('[data-board-edge-label-input]')
  `), { label: '选区与输入框已清空', timeout: 6000 })
  check('收尾后无残留选中/输入框', true)
  const finalDisk = await waitFor(() => {
    const d = readBoard()
    const edges = d?.edges || []
    return edges.length === 1 && edges[0].id === 'e1' && edges[0].label === '依赖' ? d : null
  }, { label: '收尾形态已落盘', timeout: 20000 })
  check('board.json 收尾：只剩 e1（标签「依赖」），新建的边已删除',
    true, JSON.stringify(finalDisk.edges))
  await shot(win, 'edges-cleanup')

  console.log(`\n${fails.length ? '❌' : '✅'} Board 连线 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

const dataDir = makeTemp('hai-board-edges-data-')
const ws = makeTemp('hai-board-edges-ws-')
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
      console.error(`\n⚠️ 前置不满足：${e.message}`)
      code = 2
    } else {
      console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
      if (mainWin && !mainWin.isDestroyed()) {
        try {
          const dump = await mainWin.webContents.executeJavaScript(`({
            text: (document.body.innerText || '').slice(0, 2000),
            board: !!document.querySelector('[data-board="1"]'),
            edges: [...document.querySelectorAll('[data-board-edge-id]')].map((x) => ({
              id: x.getAttribute('data-board-edge-id'),
              label: (x.querySelector('text')?.textContent || ''),
              sel: x.getAttribute('data-board-edge-selected'),
            })),
            ports: [...document.querySelectorAll('[data-board-port]')].length,
          })`)
          console.error('[debug]', JSON.stringify(dump, null, 2))
        } catch { /* ignore */ }
      }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
