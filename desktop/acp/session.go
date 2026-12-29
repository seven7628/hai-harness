package acp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

type turnState int

const (
	stateIdle turnState = iota
	statePrompting
	stateCancelling
)

// turnRequest 是一次 session/prompt 请求在会话状态机里的占位。
// reply 由 Server 注入（写 JSON-RPC 响应）；settle 直接调用它，保证响应先于
// 下一个排队 turn 的 ask_batch —— 并发 prompt 的响应顺序与排队顺序一致。
type turnRequest struct {
	reply func(result any, rpcErr *rpcError)

	// 普通 prompt：ask_batch 的内容块；斜杠命令：commandType/commandLine。
	blocks      []map[string]any
	commandType string // "" = ask_batch; "compact" / "command"
	commandLine string

	settled         bool
	cancelRequested bool
	runID           string
	// started 表示开始本轮的 bridge 命令（ask_batch / compact / command）已送达 bridge。
	// 取消早于该点到达时不能立刻发 interrupt（bridge 还没有本轮 run，interrupt 会
	// 打空甚至触发 interrupt_fallback），必须等 startTurn 返回后再发。
	started bool
}

func (r *turnRequest) isCommand() bool { return r.commandType != "" }

type toolCallInfo struct {
	name     string
	title    string
	kind     string
	rawInput any
}

type acpSession struct {
	server    *Server
	id        string
	workspace string

	mu            sync.Mutex
	state         turnState
	loading       bool // session/load 进行中：拒绝并发 prompt
	pending       *turnRequest
	queue         []*turnRequest
	mode          string
	runID         string
	contextWindow int64

	toolCalls    map[string]toolCallInfo
	approvals    map[string]*pendingApproval
	allowlist    map[string]struct{}
	ignoreRunIDs map[string]struct{}
	// settledRunOrder 给 ignoreRunIDs 做有界 FIFO（长时间会话不无限增长）。
	settledRunOrder []string
	lateEvents      int
	cancelTimer     *time.Timer

	// 压缩通知（compaction_update；仅客户端广告 session.compaction 时发送）
	compactionSeq    uint64
	activeCompaction string

	// 挂起的 elicitation 请求取消函数（session/cancel 时收口）
	elicitSeq     int64
	elicitCancels map[int64]context.CancelFunc
}

func newACPSession(srv *Server, id, workspace string) *acpSession {
	return &acpSession{
		server:        srv,
		id:            id,
		workspace:     workspace,
		mode:          "auto",
		toolCalls:     map[string]toolCallInfo{},
		approvals:     map[string]*pendingApproval{},
		allowlist:     map[string]struct{}{},
		ignoreRunIDs:  map[string]struct{}{},
		elicitCancels: map[int64]context.CancelFunc{},
	}
}

func (s *acpSession) setLoading(v bool) {
	s.mu.Lock()
	s.loading = v
	s.mu.Unlock()
}

// tryBeginLoad 在会话无活跃 turn 且未在 load 中时占用加载状态。
func (s *acpSession) tryBeginLoad() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loading || s.pending != nil || len(s.queue) > 0 {
		return false
	}
	s.loading = true
	return true
}

func (s *acpSession) endLoad() { s.setLoading(false) }

func (s *acpSession) hasPending() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending != nil
}

// enqueuePrompt 把 prompt 放进会话串行队列（P0：一个会话同时只有一个 turn 在跑）。
func (s *acpSession) enqueuePrompt(req *turnRequest) *rpcError {
	s.mu.Lock()
	if s.loading {
		s.mu.Unlock()
		return newRPCError(rpcSessionLocked, codeSessionLocked, "session "+s.id+" is being loaded")
	}
	if s.state != stateIdle || s.pending != nil {
		s.queue = append(s.queue, req)
		s.mu.Unlock()
		return nil
	}
	s.state = statePrompting
	s.pending = req
	s.mu.Unlock()
	s.startTurn(req)
	return nil
}

