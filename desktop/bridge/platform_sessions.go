package main

// platform_sessions.go —— 产物会话（P0-07）在 bridge 的实现：
// SessionFactory / Deliver / Inject / Resume / 启动恢复 / 会话删除。
//
// 一个产物 = 一个普通会话，只是运行时是 runtimeArtifact：
//   - path   = 产物根（平台 record 的 root）；
//   - storeDir = <appdata>/platform/sessions/<artifactID>（会话 jsonl 与产物绑定）；
//   - 只吃全局层（skills / subagents / MCP / plugins），不读项目 hooks；
//   - 沙箱只把产物根重开为源码写面（见 execSandbox / buildLoop）。
//
// 会话本身仍走 createIn：进程内复用、磁盘冷恢复、record/checkpoint、run loop
// 全部复用既有路径 —— 这里不造第二套会话生命周期。

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/mcp"
	"github.com/seven7628/hai-harness/platform"
)

// 编译期契约：platform 包只依赖接口，bridge 这边一处把实现钉死。
var (
	_ platform.SessionFactory         = (*manager)(nil)
	_ platform.SessionResumer         = (*manager)(nil)
	_ platform.ArtifactSessionAdopter = (*manager)(nil)
)

// artifactRuntime 取（或首次装配）某产物的运行时。
//
// 与 hubRuntime 同一套全局层；home 是产物根（平台 record.root），因此不读
// {root}/.go-code 项目层、不把 root 写进 m.workspaces。
func (w *platformWire) artifactRuntime(m *manager, ref platform.ArtifactRef) (*workspaceRuntime, error) {
	root := strings.TrimSpace(ref.Root)
	if root == "" {
		return nil, &platform.Error{
			Code: platform.CodeNotFound,
			Msg:  "artifact " + ref.ID + " 的 record 没有 root",
			Fix:  "检查平台 artifacts/<id>.json；缺失时重新发布产物",
		}
	}
	key := strings.TrimSpace(ref.ID)
	if key == "" {
		key = workspaceKey(root)
	}
	w.mu.Lock()
	if w.runtimes == nil {
		w.runtimes = map[string]*workspaceRuntime{}
	}
	if ws := w.runtimes[key]; ws != nil {
		w.mu.Unlock()
		return ws, nil
	}
	w.mu.Unlock()

	// 全局层。与 hubRuntime 一致：只装用户级，不叠项目层。
	skillsReg := buildGlobalSkillsRegistry()
	subagentsReg := buildGlobalSubagentRegistry()
	mcpLoader := &mcp.Loader{}
	mcpRes := mcpLoader.Load(mcp.Layer{Path: homeCfgPath("settings.json"), Source: mcpLayerUser})
	mcpm := mcp.NewManagerWithSource(mcpRes.Config, mcpRes.Source)
	applyMCPDefaultExposure(mcpm)

	ws := &workspaceRuntime{
		kind:       runtimeArtifact,
		path:       root,
		storeDir:   filepath.Join(appDataDir(), "platform", "sessions", key),
		eventsDir:  filepath.Join(appDataDir(), "platform", "events", key),
		skills:     skillsReg,
		subagents:  subagentsReg,
		mcp:        mcpm,
		mcpCfg:     mcpLoader,
		mcpLayers:  mcpRes.Layers,
		mcpApplied: mcpRes.Config,
		plugins:    buildPlugins(m.imPlugin),
		sessions:   map[string]*bridgeSession{},
	}
	_ = os.MkdirAll(ws.storeDir, 0o700)
	_ = os.MkdirAll(ws.eventsDir, 0o700)

	w.mu.Lock()
	if old := w.runtimes[key]; old != nil {
		w.mu.Unlock()
		return old, nil
	}
	w.runtimes[key] = ws
	if w.runtimeByRoot == nil {
		w.runtimeByRoot = map[string]*workspaceRuntime{}
	}
	// 产物根也是这个运行时的"工作区"：m.runtime(root) 必须命中它，否则任何按 workspace
	// 走的命令（new_session / ask / interrupt…）都会为产物根**另造**一个项目运行时 ——
	// 历史读不到，还会凭空多出一个工作区。
	w.runtimeByRoot[root] = ws
	w.mu.Unlock()
	return ws, nil
}

