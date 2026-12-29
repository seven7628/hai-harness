package acp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func TestParseBridgeEvents(t *testing.T) {
	cases := []struct {
		eventType string
		line      string
		check     func(t *testing.T, ev events.Event)
	}{
		{
			"agent_start",
			`{"event_type":"agent_start","run_id":"r1","context_window":1000000,"model":"m","session_id":"s1","workspace":"/w"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.AgentStart)
				if !ok || e.RunId != "r1" || e.ContextWindow != 1000000 {
					t.Fatalf("agent_start = %#v", ev)
				}
			},
		},
		{
			"agent_end",
			`{"event_type":"agent_end","run_id":"r1","finish_reason":"error","error":"boom","error_kind":"rate_limit","usage":{"Input":10,"Output":5,"Cost":{"Total":100,"Priced":true}}}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.AgentEnd)
				if !ok || e.RunId != "r1" || e.FinishReason != core.FinishReasonError || e.ErrorKind != "rate_limit" {
					t.Fatalf("agent_end = %#v", ev)
				}
				if e.Usage == nil || e.Usage.Input != 10 || e.Usage.Output != 5 || e.Usage.Cost.Total != 100 || !e.Usage.Cost.Priced {
					t.Fatalf("agent_end usage = %#v", e.Usage)
				}
			},
		},
		{
			"content_chunk",
			`{"event_type":"content_chunk","run_id":"r1","content":"你好","session_id":"s1"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.ContentChunk)
				if !ok || e.Content != "你好" || e.RunId != "r1" {
					t.Fatalf("content_chunk = %#v", ev)
				}
			},
		},
		{
			"reasoning_chunk",
			`{"event_type":"reasoning_chunk","content":"hmm","agent_task_id":"task-1"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.ReasoningChunk)
				if !ok || e.Content != "hmm" || e.AgentTaskId != "task-1" {
					t.Fatalf("reasoning_chunk = %#v", ev)
				}
			},
		},
		{
			"tool_run_start",
			`{"event_type":"tool_run_start","id":"call_1","name":"bash","arguments":"{\"command\":\"ls\"}","run_id":"r1"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.ToolStart)
				if !ok || e.Id != "call_1" || e.Name != "bash" || e.Arguments != `{"command":"ls"}` {
					t.Fatalf("tool_run_start = %#v", ev)
				}
			},
		},
		{
			"tool_run_end",
			`{"event_type":"tool_run_end","id":"call_1","name":"bash","result":"ok","is_error":false,"diff":{"path":"a.go","added":1,"removed":2,"unified":"--- a"},"exec":{"exit_code":3,"timed_out":true}}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.ToolResponse)
				if !ok || e.Id != "call_1" || e.Diff == nil || e.Diff.Path != "a.go" || e.Exec == nil || e.Exec.ExitCode != 3 || !e.Exec.TimedOut {
					t.Fatalf("tool_run_end = %#v", ev)
				}
			},
		},
		{
			"tool_approval_requested",
			`{"event_type":"tool_approval_requested","id":"call_1","name":"bash","arguments":"{}","run_id":"r1"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.ToolApprovalRequested)
				if !ok || e.Id != "call_1" || e.Name != "bash" {
					t.Fatalf("tool_approval_requested = %#v", ev)
				}
			},
		},
		{
			"tool_approval_resolved",
			`{"event_type":"tool_approval_resolved","id":"call_1","name":"bash","decision":"denied"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.ToolApprovalResolved)
				if !ok || e.Id != "call_1" || e.Decision != "denied" {
					t.Fatalf("tool_approval_resolved = %#v", ev)
				}
			},
		},
		{
			"ask_user_question",
			`{"event_type":"ask_user_question","id":"batch-1","questions":[{"id":"q1","question":"Which?","options":["A","B"],"multi":false}],"timeout_ms":5000}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.AskUserQuestion)
				if !ok || e.Id != "batch-1" || len(e.Questions) != 1 || len(e.Questions[0].Options) != 2 || e.Questions[0].Options[1].Label != "B" || e.TimeoutMs != 5000 {
					t.Fatalf("ask_user_question = %#v", ev)
				}
			},
		},
		{
			"command_result",
			`{"event_type":"command_result","name":"summary","result":"done"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.CommandResult)
				if !ok || e.Name != "summary" || e.Result != "done" {
					t.Fatalf("command_result = %#v", ev)
				}
			},
		},
		{
			"session_run_error",
			`{"event_type":"session_run_error","session_id":"s1","error":"down","error_kind":"permanent"}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.SessionRunError)
				if !ok || e.Error != "down" || e.ErrorKind != "permanent" {
					t.Fatalf("session_run_error = %#v", ev)
				}
			},
		},
		{
			"session_budget_exceeded",
			`{"event_type":"session_budget_exceeded","session_id":"s1","cost":{"Total":5},"max_cost":{"Total":4}}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.SessionBudgetExceeded)
				if !ok || e.Cost.Total != 5 || e.MaxCost.Total != 4 {
					t.Fatalf("session_budget_exceeded = %#v", ev)
				}
			},
		},
		{
			"compress_start",
			`{"event_type":"compress_start","before":10,"reason":"automatic"}`,
			func(t *testing.T, ev events.Event) {
				if _, ok := ev.(*events.CompressStart); !ok {
					t.Fatalf("compress_start = %#v", ev)
				}
			},
		},
		{
			"compress_end",
			`{"event_type":"compress_end","before":10,"after":2,"ctx_tokens":500}`,
			func(t *testing.T, ev events.Event) {
				e, ok := ev.(*events.CompressEnd)
				if !ok || e.Before != 10 || e.After != 2 {
					t.Fatalf("compress_end = %#v", ev)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.eventType, func(t *testing.T) {
			ev, ok := parseBridgeEvent(tc.eventType, []byte(tc.line))
			if !ok {
				t.Fatalf("parseBridgeEvent(%q) failed", tc.eventType)
			}
			tc.check(t, ev)
		})
	}

	if _, ok := parseBridgeEvent("totally_unknown", []byte(`{"event_type":"totally_unknown"}`)); ok {
		t.Fatal("unknown event type must not parse")
	}
	if _, ok := parseBridgeEvent("content_chunk", []byte(`{bad json`)); ok {
		t.Fatal("malformed event JSON must not parse")
	}
}

