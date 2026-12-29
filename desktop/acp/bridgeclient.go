package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/seven7628/hai-harness/events"
)

// Bridge 是适配器与 hai-bridge（现有 stdio NDJSON 协议）之间的唯一依赖面。
// 用接口是为了测试可注入进程内 fake bridge；真实实现是 *BridgeClient。
type Bridge interface {
	// Call 发一条命令并等待同 id 的 command_response。
	// ok=false → err 非 nil（*BridgeError 携带 bridge code）；ok=true 但带 code
	// （如 interrupt_fallback）→ err==nil 且 code 非空，由调用方判定是否算失败。
	Call(ctx context.Context, typ string, payload map[string]any) (data json.RawMessage, code string, err error)
	// SetEventHandler 注册会话事件订阅者（bridge 读循环按 session_id 路由）。
	SetEventHandler(handler func(sessionID string, ev events.Event))
	// Close 关闭 bridge 进程（关 stdin → 等 3s → SIGTERM → SIGKILL 进程组）。
	Close() error
}

// BridgeError 携带稳定的 bridge 错误码（code 可为空：bridge 的很多错误只有文案）。
type BridgeError struct {
	Code    string
	Message string
}

func (e *BridgeError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code != "" {
		return e.Code + ": " + e.Message
	}
	return e.Message
}

const (
	bridgeEnvVar = "HAI_BRIDGE_BIN"
	// maxBridgeCommandBytes 对齐 bridge 的 stdin 单行上限（4 MiB）：超限行会被
	// bridge 拒绝且响应 id=0（无法关联），调用会白等 60s 超时——提前拒绝更诚实。
	maxBridgeCommandBytes = 4 << 20

	bridgeGracefulWait = 3 * time.Second
	bridgeTermWait     = 2 * time.Second
)

// BridgeConfig 描述真实 bridge 子进程的启动参数。
type BridgeConfig struct {
	Path   string
	Args   []string
	Env    []string // nil = os.Environ()
	Stderr io.Writer
	Logf   func(format string, args ...any)
}

// StartBridge 按解析顺序定位 hai-bridge 并启动它：
// explicit（--bridge）→ HAI_BRIDGE_BIN → 与 hai-acp 同目录 → PATH。
func StartBridge(explicitPath string) (*BridgeClient, error) {
	path, err := resolveBridgePath(explicitPath)
	if err != nil {
		return nil, err
	}
	return startBridgeClient(BridgeConfig{Path: path})
}

func resolveBridgePath(explicit string) (string, error) {
	return resolveBridgePathWith(explicit, os.Getenv, os.Executable, exec.LookPath)
}

func resolveBridgePathWith(
	explicit string,
	getenv func(string) string,
	executable func() (string, error),
	lookPath func(string) (string, error),
) (string, error) {
	if explicit != "" {
		if isExecutableFile(explicit) {
			return explicit, nil
		}
		return "", &BridgeError{Code: codeBridgeUnavailable, Message: fmt.Sprintf("--bridge path %q is not an executable file", explicit)}
	}
	if p := getenv(bridgeEnvVar); p != "" {
		if isExecutableFile(p) {
			return p, nil
		}
		return "", &BridgeError{Code: codeBridgeUnavailable, Message: fmt.Sprintf("%s=%q is not an executable file", bridgeEnvVar, p)}
	}
	if exe, err := executable(); err == nil && exe != "" {
		candidate := filepath.Join(filepath.Dir(exe), "hai-bridge")
		if isExecutableFile(candidate) {
			return candidate, nil
		}
	}
	if p, err := lookPath("hai-bridge"); err == nil && p != "" {
		return p, nil
	}
	return "", &BridgeError{
		Code:    codeBridgeUnavailable,
		Message: "could not locate hai-bridge: pass --bridge <path>, set HAI_BRIDGE_BIN, place hai-bridge next to hai-acp, or add it to PATH",
	}
}

func isExecutableFile(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return false
	}
	return fi.Mode()&0o111 != 0
}

type bridgeCallResult struct {
	data json.RawMessage
	code string
	err  error
}

