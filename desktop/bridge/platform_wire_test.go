package main

// platform_wire_test.go —— P0-08 bridge 接线的契约测试：命令形状、
// registry 会话列表、事件转发。不启动 daemon（用 nil client 的 adapter 覆盖失败分支）。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/platform"
)

// newPlatformTestWire 造一个「已接线但未连 daemon」的平台运行态。
func newPlatformTestWire(t *testing.T, m *manager) *platformWire {
	t.Helper()
	home := t.TempDir()
	reg := platform.NewRegistry(filepath.Join(home, "artifact_sessions.json"))
	if err := reg.Load(); err != nil {
		t.Fatalf("registry load: %v", err)
	}
	w := &platformWire{
		home:         home,
		registry:     reg,
		events:       make(chan platform.PlatformEvent, 8),
		stopCh:       make(chan struct{}),
		runtimes:     map[string]*workspaceRuntime{},
		sessionRoots: map[string]string{},
		injected:     map[string]bool{},
	}
	// 服务/adapter 只为命令面提供「有对象」的分支；Client=nil 时 view.open 会回
	// PLATFORM_DOWN（正好覆盖 daemon 未就绪的失败形状）。
	// 与 production 的 run() 同一套注入：Factory 必须有（Ensure/EnsureForced 靠它建会话），
	// 其余三条是投递/注入/恢复。少注入一条，测出来的就不是线上形状。
	svc := platform.NewService(platform.ServiceOptions{
		Registry: reg,
		Home:     home,
		Factory:  m,
		Deliver:  m.deliverPlatformTurn,
		Inject:   m.injectPlatformInstructions,
		Resume:   m.ResumeArtifactSession,
	})
	w.service = svc
	w.adapter = platform.NewAdapter(platform.AdapterOptions{Sessions: svc})
	m.platform = w
	return w
}

// TestPlatformStatusCommandShape：daemon.json 未就绪 → {state:starting,error}；
// 可读时带 version/port，但仍不是 ready（没有连接）。
func TestPlatformStatusCommandShape(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)

	m.dispatch(cmd(7, string(cmdPlatformStatus), nil))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] != true {
		t.Fatalf("platform_status 应成功: %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	if data["state"] != "starting" {
		t.Fatalf("state=%v, want starting", data["state"])
	}
	if _, ok := data["error"]; !ok {
		t.Fatalf("daemon.json 缺失时应带 error: %v", data)
	}

	daemon := `{"port":4321,"token":"0123456789abcdef","pid":42,"version":"0.17.0"}`
	if err := os.WriteFile(filepath.Join(w.home, "daemon.json"), []byte(daemon), 0o600); err != nil {
		t.Fatal(err)
	}
	m.dispatch(cmd(8, string(cmdPlatformStatus), nil))
	resp = firstCommandResponse(readLines(buf))
	data, _ = resp["data"].(map[string]any)
	if data["version"] != "0.17.0" || data["port"] != float64(4321) {
		t.Fatalf("daemon.json 字段未透传: %v", data)
	}
	if data["state"] != "starting" {
		t.Fatalf("未连接时 state=%v, want starting", data["state"])
	}
}

// TestPlatformSessionsListsRegistry：platform_sessions 返回 registry 条目（含会话/标题）。
func TestPlatformSessionsListsRegistry(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)

	if _, err := w.registry.Bind(
		"open-artifact://artifact/art_1", "s-1",
		platform.ArtifactRecord{ID: "art_1", Title: "Q4 路演", Type: "slides", Root: "/tmp/art-q4", Project: "/work/acme"},
	); err != nil {
		t.Fatal(err)
	}
	m.dispatch(cmd(9, string(cmdPlatformSessions), nil))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] != true {
		t.Fatalf("platform_sessions 应成功: %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	items, _ := data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%v, want 1 条", data["items"])
	}
	item, _ := items[0].(map[string]any)
	if item["artifactId"] != "art_1" || item["sessionId"] != "s-1" || item["title"] != "Q4 路演" {
		t.Fatalf("registry 字段未透传: %v", item)
	}
}

