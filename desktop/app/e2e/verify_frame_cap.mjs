#!/usr/bin/env node
// live iframe 上限 + 离屏卸载 + 高度占位（R2/R3，2026-12 · 20-perf §3）
//
// 起因（20-perf §2.2 P1/P3）：```html 围栏的实时预览是**真浏览上下文**
// （`sandbox="allow-scripts"`，opaque origin ⇒ OOPIF，独立渲染进程）。它不在
// `roughSize` 的账上（那本账只量数据），也没有数量上限：一个会话几十个 widget 时
// 全部常驻内存，长会话持续涨；`content-visibility: auto` 只跳过布局与绘制，iframe
// 仍然活着、仍然跟着进程一起老去。
//
// 本脚本锁住的行为（每条都对应一个「实现错了会静默退化」的点）：
//   ① 10 个 html 块 → 初始 live frame ≤ LIVE_FRAME_CAP（常量从源码读，别在两处写 6）
//   ② 屏内（与视口相交）的块**永远**是 live —— 上限只能动离屏的
//   ③ 被卸载的块都在视口外（几何判据，不是「看类名」）
//   ④ 滚到底 → 顶部的块被卸成占位，iframe 数下降
//   ⑤ 占位高度 = 卸载前实测高度（≤2px）—— 否则版面塌、滚动位置跳
//   ⑥ 滚回顶部 → 重新挂载（IO rootMargin 提前一屏），**内容还在**（脚本重跑、高度重测）
//   ⑦ 卸载/重挂前后 scrollTop 不变、顶部块的位置与初始一致（≤2px）
//   ⑧ 主题切换 → 存活 frame 的 **DOM 节点 identity 不变**（R1 的老坑：components 覆盖表
//      必须 useMemo；这里同时用 ping 数证明没有整帧重载）
//   ⑨ 全程无 console error
//
// ── 2026-12 本轮判据说明（别把这几条当摆设）
//   · 「live」的口径 = 真的有 `iframe.pv-frame`（不是「有 .cy-frame」）；「卸载」的口径 =
//     有 `[data-frame-suspended]` 占位。两者互斥且加起来应等于块数。
//   · 占位高度读 `data-frame-height`（组件把**卸载前 getBoundingClientRect 的高度**写在这里，
//     同时用作内联 height），所以 ⑤ 比的是「真实几何」而不是某个常量。
//   · 主题切换只改 `data-theme`（生产里 applyTheme 也这么干），**不重载页面** —— 重载整个
//     页面当然也会「frame 换了」，那测不到 R1。
//
// 用法：cd desktop/app && node e2e/verify_frame_cap.mjs
// （真实 Markdown 组件 + 真实 index.css + runtime tokens/skin 的临时探针页；跑完自动删除）
// 退出码：全通过 0；任一断言失败非 0。
import { chromium } from 'playwright'
import { spawn } from 'child_process'
import path from 'path'
import { fileURLToPath } from 'url'
import net from 'net'
import { freePort } from './_serve.mjs'
import fs from 'fs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
// 端口由内核分配（env PORT 可覆盖）：写死 4193 + --strictPort 时，一次被打断的跑会把端口留在
// TIME_WAIT 或留下孤儿 vite，下一次直接 ERR_CONNECTION_REFUSED —— 看起来像「代码坏了」。
const PORT = process.env.PORT ? Number(process.env.PORT) : await freePort()

// 上限常量**从源码读**：e2e 里再写一个 6 就等于两个真相来源，改了源码不改这里，
// 断言会「因为测试自己的数字」而变绿/变红。读不到就直接失败（不要静默回落）。
const BUDGET_SRC = fs.readFileSync(path.join(APP, 'src/store/viewBudget.ts'), 'utf8')
const CAP = Number(/export const LIVE_FRAME_CAP = (\d+)/.exec(BUDGET_SRC)?.[1])
if (!Number.isFinite(CAP) || CAP <= 0) throw new Error('读不到 LIVE_FRAME_CAP（src/store/viewBudget.ts）')
const BLOCKS = 10

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

async function waitPort(port, timeoutMs = 25000) {
  const deadline = Date.now() + timeoutMs
  for (;;) {
    const up = await new Promise((resolve) => {
      const s = net.connect({ port, host: 'localhost' })
      const timer = setTimeout(() => { s.destroy(); resolve(false) }, 500)
      s.on('connect', () => { clearTimeout(timer); s.destroy(); resolve(true) })
      s.on('error', () => { clearTimeout(timer); resolve(false) })
    })
    if (up) return
    if (Date.now() > deadline) throw new Error('vite 未就绪')
    await new Promise((r) => setTimeout(r, 250))
  }
}

