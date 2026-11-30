package main

// platform_wire.go —— Open Artifact 平台（P0-08）在 bridge 的接线：客户端生命周期、
// 事件转发、命令面。
//
// 平台始终接线（V3 全量下线后没有总开关）。
// 不执行：manager.platform 恒为 nil，旧路径（builtin artifact_* 工具、artifact_* 命令）
// 逐字不变（回归前提）。
//
// 分层（AGENTS.md §1）：本文件只做「platform 包接口 ↔ bridge 的会话/输出」适配，
// 不实现平台业务；错误一律按 platform.Code 分类透传到 command_response.code。
//
// 生命周期：serve() 里 startPlatform() 起一个后台 goroutine（Dial → Attach → Run）；
// daemon 未就绪时按退避重试，不阻塞 bridge ready。shutdownAll() 里 stopPlatform()。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/platform"
)

// 平台命令名（P0-08）。集中在这里而不是 command_registry.go：本批只接线不改
// 既有命令常量表（AGENTS.md §2 之外的最小改动），值仍与前端字面量一致。
const (
	cmdPlatformStatus   Command = "platform_status"
	cmdPlatformOpen     Command = "platform_open"
	cmdPlatformClose    Command = "platform_close"
	cmdPlatformGoto     Command = "platform_goto"
	cmdPlatformSetTheme Command = "platform_set_theme"
	cmdPlatformSessions Command = "platform_sessions"
	// cmdPlatformSessionPick 选「这个产物的对话在哪个会话」（P1）：
	// mode=artifact 建/复用产物专属会话并 adopt（daemon 把 owner 写成它）；
	// mode=owner 回到产出它的会话（不抢 owner）。见 platformCmdSessionPick。
	cmdPlatformSessionPick Command = "platform_session_pick"
)

// platformWire 是 manager 持有的平台接线状态（字段读写都走 mu；连接状态用 atomic
// 给 Emit 热路径读）。
type platformWire struct {
	home         string // Open Artifact home（daemon.json 所在目录）
	runtimeDir   string // 随包 runtime（hello.runtime.dir；空 = 未探测到）
	producedPath string // produced.jsonl（<appdata>/platform/produced.jsonl）
	registry     *platform.Registry

	ctx      context.Context
	cancel   context.CancelFunc
	stopOnce sync.Once
	stopCh   chan struct{}

	// events 是 Emit 的出口队列：adapter 的读循环会等 Emit 返回，写 stdout 不能
	// 直接在读循环里做（背压 = 平台连接卡死）。满了就丢并计数（有界，不阻塞）。
	events  chan platform.PlatformEvent
	dropped atomic.Int64

	connected atomic.Bool
	// restored 保证启动恢复只跑一次（首次 hello 之后；后续重连由 adapter.Reconnected
	// 负责重挂已跟踪会话）。
	restored atomic.Bool

	mu            sync.Mutex
	client        *platform.Client
	adapter       *platform.Adapter
	service       *platform.Service
	lastErr       string
	runtimes      map[string]*workspaceRuntime // artifactID → runtimeArtifact 运行时
	runtimeByRoot map[string]*workspaceRuntime // 产物根 → 同一个运行时（m.runtime 的判据）
	// sessionRoots = sessionID → 产物根（agent.wrote 的「只上报产物根下路径」判据）。
	sessionRoots map[string]string
	// injected 是我们这一侧的 adopt 注入去重（platform.Service 已按 session+key
	// 去重；这里防止 rebuild/重连路径重复发 notice）。
	injected map[string]bool
}

// 供 newSessionEngineAt（自由函数，没有 manager）取平台能力。与 artifactStoreProvider
// 同一模式：serve() 在启动时接上，flag=false / 未接线时恒 nil。
var (
	platformClientProvider      func() *platform.Client
	platformSessionRootProvider func(sessionID string) string
)

// platformClientForEngine 返回平台客户端（nil = 未启用/未连上）。
func platformClientForEngine() *platform.Client {
	if platformClientProvider == nil {
		return nil
	}
	return platformClientProvider()
}

