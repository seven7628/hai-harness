package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// ArtifactRef 是创建一个产物会话所需的最小信息（来自平台 record）。
type ArtifactRef struct {
	ID      string
	Key     string
	Root    string
	Project string
	Title   string
	Type    string
}

// Workspace 返回平台 workspace：项目优先，否则产物根目录。
func (r ArtifactRef) Workspace() string {
	if r.Project != "" {
		return r.Project
	}
	return r.Root
}

// SessionHandle 是一个产物会话的句柄（bridge 的会话对象投影到平台侧）。
type SessionHandle struct {
	ID                string
	PlatformWorkspace string // project || artifact root
	CWD               string // artifact root
	Title             string
	Key               string // session.attach 回的 key
}

// SessionFactory 由 bridge 注入：在 runtimeArtifact 工作区里建一个普通会话。
//
// 实现要点（bridge 侧，P0-07 注释）：`m.createIn(&workspaceRuntime{kind: runtimeArtifact, path: ref.Root},
// ...)`；只读全局 skills/MCP，不读项目 hooks。platform 不 import bridge。
type SessionFactory interface {
	CreateArtifactSession(ctx context.Context, ref ArtifactRef, originSession string) (SessionHandle, error)
}

// SessionResumer 是可选能力：把离线（已删除/未加载）的产物会话恢复起来，
// 让 wake.deliver 能直接投递而不是排队。bridge 不实现时 Wake 返回 queued。
type SessionResumer interface {
	ResumeArtifactSession(ctx context.Context, sessionID string) (SessionHandle, error)
}

// ArtifactSession 是 registry 项在接口层的名字（别名：同一份数据，两个视角）。
type ArtifactSession = Item

// UserTurn 是一条投递到会话的用户消息/通知。
type UserTurn struct {
	Text   string     `json:"text"`
	Key    string     `json:"key,omitempty"`
	Owner  bool       `json:"owner,omitempty"` // true = 作为用户消息；false = notice
	Source WakeSource `json:"source,omitempty"`
	At     time.Time  `json:"at,omitempty"`
}

// ArtifactSessionAdopter 是可选能力（P0）：owner 投不进去时，为产物**开一个专属会话**
// 承接这次唤醒。
//
// 为什么要有：daemon 只把 wake 投给产物 record 的 owner（创建它的会话）。owner 删了、
// 在别的工作区、或来自别的机器时，投递只能入队 —— 没有任何人读，用户看到的就是
// 「Ask HAI / 评论点了没反应」。开出来的会话要：登记 registry（下次 Resume 能找回）、
// 尽量 session.attach（daemon 认识它），返回的 ID 由 adapter 填进 WakeResult.Session，
// daemon 据此把产物 owner 迁过来。
type ArtifactSessionAdopter interface {
	AdoptArtifactSession(ctx context.Context, artifactID, originSession, title string) (SessionHandle, error)
}

// InboxDropper 是可选能力：把一条已入队的 turn 从离线队列里摘掉。
//
// P0 需要它：owner 不可达时 Deliver 会先 Enqueue，随后专属会话承接成功 —— 那份副本
// 必须在 owner 的队列里删掉，否则 owner 下次 attach 会重复投递同一条评论。
type InboxDropper interface {
	DropQueued(sessionID, sourceID string) bool
}

// SessionService 是 adapter 需要的会话能力。*Service 是默认实现；
// 测试/bridge 也可以直接实现它（adapter 只依赖接口）。
type SessionService interface {
	// Ensure 保证一个产物有且只有一个会话（singleflight；owner 不抢）。
	Ensure(ctx context.Context, ref ArtifactRef, originSession string) (ArtifactSession, error)
	// Bind 把 key 绑定到已有会话（owner 就是我们已知的产物会话时）。
	Bind(ctx context.Context, key, sessionID string) error
	// ByArtifact / BySession 是 registry 的两个方向。
	ByArtifact(ctx context.Context, key string) (ArtifactSession, bool)
	BySession(ctx context.Context, sessionID string) (ArtifactSession, bool)
	// Adopt 调 Artifact{action:"adopt"}，把已有产物的说明注入新会话一次。
	Adopt(ctx context.Context, key, sessionID string) error
	// Close 处理会话删除：只清绑定，不删产物、不删聊天记录。
	Close(ctx context.Context, sessionID, reason string) error

	// Track 登记一个已存在的产物会话（bridge 启动时按 registry 恢复）。
	Track(h SessionHandle) error
	// AttachExisting = Track + session.attach（重连/重启后恢复收 wake）。
	AttachExisting(ctx context.Context, h SessionHandle) error

	Has(sessionID string) bool
	Live() []SessionHandle
	Resume(ctx context.Context, sessionID string) (SessionHandle, error)

	// Deliver 投递一条唤醒：在线 → delivered；可恢复 → resume+delivered；
	// 否则入队 → queued。返回的 error 表示「已入队但原投递失败」，不能吞。
	Deliver(ctx context.Context, sessionID string, turn UserTurn, allowResume bool) (string, error)
	Enqueue(sessionID string, turn UserTurn)
	Pending(sessionID string) int
}

