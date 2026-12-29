// agentActivity-test.ts —— Agent 活动推导单测（node:test，无 DOM）。
//
// 钉死三件事：
//   · 工具分类（Bash 里的 python/node 识别、读写文件/技能/提问/子智能体…）；
//   · 用户确认的优先级顺序（等你确认 > 重试 > 命令/改文件 > 读取/技能 > 其他工具 >
//     压缩 > 输出 > 思考 > 子智能体占位），同级按最早开始时间；
//   · SessionView 三条投影（会话聚合 / run 作用域 / 子智能体树）不重复计数、
//     能看见子 run 的活动。
//
// 运行：esbuild bundle 后 node --test（见 package.json 的 test:agent-activity）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  ACTIVITY_RANK,
  activityState,
  activityText,
  activityTooltip,
  classifyShellCommand,
  classifyToolActivity,
  deriveScopeActivity,
  deriveSessionActivity,
  topActivity,
  type Activity,
} from './agentActivity'
import type { SessionView } from '../store/useAppStore'

function makeView(p: Partial<SessionView> = {}): SessionView {
  return {
    blocks: [],
    approvals: [],
    runNodes: [],
    diffs: [],
    compressing: false,
    todos: [],
    usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0 },
    git: {} as never,
    gitFiles: [],
    gitHistory: [],
    gitLoading: false,
    turns: [],
    costUsd: 0,
    listCostUsd: 0,
    shownCostUsd: 0,
    toolStartTs: {},
    streaming: false,
    runEnded: false,
    aborted: false,
    reqBlock: {},
    runningAgentCount: 0,
    thinkStartTs: {},
    turnThinkMs: {},
    turnTtft: {},
    questions: [],
    pendingQueue: [],
    rightExpanded: false,
    rightLayout: 'split' as never,
    traceEvents: [],
    ...p,
  } as unknown as SessionView
}

const t = (k: string) => k
const rootNode = { id: 'r1', label: 'main', status: 'running' as const, depth: 0, kind: 'run' as const, startedAt: 100 }
const childNode = (id: string, parentId: string, startedAt = 200) => ({
  id, parentId, label: id, status: 'running' as const, depth: 1, kind: 'run' as const, startedAt,
})

test('classifyShellCommand：cd/export 之后的 python / node 才是被运行的程序', () => {
  assert.equal(classifyShellCommand('python3 train.py --epochs 3').kind, 'python')
  assert.equal(classifyShellCommand('python3 train.py --epochs 3').detail, 'python3 train.py --epochs 3')
  assert.equal(classifyShellCommand('FOO=1 BAR=2 /usr/bin/python3.12 app.py').kind, 'python')
  assert.equal(classifyShellCommand('cd web && npm run build').kind, 'node')
  assert.equal(classifyShellCommand('export NODE_ENV=test && node server.js').kind, 'node')
  assert.equal(classifyShellCommand('source .venv/bin/activate && python main.py').kind, 'python')
  assert.equal(classifyShellCommand('git status && ls').kind, 'bash')
  assert.equal(classifyShellCommand('ls -la').kind, 'bash')
  assert.equal(classifyShellCommand('uv run python tool.py').kind, 'python')
  assert.equal(classifyShellCommand('sudo -u root python3 x.py').kind, 'python')
  assert.equal(classifyShellCommand('env -i FOO=1 python3 x.py').kind, 'python')
})

