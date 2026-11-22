package builtin

// board_test.go —— board_apply 工具（Design Workbench Phase 4，计划 §6.1）。
//
// 要钉住的五件事：
//  1. **happy path**：ops 进 → 源码更新 + 新版本，回执带 applied/skipped；
//  2. **只收 BoardOp**：未知字段/元素级 op/不是 Board 的产物一律拒绝，绝不放任意
//     JSON 或 HTML 进来（"结构化编辑"的全部价值就在这条边界上）；
//  3. **一条都没生效 = 失败**：不写盘、不发布（否则版本历史里会出现假版本）；
//  4. **写失败必回滚**：闭包超限时源码必须还是旧字节（用户不能得到"改了但没进版本"
//     的文件而 UI 说失败）；
//  5. **权限**：写类工具在 plan 模式必须不可见（PlanSafe=false）且不可并行 —— 与
//     artifact_publish/edit 同一条纪律，写反了就是"规划时就能改盘"。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/tools"
)

// bdToolDoc 起点文档：两个 card 节点 + 一条 n1→n2 的连线。
func bdToolDoc(title string) string {
	return `{"schema":1,"title":"` + title + `","nodes":[` +
		`{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":200,"h":120},"title":"卡片一"},` +
		`{"id":"n2","kind":"card","frame":{"x":300,"y":0,"w":200,"h":120},"title":"卡片二"}],` +
		`"edges":[{"id":"e1","from":"n1","to":"n2"}]}`
}

// bdToolFixture 落一份 board.json 并发布（返回 artifact id）。
func bdToolFixture(t *testing.T, h *artifactHarness) string {
	t.Helper()
	h.write(t, "artifacts/bd/board.json", bdToolDoc("v1"))
	res := h.publishOK(t, "artifacts/bd/board.json")
	id, _ := res["artifact_id"].(string)
	if id == "" {
		t.Fatalf("publish 没回 artifact_id: %v", res)
	}
	return id
}

// bdToolDisk 读磁盘上的 board.json（结构断言用）。
func bdToolDisk(t *testing.T, h *artifactHarness) artifacts.BoardDoc {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.root, "artifacts", "bd", "board.json"))
	if err != nil {
		t.Fatalf("读磁盘 board.json 失败: %v", err)
	}
	var doc artifacts.BoardDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("磁盘 board.json 不是 BoardDoc: %v", err)
	}
	return doc
}

// bdToolLatest 版本库里的 latest。
func bdToolLatest(t *testing.T, h *artifactHarness, id string) int {
	t.Helper()
	a, err := h.store.Get(artifacts.ArtifactID(id))
	if err != nil {
		t.Fatal(err)
	}
	return a.Latest
}

// bdToolMove move_node 的 map 形状。
func bdToolMove(id string, x, y float64) map[string]any {
	return map[string]any{"op": "move_node", "node_id": id, "frame": map[string]any{"x": x, "y": y}}
}

func TestBoardApplyToolHappyPath(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)

	res := h.call(t, "board_apply", map[string]any{
		"board_id":     id,
		"base_version": 1,
		"ops": []any{
			bdToolMove("n1", 40, 60),
			map[string]any{"op": "set_board_title", "title": "排好了"},
			map[string]any{"op": "connect", "from": "n2", "to": "n1", "label": "回边"},
		},
	})
	if res["ok"] != true {
		t.Fatalf("apply 应成功: %v", res)
	}
	if n, _ := res["version"].(float64); int(n) != 2 {
		t.Fatalf("version = %v, want 2", res["version"])
	}
	if s, _ := res["version_id"].(string); s == "" {
		t.Fatalf("必须回 version_id: %v", res)
	}
	if res["entry"] != "artifacts/bd/board.json" {
		t.Fatalf("entry = %v", res["entry"])
	}
	if n, _ := res["applied"].(float64); int(n) != 3 {
		t.Fatalf("applied = %v, want 3", res["applied"])
	}
	if skipped, _ := res["skipped"].([]any); len(skipped) != 0 {
		t.Fatalf("合法 op 不该被跳过: %v", res["skipped"])
	}

	disk := bdToolDisk(t, h)
	if disk.Title != "排好了" {
		t.Fatalf("磁盘 title = %q", disk.Title)
	}
	if disk.Nodes[0].Frame.X != 40 || disk.Nodes[0].Frame.Y != 60 {
		t.Fatalf("磁盘 frame 没更新: %+v", disk.Nodes[0].Frame)
	}
	if len(disk.Edges) != 2 || disk.Edges[1].ID != "e2" {
		t.Fatalf("连线没加上（应自动分配 e2）: %+v", disk.Edges)
	}
	// 新版本必须真进版本库（不是只改了磁盘）。
	if latest := bdToolLatest(t, h, id); latest != 2 {
		t.Fatalf("latest = %d, want 2", latest)
	}
}

