// 子智能体 / 异步任务的树形纯逻辑（左栏「会话 → 子智能体 → 孙智能体 …」）。
//
// 为什么单独成模块：递归结构 + 连线几何是**纯函数**，能在 node 里直接单测
// （见 agentTree-test.ts），不需要挂 DOM 或 React。渲染层（AgentTree.tsx）只负责
// 把这里算出来的行画出来 —— 树的正确性（孤儿归属、深度、连线列）不依赖渲染。
//
// 两类节点同住一棵树（用户视角就是「这次会话派生出去的东西」）：
//   · agent = 子智能体运行：id = run_id，parentId = agent_start.parent_run_id
//   · task  = 后台任务（异步 bash / 被摘离的工具调用）：id = task_id，
//             parentId = task_started.parent_run_id（谁派的就挂谁下面）
// 只按 run/task 的父子锚点连边，**不按时间排序猜**：并发派发时时间序等于没有信息。
import type { AsyncTaskStatus } from '../store/useAppStore'
import { toolNodeLabel } from './toolSummary'
import { resolveTaskAgentId, type ExternalAgentInfo } from './externalAgents'

export type AgentNodeKind = 'agent' | 'task'

/** 树的节点状态（run 的终态与任务的六态共用一个窄类型） */
export type AgentNodeStatus = AsyncTaskStatus | 'done' | 'error' | 'interrupted' | 'abandoned'

/** 树节点的最小输入（来自 runNodes + agent 卡片 + task 卡片，字段都可缺） */
export interface AgentTreeInput {
  /** 树节点身份：taskId 优先（同一后台子智能体的三条来源合成一个节点），退化 runId */
  id: string
  /** agent 的真实运行 id（agent_start.run_id）。与 id 不同 —— 后者可能被 taskId 取代，
   *  而 run_id 才是「这条转录/这轮事件」的锚点（找卡片、找事件都用它）。 */
  runId?: string
  parentId?: string
  kind?: AgentNodeKind
  label?: string
  /** agent 节点：它对应的后台任务 id（停止/续跑用）；task 节点：同 id */
  taskId?: string
  /** task 节点：发起它的工具名（图标/文案区分 bash 与子 agent） */
  toolName?: string
  /** task 节点：常驻进程（不能按工具调用结束收敛；不显示停止按钮） */
  process?: boolean
  status?: AgentNodeStatus
  startedAt?: number
  /** 结算时长（runNodes/blocks 的 dur_ms）：子会话页顶部的时长用它兜底 */
  durMs?: number
  /** 同一 id 的多个来源谁更权威：runNode = 0，agent 卡 = 1。
   *  同一 run 的卡片状态是后到的（interrupting 等），不能被先到的 runNode 挡住；
   *  不同 run 仍以 startedAt 判新旧，避免旧卡晚到把续跑打回上一轮。 */
  priority?: number
  /** 外部智能体归属（task_id 映射或标签前缀推断；客户端字段）。 */
  agentId?: string
}

export interface AgentTreeNode {
  /** 树节点身份（taskId 优先，退化 runId）—— 折叠键/选中键都用它 */
  id: string
  /** agent 的真实 run id（task 节点为空）；找卡片/订阅事件用它 */
  runId?: string
  parentId?: string
  kind: AgentNodeKind
  label: string
  taskId?: string
  toolName?: string
  /** task 节点：常驻进程（bash run_in_background）：工具调用返回 ≠ 进程结束，等 TaskEnd 收敛 */
  process?: boolean
  /** 相对根的深度：1 = 直接挂在当前会话下 */
  depth: number
  status?: AgentNodeStatus
  startedAt?: number
  /** 结算时长（缺省 = 还没结算：卡片/节点都没给过） */
  durMs?: number
  children: AgentTreeNode[]
  /** 在父的 children 中的序号（画连线用） */
  index: number
  /** 同层最后一个 → 父的竖线在此收头（└ 而不是 ├） */
  last: boolean
  /** 祖先是否还有后续兄弟节点（决定每层竖线画不画）：长度 = depth - 1 */
  guides: boolean[]
  /** 外部智能体归属（有值时树/会话头用外部智能体 glyph 而不是通用 Bot/Clock）。 */
  agentId?: string
}

