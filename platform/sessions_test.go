package platform

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// fakeFactory 是 SessionFactory 的替身：记录调用次数，可加延迟制造并发窗口。
type fakeFactory struct {
	mu        sync.Mutex
	calls     int
	delay     time.Duration
	handle    SessionHandle
	lastRef   ArtifactRef
	err       error
	resumeErr error
}

func (f *fakeFactory) CreateArtifactSession(_ context.Context, ref ArtifactRef, origin string) (SessionHandle, error) {
	f.mu.Lock()
	f.calls++
	f.lastRef = ref
	f.mu.Unlock()
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	if f.err != nil {
		return SessionHandle{}, f.err
	}
	h := f.handle
	if h.ID == "" {
		h.ID = "s_new"
	}
	if h.PlatformWorkspace == "" {
		h.PlatformWorkspace = ref.Workspace()
	}
	if h.Title == "" {
		h.Title = ref.Title
	}
	if h.Key == "" {
		h.Key = ref.Key
	}
	return h, nil
}

// ResumeArtifactSession 让 fakeFactory 实现 SessionResumer（离线会话唤醒路径）。
func (f *fakeFactory) ResumeArtifactSession(_ context.Context, id string) (SessionHandle, error) {
	if f.resumeErr != nil {
		return SessionHandle{}, f.resumeErr
	}
	return SessionHandle{ID: id, PlatformWorkspace: "/ws"}, nil
}

func (f *fakeFactory) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// newTestService 起假 daemon + registry + service。
type serviceHarness struct {
	d        *testDaemon
	client   *Client
	reg      *Registry
	home     string
	factory  *fakeFactory
	service  *Service
	mu       sync.Mutex
	turns    []UserTurn
	injected []string
}

func newServiceHarness(t *testing.T, factory *fakeFactory) *serviceHarness {
	t.Helper()
	h := &serviceHarness{d: newTestDaemon(t), factory: factory}
	h.d.respond = func(_ context.Context, m rpcMessage) (any, *rpcError) {
		switch m.Method {
		case "session.attach":
			var p AttachParams
			_ = json.Unmarshal(m.Params, &p)
			return AttachResult{
				Key: ArtifactKeyOf("art_1"),
				Inbox: []json.RawMessage{
					json.RawMessage(`{"text":"inbox 里的第一条","source":{"from":{"kind":"owner"}}}`),
				},
			}, nil
		case "tools.call":
			var p ToolCallParams
			_ = json.Unmarshal(m.Params, &p)
			if p.Name == "Artifact" {
				if action, _ := p.Arguments["action"].(string); action == "adopt" {
					return map[string]any{"instructions": "这是产物 Q4 路演的说明"}, nil
				}
			}
			return map[string]any{"ok": true}, nil
		case "session.detach":
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	h.client, h.home = h.d.runTestClient(Options{})
	if err := os.MkdirAll(filepath.Join(h.home, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := ArtifactRecord{ID: "art_1", Title: "Q4 路演", Type: "slides", Root: "/r/q4", Project: "/work/acme"}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(h.home, "artifacts", "art_1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	h.reg = NewRegistry(filepath.Join(t.TempDir(), "platform", "artifact_sessions.json"))
	if err := h.reg.Load(); err != nil {
		t.Fatal(err)
	}
	h.service = NewService(ServiceOptions{
		Client:   h.client,
		Registry: h.reg,
		Factory:  factory,
		Home:     h.home,
		Deliver: func(_ context.Context, _ SessionHandle, turn UserTurn) error {
			h.mu.Lock()
			h.turns = append(h.turns, turn)
			h.mu.Unlock()
			return nil
		},
		Inject: func(_ context.Context, _ SessionHandle, instructions string) error {
			h.mu.Lock()
			h.injected = append(h.injected, instructions)
			h.mu.Unlock()
			return nil
		},
	})
	return h
}

func (h *serviceHarness) deliveredTurns() []UserTurn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]UserTurn(nil), h.turns...)
}

func (h *serviceHarness) injectedInstructions() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.injected...)
}

