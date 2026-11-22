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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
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
	files, closure, cerr := artifacts.CollectClosure(ws, entry, artifacts.TypeBoard)
	if cerr != nil {
		t.Fatalf("收集闭包失败: %v", cerr)
	}
	a, v, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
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
	ws = t.TempDir()
	writeArtifactFile(t, ws, "artifacts/bd/board.json", bdDocJSON("v1"))
	a, v = bdPublish(t, m, ws, "artifacts/bd/board.json", "Board")
	return ws, a, v
}

// bdDiskTitle 读磁盘上的 board.json 标题（断言"写没写进去/回滚没回滚"）。
func bdDiskTitle(t *testing.T, ws string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ws, "artifacts", "bd", "board.json"))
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
	if got["entry"] != "artifacts/bd/board.json" {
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
	ws := artifactWorkspaceFixture(t) // artifacts/landing/index.html
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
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
	ws, a, _ := bdFixture(t, m)

	if r := artifactCall(t, m, buf, "artifact_cmd_board_get", map[string]any{
		"workspace": ws, "id": string(a.ID), "version": 9,
	}); artifactCode(r) != "VERSION_GONE" {
		t.Fatalf("不存在的版本应 VERSION_GONE: %v", r)
	}

	// 一个 type=board 但入口是 index.html 的产物：它的版本里没有 board.json。
	writeArtifactFile(t, ws, "artifacts/other/index.html", "<h1>不是 Board</h1>")
	other, _ := bdPublish(t, m, ws, "artifacts/other/index.html", "错标的 Board")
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
	ws := t.TempDir()
	// 重复 id：ValidateBoardDoc 必拒，但版本库本身不校验文档语义。
	writeArtifactFile(t, ws, "artifacts/bad/board.json",
		`{"schema":1,"nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}},`+
			`{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}}]}`)
	a, _ := bdPublish(t, m, ws, "artifacts/bad/board.json", "坏 Board")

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
	writeArtifactFile(t, ws, "artifacts/notjson/board.json", `{not json`)
	bad, _ := bdPublish(t, m, ws, "artifacts/notjson/board.json", "不是 JSON")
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
	if saved["entry"] != "artifacts/bd/board.json" {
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
	if _, err := os.Stat(filepath.Join(ws, "artifacts", "bd", "whiteboard.json")); err == nil {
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
	ws2 := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws2, "entry": "artifacts/landing/index.html",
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
	writeArtifactFile(t, ws, "artifacts/misentry/index.html", "<h1>不是 Board</h1>")
	mis, _ := bdPublish(t, m, ws, "artifacts/misentry/index.html", "错入口")
	r = artifactCall(t, m, buf, "artifact_cmd_board_save", map[string]any{
		"workspace": ws, "id": string(mis.ID), "board": bdDocMap(t, "v2"),
	})
	if artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("入口不是 board.json 应 BAD_REQUEST: %v", r)
	}
	if msg, _ := r["error"].(string); !strings.Contains(msg, "入口不是 board.json") {
		t.Fatalf("错误串应指出入口名: %v", r["error"])
	}
	if _, err := os.Stat(filepath.Join(ws, "artifacts", "misentry", "board.json")); err == nil {
		t.Fatal("入口名不对时不许写 board.json")
	}
}

// 路径安全：产物目录被换成指向工作区外的软链接 → ENTRY_OUTSIDE，且工作区外的文件不变。
func TestBoardSaveRejectsPathEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("软链接语义不同")
	}
	m, buf := artifactTestManager(t)
	ws, a, _ := bdFixture(t, m)

	outside := t.TempDir()
	if err := os.Rename(filepath.Join(ws, "artifacts", "bd"), filepath.Join(outside, "bd")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "bd"), filepath.Join(ws, "artifacts", "bd")); err != nil {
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
	ws, a, _ := bdFixture(t, m)

	// 闭包上限 200 个文件（artifacts/closure.go）：塞满之后发布必然失败。
	dir := filepath.Join(ws, "artifacts", "bd")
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