/**
 * buildAgentTree 把扁平的 run/task 列表构建成森林（多个根的数组）。
 *
 * 容错（真实事件流里都会遇到）：
 *   1. 父不在列表里（父 run 已收敛 / checkpoint 只留了子卡）→ 提为根，不丢节点；
 *   2. 环（异常日志 / 重放的错序事件）→ 打断成根，绝不死循环；
 *   3. 同 id 重复（agent_start 重复投递 / task 与 agent 同 taskId）→ 只补字段，不新增。
 *
 * 排序：同层按 startedAt **倒序**（最新的在前 —— 用户 2026-10 要求；子智能体是越派越多，
 * 关心的是「刚刚派出去的那个」，从头往下翻越过一堆旧的没有意义）。时间戳缺失的一律垫底
 * （它们最不可信，不能因为"没有时间"显示成最新）。
 */
export function buildAgentTree(input: AgentTreeInput[], opts?: { order?: 'asc' | 'desc' }): AgentTreeNode[] {
  const dir = opts?.order ?? 'desc'
  const nodes = new Map<string, AgentTreeNode>()
  const order: string[] = []
  // 每个 id 当前采纳的来源等级（见 AgentTreeInput.priority）。同 run 的 runNode 先到、
  // agent 卡后到；卡片的 status 才是最新事实（例如 interrupt_task 乐观置的 interrupting）。
  const rank = new Map<string, number>()
  for (const it of input) {
    const id = String(it.id || '')
    if (!id) continue
    const prev = nodes.get(id)
    if (prev) {
      const prevRank = rank.get(id) ?? 0
      const itRank = it.priority ?? 0
      // agent_resume 复用同一 task_id、但每轮是新的 run_id。树的节点身份是 taskId，
      // 所以这里必须把「新 run」当成一次覆盖，而不是补空字段：
      //   · 旧 run 的 done/ durMs 会先占住 status/durMs → 续跑后仍显示 Worked；
      //   · 旧 run 的 startedAt 也会占住 → 计时从上一轮开始，看起来像主会话的量级。
      // 判据用 startedAt（不是输入顺序）：runNodes 全部排在 blocks 前面，旧卡晚到
      // 不能把新 run 覆盖回去。时间相同/缺失时才看来源等级。
      const runChanged = Boolean(it.runId && prev.runId && it.runId !== prev.runId)
      if (runChanged) {
        const itTime = it.startedAt ?? Number.NEGATIVE_INFINITY
        const prevTime = prev.startedAt ?? Number.NEGATIVE_INFINITY
        const takeNewRun = itTime > prevTime || (itTime === prevTime && itRank > prevRank)
        if (takeNewRun) {
          prev.runId = it.runId
          prev.status = it.status
          prev.startedAt = it.startedAt
          prev.durMs = it.durMs
          if (it.taskId) prev.taskId = it.taskId
          if (it.label) prev.label = it.label
          if (it.parentId) prev.parentId = it.parentId
          if (it.kind === 'agent') prev.kind = 'agent'
          if (it.agentId) prev.agentId = it.agentId
          if (it.process) prev.process = true
          rank.set(id, itRank)
        }
        // 旧 run 的卡片/节点晚到：只允许它补 label 之类的静态字段，绝不能回写
        // status/durMs/startedAt（否则续跑会闪回 Worked）。
        continue
      }
      // 重复项：补空字段，不新增（父关系以先到的为准，晚到的只在原本缺失时生效）——
      // 典型：task_started 先建 async_task 占位，agent_start 到达后同一个 task 变成 agent 卡
      if (!prev.parentId && it.parentId) prev.parentId = it.parentId
      if (!prev.runId && it.runId) prev.runId = it.runId
      // 名字：空字符串也算「还没有」——占位卡的泛称必须能被 agent 真名覆盖（见下）
      if (!prev.label && it.label) prev.label = it.label
      if (!prev.taskId && it.taskId) prev.taskId = it.taskId
      if (!prev.toolName && it.toolName) prev.toolName = it.toolName
      if (!prev.agentId && it.agentId) prev.agentId = it.agentId
      if (it.process) prev.process = true
      if (!prev.startedAt && it.startedAt) prev.startedAt = it.startedAt
      // 同一 run：来源等级不低才允许覆盖运行态。卡片（1）能盖 runNode（0），
      // runNode 不能反过来把卡片的 interrupting 改回 running。
      if (itRank >= prevRank) {
        if (it.status) prev.status = it.status
        if (it.startedAt != null) prev.startedAt = it.startedAt
        if (it.durMs != null) prev.durMs = it.durMs
        // 新状态是 running/interrupting 时，上一轮残留的 durMs 必须清掉；
        // 否则 agentDurationOf 会优先取 durMs，继续显示 Worked。
        else if (it.status === 'running' || it.status === 'interrupting') prev.durMs = undefined
        rank.set(id, itRank)
      }
      // 占位（task）升级成 agent：agent 是更具体的身份，它的转写才有内容，
      // 名字也以 agent 的为准（占位贴的是「后台任务」这种泛称）。
      if (it.kind === 'agent' && prev.kind === 'task') {
        prev.kind = 'agent'
        if (it.label) prev.label = it.label
      }
      continue
    }
    nodes.set(id, {
      id,
      runId: it.runId || undefined,
      parentId: it.parentId || undefined,
      kind: it.kind ?? 'agent',
      // 名字**先留空**、建图完成后统一兜底为 id（见函数尾）：占位卡与运行卡合并时
      // 要能被 agent 的真名覆盖，这里先塞 id 会把「空名字」变成「有名字」而挡住覆盖。
      label: it.label || '',
      taskId: it.taskId || undefined,
      toolName: it.toolName || undefined,
      process: it.process || undefined,
      agentId: it.agentId || undefined,
      depth: 1, // 占位，下面按父链重算
      status: it.status,
      startedAt: it.startedAt,
      durMs: it.durMs,
      children: [],
      index: 0,
      last: false,
      guides: [],
    })
    rank.set(id, it.priority ?? 0)
    order.push(id)
  }

  // 链到父上；无父 / 父不存在 / 会成环 → 根
  const roots: AgentTreeNode[] = []
  for (const id of order) {
    const n = nodes.get(id)!
    const p = n.parentId ? nodes.get(n.parentId) : undefined
    if (p && p !== n && !createsCycle(nodes, n, p)) p.children.push(n)
    else {
      n.parentId = undefined
      roots.push(n)
    }
  }

  // 同层排序（见函数注释：默认倒序，最新在前）+ 深度/连线列
  const sortChildren = (list: AgentTreeNode[]) => {
    list.sort((a, b) => {
      // 时间戳缺失的**一律垫底**：先按「有没有」分组，再按方向比大小。
      // 直接拿 MAX_SAFE_INTEGER 当缺省会在倒序时把它们顶到最前面（错得很隐蔽）。
      const hasA = a.startedAt != null
      const hasB = b.startedAt != null
      if (hasA !== hasB) return hasA ? -1 : 1
      if (hasA && hasB && a.startedAt !== b.startedAt) {
        return dir === 'desc' ? b.startedAt! - a.startedAt! : a.startedAt! - b.startedAt!
      }
      // 时间戳相同 / 都缺失 → 按输入（派发）顺序，方向与排序方向一致
      const ia = order.indexOf(a.id)
      const ib = order.indexOf(b.id)
      return dir === 'desc' ? ib - ia : ia - ib
    })
    for (let i = 0; i < list.length; i++) {
      const n = list[i]
      n.index = i
      n.last = i === list.length - 1
    }
  }
  // 名字兜底：始终没有名字的节点用 id（可读性最低的选项，但不留空行）
  for (const n of nodes.values()) if (!n.label) n.label = n.id

  sortChildren(roots)
  const walk = (n: AgentTreeNode, depth: number, ancestorHasNext: boolean[]) => {
    n.depth = depth
    // guides[i] = 第 i 层祖先「后面还有兄弟」→ 该列要画一条贯穿竖线
    n.guides = ancestorHasNext.slice()
    sortChildren(n.children)
    for (const c of n.children) walk(c, depth + 1, [...ancestorHasNext, !n.last])
  }
  for (const r of roots) walk(r, 1, [])

  return roots
}