// ServiceOptions 是 Service 的依赖（全部由 bridge 注入，包内不 import bridge）。
type ServiceOptions struct {
	Client   *Client
	Registry *Registry
	Factory  SessionFactory
	// Home 是 Open Artifact home（读 artifacts/<id>.json）。
	Home string
	// Deliver 把一条消息真正放进会话（作为用户消息或 notice）。
	// 未注入 = 投递必然入队（Wake 返回 queued）。
	Deliver func(ctx context.Context, h SessionHandle, turn UserTurn) error
	// Inject 把 adopt instructions 注入会话（一次性）。
	Inject func(ctx context.Context, h SessionHandle, instructions string) error
	// Resume 把离线会话恢复起来（可选；也可让 Factory 实现 SessionResumer）。
	Resume func(ctx context.Context, sessionID string) (SessionHandle, error)
	Now    func() time.Time
}

// InboxLimit 是离线会话的排队上限：超过后丢最旧的（并留下错误供 doctor 看）。
const InboxLimit = 200

// Service 是 SessionService 的默认实现。
type Service struct {
	opts ServiceOptions

	mu       sync.Mutex
	handles  map[string]SessionHandle
	inbox    map[string][]UserTurn
	injected map[string]bool // sessionID + "\x00" + key → adopt 已注入
	flight   flightGroup

	errMu   sync.Mutex
	lastErr error
}

// NewService 构造会话服务。registry 不能为 nil。
func NewService(opts ServiceOptions) *Service {
	if opts.Registry == nil {
		opts.Registry = NewRegistry("")
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		opts:     opts,
		handles:  map[string]SessionHandle{},
		inbox:    map[string][]UserTurn{},
		injected: map[string]bool{},
	}
}

// LastError 是最近一次「投递失败但已入队」的原因（给 doctor/日志）。
func (s *Service) LastError() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.lastErr
}

func (s *Service) setErr(err error) {
	if err == nil {
		return
	}
	s.errMu.Lock()
	s.lastErr = err
	s.errMu.Unlock()
}

// ---------------- Ensure ----------------

// Ensure 保证一个产物有且只有一个会话。
//
// 顺序（P0_IMPL §6.2）：
//  1. registry 已有绑定 → 直接用（必要时补 attach/adopt）；
//  2. 平台 record 的 owner 是**别人的**会话 → 不抢，OWNED_BY_OTHER；
//  3. singleflight 里建会话 → attach → 写 registry → adopt。
//
// owner 判定为什么需要三个条件：平台没有「owner 置空」接口（V3 §5.3），所以
// 我们自己的产物会话被删掉之后，record 里的 owner 仍指向那个死会话。判据：
//   - owner 在我们的**产物 registry** 里 → 是我们 / 可绑定；
//   - registry 有这条产物、但 sessionId 为空（=我们删过它）→ 重建 + adopt；
//   - 其余（项目会话 owner / 未知）→ OWNED_BY_OTHER，不抢；项目会话由 bridge
//     另外 attach 给 daemon（只为了 HAI 面板在线与评论投递），不进 registry。
func (s *Service) Ensure(ctx context.Context, ref ArtifactRef, originSession string) (ArtifactSession, error) {
	return s.ensure(ctx, ref, originSession, false)
}

// EnsureForced 与 Ensure 相同，但**跳过 owner 判定**：不看 record.owner，直接建/复用
// 产物专属会话，并在建好后调一次 Artifact{action:"adopt"}（daemon 因此把 owner 写成它）。
//
// 用途只有一个（P0）：daemon 把 wake 投给 record.owner，而那个会话已经不可达（删了 /
// 别的工作区 / 别的机器）—— 此时必须有一个新会话接住并把所有权拿过来，否则用户永远
// 看到「Ask HAI 点了没反应」。正常打开产物仍然走 Ensure（尊重既有 owner）。
func (s *Service) EnsureForced(ctx context.Context, ref ArtifactRef, originSession string) (ArtifactSession, error) {
	return s.ensure(ctx, ref, originSession, true)
}