// platformSessionRoot 返回会话的产物根（空 = 不是产物会话或未登记）。
func platformSessionRoot(sessionID string) string {
	if platformSessionRootProvider == nil {
		return ""
	}
	return platformSessionRootProvider(sessionID)
}

// startPlatform 启动平台客户端。非阻塞：Dial 在后台 goroutine 里重试，
// daemon 尚未起来时 bridge 照常 ready（platform_status 报 starting）。
func (m *manager) startPlatform() {
	if m == nil {
		return
	}
	home := platformHomeDir()
	reg := platform.NewRegistry(filepath.Join(appDataDir(), "platform", "artifact_sessions.json"))
	if err := reg.Load(); err != nil {
		fmt.Fprintf(os.Stderr, "platform: load artifact_sessions.json: %v\n", err)
	}
	if issue := reg.Issue(); issue != "" {
		fmt.Fprintf(os.Stderr, "platform: registry recovery: %s\n", issue)
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &platformWire{
		home:         home,
		runtimeDir:   platformRuntimeDir(),
		producedPath: filepath.Join(appDataDir(), "platform", "produced.jsonl"),
		registry:     reg,
		ctx:          ctx,
		cancel:       cancel,
		stopCh:       make(chan struct{}),
		events:       make(chan platform.PlatformEvent, 256),
		runtimes:     map[string]*workspaceRuntime{},
		sessionRoots: map[string]string{},
		injected:     map[string]bool{},
	}
	m.platform = w
	platformClientProvider = func() *platform.Client {
		mw := m.platformWire()
		if mw == nil {
			return nil
		}
		return mw.currentClient()
	}
	platformSessionRootProvider = func(sessionID string) string {
		mw := m.platformWire()
		if mw == nil {
			return ""
		}
		mw.mu.Lock()
		defer mw.mu.Unlock()
		return mw.sessionRoots[sessionID]
	}
	go w.drainEvents(m)
	go w.run(m)
}

// stopPlatform 关闭平台客户端与事件队列（幂等）。
func (m *manager) stopPlatform() {
	w := m.platformWire()
	if w == nil {
		return
	}
	w.cancel()
	w.stopOnce.Do(func() { close(w.stopCh) })
	// 产物会话的 run goroutine 不随 workspace 关闭而停（产物运行时不进 m.workspaces）：
	// 在关客户端之前先收尾，落 checkpoint / 停写。
	m.shutdownPlatformRuntimes()
	w.mu.Lock()
	cl := w.client
	w.mu.Unlock()
	if cl != nil {
		_ = cl.Close()
	}
	platformClientProvider = nil
	platformSessionRootProvider = nil
}

func (m *manager) platformWire() *platformWire {
	if m == nil {
		return nil
	}
	return m.platform
}

// platformHomeDir 与 Electron supervisor 同一口径：OPEN_ARTIFACT_HOME 优先
// （空白视为未设置），否则 ~/.agents/open-artifact。
func platformHomeDir() string {
	if v := strings.TrimSpace(os.Getenv("OPEN_ARTIFACT_HOME")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".agents", "open-artifact")
	}
	return filepath.Join(home, ".agents", "open-artifact")
}