/** createsCycle：把 child 挂到 parent 下是否会形成环（沿 parent 的祖先链找 child）。 */
function createsCycle(map: Map<string, AgentTreeNode>, child: AgentTreeNode, parent: AgentTreeNode): boolean {
  const seen = new Set<string>()
  let cur: AgentTreeNode | undefined = parent
  while (cur) {
    if (cur === child) return true
    if (!cur.parentId || seen.has(cur.id)) return false
    seen.add(cur.id)
    cur = map.get(cur.parentId)
  }
  return false
}

/** flattenAgentTree 深度优先展开成渲染行（父一定在子之前）。 */
export function flattenAgentTree(roots: AgentTreeNode[]): AgentTreeNode[] {
  const out: AgentTreeNode[] = []
  const walk = (n: AgentTreeNode) => {
    out.push(n)
    for (const c of n.children) walk(c)
  }
  for (const r of roots) walk(r)
  return out
}

/**
 * flattenVisible 按「折叠集合」展开（被折叠节点的子孙不进结果）。
 * collapsed 的键是 pathKey（见 pathKeyOf）——不用 id：重放/恢复后 id 会变，
 * 而用户想记住的是「这个位置的分支是收起的」。
 */
export function flattenVisible(roots: AgentTreeNode[], collapsed: ReadonlySet<string>): AgentTreeNode[] {
  const out: AgentTreeNode[] = []
  const walk = (n: AgentTreeNode, parentKey: string) => {
    out.push(n)
    const key = pathKeyOf(n, parentKey)
    if (collapsed.has(key)) return
    for (const c of n.children) walk(c, key)
  }
  for (const r of roots) walk(r, '')
  return out
}