func (s *Service) ensure(ctx context.Context, ref ArtifactRef, originSession string, force bool) (ArtifactSession, error) {
	if strings.TrimSpace(ref.ID) == "" {
		return ArtifactSession{}, &Error{Code: CodeInvalidArg, Msg: "Ensure: empty artifact id"}
	}
	if ref.Key == "" {
		ref.Key = ArtifactKeyOf(ref.ID)
	}

	if it, ok := s.opts.Registry.ByKey(ref.Key); ok && it.SessionID != "" {
		if err := s.ensureReady(ctx, it); err != nil {
			return it, err
		}
		return it, nil
	}

	rec, err := s.recordFor(ref)
	if err != nil {
		return ArtifactSession{}, err
	}
	// record 是 root/project/title/type 的真相源：Ensure 的入参通常只有 id+key
	//（人从产物页打开），不合并就会让 factory 拿到空 Root（真机症状：
	// 「artifact … 的 record 没有 root」→ 会话建不起来，打开只剩一个空 Shell）。
	if ref.Root == "" {
		ref.Root = rec.Root
	}
	if ref.Project == "" {
		ref.Project = rec.Project
	}
	if ref.Title == "" {
		ref.Title = rec.Title
	}
	if ref.Type == "" {
		ref.Type = rec.Type
	}
	if ref.Key == "" {
		ref.Key = rec.Key
	}
	if !force && rec.Owner != nil && rec.Owner.Session != "" {
		owner := rec.Owner.Session
		// 只认 registry 里的产物会话。**不能**用 s.Has(owner)：项目会话 owner 也会
		// 被 attach（为了让 Shell 在线），把它绑进产物 registry 会让后续投递走
		// artifactRuntime 去装配同名会话 —— 那是另一个 store，等于把消息投进空会话。
		_, boundToUs := s.opts.Registry.BySession(owner)
		if boundToUs {
			it, err := s.opts.Registry.Bind(ref.Key, owner, rec)
			if err != nil {
				return ArtifactSession{}, err
			}
			_ = s.Track(s.handleFor(it))
			return it, nil
		}
		prev, hadPrev := s.opts.Registry.ByKey(ref.Key)
		if !hadPrev || prev.SessionID != "" {
			return ArtifactSession{}, &Error{
				Code: CodeOwnedByOther,
				Msg:  "artifact is owned by session " + owner,
				Fix:  "由那个会话继续编辑；需要移交请在产物 Ask 面板 assign",
			}
		}
		// registry 里这条产物的会话被删过（sessionId=""），owner 是那个死会话：
		// 按 V3 §5.3 重建。先留一条证据，免得看起来像“静默换绑”。
		s.setErr(&Error{
			Code: CodeDown,
			Msg:  "artifact " + ref.ID + " was owned by deleted session " + owner + "; recreating",
		})
	}

	v, err, _ := s.flight.Do(ref.Key, func() (any, error) {
		// 双重检查：singleflight 的第二个等待者在第一个完成前也可能进来。
		if it, ok := s.opts.Registry.ByKey(ref.Key); ok && it.SessionID != "" {
			return it, nil
		}
		if s.opts.Factory == nil {
			return nil, &Error{Code: CodeUnsupported, Msg: "Ensure: no SessionFactory injected", Fix: "bridge 需注入 CreateArtifactSession"}
		}
		h, err := s.opts.Factory.CreateArtifactSession(ctx, ref, originSession)
		if err != nil {
			return nil, err
		}
		if h.ID == "" {
			return nil, &Error{Code: CodeUnknown, Msg: "factory returned an empty session id"}
		}
		if h.PlatformWorkspace == "" {
			h.PlatformWorkspace = ref.Workspace()
		}
		if h.CWD == "" {
			h.CWD = ref.Root
		}
		if h.Title == "" {
			h.Title = ref.Title
		}
		// 先登记再 attach：attach 回的 inbox 才能直接投递到会话，而不是绕一圈入队。
		if err := s.Track(h); err != nil {
			return nil, err
		}
		// 平台给的 key 才是权威（可能与 ArtifactKeyOf(id) 不同，比如带版本后缀）。
		//
		// Client 为 nil（daemon 没连上 / 单测没有真连接）时不 attach、不 adopt：会话与
		// registry 绑定照建，重连后由 restorePlatformSessions 补 attach。把 attach 的失败
		// 当成"会话建不起来"会让产物在 daemon 抖动期间彻底不可用。
		if s.opts.Client != nil {
			platformKey, err := s.attach(ctx, h)
			if err != nil {
				s.Untrack(h.ID)
				return nil, err
			}
			if platformKey != "" {
				h.Key = platformKey
				ref.Key = platformKey
			}
		} else {
			s.setErr(&Error{Code: CodeDown, Msg: "attach skipped: platform client is nil（重连后补 attach）"})
		}

		it := s.opts.Registry.NewItem(ref.Key, h.ID, rec)
		if it.OriginSessionID == "" {
			it.OriginSessionID = originSession
		}
		if err := s.opts.Registry.Put(it); err != nil {
			return nil, err
		}
		// adopt 失败不吞：registry 已保留，返回可重试错误（下次 Ensure 会再试）。
		// adopt 同时是把 owner 写成这个会话的唯一一步（daemon 的 Artifact{action:"adopt"}）。
		if s.opts.Client != nil {
			if err := s.adopt(ctx, ref.Key, h); err != nil {
				return nil, err
			}
			s.markInjected(h.ID, ref.Key)
		}
		return it, nil
	})
	if err != nil {
		return ArtifactSession{}, err
	}
	return v.(Item), nil
}

