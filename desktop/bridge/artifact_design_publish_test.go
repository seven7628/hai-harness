package main

// artifact_design_publish_test.go —— Design 发布链路的契约（D3-A Slice 1）。
//
// 三条"用户能看见"的性质：
//  1. 发布 design 产物时闭包是**递归产物根**（boards/ 与共用资源同版），入口在
//     产物根也一样 —— 少收一个文件的表现是画板打开后 CSS 404；
//  2. 版本 blob 带 data-nid、磁盘源码不带；改稿（design_apply）在**stamped** 版本上
//     仍然成立（基线要先无损去 stamp，否则每一块画板都 VERSION_CONFLICT）；
//  3. preview 的 design 对象带画板列表与 canvas=false，且同一版里点开第二块画板时
//     能力是 full/DESIGN_OK（不是"入口不是画板"的 reference）。

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

const designStudioEntry = "artifacts/studio/boards/home.html"

// designStudioFixture 一份两块板的 design 产物（入口页 + design.json + boards/）。
func designStudioFixture(t *testing.T) string {
	t.Helper()
	ws := t.TempDir()
	writeArtifactFile(t, ws, "artifacts/studio/index.html",
		"<!DOCTYPE html><html><body><div id=\"cover\">studio</div></body></html>")
	writeArtifactFile(t, ws, "artifacts/studio/design.json",
		`{"schema":1,"default_board":"home","boards":[{"id":"home","title":"Home"},{"id":"pricing","title":"Pricing"}]}`)
	writeArtifactFile(t, ws, "artifacts/studio/boards/home.html",
		"<!DOCTYPE html>\n<html><body>\n<h1 class=\"hero\">Hello</h1><p class=\"after\">Tail</p>\n</body></html>\n")
	writeArtifactFile(t, ws, "artifacts/studio/boards/pricing.html",
		"<!DOCTYPE html>\n<html><body>\n<p class=\"price\">9</p>\n</body></html>\n")
	writeArtifactFile(t, ws, "artifacts/studio/boards/assets/app.css", "body{margin:0}")
	return ws
}

// publishDesignStudio 发布 design 产物，返回 (id, version)。
func publishDesignStudio(t *testing.T, m *manager, buf *syncBuf, ws, entry string) (string, int) {
	t.Helper()
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": entry, "type": artifacts.TypeDesign,
	}))
	id, _ := pub["artifact_id"].(string)
	ver := intVal(pub, "version", 0)
	if id == "" || ver == 0 {
		t.Fatalf("publish 响应不完整: %v", pub)
	}
	return id, ver
}

// lineColOf 在 blob 里找 needle 的 1 基行列（与 data-src 同口径）。
func lineColOf(t *testing.T, src []byte, needle string) (int, int) {
	t.Helper()
	idx := strings.Index(string(src), needle)
	if idx < 0 {
		t.Fatalf("blob 里没有 %q:\n%s", needle, src)
	}
	line := strings.Count(string(src[:idx]), "\n") + 1
	col := idx - strings.LastIndex(string(src[:idx]), "\n")
	return line, col
}

// TestArtifactPublishDesignClosureAndStamp 发布 design：递归闭包 + stamped 版本。
func TestArtifactPublishDesignClosureAndStamp(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designStudioFixture(t)
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": designStudioEntry, "type": artifacts.TypeDesign,
	}))
	if pub["closure"] != "design-recursive" {
		t.Fatalf("closure = %v，want design-recursive（boards/ 要递归收）", pub["closure"])
	}
	if pub["kind"] != artifacts.KindStamp {
		t.Fatalf("首次发布应分配 nid（kind=stamp），得到 %v", pub["kind"])
	}
	// 入口页 + design.json + 两块板 + css = 5 个文件（递归产物根）。
	if got := pub["file_count"]; got != float64(5) {
		t.Fatalf("file_count = %v，want 5（递归产物根）", got)
	}
	st := m.artifactStores[ws]
	if st == nil {
		t.Fatal("版本库没有打开")
	}
	id := artifacts.ArtifactID(pub["artifact_id"].(string))
	ver := intVal(pub, "version", 0)
	blob, err := st.ReadVersionFile(id, ver, designStudioEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob), `data-nid="n_`) {
		t.Fatalf("版本 blob 里没有 data-nid:\n%s", blob)
	}
	// 磁盘源码必须**不带** data-nid：stamp 只改入库字节。
	src, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(designStudioEntry)))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(src), "data-nid=") {
		t.Fatalf("stamp 写到了磁盘源码上（源码必须保持原样）:\n%s", src)
	}
	// nidmap 与 blob 对得上。
	m2, err := st.ReadNIDMap(id, ver)
	if err != nil || len(m2) == 0 {
		t.Fatalf("nidmap 缺失: %v", err)
	}
	// 再发布一次同内容：不产生新版本（幂等比源码哈希）。
	again := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": designStudioEntry, "type": artifacts.TypeDesign,
	}))
	if intVal(again, "version", 0) != ver {
		t.Fatalf("同源码重复发布产生了新版本: %v → %v", ver, again["version"])
	}
}

