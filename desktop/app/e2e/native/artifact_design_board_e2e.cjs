#!/usr/bin/env electron
// artifact_design_board_e2e.cjs —— design 产物（多画板 + tokens lint 种子）的 Electron 原生 e2e
// （D3-A Slice 7 起；**Phase 5 收口后重写**，不用 Playwright）。
//
// 这一条测什么（2026-11 口径，改这里之前先读）：
//   Design Mode 的 chrome **只在页面内的悬浮工具条上**（artifacts/inspector.js）。宿主曾经
//   有一条底部 dock（画板切换器 + lint 徽标 + 版本 + 退出），已按产品决定整体删除：
//     · 没有 `[data-design-dock]` / `.design-dock*`；
//     · 没有常驻 `.art-design-panel`（属性面板只在用户选「文本」工具时临时出现）；
//     · 没有宿主侧画板切换器 / lint 徽标 / 它们的浮层。
//   所以这条脚本**不再**断言那些 UI（也不要为了测试把它们加回来）。它保留的是：
//   1. **种子事实**：design 产物的 manifest 有两块板（home / pricing），入口是 boards/home.html；
//   2. **真实链路**：真 Electron / 真 preload / 真 Go 桥 / 真 WebContentsView，卡片点开 →
//      预览 URL 带着 design 的 entry（`artifact_cmd_get` 的 design.entry 落到 URL 上的样子）、
//      页面自己报 `data-board=home`；
//   3. **宿主零 chrome**：设计模式开着，宿主 DOM 里一个 Design 部件都没有；
//   4. **属性面板**：只有「文本」工具 + 真鼠标点 h1 才出现，且 tag/源码定位（boards/home.html:行）
//      来自 design 产物的 boards/entry 映射 —— 这是"多画板产物指向正确文件"的可观测证据；
//   5. **收尾**：切回选择工具面板消失、没有多开预览标签、没有残留 dock/面板。
//
// 为什么不测 lint 徽标了：徽标是宿主 UI，已删。lint 的后端能力（`artifact_lint` 命令）本脚本
// 没有可复用的桥命令 helper（主进程的 sendArtifactCommand 不外露，渲染层的 host api 是
// preload 一次性交接的私有对象），所以这里不新造一条 HTTP/IPC 旁路 —— 需要测 lint 报告时
// 请走 bridge 的 Go 测试（desktop/bridge/*_test.go），那才是它的归属层。
//
// 为什么不用 Playwright：这条链路的最后一公里是**真鼠标 + 真原生视图**。属性面板/预览视图
// 的几何关系只有真点一次才测得出来；Electron 主进程自带 `webContents.sendInputEvent`，
// 事件从 Chromium 的输入管线进页面（与用户点击同一条路），不需要外部驱动库。
//
// 截图（HAI_E2E_SHOTS=<dir>，不设则不写）：workspace / design-on / design-panel /
// preview-home。preview-home 从**预览视图自己**的 webContents 拍（宿主的 capturePage
// 不一定合成 WebContentsView，实测这台机器上预览区域是黑的）。
//
// 用法：
//   cd desktop/app
//   GO_CODE_DESKTOP_BIN=/tmp/hai-bridge-e2e npm run e2e:artifact-board:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 桥起不来 / 种子失败）。
const { app } = require('electron')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用自己要把 HOME 指到临时数据根（bridge 读写 <HOME>/.go-code）；但 `go` 不该跟着丢
// 模块缓存 —— 否则 e2e 会在离线/弱网机器上卡在 `go: downloading ...`。Go 命令固定用
// 调用者的真实 HOME。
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

