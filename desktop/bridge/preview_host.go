package main

// preview_host.go —— 预览宿主（V2 §10，N10）：签名 URL + view_token + 注入 + SSE。
//
// 一句话：把版本库里的一个版本**只读地**用 HTTP 暴露在回环地址上，页面长得和磁盘上
// 一样（只多了一个 Inspector 脚本和 data-src），发布新版本时推一条 reload。
//
// 安全边界（§19.1，每一条都对应一个测试）：
//  1. 只绑 `127.0.0.1:0`（随机端口），进程内记录；
//  2. `Host` 头必须是 `127.0.0.1:<port>` / `localhost:<port>`（挡 DNS rebinding）；
//  3. 有 `Origin` 头时必须同源（挡跨站页面对回环服务的 CSRF）；
//  4. 路径签名覆盖 `wsKey\x00id\x00version\x00rel\x00exp`，TTL 10 分钟；
//  5. 首跳之后由**视图级 `view_token`**（Cookie）接管：路径签名 10 分钟就会过期，
//     而页面会活得更久（迟到 fetch / SSE 重连 / 休眠恢复），只靠签名会让页面自坏（R17）；
//  6. 不返回任何 CORS 头；所有响应 `Cache-Control: no-store` + `nosniff`。
//
// 依赖倒置：本文件只读 `artifacts.Store` 的导出方法（Get/ReadManifest/ReadVersionFile），
// 版本库的磁盘布局不进这里。

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/artifacts"
)

const (
	// previewDefaultTTL 路径签名有效期（§10.5）：只管"打开"，打开之后是 view_token 的事。
	previewDefaultTTL = 10 * time.Minute
	// previewMaxFileBytes 单文件响应上限（§10.5：超过 50MB 回 413，不流式转发）。
	// 理由：预览是给人看的，50MB 以上的产物是视频/数据集，走下载而不是预览。
	previewMaxFileBytes = 50 << 20
	// previewBeatInterval SSE 心跳：25s 比手机端的应用层心跳（15s）宽松，
	// 目的只是让中间层别把小连接当僵尸掐掉，以及让前端能区分"断线"与"页面没变"。
	previewBeatInterval = 25 * time.Second
	// previewMaxSSEPerArtifact 单产物并发 SSE 上限。多个标签/多端会各开一条，
	// 但同产物同时开 8 条以上只可能是泄漏（没有心跳会自己断，这里要兜住洪泛）。
	previewMaxSSEPerArtifact = 8
	// previewCookiePrefix 视图 Cookie 名前缀：`hai_art_<8hex>`。
	//
	// 为什么名字里带一段随机：同一个产物开两个版本（v3/v4）时两条 Cookie 的 Path
	// 不同、但浏览器会把 Path 前缀匹配的 Cookie 全都发出来；用不同名字才能让服务端
	// 分清"这个请求带的是哪条视图的令牌"。"同名不同 Path"会让后写的覆盖先写的。
	previewCookiePrefix = "hai_art_"
	// previewCookieTokenSuffix Cookie 名的随机段长度（8 个十六进制字符）。
	previewCookieTokenSuffix = 8
	// previewSigLen 签名串长度（base64url 前 22 字符 ≈ 132 bit）。
	previewSigLen = 22
	// previewEventsPath SSE 端点（§7.2：只有 reload / beat 两种事件）。
	previewEventsPath = "/__events"
	// previewInspectorPath Inspector 脚本端点；与注入器里的常量是同一个契约值。
	previewInspectorPath = "/__inspector.js"
	// previewSelectionHeader 选区上报的请求头（S1）。
	//
	// 为什么复用一个**已验签的文档路径**做 POST，而不是新开 `/__selection` 路由：
	// 新路由要么再开一次鉴权面（自己再签一次名），要么变成"任何本机进程都能写的端点"。
	// 复用文档路径 + 视图 Cookie/路径签名，等于"能打开这一页的人才能从这一页上报"，
	// 鉴权面一个字节都没扩大。请求头是**门槛不是凭据**（凭据仍是 Cookie/签名）。
	previewSelectionHeader = "X-Hai-Selection"
	// previewSelectionMaxBytes 单条选区消息上限（§14.9：payload ≤2KB，留足包装与未来字段）。
	previewSelectionMaxBytes = 64 << 10
)

// PreviewSelection 页面侧上报的一条选区消息（原样透传 inspector 的 JSON）。
//
// 不在这里解析 payload 的语义：图层（Inspector ↔ Host 协议，§7）只有它知道 8 种 kind
// 的字段差异；宿主只负责"哪一版、原文是什么、别丢字节"。
type PreviewSelection struct {
	ArtifactID artifacts.ArtifactID
	Version    int
	// SessionID 打开这个预览的会话（B10）；空 = 老 URL / 非会话入口。
	//
	// 为什么由宿主填而不是让页面自报：页面是产物自己的 HTML（可能是恶意内容），
	// 它能伪造任意 payload，但不该能决定"这条选区算哪个会话的"。宿主从视图令牌
	// 反查（viewForRequest），页面碰不到这个字段。
	SessionID string
	Raw       json.RawMessage
}

// PreviewInspector Inspector 握手/能力的变化（§5.1 状态机的段首）。
//
// 四种 type 合成一条事件：ready/enabled/disabled/focus 都不带选区内容，前端只需要
// 更新"Inspector 现在到哪一步了"，分开四条事件只会让前端多三个 case。
type PreviewInspector struct {
	ArtifactID artifacts.ArtifactID
	Version    int
	SessionID  string
	Raw        json.RawMessage
}

// PreviewRuntimeError 页面运行时报错（§15 自检的采集端）：window.onerror /
// unhandledrejection 的原样上报。
type PreviewRuntimeError struct {
	ArtifactID artifacts.ArtifactID
	Version    int
	Raw        json.RawMessage
}

// WithPreviewRuntimeErrorSink 运行时报错的接收端（nil = 只回 204，不外送）。
func WithPreviewRuntimeErrorSink(fn func(PreviewRuntimeError)) PreviewOption {
	return func(h *PreviewHost) {
		if fn != nil {
			h.onRuntimeError = fn
		}
	}
}

