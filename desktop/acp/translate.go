package acp

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// ─── bridge 事件行 → events.* 类型 ────────────────────────────────────────────
//
// 白名单 switch：未知 event_type 在 BridgeClient 侧丢弃并计数，绝不 panic。
// 只是解析（事件 JSON 顶层被 bridge 注入了 session_id/workspace，结构体自动忽略）。

func parseBridgeEvent(eventType string, line []byte) (events.Event, bool) {
	unmarshal := func(dst any) bool { return json.Unmarshal(line, dst) == nil }
	switch events.EventType(eventType) {
	case events.AgentStartType:
		var e events.AgentStart
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.AgentStartType
		return &e, true
	case events.AgentEndType:
		var e events.AgentEnd
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.AgentEndType
		return &e, true
	case events.ContentChunkType:
		var e events.ContentChunk
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.ContentChunkType
		return &e, true
	case events.ReasoningChunkType:
		var e events.ReasoningChunk
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.ReasoningChunkType
		return &e, true
	case events.ToolRunStartType:
		var e events.ToolStart
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.ToolRunStartType
		return &e, true
	case events.ToolRunEndType:
		var e events.ToolResponse
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.ToolRunEndType
		return &e, true
	case events.ToolApprovalType:
		var e events.ToolApprovalRequested
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.ToolApprovalType
		return &e, true
	case events.ToolApprovalResolvedType:
		var e events.ToolApprovalResolved
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.ToolApprovalResolvedType
		return &e, true
	case events.AskUserQuestionType:
		var e events.AskUserQuestion
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.AskUserQuestionType
		return &e, true
	case events.CommandResultType:
		var e events.CommandResult
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.CommandResultType
		return &e, true
	case events.SessionRunErrorType:
		var e events.SessionRunError
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.SessionRunErrorType
		return &e, true
	case events.SessionPersistErrorType:
		var e events.SessionPersistError
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.SessionPersistErrorType
		return &e, true
	case events.SessionBudgetExceededType:
		var e events.SessionBudgetExceeded
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.SessionBudgetExceededType
		return &e, true
	case events.CompressStartType:
		var e events.CompressStart
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.CompressStartType
		return &e, true
	case events.CompressEndType:
		var e events.CompressEnd
		if !unmarshal(&e) {
			return nil, false
		}
		e.EventType = events.CompressEndType
		return &e, true
	}
	// 已知但 ACP 不翻译的事件（llm_start / task_* / hook_* …）：保留原始 JSON
	// 交给通用消费方（headless stream-json 原样输出），ACP 侧 switch 默认忽略。
	if isKnownIgnoredBridgeEvent(eventType) {
		return &bridgeRawEvent{
			eventType: events.EventType(eventType),
			raw:       append(json.RawMessage(nil), line...),
		}, true
	}
	return nil, false
}

// bridgeRawEvent 是「已知但 adapter 不做类型转换」的 bridge 事件载体：
// stream-json 出口按原始字段原样转发（去掉 event_type 后重新注入 type），
// ACP 出口在 handleEvent 的 switch 里自然落到默认分支忽略。
type bridgeRawEvent struct {
	eventType events.EventType
	raw       json.RawMessage
}

func (e *bridgeRawEvent) Type() events.EventType { return e.eventType }

func (e *bridgeRawEvent) MarshalJSON() ([]byte, error) { return e.raw, nil }

// knownIgnoredBridgeEvents 是已知但 P0 不消费的事件类型：静默忽略（不记未知告警）。
var knownIgnoredBridgeEvents = map[string]bool{
	"llm_start":               true,
	"llm_end":                 true,
	"llm_error":               true,
	"llm_cancelled":           true,
	"llm_media_start":         true,
	"llm_media_preview":       true,
	"llm_media_end":           true,
	"tool_output":             true,
	"task_promoted":           true,
	"agent_user_message":      true,
	"goal_alignment_reminder": true,
	"run_silent_end":          true,
	"memory_activity":         true,
	"hook_run_start":          true,
	"hook_run_end":            true,
	"hook_result":             true,
	"tool_hook_warning":       true,
	"task_started":            true,
	"task_message":            true,
	"task_end":                true,
	"task_result_delivered":   true,
	"session_closed":          true,
	"user_inputs_consumed":    true,
	"voice_event":             true,
	"bridge_ready":            true,
	"workspace_pick_request":  true,
	"workspace_picked":        true,
	"workspace_pick_canceled": true,
}

func isKnownIgnoredBridgeEvent(eventType string) bool {
	return knownIgnoredBridgeEvents[eventType]
}

// ─── ACP session/update 载荷（字段名对齐 docs/acp-schema.json） ──────────────

type textContentBlock struct {
	Type string `json:"type"` // "text"
	Text string `json:"text"`
}

