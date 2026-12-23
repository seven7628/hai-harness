package events

import (
	"context"
	"errors"
	"github.com/seven7628/hai-harness/core"
	"time"
)

// Approver 工具执行前的人工确认接口（HITL）。
// 由运行层（RunOptions.Approver）注入工具上下文，engine 在工具轮执行前
// 统一收集需要审批的调用并逐个请求确认 —— 决策锚 = ToolCall.Id
// （调用级唯一；RequestId 是请求级，同轮多调用共享，不能做决策锚）。
//
// 注册先行语义：BeginApproval 先注册决策通道再发事件 —— 事件消费者收到
// ToolApprovalRequested 即可注入决策（Session.Approve），无「事件已发但
// 决策未注册」的竞态窗口。
type Approver interface {
	// BeginApproval 注册单个调用的决策通道并返回等待函数
	// （阻塞直到用户决策 / 超时（=拒绝）/ ctx 取消）。
	BeginApproval(call core.ToolCall) (wait func(ctx context.Context) (bool, error))
}

// ContextualApprover is an optional extension of Approver for implementations that
// need the run context while registering a request. The engine uses it when
// available; older Approver implementations keep the original API semantics.
type ContextualApprover interface {
	Approver
	BeginApprovalWithContext(ctx context.Context, call core.ToolCall) (wait func(context.Context) (bool, error), err error)
}

// 引擎 preApprove 用：实现方（如模式包装层）可覆盖「工具自声明 RequiresApproval」的现状路径——
// 使模式策略能强制审批不自声明的工具（如 manual 模式对 write/edit），或豁免自声明的工具
// （如 AllPass 对 bash）。未实现 = 回退工具自声明（现状）。
type ApprovalPolicy interface {
	// NeedsApproval 返回 true = 调用需经审批通道（引擎发起 ToolApprovalRequested 并经 BeginApproval 决策）；
	// false = 不发起审批（直接执行）。
	NeedsApproval(call core.ToolCall) bool
}

// ErrApprovalTimeout 审批等待窗口用尽（用户既没批准也没拒绝）。session 的审批等待器在
// 超时时返回它，engine 据此与「用户拒绝」区分措辞 —— 否则模型会把「人还没来得及看」
// 当成「被否决」（与 ask_user 超时同一条原则：超时后必须让 LLM 在上下文里知道「用户没填」）。
var ErrApprovalTimeout = errors.New("approval timed out with no decision from the user")

// ToolApprovalRequested 工具审批请求事件（UI 展示「谁要执行什么」，
// 用户经 Session.Approve(id, decision) 注入决策）。
type ToolApprovalRequested struct {
	RunId string `json:"run_id"` // 所属运行（事件自包含）
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string    `json:"agent_task_id,omitempty"`
	RequestId   string    `json:"request_id,omitempty"` // 关联请求（审计用，非决策锚）
	Id          string    `json:"id"`                   // 调用 id（决策锚：Session.Approve 按此匹配）
	Index       int64     `json:"index"`
	Name        string    `json:"name"`
	Arguments   string    `json:"arguments"`
	Timestamp   time.Time `json:"timestamp"`

	// ParentCallId / Depth 嵌套调用的来源标注（空/0 = 顶层调用）。
	// 存在意义：编排型工具（codemode）内部的第 N 个子调用要人确认时，UI 得能显示
	// 「这是某个脚本里的第 N 个调用在等你确认」，而不是一条来路不明的独立调用
	//（对齐设计文档 §16.2；归组渲染是宿主的事，引擎只负责带上来源）。
	ParentCallId string `json:"parent_call_id,omitempty"`
	Depth        int    `json:"depth,omitempty"`

	EventType EventType `json:"event_type"`
}

func (a *ToolApprovalRequested) Type() EventType { return a.EventType }

