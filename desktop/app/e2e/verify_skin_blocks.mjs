#!/usr/bin/env node
// 真机皮肤（`data-skin="runtime"`）下的 UI 积木 / 交互组件回归 —— 审计 F1/F2/F3/F4/F5/F7 的验收面。
//
// ## 为什么必须另开一个脚本（而不是在 verify_blocks.mjs 里加断言）
//
// 审计 50-audit-regression-and-effect §1.2 的两处覆盖盲区：
//   ① 既有探针页都**不带** `data-skin="runtime"`，而真机 `index.html` 是静态写死的
//      `<html data-skin="runtime">`：`src/runtime-palette.css` 会覆盖 --paper/-2/-3、--ink/-2/-3、
//      --accent-solid、**--radius（8→12px）**、--font-ui/-mono 全套值；`src/runtime-skin.css`
//      还会让 `.rt-collapse` 真的折叠（`grid-template-rows: 0fr`，只在真皮肤下生效）。
//      → 同一份块树在探针里「永远展开」，在真机上「默认不可见」（F1 实测 collapseH=0）。
//   ② 既有断言钉的是「块树在 <pre> 之外、结构逐字正确」，不是「读者第一屏能看见它」。
//
// 所以本脚本的探针页 = `<html data-skin="runtime">`，并且**按几何/对比度/列数断言**，
// 不按 class 名断言。断言清单（每条都能单独弄红）：
//   G1–G2  真皮肤确实生效（--radius 12px / accent-solid 蓝）· 页面无 console 报错
//   F1×3   render_ui 结算后块树第一屏可见高度 > 200px · 祖先链没有 0 高度的 .rt-collapse ·
//          块树自身 rect > 200px（三条分别对应「被折叠」「被裁切」「没渲染」三种坏法）
//   F2×6   已回答留痕：data-answered / 圈内实心 / 标签加粗 +「你选的」/ 未选项不标记 /
//          multi 两项都标 / 重挂（同一实例 id）后仍在 / chip 与选项一致
//   F3×4   默认主按钮（未选 = disabled）对比度 ≥ 4.5（light/dark）· 没有整体 opacity ·
//          已选（enabled）对比度 ≥ 4.5
//   F5×2   Badge 宽度 ≤ 内容宽 + padding（1200 / 560 两档）
//   F7×4   confirm 的危险动作是 ok 且带 danger 语义 · 安全项不穿 danger 色 ·
//          默认焦点在安全项 · 危险项不是填充主 CTA
//   F4×4   KpiCard@720 = 4 列 · @560 = 2 列 · 值 21px/600/tabular-nums · 无行分隔线（卡高记录）
//   F6×1   浅色徽标三种 tone 达到 AA（顺带修的那条）
//
// 截图：`docs/agentic-ui/shots-fix/`（仓库 .gitignore 的 /docs/ 内）。
// 用法：cd desktop/app && node e2e/verify_skin_blocks.mjs（npm run e2e:skin-blocks）
// 退出码：全通过 0；断言失败 1；前置不满足（端口/编译/Chrome）2 —— 契约见 e2e/_serve.mjs。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { freePort, ProbePrecondition, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const SHOTS = path.resolve(APP, '..', '..', 'docs', 'agentic-ui', 'shots-fix')
const PORT = await freePort()
const PROBE_DIR = path.join(__dirname, `_skinprobe_run_${process.pid}`)
const PROBE_MARKER = '<title>skin blocks probe</title>'
// 真 Chrome（读者机器上的那一个）：本脚本要量的就是「真机皮肤下的实际渲染」。
const CHANNEL = 'chrome'
const PROBE_URL = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`

// ── 探针页 ──────────────────────────────────────────────────────────────────
// 只有 window.desktop 是假的（它只转发事件）；Narrative / RenderUiPanel / index.css 全是产品代码。
// data-skin="runtime" 与 desktop/app/index.html 逐字一致 —— 这是本脚本与既有 e2e 的唯一区别，
// 也是它存在的理由。
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.mkdirSync(SHOTS, { recursive: true })
fs.writeFileSync(
  path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="paper" data-skin="runtime"><head><meta charset="utf-8">'
    + '<title>skin blocks probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>',
)

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
// 探针页：真 Narrative（含 deriveWidgetState / WidgetStateContext）+ 真 RenderUiPanel +
// 真 BlockTree + 真 store + 真 index.css（含 runtime 皮肤）。
// 探针代码里刻意不用模板字符串（本文件是 .mjs 里的模板字符串，反引号会截断它）。
import '../../src/index.css'

const SID = 'probe-skin'
const WS = '/mock/skin'

const feeds: ((line: string) => void)[] = []
const stub: any = {
  startBridge: async () => ({ ok: true }),
  command: async () => ({ ok: true }),
  onEvent: (cb: (line: string) => void) => {
    feeds.push(cb)
    return () => { const i = feeds.indexOf(cb); if (i >= 0) feeds.splice(i, 1) }
  },
  onExit: () => () => {},
  settingsGet: async () => ({}),
  settingsSet: async () => ({ ok: true }),
  startupMark: () => {},
}
;(window as unknown as { desktop: unknown }).desktop = new Proxy(stub, {
  get(t: any, k: string) { return k in t ? t[k] : () => Promise.resolve({ ok: true }) },
})

const [{ createRoot }, React, modules] = await Promise.all([
  import('react-dom/client'),
  import('react'),
  Promise.all([
    import('../../src/components/Narrative'),
    import('../../src/components/blocks/RenderUiPanel'),
    import('../../src/host/panels-desktop'),
    import('../../src/store/useAppStore'),
  ]),
])
const { useState } = React
const [
  { default: Narrative },
  { RenderUiPanel },
  { HostPanelsProvider },
  { useAppStore, dispatchEvent },
] = modules as any

useAppStore.setState({
  workspace: WS,
  activeSessionId: SID,
  bridgeStatus: 'running',
  sessions: [{ id: SID, title: 'probe' }],
  projects: [{ path: WS, sessions: [{ id: SID, title: 'probe' }] }],
})

// 重挂开关（F2 的「同一实例 id 重挂后仍在」）：epoch 变 = Narrative 整棵树卸载重建，
// 组件的本地 state 全丢，只有**重放出来的** answered 能把它画回来。
function App() {
  const [epoch, setEpoch] = useState(0)
  const [panel, setPanel] = useState({ args: '', width: 720 })
  ;(window as any).__setEpoch = setEpoch
  ;(window as any).__setPanel = setPanel
  return (
    <HostPanelsProvider>
      {/* 转录列宽取真机的中栏（审计 §2.5 实测 728px）。 */}
      <div id="probe-narrative" style={{ width: '728px', margin: '0 auto' }}>
        <Narrative key={epoch} widgetInteractive density="detailed" />
      </div>
      <div id="probe-panel" style={{ width: panel.width + 'px', margin: '0 auto' }}>
        <RenderUiPanel args={panel.args} interactive blockId="skin-panel" />
      </div>
    </HostPanelsProvider>
  )
}

createRoot(document.getElementById('root')!).render(<App />)

let seq = 0
const w = window as any
w.__probe = {
  sid: SID,
  store: useAppStore,
  // 一次 render_ui 工具调用（真事件形状：tool_run_start → tool_run_end）。
  call: (args: object, id?: string) => {
    const bid = id || 'ui-' + ++seq
    const run = 'run-' + bid
    dispatchEvent({ event_type: 'tool_run_start', session_id: SID, run_id: run, id: bid, name: 'render_ui', arguments: JSON.stringify(args) } as any)
    dispatchEvent({ event_type: 'tool_run_end', session_id: SID, run_id: run, id: bid, name: 'render_ui', result: 'rendered', is_error: false } as any)
    return bid
  },
  // 一条助手消息（llm_start → content_chunk → llm_end；与桥侧事件逐字段一致）。
  declare: (text: string) => {
    const run = 'run-' + ++seq
    const req = 'req-' + seq
    dispatchEvent({ event_type: 'llm_start', session_id: SID, run_id: run, request_id: req, model: 'probe-model' } as any)
    dispatchEvent({ event_type: 'content_chunk', session_id: SID, run_id: run, request_id: req, content: text } as any)
    dispatchEvent({ event_type: 'llm_end', session_id: SID, run_id: run, request_id: req, finish_reason: 'stop', usage: {} } as any)
    return text
  },
  // 用户的回答（服务端消费输入；动作消息 = 正文 + 末尾 json 围栏，见 lib/widgetSpec.ts）。
  consume: (texts: string[]) => {
    dispatchEvent({ event_type: 'user_inputs_consumed', session_id: SID, user_texts: texts } as any)
    return texts
  },
  remount: () => (window as any).__setEpoch((n: number) => n + 1),
  panel: (args: object, width: number) => (window as any).__setPanel({ args: JSON.stringify(args), width }),
  setTheme: (t: string) => document.documentElement.setAttribute('data-theme', t),
}
`)