// ensureReady 处理「registry 命中」的补课：句柄未知时留下可诊断错误；adopt 只做一次。
func (s *Service) ensureReady(ctx context.Context, it Item) error {
	if it.SessionID == "" {
		return nil
	}
	s.mu.Lock()
	_, tracked := s.handles[it.SessionID]
	s.mu.Unlock()
	if !tracked {
		s.setErr(&Error{
			Code: CodeDown,
			Msg:  "artifact session " + it.SessionID + " is not tracked by the bridge",
			Fix:  "bridge 需在启动时 AttachExisting（registry 里的产物会话）",
		})
		// 未跟踪也能返回稳定的 registry 数据；看不到 inbox 是我们已知的缺口。
		return nil
	}
	if s.isInjected(it.SessionID, it.Key) {
		return nil
	}
	if s.opts.Client == nil {
		// 没有连接（daemon 抖动 / 单测）：adopt 无处可发。会话本身可用，下一次 Ensure
		//（连上之后）会补这一次向 daemon 的认领。
		s.setErr(&Error{Code: CodeDown, Msg: "adopt skipped: platform client is nil（重连后补）"})
		return nil
	}
	if err := s.adopt(ctx, it.Key, s.handleFor(it)); err != nil {
		return err
	}
	s.markInjected(it.SessionID, it.Key)
	return nil
}

func (s *Service) recordFor(ref ArtifactRef) (ArtifactRecord, error) {
	rec, err := readRecord(s.opts.Home, ref.ID)
	if err == nil {
		if rec.Key == "" {
			rec.Key = ref.Key
		}
		return rec, nil
	}
	// record 缺失但调用方给了 root（比如从 Library 搜索打开）：用 ref 兜底，
	// 但把原因留下来 —— 不能假装 record 读成功。
	if ref.Root != "" && IsCode(err, CodeNotFound) {
		s.setErr(err)
		return ArtifactRecord{
			ID: ref.ID, Key: ref.Key, Root: ref.Root, Project: ref.Project, Title: ref.Title, Type: ref.Type,
		}, nil
	}
	return ArtifactRecord{}, err
}

// Record 读平台产物 record（root/project/title/owner）。bridge 用它判断「owner 是不是
// 本进程已装配的项目会话」——产物由普通会话创建时，dashboard 的 HAI 面板要在线就得把
// 那个项目会话 attach 给 daemon（P0 只 attach 了产物会话，这类产物会永远 Offline）。
func (s *Service) Record(ctx context.Context, ref ArtifactRef) (ArtifactRecord, error) {
	if ref.Key == "" {
		ref.Key = ArtifactKeyOf(ref.ID)
	}
	return s.recordFor(ref)
}

// ---------------- attach / adopt ----------------

// attach 把会话登记到产物上，返回平台给的 key（权威）与投递过的 inbox 数。
func (s *Service) attach(ctx context.Context, h SessionHandle) (string, error) {
	if s.opts.Client == nil {
		return "", &Error{Code: CodeDown, Msg: "attach: platform client is nil"}
	}
	var out AttachResult
	params := AttachParams{Session: h.ID, Workspace: h.PlatformWorkspace, Title: h.Title, Status: SessionIdle}
	if err := s.opts.Client.Call(ctx, "session.attach", params, &out); err != nil {
		return "", err
	}
	if out.Key != "" {
		if err := s.opts.Registry.SetKey(h.ID, out.Key); err != nil {
			s.setErr(err)
		}
	}
	for _, m := range out.Inbox {
		s.deliverInbox(ctx, h.ID, out.Key, m)
	}
	return out.Key, nil
}

