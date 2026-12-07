package provider

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// OpenCode Go 网关协议要求（https://opencode.ai/docs/go/#where-can-i-use-it，2026-09 对齐）。
// 官网 "Your client should" 三条，其中两条是传输层可判定的硬要求：
//
//  1. 「Send a stable session ID in x-opencode-session for each conversation so we can
//     optimize routing and prompt caching」——缺失即 400
//     "Request is missing x-opencode-session and cannot be routed efficiently"（2026-09
//     用户实测；非流式 curl 同端点同形态复现）。
//  2. 「Identify itself with its own user agent, such as my-coding-agent/1.0, rather than a
//     generic SDK or HTTP-library name」——Go 默认 "Go-http-client/1.1"、
//     anthropic-sdk-go 的 "Anthropic/Go x.y.z" 都属于被明确点名的通用库名。
//
// 注入点选在传输层（RoundTripper）而非各协议请求构造处，原因：三协议
// （chat-completions / responses / anthropic）各自经不同 SDK 建请求，且
// chat-completions 有「SDK 通道 + minimal 自建请求通道」两条路径 —— 只有传输层能一次覆盖，
// 且天然带上 redirect/retry 后的重发请求。各 provider 构造期按 baseURL 判定是否包装
// （IsOpenCodeGateway），对其他厂商零影响。
const (
	// OpenCodeSessionHeader 会话稳定标识头。同一会话多轮必须恒同值：网关据此路由到
	// 同一副本并复用 prompt cache 前缀；每轮换值等于放弃缓存（请求仍成功）。
	OpenCodeSessionHeader = "x-opencode-session"

	// OpenCodeUserAgent 客户端自报身份（官网要求的 "my-coding-agent/1.0" 形态）。
	// 版本号仅供网关侧流量归因，不参与请求语义。
	OpenCodeUserAgent = "github.com/seven7628/hai-harness/0.1.0"

	// OpenCodeTraceEnv 路由/耗时探针（默认关；值 = 1 → stderr，其它非空值 = 追加到该文件）。
	//
	// 为什么需要它：网关按 x-opencode-session 做「路由 + 前缀缓存」亲和，用户报障
	// 「同一历史会话每轮都慢、新会话正常」时，唯一的判别手段是**同一份请求体**在
	// 「旧 sid」与「新 sid」下的首字节耗时对比，以及网关回显的路由头。探针只读
	// （不改请求体、不改头、不改响应），关掉后零成本。
	//
	// 输出一行/请求：sid、路径、HTTP 状态、首包耗时（响应头）、首字节耗时（流式正文
	// 第一个字节 —— 这才是「首字等待」的传输层口径）、以及路由相关的响应头。
	OpenCodeTraceEnv = "HAI_OPENCODE_TRACE"

	// OpenCodeSessionSaltEnv 给 x-opencode-session 追加后缀（默认空 = 不加）。
	//
	// 用途单一：验证「旧会话被钉在一条差路由上」。设成任意非空值后重启 APP，
	// 同一历史会话的 sid 变成 <sid>-<salt>，网关重新分流；若延迟立刻回到新会话
	// 水平而请求体一字未变，就能定性为路由亲和而不是上下文体积/预填。
	// 代价：网关侧的 prompt cache 亲和也一起失效（第一轮全量预填），所以它是
	// 实验开关，不是产品级修复 —— 修法见下面 saltSession 的注释。
	OpenCodeSessionSaltEnv = "HAI_OPENCODE_SESSION_SALT"
)

// IsOpenCodeGateway baseURL 是否指向 OpenCode Go 网关（域名含 opencode.ai）。
// 与 desktop/bridge isOpenCodeGateway（推理内容全量回传判定）同一口径：判据是
// 端点而非 provider 名 —— 用户把同一网关配成自定义名（如 opencode2）同样适用。
func IsOpenCodeGateway(baseURL string) bool {
	return strings.Contains(strings.ToLower(baseURL), "opencode.ai")
}

// openCodeSessionCtxKey context 传递会话 id（provider Stream 注入；transport 读它写头）。
// 子包（responses/anthropic）经 WithOpenCodeSession 写入。
type openCodeSessionCtxKey struct{}

// WithOpenCodeSession 把会话 id 放进 ctx（空 id 原样返回：交由 transport 的兜底 id 接管）。
// 供 provider 包内的 chat-completions 实现与 responses/anthropic 子包共用 ——
// 让「会话 id」沿 ctx 而非各 SDK 的请求结构体流动。
func WithOpenCodeSession(ctx context.Context, sid string) context.Context {
	if sid == "" {
		return ctx
	}
	return context.WithValue(ctx, openCodeSessionCtxKey{}, sid)
}