func TestToolTitleAndKindMapping(t *testing.T) {
	cases := []struct {
		name, args, wantTitle, wantKind string
	}{
		{"read_file", `{"path":"main.go"}`, "read_file: main.go", "read"},
		{"read_file", `{"path":"a.go","start_line":10,"end_line":4}`, "read_file: a.go:4-10", "read"},
		{"grep", `{"pattern":"TODO"}`, `grep: "TODO"`, "search"},
		{"glob", `{"pattern":"*.go"}`, `glob: "*.go"`, "search"},
		{"write_file", `{"path":"src/app.ts"}`, "write_file: src/app.ts", "edit"},
		{"edit_file", `{"path":"src/app.ts"}`, "edit_file: src/app.ts", "edit"},
		{"bash", `{"command":"go test ./..."}`, "bash: go test ./...", "execute"},
		{"bash", `{"command":"line1\nline2"}`, "bash: line1", "execute"},
		{"bash", `{"command":"` + strings.Repeat("x", 60) + `"}`, "bash: " + strings.Repeat("x", 44), "execute"},
		{"http_get", `{"url":"https://example.com/a"}`, "http_get: https://example.com/a", "fetch"},
		{"ask_user", `{"questions":[{"question":"Which?"}]}`, "ask_user", "other"},
		{"some_tool", `{"x":1}`, "some_tool", "other"},
		{"read_file", `not json`, "read_file", "read"},
		{"bash", `{}`, "bash", "execute"},
	}
	for _, tc := range cases {
		if got := toolTitle(tc.name, tc.args); got != tc.wantTitle {
			t.Errorf("toolTitle(%q, %q) = %q, want %q", tc.name, tc.args, got, tc.wantTitle)
		}
		if got := kindOf(tc.name); got != tc.wantKind {
			t.Errorf("kindOf(%q) = %q, want %q", tc.name, got, tc.wantKind)
		}
	}
}

func TestParseToolArguments(t *testing.T) {
	v := parseToolArguments(`{"command":"ls"}`)
	m, ok := v.(map[string]any)
	if !ok || m["command"] != "ls" {
		t.Fatalf("valid args parsed to %#v", v)
	}
	bad := parseToolArguments("{not json")
	bm, ok := bad.(map[string]any)
	if !ok || bm["raw"] != "{not json" {
		t.Fatalf("invalid args fallback = %#v", bad)
	}
}

