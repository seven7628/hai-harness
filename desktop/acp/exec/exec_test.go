package haiexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/desktop/acp"
	"github.com/seven7628/hai-harness/events"
)

// ─── in-memory fake acp.Bridge ────────────────────────────────────────────────

type callRecord struct {
	Typ     string
	Payload map[string]any
}

type fakeBridge struct {
	mu      sync.Mutex
	handler func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error)
	onEvent func(sessionID string, ev events.Event)
	history []callRecord
	closed  bool
}

func newFakeBridge(handler func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error)) *fakeBridge {
	return &fakeBridge{handler: handler}
}

func (f *fakeBridge) Call(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
	clone := clonePayload(payload)
	f.mu.Lock()
	f.history = append(f.history, callRecord{Typ: typ, Payload: clone})
	h := f.handler
	f.mu.Unlock()
	if h != nil {
		return h(ctx, typ, clone)
	}
	return json.RawMessage(`{}`), "", nil
}

func (f *fakeBridge) SetEventHandler(handler func(sessionID string, ev events.Event)) {
	f.mu.Lock()
	f.onEvent = handler
	f.mu.Unlock()
}

func (f *fakeBridge) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func (f *fakeBridge) emit(sessionID string, ev events.Event) {
	f.mu.Lock()
	h := f.onEvent
	f.mu.Unlock()
	if h == nil {
		panic("fakeBridge: event handler not registered")
	}
	h(sessionID, ev)
}

func (f *fakeBridge) calls() []callRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]callRecord, len(f.history))
	copy(out, f.history)
	return out
}

func (f *fakeBridge) callsOf(typ string) []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []map[string]any
	for _, rec := range f.history {
		if rec.Typ == typ {
			out = append(out, rec.Payload)
		}
	}
	return out
}

func (f *fakeBridge) callTypes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.history))
	for _, rec := range f.history {
		out = append(out, rec.Typ)
	}
	return out
}

func clonePayload(p map[string]any) map[string]any {
	if p == nil {
		return nil
	}
	b, err := json.Marshal(p)
	if err != nil {
		return p
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return p
	}
	return out
}

func runMain(t *testing.T, fb acp.Bridge, args []string, opts ...Option) (int, string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	all := []Option{WithBridge(fb)}
	all = append(all, opts...)
	code := Main(context.Background(), args, &out, &errBuf, all...)
	return code, out.String(), errBuf.String()
}

func parseLines(t *testing.T, s string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSuffix(s, "\n"), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("stdout line is not JSON: %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func absDir(t *testing.T, dir string) string {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("abs(%q): %v", dir, err)
	}
	return abs
}

// ─── stream-json golden ───────────────────────────────────────────────────────

