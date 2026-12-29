package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// ─── 进程内 fake bridge ───────────────────────────────────────────────────────

type bridgeCallRecord struct {
	Typ     string
	Payload map[string]any
}

type fakeBridge struct {
	mu        sync.Mutex
	handler   func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error)
	onEvent   func(sessionID string, ev events.Event)
	history   []bridgeCallRecord
	callQ     *msgQueue
	closed    bool
	callCount int
}

func newFakeBridge() *fakeBridge {
	return &fakeBridge{callQ: newMsgQueue()}
}

func (f *fakeBridge) setHandler(h func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error)) {
	f.mu.Lock()
	f.handler = h
	f.mu.Unlock()
}

func (f *fakeBridge) Call(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
	// 深拷贝 payload（用 JSON round-trip），避免测试断言与 server 改动竞争。
	clone := clonePayload(payload)
	f.mu.Lock()
	rec := bridgeCallRecord{Typ: typ, Payload: clone}
	f.history = append(f.history, rec)
	f.callCount++
	h := f.handler
	f.mu.Unlock()
	f.callQ.push(map[string]any{"type": typ, "payload": clone, "call": rec})
	if h != nil {
		return h(ctx, typ, clone)
	}
	return json.RawMessage(`{}`), "", nil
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

// emit 模拟 bridge 读循环投递一条会话事件（同步调用 handler）。
func (f *fakeBridge) emit(sessionID string, ev events.Event) {
	f.mu.Lock()
	h := f.onEvent
	f.mu.Unlock()
	if h == nil {
		panic("fakeBridge: SetEventHandler not called yet")
	}
	h(sessionID, ev)
}

func (f *fakeBridge) calls() []bridgeCallRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]bridgeCallRecord, len(f.history))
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

func (f *fakeBridge) waitCall(t *testing.T, typ string, timeout time.Duration) map[string]any {
	t.Helper()
	msg := f.callQ.pop(func(m map[string]any) bool {
		s, _ := m["type"].(string)
		return s == typ
	}, timeout)
	if msg == nil {
		t.Fatalf("timed out waiting for bridge call %q (seen: %v)", typ, f.callTypes())
	}
	payload, _ := msg["payload"].(map[string]any)
	return payload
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

func (f *fakeBridge) wasClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}

// ─── 消息队列（无界，避免测试读端阻塞 server 写端） ──────────────────────────

type msgQueue struct {
	mu     sync.Mutex
	items  []map[string]any
	notify chan struct{}
}

func newMsgQueue() *msgQueue {
	return &msgQueue{notify: make(chan struct{}, 1)}
}

func (q *msgQueue) push(m map[string]any) {
	q.mu.Lock()
	q.items = append(q.items, m)
	q.mu.Unlock()
	select {
	case q.notify <- struct{}{}:
	default:
	}
}

func (q *msgQueue) pop(pred func(map[string]any) bool, timeout time.Duration) map[string]any {
	deadline := time.Now().Add(timeout)
	for {
		q.mu.Lock()
		for i, m := range q.items {
			if pred == nil || pred(m) {
				q.items = append(q.items[:i], q.items[i+1:]...)
				q.mu.Unlock()
				return m
			}
		}
		q.mu.Unlock()
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		timer := time.NewTimer(remaining)
		select {
		case <-q.notify:
			timer.Stop()
		case <-timer.C:
			return nil
		}
	}
}

func (q *msgQueue) has(pred func(map[string]any) bool) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, m := range q.items {
		if pred(m) {
			return true
		}
	}
	return false
}

func (q *msgQueue) snapshot() []map[string]any {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]map[string]any, len(q.items))
	copy(out, q.items)
	return out
}

// ─── 测试用 ACP 客户端（管道驱动真 Server.Serve） ─────────────────────────────

