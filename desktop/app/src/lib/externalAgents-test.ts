// 外部智能体纯逻辑单测（npm run test:external-agents）。
// 覆盖：状态双编码元信息 / 标签前缀身份推断 / taskMap 优先 / 可选过滤 / glyph 映射 /
// monogram / 表单输入解析 / 回执归一化。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  AGENT_AUTH_META,
  AGENT_STATUS_META,
  agentGlyphKey,
  agentMonogram,
  agentUnavailableReasonKey,
  buildTaskAgentMap,
  clampExternalAgentPick,
  parseStoredAgentPick,
  customAgentId,
  formatArgsInput,
  formatEnvInput,
  glyphKeyOf,
  inferAgentIdFromLabel,
  inferAgentIdFromToolName,
  isAgentSelectable,
  isExternalAgentId,
  mergeTaskAgentMap,
  normalizeExternalAgents,
  normalizeExternalAgentTasks,
  parseArgsInput,
  parseEnvInput,
  pickSelectableAgents,
  resolveTaskAgentId,
  statusMetaOf,
} from './externalAgents'
import type { ExternalAgentInfo } from './externalAgents'
import { agentTreeFromView, flattenAgentTree } from './agentTree'

function agent(over: Partial<ExternalAgentInfo> & { id: string; name: string }): ExternalAgentInfo {
  return {
    source: 'builtin',
    command: over.id,
    args: [],
    enabled: true,
    installed: true,
    status: 'ready',
    ...over,
  }
}

const AGENTS: ExternalAgentInfo[] = [
  agent({ id: 'claude', name: 'Claude Code' }),
  agent({ id: 'codex', name: 'Codex' }),
  agent({ id: 'antigravity', name: 'Antigravity', enabled: false, status: 'not_installed', installed: false }),
  agent({ id: 'custom-slow', name: 'Slow Agent', enabled: false, status: 'disabled', source: 'custom' }),
]

test('状态元信息是双编码（每个状态都有点色 + 文案 key）', () => {
  for (const st of ['ready', 'not_installed', 'disabled', 'error'] as const) {
    const meta = AGENT_STATUS_META[st]
    assert.ok(meta.dot, `${st} 需要点色`)
    assert.ok(meta.labelKey, `${st} 需要文案 key`)
    assert.ok(meta.actionKey, `${st} 需要动作 key`)
    assert.equal(meta.status, st)
  }
  assert.equal(AGENT_STATUS_META.ready.dot, 'ok')
  assert.equal(AGENT_STATUS_META.error.dot, 'error')
  assert.equal(AGENT_AUTH_META.dot, 'warn')
  assert.notEqual(AGENT_AUTH_META.labelKey, AGENT_STATUS_META.error.labelKey)
})

test('statusMetaOf：未启用 / 需登录细分 / 默认映射', () => {
  assert.equal(statusMetaOf(agent({ id: 'a', name: 'A', enabled: false, status: 'ready' })).status, 'disabled')
  const auth = statusMetaOf(agent({ id: 'a', name: 'A', status: 'error', status_detail: 'auth required: run `codex login`' }))
  assert.equal(auth.status, 'auth_required')
  assert.equal(auth.dot, 'warn')
  assert.equal(auth.labelKey, AGENT_AUTH_META.labelKey)
  const plainErr = statusMetaOf(agent({ id: 'a', name: 'A', status: 'error', status_detail: 'spawn failed' }))
  assert.equal(plainErr.status, 'error')
  assert.equal(plainErr.dot, 'error')
})

test('isExternalAgentId：hai / 空不是外部智能体', () => {
  assert.equal(isExternalAgentId('codex'), true)
  assert.equal(isExternalAgentId('custom-x'), true)
  assert.equal(isExternalAgentId('hai'), false)
  assert.equal(isExternalAgentId(''), false)
  assert.equal(isExternalAgentId('   '), false)
  assert.equal(isExternalAgentId(undefined), false)
})

test('inferAgentIdFromLabel：精确前缀（两种分隔符）、裸名、最长名优先、不误伤', () => {
  assert.equal(inferAgentIdFromLabel('Codex · 修复构建', AGENTS), 'codex')
  assert.equal(inferAgentIdFromLabel('Codex·修复构建', AGENTS), 'codex')
  assert.equal(inferAgentIdFromLabel('Codex', AGENTS), 'codex')
  assert.equal(inferAgentIdFromLabel('Claude Code · 重构', AGENTS), 'claude')
  assert.equal(inferAgentIdFromLabel('Slow Agent · 慢任务', AGENTS), 'custom-slow')
  // 名字边界：CodexX 不是 Codex
  assert.equal(inferAgentIdFromLabel('CodexX · 别认错', AGENTS), undefined)
  // 没分隔符的普通句子不匹配
  assert.equal(inferAgentIdFromLabel('Codex 是什么', AGENTS), undefined)
  // 最长名优先：有 "Claude" 和 "Claude Code" 时，后者标签应取后者
  const both = [agent({ id: 'claude', name: 'Claude' }), agent({ id: 'claude-code', name: 'Claude Code' })]
  assert.equal(inferAgentIdFromLabel('Claude Code · 任务', both), 'claude-code')
  assert.equal(inferAgentIdFromLabel('Claude · 任务', both), 'claude')
})

