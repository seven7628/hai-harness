package main

// board_commands_test.go —— Board 命令面（Design Workbench Phase 1，计划 §3.4）。
//
// 这两条命令是"Board 文档 ↔ 版本库"的全部接触面，与白板命令共用同一套读序/写序
// （artifactCmdDocGet/Save），所以这里要钉住的是 **Board 特有的契约**：
//  ① get 只读版本快照，且文档必须过 ValidateBoardDoc（坏文档 fail closed → BOARD_INVALID）；
//  ② get 的失败各有独立的码（不是 Board → BAD_REQUEST；版本没了 → VERSION_GONE；
//     这一版没有 board.json → BOARD_NOT_FOUND）；
//  ③ save = 写 board.json + 发布新版本，base_version 是 CAS 基准（过期 → VERSION_CONFLICT +
//     current_version，且不覆盖磁盘）；
//  ④ save 的失败回滚：文档不合法、路径越界、闭包超限都不许改动 board.json，也不许产生
//     新版本；入口名只认 board.json（不许写到 whiteboard.json 或别处）；
//  ⑤ preview 必须把 type=board 带回前端（design.type），否则前端无法分流到 Workbench。
//
// 为什么直接调库布景（bdPublish）而不是先发 publish 命令：发布路径已有自己的覆盖
// （artifact_commands_test.go），直接用库 API 才能把"get/save 的行为"与"publish 命令
// 的行为"分开，一处失败不会互相掩盖。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/tools/builtin"
)

// bdDocJSON 造一份最小合法 BoardDoc（只改标题，方便断言"读回的是哪一版"）。
func bdDocJSON(title string) string {
	return `{"schema":1,"title":"` + title + `","nodes":[{"id":"n1","kind":"card",` +
		`"frame":{"x":0,"y":0,"w":200,"h":120},"title":"卡片"}],"edges":[]}`
}

// bdDocMap 同上一份文档，但返回 map（命令 payload 的形状，与 stdin 解析一致）。
func bdDocMap(t *testing.T, title string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(bdDocJSON(title)), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// bdPublish 直接走版本库发布一个 type=board 版本（不经命令面，也不做 BoardDoc 校验：
// 校验是命令/工具的职责，这里要能布景"版本库里躺着一份坏文档"）。
func bdPublish(t *testing.T, m *manager, ws, entry, title string) (artifacts.Artifact, artifacts.ArtifactVersion) {
	t.Helper()
	// wsKey 复用生产路径解析：macOS 的 /var → /private/var 会让手算的 key 与索引对不上，
	// 表现是"发布成功但 get 说产物不存在"。
	_, wsKey, ok := m.artifactWorkspace(cmd(1, "artifact_cmd_board_get", map[string]any{"workspace": ws}))
	if !ok {
		t.Fatal("工作区解析失败")
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	root := artifactTestRoot(t)
	files, closure, cerr := artifacts.CollectClosure(root, entry, artifacts.TypeBoard)
	if cerr != nil {
		t.Fatalf("收集闭包失败: %v", cerr)
	}
	a, v, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      entry,
		Type:       artifacts.TypeBoard,
		Title:      title,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser,
	}, closure.Root)
	if perr != nil {
		t.Fatalf("发布 Board 失败: %v", perr)
	}
	return a, v
}

// bdFixture 造一个 Board 产物（artifacts/bd/board.json）并发布 v1。
func bdFixture(t *testing.T, m *manager) (ws string, a artifacts.Artifact, v artifacts.ArtifactVersion) {
	t.Helper()
	root := artifactTestRoot(t)
	ws = t.TempDir()
	writeArtifactFile(t, root, "bd/board.json", bdDocJSON("v1"))
	a, v = bdPublish(t, m, ws, "bd/board.json", "Board")
	return ws, a, v
}

// bdDiskTitle 读磁盘上的 board.json 标题（断言"写没写进去/回滚没回滚"）。
func bdDiskTitle(t *testing.T, ws string) string {
	t.Helper()
	root := artifactTestRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "bd", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘 board.json 失败: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("磁盘 board.json 不是 JSON: %v", err)
	}
	title, _ := doc["title"].(string)
	return title
}

// ——————————————————————————————— get ———————————————————————————————

func TestBoardGetReturnsDoc(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, v := bdFixture(t, m)

	got := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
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
	if got["entry"] != "bd/board.json" {
		t.Fatalf("entry = %v", got["entry"])
	}
	doc, ok := got["board"].(map[string]any)
	if !ok {
		t.Fatalf("board 不是对象: %T", got["board"])
	}
	if n, _ := doc["schema"].(float64); int(n) != 1 {
		t.Fatalf("board.schema = %v", doc["schema"])
	}
	if doc["title"] != "v1" {
		t.Fatalf("board.title = %v, want v1", doc["title"])
	}
	nodes, _ := doc["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("board.nodes = %v", doc["nodes"])
	}

	// 显式 version 与缺省等价（前端回看旧版本时就是带 version 调的）。
	again := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 1,
	}))
	if n, _ := again["version"].(float64); int(n) != 1 {
		t.Fatalf("显式 version=1 回 %v", again["version"])
	}
}

// 非 Board 产物：BAD_REQUEST（产物在，只是不是 Board；NOT_FOUND 会让 UI 以为卡片被删了）。
func TestBoardGetRejectsNonBoard(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t) // artifacts/landing/index.html
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "landing/index.html",
	}))
	resp := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": pub["artifact_id"],
	})
	if artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("非 Board 产物应 BAD_REQUEST: %v", resp)
	}
	if msg, _ := resp["error"].(string); !strings.Contains(msg, "不是 Board") {
		t.Fatalf("错误串应说明不是 Board: %v", resp["error"])
	}
	// 也不接受"不存在的 id"混进来（两者不能同码）。
	if r := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": "art_deadbeef",
	}); artifactCode(r) != "NOT_FOUND" {
		t.Fatalf("不存在的产物应 NOT_FOUND: %v", r)
	}
}

// Board 与白板是两种类型：拿白板产物调 board_get 必须拒绝，反之亦然（不能靠字段名猜）。
func TestBoardGetRejectsWhiteboardArtifact(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := wbFixture(t, m)

	r := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("白板产物调 board_get 应 BAD_REQUEST: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "type=whiteboard") {
		t.Fatalf("错误串应带上实际 type: %v", r["error"])
	}
}

// 版本没了（VERSION_GONE）与"这一版没有 board.json"（BOARD_NOT_FOUND）分开。
func TestBoardGetVersionGoneAndMissingFile(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)

	if r := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 9,
	}); artifactCode(r) != "VERSION_GONE" {
		t.Fatalf("不存在的版本应 VERSION_GONE: %v", r)
	}

	// 一个 type=board 但入口是 index.html 的产物：它的版本里没有 board.json。
	writeArtifactFile(t, root, "other/index.html", "<h1>不是 Board</h1>")
	other, _ := bdPublish(t, m, ws, "other/index.html", "错标的 Board")
	r := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(other.ID),
	})
	if artifactCode(r) != "BOARD_NOT_FOUND" {
		t.Fatalf("这一版没有 board.json 应 BOARD_NOT_FOUND: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "board.json") {
		t.Fatalf("错误串应指出缺的是哪个文件: %v", r["error"])
	}
}

// 版本里有 board.json，但内容不是合法 BoardDoc → BOARD_INVALID，且**不**把文档回给前端。
//
// 为什么 get 也要校验（白板 get 不校验场景）：Board 是结构化文档，坏文档交给前端会
// 按缺省值画出半块板子，用户再保存一次就把坏文档固化了。
func TestBoardGetRejectsInvalidStoredDoc(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()
	// 重复 id：ValidateBoardDoc 必拒，但版本库本身不校验文档语义。
	writeArtifactFile(t, root, "bad/board.json",
		`{"schema":1,"nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}},`+
			`{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}}]}`)
	a, _ := bdPublish(t, m, ws, "bad/board.json", "坏 Board")

	r := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	})
	if artifactCode(r) != "BOARD_INVALID" {
		t.Fatalf("坏 BoardDoc 应 BOARD_INVALID: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "重复") {
		t.Fatalf("错误串应带校验原因（重复 id）: %v", r["error"])
	}
	// 失败回执不许带文档 payload。注意 `data` 本身是命令协议的外壳（respCode 对失败也
	// 会发一个空对象），所以断言的是"data 里没有 board/scene 这类文档字段"，而不是
	// "没有 data 键"。
	if data, _ := r["data"].(map[string]any); len(data) != 0 {
		t.Fatalf("fail closed：坏文档不许出现在回执里: %v", data)
	}

	// 连 JSON 都不是：与白板同一口径（BOARD_NOT_FOUND），且不能把坏字节塞进回包
	// （writeLine 的 json.Marshal 会失败，响应会静默消失）。
	writeArtifactFile(t, root, "notjson/board.json", `{not json`)
	bad, _ := bdPublish(t, m, ws, "notjson/board.json", "不是 JSON")
	r = artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(bad.ID),
	})
	if artifactCode(r) != "BOARD_NOT_FOUND" {
		t.Fatalf("非 JSON 的 board.json 应 BOARD_NOT_FOUND: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "不是合法 JSON") {
		t.Fatalf("错误串应说明不是 JSON: %v", r["error"])
	}
}

