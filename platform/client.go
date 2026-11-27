package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"nhooyr.io/websocket"
)

// 保活：每 HeartbeatInterval 发一次 ping，HeartbeatTimeout 内没 pong 就判定连接已死。
//
// 为什么必须有它：对端进程被冻住 / 网络静默中断时 TCP 不会立刻报错，读循环会一直挂在
// Read 上，UI 永远停在「连接中」。ping 超时后主动 Close，让 Run 的读循环醒来走重连。
const (
	HeartbeatInterval = 20 * time.Second
	HeartbeatTimeout  = 10 * time.Second
)

// ClientEvent 是客户端侧可观察事件：daemon 通知 + 连接状态。
// 与 Adapter 发往 Desktop 的 PlatformEvent 是两层东西（一个是传输层，一个是 UI 语义）。
type ClientEvent struct {
	Type   string          `json:"type"`
	Method string          `json:"method,omitempty"` // 通知的 method（"event" 或业务名）
	Raw    json.RawMessage `json:"raw,omitempty"`
	Err    error           `json:"-"`
}

// Options 是 Dial 的可选依赖。
type Options struct {
	// RuntimeDir 是随包的 Open Artifact runtime 目录（hello.runtime.dir）。
	RuntimeDir string
	// RuntimeVersion 是 runtime 版本，默认 0.17.0（只支持 0.17.x）。
	RuntimeVersion string
	// ReadLimit 覆盖单条消息上限，默认 ReadLimit（64MiB）。测试用。
	ReadLimit int64
	// ReverseTimeout 覆盖反向调用必须回包的时限，默认 ReverseCallTimeout（25s）。
	// 测试用：真实语义是「daemon 等不了更久」。
	ReverseTimeout time.Duration
	// HeartbeatInterval 覆盖保活 ping 的节拍，默认 HeartbeatInterval（20s）。测试用。
	HeartbeatInterval time.Duration
	// HeartbeatTimeout 覆盖等 pong 的时限，默认 HeartbeatTimeout（10s）。测试用。
	HeartbeatTimeout time.Duration

	// OnCall 处理 daemon 的反向调用（host.open/shell.event/wake.deliver）。
	OnCall func(ctx context.Context, method string, params json.RawMessage) (any, error)
	// OnEvent 收到通知/连接状态；不得阻塞（读循环在它返回前不会继续）。
	OnEvent func(ClientEvent)
	// OnReconnect 在每次 hello 成功后、读循环已就绪时调用：重连要在这里
	// 重新 attach 会话、重开 view（ticket 全部失效）。
	OnReconnect func(ctx context.Context) error

	// ProducedPath 是 produced.jsonl 的路径（工具发布产物后记录）。
	// 空 = 只记内存（测试/降级）。
	ProducedPath string
}

// clientHandlers 是一组可替换的回调（Dial 之后由 Attach/SetHandlers 安装）。
type clientHandlers struct {
	onCall      func(ctx context.Context, method string, params json.RawMessage) (any, error)
	onEvent     func(ClientEvent)
	onReconnect func(ctx context.Context) error
}

// Client 是 daemon Harness API 的 WebSocket JSON-RPC 客户端。
type Client struct {
	home           string
	runtimeDir     string
	runtimeVersion string
	readLimit      int64
	reverseTimeout time.Duration
	heartbeatEvery time.Duration
	heartbeatLimit time.Duration
	pings          atomic.Uint64

	connMu sync.RWMutex
	conn   *websocket.Conn

	// writeMu 串行化写入：nhooyr 的 *Conn 只允许一个并发写者。
	writeMu sync.Mutex

	pending sync.Map // string -> chan *rpcMessage
	seq     atomic.Uint64

	// done 在连接关闭时 close：在飞的 Call 立即返回 PLATFORM_DOWN，
	// 而不是等自己的 30s 超时。
	doneMu sync.Mutex
	done   chan struct{}

	featuresMu sync.RWMutex
	features   map[string]bool

	hmu sync.RWMutex
	h   clientHandlers

	catalog  *Catalog
	produced *ProducedLog

	closed atomic.Bool
}

