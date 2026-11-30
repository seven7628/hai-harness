// Package platform 是 Open Artifact 平台的 Go 适配层（P0-04..P0-07）。
//
// 一条与产物类型无关的管道：
//
//	产物 key ──view.open──► embed_url ──WebContentsView──► Shell
//	  │                                         │
//	  └── Artifact/ArtifactData/ArtifactComments │ shell.event
//	  └── wake.deliver ◄── 评论/Ask ◄────────────┘
//
// 三条纪律（AGENTS.md §1 的分层在包内的体现）：
//  1. 不 import desktop/bridge：会话创建、消息投递、UI 打开全部走本包的接口
//     （SessionFactory / SessionService / Sink），由 bridge 注入实现。
//  2. 没有 switch(type)：工具 schema 与 actions 是 `tools.list` 的运行时数据；
//     类型差异只存在于 fixture（P1）。
//  3. 失败不静默：每个失败路径要么是分类错误（errors.go 的 Code），要么是一条
//     PlatformEvent，要么写进注册表（artifactMissing）。
package platform

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
)

// 连接与协议常量。版本区间固定 1..1：平台协议不向前兼容未验证的版本。
const (
	// HarnessName 是 hello 里报给 daemon 的宿主名。
	HarnessName = "hai-harness"
	// ProtocolVersion 是我们实现的 JSON-RPC 协议版本（hello 结果必须相等）。
	ProtocolVersion = 1
	// Subprotocol 是 WebSocket 子协议名（daemon 只认这一个）。
	Subprotocol = "open-artifact-harness"
	// wsPath 是 daemon Harness API 的路径。
	wsPath = "/__harness"

	// ArtifactKeyPrefix 是平台给的稳定 key 前缀。注意它**不是**加载地址：
	// 真正加载的是 view.open 返回的一次性 embed_url。
	ArtifactKeyPrefix = "open-artifact://artifact/"

	rpcVersion = "2.0"
)

// 超时（ARTIFACT_PLATFORM_V3 P0_IMPL §1.3）。
const (
	// CallTimeout 是普通 JSON-RPC 请求的超时。
	CallTimeout = 30 * time.Second
	// ReverseCallTimeout 是 daemon 反向调用必须回包的时限。
	ReverseCallTimeout = 25 * time.Second
	// ViewOpenTimeout 是 view.open 的超时（type server 冷启动可能 2s）。
	ViewOpenTimeout = 10 * time.Second
	// ToolCallTimeout 是 tools.call 的超时（平台工具可能导出文件）。
	ToolCallTimeout = 120 * time.Second
	// HelloTimeout 是 hello 的超时；hello 必须同步完成，不能挂死启动。
	HelloTimeout = 10 * time.Second
	// ReadLimit 是单条 WebSocket 消息上限（64MiB）：产物 boot/archive 可能很大。
	ReadLimit int64 = 64 << 20
)

// 测试/运维可观察的连接事件类型（ClientEvent.Type）。
const (
	ClientEventNotification = "event"
	ClientEventDisconnected = "disconnected"
	ClientEventConnected    = "connected"
	ClientEventProtocolErr  = "protocol_error"
	ClientEventError        = "error"
)

// rpcMessage 是双向共用的 JSON-RPC 信封。ID 是 json.RawMessage：我们发字符串
// （"h1"），daemon 的反向调用/回包可能是字符串或数字，原样回写才不会串。
type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcErrorData 是平台错误体：code 是给 UI 分支的稳定字符串。
type rpcErrorData struct {
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	Fix     string `json:"fix,omitempty"`
}

type rpcError struct {
	Code    int          `json:"code"`
	Message string       `json:"message"`
	Data    rpcErrorData `json:"data"`
}

// ---------------- hello ----------------

// ProtocolRange 是 hello 的协议版本区间。
type ProtocolRange struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// HarnessRuntime 告诉 daemon 我们的 runtime 在哪、版本、谁负责升级。
// update=bundled：永不自更新，版本随 App。
type HarnessRuntime struct {
	Dir     string `json:"dir"`
	Version string `json:"version"`
	Update  string `json:"update"`
}

// WakeCaps 声明宿主能不能把离线会话恢复起来。
type WakeCaps struct {
	Resume bool `json:"resume"`
}

