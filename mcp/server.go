package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	gomcp "github.com/mark3labs/mcp-go/mcp"

	"github.com/seven7628/hai-harness/plugin/browser/trace"
)

// connectTimeout 单次连接上限（spawn 子进程 + 初始化协商）。超时标记 Error，
// 不阻塞会话构建（buildLoop 内 Tools() 受此约束）。
const connectTimeout = 15 * time.Second

// retryCooldown 连接失败后的冷却：窗口内 EnsureConnected 直接返回上次错误，
// 防止坏服务器在每次会话构建/重建时反复阻塞（thundering herd）。
const retryCooldown = 10 * time.Second

// ServerState 单服务器连接状态（UI 展示 + 调试）。
type ServerState int

const (
	StateIdle ServerState = iota // 未连接（尚未触发）
	StateConnected
	StateError
)

// ConnectPhase 连接过程阶段（P0 观测契约：回答「失败在哪一阶段」）。
type ConnectPhase string

const (
	PhaseIdle       ConnectPhase = "idle"
	PhaseSpawn      ConnectPhase = "spawn"
	PhaseInitialize ConnectPhase = "initialize"
	PhaseListTools  ConnectPhase = "list_tools"
	PhaseConnected  ConnectPhase = "connected"
	PhaseError      ConnectPhase = "error"
)

// Server 单个 MCP 服务器：持有 mcp-go 客户端，跨会话共享（每工作区一个 Manager）。
// 连接惰性：首次 Tools()/Status() 触发；成功后复用，断线由 Refresh 重连。
type Server struct {
	name string
	cfg  ServerConfig

	mu          sync.Mutex
	client      *mcpclient.Client
	tools       []Tool
	lastListAt  time.Time // 最近一次 tools/list 的时刻（TTL 兜底用）
	toolsDigest string    // 工具清单摘要（名称+描述+schema；观测用，不参与查找）
	refreshing  bool      // TTL 后台重拉在途（合并重复触发，避免每次 Tools() 起一个 goroutine）
	state       ServerState
	lastErr     error
	lastAttempt time.Time

	// onToolsChanged server 主动通知工具清单变化（notifications/tools/list_changed）时回调。
	// Manager 设置；bridge 用它触发 run 边界的工作区 loop 重建（下一次运行生效）。
	onToolsChanged func()

	// instructions initialize 返回的 server instructions（服务器自述的使用策略）。
	// 例：graft 返回 953 字符的「什么时候用哪个工具、别链式调用」。
	// 早期版本丢弃了它（if _, err := c.Initialize(...)）——模型只看到一堆同名工具，
	// 退化风险高。经 Manager.Instructions 汇总后可注入系统提示词。
	instructions string

	// —— P0 观测契约（§3.1）——
	phase       ConnectPhase
	lastSuccess time.Time
	lastDurMs   int64
	attempt     int
	errorCode   string

	// connecting 连接 single-flight：并发 EnsureConnected 只允许一个 goroutine dial，
	// 其余等待同一结果（防止页列表/截图/agent 工具各自 spawn 子进程）。
	connecting chan struct{}
	// closed Close 已调用（dial 完成后据此丢弃新 client，不复活已关闭 Server）。
	closed bool

	// ctx/cancel：Server 生命周期上下文（跨连接存活）。传输 Start 用此 ctx——
	// mcp-go Stdio 用 exec.CommandContext 把子进程绑到 Start 的 ctx，若绑到单次连接
	// 的超时 ctx，dial 返回 cancel 会杀掉子进程（transport closed）。请求（Initialize/
	// ListTools/CallTool）用调用方 ctx（请求级超时），与传输生命周期解耦。
	ctx    context.Context
	cancel context.CancelFunc

	// transportFor 测试注入：nil = 按 cfg 构建 stdio/http/sse 传输。
	// 返回的传输必须在每次调用时是全新的（in-process 传输单次绑定）。
	transportFor func(cfg ServerConfig) (transport.Interface, error)

	// httpProbe 远端传输的失败响应探测（status + 前 4 KiB 响应体）：mcp-go 把 401
	// 的响应体丢掉了，而服务端真正的原因（token 被撤销 / 未登录…）就在里面。
	// 每次 dial 换新；stdio 恒 nil。见 http_probe.go。
	httpProbe *httpStatusProbe
}

