package main

// artifact_design_conflict_test.go —— VERSION_CONFLICT 的**逐条详情**（P1-9）。
//
// 为什么详情由 bridge 算（而不是前端自己凑）：最新版的字节只在版本库里，前端手上的
// 读模型是"用户看的那一版"的活 DOM。拿它当最新值会把冲突说反。三条用例钉住这份契约：
//   ① 版本冲突：每条 op 带 latest_text / latest_value（= 最新版里的现值）；
//   ② 定位不到 ≠ 读不到：latest_found=false + latest_error，两者语义不同；
//   ③ 磁盘领先（base == Latest）：详情仍然有（读的是版本库里的这一版），
//      且 current_version 照旧 —— 前端靠它决定"重试还是放弃"。
//
// 详情**缺失**（老 bridge / 读不到 manifest）不是错误：响应里没有 conflict 字段，
// 前端显示"最新值读不到"。这条契约由 ① 的字段名固定住，不需要额外用例。

import (
	"strings"
	"testing"
)

// conflictRowsOf 从 design_apply 的响应里取 conflict.rows（取不到就 Fatal）。
func conflictRows(t *testing.T, resp map[string]any) (map[string]any, []map[string]any) {
	t.Helper()
	data, _ := resp["data"].(map[string]any)
	conflict, _ := data["conflict"].(map[string]any)
	if conflict == nil {
		t.Fatalf("VERSION_CONFLICT 必须带 conflict 详情: %v", resp)
	}
	raw, _ := conflict["rows"].([]any)
	rows := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		row, _ := r.(map[string]any)
		if row == nil {
			t.Fatalf("conflict.rows 的元素形状不对: %v", r)
		}
		rows = append(rows, row)
	}
	return conflict, rows
}

// ① 版本冲突：最新版里的现值逐条回；② 定位不到时 latest_found=false + 原因。
func TestArtifactDesignConflictDetail(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")

	// v2：把 h1 的文案改掉，并给它一条 inline 字号 —— 这就是"最新版"的现值。
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "text": "latest text"},
			{"op": "setStyle", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "prop": "font-size", "value": "40px"},
		})))

	// 用户还在 v1 上改：三条 op 分别覆盖"改文案 / 改已有声明 / 新增声明"。
	resp := artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "text": "local text"},
			{"op": "setStyle", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "prop": "font-size", "value": "12px"},
			{"op": "setStyle", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "prop": "color", "value": "#fff"},
		}))
	if artifactCode(resp) != "VERSION_CONFLICT" {
		t.Fatalf("过期 base_version 应 VERSION_CONFLICT: %v", resp)
	}
	conflict, rows := conflictRows(t, resp)
	if conflict["latest_version"] != float64(base+1) {
		t.Fatalf("conflict.latest_version 必须是当前最新版: %v", conflict)
	}
	if len(rows) != 3 {
		t.Fatalf("每条 op 一行（不合并、不丢）: %v", rows)
	}
	for i, row := range rows {
		if row["index"] != float64(i) {
			t.Fatalf("rows[%d].index 必须对齐请求下标: %v", i, row)
		}
		if row["latest_found"] != true {
			t.Fatalf("rows[%d] 最新版里定位得到，latest_found 必须为 true: %v", i, row)
		}
	}
	if rows[0]["latest_text"] != "latest text" {
		t.Fatalf("setText 的最新值应是 v2 里的文案: %v", rows[0])
	}
	if rows[1]["latest_value"] != "40px" {
		t.Fatalf("setStyle 的最新值应是 v2 里的现值: %v", rows[1])
	}
	// 最新版里没有 color 这条 inline 声明：这是"新增"，不是"改成空值"。
	if rows[2]["latest_absent"] != true || rows[2]["latest_value"] != nil {
		t.Fatalf("最新版没有的声明要标 latest_absent: %v", rows[2])
	}

	// 定位不到（列越界）：latest_found=false + 原因，且**不**污染其它行的语义。
	bad := artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:99", "tag": "h1", "text": "x"},
		}))
	_, badRows := conflictRows(t, bad)
	if len(badRows) != 1 || badRows[0]["latest_found"] == true {
		t.Fatalf("定位不到必须如实标 latest_found=false: %v", badRows)
	}
	if msg, _ := badRows[0]["latest_error"].(string); msg == "" {
		t.Fatalf("定位不到要给原因: %v", badRows[0])
	}
}

// ③ 磁盘领先：base == Latest，详情读的是版本库里的这一版（坐标与用户同源）。
func TestArtifactDesignConflictDiskDivergedDetail(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	id, base := designPublish(t, m, buf, ws, "artifacts/landing/index.html")
	// Agent 又改了源码：磁盘与 v1 的 blob 不一致（但 latest 仍是 v1）。
	writeArtifactFile(t, ws, "artifacts/landing/index.html", "<h1>agent wrote this</h1>")

	resp := artifactCall(t, m, buf, "artifact_cmd_design_apply",
		designApplyPayload(ws, id, base, []map[string]any{
			{"op": "setText", "data_src": "artifacts/landing/index.html:1:1", "tag": "h1", "text": "local"},
		}))
	if artifactCode(resp) != "VERSION_CONFLICT" {
		t.Fatalf("磁盘领先应 VERSION_CONFLICT: %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	if data["current_version"] != float64(base) {
		t.Fatalf("磁盘领先时 current_version 仍是这一版: %v", data)
	}
	_, rows := conflictRows(t, resp)
	if len(rows) != 1 || rows[0]["latest_text"] != "hello" {
		t.Fatalf("详情要读版本库里的现值（不是磁盘、不是空）: %v", rows)
	}
	// 磁盘一个字节都没被改回去（详情是只读的）。
	if src := readSource(t, ws, "artifacts/landing/index.html"); !strings.Contains(src, "agent wrote this") {
		t.Fatalf("冲突详情不能写盘:\n%s", src)
	}
}
