// turnSettle-test.ts —— 「这一轮是否还在跑」的判定（结算时机唯一口径，node:test 无 DOM）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { hookOnlyLive, resolveRunState, turnLive } from './turnSettle'

test('运行中的空档（llm_end 之后、下一次 llm_start 之前）仍算在跑 —— 这是提前折叠的根因', () => {
  // 上一版：turn.running=false 且 run 节点缺失 → 判成已结算（用户报障的形态）
  assert.equal(turnLive({ isLast: true, turnRunning: false, runEnded: false }), true)
})

test('AgentEnd 之后才结算', () => {
  assert.equal(turnLive({ isLast: true, turnRunning: false, runEnded: true }), false)
})

test('历史轮（不是最后一轮）一律已结算', () => {
  assert.equal(turnLive({ isLast: false, turnRunning: false, runEnded: false }), false)
})

test('历史轮里仍有工具在跑（运行中插了新的用户消息）→ 仍在跑', () => {
  assert.equal(turnLive({ isLast: false, turnRunning: true, runEnded: false }), true)
})

test('已交卷 + 后台任务仍在跑（块上残留 running）→ 折叠，不得拉回 Working', () => {
  // 用户 2026-10 报障的形态：主 run 8 秒结束、agent_spawn 的后台子 agent 还在跑，
  // 旧判据（turnRunning 优先）让 Working 与时钟一直挂着，Worked for / 轮尾账永不出现。
  // AgentEnd 是这次运行的交卷时刻；后台任务的完成走自己的记录行（task_delivery），
  // 不是把整轮重新打开。
  assert.equal(turnLive({ isLast: true, turnRunning: true, runEnded: true }), false)
  assert.equal(turnLive({ isLast: false, turnRunning: true, runEnded: true }), false)
})

test('新一次 run 开始后，上一轮残留的 running 不得把上一轮重新点亮（sameRun=false）', () => {
  // 用户 2026-10 报障：上一轮 AgentEnd 已交卷，用户紧接着发下一条 → 视图级 runEnded 被
  // 新的 agent_start 翻回 false，而上一轮里还挂着后台子 agent / promoted 工具的
  // status='running'。只看 turnRunning 就会让上一轮的 Working 与时钟重新开始。
  assert.equal(turnLive({ isLast: false, turnRunning: true, runEnded: false, sameRun: false }), false)
  // 正在跑的那一轮不受影响
  assert.equal(turnLive({ isLast: true, turnRunning: true, runEnded: false, sameRun: true }), true)
  // 没有 runId 的旧数据（sameRun 省略）沿用老行为
  assert.equal(turnLive({ isLast: false, turnRunning: true, runEnded: false }), true)
})

test('子会话页用自己的运行态 —— 主 agent 已交卷不能把子会话判成 Worked', () => {
  // 用户 2026-10 报障：左栏点进一个子智能体，顶部写着「执行中 5m37s」，正文第一屏却是
  // 「Worked for 4m47s」。Narrative 的运行态三件套此前一律读主会话视图，于是主 agent
  // 交卷（后台子 agent 还在跑，或主/子 run id 不同）就把子会话整段判成已结算。
  const own = resolveRunState({ own: { live: true, startedAt: 100, runId: 'r-sub' }, mainEnded: true, mainStartedAt: 1, mainRunId: 'r-main' })
  assert.deepEqual(own, { ended: false, startedAt: 100, runId: 'r-sub' }, '子会话在跑：不得用主会话的 ended，时钟从子 run 起算')
  assert.equal(turnLive({ isLast: true, turnRunning: false, runEnded: own.ended }), true, '子会话在跑 → 最后一轮是 Working')
  // 子 agent 自己结束了 → 结算（与主会话是否在跑无关）
  assert.equal(resolveRunState({ own: { live: false }, mainEnded: false }).ended, true, '子 agent 交卷后一律结算')
  // 主会话页没有 own → 行为不变
  assert.deepEqual(resolveRunState({ mainEnded: false, mainStartedAt: 7, mainRunId: 'r-main' }), { ended: false, startedAt: 7, runId: 'r-main' })
})

test('hook 在第一次 LLM 调用之前跑：没有工作块也要画 Working 头（SessionStart / UserPromptSubmit）', () => {
  // 用户发完第一句，hook 还在跑：blocks 里只有 user，turn.running=false、没有 live 盒。
  assert.equal(
    hookOnlyLive({ activeHook: { event: 'SessionStart' }, isLast: true, hasPanel: false }),
    true,
    '不能因为还没有工具行就什么都不显示 —— 用户会以为卡死了',
  )
  assert.equal(hookOnlyLive({ activeHook: { event: 'UserPromptSubmit' }, isLast: true, hasPanel: false }), true)
})

test('hook 头不与已有的 Working 盒 / Waiting 头 / 历史轮重复', () => {
  assert.equal(hookOnlyLive({ activeHook: { event: 'PreToolUse' }, isLast: true, hasPanel: true }), false, '盒子里已经会说 running automation')
  assert.equal(hookOnlyLive({ activeHook: { event: 'SessionStart' }, isLast: true, hasPanel: false, waiting: 'approval' }), false, 'Waiting 优先')
  assert.equal(hookOnlyLive({ activeHook: { event: 'SessionStart' }, isLast: false, hasPanel: false }), false, '历史轮不亮')
  assert.equal(hookOnlyLive({ activeHook: null, isLast: true, hasPanel: false }), false)
  assert.equal(hookOnlyLive({ activeHook: { event: 'SessionStart' }, isLast: true, hasPanel: false, multiRun: true }), false, '多段盒子自己渲染')
})