/**
 * 根层默认显示几棵（用户 2026-10 要求：默认只加载最近 5 个，支持加载更多）。
 *
 * 为什么是「根层」而不是「整棵树最多 5 个」：折叠/展开与分页是两种不同的意图。
 * 用户要的是「别一进来就被几十个历史子智能体淹掉」，而某个分支里点开的子节点
 * 是他自己主动展开的，不该再被二次截断。
 */
export const DEFAULT_ROOT_PAGE = 5

/** 该子树里有没有这个 id（分页时判断「聚焦节点藏在哪棵根下」）。 */
function subtreeHasId(n: AgentTreeNode, id: string): boolean {
  if (n.id === id) return true
  for (const c of n.children) if (subtreeHasId(c, id)) return true
  return false
}

/**
 * pageRoots 根层分页（树已按倒序排好 = 最近的在前，所以「前 limit 棵」就是最近的那几个）。
 *
 * mustShowId（= 当前聚焦的节点）所在的那棵根**即使排在 limit 之外也必须显示** ——
 * 这是分页与选中态的交叉点，也是最容易漏的一条：审批到达会自动聚焦到子会话
 * （见 store 的 tool_approval_requested），若那棵根恰好被分页挡掉，左栏里就看不到
 * 任何高亮，用户会以为「自动聚焦没生效」。
 *
 * 补进来的那棵**追加在末尾**（不插到它原本的时间位置）：把它插到中间会让"最近 5 个"
 * 这个承诺失效 —— 用户看到的是 5 个最近的 + 1 个被选中但很旧的，位置分得开才不会误读。
 */
export function pageRoots(
  roots: AgentTreeNode[],
  limit: number,
  opts?: { mustShowId?: string; showAll?: boolean },
): { roots: AgentTreeNode[]; hidden: number } {
  if (opts?.showAll || limit <= 0 || roots.length <= limit) return { roots, hidden: 0 }
  const head = roots.slice(0, limit)
  const id = opts?.mustShowId
  if (!id || head.some((r) => subtreeHasId(r, id))) return { roots: head, hidden: roots.length - head.length }
  const extra = roots.slice(limit).find((r) => subtreeHasId(r, id))
  if (!extra) return { roots: head, hidden: roots.length - head.length }
  return { roots: [...head, extra], hidden: roots.length - head.length - 1 }
}

/** countRunningNodes 树内「在跑」节点数（角标用；interrupting 也算在跑）。 */
export function countRunningNodes(roots: AgentTreeNode[]): number {
  let n = 0
  const walk = (x: AgentTreeNode) => {
    if (x.status === 'running' || x.status === 'interrupting') n++
    for (const c of x.children) walk(c)
  }
  for (const r of roots) walk(r)
  return n
}

/** subtreeSize 该节点子树里的节点数（含自己）——「还有 N 个」提示用。 */
export function subtreeSize(node: AgentTreeNode): number {
  let n = 1
  for (const c of node.children) n += subtreeSize(c)
  return n
}

/**
 * pathKeyOf 从根到该节点的 id 路径（"r1/r2/r3"）。
 *
 * 用途：**折叠状态的身份键**。只用 id 不够 —— 重放/恢复后 id 会变，而路径形状
 * 不变；只用 depth 也不够 —— 同一层的两个分支会串。路径键两者兼顾。
 */
