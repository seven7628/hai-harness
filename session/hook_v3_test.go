package session

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/agents"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
)

// TestSessionEndHookFiresOnShutdown 会话关闭必须派发 SessionEnd（清理/归档钩子）。
func TestSessionEndHookFiresOnShutdown(t *testing.T) {
	dir := t.TempDir()
	var got events.SessionEndContext
	s, err := NewSession("s1", nil, nil,
		WithHookCwd(dir),
		WithHooks(&events.ToolHooks{SessionEnd: func(_ context.Context, sc events.SessionEndContext) {
			got = sc
		}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got.SessionId != "s1" || got.Cwd != dir || got.Reason != "other" {
		t.Fatalf("SessionEnd context = %+v", got)
	}
}

// TestNotificationHookFiresForApprovalAndQuestion 审批/提问是「需要用户介入」的
// 通知点：Session.emit 必须把它们翻译成 Notification。
func TestNotificationHookFiresForApprovalAndQuestion(t *testing.T) {
	var got []events.NotificationContext
	s, err := NewSession("s1", nil, nil,
		WithHooks(&events.ToolHooks{Notification: func(_ context.Context, nc events.NotificationContext) {
			got = append(got, nc)
		}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	h := s.wrapNotifications(nil)
	h(context.Background(), &events.ToolApprovalRequested{Id: "c1", Name: "bash", Arguments: "{\n  \"command\": \"rm -rf /\"\n}"})
	h(context.Background(), &events.AskUserQuestion{Id: "q1", Questions: []events.QuestionItem{{Id: "q1", Question: "选哪个？"}}})
	if len(got) != 2 {
		t.Fatalf("notifications = %d, want 2: %+v", len(got), got)
	}
	if got[0].Type != "permission_prompt" || got[0].Title != "Approval needed" || got[0].Message != "bash {" {
		t.Fatalf("approval notification = %+v", got[0])
	}
	if got[1].Type != "agent_needs_input" || got[1].Message != "选哪个？" {
		t.Fatalf("question notification = %+v", got[1])
	}
}

// failProvider 让 Run 在第一次请求就失败：StopFailure 的触发点。
type failProvider struct{}

func (failProvider) Stream(context.Context, *provider.StreamRequest, func(provider.StreamEvent) error) error {
	return provider.MarkPermanent(errors.New("upstream 500"))
}

func TestStopFailureHookFiresOnRunError(t *testing.T) {
	loop := agents.NewAgentLoop(
		agents.WithProvider(failProvider{}),
		agents.WithModel("mock-model"),
		agents.WithMaxIterations(1),
	)
	var got events.StopFailureContext
	s, err := NewSession("s1", loop, nil,
		WithHooks(&events.ToolHooks{StopFailure: func(_ context.Context, sc events.StopFailureContext) {
			got = sc
		}}),
	)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Ask(ctx, core.NewUserMessage(core.Content{Type: "text", Content: "hi"})); err != nil {
		t.Fatal(err)
	}
	if err := s.Run(ctx, nil); err == nil {
		t.Fatal("Run should fail")
	}
	if got.Error == "" || got.ErrorDetails == "" {
		t.Fatalf("StopFailure context = %+v", got)
	}
}