test('resolveTaskAgentId：taskMap 优先于标签，缺失回落标签', () => {
  const map = { 'task-1': 'claude' }
  assert.equal(resolveTaskAgentId('task-1', 'Codex · 修复', map, AGENTS), 'claude')
  assert.equal(resolveTaskAgentId('task-2', 'Codex · 修复', map, AGENTS), 'codex')
  assert.equal(resolveTaskAgentId('', 'Codex · 修复', map, AGENTS), 'codex')
  assert.equal(resolveTaskAgentId('task-3', '普通标签', map, AGENTS), undefined)
  assert.equal(resolveTaskAgentId(undefined, undefined, map, AGENTS), undefined)
  // map 里的 hai 不算外部智能体 → 回落标签
  assert.equal(resolveTaskAgentId('task-9', 'Codex · x', { 'task-9': 'hai' }, AGENTS), 'codex')
})

test('pickSelectableAgents：只留启用 + 就绪', () => {
  const picked = pickSelectableAgents(AGENTS)
  assert.deepEqual(picked.map((a) => a.id), ['claude', 'codex'])
  assert.equal(isAgentSelectable(AGENTS[2]), false)
  assert.equal(agentUnavailableReasonKey(AGENTS[2]), 'externalAgents.reason.notInstalled')
  assert.equal(agentUnavailableReasonKey(AGENTS[3]), 'externalAgents.reason.disabled')
  assert.equal(agentUnavailableReasonKey(AGENTS[0]), undefined)
  const err = agent({ id: 'e', name: 'Err', status: 'error', status_detail: '401 unauthorized' })
  assert.equal(agentUnavailableReasonKey(err), 'externalAgents.reason.authRequired')
})

test('glyph 映射：已知键 / 别名 / token 边界 / 未知返回 undefined', () => {
  assert.equal(glyphKeyOf('codex'), 'codex')
  assert.equal(glyphKeyOf('claude-agent-acp'), 'claude')
  assert.equal(glyphKeyOf('agy'), 'antigravity')
  assert.equal(glyphKeyOf('Antigravity'), 'antigravity')
  assert.equal(glyphKeyOf('xcodex'), undefined)
  assert.equal(glyphKeyOf('my-custom-agent'), undefined)
  assert.equal(glyphKeyOf(''), undefined)
  assert.equal(agentGlyphKey({ id: 'custom-x', icon: 'codex' }), 'codex')
  assert.equal(agentGlyphKey({ id: 'opencode' }), 'opencode')
  assert.equal(agentGlyphKey({ id: 'custom-x', icon: 'weird.svg' }), undefined)
})

test('agentMonogram：拉丁缩写 / 单字取两字符 / 中文 / 空', () => {
  assert.equal(agentMonogram('Claude Code'), 'CC')
  assert.equal(agentMonogram('Codex'), 'CO')
  assert.equal(agentMonogram('我的智能体'), '我的')
  assert.equal(agentMonogram('', 'custom-foo-bar'), 'CF')
  assert.equal(agentMonogram(undefined, undefined), '?')
})

test('task map 合并：保留本地条目，回执 tasks 覆盖/补齐', () => {
  assert.deepEqual(buildTaskAgentMap([{ task_id: 't1', agent_id: 'codex' }]), { t1: 'codex' })
  const merged = mergeTaskAgentMap({ t1: 'claude', local: 'codex' }, [{ task_id: 't1', agent_id: 'codex' }, { task_id: 't2', agent_id: 'claude' }])
  assert.deepEqual(merged, { t1: 'codex', local: 'codex', t2: 'claude' })
})

