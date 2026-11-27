package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nhooyr.io/websocket"
)

// ---------------- 假 daemon ----------------

// recordedMsg 是假 daemon 收到的一条客户端消息。
type recordedMsg struct {
	conn *websocket.Conn
	msg  rpcMessage
}

// testDaemon 是 httptest + nhooyr websocket 的假 Open Artifact daemon。
//
// 读循环只做三件事：回 hello、记录消息、按 respond 回请求。测试要发反向调用
// 必须从测试 goroutine 走 sendRequest —— 在 respond 里等回包会自锁。
type testDaemon struct {
	t     *testing.T
	srv   *httptest.Server
	token string

	// helloFn/respond 可在 start 之前设置。
	helloFn func(m rpcMessage) (any, *rpcError)
	respond func(ctx context.Context, m rpcMessage) (any, *rpcError)
	tools   []ToolSpec

	mu           sync.Mutex
	writeMu      sync.Mutex
	conns        []*websocket.Conn
	hellos       []HelloParams
	subprotocols []string
	messages     []recordedMsg
	taken        map[int]bool
	helloCount   int
	reqSeq       atomic.Int64
}

// newTestDaemon 起一个假 daemon（t.Cleanup 会关连接与 server）。
func newTestDaemon(t *testing.T) *testDaemon {
	t.Helper()
	d := &testDaemon{t: t, token: "0123456789abcdef", taken: map[int]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc(wsPath, d.serveWS)
	d.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		d.closeConns()
		d.srv.Close()
	})
	return d
}

func (d *testDaemon) serveWS(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	d.subprotocols = append(d.subprotocols, r.Header.Get("Sec-WebSocket-Protocol"))
	d.mu.Unlock()

	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols:       []string{Subprotocol},
		InsecureSkipVerify: true,
	})
	if err != nil {
		d.t.Errorf("accept websocket: %v", err)
		return
	}
	defer conn.Close(websocket.StatusNormalClosure, "bye")
	d.mu.Lock()
	d.conns = append(d.conns, conn)
	d.mu.Unlock()

	ctx := context.Background()
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		var m rpcMessage
		if err := json.Unmarshal(data, &m); err != nil {
			d.t.Errorf("daemon got bad json: %v", err)
			continue
		}
		if m.Method == "hello" {
			var hp HelloParams
			_ = json.Unmarshal(m.Params, &hp)
			d.mu.Lock()
			d.hellos = append(d.hellos, hp)
			d.helloCount++
			d.mu.Unlock()

			var (
				result any = HelloResult{Protocol: ProtocolVersion}
				rerr   *rpcError
			)
			if d.helloFn != nil {
				result, rerr = d.helloFn(m)
			}
			d.respondTo(conn, m.ID, result, rerr)
			continue
		}

		d.record(conn, m)
		if m.Method == "" || len(m.ID) == 0 {
			continue
		}
		var (
			result any = map[string]any{"ok": true, "method": m.Method}
			rerr   *rpcError
		)
		if m.Method == "tools.list" {
			d.mu.Lock()
			specs := append([]ToolSpec(nil), d.tools...)
			d.mu.Unlock()
			result = ToolsListResult{Tools: specs}
		} else if d.respond != nil {
			result, rerr = d.respond(ctx, m)
		}
		d.respondTo(conn, m.ID, result, rerr)
	}
}

func (d *testDaemon) respondTo(conn *websocket.Conn, id json.RawMessage, result any, rerr *rpcError) {
	resp := rpcMessage{JSONRPC: rpcVersion, ID: id}
	if rerr != nil {
		resp.Error = rerr
	} else if result == nil {
		resp.Result = json.RawMessage("{}")
	} else {
		b, err := json.Marshal(result)
		if err != nil {
			d.t.Errorf("marshal daemon result: %v", err)
			return
		}
		resp.Result = b
	}
	d.write(conn, resp)
}

func (d *testDaemon) write(conn *websocket.Conn, m rpcMessage) {
	b, err := json.Marshal(m)
	if err != nil {
		d.t.Errorf("marshal daemon message: %v", err)
		return
	}
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		// 连接已被另一端关闭：测试里常见（重连/断线用例），不当失败。
		d.t.Logf("daemon write: %v", err)
	}
}