// OpenCodeSessionFromContext 读 ctx 里的会话 id（无则空串）。
func OpenCodeSessionFromContext(ctx context.Context) string {
	sid, _ := ctx.Value(openCodeSessionCtxKey{}).(string)
	return sid
}

// openCodeGatewayTransport 按 ctx 注入会话 id，并统一客户端 UA。
type openCodeGatewayTransport struct {
	base http.RoundTripper

	// fallbackSession 会话 id 缺省时的兜底（每个 provider 实例构造期生成一次）。
	// 网关对缺该头的请求直接 400 拒绝整轮对话，而 SessionID 并非所有调用路径都下发
	//（标题生成、压缩调用等旁路请求）。宁可送一个路由次优但稳定的 id，也不让请求失败。
	fallbackSession string

	// salt 追加到会话 id 的后缀（空 = 不加；OpenCodeSessionSaltEnv 驱动，实验开关）。
	salt string

	// trace 路由/耗时探针（nil = 关；见 OpenCodeTraceEnv）。
	trace *gatewayTracer
}

func (t *openCodeGatewayTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	sid := OpenCodeSessionFromContext(req.Context())
	if sid == "" {
		sid = t.fallbackSession
	}
	sid = t.saltSession(sid)
	if sid != "" {
		req.Header.Set(OpenCodeSessionHeader, sid)
	}
	// 无条件覆盖 UA：SDK 自带的通用名正是官网要求避免的形态，请求链路上没有需要
	// 保留的合法既有值（调用方显式设置的 UA 亦让位于网关准入要求）。
	req.Header.Set("User-Agent", OpenCodeUserAgent)
	if t.trace == nil {
		return t.base.RoundTrip(req)
	}
	return t.trace.roundTrip(t.base, req, sid)
}

// saltSession 给会话 id 追加实验后缀。
//
// **不要把它当成「路由修不好就换 sid」的产品级解法**：sid 同时是网关侧的
// prompt cache 亲和的 key（见 OpenCodeSessionHeader 注释），每轮换值 = 每轮全量预填，
// 用一个确定性的慢换一个不确定的快。真正的修法在于先量出「慢在预填还是在排队/路由」：
// 上下文体积导致的慢该由 compress_threshold 治理，路由/排队导致的慢是网关侧的问题
// （换回单个会话的 sid 也只能缓解，且要接受丢掉缓存亲和）。
func (t *openCodeGatewayTransport) saltSession(sid string) string {
	if t.salt == "" || sid == "" {
		return sid
	}
	return sid + "-" + t.salt
}

// gatewayTracer 探针输出（单次请求一行；文件/通道用互斥保护，多路并发不交错）。
type gatewayTracer struct {
	mu  sync.Mutex
	out io.Writer
}

// newGatewayTracer 按 OpenCodeTraceEnv 的取值构造探针（空/未知 → nil）。
// 值 "1"/"true"/"stderr" → stderr；其它值视为追加写入的文件路径。
func newGatewayTracer() *gatewayTracer {
	v := strings.TrimSpace(os.Getenv(OpenCodeTraceEnv))
	switch strings.ToLower(v) {
	case "":
		return nil
	case "1", "true", "stderr":
		return &gatewayTracer{out: os.Stderr}
	}
	f, err := os.OpenFile(v, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[opencode-trace] 无法打开 %s: %v（改为 stderr）\n", v, err)
		return &gatewayTracer{out: os.Stderr}
	}
	return &gatewayTracer{out: f}
}

func (g *gatewayTracer) printf(format string, args ...any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fmt.Fprintf(g.out, format, args...)
}

// routeHeaders 与网关路由/分流相关的响应头（别的头不落，避免把 cookie 之类写进日志）。
//
// server-timing 是**最关键的一个**（2026-12 调研）：OpenCode 网关的总耗时几乎全部落在
// `server-timing: gateway;dur=10, upstream;dur=1447, total;dur=1498` 的 `upstream;dur`，
// 网关自身 `gateway;dur` 正常 <50ms。也就是说「慢」在传输层就能定性成
// 「网关排队」还是「上游模型」，不必靠猜。
func routeHeaders(h http.Header) string {
	var b strings.Builder
	for k, vs := range h {
		lk := strings.ToLower(k)
		switch {
		case lk == "server-timing", strings.Contains(lk, "opencode"),
			strings.Contains(lk, "provider"), strings.Contains(lk, "upstream"),
			strings.Contains(lk, "region"), strings.Contains(lk, "cache"),
			strings.HasPrefix(lk, "x-ratelimit"), lk == "server", lk == "x-request-id",
			lk == "cf-ray", lk == "x-served-by", lk == "x-model":
		default:
			continue
		}
		b.WriteString(" " + k + "=" + strings.Join(vs, ","))
	}
	if b.Len() == 0 {
		return " -"
	}
	return b.String()
}