// startTurn 把 turn 的起点送进 bridge（ask_batch 或斜杠命令）。
// 可能在请求 goroutine（首个 turn）或后台 goroutine（排队 turn）里执行。
func (s *acpSession) startTurn(req *turnRequest) {
	s.mu.Lock()
	// 每轮重置工具调用表（上一轮已全部结算；权限请求按当轮 id 查找）。
	s.toolCalls = map[string]toolCallInfo{}
	s.mu.Unlock()

	var code string
	var err error
	switch req.commandType {
	case "compact":
		_, code, err = s.server.callBridge(context.Background(), "compact", map[string]any{
			"workspace":  s.workspace,
			"session_id": s.id,
		})
	case "command":
		_, code, err = s.server.callBridge(context.Background(), "command", map[string]any{
			"workspace":  s.workspace,
			"session_id": s.id,
			"line":       req.commandLine,
		})
	case "":
		_, code, err = s.server.callBridge(context.Background(), "ask_batch", map[string]any{
			"workspace":  s.workspace,
			"session_id": s.id,
			"messages": []any{
				map[string]any{"content": req.blocks},
			},
		})
	default:
		err = &BridgeError{Code: codeInternalError, Message: "unknown turn command type " + req.commandType}
	}
	if err != nil {
		s.mu.Lock()
		cancelled := req.cancelRequested
		s.mu.Unlock()
		if cancelled {
			// ACP 取消语义：客户端发过 session/cancel 的 prompt 必须以 cancelled 收口
			// （即使底层命令失败）。
			s.settle(req, map[string]any{"stopReason": "cancelled"}, nil, "")
		} else if s.settle(req, nil, mapBridgeError(err, code), "") {
			s.server.logf("session %s: bridge rejected turn: %v", s.id, err)
		}
		return
	}
	if code != "" {
		s.server.logf("session %s: bridge command returned code %q", s.id, code)
	}
	s.mu.Lock()
	req.started = true
	// 取消在 bridge 命令送达前就到了：现在补发 interrupt（且只在没有新的 turn
	// 接管会话时发，避免把后来者的 run 一起打断）。
	cancelled := req.cancelRequested || s.state == stateCancelling
	sendNow := cancelled && (s.pending == req || s.pending == nil)
	s.mu.Unlock()
	if sendNow {
		s.server.background("interrupt", func() { s.sendInterrupt(req) })
	} else if cancelled {
		s.server.logf("session %s: skip late interrupt for settled/cancelled turn (new turn active)", s.id)
	}
}

// markRunSettledLocked 把已结算 run 记入忽略表（有界 64 条）：迟到的 chunk /
// tool / agent_end 不得再转发或结算下一轮。
func (s *acpSession) markRunSettledLocked(runID string) {
	if runID == "" {
		return
	}
	if _, ok := s.ignoreRunIDs[runID]; ok {
		return
	}
	s.ignoreRunIDs[runID] = struct{}{}
	s.settledRunOrder = append(s.settledRunOrder, runID)
	for len(s.settledRunOrder) > 64 {
		old := s.settledRunOrder[0]
		s.settledRunOrder = s.settledRunOrder[1:]
		delete(s.ignoreRunIDs, old)
	}
}

// settle 结算一个 turn（幂等）。markRunID 非空时把该 run 记入忽略表：
// 该 turn 已被收口（正常结束/取消/运行错误），之后迟到的 update / agent_end
// 必须丢弃并计数，不得再结算别的 turn 或污染下一轮。
func (s *acpSession) settle(req *turnRequest, result any, rpcErr *rpcError, markRunID string) bool {
	if req == nil {
		return false
	}
	s.mu.Lock()
	if req.settled {
		s.mu.Unlock()
		return false
	}
	rid := markRunID
	if rid == "" {
		rid = req.runID
	}
	s.markRunSettledLocked(rid)
	danglingCompaction := ""
	if s.pending == req && s.activeCompaction != "" {
		danglingCompaction = s.activeCompaction
		s.activeCompaction = ""
	}
	next := s.finishRequestLocked(req)
	s.mu.Unlock()
	if danglingCompaction != "" {
		upd := compactionUpdate{
			SessionUpdate: "compaction_update",
			CompactionID:  danglingCompaction,
			Status:        "cancelled",
		}
		if rpcErr != nil {
			upd.Status = "failed"
			upd.Error = rpcErr.Message
		}
		_ = s.server.sendUpdate(s.id, upd)
	}
	if req.reply != nil {
		req.reply(result, rpcErr)
	}
	if next != nil {
		s.server.background("next-turn", func() { s.startTurn(next) })
	}
	return true
}

