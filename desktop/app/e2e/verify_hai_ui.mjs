#!/usr/bin/env node
// 会话内交互组件（```hai-ui 原生组件）浏览器回归 —— REPORT §7 的 L3。
//
// 钉的是**通道 ② 的整条主链路**，以及它的红线：
//   ① 围栏 → 原生组件（不是代码块）；② 点选只进「待发送条」，**绝不自动发送**；
//   ③ 读者按「发送」→ 一条普通 user 消息 + 尾部 json 围栏（协议 §7 的信封
//      `{ui_id, action, kind, data}`）→ 转录里渲染成一枚 chip；
//      注：`__haiact: 1` 是 §5（html 沙箱 iframe → 宿主）那一族的 marker，**不在**这条尾行里；
//      原生组件的尾行只有 §7 的四个键（`encodeWidgetAction` 是唯一写它的地方，这里按代码核对过）；
//   ④ 同会话两个组件互不顶掉（B-3）；⑤ 丢弃只释放那一条的去重键；
//   ⑥ 刷新后已回答态仍在（B-2：实例 id 两端同源）；⑦ 无 scope 的块整块降级为代码块（S-9）；
//   ⑧ 流式未闭合围栏不崩、不提前渲染；⑨ 键盘可达（Tab + `:focus-visible` 有轮廓）；
//   ⑩ 切主题不重挂组件（R1：同一批 DOM 节点仍是同一批）。
//
// 探针页（临时目录，跑完删除）= 真 `Markdown` / 真 `Narrative` / 真 `Composer` /
// 真 `WidgetActionStrip` / 真 store + 真 `index.css`。唯一的假东西是 `window.desktop`：
// 它只做两件事 —— 把「发往桥的命令」记下来给断言用、把测试喂的事件原样转交给 store。
// 桥本身不在本脚本的覆盖范围（`go test ./desktop/bridge` 管那边），所以这里不模拟
// agent 行为，所有事件都由测试**显式**送出（没有 sleep、没有轮询猜时序）。
//
// 用法：cd desktop/app && npm run e2e:hai-ui
// 退出码：全通过 0；断言失败 1；前置不满足（端口/编译）2 —— 契约见 e2e/_serve.mjs。
import { spawn } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright'
import { freePort, isPrecondition, ProbePrecondition, waitProbePage } from './_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const PORT = await freePort()
const PROBE_DIR = path.join(__dirname, `_haiuiprobe_run_${process.pid}`)
const PROBE_MARKER = '<title>hai-ui probe</title>'
// 真 Chrome（不是 playwright 自带的 chromium）：本脚本要证明「读者机器上看到的形态」。
// 缺失时 launch 会抛普通 Error —— 下面把它转成 ProbePrecondition（exit 2），不是 exit 1。
const CHANNEL = 'chrome'
const PROBE_URL = `http://localhost:${PORT}/e2e/${path.basename(PROBE_DIR)}/index.html`

// ── 测试用的组件声明（协议 §4 的围栏形态）──────────────────────────────────────
//
// ①②③…⑩ 用的声明**都不写 `id`**：那是模型最常写的形态，也是 B-2 的触发条件（实例 id 必须由
// `(块 id, 围栏正文)` 派生，两端同一个函数同一个 seed）。显式 id 反而绕开了那条回归。
// （⑪ 例外：四种 kind 的样本写了 id —— 它只判控件形状，不涉及「刷新后还认不认得」。）
const fenceChoice = (question, labels) => '```hai-ui\n' + JSON.stringify({
  v: 1,
  component: {
    kind: 'choice',
    question,
    detail: '差别在迁移成本。',
    spec: { options: labels.map((label) => ({ label })) },
    submit: { label: '就选它' },
  },
}) + '\n```'

const fenceTwo = `${fenceChoice('用哪个方案？', ['方案 A', '方案 B'])}

补充一句：两个组件的回答互不影响。

${fenceChoice('发布窗口选哪个？', ['今晚', '明天', '下周'])}`

// ── 探针页 ──────────────────────────────────────────────────────────────────
fs.mkdirSync(PROBE_DIR, { recursive: true })
fs.writeFileSync(path.join(PROBE_DIR, 'index.html'),
  '<!doctype html><html lang="zh" data-theme="ink"><head><meta charset="utf-8">'
  + '<title>hai-ui probe</title></head>'
  + '<body><div id="root"></div><script type="module" src="./main.tsx"></script></body></html>')

