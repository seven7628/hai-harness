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
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