// TestArtifactPreviewDesignCapability preview 的 design 对象：full + canvas=false + 画板列表。
func TestArtifactPreviewDesignCapability(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designStudioFixture(t)
	id, _ := publishDesignStudio(t, m, buf, ws, designStudioEntry)

	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": ws, "id": id,
	}))
	design, _ := data["design"].(map[string]any)
	if design == nil {
		t.Fatalf("preview 缺 design 对象: %v", data)
	}
	if design["mode"] != "full" || design["reason"] != "DESIGN_OK" || design["editable"] != true {
		t.Fatalf("画板入口必须是 full/DESIGN_OK: %v", design)
	}
	if design["canvas"] != false {
		t.Fatalf("Slice 1 的 canvas 必须恒为 false: %v", design["canvas"])
	}
	if design["board"] != "home" {
		t.Fatalf("board = %v，want home", design["board"])
	}
	boards, _ := design["boards"].([]any)
	if len(boards) != 2 {
		t.Fatalf("boards = %v，want 2 块", design["boards"])
	}
	first, _ := boards[0].(map[string]any)
	if first["id"] != "home" || first["entry"] == "" {
		t.Fatalf("画板条目缺 id/entry: %v", first)
	}
	// design.json 的标题是标注，必须合并进 preview 的 boards（否则切换器只能显示 id）。
	if first["title"] != "Home" {
		t.Fatalf("preview 画板标题没有合并 design.json: %v", first)
	}

	// 同一版里点开**另一块**板：能力判定看那块板，不是 manifest 的入口。
	other := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": ws, "id": id, "entry": "artifacts/studio/boards/pricing.html",
	}))
	otherDesign, _ := other["design"].(map[string]any)
	if otherDesign["mode"] != "full" || otherDesign["board"] != "pricing" {
		t.Fatalf("第二块板的能力判定错了: %v", otherDesign)
	}
	if otherDesign["entry"] != "artifacts/studio/boards/pricing.html" {
		t.Fatalf("design.entry 必须是工作区相对路径: %v", otherDesign["entry"])
	}

	// artifact_cmd_get 也带画板列表（抽屉不必为了列表开一次预览）。
	get := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": ws, "id": id,
	}))
	getBoards, _ := get["boards"].([]any)
	if len(getBoards) != 2 {
		t.Fatalf("artifact_cmd_get 的 boards = %v，want 2", get["boards"])
	}
	gfirst, _ := getBoards[0].(map[string]any)
	if gfirst["title"] != "Home" {
		t.Fatalf("artifact_cmd_get 画板标题没有合并 design.json: %v", gfirst)
	}
}

// TestArtifactDesignApplyOnStampedVersion stamped 版本上的改稿（D2 语义必须保住）。
//
// 这里刻意让**入口是产物根**、被改的是 boards/ 下的画板：D2 的"入口同目录"闸门
// 会拒绝这种组合（多板产物的每一块板都改不了）。改稿范围现在由产物根决定。
func TestArtifactDesignApplyOnStampedVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designStudioFixture(t)
	id, base := publishDesignStudio(t, m, buf, ws, "artifacts/studio/index.html")

	st := m.artifactStores[ws]
	blob, err := st.ReadVersionFile(artifacts.ArtifactID(id), base, designStudioEntry)
	if err != nil {
		t.Fatal(err)
	}
	line, col := lineColOf(t, blob, `<h1`)
	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": designStudioEntry + ":" + strconv.Itoa(line) + ":" + strconv.Itoa(col), "text": "Hello v2"},
		})))
	if data["changed"] != true || intVal(data, "version", 0) != base+1 {
		t.Fatalf("stamped 版本上的改稿没有产生新版本: %v", data)
	}
	// 磁盘：新文案在，且仍然没有 data-nid。
	src := readSource(t, ws, designStudioEntry)
	if !strings.Contains(src, "Hello v2") {
		t.Fatalf("源码没有落盘:\n%s", src)
	}
	if strings.Contains(src, "data-nid=") {
		t.Fatalf("改稿把 data-nid 写回了源码:\n%s", src)
	}
	// 新版本 blob：又带上了 data-nid，且 h1 的 nid 与上一版一致（只改文本不换身份）。
	oldMap, err := st.ReadNIDMap(artifacts.ArtifactID(id), base)
	if err != nil {
		t.Fatal(err)
	}
	newBlob, err := st.ReadVersionFile(artifacts.ArtifactID(id), base+1, designStudioEntry)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(newBlob), `data-nid="n_`) {
		t.Fatalf("新版本 blob 没有重新 stamp:\n%s", newBlob)
	}
	newMap, err := st.ReadNIDMap(artifacts.ArtifactID(id), base+1)
	if err != nil {
		t.Fatal(err)
	}
	if len(oldMap) != len(newMap) {
		t.Fatalf("改文案换掉了 nid 数量: %d → %d", len(oldMap), len(newMap))
	}
	for nid := range oldMap {
		if _, ok := newMap[nid]; !ok {
			t.Fatalf("改文案换掉了 nid %s（身份必须稳定）", nid)
		}
	}
}

