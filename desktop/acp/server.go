package acp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/events"
)

const (
	// Version 是 hai-acp 的实现版本（initialize.agentInfo.version / --version）。
	Version = "0.1.0"
	// ProtocolVersion 是本适配器支持的 ACP 协议版本（v1）。
	ProtocolVersion = 1

	defaultCallTimeout  = 60 * time.Second
	defaultCancelGrace  = 3 * time.Second
	defaultHistoryLimit = 200
	defaultListPageSize = 50
)

// Option 配置 Server 的可调参数（测试与调试用）。
type Option func(*Server)

// WithCallTimeout 设置默认的 bridge 命令超时（new_session 等，默认 60s）。
func WithCallTimeout(d time.Duration) Option {
	return func(s *Server) {
		if d > 0 {
			s.callTimeout = d
		}
	}
}

// WithCancelGrace 设置 session/cancel 后等待 agent_end 的兜底窗口（默认 3s）。
func WithCancelGrace(d time.Duration) Option {
	return func(s *Server) {
		if d > 0 {
			s.cancelGrace = d
		}
	}
}

// WithHistoryLimit 设置 session/load 回放的最大 block 数（默认 200）。
func WithHistoryLimit(n int) Option {
	return func(s *Server) {
		if n > 0 {
			s.historyLimit = n
		}
	}
}

// WithListPageSize 设置 session/list 每页会话数（默认 50）。
func WithListPageSize(n int) Option {
	return func(s *Server) {
		if n > 0 {
			s.listPageSize = n
		}
	}
}

// WithLogger 设置适配器日志输出（只能写 stderr 类通道，绝不写 stdout）。
// 传 nil 关闭日志。
func WithLogger(fn func(format string, args ...any)) Option {
	return func(s *Server) {
		if fn == nil {
			s.logf = func(string, ...any) {}
		} else {
			s.logf = fn
		}
	}
}

func defaultLogf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "[hai-acp] "+format+"\n", args...)
}

type clientCapabilities struct {
	elicitationForm bool
	compaction      bool // clientCapabilities.session.compaction（schema：MUST 仅在客户端广告时发 compaction_update）
}

// supportsCompaction 报告客户端是否在 initialize 里广告了
// clientCapabilities.session.compaction（schema 要求 MUST 仅在此能力下发送 compaction_update）。
func (s *Server) supportsCompaction() bool {
	s.capsMu.RLock()
	defer s.capsMu.RUnlock()
	return s.clientCaps.compaction
}

// parseClientCapabilities 提取 initialize.clientCapabilities 里 adapter 会用到的位。
// elicitation.form 与 session.compaction 都是对象（{}）才算广告支持；缺失/null
// 都是不支持（schema 语义）。
func parseClientCapabilities(raw json.RawMessage) clientCapabilities {
	var probe struct {
		Elicitation *struct {
			Form json.RawMessage `json:"form"`
		} `json:"elicitation"`
		Session *struct {
			Compaction json.RawMessage `json:"compaction"`
		} `json:"session"`
	}
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		_ = json.Unmarshal(trimmed, &probe)
	}
	var caps clientCapabilities
	if probe.Elicitation != nil {
		f := bytes.TrimSpace(probe.Elicitation.Form)
		caps.elicitationForm = len(f) > 0 && !bytes.Equal(f, []byte("null"))
	}
	if probe.Session != nil {
		c := bytes.TrimSpace(probe.Session.Compaction)
		caps.compaction = len(c) > 0 && c[0] == '{'
	}
	return caps
}

type clientResponse struct {
	result    json.RawMessage
	err       *rpcError
	synthetic bool // 适配器内部收口（bridge 先解决 / 关闭），不是客户端答复
}

// handlerResult 是方法处理结果：普通响应 / 延迟响应（prompt）/ 响应后动作。
type handlerResult struct {
	result   any
	err      *rpcError
	deferred bool
	after    func()
}

type Server struct {
	in     io.Reader
	out    *rpcWriter
	bridge Bridge
	logf   func(format string, args ...any)

	callTimeout  time.Duration
	cancelGrace  time.Duration
	historyLimit int
	listPageSize int

	sessionsMu sync.Mutex
	sessions   map[string]*acpSession

	// session/list 观察到的 sessionId → workspace（cwd）记忆：让 session/set_title
	// 等「不要求会话在本连接活跃」的方法能定位到会话所属工作区（schema 语义）。
	wsBySessionMu sync.Mutex
	wsBySession   map[string]string

	// 串行化 session/load 与 session/resume 的「存在性检查 → new_session → 注册」，
	// 避免同一会话被并发加载成两个 acpSession 对象。
	loadMu sync.Mutex

	clientReqMu     sync.Mutex
	nextClientReqID int64
	clientReqs      map[string]chan clientResponse

	capsMu          sync.RWMutex
	clientCaps      clientCapabilities
	protocolVersion int

	lifeCtx    context.Context
	lifeCancel context.CancelFunc

	wgMu         sync.Mutex
	wg           sync.WaitGroup
	shuttingDown atomic.Bool
	shutdownOnce sync.Once
	closingInput sync.Once

	// 未知 session 的 bridge 事件计数（丢弃但可诊断）
	ignoredEvents atomic.Int64
}

