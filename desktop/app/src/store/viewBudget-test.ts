// viewBudget-test.ts —— 视图内存预算的单测（node:test，无 DOM、无 store 运行时）—— P1（2026-11-12）。
//
// 为什么钉这些：渲染进程 footprint 实测 2.08 GB（峰值 3.13 GB），而 V8 的堆上限
// 是**崩溃线**（到顶 → last resort GC → OOM 停止执行 ⇒ Electron 里 Aw, Snap）。
// 预算机制写错的几种表现**全是静默的**：
//   ① 降级时没置 hydrated=false → 切回会话渲染一个空壳 ⇒ 用户看到「历史凭空消失」；
//   ② 降级把 C 类（待审批的 diff / 用户没发出去的输入）一起丢了 ⇒ 丢用户数据；
//   ③ 淘汰了运行中的会话 ⇒ 它的实时 UI 直接坏掉；
//   ④ 裁块尾时游标没跟着走 ⇒ 「加载更早」再也取不回被裁掉的那段。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  FRAME_FAR_SCREENS,
  FRAME_NEAR_SCREENS,
  FRAME_OVERHEAD_BYTES,
  LIVE_FRAME_CAP,
  frameBudgetLine,
  frameBudgetStats,
  frameDistance,
  frameEstimateBytes,
  planFrameBudget,
  registerLiveFrame,
  resetFrameBudgetForTests,
  VIEW_BUDGET_BYTES,
  VIEW_BUDGET_PRESSURE_BYTES,
  VIEW_KEEP_AGENT_CARDS,
  VIEW_KEEP_BLOCKS,
  currentBudgetBytes,
  degradeView,
  degradedBytes,
  memPressureActive,
  planBudget,
  roughSize,
  setMemPressure,
  viewBytes,
  viewHasPendingInteraction,
} from './viewBudget'
import type { MsgBlock, SessionView } from './useAppStore'

// —— 夹具 ——

const textBlock = (id: number, text: string): MsgBlock =>
  ({ kind: 'assistant', id, text, streaming: false, thinking: '' })
const agentCard = (id: number, label: string): MsgBlock =>
  ({ kind: 'agent', id, runId: `r${id}`, label, status: 'done', spawnedAt: 0, usage: {}, items: [] } as never)

const view = (blocks: MsgBlock[], extra: Partial<SessionView> = {}): SessionView =>
  ({
    blocks,
    agentDetached: [],
    approvals: [],
    runNodes: [],
    diffs: [],
    todos: [],
    usage: {},
    git: {},
    gitFiles: [],
    gitHistory: [],
    turns: [],
    traceEvents: [],
    streaming: false,
    runEnded: false,
    aborted: false,
    reqBlock: {},
    toolStartTs: {},
    runningAgentCount: 0,
    thinkStartTs: {},
    questions: [],
    pendingQueue: [],
    rightExpanded: false,
    rightLayout: { ratio: 0.32 },
    compressing: false,
    gitLoading: false,
    hydrated: true,
    ...extra,
  }) as unknown as SessionView

// —— 一、roughSize ——

test('roughSize：字符串按 UTF-16 算（2 字节/字符）', () => {
  assert.equal(roughSize('abcd'), 8)
  assert.equal(roughSize(''), 0)
  assert.equal(roughSize(null), 0)
  assert.equal(roughSize(undefined), 0)
  assert.equal(roughSize(42), 8)
})

test('roughSize：嵌套对象按属性累加；深度封顶不爆栈', () => {
  const a = roughSize({ x: 'ab', y: { z: 'c' } })
  const b = roughSize({ x: 'ab', y: { z: 'd' } })
  assert.equal(a, b) // 同量级
  assert.ok(a > 0)
  // 深度封顶：极深嵌套返回有限值而不是栈溢出。
  let deep: unknown = 'x'
  for (let i = 0; i < 50; i++) deep = { d: deep }
  assert.ok(Number.isFinite(roughSize(deep)))
})

// —— 二、viewBytes ——

test('viewBytes：块与窗口外卡片都计入', () => {
  const v = view([textBlock(1, 'x'.repeat(1000))], { agentDetached: [agentCard(2, 'a')] })
  const one = view([textBlock(1, 'x'.repeat(1000))])
  assert.ok(viewBytes(v) > viewBytes(one))
})

// —— 三、degradeView：分级降级 ———