func TestEnsureCreatesOneSessionAndAdopts(t *testing.T) {
	h := newServiceHarness(t, &fakeFactory{})
	ref := ArtifactRef{ID: "art_1", Key: ArtifactKeyOf("art_1")}
	it, err := h.service.Ensure(context.Background(), ref, "s_origin")
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if it.SessionID != "s_new" || it.ArtifactID != "art_1" || it.Title != "Q4 路演" || it.Type != "slides" {
		t.Fatalf("Ensure item = %+v", it)
	}
	if it.Root != "/r/q4" || it.Project != "/work/acme" || it.OriginSessionID != "s_origin" {
		t.Fatalf("Ensure record fields = %+v", it)
	}
	if h.factory.callCount() != 1 {
		t.Fatalf("factory calls = %d, want 1", h.factory.callCount())
	}
	// Ensure 的入参只有 id+key：root/project/title/type 必须从 record 合并进 ref，
	// 否则真机会在 artifactRuntime 里报「record 没有 root」。
	if ref := h.factory.lastRef; ref.Root != "/r/q4" || ref.Project != "/work/acme" || ref.Title != "Q4 路演" || ref.Type != "slides" {
		t.Fatalf("factory ref = %+v", ref)
	}
	if got := h.injectedInstructions(); len(got) != 1 || got[0] == "" {
		t.Fatalf("adopt instructions = %v", got)
	}
	// attach 回的 inbox 必须投递（并且是 owner → 用户消息）。
	turns := h.deliveredTurns()
	if len(turns) != 1 || !turns[0].Owner {
		t.Fatalf("inbox turns = %+v", turns)
	}
	if _, ok := h.reg.BySession("s_new"); !ok {
		t.Fatal("session binding not persisted")
	}

	// 第二次 Ensure 直接命中 registry：不再建会话、不再 adopt。
	it2, err := h.service.Ensure(context.Background(), ref, "s_origin")
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if it2.SessionID != it.SessionID {
		t.Fatalf("second Ensure session = %q, want %q", it2.SessionID, it.SessionID)
	}
	if h.factory.callCount() != 1 {
		t.Fatalf("second Ensure created another session (%d calls)", h.factory.callCount())
	}
	if got := h.injectedInstructions(); len(got) != 1 {
		t.Fatalf("adopt instructions injected %d times, want 1", len(got))
	}
}

func TestEnsureIsSingleflight(t *testing.T) {
	factory := &fakeFactory{delay: 60 * time.Millisecond}
	h := newServiceHarness(t, factory)
	ref := ArtifactRef{ID: "art_1", Key: ArtifactKeyOf("art_1")}

	const n = 8
	results := make([]ArtifactSession, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = h.service.Ensure(context.Background(), ref, "s_origin")
		}(i)
	}
	wg.Wait()

	if got := factory.callCount(); got != 1 {
		t.Fatalf("factory calls = %d, want 1 (singleflight)", got)
	}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("Ensure #%d: %v", i, errs[i])
		}
		if results[i].SessionID != "s_new" {
			t.Fatalf("Ensure #%d session = %q", i, results[i].SessionID)
		}
	}
	if items := h.reg.All(); len(items) != 1 {
		t.Fatalf("registry items = %d, want 1", len(items))
	}
}