// NewServer 创建 ACP server：读 in（JSON-RPC 行），写 out（响应/通知），
// 通过 bridge 与 hai-bridge 对话。bridge 必须非 nil。
func NewServer(in io.Reader, out io.Writer, bridge Bridge, opts ...Option) *Server {
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	s := &Server{
		in:              in,
		out:             newRPCWriter(out),
		bridge:          bridge,
		logf:            defaultLogf,
		callTimeout:     defaultCallTimeout,
		cancelGrace:     defaultCancelGrace,
		historyLimit:    defaultHistoryLimit,
		listPageSize:    defaultListPageSize,
		sessions:        map[string]*acpSession{},
		wsBySession:     map[string]string{},
		clientReqs:      map[string]chan clientResponse{},
		protocolVersion: ProtocolVersion,
		lifeCtx:         lifeCtx,
		lifeCancel:      lifeCancel,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Serve 运行 stdin 读循环直到 EOF/ctx 取消，然后关闭会话与 bridge。
func (s *Server) Serve(ctx context.Context) error {
	if s.bridge != nil {
		s.bridge.SetEventHandler(s.onBridgeEvent)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-runCtx.Done():
			// 取消（信号）时关闭 stdin（若可关）以打断阻塞读。
			if c, ok := s.in.(io.Closer); ok {
				s.closingInput.Do(func() { _ = c.Close() })
			}
		case <-stopWatch:
		}
	}()

	br := bufio.NewReaderSize(s.in, 64<<10)
	for {
		line, err := readBoundedLine(br, maxLineBytes)
		if err == errLineTooLong {
			s.sendError(nil, errParseError(fmt.Sprintf("line exceeds %d bytes", maxLineBytes)))
			continue
		}
		if err != nil {
			if err != io.EOF && runCtx.Err() == nil {
				s.logf("stdin read error: %v", err)
			}
			break
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		s.handleLine(line)
	}
	s.shutdown()
	return nil
}

// handleLine 解析并分发一条入站 JSON-RPC 消息。
func (s *Server) handleLine(line []byte) {
	if !json.Valid(line) {
		s.sendError(nil, errParseError("invalid JSON"))
		return
	}
	var msg rpcMessage
	if err := json.Unmarshal(line, &msg); err != nil {
		// 合法 JSON 但不是对象（数组/标量/批量请求）
		s.sendError(nil, errInvalidRequest("request must be a JSON object: "+err.Error()))
		return
	}
	if msg.JSONRPC != jsonrpcVersion {
		var id json.RawMessage
		if hasID(msg.ID) {
			id = append(json.RawMessage(nil), msg.ID...)
		}
		s.sendError(id, errInvalidRequest("jsonrpc must be \"2.0\""))
		return
	}
	switch {
	case msg.Method != "" && hasID(msg.ID):
		id := append(json.RawMessage(nil), msg.ID...)
		s.wgMu.Lock()
		if s.shuttingDown.Load() {
			s.wgMu.Unlock()
			s.sendError(id, errBridgeUnavailable("adapter is shutting down"))
			return
		}
		s.wg.Add(1)
		s.wgMu.Unlock()
		go func() {
			defer s.wg.Done()
			s.handleRequest(id, msg.Method, msg.Params)
		}()
	case msg.Method != "":
		s.handleNotification(msg.Method, msg.Params)
	case hasID(msg.ID) && (len(msg.Result) > 0 || msg.Error != nil):
		s.handleClientResponse(msg.ID, msg.Result, msg.Error)
	default:
		var id json.RawMessage
		if hasID(msg.ID) {
			id = append(json.RawMessage(nil), msg.ID...)
		}
		s.sendError(id, errInvalidRequest("message must contain a method or be a response"))
	}
}

func (s *Server) handleRequest(id json.RawMessage, method string, params json.RawMessage) {
	res := s.dispatch(id, method, params)
	if res.deferred {
		if res.after != nil {
			res.after()
		}
		return
	}
	if res.err != nil {
		s.sendError(id, res.err)
	} else {
		s.sendResult(id, res.result)
	}
	if res.after != nil {
		res.after()
	}
}

func (s *Server) handleNotification(method string, params json.RawMessage) {
	switch method {
	case "session/cancel":
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if err := decodeParams(params, &p); err != nil || p.SessionID == "" {
			s.logf("session/cancel: invalid params ignored")
			return
		}
		sess := s.getSession(p.SessionID)
		if sess == nil {
			s.ignoredEvents.Add(1)
			s.logf("session/cancel for unknown session %s ignored", p.SessionID)
			return
		}
		sess.cancel()
	default:
		// JSON-RPC 通知不回复；未知通知记日志（$ 前缀协议通知可忽略）。
		s.logf("ignoring unknown notification %q", method)
	}
}

func (s *Server) dispatch(id json.RawMessage, method string, params json.RawMessage) handlerResult {
	switch method {
	case "initialize":
		return s.handleInitialize(params)
	case "authenticate":
		// 不广告 authMethods（凭据在 ~/.go-code），被调按未知方法处理。
		return handlerResult{err: errMethodNotFound(method)}
	case "session/new":
		return s.handleSessionNew(params)
	case "session/load":
		return s.handleSessionLoad(params)
	case "session/resume":
		return s.handleSessionResume(params)
	case "session/list":
		return s.handleSessionList(params)
	case "session/set_title":
		return s.handleSessionSetTitle(params)
	case "session/set_mode":
		return s.handleSessionSetMode(params)
	case "session/prompt":
		return s.handleSessionPrompt(id, params)
	case "session/cancel":
		// 规范里 cancel 是通知；若客户端当请求发来，执行取消并回空结果。
		var p struct {
			SessionID string `json:"sessionId"`
		}
		if err := decodeParams(params, &p); err != nil || p.SessionID == "" {
			return handlerResult{err: errInvalidParams("sessionId is required")}
		}
		sess := s.getSession(p.SessionID)
		if sess == nil {
			return handlerResult{err: errUnknownSession(p.SessionID)}
		}
		sess.cancel()
		return handlerResult{result: map[string]any{}}
	default:
		return handlerResult{err: errMethodNotFound(method)}
	}
}

// ─── initialize ──────────────────────────────────────────────────────────────

func (s *Server) handleInitialize(params json.RawMessage) handlerResult {
	var p struct {
		ProtocolVersion    json.RawMessage `json:"protocolVersion"`
		ClientCapabilities json.RawMessage `json:"clientCapabilities"`
		ClientInfo         json.RawMessage `json:"clientInfo"`
	}
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid initialize params: " + err.Error())}
	}
	trimmed := bytes.TrimSpace(p.ProtocolVersion)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return handlerResult{err: errInvalidParams("protocolVersion is required")}
	}
	var requested int
	if err := json.Unmarshal(p.ProtocolVersion, &requested); err != nil || requested < 0 {
		return handlerResult{err: errInvalidParams("protocolVersion must be a non-negative integer")}
	}
	caps := parseClientCapabilities(p.ClientCapabilities)
	s.capsMu.Lock()
	s.clientCaps = caps
	s.capsMu.Unlock()
	if requested != ProtocolVersion {
		// ACP initialize 协商：agent 回应自己支持的版本（schema InitializeResponse），
		// 不支持该版本的客户端自行断开（不静默按错误版本硬跑）。
		s.logf("client requested ACP protocolVersion %d; responding with supported version %d", requested, ProtocolVersion)
	}
	result := map[string]any{
		"protocolVersion": ProtocolVersion,
		"agentCapabilities": map[string]any{
			"loadSession": true,
			"promptCapabilities": map[string]any{
				"image":           true,
				"audio":           false,
				"embeddedContext": false,
			},
			"sessionCapabilities": map[string]any{
				"list":   map[string]any{},
				"title":  map[string]any{},
				"resume": map[string]any{},
			},
		},
		"authMethods": []any{},
		"agentInfo": map[string]any{
			"name":    "hai-harness",
			"title":   "HAI Harness",
			"version": Version,
		},
	}
	return handlerResult{result: result}
}

