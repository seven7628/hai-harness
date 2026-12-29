package haiexec

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/desktop/acp"
	"github.com/seven7628/hai-harness/events"
)

const (
	defaultCallTimeout       = 60 * time.Second
	defaultNewSessionTimeout = 120 * time.Second
	defaultInterruptWait     = 3 * time.Second
	defaultInterruptCall     = 5 * time.Second
	defaultControlWait       = 2 * time.Second
)

// Options configures Run/Main (mostly for tests: injectable bridge + timeouts).
type Options struct {
	// Bridge injects an in-memory acp.Bridge implementation (tests). When nil,
	// BridgeFactory / acp.StartBridge(cfg.BridgePath) is used.
	Bridge        acp.Bridge
	BridgeFactory func(bridgePath string) (acp.Bridge, error)

	CallTimeout       time.Duration
	NewSessionTimeout time.Duration
	InterruptWait     time.Duration
	InterruptCall     time.Duration
	ControlWait       time.Duration

	Stdout io.Writer
	Stderr io.Writer
}

// Option mutates Options.
type Option func(*Options)

// WithBridge injects an in-memory bridge for tests.
func WithBridge(b acp.Bridge) Option { return func(o *Options) { o.Bridge = b } }

// WithBridgeFactory overrides how hai-bridge is started.
func WithBridgeFactory(f func(string) (acp.Bridge, error)) Option {
	return func(o *Options) { o.BridgeFactory = f }
}

// WithCallTimeout overrides the per-command bridge timeout (default 60s).
func WithCallTimeout(d time.Duration) Option { return func(o *Options) { o.CallTimeout = d } }

// WithNewSessionTimeout overrides the new_session bridge timeout (default 120s).
func WithNewSessionTimeout(d time.Duration) Option {
	return func(o *Options) { o.NewSessionTimeout = d }
}

// WithInterruptWait overrides how long to wait for agent_end after interrupt
// (default 3s).
func WithInterruptWait(d time.Duration) Option { return func(o *Options) { o.InterruptWait = d } }

// WithControlWait overrides how long to wait for in-flight approve/answer calls
// before emitting the final result line (default 2s).
func WithControlWait(d time.Duration) Option { return func(o *Options) { o.ControlWait = d } }

func normalizeOptions(o Options) Options {
	if o.CallTimeout <= 0 {
		o.CallTimeout = defaultCallTimeout
	}
	if o.NewSessionTimeout <= 0 {
		o.NewSessionTimeout = defaultNewSessionTimeout
	}
	if o.InterruptWait <= 0 {
		o.InterruptWait = defaultInterruptWait
	}
	if o.InterruptCall <= 0 {
		o.InterruptCall = defaultInterruptCall
	}
	if o.ControlWait <= 0 {
		o.ControlWait = defaultControlWait
	}
	if o.Stdout == nil {
		o.Stdout = io.Discard
	}
	if o.Stderr == nil {
		o.Stderr = io.Discard
	}
	return o
}

// Result is the final `type:"result"` line (schema v1). The same object is
// emitted as the last stream-json line and as the single json-mode object.
type Result struct {
	Type         string      `json:"type"`
	Subtype      string      `json:"subtype"`
	SessionID    string      `json:"session_id"`
	Result       string      `json:"result"`
	Error        string      `json:"error"`
	FinishReason string      `json:"finish_reason"`
	Usage        *core.Usage `json:"usage"`
	DurationMS   int64       `json:"duration_ms"`
}

// Main parses args, runs the headless session, writes protocol output to stdout
// and diagnostics to stderr, and returns the process exit code.
func Main(ctx context.Context, args []string, stdout, stderr io.Writer, opts ...Option) int {
	o := Options{Stdout: stdout, Stderr: stderr}
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	o = normalizeOptions(o)

	cfg, err := ParseArgs(args)
	if err != nil {
		fmt.Fprintf(o.Stderr, "hai-exec: %v\n", err)
		return ExitUsage
	}
	if cfg.Help {
		fmt.Fprint(o.Stderr, usageText)
		return ExitOK
	}
	if cfg.Version {
		fmt.Fprintf(o.Stdout, "hai-exec %s\n", Version)
		return ExitOK
	}
	return Run(ctx, cfg, o)
}

