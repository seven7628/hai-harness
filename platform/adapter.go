package platform

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

// PlatformEvent 是适配层发给 Desktop 的语义事件（bridge 转成 renderer 的
// `platform_*` 事件/命令）。Type 是稳定分支依据，和 Code 一样不能被文案替代。
type PlatformEvent struct {
	Type       string    `json:"type"`
	ViewID     string    `json:"viewId,omitempty"`
	OldViewID  string    `json:"oldViewId,omitempty"`
	ArtifactID string    `json:"artifactId,omitempty"`
	EmbedURL   string    `json:"embedUrl,omitempty"`
	Title      string    `json:"title,omitempty"`
	Session    string    `json:"session,omitempty"`
	Harness    string    `json:"harness,omitempty"`
	State      string    `json:"state,omitempty"`
	Leave      bool      `json:"leaveLosesWork,omitempty"`
	Hash       string    `json:"hash,omitempty"`
	Text       string    `json:"text,omitempty"`
	URL        string    `json:"url,omitempty"`
	Remote     *Remote   `json:"remote,omitempty"`
	Code       Code      `json:"code,omitempty"`
	Message    string    `json:"message,omitempty"`
	At         time.Time `json:"at"`

	// Action 只对 EventSession 有效（SessionOpen / SessionNew）：Shell 的 Ask HAI 按钮发
	// open_session，空产物页的「Start a session」发 new_session，两者要做的事不同。
	Action string `json:"action,omitempty"`
	// Workspace 是 Session 所在的工作区（产物 record 的 project，缺省退回产物根）。
	// Shell 不知道它；由宿主（bridge）在这一事件上补齐 —— 否则 renderer 只能拿 session id
	// 去**当前**工作区开会话，bridge 会为不存在的 id 造一个同名幽灵会话。
	Workspace string `json:"workspace,omitempty"`
	// Prompt 是 new_session 的第一条消息（Shell 的空产物页给的提示词）。
	Prompt string `json:"prompt,omitempty"`
}

// PlatformEvent.Type 取值。
const (
	EventOpen          = "open"           // 新开一个 view（EmbedURL 带 ticket）
	EventActivate      = "activate"       // 产物已开：激活已有 view，不新建
	EventReady         = "ready"          // Shell ready
	EventSaved         = "saved"          // 保存状态
	EventPlace         = "place"          // 浏览位置变化
	EventClose         = "close"          // Shell 自己关了
	EventSession       = "session"        // new_session/open_session
	EventAsk           = "ask"            // comment_summon：打开 Ask 面板
	EventExternal      = "external"       // open_external：由宿主 openExternal
	EventReopen        = "reopen"         // 重连后新 ticket
	EventError         = "error"          // 单点失败（不中断其它 view）
	EventRemoteBlocked = "remote_blocked" // 远程产物被策略拒绝（UI 可提示/询问）
	EventDisconnected  = "disconnected"   // 平台连接断开（所有 view 标记 reconnecting）
	EventConnected     = "connected"      // 平台连接恢复
)

// PlatformEvent.Action 取值（仅 EventSession）。
const (
	SessionOpen = "open" // open_session：打开产物 owner 的会话（Ask HAI 按钮）
	SessionNew  = "new"  // new_session：新建会话，把 Prompt 作为第一条消息
)

// AdapterOptions 是 Adapter 的依赖。除 Client 外全部可空（有默认）。
type AdapterOptions struct {
	Client   *Client
	Sessions SessionService
	Views    *ViewRegistry

	AgentName  string
	RuntimeDir string
	Theme      Theme

	// RemotePolicy 是“远程产物”的默认策略：allow | ask | deny。
	// P0 没有交互确认通道（详情页的“是否加载远程类型页面”在 P1），ask 一律按
	// deny 处理 —— 未经用户同意加载远程页面是安全事故，不是体验问题。
	RemotePolicy string

	// Emit 是 Desktop sink（bridge 注入）。不得阻塞：读循环会等它返回。
	Emit func(PlatformEvent)
	// OnOpened 在 view 登记后回调（bridge 用来更新 registry.lastOpenedAt）。
	OnOpened func(artifactID, viewID string)

	Skill *SkillCache
	Now   func() time.Time
}