type testClient struct {
	t      *testing.T
	srv    *Server
	bridge *fakeBridge
	inW    *io.PipeWriter
	outW   *io.PipeWriter

	cancel context.CancelFunc
	done   chan error

	nextID atomic.Int64

	respMu    sync.Mutex
	responses map[string]chan map[string]any

	notifs  *msgQueue // method=session/update 等通知（无 id）
	srvReqs *msgQueue // 适配器发往客户端的请求（有 method + id）
	rawMsgs *msgQueue // 所有消息（按到达顺序，含响应）—— 用于顺序断言

	closeOnce sync.Once
}

func startTestServer(t *testing.T, fb *fakeBridge, opts ...Option) *testClient {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	allOpts := append([]Option{WithLogger(func(string, ...any) {})}, opts...)
	srv := NewServer(inR, outW, fb, allOpts...)
	c := &testClient{
		t:         t,
		srv:       srv,
		bridge:    fb,
		inW:       inW,
		outW:      outW,
		cancel:    cancel,
		done:      make(chan error, 1),
		responses: map[string]chan map[string]any{},
		notifs:    newMsgQueue(),
		srvReqs:   newMsgQueue(),
		rawMsgs:   newMsgQueue(),
	}
	go func() { c.done <- srv.Serve(ctx) }()
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		br := bufio.NewReaderSize(outR, 64<<10)
		for {
			line, err := readBoundedLine(br, maxLineBytes)
			if err != nil {
				return
			}
			if len(strings.TrimSpace(string(line))) == 0 {
				continue
			}
			var m map[string]any
			if err := json.Unmarshal(line, &m); err != nil {
				t.Errorf("server emitted non-JSON stdout line: %q", string(line))
				continue
			}
			c.rawMsgs.push(m)
			method, _ := m["method"].(string)
			id, hasID := m["id"]
			switch {
			case method != "" && hasID && id != nil:
				c.srvReqs.push(m)
			case method != "":
				c.notifs.push(m)
			case hasID && id != nil:
				key := testResponseKey(id)
				c.respMu.Lock()
				ch := c.responses[key]
				if ch != nil {
					delete(c.responses, key)
				}
				c.respMu.Unlock()
				if ch != nil {
					ch <- m
				}
			}
		}
	}()
	t.Cleanup(func() {
		c.close()
		<-readerDone
	})
	return c
}

func testResponseKey(id any) string {
	switch v := id.(type) {
	case float64:
		if v == math.Trunc(v) {
			return canonicalIntID(int64(v))
		}
		return "f:" + strings.TrimRight(strings.TrimRight(jsonNum(v), "0"), ".")
	case string:
		return "s:" + v
	default:
		return ""
	}
}

func jsonNum(f float64) string {
	b, _ := json.Marshal(f)
	return string(b)
}

func (c *testClient) close() {
	c.closeOnce.Do(func() {
		_ = c.inW.Close()
		select {
		case <-c.done:
		case <-time.After(5 * time.Second):
			c.t.Errorf("server did not shut down within 5s")
		}
		c.cancel()
		_ = c.outW.Close()
	})
}

func (c *testClient) writeRaw(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.inW, line+"\n"); err != nil {
		c.t.Fatalf("write stdin: %v", err)
	}
}

func (c *testClient) sendRequest(method string, params any) (int64, map[string]any) {
	c.t.Helper()
	id := c.nextID.Add(1)
	key := canonicalIntID(id)
	ch := make(chan map[string]any, 1)
	c.respMu.Lock()
	c.responses[key] = ch
	c.respMu.Unlock()
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	line, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatalf("marshal request: %v", err)
	}
	c.writeRaw(string(line))
	select {
	case resp := <-ch:
		return id, resp
	case <-time.After(5 * time.Second):
		c.t.Fatalf("timed out waiting for response to %s (id=%d)", method, id)
		return id, nil
	}
}

func (c *testClient) call(method string, params any) map[string]any {
	c.t.Helper()
	_, resp := c.sendRequest(method, params)
	return resp
}

// callAsync 发送请求但不等待响应；返回 (id, 响应通道)。
func (c *testClient) callAsync(method string, params any) (int64, chan map[string]any) {
	c.t.Helper()
	id := c.nextID.Add(1)
	key := canonicalIntID(id)
	ch := make(chan map[string]any, 1)
	c.respMu.Lock()
	c.responses[key] = ch
	c.respMu.Unlock()
	msg := map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}
	line, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatalf("marshal request: %v", err)
	}
	c.writeRaw(string(line))
	return id, ch
}