// Run executes a parsed Config.
func Run(ctx context.Context, cfg Config, opts Options) int {
	o := normalizeOptions(opts)
	if ctx == nil {
		ctx = context.Background()
	}
	r := newRunner(cfg, o)
	defer r.ctlCancel()

	var bridge acp.Bridge
	if o.Bridge != nil {
		bridge = o.Bridge
	} else {
		factory := o.BridgeFactory
		if factory == nil {
			factory = func(path string) (acp.Bridge, error) { return acp.StartBridge(path) }
		}
		b, err := factory(cfg.BridgePath)
		if err != nil {
			r.errorf("%v", err)
			return ExitError
		}
		bridge = b
	}
	r.bridge = bridge
	defer func() { _ = bridge.Close() }()
	bridge.SetEventHandler(r.handleBridgeEvent)

	// 0. --resume: verify the session exists in this workspace before calling
	// new_session. bridge's new_session silently creates a fresh session for an
	// unknown id, which would make a typo look like a successful resume.
	if cfg.Resume != "" {
		found, verr := r.resumeSessionExists(ctx, cfg.Cwd, cfg.Resume)
		if verr != nil {
			if ctx.Err() != nil {
				r.errorf("interrupted")
				return ExitInterrupted
			}
			r.errorf("resume lookup failed: %v", verr)
			return ExitError
		}
		if !found {
			r.errorf("--resume session %q not found in workspace %s", cfg.Resume, cfg.Cwd)
			return ExitUsage
		}
	}

	// 1. new_session
	newPayload := map[string]any{"workspace": cfg.Cwd}
	if cfg.Resume != "" {
		newPayload["id"] = cfg.Resume
	}
	data, code, err := r.call(ctx, r.opts.NewSessionTimeout, "new_session", newPayload)
	if err != nil {
		if ctx.Err() != nil {
			r.errorf("interrupted")
			return ExitInterrupted
		}
		r.errorf("new_session failed: %v", err)
		return ExitError
	}
	if code != "" {
		r.debugf("new_session returned code %q", code)
	}
	sid := parseNewSessionID(data, cfg.Resume)
	if sid == "" {
		r.errorf("new_session response missing session_id")
		return ExitError
	}
	r.setSessionID(sid)
	r.debugf("session %s ready (workspace %s)", sid, cfg.Cwd)

	// 2. switch_mode (validate via bridge; any failure is a config error → exit 2)
	if errMsg, err := r.applySwitch(ctx, "switch_mode", map[string]any{
		"workspace":  cfg.Cwd,
		"session_id": sid,
		"mode":       cfg.Mode,
	}); err != nil {
		if ctx.Err() != nil {
			return r.emitOutcome(r.interruptedSetupOutcome())
		}
		r.stopStreaming()
		r.errorf("switch_mode %q failed: %s", cfg.Mode, errMsg)
		return ExitUsage
	}
	// Defense in depth: even if a bridge accepts an unknown mode, the CLI
	// contract only allows the three product modes.
	switch cfg.Mode {
	case ModeHITL, ModeAuto, ModeFullAccess:
	default:
		r.stopStreaming()
		r.errorf("invalid --mode %q (want hitl|auto|full-access)", cfg.Mode)
		return ExitUsage
	}

	// 3. optional model / effort
	if cfg.Model != "" {
		if errMsg, err := r.applySwitch(ctx, "switch_model", map[string]any{
			"workspace":  cfg.Cwd,
			"session_id": sid,
			"model":      cfg.Model,
		}); err != nil {
			if ctx.Err() != nil {
				return r.emitOutcome(r.interruptedSetupOutcome())
			}
			r.stopStreaming()
			r.errorf("switch_model %q failed: %s", cfg.Model, errMsg)
			return ExitUsage
		}
	}
	if cfg.Effort != "" {
		if errMsg, err := r.applySwitch(ctx, "switch_effort", map[string]any{
			"workspace":  cfg.Cwd,
			"session_id": sid,
			"effort":     cfg.Effort,
		}); err != nil {
			if ctx.Err() != nil {
				return r.emitOutcome(r.interruptedSetupOutcome())
			}
			r.stopStreaming()
			r.errorf("switch_effort %q failed: %s", cfg.Effort, errMsg)
			return ExitUsage
		}
	}

	// 4. ask_batch with the prompt
	r.runStart = time.Now()
	askPayload := map[string]any{
		"workspace":  cfg.Cwd,
		"session_id": sid,
		"messages": []any{
			map[string]any{
				"content": []any{
					map[string]any{"type": "text", "content": cfg.Prompt},
				},
			},
		},
	}
	_, code, err = r.call(ctx, r.opts.CallTimeout, "ask_batch", askPayload)
	if err != nil {
		if ctx.Err() != nil {
			return r.emitOutcome(r.interruptAndCollect())
		}
		return r.emitOutcome(outcome{
			subtype:      "error",
			errMsg:       err.Error(),
			finishReason: "error",
			durationMS:   r.elapsedMS(),
			exit:         ExitError,
		})
	}
	if code != "" {
		r.debugf("ask_batch returned code %q", code)
	}

	// 5. wait for the terminal event for this session.
	select {
	case t := <-r.terminalCh:
		return r.emitOutcome(r.outcomeFromTerminal(&t, false))
	default:
	}
	select {
	case t := <-r.terminalCh:
		return r.emitOutcome(r.outcomeFromTerminal(&t, false))
	case <-ctx.Done():
		return r.emitOutcome(r.interruptAndCollect())
	}
}

