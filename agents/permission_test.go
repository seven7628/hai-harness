package agents

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/tools"
)

type guardTool struct {
	mandatory bool
	calls     int
}

func (g *guardTool) Name() string                                      { return "guard" }
func (g *guardTool) Description() string                               { return "guarded action" }
func (g *guardTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (g *guardTool) CanParallel() bool                                 { return false }
func (g *guardTool) ValidParams(context.Context, string, string) error { return nil }
func (g *guardTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (g *guardTool) Call(context.Context, string, string) (string, error) {
	g.calls++
	return "guarded", nil
}
func (g *guardTool) AfterCall(context.Context, core.ToolCall)              {}
func (g *guardTool) RequiresApproval(context.Context, core.ToolCall) bool  { return true }
func (g *guardTool) MandatoryApproval(context.Context, core.ToolCall) bool { return g.mandatory }

type fakeApprover struct {
	calls  int
	result bool
}

func (f *fakeApprover) BeginApproval(core.ToolCall) func(context.Context) (bool, error) {
	f.calls++
	return func(context.Context) (bool, error) { return f.result, nil }
}

func runWithApproval(t *testing.T, g *guardTool, mode *Mode, ap events.Approver, req events.PermissionRequestHook, denied events.PermissionDeniedHook) (*AgentContext, []events.Event) {
	t.Helper()
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), g)
	loop := NewAgentLoop(WithProvider(toolCallThenStop("guard")), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))
	h, evs := collectEvents()
	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "go"})},
		h,
		&RunOptions{Mode: mode, Approver: WrapApproverWithHooks(ap, mode, req, denied)},
	)
	return ac, *evs
}

// TestPermissionRequestAllowSkipsHuman 明确「本来要问人」的调用被 hook allow：
// 工具执行、人工审批器一次都不调用、不发 ToolApprovalRequested。
func TestPermissionRequestAllowSkipsHuman(t *testing.T) {
	g := &guardTool{}
	fake := &fakeApprover{result: false}
	var reqCalls, deniedCalls int
	ac, evs := runWithApproval(t, g, nil, fake,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			reqCalls++
			return events.PermissionRequestResult{Decision: events.PermissionAllow}
		},
		func(context.Context, events.PermissionDeniedContext) { deniedCalls++ },
	)
	if fake.calls != 0 || g.calls != 1 || reqCalls != 1 || deniedCalls != 0 {
		t.Fatalf("fake=%d tool=%d req=%d denied=%d", fake.calls, g.calls, reqCalls, deniedCalls)
	}
	for _, e := range evs {
		if _, ok := e.(*events.ToolApprovalRequested); ok {
			t.Fatal("hook allow must not emit ToolApprovalRequested")
		}
	}
	if !hasToolText(ac, "guarded") {
		t.Fatalf("tool result missing: %+v", ac.Messages)
	}
}

// TestPermissionRequestDenyWithReason hook deny：工具不执行、原因回传模型、发 PermissionDenied。
func TestPermissionRequestDenyWithReason(t *testing.T) {
	g := &guardTool{}
	fake := &fakeApprover{result: true}
	var denied events.PermissionDeniedContext
	ac, evs := runWithApproval(t, g, nil, fake,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			return events.PermissionRequestResult{Decision: events.PermissionDeny, Reason: "repo is read-only"}
		},
		func(_ context.Context, pc events.PermissionDeniedContext) { denied = pc },
	)
	if fake.calls != 0 || g.calls != 0 {
		t.Fatalf("fake=%d tool=%d, want 0/0", fake.calls, g.calls)
	}
	if denied.Reason != "repo is read-only" || denied.ToolName != "guard" {
		t.Fatalf("denied context = %+v", denied)
	}
	if !hasToolText(ac, "repo is read-only") {
		t.Fatalf("deny reason missing from tool result: %+v", ac.Messages)
	}
	for _, e := range evs {
		if _, ok := e.(*events.ToolApprovalRequested); ok {
			t.Fatal("hook deny must not emit ToolApprovalRequested")
		}
	}
}

// TestPermissionRequestAskFallsThrough ask：人工审批流程照旧，事件照发。
func TestPermissionRequestAskFallsThrough(t *testing.T) {
	g := &guardTool{}
	fake := &fakeApprover{result: true}
	var asked int
	ac, evs := runWithApproval(t, g, nil, fake,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			return events.PermissionRequestResult{Decision: events.PermissionAsk}
		}, nil,
	)
	for _, e := range evs {
		if _, ok := e.(*events.ToolApprovalRequested); ok {
			asked++
		}
	}
	if fake.calls != 1 || asked != 1 || g.calls != 1 {
		t.Fatalf("fake=%d asked=%d tool=%d, want 1/1/1", fake.calls, asked, g.calls)
	}
	if !hasToolText(ac, "guarded") {
		t.Fatalf("tool result missing")
	}
}

