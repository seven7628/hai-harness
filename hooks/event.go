// Package hooks 实现 go-code 的统一外部命令 hook 能力：
// 配置驱动的生命周期事件 → 外部进程 → stdin/stdout JSON → 注入/阻断/改写。
//
// 设计规范：docs/graft-integration/05-hooks-能力设计规范.md
// 参考实现：docs/graft-integration/06-hooks-参考实现（Go）.md
//
// 本包只依赖 events/core 类型，不依赖 agents/session/tools（避免 import 环）；
// 宿主接线见 desktop/bridge/hooks_wire.go（每会话一个长期 Dispatcher，配置热替换走
// SetConfig，保存后下一次派发生效）。设计见 docs/HOOKS_RUNTIME_V2_2026-12-04.md。
package hooks

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/events"
)

// Event 生命周期事件名。与 Claude Code / Codex 同名，便于第三方 wiring 零改动复用。
type Event string

const (
	EventSessionStart     Event = "SessionStart"
	EventUserPromptSubmit Event = "UserPromptSubmit"
	EventPreToolUse       Event = "PreToolUse"
	EventPostToolUse      Event = "PostToolUse"
	// EventStop 是 AgentEnd 的收尾门控锚点（Hub 也不例外，P4-04a）。
	// 实际顺序（agents/agent_loop.go）：自然收尾门控 → 截断判定。
	//   - 每轮自然收尾先派发 Stop；输出被截断（finish_reason=length 且零可见内容）
	//     的轮次**也会先派发** Stop（LastAssistant 可能为空），之后才按截断报错。
	//   - exit 2 / decision=block 表示"继续跑一轮"（内核侧 stopHookBlocks 上限 8 次），
	//     不是终态；在截断轮上，hook 的"继续"会让本轮跳过截断报错、再跑一轮。
	//     引擎自身不因截断自动重试，但外部 hook 可以显式要求（用户策略）。
	//   - abort / ctx 取消 / 更早的出错路径在门控之前已退出，不派发 Stop；
	//     hook panic → 视为不继续（坏 hook 不得卡住会话）。
	//   - 因此不能假设每个 AgentEnd 之前都有 Stop（abort/error 收尾就没有）。
	EventStop          Event = "Stop"
	EventPreCompact    Event = "PreCompact"    // 复用内核已有回调
	EventPostToolBatch Event = "PostToolBatch" // 复用内核已有回调

	// v3（2026-12）对齐 Claude Code 的重要事件扩展。只挑有原生信号、能真正
	// 生效的：工具失败 / 运行失败 / 会话结束 / 压缩完成 / 宿主通知。
	// PermissionRequest / PermissionDenied / Subagent* / FileChanged 等见设计文档
	// 的迁移矩阵（要么需要改 Approver 接口，要么超出「仅主智能体」范围）。
	EventPostToolUseFailure Event = "PostToolUseFailure"
	EventStopFailure        Event = "StopFailure"
	EventSessionEnd         Event = "SessionEnd"
	EventPostCompact        Event = "PostCompact"
	EventNotification       Event = "Notification"

	// v4（2026-12）：审批闸门、后台子 agent 任务、命令展开、文件变更。
	EventPermissionRequest   Event = "PermissionRequest"
	EventPermissionDenied    Event = "PermissionDenied"
	EventTaskCreated         Event = "TaskCreated"
	EventTaskCompleted       Event = "TaskCompleted"
	EventUserPromptExpansion Event = "UserPromptExpansion"
	EventFileChanged         Event = "FileChanged"
)

// MatcherField 说明该事件的 matcher 匹配什么（写进文档，避免"写了 matcher 不生效"的坑）。
type MatcherField int

const (
	MatchNone MatcherField = iota
	MatchToolName
	MatchPrompt
	MatchSource
	MatchError
	MatchReason
	MatchTrigger
	MatchNotification
	MatchCommand
	// MatchFile FileChanged 专用：字面文件名（| 分隔），不走正则（Claude 同义）。
	MatchFile
)

