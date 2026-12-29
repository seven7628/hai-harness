package externalagent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type updateRecorder struct {
	mu      sync.Mutex
	updates []Update
	logs    []string
}

func (r *updateRecorder) onUpdate(u Update) {
	r.mu.Lock()
	r.updates = append(r.updates, u)
	r.mu.Unlock()
}

func (r *updateRecorder) onLog(line string) {
	r.mu.Lock()
	r.logs = append(r.logs, line)
	r.mu.Unlock()
}

func (r *updateRecorder) snapshot() []Update {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Update(nil), r.updates...)
}

func (r *updateRecorder) logsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.logs...)
}

func fakeSpec(t *testing.T, mode string, extraEnv map[string]string) Spec {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	env := map[string]string{
		"GO_WANT_FAKE_ACP": "1",
		"FAKE_ACP_MODE":    mode,
	}
	for k, v := range extraEnv {
		env[k] = v
	}
	return Spec{
		ID:        "fake",
		Name:      "Fake Agent",
		Command:   exe,
		Env:       env,
		Workspace: t.TempDir(),
	}
}

func waitCond(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func textOf(updates []Update) string {
	var b strings.Builder
	for _, u := range updates {
		if u.Kind == "text" {
			b.WriteString(u.Text)
		}
	}
	return b.String()
}

func TestStartPromptStreamingHappyPath(t *testing.T) {
	rec := &updateRecorder{}
	spec := fakeSpec(t, "happy", nil)
	sess, err := Start(context.Background(), spec, Handlers{
		OnUpdate: rec.onUpdate,
		OnLog:    rec.onLog,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		if err := sess.Close(context.Background()); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := sess.Wait(); err != nil {
			t.Errorf("Wait after Close: %v", err)
		}
	}()

	res, err := sess.Prompt(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if res.StopReason != "end_turn" {
		t.Fatalf("StopReason = %q, want end_turn", res.StopReason)
	}
	updates := rec.snapshot()
	if got := textOf(updates); got != "Hello world" {
		t.Fatalf("text = %q, want %q", got, "Hello world")
	}
	var sawReasoning, sawPlan, sawUsage bool
	var toolStarts, toolEnds []Update
	for _, u := range updates {
		switch u.Kind {
		case "reasoning":
			if u.Text == "thinking..." {
				sawReasoning = true
			}
		case "plan":
			if strings.Contains(u.Text, "step one") {
				sawPlan = true
			}
		case "usage":
			if u.Usage != nil && u.Usage.Used == 1200 && u.Usage.Size == 200000 &&
				u.Usage.Cost != nil && u.Usage.Cost.Amount == 0.0123 && u.Usage.Cost.Currency == "USD" {
				sawUsage = true
			}
		case "tool_start":
			toolStarts = append(toolStarts, u)
		case "tool_end":
			toolEnds = append(toolEnds, u)
		}
	}
	if !sawReasoning {
		t.Fatal("missing reasoning update")
	}
	if !sawPlan {
		t.Fatal("missing plan update")
	}
	if !sawUsage {
		t.Fatal("missing usage update")
	}
	if len(toolStarts) != 2 {
		t.Fatalf("tool_start count = %d, want 2", len(toolStarts))
	}
	ts := toolStarts[0]
	if ts.ToolID != "call-1" || ts.ToolName != "bash" || ts.ToolTitle != "bash: ls" || ts.ToolKind != "execute" {
		t.Fatalf("tool_start[0] = %+v", ts)
	}
	if ts.RawInput != `{"command":"ls"}` {
		t.Fatalf("tool_start[0].RawInput = %q", ts.RawInput)
	}
	if len(toolEnds) != 2 {
		t.Fatalf("tool_end count = %d, want 2", len(toolEnds))
	}
	if toolEnds[0].ToolID != "call-1" || toolEnds[0].Status != "completed" || toolEnds[0].IsError ||
		toolEnds[0].Content != "a.txt\nb.txt" {
		t.Fatalf("tool_end[0] = %+v", toolEnds[0])
	}
	if toolEnds[1].ToolID != "call-2" || toolEnds[1].Status != "failed" || !toolEnds[1].IsError ||
		toolEnds[1].Content != "boom" {
		t.Fatalf("tool_end[1] = %+v", toolEnds[1])
	}
}

func TestPermissionRoundtripDecisions(t *testing.T) {
	cases := []struct {
		name       string
		decision   PermissionDecision
		handlerErr bool
		noHandler  bool
		wantOption string
	}{
		{name: "allow", decision: PermissionDecision{Allow: true}, wantOption: "opt-allow-once"},
		{name: "always_allow", decision: PermissionDecision{Allow: true, Always: true}, wantOption: "opt-allow-always"},
		{name: "deny", decision: PermissionDecision{Allow: false}, wantOption: "opt-reject-once"},
		{name: "explicit_option", decision: PermissionDecision{OptionID: "opt-reject-always"}, wantOption: "opt-reject-always"},
		{name: "handler_error_denies", handlerErr: true, wantOption: "opt-reject-once"},
		{name: "no_handler_denies", noHandler: true, wantOption: "opt-reject-once"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &updateRecorder{}
			var gotReq PermissionRequest
			h := Handlers{OnUpdate: rec.onUpdate, OnLog: rec.onLog}
			if !tc.noHandler {
				h.OnPermission = func(ctx context.Context, req PermissionRequest) (PermissionDecision, error) {
					gotReq = req
					if tc.handlerErr {
						return PermissionDecision{}, errors.New("approval channel unavailable")
					}
					return tc.decision, nil
				}
			}
			sess, err := Start(context.Background(), fakeSpec(t, "permission", nil), h)
			if err != nil {
				t.Fatalf("Start: %v", err)
			}
			defer sess.Close(context.Background())
			res, err := sess.Prompt(context.Background(), "run ls")
			if err != nil {
				t.Fatalf("Prompt: %v", err)
			}
			if res.StopReason != "end_turn" {
				t.Fatalf("StopReason = %q", res.StopReason)
			}
			if !tc.noHandler {
				if gotReq.CallID != "call-1" || gotReq.Title != "bash: ls" || gotReq.Kind != "execute" {
					t.Fatalf("permission request = %+v", gotReq)
				}
				if gotReq.RawInput != `{"command":"ls"}` {
					t.Fatalf("RawInput = %q", gotReq.RawInput)
				}
				if len(gotReq.Options) != 4 || gotReq.Options[0].Kind != "allow_once" {
					t.Fatalf("options = %+v", gotReq.Options)
				}
			}
			if got := textOf(rec.snapshot()); !strings.Contains(got, "decision="+tc.wantOption) {
				t.Fatalf("agent saw %q, want decision=%s", got, tc.wantOption)
			}
			_ = sess.Close(context.Background())
		})
	}
}

func TestPermissionAutoApprove(t *testing.T) {
	rec := &updateRecorder{}
	called := false
	spec := fakeSpec(t, "permission", nil)
	spec.AutoApprove = true
	sess, err := Start(context.Background(), spec, Handlers{
		OnUpdate: rec.onUpdate,
		OnPermission: func(ctx context.Context, req PermissionRequest) (PermissionDecision, error) {
			called = true
			return PermissionDecision{Allow: false}, nil
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "run ls"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if called {
		t.Fatal("OnPermission should not be called when AutoApprove is set")
	}
	if got := textOf(rec.snapshot()); !strings.Contains(got, "decision=opt-allow-once") {
		t.Fatalf("agent saw %q, want decision=opt-allow-once", got)
	}
}

func TestPromptErrorResponse(t *testing.T) {
	sess, err := Start(context.Background(), fakeSpec(t, "error_response", nil), Handlers{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "hi"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Prompt error = %v, want boom", err)
	}
}

func TestPromptRefusalStopReason(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "refusal", nil), Handlers{OnUpdate: rec.onUpdate})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	res, err := sess.Prompt(context.Background(), "hi")
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if res.StopReason != "refusal" {
		t.Fatalf("StopReason = %q, want refusal", res.StopReason)
	}
}

func TestProcessCrashMidPrompt(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "crash", nil), Handlers{
		OnUpdate: rec.onUpdate,
		OnLog:    rec.onLog,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	_, err = sess.Prompt(context.Background(), "hi")
	if err == nil {
		t.Fatal("Prompt succeeded, want process crash error")
	}
	if !strings.Contains(err.Error(), "panic: boom") {
		t.Fatalf("error = %v, want stderr snippet panic: boom", err)
	}
	if !strings.Contains(textOf(rec.snapshot()), "partial") {
		t.Fatalf("missing partial text update: %+v", rec.snapshot())
	}
	foundLog := false
	for _, l := range rec.logsSnapshot() {
		if strings.Contains(l, "panic: boom") {
			foundLog = true
		}
	}
	if !foundLog {
		t.Fatalf("OnLog did not receive stderr line: %v", rec.logsSnapshot())
	}
	if werr := sess.Wait(); werr == nil {
		t.Fatal("Wait returned nil after crash")
	}
	_ = sess.Close(context.Background())
}

func TestCancelDuringPrompt(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "slow_cancel", nil), Handlers{OnUpdate: rec.onUpdate})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())

	type promptOut struct {
		res PromptResult
		err error
	}
	done := make(chan promptOut, 1)
	go func() {
		res, err := sess.Prompt(context.Background(), "wait")
		done <- promptOut{res, err}
	}()
	waitCond(t, 3*time.Second, "fake agent waiting", func() bool {
		return strings.Contains(textOf(rec.snapshot()), "waiting")
	})
	if err := sess.Cancel(context.Background()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case out := <-done:
		if out.err != nil {
			t.Fatalf("Prompt err = %v", out.err)
		}
		if out.res.StopReason != "cancelled" {
			t.Fatalf("StopReason = %q, want cancelled", out.res.StopReason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Prompt did not return after Cancel")
	}
}

func TestPromptContextCancellation(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "slow_cancel", nil), Handlers{OnUpdate: rec.onUpdate})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())

	ctx, cancel := context.WithCancel(context.Background())
	type promptOut struct {
		res PromptResult
		err error
	}
	done := make(chan promptOut, 1)
	go func() {
		res, err := sess.Prompt(ctx, "wait")
		done <- promptOut{res, err}
	}()
	waitCond(t, 3*time.Second, "fake agent waiting", func() bool {
		return strings.Contains(textOf(rec.snapshot()), "waiting")
	})
	cancel()
	select {
	case out := <-done:
		if out.res.StopReason != "cancelled" {
			t.Fatalf("StopReason = %q, want cancelled", out.res.StopReason)
		}
		if out.err != nil && !errors.Is(out.err, context.Canceled) {
			t.Fatalf("unexpected err = %v", out.err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Prompt did not return after context cancellation")
	}
}

func TestCloseKillsUnresponsiveAgent(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "hang", nil), Handlers{OnUpdate: rec.onUpdate})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	go func() {
		_, _ = sess.Prompt(context.Background(), "hang")
	}()
	waitCond(t, 3*time.Second, "fake agent hanging", func() bool {
		return strings.Contains(textOf(rec.snapshot()), "hanging")
	})
	closed := make(chan struct{})
	go func() {
		_ = sess.Close(context.Background())
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(8 * time.Second):
		t.Fatal("Close did not return for unresponsive agent")
	}
	if err := sess.Wait(); err == nil {
		t.Fatal("Wait returned nil after killing unresponsive agent")
	}
	// Idempotent close.
	if err := sess.Close(context.Background()); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestEnvScrubAndConfiguredEnv(t *testing.T) {
	t.Setenv("HARNESS_API_KEY", "secret-harness")
	t.Setenv("OTHER_API_TOKEN", "secret-token")
	t.Setenv("MY_SECRET", "secret-value")
	t.Setenv("PLAIN_TOKEN", "secret-plain")
	t.Setenv("API_TOKEN", "secret-bare")

	rec := &updateRecorder{}
	spec := fakeSpec(t, "env", map[string]string{
		"FAKE_CONFIG_VAR": "hello",
		"USER_API_KEY":    "explicit",
	})
	sess, err := Start(context.Background(), spec, Handlers{OnUpdate: rec.onUpdate})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "env"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	var payload struct {
		Env map[string]string `json:"env"`
		Cwd string            `json:"cwd"`
	}
	found := false
	for _, u := range rec.snapshot() {
		if u.Kind != "text" || !strings.HasPrefix(u.Text, "env:") {
			continue
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(u.Text, "env:")), &payload); err != nil {
			t.Fatalf("bad env payload %q: %v", u.Text, err)
		}
		found = true
	}
	if !found {
		t.Fatalf("no env payload in updates: %+v", rec.snapshot())
	}
	for _, k := range []string{"HARNESS_API_KEY", "OTHER_API_TOKEN", "MY_SECRET", "PLAIN_TOKEN", "API_TOKEN"} {
		if v, ok := payload.Env[k]; ok {
			t.Fatalf("secret env %s leaked to agent: %q", k, v)
		}
	}
	if payload.Env["FAKE_CONFIG_VAR"] != "hello" {
		t.Fatalf("configured env missing: %v", payload.Env)
	}
	if payload.Env["USER_API_KEY"] != "explicit" {
		t.Fatalf("explicitly configured API key env missing: %v", payload.Env)
	}
	if got, want := payload.Env["HOME"], os.Getenv("HOME"); got != want {
		t.Fatalf("HOME = %q, want %q", got, want)
	}
	gotCwd, _ := filepath.EvalSymlinks(payload.Cwd)
	wantCwd, _ := filepath.EvalSymlinks(spec.Workspace)
	if gotCwd != wantCwd {
		t.Fatalf("cwd = %q, want %q", payload.Cwd, spec.Workspace)
	}
}