// 预览页自己的截图（理由见文件头）。
async function shotPreview(srcPath, name) {
  if (!SHOT_DIR) return
  try {
    const e = embedEntryFor(srcPath)
    if (!e || !e.view || e.view.webContents.isDestroyed()) return
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    const img = await e.view.webContents.capturePage()
    if (!img.isEmpty()) fs.writeFileSync(path.join(SHOT_DIR, name + '.png'), img.toPNG())
  } catch (err) {
    console.log(`  · 预览截图 ${name} 失败：${err.message}`)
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

// 种 design 产物（两块板）。入口与工作区由脚本决定，id/version/boards 从种子回读 ——
// 断言用的期望值来自"版本库里真的有什么"，而不是脚本里再抄一遍。
function seedDesign(ws) {
  try {
    const out = execFileSync('go', ['run', './desktop/app/e2e/native/seed_design', ws], {
      cwd: REPO,
      encoding: 'utf8',
      env: goEnv,
      stdio: ['ignore', 'pipe', 'pipe'],
    })
    const line = out.trim().split('\n').filter(Boolean).pop() ?? ''
    const parsed = JSON.parse(line)
    if (!parsed.id || !parsed.version) throw new Error(`种子没有回 id/version：${line}`)
    return parsed
  } catch (e) {
    throw new Precondition(`种 design 产物失败：${e.message}`)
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

async function realRightClick(win, x, y) {
  const px = Math.round(x)
  const py = Math.round(y)
  const wc = win.webContents
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'right', clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'right', clickCount: 1 })
}

// Phase 5：产物顶栏已删除，Design 入口在标签右键菜单里（`[data-ctx-design]`）。
// 收口后**没有宿主 dock 可等**：判据是页面自己的 inspector 报 design（唯一常驻 UI 在页面里）。
async function openDesign(win, srcPath) {
  const tab = await rectOf(win, '.rtab.on')
  if (!tab) throw new Error('没有激活的产物标签')
  await realRightClick(win, tab.x, tab.y)
  await sleep(250)
  const opened = await hostDom(win)(`return !!document.querySelector('[data-ctx-design]')`)
  if (!opened) {
    // macOS 某些组合下 sendInputEvent 的右键不合成 contextmenu；补一次 DOM 事件
    //（仍走 React 的 onContextMenu，不直接调用菜单动作）。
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
    timeout: 20000,
  })
  await clickEl(win, '[data-ctx-design]', { label: '标签菜单 Design 模式' })
  await waitFor(() => previewEval(srcPath, `
    const i = window.__HAI_INSPECTOR__
    return !!(i && i.isEnabled?.() === true && i.isDesign?.() === true)
  `), { label: '页面 inspector 进入 design', timeout: 20000 })
  await sleep(300) // 选区/读模型的第一次握手
}

// —— 预览视图（WebContentsView）的探针 ——
// 复用主进程自己 require 的 dist-electron/embed.js（同一份 require 缓存 = 同一个视图池）。
let embedMod = null
function embed() {
  if (embedMod) return embedMod
  try {
    embedMod = require(path.join(APP, 'dist-electron', 'embed.js'))
  } catch (e) {
    throw new Precondition(`加载 dist-electron/embed.js 失败（先 npm run build:electron）：${e.message}`)
  }
  return embedMod
}

// srcPath 的活条目：优先精确匹配；命不中再按前缀兜底（钉住版本的标签是 `artifact:<id>@vN`）。
function embedEntryFor(srcPath) {
  const m = embed()
  let e = m.findEntryBySrcPath(srcPath)
  if (!e) {
    const t = m.embedStatus().targets.find((x) => !x.sleeping && String(x.srcPath || '').startsWith(srcPath))
    if (t) e = m.findEntryBySrcPath(t.srcPath, t.sid)
  }
  return e || null
}

// shown = applyPanelVisibility() 的判定结果：它是"这块视图当前是否真的显示在面板"的
// **产品记账**（embed.js 在同一处调用 view.setVisible），不是 e2e 自己发明的标志。
function embedProbe(srcPath) {
  const e = embedEntryFor(srcPath)
  if (!e) return null
  const wc = e.view && !e.view.webContents.isDestroyed() ? e.view.webContents : null
  return {
    id: e.id,
    sid: e.sid,
    srcPath: e.srcPath,
    shown: e.shown === true,
    url: wc ? wc.getURL() : '',
    title: wc ? wc.getTitle() : '',
    bounds: e.view.getBounds(),
  }
}

// 预览页自己的求值（设计模式握手 / 页面标记）。
function previewEval(srcPath, expr) {
  const e = embedEntryFor(srcPath)
  if (!e || !e.view || e.view.webContents.isDestroyed()) throw new Error('预览视图不存在')
  return evalIn(e.view.webContents, expr)
}

// 预览页里的真鼠标：sendInputEvent 用视图局部坐标，需要乘 zoomFactor。
async function clickInPreview(srcPath, selector, label = selector) {
  const target = await waitFor(() => previewEval(srcPath, `
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    el.scrollIntoView({ block: 'center', inline: 'center' })
    const b = el.getBoundingClientRect()
    if (!b.width || !b.height) return null
    return { x: b.left + b.width / 2, y: b.top + b.height / 2, text: (el.textContent || '').trim().slice(0, 40) }
  `), { label: `预览页 ${label}`, timeout: 20000 })
  const e = embedEntryFor(srcPath)
  const pwc = e.view.webContents
  const zoom = pwc.getZoomFactor()
  const px = Math.round(target.x * zoom)
  const py = Math.round(target.y * zoom)
  pwc.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }
  pwc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(60)
  pwc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  pwc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  await sleep(300)
  // 落点核对：zoom=1 时 CSS 坐标与视图坐标一致；不是 1 就只看事件目标。
  const hit = await previewEval(srcPath, `return document.elementFromPoint(${Math.round(target.x)}, ${Math.round(target.y)})?.tagName || ''`)
  return { ...target, px, py, zoom, hit }
}

