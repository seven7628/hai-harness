package main

// whiteboard_commands_test.go —— 白板命令面（Whiteboard Slice 2，计划 §6）。
//
// 这两条命令是"白板页面 ↔ 版本库"的全部接触面，要钉住的是**失败时不许留下痕迹**：
//  ① get 只读版本快照：读的是这一版，不是磁盘现在的内容（回看 v1 必须还是 v1）；
//  ② get 的四种失败各有独立的码（不是白板 → BAD_REQUEST；版本没了 → VERSION_GONE；
//     这一版没有 whiteboard.json → WHITEBOARD_NOT_FOUND）；
//  ③ save = 写源码 + 发布新版本，base_version 是 CAS 基准（过期 → VERSION_CONFLICT +
//     current_version，且**不覆盖**磁盘上的新内容）；
//  ④ save 的失败回滚：场景不合法、路径越界、闭包超限都不许改动 whiteboard.json，
//     也不许产生新版本。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// wbSceneJSON 造一份最小合法场景（只改标题，方便断言"读回的是哪一版"）。
func wbSceneJSON(title string) string {
	return `{"schema":1,"title":"` + title + `","elements":[{"id":"c1","type":"card","x":0,"y":0,"w":200,"h":120,"title":"卡片"}],"arrows":[]}`
}

// wbSceneMap 同上一份场景，但返回 map（命令 payload 的形状，与 stdin 解析一致）。
func wbSceneMap(t *testing.T, title string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(wbSceneJSON(title)), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// wbPublish 直接走版本库发布一个 whiteboard 版本（不经命令面）。
//
// 为什么用 PublishCollected 而不是先发一条 publish 命令：这条测试的对象是**读写命令**，
// 发布路径已有自己的覆盖（artifact_commands_test.go）；直接用库 API 布景才能把
// "get/save 的行为"与"publish 命令的行为"分开，一处失败不会互相掩盖。
func wbPublish(t *testing.T, m *manager, ws, entry, title string) (artifacts.Artifact, artifacts.ArtifactVersion) {
	t.Helper()
	// wsKey 复用生产路径解析：macOS 的 /var → /private/var 会让手算的 key 与索引对不上，
	// 表现是"发布成功但 get 说产物不存在"。
	_, wsKey, ok := m.artifactWorkspace(cmd(1, "artifact_cmd_whiteboard_get", map[string]any{"workspace": ws}))
	if !ok {
		t.Fatal("工作区解析失败")
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	root := artifactTestRoot(t)
	files, closure, cerr := artifacts.CollectClosure(root, entry, artifacts.TypeWhiteboard)
	if cerr != nil {
		t.Fatalf("收集闭包失败: %v", cerr)
	}
	a, v, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      entry,
		Type:       artifacts.TypeWhiteboard,
		Title:      title,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser,
	}, closure.Root)
	if perr != nil {
		t.Fatalf("发布白板失败: %v", perr)
	}
	return a, v
}

// wbFixture 造一个白板产物（artifacts/wb/whiteboard.json）并发布 v1。
func wbFixture(t *testing.T, m *manager) (ws string, a artifacts.Artifact, v artifacts.ArtifactVersion) {
	t.Helper()
	root := artifactTestRoot(t)
	ws = t.TempDir()
	writeArtifactFile(t, root, "wb/whiteboard.json", wbSceneJSON("v1"))
	a, v = wbPublish(t, m, ws, "wb/whiteboard.json", "白板")
	return ws, a, v
}

// wbDiskScene 读磁盘上的场景标题（断言"写没写进去/回滚没回滚"）。
func wbDiskScene(t *testing.T, ws string) string {
	t.Helper()
	root := artifactTestRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "wb", "whiteboard.json"))
	if err != nil {
		t.Fatalf("读磁盘场景失败: %v", err)
	}
	var sc map[string]any
	if err := json.Unmarshal(b, &sc); err != nil {
		t.Fatalf("磁盘场景不是 JSON: %v", err)
	}
	title, _ := sc["title"].(string)
	return title
}

// ——————————————————————————————— get ———————————————————————————————

