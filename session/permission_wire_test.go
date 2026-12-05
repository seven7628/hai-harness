package session

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/agents"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

type approvalProbeTool struct{ calls int }

func (t *approvalProbeTool) Name() string        { return "approval_probe" }
func (t *approvalProbeTool) Description() string { return "needs approval" }
func (t *approvalProbeTool) Parameters() any     { return map[string]any{"type": "object"} }
func (t *approvalProbeTool) CanParallel() bool   { return false }
func (t *approvalProbeTool) ValidParams(context.Context, string, string) error {
	return nil
}
func (t *approvalProbeTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (t *approvalProbeTool) Call(context.Context, string, string) (string, error) {
	t.calls++
	return "executed", nil
}
func (t *approvalProbeTool) AfterCall(context.Context, core.ToolCall) {}
func (t *approvalProbeTool) RequiresApproval(context.Context, core.ToolCall) bool {
	return true
}

type probeProvider struct{ calls int }

func (p *probeProvider) Stream(_ context.Context, _ *provider.StreamRequest, h func(provider.StreamEvent) error) error {
	p.calls++
	_ = h(provider.LLMStartEvent{})
	if p.calls == 1 {
		return h(provider.LLMEndEvent{
			FinishReason: core.FinishReasonToolCall,
			ToolCalls:    []core.ToolCall{{Id: "c1", Index: 0, Name: "approval_probe", Arguments: `{}`}},
		})
	}
	return h(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
}

// TestPermissionRequestWiredThroughSession Session 必须把 PermissionRequest/Denied
// 装进 Approver：hook deny 时工具不执行、不发 ToolApprovalRequested、原因进结果。
func TestPermissionRequestWiredThroughSession(t *testing.T) {
	tool := &approvalProbeTool{}
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), tool)
	loop := agents.NewAgentLoop(
		agents.WithProvider(&probeProvider{}),
		agents.WithToolEngine(engine),
		agents.WithModel("mock-model"),
		agents.WithMaxIterations(3),
	)
	var mu sync.Mutex
	var evs []events.Event
	var denied events.PermissionDeniedContext
	s, err := NewSession("s1", loop, nil,
		WithApprovalTimeout(time.Minute),
		WithHooks(&events.ToolHooks{
			PermissionRequest: func(context.Context, events.PermissionRequestContext) events.PermissionRequestResult {
				return events.PermissionRequestResult{Decision: events.PermissionDeny, Reason: "policy: no probe"}
			},
			PermissionDenied: func(_ context.Context, pc events.PermissionDeniedContext) {
				mu.Lock()
				denied = pc
				mu.Unlock()
			},
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Ask(ctx, core.NewUserMessage(core.Content{Type: "text", Content: "go"})); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(ctx, func(_ context.Context, e events.Event) {
		mu.Lock()
		evs = append(evs, e)
		mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if tool.calls != 0 {
		t.Fatalf("denied tool executed %d times", tool.calls)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, e := range evs {
		if _, ok := e.(*events.ToolApprovalRequested); ok {
			t.Fatal("hook deny must not emit ToolApprovalRequested")
		}
	}
	if denied.ToolName != "approval_probe" || !strings.Contains(denied.Reason, "no probe") {
		t.Fatalf("PermissionDenied context = %+v", denied)
	}
}

// TestOnlyPreToolUseKeepsApprovalProtocol 只配置 PreToolUse 时不能因为「有 hooks」
// 就安装审批包装：原有 ToolApprovalRequested → 用户批准 的协议必须保持。
func TestOnlyPreToolUseKeepsApprovalProtocol(t *testing.T) {
	tool := &approvalProbeTool{}
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), tool)
	loop := agents.NewAgentLoop(
		agents.WithProvider(&probeProvider{}),
		agents.WithToolEngine(engine),
		agents.WithModel("mock-model"),
		agents.WithMaxIterations(3),
	)
	asked := make(chan string, 1)
	s, err := NewSession("s1", loop, nil,
		WithApprovalTimeout(2*time.Second),
		WithHooks(&events.ToolHooks{PreToolUse: func(context.Context, events.PreToolUseContext) events.PreToolUseResult {
			return events.PreToolUseResult{}
		}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Ask(ctx, core.NewUserMessage(core.Content{Type: "text", Content: "go"})); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.Run(ctx, func(_ context.Context, e events.Event) {
			if ar, ok := e.(*events.ToolApprovalRequested); ok {
				select {
				case asked <- ar.Id:
				default:
				}
			}
		})
	}()
	select {
	case id := <-asked:
		if err := s.Approve(id, true); err != nil {
			t.Fatalf("Approve: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("no ToolApprovalRequested when only PreToolUse is configured")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if tool.calls != 1 {
		t.Fatalf("tool calls = %d, want 1", tool.calls)
	}
}
