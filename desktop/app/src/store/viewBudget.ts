import type { MsgBlock, SessionView } from './useAppStore'

// 视图内存预算（2026-11-12，P1）。
//
// ## 为什么
//
// 渲染进程的 footprint 实测 **2.08 GB（峰值 3.13 GB）**，而 V8 的堆上限是
// **崩溃线**不是降级线（v8.dev/blog/heap-size-limit：到顶后 V8 做 "a series of
// last resort garbage collections"，再不行就 "stops execution and reports an
// out-of-memory failure" ⇒ Electron 里就是 Aw, Snap）。
// 我们**没有**设 `--max-old-space-size` ⇒ 用的是 Chromium 推算的默认值。
//
// ⇒ 渲染进程的内存必须**我们自己管**，不能让 V8 兜底。
//
// ## 抄谁
//
// **Redis 的 eviction 模型**（redis.io/docs/latest/develop/reference/eviction/）：
//
//   · `maxmemory` = **字节**预算（不是个数）
//   · 淘汰发生在**写入时**（Redis: "Whenever a client runs a new command that
//     adds more data to the cache, Redis checks the memory usage… until the
//     total memory used is back below the limit"）
//   · **分级**：`volatile-lru` 只丢带 TTL 的，`allkeys-lru` 丢任何
//   · `noeviction` = **拒绝写入**，而不是丢已有数据
//
// **Chromium 的 tab discarding**（chromiumos-design-docs）：
// 内存压力下丢弃标签页的**可重取状态**，保留用户正在交互的东西，回来时 reload。
//
// ## 三类数据
//
//   · **A 可重取**：blocks / trace / diffs / turns / git —— bridge 能再给
//   · **B 可重放**：正在流式输出的正文 —— 服务端事件流能重放
//   · **C 不可丢**：未发送的输入草稿、**审批中的 diff**、模型在等回答的问题
//
// ⇒ 超预算时**只动 A 类**；C 类永不丢（Redis 的 `noeviction` 语义：
// 宁可拒绝新的缓存写入，也不丢用户数据）。

// —— 预算常量 ——

/** 常态预算（字节）。对齐 Redis `maxmemory` 的角色：固定值，不跟机器内存挂钩
 *  （应用在 16 GB 和 64 GB 机器上手感应该一样）。 */
export const VIEW_BUDGET_BYTES = 256 * 1024 * 1024

/** 机器在换页颠簸时的收紧预算：降到一半，逼出更多空间。 */
export const VIEW_BUDGET_PRESSURE_BYTES = 128 * 1024 * 1024

/** **V8 堆**的独立预算（字节）。
 *
 * ## 为什么数据预算不够（2026-11-13 实测事故）
 *
 * 数据预算量的是「**我们的数据**」（blocks / cards / turns，roughSize 估算）。
 * 但渲染进程的真实占用里有一大块**不是我们的数据**：React 的 fiber 树、DOM、
 * props、闭包 —— 这些**没有**被 roughSize 统计。
 *
 * 实测（2026-11-13 一次真实卡死）：
 *
 *   我们的数据估算  30 MB
 *   V8 活堆        554 MB     ← 18 倍
 *   V8 已提交堆   3.7 GB      ← 124 倍
 *   其中被换出到 swap 3.5 GB
 *
 * ⇒ 数据预算**永远看不到**这 554 MB ⇒ `降级 0 淘汰 0` ⇒ 一路涨到 3.7 GB
 * ⇒ 机器 16 GB 内存被换页颠簸 ⇒ **major GC 退化成全量磁盘读**（每轮 ~48 秒，
 * 因为堆大部分在 swap 里）⇒ 渲染进程主线程卡死 ⇒ **整个应用点不动**。
 *
 * ⇒ 所以 V8 堆必须是**独立的一根轴**：它才是「渲染进程还能不能活」的真实指标。
 * 堆超线 ⇒ 降级视图（丢可重取的历史）⇒ 丢掉 React 树 ⇒ 堆缩回去。
 *
 * 定 400 MB 的依据：正常态实测 51–120 MB（3 个会话 / 1016 张卡），
 * 离 400 MB 还有 3 倍余量；离事故时的 554 MB 只差一步 —— 400 能在撞上
 * 颠簸**之前**就开始收。
 */
export const V8_HEAP_BUDGET_BYTES = 400 * 1024 * 1024

/**
 * V8 **已提交**堆的预算（`totalJSHeapSize`）。
 *
 * ## 为什么要有第二根轴（2026-11-17）
 *
 * `V8_HEAP_BUDGET_BYTES` 看的是**活对象**（usedJSHeapSize）—— 「有多少东西还被引用着」。
 * 但真正把机器拖进换页颠簸的是**已提交**（totalJSHeapSize）：V8 会为「分配速率高」
 * 把堆**撑大**而不立刻回收，于是已提交 ≫ 活对象。
 *
 * 实测（渲染进程 PID 42010，dev 模式 27 小时）：
 *   活对象 187 MB ｜ 已提交 634 MB（3.4 倍）｜ footprint 1283 MB
 * 而 2026-11-13 那次事故是 活堆 554 MB / 已提交 3.7 GB（6.7 倍）。
 *
 * ## 两根轴各管什么（别混）
 *
 *   · **活对象**超预算 ⇒ 我们的数据/React 树真的大 ⇒ **降级视图**（丢可重取的历史）。
 *   · **已提交**超预算而活对象不高 ⇒ 多出来的是 **V8 没回收的垃圾** ⇒ 降级视图
 *     **对它无效**（实测：堆 623 MB 时降级一个视图，堆一点没降 623→625）⇒ 该做的是
 *     **强制 GC**，不是拿用户历史去换。
 *
 * 定 512 MB 的依据：V8 的硬上限是 `--max-old-space-size=768`（见 electron/main.ts），
 * 已提交堆涨到 512 就该先把垃圾回收掉，别等撞到 768 那条**崩溃线**
 * （v8.dev/blog/heap-size-limit：到顶是 OOM 停止执行 ⇒ Electron 里就是 Aw, Snap）。
 */
