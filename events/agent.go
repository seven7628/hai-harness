package events

import (
	"github.com/seven7628/hai-harness/core"
	"time"
)

// AgentStart 一次 agent 运行开始；Content 为首条用户输入摘要。
type AgentStart struct {
	Index   int64  `json:"index"` // 占位（恒 0；运行区分靠 RunId，无运行级序号）
	Content string `json:"content"`
	RunId   string `json:"run_id"` // 本次运行唯一标识（事件流关联/断点恢复锚点）
	Model   string `json:"model"`  // 运行模型
	// Timestamp 运行开始时间（与 AgentEnd.Timestamp 差即运行总时长）
	Timestamp time.Time `json:"timestamp"`

	// Name 运行的短标签（如子 agent 名，agent_spawn 的 name 注入）；空 = 无标签。
	// 前端用它作为子 agent 卡片/右侧树的展示名（回退到 Content）。
	Name string `json:"name,omitempty"`

	// TaskId 后台任务 id（异步 SubAgent / Explore 场景由 runBackground 注入）：前端据此
	// 把运行与任务卡片确定性关联（停止按钮 / 结果回填 / 去重），不依赖 task_started 事件
	// 的到达顺序。空 = 非后台任务 / 旧日志。
	TaskId string `json:"task_id,omitempty"`

	// ParentTaskId 发起方**后台任务** id（子→孙派发时 = 那个子智能体的 task_id；空 = 主
	// Agent 直派 / 同步子运行）。与 TaskStarted.ParentTaskId 同源，但**必须随运行事件走**：
	// 卡片是 agent_start 建的（占位卡会被移除），锚只挂在占位上时一裁窗口就丢归属 ——
	// 2026-11 的「孙任务卡长在主会话转录里」正是这条（前端只能从占位继承，Go 侧
	// view_reducer 早就有继承，两边不对称）。
	ParentTaskId string `json:"parent_task_id,omitempty"`

	// ParentRunId 发起方运行的 RunId（子 agent 场景）；空 = 根运行。
	// Depth 运行深度（根 = 0）：父子事件流可沿此重建调用树。
	ParentRunId string `json:"parent_run_id,omitempty"`
	Depth       int    `json:"depth,omitempty"`

	// ContextWindow 该运行 loop 记录的上下文窗口（tokens）。前端占比分母的单一事实源：
	// 1M 标记热切换后客户端本地表可能滞后（问题六），以此为准。
	ContextWindow int64 `json:"context_window,omitempty"`

	// InputIds/TurnId 本批输入与 Voice Turn 的精确绑定（03 §7.1）：由 Session.Run 从本批
	// 输入带入 RunOptions，空 = 旧日志/无语音元数据。
	InputIds []string `json:"input_ids,omitempty"`
	TurnId   string   `json:"turn_id,omitempty"`

	EventType EventType `json:"event_type"`
}

func (a *AgentStart) Type() EventType {
	return a.EventType
}