// OpenCaps 声明宿主怎么嵌入产物页。Origins 空数组是故意的：ticket 模式不需要
// 声明 origin；Shell 因为 ticket 而信任宿主。
type OpenCaps struct {
	Embed   string   `json:"embed"`
	Origins []string `json:"origins"`
	Remote  string   `json:"remote"`
}

// AdapterCaps 是 hello 的 caps。
type AdapterCaps struct {
	AgentName string    `json:"agentName"`
	Tools     string    `json:"tools"`
	Wake      *WakeCaps `json:"wake,omitempty"`
	Open      *OpenCaps `json:"open,omitempty"`
	Library   string    `json:"library"`
}

// ProfilePolicy 是产物库策略（home / asked / workspace）。
type ProfilePolicy struct {
	Artifacts string `json:"artifacts"`
	Offer     string `json:"offer"`
	Reuse     string `json:"reuse"`
}

// Profile 是 hello 的 profile：给平台/Shell 展示的身份与策略。
type Profile struct {
	Title     string            `json:"title"`
	AgentName string            `json:"agentName"`
	Level     string            `json:"level"`
	Entry     string            `json:"entry"`
	Wake      []string          `json:"wake"`
	Policy    ProfilePolicy     `json:"policy"`
	ToolNames map[string]string `json:"toolNames"`
}

// HelloParams 是 hello 请求体。
type HelloParams struct {
	Harness   string          `json:"harness"`
	Token     string          `json:"token"`
	Protocols ProtocolRange   `json:"protocols"`
	Caps      AdapterCaps     `json:"caps"`
	Profile   Profile         `json:"profile"`
	Runtime   *HarnessRuntime `json:"runtime,omitempty"`
}

// DaemonInfo 是 hello 结果里 daemon 自报的版本信息（可选字段）。
type DaemonInfo struct {
	Version string `json:"version,omitempty"`
	Home    string `json:"home,omitempty"`
}

// HelloResult 是 hello 的回包。
//
// `daemon` 在 0.17.0 真机上是**版本字符串**（`"daemon":"0.17.0"`），早期假 daemon 发过
// `{version,home}` 对象。这里保留 any：类型写死成对象会让真机 hello 直接 unmarshal 失败
// （症状是 bridge 永远 PLATFORM_STARTING / UNKNOWN: decode hello result）。字段目前没有读者。
type HelloResult struct {
	Protocol int      `json:"protocol"`
	Features []string `json:"features,omitempty"`
	Daemon   any      `json:"daemon,omitempty"`
}

// ---------------- session ----------------

// 会话状态（session.attach/status 的 status 字段）。
const (
	SessionIdle    = "idle"
	SessionRunning = "running"
)

// AttachParams 把 Harness 会话登记到产物上。
type AttachParams struct {
	Session   string `json:"session"`
	Workspace string `json:"workspace"`
	Title     string `json:"title,omitempty"`
	Status    string `json:"status,omitempty"`
}

// AttachResult 返回平台侧的产物 key 与未投递的 inbox。
//
// 重连后再次 attach 时，平台会再给一次未投递的 inbox —— 所以 attach 必须幂等。
type AttachResult struct {
	Key   string            `json:"key"`
	Inbox []json.RawMessage `json:"inbox,omitempty"`
}

// SessionStatusParams 是 session.status / session.detach / session.rename 的公共体。
type SessionStatusParams struct {
	Session string `json:"session"`
	Status  string `json:"status,omitempty"`
	Title   string `json:"title,omitempty"`
	Reason  string `json:"reason,omitempty"`
}

// ---------------- tools ----------------

// Caller 标识一次工具调用的来源会话与平台工作区。
// workspace 用 registry 记录的平台 workspace（project || artifact root），不是 cwd。
type Caller struct {
	Session   string `json:"session,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

// ToolsListResult 是 tools.list 的回包。
type ToolsListResult struct {
	Tools []ToolSpec `json:"tools"`
}

// ToolCallParams 是 tools.call 的请求体。arguments 原样转发，不改写。
type ToolCallParams struct {
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments"`
	Caller    Caller         `json:"caller"`
}

// ---------------- view ----------------

// Remote 描述一个“页面来自另一台机器”的产物。策略优先级：
// Remote.Policy > AdapterOptions.RemotePolicy > "ask"。
type Remote struct {
	Kind   string `json:"kind,omitempty"`
	Origin string `json:"origin,omitempty"`
	URL    string `json:"url,omitempty"`
	Policy string `json:"policy,omitempty"` // allow | ask | deny
}

