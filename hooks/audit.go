package hooks

import (
	"encoding/json"
	"fmt"
	"time"
)

// HookRun 一次 handler 执行的记录（规范 §6 审计）。
//
// 字段集在 v2（2026-12）扩成「执行 + 归属 + 可观测」三组：
//   - 归属：RunID / CallID / ToolName / AgentTaskID / DispatchID；
//   - 可观测：DurationMs（本条）/ DispatchWallMs（本次派发阻塞 agent 的墙钟，
//     并行 handler 不重复计）/ StatusMessage / ConfigRev；
//   - 执行：Status / ExitCode / TimedOut / Async / SideEffect / InjectedBytes。
//
// JSON tag 从 v2 起显式 snake_case（journal 是给面板/命令行读的契约，不再靠
// Go 字段名兜底）。旧 journal 行仍可解（缺字段 = 零值）。
type HookRun struct {
	Event         Event  `json:"event"`
	Name          string `json:"name,omitempty"`
	Command       string `json:"command,omitempty"`
	Scope         string `json:"scope,omitempty"`
	Status        string `json:"status"` // ok | ok_no_output | blocked | blocked_json | timeout | error | invalid_output_* | mismatched_event | cancelled | dropped_queue_full
	ExitCode      int    `json:"exit_code,omitempty"`
	TimedOut      bool   `json:"timed_out,omitempty"`
	Async         bool   `json:"async,omitempty"`
	DurationMs    int64  `json:"duration_ms"`
	InjectedBytes int    `json:"injected_bytes,omitempty"`
	FailureMode   string `json:"failure_mode,omitempty"`
	// At 本次执行开始时刻。日志里没有时间就无法回答"什么时候跑的"。
	At time.Time `json:"at,omitempty"`
	// SideEffect 这次执行对模型可见内容做了什么：context（注入了上下文）/
	// input（改了工具入参）/ output（替换了结果）/ 空（只跑了一遍）。
	// 它决定"正常结束要不要报给用户"——见 adapter.emitRun。
	SideEffect string `json:"side_effect,omitempty"`
	// Session 触发它的会话；排查"某个会话为什么没跑 hook"时靠它定位。
	Session string `json:"session,omitempty"`

	// —— v2 归属字段 ——
	RunID       string `json:"run_id,omitempty"`
	AgentTaskID string `json:"agent_task_id,omitempty"`
	DispatchID  string `json:"dispatch_id,omitempty"`
	ToolName    string `json:"tool_name,omitempty"`
	CallID      string `json:"call_id,omitempty"`

	// —— v2 可观测字段 ——
	DispatchWallMs int64  `json:"dispatch_wall_ms,omitempty"`
	StatusMessage  string `json:"status_message,omitempty"`
	TimeoutMs      int64  `json:"timeout_ms,omitempty"`
	ConfigRev      int64  `json:"config_rev,omitempty"`
}

// AsyncResult 一次 async handler 的最终结果（交给宿主的回注通道）。
//
// 与 HookRun 的分工：HookRun 是「执行记录」（journal/审计），AsyncResult 是
// 「结果投递」（要不要注入、注什么、失败怎么提示）。Decision 类字段不在这里——
// async 不允许决策，解析阶段已经忽略。
type AsyncResult struct {
	Event             Event
	Name              string
	Status            string
	ExitCode          int
	DurationMs        int64
	TimedOut          bool
	RunID             string
	AgentTaskID       string
	DispatchID        string
	ToolName          string
	CallID            string
	Session           string
	Deliver           string // none | context
	AdditionalContext string
	SystemMessage     string
	InjectedBytes     int
	// DispatchWallMs 本次派发阻塞 agent 的墙钟（async 恒 0；为 UI 统一结构保留）。
	DispatchWallMs int64
	At             time.Time
}

// UnmarshalJSON 兼容 v2 之前的 journal 行：旧字段名是 Go 名（DurationMs），
// 没有下划线；case-insensitive 匹配救不了它，这里显式兜一层。
// 新写入永远用 duration_ms。
func (r *HookRun) UnmarshalJSON(b []byte) error {
	type plain HookRun
	aux := struct {
		*plain
		LegacyDurationMs int64 `json:"DurationMs"`
	}{plain: (*plain)(r)}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	if r.DurationMs == 0 && aux.LegacyDurationMs > 0 {
		r.DurationMs = aux.LegacyDurationMs
	}
	return nil
}

// Format 人类可读的一行摘要（日志用）。
func (r HookRun) Format() string {
	status := r.Status
	if r.TimedOut {
		status = "timeout"
	}
	name := r.Name
	if name == "" {
		name = firstLine(r.Command)
	}
	return fmt.Sprintf("hook %s [%s] %s exit=%d %dms injected=%dB",
		name, r.Event, status, r.ExitCode, r.DurationMs, r.InjectedBytes)
}