// CreateArtifactSession 是 platform.SessionFactory 的实现（P0_IMPL §6.2 第 3 步）。
func (m *manager) CreateArtifactSession(ctx context.Context, ref platform.ArtifactRef, originSession string) (platform.SessionHandle, error) {
	_ = ctx           // createIn 不使用 ctx（既有装配路径的签名如此）
	_ = originSession // P0：origin 只由 platform 写入 registry 的 OriginSessionID，factory 不需要
	w := m.platformWire()
	if w == nil {
		return platform.SessionHandle{}, &platform.Error{Code: platform.CodeDown, Msg: "platform wire is not started"}
	}
	ws, err := w.artifactRuntime(m, ref)
	if err != nil {
		return platform.SessionHandle{}, err
	}
	id := m.genID()
	// 先绑定产物根再装配：newSessionEngineAt 的写后钩子（agent.wrote）在装配期就要
	// 读到这个会话的产物根，晚一行绑定就永远少报第一次装配后的写入。
	w.bindSession(id, ref.Root)
	if _, err := m.createIn(ws, id, "", sessionOpts{}); err != nil {
		w.unbindSession(id)
		return platform.SessionHandle{}, fmt.Errorf("create artifact session %s: %w", ref.ID, err)
	}
	return platform.SessionHandle{
		ID:                id,
		PlatformWorkspace: ref.Workspace(),
		CWD:               ref.Root,
		Title:             ref.Title,
	}, nil
}

// shutdownPlatformRuntimes 关闭全部产物运行时的会话（进程退出 / 测试清理）。
//
// 与 closeHubRuntimes 同口径：产物运行时不进 m.workspaces，shutdownAll 的通用循环看不到
// 它们 —— 不收尾的话 run goroutine 会在宿主已退出/目录已删之后继续写盘（测试里表现为
// "directory not empty"，真机上是退出瞬间的丢字/半截快照）。
func (m *manager) shutdownPlatformRuntimes() {
	if m == nil {
		return
	}
	w := m.platformWire()
	if w == nil {
		return
	}
	w.mu.Lock()
	wss := make([]*workspaceRuntime, 0, len(w.runtimes))
	for _, ws := range w.runtimes {
		wss = append(wss, ws)
	}
	w.runtimes = map[string]*workspaceRuntime{}
	w.mu.Unlock()
	for _, ws := range wss {
		ws.mu.Lock()
		items := make([]*bridgeSession, 0, len(ws.sessions))
		for _, bs := range ws.sessions {
			items = append(items, bs)
		}
		ws.sessions = map[string]*bridgeSession{}
		ws.mu.Unlock()
		for _, bs := range items {
			stopSession(bs)
			bs.runtime = nil
		}
		ws.stopMCPWatch()
		ws.stopMCPHealth()
		if ws.mcp != nil {
			ws.mcp.Close()
		}
	}
}

// AdoptArtifactSession 是 platform.ArtifactSessionAdopter 的实现（P0）：
// owner 投不进去时为产物开一个专属会话，把这次唤醒接住。
//
// 与 Ensure 的分工：Ensure 尊重既有 owner（OWNED_BY_OTHER 就让路），这里**故意**不理会
// owner —— 走到这一步说明它已经不可达。实现全部交给 Service.EnsureForced：读 record →
// 建会话 → Track/attach → registry 绑定 → Artifact{action:"adopt"}（daemon 因此把 owner
// 写成这个会话）。adapter 再把返回的 session id 放进 wake.deliver 的应答，
// daemon 据此 handOver —— 两条路都指向「下一次 wake 直接投这里」。
func (m *manager) AdoptArtifactSession(ctx context.Context, artifactID, originSession, title string) (platform.SessionHandle, error) {
	id := platform.ArtifactIDOf(artifactID)
	if id == "" {
		return platform.SessionHandle{}, &platform.Error{Code: platform.CodeInvalidArg, Msg: "adopt: not an artifact id: " + artifactID}
	}
	w := m.platformWire()
	if w == nil {
		return platform.SessionHandle{}, &platform.Error{Code: platform.CodeDown, Msg: "platform wire is not started"}
	}
	svc := w.currentService()
	if svc == nil {
		return platform.SessionHandle{}, &platform.Error{Code: platform.CodeStarting, Msg: "platform client is not ready"}
	}
	ref := platform.ArtifactRef{ID: id, Key: platform.ArtifactKeyOf(id), Title: title}
	it, err := svc.EnsureForced(ctx, ref, originSession)
	if err != nil {
		return platform.SessionHandle{}, err
	}
	if it.SessionID == "" {
		return platform.SessionHandle{}, &platform.Error{Code: platform.CodeUnknown, Msg: "adopt: EnsureForced returned an empty session"}
	}
	h := platform.SessionHandle{
		ID:                it.SessionID,
		PlatformWorkspace: it.Project,
		CWD:               it.Root,
		Title:             it.Title,
		Key:               it.Key,
	}
	if h.PlatformWorkspace == "" {
		h.PlatformWorkspace = it.Root
	}
	m.emitPlatformNotice(h, "adopted", "这个产物的原会话不可达，已开一个专属会话接手它的对话")
	return h, nil
}

