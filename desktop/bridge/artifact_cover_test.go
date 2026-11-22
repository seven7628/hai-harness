package main

// artifact_cover_test.go —— 封面的**写入**命令（§14.15.4 懒生成）。
//
// 这条命令是管理页"旧产物进页后自己长出封面"的最后一环：主进程截图 → 写进
// `<ws>/.artifacts/<id>/v<N>/cover.png` → 交给版本库记账。要钉住的三件事：
//   ① 封面真的进了版本库（CoverVersion/CoverHash 落 meta，读命令立刻能取到 dataUrl）；
//   ② 路径闸：只认那个版本的封面位，别处（工作区根、别的 id、别的扩展名）一律拒绝；
//      没有这道闸，这条命令就是"往任意路径写 png"的写原语；
//   ③ workspace 必填 —— 缺了它整条链在真实环境里**静默失败**（就是这次修的 bug：
//      electron 的 artifact:cover-data 没带 workspace，bridge 直接 BAD_REQUEST）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// writeCoverFile 把字节写到封面位（主进程的截图步骤就是"在这里写一张图"）。
func writeCoverFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestArtifactCoverPutWritesCoverAndHash(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := artifacts.ArtifactID(pub["artifact_id"].(string))
	png := append([]byte("\x89PNG\r\n\x1a\n"), []byte("lazy-cover-body")...)
	coverPath := filepath.Join(ws, ".artifacts", string(id), "v1", "cover.png")
	writeCoverFile(t, coverPath, png)

	// 手工 dispatch（而不是 artifactCall）：事件与 command_response 在同一个 Take 里，
	// 而 lastResp 会把整段读掉 —— 用 artifactCall 就永远看不到那条事件。
	m.dispatch(cmd(1, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": string(id), "version": 1, "path": coverPath,
	}))
	var resp, ev map[string]any
	for _, l := range readLines(buf) {
		switch l["event_type"] {
		case "command_response":
			resp = l
		case "artifact_cover_ready":
			ev = l
		}
	}
	put := artifactRespData(t, resp)
	hash, _ := put["hash"].(string)
	if len(hash) != 64 {
		t.Fatalf("hash 应该是 sha256 hex: %v", put["hash"])
	}
	if n, _ := put["bytes"].(float64); int(n) != len(png) {
		t.Fatalf("bytes = %v, want %d", put["bytes"], len(png))
	}

	// 元信息必须落库：卡片下一次 list 靠它判断"有封面了"。
	st, err := m.artifactStore(ws)
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	if a.CoverVersion != 1 || a.CoverHash != hash {
		t.Fatalf("封面元信息没落: %+v", a)
	}

	// 读命令立刻能取到同一张图（data URL 走的是同一条读路径）。
	got := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_cover", map[string]any{
		"workspace": ws, "id": string(id), "version": 1,
	}))
	if du, _ := got["dataUrl"].(string); !strings.HasPrefix(du, "data:image/png;base64,") {
		t.Fatalf("封面 data URL 不对: %s", du)
	}
	if got["hash"] != hash {
		t.Fatalf("读回的 hash 与写入不一致: %v vs %s", got["hash"], hash)
	}
	if v, _ := got["version"].(float64); int(v) != 1 {
		t.Fatalf("读回的 version = %v, want 1", got["version"])
	}

	// 事件：其他窗口的卡片据此就地换图（§7.2 artifact_cover_ready）。
	if ev == nil {
		t.Fatal("没有发出 artifact_cover_ready 事件")
	}
	if ev["id"] != string(id) || ev["hash"] != hash {
		t.Fatalf("cover_ready 事件形状不对: %v", ev)
	}
	if v, _ := ev["version"].(float64); int(v) != 1 {
		t.Fatalf("cover_ready 的 version = %v, want 1", ev["version"])
	}
}