// finishRequestLocked 标记 req 已结算并推进状态机；返回下一个应启动的 turn。
func (s *acpSession) finishRequestLocked(req *turnRequest) *turnRequest {
	req.settled = true
	if s.pending == req {
		s.pending = nil
		s.state = stateIdle
		if s.cancelTimer != nil {
			s.cancelTimer.Stop()
			s.cancelTimer = nil
		}
		if len(s.queue) > 0 {
			next := s.queue[0]
			s.queue = s.queue[1:]
			s.pending = next
			s.state = statePrompting
			return next
		}
		return nil
	}
	for i, q := range s.queue {
		if q == req {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			break
		}
	}
	return nil
}

// cancel 处理 session/cancel 通知：标记取消并调 bridge interrupt；
// grace 计时器兜底（3s 内无 agent_end 就直接以 cancelled 收口）。
// 同时取消排队中的 prompt（session 级取消语义）与挂起审批/表单。
func (s *acpSession) cancel() {
	s.mu.Lock()
	req := s.pending
	var queued []*turnRequest
	if len(s.queue) > 0 {
		for _, q := range s.queue {
			if !q.settled {
				q.settled = true
				queued = append(queued, q)
			}
		}
		s.queue = nil
	}
	if req == nil {
		s.mu.Unlock()
		for _, q := range queued {
			if q.reply != nil {
				q.reply(map[string]any{"stopReason": "cancelled"}, nil)
			}
		}
		// 空闲会话不向 bridge 发 interrupt：bridge 找不到运行中的 sid 时会回
		// interrupt_fallback 并中断整个 workspace（不能误伤别的会话）。
		return
	}
	req.cancelRequested = true
	s.state = stateCancelling
	if s.cancelTimer == nil {
		s.cancelTimer = time.AfterFunc(s.server.cancelGrace, func() { s.onCancelTimeout(req) })
	}
	// 只有 bridge 命令已经送达才现在发 interrupt；否则由 startTurn 返回后补发，
	// 避免 interrupt 早于本轮 run 启动而打空。
	needInterrupt := req.started
	s.mu.Unlock()

	for _, q := range queued {
		if q.reply != nil {
			q.reply(map[string]any{"stopReason": "cancelled"}, nil)
		}
	}
	// 客户端按 ACP 规范会自己对挂起的 permission 回 cancelled；先本地收口，
	// 防止迟到/错序的客户端答复触发 approve。
	s.cancelPendingApprovals(false)
	s.cancelElicitations()
	if needInterrupt {
		s.server.background("interrupt", func() { s.sendInterrupt(req) })
	}
}

func (s *acpSession) sendInterrupt(req *turnRequest) {
	_, code, err := s.server.callBridge(context.Background(), "interrupt", map[string]any{
		"workspace":  s.workspace,
		"session_id": s.id,
	})
	if err != nil {
		// 3s 兜底计时器会把本轮以 cancelled 收口
		s.server.logf("session %s: interrupt failed: %v", s.id, err)
		return
	}
	if code == "interrupt_fallback" {
		// bridge 没找到该会话 → 它中断了整个 workspace。按「本轮已无运行」尽快收口；
		// 其它会话的 run 由 bridge 的 abort 事件各自收口。
		s.server.logf("session %s: interrupt returned interrupt_fallback (bridge interrupted the whole workspace)", s.id)
		if req != nil {
			s.settle(req, map[string]any{"stopReason": "cancelled"}, nil, "")
		}
		return
	}
	if code != "" {
		s.server.logf("session %s: interrupt returned code %q", s.id, code)
	}
}

