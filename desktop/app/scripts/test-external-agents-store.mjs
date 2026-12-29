// 外部智能体 store 行为回归（真实 store + esbuild 打包，Node 直接跑，无需浏览器）。
//
// 覆盖：
//   · command_response('external_agents_*') 回填清单 / 合并 task 映射 / 失败落
//     externalAgentsError（不写全局 bridgeError）；
//   · external_agent_task 成功登记 task_id → agent_id；
//   · task_started / agent_start / tool_approval_requested 给块与审批挂 agentId
//     （taskMap 优先，标签前缀兜底 —— 刷新后 Go checkpoint 不存客户端字段时的还原路径）。
//
// 用法：npm run test:external-agents-store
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

// 持久化恢复：模块加载时（require 之前）就写的选择应被 store 初始状态读回。
mem.set('go-code.externalAgentPick', JSON.stringify('codex'))

const dir = mkdtempSync(join(tmpdir(), 'ext-agents-store-'))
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
const { useAppStore, dispatchEvent, __traceSpy } = require(outfile)

// 模块加载即水合（必须在任何 setup() 之前断言）。
assert.equal(useAppStore.getState().externalAgentPick, 'codex', '模块加载时应从 localStorage 恢复外部智能体选择')
mem.delete('go-code.externalAgentPick')

const AGENTS = [
  { id: 'claude-code', name: 'Claude Code', source: 'builtin', command: 'claude', args: [], enabled: false, installed: true, status: 'disabled', version: '1.0.0' },
  { id: 'codex', name: 'Codex', source: 'builtin', command: 'codex', args: ['--acp'], enabled: true, installed: true, status: 'ready', version: '0.5.0' },
]

function setup() {
  useAppStore.setState({
    workspace: '/mock/w',
    activeSessionId: 's1',
    bridgeStatus: 'running',
    views: {},
    blocks: [],
    agentDetached: [],
    runNodes: [],
    approvals: [],
    questions: [],
    externalAgents: [],
    externalAgentTasks: [],
    externalAgentTaskMap: {},
    externalAgentPick: 'hai',
    externalAgentsLoading: false,
    externalAgentsError: undefined,
    bridgeError: undefined,
    toast: null,
  })
}

function lastSentId() {
  const sent = __traceSpy.sent
  assert.ok(sent && sent.length > 0, 'expected a command to be sent')
  return sent[sent.length - 1].id
}

// —— 1) external_agents_list 成功：回填 agents + 合并 tasks（保留本地条目）——
setup()
__traceSpy.sent = []
useAppStore.getState().fetchExternalAgents()
assert.equal(useAppStore.getState().externalAgentsLoading, true)
const listId = lastSentId()
useAppStore.setState({ externalAgentTaskMap: { local: 'claude-code' } })
dispatchEvent({
  event_type: 'command_response', id: listId, ok: true,
  data: { agents: AGENTS, tasks: [{ task_id: 't1', agent_id: 'codex', name: 'Codex · x', status: 'running' }] },
})
{
  const st = useAppStore.getState()
  assert.equal(st.externalAgents.length, 2)
  assert.equal(st.externalAgents[1].name, 'Codex')
  assert.deepEqual(st.externalAgents[1].args, ['--acp'])
  assert.equal(st.externalAgentsLoading, false)
  assert.equal(st.externalAgentsError, undefined)
  assert.deepEqual(st.externalAgentTaskMap, { local: 'claude-code', t1: 'codex' })
}

// —— 2) external_agents_refresh 失败：落 externalAgentsError，不清空旧清单，不写 bridgeError ——
__traceSpy.sent = []
useAppStore.getState().refreshExternalAgents()
const refreshId = lastSentId()
dispatchEvent({ event_type: 'command_response', id: refreshId, ok: false, error: 'probe failed' })
{
  const st = useAppStore.getState()
  assert.equal(st.externalAgentsError, 'probe failed')
  assert.equal(st.externalAgents.length, 2)
  assert.equal(st.bridgeError, undefined)
}

// —— 3) task_started / agent_start / tool_approval_requested：taskMap 优先 ——
setup()
useAppStore.setState({
  externalAgents: AGENTS,
  externalAgentTaskMap: { 'task-x': 'codex' },
})
dispatchEvent({
  event_type: 'task_started', session_id: 's1', task_id: 'task-x',
  tool_name: 'external_agent', name: 'Codex · 修复构建', status: 'running',
})
{
  const blocks = useAppStore.getState().views['s1'].blocks
  const b = blocks.find((x) => x.kind === 'async_task' && x.taskId === 'task-x')
  assert.ok(b, 'task_started 应建 async_task 占位卡')
  assert.equal(b.agentId, 'codex')
}
dispatchEvent({
  event_type: 'agent_start', session_id: 's1', run_id: 'extrun-task-x', depth: 1,
  task_id: 'task-x', name: 'Codex · 修复构建', content: '修一下', model: 'Codex',
})
{
  const blocks = useAppStore.getState().views['s1'].blocks
  const card = blocks.find((x) => x.kind === 'agent' && x.runId === 'extrun-task-x')
  assert.ok(card, 'agent_start 应建 agent 卡片')
  assert.equal(card.agentId, 'codex')
  assert.equal(card.label, 'Codex · 修复构建')
}
dispatchEvent({
  event_type: 'tool_approval_requested', session_id: 's1', id: 'ap-1', run_id: 'extrun-task-x',
  agent_task_id: 'task-x', name: 'external.codex.bash', arguments: '{"command":"ls"}', index: 0,
})
{
  const a = useAppStore.getState().views['s1'].approvals.find((x) => x.id === 'ap-1')
  assert.ok(a, '审批应入队')
  assert.equal(a.agentId, 'codex')
  assert.equal(a.taskId, 'task-x')
}