// TestPlatformOpenUnavailable：没有 client（daemon 未就绪）时 platform_open 必须回
// 分类错误码，而不是空 data 成功。
func TestPlatformOpenUnavailable(t *testing.T) {
	m, buf := testManager(t)
	newPlatformTestWire(t, m)

	m.dispatch(cmd(10, string(cmdPlatformOpen), map[string]any{"artifact_id": "art_1"}))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] == true {
		t.Fatalf("没有客户端时 open 不应成功: %v", resp)
	}
	if resp["code"] != string(platform.CodeDown) {
		t.Fatalf("code=%v, want %s", resp["code"], platform.CodeDown)
	}

	// 缺 artifact_id 是 invalid_argument（不是 PLATFORM_DOWN）。
	m.dispatch(cmd(11, string(cmdPlatformOpen), nil))
	resp = firstCommandResponse(readLines(buf))
	if resp["code"] != string(platform.CodeInvalidArg) {
		t.Fatalf("缺参数 code=%v, want %s", resp["code"], platform.CodeInvalidArg)
	}
}

// TestPlatformCloseLocalView：close 是幂等的本地登记移除（不依赖连接）。
func TestPlatformCloseLocalView(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)
	w.adapter.Views().Add(platform.ViewEntry{ViewID: "v1", ArtifactID: "art_1", Title: "T"})

	m.dispatch(cmd(12, string(cmdPlatformClose), map[string]any{"view_id": "v1"}))
	resp := firstCommandResponse(readLines(buf))
	data, _ := resp["data"].(map[string]any)
	if resp["ok"] != true || data["closed"] != true {
		t.Fatalf("close 应移除已登记 view: %v", resp)
	}
	if _, ok := w.adapter.Views().Get("v1"); ok {
		t.Fatal("close 后 view 仍在 registry")
	}
	// 再关一次：幂等成功（closed=false）。
	m.dispatch(cmd(13, string(cmdPlatformClose), map[string]any{"view_id": "v1"}))
	resp = firstCommandResponse(readLines(buf))
	data, _ = resp["data"].(map[string]any)
	if resp["ok"] != true || data["closed"] != false {
		t.Fatalf("重复 close 应幂等: %v", resp)
	}
}

// TestPlatformGotoValidation：view_id/hash 必填。
func TestPlatformGotoValidation(t *testing.T) {
	m, buf := testManager(t)
	newPlatformTestWire(t, m)

	m.dispatch(cmd(14, string(cmdPlatformGoto), map[string]any{"view_id": "v1"}))
	resp := firstCommandResponse(readLines(buf))
	if resp["ok"] == true || resp["code"] != string(platform.CodeInvalidArg) {
		t.Fatalf("缺 hash 应 invalid_argument: %v", resp)
	}
}

// TestPlatformEventShape：Emit → {event_type:platform_event, data:{...}}，JSON 字段
// 按 platform.PlatformEvent 的 tag（camelCase）。
func TestPlatformEventShape(t *testing.T) {
	m, buf := testManager(t)

	m.emitPlatformEvent(platform.PlatformEvent{
		Type:       platform.EventOpen,
		ViewID:     "v1",
		ArtifactID: "art_1",
		EmbedURL:   "http://127.0.0.1:1/embed",
		Title:      "Q4 路演",
	})
	lines := readLines(buf)
	if len(lines) != 1 {
		t.Fatalf("lines=%v, want 1", lines)
	}
	if lines[0]["event_type"] != "platform_event" {
		t.Fatalf("event_type=%v", lines[0]["event_type"])
	}
	data, _ := lines[0]["data"].(map[string]any)
	if data["type"] != "open" || data["viewId"] != "v1" || data["artifactId"] != "art_1" {
		t.Fatalf("事件字段未按 Go tag 输出: %v", data)
	}
	if data["embedUrl"] != "http://127.0.0.1:1/embed" || data["title"] != "Q4 路演" {
		t.Fatalf("事件字段未按 Go tag 输出: %v", data)
	}
}