func newServer(name string, cfg ServerConfig, tr func(ServerConfig) (transport.Interface, error)) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{name: name, cfg: cfg, transportFor: tr, ctx: ctx, cancel: cancel}
}

// Name 服务器名（配置键，工具前缀的一部分）。
func (s *Server) Name() string { return s.name }

// Config 服务器配置的深拷贝（Args/Env 是 slice/map，浅拷贝会被调用方修改污染内部配置）。
func (s *Server) Config() ServerConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.cfg
	if cfg.Args != nil {
		cfg.Args = append([]string(nil), cfg.Args...)
	}
	if cfg.Env != nil {
		env := make(map[string]string, len(cfg.Env))
		for k, v := range cfg.Env {
			env[k] = v
		}
		cfg.Env = env
	}
	return cfg
}

// EnsureConnected 惰性连接（幂等）：已连接跳过；失败记录状态并返回错误。
// 失败后 retryCooldown 内直接返回缓存错误（不重连），窗口外或 Refresh 重试。
// single-flight：同一 Server 并发调用时只允许一个 goroutine dial，其余等待同一结果。
func (s *Server) EnsureConnected(ctx context.Context) error {
	s.mu.Lock()
	if s.state == StateConnected && s.client != nil {
		s.mu.Unlock()
		return nil
	}
	if s.state == StateError && s.lastErr != nil && time.Since(s.lastAttempt) < retryCooldown {
		err := s.lastErr
		s.mu.Unlock()
		return err
	}
	if s.connecting != nil {
		// 已有 goroutine 在建连：等待其结果
		wait := s.connecting
		s.mu.Unlock()
		<-wait
		s.mu.Lock()
		if s.state == StateConnected && s.client != nil {
			s.mu.Unlock()
			return nil
		}
		if s.lastErr != nil {
			err := s.lastErr
			s.mu.Unlock()
			return err
		}
		s.mu.Unlock()
		return fmt.Errorf("mcp %s: 连接未完成", s.name)
	}
	// 本 goroutine 负责建连
	done := make(chan struct{})
	s.connecting = done
	s.closed = false // 新一轮连接：Close 后的重连允许（Reset 语义）
	s.lastAttempt = time.Now()
	s.attempt++
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()

	start := time.Now()
	c, tools, err := s.dial(ctx)
	durMs := time.Since(start).Milliseconds()

	s.mu.Lock()
	s.lastDurMs = durMs
	// Close 可能已把 connecting 置 nil 并 close 了旧通道：只有当前仍指向本 done 才 close
	if s.connecting == done {
		close(done)
		s.connecting = nil
	}
	if err != nil {
		s.state = StateError
		s.lastErr = err
		s.phase = PhaseError
		s.errorCode = phaseErrorCode(err)
		s.mu.Unlock()
		return err
	}
	if s.closed {
		// Close 已发生：不复活连接（丢弃新 client，避免已关闭 Server 悬挂活 client）
		s.mu.Unlock()
		_ = c.Close()
		return fmt.Errorf("mcp %s: 连接已关闭", s.name)
	}
	s.client = c
	s.tools = tools
	s.state = StateConnected
	s.lastErr = nil
	s.phase = PhaseConnected
	s.errorCode = ""
	s.lastSuccess = time.Now()
	s.mu.Unlock()
	return nil
}

