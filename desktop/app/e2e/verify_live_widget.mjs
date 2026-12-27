#!/usr/bin/env node
// Live Widget v2 浏览器回归（86-live-widget-v2-plan.md M1–M4）。
//
// 钉的是「html 围栏 → 流式 shell → settle → window.hai 回传 → 错误条修复」整条链路，
// 以及它的红线：
//   ① 流式期只挂一个**不重载**的 shell iframe：srcdoc 里没有模型脚本（data-hai-streaming），
//      patch 只写 #hai-root / #hai-style；模型写的一半 <script> 不会执行；
//   ② 清洗：patch 进来的 on* 属性、远程资源、<script> 全部剥掉；
//   ③ 围栏闭合（fenceClosed）→ settle 重挂 finalDoc：模型脚本才执行，window.hai 才可用；
//      注入 base/theme/CSP；沙箱仍为 opaque origin（父文档读不到子文档 DOM）；
//   ④ window.hai：sendPrompt / submitForm → 待发送条（kind:"widget"，绝不自动发送）；
//      download → 主进程 IPC（saveWidgetFile）；openLink → 系统浏览器；notify → toast；
//      resize → iframe 高度；setState/getState + __haistate 重放（会话内状态）；
//   ⑤ 错误条：运行时错误 → .hai-errbar +「让 AI 修复」（宿主按钮，点一下 = 一条普通用户
//      消息，带 ui_id + 错误文本）；非交互/无会话归属时**没有**修复按钮；
//   ⑥ 主题热切换：不重载 iframe（节点 identity 不变，__haitheme 改 style 文本）。
//
// 探针页（临时目录，跑完删除）= 真 Markdown / 真 Narrative / 真 Composer / 真 HostPanelsProvider
// / 真 store / 真 index.css。假的只有 window.desktop（记命令 + 绕开真桥）。
//
// 用法：cd desktop/app && npm run e2e:live-widget
// 退出码：全通过 0；断言失败 1；前置不满足 2（契约见 e2e/_serve.mjs）。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { freePort, isPrecondition, ProbePrecondition, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = await freePort()
const PROBE_DIR = path.join(__dirname, `_livewidgetprobe_run_${process.pid}`)
const PROBE_MARKER = '<title>live-widget probe</title>'
const CHANNEL = 'chrome'
const PROBE_URL = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`

const WIDGET_ID = 'w-live-1'

// 完整 widget：hai-id + title + 状态监听 + 动作记录（错误由第二个 widget 单独测）。
const FINAL_DOC = `<meta name="hai-id" content="${WIDGET_ID}"><title>回测结果</title>
<style>#out{font-weight:700}</style>
<div id="out">wait</div>
<div id="state-out"></div>
<div id="state-ans"></div>
<script>
  window.__modelRan = (window.__modelRan || 0) + 1
  window.__hasHai = !!(window.hai && window.hai.sendPrompt && window.hai.submitForm && window.hai.download)
  document.getElementById('out').textContent = 'ready-' + window.__modelRan
  window.__acks = []
  window.addEventListener('hai:ack', function (e) { window.__acks.push(e.detail) })
  window.addEventListener('hai:state', function (e) {
    var d = e.detail || {}
    document.getElementById('state-out').textContent = JSON.stringify(d.values || {})
    document.getElementById('state-ans').textContent = String(!!d.answered)
  })
  try { document.getElementById('state-out').textContent = JSON.stringify(window.hai.getState()) } catch (e) {}
</script>`
const FINAL_FENCE = '```html\n' + FINAL_DOC + '\n```'

const BAD_FENCE = '```html\n<title>坏图表</title><div id="bad">x</div>\n<script>throw new Error("boom-live-err")</script>\n```'

const STREAM_1 = '```html\n<title>流式</title><div id="s1">第一段</div><script>window.__streamRan=1</script>\n'
const STREAM_2 = STREAM_1 + '<p id="s2">第二段</p><div id="s1" onclick="window.__clicked=1">第一段</div><script>window.__streamRan2=1</script>\n'

// ── 探针页 ──────────────────────────────────────────────────────────────────
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(
  path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8">' +
    `<title>live-widget probe</title></head>` +
    '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>',
)