// ——————————————————————————————— save ———————————————————————————————

// 保存 = 新版本；旧版本仍然可读；写的是 board.json（不是 whiteboard.json）。
func TestBoardSavePublishesNewVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)

	// 手工 dispatch：事件与 command_response 在同一个 Take 里，artifactCall 会把整段
	// 读掉（lastResp 会清空 buffer），于是永远看不到 artifact_published。
	m.dispatch(cmd(7, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": bdDocMap(t, "v2"),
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
	if saved["entry"] != "bd/board.json" {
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

	// 磁盘写进了 board.json；whiteboard.json 一个字节都不该出现（入口名是契约）。
	if title := bdDiskTitle(t, ws); title != "v2" {
		t.Fatalf("磁盘 board.json title = %q, want v2", title)
	}
	if _, err := os.Stat(filepath.Join(root, "bd", "whiteboard.json")); err == nil {
		t.Fatal("Board 保存不许创建 whiteboard.json（入口名写错了）")
	}
	// 读回 latest = v2，读回 v1 仍是 v1（不是磁盘的现在时）。
	latest := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if doc, _ := latest["board"].(map[string]any); doc["title"] != "v2" {
		t.Fatalf("latest board.title = %v, want v2", doc["title"])
	}
	old := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 1,
	}))
	if doc, _ := old["board"].(map[string]any); doc["title"] != "v1" {
		t.Fatalf("v1 board.title = %v, want v1（版本快照必须原样）", doc["title"])
	}
}

// version=0（follow latest）必须原样穿过 save → 版本库 → get。
//
// 为什么要在命令面钉而不是只钉库：save 的 payload 是前端 TS 对象，get 的回执又要被
// 前端 boardFromWire 解析。任一侧把 0 当成"没填"（omitempty / 缺省补 latest），节点就会
// 从"跟随最新"悄悄变成"钉在某一版"，用户再也追不上新版本 —— 这是只有跨这条边界才
// 看得见的症状。负版本仍然必须被拒（BOARD_INVALID），那是坏数据不是语义。
func TestBoardVersionZeroRoundTrip(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m)

	const follow = `{"schema":1,"title":"跟随最新","nodes":[{"id":"n1","kind":"artifact",` +
		`"frame":{"x":0,"y":0,"w":200,"h":120},` +
		`"artifact":{"artifactId":"art_0123abcd","version":0,"entry":"index.html"}}],"edges":[]}`
	var doc map[string]any
	if err := json.Unmarshal([]byte(follow), &doc); err != nil {
		t.Fatal(err)
	}
	saved := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": doc,
	}))
	if n, _ := saved["version"].(float64); int(n) != 2 {
		t.Fatalf("保存 0 版本引用应当成功: %v", saved)
	}

	got := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	board, _ := got["board"].(map[string]any)
	nodes, _ := board["nodes"].([]any)
	if len(nodes) != 1 {
		t.Fatalf("节点数不对: %v", board)
	}
	node, _ := nodes[0].(map[string]any)
	ref, _ := node["artifact"].(map[string]any)
	if v, ok := ref["version"].(float64); !ok || v != 0 {
		t.Fatalf("get 必须原样带回 version=0（跟随最新），实际 %v", ref["version"])
	}

	// 负版本是坏数据：命令面必须拒（BOARD_INVALID），且不发布新版本。
	const neg = `{"schema":1,"title":"坏","nodes":[{"id":"n1","kind":"artifact",` +
		`"frame":{"x":0,"y":0,"w":200,"h":120},` +
		`"artifact":{"artifactId":"art_0123abcd","version":-1,"entry":"index.html"}}],"edges":[]}`
	var bad map[string]any
	if err := json.Unmarshal([]byte(neg), &bad); err != nil {
		t.Fatal(err)
	}
	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "board": bad,
	})
	// save 侧的不合法文档统一翻 BAD_REQUEST（"改 JSON 再试"，与 stored doc 的
	// BOARD_INVALID 不同：那份是版本库里的既成事实）。
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("负版本应 BAD_REQUEST: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "不能为负") {
		t.Fatalf("错误串应说明不能为负: %v", r["error"])
	}
	latest := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if n, _ := latest["version"].(float64); int(n) != 2 {
		t.Fatalf("收下坏文档就等于发布垃圾版本: %v", latest["version"])
	}
}

// base_version 过期 → VERSION_CONFLICT + current_version，且不覆盖磁盘。
func TestBoardSaveBaseVersionConflict(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m)

	// 第一次保存不带 base_version（0 = 不校验，前端首次保存时还不知道版本号）。
	first := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "board": bdDocMap(t, "v2"),
	}))
	if n, _ := first["version"].(float64); int(n) != 2 {
		t.Fatalf("首次保存应 v2: %v", first)
	}

	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": bdDocMap(t, "过期写"),
	})
	if artifactCode(r) != "VERSION_CONFLICT" {
		t.Fatalf("过期 base_version 应 VERSION_CONFLICT: %v", r)
	}
	data, _ := r["data"].(map[string]any)
	if n, _ := data["current_version"].(float64); int(n) != 2 {
		t.Fatalf("VERSION_CONFLICT 必须回 current_version=2（前端要提示刷新）: %v", r["data"])
	}
	if title := bdDiskTitle(t, ws); title != "v2" {
		t.Fatalf("冲突时不许改磁盘：title = %q, want v2", title)
	}
}

// 非法文档 / 非 Board 产物：BAD_REQUEST，且不产生新版本、不动磁盘。
func TestBoardSaveRejectsBadInput(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m)
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}

	// 每个用例只坏一处，want 是 ValidateBoardDoc 错误串里的关键字。
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"board 缺失", map[string]any{"workspace": ws, "id": string(a.ID)}, "board 为空"},
		{"board 不是对象", map[string]any{"workspace": ws, "id": string(a.ID), "board": "画布"}, "board 必须是 JSON 对象"},
		{"缺 schema", map[string]any{"workspace": ws, "id": string(a.ID),
			"board": map[string]any{"nodes": []any{}}}, "schema"},
		{"nodes 为 null", map[string]any{"workspace": ws, "id": string(a.ID),
			"board": map[string]any{"schema": 1, "nodes": nil}}, "nodes 缺失"},
		{"重复 node id", map[string]any{"workspace": ws, "id": string(a.ID),
			"board": map[string]any{"schema": 1, "nodes": []any{
				map[string]any{"id": "n1", "kind": "card", "frame": map[string]any{"x": 0, "y": 0, "w": 10, "h": 10}},
				map[string]any{"id": "n1", "kind": "card", "frame": map[string]any{"x": 0, "y": 0, "w": 10, "h": 10}},
			}}}, "重复"},
		{"坏 frame", map[string]any{"workspace": ws, "id": string(a.ID),
			"board": map[string]any{"schema": 1, "nodes": []any{
				map[string]any{"id": "n1", "kind": "card", "frame": map[string]any{"x": 0, "y": 0, "w": 0, "h": 10}},
			}}}, "frame 非法"},
		{"artifact 节点缺引用", map[string]any{"workspace": ws, "id": string(a.ID),
			"board": map[string]any{"schema": 1, "nodes": []any{
				map[string]any{"id": "n1", "kind": "artifact", "frame": map[string]any{"x": 0, "y": 0, "w": 10, "h": 10}},
			}}}, "缺少 artifact 引用"},
		{"悬空 edge", map[string]any{"workspace": ws, "id": string(a.ID),
			"board": map[string]any{"schema": 1,
				"nodes": []any{map[string]any{"id": "n1", "kind": "card", "frame": map[string]any{"x": 0, "y": 0, "w": 10, "h": 10}}},
				"edges": []any{map[string]any{"id": "e1", "from": "n1", "to": "zz"}}}}, "不存在的节点 id"},
		{"未知 kind", map[string]any{"workspace": ws, "id": string(a.ID),
			"board": map[string]any{"schema": 1, "nodes": []any{
				map[string]any{"id": "n1", "kind": "sticky", "frame": map[string]any{"x": 0, "y": 0, "w": 10, "h": 10}},
			}}}, "不认识"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := artifactCall(t, m, buf, "artifact_cmd_board_save", tc.body)
			if artifactCode(r) != "BAD_REQUEST" {
				t.Fatalf("%s 应 BAD_REQUEST: %v", tc.name, r)
			}
			if msg, _ := r["error"].(string); !strings.Contains(msg, tc.want) {
				t.Fatalf("%s 错误串应含 %q: %v", tc.name, tc.want, r["error"])
			}
		})
	}
	if title := bdDiskTitle(t, ws); title != "v1" {
		t.Fatalf("被拒的保存不许动磁盘：title = %q", title)
	}
	cur, err := st.Get(a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Latest != 1 {
		t.Fatalf("被拒的保存不许产生新版本：latest = %d", cur.Latest)
	}

	// 非 Board 产物：即便文档合法也拒绝（否则会往一个 html 产物目录里塞 board.json）。
	ws2, root := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws2, "entry": "landing/index.html",
	}))
	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws2, "id": pub["artifact_id"], "board": bdDocMap(t, "v2"),
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("非 Board 产物保存应 BAD_REQUEST: %v", r)
	}
	if _, err := os.Stat(filepath.Join(ws2, "artifacts", "landing", "board.json")); err == nil {
		t.Fatal("拒绝之后不许留下 board.json")
	}

	// 入口名不是 board.json 的 type=board 产物：保存也必须拒绝。写盘位置由
	// BoardRootFor(entry) 推导，放行会得到"声明入口 index.html、文档入口 board.json"
	// 的坏数据；这种产物只能重新发布。
	writeArtifactFile(t, root, "misentry/index.html", "<h1>不是 Board</h1>")
	mis, _ := bdPublish(t, m, ws, "misentry/index.html", "错入口")
	r = artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(mis.ID), "board": bdDocMap(t, "v2"),
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("入口不是 board.json 应 BAD_REQUEST: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "入口不是 board.json") {
		t.Fatalf("错误串应指出入口名: %v", r["error"])
	}
	if _, err := os.Stat(filepath.Join(root, "misentry", "board.json")); err == nil {
		t.Fatal("入口名不对时不许写 board.json")
	}
}