func TestSessionUpdateGoldenJSON(t *testing.T) {
	cases := []struct {
		name string
		upd  any
		want string
	}{
		{
			name: "agent_message_chunk",
			upd: contentChunkUpdate{
				SessionUpdate: "agent_message_chunk",
				Content:       textContentBlock{Type: "text", Text: "hi"},
			},
			want: `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}`,
		},
		{
			name: "agent_thought_chunk",
			upd: contentChunkUpdate{
				SessionUpdate: "agent_thought_chunk",
				Content:       textContentBlock{Type: "text", Text: "think"},
			},
			want: `{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"think"}}`,
		},
		{
			name: "user_message_chunk_image",
			upd: contentChunkUpdate{
				SessionUpdate: "user_message_chunk",
				Content:       imageContentBlock{Type: "image", Data: "QUJD", MimeType: "image/png"},
			},
			want: `{"sessionUpdate":"user_message_chunk","content":{"type":"image","data":"QUJD","mimeType":"image/png"}}`,
		},
		{
			name: "tool_call",
			upd: toolCallUpdate{
				SessionUpdate: "tool_call",
				ToolCallID:    "call_abc",
				Title:         "bash: go test ./...",
				Kind:          "execute",
				Status:        "in_progress",
				RawInput:      map[string]any{"command": "go test ./..."},
			},
			want: `{"sessionUpdate":"tool_call","toolCallId":"call_abc","title":"bash: go test ./...","kind":"execute","status":"in_progress","rawInput":{"command":"go test ./..."}}`,
		},
		{
			name: "tool_call_update",
			upd: toolCallUpdate{
				SessionUpdate: "tool_call_update",
				ToolCallID:    "call_abc",
				Status:        "completed",
				Content: []toolContent{{
					Type:    "content",
					Content: textContentBlock{Type: "text", Text: "ok\n"},
				}},
			},
			want: `{"sessionUpdate":"tool_call_update","toolCallId":"call_abc","status":"completed","content":[{"type":"content","content":{"type":"text","text":"ok\n"}}]}`,
		},
		{
			name: "available_commands_update",
			upd:  availableCommandsUpdateForP0(),
			want: `{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"compact","description":"Compact the conversation context"},{"name":"summary","description":"Summarize the conversation context"},{"name":"clear","description":"Clear the conversation context"}]}`,
		},
		{
			name: "current_mode_update",
			upd: currentModeUpdate{
				SessionUpdate: "current_mode_update",
				CurrentModeID: "full-access",
			},
			want: `{"sessionUpdate":"current_mode_update","currentModeId":"full-access"}`,
		},
		{
			name: "usage_update",
			upd: usageUpdate{
				SessionUpdate: "usage_update",
				Used:          120,
				Size:          1000,
				Cost:          &usageCost{Amount: 1.5, Currency: "USD"},
			},
			want: `{"sessionUpdate":"usage_update","used":120,"size":1000,"cost":{"amount":1.5,"currency":"USD"}}`,
		},
		{
			name: "session_info_update",
			upd: sessionInfoUpdate{
				SessionUpdate: "session_info_update",
				Title:         "New Title",
			},
			want: `{"sessionUpdate":"session_info_update","title":"New Title"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.upd)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(b) != tc.want {
				t.Fatalf("golden mismatch:\n got: %s\nwant: %s", string(b), tc.want)
			}
		})
	}
}

func TestDefaultModeStateGolden(t *testing.T) {
	b, err := json.Marshal(defaultModeState())
	if err != nil {
		t.Fatal(err)
	}
	want := `{"currentModeId":"auto","availableModes":[{"id":"hitl","name":"逐次确认"},{"id":"auto","name":"自动"},{"id":"full-access","name":"完全访问"}]}`
	if string(b) != want {
		t.Fatalf("mode state golden mismatch:\n got: %s\nwant: %s", string(b), want)
	}
}

func TestStopReasonMapping(t *testing.T) {
	cases := map[core.FinishReason]string{
		core.FinishReasonStop:          "end_turn",
		core.FinishReasonLength:        "max_tokens",
		core.FinishReasonMaxIterations: "max_turn_requests",
		core.FinishReasonContentFilter: "refusal",
		core.FinishReasonAbort:         "cancelled",
		core.FinishReasonToolCall:      "end_turn",
		core.FinishReason("weird"):     "end_turn",
	}
	for fr, want := range cases {
		if got := stopReasonOf(fr); got != want {
			t.Errorf("stopReasonOf(%q) = %q, want %q", fr, got, want)
		}
	}
}

func TestBuildUsageUpdate(t *testing.T) {
	if up := buildUsageUpdate(nil, 1000); up != nil {
		t.Fatalf("nil usage must not emit: %#v", up)
	}
	if up := buildUsageUpdate(&core.Usage{Input: 1}, 0); up != nil {
		t.Fatalf("zero context window must not emit: %#v", up)
	}
	up := buildUsageUpdate(&core.Usage{
		Input: 100, Output: 20, CacheRead: 50, CacheWrite: 25, Reasoning: 10, TotalTokens: 999,
		Cost: core.Cost{Total: 1_500_000, Priced: true},
	}, 1000)
	// Input 已含缓存（100 >= 75）→ EffectiveInput=100；Output=20（Reasoning 不重复加）。
	if up == nil || up.Used != 120 || up.Size != 1000 {
		t.Fatalf("usage update = %#v, want used=120 size=1000", up)
	}
	// 历史坏行（cache > input）由 EffectiveInput 补回。
	if bad := buildUsageUpdate(&core.Usage{Input: 10, CacheRead: 20, Output: 5}, 100); bad == nil || bad.Used != 35 {
		t.Fatalf("inclusive-fix usage = %#v, want used=35", bad)
	}
	if up.Cost == nil || up.Cost.Amount != 1.5 || up.Cost.Currency != "USD" {
		t.Fatalf("cost = %#v", up.Cost)
	}
	noCost := buildUsageUpdate(&core.Usage{Input: 1, Output: 2}, 100)
	if noCost == nil || noCost.Cost != nil {
		t.Fatalf("unpriced usage must omit cost: %#v", noCost)
	}
}

func TestComposeToolResultText(t *testing.T) {
	if got := composeToolResultText("ok", nil, nil, false, ""); got != "ok" {
		t.Fatalf("plain = %q", got)
	}
	diff := &toolDiff{Path: "a.go", Added: 2, Removed: 1, Unified: "--- a\n+++ b"}
	got := composeToolResultText("out", diff, nil, false, "")
	want := "out\n[diff] a.go (+2 -1)\n--- a\n+++ b"
	if got != want {
		t.Fatalf("diff text = %q, want %q", got, want)
	}
	trunc := composeToolResultText("out", &toolDiff{Path: "a.go", Added: 1, Truncated: true}, nil, false, "")
	if !strings.Contains(trunc, "[diff truncated]") || !strings.Contains(trunc, "[diff] a.go (+1 -0)") {
		t.Fatalf("truncated diff text = %q", trunc)
	}
	exec := composeToolResultText("out", nil, &core.ExecStatus{ExitCode: 124, TimedOut: true}, true, "timeout")
	if !strings.Contains(exec, "[exec: exit 124, timed out]") || !strings.Contains(exec, "[error: timeout]") {
		t.Fatalf("exec text = %q", exec)
	}
}

func TestConvertPromptBlocks(t *testing.T) {
	mk := func(s string) json.RawMessage { return json.RawMessage(s) }

	blocks, rerr := convertPromptBlocks([]json.RawMessage{
		mk(`{"type":"text","text":"hello"}`),
		mk(`{"type":"image","data":"QUJD","mimeType":"image/png"}`),
		mk(`{"type":"resource_link","name":"main.go","uri":"file:///w/main.go","description":"entry"}`),
		mk(`{"type":"resource","resource":{"uri":"file:///w/a.txt","mimeType":"text/plain","text":"contents"}}`),
	})
	if rerr != nil {
		t.Fatalf("convert failed: %v", rerr)
	}
	if len(blocks) != 4 {
		t.Fatalf("blocks len = %d", len(blocks))
	}
	if blocks[0]["type"] != "text" || blocks[0]["content"] != "hello" {
		t.Fatalf("block 0 = %v", blocks[0])
	}
	if blocks[1]["type"] != "image" || blocks[1]["content"] != "data:image/png;base64,QUJD" || blocks[1]["mime_type"] != "image/png" {
		t.Fatalf("block 1 = %v", blocks[1])
	}
	if s, _ := blocks[2]["content"].(string); !strings.Contains(s, "main.go") || !strings.Contains(s, "file:///w/main.go") {
		t.Fatalf("block 2 = %v", blocks[2])
	}
	if s, _ := blocks[3]["content"].(string); !strings.Contains(s, "contents") {
		t.Fatalf("block 3 = %v", blocks[3])
	}

	errCases := []struct {
		name string
		raw  []json.RawMessage
		code int
		data string
	}{
		{"empty", nil, rpcInvalidParams, codeInvalidParams},
		{"audio", []json.RawMessage{mk(`{"type":"audio","data":"AA==","mimeType":"audio/wav"}`)}, rpcInvalidParams, codeUnsupportedContentBlock},
		{"unknown type", []json.RawMessage{mk(`{"type":"video","data":"x"}`)}, rpcInvalidParams, codeUnsupportedContentBlock},
		{"binary resource", []json.RawMessage{mk(`{"type":"resource","resource":{"uri":"file:///x","blob":"QUJD"}}`)}, rpcInvalidParams, codeUnsupportedContentBlock},
		{"missing type", []json.RawMessage{mk(`{}`)}, rpcInvalidParams, codeInvalidParams},
		{"empty text", []json.RawMessage{mk(`{"type":"text","text":"   "}`)}, rpcInvalidParams, codeInvalidParams},
		{"image missing mime", []json.RawMessage{mk(`{"type":"image","data":"QUJD"}`)}, rpcInvalidParams, codeInvalidParams},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			_, e := convertPromptBlocks(tc.raw)
			if e == nil || e.Code != tc.code {
				t.Fatalf("error = %#v, want code %d", e, tc.code)
			}
			m, _ := e.Data.(map[string]any)
			if m["code"] != tc.data {
				t.Fatalf("data.code = %v, want %s", m["code"], tc.data)
			}
		})
	}
}