func TestStreamJSONGolden(t *testing.T) {
	dir := absDir(t, t.TempDir())
	ts := time.Unix(0, 0).UTC()
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-1"}`), "", nil
		case "ask_batch":
			fb.emit("sess-1", &events.AgentStart{
				EventType: events.AgentStartType, RunId: "run-1", Model: "test-model",
				Content: "hello", Timestamp: ts,
			})
			fb.emit("sess-1", &events.ContentChunk{
				EventType: events.ContentChunkType, RunId: "run-1", Content: "Hi", Timestamp: ts,
			})
			fb.emit("sess-1", &events.ToolStart{
				EventType: events.ToolRunStartType, RunId: "run-1", Id: "call-1", Name: "read_file",
				Arguments: `{"path":"a.txt"}`, Timestamp: ts,
			})
			fb.emit("sess-1", &events.ToolResponse{
				EventType: events.ToolRunEndType, RunId: "run-1", Id: "call-1", Name: "read_file",
				Result: "ok", Timestamp: ts,
			})
			fb.emit("sess-1", &events.AgentEnd{
				EventType: events.AgentEndType, RunId: "run-1", Content: "Hi",
				FinishReason: core.FinishReasonStop,
				Usage:        &core.Usage{Input: 10, Output: 5, TotalTokens: 15},
				DurationMS:   1234, Timestamp: ts,
			})
			return json.RawMessage(`{}`), "", nil
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})

	code, stdout, stderr := runMain(t, fb, []string{
		"-p", "hello", "--cwd", dir, "--output-format", "stream-json",
	})
	if code != 0 {
		t.Fatalf("exit = %d, want 0 (stderr=%s)", code, stderr)
	}

	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) != 6 {
		t.Fatalf("got %d lines, want 6:\n%s", len(lines), stdout)
	}
	wantTypes := []string{"agent_start", "content_chunk", "tool_run_start", "tool_run_end", "agent_end", "result"}
	objs := make([]map[string]any, len(lines))
	for i, line := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("line %d not JSON: %q: %v", i, line, err)
		}
		objs[i] = m
		if m["type"] != wantTypes[i] {
			t.Errorf("line %d type = %v, want %s", i, m["type"], wantTypes[i])
		}
		if m["session_id"] != "sess-1" {
			t.Errorf("line %d session_id = %v, want sess-1", i, m["session_id"])
		}
		if _, ok := m["event_type"]; ok {
			t.Errorf("line %d still has event_type: %s", i, line)
		}
	}

	// Exact golden line for the content chunk (event struct fields + type/session_id).
	wantContent := `{"content":"Hi","index":0,"run_id":"run-1","session_id":"sess-1","timestamp":"1970-01-01T00:00:00Z","type":"content_chunk"}`
	if lines[1] != wantContent {
		t.Errorf("content_chunk golden line mismatch:\n got: %s\nwant: %s", lines[1], wantContent)
	}

	end := objs[4]
	if end["content"] != "Hi" || end["finish_reason"] != "stop" {
		t.Errorf("agent_end line = %v", end)
	}
	res := objs[5]
	if res["type"] != "result" || res["subtype"] != "success" || res["session_id"] != "sess-1" {
		t.Errorf("result header = %v", res)
	}
	if res["result"] != "Hi" || res["error"] != "" || res["finish_reason"] != "stop" {
		t.Errorf("result payload = %v", res)
	}
	if got, _ := res["duration_ms"].(float64); got != 1234 {
		t.Errorf("duration_ms = %v, want 1234", res["duration_ms"])
	}
	usage, ok := res["usage"].(map[string]any)
	if !ok {
		t.Fatalf("usage = %v, want object", res["usage"])
	}
	if got, _ := usage["Input"].(float64); got != 10 {
		t.Errorf("usage.Input = %v, want 10", usage["Input"])
	}
	if got, _ := usage["Output"].(float64); got != 5 {
		t.Errorf("usage.Output = %v, want 5", usage["Output"])
	}

	// Bridge call order and payloads.
	if got := fb.callTypes(); len(got) != 3 || got[0] != "new_session" || got[1] != "switch_mode" || got[2] != "ask_batch" {
		t.Fatalf("call order = %v, want [new_session switch_mode ask_batch]", got)
	}
	newPayload := fb.callsOf("new_session")[0]
	if newPayload["workspace"] != dir {
		t.Errorf("new_session workspace = %v, want %s", newPayload["workspace"], dir)
	}
	if _, has := newPayload["id"]; has {
		t.Errorf("new_session should not carry id without --resume: %v", newPayload)
	}
	modePayload := fb.callsOf("switch_mode")[0]
	if modePayload["mode"] != "auto" || modePayload["session_id"] != "sess-1" || modePayload["workspace"] != dir {
		t.Errorf("switch_mode payload = %v", modePayload)
	}
	askPayload := fb.callsOf("ask_batch")[0]
	if askPayload["session_id"] != "sess-1" || askPayload["workspace"] != dir {
		t.Errorf("ask_batch payload = %v", askPayload)
	}
	msgs, _ := askPayload["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("ask_batch messages = %v", askPayload["messages"])
	}
	msg0, _ := msgs[0].(map[string]any)
	blocks, _ := msg0["content"].([]any)
	if len(blocks) != 1 {
		t.Fatalf("ask_batch content blocks = %v", msg0["content"])
	}
	block, _ := blocks[0].(map[string]any)
	if block["type"] != "text" || block["content"] != "hello" {
		t.Errorf("ask_batch block = %v", block)
	}
}

// ─── text / json output modes ─────────────────────────────────────────────────