// ─── 会话生命周期 ─────────────────────────────────────────────────────────────

type sessionLifecycleParams struct {
	Cwd                   string          `json:"cwd"`
	MCPServers            json.RawMessage `json:"mcpServers"`
	AdditionalDirectories json.RawMessage `json:"additionalDirectories"`
	SystemPrompt          json.RawMessage `json:"systemPrompt"`
	ConfigOptions         json.RawMessage `json:"configOptions"`
}

type sessionModeState struct {
	CurrentModeID  string        `json:"currentModeId"`
	AvailableModes []sessionMode `json:"availableModes"`
}

type sessionMode struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func defaultModeState() sessionModeState {
	return sessionModeState{
		CurrentModeID: "auto",
		AvailableModes: []sessionMode{
			{ID: "hitl", Name: "逐次确认"},
			{ID: "auto", Name: "自动"},
			{ID: "full-access", Name: "完全访问"},
		},
	}
}

type sessionInfo struct {
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Title     string `json:"title,omitempty"`
	UpdatedAt string `json:"updatedAt,omitempty"`
}

func validateMCPServers(raw json.RawMessage) *rpcError {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil // schema 允许 null（默认空）；缺省同样按空处理
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(trimmed, &arr); err != nil {
		return errInvalidParams("mcpServers must be an array")
	}
	if len(arr) > 0 {
		return newRPCError(rpcInvalidParams, codeMCPServersUnsupported,
			"per-session mcpServers are not supported by hai-acp: configure MCP servers in HAI settings, or pass an empty mcpServers array")
	}
	return nil
}

func rejectUnsupportedLifecycleParams(p *sessionLifecycleParams) *rpcError {
	if hasNonEmptyJSONArray(p.AdditionalDirectories) {
		return newRPCError(rpcInvalidParams, codeUnsupportedParameter,
			"additionalDirectories is not supported by this agent (only cwd is used)")
	}
	if raw := bytes.TrimSpace(p.SystemPrompt); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		return newRPCError(rpcInvalidParams, codeUnsupportedParameter, "systemPrompt is not supported by this agent")
	}
	if hasNonEmptyJSONArray(p.ConfigOptions) {
		return newRPCError(rpcInvalidParams, codeUnsupportedParameter, "configOptions is not supported by this agent")
	}
	return nil
}

func hasNonEmptyJSONArray(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return false
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(t, &arr); err != nil {
		return true // 类型错误同样拒绝
	}
	return len(arr) > 0
}

func normalizeCwd(raw string) (string, *rpcError) {
	if strings.TrimSpace(raw) == "" {
		return "", errInvalidCwd("cwd is required: absolute path to an existing directory")
	}
	if !filepath.IsAbs(raw) {
		return "", errInvalidCwd(fmt.Sprintf("cwd must be an absolute path: %q", raw))
	}
	cleaned := filepath.Clean(raw)
	fi, err := os.Stat(cleaned)
	if err != nil {
		return "", errInvalidCwd(fmt.Sprintf("cwd %q is not accessible: %v", raw, err))
	}
	if !fi.IsDir() {
		return "", errInvalidCwd(fmt.Sprintf("cwd %q is not a directory", raw))
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		cleaned = resolved
	}
	return cleaned, nil
}

