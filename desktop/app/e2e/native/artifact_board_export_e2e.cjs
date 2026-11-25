// artifact_board_export_e2e.cjs —— Board 导出（P1-8）的 Electron 原生 e2e（不用 Playwright）。
//
// 覆盖：
//   1. 临时 HOME + 临时工作区，seed 一个已发布的 Board（1 个 ArtifactNode + 1 张卡片 + 1 条连线）；
//   2. 顶栏「导出」菜单：三项格式都在、Esc 关闭、点外部关闭、点菜单项不惊动画布视口；
//   3. JSON：落盘 → 可解析 → **线上形状**（节点带 frame、没有渲染侧的 type）→ 节点数/标题/版本对；
//   4. PNG：落盘 → PNG 魔数 → nativeImage 能解码（不是空图）→ 导出前选中的节点导出后仍选中；
//   5. PDF：落盘 → %PDF 头 → %%EOF 收尾 → 字节数合理；
//   6. 三种导出都**不发布新版本**：`<root>/<id>/v*` 目录集合与源 board.json 字节都没变。
//
// 为什么不用 Playwright：与其它 Board/白板 e2e 同一口径（见 artifact_board_e2e.cjs 文件头）。
// 保存路径由主进程在 HAI_E2E=1 时固定成 `<root>/exports/board-<id>-v<N>.<ext>`（全局库根的
// exports/）—— 系统「另存为」在无头环境里点不动，也测不出「文件真的写出来了吗」；渲染层拿不到
// 路径，只能由主进程拼。
//
// 用法：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   go build -o desktop/app/dist/hai-bridge ./desktop/bridge
//   GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-board-export \
//     npm run e2e:workbench-board-export:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
const { app, nativeImage } = require('electron')
const { execFileSync } = require('node:child_process')
const { createHash } = require('node:crypto')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const art = require('./_artifacts_root.cjs')
const seed = require('./_seed.cjs')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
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

async function realClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(50)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  return { x: px, y: py }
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

async function rectOfMatch(win, selector, re) {
  return await hostDom(win)(`
    const re = new RegExp(${JSON.stringify(re.source)}, ${JSON.stringify(re.flags)})
    const el = [...document.querySelectorAll(${JSON.stringify(selector)})]
      .find((x) => re.test(x.getAttribute('aria-label') || '') || re.test((x.textContent || '').trim()))
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, w: r.width, h: r.height }
  `)
}