func TestTextAndJSONOutputModes(t *testing.T) {
	dir := absDir(t, t.TempDir())
	newBridge := func(finish core.FinishReason, content, errMsg string) *fakeBridge {
		var fb *fakeBridge
		fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			switch typ {
			case "new_session":
				return json.RawMessage(`{"session_id":"sess-2"}`), "", nil
			case "ask_batch":
				fb.emit("sess-2", &events.AgentEnd{
					EventType: events.AgentEndType, Content: content,
					FinishReason: finish, Error: errMsg, DurationMS: 42,
				})
				return json.RawMessage(`{}`), "", nil
			default:
				return json.RawMessage(`{}`), "", nil
			}
		})
		return fb
	}

	// text success: final assistant text only, no trailing newline.
	code, stdout, stderr := runMain(t, newBridge(core.FinishReasonStop, "Hello world", ""), []string{
		"-p", "hi", "--cwd", dir,
	})
	if code != 0 || stdout != "Hello world" {
		t.Fatalf("text mode: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if strings.Contains(stderr, "result") {
		t.Errorf("text mode leaked protocol to stderr: %q", stderr)
	}

	// text error: nothing on stdout, error on stderr.
	code, stdout, stderr = runMain(t, newBridge(core.FinishReasonError, "", "model exploded"), []string{
		"-p", "hi", "--cwd", dir,
	})
	if code != ExitError {
		t.Fatalf("text error exit = %d, want %d", code, ExitError)
	}
	if stdout != "" {
		t.Errorf("text error stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "model exploded") {
		t.Errorf("text error stderr = %q, want error message", stderr)
	}

	// json: exactly one result object, no event lines.
	code, stdout, stderr = runMain(t, newBridge(core.FinishReasonStop, "Hi", ""), []string{
		"-p", "hi", "--cwd", dir, "--output-format", "json",
	})
	if code != 0 {
		t.Fatalf("json exit = %d, stderr=%s", code, stderr)
	}
	lines := parseLines(t, stdout)
	if len(lines) != 1 {
		t.Fatalf("json mode emitted %d lines, want 1: %q", len(lines), stdout)
	}
	if lines[0]["type"] != "result" || lines[0]["subtype"] != "success" || lines[0]["session_id"] != "sess-2" {
		t.Errorf("json result = %v", lines[0])
	}
	if lines[0]["result"] != "Hi" || lines[0]["finish_reason"] != "stop" {
		t.Errorf("json payload = %v", lines[0])
	}
	if got, _ := lines[0]["duration_ms"].(float64); got != 42 {
		t.Errorf("json duration_ms = %v, want 42", lines[0]["duration_ms"])
	}
}

// ─── resume / mode / model / effort ───────────────────────────────────────────

func TestResumeAndSessionOptions(t *testing.T) {
	dir := absDir(t, t.TempDir())
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			return json.RawMessage(`{"sessions":[{"id":"sess-existing","title":"Existing"}]}`), "", nil
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-existing"}`), "", nil
		case "ask_batch":
			fb.emit("sess-existing", &events.AgentEnd{
				EventType: events.AgentEndType, Content: "done", FinishReason: core.FinishReasonStop,
			})
			return json.RawMessage(`{}`), "", nil
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})
	code, stdout, stderr := runMain(t, fb, []string{
		"-p", "continue", "--cwd", dir,
		"--resume", "sess-existing",
		"--mode", "full-access",
		"--model", "model-x",
		"--effort", "high",
		"--output-format", "json",
	})
	if code != 0 {
		t.Fatalf("exit = %d, stderr=%s", code, stderr)
	}
	lines := parseLines(t, stdout)
	if len(lines) != 1 || lines[0]["session_id"] != "sess-existing" || lines[0]["result"] != "done" {
		t.Fatalf("result = %v", lines)
	}
	wantOrder := []string{"list", "new_session", "switch_mode", "switch_model", "switch_effort", "ask_batch"}
	gotOrder := fb.callTypes()
	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("calls = %v, want %v", gotOrder, wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("calls = %v, want %v", gotOrder, wantOrder)
		}
	}
	listPayload := fb.callsOf("list")[0]
	if listPayload["workspace"] != dir {
		t.Errorf("list payload = %v", listPayload)
	}
	newPayload := fb.callsOf("new_session")[0]
	if newPayload["id"] != "sess-existing" || newPayload["workspace"] != dir {
		t.Errorf("new_session payload = %v", newPayload)
	}
	if p := fb.callsOf("switch_mode")[0]; p["mode"] != "full-access" || p["session_id"] != "sess-existing" || p["workspace"] != dir {
		t.Errorf("switch_mode payload = %v", p)
	}
	if p := fb.callsOf("switch_model")[0]; p["model"] != "model-x" || p["session_id"] != "sess-existing" {
		t.Errorf("switch_model payload = %v", p)
	}
	if p := fb.callsOf("switch_effort")[0]; p["effort"] != "high" || p["session_id"] != "sess-existing" {
		t.Errorf("switch_effort payload = %v", p)
	}
}

// ─── finish reasons / run errors ──────────────────────────────────────────────