// Dial 读 `<home>/daemon.json`、建连、同步完成 hello。
//
// 返回成功只代表「握手完成」；要收通知/反向调用必须启动 Run。
func Dial(ctx context.Context, home string, opts Options) (*Client, error) {
	c := newClient(home, opts)
	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

func newClient(home string, opts Options) *Client {
	version := opts.RuntimeVersion
	if version == "" {
		version = "0.17.0"
	}
	limit := opts.ReadLimit
	if limit <= 0 {
		limit = ReadLimit
	}
	reverse := opts.ReverseTimeout
	if reverse <= 0 {
		reverse = ReverseCallTimeout
	}
	heartbeat := opts.HeartbeatInterval
	if heartbeat <= 0 {
		heartbeat = HeartbeatInterval
	}
	heartbeatLimit := opts.HeartbeatTimeout
	if heartbeatLimit <= 0 {
		heartbeatLimit = HeartbeatTimeout
	}
	return &Client{
		home:           home,
		runtimeDir:     opts.RuntimeDir,
		runtimeVersion: version,
		readLimit:      limit,
		reverseTimeout: reverse,
		heartbeatEvery: heartbeat,
		heartbeatLimit: heartbeatLimit,
		done:           make(chan struct{}),
		features:       map[string]bool{},
		h: clientHandlers{
			onCall:      opts.OnCall,
			onEvent:     opts.OnEvent,
			onReconnect: opts.OnReconnect,
		},
		catalog:  NewCatalog(),
		produced: NewProducedLog(opts.ProducedPath),
	}
}

// SetHandlers 安装/替换回调。Dial 之后、Run 之前调用（也可以中途替换：
// 读循环每次回调都取当前快照，不会与安装并发读到半个集合）。
//
// 为什么需要它：Adapter 需要 Client 才能发 shell.command，而 Client 的 OnCall
// 又指向 Adapter —— 先 Dial、再 NewAdapter、再 SetHandlers 解掉这个循环。
func (c *Client) SetHandlers(
	onCall func(ctx context.Context, method string, params json.RawMessage) (any, error),
	onEvent func(ClientEvent),
	onReconnect func(ctx context.Context) error,
) {
	c.hmu.Lock()
	c.h = clientHandlers{onCall: onCall, onEvent: onEvent, onReconnect: onReconnect}
	c.hmu.Unlock()
}

// Attach 把 Adapter 的三个回调一次装好（等价于 SetHandlers(Handle, HandleClientEvent, Reconnected)）。
func (c *Client) Attach(a *Adapter) {
	if a == nil {
		return
	}
	c.SetHandlers(a.Handle, a.HandleClientEvent, a.Reconnected)
}

func (c *Client) handlers() clientHandlers {
	c.hmu.RLock()
	defer c.hmu.RUnlock()
	return c.h
}

// Home 返回 Open Artifact home（`daemon.json` 所在目录）。
func (c *Client) Home() string { return c.home }

// Catalog 返回 tools.list 缓存（Play 侧工具注册读它）。
func (c *Client) Catalog() *Catalog { return c.catalog }

// Produced 返回 produced 记录器（工具 publish 后写）。
func (c *Client) Produced() *ProducedLog { return c.produced }

// Feature 判断 daemon 是否在 hello 里声明了某能力。
func (c *Client) Feature(name string) bool {
	c.featuresMu.RLock()
	defer c.featuresMu.RUnlock()
	return c.features[name]
}

func (c *Client) setFeatures(list []string) {
	c.featuresMu.Lock()
	defer c.featuresMu.Unlock()
	for _, f := range list {
		if f != "" {
			c.features[f] = true
		}
	}
}

// ---------------- 连接 ----------------

func (c *Client) currentConn() *websocket.Conn {
	c.connMu.RLock()
	defer c.connMu.RUnlock()
	return c.conn
}

func (c *Client) setConn(conn *websocket.Conn) {
	c.connMu.Lock()
	defer c.connMu.Unlock()
	c.conn = conn
}

func (c *Client) currentDone() <-chan struct{} {
	c.doneMu.Lock()
	defer c.doneMu.Unlock()
	return c.done
}

func (c *Client) resetDone() {
	c.doneMu.Lock()
	defer c.doneMu.Unlock()
	c.done = make(chan struct{})
}

// markDown 关闭当前 done：所有在飞的 Call 立刻返回 PLATFORM_DOWN。
func (c *Client) markDown() {
	c.doneMu.Lock()
	defer c.doneMu.Unlock()
	if c.done == nil {
		return
	}
	select {
	case <-c.done:
	default:
		close(c.done)
	}
}

// connect 重新读 daemon.json（端口/token 可能变）、拨号、同步 hello。
func (c *Client) connect(ctx context.Context) error {
	c.resetDone()

	state, err := ReadDaemonFile(c.home)
	if err != nil {
		return err
	}
	url := daemonURL(state.Port)

	dialCtx, cancel := context.WithTimeout(ctx, HelloTimeout)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, url, &websocket.DialOptions{
		Subprotocols: []string{Subprotocol},
	})
	if err != nil {
		if errorMentionsAuth(err) {
			return WrapError(CodeAuth, "daemon rejected the connection", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return WrapError(CodeDown, "dial "+url, err)
	}
	conn.SetReadLimit(c.readLimit)
	c.setConn(conn)

	var hello HelloResult
	helloCtx, helloCancel := context.WithTimeout(ctx, HelloTimeout)
	defer helloCancel()
	if err := c.callOnce(helloCtx, conn, "hello", c.helloParams(state.Token), &hello); err != nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "hello")
		c.setConn(nil)
		return err
	}
	if hello.Protocol != ProtocolVersion {
		_ = conn.Close(websocket.StatusPolicyViolation, "protocol")
		c.setConn(nil)
		return &Error{
			Code: CodeUnsupported,
			Msg:  fmt.Sprintf("daemon protocol %d, want %d", hello.Protocol, ProtocolVersion),
			Fix:  "升级 HAI App（runtime 只支持 0.17.x 协议）",
		}
	}
	c.setFeatures(hello.Features)
	return nil
}

