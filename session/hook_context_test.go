package session

import (
	"context"
	"errors"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func newHookSession(t *testing.T, ch chan *events.HookResult) *Session {
	t.Helper()
	s, err := NewSession("s-hook-ctx", nil, nil, WithEventHandler(func(_ context.Context, e events.Event) {
		if hr, ok := e.(*events.HookResult); ok {
			select {
			case ch <- hr:
			default:
			}
		}
	}))
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

// TestPushHookContextQueues 异步结果入队 + 发 queued 事件。
func TestPushHookContextQueues(t *testing.T) {
	ch := make(chan *events.HookResult, 8)
	s := newHookSession(t, ch)
	err := s.PushHookContext(HookContext{
		Event: "PostToolUse", Name: "gofmt", Status: "ok", RunID: "run-1", DurationMs: 4200, Deliver: "context",
	}, "<system-reminder>body</system-reminder>")
	if err != nil {
		t.Fatalf("PushHookContext: %v", err)
	}
	select {
	case ev := <-ch:
		if ev.Phase != "queued" || ev.Name != "gofmt" || ev.Bytes == 0 || ev.DurationMs != 4200 {
			t.Fatalf("queued event = %+v", ev)
		}
	default:
		t.Fatal("queued event not emitted")
	}
}

// TestPushHookContextQueueFull 队列满：返回 ErrQueueFull + dropped 事件（绝不静默）。
func TestPushHookContextQueueFull(t *testing.T) {
	ch := make(chan *events.HookResult, 128)
	s := newHookSession(t, ch)
	var lastErr error
	for i := 0; i < cap(s.inbox)+5; i++ {
		lastErr = s.PushHookContext(HookContext{Event: "PostToolUse", Name: "x", Deliver: "context"}, "body")
		if lastErr != nil {
			break
		}
	}
	if !errors.Is(lastErr, ErrQueueFull) {
		t.Fatalf("lastErr = %v, want ErrQueueFull", lastErr)
	}
	sawDrop := false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Phase == "dropped" && ev.Reason == "queue full" {
			sawDrop = true
		}
	}
	if !sawDrop {
		t.Fatal("missing dropped event for queue full")
	}
}

// TestEmitHookDelivered 消费带 HookRef 的 system 消息 → delivered 事件。
func TestEmitHookDelivered(t *testing.T) {
	ch := make(chan *events.HookResult, 4)
	s := newHookSession(t, ch)
	msg := core.NewSystemMessage("async body")
	msg.HookRef = &core.HookRef{Event: "PostToolUse", Name: "gofmt", Status: "ok", DurationMs: 900}
	s.emitHookDelivered([]core.Message{msg})
	select {
	case ev := <-ch:
		if ev.Phase != "delivered" || ev.Name != "gofmt" || ev.DurationMs != 900 {
			t.Fatalf("delivered event = %+v", ev)
		}
	default:
		t.Fatal("delivered event not emitted")
	}
}

// TestShutdownDropsPendingHookContext 会话关闭时未投递的异步结果要报 dropped（不静默丢）。
func TestShutdownDropsPendingHookContext(t *testing.T) {
	ch := make(chan *events.HookResult, 8)
	s := newHookSession(t, ch)
	if err := s.PushHookContext(HookContext{Event: "PostToolUse", Name: "gofmt", Deliver: "context"}, "body"); err != nil {
		t.Fatalf("PushHookContext: %v", err)
	}
	<-ch // queued
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	sawDrop := false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Phase == "dropped" && ev.Reason == "session closed" {
			sawDrop = true
		}
	}
	if !sawDrop {
		t.Fatal("missing dropped event on shutdown")
	}
}