func TestWhiteboardGetReturnsScene(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, v := wbFixture(t, m)

	got := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if got["id"] != string(a.ID) {
		t.Fatalf("id = %v, want %s", got["id"], a.ID)
	}
	if n, _ := got["version"].(float64); int(n) != 1 {
		t.Fatalf("version = %v, want 1（缺省 = Latest）", got["version"])
	}
	if got["versionId"] != v.VersionID {
		t.Fatalf("versionId = %v, want %s（前端靠它做引用失效判定）", got["versionId"], v.VersionID)
	}
	if got["entry"] != "wb/whiteboard.json" {
		t.Fatalf("entry = %v", got["entry"])
	}
	scene, ok := got["scene"].(map[string]any)
	if !ok {
		t.Fatalf("scene 不是对象: %T", got["scene"])
	}
	if n, _ := scene["schema"].(float64); int(n) != 1 {
		t.Fatalf("scene.schema = %v", scene["schema"])
	}
	if scene["title"] != "v1" {
		t.Fatalf("scene.title = %v, want v1", scene["title"])
	}
	els, _ := scene["elements"].([]any)
	if len(els) != 1 {
		t.Fatalf("scene.elements = %v", scene["elements"])
	}

	// 显式 version 与缺省等价（前端回看旧版本时就是带 version 调的）。
	again := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 1,
	}))
	if n, _ := again["version"].(float64); int(n) != 1 {
		t.Fatalf("显式 version=1 回 %v", again["version"])
	}
}

// 非白板产物：BAD_REQUEST（产物在，只是不是白板；NOT_FOUND 会让 UI 以为卡片被删了）。
func TestWhiteboardGetRejectsNonWhiteboard(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t) // artifacts/landing/index.html
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "landing/index.html",
	}))
	resp := artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": pub["artifact_id"],
	})
	if artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("非白板产物应 BAD_REQUEST: %v", resp)
	}
	if msg, _ := resp["error"].(string); !strings.Contains(msg, "不是白板") {
		t.Fatalf("错误串应说明不是白板: %v", resp["error"])
	}
	// 也不接受"不存在的 id"混进来（两者不能同码）。
	if r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": "art_deadbeef",
	}); artifactCode(r) != "NOT_FOUND" {
		t.Fatalf("不存在的产物应 NOT_FOUND: %v", r)
	}
}

// 版本没了（VERSION_GONE）与"这一版没有 whiteboard.json"（WHITEBOARD_NOT_FOUND）分开。
func TestWhiteboardGetVersionGoneAndMissingFile(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := wbFixture(t, m)

	if r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 9,
	}); artifactCode(r) != "VERSION_GONE" {
		t.Fatalf("不存在的版本应 VERSION_GONE: %v", r)
	}

	// 一个 type=whiteboard 但入口是 index.html 的产物：它的版本里没有 whiteboard.json。
	writeArtifactFile(t, root, "other/index.html", "<h1>不是白板</h1>")
	other, _ := wbPublish(t, m, ws, "other/index.html", "错标的白板")
	r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": string(other.ID),
	})
	if artifactCode(r) != "WHITEBOARD_NOT_FOUND" {
		t.Fatalf("这一版没有 whiteboard.json 应 WHITEBOARD_NOT_FOUND: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "whiteboard.json") {
		t.Fatalf("错误串应指出缺的是哪个文件: %v", r["error"])
	}
}

// ——————————————————————————————— save ———————————————————————————————

