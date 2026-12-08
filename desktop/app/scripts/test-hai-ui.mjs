// 原生组件（```hai-ui）动作 → 待发送条的 store 行为回归（B-3）。
//
// 为什么单独一个脚本：`stageWidgetAction` 是通道 ② 的**唯一入口**（协议 §1：绝不推进回合），
// 它只改 store 里的一格状态，不经过任何 UI —— 浏览器 e2e 覆盖不到「两个组件各自 stage」这种
// 纯状态语义，而单槽实现（B-3 之前）的真实后果恰恰全在状态里：
//   先点 A 再点 B → A 的回答消失、A 的 `pending` 永不复位、A 的去重键还在 → 再点 A 变 duplicate。
//
// 覆盖（与 W9-BRIEF 的验收逐条对应）：
//   ① 两个组件各自 stage 不互相顶掉；
//   ② 发送 A 后 B 仍在；
//   ③ 丢弃 A 后 A 的去重键被释放（可以再次 stage）；
//   ④ 同一动作重复 stage 被去重（duplicate）；
//   ⑤ payload > 2 KB 被拒；
//   ⑥ 跨会话 stage 被拒。
//
// 用法：cd desktop/app && node scripts/test-hai-ui.mjs（或 npm run test:hai-ui）
import { build } from 'esbuild'
import assert from 'node:assert'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

// store 模块加载期会读 localStorage（项目树/偏好）与带 `?raw` 后缀的静态资源。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const dir = mkdtempSync(join(tmpdir(), 'hai-ui-'))
const outfile = join(dir, 'store-bundle.cjs')
const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