export const V8_HEAP_COMMITTED_BUDGET_BYTES = 512 * 1024 * 1024

/** 读 V8 当前**活对象**字节数（0 = 读不到，Chromium 未开 precise-memory-info 时）。 */
export function v8HeapBytes(): number {
  const mem = (performance as unknown as { memory?: { usedJSHeapSize?: number } }).memory
  const n = mem?.usedJSHeapSize
  return typeof n === 'number' && n > 0 ? n : 0
}

/** 读 V8 当前**已提交**堆字节数（totalJSHeapSize）—— 进程真正付出的那部分。
 *
 *  与 `v8HeapBytes()` 的差值 = V8 已向系统要到手、但还没回收的页 ⇒
 *  换页颠簸的直接来源（这些页被换出后，major GC 要从磁盘读回来）。
 *
 *  读不到时返回 0（= 不超预算 = 不触发泄压），**不能**拿活堆顶替 ——
 *  两者差好几倍，顶替会让泄压阀对着错误的量纲开火。
 */
export function v8HeapCommittedBytes(): number {
  const mem = (performance as unknown as { memory?: { totalJSHeapSize?: number } }).memory
  const n = mem?.totalJSHeapSize
  return typeof n === 'number' && n > 0 ? n : 0
}

/** 已提交堆是否超预算。
 *
 *  读不到 committed（=0）时返回 false —— 「量不到」不等于「超」，
 *  更不能拿活堆顶替（两者差 3~7 倍，顶替会让泄压阀对着错误的量纲开火）。
 */
export function committedOver(committed: number): boolean {
  return committed > 0 && committed > V8_HEAP_COMMITTED_BUDGET_BYTES
}

/** 强制一次完整 GC。返回 false = 拿不到。
 *
 *  依赖主进程给渲染进程开 `--expose-gc`（见 electron/main.ts 的 js-flags）——
 *  这是**不重启应用**就能把几百 MB 垃圾当场回收的唯一手段。
 *
 *  为什么不走 `performance.measureUserAgentSpecificMemory()`：它也会先做一次完整 GC，
 *  但**要求跨源隔离**（COOP/COEP），而生产是 `loadFile(dist/index.html)`（file://）
 *  ⇒ 拿不到 ⇒ 那条泄压阀从来没开过（实测日志：「内存分解不可用」）。
 *
 *  代价：完整 GC 是**同步阻塞**的（大堆上几百毫秒）⇒ 只在「已提交堆超预算」
 *  且有冷却期时调，别当成日常操作。
 */
export function forceGc(): boolean {
  const g = (globalThis as unknown as { gc?: () => void }).gc
  if (typeof g !== 'function') return false
  try {
    g()
    return true
  } catch {
    return false
  }
}

/** **精确**计量（诊断用，无节点上限）。
 *
 * ## 为什么需要它
 *
 * `roughSize` 有 `MAX_NODES = 20000` 的**节点上限**：超过就提前返回 ⇒
 * **大视图被系统性低估**。实测（2026-11-13，探针 v2）：
 * 8000 块 + 800 张卡（50 item/卡）的视图，roughSize 说 **5.9MB**，真实堆代价
 * **28.6MB** ⇒ 低估 5 倍。
 *
 * ⇒ 这不只是「估得不准」：预算机制**据此判超不超**，估小了 ⇒ **永远不降级**
 * ⇒ 这正是「978MB 的 V8 堆，预算 256MB 却没触发降级」的机制性原因。
 *
 * 这个函数没有上限（但有环保护 + 硬节点上限兜底），只用于**归因**；
 * 生产路径仍用 roughSize（要快）。
 */
export function measureExact(v: unknown, hardCap = 5_000_000): { bytes: number; nodes: number; capped: boolean } {
  const seen = new WeakSet<object>()
  let bytes = 0
  let nodes = 0
  let capped = false
  const stack: Array<{ v: unknown; depth: number }> = [{ v, depth: 0 }]
  while (stack.length) {
    if (nodes >= hardCap) {
      capped = true
      break
    }
    const { v: cur, depth } = stack.pop() as { v: unknown; depth: number }
    if (cur === null || cur === undefined) continue
    const t = typeof cur
    if (t === 'string') {
      bytes += (cur as string).length * 2
      nodes++
      continue
    }
    if (t === 'number') {
      bytes += 8
      nodes++
      continue
    }
    if (t === 'boolean') {
      bytes += 4
      nodes++
      continue
    }
    if (t !== 'object') continue
    const o = cur as Record<string, unknown>
    if (seen.has(o)) continue
    seen.add(o)
    bytes += 48
    nodes++
    if (depth >= 32) continue
    if (Array.isArray(o)) {
      for (const x of o) stack.push({ v: x, depth: depth + 1 })
    } else {
      for (const k in o) {
        bytes += k.length * 2 + 16
        stack.push({ v: o[k], depth: depth + 1 })
      }
    }
  }
  return { bytes, nodes, capped }
}

