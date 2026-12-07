#!/usr/bin/env node
// 宣传片界面采集：从应用源码真跑（vite dev server + 内置 mock 事件流），
// 产出 ① 关键状态的 DOM 快照（lift）② 核对用截图 ③ 时间线数据。
// 影片里的界面用 ①+真实 CSS 重建，②只用来核对。
//
// 用法：cd promo && node capture.mjs        （环境变量见 DEFAULT 区）
//   PASS=A|B   A = 无右栏；B = 右栏拉宽到 RIGHT 比例（默认 0.5）
//   DSF=1|2    截图倍率（核对用；lift 与倍率无关）
//   STEP=50    假时钟步长（ms）   EVERY=4  每几步截一帧
//   MAXMS      假时钟总上限       DWELL    提问/审批面板停留多久再作答
//   SHOTS=0    不截图             LIFT=0   不写 DOM 快照
//   OUTLINE=1  只跑到首页并打印 DOM 轮廓（探查用）
import { createRequire } from 'node:module'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..', 'desktop', 'app')
const require = createRequire(path.join(APP, 'package.json'))
const { chromium } = require('playwright')

const env = process.env
const PASS = env.PASS || 'A'
const RIGHT = Number(env.RIGHT ?? (PASS === 'B' ? 0.5 : 0))
const DSF = Number(env.DSF || 1)
const STEP = Number(env.STEP || 50)
const EVERY = Number(env.EVERY || 4)
const MAXMS = Number(env.MAXMS || 40000)
const DWELL = Number(env.DWELL || 1500)
const SETTLE = Number(env.SETTLE || 90)
const TEXT = env.TEXT || '修复登录接口返回 401'
const URL_ = env.URL || 'http://localhost:5173/'
const OUT = path.resolve(env.OUT || path.join(__dirname, 'cap', PASS))
const DO_SHOTS = env.SHOTS !== '0'
const DO_LIFT = env.LIFT !== '0'
const OUTLINE = env.OUTLINE === '1'

fs.mkdirSync(path.join(OUT, 'frames'), { recursive: true })
fs.mkdirSync(path.join(OUT, 'lift'), { recursive: true })

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
const log = (...a) => console.log(`[${PASS}]`, ...a)
const pad = (n, w = 3) => String(n).padStart(w, '0')

const browser = await chromium.launch({
  headless: true,
  args: ['--force-color-profile=srgb', '--font-render-hinting=none', '--disable-lcd-text'],
})
const ctx = await browser.newContext({
  viewport: { width: 1440, height: 900 },
  deviceScaleFactor: DSF,
  locale: 'zh-CN',
  timezoneId: 'Asia/Shanghai',
  colorScheme: 'dark',
})
const page = await ctx.newPage()
const pageErrors = []
page.on('pageerror', (e) => pageErrors.push('pageerror: ' + e.message))
page.on('console', (m) => { if (m.type() === 'error') pageErrors.push('console: ' + m.text().slice(0, 160)) })

// 假时钟：install 之后时钟是**跟着真实时间走的**（Playwright 的实现），必须立刻 pauseAt，
// 否则每次 runFor 之间真实流逝的时间也会推进脚本 → 两次采集的节奏对不上。
const T0 = new Date('2026-12-04T09:30:00+08:00')
await page.clock.install({ time: T0 })
await page.clock.pauseAt(new Date(T0.getTime() + 50))
await page.goto(URL_, { waitUntil: 'load' })

// —— CSS 覆盖率：自己走 CDP（Playwright 自带的那套在导航竞态下会丢掉 vite 注入的内联样式表）——
const cdp = await ctx.newCDPSession(page)
const sheets = new Map() // styleSheetId → { url, text }
cdp.on('CSS.styleSheetAdded', (ev) => {
  const h = ev.header
  cdp.send('CSS.getStyleSheetText', { styleSheetId: h.styleSheetId })
    .then(({ text }) => sheets.set(h.styleSheetId, { url: h.sourceURL || '(inline)', isInline: !!h.isInline, startLine: h.startLine, text }))
    .catch(() => {})
})
await cdp.send('DOM.enable')
await cdp.send('CSS.enable')
await cdp.send('CSS.startRuleUsageTracking')