// 坏 op 只跳过那一条：好的一条照常发布，skipped 带序号与原因。
func TestBoardApplyToolSkipsBadOpKeepsGood(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)

	res := h.call(t, "board_apply", map[string]any{
		"board_id": id,
		"ops": []any{
			bdToolMove("n1", 77, 88),
			map[string]any{"op": "move_node", "node_id": "zz", "frame": map[string]any{"x": 1}},
		},
	})
	if res["ok"] != true {
		t.Fatalf("有一条生效就应成功: %v", res)
	}
	if n, _ := res["applied"].(float64); int(n) != 1 {
		t.Fatalf("applied = %v, want 1", res["applied"])
	}
	skipped, _ := res["skipped"].([]any)
	if len(skipped) != 1 {
		t.Fatalf("skipped = %v，want 1 条", res["skipped"])
	}
	if s, _ := skipped[0].(string); !strings.HasPrefix(s, "ops[1] move_node:") {
		t.Fatalf("skipped[0] 应带序号与 op 名: %q", s)
	}
	if x := bdToolDisk(t, h).Nodes[0].Frame.X; x != 77 {
		t.Fatalf("好 op 没生效：x = %v", x)
	}
}

// 一条都没生效 → ok:false + INVALID_ARG + skipped，且不写盘、不发布。
func TestBoardApplyToolAllOpsSkipped(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)

	res := h.call(t, "board_apply", map[string]any{
		"board_id": id,
		"ops": []any{
			map[string]any{"op": "remove_node", "node_id": "zz"},
		},
	})
	if res["ok"] == true {
		t.Fatalf("全部被跳过应失败: %v", res)
	}
	if res["code"] != codeInvalidArg {
		t.Fatalf("code = %v, want %s", res["code"], codeInvalidArg)
	}
	msg, _ := res["message"].(string)
	if !strings.Contains(msg, "no op applied") || !strings.Contains(msg, "不存在") {
		t.Fatalf("message 应说明原因: %q", msg)
	}
	if skipped, _ := res["skipped"].([]any); len(skipped) != 1 {
		t.Fatalf("skipped 应带全量原因: %v", res["skipped"])
	}
	if title := bdToolDisk(t, h).Title; title != "v1" {
		t.Fatalf("全部跳过时不许写盘：title = %q", title)
	}
	if latest := bdToolLatest(t, h, id); latest != 1 {
		t.Fatalf("全部跳过时不许发布：latest = %d", latest)
	}
}

// 只收 BoardOp：形状错误 / 元素级 op / 未知 op 都拒绝，一个字节都不写。
func TestBoardApplyToolRejectsNonBoardOps(t *testing.T) {
	cases := []struct {
		name string
		ops  any
		want string
	}{
		{"ops 缺失", nil, "ops 为空"},
		{"ops 不是数组", "画布", "必须是 BoardOp 数组"},
		{"字段名拼错", []any{map[string]any{"op": "move_node", "node_id": "n1", "fram": map[string]any{"x": 1}}}, "形状不合法"},
		{"元素级 op", []any{map[string]any{"op": "update_element", "id": "el-1"}}, "artifact_design_apply"},
		{"未知 op", []any{map[string]any{"op": "rewrite_html"}}, "未知 op"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newArtifactHarness(t)
			id := bdToolFixture(t, h)
			body := map[string]any{"board_id": id}
			if tc.ops != nil {
				body["ops"] = tc.ops
			}
			res := h.call(t, "board_apply", body)
			if res["ok"] == true {
				t.Fatalf("%s 应失败: %v", tc.name, res)
			}
			if res["code"] != codeInvalidArg {
				t.Fatalf("%s code = %v, want %s", tc.name, res["code"], codeInvalidArg)
			}
			msg, _ := res["message"].(string)
			if !strings.Contains(msg, tc.want) {
				t.Fatalf("message 应含 %q: %q", tc.want, msg)
			}
			if title := bdToolDisk(t, h).Title; title != "v1" {
				t.Fatalf("被拒时不许写盘：title = %q", title)
			}
			if latest := bdToolLatest(t, h, id); latest != 1 {
				t.Fatalf("被拒时不许发布：latest = %d", latest)
			}
		})
	}
}