export function pathKeyOf(node: AgentTreeNode, parentKey = ''): string {
  return parentKey ? `${parentKey}/${node.id}` : node.id
}

/**
 * collectTreeKeys 全部节点的 pathKey（「全部展开/折叠」用）。
 * 返回 Map<id, pathKey>：渲染层按键即可（id 唯一）。
 */
export function collectTreeKeys(roots: AgentTreeNode[]): Map<string, string> {
  const out = new Map<string, string>()
  const walk = (n: AgentTreeNode, parentKey: string) => {
    const key = pathKeyOf(n, parentKey)
    out.set(n.id, key)
    for (const c of n.children) walk(c, key)
  }
  for (const r of roots) walk(r, '')
  return out
}

// ---------------------------------------------------------------------------
// view → 树（把 store 的 runNodes / blocks 投影成上面的输入）
// ---------------------------------------------------------------------------

/** store.RunNode 的最小子集（结构类型：不 import store，避免 lib → store 循环） */
export interface ViewRunNode {
  id: string
  parentId?: string
  label?: string
  status?: string
  kind: string // 'run' | 'tool'
  taskId?: string
  startedAt?: number
  durMs?: number
}

/** store.MsgBlock 里与树相关的两种块的最小子集 */
export interface ViewAgentBlock {
  kind: 'agent'
  runId: string
  parentRunId?: string
  /** 父**后台任务** id（task_started.parent_task_id）：子→孙派发时的父锚点 */
  parentTaskId?: string
  taskId?: string
  label?: string
  /** 外部智能体归属（客户端字段；缺省时按 label 前缀 + agents 兜底推断）。 */
  agentId?: string
  status?: string
  spawnedAt?: number
  durMs?: number
}
export interface ViewTaskBlock {
  kind: 'async_task' | 'tool'
  taskId?: string
  parentRunId?: string
  /** 父**后台任务** id（task_started.parent_task_id）：子→孙派发时的父锚点 */
  parentTaskId?: string
  label?: string
  name?: string
  /** 工具调用的实际参数 JSON：任务节点据此显示「bash <命令>」而不是只有工具名 */
  args?: string
  toolName?: string
  status?: string
  /** 工具任务终态（completed/interrupted/failed/abandoned）：status 在 TaskEnd 后统一是 done，
   *  真正区分「正常结束 / 被停止 / 失败」的是 taskStatus。 */
  taskStatus?: string
  startedAt?: number
  promoted?: boolean
  process?: boolean
  /** 外部智能体归属（客户端字段；缺省时按 label 前缀 + agents 兜底推断）。 */
  agentId?: string
}

/**
 * agentTreeFromView 把「一个会话视图」投影成子智能体森林。
 *
 * **节点身份 = taskId 优先，退化 runId**：同一个后台子智能体同时有
 *   · agent_start → runNode（runId 身份）
 *   · task_started → async_task 占位（taskId 身份）
 *   · agent_start 到达后 → agent 卡片（带 taskId）
 * 三者是**同一个东西**，用 taskId 作键才能合成一个节点（占位升级成 agent 卡）。
 * 同步子智能体没有 taskId → 退化为 runId（天然唯一）。
 *
 * 只收「派生出去的东西」：主 run（无 parentId 的 runNode）不在这棵树里 —— 会话行本身就是它。
 */