// validSessionID 镜像 session.ValidateSessionID 的路径安全规则（不 import session）。
func validSessionID(id string) bool {
	if id == "" || id == "." || id == ".." || strings.Contains(id, "..") {
		return false
	}
	if strings.ContainsAny(id, "/\\") || strings.ContainsRune(id, 0) {
		return false
	}
	return true
}

func generateSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Server) rememberWorkspace(sessionID, cwd string) {
	if sessionID == "" || cwd == "" {
		return
	}
	s.wsBySessionMu.Lock()
	s.wsBySession[sessionID] = cwd
	s.wsBySessionMu.Unlock()
}

func (s *Server) workspaceOfSession(sessionID string) string {
	s.wsBySessionMu.Lock()
	defer s.wsBySessionMu.Unlock()
	return s.wsBySession[sessionID]
}

// bridgeSessionRow 是 bridge `list` 响应里的单条会话。
type bridgeSessionRow struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	UpdatedAt int64  `json:"updated_at"`
	Pinned    bool   `json:"pinned"`
	Running   bool   `json:"running"`
}

func parseBridgeListSessions(data json.RawMessage) ([]bridgeSessionRow, error) {
	var resp struct {
		Sessions []bridgeSessionRow `json:"sessions"`
	}
	if trimmed := bytes.TrimSpace(data); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &resp); err != nil {
			return nil, err
		}
	}
	return resp.Sessions, nil
}

// verifySessionInWorkspace 用 bridge `list` 确认 sessionId 属于 cwd 对应工作区。
// 必要性：bridge 的 new_session 对未知 id 会「新建」一个同 id 的空会话——不先
// 检查的话 session/load / session/resume 一个不存在的会话会静默造出新会话。
// 顺带记住 sessionId → workspace，供 set_title 等非活跃会话操作定位工作区。
func (s *Server) verifySessionInWorkspace(ctx context.Context, cwd, sessionID string) *rpcError {
	data, code, err := s.callBridge(ctx, "list", map[string]any{"workspace": cwd})
	if err != nil {
		return mapBridgeError(err, code)
	}
	rows, perr := parseBridgeListSessions(data)
	if perr != nil {
		return newRPCError(rpcInternalError, codeBridgeError, "invalid list response from bridge: "+perr.Error())
	}
	for _, row := range rows {
		if row.ID == sessionID {
			s.rememberWorkspace(sessionID, cwd)
			return nil
		}
	}
	return errSessionNotFound(sessionID, cwd)
}

func (s *Server) handleSessionNew(params json.RawMessage) handlerResult {
	var p sessionLifecycleParams
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid session/new params: " + err.Error())}
	}
	cwd, rerr := normalizeCwd(p.Cwd)
	if rerr != nil {
		return handlerResult{err: rerr}
	}
	if rerr := validateMCPServers(p.MCPServers); rerr != nil {
		return handlerResult{err: rerr}
	}
	if rerr := rejectUnsupportedLifecycleParams(&p); rerr != nil {
		return handlerResult{err: rerr}
	}
	sid, err := generateSessionID()
	if err != nil {
		return handlerResult{err: newRPCError(rpcInternalError, codeInternalError, "failed to generate session id: "+err.Error())}
	}
	if _, code, err := s.callBridge(context.Background(), "new_session", map[string]any{
		"workspace": cwd,
		"id":        sid,
	}); err != nil {
		return handlerResult{err: mapBridgeError(err, code)}
	}
	sess := newACPSession(s, sid, cwd)
	s.sessionsMu.Lock()
	s.sessions[sid] = sess
	s.sessionsMu.Unlock()
	s.rememberWorkspace(sid, cwd)
	return handlerResult{
		result: map[string]any{
			"sessionId": sid,
			"modes":     defaultModeState(),
		},
		after: func() {
			_ = s.sendUpdate(sid, availableCommandsUpdateForP0())
		},
	}
}

func (s *Server) handleSessionLoad(params json.RawMessage) handlerResult {
	var p struct {
		sessionLifecycleParams
		SessionID string `json:"sessionId"`
	}
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid session/load params: " + err.Error())}
	}
	cwd, rerr := normalizeCwd(p.Cwd)
	if rerr != nil {
		return handlerResult{err: rerr}
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return handlerResult{err: errInvalidParams("sessionId is required")}
	}
	if !validSessionID(p.SessionID) {
		return handlerResult{err: errInvalidParams(fmt.Sprintf("invalid sessionId %q", p.SessionID))}
	}
	if rerr := validateMCPServers(p.MCPServers); rerr != nil {
		return handlerResult{err: rerr}
	}
	if rerr := rejectUnsupportedLifecycleParams(&p.sessionLifecycleParams); rerr != nil {
		return handlerResult{err: rerr}
	}

	s.loadMu.Lock()
	defer s.loadMu.Unlock()

	existing := s.getSession(p.SessionID)
	if existing != nil {
		if existing.hasActiveTurn() {
			return handlerResult{err: newRPCError(rpcSessionLocked, codeSessionLocked,
				"session "+p.SessionID+" is currently running a prompt in this adapter; cancel it before loading")}
		}
		if !existing.tryBeginLoad() {
			return handlerResult{err: newRPCError(rpcSessionLocked, codeSessionLocked,
				"session "+p.SessionID+" is busy in this adapter")}
		}
		defer existing.endLoad()
	}
	if rerr := s.verifySessionInWorkspace(context.Background(), cwd, p.SessionID); rerr != nil {
		return handlerResult{err: rerr}
	}
	data, code, err := s.callBridge(context.Background(), "new_session", map[string]any{
		"workspace":    cwd,
		"id":           p.SessionID,
		"blocks_limit": s.historyLimit,
	})
	if err != nil {
		return handlerResult{err: mapBridgeError(err, code)}
	}
	sess := existing
	if sess == nil {
		sess = newACPSession(s, p.SessionID, cwd)
		sess.setLoading(true)
		s.sessionsMu.Lock()
		s.sessions[p.SessionID] = sess
		s.sessionsMu.Unlock()
		defer sess.setLoading(false)
	}
	s.rememberWorkspace(p.SessionID, cwd)
	// 历史回放必须在 session/load 响应之前（ACP 要求）。
	s.replayHistory(p.SessionID, cwd, data)
	return handlerResult{
		result: map[string]any{"modes": defaultModeState()},
		after: func() {
			_ = s.sendUpdate(p.SessionID, availableCommandsUpdateForP0())
		},
	}
}