// platformRuntimeDir 探测随包 runtime 目录。Electron 没有显式传这个路径，它只用于
// hello.runtime.dir（诊断），探测不到就留空 —— 不影响连接。
//
// 候选顺序与 supervisor.runtimeDirFor 一致：dev = <app>/resources/open-artifact
// （bridge 在 <app>/dist/），packaged = <Resources>/open-artifact
// （bridge 在 <Resources>/dist/）。OPEN_ARTIFACT_RUNTIME_DIR 可显式覆盖。
func platformRuntimeDir() string {
	if v := strings.TrimSpace(os.Getenv("OPEN_ARTIFACT_RUNTIME_DIR")); v != "" {
		return v
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	for _, p := range runtimeDirCandidates(filepath.Dir(exe)) {
		if st, serr := os.Stat(p); serr == nil && st.IsDir() {
			return p
		}
	}
	return ""
}

// runtimeDirCandidates 给出「bridge 所在目录 → runtime 目录」的候选（按优先级）。
//
// 打包态的 bridge 在 `<Resources>/hai-bridge`（extraResources 直接从 dist/ 平移到
// Resources 根），runtime 在 `<Resources>/open-artifact` —— 也就是 `exeDir/open-artifact`。
// 早期候选表漏了这一条（只写了 `../open-artifact`），打包版 hello.runtime.dir 一直为空。
// dev 的 bridge 在 `<app>/dist/hai-bridge`，runtime 在 `<app>/resources/open-artifact`。
func runtimeDirCandidates(exeDir string) []string {
	rels := []string{
		"open-artifact", // packaged: <Resources>/open-artifact
		filepath.Join("..", "resources", "open-artifact"), // dev: <app>/resources/open-artifact
		filepath.Join("..", "open-artifact"),              // 旧布局兜底
		filepath.Join("..", "..", "resources", "open-artifact"),
	}
	out := make([]string, 0, len(rels))
	for _, rel := range rels {
		out = append(out, filepath.Clean(filepath.Join(exeDir, rel)))
	}
	return out
}

// run 是平台客户端的生命周期循环：Dial → 装配 Service/Adapter → Attach → Run。
// Run 自己负责断线重连；只有 Dial 失败 / Run 退出（关闭）才回到这里再退避重试。
func (w *platformWire) run(m *manager) {
	backoff := 2 * time.Second
	for {
		if w.ctx.Err() != nil {
			return
		}
		client, err := platform.Dial(w.ctx, w.home, platform.Options{
			RuntimeDir:   w.runtimeDir,
			ProducedPath: w.producedPath,
		})
		if err != nil {
			w.setLastErr(err)
			fmt.Fprintf(os.Stderr, "platform: dial %s: %v\n", w.home, err)
			if !platformSleep(w.ctx, backoff) {
				return
			}
			backoff *= 2
			if backoff > 30*time.Second {
				backoff = 30 * time.Second
			}
			continue
		}
		backoff = 2 * time.Second
		w.setLastErr(nil)

		svc := platform.NewService(platform.ServiceOptions{
			Client:   client,
			Registry: w.registry,
			Factory:  m,
			Home:     w.home,
			Deliver:  m.deliverPlatformTurn,
			Inject:   m.injectPlatformInstructions,
			Resume:   m.ResumeArtifactSession,
		})
		adapter := platform.NewAdapter(platform.AdapterOptions{
			Client:       client,
			Sessions:     svc,
			AgentName:    "HAI",
			RuntimeDir:   w.runtimeDir,
			RemotePolicy: "ask",
			Emit:         w.emit,
			OnOpened:     w.touchOpened,
		})
		// SetHandlers 解掉「Adapter 要 Client、Client 的回调要 Adapter」的循环；必须在
		// Run 之前装好 —— Run 一起读循环，daemon 的反向调用就没有落点。
		// OnReconnect 在 Run 的每次 hello 成功后、tools.list 刷新之后调用：
		// 启动恢复放在这里，装配出来的会话引擎才拿得到平台工具 schema（catalog
		// 尚未刷新时注册 = 这一次装配永远没有平台工具）。首次成功才做 registry
		// 恢复；后续重连由 adapter.Reconnected 重挂已跟踪会话。
		client.SetHandlers(adapter.Handle, adapter.HandleClientEvent, func(rctx context.Context) error {
			if w.restored.CompareAndSwap(false, true) {
				m.restorePlatformSessions(rctx, svc, w.registry)
			}
			return adapter.Reconnected(rctx)
		})
		w.install(client, svc, adapter)

		err = client.Run(w.ctx)
		w.connected.Store(false)
		if w.ctx.Err() != nil {
			return
		}
		fmt.Fprintf(os.Stderr, "platform: client stopped: %v\n", err)
		if !platformSleep(w.ctx, backoff) {
			return
		}
	}
}

func (w *platformWire) install(cl *platform.Client, svc *platform.Service, a *platform.Adapter) {
	w.mu.Lock()
	w.client, w.service, w.adapter = cl, svc, a
	w.mu.Unlock()
}

func (w *platformWire) currentService() *platform.Service {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.service
}

func (w *platformWire) currentClient() *platform.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.client
}