// 不是 Board 的产物：拒绝（不能往一个 html 产物目录里塞 board.json）。
func TestBoardApplyToolRejectsNonBoardArtifact(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/landing/index.html", "<h1>hi</h1>")
	pub := h.publishOK(t, "artifacts/landing/index.html")
	id, _ := pub["artifact_id"].(string)

	res := h.call(t, "board_apply", map[string]any{
		"board_id": id,
		"ops":      []any{map[string]any{"op": "set_board_title", "title": "x"}},
	})
	if res["ok"] == true {
		t.Fatalf("非 Board 产物应拒绝: %v", res)
	}
	if res["code"] != codeInvalidArg {
		t.Fatalf("code = %v, want %s", res["code"], codeInvalidArg)
	}
	if _, err := os.Stat(filepath.Join(h.root, "artifacts", "landing", "board.json")); err == nil {
		t.Fatal("拒绝之后不许留下 board.json")
	}
}

// type=board 但入口不是 board.json（版本库能存这种产物：发布闸门是后来才加的）：
// 写盘位置无从推导 → 拒绝，且不猜一个位置写进去。
func TestBoardApplyToolRejectsWrongEntry(t *testing.T) {
	h := newArtifactHarness(t)
	h.write(t, "artifacts/mis/index.html", "<h1>不是 Board</h1>")
	files, closure, err := artifacts.CollectClosure(h.root, "artifacts/mis/index.html", artifacts.TypeBoard)
	if err != nil {
		t.Fatal(err)
	}
	art, _, err := h.store.PublishCollected(artifacts.PublishRequest{
		WSKey:      h.root,
		Entry:      "artifacts/mis/index.html",
		Type:       artifacts.TypeBoard,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser,
	}, closure.Root)
	if err != nil {
		t.Fatalf("布景发布失败: %v", err)
	}

	res := h.call(t, "board_apply", map[string]any{
		"board_id": string(art.ID),
		"ops":      []any{map[string]any{"op": "set_board_title", "title": "x"}},
	})
	if res["ok"] == true {
		t.Fatalf("入口不是 board.json 应拒绝: %v", res)
	}
	msg, _ := res["message"].(string)
	if !strings.Contains(msg, "expected board.json") {
		t.Fatalf("message 应指出入口名要求: %q", msg)
	}
	if _, err := os.Stat(filepath.Join(h.root, "artifacts", "mis", "board.json")); err == nil {
		t.Fatal("入口名不对时不许写 board.json")
	}
}

// base_version 过期 → VERSION_CONFLICT + current_version + hint，且不写盘。
func TestBoardApplyToolBaseVersionConflict(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)

	// 先 apply 一次把 latest 推到 v2。
	if res := h.call(t, "board_apply", map[string]any{
		"board_id": id, "base_version": 1, "ops": []any{bdToolMove("n1", 10, 10)},
	}); res["ok"] != true {
		t.Fatalf("第一次 apply 应成功: %v", res)
	}

	res := h.call(t, "board_apply", map[string]any{
		"board_id": id, "base_version": 1, "ops": []any{bdToolMove("n1", 999, 999)},
	})
	if res["ok"] == true {
		t.Fatalf("过期 base_version 应失败: %v", res)
	}
	if res["code"] != codeVersionConflict {
		t.Fatalf("code = %v, want %s", res["code"], codeVersionConflict)
	}
	if n, _ := res["current_version"].(float64); int(n) != 2 {
		t.Fatalf("必须回 current_version=2: %v", res)
	}
	if hint, _ := res["hint"].(string); !strings.Contains(hint, "base_version=2") {
		t.Fatalf("hint 应告诉模型怎么重试: %q", hint)
	}
	if x := bdToolDisk(t, h).Nodes[0].Frame.X; x != 10 {
		t.Fatalf("冲突时不许改磁盘：x = %v, want 10", x)
	}
	if latest := bdToolLatest(t, h, id); latest != 2 {
		t.Fatalf("冲突不许产生新版本：latest = %d", latest)
	}
}

