package main

// artifact_design_commands_test.go —— 设计模式「直接操作」命令面（D2-A）的契约。
//
// 五条用例对应 artifact_design_commands.go 文件头的五条纪律：
//   1. 新版本只能经 Store.Publish 产生（不手写 .artifacts）；
//   2. 基线是 base_version 的 blob，磁盘必须与它一致；
//   3. 一个 op 列表 = 一个事务（失败不留半份改动）；
//   4. base_version != Latest → VERSION_CONFLICT + current_version；
//   5. 失败有码（BAD_REQUEST / OLD_STR_NOT_FOUND / UNSUPPORTED）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// designApplyPayload 造一条 design_apply 请求。
func designApplyPayload(ws, id string, base int, ops []map[string]any) map[string]any {
	list := make([]any, 0, len(ops))
	for _, op := range ops {
		list = append(list, op)
	}
	return map[string]any{"workspace": ws, "id": id, "base_version": base, "ops": list}
}

// designPublish 发布 fixture 并返回 (id, version)。
//
// 不复用 publishLanding（artifact_guard_wire_test.go）：那条返回三个值，本文件只要两个，
// 但更重要的是**别让两条测试链共享一个 helper 的语义** —— 守卫用例改它的签名时，
// 设计改稿的用例不该跟着改。
func designPublish(t *testing.T, m *manager, buf *syncBuf, ws, entry string) (string, int) {
	t.Helper()
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": entry,
	}))
	id, _ := pub["artifact_id"].(string)
	ver := intVal(pub, "version", 0)
	if id == "" || ver == 0 {
		t.Fatalf("publish 响应不完整: %v", pub)
	}
	return id, ver
}

func readSource(t *testing.T, ws, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(ws, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("读源码失败: %v", err)
	}
	return string(b)
}

// 文案 + 样式：一条命令产生一个新版本，源码与版本快照同时更新。
func TestArtifactDesignApplyTextAndStyle(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")

	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "text": "Hello v2"},
			{"op": "setStyle", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "prop": "font-size", "value": "32px"},
		})))
	if data["changed"] != true || data["version"] != float64(base+1) || data["version_id"] == "" {
		t.Fatalf("改稿应产生新版本: %v", data)
	}
	// 源码落盘：文案与 inline 样式都在，且只改了这一处。
	src := readSource(t, ws, "artifacts/landing/index.html")
	if !strings.Contains(src, `<h1 style="font-size: 32px">Hello v2</h1>`) {
		t.Fatalf("源码没有落盘:\n%s", src)
	}
	// 版本快照：新版本读出来的就是新源码（证明走的是 Store.Publish，不是手写版本库）。
	st := m.artifactStores[ws]
	if st == nil {
		t.Fatalf("版本库没有打开")
	}
	blob, err := st.ReadVersionFile(artifacts.ArtifactID(id), base+1, "artifacts/landing/index.html")
	if err != nil {
		t.Fatalf("读新版本失败: %v", err)
	}
	if string(blob) != src {
		t.Fatalf("版本快照与源码不一致:\n%q\n%q", blob, src)
	}
	// applied/inverse：旧值由服务端从源码读出，逆操作可直接重放。
	applied, _ := data["applied"].([]any)
	inverse, _ := data["inverse"].([]any)
	if len(applied) != 2 || len(inverse) != 2 {
		t.Fatalf("applied/inverse 必须与 op 一一对应: %v / %v", applied, inverse)
	}
	first, _ := applied[0].(map[string]any)
	if first["old_text"] != "hello" {
		t.Fatalf("setText 的旧值不对: %v", first)
	}
	inv1, _ := inverse[1].(map[string]any)
	if inv1["prop"] != "font-size" || inv1["remove"] != true {
		t.Fatalf("原本没有 inline 声明时逆操作必须是 remove: %v", inv1)
	}
}

// 撤销：把服务端回的 inverse 原样发回去，源码必须**逐字节**回到上一版，并产生新版本
// （版本号只增不减，§17.6）。
func TestArtifactDesignApplyInverseRestoresSource(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")
	before := readSource(t, ws, "artifacts/landing/index.html")

	applied := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "text": "undo me"},
			{"op": "setStyle", "data_src": "artifacts/landing/index.html:1:1", "prop": "color", "value": "red"},
		})))
	next := int(applied["version"].(float64))
	invRaw, _ := applied["inverse"].([]any)
	ops := make([]map[string]any, 0, len(invRaw))
	for _, it := range invRaw {
		mm, _ := it.(map[string]any)
		ops = append(ops, mm)
	}
	back := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, next, ops)))
	if back["version"] != float64(next+1) {
		t.Fatalf("撤销必须产生新版本（不回退版本号）: %v", back)
	}
	if got := readSource(t, ws, "artifacts/landing/index.html"); got != before {
		t.Fatalf("撤销后源码应回到原样:\n%q\n%q", got, before)
	}
}