// handleSessionResume 实现 session/resume：恢复既有会话但不回放历史消息
// （与 session/load 的区别是 ACP schema 的明确定义）。bridge 侧仍用 new_session
// 冷恢复会话（需要它把会话装配进内存），但只请求 1 个 block 的投影，避免为
// 一个本就要丢弃的 view_checkpoint 序列化整份历史（大会话 67MB 级别）。
func (s *Server) handleSessionResume(params json.RawMessage) handlerResult {
	var p struct {
		sessionLifecycleParams
		SessionID string `json:"sessionId"`
	}
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid session/resume params: " + err.Error())}
	}
	cwd, rerr := normalizeCwd(p.Cwd)
	if rerr != nil {
		return handlerResult{err: rerr}
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return handlerResult{err: errInvalidParams("sessionId is required")}
	}
	if !validSessionID(p.SessionID) {
		return handlerResult{err: errInvalidParams(fmt.Sprintf("invalid sessionId %q", p.SessionID))}
	}
	if rerr := validateMCPServers(p.MCPServers); rerr != nil {
		return handlerResult{err: rerr}
	}
	if rerr := rejectUnsupportedLifecycleParams(&p.sessionLifecycleParams); rerr != nil {
		return handlerResult{err: rerr}
	}

	s.loadMu.Lock()
	defer s.loadMu.Unlock()

	existing := s.getSession(p.SessionID)
	if existing != nil && existing.hasActiveTurn() {
		return handlerResult{err: newRPCError(rpcSessionLocked, codeSessionLocked,
			"session "+p.SessionID+" is currently running a prompt in this adapter")}
	}
	if rerr := s.verifySessionInWorkspace(context.Background(), cwd, p.SessionID); rerr != nil {
		return handlerResult{err: rerr}
	}
	if existing == nil {
		if _, code, err := s.callBridge(context.Background(), "new_session", map[string]any{
			"workspace":    cwd,
			"id":           p.SessionID,
			"blocks_limit": 1,
		}); err != nil {
			return handlerResult{err: mapBridgeError(err, code)}
		}
		existing = newACPSession(s, p.SessionID, cwd)
		s.sessionsMu.Lock()
		s.sessions[p.SessionID] = existing
		s.sessionsMu.Unlock()
	}
	s.rememberWorkspace(p.SessionID, cwd)
	return handlerResult{
		result: map[string]any{"modes": defaultModeState()},
		after: func() {
			_ = s.sendUpdate(p.SessionID, availableCommandsUpdateForP0())
		},
	}
}

// listCursor 是 session/list 的不透明游标（base64url(JSON)），只编码偏移量。
type listCursor struct {
	Version int `json:"v"`
	Offset  int `json:"o"`
}

func encodeListCursor(offset int) string {
	b, _ := json.Marshal(listCursor{Version: 1, Offset: offset})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeListCursor(raw string) (int, bool) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return 0, false
	}
	var c listCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return 0, false
	}
	if c.Version != 1 || c.Offset < 0 {
		return 0, false
	}
	return c.Offset, true
}

func (s *Server) handleSessionList(params json.RawMessage) handlerResult {
	var p struct {
		Cwd    string `json:"cwd"`
		Cursor string `json:"cursor"`
	}
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid session/list params: " + err.Error())}
	}
	if strings.TrimSpace(p.Cwd) == "" {
		// P0 按 D12 只列单 workspace；缺 cwd 明确报错（不静默跨工作区/返回空表骗人）。
		return handlerResult{err: errInvalidParamsCode(codeCwdRequired,
			"cwd is required: session/list is scoped to a single workspace")}
	}
	cwd, rerr := normalizeCwd(p.Cwd)
	if rerr != nil {
		return handlerResult{err: rerr}
	}
	offset := 0
	if p.Cursor != "" {
		off, ok := decodeListCursor(p.Cursor)
		if !ok {
			return handlerResult{err: errInvalidCursor(p.Cursor)}
		}
		offset = off
	}
	data, code, err := s.callBridge(context.Background(), "list", map[string]any{"workspace": cwd})
	if err != nil {
		return handlerResult{err: mapBridgeError(err, code)}
	}
	rows, perr := parseBridgeListSessions(data)
	if perr != nil {
		return handlerResult{err: newRPCError(rpcInternalError, codeBridgeError, "invalid list response from bridge: "+perr.Error())}
	}
	type entry struct {
		info      sessionInfo
		updatedMS int64
	}
	entries := make([]entry, 0, len(rows))
	for _, it := range rows {
		if it.ID == "" {
			continue
		}
		s.rememberWorkspace(it.ID, cwd)
		info := sessionInfo{SessionID: it.ID, Cwd: cwd, Title: it.Title}
		if it.UpdatedAt > 0 {
			info.UpdatedAt = time.UnixMilli(it.UpdatedAt).UTC().Format(time.RFC3339)
		}
		entries = append(entries, entry{info: info, updatedMS: it.UpdatedAt})
	}
	// 确定性排序：最近活跃在前，同时间按 sessionId 升序（bridge 的 live map 顺序不稳定）。
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].updatedMS != entries[j].updatedMS {
			return entries[i].updatedMS > entries[j].updatedMS
		}
		return entries[i].info.SessionID < entries[j].info.SessionID
	})
	pageSize := s.listPageSize
	if pageSize <= 0 {
		pageSize = defaultListPageSize
	}
	start := offset
	if start > len(entries) {
		start = len(entries)
	}
	end := start + pageSize
	if end > len(entries) {
		end = len(entries)
	}
	sessions := make([]sessionInfo, 0, end-start)
	for _, e := range entries[start:end] {
		sessions = append(sessions, e.info)
	}
	result := map[string]any{"sessions": sessions}
	if end < len(entries) {
		result["nextCursor"] = encodeListCursor(end)
	}
	return handlerResult{result: result}
}