test('classifyToolActivity：工具 → 图标 / 文案 / 摘要', () => {
  const bash = classifyToolActivity({ id: '1', name: 'bash', args: JSON.stringify({ command: 'ls -la' }) })
  assert.equal(bash.glyph, 'terminal')
  assert.equal(bash.labelKey, 'activity.bash')
  assert.equal(bash.detail, 'ls -la')
  assert.equal(bash.rank, ACTIVITY_RANK.exec)

  const npm = classifyToolActivity({ id: '1b', name: 'bash', args: JSON.stringify({ command: 'npm test' }) })
  assert.equal(npm.glyph, 'node', 'npm 属于 Node 生态，按 Node 脚本显示')

  const py = classifyToolActivity({ id: '2', name: 'bash', args: JSON.stringify({ command: 'cd app && python3 a.py' }) })
  assert.equal(py.glyph, 'python')
  assert.equal(py.detail, 'python3 a.py')

  const node = classifyToolActivity({ id: '3', name: 'bash', args: JSON.stringify({ command: 'node build.js' }) })
  assert.equal(node.glyph, 'node')

  const runPy = classifyToolActivity({ id: '4', name: 'run_python', args: JSON.stringify({ code: 'print(1)' }) })
  assert.equal(runPy.glyph, 'python')
  assert.equal(runPy.detail, undefined, 'run_python 的 args 是源码，不能当摘要显示')

  const write = classifyToolActivity({ id: '5', name: 'write_file', args: JSON.stringify({ path: 'src/a/auth.go' }) })
  assert.equal(write.glyph, 'edit')
  assert.equal(write.labelKey, 'activity.write')
  assert.equal(write.detail, 'auth.go')

  const edit = classifyToolActivity({ id: '6', name: 'edit_file', args: JSON.stringify({ path: 'src/b.ts' }) })
  assert.equal(edit.labelKey, 'activity.edit')
  assert.equal(edit.rank, ACTIVITY_RANK.edit)

  const read = classifyToolActivity({ id: '7', name: 'read_file', args: JSON.stringify({ path: 'README.md' }) })
  assert.equal(read.glyph, 'read')
  assert.equal(read.rank, ACTIVITY_RANK.read)

  const grep = classifyToolActivity({ id: '8', name: 'grep', args: JSON.stringify({ pattern: 'foo(' }) })
  assert.equal(grep.glyph, 'search')
  assert.equal(grep.detail, 'foo(')

  const skill = classifyToolActivity({ id: '9', name: 'SKILL', args: JSON.stringify({ name: 'visual-review' }) })
  assert.equal(skill.glyph, 'skill')
  assert.equal(skill.detail, 'visual-review')

  const web = classifyToolActivity({ id: '10', name: 'web_search', args: JSON.stringify({ query: 'lucide' }) })
  assert.equal(web.glyph, 'web')
  assert.equal(web.rank, ACTIVITY_RANK.web)

  const ask = classifyToolActivity({ id: '11', name: 'ask_user', args: JSON.stringify({ questions: [{ question: '选哪个？' }] }) })
  assert.equal(ask.glyph, 'question')
  assert.equal(ask.needsUser, true)
  assert.equal(ask.rank, ACTIVITY_RANK.wait)

  const agent = classifyToolActivity({ id: '12', name: 'agent_spawn', args: JSON.stringify({ prompt: '调研图标' }) })
  assert.equal(agent.glyph, 'subagent')
  assert.equal(agent.rank, ACTIVITY_RANK.subagent)

  const desk = classifyToolActivity({ id: '13', name: 'computer_click', args: '{}' })
  assert.equal(desk.glyph, 'desktop')
  assert.equal(desk.rank, ACTIVITY_RANK.tool)

  const mcp = classifyToolActivity({ id: '14', name: 'mcp__lens__search_logs', args: '{}' })
  assert.equal(mcp.glyph, 'tool')
  assert.equal(mcp.detail, 'mcp__lens__search_logs')

  const hooked = classifyToolActivity({ id: '15', name: 'bash', args: '{}', hookRunning: 'PreToolUse · guard', hookStartedAt: 55 })
  assert.equal(hooked.kind, 'hook')
  assert.equal(hooked.glyph, 'hook')
  assert.equal(hooked.rank, ACTIVITY_RANK.hook)
  assert.equal(hooked.startedAt, 55)
})