func TestArtifactCoverPutRejectsBadPaths(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	png := append([]byte("\x89PNG\r\n\x1a\n"), []byte("body")...)

	// 工作区根（封面位之外）：拒绝。
	root := filepath.Join(ws, "cover.png")
	writeCoverFile(t, root, png)
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": id, "version": 1, "path": root,
	}); artifactCode(resp) != "ENTRY_OUTSIDE" {
		t.Fatalf("工作区根的路径应该 ENTRY_OUTSIDE: %v", resp)
	}

	// 另一个 id 的封面位：未知 id → NOT_FOUND（先判 id 再判路径，避免"存在性探测"）。
	other := filepath.Join(ws, ".artifacts", "art_deadbeef", "v1", "cover.png")
	writeCoverFile(t, other, png)
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": "art_deadbeef", "version": 1, "path": other,
	}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("未知 id 应该 NOT_FOUND: %v", resp)
	}

	// 不存在的版本：NOT_FOUND（版本号会写回 meta，指向不存在版本等于造一张永远待更新的封面）。
	ghost := filepath.Join(ws, ".artifacts", id, "v9", "cover.png")
	writeCoverFile(t, ghost, png)
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": id, "version": 9, "path": ghost,
	}); artifactCode(resp) != "NOT_FOUND" {
		t.Fatalf("不存在的版本应该 NOT_FOUND: %v", resp)
	}

	// 扩展名不在白名单：BAD_REQUEST（读侧只认图片，写侧不该先收下再让读侧报错）。
	gif := filepath.Join(ws, ".artifacts", id, "v1", "cover.gif")
	writeCoverFile(t, gif, png)
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": id, "version": 1, "path": gif,
	}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("cover.gif 应该 BAD_REQUEST: %v", resp)
	}

	// 相对路径：BAD_REQUEST（绝对路径是这道闸的前提，先钉住它）。
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": id, "version": 1, "path": ".artifacts/" + id + "/v1/cover.png",
	}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("相对路径应该 BAD_REQUEST: %v", resp)
	}

	// 空文件：BAD_REQUEST（PutCover 自己也会拒，但错误码应该是"这次参数不对"）。
	empty := filepath.Join(ws, ".artifacts", id, "v1", "cover.jpg")
	writeCoverFile(t, empty, nil)
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": id, "version": 1, "path": empty,
	}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("空封面应该 BAD_REQUEST: %v", resp)
	}
}

func TestArtifactCoverPutRequiresWorkspace(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	png := append([]byte("\x89PNG\r\n\x1a\n"), []byte("body")...)
	coverPath := filepath.Join(ws, ".artifacts", id, "v1", "cover.png")
	writeCoverFile(t, coverPath, png)

	// 缺 workspace：读/写两条都必须明确 BAD_REQUEST。
	// 这是本次故障的根因形状 —— 少了 workspace，命令在 bridge 侧直接失败，而前端
	// 只是"卡片一直没封面"，看不出是参数漏了。
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover", map[string]any{
		"id": id, "version": 1,
	}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("cover 缺 workspace 应该 BAD_REQUEST: %v", resp)
	}
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"id": id, "version": 1, "path": coverPath,
	}); artifactCode(resp) != "BAD_REQUEST" {
		t.Fatalf("cover_put 缺 workspace 应该 BAD_REQUEST: %v", resp)
	}
}

// TestArtifactCoverPutTooLarge 与读侧同一个 256KB 上限：写进来一张超大图，
// 读的时候只会得到 TOO_LARGE —— 在写入点拒绝，错误留在真正做错的那一步。
func TestArtifactCoverPutTooLarge(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html",
	}))
	id := pub["artifact_id"].(string)
	big := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, artifactCoverMaxBytes)...)
	coverPath := filepath.Join(ws, ".artifacts", id, "v1", "cover.png")
	writeCoverFile(t, coverPath, big)
	if resp := artifactCall(t, m, buf, "artifact_cmd_cover_put", map[string]any{
		"workspace": ws, "id": id, "version": 1, "path": coverPath,
	}); artifactCode(resp) != "TOO_LARGE" {
		t.Fatalf("超大封面应该 TOO_LARGE: %v", resp)
	}
}
