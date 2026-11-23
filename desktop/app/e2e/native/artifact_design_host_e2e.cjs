#!/usr/bin/env electron
// artifact_design_host_e2e.cjs —— Artifacts Design 的**宿主侧**收口 e2e（Electron 原生，不用 Playwright）。
//
// 与两条兄弟脚本的分工（别重复，也别越界）：
//   · artifact_design_toolbar_e2e.cjs —— 只测**页面内**工具条本身（按钮/尺寸/色板/键盘），
//     断言的是"页面真的发出了 design_action"；
//   · artifact_design_e2e.cjs        —— 测设计模式改稿的**落盘闭环**（改文案/改色/批量/撤销）；
//   · 本脚本                          —— 测**宿主**怎么接这些 design_action：页面只发意图，
//     宿主要不要画 chrome、面板什么时候出现、Ask/评论走哪条链路、退出由谁执行。
//
// 产品口径（2026-11 收口，改这里之前先读）：
//   · Design Mode **没有宿主 dock**：类型/版本/画板/lint/退出设计全在页面内的悬浮工具条上，
//     宿主默认一个像素的 Design chrome 都不画（`.design-dock` / `[data-design-dock]` 已删除）。
//   · 属性面板是**临时**的：只有用户选了「文本」工具（design_action text）或右键菜单点了
//     「改文案/改颜色/改字号」（context_action）才出现，≤320px，切回选择/手抓/评论/Ask 即收起。
//   · Comment / Ask Agent 是主路径：Ask = 打开输入条；Comment = 打开输入条 + 自动提交一条
//     带评论正文与选区身份的请求（与手打 Ask 同一条 submit 管线）。
//
// 覆盖：
//   1. 真应用 / 真 Go 桥 / 真 WebContentsView 打开 HTML 产物并进设计模式；
//   2. 宿主默认零 Design chrome（没有 dock、没有属性面板）；
//   3. 文本工具 → 面板出现（≤340px）、textarea 真的拿到焦点；切回选择 → 面板消失；
//   4. Ask Agent → 宿主 `.wb-ask` 输入条出现；
//   5. Comment → 真打字 → 发送 → Ask 输入条出现并自动提交（busy 或消息已入会话）；
//   6. 工具条「退出设计」→ design_action exit → 宿主 toggleArtifactDesign 真正退出。
//
// 用法：cd desktop/app && npm run e2e:artifact-design-host:native
// 退出码：0 通过 / 1 断言失败 / 2 前置不满足（缺 dist / 桥起不来 / 种子失败）。
const { app, webContents } = require('electron')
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

// 视觉验收：HAI_E2E_SHOTS=<dir> 时把宿主窗口/预览页截下来。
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

const makeTemp = (prefix) => fs.mkdtempSync(path.join(os.tmpdir(), prefix))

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

// —— 预览 WebContents 的查找 ——（与 toolbar e2e 同一套判据）
function isPreviewUrl(wc) {
  try {
    return /^http:\/\/127\.0\.0\.1:/.test(wc.getURL())
  } catch (e) {
    return false
  }
}

function findPreviewWC() {
  return webContents.getAllWebContents().filter((w) => !w.isDestroyed()).find(isPreviewUrl) || null
}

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
      return null
    }
  }, { label: `预览页就绪（${artifactId} ≥ v${minVersion}，design 已接管）`, timeout: 30000 })
}

// —— 真鼠标 / 真打字 ——（sendInputEvent 的坐标是视图 DIP，乘 zoomFactor 才对齐 CSS px）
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