export function agentTreeFromView(
  runNodes: ViewRunNode[],
  blocks: readonly (ViewAgentBlock | ViewTaskBlock)[],
  agentContext?: { agents?: readonly ExternalAgentInfo[]; taskMap?: Record<string, string> },
): AgentTreeNode[] {
  // 外部智能体归属兜底：块/节点自带 agentId 优先；否则 taskMap → 标签前缀（刷新后
  // 客户端字段丢失时仍能画对 glyph）。
  const agentIdOf = (taskId: string | undefined, label: string | undefined, explicit?: string): string | undefined => {
    if (explicit && explicit !== 'hai') return explicit
    return resolveTaskAgentId(taskId, label, agentContext?.taskMap, agentContext?.agents)
  }
  // runId → 节点键（父链查找用；必须先于建图算好，否则「父的 taskId」还没确定）
  const keyOfRun = new Map<string, string>()
  for (const b of blocks) {
    if (b.kind === 'agent' && b.runId) keyOfRun.set(b.runId, b.taskId || b.runId)
  }
  for (const n of runNodes) {
    if (n.kind !== 'run') continue
    if (!keyOfRun.has(n.id)) keyOfRun.set(n.id, n.taskId || n.id)
  }

  const input: AgentTreeInput[] = []
  for (const n of runNodes) {
    // 主 run = 会话本身，不进树；工具节点（tool-xxx）不属于这条线（它们在执行链路 tab）
    if (n.kind !== 'run' || !n.parentId) continue
    input.push({
      id: keyOfRun.get(n.id) || n.id,
      runId: n.id,
      parentId: keyOfRun.get(n.parentId) || n.parentId,
      kind: 'agent',
      label: n.label,
      taskId: n.taskId,
      agentId: agentIdOf(n.taskId, n.label),
      status: runStatusToNode(n.status),
      startedAt: n.startedAt,
      durMs: n.durMs,
      priority: 0,
    })
  }
  for (const b of blocks) {
    if (b.kind === 'agent') {
      const key = b.taskId || b.runId
      input.push({
        id: key,
        runId: b.runId,
        // 父锚点：parentTaskId（任务身份）优先 —— parent_run_id 反查要求父 run 的卡片
        // 还在**当前窗口**里，长会话里父卡被裁/在窗口外就查不到，孙节点会掉成根节点
        // （显示成「回到主 session」）。
        parentId: b.parentTaskId || (b.parentRunId ? (keyOfRun.get(b.parentRunId) || b.parentRunId) : undefined),
        kind: 'agent',
        label: b.label,
        taskId: b.taskId,
        agentId: agentIdOf(b.taskId, b.label, b.agentId),
        status: b.status as AgentNodeStatus | undefined,
        startedAt: b.spawnedAt,
        durMs: b.durMs,
        priority: 1,
      })
      continue
    }
    // 后台任务：async_task 占位 / 被摘离（promoted）的工具调用。两者都是 taskId 身份。
    if (!b.taskId) continue
    if (b.kind === 'tool' && !b.promoted) continue
    input.push({
      id: b.taskId,
      parentId: b.parentTaskId || (b.parentRunId ? (keyOfRun.get(b.parentRunId) || b.parentRunId) : undefined),
      kind: 'task',
      // 被摘离的工具任务：显示「工具名 + 参数摘要」（bash → 命令），否则左栏只剩
      // 一排一模一样的 "bash"（2026-12 用户报障：四个 bash 完全分不清谁是谁）。
      label: b.kind === 'async_task' ? b.label : toolNodeLabel(b.name ?? '', b.args ?? ''),
      taskId: b.taskId,
      agentId: agentIdOf(b.taskId, b.kind === 'async_task' ? b.label : undefined, b.agentId),
      toolName: b.kind === 'async_task' ? b.toolName : b.name,
      process: b.kind === 'tool' ? b.process : undefined,
      // 工具任务的终态细分在 taskStatus（status 在 TaskEnd 后一律 done）：
      // 被停止的进程任务要显示 interrupted，而不是「已完成」。
      status: (b.kind === 'tool' ? (b.taskStatus ?? b.status) : b.status) as AgentNodeStatus | undefined,
      startedAt: b.startedAt,
      priority: 1,
    })
  }
  return buildAgentTree(input)
}

/** run 节点的四态 → 树的节点状态（done 也当「已完成」显示）。 */
function runStatusToNode(s: string | undefined): AgentNodeStatus | undefined {
  switch (s) {
    case 'running': return 'running'
    case 'done': return 'completed'
    case 'error': return 'failed'
    case 'interrupted': return 'interrupted'
    default: return undefined
  }
}

/** 子会话视图的「当前 run」：AgentFocus 是点选时的快照，agent_resume 后 run_id 会变。 */
export interface AgentRunFocus {
  nodeId: string
  runId: string
  taskId?: string
}

export interface AgentRunState {
  card?: ViewAgentBlock
  runId?: string
  taskId?: string
  status?: AgentNodeStatus
  /** 这个焦点是不是**子智能体运行**（有卡片或子 run 节点）；后台工具任务为 false */
  isAgent: boolean
  /** 以**当前 run** 为准：running/interrupting 时计时器走实时，其余走结算值 */
  running: boolean
  startedAt?: number
  durMs?: number
  label?: string
}