test('degradeView：blocks 裁到尾部，游标跟着新的最早块走', () => {
  const blocks = Array.from({ length: VIEW_KEEP_BLOCKS + 50 }, (_, i) => textBlock(i + 1, `b${i}`))
  const v = view(blocks, { blocksCursor: 1, blocksHasMore: true })
  const d = degradeView(v)
  assert.equal(d.blocks.length, VIEW_KEEP_BLOCKS)
  // 保留的是**尾部**（最近的内容），不是头部。
  assert.equal(d.blocks[0].id, 51)
  assert.equal(d.blocks[d.blocks.length - 1].id, VIEW_KEEP_BLOCKS + 50)
  // 游标 = 新的最早块 id ⇒ 「加载更早」仍能取回被裁掉的那段。
  assert.equal(d.blocksCursor, 51)
  assert.equal(d.blocksHasMore, true)
  // 关键：不置 hydrated=false 的话，切回去会渲染一个空壳（历史凭空消失）。
  assert.equal(d.hydrated, false)
})

test('degradeView：A 类清空 / C 类保留', () => {
  const v = view([textBlock(1, 'x')], {
    traceEvents: [{ event_type: 'x' } as never],
    diffs: [{ path: 'a' } as never],
    turns: [{ n: 1 } as never],
    gitFiles: [{ path: 'b' } as never],
    gitHistory: [{ sha: 'c' } as never],
    // C 类：用户正在交互的东西
    approvals: [{ id: 'ap' } as never],
    questions: [{ id: 'q' } as never],
    pendingQueue: [{ id: 'pq' } as never],
    release: { id: 'rel' } as never,
    todos: [{ id: 'td' } as never],
    usage: { input: 10 } as never,
    costUsd: 0.5,
  })
  const d = degradeView(v)
  // A 类：可重取 → 丢掉
  assert.equal(d.traceEvents.length, 0)
  assert.equal(d.diffs.length, 0)
  assert.equal(d.gitFiles.length, 0)
  assert.equal(d.gitHistory.length, 0)
  // turns 保留（裁到尾部）：状态栏的「回合 = N」要读它，且它很小。
  assert.equal(d.turns.length, 1)
  // C 类：一个都不能丢
  assert.equal(d.approvals.length, 1)
  assert.equal(d.questions.length, 1)
  assert.equal(d.pendingQueue.length, 1)
  assert.ok(d.release)
  assert.equal(d.todos.length, 1)
  assert.equal(d.costUsd, 0.5)
})

test('degradeView：窗口外卡片裁到尾部（渲染进程内存的大头）', () => {
  const cards = Array.from({ length: VIEW_KEEP_AGENT_CARDS + 30 }, (_, i) => agentCard(i + 1, `c${i}`))
  const d = degradeView(view([], { agentDetached: cards }))
  assert.equal(d.agentDetached?.length, VIEW_KEEP_AGENT_CARDS)
  assert.equal(d.agentDetached?.[d.agentDetached.length - 1].id, VIEW_KEEP_AGENT_CARDS + 30)
})

test('degradeView：降级后确实更省', () => {
  const v = view(Array.from({ length: 1000 }, (_, i) => textBlock(i + 1, 'x'.repeat(500))))
  assert.ok(degradedBytes(v) < viewBytes(v))
})

// —— 四、C 类保护 ——

test('viewHasPendingInteraction：四类待办交互都算「不可丢」', () => {
  assert.equal(viewHasPendingInteraction(view([])), false)
  assert.equal(viewHasPendingInteraction(view([], { approvals: [{ id: 'a' } as never] })), true)
  assert.equal(viewHasPendingInteraction(view([], { questions: [{ id: 'q' } as never] })), true)
  assert.equal(viewHasPendingInteraction(view([], { pendingQueue: [{ id: 'p' } as never] })), true)
  assert.equal(viewHasPendingInteraction(view([], { release: { id: 'r' } as never })), true)
})

// —— 五、planBudget：分级处置 ——

test('planBudget：没超预算 → 什么都不做', () => {
  const views = { a: view([textBlock(1, 'x')]) }
  const plan = planBudget({ views, order: ['a'], budget: VIEW_BUDGET_BYTES })
  assert.deepEqual(plan.degrade, [])
  assert.deepEqual(plan.evict, [])
})

