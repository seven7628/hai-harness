#!/usr/bin/env node
// UI 积木（`render_ui` 块树，S1 只读）浏览器回归。
//
// 钉的是**块树的整条渲染链路**与三条降级红线（docs/agentic-ui/40-blocks.md §8）：
//   ① Card[Row[KeyValue,Alert]] 真渲染成原生块（**不落到 `<pre>`**）且结构/文案逐字正确；
//   ② 字符串子节点 = 正文（§2 的糖：省掉 Text 包装）；
//   ③ 未知类型 → `<details>` + 「未支持的块：X」chip + 原始 payload（**绝不空白**）；
//   ④ props 非法 → 该块 fallback 纯文本，**兄弟块照常**；整树结构坏了 → 整块代码块（S-9）；
//   ⑤ 窄容器（≤560px）Row 自动折列（container query，按自身宽度判）；
//   ⑥ 设计 token 生效（改 `--paper-2` 卡面跟着变 —— 取 computed style，不是断言 class 名）；
//   ⑦ 只读面（子智能体转录/任务结果/文件预览）渲染成**代码块**，判据复用 Narrative 的
//      `widgetInteractive`（不新造开关）；
//   ⑧ 无障碍（2026-12 复核 B3）：每个块根都由 registry 的 `a11y` 统一展开 —— role 与
//      `data-a11y` 一致；**没有 role 的块根必须显式 `data-a11y="none"`**（正文块 / 降级块
//      「刻意无角色」，而不是「忘了给」）；Alert(level=error) 必须是 role=alert；
//   ⑨ 页面无 console 报错。
//
// S2 追加（数据型原语 + 预设）：
//   ⑩ Table 的排序/筛选**真的改变 DOM**（不是只画了个按钮）、>50 行分页每页 20；
//   ⑪ Tabs 本地切换（不持久、不回传）；⑫ Image 的 alt 进可访问名；⑬ Code 高亮不崩；
//   ⑭ 4 个预设各渲染一次（且**不是**以「未支持的块」形态出现 —— 预设是糖，展开成原语）；
//   ⑮ 560px 窄容器：Row 仍折列、KeyValue(layout=grid) 折成 2 列。
//
// 探针页（临时目录，跑完删除）= 真 `Narrative` + 真 store + 真 `index.css` + 真
// `RenderUiPanel`/`BlockTree`。唯一的假东西是 `window.desktop`（同 verify_hai_ui.mjs：
// 它只转发事件，不模拟 agent 行为；所有事件由测试**显式**送出，没有 sleep/轮询猜时序）。
//
// 用法：cd desktop/app && npm run e2e:blocks
// 退出码：全通过 0；断言失败 1；前置不满足（端口/编译/Chrome）2 —— 契约见 e2e/_serve.mjs。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { freePort, ProbePrecondition, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = await freePort()
const PROBE_DIR = path.join(__dirname, `_blocksprobe_run_${process.pid}`)
const PROBE_MARKER = '<title>blocks probe</title>'
const CHANNEL = 'chrome'
const PROBE_URL = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`

// ── 探针页 ──────────────────────────────────────────────────────────────────
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(
  path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="paper"><head><meta charset="utf-8">'
    + '<title>blocks probe</title></head>'
    + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>',
)

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
// 探针页：真 Narrative（主会话 + 只读面两棵树，同一个 store）+ 真 RenderUiPanel + 真 index.css。
// ⚠️ window.desktop 必须在任何 src 模块求值之前摆好（桥在模块求值时一次性消费它）。
import '../../src/index.css'

const SID = 'probe-s1'
const WS = '/mock/blocks'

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

// 独立的 RenderUiPanel 渲染点：宽度/参数/作用域都由测试给（⑤⑥ 的观测面）。
let panelSet: (p: { args: string; interactive: boolean; width: number }) => void = () => {}
function PanelProbe() {
  const [p, set] = useState({ args: '', interactive: true, width: 720 })
  panelSet = set
  return (
    <div id="probe-panel" style={{ width: p.width + 'px' }}>
      <RenderUiPanel args={p.args} interactive={p.interactive} blockId="probe-block" />
    </div>
  )
}

function App() {
  return (
    <HostPanelsProvider>
      {/* density="detailed"：工具行直接铺在时间线上（简洁档把一轮的工作折成一行，
          探针不该为了看块树先去点一次折叠）。 */}
      <div id="probe-transcript" style={{ width: '1180px' }}>
        <Narrative widgetInteractive density="detailed" />
      </div>
      {/* 只读面：同一批块、同一个 store，作用域是只读（= AgentSessionView / TaskCard 的调用形态）。 */}
      <div id="probe-ro" style={{ width: '1180px' }}>
        <Narrative widgetInteractive={false} density="detailed" />
      </div>
      <PanelProbe />
    </HostPanelsProvider>
  )
}

createRoot(document.getElementById('root')!).render(<App />)

// ── 测试面 ──────────────────────────────────────────────────────────────────
let seq = 0
const w = window as any
w.__probe = {
  sid: SID,
  store: useAppStore,
  // 一次 render_ui 工具调用：start → end（真事件形状，见 store 的 tool_run_start/tool_run_end）。
  call: (args: object, opts: { id?: string; error?: boolean } = {}) => {
    const id = opts.id ?? 'ui-' + ++seq
    const run = 'run-' + id
    dispatchEvent({ event_type: 'tool_run_start', session_id: SID, run_id: run, id, name: 'render_ui', arguments: JSON.stringify(args) } as any)
    dispatchEvent({ event_type: 'tool_run_end', session_id: SID, run_id: run, id, name: 'render_ui', result: opts.error ? 'rejected' : 'rendered', is_error: !!opts.error } as any)
    return id
  },
  panel: (args: object, opts: { interactive?: boolean; width?: number; raw?: string } = {}) => {
    panelSet({ args: opts.raw ?? JSON.stringify(args), interactive: opts.interactive !== false, width: opts.width ?? 720 })
  },
  blocks: () => useAppStore.getState().blocks.map((b: any) => ({ id: b.id, kind: b.kind, name: b.name, args: b.args })),
  setTheme: (t: string) => document.documentElement.setAttribute('data-theme', t),
  token: (name: string) => getComputedStyle(document.documentElement).getPropertyValue(name).trim(),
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
  if (cond) console.log(`  ✅ ${label}`)
  else {
    fails.push(label)
    console.log(`  ❌ ${label}${detail ? ' —— ' + detail : ''}`)
  }
}

// 每帧两次 rAF = 浏览器真的画过一帧（渲染屏障，不是 sleep）。
const frame = (page) =>
  page.evaluate(() => new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r))))

// 断言用的三张树（与 testdata/blocks 的主形态同源，但这里是**渲染**路径）。
const MAIN = {
  version: 1,
  blocks: [
    ['Card', { title: '今日概况', subtitle: '近 24 小时' },
      ['Row', { gap: 'm' },
        ['KeyValue', { items: [['QPS', '6.2k'], ['命中率', '85%'], ['P95', '42ms']] }],
        ['Alert', { level: 'warn' }, '缓存命中率比昨天下降 4%']]],
  ],
}
const STRING_BODY = {
  version: 1,
  blocks: [['Card', { title: '结论' }, '一句话结论。', ['Heading', { level: 3 }, '小节标题']]],
}
// 真正不存在的类型（S2 的 16 个原语 + 4 个预设之外；图表明确不做 → 产物）。
const UNKNOWN = { version: 1, blocks: [['Card', { title: '混合' }, ['Chart', { type: 'bar' }], ['Text', {}, '仍然在']]] }
const BAD_PROPS = { version: 1, blocks: [['Card', { title: '兄弟仍在' }, ['Alert', { level: 'fatal' }, '级别写错了'], ['KeyValue', { items: [['a', 'b']] }]]] }
const BAD_SHAPE = { version: 1, blocks: [['Card', {}, 42]] }
// 只为一件事存在：Alert(level=error) 的 role=alert（S7 —— 此前只有代码侧证据）。
const ALERT_ERROR = { version: 1, blocks: [['Card', { title: '故障' }, ['Alert', { level: 'error', title: '接口挂了' }, '重试 3 次均失败']]] }
// 16 个原语各一次（B3 的覆盖面：每个块根都必须被 a11y 展开过，正文块必须是「刻意无角色」）。
const A11Y_ALL = {
  version: 1,
  blocks: [
    ['Card', { title: '全量' },
      ['Column', {},
        ['Heading', { level: 2 }, '小节'],
        ['Text', {}, '一段正文'],
        ['Row', { gap: 's' }, ['Badge', { tone: 'success' }, 'ok'], ['Divider']],
        ['KeyValue', { items: [['QPS', '6.2k']] }],
        ['Alert', { level: 'error' }, '炸了'],
        ['Table', { cols: [['a', 'A'], ['b', 'B']], rows: [['1', '2']], caption: '全量表' }],
        ['List', { ordered: true, items: [['一'], ['二', '细节']] }],
        ['Code', { language: 'go', code: 'func main() {}' }],
        ['Image', { src: 'https://example.com/a11y.png', alt: '示意图' }],
        ['Tabs', {}, ['Tab', { label: 'A' }, '正文 A'], ['Tab', { label: 'B' }, '正文 B']],
        ['Progress', { value: 42, label: '完成度' }]]],
  ],
}

// ── S2 的断言树 ────────────────────────────────────────────────────────────
const TABLE = {
  version: 1,
  blocks: [
    ['Card', { title: '日志' },
      ['Table', {
        cols: [['t', '时间'], ['lv', '级别']],
        rows: [['09:13', 'INFO'], ['09:12', 'ERROR'], ['09:15', 'WARN']],
        sortable: true,
        filter: true,
        caption: '事件表',
      }]],
  ],
}
// 51 行 → >50 触发分页（每页 20）。
const BIG_TABLE = {
  version: 1,
  blocks: [['Table', {
    cols: [['n', '序号']],
    rows: Array.from({ length: 51 }, (_, i) => [String(i + 1).padStart(2, '0')]),
    sortable: true,
  }]],
}
const TABS = {
  version: 1,
  blocks: [['Card', { title: '方案' }, ['Tabs', {},
    ['Tab', { label: '方案 A' }, '内容 A'],
    ['Tab', { label: '方案 B' }, '内容 B']]]],
}
const IMAGE = { version: 1, blocks: [['Card', { title: '图' }, ['Image', { src: 'https://example.com/probe.png', alt: '架构示意图' }]]] }
const CODE = { version: 1, blocks: [['Card', { title: '代码' }, ['Code', { language: 'go', code: 'func main() {\n\tprintln(1)\n}' }]]] }
const GRID = { version: 1, blocks: [['KeyValue', { items: [['QPS', '6.2k'], ['命中率', '85%'], ['P95', '42ms'], ['错误率', '0.3%']], layout: 'grid' }]] }
// 4 个预设各一次（展开后是 Card/KeyValue/Table/Row/List —— 屏幕上不该出现「未支持的块」）。
const PRESETS = {
  version: 1,
  blocks: [
    ['KpiCard', { title: '今日', stats: [['QPS', '6.2k'], ['P95', '42ms']] }],
    ['LogTable', { title: '日志', cols: [['t', '时间']], rows: [['09:12']] }],
    ['Compare', { title: '取舍', items: [['A', '甲'], ['B', '乙']] }],
    ['Steps', { title: '步骤', steps: [['第一步', '先做 A'], ['第二步']] }],
  ],
}

let browser
try {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:blocks', child: server })
  try {
    browser = await chromium.launch({ headless: true, channel: CHANNEL })
  } catch (e) {
    throw new ProbePrecondition(
      `无法启动 Chrome（channel:'${CHANNEL}'）—— 装 Chrome，或把本脚本的 launch 换成 chromium：${e?.message ?? e}`,
    )
  }
  const page = await browser.newPage({ viewport: { width: 1200, height: 1000 } })
  page.setDefaultTimeout(8000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/ERR_NAME_NOT_RESOLVED|Failed to load resource|DevTools/.test(t)) errs.push(t.slice(0, 240))
  })

  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => !!(window).__probe, null, { timeout: 30000 })
  const P = (fn, arg) => page.evaluate(fn, arg)

  // ══ ① 块树 → 原生块，且不落成代码块 ═════════════════════════════════════
  console.log('\n① Card[Row[KeyValue,Alert]] 渲染成原生块（不出现 <pre>）')
  await P((args) => window.__probe.call(args), MAIN)
  await page.waitForSelector('#probe-transcript .blk-card', { timeout: 8000 })
  await frame(page)
  {
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      const card = host.querySelector('.blk-card')
      const rows = [...host.querySelectorAll('.blk-kv-row')].map((n) => (n.textContent ?? '').trim())
      const alert = host.querySelector('.blk-alert')
      return {
        cards: host.querySelectorAll('.blk-card').length,
        rows: host.querySelectorAll('.blk-row').length,
        kv: rows,
        title: (host.querySelector('.blk-card-title')?.textContent ?? '').trim(),
        subtitle: (host.querySelector('.blk-card-sub')?.textContent ?? '').trim(),
        alertLevel: alert?.getAttribute('data-level'),
        alertRole: alert?.getAttribute('role'),
        alertText: (host.querySelector('.blk-alert-b')?.textContent ?? '').trim(),
        pre: host.querySelectorAll('.blk-tree pre, .blk-tree .codeblock').length,
        treeId: card?.closest('.blk-tree')?.getAttribute('data-block-tree') ?? '',
        cardRole: card?.getAttribute('role'),
        kvTag: host.querySelector('.blk-kv')?.tagName,
        dt: host.querySelectorAll('.blk-kv dt').length,
      }
    })
    check('渲染出 1 个 Card + 1 个 Row', r.cards === 1 && r.rows === 1, JSON.stringify([r.cards, r.rows]))
    check('KeyValue 的 3 行逐字来自声明', r.kv.length === 3 && r.kv[0] === 'QPS6.2k' && r.kv[2] === 'P9542ms', JSON.stringify(r.kv))
    check('Card 的 title/subtitle 来自 props', r.title === '今日概况' && r.subtitle === '近 24 小时', JSON.stringify([r.title, r.subtitle]))
    check('Alert 的字符串子节点渲染成正文', r.alertText === '缓存命中率比昨天下降 4%', JSON.stringify(r.alertText))
    check('Alert(level=warn) 用 role=status；error 才用 alert', r.alertLevel === 'warn' && r.alertRole === 'status', JSON.stringify([r.alertLevel, r.alertRole]))
    check('块树里没有 <pre>/codeblock（没有悄悄降级成代码块）', r.pre === 0, String(r.pre))
    check('每块都有 role + 语义标签（Card=group、KeyValue=<dl> + dt）', r.cardRole === 'group' && r.kvTag === 'DL' && r.dt === 3, JSON.stringify([r.cardRole, r.kvTag, r.dt]))
    check('块树实例 id 形状 = bt-<8hex>（S3 的动作消息要指向它）', /^bt-[0-9a-f]{8}$/.test(r.treeId), r.treeId)
  }

  // ══ ①-b Alert(level=error) → role="alert"（S7）════════════════════════════
  console.log('\n①-b Alert(level=error) 用 role="alert"（读屏立刻播报）')
  await P((args) => window.__probe.call(args, { id: 'ui-alert-error' }), ALERT_ERROR)
  await frame(page)
  {
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      const el = host ? [...host.querySelectorAll('.blk-alert')].pop() : null
      return {
        level: el?.getAttribute('data-level') ?? null,
        role: el?.getAttribute('role') ?? null,
        a11y: el?.getAttribute('data-a11y') ?? null,
        title: (el?.querySelector('.blk-alert-t')?.textContent ?? '').trim(),
      }
    })
    check(
      'Alert(level=error) → role="alert"（warn/info 是 status）',
      r.level === 'error' && r.role === 'alert' && r.a11y === 'alert',
      JSON.stringify(r),
    )
  }

  // ══ ② 字符串子节点 = 正文（§2 的糖）═════════════════════════════════════
  console.log('\n② 字符串子节点变成正文（不必包一层 Text）')
  await P((args) => window.__probe.call(args, { id: 'ui-string' }), STRING_BODY)
  await frame(page)
  {
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      const cards = [...host.querySelectorAll('.blk-card')]
      const card = cards[cards.length - 1]
      return {
        body: (card?.querySelector('.blk-text')?.textContent ?? '').trim(),
        heading: (card?.querySelector('.blk-h')?.textContent ?? '').trim(),
        texts: card?.querySelectorAll('.blk-text').length,
        headings: card?.querySelectorAll('.blk-h').length,
      }
    })
    check('Card 的字符串子节点渲染成一段正文', r.body === '一句话结论。', JSON.stringify(r.body))
    check('Heading 的字符串子节点也是正文', r.heading === '小节标题', JSON.stringify(r.heading))
    check('正文与标题各占一个元素（不是拼成一段）', r.texts === 1 && r.headings === 1 && !r.body.includes('小节标题'), JSON.stringify([r.texts, r.headings]))
  }

  // ══ ②-b 无障碍契约：role 由 a11y 统一展开，无角色必须显式宣告 ═════════════
  //
  // 2026-12 复核 B3：修前 registry 的 a11y 是**死契约**（9 处定义、零读取），role 全在
  // render 里手写，Text 探针实测 `tag=div role=null`。修后每个块根都带 `data-a11y`
  // （= role，或 "none" 表示「刻意无角色」）—— 这条断言遍历**整棵树**，不点名具体块。
  console.log('\n②-b 无障碍：每个块根的 role 与 data-a11y 一致；无角色必须 data-a11y="none"')
  {
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      if (!host) return { error: 'no host' }
      // 块根 = 16 个原语的根类 + 两条降级根（details/fallback）。正文串也是 `.blk-text`。
      const ROOTS =
        '.blk-card,.blk-row,.blk-col,.blk-text,.blk-h,.blk-badge,.blk-hr,.blk-kv,.blk-alert,.blk-fallback,.blk-unsupported,' +
        '.blk-table-wrap,.blk-list,.blk-code,.blk-img,.blk-tabs,.blk-tabpane,.blk-progress'
      const roots = [...host.querySelectorAll(ROOTS)]
      const missing = roots.filter((n) => !n.hasAttribute('data-a11y')).map((n) => n.className)
      const drift = roots
        .filter((n) => (n.getAttribute('role') ?? 'none') !== n.getAttribute('data-a11y'))
        .map((n) => `${n.className}: role=${n.getAttribute('role')} data-a11y=${n.getAttribute('data-a11y')}`)
      const noRole = roots.filter((n) => !n.getAttribute('role'))
      const undeclared = noRole.filter((n) => n.getAttribute('data-a11y') !== 'none').map((n) => n.className)
      const textEl = host.querySelector('.blk-text')
      return {
        n: roots.length,
        missing,
        drift,
        noRole: noRole.length,
        undeclared,
        textTag: textEl?.tagName ?? null,
        textRole: textEl?.getAttribute('role') ?? null,
        textA11y: textEl?.getAttribute('data-a11y') ?? null,
      }
    })
    check('块树里找得到块根（遍历不是空集）', !r.error && r.n >= 4, JSON.stringify(r))
    check('每个块根都被 a11y 展开过（缺 data-a11y = 声明没进渲染层）', r.missing?.length === 0, JSON.stringify(r.missing))
    check('role 与 data-a11y 一致（一处定义，不会两套）', r.drift?.length === 0, JSON.stringify(r.drift))
    check('没有 role 的块根必须显式 data-a11y="none"', r.undeclared?.length === 0 && r.noRole > 0, JSON.stringify(r))
    check('正文块（.blk-text）role 为 null 且宣告 data-a11y="none"', r.textRole === null && r.textA11y === 'none', JSON.stringify(r))
  }
  {
    // 16 个原语各渲染一次：每个块根都要声明（role 或 none），且声明被展开到 DOM。
    await P((args) => window.__probe.panel(args, { width: 720 }), A11Y_ALL)
    await page.waitForSelector('#probe-panel .blk-col', { timeout: 8000 })
    await frame(page)
    const r = await P(() => {
      const p = document.getElementById('probe-panel')
      const got = (sel) => {
        const el = p.querySelector(sel)
        return el ? { role: el.getAttribute('role'), a11y: el.getAttribute('data-a11y'), tag: el.tagName } : null
      }
      return {
        card: got('.blk-card'), row: got('.blk-row'), col: got('.blk-col'), h: got('.blk-h'),
        text: got('.blk-text'), badge: got('.blk-badge'), hr: got('.blk-hr'),
        kv: got('.blk-kv'), alert: got('.blk-alert'),
        table: got('.blk-table-wrap'), list: got('.blk-list'), code: got('.blk-code'),
        img: got('.blk-img'), tabs: got('.blk-tabs'), tab: got('.blk-tabpane'), progress: got('.blk-progress'),
      }
    })
    const missing = Object.entries(r).filter(([, v]) => !v || !v.a11y).map(([k]) => k)
    const drift = Object.entries(r).filter(([, v]) => v && (v.role ?? 'none') !== v.a11y).map(([k, v]) => `${k}:${v.role}/${v.a11y}`)
    check('16 个原语的块根都有 data-a11y（没有块逃过 a11y 展开）', missing.length === 0, JSON.stringify(missing))
    check('16 个原语的 role 与 data-a11y 一一一致', drift.length === 0, JSON.stringify(drift))
    check(
      'Progress 的 aria-valuenow 来自 a11y 声明；Image 的块根刻意无角色（名字来自 <img alt>）',
      r.progress?.role === 'progressbar' && r.img?.role === null && r.img?.a11y === 'none' &&
        (await P(() => document.querySelector('#probe-panel .blk-progress')?.getAttribute('aria-valuenow'))) === '42' &&
        (await P(() => document.querySelector('#probe-panel .blk-img img')?.getAttribute('alt'))) === '示意图',
      JSON.stringify([r.progress, r.img]),
    )
    check('Text 块 role 为 null 且 data-a11y="none"（正文刻意无角色）', r.text?.role === null && r.text?.a11y === 'none', JSON.stringify(r.text))
    check('KeyValue 的可访问名是「键值表」（a11y 的 label 走到了 DOM）', r.kv?.role === 'group' && (await P(() => document.querySelector('#probe-panel .blk-kv')?.getAttribute('aria-label'))) === '键值表', JSON.stringify(r.kv))
  }

  // ══ ③ 未知类型：details + chip，绝不空白 ═════════════════════════════════
  console.log('\n③ 未知类型（Chart）→ <details> + chip + 原始 payload')
  await P((args) => window.__probe.call(args, { id: 'ui-unknown' }), UNKNOWN)
  await frame(page)
  {
    // null 容忍：这一段的失败形态就是「details 根本没渲染」，若用 `host.querySelectorAll`
    // 直呼，删掉未知类型分支时抛的是 `page.evaluate: Cannot read properties of null`——
    // 一个**看不清是哪条契约**的 TypeError，而不是「未知类型应渲染成 details」（S6）。
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      const all = host ? host.querySelectorAll('details.blk-unsupported') : null
      const d = all ? [...all].pop() : null
      return {
        hasHost: !!host,
        n: all ? all.length : 0,
        chip: (d?.querySelector('.blk-chip')?.textContent ?? '').trim(),
        raw: (d?.querySelector('.blk-raw')?.textContent ?? '').trim(),
        summary: (d?.querySelector('summary')?.textContent ?? '').trim(),
        siblingText: (host?.textContent ?? '').includes('仍然在'),
      }
    })
    check('未知类型应渲染成 details（不是空白、不是整棵崩掉）', r.hasHost && r.n === 1, JSON.stringify(r))
    check('chip 写着「未支持的块：Chart」', r.chip.includes('未支持的块') && r.chip.includes('Chart'), r.chip)
    check('details 里有原始 payload（可展开核对）', r.raw.includes('"Chart"') && r.raw.includes('bar'), r.raw.slice(0, 80))
    check('同一棵树里的兄弟块照常渲染', r.siblingText === true)
  }

  // ══ ④ props 非法 → fallback 纯文本；结构坏了 → 整块代码块 ═════════════════
  console.log('\n④ props 非法降级为纯文本（兄弟块仍在）；结构坏了整块降级为代码块')
  await P((args) => window.__probe.call(args, { id: 'ui-badprops' }), BAD_PROPS)
  await frame(page)
  {
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      const fb = [...host.querySelectorAll('.blk-fallback')].pop()
      return {
        fb: host.querySelectorAll('.blk-fallback').length,
        text: (fb?.querySelector('.blk-fallback-text')?.textContent ?? '').trim(),
        code: fb?.getAttribute('data-code'),
        siblingKv: [...host.querySelectorAll('.blk-kv')].some((n) => (n.textContent ?? '').includes('ab')),
        siblingCard: (host.textContent ?? '').includes('兄弟仍在'),
      }
    })
    check('props 非法的块降级成纯文本（带错误码，不是空白）', r.fb === 1 && r.code === 'props_invalid', JSON.stringify([r.fb, r.code]))
    check('fallback 文案说清它本来是 Alert + 原文', r.text.includes('[fatal]') && r.text.includes('级别写错了'), r.text)
    check('兄弟块照常渲染（KeyValue + Card 标题都在）', r.siblingKv === true && r.siblingCard === true)
  }
  await P((args) => window.__probe.call(args, { id: 'ui-badshape' }), BAD_SHAPE)
  await frame(page)
  {
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      const bad = [...host.querySelectorAll('[data-render-ui="codeblock"]')].pop()
      return {
        n: host.querySelectorAll('[data-render-ui="codeblock"]').length,
        note: (bad?.querySelector('.ru-note')?.textContent ?? '').trim(),
        pre: (bad?.querySelector('pre')?.textContent ?? '').trim(),
      }
    })
    check('结构坏了（子节点是数字）→ 整块降级为代码块（S-9 规则）', r.n === 1 && r.pre.includes('"blocks"'), JSON.stringify([r.n, r.pre.slice(0, 40)]))
    check('代码块上有一行可读原因（错误码 + 文案）', r.note.includes('bad_shape') && r.note.includes('块树格式有误'), r.note)
  }

  // ══ ⑤ 窄容器折列（container query）═════════════════════════════════════
  console.log('\n⑤ 窄容器（≤560px）Row 自动折列')
  await P((args) => window.__probe.panel(args, { width: 720 }), MAIN)
  await page.waitForSelector('#probe-panel .blk-row', { timeout: 8000 })
  await frame(page)
  {
    const wide = await P(() => getComputedStyle(document.querySelector('#probe-panel .blk-row')).flexDirection)
    check('宽容器（720px）里 Row 是横排', wide === 'row', wide)
    await P((args) => window.__probe.panel(args, { width: 420 }), MAIN)
    await frame(page)
    await frame(page)
    const narrow = await P(() => getComputedStyle(document.querySelector('#probe-panel .blk-row')).flexDirection)
    check('窄容器（420px）里 Row 折成列', narrow === 'column', narrow)
    await P(() => window.__probe.panel({ version: 1, blocks: [['Card', { title: '复位' }]] }, { width: 720 }))
    await frame(page)
  }

  // ══ ⑥ 设计 token 生效（computed style，不是 class 名）════════════════════
  console.log('\n⑥ 设计 token：改 --paper-2，卡面跟着变；圆角/字体/动效来自 token')
  await P((args) => window.__probe.panel(args, { width: 720 }), MAIN)
  await page.waitForSelector('#probe-panel .blk-card', { timeout: 8000 })
  await frame(page)
  {
    const r = await P(() => {
      const card = document.querySelector('#probe-panel .blk-card')
      const cs = getComputedStyle(card)
      const before = cs.backgroundColor
      const beforeRadius = cs.borderTopLeftRadius
      const beforeFont = cs.fontFamily
      // 哨兵色：只有真的吃 --paper-2 才会变（硬编码的颜色不会）。
      document.documentElement.style.setProperty('--paper-2', 'rgb(1, 2, 3)')
      const after = getComputedStyle(card).backgroundColor
      document.documentElement.style.removeProperty('--paper-2')
      const summary = document.querySelector('#probe-panel .blk-kv-v')
      return {
        before,
        after,
        radius: beforeRadius,
        font: beforeFont,
        summaryFont: getComputedStyle(summary).fontFamily,
        treeGap: getComputedStyle(document.querySelector('#probe-panel .blk-tree')).gap,
      }
    })
    check('卡面颜色由 --paper-2 决定（改 token → computed 颜色跟着变）', r.after === 'rgb(1, 2, 3)' && r.before !== r.after, JSON.stringify([r.before, r.after]))
    check('圆角是 12px 这一档（三档 8/10/12，不漂）', r.radius === '12px', r.radius)
    check('字体来自 --font-ui / --font-mono（KeyValue 的值是等宽）', r.font.includes('IBM Plex Sans') && r.summaryFont.includes('IBM Plex Mono'), JSON.stringify([r.font, r.summaryFont]))
  }

  // ══ ⑦ 只读面 → 代码块 ═══════════════════════════════════════════════════
  console.log('\n⑦ 只读面（widgetInteractive=false：子智能体转录 / 任务结果 / 文件预览）渲染成代码块')
  {
    const r = await P(() => {
      const ro = document.getElementById('probe-ro')
      return {
        pre: ro.querySelectorAll('pre').length,
        tree: ro.querySelectorAll('.blk-tree').length,
        hasJson: (ro.textContent ?? '').includes('"blocks"'),
        note: (ro.querySelector('.ru-note')?.textContent ?? '').trim(),
      }
    })
    check('只读面出现代码块（不是块树）', r.pre >= 1 && r.tree === 0, JSON.stringify([r.pre, r.tree]))
    check('代码块里是原始声明（读者能核对，不是空白）', r.hasJson === true)
    check('只读面写明原因（不假装渲染成功）', r.note.includes('只读面'), r.note)
  }
  {
    // 面板级只读：同一条路径（RenderUiPanel 的 interactive=false）。
    await P((args) => window.__probe.panel(args, { width: 720, interactive: false }), MAIN)
    await frame(page)
    const r = await P(() => {
      const p = document.getElementById('probe-panel')
      return { pre: p.querySelectorAll('pre').length, tree: p.querySelectorAll('.blk-tree').length }
    })
    check('RenderUiPanel(interactive=false) 也走代码块', r.pre === 1 && r.tree === 0, JSON.stringify(r))
  }


  // ══ ⑩ Table：排序 / 筛选**真的改变 DOM**；>50 行分页每页 20 ═══════════════
  console.log('\n⑩ Table 排序/筛选真的改变 DOM（不是只画了个按钮）；>50 行分页')
  await P((args) => window.__probe.panel(args, { width: 720 }), TABLE)
  await page.waitForSelector('#probe-panel .blk-table tbody tr', { timeout: 8000 })
  await frame(page)
  {
    const rows = () =>
      P(() => [...document.querySelectorAll('#probe-panel .blk-table tbody tr')].map((tr) => (tr.textContent ?? '').trim()))
    const before = await rows()
    check('初始行序 = 声明顺序', before.join('|') === '09:13INFO|09:12ERROR|09:15WARN', JSON.stringify(before))
    const thBtns = await P(() => ({
      th: document.querySelectorAll('#probe-panel .blk-table th').length,
      btn: document.querySelectorAll('#probe-panel .blk-table th button').length,
      html: document.querySelector('#probe-panel .blk-table thead')?.outerHTML?.slice(0, 300) ?? '',
    }))
    check('每个表头都是 <button>（可聚焦、回车/空格可点）', thBtns.th === 2 && thBtns.btn === 2, JSON.stringify(thBtns))
    check('caption 在（表必须有名字）', (await P(() => document.querySelector('#probe-panel .blk-table caption')?.textContent?.trim())) === '事件表')

    await page.click('#probe-panel .blk-table th .blk-th-btn')
    await frame(page)
    const asc = await rows()
    check('点表头后行序**真的变了**（升序，09:12 排第一）', asc[0] === '09:12ERROR' && asc.join('|') !== before.join('|'), JSON.stringify(asc))
    check('aria-sort 说真话（ascending）', (await P(() => document.querySelector('#probe-panel .blk-table th')?.getAttribute('aria-sort'))) === 'ascending')
    await page.click('#probe-panel .blk-table th .blk-th-btn')
    await frame(page)
    const desc = await rows()
    check('再点一次 → 降序（09:15 排第一）', desc[0] === '09:15WARN', JSON.stringify(desc))

    await page.fill('#probe-panel .blk-filter', 'ERROR')
    await frame(page)
    await frame(page)
    const filtered = await rows()
    check('筛选**真的收窄了行**（只剩 ERROR 那条）', filtered.length === 1 && filtered[0].includes('ERROR'), JSON.stringify(filtered))
    await page.fill('#probe-panel .blk-filter', '')
    await frame(page)
    check('清空筛选后行回来', (await rows()).length === 3)
  }
  {
    // >50 行 → 分页，每页 20（51 行 = 3 页）。
    await P((args) => window.__probe.panel(args, { width: 720 }), BIG_TABLE)
    await page.waitForSelector('#probe-panel .blk-table tbody tr', { timeout: 8000 })
    await frame(page)
    const page0 = await P(() => ({
      rows: document.querySelectorAll('#probe-panel .blk-table tbody tr').length,
      first: (document.querySelector('#probe-panel .blk-table tbody tr')?.textContent ?? '').trim(),
      info: (document.querySelector('#probe-panel .blk-page-info')?.textContent ?? '').trim(),
    }))
    check('51 行 → 每页 20 行（不是一次铺完）', page0.rows === 20 && page0.first === '01', JSON.stringify(page0))
    check('分页文案说明第几页（第 1/3 页）', page0.info.includes('1/3'), page0.info)
    await page.click('#probe-panel .blk-page-btn:last-of-type')
    await frame(page)
    const page1 = await P(() => ({
      first: (document.querySelector('#probe-panel .blk-table tbody tr')?.textContent ?? '').trim(),
      info: (document.querySelector('#probe-panel .blk-page-info')?.textContent ?? '').trim(),
    }))
    check('翻页后**内容真的换了**（第 2 页第一行 = 21）', page1.first === '21' && page1.info.includes('2/3'), JSON.stringify(page1))
  }

  // ══ ⑪ Tabs：本地切换（不持久、不回传）════════════════════════════════════
  console.log('\n⑪ Tabs 本地切换（选中态只在本地）')
  await P((args) => window.__probe.panel(args, { width: 720 }), TABS)
  await page.waitForSelector('#probe-panel .blk-tablist button', { timeout: 8000 })
  await frame(page)
  {
    const state = () =>
      P(() => {
        const panes = [...document.querySelectorAll('#probe-panel .blk-tabwrap')]
        const tabs = [...document.querySelectorAll('#probe-panel .blk-tablist button')]
        return {
          panes: panes.map((p) => ({ hidden: p.hasAttribute('hidden'), text: (p.textContent ?? '').trim(), a11y: p.getAttribute('data-a11y'), role: p.getAttribute('role') })),
          tabs: tabs.map((t) => ({ sel: t.getAttribute('aria-selected'), text: (t.textContent ?? '').trim() })),
          tablist: document.querySelector('#probe-panel .blk-tablist')?.getAttribute('role'),
        }
      })
    const s0 = await state()
    check('两个页签、两块面板都在', s0.tabs.length === 2 && s0.panes.length === 2, JSON.stringify(s0))
    check('初始选中第一个（aria-selected=true），第二个面板 hidden', s0.tabs[0].sel === 'true' && s0.tabs[1].sel === 'false' && !s0.panes[0].hidden && s0.panes[1].hidden, JSON.stringify(s0))
    const tabPaneA11y = await P(() => document.querySelector('#probe-panel .blk-tabpane')?.getAttribute('data-a11y'))
    check(
      'Tabs 内部是 role=tablist / tab；面板 wrapper 是 role=tabpanel（Tab 自身刻意无角色）',
      s0.tablist === 'tablist' && s0.panes[0].role === 'tabpanel' && tabPaneA11y === 'none',
      JSON.stringify({ ...s0, tabPaneA11y }),
    )

    await page.click('#probe-panel .blk-tablist button:nth-child(2)')
    await frame(page)
    const s1 = await state()
    check('点第二个页签后**内容真的换了**（面板可见性翻转）', s1.tabs[1].sel === 'true' && s1.panes[0].hidden && !s1.panes[1].hidden && s1.panes[1].text === '内容 B', JSON.stringify(s1))
  }

  // ══ ⑫ Image：alt 进可访问名 ══════════════════════════════════════════════
  console.log('\n⑫ Image 的 alt 是可访问名（读屏念的是人话）')
  await P((args) => window.__probe.panel(args, { width: 720 }), IMAGE)
  await page.waitForSelector('#probe-panel .blk-img img', { timeout: 8000 })
  await frame(page)
  {
    const alt = await P(() => document.querySelector('#probe-panel .blk-img img')?.getAttribute('alt'))
    check('<img alt> 逐字来自 props.alt', alt === '架构示意图', String(alt))
    // 真正的验收：**可访问名**（Playwright 按 ARIA 计算，不是看属性存在）。
    const named = await page.locator('#probe-panel').getByRole('img', { name: '架构示意图' }).count()
    check('可访问名 = alt（getByRole 数得到 1 个）', named === 1, String(named))
    check('块根刻意无角色（不叠第二层 img，避免读屏念两遍）', (await P(() => document.querySelector('#probe-panel .blk-img')?.getAttribute('data-a11y'))) === 'none')
  }

  // ══ ⑬ Code：复用 markdown 的高亮，不崩 ════════════════════════════════════
  console.log('\n⑬ Code 高亮复用 markdown 的 CodeBlock（不崩、原文在）')
  await P((args) => window.__probe.panel(args, { width: 720 }), CODE)
  await page.waitForSelector('#probe-panel .blk-code .codeblock', { timeout: 8000 })
  await frame(page)
  {
    const r = await P(() => {
      const cb = document.querySelector('#probe-panel .blk-code .codeblock')
      return {
        hasCode: (cb?.textContent ?? '').includes('func main()'),
        lang: (cb?.querySelector('.cb-lang')?.textContent ?? '').trim(),
        copy: !!cb?.querySelector('.cb-copy'),
        plainOrHighlighted: !!cb?.querySelector('.cb-body'),
      }
    })
    check('Code 块渲染成 codeblock（不是空白/不是整块降级）', r.hasCode && r.plainOrHighlighted, JSON.stringify(r))
    check('语言标签来自 props.language', r.lang === 'go', r.lang)
    check('复制按钮在（复用 CodeBlock 的既有能力）', r.copy === true)
  }

  // ══ ⑭ 4 个预设各渲染一次：展开成原语，不是「未支持的块」══════════════════════
  console.log('\n⑭ 4 个预设各渲染一次（预设是糖：屏幕上只有展开后的原语）')
  await P((args) => window.__probe.panel(args, { width: 720 }), PRESETS)
  await page.waitForSelector('#probe-panel .blk-tree', { timeout: 8000 })
  await frame(page)
  {
    const r = await P(() => {
      const p = document.getElementById('probe-panel')
      return {
        grid: p.querySelectorAll('.blk-kv[data-layout="grid"]').length,
        table: p.querySelectorAll('.blk-table').length,
        row: p.querySelectorAll('.blk-row').length,
        list: p.querySelectorAll('.blk-list').length,
        unsupported: p.querySelectorAll('.blk-unsupported').length,
        fallback: p.querySelectorAll('.blk-fallback').length,
        presetRoots: [...p.querySelectorAll('[data-a11y]')]
          .filter((n) => ['KpiCard', 'LogTable', 'Compare', 'Steps'].includes(n.className))
          .length,
      }
    })
    check('KpiCard → KeyValue(layout=grid)', r.grid === 1, JSON.stringify(r))
    check('LogTable → Table', r.table === 1, JSON.stringify(r))
    check('Compare → Row（方案并排）', r.row === 1, JSON.stringify(r))
    check('Steps → List', r.list === 1, JSON.stringify(r))
    check('没有任何「未支持的块」/降级块（预设全被展开成原语）', r.unsupported === 0 && r.fallback === 0, JSON.stringify(r))
  }

  // ══ ⑮ 窄容器：560px 仍折列；KPI 指标组折成 2 列 ═══════════════════════════
  console.log('\n⑮ 窄容器（≤560px）：Row 仍折列、KeyValue(grid) 折成 2 列')
  await P((args) => window.__probe.panel(args, { width: 720 }), GRID)
  await page.waitForSelector('#probe-panel .blk-kv[data-layout="grid"]', { timeout: 8000 })
  await frame(page)
  {
    const wide = await P(() => {
      const kv = document.querySelector('#probe-panel .blk-kv')
      const val = document.querySelector('#probe-panel .blk-kv-v')
      const row = document.querySelector('#probe-panel .blk-kv-row')
      return {
        cols: getComputedStyle(kv).gridTemplateColumns.split(' ').length,
        display: getComputedStyle(kv).display,
        size: getComputedStyle(val).fontSize,
        border: getComputedStyle(row).borderBottomWidth,
      }
    })
    check('720px：指标组 4 列（2-4 列这一档）', wide.cols === 4, JSON.stringify(wide))
    // 设计输入（2026-12，审计截图）：数值 20-22px、label 小字、**不画行分隔线**。
    check(
      'KPI 形态：grid 布局、数值 20-22px、无行分隔线（不是 4 行竖排的设置页）',
      wide.display === 'grid' && parseFloat(wide.size) >= 20 && parseFloat(wide.size) <= 22 && wide.border === '0px',
      JSON.stringify(wide),
    )
    await P((args) => window.__probe.panel(args, { width: 560 }), GRID)
    await frame(page)
    await frame(page)
    const narrow = await P(() => getComputedStyle(document.querySelector('#probe-panel .blk-kv')).gridTemplateColumns.split(' ').length)
    check('560px：指标组折成 2 列', narrow === 2, String(narrow))
  }
  {
    // Row 在 560px（不是只有 420px）就必须折 —— 阈值是容器宽度 ≤560。
    await P((args) => window.__probe.panel(args, { width: 560 }), MAIN)
    await page.waitForSelector('#probe-panel .blk-row', { timeout: 8000 })
    await frame(page)
    await frame(page)
    const dir = await P(() => getComputedStyle(document.querySelector('#probe-panel .blk-row')).flexDirection)
    check('560px：Row 折成列（阈值按自身宽度判）', dir === 'column', dir)
  }

  // ══ ⑨ 页面无 console 报错 ═══════════════════════════════════════════════
  console.log('\n⑨ 全程无页面错误 / console error')
  await frame(page)
  check('无 pageerror / console error', errs.length === 0, errs.join(' | '))
} catch (e) {
  if (e instanceof ProbePrecondition) {
    console.error(`\n[e2e:blocks] 前置未满足：${e.message}`)
    process.exitCode = 2
  } else {
    console.error('\n[e2e:blocks] 失败：', e)
    process.exitCode = 1
  }
} finally {
  try { await browser?.close() } catch { /* 已关闭 */ }
  cleanup()
}

if (process.exitCode == null) {
  if (fails.length) {
    console.error(`\n[e2e:blocks] ${fails.length} 条断言失败`)
    process.exitCode = 1
  } else {
    console.log('\n[e2e:blocks] 全部通过')
    process.exitCode = 0
  }
}
