#!/usr/bin/env electron
// artifact_design_toolbar_e2e.cjs —— 设计模式「页面内浮层」的 Electron 原生 e2e（**不用 Playwright**）。
//
// 这一条只测**页面侧**（artifacts/inspector.js）：工具条与右键菜单是不是真的在那儿、
// 尺寸对不对、每个按钮点下去有没有真的发消息、黑曜石色板是不是真的生效、键盘能不能用。
// 宿主的接线（design_action 的消费方）由下一任务做，所以这里断言的是**线上真实发出的
// 消息**：在预览页里包一层 window.fetch（inspector 的 send() 走的就是这条 HTTP 通道），
// 每条消息都原样记下来再放行 —— 既不是 mock，也不依赖宿主回执。
//
// 为什么不用 Playwright：和 artifact_design_e2e.cjs 同一条理由 —— 这条链路的最后一公里
// 是**真鼠标**。Electron 自己在主进程里就有 sendInputEvent，事件从 Chromium 的输入管线
// 进页面（与用户点击同一条路），不需要外部驱动库。
//
// 覆盖：
//   1. 真应用 / 真 Go 桥 / 真 WebContentsView 里打开一个 HTML 产物并开设计模式；
//   2. 工具条出现、紧凑（40–44px 高）、距底 16–20px、浮在内容之上且只挡自己那块；
//   3. 按钮齐全（select / hand / text / 评论 / 更多 / Ask Agent）且顺序稳定；
//      工具条**不**重复元素级编辑（改文案/改颜色/改字号只在右键菜单里）；
//   4. select ↔ hand ↔ text 真鼠标切换（状态 + design_action phase:tool）；
//   5. hand 真的"把页面还给用户"：不 preventDefault、不选元素；切回 select 立刻恢复；
//   6. text 点元素 → design_action text（phase:element）且仍然选中；
//   7. 状态胶囊 → design_action properties；评论 → 打开 composer（textarea + 发送/取消）
//      → design_action comment（text + 选区）；
//   8. 右键菜单用应用的黑曜石令牌（computed style 判据，不是暖棕）、分组分隔线、
//      图标 + 文案 + 快捷键；
//   9. 菜单键盘：首项聚焦、↑↓ 移动、Enter 激活、Esc 关闭、右下角右键夹在视口内；
//  10. 「更多…」只放全局项（重新加载 / 清空选区）：不重复元素级动作，也没有退出设计
//      （退出只有宿主 dock 状态条一个出口）；
//  11. 图标盒：所有按钮（含 Ask Agent 的星号）都是 16×16、在按钮内上下居中，
//      星号与文字垂直中心差 ≤1px（截图报障的"图标一大一小 / 没对齐"）；
//  12. Ask Agent 打开的是**页面内** composer（贴在工具条上方、不压胶囊），
//      chip 有选区/无选区两种文案、⌘↵ 发送 design_action ask（phase:composer + 选区身份）、
//      Esc / 再点一次收起、空内容发送键 disabled；
//  13. 既有契约没被破坏：selectBySelector / designTokens / selfTest / context_action。
//
// 用法：cd desktop/app && npm run e2e:artifact-design-toolbar:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 桥起不来 / 种子失败）。
const { app, webContents, nativeTheme } = require('electron')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用把 HOME 指到临时数据根，但 `go` 不该跟着丢模块缓存（离线机器会卡在下载）。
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

// 视觉验收：HAI_E2E_SHOTS=<dir> 时把预览页截下来（工具条/菜单只存在于预览页这一侧）。
const SHOT_DIR = process.env.HAI_E2E_SHOTS || ''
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

const makeTemp = (prefix) => fs.mkdtempSync(path.join(os.tmpdir(), prefix))

