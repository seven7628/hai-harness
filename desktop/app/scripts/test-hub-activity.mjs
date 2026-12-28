#!/usr/bin/env node
// Hub（DM + 群）Agent 活动指示的纯逻辑/store 验收（Node 直跑，无需浏览器）。
//
// 覆盖：
//   1. root agent_start → thinking；llm_start/reasoning_chunk 稳定；content_chunk → outputting；
//      重复 content_chunk 返回同一个 state 引用（高频 chunk 不触发渲染）；
//   2. tool_run_start（bash python train.py）→ python/exec + detail；read_file 低优先级；
//      结束 python 回落 read_file；工具结束时回到 thinking；嵌套调用忽略；
//   3. 子 run 的工具 rank 85 盖过根 thinking 50；子 run agent_end 只摘自己的工具；
//   4. root agent_end 只清该会话；另一个会话不受影响；
//   5. DM / 群 / 不同群的 session key 互不串；Project 会话（s_…）忽略；
//   6. hub_need 的 pending approval/question/handoff 合并为 waiting top；failure/budget 不算；
//   7. compress_start/end → compress 活动（tool > compress > output/thinking）；
//   8. hub_agent_status idle/deleted 清掉该 agent 所有会话 tracker；
//   9. llm_error{will_retry} → retry（90）盖过工具（85），下一次 llm_start 清掉；
//  10. store 层：后台（非当前 target）DM/群事件也更新 tracker、重复 chunk 零通知、
//      hub_need 合并、hub_agent_status idle 清理、closeHub 不清 tracker。
import { build } from 'esbuild'
import { fileURLToPath } from 'node:url'
import { join } from 'node:path'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const hubDir = join(__dirname, '..', 'src', 'hub')

const result = await build({
  stdin: {
    contents: [
      "export * as activity from './hubActivity.ts'",
      "export * as store from './useHubStore.ts'",
      "export * as agentActivity from '../lib/agentActivity.ts'",
    ].join('\n'),
    resolveDir: hubDir,
    sourcefile: 'hub-activity-entry.ts',
    loader: 'ts',
  },
  bundle: true,
  platform: 'node',
  format: 'esm',
  write: false,
  logLevel: 'silent',
  // useHubStore 会把 mock transport 一起拉进来；Vite 的 ?raw/?url/?no-inline 在
  // esbuild 里没有对应 loader，给它们一个空模块。
  plugins: [{
    name: 'stub-vite-assets',
    setup(build) {
      build.onResolve({ filter: /\?(raw|url|no-inline)$/ }, (args) => ({ path: args.path, namespace: 'vite-asset' }))
      build.onLoad({ filter: /.*/, namespace: 'vite-asset' }, () => ({ contents: 'export default ""', loader: 'js' }))
    },
  }],
})
const source = result.outputFiles[0].text
const mod = await import(`data:text/javascript;base64,${Buffer.from(source).toString('base64')}`)
const { activity, store, agentActivity } = mod
const {
  applyHubActivityEvent, hubActivitySummary, hubSessionKey, hubSessionScope,
  needActivity, pendingNeedsForScope, groupActivitySummary,
} = activity
const { ACTIVITY_RANK } = agentActivity

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
const eq = (got, want, m) => assert(Object.is(got, want), `${m}（got=${JSON.stringify(got)} want=${JSON.stringify(want)}）`)

const DM_SID = 'hub.ag_a.dm'
const GROUP_SID = 'hub.ag_a.g.grp_1'
const DM_KEY = hubSessionKey('ag_a')
const GROUP_KEY = hubSessionKey('ag_a', 'grp_1')
const NOW = 1_700_000_000_000
const apply = (map, ev, now = NOW) => applyHubActivityEvent(map, ev, now)
const summaryOf = (map, key, pending, opts) => hubActivitySummary(map[key], pending, opts)