func TestFinishErrorAndRunErrorEvents(t *testing.T) {
	dir := absDir(t, t.TempDir())
	runEnd := func(t *testing.T, ev events.Event) (int, []map[string]any, string) {
		t.Helper()
		var fb *fakeBridge
		fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			switch typ {
			case "new_session":
				return json.RawMessage(`{"session_id":"sess-err"}`), "", nil
			case "ask_batch":
				fb.emit("sess-err", ev)
				return json.RawMessage(`{}`), "", nil
			default:
				return json.RawMessage(`{}`), "", nil
			}
		})
		code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--output-format", "stream-json"})
		return code, parseLines(t, stdout), stderr
	}

	t.Run("agent_end error", func(t *testing.T) {
		code, lines, stderr := runEnd(t, &events.AgentEnd{
			EventType: events.AgentEndType, Content: "partial",
			FinishReason: core.FinishReasonError, Error: "model exploded", ErrorKind: "permanent",
		})
		if code != ExitError {
			t.Fatalf("exit = %d, want 1 (stderr=%s)", code, stderr)
		}
		if len(lines) < 2 {
			t.Fatalf("lines = %v", lines)
		}
		res := lines[len(lines)-1]
		if res["type"] != "result" || res["subtype"] != "error" {
			t.Errorf("result = %v", res)
		}
		if res["error"] != "model exploded" || res["finish_reason"] != "error" {
			t.Errorf("result error/finish_reason = %v", res)
		}
	})

	t.Run("agent_end abort without signal", func(t *testing.T) {
		code, lines, _ := runEnd(t, &events.AgentEnd{
			EventType: events.AgentEndType, FinishReason: core.FinishReasonAbort,
		})
		if code != ExitError {
			t.Fatalf("exit = %d, want 1", code)
		}
		res := lines[len(lines)-1]
		if res["subtype"] != "error" || res["finish_reason"] != "abort" {
			t.Errorf("result = %v", res)
		}
		if errStr, _ := res["error"].(string); errStr == "" {
			t.Errorf("abort result missing error message: %v", res)
		}
	})

	t.Run("session_run_error", func(t *testing.T) {
		code, lines, _ := runEnd(t, &events.SessionRunError{
			EventType: events.SessionRunErrorType, SessionId: "sess-err",
			Error: "kaboom", ErrorKind: "permanent",
		})
		if code != ExitError {
			t.Fatalf("exit = %d, want 1", code)
		}
		if len(lines) != 2 {
			t.Fatalf("lines = %d, want 2 (event + result): %v", len(lines), lines)
		}
		if lines[0]["type"] != "session_run_error" || lines[0]["error"] != "kaboom" {
			t.Errorf("run error event line = %v", lines[0])
		}
		res := lines[1]
		if res["type"] != "result" || res["subtype"] != "error" || res["error"] != "kaboom" {
			t.Errorf("result = %v", res)
		}
	})

	t.Run("session_budget_exceeded", func(t *testing.T) {
		code, lines, _ := runEnd(t, &events.SessionBudgetExceeded{
			EventType: events.SessionBudgetExceededType, SessionId: "sess-err",
		})
		if code != ExitError {
			t.Fatalf("exit = %d, want 1", code)
		}
		res := lines[len(lines)-1]
		if res["subtype"] != "error" {
			t.Errorf("result = %v", res)
		}
		if errStr, _ := res["error"].(string); !strings.Contains(errStr, "budget") {
			t.Errorf("budget error = %q, want mention of budget", errStr)
		}
	})

	t.Run("success finish reasons", func(t *testing.T) {
		for _, fr := range []core.FinishReason{
			core.FinishReasonStop, core.FinishReasonLength, core.FinishReasonMaxIterations,
			core.FinishReasonContentFilter, core.FinishReasonToolCall,
		} {
			code, lines, stderr := runEnd(t, &events.AgentEnd{
				EventType: events.AgentEndType, Content: "ok", FinishReason: fr,
			})
			if code != ExitOK {
				t.Errorf("finish_reason %q: exit = %d, want 0 (stderr=%s)", fr, code, stderr)
				continue
			}
			res := lines[len(lines)-1]
			if res["subtype"] != "success" || res["finish_reason"] != string(fr) {
				t.Errorf("finish_reason %q: result = %v", fr, res)
			}
		}
	})
}

func TestChildAgentEndDoesNotFinishRun(t *testing.T) {
	dir := absDir(t, t.TempDir())
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-child"}`), "", nil
		case "ask_batch":
			// Child run settles first; must not end the headless run.
			fb.emit("sess-child", &events.AgentEnd{
				EventType: events.AgentEndType, ParentRunId: "run-main", Depth: 1,
				Content: "child output", FinishReason: core.FinishReasonStop,
			})
			fb.emit("sess-child", &events.AgentEnd{
				EventType: events.AgentEndType, RunId: "run-main",
				Content: "parent output", FinishReason: core.FinishReasonStop,
			})
			return json.RawMessage(`{}`), "", nil
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})
	code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--output-format", "json"})
	if code != 0 {
		t.Fatalf("exit = %d, stderr=%s", code, stderr)
	}
	lines := parseLines(t, stdout)
	if len(lines) != 1 || lines[0]["result"] != "parent output" {
		t.Fatalf("result = %v, want parent output", lines)
	}
}

// ─── approvals + ask_user fallback ────────────────────────────────────────────