func (s *Server) handleSessionSetTitle(params json.RawMessage) handlerResult {
	var p struct {
		SessionID string  `json:"sessionId"`
		Title     *string `json:"title"`
	}
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid session/set_title params: " + err.Error())}
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return handlerResult{err: errInvalidParams("sessionId is required")}
	}
	if p.Title == nil {
		return handlerResult{err: errInvalidParams("title is required")}
	}
	title := strings.TrimSpace(*p.Title)
	if title == "" {
		// schema：规范化后为空的标题必须 -32602（bridge 对空标题是「清除覆盖」，
		// 不能透传成成功）。
		return handlerResult{err: errInvalidParams("title must not be empty")}
	}
	sess := s.getSession(p.SessionID)
	workspace := ""
	if sess != nil {
		workspace = sess.workspace
	} else {
		workspace = s.workspaceOfSession(p.SessionID)
	}
	if workspace == "" {
		return handlerResult{err: errSessionNotFound(p.SessionID, "")}
	}
	if _, code, err := s.callBridge(context.Background(), "session_rename", map[string]any{
		"workspace":  workspace,
		"session_id": p.SessionID,
		"title":      title,
	}); err != nil {
		return handlerResult{err: mapBridgeError(err, code)}
	}
	return handlerResult{
		result: map[string]any{"title": title},
		after: func() {
			_ = s.sendUpdate(p.SessionID, sessionInfoUpdate{
				SessionUpdate: "session_info_update",
				Title:         title,
				UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
			})
		},
	}
}

func validSessionMode(mode string) bool {
	switch mode {
	case "hitl", "auto", "full-access":
		return true
	}
	return false
}

func (s *Server) handleSessionSetMode(params json.RawMessage) handlerResult {
	var p struct {
		SessionID string `json:"sessionId"`
		ModeID    string `json:"modeId"`
	}
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid session/set_mode params: " + err.Error())}
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return handlerResult{err: errInvalidParams("sessionId is required")}
	}
	if strings.TrimSpace(p.ModeID) == "" {
		return handlerResult{err: errInvalidParams("modeId is required")}
	}
	sess := s.getSession(p.SessionID)
	if sess == nil {
		return handlerResult{err: errUnknownSession(p.SessionID)}
	}
	if !validSessionMode(p.ModeID) {
		return handlerResult{err: errInvalidMode(p.ModeID)}
	}
	if _, code, err := s.callBridge(context.Background(), "switch_mode", map[string]any{
		"workspace":  sess.workspace,
		"session_id": sess.id,
		"mode":       p.ModeID,
	}); err != nil {
		rerr := mapBridgeError(err, code)
		if code == "invalid_mode" || strings.Contains(strings.ToLower(err.Error()), "invalid_mode") {
			rerr = errInvalidMode(p.ModeID)
		}
		return handlerResult{err: rerr}
	}
	sess.setMode(p.ModeID)
	return handlerResult{
		result: map[string]any{},
		after: func() {
			_ = s.sendUpdate(sess.id, currentModeUpdate{
				SessionUpdate: "current_mode_update",
				CurrentModeID: p.ModeID,
			})
		},
	}
}

func (s *Server) handleSessionPrompt(id json.RawMessage, params json.RawMessage) handlerResult {
	var p struct {
		SessionID string            `json:"sessionId"`
		Prompt    []json.RawMessage `json:"prompt"`
	}
	if err := decodeParams(params, &p); err != nil {
		return handlerResult{err: errInvalidParams("invalid session/prompt params: " + err.Error())}
	}
	if strings.TrimSpace(p.SessionID) == "" {
		return handlerResult{err: errInvalidParams("sessionId is required")}
	}
	sess := s.getSession(p.SessionID)
	if sess == nil {
		return handlerResult{err: errUnknownSession(p.SessionID)}
	}
	if p.Prompt == nil {
		return handlerResult{err: errInvalidParams("prompt is required")}
	}
	blocks, rerr := convertPromptBlocks(p.Prompt)
	if rerr != nil {
		return handlerResult{err: rerr}
	}
	if s.shuttingDown.Load() {
		return handlerResult{err: errBridgeUnavailable("adapter is shutting down")}
	}
	reqID := append(json.RawMessage(nil), id...)
	req := &turnRequest{
		reply: func(result any, rpcErr *rpcError) {
			if rpcErr != nil {
				s.sendError(reqID, rpcErr)
			} else {
				s.sendResult(reqID, result)
			}
		},
	}
	if cmdType, cmdLine, ok := matchSlashCommand(blocks); ok {
		req.commandType = cmdType
		req.commandLine = cmdLine
	} else {
		req.blocks = blocks
	}
	if rerr := sess.enqueuePrompt(req); rerr != nil {
		return handlerResult{err: rerr}
	}
	return handlerResult{deferred: true}
}

