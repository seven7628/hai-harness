package tools

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// P0：审批收口事件与 ToolApprovalRequested 成对，approved/denied/timeout/cancelled 都发。
func TestP0ToolApprovalResolvedDecisions(t *testing.T) {
	newEngine := func() *Engine {
		e := NewToolEngine()
		e.RegisterTool(context.Background(), &approvalTool{
			stubTool: stubTool{BaseTool: BaseTool{Name_: "danger", Description_: "danger", Params_: map[string]any{}}, result: "OK"},
		})
		return e
	}
	cases := []struct {
		name     string
		approver events.Approver
		cancel   bool
		want     string
	}{
		{name: "approved", approver: allowApprover{}, want: events.ApprovalDecisionApproved},
		{name: "denied", approver: denyApprover{}, want: events.ApprovalDecisionDenied},
		{name: "timeout", approver: timeoutApprover{}, want: events.ApprovalDecisionTimeout},
		{name: "cancelled", approver: cancelApprover{}, cancel: true, want: events.ApprovalDecisionCancelled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEngine()
			ctx := events.WithToolContext(context.Background(), "run1", 0, nil, tc.approver, nil)
			if tc.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			var gotReq, gotRes *events.ToolApprovalResolved
			handler := func(_ context.Context, ev events.Event) {
				switch x := ev.(type) {
				case *events.ToolApprovalRequested:
					_ = x
				case *events.ToolApprovalResolved:
					gotRes = x
				}
			}
			_, err := e.Sequence(ctx, []core.ToolCall{{Id: "c1", Name: "danger", Arguments: `{}`}}, handler)
			if tc.cancel && err == nil {
				t.Fatal("canceled approval should return error")
			}
			if gotRes == nil {
				t.Fatalf("missing tool_approval_resolved (req=%v)", gotReq)
			}
			if gotRes.Decision != tc.want {
				t.Fatalf("decision = %q, want %q", gotRes.Decision, tc.want)
			}
			if gotRes.RunId != "run1" || gotRes.Id != "c1" || gotRes.Name != "danger" {
				t.Fatalf("resolved = %+v", gotRes)
			}
		})
	}
}

// cancelApprover 等待 ctx 取消（模拟会话关闭/打断时的审批等待收口）。
type cancelApprover struct{}

func (cancelApprover) BeginApproval(core.ToolCall) func(context.Context) (bool, error) {
	return func(ctx context.Context) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	}
}