func (w *platformWire) setLastErr(err error) {
	w.mu.Lock()
	if err == nil {
		w.lastErr = ""
	} else {
		w.lastErr = err.Error()
	}
	w.mu.Unlock()
}

func (w *platformWire) lastError() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastErr
}

// drainEvents 串行写 stdout（顺序 = adapter 产出顺序），与读循环解耦。
func (w *platformWire) drainEvents(m *manager) {
	for {
		select {
		case ev := <-w.events:
			m.emitPlatformEvent(ev)
		case <-w.stopCh:
			// 收尾时把已入队的写完（不无限等：无缓冲就返回）。
			for {
				select {
				case ev := <-w.events:
					m.emitPlatformEvent(ev)
				default:
					return
				}
			}
		}
	}
}

// emit 是 platform.AdapterOptions.Emit：非阻塞（读循环会等它返回）。
func (w *platformWire) emit(ev platform.PlatformEvent) {
	switch ev.Type {
	case platform.EventConnected:
		w.connected.Store(true)
	case platform.EventDisconnected:
		w.connected.Store(false)
	}
	select {
	case w.events <- ev:
	default:
		if n := w.dropped.Add(1); n == 1 || n%100 == 0 {
			fmt.Fprintf(os.Stderr, "platform: event queue full, dropped %d event(s)\n", n)
		}
	}
}

// touchOpened 是 AdapterOptions.OnOpened：更新 registry.lastOpenedAt。
func (w *platformWire) touchOpened(artifactID, _ string) {
	w.mu.Lock()
	reg := w.registry
	w.mu.Unlock()
	if reg == nil {
		return
	}
	if it, ok := reg.ByArtifact(artifactID); ok {
		if err := reg.Touch(it.Key); err != nil {
			fmt.Fprintf(os.Stderr, "platform: touch %s: %v\n", it.Key, err)
		}
	}
}

// emitPlatformEvent 把平台语义事件转到 bridge 输出：{event_type, data}。
func (m *manager) emitPlatformEvent(ev platform.PlatformEvent) {
	if m == nil || m.out == nil {
		return
	}
	// shell 的「接住这次对话」类事件在 Shell 那边只有意图，没有去处：在这里补
	// session/workspace，renderer 才可能真的把对话打开（见 enrichPlatformChatEvent）。
	m.enrichPlatformChatEvent(&ev)
	m.out.writeLine(map[string]any{
		"event_type": "platform_event",
		"data":       ev,
	})
}

// ---------------- 命令面 ----------------

// dispatchPlatformCommands 处理 platform_* 命令；不是平台命令时
// 返回 false，调用方继续走既有 switch。与 dispatchArtifactCommands 同构。
func (m *manager) dispatchPlatformCommands(c command) bool {
	switch c.Type {
	case cmdPlatformStatus:
		m.platformCmdStatus(c)
	case cmdPlatformOpen:
		m.platformCmdOpen(c)
	case cmdPlatformClose:
		m.platformCmdClose(c)
	case cmdPlatformGoto:
		m.platformCmdGoto(c)
	case cmdPlatformSetTheme:
		m.platformCmdSetTheme(c)
	case cmdPlatformSessions:
		m.platformCmdSessions(c)
	case cmdPlatformSessionPick:
		m.platformCmdSessionPick(c)
	default:
		return false
	}
	return true
}