// —— 1) LLM 相位：agent_start → thinking，chunk 切 output，重复 chunk 引用稳定 ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'run_root', parent_run_id: '', depth: 0 })
  assert(!!st[DM_KEY], 'root agent_start 建 tracker')
  let sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'thinking' && sum.top.glyph === 'brain' && sum.top.labelKey === 'activity.thinking',
    'root agent_start → thinking/brain')

  const startState = st
  st = apply(st, { event_type: 'llm_start', session_id: DM_SID, run_id: 'run_root' }, NOW + 10)
  assert(st === startState, 'llm_start 已在 thinking → 同一个 state 引用')
  st = apply(st, { event_type: 'reasoning_chunk', session_id: DM_SID, run_id: 'run_root', content: '想' }, NOW + 20)
  assert(st === startState, 'reasoning_chunk 已在 thinking → 同一个 state 引用')

  st = apply(st, { event_type: 'content_chunk', session_id: DM_SID, run_id: 'run_root', content: '你' }, NOW + 30)
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'output' && sum.top.glyph === 'output' && sum.top.labelKey === 'activity.output',
    'content_chunk → outputting/output')
  const outState = st
  st = apply(st, { event_type: 'content_chunk', session_id: DM_SID, run_id: 'run_root', content: '好' }, NOW + 40)
  assert(st === outState, '重复 content_chunk → 同一个 state 引用（无 churn）')
  st = apply(st, { event_type: 'content_chunk', session_id: DM_SID, run_id: 'run_child', content: '子' }, NOW + 50)
  assert(st === outState, '子 run 的 content_chunk 不覆盖根相位')
  st = apply(st, { event_type: 'content_chunk', session_id: DM_SID, run_id: 'run_root', content: '' }, NOW + 60)
  assert(st === outState, '空 content_chunk 无变化（同一个 state 引用）')
}

// —— 2) 工具活动：python/exec > read；结束回落；收尾回 thinking；嵌套忽略 ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'run_root', parent_run_id: '', depth: 0 })
  st = apply(st, { event_type: 'content_chunk', session_id: DM_SID, run_id: 'run_root', content: '先跑训练' }, NOW + 5)
  assert(summaryOf(st, DM_KEY).top.kind === 'output', '工具开始前是 output')

  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'run_root', id: 't_py', name: 'bash',
    arguments: JSON.stringify({ command: 'python train.py' }),
  }, NOW + 100)
  let sum = summaryOf(st, DM_KEY)
  assert(sum.top.id === 'tool:t_py' && sum.top.glyph === 'python' && sum.top.kind === 'exec'
    && sum.top.rank === ACTIVITY_RANK.exec, 'bash python train.py → python/exec')
  assert((sum.top.detail ?? '').includes('python train.py'), 'tool detail 带命令摘要')
  eq(sum.count, 1, '根 run 自己的工具开始时 LLM 相位收口（count=1）')

  const pyState = st
  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'run_root', id: 't_py', name: 'bash',
    arguments: JSON.stringify({ command: 'python train.py' }),
  }, NOW + 110)
  assert(st === pyState, '重复 tool_run_start 同一 id → 同一个 state 引用（去重）')

  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'run_root', id: 't_read', name: 'read_file',
    arguments: JSON.stringify({ path: 'src/app.ts' }),
  }, NOW + 200)
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.id === 'tool:t_py' && sum.top.glyph === 'python', 'python(85) 盖过 read_file(75)')
  eq(sum.count, 2, '两个并发工具 count=2（去重后不虚增）')
  eq(sum.all[1].id, 'tool:t_read', 'all 按优先级排序（python 在前、read 在后）')

  st = apply(st, { event_type: 'tool_run_end', session_id: DM_SID, run_id: 'run_root', id: 't_py' }, NOW + 300)
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.id === 'tool:t_read' && sum.top.glyph === 'read', '结束 python 后回落到 read_file')
  eq(sum.count, 1, '结束一个工具后 count=1')

  const beforeNested = st
  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'run_root', id: 't_nested', name: 'read_file',
    parent_call_id: 't_read', arguments: '{}',
  }, NOW + 350)
  assert(st === beforeNested, '嵌套工具（parent_call_id）不产生独立活动')
  st = apply(st, { event_type: 'tool_run_end', session_id: DM_SID, run_id: 'run_root', id: 't_read' }, NOW + 400)
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'thinking' && sum.top.glyph === 'brain' && sum.count === 1,
    '最后一个工具收尾 → 回到 thinking（根 run 仍在跑）')
}