// WithPreviewSelectionSink 选区消息的接收端（nil = 不接收：上报仍回 204，但不往外送）。
//
// 回调在 HTTP 处理 goroutine 里执行，实现方**不得**阻塞（bridge 侧只做一次 writeLine）。
func WithPreviewSelectionSink(fn func(PreviewSelection)) PreviewOption {
	return func(h *PreviewHost) {
		if fn != nil {
			h.onSelection = fn
		}
	}
}

// WithPreviewInspectorSink Inspector 握手事件的接收端（nil = 不接收，上报仍回 204）。
func WithPreviewInspectorSink(fn func(PreviewInspector)) PreviewOption {
	return func(h *PreviewHost) {
		if fn != nil {
			h.onInspector = fn
		}
	}
}

// ErrPreviewCrossWorkspace 保留的哨兵（Phase 2 之后不再返回）。
//
// 全局库把"产物属于哪个工作区"降级成来源记录，跨工作区预览是正常路径，不是错误。
// 变量留着是为了不改变既有导出面（外部仍可 errors.Is），但没有任何调用点。
//
// 单独一个错误：命令面要把它翻成 FORBIDDEN 而不是 NOT_FOUND —— "不属于你"和
// "不存在"对排查完全不是一件事。
var ErrPreviewCrossWorkspace = errors.New("artifact belongs to another workspace")

// PreviewOption 预览宿主的构造选项（默认值即生产口径；选项只给测试定制）。
type PreviewOption func(*PreviewHost)

// WithPreviewTTL 改路径签名有效期。0 = 默认 10 分钟；负数允许（测试过期路径）。
func WithPreviewTTL(d time.Duration) PreviewOption {
	return func(h *PreviewHost) {
		if d != 0 {
			h.ttl = d
		}
	}
}

// WithPreviewMaxFileBytes 改单文件响应上限（测试用：不必真造 50MB 就能覆盖 413）。
func WithPreviewMaxFileBytes(n int64) PreviewOption {
	return func(h *PreviewHost) {
		if n > 0 {
			h.maxFileBytes = n
		}
	}
}

// WithPreviewLogger 注入日志出口（默认丢弃）。
//
// 谁需要它：签名失败/跨源请求这类"本该不发生"的请求要有痕迹，但宿主不该决定写到哪里
// （bridge 有 stdout 协议、测试有自己的 buffer）。
func WithPreviewLogger(fn func(format string, args ...any)) PreviewOption {
	return func(h *PreviewHost) {
		if fn != nil {
			h.logf = fn
		}
	}
}

// previewView 一条视图令牌（Cookie 里那把钥匙）绑定的 (id, version)。
//
// 令牌**不绑定具体文件**：同一视图下的任何子资源都该能加载，否则 `<img src>` 每张图
// 都要单独签名——这正是 R17 要避免的事。
type previewView struct {
	id      artifacts.ArtifactID
	version int
	// sid 打开这条视图的会话（B10）；空 = 老 URL / 非会话入口。
	sid string
	// createdAt 令牌登记时刻（诊断用：视图表不设过期，但"这条视图是多久以前开的"
	// 是排查"选区落到了哪个会话"的第一手信息）。
	createdAt time.Time
}

// previewSub 一条 SSE 订阅（一个已连接的页面）。
type previewSub struct {
	id   artifacts.ArtifactID
	ch   chan string
	done chan struct{}
	once sync.Once
}

func newPreviewSub(id artifacts.ArtifactID) *previewSub {
	return &previewSub{id: id, ch: make(chan string, 4), done: make(chan struct{})}
}

// send 非阻塞投递：慢客户端不能拖住发布路径（Reload 是在 publish 之后同步调的）。
func (s *previewSub) send(ev string) {
	select {
	case s.ch <- ev:
	default: // 缓冲区满 = 这个客户端已经跟不上了，丢掉这一条；下一次 reload 会补上
	}
}

func (s *previewSub) close() { s.once.Do(func() { close(s.done) }) }

// PreviewHost 一个工作区一个预览服务（进程内、随机端口、独立 secret）。
type PreviewHost struct {
	store *artifacts.Store
	// wsKey 版本库用的键（工作区绝对路径）；slug 是它在 URL 里的样子。
	//
	// 为什么 URL 里不用 wsKey 原文：它是绝对路径（`/Users/x/ws`），直接拼进 URL 会把
	// 路径分隔符变成路由分隔符（`//Users/x/ws/...`），签名段也就没法当独立 segment 校验。
	// slug = `ws_` + sha256(wsKey) 前 12 hex，稳定、无斜杠、不泄露本机目录结构。
	// 签名仍然覆盖**真实** wsKey。
	wsKey        string
	slug         string
	secret       []byte
	ttl          time.Duration
	maxFileBytes int64
	logf         func(format string, args ...any)
	// onSelection 选区上报接收端（S1；nil = 没人接，消息丢弃但不报错）。
	onSelection func(PreviewSelection)
	// onRuntimeError 页面运行时报错接收端（§15 自检；nil = 丢弃）。
	onRuntimeError func(PreviewRuntimeError)
	// onInspector Inspector 握手事件接收端（§5.1；nil = 丢弃）。
	onInspector func(PreviewInspector)

	ln   net.Listener
	srv  *http.Server
	port int

	mu    sync.Mutex
	views map[string]previewView
	// openSIDs 首跳 URL（已签名）→ 会话 id；文档首跳据此把 sid 写进它下发的
	// 视图 Cookie（见 setViewCookie）。
	//
	// 为什么需要这张表：`Open()` 建的那条视图令牌从来不会到达浏览器（URL 里带的是
	// 路径签名，不是令牌），浏览器拿到的 Cookie 是 serveArtifact 当场新签的 —— 不在
	// 这里记一笔，sid 就断在"签发"与"下发"之间，选区永远归不到会话。key 是
	// `id|version|sig|exp`：正是首跳 URL 的身份，页面上别的请求不会命中。
	openSIDs map[string]string
	subs     map[artifacts.ArtifactID]map[*previewSub]struct{}
	// selectionLast 选区上报节流表（key = `id@version`），由 mu 保护。
	selectionLast map[string]time.Time
	// selectionPending / selectionTimers 尾沿合并：窗口内只保留**最后一条**，窗口结束
	// 再交付。选区是状态，不是事件流 —— 丢掉最后一条会让 chip 永远停在旧元素上
	// （↑/↓ 层级导航、连续点两个元素时最容易踩到）。
	selectionPending map[string]PreviewSelection
	selectionTimers  map[string]*time.Timer
	closed           bool
	wg               sync.WaitGroup
}