// 路径安全：产物目录被换成指向工作区外的软链接 → ENTRY_OUTSIDE，且工作区外的文件不变。
func TestBoardSaveRejectsPathEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("软链接语义不同")
	}
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)

	outside := t.TempDir()
	if err := os.Rename(filepath.Join(root, "bd"), filepath.Join(outside, "bd")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "bd"), filepath.Join(root, "bd")); err != nil {
		t.Fatal(err)
	}
	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "board": bdDocMap(t, "越界写"),
	})
	if artifactCode(r) != "ENTRY_OUTSIDE" {
		t.Fatalf("软链接逃逸应 ENTRY_OUTSIDE: %v", r)
	}
	b, err := os.ReadFile(filepath.Join(outside, "bd", "board.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"v1"`) {
		t.Fatalf("工作区外的文件被写了: %s", b)
	}
}

// 发布失败（闭包超限）→ 回滚旧字节，不产生新版本。
//
// 这条测的是"失败回滚"本身：save 先写源码再发布，发布失败时磁盘上必须还是旧文档，
// 否则用户会得到一份"改了但没进版本"的文件，而 UI 显示保存失败。
func TestBoardSaveRollsBackWhenPublishFails(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)

	// 闭包上限 200 个文件（artifacts/closure.go）：塞满之后发布必然失败。
	dir := filepath.Join(root, "bd")
	for i := 0; i < 210; i++ {
		name := filepath.Join(dir, fmt.Sprintf("f%03d.txt", i))
		if err := os.WriteFile(name, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "board": bdDocMap(t, "发布会失败"),
	})
	if artifactCode(r) != "TOO_LARGE" {
		t.Fatalf("闭包超限应 TOO_LARGE: %v", r)
	}
	if title := bdDiskTitle(t, ws); title != "v1" {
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

// 预览首跳必须把 type=board 带回来：前端 openArtifactTab 靠 design.type 分流到
// Workbench 入口（而不是建一个 WebContentsView 去渲染 JSON）。mode 是 none/NOT_A_PAGE：
// Board 不是页面，没有可定位的 DOM。
func TestBoardPreviewReportsType(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, v := bdFixture(t, m)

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
	if design["type"] != artifacts.TypeBoard {
		t.Fatalf("design.type = %v, want %s（否则前端无法分流）", design["type"], artifacts.TypeBoard)
	}
	if design["mode"] != "none" {
		t.Fatalf("design.mode = %v，Board 不该进 HTML 设计模式", design["mode"])
	}
	if design["reason"] != "NOT_A_PAGE" {
		t.Fatalf("design.reason = %v，want NOT_A_PAGE", design["reason"])
	}
}

// ——————————————————————————————— apply ———————————————————————————————
//
// Phase 4 的结构化编辑：ops 进、新版本出。这里要钉住的是 **apply 与 save 共享同一套
// 安全语义**（读序、CAS、原子写、回滚、发布、事件），而不是它自己发明了一套：
//  ① 有 op 生效 → 新版本 + 磁盘更新 + 旧版本仍可回看；
//  ② base_version 过期 → VERSION_CONFLICT + current_version，磁盘一个字节都不动；
//  ③ 一条都没生效 → BAD_REQUEST（带 skipped 原因），不写盘、不发布；
//  ④ 坏 op 只跳过那一条，好的一条照常进新版本；
//  ⑤ 发布失败 → 回滚旧字节（与 save 同一条 rollback）；
//  ⑥ 非 Board / 入口不是 board.json / 这一版文档本身坏了 → 各自的码，且不写盘。

// bdApplyDocJSON apply 用例的起点文档：两个 card 节点 + 一条 n1→n2 的连线。
func bdApplyDocJSON(title string) string {
	return `{"schema":1,"title":"` + title + `","nodes":[` +
		`{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":200,"h":120},"title":"卡片一"},` +
		`{"id":"n2","kind":"card","frame":{"x":300,"y":0,"w":200,"h":120},"title":"卡片二"}],` +
		`"edges":[{"id":"e1","from":"n1","to":"n2"}]}`
}

// bdApplyFixture 发布一份 v1（两个节点 + 一条连线）。
func bdApplyFixture(t *testing.T, m *manager) (string, artifacts.Artifact) {
	t.Helper()
	root := artifactTestRoot(t)
	ws := t.TempDir()
	writeArtifactFile(t, root, "bd/board.json", bdApplyDocJSON("v1"))
	a, _ := bdPublish(t, m, ws, "bd/board.json", "Board")
	return ws, a
}

// bdLatest 版本库里的 latest（断言"有没有产生新版本"）。
func bdLatest(t *testing.T, m *manager, ws string, id artifacts.ArtifactID) int {
	t.Helper()
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	cur, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return cur.Latest
}

// bdDiskDoc 读磁盘上的 board.json（结构断言用；标题断言走 bdDiskTitle）。
func bdDiskDoc(t *testing.T, ws string) artifacts.BoardDoc {
	t.Helper()
	root := artifactTestRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "bd", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘 board.json 失败: %v", err)
	}
	var doc artifacts.BoardDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("磁盘 board.json 不是 BoardDoc: %v", err)
	}
	return doc
}

// bdMoveOp move_node 的 map 形状（与 stdin 解析后的 payload 一致）。
func bdMoveOp(id string, x, y float64) map[string]any {
	return map[string]any{"op": "move_node", "node_id": id, "frame": map[string]any{"x": x, "y": y}}
}

func TestBoardApplyPublishesNewVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a := bdApplyFixture(t, m)

	// 手工 dispatch：事件与 command_response 在同一个 Take 里，artifactCall 会把整段
	// 读掉，于是永远看不到 artifact_published（与 save 的用例同一个理由）。
	m.dispatch(cmd(7, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1,
		"ops": []any{
			bdMoveOp("n1", 40, 60),
			map[string]any{"op": "set_board_title", "title": "排好了"},
			map[string]any{"op": "connect", "from": "n2", "to": "n1", "label": "回边"},
		},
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
	data := artifactRespData(t, resp)
	if n, _ := data["version"].(float64); int(n) != 2 {
		t.Fatalf("apply 后应 v2: %v", data)
	}
	if id, _ := data["versionId"].(string); id == "" {
		t.Fatalf("apply 必须回 versionId: %v", data)
	}
	if data["entry"] != "bd/board.json" {
		t.Fatalf("entry = %v", data["entry"])
	}
	if n, _ := data["applied"].(float64); int(n) != 3 {
		t.Fatalf("applied = %v, want 3", data["applied"])
	}
	if skipped, _ := data["skipped"].([]any); len(skipped) != 0 {
		t.Fatalf("合法 op 不该被跳过: %v", data["skipped"])
	}
	if n, _ := data["based_on_version"].(float64); int(n) != 1 {
		t.Fatalf("based_on_version = %v, want 1（op 是相对哪一版算的）", data["based_on_version"])
	}
	// 事件与 publish/save 同形：其他窗口的卡片据此刷版本号。
	if ev == nil {
		t.Fatal("apply 成功没有发 artifact_published 事件")
	}
	if ev["artifact_id"] != string(a.ID) {
		t.Fatalf("事件 artifact_id = %v", ev["artifact_id"])
	}
	if n, _ := ev["version"].(float64); int(n) != 2 {
		t.Fatalf("事件 version = %v, want 2", ev["version"])
	}

	// 磁盘：frame 改了、标题改了、连线加上了。
	disk := bdDiskDoc(t, ws)
	if disk.Title != "排好了" {
		t.Fatalf("磁盘 title = %q", disk.Title)
	}
	if len(disk.Nodes) != 2 || disk.Nodes[0].Frame.X != 40 || disk.Nodes[0].Frame.Y != 60 {
		t.Fatalf("磁盘节点 frame 没更新: %+v", disk.Nodes)
	}
	if len(disk.Edges) != 2 || disk.Edges[1].ID != "e2" {
		t.Fatalf("连线没加上（应自动分配 e2）: %+v", disk.Edges)
	}

	// 版本不可变：v1 仍是原样，v2 是 apply 之后的样子。
	v1 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 1,
	}))
	if doc, _ := v1["board"].(map[string]any); doc["title"] != "v1" {
		t.Fatalf("v1 被改了: %v", doc["title"])
	}
	v2 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if doc, _ := v2["board"].(map[string]any); doc["title"] != "排好了" {
		t.Fatalf("latest title = %v, want 排好了", doc["title"])
	}
}

// base_version 过期 → VERSION_CONFLICT + current_version；磁盘与新版本都不动。
func TestBoardApplyBaseVersionConflict(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a := bdApplyFixture(t, m)

	// 先让 latest 变成 v2。
	first := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1,
		"ops": []any{bdMoveOp("n1", 10, 10)},
	}))
	if n, _ := first["version"].(float64); int(n) != 2 {
		t.Fatalf("第一次 apply 应 v2: %v", first)
	}

	r := artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1,
		"ops": []any{bdMoveOp("n1", 999, 999)},
	})
	if artifactCode(r) != "VERSION_CONFLICT" {
		t.Fatalf("过期 base_version 应 VERSION_CONFLICT: %v", r)
	}
	data, _ := r["data"].(map[string]any)
	if n, _ := data["current_version"].(float64); int(n) != 2 {
		t.Fatalf("VERSION_CONFLICT 必须回 current_version=2: %v", r["data"])
	}
	if x := bdDiskDoc(t, ws).Nodes[0].Frame.X; x != 10 {
		t.Fatalf("冲突时不许改磁盘：x = %v, want 10", x)
	}
	if latest := bdLatest(t, m, ws, a.ID); latest != 2 {
		t.Fatalf("冲突不许产生新版本：latest = %d", latest)
	}
}

// 一条都没生效 → BAD_REQUEST，message 带原因、data.skipped 带全量，磁盘与版本都不动。
func TestBoardApplyAllOpsSkipped(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a := bdApplyFixture(t, m)

	r := artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws, "id": string(a.ID),
		"ops": []any{
			map[string]any{"op": "remove_node", "node_id": "zz"},
			map[string]any{"op": "disconnect", "edge_id": "zz"},
		},
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("全部被跳过应 BAD_REQUEST: %v", r)
	}
	msg, _ := r["error"].(string)
	if !strings.Contains(msg, "没有一条 op 生效") || !strings.Contains(msg, "不存在") {
		t.Fatalf("错误串应说明原因: %q", msg)
	}
	data, _ := r["data"].(map[string]any)
	skipped, _ := data["skipped"].([]any)
	if len(skipped) != 2 {
		t.Fatalf("data.skipped 应带全量原因: %v", data)
	}
	if n, _ := data["applied"].(float64); int(n) != 0 {
		t.Fatalf("applied = %v, want 0", data["applied"])
	}
	if title := bdDiskTitle(t, ws); title != "v1" {
		t.Fatalf("全部跳过时不许写盘：title = %q", title)
	}
	if latest := bdLatest(t, m, ws, a.ID); latest != 1 {
		t.Fatalf("全部跳过时不许发布：latest = %d", latest)
	}
}

// 坏 op 只跳过那一条：好的一条照常进新版本，skipped 里带序号与原因。
func TestBoardApplySkipsBadOpKeepsGood(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a := bdApplyFixture(t, m)

	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws, "id": string(a.ID),
		"ops": []any{
			bdMoveOp("n1", 77, 88),
			map[string]any{"op": "move_node", "node_id": "zz", "frame": map[string]any{"x": 1}},
			map[string]any{"op": "teleport_node", "node_id": "n2"},
		},
	}))
	if n, _ := data["applied"].(float64); int(n) != 1 {
		t.Fatalf("applied = %v, want 1", data["applied"])
	}
	skipped, _ := data["skipped"].([]any)
	if len(skipped) != 2 {
		t.Fatalf("skipped = %v，want 2 条", data["skipped"])
	}
	first, _ := skipped[0].(string)
	if !strings.HasPrefix(first, "ops[1] move_node:") {
		t.Fatalf("skipped[0] 应带序号与 op 名: %q", first)
	}
	if n, _ := data["version"].(float64); int(n) != 2 {
		t.Fatalf("version = %v, want 2", data["version"])
	}
	if x := bdDiskDoc(t, ws).Nodes[0].Frame.X; x != 77 {
		t.Fatalf("好 op 没生效：x = %v", x)
	}
}

// 发布失败（闭包超限）→ 回滚旧字节、不产生新版本（与 save 同一条 rollback）。
func TestBoardApplyRollsBackWhenPublishFails(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a := bdApplyFixture(t, m)

	// 闭包上限 200 个文件：塞满之后发布必然失败。
	dir := filepath.Join(root, "bd")
	for i := 0; i < 210; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d.txt", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws, "id": string(a.ID),
		"ops": []any{bdMoveOp("n1", 123, 456)},
	})
	if artifactCode(r) != "TOO_LARGE" {
		t.Fatalf("闭包超限应 TOO_LARGE: %v", r)
	}
	if x := bdDiskDoc(t, ws).Nodes[0].Frame.X; x != 0 {
		t.Fatalf("发布失败必须回滚旧字节：x = %v, want 0", x)
	}
	if latest := bdLatest(t, m, ws, a.ID); latest != 1 {
		t.Fatalf("发布失败不许产生新版本：latest = %d", latest)
	}
}

// ops 的形状错误 = 请求错误（BAD_REQUEST），不写盘。
func TestBoardApplyRejectsBadOpsShape(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a := bdApplyFixture(t, m)

	cases := []struct {
		name string
		ops  any
		want string
	}{
		{"ops 缺失", nil, "ops 为空"},
		{"ops 不是数组", "画布", "必须是 BoardOp 数组"},
		{"ops 空数组", []any{}, "ops 为空"},
		{"字段名拼错", []any{map[string]any{"op": "move_node", "node_id": "n1", "fram": map[string]any{"x": 1}}}, "形状不合法"},
		{"node 未知字段", []any{map[string]any{"op": "add_node", "node": map[string]any{
			"kind": "card", "frame": map[string]any{"x": 0, "y": 0, "w": 1, "h": 1}, "zzz": 1,
		}}}, "形状不合法"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := map[string]any{"workspace": ws, "id": string(a.ID)}
			if tc.ops != nil {
				body["ops"] = tc.ops
			}
			r := artifactCall(t, m, buf, "artifact_cmd_board_apply", body)
			if artifactCode(r) != "BAD_REQUEST" {
				t.Fatalf("%s 应 BAD_REQUEST: %v", tc.name, r)
			}
			if msg, _ := r["error"].(string); !strings.Contains(msg, tc.want) {
				t.Fatalf("错误串应含 %q: %v", tc.want, r["error"])
			}
		})
	}
	if x := bdDiskDoc(t, ws).Nodes[0].Frame.X; x != 0 {
		t.Fatalf("请求被拒时不许写盘：x = %v", x)
	}
	if latest := bdLatest(t, m, ws, a.ID); latest != 1 {
		t.Fatalf("请求被拒时不许发布：latest = %d", latest)
	}
}

