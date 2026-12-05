package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/hooks"
	"github.com/seven7628/hai-harness/session"
)

// TestFormatAsyncHookContext 异步结果注入形态：来源头 + 正文 + 过期提醒。
func TestFormatAsyncHookContext(t *testing.T) {
	got := formatAsyncHookContext(hooks.AsyncResult{
		Event: hooks.EventPostToolUse, Name: "gofmt", DurationMs: 4200,
	}, "tests failed")
	for _, want := range []string{
		"<system-reminder>", "[automation: gofmt · PostToolUse · 4.2s]",
		"tests failed", "以当前磁盘为准", "</system-reminder>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// TestHookStatsOf 每条规则的 p50/p95/超时/失败数与最后一次。
func TestHookStatsOf(t *testing.T) {
	now := time.Now()
	runs := []hooks.HookRun{
		{Name: "gofmt", Status: "ok", DurationMs: 80, At: now.Add(-3 * time.Minute)},
		{Name: "gofmt", Status: "ok", DurationMs: 100, At: now.Add(-2 * time.Minute)},
		{Name: "gofmt", Status: "timeout", TimedOut: true, DurationMs: 4000, At: now},
		{Name: "", Status: "error", DurationMs: 10, At: now},
	}
	stats := hookStatsOf(runs)
	if len(stats) != 2 {
		t.Fatalf("stats = %+v, want 2 entries", stats)
	}
	by := map[string]hookStatView{}
	for _, s := range stats {
		by[s.Name] = s
	}
	g := by["gofmt"]
	if g.Count != 3 || g.Timeouts != 1 || g.Failures != 1 || g.P50Ms != 100 || g.P95Ms != 4000 {
		t.Fatalf("gofmt stats = %+v", g)
	}
	if g.LastStatus != "timeout" || g.LastDurationMs != 4000 {
		t.Fatalf("gofmt last = %+v", g)
	}
	if _, ok := by["(unnamed)"]; !ok {
		t.Fatalf("unnamed rule missing: %+v", stats)
	}
}

// TestOnHookAsyncResultDeliversContext async 结果 → 会话 inbox（system 消息 + HookRef），
// 并发出 hook_result{queued}。这是「异步结果怎么推回来」的端到端接线测试。
func TestOnHookAsyncResultDeliversContext(t *testing.T) {
	evCh := make(chan events.Event, 8)
	s, err := session.NewSession("sid-hook-async", nil, nil, session.WithEventHandler(func(_ context.Context, e events.Event) {
		evCh <- e
	}))
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	bs := &bridgeSession{id: "sid-hook-async", s: s}
	m := &manager{}
	m.onHookAsyncResult(bs, hooks.AsyncResult{
		Event: hooks.EventPostToolUse, Name: "gofmt", Status: "ok", DurationMs: 900,
		Deliver: hooks.DeliverContext, AdditionalContext: "tests failed",
	})

	var queued *events.HookResult
	for len(evCh) > 0 {
		if hr, ok := (<-evCh).(*events.HookResult); ok && hr.Phase == "queued" {
			queued = hr
		}
	}
	if queued == nil || queued.Bytes == 0 || queued.Name != "gofmt" {
		t.Fatalf("queued event = %+v", queued)
	}
	pending := s.PendingSnapshot()
	if len(pending) != 1 || pending[0].HookRef == nil || pending[0].Role != core.System {
		t.Fatalf("pending = %+v", pending)
	}
	if !strings.Contains(pending[0].Content[0].Content, "tests failed") ||
		!strings.Contains(pending[0].Content[0].Content, "automation") {
		t.Fatalf("injected text = %q", pending[0].Content[0].Content)
	}
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
}