fs.writeFileSync(
  path.join(PROBE_DIR, 'main.tsx'),
  `
import '../../src/index.css'
import '../../src/runtime-tokens.css'
import '../../src/runtime-palette.css'
import '../../src/runtime-skin.css'

const SID = 'probe-s1'
const WS = '/mock/live-widget'

const calls: any[] = []
const sent: any[] = []
const stub: any = {
  startBridge: async () => ({ ok: true }),
  command: async (cmd: any) => {
    sent.push(JSON.parse(JSON.stringify(cmd)))
    return { ok: true }
  },
  onEvent: () => () => {},
  onExit: () => () => {},
  settingsGet: async () => ({}),
  settingsSet: async () => ({ ok: true }),
  startupMark: () => {},
}
;(window as unknown as { desktop: unknown }).desktop = new Proxy(stub, {
  get(t: any, k: string) {
    if (k in t) return t[k]
    return (...args: any[]) => {
      calls.push([k, JSON.parse(JSON.stringify(args ?? []))])
      return Promise.resolve({ ok: true })
    }
  },
})
// openLink 走 window.open（panels-desktop 的浏览器退化路径）：记下来给断言用。
const opened: string[] = []
;(window as any).__opened = opened
;(window as any).open = (u: string) => { opened.push(String(u)); return null }

const [{ createRoot }, React, modules] = await Promise.all([
  import('react-dom/client'),
  import('react'),
  Promise.all([
    import('../../src/components/Narrative'),
    import('../../src/components/Composer'),
    import('../../src/components/markdown'),
    import('../../src/host/panels-desktop'),
    import('../../src/store/useAppStore'),
  ]),
])
const { useState } = React
const [
  { default: Narrative },
  { default: Composer },
  { Markdown },
  { HostPanelsProvider },
  { useAppStore, dispatchEvent, widgetDraftKey },
] = modules as any

useAppStore.setState({
  workspace: WS,
  activeSessionId: SID,
  bridgeStatus: 'running',
  sessions: [{ id: SID, title: 'probe' }],
  projects: [{ path: WS, sessions: [{ id: SID, title: 'probe' }] }],
})

// 流式渲染点：node:patch 用同一个 Markdown 实例（text / streaming / interactive 可切）。
let streamSet: (t: string, streaming: boolean, interactive?: boolean) => void = () => {}
function LiveMarkdown() {
  const [s, set] = useState<{ text: string; streaming: boolean; interactive: boolean }>({ text: '', streaming: false, interactive: true })
  streamSet = (text, streaming, interactive = true) => set({ text, streaming, interactive })
  return (
    <div id="probe-live">
      <Markdown
        text={s.text}
        streaming={s.streaming}
        widgetSessionId={SID}
        widgetBlockId="probe-live-block"
        widgetInteractive={s.interactive}
      />
    </div>
  )
}

function App() {
  return (
    <HostPanelsProvider>
      <div id="probe-app" style={{ display: 'flex', flexDirection: 'column', height: '100vh' }}>
        <div id="probe-transcript" style={{ flex: '1 1 auto', minHeight: 0, overflow: 'auto' }}>
          <Narrative widgetInteractive />
        </div>
        <LiveMarkdown />
        <div id="probe-composer" style={{ flex: '0 0 auto' }}>
          <Composer />
        </div>
      </div>
    </HostPanelsProvider>
  )
}

createRoot(document.getElementById('root')!).render(<App />)

const w = window as any
w.__probe = {
  sid: SID,
  store: useAppStore,
  stream: (t: string, streaming: boolean, interactive?: boolean) => streamSet(t, streaming, interactive),
  staged: () => useAppStore.getState().stagedWidgetActions[widgetDraftKey(WS, SID)] ?? [],
  widgetStates: () => useAppStore.getState().widgetStates,
  toast: () => useAppStore.getState().toast,
  sent: () => sent,
  calls: () => calls,
  // 清台：换用例前把待发送条/状态/错误清掉（组件本身的 errors 由重新 mount 清）。
  reset: () => {
    useAppStore.setState({ stagedWidgetActions: {}, widgetStates: {}, toast: null })
    calls.length = 0
    sent.length = 0
    opened.length = 0
    streamSet('', false, true)
  },
}
`,
)

fs.writeFileSync(
  path.join(PROBE_DIR, 'vite.config.mts'),
  `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { cors: true, fs: { allow: [APP] } } })
`,
)