/** DOM 侧的规模（诊断用）：节点数 + HTML 字面量长度。
 *
 * 为什么需要它：V8 堆里「不是我们数据」的那部分，主要是 React 树与 DOM。
 * 节点数能立刻回答「是不是卡片树没虚拟化撑爆了」。
 */
export function domStats(): { nodes: number; htmlBytes: number } {
  if (typeof document === 'undefined') return { nodes: 0, htmlBytes: 0 }
  // 初值不写 0：try 与 catch 两条路径都赋值，`= 0` 是死赋值（eslint no-useless-assignment）。
  let nodes: number
  try {
    nodes = document.getElementsByTagName('*').length
  } catch {
    nodes = 0
  }
  let htmlBytes: number
  try {
    htmlBytes = document.body?.innerHTML.length ?? 0
  } catch {
    htmlBytes = 0
  }
  return { nodes, htmlBytes }
}

/** 内存分解（诊断用）：`performance.measureUserAgentSpecificMemory()`。
 *
 * ## 为什么它值钱
 *
 * 这个 API **会先强制一次完整 GC**，然后给出「JS 堆 / DOM / 其他」的分解。
 * ⇒ 它同时是**诊断工具**和**泄压阀**：
 *
 *   · 诊断：GC 之后的 JS 堆才是**活对象**的真值（`usedJSHeapSize` 含垃圾）；
 *   · 泄压：调一次就等于让 V8 立刻回收掉几百 MB 垃圾。
 *
 * 限制：Chrome 要求**跨源隔离**（COOP/COEP）才允许调用，否则抛 SecurityError。
 * Electron 的 file:// / http://localhost 页面通常**没有**隔离 ⇒ 调用会失败。
 * 所以这里返回 null 表示「不可用」，不是错误。
 */
export async function measureMemoryBreakdown(): Promise<
  { totalBytes: number; jsHeapBytes: number; domBytes: number; types: string[] } | null
> {
  const p = performance as unknown as {
    measureUserAgentSpecificMemory?: () => Promise<{
      bytes: number
      breakdown: Array<{ bytes: number; attribution: string; types: Array<{ type: string; bytes: number }> }>
    }>
  }
  if (typeof p.measureUserAgentSpecificMemory !== 'function') return null
  try {
    const r = await p.measureUserAgentSpecificMemory()
    const types = new Map<string, number>()
    let jsHeapBytes = 0
    let domBytes = 0
    for (const b of r.breakdown ?? []) {
      for (const t of b.types ?? []) {
        types.set(t.type, (types.get(t.type) ?? 0) + t.bytes)
        if (t.type.includes('DOM') || t.type.includes('Canvas')) domBytes += t.bytes
        if (t.type.includes('V8') || t.type.includes('JS')) jsHeapBytes += t.bytes
      }
    }
    const top = [...types.entries()]
      .sort((a, b) => b[1] - a[1])
      .slice(0, 6)
      .map(([k, v]) => `${k}=${(v / 1048576).toFixed(1)}MB`)
    return { totalBytes: r.bytes, jsHeapBytes, domBytes, types: top }
  } catch {
    return null // 跨源隔离没开 ⇒ 不可用
  }
}

/** 降级后保留的**尾部**块数（保留最近的对话 + 正在流式输出的内容）。 */
export const VIEW_KEEP_BLOCKS = 200

/** 降级后保留的尾部「窗口外卡片」数（左栏树用的子智能体/后台任务卡）。
 *
 *  这些卡片是**渲染进程内存的大头**：bridge 的 `detachAgents` 对「有 task_id 的」
 *  只发骨架，但对「没有 task_id 的同步子智能体」**整份带上 items**
 *  （实测单卡 100–185KB，见 desktop/bridge/view_reducer.go 的 detachAgents 注释）
 *  ⇒ 一个 1600 张卡的会话，new_session 一次就能带回上百 MB。 */
export const VIEW_KEEP_AGENT_CARDS = 50

/** 降级后保留的尾部轮次数。 */
export const VIEW_KEEP_TURNS = 50

/** 预算检查的最小间隔（毫秒）。视图有 4 万块时，一次全量估价要几毫秒；
 *  每个事件都查太浪费（Redis 的检查是 O(1) 的，我们的不是）。 */
export const BUDGET_CHECK_INTERVAL_MS = 1000

// —— 成本估算 ——

/** 每块的估算字节缓存。
 *
 *  依赖一条不变量：**块对象不被原地修改**（更新一律走 `v.blocks.map(b => ({...b, ...}))`
 *  生成新对象）。核实过 useAppStore.ts 里没有 `.text +=` / `.result +=` 这类原地写。
 *  一旦这条被打破，缓存会读到旧值 —— 只影响降级时机，不影响正确性。 */
const blockSizeCache = new WeakMap<object, number>()

/** roughSize 的深度上限：再深的结构按固定值算（避免环与深树）。 */
const MAX_DEPTH = 8