func TestApprovalAutoDenyAndAskUserFallback(t *testing.T) {
	dir := absDir(t, t.TempDir())
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-ctl"}`), "", nil
		case "ask_batch":
			fb.emit("sess-ctl", &events.ToolApprovalRequested{
				EventType: events.ToolApprovalType, RunId: "r1", Id: "call-9", Name: "bash", Arguments: `{"command":"rm -rf /"}`,
			})
			fb.emit("sess-ctl", &events.AskUserQuestion{
				EventType: events.AskUserQuestionType, Id: "batch-1",
				Questions: []events.QuestionItem{{Id: "q1", Question: "Pick one"}, {Id: "q2", Question: "Explain"}},
			})
			fb.emit("sess-ctl", &events.AgentEnd{
				EventType: events.AgentEndType, Content: "done", FinishReason: core.FinishReasonStop,
			})
			return json.RawMessage(`{}`), "", nil
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})
	code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--output-format", "stream-json"})
	if code != 0 {
		t.Fatalf("exit = %d, stderr=%s", code, stderr)
	}
	if !strings.Contains(stderr, "auto-denied approval call-9 bash") {
		t.Errorf("stderr = %q, want auto-denied approval log", stderr)
	}
	approvals := fb.callsOf("approve")
	if len(approvals) != 1 {
		t.Fatalf("approve calls = %d, want 1: %v", len(approvals), approvals)
	}
	ap := approvals[0]
	if ap["approve"] != false {
		t.Errorf("approve payload = %v, want approve=false", ap)
	}
	if ap["id"] != "call-9" || ap["session_id"] != "sess-ctl" || ap["workspace"] != dir {
		t.Errorf("approve payload = %v", ap)
	}
	answers := fb.callsOf("answer_question")
	if len(answers) != 1 {
		t.Fatalf("answer_question calls = %d, want 1: %v", len(answers), answers)
	}
	aq := answers[0]
	if aq["batch_id"] != "batch-1" || aq["session_id"] != "sess-ctl" || aq["workspace"] != dir {
		t.Errorf("answer_question payload = %v", aq)
	}
	list, _ := aq["answers"].([]any)
	if len(list) != 2 {
		t.Fatalf("answers = %v, want 2 entries", aq["answers"])
	}
	for i, wantID := range []string{"q1", "q2"} {
		item, _ := list[i].(map[string]any)
		if item["question_id"] != wantID {
			t.Errorf("answer[%d].question_id = %v, want %s", i, item["question_id"], wantID)
		}
		text, _ := item["answer"].(string)
		if !strings.HasPrefix(text, "(headless: no interactive form)") {
			t.Errorf("answer[%d] = %q, want headless fallback prefix", i, text)
		}
	}
	// Stream includes both control events before the result line.
	lines := parseLines(t, stdout)
	if len(lines) < 4 {
		t.Fatalf("stream-json lines = %d, want >= 4", len(lines))
	}
	if lines[len(lines)-1]["type"] != "result" || lines[len(lines)-1]["subtype"] != "success" {
		t.Errorf("last line = %v, want result success", lines[len(lines)-1])
	}
}

// ─── SIGINT / context cancel ──────────────────────────────────────────────────