// —— 假时钟下 rAF 不自己走：所有等待都靠推进时钟 ——
let FT = 0 // 假时钟累计（ms）
const tick = async (ms) => { await page.clock.runFor(ms); FT += ms; await sleep(14) }
const q = (sel) => page.evaluate((s) => !!document.querySelector(s), sel)
const rectOf = (sel) => page.evaluate((s) => {
  const el = document.querySelector(s)
  if (!el) return null
  const r = el.getBoundingClientRect()
  return { x: +r.x.toFixed(2), y: +r.y.toFixed(2), w: +r.width.toFixed(2), h: +r.height.toFixed(2) }
}, sel)
const clickSel = (sel) => page.evaluate((s) => {
  const el = document.querySelector(s)
  if (!el) return false
  el.click()
  return true
}, sel)
const clickText = (sel, text) => page.evaluate(([s, t]) => {
  const el = [...document.querySelectorAll(s)].find((e) => e.textContent.trim() === t) || [...document.querySelectorAll(s)].find((e) => e.textContent.includes(t))
  if (!el) return false
  el.click()
  return true
}, [sel, text])
async function waitSel(sel, maxMs = 15000) {
  for (let t = 0; t < maxMs; t += STEP) {
    if (await q(sel)) return true
    await tick(STEP)
  }
  return false
}

async function shot(name, clip) {
  if (!DO_SHOTS) return
  await sleep(SETTLE) // CSS 过渡走真实时间：等它落定
  await page.screenshot({ path: path.join(OUT, 'frames', name + '.jpg'), type: 'jpeg', quality: 90, ...(clip ? { clip } : {}) })
}

// —— DOM 快照：整窗拆成 根 / 左栏 / 中栏 / 右栏 / 状态栏 ——
const liftFn = () => {
  const root = document.querySelector('.app-root')
  const rect = (el) => {
    const r = el.getBoundingClientRect()
    return { x: +r.x.toFixed(2), y: +r.y.toFixed(2), w: +r.width.toFixed(2), h: +r.height.toFixed(2) }
  }
  const pick = (el) => (el ? { cls: el.className, style: el.getAttribute('style') || '', rect: rect(el), html: el.innerHTML } : null)
  const main = root.querySelector(':scope > main.main')
  const group = main ? main.querySelector(':scope > .main-group') : null
  const kids = group ? [...group.children] : []
  const handles = kids.filter((k) => k.classList.contains('resize-handle'))
  const panels = kids.filter((k) => !k.classList.contains('resize-handle'))
  const status = root.querySelector('.statusbar')
  return {
    win: { w: innerWidth, h: innerHeight },
    html: {
      theme: document.documentElement.getAttribute('data-theme'),
      skin: document.documentElement.getAttribute('data-skin'),
      bodyCls: document.body.className,
      bodyStyle: document.body.getAttribute('style') || '',
    },
    root: { cls: root.className, style: root.getAttribute('style') || '', rect: rect(root) },
    main: main ? { cls: main.className, style: main.getAttribute('style') || '', rect: rect(main) } : null,
    group: group ? { cls: group.className, style: group.getAttribute('style') || '', rect: rect(group) } : null,
    handles: handles.map((h) => ({ cls: h.className, style: h.getAttribute('style') || '', rect: rect(h) })),
    panels: panels.map(pick),
    status: pick(status),
    // 叙事区滚动位置（影片里不能用 scrollTop，要换成 translateY）
    scroll: (() => {
      const n = document.querySelector('.narrative')
      return n ? { top: n.scrollTop, h: n.scrollHeight, client: n.clientHeight } : null
    })(),
  }
}
const lifts = {}
async function lift(name) {
  if (!DO_LIFT) return
  const data = await page.evaluate(liftFn)
  data.FT = FT
  lifts[name] = data
  fs.writeFileSync(path.join(OUT, 'lift', name + '.json'), JSON.stringify(data))
  log('lift', name, 'panels', data.panels.length, 'bytes', data.panels.reduce((n, p) => n + (p ? p.html.length : 0), 0) + (data.status ? data.status.html.length : 0))
}

