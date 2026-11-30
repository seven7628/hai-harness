import { useEffect } from 'react'
import { Face } from '../components/runtime/Face'
import { AgentMark } from '../components/runtime/AgentMark'
import { AGENT_KINDS } from '../components/runtime/agent-marks'
import { Orbit } from '../components/runtime/Orbit'
import { WorkFold } from '../components/runtime/turn/WorkFold'
import { selectTurns, turnStats } from '../components/runtime/turn/selectTurns'
import { Ledger } from '../components/runtime/turn/Ledger'
import { Thinking } from '../components/NarrativeBlocks'
import { Compact } from '../components/runtime/blocks/Compact'
import { TodoBlock } from '../components/runtime/blocks/Todo'
import { ArtifactCard } from '../components/ArtifactCard'
import { AgentTaskCard } from '../components/TaskCard'
import { AsyncNote } from '../components/runtime/blocks/AsyncNote'
import { UserBlock } from '../components/runtime/blocks/UserBlock'
import { useAppStore } from '../store/useAppStore'
import type { MsgBlock } from '../store/useAppStore'

const SYSTEMS = ['pip', 'cat', 'ghost'] as const
const STATES = ['run', 'work', 'done', 'engaged'] as const

const box: React.CSSProperties = { display: 'flex', gap: 14, alignItems: 'center', flexWrap: 'wrap' }
const row: React.CSSProperties = { display: 'grid', gap: 8, padding: '14px 18px', borderBottom: '1px solid var(--ink-line)' }
const lab: React.CSSProperties = { font: '400 10px/1 var(--font-mono)', color: 'var(--ink-3)', letterSpacing: '.05em', textTransform: 'uppercase' }

/* a handful of blocks shaped like the store's, just enough to show a turn's
   working line: three tools, one subagent, one edited file, one compression */
const SAMPLE: MsgBlock[] = [
  { kind: 'user', id: 1, text: '切工作区的时候 skills 没有重新加载' },
  { kind: 'assistant', id: 2, text: '', streaming: false, thinking: 'x', durMs: 4820 },
  { kind: 'tool', id: 3, toolId: 'a', name: 'grep', args: 'os.UserHomeDir', status: 'done', durMs: 431 },
  { kind: 'tool', id: 4, toolId: 'b', name: 'read_file', args: 'session/restore.go', status: 'done', durMs: 122, diff: { path: 'session/restore.go', added: 14, removed: 2 } },
  { kind: 'tool', id: 5, toolId: 'c', name: 'bash', args: 'go test ./session', status: 'done', durMs: 9180 },
  { kind: 'agent', id: 6, runId: 'r1', label: 'scan callers', status: 'completed', spawnedAt: Date.now(), usage: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0 }, items: [] },
  { kind: 'assistant', id: 7, text: '已定位并修复该问题。', streaming: false, thinking: '', durMs: 3120 },
]

const C = (over: Partial<MsgBlock>) => ({ kind: 'compression', id: 99, before: 18, after: 3, ...over }) as MsgBlock

/* three stand-ins for screenshots: the fan only needs something to fan */
function shot(hue: number) {
  const svg =
    '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 220" width="320" height="220">' +
    '<rect width="320" height="220" fill="hsl(' + hue + ' 18% 12%)"/>' +
    '<rect y="0" width="320" height="20" fill="hsl(' + hue + ' 12% 18%)"/>' +
    '<circle cx="12" cy="10" r="3" fill="hsl(' + hue + ' 60% 70%)" opacity=".55"/>' +
    '<circle cx="23" cy="10" r="3" fill="hsl(' + hue + ' 60% 70%)" opacity=".4"/>' +
    '<rect x="26" y="44" width="180" height="7" rx="3" fill="hsl(' + hue + ' 50% 70%)" opacity=".5"/>' +
    '<rect x="26" y="64" width="132" height="7" rx="3" fill="hsl(' + hue + ' 50% 70%)" opacity=".3"/>' +
    '<rect x="26" y="96" width="268" height="96" rx="8" fill="hsl(' + hue + ' 20% 16%)"/>' +
    '</svg>'
  return 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg)
}

const SHOTS = [shot(212), shot(150), shot(28)]

const ASKED: MsgBlock = {
  kind: 'user',
  id: 900,
  text: '切工作区的时候 /visual-ui 没有重新加载，@session/restore.go 里的路径还是写死的 `HOME`',
  ts: Date.now(),
  refs: [
    { path: '@session/restore.go', status: 'loaded', kind: 'file' },
    { path: '@design/agent-runtime', status: 'loaded', kind: 'dir' },
    { path: '@session/nope.go', status: 'missing' },
    { path: '@.env', status: 'blocked' },
  ],
  contents: SHOTS.map((src) => ({ type: 'image' as const, content: src })),
}