// AgentEnd 一次 agent 运行结束：聚合本轮全部 LLM 轮次与工具执行的结果。
// 与 LLMEnd 的区别：LLMEnd 描述单次模型调用（一次 Run 可有多个），
// AgentEnd 是整次运行的结算 —— 最终回复、全部工具调用、跨轮累计用量与成本。
type AgentEnd struct {
	Index int64 `json:"index"` // 本轮迭代轮次数（第几轮 LLM 调用）
	// 注意：Index 语义与 AgentStart 不同（AgentStart 恒 0 占位，AgentEnd = 轮次）。
	// 运行与轮次的区分：RunId（运行级）+ Index（轮次级）。
	Content      string            `json:"content"`         // 最终回复（最后一轮 LLM 输出）
	Reasoning    string            `json:"reasoning"`       // 最终思考内容
	ToolCalls    []core.ToolCall   `json:"tool_calls"`      // 本轮所有工具调用（跨轮累计）
	FinishReason core.FinishReason `json:"finish_reason"`   // 结束原因：stop / tool_call / error
	Usage        *core.Usage       `json:"usage"`           // 本轮总用量（含 Cost）
	Error        string            `json:"error,omitempty"` // 失败原因（FinishReason=error 时）
	// ErrorKind 错误类型标签（provider.ClassifyError，取消类由 agents 层按 abort 标志细分：
	// rate_limit / permanent / canceled / aborted / generic），供上层区分「瞬时错误重试耗尽
	// （可稍后重试）」vs「永久错误（配置/参数问题）」vs「用户中断（aborted，非失败）」。
	ErrorKind string `json:"error_kind,omitempty"`

	RunId     string    `json:"run_id"` // 与 AgentStart 一致，关联整条事件流
	Model     string    `json:"model"`
	Timestamp time.Time `json:"timestamp"` // 运行结束时间（与 AgentStart.Timestamp 差即运行时长）
	// DurationMS 是服务端计算的 AgentStart → AgentEnd 总耗时，避免前端时钟偏差。
	DurationMS int64 `json:"duration_ms,omitempty"`

	// TaskId 后台任务 id（与 AgentStart 同源；前端终态收敛兜底锚点）。
	TaskId string `json:"task_id,omitempty"`

	// ParentRunId / Depth 与 AgentStart 一致（子 agent 场景）。
	ParentRunId string `json:"parent_run_id,omitempty"`
	Depth       int    `json:"depth,omitempty"`

	// Artifacts 本轮运行产出的文件清单（同路径合并，已按「created 优先 → 产出顺序」
	// 排列，超上限则截断并置 ArtifactsTruncated）。
	//
	// 语义边界：
	//   - 归因通道只含**成功**写入（IsError=false 的调用）；失败调用若已在盘上留下
	//     文件，仍可能由发现通道（快照 diff）按 mtime 收进来 —— 卡片回答的是「这一轮
	//     盘上变了什么」，不是「工具自报成功了什么」；
	//   - 归属是 **本 run**：write_file / edit_file 的结构化 Diff 只认
	//     本 RunId（子 run 的事件会流进父 handler，不按 RunId 过滤就会把子 run 的
	//     产出重复记到父 run）；bash / 脚本 / 构建的落盘由快照 diff 发现，但只吸收
	//     mtime 落在本 run 写工具执行窗口内、未被别的 session/run 认领、且（bash/
	//     bash）落在命令实际工作目录内或命令行里点名的路径
	//     （见 agents/artifacts.go 的 attributable）；
	//   - 只读 run（read_file / grep / 只读 bash）不产生 Artifact —— 工作区里别人的
	//     落盘不算本轮的产出（2026-11 用户报障：只读 run 出现 50 个 .go）；
	//   - abort / error 结束的运行**照常携带**——中断前写入的文件是真实产出；
	//   - 子 agent 运行的 AgentEnd 同样携带（宿主归属该子 agent 卡片）。
	// 空 = 本轮无产出（纯对话轮 / 旧日志），omitempty 保持既有事件体积。
	//
	// 为什么挂在 AgentEnd 而非独立事件：AgentEnd 已是提交边界（checkpoint.go
	// commitBoundary）与重放白名单（parseLegacyEvent）成员，加字段是**零新增注册**；
	// 独立事件需在 7 处登记且漏一处即静默失效。采集在发出前完成，不阻塞结算。
	Artifacts []core.Artifact `json:"artifacts,omitempty"`

	// ArtifactsTruncated 产出数超过上限（maxArtifacts）被截断，宿主提示残余数量。
	ArtifactsTruncated bool `json:"artifacts_truncated,omitempty"`

	// ArtifactVersions 产物 → 版本的映射（Artifacts V2 §12.2 M7）：本轮哪些入口文件
	// 有了第几版、哪个内容哈希。**与 Artifacts 分开**：Artifacts 回答「本轮改了哪些
	// 文件」，这里回答「哪些产物被我发布成了哪一版」—— 前者的键是文件路径，后者的键
	// 是产物入口，两者数量与语义都不同（一个产物可以含 6 个文件）。
	//
	// 填充方是宿主（RunOptions.ArtifactVersions 回调）而不是 agents 包：版本库在宿主
	// 手里（desktop/bridge 按工作区缓存 Store），agents 不认识 artifacts/ 的写入口。
	// 拿不到版本库时**留空**是设计允许的（SDK 独立使用、旧日志、未接版本库的宿主），
	// 所以 omitempty —— 空数组不写进 JSON，checkpoint 体积逐字节不变。
	ArtifactVersions []ArtifactVersionRef `json:"artifact_versions,omitempty"`

	// CancelReason/CancelScope 取消归因（仅 FinishReason=abort 时由 AbortWithReason 写入；
	// 兼容旧 Abort() 的空值）。取值见下方 CancelReason* / CancelScope* 常量。
	CancelReason string `json:"cancel_reason,omitempty"`
	CancelScope  string `json:"cancel_scope,omitempty"`

	EventType EventType `json:"event_type"`
}