func (s *acpSession) onCancelTimeout(req *turnRequest) {
	s.mu.Lock()
	if req == nil || s.pending != req || req.settled {
		s.mu.Unlock()
		return
	}
	runID := req.runID
	s.mu.Unlock()
	s.server.logf("session %s: no agent_end within cancel grace period; settling prompt as cancelled", s.id)
	s.settle(req, map[string]any{"stopReason": "cancelled"}, nil, runID)
}

func (s *acpSession) hasActiveTurn() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending != nil || len(s.queue) > 0
}

func (s *acpSession) isPrompting() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pending != nil
}

func (s *acpSession) setMode(mode string) {
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
}

func (s *acpSession) currentMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

// abortAllTurns 在适配器关闭时把所有未完成 turn 以 cancelled 收口（不启动排队中的下一个）。
func (s *acpSession) abortAllTurns() {
	s.mu.Lock()
	var reqs []*turnRequest
	if s.pending != nil {
		s.pending.settled = true
		reqs = append(reqs, s.pending)
		s.pending = nil
	}
	for _, q := range s.queue {
		q.settled = true
		reqs = append(reqs, q)
	}
	s.queue = nil
	s.state = stateIdle
	s.activeCompaction = ""
	if s.cancelTimer != nil {
		s.cancelTimer.Stop()
		s.cancelTimer = nil
	}
	elicit := s.elicitCancels
	s.elicitCancels = map[int64]context.CancelFunc{}
	s.mu.Unlock()
	for _, cancel := range elicit {
		cancel()
	}
	for _, req := range reqs {
		if req.reply != nil {
			req.reply(map[string]any{"stopReason": "cancelled"}, nil)
		}
	}
}

// registerElicitation / unregisterElicitation / cancelElicitations 让 session/cancel
// 能收口挂起的 elicitation/create（否则请求会挂到超时，且 turn 已回复 cancelled）。
func (s *acpSession) registerElicitation(cancel context.CancelFunc) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.elicitSeq++
	id := s.elicitSeq
	if s.elicitCancels == nil {
		s.elicitCancels = map[int64]context.CancelFunc{}
	}
	s.elicitCancels[id] = cancel
	return id
}

func (s *acpSession) unregisterElicitation(id int64) {
	s.mu.Lock()
	delete(s.elicitCancels, id)
	s.mu.Unlock()
}

func (s *acpSession) cancelElicitations() {
	s.mu.Lock()
	pending := s.elicitCancels
	s.elicitCancels = map[int64]context.CancelFunc{}
	s.mu.Unlock()
	for _, cancel := range pending {
		cancel()
	}
}

