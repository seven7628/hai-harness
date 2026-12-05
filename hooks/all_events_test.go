package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// TestAllEventAnchors 每个公开事件都有 Anchor，且权限/async/超时约束自洽。
// 新增事件忘了登记（Anchor 缺失）会让 Dispatch 直接返回 unknown event —— 这条
// 测试是「事件矩阵完整性」的第一道闸。
func TestAllEventAnchors(t *testing.T) {
	all := []Event{
		EventSessionStart, EventUserPromptSubmit, EventPreToolUse, EventPostToolUse,
		EventPostToolUseFailure, EventPostToolBatch, EventPreCompact, EventPostCompact,
		EventStop, EventStopFailure, EventNotification, EventSessionEnd,
		EventPermissionRequest, EventPermissionDenied,
		EventTaskCreated, EventTaskCompleted, EventUserPromptExpansion, EventFileChanged,
	}
	if len(Anchors) != len(all) {
		t.Fatalf("Anchors has %d entries, test matrix has %d — 新增/删除事件必须同步更新测试", len(Anchors), len(all))
	}
	for _, ev := range all {
		a, ok := ev.Anchor()
		if !ok {
			t.Fatalf("%s: missing Anchor", ev)
		}
		if a.Event != ev {
			t.Fatalf("%s: Anchor.Event = %s", ev, a.Event)
		}
		if a.DefaultTimeout <= 0 {
			t.Fatalf("%s: default timeout must be positive", ev)
		}
		if a.AsyncAllowed && a.Authority != AuthorityContext {
			t.Fatalf("%s: async allowed on non-context authority %s", ev, a.Authority)
		}
		if a.CanBlock && a.Authority != AuthorityDecision {
			t.Fatalf("%s: CanBlock requires Decision authority, got %s", ev, a.Authority)
		}
		if a.Authority == AuthorityWindowed && (a.AsyncAllowed || a.ForceAsync) {
			t.Fatalf("%s: windowed events cannot be async", ev)
		}
		if a.ForceAsync && !a.AsyncAllowed {
			t.Fatalf("%s: ForceAsync must be AsyncAllowed", ev)
		}
		if a.Sync && a.ForceAsync {
			t.Fatalf("%s: Sync and ForceAsync are mutually exclusive", ev)
		}
	}
}

type allEventCase struct {
	ev      Event
	matcher string
	call    func(ctx context.Context, h *events.ToolHooks)
	want    map[string]any
}