// AttachExisting 是 bridge 启动/重连时的入口：登记句柄并 attach 一次。
func (s *Service) AttachExisting(ctx context.Context, h SessionHandle) error {
	if h.ID == "" {
		return &Error{Code: CodeInvalidArg, Msg: "AttachExisting: empty session id"}
	}
	if err := s.Track(h); err != nil {
		return err
	}
	if _, err := s.attach(ctx, h); err != nil {
		return err
	}
	// attach 顺手重投我们自己的离线队列：项目会话 owner 在「引擎没装配」的那次投递里
	// 会入队（见 Deliver），下一次打开产物重新 attach 时必须有地方把它放出来。
	s.drain(ctx, h)
	return nil
}

func (s *Service) adopt(ctx context.Context, key string, h SessionHandle) error {
	if s.opts.Client == nil {
		return &Error{Code: CodeDown, Msg: "adopt: platform client is nil"}
	}
	var out struct {
		Instructions string `json:"instructions"`
	}
	params := ToolCallParams{
		Name:      "Artifact",
		Arguments: map[string]any{"action": "adopt", "url": key},
		Caller:    Caller{Session: h.ID, Workspace: h.PlatformWorkspace},
	}
	if err := s.opts.Client.Call(ctx, "tools.call", params, &out); err != nil {
		return err
	}
	if out.Instructions == "" {
		return nil
	}
	if s.opts.Inject == nil {
		s.setErr(&Error{Code: CodeUnsupported, Msg: "adopt instructions dropped: Inject is not wired", Fix: "bridge 需注入 Inject"})
		return nil
	}
	if err := s.opts.Inject(ctx, h, out.Instructions); err != nil {
		return WrapError(CodeDown, "inject adopt instructions", err)
	}
	return nil
}

// Adopt 是公开入口（bridge 手工补 adopt 时用）。
func (s *Service) Adopt(ctx context.Context, key, sessionID string) error {
	it, ok := s.opts.Registry.ByKey(key)
	if !ok {
		return &Error{Code: CodeNotFound, Msg: "no registry item for " + key}
	}
	if sessionID == "" {
		sessionID = it.SessionID
	}
	if sessionID == "" {
		return &Error{Code: CodeInvalidArg, Msg: "Adopt: artifact has no session"}
	}
	h := s.handleFor(it)
	h.ID = sessionID
	if err := s.adopt(ctx, key, h); err != nil {
		return err
	}
	s.markInjected(sessionID, key)
	return nil
}

// AdoptHandle 把一个**已知句柄**的会话认领成产物 owner（daemon 的 Artifact adopt）。
//
// 与 Adopt 的差别只有一处：不要求 registry 里有条目。项目会话按设计就**不能**进 registry
// （Ensure 只认 registry，绑进去会让后续投递走产物运行时 → 同名幽灵会话，见 ensure 的注释），
// 而用户明确要「把我的项目会话设为这个产物的对话会话」时，唯一合法动作就是 adopt。
func (s *Service) AdoptHandle(ctx context.Context, key string, h SessionHandle) error {
	if strings.TrimSpace(key) == "" {
		return &Error{Code: CodeInvalidArg, Msg: "AdoptHandle: empty key"}
	}
	if strings.TrimSpace(h.ID) == "" {
		return &Error{Code: CodeInvalidArg, Msg: "AdoptHandle: empty session"}
	}
	if s.opts.Client == nil {
		return &Error{Code: CodeDown, Msg: "adopt: platform client is nil"}
	}
	if err := s.adopt(ctx, key, h); err != nil {
		return err
	}
	s.markInjected(h.ID, key)
	return nil
}

// ---------------- 句柄 ----------------

// Track 登记一个已存在的产物会话（不 attach）。workspace 可从 registry 补。
func (s *Service) Track(h SessionHandle) error {
	if h.ID == "" {
		return &Error{Code: CodeInvalidArg, Msg: "Track: empty session id"}
	}
	if h.PlatformWorkspace == "" || h.Title == "" || h.Key == "" {
		if it, ok := s.opts.Registry.BySession(h.ID); ok {
			if h.PlatformWorkspace == "" {
				h.PlatformWorkspace = it.Project
				if h.PlatformWorkspace == "" {
					h.PlatformWorkspace = it.Root
				}
			}
			if h.Title == "" {
				h.Title = it.Title
			}
			if h.Key == "" {
				h.Key = it.Key
			}
		}
	}
	s.mu.Lock()
	s.handles[h.ID] = h
	s.mu.Unlock()
	return nil
}