/** roughSize 单次遍历的节点上限：超过就按**已测得的平均单节点字节**外推
 *  （防病态结构拖慢估算本身）。
 *
 * ## 为什么上限从 20000 提到 100000（2026-11-13）
 *
 * 上限本身是对的（防病态结构），但**截断时的算法是错的**：原实现对数组
 * 直接按 `64 字节/项` 收尾 ⇒ 一个 10 万项、每项 1 KB 的数组被算成 6.4 MB
 * （真值 100 MB）⇒ **低估 15 倍**。
 *
 * 而预算机制**恰恰靠这个数判断要不要降级** ⇒ 估小了 ⇒ 永远不降级 ⇒
 * 这就是「978MB 的 V8 堆，预算 256MB 却没触发降级」的机制性原因
 * （2026-11-12 当时的结论是「机制没生效」，其实是**尺子坏了**）。
 *
 * 改成「按已测平均外推」后，截断也保持数量级正确。
 */
const MAX_NODES = 100_000

/** 粗略估算一个值的字节数。
 *
 *  JS 字符串是 UTF-16 ⇒ 按 2 字节/字符算（base64 图片尤其吃亏：它们是字符串）。
 *  `String.length` 是 O(1) 的属性读 ⇒ 即使是 2 MB 的 base64，估算也只是一次读。
 */
export function roughSize(v: unknown, depth = 0, budget = { left: MAX_NODES, bytes: 0, nodes: 0 }): number {
  if (v === null || v === undefined) return 0
  const t = typeof v
  if (t === 'string') {
    const n = (v as string).length * 2
    budget.bytes += n
    budget.nodes++
    return n
  }
  if (t === 'number') {
    budget.bytes += 8
    budget.nodes++
    return 8
  }
  if (t === 'boolean') {
    budget.bytes += 4
    budget.nodes++
    return 4
  }
  if (t !== 'object') return 0
  if (depth >= MAX_DEPTH) return 64
  if (budget.left <= 0) return 64
  const o = v as Record<string, unknown>
  if (Array.isArray(o)) {
    let n = 32
    for (const x of o) {
      budget.left--
      n += 16 + roughSize(x, depth + 1, budget)
      if (budget.left <= 0) {
        // 截断：按**已测得的平均单节点字节**外推剩余项（不是固定 64 字节）。
        const avg = budget.nodes > 0 ? budget.bytes / budget.nodes : 64
        return n + avg * Math.max(0, o.length - 1)
      }
    }
    return n
  }
  let n = 48
  for (const k in o) {
    budget.left--
    n += k.length * 2 + 16 + roughSize(o[k], depth + 1, budget)
    if (budget.left <= 0) break
  }
  return n
}

/** 一个块的估算字节（带缓存）。 */
export function blockBytes(b: MsgBlock): number {
  let n = blockSizeCache.get(b)
  if (n === undefined) {
    n = roughSize(b)
    blockSizeCache.set(b, n)
  }
  return n
}

/** 一个视图的估算字节。 */
export function viewBytes(v: SessionView): number {
  let n = 0
  for (const b of v.blocks) n += blockBytes(b)
  for (const b of v.agentDetached ?? []) n += blockBytes(b)
  // 其余字段一起估：trace/diff/turn/git 各自有上限，量级可控。
  n += roughSize({
    traceEvents: v.traceEvents,
    traceList: v.traceList,
    traceDetail: v.traceDetail,
    traceFallback: v.traceFallback,
    diffs: v.diffs,
    turns: v.turns,
    gitFiles: v.gitFiles,
    gitHistory: v.gitHistory,
    todos: v.todos,
    approvals: v.approvals,
    questions: v.questions,
    pendingQueue: v.pendingQueue,
  })
  return n
}

/** 降级后这个视图还剩多少字节。 */
export function degradedBytes(v: SessionView): number {
  const blocks = v.blocks.length > VIEW_KEEP_BLOCKS ? v.blocks.slice(-VIEW_KEEP_BLOCKS) : v.blocks
  const cards = (v.agentDetached ?? []).slice(-VIEW_KEEP_AGENT_CARDS)
  let n = 0
  for (const b of blocks) n += blockBytes(b)
  for (const b of cards) n += blockBytes(b)
  n += roughSize({
    turns: v.turns.slice(-VIEW_KEEP_TURNS),
    todos: v.todos,
    approvals: v.approvals,
    questions: v.questions,
    pendingQueue: v.pendingQueue,
    runNodes: v.runNodes,
  })
  return n
}

// —— C 类保护 ——

/** 这个视图里有没有「用户正在交互、丢了就是丢数据」的东西。
 *
 *  · `approvals`   —— 审批中的 diff（用户正要决定）
 *  · `questions`   —— 模型在等用户回答（ask_user）
 *  · `release`     —— 沙箱放行确认
 *  · `pendingQueue`—— 用户输入的暂存队列（还没推送出去）
 *
 *  这些视图**既不降级也不淘汰**：降级会丢用户数据，淘汰会让正在等回答的会话
 *  永远等不到（agent 挂死）。
 */
export function viewHasPendingInteraction(v: SessionView): boolean {
  return (
    (v.approvals?.length ?? 0) > 0 ||
    (v.questions?.length ?? 0) > 0 ||
    !!v.release ||
    (v.pendingQueue?.length ?? 0) > 0
  )
}

// —— 降级 ——

/** 把一个视图降级成「轻量形态」：丢掉 A 类，保留 C 类与界面状态。
 *
 *  **降级不是清空**：blocks 裁到**尾部** VIEW_KEEP_BLOCKS 个
 *  —— 保留最近的对话，也保住正在流式输出的内容（B 类）。
 *
 *  **关键**：`hydrated` 置 false —— 切回这个会话时前端会重新向 bridge 要
 *  `new_session`（isHydrated 判据见 useAppStore.ts）。不置 false 的话，
 *  切回去会直接渲染一个空壳 ⇒ 用户看到「历史凭空消失」。
 */