// phaseErrorCode 从连接错误映射结构化错误码（§2.2）。
func phaseErrorCode(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case containsAny(msg, "初始化", "initialize"):
		return "BROWSER_MCP_INITIALIZE_FAILED"
	case containsAny(msg, "列工具", "list tools", "ListTools"):
		return "BROWSER_MCP_LIST_TOOLS_FAILED"
	case containsAny(msg, "启动", "spawn", "transport", "closed"):
		return "BROWSER_MCP_CONNECT_TIMEOUT"
	default:
		return "BROWSER_MCP_DISCONNECTED"
	}
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(sub) > 0 && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// dial 建连 + 握手 + 拉取工具清单（每次调用创建新客户端；连接失败无泄漏）。
// 记录各阶段（spawn/initialize/list_tools），defer 保证错误也落到观测字段。
func (s *Server) dial(ctx context.Context) (*mcpclient.Client, []Tool, error) {
	s.setPhase(PhaseSpawn)
	var tr transport.Interface
	var err error
	if s.transportFor != nil {
		tr, err = s.transportFor(s.cfg)
	} else {
		tr, err = s.buildTransport()
	}
	if err != nil {
		return nil, nil, fmt.Errorf("mcp %s: 传输: %w", s.name, err)
	}
	c := mcpclient.NewClient(tr)
	// MCP 协议正门：server 可以在运行时增删工具（notifications/tools/list_changed）。
	// 此前完全不订阅 → 缓存停在连接时那一份，用户看到「明明有这个工具却找不到」。
	// handler 在客户端读循环里被调用：只做「起一个 goroutine」，不阻塞后续消息。
	c.OnNotification(func(n gomcp.JSONRPCNotification) {
		if n.Method == gomcp.MethodNotificationToolsListChanged {
			s.handleToolsListChanged()
		}
	})
	if err := c.Start(s.serverCtx()); err != nil { // 传输绑定 Server 生命周期 ctx（子进程不随请求超时被杀）
		_ = c.Close()
		return nil, nil, s.withHTTPHint(s.startError(err))
	}
	s.setPhase(PhaseInitialize)
	initReq := gomcp.InitializeRequest{}
	initReq.Params.ProtocolVersion = gomcp.LATEST_PROTOCOL_VERSION
	initReq.Params.ClientInfo = gomcp.Implementation{Name: "go-code", Version: "0.1.0"}
	if res, err := c.Initialize(ctx, initReq); err != nil {
		_ = c.Close()
		return nil, nil, s.withHTTPHint(fmt.Errorf("mcp %s: 初始化: %w", s.name, err))
	} else {
		// 收下 server instructions（可能是空串）：它是服务器对"什么时候用哪个工具"的
		// 自述策略，Claude Code / Codex 都会把它注入系统提示词。丢弃它 = 白白浪费
		// 第三方工具最重要的引导信息（graft 的 instructions 有 953 字符）。
		s.mu.Lock()
		s.instructions = strings.TrimSpace(res.Instructions)
		s.mu.Unlock()
	}
	s.setPhase(PhaseListTools)
	lr, err := c.ListTools(ctx, gomcp.ListToolsRequest{})
	if err != nil {
		_ = c.Close()
		return nil, nil, s.withHTTPHint(fmt.Errorf("mcp %s: 列工具: %w", s.name, err))
	}
	tools := make([]Tool, 0, len(lr.Tools))
	for _, t := range lr.Tools {
		tools = append(tools, newTool(s.name, t))
	}
	s.mu.Lock()
	s.lastListAt = time.Now()
	s.toolsDigest = digestTools(tools)
	s.mu.Unlock()
	return c, tools, nil
}

// mcpToolListTimeout 运行时 re-list 的单次上限（notifications / TTL 兜底都走它）。
const mcpToolListTimeout = 15 * time.Second

// SetOnToolsChanged 设置「server 通知工具清单变化」的回调（Manager 装配时调用）。
func (s *Server) SetOnToolsChanged(fn func()) {
	s.mu.Lock()
	s.onToolsChanged = fn
	s.mu.Unlock()
}