// Adapter 是 daemon 反向调用的处理器：host.open / shell.event / wake.deliver，
// 以及人主动打开（view.open）。
type Adapter struct {
	c          *Client
	sessions   SessionService
	views      *ViewRegistry
	agentName  string
	runtimeDir string
	skill      *SkillCache

	remotePolicy string
	emit         func(PlatformEvent)
	onOpened     func(artifactID, viewID string)
	now          func() time.Time

	themeMu sync.RWMutex
	theme   Theme

	wakeMu   sync.Mutex
	wakeSeen map[string]time.Time
}

// NewAdapter 构造适配器。Client 为 nil 时只做本地登记（测试壳）。
func NewAdapter(opts AdapterOptions) *Adapter {
	views := opts.Views
	if views == nil {
		views = NewViewRegistry()
	}
	agentName := opts.AgentName
	if agentName == "" {
		agentName = "HAI"
	}
	policy := strings.ToLower(strings.TrimSpace(opts.RemotePolicy))
	switch policy {
	case RemoteAllow, RemoteDeny:
	case RemoteAsk:
		policy = RemoteAsk
	default:
		policy = RemoteAsk
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Adapter{
		c:            opts.Client,
		sessions:     opts.Sessions,
		views:        views,
		agentName:    agentName,
		runtimeDir:   opts.RuntimeDir,
		skill:        opts.Skill,
		remotePolicy: policy,
		emit:         opts.Emit,
		onOpened:     opts.OnOpened,
		now:          now,
		theme:        opts.Theme,
		wakeSeen:     map[string]time.Time{},
	}
}

// Views 返回 view 注册表（bridge 查状态、Desktop 关标签时用）。
func (a *Adapter) Views() *ViewRegistry { return a.views }

// Sessions 返回会话服务。
func (a *Adapter) Sessions() SessionService { return a.sessions }

// Skill 返回 skill 缓存（可能在 nil 上调用安全）。
func (a *Adapter) Skill() *SkillCache { return a.skill }

// Handle 是 daemon 反向调用的分发入口（Options.OnCall 直接指向它）。
func (a *Adapter) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch method {
	case "host.open":
		return a.HostOpen(ctx, params)
	case "shell.event":
		return a.ShellEvent(ctx, params)
	case "wake.deliver":
		return a.Wake(ctx, params)
	default:
		return nil, &Error{Code: CodeUnsupported, Msg: method}
	}
}

// HandleClientEvent 是 Client.Options.OnEvent 的处理器：连接状态 + daemon 通知。
//
// 通知里的重活（tools.list / skill.get）必须异步：读循环在它返回前不会继续。
func (a *Adapter) HandleClientEvent(ev ClientEvent) {
	switch ev.Type {
	case ClientEventConnected:
		a.emitEvent(PlatformEvent{Type: EventConnected})
	case ClientEventDisconnected:
		a.views.MarkAllReconnecting()
		a.emitEvent(PlatformEvent{Type: EventDisconnected, Code: CodeOf(ev.Err), Message: errText(ev.Err)})
	case ClientEventError:
		a.emitEvent(PlatformEvent{Type: EventError, Code: CodeOf(ev.Err), Message: errText(ev.Err)})
	case ClientEventProtocolErr:
		msg := "protocol error"
		if len(ev.Raw) > 0 {
			msg += ": " + truncate(string(ev.Raw), 200)
		}
		a.emitEvent(PlatformEvent{Type: EventError, Code: CodeUnknown, Message: msg})
	case ClientEventNotification:
		a.handleNotification(ev.Method, ev.Raw)
	}
}

