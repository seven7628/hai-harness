// 量 live view 里每个 block 的文本规模（2026-11-09）。
//
// 背景：用户报「会话一直卡住」。实测 renderer 主线程热点在 **文字排版**
// （font/text shaping），且 Chromium 持续刷 `box_fragment_painter.cc NOTREACH`
// （paint 失败）。→ 怀疑某个 block 里塞了**超长文本**，Chromium 排版/paint 崩掉。
//
// 用法：node lab/probe-block-text-size.mjs [事件文件]
import { build } from 'esbuild'
import { existsSync, mkdtempSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { padEnd, padStart } from './lib/fmt.mjs'

const __dirname = dirname(fileURLToPath(import.meta.url))
const require = createRequire(import.meta.url)
// 事件文件：argv[2] 或 LAB_EVENTS。**不再硬编码别人机器上的路径**（20-perf.md §2.3
// 「仪器本身的三个洞」）：缺失/不存在时打印用法并 exit 1 —— ENOENT 堆栈会冒充成探针结论。
const EVENTS = process.argv[2] || process.env.LAB_EVENTS || ''
if (!EVENTS) {
  const self = fileURLToPath(import.meta.url).split('/').pop()
  console.error(`用法：node lab/${self} <事件文件.jsonl>`)
  console.error(`  或 LAB_EVENTS=<事件文件.jsonl> node lab/${self}`)
  console.error('  取一份本机事件：ls ~/.go-code/events/*/*.jsonl | head -1')
  process.exit(1)
}
if (!existsSync(EVENTS)) {
  console.error(`事件文件不存在：${EVENTS}`)
  console.error('  取一份本机事件：ls ~/.go-code/events/*/*.jsonl | head -1')
  process.exit(1)
}
const SID = 's-size'

const dir = mkdtempSync(join(tmpdir(), 'block-size-'))
const outfile = join(dir, 'store.cjs')
await build({
  entryPoints: [join(__dirname, '../src/store/useAppStore.ts')],
  bundle: true, format: 'cjs', platform: 'node', outfile, logLevel: 'silent',
  loader: { '.md': 'text', '.svg': 'text', '.png': 'dataurl' },
})
const mem = new Map()
global.localStorage = { getItem: (k) => mem.get(k) ?? null, setItem: (k, v) => mem.set(k, String(v)), removeItem: (k) => mem.delete(k) }
global.window = {
  localStorage: global.localStorage,
  matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
  addEventListener() {}, removeEventListener() {},
  desktop: { startBridge: async () => ({ ok: true }), command: async () => ({ ok: true }), onEvent: () => () => {}, onExit: () => () => {} },
}
const { useAppStore, dispatchEvent } = require(outfile)
const st = () => useAppStore.getState()
useAppStore.setState({
  workspace: '/ws', activeSessionId: SID, bridgeStatus: 'running', views: {},
  sessions: [{ id: SID, title: 'P' }], projects: [{ path: '/ws', sessions: [{ id: SID, title: 'P' }] }],
  blocks: [], runNodes: [], approvals: [], diffs: [], todos: [], turns: [], usage: {}, costUsd: 0,
  streaming: false, pendingQueue: [], toolStartTs: {}, thinkStartTs: {}, turnThinkMs: {},
  recentSessions: [], titleOverrides: {}, settings: { provider: { active: 'p' } }, model: 'm', provider: 'p',
})

const all = []
for (const line of readFileSync(EVENTS, 'utf8').split('\n')) {
  const s = line.trim()
  if (!s) continue
  try { const o = JSON.parse(s); if (o && o.event_type) all.push(o) } catch { /* 半行 */ }
}
for (const e of all) dispatchEvent({ ...e, session_id: SID })

const v = st().views[SID]
const blocks = v?.blocks ?? []
console.log(`事件文件：${EVENTS}`)
console.log(`blocks=${blocks.length}`)

// 量每个 block 的「渲染文本量」
function textLen(b) {
  switch (b.kind) {
    case 'user': return (b.text ?? '').length
    case 'assistant': return (b.text ?? '').length + (b.thinking ?? '').length
    case 'tool': return (b.args ?? '').length + (b.result ?? '').length + (b.liveTail ?? '').length
    case 'agent': return b.items.reduce((a, it) => a + (it.text ?? '').length + (it.result ?? '').length, 0)
    default: return 0
  }
}
const sizes = blocks.map((b) => ({ kind: b.kind, id: b.id, len: textLen(b), name: b.name ?? b.label ?? '' }))
sizes.sort((a, b) => b.len - a.len)
console.log('')
console.log('文本量最大的 15 个 block：')
console.log(`${padEnd('kind', 10)} ${padEnd('id', 11)} ${padStart('len', 10)}  name`)
for (const s of sizes.slice(0, 15)) console.log(`${padEnd(s.kind, 10)} ${padEnd(s.id, 11)} ${padStart(s.len, 10)}  ${String(s.name).slice(0, 40)}`)
const total = sizes.reduce((a, x) => a + x.len, 0)
console.log('')
console.log(`全部 block 文本合计：${total} 字符（${(total / 1048576).toFixed(1)} MB）`)
const over = sizes.filter((s) => s.len > 100000)
console.log(`超过 100k 字符的 block：${over.length} 个`)
for (const s of over.slice(0, 10)) console.log(`   ${s.kind} id=${s.id} len=${s.len} name=${String(s.name).slice(0, 30)}`)