test('优先级：等确认 > 重试 > 命令/改文件 > 读取/技能 > 其他工具 > 压缩 > 输出 > 思考 > 子智能体', () => {
  const view = makeView({
    runNodes: [rootNode],
    blocks: [
      { kind: 'tool', id: 1, toolId: 't1', name: 'bash', args: JSON.stringify({ command: 'ls' }), status: 'running', startedAt: 1 },
      { kind: 'tool', id: 2, toolId: 't2', name: 'read_file', args: JSON.stringify({ path: 'a.ts' }), status: 'running', startedAt: 2 },
      { kind: 'tool', id: 3, toolId: 't3', name: 'computer_click', args: '{}', status: 'running', startedAt: 3 },
      { kind: 'error', id: 4, text: 'boom', retrying: true, retryAttempt: 2, retryMax: 3, retryStartedAt: 4 },
    ],
    approvals: [{ id: 'ap1', name: 'write_file', arguments: JSON.stringify({ path: 'x.ts' }), index: 0, runId: 'r1', arrivedAt: 5 }],
  })
  const s = deriveSessionActivity(view)!
  assert.equal(s.top.kind, 'waiting')
  assert.equal(s.top.glyph, 'shield')
  assert.equal(s.top.detail, 'write_file · x.ts')
  assert.equal(activityState(s.top), 'waiting')
  assert.equal(s.count, 5)

  // 去掉等待 → 重试
  const noWait = makeView({ ...view, approvals: [] })
  assert.equal(deriveSessionActivity(noWait)!.top.kind, 'retry')
  assert.equal(deriveSessionActivity(noWait)!.top.detail, '2/3')

  // 去掉重试 → 命令/改文件（bash 与 read 比）
  const noRetry = makeView({ ...noWait, blocks: noWait.blocks.filter((b) => b.kind !== 'error') })
  assert.equal(deriveSessionActivity(noRetry)!.top.kind, 'exec')

  // 去掉 bash → 读取优先于其他工具
  const onlyReadTool = makeView({
    ...noRetry,
    blocks: noRetry.blocks.filter((b) => !(b.kind === 'tool' && b.name === 'bash')),
  })
  assert.equal(deriveSessionActivity(onlyReadTool)!.top.kind, 'read')

  // 压缩夹在工具和输出之间
  const compressView = makeView({
    runNodes: [rootNode],
    blocks: [{ kind: 'assistant', id: 9, text: '半句', streaming: true, thinking: '' }],
    turnStartTs: { r1: 50 },
    compressing: true,
    compressStartTs: 60,
  })
  assert.equal(deriveSessionActivity(compressView)!.top.kind, 'compress')
  // 工具 > 压缩
  const compressPlusTool = makeView({
    ...compressView,
    blocks: [
      ...compressView.blocks,
      { kind: 'tool', id: 1, toolId: 't1', name: 'read_file', args: JSON.stringify({ path: 'a.ts' }), status: 'running', startedAt: 70 },
    ],
  })
  assert.equal(deriveSessionActivity(compressPlusTool)!.top.kind, 'read')
  // 压缩 > 输出
  const compressPlusOut = makeView({ ...compressView, blocks: [{ kind: 'assistant', id: 9, text: '半句', streaming: true, thinking: '' }] })
  assert.equal(deriveSessionActivity(compressPlusOut)!.top.kind, 'compress')

  // 输出 > 思考
  const llmView = makeView({
    runNodes: [rootNode],
    blocks: [{ kind: 'assistant', id: 9, text: '正文开始', streaming: true, thinking: '', runId: 'r1' }],
    turnStartTs: { r1: 50 },
    thinkStartTs: {},
  })
  assert.equal(deriveSessionActivity(llmView)!.top.kind, 'output')
  // 有 thinking 起始时间 → 思考优先于输出（同一轮里思考先行）
  const thinkingView = makeView({ ...llmView, thinkStartTs: { r1: 51 } })
  assert.equal(deriveSessionActivity(thinkingView)!.top.kind, 'thinking')

  // 子智能体占位优先级最低：有子 run 在思考时，会话显示子 run 的思考
  const subView = makeView({
    runNodes: [rootNode, childNode('c1', 'r1')],
    turnStartTs: { c1: 80 },
  })
  const subSummary = deriveSessionActivity(subView)!
  assert.equal(subSummary.top.kind, 'thinking')
  assert.equal(subSummary.top.runId, 'c1')
})