fs.writeFileSync(
  path.join(PROBE_DIR, 'vite.config.mts'),
  `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { fs: { allow: [APP] } } })
`,
)

const server = spawn(
  'node',
  [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')],
  { cwd: APP, stdio: 'pipe' },
)
server.stderr.on('data', (d) => {
  const s = String(d)
  if (!/ready in|Local:/.test(s)) process.stderr.write(s)
})
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}${detail ? ' —— ' + detail : ''}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ' —— ' + detail : ''}`)
  }
}

// 每帧两次 rAF = 浏览器真的画过一帧（渲染屏障，不是 sleep）。
const frame = (page) => page.evaluate(() => new Promise((r) => { requestAnimationFrame(() => requestAnimationFrame(r)) }))
// 折叠是 CSS transition（真皮肤 .rt-collapse 的 grid-template-rows，380ms）：量几何之前要等
// **元素自己的动画结束**，否则量到的是动画中间帧（第一版就是这样量出 58.1px 的假象）。
// 只等 CSSTransition —— 无限动画（光标闪烁）永远不 finish，会把探针挂死。
const settle = (page) => page.evaluate(async () => {
  const anims = document.getAnimations().filter((a) => a.constructor.name === 'CSSTransition')
  await Promise.all(anims.map((a) => a.finished.catch(() => {})))
})

// ── 页面内的量测工具（对比度 / 可见高度，逐字注在函数头）─────────────────────
const HELPERS = `
// WCAG 对比度：前景/背景各自「按 alpha 合成到真实底色」之后再算，避免把 color-mix 的
// color(srgb …) 当成不透明色直接比（审计 §2.4 的坑）。
function parseColor(c) {
  if (!c) return null
  const m1 = c.match(/color\\(\\s*srgb\\s+([\\d.]+)\\s+([\\d.]+)\\s+([\\d.]+)(?:\\s*\\/\\s*([\\d.]+))?\\s*\\)/)
  if (m1) return [+m1[1], +m1[2], +m1[3], m1[4] == null ? 1 : +m1[4]]
  const m2 = c.match(/rgba?\\(([^)]+)\\)/)
  if (m2) {
    const p = m2[1].split(/[,\\s\\/]+/).filter(Boolean).map(Number)
    return [p[0] / 255, p[1] / 255, p[2] / 255, p[3] == null ? 1 : p[3]]
  }
  return null
}
function lum(rgb) {
  const f = (v) => (v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4))
  return 0.2126 * f(rgb[0]) + 0.7152 * f(rgb[1]) + 0.0722 * f(rgb[2])
}
function ratio(a, b) {
  const A = lum(a), B = lum(b)
  return (Math.max(A, B) + 0.05) / (Math.min(A, B) + 0.05)
}
function over(fg, bg) { // fg 带着自己的 alpha 压在 bg 上
  const a = fg[3] == null ? 1 : fg[3]
  return [fg[0] * a + bg[0] * (1 - a), fg[1] * a + bg[1] * (1 - a), fg[2] * a + bg[2] * (1 - a)]
}
function backdropOf(el) {
  for (let n = el.parentElement; n; n = n.parentElement) {
    const c = parseColor(getComputedStyle(n).backgroundColor)
    if (c && (c[3] == null || c[3] >= 0.99)) return c
  }
  return [1, 1, 1, 1]
}
// 元素自身的「文字色 / 底色」像素：先各自合成到祖先实底，再按元素 opacity 整块压回去
//（opacity 会把文字与背景一起洗白 —— F3 的 2.20:1 就是这么来的）。
function colorsOf(el) {
  const s = getComputedStyle(el)
  const back = backdropOf(el)
  const a = parseFloat(s.opacity || '1')
  const bg = over(parseColor(s.backgroundColor) || [0, 0, 0, 0], back)
  const fg = over(parseColor(s.color) || [0, 0, 0, 1], bg)
  const f = (c) => [a * c[0] + (1 - a) * back[0], a * c[1] + (1 - a) * back[1], a * c[2] + (1 - a) * back[2]]
  return { fg: f(fg), bg: f(bg), opacity: a }
}
function contrastOf(el) { const c = colorsOf(el); return ratio(c.fg, c.bg) }
// 「第一屏可见高度」：块树自身矩形 ∩ 所有 overflow:hidden 祖先（折叠壳）∩ 视口。
function visibleHeight(el) {
  const r = el.getBoundingClientRect()
  let top = r.top, bottom = r.bottom
  for (let n = el.parentElement; n; n = n.parentElement) {
    const s = getComputedStyle(n)
    if (s.overflow === 'hidden' || s.overflowY === 'hidden') {
      const nr = n.getBoundingClientRect()
      top = Math.max(top, nr.top)
      bottom = Math.min(bottom, nr.bottom)
    }
  }
  top = Math.max(top, 0)
  bottom = Math.min(bottom, window.innerHeight)
  return Math.max(0, bottom - top)
}
// 祖先链上有没有「被折叠夹成 0 高」的 .rt-collapse（F1 的原始病灶）。
function collapsedAncestors(el) {
  const out = []
  for (let n = el.parentElement; n; n = n.parentElement) {
    if (!n.classList.contains('rt-collapse')) continue
    const r = n.getBoundingClientRect()
    const rows = getComputedStyle(n).gridTemplateRows
    out.push({ h: +r.height.toFixed(1), rows, open: n.classList.contains('open') })
  }
  return out
}
`

let browser
try {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:skin-blocks', child: server })
  try {
    browser = await chromium.launch({ headless: true, channel: CHANNEL })
  } catch (e) {
    throw new ProbePrecondition(
      `无法启动 Chrome（channel:'${CHANNEL}'）—— 装 Chrome，或把本脚本的 launch 换成 chromium：${e?.message ?? e}`,
    )
  }
  const page = await browser.newPage({ viewport: { width: 1200, height: 1000 }, deviceScaleFactor: 2 })
  page.setDefaultTimeout(8000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/ERR_NAME_NOT_RESOLVED|Failed to load resource|DevTools/.test(t)) errs.push(t.slice(0, 240))
  })
  const P = (fn, arg) => page.evaluate(fn, arg)
  const open = async () => {
    await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
    await page.waitForFunction(() => !!(window).__probe, null, { timeout: 30000 })
    await page.addScriptTag({ content: HELPERS })
    await frame(page)
  }
  // 截图前把视口长到内容高度：headless Chrome 对视口以下的部分会截成纯底色
  //（审计 §2.0 的探针假象 1）。
  const shot = async (name, sel) => {
    const h = await P(() => Math.ceil(document.documentElement.scrollHeight))
    await page.setViewportSize({ width: 1200, height: Math.max(1000, h + 40) })
    await frame(page)
    if (sel) await page.locator(sel).first().screenshot({ path: path.join(SHOTS, `${name}.png`) })
    else await page.screenshot({ path: path.join(SHOTS, `${name}.png`) })
    await page.setViewportSize({ width: 1200, height: 1000 })
    await frame(page)
  }

  // ══ G 真皮肤守卫 ═══════════════════════════════════════════════════════════
  // 没有这一组，后面所有颜色/半径断言都可能在「旧色板」上绿（§1.2 盲区 1）。
  console.log('\nG 真机皮肤（data-skin="runtime"）确实生效')
  await open()
  {
    const r = await P(() => ({
      skin: document.documentElement.getAttribute('data-skin'),
      radius: getComputedStyle(document.documentElement).getPropertyValue('--radius').trim(),
      accent: getComputedStyle(document.documentElement).getPropertyValue('--accent-solid').trim(),
      bodyFont: getComputedStyle(document.body).fontFamily,
    }))
    check('探针页 = 真机皮肤（data-skin="runtime"）', r.skin === 'runtime', `skin=${r.skin}`)
    check('真皮肤 token 生效：--radius = 12px（旧色板 8px）', r.radius === '12px', `--radius=${r.radius}`)
    check('真皮肤 token 生效：--accent-solid = #3b5bdb（旧色板朱砂 #b23a2c）', r.accent.toLowerCase() === '#3b5bdb', `--accent-solid=${r.accent}`)
  }

  // ══ F1 render_ui 结算后读者第一屏能看见块树 ════════════════════════════════
  console.log('\nF1 工具结算后块树仍然可见（不许被自动收缩的批次夹住）')
  // 与审计 §2.0 的 narrative 场景同形（Card + 4 行 KeyValue + Alert + 一行 Badge）：
  // 真机上块树 ≈ 270px，才谈得上「第一屏看得见」。
  const TREE = {
    version: 1,
    blocks: [
      ['Card', { title: '今日概况', subtitle: '近 24 小时' },
        ['KeyValue', { items: [['QPS', '6.2k'], ['命中率', '85%'], ['P95', '42ms'], ['错误率', '0.3%']] }],
        ['Alert', { level: 'warn' }, '缓存命中率比昨天下降 4.1 个百分点，主要来自 /v2/search。'],
        ['Row', { gap: 's' }, ['Badge', { tone: 'success' }, '正常'], ['Badge', { tone: 'warning' }, '缓存偏低']]],
    ],
  }
  await open()
  await P((args) => window.__probe.call(args), TREE)
  await page.waitForSelector('#probe-narrative .blk-tree', { timeout: 8000 })
  await frame(page)
  await settle(page)
  {
    const r = await P(() => {
      const tree = document.querySelector('#probe-narrative .blk-tree')
      const rect = tree.getBoundingClientRect()
      const p = document.querySelector('#probe-narrative .blk-alert-b .md p') ?? document.querySelector('#probe-narrative .blk-tree .md p')
      const pcs = p ? getComputedStyle(p) : null
      const title = document.querySelector('#probe-narrative .blk-card-title')
      return {
        visible: +visibleHeight(tree).toFixed(1),
        own: +rect.height.toFixed(1),
        collapse: collapsedAncestors(tree),
        header: (document.querySelector('#probe-narrative .rt-batch')?.textContent ?? '').trim(),
        pSize: pcs ? parseFloat(pcs.fontSize) : 0,
        pLh: pcs ? parseFloat(pcs.lineHeight) / parseFloat(pcs.fontSize) : 0,
        pMax: pcs?.maxWidth ?? '',
        titleSize: title ? parseFloat(getComputedStyle(title).fontSize) : 0,
      }
    })
    console.log(`     · 第一屏可见高度 ${r.visible}px · 自身 ${r.own}px · 折叠壳 ${JSON.stringify(r.collapse)} · 组头 ${JSON.stringify(r.header)}`)
    check('F1 块树第一屏可见高度 > 200px（审计实测折叠态 0px）', r.visible > 200, `可见 ${r.visible}px`)
    check('F1 祖先链上没有把块树夹成 0 的折叠壳', r.collapse.every((c) => c.h > 1), JSON.stringify(r.collapse))
    check('F1 块树自身几何 > 200px（不是「渲染了但没高度」）', r.own > 200, `自身 ${r.own}px`)
    check('B1 块内 markdown 与块树同号（v2 §A：14.5 / 1.66 / 不限宽）· Card 标题 16px',
      Math.abs(r.pSize - 14.5) < 0.05 && Math.abs(r.pLh - 1.66) < 0.05 && r.pMax === 'none' && Math.abs(r.titleSize - 16) < 0.05,
      `p=${r.pSize}px/${r.pLh.toFixed(2)} max=${r.pMax} title=${r.titleSize}px`)
    await shot('f1-narrative-render-ui-1200-paper', '#probe-narrative')
  }
  await P(() => window.__probe.setTheme('ink'))
  await frame(page)
  await settle(page)
  {
    const r = await P(() => visibleHeight(document.querySelector('#probe-narrative .blk-tree')))
    check('F1 深色主题下同样可见（> 200px）', r > 200, `${r.toFixed(1)}px`)
    await shot('f1-narrative-render-ui-1200-ink', '#probe-narrative')
  }

  // ══ F2 已回答留痕 ══════════════════════════════════════════════════════════
  console.log('\nF2 已回答 = 选中的那一行自己留着标记（不只剩一枚空圈 + 下方 chip）')
  const F = String.fromCharCode(96, 96, 96) // ```（探针代码里不能用反引号）
  const fence = (obj) => F + 'hai-ui\n' + JSON.stringify(obj) + '\n' + F
  const actionFence = (obj) => F + 'json\n' + JSON.stringify(obj) + '\n' + F
  const choice = fence({
    v: 1,
    id: 'skin-choice',
    component: {
      kind: 'choice',
      question: '用哪个方案？',
      detail: '差别在迁移成本。',
      spec: { options: [{ label: '方案 A' }, { label: '方案 B' }, { label: '方案 C' }] },
      submit: { label: '就选它' },
    },
  })
  const multi = fence({
    v: 1,
    id: 'skin-multi',
    component: {
      kind: 'multi',
      question: '保留哪些项？',
      spec: { options: [{ label: '日志' }, { label: '指标' }, { label: '追踪' }], min: 1, max: 3 },
    },
  })
  const HELPERS_TEXT = choice + '\n\n补充一句：两个组件互不影响。\n\n' + multi

  await open()
  await P((t) => window.__probe.declare(t), HELPERS_TEXT)
  await page.waitForSelector('#probe-narrative .w-block', { timeout: 8000 })
  // 读者的回答（真信封：{ui_id, action, kind, data}）—— 点 pick 与它同源（WidgetBlock.stage）。
  await P((t) => window.__probe.consume(t), [
    '方案 B\n\n' + actionFence({ ui_id: 'skin-choice', action: 'submit', kind: 'choice', data: { option: 'b', label: '方案 B' } }),
    '日志、追踪\n\n' + actionFence({ ui_id: 'skin-multi', action: 'submit', kind: 'multi', data: { options: ['0', '2'], labels: ['日志', '追踪'] } }),
  ])
  await frame(page)
  const ANSWER = () => P(() => {
    const blocks = [...document.querySelectorAll('#probe-narrative .w-block')]
    const pick = (b) => [...b.querySelectorAll('.w-opt')].map((n) => ({
      lab: (n.querySelector('.w-opt-lab')?.textContent ?? '').trim(),
      answered: n.getAttribute('data-answered') === '1',
      checked: n.getAttribute('aria-checked') === 'true',
      markBg: getComputedStyle(n.querySelector('.w-mark')).backgroundColor,
      weight: getComputedStyle(n.querySelector('.w-opt-lab')).fontWeight,
      ans: (n.querySelector('.w-opt-ans')?.textContent ?? '').trim(),
    }))
    return {
      choice: pick(blocks[0]),
      multi: pick(blocks[1]),
      chip: [...document.querySelectorAll('#probe-narrative .w-action')].map((n) => (n.textContent ?? '').trim()),
      badge: [...document.querySelectorAll('#probe-narrative .w-block .w-badge')].map((n) => (n.textContent ?? '').trim()),
    }
  })
  {
    const r = await ANSWER()
    console.log('     · choice = ' + JSON.stringify(r.choice))
    const hit = r.choice.find((o) => o.lab === '方案 B')
    const miss = r.choice.filter((o) => o.lab !== '方案 B')
    check('F2 已回答的那一行带 data-answered', !!hit && hit.answered, JSON.stringify(hit))
    check('F2 该行的圈是实心的（不是空圈）', !!hit && hit.markBg !== 'rgba(0, 0, 0, 0)' && hit.markBg !== 'transparent', `markBg=${hit?.markBg}`)
    check('F2 该行有「你选的」+ 标签加粗（颜色之外的第二重编码）', !!hit && hit.ans.length > 0 && Number(hit.weight) >= 600, `ans=${JSON.stringify(hit?.ans)} weight=${hit?.weight}`)
    check('F2 未选行没有被标记成已回答', miss.every((o) => !o.answered && !o.checked), JSON.stringify(miss.map((o) => [o.lab, o.answered])))
    const multiHit = r.multi.filter((o) => o.answered).map((o) => o.lab)
    check('F2 多选的两项都留着标记（不是只有 chip）', JSON.stringify(multiHit) === JSON.stringify(['日志', '追踪']), JSON.stringify(multiHit))
    check('F2 正文已写明答案 → 不再重复画 chip（v2 §F3 去重）', r.chip.length === 0, JSON.stringify(r.chip))
    check('F2 「已发送」徽标仍在（状态没有被选项态顶掉）', r.badge.filter((b) => b === '已发送').length === 2, JSON.stringify(r.badge))
    await shot('f2-answered-1200-paper', '#probe-narrative')
  }
  // 重挂：Narrative 整棵树卸载重建（本地 state 全丢）→ 只有重放出来的 answered 能画回标记。
  await P(() => window.__probe.remount())
  await page.waitForSelector('#probe-narrative .w-block', { timeout: 8000 })
  await frame(page)
  {
    const r = await ANSWER()
    const hit = r.choice.find((o) => o.lab === '方案 B')
    check('F2 同一实例 id 重挂后标记仍在（来自消息重放，不是本地 state）', !!hit && hit.answered && hit.ans.length > 0, JSON.stringify(hit))
    await P(() => window.__probe.setTheme('ink'))
    await frame(page)
    await shot('f2-answered-1200-ink', '#probe-narrative')
  }

  // ══ F3 默认主按钮的对比度 ════════════════════════════════════════════════
  console.log('\nF3 默认（未选）主按钮不许被 opacity 洗白，且 ≥ 4.5:1')
  await open()
  await P((t) => window.__probe.declare(t), choice)
  await page.waitForSelector('#probe-narrative .w-block .w-btn.primary', { timeout: 8000 })
  await frame(page)
  for (const theme of ['paper', 'ink']) {
    await P((t) => window.__probe.setTheme(t), theme)
    await frame(page)
    const r = await P(() => {
      const btn = document.querySelector('#probe-narrative .w-block .w-btn.primary')
      const c = colorsOf(btn)
      return { disabled: btn.disabled, ratio: +contrastOf(btn).toFixed(2), opacity: c.opacity, fg: c.fg.map((v) => +v.toFixed(3)), bg: c.bg.map((v) => +v.toFixed(3)) }
    })
    check(`F3 未选态（disabled）主按钮对比度 ≥ 4.5:1 · ${theme}`, r.disabled && r.ratio >= 4.5, `ratio=${r.ratio} opacity=${r.opacity}`)
    check(`F3 未选态没有整体 opacity（不靠洗白表示禁用）· ${theme}`, r.opacity === 1, `opacity=${r.opacity}`)
  }
  // 选中一项 → 按钮可用（「已选」的强调态）→ 同一套量法必须也 ≥ 4.5。
  await P(() => window.__probe.setTheme('paper'))
  await page.locator('#probe-narrative .w-opt').first().click()
  await frame(page)
  for (const theme of ['paper', 'ink']) {
    await P((t) => window.__probe.setTheme(t), theme)
    await frame(page)
    const r = await P(() => {
      const btn = document.querySelector('#probe-narrative .w-block .w-btn.primary')
      return { disabled: btn.disabled, ratio: +contrastOf(btn).toFixed(2), opacity: parseFloat(getComputedStyle(btn).opacity) }
    })
    check(`F3 已选（启用）主按钮对比度 ≥ 4.5:1 · ${theme}`, !r.disabled && r.ratio >= 4.5, `ratio=${r.ratio} opacity=${r.opacity}`)
  }
  await shot('f3-choice-default-and-selected', '#probe-narrative')

  // ══ F5 Badge 不许被 flex 拉满整列 ════════════════════════════════════════
  console.log('\nF5 Badge 宽度 = 内容 + padding（两种列宽下都不许拉满）')
  const COMPARE = {
    version: 1,
    blocks: [
      ['Card', { title: '方案对比' },
        ['Row', { gap: 'm' },
          ['Column', {}, ['Heading', { level: 3 }, '方案 A'], ['Text', {}, '一次性切换'], ['Badge', { tone: 'warning' }, '风险：中']],
          ['Column', {}, ['Heading', { level: 3 }, '方案 B'], ['Text', {}, '灰度切换'], ['Badge', { tone: 'success' }, '风险：低']]],
      ],
    ],
  }
  await open()
  await P((args) => window.__probe.panel(args, 720), COMPARE)
  await page.waitForSelector('#probe-panel .blk-badge', { timeout: 8000 })
  await frame(page)
  const badgeGeom = () => P(() => {
    const el = document.querySelector('#probe-panel .blk-badge')
    const r = el.getBoundingClientRect()
    const cs = getComputedStyle(el)
    const pad = parseFloat(cs.paddingLeft) + parseFloat(cs.paddingRight) + parseFloat(cs.borderLeftWidth) + parseFloat(cs.borderRightWidth)
    const range = document.createRange()
    range.selectNodeContents(el)
    const content = range.getBoundingClientRect().width
    const col = el.closest('.blk-col')?.getBoundingClientRect().width ?? 0
    return { w: +r.width.toFixed(1), content: +content.toFixed(1), pad: +pad.toFixed(1), col: +col.toFixed(1) }
  })
  {
    const r = await badgeGeom()
    console.log(`     · 1200 视口（列宽 ${r.col}px）：badge ${r.w}px · 内容 ${r.content}px + padding ${r.pad}px`)
    check('F5 @1200 badge 宽度 ≤ 内容宽 + padding（审计实测 342px 拉满）', r.w <= r.content + r.pad + 1, `w=${r.w} 上限=${(r.content + r.pad + 1).toFixed(1)}`)
    await shot('f5-compare-1200-paper', '#probe-panel')
  }
  {
    // 窄档要量**块树自己的宽度**（528px 级），不是窗口宽度：容器查询按自身宽度折列，
    // 右栏一拉宽中栏就变窄而窗口还很大（AGENTS §3 的同一条纪律）。
    await P((args) => window.__probe.panel(args, 560), COMPARE)
    await frame(page)
    const r = await badgeGeom()
    console.log(`     · 树宽 560（折列后列宽 ${r.col}px）：badge ${r.w}px · 内容 ${r.content}px + padding ${r.pad}px`)
    check('F5 窄档（树宽 560，Row 折列）badge 宽度 ≤ 内容宽 + padding（审计实测 494px 拉满）', r.w <= r.content + r.pad + 1, `w=${r.w} 上限=${(r.content + r.pad + 1).toFixed(1)}`)
    check('F5 窄档确实折了列（列宽 ≈ 树宽，不是并排的 338px）', r.col > 460, `col=${r.col}`)
    await shot('f5-compare-560-paper', '#probe-panel')
  }

  // ══ F4 S2 的 KpiCard 在真皮肤下的实际形态 ════════════════════════════════
  console.log('\nF4 复核 S2 的 KpiCard（KeyValue layout=grid）在真皮肤下的密度')
  const KPI = {
    version: 1,
    blocks: [['KpiCard', {
      title: '今日概况',
      subtitle: '近 24 小时',
      stats: [['QPS', '6.2k'], ['命中率', '85.4%'], ['P95', '42ms'], ['错误率', '0.3%']],
      alert: ['warn', '缓存命中率比昨天低 4.1 个百分点。'],
    }]],
  }
  const kpiGeom = () => P(() => {
    const card = document.querySelector('#probe-panel .blk-card')
    const kv = document.querySelector('#probe-panel .blk-kv')
    const val = document.querySelector('#probe-panel .blk-kv-v')
    const row = document.querySelector('#probe-panel .blk-kv-row')
    const vs = getComputedStyle(val)
    return {
      card: +card.getBoundingClientRect().height.toFixed(1),
      tree: +document.querySelector('#probe-panel .blk-tree').getBoundingClientRect().width.toFixed(1),
      cols: getComputedStyle(kv).gridTemplateColumns.split(' ').filter(Boolean).length,
      valuePx: parseFloat(vs.fontSize),
      weight: vs.fontWeight,
      numeric: vs.fontVariantNumeric,
      sep: getComputedStyle(row).borderBottomWidth,
      label: +contrastOf(document.querySelector('#probe-panel .blk-kv-k')).toFixed(2),
      alertGap: +(document.querySelector('#probe-panel .blk-alert').getBoundingClientRect().top - kv.getBoundingClientRect().bottom).toFixed(1),
    }
  })
  await open()
  await P((args) => window.__probe.panel(args, 720), KPI)
  await page.waitForSelector('#probe-panel .blk-kv-v', { timeout: 8000 })
  await frame(page)
  {
    const r = await kpiGeom()
    console.log(`     · @720 树宽 ${r.tree}px：卡高 ${r.card}px · ${r.cols} 列 · 值 ${r.valuePx}px/${r.weight} · 分隔线 ${r.sep} · 标签 ${r.label}:1 · 与 Alert 间距 ${r.alertGap}px`)
    check('F4 @720 指标组 = 4 列（审计提案）', r.cols === 4, `cols=${r.cols}`)
    check('F4 值字号 = 21px / 600 / tabular-nums（S2 规格；审计提案 24px 见报告）', r.valuePx === 21 && Number(r.weight) >= 600 && /tabular-nums/.test(r.numeric), `px=${r.valuePx} weight=${r.weight} numeric=${r.numeric}`)
    check('F4 不画行分隔线（「设置页感」的主因）', parseFloat(r.sep) === 0, `border-bottom=${r.sep}`)
    check('F4 标签 ≥ 4.5:1（审计提案 --ink-2：5.07 → 7.09）', r.label >= 4.5, `ratio=${r.label}`)
    check('F4 卡高 < 审计基线 248px（竖排 KeyValue 的旧形态）', r.card < 248, `card=${r.card}px（基线 248px）`)
    await shot('f4-kpicard-720-paper', '#probe-panel')
  }
  {
    await P((args) => window.__probe.panel(args, 560), KPI)
    await frame(page)
    const r = await kpiGeom()
    console.log(`     · @560 树宽 ${r.tree}px：卡高 ${r.card}px · ${r.cols} 列 · 值 ${r.valuePx}px`)
    check('F4 @560 指标组折成 2 列', r.cols === 2, `cols=${r.cols}`)
    await shot('f4-kpicard-560-paper', '#probe-panel')
  }

  // ══ F7 confirm：语义与视觉一致，默认焦点在安全项 ═════════════════════════
  console.log('\nF7 confirm：危险动作 = danger 语义，安全项 = 中性，默认焦点在安全项')
  const CONFIRM = fence({
    v: 1,
    id: 'skin-confirm',
    component: {
      kind: 'confirm',
      question: '确定删除这条记录？',
      detail: '删除后不可恢复。',
      spec: { okLabel: '删掉', cancelLabel: '先不删', danger: true },
    },
  })
  await open()
  await P((t) => window.__probe.declare(t), CONFIRM)
  await page.waitForSelector('#probe-narrative .w-btn', { timeout: 8000 })
  await frame(page)
  {
    const r = await P(() => {
      const btns = [...document.querySelectorAll('#probe-narrative .w-block .w-btn')]
      // color-mix 的 computed 值可能是 color(srgb 0.56 0.16 0.23)（0..1），也可能是 rgb(…)（0..255）：
      // 统一到 0..255 再比色相。
      const rgbOf = (s) => {
        const p = (s.match(/\d+(\.\d+)?/g) || []).slice(0, 3).map(Number)
        return p.length === 3 && Math.max(...p) <= 1 ? p.map((v) => v * 255) : p
      }
      const info = (b) => {
        const s = getComputedStyle(b)
        const rgb = rgbOf(s.color)
        return {
          text: (b.textContent ?? '').trim(),
          cls: b.className,
          color: s.color,
          bg: s.backgroundColor,
          border: s.borderTopColor,
          danger: b.getAttribute('data-danger') === '1',
          primary: b.classList.contains('primary'),
          focused: document.activeElement === b,
          defaultFocus: b.getAttribute('data-default-focus') === '1',
          // 色相跨度：中性灰（--ink #131316）≈3，crimson 混 ink ≈116
          spread: Math.max(...rgb) - Math.min(...rgb),
          reddish: rgb[0] - Math.max(rgb[1], rgb[2]),
          ratio: +contrastOf(b).toFixed(2),
        }
      }
      return {
        buttons: btns.map(info),
        activeText: (document.activeElement?.textContent ?? '').trim(),
      }
    })
    console.log('     · ' + JSON.stringify(r.buttons.map((b) => [b.text, b.cls, b.danger, b.focused])))
    const danger = r.buttons.find((b) => b.text === '删掉')
    const safe = r.buttons.find((b) => b.text === '先不删')
    check('F7 危险动作（删掉）带 danger 语义（crimson 色相）', !!danger && danger.danger && danger.reddish > 40, `reddish=${danger?.reddish} color=${danger?.color}`)
    check('F7 危险动作不是「填充主 CTA」（不再抢 accent 实心样式）', !!danger && !danger.primary, `cls=${danger?.cls}`)
    check('F7 安全动作（先不删）不穿 danger 色（中性 --ink）', !!safe && !safe.danger && safe.spread < 20, `color=${safe?.color} spread=${safe?.spread}`)
    check('F7 danger 按钮的文字对比度 ≥ 4.5:1（语义色不当小字用）', !!danger && danger.ratio >= 4.5, `ratio=${danger?.ratio}`)
    check('F7 默认焦点在安全项（回放/新到都不会把危险动作放在 Enter 上）', !!(safe && safe.focused), `active=${JSON.stringify(r.activeText)}`)
    await shot('f7-confirm-1200-paper', '#probe-narrative')
  }
  await P(() => window.__probe.setTheme('ink'))
  await frame(page)
  await shot('f7-confirm-1200-ink', '#probe-narrative')

  // F7 confirm 已回答（M2 / R1）：重放一条 {ok:true} 的回答 → 选中的「删掉」留下
  // data-answered +「你选的」+ 600 字重，另一颗不标记，两颗都禁用，外层 footer/note 隐藏，
  // 徽标换成「已发送」。视觉留痕只认 answeredPick（重放出来的事实），不认本地 pick。
  await P(() => window.__probe.setTheme('paper'))
  await P((t) => window.__probe.consume([t]),
    '删掉\n\n```json\n{"ui_id":"skin-confirm","action":"submit","kind":"confirm","data":{"ok":true}}\n```')
  await page.waitForFunction(() => !!document.querySelector('#probe-narrative .w-btn[data-answered="1"]'), null, { timeout: 8000 })
  await frame(page)
  {
    const r = await P(() => {
      const block = document.querySelector('#probe-narrative .w-block')
      const btns = [...(block?.querySelectorAll('.w-btn') ?? [])]
      const info = (b) => ({
        text: (b.textContent ?? '').trim(),
        ans: (b.querySelector('.w-opt-ans')?.textContent ?? '').trim(),
        weight: Number(getComputedStyle(b).fontWeight),
        disabled: b.disabled,
        answered: b.getAttribute('data-answered') === '1',
      })
      return {
        answered: btns.filter((b) => b.getAttribute('data-answered') === '1').map(info),
        other: btns.filter((b) => b.getAttribute('data-answered') !== '1').map(info),
        notes: block?.querySelectorAll('[role="note"]').length ?? -1,
        badges: [...(block?.querySelectorAll('.w-badge') ?? [])].map((n) => (n.textContent ?? '').trim()),
      }
    })
    check('F7 confirm 已回答：选中的「删掉」带 data-answered +「你选的」+ 600 字重',
      r.answered.length === 1 && r.answered[0].answered && r.answered[0].ans === '你选的'
      && r.answered[0].text.includes('删掉') && r.answered[0].weight >= 600,
      JSON.stringify(r.answered))
    check('F7 confirm 已回答：另一颗不标记、两颗都禁用、footer note 隐藏、徽标「已发送」',
      r.other.length === 1 && r.other[0].ans === '' && r.other[0].disabled === true
      && r.answered[0].disabled === true && r.notes === 0 && r.badges.includes('已发送'),
      JSON.stringify(r))
    await shot('f7-confirm-answered-1200-paper', '#probe-narrative')
  }

  // ══ F6 顺带：浅色徽标三种 tone 达到 AA ════════════════════════════════════
  console.log('\nF6 浅色状态下 Badge 的三种 tone ≥ 4.5:1（审计 3.07 / 3.33 / 3.91 不达）')
  const TONES = {
    version: 1,
    blocks: [['Card', { title: '状态' },
      ['Row', { gap: 's' },
        ['Badge', { tone: 'success' }, '成功'],
        ['Badge', { tone: 'warning' }, '警告'],
        ['Badge', { tone: 'danger' }, '危险'],
        ['Badge', { tone: 'accent' }, '强调'],
        ['Badge', { tone: 'neutral' }, '中性']]]],
  }
  await open()
  await P((args) => window.__probe.panel(args, 720), TONES)
  await page.waitForSelector('#probe-panel .blk-badge', { timeout: 8000 })
  await frame(page)
  {
    const r = await P(() => [...document.querySelectorAll('#probe-panel .blk-badge')].map((b) => ({
      tone: b.getAttribute('data-tone'),
      ratio: +contrastOf(b).toFixed(2),
    })))
    console.log('     · ' + JSON.stringify(r))
    check('F6 浅色徽标全部 ≥ 4.5:1（success/warning/danger 是审计点名的三档）',
      r.every((x) => x.ratio >= 4.5), JSON.stringify(r.filter((x) => x.ratio < 4.5)))
    await shot('f6-badges-720-paper', '#probe-panel')
  }

  check('G 页面无 console 报错 / pageerror', errs.length === 0, errs.join(' | ').slice(0, 400))

  console.log('')
  if (fails.length) {
    console.log(`[e2e:skin-blocks] ${fails.length} 条失败：`)
    for (const f of fails) console.log('  - ' + f)
    process.exitCode = 1
  } else {
    console.log('[e2e:skin-blocks] 全部通过')
    process.exitCode = 0
  }
} catch (e) {
  console.error(`[e2e:skin-blocks] ${e?.name === 'ProbePrecondition' ? '前置不满足' : '运行失败'}：${e?.message ?? e}`)
  process.exitCode = e?.exitCode ?? 2
} finally {
  try { await browser?.close() } catch { /* 已关闭 */ }
  cleanup()
}