// handleToolsListChanged 收到 notifications/tools/list_changed：在既有连接上重拉清单，
// 成功后再回调宿主（重建 loop 是宿主的决定，mcp 包不碰会话）。
//
// 为什么起 goroutine：这个函数由客户端读循环同步调用，重拉 + 重建可能耗时；阻塞读循环
// 会让同一连接上的在途调用也卡住。
func (s *Server) handleToolsListChanged() {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), mcpToolListTimeout)
		defer cancel()
		s.mu.Lock()
		before := s.toolsDigest
		connected := s.client != nil && s.state == StateConnected
		s.mu.Unlock()
		if !connected {
			return // 还没连上/已关闭：EnsureConnected 会拉最新清单
		}
		ok, err := s.refreshTools(ctx)
		if err != nil || !ok {
			return // 保持旧清单：下一次 TTL / Tools() 还会再试，不把「刷新失败」变成空表
		}
		s.mu.Lock()
		changed := s.toolsDigest != before
		cb := s.onToolsChanged
		s.mu.Unlock()
		if changed && cb != nil {
			cb()
		}
	}()
}

// refreshTools 在**既有连接**上重新 tools/list（不重连），更新缓存与摘要。
// 返回值 performed 表示确实完成了一次 re-list（未连接/连接期间被换掉 = false）；
// err 非空时旧清单保持不变。调用方据 performed 区分「没做」与「做了但没变」。
func (s *Server) refreshTools(ctx context.Context) (bool, error) {
	s.mu.Lock()
	c := s.client
	if c == nil || s.state != StateConnected {
		s.mu.Unlock()
		return false, nil
	}
	s.mu.Unlock()

	lr, err := c.ListTools(ctx, gomcp.ListToolsRequest{})
	if err != nil {
		return false, err
	}
	tools := make([]Tool, 0, len(lr.Tools))
	for _, t := range lr.Tools {
		tools = append(tools, newTool(s.name, t))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.client != c || s.state != StateConnected {
		return false, nil // 期间被 Close/重连替换：丢掉这次结果，别把旧连接的工具写回去
	}
	s.tools = tools
	s.lastListAt = time.Now()
	s.toolsDigest = digestTools(tools)
	return true, nil
}

// kickStaleRefresh TTL 兜底：很多 server 不发 list_changed，长时间复用连接会让工具
// 清单停在首次连接那一刻。TTL 到期后**后台**在同一连接上重拉一次（失败保持旧表）。
//
// 为什么异步：本函数在 Manager.Tools（会话/loop 装配路径）里调用，同步等 tools/list
// 会把「打开会话」拖到 15s×服务器数。后台刷新在下一个 run 边界生效正好符合契约：
// 本次装配用旧表（running 的 run 本来就用旧 loop 快照），摘要变化时经 onToolsChanged
// 触发一次 debounce 重建，下一次 run 拿新表。
func (s *Server) kickStaleRefresh(ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	s.mu.Lock()
	stale := s.state == StateConnected && s.client != nil && !s.lastListAt.IsZero() &&
		time.Since(s.lastListAt) > ttl && !s.refreshing
	if !stale {
		s.mu.Unlock()
		return
	}
	s.refreshing = true
	before := s.toolsDigest
	s.mu.Unlock()

	go func() {
		defer func() {
			s.mu.Lock()
			s.refreshing = false
			s.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), mcpToolListTimeout)
		defer cancel()
		ok, err := s.refreshTools(ctx)
		if err != nil || !ok {
			return
		}
		s.mu.Lock()
		changed := s.toolsDigest != before
		cb := s.onToolsChanged
		s.mu.Unlock()
		if changed && cb != nil {
			cb()
		}
	}()
}