// NewPreviewHost 起一个预览服务（监听成功才返回；失败时不留半启动状态）。
func NewPreviewHost(store *artifacts.Store, wsKey string, opts ...PreviewOption) (*PreviewHost, error) {
	if store == nil {
		return nil, errors.New("preview host: store is nil")
	}
	wsKey = strings.TrimSpace(wsKey)
	if wsKey == "" {
		return nil, errors.New("preview host: wsKey is empty")
	}
	h := &PreviewHost{
		store:        store,
		wsKey:        wsKey,
		slug:         previewWSKeySlug(wsKey),
		ttl:          previewDefaultTTL,
		maxFileBytes: previewMaxFileBytes,
		logf:         func(string, ...any) {},
		views:        map[string]previewView{},
		subs:         map[artifacts.ArtifactID]map[*previewSub]struct{}{},
	}
	for _, o := range opts {
		if o != nil {
			o(h)
		}
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("preview host: secret: %w", err)
	}
	h.secret = secret

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("preview host: listen: %w", err)
	}
	h.ln = ln
	if a, ok := ln.Addr().(*net.TCPAddr); ok {
		h.port = a.Port
	} else {
		ln.Close()
		return nil, errors.New("preview host: unexpected listener type")
	}
	h.srv = &http.Server{
		Handler:           http.HandlerFunc(h.handle),
		ReadHeaderTimeout: 10 * time.Second,
	}
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		if err := h.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			h.logf("preview host: serve: %v", err)
		}
	}()
	return h, nil
}

// previewWSKeySlug 把工作区路径折成 URL 段（见 PreviewHost.wsKey 的注释）。
func previewWSKeySlug(wsKey string) string {
	sum := sha256.Sum256([]byte(wsKey))
	return "ws_" + hex.EncodeToString(sum[:])[:12]
}

// Close 停监听并断开所有 SSE；幂等（重复调不报错）。
func (h *PreviewHost) Close() error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	subs := make([]*previewSub, 0, len(h.subs))
	for _, set := range h.subs {
		for s := range set {
			subs = append(subs, s)
		}
	}
	h.subs = nil
	h.views = nil
	h.openSIDs = nil
	for _, t := range h.selectionTimers {
		t.Stop()
	}
	h.selectionTimers = nil
	h.selectionPending = nil
	h.mu.Unlock()

	for _, s := range subs {
		s.close()
	}
	var err error
	if h.srv != nil {
		err = h.srv.Close() // 同时关掉在飞的连接（含 SSE 的 hijacked 之外的响应）
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
	}
	h.wg.Wait()
	return err
}

// Reload 向该产物的所有视图广播 reload（publish 之后调用）。
//
// 为什么要按 id 广播而不是按版本：打开着 v3 的页面在 v4 发布后**也**该知道"有新版本了"
// ——前端据此决定自动切到新版本还是给一条"有新版本"的提示（§14.12）。播哪一半由前端定。
func (h *PreviewHost) Reload(id artifacts.ArtifactID) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	subs := make([]*previewSub, 0, len(h.subs[id]))
	for s := range h.subs[id] {
		subs = append(subs, s)
	}
	h.mu.Unlock()
	for _, s := range subs {
		s.send("reload")
	}
}

// PreviewOpen 一次打开预览的全部事实（URL/版本/能力判定需要的 partial，§17.5）。
//
// 为什么要打包而不是让调用方自己再查一遍 store：能力判定要的 partial 只有读到入口
// blob 才知道（InjectionPartial 与注入器同源），而 URL 里那个版本号可能只是 "0"（= 最新）。
// 把"这次打开到底是哪一版、哪个文件、能不能 full"一次返回，命令面就不用二次解析。
type PreviewOpen struct {
	URL       string
	ViewToken string
	ExpiresAt time.Time
	Artifact  artifacts.Artifact
	Version   artifacts.ArtifactVersion
	EntryRel  string
	Partial   bool
}