/* —— 每个 widget：400px 高 + 一条加载即发的 ping ——
   高度 400 是为了让「一屏（900）看到 2 个多、1 屏内 5 个」，这样上限 6 才真的起作用
   （块太矮时 1 屏内就塞满 10 个，「屏内永不卸载」会让上限永远不触发，测不到东西）。
   ping 是「内容真的跑起来了」的唯一证据：沙箱 opaque origin 下父文档读不到子文档 DOM。 */
const widget = (i) =>
  `<div id="w${i}" style="height:400px;box-sizing:border-box;padding:16px;` +
  `font:600 14px/1.4 sans-serif;background:#f4f1ea;color:#2b2724">widget ${i}</div>` +
  `<script>parent.postMessage({__ping:${i}},'*')</script>`

const MARKDOWN = Array.from({ length: BLOCKS }, (_, i) => '```html\n' + widget(i) + '\n```').join('\n\n')

const PROBE_DIR = path.join(__dirname, '_framecap_run')
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink" data-skin="runtime"><head><meta charset="utf-8">'
  + '<title>frame cap probe</title></head>'
  + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')
fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
import { createRoot } from 'react-dom/client'
import { Markdown } from '../../src/components/markdown'
import '../../src/index.css'
import '../../src/runtime-tokens.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'
const TEXT = (window as unknown as { __TEXT: string }).__TEXT
// 生产结构：可滚的是 .narrative 容器本身（window 不滚）——否则测的是 window 滚动，
// 而真实链路（viewBudget 的 capture 监听 + IO 的 root）都在内层容器上。
createRoot(document.getElementById('root')!).render(
  <div className="narrative" style={{ height: '100vh', overflowY: 'auto', width: 620, margin: '0 auto' }}>
    <div data-case="many" className="md-text"><Markdown text={TEXT} /></div>
  </div>,
)
`)
fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react()], server: { fs: { allow: [APP] } } })
`)

const PROBE_URL = `http://localhost:${PORT}/e2e/_framecap_run/index.html`
const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

/** 一次快照：每块的几何 + live/占位状态 + 全局计数。 */
const SNAP = () => {
  const host = document.querySelector('.narrative')
  const blocks = [...document.querySelectorAll('[data-case="many"] .cy-frame')]
  const vh = window.innerHeight
  const rows = blocks.map((b, i) => {
    const box = b.getBoundingClientRect()
    const fr = b.querySelector('iframe.pv-frame')
    const ph = b.querySelector('[data-frame-suspended]')
    const el = fr || ph
    const r = el?.getBoundingClientRect()
    return {
      i,
      live: !!fr,
      suspended: !!ph,
      // 屏幕坐标（不含滚动）→ 每块的「绝对位置」，滚动不影响它，能直接比前后
      absTop: box.top + (host?.scrollTop ?? 0),
      height: r ? r.height : 0,
      measured: ph ? Number(ph.getAttribute('data-frame-height')) : null,
      // 与视口相交 = 屏内
      onScreen: box.bottom > 0 && box.top < vh,
      srcdocHasWidget: fr ? (fr.getAttribute('srcdoc') || '').includes(`id="w${i}"`) : null,
    }
  })
  return {
    scrollTop: host?.scrollTop ?? 0,
    scrollHeight: host?.scrollHeight ?? 0,
    vh,
    rows,
    live: rows.filter((r) => r.live).length,
    suspended: rows.filter((r) => r.suspended).length,
    pings: (window.__pings || []).slice(),
  }
}

