#!/usr/bin/env electron
// artifact_design_e2e.cjs —— 产物「设计模式」的 Electron 原生 e2e（**不用 Playwright**）。
//
// 为什么不用 Playwright：这条链路的最后一公里是**真鼠标**。Electron 自己在主进程里就有
// `webContents.sendInputEvent`，事件从 Chromium 的输入管线进入页面（与用户点击同一条路），
// 不需要外部驱动库；而 Playwright 的 `_electron` 只能替我们启动应用，最后仍要回到
// `evaluate` 派发 DOM 事件，反而更远。
//
// 覆盖（全部真件：真 Electron / 真 preload / 真 Go 桥 / 真 WebContentsView）：
//   1. 临时 HOME + 临时工作区，种一个已发布的 HTML 产物（e2e/native/seed）；
//   2. 启动真应用，注入 localStorage 后重启渲染层 → 真项目树 / 真会话；
//   3. 点「产物」→ 点卡片 → 真 WebContentsView 打开预览；
//   4. 真鼠标点「设计」→ 等 inspector_enabled；
//   5. 在预览视图里真鼠标点 <h1> → 宿主 Composer 出现 artifact chip；
//   6. 跑 Go 侧 `TestSelectionInjectionCarriesSource`，断言发送正文里的
//      `<selection … data_src="…">`（注入是桥的唯一写点，浏览器侧看不到）。
//
// 用法：cd desktop/app && npm run e2e:artifact-design:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 桥起不来 / 种子失败）。
const { app, webContents } = require('electron')
const { execFileSync, spawnSync } = require('node:child_process')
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
// 预览页自己的截图：WebContentsView 是独立 webContents，主窗口 capturePage 不一定
// 合成它；设计模式的聚光遮罩/选区标签必须从预览页这一侧拍才看得到。
async function shotWC(wc, name) {
  if (!SHOT_DIR) return
  try {
    fs.mkdirSync(SHOT_DIR, { recursive: true })
    const img = await wc.capturePage()
    if (!img.isEmpty()) fs.writeFileSync(path.join(SHOT_DIR, name + '.png'), img.toPNG())
  } catch (e) {
    console.log(`  · 预览截图 ${name} 失败：${e.message}`)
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

function seedArtifact(ws) {
  try {
    const out = execFileSync('go', ['run', './desktop/app/e2e/native/seed', ws], {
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
    throw new Precondition(`种产物失败：${e.message}`)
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

// —— 预览 WebContents 的查找（改稿之后必须重新找，不能复用旧句柄）——
//
// 预览是一个 WebContentsView，而**每次改稿都会换一个视图**：新版本 = 新 srcPath =
// 新视图，旧的那份被销毁。所以版本推进之后 `evalIn(旧 pwc, …)` 会直接抛
// `Object has been destroyed`（真机上 [5.4] 就是这么崩的）。
//
// 判据沿用文件里既有的那条：预览页永远是本地预览服务（127.0.0.1 的 http）。而 URL 本身
// 就带版本段，形状是
//   http://127.0.0.1:<port>/<slug>/<id>/<v>/<sig>/<rel>?e=…
// 于是"找到"与"确认它是新版本"用同一个来源，不需要再问页面。
function isPreviewUrl(wc) {
  try {
    return /^http:\/\/127\.0\.0\.1:/.test(wc.getURL())
  } catch (e) {
    return false // 正在销毁：当作不是预览
  }
}

function findPreviewWC() {
  return webContents.getAllWebContents().filter((w) => !w.isDestroyed()).find(isPreviewUrl) || null
}

const reEscape = (s) => String(s).replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

/** 预览 URL 里的版本段（`/<id>/<v>/<sig>/…`）；读不到回 0。 */
function previewVersionOf(wc, artifactId) {
  const m = new RegExp(`/${reEscape(artifactId)}/(\\d+)/`).exec(wc.getURL())
  return m ? Number(m[1]) : 0
}

/**
 * 版本推进之后重新拿"当前这一份"预览。
 *
 * 两道条件缺一不可：
 *  1. URL 里的版本段 ≥ minVersion —— 过渡期旧视图可能还没拆完，只认新版本；
 *  2. 页面自己的 inspector 已经重新握手到 design —— 新视图是**新文档**，setDesign 由
 *     宿主重新下发；早一步调 selectBySelector 会打在还没装 inspector 的页面上（静默
 *     no-op，后面等面板就是等一个永远不来的状态）。
 *
 * 每一轮都重新枚举（不是拿到一次就锁死）：`Object has been destroyed` 的正确处理是
 * "重新找"，而不是"重试同一个句柄"。
 */
async function previewAt(artifactId, minVersion) {
  const re = new RegExp(`/${reEscape(artifactId)}/(\\d+)/`)
  return waitFor(async () => {
    const list = webContents.getAllWebContents().filter((w) => !w.isDestroyed())
    let best = null
    for (const w of list) {
      if (!isPreviewUrl(w)) continue
      const m = re.exec(w.getURL())
      if (!m) continue
      const v = Number(m[1]) || 0
      if (v < minVersion) continue
      if (!best || v >= best.v) best = { wc: w, v }
    }
    if (!best) return null
    try {
      const ready = await evalIn(best.wc, `
        const i = window.__HAI_INSPECTOR__
        return !!(i && i.isEnabled?.() === true && i.isDesign?.() === true)
      `)
      return ready === true ? best.wc : null
    } catch (e) {
      return null // 求值前一刻被销毁：下一轮重新找
    }
  }, { label: `预览页就绪（${artifactId} ≥ v${minVersion}，design 已接管）`, timeout: 30000 })
}

async function run(win) {
  console.log('\n[1/6] 种产物 + 启动真应用')
  // 种子必须在打开产物管理页之前落盘；与窗口创建并行，省几秒。
  const seeded = seedArtifact(ws)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 产物 ${seeded.id} v${seeded.version}`)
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
  await shot(win, '01-workspace')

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
  const cardInfo = await hostDom(win)(`
    const c = document.querySelector('.art-card[data-artifact-id]')
    const id = c.getAttribute('data-artifact-id')
    c.click()
    return { id }
  `)
  check('点产物卡片', cardInfo.id === seeded.id, `期望 ${seeded.id}，实际 ${cardInfo.id}`)

  console.log('\n[4/6] 标签右键菜单 → Design 模式')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.rtab.on')`), { label: '激活产物标签', timeout: 30000 })
  // Phase 5：产物顶栏已移除，Design 入口在标签右键菜单（用户口径「做到 tab 上」）。
  await hostDom(win)(`
    const el = document.querySelector('.rtab.on')
    if (!el) return false
    const r = el.getBoundingClientRect()
    el.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2, buttons: 2, clientX: r.left + r.width / 2, clientY: r.top + r.height / 2 }))
    return true
  `)
  await waitFor(() => hostDom(win)(`const b=document.querySelector('[data-ctx-design]'); return !!b && !b.disabled`), {
    label: '标签菜单「Design 模式」可用',
    timeout: 15000,
  })
  await hostDom(win)(`document.querySelector('[data-ctx-design]').click(); return true`)
  // Design Mode 没有宿主 chrome（2026-11 口径）：类型/版本/画板/lint/退出设计全在**页面内**
  // 的悬浮工具条上，宿主只在用户选「文本」工具时挂一块临时属性面板。所以这里的判据
  // 不再是"dock 出现"，而是"页面真的接管了 design"+"宿主没有多画任何东西"。
  const designReady = await waitFor(async () => {
    const wc = findPreviewWC()
    if (!wc) return null
    try {
      const on = await evalIn(wc, `return window.__HAI_INSPECTOR__?.isDesign?.() === true`)
      return on === true ? wc : null
    } catch {
      return null // 求值前一刻被销毁：下一轮重新找
    }
  }, { label: '设计模式接管预览页', timeout: 20000 })
  console.log(`  · 预览 ${designReady.getURL()}`)
  await sleep(300)
  const hostChrome = await hostDom(win)(`
    return {
      dock: !!document.querySelector('[data-design-dock]'),
      panel: !!document.querySelector('.art-design-panel'),
      designChrome: document.querySelectorAll('.design-dock, .design-dock-bar').length,
    }
  `)
  check('设计模式接管预览页（页面 isDesign=true）', (await evalIn(designReady, `return window.__HAI_INSPECTOR__?.isDesign?.() === true`)) === true)
  check('宿主不再有常驻 Design dock 状态条', hostChrome.dock === false && hostChrome.designChrome === 0,
    JSON.stringify(hostChrome))
  check('默认不渲染属性面板（只有文本工具/右键「改…」才出现）', hostChrome.panel === false,
    JSON.stringify(hostChrome))
  await shot(win, '02-design-on')

  console.log('\n[5/6] 在预览视图里真鼠标点 <h1>')
  // 初次获取：沿用既有判据（URL 是本地预览服务）。这里**不**等 design 就绪 ——
  // 紧接着的 inspectorState 断言就是"按钮按下 ≠ 页面真的接管"的那道闸，提前等会把
  // 它变成恒真。
  let pwc = await waitFor(findPreviewWC, { label: '预览 WebContentsView', timeout: 30000 })
  console.log(`  · 预览 ${pwc.getURL()}（type=${pwc.getType()}）`)
  // 诊断：预览视图在宿主窗口里的矩形（sendInputEvent 用视图局部坐标；这里同时打印供核对）。
  let embedEntry = null
  try {
    const { findEntryBySrcPath } = require(path.join(APP, 'dist-electron', 'embed.js'))
    embedEntry = findEntryBySrcPath(`artifact:${seeded.id}@v${seeded.version}`)
    console.log(`  · embed entry=${embedEntry ? embedEntry.id : 'null'} bounds=${embedEntry ? JSON.stringify(embedEntry.view.getBounds()) : '-'}`)
  } catch (e) { console.log(`  · embed 诊断失败：${e.message}`) }
  const inspectorState = await evalIn(pwc, `
    return {
      has: !!window.__HAI_INSPECTOR__,
      enabled: window.__HAI_INSPECTOR__?.isEnabled?.() ?? null,
      design: window.__HAI_INSPECTOR__?.isDesign?.() ?? null,
    }
  `)
  console.log(`  · inspector ${JSON.stringify(inspectorState)}`)
  check('Inspector 已注入且处于 design（按钮按下 ≠ 页面真的接管）',
    inspectorState.has === true && inspectorState.enabled === true && inspectorState.design === true,
    JSON.stringify(inspectorState))
  await evalIn(pwc, `
    window.__e2eEvents = []
    for (const t of ['pointerdown', 'mousedown', 'mouseup', 'click']) {
      document.addEventListener(t, (e) => {
        window.__e2eEvents.push({ t, x: e.clientX, y: e.clientY, target: e.target && e.target.tagName })
      }, true)
    }
    return true
  `)
  const target = await waitFor(async () => {
    const r = await evalIn(pwc, `
      const h = document.querySelector('h1')
      if (!h) return null
      const b = h.getBoundingClientRect()
      return {
        x: b.left + b.width / 2,
        y: b.top + b.height / 2,
        text: h.textContent.trim(),
        rect: { x: b.left, y: b.top, width: b.width, height: b.height },
      }
    `)
    return r
  }, { label: '预览页 <h1>', timeout: 30000 })
  const zoom = pwc.getZoomFactor()
  const px = Math.round(target.x * zoom)
  const py = Math.round(target.y * zoom)
  console.log(`  · <h1> "${target.text}" @ (${px}, ${py}) zoom=${zoom}`)
  pwc.focus()
  try { app.focus({ steal: true }) } catch { /* 同上 */ }
  pwc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(80)
  pwc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'left', clickCount: 1 })
  pwc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'left', clickCount: 1 })
  await sleep(500)
  const events = await evalIn(pwc, `return window.__e2eEvents`)
  console.log(`  · 预览收到的事件 ${JSON.stringify(events)}`)
  check('真鼠标事件到达 <h1>（不是 DOM .click()）',
    events.some((e) => e.t === 'mousedown' && e.target === 'H1'),
    JSON.stringify(events))
  const hit = await evalIn(pwc, `return { enabled: window.__HAI_INSPECTOR__?.isEnabled?.(), design: window.__HAI_INSPECTOR__?.isDesign?.(), at: document.elementFromPoint(${px}, ${py})?.tagName }`)
  console.log(`  · inspector 点击后 ${JSON.stringify(hit)}`)
  check('点击落点就是 h1', hit.at === 'H1', JSON.stringify(hit))
  // 视觉验收专用兜底：某些机器在并行跑 Electron 时窗口拿不到前台，sendInputEvent 会被
  // 系统丢弃；截图模式下用 Inspector 句柄点亮 h1，保证面板/工具条能被截到。测试断言
  // 仍按真实事件判（上面的 check 已经记失败），这里只影响 SHOT_DIR 模式。
  if (SHOT_DIR && !events.some((e) => e.t === 'mousedown' && e.target === 'H1')) {
    await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1') || false`)
    await sleep(500)
  }

  const chip = await waitFor(async () => {
    const c = await hostDom(win)(`
      const el = document.querySelector('[data-artifact-chip]')
      if (!el) return null
      return {
        artifactId: el.getAttribute('data-artifact-chip'),
        label: el.querySelector('.doc-chip-name')?.textContent ?? '',
        title: el.getAttribute('title') || '',
        gone: el.getAttribute('data-gone') === '1',
      }
    `)
    return c
  }, { label: 'Composer 选区 chip', timeout: 15000 })
  console.log(`  · chip ${JSON.stringify(chip)}`)
  check('chip 属于刚打开的产物', chip.artifactId === seeded.id, `期望 ${seeded.id}，实际 ${chip.artifactId}`)
  check('chip 带源码定位（文件:行）', /index\.html:\d+/.test(chip.title), chip.title)
  check('chip 不是“已失效”红标', chip.gone === false, JSON.stringify(chip))
  await shot(win, '04-selection-chip')
  await shotWC(pwc, '05-preview-spotlight')
  // 选中 h1（选择工具）之后宿主仍然什么都不画：属性面板的入口是**文本工具**，
  // 不是"选了个元素"。这条断言就是本次收口的产品口径。
  const afterSelectChrome = await hostDom(win)(`
    return {
      panel: !!document.querySelector('.art-design-panel'),
      dock: !!document.querySelector('[data-design-dock]'),
    }
  `)
  check('选中元素后仍然没有属性面板（默认不渲染）', afterSelectChrome.panel === false, JSON.stringify(afterSelectChrome))
  check('选中元素后也没有宿主 dock', afterSelectChrome.dock === false, JSON.stringify(afterSelectChrome))

  // 右键操作栏（D2-B）：真右键 → 页面内 closed-shadow 菜单 → 真点「引用到会话」。
  // 菜单必须画在预览页里：宿主 DOM 的浮层会被原生 WebContentsView 盖住。
  console.log('\n[4.1/6] 右键操作栏：引用到会话')
  pwc.focus()
  pwc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  pwc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button: 'right', clickCount: 1 })
  pwc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button: 'right', clickCount: 1 })
  await sleep(300)
  const menu = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
  check('右键在 <h1> 上弹出操作栏', !!menu && menu.items.length >= 6, JSON.stringify(menu && menu.items.map((x) => x.label)))
  if (menu) {
    check('操作栏含「引用到会话」主操作', menu.items.some((x) => x.primary && /引用到会话/.test(x.label)),
      JSON.stringify(menu.items.map((x) => x.label)))
    check('菜单打开后焦点在第一项（键盘可达）', /引用到会话/.test(menu.active || ''), menu.active)
    await shotWC(pwc, '06-context-menu')
    // 键盘导航：↓ 从主操作移到「改文案」；证明菜单不是只能鼠标点。
    pwc.sendInputEvent({ type: 'keyDown', keyCode: 'Down' })
    pwc.sendInputEvent({ type: 'keyUp', keyCode: 'Down' })
    await sleep(120)
    const menu2 = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
    check('↓ 在菜单项之间移动焦点', /改文案/.test(menu2?.active || ''), menu2 && menu2.active)
    const ref = menu.items.find((x) => x.primary && /引用到会话/.test(x.label)) || menu.items[0]
    const rx = Math.round(ref.x + ref.width / 2)
    const ry = Math.round(ref.y + ref.height / 2)
    pwc.sendInputEvent({ type: 'mouseDown', x: rx, y: ry, button: 'left', clickCount: 1 })
    pwc.sendInputEvent({ type: 'mouseUp', x: rx, y: ry, button: 'left', clickCount: 1 })
    await sleep(500)
    const focused = await hostDom(win)(`return { tag: document.activeElement?.tagName || '', cls: document.activeElement?.className || '' }`)
    const toast = await hostDom(win)(`return document.querySelector('.toast-msg')?.textContent || ''`)
    check('点「引用到会话」把焦点交回 Composer', focused.tag === 'TEXTAREA' && String(focused.cls).includes('input'), JSON.stringify(focused))
    check('点「引用到会话」有明确回执', /引用|Referenced/i.test(toast), toast)
  }

  // ↑/↓ 层级导航：真键盘事件进页面 → inspector 改选中 → chip 跟着换。
  // 用面包屑（只读句柄）证明移动的是层级，而不是又点了一次同一个元素。
  const beforeCrumb = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.breadcrumb?.() || ''`)
  check('选中 h1 后面包屑含层级分隔', /›/.test(beforeCrumb) && /h1/.test(beforeCrumb), beforeCrumb)
  await evalIn(pwc, `
    window.__e2eKeys = []
    document.addEventListener('keydown', (e) => window.__e2eKeys.push({ key: e.key, code: e.code, target: e.target && e.target.tagName }), true)
    return true
  `)
  pwc.focus()
  pwc.sendInputEvent({ type: 'keyDown', keyCode: 'Up' })
  pwc.sendInputEvent({ type: 'keyUp', keyCode: 'Up' })
  await sleep(400)
  const keys = await evalIn(pwc, `return window.__e2eKeys`)
  const upCrumb = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.breadcrumb?.() || ''`)
  console.log(`  · ↑ 后 keys=${JSON.stringify(keys)} crumb=${JSON.stringify(upCrumb)}`)
  check('真键盘事件到达页面（不是 DOM dispatchEvent）',
    keys.some((k) => k.key === 'ArrowUp'), JSON.stringify(keys))
  const up = await waitFor(async () => {
    const label = await hostDom(win)(`return document.querySelector('[data-artifact-chip] .doc-chip-name')?.textContent || ''`)
    if (label === chip.label) return null
    return { label, crumb: await evalIn(pwc, `return window.__HAI_INSPECTOR__?.breadcrumb?.() || ''`) }
  }, { label: '↑ 到父级后 chip 更新', timeout: 10000 })
  check('↑ 到父级（main）', /^main\b/.test(up.label) && /main/.test(up.crumb), JSON.stringify(up))
  pwc.sendInputEvent({ type: 'keyDown', keyCode: 'Down' })
  pwc.sendInputEvent({ type: 'keyUp', keyCode: 'Down' })
  const down = await waitFor(async () => {
    const label = await hostDom(win)(`return document.querySelector('[data-artifact-chip] .doc-chip-name')?.textContent || ''`)
    return label === chip.label ? { label, crumb: await evalIn(pwc, `return window.__HAI_INSPECTOR__?.breadcrumb?.() || ''`) } : null
  }, { label: '↓ 回到 h1 后 chip 复原', timeout: 10000 })
  check('↓ 回到 h1（chip 文案复原）', /h1/.test(down.crumb), JSON.stringify(down))
  // 页面内面包屑已删除（Design Mode 只保留底部工具条）：点祖先段选父级的能力移到右键
  // 菜单的「选中父级」。这里用只读的 menuSnapshot 拿矩形，再发真鼠标事件 —— 与原来
  // "点面包屑祖先段"验的是同一条能力，只是入口换了。
  const segs = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.crumbSegments?.() || []`)
  check('面包屑不再渲染（crumbSegments 恒空）', Array.isArray(segs) && segs.length === 0, JSON.stringify(segs))
  await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1') || false`)
  await sleep(400)
  const zoom2 = pwc.getZoomFactor()
  const h1Box = await evalIn(pwc, `
    const h = document.querySelector('h1')
    if (!h) return null
    const b = h.getBoundingClientRect()
    return { x: b.left + b.width / 2, y: b.top + b.height / 2 }
  `)
  const menuParent = await (async () => {
    if (!h1Box) return null
    const rx = Math.round(h1Box.x * zoom2)
    const ry = Math.round(h1Box.y * zoom2)
    pwc.focus()
    pwc.sendInputEvent({ type: 'mouseDown', x: rx, y: ry, button: 'right', clickCount: 1 })
    pwc.sendInputEvent({ type: 'mouseUp', x: rx, y: ry, button: 'right', clickCount: 1 })
    await sleep(300)
    return await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
  })()
  const parentItem = ((menuParent && menuParent.items) || []).find((x) => x.action === 'parent')
  check('右键菜单里有「选中父级」（面包屑删除后的替代入口）',
    !!parentItem, JSON.stringify(menuParent && menuParent.items.map((x) => x.action)))
  if (parentItem) {
    const px2 = Math.round((parentItem.x + parentItem.width / 2) * zoom2)
    const py2 = Math.round((parentItem.y + parentItem.height / 2) * zoom2)
    pwc.sendInputEvent({ type: 'mouseDown', x: px2, y: py2, button: 'left', clickCount: 1 })
    pwc.sendInputEvent({ type: 'mouseUp', x: px2, y: py2, button: 'left', clickCount: 1 })
    const byParent = await waitFor(async () => {
      const label = await hostDom(win)(`return document.querySelector('[data-artifact-chip] .doc-chip-name')?.textContent || ''`)
      return /^main\b/.test(label) ? label : null
    }, { label: '点「选中父级」→ chip 变 main', timeout: 10000 })
    check('点「选中父级」选中父级', /^main\b/.test(byParent), byParent)
  }

  // 多选恢复：批量点亮必须同时保留两条高亮（逐条 selectBySelector 只会留最后一个）。
  const hits = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelectors?.(['h1', 'p'], true) || []`)
  const selectedCount = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectedCount?.() ?? 0`)
  check('批量点亮命中两条且高亮保留', Array.isArray(hits) && hits[0] === true && hits[1] === true && selectedCount === 2,
    JSON.stringify({ hits, selectedCount }))

  console.log('\n[5.1/6] 真机 capturePage（preview_screenshot 的最后一公里）')
  check('找到预览的 embed 条目（capture 的入口）', !!embedEntry)
  if (embedEntry) {
    await sleep(300) // 等一帧画完；首帧未画时 capturePage 会回 0×0
    const crop = {
      x: Math.max(0, Math.floor(target.rect.x)),
      y: Math.max(0, Math.floor(target.rect.y)),
      width: Math.max(1, Math.ceil(target.rect.width)),
      height: Math.max(1, Math.ceil(target.rect.height)),
    }
    const img = await embedEntry.view.webContents.capturePage(crop)
    const size = img.getSize()
    const png = img.isEmpty() ? Buffer.alloc(0) : img.toPNG()
    // Retina：capturePage 的 getSize() 是**物理像素**（crop 是 DIP）。本机 2x 屏上
    // 781×49 DIP 回 1562×98；`NativeImage.getScaleFactors()` 仍是 [1]，不能拿它算。
    // 只断言「非空 + 不缩小 + 横纵同比例」，把真实倍率打进日志。
    const sx = size.width / crop.width
    const sy = size.height / crop.height
    check('元素裁切非空且尺寸合理（物理像素，允许 Retina 倍率）',
      !img.isEmpty() && sx >= 1 && sy >= 1 && Math.abs(sx - sy) < 0.05,
      JSON.stringify({ crop, size, ratio: [sx, sy] }))
    check('PNG 魔数正确', png.length > 1000 && png[0] === 0x89 && png.toString('ascii', 1, 4) === 'PNG',
      `bytes=${png.length}`)
    const full = await embedEntry.view.webContents.capturePage()
    const fsize = full.getSize()
    check('整视图截图非空（工具默认路径）', !full.isEmpty() && fsize.width > 100 && fsize.height > 100,
      JSON.stringify(fsize))
    // full_page：走 CDP captureBeyondViewport，输出必须**高于视口**（fixture 里放了 1600px
    // 的空白段）。只比可视区截图高还不够 —— 高度要接近内容高度，才说明不是退化成可视区。
    const { captureEntryFullPage } = require(path.join(APP, 'dist-electron', 'embed.js'))
    const pageShot = await captureEntryFullPage(embedEntry)
    const pagePng = Buffer.from(String(pageShot.dataUrl).split(',')[1] || '', 'base64')
    const viewH = embedEntry.view.getBounds().height
    check('full_page 高于视口且 PNG 有效',
      pageShot.height > viewH && pageShot.height >= 1500 && pageShot.width >= 800 &&
        pagePng.length > 1000 && pagePng[0] === 0x89,
      JSON.stringify({ viewH, size: { width: pageShot.width, height: pageShot.height }, bytes: pagePng.length }))
    if (pagePng.length) {
      const pagePath = path.join(os.tmpdir(), 'hai-artifact-design-full.png')
      fs.writeFileSync(pagePath, pagePng)
      console.log(`  · 整页截图落盘 ${pagePath}（${pageShot.width}×${pageShot.height}，${pagePng.length} bytes）`)
    }
    if (png.length) {
      const shot = path.join(os.tmpdir(), 'hai-artifact-design-e2e.png')
      fs.writeFileSync(shot, png)
      console.log(`  · 截图落盘 ${shot}（${size.width}×${size.height}，${png.length} bytes，像素比 ${sx.toFixed(2)}）`)
    }
  }

  console.log('\n[5.2/6] 属性面板：文本工具 → 真改一次文案 → 落成新版本 → 撤销')
  // 面板的**唯一自动入口**是页面工具条的「文本」工具（design_action text）。用
  // `setTool` 而不是直接改 store：它就是工具条按钮走的那条路（setTool → sendDesignAction），
  // 所以这里测的仍是真实契约，不是"宿主自己把面板打开"。
  const toText = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.setTool?.('text') || ''`)
  check('切到文本工具（页面工具条的唯一面板入口）', toText === 'text', String(toText))
  // 多选恢复那一步把选区留成了 [h1, p]；面板只在"恰好一个元素"时给文案框，先点回 h1。
  const reselect = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1') || false`)
  check('重新单选 <h1>（属性面板的前提）', reselect === true)
  // 面板是"页面自己的选区"驱动的（selectionInfo），所以要等它**指向 h1**：
  // 上一步的面包屑导航把选区留在了 main 上，面板可能还显示着上一个元素。
  const panel = await waitFor(async () => {
    const r = await hostDom(win)(`
      const el = document.querySelector('.art-design-panel')
      if (!el) return null
      const ta = el.querySelector('textarea')
      return {
        text: ta ? ta.value : null,
        fields: el.querySelectorAll('[data-adp-field]').length,
        tag: el.querySelector('.adp-tag')?.textContent || '',
        textDisabled: ta ? ta.disabled : null,
        height: Math.round(el.getBoundingClientRect().height),
      }
    `)
    return r && r.tag.startsWith('h1') ? r : null
  }, { label: '属性面板（.art-design-panel，指向 h1）', timeout: 15000 })
  console.log(`  · 面板 ${JSON.stringify(panel)}`)
  await shot(win, '03-design-panel')
  check('文本工具让面板出现，且是临时紧凑面板（≤340px，不是半屏）',
    panel.height > 80 && panel.height <= 340, String(panel.height))
  check('面板显示当前文案（读模型来自 selectionInfo）', panel.text === 'Hello Design', String(panel.text))
  // P1-7 S1：margin/padding 从"一个字符串"拆成四边输入 —— 文案 1 + 字号 1 + 文字色 1 +
  // 背景色 1 + margin 4 + padding 4 = 12。字段名逐个在 [5.3] 里钉（数量只是第一道闸）。
  check('面板含文案 + 字号/文字色/背景色 + 8 个盒模型输入', panel.fields === 12, String(panel.fields))
  check('文案输入框可编辑（h1 是纯文本元素）', panel.textDisabled === false, JSON.stringify(panel))

  // 走 React 受控输入：改 value 必须用原生 setter + input 事件，否则 React 的
  // onChange 不触发（面板的草稿就不会变）。随后 blur = "失焦即应用"。
  const typed = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel textarea')
    if (!el) return false
    const setter = Object.getOwnPropertyDescriptor(window.HTMLTextAreaElement.prototype, 'value').set
    setter.call(el, 'Hello D2-A')
    el.dispatchEvent(new Event('input', { bubbles: true }))
    return true
  `)
  // 分两步：输入与失焦必须在**不同的任务**里。React 的 setState 是批处理的，
  // 同一任务里 focus+blur 时 onBlur 闭包还拿着旧草稿（真实用户不可能这样操作）。
  await sleep(200)
  const afterInput = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel textarea')
    return el ? { value: el.value, focused: document.activeElement === el } : null
  `)
  console.log(`  · 输入后 ${JSON.stringify(afterInput)}`)
  const blurred = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel textarea')
    if (!el) return false
    const v = el.value
    el.focus()
    // React 18 的 onBlur 挂在 focusout 上：窗口未必是前台（开发实例可能也在跑），
    // el.blur() 在没拿到焦点时是空操作，所以显式派发一次 focusout 再 blur（两条都走）。
    el.dispatchEvent(new FocusEvent('focusout', { bubbles: true }))
    el.blur()
    return v
  `)
  check('在面板里改文案并失焦（= 应用）', blurred === 'Hello D2-A', String(blurred))

  // 先把可能的 toast 抓下来（成功/失败都要说清楚；失败时它就是唯一线索）。
  const toastText = await (async () => {
    const end = Date.now() + 4000
    while (Date.now() < end) {
      const msg = await hostDom(win)(`return document.querySelector('.toast-msg')?.textContent || ''`)
      if (msg) return msg
      await sleep(100)
    }
    return ''
  })()
  const diag = await hostDom(win)(`
    return {
      tabs: [...document.querySelectorAll('.rtab')].map((x) => ({ t: x.textContent.trim().slice(0, 24), on: x.classList.contains('on') })),
      dock: !!document.querySelector('[data-design-dock]'),
      panel: !!document.querySelector('.art-design-panel'),
      shot: !!document.querySelector('.browser-shot'),
      right: document.querySelector('.right')?.className || '',
    }
  `)
  console.log(`  · 诊断 ${JSON.stringify(diag)}`)
  const verNow = await hostDom(win)(`return document.querySelector('.rtab.on .rtab-t')?.textContent?.trim() || ''`)
  const diskNow = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
  console.log(`  · toast ${JSON.stringify(toastText)}；版本 ${verNow}；源码含新文案=${diskNow.includes('Hello D2-A')}`)

  // 成功判据不靠 UI 自说自话：版本号前移 + **磁盘源码真的变了** + 新版本 blob 一致。
  const afterEdit = await waitFor(async () => {
    const ver = await hostDom(win)(`return document.querySelector('.rtab.on .rtab-t')?.textContent?.trim() || ''`)
    if (!/v2/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
    if (!disk.includes('>Hello D2-A<')) return null
    return { ver, disk }
  }, { label: '改稿落盘（v2 + 源码含新文案）', timeout: 20000 })
  check('面板改稿产生了 v2', /v2/.test(afterEdit.ver), afterEdit.ver)
  check('源码文件真的写入了新文案（不是假成功）', /<h1 id="hero"[^>]*>Hello D2-A<\/h1>/.test(afterEdit.disk))

  // 新版本重载后：面板值保持（不闪回旧文案），撤销按钮可用。
  const afterReload = await waitFor(async () => {
    const r = await hostDom(win)(`
      const el = document.querySelector('.art-design-panel')
      const ta = el?.querySelector('textarea')
      const undo = el?.querySelector('[data-adp-action="undo"]')
      return ta && undo ? { text: ta.value, undoDisabled: undo.disabled } : null
    `)
    return r && r.text === 'Hello D2-A' && r.undoDisabled === false ? r : null
  }, { label: '重载后面板保持新值 + 撤销可用', timeout: 20000 })
  check('新版本重载后面板保持新文案', afterReload.text === 'Hello D2-A', afterReload.text)
  check('撤销按钮可用（栈里有一条）', afterReload.undoDisabled === false, JSON.stringify(afterReload))

  // 撤销：点面板上的「撤销」→ 产生 v3（不回退版本号）+ 源码回到原文案。
  const clickedUndo = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel [data-adp-action="undo"]')
    if (!el || el.disabled) return false
    el.click(); return true
  `)
  check('点「撤销」', clickedUndo === true)
  const afterUndo = await waitFor(async () => {
    const ver = await hostDom(win)(`return document.querySelector('.rtab.on .rtab-t')?.textContent?.trim() || ''`)
    if (!/v3/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
    if (!disk.includes('>Hello Design<')) return null
    return { ver, disk }
  }, { label: '撤销落盘（v3 + 源码回到原文案）', timeout: 20000 })
  check('撤销产生了 v3（版本号只增不减）', /v3/.test(afterUndo.ver), afterUndo.ver)
  check('撤销把源码还原成原文案', /<h1 id="hero"[^>]*>Hello Design<\/h1>/.test(afterUndo.disk))

  // ————————————————— P1-7 三个切片（深度编辑）—————————————————
  // 每个切片都按同一条判据验收：**磁盘源码字节真的变了** + 版本号前移 + 面板状态跟着变。
  // 光看 UI 不算数（"看起来改好了"是最容易骗过自己的失败模式）。

  console.log('\n[5.3/6] S1 Box model：四边输入 → 一条 padding 简写 → 一个版本')
  const boxFields = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel')
    if (!el) return null
    const sides = (p) => [...el.querySelectorAll('[data-adp-box="' + p + '"] [data-adp-field]')]
      .map((x) => x.getAttribute('data-adp-field'))
    return { margin: sides('margin'), padding: sides('padding'), total: el.querySelectorAll('[data-adp-field]').length }
  `)
  console.log(`  · 四边字段 ${JSON.stringify(boxFields)}`)
  check('padding 拆成上/右/下/左四个带标签输入框',
    JSON.stringify(boxFields?.padding) === JSON.stringify(['padding-top', 'padding-right', 'padding-bottom', 'padding-left']),
    JSON.stringify(boxFields?.padding))
  check('margin 同样拆成四个（顺序 = CSS 简写 T R B L）',
    JSON.stringify(boxFields?.margin) === JSON.stringify(['margin-top', 'margin-right', 'margin-bottom', 'margin-left']),
    JSON.stringify(boxFields?.margin))

  const padTyped = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel [data-adp-field="padding-top"]')
    if (!el) return null
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set
    setter.call(el, '12px')
    el.dispatchEvent(new Event('input', { bubbles: true }))
    return el.value
  `)
  check('padding-top 可写（受控输入）', padTyped === '12px', String(padTyped))
  await sleep(200)
  const shorthand = await hostDom(win)(`
    return document.querySelector('.art-design-panel [data-adp-box="padding"] .adp-box-shorthand')?.textContent?.trim() || ''
  `)
  // 四边 (12px,0px,0px,0px) → 最简简写 "12px 0px 0px"：面板要能回答"这一条到底会写成什么"。
  check('简写预览随四边实时更新（12px 0px 0px）', shorthand === '12px 0px 0px', shorthand)
  await hostDom(win)(`
    const el = document.querySelector('.art-design-panel [data-adp-field="padding-top"]')
    if (!el) return false
    el.dispatchEvent(new FocusEvent('focusout', { bubbles: true }))
    el.blur()
    return true
  `)
  const afterBox = await waitFor(async () => {
    const ver = await hostDom(win)(`return document.querySelector('.rtab.on .rtab-t')?.textContent?.trim() || ''`)
    if (!/v4/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
    if (!/padding:\s*12px 0px 0px/.test(disk)) return null
    return { ver, disk }
  }, { label: '四边改稿落盘（v4 + padding 简写）', timeout: 20000 })
  check('四边输入落成一条 padding 简写（服务端白名单只认简写）',
    /padding:\s*12px 0px 0px/.test(afterBox.disk) && !/padding-top/.test(afterBox.disk), afterBox.ver)
  check('Box model 改稿产生了 v4', /v4/.test(afterBox.ver), afterBox.ver)

  // 改稿 = 新版本 = **新视图**：上面那个 pwc 已经随旧视图销毁，后面所有页面侧操作
  // （注入令牌、selectBySelector、Shift+点击）都必须用重新找到的句柄。
  pwc = await previewAt(seeded.id, 4)
  const pv4 = previewVersionOf(pwc, seeded.id)
  console.log(`  · 重载后的预览 ${pwc.getURL()}（版本段 v${pv4}）`)
  check('改稿后预览换成了 v4 的新视图（不再复用已销毁的 WebContents）', pv4 === 4, `v${pv4}`)

  console.log('\n[5.4/6] S2 Design token 色板：页面定义的 --color-* → var(--token)')
  // 先跑 inspector 自带的自检：它在**本机这个 Chromium** 里插一段 :root 令牌 → 立刻读回
  // → 删掉。枚举层一旦坏掉（真机踩过：现代 Chrome 的 CSSStyleRule 也有 cssRules，
  // "有 cssRules 就只递归"会跳过 r.style，于是永远返回 []），表现只是"色板空了"，
  // 很难一眼定位。这条断言把失败点钉在枚举层，而不是后面的面板。
  const selfTest = await evalIn(pwc, `return window.__HAI_INSPECTOR__.selfTest?.() || null`)
  console.log(`  · designTokens 自检 ${JSON.stringify(selfTest)}`)
  check('designTokens 自检通过（普通 CSSStyleRule 的声明能读到，同一 task 即可）',
    !!selfTest && selfTest.ok === true && selfTest.sameTask === true, JSON.stringify(selfTest))

  // 令牌来自**这份文档自己**定义的 CSS 自定义属性（不新增后端；var() 能不能用只有页面知道）。
  // 种子里没有 :root 令牌，所以这里先注入一段 —— 等价于"产物自己的样式表里写了令牌"。
  // 插入与读取放在同一个 task 里是**验证过的**行为（Chrome 探针：appendChild 之后立刻
  // getComputedStyle 就能拿到值，designTokens() 同 task 返回令牌），不需要等一帧；
  // 万一将来某个引擎把样式表解析推迟，上面的自检会如实 ok=false。
  const tokenNames = await evalIn(pwc, `
    if (!document.getElementById('__e2e_tokens')) {
      const st = document.createElement('style')
      st.id = '__e2e_tokens'
      st.textContent = ':root{--color-brand:#ff0066;--color-surface:#101215;--radius-md:8px}'
      document.head.appendChild(st)
    }
    return (window.__HAI_INSPECTOR__.designTokens?.() || []).map((t) => t.name)
  `)
  console.log(`  · 令牌 ${JSON.stringify(tokenNames)}`)
  check('令牌读模型只收颜色（--color-* 进来，--radius-md 被排除）',
    Array.isArray(tokenNames) && tokenNames.includes('--color-brand') && tokenNames.includes('--color-surface')
      && !tokenNames.includes('--radius-md'), JSON.stringify(tokenNames))

  // 面板的读模型只在"选区/版本变了"时重取（chipsSig / viewVersion），注入样式不会触发。
  // 走一次 p → h1 的选区切换，等于用户重新点了一下元素 —— 比直接调 store 更接近真实路径。
  // 三条时序约束（真机上踩过的，别简化）：
  //   ① 两次切换之间要隔开：选区 sink 有 1s 尾沿合并，连着发会被并成一条（只剩 h1），
  //      chip 签名不变 → 面板不重取；
  //   ② 切换必须**可重试**：改稿重载后的 rebase 是 silent 的，若它落在我这次切换之后，
  //      会把我刚点亮的 p 覆盖回 h1 —— 效果与 ① 一样（面板永不重取）；
  //   ③ 所以判据不是"我切过一次"，而是"面板真的把色板画出来了"；没画出来就再切一次。
  let switchedAt = 0
  const switchSelection = async () => {
    await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('p') || false`)
    await sleep(1200)
    await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1') || false`)
  }
  const palette = await waitFor(async () => {
    const r = await hostDom(win)(`
      const el = document.querySelector('.art-design-panel')
      if (!el) return null
      const names = [...el.querySelectorAll('[data-adp-token]')].map((x) => x.getAttribute('data-adp-token'))
      const brand = el.querySelector('[data-adp-token="--color-brand"]')
      return {
        names,
        tag: el.querySelector('.adp-tag')?.textContent || '',
        brandBg: brand ? getComputedStyle(brand).backgroundColor : '',
      }
    `)
    if (r && r.tag.startsWith('h1') && r.names.includes('--color-brand')) return r
    if (Date.now() - switchedAt > 1600) {
      switchedAt = Date.now()
      await switchSelection()
    }
    return null
  }, { label: '颜色字段旁的 token 色板（--color-brand）', timeout: 30000 })
  check('文字色字段旁出现 token 色板', palette.names.includes('--color-brand') && palette.names.includes('--color-surface'),
    JSON.stringify(palette.names))
  // 色块画的是**解析后的颜色**（#ff0066），不是把 var() 当透明。
  check('令牌色块显示解析后的颜色（rgb(255, 0, 102)）', /255,\s*0,\s*102/.test(palette.brandBg), palette.brandBg)
  await shot(win, '04-design-tokens')

  const picked = await hostDom(win)(`
    const el = document.querySelector('.art-design-panel [data-adp-token="--color-brand"]')
    if (!el) return null
    el.click()
    return true
  `)
  check('点选令牌色块', picked === true)
  const afterToken = await waitFor(async () => {
    const ver = await hostDom(win)(`return document.querySelector('.rtab.on .rtab-t')?.textContent?.trim() || ''`)
    if (!/v5/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
    if (!/color:\s*var\(--color-brand\)/.test(disk)) return null
    return { ver, disk }
  }, { label: '令牌写稿落盘（v5 + var(--color-brand)）', timeout: 20000 })
  // 写 var(--token) 而不是 hex：lint 的 L6 只认前者，写死颜色会被判 L1。
  check('令牌点选写入 var(--color-brand)（不是 hex）',
    /color:\s*var\(--color-brand\)/.test(afterToken.disk) && !/color:\s*#ff0066/.test(afterToken.disk), afterToken.ver)
  check('令牌改稿产生了 v5', /v5/.test(afterToken.ver), afterToken.ver)

  // 同上：v5 又是一次改稿 → 再换一次视图。[5.5] 的坐标读取与 sendInputEvent 都要落在
  // 新句柄上（旧句柄上取坐标会直接抛 Object has been destroyed）。
  pwc = await previewAt(seeded.id, 5)
  const pv5 = previewVersionOf(pwc, seeded.id)
  console.log(`  · 重载后的预览 ${pwc.getURL()}（版本段 v${pv5}）`)
  check('令牌改稿后预览换成了 v5 的新视图', pv5 === 5, `v${pv5}`)

  console.log('\n[5.5/6] S3 多选批量：Shift+点击两个元素 → 批量改文字色 → 一次提交')
  // 真 Shift+点击（不是 selectBySelectors 直调）：面板的多选读模型必须由**用户手势**
  // 产生的那条 selection 上报驱动，否则测的是"函数能跑"而不是"Shift 能用"。
  //
  // 真机上这一步有三条坑（[5.5] 曾经就停在"面板还是单选 h1、selectedCount=1"）：
  //   ① **坐标必须现取**：新视图加载/字体替换/滚动都会让 getBoundingClientRect 变，
  //      算一次用到底就会点在空处（点空了什么都不发生，选区停在原处）；
  //   ② **新 WebContents 不一定有焦点**：没有焦点的视图 sendInputEvent 不派发
  //      （同一份代码在 [5/6] 里能点中，是因为那里先调了 pwc.focus()）；
  //   ③ **起点必须是 [h1]**：改稿重载后的 rebase 是 silent 的，可能还没落地或落成了
  //      别的元素；Shift+点击是"追加到当前选区"，起点不对就凑不出 h1+p。
  // 所以每次重试都重新读一次矩形、重新 focus、并把起点归一到 h1；count 已经是 2 就不再点
  // （判据始终是面板 data-adp-multi=2，不是"我点过一次"）。
  let clickedAt = 0
  let lastRect = null
  let clicks = 0
  const shiftClickP = async () => {
    const cur = await evalIn(pwc, `
      const i = window.__HAI_INSPECTOR__
      const n = i?.selectedCount?.() ?? 0
      return { n, sel: n === 1 ? (i.selectionInfo?.()?.selector || '') : '' }
    `)
    if (cur && cur.n >= 2) return { skipped: true, rect: lastRect } // 已经多选：不要再点
    if (!cur || cur.n !== 1 || cur.sel !== '#hero') {
      // 归一到"单选 h1"。silent：不碰 chip，紧接着的 Shift+点击自己会上报。
      await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1', true) || false`)
    }
    // ① 每次重试都重算落点（取文字左缘内 40px：<p> 整行都是文字，别点在行尾空白上）
    lastRect = await evalIn(pwc, `
      const el = document.querySelector('main > p')
      if (!el) return null
      const r = el.getBoundingClientRect()
      if (!r || !r.width || !r.height) return null
      return { x: Math.round(r.x + Math.min(40, r.width / 2)), y: Math.round(r.y + r.height / 2) }
    `)
    if (!lastRect) return { skipped: true, rect: null }
    // ② 焦点：视图在销毁中时 focus() 会抛，不阻断（下一轮重新取句柄）
    try { pwc.focus() } catch (e) { /* 视图正在销毁 */ }
    // 先 move 再 down/up：与文件里其它真鼠标步骤同一形态（Chromium 会按坐标命中，
    // 顺带把 hover 高亮对到同一处，失败时的截图才看得出点在哪）。
    pwc.sendInputEvent({ type: 'mouseMove', x: lastRect.x, y: lastRect.y, modifiers: ['shift'] })
    pwc.sendInputEvent({ type: 'mouseDown', x: lastRect.x, y: lastRect.y, button: 'left', clickCount: 1, modifiers: ['shift'] })
    pwc.sendInputEvent({ type: 'mouseUp', x: lastRect.x, y: lastRect.y, button: 'left', clickCount: 1, modifiers: ['shift'] })
    clicks++
    return { skipped: false, rect: lastRect }
  }
  const multiPanel = await waitFor(async () => {
    let count = 0
    try {
      count = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectedCount?.() ?? 0`)
    } catch (e) {
      // 句柄失效（这一步不改稿，理论上不该发生）：重新找，下一轮继续
      pwc = await previewAt(seeded.id, 5)
      return null
    }
    const r = await hostDom(win)(`
      const el = document.querySelector('.art-design-panel')
      if (!el) return null
      return {
        multi: el.getAttribute('data-adp-multi'),
        badge: el.querySelector('.adp-multi-tag')?.textContent?.trim() || '',
        fields: [...el.querySelectorAll('[data-adp-field]')].map((x) => x.getAttribute('data-adp-field')),
        textarea: !!el.querySelector('textarea'),
      }
    `)
    if (count === 2 && r && r.multi === '2') return { count, ...r }
    if (Date.now() - clickedAt > 1500) {
      clickedAt = Date.now()
      const attempt = await shiftClickP()
      console.log(`  · Shift+点击 ${attempt.skipped ? '跳过' : '发送'} @ ${JSON.stringify(attempt.rect)}（当前 selectedCount=${count}）`)
    }
    return null
  }, { label: 'Shift+点击后面板切成多选批量（已选 2 个元素）', timeout: 25000 })
  check('Shift+点击真的发出去过，落点取自点击当时的 <p> 矩形（每次重试重算 + 先 focus）',
    clicks > 0 && !!lastRect && lastRect.x > 0 && lastRect.y > 0,
    `clicks=${clicks} rect=${JSON.stringify(lastRect)}`)
  console.log(`  · 多选面板 ${JSON.stringify(multiPanel)}`)
  check('面板显示「已选 2 个元素」', /2/.test(multiPanel.badge), multiPanel.badge)
  check('批量模式只留可批量字段（字号/文字色/背景色），没有文案框',
    JSON.stringify(multiPanel.fields) === JSON.stringify(['font-size', 'color', 'background-color']) && multiPanel.textarea === false,
    JSON.stringify(multiPanel.fields))
  await shot(win, '05-design-multi')

  await hostDom(win)(`
    const el = document.querySelector('.art-design-panel [data-adp-field="color"]')
    if (!el) return false
    const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value').set
    setter.call(el, '#00ff00')
    el.dispatchEvent(new Event('input', { bubbles: true }))
    return true
  `)
  await sleep(200)
  await hostDom(win)(`
    const el = document.querySelector('.art-design-panel [data-adp-field="color"]')
    if (!el) return false
    el.dispatchEvent(new FocusEvent('focusout', { bubbles: true }))
    el.blur()
    return true
  `)
  const afterBatch = await waitFor(async () => {
    const ver = await hostDom(win)(`return document.querySelector('.rtab.on .rtab-t')?.textContent?.trim() || ''`)
    if (!/v6/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
    const hits = (disk.match(/color:\s*#00ff00/g) || []).length
    return hits === 2 ? { ver, disk, hits } : null
  }, { label: '批量改色落盘（v6 + h1 与 p 都写了 color）', timeout: 20000 })
  // 一次提交 = 多个 DesignOp = **一个**版本（不是"改了两个元素就两个版本"）。
  check('批量改色在源码里落到两个元素（h1 + p）', afterBatch.hits === 2, String(afterBatch.hits))
  check('批量改稿只产生一个版本（v6）', /v6/.test(afterBatch.ver), afterBatch.ver)
  check('批量没有把文案改掉（两个元素的文案各自保留）',
    /<h1 id="hero"[^>]*>Hello Design<\/h1>/.test(afterBatch.disk) && /Click the heading in Design mode/.test(afterBatch.disk))


  console.log('\n[6/6] 发送正文里的 <selection data_src>（Go 侧唯一注入点）')
  const go = spawnSync('go', [
    'test', './desktop/bridge',
    '-run', 'TestSelectionInjectionCarriesSource',
    '-count=1',
  ], { cwd: REPO, env: goEnv, stdio: 'inherit' })
  check('TestSelectionInjectionCarriesSource 通过', go.status === 0, `exit=${go.status}`)

  console.log(`\n${fails.length ? '❌' : '✅'} 产物设计模式 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 主进程入口：临时 HOME 必须在 require main 之前设好 ——
// main 模块求值时就决定 cfgDir / userData（HAI_DATA_DIR 多实例模式），晚一步就会
// 写到用户真实的 ~/.go-code 里。
const dataDir = makeTemp('hai-design-e2e-data-')
const ws = makeTemp('hai-design-e2e-ws-')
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