// Remote 策略取值。
const (
	RemoteAllow = "allow"
	RemoteAsk   = "ask"
	RemoteDeny  = "deny"
)

// ViewOpenParams 是人从产物页打开时的请求：url 是产物 key（不是加载地址）。
type ViewOpenParams struct {
	URL string `json:"url"`
}

// ViewOpenResult 是 view.open 的回包。embed_url 带一次性 ticket，不能持久化。
type ViewOpenResult struct {
	URL      string  `json:"url,omitempty"`
	ViewURL  string  `json:"view_url,omitempty"`
	Title    string  `json:"title,omitempty"`
	View     string  `json:"view,omitempty"`
	EmbedURL string  `json:"embed_url,omitempty"`
	Remote   *Remote `json:"remote,omitempty"`
}

// HostOpenParams 是 daemon 让宿主打开产物（Agent 创建/打开）的请求。
// embed_url 已带 ticket —— 宿主不要再调 view.open，否则多一张票。
type HostOpenParams struct {
	Session  string  `json:"session"`
	URL      string  `json:"url"`
	ViewURL  string  `json:"view_url"`
	Title    string  `json:"title"`
	View     string  `json:"view"`
	EmbedURL string  `json:"embed_url"`
	Remote   *Remote `json:"remote"`
}

// HostOpenResult 是 host.open 的回包。被拒（远程策略/无 ticket）时为 false，
// daemon 据此回退浏览器/链接。
type HostOpenResult struct {
	Opened bool `json:"opened"`
}

// ---------------- shell ----------------

// ShellEventParams 是 shell.event 请求体。
type ShellEventParams struct {
	View  string          `json:"view"`
	Event json.RawMessage `json:"event"`
}

// shellMsg 是 Shell 消息体（openArtifact 为消息名）。
type shellMsg struct {
	OpenArtifact   string `json:"openArtifact"`
	State          string `json:"state,omitempty"`
	LeaveLosesWork bool   `json:"leaveLosesWork,omitempty"`
	Hash           string `json:"hash,omitempty"`
	URL            string `json:"url,omitempty"`
	Session        string `json:"session,omitempty"`
	Harness        string `json:"harness,omitempty"`
	Text           string `json:"text,omitempty"`
	Reason         string `json:"reason,omitempty"`
	// Prompt / Artifact 只出现在 new_session（Shell 的空产物页「Start a session」）：
	// 它要的是「新建一个会话，把这段 prompt 作为第一条消息」。丢了它们，宿主只能干瞪眼。
	Prompt   string `json:"prompt,omitempty"`
	Artifact string `json:"artifact,omitempty"`
}

// Shell 消息名（host 侧处理的一小撮）。
const (
	ShellHello         = "shell_hello"
	ShellReady         = "shell_ready"
	ShellSaved         = "saved"
	ShellPlace         = "place"
	ShellClose         = "close"
	ShellNewSession    = "new_session"
	ShellOpenSession   = "open_session"
	ShellCommentSummon = "comment_summon"
	ShellOpenExternal  = "open_external"
)

// ShellCaps 是 host_hello 告诉 Shell 宿主支持什么。
type ShellCaps struct {
	Sessions bool `json:"sessions"`
	Switcher bool `json:"switcher"`
}

// ShellCommand 是 shell.command 的 command 字段。openArtifact 复用消息名风格
// （host_hello / goto），和 Shell 自己的消息同一套命名。
type ShellCommand struct {
	OpenArtifact string     `json:"openArtifact"`
	Protocol     int        `json:"protocol,omitempty"`
	Caps         *ShellCaps `json:"caps,omitempty"`
	AgentName    string     `json:"agentName,omitempty"`
	Harness      string     `json:"harness,omitempty"`
	Theme        *Theme     `json:"theme,omitempty"`
	Hash         string     `json:"hash,omitempty"`
}

// ShellCommandParams 是 shell.command 请求体。
type ShellCommandParams struct {
	View    string `json:"view"`
	Command any    `json:"command"`
}

// Theme 是 host_hello 里的主题；变化时重发 host_hello。
type Theme struct {
	Scheme string `json:"scheme"`
	Accent string `json:"accent,omitempty"`
}

// ---------------- wake ----------------

// Wake 投递结果状态。
const (
	WakeDelivered = "delivered"
	WakeQueued    = "queued"
	WakeFailed    = "failed"
)