// Untrack 移除句柄（会话删除/关闭时）。
func (s *Service) Untrack(sessionID string) {
	s.mu.Lock()
	delete(s.handles, sessionID)
	delete(s.inbox, sessionID)
	s.mu.Unlock()
}

func (s *Service) handleFor(it Item) SessionHandle {
	ws := it.Project
	if ws == "" {
		ws = it.Root
	}
	return SessionHandle{ID: it.SessionID, PlatformWorkspace: ws, CWD: it.Root, Title: it.Title, Key: it.Key}
}

// Has 判断会话是否在线（bridge 已登记）。
func (s *Service) Has(sessionID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.handles[sessionID]
	return ok
}

// Live 返回全部在线产物会话（重连后逐个重新 attach）。
func (s *Service) Live() []SessionHandle {
	s.mu.Lock()
	out := make([]SessionHandle, 0, len(s.handles))
	for _, h := range s.handles {
		out = append(out, h)
	}
	s.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Resume 恢复离线会话：优先 opts.Resume，其次 Factory 的 SessionResumer。
func (s *Service) Resume(ctx context.Context, sessionID string) (SessionHandle, error) {
	if sessionID == "" {
		return SessionHandle{}, &Error{Code: CodeInvalidArg, Msg: "Resume: empty session id"}
	}
	var (
		h   SessionHandle
		err error
	)
	switch {
	case s.opts.Resume != nil:
		h, err = s.opts.Resume(ctx, sessionID)
	case s.opts.Factory != nil:
		if r, ok := s.opts.Factory.(SessionResumer); ok {
			h, err = r.ResumeArtifactSession(ctx, sessionID)
		} else {
			err = &Error{Code: CodeUnsupported, Msg: "resume is not wired", Fix: "bridge 需实现 SessionResumer 或注入 Resume"}
		}
	default:
		err = &Error{Code: CodeUnsupported, Msg: "resume is not wired"}
	}
	if err != nil {
		return SessionHandle{}, err
	}
	if h.ID == "" {
		h.ID = sessionID
	}
	if _, err := s.attach(ctx, h); err != nil {
		return SessionHandle{}, err
	}
	if err := s.Track(h); err != nil {
		return SessionHandle{}, err
	}
	s.drain(ctx, h)
	return h, nil
}

// ---------------- 投递 ----------------

// Deliver 见接口注释。error 非 nil 时状态一定是 queued（消息没丢）。
func (s *Service) Deliver(ctx context.Context, sessionID string, turn UserTurn, allowResume bool) (string, error) {
	if sessionID == "" {
		return WakeFailed, &Error{Code: CodeInvalidArg, Msg: "wake.deliver: empty session"}
	}
	if turn.At.IsZero() {
		turn.At = s.opts.Now()
	}
	if s.Has(sessionID) {
		if err := s.deliver(ctx, sessionID, turn); err != nil {
			s.Enqueue(sessionID, turn)
			s.setErr(err)
			return WakeQueued, err
		}
		return WakeDelivered, nil
	}
	if allowResume {
		h, err := s.Resume(ctx, sessionID)
		if err == nil {
			if err := s.deliver(ctx, h.ID, turn); err != nil {
				s.Enqueue(h.ID, turn)
				s.setErr(err)
				return WakeQueued, err
			}
			return WakeDelivered, nil
		}
		// resume 失败不是致命错误：消息仍在队列里，下次 attach/Resume 会投。
		s.setErr(err)
	}
	s.Enqueue(sessionID, turn)
	return WakeQueued, nil
}

func (s *Service) deliver(ctx context.Context, sessionID string, turn UserTurn) error {
	s.mu.Lock()
	h, ok := s.handles[sessionID]
	s.mu.Unlock()
	if !ok {
		return &Error{Code: CodeDown, Msg: "session " + sessionID + " is offline"}
	}
	if s.opts.Deliver == nil {
		return &Error{Code: CodeUnsupported, Msg: "deliver is not wired", Fix: "bridge 需注入 ServiceOptions.Deliver"}
	}
	return s.opts.Deliver(ctx, h, turn)
}

// Enqueue 把 turn 放进离线队列（有上限，丢最旧）。
func (s *Service) Enqueue(sessionID string, turn UserTurn) {
	if sessionID == "" {
		return
	}
	if turn.At.IsZero() {
		turn.At = s.opts.Now()
	}
	s.mu.Lock()
	q := append(s.inbox[sessionID], turn)
	if len(q) > InboxLimit {
		dropped := len(q) - InboxLimit
		q = q[dropped:]
		s.setErr(&Error{Code: CodeUnknown, Msg: fmt.Sprintf("inbox overflow for %s: dropped %d oldest", sessionID, dropped)})
	}
	s.inbox[sessionID] = q
	s.mu.Unlock()
}

// Pending 返回离线队列长度。
// DropQueued 见 InboxDropper：按 source id 摘掉一条离线 turn。
func (s *Service) DropQueued(sessionID, sourceID string) bool {
	if sessionID == "" || sourceID == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q := s.inbox[sessionID]
	for i, t := range q {
		if t.Source.ID != sourceID {
			continue
		}
		s.inbox[sessionID] = append(append([]UserTurn{}, q[:i]...), q[i+1:]...)
		if len(s.inbox[sessionID]) == 0 {
			delete(s.inbox, sessionID)
		}
		return true
	}
	return false
}

func (s *Service) Pending(sessionID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.inbox[sessionID])
}