// BridgeClient 是 Bridge 的真实实现：spawn hai-bridge、stdin 写命令、
// stdout 读事件/响应并按 id / session_id 分流。
type BridgeClient struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdoutR *os.File
	stderrR *os.File

	writeMu sync.Mutex

	nextID    atomic.Int64
	pendingMu sync.Mutex
	pending   map[int64]chan bridgeCallResult
	closed    bool

	handlerMu sync.RWMutex
	handler   func(sessionID string, ev events.Event)

	logf       func(format string, args ...any)
	readDone   chan struct{}
	procDone   chan struct{}
	stderrDone chan struct{}

	closeOnce sync.Once
	closeErr  error

	// 观测计数（未知事件/坏行不炸流，但必须可诊断）
	badLines           atomic.Int64
	unknownEventTypes  atomic.Int64
	ignoredNoSession   atomic.Int64
	unexpectedResponse atomic.Int64
}

func startBridgeClient(cfg BridgeConfig) (*BridgeClient, error) {
	if cfg.Path == "" {
		return nil, &BridgeError{Code: codeBridgeUnavailable, Message: "empty bridge path"}
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cmd := exec.Command(cfg.Path, cfg.Args...)
	if cfg.Env != nil {
		cmd.Env = cfg.Env
	}
	// 进程组：Close 时按 -pid 杀整组，防止 bridge 的子进程（bash 工具等）成孤儿。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// 手写 os.Pipe 而不是 StdoutPipe/StderrPipe：os/exec 要求「所有管道读完才可
	// Wait」（Wait 会关闭 StdoutPipe 持有的 fd），与并发 readLoop + waitLoop 组合
	// 可能在 bridge 退出瞬间丢掉最后几行响应/事件。自己持 fd：Wait 只负责收尸，
	// 读循环自然读到 EOF 后再 markClosed。
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, &BridgeError{Code: codeBridgeUnavailable, Message: "bridge stdin pipe: " + err.Error()}
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, &BridgeError{Code: codeBridgeUnavailable, Message: "bridge stdout pipe: " + err.Error()}
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdinR.Close()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		_ = stdoutW.Close()
		return nil, &BridgeError{Code: codeBridgeUnavailable, Message: "bridge stderr pipe: " + err.Error()}
	}
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	if err := cmd.Start(); err != nil {
		for _, f := range []*os.File{stdinR, stdinW, stdoutR, stdoutW, stderrR, stderrW} {
			_ = f.Close()
		}
		return nil, &BridgeError{Code: codeBridgeUnavailable, Message: fmt.Sprintf("failed to start bridge %q: %v", cfg.Path, err)}
	}
	// 子进程已拿到自己的 fd 副本，父进程关掉子端，只保留读写端。
	_ = stdinR.Close()
	_ = stdoutW.Close()
	_ = stderrW.Close()
	c := &BridgeClient{
		cmd:        cmd,
		stdin:      stdinW,
		stdoutR:    stdoutR,
		stderrR:    stderrR,
		pending:    make(map[int64]chan bridgeCallResult),
		logf:       logf,
		readDone:   make(chan struct{}),
		procDone:   make(chan struct{}),
		stderrDone: make(chan struct{}),
	}
	stderrDst := cfg.Stderr
	if stderrDst == nil {
		stderrDst = os.Stderr
	}
	go c.forwardStderr(stderrR, stderrDst)
	go c.readLoop(stdoutR)
	go c.waitLoop()
	return c, nil
}

// forwardStderr 把 bridge stderr 按行转发到适配器 stderr（带前缀，绝不进 stdout）。
func (c *BridgeClient) forwardStderr(r io.Reader, dst io.Writer) {
	defer close(c.stderrDone)
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := readBoundedLine(br, 1<<20)
		if err == errLineTooLong {
			_, _ = fmt.Fprintf(dst, "[hai-bridge] <stderr line too long, dropped>\n")
			continue
		}
		if err != nil {
			return
		}
		if len(line) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(dst, "[hai-bridge] %s\n", line)
	}
}

func (c *BridgeClient) readLoop(stdout io.Reader) {
	defer close(c.readDone)
	defer c.markClosed(&BridgeError{Code: codeBridgeUnavailable, Message: "bridge process exited"})
	br := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, err := readBoundedLine(br, maxLineBytes)
		if err == errLineTooLong {
			c.badLines.Add(1)
			c.logf("bridge stdout line exceeds %d bytes; dropped", maxLineBytes)
			continue
		}
		if err != nil {
			if err != io.EOF {
				c.logf("bridge stdout read error: %v", err)
			}
			return
		}
		if len(strings.TrimSpace(string(line))) == 0 {
			continue
		}
		c.handleLineSafe(line)
	}
}