func TestContextCancelSendsInterruptAndReturns130(t *testing.T) {
	dir := absDir(t, t.TempDir())
	asked := make(chan struct{})
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-int"}`), "", nil
		case "ask_batch":
			fb.emit("sess-int", &events.AgentStart{EventType: events.AgentStartType, RunId: "r1"})
			close(asked)
			return json.RawMessage(`{}`), "", nil
		case "interrupt":
			// Simulate the bridge settling the run as abort.
			fb.emit("sess-int", &events.AgentEnd{
				EventType: events.AgentEndType, RunId: "r1", FinishReason: core.FinishReasonAbort,
			})
			return json.RawMessage(`{}`), "", nil
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Main(ctx, []string{"-p", "hi", "--cwd", dir, "--output-format", "stream-json"}, &out, &errBuf, WithBridge(fb))
	}()
	select {
	case <-asked:
	case <-time.After(3 * time.Second):
		t.Fatal("ask_batch was not called")
	}
	cancel()
	select {
	case code := <-done:
		if code != ExitInterrupted {
			t.Fatalf("exit = %d, want 130 (stderr=%s)", code, errBuf.String())
		}
		interrupts := fb.callsOf("interrupt")
		if len(interrupts) != 1 {
			t.Fatalf("interrupt calls = %d, want 1: %v", len(interrupts), interrupts)
		}
		ip := interrupts[0]
		if ip["workspace"] != dir || ip["session_id"] != "sess-int" {
			t.Errorf("interrupt payload = %v", ip)
		}
		lines := parseLines(t, out.String())
		if len(lines) == 0 {
			t.Fatalf("stream-json produced no lines")
		}
		res := lines[len(lines)-1]
		if res["type"] != "result" || res["subtype"] != "error" || res["session_id"] != "sess-int" {
			t.Errorf("result = %v", res)
		}
		if got, _ := res["finish_reason"].(string); got != "abort" {
			t.Errorf("finish_reason = %q, want abort", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Main did not return after cancel")
	}
}

func TestCancelWithoutAgentEndTimesOutAt130(t *testing.T) {
	dir := absDir(t, t.TempDir())
	asked := make(chan struct{})
	interrupted := make(chan struct{})
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-int2"}`), "", nil
		case "ask_batch":
			fb.emit("sess-int2", &events.AgentStart{EventType: events.AgentStartType, RunId: "r2"})
			close(asked)
			return json.RawMessage(`{}`), "", nil
		case "interrupt":
			close(interrupted)
			return json.RawMessage(`{}`), "", nil // never emits agent_end
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	var out, errBuf bytes.Buffer
	done := make(chan int, 1)
	start := time.Now()
	go func() {
		done <- Main(ctx, []string{"-p", "hi", "--cwd", dir, "--output-format", "json"}, &out, &errBuf,
			WithBridge(fb), WithInterruptWait(60*time.Millisecond))
	}()
	<-asked
	cancel()
	select {
	case code := <-done:
		if code != ExitInterrupted {
			t.Fatalf("exit = %d, want 130 (stderr=%s)", code, errBuf.String())
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("took %v, want fast return after interrupt grace", elapsed)
		}
		select {
		case <-interrupted:
		default:
			t.Error("interrupt call was not made")
		}
		lines := parseLines(t, out.String())
		if len(lines) != 1 || lines[0]["subtype"] != "error" || lines[0]["error"] != "interrupted" {
			t.Errorf("result = %v", lines)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Main did not return after interrupt grace")
	}
}

// ─── bridge errors ────────────────────────────────────────────────────────────

func TestBridgeErrorsExitCodes(t *testing.T) {
	dir := absDir(t, t.TempDir())

	t.Run("new_session bridge error → exit 1", func(t *testing.T) {
		fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			if typ == "new_session" {
				return nil, "bridge_unavailable", &acp.BridgeError{Code: "bridge_unavailable", Message: "bridge died"}
			}
			return json.RawMessage(`{}`), "", nil
		})
		code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir})
		if code != ExitError {
			t.Fatalf("exit = %d, want 1", code)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "new_session failed") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("switch_mode invalid_mode → exit 2", func(t *testing.T) {
		fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			switch typ {
			case "new_session":
				return json.RawMessage(`{"session_id":"s1"}`), "", nil
			case "switch_mode":
				if payload["mode"] != "hitl" {
					return nil, "", errors.New("expected hitl mode to reach bridge")
				}
				return nil, "invalid_mode", &acp.BridgeError{Code: "invalid_mode", Message: "unknown mode"}
			default:
				return json.RawMessage(`{}`), "", nil
			}
		})
		code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--mode", "hitl"})
		if code != ExitUsage {
			t.Fatalf("exit = %d, want 2", code)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "invalid_mode") {
			t.Errorf("stderr = %q, want bridge error message", stderr)
		}
		if modes := fb.callsOf("switch_mode"); len(modes) != 1 || modes[0]["mode"] != "hitl" {
			t.Errorf("switch_mode calls = %v, want one with mode=hitl", modes)
		}
		if len(fb.callsOf("ask_batch")) != 0 {
			t.Errorf("ask_batch should not be called after switch_mode failure")
		}
	})

	t.Run("switch_mode code-only failure → exit 2", func(t *testing.T) {
		fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			switch typ {
			case "new_session":
				return json.RawMessage(`{"session_id":"s1"}`), "", nil
			case "switch_mode":
				return nil, "invalid_mode", nil
			default:
				return json.RawMessage(`{}`), "", nil
			}
		})
		code, _, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir})
		if code != ExitUsage {
			t.Fatalf("exit = %d, want 2 (stderr=%s)", code, stderr)
		}
	})

	t.Run("unknown mode rejected before touching bridge", func(t *testing.T) {
		fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			return json.RawMessage(`{}`), "", nil
		})
		code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--mode", "chaos"})
		if code != ExitUsage {
			t.Fatalf("exit = %d, want 2 (stderr=%s)", code, stderr)
		}
		if stdout != "" {
			t.Errorf("stdout = %q, want empty", stdout)
		}
		if !strings.Contains(stderr, "invalid --mode") {
			t.Errorf("stderr = %q, want invalid --mode message", stderr)
		}
		if calls := fb.callTypes(); len(calls) != 0 {
			t.Errorf("unknown mode must fail before bridge calls, got %v", calls)
		}
	})

	t.Run("switch_model error → exit 2", func(t *testing.T) {
		fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			switch typ {
			case "new_session":
				return json.RawMessage(`{"session_id":"s1"}`), "", nil
			case "switch_model":
				return nil, "unknown_model", errors.New("unknown model: nope")
			default:
				return json.RawMessage(`{}`), "", nil
			}
		})
		code, _, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--model", "nope"})
		if code != ExitUsage {
			t.Fatalf("exit = %d, want 2", code)
		}
		if !strings.Contains(stderr, "switch_model") || !strings.Contains(stderr, "unknown model") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("switch_effort error → exit 2", func(t *testing.T) {
		fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			switch typ {
			case "new_session":
				return json.RawMessage(`{"session_id":"s1"}`), "", nil
			case "switch_effort":
				return nil, "", errors.New("bad effort")
			default:
				return json.RawMessage(`{}`), "", nil
			}
		})
		code, _, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--effort", "ultra"})
		if code != ExitUsage {
			t.Fatalf("exit = %d, want 2", code)
		}
		if !strings.Contains(stderr, "bad effort") {
			t.Errorf("stderr = %q", stderr)
		}
	})

	t.Run("ask_batch bridge error → result error + exit 1", func(t *testing.T) {
		fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
			switch typ {
			case "new_session":
				return json.RawMessage(`{"session_id":"s1"}`), "", nil
			case "ask_batch":
				return nil, "", errors.New("ask failed")
			default:
				return json.RawMessage(`{}`), "", nil
			}
		})
		code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--output-format", "json"})
		if code != ExitError {
			t.Fatalf("exit = %d, want 1", code)
		}
		lines := parseLines(t, stdout)
		if len(lines) != 1 || lines[0]["subtype"] != "error" || lines[0]["error"] != "ask failed" {
			t.Errorf("result = %v (stderr=%s)", lines, stderr)
		}
	})
}

