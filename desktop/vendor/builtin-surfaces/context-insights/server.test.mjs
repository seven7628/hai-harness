// server.test.mjs —— 纯函数回归：口径（计费/命中/去重）坏掉时先红在这里。
// 运行：node --test server.test.mjs
import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import {
  buildReport,
  dayKey,
  normalizeMetric,
  primaryProgram,
  rangeOf,
  aggregateEvents,
  usageTotalsOf,
  isSubagentStart,
  workspaceSummary,
} from './server.mjs'

function metric({ ts = '2026-11-25T10:00:00-08:00', input = 1000, output = 100, cacheRead = 0, cacheWrite = 0, reasoning = 0, sem = 'protocol:openai', provider = 'p', model = 'm', sid = 's1', ws = '/w', kind = 'call', cost = null, prices = {} } = {}) {
  return normalizeMetric({
    Timestamp: ts,
    Workspace: ws,
    SessionID: sid,
    Provider: provider,
    Model: model,
    Kind: kind,
    Usage: {
      Input: input,
      Output: output,
      CacheRead: cacheRead,
      CacheWrite: cacheWrite,
      Reasoning: reasoning,
      InputSemantics: sem,
      Cost: cost || { Total: 0, Priced: true, Source: 'upstream' },
    },
  }, prices)
}

test('Input 已是总输入：任意 InputSemantics 都不再相加（core.Usage 契约）', () => {
  // provider 层已把 Anthropic 的 raw input_tokens + cache 归一进 Input；InputSemantics
  // 只是判定来源标记，不是「还要不要再加缓存」的指令。之前按 protocol:anthropic 再加
  // 一次 CacheRead，让 Minimax token-plan 的 164M 变 327M、命中率 99% → 50%。
  for (const sem of ['protocol:anthropic', 'annotation:exclusive', 'annotation:inclusive', 'protocol:openai', 'shape:inclusive', '']) {
    const e = metric({ input: 1000, output: 100, cacheRead: 800, cacheWrite: 50, sem })
    assert.equal(e.billedInput, 1000, `billedInput (${sem})`)
    assert.equal(e.uncachedInput, 150, `uncachedInput (${sem})`)
    assert.equal(e.total, 1100, `total (${sem})`)
  }
})

test('坏行防御：CacheRead+CacheWrite > Input（误标已含的 Anthropic 行）补回总输入', () => {
  const e = metric({ input: 100, output: 50, cacheRead: 800, cacheWrite: 50, sem: 'annotation:inclusive' })
  assert.equal(e.billedInput, 950) // 100 + 800 + 50
  assert.equal(e.uncachedInput, 100)
  assert.equal(e.total, 1000)
})

test('SubAgent usage 汇总：Input 已是总输入 + 推理不重复加总 + 坏行补回', () => {
  const inc = usageTotalsOf({ Input: 1000, Output: 100, CacheRead: 800, CacheWrite: 50, Reasoning: 40, InputSemantics: 'protocol:openai' })
  assert.equal(inc.tokens, 1100)
  assert.equal(inc.uncachedInput, 150)
  const exc = usageTotalsOf({ Input: 1050, Output: 100, CacheRead: 800, CacheWrite: 50, Reasoning: 40, InputSemantics: 'protocol:anthropic' })
  assert.equal(exc.tokens, 1150)
  assert.equal(exc.uncachedInput, 200)
  const repaired = usageTotalsOf({ Input: 200, Output: 100, CacheRead: 800, CacheWrite: 50, InputSemantics: 'annotation:inclusive' })
  assert.equal(repaired.input, 1050)
  assert.equal(repaired.uncachedInput, 200)
  assert.equal(repaired.tokens, 1150)
})

test('推理是 Output 的拆分，不重复加总', () => {
  const e = metric({ output: 100, reasoning: 40 })
  assert.equal(e.total, 1100)
  const input = 1000
  const comp = e.uncachedInput + e.cacheRead + e.cacheWrite + e.reasoning + Math.max(0, e.output - e.reasoning)
  assert.equal(comp, input + 100)
})

test('上游自报成本（µUSD）优先，零价仍是已定价', () => {
  const e = metric({ cost: { Total: 1234, Priced: true, Source: 'upstream' } })
  assert.equal(e.costUsd, 0.001234)
  assert.equal(e.priced, true)
})