test('planBudget：超预算 → 先降级 LRU 最久没看的', () => {
  const big = view(Array.from({ length: 500 }, (_, i) => textBlock(i + 1, 'x'.repeat(2000))))
  const views = { a: big, b: big }
  const plan = planBudget({ views, order: ['a', 'b'], budget: 1 })
  assert.ok(plan.degrade.length > 0)
  // LRU 顺序：order 里靠前 = 最久没看 → 先降级它。
  assert.equal(plan.degrade[0], 'a')
})

test('planBudget：运行中的会话不可淘汰（protect 回调）', () => {
  const big = view(Array.from({ length: 500 }, (_, i) => textBlock(i + 1, 'x'.repeat(4000))))
  const views = { busy: big, idle: big }
  const plan = planBudget({
    views,
    order: ['busy', 'idle'],
    budget: 1,
    protect: (sid) => sid === 'busy',
  })
  assert.ok(!plan.evict.includes('busy'))
})

test('planBudget：有待办交互的会话既不降级也不淘汰', () => {
  const big = view(Array.from({ length: 500 }, (_, i) => textBlock(i + 1, 'x'.repeat(4000))))
  const views = {
    pending: view(Array.from({ length: 500 }, (_, i) => textBlock(i + 1, 'x'.repeat(4000))), {
      approvals: [{ id: 'ap' } as never],
    }),
    other: big,
  }
  const plan = planBudget({ views, order: ['pending', 'other'], budget: 1 })
  assert.ok(!plan.degrade.includes('pending'))
  assert.ok(!plan.evict.includes('pending'))
})

test('planBudget：active 受保护（不被淘汰）', () => {
  const big = view(Array.from({ length: 500 }, (_, i) => textBlock(i + 1, 'x'.repeat(4000))))
  const views = { act: big, other: big }
  const plan = planBudget({ views, order: ['act', 'other'], active: 'act', budget: 1 })
  assert.ok(!plan.evict.includes('act'))
})

// —— 六、内存压力信号 ——

test('memPressureActive：swap 用掉一半以上**且**物理内存空闲不足 15% 才算颠簸', () => {
  // swap 只用了 40% → 不算颠簸（哪怕物理内存也不多）。
  setMemPressure({ free: 100, total: 1000, swapFree: 600, swapTotal: 1000, at: 0 })
  assert.equal(memPressureActive(), false)
  // swap 用了 90% + 物理内存只剩 10% → 颠簸。
  setMemPressure({ free: 100, total: 1000, swapFree: 100, swapTotal: 1000, at: 0 })
  assert.equal(memPressureActive(), true)
  // swap 满但物理内存还够 → 不算颠簸（这时降级属于过度反应）。
  setMemPressure({ free: 800, total: 1000, swapFree: 100, swapTotal: 1000, at: 0 })
  assert.equal(memPressureActive(), false)
})

test('currentBudgetBytes：颠簸时预算收紧', () => {
  setMemPressure({ free: 800, total: 1000, swapFree: 600, swapTotal: 1000, at: 0 })
  assert.equal(currentBudgetBytes(), VIEW_BUDGET_BYTES)
  setMemPressure({ free: 100, total: 1000, swapFree: 100, swapTotal: 1000, at: 0 })
  assert.equal(currentBudgetBytes(), VIEW_BUDGET_PRESSURE_BYTES)
})
// ————————————————————————————————————————————————————————————————————————————
// 七、live iframe 预算（R2/R3，2026-12 · 20-perf §3）
//
// 为什么钉这些：```html 围栏的实时预览是**真浏览上下文**（opaque origin ⇒ OOPIF，
// 独立渲染进程），roughSize 一个字都量不到它。写错的每一种表现都是静默的：
//   ① 上限把**屏内**也卸了 → 用户眼前的 widget 变成一块占位（比多占几 MB 难解释得多）；
//   ② 卸了却没留住高度 → 版面塌陷、scrollTop 跳，读者「滚着滚着位置就变了」；
//   ③ 用「总挂载数」当硬上限 → 屏内 8 个块时永远有 2 个是占位，等于内容缺失；
//   ④ 不可量的（在别的 tab 里）被当成「屏内」→ 永远不卸，白留一份内存。
// ————————————————————————————————————————————————————————————————————————————