// Authority 事件对控制流的权限（决定哪些字段/模式在它上面是合法的）。
//
// 它是 v2 分类模型的唯一事实来源：
//   - Decision：内核会采用 hook 的决策（阻断 / 改写入参 / 续跑）；
//   - Context：只注入上下文，不能改变控制流；
//   - Windowed：必须在一个同步窗口内完成（如压缩前），不能后台跑。
//
// async 只允许在 Context 事件上——决策类异步化等于「用户以为会拦、实际不拦」；
// Windowed 异步化会错过窗口。规则见 docs/HOOKS_RUNTIME_V2_2026-12-04.md §2。
type Authority int

const (
	AuthorityDecision Authority = iota
	AuthorityContext
	AuthorityWindowed
)

// String 供设置面板与错误信息使用（英文稳定标识，中文在 i18n）。
func (a Authority) String() string {
	switch a {
	case AuthorityDecision:
		return "decision"
	case AuthorityContext:
		return "context"
	case AuthorityWindowed:
		return "windowed"
	default:
		return "unknown"
	}
}

// Anchor 一个事件的挂载属性。新增事件 = 加一行 + 在新位置调用 Dispatcher。
type Anchor struct {
	Event          Event
	MatcherField   MatcherField
	Sync           bool // 结果参与本轮（同步等待）
	CanBlock       bool
	CanInject      bool
	CanRewrite     bool
	DefaultTimeout time.Duration
	// Authority 事件权限（v2）：决定 async / deliver 是否合法。
	Authority Authority
	// AsyncAllowed 是否允许 async handler（只对 Context 事件为 true）。
	AsyncAllowed bool
	// ForceAsync 观测类事件（Notification）强制后台执行：它挂在事件派发路径上，
	// 同步跑会阻塞 UI 事件；配置里的 async 开关对此类事件没有意义。
	ForceAsync bool
}