func (c *Client) helloParams(token string) HelloParams {
	return HelloParams{
		Harness:   HarnessName,
		Token:     token,
		Protocols: ProtocolRange{Min: ProtocolVersion, Max: ProtocolVersion},
		Caps:      DefaultCaps(),
		Profile:   DefaultProfile(),
		Runtime: &HarnessRuntime{
			Dir:     c.runtimeDir,
			Version: c.runtimeVersion,
			Update:  "bundled",
		},
	}
}

// DefaultCaps 是 hello 的 caps（P0_IMPL §4.2）。
func DefaultCaps() AdapterCaps {
	return AdapterCaps{
		AgentName: "HAI",
		Tools:     "native",
		Wake:      &WakeCaps{Resume: true},
		Open:      &OpenCaps{Embed: "view", Origins: []string{}, Remote: RemoteAsk},
		Library:   "own",
	}
}

// DefaultProfile 是 hello 的 profile（P0_IMPL §4.2）。
func DefaultProfile() Profile {
	return Profile{
		Title:     "HAI",
		AgentName: "HAI",
		Level:     "L3",
		Entry:     "harness-api",
		Wake:      []string{"live", "inbox"},
		Policy:    ProfilePolicy{Artifacts: "home", Offer: "asked", Reuse: "workspace"},
		ToolNames: map[string]string{
			"Artifact":         "Artifact",
			"ArtifactData":     "ArtifactData",
			"ArtifactComments": "ArtifactComments",
		},
	}
}

// ---------------- 读循环 ----------------