// 保存 = 新版本；旧版本仍然可读（版本库是回看的唯一依据）。
func TestWhiteboardSavePublishesNewVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := wbFixture(t, m)

	// 手工 dispatch：事件与 command_response 在同一个 Take 里，artifactCall 会把整段
	// 读掉（lastResp 会清空 buffer），于是永远看不到 artifact_published。
	m.dispatch(cmd(7, "artifact_cmd_whiteboard_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "scene": wbSceneMap(t, "v2"),
	}))
	var resp, ev map[string]any
	for _, l := range readLines(buf) {
		switch l["event_type"] {
		case "command_response":
			resp = l
		case "artifact_published":
			ev = l
		}
	}
	saved := artifactRespData(t, resp)
	if n, _ := saved["version"].(float64); int(n) != 2 {
		t.Fatalf("保存后应 v2: %v", saved)
	}
	if id, _ := saved["versionId"].(string); id == "" {
		t.Fatalf("保存必须回 versionId: %v", saved)
	}
	if saved["entry"] != "wb/whiteboard.json" {
		t.Fatalf("entry = %v", saved["entry"])
	}

	// 事件与 publish 同形（其他窗口的卡片据此刷版本号）。
	if ev == nil {
		t.Fatal("保存成功没有发 artifact_published 事件")
	}
	if ev["artifact_id"] != string(a.ID) {
		t.Fatalf("事件 artifact_id = %v", ev["artifact_id"])
	}
	if n, _ := ev["version"].(float64); int(n) != 2 {
		t.Fatalf("事件 version = %v, want 2", ev["version"])
	}

	// 磁盘写进去了（下一次 Agent 的 write_file / publish 看到的就是它）。
	if title := wbDiskScene(t, ws); title != "v2" {
		t.Fatalf("磁盘场景 title = %q, want v2", title)
	}
	// 读回 latest = v2，读回 v1 仍是 v1（不是磁盘的现在时）。
	latest := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if sc, _ := latest["scene"].(map[string]any); sc["title"] != "v2" {
		t.Fatalf("latest 场景 title = %v, want v2", sc["title"])
	}
	old := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_whiteboard_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 1,
	}))
	if sc, _ := old["scene"].(map[string]any); sc["title"] != "v1" {
		t.Fatalf("v1 场景 title = %v, want v1（版本快照必须原样）", sc["title"])
	}
}

// base_version 过期 → VERSION_CONFLICT + current_version，且不覆盖磁盘。
func TestWhiteboardSaveBaseVersionConflict(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := wbFixture(t, m)

	// 第一次保存不带 base_version（0 = 不校验，前端首次保存时还不知道版本号）。
	first := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_whiteboard_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "scene": wbSceneMap(t, "v2"),
	}))
	if n, _ := first["version"].(float64); int(n) != 2 {
		t.Fatalf("首次保存应 v2: %v", first)
	}

	r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "scene": wbSceneMap(t, "过期写"),
	})
	if artifactCode(r) != "VERSION_CONFLICT" {
		t.Fatalf("过期 base_version 应 VERSION_CONFLICT: %v", r)
	}
	data, _ := r["data"].(map[string]any)
	if n, _ := data["current_version"].(float64); int(n) != 2 {
		t.Fatalf("VERSION_CONFLICT 必须回 current_version=2（前端要提示刷新）: %v", r["data"])
	}
	if title := wbDiskScene(t, ws); title != "v2" {
		t.Fatalf("冲突时不许改磁盘：title = %q, want v2", title)
	}
}

// 非法场景 / 非白板产物：BAD_REQUEST，且不产生新版本、不动磁盘。
func TestWhiteboardSaveRejectsBadInput(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := wbFixture(t, m)
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		body map[string]any
		want string // 错误串关键字
	}{
		{"scene 缺失", map[string]any{"workspace": ws, "id": string(a.ID)}, "scene 为空"},
		{"scene 不是对象", map[string]any{"workspace": ws, "id": string(a.ID), "scene": "白板"}, "scene 必须是 JSON 对象"},
		{"缺 schema", map[string]any{"workspace": ws, "id": string(a.ID),
			"scene": map[string]any{"elements": []any{}}}, "schema 缺失"},
		{"未知元素 type", map[string]any{"workspace": ws, "id": string(a.ID),
			"scene": map[string]any{"schema": 1, "elements": []any{map[string]any{"id": "a", "type": "sticky"}}}}, "不认识"},
		{"悬空箭头", map[string]any{"workspace": ws, "id": string(a.ID),
			"scene": map[string]any{"schema": 1, "elements": []any{map[string]any{"id": "a", "type": "card"}},
				"arrows": []any{map[string]any{"from": "a", "to": "zz"}}}}, "不存在的元素 id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_save", tc.body)
			if artifactCode(r) != "BAD_REQUEST" {
				t.Fatalf("%s 应 BAD_REQUEST: %v", tc.name, r)
			}
			if msg, _ := r["error"].(string); !strings.Contains(msg, tc.want) {
				t.Fatalf("%s 错误串应含 %q: %v", tc.name, tc.want, r["error"])
			}
		})
	}
	if title := wbDiskScene(t, ws); title != "v1" {
		t.Fatalf("被拒的保存不许动磁盘：title = %q", title)
	}
	cur, err := st.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Latest != 1 {
		t.Fatalf("被拒的保存不许产生新版本：latest = %d", cur.Latest)
	}

	// 非白板产物：即便场景合法也拒绝（否则会往一个 html 产物目录里塞 whiteboard.json）。
	ws2, _ := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws2, "entry": "landing/index.html",
	}))
	r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_save", map[string]any{
		"workspace": ws2, "id": pub["artifact_id"], "scene": wbSceneMap(t, "v2"),
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("非白板产物保存应 BAD_REQUEST: %v", r)
	}
	if _, err := os.Stat(filepath.Join(ws2, "artifacts", "landing", "whiteboard.json")); err == nil {
		t.Fatal("拒绝之后不许留下 whiteboard.json")
	}
}