// 取消归因/范围常量（03 §7.1 / 02 §2.2）。
const (
	CancelReasonUserBargeIn     = "user_barge_in"
	CancelReasonUserStop        = "user_stop"
	CancelReasonSessionShutdown = "session_shutdown"
	CancelReasonParentCancel    = "parent_cancel"
	CancelReasonOther           = "other"

	CancelScopeLLMOnly           = "llm_only"
	CancelScopeTools             = "tools"
	CancelScopeIncludeBackground = "include_background"
)

// ArtifactVersionRef 产物入口 → 版本的投影（checkpoint 稳定 schema）。
//
// 单独成类型而不是复用 artifacts.ArtifactVersion：事件包不能反向依赖版本库实现
// （事件是 wire 格式，要能在任何宿主/前端还原），且这里只需要四个字段。Path 与
// core.Artifact.Path 同一口径（工作区根相对 + posix），前端据此把「产出卡片」与
// 「产物版本」对到同一个文件上。
type ArtifactVersionRef struct {
	Path       string `json:"path"`        // 入口相对路径（与 core.Artifact.Path 对得上）
	ArtifactID string `json:"artifact_id"` // 产物稳定 id（art_xxxxxxxx）
	Version    int    `json:"version"`     // 第几版（1 起）
	VersionID  string `json:"version_id"`  // 内容哈希（选区失效判定基准，§5.5）
}

func (a *AgentEnd) Type() EventType {
	return a.EventType
}

// 只用于客户端提示，不进入会话历史。
type GoalAlignmentReminder struct {
	RunId string `json:"run_id"`
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string    `json:"agent_task_id,omitempty"`
	Round       int       `json:"round"`
	EventType   EventType `json:"event_type"`
}

func (e *GoalAlignmentReminder) Type() EventType { return e.EventType }

// RunSilentEnd 一次「静默结束」run 的**自然结束**：模型跑完若干轮、可能还调过工具，
// 但最后一轮既没产出文本、也没发起工具调用 —— 即**没有交付最终答复** —— run 就结束了，
// 用户与宿主看不到任何最终回复。实测 85/2429 = 3.5% 的 run 以该形态收尾（其中全程无输出
// 31 次 / 1.3%）；B4 收尾门控不覆盖它（从未建过 todo ⇒ 不触发），此前在数据上完全不可见。
//
// 两个形态（靠 SawAssistantText 拆分）：
//   - false = 整次运行从未产出任何 assistant 文本（A1 形态，31/2429 ≈ 1.3%）；
//   - true  = 中途产出过文本、收尾轮却静默（C2 形态，「说了话、干了活、最后没交付」）。
//
// 判据在 C9（2026-09-18 主会话裁定）从「全程无文本」放宽为「收尾轮无文本」：当天 C2 委派
// （task-4mm4rucv）静默死亡，轨迹里 round 67 明确产出过文本、跑满 72 轮、改动落盘完整，
// 却没有送达任何报告 —— 按旧判据这次死亡根本不会被记录，而它恰恰是最需要被记录的形态。
//
// 语义边界（重要）：
//   - **这不是失败**：IsError / AgentEnd 语义都不改，本事件只把「静默结束」变成可见事实；
//   - 只在自然结束时发出：abort / ctx 取消（收尾属打断）与出错路径都不发；
//   - 子 agent 运行同样会发；归属靠同 RunId 的 agent_start / agent_end（本事件只带
//     RunId，不重复携带 ParentRunId/Depth —— 需要时按 RunId join 即可）。
//
// 为什么独立事件而非挂 AgentEnd：本项要的是**计数**（3.5% 量级的独立读数），
// 而 AgentEnd 的字段语义是「本次运行的结算」；且 AgentEnd 已在重放/归档链路里被多处消费，
// 加字段会牵动它们的假设。独立事件只需在此登记（未知类型在重放侧安全跳过）。
type RunSilentEnd struct {
	RunId string `json:"run_id"`
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string `json:"agent_task_id,omitempty"`
	// Rounds 本次 Run 执行的 LLM 决策轮数（与 AgentEnd.Index 同源；含收尾那个空轮）。
	Rounds int `json:"rounds"`
	// ToolCalls 本次 Run 的工具调用总数；HadToolCalls 为其布尔投影（便于直接聚合
	// 「调过工具却零输出」的子集，不必再解析数组长度）。
	ToolCalls    int  `json:"tool_calls"`
	HadToolCalls bool `json:"had_tool_calls"`
	// SawAssistantText 本 Run 是否**曾**产出过 assistant 文本（只升不降的粘滞位）。
	// 消费者按它拆分上面两个形态：false = 全程一句话没说（A1）、
	// true = 说过话但最后没交付（C2）。审计脚本按 `saw_assistant_text` 键取值。
	SawAssistantText bool      `json:"saw_assistant_text"`
	Timestamp        time.Time `json:"timestamp"`
	EventType        EventType `json:"event_type"`
}

