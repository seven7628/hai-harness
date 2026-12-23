package agents

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

// P0：ResponseID 跨 attempt 稳定、每个逻辑轮独立；所有 llm_* 事件都带 response_id；
// ContentChunk.Sequence 按 Response 1 起单调。
func TestP0ResponseIDStableAcrossRetries(t *testing.T) {
	failRound := func(handler func(provider.StreamEvent) error) error {
		if err := handler(provider.LLMStartEvent{Model: "m1", RequestId: "req-a"}); err != nil {
			return err
		}
		return errors.New("temporary failure")
	}
	okRound := func(handler func(provider.StreamEvent) error) error {
		if err := handler(provider.LLMStartEvent{Model: "m1", RequestId: "req-b"}); err != nil {
			return err
		}
		if err := handler(provider.LLMContentDeltaEvent{RequestId: "req-b", Delta: "a", Index: 0}); err != nil {
			return err
		}
		if err := handler(provider.LLMContentDeltaEvent{RequestId: "req-b", Delta: "b", Index: 1}); err != nil {
			return err
		}
		return handler(provider.LLMEndEvent{
			RequestId: "req-b", Model: "m1", Content: "ab",
			FinishReason: core.FinishReasonStop,
		})
	}
	p := &mockProvider{rounds: []func(func(provider.StreamEvent) error) error{failRound, okRound}}
	loop := NewAgentLoop(WithProvider(p), WithModel("m1"), WithMaxRetries(2), WithRetryBackoff(FixedBackoff(0)))

	handler, list := collectEvents()
	ac := loop.Run(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})}, handler)
	if ac.Err != nil {
		t.Fatalf("run failed: %v", ac.Err)
	}
	var respID string
	starts, ends, errs, chunks := 0, 0, 0, 0
	var seqs []uint64
	for _, ev := range *list {
		switch e := ev.(type) {
		case *events.LLMStart:
			starts++
			if e.ResponseId == "" {
				t.Fatal("LLMStart missing response_id")
			}
			if respID == "" {
				respID = e.ResponseId
			} else if e.ResponseId != respID {
				t.Fatalf("response_id changed across retry: %q vs %q", e.ResponseId, respID)
			}
		case *events.LLMError:
			errs++
			if e.ResponseId != respID {
				t.Fatalf("LLMError response_id = %q, want %q", e.ResponseId, respID)
			}
		case *events.ContentChunk:
			chunks++
			if e.ResponseId != respID {
				t.Fatalf("ContentChunk response_id = %q, want %q", e.ResponseId, respID)
			}
			seqs = append(seqs, e.Sequence)
		case *events.LLMEnd:
			ends++
			if e.ResponseId != respID {
				t.Fatalf("LLMEnd response_id = %q, want %q", e.ResponseId, respID)
			}
		}
	}
	if starts != 2 || errs != 1 || chunks != 2 || ends != 1 {
		t.Fatalf("event counts starts=%d errs=%d chunks=%d ends=%d", starts, errs, chunks, ends)
	}
	if len(seqs) != 2 || seqs[0] != 1 || seqs[1] != 2 {
		t.Fatalf("content sequence = %v, want [1 2]", seqs)
	}
}

// P0：同一 Run 多个逻辑轮（工具循环）各自独立 ResponseID。
func TestP0ResponseIDUniquePerRound(t *testing.T) {
	p := &mockProvider{rounds: []func(func(provider.StreamEvent) error) error{
		func(handler func(provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{
				RequestId: "req-1", Model: "m1", FinishReason: core.FinishReasonToolCall,
				ToolCalls: []core.ToolCall{{Id: "c1", Name: "echo", Arguments: `{}`}},
			})
		},
		func(handler func(provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{RequestId: "req-2", Model: "m1", Content: "done", FinishReason: core.FinishReasonStop})
		},
	}}
	eng := tools.NewToolEngine()
	eng.RegisterTool(context.Background(), echoTool{})
	loop := NewAgentLoop(WithProvider(p), WithModel("m1"), WithToolEngine(eng), WithMaxIterations(3))

	handler, list := collectEvents()
	ac := loop.Run(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})}, handler)
	if ac.Err != nil {
		t.Fatalf("run failed: %v", ac.Err)
	}
	seen := map[string]bool{}
	for _, ev := range *list {
		if e, ok := ev.(*events.LLMEnd); ok {
			if e.ResponseId == "" {
				t.Fatal("LLMEnd missing response_id")
			}
			seen[e.ResponseId] = true
		}
	}
	if len(seen) != 2 {
		t.Fatalf("want 2 distinct response ids across 2 rounds, got %d", len(seen))
	}
}