// —— 3) 子 run 的工具盖过根 thinking；子 agent_end 只摘自己的工具 ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'run_root', parent_run_id: '', depth: 0 })
  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'run_sub', id: 't_sub', name: 'bash',
    arguments: JSON.stringify({ command: 'node build.mjs' }),
  }, NOW + 10)
  let sum = summaryOf(st, DM_KEY)
  assert(sum.top.id === 'tool:t_sub' && sum.top.glyph === 'node' && sum.top.rank === ACTIVITY_RANK.exec,
    '子 run 工具（85）盖过根 thinking（50）')
  assert(sum.count === 2 && sum.all.some((a) => a.kind === 'thinking') && sum.all.some((a) => a.runId === 'run_sub'),
    '并发 = 根 thinking + 子 run 工具（runId 归属保留）')

  st = apply(st, { event_type: 'agent_end', session_id: DM_SID, run_id: 'run_sub', parent_run_id: 'run_root', depth: 1 }, NOW + 20)
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'thinking' && sum.count === 1, '子 run agent_end 摘掉它的工具、根 thinking 保留')
  assert(st[DM_KEY] && st[DM_KEY].active === true && st[DM_KEY].rootRunId === 'run_root',
    '子 run 结束不清根 tracker')
}

// —— 4) root agent_end 只清该会话 ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'r_dm', parent_run_id: '', depth: 0 })
  st = apply(st, { event_type: 'agent_start', session_id: GROUP_SID, run_id: 'r_grp', parent_run_id: '', depth: 0 })
  assert(!!st[DM_KEY] && !!st[GROUP_KEY], 'DM 与群各自有 tracker')
  const next = apply(st, { event_type: 'agent_end', session_id: DM_SID, run_id: 'r_dm', parent_run_id: '', depth: 0 }, NOW + 1)
  assert(!next[DM_KEY], 'root agent_end 清掉该会话 tracker')
  assert(!!next[GROUP_KEY] && next[GROUP_KEY].rootRunId === 'r_grp', '另一个会话的 tracker 不受影响')
  // 旧根 run 的迟到 agent_end 不能清掉新根 run 的 tracker
  let stale = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'r_new', parent_run_id: '', depth: 0 })
  stale = apply(stale, { event_type: 'agent_end', session_id: DM_SID, run_id: 'r_old', parent_run_id: '', depth: 0 }, NOW + 1)
  assert(!!stale[DM_KEY] && stale[DM_KEY].rootRunId === 'r_new', '迟到的旧 run agent_end 不清新根 run')
}

