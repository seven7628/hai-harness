package agents

import (
	"context"
	"fmt"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// permissionApprover 在「本来就要问人」的审批分支前插入 PermissionRequest hook。
//
// 它**不改变**哪些调用需要审批：NeedsApproval 只在外层类型上按 inner 的
// ApprovalPolicy 原样委托（见 permissionPolicyApprover），工具自声明/MandatoryApproval
// 路径保持原样。它只回答一个问题：这个人本来要被问的调用，hook 能不能替人决定。
//
// 模式语义：
//   - ApprovalAuto  → 放行（本来就不会进审批；兜底）
//   - ApprovalBlock → 拒绝，hook 不运行（硬策略不可放宽）；只派发 PermissionDenied
//   - ApprovalRequired → 运行 hook；allow/deny 直接决定，ask 回落 inner
//
// MandatoryApproval 由 tools.unwrapApprover 剥掉本包装（Unwrap），hook 永远不能
// 绕过强制人工审批。
type permissionApprover struct {
	inner  events.Approver
	req    events.PermissionRequestHook
	denied events.PermissionDeniedHook
}

// permissionPolicyApprover 保留 inner 的 ApprovalPolicy 能力。
// 如果 inner 没有 ApprovalPolicy（normal 模式的工具自声明路径），我们**不能**实现
// NeedsApproval——否则引擎会以为策略说“不审批”，把工具自声明的审批全部关掉。
type permissionPolicyApprover struct{ permissionApprover }

func (p permissionPolicyApprover) NeedsApproval(call core.ToolCall) bool {
	if ap, ok := p.inner.(events.ApprovalPolicy); ok {
		return ap.NeedsApproval(call)
	}
	return true // 不应到达：只在 inner 实现时构造
}

// WrapApproverWithHooks 在模式包装之外再包一层 PermissionRequest/Denied。
// inner 为空（没有人工审批通道）时返回 nil：现状的 fail-closed 语义不变。
func WrapApproverWithHooks(inner events.Approver, mode *Mode,
	req events.PermissionRequestHook, denied events.PermissionDeniedHook,
) events.Approver {
	if inner == nil {
		// 没有人工审批通道：保持原有「模式包装独自工作」的行为（Auto/Block 仍生效），
		// 不安装 PermissionRequest —— 没有要问的人，hook 也就没有可替代的决策点。
		return WrapApprover(nil, mode)
	}
	base := WrapApprover(inner, mode)
	if req == nil && denied == nil {
		return base
	}
	p := permissionApprover{inner: base, req: req, denied: denied}
	if _, ok := base.(events.ApprovalPolicy); ok {
		return permissionPolicyApprover{p}
	}
	return p
}

func (p permissionApprover) Unwrap() events.Approver { return p.inner }

// approvalDecisionFor 读取 modeApprover 的策略结论；非 mode 包装 = Required。
func (p permissionApprover) approvalDecisionFor(call core.ToolCall) ApprovalDecision {
	if md, ok := p.inner.(interface {
		approvalDecision(core.ToolCall) ApprovalDecision
	}); ok {
		return md.approvalDecision(call)
	}
	return ApprovalRequired
}

func (p permissionApprover) BeginApproval(call core.ToolCall) func(context.Context) (bool, error) {
	wait, _, err := p.begin(context.Background(), call)
	if err != nil {
		return func(context.Context) (bool, error) { return false, err }
	}
	return wait
}

func (p permissionApprover) BeginApprovalWithContext(ctx context.Context, call core.ToolCall) (func(context.Context) (bool, error), error) {
	wait, _, err := p.begin(ctx, call)
	return wait, err
}

// BeginApprovalDecided 直接给出 hook 的决定；engine 见到 decided=true 会跳过
// ToolApprovalRequested（自动决策不是「等待」）。
func (p permissionApprover) BeginApprovalDecided(ctx context.Context, call core.ToolCall) (func(context.Context) (bool, error), bool, error) {
	return p.begin(ctx, call)
}

func (p permissionApprover) begin(ctx context.Context, call core.ToolCall) (func(context.Context) (bool, error), bool, error) {
	switch p.approvalDecisionFor(call) {
	case ApprovalAuto:
		return allowWait, true, nil
	case ApprovalBlock:
		// 硬拒绝：hook 不得把 Block 改成 allow；只做一次拒绝观测。
		reason := "blocked by mode policy"
		p.deny(ctx, call, reason)
		return deniedWait(reason), true, nil
	}

	if p.req != nil {
		pc := events.PermissionRequestContext{
			CallId:    call.Id,
			ToolName:  call.Name,
			Arguments: call.Arguments,
		}
		if tc := events.ToolContextFrom(ctx); tc != nil {
			pc.RunId = tc.RunId
		}
		// runner 内部已按 failureMode 归一：异常默认 Ask（fail-open 的安全解释是
		// “别替人做决定”），fail_closed 会返回 Deny。直接回调再包一层 panic 兜底。
		res, _ := callPermissionRequest(p.req, ctx, pc)
		switch res.Decision {
		case events.PermissionAllow:
			return allowWait, true, nil
		case events.PermissionDeny:
			reason := res.Reason
			if reason == "" {
				reason = "denied by PermissionRequest hook"
			}
			p.deny(ctx, call, reason)
			return deniedWait(reason), true, nil
		}
	}

	// Ask / 无 hook：走原人工审批流程。
	var (
		wait func(context.Context) (bool, error)
		err  error
	)
	if ca, ok := p.inner.(events.ContextualApprover); ok {
		wait, err = ca.BeginApprovalWithContext(ctx, call)
	} else {
		wait = p.inner.BeginApproval(call)
	}
	if err != nil {
		return nil, false, err
	}
	if wait == nil {
		return nil, false, fmt.Errorf("approver returned nil wait function for call %q", call.Id)
	}
	return p.observeDenied(ctx, call, wait), false, nil
}

// observeDenied 用户拒绝时补一条 PermissionDenied；超时/abort 不算拒绝。
func (p permissionApprover) observeDenied(ctx context.Context, call core.ToolCall, wait func(context.Context) (bool, error)) func(context.Context) (bool, error) {
	return func(wctx context.Context) (bool, error) {
		ok, err := wait(wctx)
		if err == nil && !ok {
			p.deny(wctx, call, "user rejected the tool call")
		}
		return ok, err
	}
}

func (p permissionApprover) deny(ctx context.Context, call core.ToolCall, reason string) {
	if p.denied == nil {
		return
	}
	pc := events.PermissionDeniedContext{
		CallId:    call.Id,
		ToolName:  call.Name,
		Arguments: call.Arguments,
		Reason:    reason,
	}
	if tc := events.ToolContextFrom(ctx); tc != nil {
		pc.RunId = tc.RunId
	}
	callPermissionDenied(p.denied, ctx, pc)
}

func allowWait(context.Context) (bool, error) { return true, nil }
func deniedWait(reason string) func(context.Context) (bool, error) {
	return func(context.Context) (bool, error) {
		return false, &events.ApprovalDeniedError{Reason: reason}
	}
}

// approvalDecision modeApprover 的策略结论（供 PermissionRequest 包装读取）。
func (m modeApprover) approvalDecision(call core.ToolCall) ApprovalDecision {
	if m.mode == nil || m.mode.Approve == nil {
		return ApprovalRequired
	}
	return m.mode.Approve(call)
}