fs.writeFileSync(path.join(PROBE_DIR, 'main.tsx'), `
// 探针页：真 Narrative（含 deriveWidgetState + WidgetStateContext）+ 真 Composer（含真
// WidgetActionStrip）+ 真 Markdown + 真 store + 真 index.css。
//
// ⚠️ window.desktop 必须在任何 src 模块求值之前摆好（L0：桥在模块求值时一次性消费它，
// 见 src/lib/bridge.ts 的头注释），所以这里先摆假桥、再 await import —— static import
// 会被 hoist 到赋值之前。
import '../../src/index.css'

const SID = 'probe-s1'
const WS = '/mock/hai-ui'

// 假桥：记下发往桥的命令（断言读它）、把事件喂回 store（测试显式调用，无定时器）。
const sent: any[] = []
const feeds: ((line: string) => void)[] = []
const stub: any = {
  startBridge: async () => ({ ok: true }),
  command: async (cmd: any) => {
    // 存序列化后的副本：桥从 stdin 读到的就是这段 JSON 文本，内存对象不算数。
    sent.push(JSON.parse(JSON.stringify(cmd)))
    return { ok: true }
  },
  onEvent: (cb: (line: string) => void) => {
    feeds.push(cb)
    return () => {
      const i = feeds.indexOf(cb)
      if (i >= 0) feeds.splice(i, 1)
    }
  },
  onExit: () => () => {},
  settingsGet: async () => ({}),
  settingsSet: async () => ({ ok: true }),
  startupMark: () => {},
}
;(window as unknown as { desktop: unknown }).desktop = new Proxy(stub, {
  get(t: any, k: string) {
    if (k in t) return t[k]
    return () => Promise.resolve({ ok: true })
  },
})

const [{ createRoot }, React, modules] = await Promise.all([
  import('react-dom/client'),
  import('react'),
  Promise.all([
    import('../../src/components/Narrative'),
    import('../../src/components/Composer'),
    import('../../src/components/markdown'),
    import('../../src/host/panels-desktop'),
    import('../../src/store/useAppStore'),
    import('../../src/lib/widgetSpec'),
    import('../../src/lib/useTheme'),
  ]),
])
const { useEffect, useState } = React
const [
  { default: Narrative },
  { default: Composer },
  { Markdown },
  { HostPanelsProvider },
  { useAppStore, dispatchEvent, widgetDraftKey },
  { deriveWidgetState },
  { useResolvedTheme },
] = modules as any

useAppStore.setState({
  workspace: WS,
  activeSessionId: SID,
  bridgeStatus: 'running',
  sessions: [{ id: SID, title: 'probe' }],
  projects: [{ path: WS, sessions: [{ id: SID, title: 'probe' }] }],
})

// 主题探针：用**同一个** useResolvedTheme（Markdown 内部就靠它重渲染），所以
// 「tick 增加」= 一次主题驱动的渲染真的发生了 —— ⑩ 的节点 identity 断言才有意义
//（否则主题没生效时「节点没变」是空真）。
function ThemeProbe() {
  const theme = useResolvedTheme()
  useEffect(() => {
    const w = window as any
    w.__themeTicks = (w.__themeTicks ?? 0) + 1
  })
  return <span id="probe-theme" data-theme={theme} hidden />
}

// 无 scope 渲染点（⑦：任务结果 / 文件预览形态 —— 没有 widgetBlockId 就按只读处理）。
let noScopeSet: (t: string) => void = () => {}
function NoScopeMarkdown() {
  const [text, setText] = useState('')
  noScopeSet = setText
  return <div id="probe-noscope"><Markdown text={text} /></div>
}

// 流式渲染点（⑧：半截围栏不得被当成组件解析）。
let streamSet: (t: string, streaming: boolean) => void = () => {}
function StreamMarkdown() {
  const [s, set] = useState<{ text: string; streaming: boolean }>({ text: '', streaming: true })
  streamSet = (text, streaming) => set({ text, streaming })
  return (
    <div id="probe-stream">
      <Markdown text={s.text} streaming={s.streaming} widgetSessionId={SID} widgetBlockId="probe-stream-block" widgetInteractive />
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
        <NoScopeMarkdown />
        <StreamMarkdown />
        <ThemeProbe />
        <div id="probe-composer" style={{ flex: '0 0 auto' }}>
          <Composer />
        </div>
      </div>
    </HostPanelsProvider>
  )
}

createRoot(document.getElementById('root')!).render(<App />)

// ── 测试面 ──────────────────────────────────────────────────────────────────
let runSeq = 0
let reqSeq = 0
const declSeq = () => {
  const run = 'run-' + (++runSeq)
  const req = 'req-' + (++reqSeq)
  return { run, req }
}
const w = window as any
w.__probe = {
  sid: SID,
  store: useAppStore,
  // 一条助手消息（真 llm_start → content_chunk → llm_end 三事件）。
  // 事件形状逐字段对齐桥侧（见 desktop/bridge 的 events.go），章节顺序也是真的：
  // 块 id 由 store 分配，所以「重放同一个序列 = 同一批块 id」是可复现的。
  declare: (text: string) => {
    const { run, req } = declSeq()
    const lines = [
      { event_type: 'llm_start', session_id: SID, run_id: run, request_id: req, model: 'probe-model' },
      { event_type: 'content_chunk', session_id: SID, run_id: run, request_id: req, content: text },
      { event_type: 'llm_end', session_id: SID, run_id: run, request_id: req, finish_reason: 'stop', usage: {} },
    ]
    for (const l of lines) dispatchEvent(l as any)
    return lines
  },
  // 服务端把用户输入消费进本轮（真事件的形状）：刷新重放时也走这一条。
  consume: (texts: string[]) => {
    const line = { event_type: 'user_inputs_consumed', session_id: SID, user_texts: texts }
    dispatchEvent(line as any)
    return line
  },
  sent: () => sent,
  sentTypes: () => sent.map((c) => c.type),
  blocks: () => useAppStore.getState().blocks.map((b: any) => ({ id: b.id, kind: b.kind, text: b.text ?? '' })),
  staged: () => useAppStore.getState().stagedWidgetActions[widgetDraftKey(WS, SID)] ?? [],
  // 重放侧（Narrative 用的同一个函数）：ui_id → 声明 + 已回答。
  derived: () => {
    const msgs = useAppStore.getState().blocks
      .filter((b: any) => b.kind === 'user' || b.kind === 'assistant')
      .map((b: any) => ({ id: String(b.id), role: b.kind === 'user' ? 'user' : 'assistant', text: b.text ?? '' }))
    const out: any[] = []
    deriveWidgetState(msgs).forEach((v: any, k: string) => {
      out.push({ id: k, answered: v.answered ?? null, question: v.spec?.question })
    })
    return out
  },
  noScope: (t: string) => noScopeSet(t),
  stream: (t: string, streaming: boolean) => streamSet(t, streaming),
  setTheme: (t: string) => document.documentElement.setAttribute('data-theme', t),
  themeTicks: () => (window as any).__themeTicks ?? 0,
  err: () => (window as any).__probeError ?? null,
}
`)
fs.writeFileSync(path.join(PROBE_DIR, 'vite.config.mts'), `
import { defineConfig } from 'vite'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import path from 'path'
const APP = path.resolve(__dirname, '../..')
export default defineConfig({ root: APP, plugins: [react(), tailwindcss()], server: { fs: { allow: [APP] } } })
`)