/**
 * agentRunStateFromView 由焦点求「当前这一轮」的状态。
 *
 * 为什么不能直接用 focusedAgent.runId：agent_resume 复用 task_id、每轮换 run_id，
 * 焦点是用户点选那一刻的快照。续跑后拿旧 runId 找卡片会找到上一轮（Worked/旧时长），
 * 审批/提问的作用域过滤也会落空。这里按 taskId 找**最新**一张卡，再回填当前 runId。
 */
export function agentRunStateFromView(
  blocks: readonly ViewAgentBlock[],
  runNodes: readonly ViewRunNode[],
  focus: AgentRunFocus,
): AgentRunState {
  const taskKey = focus.taskId || focus.nodeId
  const cards = blocks.filter((b) => b.kind === 'agent' && (
    (b.taskId && b.taskId === taskKey) || b.runId === focus.runId || b.runId === focus.nodeId
  ))
  // 最新一轮 = spawnedAt 最大；没有时间的按输入顺序靠后（append 顺序）兜底。
  let card: ViewAgentBlock | undefined
  for (const c of cards) {
    if (!card) { card = c; continue }
    const ct = c.spawnedAt ?? Number.NEGATIVE_INFINITY
    const pt = card.spawnedAt ?? Number.NEGATIVE_INFINITY
    if (ct >= pt) card = c
  }
  if (card) {
    return {
      card,
      isAgent: true,
      runId: card.runId,
      taskId: card.taskId || focus.taskId,
      status: card.status as AgentNodeStatus | undefined,
      running: card.status === 'running' || card.status === 'interrupting',
      startedAt: card.spawnedAt,
      durMs: card.durMs,
      label: card.label,
    }
  }
  let node: ViewRunNode | undefined
  for (const n of runNodes) {
    // 只收**子 run**（有 parentId）。焦点是后台工具任务时 taskId 在 tool 块上，
    // 没有对应的子 run；此时绝不能因为 focus.runId 恰好是主 run 就把主会话的
    // running/计时借过来（用户 2026-11 报障的另一半）。
    if (n.kind !== 'run' || !n.parentId) continue
    if (n.id !== focus.runId && !(focus.taskId && n.taskId === focus.taskId) && n.id !== focus.nodeId) continue
    if (!node || (n.startedAt ?? Number.NEGATIVE_INFINITY) >= (node.startedAt ?? Number.NEGATIVE_INFINITY)) node = n
  }
  if (node) {
    const status = runStatusToNode(node.status)
    return {
      isAgent: true,
      runId: node.id,
      taskId: node.taskId || focus.taskId,
      status,
      running: status === 'running' || status === 'interrupting',
      startedAt: node.startedAt,
      durMs: node.durMs,
      label: node.label,
    }
  }
  return { isAgent: false, runId: focus.runId, taskId: focus.taskId, running: false }
}

/**
 * focusedPathKeys 选中节点的「根 → 自己」路径键集合。
 *
 * 用途：**选中时点亮整条连线**（参考产品里选中子会话会画出连接线）。只点亮被选中那一行
 * 不够 —— 递归场景下用户真正想知道的是「它是从哪条链上下来的」，那正是祖先链。
 */
export function focusedPathKeys(roots: AgentTreeNode[], id: string): Set<string> {
  const out = new Set<string>()
  const walk = (n: AgentTreeNode, parentKey: string, acc: string[]): boolean => {
    const key = pathKeyOf(n, parentKey)
    const next = [...acc, key]
    if (n.id === id) {
      for (const k of next) out.add(k)
      return true
    }
    for (const c of n.children) if (walk(c, key, next)) return true
    return false
  }
  for (const r of roots) if (walk(r, '', [])) break
  return out
}

/** pathOfNode 从树里找某节点的祖先链（面包屑 / 连线高亮用）。 */
export function pathOfNode(roots: AgentTreeNode[], id: string): AgentTreeNode[] {
  const out: AgentTreeNode[] = []
  const walk = (n: AgentTreeNode, acc: AgentTreeNode[]): boolean => {
    const next = [...acc, n]
    if (n.id === id) {
      out.push(...next)
      return true
    }
    for (const c of n.children) if (walk(c, next)) return true
    return false
  }
  for (const r of roots) if (walk(r, [])) break
  return out
}