async function boxOf(win, selector) {
  return await hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { left: r.left, top: r.top, w: r.width, h: r.height }
  `)
}

/** 节点中心（CSS px）：节点会随视口/几何变化，点之前现取一次。 */
async function nodeCenter(win, id) {
  return await waitFor(() => hostDom(win)(`
    const el = document.querySelector('[data-board-node-id="' + ${JSON.stringify(id)} + '"], .wb-el[data-el-id="' + ${JSON.stringify(id)} + '"]')
    if (!el) return null
    const r = el.getBoundingClientRect()
    if (!r.width || !r.height) return null
    return { x: Math.round(r.left + r.width / 2), y: Math.round(r.top + r.height / 2) }
  `), { label: `节点 ${id} 位置`, timeout: 15000 })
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
    const parsed = seed.run('seed_board', [ws])
    if (!parsed.board?.id || !parsed.page?.id) throw new Error(`种子没有回 board/page：${JSON.stringify(parsed)}`)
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

/** 画布状态：节点几何/选中态 + 顶栏导出按钮的忙碌态 + 菜单是否打开。 */
function boardState(win) {
  return hostDom(win)(`
    const q = (s) => document.querySelector(s)
    const nodes = [...document.querySelectorAll('[data-board-node-id], .wb-el[data-el-id]')].map((el) => ({
      id: el.getAttribute('data-board-node-id') || el.getAttribute('data-el-id') || '',
      artifactId: el.getAttribute('data-artifact-id') || '',
      selected: el.classList.contains('is-selected'),
      left: el.style.left, top: el.style.top,
    }))
    const btn = q('[data-board-export]')
    return {
      page: !!q('[data-board="1"]'),
      title: (q('[data-board-title]')?.textContent || '').trim(),
      nodes,
      zoom: (q('.board-zoom')?.textContent || '').trim(),
      exportBtn: btn ? {
        busy: btn.getAttribute('aria-busy'),
        expanded: btn.getAttribute('aria-expanded'),
        disabled: btn.disabled === true,
        text: (btn.textContent || '').trim(),
      } : null,
      menuOpen: !!q('[data-board-export-menu]'),
      formats: [...document.querySelectorAll('[data-board-export-format]')].map((b) => b.getAttribute('data-board-export-format')),
    }
  `)
}

/**
 * 给 toast 与导出按钮装记录器。
 *
 * toast 2.6s 就消失了，「导出完成后有带路径的 toast」只能靠 MutationObserver 留档 ——
 * 轮询会偶发错过（导出快的时候它可能在我们第一次读之前就已经弹完）。
 * aria-busy 同理：忙碌态可能只存在几十毫秒，但属性变化一定会被观察到。
 */
function installRecorders(win) {
  return hostDom(win)(`
    if (!window.__e2eExport) {
      window.__e2eExport = { toasts: [], busy: [] }
      const push = () => {
        const t = document.querySelector('.toast-msg')
        const txt = (t?.textContent || '').trim()
        if (!txt) return
        if (window.__e2eExport.toasts[window.__e2eExport.toasts.length - 1] !== txt) window.__e2eExport.toasts.push(txt)
      }
      new MutationObserver(push).observe(document.body, { childList: true, subtree: true, characterData: true })
      const watch = () => {
        const btn = document.querySelector('[data-board-export]')
        if (!btn) return requestAnimationFrame(watch)
        window.__e2eExport.busy.push(btn.getAttribute('aria-busy'))
        new MutationObserver(() => {
          window.__e2eExport.busy.push(btn.getAttribute('aria-busy'))
        }).observe(btn, { attributes: true, attributeFilter: ['aria-busy'] })
      }
      watch()
    }
    return true
  `)
}

function readRecorders(win) {
  return hostDom(win)(`return window.__e2eExport ? JSON.parse(JSON.stringify(window.__e2eExport)) : null`)
}

/**
 * 打开菜单 → 点某个格式 → 等落盘。
 *
 * 判据是**文件真的出现了**（而不是按钮文案）：导出是异步的，文件是唯一的硬证据。
 */
async function exportFormat(win, format, filePath) {
  const st = await boardState(win)
  if (!st.menuOpen) await clickEl(win, '[data-board-export]', '顶栏「导出」按钮')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-export-format="${format}"]')`), {
    label: `导出菜单项 ${format}`,
    timeout: 15000,
  })
  await clickEl(win, `[data-board-export-format="${format}"]`, `导出 ${format}`)
  await waitFor(() => fs.existsSync(filePath) && fs.statSync(filePath).size > 0, {
    label: `${format} 文件落盘`,
    timeout: 60000,
    interval: 100,
  })
  // 落盘 ≠ 收尾：等按钮从忙碌态回到 idle，后面读 toast/画布状态才是稳定的。
  await waitFor(async () => {
    const s = await boardState(win)
    return s.exportBtn && s.exportBtn.busy === 'false' && !s.exportBtn.disabled
  }, { label: `${format} 导出收尾`, timeout: 30000 })
}

/** 版本目录集合 + 源 board.json 指纹：导出**不许**改动它们（不发布、不写 board.json）。 */
function snapshotStore(root, boardId, boardEntry) {
  const dir = art.artifactDir(root, String(boardId))
  let versions = []
  try {
    versions = fs.readdirSync(dir).filter((n) => /^v\d+$/.test(n)).sort((a, b) => Number(a.slice(1)) - Number(b.slice(1)))
  } catch { /* 还没有目录 */ }
  const entryAbs = art.sourcePath(root, boardEntry)
  const raw = fs.existsSync(entryAbs) ? fs.readFileSync(entryAbs) : Buffer.alloc(0)
  return {
    versions,
    latest: versions.length ? Number(versions[versions.length - 1].slice(1)) : 0,
    entryHash: createHash('sha256').update(raw).digest('hex'),
    entryBytes: raw.length,
  }
}

/**
 * 版本库里那份 board.json 的 schema。
 *
 * seed 故意写成 **schema 1**（旧板，见 seed_board/main.go）：断言导出结果是 2 时，
 * 只有源那份仍是 1 才说明走的是「旧板 → 读入归一化 → 写出 2」这条升级路径，
 * 而不是"常量刚好等于 2"。
 */
function sourceSchema(root, boardEntry) {
  try {
    return JSON.parse(fs.readFileSync(art.sourcePath(root, boardEntry), 'utf8')).schema
  } catch {
    return null
  }
}

const PNG_MAGIC = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])