// 宿主 DOM 的一次性快照：**零 chrome 判据**（dock / 面板 / 画板切换器 / lint 徽标都不该存在）
// 与属性面板读模型。一次求值拿全，避免多次往返读到跨帧的混合状态。
async function uiState(win) {
  return await hostDom(win)(`
    const dock = document.querySelectorAll('[data-design-dock], .design-dock, .design-dock-bar').length
    const panelEl = document.querySelector('.art-design-panel')
    return {
      dockCount: dock,
      // 宿主侧的画板切换器 / lint 徽标（Phase 5 收口后已删）—— 断言的是"没有"。
      switcherCount: document.querySelectorAll('.at-boards, .at-board-chip, .at-board-pop').length,
      lintCount: document.querySelectorAll('.at-lint, .at-lint-pop').length,
      panel: panelEl
        ? {
            tag: panelEl.querySelector('.adp-tag')?.textContent?.trim() ?? '',
            selector: panelEl.querySelector('.adp-selector')?.textContent?.trim() ?? '',
            source: panelEl.querySelector('.adp-source')?.textContent?.trim() ?? '',
            hasTextarea: !!panelEl.querySelector('textarea[data-adp-field="text"]'),
            height: Math.round(panelEl.getBoundingClientRect().height),
          }
        : null,
    }
  `)
}

// 预览 URL 的判据：本地预览服务 + 这个产物 + 这一版。
// 注意 entry **不在 URL 路径上**（预览宿主按 manifest 解析入口，URL 是产物根 + `?e=<n>`
// 的缓存键）；"当前是哪块板"由页面自己的 `data-board` 回答。这里只锁"URL 指向这一版"。
function previewUrlOf(url, artifactId, version) {
  const re = new RegExp(`/${artifactId.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}/${version}/`)
  return /^http:\/\/127\.0\.0\.1:\d+\//.test(String(url || '')) && re.test(String(url || ''))
}