// platformReplyErr 按 platform.Code 分类回应（前端只按 code 分支）。
func (m *manager) platformReplyErr(c command, err error) {
	code := string(platform.CodeOf(err))
	if code == "" {
		code = string(platform.CodeUnknown)
	}
	m.respCode(c, false, err.Error(), code, nil)
}

func (m *manager) platformAdapter() *platform.Adapter {
	w := m.platformWire()
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.adapter
}

// platformCmdStatus：{state, version, port?, error?}。
// state：ready（hello 成功且连接在）｜starting（daemon.json 未就绪/连接未建立）｜
//
//	error（daemon.json 坏了等需要人修的情况）。
func (m *manager) platformCmdStatus(c command) {
	data := map[string]any{"state": "starting"}
	w := m.platformWire()
	if w == nil {
		m.resp(c, true, "", data)
		return
	}
	if df, err := platform.ReadDaemonFile(w.home); err != nil {
		data["error"] = err.Error()
		if !platform.IsCode(err, platform.CodeStarting) {
			data["state"] = "error"
		}
	} else {
		if df.Version != "" {
			data["version"] = df.Version
		}
		if df.Port > 0 {
			data["port"] = df.Port
		}
	}
	if w.connected.Load() {
		data["state"] = "ready"
	} else if last := w.lastError(); last != "" {
		if _, ok := data["error"]; !ok {
			data["error"] = last
		}
	}
	m.resp(c, true, "", data)
}

func (m *manager) platformCmdOpen(c command) {
	key := strings.TrimSpace(str(c.Payload, "artifact_id"))
	if key == "" {
		m.respCode(c, false, "artifact_id 为空", string(platform.CodeInvalidArg), nil)
		return
	}
	adapter := m.platformAdapter()
	if adapter == nil {
		m.respCode(c, false, "平台客户端未就绪", string(platform.CodeStarting), nil)
		return
	}
	id := platform.ArtifactIDOf(key)
	if id == "" {
		m.respCode(c, false, "不是合法的产物 id/key: "+key, string(platform.CodeInvalidArg), nil)
		return
	}
	// daemon 的 view.open 只接受 URL/key，不接受裸 id：Electron 传的是 artifactId，
	// 这里必须还原成 `open-artifact://artifact/<id>`，否则真机回
	// invalid_argument: url: one of this daemon's artifacts。
	key = platform.ArtifactKeyOf(id)
	// 人打开产物 = 装配/复用这个产物的专属会话（一个产物一个会话，P0 的核心绑定）。
	// owner 是项目会话时 Ensure 回 OWNED_BY_OTHER —— 不抢，照常打开（只是这个视图
	// 不挂产物会话）。失败不阻断打开：view.open 与会话装配是两条独立链路。
	sessionID := ""
	ectx, ecancel := context.WithTimeout(context.Background(), 8*time.Second)
	sessionID = m.platformEnsureForOpen(ectx, id, str(c.Payload, "session_id"))
	if sessionID == "" {
		// 产物由普通项目会话创建：不抢 owner，但把它 attach 给 daemon，HAI 面板才会在线、
		// 评论才会作为用户消息进那个会话（见 attachArtifactOwner 的注释）。
		sessionID = m.attachArtifactOwner(ectx, id)
	}
	ecancel()
	// view.open 自带 10s 超时；这里给命令一个外层上限（Electron 侧 15s）。
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := adapter.OpenWithSession(ctx, key, sessionID)
	if err != nil {
		m.platformReplyErr(c, err)
		return
	}
	m.resp(c, true, "", map[string]any{
		"view_id":    out.View,
		"embed_url":  out.EmbedURL,
		"title":      out.Title,
		"session_id": sessionID,
	})
}

func (m *manager) platformCmdClose(c command) {
	viewID := strings.TrimSpace(str(c.Payload, "view_id"))
	if viewID == "" {
		m.respCode(c, false, "view_id 为空", string(platform.CodeInvalidArg), nil)
		return
	}
	closed := false
	if adapter := m.platformAdapter(); adapter != nil {
		closed = adapter.Close(viewID)
	}
	// 关一个已经不在的 view 是幂等的（标签已关/重连后 id 变了），不算失败。
	m.resp(c, true, "", map[string]any{"ok": true, "closed": closed})
}