// Run 是长期运行循环：起读循环 → 刷新 tools.list → onReconnect；
// 断开后退避重连（250ms → 5s + jitter）。ctx 取消后返回 ctx.Err()。
func (c *Client) Run(ctx context.Context) error {
	backoff := initialBackoff()
	establishedAt := time.Time{}
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.closed.Load() {
			return nil
		}

		if c.currentConn() == nil {
			if err := c.connect(ctx); err != nil {
				c.markDown()
				c.emit(ClientEvent{Type: ClientEventDisconnected, Err: err})
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if !sleepCtx(ctx, jitter(backoff)) {
					return ctx.Err()
				}
				backoff = nextBackoff(backoff)
				continue
			}
			backoff = initialBackoff()
		}

		conn := c.currentConn()
		if conn == nil {
			// 理论上不可达（connect 成功即设置 conn）；防御成一次退避。
			if !sleepCtx(ctx, jitter(backoff)) {
				return ctx.Err()
			}
			backoff = nextBackoff(backoff)
			continue
		}

		establishedAt = time.Now()
		// 先起读循环：onReconnect / tools.list 的响应才有人收；ping 的 pong 也靠它读。
		readErr := make(chan error, 1)
		go func() {
			err := c.readLoop(ctx, conn)
			// 先 markDown 再上报：Run 此时可能正卡在 catalog.Refresh / onReconnect 的
			// Call 上，不关 done 的话它们要等满调用超时（30s）才发现连接已经没了。
			c.markDown()
			readErr <- err
		}()
		hbCtx, stopHeartbeat := context.WithCancel(ctx)
		go c.heartbeat(hbCtx, conn)

		c.emit(ClientEvent{Type: ClientEventConnected})
		if err := c.catalog.Refresh(ctx, c); err != nil {
			c.emit(ClientEvent{Type: ClientEventError, Err: err})
		}
		if onReconnect := c.handlers().onReconnect; onReconnect != nil {
			if err := onReconnect(ctx); err != nil {
				c.emit(ClientEvent{Type: ClientEventError, Err: err})
			}
		}

		err := <-readErr
		stopHeartbeat()
		c.setConn(nil)
		c.markDown()
		c.emit(ClientEvent{Type: ClientEventDisconnected, Err: err})
		if c.closed.Load() {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c.pending.Range(func(k, _ any) bool { c.pending.Delete(k); return true })

		// 连上就断（daemon 崩溃循环）时把退避拉长，避免 250ms 的热循环。
		wait := backoff
		if time.Since(establishedAt) < time.Second {
			wait = nextBackoff(backoff)
			backoff = wait
		}
		if !sleepCtx(ctx, jitter(wait)) {
			return ctx.Err()
		}
	}
}

func (c *Client) readLoop(ctx context.Context, conn *websocket.Conn) error {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return err
		}
		var m rpcMessage
		if err := json.Unmarshal(data, &m); err != nil {
			c.emit(ClientEvent{Type: ClientEventProtocolErr, Raw: data, Err: err})
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) == 0:
			// 通知：文档里是 method:"event" + params.type；也接受业务名直接做 method。
			c.emit(ClientEvent{Type: ClientEventNotification, Method: m.Method, Raw: m.Params})
		case m.Method != "" && len(m.ID) > 0:
			// daemon 的反向调用：必须在 25s 内回包。
			go c.serveCall(ctx, m)
		case len(m.ID) > 0:
			if v, ok := c.pending.Load(string(m.ID)); ok {
				if ch, ok := v.(chan *rpcMessage); ok {
					select {
					case ch <- &m:
					default: // 重复回包：丢后来的，保留第一个（先到先得）
					}
				}
			}
		default:
			// 未知通知（无 method 无 id）：按协议错误上报，但不中断连接。
			c.emit(ClientEvent{Type: ClientEventProtocolErr, Raw: data})
		}
	}
}

func (c *Client) serveCall(ctx context.Context, m rpcMessage) {
	callCtx, cancel := context.WithTimeout(ctx, c.reverseTimeout)
	defer cancel()

	var (
		result any
		err    error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("reverse call %s panicked: %v", m.Method, r)
			}
		}()
		onCall := c.handlers().onCall
		if onCall == nil {
			err = &Error{Code: CodeUnsupported, Msg: m.Method}
			return
		}
		result, err = onCall(callCtx, m.Method, m.Params)
	}()

	resp := rpcMessage{JSONRPC: rpcVersion, ID: m.ID}
	if err != nil {
		resp.Error = asRPCError(err)
	} else {
		b, mErr := json.Marshal(result)
		if mErr != nil {
			resp.Error = asRPCError(WrapError(CodeUnknown, "marshal reverse result", mErr))
		} else {
			resp.Result = b
		}
	}
	// 回包用独立 ctx：handler 的 25s 已到点时也必须把错误回出去。
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	if werr := c.write(wctx, resp); werr != nil {
		c.emit(ClientEvent{Type: ClientEventError, Err: werr})
	}
}