// TestAllEventsReceivePayload 端到端覆盖全部 18 个事件：
// 适配层组装 payload → 外部命令收到 stdin → 每个事件的契约字段都在。
// 这是「所有 hooks 的完整测试」的公共矩阵；各事件的决策语义在各自的 _test.go 里。
func TestAllEventsReceivePayload(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, ".env")
	if err := os.WriteFile(file, []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	toolCall := core.ToolCall{Id: "call-1", Name: "bash", Arguments: `{"command":"echo hi"}`}

	cases := []allEventCase{
		{EventSessionStart, "startup", func(ctx context.Context, h *events.ToolHooks) {
			h.SessionStart(ctx, events.SessionStartContext{SessionId: "s1", Cwd: dir, Source: "startup"})
		}, map[string]any{"source": "startup"}},
		{EventUserPromptSubmit, "hello", func(ctx context.Context, h *events.ToolHooks) {
			h.UserPromptSubmit(ctx, events.UserPromptSubmitContext{SessionId: "s1", Cwd: dir, Prompt: "hello"})
		}, map[string]any{"prompt": "hello"}},
		{EventPreToolUse, "bash", func(ctx context.Context, h *events.ToolHooks) {
			h.PreToolUse(ctx, events.PreToolUseContext{Call: toolCall, Arguments: toolCall.Arguments})
		}, map[string]any{"tool_name": "bash", "tool_use_id": "call-1", "tool_input.command": "echo hi"}},
		{EventPostToolUse, "bash", func(ctx context.Context, h *events.ToolHooks) {
			h.PostToolUse(ctx, events.PostToolUseContext{Call: toolCall, Arguments: toolCall.Arguments, Result: "ok"})
		}, map[string]any{"tool_name": "bash", "tool_response.is_error": false, "tool_response.text": "ok"}},
		{EventPostToolUseFailure, "bash", func(ctx context.Context, h *events.ToolHooks) {
			h.PostToolUseFailure(ctx, events.PostToolUseContext{Call: toolCall, Arguments: toolCall.Arguments, Result: "boom", IsError: true})
		}, map[string]any{"tool_name": "bash", "error": "boom"}},
		{EventPostToolBatch, "", func(ctx context.Context, h *events.ToolHooks) {
			h.PostToolBatch(ctx, []events.ToolRunResult{{Name: "bash", CallID: "call-1", Result: "ok"}})
		}, nil},
		{EventPreCompact, "", func(ctx context.Context, h *events.ToolHooks) {
			h.PreCompact(ctx)
		}, nil},
		{EventPostCompact, "auto", func(ctx context.Context, h *events.ToolHooks) {
			h.PostCompact(ctx, events.PostCompactContext{Trigger: "auto", CompactSummary: "summary"})
		}, map[string]any{"trigger": "auto", "compact_summary": "summary"}},
		{EventStop, "", func(ctx context.Context, h *events.ToolHooks) {
			h.Stop(ctx, events.StopContext{RunId: "run-1", LastAssistant: "done"})
		}, map[string]any{"last_assistant_message": "done"}},
		{EventStopFailure, "rate_limit", func(ctx context.Context, h *events.ToolHooks) {
			h.StopFailure(ctx, events.StopFailureContext{Error: "rate_limit", ErrorDetails: "429"})
		}, map[string]any{"error": "rate_limit", "error_details": "429"}},
		{EventNotification, "permission_prompt", func(ctx context.Context, h *events.ToolHooks) {
			h.Notification(ctx, events.NotificationContext{Type: "permission_prompt", Title: "Approval", Message: "bash"})
		}, map[string]any{"notification_type": "permission_prompt", "title": "Approval", "message": "bash"}},
		{EventSessionEnd, "other", func(ctx context.Context, h *events.ToolHooks) {
			h.SessionEnd(ctx, events.SessionEndContext{Reason: "other"})
		}, map[string]any{"reason": "other"}},
		{EventPermissionRequest, "bash", func(ctx context.Context, h *events.ToolHooks) {
			h.PermissionRequest(ctx, events.PermissionRequestContext{CallId: "call-1", ToolName: "bash", Arguments: toolCall.Arguments})
		}, map[string]any{"tool_name": "bash", "tool_use_id": "call-1", "tool_input.command": "echo hi"}},
		{EventPermissionDenied, "bash", func(ctx context.Context, h *events.ToolHooks) {
			h.PermissionDenied(ctx, events.PermissionDeniedContext{CallId: "call-1", ToolName: "bash", Reason: "user rejected"})
		}, map[string]any{"tool_name": "bash", "tool_use_id": "call-1", "reason": "user rejected"}},
		{EventTaskCreated, "", func(ctx context.Context, h *events.ToolHooks) {
			h.TaskCreated(ctx, events.TaskCreatedContext{TaskId: "task-1", TaskSubject: "explore", TaskDescription: "find x"})
		}, map[string]any{"task_id": "task-1", "task_subject": "explore", "task_description": "find x"}},
		{EventTaskCompleted, "", func(ctx context.Context, h *events.ToolHooks) {
			h.TaskCompleted(ctx, events.TaskCompletedContext{TaskId: "task-1", Status: "completed", Result: "ok"})
		}, map[string]any{"task_id": "task-1", "task_status": "completed", "task_result": "ok"}},
		{EventUserPromptExpansion, "compact", func(ctx context.Context, h *events.ToolHooks) {
			h.UserPromptExpansion(ctx, events.UserPromptExpansionContext{CommandName: "compact", CommandArgs: "", CommandSource: "builtin"})
		}, map[string]any{"command_name": "compact", "command_source": "builtin"}},
		{EventFileChanged, ".env", func(ctx context.Context, h *events.ToolHooks) {
			h.FileChanged(ctx, events.FileChangedContext{Path: file, Event: "change"})
		}, map[string]any{"file_path": file, "event": "change"}},
	}

	for _, c := range cases {
		t.Run(string(c.ev), func(t *testing.T) {
			out := filepath.Join(dir, "stdin-"+string(c.ev)+".json")
			_ = os.Remove(out)
			d := NewDispatcher(&Config{Events: map[Event][]Group{
				c.ev: {{scope: scopeUser, Matcher: c.matcher, Hooks: []Handler{{
					Type: "command", Command: "cat > " + shQuote(out),
				}}}},
			}}, nil, func(string, string) {})
			t.Cleanup(d.Close)
			h := d.ToolHooks(dir, "s1")
			c.call(context.Background(), h)

			a, _ := c.ev.Anchor()
			deadline := time.Now().Add(5 * time.Second)
			var raw []byte
			for {
				b, err := os.ReadFile(out)
				if err == nil && len(b) > 0 {
					raw = b
					break
				}
				if !a.ForceAsync || time.Now().After(deadline) {
					t.Fatalf("hook did not run for %s (async=%v): %v", c.ev, a.ForceAsync, err)
				}
				time.Sleep(20 * time.Millisecond)
			}
			var p map[string]any
			if err := json.Unmarshal(raw, &p); err != nil {
				t.Fatalf("invalid stdin JSON: %v (%s)", err, raw)
			}
			if p["hook_event_name"] != string(c.ev) {
				t.Fatalf("hook_event_name = %v, want %s", p["hook_event_name"], c.ev)
			}
			if p["session_id"] != "s1" || p["cwd"] != dir {
				t.Fatalf("common payload = %v", p)
			}
			for path, want := range c.want {
				got := lookupJSON(p, path)
				if got != want {
					t.Fatalf("%s = %#v, want %#v (payload %s)", path, got, want, raw)
				}
			}
		})
	}
}