type imageContentBlock struct {
	Type     string `json:"type"` // "image"
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

// contentChunkUpdate 对应 ContentChunk（user_message_chunk / agent_message_chunk /
// agent_thought_chunk 共用同一形状）。
type contentChunkUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	Content       any    `json:"content"`
}

// toolCallUpdate 同时承载 tool_call（初始，Title 必填）与 tool_call_update
// （增量，Title/Kind/RawInput 可省略）。schema 里两者字段并集一致，用同一形状。
type toolCallUpdate struct {
	SessionUpdate string        `json:"sessionUpdate"` // "tool_call" | "tool_call_update"
	ToolCallID    string        `json:"toolCallId"`
	Title         string        `json:"title,omitempty"`
	Kind          string        `json:"kind,omitempty"`
	Status        string        `json:"status,omitempty"`
	RawInput      any           `json:"rawInput,omitempty"`
	Content       []toolContent `json:"content,omitempty"`
}

// toolContent 是 ToolCallContent 的 "content" 变体：
// {"type":"content","content":{"type":"text","text":"..."}}。
type toolContent struct {
	Type    string `json:"type"` // "content"
	Content any    `json:"content"`
}

type availableCommandsUpdate struct {
	SessionUpdate     string             `json:"sessionUpdate"` // "available_commands_update"
	AvailableCommands []availableCommand `json:"availableCommands"`
}

type availableCommand struct {
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Input       *unstructuredCmdInput `json:"input,omitempty"`
}

type unstructuredCmdInput struct {
	Hint string `json:"hint"`
}

type currentModeUpdate struct {
	SessionUpdate string `json:"sessionUpdate"` // "current_mode_update"
	CurrentModeID string `json:"currentModeId"`
}

type sessionInfoUpdate struct {
	SessionUpdate string `json:"sessionUpdate"` // "session_info_update"
	Title         string `json:"title,omitempty"`
	UpdatedAt     string `json:"updatedAt,omitempty"`
}

// compactionUpdate 对应 ACP CompactionUpdate（schema）：
// compactionId + status 必填；summary（ContentBlock 数组）/ error 可选（补丁语义）。
type compactionUpdate struct {
	SessionUpdate string             `json:"sessionUpdate"` // "compaction_update"
	CompactionID  string             `json:"compactionId"`
	Status        string             `json:"status"` // in_progress | completed | failed | cancelled
	Summary       []textContentBlock `json:"summary,omitempty"`
	Error         string             `json:"error,omitempty"`
}

// isCanceledContextError 识别压缩被取消/超时中止的 bridge 错误文本（CompressEnd
// 只带 Error 字符串）：映射为 ACP CompactionStatus "cancelled"。
func isCanceledContextError(msg string) bool {
	l := strings.ToLower(msg)
	return strings.Contains(l, "context canceled") ||
		strings.Contains(l, "context cancelled") ||
		strings.Contains(l, "context deadline exceeded")
}

type usageUpdate struct {
	SessionUpdate string     `json:"sessionUpdate"` // "usage_update"
	Used          uint64     `json:"used"`
	Size          uint64     `json:"size"`
	Cost          *usageCost `json:"cost,omitempty"`
}

type usageCost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// p0AvailableCommands P0 固定命令清单（斜杠命令经 session/prompt 拦截后转 bridge）。
func p0AvailableCommands() []availableCommand {
	return []availableCommand{
		{Name: "compact", Description: "Compact the conversation context"},
		{Name: "summary", Description: "Summarize the conversation context"},
		{Name: "clear", Description: "Clear the conversation context"},
	}
}

func availableCommandsUpdateForP0() availableCommandsUpdate {
	return availableCommandsUpdate{
		SessionUpdate:     "available_commands_update",
		AvailableCommands: p0AvailableCommands(),
	}
}

// ─── 事件 → update 翻译辅助 ────────────────────────────────────────────────

