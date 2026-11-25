package main

// preview_host_test.go —— 预览宿主的契约测试（P2 / §10.1–§10.5、§19.1、§22 R7/R17）。
//
// 全部走**真实 listener + 真实 http.Client**（不用 httptest.NewRecorder）：
// 被验的正是 Host/Origin/Cookie/SSE 这些"只有在真 HTTP 栈里才存在"的东西，
// 用 recorder 断言等于自己给自己发绿灯。
//
// 每个用例都对应 §22 的一行风险：
//   R7  预览服务暴露 → 错 Host 403 / 错签名 403 / 跨视图 403；
//   R17 10 分钟签名 vs 长寿命标签 → 签名过期后子请求靠 view_token 仍然 200。

import (
	"bufio"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/artifacts"
)

const previewTestHTML = `<!DOCTYPE html>
<html>
<head><title>landing</title><link rel="stylesheet" href="app.css"></head>
<body>
  <h1 id="hero">hello</h1>
  <script src="app.js"></script>
</body>
</html>
`

// previewFixture 造一个真工作区 + 真版本库，发布一版，返回 (host, id, 版本库, wsKey)。
//
// 收尾顺序很重要：先关宿主再关版本库（反了的话宿主的 goroutine 会在已关的库上读，
// 刷出与用例无关的 stderr）。
func previewFixture(t *testing.T, opts ...PreviewOption) (*PreviewHost, artifacts.ArtifactID, *artifacts.Store, string) {
	t.Helper()
	ws := t.TempDir()
	root := artifactTestRoot(t)
	writeArtifactFile(t, root, "landing/index.html", previewTestHTML)
	writeArtifactFile(t, root, "landing/app.js", "console.log(1)")
	writeArtifactFile(t, root, "landing/app.css", "h1{color:red}")

	st, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("打开版本库: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	files := map[string][]byte{
		"landing/index.html": []byte(previewTestHTML),
		"landing/app.js":     []byte("console.log(1)"),
		"landing/app.css":    []byte("h1{color:red}"),
	}
	a, _, err := st.Publish(artifacts.PublishRequest{
		WSKey: ws, Entry: "landing/index.html", Files: files,
	})
	if err != nil {
		t.Fatalf("发布: %v", err)
	}
	h, err := NewPreviewHost(st, ws, opts...)
	if err != nil {
		t.Fatalf("起预览宿主: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h, a.ID, st, ws
}

// previewGet 发一个 GET（有 client 就带 Cookie jar）。
func previewGet(t *testing.T, c *http.Client, rawURL string, mut func(*http.Request)) (*http.Response, string) {
	t.Helper()
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	if mut != nil {
		mut(req)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("读响应: %v", err)
	}
	return resp, string(b)
}

func TestPreviewHostServesInjectedHTML(t *testing.T) {
	root := artifactTestRoot(t)
	h, id, _, ws := previewFixture(t)
	u, token, exp, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	if token == "" {
		t.Fatal("URL 没返回 viewToken")
	}
	if d := time.Until(exp); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("TTL = %v, want ~10 分钟", d)
	}
	if !strings.Contains(u, "/"+string(id)+"/1/") || !strings.Contains(u, "?e=") {
		t.Fatalf("URL 形态不对: %s", u)
	}

	resp, body := previewGet(t, nil, u, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("状态 %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
		t.Fatalf("Content-Type = %q（必须带 charset）", got)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("缺 nosniff: %q", got)
	}
	if got := resp.Header.Get("X-Artifact-Injected"); got != "full" {
		t.Fatalf("X-Artifact-Injected = %q", got)
	}
	// 注入的三样东西必须都在：base、Inspector、data-src。
	for _, want := range []string{`<base href="/ws_`, `/__inspector.js?nonce=`, `data-artifact="` + string(id) + `"`, `data-src="landing/index.html:5:3"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("响应缺 %s\n%s", want, body)
		}
	}
	// 文档请求要下发视图 Cookie（名带 hai_art_ 前缀，Path 精确到版本）。
	var found bool
	for _, c := range resp.Cookies() {
		if strings.HasPrefix(c.Name, "hai_art_") && c.Path == "/ws_"+hashSlugTail(t, ws)+"/"+string(id)+"/1/" {
			found = c.HttpOnly && c.SameSite == http.SameSiteStrictMode
		}
	}
	if !found {
		t.Fatalf("没有下发视图 Cookie（HttpOnly + SameSite=Strict）: %v", resp.Cookies())
	}

	// 磁盘源文件永不改动（§20.2：注入只发生在响应里）。
	raw, err := os.ReadFile(filepath.Join(root, "landing", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "data-src") || strings.Contains(string(raw), "__inspector.js") {
		t.Fatalf("磁盘文件被注入了:\n%s", raw)
	}
}

// hashSlugTail 取 slug 里 id 之前那段（`ws_` + 12 hex），用于断言 Cookie Path。
func hashSlugTail(t *testing.T, wsKey string) string {
	t.Helper()
	slug := previewWSKeySlug(wsKey)
	return strings.TrimPrefix(slug, "ws_")
}

func TestPreviewHostSubresourceViaViewCookie(t *testing.T) {
	h, id, _, _ := previewFixture(t)
	u, token, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Timeout: 5 * time.Second, Jar: jar}
	if resp, body := previewGet(t, c, u, nil); resp.StatusCode != 200 {
		t.Fatalf("文档请求 %d: %s", resp.StatusCode, body)
	}

	// 子资源：签名故意写坏，只靠 Cookie 也必须能读到（R17：页面活过 10 分钟后仍可用）。
	base := strings.SplitN(u, "/1/", 2)[0] + "/1/"
	badSig := base + strings.Repeat("0", previewSigLen) + "/app.js?e=1"
	resp, body := previewGet(t, c, badSig, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("带视图 Cookie 的子资源请求应该 200，实际 %d: %s", resp.StatusCode, body)
	}
	if body != "console.log(1)" {
		t.Fatalf("子资源内容 = %q", body)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/javascript; charset=utf-8" {
		t.Fatalf("js Content-Type = %q", got)
	}
	// 没有 Cookie 的同类请求必须 403（两道闸都关着）。
	if resp, _ := previewGet(t, nil, badSig, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("无凭据的子资源请求应该 403，实际 %d", resp.StatusCode)
	}
	// 签名有效的子资源：不带任何 Cookie 也应 200（首跳/深链）。
	sigURL := base + url.PathEscape(mustSig(t, h, id, 1, "app.css")) + "/app.css?e=" + previewItoa(time.Now().Add(time.Minute).Unix())
	if resp, body := previewGet(t, nil, sigURL, nil); resp.StatusCode != 200 {
		t.Fatalf("有效签名的子资源应该 200，实际 %d: %s", resp.StatusCode, body)
	}
	_ = token
}

// mustSig 由宿主自己算签名（测试要构造"合法但不是由 URL() 产出"的地址）。
func mustSig(t *testing.T, h *PreviewHost, id artifacts.ArtifactID, version int, rel string) string {
	t.Helper()
	return h.sign(id, version, rel, time.Now().Add(time.Minute).Unix())
}

// previewItoa 十进制字符串（包内已有 previewItoa(int)，这里要 int64 的端口/时间戳）。
func previewItoa(v int64) string { return strconv.FormatInt(v, 10) }

func TestPreviewHostRejectsBadCredentials(t *testing.T) {
	h, id, _, _ := previewFixture(t)
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	base := strings.SplitN(u, "/1/", 2)[0] + "/1/"
	exp := strings.SplitN(u, "?e=", 2)[1]

	// ① 错签名
	if resp, _ := previewGet(t, nil, base+strings.Repeat("A", previewSigLen)+"/?e="+exp, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("错签名应该 403，实际 %d", resp.StatusCode)
	}
	// ② 改过期时间（签名覆盖 exp，所以改 e 等于改签名）
	later := previewItoa(time.Now().Add(24 * time.Hour).Unix())
	sig := mustSig(t, h, id, 1, "")
	if resp, _ := previewGet(t, nil, base+sig+"/?e="+later, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("篡改 e 应该 403，实际 %d", resp.StatusCode)
	}
	// ③ 跨 wsKey（改 slug 段，签名不变）→ 403
	other := strings.Replace(base, "ws_"+hashSlugTail(t, mustWS(t, h)), "ws_deadbeef0000", 1)
	if resp, _ := previewGet(t, nil, other+sig+"/?e="+exp, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨 wsKey 应该 403，实际 %d", resp.StatusCode)
	}
	// ④ 跨版本（v1 的签名挪到 v2）→ 403
	cross := strings.SplitN(base, "/1/", 2)[0] + "/2/"
	if resp, _ := previewGet(t, nil, cross+sig+"/?e="+exp, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨版本应该 403，实际 %d", resp.StatusCode)
	}
	// ⑤ 错 Host（DNS rebinding）
	if resp, _ := previewGet(t, nil, u, func(r *http.Request) { r.Host = "evil.example:" + previewPort(t, h) }); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("错 Host 应该 403，实际 %d", resp.StatusCode)
	}
	// ⑥ 跨站 Origin（CSRF 面）
	for _, origin := range []string{"http://evil.example", "https://127.0.0.1:" + previewPort(t, h), "null"} {
		if resp, _ := previewGet(t, nil, u, func(r *http.Request) { r.Header.Set("Origin", origin) }); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("Origin=%s 应该 403，实际 %d", origin, resp.StatusCode)
		}
	}
	// ⑦ 同源 Origin 放行（页面自己的 fetch）
	if resp, _ := previewGet(t, nil, u, func(r *http.Request) {
		r.Header.Set("Origin", "http://127.0.0.1:"+previewPort(t, h))
	}); resp.StatusCode != 200 {
		t.Fatalf("同源 Origin 应该 200，实际 %d", resp.StatusCode)
	}
}

// mustWS 从宿主里拿真实 wsKey（测试断言用）。
func mustWS(t *testing.T, h *PreviewHost) string {
	t.Helper()
	if h.wsKey == "" {
		t.Fatal("宿主没有 wsKey")
	}
	return h.wsKey
}

// previewPort 取宿主端口（测试构造 Host/Origin 用；包内已有 portOf(string)）。
func previewPort(t *testing.T, h *PreviewHost) string {
	t.Helper()
	return previewItoa(int64(h.port))
}

func TestPreviewHostExpiredURLIs410(t *testing.T) {
	// 负 TTL：直接得到"已过期但签名合法"的 URL。
	h, id, _, _ := previewFixture(t, WithPreviewTTL(-time.Minute))
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	resp, body := previewGet(t, nil, u, nil)
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("过期签名应该 410，实际 %d: %s", resp.StatusCode, body)
	}
}

func TestPreviewHostTooLargeIs413(t *testing.T) {
	h, id, _, _ := previewFixture(t, WithPreviewMaxFileBytes(8))
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	if resp, _ := previewGet(t, nil, u, nil); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应该 413，实际 %d", resp.StatusCode)
	}
}

func TestPreviewHostNoHeadStillInjects(t *testing.T) {
	// 无 <head> 的产物：补最小 head（预览的最常见失败是"注入片段没进去"）。
	ws := t.TempDir()
	root := artifactTestRoot(t)
	writeArtifactFile(t, root, "bare/index.html", "<div>x</div>")
	st, err := artifacts.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a, _, err := st.Publish(artifacts.PublishRequest{
		WSKey: ws, Entry: "bare/index.html",
		Files: map[string][]byte{"bare/index.html": []byte("<div>x</div>")},
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewPreviewHost(st, ws)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	u, _, _, err := h.URL(a.ID, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	_, body := previewGet(t, nil, u, nil)
	if !strings.Contains(body, "<head><base href=") || !strings.Contains(body, "__inspector.js") {
		t.Fatalf("无 head 文档没有补注入:\n%s", body)
	}
}

// 全局库：同一个产物可以在**另一个工作区**的宿主里打开（§3 表 preview 行）。
//
// wsKey 仍是宿主身份（签名/Cookie 的域），但不是产物归属校验：两个宿主共用同一份
// 全局版本库时，B 宿主打开 A 发布的产物必须成功，并且真的把字节发出去。
func TestPreviewHostCrossWorkspaceAllowed(t *testing.T) {
	hA, idA, st, wsA := previewFixture(t)
	uA, _, _, err := hA.URL(idA, 0, "")
	if err != nil {
		t.Fatalf("本工作区 URL 应该成功: %v", err)
	}
	if resp, _ := previewGet(t, nil, uA, nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("本工作区预览状态 %d", resp.StatusCode)
	}
	// 同一份版本库、另一个 wsKey 的宿主：URL 与内容都必须可用。
	hB, err := NewPreviewHost(st, wsA+"-other")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hB.Close() })
	uB, _, _, err := hB.URL(idA, 0, "")
	if err != nil {
		t.Fatalf("跨工作区 URL 应成功（wsKey 不是归属键）: %v", err)
	}
	if resp, body := previewGet(t, nil, uB, nil); resp.StatusCode != http.StatusOK || !strings.Contains(body, "hello") {
		t.Fatalf("跨工作区预览状态 %d: %.200s", resp.StatusCode, body)
	}
	// 404：根本不存在的产物
	if _, _, _, err := hA.URL("art_doesnotexist", 0, ""); err == nil {
		t.Fatal("不存在的产物应该报错")
	}
}

func TestPreviewHostSSEReload(t *testing.T) {
	h, id, _, _ := previewFixture(t)
	_, token, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	events := "http://127.0.0.1:" + previewPort(t, h) + previewEventsPath + "?token=" + url.QueryEscape(token)
	req, _ := http.NewRequest(http.MethodGet, events, nil)
	resp, err := (&http.Client{Timeout: 0}).Do(req)
	if err != nil {
		t.Fatalf("连 SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("SSE 状态 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("SSE Content-Type = %q", got)
	}

	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()

	// 首帧是 beat（前端据此判断"链路活着"）。
	select {
	case ln := <-lines:
		if !strings.Contains(ln, "beat") {
			t.Fatalf("首帧应是 beat，实际 %q", ln)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("3s 内没收到首帧")
	}

	h.Reload(id)
	// SSE 帧是 "event: …\ndata: …\n\n"；按**空行**切帧再断言，
	// 否则会拿半帧（"event: reload"）去比 artifactId。
	deadline := time.After(3 * time.Second)
	frame := ""
	for {
		select {
		case ln, ok := <-lines:
			if !ok {
				t.Fatal("SSE 流被关闭了")
			}
			if ln == "" {
				if strings.HasPrefix(frame, "event: reload") {
					if !strings.Contains(frame, string(id)) {
						t.Fatalf("reload 帧缺 artifactId: %q", frame)
					}
					return
				}
				frame = ""
				continue
			}
			frame += ln + "\n"
		case <-deadline:
			t.Fatal("3s 内没收到 reload")
		}
	}
}

func TestPreviewHostSSERejectsBadToken(t *testing.T) {
	h, _, _, _ := previewFixture(t)
	events := "http://127.0.0.1:" + previewPort(t, h) + previewEventsPath + "?token=nope"
	if resp, _ := previewGet(t, nil, events, nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("错 token 应该 403，实际 %d", resp.StatusCode)
	}
}

func TestPreviewHostCloseIsIdempotent(t *testing.T) {
	h, id, _, _ := previewFixture(t)
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("重复 Close 不该报错: %v", err)
	}
	if _, err := http.Get(u); err == nil {
		t.Fatal("关闭后不该还能连上")
	}
	// 关闭之后 Reload/URL 必须安全（不 panic、返回错误）。
	h.Reload(id)
	if _, _, _, err := h.URL(id, 0, ""); err == nil {
		t.Fatal("关闭后 URL 应该报错")
	}
}

// TestPreviewHostSelectionSink 选区上报（S1）：页面 → 宿主 的唯一写通道。
//
// 断言四件事（每一条都对应一种"看起来能用、其实坏了"）：
//  1. 走**升级后的文档 URL**（界面就是这么写的）能上报成功，且 sink 收到原文与 (id, version)；
//  2. 没有凭据的 POST 被 403 —— 上报不是"任何本机进程都能写"；
//  3. Content-Type 不对 / type 不在闭集 → 4xx，且 sink 不收到；
//  4. 1 秒内同视图的连续上报只交付**最后一条**（尾沿合并）—— 选区是状态，丢最后一条
//     会让 chip 停在旧元素（↑/↓ 层级导航就踩这个）。
func TestPreviewHostSelectionSink(t *testing.T) {
	got := make(chan PreviewSelection, 8)
	h, id, _, ws := previewFixture(t, WithPreviewSelectionSink(func(sel PreviewSelection) { got <- sel }))
	_ = ws

	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	// 文档 URL 的 path 就是上报地址（复用已验签路径），查询串要保留（签名在里面）。
	pathURL := strings.SplitN(u, "?", 2)[0]
	query := ""
	if i := strings.Index(u, "?"); i >= 0 {
		query = u[i:]
	}

	post := func(body string, ct string, withHeader bool) int {
		req, err := http.NewRequest(http.MethodPost, pathURL+query, strings.NewReader(body))
		if err != nil {
			t.Fatalf("构造请求: %v", err)
		}
		req.Header.Set("Content-Type", ct)
		if withHeader {
			req.Header.Set(previewSelectionHeader, "1")
		}
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	const okBody = `{"v":1,"type":"selection_changed","seq":1,"payload":{"artifactId":"%s","version":1,"kind":"element","refs":[{"kind":"element","selector":"#hero"}]}}`
	body := strings.Replace(okBody, "%s", string(id), 1)

	// 2) 不带门槛头 → 405（只读服务不为普通 POST 开门）
	if code := post(body, "application/json", false); code != http.StatusMethodNotAllowed {
		t.Fatalf("无门槛头 POST = %d, want 405", code)
	}
	// 3) Content-Type 不对 → 415
	if code := post(body, "text/plain", true); code != http.StatusUnsupportedMediaType {
		t.Fatalf("text/plain = %d, want 415", code)
	}
	// 3b) type 不在闭集 → 400
	if code := post(`{"type":"delete_everything"}`, "application/json", true); code != http.StatusBadRequest {
		t.Fatalf("未知 type = %d, want 400", code)
	}
	// 1) 正常上报 → 204 + sink 收到
	if code := post(body, "application/json", true); code != http.StatusNoContent {
		t.Fatalf("合法上报 = %d, want 204", code)
	}
	select {
	case sel := <-got:
		if sel.ArtifactID != id || sel.Version != 1 {
			t.Fatalf("sink 收到的身份不对: %+v", sel)
		}
		if !strings.Contains(string(sel.Raw), `"#hero"`) {
			t.Fatalf("sink 必须拿到原文（不能被二次序列化丢字段）: %s", sel.Raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sink 没有收到选消息")
	}
	// 4) 同一视图 1 秒内连续两条 → 窗口内只留最后一条，窗口结束补发。
	//    直接丢最后一条会让 chip 停在旧元素；这里用不同的 selector 证明补发的是**后一条**。
	body2 := strings.Replace(body, `"#hero"`, `"#hero2"`, 1)
	body3 := strings.Replace(body, `"#hero"`, `"#hero3"`, 1)
	if code := post(body2, "application/json", true); code != http.StatusNoContent {
		t.Fatalf("节流分支应回 204（对页面来说是正常），got %d", code)
	}
	if code := post(body3, "application/json", true); code != http.StatusNoContent {
		t.Fatalf("节流分支应回 204（对页面来说是正常），got %d", code)
	}
	select {
	case sel := <-got:
		if !strings.Contains(string(sel.Raw), `"#hero3"`) {
			t.Fatalf("尾沿补发必须是最新一条（#hero3），实际 %s", sel.Raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("尾沿补发超时：1 秒窗口结束后没有交付最后一条选区")
	}
	select {
	case sel := <-got:
		t.Fatalf("窗口内只应补发最后一条，却又收到 %s", sel.Raw)
	case <-time.After(120 * time.Millisecond):
	}
}

// TestPreviewHostSelectionRequiresCredentials 无凭据的上报必须 403（不能变成"本机可写端点"）。
func TestPreviewHostSelectionRequiresCredentials(t *testing.T) {
	got := make(chan PreviewSelection, 1)
	h, id, _, _ := previewFixture(t, WithPreviewSelectionSink(func(sel PreviewSelection) { got <- sel }))
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	pathURL := strings.SplitN(u, "?", 2)[0]

	// 不带签名、不带 Cookie
	req, err := http.NewRequest(http.MethodPost, pathURL, strings.NewReader(`{"type":"selection_changed","payload":{}}`))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(previewSelectionHeader, "1")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("无凭据上报 = %d, want 403", resp.StatusCode)
	}
	select {
	case sel := <-got:
		t.Fatalf("无凭据不该进 sink: %+v", sel)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestPreviewHostRuntimeErrorSink 运行时报错上报（§15 自检采集端）。
//
// 只测"收得到、认得对、别的 type 仍被拒"：报错语义（去重/上限/展示）在 bridge 的
// selfCheck 里，见 artifact_selfcheck_test.go。
func TestPreviewHostRuntimeErrorSink(t *testing.T) {
	got := make(chan PreviewRuntimeError, 2)
	h, id, _, _ := previewFixture(t, WithPreviewRuntimeErrorSink(func(ev PreviewRuntimeError) { got <- ev }))
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	pathURL := strings.SplitN(u, "?", 2)[0]
	query := u[strings.Index(u, "?"):]

	post := func(body string) int {
		req, err := http.NewRequest(http.MethodPost, pathURL+query, strings.NewReader(body))
		if err != nil {
			t.Fatalf("构造请求: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(previewSelectionHeader, "1")
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		defer resp.Body.Close()
		io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}

	// 选区 sink 没接：runtime_error 走报错 sink，不该把 204 变成错误。
	if code := post(`{"type":"runtime_error","payload":{"kind":"error","message":"ReferenceError: x is not defined"}}`); code != http.StatusNoContent {
		t.Fatalf("runtime_error = %d, want 204", code)
	}
	select {
	case ev := <-got:
		if ev.ArtifactID != id || ev.Version != 1 {
			t.Fatalf("sink 收到的身份不对: %+v", ev)
		}
		if !strings.Contains(string(ev.Raw), "ReferenceError") {
			t.Fatalf("原文必须透传: %s", ev.Raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sink 没有收到运行时报错")
	}
	// 闭集之外仍然拒。
	if code := post(`{"type":"console_log"}`); code != http.StatusBadRequest {
		t.Fatalf("未知 type = %d, want 400", code)
	}
}

// TestPreviewHostNonHTMLEntrySetsViewCookie 非 HTML 入口（.svg/.css/.json）同样要让首跳
// 带上视图 Cookie（验收报告 §6.3-7）。
//
// 原行为：setViewCookie 只在 previewIsHTML 分支里发 → 入口是 chart.svg 时首跳没有任何
// 令牌，页面引用的子资源只能靠路径签名，而签名是按 (rel, exp) 逐文件算的，页面里的
// `url()` / `<image href>` / `fetch("./data.json")` 拼出来的地址天然带不上 → 整页 403，
// 看起来像「预览坏了」。
//
// 两次真实请求（同一个 http.Client + cookiejar）：首跳拿 Cookie，子资源**故意用坏签名**
// 只靠 Cookie 必须 200 —— 这才证明 Cookie 真的被浏览器收下并按 Path 生效。
func TestPreviewHostNonHTMLEntrySetsViewCookie(t *testing.T) {
	const svgEntry = `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg"><image href="logo.svg"/></svg>`
	const svgLogo = `<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`
	ws := t.TempDir()
	root := artifactTestRoot(t)
	writeArtifactFile(t, root, "plot/chart.svg", svgEntry)
	writeArtifactFile(t, root, "plot/logo.svg", svgLogo)
	writeArtifactFile(t, root, "plot/theme.css", "svg{}")

	st, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("打开版本库: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	a, _, err := st.Publish(artifacts.PublishRequest{
		WSKey: ws, Entry: "plot/theme.css",
		Files: map[string][]byte{
			"plot/chart.svg": []byte(svgEntry),
			"plot/logo.svg":  []byte(svgLogo),
			"plot/theme.css": []byte("svg{}"),
		},
	})
	if err != nil {
		t.Fatalf("发布: %v", err)
	}
	h, err := NewPreviewHost(st, ws)
	if err != nil {
		t.Fatalf("起预览宿主: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	u, _, _, err := h.URL(a.ID, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Timeout: 5 * time.Second, Jar: jar}

	// ① 首跳：非 HTML（这里用 .css，SVG 入口已改走 HTML 壳，见 preview_host_svg_test.go）
	// 原样下发，但**必须**下发视图 Cookie。
	resp, body := previewGet(t, c, u, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("首跳 %d: %s", resp.StatusCode, body)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/css; charset=utf-8" {
		t.Fatalf("css Content-Type = %q", got)
	}
	if body != "svg{}" {
		t.Fatalf("非 HTML 必须原样下发（不注入）：%q", body)
	}
	wantPath := "/ws_" + hashSlugTail(t, ws) + "/" + string(a.ID) + "/1/"
	var gotPath string
	for _, ck := range resp.Cookies() {
		if !strings.HasPrefix(ck.Name, "hai_art_") {
			continue
		}
		gotPath = ck.Path
		if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode {
			t.Fatalf("视图 Cookie 属性不对（HttpOnly=%v SameSite=%v）", ck.HttpOnly, ck.SameSite)
		}
	}
	if gotPath == "" {
		t.Fatalf("非 HTML 入口没有下发视图 Cookie（子资源只能靠签名 → 页面内引用全 403）：%v", resp.Cookies())
	}
	if gotPath != wantPath {
		t.Fatalf("Cookie Path = %q，want %q（必须精确到版本）", gotPath, wantPath)
	}

	// ② 子资源：签名故意写坏 + 过期时间无意义，只靠 jar 里的 Cookie。
	base := strings.SplitN(u, "/1/", 2)[0] + "/1/"
	bad := func(rel string) string {
		return base + strings.Repeat("0", previewSigLen) + "/" + rel + "?e=1"
	}
	for _, tc := range []struct{ rel, want, ctype string }{
		{"logo.svg", svgLogo, "image/svg+xml; charset=utf-8"},
		{"theme.css", "svg{}", "text/css; charset=utf-8"},
	} {
		resp, body := previewGet(t, c, bad(tc.rel), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s 带视图 Cookie 应 200，实际 %d: %s", tc.rel, resp.StatusCode, body)
		}
		if body != tc.want {
			t.Fatalf("%s 内容 = %q", tc.rel, body)
		}
		if got := resp.Header.Get("Content-Type"); got != tc.ctype {
			t.Fatalf("%s Content-Type = %q", tc.rel, got)
		}
		// 幂等：已有有效令牌就不再刷新，否则每次子资源请求都多一条 Cookie。
		for _, ck := range resp.Cookies() {
			if strings.HasPrefix(ck.Name, "hai_art_") {
				t.Fatalf("%s 的响应不该再下发视图 Cookie：%v", tc.rel, resp.Cookies())
			}
		}
	}
	// jar 里对这个版本仍然只有一条令牌（Cookie 数量不随子资源请求增长）。
	baseURL, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(jar.Cookies(baseURL)); n != 1 {
		t.Fatalf("该版本应只有 1 条视图 Cookie，实际 %d: %v", n, jar.Cookies(baseURL))
	}

	// ③ 反向对照：不带 Cookie 的同一请求必须 403（Cookie 就是这里的唯一凭据）。
	if resp, _ := previewGet(t, nil, bad("logo.svg"), nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("无凭据的子资源请求应该 403，实际 %d", resp.StatusCode)
	}
	// ④ 同源 Origin（页面自己 fetch/内联引用）也要走通。
	if resp, _ := previewGet(t, c, bad("logo.svg"), func(r *http.Request) {
		r.Header.Set("Origin", "http://127.0.0.1:"+previewPort(t, h))
	}); resp.StatusCode != http.StatusOK {
		t.Fatalf("同源子资源请求应该 200，实际 %d", resp.StatusCode)
	}
}

// TestPreviewHostContextActionSink 右键菜单动作走 Inspector sink（D2-B）。
//
// 菜单的副作用（剪贴板/源码/聚焦/退出）在宿主，页面只上报 action；这条测试锁定
// "context_action 在闭集里、原样透传"，防止后续收窄闭集时把右键菜单悄悄打断。
func TestPreviewHostContextActionSink(t *testing.T) {
	got := make(chan PreviewInspector, 1)
	h, id, _, _ := previewFixture(t, WithPreviewInspectorSink(func(ev PreviewInspector) { got <- ev }))
	// previewFixture 已发布一个 v1；直接拿它的 URL。
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	pathURL := strings.SplitN(u, "?", 2)[0]
	query := u[strings.Index(u, "?"):]
	body := `{"v":1,"type":"context_action","seq":9,"payload":{"artifactId":"x","version":1,"action":"focus_text","selector":"h1","dataSrc":"index.html:3:1"}}`
	req, err := http.NewRequest(http.MethodPost, pathURL+query, strings.NewReader(body))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(previewSelectionHeader, "1")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("context_action = %d, want 204", resp.StatusCode)
	}
	select {
	case ev := <-got:
		if !strings.Contains(string(ev.Raw), `"context_action"`) || !strings.Contains(string(ev.Raw), "focus_text") {
			t.Fatalf("context_action 原文必须透传: %s", ev.Raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Inspector sink 没有收到 context_action")
	}
}

// TestPreviewHostDesignActionSink 设计工具条动作走 Inspector sink（Phase 5 收口）。
//
// design_action 与 context_action 同属"页面只描述动作，宿主做副作用"，但它是工具条
// 的全局入口。闭集里漏掉它时 HTTP 会 400，页面侧看起来"点了没反应"——这条测试锁住
// 桥的透传，避免把 text/ask/comment/exit 悄悄挡在预览宿主外面。
func TestPreviewHostDesignActionSink(t *testing.T) {
	got := make(chan PreviewInspector, 1)
	h, id, _, _ := previewFixture(t, WithPreviewInspectorSink(func(ev PreviewInspector) { got <- ev }))
	u, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	pathURL := strings.SplitN(u, "?", 2)[0]
	query := u[strings.Index(u, "?"):]
	body := `{"v":1,"type":"design_action","seq":10,"payload":{"artifactId":"x","version":1,"action":"text","tool":"text","phase":"tool"}}`
	req, err := http.NewRequest(http.MethodPost, pathURL+query, strings.NewReader(body))
	if err != nil {
		t.Fatalf("构造请求: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(previewSelectionHeader, "1")
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("design_action = %d, want 204", resp.StatusCode)
	}
	select {
	case ev := <-got:
		if !strings.Contains(string(ev.Raw), `"design_action"`) || !strings.Contains(string(ev.Raw), `"action":"text"`) {
			t.Fatalf("design_action 原文必须透传: %s", ev.Raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Inspector sink 没有收到 design_action")
	}
}