test('同级按最早开始；同时存在两个等待时最早的那个赢', () => {
  const acts: Activity[] = [
    { id: 'b', kind: 'waiting', glyph: 'question', rank: ACTIVITY_RANK.wait, labelKey: 'q', shortKey: 'q', startedAt: 200, needsUser: true },
    { id: 'a', kind: 'waiting', glyph: 'shield', rank: ACTIVITY_RANK.wait, labelKey: 'a', shortKey: 'a', startedAt: 100, needsUser: true },
  ]
  assert.equal(topActivity(acts)!.top.id, 'a')
  // 都没有 startedAt → 按 id 稳定
  const noTs = acts.map(({ startedAt: _s, ...x }) => x)
  assert.equal(topActivity(noTs)!.top.id, 'a')
  const sum = topActivity(acts)!
  assert.equal(sum.count, 2)
  assert.equal(sum.all[0].id, 'a')
})

test('ask_user 工具块与提问事件不重复计数', () => {
  const view = makeView({
    runNodes: [rootNode],
    blocks: [
      { kind: 'tool', id: 1, toolId: 'ask-1', name: 'ask_user', args: JSON.stringify({ questions: [{ question: '确认吗？' }] }), status: 'running', startedAt: 10 },
    ],
    questions: [{ id: 'q1', runId: 'r1', items: [{ id: 'i1', question: '确认吗？', options: [] }], ts: 11 }],
  })
  const s = deriveSessionActivity(view)!
  assert.equal(s.top.id, 'question:q1')
  assert.equal(s.count, 1, '同一个提问只能算 1 条（工具块不重复）')
})

test('子智能体活动：run 块与 runNode 去重；家长作用域能看到子 run 的真实活动', () => {
  const view = makeView({
    runNodes: [
      rootNode,
      childNode('c1', 'r1'),
      { id: 'tool-t1', parentId: 'c1', label: 'bash npm test', status: 'running', depth: 0, kind: 'tool', name: 'bash', args: JSON.stringify({ command: 'npm test' }), startedAt: 300 },
    ],
    blocks: [
      {
        kind: 'agent', id: 20, runId: 'c1', parentRunId: 'r1', label: 'explore', status: 'running', spawnedAt: 200,
        usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0 },
        items: [
          { kind: 'tool', toolId: 't1', name: 'bash', args: JSON.stringify({ command: 'npm test' }), status: 'running', startedAt: 300, runId: 'c1' },
        ],
      },
    ],
  })
  const child = deriveScopeActivity(view, 'c1')!
  assert.equal(child.top.kind, 'exec')
  assert.equal(child.top.detail, 'npm test')
  assert.equal(child.count, 1, 'block item 与 runNode 是同一个工具，只算一条')

  const parent = deriveScopeActivity(view, 'r1')!
  assert.equal(parent.top.kind, 'exec', '父作用域看到子 run 的命令，而不是只显示占位')
  assert.equal(parent.top.runId, 'c1')

  const session = deriveSessionActivity(view)!
  assert.equal(session.top.kind, 'exec')
  assert.equal(session.count, 1)
})

test('子智能体默认态：子 run 无具体活动时显示思考中；父 run 有活跃子 run 时不重复占位', () => {
  const view = makeView({
    runNodes: [rootNode, childNode('c1', 'r1')],
    blocks: [
      {
        kind: 'agent', id: 20, runId: 'c1', parentRunId: 'r1', label: 'explore', status: 'running', spawnedAt: 200,
        usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0 },
        items: [],
      },
    ],
  })
  // 子 run 自己没有任何活动 → 默认思考；父 run 的占位排在子 run 思考之后
  const session = deriveSessionActivity(view)!
  assert.equal(session.top.kind, 'thinking')
  assert.equal(session.top.runId, 'c1')
  // 只推导父 run 自己的话（不经 scope）？这里用 scope 仍含子 run；用无子 run 的视图验证占位
  const onlyParent = deriveSessionActivity(makeView({ runNodes: [rootNode] }))
  assert.equal(onlyParent?.top.kind, 'thinking')
})

test('等待态不依赖 runNode：恢复视图里只剩审批/提问也能显示', () => {
  const onlyApproval = makeView({
    approvals: [{ id: 'ap', name: 'bash', arguments: JSON.stringify({ command: 'rm -rf /tmp/x' }), index: 0, arrivedAt: 1 }],
  })
  const s = deriveSessionActivity(onlyApproval)!
  assert.equal(s.top.kind, 'waiting')
  assert.equal(s.top.detail, 'bash · rm -rf /tmp/x')
  const onlyQuestion = makeView({ questions: [{ id: 'q', items: [{ id: 'i', question: '继续？', options: [] }], ts: 2 }] })
  assert.equal(deriveSessionActivity(onlyQuestion)!.top.kind, 'waiting')
})

