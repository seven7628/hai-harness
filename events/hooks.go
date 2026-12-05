package events

import (
	"context"
	"github.com/seven7628/hai-harness/core"
	"time"
)

// 工具/压缩钩子（Hooks 拦截）：给产品三个内核拦截/注入点。
//
// 类型定义在 events 包而非 agents 包的原因：ToolContext.Hooks 是子 agent
// hooks 继承通道，ToolContext 在 events 包；而 agents 依赖 events（依赖方向
// 单向）。若类型定义在 agents，ToolContext 引用它们会形成 events→agents 循环
// 依赖（tools→events 已存在，events 不能反向）。故类型下沉到 events，
// agents 的 RunOptions 直接引用（PreToolUse events.PreToolUseHook）。
//
// 与 PLAN 差异：PreToolUseContext 不含 tools.Tool 字段（同上循环依赖原因）——
// hook 按 Call.Name 识别工具即可，需要工具实例的场景产品可在回调内自建查表。

// ToolDecision PreToolUse 的决策：放行 / 拒绝执行。
type ToolDecision int

const (
	ToolDecisionAllow ToolDecision = iota
	ToolDecisionBlock              // 拒绝执行，IsError 结果回传 LLM（与模式 block 同构）
)

// PreToolUseContext PreToolUse 回调入参：原始调用与原始参数 JSON。
type PreToolUseContext struct {
	Call      core.ToolCall
	Arguments string // 原始参数 JSON（= Call.Arguments，显式冗余便于 hook 区分改写前后）
}

// PreToolUseResult PreToolUse 回调返回值：
//   - Allow + UpdatedArguments 非空 → 用改写后的参数执行（历史 ToolCall 保留原参，
//     审计经 ToolResponse.Arguments 查实际执行参数）；
//   - Block → 不执行，Reason 作为 IsError 结果回传 LLM。
type PreToolUseResult struct {
	Decision         ToolDecision
	UpdatedArguments string // 空 = 不改写
	Reason           string // block 时进 LLM 可见结果
	// AdditionalContext 非空 → 追加到该工具的结果文本（v2，2026-12）。
	// 阻断时追加到拒绝原因；执行后追加到工具结果 —— 模型下一轮能看到，
	// 与 Claude 的 PreToolUse additionalContext 语义对齐。
	AdditionalContext string
}

// PermissionDecision PermissionRequest 的结论：Ask = 回落人工审批（默认）。
type PermissionDecision int

const (
	PermissionAsk PermissionDecision = iota
	PermissionAllow
	PermissionDeny
)

// PermissionRequestContext 工具即将进入人工审批通道时的上下文。
// 只有模式/工具策略判定为「需要审批」时才会派发；Auto/AllowTool 拒绝不派发。
type PermissionRequestContext struct {
	RunId     string
	CallId    string
	ToolName  string
	Arguments string
}

// PermissionRequestResult hook 的结论。Ask = 不替人做决定，走原人工审批流程；
// Deny 时 Reason 进入模型可见的拒绝结果。
type PermissionRequestResult struct {
	Decision PermissionDecision
	Reason   string
}

// PermissionRequestHook 审批前决策回调（同步；async 不允许）。
type PermissionRequestHook func(ctx context.Context, pc PermissionRequestContext) PermissionRequestResult

// PermissionDeniedContext 一次审批被拒绝（hook deny / 模式硬拒绝 / 用户拒绝）。
// 超时/abort 不是「拒绝」，不派发。
type PermissionDeniedContext struct {
	RunId     string
	CallId    string
	ToolName  string
	Arguments string
	Reason    string
}

// PermissionDeniedHook 拒绝后的观测回调；输出忽略。
type PermissionDeniedHook func(ctx context.Context, pc PermissionDeniedContext)

// DecidedApprover 可选审批协议：注册审批时直接给出决定（无需等人）。
// engine 看到 decided=true 时不再发 ToolApprovalRequested —— 事件语义是「在等人」，
// 自动决策不是等待。现有 Approver 实现不需要改。
type DecidedApprover interface {
	BeginApprovalDecided(ctx context.Context, call core.ToolCall) (
		wait func(context.Context) (bool, error), decided bool, err error)
}

// ApprovalDeniedError 带原因的拒绝：engine 把 reason 放进模型可见的工具结果，
// 而不是统一的 "user rejected"。
type ApprovalDeniedError struct{ Reason string }

func (e *ApprovalDeniedError) Error() string {
	if e == nil || e.Reason == "" {
		return "approval denied"
	}
	return e.Reason
}

// ToolRunResult PostToolBatch 入参：批内每个工具的收敛结果。
type ToolRunResult struct {
	Name    string
	CallID  string
	IsError bool
	Result  string
}