func (d *testDaemon) record(conn *websocket.Conn, m rpcMessage) {
	d.mu.Lock()
	d.messages = append(d.messages, recordedMsg{conn: conn, msg: m})
	d.mu.Unlock()
}

// waitMessage 返回第一份匹配且未被取用的消息。
func (d *testDaemon) waitMessage(desc string, timeout time.Duration, match func(rpcMessage) bool) (rpcMessage, *websocket.Conn) {
	d.t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		d.mu.Lock()
		for i, rec := range d.messages {
			if d.taken[i] || !match(rec.msg) {
				continue
			}
			d.taken[i] = true
			d.mu.Unlock()
			return rec.msg, rec.conn
		}
		d.mu.Unlock()
		if time.Now().After(deadline) {
			d.t.Fatalf("timeout waiting for %s", desc)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (d *testDaemon) latestConn() *websocket.Conn {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.conns) == 0 {
		d.t.Fatal("daemon has no connection")
	}
	return d.conns[len(d.conns)-1]
}

// sendRequest 从测试 goroutine 发一条反向调用，返回 ID（带引号，用于比较）。
func (d *testDaemon) sendRequest(method string, params any) json.RawMessage {
	d.t.Helper()
	id := fmt.Sprintf("d%d", d.reqSeq.Add(1))
	raw, err := json.Marshal(params)
	if err != nil {
		d.t.Fatalf("marshal %s params: %v", method, err)
	}
	d.write(d.latestConn(), rpcMessage{
		JSONRPC: rpcVersion,
		ID:      json.RawMessage(strconv.Quote(id)),
		Method:  method,
		Params:  raw,
	})
	return json.RawMessage(strconv.Quote(id))
}

func (d *testDaemon) waitReply(id json.RawMessage, timeout time.Duration) rpcMessage {
	d.t.Helper()
	m, _ := d.waitMessage("reply "+string(id), timeout, func(m rpcMessage) bool {
		return m.Method == "" && string(m.ID) == string(id)
	})
	return m
}

// setTools 替换 tools.list 的回包（测试里随时改，读循环会安全地取快照）。
func (d *testDaemon) setTools(specs []ToolSpec) {
	d.mu.Lock()
	d.tools = specs
	d.mu.Unlock()
}

func (d *testDaemon) hellosSnapshot() []HelloParams {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]HelloParams(nil), d.hellos...)
}

func (d *testDaemon) helloTotal() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.helloCount
}

func (d *testDaemon) closeConns() {
	d.mu.Lock()
	conns := append([]*websocket.Conn(nil), d.conns...)
	d.mu.Unlock()
	for _, c := range conns {
		_ = c.Close(websocket.StatusNormalClosure, "test closing")
	}
}

func (d *testDaemon) port() int {
	d.t.Helper()
	u, err := url.Parse(d.srv.URL)
	if err != nil {
		d.t.Fatalf("parse httptest url: %v", err)
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		d.t.Fatalf("parse httptest port: %v", err)
	}
	return p
}

// newHome 建一个临时 OPEN_ARTIFACT_HOME，并写入 daemon.json。
func (d *testDaemon) newHome(version string) string {
	d.t.Helper()
	home := d.t.TempDir()
	writeDaemonFile(d.t, home, d.port(), d.token, version)
	return home
}

func writeDaemonFile(t *testing.T, home string, port int, token, version string) {
	t.Helper()
	d := DaemonFile{Port: port, Token: token, PID: os.Getpid(), Version: version}
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatalf("marshal daemon.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "daemon.json"), b, 0o600); err != nil {
		t.Fatalf("write daemon.json: %v", err)
	}
}

// dialTestClient 写入 daemon.json 并 Dial（不启动 Run）。
func (d *testDaemon) dialTestClient(opts Options) (*Client, string) {
	d.t.Helper()
	if opts.OnEvent != nil {
		// 保持原样
	}
	home := d.newHome("0.17.3")
	cl, err := Dial(context.Background(), home, opts)
	if err != nil {
		d.t.Fatalf("Dial: %v", err)
	}
	d.t.Cleanup(func() { _ = cl.Close() })
	return cl, home
}