func (e *RunSilentEnd) Type() EventType { return e.EventType }

// TaskStarted 后台任务启动（异步多 agent）：工具 Call 立即返回 taskId 时发出。
type TaskStarted struct {
	RunId       string `json:"run_id,omitempty"` // 发起运行的 RunId
	TaskId      string `json:"task_id"`
	ParentRunId string `json:"parent_run_id,omitempty"`
	// ParentTaskId 发起方**后台任务** id（子→孙派发时 = 那个子智能体的 task_id；
	// 空 = 主 Agent 直派）。左栏树的父锚点用它，而不是靠 parent_run_id 反查：
	// 反查要求「父 run 的卡片还在当前窗口里」，长会话里父卡被裁/窗口外就查不到 →
	// 孙节点被当成根节点挂到主会话下（用户 2026-11-04 报障「嵌套通知回到了主 session」）。
	ParentTaskId string    `json:"parent_task_id,omitempty"`
	ToolName     string    `json:"tool_name,omitempty"`
	Name         string    `json:"name,omitempty"`
	Async        bool      `json:"async"`
	Status       string    `json:"status,omitempty"`
	Timestamp    time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (t *TaskStarted) Type() EventType { return t.EventType }

// TaskMessage 后台任务收到消息（agent_send 投递成功时发出）。
type TaskMessage struct {
	RunId     string    `json:"run_id,omitempty"`
	TaskId    string    `json:"task_id"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (t *TaskMessage) Type() EventType { return t.EventType }

// TaskEnd 后台任务结束：Result 为最终回复文本、Error 为失败原因（nil 时为空）、
// Usage 为子运行总用量（成本传导的唯一通道——agent_spawn 工具不实现
// ToolUsageProvider，Session.Usage 经 Registry.TotalUsage 合成）。
type TaskEnd struct {
	RunId     string      `json:"run_id,omitempty"`
	TaskId    string      `json:"task_id"`
	Status    string      `json:"status"`
	Result    string      `json:"result,omitempty"`
	Error     string      `json:"error,omitempty"`
	Usage     *core.Usage `json:"usage,omitempty"`
	Timestamp time.Time   `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (t *TaskEnd) Type() EventType { return t.EventType }

// TaskResultDelivered 后台任务结果已推入主会话上下文（Session.PushTaskResult 发出）。
// 宿主渲染为可折叠 Markdown 块（类似思考过程）：默认折叠、可展开看全文。
// Result 是**不透明字符串**（纯文本 / HTML / 脚本等 LLM 输出全量，不截断）。
// Usage 是该任务全量用量（含成本 µUSD；nil = 无用量信息，如不花模型钱的普通后台工具
// 任务）——与 TaskEnd.Usage 同源（push 路径原本只有文本，宿主此前拿不到任务成本）。
type TaskResultDelivered struct {
	SessionId string `json:"session_id"`
	TaskId    string `json:"task_id"`
	// ParentTaskId 发起方的**后台任务** id（子→孙派发时 = 那个子智能体的 task_id；
	// 空 = 主 Agent 直派）。宿主据此把这条「结果已入主会话」的通知**归属**到真正
	// 派发它的子智能体（而不是让它看起来像主会话自己的工作）。
	ParentTaskId string      `json:"parent_task_id,omitempty"`
	Name         string      `json:"name,omitempty"`   // 任务短标签（这个 agent 在干什么；空=工具任务）
	Status       string      `json:"status"`           // 已注入主会话的任务终态
	Result       string      `json:"result,omitempty"` // Markdown 正文（全量）
	Error        string      `json:"error,omitempty"`
	Usage        *core.Usage `json:"usage,omitempty"`
	Timestamp    time.Time   `json:"timestamp"`
	EventType    EventType   `json:"event_type"`
}

func (t *TaskResultDelivered) Type() EventType { return t.EventType }

// AgentUserMessage 有一条**投向子运行上下文的 user 消息**（用户/模型/孙任务），
// 在它被投入上下文的那一刻产生 —— 让子会话的转录里也能看到「谁对它说了什么」。
//
// ## 为什么必须有这个事件（用户 2026-10 的质疑）
//
// 用户原话：「子智能体发送消息，不能等同于主智能体吗？理论上就是不同的 session 管理，
// 只不过子智能体的 session 有父级的 sessionId 而已」。这个判断是对的：子运行有自己的
// 上下文、自己的转录、自己的历史；**用户对它说的话，就是它上下文里的一条 user 消息**，
// 和主会话里用户说的话没有语义差别。
//
// 在此之前它没有事件：agent_send（无论来自用户还是模型）只是往 Task.inbox 投一条
// core.Message，下一次 stop 轮被 Poll 消费进上下文 —— 宿主完全看不见。后果是
// 「我在子会话里发了一句话，屏幕上什么都不显示」，发完只能等它下一轮回应才知道送达。
//
// ## 谁产生它
//
// 两个来源，覆盖「一条 user 消息进入子运行上下文」的全部通道：
//  1. subagent 的 Poll —— 投递源汇合点（用户 agent_send / 模型 agent_send 工具 /
//     孙任务终态 task_result）。放在那一处而不是每个投递点上，才不会漏掉某条通道。
//  2. AgentLoop 在 **AgentStart 之后**为子运行补发的初始输入（Source=prompt）——
//     主智能体派给它的 Prompt。此前这条只进 checkpoint/journal、从未走事件流，
//     于是子会话转录的第一条 user 消息永久空缺（2026-11-04 用户报障）。
//     时机是硬约束：两侧 reducer 都只往**已存在的** agent 卡片追加 user 项
//     （Go view_reducer.applyAgentUserMessageLocked / 前端 appendAgentUser），
//     早于 AgentStart 发出会被静默丢弃。
//
// ## 归属锚
//
// TaskId 优先（后台子运行 = 任务 id，与 AgentStart.TaskId 同键），RunId 兜底
// （同步子智能体 in-loop 没有 task id，只有 run id —— 没有 RunId 就永远挂不上卡片）。
type AgentUserMessage struct {
	TaskId string `json:"task_id,omitempty"`
	// RunId 产生本条消息的**子运行** run id（TaskId 为空时的归属锚；也是幂等键：
	// 同一次运行的初始 prompt 只应有一条）。
	RunId string `json:"run_id,omitempty"`
	// Text 消息正文（多块内容拼接；图片等非文本块以占位说明表示）
	Text string `json:"text"`
	// Source 来源：prompt（主智能体派的初始 Prompt）/ user（用户在子会话里打字）/
	// child_task（孙任务终态结果投回本运行）。UI 用它在转录里区分「谁说的」。
	Source    string    `json:"source,omitempty"`
	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

// AgentUserMessage.Source 取值（单一事实源：产生方与消费方都引用这里）。
const (
	// AgentUserSourcePrompt 主智能体派给子运行的初始 Prompt（子运行开始时由
	// AgentLoop 在 AgentStart 之后补发）。
	AgentUserSourcePrompt = "prompt"
	// AgentUserSourceUser agent_send 投递的 user 文本（用户或模型发起，Message 层面不可区分）。
	AgentUserSourceUser = "user"
	// AgentUserSourceChildTask 孙任务终态结果回投（task_result 内容块）。
	AgentUserSourceChildTask = "child_task"
)

func (e *AgentUserMessage) Type() EventType { return e.EventType }