// 定位失败：OLD_STR_NOT_FOUND，且**一个字节都不写**、版本不变（事务性）。
func TestArtifactDesignApplyMissingTargetNoWrite(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")
	before := readSource(t, ws, "artifacts/landing/index.html")

	resp := artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			// 第一条能改，第二条定位失败：整批必须失败，第一条也不能落盘。
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "text": "x"},
			{"op": "setStyle", "data_src": "artifacts/landing/index.html:9:9", "prop": "color", "value": "red"},
		}))
	if resp["ok"] == true || artifactCode(resp) != "OLD_STR_NOT_FOUND" {
		t.Fatalf("定位失败应 OLD_STR_NOT_FOUND: %v", resp)
	}
	if got := readSource(t, ws, "artifacts/landing/index.html"); got != before {
		t.Fatalf("失败时不能有半份写入:\n%q", got)
	}
	get := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_get", map[string]any{"workspace": ws, "id": id}))
	versions, _ := get["versions"].([]any)
	if len(versions) != 1 {
		t.Fatalf("失败不能产生新版本: %v", versions)
	}
}

// base_version 冲突：过期版本 → VERSION_CONFLICT + current_version；缺 base_version → BAD_REQUEST。
func TestArtifactDesignApplyVersionConflict(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")
	// 再发布一次（内容变了）→ latest 前进。
	writeArtifactFile(t, ws, "artifacts/landing/app.js", "console.log(2)")
	designPublish(t, m, buf, ws, "artifacts/landing/index.html")

	resp := artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "text": "late"},
		}))
	if resp["ok"] == true || artifactCode(resp) != "VERSION_CONFLICT" {
		t.Fatalf("过期 base_version 应 VERSION_CONFLICT: %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	if data["current_version"] != float64(base+1) {
		t.Fatalf("VERSION_CONFLICT 必须回当前版本（前端要提示刷新）: %v", resp)
	}
	// 缺 base_version / 空 ops / 未知 op 都是请求形状错误。
	if r := artifactCall(t, m, buf, "artifact_cmd_design_apply", map[string]any{
		"workspace": ws, "id": id, "ops": []any{map[string]any{"op": "setText", "data_src": "artifacts/landing/index.html:1:1"}},
	}); artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("缺 base_version 应 BAD_REQUEST: %v", r)
	}
	// 形状检查用**当前**版本（base 已经过期，否则先撞 VERSION_CONFLICT）。
	cur := base + 1
	if r := artifactCall(t, m, buf, "artifact_cmd_design_apply", designApplyPayload(ws, id, cur, nil)); artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("空 ops 应 BAD_REQUEST: %v", r)
	}
	if r := artifactCall(t, m, buf, "artifact_cmd_design_apply", designApplyPayload(ws, id, cur, []map[string]any{
		{"op": "setClass", "data_src": "artifacts/landing/index.html:1:1"},
	})); artifactCode(r) != "BAD_REQUEST" {
		t.Fatalf("未知 op 应 BAD_REQUEST: %v", r)
	}
}

// 磁盘领先（Agent 又改了源码）→ VERSION_CONFLICT，且**不覆盖**磁盘上的新内容。
func TestArtifactDesignApplyDiskDiverged(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")
	// 模拟 Agent 的 write_file：磁盘变了，版本库还没跟上。
	writeArtifactFile(t, ws, "artifacts/landing/index.html", "<h1>agent edit</h1>")
	resp := artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "text": "mine"},
		}))
	if resp["ok"] == true || artifactCode(resp) != "VERSION_CONFLICT" {
		t.Fatalf("磁盘与版本不一致应 VERSION_CONFLICT: %v", resp)
	}
	if got := readSource(t, ws, "artifacts/landing/index.html"); got != "<h1>agent edit</h1>" {
		t.Fatalf("不能覆盖别处写进来的改动: %q", got)
	}
}

// 结构上做不了的元素（含子元素 / void）→ UNSUPPORTED，不产生新版本。
func TestArtifactDesignApplyUnsupportedElement(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	writeArtifactFile(t, ws, "artifacts/card/index.html", "<div id=\"card\"><span>x</span></div>")
	id, base := designPublish(t, m, buf, ws, "artifacts/card/index.html")
	resp := artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/card/index.html:1:1", "text": "flat"},
		}))
	if resp["ok"] == true || artifactCode(resp) != "UNSUPPORTED" {
		t.Fatalf("含子元素的 setText 应 UNSUPPORTED: %v", resp)
	}
	if got := readSource(t, ws, "artifacts/card/index.html"); !strings.Contains(got, "<span>x</span>") {
		t.Fatalf("失败不能改动源码: %q", got)
	}
}

// 改成原样：不产生空版本（§5.5 幂等短路），回 changed=false。
func TestArtifactDesignApplyNoChange(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")
	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "text": "hello"},
		})))
	if data["changed"] != false || data["version"] != float64(base) {
		t.Fatalf("无改动不该产生新版本: %v", data)
	}
}