// digestTools 工具清单摘要（名称 + 描述 + schema + readOnly，按名字排序后 sha256 前
// 16 位）。只用于观测「工具面是否变了」；查找仍按名字，与摘要无关。
// readOnly 也必须进摘要：它决定审批/并行桶，只改 annotation 不改 schema 时工具面同样变了。
func digestTools(tools []Tool) string {
	items := append([]Tool(nil), tools...)
	sort.Slice(items, func(i, j int) bool { return items[i].name < items[j].name })
	h := sha256.New()
	for _, t := range items {
		_, _ = h.Write([]byte(t.name))
		_, _ = h.Write([]byte{0})
		_, _ = h.Write([]byte(t.description))
		_, _ = h.Write([]byte{0})
		if b, err := json.Marshal(t.schema); err == nil {
			_, _ = h.Write(b)
		}
		_, _ = h.Write([]byte{0})
		if t.readOnly {
			_, _ = h.Write([]byte{'1'})
		} else {
			_, _ = h.Write([]byte{'0'})
		}
		_, _ = h.Write([]byte{0})
	}
	return fmt.Sprintf("%x", h.Sum(nil))[:16]
}

// setPhase 更新连接阶段（持锁安全）。
func (s *Server) setPhase(p ConnectPhase) {
	s.mu.Lock()
	s.phase = p
	s.mu.Unlock()
}

// setHTTPProbe 记下本次 dial 的失败响应探测（buildTransport 每轮换新）。
func (s *Server) setHTTPProbe(p *httpStatusProbe) {
	s.mu.Lock()
	s.httpProbe = p
	s.mu.Unlock()
}

// withHTTPHint 给远端连接错误补上服务端的失败说明（探测不到就是原错误）。
//
// 只追加、不改写：`transport error: authorization required` 原样保留（面板/错误
// 分类按它判），后面跟一句证据 —— 状态码、服务端响应体里的一句话、以及本次到底
// 带了哪些请求头（只列名字，值永远不出现）。没有这句，用户只能看到「鉴权失败」，
// 而真正的原因（token 已被撤销）在服务端响应体里、客户端从未展示。
func (s *Server) withHTTPHint(err error) error {
	if err == nil {
		return nil
	}
	if hint := s.httpFailureHint(); hint != "" {
		return fmt.Errorf("%w%s", err, hint)
	}
	return err
}

// buildTransport 按配置构建传输：stdio 子进程（继承父环境 + cfg.Env）、
// http/streamable_http（StreamableHTTP）、sse；远端传输附带 cfg.Headers。
// 未知 type 显式报错（不再静默当 stdio——绕过 Validate 直接构造时会 spawn 不存在
// 的命令；V2 P1-PROTOCOL-06 校验统一）。
func (s *Server) buildTransport() (transport.Interface, error) {
	switch s.cfg.Type {
	case TransportHTTP:
		// WithHTTPHeaders：每个请求（POST/GET/初始化）都带上——多数托管端点靠
		// Authorization 把关，缺了它连接必然失败（本字段的存在理由）。
		//
		// 自建 http.Client 只为一件事：401/4xx 时留下服务端的说明（http_probe.go）。
		// SDK 的那句话是固定的 "authorization required"，分不清「没带 token」与
		// 「token 被撤销」——用户照着报错换三次 token 也修不好。
		probe := &httpStatusProbe{}
		s.setHTTPProbe(probe)
		return transport.NewStreamableHTTP(s.cfg.URL,
			transport.WithHTTPHeaders(s.cfg.Headers),
			transport.WithHTTPBasicClient(&http.Client{Transport: probe}))
	case TransportSSE:
		probe := &httpStatusProbe{}
		s.setHTTPProbe(probe)
		return transport.NewSSE(s.cfg.URL,
			transport.WithHeaders(s.cfg.Headers),
			transport.WithHTTPClient(&http.Client{Transport: probe}))
	case TransportStdio:
		env := make([]string, 0, len(s.cfg.Env))
		for k, v := range s.cfg.Env {
			env = append(env, k+"="+v)
		}
		return transport.NewCommandWithEnv(s.cfg.Command, env, s.cfg.Args...), nil
	default:
		return nil, fmt.Errorf("mcp %s: 未知 transport type %q（支持 %s）", s.name, s.cfg.Type, transportTypesHint)
	}
}