// ResumeArtifactSession 是 platform.SessionResumer 的实现：按 registry 的 sessionId
// 从会话 store 恢复（createIn 的冷恢复路径；record/checkpoint 与项目会话同一条）。
// 找不到绑定就返回错误 —— platform.Service 会把消息留在队列（Wake = queued）。
func (m *manager) ResumeArtifactSession(ctx context.Context, sessionID string) (platform.SessionHandle, error) {
	_ = ctx
	w := m.platformWire()
	if w == nil {
		return platform.SessionHandle{}, &platform.Error{Code: platform.CodeDown, Msg: "platform wire is not started"}
	}
	it, ok := w.registry.BySession(sessionID)
	if !ok {
		return platform.SessionHandle{}, &platform.Error{
			Code: platform.CodeNotFound,
			Msg:  "no artifact binding for session " + sessionID,
			Fix:  "产物会话被删除/未登记；从产物页重新打开会重建会话",
		}
	}
	ref := artifactRefOfItem(it)
	ws, err := w.artifactRuntime(m, ref)
	if err != nil {
		return platform.SessionHandle{}, err
	}
	w.bindSession(sessionID, ref.Root)
	if _, err := m.createIn(ws, sessionID, "", sessionOpts{}); err != nil {
		w.unbindSession(sessionID)
		return platform.SessionHandle{}, fmt.Errorf("resume artifact session %s: %w", sessionID, err)
	}
	return platform.SessionHandle{
		ID:                sessionID,
		PlatformWorkspace: ref.Workspace(),
		CWD:               ref.Root,
		Title:             ref.Title,
		Key:               it.Key,
	}, nil
}

// ensureArtifactSession 按会话 id 取（必要时冷恢复）bridgeSession。
// Deliver 收到的 session 可能来自 attach inbox（会话对象尚未装配）——这里补齐。
func (m *manager) ensureArtifactSession(ctx context.Context, h platform.SessionHandle) (*bridgeSession, error) {
	if bs := m.platformSessionByID(h.ID); bs != nil {
		return bs, nil
	}
	w := m.platformWire()
	if w == nil {
		return nil, &platform.Error{Code: platform.CodeDown, Msg: "platform wire is not started"}
	}
	it, ok := w.registry.BySession(h.ID)
	if !ok {
		return nil, &platform.Error{Code: platform.CodeNotFound, Msg: "no artifact binding for session " + h.ID}
	}
	ref := artifactRefOfItem(it)
	ws, err := w.artifactRuntime(m, ref)
	if err != nil {
		return nil, err
	}
	w.bindSession(h.ID, ref.Root)
	bs, err := m.createIn(ws, h.ID, "", sessionOpts{})
	if err != nil {
		w.unbindSession(h.ID)
		return nil, fmt.Errorf("load artifact session %s: %w", h.ID, err)
	}
	return bs, nil
}