// TestPlatformChatEventCarriesTarget：Shell 的 Ask HAI（open_session）/「Start a session」
// （new_session）事件必须带着「投给谁」出门 —— 宿主补 ArtifactID + Session + Workspace。
//
// 历史（2026-12 用户报「Ask HAI 点了没反应」，所有产物类型通用）：adapter 收到了事件，
// Electron 的 ipc 又把它按「不认识的 type」丢掉，于是什么都没发生；即使不丢，Shell 给的
// 也只有 session id —— renderer 拿它去**当前**工作区 new_session 会造一个同名空会话。
func TestPlatformChatEventCarriesTarget(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)
	// 产物 record：owner 是一个项目会话（最常见的情形）。
	dir := filepath.Join(w.home, "artifacts")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	rec := `{"id":"art_x","root":"/tmp/art-x","project":"/ws/proj","owner":{"session":"s_owner","harness":"HAI"}}`
	if err := os.WriteFile(filepath.Join(dir, "art_x.json"), []byte(rec), 0o600); err != nil {
		t.Fatalf("record: %v", err)
	}
	w.adapter.Views().Add(platform.ViewEntry{ViewID: "v1", ArtifactID: "art_x"})

	// ① open_session：Shell 给了 session，但不知道它在哪个工作区 → 用 record 的 project。
	m.emitPlatformEvent(platform.PlatformEvent{
		Type: platform.EventSession, ViewID: "v1", Action: platform.SessionOpen,
		Session: "s_owner", Harness: "HAI",
	})
	lines := readLines(buf)
	if len(lines) != 1 {
		t.Fatalf("lines=%v, want 1", lines)
	}
	data, _ := lines[0]["data"].(map[string]any)
	if data["action"] != platform.SessionOpen || data["artifactId"] != "art_x" {
		t.Fatalf("session 事件缺 action/artifactId: %v", data)
	}
	if data["session"] != "s_owner" || data["workspace"] != "/ws/proj" {
		t.Fatalf("session 事件缺 session/workspace: %v", data)
	}

	// ② new_session：Shell 只知道 prompt → owner 与工作区都由宿主补。
	buf.Reset()
	m.emitPlatformEvent(platform.PlatformEvent{
		Type: platform.EventSession, ViewID: "v1", Action: platform.SessionNew, Prompt: "Take over artifact",
	})
	data, _ = readLines(buf)[0]["data"].(map[string]any)
	if data["prompt"] != "Take over artifact" || data["session"] != "s_owner" || data["workspace"] != "/ws/proj" {
		t.Fatalf("new_session 事件缺 prompt/session/workspace: %v", data)
	}

	// ③ comment_summon（ask）：同样落到 owner 会话。
	buf.Reset()
	m.emitPlatformEvent(platform.PlatformEvent{Type: platform.EventAsk, ViewID: "v1", Text: "改一下标题"})
	data, _ = readLines(buf)[0]["data"].(map[string]any)
	if data["text"] != "改一下标题" || data["session"] != "s_owner" || data["workspace"] != "/ws/proj" {
		t.Fatalf("ask 事件缺 text/session/workspace: %v", data)
	}

	// ④ 没有 owner 的产物：退到 registry 里的产物专属会话，工作区是产物根。
	rec2 := `{"id":"art_y","root":"/tmp/art-y"}`
	if err := os.WriteFile(filepath.Join(dir, "art_y.json"), []byte(rec2), 0o600); err != nil {
		t.Fatalf("record 2: %v", err)
	}
	if err := w.registry.Put(platform.Item{
		ArtifactID: "art_y", Key: platform.ArtifactKeyOf("art_y"), SessionID: "s_art", Root: "/tmp/art-y",
	}); err != nil {
		t.Fatalf("registry put: %v", err)
	}
	w.adapter.Views().Add(platform.ViewEntry{ViewID: "v2", ArtifactID: "art_y"})
	buf.Reset()
	m.emitPlatformEvent(platform.PlatformEvent{Type: platform.EventAsk, ViewID: "v2", Text: "看这里"})
	data, _ = readLines(buf)[0]["data"].(map[string]any)
	if data["session"] != "s_art" || data["workspace"] != "/tmp/art-y" {
		t.Fatalf("无 owner 的产物应退到产物专属会话: %v", data)
	}
}

// TestPlatformSessionPickSessionModeGuards：mode=session 是「把这个已有会话认领成产物的
// 对话会话」（项目会话不进 registry，见 Service.AdoptHandle）。没有 daemon 时 adopt 必然
// 失败 —— 这里钉的是**守卫**：认不出的会话必须 not_found，绝不能交给 new_session
// 去造一个同名空会话（那正是「Ask HAI 点开一个空对话」的形态）。
func TestPlatformSessionPickSessionModeGuards(t *testing.T) {
	m, buf := testManager(t)
	_ = newPlatformTestWire(t, m)
	ws := m.runtime(t.TempDir())
	bs, err := m.createIn(ws, "s-ask-pick", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}

	m.dispatch(cmd(91, string(cmdPlatformSessionPick), map[string]any{
		"artifact_id": "art_pick09", "mode": "session", "session_id": "s-nope",
	}))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] == true {
		t.Fatalf("未知会话必须失败: %v", resp)
	}
	if code, _ := resp["code"].(string); code != string(platform.CodeNotFound) {
		t.Fatalf("code = %q, want %q", code, platform.CodeNotFound)
	}

	// 真实会话要能过守卫（再往下就是 attach/adopt；没有 daemon ⇒ PLATFORM_DOWN）。
	m.dispatch(cmd(92, string(cmdPlatformSessionPick), map[string]any{
		"artifact_id": "art_pick09", "mode": "session", "session_id": bs.id,
	}))
	resp = firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] == true {
		t.Fatalf("无 daemon 时 attach 必然失败（不是守卫失败）: %v", resp)
	}
	if code, _ := resp["code"].(string); code != string(platform.CodeDown) {
		t.Fatalf("code = %q, want %q（说明守卫把真实会话判死了）", code, platform.CodeDown)
	}
}

