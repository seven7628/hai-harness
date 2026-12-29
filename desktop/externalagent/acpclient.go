// acpclient.go implements the client half of the Agent Client Protocol (v1):
// JSON-RPC 2.0 over stdio with a child process started by the host.
package externalagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	acpProtocolVersion = 1
	handshakeTimeout   = 30 * time.Second
	maxACPLineBytes    = 16 << 20
	cancelGrace        = time.Second
	stderrRingMax      = 20
	stderrLineMax      = 500
	// writeTimeout bounds a single JSON-RPC write: the child may stop reading
	// stdin (hung agent) and a full pipe would otherwise block every writer
	// (including Cancel/Close) forever. os.Pipe supports write deadlines on the
	// platforms we ship (macOS / Linux); on platforms where it does not the
	// process kill in Close still unblocks a stuck write.
	writeTimeout = 15 * time.Second
	// cancelWriteTimeout bounds the best-effort `session/cancel` notify used by
	// Close so shutdown still fits inside its 2s grace window.
	cancelWriteTimeout = 500 * time.Millisecond
	// stderrCollectMax bounds one stderr line kept in memory / logs while the
	// stream itself is always drained to EOF (otherwise a chatty child deadlocks
	// on a full pipe).
	stderrCollectMax = 64 << 10
)

// Spec describes how to spawn and drive one external ACP agent.
type Spec struct {
	ID          string
	Name        string
	Command     string
	Args        []string
	Env         map[string]string
	Workspace   string
	AutoApprove bool
	// SessionID resumes an existing ACP session (session/resume, falling back to
	// session/load for agents that only implement the older method) instead of
	// creating a new one with session/new. Empty = create a new session.
	SessionID string
}

// UsageCost is the ACP cost payload (ISO 4217 currency or "credits").
type UsageCost struct {
	Amount   float64 `json:"amount"`
	Currency string  `json:"currency"`
}

// Usage is the parsed `usage_update` context/cost snapshot.
type Usage struct {
	Used int64      `json:"used,omitempty"`
	Size int64      `json:"size,omitempty"`
	Cost *UsageCost `json:"cost,omitempty"`
}

// Update is one normalized session update surfaced to the host.
//
// Kind values: "text", "reasoning", "tool_start", "tool_end", "usage", "plan".
type Update struct {
	Kind      string
	Text      string
	ToolID    string
	ToolName  string
	ToolTitle string
	ToolKind  string
	RawInput  string
	Status    string
	Content   string
	IsError   bool
	Usage     *Usage
}

// PermissionOption mirrors the ACP PermissionOption.
type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

// PermissionRequest describes an agent→client `session/request_permission`.
type PermissionRequest struct {
	CallID   string
	Title    string
	Kind     string
	RawInput string
	Options  []PermissionOption
}

// PermissionDecision is the host's answer to a PermissionRequest. OptionID may
// be set explicitly; otherwise Allow/Always select an advertised option by its
// kind (allow_once / allow_always / reject_once / reject_always).
type PermissionDecision struct {
	OptionID string
	Allow    bool
	Always   bool
}

// ElicitationRequest is an agent→client `elicitation/create` request.
//
// Mode is "form" (Schema carries the requested JSON Schema), "url" (URL set) or
// a future extension. Handlers.OnElicitation is only invoked for form mode with
// a non-empty schema; everything else is declined by the client.
type ElicitationRequest struct {
	Message    string
	Mode       string
	Schema     json.RawMessage // requestedSchema (form mode)
	URL        string          // mode == "url"
	SessionID  string
	ToolCallID string
}

// ElicitationResponse is the host's answer to an ElicitationRequest.
// Action is "accept" (Content holds the values matching the schema),
// "decline" or "cancel". Anything else is normalized to "decline".
type ElicitationResponse struct {
	Action  string
	Content map[string]any
}

// Handlers are the callbacks invoked on session events.
type Handlers struct {
	OnUpdate      func(Update)
	OnPermission  func(ctx context.Context, req PermissionRequest) (PermissionDecision, error)
	OnElicitation func(ctx context.Context, req ElicitationRequest) (ElicitationResponse, error)
	OnLog         func(line string)
}

// PromptResult is the normalized `session/prompt` response.
type PromptResult struct {
	StopReason string
}

// Session is one running ACP agent session (one child process).
type Session interface {
	// SessionID is the ACP session id (session/new result, or the id passed in
	// Spec.SessionID when resuming). It is stable for the life of the session
	// and is what a later Start(Spec{SessionID: ...}) resumes.
	SessionID() string
	Prompt(ctx context.Context, text string) (PromptResult, error)
	Cancel(ctx context.Context) error
	Close(ctx context.Context) error
	Wait() error
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return "json-rpc error"
	}
	if e.Message == "" {
		return fmt.Sprintf("json-rpc error %d", e.Code)
	}
	return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