// PreToolUseHook 工具执行前回调（模式过滤后、审批前执行；串行、顺序 = 调用顺序）。
type PreToolUseHook func(ctx context.Context, pc PreToolUseContext) PreToolUseResult

// PostToolUseContext PostToolUse 回调入参：已执行的调用 + 原始参数 + 结果文本。
type PostToolUseContext struct {
	Call      core.ToolCall
	Arguments string // 实际执行参数 JSON（PreToolUse 改写后）
	Result    string // 工具结果文本
	IsError   bool
}

// PostToolUseResult PostToolUse 回调返回值：
//   - AdditionalContext 非空 → 追加到该工具结果文本之后（模型下一轮可见）；
//   - ReplaceResult 非空 → **替换**结果文本（谨慎使用，用于脱敏/裁剪等场景）。
type PostToolUseResult struct {
	AdditionalContext string
	ReplaceResult     string
}

// PostToolUseHook 每个工具结果落定后回调（逐工具粒度，非批量）。
// Graft 的 blast radius 就挂在这里：编辑类工具执行后立刻回注"谁依赖这个文件"。
type PostToolUseHook func(ctx context.Context, pc PostToolUseContext) PostToolUseResult

// StopContext Stop 回调入参（收尾门控点：截断判定之前；LastAssistant 可能为空）。
type StopContext struct {
	RunId         string
	LastAssistant string // 本轮最终文本（可能为空）
	Iteration     int64
}

// StopResult Stop 回调返回值：Continue=true → 不要结束本轮（调用方计数并设上限，防死循环）。
type StopResult struct {
	Continue bool
	Reason   string // 作为提醒文本注入下一轮
}

// StopHook 收尾回调：自然收尾与截断轮都会触发（截断轮 LastAssistant 可能为空）；
// abort / ctx 取消 / 更早的出错路径不触发。
type StopHook func(ctx context.Context, sc StopContext) StopResult

// SessionStartContext 会话开始回调入参。
type SessionStartContext struct {
	SessionId string
	Cwd       string
	Source    string // startup | resume | clear | compact
}

// SessionStartHook 会话开始回调；返回注入 system 层的文本（空串 = 不注入）。
type SessionStartHook func(ctx context.Context, sc SessionStartContext) string

// UserPromptSubmitContext 用户提交提示词回调入参。
type UserPromptSubmitContext struct {
	SessionId string
	Cwd       string
	Prompt    string
}

// UserPromptSubmitResult 用户提交提示词回调返回值：
//   - AdditionalContext → 追加到本轮 user 消息（每轮都是"新鲜全价输入"，故应只放定位符）；
//   - Block=true → 拒绝该输入（Reason 回传给用户/模型，本轮不运行）。
type UserPromptSubmitResult struct {
	AdditionalContext string
	Block             bool
	Reason            string
}

// UserPromptSubmitHook 用户提交提示词回调（每轮用户输入触发一次）。
type UserPromptSubmitHook func(ctx context.Context, up UserPromptSubmitContext) UserPromptSubmitResult

// PostToolUseFailureHook 工具失败后回调（IsError=true）。注入串追加到失败结果，
// 模型下一轮能看到「为什么失败 / 换哪条路」；不能改变控制流。
type PostToolUseFailureHook func(ctx context.Context, pc PostToolUseContext) PostToolUseResult

// StopFailureContext 一轮因 API/模型错误收尾（abort 不派发）。
type StopFailureContext struct {
	RunId         string
	Error         string // 分类后的 kind（rate_limit / upstream_unavailable / …）
	ErrorDetails  string // 原始错误文本
	LastAssistant string
}

// StopFailureHook 运行失败回调；输出被忽略（用于告警/清理/日志）。
type StopFailureHook func(ctx context.Context, sc StopFailureContext)

// SessionEndContext 会话关闭。
type SessionEndContext struct {
	SessionId string
	Cwd       string
	Reason    string // other（当前唯一映射）；对齐 Claude 的 clear/resume/logout 等
}

// SessionEndHook 会话结束回调；输出忽略，必须快速完成。
type SessionEndHook func(ctx context.Context, sc SessionEndContext)

// PostCompactContext 压缩成功后。
type PostCompactContext struct {
	RunId          string
	Trigger        string // manual | auto
	CompactSummary string
}

// PostCompactHook 压缩完成回调；输出忽略（用于观测/外部索引重建）。
type PostCompactHook func(ctx context.Context, sc PostCompactContext)

// NotificationContext 宿主准备向用户发通知（审批/提问）。
type NotificationContext struct {
	SessionId string
	Cwd       string
	Type      string // permission_prompt | agent_needs_input | …
	Title     string
	Message   string
}

// NotificationHook 通知回调；强制异步执行（见 hooks.Anchor.ForceAsync），输出忽略。
type NotificationHook func(ctx context.Context, nc NotificationContext)