test('activityText / activityTooltip：短标签、并发列表', () => {
  const a: Activity = {
    id: 'tool:1', kind: 'exec', glyph: 'terminal', rank: ACTIVITY_RANK.exec,
    labelKey: 'activity.bash', shortKey: 'activity.bash.short', detail: 'npm test', startedAt: 1,
  }
  const b: Activity = {
    id: 'tool:2', kind: 'read', glyph: 'read', rank: ACTIVITY_RANK.read,
    labelKey: 'activity.read', shortKey: 'activity.read.short', detail: 'a.ts', startedAt: 2,
  }
  assert.equal(activityText(a, t), 'activity.bash · npm test')
  assert.equal(activityText(a, t, { short: true, detail: false }), 'activity.bash.short')
  const sum = topActivity([b, a])!
  const tip = activityTooltip(sum.top, t, sum)
  assert.match(tip, /activity\.bash · npm test/)
  assert.match(tip, /activity\.read · a\.ts/)
})
test('已摘离为后台任务的工具（promoted）不再是「此刻在做」的活动', () => {
  // 2026-12 用户报障：长 bash 自动摘离为后台任务后（promoted 置位，任务仍在跑 → status 还是
  // running），Working 头 / 输入框上沿运行条 / 左栏会话行一直显示那条 bash，不再跟着实时
  // 活动变。已摘离的工具属于任务自己的生命周期，不属于「Agent 此刻在做什么」。
  const promotedBash = {
    kind: 'tool' as const, id: 1, toolId: 'bg', taskId: 'tooltask-1', promoted: true, process: false,
    name: 'bash', args: JSON.stringify({ command: 'docker pull mysql:8.0 2>&1' }),
    status: 'running' as const, startedAt: 1,
  }
  const promotedToolNode = {
    id: 'tool-bg', parentId: 'r1', label: 'bash docker pull', status: 'running' as const, depth: 0,
    kind: 'tool' as const, name: 'bash', taskId: 'tooltask-1', promoted: true, startedAt: 1,
  }
  const onlyPromoted = makeView({
    runNodes: [rootNode, promotedToolNode],
    blocks: [promotedBash],
    turnStartTs: { r1: 50 },
  })
  const s1 = deriveSessionActivity(onlyPromoted)!
  assert.equal(s1.top.kind, 'thinking', '只有被摘离的后台任务时，回落到「思考中」而不是那条 bash')

  // 有别的当前活动（读文件）时，显示的是它，而不是被摘离的 bash
  const withRead = makeView({
    ...onlyPromoted,
    turnStartTs: {},
    blocks: [
      promotedBash,
      { kind: 'tool', id: 2, toolId: 'r1', name: 'read_file', args: JSON.stringify({ path: 'a.ts' }), status: 'running', startedAt: 60 },
    ],
  })
  const s2 = deriveSessionActivity(withRead)!
  assert.equal(s2.top.kind, 'read')
  assert.equal(s2.top.detail, 'a.ts')
  assert.equal(s2.count, 1, '被摘离的后台任务不算并发活动（tooltip 的 +N 不能虚增）')

  // 子智能体卡片内的工具项同样：promoted 项不进活动
  const subPromoted = makeView({
    runNodes: [rootNode, childNode('c1', 'r1')],
    blocks: [
      {
        kind: 'agent', id: 20, runId: 'c1', parentRunId: 'r1', label: 'worker', status: 'running', spawnedAt: 200,
        usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0 },
        items: [
          {
            kind: 'tool', toolId: 'bg2', taskId: 'tooltask-2', promoted: true, name: 'bash',
            args: JSON.stringify({ command: 'docker pull' }), status: 'running', startedAt: 210, runId: 'c1',
          },
        ],
      },
    ],
  })
  const child = deriveScopeActivity(subPromoted, 'c1')!
  assert.equal(child.top.kind, 'thinking', '子 run 里被摘离的工具也不能冒充当前活动')
  assert.equal(deriveSessionActivity(subPromoted)!.top.kind, 'thinking')
})