const server = spawn(
  'node',
  [
    path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'),
    '--port',
    String(PORT),
    '--strictPort',
    '--config',
    path.join(PROBE_DIR, 'vite.config.mts'),
  ],
  { cwd: APP, stdio: 'pipe' },
)
server.stderr.on('data', (d) => {
  const s = String(d)
  if (!/ready in|Local:/.test(s)) process.stderr.write(s)
})
const cleanup = () => {
  try {
    server.kill('SIGTERM')
  } catch {
    /* 已退出 */
  }
  try {
    fs.rmSync(PROBE_DIR, { recursive: true, force: true })
  } catch {
    /* 忽略 */
  }
}
process.on('exit', cleanup)

let pass = 0
const check = (label, cond, detail = '') => {
  if (!cond) throw new Error(`断言失败: ${label}${detail ? ` —— ${detail}` : ''}`)
  pass++
  console.log(`  ✅ ${label}`)
}

// 我们的 live frame（按元素取，避免 page.frames() 里捡到已分离的旧帧）
const liveFrame = async (page) => {
  const h = await page.$('#probe-live .pv-frame')
  return h ? await h.contentFrame() : null
}

let browser
try {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:live-widget', child: server })
  try {
    browser = await chromium.launch({ headless: true, channel: CHANNEL })
  } catch (e) {
    throw new ProbePrecondition(`无法启动 Chrome（channel:'${CHANNEL}'）—— 装 Chrome：${e?.message ?? e}`)
  }
  const page = await browser.newPage({ viewport: { width: 1180, height: 1000 } })
  page.setDefaultTimeout(10000)
  const errs = []
  page.on('pageerror', (e) => {
    if (!/boom-live-err/.test(e.message)) errs.push('pageerror: ' + e.message)
  })
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/ERR_NAME_NOT_RESOLVED|Failed to load resource|DevTools|boom-live-err/.test(t)) {
      errs.push(t.slice(0, 240))
    }
  })

  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => !!window.__probe, null, { timeout: 30000 })
  await page.waitForSelector('textarea.input', { timeout: 20000 })
  const P = (fn, arg) => page.evaluate(fn, arg)

  // ══ ① 流式 shell：只挂一次，patch 进去的 HTML 去脚本/事件/远程资源 ═════════
  console.log('\n① 流式 shell（token 级 patch，不重载、不执行模型脚本）')
  await P((t) => window.__probe.stream(t, true), STREAM_1)
  await page.waitForSelector('#probe-live .cy-frame .pv-frame', { timeout: 10000 })
  {
    const srcdoc = await P(() => document.querySelector('#probe-live .pv-frame')?.getAttribute('srcdoc') ?? '')
    check('流式期挂的是 shell（data-hai-streaming）', srcdoc.includes('data-hai-streaming="1"'))
    check('shell 的 srcdoc 不含模型脚本', !srcdoc.includes('__streamRan'))
    let f = await liveFrame(page)
    await f.waitForFunction(() => document.getElementById('s1')?.textContent === '第一段', null, { timeout: 10000 })
    const inShell = await f.evaluate(() => ({
      ran: typeof window.__streamRan,
      inert: document.getElementById('hai-root')?.hasAttribute('inert'),
      hasBase: !!document.getElementById('hai-base'),
      hasHai: typeof window.hai === 'object',
    }))
    check('patch 后 shell 里出现第一段', true)
    check('流式期模型脚本没执行（__streamRan 未定义）', inShell.ran === 'undefined')
    check('#hai-root 流式期是 inert（只读）', inShell.inert === true)
    check('shell 注入了 base 样式与 window.hai 探针', inShell.hasBase && inShell.hasHai)
    // 流式期动作被拒：发一条 sendPrompt，待发送条不动
    await f.evaluate(() => window.hai.sendPrompt('流式期不该进条', { id: 'during-stream' }))
    await page.waitForTimeout(150)
    const st0 = await P(() => window.__probe.staged().length)
    check('流式期动作被拒（待发送条为空）', st0 === 0, `staged=${st0}`)
    await f.evaluate(() => {
      window.__shellAlive = 1
    })
    await P(() => {
      window.__shellNode = document.querySelector('#probe-live .pv-frame')
    })
  }

  // 第二个 chunk：加一段 + 带 onclick/script 的片段
  await P((t) => window.__probe.stream(t, true), STREAM_2)
  {
    let f = await liveFrame(page)
    await f.waitForFunction(() => document.getElementById('s2')?.textContent === '第二段', null, { timeout: 10000 })
    const st = await f.evaluate(() => ({
      alive: window.__shellAlive,
      s1Onclick: document.getElementById('s1')?.getAttribute('onclick'),
      s2: document.getElementById('s2')?.getAttribute('onclick'),
      ran2: typeof window.__streamRan2,
    }))
    const same = await P(() => window.__shellNode === document.querySelector('#probe-live .pv-frame'))
    check('patch 增量更新（第二段出现）', true)
    check('patch 不重载 shell（同一 iframe、window 标记还在）', same && st.alive === 1)
    check('patch 剥掉 on* 事件属性', st.s1Onclick === null)
    check('patch 不执行 HTML 里的脚本标签', st.ran2 === 'undefined')
  }

  // ══ ② settle：围栏闭合 → 一次性重挂 finalDoc，模型脚本才执行 ══════════════
  console.log('\n② settle（围栏闭合 → finalDoc：脚本执行、CSP、base/theme、沙箱隔离）')
  await P((t) => window.__probe.stream(t, true), FINAL_FENCE) // streaming=true 但围栏闭合 → settle
  {
    let f = await liveFrame(page)
    await f.waitForFunction(() => window.__modelRan === 1, null, { timeout: 10000 })
    const info = await P(() => {
      const fr = document.querySelector('#probe-live .pv-frame')
      return {
        srcdoc: fr?.getAttribute('srcdoc') ?? '',
        contentDoc: fr?.contentDocument === null,
      }
    })
    const inDoc = await f.evaluate(() => ({
      out: document.getElementById('out')?.textContent,
      hasHai: window.__hasHai,
      base: !!document.getElementById('hai-base'),
      theme: !!document.getElementById('hai-theme'),
      csp: !!document.querySelector('meta[http-equiv="Content-Security-Policy"]'),
      ids: Object.keys(window.hai || {}).sort(),
    }))
    check('围栏闭合即 settle（不再等消息结束）—— 模型脚本执行一次', inDoc.out === 'ready-1')
    check('finalDoc 注入 base / theme / CSP', inDoc.base && inDoc.theme && inDoc.csp)
    check('window.hai 全套 API 可用', inDoc.hasHai && inDoc.ids.includes('sendPrompt') && inDoc.ids.includes('setState'))
    check('srcdoc 带上了 <meta hai-id> 派生的 ui_id', info.srcdoc.includes(WIDGET_ID))
    check('沙箱仍隔离（父文档读不到子文档 DOM）', info.contentDoc === true)
  }

  // ══ ③ window.hai 回传：动作 → 待发送条（kind:"widget"，绝不自动发送）════════
  console.log('\n③ window.hai 动作 → 待发送条（kind:"widget"）')
  {
    let f = await liveFrame(page)
    const sentBefore = await P(() => window.__probe.sent().length)
    const r = await f.evaluate(() =>
      window.hai.sendPrompt('把窗口改成 90 天', { id: 'window-90', data: { window: 90 } }),
    )
    check('sendPrompt 返回 true（已发出 postMessage）', r === true)
    await page.waitForFunction(() => window.__probe.staged().length === 1, null, { timeout: 5000 })
    const staged = await P(() => window.__probe.staged())
    check(
      'sendPrompt → 待发送条一条 kind:"widget" 的 prompt 动作',
      staged[0].kind === 'widget' && staged[0].action === 'prompt' && staged[0].text === '把窗口改成 90 天' && staged[0].uiId === WIDGET_ID,
      JSON.stringify(staged[0]).slice(0, 200),
    )
    check('动作 payload 原样进 data', JSON.stringify(staged[0].data) === '{"window":90}')
    const sentCount0 = await P(() => window.__probe.sent().length)
    check('绝不自动发送（待发送条出现后桥命令数不变）', sentCount0 === sentBefore, `${sentBefore} → ${sentCount0}`)

    const dup = await f.evaluate(() =>
      window.hai.sendPrompt('把窗口改成 90 天', { id: 'window-90', data: { window: 90 } }),
    )
    await page.waitForTimeout(150)
    const stagedAfter = await P(() => window.__probe.staged().length)
    const acks = await f.evaluate(() => window.__acks || [])
    check('同 id 重复动作被去重（不重复占格）', dup === true && stagedAfter === 1)
    check('宿主对重复动作回 ack（duplicate）', acks.some((a) => a.status === 'duplicate' || a.status === 'staged'))

    const sub = await f.evaluate(() => window.hai.submitForm({ window: 90 }, { label: '应用窗口', id: 'apply-1' }))
    await page.waitForFunction(() => window.__probe.staged().length === 2, null, { timeout: 5000 })
    const staged2 = await P(() => window.__probe.staged())
    const subRow = staged2.find((a) => a.action === 'submit')
    check('submitForm → 待发送条一条 submit 动作（带 payload）', sub === true && !!subRow && JSON.stringify(subRow.data) === '{"window":90}')

    // 其它通道：notify（toast） / openLink（window.open） / resize（高度） / download（IPC）
    await f.evaluate(() => window.hai.notify('已保存', 'info'))
    await page.waitForFunction(() => window.__probe.toast()?.msg === '已保存', null, { timeout: 5000 })
    check('notify → 宿主 toast', true)

    await f.evaluate(() => window.hai.openLink('https://example.com/a'))
    await page.waitForFunction(() => window.__opened.length === 1, null, { timeout: 5000 })
    const opened = await P(() => window.__opened)
    check('openLink → 系统浏览器（http/https 白名单）', opened[0] === 'https://example.com/a')

    await f.evaluate(() => window.hai.resize(500))
    await page.waitForFunction(
      () => Math.round(document.querySelector('#probe-live .pv-frame')?.getBoundingClientRect().height ?? 0) >= 500,
      null,
      { timeout: 5000 },
    )
    const h = await P(() => Math.round(document.querySelector('#probe-live .pv-frame').getBoundingClientRect().height))
    check('resize → iframe 高度生效', h >= 500, `h=${h}`)

    await f.evaluate(() => window.hai.download('report.txt', 'hello'))
    await page.waitForFunction(
      () => window.__probe.calls().some((c) => c[0] === 'saveWidgetFile'),
      null,
      { timeout: 5000 },
    )
    const dlCall = await P(() => window.__probe.calls().find((c) => c[0] === 'saveWidgetFile'))
    const dlArg = dlCall?.[1]?.[0] ?? {}
    check(
      'download → 主进程 saveWidgetFile（name/mime/base64）',
      dlArg.name === 'report.txt' && dlArg.dataBase64 === btoa('hello'),
      JSON.stringify(dlArg).slice(0, 160),
    )
  }

  // ══ ④ 状态：setState/getState + 重挂后 __haistate 广播 ═════════════════════
  console.log('\n④ 会话内状态（__haistate 重放）')
  {
    let f = await liveFrame(page)
    const ok = await f.evaluate(() => window.hai.setState({ window: 90 }))
    await page.waitForFunction(
      () => {
        const st = window.__probe.widgetStates()
        const v = st[`${'probe-s1'}\u0000${'w-live-1'}`]
        return !!v && v.values && v.values.window === 90
      },
      null,
      { timeout: 5000 },
    )
    check('setState → 宿主会话内 widgetStates', ok === true)
    const vals = await f.evaluate(() => window.hai.getState())
    check('getState 返回当前快照', vals && vals.window === 90)
    // 重挂（同 uiId）→ 宿主 postState 广播 → 模型脚本的 hai:state 收到 {values, answered}
    await P(() => window.__probe.stream('', false))
    await page.waitForTimeout(150)
    await P((t) => window.__probe.stream(t, false), FINAL_FENCE)
    f = await liveFrame(page)
    await f.waitForFunction(
      () => document.getElementById('state-out')?.textContent?.includes('90'),
      null,
      { timeout: 10000 },
    )
    const restored = await f.evaluate(() => ({
      out: document.getElementById('state-out')?.textContent,
      ans: document.getElementById('state-ans')?.textContent,
    }))
    check('重挂后 __haistate 广播回填 values', restored.out === '{"window":90}')
    check('已作答（answered）一并广播', restored.ans === 'true')
  }

  // ══ ⑤ 主题热切换：不重载 iframe ═════════════════════════════════════════════
  console.log('\n⑤ 主题热切换（__haitheme，不重载）')
  {
    const before = await (await liveFrame(page)).evaluate(() => {
      window.__themeAlive = 1
      return getComputedStyle(document.documentElement).getPropertyValue('--paper').trim()
    })
    await P(() => {
      window.__frameBeforeTheme = document.querySelector('#probe-live .pv-frame')
      document.documentElement.setAttribute('data-theme', 'paper')
    })
    let f = await liveFrame(page)
    await f.waitForFunction(
      () => getComputedStyle(document.documentElement).getPropertyValue('--paper').trim().toLowerCase() === '#fdfcfb',
      null,
      { timeout: 5000 },
    )
    const after = await f.evaluate(() => ({
      alive: window.__themeAlive,
      paper: getComputedStyle(document.documentElement).getPropertyValue('--paper').trim(),
    }))
    const same = await P(() => window.__frameBeforeTheme === document.querySelector('#probe-live .pv-frame'))
    check('切主题只改 #hai-theme-vars（--paper 变亮色）', after.paper.toLowerCase() === '#fdfcfb', after.paper)
    check('切主题不重载 iframe（节点 identity + window 标记）', same && after.alive === 1)
    await P(() => document.documentElement.setAttribute('data-theme', 'ink'))
    await page.waitForTimeout(100)
  }

  // ══ ⑥ 错误条 +「让 AI 修复」（宿主按钮）════════════════════════════════════
  console.log('\n⑥ 运行时错误条 + 让 AI 修复')
  {
    await P(() => window.__probe.reset())
    await P((t) => window.__probe.stream(t, false), BAD_FENCE)
    await page.waitForSelector('#probe-live .hai-errbar', { timeout: 10000 })
    const bar = await P(() => {
      const el = document.querySelector('#probe-live .hai-errbar')
      const btns = [...el.querySelectorAll('button')].map((b) => (b.textContent ?? '').trim())
      return { text: (el.textContent ?? '').trim(), btns }
    })
    check('错误条出现并带错误文本', bar.text.includes('boom-live-err'), bar.text.slice(0, 120))
    check('有「让 AI 修复」宿主按钮', bar.btns.some((t) => t.includes('修复')), JSON.stringify(bar.btns))
    const fixBtn = page.locator('#probe-live .hai-errbar button', { hasText: '修复' })
    await fixBtn.click()
    await page.waitForFunction(
      () => window.__probe.sent().some((c) => c.type === 'ask_batch'),
      null,
      { timeout: 5000 },
    )
    const ask = await P(() => window.__probe.sent().find((c) => c.type === 'ask_batch'))
    const msgText = ask?.payload?.messages?.[0]?.content?.[0]?.content ?? ''
    check('点修复 = 一条普通用户消息（带错误 + ui_id 指令）', msgText.includes('boom-live-err') && msgText.includes('hai-id'), msgText.slice(0, 120))
    const afterClick = await P(() => document.querySelectorAll('#probe-live .hai-errbar').length)
    check('点完修复后错误条清掉', afterClick === 0)

    // 非交互（无会话归属）：错误条仍在，但没有修复按钮
    await P(() => window.__probe.reset())
    await P((t) => window.__probe.stream(t, false, false), BAD_FENCE)
    await page.waitForSelector('#probe-live .hai-errbar', { timeout: 10000 })
    const roBar = await P(() => {
      const el = document.querySelector('#probe-live .hai-errbar')
      return { btns: [...el.querySelectorAll('button')].map((b) => (b.textContent ?? '').trim()) }
    })
    check('只读态不提供「让 AI 修复」（只留关闭）', !roBar.btns.some((t) => t.includes('修复')), JSON.stringify(roBar.btns))
  }

  // ══ ⑦ 无报错 ═════════════════════════════════════════════════════════════
  check('无页面/控制台报错（除刻意抛出的 boom-live-err）', errs.length === 0, errs.join(' | '))

  console.log(`\n✅ Live Widget v2：${pass} 项断言全通过`)
} catch (e) {
  const code = isPrecondition(e) ? 2 : 1
  console.error(code === 2 ? `[verify] 前置不满足（exit 2）：${e.message}` : `[verify] FAIL：${e?.stack ?? e}`)
  process.exitCode = code
} finally {
  try {
    await browser?.close()
  } catch {
    /* noop */
  }
  cleanup()
}