// TestArtifactDesignApplyAfterStampedSibling 改同一行里排在 stamped 元素**后面**的元素。
//
// 这是 data_src 坐标系的回归：data_src 的 line:col 来自预览页（stamped blob），
// 如果先 StripStampedBytes 再 ApplyDesignOps，前一个元素的 data-nid 被删掉后，
// 后面元素的列号整体前移，改稿会落到错误的位置（甚至报 TARGET_NOT_FOUND）。
func TestArtifactDesignApplyAfterStampedSibling(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designStudioFixture(t)
	id, base := publishDesignStudio(t, m, buf, ws, "artifacts/studio/index.html")
	st := m.artifactStores[ws]
	blob, err := st.ReadVersionFile(artifacts.ArtifactID(id), base, designStudioEntry)
	if err != nil {
		t.Fatal(err)
	}
	line, col := lineColOf(t, blob, `<p class="after"`)
	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": designStudioEntry + ":" + strconv.Itoa(line) + ":" + strconv.Itoa(col), "text": "Tail v2"},
		})))
	if data["changed"] != true {
		t.Fatalf("同一行后置元素的改稿失败: %v", data)
	}
	src := readSource(t, ws, designStudioEntry)
	if !strings.Contains(src, `>Tail v2</p>`) {
		t.Fatalf("改稿落到了错误的位置:\n%s", src)
	}
	if strings.Contains(src, "data-nid=") {
		t.Fatalf("data-nid 被写回源码:\n%s", src)
	}
}

// TestSourceWindowForDestampsStampedVersion <source> 必须去掉 data-nid，并在协议里说明。
func TestSourceWindowForDestampsStampedVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := designStudioFixture(t)
	id, ver := publishDesignStudio(t, m, buf, ws, designStudioEntry)
	vid := ""
	if get := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{
		"workspace": ws, "id": id, "version": ver,
	})); get["version_id"] != nil {
		vid, _ = get["version_id"].(string)
	}
	st := m.artifactStores[ws]
	blob, err := st.ReadVersionFile(artifacts.ArtifactID(id), ver, designStudioEntry)
	if err != nil {
		t.Fatal(err)
	}
	line, col := lineColOf(t, blob, `<h1`)

	ref := artifacts.SelectionRef{
		WSKey:     workspaceKey(ws),
		Artifact:  artifacts.ArtifactID(id),
		Version:   ver,
		VersionID: vid,
		Kind:      "element",
		Payload:   []byte(`{"page":"` + designStudioEntry + `","data_src":"` + designStudioEntry + `:` + strconv.Itoa(line) + `:` + strconv.Itoa(col) + `"}`),
	}
	src := m.sourceWindowFor(ref)
	if src.Error != "" {
		t.Fatalf("取源码窗口失败: %s", src.Error)
	}
	if src.Destamped != "data-nid" {
		t.Fatalf("stamp 版本的窗口必须标记 destamped=data-nid，得到 %q", src.Destamped)
	}
	if strings.Contains(src.Context, "data-nid=") {
		t.Fatalf("<source> 里残留 data-nid（模型照抄进 old_str 必然匹配不到）:\n%s", src.Context)
	}
	if !strings.Contains(src.Context, `<h1 class="hero">Hello</h1>`) {
		t.Fatalf("去 stamp 之后的源码不对:\n%s", src.Context)
	}

	// 渲染出来的引用块：source 带 destamped，dom 的 injected_removed 说明两个属性。
	ref.Payload = []byte(`{"page":"` + designStudioEntry + `","data_src":"` + designStudioEntry + `:` + strconv.Itoa(line) + `:` + strconv.Itoa(col) + `",` +
		`"outer_html":"<h1 class=\"hero\" data-src=\"x:1:1\" data-nid=\"n_abc123\">Hello</h1>"}`)
	block := renderSelectionRef(ref, m.sourceWindowFor(ref))
	if !strings.Contains(block, `destamped="data-nid"`) {
		t.Fatalf("<source> 缺 destamped 标记:\n%s", block)
	}
	if !strings.Contains(block, `injected_removed="data-src data-nid"`) {
		t.Fatalf("<dom> 的 injected_removed 必须列出 data-nid:\n%s", block)
	}
	if strings.Contains(block, "n_abc123") {
		t.Fatalf("<dom> 里残留 data-nid:\n%s", block)
	}

	// 非 stamp 版本（snapshot）不 destamp：不该无中生有地声明剥掉了什么。
	writeArtifactFile(t, ws, "artifacts/plain/index.html", "<p>plain</p>")
	plain := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/plain/index.html",
	}))
	plainRef := artifacts.SelectionRef{
		WSKey:     workspaceKey(ws),
		Artifact:  artifacts.ArtifactID(plain["artifact_id"].(string)),
		Version:   intVal(plain, "version", 1),
		VersionID: plain["version_id"].(string),
		Kind:      "element",
		Payload:   []byte(`{"page":"artifacts/plain/index.html","data_src":"artifacts/plain/index.html:1:1"}`),
	}
	if got := m.sourceWindowFor(plainRef); got.Destamped != "" {
		t.Fatalf("snapshot 版本不该 destamp，得到 %q", got.Destamped)
	}
}