// TestPermissionRequestModeSemantics Auto/Block 不运行 PermissionRequest。
func TestPermissionRequestModeSemantics(t *testing.T) {
	auto := &Mode{Name: "auto", Approve: func(core.ToolCall) ApprovalDecision { return ApprovalAuto }}
	var req int
	g := &guardTool{}
	fake := &fakeApprover{result: false}
	_, _ = runWithApproval(t, g, auto, fake,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			req++
			return events.PermissionRequestResult{Decision: events.PermissionDeny}
		}, nil)
	if req != 0 || fake.calls != 0 || g.calls != 1 {
		t.Fatalf("Auto must skip hook: req=%d fake=%d tool=%d", req, fake.calls, g.calls)
	}

	block := &Mode{Name: "block", Approve: func(core.ToolCall) ApprovalDecision { return ApprovalBlock }}
	g2 := &guardTool{}
	var denied events.PermissionDeniedContext
	ac, _ := runWithApproval(t, g2, block, &fakeApprover{result: true},
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			req++
			return events.PermissionRequestResult{Decision: events.PermissionAllow}
		},
		func(_ context.Context, pc events.PermissionDeniedContext) { denied = pc },
	)
	if req != 0 || g2.calls != 0 || denied.Reason != "blocked by mode policy" {
		t.Fatalf("Block: req=%d tool=%d denied=%+v", req, g2.calls, denied)
	}
	if !hasToolText(ac, "blocked by mode policy") {
		t.Fatalf("block reason missing")
	}
}

// TestPermissionRequestMandatoryBypassesHook 强制审批工具不被 hook 放宽。
func TestPermissionRequestMandatoryBypassesHook(t *testing.T) {
	g := &guardTool{mandatory: true}
	fake := &fakeApprover{result: false}
	auto := &Mode{Name: "auto", Approve: func(core.ToolCall) ApprovalDecision { return ApprovalAuto }}
	var req int
	ac, _ := runWithApproval(t, g, auto, fake,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			req++
			return events.PermissionRequestResult{Decision: events.PermissionAllow}
		}, nil)
	if req != 0 || fake.calls != 1 || g.calls != 0 {
		t.Fatalf("mandatory must bypass hook: req=%d fake=%d tool=%d", req, fake.calls, g.calls)
	}
	if !hasToolText(ac, "user rejected") {
		t.Fatalf("mandatory denial missing: %+v", ac.Messages)
	}
}

func hasToolText(ac *AgentContext, want string) bool {
	for _, m := range ac.Messages {
		if m.Role != core.Tool {
			continue
		}
		for _, c := range m.Content {
			if strings.Contains(c.Content, want) {
				return true
			}
		}
	}
	return false
}

// TestPermissionDeniedFiresOnUserReject user 拒绝也要有 PermissionDenied（观测/审计）。
func TestPermissionDeniedFiresOnUserReject(t *testing.T) {
	g := &guardTool{}
	var denied events.PermissionDeniedContext
	_, _ = runWithApproval(t, g, nil, &fakeApprover{result: false},
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			return events.PermissionRequestResult{Decision: events.PermissionAsk}
		},
		func(_ context.Context, pc events.PermissionDeniedContext) { denied = pc },
	)
	if g.calls != 0 || denied.ToolName != "guard" || !strings.Contains(denied.Reason, "user rejected") {
		t.Fatalf("tool=%d denied=%+v", g.calls, denied)
	}
}

// TestNoApproverModeStillWorks 没有人工审批通道时，Auto/Block 的既有行为不变；
// PermissionRequest 不安装（没有可替代的决策点）。
func TestNoApproverModeStillWorks(t *testing.T) {
	auto := &Mode{Name: "auto", Approve: func(core.ToolCall) ApprovalDecision { return ApprovalAuto }}
	var req int
	g := &guardTool{}
	_, _ = runWithApproval(t, g, auto, nil,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			req++
			return events.PermissionRequestResult{Decision: events.PermissionDeny}
		}, nil)
	if req != 0 || g.calls != 1 {
		t.Fatalf("auto without approver: req=%d tool=%d, want 0/1", req, g.calls)
	}

	block := &Mode{Name: "block", Approve: func(core.ToolCall) ApprovalDecision { return ApprovalBlock }}
	g2 := &guardTool{}
	ac, _ := runWithApproval(t, g2, block, nil,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			req++
			return events.PermissionRequestResult{Decision: events.PermissionAllow}
		}, nil)
	if req != 0 || g2.calls != 0 || !hasToolText(ac, "user rejected") {
		t.Fatalf("block without approver: req=%d tool=%d", req, g2.calls)
	}
}

// TestWrapApproverWithoutPermissionHooksIsIdentity 没有任何 Permission hook 时
// 必须原样返回原有包装：不能因为会话配了别的 hook 就改变 Approver 协议。
func TestWrapApproverWithoutPermissionHooksIsIdentity(t *testing.T) {
	fake := &fakeApprover{result: true}
	if got := WrapApproverWithHooks(fake, nil, nil, nil); got != events.Approver(fake) {
		t.Fatalf("no-hook wrapper = %T, want the original approver", got)
	}
	auto := &Mode{Name: "auto", Approve: func(core.ToolCall) ApprovalDecision { return ApprovalAuto }}
	got := WrapApproverWithHooks(fake, auto, nil, nil)
	if _, ok := got.(events.DecidedApprover); ok {
		t.Fatal("no-hook mode wrapper must not implement DecidedApprover")
	}
	if _, ok := got.(permissionApprover); ok {
		t.Fatal("no-hook mode wrapper must not be a permissionApprover")
	}
}

// TestPermissionRequestPanicFallsBackToHuman 坏 hook panic 不得 kill 运行：
// 按 Ask 回落人工审批（不是 allow）。
func TestPermissionRequestPanicFallsBackToHuman(t *testing.T) {
	g := &guardTool{}
	fake := &fakeApprover{result: true}
	ac, _ := runWithApproval(t, g, nil, fake,
		func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
			panic("bad hook")
		}, nil)
	if fake.calls != 1 || g.calls != 1 {
		t.Fatalf("panic must fall back to human: fake=%d tool=%d", fake.calls, g.calls)
	}
	if !hasToolText(ac, "guarded") {
		t.Fatal("tool did not run after fallback")
	}
}