/** 造一批 400px 一块的槽位（真机姿势：一屏看到 2 个多，1 屏内 5 个）。 */
const slotsEvery = (n: number, step = 400, screen = 900) =>
  Array.from({ length: n }, (_, i) => {
    const top = i * step
    const bottom = top + step - 10
    return {
      id: `f${i}`,
      live: true,
      measurable: true,
      distance: frameDistance({ top, bottom }, 0, screen),
      hovered: false,
      focused: false,
    }
  })

test('frameDistance：视口内 = 0；上/下越界各报最近边的距离', () => {
  assert.equal(frameDistance({ top: -50, bottom: 100 }, 0, 900), 0)
  assert.equal(frameDistance({ top: 100, bottom: 800 }, 0, 900), 0)
  assert.equal(frameDistance({ top: 1000, bottom: 1300 }, 0, 900), 100) // 在下面 100px
  assert.equal(frameDistance({ top: -300, bottom: -50 }, 0, 900), 50) // 在上面 50px
})

test('frameEstimateBytes：口径 = srcdoc×2 + 固定开销（与 roughSize 的 2 字节/字符一致）', () => {
  assert.equal(frameEstimateBytes(0), FRAME_OVERHEAD_BYTES)
  assert.equal(frameEstimateBytes(1000), FRAME_OVERHEAD_BYTES + 2000)
  assert.equal(frameEstimateBytes(-5), FRAME_OVERHEAD_BYTES) // 脏值不产生负字节
})

test('planFrameBudget：10 块里只留上限数，且**只卸离屏的**（最远的先卸）', () => {
  const screen = 900
  const slots = slotsEvery(10, 400, screen)
  const plan = planFrameBudget(slots, { screenPx: screen })
  assert.equal(slots.length - plan.suspend.length, LIVE_FRAME_CAP,
    `挂载数收敛到上限（卸了 ${plan.suspend.join(',')}）`)
  for (const id of plan.suspend) {
    const s = slots.find((x) => x.id === id)!
    assert.ok(s.distance > FRAME_NEAR_SCREENS * screen,
      `${id} 离屏 ${s.distance}px > ${FRAME_NEAR_SCREENS} 屏才允许卸（与 resume 门槛互补，防拉锯）`)
  }
  // 最远的先卸：最后一块（f9）必须在内，且顺序按距离降序。
  assert.ok(plan.suspend.includes('f9'), '最远的那块被卸')
  const dists = plan.suspend.map((id) => slots.find((s) => s.id === id)!.distance)
  assert.deepEqual(dists, [...dists].sort((a, b) => b - a), '按距离从远到近卸')
  // 屏内（与视口相交）的一个都不许卸。
  for (const s of slots) {
    if (s.distance === 0) assert.ok(!plan.suspend.includes(s.id), `${s.id} 在视口内，不得卸载`)
  }
  // 离屏 > 2 屏的一定卸（与上限无关）。
  for (const s of slots) {
    if (s.distance > FRAME_FAR_SCREENS * screen) assert.ok(plan.suspend.includes(s.id), `${s.id} 离屏 > 2 屏，必须卸`)
  }
})

test('planFrameBudget：离屏 > 2 屏无条件卸 —— 没超上限也要卸', () => {
  const screen = 900
  // 只有 1 块，但它远在 3 屏之外：上限完全没超，仍然要卸（长会话的主闸）。
  const slots = [{ id: 'only', live: true, measurable: true, distance: 3 * screen, hovered: false, focused: false }]
  assert.deepEqual(planFrameBudget(slots, { screenPx: screen }).suspend, ['only'])
  // 同一块回到 1.5 屏（没超 2 屏、也没超上限）→ 保持现状，不卸也不动。
  const mid = [{ ...slots[0], distance: 1.5 * screen }]
  assert.deepEqual(planFrameBudget(mid, { screenPx: screen }).suspend, [])
})

test('planFrameBudget：屏内永不被卸载 —— 屏内数 > 上限时**宁可不卸**', () => {
  const screen = 900
  // 8 块全在视口里（distance=0）→ 8 > 6，但没有「离屏候选」。
  const slots = Array.from({ length: 8 }, (_, i) => ({
    id: `v${i}`, live: true, measurable: true, distance: 0, hovered: false, focused: false,
  }))
  const plan = planFrameBudget(slots, { screenPx: screen })
  assert.deepEqual(plan.suspend, [], '屏内一个都不卸（哪怕超过上限）')
  assert.deepEqual(plan.resume, [])
})

