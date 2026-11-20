package main

// artifact_preview_commands_test.go —— P3：preview / cover 命令 + publish 触发 reload。
//
// 断言的是前端真正依赖的三件事：
//   1. preview 给出的 URL **能真被 GET 到**（不是拼得好看的字符串）；
//   2. cover 给出的是可用的 data URL（mime 由字节判，路径不可用时也不瞎猜）；
//   3. publish 之后同一条 SSE 流上能收到 reload（否则"改完自动刷新"就是假的）。

import (
	"bufio"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/artifacts"
)

func TestArtifactPreviewCommand(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)

	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": ws, "id": id,
	}))
	rawURL, _ := data["url"].(string)
	token, _ := data["viewToken"].(string)
	if !strings.HasPrefix(rawURL, "http://127.0.0.1:") || token == "" {
		t.Fatalf("preview 返回不完整: %v", data)
	}
	exp, err := time.Parse(time.RFC3339, data["expiresAt"].(string))
	if err != nil {
		t.Fatalf("expiresAt 不是 RFC3339: %v", data["expiresAt"])
	}
	if d := time.Until(exp); d < 9*time.Minute || d > 11*time.Minute {
		t.Fatalf("expiresAt 距现在 %v，want ~10 分钟", d)
	}
	// URL 必须真能打开（版本库 → 注入 → 响应这条链是通的）。
	resp, err := http.Get(rawURL)
	if err != nil {
		t.Fatalf("GET %s: %v", rawURL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("预览地址状态 %d", resp.StatusCode)
	}
	b := make([]byte, 64<<10)
	n, _ := resp.Body.Read(b)
	body := string(b[:n])
	if !strings.Contains(body, "data-src=") || !strings.Contains(body, "<base href=") {
		t.Fatalf("预览页没有注入:\n%s", body)
	}

	// 同一工作区第二次 preview 复用同一个宿主（不重复占端口）。
	m.artifactMu.Lock()
	hosts := len(m.previewHosts)
	m.artifactMu.Unlock()
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{"workspace": ws, "id": id}))
	m.artifactMu.Lock()
	again := len(m.previewHosts)
	m.artifactMu.Unlock()
	if hosts != 1 || again != 1 {
		t.Fatalf("预览宿主实例数 = %d/%d, want 1（按工作区懒建一次）", hosts, again)
	}
}

func TestArtifactPreviewCommandErrors(t *testing.T) {
	m, buf := artifactTestManager(t)
	wsA := artifactWorkspaceFixture(t)
	wsB := artifactWorkspaceFixture(t)
	pubA := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": wsA, "entry": "artifacts/landing/index.html",
	}))

	// 不存在的产物 → NOT_FOUND
	if resp := artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": wsA, "id": "art_nope",
	}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("不存在的产物应该 NOT_FOUND: %v", resp)
	}
	// 跨工作区读别人的 id → NOT_FOUND（版本库按工作区分棵）
	if resp := artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": wsB, "id": pubA["artifact_id"],
	}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("跨工作区应该 NOT_FOUND: %v", resp)
	}
	// 不存在的版本 → NOT_FOUND
	if resp := artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": wsA, "id": pubA["artifact_id"], "version": 99,
	}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("不存在的版本应该 NOT_FOUND: %v", resp)
	}
	// 缺 id → BAD_REQUEST
	if resp := artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": wsA,
	}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("缺 id 应该 BAD_REQUEST: %v", resp)
	}
}

func TestArtifactCoverCommand(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := artifacts.ArtifactID(pub["artifact_id"].(string))

	// 没跑过自检/截图 → 还没有封面：NOT_FOUND（正常状态，不是错误路径的 bug）。
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover", map[string]any{
		"workspace": ws, "id": string(id),
	}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("没有封面应该 NOT_FOUND: %v", resp)
	}

	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), []byte("fake-image-body")...)
	if _, err := st.PutCover(id, 1, png, "png"); err != nil {
		t.Fatalf("写封面: %v", err)
	}
	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_cover", map[string]any{
		"workspace": ws, "id": string(id),
	}))
	du, _ := data["dataUrl"].(string)
	if !strings.HasPrefix(du, "data:image/png;base64,") {
		t.Fatalf("封面 data URL 不对: %s", du)
	}
	if n, _ := data["bytes"].(float64); int(n) != len(png) {
		t.Fatalf("bytes = %v, want %d", data["bytes"], len(png))
	}
	if h, _ := data["hash"].(string); len(h) != 64 {
		t.Fatalf("hash 应该是 sha256 hex: %v", data["hash"])
	}

	// 超过 256KB → TOO_LARGE（前端据此走截图队列重建，而不是把 3MB 塞进 IPC）。
	big := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, artifactCoverMaxBytes)...)
	if _, err := st.PutCover(id, 1, big, "png"); err != nil {
		t.Fatal(err)
	}
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover", map[string]any{
		"workspace": ws, "id": string(id),
	}); artifactCode(resp) != "TOO_LARGE" {
		t.Fatalf("超大封面应该 TOO_LARGE: %v", resp)
	}
}

func TestArtifactPublishReloadsPreview(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	pv := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": ws, "id": id,
	}))
	events, _ := url.Parse(pv["url"].(string))
	evURL := events.Scheme + "://" + events.Host + previewEventsPath + "?token=" + url.QueryEscape(pv["viewToken"].(string))

	resp, err := http.Get(evURL)
	if err != nil {
		t.Fatalf("连 SSE: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("SSE 状态 %d", resp.StatusCode)
	}
	frames := make(chan string, 32)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		frame := ""
		for sc.Scan() {
			ln := sc.Text()
			if ln == "" {
				frames <- frame
				frame = ""
				continue
			}
			frame += ln + "\n"
		}
		close(frames)
	}()
	// 先吃掉首帧 beat（证明链路活着，之后才算"reload 是 publish 推来的"）。
	select {
	case f := <-frames:
		if !strings.HasPrefix(f, "event: beat") {
			t.Fatalf("首帧应是 beat: %q", f)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("3s 内没收到首帧")
	}

	// 改源码再发布：必须真的产生新版本（否则 publish 走幂等短路，测不出闭环）。
	writeArtifactFile(t, ws, "artifacts/landing/index.html", "<h1>hello v2</h1>")
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))

	deadline := time.After(3 * time.Second)
	for {
		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatal("SSE 流被关闭了")
			}
			if strings.HasPrefix(f, "event: reload") {
				if !strings.Contains(f, id) {
					t.Fatalf("reload 帧缺 artifactId: %q", f)
				}
				return
			}
		case <-deadline:
			t.Fatal("publish 之后 3s 内没收到 reload")
		}
	}
}