// handleEvent 是 bridge 事件的会话级入口（在 bridge 读循环上串行执行）。
// 注意：这里绝不能同步调用 bridge.Call（会与读循环互相等待死锁）；
// 所有 command 调用都必须转到后台 goroutine。
func (s *acpSession) handleEvent(ev events.Event) {
	if ev == nil {
		return
	}
	// 已结算 run 的迟到事件：一律丢弃并计数（不得转发 update 或结算下一轮）。
	if runID := eventRunID(ev); runID != "" {
		s.mu.Lock()
		_, stale := s.ignoreRunIDs[runID]
		s.mu.Unlock()
		if stale {
			s.noteLateEvent("event for already-settled run " + runID)
			return
		}
	}
	switch e := ev.(type) {
	case *events.AgentStart:
		s.onAgentStart(e)
	case *events.AgentEnd:
		s.onAgentEnd(e)
	case *events.ContentChunk:
		if e.AgentTaskId != "" {
			return
		}
		if !s.hasPending() {
			s.noteLateEvent("content_chunk with no active prompt")
			return
		}
		_ = s.server.sendUpdate(s.id, contentChunkUpdate{
			SessionUpdate: "agent_message_chunk",
			Content:       textContentBlock{Type: "text", Text: e.Content},
		})
	case *events.ReasoningChunk:
		if e.AgentTaskId != "" {
			return
		}
		if !s.hasPending() {
			s.noteLateEvent("reasoning_chunk with no active prompt")
			return
		}
		_ = s.server.sendUpdate(s.id, contentChunkUpdate{
			SessionUpdate: "agent_thought_chunk",
			Content:       textContentBlock{Type: "text", Text: e.Content},
		})
	case *events.ToolStart:
		if e.AgentTaskId != "" || e.ParentCallId != "" {
			return
		}
		if !s.hasPending() {
			s.noteLateEvent("tool_run_start with no active prompt")
			return
		}
		s.onToolStart(e)
	case *events.ToolResponse:
		if e.AgentTaskId != "" || e.ParentCallId != "" {
			return
		}
		if !s.hasPending() {
			s.noteLateEvent("tool_run_end with no active prompt")
			return
		}
		s.onToolResponse(e)
	case *events.ToolApprovalRequested:
		s.onApprovalRequested(e)
	case *events.ToolApprovalResolved:
		s.onApprovalResolved(e)
	case *events.AskUserQuestion:
		s.server.handleAskUserQuestion(s, e)
	case *events.CommandResult:
		if e.AgentTaskId != "" {
			return
		}
		if !s.hasPending() {
			s.noteLateEvent("command_result with no active prompt")
			return
		}
		text := e.Result
		if e.Error != "" {
			if text != "" {
				text += "\n"
			}
			text += e.Error
		}
		if strings.TrimSpace(text) == "" {
			return
		}
		_ = s.server.sendUpdate(s.id, contentChunkUpdate{
			SessionUpdate: "agent_message_chunk",
			Content:       textContentBlock{Type: "text", Text: text},
		})
	case *events.SessionRunError:
		s.onSessionRunError(e)
	case *events.SessionPersistError:
		s.server.logf("session %s: persist error: %s", s.id, e.Error)
		if e.Error != "" && s.hasPending() {
			_ = s.server.sendUpdate(s.id, contentChunkUpdate{
				SessionUpdate: "agent_message_chunk",
				Content:       textContentBlock{Type: "text", Text: "[session persist error] " + e.Error},
			})
		}
	case *events.SessionBudgetExceeded:
		s.onBudgetExceeded(e)
	case *events.CompressStart:
		s.onCompressStart(e)
	case *events.CompressEnd:
		s.onCompressEnd(e)
	}
}

// eventRunID 取事件所属 run（用于过滤已结算 run 的迟到事件）；无 run 语义的事件返回空。
func eventRunID(ev events.Event) string {
	switch e := ev.(type) {
	case *events.AgentStart:
		return e.RunId
	case *events.AgentEnd:
		return e.RunId
	case *events.ContentChunk:
		return e.RunId
	case *events.ReasoningChunk:
		return e.RunId
	case *events.ToolStart:
		return e.RunId
	case *events.ToolResponse:
		return e.RunId
	case *events.ToolApprovalRequested:
		return e.RunId
	case *events.ToolApprovalResolved:
		return e.RunId
	case *events.AskUserQuestion:
		return e.RunId
	case *events.CommandResult:
		return e.RunId
	case *events.CompressStart:
		return e.RunId
	case *events.CompressEnd:
		return e.RunId
	}
	return ""
}

func (s *acpSession) noteLateEvent(reason string) {
	s.mu.Lock()
	s.lateEvents++
	n := s.lateEvents
	s.mu.Unlock()
	if n <= 3 || n%100 == 0 {
		s.server.logf("session %s: dropped late event (%d total): %s", s.id, n, reason)
	}
}