// Open 生成一个可打开的预览地址（并按需登记视图令牌）。
//
// 返回：
//   - URL 形如 `http://127.0.0.1:<port>/<slug>/<id>/<v>/<sig>/<rel>?e=<unix>`；
//   - ViewToken 视图令牌（前端可缓存；子资源与 SSE 都靠它，见 §10.1）；
//   - ExpiresAt 路径签名的到期时刻（过期后**页面仍可用**，只是不能再开新 URL）；
//   - sid 打开这条预览的会话（B10）：空 = 老调用方 / 非会话入口。
//
// entry 为空表示入口页；非空时可以是"入口目录相对"或"manifest 键"两种写法。
func (h *PreviewHost) Open(id artifacts.ArtifactID, version int, entry, sid string) (PreviewOpen, error) {
	if h == nil {
		return PreviewOpen{}, errors.New("preview host: nil")
	}
	if strings.TrimSpace(string(id)) == "" {
		return PreviewOpen{}, errors.New("preview host: empty artifact id")
	}
	a, err := h.store.Get(id)
	if err != nil {
		return PreviewOpen{}, err
	}
	// 全局库：**不按来源工作区拒绝**。wsKey 只是宿主身份（签名/Cookie 的域），
	// 不是产物归属键 —— 跨工作区打开的产物必须能在当前宿主里预览（§3 表 preview 行）。
	if version <= 0 {
		version = a.Latest
	}
	if version < 1 {
		return PreviewOpen{}, fmt.Errorf("%w: %s has no version yet", artifacts.ErrVersionNotFound, id)
	}
	v, err := h.store.ReadManifest(id, version)
	if err != nil {
		return PreviewOpen{}, err
	}
	rel, err := previewEntryRel(v, entry)
	if err != nil {
		return PreviewOpen{}, err
	}
	// rel="" 表示"入口页本身"（URL 不带文件名）；算 partial / 判断 SVG 壳时要用
	// 真正的入口键，否则 .svg 入口会被当成非 SVG，壳标记丢失。
	docRel := rel
	if docRel == "" {
		docRel = v.Entry
	}
	// partial 只在能读到入口 blob 时才算得出来；读不到就当 full（真正的读取失败会在
	// 页面请求时以 404/410 暴露，不该把"库读不动"伪装成"页面太大"）。
	partial := false
	if data, rerr := h.store.ReadVersionFile(id, version, docRel); rerr == nil {
		partial = artifacts.InjectionPartial(data)
	}
	exp := time.Now().Add(h.ttl)
	sig := h.sign(id, version, rel, exp.Unix())
	var b strings.Builder
	fmt.Fprintf(&b, "http://127.0.0.1:%d/%s/%s/%d/%s/", h.port, h.slug, url.PathEscape(string(id)), version, sig)
	if rel != "" {
		b.WriteString(previewEscapeRel(rel))
	}
	fmt.Fprintf(&b, "?e=%d", exp.Unix())
	// 只给**文档首跳**打壳标记：同目录的 .svg 子资源（被 <img>/<use> 引用）必须继续
	// 按 image/svg+xml 原样发，否则一张图会变成一整个 HTML 文档。
	if previewIsSVG(docRel) {
		b.WriteString("&shell=svg")
	}

	tok, err := h.newView(id, version, sid)
	if err != nil {
		return PreviewOpen{}, err
	}
	// 记下"这条签名 URL 属于哪个会话"：文档首跳（serveArtifact）据此把 sid 写进它
	// 下发的视图 Cookie。空 sid 不用记（记了也只会把老 URL 的视图算成"某个会话"）。
	h.rememberOpenSID(id, version, sig, exp.Unix(), sid)
	return PreviewOpen{
		URL: b.String(), ViewToken: tok, ExpiresAt: exp,
		Artifact: a, Version: v, EntryRel: rel, Partial: partial,
	}, nil
}

// URL 保留旧签名，内部走 Open（老调用方不关心 design/sid）。
func (h *PreviewHost) URL(id artifacts.ArtifactID, version int, entry string) (string, string, time.Time, error) {
	o, err := h.Open(id, version, entry, "")
	return o.URL, o.ViewToken, o.ExpiresAt, err
}

// openSIDKey 首跳 URL 的身份键（签名的全部输入 + 过期时刻）。
func openSIDKey(id artifacts.ArtifactID, version int, sig string, exp int64) string {
	return string(id) + "|" + strconv.Itoa(version) + "|" + sig + "|" + strconv.FormatInt(exp, 10)
}

// rememberOpenSID 登记"这条签名 URL 是哪个会话开的"。
//
// 顺带按过期时刻清旧条目：签名 URL 的有效期就是 TTL（10 分钟），过期的条目永远不会
// 再被命中，留着只会让这张表随"打开过多少次预览"无界增长。
func (h *PreviewHost) rememberOpenSID(id artifacts.ArtifactID, version int, sig string, exp int64, sid string) {
	if sid == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	if h.openSIDs == nil {
		h.openSIDs = map[string]string{}
	}
	now := time.Now().Unix()
	for k := range h.openSIDs {
		// key 的末段是过期时刻；解析失败（不该发生）就当过期条目清掉。
		i := strings.LastIndexByte(k, '|')
		if i < 0 {
			delete(h.openSIDs, k)
			continue
		}
		if e, err := strconv.ParseInt(k[i+1:], 10, 64); err != nil || e < now {
			delete(h.openSIDs, k)
		}
	}
	h.openSIDs[openSIDKey(id, version, sig, exp)] = sid
}

// openSIDFor 取首跳 URL 对应的会话（没有登记过返回空串）。
func (h *PreviewHost) openSIDFor(id artifacts.ArtifactID, version int, sig string, exp int64) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.openSIDs[openSIDKey(id, version, sig, exp)]
}

// previewEntryRel 把 URL() 的 entry 参数归一成"入口目录相对路径"（入口页 = ""）。
//
// 三种输入都要支持：
//   - ""：入口页，URL 以 `/` 结尾（浏览器按目录解析相对链接，正好对上 base href）；
//   - "about.html"：入口目录相对（多页产物里点进来的一页）；
//   - "artifacts/landing/about.html"：manifest 键（工具/Agent 直接照 manifest 说话）。
func previewEntryRel(v artifacts.ArtifactVersion, entry string) (string, error) {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		return "", nil
	}
	rel, err := artifacts.NormalizeRel(entry)
	if err != nil {
		return "", err
	}
	dir := path.Dir(v.Entry)
	if rel == v.Entry || (dir != "." && strings.HasPrefix(rel, dir+"/")) {
		rel = strings.TrimPrefix(strings.TrimPrefix(rel, dir), "/")
	}
	if rel == "" {
		return "", nil
	}
	if _, ok := v.Files[path.Join(dir, rel)]; !ok {
		if _, ok := v.Files[rel]; !ok {
			return "", fmt.Errorf("%w: %s v%d has no %q", artifacts.ErrFileNotFound, v.ArtifactID, v.Version, entry)
		}
	}
	return rel, nil
}

// previewEscapeRel 逐段转义相对路径（保留 `/` 分隔）。
func previewEscapeRel(rel string) string {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}

// sign 路径签名：HMAC-SHA256(secret, wsKey\x00id\x00version\x00rel\x00exp) 的前 22 字符。
//
// 每个字段都必须进 HMAC：
//   - wsKey：换工作区不能靠改路径段绕过；slug 只是丑化，不是凭据；
//   - id / version：不能把一个产物的签名挪给另一个产物/另一个版本；
//   - rel：子资源不能"借"入口页的签名去读版本里没打算暴露的文件；
//   - exp：不能把 `?e=` 往后改（否则 TTL 形同虚设）。
func (h *PreviewHost) sign(id artifacts.ArtifactID, version int, rel string, exp int64) string {
	mac := hmac.New(sha256.New, h.secret)
	fmt.Fprintf(mac, "%s\x00%s\x00%d\x00%s\x00%d", h.wsKey, id, version, rel, exp)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))[:previewSigLen]
}