// resumeSessionExists asks bridge `list` whether sessionID belongs to workspace.
func (r *runner) resumeSessionExists(ctx context.Context, workspace, sessionID string) (bool, error) {
	data, code, err := r.call(ctx, r.opts.CallTimeout, "list", map[string]any{"workspace": workspace})
	if err != nil {
		if code != "" && !strings.Contains(err.Error(), code) {
			return false, fmt.Errorf("%s: %w", code, err)
		}
		return false, err
	}
	if code != "" {
		return false, fmt.Errorf("bridge list returned code %q", code)
	}
	var resp struct {
		Sessions []struct {
			ID string `json:"id"`
		} `json:"sessions"`
	}
	if trimmed := strings.TrimSpace(string(data)); trimmed != "" && trimmed != "null" {
		if err := json.Unmarshal(data, &resp); err != nil {
			return false, fmt.Errorf("invalid list response from bridge: %w", err)
		}
	}
	for _, it := range resp.Sessions {
		if it.ID == sessionID {
			return true, nil
		}
	}
	return false, nil
}

func parseNewSessionID(data json.RawMessage, resume string) string {
	var resp struct {
		SessionID string `json:"session_id"`
	}
	if len(data) > 0 {
		_ = json.Unmarshal(data, &resp)
	}
	if resp.SessionID != "" {
		return resp.SessionID
	}
	return resume
}

type terminalKind int

const (
	termAgentEnd terminalKind = iota
	termRunError
	termBudgetExceeded
)

type terminal struct {
	kind     terminalKind
	agentEnd *events.AgentEnd
	runErr   *events.SessionRunError
	budget   *events.SessionBudgetExceeded
}

type outcome struct {
	subtype      string
	result       string
	errMsg       string
	finishReason string
	usage        *core.Usage
	durationMS   int64
	exit         int
}

type runner struct {
	cfg    Config
	opts   Options
	bridge acp.Bridge

	stdout io.Writer
	stderr io.Writer
	outMu  sync.Mutex
	errMu  sync.Mutex

	stateMu   sync.Mutex
	sessionID string
	done      bool

	terminalCh chan terminal
	runStart   time.Time

	// controlCtx 取消在途的 approve / answer_question 调用（emitOutcome 收尾时
	// 超时取消，避免后台 goroutine 在 Main 返回后继续写 stderr / 打桥）。
	ctlCtx    context.Context
	ctlCancel context.CancelFunc

	wg sync.WaitGroup
}

func newRunner(cfg Config, opts Options) *runner {
	ctlCtx, ctlCancel := context.WithCancel(context.Background())
	return &runner{
		cfg:        cfg,
		opts:       opts,
		stdout:     opts.Stdout,
		stderr:     opts.Stderr,
		terminalCh: make(chan terminal, 1),
		ctlCtx:     ctlCtx,
		ctlCancel:  ctlCancel,
	}
}

func (r *runner) setSessionID(sid string) {
	r.stateMu.Lock()
	r.sessionID = sid
	r.stateMu.Unlock()
}

func (r *runner) getSessionID() string {
	r.stateMu.Lock()
	defer r.stateMu.Unlock()
	return r.sessionID
}

func (r *runner) stopStreaming() {
	r.stateMu.Lock()
	r.done = true
	r.stateMu.Unlock()
}