// —— 5) 会话隔离：DM / 群 / 不同群 / Project 会话 ——
{
  eq(DM_KEY, 'hub.ag_a.dm', 'DM session key')
  eq(GROUP_KEY, 'hub.ag_a.g.grp_1', '群 session key')
  eq(hubSessionScope(DM_SID)?.agentId, 'ag_a', '解析 DM agent')
  eq(hubSessionScope(DM_SID)?.groupId, '', 'DM groupId 为空串')
  eq(hubSessionScope(GROUP_SID)?.groupId, 'grp_1', '解析群 scope')
  assert(hubSessionScope('s_proj_1') === null, 'Project 会话（s_…）无 Hub scope')

  let st = apply({}, { event_type: 'agent_start', session_id: GROUP_SID, run_id: 'r_g', parent_run_id: '', depth: 0 })
  assert(!!st[GROUP_KEY] && !st[DM_KEY], '群事件不落 DM key')
  const otherGroupKey = hubSessionKey('ag_a', 'grp_2')
  const next = apply(st, { event_type: 'content_chunk', session_id: 'hub.ag_a.g.grp_2', run_id: 'r_g', content: 'x' }, NOW + 1)
  assert(!!next[otherGroupKey] && next[GROUP_KEY] === st[GROUP_KEY], '不同群会话互不覆盖')

  const empty = {}
  let ignored = apply(empty, { event_type: 'agent_start', session_id: 's_proj_1', run_id: 'r_p', parent_run_id: '', depth: 0 })
  ignored = apply(ignored, { event_type: 'tool_run_start', session_id: 's_proj_1', run_id: 'r_p', id: 't_p', name: 'bash', arguments: '{"command":"ls"}' })
  ignored = apply(ignored, { event_type: 'content_chunk', session_id: 'project.ag_a.dm', run_id: 'r_p', content: 'x' })
  ignored = apply(ignored, { event_type: 'agent_end', session_id: 's_proj_1', run_id: 'r_p', parent_run_id: '', depth: 0 })
  assert(ignored === empty, 'Project / 非 Hub 会话事件一律忽略（同一个 state 引用）')
}

// —— 6) opens：pending approval/question/handoff = waiting top；failure/budget 不算 ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'r_w', parent_run_id: '', depth: 0 })
  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'r_w', id: 't_w', name: 'bash',
    arguments: JSON.stringify({ command: 'python x.py' }),
  }, NOW + 1)
  assert(summaryOf(st, DM_KEY).top.kind === 'exec', '只有工具时 top=exec')

  const approval = {
    id: 'n_appr', kind: 'approval', status: 'pending', agent_id: 'ag_a', session_id: DM_SID,
    title: '写文件前确认：把对比表落到 reports/pricing.md', created_at: new Date(NOW).toISOString(),
  }
  let sum = hubActivitySummary(st[DM_KEY], approval)
  assert(sum.top.kind === 'waiting' && sum.top.glyph === 'shield' && sum.top.rank === ACTIVITY_RANK.wait
    && sum.top.needsUser === true && sum.top.labelKey === 'activity.approval' && sum.top.shortKey === 'activity.approval.short',
  'pending approval → waiting/shield（rank 100 盖过工具）')
  assert((sum.top.detail ?? '').length <= 44 && (sum.top.detail ?? '').includes('写文件前确认'),
    'approval detail 来自 title/body 且已截断')
  assert(sum.count === 2 && sum.all.some((a) => a.id === 'tool:t_w'), 'waiting 与工具共存（count=2）')

  const apps = pendingNeedsForScope([approval], { agentId: 'ag_a', groupId: '' })
  assert(apps.length === 1 && apps[0].id === 'n_appr', 'pendingNeedsForScope 匹配 DM')
  assert(pendingNeedsForScope([approval], { agentId: 'ag_b', groupId: '' }).length === 0, '别的 agent 不匹配')

  const question = {
    id: 'n_q', kind: 'question', status: 'pending', agent_id: 'ag_a', group_id: '', session_id: '',
    title: '需要你回答问题', body: '选方案 A 还是 B？', created_at: new Date(NOW).toISOString(),
  }
  const qa = needActivity(question)
  assert(qa && qa.glyph === 'question' && qa.labelKey === 'activity.askUser'
    && qa.shortKey === 'activity.askUser.short' && qa.needsUser === true, 'question → question/askUser')
  const handoff = needActivity({ id: 'n_h', kind: 'handoff', status: 'pending', agent_id: 'ag_a' })
  assert(handoff && handoff.glyph === 'question' && handoff.labelKey === 'activity.askUser', 'handoff 同 askUser 口径')
  const qsum = hubActivitySummary(st[DM_KEY], question)
  assert(qsum.top.kind === 'waiting' && qsum.top.glyph === 'question' && qsum.top.id === 'need:n_q',
    'question 合并为 waiting top')

  for (const kind of ['failure', 'budget']) {
    const n = { id: `n_${kind}`, kind, status: 'pending', agent_id: 'ag_a', session_id: DM_SID, title: '告警' }
    assert(needActivity(n) === undefined, `${kind} 不是等待活动`)
    const s = hubActivitySummary(st[DM_KEY], n)
    assert(s.top.kind === 'exec' && s.top.glyph === 'python', `${kind} 不改变活动 top（工具仍最高）`)
  }
  assert(pendingNeedsForScope(
    [{ ...approval, status: 'resolved' }, { ...question, status: 'expired' }],
    { agentId: 'ag_a' },
  ).length === 0, 'resolved / expired need 不算等待')

  // 作用域：群归属 need 不进 DM；Project 会话（s_…）的 need 按 agent_id + group_id 命中
  const groupNeed = {
    id: 'n_g', kind: 'approval', status: 'pending', agent_id: 'ag_a', group_id: 'grp_1',
    session_id: 's_proj_9', title: '群审批',
  }
  eq(pendingNeedsForScope([groupNeed], { agentId: 'ag_a', groupId: '' }).length, 0, '群归属 need 不匹配 DM')
  eq(pendingNeedsForScope([groupNeed], { agentId: 'ag_a', groupId: 'grp_1' }).length, 1,
    'Project 会话的群审批按 agent_id+group_id 命中群作用域')
  eq(pendingNeedsForScope([groupNeed], { agentId: 'ag_b', groupId: 'grp_1' }).length, 0, '群的 need 只归属发起 agent')

  // running 兜底（mock / 只有状态事件）
  const fb = hubActivitySummary(undefined, undefined, { running: true })
  assert(fb && fb.top.id === 'fallback:running' && fb.top.kind === 'thinking' && fb.top.glyph === 'brain',
    'running 但无 tracker → 兜底 thinking（与真实 tracker id 区分）')
  assert(hubActivitySummary(undefined, undefined) === undefined, '空闲且无活动 → undefined（不画芯片）')
}