// 非 Board 产物 / 入口不是 board.json / 这一版文档本身坏了：各自的码，且都不写盘。
func TestBoardApplyRejectsWrongTarget(t *testing.T) {
	m, buf := artifactTestManager(t)

	// ① html 产物：文档合法也不能往它目录里塞 board.json。
	ws, root := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "landing/index.html",
	}))
	r := artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws, "id": pub["artifact_id"],
		"ops": []any{map[string]any{"op": "set_board_title", "title": "x"}},
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("非 Board 产物应 BAD_REQUEST: %v", r)
	}
	if _, err := os.Stat(filepath.Join(root, "landing", "board.json")); err == nil {
		t.Fatal("拒绝之后不许留下 board.json")
	}

	// ② type=board 但入口不是 board.json（声明入口 ≠ 文档入口，只能重新发布）。
	ws2, _ := bdApplyFixture(t, m)
	root2 := artifactTestRoot(t)
	writeArtifactFile(t, root2, "misentry/index.html", "<h1>不是 Board</h1>")
	mis, _ := bdPublish(t, m, ws2, "misentry/index.html", "错入口")
	r = artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws2, "id": string(mis.ID),
		"ops": []any{map[string]any{"op": "set_board_title", "title": "x"}},
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("入口不是 board.json 应 BAD_REQUEST: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "入口不是 board.json") {
		t.Fatalf("错误串应指出入口名: %v", r["error"])
	}

	// ③ 版本库里的 board.json 本身不合法（bdPublish 不做校验，模拟手改坏的文件）：
	//    坏文档不参与 apply（fail closed），返回 BOARD_INVALID 而不是"改了一半"。
	ws3 := t.TempDir()
	writeArtifactFile(t, artifactTestRoot(t), "bd/board.json",
		`{"schema":1,"nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}}],"edges":[{"id":"e1","from":"n1","to":"zz"}]}`)
	bad, _ := bdPublish(t, m, ws3, "bd/board.json", "坏板")
	r = artifactCall(t, m, buf, "artifact_cmd_board_apply", map[string]any{
		"workspace": ws3, "id": string(bad.ID),
		"ops": []any{map[string]any{"op": "set_board_title", "title": "x"}},
	})
	if artifactCode(r) != "BOARD_INVALID" {
		t.Fatalf("坏 BoardDoc 应 BOARD_INVALID: %v", r)
	}
	// 坏文档本身是 v2（就是这一次 bdPublish 写进去的）；apply 不许在它上面再造一版。
	if latest := bdLatest(t, m, ws3, bad.ID); latest != bad.Latest {
		t.Fatalf("坏文档不许产生新版本：latest = %d, want %d", latest, bad.Latest)
	}
}

// ————————————————————————— P0-3：提案工具在 bridge 的工具面里 —————————————————————————
//
// Ask 的提案流只走 bridge 装配出来的 Agent 工具面：`board_propose` 没注册上时，
// 模型会退回 board_apply（真写盘）或什么都不做，而 tools/builtin 的测试照样全绿 ——
// 这里在**bridge 的装配点**再钉一次（同一条 NewArtifactTools 调用，与 main.go 一致）。
//
// 同时钉住两条边界：
//  1. 提案是只读的（ReadOnly/PlanSafe）：它不写盘、不发版本，藏起来只会让 plan 模式
//     看不到布局提案；
//  2. 参数表与 board_apply 完全一致：提案能过、应用被拒是模型最难自查的一类失败。
func TestBoardProposeRegisteredInBridgeToolset(t *testing.T) {
	root := t.TempDir()
	st, err := artifacts.Open(filepath.Join(root, ".artifacts"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	byName := map[string]tools.Tool{}
	for _, tl := range builtin.NewArtifactTools(builtin.ArtifactDeps{
		Root:    root,
		WSKey:   root,
		Store:   st,
		Session: func() string { return "s-1" },
	}) {
		byName[tl.Name()] = tl
	}
	prop := byName["board_propose"]
	if prop == nil {
		t.Fatal("board_propose 没进 bridge 的工具面（Ask 的提案流会退回直接写盘）")
	}
	if apply := byName["board_apply"]; apply == nil {
		t.Fatal("board_apply 不许被提案工具顶掉（显式直接应用还要用它）")
	} else if !reflect.DeepEqual(apply.Parameters(), prop.Parameters()) {
		t.Fatal("board_propose 与 board_apply 的参数表必须同源（同一组 op）")
	}
	ro, ok := prop.(interface{ ReadOnly() bool })
	if !ok || !ro.ReadOnly() {
		t.Fatal("board_propose 不写盘，必须声明 ReadOnly（plan 可见性靠它）")
	}
	ps, ok := prop.(interface{ PlanSafe() bool })
	if !ok || !ps.PlanSafe() {
		t.Fatal("board_propose 必须在 plan 模式可见（PlanSafe=true）")
	}
	if prop.CanParallel() {
		t.Fatal("同一个 Board 的提案必须串行")
	}
}

// ——————————————————————————— duplicate（P1-10） ———————————————————————————

// bdReadDiskDoc 读某个入口的磁盘文档（复制后要断言"新文件真的写在那"）。
func bdReadDiskDoc(t *testing.T, _, entry string) map[string]any {
	t.Helper()
	root := artifactTestRoot(t)
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(entry)))
	if err != nil {
		t.Fatalf("读磁盘 %s 失败: %v", entry, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("磁盘 %s 不是 JSON: %v", entry, err)
	}
	return doc
}

// 成功：新产物 / 新入口 / 同节点数；原件一个字节都不动。
func TestBoardDuplicateCreatesNewArtifact(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m)

	got := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_duplicate", map[string]any{
		"workspace": ws,
		"id":        string(a.ID),
		"board":     bdDocMap(t, "副本标题"),
		"title":     "Board 副本",
	}))
	newID, _ := got["id"].(string)
	entry, _ := got["entry"].(string)
	if newID == "" || newID == string(a.ID) {
		t.Fatalf("复制必须产生新 artifact id: %v", got)
	}
	if entry != "bd-copy/board.json" {
		t.Fatalf("新入口 = %q, want bd-copy/board.json", entry)
	}
	if n, _ := got["version"].(float64); int(n) != 1 {
		t.Fatalf("新产物应是 v1: %v", got)
	}
	if title, _ := got["title"].(string); title != "Board 副本" {
		t.Fatalf("回执标题 = %q", title)
	}

	// 版本库里读回副本：文档是 payload 那份（含未保存的本地编辑），节点数与原件一致。
	g := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": newID,
	}))
	if g["entry"] != entry {
		t.Fatalf("get 回执入口 = %v, want %s", g["entry"], entry)
	}
	board, _ := g["board"].(map[string]any)
	if board["title"] != "副本标题" {
		t.Fatalf("副本标题 = %v（payload.board 应原样落盘）", board["title"])
	}
	orig := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	origBoard, _ := orig["board"].(map[string]any)
	if origBoard["title"] != "v1" {
		t.Fatalf("原件标题被改了: %v", origBoard["title"])
	}
	if n, _ := orig["version"].(float64); int(n) != 1 {
		t.Fatalf("复制不许给原件发新版本: v%v", orig["version"])
	}
	if origNodes, _ := origBoard["nodes"].([]any); len(origNodes) != 1 {
		t.Fatalf("原件节点数 = %d", len(origNodes))
	}
	if nodes, _ := board["nodes"].([]any); len(nodes) != 1 {
		t.Fatalf("副本节点数 = %d, want 1", len(nodes))
	}
	// 磁盘上真有这份新文件。
	if disk := bdReadDiskDoc(t, ws, entry); disk["title"] != "副本标题" {
		t.Fatalf("磁盘副本标题 = %v", disk["title"])
	}
}

// 不带 board：读 Latest 版本快照复制（脚本/工具路径）。
func TestBoardDuplicateFromLatestSnapshot(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m)
	got := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_duplicate", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	g := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": got["id"].(string),
	}))
	board, _ := g["board"].(map[string]any)
	if board["title"] != "v1" {
		t.Fatalf("没给 board 时应复制 Latest 快照（title=v1），实际 %v", board["title"])
	}
	if title, _ := got["title"].(string); title != "Board copy" {
		t.Fatalf("缺省标题 = %q, want %q", title, "Board copy")
	}
}

// 非法文档：BAD_REQUEST，且不留下"没发布过的 board.json"。
func TestBoardDuplicateRejectsInvalidDoc(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)
	r := artifactCall(t, m, buf, "artifact_cmd_board_duplicate", map[string]any{
		"workspace": ws,
		"id":        string(a.ID),
		"board":     map[string]any{"schema": 1, "title": "坏", "nodes": "不是数组"},
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("非法文档应 BAD_REQUEST: %v", r)
	}
	if _, err := os.Stat(filepath.Join(root, "bd-copy")); !os.IsNotExist(err) {
		t.Fatalf("失败不许留下新目录（err=%v）", err)
	}
}