// matchSlashCommand 拦截 P0 广告的斜杠命令（ACP 客户端把可用命令当 prompt 文本发送）。
func matchSlashCommand(blocks []map[string]any) (commandType, commandLine string, ok bool) {
	if len(blocks) == 0 {
		return "", "", false
	}
	texts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		t, _ := b["type"].(string)
		if t != "text" {
			return "", "", false
		}
		c, _ := b["content"].(string)
		texts = append(texts, c)
	}
	cmd := strings.TrimSpace(strings.Join(texts, "\n"))
	switch cmd {
	case "/compact":
		return "compact", "", true
	case "/summary":
		return "command", "/summary", true
	case "/clear":
		return "command", "/clear", true
	}
	return "", "", false
}

// ─── 会话表 / 事件路由 ────────────────────────────────────────────────────────

func (s *Server) getSession(id string) *acpSession {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	return s.sessions[id]
}

func (s *Server) snapshotSessions() []*acpSession {
	s.sessionsMu.Lock()
	defer s.sessionsMu.Unlock()
	out := make([]*acpSession, 0, len(s.sessions))
	for _, sess := range s.sessions {
		out = append(out, sess)
	}
	return out
}

func (s *Server) onBridgeEvent(sessionID string, ev events.Event) {
	sess := s.getSession(sessionID)
	if sess == nil {
		s.ignoredEvents.Add(1)
		s.logf("bridge event %s for unknown session %s ignored", ev.Type(), sessionID)
		return
	}
	sess.handleEvent(ev)
}

// ─── 输出（单写者） ───────────────────────────────────────────────────────────

type sessionNotification struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

func (s *Server) sendResult(id json.RawMessage, result any) {
	if result == nil {
		result = map[string]any{}
	}
	if !hasID(id) {
		id = json.RawMessage("null")
	}
	if err := s.out.write(rpcResponse{JSONRPC: jsonrpcVersion, ID: id, Result: result}); err != nil {
		s.logf("write response failed: %v", err)
	}
}

func (s *Server) sendError(id json.RawMessage, e *rpcError) {
	if e == nil {
		e = newRPCError(rpcInternalError, codeInternalError, "internal error")
	}
	if !hasID(id) {
		id = json.RawMessage("null")
	}
	if err := s.out.write(rpcResponse{JSONRPC: jsonrpcVersion, ID: id, Error: e}); err != nil {
		s.logf("write error response failed: %v", err)
	}
}

func (s *Server) sendNotification(method string, params any) error {
	return s.out.write(rpcNotification{JSONRPC: jsonrpcVersion, Method: method, Params: params})
}

func (s *Server) sendUpdate(sessionID string, update any) error {
	err := s.sendNotification("session/update", sessionNotification{SessionID: sessionID, Update: update})
	if err != nil {
		s.logf("write session/update failed: %v", err)
	}
	return err
}

// ─── 客户端请求（session/request_permission / elicitation/create） ───────────

func (s *Server) allocClientRequest() (int64, chan clientResponse) {
	s.clientReqMu.Lock()
	defer s.clientReqMu.Unlock()
	s.nextClientReqID++
	id := s.nextClientReqID
	ch := make(chan clientResponse, 1)
	s.clientReqs[canonicalIntID(id)] = ch
	return id, ch
}

func (s *Server) sendClientRequest(id int64, method string, params any) error {
	return s.out.write(rpcRequest{JSONRPC: jsonrpcVersion, ID: id, Method: method, Params: params})
}

// clientRequest 发请求给客户端并阻塞等待响应（带 ctx 超时）。
func (s *Server) clientRequest(ctx context.Context, method string, params any) (json.RawMessage, *rpcError) {
	id, ch := s.allocClientRequest()
	if err := s.sendClientRequest(id, method, params); err != nil {
		s.dropClientRequest(canonicalIntID(id))
		return nil, errBridgeUnavailable("failed to send " + method + " to client: " + err.Error())
	}
	select {
	case resp := <-ch:
		if resp.synthetic {
			return nil, newRPCError(rpcInternalError, "client_request_cancelled", errClientRequestCancelled.Error())
		}
		if resp.err != nil {
			return nil, resp.err
		}
		return resp.result, nil
	case <-ctx.Done():
		s.dropClientRequest(canonicalIntID(id))
		_ = s.sendNotification("$/cancel_request", map[string]any{"requestId": id})
		return nil, newRPCError(rpcInternalError, codeClientTimeout,
			fmt.Sprintf("client did not respond to %s: %v", method, ctx.Err()))
	}
}

func (s *Server) handleClientResponse(rawID json.RawMessage, result json.RawMessage, rpcErr *rpcError) {
	key, ok := idKey(rawID)
	if !ok {
		s.logf("client response with invalid id ignored")
		return
	}
	s.clientReqMu.Lock()
	ch := s.clientReqs[key]
	if ch != nil {
		delete(s.clientReqs, key)
	}
	s.clientReqMu.Unlock()
	if ch == nil {
		s.logf("client response for unknown request id %s ignored", strings.TrimSpace(string(rawID)))
		return
	}
	ch <- clientResponse{result: result, err: rpcErr}
}

func (s *Server) dropClientRequest(key string) {
	s.clientReqMu.Lock()
	delete(s.clientReqs, key)
	s.clientReqMu.Unlock()
}