func TestEnsureDoesNotStealOwner(t *testing.T) {
	factory := &fakeFactory{}
	h := newServiceHarness(t, factory)
	// 产物 owner 是一个项目会话（不是我们的产物会话）。
	rec := ArtifactRecord{
		ID: "art_1", Title: "Q4 路演", Root: "/r/q4",
		Owner: &ArtifactOwner{Session: "s_project_chat", Harness: HarnessName},
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(h.home, "artifacts", "art_1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := h.service.Ensure(context.Background(), ArtifactRef{ID: "art_1"}, "")
	if !IsCode(err, CodeOwnedByOther) {
		t.Fatalf("Ensure = %v (%s), want OWNED_BY_OTHER", err, CodeOf(err))
	}
	if factory.callCount() != 0 {
		t.Fatal("Ensure created a session for an artifact owned by another session")
	}
	if len(h.reg.All()) != 0 {
		t.Fatal("Ensure wrote a binding for an artifact it does not own")
	}
}

// Record 是 bridge 判断「owner 是不是已装配的项目会话」的入口：产物由项目会话创建时，
// 打开产物要把那个会话 attach 给 daemon（否则 Shell 的 HAI 面板永远 Offline）。
func TestRecordExposesProjectOwner(t *testing.T) {
	h := newServiceHarness(t, &fakeFactory{})
	rec := ArtifactRecord{
		ID: "art_1", Title: "Q4 路演", Root: "/r/q4", Project: "/p/go-code",
		Owner: &ArtifactOwner{Session: "s_project_chat", Harness: HarnessName},
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(h.home, "artifacts", "art_1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := h.service.Record(context.Background(), ArtifactRef{ID: "art_1"})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if got.Owner == nil || got.Owner.Session != "s_project_chat" {
		t.Fatalf("owner = %+v, want s_project_chat", got.Owner)
	}
	if got.Project != "/p/go-code" || got.Root != "/r/q4" {
		t.Fatalf("record = %+v, want project/root preserved", got)
	}
}

// 项目会话 owner 被 attach（为了让 Shell 在线）之后，Ensure 仍然**不能**把它绑进产物
// registry：那条路后续会用 artifactRuntime 装配同名会话（另一个 store），消息会进空会话。
func TestEnsureDoesNotBindTrackedProjectOwner(t *testing.T) {
	factory := &fakeFactory{}
	h := newServiceHarness(t, factory)
	rec := ArtifactRecord{
		ID: "art_1", Title: "Q4 路演", Root: "/r/q4",
		Owner: &ArtifactOwner{Session: "s_project_chat", Harness: HarnessName},
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(h.home, "artifacts", "art_1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.service.AttachExisting(context.Background(), SessionHandle{ID: "s_project_chat", PlatformWorkspace: "/p", Title: "chat"}); err != nil {
		t.Fatalf("AttachExisting: %v", err)
	}
	_, err := h.service.Ensure(context.Background(), ArtifactRef{ID: "art_1"}, "")
	if !IsCode(err, CodeOwnedByOther) {
		t.Fatalf("Ensure = %v (%s), want OWNED_BY_OTHER", err, CodeOf(err))
	}
	if factory.callCount() != 0 {
		t.Fatal("Ensure created an artifact session for a project-session owner")
	}
	if items := h.reg.All(); len(items) != 0 {
		t.Fatalf("registry = %+v, want no binding for a project-session owner", items)
	}
}

func TestEnsureBindsWhenOwnerIsOurSession(t *testing.T) {
	factory := &fakeFactory{}
	h := newServiceHarness(t, factory)
	// 我们的产物会话 s_ours 已经存在（registry 有记录）。
	if err := h.reg.Put(h.reg.NewItem(ArtifactKeyOf("art_other"), "s_ours", ArtifactRecord{ID: "art_other"})); err != nil {
		t.Fatal(err)
	}
	rec := ArtifactRecord{
		ID: "art_1", Title: "Q4 路演", Root: "/r/q4",
		Owner: &ArtifactOwner{Session: "s_ours", Harness: HarnessName},
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(h.home, "artifacts", "art_1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	it, err := h.service.Ensure(context.Background(), ArtifactRef{ID: "art_1"}, "")
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if it.SessionID != "s_ours" {
		t.Fatalf("Ensure bound to %q, want the owner s_ours", it.SessionID)
	}
	if factory.callCount() != 0 {
		t.Fatal("owner was already ours; must not create a new session")
	}
	if got, ok := h.reg.ByKey(ArtifactKeyOf("art_1")); !ok || got.SessionID != "s_ours" {
		t.Fatalf("registry binding = %+v ok=%v", got, ok)
	}
}

func TestEnsureMissingRecordIsAnError(t *testing.T) {
	h := newServiceHarness(t, &fakeFactory{})
	_, err := h.service.Ensure(context.Background(), ArtifactRef{ID: "art_missing"}, "")
	if !IsCode(err, CodeNotFound) {
		t.Fatalf("Ensure = %v (%s), want NOT_FOUND", err, CodeOf(err))
	}
}

func TestServiceCloseClearsBinding(t *testing.T) {
	h := newServiceHarness(t, &fakeFactory{})
	it, err := h.service.Ensure(context.Background(), ArtifactRef{ID: "art_1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.service.Close(context.Background(), it.SessionID, "user deleted session"); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if h.service.Has(it.SessionID) {
		t.Fatal("session still tracked after Close")
	}
	bound, ok := h.reg.ByKey(ArtifactKeyOf("art_1"))
	if !ok {
		t.Fatal("artifact item disappeared when the session was deleted")
	}
	if bound.SessionID != "" || bound.ArtifactMissing {
		t.Fatalf("binding after Close = %+v", bound)
	}
	// 平台没有「owner 置空」接口：record 仍指向那个已删除的会话。
	rec := ArtifactRecord{
		ID: "art_1", Title: "Q4 路演", Root: "/r/q4",
		Owner: &ArtifactOwner{Session: it.SessionID, Harness: HarnessName},
	}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(filepath.Join(h.home, "artifacts", "art_1.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// bridge 重建会话时会给出新 id。
	h.factory.mu.Lock()
	h.factory.handle = SessionHandle{ID: "s_new2"}
	h.factory.mu.Unlock()

	// 下一次 Ensure 必须自愈（重建会话 + adopt），而不是永远 OWNED_BY_OTHER。
	it2, err := h.service.Ensure(context.Background(), ArtifactRef{ID: "art_1"}, "")
	if err != nil {
		t.Fatalf("Ensure after Close with stale owner: %v", err)
	}
	if it2.SessionID == it.SessionID || it2.SessionID == "" {
		t.Fatalf("Ensure reused the deleted session: %q vs %q", it2.SessionID, it.SessionID)
	}
	if h.factory.callCount() != 2 {
		t.Fatalf("factory calls = %d, want 2 (recreate after delete)", h.factory.callCount())
	}
	if len(h.reg.All()) != 1 {
		t.Fatalf("registry items = %d, want 1", len(h.reg.All()))
	}
}

func TestServiceDeliverQueuesWhenOffline(t *testing.T) {
	h := newServiceHarness(t, &fakeFactory{})
	turn := UserTurn{Text: "改了标题", Key: ArtifactKeyOf("art_1"), Owner: true}

	status, err := h.service.Deliver(context.Background(), "s_offline", turn, false)
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if status != WakeQueued {
		t.Fatalf("Deliver = %q, want queued", status)
	}
	if h.service.Pending("s_offline") != 1 {
		t.Fatalf("pending = %d, want 1", h.service.Pending("s_offline"))
	}

	// 会话上线（Track）后不会再自动补投：队列由 Resume/attach 触发 —— 走 Resume 验一次。
	status, err = h.service.Deliver(context.Background(), "s_offline", UserTurn{Text: "第二条"}, true)
	if err != nil {
		t.Fatalf("Deliver with resume: %v", err)
	}
	if status != WakeDelivered {
		t.Fatalf("Deliver with resume = %q, want delivered", status)
	}
	if !h.service.Has("s_offline") {
		t.Fatal("Resume did not track the session")
	}
	// Resume 里 drain 了之前排队的那条。
	turns := h.deliveredTurns()
	if len(turns) < 2 {
		t.Fatalf("delivered turns = %d, want >= 2 (queue drained)", len(turns))
	}
}

func TestServiceAttachExistingRestores(t *testing.T) {
	h := newServiceHarness(t, &fakeFactory{})
	h.service.Track(SessionHandle{ID: "s_new", PlatformWorkspace: "/ws"})
	if err := h.service.AttachExisting(context.Background(), SessionHandle{ID: "s_new", PlatformWorkspace: "/ws"}); err != nil {
		t.Fatalf("AttachExisting: %v", err)
	}
	live := h.service.Live()
	if len(live) != 1 || live[0].ID != "s_new" {
		t.Fatalf("Live = %+v", live)
	}
	// attach 的 inbox 被投递。
	if turns := h.deliveredTurns(); len(turns) != 1 {
		t.Fatalf("inbox turns after AttachExisting = %+v", turns)
	}
} // attach 必须重投我们自己的离线队列：项目会话 owner 在「引擎未装配」时会入队，
// 下一次打开产物重新 attach（bridge 的 attachArtifactOwner）要把它放出来，否则评论静默滞留。
func TestAttachExistingDrainsQueuedTurns(t *testing.T) {
	h := newServiceHarness(t, &fakeFactory{})
	turn := UserTurn{Text: "排队的一条评论", Owner: true, Key: ArtifactKeyOf("art_1")}
	if status, err := h.service.Deliver(context.Background(), "s_offline", turn, false); err != nil || status != WakeQueued {
		t.Fatalf("Deliver = %q, %v; want queued", status, err)
	}
	if h.service.Pending("s_offline") != 1 {
		t.Fatalf("pending = %d, want 1", h.service.Pending("s_offline"))
	}
	if err := h.service.AttachExisting(context.Background(), SessionHandle{ID: "s_offline", PlatformWorkspace: "/ws", Title: "slides"}); err != nil {
		t.Fatalf("AttachExisting: %v", err)
	}
	if got := h.service.Pending("s_offline"); got != 0 {
		t.Fatalf("pending after attach = %d, want 0 (queue not drained)", got)
	}
	found := false
	for _, got := range h.deliveredTurns() {
		if got.Text == turn.Text {
			found = true
		}
	}
	if !found {
		t.Fatalf("queued turn was not delivered: %+v", h.deliveredTurns())
	}
}