// 自动改名：目标目录已被磁盘文件占用 → 退到 -copy-2，不覆盖、不报错。
func TestBoardDuplicateAutoSuffixOnDiskConflict(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)
	writeArtifactFile(t, root, "bd-copy/board.json", bdDocJSON("别人的文件"))
	got := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_duplicate", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if entry, _ := got["entry"].(string); entry != "bd-copy-2/board.json" {
		t.Fatalf("入口 = %q, want bd-copy-2/board.json", entry)
	}
	if disk := bdReadDiskDoc(t, ws, "bd-copy/board.json"); disk["title"] != "别人的文件" {
		t.Fatalf("既有文件被覆盖了: %v", disk["title"])
	}
}

// 显式 entry 冲突：ENTRY_CONFLICT（明确错误，不静默改名 —— 用户点名了位置）。
func TestBoardDuplicateExplicitEntryConflict(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)
	writeArtifactFile(t, root, "taken/board.json", bdDocJSON("占用"))
	r := artifactCall(t, m, buf, "artifact_cmd_board_duplicate", map[string]any{
		"workspace": ws, "id": string(a.ID), "entry": "taken/board.json",
	})
	if artifactCode(r) != "ENTRY_CONFLICT" {
		t.Fatalf("显式入口冲突应 ENTRY_CONFLICT: %v", r)
	}
	if disk := bdReadDiskDoc(t, ws, "taken/board.json"); disk["title"] != "占用" {
		t.Fatalf("冲突时不许覆盖: %v", disk["title"])
	}

	// 入口不是 board.json（或不是合法全局 entry）：BAD_REQUEST。
	bad := artifactCall(t, m, buf, "artifact_cmd_board_duplicate", map[string]any{
		"workspace": ws, "id": string(a.ID), "entry": "reports/other.json",
	})
	if artifactCode(bad) != "BAD_REQUEST" {
		t.Fatalf("非 board.json 的入口应 BAD_REQUEST: %v", bad)
	}
}

// 候选顺序是纯函数：目录名稳定、递增，测试与用户预期一致。
func TestBoardCopyEntryCandidates(t *testing.T) {
	got := boardCopyEntryCandidates("demo/board.json", 3)
	want := []string{
		"demo-copy/board.json",
		"demo-copy-2/board.json",
		"demo-copy-3/board.json",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候选 = %v, want %v", got, want)
	}
	// 源入口直接在全局根下（旧数据的单层 board.json）：副本也放在这一层。
	root := boardCopyEntryCandidates("board.json", 2)
	if root[0] != "board-copy/board.json" {
		t.Fatalf("根层候选 = %v", root)
	}
}

// ————————————————————————————— 新建画布（多画布 MVP） —————————————————————————————

// bdCreateCall 发 board_create 并同时收下响应与 artifact_published 事件。
//
// 不走 artifactCall：它用 lastResp 读响应时会清空 buffer，事件就永远看不到了
// （与 save/apply 的用例同一个理由）。
func bdCreateCall(t *testing.T, m *manager, buf *syncBuf, id int, payload map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	m.dispatch(cmd(id, "artifact_cmd_board_create", payload))
	var resp, ev map[string]any
	for _, l := range readLines(buf) {
		switch l["event_type"] {
		case "command_response":
			resp = l
		case "artifact_published":
			ev = l
		}
	}
	if resp == nil {
		t.Fatal("board_create 没有响应")
	}
	return resp, ev
}

// bdCanon JSON 规范化（键序无关）：比较"读回来的是不是同一份文档"。
func bdCanon(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	return b
}

// 空白画布：合法空板落盘（字节就是常量本身）、v1、标题缺省 Board、事件带 id 与 artifact_id。
func TestBoardCreateBlank(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()

	resp, ev := bdCreateCall(t, m, buf, 11, map[string]any{"workspace": ws, "session_id": "s-1"})
	got := artifactRespData(t, resp)
	id, _ := got["id"].(string)
	if id == "" {
		t.Fatalf("回执缺 id: %v", got)
	}
	if got["entry"] != "board/board.json" {
		t.Fatalf("空白画布入口 = %v, want board/board.json", got["entry"])
	}
	if got["title"] != "Board" {
		t.Fatalf("缺省标题 = %v, want Board", got["title"])
	}
	if n, _ := got["version"].(float64); int(n) != 1 {
		t.Fatalf("新画布应是 v1: %v", got)
	}
	if vid, _ := got["versionId"].(string); vid == "" {
		t.Fatalf("回执缺 versionId: %v", got)
	}

	// 磁盘字节 = 空板常量（不重编码、不加字段）。
	disk, err := os.ReadFile(filepath.Join(root, "board", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘 board.json 失败: %v", err)
	}
	// 空白板直接写当前 schema（统一写最新，计划 §2.10）：新建的板不该一出生就是"旧板"。
	// 带 payload 的 create/duplicate 仍按调用方字节原样落盘（导入契约），下一次 save 升 3。
	if string(disk) != `{"schema":3,"nodes":[]}` {
		t.Fatalf("空白画布磁盘字节 = %s", disk)
	}

	// 事件：id 与 artifact_id 都要有（渲染层两条读法），版本与回执一致。
	if ev == nil {
		t.Fatal("新建画布没有发 artifact_published")
	}
	if ev["id"] != id || ev["artifact_id"] != id {
		t.Fatalf("事件 id/artifact_id = %v/%v, want %s", ev["id"], ev["artifact_id"], id)
	}
	if ev["workspace"] != ws || ev["session_id"] != "s-1" {
		t.Fatalf("事件 workspace/session_id 不对: %v", ev)
	}
	if n, _ := ev["version"].(float64); int(n) != 1 {
		t.Fatalf("事件 version = %v", ev["version"])
	}

	// get 读回同一份文档（空 nodes 而不是 null —— 前端拿到 null 会崩在 nodes.map）。
	g := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": id,
	}))
	if g["entry"] != "board/board.json" {
		t.Fatalf("get 入口 = %v", g["entry"])
	}
	board, _ := g["board"].(map[string]any)
	if !bytes.Equal(bdCanon(t, board), []byte(`{"nodes":[],"schema":3}`)) {
		t.Fatalf("get 文档 = %s", bdCanon(t, board))
	}
	if up, _ := g["schemaUpgraded"].(bool); up {
		t.Fatalf("刚写出的当前 schema 板不该报 schemaUpgraded: %v", g)
	}
}

// 带 artifact 节点的画布（"画布模式"）：节点原样进版本库，get 读回逐字节一致。
func TestBoardCreateWithArtifactNode(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()
	doc := map[string]any{
		"schema": 1,
		"title":  "落地页 · 画布",
		"nodes": []any{map[string]any{
			"id":    "n_abc123_x1",
			"kind":  "artifact",
			"frame": map[string]any{"x": 80, "y": 80, "w": 520, "h": 360},
			"artifact": map[string]any{
				"artifactId": "art_0123456789abcdef",
				"version":    3,
				"entry":      "landing/index.html",
				"display":    "snapshot",
			},
		}},
		"edges": []any{},
	}

	resp, _ := bdCreateCall(t, m, buf, 12, map[string]any{
		"workspace": ws, "title": "落地页 · 画布", "board": doc,
	})
	got := artifactRespData(t, resp)
	id, _ := got["id"].(string)
	if id == "" || got["title"] != "落地页 · 画布" {
		t.Fatalf("回执不对: %v", got)
	}

	// 磁盘 = 请求里那份字节（map 经 bridge 一次 Marshal，键序是 Go 的排序）。
	disk, err := os.ReadFile(filepath.Join(root, "board", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘失败: %v", err)
	}
	if !bytes.Equal(disk, bdCanon(t, doc)) {
		t.Fatalf("磁盘文档与请求不一致:\n%s\nvs\n%s", disk, bdCanon(t, doc))
	}

	g := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": id,
	}))
	board, _ := g["board"].(map[string]any)
	if !bytes.Equal(bdCanon(t, board), bdCanon(t, doc)) {
		t.Fatalf("get 读回的文档与写入的不一致:\n%s\nvs\n%s", bdCanon(t, board), bdCanon(t, doc))
	}
}

// 标题：给了就用它（产物列表里显示的是 artifact 标题，不是文档标题）。
func TestBoardCreateTitle(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	resp, _ := bdCreateCall(t, m, buf, 13, map[string]any{"workspace": ws, "title": "评审 · 画布"})
	got := artifactRespData(t, resp)
	if got["title"] != "评审 · 画布" {
		t.Fatalf("标题 = %v", got["title"])
	}
	list := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws}))
	items, _ := list["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("列表条目数 = %d, want 1", len(items))
	}
	item, _ := items[0].(map[string]any)
	if item["title"] != "评审 · 画布" || item["type"] != "board" {
		t.Fatalf("列表条目不对: %v", item)
	}
}