func (g *gatewayTracer) roundTrip(base http.RoundTripper, req *http.Request, sid string) (*http.Response, error) {
	start := time.Now()
	resp, err := base.RoundTrip(req)
	headerMs := time.Since(start).Milliseconds()
	if err != nil {
		g.printf("[opencode-trace] %s sid=%s err=%v header_ms=%d\n",
			req.URL.Path, sid, err, headerMs)
		return nil, err
	}
	g.printf("[opencode-trace] %s sid=%s status=%d header_ms=%d stream=%v%s\n",
		req.URL.Path, sid, resp.StatusCode, headerMs,
		resp.ContentLength < 0, routeHeaders(resp.Header))
	if resp.Body != nil {
		resp.Body = &firstByteBody{ReadCloser: resp.Body, start: start, g: g,
			path: req.URL.Path, sid: sid, status: resp.StatusCode}
	}
	return resp, nil
}

// sseBodyIDRe 从流式首帧里取响应体的 `id`（`gw-<worker>-…` / `chatcmpl-…` / 十六进制）。
//
// 用途只有观测：2026-11-11 起网关把同一会话的请求**跨 worker 负载均衡**，所以
// `gw-<worker>-` 各请求不同 = 同会话并没有被钉在一个 worker 上（前缀缓存亲和变弱），
// 全部相同 = 仍是亲和路由。老版本（2026-11-07）这个 id 直接区分快慢分片。
var sseBodyIDRe = regexp.MustCompile(`"id"\s*:\s*"([^"\\]{1,64})"`)

// firstByteBody 记录流式正文第一个字节的时刻 —— 传输层能看到的「首字等待」
// （服务端排队 + 预填都在这一段时间里；二者的区分靠 usage 的 cacheRead），
// 并顺带从首帧取一次响应体 id（见 sseBodyIDRe）。
type firstByteBody struct {
	io.ReadCloser
	start  time.Time
	g      *gatewayTracer
	path   string
	sid    string
	status int
	once   sync.Once

	// peek 累积首帧前缀用于取 id（只留首 4KB，找得到就停；不参与业务）。
	peek   []byte
	idDone bool
}

func (b *firstByteBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.once.Do(func() {
			b.g.printf("[opencode-trace] %s sid=%s status=%d first_byte_ms=%d\n",
				b.path, b.sid, b.status, time.Since(b.start).Milliseconds())
		})
		b.peekID(p[:n])
	}
	return n, err
}

func (b *firstByteBody) peekID(chunk []byte) {
	if b.idDone {
		return
	}
	if len(b.peek) < 4096 {
		room := 4096 - len(b.peek)
		if len(chunk) < room {
			room = len(chunk)
		}
		b.peek = append(b.peek, chunk[:room]...)
	}
	if m := sseBodyIDRe.FindSubmatch(b.peek); m != nil {
		b.idDone = true
		b.g.printf("[opencode-trace] %s sid=%s body_id=%s\n", b.path, b.sid, m[1])
		return
	}
	if len(b.peek) >= 4096 {
		b.idDone = true // 首 4KB 里没有 id：不猜，也不再累积
		b.peek = nil
	}
}

// OpenCodeGatewayClient 用协议头注入 transport 包装 client（仅网关端点调用；
// 非网关端点由调用方提前判定，对其他厂商零影响）。
// 保留入参 client 的 Timeout（默认 client 为 0 = 不限，与流式请求语义一致 ——
// 请求级时限由上层 ctx 与 HTTP ResponseHeaderTimeout 控制）。
func OpenCodeGatewayClient(client *http.Client) *http.Client {
	base := http.DefaultTransport
	var timeout time.Duration
	if client != nil {
		timeout = client.Timeout
		if client.Transport != nil {
			base = client.Transport
		}
	}
	return &http.Client{
		Transport: &openCodeGatewayTransport{
			base:            base,
			fallbackSession: NewOpenCodeSessionID(),
			salt:            strings.TrimSpace(os.Getenv(OpenCodeSessionSaltEnv)),
			trace:           newGatewayTracer(),
		},
		Timeout: timeout,
	}
}

// NewOpenCodeSessionID 生成会话 id（随机；跨进程不重复即可满足网关「stable per
// conversation」要求）。bridge 的真实会话 id 由上层经 StreamRequest.SessionID 下发，
// 本函数只服务缺省兜底。
func NewOpenCodeSessionID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "go-code-session-unknown" // 熵源异常：仍给出稳定非空值（网关只要求非空）
	}
	return "go-code-" + hex.EncodeToString(b)
}