func (r *runner) elapsedMS() int64 {
	if r.runStart.IsZero() {
		return 0
	}
	ms := time.Since(r.runStart).Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

func (r *runner) call(ctx context.Context, timeout time.Duration, typ string, payload map[string]any) (json.RawMessage, string, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	r.debugf("bridge call %s", typ)
	return r.bridge.Call(ctx, typ, payload)
}

// applySwitch calls switch_mode / switch_model / switch_effort and treats any
// bridge error (or non-empty ok-code) as a parameter/config failure.
func (r *runner) applySwitch(ctx context.Context, typ string, payload map[string]any) (string, error) {
	_, code, err := r.call(ctx, r.opts.CallTimeout, typ, payload)
	if err == nil && code == "" {
		return "", nil
	}
	var msg string
	switch {
	case err != nil && code != "" && !strings.Contains(err.Error(), code):
		msg = code + ": " + err.Error()
	case err != nil:
		msg = err.Error()
	default:
		msg = code
	}
	return msg, fmt.Errorf("%s", msg)
}

// ─── event handling ───────────────────────────────────────────────────────────

func (r *runner) handleBridgeEvent(sessionID string, ev events.Event) {
	if ev == nil {
		return
	}
	r.stateMu.Lock()
	if r.sessionID == "" || sessionID != r.sessionID || r.done {
		r.stateMu.Unlock()
		return
	}
	if r.cfg.OutputFormat == OutputStreamJSON {
		r.writeEventLine(sessionID, ev)
	}
	r.debugf("event %s (session %s)", eventTypeOf(ev), sessionID)

	switch e := ev.(type) {
	case *events.ToolApprovalRequested:
		r.startApprovalDenial(sessionID, e)
	case *events.AskUserQuestion:
		r.startQuestionFallback(sessionID, e)
	case *events.AgentEnd:
		// Child/sub-agent runs settle independently; never end the headless run
		// on their agent_end (matches the ACP adapter).
		if e.ParentRunId != "" || e.Depth > 0 {
			r.stateMu.Unlock()
			return
		}
		r.done = true
		r.stateMu.Unlock()
		r.terminalCh <- terminal{kind: termAgentEnd, agentEnd: e}
		return
	case *events.SessionRunError:
		r.done = true
		r.stateMu.Unlock()
		r.terminalCh <- terminal{kind: termRunError, runErr: e}
		return
	case *events.SessionBudgetExceeded:
		r.done = true
		r.stateMu.Unlock()
		r.terminalCh <- terminal{kind: termBudgetExceeded, budget: e}
		return
	}
	r.stateMu.Unlock()
}

func (r *runner) startApprovalDenial(sessionID string, e *events.ToolApprovalRequested) {
	// Headless mode has no approval UI: auto-deny immediately so the run never
	// hangs waiting on a 30-minute approval timeout. Call the bridge from a
	// goroutine — the event handler runs on the bridge read loop.
	r.writeStderr(fmt.Sprintf("auto-denied approval %s %s\n", e.Id, e.Name))
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ctx, cancel := context.WithTimeout(r.ctlCtx, r.opts.CallTimeout)
		defer cancel()
		_, code, err := r.bridge.Call(ctx, "approve", map[string]any{
			"workspace":  r.cfg.Cwd,
			"session_id": sessionID,
			"id":         e.Id,
			"approve":    false,
		})
		if err != nil {
			r.writeStderr(fmt.Sprintf("hai-exec: auto-deny approval %s failed: %v\n", e.Id, err))
			return
		}
		if code != "" {
			r.debugf("approve %s returned code %q", e.Id, code)
		}
	}()
}

func (r *runner) startQuestionFallback(sessionID string, e *events.AskUserQuestion) {
	answers := make([]map[string]any, 0, len(e.Questions))
	for _, q := range e.Questions {
		answers = append(answers, map[string]any{
			"question_id": q.Id,
			"answer":      HeadlessQuestionFallback,
		})
	}
	r.debugf("ask_user_question batch %s: answering %d question(s) with headless fallback", e.Id, len(answers))
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		ctx, cancel := context.WithTimeout(r.ctlCtx, r.opts.CallTimeout)
		defer cancel()
		_, code, err := r.bridge.Call(ctx, "answer_question", map[string]any{
			"workspace":  r.cfg.Cwd,
			"session_id": sessionID,
			"batch_id":   e.Id,
			"answers":    answers,
		})
		if err != nil {
			r.writeStderr(fmt.Sprintf("hai-exec: answer_question batch %s failed: %v\n", e.Id, err))
			return
		}
		if code != "" {
			r.debugf("answer_question batch %s returned code %q", e.Id, code)
		}
	}()
}

