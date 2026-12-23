package session

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/agents"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

// P0：Submit 带 InputID/TurnID/Source，重复 InputID 幂等；队列元数据与消息对齐。
func TestP0SubmitInputMetadataAndIdempotency(t *testing.T) {
	s, err := NewSession("s-submit", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })

	in := Input{
		ID: "inp-1", TurnID: "turn-1", Source: "voice",
		Message: core.NewUserMessage(core.Content{Type: "text", Content: "hello"}),
	}
	if err := s.Submit(context.Background(), in); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	// 重复 InputID：幂等返回 nil，不重复入队。
	if err := s.Submit(context.Background(), in); err != nil {
		t.Fatalf("duplicate Submit: %v", err)
	}
	if got := s.PendingCount(); got != 1 {
		t.Fatalf("PendingCount = %d, want 1 (duplicate must be idempotent)", got)
	}
	entries, ok := s.takeBatchEntries(context.Background())
	if !ok || len(entries) != 1 {
		t.Fatalf("takeBatchEntries = %v ok=%v", entries, ok)
	}
	if entries[0].meta.ID != "inp-1" || entries[0].meta.TurnID != "turn-1" || entries[0].meta.Source != "voice" {
		t.Fatalf("meta = %+v", entries[0].meta)
	}

	// Ask 自动生成 InputID + Source=text。
	if err := s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: "text", Content: "ask"})); err != nil {
		t.Fatalf("Ask: %v", err)
	}
	entries, ok = s.takeBatchEntries(context.Background())
	if !ok || len(entries) != 1 || entries[0].meta.ID == "" || entries[0].meta.Source != "text" {
		t.Fatalf("Ask meta = %+v", entries)
	}
}

type p0StopProvider struct{}

func (p0StopProvider) Stream(_ context.Context, _ *provider.StreamRequest, h func(provider.StreamEvent) error) error {
	_ = h(provider.LLMStartEvent{Model: "m1", RequestId: "req-1"})
	return h(provider.LLMEndEvent{RequestId: "req-1", Model: "m1", Content: "ok", FinishReason: core.FinishReasonStop})
}

// P0：UserInputsConsumed 与 AgentStart 携带同一批 input_ids/turn_id/sources。
func TestP0RunEmitsInputMetadata(t *testing.T) {
	loop := agents.NewAgentLoop(agents.WithProvider(p0StopProvider{}), agents.WithModel("m1"))
	var mu sync.Mutex
	var consumed *events.UserInputsConsumed
	var started *events.AgentStart
	// Session 级事件（UserInputsConsumed）走 WithEventHandler；Run 级事件（AgentStart）
	// 走 Run handler —— 生产宿主两者都汇入同一个 bs.emit（main.go）。
	s, err := NewSession("s-meta", loop, nil, WithEventHandler(func(_ context.Context, e events.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev, ok := e.(*events.UserInputsConsumed); ok && !ev.Injected {
			consumed = ev
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })

	if err := s.Submit(context.Background(), Input{
		ID: "inp-v", TurnID: "turn-v", Source: "voice",
		Message: core.NewUserMessage(core.Content{Type: "text", Content: "hello"}),
	}); err != nil {
		t.Fatalf("Submit: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Run(ctx, func(_ context.Context, e events.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev, ok := e.(*events.AgentStart); ok && ev.ParentRunId == "" {
			started = ev
		}
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if consumed == nil || len(consumed.InputIds) != 1 || consumed.InputIds[0] != "inp-v" ||
		consumed.TurnId != "turn-v" || len(consumed.Sources) != 1 || consumed.Sources[0] != "voice" {
		t.Fatalf("UserInputsConsumed metadata = %+v", consumed)
	}
	if started == nil || len(started.InputIds) != 1 || started.InputIds[0] != "inp-v" || started.TurnId != "turn-v" {
		t.Fatalf("AgentStart metadata = %+v", started)
	}
}

type p0BlockProvider struct {
	started chan struct{}
	mu      sync.Mutex
	calls   int
}

func (p *p0BlockProvider) Stream(ctx context.Context, _ *provider.StreamRequest, h func(provider.StreamEvent) error) error {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.mu.Unlock()
	if err := h(provider.LLMStartEvent{Model: "m1", RequestId: "req"}); err != nil {
		return err
	}
	if call == 1 {
		close(p.started)
		<-ctx.Done()
		return ctx.Err()
	}
	return h(provider.LLMEndEvent{Model: "m1", RequestId: "req", Content: "second", FinishReason: core.FinishReasonStop})
}

// P0：同会话并发 Run 被 ErrRunInProgress 拒绝（不依赖 Locker）。
func TestP0RunConcurrentGuard(t *testing.T) {
	p := &p0BlockProvider{started: make(chan struct{})}
	loop := agents.NewAgentLoop(agents.WithProvider(p), agents.WithModel("m1"))
	s, err := NewSession("s-run-guard", loop, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	if err := s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: "text", Content: "hi"})); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, nil) }()
	select {
	case <-p.started:
	case <-time.After(3 * time.Second):
		t.Fatal("first run never started")
	}
	if err := s.Run(context.Background(), nil); !errors.Is(err, ErrRunInProgress) {
		t.Fatalf("second concurrent Run = %v, want ErrRunInProgress", err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("first run did not stop")
	}
}