// drain 把队列里的 turn 逐条投递；失败的保留在队首。
func (s *Service) drain(ctx context.Context, h SessionHandle) {
	for {
		s.mu.Lock()
		q := s.inbox[h.ID]
		if len(q) == 0 {
			s.mu.Unlock()
			return
		}
		turn := q[0]
		s.inbox[h.ID] = q[1:]
		s.mu.Unlock()
		if err := s.deliver(ctx, h.ID, turn); err != nil {
			s.mu.Lock()
			s.inbox[h.ID] = append([]UserTurn{turn}, s.inbox[h.ID]...)
			s.mu.Unlock()
			s.setErr(err)
			return
		}
	}
}

// deliverInbox 处理 session.attach 返回的 inbox（平台保证一条只给一次）。
// 投递失败就入队：宁可重复也不要丢用户消息。
func (s *Service) deliverInbox(ctx context.Context, sessionID, key string, raw json.RawMessage) {
	turn := TurnFromInbox(raw, key)
	if turn.Text == "" {
		return
	}
	if !s.Has(sessionID) {
		s.Enqueue(sessionID, turn)
		return
	}
	if err := s.deliver(ctx, sessionID, turn); err != nil {
		s.Enqueue(sessionID, turn)
		s.setErr(err)
	}
}

// TurnFromInbox 把 attach 的 inbox 一条转成 UserTurn。
func TurnFromInbox(raw json.RawMessage, key string) UserTurn {
	var p WakeParams
	if err := json.Unmarshal(raw, &p); err == nil {
		p.normalize()
		if p.Text == "" && p.Comment != nil {
			p.Text = p.Comment.Text
		}
		if strings.TrimSpace(p.Text) != "" {
			if p.Artifact == nil && key != "" {
				p.Artifact = &WakeArtifact{Key: key, ID: ArtifactIDOf(key)}
			}
			return UserTurn{
				Text:   WakeText(p),
				Key:    key,
				Owner:  p.Source.From.Kind == WakeFromOwner,
				Source: p.Source,
			}
		}
	}
	text := strings.TrimSpace(string(raw))
	text = strings.Trim(text, "\"")
	if text == "" {
		return UserTurn{}
	}
	return UserTurn{Text: "[Open Artifact] inbox\n\n" + fence(text) + "text\n" + text + "\n" + fence(text), Key: key}
}

// WakeFromOwner 是「这条唤醒代表产物 owner 本人」的来源类型。
const WakeFromOwner = "owner"

// WakeText 按 §5.5 的格式组装投递文本：来源行 + fence（防提示注入）。
//
// 正文优先用顶层 text（daemon 已渲染完整评论/请求，含线程与页脚说明）；老调用方只给
// comment.text 时回退到它。锚点/种类从注释或 daemon 的 source.reason/threads 取。
func WakeText(p WakeParams) string {
	title := ""
	if p.Artifact != nil {
		title = p.Artifact.Title
	}
	if title == "" {
		title = p.Title
	}
	kind := p.Kind
	if kind == "" {
		if p.Comment != nil {
			kind = "评论"
		} else {
			kind = "请求"
		}
	}
	head := "[Open Artifact] "
	if title != "" {
		head += title + " · "
	}
	head += kind

	body := p.Text
	// 老形状（只有 comment）以 comment.text 为正文；daemon 的 wake 顶层 text 已经是
	// 渲染好的完整消息（含线程与页脚），不能被单条 comment.text 截成一句话。
	if p.Comment != nil && p.Comment.Text != "" && p.Source.Reason == "" && len(p.Source.Threads) == 0 {
		body = p.Comment.Text
	}
	anchor := ""
	if p.Comment != nil {
		anchor = p.Comment.Anchor
	}
	if anchor == "" && len(p.Source.Threads) > 0 {
		anchor = p.Source.Threads[0].Where
	}
	if anchor != "" {
		head += " @" + anchor
	}
	if body == "" {
		return head
	}
	return head + "\n\n" + fence(body) + "text\n" + body + "\n" + fence(body)
}