// —— 7) 压缩：compress_start/end；tool > compress > output/thinking ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'r_c', parent_run_id: '', depth: 0 })
  st = apply(st, { event_type: 'content_chunk', session_id: DM_SID, run_id: 'r_c', content: 'x' }, NOW + 1)
  assert(summaryOf(st, DM_KEY).top.kind === 'output', '压缩前 top=output')
  st = apply(st, { event_type: 'compress_start', session_id: DM_SID, run_id: 'r_c' }, NOW + 2)
  let sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'compress' && sum.top.glyph === 'compress' && sum.top.rank === ACTIVITY_RANK.compress
    && sum.top.labelKey === 'activity.compress' && sum.top.shortKey === 'activity.compress.short',
  'compress_start → compress 活动')
  assert(sum.top.rank > ACTIVITY_RANK.output && sum.top.rank > ACTIVITY_RANK.thinking,
    'compress(60) 高于 output(55) / thinking(50)')
  const compState = st
  st = apply(st, { event_type: 'compress_start', session_id: DM_SID, run_id: 'r_c' }, NOW + 3)
  assert(st === compState, '重复 compress_start → 同一个 state 引用')

  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'r_c', id: 't_c', name: 'bash',
    arguments: JSON.stringify({ command: 'ls' }),
  }, NOW + 4)
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.id === 'tool:t_c' && sum.top.rank === ACTIVITY_RANK.exec && sum.top.rank > ACTIVITY_RANK.compress,
    'tool(85) 高于 compress(60)')
  st = apply(st, { event_type: 'tool_run_end', session_id: DM_SID, run_id: 'r_c', id: 't_c' }, NOW + 5)
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'compress', '工具结束后仍回到 compress')

  st = apply(st, { event_type: 'compress_end', session_id: DM_SID, run_id: 'r_c' }, NOW + 6)
  assert(!st[DM_KEY].compress, 'compress_end 清掉压缩活动')
  sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'thinking', '压缩结束、根仍活跃 → 回到 thinking')
}