await build({
  entryPoints: [join(__dirname, '../src/store/useAppStore.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  plugins: [assetPlugin],
})
const { useAppStore, widgetDraftKey } = require(outfile)

const WS = '/mock/w'
const S1 = 's1'
const draftKey = widgetDraftKey(WS, S1)

function setup() {
  scenario++
  useAppStore.setState({
    workspace: WS,
    activeSessionId: S1,
    bridgeStatus: 'running',
    sessions: [{ id: S1, title: 't' }],
    projects: [{ path: WS, sessions: [{ id: S1, title: 't' }] }],
    views: {},
    streaming: false,
    pendingQueue: [],
    blocks: [],
    runNodes: [],
    approvals: [],
    diffs: [],
    todos: [],
    usage: { input: 0, output: 0, cacheRead: 0, reasoning: 0 },
    turns: [],
    costUsd: 0,
    toolStartTs: {},
    stagedWidgetActions: {},
    widgetRuntime: {},
  })
}

const staged = () => useAppStore.getState().stagedWidgetActions[draftKey] ?? []
const stagedIds = () => staged().map((a) => a.uiId)
// 去重表是**模块级内存**（与待发送条同寿命，刷新即清），跨场景不会自己清空 ——
// 每个场景给 data 打个场景号，场景之间才不会互相判 duplicate。
let scenario = 0
const stage = (uiId, text, extra = {}) =>
  useAppStore.getState().stageWidgetAction({
    sessionId: S1,
    uiId,
    blockId: 'm-1',
    kind: 'choice',
    text,
    data: { option: uiId, sc: scenario },
    ...extra,
  })

let pass = 0
const ok = (m) => {
  pass++
  console.log(`  ✅ ${m}`)
}

// ── ① 两个组件各自 stage 不互相顶掉 ────────────────────────────────────────────
setup()
assert.equal(stage('w-a', '用方案 A'), 'staged')
assert.equal(stage('w-b', '用方案 B'), 'staged')
assert.deepEqual(stagedIds(), ['w-a', 'w-b'], '两个组件必须各占一格（单槽时 B 会把 A 顶掉）')
assert.equal(staged().find((a) => a.uiId === 'w-a')?.text, '用方案 A', 'A 的正文不能被 B 覆盖')
ok('① 两个组件各自 stage，互不覆盖（数组里两条都在）')

// ── ② 发送 A 后 B 仍在 ────────────────────────────────────────────────────────
useAppStore.getState().clearStagedWidgetAction(draftKey, 'w-a')
assert.deepEqual(stagedIds(), ['w-b'], '发送 A 之后只剩 B')
assert.equal(staged()[0]?.text, '用方案 B')
// 发出去的动作不该再来一次：去重键保留 → 再 stage A 得 duplicate
assert.equal(stage('w-a', '用方案 A'), 'duplicate', '已发送的动作保留去重键（不许重复发）')
ok('② 发送 A 后 B 仍在；已发送的 A 再点得 duplicate')

// ── ③ 丢弃 A 后 A 的去重键被释放（可再次 stage）─────────────────────────────────
setup()
assert.equal(stage('w-a', '用方案 A'), 'staged')
assert.equal(stage('w-b', '用方案 B'), 'staged')
useAppStore.getState().discardStagedAction(draftKey, 'w-a')
assert.deepEqual(stagedIds(), ['w-b'], '丢弃只移除 A 那一条')
assert.equal(stage('w-a', '用方案 A'), 'staged', '丢弃后去重键必须释放（否则「丢弃 → 再点」毫无反应）')
assert.deepEqual(stagedIds(), ['w-b', 'w-a'], '重新 stage 的 A 追加在末尾（条上显示最新一条）')
ok('③ 丢弃 A：只移除 A、去重键释放（可再次 stage）、B 不受影响')

// ── ④ 同一动作重复 stage 被去重 ───────────────────────────────────────────────
setup()
assert.equal(stage('w-a', '用方案 A'), 'staged')
assert.equal(stage('w-a', '用方案 A'), 'duplicate', '同一 (会话,实例,动作,data) 24h 内只接受一次')
assert.deepEqual(stagedIds(), ['w-a'], '去重不产生第二条')
ok('④ 同一动作重复 stage → duplicate，槽位仍只有一条')

// ── ⑤ payload > 2 KB 被拒 ─────────────────────────────────────────────────────
setup()
const big = 'x'.repeat(2100)
assert.equal(stage('w-big', '大 payload', { data: { blob: big } }), 'rejected')
assert.deepEqual(stagedIds(), [], '超限动作不得入槽')
assert.equal(stage('w-big', '大 payload', { data: { blob: 'x'.repeat(1900) } }), 'staged', '1.9 KB 仍然合法（上限 2 KB）')
ok('⑤ payload > 2 KB 被拒；1.9 KB 通过')

// ── ⑥ 跨会话 stage 被拒 ───────────────────────────────────────────────────────
setup()
assert.equal(
  useAppStore.getState().stageWidgetAction({ sessionId: 's2', uiId: 'w-x', kind: 'choice', text: 'x', data: { option: 'a' } }),
  'rejected',
  'sessionId 不是活跃会话 → rejected（子 agent 转录复用同一个 Markdown，漏判会写进主会话）',
)
assert.deepEqual(stagedIds(), [])
assert.equal(stage('w-x', '当前会话'), 'staged')
ok('⑥ 跨会话 stage 被拒，当前会话正常')

// ── ⑦ 编辑按 uiId 定位（只有那一条变成 edited，其余不动）─────────────────────────
setup()
assert.equal(stage('w-a', 'A'), 'staged')
assert.equal(stage('w-b', 'B'), 'staged')
useAppStore.getState().editStagedAction(draftKey, 'w-a', 'A（改过）')
assert.equal(staged()[0]?.text, 'A（改过）')
assert.equal(staged()[0]?.edited, true, '改过正文 → 与 payload 脱钩（协议 §7）')
assert.equal(staged()[1]?.edited, false, 'B 不受影响')
assert.equal(useAppStore.getState().stageWidgetAction({ sessionId: S1, uiId: 'w-c', kind: 'choice', text: 'C' }), 'staged')
assert.deepEqual(stagedIds(), ['w-a', 'w-b', 'w-c'])
ok('⑦ 编辑按 uiId 只改那一条；第 3 个组件继续追加')

console.log(`\n[test-hai-ui] 全部通过（${pass} 组）`)
