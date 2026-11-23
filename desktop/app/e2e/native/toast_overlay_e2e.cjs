#!/usr/bin/env electron
// toast_overlay_e2e.cjs —— 全局 Toast「在右栏打开时完整可见」的 Electron 原生 e2e（不用 Playwright）。
//
// 为什么要这条用例：toast 是 `.toast-view`（position: fixed，z-index 9999），但右栏里
// 显示产物预览的是一个 **原生 WebContentsView** —— 原生视图恒合成在宿主 DOM 之上，
// z-index 再高也盖不住它。右栏展开时默认占「除左栏外」的 64%，视口中线就落在右栏里，
// 于是居中的 toast 被预览画面切掉一截（用户截图里的现象）。这条用例用**真 Electron +
// 真原生视图**量几何，而不是只读 CSS。
//
// 覆盖：
//   1. 真应用 + 临时工作区 + 已发布产物 → 右栏产物标签 → 原生 WebContentsView；
//   2. 默认窗口（1440×900，右栏 64%）：右键标签 → 导出 → 真 toast；
//      断言 toast 挂在 body 上、完整在视口内、**与原生视图矩形不相交**（不相交 ⇒ 不可能
//      被原生视图盖住），并且左右两半都真的被画了出来（像素差，不是只改 CSS）；
//   3. 窄窗口（1000×820）再来一次：宽度被可用区域夹住时仍然完整可见；
//   4. 只读语义没被放松：LOCK 指向**活着的**别的 pid 时，画布模式 → READONLY 红色 toast
//      （样式保留），且真的没建出画布；导出在这种状态下**照样成功**（导出是读类）；
//   5. 陈旧 LOCK 端到端：LOCK 里是一个**已死**的 pid 时，「新建画布」必须成功
//      （旧行为是 READONLY → 红色 toast「另一个窗口正在写入产物库」），LOCK 被接管；
//   6. 2.5s 自动消失、点击立即关闭。
//
// 用法（先构建）：
//   cd desktop/app && npx vite build && npm run build:electron
//   cd ../.. && go build -o desktop/app/dist/hai-bridge ./desktop/bridge
//   cd desktop/app && HAI_E2E_SHOTS=/tmp/hai-toast-e2e npm run e2e:toast-overlay:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
const { app, webContents } = require('electron')
const { execFileSync, spawn } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用把 HOME 指到临时数据根（bridge 读写 <HOME>/.go-code）；但 `go` 不该跟着丢模块缓存。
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

function isPreviewUrl(wc) {
  try {
    return /^http:\/\/127\.0\.0\.1:/.test(wc.getURL())
  } catch {
    return false
  }
}