// runTestClient Dial + Run，返回 ctx 取消（t.Cleanup）。
func (d *testDaemon) runTestClient(opts Options) (*Client, string) {
	d.t.Helper()
	cl, home := d.dialTestClient(opts)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- cl.Run(ctx) }()
	d.t.Cleanup(func() {
		cancel()
		_ = cl.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			d.t.Logf("Run did not exit within 3s")
		}
	})
	return cl, home
}

// ---------------- 测试 ----------------

func TestProtocolConstants(t *testing.T) {
	if CallTimeout != 30*time.Second {
		t.Fatalf("CallTimeout = %v, want 30s", CallTimeout)
	}
	if ReverseCallTimeout != 25*time.Second {
		t.Fatalf("ReverseCallTimeout = %v, want 25s", ReverseCallTimeout)
	}
	if ViewOpenTimeout != 10*time.Second {
		t.Fatalf("ViewOpenTimeout = %v, want 10s", ViewOpenTimeout)
	}
	if ToolCallTimeout != 120*time.Second {
		t.Fatalf("ToolCallTimeout = %v, want 120s", ToolCallTimeout)
	}
	if ReadLimit != 64<<20 {
		t.Fatalf("ReadLimit = %d, want 64MiB", ReadLimit)
	}
	cl := newClient(t.TempDir(), Options{})
	if cl.readLimit != 64<<20 {
		t.Fatalf("default read limit = %d, want 64MiB", cl.readLimit)
	}
	if cl.reverseTimeout != 25*time.Second {
		t.Fatalf("default reverse timeout = %v, want 25s", cl.reverseTimeout)
	}
}