// Anchors 锚点表。
//
// 超时默认值对齐 Claude Code 2026-12 reference：
//   - command hook 默认 600s；
//   - 提交类事件（UserPromptSubmit）默认 30s；
//   - 总上限 3600s（防泄漏，见 maxTimeout）。
//
// 600s 是**阻塞**默认值：用户明确要求对齐 Claude。运行中的可视化由
// hook_run_start/end 事件承担（>200ms 才出现），停止按钮会取消 ctx 杀掉进程。
var Anchors = map[Event]Anchor{
	EventSessionStart: {
		Event: EventSessionStart, MatcherField: MatchSource, Sync: true,
		CanInject: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityContext, AsyncAllowed: true,
	},
	EventUserPromptSubmit: {
		Event: EventUserPromptSubmit, MatcherField: MatchPrompt, Sync: true,
		CanBlock: true, CanInject: true, DefaultTimeout: 30 * time.Second,
		Authority: AuthorityDecision,
	},
	EventPreToolUse: {
		Event: EventPreToolUse, MatcherField: MatchToolName, Sync: true,
		CanBlock: true, CanInject: true, CanRewrite: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityDecision,
	},
	EventPostToolUse: {
		Event: EventPostToolUse, MatcherField: MatchToolName, Sync: true,
		CanInject: true, CanRewrite: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityContext, AsyncAllowed: true,
	},
	EventStop: {
		Event: EventStop, MatcherField: MatchNone, Sync: true,
		CanBlock: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityDecision,
	},
	EventPreCompact: {
		Event: EventPreCompact, MatcherField: MatchNone, Sync: true,
		CanInject: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityWindowed,
	},
	EventPostToolBatch: {
		Event: EventPostToolBatch, MatcherField: MatchNone, Sync: true,
		CanInject: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityContext, AsyncAllowed: true,
	},

	// ── v3 扩展（2026-12）──────────────────────────────────────────────
	// PostToolUseFailure：工具失败后（IsError）。可以注入「怎么修/换条路」；
	// 不能阻断（工具已经失败，阻断没有对象）。PostToolUse 从 v3 起只覆盖成功。
	EventPostToolUseFailure: {
		Event: EventPostToolUseFailure, MatcherField: MatchToolName, Sync: true,
		CanInject: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityContext, AsyncAllowed: true,
	},
	// StopFailure：一轮因 API/模型错误收尾（abort 不是失败，不派发）。
	// 输出被忽略（Claude 同义）：用于告警、清理、写日志。
	EventStopFailure: {
		Event: EventStopFailure, MatcherField: MatchError, Sync: true,
		DefaultTimeout: 600 * time.Second,
		Authority:      AuthorityContext, AsyncAllowed: true,
	},
	// SessionEnd：会话关闭。总预算对齐 Claude（1.5s 默认；单条可覆盖，别写太长）。
	EventSessionEnd: {
		Event: EventSessionEnd, MatcherField: MatchReason, Sync: true,
		DefaultTimeout: 1500 * time.Millisecond,
		Authority:      AuthorityContext,
	},
	// PostCompact：压缩成功后。输出忽略；用于观测/重建外部索引。
	EventPostCompact: {
		Event: EventPostCompact, MatcherField: MatchTrigger, Sync: true,
		DefaultTimeout: 600 * time.Second,
		Authority:      AuthorityContext, AsyncAllowed: true,
	},
	// Notification：宿主准备发通知时（审批/提问）。强制异步：它挂在事件派发
	// 路径上，同步执行会阻塞 UI。Matcher = notification_type。
	EventNotification: {
		Event: EventNotification, MatcherField: MatchNotification, Sync: false,
		DefaultTimeout: 600 * time.Second,
		Authority:      AuthorityContext, AsyncAllowed: true, ForceAsync: true,
	},

	// ── v4 扩展（2026-12）──────────────────────────────────────────────
	// PermissionRequest：只在「本来就要问人」的分支运行（manual/hitl、normal 的
	// 工具自声明、hub ask）。Auto/AllPass 不运行，ApprovalBlock 不可放宽。
	EventPermissionRequest: {
		Event: EventPermissionRequest, MatcherField: MatchToolName, Sync: true,
		CanBlock: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityDecision,
	},
	// PermissionDenied：拒绝后的观测点（hook deny / 模式硬拒绝 / 用户拒绝）；
	// 超时与 abort 不派发。输出忽略。
	EventPermissionDenied: {
		Event: EventPermissionDenied, MatcherField: MatchToolName, Sync: true,
		DefaultTimeout: 600 * time.Second,
		Authority:      AuthorityContext, AsyncAllowed: true,
	},
	// TaskCreated / TaskCompleted：仅后台 SubAgent 任务（不是 TODO）。
	EventTaskCreated: {
		Event: EventTaskCreated, MatcherField: MatchNone, Sync: true,
		CanBlock: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityDecision,
	},
	EventTaskCompleted: {
		Event: EventTaskCompleted, MatcherField: MatchNone, Sync: true,
		CanBlock: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityDecision,
	},
	// UserPromptExpansion：用户命令展开前；matcher = 命令名（不含 /）。
	EventUserPromptExpansion: {
		Event: EventUserPromptExpansion, MatcherField: MatchCommand, Sync: true,
		CanBlock: true, DefaultTimeout: 600 * time.Second,
		Authority: AuthorityDecision,
	},
	// FileChanged：workspace 内被 watch 的字面文件名变更；强制异步，输出忽略。
	EventFileChanged: {
		Event: EventFileChanged, MatcherField: MatchFile, Sync: false,
		DefaultTimeout: 600 * time.Second,
		Authority:      AuthorityContext, AsyncAllowed: true, ForceAsync: true,
	},
}

// Anchor 返回事件的锚点属性。
func (e Event) Anchor() (Anchor, bool) { a, ok := Anchors[e]; return a, ok }

// String 事件名字符串。
func (e Event) String() string { return string(e) }