// 颜色比较：Chromium 的 computed 值把 .10 序列化成 "0.1"、把 #fff 序列化成 "rgb(255, 255, 255)"，
// 直接比字符串会被这种表示差异绊倒。按分量比，alpha 容差 0.005。
function parseColor(v) {
  const m = /^rgba?\(([^)]+)\)$/.exec(String(v || '').trim())
  if (!m) return null
  const p = m[1].split(',').map((x) => parseFloat(x))
  if (p.length < 3 || p.some((x) => Number.isNaN(x))) return null
  return { r: p[0], g: p[1], b: p[2], a: p.length > 3 ? p[3] : 1 }
}
function sameColor(a, b) {
  const x = parseColor(a)
  const y = parseColor(b)
  return !!x && !!y && x.r === y.r && x.g === y.g && x.b === y.b && Math.abs(x.a - y.a) < 0.005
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

const hostDom = (win) => (expr) => evalIn(win.webContents, expr)

async function waitForWindow() {
  return await waitFor(() => require('electron').BrowserWindow.getAllWindows()[0] || null, {
    label: '主窗口',
    timeout: 30000,
  })
}

async function waitForLoad(win) {
  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
}

// —— 预览 WebContents 的查找 ——
// 预览永远是本地预览服务（127.0.0.1 的 http），URL 形如
//   http://127.0.0.1:<port>/<slug>/<id>/<v>/<sig>/<rel>?e=…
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

/**
 * 等"当前这一份"预览，并且 inspector 真的接管了 design。
 *
 * 早一步求值会打在还没装 inspector 的页面上（静默 no-op），后面就是在等一个永远不来的
 * 状态 —— 所以判据是页面自己的回答，不是宿主的按钮状态。
 */
async function previewReady(artifactId, minVersion) {
  const re = new RegExp(`/${artifactId.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}/(\\d+)/`)
  return waitFor(async () => {
    let best = null
    for (const w of webContents.getAllWebContents().filter((x) => !x.isDestroyed())) {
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

// —— 真鼠标 ——
//
// sendInputEvent 的坐标是**视图 DIP**，页面里拿到的是 CSS px：乘一次 zoomFactor 才对齐
// （与 artifact_design_e2e.cjs 同一处置）。
async function clickAt(wc, x, y, button = 'left') {
  const zoom = wc.getZoomFactor()
  const px = Math.round(x * zoom)
  const py = Math.round(y * zoom)
  wc.focus()
  wc.sendInputEvent({ type: 'mouseMove', x: px, y: py })
  await sleep(40)
  wc.sendInputEvent({ type: 'mouseDown', x: px, y: py, button, clickCount: 1 })
  wc.sendInputEvent({ type: 'mouseUp', x: px, y: py, button, clickCount: 1 })
  await sleep(180)
}

/**
 * 真打字。三条通道按「像不像用户」排序，返回实际生效的那条（报告里能看出走的哪条）：
 *   ① char：Chromium 的输入字符通道；
 *   ② insertText：Electron 的输入法通道（CJK 在部分机器上只有这条进得去）；
 *   ③ keyDown/keyUp：ASCII 兜底。
 * probe 必须判**整段是否一致**（不是"非空"）：判非空会在只打进去一半时提前收工。
 */
async function typeInto(wc, text, probe) {
  wc.focus()
  for (const ch of text) {
    wc.sendInputEvent({ type: 'char', keyCode: ch })
    await sleep(16)
  }
  await sleep(140)
  if (await probe()) return 'char'
  try {
    wc.insertText(text)
    await sleep(160)
    if (await probe()) return 'insertText'
  } catch { /* 老版本没有 insertText：继续兜底 */ }
  for (const ch of text) {
    wc.sendInputEvent({ type: 'keyDown', keyCode: ch })
    wc.sendInputEvent({ type: 'keyUp', keyCode: ch })
    await sleep(16)
  }
  await sleep(140)
  return (await probe()) ? 'keyDown' : 'none'
}

async function sendKey(wc, keyCode) {
  wc.focus()
  wc.sendInputEvent({ type: 'keyDown', keyCode })
  wc.sendInputEvent({ type: 'keyUp', keyCode })
  await sleep(160)
}

// ⌘/Ctrl+Enter：composer 的发送快捷键。modifiers 走 Chromium 的输入管线，
// 与用户按住修饰键不是两条路。
async function sendCmdEnter(wc) {
  const mods = process.platform === 'darwin' ? ['meta'] : ['control']
  wc.focus()
  wc.sendInputEvent({ type: 'keyDown', keyCode: 'Return', modifiers: mods })
  wc.sendInputEvent({ type: 'keyUp', keyCode: 'Return', modifiers: mods })
  await sleep(220)
}

// —— 上行消息的观察窗 ——
//
// inspector 的 send() 在 http: 文档里走 fetch（X-Hai-Selection: 1）。包一层 window.fetch
// 就能看到**线上真正发出去的那条消息**：不 mock、不改页面逻辑，也不要求宿主已经接线。
async function installRecorder(wc) {
  return evalIn(wc, `
    window.__haiSent = []
    if (!window.__haiWrapped) {
      window.__haiWrapped = true
      const orig = window.fetch.bind(window)
      window.fetch = function (input, init) {
        try {
          const body = init && init.body ? String(init.body) : ''
          const msg = JSON.parse(body)
          if (msg && msg.type) window.__haiSent.push({ type: msg.type, seq: msg.seq, payload: msg.payload || {}, at: Date.now() })
        } catch (e) { /* 不是我们的 JSON：原样放行 */ }
        return orig(input, init)
      }
    }
    return true
  `)
}

const sentAll = (wc) => evalIn(wc, `return window.__haiSent || []`)
const sentCount = async (wc) => (await sentAll(wc)).length

function pickDesignAction(list, action, extra) {
  return list.filter((m) => {
    if (m.type !== 'design_action') return false
    if (action && m.payload.action !== action) return false
    if (extra) {
      for (const k of Object.keys(extra)) {
        if (m.payload[k] !== extra[k]) return false
      }
    }
    return true
  })
}

async function run(win) {
  console.log('\n[1/7] 种产物 + 启动真应用')
  const seeded = seedArtifact(ws)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 产物 ${seeded.id} v${seeded.version}`)
  await waitForLoad(win)
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }

  console.log('\n[2/7] 注入项目树并重启渲染层')
  const projects = JSON.stringify({ paths: [ws], active: ws })
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(projects)}); return true`)
  await win.webContents.reload()
  const shell = await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), {
    label: '应用壳（.new-session-btn）',
  })
  check('应用进入工作区（不是 BootScreen）', shell === true)
  // 深色主题是黑曜石色板的判据来源：nativeTheme 决定预览页的
  // prefers-color-scheme，页面侧 themeOf() 读的就是它。
  //
  // 必须放在渲染层起来**之后**：App.tsx 挂载时会用持久化的主题偏好再调一次
  // settings:apply-theme，提前设会被它覆盖（那是真实行为，不是 bug）。
  try { nativeTheme.themeSource = 'dark' } catch { /* 没有 nativeTheme 的旧版：菜单走浅色判据 */ }

  console.log('\n[3/7] 新建会话 → 打开产物管理页 → 点卡片')
  await hostDom(win)(`document.querySelector('.new-session-btn').click(); return true`)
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
  const cardId = await hostDom(win)(`
    const c = document.querySelector('.art-card[data-artifact-id]')
    const id = c.getAttribute('data-artifact-id')
    c.click()
    return id
  `)
  check('点产物卡片', cardId === seeded.id, `期望 ${seeded.id}，实际 ${cardId}`)

  console.log('\n[4/7] 标签右键菜单 → Design 模式')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.rtab.on')`), { label: '激活产物标签', timeout: 30000 })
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
  // 宿主不再有 design dock（Phase 5 收口：常驻 UI 只在页面内 toolbar）。
  // 设计态由 previewReady 直接问页面：isEnabled + isDesign，而不是等宿主某个节点出现。

  const pwc = await previewReady(seeded.id, seeded.version)
  console.log(`  · 预览 ${pwc.getURL()} zoom=${pwc.getZoomFactor()}`)
  await installRecorder(pwc)
  // innerWidth/innerHeight 含滚动条；position:fixed 的百分比按 clientWidth/clientHeight
  // （初始包含块）解析。判"水平居中"必须用后者，否则差出一个滚动条宽度。
  const vp = await evalIn(pwc, `return {
    w: window.innerWidth, h: window.innerHeight,
    cw: document.documentElement.clientWidth, ch: document.documentElement.clientHeight,
    dpr: window.devicePixelRatio,
  }`)
  console.log(`  · 预览视口 ${JSON.stringify(vp)}`)

  // 主题决定用哪一套令牌判据（深色黑曜石 / 浅色纸感）。一次读好，工具条与菜单共用。
  const tone = await evalIn(pwc, `return window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'`)
  const TOKENS = {
    dark: {
      // 工具条 = 玻璃（透），菜单 = 更实（保证文字可读）—— 靠明度阶梯分层，不靠色相。
      tb: 'rgba(10, 10, 13, 0.82)',
      tbLine: 'rgba(255, 255, 255, 0.10)',
      menuBg: 'rgb(18, 18, 22)',
      menuLine: 'rgba(255, 255, 255, 0.12)',
      fg: 'rgb(242, 242, 243)',
      accent: 'rgb(138, 160, 255)',
    },
    light: {
      tb: 'rgba(251, 250, 249, 0.92)',
      tbLine: 'rgb(228, 226, 222)',
      menuBg: 'rgb(255, 255, 255)',
      menuLine: 'rgb(228, 226, 222)',
      fg: 'rgb(19, 19, 22)',
      accent: 'rgb(59, 91, 219)',
    },
  }[tone]
  console.log(`  · 页面主题 ${tone}，令牌 ${JSON.stringify(TOKENS)}`)

  // ————————————————————— [5/7] 工具条：出现 / 尺寸 / 按钮 —————————————————————
  console.log('\n[5/7] 工具条：出现 / 紧凑 / 按钮齐全')
  // 量之前先等几何稳定（连续两次采样一致）：入场动画/首帧布局都可能让 rect 变一次，
  // 早量一帧就会把"距底 18px"量成别的数。
  const tb = await waitFor(async () => {
    const a = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.toolbarSnapshot?.() || null`)
    if (!a) return null
    await sleep(60)
    const b = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.toolbarSnapshot?.() || null`)
    if (!b) return null
    const stable = ['x', 'y', 'width', 'height', 'bottomGap'].every((k) => Math.abs(a[k] - b[k]) < 0.5)
    return stable ? b : null
  }, { label: '工具条快照（几何稳定）', timeout: 15000 })
  await shotWC(pwc, '01-toolbar')
  console.log(`  · 工具条 rect=${JSON.stringify({ x: tb.x, y: tb.y, w: tb.width, h: tb.height, bottom: tb.rectBottom })}`)
  console.log(`  · 视口 innerHeight=${tb.innerHeight} clientHeight=${tb.clientHeight} visualViewport=${tb.visualViewportHeight}`)
  console.log(`  · computed bottom=${tb.cssBottom} height=${tb.cssHeight} → bottomGap=${tb.bottomGap}（innerHeight 口径 ${tb.bottomGapInner}）`)
  check('预览页里出现悬浮工具条（不是宿主 dock）', !!tb && tb.width > 200 && tb.height > 0, JSON.stringify(tb && { w: tb.width, h: tb.height }))
  // 32–36px = 宿主 `.hai-toolbar` 的高度（24px 按钮 + 4px 上下内边距 + 1px 边线）。
  // 2026-11 统一悬浮工具条时从 42px 收到这一档：设计模式工具条和 Board 选区条、
  // 白板工具条必须同高（基准是用户圈出的 Board 选区条），不再是"页面里另做一套"。
  check('工具条紧凑：32–36px 高（与宿主 .hai-toolbar 同高）',
    Math.round(tb.height) >= 32 && Math.round(tb.height) <= 36, String(tb.height))
  // 以**真实页面视口**为准：position:fixed 的 bottom 按初始包含块（clientHeight，不含
  // 滚动条）解析，不是 innerHeight。两个口径都打印出来，失败时一眼能分清是"CSS 没生效"
  // 还是"量错了视口"。
  check('工具条距页面底部 16–20px（clientHeight 口径 + computed bottom:18px）',
    tb.bottomGap >= 16 && tb.bottomGap <= 20 && tb.cssBottom === '18px',
    JSON.stringify({
      bottomGap: tb.bottomGap, cssBottom: tb.cssBottom,
      rectBottom: tb.rectBottom, clientHeight: tb.clientHeight, innerHeight: tb.innerHeight,
    }))
  check('工具条水平居中', Math.abs((tb.x + tb.width / 2) - vp.cw / 2) <= 2, `center=${tb.x + tb.width / 2} cw/2=${vp.cw / 2}`)
  // 截图验收踩过：877px 预览宽度下右侧 Ask Agent 只剩 "As"。居中 + translateX(-50%)
  // 一旦超宽就左右各溢出一半，所以"条完全在视口内"必须是一条硬断言。
  check('工具条完整在视口内（left>=0 且 right<=clientWidth）',
    tb.x >= 0 && tb.right <= tb.clientWidth + 0.5 && tb.width <= tb.clientWidth,
    JSON.stringify({ left: tb.x, right: tb.right, width: tb.width, clientWidth: tb.clientWidth, innerWidth: tb.innerWidth }))
  check('工具条浮在内容之上（z-index 高、pointer-events:auto）',
    Number(tb.style.zIndex) > 0 && tb.style.pointerEvents === 'auto' && tb.style.position === 'fixed',
    JSON.stringify({ z: tb.style.zIndex, pe: tb.style.pointerEvents, pos: tb.style.position }))
  check(`工具条是半透明黑曜石玻璃（${TOKENS.tb}）+ backdrop-filter`,
    sameColor(tb.style.background, TOKENS.tb) && /blur/.test(tb.style.backdropFilter),
    JSON.stringify({ bg: tb.style.background, want: TOKENS.tb, bf: tb.style.backdropFilter }))
  check(`工具条边线 1px（${TOKENS.tbLine}）+ 顶部 1px 高光（inset）`,
    sameColor(tb.style.borderColor, TOKENS.tbLine) && /inset/.test(tb.style.boxShadow),
    JSON.stringify({ bd: tb.style.borderColor, want: TOKENS.tbLine, sh: tb.style.boxShadow }))
  check('工具条是圆角 + 细边 + 轻阴影',
    parseFloat(tb.style.radius) >= 8 && tb.style.borderWidth === '1px' && tb.style.boxShadow !== 'none',
    JSON.stringify({ r: tb.style.radius, b: tb.style.borderWidth, sh: tb.style.boxShadow }))

  const ids = tb.buttons.map((b) => b.id)
  console.log(`  · 按钮 ${JSON.stringify(ids)}`)
  check('按钮齐全且顺序稳定：select/hand/text · 评论/更多 · Ask Agent · 退出',
    JSON.stringify(ids) === JSON.stringify(['select', 'hand', 'text', 'comment', 'more', 'ask-agent', 'exit']),
    JSON.stringify(ids))
  check('工具条不重复元素级编辑（改文案/改颜色/改字号只在右键菜单）',
    !ids.some((id) => /focus_text|focus_color|focus_font-size|copy_selector|open_source/.test(id)),
    JSON.stringify(ids))
  check('有分隔线把"工具 / 动作 / Ask / 退出"分开', tb.separators === 3, String(tb.separators))
  const askBtn = tb.buttons.find((b) => b.id === 'ask-agent')
  // 窄视口（<900）文案收成 "Ask"，宽视口是 "Ask Agent"：两种都算对，但必须和密度一致。
  const wantAskLabel = tb.clientWidth < 900 ? 'Ask' : 'Ask Agent'
  check(`右侧 Ask Agent 与其它按钮同一皮肤（${tb.clientWidth}px → "${wantAskLabel}"）`,
    !!askBtn && askBtn.primary === false && askBtn.label === wantAskLabel,
    JSON.stringify(askBtn && { p: askBtn.primary, l: askBtn.label, want: wantAskLabel, compact: tb.compact }))
  check('Ask Agent 按钮本身也完整在视口内（没有被裁成 "As"）',
    !!askBtn && askBtn.x + askBtn.width <= tb.clientWidth + 0.5 && askBtn.width >= 40,
    JSON.stringify(askBtn && { right: askBtn.x + askBtn.width, clientWidth: tb.clientWidth, w: askBtn.width }))
  // 26px = 只剩图标（按钮同时带 .hai-tb-btn 的 width:26px 时的表现）。文案必须真的占到宽度：
  // 图标 14 + 间距 4 + "Ask" ≈ 20 + 内边距 18 → compact 下也在 55px 上下。
  check('Ask Agent 的文案真的渲染出来了（不是只剩图标/半个字）',
    !!askBtn && askBtn.width >= 48 && askBtn.labelWidth >= 12,
    JSON.stringify(askBtn && { w: askBtn.width, labelW: askBtn.labelWidth, label: askBtn.label }))
  // 基准是 Board 选区条：Ask Agent 不是实心主按钮，和图标键一样是透明底、悬停才亮。
  check('Ask Agent 不是实心主按钮（透明底，与图标键同一皮肤）',
    !!askBtn && /rgba\(0, 0, 0, 0\)|transparent/.test(askBtn.background),
    JSON.stringify(askBtn && { bg: askBtn.background }))
  check(`Ask Agent 的文字用前景色（${tone} ${TOKENS.fg}）`,
    !!askBtn && sameColor(askBtn.color, TOKENS.fg),
    JSON.stringify(askBtn && { fg: askBtn.color, want: TOKENS.fg }))
  const exitBtn = tb.buttons.find((b) => b.id === 'exit')
  check('右侧有「退出设计」按钮（唯一常驻的退出入口）',
    !!exitBtn && exitBtn.kind === 'action' && /退出设计/.test(exitBtn.title),
    JSON.stringify(exitBtn && { t: exitBtn.title, x: exitBtn.x }))
  check('「退出设计」在最右侧（Ask Agent 之后）',
    !!exitBtn && !!askBtn && exitBtn.x > askBtn.x + askBtn.width,
    JSON.stringify({ exit: exitBtn && exitBtn.x, ask: askBtn && askBtn.x }))
  check('没有 note/frame/arrow 这类画布工具（不渲染假入口）',
    !ids.some((id) => /^(note|frame|arrow|pen|shape)$/.test(id)), JSON.stringify(ids))

  // —— 图标盒（截图报障：图标一大一小、没上下居中、星号跟文字不齐）——
  // 判据全部是几何：CSS 16×16 的 SVG 盒 + 盒中心与按钮中心同轴 + 星号盒中心与文字盒中心
  // 同轴。三个都用渲染后的 getBoundingClientRect，不读 CSS 声明（声明对了也可能被别处覆盖）。
  const withIcon = tb.buttons.filter((b) => !!b.svg)
  check('每个按钮都带 SVG 图标', withIcon.length === tb.buttons.length,
    JSON.stringify(tb.buttons.map((b) => [b.id, !!b.svg])))
  const offSize = withIcon.filter((b) => Math.abs(b.svg.width - 16) > 0.51 || Math.abs(b.svg.height - 16) > 0.51)
  check('所有工具栏 SVG 都是 16×16（同一图标盒，没有 14/16 混用）', offSize.length === 0,
    JSON.stringify(offSize.map((b) => [b.id, b.svg.width, b.svg.height])))
  const offCenter = withIcon.filter((b) =>
    Math.abs((b.svg.y + b.svg.height / 2) - (b.y + b.height / 2)) > 1)
  check('每个 SVG 在按钮内上下居中（中心差 ≤1px）', offCenter.length === 0,
    JSON.stringify(offCenter.map((b) => [b.id, b.svg.y + b.svg.height / 2, b.y + b.height / 2])))
  const outOfBox = withIcon.filter((b) =>
    b.svg.y < b.y - 0.5 || b.svg.y + b.svg.height > b.y + b.height + 0.5)
  check('SVG 不越出按钮盒', outOfBox.length === 0,
    JSON.stringify(outOfBox.map((b) => [b.id, b.svg.y, b.y, b.height])))
  const askStarGap = askBtn && askBtn.svg && askBtn.text
    ? Math.abs((askBtn.svg.y + askBtn.svg.height / 2) - (askBtn.text.y + askBtn.text.height / 2))
    : 99
  check('Ask Agent 的星号与文字垂直中心差 ≤1px', askStarGap <= 1,
    JSON.stringify(askBtn && { gap: askStarGap, svg: askBtn.svg, text: askBtn.text }))
  check('状态胶囊显示「设计模式 · …」', /设计模式/.test(tb.pill.text) && tb.pill.visible === true, tb.pill.text)
  // 常驻 chrome 只允许"底部工具条 + 状态胶囊"：页面内面包屑已删除（截图红线的那条）。
  const chrome = await evalIn(pwc, `
    const i = window.__HAI_INSPECTOR__
    return {
      crumbBox: i.crumbBox ? i.crumbBox() : 'missing',
      segments: i.crumbSegments ? i.crumbSegments() : 'missing',
      breadcrumb: i.breadcrumb ? i.breadcrumb() : '',
    }
  `)
  check('页面内不再渲染面包屑（#hai-design-crumb 已删除）',
    chrome.crumbBox === null && Array.isArray(chrome.segments) && chrome.segments.length === 0,
    JSON.stringify(chrome))
  check('胶囊在工具条上方（不重叠）', tb.pill.y + tb.pill.height <= tb.y + 1,
    `pill.bottom=${tb.pill.y + tb.pill.height} bar.top=${tb.y}`)

  // ————————————————————— [6/7] 工具切换 / hand / text / Ask —————————————————————
  console.log('\n[6/7] 工具切换与动作接线')
  const btnAt = (snap, id) => snap.buttons.find((b) => b.id === id)
  const snapNow = () => evalIn(pwc, `return window.__HAI_INSPECTOR__?.toolbarSnapshot?.() || null`)

  const handBtn = btnAt(tb, 'hand')
  // 预热：页面里第一次 sendInputEvent 可能被窗口激活/焦点转移吞掉（不产生任何
  // mousedown/click）。先点一次当前已激活的 select（幂等、无副作用），再点 hand；
  // 否则 hand 会成为"第一次点击"而稳定失败，看起来像工具切换坏了。
  const warmBtn = btnAt(tb, 'select')
  await clickAt(pwc, warmBtn.x + warmBtn.width / 2, warmBtn.y + warmBtn.height / 2)
  await clickAt(pwc, handBtn.x + handBtn.width / 2, handBtn.y + handBtn.height / 2)
  const afterHand = await snapNow()
  let sent = await sentAll(pwc)
  const handMsg = pickDesignAction(sent, 'hand', { phase: 'tool' }).pop()
  check('点抓手 → 工具切成 hand', afterHand.tool === 'hand', afterHand.tool)
  check('抓手按钮进入 active（aria-pressed + .on）',
    btnAt(afterHand, 'hand').active === true && btnAt(afterHand, 'select').active === false,
    JSON.stringify(afterHand.buttons.map((b) => [b.id, b.active])))
  check('工具切换发出 design_action hand（phase:tool）', !!handMsg, JSON.stringify(sent.filter((m) => m.type === 'design_action').map((m) => m.payload.action)))

  // hand：页面必须"还给用户" —— 不 preventDefault、不选元素。
  await evalIn(pwc, `
    window.__haiPrevented = []
    if (!window.__haiClickProbe) {
      window.__haiClickProbe = true
      for (const t of ['mousedown', 'click']) {
        document.addEventListener(t, (e) => window.__haiPrevented.push({ t, prevented: e.defaultPrevented, target: e.target && e.target.tagName }), true)
      }
    }
    return true
  `)
  const h1 = await evalIn(pwc, `
    const h = document.querySelector('h1')
    if (!h) return null
    const b = h.getBoundingClientRect()
    return { x: b.left + b.width / 2, y: b.top + b.height / 2, tag: h.tagName, text: h.textContent.trim() }
  `)
  const before = await sentCount(pwc)
  await clickAt(pwc, h1.x, h1.y)
  const handClick = await evalIn(pwc, `return window.__haiPrevented || []`)
  const handSent = (await sentAll(pwc)).slice(before)
  console.log(`  · hand 点击 ${JSON.stringify(handClick)} 新消息=${JSON.stringify(handSent.map((m) => m.type))}`)
  check('hand 模式下点击不 preventDefault（页面能正常滚动/点链接）',
    handClick.length > 0 && handClick.every((e) => e.prevented === false), JSON.stringify(handClick))
  check('hand 模式下点击不选元素（没有 selection_changed）',
    !handSent.some((m) => m.type === 'selection_changed'), JSON.stringify(handSent.map((m) => m.type)))

  // 切回 select：同一处点击立刻恢复点选。
  const selBtn = btnAt(tb, 'select')
  await clickAt(pwc, selBtn.x + selBtn.width / 2, selBtn.y + selBtn.height / 2)
  const afterSelect = await snapNow()
  check('点选择 → 工具切回 select', afterSelect.tool === 'select', afterSelect.tool)
  await evalIn(pwc, `window.__haiPrevented = []; return true`)
  const beforeSel = await sentCount(pwc)
  await clickAt(pwc, h1.x, h1.y)
  const selClick = await evalIn(pwc, `return window.__haiPrevented || []`)
  const selSent = (await sentAll(pwc)).slice(beforeSel)
  check('select 模式恢复拦截（mousedown 被 preventDefault）',
    selClick.some((e) => e.t === 'mousedown' && e.prevented === true), JSON.stringify(selClick))
  check('select 模式点击真的选中了 <h1>',
    selSent.some((m) => m.type === 'selection_changed' && (m.payload.kind === 'element' || m.payload.kind === 'elements')),
    JSON.stringify(selSent.map((m) => [m.type, m.payload.kind])))
  const selSnap = await snapNow()
  check('胶囊跟着选区更新（tag#id）', /h1#hero/.test(selSnap.pill.text), selSnap.pill.text)
  // 面包屑的**字符串**探针保留（宿主/测试用它读层级），只是不再渲染 DOM。
  const crumbStr = await evalIn(pwc, `return {
    text: window.__HAI_INSPECTOR__.breadcrumb?.() || '',
    box: window.__HAI_INSPECTOR__.crumbBox?.() ?? null,
  }`)
  check('breadcrumb() 仍返回层级字符串（但不画 DOM）',
    /›/.test(crumbStr.text) && /h1/.test(crumbStr.text) && crumbStr.box === null,
    JSON.stringify(crumbStr))

  // 文本工具：点元素 → design_action text（phase:element），并且仍然选中。
  const textBtn = btnAt(selSnap, 'text')
  await clickAt(pwc, textBtn.x + textBtn.width / 2, textBtn.y + textBtn.height / 2)
  check('点文本 → 工具切成 text', (await snapNow()).tool === 'text')
  const pRect = await evalIn(pwc, `
    const p = document.querySelector('p')
    if (!p) return null
    const b = p.getBoundingClientRect()
    return { x: b.left + b.width / 2, y: b.top + b.height / 2 }
  `)
  const beforeText = await sentCount(pwc)
  await clickAt(pwc, pRect.x, pRect.y)
  const textSent = (await sentAll(pwc)).slice(beforeText)
  const textMsg = pickDesignAction(textSent, 'text', { phase: 'element' }).pop()
  console.log(`  · text 点击 ${JSON.stringify(textSent.map((m) => [m.type, m.payload.action, m.payload.selector]))}`)
  // selector 是 cssPath 生成的层级路径（种子里是 "body > main > p"），不是以 p 开头 ——
  // 断言要判"最后一段是 p"，同时把 phase 也钉住（phase:element 才表示"用文本工具点了元素"）。
  check('文本工具点元素发出 design_action text（phase:element + selector + tag）',
    !!textMsg && textMsg.payload.phase === 'element' &&
    /(^|[ >])p(:nth-of-type\(\d+\))?$/.test(textMsg.payload.selector || '') &&
    textMsg.payload.tag === 'p',
    JSON.stringify(textMsg && { phase: textMsg.payload.phase, s: textMsg.payload.selector, t: textMsg.payload.tag }))
  check('文本工具点元素仍然选中它（同一次点击也发 selection_changed）',
    textSent.some((m) => m.type === 'selection_changed'), JSON.stringify(textSent.map((m) => m.type)))
  check('design_action 带当前工具与选区计数',
    !!textMsg && textMsg.payload.tool === 'text' && textMsg.payload.count >= 1,
    JSON.stringify(textMsg && { t: textMsg.payload.tool, c: textMsg.payload.count }))

  // 文本工具在宿主侧会临时展开属性面板，改变原生视图高度；切回选择收起面板，
  // 等布局落定后再做右键菜单/「更多…」的坐标断言。
  await evalIn(pwc, `return window.__HAI_INSPECTOR__?.setTool?.('select') || ''`)
  await waitFor(() => hostDom(win)(`return document.querySelectorAll('.art-design-panel').length === 0`), {
    label: '切回选择后属性面板收起',
    timeout: 8000,
  })
  await sleep(300)
  pwc.focus()
  await installRecorder(pwc)

  // 状态胶囊 = 属性面板入口（状态回显 + 一键开面板）。
  const pillNow = (await snapNow()).pill
  const beforePill = await sentCount(pwc)
  await clickAt(pwc, pillNow.x + pillNow.width / 2, pillNow.y + pillNow.height / 2)
  const propsMsg = pickDesignAction((await sentAll(pwc)).slice(beforePill), 'properties').pop()
  check('点状态胶囊 → design_action properties', !!propsMsg && !!propsMsg.payload.selector,
    JSON.stringify(propsMsg && propsMsg.payload.selector))

  // setTool 是暴露给宿主/测试的唯一出口：直调也要生效（不产生假状态）。
  const viaHandle = await evalIn(pwc, `return window.__HAI_INSPECTOR__.setTool('hand')`)
  check('__HAI_INSPECTOR__.setTool 生效并回报工具名', viaHandle === 'hand' && (await snapNow()).tool === 'hand', String(viaHandle))
  await evalIn(pwc, `return window.__HAI_INSPECTOR__.setTool('select')`)
  await sleep(120)

  // ————————————————————— [7/7] 右键菜单 + 更多 —————————————————————
  console.log('\n[7/7] 右键菜单（黑曜石）与「更多…」')
  await clickAt(pwc, h1.x, h1.y, 'right')
  const menu = await waitFor(() => evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`), {
    label: '右键菜单',
    timeout: 5000,
  })
  await shotWC(pwc, '02-context-menu')
  console.log(`  · 菜单 ${JSON.stringify({ x: menu.x, y: menu.y, w: menu.width, h: menu.height, cls: menu.cls, tone: menu.tone })}`)
  console.log(`  · 菜单样式 ${JSON.stringify(menu.style)}`)
  check('右键弹出菜单（不是浏览器原生菜单）', !!menu && menu.items.length >= 7, JSON.stringify(menu.items.map((x) => x.label)))
  check('菜单只含元素级动作（引用/改文案/改颜色/改字号/父级/复制选择器/打开源码）',
    JSON.stringify(menu.items.map((x) => x.action)) === JSON.stringify([
      'reference', 'focus_text', 'focus_color', 'focus_font-size', 'parent', 'copy_selector', 'open_source',
    ]),
    JSON.stringify(menu.items.map((x) => x.action)))
  check('菜单里没有「退出设计模式」（退出只有页面 toolbar 一个出口）',
    !menu.items.some((x) => /退出设计/.test(x.label) || x.action === 'exit_design'),
    JSON.stringify(menu.items.map((x) => x.label)))
  check('菜单带黑曜石 class（hai-ctx-obsidian）', /hai-ctx-obsidian/.test(menu.cls), menu.cls)
  check(`菜单比工具条更实（明度阶梯）：底 ${TOKENS.menuBg} / 边 ${TOKENS.menuLine} / 正文 ${TOKENS.fg}`,
    sameColor(menu.style.background, TOKENS.menuBg) &&
    sameColor(menu.style.borderColor, TOKENS.menuLine) &&
    sameColor(menu.style.color, TOKENS.fg),
    JSON.stringify({ bg: menu.style.background, bd: menu.style.borderColor, fg: menu.style.color }))
  check('菜单不透明（比工具条的玻璃更实，保证文字可读）',
    (parseColor(menu.style.background) || {}).a > (parseColor(tb.style.background) || {}).a,
    JSON.stringify({ menu: menu.style.background, bar: tb.style.background }))
  check('菜单 tone 跟着页面主题（不是写死的深色）', menu.tone === tone, `${menu.tone} vs ${tone}`)
  check('菜单圆角 14px', menu.style.radius === '14px', menu.style.radius)
  check('菜单有分组分隔线（主操作 / 编辑 / 复制）', menu.separators === 2, String(menu.separators))
  // 截图验收踩过：「改字号」只传了 iconText（Aa），旧代码只在 o.icon 存在时建图标格，
  // 于是那一行整格是空的。这里逐行钉住"必须有图标"，并单独钉住文字图标。
  check('每一行都有图标（没有空格子）',
    menu.items.every((x) => x.icon === true && x.iconKind !== 'empty'),
    JSON.stringify(menu.items.map((x) => [x.action, x.iconKind])))
  check('「改字号」用文字图标 Aa（iconText 与 SVG 走同一个格子）',
    (menu.items.find((x) => x.action === 'focus_font-size') || {}).iconKind === 'text',
    JSON.stringify(menu.items.map((x) => [x.action, x.iconKind])))
  check('菜单项 = 图标 + 文案 + 快捷键（文案里能读到键位提示）',
    menu.items.some((x) => /⌘/.test(x.label)) && menu.items.some((x) => /引用到会话/.test(x.label)),
    JSON.stringify(menu.items.map((x) => x.label)))
  check('首项是「引用到会话」主操作且默认聚焦',
    menu.items[0].primary === true && /引用到会话/.test(menu.items[0].label) && /引用到会话/.test(menu.active || ''),
    JSON.stringify({ first: menu.items[0].label, active: menu.active }))
  check(`主操作强调色 = accent（${TOKENS.accent}）`,
    sameColor(menu.items[0].color, TOKENS.accent), JSON.stringify({ c: menu.items[0].color, want: TOKENS.accent }))

  // 键盘：↓ ↑ 在项之间移动。
  await sendKey(pwc, 'Down')
  const menu2 = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
  check('↓ 移到「改文案」', /改文案/.test(menu2?.active || ''), menu2 && menu2.active)
  await sendKey(pwc, 'Up')
  const menu3 = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
  check('↑ 回到首项', /引用到会话/.test(menu3?.active || ''), menu3 && menu3.active)

  // Enter 激活聚焦项：inspector 在菜单 keydown 里**显式**处理 Enter/Space（读 focusIndex
  // → 调该项 click()），不依赖原生按钮的默认动作 —— 真机上 sendInputEvent 的 Enter 不产生
  // 原生 click，靠默认动作的话这里会永远失败。
  // 走到「复制选择器」（安全动作：宿主只会写剪贴板 + toast，不改版本）。
  let guard = 0
  while (guard++ < 10) {
    const cur = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
    if (!cur) break
    if (/复制选择器/.test(cur.active || '')) break
    await sendKey(pwc, 'Down')
  }
  const focusedCopy = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.()?.active || ''`)
  check('键盘可达「复制选择器」', /复制选择器/.test(focusedCopy), focusedCopy)
  const beforeEnter = await sentCount(pwc)
  await sendKey(pwc, 'Return')
  const enterSent = (await sentAll(pwc)).slice(beforeEnter)
  const closed = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
  check('Enter 激活聚焦项（发 context_action copy_selector 并收菜单）',
    enterSent.some((m) => m.type === 'context_action' && m.payload.action === 'copy_selector') && !closed,
    JSON.stringify({ sent: enterSent.map((m) => [m.type, m.payload.action]), open: !!closed }))

  // Esc 关闭。
  await clickAt(pwc, h1.x, h1.y, 'right')
  await waitFor(() => evalIn(pwc, `return !!window.__HAI_INSPECTOR__?.menuSnapshot?.()`), { label: '再次右键菜单', timeout: 5000 })
  await sendKey(pwc, 'Escape')
  const afterEsc = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
  check('Esc 关闭菜单', !afterEsc, JSON.stringify(afterEsc && afterEsc.items.map((x) => x.label)))

  // 点外部关闭。
  await clickAt(pwc, h1.x, h1.y, 'right')
  await waitFor(() => evalIn(pwc, `return !!window.__HAI_INSPECTOR__?.menuSnapshot?.()`), { label: '第三次右键菜单', timeout: 5000 })
  await clickAt(pwc, 8, Math.round(vp.h / 2))
  const afterOutside = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`)
  check('点外部关闭菜单', !afterOutside)

  // 右下角右键：菜单必须夹在视口内。
  await clickAt(pwc, vp.cw - 24, vp.ch - 90, 'right')
  const corner = await waitFor(() => evalIn(pwc, `return window.__HAI_INSPECTOR__?.menuSnapshot?.() || null`), {
    label: '右下角右键菜单',
    timeout: 5000,
  })
  check('右下角右键时菜单夹在视口内',
    corner.x >= 0 && corner.y >= 0 && corner.x + corner.width <= vp.w + 1 && corner.y + corner.height <= vp.h + 1,
    JSON.stringify({ menu: [corner.x, corner.y, corner.width, corner.height], vp }))
  await sendKey(pwc, 'Escape')

  // —— 「更多…」——
  const tbNow = await snapNow()
  const moreBtn = btnAt(tbNow, 'more')
  await clickAt(pwc, moreBtn.x + moreBtn.width / 2, moreBtn.y + moreBtn.height / 2)
  const more = await waitFor(() => evalIn(pwc, `return window.__HAI_INSPECTOR__?.moreSnapshot?.() || null`), {
    label: '「更多…」菜单',
    timeout: 5000,
  })
  await shotWC(pwc, '03-more-menu')
  console.log(`  · 更多 ${JSON.stringify(more.items.map((x) => x.label))}`)
  check('「更多…」只放全局项（重新加载 / 清空选区）',
    JSON.stringify(more.items.map((x) => x.action)) === JSON.stringify(['reload', 'clear']),
    JSON.stringify(more.items.map((x) => x.action)))
  check('「更多…」不重复元素级动作、也没有退出设计',
    !more.items.some((x) => /copy_selector|source|exit/.test(x.action)),
    JSON.stringify(more.items.map((x) => x.action)))
  check('「更多…」每一行也有图标', more.items.every((x) => x.icon === true),
    JSON.stringify(more.items.map((x) => [x.action, x.icon])))
  check('「更多…」贴着工具条上方弹出（不出屏）', more.y + more.height <= tbNow.y + 1 && more.y >= 0,
    JSON.stringify({ more: [more.y, more.height], bar: tbNow.y }))

  const moreAt = (snap, action) => snap.items.find((x) => x.action === action)
  const clickMore = async (action) => {
    const s = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.moreSnapshot?.() || null`)
    if (!s) {
      const b = btnAt(await snapNow(), 'more')
      await clickAt(pwc, b.x + b.width / 2, b.y + b.height / 2)
      await waitFor(() => evalIn(pwc, `return !!window.__HAI_INSPECTOR__?.moreSnapshot?.()`), { label: '重开「更多…」', timeout: 5000 })
    }
    const cur = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.moreSnapshot?.() || null`)
    const it = moreAt(cur, action)
    if (!it) throw new Error(`「更多…」里没有 ${action}`)
    await clickAt(pwc, it.x + it.width / 2, it.y + it.height / 2)
  }

  // 「更多…」此刻已经开着（上面的菜单断言）。用键盘 Enter 激活首项「重新加载」。
  // 宿主接线后 reload 会真的重开当前版本：页面换文档，fetch 观察窗也随之重置，
  // 所以不能再用 __haiSent 判；判 performance.timeOrigin 变化 + 新工具条回来。
  const originBefore = await evalIn(pwc, `return performance.timeOrigin`)
  await sendKey(pwc, 'Enter')
  const reloadedBar = await waitFor(async () => {
    const t = await evalIn(pwc, `return performance.timeOrigin`)
    const s = await snapNow()
    return t !== originBefore && s && s.width > 200 ? s : null
  }, { label: '重新加载后的新文档', timeout: 15000 })
  check('更多 → 重新加载真的重开当前版本（timeOrigin 变化 + 工具条回来）', !!reloadedBar)
  check('点完收起「更多…」', !(await evalIn(pwc, `return window.__HAI_INSPECTOR__?.moreSnapshot?.() || null`)))
  await sleep(250)
  pwc.focus()
  await installRecorder(pwc)

  // —— 既有契约没被破坏 ——
  const legacy = await evalIn(pwc, `
    const i = window.__HAI_INSPECTOR__
    const self = i.selfTest ? i.selfTest() : null
    // 种子页面没有 :root 令牌：插一段再读（与 artifact_design_e2e.cjs 同一处置）。
    if (!document.getElementById('__e2e_toolbar_tokens')) {
      const st = document.createElement('style')
      st.id = '__e2e_toolbar_tokens'
      st.textContent = ':root{--color-brand:#ff0066}'
      document.head.appendChild(st)
    }
    const names = (i.designTokens ? i.designTokens() : []).map((t) => t.name)
    return {
      selectBySelector: typeof i.selectBySelector,
      selectBySelectors: typeof i.selectBySelectors,
      brand: names.includes('--color-brand'),
      selfTest: !!(self && self.ok === true && self.sameTask === true),
      menuSnapshot: typeof i.menuSnapshot,
    }
  `)
  console.log(`  · 既有句柄 ${JSON.stringify(legacy)}`)
  check('selectBySelector / selectBySelectors 仍在', legacy.selectBySelector === 'function' && legacy.selectBySelectors === 'function', JSON.stringify(legacy))
  check('designTokens 仍能读到页面定义的 --color-*', legacy.brand === true, JSON.stringify(legacy))
  check('selfTest 通过（同一 task 内读回令牌）', legacy.selfTest === true, JSON.stringify(legacy.selfTest))

  // ——————————— [8/8] Ask Agent 的页面内 composer ———————————
  //
  // 报障：点 Ask Agent 后输入框跑到宿主右栏**最上方**（BoardAsk dock），而工具条在页面最
  // 底部 —— 输入框和"要改的那块"隔了一整屏。现在 Ask 是页面内的浮层，贴在工具条上方，
  // 与评论 composer 同一套几何；这里钉住"在哪儿出现、说什么、发什么"。
  console.log('\n[8/8] Ask Agent 的页面内 composer')
  // 放到最后：这条会真的发出去一条 ask（宿主会去起一轮），前面那些几何/菜单断言不该
  // 被它带出来的 toast/总线状态干扰。
  await evalIn(pwc, `window.__HAI_INSPECTOR__.selectBySelector('h1')`)
  await sleep(180)
  const popNow = () => evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`)
  const askBarBtn = async () => {
    const b = btnAt(await snapNow(), 'ask-agent')
    if (!b) throw new Error('工具条上没有 Ask Agent 按钮')
    return b
  }
  const openAsk = async () => {
    const b = await askBarBtn()
    await clickAt(pwc, b.x + b.width / 2, b.y + b.height / 2)
    return waitFor(async () => {
      const p = await popNow()
      return p && p.kind === 'ask' ? p : null
    }, { label: '页面内 Ask composer', timeout: 5000 })
  }

  const askPop = await openAsk()
  const barNow = await snapNow()
  await shotWC(pwc, '04-ask-composer')
  console.log(`  · ask composer ${JSON.stringify({ x: askPop.x, y: askPop.y, w: askPop.width, h: askPop.height, head: askPop.head, ph: askPop.placeholder })}`)
  check('点 Ask Agent 打开的是页面内 .hai-ask 浮层（不是宿主顶栏）',
    askPop.kind === 'ask' && askPop.id === 'hai-design-ask', JSON.stringify({ k: askPop.kind, id: askPop.id }))
  check('浮层贴在工具条上方（底边不超过工具条顶边 - 7）',
    askPop.y + askPop.height <= barNow.y - 7,
    JSON.stringify({ bottom: askPop.y + askPop.height, barY: barNow.y }))
  check('浮层完整在视口内（不出屏、不在页面顶部）',
    askPop.x >= 0 && askPop.y >= 0 &&
    askPop.x + askPop.width <= barNow.clientWidth + 1 && askPop.y + askPop.height <= barNow.clientHeight + 1,
    JSON.stringify({ x: askPop.x, y: askPop.y, w: askPop.width, h: askPop.height, vp: [barNow.clientWidth, barNow.clientHeight] }))
  check('浮层不压状态胶囊', askPop.y + askPop.height <= barNow.pill.y + 1,
    JSON.stringify({ bottom: askPop.y + askPop.height, pillTop: barNow.pill.y }))
  check('有选区时 chip =「已选 N 个 · 标签/选择器」',
    /已选 1 个/.test(askPop.head) && /h1/.test(askPop.head), askPop.head)
  check('placeholder 说清这是给 Agent 的、怎么发',
    /Agent/.test(askPop.placeholder) && /⌘↵/.test(askPop.placeholder), askPop.placeholder)
  const sendEmpty = (askPop.buttons.find((b) => b.id === 'send') || {})
  check('空内容时发送键 disabled', sendEmpty.disabled === true, JSON.stringify(sendEmpty))

  // 打字 → 发送键变可用；⌘↵ 发送 → design_action ask（正文 + 选区身份 + phase）。
  const typed = 'make the title darker'
  const typedVia = await typeInto(pwc, typed, async () => {
    const p = await popNow()
    return !!p && p.value === typed
  })
  const askFilled = await popNow()
  check('输入后 Send 可用、正文进了 textarea',
    !!askFilled && (askFilled.buttons.find((b) => b.id === 'send') || {}).disabled === false && askFilled.value === typed,
    JSON.stringify({ via: typedVia, v: askFilled && askFilled.value }))
  const beforeAsk = await sentCount(pwc)
  await sendCmdEnter(pwc)
  const askSent = pickDesignAction((await sentAll(pwc)).slice(beforeAsk), 'ask', { phase: 'composer' })
  const askMsg = askSent.pop()
  console.log(`  · ask 上行 ${JSON.stringify(askMsg && { phase: askMsg.payload.phase, t: askMsg.payload.tag, c: askMsg.payload.count, v: askMsg.payload.version, s: askMsg.payload.selector })}`)
  check('⌘↵ 发送 → design_action ask（phase:composer + 正文）',
    !!askMsg && askMsg.payload.text === typed && askMsg.payload.phase === 'composer',
    JSON.stringify(askMsg && { text: askMsg.payload.text, phase: askMsg.payload.phase }))
  check('ask payload 带选区身份（selector/tag/count/dataSrc/artifactId/version）',
    !!askMsg && (askMsg.payload.selector === '#hero' || /(^|[ >])h1(:nth-of-type\(\d+\))?$/.test(askMsg.payload.selector || '')) &&
    askMsg.payload.tag === 'h1' && askMsg.payload.count >= 1 &&
    typeof askMsg.payload.dataSrc === 'string' &&
    !!askMsg.payload.artifactId && askMsg.payload.version > 0,
    JSON.stringify(askMsg && {
      s: askMsg.payload.selector, t: askMsg.payload.tag, c: askMsg.payload.count,
      d: askMsg.payload.dataSrc, a: askMsg.payload.artifactId, v: askMsg.payload.version,
    }))
  check('发送后浮层自己收起', (await popNow()) === null)

  // Esc 关闭 + 再点 Ask 收起（开关）+ 无选区时 chip =「未选中 · 整块页面」。
  await openAsk()
  await sendKey(pwc, 'Escape')
  check('Esc 关闭 Ask composer', (await popNow()) === null)
  await openAsk()
  const toggleBtn = await askBarBtn()
  await clickAt(pwc, toggleBtn.x + toggleBtn.width / 2, toggleBtn.y + toggleBtn.height / 2)
  check('再点一次 Ask Agent 收起（开关语义）', (await popNow()) === null)
  await evalIn(pwc, `window.__HAI_INSPECTOR__.clear()`)
  await sleep(160)
  const askAll = await openAsk()
  check('无选区时 chip =「未选中 · 整块页面」', /未选中/.test(askAll.head) && /整块页面/.test(askAll.head), askAll.head)
  await sendKey(pwc, 'Escape')
  check('无选区时也能正常关闭（不会卡住一张浮层）', (await popNow()) === null)

  console.log(`\n${fails.length ? '❌' : '✅'} 设计模式工具条 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 主进程入口：临时 HOME 必须在 require main 之前设好 ——
const dataDir = makeTemp('hai-design-toolbar-e2e-data-')
const ws = makeTemp('hai-design-toolbar-e2e-ws-')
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
    code = await run(await winPromise)
  } catch (e) {
    console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
    if (mainWin && !mainWin.isDestroyed()) {
      try {
        const dump = await mainWin.webContents.executeJavaScript(`({
          text: document.body.innerText.slice(0, 1200),
          toasts: [...document.querySelectorAll('.toast, [class*=toast]')].map((x) => (x.textContent || '').trim()).slice(0, 6),
          bridge: document.querySelector('[class*=bridge]')?.textContent || '',
        })`, true)
        console.error('\n[debug] ' + JSON.stringify(dump, null, 2))
      } catch (de) { console.error('[debug] dump failed: ' + de.message) }
    }
    code = e instanceof Precondition ? 2 : 1
  }
  // before-quit 里可能有脏文档确认框；e2e 明确结束，直接退出。
  setTimeout(() => {
    app.exit(code)
    setTimeout(() => process.exit(code), 800)
  }, 200)
})