// ---------------- 请求 ----------------

// Call 发一条 JSON-RPC 请求并等回包（默认 30s；tools.call 用 CallWithTimeout）。
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	return c.CallWithTimeout(ctx, CallTimeout, method, params, out)
}

// CallWithTimeout 与 Call 相同，但可指定单次超时（tools.call 120s、view.open 10s）。
func (c *Client) CallWithTimeout(ctx context.Context, timeout time.Duration, method string, params any, out any) error {
	raw, err := marshalParams(params)
	if err != nil {
		return WrapError(CodeInvalidArg, "marshal params for "+method, err)
	}
	// pending 的键是**带引号的原始 id**（"h1"）：读循环拿到的是 json.RawMessage，
	// 用它直接查表，不做解码/归一化。
	id := json.RawMessage(strconv.Quote("h" + strconv.FormatUint(c.seq.Add(1), 10)))
	ch := make(chan *rpcMessage, 1)
	c.pending.Store(string(id), ch)
	defer c.pending.Delete(string(id))

	msg := rpcMessage{JSONRPC: rpcVersion, ID: id, Method: method, Params: raw}
	if err := c.write(ctx, msg); err != nil {
		return err
	}

	done := c.currentDone()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		if r.Error != nil {
			return rpcToError(r.Error)
		}
		if out == nil {
			return nil
		}
		if len(r.Result) == 0 {
			return nil
		}
		if err := json.Unmarshal(r.Result, out); err != nil {
			return WrapError(CodeUnknown, "decode "+method+" result", err)
		}
		return nil
	case <-done:
		return &Error{Code: CodeDown, Msg: "connection closed"}
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return &Error{Code: CodeTimeout, Msg: method + " timed out after " + timeout.String()}
	}
}

// Notify 发一条通知（无 id、不等回包）。写失败 = PLATFORM_DOWN。
func (c *Client) Notify(ctx context.Context, method string, params any) error {
	raw, err := marshalParams(params)
	if err != nil {
		return WrapError(CodeInvalidArg, "marshal params for "+method, err)
	}
	return c.write(ctx, rpcMessage{JSONRPC: rpcVersion, Method: method, Params: raw})
}

// callOnce 只读一条匹配 id 的回包：给 hello 用（此时还没有读循环）。
//
// 期间到达的其它消息（通知/反向调用）会被丢弃 —— hello 是建连的第一条，
// daemon 在这之前不会向我们发命令。
func (c *Client) callOnce(ctx context.Context, conn *websocket.Conn, method string, params any, out any) error {
	raw, err := marshalParams(params)
	if err != nil {
		return WrapError(CodeInvalidArg, "marshal params for "+method, err)
	}
	id := json.RawMessage(strconv.Quote("h" + strconv.FormatUint(c.seq.Add(1), 10)))
	msg := rpcMessage{JSONRPC: rpcVersion, ID: id, Method: method, Params: raw}
	if err := c.write(ctx, msg); err != nil {
		return err
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			return WrapError(CodeDown, method+": connection failed", err)
		}
		var m rpcMessage
		if err := json.Unmarshal(data, &m); err != nil {
			continue
		}
		if string(m.ID) != string(id) {
			continue
		}
		if m.Error != nil {
			if errorMentionsAuth(rpcToError(m.Error)) {
				return &Error{Code: CodeAuth, Msg: rpcToError(m.Error).Msg, Fix: "daemon token 不匹配（daemon.json 已过期），重启 daemon"}
			}
			return rpcToError(m.Error)
		}
		if out == nil || len(m.Result) == 0 {
			return nil
		}
		if err := json.Unmarshal(m.Result, out); err != nil {
			return WrapError(CodeUnknown, "decode "+method+" result", err)
		}
		return nil
	}
}

