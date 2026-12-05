package hooks

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

// asyncDispatcher 造一个 PostToolUse async handler 的派发器 + 结果通道。
func asyncDispatcher(t *testing.T, command string, deliver string) (*Dispatcher, chan AsyncResult) {
	t.Helper()
	cfg := &Config{Events: map[Event][]Group{
		EventPostToolUse: {{
			scope: scopeUser,
			Hooks: []Handler{{
				Type: "command", Name: "slow", Command: command,
				Async: true, Deliver: deliver, Timeout: 10,
			}},
		}},
	}}
	d := NewDispatcher(cfg, nil, func(string, string) {})
	ch := make(chan AsyncResult, 4)
	d.SetAsyncSink(func(r AsyncResult) { ch <- r })
	t.Cleanup(d.Close)
	return d, ch
}

// TestAsyncDispatchReturnsImmediately async 不阻塞派发：1s 的 hook 必须在 300ms 内返回。
func TestAsyncDispatchReturnsImmediately(t *testing.T) {
	d, ch := asyncDispatcher(t, "exec sleep 1", DeliverNone)
	start := time.Now()
	_ = d.ToolHooks(t.TempDir(), "s1").PostToolUse(context.Background(), events.PostToolUseContext{})
	if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
		t.Fatalf("async dispatch blocked for %v (want <300ms)", elapsed)
	}
	select {
	case res := <-ch:
		if res.Status != "ok_no_output" && res.Status != "ok" {
			t.Fatalf("async result status = %q, want ok/ok_no_output", res.Status)
		}
		if res.DurationMs < 900 {
			t.Fatalf("async result duration = %dms, want ~1000ms", res.DurationMs)
		}
		if res.DispatchWallMs != 0 {
			t.Fatalf("async DispatchWallMs = %d, want 0 (never blocks)", res.DispatchWallMs)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("async result not delivered")
	}
}

// TestAsyncDeliversContext async + deliver=context：additionalContext 进入结果通道。
func TestAsyncDeliversContext(t *testing.T) {
	cmd := `printf '{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"后台测试失败"}}'`
	d, ch := asyncDispatcher(t, cmd, DeliverContext)
	_ = d.ToolHooks(t.TempDir(), "s1").PostToolUse(context.Background(), events.PostToolUseContext{})
	select {
	case res := <-ch:
		if res.Status != "ok" {
			t.Fatalf("status = %q, want ok", res.Status)
		}
		if !strings.Contains(res.AdditionalContext, "后台测试失败") {
			t.Fatalf("AdditionalContext = %q", res.AdditionalContext)
		}
		if res.InjectedBytes == 0 {
			t.Fatal("InjectedBytes should be > 0")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("async result not delivered")
	}
}

// TestAsyncDecisionIgnored async 不改变控制流：JSON decision=block 不得让 Dispatch 阻断。
func TestAsyncDecisionIgnored(t *testing.T) {
	cmd := `printf '{"decision":"block","reason":"nope"}'`
	cfg := &Config{Events: map[Event][]Group{
		EventPostToolUse: {{
			scope: scopeUser,
			Hooks: []Handler{{Type: "command", Name: "blocker", Command: cmd, Async: true}},
		}},
	}}
	d := NewDispatcher(cfg, nil, func(string, string) {})
	ch := make(chan AsyncResult, 1)
	d.SetAsyncSink(func(r AsyncResult) { ch <- r })
	t.Cleanup(d.Close)

	out := d.Runner().Dispatch(context.Background(), EventPostToolUse,
		Payload{Cwd: t.TempDir(), SessionID: "s1", Owner: "workspace:/x"}, MatchValue{})
	if out.Decision != DecisionNone {
		t.Fatalf("async decision leaked into outcome: %v", out.Decision)
	}
	select {
	case res := <-ch:
		if res.Status != "blocked_json" {
			t.Fatalf("status = %q, want blocked_json (recorded, not applied)", res.Status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("async result not delivered")
	}
}

// TestAsyncCloseCancels 会话关闭取消在途 async（exec 让 sh 被替换，杀得掉真正的子进程）。
func TestAsyncCloseCancels(t *testing.T) {
	d, ch := asyncDispatcher(t, "exec sleep 30", DeliverNone)
	_ = d.ToolHooks(t.TempDir(), "s1").PostToolUse(context.Background(), events.PostToolUseContext{})
	time.Sleep(250 * time.Millisecond) // 让 worker 真正开始
	d.Close()
	select {
	case res := <-ch:
		if res.Status != "cancelled" {
			t.Fatalf("status = %q, want cancelled", res.Status)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("cancelled result not delivered")
	}
}

// TestAsyncStartObserverAnnounces 超过 200ms 的 async hook 发一次 start（短 hook 不发）。
func TestAsyncStartObserverAnnounces(t *testing.T) {
	cfg := &Config{Events: map[Event][]Group{
		EventPostToolUse: {{
			scope: scopeUser,
			Hooks: []Handler{{Type: "command", Name: "slow", Command: "exec sleep 0.6", Async: true, Timeout: 10}},
		}},
	}}
	d := NewDispatcher(cfg, nil, func(string, string) {})
	starts := make(chan HookRun, 2)
	d.Runner().SetStartObserver(func(run HookRun) { starts <- run })
	ch := make(chan AsyncResult, 1)
	d.SetAsyncSink(func(r AsyncResult) { ch <- r })
	t.Cleanup(d.Close)

	_ = d.ToolHooks(t.TempDir(), "s1").PostToolUse(context.Background(), events.PostToolUseContext{})
	select {
	case run := <-starts:
		if !run.Async || run.Event != EventPostToolUse || run.DispatchID == "" {
			t.Fatalf("start observer got %+v", run)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("start observer not called for a 600ms hook")
	}
	<-ch
}

// TestAsyncStartObserverSkipsFastHook 20ms 的 hook 不发 start（不闪 UI）。
func TestAsyncStartObserverSkipsFastHook(t *testing.T) {
	cfg := &Config{Events: map[Event][]Group{
		EventPostToolUse: {{
			scope: scopeUser,
			Hooks: []Handler{{Type: "command", Name: "fast", Command: "true", Async: true}},
		}},
	}}
	d := NewDispatcher(cfg, nil, func(string, string) {})
	starts := make(chan HookRun, 1)
	d.Runner().SetStartObserver(func(run HookRun) { starts <- run })
	ch := make(chan AsyncResult, 1)
	d.SetAsyncSink(func(r AsyncResult) { ch <- r })
	t.Cleanup(d.Close)

	_ = d.ToolHooks(t.TempDir(), "s1").PostToolUse(context.Background(), events.PostToolUseContext{})
	select {
	case run := <-starts:
		t.Fatalf("fast hook should not announce start, got %+v", run)
	case <-time.After(500 * time.Millisecond):
	}
	<-ch
}