// sigMatches 常量时间比较（签名是凭据，别让比较耗时泄漏前缀）。
func (h *PreviewHost) sigMatches(id artifacts.ArtifactID, version int, rel, sig string, exp int64) bool {
	if len(sig) != previewSigLen || exp <= 0 {
		return false
	}
	want := h.sign(id, version, rel, exp)
	return subtle.ConstantTimeCompare([]byte(want), []byte(sig)) == 1
}

// newView 登记一条视图令牌（随机 32 字节 base64url）。
//
// 不设过期：视图的生命周期 = 宿主进程的生命周期（§19.1「view_token 随视图存续」）。
// 视图表的规模只有"用户打开过多少个预览"，且 Close 时整表丢弃。
func (h *PreviewHost) newView(id artifacts.ArtifactID, version int, sid string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("preview host: view token: %w", err)
	}
	tok := base64.RawURLEncoding.EncodeToString(raw)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return "", errors.New("preview host: closed")
	}
	h.views[tok] = previewView{id: id, version: version, sid: sid, createdAt: time.Now()}
	h.mu.Unlock()
	return tok, nil
}

// viewCookieValid 请求里是否带着"这个 (id, version) 的有效视图 Cookie"。
//
// 为什么要遍历所有 `hai_art_*` Cookie 而不是只取一个名字：同产物两个版本同时打开时，
// 两条 Cookie 的 Path 都可能是当前请求的前缀，浏览器会把两条都发上来；服务端按
// 「哪条属于我这个 (id, version)」挑，而不是按名字猜。
func (h *PreviewHost) viewCookieValid(r *http.Request, id artifacts.ArtifactID, version int) bool {
	for _, c := range r.Cookies() {
		if !strings.HasPrefix(c.Name, previewCookiePrefix) {
			continue
		}
		h.mu.Lock()
		v, ok := h.views[c.Value]
		h.mu.Unlock()
		if ok && v.id == id && v.version == version {
			return true
		}
	}
	return false
}

// viewForRequest 从视图 Cookie 反查这条请求的视图（选区/握手事件要带 sid）。
//
// 为什么按 Cookie 反查而不是让页面自报 sid：sid 是"这条选区算谁的"的唯一依据，
// 页面（产物自己的 HTML，可能是恶意内容）没有资格声明它。
func (h *PreviewHost) viewForRequest(r *http.Request, id artifacts.ArtifactID, version int) (previewView, bool) {
	for _, c := range r.Cookies() {
		if !strings.HasPrefix(c.Name, previewCookiePrefix) {
			continue
		}
		h.mu.Lock()
		v, ok := h.views[c.Value]
		h.mu.Unlock()
		if ok && v.id == id && v.version == version {
			return v, true
		}
	}
	return previewView{}, false
}

// handle 是唯一入口：先把"这条请求该不该进"判完，再分路由。
func (h *PreviewHost) handle(w http.ResponseWriter, r *http.Request) {
	if !h.trustedHost(r) {
		h.deny(w, r, http.StatusForbidden, "bad host")
		return
	}
	if !h.trustedOrigin(r) {
		h.deny(w, r, http.StatusForbidden, "cross-site origin")
		return
	}
	// 只读服务只放行一种写：选区上报（S1）。判据是"请求头 + 不是两个自有端点"，
	// 真正的鉴权在 serveArtifact 里（Cookie/路径签名），这里只负责不给别的 POST 开门。
	if r.Method == http.MethodPost {
		if r.Header.Get(previewSelectionHeader) == "1" &&
			r.URL.Path != previewInspectorPath && r.URL.Path != previewEventsPath {
			h.serveArtifact(w, r)
			return
		}
		w.Header().Set("Allow", "GET, HEAD")
		h.deny(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		h.deny(w, r, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	switch r.URL.Path {
	case previewInspectorPath:
		h.serveInspector(w, r)
	case previewEventsPath:
		h.serveEvents(w, r)
	default:
		h.serveArtifact(w, r)
	}
}

// trustedHost Host 头白名单（挡 DNS rebinding：攻击者把自己的域名解析到 127.0.0.1）。
func (h *PreviewHost) trustedHost(r *http.Request) bool {
	host := r.Host
	return host == "127.0.0.1:"+strconv.Itoa(h.port) ||
		host == "localhost:"+strconv.Itoa(h.port) ||
		host == "[::1]:"+strconv.Itoa(h.port)
}

// trustedOrigin 有 Origin 时必须同源；没有 Origin（顶层导航、curl、SSE）才放行。
//
// 注意 `Origin: null` 一律拒绝：沙箱 iframe 与跨站页面都会发 null，而我们没有任何
// 合法场景需要一个 null 源来读版本库（§19.1）。
func (h *PreviewHost) trustedOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	return origin == "http://127.0.0.1:"+strconv.Itoa(h.port) ||
		origin == "http://localhost:"+strconv.Itoa(h.port)
}

// deny 统一拒绝响应：不带任何 CORS 头（§19.1），也不带可探测的内部信息。
func (h *PreviewHost) deny(w http.ResponseWriter, r *http.Request, code int, msg string) {
	hdr := w.Header()
	hdr.Set("Content-Type", "text/plain; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		io.WriteString(w, msg+"\n")
	}
}

// serveInspector 下发 Inspector 脚本（go:embed，来自 artifacts/inspector.js）。
//
// 为什么同源下发而不内联进每个页面：内联会让每份 HTML 响应都多出几十 KB，
// 而且 `nonce` 的唯一作用就是标记"这一份脚本是本次响应授权的"——放在同源路径上
// 才能用查询串携带。
func (h *PreviewHost) serveInspector(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("Content-Type", "application/javascript; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	body := InspectorScript()
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(body)
	}
}

// InspectorScript 页面侧 Inspector 的源码（go:embed 的 artifacts/inspector.js）。
//
// 转发一层而不是让调用方直接 import artifacts：本文件已经是"预览宿主"对外的唯一门面，
// 路由 /__inspector.js 与注入器里的 script src 是同一个常量（previewInspectorPath），
// 让这两处必须一起改的东西尽量挨着。
func InspectorScript() []byte { return artifacts.InspectorScript() }

// serveEvents SSE：`reload`（有新版本）/ `beat`（心跳）。
func (h *PreviewHost) serveEvents(w http.ResponseWriter, r *http.Request) {
	token := r.URL.Query().Get("token")
	h.mu.Lock()
	view, ok := h.views[token]
	closed := h.closed
	h.mu.Unlock()
	if closed {
		h.deny(w, r, http.StatusServiceUnavailable, "closed")
		return
	}
	if !ok || token == "" {
		h.deny(w, r, http.StatusForbidden, "bad view token")
		return
	}
	flusher, canFlush := w.(http.Flusher)
	if !canFlush {
		h.deny(w, r, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	sub := newPreviewSub(view.id)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[artifacts.ArtifactID]map[*previewSub]struct{}{}
	}
	set := h.subs[view.id]
	if set == nil {
		set = map[*previewSub]struct{}{}
		h.subs[view.id] = set
	}
	if len(set) >= previewMaxSSEPerArtifact {
		h.mu.Unlock()
		h.deny(w, r, http.StatusTooManyRequests, "too many streams")
		return
	}
	set[sub] = struct{}{}
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		if s := h.subs[view.id]; s != nil {
			delete(s, sub)
			if len(s) == 0 {
				delete(h.subs, view.id)
			}
		}
		h.mu.Unlock()
		sub.close()
	}()

	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream; charset=utf-8")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "event: beat\ndata: %s\n\n", previewEventData("beat", view.id, view.version))
	flusher.Flush()

	tick := time.NewTicker(previewBeatInterval)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.done:
			return
		case ev := <-sub.ch:
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev, previewEventData(ev, view.id, view.version))
			flusher.Flush()
		case <-tick.C:
			fmt.Fprintf(w, "event: beat\ndata: %s\n\n", previewEventData("beat", view.id, view.version))
			flusher.Flush()
		}
	}
}