// toolArgsSummary 是 HAI 工具参数摘要（与 desktop/app toolSummary.ts 同口径的精简版）。
func toolArgsSummary(name, args string) string {
	var a map[string]any
	if err := json.Unmarshal([]byte(args), &a); err != nil {
		return ""
	}
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := a[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	switch name {
	case "read_file":
		path := str("path")
		if path == "" {
			return ""
		}
		s, sok := intFromAny(a["start_line"])
		e, eok := intFromAny(a["end_line"])
		if sok && eok {
			if s > e {
				s, e = e, s
			}
			return fmt.Sprintf("%s:%d-%d", path, s, e)
		}
		return path
	case "write_file", "edit_file", "list_dir":
		return str("path")
	case "grep", "glob":
		p := str("pattern", "path")
		if p == "" {
			return ""
		}
		return strconv.Quote(truncateRunes(p, 44))
	case "bash":
		cmd := str("command")
		if cmd == "" {
			return ""
		}
		if i := strings.IndexByte(cmd, '\n'); i >= 0 {
			cmd = cmd[:i]
		}
		return truncateRunes(cmd, 44)
	case "http_get", "web_fetch":
		return str("url")
	default:
		return ""
	}
}

func intFromAny(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case int64:
		return n, true
	case int:
		return int64(n), true
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
	}
	return 0, false
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// toolTitle 生成 ACP tool_call.title（"<name>: <参数摘要>"，无摘要则纯工具名）。
func toolTitle(name, args string) string {
	if name == "" {
		name = "tool"
	}
	summary := toolArgsSummary(name, args)
	if summary == "" {
		return name
	}
	return name + ": " + summary
}

// kindOf 把 HAI 工具名映射到 ACP ToolKind（docs §5.2.5）。
func kindOf(name string) string {
	switch name {
	case "read_file":
		return "read"
	case "grep", "glob":
		return "search"
	case "write_file", "edit_file":
		return "edit"
	case "bash":
		return "execute"
	case "http_get", "web_fetch":
		return "fetch"
	default:
		return "other"
	}
}

// parseToolArguments 把工具参数 JSON 解析成 rawInput；解析失败退回 {"raw": <原文>}。
func parseToolArguments(args string) any {
	var v any
	if err := json.Unmarshal([]byte(args), &v); err == nil {
		return v
	}
	return map[string]any{"raw": args}
}

// toolDiff 是 translate 与 history 共用的 diff 投影。
type toolDiff struct {
	Path      string
	Added     int
	Removed   int
	Unified   string
	Truncated bool
}

func toolDiffFromCore(d *core.FileDiff) *toolDiff {
	if d == nil {
		return nil
	}
	return &toolDiff{Path: d.Path, Added: d.Added, Removed: d.Removed, Unified: d.Unified, Truncated: d.Truncated}
}

// composeToolResultText 组装 tool_call_update 的文本内容：
// 结果正文 +（可选）unified diff 文本 +（可选）exec 退出信息 + error code。
// P0 不发 ACP diff 内容块（core.FileDiff 没有 old/new），diff 以文本形式可见。
func composeToolResultText(result string, diff *toolDiff, exec *core.ExecStatus, isError bool, errorCode string) string {
	var b strings.Builder
	b.WriteString(result)
	appendBlock := func(s string) {
		if s == "" {
			return
		}
		cur := b.String()
		if cur != "" && !strings.HasSuffix(cur, "\n") {
			b.WriteString("\n")
		}
		b.WriteString(s)
		if !strings.HasSuffix(s, "\n") {
			b.WriteString("\n")
		}
	}
	if diff != nil {
		var d strings.Builder
		fmt.Fprintf(&d, "[diff] %s (+%d -%d)\n", diff.Path, diff.Added, diff.Removed)
		if diff.Unified != "" {
			d.WriteString(diff.Unified)
			if !strings.HasSuffix(diff.Unified, "\n") {
				d.WriteString("\n")
			}
		}
		if diff.Truncated {
			d.WriteString("[diff truncated]\n")
		}
		appendBlock(d.String())
	}
	if exec != nil {
		parts := []string{fmt.Sprintf("exit %d", exec.ExitCode)}
		if exec.TimedOut {
			parts = append(parts, "timed out")
		}
		if exec.Canceled {
			parts = append(parts, "canceled")
		}
		appendBlock("[exec: " + strings.Join(parts, ", ") + "]")
	}
	if isError && errorCode != "" {
		appendBlock("[error: " + errorCode + "]")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// stopReasonOf 把 core.FinishReason 映射到 ACP StopReason（docs §5.2.5）。
// FinishReasonError 不走 stopReason（调用方返回 JSON-RPC error，不伪造停止原因）。
func stopReasonOf(fr core.FinishReason) string {
	switch fr {
	case core.FinishReasonStop:
		return "end_turn"
	case core.FinishReasonLength:
		return "max_tokens"
	case core.FinishReasonMaxIterations:
		return "max_turn_requests"
	case core.FinishReasonContentFilter:
		return "refusal"
	case core.FinishReasonAbort:
		return "cancelled"
	case core.FinishReasonToolCall:
		// 不应作为终态出现；按 end_turn 兜底（调用方记诊断）。
		return "end_turn"
	default:
		return "end_turn"
	}
}

// buildUsageUpdate 把 AgentEnd.Usage + agent_start.ContextWindow 转成 usage_update。
//
// used 口径：本次 run 的输入（EffectiveInput 已含缓存读写，见 core.Usage）+ 输出
// （Output 已含思考 token；Reasoning 是 Output 的子集，不重复累加）。AgentEnd.Usage
// 是整轮 run 的累计用量，不是「此刻上下文占用」，因此它只作为可用证据如实上报；
// size = 运行 loop 记录的上下文窗口（agent_start.ContextWindow），缺失则不发。
// cost 仅在确实有价且非零时附带（µUSD → USD），无价不伪造 0。
func buildUsageUpdate(u *core.Usage, contextWindow int64) *usageUpdate {
	if u == nil || contextWindow <= 0 {
		return nil
	}
	used := u.EffectiveInput() + u.Output
	if used < 0 {
		used = 0
	}
	up := &usageUpdate{
		SessionUpdate: "usage_update",
		Used:          uint64(used),
		Size:          uint64(contextWindow),
	}
	if u.Cost.Total > 0 {
		up.Cost = &usageCost{
			Amount:   float64(u.Cost.Total) / 1e6,
			Currency: "USD",
		}
	}
	return up
}

// userInputContentBlock 把 ACP prompt ContentBlock 转成 bridge ask_batch 的
// core.Content 形状（type/content/mime_type）。返回 nil + *rpcError 表示不支持/非法。
//
// P0 口径（promptCapabilities: image=true, audio=false, embeddedContext=false）：
//   - text → 原样文本块；
//   - image → data URL 放进 content（"data:<mime>;base64,<data>"）+ mime_type；
//   - resource_link → 展开为文本块（baseline 要求支持；链接内容本身由模型用工具读）；
//   - resource（embeddedContext=false）→ 仅文本资源可展开为文本块，blob 报
//     unsupported_content_block；
//   - audio / 未知类型 → -32602 unsupported_content_block。
func convertPromptBlocks(rawBlocks []json.RawMessage) ([]map[string]any, *rpcError) {
	if len(rawBlocks) == 0 {
		return nil, errInvalidParams("prompt must contain at least one content block")
	}
	out := make([]map[string]any, 0, len(rawBlocks))
	for i, raw := range rawBlocks {
		var blk struct {
			Type        string `json:"type"`
			Text        string `json:"text"`
			Data        string `json:"data"`
			MimeType    string `json:"mimeType"`
			Name        string `json:"name"`
			URI         string `json:"uri"`
			Description string `json:"description"`
			Resource    *struct {
				URI      string `json:"uri"`
				MimeType string `json:"mimeType"`
				Text     string `json:"text"`
				Blob     string `json:"blob"`
			} `json:"resource"`
		}
		if err := json.Unmarshal(raw, &blk); err != nil {
			return nil, errInvalidParams(fmt.Sprintf("prompt[%d] is not a valid content block: %v", i, err))
		}
		switch blk.Type {
		case "text":
			out = append(out, map[string]any{"type": "text", "content": blk.Text})
		case "image":
			if blk.Data == "" || blk.MimeType == "" {
				return nil, errInvalidParams(fmt.Sprintf("prompt[%d]: image block requires data and mimeType", i))
			}
			out = append(out, map[string]any{
				"type":      "image",
				"content":   "data:" + blk.MimeType + ";base64," + blk.Data,
				"mime_type": blk.MimeType,
			})
		case "resource_link":
			if blk.URI == "" {
				return nil, errInvalidParams(fmt.Sprintf("prompt[%d]: resource_link requires uri", i))
			}
			name := blk.Name
			if name == "" {
				name = blk.URI
			}
			text := "[resource_link] " + name + " <" + blk.URI + ">"
			if blk.Description != "" {
				text += "\n" + blk.Description
			}
			out = append(out, map[string]any{"type": "text", "content": text})
		case "resource":
			if blk.Resource == nil {
				return nil, errInvalidParams(fmt.Sprintf("prompt[%d]: resource block missing resource payload", i))
			}
			if blk.Resource.Text == "" {
				return nil, errUnsupportedContentBlock("resource",
					"embedded binary resources are not supported (embeddedContext is false); send the content as text or use a local file path")
			}
			header := "[resource]"
			if blk.Resource.URI != "" {
				header = "[resource " + blk.Resource.URI + "]"
			}
			out = append(out, map[string]any{"type": "text", "content": header + "\n" + blk.Resource.Text})
		case "audio":
			return nil, errUnsupportedContentBlock("audio", "audio prompt content is not supported by this agent")
		case "":
			return nil, errInvalidParams(fmt.Sprintf("prompt[%d]: content block missing type", i))
		default:
			return nil, errUnsupportedContentBlock(blk.Type, "supported prompt content blocks: text, image, resource_link, resource(text)")
		}
	}
	// 至少要有可送出的内容：纯空文本会被 bridge 的 ask_batch 整条跳过（no valid messages）。
	usable := false
	for _, b := range out {
		switch b["type"] {
		case "image":
			usable = true
		case "text":
			if s, _ := b["content"].(string); strings.TrimSpace(s) != "" {
				usable = true
			}
		}
	}
	if !usable {
		return nil, errInvalidParams("prompt is empty (all content blocks are empty)")
	}
	return out, nil
}