// 第二次新建必须换目录：board → board-2 → board-3；磁盘上已有的文件也算占用。
func TestBoardCreateUniqueEntry(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()

	first := artifactRespData(t, mustCreate(t, m, buf, 14, ws))
	second := artifactRespData(t, mustCreate(t, m, buf, 15, ws))
	if first["entry"] != "board/board.json" || second["entry"] != "board-2/board.json" {
		t.Fatalf("入口序列 = %v / %v", first["entry"], second["entry"])
	}
	if first["id"] == second["id"] {
		t.Fatalf("两次新建必须是两个产物: %v", first["id"])
	}
	if _, err := os.Stat(filepath.Join(root, "board", "board.json")); err != nil {
		t.Fatalf("第一块画布的 board.json 不见了: %v", err)
	}

	// 磁盘上有一个没发布过的 board.json（别人的本地草稿）：不许覆盖，退到 board-3。
	writeArtifactFile(t, root, "board-3/board.json", bdDocJSON("别人的草稿"))
	ws2 := t.TempDir()
	got := artifactRespData(t, mustCreate(t, m, buf, 16, ws2))
	if got["entry"] != "board-4/board.json" {
		t.Fatalf("入口 = %v, want board-4/board.json（board / board-2 已发布，board-3 是别人的草稿）", got["entry"])
	}
	if disk := bdReadDiskDoc(t, ws2, "board-3/board.json"); disk["title"] != "别人的草稿" {
		t.Fatalf("既有草稿被覆盖了: %v", disk["title"])
	}
}

// mustCreate 发一次空白画布新建并返回响应（成功与否由调用方断言）。
func mustCreate(t *testing.T, m *manager, buf *syncBuf, id int, ws string) map[string]any {
	t.Helper()
	resp, _ := bdCreateCall(t, m, buf, id, map[string]any{"workspace": ws})
	return resp
}

// 非法文档：BAD_REQUEST，且不写文件、不发布（列表里不能多出一张空卡片）。
func TestBoardCreateRejectsInvalidBoard(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()

	for name, doc := range map[string]any{
		"nodes 不是数组": map[string]any{"schema": 1, "title": "坏", "nodes": "不是数组"},
		"缺 schema":   map[string]any{"nodes": []any{}},
		"坏节点": map[string]any{"schema": 1, "nodes": []any{map[string]any{
			"id": "n1", "kind": "artifact", "frame": map[string]any{"x": 0, "y": 0, "w": 0, "h": 0},
		}}},
	} {
		resp, ev := bdCreateCall(t, m, buf, 17, map[string]any{"workspace": ws, "board": doc})
		if resp["ok"] == true {
			t.Fatalf("%s: 坏文档不该成功: %v", name, resp)
		}
		if artifactCode(resp) != "BAD_REQUEST" {
			t.Fatalf("%s: 错误码 = %v, want BAD_REQUEST", name, artifactCode(resp))
		}
		if ev != nil {
			t.Fatalf("%s: 失败不许发 artifact_published", name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "board")); !os.IsNotExist(err) {
		t.Fatalf("失败不许留下画布目录（err=%v）", err)
	}
	list := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws}))
	if list["total"] != float64(0) {
		t.Fatalf("失败不许发布版本: total=%v", list["total"])
	}
}

// 50 个候选全被磁盘文件占用：ENTRY_CONFLICT（明确报错，不静默写到别处）。
func TestBoardCreateEntryConflictWhenAllTaken(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()
	for _, rel := range boardCreateEntryCandidates(50) {
		writeArtifactFile(t, root, rel, bdDocJSON("占用"))
	}
	resp, ev := bdCreateCall(t, m, buf, 18, map[string]any{"workspace": ws})
	if artifactCode(resp) != "ENTRY_CONFLICT" {
		t.Fatalf("全部占用应 ENTRY_CONFLICT: %v", resp)
	}
	if ev != nil {
		t.Fatal("冲突失败不许发 artifact_published")
	}
	list := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_list", map[string]any{"workspace": ws}))
	if list["total"] != float64(0) {
		t.Fatalf("冲突不许发布版本: total=%v", list["total"])
	}
}

// 候选顺序是纯函数：目录名稳定、递增。
func TestBoardCreateEntryCandidates(t *testing.T) {
	got := boardCreateEntryCandidates(3)
	want := []string{
		"board/board.json",
		"board-2/board.json",
		"board-3/board.json",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("候选 = %v, want %v", got, want)
	}
	if n := len(boardCreateEntryCandidates(0)); n != 1 {
		t.Fatalf("max<=0 时应至少一个候选，得到 %d", n)
	}
}

// —————————————————————— schema 1 ↔ 2（计划 §2.3 / §2.10 / §4.6.4） ——————————————————————

// bdSchema2Payload 一份用到了 schema 2 新字段的请求载荷（节点视口 + 标签 + 变体组）。
//
// version:0（跟随最新）也留在里面：升级/原样落盘都不能把它"补"成某个具体版本 ——
// 那会让节点从"永远看最新"悄悄退化成"钉在发布那一刻"。
func bdSchema2Payload(t *testing.T) map[string]any {
	t.Helper()
	const raw = `{"schema":2,"title":"schema2 板","nodes":[` +
		`{"id":"n1","kind":"artifact","frame":{"x":0,"y":0,"w":236,"h":3000},` +
		`"artifact":{"artifactId":"art_0123abcd","version":0,"entry":"landing/index.html",` +
		`"viewport":{"w":393,"h":852,"dpr":1,"fit":"responsive","capture":"full"},` +
		`"display":"snapshot","label":"暖色 · 卡片流"},` +
		`"variant":{"groupId":"vg1","style":"warm"}}],` +
		`"groups":[{"id":"vg1","title":"首页 · 风格","axis":"style","layout":{"mode":"row","gap":24},` +
		`"members":["n1"]}],"edges":[]}`
	var v map[string]any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("schema 2 载荷不是 JSON: %v", err)
	}
	return v
}

// bdSchema3Payload 与 bdSchema2Payload 逐字段相同、只把 schema 改成 3（当前版本）。
//
// 为什么需要两份：schema 2 那份用来验"旧板保存时升级"，这份用来验"当前版本原样落盘"。
// 两者只差一个数字 —— 正是"统一写最新"要区分的两条路径。
func bdSchema3Payload(t *testing.T) map[string]any {
	t.Helper()
	v := bdSchema2Payload(t)
	v["schema"] = 3
	return v
}

// bdVersionSchema 读一个版本快照里 board.json 的 schema（断言"发布进去的是第几版形状"）。
func bdVersionSchema(t *testing.T, m *manager, ws string, id artifacts.ArtifactID, version int) int {
	t.Helper()
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatalf("打开版本库失败: %v", err)
	}
	b, rerr := st.ReadVersionFile(id, version, "bd/board.json")
	if rerr != nil {
		t.Fatalf("读版本快照失败: %v", rerr)
	}
	schema, serr := artifacts.BoardDocSchema(b)
	if serr != nil {
		t.Fatalf("版本快照里的 board.json 不合法: %v", serr)
	}
	return schema
}

// TestBoardGetSchemaUpgraded get 回执带 schemaUpgraded：**比当前 schema 旧就是 true**
// （schema 1 与 2 都算旧板，下次保存升 3），当前版本 = false。而且**读到的字节原样回给
// 前端**（不偷偷升级再返回）。
//
// 判据刻意用 `< BoardSchema` 而不是 `== 1`：schema 2 板同样是"旧板，下次保存升 3"，
// 前端那条提示（bd.schemaUpgraded）对 2 沉默会让界面自相矛盾（1 提示、2 不提示）。
func TestBoardGetSchemaUpgraded(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m) // v1 是 schema 1

	g1 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if up, ok := g1["schemaUpgraded"].(bool); !ok || !up {
		t.Fatalf("schema 1 板必须回 schemaUpgraded=true: %v", g1)
	}
	doc1, _ := g1["board"].(map[string]any)
	if n, _ := doc1["schema"].(float64); int(n) != 1 {
		t.Fatalf("get 必须回版本里的原样字节（schema=1），实际 %v", doc1["schema"])
	}

	// 存一份 schema 2 → 落盘被升成 3，下一次 get 是 3、schemaUpgraded=false。
	if saved := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": bdSchema2Payload(t),
	})); saved["version"] == nil {
		t.Fatalf("保存 schema 2 文档失败: %v", saved)
	}
	g2 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	}))
	if up, _ := g2["schemaUpgraded"].(bool); up {
		t.Fatalf("已经是当前 schema 的板不该回 schemaUpgraded=true: %v", g2)
	}
	doc2, _ := g2["board"].(map[string]any)
	if n, _ := doc2["schema"].(float64); int(n) != artifacts.BoardSchema {
		t.Fatalf("board.schema = %v，want %d（保存时升级）", doc2["schema"], artifacts.BoardSchema)
	}

	// 版本库里直接躺着一份 schema 2（没经过 save）：get 原样回 2，但 schemaUpgraded=true。
	ws2 := t.TempDir()
	writeArtifactFile(t, artifactTestRoot(t), "bd2/board.json", `{"schema":2,"nodes":[]}`)
	a2, _ := bdPublish(t, m, ws2, "bd2/board.json", "schema2 板")
	g3 := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws2, "id": string(a2.ID),
	}))
	if up, _ := g3["schemaUpgraded"].(bool); !up {
		t.Fatalf("schema 2 板必须回 schemaUpgraded=true（旧板，下次保存升 3）: %v", g3)
	}
	doc3, _ := g3["board"].(map[string]any)
	if n, _ := doc3["schema"].(float64); int(n) != 2 {
		t.Fatalf("get 必须回原样字节（schema=2），实际 %v", doc3["schema"])
	}
}