const server = spawn('node', [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort', '--config', path.join(PROBE_DIR, 'vite.config.mts')], { cwd: APP, stdio: 'pipe' })
server.stderr.on('data', (d) => { const s = String(d); if (!/ready in|Local:/.test(s)) process.stderr.write(s) })
const cleanup = () => {
  try { server.kill('SIGTERM') } catch { /* 已退出 */ }
  try { fs.rmSync(PROBE_DIR, { recursive: true, force: true }) } catch { /* 忽略 */ }
}
process.on('exit', cleanup)

const fails = []
function check(label, cond, detail = '') {
  if (cond) console.log(`  ✅ ${label}`)
  else { fails.push(label); console.log(`  ❌ ${label}${detail ? ' —— ' + detail : ''}`) }
}
const head = (s) => JSON.stringify(String(s ?? '').slice(0, 160))

// 每帧两次 rAF = 「浏览器真的画过一帧」。它不是 sleep：没有时间的假设，只是渲染屏障
//（用来在「不该发生的事」上取得一个确定的观测点）。
const frame = (page) => page.evaluate(() => new Promise((r) => {
  requestAnimationFrame(() => requestAnimationFrame(r))
}))

let browser
try {
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'e2e:hai-ui', child: server })
  // 浏览器起不来是**前置**不满足，不是代码坏了：`channel:'chrome'` 在这台机器上没有 Chrome 时
  // 抛的是普通 Error，裸抛会被收成 exit 1（「断言红了」），链上看起来像是本次改动弄坏的。
  // 按 e2e/_serve.mjs 的契约转成 ProbePrecondition（exitCode 2）。
  try {
    browser = await chromium.launch({ headless: true, channel: CHANNEL })
  } catch (e) {
    throw new ProbePrecondition(
      `无法启动 Chrome（channel:'${CHANNEL}'）—— 装 Chrome，或把本脚本的 launch 换成 chromium：${e?.message ?? e}`,
    )
  }
  const page = await browser.newPage({ viewport: { width: 1180, height: 1000 } })
  page.setDefaultTimeout(8000)
  const errs = []
  page.on('pageerror', (e) => errs.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/ERR_NAME_NOT_RESOLVED|Failed to load resource|DevTools/.test(t)) errs.push(t.slice(0, 240))
  })

  const open = async () => {
    await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
    await page.waitForFunction(() => !!(window).__probe, null, { timeout: 30000 })
    // 真启动路径：Composer/Transcript 挂载完成的可观测判据（输入框在 DOM 里）
    await page.waitForSelector('textarea.input', { timeout: 20000 })
  }
  const P = (fn, arg) => page.evaluate(fn, arg)

  // ══ ① 围栏 → 原生组件，且不落成代码块 ══════════════════════════════════════
  console.log('\n① 含 hai-ui 围栏的消息渲染原生组件（不出现代码块）')
  await open()
  await P((t) => window.__probe.declare(t), fenceChoice('用哪个方案？', ['方案 A', '方案 B', '方案 C']))
  await page.waitForSelector('#probe-transcript .w-block', { timeout: 8000 })
  {
    const r = await P(() => {
      const host = document.getElementById('probe-transcript')
      const block = host.querySelector('.w-block')
      return {
        blocks: host.querySelectorAll('.w-block').length,
        opts: [...host.querySelectorAll('.w-block .w-opt')].map((n) => (n.textContent ?? '').trim()),
        question: (block?.querySelector('.w-q')?.textContent ?? '').trim(),
        detail: (block?.querySelector('.w-detail')?.textContent ?? '').trim(),
        pre: host.querySelectorAll('pre').length,
        codeblock: host.querySelectorAll('.codeblock').length,
        langLeak: host.querySelectorAll('[class*="language-hai-ui"]').length,
        rawJsonShown: (host.textContent ?? '').includes('"spec"'),
        // 逐个 kind 的可交互控件都在（断言「真组件」而不是一张图/一段文字）
        ariaGroup: block?.getAttribute('role'),
        badges: [...(block?.querySelectorAll('.w-badge') ?? [])].map((n) => (n.textContent ?? '').trim()),
      }
    })
    check('围栏渲染成 1 个原生组件', r.blocks === 1, `blocks=${r.blocks}`)
    check('题目与说明来自声明（不是原始 JSON）', r.question === '用哪个方案？' && r.detail === '差别在迁移成本。', JSON.stringify([r.question, r.detail]))
    check('3 个选项按钮渲染出来（label 逐字来自声明）', r.opts.length === 3 && r.opts[0] === '方案 A' && r.opts[2] === '方案 C', JSON.stringify(r.opts))
    check('没有 <pre>/`.codeblock`：`language-hai-ui` 没落到代码块', r.pre === 0 && r.codeblock === 0 && r.langLeak === 0, JSON.stringify([r.pre, r.codeblock, r.langLeak]))
    check('围栏正文（JSON）没有当文本摊在转录里', r.rawJsonShown === false)
    check('组件是一个可访问的分组（role=group）', r.ariaGroup === 'group', String(r.ariaGroup))
    check('组件卡不再画来源徽标「组件 · 单选」（v2 §F1：只留状态胶囊）', !r.badges.some((b) => b.includes('组件') || b.includes('单选')), JSON.stringify(r.badges))
  }

  // ══ ② 点选 → 待发送条；通道 ② **绝不自动发送**（红线）════════════════════════
  console.log('\n② 点选只进待发送条：文案正确、转录条数不变、一条命令都不发')
  {
    const before = await P(() => ({
      blocks: window.__probe.blocks().length,
      // 只看「推进回合」的命令：启动期的 metrics/list 之类与本协议无关，不该混进红线断言。
      sent: window.__probe.sentTypes().filter((t) => t === 'ask' || t === 'ask_batch').length,
      staged: window.__probe.staged().length,
    }))
    await page.click('#probe-transcript .w-block .w-opt >> nth=1') // 方案 B
    // choice 的真实流程是「选一个（本地选中）→ 点 submit（= 一次动作）」。两步分开断言：
    // 只选不提交时**什么都不该出站**，连待发送条都不该出现（草稿态不是动作）。
    await frame(page)
    const picked = await P(() => ({
      strip: document.querySelectorAll('.w-strip').length,
      staged: window.__probe.staged().length,
      sent: window.__probe.sentTypes().filter((t) => t === 'ask' || t === 'ask_batch').length,
      checked: [...document.querySelectorAll('#probe-transcript .w-block .w-opt')].map((n) => n.getAttribute('aria-checked')),
      submitEnabled: !document.querySelector('#probe-transcript .w-block .w-btn.primary')?.disabled,
      submitLabel: (document.querySelector('#probe-transcript .w-block .w-btn.primary')?.textContent ?? '').trim(),
    }))
    check('只选中还没提交：条不出现、不入队、不发命令（草稿态）',
      picked.strip === 0 && picked.staged === 0 && picked.sent === 0, JSON.stringify(picked))
    check('选中态与 submit 按钮：aria-checked 落在方案 B，按钮文案来自声明（就选它）且已可点',
      JSON.stringify(picked.checked) === JSON.stringify(['false', 'true', 'false']) && picked.submitEnabled && picked.submitLabel === '就选它', JSON.stringify(picked))
    // 观测点 = 待发送条真的出现（提交的**预期**后果）。所有「不该发生的事」都在它之后判：
    // 如果通道 ② 会自动发送，ask/ask_batch 在同一处理器里就已经发出去了，晚一帧再看必然已经存在。
    await page.click('#probe-transcript .w-block .w-btn.primary')
    await page.waitForSelector('.w-strip', { timeout: 8000 })
    await frame(page)
    const r = await P(() => {
      const strip = document.querySelector('.w-strip')
      return {
        source: (strip.querySelector('.w-strip-hd b')?.textContent ?? '').trim(),
        body: strip.querySelector('.w-strip-body')?.value ?? '',
        hint: (strip.querySelector('.w-strip-hd')?.textContent ?? '').includes('不会自动发送'),
        notice: (document.querySelector('#probe-transcript .w-block [aria-live="polite"]')?.textContent ?? '').trim(),
        staged: window.__probe.staged().map((a) => ({ uiId: a.uiId, kind: a.kind, text: a.text, data: a.data })),
        blocks: window.__probe.blocks().length,
        sent: window.__probe.sentTypes().filter((t) => t === 'ask' || t === 'ask_batch').length,
        sentTypes: window.__probe.sentTypes(),
      }
    })
    check('待发送条来源写着「组件 · 单选」（来源只在 strip 上，组件卡已不画徽标）', r.source.includes('组件') && r.source.includes('单选'), head(r.source))
    check('条上正文 = 选项原文（读者看到的就是将要发送的那句话）', r.body === '方案 B', head(r.body))
    check('条上明说「不会自动发送」', r.hint === true)
    check('组件内播报「已加入待发送条（不会自动发送）」', r.notice.includes('已加入待发送条'), head(r.notice))
    check('store 里恰好一条待发送动作，data 是结构化对象', r.staged.length === 1
      && r.staged[0].kind === 'choice'
      && JSON.stringify(r.staged[0].data) === JSON.stringify({ option: '1', label: '方案 B' }), JSON.stringify(r.staged))
    check('【红线】转录消息条数不变（点选不产生任何消息）', r.blocks === before.blocks, `${before.blocks} → ${r.blocks}`)
    check('【红线】一条命令都没发往桥（通道 ② 不推进回合）', r.sent === before.sent && r.sent === 0, `${before.sent} → ${r.sent} ${JSON.stringify(r.sentTypes)}`)
  }

  // ══ ③ 发送 → 普通 user 消息 + 尾部结构化围栏 → chip ═══════════════════════════
  console.log('\n③ 按「发送」：一条普通 user 消息（带结构化尾行）→ 转录里是 chip')
  let sentMessage = ''
  {
    const before = await P(() => window.__probe.blocks().length)
    await page.click('.w-strip-acts .w-btn.primary')
    await page.waitForFunction(() => window.__probe.sentTypes().some((t) => t === 'ask_batch' || t === 'ask'), null, { timeout: 8000 })
    const r = await P(() => {
      const v = window.__probe.sent().filter((c) => c.type === 'ask_batch' || c.type === 'ask')
      const cmd = v[v.length - 1]
      const texts = []
      if (cmd.type === 'ask_batch') {
        for (const m of cmd.payload.messages ?? []) for (const b of m.content ?? []) if (b.type === 'text') texts.push(String(b.content))
      } else {
        texts.push(String(cmd.payload.text ?? ''))
      }
      const text = texts.join('\n')
      const fences = [...text.matchAll(/\x60\x60\x60json\n([\s\S]*?)\n\x60\x60\x60/g)]
      let json = null
      try { json = JSON.parse(fences[fences.length - 1][1]) } catch { json = null }
      return {
        type: cmd.type,
        text,
        body: text.split('\n\n\x60\x60\x60json')[0],
        json,
        staged: window.__probe.staged().length,
        // 组件立刻显示「已发送」，不等消息块回放（20-perf R4）
        badge: [...document.querySelectorAll('#probe-transcript .w-block .w-badge')].map((n) => (n.textContent ?? '').trim()),
      }
    })
    sentMessage = r.text
    check('发出去的是一条普通 ask/ask_batch（没有新事件类型）', r.type === 'ask_batch' || r.type === 'ask', String(r.type))
    check('正文就是读者看到的那句', r.body === '方案 B', head(r.body))
    check('尾部是一份结构化 json 围栏（§7 信封：ui_id/action/kind/data）',
      !!r.json && typeof r.json.ui_id === 'string' && r.json.ui_id !== ''
      && r.json.action === 'submit' && r.json.kind === 'choice'
      && JSON.stringify(r.json.data) === JSON.stringify({ option: '1', label: '方案 B' }), JSON.stringify(r.json))
    // 键集合（不只是四个值）：多加一个字段就是**协议形状变了**（模型侧/审计/快照都按 §7 读）。
    // ⑧ 的 4 个字段断言抓不住「多一个键」，这条才是形状自足的判据。
    check('尾行恰好只有 §7 的四个键（多一个键就是协议形状变了）',
      JSON.stringify(Object.keys(r.json ?? {})) === '["ui_id","action","kind","data"]',
      JSON.stringify(Object.keys(r.json ?? {})))
    check('发送后待发送条清空（同一动作不会被发第二遍）', r.staged === 0, `staged=${r.staged}`)
    check('组件立刻显示「已发送」（不必等消息块回放）', r.badge.includes('已发送'), JSON.stringify(r.badge))
    check('发送后仍未落块（要等 user_inputs_consumed 才入转录）', before === (await P(() => window.__probe.blocks().length)))
    // 服务端消费这条输入（真事件）：块进入转录 —— 这一步是「入库」而不是「发送」，分开验。
    await P((t) => window.__probe.consume([t]), sentMessage)
    await page.waitForSelector('#probe-transcript .rt-you', { timeout: 8000 })
    const chip = await P(() => {
      const el = document.querySelector('#probe-transcript .rt-you')
      return {
        chipCount: document.querySelectorAll('#probe-transcript .rt-you .w-action').length,
        body: (el?.textContent ?? '').trim(),
        rawJson: (el?.textContent ?? '').includes('"ui_id"'),
      }
    })
    // v2 §F3：用户消息正文已经写明答案（「方案 B」）时不再重复画 chip（摘要同源）。
    check('用户消息进入转录（正文已写明答案 → 不再重复画 chip，不是原始 JSON）',
      chip.chipCount === 0 && chip.body.includes('方案 B'), JSON.stringify(chip))
    check('转录里看不到原始 JSON 文本', chip.rawJson === false && chip.body.includes('方案 B'), head(chip.body))
  }

  // ══ ③b 编辑正文 = 与 payload 脱钩（协议 §7 红线）════════════════════════════════
  //
  // §7：正文被改过就**不再附带** payload —— 正文与 data 各说各话时，模型会同时读到两句不同的话。
  // 为什么必须走浏览器：这条判断在 `Composer.sendStagedWidgetAction` 里（`stagedAction.edited ||`），
  // store 层只有 `edited` 标志（L2 ⑦）。W11 实测：把它改成 `false ||`（= 永远附尾行）后，
  // 改造前本脚本 67 条 + L2 11 组**全绿** —— 标志对了、发送行为坏了，没有任何断言看得见。
  console.log('\n③b 改掉待发送条正文 → 只发正文，不带 json 尾行（编辑即脱钩）')
  {
    const edited = '方案 A，但迁移窗口推到下周'
    await open()
    await P((t) => window.__probe.declare(t), fenceChoice('要改一下再说吗？', ['方案 A', '方案 B']))
    await page.waitForSelector('#probe-transcript .w-block', { timeout: 8000 })
    await page.click('#probe-transcript .w-block .w-opt >> nth=0')
    await page.click('#probe-transcript .w-block .w-btn.primary')
    await page.waitForSelector('.w-strip', { timeout: 8000 })
    // 改正文（React 的 onChange 由 fill 的 input 事件驱动，与真人打字同一条路径）。
    await page.fill('.w-strip-body', edited)
    await page.waitForFunction(() => window.__probe.staged()[0]?.edited === true, null, { timeout: 8000 })
    const ui = await P(() => ({
      body: document.querySelector('.w-strip-body')?.value ?? '',
      note: (document.querySelector('.w-strip-acts .w-strip-hint')?.textContent ?? '').trim(),
      summary: (document.querySelector('.w-strip-payload summary')?.textContent ?? '').trim(),
    }))
    // 文案键：i18n `widget.stripEditedNote`（zh：正文改过了，只发正文）/ `widget.stripEdited`
    //（zh：已编辑：结构化数据不再随消息发送）。读者必须**在条上**看见脱钩，不能只在代码里"知道"。
    check('条上明说「正文改过了，只发正文」（不是只在代码里知道）', ui.note === '正文改过了，只发正文', head(ui.note))
    check('payload 折叠区标题改成「已编辑：结构化数据不再随消息发送」',
      ui.summary === '已编辑：结构化数据不再随消息发送', head(ui.summary))
    check('条上正文 = 读者改过的那句', ui.body === edited, head(ui.body))

    const sentBefore = await P(() => window.__probe.sent().length)
    await page.click('.w-strip-acts .w-btn.primary')
    await page.waitForFunction((n) => window.__probe.sent().length > n, sentBefore, { timeout: 8000 })
    const r = await P(() => {
      const v = window.__probe.sent().filter((c) => c.type === 'ask_batch' || c.type === 'ask')
      const cmd = v[v.length - 1]
      const texts = []
      if (cmd.type === 'ask_batch') {
        for (const m of cmd.payload.messages ?? []) for (const b of m.content ?? []) if (b.type === 'text') texts.push(String(b.content))
      } else texts.push(String(cmd.payload.text ?? ''))
      const text = texts.join('\n')
      const fences = [...text.matchAll(/\x60\x60\x60json\n([\s\S]*?)\n\x60\x60\x60/g)]
      return {
        type: cmd.type,
        text,
        fences: fences.length,
        hasUiId: text.includes('"ui_id"'),
        // 桥侧/渲染侧的读法：末尾那段 json 围栏能不能解析成动作信封
        decoded: (() => {
          try {
            const o = JSON.parse(fences[fences.length - 1]?.[1] ?? 'null')
            return !!o && typeof o === 'object' && 'ui_id' in o && 'action' in o
          } catch { return false }
        })(),
      }
    })
    check('发出的仍是一条普通 ask/ask_batch（编辑不换通道）', r.type === 'ask_batch' || r.type === 'ask', String(r.type))
    check('【§7】正文改过 → 消息里**没有** json 围栏（` ```json ` 一次都不出现）',
      r.fences === 0 && r.hasUiId === false, `fences=${r.fences} hasUiId=${r.hasUiId}`)
    check('【§7】末尾那段围栏也解析不出动作信封（decoded=false）', r.decoded === false, `decoded=${r.decoded}`)
    check('【§7】发出的正文就是读者改过的那句（不是原始的「方案 A」）',
      r.text === edited, head(r.text))
  }

  // ══ ④ 同会话两个组件：先 A 后 B，两条都在（B-3）══════════════════════════════
  console.log('\n④ 同会话两个组件：先点 A 再点 B，两条都留在待发送条队列里')
  {
    await open()
    await P((t) => window.__probe.declare(t), fenceTwo)
    await page.waitForFunction(() => document.querySelectorAll('#probe-transcript .w-block').length === 2, null, { timeout: 8000 })
    const blocks = await P(() => [...document.querySelectorAll('#probe-transcript .w-block')].map((b) => (b.textContent ?? '').trim().slice(0, 40)))
    check('一条消息里的两个围栏渲染成两个独立组件', blocks.length === 2, JSON.stringify(blocks))
    await page.click('#probe-transcript .w-block >> nth=0 >> .w-opt >> nth=0') // A → 方案 A
    await page.click('#probe-transcript .w-block >> nth=0 >> .w-btn.primary')
    await page.waitForSelector('.w-strip', { timeout: 8000 })
    await page.click('#probe-transcript .w-block >> nth=1 >> .w-opt >> nth=2') // B → 下周
    await page.click('#probe-transcript .w-block >> nth=1 >> .w-btn.primary')
    await page.waitForFunction(() => window.__probe.staged().length === 2, null, { timeout: 8000 })
    await frame(page)
    const r = await P(() => ({
      staged: window.__probe.staged().map((a) => ({ uiId: a.uiId, text: a.text })),
      stripBody: document.querySelector('.w-strip-body')?.value ?? '',
      queueNote: (document.querySelector('#probe-composer')?.textContent ?? '').match(/另有\s*\d+\s*条待发送动作排队中/)?.[0] ?? '',
      sent: window.__probe.sentTypes().filter((t) => t === 'ask' || t === 'ask_batch').length,
      ids: JSON.stringify(window.__probe.derived().map((x) => x.id)),
    }))
    check('两条动作都在（A 没有被 B 顶掉）', r.staged.length === 2, JSON.stringify(r.staged))
    check('两条的正文各自正确（A=方案 A，B=下周）', r.staged[0].text === '方案 A' && r.staged[1].text === '下周', JSON.stringify(r.staged))
    check('两个组件的实例 id 不同（无 id 围栏按 (块 id, 正文) 派生）', r.staged[0].uiId !== r.staged[1].uiId, r.ids)
    check('条上只显示最新一条（B），并说明还有 1 条在排队', r.stripBody === '下周' && r.queueNote.includes('另有 1 条待发送动作排队中'), JSON.stringify([r.stripBody, r.queueNote]))
    check('【红线】两个动作都没被自动发出去', r.sent === 0, `sent=${r.sent}`)
  }

  // ══ ⑤ 丢弃 A 只释放 A 的去重键（B 不受影响）══════════════════════════════════
  console.log('\n⑤ 丢弃 A：只释放 A 的去重键（A 能再次入队），B 照旧')
  {
    await open()
    await P((t) => window.__probe.declare(t), fenceTwo)
    await page.waitForFunction(() => document.querySelectorAll('#probe-transcript .w-block').length === 2, null, { timeout: 8000 })
    // 先点 B 再点 A：条上显示的是**最后**点的那条（A），于是「丢弃」丢的确实是 A。
    await page.click('#probe-transcript .w-block >> nth=1 >> .w-opt >> nth=0')
    await page.click('#probe-transcript .w-block >> nth=1 >> .w-btn.primary')
    await page.waitForSelector('.w-strip', { timeout: 8000 })
    await page.click('#probe-transcript .w-block >> nth=0 >> .w-opt >> nth=0')
    await page.click('#probe-transcript .w-block >> nth=0 >> .w-btn.primary')
    await page.waitForFunction(() => window.__probe.staged().length === 2, null, { timeout: 8000 })
    const aId = await P(() => window.__probe.staged()[1].uiId)
    await page.click('.w-strip-acts .w-btn:not(.primary)') // 丢弃 A
    await page.waitForFunction(() => window.__probe.staged().length === 1, null, { timeout: 8000 })
    const afterDiscard = await P(() => window.__probe.staged().map((a) => ({ uiId: a.uiId, text: a.text })))
    check('丢弃只移除 A（B 仍在队列里，正文不变）', afterDiscard.length === 1 && afterDiscard[0].text === '今晚', JSON.stringify(afterDiscard))
    // 重新点 A：去重键若没释放，这里会得 duplicate（「丢弃 → 再点」毫无反应）
    await page.click('#probe-transcript .w-block >> nth=0 >> .w-opt >> nth=0')
    await page.click('#probe-transcript .w-block >> nth=0 >> .w-btn.primary')
    await page.waitForFunction(() => window.__probe.staged().length === 2, null, { timeout: 8000 })
    const r = await P(() => ({
      staged: window.__probe.staged().map((a) => ({ uiId: a.uiId, text: a.text })),
      notice: (document.querySelector('#probe-transcript .w-block [aria-live="polite"]')?.textContent ?? '').trim(),
      sent: window.__probe.sentTypes().filter((t) => t === 'ask' || t === 'ask_batch').length,
    }))
    check('丢弃后重新点 A 能再次入队（去重键被释放）', r.staged.length === 2 && r.staged[1].uiId === aId, JSON.stringify(r.staged))
    check('重新入队时播报的是「已加入待发送条」而不是「已经提交过」', r.notice.includes('已加入待发送条') && !r.notice.includes('已经提交过'), head(r.notice))
    check('B 仍是原来那一条（没有被动过）', r.staged[0].text === '今晚', JSON.stringify(r.staged))
    check('【红线】丢弃/重新点选全程都没有发消息', r.sent === 0, `sent=${r.sent}`)
  }

  // ══ ⑥ 已回答态跨刷新（B-2：实例 id 两端同源）═════════════════════════════════
  console.log('\n⑥ 刷新后已回答态仍在（同一实例 id）：不能重复作答，也不能装作没答过')
  {
    const fence = fenceChoice('刷新后还认得这个组件吗？', ['认得', '不认得'])
    await open()
    await P((t) => window.__probe.declare(t), fence)
    await page.waitForSelector('#probe-transcript .w-block', { timeout: 8000 })
    await page.click('#probe-transcript .w-block .w-opt >> nth=0')
    await page.click('#probe-transcript .w-block .w-btn.primary')
    await page.waitForSelector('.w-strip', { timeout: 8000 })
    await page.click('.w-strip-acts .w-btn.primary')
    await page.waitForFunction(() => window.__probe.sentTypes().some((t) => t === 'ask_batch' || t === 'ask'), null, { timeout: 8000 })
    const sentText = await P(() => {
      const v = window.__probe.sent().filter((c) => c.type === 'ask_batch' || c.type === 'ask')
      const cmd = v[v.length - 1]
      const texts = []
      if (cmd.type === 'ask_batch') {
        for (const m of cmd.payload.messages ?? []) for (const b of m.content ?? []) if (b.type === 'text') texts.push(String(b.content))
      } else texts.push(String(cmd.payload.text ?? ''))
      return texts.join('\n')
    })
    await P((t) => window.__probe.consume([t]), sentText)
    await page.waitForSelector('#probe-transcript .rt-you', { timeout: 8000 })
    const before = await P(() => ({
      derived: window.__probe.derived(),
      declBlockId: window.__probe.blocks().find((b) => b.kind === 'assistant')?.id ?? null,
      instanceId: window.__probe.derived()[0]?.id ?? '',
      badges: [...document.querySelectorAll('#probe-transcript .w-block .w-badge')].map((n) => (n.textContent ?? '').trim()),
      disabled: [...document.querySelectorAll('#probe-transcript .w-block .w-opt')].map((n) => n.disabled),
    }))
    check('重放侧认出这条回答且渲染侧已显示「已发送」/ 已锁定（实例 id 两端同源，B-2）',
      before.derived.length === 1 && before.derived[0].answered !== null
      && before.badges.includes('已发送') && before.disabled.length === 2 && before.disabled.every(Boolean),
      JSON.stringify(before))

    // 真刷新：页面重载 → 全新 store（blockSeq 从头计）→ 把同一批事件重放一遍（= 会话记录回放）。
    // 如果实例 id 两端算法不一致（B-2 的原始 bug），重放出来的声明会拿到**另一个** id，
    // 于是这条回答找不到它的声明 → 组件又变成可作答的「新实例」。
    await page.reload({ waitUntil: 'domcontentloaded' })
    await page.waitForFunction(() => !!(window).__probe, null, { timeout: 30000 })
    await page.waitForSelector('textarea.input', { timeout: 20000 })
    await P(([f, t]) => {
      window.__probe.declare(f)
      window.__probe.consume([t])
    }, [fence, sentText])
    await page.waitForSelector('#probe-transcript .w-block', { timeout: 8000 })
    const after = await P(() => ({
      declBlockId: window.__probe.blocks().find((b) => b.kind === 'assistant')?.id ?? null,
      instanceId: window.__probe.derived()[0]?.id ?? '',
      derived: window.__probe.derived(),
      badges: [...document.querySelectorAll('#probe-transcript .w-block .w-badge')].map((n) => (n.textContent ?? '').trim()),
      disabled: [...document.querySelectorAll('#probe-transcript .w-block .w-opt')].map((n) => n.disabled),
      chips: document.querySelectorAll('#probe-transcript .rt-you .w-action').length,
      body: (document.querySelector('#probe-transcript .rt-you')?.textContent ?? '').trim(),
      staged: window.__probe.staged().length,
    }))
    // 声明块（实例 id 的 seed）必须重建成同一个 —— 这是「重放可复现」的可观测形态。
    // 用户块的 id 不参与比较：它刷新前来自暂存队列项、重放时来自自增，本来就不是同一个量。
    check('刷新后声明块 id 与实例 id 都不变（重放可复现）',
      after.declBlockId === before.declBlockId && after.instanceId === before.instanceId && after.instanceId !== '',
      JSON.stringify([before.declBlockId, after.declBlockId, before.instanceId, after.instanceId]))
    check('刷新后组件显示「已发送」（已回答态来自会话记录，不是内存）', after.badges.includes('已发送'), JSON.stringify(after.badges))
    check('刷新后不能重复作答（选项全部 disabled，且没人在待发送条上）', after.disabled.length === 2 && after.disabled.every(Boolean) && after.staged === 0, JSON.stringify([after.disabled, after.staged]))
    check('刷新后正文仍写明答案且不重复画 chip（去重）', after.chips === 0 && after.body.includes('认得'), JSON.stringify([after.chips, after.body]))
    check('刷新后重放侧仍然认出 answered（同一个 id）', after.derived.length === 1 && after.derived[0].answered !== null, JSON.stringify(after.derived))
  }

  // ══ ⑦ 只读范围：无 scope 的块整块降级为代码块（S-9）══════════════════════════
  console.log('\n⑦ 没有 widget scope 的块（任务结果 / 文件预览形态）整块降级为代码块')
  {
    await open()
    await P((t) => window.__probe.noScope(t), fenceChoice('这个块不该有按钮？', ['是', '否']))
    // 不用 waitForSelector：这一步的**预期**是「没有组件、只有代码块」，等一个不该存在的东西
    // 只会把失败写成超时。渲染屏障用两帧代替，然后把「该有的」和「不该有的」一起断言。
    await frame(page)
    const r = await P(() => {
      const host = document.getElementById('probe-noscope')
      return {
        block: host.querySelectorAll('.w-block').length,
        opts: host.querySelectorAll('.w-opt').length,
        btns: host.querySelectorAll('.w-btn').length,
        inputs: host.querySelectorAll('.w-input').length,
        codeblock: host.querySelectorAll('.codeblock').length,
        text: (host.querySelector('.codeblock')?.textContent ?? '').trim().slice(0, 120),
        // 原始声明正文是否还在（降级不等于吞内容）：序列化后的围栏里必有 "component"
        bodyShown: (host.textContent ?? '').includes('"component"'),
      }
    })
    check('没有 scope → 不渲染组件（整块降级）', r.block === 0, `w-block=${r.block}`)
    check('没有任何组件交互控件（选项/按钮/输入框）', r.opts + r.btns + r.inputs === 0, JSON.stringify([r.opts, r.btns, r.inputs]))
    check('原文仍在代码块里，且语言标签是 hai-ui（降级不等于吞内容）',
      r.codeblock === 1 && r.text.includes('hai-ui') && r.bodyShown === true, JSON.stringify([r.codeblock, r.text, r.bodyShown]))
  }

  // ══ ⑧ 流式未闭合围栏：不崩、不提前渲染组件 ═════════════════════════════════════
  console.log('\n⑧ 流式半截围栏：不崩、不提前渲染组件（骨架），闭合后才成组件')
  {
    await open()
    const full = fenceChoice('流式写入中…', ['甲', '乙'])
    const partial = full.slice(0, Math.floor(full.length * 0.6))
    await P(([t]) => window.__probe.stream(t, true), [partial])
    await page.waitForSelector('#probe-stream .w-skeleton', { timeout: 8000 })
    const r1 = await P(() => {
      const host = document.getElementById('probe-stream')
      return {
        skeleton: host.querySelectorAll('.w-skeleton').length,
        block: host.querySelectorAll('.w-block').length,
        opts: host.querySelectorAll('.w-opt').length,
        hint: (host.textContent ?? '').includes('正在生成组件'),
      }
    })
    check('半截 JSON → 骨架，不是组件', r1.skeleton === 1 && r1.block === 0 && r1.opts === 0, JSON.stringify(r1))
    check('骨架说明「正在生成组件…」（读者知道它在等什么）', r1.hint === true)
    await P(([t]) => window.__probe.stream(t, true), [full])
    await page.waitForSelector('#probe-stream .w-block', { timeout: 8000 })
    const r2 = await P(() => {
      const host = document.getElementById('probe-stream')
      return {
        skeleton: host.querySelectorAll('.w-skeleton').length,
        block: host.querySelectorAll('.w-block').length,
        opts: host.querySelectorAll('.w-opt').length,
      }
    })
    check('围栏闭合后（仍是 streaming）渲染成组件，骨架消失', r2.block === 1 && r2.opts === 2 && r2.skeleton === 0, JSON.stringify(r2))
    await P(([t]) => window.__probe.stream(t, false), [full])
    await frame(page)
    check('流式结束后仍是一个组件（不闪回骨架）', (await P(() => document.querySelectorAll('#probe-stream .w-block').length)) === 1)
  }

  // ══ ⑨ 键盘可达：Tab 到选项与发送按钮，:focus-visible 有可见轮廓 ═══════════════
  console.log('\n⑨ 键盘：Tab 能到选项与「发送」，:focus-visible 有可见轮廓')
  {
    await open()
    await P((t) => window.__probe.declare(t), fenceChoice('用键盘选一个？', ['选项一', '选项二']))
    await page.waitForSelector('#probe-transcript .w-block', { timeout: 8000 })
    await page.click('#probe-transcript .w-block .w-opt >> nth=0')
    const ring = (sel) => P((s) => {
      const el = document.activeElement
      const cs = el ? getComputedStyle(el) : null
      return {
        matches: !!el && el.matches(s),
        focusVisible: !!el && el.matches(':focus-visible'),
        outlineStyle: cs?.outlineStyle ?? '',
        outlineWidth: cs ? parseFloat(cs.outlineWidth) : 0,
        outlineColor: cs?.outlineColor ?? '',
        tag: el?.tagName ?? '',
        cls: el?.className ?? '',
      }
    }, sel)
    // 选项是原生 <button>：点一下先落到它上面，再按 Tab —— 选项组按 roving tabindex 只占一个
    // Tab 位，所以下一个 Tab 位就是组件自己的「确定」按钮。
    const onOpt = await ring('.w-opt')
    check('选项是可聚焦的按钮（焦点真的落在 .w-opt 上）', onOpt.matches && onOpt.tag === 'BUTTON', JSON.stringify(onOpt))
    await page.keyboard.press('Tab')
    const onSubmit = await ring('.w-block .w-btn.primary')
    check('Tab 从选项走到组件的「确定」按钮', onSubmit.matches, JSON.stringify([onSubmit.tag, onSubmit.cls]))
    check('键盘聚焦时 :focus-visible 命中，且有可见轮廓（2px 实线）',
      onSubmit.focusVisible && onSubmit.outlineStyle === 'solid' && onSubmit.outlineWidth >= 2 && onSubmit.outlineColor !== 'rgba(0, 0, 0, 0)',
      JSON.stringify([onSubmit.focusVisible, onSubmit.outlineStyle, onSubmit.outlineWidth, onSubmit.outlineColor]))
    await page.keyboard.press('Shift+Tab')
    const backOpt = await ring('.w-opt')
    check('Shift+Tab 回到选项，选项同样有可见轮廓',
      backOpt.matches && backOpt.focusVisible && backOpt.outlineWidth >= 2, JSON.stringify(backOpt))
    // 提交（点组件的「确定」）→ 待发送条出现；接下来整条链路只用键盘。
    await page.click('#probe-transcript .w-block .w-btn.primary')
    await page.waitForSelector('.w-strip', { timeout: 8000 })
    // 待发送条的「发送」：从正文 textarea 起 Tab，直到落在发送按钮上（顺序里还夹着 payload 折叠项与「丢弃」）
    const sentBefore = await P(() => window.__probe.sent().length)
    await page.focus('.w-strip-body')
    let found = null
    for (let i = 0; i < 5; i++) {
      await page.keyboard.press('Tab')
      const st = await ring('.w-strip-acts .w-btn.primary')
      if (st.matches) { found = st; break }
    }
    check('Tab 能走到待发送条的「发送」按钮', !!found?.matches, JSON.stringify(found))
    check('「发送」按钮键盘聚焦时也有可见轮廓', !!found && found.focusVisible && found.outlineWidth >= 2, JSON.stringify(found))
    await page.keyboard.press('Enter')
    await page.waitForFunction((n) => window.__probe.sent().length > n, sentBefore, { timeout: 8000 })
    check('回车真的把这条动作发出去了（键盘能完成整条链路）',
      (await P(() => window.__probe.sentTypes().filter((t) => t === 'ask_batch' || t === 'ask').length)) === 1,
      JSON.stringify(await P(() => window.__probe.sentTypes())))
  }

  // ══ ⑩ 切主题不重挂组件（R1）═══════════════════════════════════════════════════
  console.log('\n⑩ 切主题不重挂：同一批 DOM 节点仍是同一批（节点 identity，不是比文本）')
  {
    await open()
    await P((t) => window.__probe.declare(t), fenceChoice('切主题别把我弄丢', ['甲', '乙', '丙']))
    await page.waitForSelector('#probe-transcript .w-block', { timeout: 8000 })
    // 只选中（方案丙）——这是**局部 state**（不落 store），所以「重挂就会丢」才是可观测的。
    await page.click('#probe-transcript .w-block .w-opt >> nth=2')
    await page.waitForFunction(() => !document.querySelector('#probe-transcript .w-block .w-btn.primary')?.disabled, null, { timeout: 8000 })
    const before = await P(() => {
      const w = window
      w.__nodes = [...document.querySelectorAll('#probe-transcript .w-block, #probe-transcript .w-opt, #probe-transcript .w-btn')]
      return {
        n: w.__nodes.length,
        ticks: window.__probe.themeTicks(),
        checked: [...document.querySelectorAll('#probe-transcript .w-opt')].map((n) => n.getAttribute('aria-checked')),
        submitDisabled: document.querySelector('#probe-transcript .w-block .w-btn.primary')?.disabled ?? null,
        paper: getComputedStyle(document.body).backgroundColor,
      }
    })
    await P(() => window.__probe.setTheme('paper'))
    // 观测点：主题驱动的渲染真的发生了（useResolvedTheme 的 tick 增加）——
    // 否则「节点没变」在「主题根本没生效」时也是真，那是一条空断言。
    await page.waitForFunction((t) => window.__probe.themeTicks() > t, before.ticks, { timeout: 8000 })
    await frame(page)
    const after = await P(() => {
      const w = window
      const now = [...document.querySelectorAll('#probe-transcript .w-block, #probe-transcript .w-opt, #probe-transcript .w-btn')]
      return {
        same: now.length === w.__nodes.length && now.every((el, i) => el === w.__nodes[i]),
        n: now.length,
        ticks: window.__probe.themeTicks(),
        checked: [...document.querySelectorAll('#probe-transcript .w-opt')].map((n) => n.getAttribute('aria-checked')),
        submitDisabled: document.querySelector('#probe-transcript .w-block .w-btn.primary')?.disabled ?? null,
        theme: document.documentElement.getAttribute('data-theme'),
        paper: getComputedStyle(document.body).backgroundColor,
      }
    })
    check('主题真的切了（data-theme=paper）', after.theme === 'paper', String(after.theme))
    // 判 tick **增加**（= 一次主题驱动的渲染真的发生了）。以前这里写的是 `after.n === before.n`：
    // 那与下一条的节点数判据重复，名字却叫「重渲染真的发生了」—— 名字骗人，删/改二选一，这里改。
    check('主题驱动的重渲染真的发生了（否则下一条是空断言）', after.ticks > before.ticks, `ticks ${before.ticks} → ${after.ticks}`)
    check('【R1】同一批 DOM 节点就是同一批（逐个数 === 同一个元素）', after.same === true, `before=${before.n} after=${after.n}`)
    check('组件的局部 state 没丢（仍选中「丙」，确定按钮仍可点）',
      JSON.stringify(after.checked) === JSON.stringify(before.checked) && after.checked[2] === 'true' && after.submitDisabled === false,
      JSON.stringify([before.checked, after.checked, after.submitDisabled]))
    // 切回去：同一个方向也要成立（不是「切到 paper 恰好没重渲染」的巧合）
    await P(() => window.__probe.setTheme('ink'))
    await page.waitForFunction(() => document.documentElement.getAttribute('data-theme') === 'ink', null, { timeout: 8000 })
    await frame(page)
    const back = await P(() => {
      const w = window
      const now = [...document.querySelectorAll('#probe-transcript .w-block, #probe-transcript .w-opt, #probe-transcript .w-btn')]
      return { same: now.length === w.__nodes.length && now.every((el, i) => el === w.__nodes[i]) }
    })
    check('切回深色仍是同一批节点', back.same === true)
  }

  // ══ ⑪ 其余四种 kind 也渲染成原生控件（multi / confirm / form / text）═══════════
  //
  // ①～⑩ 全部用 choice（那是主链路）。但协议 §2 的五个 kind 是同一份词表，
  // 「某个 kind 渲染不出来」在 UI 上表现为一块空白 + 一个「组件格式有误」，与通道逻辑无关
  // 却一样致命 —— 所以这里一次性把另外四种钉住（只判控件形状，不重复走发送链路）。
  console.log('\n⑪ 其余四种 kind 渲染成原生控件（multi / confirm / form / text）')
  {
    const fenceKinds = '```hai-ui\n' + JSON.stringify({
      v: 1,
      id: 'w-kinds',
      component: {
        kind: 'multi',
        question: '多选：勾几个？',
        spec: { options: [{ id: 'a', label: '甲' }, { id: 'b', label: '乙' }], min: 1, max: 2 },
      },
    }) + '\n```' + '\n\n' + '```hai-ui\n' + JSON.stringify({
      v: 1,
      id: 'w-confirm',
      component: { kind: 'confirm', question: '确认：继续吗？', spec: { okLabel: '继续', cancelLabel: '停下', reason: true } },
    }) + '\n```' + '\n\n' + '```hai-ui\n' + JSON.stringify({
      v: 1,
      id: 'w-form',
      component: {
        kind: 'form',
        question: '表单：填两格',
        spec: {
          fields: [
            { id: 'name', label: '名称', type: 'text', required: true },
            { id: 'retries', label: '重试次数', type: 'number' },
          ],
        },
      },
    }) + '\n```' + '\n\n' + '```hai-ui\n' + JSON.stringify({
      v: 1,
      id: 'w-text',
      component: { kind: 'text', question: '文本：随便说点什么', spec: {} },
    }) + '\n```'
    await open()
    await P((t) => window.__probe.declare(t), fenceKinds)
    await page.waitForFunction(() => document.querySelectorAll('#probe-transcript .w-block').length === 4, null, { timeout: 8000 })
    const r = await P(() => {
      const blocks = [...document.querySelectorAll('#probe-transcript .w-block')]
      const byQ = (q) => blocks.find((b) => (b.textContent ?? '').includes(q)) ?? null
      const multi = byQ('多选：勾几个？')
      const confirm = byQ('确认：继续吗？')
      const form = byQ('表单：填两格')
      const text = byQ('文本：随便说点什么')
      return {
        n: blocks.length,
        multiGroup: multi?.querySelector('.w-opts')?.getAttribute('role'),
        multiRoles: [...(multi?.querySelectorAll('.w-opt') ?? [])].map((n) => n.getAttribute('role')),
        multiChecked: [...(multi?.querySelectorAll('.w-opt') ?? [])].map((n) => n.getAttribute('aria-checked')),
        confirmBtns: [...(confirm?.querySelectorAll('.w-foot .w-btn') ?? [])].map((n) => (n.textContent ?? '').trim()),
        confirmReason: (confirm?.querySelectorAll('.w-input') ?? []).length,
        formInputs: [...(form?.querySelectorAll('.w-input') ?? [])].map((n) => n.getAttribute('type') ?? n.tagName),
        formRequired: (form?.querySelector('.w-req')?.textContent ?? '') === '*',
        formSubmitDisabled: form?.querySelector('.w-btn.primary')?.disabled ?? null,
        textInput: (text?.querySelectorAll('.w-input') ?? []).length,
        textPh: text?.querySelector('.w-input')?.getAttribute('placeholder') ?? '',
        textSubmitDisabled: text?.querySelector('.w-btn.primary')?.disabled ?? null,
      }
    })
    check('一条消息里的四个围栏 → 四个组件', r.n === 4, `n=${r.n}`)
    check('multi 是 checkbox 组（role=group + aria-checked，多选语义）',
      r.multiGroup === 'group' && JSON.stringify(r.multiRoles) === JSON.stringify(['checkbox', 'checkbox']) && JSON.stringify(r.multiChecked) === JSON.stringify(['false', 'false']),
      JSON.stringify([r.multiGroup, r.multiRoles, r.multiChecked]))
    check('confirm 是两颗按钮（文案来自声明的 okLabel/cancelLabel），不另画「确定」',
      JSON.stringify(r.confirmBtns) === JSON.stringify(['继续', '停下']), JSON.stringify(r.confirmBtns))
    check('confirm.reason=true 时理由输入框就在（点了「否」会一起带上）', r.confirmReason === 1, `inputs=${r.confirmReason}`)
    check('form 按字段声明渲染（text + number 两种 input，required 有标记，必填未填时不可提交）',
      JSON.stringify(r.formInputs) === JSON.stringify(['text', 'number']) && r.formRequired === true && r.formSubmitDisabled === true,
      JSON.stringify([r.formInputs, r.formRequired, r.formSubmitDisabled]))
    check('text 是一个输入框 + 提交按钮（未输入时不可提交）', r.textInput === 1 && r.textSubmitDisabled === true && r.textPh !== '', JSON.stringify([r.textInput, r.textSubmitDisabled, r.textPh]))

    // F7 状态机（R1 Major）：confirm 点一颗 = 立刻进待发送条；待发送/丢弃后都不能画成
    // 「已回答」—— data-answered /「你选的」只认 answeredPick（重放出来的事实），不认本地 pick。
    const confirmBlock = page.locator('#probe-transcript .w-block', { hasText: '确认：继续吗？' })
    await confirmBlock.locator('.w-foot .w-btn').first().click()
    await page.waitForSelector('.w-strip', { timeout: 8000 })
    await frame(page)
    const readConfirm = () => {
      const block = [...document.querySelectorAll('#probe-transcript .w-block')]
        .find((b) => (b.textContent ?? '').includes('确认：继续吗？'))
      return {
        answered: [...(block?.querySelectorAll('.w-btn') ?? [])].map((b) => b.getAttribute('data-answered')),
        ans: [...(block?.querySelectorAll('.w-opt-ans') ?? [])].length,
        disabled: [...(block?.querySelectorAll('.w-btn') ?? [])].map((b) => b.disabled),
        badge: [...(block?.querySelectorAll('.w-badge') ?? [])].map((n) => (n.textContent ?? '').trim()),
        staged: window.__probe.staged().length,
      }
    }
    const pendingConfirm = await P(readConfirm)
    check('confirm 入待发送条时：不画「已回答」留痕，两颗按钮锁定，徽标「待发送」',
      pendingConfirm.answered.every((v) => v !== '1') && pendingConfirm.ans === 0
      && pendingConfirm.disabled.every(Boolean) && pendingConfirm.badge.includes('待发送'),
      JSON.stringify(pendingConfirm))
    await page.click('.w-strip-acts .w-btn:not(.primary)') // 丢弃
    await page.waitForFunction(() => !document.querySelector('.w-strip'), null, { timeout: 8000 })
    await frame(page)
    const afterDiscardConfirm = await P(readConfirm)
    check('confirm 丢弃后：回到未回答样式且可以再点（不会卡在已回答/禁用）',
      afterDiscardConfirm.answered.every((v) => v !== '1') && afterDiscardConfirm.ans === 0
      && afterDiscardConfirm.disabled.every((v) => v === false) && afterDiscardConfirm.staged === 0,
      JSON.stringify(afterDiscardConfirm))
  }

  check('全程无页面/控制台报错', errs.length === 0, errs.join(' | '))

  await browser.close()
  browser = undefined
  cleanup()
  if (fails.length) {
    console.error(`\n[verify] hai-ui 交互组件回归失败 ${fails.length} 项：\n  - ${fails.join('\n  - ')}`)
    process.exit(1)
  }
  console.log('\n[verify] hai-ui 交互组件回归全部通过')
} catch (e) {
  if (browser) await browser.close().catch(() => {})
  cleanup()
  const code = isPrecondition(e) ? 2 : 1
  console.error(code === 2 ? `[verify] 前置不满足（exit 2）：${e.message}` : `[verify] FAIL：${e?.stack ?? e}`)
  process.exit(code)
}