// WakeFrom 是唤醒来源的一方（owner/user/agent）。
type WakeFrom struct {
	Kind string `json:"kind,omitempty"`
	Name string `json:"name,omitempty"`
}

// WakeSource 是唤醒来源。From.Kind == owner 时作为用户消息进入会话，
// 其它作为 notice（不触发模型）。
//
// daemon 的 source 比文档骨架富：产物信息、reason（comment/request/task）、
// threads/requests（评论线程与请求）都在这里，而不是顶层。
type WakeSource struct {
	Kind       string        `json:"kind,omitempty"`
	ID         string        `json:"id,omitempty"`
	ArtifactID string        `json:"artifactId,omitempty"`
	URL        string        `json:"url,omitempty"`
	Title      string        `json:"title,omitempty"`
	Root       string        `json:"root,omitempty"`
	ViewURL    string        `json:"viewUrl,omitempty"`
	Summary    string        `json:"summary,omitempty"`
	Reason     string        `json:"reason,omitempty"`
	Threads    []WakeThread  `json:"threads,omitempty"`
	Requests   []WakeRequest `json:"requests,omitempty"`
	From       WakeFrom      `json:"from"`
}

// WakeComment 是评论类唤醒的正文与锚点。
type WakeComment struct {
	ID     string `json:"id,omitempty"`
	Author string `json:"author,omitempty"`
	Anchor string `json:"anchor,omitempty"`
	Text   string `json:"text,omitempty"`
}

// WakeArtifact 是唤醒关联的产物（标题用于文本前缀）。
//
// 线上有两种形状：老调用方给对象 `{id,key,title}`；daemon 的 wake.deliver 给的是
// **URL 字符串**（`open-artifact://artifact/art_x`，见 vendor 的 daemon/src/wake.ts），
// 产物 id 另在 `artifactId`。字符串必须认，否则整条 wake 在 unmarshal 就失败。
type WakeArtifact struct {
	ID    string `json:"id,omitempty"`
	Key   string `json:"key,omitempty"`
	Title string `json:"title,omitempty"`
}

// UnmarshalJSON 接受对象与字符串两种形态。字符串按 key 处理并顺手拆出 id。
func (a *WakeArtifact) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		s = strings.TrimSpace(s)
		*a = WakeArtifact{Key: s, ID: ArtifactIDOf(s)}
		return nil
	}
	type plain WakeArtifact
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*a = WakeArtifact(p)
	return nil
}

// WakeThread / WakeRequest 是 daemon 在 source 里附带的评论线程与请求（已渲染进 text，
// 这里只取锚点/去重所需的最小字段）。
type WakeThread struct {
	ID    string `json:"id,omitempty"`
	Where string `json:"where,omitempty"`
	Text  string `json:"text,omitempty"`
}

type WakeRequest struct {
	ID       string `json:"id,omitempty"`
	Label    string `json:"label,omitempty"`
	Text     string `json:"text,omitempty"`
	UserText string `json:"userText,omitempty"`
}

// WakeParams 是 wake.deliver 请求体。字段按平台文档 + 宽松兜底：平台可能把
// 正文放在 text/comment.text 两处之一，也可能带 kind 说明。
type WakeParams struct {
	Session    string        `json:"session"`
	Workspace  string        `json:"workspace,omitempty"`
	ArtifactID string        `json:"artifactId,omitempty"` // daemon：产物裸 id（artifact 字段是 URL）
	Source     WakeSource    `json:"source"`
	Text       string        `json:"text,omitempty"`
	Title      string        `json:"title,omitempty"`
	Kind       string        `json:"kind,omitempty"`
	Comment    *WakeComment  `json:"comment,omitempty"`
	Artifact   *WakeArtifact `json:"artifact,omitempty"`
}