// ─── argument parsing / validation ────────────────────────────────────────────

func TestArgsValidation(t *testing.T) {
	dir := absDir(t, t.TempDir())
	file := filepath.Join(dir, "not-a-dir.txt")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("write temp file: %v", err)
	}

	cases := []struct {
		name       string
		args       []string
		wantExit   int
		wantStdout string
		wantStderr string
	}{
		{name: "no prompt", args: []string{}, wantExit: 2, wantStderr: "prompt"},
		{name: "empty prompt", args: []string{"-p", ""}, wantExit: 2, wantStderr: "prompt"},
		{name: "flag missing value", args: []string{"-p"}, wantExit: 2},
		{name: "bad output format", args: []string{"-p", "hi", "--cwd", dir, "--output-format", "xml"}, wantExit: 2, wantStderr: "output-format"},
		{name: "bad resume traversal", args: []string{"-p", "hi", "--cwd", dir, "--resume", "../evil"}, wantExit: 2, wantStderr: "resume"},
		{name: "bad resume slash", args: []string{"-p", "hi", "--cwd", dir, "--resume", "a/b"}, wantExit: 2, wantStderr: "resume"},
		{name: "empty resume", args: []string{"-p", "hi", "--cwd", dir, "--resume="}, wantExit: 2, wantStderr: "resume"},
		{name: "empty model", args: []string{"-p", "hi", "--cwd", dir, "--model="}, wantExit: 2, wantStderr: "model"},
		{name: "empty effort", args: []string{"-p", "hi", "--cwd", dir, "--effort="}, wantExit: 2, wantStderr: "effort"},
		{name: "bad cwd missing", args: []string{"-p", "hi", "--cwd", filepath.Join(dir, "does-not-exist")}, wantExit: 2, wantStderr: "cwd"},
		{name: "bad cwd file", args: []string{"-p", "hi", "--cwd", file}, wantExit: 2, wantStderr: "not a directory"},
		{name: "unknown flag", args: []string{"-p", "hi", "--bogus"}, wantExit: 2},
		{name: "invalid mode", args: []string{"-p", "hi", "--cwd", dir, "--mode", "yolo"}, wantExit: 2, wantStderr: "mode"},
		{name: "help", args: []string{"--help"}, wantExit: 0, wantStderr: "Usage: hai-exec"},
		{name: "both -p and positional", args: []string{"-p", "hi", "extra"}, wantExit: 2, wantStderr: "positional"},
		{name: "version", args: []string{"--version"}, wantExit: 0, wantStdout: "hai-exec " + Version + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			// no bridge: validation failures must return before touching the bridge
			code := Main(context.Background(), tc.args, &out, &errBuf)
			if code != tc.wantExit {
				t.Fatalf("exit = %d, want %d (stdout=%q stderr=%q)", code, tc.wantExit, out.String(), errBuf.String())
			}
			if tc.wantStdout != "" && out.String() != tc.wantStdout {
				t.Errorf("stdout = %q, want %q", out.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(strings.ToLower(errBuf.String()), strings.ToLower(tc.wantStderr)) {
				t.Errorf("stderr = %q, want substring %q", errBuf.String(), tc.wantStderr)
			}
			if tc.wantExit != 0 && out.Len() != 0 {
				t.Errorf("stdout = %q, want empty on usage error", out.String())
			}
		})
	}
}

func TestParseArgsPositionalAndAliases(t *testing.T) {
	dir := absDir(t, t.TempDir())

	cfg, err := ParseArgs([]string{"--cwd", dir, "hello", "world"})
	if err != nil {
		t.Fatalf("ParseArgs positional: %v", err)
	}
	if cfg.Prompt != "hello world" {
		t.Errorf("Prompt = %q, want %q", cfg.Prompt, "hello world")
	}
	if cfg.Cwd != dir || cfg.OutputFormat != OutputText || cfg.Mode != ModeAuto {
		t.Errorf("cfg defaults = %+v", cfg)
	}

	cfg, err = ParseArgs([]string{"--print", "yo", "--cwd", dir, "--output-format", "stream-json", "--mode", "hitl"})
	if err != nil {
		t.Fatalf("ParseArgs --print: %v", err)
	}
	if cfg.Prompt != "yo" || cfg.OutputFormat != OutputStreamJSON || cfg.Mode != ModeHITL {
		t.Errorf("cfg = %+v", cfg)
	}

	// relative cwd resolves to absolute
	cfg, err = ParseArgs([]string{"-p", "hi", "--cwd", "."})
	if err != nil {
		t.Fatalf("ParseArgs relative cwd: %v", err)
	}
	if !filepath.IsAbs(cfg.Cwd) {
		t.Errorf("Cwd = %q, want absolute", cfg.Cwd)
	}
	wd, _ := os.Getwd()
	if cfg.Cwd != wd {
		t.Errorf("Cwd = %q, want %q", cfg.Cwd, wd)
	}

	// version short-circuits prompt requirement
	cfg, err = ParseArgs([]string{"--version"})
	if err != nil || !cfg.Version {
		t.Fatalf("ParseArgs --version = %+v, %v", cfg, err)
	}

	// ValidSessionID sanity
	for _, id := range []string{"sess-1", "abc123", "a_b"} {
		if !ValidSessionID(id) {
			t.Errorf("ValidSessionID(%q) = false, want true", id)
		}
	}
	for _, id := range []string{"", ".", "..", "a..b", "a/b", "a\\b", "a\x00b"} {
		if ValidSessionID(id) {
			t.Errorf("ValidSessionID(%q) = true, want false", id)
		}
	}
}