// deliverPlatformTurn 是 platform.ServiceOptions.Deliver。
//
// owner=true：评论/请求来自产物 owner 本人 → 作为一条用户消息进会话（Ask + wakeRun），
// 与项目会话的 ask 命令同一条路径。
// owner=false：不是用户指令 → 只发系统 notice（渲染层展示），**不**触发模型运行，
// 避免把平台/他人的文案变成提示注入面。P0 没有「往运行中的会话追加 system 消息」的
// 内核 API（见注入 TODO），因此 notice 是唯一安全的落点。
func (m *manager) deliverPlatformTurn(ctx context.Context, h platform.SessionHandle, turn platform.UserTurn) error {
	if strings.TrimSpace(turn.Text) == "" {
		return nil
	}
	// 产物会话（registry 绑定）→ platformSessionByID；owner 是普通项目会话 → sessionByID。
	// 第二种是「Agent 在项目会话里做出产物」这条最常走的路：P0 只认产物会话，于是那种
	// 产物的评论永远投不进（daemon 侧表现为 HAI 面板 Offline、评论停在 inbox）。
	if bs := m.platformSessionByID(h.ID); bs != nil {
		return m.deliverIntoSession(ctx, h, bs, turn)
	}
	if bs := m.sessionByID(h.ID); bs != nil {
		return m.deliverIntoSession(ctx, h, bs, turn)
	}
	// 项目会话在装配后可能被切走/淘汰：按 handle 的 workspace 冷恢复一次再投。
	if bs := m.loadProjectOwner(h.PlatformWorkspace, h.ID); bs != nil {
		return m.deliverIntoSession(ctx, h, bs, turn)
	}
	bs, err := m.ensureArtifactSession(ctx, h)
	if err != nil {
		return err
	}
	return m.deliverIntoSession(ctx, h, bs, turn)
}

// deliverIntoSession 是 owner/notice 两种投递口径的唯一实现。
// owner=true：作为一条用户消息进会话并触发模型运行；owner=false：只发 notice，不触发模型。
func (m *manager) deliverIntoSession(ctx context.Context, h platform.SessionHandle, bs *bridgeSession, turn platform.UserTurn) error {
	if bs == nil || bs.s == nil {
		return &platform.Error{Code: platform.CodeNotFound, Msg: "session engine is not loaded: " + h.ID}
	}
	if !turn.Owner {
		m.emitPlatformNotice(h, "wake", turn.Text)
		return nil
	}
	if err := bs.s.Ask(ctx, core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: turn.Text})); err != nil {
		return err
	}
	bs.lastActive.Store(time.Now().UnixMilli())
	bs.wakeRun()
	return nil
}

// attachArtifactOwner 把产物的 owner（普通项目会话）attach 到 daemon。
//
// 产物由项目会话创建时 Ensure 回 OWNED_BY_OTHER（按设计不抢），但 P0 从没 attach 过
// 项目会话 —— daemon 的 `harnesses` 里那条 session 没有 conn，Shell 的 HAI 面板于是
// 永远「Offline」，评论只能进 inbox。
//
// owner 不在内存里时按需冷恢复（loadProjectOwner）：打开产物的人通常正坐在**别的**会话，
// 只认「已装配」等于最常见的路径全 Offline。恢复只发生在磁盘上真实存在的会话上，
// 不会为了「看起来在线」造空会话。
// 返回 attach 成功的 session id（空 = 不适用/失败，调用方照常打开产物）。
func (m *manager) attachArtifactOwner(ctx context.Context, artifactID string) string {
	if m == nil || artifactID == "" {
		return ""
	}
	w := m.platformWire()
	if w == nil {
		return ""
	}
	w.mu.Lock()
	svc := w.service
	w.mu.Unlock()
	if svc == nil {
		return ""
	}
	rec, err := svc.Record(ctx, platform.ArtifactRef{ID: artifactID, Key: platform.ArtifactKeyOf(artifactID)})
	if err != nil {
		fmt.Fprintf(os.Stderr, "platform: read owner of %s: %v\n", artifactID, err)
		return ""
	}
	owner := ""
	if rec.Owner != nil {
		owner = strings.TrimSpace(rec.Owner.Session)
	}
	if owner == "" {
		return ""
	}
	ws := rec.Project
	if ws == "" {
		ws = rec.Root
	}
	// 不要求 owner 会话已经装配：产物基本都是在项目会话里做出来的，而用户打开产物时
	// 正坐在**别的**会话里 —— 只认「已装配」等于最常见的路径全 Offline（2026-11-27 用户报）。
	// 冷恢复一次，Shell 才会看到 online；之后评论走 deliverPlatformTurn 的同一条路。
	if m.loadProjectOwner(ws, owner) == nil {
		return ""
	}
	h := platform.SessionHandle{ID: owner, PlatformWorkspace: ws, CWD: rec.Root, Title: rec.Title}
	if err := svc.AttachExisting(ctx, h); err != nil {
		fmt.Fprintf(os.Stderr, "platform: attach owner session %s (%s): %v\n", owner, rec.ID, err)
		return ""
	}
	fmt.Fprintf(os.Stderr, "platform: owner session attached %s (artifact %s)\n", owner, rec.ID)
	return owner
}