test('订阅端点实收 0 → 用清单价展示，两个数都留着（2026-12-01 报障）', () => {
  // OpenCode Zen Go 这类端点每笔 Total=0、ListTotal 有值：只读 Total 会让整块看板 $0.00。
  const e = metric({ cost: { Total: 0, Priced: true, Source: 'upstream', ListTotal: 2874 } })
  assert.equal(e.costUsd, 0.002874) // 展示口径：实收为 0 回落到清单价
  assert.equal(e.billedUsd, 0)
  assert.equal(e.listUsd, 0.002874)
  assert.equal(e.priced, true)
  // 实收 > 0 时实收优先，清单价只做对照（不是相加）。
  const paid = metric({ cost: { Total: 500, Priced: true, Source: 'upstream', ListTotal: 900 } })
  assert.equal(paid.costUsd, 0.0005)
  assert.equal(paid.listUsd, 0.0009)
})

test('无价行标记 unpriced（成本 0 不等于免费）', () => {
  const e = metric({ provider: 'unknown', model: 'nope', cost: { Total: 0, Priced: false, Source: 'none' } })
  assert.equal(e.priced, false)
  assert.equal(e.costUsd, 0)
})

test('SubAgent 判据：tooltask 是后台工具任务，不是子智能体', () => {
  assert.equal(isSubagentStart({ depth: 0, task_id: 'tooltask-abc' }), false)
  assert.equal(isSubagentStart({ depth: 0, task_id: 'task-abc' }), true)
  assert.equal(isSubagentStart({ depth: 1 }), true)
  assert.equal(isSubagentStart({ depth: 0, parent_run_id: 'r1' }), true)
  assert.equal(isSubagentStart({ depth: 0 }), false)
})

test('命令按派发取主程序：管道/&&/cd 前缀不重复计数', () => {
  assert.equal(primaryProgram('cd /x && grep -r foo . | head -20'), 'grep')
  assert.equal(primaryProgram("python3 - <<'PY'\nprint(1)\nPY"), 'python3')
  assert.equal(primaryProgram('FOO=1 git status'), 'git')
  assert.equal(primaryProgram('echo hi && ls'), 'ls')
  assert.equal(primaryProgram(''), '')
})

test('rangeOf：今天/7/30/全部/单日', () => {
  const now = new Date(2026, 10, 25, 12, 0, 0)
  assert.equal(rangeOf('today', now).days, 1)
  assert.equal(rangeOf('7', now).from.getDate(), 19)
  assert.equal(rangeOf('30', now).from.getDate(), 27)
  assert.equal(rangeOf('all', now).from, null)
  const d = rangeOf('day:2026-11-20', now)
  assert.equal(d.day, '2026-11-20')
  assert.equal(d.days, 1)
})

function fixtureIndex() {
  const day = dayKey(new Date('2026-11-25T12:00:00'))
  const bucket = {
    llmMs: 60_000,
    llmCalls: 2,
    toolMs: 10_000,
    toolCalls: 3,
    tools: {
      bash: { calls: 3, errors: 1, ms: 10_000, last: Date.parse('2026-11-25T10:05:00-08:00') },
      read_file: { calls: 1, errors: 0, ms: 0, last: Date.parse('2026-11-25T10:06:00-08:00') },
    },
    cmds: { git: { calls: 2, last: Date.parse('2026-11-25T10:05:00-08:00') } },
    skills: { docx: { calls: 1, last: Date.parse('2026-11-25T10:06:00-08:00') } },
  }
  return {
    version: 2,
    files: {
      '/e/s1.jsonl': {
        fp: '/e/s1.jsonl',
        sessionId: 's1',
        workspace: '/w',
        title: '测试会话',
        days: { [day]: bucket },
        agents: {
          'task-demo': {
            key: 'task-demo',
            taskId: 'task-demo',
            name: '勘探子任务',
            tool: 'agent_spawn',
            depth: 1,
            parentTaskId: '',
            firstTs: Date.parse('2026-11-25T10:01:00-08:00'),
            lastTs: Date.parse('2026-11-25T10:03:00-08:00'),
            status: 'completed',
            models: { m: 1 },
            runs: {
              'r-demo': {
                runId: 'r-demo',
                startTs: Date.parse('2026-11-25T10:01:00-08:00'),
                endTs: Date.parse('2026-11-25T10:03:00-08:00'),
                durationMs: 120000,
                finish: 'stop',
                status: 'completed',
                model: 'm',
                llmCalls: 2,
                tokens: 1100,
                input: 1000,
                output: 100,
                reasoning: 40,
                cacheRead: 800,
                cacheWrite: 0,
                uncachedInput: 200,
                costUsd: 0,
              },
            },
            tools: { bash: { calls: 2, errors: 1, ms: 1000, last: Date.parse('2026-11-25T10:02:00-08:00') } },
            llmCalls: 2,
          },
        },
        runAgent: { 'r-demo': 'task-demo' },
        pendingTools: {},
        pendingLLM: {},
      },
    },
  }
}