func TestHostRequestsDeclinedAndUnsupported(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "host_requests", nil), Handlers{OnUpdate: rec.onUpdate})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	text := textOf(rec.snapshot())
	if !strings.Contains(text, "elicitation=decline") {
		t.Fatalf("elicitation not declined: %q", text)
	}
	if !strings.Contains(text, "fs_error=-32601") {
		t.Fatalf("fs request not rejected with -32601: %q", text)
	}
}

func TestSessionIDExposed(t *testing.T) {
	sess, err := Start(context.Background(), fakeSpec(t, "happy", nil), Handlers{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = sess.Close(context.Background())
		_ = sess.Wait()
	}()
	if got := sess.SessionID(); got != fakeSessionID {
		t.Fatalf("SessionID = %q, want %q", got, fakeSessionID)
	}
}

func TestStartResumesExistingSession(t *testing.T) {
	rec := &updateRecorder{}
	spec := fakeSpec(t, "resume_ok", nil)
	spec.SessionID = "resume-me-42"
	sess, err := Start(context.Background(), spec, Handlers{OnUpdate: rec.onUpdate, OnLog: rec.onLog})
	if err != nil {
		t.Fatalf("Start resume: %v", err)
	}
	defer func() {
		_ = sess.Close(context.Background())
		_ = sess.Wait()
	}()
	if got := sess.SessionID(); got != "resume-me-42" {
		t.Fatalf("SessionID = %q, want resume-me-42", got)
	}
	if _, err := sess.Prompt(context.Background(), "continue"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if got := textOf(rec.snapshot()); got != "resumed:resume-me-42" {
		t.Fatalf("prompt text = %q, want resumed:resume-me-42", got)
	}
}

func TestStartResumeUnsupportedReportsBothMethods(t *testing.T) {
	spec := fakeSpec(t, "happy", nil)
	spec.SessionID = "no-such-session"
	_, err := Start(context.Background(), spec, Handlers{})
	if err == nil {
		t.Fatal("Start succeeded, want resume failure")
	}
	msg := err.Error()
	if !strings.Contains(msg, "session/resume") || !strings.Contains(msg, "session/load") {
		t.Fatalf("Start error = %q, want both resume methods mentioned", msg)
	}
}

func TestStartRejectsUnsupportedProtocolVersion(t *testing.T) {
	_, err := Start(context.Background(), fakeSpec(t, "bad_version", nil), Handlers{})
	if err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("Start error = %v, want protocol version mismatch", err)
	}
}

func TestElicitationHandlerRoundtrip(t *testing.T) {
	rec := &updateRecorder{}
	var gotReq ElicitationRequest
	sess, err := Start(context.Background(), fakeSpec(t, "elicitation", nil), Handlers{
		OnUpdate: rec.onUpdate,
		OnLog:    rec.onLog,
		OnElicitation: func(ctx context.Context, req ElicitationRequest) (ElicitationResponse, error) {
			gotReq = req
			return ElicitationResponse{
				Action:  "accept",
				Content: map[string]any{"choice": "beta", "note": "hi"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "ask me"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if gotReq.Mode != "form" || gotReq.Message != "pick config" || len(gotReq.Schema) == 0 || gotReq.SessionID != fakeSessionID {
		t.Fatalf("elicitation request = %+v", gotReq)
	}
	text := textOf(rec.snapshot())
	if !strings.Contains(text, "elicit=accept") {
		t.Fatalf("agent did not see accept: %q", text)
	}
	if !strings.Contains(text, `"choice":"beta"`) || !strings.Contains(text, `"note":"hi"`) {
		t.Fatalf("agent did not receive content: %q", text)
	}
}

func TestElicitationHandlerErrorDeclines(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "elicitation", nil), Handlers{
		OnUpdate: rec.onUpdate,
		OnLog:    rec.onLog,
		OnElicitation: func(ctx context.Context, req ElicitationRequest) (ElicitationResponse, error) {
			return ElicitationResponse{}, errors.New("no waiter")
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "ask me"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	text := textOf(rec.snapshot())
	if !strings.Contains(text, "elicit=decline") {
		t.Fatalf("want decline, got %q", text)
	}
}

func TestPromptToleratesNoisyStdout(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "noisy", nil), Handlers{
		OnUpdate: rec.onUpdate,
		OnLog:    rec.onLog,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if got := textOf(rec.snapshot()); got != "hi" {
		t.Fatalf("text = %q, want hi", got)
	}
	foundNoise := false
	for _, l := range rec.logsSnapshot() {
		if strings.Contains(l, "ignoring non-JSON stdout line") {
			foundNoise = true
		}
	}
	if !foundNoise {
		t.Fatalf("expected non-JSON line to be logged: %v", rec.logsSnapshot())
	}
}

func TestPromptDrainsHugeStderrLine(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "stderr_flood", nil), Handlers{
		OnUpdate: rec.onUpdate,
		OnLog:    rec.onLog,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := sess.Prompt(ctx, "flood"); err != nil {
		t.Fatalf("Prompt with huge stderr line: %v", err)
	}
	if got := textOf(rec.snapshot()); got != "flooded" {
		t.Fatalf("text = %q, want flooded", got)
	}
}

func TestToolProgressUpdateIsNotTerminal(t *testing.T) {
	rec := &updateRecorder{}
	sess, err := Start(context.Background(), fakeSpec(t, "tool_progress", nil), Handlers{OnUpdate: rec.onUpdate})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer sess.Close(context.Background())
	if _, err := sess.Prompt(context.Background(), "grep"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	var ends []Update
	for _, u := range rec.snapshot() {
		if u.Kind == "tool_start" {
			if u.ToolID != "call-p" || u.ToolName != "grep" {
				t.Fatalf("tool_start = %+v", u)
			}
		}
		if u.Kind == "tool_end" && u.ToolID == "call-p" {
			ends = append(ends, u)
		}
	}
	if len(ends) != 2 {
		t.Fatalf("tool_end count = %d, want 2 (progress + completed): %+v", len(ends), ends)
	}
	if ends[0].Status != "in_progress" || ends[0].Content != "partial" || ends[0].IsError {
		t.Fatalf("progress update = %+v", ends[0])
	}
	if ends[1].Status != "completed" || ends[1].IsError {
		t.Fatalf("terminal update = %+v", ends[1])
	}
}

func TestReadLinesBoundedContinuesAfterOverlongLine(t *testing.T) {
	var got []string
	var flags []bool
	// >64KB forces bufio.ErrBufferFull and then overflow past maxLine.
	long := strings.Repeat("a", 200<<10)
	input := long + "\nok\nlast"
	err := readLinesBounded(strings.NewReader(input), 64, func(line string, truncated bool) {
		got = append(got, line)
		flags = append(flags, truncated)
	})
	if err != nil {
		t.Fatalf("readLinesBounded: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("lines = %d (%v), want 3", len(got), flags)
	}
	if !flags[0] || len(got[0]) != 64 {
		t.Fatalf("first line truncated=%v len=%d, want true/64", flags[0], len(got[0]))
	}
	if flags[1] || got[1] != "ok" {
		t.Fatalf("second line = %q truncated=%v", got[1], flags[1])
	}
	if flags[2] || got[2] != "last" {
		t.Fatalf("last line = %q truncated=%v", got[2], flags[2])
	}
}