// previewEventData SSE 载荷：JSON（前端 JSON.parse，不用再拼字符串）。
func previewEventData(ev string, id artifacts.ArtifactID, version int) string {
	return fmt.Sprintf(`{"type":%q,"artifactId":%q,"version":%d,"ts":%d}`, ev, string(id), version, time.Now().UnixMilli())
}

// serveArtifact 路由 `/<wsKey>/<id>/<v>/<sig>/<path...>` 的取文件响应。
func (h *PreviewHost) serveArtifact(w http.ResponseWriter, r *http.Request) {
	segs := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 5)
	if len(segs) < 4 {
		h.deny(w, r, http.StatusNotFound, "not found")
		return
	}
	slug, idSeg, vSeg, sig := segs[0], segs[1], segs[2], segs[3]
	rest := ""
	if len(segs) == 5 {
		rest = segs[4]
	}
	if !h.slugMatches(slug) {
		h.logf("preview: cross-workspace request %q", r.URL.Path)
		h.deny(w, r, http.StatusForbidden, "cross-workspace")
		return
	}
	id := artifacts.ArtifactID(idSeg)
	version, err := strconv.Atoi(vSeg)
	if err != nil || version < 1 {
		h.deny(w, r, http.StatusForbidden, "bad version")
		return
	}
	rel := strings.TrimSuffix(rest, "/")
	if rel != "" {
		norm, err := artifacts.NormalizeRel(rel)
		if err != nil {
			h.deny(w, r, http.StatusForbidden, "bad path")
			return
		}
		rel = norm
	}

	// 凭据：Cookie（视图令牌）或路径签名，任一有效即放行（§10.1 / R17）。
	exp, _ := strconv.ParseInt(r.URL.Query().Get("e"), 10, 64)
	if !h.viewCookieValid(r, id, version) {
		if !h.sigMatches(id, version, rel, sig, exp) {
			h.logf("preview: bad signature %s v%d %q", id, version, rel)
			h.deny(w, r, http.StatusForbidden, "bad signature")
			return
		}
		if time.Now().Unix() > exp {
			h.deny(w, r, http.StatusGone, "url expired, reopen the artifact")
			return
		}
	}

	if _, err := h.store.Get(id); err != nil {
		h.deny(w, r, http.StatusNotFound, "artifact not found")
		return
	}
	// 来源工作区不参与鉴权（见 Open 的同一条注释）：签名/Cookie 已经证明"这个人能看这一版"。
	// 选区上报：走到这里说明凭据（Cookie 或路径签名）已通过。
	// 放在读 manifest 之前：上报不需要文件清单，版本被 GC 时也该能报（模型会收到
	// VERSION_GONE，比"点了没反应"好）。
	if r.Method == http.MethodPost {
		h.readSelection(w, r, id, version)
		return
	}
	v, err := h.store.ReadManifest(id, version)
	if err != nil {
		h.deny(w, r, http.StatusNotFound, "version not found")
		return
	}
	key, data, err := h.readVersionRel(v, rel)
	if err != nil {
		h.deny(w, r, http.StatusNotFound, "file not found")
		return
	}
	if int64(len(data)) > h.maxFileBytes {
		h.deny(w, r, http.StatusRequestEntityTooLarge, "file too large to preview")
		return
	}

	hdr := w.Header()
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Type", previewContentType(key))

	if previewIsHTML(key) || (previewIsSVG(key) && r.URL.Query().Get("shell") == "svg") {
		nonce := previewNonce()
		base := fmt.Sprintf("/%s/%s/%d/%s/", h.slug, url.PathEscape(string(id)), version, sig)
		// Rel 用 manifest 键（= 文件的工作区相对路径）：Inspector 的 data-src 前缀与
		// `<source path>` 必须是同一个字符串，模型才能拿它去 source_get/artifact_edit。
		// VersionID 让 Inspector 告诉宿主"我看到的是哪一份字节"（§6.1）。
		identity := artifacts.PreviewIdentity{
			Rel:        key,
			BaseURL:    base,
			Nonce:      nonce,
			ArtifactID: string(id),
			Version:    version,
			VersionID:  v.VersionID,
		}
		var out []byte
		var partial bool
		if previewIsSVG(key) {
			// SVG 入口包成 HTML 壳：data-src 行号仍按原 SVG 文件算，Inspector 与选区
			// 协议完全复用 HTML 链路（见 artifacts/svg.go）。
			out, partial = artifacts.SVGPreviewShell(data, identity)
			hdr.Set("Content-Type", "text/html; charset=utf-8")
		} else {
			out, partial = artifacts.InjectPreviewWithIdentity(data, identity)
		}
		if partial {
			hdr.Set("X-Artifact-Injected", "partial")
		} else {
			hdr.Set("X-Artifact-Injected", "full")
		}
		data = out
	}
	// 所有 200 的版本内响应都下发视图 Cookie（**不只**入口 HTML）。
	//
	// 为什么非 HTML 也要发：入口可能是 .svg / .css / .json（图表、样式表、数据文件），
	// 它们引用的子资源同样走 `/<slug>/<id>/<v>/<path>`。只有 HTML 分支发 Cookie 的话，
	// 这类页面首跳拿不到令牌，子资源就只能靠路径签名 —— 而签名是按 (rel) 逐文件算的，
	// 页面里 `<img src="内嵌资源">`、CSS 的 url()、fetch 拼出来的地址天然带不上，
	// 于是整页 403，用户看到的是「预览坏了」而不是「权限不足」。
	//
	// 为什么这样不放大权限：
	//   - Cookie 的 Path 精确到 `/<slug>/<id>/<v>/`（见 setViewCookie），别的产物/版本
	//     收不到它；SameSite=Strict 让跨站请求根本不带它，handle 里还有 Host/Origin 校验；
	//   - 能走到这里的请求都已经过了凭据校验（视图 Cookie 或路径签名），所以下发它
	//     等于确认「打开这一页的人」对「这一页的资源」的关系，没有越过原授权；
	//   - 已有有效令牌就不刷新（setViewCookie 首行），因此 Cookie **不会**随子资源
	//     请求增长，数量上界仍是「打开过的 (产物, 版本) 数」。
	// 文档首跳的 sid：Open() 登记过才非空（老 URL / 非会话入口为空）。
	h.setViewCookie(w, id, version, r, h.openSIDFor(id, version, sig, exp))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		w.Write(data)
	}
}

