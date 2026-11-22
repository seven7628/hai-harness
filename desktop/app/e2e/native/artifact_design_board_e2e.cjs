#!/usr/bin/env electron
// artifact_design_board_e2e.cjs —— 画板切换器 + tokens lint 徽标的 Electron 原生 e2e
// （D3-A Slice 7，**不用 Playwright**）。
//
// 为什么不用 Playwright：这条链路的最后一公里是**真鼠标 + 真原生视图**。画板菜单与 lint
// 浮层都是宿主 DOM，而预览是 WebContentsView（原生层级恒在 DOM 之上）——"浮层打开时视图
// 必须让位"只有真点一次才测得出来：视图没让位时点击会落到预览页，菜单项根本收不到事件。
// Electron 主进程自带 `webContents.sendInputEvent`，事件从 Chromium 的输入管线进入页面
// （与用户点击同一条路），不需要外部驱动库；Playwright 的 `_electron` 最后仍要回到
// `evaluate` 派发 DOM 事件，反而更远。
//
// 覆盖（全部真件：真 Electron / 真 preload / 真 Go 桥 / 真 WebContentsView / 真鼠标）：
//   1. 临时 HOME + 临时工作区，种一个**两块板**的 design 产物（e2e/native/seed_design：
//      design.json 两块板 + design-system.json tokens + boards/home.html（故意留一个
//      `style="color: #ff0000"` 的 lint 问题）+ boards/pricing.html + boards/assets/app.css）；
//   2. 启动真应用，注入 localStorage 后重启渲染层 → 真项目树 / 真会话；
//   3. 点「产物」→ 点卡片 → 真 WebContentsView 打开预览（默认板 = home）；
//   4. 真鼠标点「设计」→ 等 inspector_enabled（画板切换要在设计模式下才看得见"设计态
//      跟没跟着走"）；
//   5. 真鼠标点画板切换器 → 菜单里两块板（Home / Pricing）→ 真点 Pricing：
//      预览 URL 变成 boards/pricing.html、页面自己的 data-board 变成 pricing、
//      工具条显示 Pricing、设计按钮保持按下；再在 Pricing 画板上真点 <h1> →
//      属性面板的源码定位是 boards/pricing.html（面板跟着板走）。再真点切回 Home；
//   6. lint 徽标：错误数 >= 1；真点徽标 → 浮层里第一行是 L1 颜色字面量，
//      位置是 home.html:12（file:line），消息带 #ff0000；浮层打开期间原生预览**不可见**
//      （探针见下），Esc 关闭后恢复；再打开、点浮层外部关闭，同样恢复。
//
// 可见性探针（为什么用 embed entry 的 `shown`，不用 bounds）：
//   · Electron 的 WebContentsView 没有 getVisible()（electron/embed.ts 的注释写明了），
//     embed.js 用 `entry.shown` 记 applyPanelVisibility() 的判定结果，并在同一处调用
//     view.setVisible(on) —— 它就是"这块视图当前是否真的显示在面板"的**产品记账**，
//     不是 e2e 自己发明的标志；
//   · 不用 getBounds()：隐藏只改可见性，不改矩形（再次显示要沿用同一条 bounds），
//     所以"bounds 还在"不能证明视图可见，也测不出浮层是否让位。
//
// 截图（HAI_E2E_SHOTS=<dir>，不设则不写）：workspace / design-on / board-menu /
// lint-badge / lint-popover。另附三张仅供视觉验收的：design-panel-pricing（属性面板指向
// pricing.html）、preview-home / preview-pricing（从**预览视图自己**的 webContents 拍 ——
// 宿主的 capturePage 不一定合成 WebContentsView，实测这台机器上预览区域是黑的）。
// 截图只影响观感，不影响断言：每个截图的时刻都是某条断言刚刚成立的状态。
//
// 用法：
//   cd desktop/app
//   npx vite build && npm run build:electron
//   go build -o desktop/app/dist/hai-bridge ./desktop/bridge        # 仓库根
//   GO_CODE_DESKTOP_BIN="$PWD/dist/hai-bridge" HAI_E2E_SHOTS=/tmp/hai-board-e2e \
//     npm run e2e:artifact-board:native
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
// 原生视图是合成在窗口上的，capturePage() 会把它一起截进去 —— 这正是 UI Review 要看的。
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