if (OUTLINE) {
  await waitSel('.boot', 3000)
  await tick(1800)
  await waitSel('.app-root main.main .composer', 8000)
  await tick(600)
  const outline = await page.evaluate(() => {
    const out = []
    const walk = (el, d) => {
      if (d > 5) return
      const r = el.getBoundingClientRect()
      if (r.width < 1 || r.height < 1) return
      const cs = getComputedStyle(el)
      out.push('  '.repeat(d) + el.tagName.toLowerCase() + (typeof el.className === 'string' && el.className ? '.' + el.className.trim().split(/\s+/).join('.') : '')
        + ` [${Math.round(r.x)},${Math.round(r.y)} ${Math.round(r.width)}x${Math.round(r.height)}] pos=${cs.position} disp=${cs.display}`
        + (el.getAttribute('style') ? ' style="' + el.getAttribute('style').slice(0, 90) + '"' : ''))
      for (const c of el.children) walk(c, d + 1)
    }
    walk(document.querySelector('.app-root'), 0)
    const sheets = [...document.styleSheets].map((s) => {
      let n = 0; let hasSkin = false
      try { for (const r of s.cssRules) { n++; if (r.cssText && r.cssText.includes('data-skin')) hasSkin = true } } catch { /* 跨源 */ }
      return { href: s.href || '(inline)', rules: n, hasSkin, owner: s.ownerNode?.getAttribute?.('data-vite-dev-id') || '' }
    })
    const cs = getComputedStyle(document.body)
    return { outline: out, sheets, body: { bg: cs.backgroundColor, color: cs.color, font: cs.fontFamily }, htmlTheme: document.documentElement.getAttribute('data-theme') }
  })
  console.log(outline.outline.join('\n'))
  console.log(JSON.stringify(outline.sheets))
  console.log(JSON.stringify(outline.body), outline.htmlTheme)
  await shot('outline')
  await browser.close()
  process.exit(0)
}

// —— 启动：开屏 → 主界面 ——
if (!(await waitSel('.boot', 3000))) throw new Error('没有开屏：dev server 没起来？')
await tick(1700)
if (!(await waitSel('.app-root main.main .composer', 8000))) throw new Error('主界面没出来')
await tick(800)

// 观察器：记录每个 DOM 变化发生在假时钟的哪一刻（写 ui-data.json，影片按它排节奏）
await page.evaluate(() => {
  const root = document.querySelector('.app-root')
  const t0 = performance.now()
  const M = (window.__mut = [])
  const pathOf = (n) => {
    const p = []
    let e = n
    while (e && e !== root && p.length < 9) {
      const i = e.parentNode ? [...e.parentNode.children].indexOf(e) : 0
      const cls = typeof e.className === 'string' && e.className ? '.' + e.className.trim().split(/\s+/).slice(0, 3).join('.') : ''
      p.unshift((e.tagName || '#text').toLowerCase() + cls + ':' + i)
      e = e.parentNode
    }
    return p.join('>')
  }
  new MutationObserver((recs) => {
    const t = Math.round(performance.now() - t0)
    for (const r of recs) {
      if (r.type === 'childList') {
        for (const n of r.addedNodes) if (n.nodeType === 1) M.push([t, 'add', pathOf(n), (n.textContent || '').length])
      } else if (r.type === 'characterData') {
        M.push([t, 'txt', pathOf(r.target), (r.target.textContent || '').length])
      } else if (r.type === 'attributes') {
        M.push([t, 'attr', pathOf(r.target), r.attributeName])
      }
    }
  }).observe(root, { subtree: true, childList: true, characterData: true, attributes: true })
})
const t0 = await page.evaluate(() => performance.now()) // 观察器起点（假时钟 performance.now）
let runAt = 0

// 权限模式：用户确认（审批面板才会出现）。走 store 的真实动作。
await page.evaluate(() => window.__store.getState().switchMode('hitl'))
await tick(300)
await lift('home')
await shot('00-home')

// —— 输入：真键盘逐字敲 ——
const ta = await rectOf('.composer textarea')
await page.mouse.click(ta.x + 120, ta.y + ta.h / 2)
await tick(150)
const pad2 = 26
const clip = { x: Math.max(0, Math.floor(ta.x - pad2)), y: Math.max(0, Math.floor(ta.y - pad2)), width: Math.ceil(ta.w + pad2 * 2), height: Math.ceil(ta.h + pad2 * 2) }
await shot('01-type-00', clip)
for (let i = 0; i < TEXT.length; i++) {
  await page.keyboard.type(TEXT[i])
  await tick(60)
  if (i % 3 === 2 || i === TEXT.length - 1) await shot('01-type-' + pad(i + 1, 2), clip)
}
await lift('typed')
await shot('02-typed')

await page.keyboard.press('Enter')
runAt = FT
await tick(50)
await page.evaluate(() => window.__store.getState().switchMode('hitl')) // 会话已建：把模式落到这个会话上
await tick(150)