type cancelMidStreamProvider struct {
	started chan struct{}
}

func (p *cancelMidStreamProvider) Stream(ctx context.Context, _ *provider.StreamRequest, handler func(provider.StreamEvent) error) error {
	if err := handler(provider.LLMStartEvent{Model: "m1", RequestId: "req-1"}); err != nil {
		return err
	}
	if err := handler(provider.LLMReasoningDeltaEvent{RequestId: "req-1", Delta: "think", Index: 0}); err != nil {
		return err
	}
	if err := handler(provider.LLMContentDeltaEvent{RequestId: "req-1", Delta: "hello", Index: 0}); err != nil {
		return err
	}
	close(p.started)
	<-ctx.Done()
	return ctx.Err()
}

// P0：流式取消 → LLMError(aborted, attempt 级) + LLMCancelled(Response 终态，带已生成内容)
// + AgentEnd(cancel_reason/cancel_scope)；每个 LLMStart 有且仅有一个 Response 终态。
func TestP0CancelMidStreamEmitsLLMCancelled(t *testing.T) {
	p := &cancelMidStreamProvider{started: make(chan struct{})}
	loop := NewAgentLoop(WithProvider(p), WithModel("m1"))

	var mu sync.Mutex
	var list []events.Event
	handler := func(_ context.Context, e events.Event) {
		mu.Lock()
		list = append(list, e)
		mu.Unlock()
	}
	done := make(chan struct{})
	var ac *AgentContext
	go func() {
		ac = loop.RunStream(context.Background(), []core.Message{
			core.NewUserMessage(core.Content{Type: "text", Content: "hi"}),
		}, handler, &RunOptions{OnRunning: func(r *AgentContext) { ac = r }})
		close(done)
	}()

	select {
	case <-p.started:
	case <-time.After(5 * time.Second):
		t.Fatal("stream never started")
	}
	ac.AbortWithReason(events.CancelReasonUserStop, events.CancelScopeLLMOnly)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("run did not stop after abort")
	}

	mu.Lock()
	defer mu.Unlock()
	var start *events.LLMStart
	var cancelled *events.LLMCancelled
	var llmErr *events.LLMError
	var end *events.AgentEnd
	for _, ev := range list {
		switch e := ev.(type) {
		case *events.LLMStart:
			start = e
		case *events.LLMCancelled:
			if cancelled != nil {
				t.Fatal("more than one llm_cancelled for one response")
			}
			cancelled = e
		case *events.LLMError:
			llmErr = e
		case *events.AgentEnd:
			end = e
		}
	}
	if start == nil || start.ResponseId == "" {
		t.Fatalf("LLMStart = %+v", start)
	}
	if llmErr == nil || llmErr.ErrorKind != provider.ErrorKindAborted || llmErr.WillRetry {
		t.Fatalf("LLMError = %+v, want aborted non-retry attempt", llmErr)
	}
	if cancelled == nil {
		t.Fatal("missing llm_cancelled terminal event")
	}
	if cancelled.ResponseId != start.ResponseId || cancelled.RequestId != start.RequestId {
		t.Fatalf("llm_cancelled ids = %q/%q, start = %q/%q",
			cancelled.ResponseId, cancelled.RequestId, start.ResponseId, start.RequestId)
	}
	if cancelled.Reason != events.CancelReasonUserStop {
		t.Fatalf("llm_cancelled.reason = %q", cancelled.Reason)
	}
	if cancelled.Content != "hello" || cancelled.Reasoning != "think" {
		t.Fatalf("llm_cancelled partial = %q/%q", cancelled.Content, cancelled.Reasoning)
	}
	if end == nil || end.FinishReason != core.FinishReasonAbort {
		t.Fatalf("AgentEnd = %+v", end)
	}
	if end.CancelReason != events.CancelReasonUserStop || end.CancelScope != events.CancelScopeLLMOnly {
		t.Fatalf("AgentEnd cancel fields = %q/%q", end.CancelReason, end.CancelScope)
	}
}