// handleLineSafe 给事件处理加 recover：单个事件的处理缺陷不能杀死 bridge 读循环
// （否则所有会话的事件/响应全部停摆）。
func (c *BridgeClient) handleLineSafe(line []byte) {
	defer func() {
		if r := recover(); r != nil {
			c.badLines.Add(1)
			c.logf("bridge line handler panicked: %v", r)
		}
	}()
	c.handleLine(line)
}

func (c *BridgeClient) waitLoop() {
	err := c.cmd.Wait()
	close(c.procDone)
	if err != nil {
		c.logf("bridge exited: %v", err)
	}
	// 等 stdout 读循环把退出前写入的最后几行消费完（有界；防后代进程继承管道
	// 写端导致 EOF 永不到来）。readLoop 的 defer 会 markClosed。
	if !waitChan(c.readDone, 2*time.Second) {
		if c.stdoutR != nil {
			_ = c.stdoutR.Close()
		}
		waitChan(c.readDone, time.Second)
	}
	c.markClosed(&BridgeError{Code: codeBridgeUnavailable, Message: "bridge process exited"})
}

// markClosed 把客户端置为关闭态：所有在途 Call 立即收到错误。
func (c *BridgeClient) markClosed(err *BridgeError) {
	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = nil
	c.pendingMu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- bridgeCallResult{err: err}:
		default:
		}
	}
}

func (c *BridgeClient) SetEventHandler(handler func(sessionID string, ev events.Event)) {
	c.handlerMu.Lock()
	c.handler = handler
	c.handlerMu.Unlock()
}

// handleLine 处理 bridge stdout 的一行：command_response 按 id 关联在途调用，
// 其余事件按 event_type 解析并按 session_id 交给订阅者。
func (c *BridgeClient) handleLine(line []byte) {
	var head struct {
		EventType string          `json:"event_type"`
		SessionID string          `json:"session_id"`
		ID        json.RawMessage `json:"id"`
		Ok        *bool           `json:"ok"`
		Error     string          `json:"error"`
		Code      string          `json:"code"`
		Data      json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		c.badLines.Add(1)
		c.logf("bridge stdout non-JSON line dropped: %v", err)
		return
	}
	if head.EventType == "" {
		c.badLines.Add(1)
		c.logf("bridge stdout line without event_type dropped")
		return
	}
	if head.EventType == "command_response" {
		id, ok := parseBridgeResponseID(head.ID)
		if !ok {
			c.badLines.Add(1)
			c.logf("bridge command_response with invalid id dropped")
			return
		}
		c.pendingMu.Lock()
		ch := c.pending[id]
		if ch != nil {
			delete(c.pending, id)
		}
		c.pendingMu.Unlock()
		if ch == nil {
			c.unexpectedResponse.Add(1)
			c.logf("bridge command_response id=%d has no pending call (ok=%v code=%q error=%q)", id, head.Ok != nil && *head.Ok, head.Code, head.Error)
			return
		}
		res := bridgeCallResult{data: head.Data, code: head.Code}
		if head.Ok == nil || !*head.Ok {
			msg := head.Error
			if msg == "" {
				msg = "bridge command failed"
			}
			res.err = &BridgeError{Code: head.Code, Message: msg}
		}
		ch <- res
		return
	}
	// 事件行：无 session_id 的 app 级事件（bridge_ready / workspace_picked 等）忽略。
	if head.SessionID == "" {
		c.ignoredNoSession.Add(1)
		return
	}
	ev, ok := parseBridgeEvent(head.EventType, line)
	if !ok {
		if isKnownIgnoredBridgeEvent(head.EventType) {
			return
		}
		c.unknownEventTypes.Add(1)
		c.logf("unknown bridge event_type %q (session %s) ignored", head.EventType, head.SessionID)
		return
	}
	c.handlerMu.RLock()
	h := c.handler
	c.handlerMu.RUnlock()
	if h != nil {
		h(head.SessionID, ev)
	}
}