// 源码不是合法 BoardDoc → BOARD_INVALID（fail closed），一个字节都不写。
func TestBoardApplyToolRejectsCorruptSource(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)

	// 手改坏源码（悬空 edge）：版本库里还是好的，磁盘上的不是。
	h.write(t, "artifacts/bd/board.json",
		`{"schema":1,"nodes":[{"id":"n1","kind":"card","frame":{"x":0,"y":0,"w":1,"h":1}}],"edges":[{"id":"e1","from":"n1","to":"zz"}]}`)
	before, err := os.ReadFile(filepath.Join(h.root, "artifacts", "bd", "board.json"))
	if err != nil {
		t.Fatal(err)
	}

	res := h.call(t, "board_apply", map[string]any{
		"board_id": id,
		"ops":      []any{map[string]any{"op": "set_board_title", "title": "x"}},
	})
	if res["ok"] == true {
		t.Fatalf("坏文档应拒绝: %v", res)
	}
	if res["code"] != codeBoardInvalid {
		t.Fatalf("code = %v, want %s", res["code"], codeBoardInvalid)
	}
	after, err := os.ReadFile(filepath.Join(h.root, "artifacts", "bd", "board.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("坏文档时不许改动源码:\nbefore=%s\nafter =%s", before, after)
	}
	if latest := bdToolLatest(t, h, id); latest != 1 {
		t.Fatalf("坏文档时不许发布：latest = %d", latest)
	}
}

// 发布失败（闭包超限）→ 回滚源码旧字节，不产生新版本。
func TestBoardApplyToolRollsBackWhenPublishFails(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)

	dir := filepath.Join(h.root, "artifacts", "bd")
	for i := 0; i < 210; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d.txt", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res := h.call(t, "board_apply", map[string]any{
		"board_id": id,
		"ops":      []any{bdToolMove("n1", 123, 456)},
	})
	if res["ok"] == true {
		t.Fatalf("闭包超限应失败: %v", res)
	}
	if res["code"] != codeTooLarge {
		t.Fatalf("code = %v, want %s", res["code"], codeTooLarge)
	}
	if x := bdToolDisk(t, h).Nodes[0].Frame.X; x != 0 {
		t.Fatalf("发布失败必须回滚旧字节：x = %v, want 0", x)
	}
	if latest := bdToolLatest(t, h, id); latest != 1 {
		t.Fatalf("发布失败不许产生新版本：latest = %d", latest)
	}
}

// 权限：board_apply 是写类工具 —— plan 模式不可见、不可并行、可被 CodeMode 编排。
func TestBoardApplyToolPermissions(t *testing.T) {
	h := newArtifactHarness(t)
	tl := h.tools["board_apply"]
	if tl == nil {
		t.Fatal("board_apply 没注册到 NewArtifactTools")
	}
	ro, ok := tl.(interface{ ReadOnly() bool })
	if !ok {
		t.Fatal("board_apply 应嵌入 tools.BaseTool（ReadOnly() 是 plan 可见性的判据）")
	}
	if ro.ReadOnly() {
		t.Fatal("board_apply 会写盘，ReadOnly 必须是 false（plan 模式靠它不可见）")
	}
	ps, ok := tl.(interface{ PlanSafe() bool })
	if !ok {
		t.Fatal("board_apply 应实现 PlanSafe()（写类必须显式声明不可见）")
	}
	if ps.PlanSafe() {
		t.Fatal("写类工具在 plan 模式必须不可见：PlanSafe() 必须是 false")
	}
	if tl.CanParallel() {
		t.Fatal("同一个 Board 的编辑必须串行（与 artifact_edit 同一条纪律）")
	}
	// 可编排（CodeMode 脚本能调）：显式声明 direct，而不是依赖默认值。
	ex, ok := tl.(interface{ Exposure() tools.ToolExposure })
	if !ok {
		t.Fatal("board_apply 应实现 Exposure()（§6.5 第 4 道闸门）")
	}
	if ex.Exposure() != tools.ExposureDirect {
		t.Fatalf("Exposure() = %q, want %q（脚本要能编排它）", ex.Exposure(), tools.ExposureDirect)
	}
}