test('buildReport：KPI / 构成 / 工具筛选 / 会话标题', () => {
  const entries = [
    metric({ ts: '2026-11-25T10:00:00-08:00', input: 1000, output: 100, cacheRead: 800, reasoning: 40, sid: 's1' }),
    metric({ ts: '2026-11-25T10:05:00-08:00', input: 500, output: 50, cacheRead: 100, sid: 's1' }),
    metric({ ts: '2026-11-25T10:06:00-08:00', input: 300, output: 30, sid: 's2', provider: 'q', model: 'n' }),
  ]
  const report = buildReport({
    entries,
    index: fixtureIndex(),
    titles: { s1: 'AI 标题' },
    range: '7',
    now: new Date(2026, 10, 25, 12, 0, 0),
  })
  assert.equal(report.kpi.sessions, 2)
  assert.equal(report.kpi.tokens, 1100 + 550 + 330)
  assert.equal(report.kpi.cacheHit, 900 / 1800)
  assert.equal(report.kpi.activeMs, 6 * 60_000) // s1 5m + 末尾 30s，s2 30s，中间隔 30s
  assert.equal(report.kpi.subagentCount, 1)
  assert.equal(report.kpi.subagentRuns, 1)
  assert.equal(report.kpi.subagentTokens, 1100)
  assert.equal(report.kpi.subagentShare, 1100 / 1980)
  assert.equal(report.subagents[0].name, '勘探子任务')
  assert.equal(report.subagents[0].toolCalls, 2)
  assert.equal(report.subagents[0].errors, 1)
  assert.equal(report.subagents[0].sessionTitle, 'AI 标题')
  assert.equal(report.sessions.find((s) => s.id === 's1').subagentCount, 1)
  assert.equal(report.sessions.find((s) => s.id === 's1').subagents[0].status, 'completed')
  assert.equal(report.models[0].calls, 2)
  assert.equal(report.sessions.find((s) => s.id === 's1').title, 'AI 标题')
  assert.equal(report.tools.find((t) => t.name === 'bash').calls, 3)
  assert.equal(report.commands[0].name, 'git')
  const comp = report.composition.reduce((a, c) => a + c.tokens, 0)
  assert.equal(comp, report.kpi.tokens)

  const filtered = buildReport({
    entries,
    index: fixtureIndex(),
    titles: {},
    range: '7',
    tool: 'read_file',
    now: new Date(2026, 10, 25, 12, 0, 0),
  })
  // s1 用过 read_file；s2 没有 → 只剩 s1 的两次调用
  assert.equal(filtered.kpi.sessions, 1)
  assert.equal(filtered.kpi.calls, 2)

  const byAgent = buildReport({
    entries,
    index: fixtureIndex(),
    titles: {},
    range: '7',
    agent: 'task-demo',
    now: new Date(2026, 10, 25, 12, 0, 0),
  })
  assert.equal(byAgent.kpi.sessions, 1)
  assert.equal(byAgent.sessions[0].id, 's1')
  assert.equal(byAgent.kpi.subagentCount, 1)

  const byMissingAgent = buildReport({
    entries,
    index: fixtureIndex(),
    titles: {},
    range: '7',
    agent: 'task-nope',
    now: new Date(2026, 10, 25, 12, 0, 0),
  })
  assert.equal(byMissingAgent.kpi.sessions, 0)
})