const COMPACTS: { name: string; b: Extract<MsgBlock, { kind: 'compression' }> }[] = [
  { name: 'running', b: C({ active: true, startedAt: Date.now() }) as never },
  {
    name: 'done',
    b: C({
      ctxTokens: 6800,
      ctxTokensBefore: 42100,
      durMs: 1800,
      reason: 'automatic',
      model: 'deepseek-v4-flash',
      usage: { input: 42100, output: 900, cacheRead: 39000, cacheWrite: 0, cacheWrite1h: 0, reasoning: 0, costUsd: 0.0021 },
      summary:
        '用户报告 TestSessionRestore 连跑 5 次挂 2 次。根因不在被测代码：夹具把 HOME 指向仓库内的 fixture 目录，并行跑时两个进程互相清空对方的状态。已把夹具改成 t.TempDir()，restore.go 的路径解析收敛为单一入口。未决：mock.ts 里那份硬编码路径是否一并删除。',
      analysis:
        '18 条里只有 4 条改变了结论：两次失败、一次 diff、一次 5 次跑。\n工具结果头要留（复现结论要用），grep 原始输出 4 条没有被再次引用过，可以丢。\n压成一段 summary 而不是 summary + 片段：下一轮要的是结论和未决项，不是旧原文。',
    }) as never,
  },
  { name: 'failed', b: C({ error: 'llm_error: context length exceeded (400)' }) as never },
  { name: 'aborted', b: C({ aborted: true }) as never },
]