// 预览页自己的截图。宿主的 capturePage() **不一定**合成 WebContentsView（实测这台机器上
// 预览区域是全黑的，但断言已经证明页面渲染了：选区、data-board、Inspector 都对），
// 所以"这块板长什么样"必须从视图自己的 webContents 拍 —— 与现有
// e2e/native/artifact_design_e2e.cjs 的 shotWC 同一条理由。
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
async function openDesign(win) {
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
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-design-dock]')`), {
    label: 'Design dock 出现',
    timeout: 15000,
  })
  await sleep(700) // 500ms 是 store 的 ACK 兜底：过了还没开成会自己退回 blocked
}

// —— 真键盘 ——
async function realKey(win, keyCode) {
  win.webContents.sendInputEvent({ type: 'keyDown', keyCode })
  win.webContents.sendInputEvent({ type: 'keyUp', keyCode })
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

// shown = applyPanelVisibility() 的判定结果（见文件头的"可见性探针"）。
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

// 工具条 / 浮层的 DOM 快照（一次求值拿全，避免多次往返读到跨帧的混合状态）。
async function uiState(win) {
  return await hostDom(win)(`
    const boards = document.querySelector('.at-boards')
    const lint = document.querySelector('.at-lint')
    const num = (el) => Number(String(el?.textContent ?? '').replace(/[^0-9]/g, '')) || 0
    return {
      hasSwitcher: !!boards,
      switcherLabel: boards?.querySelector('.at-boards-label')?.textContent?.trim() ?? '',
      switcherAria: boards?.getAttribute('aria-label') ?? '',
      switcherExpanded: boards?.getAttribute('aria-expanded') ?? '',
      switcherHaspopup: boards?.getAttribute('aria-haspopup') ?? '',
      switcherDisabled: !!boards?.disabled,
      switcherCount: num(boards?.querySelector('.at-boards-count')),
      switcherMenuId: boards?.getAttribute('aria-controls') || '',
      hasLint: !!lint,
      lintClass: lint?.className ?? '',
      lintAria: lint?.getAttribute('aria-label') ?? '',
      lintTitle: lint?.getAttribute('title') ?? '',
      lintExpanded: lint?.getAttribute('aria-expanded') ?? '',
      lintNums: [...document.querySelectorAll('.at-lint .at-lint-num')].map((x) => num(x)),
      designPressed: document.querySelector('[data-design-dock]') ? 'true' : 'false',
      version: document.querySelector('[data-design-version]')?.textContent?.trim() ?? '',
      menu: document.querySelector('.at-board-pop')
        ? {
            id: document.querySelector('.at-board-pop').id || '',
            role: document.querySelector('.at-board-pop').getAttribute('role'),
            items: [...document.querySelectorAll('.at-board-pop .at-board-item')].map((b) => ({
              label: b.querySelector('.at-board-item-label')?.textContent?.trim() ?? '',
              checked: b.getAttribute('aria-checked') === 'true',
              entry: b.getAttribute('title') || '',
            })),
          }
        : null,
      pop: document.querySelector('.at-lint-pop')
        ? {
            role: document.querySelector('.at-lint-pop').getAttribute('role'),
            counts: [...document.querySelectorAll('.at-lint-pop .at-lint-pill')].map((x) => x.textContent.trim()),
            rows: [...document.querySelectorAll('.at-lint-pop .at-lint-issue')].map((r) => ({
              cls: r.className,
              rule: r.querySelector('.at-lint-rule')?.textContent?.trim() ?? '',
              where: r.querySelector('.at-lint-where')?.textContent?.trim() ?? '',
              msg: r.querySelector('.at-lint-msg')?.textContent?.trim() ?? '',
              title: r.getAttribute('title') || '',
              aria: r.getAttribute('aria-label') || '',
            })),
            foot: document.querySelector('.at-lint-pop .at-lint-pop-foot')?.textContent?.trim() ?? '',
          }
        : null,
      panel: document.querySelector('.art-design-panel')
        ? {
            tag: document.querySelector('.art-design-panel .adp-tag')?.textContent?.trim() ?? '',
            selector: document.querySelector('.art-design-panel .adp-selector')?.textContent?.trim() ?? '',
            source: document.querySelector('.art-design-panel .adp-source')?.textContent?.trim() ?? '',
          }
        : null,
      activeInPop: !!document.activeElement?.closest?.('.at-lint-pop'),
      activeTag: document.activeElement?.tagName || '',
    }
  `)
}

async function run(win) {
  const seeded = seedDesign(ws)
  // 卡片点开时产物页会把标签**钉在当前版本**（`artifact:<id>@vN`），所以真实身份要等
  // 视图建起来后从条目里读（见 firstProbe 之后）；这里的初值只用于"按前缀找到它"。
  let srcPath = `artifact:${seeded.id}`
  const homeEntry = seeded.entry
  const pricingEntry = seeded.boards.find((b) => b.id === 'pricing')?.entry || ''
  console.log('\n[1/6] 种 design 产物 + 启动真应用')
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 产物 ${seeded.id} v${seeded.version} entry=${seeded.entry}`)
  console.log(`  · 画板 ${JSON.stringify(seeded.boards.map((b) => `${b.id}:${b.title}`))}`)
  check('种子回了两块板（home / pricing）',
    seeded.boards.length === 2 && seeded.boards.some((b) => b.id === 'home' && b.title === 'Home')
      && seeded.boards.some((b) => b.id === 'pricing' && b.title === 'Pricing'),
    JSON.stringify(seeded.boards))
  check('种子入口是 home 画板', /\/boards\/home\.html$/.test(homeEntry), homeEntry)
  check('种子给了 pricing 画板路径', /\/boards\/pricing\.html$/.test(pricingEntry), pricingEntry)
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
  // `artifact:<id>@vN` 钉住版本）。后面"切板不新建标签"按它比，而不是按前缀比。
  if (firstProbe.srcPath) srcPath = firstProbe.srcPath
  console.log(`  · 标签身份 ${srcPath}（视图 ${firstProbe.id}）`)
  await waitFor(() => embedProbe(srcPath)?.shown === true, { label: '预览视图可见（基线）', timeout: 20000 })
  check('预览视图已建立且可见（基线）', embedProbe(srcPath).shown === true, JSON.stringify(firstProbe))
  check('预览 URL 指向 home 画板或产物根',
    /\/boards\/home\.html\?/.test(embedProbe(srcPath).url) || /\/\?e=\d+$/.test(embedProbe(srcPath).url),
    embedProbe(srcPath).url)
  await shotPreview(srcPath, 'preview-home')

  // Phase 5：顶栏已删，Design 入口在标签右键菜单；dock 同时承载画板切换 / lint / 版本。
  console.log('\n[3.5/6] 标签右键菜单 → Design dock')
  await openDesign(win)
  const designOn = await waitFor(async () => {
    const s = await uiState(win)
    return s.designPressed === 'true' ? s : null
  }, { label: 'Design dock 保持开启', timeout: 10000 })
  check('设计模式保持开启（没有被 ACK 超时打回 blocked）', designOn.designPressed === 'true', designOn.designPressed)
  const inspector = await waitFor(() => previewEval(srcPath, `
    const i = window.__HAI_INSPECTOR__
    return i ? { has: true, enabled: i.isEnabled?.() ?? null, design: i.isDesign?.() ?? null } : null
  `), { label: 'Inspector 注入', timeout: 20000 })
  check('预览页 Inspector 已注入且处于 design',
    inspector.has === true && inspector.enabled === true && inspector.design === true, JSON.stringify(inspector))
  await shot(win, 'design-on')

  console.log('\n[4/6] 画板切换器：菜单 → Pricing → 再切回 Home')
  const base = await waitFor(async () => {
    const s = await uiState(win)
    if (!s.hasLint) return null
    // 切换器缺失时别干等 30s：先给一句**指向原因**的诊断（缺 boards 是这条链路的
    // 典型断点：bridge 回了画板，Electron 主进程的能力白名单没搬过来），再让断言失败。
    if (!s.hasSwitcher) return { ...s, missingSwitcher: true }
    return s.switcherCount === 2 ? s : null
  }, { label: '画板切换器 + lint 徽标出现', timeout: 30000 })
  if (base.missingSwitcher) {
    console.log('  · 诊断：.at-boards 未渲染 —— 设计能力对象里没有 boards'
      + '（desktop/app/electron/main.ts 的 artifactDesignOf / preload 的 ArtifactDesignInfoWire 白名单）')
  }
  check('dock 出现画板切换器', base.hasSwitcher === true,
    base.hasSwitcher ? '' : '设计能力对象里没有 boards（见上一条诊断）')
  check('切换器显示当前板 Home', base.switcherLabel === 'Home', base.switcherLabel)
  check('切换器 aria-label 带当前板名', /Home/.test(base.switcherAria), base.switcherAria)
  check('切换器计数 = 2 块板', base.switcherCount === 2, String(base.switcherCount))
  check('切换器是 menu 形态（aria-haspopup=menu）', base.switcherHaspopup === 'menu', base.switcherHaspopup)
  check('lint 徽标出现', base.hasLint === true)
  check('版本号是 v1', base.version === `v${seeded.version}`, base.version)

  // 打开画板菜单：真鼠标点触发钮。
  const trigger = await clickEl(win, '.at-boards', { label: '画板切换器' })
  console.log(`  · 切换器 @ (${trigger.x}, ${trigger.y})`)
  const menuOpen = await waitFor(async () => {
    const s = await uiState(win)
    return s.menu && s.menu.items.length === 2 && s.switcherExpanded === 'true' ? s : null
  }, { label: '画板菜单打开（2 项）', timeout: 10000 })
  console.log(`  · 菜单 ${JSON.stringify(menuOpen.menu.items)}`)
  check('菜单 role=menu', menuOpen.menu.role === 'menu', String(menuOpen.menu.role))
  check('菜单 id 与触发钮的 aria-controls 一致',
    menuOpen.menu.id !== '' && menuOpen.menu.id === menuOpen.switcherMenuId,
    JSON.stringify({ menu: menuOpen.menu.id, controls: menuOpen.switcherMenuId }))
  check('菜单里有 Home 与 Pricing 两块板',
    menuOpen.menu.items.map((b) => b.label).join(',') === 'Home,Pricing',
    JSON.stringify(menuOpen.menu.items.map((b) => b.label)))
  check('当前板 Home 被勾选', menuOpen.menu.items.find((b) => b.label === 'Home')?.checked === true,
    JSON.stringify(menuOpen.menu.items))
  check('菜单项带入口路径（切板 = 换 entry）',
    menuOpen.menu.items.every((b) => /\/boards\/[a-z]+\.html$/.test(b.entry)),
    JSON.stringify(menuOpen.menu.items.map((b) => b.entry)))
  // 浮层与原生视图的层叠：菜单打开期间视图必须让位（否则下面这次真点击会落到预览页）。
  await waitFor(() => embedProbe(srcPath)?.shown === false, { label: '菜单打开时预览隐藏', timeout: 10000 })
  check('菜单打开期间原生预览不可见（浮层才点得到）', embedProbe(srcPath).shown === false,
    JSON.stringify(embedProbe(srcPath)))
  await shot(win, 'board-menu')

  // 真点 Pricing（菜单项坐标；视图已隐藏，事件必须由宿主 DOM 收到）。
  const pricingItem = await clickEl(win, '.at-board-item', { nth: 1, label: 'Pricing 菜单项' })
  console.log(`  · 点 Pricing @ (${pricingItem.x}, ${pricingItem.y})`)
  const toPricing = await waitFor(async () => {
    const s = await uiState(win)
    if (s.switcherLabel !== 'Pricing' || s.menu) return null
    const p = embedProbe(srcPath)
    if (!p || !/\/pricing\.html\?/.test(p.url)) return null
    return { ui: s, probe: p }
  }, { label: '切到 Pricing（标签 + 预览 URL）', timeout: 25000 })
  console.log(`  · 切换后 URL ${toPricing.probe.url}`)
  check('工具条显示 Pricing', toPricing.ui.switcherLabel === 'Pricing', toPricing.ui.switcherLabel)
  check('切换器 aria-label 跟到 Pricing', /Pricing/.test(toPricing.ui.switcherAria), toPricing.ui.switcherAria)
  check('预览 URL 变成 boards/pricing.html', /\/pricing\.html\?/.test(toPricing.probe.url), toPricing.probe.url)
  const marker = await waitFor(() => previewEval(srcPath, `return document.body?.dataset?.board || ''`), {
    label: '预览页 data-board',
    timeout: 20000,
  })
  check('预览页自己就是 pricing 板（data-board=pricing）', marker === 'pricing', marker)
  await shotPreview(srcPath, 'preview-pricing')
  check('切板不新建标签（同一个 srcPath 的视图仍在）', toPricing.probe.srcPath === srcPath, toPricing.probe.srcPath)
  check('设计模式跟着板走（按钮仍按下）', toPricing.ui.designPressed === 'true', toPricing.ui.designPressed)
  const reenabled = await waitFor(() => previewEval(srcPath, `
    const i = window.__HAI_INSPECTOR__
    return i && i.isEnabled?.() === true && i.isDesign?.() === true ? { ok: true } : null
  `), { label: '新画板重新进入 design', timeout: 20000 })
  check('新画板重新握手（inspector_enabled 回到 design）', reenabled.ok === true)
  await waitFor(() => embedProbe(srcPath)?.shown === true, { label: '切板后预览恢复可见', timeout: 15000 })

  // 在 Pricing 板上真点 <h1>：属性面板必须指向 pricing.html（面板跟着板走）。
  const pricingClick = await clickInPreview(srcPath, 'h1', 'pricing <h1>')
  console.log(`  · 点 pricing <h1> "${pricingClick.text}" @ (${pricingClick.px}, ${pricingClick.py}) zoom=${pricingClick.zoom} hit=${pricingClick.hit}`)
  check('真鼠标落在 pricing 的 h1 上', pricingClick.hit === 'H1', pricingClick.hit)
  const panel = await waitFor(async () => {
    const s = await uiState(win)
    return s.panel && /pricing\.html/.test(s.panel.source) ? s.panel : null
  }, { label: '属性面板指向 pricing.html', timeout: 20000 })
  console.log(`  · 面板 ${JSON.stringify(panel)}`)
  // info.tag 来自 inspector 的 `(el.tagName||'').toLowerCase()`（artifacts/inspector.js），
  // 面板原样显示它 —— 断言按小写比，同时容忍老版本把 tagName 原样回传的大写。
  check('属性面板出现且元素是 h1', String(panel.tag).toLowerCase() === 'h1', panel.tag)
  check('属性面板的源码定位是 boards/pricing.html:行', /boards\/pricing\.html:\d+/.test(panel.source), panel.source)
  await shot(win, 'design-panel-pricing')

  // 切回 Home：这次菜单里应该是 Pricing 被勾选。
  await clickEl(win, '.at-boards', { label: '画板切换器（切回）' })
  const menuBack = await waitFor(async () => {
    const s = await uiState(win)
    return s.menu && s.menu.items.length === 2 ? s : null
  }, { label: '画板菜单再次打开', timeout: 10000 })
  check('菜单勾选跟到 Pricing', menuBack.menu.items.find((b) => b.label === 'Pricing')?.checked === true,
    JSON.stringify(menuBack.menu.items))
  await waitFor(() => embedProbe(srcPath)?.shown === false, { label: '菜单打开时预览隐藏（第二次）', timeout: 10000 })
  await clickEl(win, '.at-board-item', { nth: 0, label: 'Home 菜单项' })
  const backHome = await waitFor(async () => {
    const s = await uiState(win)
    if (s.switcherLabel !== 'Home' || s.menu) return null
    const p = embedProbe(srcPath)
    if (!p || /\/pricing\.html\?/.test(p.url)) return null
    return { ui: s, probe: p }
  }, { label: '切回 Home', timeout: 25000 })
  check('切回后工具条显示 Home', backHome.ui.switcherLabel === 'Home', backHome.ui.switcherLabel)
  check('切回后预览不再是 pricing', !/\/pricing\.html\?/.test(backHome.probe.url), backHome.probe.url)
  const markerBack = await waitFor(() => previewEval(srcPath, `return document.body?.dataset?.board || ''`), {
    label: '预览页 data-board（回到 home）',
    timeout: 20000,
  })
  check('预览页回到 home 板（data-board=home）', markerBack === 'home', markerBack)
  // 面板不能还指着 pricing（选择可能被重定位到 home 上的同名元素，所以只看"指向哪块板"）。
  const panelBack = await waitFor(async () => {
    const s = await uiState(win)
    if (s.panel && /pricing\.html/.test(s.panel.source)) return null
    return s
  }, { label: '面板不再指向 pricing', timeout: 20000 })
  check('切回后属性面板不再指向 pricing.html', !/pricing\.html/.test(panelBack.panel?.source || ''),
    JSON.stringify(panelBack.panel))

  console.log('\n[5/6] lint 徽标：错误数 + 浮层 + 位置')
  const lintReady = await waitFor(async () => {
    const s = await uiState(win)
    return /issues/.test(s.lintClass) ? s : null
  }, { label: 'lint 徽标进入 issues 状态', timeout: 30000 })
  const errCount = lintReady.lintNums[0] ?? 0
  const warnCount = lintReady.lintNums[1] ?? 0
  console.log(`  · 徽标 ${JSON.stringify(lintReady.lintClass)} errors=${errCount} warns=${warnCount} aria=${JSON.stringify(lintReady.lintAria)}`)
  check('lint 徽标是 issues 形态（不是骨架/错误）', /issues/.test(lintReady.lintClass), lintReady.lintClass)
  check('错误数 >= 1（home 板的 #ff0000）', errCount >= 1, String(errCount))
  check('提醒数 >= 1（同一处的 inline style）', warnCount >= 1, String(warnCount))
  await shot(win, 'lint-badge')

  await clickEl(win, '.at-lint', { label: 'lint 徽标' })
  const pop = await waitFor(async () => {
    const s = await uiState(win)
    return s.pop && s.pop.rows.length > 0 && s.lintExpanded === 'true' ? s.pop : null
  }, { label: 'lint 浮层打开', timeout: 15000 })
  console.log(`  · 浮层 counts=${JSON.stringify(pop.counts)} rows=${pop.rows.length} foot=${JSON.stringify(pop.foot)}`)
  console.log(`  · 第一行 ${JSON.stringify(pop.rows[0])}`)
  check('浮层 role=dialog', pop.role === 'dialog', String(pop.role))
  check('浮层里有问题行', pop.rows.length >= 1, String(pop.rows.length))
  check('第一行是 error（颜色字面量 L1）', /\berror\b/.test(pop.rows[0].cls) && /颜色字面量|Colou?r literal/.test(pop.rows[0].rule),
    JSON.stringify({ cls: pop.rows[0].cls, rule: pop.rows[0].rule }))
  check('问题行消息带 color + #ff0000', /color literal #ff0000/i.test(pop.rows[0].msg), pop.rows[0].msg)
  check('问题行位置是 home.html:行号', /home\.html:\d+/.test(pop.rows[0].where), pop.rows[0].where)
  check('问题行 title 是完整 file:line:col', /boards\/home\.html:\d+:\d+/.test(pop.rows[0].title), pop.rows[0].title)
  check('问题行 aria-label 带规则与位置', /home\.html:\d+/.test(pop.rows[0].aria), pop.rows[0].aria)
  check('浮层脚注说明画板数/令牌数', /2/.test(pop.foot), pop.foot)
  // 原生视图必须让位：浮层画在预览区域上，视图不让位时用户看到的是页面而不是报告。
  await waitFor(() => embedProbe(srcPath)?.shown === false, { label: '浮层打开时预览隐藏', timeout: 10000 })
  check('浮层打开期间原生预览不可见', embedProbe(srcPath).shown === false, JSON.stringify(embedProbe(srcPath)))
  const focusState = await uiState(win)
  console.log(`  · 浮层焦点 ${focusState.activeTag} inPop=${focusState.activeInPop}`)
  await shot(win, 'lint-popover')

  // Esc 关闭（真键盘事件；浮层自己的 onKeyDown 负责关闭并回焦触发钮）。
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 同上 */ }
  await realKey(win, 'Escape')
  await waitFor(async () => (await uiState(win)).pop === null, { label: 'Esc 关闭浮层', timeout: 10000 })
  await waitFor(() => embedProbe(srcPath)?.shown === true, { label: 'Esc 后预览恢复', timeout: 10000 })
  check('Esc 关闭浮层', (await uiState(win)).pop === null)
  check('Esc 关闭后原生预览恢复可见', embedProbe(srcPath).shown === true, JSON.stringify(embedProbe(srcPath)))
  check('Esc 后焦点回到徽标', (await hostDom(win)(`return document.activeElement?.classList?.contains('at-lint') === true`)) === true,
    (await uiState(win)).activeTag)

  // 外部点击关闭：再开一次，点工具条上的类型 chip（无副作用、在浮层外）。
  await clickEl(win, '.at-lint', { label: 'lint 徽标（第二次）' })
  await waitFor(async () => (await uiState(win)).pop !== null, { label: '浮层再次打开', timeout: 15000 })
  await waitFor(() => embedProbe(srcPath)?.shown === false, { label: '浮层再次隐藏预览', timeout: 10000 })
  const outside = await clickEl(win, '[data-design-kind]', { label: '浮层外（类型 chip）' })
  console.log(`  · 外部点击 @ (${outside.x}, ${outside.y})`)
  await waitFor(async () => (await uiState(win)).pop === null, { label: '外部点击关闭浮层', timeout: 10000 })
  await waitFor(() => embedProbe(srcPath)?.shown === true, { label: '外部点击后预览恢复', timeout: 10000 })
  check('点浮层外部关闭', (await uiState(win)).pop === null)
  check('外部点击关闭后原生预览恢复可见', embedProbe(srcPath).shown === true, JSON.stringify(embedProbe(srcPath)))

  console.log('\n[6/6] 收尾自检')
  const finalState = await uiState(win)
  check('收尾时画板切换器仍在 Home', finalState.switcherLabel === 'Home', finalState.switcherLabel)
  check('收尾时 lint 徽标仍显示错误', /issues/.test(finalState.lintClass), finalState.lintClass)
  check('收尾时没有残留浮层/菜单', finalState.pop === null && finalState.menu === null,
    JSON.stringify({ pop: finalState.pop, menu: finalState.menu }))
  const pwcCount = embed().embedStatus().targets.filter((t) => String(t.srcPath || '').startsWith(srcPath)).length
  check('切板没有多开预览标签（同一个 srcPath 只有一条）', pwcCount === 1, String(pwcCount))

  console.log(`\n${fails.length ? '❌' : '✅'} 画板切换 + lint 徽标 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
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
          toolbar: document.querySelector('[data-design-dock]')?.innerText || '',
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