// write 是唯一的写出口：加锁 + 检查连接。
func (c *Client) write(ctx context.Context, m rpcMessage) error {
	b, err := json.Marshal(m)
	if err != nil {
		return WrapError(CodeUnknown, "marshal rpc message", err)
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	conn := c.currentConn()
	if conn == nil {
		return &Error{Code: CodeDown, Msg: "not connected"}
	}
	if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
		return WrapError(CodeDown, "write", err)
	}
	return nil
}

// heartbeat 定期 ping：正常时不打扰读循环，超时则关连接逼 Run 重连。
func (c *Client) heartbeat(ctx context.Context, conn *websocket.Conn) {
	t := time.NewTicker(c.heartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, c.heartbeatLimit)
			err := conn.Ping(pctx)
			cancel()
			if err == nil {
				c.pings.Add(1)
				continue
			}
			if ctx.Err() != nil {
				return
			}
			c.emit(ClientEvent{Type: ClientEventError, Err: WrapError(CodeTimeout, "heartbeat", err)})
			// 半开连接不会自己给 readLoop 一个错误：直接断 TCP（不做关闭握手，对端
			// 可能已经冻住），readLoop 立刻醒，Run 进入重连。
			_ = conn.CloseNow()
			return
		}
	}
}

// Close 关闭连接并让 Run 退出（不再重连）。
func (c *Client) Close() error {
	c.closed.Store(true)
	c.markDown()
	conn := c.currentConn()
	c.setConn(nil)
	if conn == nil {
		return nil
	}
	err := conn.Close(websocket.StatusNormalClosure, "harness closing")
	if err != nil && errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

func (c *Client) emit(ev ClientEvent) {
	if onEvent := c.handlers().onEvent; onEvent != nil {
		onEvent(ev)
	}
}

func marshalParams(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(v)
}

// ---------------- daemon.json ----------------

// daemonURL 是 Harness WebSocket 地址（loopback，token 走 hello）。
func daemonURL(port int) string {
	return fmt.Sprintf("ws://127.0.0.1:%d%s", port, wsPath)
}

// ParseDaemonFile 解析并校验 daemon.json（与 Electron supervisor 同一套规则）。
func ParseDaemonFile(raw []byte) (DaemonFile, error) {
	var d DaemonFile
	if err := json.Unmarshal(raw, &d); err != nil {
		return DaemonFile{}, WrapError(CodeDown, "daemon.json is not valid JSON", err)
	}
	if d.Port <= 0 || d.Port > 65535 {
		return DaemonFile{}, &Error{Code: CodeDown, Msg: "daemon.json: port out of range", Fix: "删除 daemon.json 后重启 Open Artifact"}
	}
	if len(d.Token) < 16 {
		return DaemonFile{}, &Error{Code: CodeDown, Msg: "daemon.json: token missing or too short", Fix: "删除 daemon.json 后重启 Open Artifact"}
	}
	return d, nil
}

// ReadDaemonFile 读 `<home>/daemon.json`。
//
// 文件不存在 = daemon 还没启动（PLATFORM_STARTING，supervisor 会重试）；
// 解析失败 = PLATFORM_DOWN（让人来修）。
func ReadDaemonFile(home string) (DaemonFile, error) {
	data, err := os.ReadFile(filepath.Join(home, "daemon.json"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DaemonFile{}, &Error{Code: CodeStarting, Msg: "daemon.json not found", Cause: err, Fix: "等待 Open Artifact 启动"}
		}
		return DaemonFile{}, WrapError(CodeDown, "read daemon.json", err)
	}
	return ParseDaemonFile(data)
}

// ---------------- 退避 ----------------

func initialBackoff() time.Duration { return 250 * time.Millisecond }

func nextBackoff(d time.Duration) time.Duration {
	const maxBackoff = 5 * time.Second
	d *= 2
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}

// jitter 返回 [d/2, d] 的随机值（避免所有客户端同时重连）。
func jitter(d time.Duration) time.Duration {
	if d <= 0 {
		return 0
	}
	half := d / 2
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
