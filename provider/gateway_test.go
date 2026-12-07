package provider

// gateway_test.go —— OpenCode 网关传输层的两个**实验开关**（2026-12）。
//
// 背景：用户报障「同一历史会话每轮都慢、新建会话正常」。网关按 x-opencode-session
// 做路由 + 前缀缓存亲和，所以「慢在预填（上下文体积）」与「慢在路由/排队（网关分流）」
// 必须靠两个事实分开：
//   1. 同一份请求体换 sid 后的首字节耗时 → HAI_OPENCODE_SESSION_SALT；
//   2. 网关回显的路由头与首字节时刻 → HAI_OPENCODE_TRACE。
// 两个开关都是纯观测（不改请求体、不改响应），默认关；本文件钉住「关时不行为变化」
// 与「开时只加后缀/只加日志」。

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

// stubRT 记录请求头并回一段正文（模拟流式响应的首个字节）。
type stubRT struct {
	mu     sync.Mutex
	last   http.Header
	body   string
	header http.Header
}

func (s *stubRT) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.last = req.Header.Clone()
	s.mu.Unlock()
	h := s.header
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{
		StatusCode:    200,
		Header:        h,
		Body:          io.NopCloser(strings.NewReader(s.body)),
		ContentLength: -1,
	}, nil
}

func (s *stubRT) sessionHeader() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last.Get(OpenCodeSessionHeader)
}

func gatewayReq(t *testing.T, sid string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, "https://opencode.ai/zen/go/v1/chat/completions", nil)
	if err != nil {
		t.Fatal(err)
	}
	return req.WithContext(WithOpenCodeSession(req.Context(), sid))
}

// TestOpenCodeGatewayNoSaltKeepsSessionID：未设 salt → 头发的是原样会话 id
// （缓存亲和的前提；这条不成立就等于每轮全量预填）。
func TestOpenCodeGatewayNoSaltKeepsSessionID(t *testing.T) {
	base := &stubRT{body: "data: {}\n\n"}
	tr := &openCodeGatewayTransport{base: base, fallbackSession: "fb"}
	if _, err := tr.RoundTrip(gatewayReq(t, "s-123-1")); err != nil {
		t.Fatal(err)
	}
	if got := base.sessionHeader(); got != "s-123-1" {
		t.Fatalf("%s = %q, want 原样会话 id", OpenCodeSessionHeader, got)
	}
	// 无 ctx 会话 id → 兜底 id（网关缺该头直接 400，不能空着）。
	if _, err := tr.RoundTrip(gatewayReq(t, "")); err != nil {
		t.Fatal(err)
	}
	if got := base.sessionHeader(); got != "fb" {
		t.Fatalf("兜底 %s = %q, want fb", OpenCodeSessionHeader, got)
	}
}

// TestOpenCodeGatewaySaltRotatesSessionID：设 salt → <sid>-<salt>（实验用的「换路由」）。
func TestOpenCodeGatewaySaltRotatesSessionID(t *testing.T) {
	base := &stubRT{body: "data: {}\n\n"}
	tr := &openCodeGatewayTransport{base: base, fallbackSession: "fb", salt: "probe1"}
	if _, err := tr.RoundTrip(gatewayReq(t, "s-123-1")); err != nil {
		t.Fatal(err)
	}
	if got := base.sessionHeader(); got != "s-123-1-probe1" {
		t.Fatalf("%s = %q, want s-123-1-probe1", OpenCodeSessionHeader, got)
	}
}

// TestOpenCodeGatewayTraceKeepsBodyAndAddsLog：探针开着也要原样透传正文，
// 并在首个字节后落一行 first_byte（否则「首字等待」没有传输层口径）。
func TestOpenCodeGatewayTraceKeepsBodyAndAddsLog(t *testing.T) {
	base := &stubRT{
		body: "data: {\"id\":\"gw-worker-7-abc\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n",
		header: http.Header{
			"X-OpenCode-Provider": []string{"zen-a"},
			"Server-Timing":       []string{"gateway;dur=10, upstream;dur=1447, total;dur=1498"},
			"Set-Cookie":          []string{"secret=1"},
		},
	}
	var log bytes.Buffer
	tr := &openCodeGatewayTransport{base: base, trace: &gatewayTracer{out: &log}}
	resp, err := tr.RoundTrip(gatewayReq(t, "s-123-1"))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != base.body {
		t.Fatalf("正文被改写: %q", body)
	}
	out := log.String()
	for _, want := range []string{
		"status=200", "sid=s-123-1", "first_byte_ms=",
		"X-OpenCode-Provider=zen-a",
		// 关键信号：网关自报的分段耗时（判断「慢在网关排队」还是「慢在上游」）。
		"Server-Timing=gateway;dur=10, upstream;dur=1447, total;dur=1498",
		// 关键信号：响应体 id（2026-11-11 后同会话跨 worker 负载均衡的证据）。
		"body_id=gw-worker-7-abc",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("探针输出缺 %q:\n%s", want, out)
		}
	}
	// 与路由无关的头不落盘（cookie 之类不该进日志）。
	if strings.Contains(out, "secret=1") {
		t.Fatalf("探针把无关响应头也写了:\n%s", out)
	}
}

// TestOpenCodeGatewayTraceDisabledIsSilent：未设探针 → 不改 body、不输出。
func TestOpenCodeGatewayTraceDisabledIsSilent(t *testing.T) {
	base := &stubRT{body: "data: {}\n\n"}
	tr := &openCodeGatewayTransport{base: base}
	resp, err := tr.RoundTrip(gatewayReq(t, "s-123-1"))
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(resp.Body); string(b) != base.body {
		t.Fatalf("正文被改写: %q", b)
	}
	if _, ok := resp.Body.(*firstByteBody); ok {
		t.Fatal("探针关闭时不应包装 body")
	}
}

// TestIsOpenCodeGateway：判据是端点域名（用户把同一网关配成自定义 provider 名也要覆盖）。
func TestIsOpenCodeGateway(t *testing.T) {
	if !IsOpenCodeGateway("https://opencode.ai/zen/go/v1") {
		t.Fatal("opencode.ai 应判为网关")
	}
	if IsOpenCodeGateway("https://api.deepseek.com/v1") {
		t.Fatal("非 opencode 端点不应判为网关")
	}
	_ = context.Background()
}