/** 真打字：char → insertText → keyDown 三条通道，probe 判整段一致（不是"非空"）。 */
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
  const pwc = await previewReady(seeded.id, seeded.version)
  console.log(`  · 预览 ${pwc.getURL()} zoom=${pwc.getZoomFactor()}`)
  const snapNow = () => evalIn(pwc, `return window.__HAI_INSPECTOR__?.toolbarSnapshot?.() || null`)
  const btnAt = (snap, id) => (snap?.buttons ?? []).find((b) => b.id === id)

  // ————————————————————— [5/7] 宿主默认零 chrome —————————————————————
  console.log('\n[5/7] 宿主默认零 Design chrome（没有 dock，也没有属性面板）')
  const tb = await waitFor(snapNow, { label: '页面内工具条', timeout: 15000 })
  check('页面内悬浮工具条在（Design Mode 的唯一 chrome）', !!tb && tb.width > 200, JSON.stringify(tb && { w: tb.width, h: tb.height }))
  const chrome0 = await hostDom(win)(`
    return {
      dock: document.querySelectorAll('[data-design-dock], .design-dock, .design-dock-bar').length,
      panel: document.querySelectorAll('.art-design-panel').length,
      designText: /Design 模式/.test(document.body.innerText) ? 1 : 0,
    }
  `)
  check('宿主没有常驻 Design dock 状态条', chrome0.dock === 0, JSON.stringify(chrome0))
  check('宿主默认不渲染属性面板', chrome0.panel === 0, JSON.stringify(chrome0))
  await shot(win, '01-no-host-chrome')

  // 文本工具 = 面板的唯一自动入口。走页面自己的 setTool（与点工具条按钮同一条路：
  // setTool → sendDesignAction('text', {phase:'tool'})），再用 selectBySelector 点中 h1。
  const toText = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.setTool?.('text') || ''`)
  check('切到文本工具', toText === 'text', String(toText))
  const picked = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.selectBySelector?.('h1') || false`)
  check('文本工具点中 <h1>', picked === true)
  const panel = await waitFor(async () => {
    const r = await hostDom(win)(`
      const el = document.querySelector('.art-design-panel')
      if (!el) return null
      const ta = el.querySelector('textarea')
      return {
        tag: el.querySelector('.adp-tag')?.textContent?.trim() || '',
        text: ta ? ta.value : null,
        focused: !!ta && document.activeElement === ta,
        height: Math.round(el.getBoundingClientRect().height),
      }
    `)
    return r && r.tag.startsWith('h1') && r.focused ? r : null
  }, { label: '属性面板（指向 h1 且聚焦文案框）', timeout: 15000 })
  console.log(`  · 面板 ${JSON.stringify(panel)}`)
  check('文本工具让面板出现', panel.tag.startsWith('h1'), panel.tag)
  check('面板是临时紧凑面板（≤340px，不是半屏）', panel.height > 80 && panel.height <= 340, String(panel.height))
  check('面板出现即聚焦文案框（text 工具的唯一目的）', panel.focused === true, JSON.stringify({ focused: panel.focused }))
  await shot(win, '02-text-panel')

  // 切回选择工具 = 离开"改文案"这件事 → 面板收起（宿主 state，不是 CSS 藏）。
  const toSelect = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.setTool?.('select') || ''`)
  check('切回选择工具', toSelect === 'select', String(toSelect))
  const panelGone = await waitFor(async () => {
    const n = await hostDom(win)(`return document.querySelectorAll('.art-design-panel').length`)
    return n === 0 ? true : null
  }, { label: '切回选择后属性面板消失', timeout: 8000 })
  check('切回选择工具 → 属性面板消失（不是靠 CSS 藏）', panelGone === true)

  // ————————————————————— [6/7] Ask / Comment —————————————————————
  //
  // 两条链路**故意不同**（改之前先读这一段）：
  //   · Comment：页面内 composer → design_action comment → 宿主打开顶部 Ask 输入条并自动
  //     提交（历史行为，输入条同时是"这条评论在跑"的可见回执）；
  //   · Ask    ：页面内 composer → design_action ask(phase:composer) → 宿主**隐藏提交**
  //     （写草稿 → 常驻挂载的 BoardAsk 消费 → 与手打 Ask 同一条 submitInstruction），
  //     顶部 BoardAsk 一个像素都不出现 —— 用户报障正是"输入框跑到页面最上方"。
  console.log('\n[6/7] 评论 / Ask Agent：页面内 composer → 隐藏提交')

  const commentBtn = btnAt(await snapNow(), 'comment')
  check('页面工具条有评论按钮且可用', !!commentBtn && commentBtn.disabled === false, JSON.stringify(commentBtn))
  await clickAt(pwc, commentBtn.x + commentBtn.width / 2, commentBtn.y + commentBtn.height / 2)
  const composer = await waitFor(() => evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`), {
    label: '评论 composer', timeout: 5000,
  })
  check('点评论 → 页面内 composer（kind=comment，不是 Ask 那张）',
    composer.kind === 'comment' && composer.id === 'hai-design-comment', JSON.stringify({ k: composer.kind, id: composer.id }))
  await clickAt(pwc, composer.textarea.x + 24, composer.textarea.y + composer.textarea.height / 2)
  const draft = '把这个标题改短一点'
  const typed = await typeInto(pwc, draft, async () => {
    const snap = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`)
    return !!(snap && snap.value === draft)
  })
  check('评论正文真的打进 composer', typed !== 'none', typed)
  const sendBtn = (await evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`)).buttons.find((b) => b.id === 'send')
  const before = Date.now()
  await clickAt(pwc, sendBtn.x + sendBtn.width / 2, sendBtn.y + sendBtn.height / 2)

  // 「请求真的发出去了」的三条判据（没有真模型时任何一条成立即可）：
  //   ① Ask 输入条自己出现（comment 的宿主侧第一动作）；
  //   ② 输入条进入 busy（agentBusy 置位，模型在跑）；
  //   ③ 会话里多了一条带这段评论的 user 消息（请求已入队，即使模型没配也会留痕）。
  const commentLanded = await waitFor(async () => {
    const r = await hostDom(win)(`
      const el = document.querySelector('.wb-ask[data-board-ask-panel="1"]')
      const busy = !!el && !!el.querySelector('.wb-ask-busy')
      const users = [...document.querySelectorAll('.msg.user .rt-body')].map((x) => x.textContent || '')
      const hit = users.some((t) => t.includes(${JSON.stringify('把这个标题改短一点')}))
      const asks = [...document.querySelectorAll('.msg.user')].length
      return { open: !!el, busy, hit, asks }
    `)
    return (r.open && (r.busy || r.hit)) ? { ...r, ms: Date.now() - before } : null
  }, { label: '评论自动提交（Ask 打开 + busy/消息入会话）', timeout: 20000 })
  console.log(`  · 评论落点 ${JSON.stringify(commentLanded)}`)
  check('点评论 → 宿主 Ask 输入条出现并自动提交', commentLanded.open === true)
  check('评论请求真的发出去了（busy 或会话里已有这条消息）', commentLanded.busy || commentLanded.hit,
    JSON.stringify({ busy: commentLanded.busy, hit: commentLanded.hit }))
  check('自动提交带着评论正文（不是空请求）', commentLanded.hit === true || commentLanded.busy === true,
    JSON.stringify(commentLanded))
  await shot(win, '04-comment-submitted')

  // 收起顶部输入条（评论的可见回执用完了）：Ask 那一段要证明的是"它**不**会出现。
  await hostDom(win)(`document.querySelector('[data-board-ask-close]')?.click(); return true`)
  await waitFor(() => hostDom(win)(`return !document.querySelector('.wb-ask')`), { label: 'Ask 输入条收起', timeout: 8000 })
  // 收起会改变原生视图高度，页面里的 fixed 工具条随视口重新排版：等一帧再取坐标。
  await sleep(350)
  pwc.focus()

  // —— Ask Agent：页面内 composer → 隐藏提交（顶部 BoardAsk 不出现）——
  const askBtn = btnAt(await snapNow(), 'ask-agent')
  check('页面工具条有 Ask Agent', !!askBtn, JSON.stringify((await snapNow())?.buttons?.map((b) => b.id)))
  await clickAt(pwc, askBtn.x + askBtn.width / 2, askBtn.y + askBtn.height / 2)
  const askComposer = await waitFor(() => evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`), {
    label: '页面内 Ask composer', timeout: 8000,
  })
  check('点 Ask Agent → 页面内 .hai-ask 浮层（不再是宿主顶栏）',
    askComposer.kind === 'ask' && askComposer.id === 'hai-design-ask', JSON.stringify({ k: askComposer.kind, id: askComposer.id }))
  const askBar = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.toolbarSnapshot?.() || null`)
  check('浮层贴在页面底部工具条上方（不是页面顶部）',
    askComposer.y + askComposer.height <= askBar.y - 7 && askComposer.y > 0,
    JSON.stringify({ bottom: askComposer.y + askComposer.height, barY: askBar.y }))
  const panelOnOpen = await hostDom(win)(`return document.querySelectorAll('[data-board-ask-panel]').length`)
  check('只是打开页面内 composer，宿主顶部没有弹出 BoardAsk', panelOnOpen === 0, String(panelOnOpen))
  await shot(win, '03-ask-composer')

  const askText = '把标题改成深色'
  await clickAt(pwc, askComposer.textarea.x + 24, askComposer.textarea.y + askComposer.textarea.height / 2)
  const askTyped = await typeInto(pwc, askText, async () => {
    const snap = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`)
    return !!(snap && snap.value === askText)
  })
  check('Ask 正文真的打进页面内 composer', askTyped !== 'none', askTyped)
  const askSend = (await evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`)).buttons.find((b) => b.id === 'send')
  const askBefore = Date.now()
  await clickAt(pwc, askSend.x + askSend.width / 2, askSend.y + askSend.height / 2)

  // 隐藏提交的判据：请求真的进了会话（user 消息里有这段正文），而顶部 BoardAsk 始终没出现。
  const askLanded = await waitFor(async () => {
    const r = await hostDom(win)(`
      const panel = document.querySelectorAll('[data-board-ask-panel]').length
      const users = [...document.querySelectorAll('.msg.user .rt-body')].map((x) => x.textContent || '')
      const hit = users.some((t) => t.includes(${JSON.stringify('把标题改成深色')}))
      return { panel, hit }
    `)
    return r.hit ? { ...r, ms: Date.now() - askBefore } : null
  }, { label: '页面内 Ask 隐藏提交（请求入会话）', timeout: 45000 })
  check('发送后宿主顶部**仍然**没有 BoardAsk 顶栏（不把输入框拉到页面最上方）',
    askLanded.panel === 0, JSON.stringify(askLanded))
  check(' Ask 请求真的发出去了（会话里已有这条正文）', askLanded.hit === true,
    JSON.stringify({ hit: askLanded.hit, ms: askLanded.ms }))
  const askComposerAfter = await evalIn(pwc, `return window.__HAI_INSPECTOR__?.popoverSnapshot?.() || null`)
  check('发送后页面内 composer 自己收起', askComposerAfter === null)
  await shot(win, '05-ask-hidden-submit')

  // ————————————————————— [7/7] 退出设计 —————————————————————
  console.log('\n[7/7] 工具条「退出设计」→ design_action exit → 宿主退出')
  const exitBtn = btnAt(await snapNow(), 'exit')
  check('页面工具条有退出设计', !!exitBtn, JSON.stringify((await snapNow())?.buttons?.map((b) => b.id)))
  await clickAt(pwc, exitBtn.x + exitBtn.width / 2, exitBtn.y + exitBtn.height / 2)
  const exited = await waitFor(async () => {
    const hostChrome = await hostDom(win)(`
      return {
        panel: document.querySelectorAll('.art-design-panel').length,
        dock: document.querySelectorAll('[data-design-dock], .design-dock').length,
      }
    `)
    if (hostChrome.panel !== 0 || hostChrome.dock !== 0) return null
    let pageOff = true
    const wc = findPreviewWC()
    if (wc) {
      try {
        pageOff = (await evalIn(wc, `return window.__HAI_INSPECTOR__?.isDesign?.() === false`)) === true
      } catch { /* 视图正在换：下一轮再看 */ return null }
    }
    return pageOff ? { hostChrome } : null
  }, { label: '退出设计（页面 design 关掉 + 宿主无 chrome）', timeout: 15000 })
  check('工具条退出设计 → 页面 design 关掉、宿主没有残留 chrome', !!exited)
  await shot(win, '05-exited')

  console.log(`\n${fails.length ? '❌' : '✅'} 产物 Design 宿主侧 e2e：${fails.length ? `${fails.length} 项失败` : '全部通过'}`)
  if (fails.length) console.log(fails.map((f) => `  · ${f}`).join('\n'))
  return fails.length ? 1 : 0
}

// —— 主进程入口：临时 HOME 必须在 require main 之前设好 ——
const dataDir = makeTemp('hai-design-host-e2e-data-')
const ws = makeTemp('hai-design-host-e2e-ws-')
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
          text: document.body.innerText.slice(0, 1800),
          toasts: [...document.querySelectorAll('.toast, [class*=toast]')].map((x) => (x.textContent || '').trim()).slice(0, 6),
          ask: document.querySelector('.wb-ask')?.textContent?.slice(0, 200) || '',
        })`, true)
        console.error('\n[debug] ' + JSON.stringify(dump, null, 2))
      } catch (de) { console.error('[debug] dump failed: ' + de.message) }
    }
    code = e instanceof Precondition ? 2 : 1
  }
  setTimeout(() => {
    app.exit(code)
    setTimeout(() => process.exit(code), 800)
  }, 200)
})