// —— 右栏（B 通道）：运行开始后展开并拖到 RIGHT ——
async function openRight() {
  await page.evaluate(() => window.__store.getState().setRightExpanded(true))
  await tick(400)
  const handles = page.locator('.resize-handle')
  const n = await handles.count()
  const box = await handles.nth(n - 1).boundingBox()
  if (!box) throw new Error('没找到右栏分隔条')
  const y = box.y + box.height / 2
  await page.mouse.move(box.x + box.width / 2, y)
  await page.mouse.down()
  await page.mouse.move(1440 * (1 - RIGHT), y, { steps: 30 })
  await page.mouse.up()
  await tick(400)
}
if (RIGHT > 0) { await openRight(); await shot('03-right-open') }

await lift('sent')
await shot('04-sent')

// —— 推进脚本：按步长走假时钟；遇到提问面板 / 审批卡就按真实 UI 点下去 ——
let step = 0
const st = { askAt: 0, askDone: false, apprAt: 0, apprDone: false, apprClickAt: 0, subDone: false, endAt: 0 }
const traceSamples = []
const sampleTrace = async (T) => {
  if (RIGHT <= 0) return
  const rows = await page.evaluate(() => [...document.querySelectorAll('.wf-row')].map((r) => {
    const lane = r.querySelector('.wf-lane')
    const bar = r.querySelector('.wf-lane .bar')
    const lr = lane ? lane.getBoundingClientRect() : null
    const br = bar ? bar.getBoundingClientRect() : null
    return {
      cls: r.className,
      name: r.querySelector('.lbl') ? r.querySelector('.lbl').textContent : '',
      dur: r.querySelector('.dur') ? r.querySelector('.dur').textContent : '',
      title: r.getAttribute('title') || '',
      x: lr && br ? +(br.x - lr.x).toFixed(1) : null,
      w: br ? +br.width.toFixed(1) : null,
      lw: lr ? +lr.width.toFixed(1) : null,
    }
  }))
  traceSamples.push({ T, rows })
}
const running = () => q('.send-btn.is-stop')
// 按「运行开始后的假时钟」触发（分支里会额外推进时钟，所以不能按步数算）
const fired = new Set()
const when = (T, ms) => { if (T >= ms && !fired.has(ms)) { fired.add(ms); return true } return false }
let nextRp = 1000
const once = async (name, shotName) => { await lift(name); if (shotName) await shot(shotName) }
const rpLifts = {}
const liftPanel = async (name) => {
  if (RIGHT <= 0 || !DO_LIFT) return
  const d = await page.evaluate(() => {
    const el = document.querySelector('.right')
    if (!el) return null
    const r = el.getBoundingClientRect()
    return { cls: el.className, rect: { x: +r.x.toFixed(2), y: +r.y.toFixed(2), w: +r.width.toFixed(2), h: +r.height.toFixed(2) }, html: el.innerHTML }
  })
  if (!d) return
  d.FT = FT
  rpLifts[name] = d
  fs.writeFileSync(path.join(OUT, 'lift', name + '.json'), JSON.stringify(d))
}