// —— 8) hub_agent_status idle/deleted 清掉该 agent 的所有会话 tracker ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'r1', parent_run_id: '', depth: 0 })
  st = apply(st, { event_type: 'agent_start', session_id: GROUP_SID, run_id: 'r2', parent_run_id: '', depth: 0 })
  const otherKey = hubSessionKey('ag_b')
  st = apply(st, { event_type: 'agent_start', session_id: otherKey, run_id: 'r3', parent_run_id: '', depth: 0 })
  const same = apply(st, { event_type: 'hub_agent_status', agent_id: 'ag_a', status: 'running' }, NOW + 1)
  assert(same === st, 'status=running 不清 tracker（同一个 state 引用）')
  let cleared = apply(st, { event_type: 'hub_agent_status', agent_id: 'ag_a', status: 'idle' }, NOW + 2)
  assert(!cleared[DM_KEY] && !cleared[GROUP_KEY], 'hub_agent_status idle 清掉该 agent 的 DM + 群 tracker')
  assert(!!cleared[otherKey], '其他 agent 的 tracker 不受影响')
  st = apply(st, { event_type: 'agent_start', session_id: GROUP_SID, run_id: 'r4', parent_run_id: '', depth: 0 })
  cleared = apply(st, { event_type: 'hub_agent_status', agent_id: 'ag_a', status: 'deleted' }, NOW + 3)
  assert(!cleared[GROUP_KEY] && !!cleared[otherKey], 'hub_agent_status deleted 同样清掉')
}

// —— 9) 重试：llm_error{will_retry} → retry(90) 高于工具(85)，下次 llm_start 清掉 ——
{
  let st = apply({}, { event_type: 'agent_start', session_id: DM_SID, run_id: 'run_r', parent_run_id: '', depth: 0 })
  st = apply(st, {
    event_type: 'tool_run_start', session_id: DM_SID, run_id: 'run_r', id: 't_r', name: 'bash',
    arguments: JSON.stringify({ command: 'ls' }),
  }, NOW + 1)
  st = apply(st, {
    event_type: 'llm_error', session_id: DM_SID, run_id: 'run_r', will_retry: true, attempt: 1, max_attempts: 3,
  }, NOW + 2)
  let sum = summaryOf(st, DM_KEY)
  assert(sum.top.kind === 'retry' && sum.top.glyph === 'retry' && sum.top.rank === ACTIVITY_RANK.retry
    && sum.top.labelKey === 'activity.retry' && sum.top.shortKey === 'activity.retry.short' && sum.top.detail === '1/3',
  'llm_error{will_retry} → retry 活动（1/3）盖过工具')
  const retryState = st
  st = apply(st, {
    event_type: 'llm_error', session_id: DM_SID, run_id: 'run_r', will_retry: true, attempt: 1, max_attempts: 3,
  }, NOW + 3)
  assert(st === retryState, '同一 attempt 重复 llm_error → 同一个 state 引用')
  st = apply(st, { event_type: 'llm_start', session_id: DM_SID, run_id: 'run_r' }, NOW + 4)
  sum = summaryOf(st, DM_KEY)
  assert(!st[DM_KEY].retry && sum.top.kind === 'exec', '下一次 llm_start 清掉 retry，工具重新成为 top')

  st = apply(st, {
    event_type: 'llm_error', session_id: DM_SID, run_id: 'run_r', will_retry: true, attempt: 2, max_attempts: 3,
  }, NOW + 5)
  assert(summaryOf(st, DM_KEY).top.detail === '2/3', 'attempt 变化 → 新的 retry 活动')
  st = apply(st, {
    event_type: 'llm_error', session_id: DM_SID, run_id: 'run_r', will_retry: false, attempt: 3, max_attempts: 3,
  }, NOW + 6)
  assert(!st[DM_KEY].retry, 'will_retry=false 清掉 retry')
}