// TestPlatformSessionPickArtifactIsUniqueBinding：产物专属会话是**唯一绑定**。
// mode=artifact 必须复用 registry 里那个会话，绝不"基于产物再新建一个"——那会把旧会话
// 解绑、聊天从 UI 里消失（2026-12 用户明确：基于产物不允许新建会话）。
func TestPlatformSessionPickArtifactIsUniqueBinding(t *testing.T) {
	m, buf := testManager(t)
	w := newPlatformTestWire(t, m)
	root := t.TempDir()
	seedArtifactRecord(t, w.home, "art_uniq01", root, "唯一绑定")

	pick := func(id int) string {
		t.Helper()
		m.dispatch(cmd(id, string(cmdPlatformSessionPick), map[string]any{
			"artifact_id": "art_uniq01", "mode": "artifact",
		}))
		resp := firstCommandResponse(readLines(buf))
		if resp == nil || resp["ok"] != true {
			t.Fatalf("artifact = %v", resp)
		}
		data, _ := resp["data"].(map[string]any)
		sid, _ := data["session_id"].(string)
		return sid
	}
	first := pick(93)
	if first == "" {
		t.Fatal("artifact 模式没建出产物会话")
	}
	second := pick(94)
	if second != first {
		t.Fatalf("产物专属会话必须唯一：first=%q second=%q", first, second)
	}
	if it, ok := w.registry.ByArtifact("art_uniq01"); !ok || it.SessionID != first {
		t.Fatalf("registry 绑定 = %+v, want %q", it, first)
	}
	// 不认识的 mode 一律拒绝（不要把 artifact-new 这类值静默降级成别的语义）。
	m.dispatch(cmd(95, string(cmdPlatformSessionPick), map[string]any{
		"artifact_id": "art_uniq01", "mode": "artifact-new",
	}))
	resp := firstCommandResponse(readLines(buf))
	if resp == nil || resp["ok"] == true {
		t.Fatalf("artifact-new 必须被拒绝（唯一绑定）: %v", resp)
	}
	if code, _ := resp["code"].(string); code != string(platform.CodeInvalidArg) {
		t.Fatalf("code = %q, want %q", code, platform.CodeInvalidArg)
	}
}

// TestPlatformWireEmitNonBlocking：Emit 队列满时必须丢弃而不是阻塞 adapter 读循环。
func TestPlatformWireEmitNonBlocking(t *testing.T) {
	w := &platformWire{events: make(chan platform.PlatformEvent, 1)}
	w.emit(platform.PlatformEvent{Type: platform.EventReady})
	done := make(chan struct{})
	go func() {
		w.emit(platform.PlatformEvent{Type: platform.EventSaved}) // 队列已满
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Emit 在队列满时阻塞了（读循环会被拖死）")
	}
	if w.dropped.Load() != 1 {
		t.Fatalf("dropped=%d, want 1", w.dropped.Load())
	}
}

// 产物由**普通项目会话**创建时（Ensure 回 OWNED_BY_OTHER，不抢），评论必须能进那个会话。
// 之前 deliverPlatformTurn 只认产物会话：项目会话做出来的产物的评论永远投不进去，
// daemon 侧 HAI 面板也就永远 Offline（2026-11-27 用户报）。
func TestPlatformWakeDeliversIntoOwningProjectSession(t *testing.T) {
	m, _ := testManager(t)
	ws := m.runtime(t.TempDir())
	bs, err := m.createIn(ws, "s-owner-slides", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}
	h := platform.SessionHandle{ID: bs.id, PlatformWorkspace: ws.path, CWD: ws.path, Title: "Slides 示例"}
	text := "[Open Artifact] Slides 示例 · 评论\n\n```text\n你好\n```"
	if err := m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{
		Text:  text,
		Owner: true,
		Key:   platform.ArtifactKeyOf("art_owner000000001"),
	}); err != nil {
		t.Fatalf("deliverPlatformTurn: %v", err)
	}
	msgs := bs.s.History()
	if len(msgs) == 0 {
		t.Fatal("owner wake did not land in the project session")
	}
	last := msgs[len(msgs)-1]
	if last.Role != core.User {
		t.Fatalf("last message role = %q, want user", last.Role)
	}
	if len(last.Content) == 0 || !strings.Contains(last.Content[0].Content, "你好") {
		t.Fatalf("last message = %+v, want the comment text", last.Content)
	}
}