while (FT - runAt < MAXMS) {
  await tick(STEP); step++
  const T = FT - runAt
  await sampleTrace(T)

  if (when(T, 1000)) await once('t1000')
  if (when(T, 2100)) await once('t2100')
  if (when(T, 3400)) await once('mid', '05-mid')
  if (when(T, 14000)) await once('late')

  if (!st.askDone && await q('.dock.ask-scope')) {
    if (!st.askAt) { st.askAt = T; await tick(300); await once('ask-docked', '10-ask-docked') }
    else if (T - st.askAt >= DWELL) {
      st.askDone = true
      await clickSel('.dock.ask-scope .ask-opt')
      await tick(400); await once('ask-q1-sel', '11-ask-q1-sel')
      await clickText('.dock.ask-scope .ask-btn', '下一问')
      await tick(400); await once('ask-q2', '12-ask-q2')
      await clickSel('.dock.ask-scope .ask-opt')
      await tick(400); await once('ask-q2-sel', '13-ask-q2-sel')
      await clickSel('.dock.ask-scope .ask-btn.go')
      await tick(100); await shot('14-ask-submitted')
    }
  }
  if (st.askDone && !st.apprDone && await q('.dock.appr-dock')) {
    if (!st.apprAt) { st.apprAt = T; await tick(300); await once('appr-docked', '20-appr-docked') }
    else if (T - st.apprAt >= DWELL) {
      st.apprDone = true
      st.apprClickAt = FT
      await clickSel('.dock.appr-dock .btn.primary')
      await tick(100); await shot('21-appr-approved')
    }
  }
  if (st.apprDone && !st.subDone) {
    const since = FT - st.apprClickAt
    if (!st.spawned && since >= 1100) { st.spawned = true; await once('spawned') }
    if (since >= 2300) { st.subDone = true; await once('subagents', '30-subagents') }
  }

  if (RIGHT > 0 && T >= nextRp) { await liftPanel('rp-' + pad(Math.round(nextRp / 1000), 2)); nextRp += 1000 }

  if (step % EVERY === 0) await shot('run-' + pad(step / EVERY, 3))

  if (st.apprDone && !(await running())) {
    st.endAt = T
    await tick(800)
    await once('final', '40-final')
    break
  }
}
if (RIGHT > 0) {
  await clickSel('.tr-pick')
  await tick(400); await shot('41-trace-pop')
  const picked = await page.evaluate(() => {
    const rows = [...document.querySelectorAll('.tr-pop .tr-row')]
    const el = rows.find((r) => /处理用户输入/.test(r.textContent))
    if (!el) return false
    el.click()
    return true
  })
  log('picked first trace:', picked)
  await tick(600); await liftPanel('rp-trace1'); await lift('trace1'); await shot('42-trace1')
  const sel = await page.evaluate(() => {
    const rows = [...document.querySelectorAll('.wf-row')].filter((r) => r.querySelector('.lbl') && r.querySelector('.lbl').textContent.trim() === 'llm')
    const el = rows[rows.length - 1]
    if (!el) return false
    el.click()
    return true
  })
  log('selected last llm span:', sel)
  await tick(600); await liftPanel('rp-sheet'); await lift('sheet'); await shot('43-sheet')
}
log('run ended at', st.endAt || 'NOT ENDED', 'ms after Enter; ask@', st.askAt, 'appr@', st.apprAt, 'approve click@', st.apprClickAt - runAt)

// —— CSS：只留真正命中的规则（Chromium 覆盖率）——
const { ruleUsage } = await cdp.send('CSS.stopRuleUsageTracking')
const usedBy = new Map()
for (const u of ruleUsage) {
  if (!usedBy.has(u.styleSheetId)) usedBy.set(u.styleSheetId, [])
  usedBy.get(u.styleSheetId).push([u.startOffset, u.endOffset])
}
const cssUsed = [...sheets.entries()].map(([id, sh]) => {
  const ranges = (usedBy.get(id) || []).sort((a, b) => a[0] - b[0])
  const used = ranges.map(([a, b]) => sh.text.slice(a, b)).join('\n')
  return { url: sh.url, isInline: sh.isInline, startLine: sh.startLine, total: sh.text.length, ranges, used }
})
fs.writeFileSync(path.join(OUT, 'lift', 'css-used.json'), JSON.stringify(cssUsed))
const mut = await page.evaluate(() => window.__mut)
const meta = {
  pass: PASS, right: RIGHT, dsf: DSF, step: STEP, text: TEXT, url: URL_,
  marks: st, endAt: st.endAt, t0, runAt,
  pageErrors: pageErrors.slice(0, 40),
  lifts: Object.fromEntries(Object.entries(lifts).map(([k, v]) => [k, { FT: v.FT, sinceRun: v.FT - runAt, rects: { root: v.root.rect, panels: v.panels.map((p) => (p ? p.rect : null)), status: v.status ? v.status.rect : null }, scroll: v.scroll }])),
}
meta.rpLifts = Object.fromEntries(Object.entries(rpLifts).map(([k, v]) => [k, { FT: v.FT, sinceRun: v.FT - runAt, rect: v.rect }]))
fs.writeFileSync(path.join(OUT, 'lift', 'ui-data.json'), JSON.stringify({ meta, mut, traceSamples }))
log('frames', fs.readdirSync(path.join(OUT, 'frames')).length, 'lifts', Object.keys(lifts).length, 'mut', mut.length, 'trace', traceSamples.length, 'errors', pageErrors.length)
if (pageErrors.length) log('page errors:\n  ' + pageErrors.slice(0, 8).join('\n  '))
await browser.close()