export function RuntimeLab() {
  // the lab has no bridge: seed the two skills the token chips need to exist
  useEffect(() => {
    useAppStore.setState({
      skills: [
        { name: 'visual-ui', description: '', enabled: true },
        { name: 'docx', description: '', enabled: false },
      ],
    })
  }, [])
  const turn = selectTurns(SAMPLE)[0]
  const stats = turnStats(turn)
  return (
    <div style={{ padding: 18 }}>
      <div style={{ ...row, borderBottom: 'none' }}>
        <span style={lab}>the mark · 3 systems × 4 states · 14 / 22 / 40px</span>
        {SYSTEMS.map((s) => (
          <div key={s} style={box}>
            {STATES.map((st) => (
              <span key={st} style={box}>
                <Face system={s} state={st} />
                <Face system={s} state={st} size={22} />
                <Face system={s} state={st} size={40} />
              </span>
            ))}
          </div>
        ))}
      </div>

      <div style={row}>
        <span style={lab}>user · rail + tokens + fan (hover a card, click to open)</span>
        <div style={{ maxWidth: 640 }}>
          <UserBlock b={ASKED as never} />
        </div>
        <div style={{ maxWidth: 640 }}>
          <UserBlock
            b={{ kind: 'user', id: 901, text: '只有一句话 + 一张图（data-n=1 → 128×88）', ts: Date.now(), contents: [{ type: 'image', content: SHOTS[1] }] } as never}
          />
        </div>
      </div>

      <div style={row}>
        <span style={lab}>compact · running / done / failed / aborted</span>
        {COMPACTS.map((c) => (
          <div key={c.name} style={{ maxWidth: 640 }}>
            <Compact b={c.b} />
          </div>
        ))}
      </div>

      <div style={row}>
        <span style={lab}>todo · one sheet, two writes (delta rail + updated 2×)</span>
        <div style={{ maxWidth: 640 }}>
          <TodoBlock
            writes={[
              { items: [
                { id: 't1', title: '复现 TestSessionRestore 偶发失败：日志指向 fixture 写死了 HOME', done: true },
                { id: 't2', title: 'grep os.UserHomeDir() 在 *_test.go 里的调用点', done: true },
                { id: 't3', title: '把 t.TempDir() 注入 session.Restore 的 fixture', done: false },
                { id: 't4', title: '跑 go test ./session -run TestSessionRestore -count=5', done: false },
                { id: 't5', title: '决定 mock.ts 里那份硬编码路径留不留', done: false, blockedBy: ['t3'] },
                { id: 't6', title: '更新 README「测试与沙箱」段', done: false },
              ] },
              { items: [
                { id: 't1', title: '复现 TestSessionRestore 偶发失败：日志指向 fixture 写死了 HOME', done: true },
                { id: 't2', title: 'grep os.UserHomeDir() 在 *_test.go 里的调用点', done: true },
                { id: 't3', title: '把 t.TempDir() 注入 session.Restore 的 fixture', done: true },
                { id: 't4', title: '跑 go test ./session -run TestSessionRestore -count=5', done: false },
                { id: 't5', title: '决定 mock.ts 里那份硬编码路径留不留', done: false, blockedBy: ['t4'] },
                { id: 't7', title: '补一条连跑 5 次不挂的回归测试', done: false },
                { id: 't6', title: '更新 README「测试与沙箱」段', done: false },
              ] },
            ]}
          />
        </div>
      </div>

      <div style={row}>
        <span style={lab}>async note · running / finished / failed</span>
        <div style={{ maxWidth: 640, display: 'grid' }}>
          <AsyncNote taskId="task-3f21" status="running" liveLabel="go test ./session -count=5" />
          <AsyncNote
            taskId="task-3f21"
            status="completed"
            result={'PASS\nok  \tgithub.com/seven7628/hai-harness/session\t2.941s\n\n5/5 runs green'}
          />
          <AsyncNote taskId="task-9a04" status="failed" error="exit status 1: fixture wrote HOME outside the sandbox" />
        </div>
      </div>

      <div style={row}>
        <span style={lab}>lane · running / done (a row with a clock)</span>
        <div style={{ maxWidth: 640, display: 'grid', gap: 4 }}>
          <AgentTaskCard
            b={{
              kind: 'agent', id: 71, runId: 'r-scan', label: 'scan callers of Restore', status: 'running',
              spawnedAt: Date.now() - 42000, usage: { input: 18400, output: 2100, cacheRead: 16200, cacheWrite: 0, cacheWrite1h: 0, reasoning: 900 },
              items: [], durMs: undefined,
            }}
          />
          <AgentTaskCard
            b={{
              kind: 'agent', id: 72, runId: 'r-bench', label: 'benchmark the cache path', status: 'completed',
              spawnedAt: Date.now() - 300000, durMs: 184000, thinkMs: 12400, deliveredToMain: true,
              usage: { input: 52000, output: 6100, cacheRead: 48000, cacheWrite: 0, cacheWrite1h: 0, reasoning: 2100 },
              items: [],
            }}
          />
        </div>
      </div>

      <div style={row}>
        <span style={lab}>artifacts · hero + 5 others (hover the rows)</span>
        <div style={{ maxWidth: 640 }}>
          <ArtifactCard
            items={[
              { name: 'view_reducer.go', path: 'desktop/bridge/view_reducer.go', kind: 'modified', added: 38, removed: 6, size: 118420, lines: 3298, sha256: 'c02e5b9d' },
              { name: 'artifacts.js', path: 'design/agent-runtime/v2/parts/artifacts.js', kind: 'created', added: 214, removed: 0, size: 8412, lines: 214, sha256: '9f3c1a77' },
              { name: 'artifacts.css', path: 'design/agent-runtime/v2/parts/artifacts.css', kind: 'created', added: 186, removed: 0, size: 6104, lines: 186, sha256: '4b81de0c' },
              { name: 'README.md', path: 'README.md', kind: 'modified', added: 12, removed: 3, size: 4210, lines: 96 },
              { name: 'shot.png', path: 'design/agent-runtime/shots/shot.png', kind: 'created', added: 0, removed: 0, size: 384120 },
              { name: 'bench.csv', path: 'benchmark/out/bench.csv', kind: 'created', added: 40, removed: 0, size: 2210, lines: 40 },
            ]}
          />
        </div>
      </div>

      <div style={row}>
        <span style={lab}>agent marks · 10 kinds × 3 states</span>
        {AGENT_KINDS.map((k) => (
          <span key={k.id} style={{ ...box, minWidth: 150 }}>
            <AgentMark kind={k.id} state="run" />
            <AgentMark kind={k.id} state="stop" />
            <AgentMark kind={k.id} state="done" />
            <span style={{ font: '400 10px/1 var(--font-mono)', color: 'var(--ink-3)' }}>{k.name}</span>
          </span>
        ))}
      </div>

      <div style={row}>
        <span style={lab}>work fold · concise (folded) / detailed (open)</span>
        <WorkFold stats={stats} running={false} open={false} onToggle={() => {}} />
        <WorkFold stats={stats} running={false} open={true} onToggle={() => {}} />
        <WorkFold stats={stats} running={true} open={false} onToggle={() => {}} />
        <span style={{ font: '400 10px/1.4 var(--font-mono)', color: 'var(--ink-3)' }}>
          stats: {JSON.stringify(stats)}
        </span>
      </div>

      <div style={row}>
        <span style={lab}>ledger · rest（4 facts + ended）/ hover(tap)（avg TTFT + LLM + tok/s）· tokens 悬停=每次调用</span>
        <Ledger calls={10} tokens={4746407} cacheRead={4731008} input={4736569}
          wallMs={249000} ttftMs={3306} ttftN={10} llmMs={118400} genMs={92_100} outputTokens={9838} endedAt={Date.now()}
          perCall={[
            { input: 471_000, output: 120, durMs: 6_200, ttftMs: 1_100 },
            { input: 472_100, output: 640, durMs: 9_800, ttftMs: 2_050 },
            { input: 473_400, output: 90, durMs: 4_100, ttftMs: 980 },
          ]} />
        <Ledger calls={1} tokens={833719} cacheRead={827136} input={830616} wallMs={31000} ttftMs={1204} ttftN={1} />
        <span style={{ font: '400 10px/1.4 var(--font-mono)', color: 'var(--ink-3)' }}>
          没有 TTFT / LLM / tok/s → 不渲染展开（宁缺勿造）；第二次调用是单次调用，标签就是 TTFT
        </span>
      </div>

      <div style={row}>
        <span style={lab}>thinking · live / settled (face + duration)</span>
        <Thinking text="先确认这条链路上有没有别的读取点：grep os.UserHomeDir 在会话恢复里只出现两次，其中一次在测试夹具。" live={false} thinkMs={4820} />
      </div>

      <div style={row}>
        <span style={lab}>orbit · 26 (start) / 16 (tool row)</span>
        <span style={box}><Orbit size={26} /><Orbit size={16} /></span>
      </div>
    </div>
  )
}
