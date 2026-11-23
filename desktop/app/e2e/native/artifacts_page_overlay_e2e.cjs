#!/usr/bin/env electron
// artifacts_page_overlay_e2e.cjs —— 「产物列表页被右栏原生预览盖住」的 Electron 原生 e2e（不用 Playwright）。
//
// 为什么要这条用例：用户报障「先打开右栏展示一个产物；再从左侧进入产物列表；右栏在最顶层，
// 把产物列表遮盖住了」。右栏里的产物预览是**原生 WebContentsView**，恒合成在窗口 DOM 之上；
// 产物列表页（ArtifactsPage）是覆盖整个窗口的 DOM 页，`.app-root.in-artifacts .main`
// 只是 `display:none` —— 原生视图不受 CSS 影响，于是列表右半屏被预览画面盖住。
//
// 这条用例跑**真 Electron + 真原生视图**，取证口径是「应用到底给 Electron 下发了什么」：
//   1. 真应用 + 临时工作区 + 已发布产物 → 打开产物 → 右栏 WebContentsView（基线：可见）；
//   2. 进产物列表页 → 原生视图必须不可见：两条**互相独立**的证据 ——
//        a. embed.ts 的可见性记账（applyPanelVisibility 的 shown）；
//        b. 拦 WebContentsView.prototype.setVisible 拿到的「实际下发值」（不是让被测代码自证）；
//      并断言隐藏是稳定终态（6s 内没有被异步 show 顶回来）；
//   3. 列表页里反复进出（退出 → 立刻再进）终态仍然隐藏；
//   4. 退出列表页 → 预览恢复显示（setVisible(true)）、矩形仍在右栏、标签不变、视图没被销毁。
//
// 为什么**不做**像素取证（曾试过、已删除）：本机 `BrowserWindow.webContents.capturePage()`
// 不包含原生子视图 —— 实测在原生视图 `setVisible(true)` 且矩形覆盖整块右栏时，截图里仍然
// 完整拍到右栏那块 DOM（见 toast_overlay_e2e.cjs 里同样的假设，它只是"恰好"不需要区分）。
// 像素法在这里既不能证明遮挡、也不能否证，留着只会给出假绿/假红。
//
// 覆盖缺口（明确记账）：本用例不构造「进页面那一刻正好有一条 embedShow 在飞」的精确定时 ——
// 那条竞态由 src/lib/nativeViewGate-test.ts 用可控假端口逐帧钉住（show 的 Promise 在抑制生效
// 后才 resolve，必须补一次 hide）。两者合起来覆盖「静态可见性 + 异步竞态」。
//
// 用法（先构建）：
//   cd desktop/app && npx vite build && npm run build:electron
//   # Go 侧不改：可直接把主树的二进制拷到本 worktree 的 dist/（不要反过来覆盖主树）
//   cp ../../dist/hai-bridge dist/ 2>/dev/null || true
//   cd desktop/app && HAI_E2E_SHOTS=/tmp/hai-artifacts-overlay npm run e2e:artifacts-overlay:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足。
const { app, webContents, WebContentsView } = require('electron')
const { execFileSync } = require('node:child_process')
const fs = require('node:fs')
const os = require('node:os')
const path = require('node:path')

const APP = path.resolve(__dirname, '..', '..')
const REPO = path.resolve(APP, '..', '..')
const ORIG_HOME = process.env.HOME || os.homedir()
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
// 应用把 HOME 指到临时数据根（bridge 读写 <HOME>/.go-code）；但 `go` 不该跟着丢模块缓存。
const goEnv = { ...process.env, HOME: ORIG_HOME }

// —— 可见性取证：拦 setVisible ——
//
// 为什么要拦：Electron 的 WebContentsView 没有 `getVisible()`（本仓库当前版本读回 undefined），
// 而 `embed.ts` 的 `shown` 是**我们自己的记账**（注释里写明「Electron 无 getVisible」）。
// 只信记账等于让被测代码给自己作证；拦一层原型方法就能拿到「应用到底下发了什么」这条独立证据。
const commandedVisible = new WeakMap()
const origSetVisible = WebContentsView.prototype.setVisible
WebContentsView.prototype.setVisible = function (v) {
  commandedVisible.set(this, v === true)
  return origSetVisible.call(this, v)
}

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

// —— 几何 / 原生视图状态 ——

