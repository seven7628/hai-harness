package hooks

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/events"
)

// configWith 造一个只含 PreToolUse 一条 handler 的配置（user 层 = 默认可信）。
func configWith(command string) *Config {
	return &Config{Events: map[Event][]Group{
		EventPreToolUse: {{
			scope: scopeUser,
			Hooks: []Handler{{Type: "command", Command: command}},
		}},
	}}
}

// TestDispatcherSetConfigAppliesNextDispatch v2 生效语义：保存后**下一次派发**读新配置，
// 不需要重建 Dispatcher，也不等下一次 Run。
func TestDispatcherSetConfigAppliesNextDispatch(t *testing.T) {
	d := NewDispatcher(configWith("true"), nil, func(string, string) {})
	p := Payload{Cwd: t.TempDir(), SessionID: "s1", Owner: "workspace:/x"}

	run := func() []HookRun {
		out := d.Runner().Dispatch(context.Background(), EventPreToolUse, p, MatchValue{ToolName: "bash"})
		return out.Runs
	}

	if runs := run(); len(runs) != 1 || runs[0].Command != "true" {
		t.Fatalf("first dispatch = %+v, want command true", runs)
	}
	rev0 := d.Rev()
	d.SetConfig(configWith("echo second"))
	if d.Rev() != rev0+1 {
		t.Fatalf("rev = %d, want %d", d.Rev(), rev0+1)
	}
	if runs := run(); len(runs) != 1 || runs[0].Command != "echo second" {
		t.Fatalf("after SetConfig dispatch = %+v, want new command", runs)
	}
}

// TestDispatcherSetConfigEmptyStopsExecution 空配置 = 下一次派发全部跳过（保留 Dispatcher）。
func TestDispatcherSetConfigEmptyStopsExecution(t *testing.T) {
	d := NewDispatcher(configWith("true"), nil, func(string, string) {})
	p := Payload{Cwd: t.TempDir(), SessionID: "s1", Owner: "workspace:/x"}
	d.SetConfig(&Config{})
	out := d.Runner().Dispatch(context.Background(), EventPreToolUse, p, MatchValue{ToolName: "bash"})
	if len(out.Runs) != 0 {
		t.Fatalf("empty config should run nothing, got %+v", out.Runs)
	}
}

// TestPreToolUseContextIsDelivered PreToolUse 的 additionalContext 进入 result
// （agents/agent_loop.go 追加到工具结果 / 拒绝原因），不再静默丢弃。
func TestPreToolUseContextIsDelivered(t *testing.T) {
	cmd := `printf '{"hookSpecificOutput":{"hookEventName":"PreToolUse","additionalContext":"看这里"}}'`
	cfg := &Config{Events: map[Event][]Group{
		EventPreToolUse: {{scope: scopeUser, Hooks: []Handler{{Type: "command", Name: "ctx", Command: cmd}}}},
	}}
	d := NewDispatcher(cfg, nil, func(string, string) {})
	res := d.ToolHooks(t.TempDir(), "s1").PreToolUse(context.Background(), events.PreToolUseContext{})
	if !strings.Contains(res.AdditionalContext, "看这里") {
		t.Fatalf("AdditionalContext = %q", res.AdditionalContext)
	}
}