func TestPositionalPromptRuns(t *testing.T) {
	dir := absDir(t, t.TempDir())
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-pos"}`), "", nil
		case "ask_batch":
			fb.emit("sess-pos", &events.AgentEnd{
				EventType: events.AgentEndType, Content: "ok", FinishReason: core.FinishReasonStop,
			})
			return json.RawMessage(`{}`), "", nil
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})
	code, stdout, stderr := runMain(t, fb, []string{"--cwd", dir, "--output-format", "json", "trailing", "prompt"})
	if code != 0 {
		t.Fatalf("exit = %d, stderr=%s", code, stderr)
	}
	lines := parseLines(t, stdout)
	if len(lines) != 1 || lines[0]["result"] != "ok" {
		t.Fatalf("result = %v", lines)
	}
	askPayload := fb.callsOf("ask_batch")[0]
	msgs, _ := askPayload["messages"].([]any)
	msg0, _ := msgs[0].(map[string]any)
	blocks, _ := msg0["content"].([]any)
	block, _ := blocks[0].(map[string]any)
	if block["content"] != "trailing prompt" {
		t.Errorf("ask_batch prompt = %v, want %q", block["content"], "trailing prompt")
	}
}

func TestResumeUnknownSessionFailsBeforeNewSession(t *testing.T) {
	dir := absDir(t, t.TempDir())
	fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		if typ == "list" {
			return json.RawMessage(`{"sessions":[{"id":"someone-else"}]}`), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	code, stdout, stderr := runMain(t, fb, []string{"-p", "continue", "--cwd", dir, "--resume", "missing-sess"})
	if code != ExitUsage {
		t.Fatalf("exit = %d, want 2 (stderr=%s)", code, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "not found") {
		t.Errorf("stderr = %q, want not found", stderr)
	}
	if calls := fb.callTypes(); len(calls) != 1 || calls[0] != "list" {
		t.Errorf("bridge calls = %v, want only [list]", calls)
	}
}

func TestResumeLookupBridgeErrorExit1(t *testing.T) {
	dir := absDir(t, t.TempDir())
	fb := newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		if typ == "list" {
			return nil, "bridge_unavailable", &acp.BridgeError{Code: "bridge_unavailable", Message: "bridge died"}
		}
		return json.RawMessage(`{}`), "", nil
	})
	code, _, stderr := runMain(t, fb, []string{"-p", "continue", "--cwd", dir, "--resume", "sess-1"})
	if code != ExitError {
		t.Fatalf("exit = %d, want 1 (stderr=%s)", code, stderr)
	}
	if !strings.Contains(stderr, "resume lookup failed") {
		t.Errorf("stderr = %q", stderr)
	}
}

type rawStreamEvent struct {
	raw string
}

func (e *rawStreamEvent) Type() events.EventType { return events.EventType("llm_start") }
func (e *rawStreamEvent) MarshalJSON() ([]byte, error) {
	return []byte(e.raw), nil
}

func TestStreamJSONForwardsRawKnownBridgeEvents(t *testing.T) {
	dir := absDir(t, t.TempDir())
	var fb *fakeBridge
	fb = newFakeBridge(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			return json.RawMessage(`{"session_id":"sess-raw"}`), "", nil
		case "ask_batch":
			fb.emit("sess-raw", &rawStreamEvent{raw: `{"event_type":"llm_start","session_id":"sess-raw","model":"m","index":2}`})
			fb.emit("sess-raw", &events.AgentEnd{
				EventType: events.AgentEndType, RunId: "r1", Content: "ok", FinishReason: core.FinishReasonStop,
			})
			return json.RawMessage(`{}`), "", nil
		default:
			return json.RawMessage(`{}`), "", nil
		}
	})
	code, stdout, stderr := runMain(t, fb, []string{"-p", "hi", "--cwd", dir, "--output-format", "stream-json"})
	if code != 0 {
		t.Fatalf("exit = %d (stderr=%s)", code, stderr)
	}
	lines := parseLines(t, stdout)
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3 (%s)", len(lines), stdout)
	}
	raw := lines[0]
	if raw["type"] != "llm_start" || raw["session_id"] != "sess-raw" || raw["model"] != "m" || raw["index"] != float64(2) {
		t.Fatalf("raw event line = %v", raw)
	}
	if _, has := raw["event_type"]; has {
		t.Fatalf("event_type must be replaced by type: %v", raw)
	}
	if lines[len(lines)-1]["type"] != "result" {
		t.Fatalf("last line = %v", lines[len(lines)-1])
	}
}