test('normalizeExternalAgents / normalizeExternalAgentTasks：丢弃坏形状，补默认', () => {
  const list = normalizeExternalAgents([
    { id: 'codex', name: 'Codex', enabled: true, installed: true, status: 'ready', source: 'builtin', command: 'codex', args: ['--acp'], version: '1.0.0' },
    { id: '', name: 'bad' },
    'nope',
    { id: 'custom-1', name: 'Custom', command: 'cb', enabled: false, source: 'custom', env: { A: '1', B: 2 } },
  ])
  assert.equal(list.length, 2)
  assert.equal(list[0].status, 'ready')
  assert.deepEqual(list[0].args, ['--acp'])
  assert.equal(list[1].source, 'custom')
  assert.equal(list[1].enabled, false)
  // 缺 status → 按 enabled/installed 推导
  assert.equal(list[1].status, 'disabled')
  assert.equal(list[1].installed, true)
  assert.deepEqual(list[1].env, { A: '1' })
  const tasks = normalizeExternalAgentTasks([{ task_id: 't1', agent_id: 'codex', name: 'Codex · x' }, { task_id: 't2' }, null])
  assert.equal(tasks.length, 1)
  assert.equal(tasks[0].agent_id, 'codex')
})

test('表单输入解析：args 空白/换行，env KEY=VALUE + 非法行可见', () => {
  assert.deepEqual(parseArgsInput('acp --stdio\n\n --verbose '), ['acp', '--stdio', '--verbose'])
  assert.equal(formatArgsInput(['a', 'b']), 'a\nb')
  const parsed = parseEnvInput('FOO=1\n# comment\nBAR=a=b\n\nbad line\n1BAD=x\n=empty')
  assert.deepEqual(parsed.env, { FOO: '1', BAR: 'a=b' })
  assert.deepEqual(parsed.invalid, ['bad line', '1BAD=x', '=empty'])
  assert.equal(formatEnvInput({ A: '1', B: '2' }), 'A=1\nB=2')
  assert.equal(formatEnvInput(undefined), '')
  assert.equal(customAgentId('My Agent!'), 'custom-my-agent')
  assert.equal(customAgentId('中文'), 'custom-agent')
})

test('inferAgentIdFromToolName：external.<agent>.<tool>', () => {
  assert.equal(inferAgentIdFromToolName('external.codex.bash', AGENTS), 'codex')
  assert.equal(inferAgentIdFromToolName('external.Claude Code.edit', AGENTS), 'claude')
  assert.equal(inferAgentIdFromToolName('bash', AGENTS), undefined)
  assert.equal(inferAgentIdFromToolName('external.unknown.x', AGENTS), undefined)
})

test('选择持久化判据：parseStoredAgentPick / clampExternalAgentPick', () => {
  assert.equal(parseStoredAgentPick('codex'), 'codex')
  assert.equal(parseStoredAgentPick('  codex  '), 'codex')
  assert.equal(parseStoredAgentPick('hai'), 'hai')
  assert.equal(parseStoredAgentPick(''), 'hai')
  assert.equal(parseStoredAgentPick(null), 'hai')
  assert.equal(parseStoredAgentPick(42), 'hai')
  // 清单里存在且启用 → 保留；停用 / 不存在 / 内置 → 回落 HAI
  assert.equal(clampExternalAgentPick('codex', AGENTS), 'codex')
  assert.equal(clampExternalAgentPick('claude', AGENTS), 'claude')
  assert.equal(clampExternalAgentPick('custom-slow', AGENTS), 'hai') // enabled:false
  assert.equal(clampExternalAgentPick('ghost', AGENTS), 'hai')
  assert.equal(clampExternalAgentPick('hai', AGENTS), 'hai')
  assert.equal(clampExternalAgentPick('', AGENTS), 'hai')
  assert.equal(clampExternalAgentPick('codex', []), 'hai')
  assert.equal(clampExternalAgentPick('codex', undefined), 'hai')
})

test('agentTreeFromView：agentId 优先级（块字段 > taskMap > 标签前缀）', () => {
  const blocks = [
    { kind: 'agent' as const, runId: 'r1', taskId: 't1', label: 'Codex · 修复构建', status: 'running', spawnedAt: 1 },
    { kind: 'agent' as const, runId: 'r2', taskId: 't2', label: '普通标签', status: 'running', spawnedAt: 2, agentId: 'antigravity' },
    { kind: 'agent' as const, runId: 'r3', taskId: 't3', label: 'Slow Agent · 慢任务', status: 'completed', spawnedAt: 3 },
  ]
  const roots = agentTreeFromView([], blocks, { agents: AGENTS, taskMap: { t1: 'claude' } })
  const byId = Object.fromEntries(flattenAgentTree(roots).map((n) => [n.id, n]))
  assert.equal(byId.t1.agentId, 'claude') // taskMap 优先于标签前缀
  assert.equal(byId.t2.agentId, 'antigravity') // 块自带字段
  assert.equal(byId.t3.agentId, 'custom-slow') // 标签前缀兜底
  // 无 agentContext 时只有显式字段生效
  const bare = Object.fromEntries(flattenAgentTree(agentTreeFromView([], blocks)).map((n) => [n.id, n]))
  assert.equal(bare.t1.agentId, undefined)
  assert.equal(bare.t2.agentId, 'antigravity')
})