// handleNotification 处理 daemon 的业务通知（非反向调用）。
func (a *Adapter) handleNotification(method string, raw json.RawMessage) {
	var n struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	_ = json.Unmarshal(raw, &n)
	kind := n.Type
	if kind == "" && method != "" && method != "event" {
		kind = method
	}
	switch kind {
	case "types/changed":
		go a.refreshSkillAndTools()
	case "artifacts/changed":
		// TODO(P1): 平台库变更通知 → 刷新产物列表。P0 只把 id 透给 UI。
		a.emitEvent(PlatformEvent{Type: EventClose, ArtifactID: n.ID})
	default:
		// 未知通知忽略（新版本 daemon 向前兼容的一部分）。
	}
}

func (a *Adapter) refreshSkillAndTools() {
	ctx, cancel := context.WithTimeout(context.Background(), CallTimeout)
	defer cancel()
	if a.c != nil {
		_ = a.c.RefreshTools(ctx)
	}
	if a.skill != nil {
		a.skill.Invalidate()
		if _, err := a.skill.Refresh(ctx); err != nil {
			a.emitEvent(PlatformEvent{Type: EventError, Code: CodeOf(err), Message: "refresh skill: " + err.Error()})
		}
	}
}

// ---------------- host.open ----------------

// HostOpen 处理 daemon 的「让宿主打开产物」：已开 → activate；远程被拒 → false；
// 没有 ticket → false（daemon 回退浏览器）。
func (a *Adapter) HostOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p HostOpenParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &Error{Code: CodeInvalidArg, Msg: "host.open: " + err.Error(), Cause: err}
	}
	id := artifactIDOf(p.URL)
	if id == "" {
		return nil, &Error{Code: CodeInvalidArg, Msg: "host.open: url is not an artifact key: " + truncate(p.URL, 120)}
	}

	if v, ok := a.views.ByArtifact(id); ok {
		a.emitEvent(PlatformEvent{Type: EventActivate, ViewID: v.ViewID, ArtifactID: id, Title: v.Title})
		return HostOpenResult{Opened: true}, nil
	}
	if p.Remote != nil && a.remoteDecision(p.Remote) == RemoteDeny {
		a.emitEvent(PlatformEvent{
			Type: EventRemoteBlocked, ArtifactID: id, URL: p.URL, Remote: p.Remote,
			Code: CodeUnsupported, Message: "remote artifact blocked by policy",
		})
		return HostOpenResult{Opened: false}, nil
	}
	if p.View == "" || p.EmbedURL == "" {
		// 没有 ticket 就不是 view 模式：让 daemon 自己回退。
		a.emitEvent(PlatformEvent{
			Type: EventError, ArtifactID: id, Code: CodeUnsupported,
			Message: "host.open without view ticket",
		})
		return HostOpenResult{Opened: false}, nil
	}
	a.views.Add(ViewEntry{
		ViewID: p.View, ArtifactID: id, Title: p.Title, Session: p.Session,
		EmbedURL: p.EmbedURL, Remote: p.Remote, OpenedAt: a.now(),
	})
	a.opened(id, p.View)
	a.emitEvent(PlatformEvent{
		Type: EventOpen, ViewID: p.View, ArtifactID: id, EmbedURL: p.EmbedURL,
		Title: p.Title, Session: p.Session, Remote: p.Remote,
	})
	return HostOpenResult{Opened: true}, nil
}

// ---------------- view.open（人打开） ----------------

// Open 是人从产物页打开：view.open 拿一次性 ticket，登记 viewId。
// 已开则直接返回已有 ticket（UI 一个产物只保留一个标签）。
func (a *Adapter) Open(ctx context.Context, key string) (ViewOpenResult, error) {
	return a.OpenWithSession(ctx, key, "")
}