// commandProblem 返回 stdio 命令「不可用」的原因（空 = 看起来可用）：包含路径分隔符
// 时查文件本身（不存在 / 是目录 / 没有可执行位），否则查 PATH。
//
// 为什么不用 exec.Error 类型判定：同一件事在 Go 里会以不同错误类型浮出——
// PATH 里找不到 = *exec.Error(ErrNotFound)，绝对路径写错 = *fs.PathError；
// 再叠上 mcp-go 的 "failed to start command: %w" 包装与平台差异，按类型判定必然漏。
// 「启动失败后回查命令本身」是与类型无关的稳定判据，且把原因说得更准。
func commandProblem(cmd string) string {
	if strings.TrimSpace(cmd) == "" {
		return "未填写命令"
	}
	if strings.ContainsRune(cmd, os.PathSeparator) {
		st, err := os.Stat(cmd)
		switch {
		case err != nil:
			return "文件不存在"
		case st.IsDir():
			return "是目录，不是可执行文件"
		case st.Mode().Perm()&0o111 == 0:
			return "没有可执行权限"
		}
		return ""
	}
	if _, err := exec.LookPath(cmd); err != nil {
		return "PATH 中找不到该命令"
	}
	return ""
}

// startError 把传输启动失败翻译成用户可操作的报错。
//
// 为什么需要它：GUI（Finder/Dock）启动的 App 继承 launchd 的极简 PATH，uvx /
// python3 / uv 这类解释器常常不在 PATH 上（现状只补了 node 目录，见 electron/node-path.ts），
// 于是一个「装好 uv 的用户」配了 uvx 也会失败，而 exec 原文
// （executable file not found in $PATH）既不说明是哪条命令、也不给出路。
// 命中「命令不可用」时补上原因与三种处置办法；其余错误保持原文
// （鉴权失败 / 端口不通等，用户要看到服务器自己的话）。
func (s *Server) startError(err error) error {
	base := fmt.Errorf("mcp %s: 启动: %w", s.name, err)
	if s.cfg.Type != TransportStdio {
		return base
	}
	reason := commandProblem(s.cfg.Command)
	if reason == "" {
		return base // 命令没问题：是启动/协议层的错，原文更有信息量
	}
	// 下一步是**用户**的（装命令 / 填绝对路径 / 改 PATH），模型执行不了 ——
	// 明说「告诉用户」，并说明「重试不会改变结果」，否则模型会反复调这个服务器。
	return fmt.Errorf("mcp %s: 启动失败：命令 %q 不可用（%s）。"+
		"这台服务器需要该命令可执行（uv / uvx / python3 等）。请把这件事告诉用户："+
		"让他们在「设置 → 外部工具」里安装它、或把「命令」填成绝对路径（如 /opt/homebrew/bin/uvx），"+
		"或把安装目录加进 PATH 后重启应用。在用户确认之前不要再调用这个服务器的工具——重试同一个工具不会改变结果",
		s.name, s.cfg.Command, reason)
}

// Tools 返回已连接服务器的工具描述（未连接则先连；失败返回 nil）。
func (s *Server) Tools(ctx context.Context) []Tool {
	if err := s.EnsureConnected(ctx); err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tools
}

// Status 服务器状态快照（UI 展示 + P0 观测）。
// Connected 是否**真的**连着：state==Connected **且** client 非 nil。
//
// 为什么不能只比状态字符串：Instructions() 内部会 EnsureConnected，而 EnsureConnected
// 在「state 已置 Connected 但 client 为 nil」时会**同步建连**（上限 15s）。描述生成路径
// （Namespace() 每轮都被调）若用状态字符串判定，就可能在那里卡一次 initialize —— 那是
// 复核指出的潜在耦合（当前该状态不可达，但一旦有人让 Close 只清 client 就会踩）。
// 判据收紧到「两个条件同时成立」，这类改动再也影响不到描述路径。
func (s *Server) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state == StateConnected && s.client != nil
}

