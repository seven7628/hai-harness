package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func v3Dispatcher(t *testing.T, ev Event, command string) *Dispatcher {
	t.Helper()
	return NewDispatcher(&Config{Events: map[Event][]Group{
		ev: {{scope: scopeUser, Hooks: []Handler{{Type: "command", Command: command}}}},
	}}, nil, func(string, string) {})
}

// TestPostToolUseFailureInjectsContext 工具失败后的 additionalContext 必须进入
// 返回给模型的失败结果（否则「失败后给修复建议」是空承诺）。
func TestPostToolUseFailureInjectsContext(t *testing.T) {
	cmd := `printf '%s' '{"hookSpecificOutput":{"hookEventName":"PostToolUseFailure","additionalContext":"retry with rg"}}'`
	d := v3Dispatcher(t, EventPostToolUseFailure, cmd)
	res := d.ToolHooks(t.TempDir(), "s1").PostToolUseFailure(
		context.Background(),
		events.PostToolUseContext{
			Call: core.ToolCall{Id: "c1", Name: "bash"}, Arguments: `{"command":"grep"}`,
			Result: "not found", IsError: true,
		},
	)
	if !strings.Contains(res.AdditionalContext, "retry with rg") {
		t.Fatalf("PostToolUseFailure context missing: %q", res.AdditionalContext)
	}
}

// TestV3ObservationalHooksRun SessionEnd / StopFailure / PostCompact 都要真正派发；
// 它们的输出被忽略，但命令必须执行（否则清理/告警链路是空的）。
func TestV3ObservationalHooksRun(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		ev   Event
		call func(d *Dispatcher, path string)
	}{
		{EventSessionEnd, func(d *Dispatcher, path string) {
			d.ToolHooks(dir, "s1").SessionEnd(context.Background(), events.SessionEndContext{Reason: "other"})
		}},
		{EventStopFailure, func(d *Dispatcher, path string) {
			d.ToolHooks(dir, "s1").StopFailure(context.Background(), events.StopFailureContext{Error: "rate_limit", ErrorDetails: "429"})
		}},
		{EventPostCompact, func(d *Dispatcher, path string) {
			d.ToolHooks(dir, "s1").PostCompact(context.Background(), events.PostCompactContext{Trigger: "auto", CompactSummary: "s"})
		}},
	}
	for i, c := range cases {
		marker := filepath.Join(dir, "marker-"+string(rune('a'+i)))
		d := v3Dispatcher(t, c.ev, "printf ok > "+marker)
		c.call(d, marker)
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("%s did not run: %v", c.ev, err)
		}
	}
}

// TestNotificationIsForcedAsync Notification 挂在事件派发路径上：即使配置没写
// async，也必须立刻返回并在后台执行。
func TestNotificationIsForcedAsync(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "notification-marker")
	d := v3Dispatcher(t, EventNotification, "sleep 0.15; printf ok > "+marker)
	start := time.Now()
	d.ToolHooks(dir, "s1").Notification(context.Background(), events.NotificationContext{
		Type: "permission_prompt", Title: "Approval", Message: "bash",
	})
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("Notification blocked the event path for %v", elapsed)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Notification hook never ran")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