// —— 10) 群聚合（左栏群行 / 群头）——
{
  const groupB = hubSessionKey('ag_b', 'grp_1')
  let st = apply({}, { event_type: 'agent_start', session_id: GROUP_SID, run_id: 'r_a', parent_run_id: '', depth: 0 })
  st = apply(st, {
    event_type: 'tool_run_start', session_id: GROUP_SID, run_id: 'r_a', id: 't_a', name: 'bash',
    arguments: JSON.stringify({ command: 'python a.py' }),
  }, NOW + 1)
  st = apply(st, {
    event_type: 'agent_start', session_id: 'hub.ag_b.g.grp_1', run_id: 'r_b', parent_run_id: '', depth: 0,
  }, NOW + 2)
  let sum = groupActivitySummary(st, [], 'grp_1', ['ag_a', 'ag_b'])
  assert(sum && sum.top.glyph === 'python' && sum.all.some((a) => a.kind === 'thinking'),
    '群聚合取成员最高优先级活动（python 盖过另一个成员的 thinking）')
  assert(!!st[groupB], '群成员各自的 session key')
  const groupNeed = {
    id: 'n_g2', kind: 'question', status: 'pending', agent_id: 'ag_b', group_id: 'grp_1',
    session_id: 'hub.ag_b.g.grp_1', title: '选哪个方案？', created_at: new Date(NOW).toISOString(),
  }
  sum = groupActivitySummary(st, [groupNeed], 'grp_1', ['ag_a', 'ag_b'])
  assert(sum.top.kind === 'waiting' && sum.top.glyph === 'question' && sum.top.id === 'need:n_g2',
    '群聚合里等待提问盖过工具')
  assert(groupActivitySummary(st, [], 'grp_empty', ['ag_a']) === undefined, '无成员活动 → undefined')
}