// OpenWithSession 同 Open，但把 view 关联到产物会话（wake 路由/Status 用）。
func (a *Adapter) OpenWithSession(ctx context.Context, key, sessionID string) (ViewOpenResult, error) {
	var out ViewOpenResult
	id := artifactIDOf(key)
	if id == "" {
		return out, &Error{Code: CodeInvalidArg, Msg: "open: not an artifact key: " + truncate(key, 120)}
	}
	// 统一成 daemon 认识的 key：裸 id 会让 view.open 回 invalid_argument。
	key = ArtifactKeyOf(id)
	if v, ok := a.views.ByArtifact(id); ok {
		if sessionID != "" && v.Session != sessionID {
			a.views.SetSession(v.ViewID, sessionID)
		}
		return ViewOpenResult{
			URL: ArtifactKeyOf(id), ViewURL: v.EmbedURL, Title: v.Title, View: v.ViewID,
			EmbedURL: v.EmbedURL, Remote: v.Remote,
		}, nil
	}
	out, err := a.viewOpen(ctx, key)
	if err != nil {
		return out, err
	}
	a.views.Add(ViewEntry{
		ViewID: out.View, ArtifactID: id, Title: out.Title, Session: sessionID,
		EmbedURL: out.EmbedURL, Remote: out.Remote, OpenedAt: a.now(),
	})
	a.opened(id, out.View)
	return out, nil
}

func (a *Adapter) viewOpen(ctx context.Context, key string) (ViewOpenResult, error) {
	var out ViewOpenResult
	if a.c == nil {
		return out, &Error{Code: CodeDown, Msg: "view.open: platform client is nil"}
	}
	if err := a.c.CallWithTimeout(ctx, ViewOpenTimeout, "view.open", ViewOpenParams{URL: key}, &out); err != nil {
		return out, err
	}
	if out.View == "" || out.EmbedURL == "" {
		return out, &Error{
			Code: CodeUnsupported,
			Msg:  "view.open returned no ticket",
			Fix:  "daemon/caps.open 不支持 view 嵌入；检查 hello.caps.open",
		}
	}
	return out, nil
}

// Close 处理 Desktop 关标签：只移除登记（Shell 已被调用方关闭）。
func (a *Adapter) Close(viewID string) bool { return a.views.Remove(viewID) }

// Goto 让 Shell 跳到指定位置（slide-3 / cell:Sheet1!A1）。
func (a *Adapter) Goto(ctx context.Context, viewID, place string) error {
	if viewID == "" || place == "" {
		return nil
	}
	a.views.SetPlace(viewID, place)
	if a.c == nil {
		return &Error{Code: CodeDown, Msg: "goto: platform client is nil"}
	}
	return a.c.Call(ctx, "shell.command", ShellCommandParams{
		View:    viewID,
		Command: ShellCommand{OpenArtifact: "goto", Hash: place},
	}, nil)
}

// SendHostHello 回应 shell_hello：caps/theme/agentName/protocol。
func (a *Adapter) SendHostHello(ctx context.Context, viewID string) error {
	if a.c == nil {
		return &Error{Code: CodeDown, Msg: "host_hello: platform client is nil"}
	}
	return a.c.Call(ctx, "shell.command", ShellCommandParams{
		View: viewID,
		Command: ShellCommand{
			OpenArtifact: "host_hello",
			Protocol:     ProtocolVersion,
			Caps:         &ShellCaps{Sessions: true, Switcher: true},
			AgentName:    a.agentName,
			Harness:      HarnessName,
			Theme:        a.currentTheme(),
		},
	}, nil)
}

