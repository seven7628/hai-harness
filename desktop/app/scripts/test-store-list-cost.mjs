// 清单价（cost / list cost）在客户端 store 里的两条路径回归。
//
// 背景（2026-11-30 报障）：订阅/额度端点（OpenCode Zen Go 等）每笔实收 0，桥已经给了
// ListTotal，但状态栏仍是 `cost $0`。真因是**镜像方向漏了一个字段**：
//   setView → viewFields(nv)   （视图 → 顶层，状态栏读顶层）
// 只在反向的 topViewFields 里加了字段 —— 值永远上不来。
//
// 这两条用例钉住：
//   ① 实时 llm_end（cost_usd=0 + list_cost_usd>0）→ 顶层 costUsd=0、listCostUsd>0；
//   ② checkpoint 落地（list_cost_usd）→ 视图与顶层都拿得到（刷新/重开会话不丢）。
//
// 用法：npm run test:store:list-cost
import { build } from 'esbuild'
import assert from 'node:assert'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

const dir = mkdtempSync(join(tmpdir(), 'store-list-cost-'))
const outfile = join(dir, 'store.cjs')
await build({
  entryPoints: [join(__dirname, '../src/store/useAppStore.ts')],
  bundle: true, format: 'cjs', platform: 'node', outfile, logLevel: 'silent', plugins: [assetPlugin],
})
const { useAppStore, dispatchEvent, hydrateCheckpoint } = require(outfile)

function setup() {
  useAppStore.setState({
    workspace: '/mock/w', activeSessionId: 's1', bridgeStatus: 'running',
    sessions: [{ id: 's1', title: 't' }], projects: [{ path: '/mock/w', sessions: [{ id: 's1', title: 't' }] }],
    views: {}, streaming: false, pendingQueue: [], blocks: [], runNodes: [], approvals: [], diffs: [], todos: [],
    usage: { input: 0, output: 0, cacheRead: 0, reasoning: 0 }, turns: [],
    costUsd: 0, listCostUsd: 0, toolStartTs: {}, rightExpanded: false,
  })
}
const EV = (t, p = {}) => dispatchEvent({ event_type: t, session_id: 's1', ...p })

// ===== ① 实时 llm_end：实收 0、清单价 0.021 =====
setup()
EV('llm_start', { run_id: 'r1', request_id: 'q1', model: 'deepseek-v4.1-flash' })
EV('llm_end', {
  run_id: 'r1', request_id: 'q1', model: 'deepseek-v4.1-flash', content: 'hi',
  usage: { Input: 100000, Output: 10000 },
  cost_usd: 0, list_cost_usd: 0.021,
})
let st = useAppStore.getState()
assert.strictEqual(st.views.s1?.costUsd, 0, '实收应为 0（订阅内）')
assert.ok(Math.abs((st.views.s1?.listCostUsd ?? -1) - 0.021) < 1e-9, `视图清单价 = ${st.views.s1?.listCostUsd}, want 0.021`)
assert.ok(Math.abs(st.listCostUsd - 0.021) < 1e-9, `顶层清单价 = ${st.listCostUsd}（状态栏读它）, want 0.021`)
assert.strictEqual(st.costUsd, 0, '顶层实收应为 0')
console.log('PASS ① 实时 llm_end：cost 0 / list 0.021 且镜像到顶层')

// 再来一轮：累加而不是覆盖
EV('llm_start', { run_id: 'r1', request_id: 'q2', model: 'deepseek-v4.1-flash' })
EV('llm_end', {
  run_id: 'r1', request_id: 'q2', model: 'deepseek-v4.1-flash', content: 'hi2',
  usage: { Input: 100000, Output: 10000 }, cost_usd: 0, list_cost_usd: 0.021,
})
st = useAppStore.getState()
assert.ok(Math.abs(st.listCostUsd - 0.042) < 1e-9, `两轮应累计到 0.042，实际 ${st.listCostUsd}`)
console.log('PASS ② 多轮累加：0.021 × 2 = 0.042')

// ===== ③ checkpoint 落地：刷新后「≈」不丢 =====
setup()
hydrateCheckpoint('s1', {
  schema_version: 1, blocks: [], run_nodes: [], turns: [],
  usage: { Input: 100000, Output: 10000 },
  cost_usd: 0, list_cost_usd: 0.021,
  degraded: false,
}, 1, { revision: 1, clearGeneration: 0, degraded: false })
st = useAppStore.getState()
assert.strictEqual(st.views.s1?.costUsd ?? -1, 0, 'checkpoint 实收 0')
assert.ok(Math.abs((st.views.s1?.listCostUsd ?? -1) - 0.021) < 1e-9, `checkpoint 清单价 = ${st.views.s1?.listCostUsd}`)
assert.ok(Math.abs(st.listCostUsd - 0.021) < 1e-9, `checkpoint 后顶层清单价 = ${st.listCostUsd}`)
console.log('PASS ③ checkpoint：视图与顶层都带清单价')

console.log('\n全部通过')