// P0：运行已 abort 时 pollInputs 不得 drain 新输入（R10「打断后发消息没反应」）。
func TestP0PollInputsSkipsWhenAborted(t *testing.T) {
	p := &p0BlockProvider{started: make(chan struct{})}
	loop := agents.NewAgentLoop(agents.WithProvider(p), agents.WithModel("m1"))
	s, err := NewSession("s-poll-abort", loop, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	if err := s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: "text", Content: "first"})); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.Run(context.Background(), nil) }()
	select {
	case <-p.started:
	case <-time.After(3 * time.Second):
		t.Fatal("run never started")
	}
	// 模拟 Ask(WithInterrupt)：先 abort 旧 run，再提交新输入。
	s.InterruptWithReason(events.CancelReasonUserBargeIn, events.CancelScopeLLMOnly)
	if err := s.Submit(context.Background(), Input{
		ID: "inp-after-abort", Source: "voice",
		Message: core.NewUserMessage(core.Content{Type: "text", Content: "second"}),
	}); err != nil {
		t.Fatal(err)
	}
	if got := s.pollInputs(context.Background()); len(got) != 0 {
		t.Fatalf("pollInputs drained inputs while aborted: %+v", got)
	}
	if got := s.PendingCount(); got != 1 {
		t.Fatalf("pending after aborted poll = %d, want 1", got)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("run did not finish")
	}
	// Run 循环在旧 run 返回后应取走这批输入并再跑一次（provider 第 2 次返回 stop）。
	p.mu.Lock()
	calls := p.calls
	p.mu.Unlock()
	if calls < 2 {
		t.Fatalf("provider calls = %d, want >=2（旧 run 退出后新输入应触发下一轮）", calls)
	}
}

// P0：审批等待中打断 → ToolApprovalResolved{cancelled}、AgentEnd abort、runTools 不误判 stop。
func TestP0ApprovalCancelResolvesAndAborts(t *testing.T) {
	tool := &approvalProbeTool{}
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), tool)
	loop := agents.NewAgentLoop(
		agents.WithProvider(&probeProvider{}),
		agents.WithToolEngine(engine),
		agents.WithModel("m1"),
		agents.WithMaxIterations(3),
	)
	s, err := NewSession("s-approval-cancel", loop, nil, WithApprovalTimeout(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	if err := s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: "text", Content: "go"})); err != nil {
		t.Fatal(err)
	}

	asked := make(chan string, 1)
	var mu sync.Mutex
	var resolved *events.ToolApprovalResolved
	var end *events.AgentEnd
	done := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		done <- s.Run(ctx, func(_ context.Context, e events.Event) {
			mu.Lock()
			defer mu.Unlock()
			switch ev := e.(type) {
			case *events.ToolApprovalRequested:
				select {
				case asked <- ev.Id:
				default:
				}
			case *events.ToolApprovalResolved:
				resolved = ev
			case *events.AgentEnd:
				end = ev
			}
		})
	}()
	var id string
	select {
	case id = <-asked:
	case <-time.After(3 * time.Second):
		t.Fatal("no approval requested")
	}
	s.InterruptWithReason(events.CancelReasonUserStop, events.CancelScopeLLMOnly)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run after abort = %v, want nil (abort is not failure)", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not finish after approval cancel")
	}
	mu.Lock()
	defer mu.Unlock()
	if resolved == nil || resolved.Id != id || resolved.Decision != events.ApprovalDecisionCancelled {
		t.Fatalf("ToolApprovalResolved = %+v (id=%q)", resolved, id)
	}
	if end == nil || end.FinishReason != core.FinishReasonAbort ||
		end.CancelReason != events.CancelReasonUserStop || end.CancelScope != events.CancelScopeLLMOnly {
		t.Fatalf("AgentEnd = %+v", end)
	}
	if tool.calls != 0 {
		t.Fatalf("canceled tool executed %d times", tool.calls)
	}
}