export function degradeView(v: SessionView): SessionView {
  const trimmed = v.blocks.length > VIEW_KEEP_BLOCKS
  const blocks = trimmed ? v.blocks.slice(-VIEW_KEEP_BLOCKS) : v.blocks
  const cards = (v.agentDetached ?? []).slice(-VIEW_KEEP_AGENT_CARDS)
  return {
    ...v,
    blocks,
    agentDetached: cards,
    // 裁掉的是**更早**的块 ⇒ 游标跟着新的最早块走，「加载更早」仍能取回它们。
    blocksCursor: trimmed ? blocks[0]?.id : v.blocksCursor,
    blocksHasMore: trimmed ? true : v.blocksHasMore,
    blocksTotal: v.blocksTotal ?? v.blocks.length,
    blocksOlderLoading: false,
    blocksOlderError: undefined,
    // —— A 类：可重取 ——
    traceEvents: [],
    traceList: undefined,
    traceListTotal: undefined,
    traceHasMore: undefined,
    traceDetail: undefined,
    traceFallback: undefined,
    diffs: [],
    turns: v.turns.length > VIEW_KEEP_TURNS ? v.turns.slice(-VIEW_KEEP_TURNS) : v.turns,
    gitFiles: [],
    gitHistory: [],
    gitHasMore: undefined,
    gitHistLoading: false,
    // 降级后不再是「已恢复」⇒ 切回去重新向 bridge 要数据（否则渲染空壳）。
    hydrated: false,
    // —— 保留：approvals / questions / release / pendingQueue / todos /
    //         usage / costUsd / ctxTokens / runNodes / streaming / runEnded /
    //         focusedAgent / 右侧栏状态 / 压缩状态 …—
  }
}

// —— 内存压力信号 ——

export interface MemPressure {
  /** 物理内存空闲（KB）。 */
  free: number
  /** 物理内存总量（KB）。 */
  total: number
  /** swap 空闲（KB）。 */
  swapFree: number
  /** swap 总量（KB）。 */
  swapTotal: number
  /** 采样时刻（epoch ms）。 */
  at: number
}

let lastPressure: MemPressure | undefined

/** 记录一次系统内存采样（主进程轮询 getSystemMemoryInfo 推过来）。 */
export function setMemPressure(p: MemPressure): void {
  lastPressure = p
}

/** 最近一次采样（测试用）。 */
export function getMemPressure(): MemPressure | undefined {
  return lastPressure
}

/** 机器是不是在换页颠簸。
 *
 *  判据（两个都满足才算）：swap 用掉一半以上 **且** 物理内存空闲不足 15%。
 *  swap 满但物理内存还够 = 系统在慢慢换页，不算颠簸（这时降级属于过度反应）。
 */
export function memPressureActive(): boolean {
  const p = lastPressure
  if (!p || !p.total || !p.swapTotal) return false
  const swapUsed = p.swapTotal - p.swapFree
  const freeRatio = p.free / p.total
  return swapUsed / p.swapTotal > 0.5 && freeRatio < 0.15
}

/** 当前生效的预算（颠簸时收紧）。 */
export function currentBudgetBytes(): number {
  return memPressureActive() ? VIEW_BUDGET_PRESSURE_BYTES : VIEW_BUDGET_BYTES
}

// —— 预算处置计划 ——

export interface BudgetPlan {
  /** 要降级（裁块尾）的会话 id。 */
  degrade: string[]
  /** 要整体淘汰的会话 id。 */
  evict: string[]
  /** 处置**前**的估算总量（= 当前占用）—— 与预算比较用这个。 */
  total: number
  /** 处置后估算还剩多少字节。 */
  remaining: number
}

/**
 * 算出超预算时该怎么处置。
 *
 * 分级（Redis 的 volatile→allkeys 思路 + Chromium 的降级思路）：
 *
 *  1. **降级**可降级的视图（LRU 优先）—— 裁块尾，保住最近内容
 *  2. 还超 → **整体淘汰**可淘汰的视图（LRU 优先）
 *  3. 还超 → 降级**其余**视图（含 active 与运行中的；C 类仍然不动）
 *
 * 两级保护，不一样：
 *   · **不可淘汰**：active + 运行中的（`protect` 回调）+ C 类
 *     —— 淘汰运行中的会话 = 它的实时 UI 直接坏掉
 *   · **不可降级**：C 类（有待办交互）—— 降级会丢用户数据
 */