// Payload 是交给 hook 进程的 stdin（一行 JSON）。字段名与 Claude Code 一致。
type Payload struct {
	SessionID      string          `json:"session_id"`
	TranscriptPath string          `json:"transcript_path,omitempty"`
	Cwd            string          `json:"cwd"`
	HookEventName  string          `json:"hook_event_name"`
	ToolName       string          `json:"tool_name,omitempty"`
	ToolUseID      string          `json:"tool_use_id,omitempty"` // Claude 同义：工具调用 id（关联 Pre/Post/审批/拒绝）
	ToolInput      json.RawMessage `json:"tool_input,omitempty"`
	ToolResponse   *ToolResponse   `json:"tool_response,omitempty"`
	Prompt         string          `json:"prompt,omitempty"`
	Source         string          `json:"source,omitempty"`
	PermissionMode string          `json:"permission_mode,omitempty"`
	// v3 扩展事件的输入字段（与 Claude Code 对齐；空 = 该事件不适用）。
	Error            string `json:"error,omitempty"`             // StopFailure: error kind；PostToolUseFailure: 错误文本
	ErrorDetails     string `json:"error_details,omitempty"`     // StopFailure: 原始错误
	IsInterrupt      bool   `json:"is_interrupt,omitempty"`      // PostToolUseFailure: 是否因中断失败
	DurationMS       int64  `json:"duration_ms,omitempty"`       // 工具耗时（可用时）
	Trigger          string `json:"trigger,omitempty"`           // PostCompact: manual|auto
	Reason           string `json:"reason,omitempty"`            // SessionEnd: 结束原因
	CompactSummary   string `json:"compact_summary,omitempty"`   // PostCompact: 摘要正文
	NotificationType string `json:"notification_type,omitempty"` // Notification: permission_prompt|agent_needs_input|…
	Title            string `json:"title,omitempty"`
	Message          string `json:"message,omitempty"`
	LastAssistant    string `json:"last_assistant_message,omitempty"`
	// v4 扩展事件输入。
	TaskId          string `json:"task_id,omitempty"`
	TaskSubject     string `json:"task_subject,omitempty"`
	TaskDescription string `json:"task_description,omitempty"`
	TaskStatus      string `json:"task_status,omitempty"`
	TaskResult      string `json:"task_result,omitempty"`
	TaskError       string `json:"task_error,omitempty"`
	CommandName     string `json:"command_name,omitempty"`
	CommandArgs     string `json:"command_args,omitempty"`
	CommandSource   string `json:"command_source,omitempty"`
	FilePath        string `json:"file_path,omitempty"`
	FileEvent       string `json:"event,omitempty"`
	TurnID          string `json:"turn_id,omitempty"`
	AgentID         string `json:"agent_id,omitempty"`
	AgentType       string `json:"agent_type,omitempty"`
	// RunID / CallID 是宿主内部的归属键（json:"-"）：用于把 hook 事件挂到
	// 具体 run / 工具行。不进 hook 进程的 stdin 契约（那是 Claude 兼容面）。
	RunID      string `json:"-"`
	CallID     string `json:"-"`
	DispatchID string `json:"-"`
	// Owner 本次派发的**信任归属**（workspace:<path> | agent:<id> | group:<id>）。
	// json:"-"：归属是宿主内部概念，不进 hook 进程的 stdin 契约（那是 Claude 兼容面，
	// 加字段等于扩协议）；hook 需要它时应由宿主经环境变量/参数显式给出。
	Owner string `json:"-"`
}

// ToolResponse 工具结果的精简表示（够 hook 判断成败与拿到文件路径）。
type ToolResponse struct {
	IsError bool           `json:"is_error"`
	Text    string         `json:"text,omitempty"`
	Diff    string         `json:"diff,omitempty"`
	Exec    *ExecInfo      `json:"exec,omitempty"`
	Extra   map[string]any `json:"extra,omitempty"`
}

// ExecInfo 命令执行结果摘要。
type ExecInfo struct {
	ExitCode int  `json:"exit_code"`
	TimedOut bool `json:"timed_out,omitempty"`
}

// Result 是 hook 进程可选的 stdout JSON。
type Result struct {
	Continue           *bool           `json:"continue,omitempty"`
	Decision           string          `json:"decision,omitempty"` // allow|block|deny
	Reason             string          `json:"reason,omitempty"`
	SystemMessage      string          `json:"systemMessage,omitempty"`
	SuppressOutput     bool            `json:"suppressOutput,omitempty"`
	HookSpecificOutput *SpecificOutput `json:"hookSpecificOutput,omitempty"`
}