func lookupJSON(m map[string]any, path string) any {
	var cur any = m
	for _, part := range strings.Split(path, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[part]
	}
	return cur
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// TestAllEventAdaptersWired ToolHooksFor 必须为每个事件提供回调（漏接线的症状是
// 配置看着生效、实际永不派发）。FileWatchNames 也必须是可调用闭包。
func TestAllEventAdaptersWired(t *testing.T) {
	d := NewDispatcher(&Config{}, nil, func(string, string) {})
	h := d.ToolHooks(t.TempDir(), "s1")
	if h.FileWatchNames == nil {
		t.Fatal("FileWatchNames is nil")
	}
	callbacks := map[Event]bool{
		EventSessionStart:        h.SessionStart != nil,
		EventUserPromptSubmit:    h.UserPromptSubmit != nil,
		EventPreToolUse:          h.PreToolUse != nil,
		EventPostToolUse:         h.PostToolUse != nil,
		EventPostToolUseFailure:  h.PostToolUseFailure != nil,
		EventPostToolBatch:       h.PostToolBatch != nil,
		EventPreCompact:          h.PreCompact != nil,
		EventPostCompact:         h.PostCompact != nil,
		EventStop:                h.Stop != nil,
		EventStopFailure:         h.StopFailure != nil,
		EventNotification:        h.Notification != nil,
		EventSessionEnd:          h.SessionEnd != nil,
		EventPermissionRequest:   h.PermissionRequest != nil,
		EventPermissionDenied:    h.PermissionDenied != nil,
		EventTaskCreated:         h.TaskCreated != nil,
		EventTaskCompleted:       h.TaskCompleted != nil,
		EventUserPromptExpansion: h.UserPromptExpansion != nil,
		EventFileChanged:         h.FileChanged != nil,
	}
	for ev, ok := range callbacks {
		if !ok {
			t.Fatalf("%s adapter is not wired", ev)
		}
	}
}

// TestFileWatchNames 只展开 FileChanged 的字面文件名：空/通配 matcher 不监听，
// 禁用 handler 不监听，重名去重。
func TestFileWatchNames(t *testing.T) {
	off := false
	d := NewDispatcher(&Config{Events: map[Event][]Group{
		EventFileChanged: {
			{Matcher: ".env|config/.env|.env", Hooks: []Handler{{Type: "command", Command: "true"}}},
			{Matcher: "package-lock.json", Hooks: []Handler{{Type: "command", Command: "true", Enabled: &off}}},
			{Matcher: "", Hooks: []Handler{{Type: "command", Command: "true"}}},
			{Matcher: "*", Hooks: []Handler{{Type: "command", Command: "true"}}},
			{Matcher: "other", Hooks: []Handler{{Type: "http"}}},
		},
	}}, nil, func(string, string) {})
	got := d.FileWatchNames()
	want := []string{".env", "config/.env"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("FileWatchNames = %v, want %v", got, want)
	}
}

// TestFileChangedMatcherLiteral FileChanged 的 matcher 是字面文件名，不是正则：
// `.env` 不匹配 `xenv`，但匹配 config/.env（basename）；精确路径只匹配自己。
func TestFileChangedMatcherLiteral(t *testing.T) {
	cases := []struct {
		pattern string
		path    string
		want    bool
	}{
		{".env", ".env", true},
		{".env", "config/.env", true},
		{"config/.env", "config/.env", true},
		{"config/.env", ".env", false},
		{".env", "xenv", false},
		{"*.env", ".env", false}, // FileChanged 不走通配
		{"", "anything", true},   // 空 matcher = 全部（但 WatchNames 不展开）
	}
	for _, c := range cases {
		if got := matches(c.pattern, MatchValue{FilePath: c.path}, MatchFile, nil); got != c.want {
			t.Fatalf("matches(%q, %q) = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

// TestAllEventsAsyncMatrix 每个事件的 async 合法性必须与 Anchor 一致：
// 允许的事件保留 async，不允许的降级为同步并告警（绝不静默改变语义）。
func TestAllEventsAsyncMatrix(t *testing.T) {
	for ev, a := range Anchors {
		t.Run(string(ev), func(t *testing.T) {
			cfg := &Config{Events: map[Event][]Group{ev: {{
				Hooks: []Handler{{Type: "command", Command: "true", Async: true}},
			}}}}
			var warnings []string
			validate(cfg, &warnings)
			got := cfg.Events[ev][0].Hooks[0].Async
			if got != a.AsyncAllowed {
				t.Fatalf("async = %v, want %v (authority %s)", got, a.AsyncAllowed, a.Authority)
			}
			if !a.AsyncAllowed && len(warnings) == 0 {
				t.Fatal("rejecting async must produce a warning")
			}
		})
	}
}

// TestAllEventsDecisionAsyncRejected 决策类事件即使配置了 async 也必须同步执行
// （用户以为会拦、实际不拦是安全回归）。这里用真实派发验证：hook 睡 200ms，
// 决策事件必须等它结束才返回。
func TestAllEventsDecisionAsyncRejected(t *testing.T) {
	for ev, a := range Anchors {
		if a.Authority != AuthorityDecision {
			continue
		}
		t.Run(string(ev), func(t *testing.T) {
			cfg := &Config{Events: map[Event][]Group{ev: {{
				scope: scopeUser,
				Hooks: []Handler{{Type: "command", Command: "sleep 0.12", Async: true}},
			}}}}
			var warnings []string
			validate(cfg, &warnings)
			d := NewDispatcher(cfg, nil, func(string, string) {})
			h := d.ToolHooks(t.TempDir(), "s1")
			start := time.Now()
			callAnyEvent(context.Background(), ev, h)
			if elapsed := time.Since(start); elapsed < 80*time.Millisecond {
				t.Fatalf("decision event %s returned in %v — async was not downgraded", ev, elapsed)
			}
		})
	}
}

func callAnyEvent(ctx context.Context, ev Event, h *events.ToolHooks) {
	call := core.ToolCall{Id: "c1", Name: "bash", Arguments: "{}"}
	switch ev {
	case EventSessionStart:
		h.SessionStart(ctx, events.SessionStartContext{Source: "startup"})
	case EventUserPromptSubmit:
		h.UserPromptSubmit(ctx, events.UserPromptSubmitContext{Prompt: "x"})
	case EventPreToolUse:
		h.PreToolUse(ctx, events.PreToolUseContext{Call: call, Arguments: "{}"})
	case EventStop:
		h.Stop(ctx, events.StopContext{})
	case EventPermissionRequest:
		h.PermissionRequest(ctx, events.PermissionRequestContext{ToolName: "bash"})
	case EventTaskCreated:
		h.TaskCreated(ctx, events.TaskCreatedContext{TaskId: "t1"})
	case EventTaskCompleted:
		h.TaskCompleted(ctx, events.TaskCompletedContext{TaskId: "t1"})
	case EventUserPromptExpansion:
		h.UserPromptExpansion(ctx, events.UserPromptExpansionContext{CommandName: "compact"})
	}
}

// TestFileChangedLiteralMatcherIsNotRegex FileChanged 的字面文件名不能走正则校验：
// `data[1].json` 是合法文件名，但作为正则是非法的 —— 加载/保存都必须保留它。
func TestFileChangedLiteralMatcherIsNotRegex(t *testing.T) {
	cfg := &Config{Events: map[Event][]Group{
		EventFileChanged: {{Matcher: `data[1].json`, Hooks: []Handler{{Type: "command", Command: "true"}}}},
	}}
	var warnings []string
	validate(cfg, &warnings)
	if len(warnings) != 0 {
		t.Fatalf("literal matcher produced warnings: %v", warnings)
	}
	if len(cfg.Events[EventFileChanged][0].Hooks) != 1 {
		t.Fatal("literal matcher group was dropped by regex validation")
	}
	if !matches(`data[1].json`, MatchValue{FilePath: `data[1].json`}, MatchFile, nil) {
		t.Fatal("literal matcher does not match itself")
	}
	sec := &Section{Events: map[string][]Group{
		"FileChanged": {{Matcher: `data[1].json`, Hooks: []Handler{{Type: "command", Command: "true"}}}},
	}}
	if _, err := validateSection(sec); err != nil {
		t.Fatalf("validateSection rejected literal matcher: %v", err)
	}
}

// TestAllEventsWritable 保存路径必须认识全部事件（设置页的「未知事件」拒绝是
// 最后一道防静默丢弃）。FileChanged 的 matcher 是字面文件名，用 `.env`。
func TestAllEventsWritable(t *testing.T) {
	matcher := func(ev Event) string {
		a, _ := ev.Anchor()
		switch a.MatcherField {
		case MatchToolName:
			return "bash"
		case MatchPrompt:
			return "hello"
		case MatchSource:
			return "startup"
		case MatchError:
			return "rate_limit"
		case MatchReason:
			return "other"
		case MatchTrigger:
			return "auto"
		case MatchNotification:
			return "permission_prompt"
		case MatchCommand:
			return "compact"
		case MatchFile:
			return ".env"
		default:
			return ""
		}
	}
	for ev := range Anchors {
		sec := &Section{Events: map[string][]Group{
			string(ev): {{Matcher: matcher(ev), Hooks: []Handler{{Type: "command", Command: "true"}}}},
		}}
		if _, err := validateSection(sec); err != nil {
			t.Fatalf("%s rejected by save validation: %v", ev, err)
		}
	}
}