// TestBoardSaveWritesSchema2 schema 1 请求保存后：磁盘与**版本快照**都是当前 schema（3），
// 内容不变（title / 节点 / version:0 全部原样），base_version CAS 语义不变。
//
// 这是"读旧写新"的落点：前端（或老客户端）交 schema 1 也能保存，我们只把 schema 这个
// 数字升到当前版本 —— 否则每份旧板都会在下一次保存后继续是 1，"统一写最新"永远到不了。
func TestBoardSaveWritesSchema2(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)

	// schema 1 + version:0（跟随最新）一起保存：升级不能把 0 变成别的数字。
	const schema1 = `{"schema":1,"title":"升级板","nodes":[{"id":"n1","kind":"artifact",` +
		`"frame":{"x":0,"y":0,"w":200,"h":120},` +
		`"artifact":{"artifactId":"art_0123abcd","version":0,"entry":"landing/index.html"}}],"edges":[]}`
	var payload map[string]any
	if err := json.Unmarshal([]byte(schema1), &payload); err != nil {
		t.Fatal(err)
	}
	saved := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": payload,
	}))
	if n, _ := saved["version"].(float64); int(n) != 2 {
		t.Fatalf("保存应当成功并发布 v2（CAS 不受升级影响）: %v", saved)
	}

	// 磁盘：当前 schema，内容不变。
	disk, err := os.ReadFile(filepath.Join(root, "bd", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘失败: %v", err)
	}
	if schema, serr := artifacts.BoardDocSchema(disk); serr != nil || schema != artifacts.BoardSchema {
		t.Fatalf("磁盘 schema = %d, %v，want %d（统一写最新）:\n%s", schema, serr, artifacts.BoardSchema, disk)
	}
	doc := bdDiskDoc(t, ws)
	if doc.Title != "升级板" {
		t.Fatalf("升级不许改内容: title = %q", doc.Title)
	}
	ref := doc.Nodes[0].Artifact
	if ref == nil || ref.Version != 0 || ref.Entry != "landing/index.html" {
		t.Fatalf("升级不许改引用: %+v", ref)
	}

	// 版本快照：同样必须是当前 schema（否则"回看 v2"会拿到另一种形状）。
	if schema := bdVersionSchema(t, m, ws, a.ID, 2); schema != artifacts.BoardSchema {
		t.Fatalf("v2 快照 schema = %d，want %d", schema, artifacts.BoardSchema)
	}
}

// TestBoardSaveKeepsCurrentSchemaBytes 当前 schema（3）请求：落盘字节与请求**逐字节相同**
// （不重编码）。
//
// 为什么单独钉：get 的原样字节承诺只有在 save 也不重编码时才成立。重编码一次，用户的
// 一次小改动就会变成"整份文件都变了"的 diff，历史里再也看不出改了什么。
func TestBoardSaveKeepsCurrentSchemaBytes(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)

	payload := bdSchema3Payload(t)
	want := bdCanon(t, payload) // bridge 的 artifactDocBytes 也是 json.Marshal(map)
	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": payload,
	})
	if artifactCode(r) != "" {
		t.Fatalf("当前 schema 保存应当成功: %v", r)
	}
	disk, err := os.ReadFile(filepath.Join(root, "bd", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘失败: %v", err)
	}
	if !bytes.Equal(disk, want) {
		t.Fatalf("当前 schema 文档必须原样落盘（不重编码）:\n%s\nvs\n%s", disk, want)
	}
}

// TestBoardSaveUpgradesSchema2 schema 2 请求：落盘升成 3，**内容一字不差**。
//
// 与上面那条是一对：当前版本原样返回、旧版本重编码升级。少了这一条，"只把常量改成 3"
// 那种改法（升级分支把 doc.Schema=2 原样写回）会让这条测试红。
func TestBoardSaveUpgradesSchema2(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws, a, _ := bdFixture(t, m)

	payload := bdSchema2Payload(t)
	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": payload,
	})
	if artifactCode(r) != "" {
		t.Fatalf("schema 2 保存应当成功（旧板照存）: %v", r)
	}
	disk, err := os.ReadFile(filepath.Join(root, "bd", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘失败: %v", err)
	}
	if schema, serr := artifacts.BoardDocSchema(disk); serr != nil || schema != artifacts.BoardSchema {
		t.Fatalf("磁盘 schema = %d, %v，want %d（旧板保存要升级）:\n%s",
			schema, serr, artifacts.BoardSchema, disk)
	}
	// 内容零变化：升级只改 schema 这一个数字。
	//
	// 比较的是**解码后的文档**（bdDocJSON），不是原始字节：空数组与缺省在 JSON 里是两种
	// 写法、同一种语义（omitempty 会把 "edges":[] 省掉），逐字节比会误报。
	before, derr := artifacts.DecodeBoardDoc([]byte(bdCanon(t, payload)))
	if derr != nil {
		t.Fatalf("载荷解码失败: %v", derr)
	}
	after, derr := artifacts.DecodeBoardDoc(disk)
	if derr != nil {
		t.Fatalf("磁盘解码失败: %v", derr)
	}
	before.Schema, after.Schema = 0, 0
	bb, _ := json.Marshal(before)
	ab, _ := json.Marshal(after)
	if !bytes.Equal(bb, ab) {
		t.Fatalf("升级只能改 schema 这一个值\nbefore: %s\nafter:  %s", bb, ab)
	}
}

// TestBoardSaveRejectsSchemaNewer schema 比本进程新：BOARD_SCHEMA_NEWER，不产生新版本、
// 不动磁盘（**绝不降级写回** —— 那会把新版本的字段静默删掉）。
func TestBoardSaveRejectsSchemaNewer(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m)

	var payload map[string]any
	if err := json.Unmarshal([]byte(`{"schema":4,"nodes":[],"groups":[{"id":"vg1","members":[]}]}`), &payload); err != nil {
		t.Fatal(err)
	}
	r := artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(a.ID), "base_version": 1, "board": payload,
	})
	if artifactCode(r) != "BOARD_SCHEMA_NEWER" {
		t.Fatalf("schema 4 应回 BOARD_SCHEMA_NEWER: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "更新版本") {
		t.Fatalf("错误串应说明修法（升级客户端）: %v", r["error"])
	}
	if latest := bdLatest(t, m, ws, a.ID); latest != 1 {
		t.Fatalf("被拒的保存不许产生新版本: latest = %d", latest)
	}
	if schema := bdVersionSchema(t, m, ws, a.ID, 1); schema != artifacts.BoardSchemaLegacy {
		t.Fatalf("被拒的保存不许改磁盘: schema = %d", schema)
	}
}

// TestBoardGetRejectsSchemaNewer 版本库里躺着一份 schema 4 文档：get 回 BOARD_SCHEMA_NEWER
// （不是 BOARD_INVALID —— 前端据此提示"这块板由更新版本创建，请更新"）。
//
// 样例里带一条**合法**评论：如果先按 BOARD_INVALID 判（比如 schema 3 时代那份"只有 id 的
// 半截评论"），这里会被误报成坏文档 —— 用户要做的动作是升级客户端，不是改 JSON。
func TestBoardGetRejectsSchemaNewer(t *testing.T) {
	m, buf := artifactTestManager(t)
	root := artifactTestRoot(t)
	ws := t.TempDir()
	// 手改过的 / 新客户端写的文档：schema 4 里有本进程不认识的字段。
	writeArtifactFile(t, root, "bd/board.json",
		`{"schema":4,"nodes":[],"comments":[{"id":"c1","x":0,"y":0,"body":"新版本才有的字段","createdAt":1}]}`)
	a, _ := bdPublish(t, m, ws, "bd/board.json", "新板")

	r := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID),
	})
	if artifactCode(r) != "BOARD_SCHEMA_NEWER" {
		t.Fatalf("schema 4 应回 BOARD_SCHEMA_NEWER: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "board.schema = 4") {
		t.Fatalf("错误串应带上是第几版: %v", r["error"])
	}
}