func TestClientHelloAndCall(t *testing.T) {
	d := newTestDaemon(t)
	d.helloFn = func(rpcMessage) (any, *rpcError) {
		return HelloResult{Protocol: ProtocolVersion, Features: []string{"wake.resume"}}, nil
	}

	var events []ClientEvent
	var evMu sync.Mutex
	cl, _ := d.runTestClient(Options{
		RuntimeDir: "/tmp/oa-runtime",
		OnEvent: func(ev ClientEvent) {
			evMu.Lock()
			events = append(events, ev)
			evMu.Unlock()
		},
	})

	hellos := d.hellosSnapshot()
	if len(hellos) != 1 {
		t.Fatalf("hellos = %d, want 1", len(hellos))
	}
	h := hellos[0]
	if h.Harness != HarnessName {
		t.Errorf("hello.harness = %q, want %q", h.Harness, HarnessName)
	}
	if h.Token != d.token {
		t.Errorf("hello.token = %q, want daemon token", h.Token)
	}
	if h.Protocols != (ProtocolRange{Min: 1, Max: 1}) {
		t.Errorf("hello.protocols = %+v, want 1..1", h.Protocols)
	}
	if h.Caps.AgentName != "HAI" || h.Caps.Tools != "native" || h.Caps.Library != "own" {
		t.Errorf("hello.caps = %+v", h.Caps)
	}
	if h.Caps.Wake == nil || !h.Caps.Wake.Resume {
		t.Errorf("hello.caps.wake = %+v, want resume", h.Caps.Wake)
	}
	if h.Caps.Open == nil || h.Caps.Open.Embed != "view" || h.Caps.Open.Remote != "ask" || h.Caps.Open.Origins == nil {
		t.Errorf("hello.caps.open = %+v, want view/ask/[]", h.Caps.Open)
	}
	if h.Profile.Title != "HAI" || h.Profile.Level != "L3" || h.Profile.Entry != "harness-api" {
		t.Errorf("hello.profile = %+v", h.Profile)
	}
	if len(h.Profile.Wake) != 2 || h.Profile.ToolNames["Artifact"] != "Artifact" {
		t.Errorf("hello.profile wake/toolNames = %+v", h.Profile)
	}
	if h.Runtime == nil || h.Runtime.Dir != "/tmp/oa-runtime" || h.Runtime.Version != "0.17.0" || h.Runtime.Update != "bundled" {
		t.Errorf("hello.runtime = %+v", h.Runtime)
	}
	if !cl.Feature("wake.resume") {
		t.Error("hello features were not recorded")
	}

	// 请求/回包 + id 形状。
	var out struct {
		Method string `json:"method"`
	}
	if err := cl.Call(context.Background(), "echo", map[string]any{"a": 1}, &out); err != nil {
		t.Fatalf("Call echo: %v", err)
	}
	if out.Method != "echo" {
		t.Fatalf("echo result = %+v", out)
	}
	req, _ := d.waitMessage("echo request", 2*time.Second, func(m rpcMessage) bool { return m.Method == "echo" && len(m.ID) > 0 })
	if !strings.HasPrefix(string(req.ID), `"h`) {
		t.Fatalf("request id = %s, want quoted h<n>", req.ID)
	}
	// 子协议必须被客户端声明。
	d.mu.Lock()
	subs := append([]string(nil), d.subprotocols...)
	d.mu.Unlock()
	if len(subs) == 0 || !strings.Contains(subs[0], Subprotocol) {
		t.Fatalf("subprotocols offered = %v, want %q", subs, Subprotocol)
	}

	// Notify 没有 id。
	if err := cl.Notify(context.Background(), "view.context", map[string]any{"k": "v"}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	note, _ := d.waitMessage("notify", 2*time.Second, func(m rpcMessage) bool { return m.Method == "view.context" })
	if len(note.ID) != 0 {
		t.Fatalf("notification carried id %s", note.ID)
	}

	// 关闭后 Call 必须立即失败（不回到 30s 超时）。
	_ = cl.Close()
	err := cl.Call(context.Background(), "echo", nil, nil)
	if !IsCode(err, CodeDown) {
		t.Fatalf("Call after Close = %v, want PLATFORM_DOWN", err)
	}
}

func TestClientAttachAfterDial(t *testing.T) {
	// Dial 之后再装 handler（解掉 client↔adapter 的构造循环）。
	d := newTestDaemon(t)
	cl, _ := d.dialTestClient(Options{})
	views := NewViewRegistry()
	sink := &eventSink{}
	a := NewAdapter(AdapterOptions{Client: cl, Views: views, Emit: sink.emit})
	cl.Attach(a)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- cl.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = cl.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})

	id := d.sendRequest("host.open", HostOpenParams{
		URL: ArtifactKeyOf("art_1"), View: "v_1", EmbedURL: "http://t/e?t=1", Title: "T",
	})
	reply := d.waitReply(id, 5*time.Second)
	if reply.Error != nil {
		t.Fatalf("host.open reverse call failed: %+v", reply.Error)
	}
	var got HostOpenResult
	if err := json.Unmarshal(reply.Result, &got); err != nil || !got.Opened {
		t.Fatalf("host.open result = %s err=%v", reply.Result, err)
	}
	sink.wait(t, "open event", func(ev PlatformEvent) bool { return ev.Type == EventOpen && ev.ViewID == "v_1" })
}

func TestClientHelloErrorMapsCode(t *testing.T) {
	d := newTestDaemon(t)
	d.helloFn = func(rpcMessage) (any, *rpcError) {
		return nil, &rpcError{Code: rpcAppError, Message: "nope", Data: rpcErrorData{Code: string(CodeAuth), Message: "bad token"}}
	}
	home := d.newHome("0.17.3")
	_, err := Dial(context.Background(), home, Options{})
	if err == nil {
		t.Fatal("Dial succeeded with a failing hello")
	}
	if !IsCode(err, CodeAuth) {
		t.Fatalf("Dial error = %v (%s), want PLATFORM_AUTH", err, CodeOf(err))
	}
}

func TestClientHelloUnsupportedProtocol(t *testing.T) {
	d := newTestDaemon(t)
	d.helloFn = func(rpcMessage) (any, *rpcError) {
		return HelloResult{Protocol: 2}, nil
	}
	home := d.newHome("0.17.3")
	_, err := Dial(context.Background(), home, Options{})
	if !IsCode(err, CodeUnsupported) {
		t.Fatalf("Dial error = %v (%s), want PLATFORM_UNSUPPORTED", err, CodeOf(err))
	}
}