function findPreviewWC() {
  return webContents.getAllWebContents().filter((w) => !w.isDestroyed()).find(isPreviewUrl) || null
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

/**
 * 造一个**确定已经不存在**的 pid：起 `sleep 30` → kill → 等它退出，拿到的就是刚被
 * 回收的号。用它写 LOCK 才能精确复现用户现场（陈旧锁），而不是碰运气。
 */
function spawnAndKill() {
  return new Promise((resolve, reject) => {
    const child = spawn('sleep', ['30'])
    const pid = child.pid
    child.on('error', reject)
    child.on('exit', () => resolve(pid))
    child.kill('SIGKILL')
  })
}

/** 起一个**活着**的子进程当"另一个实例"（测试结束由调用方 kill）。 */
function spawnLive() {
  const child = spawn('sleep', ['30'])
  return { pid: child.pid, stop: () => { try { child.kill('SIGKILL') } catch { /* 已退出 */ } } }
}

// —— 几何 ——

const rectOfDom = (win, selector) =>
  hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height }
  `)

function intersects(a, b) {
  if (!a || !b) return false
  return a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom
}

/** 原生视图在窗口里的矩形（DIP，与 CSS px 同一坐标系）；读不到回 null。 */
function embedBounds(srcPath) {
  try {
    const { findEntryBySrcPath } = require(path.join(APP, 'dist-electron', 'embed.js'))
    const entry = findEntryBySrcPath(srcPath)
    if (!entry || !entry.view) return null
    const b = entry.view.getBounds()
    return { left: b.x, top: b.y, right: b.x + b.width, bottom: b.y + b.height, width: b.width, height: b.height }
  } catch (e) {
    console.log(`  · embed 诊断失败：${e.message}`)
    return null
  }
}

const cropBitmap = (img, rect) =>
  img.crop({
    x: Math.max(0, Math.round(rect.left)),
    y: Math.max(0, Math.round(rect.top)),
    width: Math.max(1, Math.round(rect.width)),
    height: Math.max(1, Math.round(rect.height)),
  }).toBitmap()

function diffPixels(a, b) {
  const n = Math.min(a.length, b.length)
  let changed = 0
  for (let i = 0; i < n; i += 4) {
    if (a[i] !== b[i] || a[i + 1] !== b[i + 1] || a[i + 2] !== b[i + 2]) changed++
  }
  return changed
}

/**
 * toast 区域内**真的被画出来**的像素数（触发前 vs 触发后的差异）。
 *
 * 为什么需要它：只比几何还不够"证明用户看得见"。原生视图是合成在窗口上的，若 toast
 * 恰好被它盖住，DOM 里 rect 一切正常、截图里却什么都没有 —— 这正是用户看到的症状。
 * capturePage() 截的是**合成后的窗口**（含原生视图），所以差异为 0 就是"没画出来"。
 * 左右两半分开算：旧实现里 toast 只有左半截露在原生视图外面，只看总数会漏掉。
 */
async function paintedHalves(win, before, rect) {
  const after = await win.webContents.capturePage()
  const half = { left: rect.left, top: rect.top, width: rect.width / 2, height: rect.height }
  const half2 = { left: rect.left + rect.width / 2, top: rect.top, width: rect.width / 2, height: rect.height }
  return {
    left: diffPixels(cropBitmap(before, half), cropBitmap(after, half)),
    right: diffPixels(cropBitmap(before, half2), cropBitmap(after, half2)),
  }
}

// —— 步骤 ——

async function openArtifactInRightPanel(win, seeded) {
  // 桥没就绪时点「新建会话」会被吞掉（按钮在、命令发不出去）—— 等状态栏说 running。
  await waitFor(() => hostDom(win)(`
    const el = document.querySelector('.sb-bridge')
    return !!el && /^Code/.test((el.textContent || '').trim())
  `), { label: 'bridge 就绪', timeout: 90000 })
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
  const opened = await hostDom(win)(`
    const b = [...document.querySelectorAll('button')].find((x) => /产物|Artifacts/.test(x.getAttribute('aria-label') || ''))
    if (!b) return false
    b.click(); return true
  `)
  check('点左栏「产物」', opened === true)
  await waitFor(() => hostDom(win)(`return document.querySelectorAll('.art-card[data-artifact-id]').length > 0`), {
    label: '产物卡片',
    timeout: 30000,
  })
  const id = await hostDom(win)(`
    const c = document.querySelector('.art-card[data-artifact-id]')
    const id = c.getAttribute('data-artifact-id')
    c.click(); return id
  `)
  check('点产物卡片', id === seeded.id, `期望 ${seeded.id}，实际 ${id}`)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.rtab.on')`), {
    label: '激活产物标签',
    timeout: 30000,
  })
  return await waitFor(findPreviewWC, { label: '产物预览 WebContentsView', timeout: 30000 })
}

