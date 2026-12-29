package acp

import (
	"context"
	"encoding/json"

	"github.com/seven7628/hai-harness/events"
)

// permissionOptions 是 session/request_permission 的固定选项表（docs §5.2.7）。
var permissionOptions = []map[string]any{
	{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
	{"optionId": "allow_always", "name": "Always allow", "kind": "allow_always"},
	{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
	{"optionId": "reject_always", "name": "Reject always", "kind": "reject_always"},
}

// pendingApproval 是一条挂起的审批：bridge 在等 approve 命令，客户端在等
// session/request_permission 的答案。两边都以 toolCallID 为锚。
type pendingApproval struct {
	sessionID  string
	workspace  string
	toolCallID string
	toolName   string
	info       toolCallInfo

	// clientReqID/clientKey 在 onApprovalRequested（持有 session.mu）里分配后不再变化。
	clientReqID int64
	clientKey   string
}

// approvalReject 是关闭时必须回填 approve=false 的挂起审批。
type approvalReject struct {
	workspace  string
	sessionID  string
	toolCallID string
}

// onApprovalRequested 处理 bridge 的 tool_approval_requested（在 bridge 读循环上串行调用）。
func (s *acpSession) onApprovalRequested(e *events.ToolApprovalRequested) {
	info := toolCallInfo{
		name:     e.Name,
		title:    toolTitle(e.Name, e.Arguments),
		kind:     kindOf(e.Name),
		rawInput: parseToolArguments(e.Arguments),
	}

	s.mu.Lock()
	// 0. 没有活跃 turn（或 turn 已取消 / 事件属于已结算 run）：绝不向客户端要审批，
	// 直接回 approve=false（陈旧审批不能拖住 bridge，也不能被自动放行）。
	staleReason := ""
	if s.pending == nil {
		staleReason = "no active prompt"
	} else if s.pending.cancelRequested || s.state == stateCancelling {
		staleReason = "turn is being cancelled"
	} else if e.RunId != "" {
		if _, ignored := s.ignoreRunIDs[e.RunId]; ignored {
			staleReason = "run is already settled"
		} else if s.pending.runID != "" && s.pending.runID != e.RunId {
			staleReason = "run does not match active prompt"
		}
	}
	if staleReason != "" {
		s.mu.Unlock()
		s.server.logf("session %s: auto-denying stale approval for %s (%s): %s", s.id, e.Id, e.Name, staleReason)
		s.server.background("approve-stale", func() { s.callApprove(e.Id, false) })
		return
	}
	// 1. 会话内存 allowlist（allow_always）→ 直接批准，不打扰客户端。
	if e.Name != "" {
		if _, ok := s.allowlist[e.Name]; ok {
			s.mu.Unlock()
			s.server.logf("session %s: auto-approving %s (%s) via session allowlist", s.id, e.Name, e.Id)
			s.server.background("approve-auto", func() {
				s.callApprove(e.Id, true)
			})
			return
		}
	}
	// 2. 已有同 id 挂起审批 → 忽略重复事件。
	if _, dup := s.approvals[e.Id]; dup {
		s.mu.Unlock()
		s.server.logf("session %s: duplicate tool_approval_requested for %s ignored", s.id, e.Id)
		return
	}
	// 3. 确保 tool_call 已发出（tool_run_start 在审批之后才到；先合成 pending 卡片）。
	synthesize := false
	if _, known := s.toolCalls[e.Id]; !known {
		s.toolCalls[e.Id] = info
		synthesize = true
	}
	// 4. 注册客户端请求通道（同一个 id 用于 $/cancel_request）。
	id, ch := s.server.allocClientRequest()
	pa := &pendingApproval{
		sessionID:   s.id,
		workspace:   s.workspace,
		toolCallID:  e.Id,
		toolName:    e.Name,
		info:        info,
		clientReqID: id,
		clientKey:   canonicalIntID(id),
	}
	s.approvals[e.Id] = pa
	s.mu.Unlock()

	if synthesize {
		_ = s.server.sendUpdate(s.id, toolCallUpdate{
			SessionUpdate: "tool_call",
			ToolCallID:    e.Id,
			Title:         info.title,
			Kind:          info.kind,
			Status:        "pending",
			RawInput:      info.rawInput,
		})
	}
	s.server.background("permission", func() {
		s.runPermissionRequest(pa, ch)
	})
}

// runPermissionRequest 向客户端发 session/request_permission，等待作答后回填 bridge approve。
func (s *acpSession) runPermissionRequest(pa *pendingApproval, ch chan clientResponse) {
	// 在发请求前确认审批仍然挂起（可能在 goroutine 启动前已被 bridge 收口/取消）。
	s.mu.Lock()
	cur, stillPending := s.approvals[pa.toolCallID]
	s.mu.Unlock()
	if !stillPending || cur != pa {
		s.server.dropClientRequest(pa.clientKey)
		return
	}
	params := map[string]any{
		"sessionId": s.id,
		"toolCall": map[string]any{
			"toolCallId": pa.toolCallID,
			"title":      pa.info.title,
			"kind":       pa.info.kind,
			"rawInput":   pa.info.rawInput,
		},
		"options": permissionOptions,
	}
	if err := s.server.sendClientRequest(pa.clientReqID, "session/request_permission", params); err != nil {
		s.server.logf("session %s: failed to send request_permission for %s: %v", s.id, pa.toolCallID, err)
		// 客户端写不出去 = 客户端已断；按拒绝处理（不能挂死 bridge）。
		s.resolveApproval(pa, false, false)
		return
	}
	var resp clientResponse
	select {
	case resp = <-ch:
	case <-s.server.lifeCtx.Done():
		return // 关闭路径统一处理挂起审批
	}
	if resp.synthetic {
		// bridge 已先收口（超时/取消/拒绝）或适配器关闭：不重复发 approve。
		return
	}
	approve, remember, reason := parsePermissionResponse(resp)
	if reason != "" {
		s.server.logf("session %s: permission %s for %s treated as reject: %s", s.id, pa.toolCallID, pa.toolName, reason)
	}
	s.resolveApproval(pa, approve, remember)
}

// parsePermissionResponse 把客户端答复映射为 (allow, rememberToolName, logReason)。
// 非法/未知答复一律按拒绝处理并留下原因（不静默）。
func parsePermissionResponse(resp clientResponse) (approve, remember bool, reason string) {
	if resp.err != nil {
		return false, false, "client returned error: " + resp.err.Message
	}
	if len(resp.result) == 0 {
		return false, false, "empty result"
	}
	var out struct {
		Outcome struct {
			Outcome  string `json:"outcome"`
			OptionID string `json:"optionId"`
		} `json:"outcome"`
	}
	if err := json.Unmarshal(resp.result, &out); err != nil {
		return false, false, "invalid result JSON: " + err.Error()
	}
	switch out.Outcome.Outcome {
	case "selected":
		switch out.Outcome.OptionID {
		case "allow_once":
			return true, false, ""
		case "allow_always":
			return true, true, ""
		case "reject_once", "reject_always":
			return false, false, ""
		default:
			return false, false, "unknown optionId " + quote(out.Outcome.OptionID)
		}
	case "cancelled":
		return false, false, ""
	default:
		return false, false, "unknown outcome " + quote(out.Outcome.Outcome)
	}
}

// resolveApproval 把客户端决定回填 bridge（仅当该审批仍挂起）。
func (s *acpSession) resolveApproval(pa *pendingApproval, approve, remember bool) {
	s.mu.Lock()
	cur, ok := s.approvals[pa.toolCallID]
	if !ok || cur != pa {
		s.mu.Unlock()
		return // bridge 已先行收口（tool_approval_resolved）或已取消：不重复 approve
	}
	delete(s.approvals, pa.toolCallID)
	if remember && pa.toolName != "" {
		s.allowlist[pa.toolName] = struct{}{}
	}
	s.mu.Unlock()
	s.callApprove(pa.toolCallID, approve)
}

func (s *acpSession) callApprove(toolCallID string, approve bool) {
	_, code, err := s.server.callBridge(context.Background(), "approve", map[string]any{
		"workspace":  s.workspace,
		"session_id": s.id,
		"id":         toolCallID,
		"approve":    approve,
	})
	if err != nil {
		s.server.logf("session %s: approve %s=%v failed: %v", s.id, toolCallID, approve, err)
		return
	}
	if code != "" {
		s.server.logf("session %s: approve %s=%v returned code %q", s.id, toolCallID, approve, code)
	}
}

// onApprovalResolved 处理 bridge 的 tool_approval_resolved：若客户端请求仍挂起，
// 通知客户端取消（$/cancel_request）并丢弃挂起项；绝不再发第二次 approve。
func (s *acpSession) onApprovalResolved(e *events.ToolApprovalResolved) {
	s.mu.Lock()
	pa := s.approvals[e.Id]
	if pa != nil {
		delete(s.approvals, e.Id)
	}
	s.mu.Unlock()
	if pa == nil {
		return // 正常路径：我们刚 approve 完，bridge 回执
	}
	s.server.logf("session %s: bridge resolved approval %s as %q before the client answered; cancelling client request", s.id, e.Id, e.Decision)
	s.server.cancelClientRequest(pa.clientReqID, true)
}

// cancelPendingApprovals 在 session/cancel 时清空挂起审批（客户端按 ACP 规范会
// 对挂起的 permission 请求回 cancelled；这里先本地收口，防止迟到答复触发 approve）。
func (s *acpSession) cancelPendingApprovals(sendCancelRequest bool) {
	s.mu.Lock()
	var ids []int64
	for id, pa := range s.approvals {
		delete(s.approvals, id)
		ids = append(ids, pa.clientReqID)
	}
	s.mu.Unlock()
	for _, id := range ids {
		s.server.cancelClientRequest(id, sendCancelRequest)
	}
}

// drainApprovalsForShutdown 清空并返回所有挂起审批（关闭时逐条回填 approve=false）。
func (s *acpSession) drainApprovalsForShutdown() []approvalReject {
	s.mu.Lock()
	out := make([]approvalReject, 0, len(s.approvals))
	for id, pa := range s.approvals {
		delete(s.approvals, id)
		out = append(out, approvalReject{workspace: pa.workspace, sessionID: pa.sessionID, toolCallID: id})
	}
	s.mu.Unlock()
	return out
}

// allowlisted 查询会话内存 allowlist（测试/诊断用）。
func (s *acpSession) allowlisted(name string) bool {
	if name == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.allowlist[name]
	return ok
}

// pendingClientRequestIDs 用于调试/测试：当前挂起的 permission 客户端请求 id。
func (s *acpSession) pendingPermissionIDs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int64, 0, len(s.approvals))
	for _, pa := range s.approvals {
		out = append(out, pa.clientReqID)
	}
	return out
}