// ToolApprovalResolved 审批收口事件（03 §7.1）：与 ToolApprovalRequested 成对，
// 批准/拒绝/超时/取消都发一条，避免取消/超时后 UI 悬空审批卡。
type ToolApprovalResolved struct {
	RunId string `json:"run_id"` // 所属运行（事件自包含）
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string    `json:"agent_task_id,omitempty"`
	Id          string    `json:"id"`       // 调用 id（与 ToolApprovalRequested 同键）
	Name        string    `json:"name"`     // 工具名（便于消费方直接展示/审计）
	Decision    string    `json:"decision"` // approved | denied | timeout | cancelled
	Reason      string    `json:"reason,omitempty"`
	Timestamp   time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (a *ToolApprovalResolved) Type() EventType { return a.EventType }

// 审批决策取值（ToolApprovalResolved.Decision）。
const (
	ApprovalDecisionApproved  = "approved"
	ApprovalDecisionDenied    = "denied"
	ApprovalDecisionTimeout   = "timeout"
	ApprovalDecisionCancelled = "cancelled"
)

// ToolStart 工具执行开始。
type ToolStart struct {
	RequestId string `json:"request_id,omitempty"` // 发起该调用的请求（事件自包含）
	Index     int64  `json:"index"`
	Id        string `json:"id"`
	Name      string `json:"name"`
	RunId     string `json:"run_id,omitempty"` // 所属运行（事件自包含：主/子 agent 并发工具归属）
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string    `json:"agent_task_id,omitempty"`
	Timestamp   time.Time `json:"timestamp"` // 开始时间（与 ToolResponse.Timestamp 差即工具耗时）

	// Arguments 实际执行的参数 JSON（UI 展示「传了什么」；PreToolUse 改写后，
	// 与 ToolResponse.Arguments 同语义）。历史 ToolCall 保留原参（审计）。
	Arguments string `json:"arguments,omitempty"`

	// TaskId 本次调用对应的工具任务 id（tooltask-<seq>）：前端据此把工具行关联到后台任务
	//（promote 时经 task_id 定位；占位结果 {task_id,status:"running"} 回写历史同源）。
	TaskId string `json:"task_id,omitempty"`

	// ParentCallId 发起本次调用的外层工具调用 id；空 = 顶层调用。
	// 编排型工具（codemode）的子调用经 tools.ExecuteOne 执行时填充，
	// 供消费方按父归组渲染成嵌套结构（对齐 pi 的 parentToolCallId）。
	ParentCallId string `json:"parent_call_id,omitempty"`

	// Depth 嵌套深度（顶层 = 0）。与 core.NestedMaxDepth 配套。
	Depth int `json:"depth,omitempty"`

	EventType EventType `json:"event_type"`
}

func (l *ToolStart) Type() EventType {
	return l.EventType
}

// TaskPromoted 运行中的工具/同步子 agent 已被摘离为后台任务（promote 成功时发出）。
// 前端据此把该工具行/子 agent 卡切换为"后台任务"态，并展示"移到后台"已生效。
// SessionId 由宿主注入（SDK 事件自包含 run_id，SessionId 属宿主路由键——bridge emit 时补写）。
type TaskPromoted struct {
	SessionId string    `json:"session_id"`
	TaskId    string    `json:"task_id"`
	Kind      string    `json:"kind"` // "tool" | "subagent"（同步子 agent 摘离也走引擎层 = "tool"）
	Name      string    `json:"name"` // 工具名
	Timestamp time.Time `json:"timestamp"`
	// Process 这次「后台任务」其实是一个**常驻进程**（bash run_in_background），
	// 不是被摘离、稍后会回传结果的工具调用。区别对前端是必须的：
	//   - 工具调用：tool_run_end 到达 = 任务完成；
	//   - 进程：tool_run_end 只表示「启动调用返回了」，进程还在跑，任务要等到
	//     进程退出后的 TaskEnd；因此不能因为 tool_run_end 就把卡片收敛成 completed。
	// 进程任务没有可取消的执行 ctx，停止入口由工具侧（kill pid）负责，UI 不显示停止按钮。
	Process bool `json:"process,omitempty"`

	EventType EventType `json:"event_type"`
}

func (t *TaskPromoted) Type() EventType {
	return t.EventType
}

// ToolResponse 工具执行结果（含错误）。
type ToolResponse struct {
	RequestId string `json:"request_id,omitempty"`
	Index     int64  `json:"index"`
	Id        string `json:"id"`
	Name      string `json:"name"`
	RunId     string `json:"run_id,omitempty"` // 所属运行（事件自包含：主/子 agent 并发工具归属）
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string `json:"agent_task_id,omitempty"`
	// Arguments 实际执行的参数 JSON（PreToolUse 改写后；历史 ToolCall 保留原参——
	// 审计「实际执行了什么」经此字段，见 agents/hooks.go）
	Arguments  string    `json:"arguments,omitempty"`
	Result     string    `json:"result"`
	IsError    bool      `json:"is_error"`
	ErrorCode  string    `json:"error_code,omitempty"`
	Changed    string    `json:"changed,omitempty"`
	Retryable  bool      `json:"retryable,omitempty"`
	NextAction string    `json:"next_action,omitempty"`
	Recovery   string    `json:"recovery,omitempty"`
	Timestamp  time.Time `json:"timestamp"` // 结束时间

	// Diff 本次执行对文件的变更（**实现了 ToolDiffProvider 的工具**产出：write/edit 类，
	// 文件工具；事件层携带供宿主渲染 +/- 变更，不进入 LLM 上下文）。
	// 信息源头原则：工具持有旧/新内容，见 core.FileDiff。
	Diff *core.FileDiff `json:"diff,omitempty"`

	// Images 本次结果携带的图片内容块（read_file 读图 / 截图 / MCP image 内容；
	// ToolImageProvider 产出）。双通道语义与 Diff 不同：**会进 LLM 上下文**
	//（AgentLoop 构造 tool 消息时并入 Blocks），此处随事件发给宿主只为
	// UI 直显（data URL 当 <img src>）与恢复重放——宿主可忽略不渲染。
	Images []core.Content `json:"images,omitempty"`

	// Media 本次结果携带的**媒体引用块**（image_gen 等经 tools.MediaSink 产出；
	// 块里只有 MediaRef + Placeholder + Wire，**没有字节**——字节在 media.Store）。
	//
	// 与 Images 并列而不是复用：Images 是内联 data URL（旧路径，字节随事件落盘），
	// Media 是引用（新路径，事件/checkpoint 只带 sha）。消费方按此渲染生成结果，
	// 或在恢复时按 ref 向 media.Store 解析路径（`hai-media://`）。
	Media []core.Content `json:"media,omitempty"`

	// Usage 本次执行的用量（子 agent 类工具回传子运行用量，含成本）。
	// 后台任务（promoted 工具 / 异步子 agent）另经 TaskEnd.Usage 与
	// TaskResultDelivered.Usage 回传——同源 Usage，宿主可按可用通道取其一。
	Usage *core.Usage `json:"usage,omitempty"`

	// Exec 命令类工具（bash 等）的执行结局（退出码/超时/取消）。存在意义：把「失败/
	// 超时/取消」从结果文本升级为结构化信号（UI 红色标记 / 指标聚合），Result 仍保留完整输出。
	Exec *core.ExecStatus `json:"exec,omitempty"`

	// ParentCallId 发起本次调用的外层工具调用 id；空 = 顶层调用。
	// 语义同 ToolStart.ParentCallId。
	ParentCallId string `json:"parent_call_id,omitempty"`

	// Depth 嵌套深度（顶层 = 0）。
	Depth int `json:"depth,omitempty"`

	// NestedCalls 本次调用内部发生的嵌套调用的有界摘要（仅编排型工具填充）。
	// 消费方：UI 展开、TUI 归组渲染、HTML 导出。宿主可忽略。
	//
	// 与 Usage 的分工：Usage 是**聚合**后的总量（供计费），
	// NestedCalls 是**逐条**明细（供展示）。两者同源于 core.NestedRecorder。
	NestedCalls []core.NestedCallRecord `json:"nested_calls,omitempty"`

	// HostOps 本次调用内部发起的宿主保留操作计数（仅编排型工具填充，普通工具恒 nil）。
	// 保留操作（codemode 的 searchTools/describeTool）不是工具调用，故不进 NestedCalls
	// —— 纯检索脚本的 NestedCalls 恒为空，宿主只能靠这里的计数区分「检索」与「执行」。
	// 消费方：宿主渲染工具行的 Codemode Search / Execute 档位。宿主可忽略。
	//
	// 指针 + omitempty 与上面的 Exec 同款：struct 值的 omitempty 不生效，会让每个工具
	// 事件都多出一个 `"host_ops":{}`（全是普通工具的噪声）。
	HostOps *core.HostOps `json:"host_ops,omitempty"`

	// Todos 本次调用结束时**发出该调用的运行自己**的待办清单快照。两种来源：
	//   - 本次调用就是 todo_*（模型直呼）；
	//   - 本次是编排调用（codemode）且脚本里跑过 todo_*：嵌套调用不发工具事件，
	//     快照由外层响应代发，否则脚本改过的清单到不了宿主（待办面板停在执行前）。
	// 其他工具恒 nil。子 agent 的 todo_add 带的是子 agent 那份独立清单 —— 宿主要
	// 按 run 归属落档，不能一律读会话级 store（否则子 agent 的 TODO 会显示成主会话的）。
	Todos []TodoSnapshot `json:"todos,omitempty"`

	EventType EventType `json:"event_type"`
}

func (l *ToolResponse) Type() EventType {
	return l.EventType
}

// ToolOutput 工具**运行中**的输出尾部（客户端「tail -f」用，**不进模型上下文**）。
//
// 与 ToolResponse.Result 的分工是刻意的：
//   - Result 是**最终结果**（引擎截断 + 必要时落盘），模型下一次请求才会看到；
//   - ToolOutput 只是**围观窗口**：客户端拿到后**替换**自己手里的尾巴（不是追加），
//     于是重复投递、乱序、中途丢帧都不影响正确性；一帧都没收到也不影响任何结论
//     （最终结论永远来自 ToolResponse）。
//
// 所以这个事件是**纯展示层**的：不进 Messages、不进用量、不进 checkpoint、不落盘。
// 谁想把它塞进上下文，先回答「为什么模型需要看一个还在跑的命令的中间输出」。
type ToolOutput struct {
	RunId string `json:"run_id,omitempty"`
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string `json:"agent_task_id,omitempty"`
	Id          string `json:"id"` // 所属工具调用 id（客户端据此把尾巴挂到那一行）
	// Seq 同一调用的帧号（1 起、单调递增）。客户端「更大才采纳」，用来丢弃乱序/重复。
	Seq int64 `json:"seq"`
	// Tail 最近的输出窗口（**替换**语义）。空 = 目前还没有输出。
	// 长度由发射方按 maxOutputTailBytes 自限 —— 事件里不放整份输出。
	Tail string `json:"tail,omitempty"`
	// TotalBytes 到目前为止累计输出的字节数：Tail 只留窗口，这个数仍是真值
	// （客户端用它显示「已输出 1.2 MB」，人一眼知道跑了多少东西）。
	TotalBytes int64 `json:"total_bytes,omitempty"`
	// Truncated Tail 是否只是尾部窗口（= 更早的输出没含在 Tail 里）。
	Truncated bool `json:"truncated,omitempty"`

	Timestamp time.Time `json:"timestamp"`
	EventType EventType `json:"event_type"`
}

func (o *ToolOutput) Type() EventType { return o.EventType }
