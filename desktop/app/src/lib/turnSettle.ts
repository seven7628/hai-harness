// 「这一轮跑完了没有」—— 折叠行（Worked for）与轮尾账（tokens/cache/wall）只在
// **AgentEnd 之后**才允许出现。这两样都是**结算**，不是进度：边跑边刷就等于报一个还没定的数。
//
// ## 为什么不能只靠 run 节点的 status（用户 2026-10 报障）
//
// 之前的判据是 `turn.running || (最后一轮 && mainRunActive(view))`：
//   · `turn.running` 只看「此刻有没有东西在流/在跑」—— llm_end 与下一次 llm_start、
//     工具结束与下一次工具开始之间，它是 false；
//   · `mainRunActive` 依赖 run 节点（agent_start 建的）。只要那条节点在某条路径上缺失
//     （恢复视图、事件重放、子 run 顶掉顶层节点），它也是 false。
// 两个 false 一叠加，最后一轮就会在**中途**被判成「已结算」：Worked for 折叠行与
// tokens 那一行提前出现，然后下一条事件又把它拆掉（用户看到的就是「llm_end 时就折叠了」）。
//
// 所以判据换成**显式事实**：runEnded 只在收到主 run 的 AgentEnd 时置 true，
// 收到 AgentStart / 用户再次发送时置 false。缺少这个事实时按「没结束」处理 ——
// 宁可晚一步结算，也不要在跑的时候先报一个结论。
//
// ## runEnded 必须压过 turnRunning（用户 2026-10 报障）
//
// 上一版把 `turnRunning` 放在最前面，于是「块上还有 running」永远算在跑。可 AgentStart
// →AgentEnd 之间派生的**后台任务**（agent_spawn 的异步子 agent / 被 promote 的工具）
// 在主 run 交卷之后仍然 running：卡片状态一直是 running，折叠行就永远不出现 ——
// 主 run 8 秒结束、后台任务跑 20 分钟，界面就 Working 20 分钟，时钟一路涨，
// Worked for 与轮尾账永远不结算。
//
// AgentEnd 是**这次运行**的交卷时刻，后台任务的后续属于它自己的生命周期（完成时
// 落一条 task_delivery 记录：运行中到达的进盒子按事件顺序，交卷后到达的留在时间线上，
// 见 selectTurns 的 workBody / recordAfterRun）。所以：
// 已交卷 → 一律折叠，块上的 running 不得把它拉回来。
//
// ## 光看 runEnded 不够：必须问「这是哪一次运行」
//
// runEnded 是**视图级**的一位：agent_start 置 false、agent_end 置 true。用户 2026-10
// 报障的形态是：上一轮 AgentEnd 已交卷（Worked for 正确出现），用户紧接着发下一条 →
// 新的 agent_start 把视图级的 runEnded 翻回 false，而上一轮里还挂着 status='running'
// 的块（后台子 agent / promoted 工具，本来就活到下一次运行）—— `turnRunning` 于是
// 为真，上一轮的 Working 与时钟被**新的一次运行**重新点亮，还在滚动的对话页跟着跳。
// 判据补一位：轮上的 runId 必须等于正在跑的那次 run（Narrative 传 sameRun）。
export function turnLive(a: {
  isLast: boolean
  turnRunning: boolean
  runEnded: boolean
  /* 这一轮的 run 是不是**正在跑的那一次**（比较轮上的 runId 与视图里顶层 run 节点的 id）。
     省略 = 旧数据没有 runId，按同一轮处理（老行为）。 */
  sameRun?: boolean
}): boolean {
  if (a.runEnded) return false
  if (a.sameRun === false) return false
  return a.turnRunning || a.isLast
}

/**
 * 这段转录的「运行态」该看谁 —— 主会话看视图，**子会话看它自己**。
 *
 * 用户 2026-10 报障：左栏点进一个子智能体，顶部明明写着「执行中 5m37s」，正文却是
 * 「Worked for 4m47s」。原因是 Narrative 的三样运行态（runEnded / runStartedAt /
 * activeRunId）一律读 `views[activeSessionId]` —— 子会话页渲染的是**子 agent 的转录**
 * （agent 卡 items 映射出来的块），却拿主会话的 run 结算位来判「还在不在跑」：
 * 主 agent 早就交卷了（后台子 agent 还在跑，或主 run 的 id 与子 run 不同），
 * 于是子会话第一屏就被判成已结算，Working 从来没出现过。
 *
 * 自己那段转录有独立的运行事实（agent 节点的 status / startedAt / runId）时，就用它：
 * 子 agent 在跑 ≠ 主 agent 在跑，两者不能互相代表。
 */
export function resolveRunState(a: {
  /* 子会话页（AgentSessionView / 任务卡内的子转录）自己的运行态。给了就不看主会话。 */
  own?: { live: boolean; startedAt?: number; runId?: string }
  /* 主会话视图的两位：AgentEnd 结算位与顶层 run 节点。 */
  mainEnded: boolean
  mainStartedAt?: number
  mainRunId?: string
}): { ended: boolean; startedAt?: number; runId?: string } {
  if (a.own) return { ended: !a.own.live, startedAt: a.own.startedAt, runId: a.own.runId }
  return { ended: a.mainEnded, startedAt: a.mainStartedAt, runId: a.mainRunId }
}
/**
 * 还没有任何「工作块」可挂时，hook 的等待要不要自己画一个 Working 头。
 *
 * SessionStart / UserPromptSubmit 在**第一次 LLM 调用之前**跑：此刻 blocks 里只有用户
 * 刚发出去的那句话，turn.running 还是 false、workBody 为空 → liveWindow 为 null，
 * Narrative 不渲染任何 Working 面板。hook 慢几秒（脚本、网络）用户看到的就是
 * 「消息发出去了，什么都没发生」—— 与卡死无法区分。
 *
 * 判据只在渲染层用，抽成纯函数是为了单测：activeHook 只对**主智能体当前会话**注入
 * （store 里 async 不设 activeHook；子会话页不消费它）。
 * - isLast：只有最后一轮可能是「刚发出去、还没开始跑」的那一轮；
 * - hasPanel：已经有 live 盒（工具行/正文在长）时不重复画第二个头；
 * - waiting：审批/提问时头部已经是 Waiting，hook 的「在等自动化」不该盖掉它；
 * - multiRun：多段盒子自己按 run 渲染，避免在段外多一个无归属的头。
 */
export function hookOnlyLive(a: {
  activeHook?: { event?: string } | null
  isLast: boolean
  waiting?: 'approval' | 'input' | null
  hasPanel: boolean
  multiRun?: boolean
}): boolean {
  if (!a.activeHook) return false
  if (!a.isLast || a.waiting || a.hasPanel || a.multiRun) return false
  return true
}