// ————————————————————————— board_propose（P0-3 提案流）—————————————————————————
//
// 要钉住的四件事：
//  1. **只算不写**：回执带 preview board / applied / skipped / ops，但磁盘一个字节不变、
//     版本库不产生新版本（"什么都没落地"必须能从回执本身与磁盘两侧同时证明）；
//  2. **预览即落地**：propose 的 preview 与随后 apply 出来的文档逐字段相等 —— 两边要是
//     各算一份，"用户看到要变成这样、点应用后变成那样"就是迟早的事；
//  3. **一条都没生效 = 失败**（与 board_apply 同一口径）：前端据此不出现可点的「应用」；
//  4. **权限**：它是读类（ReadOnly/PlanSafe 都 true）—— 藏起来只会让 plan 模式看不到
//     布局提案；但同一个 Board 仍要串行（与 board_apply 抢同一份源码）。

// bdToolProposeMove 提案用的最小 op 集：移动 + 改标题。
func bdToolProposeOps() []any {
	return []any{
		bdToolMove("n1", 40, 60),
		map[string]any{"op": "set_board_title", "title": "提案标题"},
	}
}

func TestBoardProposeToolDoesNotTouchDisk(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)
	before, err := os.ReadFile(filepath.Join(h.root, "artifacts", "bd", "board.json"))
	if err != nil {
		t.Fatal(err)
	}

	res := h.call(t, "board_propose", map[string]any{
		"board_id":     id,
		"base_version": 1,
		"ops":          bdToolProposeOps(),
	})
	if res["ok"] != true {
		t.Fatalf("提案应成功: %v", res)
	}
	if n, _ := res["applied"].(float64); int(n) != 2 {
		t.Fatalf("applied = %v, want 2", res["applied"])
	}
	if skipped, _ := res["skipped"].([]any); len(skipped) != 0 {
		t.Fatalf("合法 op 不该被跳过: %v", res["skipped"])
	}
	if res["entry"] != "artifacts/bd/board.json" {
		t.Fatalf("entry = %v", res["entry"])
	}
	if n, _ := res["based_on_version"].(float64); int(n) != 1 {
		t.Fatalf("based_on_version = %v, want 1", res["based_on_version"])
	}
	// 提案**不是**一次发布：回执里不能出现版本号（前端据此判断"还没有新版本"）。
	if _, has := res["version"]; has {
		t.Fatalf("提案不许回 version（它没有发布）: %v", res)
	}
	if _, has := res["version_id"]; has {
		t.Fatalf("提案不许回 version_id: %v", res)
	}
	// preview 必须是应用后的文档（不是原文档）。
	preview, _ := res["preview"].(map[string]any)
	if preview == nil {
		t.Fatalf("必须回 preview board: %v", res)
	}
	if preview["title"] != "提案标题" {
		t.Fatalf("preview.title = %v", preview["title"])
	}
	nodes, _ := preview["nodes"].([]any)
	if len(nodes) != 2 {
		t.Fatalf("preview 节点数 = %d, want 2", len(nodes))
	}
	first, _ := nodes[0].(map[string]any)
	frame, _ := first["frame"].(map[string]any)
	if frame["x"] != float64(40) || frame["y"] != float64(60) {
		t.Fatalf("preview 里 n1 的 frame 没变: %v", frame)
	}
	// ops 原样回给调用方（前端拿它走 applyOps 落地）。
	ops, _ := res["ops"].([]any)
	if len(ops) != 2 {
		t.Fatalf("ops 应回 2 条: %v", res["ops"])
	}
	op0, _ := ops[0].(map[string]any)
	if op0["op"] != "move_node" || op0["node_id"] != "n1" {
		t.Fatalf("ops[0] 形状不对: %v", op0)
	}

	// —— 磁盘与版本库：一个字节都不能变 ——
	after, err := os.ReadFile(filepath.Join(h.root, "artifacts", "bd", "board.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("提案不许写盘:\nbefore=%s\nafter =%s", before, after)
	}
	if latest := bdToolLatest(t, h, id); latest != 1 {
		t.Fatalf("提案不许发布新版本：latest = %d", latest)
	}
}