// —— 4) 没有 taskMap 时：标签前缀兜底（刷新后 checkpoint 还原路径）——
setup()
useAppStore.setState({ externalAgents: AGENTS, externalAgentTaskMap: {} })
dispatchEvent({
  event_type: 'task_started', session_id: 's1', task_id: 'task-y',
  tool_name: 'external_agent', name: 'Claude Code · 重构', status: 'running',
})
{
  const blocks = useAppStore.getState().views['s1'].blocks
  const b = blocks.find((x) => x.kind === 'async_task' && x.taskId === 'task-y')
  assert.equal(b.agentId, 'claude-code')
}

// —— 5) external_agent_task（mock transport 端到端）：登记映射 ——
setup()
{
  const r = await useAppStore.getState().startExternalAgentTask({ sessionId: 's1', agentId: 'codex', prompt: '修一下' })
  assert.equal(r.ok, true)
  assert.ok(r.taskId)
  const st = useAppStore.getState()
  assert.equal(st.externalAgentTaskMap[r.taskId], 'codex')
  assert.ok(st.externalAgentTasks.some((t) => t.task_id === r.taskId && t.agent_id === 'codex'))
  // 未就绪（disabled）的智能体：mock 拒绝 → 失败返回 error（不抛）
  const bad = await useAppStore.getState().startExternalAgentTask({ sessionId: 's1', agentId: 'claude-code', prompt: 'x' })
  assert.equal(bad.ok, false)
  assert.ok(bad.error)
}
// 未登记者（未知 id）也失败
{
  const bad = await useAppStore.getState().startExternalAgentTask({ sessionId: 's1', agentId: 'nope', prompt: 'x' })
  assert.equal(bad.ok, false)
}

// —— 6) 选择持久化：setExternalAgentPick 写 localStorage；'hai'/空清键 ——
setup()
useAppStore.getState().setExternalAgentPick('codex')
assert.equal(useAppStore.getState().externalAgentPick, 'codex')
assert.equal(JSON.parse(mem.get('go-code.externalAgentPick')), 'codex', '选择应持久化到 localStorage')
useAppStore.getState().setExternalAgentPick('  hai  ')
assert.equal(useAppStore.getState().externalAgentPick, 'hai')
assert.equal(mem.has('go-code.externalAgentPick'), false, '选回内置 HAI 应清掉持久化键')
useAppStore.getState().setExternalAgentPick('claude')
assert.equal(JSON.parse(mem.get('go-code.externalAgentPick')), 'claude')
useAppStore.getState().setExternalAgentPick('')
assert.equal(useAppStore.getState().externalAgentPick, 'hai')
assert.equal(mem.has('go-code.externalAgentPick'), false)

// —— 7) 清单加载后把已停用/不存在的选择夹回 HAI（并同步落盘）——
// 7a) 选的是停用项（claude-code enabled:false）：list 回执到达 → 回落 hai。
setup()
useAppStore.getState().setExternalAgentPick('claude-code')
useAppStore.getState().fetchExternalAgents()
let id7 = lastSentId()
dispatchEvent({ event_type: 'command_response', id: id7, ok: true, data: { agents: AGENTS, tasks: [] } })
assert.equal(useAppStore.getState().externalAgentPick, 'hai', '停用的外部智能体不能保持选中')
assert.equal(mem.has('go-code.externalAgentPick'), false, '夹回 HAI 后应清掉持久化键')
// 7b) 选的是就绪项（codex enabled:true）：保留选择。
setup()
useAppStore.getState().setExternalAgentPick('codex')
useAppStore.getState().fetchExternalAgents()
id7 = lastSentId()
dispatchEvent({ event_type: 'command_response', id: id7, ok: true, data: { agents: AGENTS, tasks: [] } })
assert.equal(useAppStore.getState().externalAgentPick, 'codex', '就绪的外部智能体选择应保留')
assert.equal(JSON.parse(mem.get('go-code.externalAgentPick')), 'codex')
// 7c) 选的是已删除的幽灵 id：list 回执到达 → 回落 hai（不崩溃、不留幽灵）。
setup()
useAppStore.getState().setExternalAgentPick('ghost-agent')
useAppStore.getState().fetchExternalAgents()
id7 = lastSentId()
dispatchEvent({ event_type: 'command_response', id: id7, ok: true, data: { agents: AGENTS, tasks: [] } })
assert.equal(useAppStore.getState().externalAgentPick, 'hai', '不存在的智能体 id 应夹回 HAI')
assert.equal(mem.has('go-code.externalAgentPick'), false)

console.log('EXTERNAL_AGENTS_STORE_TEST_PASS')