func TestClientMethodNotFoundMapsUnsupported(t *testing.T) {
	d := newTestDaemon(t)
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		if m.Method == "session.attach" {
			return nil, &rpcError{Code: rpcMethodNotFound, Message: "method not found"}
		}
		return map[string]any{"ok": true}, nil
	}
	cl, _ := d.runTestClient(Options{})
	err := cl.Call(context.Background(), "session.attach", map[string]any{"session": "s1"}, nil)
	if !IsCode(err, CodeUnsupported) {
		t.Fatalf("Call error = %v (%s), want PLATFORM_UNSUPPORTED", err, CodeOf(err))
	}
}

func TestClientConcurrentCallsKeepIds(t *testing.T) {
	d := newTestDaemon(t)
	d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		var in struct {
			N int `json:"n"`
		}
		_ = json.Unmarshal(m.Params, &in)
		return map[string]any{"n": in.N}, nil
	}
	cl, _ := d.runTestClient(Options{})

	const n = 100
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			var out struct {
				N int `json:"n"`
			}
			if err := cl.Call(context.Background(), "echo", map[string]any{"n": i}, &out); err != nil {
				errs <- err
				return
			}
			if out.N != i {
				errs <- fmt.Errorf("call %d got n=%d", i, out.N)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent call: %v", err)
	}

	// 所有请求 id 唯一。
	d.mu.Lock()
	seen := map[string]int{}
	for _, rec := range d.messages {
		if rec.msg.Method == "echo" {
			seen[string(rec.msg.ID)]++
		}
	}
	d.mu.Unlock()
	if len(seen) < n {
		t.Fatalf("distinct echo ids = %d, want >= %d", len(seen), n)
	}
	for id, c := range seen {
		if c > 1 {
			t.Fatalf("id %s used %d times", id, c)
		}
	}
}