test('今天：KPI 只算今天，图表仍给近 7 天上下文', () => {
  const entries = [
    metric({ ts: '2026-11-20T10:00:00-08:00', input: 1000, output: 100, sid: 'old' }),
    metric({ ts: '2026-11-25T10:00:00-08:00', input: 500, output: 50, sid: 'today' }),
  ]
  const report = buildReport({ entries, index: fixtureIndex(), titles: {}, range: 'today', now: new Date(2026, 10, 25, 12, 0, 0) })
  assert.equal(report.kpi.sessions, 1)
  assert.equal(report.series.length, 7)
  assert.equal(report.series.reduce((a, s) => a + s.tokens, 0), 1100 + 550)
  assert.ok(report.series.some((s) => s.day === '2026-11-20' && s.tokens === 1100))
})

test('aggregateEvents：同一会话的重复日期只合并一次、工具 sessions 计数正确', () => {
  const index = fixtureIndex()
  const day = Object.keys(index.files['/e/s1.jsonl'].days)[0]
  index.files['/e/s2.jsonl'] = {
    ...index.files['/e/s1.jsonl'],
    fp: '/e/s2.jsonl',
    sessionId: 's2',
    days: { [day]: { ...index.files['/e/s1.jsonl'].days[day] } },
  }
  const agg = aggregateEvents(index, null, null, {})
  assert.equal(agg.total.tools.bash.calls, 6)
  assert.equal(agg.total.tools.bash.sessions.size, 2)
  assert.equal(agg.sessions.get('s1').cmds.git.calls, 2)
})

// —— 工作区 Token 汇总（2026-12）——
// 三条不能混的口径：①汇总不受 workspace 筛选影响（否则筛完只剩一行、点不回来）；
// ②跟随 model 筛选（与图表同口径）；③spark 固定近 7 天，不随 range 缩短。
test('workspaceSummary：按工作区汇总 Token/成本/命中/会话，share 以全量为分母', () => {
  const entries = [
    metric({ ts: '2026-11-25T10:00:00-08:00', input: 1000, output: 100, cacheRead: 800, sid: 's1', ws: '/w/a' }),
    metric({ ts: '2026-11-25T10:05:00-08:00', input: 500, output: 50, cacheRead: 100, sid: 's2', ws: '/w/a' }),
    metric({ ts: '2026-11-25T10:06:00-08:00', input: 300, output: 30, sid: 's3', ws: '/w/b', provider: 'q', model: 'n' }),
  ]
  const rows = workspaceSummary(entries, { now: new Date(2026, 10, 25, 12, 0, 0), sparkEntries: entries })
  assert.equal(rows.length, 2)
  const a = rows.find((w) => w.path === '/w/a')
  const b = rows.find((w) => w.path === '/w/b')
  assert.equal(a.tokens, 1100 + 550)
  assert.equal(a.sessions, 2)
  assert.equal(a.calls, 2)
  assert.equal(a.cacheHit, 900 / 1500)
  assert.equal(a.input, 1500)
  assert.equal(a.output, 150)
  assert.equal(a.modelMain, 'p/m')
  assert.ok(Math.abs(a.share + b.share - 1) < 1e-12)
  assert.equal(rows[0].path, '/w/a') // 按 Token 降序
  // spark 固定 7 天，最后一天是今天
  assert.equal(a.spark.length, 7)
  assert.equal(a.spark[6], 1650)
  assert.equal(b.spark[6], 330)
})

test('workspaceSummary：model 筛选生效；同名工作区用上一级路径消歧', () => {
  const entries = [
    metric({ ts: '2026-11-25T10:00:00-08:00', provider: 'p', model: 'm', sid: 's1', ws: '/one/go-code' }),
    metric({ ts: '2026-11-25T10:01:00-08:00', input: 300, output: 30, provider: 'q', model: 'n', sid: 's2', ws: '/one/go-code' }),
    metric({ ts: '2026-11-25T10:02:00-08:00', provider: 'p', model: 'm', sid: 's3', ws: '/two/go-code' }),
  ]
  const only = workspaceSummary(entries, { model: 'q/n', now: new Date(2026, 10, 25, 12, 0, 0) })
  assert.equal(only.length, 1)
  assert.equal(only[0].tokens, 330)
  const rows = workspaceSummary(entries, { now: new Date(2026, 10, 25, 12, 0, 0) })
  assert.deepEqual(rows.map((w) => w.label).sort(), ['one/go-code', 'two/go-code'])
})