func (c *testClient) callResult(method string, params any) map[string]any {
	c.t.Helper()
	resp := c.call(method, params)
	if errObj, ok := resp["error"]; ok && errObj != nil {
		c.t.Fatalf("%s returned error: %v", method, errObj)
	}
	res, _ := resp["result"].(map[string]any)
	if res == nil {
		c.t.Fatalf("%s returned non-object result: %v", method, resp["result"])
	}
	return res
}

func (c *testClient) callError(method string, params any) (int, string, string) {
	c.t.Helper()
	resp := c.call(method, params)
	errObj, ok := resp["error"].(map[string]any)
	if !ok {
		c.t.Fatalf("%s expected error, got: %v", method, resp)
	}
	code := int(errObj["code"].(float64))
	msg, _ := errObj["message"].(string)
	dataCode := ""
	if data, ok := errObj["data"].(map[string]any); ok {
		dataCode, _ = data["code"].(string)
	}
	return code, msg, dataCode
}

func (c *testClient) notify(method string, params any) {
	c.t.Helper()
	msg := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		msg["params"] = params
	}
	line, err := json.Marshal(msg)
	if err != nil {
		c.t.Fatalf("marshal notification: %v", err)
	}
	c.writeRaw(string(line))
}

func awaitResponse(t *testing.T, ch chan map[string]any, what string, timeout time.Duration) map[string]any {
	t.Helper()
	select {
	case resp := <-ch:
		return resp
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for response: %s", what)
		return nil
	}
}

func awaitError(t *testing.T, resp map[string]any) (int, string, string) {
	t.Helper()
	errObj, ok := resp["error"].(map[string]any)
	if !ok {
		t.Fatalf("expected error response, got: %v", resp)
	}
	code := int(errObj["code"].(float64))
	msg, _ := errObj["message"].(string)
	dataCode := ""
	if data, ok := errObj["data"].(map[string]any); ok {
		dataCode, _ = data["code"].(string)
	}
	return code, msg, dataCode
}

func awaitResultField(t *testing.T, resp map[string]any, field string) string {
	t.Helper()
	if errObj, ok := resp["error"]; ok && errObj != nil {
		t.Fatalf("expected success, got error: %v", errObj)
	}
	res, _ := resp["result"].(map[string]any)
	v, _ := res[field].(string)
	return v
}

// nextUpdate 等待并取出一条指定 session 的 session/update。
func (c *testClient) nextUpdate(sessionID string, timeout time.Duration) map[string]any {
	c.t.Helper()
	m := c.notifs.pop(func(m map[string]any) bool {
		if method, _ := m["method"].(string); method != "session/update" {
			return false
		}
		params, _ := m["params"].(map[string]any)
		sid, _ := params["sessionId"].(string)
		return sid == sessionID
	}, timeout)
	if m == nil {
		c.t.Fatalf("timed out waiting for session/update for session %s", sessionID)
	}
	return m
}

func updateOf(t *testing.T, notif map[string]any) map[string]any {
	t.Helper()
	params, _ := notif["params"].(map[string]any)
	upd, _ := params["update"].(map[string]any)
	if upd == nil {
		t.Fatalf("session/update without update object: %v", notif)
	}
	return upd
}

// nextServerRequest 等待适配器发往客户端的一条请求。
func (c *testClient) nextServerRequest(method string, timeout time.Duration) map[string]any {
	c.t.Helper()
	m := c.srvReqs.pop(func(m map[string]any) bool {
		mm, _ := m["method"].(string)
		return mm == method
	}, timeout)
	if m == nil {
		c.t.Fatalf("timed out waiting for server request %s (pending: %v)", method, c.srvReqs.snapshot())
	}
	return m
}

func (c *testClient) respond(id any, result any) {
	c.t.Helper()
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	if err != nil {
		c.t.Fatalf("marshal response: %v", err)
	}
	c.writeRaw(string(line))
}