// enrichPlatformChatEvent 给 Shell「请宿主接住这次对话」的事件补上只有宿主知道的两件事：
//
//	ArtifactID —— view 注册表里这个 view 打开的是哪个产物；
//	Session / Workspace —— 这个产物该投给谁、在哪个工作区（record.owner；没有 owner 退到
//	                       产物专属会话；仍认不出就留空，让渲染层把话说清楚）。
//
// 为什么必须在宿主这一侧补：Shell 只发意图（open_session / new_session / comment_summon），
// 它不知道 owner 在哪个工作区、owner 是否还活着。渲染层若拿 session id 去**当前**工作区
// new_session，bridge 会为不存在的 id 造一个同名空会话 ——「Ask HAI 点了没反应」就变成
// 「点开了一个空对话」，两种都是静默失效（2026-12 用户报，所有产物类型通用，不只白板）。
func (m *manager) enrichPlatformChatEvent(ev *platform.PlatformEvent) {
	if m == nil || ev == nil {
		return
	}
	if ev.Type != platform.EventSession && ev.Type != platform.EventAsk {
		return
	}
	w := m.platformWire()
	if w == nil {
		return
	}
	w.mu.Lock()
	adapter := w.adapter
	svc := w.service
	w.mu.Unlock()
	if ev.ViewID != "" && adapter != nil {
		if v, ok := adapter.Views().Get(ev.ViewID); ok {
			if ev.ArtifactID == "" {
				ev.ArtifactID = v.ArtifactID
			}
			// 标题只用于选择器/提示里给人看（Shell 的消息里没有产物标题）。
			if ev.Title == "" {
				ev.Title = v.Title
			}
		}
	}
	// Shell 指名了会话（open_session）：先认这个会话在工作区里的位置。
	if ev.Workspace == "" && ev.Session != "" {
		ev.Workspace = m.sessionWorkspace(ev.Session)
	}
	if (ev.Session != "" && ev.Workspace != "") || ev.ArtifactID == "" || svc == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rec, err := svc.Record(ctx, platform.ArtifactRef{ID: ev.ArtifactID, Key: platform.ArtifactKeyOf(ev.ArtifactID)})
	if err != nil {
		// 读不到 record 不是这个事件的失败（产物可能刚被删/在别的机器）：让事件照常过。
		// 渲染层拿到的是「只有意图、没有去处」，它必须自己说清楚（见 openPlatformChat）。
		return
	}
	// 产物专属会话（registry 里的绑定）：它的工作区就是产物根。
	registrySession := ""
	if it, ok := svc.ByArtifact(ctx, platform.ArtifactKeyOf(ev.ArtifactID)); ok {
		registrySession = strings.TrimSpace(it.SessionID)
	}
	if ev.Session == "" && rec.Owner != nil {
		ev.Session = strings.TrimSpace(rec.Owner.Session)
		if ev.Harness == "" {
			ev.Harness = strings.TrimSpace(rec.Owner.Harness)
		}
	}
	if ev.Session == "" {
		// 没有 owner（或 owner 已被删）：退到产物专属会话，Ask 至少还有个落脚点。
		ev.Session = registrySession
	}
	if ev.Workspace == "" && ev.Session != "" {
		ev.Workspace = m.sessionWorkspace(ev.Session)
	}
	if ev.Workspace == "" && ev.Session != "" {
		// 只有「这个会话确实是 record 认的那个」时才敢用 record 的工作区：record 可能比
		// Shell 的 boot 新（owner 已经换人），配错了就成了跨工作区的幽灵会话。
		switch {
		case rec.Owner != nil && strings.TrimSpace(rec.Owner.Session) == ev.Session:
			ev.Workspace = artifactWorkspace(rec)
		case registrySession != "" && registrySession == ev.Session:
			ev.Workspace = artifactWorkspace(rec)
		}
	}
}

// artifactWorkspace 是产物对话的默认工作区：项目优先（owner 常常是项目会话），否则产物根。
func artifactWorkspace(rec platform.ArtifactRecord) string {
	if rec.Project != "" {
		return rec.Project
	}
	return rec.Root
}