/** 右键激活的产物标签，等菜单项出现（菜单是 portal 到 body 的 DOM 浮层）。 */
async function openTabMenu(win) {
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

async function clickTabMenuItem(win, selector, label) {
  await waitFor(() => hostDom(win)(`const b = document.querySelector(${JSON.stringify(selector)}); return !!b && !b.disabled`), {
    label,
    timeout: 15000,
  })
  await hostDom(win)(`document.querySelector(${JSON.stringify(selector)}).click(); return true`)
}

/** toast 出现后读它的几何与挂载点（等一帧，让定位 effect 跑完）。 */
async function toastState(win) {
  return hostDom(win)(`
    const el = document.querySelector('.toast-view')
    if (!el) return null
    const r = el.getBoundingClientRect()
    const cs = getComputedStyle(el)
    return {
      left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height,
      parent: el.parentElement ? (el.parentElement.tagName || '').toLowerCase() : '',
      parentIsBody: el.parentElement === document.body,
      zIndex: cs.zIndex,
      opacity: cs.opacity,
      error: el.classList.contains('error'),
      text: (el.textContent || '').trim(),
      dot: !!el.querySelector('.toast-dot'),
      dotError: !!el.querySelector('.toast-dot.error'),
      vw: window.innerWidth,
      vh: window.innerHeight,
    }
  `)
}

/** 等上一条 toast 彻底消失：连续触发两条时，旧元素还在就测不到"新出现"的像素差。 */
async function waitToastGone(win) {
  await waitFor(() => hostDom(win)(`return !document.querySelector('.toast-view')`), {
    label: '上一条 toast 消失', timeout: 8000, interval: 100,
  })
}

/**
 * 一条完整的"toast 完整可见"断言：挂载点 / 视口 / 与右栏和原生视图不相交 / 真的画出来。
 * 返回 toast 状态供后续交互断言使用。
 */
async function assertToastVisible(win, tag, { before, embedRect, rightRect }) {
  const placed = await waitFor(async () => {
    const st = await toastState(win)
    return st && st.width > 0 && st.opacity !== '0' ? st : null
  }, { label: `${tag} toast 出现`, timeout: 20000 })
  await sleep(320) // 定位 effect + 入场动画跑完
  const final = await toastState(win)
  await shot(win, tag)
  console.log(`  · toast ${JSON.stringify(final)}`)
  console.log(`  · 文案 ${final.text.slice(0, 90)}`)

  check(`${tag}：toast 挂在 document.body 上（portal，不受祖先 stacking context 影响）`,
    final.parentIsBody === true, `parent=${final.parent}`)
  check(`${tag}：toast 完整在视口内`,
    final.left >= 0 && final.right <= final.vw && final.top >= 0 && final.bottom <= final.vh,
    JSON.stringify({ l: final.left, r: final.right, vw: final.vw, t: final.top, b: final.bottom, vh: final.vh }))
  check(`${tag}：toast 与原生视图不相交（不会被右栏遮住）`, !intersects(final, embedRect),
    `toast=${JSON.stringify({ l: final.left, r: final.right, t: final.top, b: final.bottom })} embed=${JSON.stringify(embedRect)}`)
  check(`${tag}：toast 与右栏矩形不相交`, !intersects(final, rightRect),
    `toast.right=${final.right} right.left=${rightRect && rightRect.left}`)
  const painted = await paintedHalves(win, before, final)
  check(`${tag}：toast 左右两半都真的画出来了（像素差，不是只改 CSS）`,
    painted.left > 300 && painted.right > 300, JSON.stringify(painted))
  return { placed, final }
}

async function run(win) {
  console.log('\n[1/8] 种产物 + 启动真应用')
  const seeded = seedArtifact(ws)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 产物 ${seeded.id} v${seeded.version}`)
  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }

  console.log('\n[2/8] 注入项目树并重启渲染层')
  const projects = JSON.stringify({ paths: [ws], active: ws })
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(projects)}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })

  console.log('\n[3/8] 产物 → 右栏标签 → 原生 WebContentsView')
  const pwc = await openArtifactInRightPanel(win, seeded)
  console.log(`  · 预览 ${pwc.getURL()}`)
  await sleep(400)
  const srcPath = `artifact:${seeded.id}@v${seeded.version}`
  const vw0 = await hostDom(win)(`return { w: window.innerWidth, h: window.innerHeight }`)
  const right0 = await rectOfDom(win, '.right')
  const embed0 = embedBounds(srcPath)
  console.log(`  · 视口 ${vw0.w}×${vw0.h}`)
  console.log(`  · 右栏 ${JSON.stringify(right0)}`)
  console.log(`  · 原生视图 ${JSON.stringify(embed0)}`)
  check('右栏里有原生视图（不是 DOM 预览）', !!embed0 && embed0.width > 100, JSON.stringify(embed0))
  check('右栏已展开且占住视口中线附近（这就是遮挡的成因）',
    !!right0 && right0.width > 200 && right0.left < vw0.w, JSON.stringify(right0))

  console.log('\n[4/8] 默认窗口：右键标签 → 导出 → 成功 toast')
  const before0 = await win.webContents.capturePage()
  await openTabMenu(win)
  await clickTabMenuItem(win, '[data-ctx-export="html"]', '标签菜单「导出 HTML」')
  const first = await assertToastVisible(win, '01-default', { before: before0, embedRect: embed0, rightRect: right0 })
  check('成功 toast 不是 error 样式',
    first.final.error === false && first.final.dot === true && first.final.dotError === false,
    JSON.stringify({ error: first.final.error, dot: first.final.dot, dotError: first.final.dotError }))

  console.log('\n[5/8] 点击关闭 + 2.5s 自动消失')
  await hostDom(win)(`
    const el = document.querySelector('.toast-view')
    if (el) el.click()
    return true
  `)
  check('点击 toast 立即关闭',
    (await waitFor(() => hostDom(win)(`return !document.querySelector('.toast-view')`), {
      label: '点击后 toast 卸载', timeout: 4000,
    })) === true)
  const before1 = await win.webContents.capturePage()
  await openTabMenu(win)
  await clickTabMenuItem(win, '[data-ctx-export="html"]', '标签菜单「导出 HTML」（第二次）')
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.toast-view')`), { label: '第二次 toast', timeout: 20000 })
  const t0 = Date.now()
  const autoGone = await waitFor(() => hostDom(win)(`return !document.querySelector('.toast-view')`), {
    label: 'toast 自动消失', timeout: 8000, interval: 100,
  })
  const dt = Date.now() - t0
  check('toast 2.5s 左右自动消失', autoGone === true && dt > 1800 && dt < 4200, `${dt}ms`)
  void before1

  console.log('\n[6/8] 窄窗口（1000×820）：宽度被夹住时仍然完整可见')
  win.setSize(1000, 820)
  await sleep(800) // 布局 + ResizeObserver → embed:resize
  const vw1 = await hostDom(win)(`return { w: window.innerWidth, h: window.innerHeight }`)
  const right1 = await rectOfDom(win, '.right')
  const embed1 = embedBounds(srcPath)
  console.log(`  · 视口 ${vw1.w}×${vw1.h}`)
  console.log(`  · 右栏 ${JSON.stringify(right1)}`)
  console.log(`  · 原生视图 ${JSON.stringify(embed1)}`)

  // 这一轮用"另一个活着的实例持有写锁"下的**失败** toast：样式与遮挡一起验。
  const live = spawnLive()
  try {
    await waitToastGone(win)
    fs.mkdirSync(path.join(ws, '.artifacts'), { recursive: true })
    fs.writeFileSync(path.join(ws, '.artifacts', 'LOCK'), `${live.pid}\n`)
    console.log(`  · LOCK = ${live.pid}（活着的子进程，模拟另一个窗口）`)
    const before2 = await win.webContents.capturePage()
    await openTabMenu(win)
    await clickTabMenuItem(win, '[data-ctx-canvas]', '标签菜单「画布模式」')
    const second = await assertToastVisible(win, '02-narrow', { before: before2, embedRect: embed1, rightRect: right1 })
    check('02-narrow：错误 toast 是 error 样式（语义色没丢）',
      second.final.error === true && second.final.dotError === true,
      JSON.stringify({ error: second.final.error, dotError: second.final.dotError }))
    check('02-narrow：活着的其他实例仍然只读（写命令 READONLY）',
      /另一个窗口正在写入/.test(second.final.text), second.final.text)
    check('02-narrow：被挡住时不会假装建出了画布',
      (await hostDom(win)(`return !document.querySelector('[data-board="1"]')`)) === true)

    console.log('\n[7/8] 导出不受写锁阻塞（导出是读类）')
    await waitToastGone(win)
    const before3 = await win.webContents.capturePage()
    await openTabMenu(win)
    await clickTabMenuItem(win, '[data-ctx-export="html"]', '标签菜单「导出 HTML」（只读状态下）')
    const third = await assertToastVisible(win, '03-export-readonly', { before: before3, embedRect: embed1, rightRect: right1 })
    check('03-export-readonly：另一个实例持锁时导出仍然成功（不是 READONLY）',
      !/另一个窗口正在写入/.test(third.final.text) && /导出|Export/.test(third.final.text), third.final.text)
  } finally {
    live.stop()
  }

  console.log('\n[8/8] 陈旧 LOCK 端到端：死 pid 不挡「新建画布」')
  const deadPid = await spawnAndKill()
  fs.writeFileSync(path.join(ws, '.artifacts', 'LOCK'), `${deadPid}\n`)
  console.log(`  · LOCK = ${deadPid}（刚被回收的子进程 pid，确定已不存在）`)
  await hostDom(win)(`
    const b = [...document.querySelectorAll('button')].find((x) => /产物|Artifacts/.test(x.getAttribute('aria-label') || ''))
    if (b) b.click()
    return true
  `)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('[data-artifacts-new-canvas]')`), {
    label: '产物页「新建画布」', timeout: 20000,
  })
  // 上一条 toast（导出成功）必须彻底消失，否则下面读到的就是它的文案而不是本次结果。
  await waitToastGone(win)
  await hostDom(win)(`document.querySelector('[data-artifacts-new-canvas]').click(); return true`)
  const afterCreate = await waitFor(async () => {
    const st = await hostDom(win)(`
      const t = document.querySelector('.toast-view')
      return {
        toast: t ? (t.textContent || '').trim() : '',
        error: t ? t.classList.contains('error') : false,
        board: !!document.querySelector('[data-board="1"]'),
      }
    `)
    return st.board || st.toast ? st : null
  }, { label: '新建画布结果', timeout: 30000 })
  console.log(`  · 结果 ${JSON.stringify(afterCreate)}`)
  check('陈旧 LOCK 不挡新建画布（没有 READONLY 错误 toast）',
    !/另一个窗口正在写入|another window/i.test(afterCreate.toast), afterCreate.toast)
  check('陈旧 LOCK 被接管后画布真的建出来了', afterCreate.board === true, JSON.stringify(afterCreate))
  const lockAfter = fs.readFileSync(path.join(ws, '.artifacts', 'LOCK'), 'utf8').trim()
  check('LOCK 已被改写成当前 bridge 的 pid（接管生效）',
    /^\d+$/.test(lockAfter) && lockAfter !== String(deadPid), lockAfter)
  await shot(win, '04-board-after-stale-lock')

  console.log(`\n${fails.length ? '❌' : '✅'} Toast overlay e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

const dataDir = makeTemp('hai-toast-e2e-data-')
const ws = makeTemp('hai-toast-e2e-ws-')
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
          text: (document.body.innerText || '').slice(0, 1200),
          toast: document.querySelector('.toast-view')?.textContent || '',
          tabs: [...document.querySelectorAll('.rtab')].map((x) => x.textContent.trim().slice(0, 30)),
        })`)
        console.error('[debug]', JSON.stringify(dump, null, 2))
      } catch { /* ignore */ }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