// 预览即落地：propose 的 preview 与随后 apply 写出的文档必须逐字段相等。
func TestBoardProposePreviewMatchesApply(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)
	ops := bdToolProposeOps()

	prop := h.call(t, "board_propose", map[string]any{"board_id": id, "ops": ops})
	if prop["ok"] != true {
		t.Fatalf("提案应成功: %v", prop)
	}
	// 提案之后磁盘还是 v1：此时 apply 的基准没被提案挪动过。
	if x := bdToolDisk(t, h).Nodes[0].Frame.X; x != 0 {
		t.Fatalf("提案后磁盘 x = %v, want 0", x)
	}
	applied := h.call(t, "board_apply", map[string]any{"board_id": id, "ops": ops})
	if applied["ok"] != true {
		t.Fatalf("应用应成功: %v", applied)
	}

	rawPreview, err := json.Marshal(prop["preview"])
	if err != nil {
		t.Fatal(err)
	}
	var want artifacts.BoardDoc
	if err := json.Unmarshal(rawPreview, &want); err != nil {
		t.Fatalf("preview 不是 BoardDoc: %v", err)
	}
	got := bdToolDisk(t, h)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("预览与落地不一致:\npreview=%+v\ndisk   =%+v", want, got)
	}
}

// 一条都没生效 → ok:false + INVALID_ARG + skipped（前端据此不出现可点的「应用」），
// 且不写盘、不发布。
func TestBoardProposeToolAllOpsSkipped(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)

	res := h.call(t, "board_propose", map[string]any{
		"board_id": id,
		"ops":      []any{map[string]any{"op": "remove_node", "node_id": "zz"}},
	})
	if res["ok"] == true {
		t.Fatalf("全部被跳过应失败: %v", res)
	}
	if res["code"] != codeInvalidArg {
		t.Fatalf("code = %v, want %s", res["code"], codeInvalidArg)
	}
	if msg, _ := res["message"].(string); !strings.Contains(msg, "no op applied") {
		t.Fatalf("message 应说明原因: %q", msg)
	}
	if skipped, _ := res["skipped"].([]any); len(skipped) != 1 {
		t.Fatalf("skipped 应带全量原因: %v", res["skipped"])
	}
	if _, has := res["preview"]; has {
		t.Fatalf("全跳过的提案不该有 preview（没有可应用的东西）: %v", res)
	}
	if title := bdToolDisk(t, h).Title; title != "v1" {
		t.Fatalf("全部跳过时不许写盘：title = %q", title)
	}
	if latest := bdToolLatest(t, h, id); latest != 1 {
		t.Fatalf("全部跳过时不许发布：latest = %d", latest)
	}
}

// base_version 过期 → VERSION_CONFLICT（与 board_apply 同一判定），不写盘、不提案。
func TestBoardProposeToolBaseVersionConflict(t *testing.T) {
	h := newArtifactHarness(t)
	id := bdToolFixture(t, h)
	if res := h.call(t, "board_apply", map[string]any{
		"board_id": id, "ops": []any{bdToolMove("n1", 10, 10)},
	}); res["ok"] != true {
		t.Fatalf("先把版本推到 v2 失败: %v", res)
	}

	res := h.call(t, "board_propose", map[string]any{
		"board_id": id, "base_version": 1, "ops": []any{bdToolMove("n1", 999, 999)},
	})
	if res["ok"] == true {
		t.Fatalf("过期 base_version 应失败: %v", res)
	}
	if res["code"] != codeVersionConflict {
		t.Fatalf("code = %v, want %s", res["code"], codeVersionConflict)
	}
	if n, _ := res["current_version"].(float64); int(n) != 2 {
		t.Fatalf("必须回 current_version=2: %v", res)
	}
	if x := bdToolDisk(t, h).Nodes[0].Frame.X; x != 10 {
		t.Fatalf("冲突时不许改磁盘：x = %v, want 10", x)
	}
	if latest := bdToolLatest(t, h, id); latest != 2 {
		t.Fatalf("冲突不许产生新版本：latest = %d", latest)
	}
}