func (s *Server) Status() ServerStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := ServerStatus{Name: s.name, Type: s.cfg.Type, Enabled: s.cfg.IsEnabled(),
		NameWarning: NameWarning(s.name), ToolsDigest: s.toolsDigest}
	if s.cfg.Type == "stdio" {
		st.Command = s.cfg.Command
	} else {
		st.Command = s.cfg.URL
	}
	st.Phase = string(s.phase)
	st.LastAttempt = s.lastAttempt
	st.LastSuccess = s.lastSuccess
	st.LastDurationMs = s.lastDurMs
	st.Attempt = s.attempt
	st.ErrorCode = s.errorCode
	switch s.state {
	case StateConnected:
		st.State = "connected"
		st.ToolCount = len(s.tools)
	case StateError:
		st.State = "error"
		if s.lastErr != nil {
			st.Error = s.lastErr.Error()
		}
	default:
		st.State = "idle"
	}
	return st
}

// Close 关闭客户端连接（幂等）。关闭后 EnsureConnected 可重连（新客户端 + 新生命周期 ctx）。
func (s *Server) Close() error {
	s.mu.Lock()
	client := s.client
	oldCancel := s.cancel
	connecting := s.connecting
	s.client = nil
	s.tools = nil
	s.state = StateIdle
	s.lastErr = nil
	s.errorCode = ""
	s.phase = PhaseIdle
	s.closed = true
	s.connecting = nil                                         // 置 nil 避免与 dial 完成时的 close(done) 竞争（dial 侧检查 s.connecting==done）
	s.ctx, s.cancel = context.WithCancel(context.Background()) // 重建：可重连（旧 ctx 作废）
	s.mu.Unlock()
	if connecting != nil {
		// 等待中的连接请求会看到「未连接」错误（dial 失败/被取消），不留 goroutine 在旧 client 上写
		close(connecting)
	}
	if client != nil {
		client.Close()
	}
	oldCancel() // 结束旧传输生命周期（exec.CommandContext 杀 stdio 子进程）；新 ctx 已就绪
	return nil
}

// serverCtx 取 Server 生命周期 ctx（dial 时用；Close 可能并发重建，须持锁读）。
func (s *Server) serverCtx() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctx
}

// callTool 执行一次 MCP 工具调用（适配器 Call 的底层）。arguments nil 归一化为空 map
// （mcp-go 把 nil 序列化为 arguments:null，多数服务器拒绝「expected record」）。
func (s *Server) callTool(ctx context.Context, toolName string, arguments map[string]any) (*gomcp.CallToolResult, error) {
	trStart := time.Now()
	defer func() { trace.Phase("mcp.callTool("+toolName+")", trStart) }()
	trace.Log("mcp.callTool.begin", toolName)
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()
	if client == nil {
		return nil, fmt.Errorf("mcp %s: 未连接", s.name)
	}
	if arguments == nil {
		arguments = map[string]any{}
	}
	res, err := client.CallTool(ctx, gomcp.CallToolRequest{
		Params: gomcp.CallToolParams{Name: toolName, Arguments: arguments},
	})
	if err != nil && ctx.Err() == nil && transportDead(err) {
		// 连接本身死了 → 打回错误态，下一次调用重拨（markBroken 不走 retryCooldown）。
		// 条件里排除 ctx.Err()：调用方自己取消/超时是「这次调用没结果」，不是连接坏了；
		// 业务层错误（invalid params 等 JSON-RPC error）不算——那类重拨也照样错。
		s.markBroken(err)
	}
	return res, err
}