// TaskCreatedContext 后台子 agent 任务创建前（仅后台 SubAgent 任务；不碰 TODO）。
type TaskCreatedContext struct {
	TaskId          string
	TaskSubject     string
	TaskDescription string
}

// TaskCreatedResult 返回 Block=true 取消创建（任务不会启动，模型收到 Reason）。
type TaskCreatedResult struct {
	Block  bool
	Reason string
}

// TaskCreatedHook 子 agent 任务创建前回调；仅后台 SubAgent 任务派发。
type TaskCreatedHook func(ctx context.Context, tc TaskCreatedContext) TaskCreatedResult

// TaskCompletedContext 后台子 agent 任务完成、交付前。
type TaskCompletedContext struct {
	TaskId          string
	TaskSubject     string
	TaskDescription string
	Status          string
	Result          string
	Error           string
}

// TaskCompletedResult 返回 Block=true 拒绝交付：任务终态转为 failed，Reason 回传父会话。
type TaskCompletedResult struct {
	Block  bool
	Reason string
}

// TaskCompletedHook 子 agent 任务完成前回调；仅后台 SubAgent 任务派发。
type TaskCompletedHook func(ctx context.Context, tc TaskCompletedContext) TaskCompletedResult

// UserPromptExpansionContext 用户命令展开前（/compact、/skills、自定义命令等）。
type UserPromptExpansionContext struct {
	RunId         string
	CommandName   string // 不含前导 /
	CommandArgs   string
	CommandSource string // builtin | custom | skill
}

// UserPromptExpansionResult 返回 Block=true 取消展开，Reason 作为 CommandResult 错误展示。
type UserPromptExpansionResult struct {
	Block  bool
	Reason string
}

// UserPromptExpansionHook 命令展开前回调；仅主智能体（命令由 Session 执行）。
type UserPromptExpansionHook func(ctx context.Context, ec UserPromptExpansionContext) UserPromptExpansionResult

// FileChangedContext 被 watch 的 workspace 文件发生变更。
type FileChangedContext struct {
	Path  string // 绝对路径
	Event string // change | add | unlink
}

// FileChangedHook 文件变更回调；强制异步、输出忽略。
type FileChangedHook func(ctx context.Context, fc FileChangedContext)

// PostToolBatchHook 工具批执行后回调；返回 true = 策略性终止本轮运行
// （AgentEnd finishReason=stop，非失败——与 ac.Abort 的 abort 语义区分）。
type PostToolBatchHook func(ctx context.Context, results []ToolRunResult) bool

// PreCompactHook 压缩前回调：返回的字符串注入压缩输入（摘要 LLM 可见、压缩输出不含），
// 用于保留关键上下文防丢失（CC/Cline/OpenClaw 三家共识点）。
type PreCompactHook func(ctx context.Context) string

// ToolHooks 内核钩子的聚合（ToolContext.Hooks 字段 + 子 agent 继承通道）。
//
// 扩展（2026-09-20，hooks 能力）：新增 PostToolUse / Stop / SessionStart / UserPromptSubmit
// 四个钩子，供"外部命令 hook"（hooks 包）与其它产品侧拦截使用。原有三个字段语义不变，
// 新增字段为 nil 时行为与扩展前完全一致（向后兼容）。
type ToolHooks struct {
	PreToolUse    PreToolUseHook
	PostToolBatch PostToolBatchHook
	PreCompact    PreCompactHook

	// 以下四个为 hooks 能力扩展（nil = 不启用）
	PostToolUse      PostToolUseHook
	Stop             StopHook
	SessionStart     SessionStartHook
	UserPromptSubmit UserPromptSubmitHook

	// v3（2026-12）重要事件扩展（nil = 不启用）。PostToolUseFailure/PostCompact
	// 在主运行内派发；StopFailure/SessionEnd 由 Session 自己派发；Notification
	// 由 Session.emit 在审批/提问时触发（强制异步）。
	PostToolUseFailure PostToolUseFailureHook
	StopFailure        StopFailureHook
	SessionEnd         SessionEndHook
	PostCompact        PostCompactHook
	Notification       NotificationHook

	// v4（2026-12）审批闸门与任务/命令/文件事件。
	PermissionRequest   PermissionRequestHook
	PermissionDenied    PermissionDeniedHook
	TaskCreated         TaskCreatedHook
	TaskCompleted       TaskCompletedHook
	UserPromptExpansion UserPromptExpansionHook
	FileChanged         FileChangedHook
	// FileWatchNames 返回 FileChanged 需要监听的文件（相对/绝对路径，`|` 已拆开）。
	// 宿主（Session）据此建立 fsnotify；nil/空 = 不监听。配置热替换后调用方应重新取。
	FileWatchNames func() []string
}