// 权限：board_propose 是**读类**（ReadOnly/PlanSafe 都 true），但仍与 board_apply 串行。
func TestBoardProposeToolPermissions(t *testing.T) {
	h := newArtifactHarness(t)
	tl := h.tools["board_propose"]
	if tl == nil {
		t.Fatal("board_propose 没注册到 NewArtifactTools")
	}
	ro, ok := tl.(interface{ ReadOnly() bool })
	if !ok {
		t.Fatal("board_propose 应嵌入 tools.BaseTool（ReadOnly() 是 plan 可见性的判据）")
	}
	if !ro.ReadOnly() {
		t.Fatal("board_propose 不写盘，ReadOnly 必须是 true（否则 plan 模式看不到提案）")
	}
	ps, ok := tl.(interface{ PlanSafe() bool })
	if !ok {
		t.Fatal("board_propose 应实现 PlanSafe()")
	}
	if !ps.PlanSafe() {
		t.Fatal("只读工具在 plan 模式应可见：PlanSafe() 必须是 true")
	}
	if tl.CanParallel() {
		t.Fatal("提案与同一个 Board 的编辑必须串行（读到的是同一份源码）")
	}
	ex, ok := tl.(interface{ Exposure() tools.ToolExposure })
	if !ok {
		t.Fatal("board_propose 应实现 Exposure()")
	}
	if ex.Exposure() != tools.ExposureDirect {
		t.Fatalf("Exposure() = %q, want %q（脚本要能编排它）", ex.Exposure(), tools.ExposureDirect)
	}
	// 两条工具的参数表必须同源：模型看到的 op 语义只有一份。
	applyParams := h.tools["board_apply"].Parameters()
	propParams := tl.Parameters()
	if !reflect.DeepEqual(applyParams, propParams) {
		t.Fatal("board_propose 的参数表应与 board_apply 完全一致（同一组 op）")
	}
}

// 提案绝不发 published 事件：bridge 用它推 artifact_published（前端清 busy / 标未读）。
// 反证同一条通道是活的（apply 发了一条），否则"没发"可能只是没接上。
func TestBoardProposeToolEmitsNoPublishedEvent(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "artifacts"), 0o755); err != nil {
		t.Fatal(err)
	}
	st, err := artifacts.Open(filepath.Join(root, ".artifacts"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var published []string
	ts := NewArtifactTools(ArtifactDeps{
		Root: root, WSKey: root, Store: st,
		Session:     func() string { return "s-1" },
		OnPublished: func(_, id string, v int) { published = append(published, fmt.Sprintf("%s@v%d", id, v)) },
	})
	byName := map[string]tools.Tool{}
	for _, tl := range ts {
		byName[tl.Name()] = tl
	}
	call := func(name, args string) map[string]any {
		t.Helper()
		tl := byName[name]
		if tl == nil {
			t.Fatalf("tool %s not built", name)
		}
		out, cerr := tl.Call(context.Background(), "", args)
		if cerr != nil {
			t.Fatalf("%s call error: %v", name, cerr)
		}
		var v map[string]any
		if err := json.Unmarshal([]byte(out), &v); err != nil {
			t.Fatalf("%s 回执不是 JSON: %v\n%s", name, err, out)
		}
		return v
	}
	if err := os.MkdirAll(filepath.Join(root, "artifacts", "bd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "artifacts", "bd", "board.json"), []byte(bdToolDoc("v1")), 0o644); err != nil {
		t.Fatal(err)
	}
	pub := call("artifact_publish", `{"entry":"artifacts/bd/board.json"}`)
	if pub["ok"] != true {
		t.Fatalf("发布布景失败: %v", pub)
	}
	id, _ := pub["artifact_id"].(string)
	published = nil

	prop := call("board_propose", `{"board_id":"`+id+`","ops":[{"op":"move_node","node_id":"n1","frame":{"x":40,"y":60}}]}`)
	if prop["ok"] != true {
		t.Fatalf("提案应成功: %v", prop)
	}
	if len(published) != 0 {
		t.Fatalf("提案不许发 published 事件: %v", published)
	}

	// 反证：同一条通道上 apply 确实会发事件（否则上面那条断言可能是空过）。
	if res := call("board_apply", `{"board_id":"`+id+`","ops":[{"op":"move_node","node_id":"n1","frame":{"x":40,"y":60}}]}`); res["ok"] != true {
		t.Fatalf("应用应成功: %v", res)
	}
	if len(published) != 1 || published[0] != id+"@v2" {
		t.Fatalf("apply 应发一条 published（%s@v2），实际 %v", id, published)
	}
}