// ─── interrupt / terminals / output ───────────────────────────────────────────

func (r *runner) interruptAndCollect() outcome {
	r.interruptSession()
	var t *terminal
	timer := time.NewTimer(r.opts.InterruptWait)
	defer timer.Stop()
	select {
	case tt := <-r.terminalCh:
		t = &tt
	case <-timer.C:
	}
	return r.outcomeFromTerminal(t, true)
}

func (r *runner) interruptedSetupOutcome() outcome {
	r.interruptSession()
	r.stopStreaming()
	return outcome{
		subtype:      "error",
		errMsg:       "interrupted",
		finishReason: "abort",
		durationMS:   r.elapsedMS(),
		exit:         ExitInterrupted,
	}
}

func (r *runner) interruptSession() {
	sid := r.getSessionID()
	if sid == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.opts.InterruptCall)
	defer cancel()
	_, code, err := r.bridge.Call(ctx, "interrupt", map[string]any{
		"workspace":  r.cfg.Cwd,
		"session_id": sid,
	})
	if err != nil {
		r.writeStderr(fmt.Sprintf("hai-exec: interrupt failed: %v\n", err))
		return
	}
	if code == "interrupt_fallback" {
		r.writeStderr("hai-exec: interrupt returned interrupt_fallback (bridge interrupted the whole workspace)\n")
		return
	}
	if code != "" {
		r.debugf("interrupt returned code %q", code)
	}
}

func (r *runner) outcomeFromTerminal(t *terminal, interrupted bool) outcome {
	o := outcome{subtype: "success", durationMS: r.elapsedMS(), exit: ExitOK}
	if t != nil {
		switch t.kind {
		case termAgentEnd:
			e := t.agentEnd
			o.result = e.Content
			o.usage = e.Usage
			o.finishReason = string(e.FinishReason)
			if e.DurationMS > 0 {
				o.durationMS = e.DurationMS
			}
			switch e.FinishReason {
			case core.FinishReasonError:
				o.subtype = "error"
				o.errMsg = e.Error
				if o.errMsg == "" {
					o.errMsg = "run error"
				}
				o.exit = ExitError
			case core.FinishReasonAbort:
				o.subtype = "error"
				o.errMsg = e.Error
				if o.errMsg == "" {
					o.errMsg = "run aborted"
				}
				o.exit = ExitError
			default:
				// stop / length / max_iterations / content_filter / tool_call
				o.exit = ExitOK
			}
		case termRunError:
			o.subtype = "error"
			o.errMsg = t.runErr.Error
			if o.errMsg == "" {
				o.errMsg = "run error"
			}
			o.finishReason = "error"
			o.exit = ExitError
		case termBudgetExceeded:
			o.subtype = "error"
			o.errMsg = "session budget exceeded"
			o.finishReason = "error"
			o.exit = ExitError
		}
	} else {
		o.subtype = "error"
		o.errMsg = "interrupted"
		o.finishReason = "abort"
		o.exit = ExitError
	}
	if interrupted {
		o.exit = ExitInterrupted
		if o.subtype == "success" {
			o.subtype = "error"
			o.errMsg = "interrupted"
		} else if o.errMsg == "" {
			o.errMsg = "interrupted"
		}
	}
	return o
}

func (r *runner) waitControlCalls() {
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(r.opts.ControlWait)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		// Cancel in-flight control calls and give them a short beat to finish so
		// no goroutine writes after emitOutcome returns.
		r.ctlCancel()
		select {
		case <-done:
		case <-time.After(500 * time.Millisecond):
		}
		r.writeStderr("hai-exec: timed out waiting for approval/question responses\n")
	}
}

func (r *runner) emitOutcome(o outcome) int {
	// Stop streaming first (event handler checks done under the same lock)
	// so no event line can appear after the final result line.
	r.stopStreaming()
	r.waitControlCalls()

	res := Result{
		Type:         "result",
		Subtype:      o.subtype,
		SessionID:    r.getSessionID(),
		Result:       o.result,
		Error:        o.errMsg,
		FinishReason: o.finishReason,
		Usage:        o.usage,
		DurationMS:   o.durationMS,
	}
	if res.Subtype == "" {
		res.Subtype = "success"
	}

	switch r.cfg.OutputFormat {
	case OutputStreamJSON, OutputJSON:
		b, err := json.Marshal(res)
		if err != nil {
			r.errorf("encode result: %v", err)
			return o.exit
		}
		r.writeStdout(append(b, '\n'))
	case OutputText:
		if res.Subtype == "success" {
			r.writeStdoutString(res.Result)
		} else {
			msg := res.Error
			if msg == "" {
				msg = "run failed"
			}
			r.errorf("%s", msg)
		}
	}
	return o.exit
}