// onCompressStart 把 bridge compress_start 翻译成 ACP compaction_update(in_progress)。
// schema：客户端未广告 clientCapabilities.session.compaction 时 MUST NOT 发送。
func (s *acpSession) onCompressStart(e *events.CompressStart) {
	if e.AgentTaskId != "" || !s.server.supportsCompaction() {
		return
	}
	s.mu.Lock()
	if s.pending == nil {
		s.mu.Unlock()
		s.noteLateEvent("compress_start with no active prompt")
		return
	}
	prev := s.activeCompaction
	s.compactionSeq++
	id := fmt.Sprintf("compaction-%d", s.compactionSeq)
	s.activeCompaction = id
	s.mu.Unlock()
	if prev != "" {
		// 上一次压缩没有 end 就来了新的 start：给旧实体一个终态，避免客户端停在 in_progress。
		_ = s.server.sendUpdate(s.id, compactionUpdate{
			SessionUpdate: "compaction_update",
			CompactionID:  prev,
			Status:        "cancelled",
		})
	}
	_ = s.server.sendUpdate(s.id, compactionUpdate{
		SessionUpdate: "compaction_update",
		CompactionID:  id,
		Status:        "in_progress",
	})
}

// onCompressEnd 把 bridge compress_end 翻译成 ACP compaction_update 终态
// （completed / failed / cancelled——schema 要求终态必达）。
func (s *acpSession) onCompressEnd(e *events.CompressEnd) {
	if e.AgentTaskId != "" || !s.server.supportsCompaction() {
		return
	}
	s.mu.Lock()
	if s.pending == nil {
		s.mu.Unlock()
		s.noteLateEvent("compress_end with no active prompt")
		return
	}
	id := s.activeCompaction
	s.activeCompaction = ""
	if id == "" {
		s.compactionSeq++
		id = fmt.Sprintf("compaction-%d", s.compactionSeq)
	}
	s.mu.Unlock()
	upd := compactionUpdate{
		SessionUpdate: "compaction_update",
		CompactionID:  id,
		Status:        "completed",
	}
	if e.Error != "" {
		if isCanceledContextError(e.Error) {
			upd.Status = "cancelled"
		} else {
			upd.Status = "failed"
		}
		upd.Error = e.Error
	} else if strings.TrimSpace(e.Summary) != "" {
		upd.Summary = []textContentBlock{{Type: "text", Text: e.Summary}}
	}
	_ = s.server.sendUpdate(s.id, upd)
}

func (s *acpSession) onAgentStart(e *events.AgentStart) {
	if e.ParentRunId != "" || e.Depth > 0 {
		return
	}
	s.mu.Lock()
	if s.pending != nil && s.pending.runID == "" {
		s.pending.runID = e.RunId
	}
	s.runID = e.RunId
	if e.ContextWindow > 0 {
		s.contextWindow = e.ContextWindow
	}
	s.mu.Unlock()
}

func (s *acpSession) onToolStart(e *events.ToolStart) {
	info := toolCallInfo{
		name:     e.Name,
		title:    toolTitle(e.Name, e.Arguments),
		kind:     kindOf(e.Name),
		rawInput: parseToolArguments(e.Arguments),
	}
	s.mu.Lock()
	_, known := s.toolCalls[e.Id]
	s.toolCalls[e.Id] = info
	s.mu.Unlock()
	if known {
		// 审批事件先到时会先合成 tool_call（status pending）；真正的 start 到达
		// 后以 update 推进状态，避免重复创建同名 tool_call。
		_ = s.server.sendUpdate(s.id, toolCallUpdate{
			SessionUpdate: "tool_call_update",
			ToolCallID:    e.Id,
			Title:         info.title,
			Kind:          info.kind,
			Status:        "in_progress",
			RawInput:      info.rawInput,
		})
		return
	}
	_ = s.server.sendUpdate(s.id, toolCallUpdate{
		SessionUpdate: "tool_call",
		ToolCallID:    e.Id,
		Title:         info.title,
		Kind:          info.kind,
		Status:        "in_progress",
		RawInput:      info.rawInput,
	})
}