// SetTheme 更新主题并给所有 view 重发 host_hello（P0_IMPL §4.6）。
func (a *Adapter) SetTheme(ctx context.Context, theme Theme) error {
	a.themeMu.Lock()
	a.theme = theme
	a.themeMu.Unlock()
	var firstErr error
	for _, v := range a.views.All() {
		if err := a.SendHostHello(ctx, v.ViewID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (a *Adapter) currentTheme() *Theme {
	a.themeMu.RLock()
	defer a.themeMu.RUnlock()
	th := a.theme
	if th.Scheme == "" {
		return nil
	}
	return &th
}

// ---------------- shell.event ----------------

// ShellEvent 处理 Shell 的消息。不认识的消息忽略并回 ok：
// 新版本 Shell 发来的消息不能让旧宿主报错断开。
func (a *Adapter) ShellEvent(ctx context.Context, raw json.RawMessage) (any, error) {
	var p ShellEventParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &Error{Code: CodeInvalidArg, Msg: "shell.event: " + err.Error(), Cause: err}
	}
	var m shellMsg
	if err := json.Unmarshal(p.Event, &m); err != nil {
		return map[string]any{"ok": false}, &Error{Code: CodeInvalidArg, Msg: "shell.event: bad event body", Cause: err}
	}

	switch m.OpenArtifact {
	case ShellHello:
		if err := a.SendHostHello(ctx, p.View); err != nil {
			return map[string]any{"ok": false}, err
		}
	case ShellReady:
		a.views.Ready(p.View)
		// 先发 ready 事件再 goto：UI 先知道 view 可用，位置是增量。
		a.emitEvent(PlatformEvent{Type: EventReady, ViewID: p.View})
		if place := a.views.Place(p.View); place != "" {
			if err := a.Goto(ctx, p.View, place); err != nil {
				a.emitEvent(PlatformEvent{Type: EventError, ViewID: p.View, Code: CodeOf(err), Message: "goto " + place + ": " + err.Error()})
			}
		}
	case ShellSaved:
		a.views.SetSaved(p.View, m.State, m.LeaveLosesWork)
		a.emitEvent(PlatformEvent{Type: EventSaved, ViewID: p.View, State: m.State, Leave: m.LeaveLosesWork})
	case ShellPlace:
		a.views.SetPlace(p.View, m.Hash)
		a.emitEvent(PlatformEvent{Type: EventPlace, ViewID: p.View, Hash: m.Hash})
	case ShellClose:
		a.views.Remove(p.View)
		a.emitEvent(PlatformEvent{Type: EventClose, ViewID: p.View})
	case ShellNewSession, ShellOpenSession:
		// 两种消息都带着「Shell 想让宿主接住这次对话」的意思，但动作不同：
		// open_session 是「打开 owner 会话」（Ask HAI），new_session 是「新建会话，
		// prompt 作第一条消息」。Action 分开，宿主才不会把「新建」做成「打开」。
		//
		// ArtifactID 取 Shell 自带的 artifact URL（每条 host 消息都带）：bridge 还要靠它
		// 查 record 的 owner/project，不能只指望 view 注册表 —— 重连换票后 view 可能已经不在。
		action := SessionOpen
		if m.OpenArtifact == ShellNewSession {
			action = SessionNew
		}
		a.emitEvent(PlatformEvent{
			Type: EventSession, ViewID: p.View, ArtifactID: ArtifactIDOf(m.Artifact), Action: action,
			Session: m.Session, Harness: m.Harness, Prompt: m.Prompt,
		})
	case ShellCommentSummon:
		// 只打开 Ask 面板，不直接发消息（发消息是 Shell → artifacts.ask → wake）。
		a.emitEvent(PlatformEvent{Type: EventAsk, ViewID: p.View, ArtifactID: ArtifactIDOf(m.Artifact), Text: m.Text})
	case ShellOpenExternal:
		a.emitEvent(PlatformEvent{Type: EventExternal, ViewID: p.View, URL: m.URL})
	default:
		// 新版本 Shell 的消息：不认识的忽略，不回错误。
	}
	return map[string]any{"ok": true}, nil
}

// ---------------- wake.deliver ----------------

// Wake 处理评论/请求唤醒。投递策略：在线 → delivered；可 resume → delivered；
// 否则入队 → queued。**先入队再返回**，不等模型。
func (a *Adapter) Wake(ctx context.Context, raw json.RawMessage) (any, error) {
	var p WakeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &Error{Code: CodeInvalidArg, Msg: "wake.deliver: " + err.Error(), Cause: err}
	}
	p.normalize()
	if strings.TrimSpace(p.Session) == "" {
		return nil, &Error{Code: CodeInvalidArg, Msg: "wake.deliver: empty session"}
	}
	if a.sessions == nil {
		return WakeResult{Status: WakeFailed}, &Error{Code: CodeUnsupported, Msg: "wake.deliver: no SessionService"}
	}
	// 正文为空就不投：WakeText 永远能拼出一个标题行，否则会往会话里塞一条没有内容的用户消息。
	if strings.TrimSpace(p.Text) == "" && (p.Comment == nil || strings.TrimSpace(p.Comment.Text) == "") {
		return WakeResult{Status: WakeFailed}, &Error{Code: CodeInvalidArg, Msg: "wake.deliver: empty text"}
	}
	if a.duplicateWake(p) {
		return WakeResult{Status: WakeDelivered}, nil
	}
	text := WakeText(p)
	if strings.TrimSpace(text) == "" {
		return WakeResult{Status: WakeFailed}, &Error{Code: CodeInvalidArg, Msg: "wake.deliver: empty text"}
	}
	turn := UserTurn{
		Text:   text,
		Key:    wakeKey(p),
		Owner:  p.Source.From.Kind == WakeFromOwner,
		Source: p.Source,
		At:     a.now(),
	}
	// 投递本身要快；慢投递不能拖住 daemon 的 30s（先失败入队再返回）。
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	status, err := a.sessions.Deliver(dctx, p.Session, turn, true)
	if err != nil {
		a.emitEvent(PlatformEvent{
			Type: EventError, Session: p.Session, Code: CodeOf(err),
			Message: "wake queued: " + err.Error(),
		})
	}
	if status == "" {
		status = WakeQueued
	}
	// P0：owner 投不进去（queued）时，为产物开一个专属会话承接。
	//
	// daemon 只投 record.owner；owner 删了/在别的工作区/来自别的机器时，投递只能进它
	// 自己的 inbox —— 没人读。这里开出来的会话登进 registry（下次能 Resume）、尽量
	// attach，并在应答里回报 session：daemon 会据此把 owner 迁过来（handOver）。
	adopted := ""
	if status != WakeDelivered && strings.TrimSpace(p.ArtifactID) != "" {
		if adopter, ok := a.sessions.(ArtifactSessionAdopter); ok {
			title := p.Title
			if title == "" && p.Artifact != nil {
				title = p.Artifact.Title
			}
			if h, aerr := adopter.AdoptArtifactSession(dctx, p.ArtifactID, p.Session, title); aerr != nil {
				a.emitEvent(PlatformEvent{
					Type: EventError, Session: p.Session, Code: CodeOf(aerr),
					Message: "wake queued: cannot open an artifact session: " + aerr.Error(),
				})
			} else if h.ID != "" && h.ID != p.Session {
				if st2, derr := a.sessions.Deliver(dctx, h.ID, turn, false); derr == nil && st2 == WakeDelivered {
					adopted = h.ID
					status = WakeDelivered
					// owner 队列里那份副本必须摘掉：owner 下次 attach 时会 drain，否则重复。
					if dropper, ok := a.sessions.(InboxDropper); ok {
						dropper.DropQueued(p.Session, p.Source.ID)
					}
				} else if derr != nil {
					a.emitEvent(PlatformEvent{
						Type: EventError, Session: h.ID, Code: CodeOf(derr),
						Message: "wake queued: deliver to the artifact session: " + derr.Error(),
					})
				}
			}
		}
	}
	return WakeResult{Status: status, Session: adopted}, nil
}

// duplicateWake 用 source.id 去重（5 分钟窗口）：平台保证一次，但重连/重投时
// 我们会再拿到一次 inbox，重复注入会让模型看到两条一样的评论。
func (a *Adapter) duplicateWake(p WakeParams) bool {
	id := p.Source.ID
	if id == "" && p.Comment != nil {
		id = p.Comment.ID
	}
	if id == "" {
		return false
	}
	const window = 5 * time.Minute
	now := a.now()
	a.wakeMu.Lock()
	defer a.wakeMu.Unlock()
	if seen, ok := a.wakeSeen[id]; ok && now.Sub(seen) < window {
		return true
	}
	for k, seen := range a.wakeSeen {
		if now.Sub(seen) >= window {
			delete(a.wakeSeen, k)
		}
	}
	a.wakeSeen[id] = now
	return false
}

func wakeKey(p WakeParams) string {
	if p.Artifact != nil {
		if p.Artifact.Key != "" {
			return p.Artifact.Key
		}
		if p.Artifact.ID != "" {
			return ArtifactKeyOf(p.Artifact.ID)
		}
	}
	return ""
}

// ---------------- 重连 ----------------

// Reconnected 在每次 hello 成功后调用：所有会话重新 attach，所有 view 换新票。
//
// 单个失败不阻断其它（一个坏产物不能把整块 UI 拖死），但每个失败都会变成事件。
func (a *Adapter) Reconnected(ctx context.Context) error {
	if a.sessions != nil {
		for _, h := range a.sessions.Live() {
			if err := a.sessions.AttachExisting(ctx, h); err != nil {
				a.emitEvent(PlatformEvent{
					Type: EventError, Session: h.ID, Code: CodeOf(err),
					Message: "re-attach " + h.ID + ": " + err.Error(),
				})
			}
		}
	}
	for _, v := range a.views.All() {
		out, err := a.viewOpen(ctx, ArtifactKeyOf(v.ArtifactID))
		if err != nil {
			// 旧 view 标记失效：Desktop 显示“重新打开”，不静默吞。
			a.views.SetSaved(v.ViewID, SavedReconnecting, v.LeaveLosesWork)
			a.emitEvent(PlatformEvent{
				Type: EventError, ViewID: v.ViewID, ArtifactID: v.ArtifactID, Code: CodeOf(err),
				Message: "reopen failed: " + err.Error(),
			})
			continue
		}
		next, ok := a.views.Replace(v.ViewID, out.View, out.EmbedURL)
		if !ok {
			continue
		}
		a.emitEvent(PlatformEvent{
			Type: EventReopen, ViewID: next.ViewID, OldViewID: v.ViewID,
			ArtifactID: v.ArtifactID, EmbedURL: next.EmbedURL, Title: next.Title,
		})
	}
	return nil
}

// ---------------- 内部 ----------------

func (a *Adapter) emitEvent(ev PlatformEvent) {
	if ev.At.IsZero() {
		ev.At = a.now()
	}
	if a.emit != nil {
		a.emit(ev)
	}
}

func (a *Adapter) opened(artifactID, viewID string) {
	if a.onOpened != nil {
		a.onOpened(artifactID, viewID)
	}
}

// remoteDecision 把远程产物的策略降成 allow/deny。
//
// ask 在这里没有交互通道，按 deny 处理并广播 remote_blocked（UI 可以据此提示
// 用户在 P1 的详情页里选择是否加载远程类型）。
func (a *Adapter) remoteDecision(r *Remote) string {
	if r == nil {
		return RemoteAllow
	}
	policy := strings.ToLower(strings.TrimSpace(r.Policy))
	if policy == "" {
		policy = a.remotePolicy
	}
	switch policy {
	case RemoteAllow:
		return RemoteAllow
	case RemoteAsk, RemoteDeny, "":
		return RemoteDeny
	default:
		return RemoteDeny
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func truncate(s string, n int) string {
	if n <= 0 || len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