func (r *runner) writeEventLine(sessionID string, ev events.Event) {
	line, err := marshalEventLine(sessionID, ev)
	if err != nil {
		r.debugf("encode event %s: %v", eventTypeOf(ev), err)
		return
	}
	r.writeStdout(append(line, '\n'))
}

func marshalEventLine(sessionID string, ev events.Event) ([]byte, error) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	delete(obj, "event_type")
	typeRaw, _ := json.Marshal(eventTypeOf(ev))
	sidRaw, _ := json.Marshal(sessionID)
	obj["type"] = typeRaw
	obj["session_id"] = sidRaw
	return json.Marshal(obj)
}

func eventTypeOf(ev events.Event) string {
	if ev == nil {
		return ""
	}
	if t := ev.Type(); t != "" {
		return string(t)
	}
	switch ev.(type) {
	case *events.AgentStart:
		return string(events.AgentStartType)
	case *events.AgentEnd:
		return string(events.AgentEndType)
	case *events.ContentChunk:
		return string(events.ContentChunkType)
	case *events.ReasoningChunk:
		return string(events.ReasoningChunkType)
	case *events.ToolStart:
		return string(events.ToolRunStartType)
	case *events.ToolResponse:
		return string(events.ToolRunEndType)
	case *events.ToolApprovalRequested:
		return string(events.ToolApprovalType)
	case *events.ToolApprovalResolved:
		return string(events.ToolApprovalResolvedType)
	case *events.AskUserQuestion:
		return string(events.AskUserQuestionType)
	case *events.SessionRunError:
		return string(events.SessionRunErrorType)
	case *events.SessionPersistError:
		return string(events.SessionPersistErrorType)
	case *events.SessionBudgetExceeded:
		return string(events.SessionBudgetExceededType)
	case *events.SessionClosed:
		return string(events.SessionClosedType)
	case *events.CommandResult:
		return string(events.CommandResultType)
	case *events.CompressStart:
		return string(events.CompressStartType)
	case *events.CompressEnd:
		return string(events.CompressEndType)
	case *events.ToolOutput:
		return string(events.ToolOutputType)
	case *events.TaskPromoted:
		return string(events.TaskPromotedType)
	case *events.TaskStarted:
		return string(events.TaskStartedType)
	case *events.TaskEnd:
		return string(events.TaskEndType)
	case *events.TaskResultDelivered:
		return string(events.TaskResultDeliveredType)
	case *events.UserInputsConsumed:
		return string(events.UserInputsConsumedType)
	case *events.RunSilentEnd:
		return string(events.RunSilentEndType)
	case *events.AgentUserMessage:
		return string(events.AgentUserMessageType)
	}
	return ""
}

// ─── output helpers ───────────────────────────────────────────────────────────

func (r *runner) writeStdout(b []byte) {
	r.outMu.Lock()
	_, err := r.stdout.Write(b)
	r.outMu.Unlock()
	if err != nil {
		r.writeStderr(fmt.Sprintf("hai-exec: write stdout failed: %v\n", err))
	}
}

func (r *runner) writeStdoutString(s string) {
	r.outMu.Lock()
	_, err := io.WriteString(r.stdout, s)
	r.outMu.Unlock()
	if err != nil {
		r.writeStderr(fmt.Sprintf("hai-exec: write stdout failed: %v\n", err))
	}
}

func (r *runner) writeStderr(s string) {
	r.errMu.Lock()
	_, _ = io.WriteString(r.stderr, s)
	r.errMu.Unlock()
}

func (r *runner) errorf(format string, args ...any) {
	r.writeStderr(fmt.Sprintf("hai-exec: "+format+"\n", args...))
}

func (r *runner) debugf(format string, args ...any) {
	if !r.cfg.Debug {
		return
	}
	r.writeStderr(fmt.Sprintf("[hai-exec] "+format+"\n", args...))
}