async function main() {
  await waitPort(PORT)
  const browser = await chromium.launch({ headless: true, channel: 'chrome' })
  const page = await browser.newPage({ viewport: { width: 900, height: 900 } })
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error'
      && !/ERR_NAME_NOT_RESOLVED|Failed to load resource|net::ERR_/.test(t)) errs.push(t.slice(0, 240))
  })
  await page.addInitScript((text) => {
    window.__TEXT = text
    // widget 的加载证据（沙箱里读不到子文档 DOM，只能靠它自己喊一声）
    window.__pings = []
    window.addEventListener('message', (e) => {
      const d = e.data
      if (d && typeof d === 'object' && typeof d.__ping === 'number') window.__pings.push(d.__ping)
    })
  }, MARKDOWN)

  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForSelector('[data-case="many"] .cy-frame iframe.pv-frame', { timeout: 25000 })
  // 等探针把真实高度报上来（h 立即报一次 + 每 200ms 复报 ×12）；没量到真高度时不允许卸载
  await page.waitForTimeout(1600)

  const snap = () => page.evaluate(SNAP)
  const scrollTo = async (top) => {
    await page.evaluate((y) => {
      const el = document.querySelector('.narrative')
      el.scrollTop = y
    }, top)
    await page.waitForTimeout(700) // rAF 决策 + 挂/卸 + 新文档首帧
  }

  // 等版面高度稳定再取基线：探针把**实测高度**异步报上来，若基线记的是 CSS 兜底版本，
  // 后面「文档总高不变」会假红（实测 4014 vs 4176 —— 差的是一个 frame 的真实高度）。
  // 判据是连续两次采样相等，不是定时器。
  async function settleHeight () {
    let prev = -1
    for (let i = 0; i < 60; i++) {
      const h = await page.evaluate(() => (document.scrollingElement || document.body).scrollHeight)
      if (h === prev) return h
      prev = h
      await page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))))
    }
    return prev
  }
  await settleHeight()

  // ---- ① 初始：10 块都渲染，但只有 ≤ CAP 个 live ----
  const a = await snap()
  assert(a.rows.length === BLOCKS, `10 个 html 块都渲染了（实际 ${a.rows.length}）`)
  assert(a.live + a.suspended === BLOCKS, `每块要么 live 要么占位（live ${a.live} + 占位 ${a.suspended} = ${BLOCKS}）`)
  assert(a.live <= CAP, `初始 live frame ≤ 上限 ${CAP}（实际 ${a.live}）`)
  assert(a.live >= 2, `初始仍有足够的 live frame（实际 ${a.live}）—— 上限不能把屏内也收了`)
  assert(a.suspended >= 1, `初始就有块被卸成占位（实际 ${a.suspended}）—— 否则上限根本没生效`)

  // ---- ② 屏内永不被卸载（不变式）----
  const onScreen = a.rows.filter((r) => r.onScreen)
  assert(onScreen.length >= 1, `（前置）初始至少有 1 块在视口内（实际 ${onScreen.length}）`)
  assert(onScreen.every((r) => r.live), `屏内的块全部是 live（${onScreen.map((r) => `${r.i}:${r.live ? 'live' : '占位'}`).join(' ')}）`)

  // ---- ③ 被卸载的块都在视口外 ----
  assert(a.rows.every((r) => !r.suspended || !r.onScreen),
    `被卸成占位的块都在视口外（占位的：${a.rows.filter((r) => r.suspended).map((r) => r.i).join(',')}）`)

  // 记录「卸载前」的实测高度（此刻顶部这些块还是 live）
  const beforeHeights = new Map(a.rows.filter((r) => r.live).map((r) => [r.i, r.height]))
  assert([...beforeHeights.values()].every((h) => h > 100),
    `live frame 有真实高度（${[...beforeHeights.entries()].map(([i, h]) => `${i}:${Math.round(h)}`).join(' ')}）—— 不是 CSS 兜底的 240`)
  const topAbsTop0 = a.rows[0].absTop
  const pingsBefore = a.pings.length

  // ---- ④ 滚到底：顶部的块被卸载，iframe 数下降 ----
  const bottom = a.scrollHeight
  await scrollTo(bottom)
  const b = await snap()
  assert(b.rows[0].suspended, `滚到底后顶部第 0 块被卸成占位（live=${b.rows[0].live}）`)
  // 「iframe 数下降」的口径：顶部那批**本来活着的**现在必须是占位。
  // 总量不一定降 —— 上限是硬顶，滚到底时底部的块补进来，总量仍在 ≤ 上限，这是设计
  //（被卸的 4 个在顶部、新挂的 4 个在底部）。所以判据是「顶部那几个掉了」，不是「总数少了」。
  const dropped = b.rows.filter((r) => a.rows[r.i].live && !r.live).map((r) => r.i)
  assert(dropped.length >= 2, `滚到底后顶部有 ${dropped.length} 个 live frame 被卸掉（${dropped.join(',')}）`)
  assert(b.live <= CAP && b.live < BLOCKS,
    `滚到底后 iframe 总数仍被上限压住（${b.live} ≤ ${CAP} < ${BLOCKS} 块）`)
  assert(b.rows.filter((r) => r.onScreen).every((r) => r.live),
    `滚到底后屏内仍然全是 live（${b.rows.filter((r) => r.onScreen).map((r) => r.i).join(',')}）`)

  // ---- ⑤ 占位高度 = 卸载前实测高度（≤2px）----
  const compared = b.rows.filter((r) => r.suspended && beforeHeights.has(r.i))
  assert(compared.length >= 1, `（前置）至少一块是「先量到过高度、后被卸载」的（${compared.map((r) => r.i).join(',')}）`)
  const worst = Math.max(...compared.map((r) => Math.abs(r.height - beforeHeights.get(r.i))))
  assert(worst <= 2, `占位高度 = 卸载前实测高度（最大误差 ${worst.toFixed(2)}px ≤ 2px）`)
  assert(compared.every((r) => Math.abs(r.measured - r.height) <= 0.5),
    `占位的内联高度与 data-frame-height 一致（${compared.map((r) => `${r.i}:${r.measured}/${Math.round(r.height)}`).join(' ')}）`)

  // ---- ⑥ 滚回顶部：重新挂载，内容还在 ----
  await scrollTo(0)
  const c = await snap()
  assert(c.rows[0].live, `滚回顶部后第 0 块重新挂载（suspended=${c.rows[0].suspended}）`)
  assert(c.rows[0].srcdocHasWidget, '重新挂载的 frame 仍是同一份文档（srcdoc 含 widget 0）')
  assert(c.pings.filter((p) => p === 0).length > 0 && c.pings.length > pingsBefore,
    `重新挂载后 widget 脚本真的跑了（ping 0 累计 ${c.pings.filter((p) => p === 0).length} 次，总数 ${pingsBefore}→${c.pings.length}）`)
  assert(Math.abs(c.rows[0].height - (beforeHeights.get(0) ?? c.rows[0].height)) <= 2,
    `重新挂载后高度与卸载前一致（${Math.round(c.rows[0].height)} vs ${Math.round(beforeHeights.get(0) ?? 0)}）—— 没有塌陷/跳动`)

  // ---- ⑦ 卸载/重挂不改变 scroll position（占位高度准 → 版面不动）----
  assert(c.scrollTop === 0, `滚回顶部后 scrollTop 仍是 0（实际 ${c.scrollTop}）`)
  assert(Math.abs(c.rows[0].absTop - topAbsTop0) <= 2,
    `顶部块的位置与初始一致（${c.rows[0].absTop.toFixed(1)} vs ${topAbsTop0.toFixed(1)}，≤2px）—— 卸载没有改变版面高度`)
  assert(Math.abs(c.scrollHeight - a.scrollHeight) <= 2,
    `文档总高不变（${a.scrollHeight} → ${c.scrollHeight}）—— 占位与 iframe 等高`)
  assert(c.live <= CAP && c.live + c.suspended === BLOCKS,
    `重新挂载后仍然收敛在上限内（live ${c.live} / 占位 ${c.suspended}）`)

  // ---- ⑧ 主题切换：存活 frame 的 DOM 节点 identity 不变（R1）----
  const marked = await page.evaluate(() => {
    const els = [...document.querySelectorAll('[data-case="many"] iframe.pv-frame')]
    els.forEach((el, k) => { el.dataset.keep = `k${k}` })
    return els.length
  })
  assert(marked >= 2, `（前置）主题切换前有 ${marked} 个 frame 可以验 identity`)
  const pingsAtTheme = (await snap()).pings.length
  await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'paper'))
  await page.waitForTimeout(700)
  const d = await snap()
  const same = await page.evaluate(() => {
    const els = [...document.querySelectorAll('[data-case="many"] iframe.pv-frame')]
    return { total: els.length, kept: els.filter((el) => el.dataset.keep).length }
  })
  assert(d.live === marked, `主题切换没有改变 live 数（${marked} → ${d.live}）`)
  assert(same.kept === same.total && same.total === marked,
    `主题切换后存活 frame 是**同一批 DOM 节点**（identity ${same.kept}/${same.total}）—— 不是重建`)
  assert(d.pings.length === pingsAtTheme,
    `主题切换没有整帧重载（ping 数 ${pingsAtTheme} → ${d.pings.length}）—— R1 的 srcDoc 不跟主题重算`)
  // 主题真的生效了（不只是"没动"）：探针收到 __haitheme 后改写 :root 变量。
  const themed = await page.evaluate(() => {
    const el = document.querySelector('[data-case="many"] iframe.pv-frame')
    // 探针里的处理器判断的是 `d.__haitheme === 1`（见 markdown.tsx 的 probe）
    return el ? (el.getAttribute('srcdoc') || '').includes('__haitheme') : false
  })
  assert(themed, '主题热更新通道仍在（srcdoc 里有 __haitheme 处理器）—— 上面的 identity 不是因为"什么都没做"')
  const back = await page.evaluate(() => document.documentElement.setAttribute('data-theme', 'ink'))
  void back
  await page.waitForTimeout(300)

  // ---- ⑨ 无 console error ----
  assert(errs.length === 0, `无 console error / pageerror（${errs.length ? errs.join(' | ') : '0'}）`)

  await browser.close()
  console.log(`\n✅ frame cap：${pass} 条断言全通过（上限 ${CAP}）`)
  // 必须**主动**收尾：vite 子进程会让事件循环一直活着，`process.on('exit')` 永远等不到 ——
  // 表现就是「全部断言通过，但脚本不退出」，在聚合跑里被当成卡死（实测挂 11 分钟）。
  cleanup()
}

main().catch((e) => {
  console.error('\n❌ ' + (e?.stack || e))
  process.exitCode = 1
  cleanup()
})