func (m *manager) platformCmdGoto(c command) {
	viewID := strings.TrimSpace(str(c.Payload, "view_id"))
	hash := strings.TrimSpace(str(c.Payload, "hash"))
	if viewID == "" || hash == "" {
		m.respCode(c, false, "view_id/hash 为空", string(platform.CodeInvalidArg), nil)
		return
	}
	adapter := m.platformAdapter()
	if adapter == nil {
		m.respCode(c, false, "平台客户端未就绪", string(platform.CodeStarting), nil)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := adapter.Goto(ctx, viewID, hash); err != nil {
		m.platformReplyErr(c, err)
		return
	}
	m.resp(c, true, "", map[string]any{"ok": true})
}

func (m *manager) platformCmdSetTheme(c command) {
	scheme := strings.TrimSpace(str(c.Payload, "scheme"))
	if scheme == "" {
		m.respCode(c, false, "scheme 为空", string(platform.CodeInvalidArg), nil)
		return
	}
	adapter := m.platformAdapter()
	if adapter == nil {
		m.respCode(c, false, "平台客户端未就绪", string(platform.CodeStarting), nil)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	theme := platform.Theme{Scheme: scheme, Accent: strings.TrimSpace(str(c.Payload, "accent"))}
	if err := adapter.SetTheme(ctx, theme); err != nil {
		m.platformReplyErr(c, err)
		return
	}
	m.resp(c, true, "", map[string]any{"ok": true})
}

// platformCmdSessionPick 切换/确认「这个产物的对话在哪个会话」（P1）。
//
// 为什么需要显式命令：daemon 只把 wake 投给 record.owner，而「谁的会话」是用户的选择 ——
// 产物可能产自项目会话，也可能出自别的会话/别的机器；用户想隔离对话时应该能给它开一个
// 专属会话，想回到项目上下文时也能切回来。两条路都用 Artifact{action:"adopt"} 把 owner
// 写成目标会话（daemon 的官方移交方式），下一次 Ask/评论就投到那里。
//
// 入参：{artifact_id, mode}；回 {session_id, title, workspace, mode}。四种 mode：
//
//	artifact      建/复用产物专属会话并 adopt（"产物专属会话"）
//	owner         回到产出它的会话（不抢 owner）
//	session       把**指定的已有会话**（payload.session_id）认领成这个产物的对话会话
//	              —— 项目会话不进 registry（见 platform.Service.AdoptHandle），只 adopt。
//
// 为什么需要 session：用户点产物页的 Ask HAI 时应当自己选"用哪个会话聊"，而不是被硬绑到
// 某一个（2026-12 用户报「不能绑定死一个 Session」）。
//
// **没有 "artifact-new"**：产物专属会话是**唯一绑定**（一个产物一条 registry 记录），
// 不允许"基于产物再新建一个"——那等于把旧会话解绑、聊天从 UI 里消失。要新上下文就
// 基于项目新建（mode=session 认领），或直接用已有的产物专属会话（mode=artifact）。
func (m *manager) platformCmdSessionPick(c command) {
	key := strings.TrimSpace(str(c.Payload, "artifact_id"))
	mode := strings.TrimSpace(str(c.Payload, "mode"))
	if mode == "" {
		mode = "artifact"
	}
	if key == "" {
		m.respCode(c, false, "artifact_id 为空", string(platform.CodeInvalidArg), nil)
		return
	}
	id := platform.ArtifactIDOf(key)
	if id == "" {
		m.respCode(c, false, "不是合法的产物 id/key: "+key, string(platform.CodeInvalidArg), nil)
		return
	}
	w := m.platformWire()
	if w == nil {
		m.respCode(c, false, "平台客户端未就绪", string(platform.CodeStarting), nil)
		return
	}
	svc := w.currentService()
	if svc == nil {
		m.respCode(c, false, "平台客户端未就绪", string(platform.CodeStarting), nil)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	origin := strings.TrimSpace(str(c.Payload, "session_id"))
	switch mode {
	case "artifact":
		h, err := m.AdoptArtifactSession(ctx, id, origin, strings.TrimSpace(str(c.Payload, "title")))
		if err != nil {
			m.platformReplyErr(c, err)
			return
		}
		m.resp(c, true, "", map[string]any{
			"session_id": h.ID, "title": h.Title, "workspace": h.PlatformWorkspace, "mode": mode,
		})
	case "owner":
		rec, err := svc.Record(ctx, platform.ArtifactRef{ID: id, Key: platform.ArtifactKeyOf(id)})
		if err != nil {
			m.platformReplyErr(c, err)
			return
		}
		owner := ""
		if rec.Owner != nil {
			owner = strings.TrimSpace(rec.Owner.Session)
		}
		if owner == "" {
			m.respCode(c, false, "这个产物没有产出它的会话（可以在产物页为它开一个专属会话）", string(platform.CodeNotFound), nil)
			return
		}
		// 与打开产物时同一条路径：owner 不在内存里就冷恢复，再 attach 给 daemon。
		sid := m.attachArtifactOwner(ctx, id)
		if sid == "" {
			sid = owner
		}
		// workspace 必须给得出来：渲染层靠它切会话，空串会让「原会话」变成不可点。
		ws := m.sessionWorkspace(sid)
		if ws == "" {
			ws = rec.Project
		}
		if ws == "" {
			ws = rec.Root
		}
		m.resp(c, true, "", map[string]any{
			"session_id": sid, "title": rec.Title, "workspace": ws, "mode": mode,
		})
	case "session":
		sid := origin
		if sid == "" {
			m.respCode(c, false, "mode=session 需要 session_id", string(platform.CodeInvalidArg), nil)
			return
		}
		ws := m.sessionWorkspace(sid)
		if ws == "" {
			m.respCode(c, false, "会话不在本进程（先在左栏打开它再切）："+sid, string(platform.CodeNotFound), nil)
			return
		}
		h := platform.SessionHandle{
			ID: sid, PlatformWorkspace: ws, CWD: ws,
			Title: strings.TrimSpace(str(c.Payload, "title")),
		}
		// attach 让 daemon 认识它（否则 owner 写过去也投不进）；adopt 才是改 owner 的那一步。
		if err := svc.AttachExisting(ctx, h); err != nil {
			m.platformReplyErr(c, err)
			return
		}
		if err := svc.AdoptHandle(ctx, platform.ArtifactKeyOf(id), h); err != nil {
			m.platformReplyErr(c, err)
			return
		}
		m.platformMarkInjected(sid)
		m.resp(c, true, "", map[string]any{
			"session_id": sid, "title": h.Title, "workspace": ws, "mode": mode,
		})
	default:
		m.respCode(c, false, "mode 只支持 artifact / owner / session: "+mode, string(platform.CodeInvalidArg), nil)
	}
}

// platformCmdSessions 返回 registry 条目（左栏「产物」组的数据源）。
func (m *manager) platformCmdSessions(c command) {
	items := []platform.Item{}
	live := []string{}
	if w := m.platformWire(); w != nil {
		if w.registry != nil {
			items = w.registry.All()
		}
		// live = 这一端此刻真的挂着的会话（产物会话 + 为投递而 attach 的 owner 项目会话）。
		// 库列表用它把 owner 的「在线/离线」标出来：daemon 只把 Ask/评论投给 owner，
		// 用户看不到它是否可达就只能盲点。
		if svc := w.currentService(); svc != nil {
			for _, h := range svc.Live() {
				live = append(live, h.ID)
			}
		}
	}
	m.resp(c, true, "", map[string]any{"items": items, "live": live})
}

// platformSleep 是可 ctx 取消的 sleep（false = ctx 已结束）。
func platformSleep(ctx context.Context, d time.Duration) bool {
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