// fence 选一个正文里没有的反引号围栏：评论区是外部输入，正文里的 ``` 不能
// 提前闭合围栏（否则就是一条提示注入通道）。3 个反引号起步，最长 8 个。
func fence(body string) string {
	f := "```"
	for strings.Contains(body, f) && len(f) < 8 {
		f += "`"
	}
	return f
}

// ---------------- 关闭 ----------------

// Close 处理会话删除：通知平台（detach 不被支持时忽略）、清绑定、清队列。
func (s *Service) Close(ctx context.Context, sessionID, reason string) error {
	if sessionID == "" {
		return nil
	}
	var detachErr error
	if s.opts.Client != nil {
		params := SessionStatusParams{Session: sessionID, Reason: reason}
		detachErr = s.opts.Client.Call(ctx, "session.detach", params, nil)
		if IsCode(detachErr, CodeUnsupported) {
			detachErr = nil
		}
	}
	s.Untrack(sessionID)
	if err := s.opts.Registry.ClearSession(sessionID); err != nil {
		return err
	}
	s.mu.Lock()
	for k := range s.injected {
		if strings.HasPrefix(k, sessionID+"\x00") {
			delete(s.injected, k)
		}
	}
	s.mu.Unlock()
	return detachErr
}

// ---------------- 索引 ----------------

// ByArtifact 按产物 key 查。
func (s *Service) ByArtifact(_ context.Context, key string) (ArtifactSession, bool) {
	return s.opts.Registry.ByKey(key)
}

// BySession 按会话 id 查。
func (s *Service) BySession(_ context.Context, sessionID string) (ArtifactSession, bool) {
	return s.opts.Registry.BySession(sessionID)
}

// Bind 把 key 绑定到已有会话（owner 是我们已知的产物会话时）。
func (s *Service) Bind(_ context.Context, key, sessionID string) error {
	it, err := s.opts.Registry.Bind(key, sessionID, ArtifactRecord{ID: ArtifactIDOf(key), Key: key})
	if err != nil {
		return err
	}
	return s.Track(s.handleFor(it))
}

// ---------------- adopt 去重 ----------------

func (s *Service) injectedKey(sessionID, key string) string { return sessionID + "\x00" + key }

func (s *Service) isInjected(sessionID, key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.injected[s.injectedKey(sessionID, key)]
}

func (s *Service) markInjected(sessionID, key string) {
	if sessionID == "" || key == "" {
		return
	}
	s.mu.Lock()
	s.injected[s.injectedKey(sessionID, key)] = true
	s.mu.Unlock()
}

// ---------------- singleflight ----------------

// flightGroup 是包内最小的 singleflight：同一 key 的并发 Ensure 只建一个会话。
//
// 不引 golang.org/x/sync/singleflight（它只会让 go.mod 多一条直接依赖），
// 这里需要的语义只有「同 key 合并 + 共享结果」。
type flightGroup struct {
	mu sync.Mutex
	m  map[string]*flightCall
}

type flightCall struct {
	done chan struct{}
	val  any
	err  error
}

func (g *flightGroup) Do(key string, fn func() (any, error)) (any, error, bool) {
	g.mu.Lock()
	if g.m == nil {
		g.m = map[string]*flightCall{}
	}
	if c, ok := g.m[key]; ok {
		g.mu.Unlock()
		<-c.done
		return c.val, c.err, true
	}
	c := &flightCall{done: make(chan struct{})}
	g.m[key] = c
	g.mu.Unlock()

	func() {
		defer func() {
			if r := recover(); r != nil {
				c.err = fmt.Errorf("singleflight panic: %v", r)
			}
			close(c.done)
			g.mu.Lock()
			delete(g.m, key)
			g.mu.Unlock()
		}()
		c.val, c.err = fn()
	}()
	return c.val, c.err, false
}