// 非 owner（协作方/系统）仍然只发 notice：不进会话历史，也不触发模型。
func TestPlatformWakeFromNonOwnerStaysNoticeForProjectSession(t *testing.T) {
	m, _ := testManager(t)
	ws := m.runtime(t.TempDir())
	bs, err := m.createIn(ws, "s-owner-notice", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}
	before := len(bs.s.History())
	h := platform.SessionHandle{ID: bs.id, PlatformWorkspace: ws.path, CWD: ws.path, Title: "Slides 示例"}
	if err := m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{
		Text:  "[Open Artifact] Slides 示例 · 评论\n\n```text\n别人说的话\n```",
		Owner: false,
	}); err != nil {
		t.Fatalf("deliverPlatformTurn: %v", err)
	}
	if got := len(bs.s.History()); got != before {
		t.Fatalf("non-owner wake changed session messages: %d → %d", before, got)
	}
}

// 未装配的 owner 不能静默吞：投递必须报错（Service 会留在队列里等下次 attach）。
func TestPlatformWakeUnknownSessionErrors(t *testing.T) {
	m, _ := testManager(t)
	h := platform.SessionHandle{ID: "s-not-loaded", PlatformWorkspace: t.TempDir(), CWD: t.TempDir(), Title: "x"}
	err := m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{Text: "hi", Owner: true})
	if err == nil {
		t.Fatal("wake to an unknown session must return an error (so it gets queued)")
	}
}

// 打开产物时 owner 项目会话**不在内存里**（用户正坐在别的会话）：必须能冷恢复它，
// 否则最常见的路径永远 Offline。这里先落盘再把它从内存摘掉，模拟「切走/淘汰」。
func TestPlatformWakeLoadsUnloadedProjectOwner(t *testing.T) {
	m, _ := testManager(t)
	dir := t.TempDir()
	ws := m.runtime(dir)
	bs, err := m.createIn(ws, "s-owner-cold", "", sessionOpts{})
	if err != nil {
		t.Fatalf("createIn: %v", err)
	}
	if err := bs.s.Persist(context.Background()); err != nil {
		t.Fatalf("persist: %v", err)
	}
	ws.mu.Lock()
	delete(ws.sessions, bs.id)
	ws.mu.Unlock()
	if m.sessionByID(bs.id) != nil {
		t.Fatal("session still loaded; test setup is wrong")
	}

	h := platform.SessionHandle{ID: bs.id, PlatformWorkspace: dir, CWD: dir, Title: "Slides 示例"}
	if err := m.deliverPlatformTurn(context.Background(), h, platform.UserTurn{
		Text:  "[Open Artifact] Slides 示例 · 评论\n\n```text\n冷启动后的评论\n```",
		Owner: true,
	}); err != nil {
		t.Fatalf("deliverPlatformTurn: %v", err)
	}
	loaded := m.sessionByID(bs.id)
	if loaded == nil {
		t.Fatal("unloaded owner session was not cold-restored")
	}
	hist := loaded.s.History()
	if len(hist) == 0 || !strings.Contains(hist[len(hist)-1].Content[0].Content, "冷启动后的评论") {
		t.Fatalf("comment did not land in the restored session: %+v", hist)
	}
}

// 磁盘上没有这个会话时不能造一个同名空会话：Shell 会假在线，评论投进幽灵。
func TestLoadProjectOwnerDoesNotCreatePhantom(t *testing.T) {
	m, _ := testManager(t)
	dir := t.TempDir()
	if bs := m.loadProjectOwner(dir, "s-not-on-disk"); bs != nil {
		t.Fatal("loadProjectOwner created a session that does not exist on disk")
	}
	if m.sessionByID("s-not-on-disk") != nil {
		t.Fatal("a phantom session was registered")
	}
}