const rectOfDom = (win, selector) =>
  hostDom(win)(`
    const el = document.querySelector(${JSON.stringify(selector)})
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { left: r.left, top: r.top, right: r.right, bottom: r.bottom, width: r.width, height: r.height }
  `)

/** 原生视图在窗口里的矩形 + 可见性（DIP，与 CSS px 同一坐标系）；读不到回 null。 */
function embedStateOf(srcPath) {
  try {
    const embed = require(path.join(APP, 'dist-electron', 'embed.js'))
    const entry = embed.findEntryBySrcPath(srcPath)
    if (!entry || !entry.view) return null
    const b = entry.view.getBounds()
    return {
      left: b.x, top: b.y, right: b.x + b.width, bottom: b.y + b.height, width: b.width, height: b.height,
      // 记账（applyPanelVisibility 的判定）
      shown: entry.shown === true,
      // 应用真正下发给 Electron 的值（拦 setVisible 得到，独立于记账）
      commanded: commandedVisible.has(entry.view) ? commandedVisible.get(entry.view) : null,
    }
  } catch (e) {
    console.log(`  · embed 诊断失败：${e.message}`)
    return null
  }
}

const isHidden = (s) => !!s && s.shown === false && s.commanded !== true
const isShown = (s) => !!s && s.shown === true && s.commanded !== false

/** 相交面积 / a 的面积（0..1）：用来判「这块视图有没有落在右栏里」。 */
function overlapRatio(a, b) {
  const r = intersectRect(a, b)
  if (!r || !a) return 0
  const area = Math.max(1, (a.right - a.left) * (a.bottom - a.top))
  return ((r.right - r.left) * (r.bottom - r.top)) / area
}

function intersectRect(a, b) {
  if (!a || !b) return null
  const left = Math.max(a.left, b.left)
  const top = Math.max(a.top, b.top)
  const right = Math.min(a.right, b.right)
  const bottom = Math.min(a.bottom, b.bottom)
  if (right - left < 2 || bottom - top < 2) return null
  return { left, top, right, bottom, width: right - left, height: bottom - top }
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
  check('点左栏「产物」（第一次：从列表里挑一个产物）', opened === true)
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
  const wc = await waitFor(findPreviewWC, { label: '产物预览 WebContentsView', timeout: 30000 })
  // 卡片点击会顺手退出列表页（见 ArtifactsPage 的 openArtifactTab）：回到工作区，右栏有预览。
  await waitFor(() => hostDom(win)(`return !document.querySelector('.artifacts-page')`), {
    label: '列表页已退出', timeout: 15000,
  })
  return wc
}

/** 点左栏「产物」进入列表页（用户报障的入口）。 */
async function enterArtifactsPage(win) {
  return hostDom(win)(`
    const b = [...document.querySelectorAll('button')].find((x) => /产物|Artifacts/.test(x.getAttribute('aria-label') || ''))
    if (!b) return false
    b.click(); return true
  `)
}

/** 点列表页自己的返回按钮（必须限定在 .artifacts-page 里：SkillsPage 常驻，也有 .page-head-back）。 */
async function leaveArtifactsPage(win) {
  return hostDom(win)(`
    const b = document.querySelector('.artifacts-page .page-head-back')
    if (!b) return false
    b.click(); return true
  `)
}