// readSelection 收一条页面侧消息（POST + previewSelectionHeader）。
//
// 校验顺序与安全口径：
//  1. Content-Type 必须是 JSON —— 表单/纯文本一律拒（挡 CSRF 式的简单请求）；
//  2. 体积上限 64KB（§6.2：payload ≤4KB，超限只可能是有人在刷）；
//  3. 只接受协议闭集里的 9 种 type（§6.7 / §17.12）：两条选区、一条运行时错误、
//     六条 Inspector 握手/能力/菜单/设计动作事件。**闭集**是这一层的核心承诺 —— 页面不能靠
//     "发明一个 type" 让宿主外送任意内容；
//  4. 解析失败回 400，但**不**把解析错误原文回给页面（不回显内部结构）。
func (h *PreviewHost) readSelection(w http.ResponseWriter, r *http.Request, id artifacts.ArtifactID, version int) {
	if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		h.deny(w, r, http.StatusUnsupportedMediaType, "application/json required")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, previewSelectionMaxBytes+1))
	if err != nil {
		h.deny(w, r, http.StatusBadRequest, "read body failed")
		return
	}
	if len(body) > previewSelectionMaxBytes {
		h.deny(w, r, http.StatusRequestEntityTooLarge, "selection message too large")
		return
	}
	var msg struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(body, &msg) != nil {
		h.deny(w, r, http.StatusBadRequest, "malformed json")
		return
	}
	// 会话归属：页面不自报 sid，宿主从视图 Cookie 反查（B10）。
	view, _ := h.viewForRequest(r, id, version)
	sid := view.sid
	switch msg.Type {
	// 运行时报错（§15 自检的采集端）：不需要 1s 节流（一次页面崩溃只有几条），
	// 也不进选区 sink。与选区同源同鉴权，所以复用同一个通道。
	case "runtime_error":
		if h.onRuntimeError != nil {
			h.onRuntimeError(PreviewRuntimeError{ArtifactID: id, Version: version, Raw: json.RawMessage(body)})
		}
	// Inspector 握手/能力（§5.1）：同样不节流 —— 它们是**状态变化**，不是高频事件流，
	// 节流反而会把"刚启用又禁用"压成一条，前端状态机停在一个过期的档位上。
	case "inspector_ready", "inspector_enabled", "inspector_disabled", "design_focus_composer", "context_action", "design_action":
		if h.onInspector != nil {
			h.onInspector(PreviewInspector{ArtifactID: id, Version: version, SessionID: sid, Raw: json.RawMessage(body)})
		}
	case "selection_changed", "selection_rejected":
		// 节流（inspector 已按 100ms 节流，这里兜住"页面被改过/多标签同开"的洪泛）：
		// 同一视图 1 秒内只交付一条，但窗口内**保留最后一条**，窗口结束补发。
		// 直接丢中间态是对的；丢最后一条会让 chip 停在旧元素（↑/↓ 导航就踩这个）。
		if h.onSelection != nil {
			h.queueSelection(PreviewSelection{ArtifactID: id, Version: version, SessionID: sid, Raw: json.RawMessage(body)})
		}
	default:
		h.deny(w, r, http.StatusBadRequest, "unsupported message type")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// queueSelection 选区上报的每秒节流（per 视图），带**尾沿合并**。
//
// 语义：窗口内的第一条立即交付；窗口内的后续消息只留最后一条，窗口结束时补发。
// 为什么不能简单丢弃：选区是"当前选中了什么"的状态，最后一条才是真值。连续点
// 两个元素 / ↑↓ 层级导航都在 1 秒内完成，丢掉最后一条 = chip 永远落后一步。
func (h *PreviewHost) queueSelection(sel PreviewSelection) {
	key := string(sel.ArtifactID) + "@" + strconv.Itoa(sel.Version)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	if h.selectionLast == nil {
		h.selectionLast = map[string]time.Time{}
	}
	now := time.Now()
	last := h.selectionLast[key]
	wait := time.Second - now.Sub(last)
	if last.IsZero() || wait <= 0 {
		h.selectionLast[key] = now
		h.mu.Unlock()
		h.onSelection(sel)
		return
	}
	if h.selectionPending == nil {
		h.selectionPending = map[string]PreviewSelection{}
		h.selectionTimers = map[string]*time.Timer{}
	}
	h.selectionPending[key] = sel
	if h.selectionTimers[key] == nil {
		h.selectionTimers[key] = time.AfterFunc(wait, func() { h.flushSelection(key) })
	}
	h.mu.Unlock()
}

// flushSelection 交付窗口内最后一条选区；没有 pending（被更新的窗口/关闭清掉）则空跑。
func (h *PreviewHost) flushSelection(key string) {
	h.mu.Lock()
	if h.closed {
		delete(h.selectionTimers, key)
		h.mu.Unlock()
		return
	}
	sel, ok := h.selectionPending[key]
	delete(h.selectionPending, key)
	delete(h.selectionTimers, key)
	if ok {
		h.selectionLast[key] = time.Now()
	}
	h.mu.Unlock()
	if ok && h.onSelection != nil {
		h.onSelection(sel)
	}
}

// slugMatches 路径段是否就是本工作区的 slug（跨 wsKey → 403）。
func (h *PreviewHost) slugMatches(slug string) bool {
	return subtle.ConstantTimeCompare([]byte(slug), []byte(h.slug)) == 1
}

// setViewCookie 下发视图 Cookie。
//
// 属性都是必须的：
//   - Path 精确到 `/<wsKey>/<id>/<v>/`：同源的其他预览（别的产物/版本）收不到这条 Cookie；
//   - HttpOnly：页面脚本读不到令牌（令牌是能力，不该给页面自己的 JS）；
//   - SameSite=Strict：跨站发起的请求根本不带它（配合 Origin 校验构成两道闸）。
func (h *PreviewHost) setViewCookie(w http.ResponseWriter, id artifacts.ArtifactID, version int, r *http.Request, sid string) {
	if h.viewCookieValid(r, id, version) {
		return // 已有有效令牌：不刷新（刷新等于让 Cookie 名无限增长）
	}
	token, err := h.newView(id, version, sid)
	if err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     previewCookiePrefix + previewNonce(),
		Value:    token,
		Path:     fmt.Sprintf("/%s/%s/%d/", h.slug, url.PathEscape(string(id)), version),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	})
}