async function run(win) {
  const seeded = seedDesign(ws)
  // 卡片点开时产物页会把标签**钉在当前版本**（`artifact:<id>@vN`），所以真实身份要等
  // 视图建起来后从条目里读（见 firstProbe 之后）；这里的初值只用于"按前缀找到它"。
  let srcPath = `artifact:${seeded.id}`
  const homeEntry = seeded.entry
  const pricingEntry = seeded.boards.find((b) => b.id === 'pricing')?.entry || ''
  console.log('\n[1/6] 种 design 产物（两块板）+ 启动真应用')
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 产物 ${seeded.id} v${seeded.version} entry=${seeded.entry}`)
  console.log(`  · 画板 ${JSON.stringify(seeded.boards.map((b) => `${b.id}:${b.title}`))}`)
  // 种子 manifest 是这一条唯一的"多画板事实"来源（宿主不再有画板切换器可点）。
  check('种子 manifest 回了两块板（home / pricing）',
    seeded.boards.length === 2 && seeded.boards.some((b) => b.id === 'home' && b.title === 'Home')
      && seeded.boards.some((b) => b.id === 'pricing' && b.title === 'Pricing'),
    JSON.stringify(seeded.boards))
  check('种子入口是 home 画板（design.entry）', /\/boards\/home\.html$/.test(homeEntry), homeEntry)
  check('种子里 pricing 画板有自己的 entry', /\/boards\/pricing\.html$/.test(pricingEntry), pricingEntry)
  check('两块板的 entry 不同（切板 = 换 entry 的前提）', homeEntry !== pricingEntry,
    JSON.stringify({ home: homeEntry, pricing: pricingEntry }))
  await waitForLoad(win)
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }

  console.log('\n[2/6] 注入项目树并重启渲染层')
  const projects = JSON.stringify({ paths: [ws], active: ws })
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(projects)}); return true`)
  await win.webContents.reload()
  const shell = await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), {
    label: '应用壳（.new-session-btn）',
  })
  check('应用进入工作区（不是 BootScreen）', shell === true)
  await shot(win, 'workspace')

  console.log('\n[3/6] 新建会话 → 打开产物管理页 → 点卡片')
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
  const openedArtifacts = await hostDom(win)(`
    const b = [...document.querySelectorAll('button')].find((x) => /产物|Artifacts/.test(x.getAttribute('aria-label') || ''))
    if (!b) return false
    b.click(); return true
  `)
  check('点左栏「产物」', openedArtifacts === true)
  await waitFor(() => hostDom(win)(`return document.querySelectorAll('.art-card[data-artifact-id]').length > 0`), {
    label: '产物卡片',
    timeout: 30000,
  })
  const card = await hostDom(win)(`
    const c = document.querySelector('.art-card[data-artifact-id]')
    if (!c) return null
    c.click()
    return { id: c.getAttribute('data-artifact-id') }
  `)
  check('点产物卡片（打开的是种子产物）', card && card.id === seeded.id, `期望 ${seeded.id}，实际 ${card && card.id}`)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.file-preview') && !!document.querySelector('.browser-shot')`), {
    label: '产物预览面',
    timeout: 30000,
  })
  // 原生预览真的建起来了（否则后面的可见性探针没有意义）。
  const firstProbe = await waitFor(() => embedProbe(srcPath), { label: '预览视图条目', timeout: 30000 })
  // 视图条目的 srcPath 才是这条标签的真实身份（`artifact:<id>` 跟随 latest /
  // `artifact:<id>@vN` 钉住版本）。
  if (firstProbe.srcPath) srcPath = firstProbe.srcPath
  console.log(`  · 标签身份 ${srcPath}（视图 ${firstProbe.id}）`)
  await waitFor(() => embedProbe(srcPath)?.shown === true, { label: '预览视图可见（基线）', timeout: 20000 })
  check('预览视图已建立且可见（基线）', embedProbe(srcPath).shown === true, JSON.stringify(firstProbe))
  // design 产物的 entry 由预览宿主按 manifest 解析（不在 URL 路径上，见 previewUrlOf 的注释）；
  // "这块是哪块板"由页面自己标 data-board —— 两者一起证明多画板产物的入口解析正确。
  check('预览 URL 指向这一版产物（预览服务 + id + 版本）',
    previewUrlOf(embedProbe(srcPath).url, seeded.id, seeded.version), embedProbe(srcPath).url)
  const boardMarker = await waitFor(() => previewEval(srcPath, `return document.body?.dataset?.board || ''`), {
    label: '预览页 data-board',
    timeout: 20000,
  })
  check('预览页自己标的是 home 板（data-board=home）', boardMarker === 'home', boardMarker)
  await shotPreview(srcPath, 'preview-home')

  console.log('\n[3.5/6] 标签右键菜单 → Design Mode（宿主零 chrome）')
  await openDesign(win, srcPath)
  const inspector = await waitFor(() => previewEval(srcPath, `
    const i = window.__HAI_INSPECTOR__
    return i ? { has: true, enabled: i.isEnabled?.() ?? null, design: i.isDesign?.() ?? null } : null
  `), { label: 'Inspector 注入', timeout: 20000 })
  check('预览页 Inspector 已注入且处于 design',
    inspector.has === true && inspector.enabled === true && inspector.design === true, JSON.stringify(inspector))
  const chrome0 = await uiState(win)
  console.log(`  · 宿主 chrome ${JSON.stringify({ dock: chrome0.dockCount, switcher: chrome0.switcherCount, lint: chrome0.lintCount, panel: !!chrome0.panel })}`)
  check('宿主没有 Design dock（收口后整条状态条已删）', chrome0.dockCount === 0, String(chrome0.dockCount))
  check('宿主没有画板切换器（切板 UI 已删，不再恢复）', chrome0.switcherCount === 0, String(chrome0.switcherCount))
  check('宿主没有 lint 徽标/浮层（已删，不再恢复）', chrome0.lintCount === 0, String(chrome0.lintCount))
  check('默认不渲染属性面板（只有「文本」工具才出现）', chrome0.panel === null, JSON.stringify(chrome0.panel))
  check('预览视图仍然可见（宿主没有浮层要让它让位）', embedProbe(srcPath).shown === true,
    JSON.stringify(embedProbe(srcPath)))
  await shot(win, 'design-on')

  console.log('\n[4/6] 文本工具 + 真鼠标点 h1 → 临时属性面板（源码定位跟着 design entry）')
  // 面板的唯一自动入口是页面工具条的「文本」工具（design_action text）。走页面自己的
  // setTool（工具条按钮同一条路），再用**真鼠标**点 h1 —— 面板必须指向这一块板的那一行。
  const toText = await previewEval(srcPath, `return window.__HAI_INSPECTOR__?.setTool?.('text') || ''`)
  check('切到文本工具（面板的唯一自动入口）', toText === 'text', String(toText))
  const h1Click = await clickInPreview(srcPath, 'h1', 'home <h1>')
  console.log(`  · 点 h1 "${h1Click.text}" @ (${h1Click.px}, ${h1Click.py}) zoom=${h1Click.zoom} hit=${h1Click.hit}`)
  check('真鼠标落在 h1 上', h1Click.hit === 'H1', h1Click.hit)
  const panel = await waitFor(async () => {
    const s = await uiState(win)
    return s.panel && String(s.panel.tag).toLowerCase() === 'h1' ? s.panel : null
  }, { label: '属性面板（指向 h1）', timeout: 15000 })
  console.log(`  · 面板 ${JSON.stringify(panel)}`)
  check('文本工具点元素后出现属性面板', !!panel && String(panel.tag).toLowerCase() === 'h1', panel && panel.tag)
  // 种子 home.html 的 h1 没有 id，所以 selector 是结构路径（body > main > h1）；
  // 这里判"指向 h1"，不判具体 id（那是种子细节，不是契约）。
  check('面板 selector 指向 h1', /(^|>\s*)h1$/.test(panel.selector), panel.selector)
  // info.dataSrc 来自 inspector 的源码定位（`相对路径:行[:列]`）：多画板产物必须指向
  // **当前这块板**的文件 —— 这是 design.boards/entry 映射正确与否的可观测证据。
  check('面板源码定位是 boards/home.html:行', /boards\/home\.html:\d+/.test(panel.source), panel.source)
  check('面板里有文案框（h1 可改文案）', panel.hasTextarea === true, String(panel.hasTextarea))
  check('面板是临时紧凑面板（≤340px，不是半屏）', panel.height > 80 && panel.height <= 340, String(panel.height))
  check('面板打开时预览视图仍可见（面板在布局里，不是盖在视图上的浮层）',
    embedProbe(srcPath).shown === true, JSON.stringify(embedProbe(srcPath)))
  await shot(win, 'design-panel')

  console.log('\n[5/6] 切回选择工具 → 面板收起（宿主不留 Design chrome）')
  const toSelect = await previewEval(srcPath, `return window.__HAI_INSPECTOR__?.setTool?.('select') || ''`)
  check('切回选择工具', toSelect === 'select', String(toSelect))
  await waitFor(async () => ((await uiState(win)).panel === null ? true : null), {
    label: '属性面板消失',
    timeout: 8000,
  })
  const afterSelect = await uiState(win)
  check('切回选择工具后属性面板消失（不是 CSS 藏）', afterSelect.panel === null, JSON.stringify(afterSelect.panel))
  check('收尾时仍然没有 dock / 画板切换器 / lint 徽标',
    afterSelect.dockCount === 0 && afterSelect.switcherCount === 0 && afterSelect.lintCount === 0,
    JSON.stringify({ dock: afterSelect.dockCount, switcher: afterSelect.switcherCount, lint: afterSelect.lintCount }))

  console.log('\n[6/6] 收尾自检')
  // 没有多开预览标签：同一个 srcPath 只有一条视图（点卡片 → 进设计 → 开面板 → 切工具全程
  // 没有换过 entry，所以也不该多出别的预览）。
  const targets = embed().embedStatus().targets
  const pwcCount = targets.filter((t) => String(t.srcPath || '').startsWith(srcPath)).length
  check('全程没有多开预览标签（同一个 srcPath 只有一条）', pwcCount === 1, String(pwcCount))
  const finalProbe = embedProbe(srcPath)
  check('收尾时预览仍是这一版产物（URL 未漂移）',
    previewUrlOf(finalProbe.url, seeded.id, seeded.version), finalProbe.url)
  const finalMarker = await previewEval(srcPath, `return document.body?.dataset?.board || ''`)
  check('收尾时页面仍是 home 板（data-board=home）', finalMarker === 'home', finalMarker)
  const finalUi = await uiState(win)
  check('收尾时没有残留 dock / 面板', finalUi.dockCount === 0 && finalUi.panel === null,
    JSON.stringify({ dock: finalUi.dockCount, panel: finalUi.panel }))
  check('收尾时设计模式仍然开着（退出只有页面工具条一个出口）',
    (await previewEval(srcPath, `return window.__HAI_INSPECTOR__?.isDesign?.() === true`)) === true)

  console.log(`\n${fails.length ? '❌' : '✅'} design 产物（多画板 + 面板源码定位）e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 主进程入口：临时 HOME 必须在 require main 之前设好 ——
// main 模块求值时就决定 cfgDir / userData（HAI_DATA_DIR 多实例模式），晚一步就会
// 写到用户真实的 ~/.go-code 里。
const dataDir = makeTemp('hai-board-e2e-data-')
const ws = makeTemp('hai-board-e2e-ws-')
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
          sessions: [...document.querySelectorAll('.session-item')].map((x) => x.className + ':' + (x.textContent || '').trim().slice(0, 40)),
          toasts: [...document.querySelectorAll('.toast, [class*=toast]')].map((x) => (x.textContent || '').trim()).slice(0, 6),
          panel: document.querySelector('.art-design-panel')?.innerText?.slice(0, 200) || '',
          bridge: document.querySelector('[class*=bridge]')?.textContent || '',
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