export function planBudget(opts: {
  views: Record<string, SessionView>
  /** LRU 顺序：最久未看的在前，最近的在后。 */
  order: string[]
  active?: string
  budget: number
  /** 额外的「不可淘汰」判据（调用方传 sessionBusy）。 */
  protect?: (sid: string, v: SessionView) => boolean
}): BudgetPlan {
  const plan: BudgetPlan = { degrade: [], evict: [], remaining: 0, total: 0 }
  const { views, order, budget } = opts
  let total = 0
  for (const v of Object.values(views)) total += viewBytes(v)
  plan.total = total
  plan.remaining = total
  if (total <= budget) return plan

  const noEvict = new Set<string>()
  if (opts.active) noEvict.add(opts.active)
  for (const [sid, v] of Object.entries(views)) {
    if (viewHasPendingInteraction(v)) noEvict.add(sid)
    if (opts.protect?.(sid, v)) noEvict.add(sid)
  }

  const cands = order.filter((sid) => views[sid] && !noEvict.has(sid))
  const rest = Object.keys(views).filter((sid) => !cands.includes(sid))

  // ① 降级（LRU 优先）
  for (const sid of cands) {
    if (total <= budget) break
    const v = views[sid]
    const after = total - viewBytes(v) + degradedBytes(v)
    if (after < total) {
      plan.degrade.push(sid)
      total = after
    }
  }
  // ② 整体淘汰（LRU 优先；已降级的先淘汰，因为它们剩下的价值最小）
  const evictOrder = [...plan.degrade, ...cands.filter((s) => !plan.degrade.includes(s))]
  for (const sid of evictOrder) {
    if (total <= budget) break
    if (plan.evict.includes(sid)) continue
    const v = views[sid]
    const after = total - degradedBytes(v)
    if (after < total) {
      plan.evict.push(sid)
      total = after
    }
  }
  // ③ 还超 → 降级其余（active / 运行中的也降级；但 C 类不动）
  for (const sid of rest) {
    if (total <= budget) break
    if (plan.degrade.includes(sid) || plan.evict.includes(sid)) continue
    const v = views[sid]
    if (viewHasPendingInteraction(v)) continue
    const after = total - viewBytes(v) + degradedBytes(v)
    if (after < total) {
      plan.degrade.push(sid)
      total = after
    }
  }
  plan.remaining = total
  return plan
}
// ————————————————————————————————————————————————————————————————————————————
// live iframe 预算（R2/R3，2026-12 · 20-perf §3）
//
// ## 为什么另开一账
//
// 上面的 `roughSize` 量的是**我们的数据**：字符串 / 数字 / 对象。而 ```html 围栏的实时
// 预览是一个**真浏览上下文**（`sandbox="allow-scripts"`，opaque origin ⇒ OOPIF，独立
// 渲染进程）：文档解析、样式解析、JS 上下文、compositor 图层全不在 `blocks` 这个维度里，
// 也不在 `roughSize` 的遍历里。一个会话里几十个 widget 时，它能一直涨而 `[budget]` 那行
// 一个字都不变 —— 这正是 20-perf §2.2 的 P1。
//
// ## 两道闸（缺一不可）
//
//   ① **数量上限**：每会话最多 `LIVE_FRAME_CAP` 个挂载的 frame。超了不拒绝新块，而是
//      **卸掉离屏最远的那几个**（见 `planFrameBudget`）。
//   ② **离屏卸载**：距视口 > `FRAME_FAR_SCREENS` 屏、且不在 hover/焦点内 → 卸成占位，
//      占位高度 = 卸载前实测高度（不塌陷、滚动位置不动）。回到 `FRAME_NEAR_SCREENS`
//      屏以内 → 重新挂载（`IntersectionObserver` 的 rootMargin 也是这个数，提前一屏唤醒，
//      避免滚到眼前才白屏）。
//
// **屏内永不被卸载**：即使 `屏内数 > 上限`，也只卸离屏的 —— 用户眼前的 widget 不能凭空
// 变成一块占位（那比多占几 MB 难解释得多）。所以上限是「离屏常驻数」的硬上限，不是
// 「总挂载数」的硬上限；总挂载数 = min(1 屏内的块数 + 上限, 实际块数)。
// （1 屏内的块必须挂 —— 那就是「滚到眼前不能是白板」；见 planFrameBudget 的死区说明。）
// ————————————————————————————————————————————————————————————————————————————

/** 每会话（= 每个渲染根里）最多同时挂载几个 live frame。 */
export const LIVE_FRAME_CAP = 6

/** 距视口超过这么多屏 → 允许卸载。 */
export const FRAME_FAR_SCREENS = 2

/** 回到视口这么多屏以内 → 重新挂载（`IntersectionObserver.rootMargin` 用同一个数）。 */
export const FRAME_NEAR_SCREENS = 1

/** 每个 live frame 的**固定开销**估算（字节）。
 *
 *  假设（写清楚，因为这是个估算不是实测）：`srcdoc` 字符串之外，一个 opacity origin 的
 *  iframe 还要付出 —— 文档树 + 样式表解析结果 + JS 上下文 + OOPIF 渲染进程基线。
 *  Chromium 空 iframe 的进程基线约 2–3 MB，带脚本/样式的 widget 实测 4–8 MB；
 *  这里取**保守下限 4 MB**：宁可低估（只影响 `[budget]` 那行的可见性），也不虚报。
 *
 *  口径与 `roughSize` 一致的部分：`srcdoc` 按 **2 字节/字符**（UTF-16）计价，和
 *  `roughSize` 对字符串的算法同一个假设，所以同一份 HTML 在「数据账」和「frame 账」
 *  里读数是可比的（frame 账 = 数据账 + 4 MB × 帧数）。 */
export const FRAME_OVERHEAD_BYTES = 4 * 1024 * 1024

/** 一个 frame 的估算字节：srcdoc 字符数 × 2 + 固定开销（见上）。 */
export function frameEstimateBytes(docChars: number): number {
  return Math.max(0, docChars) * 2 + FRAME_OVERHEAD_BYTES
}

/** 与视口最近边的像素距离；相交（含刚好压边）= 0。 */
export function frameDistance(
  rect: { top: number; bottom: number },
  viewTop: number,
  viewBottom: number,
): number {
  if (rect.bottom < viewTop) return viewTop - rect.bottom
  if (rect.top > viewBottom) return rect.top - viewBottom
  return 0
}