// ToolHookWarning hook 异常警告事件（回调 panic、改写参数非法 JSON 等——
// 按安全默认处理不 kill 运行，异常经事件暴露供审计）。
type ToolHookWarning struct {
	RunId string `json:"run_id,omitempty"`
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string    `json:"agent_task_id,omitempty"`
	Name        string    `json:"name,omitempty"` // 上下文（工具名 / hook 名）
	Message     string    `json:"message"`
	Timestamp   time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (w *ToolHookWarning) Type() EventType { return w.EventType }

// ── hook 执行可观测性（v2，2026-12）────────────────────────────────────────
//
// 为什么单独建事件而不是塞进 ToolHookWarning：
//   - ToolHookWarning 是**异常**通道（未信任、panic、非法输出），不是进度/统计；
//   - 一次派发可能并行多个 handler，需要 DispatchId 才能把「等待墙钟」与
//     「每条 handler 的耗时」分开，避免并行时重复计算。
//
// 事件契约变更（公开）：新增 3 个 EventType —— 所有消费者（view_reducer、
// checkpoint 解码、前端 store）必须同步；旧客户端忽略未知事件（无 default 分支）。

// HookRunStart 一条 handler 开始执行。
//
// 只在超过 announce 阈值（默认 200ms）仍未结束时发：短 hook 不闪 UI。
// CallId/ToolName 用于把 Pre/PostToolUse 归属到具体工具行；异步 hook 也有
// （结果回来时按同一组键归属）。
type HookRunStart struct {
	RunId       string `json:"run_id,omitempty"`
	AgentTaskId string `json:"agent_task_id,omitempty"`
	// DispatchId 一次派发的 id：同一事件的多个 handler 共用一个。
	DispatchId string `json:"dispatch_id,omitempty"`

	Event    string `json:"event"`          // PreToolUse / PostToolUse / …
	Name     string `json:"name,omitempty"` // handler 名 / 命令首行
	ToolName string `json:"tool_name,omitempty"`
	CallId   string `json:"call_id,omitempty"`
	// StatusMessage 配置里的 statusMessage（UI 的运行中文案）；空 = 用 Name。
	StatusMessage string `json:"status_message,omitempty"`

	TimeoutMs int64 `json:"timeout_ms,omitempty"`
	ConfigRev int64 `json:"config_rev,omitempty"`
	Async     bool  `json:"async,omitempty"`

	StartedAt time.Time `json:"started_at"`
	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (e *HookRunStart) Type() EventType { return e.EventType }

// HookRunEnd 一条 handler 结束（成功也发：统计需要）。
type HookRunEnd struct {
	RunId       string `json:"run_id,omitempty"`
	AgentTaskId string `json:"agent_task_id,omitempty"`
	DispatchId  string `json:"dispatch_id,omitempty"`

	Event    string `json:"event"`
	Name     string `json:"name,omitempty"`
	ToolName string `json:"tool_name,omitempty"`
	CallId   string `json:"call_id,omitempty"`

	// Status 与 hooks.HookRun.Status 同口径；额外有 cancelled / dropped_queue_full。
	Status   string `json:"status"`
	ExitCode int    `json:"exit_code,omitempty"`

	// DurationMs 本条 handler 的墙钟。
	DurationMs int64 `json:"duration_ms"`
	// DispatchWallMs 本次派发真正阻塞 agent 的时间（并行 handler 不重复计）。
	// 同一个 DispatchId 的多个 end 事件带同一个值，消费方按 DispatchId 去重累加。
	DispatchWallMs int64 `json:"dispatch_wall_ms,omitempty"`

	InjectedBytes int    `json:"injected_bytes,omitempty"`
	SideEffect    string `json:"side_effect,omitempty"` // context | input | output
	TimedOut      bool   `json:"timed_out,omitempty"`
	Async         bool   `json:"async,omitempty"`
	ConfigRev     int64  `json:"config_rev,omitempty"`

	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (e *HookRunEnd) Type() EventType { return e.EventType }

// HookResult 异步 hook 结果的投递状态。
//
// Phase:
//   - queued    结果已进会话收件箱（等下一轮/下一回合）
//   - delivered 已被运行消费（模型下一次请求就能看到）
//   - dropped   会话关闭 / 队列满 / 无正文，未投递（Reason 说明）
//   - notify    仅提示（deliver=none 的失败/超时、慢 hook），不注入
type HookResult struct {
	Phase       string `json:"phase"`
	SessionId   string `json:"session_id,omitempty"`
	RunId       string `json:"run_id,omitempty"`
	AgentTaskId string `json:"agent_task_id,omitempty"`
	Event       string `json:"event,omitempty"`
	Name        string `json:"name,omitempty"`
	Status      string `json:"status,omitempty"`
	Deliver     string `json:"deliver,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	Bytes       int    `json:"bytes,omitempty"`
	Reason      string `json:"reason,omitempty"`

	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (e *HookResult) Type() EventType { return e.EventType }