// cancelClientRequest 收口一条挂起的客户端请求（内部以 synthetic 唤醒等待者）。
// sendCancel=true 时向客户端发 $/cancel_request 通知（协议级取消，客户端可忽略）。
func (s *Server) cancelClientRequest(id int64, sendCancel bool) {
	key := canonicalIntID(id)
	s.clientReqMu.Lock()
	ch := s.clientReqs[key]
	if ch != nil {
		delete(s.clientReqs, key)
	}
	s.clientReqMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case ch <- clientResponse{synthetic: true}:
	default:
	}
	if sendCancel {
		_ = s.sendNotification("$/cancel_request", map[string]any{"requestId": id})
	}
}

// failAllClientRequests 关闭时唤醒所有等待中的客户端请求（不写通知）。
func (s *Server) failAllClientRequests() {
	s.clientReqMu.Lock()
	pending := s.clientReqs
	s.clientReqs = map[string]chan clientResponse{}
	s.clientReqMu.Unlock()
	for _, ch := range pending {
		select {
		case ch <- clientResponse{synthetic: true}:
		default:
		}
	}
}

// ─── bridge 调用 ─────────────────────────────────────────────────────────────

// callBridge 走默认超时 + 适配器生命周期 ctx（关闭时中断在途调用）。
func (s *Server) callBridge(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if s.lifeCtx != nil {
		stop := context.AfterFunc(s.lifeCtx, cancel)
		defer stop()
	}
	return s.callBridgeRaw(cctx, typ, payload, s.callTimeout)
}

// callBridgeRaw 不耦合 lifeCtx（关闭收尾用：approve=false / interrupt）。
func (s *Server) callBridgeRaw(ctx context.Context, typ string, payload map[string]any, timeout time.Duration) (json.RawMessage, string, error) {
	if s.bridge == nil {
		return nil, "", &BridgeError{Code: codeBridgeUnavailable, Message: "no bridge configured"}
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return s.bridge.Call(ctx, typ, payload)
}

// background 启动受 shutdown 等待的后台任务（拒绝在关闭期间新增）。
func (s *Server) background(name string, fn func()) {
	s.wgMu.Lock()
	if s.shuttingDown.Load() {
		s.wgMu.Unlock()
		return
	}
	s.wg.Add(1)
	s.wgMu.Unlock()
	go func() {
		defer s.wg.Done()
		defer func() {
			if r := recover(); r != nil {
				s.logf("background task %q panicked: %v", name, r)
			}
		}()
		fn()
	}()
}

// Shutdown 立即执行适配器收尾（幂等）：拒绝挂起审批 → 中断运行中会话 →
// 本地收口 turn → 等后台任务 → 关闭 bridge。main 在收到 SIGINT/SIGTERM 时调用。
func (s *Server) Shutdown() {
	s.shutdown()
}

// shutdown 在 stdin EOF / 信号 / 客户端断开时收尾：
// 拒绝挂起审批 → 中断运行中会话 → 本地收口 turn → 等后台任务 → 关闭 bridge。
func (s *Server) shutdown() {
	s.shutdownOnce.Do(func() {
		s.wgMu.Lock()
		s.shuttingDown.Store(true)
		s.wgMu.Unlock()

		sessions := s.snapshotSessions()

		// 1. 客户端已断开：所有挂起审批回填 approve=false（不能挂死 bridge）。
		var rejects []approvalReject
		for _, sess := range sessions {
			rejects = append(rejects, sess.drainApprovalsForShutdown()...)
		}
		if len(rejects) > 0 {
			var rwg sync.WaitGroup
			for _, r := range rejects {
				r := r
				rwg.Add(1)
				go func() {
					defer rwg.Done()
					_, _, err := s.callBridgeRaw(context.Background(), "approve", map[string]any{
						"workspace":  r.workspace,
						"session_id": r.sessionID,
						"id":         r.toolCallID,
						"approve":    false,
					}, 2*time.Second)
					if err != nil {
						s.logf("shutdown: rejecting approval %s failed: %v", r.toolCallID, err)
					}
				}()
			}
			rwg.Wait()
		}

		// 2. 中断仍在运行的会话（best-effort，短超时）。
		var iwg sync.WaitGroup
		for _, sess := range sessions {
			if !sess.isPrompting() {
				continue
			}
			sess := sess
			iwg.Add(1)
			go func() {
				defer iwg.Done()
				_, code, err := s.callBridgeRaw(context.Background(), "interrupt", map[string]any{
					"workspace":  sess.workspace,
					"session_id": sess.id,
				}, 2*time.Second)
				if err != nil {
					s.logf("shutdown: interrupt session %s failed: %v", sess.id, err)
				} else if code == "interrupt_fallback" {
					s.logf("shutdown: interrupt session %s returned interrupt_fallback", sess.id)
				}
			}()
		}
		iwg.Wait()

		// 3. 本地收口未完成 turn（cancelled），唤醒挂起的客户端请求与在途 bridge 调用。
		s.failAllClientRequests()
		if s.lifeCancel != nil {
			s.lifeCancel()
		}
		for _, sess := range sessions {
			sess.abortAllTurns()
		}

		// 4. 等在途请求/后台任务（有界）。
		done := make(chan struct{})
		go func() {
			s.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			s.logf("shutdown: timed out waiting for in-flight work")
		}

		// 5. 关闭 bridge（关 stdin → 等 3s → SIGTERM → SIGKILL 进程组）。
		if s.bridge != nil {
			_ = s.bridge.Close()
		}
	})
}