/** 决策输入：一个**已注册**的 frame 此刻的处境（全部由调用方量好后传进来）。 */
export type FrameSlot = {
  id: string
  /** 此刻是否挂着 iframe（占位态 = false）。 */
  live: boolean
  /** 与视口最近边的距离（px）；与视口相交 = 0。`measurable=false` 时无意义。 */
  distance: number
  /**
   * 有没有可用的布局矩形（宽高都 > 0）。
   * false = 这块在**不可见的 tab / 折叠容器**里（`display:none` → rect 全 0）：
   * 既不能按距离判「远」，也不能指望它马上能看见 —— 相机不可用，就别开枪。
   */
  measurable: boolean
  /** 指针停在这块预览上（探针点亮或 CSS :hover）。 */
  hovered?: boolean
  /** 键盘焦点在这块里（含 iframe 元素自身）。 */
  focused?: boolean
}

export type FramePlan = {
  /** 需要重新挂载的 id（回到近处，或被指针/键盘按住）。 */
  resume: string[]
  /** 需要卸成占位的 id（离屏最远的一批）。 */
  suspend: string[]
}

/** 帧预算决策（纯函数，无 DOM）。
 *
 *  ## 两条规则 + 一个死区（死区是防「拉锯」的，不是审美）
 *
 *    ① **离屏 > `FRAME_FAR_SCREENS` 屏 → 无条件卸**（与上限无关）。屏外的 widget 挂着
 *       的唯一后果是进程一直涨，没有可见收益。
 *    ② **上限**：live 数 > `cap` 时，继续卸「离屏 > `FRAME_NEAR_SCREENS` 屏」的，
 *       从最远到最近，卸到不超上限为止。
 *
 *  `FRAME_NEAR_SCREENS` 同时是 **resume 门槛**（`distance <= 1 屏` 必挂），而 ② 的候选
 *  是 `distance > 1 屏` —— 两个谓词是彼此的补集，**没有重叠**。这不是巧合：
 *  如果上限能卸「1 屏内」的、resume 又把它要回来，一次滚动里同一块会反复 挂/卸，
 *  每卸一次就重载一个文档（用户看到的是 widget 在闪烁），比多占几 MB 糟得多。
 *
 *  ## 不变式（e2e + 单测都钉着）
 *
 *  · **屏内（与视口相交）永不在候选里** ⇒ 「屏内数 > 上限」的结果是「不卸」，不是「卸屏内」。
 *  · 指针停着（hover）或焦点在里面（含焦点进了子文档、父文档 activeElement 是 iframe）
 *    的块也不卸 —— 那正是「用户正在用」。
 *  · resume 先于 suspend 算：滚回来必须马上还回来（1 屏内 / 被按住）。
 *  · `screenPx <= 0`（首帧 / 隐藏窗口 / 量不到屏高）→ 不做任何决策：阈值会退化成 0，
 *    把「屏内」误判成「离屏最远」。宁可这一帧不省内存。
 */
export function planFrameBudget(
  slots: readonly FrameSlot[],
  opts: { screenPx: number; cap?: number },
): FramePlan {
  const plan: FramePlan = { resume: [], suspend: [] }
  const screen = opts.screenPx
  const cap = opts.cap ?? LIVE_FRAME_CAP
  if (!(screen > 0)) return plan
  const nearPx = FRAME_NEAR_SCREENS * screen
  const farPx = FRAME_FAR_SCREENS * screen
  /** 「用户正在用」= 指针停在上面，或者焦点在近处的这块里。
   *
   *  焦点为什么要加「近处」：点一下 widget 就把它变成 `document.activeElement`，而且
   *  这个焦点**不会自己走开** —— 用户接着往下滚三屏，它还挂着。把远处也算「正在用」，
   *  结果是「点过一次的 widget 永远不卸」，上限就形同虚设。浏览器在 Tab 到新目标时会
   *  把目标滚进视野，所以「焦点在远处」只可能是用户已经离开了它。 */
  const pinned = (s: FrameSlot) =>
    Boolean(s.hovered) || Boolean(s.focused && s.measurable && s.distance <= nearPx)
  /** 不可量的（`display:none` 的 tab / 折叠容器）当作「看不见」，排在所有可量的之外。 */
  const rank = (s: FrameSlot) => (s.measurable ? s.distance : Number.MAX_SAFE_INTEGER)

  const live = new Set<string>()
  for (const s of slots) {
    if (s.live) {
      live.add(s.id)
      continue
    }
    // 不可量的不主动 resume：等它可见时 IO / 滚动会再来一次。
    if (pinned(s) || (s.measurable && s.distance <= nearPx)) {
      plan.resume.push(s.id)
      live.add(s.id)
    }
  }

  const suspended = new Set<string>()
  const take = (s: FrameSlot) => {
    if (!live.has(s.id) || suspended.has(s.id)) return
    plan.suspend.push(s.id)
    live.delete(s.id)
    suspended.add(s.id)
  }

  // ① 离屏 > 2 屏：无条件卸（长会话不再堆浏览上下文的主闸）。
  const offscreen = slots.filter((s) => s.live && !pinned(s))
  const byFar = offscreen
    .filter((s) => !s.measurable || s.distance > farPx)
    .sort((a, b) => rank(b) - rank(a))
  for (const s of byFar) take(s)

  // ② 还超上限 → 继续卸离屏（> 1 屏，与 resume 门槛互补）的，从最远到最近。
  if (live.size > cap) {
    const byNear = offscreen
      .filter((s) => !s.measurable || s.distance > nearPx)
      .sort((a, b) => rank(b) - rank(a))
    for (const s of byNear) {
      if (live.size <= cap) break
      take(s)
    }
  }
  return plan
}