async function main(win) {
  const ROOT = art.root()
  const seeded = seedBoard(ws)
  const boardId = seeded.board.id
  const boardVersion = seeded.board.version
  // Board 导出是独立通道（不是 artifact:export）：文件名自带 id/版本，平铺在 `<root>/exports/`。
  const exportsDir = art.exportsDir(ROOT)
  check('全局库根在临时 HOME 下', ROOT === path.join(dataDir, '.go-code', 'artifacts'), ROOT)
  check('工作区里没有旧导出目录', !fs.existsSync(path.join(ws, 'exports')) && !fs.existsSync(path.join(ws, '.artifacts')), ws)
  const fileOf = (ext) => path.join(exportsDir, `board-${boardId}-v${boardVersion}.${ext}`)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · Board ${boardId} v${boardVersion}；Page ${seeded.page.id} v${seeded.page.version}`)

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

  console.log('\n[1/6] 打开 Board')
  await gotoArtifacts(win)
  await openBoardCard(win, boardId)
  const first = await waitFor(async () => {
    const st = await boardState(win)
    return st.page && st.nodes.length >= 2 && st.exportBtn ? st : null
  }, { label: 'Board 节点与导出按钮', timeout: 30000 })
  check('打开的是 Board DOM 页面', first.page === true)
  check('Board 标题正确', first.title.includes('Board 演示'), first.title)
  check('顶栏有「导出」按钮', !!first.exportBtn, JSON.stringify(first.exportBtn))
  check('空闲时导出按钮可用且 aria-busy=false', first.exportBtn.disabled === false && first.exportBtn.busy === 'false', JSON.stringify(first.exportBtn))
  await installRecorders(win)
  // 基线：之后的每一次导出都不许改动版本库与 board.json。
  const before = snapshotStore(ROOT, boardId, seeded.board.entry)
  console.log(`  · 导出前版本：${before.versions.join(',') || '(空)'}`)
  await shot(win, 'board-export-idle')

  console.log('\n[2/6] 菜单：三项格式 / Esc 关闭 / 点外部关闭 / 点菜单不惊动画布')
  await clickEl(win, '[data-board-export]', '顶栏「导出」按钮')
  const opened = await waitFor(async () => {
    const st = await boardState(win)
    return st.menuOpen ? st : null
  }, { label: '导出菜单打开', timeout: 10000 })
  check('菜单打开且 aria-expanded=true', opened.menuOpen && opened.exportBtn.expanded === 'true', JSON.stringify(opened.exportBtn))
  check('菜单有三项：json / png / pdf',
    ['json', 'png', 'pdf'].every((f) => opened.formats.includes(f)) && opened.formats.length === 3,
    JSON.stringify(opened.formats))
  await shot(win, 'board-export-menu')

  // 菜单开着时点菜单本身（不是某一项）既不该关菜单，也不该把事件漏给画布。
  // 落点取「上边距正中」：y 在 5px 内边距里（一定不是菜单项），x 居中（避开 10px 圆角
  // 的命中裁剪 —— 圆角外的点会穿透到下层，那测的就不是菜单了）。
  const menuBox = await boxOf(win, '[data-board-export-menu]')
  const zoomBefore = opened.zoom
  await realClick(win, menuBox.left + menuBox.w / 2, menuBox.top + 2)
  await sleep(150)
  const afterMenuClick = await boardState(win)
  check('点菜单空白处不关菜单', afterMenuClick.menuOpen === true)
  check('点菜单不改变画布缩放', afterMenuClick.zoom === zoomBefore, `${zoomBefore} → ${afterMenuClick.zoom}`)

  // Esc：只关菜单。BoardCanvas 把 Esc 当「清空选区」，所以这里同时断言选区没被清。
  const firstNode = await nodeCenter(win, first.nodes[0].id)
  await realClick(win, firstNode.x, firstNode.y)
  await sleep(200)
  const selBefore = (await boardState(win)).nodes.some((n) => n.selected)
  check('点节点后确实选中了（下面「Esc 不清空选区」才有意义）', selBefore === true,
    JSON.stringify((await boardState(win)).nodes.map((n) => [n.id, n.selected])))
  await clickEl(win, '[data-board-export]', '再次打开导出菜单')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-export-menu]')`), { label: '导出菜单（第二次）' })
  await realCombo(win, 'Escape')
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-export-menu]')`), { label: 'Esc 关闭菜单', timeout: 10000 })
  const afterEsc = await boardState(win)
  check('Esc 关闭菜单', afterEsc.menuOpen === false)
  check('Esc 只关菜单，不清空选区', afterEsc.nodes.some((n) => n.selected) === selBefore,
    `before=${selBefore} after=${afterEsc.nodes.some((n) => n.selected)}`)
  check('Esc 之后页面仍是 Board', afterEsc.page === true)

  // 点外部关闭：点画布空白处（也会顺带清空选区，那正是画布的既有行为）。
  await clickEl(win, '[data-board-export]', '第三次打开导出菜单')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-board-export-menu]')`), { label: '导出菜单（第三次）' })
  const canvasBox = await boxOf(win, '.board-canvas')
  await realClick(win, canvasBox.left + 24, canvasBox.top + 24)
  await waitFor(() => hostDom(win)(`return !document.querySelector('[data-board-export-menu]')`), { label: '点外部关闭菜单', timeout: 10000 })
  check('点画布外部关闭菜单', true)

  console.log('\n[3/6] 导出 JSON')
  const jsonPath = fileOf('json')
  await exportFormat(win, 'json', jsonPath)
  check('JSON 文件存在且非空', fs.existsSync(jsonPath) && fs.statSync(jsonPath).size > 0, jsonPath)
  check('JSON 文件名带版本', path.basename(jsonPath) === `board-${boardId}-v${boardVersion}.json`, path.basename(jsonPath))
  let doc = null
  try {
    doc = JSON.parse(fs.readFileSync(jsonPath, 'utf8'))
  } catch (e) {
    check('JSON 可解析', false, e.message)
  }
  if (doc) {
    check('JSON 可解析', true)
    // P2-D 起 BOARD_SCHEMA = 3（comments 子系统）；导出走 boardToWire 写 3。
    // 旧断言 schema === 1 是 P0 之前留下的，与产品行为矛盾（见 DESIGN_WORKBENCH §12.2.9 已知边界 6）。
    const srcSchema = sourceSchema(ROOT, seeded.board.entry)
    check('JSON schema=3（BOARD_SCHEMA，P2-D 起）', doc.schema === 3, String(doc.schema))
    check('源 board.json 仍是 schema 1（导出只读，不原地升级旧板）', srcSchema === 1, String(srcSchema))
    check('JSON 标题正确', doc.title === 'Board 演示', String(doc.title))
    check('JSON 节点数正确（2）', Array.isArray(doc.nodes) && doc.nodes.length === 2, JSON.stringify(doc.nodes?.length))
    check('JSON 连线数正确（1）', Array.isArray(doc.edges) && doc.edges.length === 1, JSON.stringify(doc.edges?.length))
    // 线上形状：节点用 frame，且**没有**渲染侧的 type/kind 之外的旧判别键。
    const allFramed = (doc.nodes || []).every((n) => n && n.frame && ['x', 'y', 'w', 'h'].every((k) => typeof n.frame[k] === 'number'))
    check('JSON 节点是线上形状（frame 绝对定位）', allFramed, JSON.stringify((doc.nodes || []).map((n) => n.frame)))
    check('JSON 节点没有渲染侧的 type 字段', (doc.nodes || []).every((n) => !('type' in n)), JSON.stringify((doc.nodes || []).map((n) => Object.keys(n))))
    const art = (doc.nodes || []).find((n) => n.kind === 'artifact')
    check('JSON 里 ArtifactNode 钉住 seed 的版本', art?.artifact?.version === seeded.page.version, JSON.stringify(art?.artifact))
    check('JSON 里 ArtifactNode 保留 display（渲染提示不丢）', art?.artifact?.display === 'snapshot', JSON.stringify(art?.artifact))
    check('JSON 带 viewport（与画布同一视角，x/y/k 都是有限数）',
      !!doc.viewport && ['x', 'y', 'k'].every((k) => typeof doc.viewport[k] === 'number' && Number.isFinite(doc.viewport[k])),
      JSON.stringify(doc.viewport))
  }

  console.log('\n[4/6] 导出 PNG（先选中一个节点，验证导出后选区恢复）')
  const cardNode = first.nodes.find((n) => !n.artifactId) || first.nodes[0]
  const cardCenter = await nodeCenter(win, cardNode.id)
  await realClick(win, cardCenter.x, cardCenter.y)
  const selected = await waitFor(async () => {
    const st = await boardState(win)
    return st.nodes.some((n) => n.id === cardNode.id && n.selected) ? st : null
  }, { label: '节点被选中', timeout: 10000 })
  const geomBefore = selected.nodes.map((n) => `${n.id}:${n.left},${n.top}`).join('|')
  const pngPath = fileOf('png')
  await exportFormat(win, 'png', pngPath)
  const pngBuf = fs.existsSync(pngPath) ? fs.readFileSync(pngPath) : Buffer.alloc(0)
  check('PNG 文件存在且非空', pngBuf.length > 0, `${pngBuf.length} bytes`)
  check('PNG 魔数是 89 50 4E 47 0D 0A 1A 0A', pngBuf.length >= 8 && pngBuf.subarray(0, 8).equals(PNG_MAGIC), pngBuf.subarray(0, 8).toString('hex'))
  check('PNG 体积合理（> 2KB）', pngBuf.length > 2048, `${pngBuf.length} bytes`)
  // 用 Electron 自己解码：能解出非空图 = 不是「魔数对但内容是坏图」。
  let pngImg = null
  try {
    pngImg = nativeImage.createFromPath(pngPath)
  } catch { /* 交给下面的断言报 */ }
  const pngSize = pngImg && !pngImg.isEmpty() ? pngImg.getSize() : { width: 0, height: 0 }
  check('PNG 能被解码成非空图', !!pngImg && !pngImg.isEmpty(), JSON.stringify(pngSize))
  check('PNG 尺寸像画布（宽高都 > 200）', pngSize.width > 200 && pngSize.height > 200, JSON.stringify(pngSize))
  const afterPng = await boardState(win)
  check('导出后选区已恢复', afterPng.nodes.some((n) => n.id === cardNode.id && n.selected),
    JSON.stringify(afterPng.nodes.map((n) => [n.id, n.selected])))
  check('导出没有惊动画布视口（节点几何不变）',
    afterPng.nodes.map((n) => `${n.id}:${n.left},${n.top}`).join('|') === geomBefore,
    `${geomBefore} → ${afterPng.nodes.map((n) => `${n.id}:${n.left},${n.top}`).join('|')}`)
  await shot(win, 'board-export-png-done')

  console.log('\n[5/6] 导出 PDF')
  const pdfPath = fileOf('pdf')
  await exportFormat(win, 'pdf', pdfPath)
  const pdfBuf = fs.existsSync(pdfPath) ? fs.readFileSync(pdfPath) : Buffer.alloc(0)
  check('PDF 文件存在且非空', pdfBuf.length > 0, `${pdfBuf.length} bytes`)
  check('PDF 头是 %PDF-', pdfBuf.subarray(0, 5).toString('latin1') === '%PDF-', pdfBuf.subarray(0, 5).toString('latin1'))
  check('PDF 体积合理（> 1KB）', pdfBuf.length > 1024, `${pdfBuf.length} bytes`)
  check('PDF 以 %%EOF 收尾', pdfBuf.subarray(Math.max(0, pdfBuf.length - 2048)).includes('%%EOF'))

  console.log('\n[6/6] 导出是只读的：没有发布新版本、没有改 board.json')
  const after = snapshotStore(ROOT, boardId, seeded.board.entry)
  check('版本目录集合未变', after.versions.join(',') === before.versions.join(','), `${before.versions.join(',')} → ${after.versions.join(',')}`)
  check('latest 版本未变', after.latest === before.latest, `v${before.latest} → v${after.latest}`)
  check('latest 就是 seed 的版本', after.latest === boardVersion, `v${after.latest} vs v${boardVersion}`)
  check('源 board.json 字节未变', after.entryHash === before.entryHash && after.entryBytes === before.entryBytes,
    `${before.entryBytes}B/${before.entryHash.slice(0, 12)} → ${after.entryBytes}B/${after.entryHash.slice(0, 12)}`)
  const files = fs.existsSync(exportsDir) ? fs.readdirSync(exportsDir).sort() : []
  check('导出目录里正好三个文件', files.length === 3, JSON.stringify(files))

  // toast 与忙碌态：都是「不许假装成功」的一半。
  const rec = (await readRecorders(win)) || { toasts: [], busy: [] }
  check('导出期间按钮进过忙碌态（aria-busy=true）', rec.busy.includes('true'), JSON.stringify(rec.busy))
  check('完成后有带路径的成功 toast（路径是全局根的 exports/）',
    rec.toasts.some((t) => t.includes(exportsDir) && /board-/.test(t) && /json|png|pdf/i.test(t)),
    JSON.stringify(rec.toasts))

  await shot(win, 'board-export-final')
  console.log(`\n${fails.length ? '❌' : '✅'} Board 导出 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

const dataDir = makeTemp('hai-board-export-e2e-data-')
const ws = makeTemp('hai-board-export-e2e-ws-')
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
    if (e instanceof Precondition) code = 2
    if (mainWin && !mainWin.isDestroyed()) {
      try {
        const dump = await mainWin.webContents.executeJavaScript(`({
          text: (document.body.innerText || '').slice(0, 2000),
          board: !!document.querySelector('[data-board="1"]'),
          exportBtn: !!document.querySelector('[data-board-export]'),
          menu: !!document.querySelector('[data-board-export-menu]'),
        })`)
        console.error('[debug]', JSON.stringify(dump, null, 2))
      } catch { /* ignore */ }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