test('planFrameBudget：hover 按住的块，即使离屏最远也不卸', () => {
  const screen = 900
  const slots = slotsEvery(10, 400, screen)
  slots.find((s) => s.id === 'f9')!.hovered = true
  const plan = planFrameBudget(slots, { screenPx: screen })
  assert.ok(!plan.suspend.includes('f9'), '指针停在上面的块不卸载（哪怕它最远）')
  assert.ok(plan.suspend.length >= 2, '于是更近的离屏块顶上来（总量仍然收敛）')
})

test('planFrameBudget：焦点留在远处的块不算「正在用」（点过一次就永久不卸 = 上限作废）', () => {
  const screen = 900
  const slots = slotsEvery(10, 400, screen)
  slots.find((s) => s.id === 'f9')!.focused = true // 焦点还在 3 屏外那块里，但人已经走开
  const plan = planFrameBudget(slots, { screenPx: screen })
  assert.ok(plan.suspend.includes('f9'), '远处的焦点不保护（否则一整个会话都卸不掉）')
  // 近处仍受保护：同一块挪回 0.5 屏并保留焦点 → 不卸。
  const near = [{ ...slots[0], id: 'n', distance: 0.5 * screen, focused: true }]
  assert.deepEqual(planFrameBudget(near, { screenPx: screen }).suspend, [])
})

test('planFrameBudget：滚回来 → 1 屏内的重新挂载，且**不会同一帧里又被卸**', () => {
  const screen = 900
  // 10 块按 100px 铺，前 6 块 live（其余是占位）。
  const slots = Array.from({ length: 10 }, (_, i) => ({
    id: `f${i}`, live: i < 6, measurable: true, distance: i * 100, hovered: false, focused: false,
  }))
  const plan = planFrameBudget(slots, { screenPx: screen })
  assert.equal(plan.resume.length, 4, `1 屏内的 4 个占位重新挂载（实际 ${plan.resume.join(',')}）`)
  for (const id of plan.resume) {
    const s = slots.find((x) => x.id === id)!
    assert.ok(s.distance <= FRAME_NEAR_SCREENS * screen, `${id} 只有在 1 屏内才 resume`)
  }
  assert.deepEqual(plan.suspend, [], '刚 resume 的块不得在同一帧里被上限反手卸掉（拉锯）')
})

test('planFrameBudget：量不出屏高（隐藏窗口）时不做任何决策', () => {
  const slots = slotsEvery(10, 400, 900)
  assert.deepEqual(planFrameBudget(slots, { screenPx: 0 }), { resume: [], suspend: [] })
  assert.deepEqual(planFrameBudget(slots, { screenPx: Number.NaN }), { resume: [], suspend: [] })
})

test('planFrameBudget：不可量的（display:none 的 tab）不冒充屏内 —— 不 resume、照卸', () => {
  const screen = 900
  const slots = slotsEvery(8, 400, screen).map((s) => ({ ...s, measurable: false, distance: 0 }))
  const plan = planFrameBudget(slots, { screenPx: screen })
  assert.deepEqual(plan.resume, [], '不可量的不主动 resume（等它可见时 IO 再叫）')
  assert.equal(plan.suspend.length, slots.length, '看不见的都不该占着浏览上下文')
})

test('计量：[budget] 那行拿到 frames live/注册数 + 估算 MB（R3）', () => {
  resetFrameBudgetForTests()
  const host = (id: string, live: boolean, docChars: number) => {
    const h = {
      id,
      rect: () => null,
      hovered: () => false,
      focused: () => false,
      live: () => live,
      height: () => 240,
      docChars: () => docChars,
      suspend: () => {},
      resume: () => {},
    }
    return h
  }
  const offA = registerLiveFrame(host('a', true, 1000))
  registerLiveFrame(host('b', true, 0))
  registerLiveFrame(host('c', false, 5000)) // 占位态：不计 live、不计字节
  const st = frameBudgetStats()
  assert.equal(st.live, 2, 'live 只数挂着 iframe 的')
  assert.equal(st.mounted, 3, '注册数含占位态（它们仍然属于本会话）')
  assert.equal(st.bytes, FRAME_OVERHEAD_BYTES * 2 + 2000)
  assert.match(frameBudgetLine(), /^frames 2\/3 ≈\d+\.\dMB$/, frameBudgetLine())
  offA()
  assert.equal(frameBudgetStats().mounted, 2, '注销后不再计入')
  resetFrameBudgetForTests()
})