// P0：退避等待中取消也必须补 LLMCancelled（否则上一 attempt 的 LLMStart 悬挂）。
func TestP0CancelDuringBackoffEmitsLLMCancelled(t *testing.T) {
	p := &scriptedProvider{fn: func(_ context.Context, handler func(provider.StreamEvent) error) error {
		if err := handler(provider.LLMStartEvent{Model: "m1", RequestId: "req-a"}); err != nil {
			return err
		}
		return errors.New("temporary failure")
	}}
	loop := NewAgentLoop(
		WithProvider(p), WithModel("m1"), WithMaxRetries(3),
		WithRetryBackoff(FixedBackoff(5*time.Second)),
	)

	errSeen := make(chan struct{}, 1)
	var mu sync.Mutex
	var list []events.Event
	handler := func(_ context.Context, e events.Event) {
		mu.Lock()
		list = append(list, e)
		mu.Unlock()
		if _, ok := e.(*events.LLMError); ok {
			select {
			case errSeen <- struct{}{}:
			default:
			}
		}
	}
	done := make(chan struct{})
	var ac *AgentContext
	go func() {
		ac = loop.RunStream(context.Background(), []core.Message{
			core.NewUserMessage(core.Content{Type: "text", Content: "hi"}),
		}, handler, &RunOptions{OnRunning: func(r *AgentContext) { ac = r }})
		close(done)
	}()

	select {
	case <-errSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("llm_error never observed")
	}
	ac.AbortWithReason(events.CancelReasonUserBargeIn, events.CancelScopeLLMOnly)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("run did not stop during backoff")
	}

	mu.Lock()
	defer mu.Unlock()
	var start *events.LLMStart
	var cancelled *events.LLMCancelled
	for _, ev := range list {
		switch e := ev.(type) {
		case *events.LLMStart:
			start = e
		case *events.LLMCancelled:
			cancelled = e
		}
	}
	if start == nil || cancelled == nil {
		t.Fatalf("start=%v cancelled=%v", start, cancelled)
	}
	if cancelled.ResponseId != start.ResponseId || cancelled.Reason != events.CancelReasonUserBargeIn {
		t.Fatalf("llm_cancelled = %+v, start = %+v", cancelled, start)
	}
}

// P0：AgentStart 透传 RunOptions 的 input_ids/turn_id。
func TestP0AgentStartCarriesInputMetadata(t *testing.T) {
	p := &mockProvider{rounds: []func(func(provider.StreamEvent) error) error{
		func(handler func(provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "ok", Model: "m1"})
		},
	}}
	loop := NewAgentLoop(WithProvider(p), WithModel("m1"))
	handler, list := collectEvents()
	loop.RunStream(context.Background(), []core.Message{
		core.NewUserMessage(core.Content{Type: "text", Content: "hi"}),
	}, handler, &RunOptions{InputIds: []string{"inp-1", "inp-2"}, TurnId: "turn-9"})

	for _, ev := range *list {
		if s, ok := ev.(*events.AgentStart); ok {
			if len(s.InputIds) != 2 || s.InputIds[0] != "inp-1" || s.TurnId != "turn-9" {
				t.Fatalf("AgentStart metadata = %+v / %q", s.InputIds, s.TurnId)
			}
			return
		}
	}
	t.Fatal("missing agent_start")
}