// normalize 把两种线上形状收敛成同一份语义：产物（id/key/title）、种类、锚点。
// 必须在 Wake / TurnFromInbox 里、校验之前调用一次。
func (p *WakeParams) normalize() {
	if p.Artifact == nil {
		id := p.Source.ArtifactID
		if id == "" {
			id = p.ArtifactID
		}
		if id = ArtifactIDOf(id); id != "" {
			p.Artifact = &WakeArtifact{ID: id, Key: ArtifactKeyOf(id), Title: p.Source.Title}
		}
	}
	if p.Artifact != nil {
		a := p.Artifact
		switch {
		case a.Key != "" && a.ID == "":
			a.ID = ArtifactIDOf(a.Key)
		case a.ID != "" && a.Key == "":
			a.ID = ArtifactIDOf(a.ID)
			if a.ID != "" {
				a.Key = ArtifactKeyOf(a.ID)
			}
		}
		if a.ID == "" && a.Key != "" {
			a.ID = ArtifactIDOf(a.Key)
		}
		if a.Key == "" && a.ID != "" {
			a.Key = ArtifactKeyOf(a.ID)
		}
		if a.Title == "" {
			a.Title = p.Source.Title
		}
	}
	if p.Title == "" {
		p.Title = p.Source.Title
	}
	if p.Kind == "" {
		p.Kind = wakeKindLabel(p.Source.Reason)
	}
}

// wakeKindLabel 把 daemon 的 reason 映射成文本前缀用的中文名词。
func wakeKindLabel(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "comment":
		return "评论"
	case "request":
		return "请求"
	case "task":
		return "任务"
	}
	return ""
}

// WakeResult 是 wake.deliver 的回包。必须**先入队再返回**，不等待模型。
type WakeResult struct {
	Status string `json:"status"`
	// Session 是**实际承接**这次唤醒的会话（P0：owner 不可达时我们为产物开专属会话）。
	// 有值且 ≠ 请求里的 session 时，daemon 会把产物 owner 迁到它身上（vendor 的
	// ownership.handOver），下一次 wake 就直接投这里 —— 不带它，投递只是「这次接住了」。
	Session string `json:"session,omitempty"`
}

// AgentWroteParams 是 agent.wrote 通知体：只上报产物根下的路径。
type AgentWroteParams struct {
	Paths  []string `json:"paths"`
	Caller Caller   `json:"caller"`
}

// ---------------- skill ----------------

// SkillGetParams 是 skill.get 的请求体（name 空 = 默认 skill）。
type SkillGetParams struct {
	Name string `json:"name,omitempty"`
}

// SkillResult 是 skill.get 的回包。平台字段命名未定，Content/Text/Skill 都接。
type SkillResult struct {
	Name    string `json:"name,omitempty"`
	Version string `json:"version,omitempty"`
	Content string `json:"content,omitempty"`
	Text    string `json:"text,omitempty"`
	Skill   string `json:"skill,omitempty"`
}

// Body 返回非空的正文（按平台字段优先级）。
func (r SkillResult) Body() string {
	for _, s := range []string{r.Content, r.Text, r.Skill} {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// ---------------- daemon.json ----------------

// DaemonFile 是 `<home>/daemon.json`：daemon 自己写的连接信息（0600）。
type DaemonFile struct {
	Port    int    `json:"port"`
	Token   string `json:"token"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

// ---------------- 身份 ----------------

var artifactIDPattern = regexp.MustCompile(`art_[A-Za-z0-9_-]+`)

// ArtifactKeyOf 把产物 id 转成平台稳定 key。
func ArtifactKeyOf(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if strings.HasPrefix(id, ArtifactKeyPrefix) {
		return id
	}
	return ArtifactKeyPrefix + id
}

// ArtifactIDOf 从 key / Shell 地址 / 裸 id 里取出产物 id。
//
// 接受三种形态（都是平台真实出现过的）：
//   - open-artifact://artifact/art_abc（工具参数、view.open）
//   - http://127.0.0.1:1234/a/art_abc?oa_view=…（Shell 地址）
//   - art_abc（record/工具结果里的裸 id）
//
// 取不到返回空串（调用方必须当成 invalid_argument，而不是猜一个 id）。
func ArtifactIDOf(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.HasPrefix(v, ArtifactKeyPrefix) {
		return v[len(ArtifactKeyPrefix):]
	}
	if i := strings.Index(v, "/a/"); i >= 0 {
		rest := v[i+len("/a/"):]
		if j := strings.IndexAny(rest, "?#"); j >= 0 {
			rest = rest[:j]
		}
		if m := artifactIDPattern.FindString(rest); m != "" {
			return m
		}
	}
	return artifactIDPattern.FindString(v)
}

// artifactKey 是 ArtifactKeyOf 的包内小写别名（文档骨架的写法）。
func artifactKey(id string) string { return ArtifactKeyOf(id) }

// artifactIDOf 是 ArtifactIDOf 的包内小写别名（文档骨架的写法）。
func artifactIDOf(v string) string { return ArtifactIDOf(v) }