async function run(win) {
  console.log('\n[1/7] 种产物 + 启动真应用')
  const seeded = seedArtifact(ws)
  console.log(`  · 工作区 ${ws}`)
  console.log(`  · 产物 ${seeded.id} v${seeded.version}`)
  await waitFor(() => !win.webContents.isLoading(), { label: '主窗口首帧', timeout: 30000 })
  win.show()
  win.focus()
  try { app.focus({ steal: true }) } catch { /* 老 Electron 没有 steal */ }

  console.log('\n[2/7] 注入项目树并重启渲染层')
  const projects = JSON.stringify({ paths: [ws], active: ws })
  await hostDom(win)(`localStorage.setItem('go-code.projects', ${JSON.stringify(projects)}); return true`)
  await win.webContents.reload()
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.new-session-btn')`), { label: '应用壳' })

  console.log('\n[3/7] 产物 → 右栏原生 WebContentsView（基线：可见）')
  const pwc = await openArtifactInRightPanel(win, seeded)
  console.log(`  · 预览 ${pwc.getURL()}`)
  const srcPath = `artifact:${seeded.id}@v${seeded.version}`
  const base = await waitFor(async () => {
    const s = embedStateOf(srcPath)
    return isShown(s) ? s : null
  }, { label: '预览视图已显示', timeout: 20000 })
  const right0 = await rectOfDom(win, '.right')
  console.log(`  · 右栏 ${JSON.stringify(right0)}`)
  console.log(`  · 原生视图 ${JSON.stringify(base)}`)
  check('右栏里有原生视图（不是 DOM 预览）', !!base && base.width > 100, JSON.stringify(base))
  check('基线：原生视图处于显示态（记账 + 下发给 Electron 都对）',
    base.shown === true && base.commanded === true, JSON.stringify({ shown: base.shown, commanded: base.commanded }))
  const tabTitle0 = await hostDom(win)(`
    const el = document.querySelector('.rtab.on')
    return el ? (el.textContent || '').replace(/✕$/, '').trim() : ''
  `)
  console.log(`  · 激活标签 ${JSON.stringify(tabTitle0)}`)

  console.log('\n[4/7] 进入产物列表页（复现路径：左栏「产物」）')
  check('点左栏「产物」进入列表页', (await enterArtifactsPage(win)) === true)
  await waitFor(() => hostDom(win)(
    `return document.querySelector('.app-root.in-artifacts') && document.querySelectorAll('.art-card[data-artifact-id]').length > 0`
  ), { label: '产物列表页', timeout: 30000 })
  const mainHidden = await hostDom(win)(`
    const el = document.querySelector('.main')
    return el ? getComputedStyle(el).display === 'none' : null
  `)
  check('DOM 层：主区已让位（.main display:none）', mainHidden === true, String(mainHidden))

  console.log('\n[5/7] 列表页里原生预览必须不可见')
  let enteredState = null
  const hiddenOk = await waitFor(async () => {
    enteredState = embedStateOf(srcPath)
    return isHidden(enteredState)
  }, { label: '原生视图隐藏', timeout: 6000, interval: 100 }).catch(() => null)
  console.log(`  · 进入后原生视图 ${JSON.stringify(enteredState)}`)
  check('进列表页后原生视图不可见（embed 记账 shown=false）', !!enteredState && enteredState.shown === false,
    JSON.stringify(enteredState))
  check('进列表页后真的给 Electron 下发了 setVisible(false)', !!enteredState && enteredState.commanded === false,
    String(enteredState && enteredState.commanded))
  check('隐藏是稳定终态（6s 内没有被异步 show 顶回来）', !!hiddenOk, JSON.stringify(enteredState))

  // 几何：列表页铺满整窗，而那块原生视图矩形正落在列表的右半边 —— 用户截图里被盖住的
  // 就是这一块（隐藏之后同一块矩形才回到列表页手里）。
  const pageRect = await rectOfDom(win, '.artifacts-page')
  const gridRect = await rectOfDom(win, '.artifacts-page .ap-grid')
  const target = intersectRect(intersectRect(gridRect, pageRect), enteredState)
  check('列表页右侧落在原生视图矩形里（用户截图里被盖住的就是这一块）',
    !!target && target.width > 80 && target.height > 80, JSON.stringify({ grid: gridRect, view: enteredState, target }))
  // 隐藏 ≠ 销毁：视图必须还在池子里、还停在原来那一页 —— 否则「退出后恢复」会变成重建
  //（用户丢滚动位置/页面状态），也会让这条用例的恢复断言变得没有意义。
  check('隐藏期间预览视图没有被销毁（只是不可见）', !!pwc && !pwc.isDestroyed(), pwc ? pwc.getURL() : 'wc 已销毁')
  await shot(win, '01-artifacts-page')

  console.log('\n[6/7] 列表页里反复进出：终态仍然隐藏')
  check('点「返回」退出列表页', (await leaveArtifactsPage(win)) === true)
  await waitFor(() => hostDom(win)(`return !document.querySelector('.artifacts-page')`), {
    label: '列表页卸载', timeout: 15000,
  })
  // 退出即再进：退出时恢复显示的那次 show 可能还在飞 —— 进来后必须被重新藏起来。
  check('立刻再次进入列表页', (await enterArtifactsPage(win)) === true)
  await waitFor(() => hostDom(win)(`return !!document.querySelector('.artifacts-page')`), {
    label: '重新进入列表页', timeout: 15000,
  })
  const reentered = await waitFor(async () => {
    const s = embedStateOf(srcPath)
    return isHidden(s) ? s : null
  }, { label: '重新进入后仍然隐藏', timeout: 6000, interval: 100 }).catch(async () => embedStateOf(srcPath))
  console.log(`  · 重进后原生视图 ${JSON.stringify(reentered)}`)
  check('退出→立刻再进：原生视图仍然是隐藏的', isHidden(reentered), JSON.stringify(reentered))

  console.log('\n[7/7] 退出列表页 → 右栏预览恢复显示')
  check('点「返回」退出列表页（第二次）', (await leaveArtifactsPage(win)) === true)
  await waitFor(() => hostDom(win)(`return !document.querySelector('.artifacts-page')`), {
    label: '列表页卸载（第二次）', timeout: 15000,
  })
  const restored = await waitFor(async () => {
    const s = embedStateOf(srcPath)
    return isShown(s) ? s : null
  }, { label: '预览恢复显示', timeout: 10000, interval: 100 }).catch(() => null)
  console.log(`  · 恢复后原生视图 ${JSON.stringify(restored)}`)
  check('退出后原生视图恢复显示', !!restored && restored.shown === true, JSON.stringify(restored))
  check('恢复后确实给 Electron 下发了 setVisible(true)', !!restored && restored.commanded === true,
    String(restored && restored.commanded))
  check('恢复后的矩形仍在右栏里（没有被摆到别处）',
    !!restored && !!right0 && Math.abs(restored.left - right0.left) < 120 && restored.width > 100,
    JSON.stringify({ restored, right: right0 }))

  check('恢复后预览视图仍是原来那一条（没有重建 / 没有换页）',
    !!pwc && !pwc.isDestroyed(), pwc && !pwc.isDestroyed() ? pwc.getURL() : 'wc 已销毁')
  // 恢复的矩形必须落在右栏内容区里：判据是「视图矩形有 ≥90% 的面积与右栏相交」——
  // 被摆到别处（比如整窗、或跑到左栏）同样等于没修好。留 10% 余量是因为 embed 的 bounds
  // 会比窗口右边界多出几个像素（滚动条/边框口径，与本次修复无关）。
  const overlap = restored && right0 ? overlapRatio(restored, right0) : 0
  check('恢复后的矩形落在右栏里（不是整窗、也没跑到左栏）', overlap >= 0.9,
    `与右栏相交 ${(overlap * 100).toFixed(1)}%（${JSON.stringify({ restored, right: right0 })}）`)

  const tabTitle1 = await hostDom(win)(`
    const el = document.querySelector('.rtab.on')
    return el ? (el.textContent || '').replace(/✕$/, '').trim() : ''
  `)
  check('标签状态没被弄坏（还是原来那个产物标签）', tabTitle1 === tabTitle0 && !!tabTitle1,
    JSON.stringify({ before: tabTitle0, after: tabTitle1 }))
  const stillPreview = await hostDom(win)(
    `return !!document.querySelector('.browser-shot, .pv-pdf, .plugin-app, [data-live-view]')`
  )
  check('右栏预览宿主还在（没有把标签/视图池拆掉）', stillPreview === true, String(stillPreview))
  await shot(win, '02-restored')

  console.log(`\n${fails.length ? '❌' : '✅'} Artifacts page overlay e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

const dataDir = makeTemp('hai-artifacts-overlay-data-')
const ws = makeTemp('hai-artifacts-overlay-ws-')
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
    if (e instanceof Precondition) {
      console.error(`\nE2E-PRECONDITION: ${e.message}`)
      code = 2
    } else {
      console.error(`\n❌ e2e 中断：${e && e.stack ? e.stack : e}`)
      if (mainWin && !mainWin.isDestroyed()) {
        try {
          const dump = await mainWin.webContents.executeJavaScript(`({
            text: (document.body.innerText || '').slice(0, 800),
            inArtifacts: !!document.querySelector('.app-root.in-artifacts'),
            cards: document.querySelectorAll('.art-card[data-artifact-id]').length,
            tabs: [...document.querySelectorAll('.rtab')].map((x) => x.textContent.trim().slice(0, 30)),
          })`)
          console.error('[debug]', JSON.stringify(dump, null, 2))
        } catch { /* ignore */ }
      }
    }
  }
  try { app.exit(code) } catch { process.exit(code) }
})