// sessionWorkspace 返回一个**已装配**会话的工作区路径（空 = 本进程没见过它）。
//
// 只读内存：不扫盘、不装配 —— 事件路径不能因为一个冷会话变成磁盘巡检。
func (m *manager) sessionWorkspace(sessionID string) string {
	if m == nil || sessionID == "" {
		return ""
	}
	type entry struct {
		ws   *workspaceRuntime
		path string
	}
	m.mu.Lock()
	list := make([]entry, 0, len(m.workspaces)+len(m.hubRuntimes))
	for p, ws := range m.workspaces {
		list = append(list, entry{ws, p})
	}
	for _, ws := range m.hubRuntimes {
		list = append(list, entry{ws, ws.path})
	}
	m.mu.Unlock()
	found := func(list []entry) string {
		for _, e := range list {
			if e.ws == nil {
				continue
			}
			e.ws.mu.Lock()
			_, ok := e.ws.sessions[sessionID]
			e.ws.mu.Unlock()
			if ok {
				return e.path
			}
		}
		return ""
	}
	if p := found(list); p != "" {
		return p
	}
	// 产物运行时不在 m.workspaces（按产物根登记在 platformWire.runtimes）：产物专属会话
	// 也常常是 Ask 的落脚点，漏了它「产物专属会话」会被判成"不在本进程"。
	if w := m.platformWire(); w != nil {
		w.mu.Lock()
		arts := make([]entry, 0, len(w.runtimes))
		for _, rt := range w.runtimes {
			if rt != nil {
				arts = append(arts, entry{rt, rt.path})
			}
		}
		w.mu.Unlock()
		return found(arts)
	}
	return ""
}

// loadProjectOwner 确保一个**项目会话**在进程里装配着（已是内存态直接返回）。
//
// 只装配磁盘上真的存在的会话：createIn 对不存在的 id 会造一个同名空会话，那样
// Shell 看起来在线，评论却投进了幽灵会话（用户永远看不到）。装配失败/记录不存在 → nil。
func (m *manager) loadProjectOwner(projectPath, sessionID string) *bridgeSession {
	if m == nil || projectPath == "" || sessionID == "" {
		return nil
	}
	if bs := m.sessionByID(sessionID); bs != nil {
		return bs
	}
	// 只在**本进程已登记**的工作区里恢复：产物 record 的 project 可能是临时/已移除目录，
	// 用 m.runtime 会凭空造出一个工作区（它会出现在左栏，比 Offline 更糟）。
	m.mu.Lock()
	ws := m.workspaces[projectPath]
	m.mu.Unlock()
	if ws == nil {
		return nil
	}
	if _, err := os.Stat(filepath.Join(ws.storeDir, sessionID+".jsonl")); err != nil {
		return nil
	}
	bs, err := m.createIn(ws, sessionID, "", sessionOpts{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "platform: load owner session %s in %s: %v\n", sessionID, projectPath, err)
		return nil
	}
	return bs
}

// injectPlatformInstructions 是 platform.ServiceOptions.Inject：adopt 返回的类型说明
// 注入一次（Service 已按 session+key 去重；这里再防重连/重建重复）。
//
// TODO(P0 收尾/P1)：内核没有「向会话追加 system 消息」的导出 API。P0 用 SessionStart
// hook 做系统层注入（覆盖「建会话后第一次 Run 前」这条主路径），并同时发 platform_notice
// 让渲染层可见；会话已经跑起来后的注入只能到达 UI，模型侧要等内核补 API。
func (m *manager) injectPlatformInstructions(ctx context.Context, h platform.SessionHandle, instructions string) error {
	if strings.TrimSpace(instructions) == "" {
		return nil
	}
	bs, err := m.ensureArtifactSession(ctx, h)
	if err != nil {
		// owner 是**项目会话**时它不在产物 registry 里（Ensure 只认 registry，见
		// attachArtifactOwner）—— 直接认内存里的那个会话。以前这里把错误往上抛，
		// 于是「把我的项目会话认领成产物对话会话」会 adopted 成功却报失败。
		bs = m.sessionByID(h.ID)
		if bs == nil {
			return err
		}
	}
	if !m.platformMarkInjected(h.ID) {
		return nil
	}
	m.emitPlatformNotice(h, "adopt", instructions)
	m.installPlatformSystemNote(bs, instructions)
	return nil
}

