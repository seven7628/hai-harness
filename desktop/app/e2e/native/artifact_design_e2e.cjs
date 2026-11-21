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

  console.log('\n[4/6] 真鼠标点「设计」')
  await waitFor(() => hostDom(win)(`
    const b = document.querySelector('.at-design')
    return !!b && !b.disabled
  `), { label: '设计按钮可用', timeout: 30000 })
  const btn = await hostDom(win)(`
    const b = document.querySelector('.at-design')
    const r = b.getBoundingClientRect()
    return { x: r.left + r.width / 2, y: r.top + r.height / 2, title: b.title, pressed: b.getAttribute('aria-pressed') }
  `)
  console.log(`  · 设计按钮 @ (${Math.round(btn.x)}, ${Math.round(btn.y)}) title=${JSON.stringify(btn.title)}`)
  win.webContents.sendInputEvent({ type: 'mouseMove', x: Math.round(btn.x), y: Math.round(btn.y) })
  win.webContents.sendInputEvent({ type: 'mouseDown', x: Math.round(btn.x), y: Math.round(btn.y), button: 'left', clickCount: 1 })
  win.webContents.sendInputEvent({ type: 'mouseUp', x: Math.round(btn.x), y: Math.round(btn.y), button: 'left', clickCount: 1 })
  await waitFor(() => hostDom(win)(`
    const b = document.querySelector('.at-design')
    return !!b && b.getAttribute('aria-pressed') === 'true' && !b.disabled
  `), { label: '设计模式开启（aria-pressed=true）', timeout: 10000 })
  // 500ms 是 store 的 ACK 兜底：过了还没开成会自己退回 blocked。
  await sleep(700)
  const designOn = await hostDom(win)(`
    const b = document.querySelector('.at-design')
    return !!b && b.getAttribute('aria-pressed') === 'true'
  `)
  check('设计模式保持开启（没有被 ACK 超时打回 blocked）', designOn === true)
  await shot(win, '02-design-on')

  console.log('\n[5/6] 在预览视图里真鼠标点 <h1>')
  const pwc = await waitFor(() => {
    const list = webContents.getAllWebContents().filter((w) => !w.isDestroyed())
    const hit = list.find((w) => /^http:\/\/127\.0\.0\.1:/.test(w.getURL()))
    return hit || null
  }, { label: '预览 WebContentsView', timeout: 30000 })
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
  // 面包屑祖先段可点：closed shadow 里拿不到 DOM，用只读 crumbSegments 拿到每段矩形，
  // 再发真鼠标事件。段索引 0 是根（main），最后一段是当前元素。
  const segs = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.crumbSegments?.() || []`)
  const first = segs[0]
  check('面包屑至少两段且祖先段有矩形', segs.length >= 2 && !!first && first.width > 0 && first.height > 0,
    JSON.stringify(segs))
  if (first) {
    const cx = Math.round(first.x + first.width / 2)
    const cy = Math.round(first.y + first.height / 2)
    pwc.sendInputEvent({ type: 'mouseDown', x: cx, y: cy, button: 'left', clickCount: 1 })
    pwc.sendInputEvent({ type: 'mouseUp', x: cx, y: cy, button: 'left', clickCount: 1 })
    const byCrumb = await waitFor(async () => {
      const label = await hostDom(win)(`return document.querySelector('[data-artifact-chip] .doc-chip-name')?.textContent || ''`)
      return /^main\b/.test(label) ? label : null
    }, { label: '点面包屑祖先段 → chip 变 main', timeout: 10000 })
    check('点面包屑祖先段选中父级', /^main\b/.test(byCrumb), byCrumb)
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

  console.log('\n[5.2/6] 属性面板：真改一次文案 → 落成新版本 → 撤销')
  // 多选恢复那一步把选区留成了 [h1, p]；面板只在"恰好一个元素"时出现，先点回 h1。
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
      }
    `)
    return r && r.tag.startsWith('h1') ? r : null
  }, { label: '属性面板（.art-design-panel，指向 h1）', timeout: 15000 })
  console.log(`  · 面板 ${JSON.stringify(panel)}`)
  await shot(win, '03-design-panel')
  check('面板显示当前文案（读模型来自 selectionInfo）', panel.text === 'Hello Design', String(panel.text))
  check('面板含文案 + 5 条样式字段', panel.fields === 6, String(panel.fields))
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
      toolbar: !!document.querySelector('.artifact-toolbar'),
      panel: !!document.querySelector('.art-design-panel'),
      shot: !!document.querySelector('.browser-shot'),
      right: document.querySelector('.right')?.className || '',
    }
  `)
  console.log(`  · 诊断 ${JSON.stringify(diag)}`)
  const verNow = await hostDom(win)(`return document.querySelector('.artifact-toolbar .at-ver')?.textContent?.trim() || ''`)
  const diskNow = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
  console.log(`  · toast ${JSON.stringify(toastText)}；版本 ${verNow}；源码含新文案=${diskNow.includes('Hello D2-A')}`)

  // 成功判据不靠 UI 自说自话：版本号前移 + **磁盘源码真的变了** + 新版本 blob 一致。
  const afterEdit = await waitFor(async () => {
    const ver = await hostDom(win)(`return document.querySelector('.artifact-toolbar .at-ver')?.textContent?.trim() || ''`)
    if (!/^v2$/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
    if (!disk.includes('>Hello D2-A<')) return null
    return { ver, disk }
  }, { label: '改稿落盘（v2 + 源码含新文案）', timeout: 20000 })
  check('面板改稿产生了 v2', afterEdit.ver === 'v2', afterEdit.ver)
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
    const ver = await hostDom(win)(`return document.querySelector('.artifact-toolbar .at-ver')?.textContent?.trim() || ''`)
    if (!/^v3$/.test(ver)) return null
    const disk = fs.readFileSync(path.join(ws, 'artifacts', 'e2e', 'index.html'), 'utf8')
    if (!disk.includes('>Hello Design<')) return null
    return { ver, disk }
  }, { label: '撤销落盘（v3 + 源码回到原文案）', timeout: 20000 })
  check('撤销产生了 v3（版本号只增不减）', afterUndo.ver === 'v3', afterUndo.ver)
  check('撤销把源码还原成原文案', /<h1 id="hero"[^>]*>Hello Design<\/h1>/.test(afterUndo.disk))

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