func TestClientReverseCall(t *testing.T) {
	d := newTestDaemon(t)
	type call struct {
		method string
		params json.RawMessage
	}
	calls := make(chan call, 4)
	cl, _ := d.runTestClient(Options{
		OnCall: func(_ context.Context, method string, params json.RawMessage) (any, error) {
			calls <- call{method: method, params: params}
			return HostOpenResult{Opened: true}, nil
		},
	})

	id := d.sendRequest("host.open", HostOpenParams{
		Session: "s1", URL: ArtifactKeyOf("art_abc"), View: "v1", EmbedURL: "http://127.0.0.1/e?t=1", Title: "T",
	})
	reply := d.waitReply(id, 5*time.Second)
	if reply.Error != nil {
		t.Fatalf("reverse call failed: %+v", reply.Error)
	}
	var got HostOpenResult
	if err := json.Unmarshal(reply.Result, &got); err != nil {
		t.Fatalf("decode reverse result: %v", err)
	}
	if !got.Opened {
		t.Fatalf("reverse result = %+v, want opened", got)
	}
	select {
	case c := <-calls:
		if c.method != "host.open" {
			t.Fatalf("onCall method = %q", c.method)
		}
		var p HostOpenParams
		if err := json.Unmarshal(c.params, &p); err != nil {
			t.Fatalf("onCall params: %v", err)
		}
		if p.Session != "s1" || p.View != "v1" {
			t.Fatalf("onCall params = %+v", p)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("onCall was not invoked")
	}
	_ = cl
}

func TestClientReverseCallErrorKeepsDataCode(t *testing.T) {
	d := newTestDaemon(t)
	_, _ = d.runTestClient(Options{
		OnCall: func(context.Context, string, json.RawMessage) (any, error) {
			return nil, &Error{Code: CodeInvalidArg, Msg: "bad url", Fix: "use a key"}
		},
	})
	id := d.sendRequest("host.open", map[string]any{"url": "nope"})
	reply := d.waitReply(id, 5*time.Second)
	if reply.Error == nil {
		t.Fatal("expected an error reply")
	}
	if reply.Error.Data.Code != string(CodeInvalidArg) {
		t.Fatalf("error data.code = %q, want %q", reply.Error.Data.Code, CodeInvalidArg)
	}
	if reply.Error.Data.Fix != "use a key" {
		t.Fatalf("error data.fix = %q", reply.Error.Data.Fix)
	}
}

func TestClientReverseCallTimeout(t *testing.T) {
	d := newTestDaemon(t)
	_, _ = d.runTestClient(Options{
		ReverseTimeout: 60 * time.Millisecond,
		OnCall: func(ctx context.Context, _ string, _ json.RawMessage) (any, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	id := d.sendRequest("host.open", map[string]any{"url": ArtifactKeyOf("art_x")})
	reply := d.waitReply(id, 5*time.Second)
	if reply.Error == nil {
		t.Fatal("expected a timeout error reply")
	}
	if reply.Error.Data.Code != string(CodeTimeout) {
		t.Fatalf("error data.code = %q, want %q", reply.Error.Data.Code, CodeTimeout)
	}
}

func TestClientReconnect(t *testing.T) {
	d := newTestDaemon(t)
	var reconnects atomic.Int32
	ready := make(chan struct{}, 4)
	cl, _ := d.runTestClient(Options{
		OnReconnect: func(context.Context) error {
			reconnects.Add(1)
			select {
			case ready <- struct{}{}:
			default:
			}
			return nil
		},
	})
	// 第一次连接就绪。
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Fatal("first onReconnect never ran")
	}

	d.closeConns()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatalf("client did not reconnect within 5s (hellos=%d)", d.helloTotal())
	}
	if got := d.helloTotal(); got < 2 {
		t.Fatalf("hello count = %d, want >= 2", got)
	}

	// 重连后请求仍然可用。
	deadline := time.Now().Add(3 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		err = cl.Call(context.Background(), "echo", nil, nil)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("Call after reconnect: %v", err)
	}
	if reconnects.Load() < 2 {
		t.Fatalf("onReconnect calls = %d, want >= 2", reconnects.Load())
	}
}

func TestClientReadLimitOverride(t *testing.T) {
	d := newTestDaemon(t)
	disconnected := make(chan ClientEvent, 4)
	d.runTestClient(Options{
		ReadLimit: 64 << 10, // 64KiB：小限制证明 SetReadLimit 生效
		OnEvent: func(ev ClientEvent) {
			if ev.Type == ClientEventDisconnected {
				select {
				case disconnected <- ev:
				default:
				}
			}
		},
	})
	// 超过限制的一条消息：读循环必须报错断开，而不是把 128KiB 收进内存。
	big := strings.Repeat("x", 128<<10)
	d.write(d.latestConn(), rpcMessage{JSONRPC: rpcVersion, Method: "event", Params: json.RawMessage(strconv.Quote(big))})
	select {
	case <-disconnected:
	case <-time.After(5 * time.Second):
		t.Fatal("oversize message did not kill the connection")
	}
}

func TestClientReadLimit64MiB(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates >64MiB")
	}
	d := newTestDaemon(t)
	disconnected := make(chan ClientEvent, 4)
	d.runTestClient(Options{
		OnEvent: func(ev ClientEvent) {
			if ev.Type == ClientEventDisconnected {
				select {
				case disconnected <- ev:
				default:
				}
			}
		},
	})
	// ReadLimit 是 64MiB：恰好多 1 字节就必须被拒。
	big := strings.Repeat("y", int(ReadLimit)+1)
	d.write(d.latestConn(), rpcMessage{JSONRPC: rpcVersion, Method: "event", Params: json.RawMessage(strconv.Quote(big))})
	select {
	case <-disconnected:
	case <-time.After(20 * time.Second):
		t.Fatal("message above 64MiB was not rejected")
	}
}

func TestReadDaemonFile(t *testing.T) {
	home := t.TempDir()
	_, err := ReadDaemonFile(home)
	if !IsCode(err, CodeStarting) {
		t.Fatalf("missing daemon.json = %v (%s), want PLATFORM_STARTING", err, CodeOf(err))
	}

	writeDaemonFile(t, home, 12345, "0123456789abcdef", "0.17.3")
	d, err := ReadDaemonFile(home)
	if err != nil {
		t.Fatalf("ReadDaemonFile: %v", err)
	}
	if d.Port != 12345 || d.Token != "0123456789abcdef" || d.Version != "0.17.3" {
		t.Fatalf("daemon file = %+v", d)
	}

	if err := os.WriteFile(filepath.Join(home, "daemon.json"), []byte(`{"port":0,"token":"short"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadDaemonFile(home); !IsCode(err, CodeDown) {
		t.Fatalf("bad daemon.json = %v (%s), want PLATFORM_DOWN", err, CodeOf(err))
	}
}

func TestHelloAcceptsDaemonVersionString(t *testing.T) {
	// 真机 0.17.0 发 `daemon:"0.17.0"`；这里钉住「字符串不能把 hello 解成 UNKNOWN」。
	var h HelloResult
	if err := json.Unmarshal([]byte(`{"protocol":1,"daemon":"0.17.0","features":["view.open"]}`), &h); err != nil {
		t.Fatalf("hello with string daemon: %v", err)
	}
	if h.Protocol != 1 || len(h.Features) != 1 || h.Daemon != "0.17.0" {
		t.Fatalf("hello = %+v", h)
	}
}

// ---------------- 保活 ----------------

// 正常连接：心跳按节拍拿到 pong，连接不被打断、也不该触发重连。
func TestClientHeartbeatKeepsConnection(t *testing.T) {
	d := newTestDaemon(t)
	cl, _ := d.runTestClient(Options{
		HeartbeatInterval: 20 * time.Millisecond,
		HeartbeatTimeout:  time.Second,
	})

	deadline := time.Now().Add(3 * time.Second)
	for cl.pings.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := cl.pings.Load(); got < 3 {
		t.Fatalf("heartbeat pings = %d, want >= 3（ping 没有真正拿到 pong）", got)
	}
	if err := cl.Call(context.Background(), "echo", nil, nil); err != nil {
		t.Fatalf("Call after heartbeats: %v", err)
	}
	if got := d.helloTotal(); got != 1 {
		t.Fatalf("hello count = %d, want 1（心跳不该触发重连）", got)
	}
}

// 半开连接：对端收下 hello 后不再读（进程被冻住的样子），心跳必须在
// HeartbeatTimeout 内发现并触发重连 —— 否则读循环永远挂着，UI 停在「连接中」。
func TestClientHeartbeatDetectsHalfOpen(t *testing.T) {
	var hellos atomic.Int32
	done := make(chan struct{})
	var mu sync.Mutex
	var conns []*websocket.Conn

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			Subprotocols:       []string{Subprotocol},
			InsecureSkipVerify: true,
		})
		if err != nil {
			return
		}
		mu.Lock()
		conns = append(conns, conn)
		mu.Unlock()

		// 只读一条 hello 并回包；之后**不读**，ping 就永远等不到 pong。
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var m rpcMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return
		}
		hellos.Add(1)
		body, _ := json.Marshal(HelloResult{Protocol: ProtocolVersion})
		resp, _ := json.Marshal(rpcMessage{JSONRPC: rpcVersion, ID: m.ID, Result: body})
		_ = conn.Write(r.Context(), websocket.MessageText, resp)
		<-done
		_ = conn.CloseNow()
	}))
	t.Cleanup(func() {
		close(done)
		mu.Lock()
		for _, c := range conns {
			_ = c.CloseNow()
		}
		mu.Unlock()
		srv.Close()
	})

	port := srv.Listener.Addr().(*net.TCPAddr).Port
	home := t.TempDir()
	writeDaemonFile(t, home, port, "0123456789abcdef", "0.17.3")

	cl, err := Dial(context.Background(), home, Options{
		HeartbeatInterval: 30 * time.Millisecond,
		HeartbeatTimeout:  50 * time.Millisecond,
		OnEvent: func(ev ClientEvent) {
			t.Logf("client event: %s err=%v", ev.Type, ev.Err)
		},
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = cl.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = cl.Close()
	})

	// 第二次 hello = 心跳发现半开连接后重连成功。
	deadline := time.Now().Add(5 * time.Second)
	for hellos.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := hellos.Load(); got < 2 {
		t.Fatalf("hello count = %d, want >= 2（半开连接没被心跳发现）", got)
	}
}