func (s *acpSession) onToolResponse(e *events.ToolResponse) {
	status := "completed"
	if e.IsError {
		status = "failed"
	}
	text := composeToolResultText(e.Result, toolDiffFromCore(e.Diff), e.Exec, e.IsError, e.ErrorCode)
	_ = s.server.sendUpdate(s.id, toolCallUpdate{
		SessionUpdate: "tool_call_update",
		ToolCallID:    e.Id,
		Status:        status,
		Content: []toolContent{{
			Type:    "content",
			Content: textContentBlock{Type: "text", Text: text},
		}},
	})
	s.mu.Lock()
	delete(s.toolCalls, e.Id)
	s.mu.Unlock()
}

func (s *acpSession) onAgentEnd(e *events.AgentEnd) {
	if e.ParentRunId != "" || e.Depth > 0 {
		return // 子运行结算不结束主 turn
	}
	s.mu.Lock()
	req := s.pending
	if req == nil {
		s.lateEvents++
		s.mu.Unlock()
		s.server.logf("session %s: ignoring stray agent_end (run %s) with no active prompt", s.id, e.RunId)
		return
	}
	if req.runID != "" && e.RunId != "" && req.runID != e.RunId {
		s.lateEvents++
		s.mu.Unlock()
		s.server.logf("session %s: agent_end run %s does not match active run %s", s.id, e.RunId, req.runID)
		return
	}
	cancelled := req.cancelRequested || s.state == stateCancelling || e.FinishReason == core.FinishReasonAbort
	contextWindow := s.contextWindow
	markRunID := e.RunId
	if markRunID == "" {
		markRunID = req.runID
	}
	s.mu.Unlock()

	if up := buildUsageUpdate(e.Usage, contextWindow); up != nil {
		_ = s.server.sendUpdate(s.id, up)
	}
	if e.FinishReason == core.FinishReasonError {
		if cancelled {
			s.settle(req, map[string]any{"stopReason": "cancelled"}, nil, markRunID)
			return
		}
		// FinishReason=error 不伪造 stopReason：以 JSON-RPC error 收口，data.code = ErrorKind
		s.settle(req, nil, mapRunError(e.Error, e.ErrorKind), markRunID)
		return
	}
	if cancelled {
		s.settle(req, map[string]any{"stopReason": "cancelled"}, nil, markRunID)
		return
	}
	if e.FinishReason == core.FinishReasonToolCall {
		s.server.logf("session %s: agent_end finish_reason=tool_call treated as end_turn (run %s)", s.id, e.RunId)
	}
	s.settle(req, map[string]any{"stopReason": stopReasonOf(e.FinishReason)}, nil, markRunID)
}

func (s *acpSession) onSessionRunError(e *events.SessionRunError) {
	s.mu.Lock()
	req := s.pending
	if req == nil {
		s.lateEvents++
		s.mu.Unlock()
		s.server.logf("session %s: session_run_error with no active prompt ignored: %s", s.id, e.Error)
		return
	}
	runID := req.runID
	cancelled := req.cancelRequested || s.state == stateCancelling
	s.mu.Unlock()
	if cancelled {
		s.settle(req, map[string]any{"stopReason": "cancelled"}, nil, runID)
		return
	}
	s.settle(req, nil, mapRunError(e.Error, e.ErrorKind), runID)
}

func (s *acpSession) onBudgetExceeded(e *events.SessionBudgetExceeded) {
	s.server.logf("session %s: session budget exceeded", s.id)
	s.mu.Lock()
	req := s.pending
	runID := ""
	if req != nil {
		runID = req.runID
	}
	s.mu.Unlock()
	if req == nil {
		return
	}
	s.settle(req, nil, mapRunError("session cost budget exceeded", codeBudgetExceeded), runID)
}