// Start spawns the agent process, performs the ACP handshake (initialize +
// session/new) and returns a ready Session. ctx bounds the handshake (30s max).
func Start(ctx context.Context, spec Spec, h Handlers) (Session, error) {
	if strings.TrimSpace(spec.Command) == "" {
		return nil, errors.New("external agent command is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.Command(ResolveCommand(spec.Command), spec.Args...)
	if spec.Workspace != "" {
		cwd := spec.Workspace
		if abs, err := filepath.Abs(cwd); err == nil {
			cwd = abs
		}
		cmd.Dir = cwd
	}
	cmd.Env = buildEnv(spec.Env)
	setProcGroup(cmd)

	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}
	cmd.Stdin = inR
	cmd.Stdout = outW
	cmd.Stderr = errW
	if err := cmd.Start(); err != nil {
		inR.Close()
		inW.Close()
		outR.Close()
		outW.Close()
		errR.Close()
		errW.Close()
		return nil, fmt.Errorf("spawn %s: %w", spec.Command, err)
	}
	// Parent-side closes the child ends; our pipes stay open until the child
	// exits (cmd.Wait does not touch them, so no response is lost on exit).
	inR.Close()
	outW.Close()
	errW.Close()

	s := &acpSession{
		spec:       spec,
		h:          h,
		cmd:        cmd,
		stdin:      inW,
		pending:    map[int64]chan rpcResponse{},
		stdoutDone: make(chan struct{}),
		stderrDone: make(chan struct{}),
		done:       make(chan struct{}),
	}
	go s.readStdout(outR)
	go s.readStderr(errR)
	go s.waitProcess()

	hsCtx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := s.handshake(hsCtx); err != nil {
		// stderr is where adapters print auth / version / crash details; surface
		// the bounded ring on the handshake failure too (exit errors already do).
		if sn := s.stderrSnippet(); sn != "" && !strings.Contains(err.Error(), "stderr:") {
			err = fmt.Errorf("%w%s", err, sn)
		}
		s.forceKill()
		return nil, err
	}
	return s, nil
}

// buildEnv returns a scrubbed copy of the host environment plus spec.Env.
//
// Secret-looking keys (names ending in _API_KEY, _API_TOKEN, _SECRET or _TOKEN,
// case-insensitive, plus their bare forms) are removed so our own provider
// credentials never leak into a third-party agent. HOME/PATH/TMPDIR/USER/LANG/
// SHELL remain so the agent can read its own login state. spec.Env is applied
// after scrubbing: keys the user configured explicitly are always passed.
func buildEnv(extra map[string]string) []string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if isSecretEnvKey(k) {
			continue
		}
		env[k] = v
	}
	for k, v := range extra {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		env[k] = v
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func isSecretEnvKey(name string) bool {
	up := strings.ToUpper(name)
	switch up {
	case "API_KEY", "API_TOKEN", "SECRET", "TOKEN":
		return true
	}
	for _, suffix := range []string{"_API_KEY", "_API_TOKEN", "_SECRET", "_TOKEN"} {
		if strings.HasSuffix(up, suffix) {
			return true
		}
	}
	return false
}

type acpSession struct {
	spec Spec
	h    Handlers
	cmd  *exec.Cmd

	stdin *os.File

	writeMu     sync.Mutex
	writeClosed atomic.Bool

	nextID atomic.Int64

	mu        sync.Mutex
	pending   map[int64]chan rpcResponse
	sessionID string
	// suppressUpdates drops session/update notifications while a session/load
	// replay is in flight (history must not be re-emitted as new content).
	suppressUpdates bool
	promptCtx       context.Context
	badLines        int
	stderrRing      []string

	exitMu  sync.Mutex
	exitErr error
	exited  bool

	stdoutDone chan struct{}
	stderrDone chan struct{}
	done       chan struct{}

	closeMu   sync.Mutex
	closed    bool
	closeDone chan struct{}
}

func (s *acpSession) handshake(ctx context.Context) error {
	clientCaps := map[string]any{
		"fs": map[string]any{
			"readTextFile":  false,
			"writeTextFile": false,
		},
		"terminal": false,
	}
	// Only advertise form elicitation when the host can actually answer it;
	// advertising it with no handler would invite agents to block on a request
	// we always decline.
	if s.h.OnElicitation != nil {
		clientCaps["elicitation"] = map[string]any{"form": map[string]any{}}
	}
	initParams := map[string]any{
		"protocolVersion":    acpProtocolVersion,
		"clientCapabilities": clientCaps,
	}
	raw, err := s.call(ctx, "initialize", initParams)
	if err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	var initResp struct {
		ProtocolVersion *int `json:"protocolVersion"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &initResp); err != nil {
			return fmt.Errorf("initialize: bad response: %w", err)
		}
	}
	if initResp.ProtocolVersion == nil {
		return errors.New("initialize: missing protocolVersion in response")
	}
	if *initResp.ProtocolVersion != acpProtocolVersion {
		return fmt.Errorf("initialize: unsupported protocol version %d (want %d)", *initResp.ProtocolVersion, acpProtocolVersion)
	}

	cwd := s.spec.Workspace
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		} else {
			cwd = "."
		}
	}
	if resumeID := strings.TrimSpace(s.spec.SessionID); resumeID != "" {
		if err := s.resumeSession(ctx, resumeID, cwd); err != nil {
			return err
		}
		s.mu.Lock()
		s.sessionID = resumeID
		s.mu.Unlock()
		return nil
	}
	raw, err = s.call(ctx, "session/new", map[string]any{
		"cwd":        cwd,
		"mcpServers": []any{},
	})
	if err != nil {
		return fmt.Errorf("session/new: %w", err)
	}
	var newResp struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &newResp); err != nil {
		return fmt.Errorf("session/new: bad response: %w", err)
	}
	if strings.TrimSpace(newResp.SessionID) == "" {
		return errors.New("session/new: empty sessionId")
	}
	s.mu.Lock()
	s.sessionID = newResp.SessionID
	s.mu.Unlock()
	return nil
}

func (s *acpSession) sessionIDValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// SessionID implements Session: the ACP session id (resume token for a later Start).
func (s *acpSession) SessionID() string { return s.sessionIDValue() }

// resumeSession attaches to an existing ACP session. Prefers session/resume
// (current ACP; dsh implements it and returns without replaying history); falls
// back to session/load (older ACP: the agent replays the conversation through
// session/update) when resume is rejected. Updates are suppressed while
// session/load runs so replayed history never reaches the host as new content.
func (s *acpSession) resumeSession(ctx context.Context, sid, cwd string) error {
	params := map[string]any{"sessionId": sid, "cwd": cwd, "mcpServers": []any{}}
	_, resumeErr := s.call(ctx, "session/resume", params)
	if resumeErr == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("session/resume: %w", resumeErr)
	}
	s.mu.Lock()
	s.suppressUpdates = true
	s.mu.Unlock()
	_, loadErr := s.call(ctx, "session/load", params)
	s.mu.Lock()
	s.suppressUpdates = false
	s.mu.Unlock()
	if loadErr == nil {
		return nil
	}
	return fmt.Errorf("session/resume: %w (session/load fallback: %v)", resumeErr, loadErr)
}

func (s *acpSession) setPromptCtx(ctx context.Context) {
	s.mu.Lock()
	s.promptCtx = ctx
	s.mu.Unlock()
}

// promptActive reports whether a session/prompt is currently in flight.
func (s *acpSession) promptActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.promptCtx != nil
}

func (s *acpSession) permissionContext() context.Context {
	s.mu.Lock()
	ctx := s.promptCtx
	s.mu.Unlock()
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func (s *acpSession) registerPending(id int64) chan rpcResponse {
	ch := make(chan rpcResponse, 1)
	s.mu.Lock()
	s.pending[id] = ch
	s.mu.Unlock()
	return ch
}

func (s *acpSession) takePending(id int64) chan rpcResponse {
	s.mu.Lock()
	ch, ok := s.pending[id]
	if ok {
		delete(s.pending, id)
	}
	s.mu.Unlock()
	if !ok {
		return nil
	}
	return ch
}

func (s *acpSession) dropPending(id int64) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

func (s *acpSession) failPending(err error) {
	if err == nil {
		err = errors.New("acp agent unavailable")
	}
	s.mu.Lock()
	pending := s.pending
	s.pending = map[int64]chan rpcResponse{}
	s.mu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- rpcResponse{err: err}:
		default:
		}
	}
}

var errACPInputClosed = errors.New("acp agent input is closed")

func (s *acpSession) writeMessage(v any) error {
	return s.writeMessageTimeout(v, writeTimeout)
}

// writeMessageTimeout serializes one JSON-RPC line and writes it with a bounded
// deadline. The deadline is set under writeMu (SetWriteDeadline is not safe to
// race with another writer) and cleared afterwards so an idle session never
// inherits a stale deadline.
func (s *acpSession) writeMessageTimeout(v any, timeout time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.writeClosed.Load() || s.stdin == nil {
		return errACPInputClosed
	}
	if timeout > 0 {
		_ = s.stdin.SetWriteDeadline(time.Now().Add(timeout))
		defer func() { _ = s.stdin.SetWriteDeadline(time.Time{}) }()
	}
	if _, err := s.stdin.Write(b); err != nil {
		return fmt.Errorf("write acp message: %w", err)
	}
	return nil
}

func (s *acpSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.isExited() {
		return nil, s.exitFailure()
	}
	id := s.nextID.Add(1)
	ch := s.registerPending(id)
	if err := s.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}); err != nil {
		s.dropPending(id)
		return nil, err
	}
	select {
	case res := <-ch:
		if res.err != nil {
			return nil, res.err
		}
		return res.result, nil
	case <-ctx.Done():
		s.dropPending(id)
		return nil, ctx.Err()
	}
}

func (s *acpSession) notify(method string, params any) error {
	return s.notifyTimeout(method, params, writeTimeout)
}

func (s *acpSession) notifyTimeout(method string, params any, timeout time.Duration) error {
	return s.writeMessageTimeout(map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
		"params":  params,
	}, timeout)
}

func (s *acpSession) respondResult(id json.RawMessage, result any) error {
	return s.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(append([]byte(nil), id...)),
		"result":  result,
	})
}

func (s *acpSession) respondError(id json.RawMessage, code int, message string) error {
	return s.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(append([]byte(nil), id...)),
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}

func (s *acpSession) logf(format string, args ...any) {
	if s.h.OnLog == nil {
		return
	}
	func() {
		defer func() { _ = recover() }()
		s.h.OnLog(fmt.Sprintf(format, args...))
	}()
}

func (s *acpSession) readStdout(r *os.File) {
	defer close(s.stdoutDone)
	defer r.Close()
	readErr := readLinesBounded(r, maxACPLineBytes, func(raw string, truncated bool) {
		line := strings.TrimSpace(raw)
		if line == "" {
			return
		}
		if truncated {
			s.noteBadLine(line + "…(truncated)")
			return
		}
		var msg rpcMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			s.noteBadLine(line)
			return
		}
		s.handleMessage(msg)
	})
	if readErr != nil {
		s.logf("acp stdout read error: %v", readErr)
	}
}

func (s *acpSession) readStderr(r *os.File) {
	defer close(s.stderrDone)
	defer r.Close()
	readErr := readLinesBounded(r, stderrCollectMax, func(line string, truncated bool) {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			return
		}
		if truncated {
			line += "…(truncated)"
		}
		s.pushStderr(line)
		logLine := line
		if len(logLine) > 4096 {
			logLine = logLine[:4096] + "…"
		}
		s.logf("%s", logLine)
	})
	if readErr != nil {
		s.logf("acp stderr read error: %v", readErr)
	}
}

// readLinesBounded drains r line by line without ever stopping on an overlong
// line. bufio.Scanner (the previous implementation) stopped the whole reader
// with bufio.ErrTooLong, which stops draining the pipe: a child that writes one
// huge stderr/stdout line then blocks forever on a full pipe (deadlock).
//
// Lines longer than maxLine are surfaced truncated (one callback) and the rest
// is discarded up to the next newline; reading continues with the next line.
func readLinesBounded(r io.Reader, maxLine int, onLine func(line string, truncated bool)) error {
	if maxLine <= 0 {
		maxLine = 64 << 10
	}
	br := bufio.NewReaderSize(r, 64<<10)
	var buf []byte
	truncated := false
	for {
		chunk, err := br.ReadSlice('\n')
		if len(chunk) > 0 && !truncated {
			if len(buf)+len(chunk) > maxLine {
				remain := maxLine - len(buf)
				if remain > 0 {
					buf = append(buf, chunk[:remain]...)
				}
				truncated = true
			} else {
				buf = append(buf, chunk...)
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && len(chunk) == 0 && len(buf) == 0 && !truncated {
			if err == io.EOF {
				return nil
			}
			// Flush any partial line still buffered? buf empty → nothing to do.
			return err
		}
		// End of line (newline) or EOF with leftover bytes.
		line := strings.TrimRight(string(buf), "\r\n")
		onLine(line, truncated)
		buf = buf[:0]
		truncated = false
		if cap(buf) > maxLine {
			buf = nil // release a huge line's buffer
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

func (s *acpSession) noteBadLine(line string) {
	s.mu.Lock()
	s.badLines++
	n := s.badLines
	s.mu.Unlock()
	if n <= 5 || n%100 == 0 {
		if len(line) > 200 {
			line = line[:200]
		}
		s.logf("ignoring non-JSON stdout line (%d): %s", n, line)
	}
}

func (s *acpSession) pushStderr(line string) {
	if len(line) > stderrLineMax {
		line = line[:stderrLineMax]
	}
	s.mu.Lock()
	s.stderrRing = append(s.stderrRing, line)
	if len(s.stderrRing) > stderrRingMax {
		s.stderrRing = append([]string(nil), s.stderrRing[len(s.stderrRing)-stderrRingMax:]...)
	}
	s.mu.Unlock()
}

func (s *acpSession) stderrSnippet() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.stderrRing) == 0 {
		return ""
	}
	return " (stderr: " + strings.Join(s.stderrRing, " | ") + ")"
}

func (s *acpSession) waitProcess() {
	err := s.cmd.Wait()
	s.exitMu.Lock()
	s.exitErr = err
	s.exited = true
	s.exitMu.Unlock()
	// The child is gone: release stdin so a blocked writer fails fast and the
	// fd is not leaked when the caller never calls Close.
	s.closeInput()
	// Let the stdout reader drain whatever the agent wrote before exiting so
	// buffered responses are delivered before pending requests are failed.
	select {
	case <-s.stdoutDone:
	case <-time.After(time.Second):
	}
	select {
	case <-s.stderrDone:
	case <-time.After(250 * time.Millisecond):
	}
	s.failPending(s.exitFailure())
	close(s.done)
}

func (s *acpSession) isExited() bool {
	s.exitMu.Lock()
	defer s.exitMu.Unlock()
	return s.exited
}

func (s *acpSession) exitFailure() error {
	s.exitMu.Lock()
	err := s.exitErr
	exited := s.exited
	s.exitMu.Unlock()
	if !exited {
		return errors.New("acp agent is not running")
	}
	snippet := s.stderrSnippet()
	if err != nil {
		return fmt.Errorf("acp agent exited before completing the request: %v%s", err, snippet)
	}
	return fmt.Errorf("acp agent exited before completing the request%s", snippet)
}

func (s *acpSession) handleMessage(msg rpcMessage) {
	if msg.Method != "" {
		if hasRPCID(msg.ID) {
			rawID := append(json.RawMessage(nil), msg.ID...)
			go s.handleAgentRequest(rawID, msg.Method, msg.Params)
			return
		}
		s.handleNotification(msg.Method, msg.Params)
		return
	}
	s.deliverResponse(msg)
}

func (s *acpSession) deliverResponse(msg rpcMessage) {
	id, ok := parseRPCID(msg.ID)
	if !ok {
		s.logf("ignoring response with non-integer id %s", strings.TrimSpace(string(msg.ID)))
		return
	}
	ch := s.takePending(id)
	if ch == nil {
		s.logf("ignoring response for unknown request id %d", id)
		return
	}
	res := rpcResponse{}
	if msg.Error != nil {
		res.err = msg.Error
	} else {
		res.result = msg.Result
	}
	select {
	case ch <- res:
	default:
	}
}

func (s *acpSession) handleNotification(method string, params json.RawMessage) {
	switch method {
	case "session/update":
		s.handleSessionUpdate(params)
	default:
		s.logf("ignoring agent notification %s", method)
	}
}

func (s *acpSession) handleAgentRequest(id json.RawMessage, method string, params json.RawMessage) {
	responded := false
	defer func() {
		if r := recover(); r != nil {
			s.logf("panic handling agent request %s: %v", method, r)
			if !responded {
				// Never leave the agent waiting on a request that died mid-flight:
				// reply JSON-RPC internal error so its turn can converge.
				_ = s.respondError(id, -32603, "internal error")
			}
		}
	}()
	switch method {
	case "session/request_permission":
		s.handlePermission(id, params)
		responded = true
	case "elicitation/create":
		s.handleElicitation(id, params)
		responded = true
	default:
		s.logf("unsupported agent request %s: replying -32601", method)
		_ = s.respondError(id, -32601, "method not found: "+method)
		responded = true
	}
}

// safePermissionCall isolates host handler panics: a panicking callback must
// degrade to a deny, not crash the request goroutine without an answer.
func (s *acpSession) safePermissionCall(ctx context.Context, req PermissionRequest) (dec PermissionDecision, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("permission handler panic: %v", r)
		}
	}()
	return s.h.OnPermission(ctx, req)
}

// safeElicitationCall is the elicitation counterpart of safePermissionCall.
func (s *acpSession) safeElicitationCall(ctx context.Context, req ElicitationRequest) (resp ElicitationResponse, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("elicitation handler panic: %v", r)
		}
	}()
	return s.h.OnElicitation(ctx, req)
}

func (s *acpSession) handlePermission(id json.RawMessage, params json.RawMessage) {
	var p struct {
		ToolCall struct {
			ToolCallID string          `json:"toolCallId"`
			Title      string          `json:"title"`
			Kind       string          `json:"kind"`
			RawInput   json.RawMessage `json:"rawInput"`
		} `json:"toolCall"`
		Options []PermissionOption `json:"options"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		s.logf("request_permission: bad params: %v", err)
		_ = s.respondError(id, -32602, "invalid params")
		return
	}
	req := PermissionRequest{
		CallID:   p.ToolCall.ToolCallID,
		Title:    p.ToolCall.Title,
		Kind:     p.ToolCall.Kind,
		RawInput: rawJSONString(p.ToolCall.RawInput),
		Options:  p.Options,
	}
	var dec PermissionDecision
	switch {
	case s.spec.AutoApprove:
		dec = PermissionDecision{Allow: true}
	case s.h.OnPermission != nil:
		var err error
		dec, err = s.safePermissionCall(s.permissionContext(), req)
		if err != nil {
			s.logf("request_permission: host handler failed: %v", err)
			dec = PermissionDecision{Allow: false}
		}
	default:
		s.logf("request_permission: no handler configured; denying")
		dec = PermissionDecision{Allow: false}
	}
	_ = s.respondResult(id, map[string]any{"outcome": permissionOutcome(p.Options, dec)})
}

// handleElicitation answers an agent→client `elicitation/create`. Form
// elicitations are handed to the host callback (bridge → AskUserQuestion);
// every unsupported/failed/timeout path replies `decline` so the agent's turn
// never hangs on a client that cannot provide the input.
func (s *acpSession) handleElicitation(id json.RawMessage, params json.RawMessage) {
	decline := func(reason string) {
		if reason != "" {
			s.logf("elicitation/create declined: %s", reason)
		}
		_ = s.respondResult(id, map[string]any{"action": "decline"})
	}
	var p struct {
		Message         string          `json:"message"`
		Mode            string          `json:"mode"`
		RequestedSchema json.RawMessage `json:"requestedSchema"`
		URL             string          `json:"url"`
		SessionID       string          `json:"sessionId"`
		ToolCallID      string          `json:"toolCallId"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		decline("bad params: " + err.Error())
		return
	}
	mode := strings.ToLower(strings.TrimSpace(p.Mode))
	if mode == "" && len(bytes.TrimSpace(p.RequestedSchema)) > 0 {
		mode = "form" // tolerate agents that omit the mode discriminator
	}
	if mode != "form" {
		decline("unsupported mode " + mode)
		return
	}
	if len(bytes.TrimSpace(p.RequestedSchema)) == 0 {
		decline("form mode without requestedSchema")
		return
	}
	if s.h.OnElicitation == nil {
		decline("client elicitation is not enabled")
		return
	}
	req := ElicitationRequest{
		Message:    p.Message,
		Mode:       mode,
		Schema:     p.RequestedSchema,
		URL:        p.URL,
		SessionID:  p.SessionID,
		ToolCallID: p.ToolCallID,
	}
	resp, err := s.safeElicitationCall(s.permissionContext(), req)
	if err != nil {
		decline("host handler failed: " + err.Error())
		return
	}
	switch resp.Action {
	case "accept":
		content := resp.Content
		if content == nil {
			content = map[string]any{}
		}
		_ = s.respondResult(id, map[string]any{"action": "accept", "content": content})
	case "cancel":
		_ = s.respondResult(id, map[string]any{"action": "cancel"})
	default:
		_ = s.respondResult(id, map[string]any{"action": "decline"})
	}
}

func permissionOutcome(options []PermissionOption, dec PermissionDecision) map[string]any {
	if id := matchOptionID(options, dec.OptionID); id != "" {
		return map[string]any{"outcome": "selected", "optionId": id}
	}
	var kinds []string
	switch {
	case dec.Allow && dec.Always:
		kinds = []string{"allow_always", "allow_once"}
	case dec.Allow:
		kinds = []string{"allow_once", "allow_always"}
	case dec.Always:
		kinds = []string{"reject_always", "reject_once"}
	default:
		kinds = []string{"reject_once", "reject_always"}
	}
	if id := findOptionByKind(options, kinds...); id != "" {
		return map[string]any{"outcome": "selected", "optionId": id}
	}
	want := "reject"
	if dec.Allow {
		want = "allow"
	}
	for _, o := range options {
		if strings.Contains(strings.ToLower(o.Kind), want) || strings.Contains(strings.ToLower(o.OptionID), want) {
			return map[string]any{"outcome": "selected", "optionId": o.OptionID}
		}
	}
	return map[string]any{"outcome": "cancelled"}
}

func matchOptionID(options []PermissionOption, id string) string {
	if id == "" {
		return ""
	}
	for _, o := range options {
		if o.OptionID == id {
			return o.OptionID
		}
	}
	return ""
}

func findOptionByKind(options []PermissionOption, kinds ...string) string {
	for _, kind := range kinds {
		for _, o := range options {
			if strings.EqualFold(o.Kind, kind) && o.OptionID != "" {
				return o.OptionID
			}
		}
	}
	return ""
}

func (s *acpSession) handleSessionUpdate(params json.RawMessage) {
	var env struct {
		SessionID string          `json:"sessionId"`
		Update    json.RawMessage `json:"update"`
	}
	if err := json.Unmarshal(params, &env); err != nil {
		s.logf("session/update: bad params: %v", err)
		return
	}
	if sid := s.sessionIDValue(); sid != "" && env.SessionID != "" && env.SessionID != sid {
		s.logf("session/update for unknown session %q ignored", env.SessionID)
		return
	}
	if len(bytes.TrimSpace(env.Update)) == 0 {
		return
	}
	var meta struct {
		SessionUpdate string `json:"sessionUpdate"`
	}
	if err := json.Unmarshal(env.Update, &meta); err != nil {
		s.logf("session/update: bad update: %v", err)
		return
	}
	switch meta.SessionUpdate {
	case "agent_message_chunk":
		var u struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(env.Update, &u) == nil {
			if text := contentBlockText(u.Content); text != "" {
				s.emitUpdate(Update{Kind: "text", Text: text})
			}
		}
	case "agent_thought_chunk":
		var u struct {
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(env.Update, &u) == nil {
			if text := contentBlockText(u.Content); text != "" {
				s.emitUpdate(Update{Kind: "reasoning", Text: text})
			}
		}
	case "tool_call":
		var tc struct {
			ToolCallID string            `json:"toolCallId"`
			Title      string            `json:"title"`
			Name       string            `json:"name"`
			Kind       string            `json:"kind"`
			Status     string            `json:"status"`
			RawInput   json.RawMessage   `json:"rawInput"`
			Content    []json.RawMessage `json:"content"`
		}
		if json.Unmarshal(env.Update, &tc) != nil {
			return
		}
		s.emitUpdate(Update{
			Kind:      "tool_start",
			ToolID:    tc.ToolCallID,
			ToolName:  tc.Name,
			ToolTitle: tc.Title,
			ToolKind:  tc.Kind,
			RawInput:  rawJSONString(tc.RawInput),
			Status:    tc.Status,
			Content:   extractToolContent(tc.Content),
		})
	case "tool_call_update":
		var tc struct {
			ToolCallID string            `json:"toolCallId"`
			Title      string            `json:"title"`
			Name       string            `json:"name"`
			Kind       string            `json:"kind"`
			Status     string            `json:"status"`
			RawInput   json.RawMessage   `json:"rawInput"`
			Content    []json.RawMessage `json:"content"`
		}
		if json.Unmarshal(env.Update, &tc) != nil {
			return
		}
		// ToolCallUpdate fields are all optional (only changed fields are sent):
		// an update without a status is progress, not completion. Normalize the
		// empty status to "in_progress" so the host never closes a tool row early.
		status := strings.ToLower(strings.TrimSpace(tc.Status))
		if status == "" {
			status = "in_progress"
		}
		s.emitUpdate(Update{
			Kind:      "tool_end",
			ToolID:    tc.ToolCallID,
			ToolName:  tc.Name,
			ToolTitle: tc.Title,
			ToolKind:  tc.Kind,
			RawInput:  rawJSONString(tc.RawInput),
			Status:    status,
			Content:   extractToolContent(tc.Content),
			IsError:   status == "failed",
		})
	case "usage_update":
		var u struct {
			Used float64    `json:"used"`
			Size float64    `json:"size"`
			Cost *UsageCost `json:"cost"`
		}
		if json.Unmarshal(env.Update, &u) != nil {
			return
		}
		s.emitUpdate(Update{
			Kind:  "usage",
			Usage: &Usage{Used: int64(u.Used), Size: int64(u.Size), Cost: u.Cost},
		})
	case "plan":
		var p struct {
			Entries []struct {
				Content  string `json:"content"`
				Status   string `json:"status"`
				Priority string `json:"priority"`
			} `json:"entries"`
		}
		if json.Unmarshal(env.Update, &p) != nil {
			return
		}
		lines := make([]string, 0, len(p.Entries))
		for _, e := range p.Entries {
			c := strings.TrimSpace(e.Content)
			if c == "" {
				continue
			}
			if e.Status != "" {
				lines = append(lines, "["+e.Status+"] "+c)
			} else {
				lines = append(lines, c)
			}
		}
		if len(lines) > 0 {
			s.emitUpdate(Update{Kind: "plan", Text: strings.Join(lines, "\n")})
		}
	default:
		// Other session update variants are ignored safely.
	}
}

func (s *acpSession) emitUpdate(u Update) {
	if s.h.OnUpdate == nil {
		return
	}
	s.mu.Lock()
	suppressed := s.suppressUpdates
	s.mu.Unlock()
	if suppressed {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			s.logf("OnUpdate panic: %v", r)
		}
	}()
	s.h.OnUpdate(u)
}

func contentBlockText(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return ""
	}
	var cb struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &cb); err == nil {
		return cb.Text
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return ""
}

func extractToolContent(items []json.RawMessage) string {
	var parts []string
	for _, raw := range items {
		var item struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
			Path    string          `json:"path"`
			OldText *string         `json:"oldText"`
			NewText *string         `json:"newText"`
		}
		if json.Unmarshal(raw, &item) != nil {
			continue
		}
		switch item.Type {
		case "content":
			if t := contentBlockText(item.Content); t != "" {
				parts = append(parts, t)
			}
		case "diff":
			var d strings.Builder
			if item.Path != "" {
				d.WriteString("diff " + item.Path)
			}
			if item.OldText != nil && *item.OldText != "" {
				if d.Len() > 0 {
					d.WriteString("\n")
				}
				d.WriteString("- " + *item.OldText)
			}
			if item.NewText != nil && *item.NewText != "" {
				if d.Len() > 0 {
					d.WriteString("\n")
				}
				d.WriteString("+ " + *item.NewText)
			}
			if d.Len() > 0 {
				parts = append(parts, d.String())
			}
		}
	}
	return strings.Join(parts, "\n")
}

func rawJSONString(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, trimmed); err != nil {
		return string(trimmed)
	}
	return buf.String()
}

func hasRPCID(raw json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(raw))
	return trimmed != "" && trimmed != "null"
}

func parseRPCID(raw json.RawMessage) (int64, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return 0, false
	}
	if strings.HasPrefix(trimmed, `"`) {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			trimmed = strings.TrimSpace(s)
		}
	}
	n, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func normalizeStopReason(s string) string {
	switch s {
	case "end_turn", "max_tokens", "max_turn_requests", "refusal", "cancelled":
		return s
	case "":
		return "end_turn"
	default:
		return s
	}
}

func parsePromptResult(raw json.RawMessage) (PromptResult, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return PromptResult{StopReason: "end_turn"}, nil
	}
	var r struct {
		StopReason string `json:"stopReason"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return PromptResult{}, fmt.Errorf("bad session/prompt response: %w", err)
	}
	return PromptResult{StopReason: normalizeStopReason(r.StopReason)}, nil
}

// Prompt sends one `session/prompt` request and blocks until the agent
// responds. If ctx is cancelled it sends session/cancel and gives the agent a
// short grace window to reply with stopReason "cancelled".
func (s *acpSession) Prompt(ctx context.Context, text string) (PromptResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sid := s.sessionIDValue()
	if sid == "" {
		return PromptResult{}, errors.New("acp session is not initialized")
	}
	if err := ctx.Err(); err != nil {
		return PromptResult{StopReason: "cancelled"}, err
	}
	// Derive a prompt-scoped context for agent→client callbacks: when Prompt
	// returns, any still-running permission/elicitation handler must be
	// cancelled instead of sitting in the bridge approval/question queue until
	// its 30-minute timeout.
	promptCtx, cancelPrompt := context.WithCancel(ctx)
	s.setPromptCtx(promptCtx)
	defer func() {
		s.setPromptCtx(nil)
		cancelPrompt()
	}()

	id := s.nextID.Add(1)
	ch := s.registerPending(id)
	if err := s.writeMessage(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": text}},
		},
	}); err != nil {
		s.dropPending(id)
		return PromptResult{}, err
	}
	select {
	case res := <-ch:
		if res.err != nil {
			return PromptResult{}, res.err
		}
		return parsePromptResult(res.result)
	case <-ctx.Done():
		timer := time.NewTimer(cancelGrace)
		defer timer.Stop()
		// Fire-and-forget: a blocked stdin pipe must not delay returning the
		// cancellation past the grace window (writeMessage is deadline-bounded
		// and Close unblocks it via stdin.Close).
		go func() { _ = s.Cancel(context.Background()) }()
		select {
		case res := <-ch:
			if res.err == nil {
				if pr, err := parsePromptResult(res.result); err == nil {
					return pr, nil
				}
			}
			return PromptResult{StopReason: "cancelled"}, ctx.Err()
		case <-timer.C:
			s.dropPending(id)
			return PromptResult{StopReason: "cancelled"}, ctx.Err()
		}
	}
}

// Cancel sends the `session/cancel` notification for this session.
func (s *acpSession) Cancel(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.closeMu.Lock()
	closed := s.closed
	s.closeMu.Unlock()
	if closed || s.isExited() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	sid := s.sessionIDValue()
	if sid == "" {
		return errors.New("acp session is not initialized")
	}
	timeout := writeTimeout
	if dl, ok := ctx.Deadline(); ok {
		if remain := time.Until(dl); remain > 0 && remain < timeout {
			timeout = remain
		}
	}
	return s.notifyTimeout("session/cancel", map[string]any{"sessionId": sid}, timeout)
}

// Close shuts the session down: cancel if alive, close stdin, wait up to 2s,
// SIGTERM the process group, wait 1s, SIGKILL the process group and reap.
func (s *acpSession) Close(ctx context.Context) error {
	s.closeMu.Lock()
	if s.closed {
		done := s.closeDone
		s.closeMu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	s.closed = true
	done := make(chan struct{})
	s.closeDone = done
	s.closeMu.Unlock()
	defer close(done)

	if sid := s.sessionIDValue(); sid != "" && !s.isExited() && s.promptActive() {
		// Best-effort cancel (only when a turn is actually in flight: an idle
		// session gets no session/cancel — adapters like claude-agent-acp log
		// an internal error for cancelling nothing). Bounded so a full stdin
		// pipe cannot eat the SIGTERM/SIGKILL window below.
		_ = s.notifyTimeout("session/cancel", map[string]any{"sessionId": sid}, cancelWriteTimeout)
	}
	s.closeInput()
	if !waitForDone(s.done, 2*time.Second) {
		s.signalGroup(terminateProcGroup)
		if !waitForDone(s.done, time.Second) {
			s.signalGroup(killProcGroup)
			waitForDone(s.done, 2*time.Second)
		}
	}
	return nil
}

// closeInput closes the child's stdin so it observes EOF. It deliberately does
// NOT take writeMu: a writer blocked on a full pipe holds writeMu, and waiting
// for it here would deadlock Close (the exact reason Close must be able to run
// while writes are stuck). os.File.Close unblocks pending Write calls safely;
// writeClosed makes later writers fail fast.
func (s *acpSession) closeInput() {
	if s.writeClosed.Swap(true) {
		return
	}
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
}

func (s *acpSession) signalGroup(fn func(int)) {
	if s.cmd == nil || s.cmd.Process == nil {
		return
	}
	fn(s.cmd.Process.Pid)
}

func (s *acpSession) forceKill() {
	s.closeInput()
	s.signalGroup(killProcGroup)
	waitForDone(s.done, 2*time.Second)
}

func waitForDone(done <-chan struct{}, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

// Wait blocks until the agent process exits and returns its exit error
// (nil when it exited cleanly).
func (s *acpSession) Wait() error {
	<-s.done
	s.exitMu.Lock()
	defer s.exitMu.Unlock()
	return s.exitErr
}