// SpecificOutput 与 Claude Code / Codex 同构的嵌套字段。
type SpecificOutput struct {
	HookEventName            string          `json:"hookEventName"`
	AdditionalContext        string          `json:"additionalContext,omitempty"`
	PermissionDecision       string          `json:"permissionDecision,omitempty"` // allow|deny|ask
	PermissionDecisionReason string          `json:"permissionDecisionReason,omitempty"`
	UpdatedInput             json.RawMessage `json:"updatedInput,omitempty"`
	// Decision PermissionRequest 的嵌套决策对象（Claude 同形）：
	// {"behavior":"allow|deny","message":"..."}。其他事件忽略。
	Decision *PermissionRequestDecision `json:"decision,omitempty"`
}

// PermissionRequestDecision PermissionRequest 的嵌套决策。
type PermissionRequestDecision struct {
	Behavior string `json:"behavior"` // allow | deny
	Message  string `json:"message,omitempty"`
}

// Decision 聚合后的决策（顺序：Block > Ask > Allow > None）。
type Decision int

const (
	DecisionNone Decision = iota
	DecisionAllow
	DecisionAsk
	DecisionBlock
)

// MatchValue 是 matcher 的输入：按事件的 MatcherField 取用。
type MatchValue struct {
	ToolName         string
	Prompt           string
	Source           string
	Error            string
	Reason           string
	Trigger          string
	NotificationType string
	CommandName      string
	FilePath         string
}

func (mv MatchValue) forField(f MatcherField) string {
	switch f {
	case MatchToolName:
		return mv.ToolName
	case MatchPrompt:
		return mv.Prompt
	case MatchSource:
		return mv.Source
	case MatchError:
		return mv.Error
	case MatchReason:
		return mv.Reason
	case MatchTrigger:
		return mv.Trigger
	case MatchNotification:
		return mv.NotificationType
	case MatchCommand:
		return mv.CommandName
	case MatchFile:
		return mv.FilePath
	default:
		return ""
	}
}

var alnum = regexp.MustCompile(`^[A-Za-z0-9_\-|,]+$`)

// matches 实现三态 matcher（规范 §3.4）：
//   - 空 / "*" / ".*"     → 全匹配
//   - 纯 [A-Za-z0-9_-|,]+ → 精确候选列表（| 或 , 分隔）
//   - 其它                 → 未锚定正则（编译失败由 validate 按"配置错误"处理）
func matches(pattern string, mv MatchValue, field MatcherField, re *regexp.Regexp) bool {
	p := strings.TrimSpace(pattern)
	if p == "" || p == "*" || p == ".*" {
		return true
	}
	val := mv.forField(field)
	if field == MatchFile {
		// Claude 同义：FileChanged 的 matcher 是**字面文件名**（| 分隔），
		// 不是正则 —— `.env` 里的点号不能当通配符。
		//
		// 比较同时接受「相对路径」与「basename」：
		//   matcher `.env`         匹配 .env 与 config/.env（同名文件）
		//   matcher `config/.env`  只匹配 config/.env（精确路径）
		// 这样用户既能按文件名监听，也能在嵌套目录同名时收窄到具体路径。
		cand := strings.TrimSpace(val)
		cand = path.Clean(strings.ReplaceAll(cand, "\\", "/"))
		base := path.Base(cand)
		for _, c := range strings.Split(p, "|") {
			c = strings.TrimSpace(strings.ReplaceAll(c, "\\", "/"))
			if c == "" {
				continue
			}
			c = path.Clean(c)
			if c == cand || c == base {
				return true
			}
		}
		return false
	}
	if alnum.MatchString(p) {
		for _, cand := range strings.FieldsFunc(p, func(r rune) bool { return r == '|' || r == ',' }) {
			if strings.TrimSpace(cand) == val {
				return true
			}
		}
		return false
	}
	if re == nil {
		return false
	}
	return re.MatchString(val)
}

// toToolDecision 本包的 Decision → 内核的 ToolDecision。
func (d Decision) toToolDecision() events.ToolDecision {
	if d == DecisionBlock {
		return events.ToolDecisionBlock
	}
	return events.ToolDecisionAllow
}