func parseBridgeResponseID(raw json.RawMessage) (int64, bool) {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return 0, false
	}
	var i int64
	if err := json.Unmarshal(raw, &i); err == nil {
		return i, true
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil && f == math.Trunc(f) {
		return int64(f), true
	}
	return 0, false
}

// Call 发送一条 bridge 命令并等待响应。
func (c *BridgeClient) Call(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// 默认单次调用超时（60s）；调用方显式带 deadline 时以调用方为准。
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultCallTimeout)
		defer cancel()
	}
	id := c.nextID.Add(1)
	if payload == nil {
		payload = map[string]any{}
	}
	req := struct {
		ID      int64          `json:"id"`
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}{ID: id, Type: typ, Payload: payload}
	line, err := json.Marshal(req)
	if err != nil {
		return nil, "", &BridgeError{Code: codeBridgeUnavailable, Message: "encode bridge command: " + err.Error()}
	}
	if len(line) > maxBridgeCommandBytes {
		return nil, "", &BridgeError{
			Code: "command_too_large",
			Message: fmt.Sprintf("bridge command %q is %d bytes; the bridge stdin limit is %d bytes",
				typ, len(line), maxBridgeCommandBytes),
		}
	}
	ch := make(chan bridgeCallResult, 1)
	c.pendingMu.Lock()
	if c.closed {
		c.pendingMu.Unlock()
		return nil, "", &BridgeError{Code: codeBridgeUnavailable, Message: "bridge process is not running"}
	}
	if c.pending == nil {
		c.pending = make(map[int64]chan bridgeCallResult)
	}
	c.pending[id] = ch
	c.pendingMu.Unlock()

	line = append(line, '\n')
	c.writeMu.Lock()
	_, werr := c.stdin.Write(line)
	c.writeMu.Unlock()
	if werr != nil {
		c.removePending(id)
		return nil, "", &BridgeError{Code: codeBridgeUnavailable, Message: "write to bridge stdin failed: " + werr.Error()}
	}
	select {
	case res := <-ch:
		return res.data, res.code, res.err
	case <-ctx.Done():
		c.removePending(id)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, "", &BridgeError{
				Code:    codeBridgeTimeout,
				Message: fmt.Sprintf("bridge command %q timed out (%v)", typ, ctx.Err()),
			}
		}
		return nil, "", &BridgeError{Code: codeBridgeUnavailable, Message: fmt.Sprintf("bridge command %q cancelled (%v)", typ, ctx.Err())}
	}
}

func (c *BridgeClient) removePending(id int64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

// Close 优雅关闭 bridge：关 stdin → 等 3s → SIGTERM 进程组 → 等 2s → SIGKILL。
func (c *BridgeClient) Close() error {
	c.closeOnce.Do(func() {
		if c.stdin != nil {
			_ = c.stdin.Close()
		}
		if !waitChan(c.procDone, bridgeGracefulWait) {
			c.signalGroup(syscall.SIGTERM)
			if !waitChan(c.procDone, bridgeTermWait) {
				c.signalGroup(syscall.SIGKILL)
				waitChan(c.procDone, bridgeTermWait)
			}
		}
		// 收尾读端：正常应已 EOF；若仍有后代进程占着写端，关读端让读循环退出。
		if c.stdoutR != nil {
			if !waitChan(c.readDone, 500*time.Millisecond) {
				_ = c.stdoutR.Close()
				waitChan(c.readDone, 500*time.Millisecond)
			}
			_ = c.stdoutR.Close()
		}
		if c.stderrR != nil {
			if !waitChan(c.stderrDone, 300*time.Millisecond) {
				_ = c.stderrR.Close()
			}
			_ = c.stderrR.Close()
		}
		c.markClosed(&BridgeError{Code: codeBridgeUnavailable, Message: "bridge closed"})
	})
	return c.closeErr
}

func (c *BridgeClient) signalGroup(sig syscall.Signal) {
	if c.cmd == nil || c.cmd.Process == nil {
		return
	}
	if err := syscall.Kill(-c.cmd.Process.Pid, sig); err != nil {
		_ = c.cmd.Process.Signal(sig)
	}
}

func waitChan(ch <-chan struct{}, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	}
}