// transportDead 判定一次失败是否意味着「连接本身死了」（而不是本次调用/远端业务出错）。
//
// 依据 mcp-go v0.58 的错误面：streamable HTTP 的会话失效直接返回 ErrSessionTerminated
// （404：服务端重启、空闲回收、多副本漂移），stdio 关闭返回 ErrTransportClosed，其余
// 传输层故障是 net/io 错误（EOF、connection reset/refused、i/o timeout）。JSON-RPC 层的
// 业务错误不在此列——它每次调用都会重犯，重拨无意义还平白重启 stdio 子进程。
func transportDead(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, transport.ErrSessionTerminated) || errors.Is(err, transport.ErrTransportClosed) {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		return true
	}
	// 兜底：mcp-go 有些路径把传输错误包成纯文本（fmt.Errorf 不带 %w），errors.Is 抓不到。
	msg := strings.ToLower(err.Error())
	for _, k := range []string{
		"session terminated", "transport closed", "connection reset", "broken pipe",
		"unexpected eof", "use of closed network connection", "client is not running",
	} {
		if strings.Contains(msg, k) {
			return true
		}
	}
	return false
}

// markBroken 把「显示已连接、实际已死」的连接打回错误态（调用失败/探活失败时用）。
//
// 为什么必须有：EnsureConnected 的短路只认 state（连接成功过一次就永远判 connected），
// callTool 失败原本**不改** state —— 一条死了的 HTTP 会话会永远显示 connected，每次调用
// 都打在同一具尸体上，只有 mcp_refresh / 改配置 / 重启桥能救。
//
// 与 Close 只差两点：state=Error（错误在 mcp_list 里可见）+ lastAttempt 归零
// （**不**进入 retryCooldown，下一次调用立刻重拨，而不是先等 10s 冷却）。
func (s *Server) markBroken(err error) {
	s.mu.Lock()
	if s.client == nil && s.state != StateConnected {
		s.mu.Unlock() // 已经不在「已连接」态（并发 markBroken / Close）：不重复收尾
		return
	}
	client := s.client
	oldCancel := s.cancel
	connecting := s.connecting
	s.client = nil
	s.tools = nil
	s.state = StateError
	s.lastErr = err
	s.phase = PhaseError
	s.errorCode = phaseErrorCode(err)
	s.lastAttempt = time.Time{} // 归零 = 下一次 EnsureConnected 立即重拨（不受 retryCooldown 约束）
	s.closed = true             // 与 Close 同语义：在途 dial 完成后丢弃其 client
	s.connecting = nil
	s.ctx, s.cancel = context.WithCancel(context.Background()) // 重建生命周期 ctx，可重连
	s.mu.Unlock()
	if connecting != nil {
		close(connecting) // 与 Close 一致：唤醒等待中的连接请求，不留 goroutine 挂在旧 client 上
	}
	if client != nil {
		client.Close()
	}
	oldCancel()
}

// CallTool 执行工具调用并返回原始结果（含 content/StructuredContent 原文；常规路径走
// 适配器 serializeResult，需要图片 base64 / 结构化 pages 等原文时用此）。
// arguments nil 归一化为空 map（mcp-go 把 nil 序列化为 arguments:null，多数服务器拒绝）。
func (s *Server) CallTool(ctx context.Context, toolName string, arguments map[string]any) (*gomcp.CallToolResult, error) {
	if arguments == nil {
		arguments = map[string]any{}
	}
	return s.callTool(ctx, toolName, arguments)
}

// pingTimeout 健康探活超时（对齐 pi-browser-use MCP_HEALTH_TIMEOUT_MS=5s）。
const pingTimeout = 5 * time.Second

// Ping 探活（健康检查）：已连接则 Ping 远端（传输死亡会在此暴露）；未连接返回错误。
func (s *Server) Ping(ctx context.Context) error {
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()
	if client == nil {
		return fmt.Errorf("mcp %s: 未连接", s.name)
	}
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()
	if err := client.Ping(ctx); err != nil {
		s.mu.Lock()
		s.errorCode = "BROWSER_MCP_DISCONNECTED"
		s.mu.Unlock()
		return fmt.Errorf("mcp %s: ping: %w", s.name, err)
	}
	return nil
}