func (c *testClient) respondError(id any, code int, message string) {
	c.t.Helper()
	line, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": message},
	})
	if err != nil {
		c.t.Fatalf("marshal error response: %v", err)
	}
	c.writeRaw(string(line))
}

func (c *testClient) initialize(caps map[string]any) map[string]any {
	c.t.Helper()
	params := map[string]any{"protocolVersion": ProtocolVersion}
	if caps != nil {
		params["clientCapabilities"] = caps
	}
	return c.callResult("initialize", params)
}

// newSession 创建会话并吃掉随后的 available_commands_update。
func (c *testClient) newSession(cwd string) string {
	c.t.Helper()
	res := c.callResult("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	sid, _ := res["sessionId"].(string)
	if sid == "" {
		c.t.Fatalf("session/new returned empty sessionId: %v", res)
	}
	notif := c.nextUpdate(sid, 2*time.Second)
	if upd := updateOf(c.t, notif); upd["sessionUpdate"] != "available_commands_update" {
		c.t.Fatalf("expected available_commands_update after session/new, got %v", upd)
	}
	return sid
}

// ─── 发布/事件构造辅助 ───────────────────────────────────────────────────────

func emitContent(sessionID string, runID, content string) *events.ContentChunk {
	return &events.ContentChunk{RunId: runID, Content: content, EventType: events.ContentChunkType, Timestamp: time.Now()}
}

func emitAgentStart(sessionID, runID string, contextWindow int64) *events.AgentStart {
	return &events.AgentStart{RunId: runID, ContextWindow: contextWindow, EventType: events.AgentStartType, Timestamp: time.Now()}
}

func finishReason(s string) core.FinishReason { return core.FinishReason(s) }

func emitAgentEnd(runID string, reason string, errMsg, errKind string) *events.AgentEnd {
	return &events.AgentEnd{
		RunId:        runID,
		FinishReason: finishReason(reason),
		Error:        errMsg,
		ErrorKind:    errKind,
		EventType:    events.AgentEndType,
		Timestamp:    time.Now(),
	}
}

// ─── 通用测试场景辅助 ─────────────────────────────────────────────────────────

func defaultNewSessionHandler(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
	if typ == "new_session" {
		id, _ := payload["id"].(string)
		ws, _ := payload["workspace"].(string)
		b, _ := json.Marshal(map[string]any{"session_id": id, "workspace": ws})
		return b, "", nil
	}
	return json.RawMessage(`{}`), "", nil
}

// startSessionServer 起一个 server、initialize、session/new，返回 (client, bridge, sessionID, resolvedCwd)。
func startSessionServer(t *testing.T, opts ...Option) (*testClient, *fakeBridge, string, string) {
	t.Helper()
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb, opts...)
	c.initialize(nil)
	raw := t.TempDir()
	resolved, rerr := normalizeCwd(raw)
	if rerr != nil {
		t.Fatalf("normalize temp dir: %v", rerr.Message)
	}
	sid := c.newSession(raw)
	return c, fb, sid, resolved
}

func promptParams(sessionID, text string) map[string]any {
	return map[string]any{
		"sessionId": sessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": text}},
	}
}

func mustMap(t *testing.T, v any, what string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s: expected object, got %T (%v)", what, v, v)
	}
	return m
}

func mustSlice(t *testing.T, v any, what string) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("%s: expected array, got %T (%v)", what, v, v)
	}
	return s
}

func mustString(t *testing.T, v any, what string) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("%s: expected string, got %T (%v)", what, v, v)
	}
	return s
}

func mustBool(t *testing.T, v any, what string) bool {
	t.Helper()
	b, ok := v.(bool)
	if !ok {
		t.Fatalf("%s: expected bool, got %T (%v)", what, v, v)
	}
	return b
}

func mustFloat(t *testing.T, v any, what string) float64 {
	t.Helper()
	f, ok := v.(float64)
	if !ok {
		t.Fatalf("%s: expected number, got %T (%v)", what, v, v)
	}
	return f
}
