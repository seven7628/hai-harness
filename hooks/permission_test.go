package hooks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/events"
)

func permissionDispatcher(t *testing.T, command string, failClosed bool) *Dispatcher {
	t.Helper()
	h := Handler{Type: "command", Command: command}
	if failClosed {
		h.FailureMode = "fail_closed"
	}
	return NewDispatcher(&Config{Events: map[Event][]Group{
		EventPermissionRequest: {{scope: scopeUser, Hooks: []Handler{h}}},
	}}, nil, func(string, string) {})
}

// TestPermissionRequestDecisionNested 支持 Claude 的嵌套 decision 对象。
func TestPermissionRequestDecisionNested(t *testing.T) {
	cases := []struct {
		name string
		cmd  string
		want events.PermissionDecision
	}{
		{"allow", `printf '%s' '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}'`, events.PermissionAllow},
		{"deny", `printf '%s' '{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"no writes"}}}'`, events.PermissionDeny},
		{"ask", `true`, events.PermissionAsk},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := permissionDispatcher(t, c.cmd, false)
			res := d.ToolHooks(t.TempDir(), "s1").PermissionRequest(context.Background(), events.PermissionRequestContext{
				ToolName: "bash", Arguments: `{"command":"rm -rf /"}`,
			})
			if res.Decision != c.want {
				t.Fatalf("decision = %v, want %v (reason %q)", res.Decision, c.want, res.Reason)
			}
			if c.want == events.PermissionDeny && res.Reason != "no writes" {
				t.Fatalf("deny reason = %q", res.Reason)
			}
		})
	}
}

// TestPermissionRequestFailClosed 失败即拒绝（failureMode=fail_closed）。
func TestPermissionRequestFailClosed(t *testing.T) {
	d := permissionDispatcher(t, "exit 1", true)
	res := d.ToolHooks(t.TempDir(), "s1").PermissionRequest(context.Background(), events.PermissionRequestContext{ToolName: "bash"})
	if res.Decision != events.PermissionDeny {
		t.Fatalf("fail_closed decision = %v, want Deny", res.Decision)
	}
}

// TestPermissionDeniedRuns 拒绝观测钩子要真正执行。
func TestPermissionDeniedRuns(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "denied")
	d := NewDispatcher(&Config{Events: map[Event][]Group{
		EventPermissionDenied: {{scope: scopeUser, Hooks: []Handler{{Type: "command", Command: "printf ok > " + marker}}}},
	}}, nil, func(string, string) {})
	d.ToolHooks(dir, "s1").PermissionDenied(context.Background(), events.PermissionDeniedContext{
		ToolName: "bash", Reason: "user rejected",
	})
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("PermissionDenied hook did not run: %v", err)
	}
}
