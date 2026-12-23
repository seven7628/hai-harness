package events

import (
	"github.com/seven7628/hai-harness/core"
	"time"
)

// LLMStart 一次模型调用开始（与 LLMEnd 对称的调用级标识）。
type LLMStart struct {
	RunId string `json:"run_id,omitempty"` // 所属运行（事件自包含，多运行区分归属）
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string `json:"agent_task_id,omitempty"`
	// ResponseId 逻辑 LLM 轮次锚（跨 provider attempt 稳定）；RequestId 仍标识单次 attempt。
	ResponseId string    `json:"response_id,omitempty"`
	Model      string    `json:"model"`
	RequestId  string    `json:"request_id,omitempty"`
	Timestamp  time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (l *LLMStart) Type() EventType {
	return l.EventType
}

// LLMEnd 单次模型调用结束（一次 Run 可有多个）：该轮回复/思考/工具调用/用量。
type LLMEnd struct {
	RunId string `json:"run_id,omitempty"` // 所属运行（事件自包含）
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string `json:"agent_task_id,omitempty"`
	// ResponseId 逻辑 LLM 轮次锚（跨 attempt 稳定）。
	ResponseId string          `json:"response_id,omitempty"`
	Content    string          `json:"content"`
	Reasoning  string          `json:"reasoning"`
	ToolCalls  []core.ToolCall `json:"tool_calls"`

	FinishReason core.FinishReason `json:"finish_reason"`

	Usage *core.Usage `json:"usage"`

	// TTFTMs 这次调用的首字耗时（LLMStart → 第一个**任意**增量：正文 / 思考 /
	// 工具调用参数）。为什么必须由 harness 给（用户 2026-11 报障）：工具调用轮没有
	// 正文/思考 chunk（增量不透传），客户端只看到 llm_end —— 那一轮的首字永远缺一段，
	// 轮尾账的「平均 TTFT」于是只覆盖了最后那条回答，报出来的是单条的数。
	// 0 = 没观测到首字（首字超时 / 被中断），如实缺省，不编。
	TTFTMs int64 `json:"ttft_ms,omitempty"`

	// 单次调用级标识（与运行级 AgentEnd 区分）
	Model     string    `json:"model"`
	RequestId string    `json:"request_id,omitempty"`
	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (l *LLMEnd) Type() EventType {
	return l.EventType
}

// LLMError 一次 LLM 调用尝试失败；WillRetry 表示是否还会自动重试。
// Attempt 语义（2026-09-18 明确，防误读）：**已经失败的那一次**是第 Attempt 次，
// 不是「正在重试第几轮」—— 失败后进入退避与下一次尝试，期间前端展示的仍是本事件
// 的 Attempt（故文案统一改为「第 N/M 次失败 → 重试第 N+1/M 次」，配合 MaxAttempts
// 让用户看见进度总量，而不是像卡在「重试 1」）。
// RetryDelayMs 是本次失败后到下次尝试的退避等待时长（毫秒）；最后一次失败（不重试）为 0。
// ErrorKind 是错误分类标签（provider.ClassifyError，取消类由 agents 层按 abort 标志细分）：
// rate_limit / permanent / canceled / aborted / generic / context_exceeded / upstream_unavailable
// —— 前端据此区分"上下文超限（需缩小范围/压缩）"、"上游侧瞬时故障（重试耗尽后归因供应商）"、
// "用户主动中断（aborted，非失败）"、"系统取消（canceled）"等专门提示。
// canceled 与 aborted 都是 context.Canceled 且都不重试，区别只在**谁取消的**（见
// provider.ErrorKindAborted 注释）：文案必须不同，否则一次都没重试却显示「重试已耗尽」。
type LLMError struct {
	RunId string `json:"run_id"` // 所属运行（事件自包含）
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。语义与理由见 events/agentlabel.go。
	AgentTaskId string `json:"agent_task_id,omitempty"`
	// ResponseId 逻辑 LLM 轮次锚（跨 attempt 稳定）。
	ResponseId string `json:"response_id,omitempty"`
	Model      string `json:"model,omitempty"` // 失败的那次调用用的模型（metrics 归因/展示用）
	// RequestId 失败 attempt 的请求 id —— provider 在 LLMStart 里给的那个（首字节之前
	// 就失败/取消时为空，如连接失败、首字超时）。用途：把这次失败**精确归到那一轮**。
	//
	// 为什么必须有：同一个 run 内 LLM 调用严格串行，但重试会开新的 request id。没有它时
	// 下游只能靠「同 run 里唯一活着的那格」去猜（view_reducer 的 reqState 回收就是这么写
	// 的），迟到事件按 request_id 命中错误的结算锚。有它之后 reqState 可以精确删除。
	RequestId   string `json:"request_id,omitempty"`
	Message     string `json:"message"`
	Attempt     int    `json:"attempt"`                // 第几次尝试（1-based）
	MaxAttempts int    `json:"max_attempts,omitempty"` // 本次运行的总尝试次数上限（含首次）。UI 据此显示「第 N/M 次」
	WillRetry   bool   `json:"will_retry"`             // 是否还有重试机会
	// PartialOutput 失败前是否已经产出过语义增量（正文 / 思考 / 工具参数）。
	// true 时宿主**不会**自动重试：重试会丢弃已生成内容并重发整份 prompt。
	// 前端据此把「重试」留给用户决定，而不是显示「正在自动重试」。
	PartialOutput bool   `json:"partial_output,omitempty"`
	RetryDelayMs  int64  `json:"retry_delay_ms,omitempty"` // 本次失败后的退避等待（ms）
	ErrorKind     string `json:"error_kind,omitempty"`     // 错误分类标签（context_exceeded 等）

	// Usage 本次失败尝试**已经产生**的用量（含成本 µUSD；nil = 上游未回 usage 或失败在
	// 首字节之前）。语义（2026-09-23 决策「失败尝试也要记账」）：**每次尝试各自记账一次**
	// —— 失败尝试的用量走本字段，成功那次的用量走 LLMEnd.Usage，两者相加 = 本轮真实花费，
	// 不重复计。用途：会话成本累计、metrics（Kind=attempt_failed，重试浪费）、重试块展示。
	Usage *core.Usage `json:"usage,omitempty"`

	// Timestamp 本次失败时刻。trace 链路（docs/TRACE_CHAIN_REDESIGN.md）据此把重试
	// 徽章钉在时间轴上（挂在所属 run 的 llm span 上）。
	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (l *LLMError) Type() EventType {
	return l.EventType
}

// LLMCancelled 逻辑 LLM 轮次的取消终态（Response 级事实，不是失败）。
//
// 与 LLMError{error_kind:"aborted"/"canceled"} 并存：后者保留为 attempt 级记录，
// 本事件是该 Response 的唯一取消终态，携带取消时已生成的全文（content/reasoning）
// 与本次 attempt 已产生的用量（usage?），供 Speech/Voice/Ledger 作为 Generated 权威来源。
// 不写回 Messages（下一轮是否追加由 ContextManager 策略决定，02 §2.5）。
// 每个 LLMStart 之后必须有且仅有一个 Response 终态（LLMEnd / 最终 LLMError / LLMCancelled）。
type LLMCancelled struct {
	RunId       string `json:"run_id"` // 所属运行（事件自包含）
	AgentTaskId string `json:"agent_task_id,omitempty"`
	RequestId   string `json:"request_id,omitempty"` // 被取消的那次 attempt（空 = 退避等待中取消）
	ResponseId  string `json:"response_id,omitempty"`
	// Reason 取消归因（user_barge_in/user_stop/session_shutdown/parent_cancel/other）。
	Reason    string      `json:"reason,omitempty"`
	Content   string      `json:"content"`
	Reasoning string      `json:"reasoning"`
	Usage     *core.Usage `json:"usage,omitempty"`
	Timestamp time.Time   `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (l *LLMCancelled) Type() EventType {
	return l.EventType
}