// 路径安全：产物目录被换成指向工作区外的软链接 → ENTRY_OUTSIDE，且工作区外的文件不变。
func TestWhiteboardSaveRejectsPathEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("软链接语义不同")
	}
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := wbFixture(t, m)

	outside := t.TempDir()
	if err := os.Rename(filepath.Join(root, "wb"), filepath.Join(outside, "wb")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "wb"), filepath.Join(root, "wb")); err != nil {
		t.Fatal(err)
	}
	r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "scene": wbSceneMap(t, "越界写"),
	})
	if artifactCode(r) != "ENTRY_OUTSIDE" {
		t.Fatalf("软链接逃逸应 ENTRY_OUTSIDE: %v", r)
	}
	b, err := os.ReadFile(filepath.Join(outside, "wb", "whiteboard.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"v1"`) {
		t.Fatalf("工作区外的文件被写了: %s", b)
	}
}

// 发布失败（闭包超限）→ 回滚旧字节，不产生新版本。
//
// 这条测的是"失败回滚"本身：save 先写源码再发布，发布失败时磁盘上必须还是旧场景，
// 否则用户会得到一份"改了但没进版本"的文件，而 UI 显示保存失败。
func TestWhiteboardSaveRollsBackWhenPublishFails(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := wbFixture(t, m)

	// 闭包上限 200 个文件（artifacts/closure.go）：塞满之后发布必然失败。
	dir := filepath.Join(root, "wb")
	for i := 0; i < 210; i++ {
		name := filepath.Join(dir, fmt.Sprintf("f%03d.txt", i))
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := artifactCall(t, m, buf, "artifact_cmd_whiteboard_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "scene": wbSceneMap(t, "发布会失败"),
	})
	if artifactCode(r) != "TOO_LARGE" {
		t.Fatalf("闭包超限应 TOO_LARGE: %v", r)
	}
	if title := wbDiskScene(t, ws); title != "v1" {
		t.Fatalf("发布失败必须回滚旧字节：title = %q, want v1", title)
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := st.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Latest != 1 {
		t.Fatalf("发布失败不许产生新版本：latest = %d", cur.Latest)
	}
}

// 预览首跳必须把 type=whiteboard 带回来：桌面端 openArtifactTab 靠它分流到
// DOM 白板页（而不是建一个 WebContentsView 去渲染 JSON）。这条断言是前后端
// 唯一的分流契约，别只测 get/save 就以为链路通了。
func TestWhiteboardPreviewReportsType(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, v := wbFixture(t, m)

	resp := artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 1,
	})
	got := artifactRespData(t, resp)
	if u, _ := got["url"].(string); !strings.HasPrefix(u, "http://127.0.0.1:") {
		t.Fatalf("url = %q，应为本地预览地址", u)
	}
	if n, _ := got["version"].(float64); int(n) != v.Version {
		t.Fatalf("version = %v, want %d", got["version"], v.Version)
	}
	design, ok := got["design"].(map[string]any)
	if !ok {
		t.Fatalf("design 不是对象: %T", got["design"])
	}
	if design["type"] != artifacts.TypeWhiteboard {
		t.Fatalf("design.type = %v, want %s（否则前端会走 WebContentsView）", design["type"], artifacts.TypeWhiteboard)
	}
	if design["mode"] != "none" {
		t.Fatalf("design.mode = %v，白板不该进 HTML 设计模式", design["mode"])
	}
}