test('buildReport：workspace 筛选只改 KPI / 会话，工作区汇总仍列全量（可点回来）', () => {
  const entries = [
    metric({ ts: '2026-11-25T10:00:00-08:00', input: 1000, output: 100, sid: 's1', ws: '/w/a' }),
    metric({ ts: '2026-11-25T10:06:00-08:00', input: 300, output: 30, sid: 's2', ws: '/w/b' }),
  ]
  const all = buildReport({ entries, index: fixtureIndex(), titles: {}, range: '7', now: new Date(2026, 10, 25, 12, 0, 0) })
  assert.equal(all.workspaces.length, 2)
  assert.equal(all.kpi.sessions, 2)
  const filtered = buildReport({ entries, index: fixtureIndex(), titles: {}, range: '7', workspace: '/w/a', now: new Date(2026, 10, 25, 12, 0, 0) })
  assert.equal(filtered.kpi.sessions, 1)
  assert.equal(filtered.kpi.tokens, 1100)
  // 汇总模块仍是两个工作区：它的作用就是让人从这里换工作区
  assert.equal(filtered.workspaces.length, 2)
  assert.equal(filtered.workspaces.find((w) => w.path === '/w/b').tokens, 330)
})

test('loadTitles：手动标题覆盖 AI 标题', async () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'ci-titles-'))
  const ws = path.join(dir, 'sessions', 'ws')
  fs.mkdirSync(ws, { recursive: true })
  fs.writeFileSync(path.join(ws, 'titles.json'), JSON.stringify({ titles: { a: 'AI', b: 'AI-B' } }))
  fs.writeFileSync(path.join(ws, 'titles_manual.json'), JSON.stringify({ titles: { a: '手动' } }))
  const { loadTitles } = await import('./server.mjs')
  const titles = loadTitles(dir)
  assert.equal(titles.a, '手动')
  assert.equal(titles.b, 'AI-B')
  fs.rmSync(dir, { recursive: true, force: true })
})

// —— 金额：清单价落地前的历史行、免费额度、账上没价 —— 三条不能混 ——

const USER_PRICES = { opencode2: { 'deepseek-v4.1-flash': { input: 0.15, cache_read: 0.003, cache_write: 0, output: 0.6 } } }

test('历史行（upstream 实收 0、无 ListTotal）按当前价目重算，实收仍为 0', () => {
  const e = metric({
    provider: 'opencode2',
    model: 'deepseek-v4.1-flash',
    input: 1000,
    cacheRead: 800,
    output: 100,
    cost: { Total: 0, Priced: true, Source: 'upstream' },
    prices: USER_PRICES,
  })
  // 未命中输入 200 ×0.15 + 缓存 800 ×0.003 + 输出 100 ×0.6（µUSD/1e6）
  const want = (200 * 0.15 + 800 * 0.003 + 100 * 0.6) / 1e6
  assert.ok(Math.abs(e.costUsd - want) < 1e-12, `${e.costUsd} != ${want}`)
  assert.equal(e.billedUsd, 0)
  assert.ok(Math.abs(e.listUsd - want) < 1e-12)
  assert.equal(e.priced, true)
})

test('explicit_zero（免费额度）配了价目也保持 0：免费是结论，不是缺数据', () => {
  const e = metric({
    provider: 'opencode2',
    model: 'deepseek-v4.1-flash',
    cost: { Total: 0, Priced: true, Source: 'explicit_zero' },
    prices: USER_PRICES,
  })
  assert.equal(e.costUsd, 0)
  assert.equal(e.listUsd, 0)
  assert.equal(e.priced, true)
})

test('账上没价（provider/model 都不在价目里）仍是 0，且不冒充已定价', () => {
  const e = metric({ provider: 'mystery', model: 'unknown-model', cost: null, prices: USER_PRICES })
  assert.equal(e.costUsd, 0)
  assert.equal(e.listUsd, 0)
})

test('上游实收 > 0：实收就是答案，清单价只在有值时做对照', () => {
  const e = metric({ cost: { Total: 4200, ListTotal: 9075, Priced: true, Source: 'upstream' }, prices: USER_PRICES })
  assert.ok(Math.abs(e.costUsd - 0.0042) < 1e-12)
  assert.ok(Math.abs(e.billedUsd - 0.0042) < 1e-12)
  assert.ok(Math.abs(e.listUsd - 0.009075) < 1e-12)
})