/** 一个已注册 frame 的宿主接口（由组件实现：只有它知道自己的矩形/焦点/高度）。 */
export type FrameHost = {
  id: string
  /** 组件根元素矩形（null = 还没挂上）。 */
  rect: () => { top: number; bottom: number; width: number; height: number } | null
  hovered: () => boolean
  focused: () => boolean
  /** 此刻是否挂着 iframe。 */
  live: () => boolean
  /** **占位高度**（px）：优先取当前 iframe 实测高度，退到上一次实测值；0 = 从没量到过。 */
  height: () => number
  /** srcdoc 字符数（计量口径见 `frameEstimateBytes`）。 */
  docChars: () => number
  /** 卸成占位；入参是**卸载前实测高度**，组件必须把它原样用作占位高度。 */
  suspend: (heightPx: number) => void
  resume: () => void
}

/** 已注册的 frame（模块级单例：每视图的组件实例注册进来，滚动时统一决策一次）。 */
const frameHosts = new Map<string, FrameHost>()
let frameSeq = 0

/** 新 frame 的稳定 id（组件挂载时取一次）。 */
export function newFrameId(): string {
  return `frame-${++frameSeq}`
}

let frameWired = false
function ensureFrameWiring(): void {
  if (frameWired || typeof window === 'undefined') return
  frameWired = true
  // capture: true —— 会话是**内层容器**在滚（.narrative），window 上的冒泡监听收不到。
  window.addEventListener('scroll', scheduleFrameBudget, { capture: true, passive: true })
  window.addEventListener('resize', scheduleFrameBudget, { passive: true })
}

let frameScheduled = 0
/** 下一帧统一决策一次（滚动会连发几十条事件，每个都全量量一遍没必要）。 */
export function scheduleFrameBudget(): void {
  if (frameScheduled) return
  const run = () => {
    frameScheduled = 0
    runFrameBudget()
  }
  if (typeof requestAnimationFrame === 'function') {
    frameScheduled = requestAnimationFrame(run) as unknown as number
  } else if (typeof setTimeout === 'function') {
    // 非浏览器（单测）：不排队；否则测试进程会吊着一个 timer。
    return
  }
}

/** 注册一个 live frame，返回注销函数（组件卸载时调用）。 */
export function registerLiveFrame(host: FrameHost): () => void {
  frameHosts.set(host.id, host)
  ensureFrameWiring()
  scheduleFrameBudget()
  return () => {
    // 只注销**自己这一份**：id 复用（理论上）不能让新实例被旧实例的清理顺手删掉。
    if (frameHosts.get(host.id) === host) frameHosts.delete(host.id)
  }
}

/** 决策一次：量所有已注册 frame → `planFrameBudget` → 执行。 */
export function runFrameBudget(): void {
  if (typeof window === 'undefined' || typeof document === 'undefined') return
  // 后台 tab：rect 不可信（Chromium 会暂停布局/绘制），且没人看 —— 不做决策。
  if (document.visibilityState === 'hidden') return
  if (frameHosts.size === 0) return
  const screenPx = window.innerHeight || 0
  if (!(screenPx > 0)) return
  const viewBottom = screenPx
  const slots: FrameSlot[] = []
  for (const h of frameHosts.values()) {
    const r = h.rect()
    const measurable = !!r && r.width > 0 && r.height > 0
    slots.push({
      id: h.id,
      live: h.live(),
      measurable,
      distance: measurable ? frameDistance(r, 0, viewBottom) : 0,
      hovered: h.hovered(),
      focused: h.focused(),
    })
  }
  const plan = planFrameBudget(slots, { screenPx })
  for (const id of plan.resume) frameHosts.get(id)?.resume()
  for (const id of plan.suspend) {
    const h = frameHosts.get(id)
    if (!h) continue
    const px = h.height()
    // 从没量到高度 → 卸了就是一个 0 高占位，版面会塌、滚动位置会跳。
    // 宁可多留一个 frame，也不制造「内容凭空消失」。
    if (!(px > 0)) continue
    h.suspend(px)
  }
}

/** 计量快照（R3）：live 数 / 注册总数 / 估算字节。 */
export function frameBudgetStats(): { live: number; mounted: number; bytes: number } {
  let live = 0
  let bytes = 0
  for (const h of frameHosts.values()) {
    if (!h.live()) continue
    live++
    bytes += frameEstimateBytes(h.docChars())
  }
  return { live, mounted: frameHosts.size, bytes }
}

/** `[budget]` 那行里的一段：`frames 6/10 ≈24.0MB`（live/注册数 + 估算）。 */
export function frameBudgetLine(): string {
  const s = frameBudgetStats()
  // `≈`：这是**估算**（srcdoc×2 + 4MB/帧，见 frameEstimateBytes 的假设），不是实测占用。
  // 与同一行里相邻的「估算 13MB」同一个口径 —— 两个数并排出现却不标估算，读者会以为
  // 差的那 11MB 是漏算。
  return `frames ${s.live}/${s.mounted} ≈${(s.bytes / 1048576).toFixed(1)}MB`
}

/** 测试用：清空注册表（不影响监听器；监听器本身是幂等的）。 */
export function resetFrameBudgetForTests(): void {
  frameHosts.clear()
}