// installPlatformSystemNote 把说明挂到会话的 SessionStart 注入上（链式，不覆盖已有 hook）。
func (m *manager) installPlatformSystemNote(bs *bridgeSession, text string) {
	if bs == nil || bs.s == nil {
		return
	}
	cur := bs.s.Hooks()
	next := &events.ToolHooks{}
	if cur != nil {
		*next = *cur
	}
	prev := next.SessionStart
	next.SessionStart = func(ctx context.Context, sc events.SessionStartContext) string {
		out := ""
		if prev != nil {
			out = prev(ctx, sc)
		}
		if out != "" {
			out += "\n\n"
		}
		return out + text
	}
	bs.s.SetHooks(next)
}

// platformMarkInjected 返回 true = 第一次注入。
func (m *manager) platformMarkInjected(sessionID string) bool {
	w := m.platformWire()
	if w == nil || sessionID == "" {
		return w != nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.injected == nil {
		w.injected = map[string]bool{}
	}
	if w.injected[sessionID] {
		return false
	}
	w.injected[sessionID] = true
	return true
}

// emitPlatformNotice 是「系统 notice」的桥出口：不进会话历史、不触发模型。
func (m *manager) emitPlatformNotice(h platform.SessionHandle, kind, text string) {
	if m == nil || m.out == nil {
		return
	}
	m.out.writeLine(map[string]any{
		"event_type": "platform_notice",
		"kind":       kind,
		"text":       text,
		"session_id": h.ID,
		"workspace":  h.PlatformWorkspace,
	})
}

// restorePlatformSessions 是启动恢复（P0_IMPL §7）：registry 里已有 sessionId 的项
// 逐个 AttachExisting。失败只记日志 —— 一个坏产物不能把 bridge 启动拖死。
func (m *manager) restorePlatformSessions(ctx context.Context, svc *platform.Service, reg *platform.Registry) {
	if svc == nil || reg == nil {
		return
	}
	for _, it := range reg.All() {
		if it.SessionID == "" {
			continue
		}
		wsName := it.Project
		if wsName == "" {
			wsName = it.Root
		}
		h := platform.SessionHandle{
			ID:                it.SessionID,
			PlatformWorkspace: wsName,
			CWD:               it.Root,
			Title:             it.Title,
			Key:               it.Key,
		}
		if err := svc.AttachExisting(ctx, h); err != nil {
			fmt.Fprintf(os.Stderr, "platform: attach existing session %s (%s): %v\n", it.SessionID, it.Key, err)
			continue
		}
		m.bindPlatformSession(it.SessionID, it.Root)
	}
}

// platformEnsureForOpen 是人打开产物时的会话装配入口（platform.Service.Ensure）。
// 返回会话 id（空 = 没有产物会话；打开本身不受影响）。
func (m *manager) platformEnsureForOpen(ctx context.Context, artifactID, origin string) string {
	w := m.platformWire()
	if w == nil || artifactID == "" {
		return ""
	}
	w.mu.Lock()
	svc := w.service
	w.mu.Unlock()
	if svc == nil {
		return ""
	}
	it, err := svc.Ensure(ctx, platform.ArtifactRef{ID: artifactID, Key: platform.ArtifactKeyOf(artifactID)}, origin)
	if err != nil {
		// OWNED_BY_OTHER 是正常分支（owner 是项目会话）：调用方随后会 attach owner，
		// 不是错误，不打日志免得每次打开产物都刷一条。
		if !platform.IsCode(err, platform.CodeOwnedByOther) {
			fmt.Fprintf(os.Stderr, "platform: ensure artifact session %s: %v\n", artifactID, err)
		}
		return ""
	}
	return it.SessionID
}

// platformCloseSession 在 delete_session 里调用：通知平台解绑（只对产物会话）。
// 失败只记日志 —— 删本地会话不能被网络状态拖住。
func (m *manager) platformCloseSession(sessionID string) {
	w := m.platformWire()
	if w == nil || sessionID == "" {
		return
	}
	w.mu.Lock()
	svc := w.service
	reg := w.registry
	w.mu.Unlock()
	if svc == nil || reg == nil {
		return
	}
	if _, ok := reg.BySession(sessionID); !ok && !svc.Has(sessionID) {
		return // 普通项目会话：不是平台会话，不打扰 daemon
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := svc.Close(ctx, sessionID, "deleted"); err != nil {
		fmt.Fprintf(os.Stderr, "platform: close session %s: %v\n", sessionID, err)
	}
	w.unbindSession(sessionID)
}

// artifactRefOfItem 把 registry 条目还原成 factory 需要的 ref。
func artifactRefOfItem(it platform.Item) platform.ArtifactRef {
	return platform.ArtifactRef{
		ID:      it.ArtifactID,
		Key:     it.Key,
		Root:    it.Root,
		Project: it.Project,
		Title:   it.Title,
		Type:    it.Type,
	}
}

// ---------------- 运行时索引 ----------------

func (w *platformWire) bindSession(sessionID, root string) {
	if sessionID == "" {
		return
	}
	w.mu.Lock()
	if w.sessionRoots == nil {
		w.sessionRoots = map[string]string{}
	}
	w.sessionRoots[sessionID] = root
	w.mu.Unlock()
}

func (w *platformWire) unbindSession(sessionID string) {
	w.mu.Lock()
	delete(w.sessionRoots, sessionID)
	delete(w.injected, sessionID)
	w.mu.Unlock()
}

// bindPlatformSession 是 bindSession 的 manager 入口（启动恢复用）。
func (m *manager) bindPlatformSession(sessionID, root string) {
	if w := m.platformWire(); w != nil {
		w.bindSession(sessionID, root)
	}
}

// platformSession 按 (workspace, session) 找已装配的产物会话。
// 给 m.get 用：产物根不在 m.workspaces，走 m.runtime 会造出一个项目 runtime。
func (m *manager) platformSession(wsPath, id string) *bridgeSession {
	w := m.platformWire()
	if w == nil || id == "" {
		return nil
	}
	w.mu.Lock()
	runtimes := make([]*workspaceRuntime, 0, len(w.runtimes))
	for _, ws := range w.runtimes {
		if ws.path == wsPath {
			runtimes = append(runtimes, ws)
		}
	}
	w.mu.Unlock()
	for _, ws := range runtimes {
		ws.mu.Lock()
		bs := ws.sessions[id]
		ws.mu.Unlock()
		if bs != nil {
			return bs
		}
	}
	return nil
}

// platformSessionByID 按 sessionID 找已装配的产物会话（不看 workspace）。
func (m *manager) platformSessionByID(id string) *bridgeSession {
	w := m.platformWire()
	if w == nil || id == "" {
		return nil
	}
	w.mu.Lock()
	runtimes := make([]*workspaceRuntime, 0, len(w.runtimes))
	for _, ws := range w.runtimes {
		runtimes = append(runtimes, ws)
	}
	w.mu.Unlock()
	for _, ws := range runtimes {
		ws.mu.Lock()
		bs := ws.sessions[id]
		ws.mu.Unlock()
		if bs != nil {
			return bs
		}
	}
	return nil
}

// platformArtifactRoot 返回该 workspace 是否是本进程登记的产物根（execSandbox 用）。
func (m *manager) platformArtifactRoot(workspace string) string {
	w := m.platformWire()
	if w == nil {
		return ""
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ws := range w.runtimes {
		if ws.kind == runtimeArtifact && ws.path == workspace {
			return workspace
		}
	}
	return ""
}

// reportPlatformAgentWrote 上报「Agent 写了产物根下的文件」。
//
// 只在路径确实落在产物根下时发（防止把任意文件上报给平台）。P0 接的是 write_file /
// edit_file 共用的写后钩子；bash 的写入不在 P0 范围（见交付说明）。
func reportPlatformAgentWrote(ctx context.Context, cl *platform.Client, sid, workspace, root, absPath string) {
	if cl == nil || root == "" || absPath == "" {
		return
	}
	abs, err := filepath.Abs(absPath)
	if err != nil {
		return
	}
	base, err := filepath.Abs(root)
	if err != nil {
		return
	}
	rel, err := filepath.Rel(base, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	// 工具 ctx 可能在写成功后立刻取消；上报不该因此丢失，也不该无限等。
	nctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := cl.Notify(nctx, "agent.wrote", platform.AgentWroteParams{
		Paths:  []string{abs},
		Caller: platform.Caller{Session: sid, Workspace: workspace},
	}); err != nil {
		fmt.Fprintf(os.Stderr, "platform: agent.wrote: %v\n", err)
	}
}