// previewNonce 8 个十六进制字符的随机串（Cookie 名 / 响应 nonce 共用）。
func previewNonce() string {
	b := make([]byte, previewCookieTokenSuffix/2)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败在这里无法优雅降级：宁可给一个不可预测性归零但形状合法的值，
		// 让请求继续（Cookie 名/响应 nonce 都不是凭据，真正的凭据是 HMAC 与视图令牌）。
		return strconv.FormatInt(time.Now().UnixNano(), 16)[:previewCookieTokenSuffix]
	}
	return hex.EncodeToString(b)
}

// readVersionRel 把「URL 里的相对路径」解析成「manifest 键」并读字节。
//
// 两级查找（顺序固定，先精确后入口目录相对）：
//  1. manifest 里就有这个键：这是"工作区相对"的深链写法（工具/Agent 直接用 manifest 键）；
//  2. `path.Dir(entry)` + rel：这是页面里的相对链接（`./app.js`、`assets/a.css`）。
//     注入的 `<base href="…/<sig>/">` 让页面相对链接落在 1) 之外，所以必须有 2)。
//
// 两条都挡住 `..`：`NormalizeRel` 在路由层已经拒绝过一遍，这里 path.Join 之前再校验，
// 保证拼出来的键仍在入口目录之下（§19.2）。
func (h *PreviewHost) readVersionRel(v artifacts.ArtifactVersion, rel string) (string, []byte, error) {
	key := v.Entry
	if rel != "" {
		dir := path.Dir(v.Entry)
		candidate := path.Join(dir, rel)
		switch {
		case hasFile(v, rel):
			key = rel
		case hasFile(v, candidate):
			key = candidate
		default:
			return "", nil, fmt.Errorf("%w: %q", artifacts.ErrFileNotFound, rel)
		}
	}
	if !hasFile(v, key) {
		return "", nil, fmt.Errorf("%w: %q", artifacts.ErrFileNotFound, key)
	}
	data, err := h.store.ReadVersionFile(v.ArtifactID, v.Version, key)
	if err != nil {
		return "", nil, err
	}
	return key, data, nil
}

// hasFile manifest 里是否存在该键（值必须非空才是有效 blob 引用）。
func hasFile(v artifacts.ArtifactVersion, key string) bool {
	h, ok := v.Files[key]
	return ok && h != ""
}

// previewIsHTML 是否需要注入（其余类型原样下发）。
func previewIsHTML(rel string) bool {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm", ".xhtml":
		return true
	}
	return false
}

// previewIsSVG 只认**入口**扩展名：子资源里的 .svg 仍按 image/svg+xml 原样发
// （它可能被 `<img>` 引用，包壳会让图片变成一整个 HTML 文档）。
func previewIsSVG(rel string) bool {
	return strings.EqualFold(path.Ext(rel), ".svg")
}

// previewContentType 按扩展名给 MIME；文本类**必须**带 charset=utf-8（§19.1 硬要求）。
//
// 不用 `mime.TypeByExtension`：它依赖系统的 mime.types，同一份代码在 macOS 与
// 精简容器里会得到不同结果（`text/javascript` vs `application/javascript`），
// 而未登记扩展名（`.mjs`、`.wasm`）在有的机器上直接返回空 → 浏览器当二进制下载。
func previewContentType(rel string) string {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm", ".xhtml":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".json", ".map":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml; charset=utf-8"
	case ".txt", ".log":
		return "text/plain; charset=utf-8"
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".xml":
		return "application/xml; charset=utf-8"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".avif":
		return "image/avif"
	case ".ico":
		return "image/x-icon"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".ttf":
		return "font/ttf"
	case ".otf":
		return "font/otf"
	case ".pdf":
		return "application/pdf"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mp3":
		return "audio/mpeg"
	case ".wasm":
		return "application/wasm"
	default:
		return "application/octet-stream"
	}
}