// —— 11) store 层：后台事件 / 零通知 / hub_need / 清理 ——
{
  const H = store.useHubStore
  const reset = (patch = {}) => H.setState({
    hubActivity: {}, needs: [], running: {}, open: true, activeId: null, activeGroupId: null, sid: null,
    messages: [], groupDrafts: [], groupMessages: [], runLog: [], actions: [], groupInfo: {}, dm: {},
    tasks: [], finalizedMessageIds: [], live: '', rootRunId: null, ...patch,
  })
  const emit = (ev) => H.getState().handleEvent(JSON.stringify(ev))

  reset()
  const BG_DM = 'hub.ag_bg.dm'
  emit({ event_type: 'agent_start', session_id: BG_DM, run_id: 'r_bg', parent_run_id: '', depth: 0 })
  const trBg = H.getState().hubActivity[BG_DM]
  assert(!!trBg && hubActivitySummary(trBg).top.kind === 'thinking',
    'store：后台 DM（非当前 target）也建活动 tracker')

  let notified = 0
  let off = H.subscribe(() => { notified++ })
  emit({ event_type: 'content_chunk', session_id: BG_DM, run_id: 'r_bg', content: 'A' })
  off()
  eq(notified, 1, 'store：首个 content_chunk（thinking→output）通知 1 次')
  assert(H.getState().hubActivity[BG_DM].phase.kind === 'output', 'store：content_chunk → outputting')
  const mapAfterChunk = H.getState().hubActivity

  notified = 0
  off = H.subscribe(() => { notified++ })
  emit({ event_type: 'content_chunk', session_id: BG_DM, run_id: 'r_bg', content: 'B' })
  emit({ event_type: 'content_chunk', session_id: BG_DM, run_id: 'r_bg', content: 'C' })
  off()
  eq(notified, 0, 'store：重复 content_chunk 零通知（引用稳定）')
  assert(H.getState().hubActivity === mapAfterChunk, 'store：重复 content_chunk 后 map 引用不变')

  emit({
    event_type: 'tool_run_start', session_id: 'hub.ag_bg.g.grp_x', run_id: 'r_bg', id: 't_bg', name: 'bash',
    arguments: JSON.stringify({ command: 'python train.py' }),
  })
  assert(H.getState().hubActivity['hub.ag_bg.g.grp_x']?.tools.t_bg?.glyph === 'python',
    'store：后台群会话的工具也进 tracker')
  emit({ event_type: 'hub_agent_status', agent_id: 'ag_bg', status: 'idle' })
  eq(Object.keys(H.getState().hubActivity).length, 0, 'store：hub_agent_status idle 清掉该 agent 所有会话')
  eq(H.getState().running.ag_bg, false, 'store：原有 running 状态行为不变')

  // root agent_end 只清该会话
  reset()
  emit({ event_type: 'agent_start', session_id: 'hub.ag_one.dm', run_id: 'r_one', parent_run_id: '', depth: 0 })
  emit({ event_type: 'agent_start', session_id: 'hub.ag_two.dm', run_id: 'r_two', parent_run_id: '', depth: 0 })
  emit({ event_type: 'agent_end', session_id: 'hub.ag_one.dm', run_id: 'r_one', parent_run_id: '', depth: 0 })
  assert(!H.getState().hubActivity['hub.ag_one.dm'] && !!H.getState().hubActivity['hub.ag_two.dm'],
    'store：root agent_end 只清该会话，另一会话保留')
  // closeHub 不清 tracker（后台继续收，重开不用等重建）
  H.getState().closeHub()
  assert(!!H.getState().hubActivity['hub.ag_two.dm'], 'store：closeHub 不清 tracker')

  // hub_need 合并：pending approval waiting 盖过工具；failure 不算；resolved 移除
  reset()
  const NEED_DM = 'hub.ag_need.dm'
  emit({ event_type: 'agent_start', session_id: NEED_DM, run_id: 'r_n', parent_run_id: '', depth: 0 })
  emit({
    event_type: 'tool_run_start', session_id: NEED_DM, run_id: 'r_n', id: 't_n', name: 'bash',
    arguments: JSON.stringify({ command: 'python x.py' }),
  })
  emit({
    event_type: 'hub_need',
    need: {
      id: 'need_1', kind: 'approval', status: 'pending', agent_id: 'ag_need', session_id: NEED_DM,
      title: '写文件前确认', created_at: new Date().toISOString(),
    },
  })
  let s = H.getState()
  let merged = hubActivitySummary(
    s.hubActivity[NEED_DM],
    pendingNeedsForScope(s.needs, { agentId: 'ag_need', groupId: '' }),
  )
  assert(merged.top.kind === 'waiting' && merged.top.glyph === 'shield' && merged.top.needsUser === true,
    'store：hub_need pending approval 合并为 waiting top（盖过工具）')

  emit({
    event_type: 'hub_need',
    need: {
      id: 'need_2', kind: 'failure', status: 'pending', agent_id: 'ag_need', session_id: NEED_DM,
      title: '执行失败', created_at: new Date().toISOString(),
    },
  })
  s = H.getState()
  merged = hubActivitySummary(
    s.hubActivity[NEED_DM],
    pendingNeedsForScope(s.needs, { agentId: 'ag_need', groupId: '' }),
  )
  assert(merged.top.kind === 'waiting' && merged.top.id === 'need:need_1',
    'store：failure need 不冒充等待（top 仍是 pending approval）')
  assert(pendingNeedsForScope(s.needs, { agentId: 'ag_need', groupId: '' }).every((n) => n.kind !== 'failure'),
    'store：pendingNeedsForScope 过滤 failure')

  emit({
    event_type: 'hub_need',
    need: { id: 'need_1', kind: 'approval', status: 'resolved', agent_id: 'ag_need', session_id: NEED_DM },
  })
  s = H.getState()
  merged = hubActivitySummary(
    s.hubActivity[NEED_DM],
    pendingNeedsForScope(s.needs, { agentId: 'ag_need', groupId: '' }),
  )
  assert(merged.top.kind === 'exec' && merged.top.glyph === 'python',
    'store：resolved need 移除后等待态消失（failure 仍不算等待，回落到工具）')
}

console.log(`\n✅ hub 活动指示：${pass} 项全部通过`)
