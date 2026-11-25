package artifacts

// board_ops_test.go —— 结构化 Board 编辑的纯函数（Design Workbench Phase 4，计划 §6.1）。
//
// 要钉住的六件事：
//  1. **每条 op 的合法路径**都真的改了该改的字段（move 只改 frame、remove 连带删
//     edge、connect 两端必须存在且不自连、title 非空）；
//  2. **每条拒绝理由都能被单独触发**，且错误串说得出是哪一条 op、为什么 —— 模型
//     靠 skipped 改 op，说不清原因等于让它瞎试；
//  3. **一条 op 都不成立时不产出文档**（out == nil）：调用方据此回 BAD_REQUEST，
//     而不是把"什么都没变"写成一版新文档；
//  4. **不 mutate 入参**（raw 字节与 ops 切片都不动）：bridge/工具在 apply 之后还要
//     用它们做回执与回滚；
//  5. **出口一定过 ValidateBoardDoc**：apply 的结果就是即将进版本库的字节；
//  6. **fail closed**：输入文档不合法 → error（一条 op 都不试），而不是"能改多少
//     改多少"。

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// bdOpsBase 起点文档：两个 card 节点 + 一条 n1→n2 的连线（id=e1）。
func bdOpsBase() string {
	return `{"schema":1,"title":"画布","viewport":{"x":0,"y":0,"k":1},"nodes":[` +
		bdCardNode("n1") + `,` + bdCardNode("n2") + `],"edges":[{"id":"e1","from":"n1","to":"n2","label":"依赖"}]}`
}

// bdPtr 取指针（BoardFramePatch 的字段是指针，"没给"与"给了 0"必须能区分）。
func bdPtr(v float64) *float64 { return &v }

// bdNodeOp add_node 的 node 载荷。
func bdNodeOp(n BoardNode) *BoardNode { return &n }

// bdApplyOK 应用一组 op，要求至少一条 applied，返回解出来的文档与 skipped。
func bdApplyOK(t *testing.T, raw string, ops ...BoardOp) (BoardDoc, []string) {
	t.Helper()
	out, applied, skipped, err := ApplyBoardOps([]byte(raw), ops)
	if err != nil {
		t.Fatalf("apply 不该报 error: %v（skipped=%v）", err, skipped)
	}
	if applied == 0 {
		t.Fatalf("期望至少一条 applied，实际全部被跳过: %v", skipped)
	}
	if err := ValidateBoardDoc(out); err != nil {
		t.Fatalf("apply 的输出必须合法: %v\n%s", err, out)
	}
	var doc BoardDoc
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("输出不是 BoardDoc: %v", err)
	}
	return doc, skipped
}

// bdApplySkipped 应用单条 op，要求被跳过（不 applied、不报错），返回跳过原因。
func bdApplySkipped(t *testing.T, raw string, op BoardOp) string {
	t.Helper()
	out, applied, skipped, err := ApplyBoardOps([]byte(raw), []BoardOp{op})
	if err != nil {
		t.Fatalf("单条非法 op 不该抛 error（应进 skipped）: %v", err)
	}
	if applied != 0 || out != nil {
		t.Fatalf("非法 op 不该 applied（applied=%d, out=%q）", applied, out)
	}
	if len(skipped) != 1 {
		t.Fatalf("skipped = %v，want 恰好 1 条", skipped)
	}
	if !strings.HasPrefix(skipped[0], "ops[0] ") {
		t.Fatalf("skipped 应带 ops[i] 前缀: %q", skipped[0])
	}
	return skipped[0]
}

// bdNodeByID 在文档里找节点（找不到返回 nil）。
func bdNodeByID(doc BoardDoc, id string) *BoardNode {
	for i := range doc.Nodes {
		if doc.Nodes[i].ID == id {
			return &doc.Nodes[i]
		}
	}
	return nil
}

// bdEdgeByID 在文档里找连线（找不到返回 nil）。
func bdEdgeByID(doc BoardDoc, id string) *BoardEdge {
	for i := range doc.Edges {
		if doc.Edges[i].ID == id {
			return &doc.Edges[i]
		}
	}
	return nil
}

// ——————————————————— schema（写盘总是当前版本 3） ———————————————————

// TestApplyBoardOpsWritesSchema2 对一份 schema 1 板做一次相对编辑，输出**总是当前 schema**。
//
// 为什么必须钉住：apply 是"改一处、重编码整份"的路径。如果它把原文档的 schema 原样带
// 回去，同一块板会"被 apply 过还是 1、被 save 过就是 3" —— 两种历史并存，前端要么两套
// 分支、要么某天静默丢 groups（计划 §2.10 统一写最新）。
func TestApplyBoardOpsWritesSchema2(t *testing.T) {
	raw := `{"schema":1,"title":"旧板","nodes":[` + bdCardNode("n1") + `]}`
	out, applied, skipped, err := ApplyBoardOps([]byte(raw), []BoardOp{
		{Op: "move_node", NodeID: "n1", Frame: &BoardFramePatch{X: bdPtr(40)}},
	})
	if err != nil {
		t.Fatalf("schema 1 板必须能 apply: %v", err)
	}
	if applied != 1 || len(skipped) != 0 {
		t.Fatalf("applied=%d skipped=%v，want 1/[]", applied, skipped)
	}
	if schema, serr := BoardDocSchema(out); serr != nil || schema != BoardSchema {
		t.Fatalf("apply 的输出 schema = %d, %v，want %d（统一写最新）:\n%s", schema, serr, BoardSchema, out)
	}
	doc, derr := DecodeBoardDoc(out)
	if derr != nil {
		t.Fatalf("输出不合法: %v", derr)
	}
	if n := bdNodeByID(doc, "n1"); n == nil || n.Frame.X != 40 {
		t.Fatalf("op 没生效或内容丢了: %+v", doc.Nodes)
	}
	if doc.Title != "旧板" {
		t.Fatalf("升级不改内容: title = %q", doc.Title)
	}
}

// TestApplyBoardOpsUpgradesSchema2 对一份 schema 2 板做一次相对编辑，输出必须是 schema 3。
//
// 这条钉的是"只改常量就以为升完级"的坑：schema 2 板解码后 doc.Schema 仍是 2，apply 直接
// marshal 就会把 2 原样写回去（前端显示已升级、磁盘还是 2）。
func TestApplyBoardOpsUpgradesSchema2(t *testing.T) {
	out, applied, _, err := ApplyBoardOps([]byte(bdSchema2FullDoc()), []BoardOp{
		{Op: "set_board_title", Title: "升级后的板"},
	})
	if err != nil || applied != 1 {
		t.Fatalf("apply 失败: applied=%d err=%v", applied, err)
	}
	if schema, serr := BoardDocSchema(out); serr != nil || schema != BoardSchema {
		t.Fatalf("schema 2 板 apply 后 schema = %d, %v，want %d（apply 必须写当前版本）:\n%s",
			schema, serr, BoardSchema, out)
	}
	doc, derr := DecodeBoardDoc(out)
	if derr != nil {
		t.Fatalf("输出不合法: %v", derr)
	}
	if doc.Title != "升级后的板" || len(doc.Groups) != 1 {
		t.Fatalf("op 与旧字段都要保留: title=%q groups=%d", doc.Title, len(doc.Groups))
	}
}

// TestApplyBoardOpsKeepsComments 评论不是 BoardOp 的编辑对象，但重编码不能把它们洗掉。
func TestApplyBoardOpsKeepsComments(t *testing.T) {
	raw := `{"schema":3,"title":"评审","nodes":[` + bdCardNode("n1") + `],"comments":[` +
		`{"id":"c1","x":10,"y":20,"body":"这里再紧一点","author":"阿珂","createdAt":1700000000000},` +
		`{"id":"c2","x":30,"y":40,"body":"已改","createdAt":1700000000001,"resolvedAt":1700000000002}]}`
	out, applied, _, err := ApplyBoardOps([]byte(raw), []BoardOp{
		{Op: "move_node", NodeID: "n1", Frame: &BoardFramePatch{X: bdPtr(40)}},
	})
	if err != nil || applied != 1 {
		t.Fatalf("apply 失败: applied=%d err=%v", applied, err)
	}
	doc, derr := DecodeBoardDoc(out)
	if derr != nil {
		t.Fatalf("输出不合法: %v", derr)
	}
	if len(doc.Comments) != 2 {
		t.Fatalf("comments 被洗掉了: %+v", doc.Comments)
	}
	if doc.Comments[0].Body != "这里再紧一点" || doc.Comments[0].Author != "阿珂" ||
		doc.Comments[1].ResolvedAt == nil || *doc.Comments[1].ResolvedAt != 1700000000002 {
		t.Fatalf("评论内容被改了: %+v", doc.Comments)
	}
}

// TestApplyBoardOpsKeepsSchema2Groups 一份带变体组的 schema 2 板做完全不相关的 op，
// 组与 variant 必须原样保留（重编码不能把它们洗掉）。
func TestApplyBoardOpsKeepsSchema2Groups(t *testing.T) {
	raw := bdSchema2FullDoc()
	out, applied, _, err := ApplyBoardOps([]byte(raw), []BoardOp{
		{Op: "set_board_title", Title: "改个名"},
	})
	if err != nil || applied != 1 {
		t.Fatalf("apply 失败: applied=%d err=%v", applied, err)
	}
	doc, derr := DecodeBoardDoc(out)
	if derr != nil {
		t.Fatalf("输出不合法: %v", derr)
	}
	if len(doc.Groups) != 1 || len(doc.Groups[0].Members) != 2 {
		t.Fatalf("groups 被洗掉了: %+v", doc.Groups)
	}
	for _, n := range doc.Nodes {
		if n.Variant == nil || n.Variant.GroupID != "vg_home" {
			t.Fatalf("variant 被洗掉了: %+v", n)
		}
		if n.Artifact == nil || n.Artifact.Viewport == nil {
			t.Fatalf("viewport 被洗掉了: %+v", n.Artifact)
		}
	}
}

// ————————————————————————————— add_node —————————————————————————————

func TestApplyBoardOpsAddNode(t *testing.T) {
	doc, skipped := bdApplyOK(t, bdOpsBase(), BoardOp{
		Op: "add_node",
		Node: bdNodeOp(BoardNode{
			ID:    "n3",
			Kind:  "card",
			Frame: BoardFrame{X: 10, Y: 20, W: 200, H: 100},
			Title: "新卡片",
		}),
	})
	if len(skipped) != 0 {
		t.Fatalf("合法 op 不该被跳过: %v", skipped)
	}
	n := bdNodeByID(doc, "n3")
	if n == nil {
		t.Fatalf("节点 n3 没加上: %+v", doc.Nodes)
	}
	if n.Title != "新卡片" || n.Frame.W != 200 {
		t.Fatalf("节点内容不对: %+v", n)
	}
	// 原有节点/连线/标题/视口都不能被顺手改掉。
	if doc.Title != "画布" {
		t.Fatalf("title 被改了: %q", doc.Title)
	}
	if doc.Viewport == nil || doc.Viewport.K != 1 {
		t.Fatalf("viewport 丢了: %+v", doc.Viewport)
	}
	if bdEdgeByID(doc, "e1") == nil {
		t.Fatal("原有连线被删了")
	}
}

// node_id + frame（部分）也能建节点：这是模型最自然的写法（它只有 id 和坐标）。
func TestApplyBoardOpsAddNodeFromNodeIDAndFrame(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{
		Op:     "add_node",
		NodeID: "n3",
		Node:   bdNodeOp(BoardNode{Kind: "note", Body: "便签"}),
		Frame:  &BoardFramePatch{X: bdPtr(300), Y: bdPtr(40), W: bdPtr(160), H: bdPtr(90)},
	})
	n := bdNodeByID(doc, "n3")
	if n == nil {
		t.Fatalf("节点没加上: %+v", doc.Nodes)
	}
	if n.Kind != "note" || n.Body != "便签" {
		t.Fatalf("kind/body 丢了: %+v", n)
	}
	if n.Frame != (BoardFrame{X: 300, Y: 40, W: 160, H: 90}) {
		t.Fatalf("frame = %+v", n.Frame)
	}
}

// frame 字段覆盖 node.frame（同一个语义的两种写法，op 级的更具体）。
func TestApplyBoardOpsAddNodeFrameOverridesNodeFrame(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{
		Op: "add_node",
		Node: bdNodeOp(BoardNode{
			ID: "n3", Kind: "card", Frame: BoardFrame{X: 1, Y: 2, W: 3, H: 4},
		}),
		Frame: &BoardFramePatch{X: bdPtr(99)},
	})
	n := bdNodeByID(doc, "n3")
	if n == nil || n.Frame.X != 99 || n.Frame.W != 3 {
		t.Fatalf("frame 覆盖不生效: %+v", n)
	}
}

// artifact 节点必须带完整引用（artifactId/version>0/entry），否则旧 Board 复现不了。
func TestApplyBoardOpsAddNodeArtifact(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{
		Op: "add_node",
		Node: bdNodeOp(BoardNode{
			ID:    "a1",
			Kind:  "artifact",
			Frame: BoardFrame{X: 0, Y: 0, W: 480, H: 320},
			Artifact: &BoardArtifactRef{
				ArtifactID: "art_0123abcd",
				Version:    3,
				Entry:      "artifacts/landing/index.html",
			},
		}),
	})
	n := bdNodeByID(doc, "a1")
	if n == nil || n.Artifact == nil {
		t.Fatalf("artifact 节点没加上: %+v", n)
	}
	if n.Artifact.Version != 3 || n.Artifact.Entry != "artifacts/landing/index.html" {
		t.Fatalf("artifact 引用不对: %+v", n.Artifact)
	}
}

// add_node 带 version=0（跟随最新）必须能落地，且后续 ops 不会把它改成具体版本。
//
// 为什么钉"后续 ops 不动引用"：Agent/工具常在一批 ops 里先加节点再 move —— 如果哪一步
// 顺手把引用重建成 {version:0} 之外的形状（或补一个 latest），"跟随最新"就变成隐式 pin，
// 用户再也追不上新版本。
func TestApplyBoardOpsFollowLatestSurvivesOtherOps(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(),
		BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{
			ID: "a1", Kind: "artifact", Frame: BoardFrame{X: 0, Y: 0, W: 480, H: 320},
			Artifact: &BoardArtifactRef{ArtifactID: "art_0123abcd", Version: 0, Entry: "artifacts/landing/index.html"},
		})},
		BoardOp{Op: "move_node", NodeID: "a1", Frame: &BoardFramePatch{X: bdPtr(40)}},
		BoardOp{Op: "connect", From: "a1", To: "n1", EdgeID: "e2"},
	)
	n := bdNodeByID(doc, "a1")
	if n == nil || n.Artifact == nil {
		t.Fatalf("节点丢了: %+v", n)
	}
	if n.Artifact.Version != 0 {
		t.Fatalf("version=0 必须保留（跟随最新），实际 %d", n.Artifact.Version)
	}
	out, merr := json.Marshal(doc)
	if merr != nil {
		t.Fatalf("重编码失败: %v", merr)
	}
	if err := ValidateBoardDoc(out); err != nil {
		t.Fatalf("含 version=0 的文档必须能通过校验: %v", err)
	}
}

// camelCase 写法（Phase 3 前端直接发 TS 对象）必须能定位节点，否则 UI 拖拽会静默无效。
func TestApplyBoardOpsCamelCaseAliases(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{
		Op:          "move_node",
		NodeIDCamel: "n1",
		Frame:       &BoardFramePatch{X: bdPtr(50)},
	})
	if n := bdNodeByID(doc, "n1"); n == nil || n.Frame.X != 50 {
		t.Fatalf("nodeId 别名没生效: %+v", n)
	}
	doc, _ = bdApplyOK(t, bdOpsBase(), BoardOp{
		Op: "connect", From: "n1", To: "n2", EdgeIDCamel: "e9",
	})
	if bdEdgeByID(doc, "e9") == nil {
		t.Fatalf("edgeId 别名没生效: %+v", doc.Edges)
	}
}

func TestApplyBoardOpsAddNodeRejects(t *testing.T) {
	okFrame := BoardFrame{X: 0, Y: 0, W: 10, H: 10}
	cases := []struct {
		name string
		op   BoardOp
		want string
	}{
		{
			name: "缺少 node",
			op:   BoardOp{Op: "add_node", NodeID: "n3"},
			want: "缺少 node",
		},
		{
			name: "重复 id",
			op:   BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{ID: "n1", Kind: "card", Frame: okFrame})},
			want: "已存在",
		},
		{
			name: "缺少 id",
			op:   BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{Kind: "card", Frame: okFrame})},
			want: "缺少节点 id",
		},
		{
			name: "node.id 与 node_id 冲突",
			op: BoardOp{
				Op:     "add_node",
				NodeID: "n9",
				Node:   bdNodeOp(BoardNode{ID: "n3", Kind: "card", Frame: okFrame}),
			},
			want: "不一致",
		},
		{
			name: "node_id 与 nodeId 冲突",
			op: BoardOp{
				Op: "add_node", NodeID: "n3", NodeIDCamel: "n4",
				Node: bdNodeOp(BoardNode{Kind: "card", Frame: okFrame}),
			},
			want: "不一致",
		},
		{
			name: "frame 宽度为 0",
			op:   BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{ID: "n3", Kind: "card", Frame: BoardFrame{X: 0, Y: 0, W: 0, H: 10}})},
			want: "frame 非法",
		},
		{
			name: "frame 缺省",
			op:   BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{ID: "n3", Kind: "card"})},
			want: "frame 非法",
		},
		{
			name: "未知 kind",
			op:   BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{ID: "n3", Kind: "sticky", Frame: okFrame})},
			want: "不认识",
		},
		{
			name: "artifact 缺引用",
			op:   BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{ID: "a1", Kind: "artifact", Frame: okFrame})},
			want: "必须带 artifact 引用",
		},
		{
			// 0 是合法的 follow latest（P0-4）；只有负版本是坏数据。
			name: "artifact 版本为负数",
			op: BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{
				ID: "a1", Kind: "artifact", Frame: okFrame,
				Artifact: &BoardArtifactRef{ArtifactID: "art_1", Version: -1, Entry: "artifacts/x/index.html"},
			})},
			want: "artifact.version",
		},
		{
			name: "artifact 缺 entry",
			op: BoardOp{Op: "add_node", Node: bdNodeOp(BoardNode{
				ID: "a1", Kind: "artifact", Frame: okFrame,
				Artifact: &BoardArtifactRef{ArtifactID: "art_1", Version: 1},
			})},
			want: "artifact.entry",
		},
		{
			name: "frame patch 的 w 为 0",
			op: BoardOp{
				Op: "add_node", NodeID: "n3",
				Node:  bdNodeOp(BoardNode{Kind: "card", Frame: okFrame}),
				Frame: &BoardFramePatch{W: bdPtr(0)},
			},
			want: "frame.w",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// ————————————————————————————— move_node —————————————————————————————

func TestApplyBoardOpsMoveNodeOnlyTouchesFrame(t *testing.T) {
	before := bdOpsBase()
	doc, _ := bdApplyOK(t, before, BoardOp{
		Op:     "move_node",
		NodeID: "n1",
		Frame:  &BoardFramePatch{X: bdPtr(400), Y: bdPtr(120), W: bdPtr(300), H: bdPtr(150)},
	})
	n := bdNodeByID(doc, "n1")
	if n == nil {
		t.Fatal("节点没了")
	}
	if n.Frame != (BoardFrame{X: 400, Y: 120, W: 300, H: 150}) {
		t.Fatalf("frame = %+v", n.Frame)
	}
	// 文案/色调/kind 都不该被 move 顺手改掉（"拖动"不是"重写节点"）。
	if n.Kind != "card" || n.Title != "卡片" || n.Tone != "blue" || n.Body != "正文" {
		t.Fatalf("move 改了 frame 之外的东西: %+v", n)
	}
	if bdNodeByID(doc, "n2") == nil || bdEdgeByID(doc, "e1") == nil {
		t.Fatal("别的节点/连线被改了")
	}
}

// 只给 w（"把这张卡变宽"）不能把节点拽到 (0,0) —— 这是 BoardFramePatch 存在的理由。
func TestApplyBoardOpsMoveNodePartialFrame(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{
		Op:     "move_node",
		NodeID: "n1",
		Frame:  &BoardFramePatch{W: bdPtr(320)},
	})
	n := bdNodeByID(doc, "n1")
	if n == nil {
		t.Fatal("节点没了")
	}
	// bdCardNode 的 frame 是 {x:0,y:0,w:196,h:104}；只改 w。
	if n.Frame != (BoardFrame{X: 0, Y: 0, W: 320, H: 104}) {
		t.Fatalf("frame = %+v，只该改 w", n.Frame)
	}
}

func TestApplyBoardOpsMoveNodeRejects(t *testing.T) {
	nan := bdPtr(0)
	*nan = nan64()
	cases := []struct {
		name string
		op   BoardOp
		want string
	}{
		{"缺 node_id", BoardOp{Op: "move_node", Frame: &BoardFramePatch{X: bdPtr(1)}}, "缺少 node_id"},
		{"节点不存在", BoardOp{Op: "move_node", NodeID: "zz", Frame: &BoardFramePatch{X: bdPtr(1)}}, "不存在"},
		{"缺 frame", BoardOp{Op: "move_node", NodeID: "n1"}, "缺少 frame"},
		{"w 为负", BoardOp{Op: "move_node", NodeID: "n1", Frame: &BoardFramePatch{W: bdPtr(-5)}}, "frame.w"},
		{"h 为 0", BoardOp{Op: "move_node", NodeID: "n1", Frame: &BoardFramePatch{H: bdPtr(0)}}, "frame.h"},
		{"x 为 NaN", BoardOp{Op: "move_node", NodeID: "n1", Frame: &BoardFramePatch{X: nan}}, "frame.x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// ———————————————————————————— remove_node ————————————————————————————

// 删节点必须连带删掉引用它的连线：留着就是悬空 edge，出口校验会拒，用户看到的是
// "删不掉一个节点"。
func TestApplyBoardOpsRemoveNodeClearsEdges(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{Op: "remove_node", NodeID: "n1"})
	if bdNodeByID(doc, "n1") != nil {
		t.Fatal("节点 n1 还在")
	}
	if bdNodeByID(doc, "n2") == nil {
		t.Fatal("节点 n2 被误删")
	}
	if len(doc.Edges) != 0 {
		t.Fatalf("引用 n1 的连线没被删: %+v", doc.Edges)
	}
}

// 只删连线另一端引用的节点时，其它连线要留着（不能"删一个清全部"）。
func TestApplyBoardOpsRemoveNodeKeepsUnrelatedEdges(t *testing.T) {
	raw := `{"schema":1,"nodes":[` + bdCardNode("n1") + `,` + bdCardNode("n2") + `,` + bdCardNode("n3") +
		`],"edges":[{"id":"e1","from":"n1","to":"n2"},{"id":"e2","from":"n2","to":"n3"}]}`
	doc, _ := bdApplyOK(t, raw, BoardOp{Op: "remove_node", NodeID: "n1"})
	if bdEdgeByID(doc, "e1") != nil {
		t.Fatal("e1 引用了被删的 n1，应该删掉")
	}
	if bdEdgeByID(doc, "e2") == nil {
		t.Fatal("e2 与被删节点无关，不该删")
	}
}

func TestApplyBoardOpsRemoveNodeRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
		want string
	}{
		{"缺 node_id", BoardOp{Op: "remove_node"}, "缺少 node_id"},
		{"节点不存在", BoardOp{Op: "remove_node", NodeID: "zz"}, "不存在"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// ———————————————————————————— reorder_node ————————————————————————————

// bdOpsBase3 三节点起点：nodes = [n1,n2,n3]。
//
// 重排要在三节点的板子上测：两节点的板子上"挪到开头"与"挪到末尾"是同一件事，
// 顺序写错了也看不出来。
func bdOpsBase3() string {
	return `{"schema":1,"title":"画布","viewport":{"x":0,"y":0,"k":1},"nodes":[` +
		bdCardNode("n1") + `,` + bdCardNode("n2") + `,` + bdCardNode("n3") + `],` +
		`"edges":[{"id":"e1","from":"n1","to":"n2","label":"依赖"}]}`
}

// bdNodeIDs 文档里的节点顺序 = 层级顺序（末尾画在最上）。
func bdNodeIDs(doc BoardDoc) []string {
	ids := make([]string, 0, len(doc.Nodes))
	for _, n := range doc.Nodes {
		ids = append(ids, n.ID)
	}
	return ids
}

// bdWantIDs 断言节点顺序（失败时直接打印实际顺序，省一次重跑）。
func bdWantIDs(t *testing.T, doc BoardDoc, want ...string) {
	t.Helper()
	if got := bdNodeIDs(doc); !reflect.DeepEqual(got, want) {
		t.Fatalf("节点顺序 = %v，want %v", got, want)
	}
}

// front → nodes 末尾（画在最上）；back → 开头（画在最下）。层级 = 数组顺序。
func TestApplyBoardOpsReorderNodeFrontBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
		want []string
	}{
		{"首个挪到最上", BoardOp{Op: "reorder_node", NodeID: "n1", To: "front"}, []string{"n2", "n3", "n1"}},
		{"末尾挪到最下", BoardOp{Op: "reorder_node", NodeID: "n3", To: "back"}, []string{"n3", "n1", "n2"}},
		{"中间挪到最上", BoardOp{Op: "reorder_node", NodeID: "n2", To: "front"}, []string{"n1", "n3", "n2"}},
		{"中间挪到最下", BoardOp{Op: "reorder_node", NodeID: "n2", To: "back"}, []string{"n2", "n1", "n3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, skipped := bdApplyOK(t, bdOpsBase3(), tc.op)
			if len(skipped) != 0 {
				t.Fatalf("合法 op 不该被跳过: %v", skipped)
			}
			bdWantIDs(t, doc, tc.want...)
		})
	}
}

// 重排只动顺序：节点内容（frame/文案/tone/artifact 引用）、连线、标题、视口一个字段
// 都不能变 —— 否则"调个层级"会变成一次内容改动，进历史后没法只撤层级。
func TestApplyBoardOpsReorderNodeKeepsContent(t *testing.T) {
	var before BoardDoc
	if err := json.Unmarshal([]byte(bdOpsBase3()), &before); err != nil {
		t.Fatal(err)
	}
	doc, _ := bdApplyOK(t, bdOpsBase3(), BoardOp{Op: "reorder_node", NodeID: "n1", To: "front"})
	if got, want := bdNodeByID(doc, "n1"), bdNodeByID(before, "n1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("节点内容被改了:\nbefore=%+v\nafter =%+v", want, got)
	}
	if !reflect.DeepEqual(doc.Edges, before.Edges) {
		t.Fatalf("连线被改了: %+v", doc.Edges)
	}
	if doc.Title != before.Title || !reflect.DeepEqual(doc.Viewport, before.Viewport) {
		t.Fatalf("标题/视口被改了: %+v", doc)
	}
}

// 已经在端点 = noop（skipped，不算 applied）：不产出文档，原因说得出是哪一端。
func TestApplyBoardOpsReorderNodeEndpointNoop(t *testing.T) {
	one := `{"schema":1,"nodes":[` + bdCardNode("n1") + `]}`
	for _, tc := range []struct {
		name string
		raw  string
		op   BoardOp
		want string
	}{
		{"front 已在最上", bdOpsBase3(), BoardOp{Op: "reorder_node", NodeID: "n3", To: "front"}, "已经在最上层"},
		{"back 已在最下", bdOpsBase3(), BoardOp{Op: "reorder_node", NodeID: "n1", To: "back"}, "已经在最下层"},
		// 单节点板子：既是开头也是末尾，两个方向都没得挪（下标 0 == len-1）。
		{"单节点 front", one, BoardOp{Op: "reorder_node", NodeID: "n1", To: "front"}, "已经在最上层"},
		{"单节点 back", one, BoardOp{Op: "reorder_node", NodeID: "n1", To: "back"}, "已经在最下层"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, tc.raw, tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// 端点判定看的是**当前**顺序（同一批里先 front 再 back 是两条都生效）。
func TestApplyBoardOpsReorderNodeSequential(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase3(),
		BoardOp{Op: "reorder_node", NodeID: "n1", To: "front"},
		BoardOp{Op: "reorder_node", NodeID: "n1", To: "back"},
	)
	bdWantIDs(t, doc, "n1", "n2", "n3")
}

func TestApplyBoardOpsReorderNodeRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
		want string
	}{
		{"缺 node_id", BoardOp{Op: "reorder_node", To: "front"}, "缺少 node_id"},
		{"缺 to", BoardOp{Op: "reorder_node", NodeID: "n1"}, "缺少 to"},
		{"to 不认识", BoardOp{Op: "reorder_node", NodeID: "n1", To: "top"}, "不认识"},
		// 大小写也拒：前端 applyBoardOps 认的是字面量 'front'|'back'，服务端放宽就成了
		// "服务端 applied、UI 没动"这种只在特定输入下复现的差异。
		{"to 大小写不匹配", BoardOp{Op: "reorder_node", NodeID: "n1", To: "Front"}, "不认识"},
		{"节点不存在", BoardOp{Op: "reorder_node", NodeID: "zz", To: "front"}, "不存在"},
		{"node_id 与 nodeId 冲突", BoardOp{Op: "reorder_node", NodeID: "n1", NodeIDCamel: "n2", To: "front"}, "不一致"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase3(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// 前端发的是 nodeId（TS 对象直接序列化），别名必须能定位节点，否则 UI 的重排静默无效。
func TestApplyBoardOpsReorderNodeCamelCase(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase3(), BoardOp{Op: "reorder_node", NodeIDCamel: "n1", To: "front"})
	bdWantIDs(t, doc, "n2", "n3", "n1")
}

// 与其他 op 混在一批：按顺序应用，坏的那条只带走自己（带序号），出口仍然合法。
func TestApplyBoardOpsReorderNodeMixedBatch(t *testing.T) {
	out, applied, skipped, err := ApplyBoardOps([]byte(bdOpsBase3()), []BoardOp{
		{Op: "move_node", NodeID: "n3", Frame: &BoardFramePatch{X: bdPtr(40), Y: bdPtr(50)}},
		{Op: "reorder_node", NodeID: "n1", To: "front"},
		{Op: "reorder_node", NodeID: "zz", To: "back"},
		{Op: "set_board_title", Title: "排好了"},
	})
	if err != nil {
		t.Fatalf("不该报 error: %v", err)
	}
	if applied != 3 {
		t.Fatalf("applied = %d，want 3", applied)
	}
	if len(skipped) != 1 || !strings.HasPrefix(skipped[0], "ops[2] reorder_node:") {
		t.Fatalf("skipped = %v", skipped)
	}
	if err := ValidateBoardDoc(out); err != nil {
		t.Fatalf("输出必须合法: %v", err)
	}
	var doc BoardDoc
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	bdWantIDs(t, doc, "n2", "n3", "n1")
	if n := bdNodeByID(doc, "n3"); n == nil || n.Frame.X != 40 || n.Frame.Y != 50 {
		t.Fatalf("同批的 move_node 没生效: %+v", n)
	}
	if doc.Title != "排好了" {
		t.Fatalf("同批的 set_board_title 没生效: %q", doc.Title)
	}
	if bdEdgeByID(doc, "e1") == nil {
		t.Fatal("重排不该动连线")
	}
}

// 未知/空/元素级拒绝文案里的支持列表必须包含 reorder_node：模型靠这句话决定下一步，
// 漏了它就会以为重排不受支持，转而用 move_node 去猜。
func TestApplyBoardOpsHintListsReorderNode(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
	}{
		{"未知 op", BoardOp{Op: "teleport_node"}},
		{"空 op", BoardOp{}},
		{"元素级 op", BoardOp{Op: "update_element", ID: "el-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase3(), tc.op)
			if !strings.Contains(why, "reorder_node") {
				t.Fatalf("拒绝文案的支持列表应包含 reorder_node: %q", why)
			}
		})
	}
}

// reorder_node 复用 to 字段（不新增字段）：DecodeBoardOps 必须原样解出来，并且解出来
// 的 op 能直接喂给 ApplyBoardOps（bridge / board_apply 走的就是这两步）。
func TestDecodeBoardOpsReorderNode(t *testing.T) {
	ops, err := DecodeBoardOps(json.RawMessage(`[{"op":"reorder_node","nodeId":"n1","to":"front"}]`))
	if err != nil {
		t.Fatalf("解码失败: %v", err)
	}
	if len(ops) != 1 || ops[0].To != "front" || ops[0].NodeIDCamel != "n1" {
		t.Fatalf("to/nodeId 没解出来: %+v", ops)
	}
	out, applied, skipped, err := ApplyBoardOps([]byte(bdOpsBase3()), ops)
	if err != nil || applied != 1 || len(skipped) != 0 {
		t.Fatalf("解码后的 op 应用失败: err=%v applied=%d skipped=%v", err, applied, skipped)
	}
	var doc BoardDoc
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	bdWantIDs(t, doc, "n2", "n3", "n1")
}

// ————————————————————————————— connect —————————————————————————————

// edge id 缺省时服务端分配，且是确定性的（e1 已被占 → e2）。
func TestApplyBoardOpsConnectAllocatesEdgeID(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{Op: "connect", From: "n2", To: "n1", Label: " 回边 "})
	e := bdEdgeByID(doc, "e2")
	if e == nil {
		t.Fatalf("没分配到 e2: %+v", doc.Edges)
	}
	if e.From != "n2" || e.To != "n1" {
		t.Fatalf("端点不对: %+v", e)
	}
	if e.Label != "回边" {
		t.Fatalf("label 应去空白: %q", e.Label)
	}
}

func TestApplyBoardOpsConnectExplicitEdgeID(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{Op: "connect", From: "n1", To: "n2", EdgeID: "dep-2"})
	if bdEdgeByID(doc, "dep-2") == nil {
		t.Fatalf("显式 edge id 没生效: %+v", doc.Edges)
	}
	// 同一对节点之间允许再连一条（不同语义的依赖是合法的），不合并。
	if len(doc.Edges) != 2 {
		t.Fatalf("edges = %+v，want 2 条", doc.Edges)
	}
}

func TestApplyBoardOpsConnectRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
		want string
	}{
		{"缺 from", BoardOp{Op: "connect", To: "n2"}, "缺少 from/to"},
		{"缺 to", BoardOp{Op: "connect", From: "n1"}, "缺少 from/to"},
		{"自连", BoardOp{Op: "connect", From: "n1", To: "n1"}, "不能自连"},
		{"from 不存在", BoardOp{Op: "connect", From: "zz", To: "n2"}, "不存在的节点"},
		{"to 不存在", BoardOp{Op: "connect", From: "n1", To: "zz"}, "不存在的节点"},
		{"edge id 重复", BoardOp{Op: "connect", From: "n1", To: "n2", EdgeID: "e1"}, "已存在"},
		{"edge_id 与 edgeId 冲突", BoardOp{Op: "connect", From: "n1", To: "n2", EdgeID: "e7", EdgeIDCamel: "e8"}, "不一致"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// ———————————————————————————— disconnect ————————————————————————————

func TestApplyBoardOpsDisconnect(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{Op: "disconnect", EdgeID: "e1"})
	if len(doc.Edges) != 0 {
		t.Fatalf("连线没删: %+v", doc.Edges)
	}
	// 只删线，节点必须留着（disconnect ≠ 删节点）。
	if bdNodeByID(doc, "n1") == nil || bdNodeByID(doc, "n2") == nil {
		t.Fatal("节点被误删")
	}
}

func TestApplyBoardOpsDisconnectRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
		want string
	}{
		{"缺 edge_id", BoardOp{Op: "disconnect"}, "缺少 edge_id"},
		{"连线不存在", BoardOp{Op: "disconnect", EdgeID: "zz"}, "不存在"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// ——————————————————————————— set_board_title ———————————————————————————

func TestApplyBoardOpsSetBoardTitle(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(), BoardOp{Op: "set_board_title", Title: "  新画布  "})
	if doc.Title != "新画布" {
		t.Fatalf("title = %q，want 去空白后的 新画布", doc.Title)
	}
	// 只改标题，节点/连线不动。
	if len(doc.Nodes) != 2 || len(doc.Edges) != 1 {
		t.Fatalf("标题 op 改动了别的东西: %+v", doc)
	}
}

func TestApplyBoardOpsSetBoardTitleRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
		want string
	}{
		{"空标题", BoardOp{Op: "set_board_title"}, "标题不能为空"},
		{"纯空白", BoardOp{Op: "set_board_title", Title: "   "}, "标题不能为空"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// ——————————————————————— 元素级 / 未知 op 的明确拒绝 ———————————————————————

// 元素级 op 本轮不实现，但拒绝必须"认得并指路"：模型的直觉是 update_element，
// 回一句"未知 op"会让它换个拼写再试一次。
func TestApplyBoardOpsElementOpsRejectedWithHint(t *testing.T) {
	for _, name := range []string{"add_element", "update_element", "remove_element"} {
		t.Run(name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), BoardOp{Op: name, ID: "el-1"})
			if !strings.Contains(why, "未实现") || !strings.Contains(why, "artifact_design_apply") {
				t.Fatalf("拒绝原因应说明未实现并指向 artifact_design_apply: %q", why)
			}
		})
	}
}

func TestApplyBoardOpsUnknownOpRejected(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   BoardOp
		want string
	}{
		{"未知 op", BoardOp{Op: "teleport_node"}, "未知 op"},
		{"空 op", BoardOp{Op: "  "}, "op 为空"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			why := bdApplySkipped(t, bdOpsBase(), tc.op)
			if !strings.Contains(why, tc.want) {
				t.Fatalf("跳过原因应提到 %q: %q", tc.want, why)
			}
		})
	}
}

// ——————————————————————————— 批量语义 ———————————————————————————

// 一条坏 op 不能带走整批：好的一条照常应用，坏的进 skipped（带序号）。
func TestApplyBoardOpsMixedAppliedAndSkipped(t *testing.T) {
	out, applied, skipped, err := ApplyBoardOps([]byte(bdOpsBase()), []BoardOp{
		{Op: "move_node", NodeID: "n1", Frame: &BoardFramePatch{X: bdPtr(77)}},
		{Op: "move_node", NodeID: "zz", Frame: &BoardFramePatch{X: bdPtr(1)}},
		{Op: "set_board_title", Title: "排好了"},
	})
	if err != nil {
		t.Fatalf("不该报 error: %v", err)
	}
	if applied != 2 {
		t.Fatalf("applied = %d，want 2", applied)
	}
	if len(skipped) != 1 || !strings.HasPrefix(skipped[0], "ops[1] move_node:") {
		t.Fatalf("skipped = %v", skipped)
	}
	if err := ValidateBoardDoc(out); err != nil {
		t.Fatalf("输出必须合法: %v", err)
	}
	var doc BoardDoc
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if n := bdNodeByID(doc, "n1"); n == nil || n.Frame.X != 77 {
		t.Fatalf("合法 op 没生效: %+v", n)
	}
	if doc.Title != "排好了" {
		t.Fatalf("title = %q", doc.Title)
	}
}

// 一条都没成 → 不产出文档（调用方据此回 BAD_REQUEST，而不是写一版没变化的新版本）。
func TestApplyBoardOpsAllSkippedProducesNoDoc(t *testing.T) {
	out, applied, skipped, err := ApplyBoardOps([]byte(bdOpsBase()), []BoardOp{
		{Op: "remove_node", NodeID: "zz"},
		{Op: "disconnect", EdgeID: "zz"},
	})
	if err != nil {
		t.Fatalf("语义错误不该抛 error: %v", err)
	}
	if out != nil {
		t.Fatalf("一条都没应用上时不该返回文档: %s", out)
	}
	if applied != 0 {
		t.Fatalf("applied = %d", applied)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %v，want 2 条", skipped)
	}
}

// op 按顺序应用：先加再移，移的是刚加的那个节点。
func TestApplyBoardOpsSequential(t *testing.T) {
	doc, _ := bdApplyOK(t, bdOpsBase(),
		BoardOp{Op: "add_node", NodeID: "n3", Node: bdNodeOp(BoardNode{Kind: "card", Frame: BoardFrame{X: 0, Y: 0, W: 10, H: 10}})},
		BoardOp{Op: "move_node", NodeID: "n3", Frame: &BoardFramePatch{X: bdPtr(500), Y: bdPtr(500)}},
	)
	n := bdNodeByID(doc, "n3")
	if n == nil || n.Frame.X != 500 || n.Frame.Y != 500 {
		t.Fatalf("顺序应用失败: %+v", n)
	}
}

// 删光节点：nodes 必须仍是 `[]`（不是 null），否则下一次 get 直接 BOARD_INVALID。
func TestApplyBoardOpsRemoveAllNodesKeepsEmptyArray(t *testing.T) {
	out, applied, _, err := ApplyBoardOps([]byte(`{"schema":1,"nodes":[`+bdCardNode("n1")+`]}`),
		[]BoardOp{{Op: "remove_node", NodeID: "n1"}})
	if err != nil {
		t.Fatalf("不该报 error: %v", err)
	}
	if applied != 1 {
		t.Fatalf("applied = %d", applied)
	}
	if !strings.Contains(string(out), `"nodes":[]`) {
		t.Fatalf("空节点应序列化成 []: %s", out)
	}
	if err := ValidateBoardDoc(out); err != nil {
		t.Fatalf("空板必须合法: %v", err)
	}
}

// ——————————————————————————— 入参校验 / 不 mutate ———————————————————————————

func TestApplyBoardOpsInvalidInput(t *testing.T) {
	bad := []struct {
		name string
		raw  string
		want error
	}{
		{"空文档", "", ErrBoardInvalid},
		{"不是 JSON", "not json", ErrBoardInvalid},
		{"schema 缺失", `{"nodes":[]}`, ErrBoardInvalid},
		{"nodes 为 null", `{"schema":1,"nodes":null}`, ErrBoardInvalid},
		{"未知字段", `{"schema":1,"nodes":[],"lanes":[]}`, ErrBoardInvalid},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			out, applied, _, err := ApplyBoardOps([]byte(tc.raw), []BoardOp{{Op: "set_board_title", Title: "x"}})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v，want %v", err, tc.want)
			}
			if out != nil || applied != 0 {
				t.Fatalf("坏文档不该产出任何东西: out=%q applied=%d", out, applied)
			}
		})
	}

	if _, _, _, err := ApplyBoardOps([]byte(bdOpsBase()), nil); !errors.Is(err, ErrBoardOpInvalid) {
		t.Fatalf("空 ops 应回 ErrBoardOpInvalid: %v", err)
	}
	many := make([]BoardOp, BoardMaxOps+1)
	for i := range many {
		many[i] = BoardOp{Op: "set_board_title", Title: "x"}
	}
	if _, _, _, err := ApplyBoardOps([]byte(bdOpsBase()), many); !errors.Is(err, ErrBoardOpInvalid) {
		t.Fatalf("超量 ops 应回 ErrBoardOpInvalid: %v", err)
	}
}

// 纯函数的硬约束：raw 与 ops 一个字节都不能被改（bridge 失败时要拿它们回滚/回执）。
func TestApplyBoardOpsDoesNotMutateInput(t *testing.T) {
	raw := bdOpsBase()
	rawCopy := append([]byte(nil), raw...)
	ops := []BoardOp{
		{
			Op:     "add_node",
			NodeID: "a1",
			Node: bdNodeOp(BoardNode{
				Kind: "artifact", Frame: BoardFrame{X: 1, Y: 2, W: 30, H: 40},
				Artifact: &BoardArtifactRef{ArtifactID: "art_1", Version: 2, Entry: "artifacts/x/index.html"},
			}),
		},
		{Op: "move_node", NodeID: "n1", Frame: &BoardFramePatch{X: bdPtr(9), Y: bdPtr(9)}},
		{Op: "remove_node", NodeID: "n2"},
		{Op: "set_board_title", Title: "改过的标题"},
	}
	opsCopy := deepCopyOps(t, ops)

	if _, _, _, err := ApplyBoardOps([]byte(raw), ops); err != nil {
		t.Fatalf("apply 失败: %v", err)
	}
	if string(raw) != string(rawCopy) {
		t.Fatalf("raw 被改了:\nbefore=%s\nafter =%s", rawCopy, raw)
	}
	if !reflect.DeepEqual(ops, opsCopy) {
		t.Fatalf("ops 被改了:\nbefore=%+v\nafter =%+v", opsCopy, ops)
	}
}

// deepCopyOps 用 JSON 往返做深拷贝（比手写逐字段拷贝更不容易漏）。
func deepCopyOps(t *testing.T, ops []BoardOp) []BoardOp {
	t.Helper()
	b, err := json.Marshal(ops)
	if err != nil {
		t.Fatal(err)
	}
	var out []BoardOp
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// ————————————————————————————— DecodeBoardOps —————————————————————————————

func TestDecodeBoardOps(t *testing.T) {
	ops, err := DecodeBoardOps(json.RawMessage(
		`[{"op":"add_node","node_id":"n3","node":{"kind":"card","frame":{"x":0,"y":0,"w":10,"h":10}}},` +
			`{"op":"move_node","nodeId":"n1","frame":{"x":5}}]`))
	if err != nil {
		t.Fatalf("合法 ops 解码失败: %v", err)
	}
	if len(ops) != 2 {
		t.Fatalf("ops = %d", len(ops))
	}
	if ops[0].Node == nil || ops[0].Node.Kind != "card" {
		t.Fatalf("node 没解出来: %+v", ops[0])
	}
	if ops[1].NodeIDCamel != "n1" || ops[1].Frame == nil || ops[1].Frame.X == nil || *ops[1].Frame.X != 5 {
		t.Fatalf("部分 frame 没解出来: %+v", ops[1])
	}
}

func TestDecodeBoardOpsRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"null", `null`, "ops 为空"},
		{"空数组", `[]`, "ops 为空"},
		{"不是数组", `{"op":"add_node"}`, "必须是 BoardOp 数组"},
		{"未知字段", `[{"op":"move_node","node_id":"n1","fram":{"x":1}}]`, "形状不合法"},
		{"node 里未知字段", `[{"op":"add_node","node":{"kind":"card","frame":{"x":0,"y":0,"w":1,"h":1},"zzz":1}}]`, "形状不合法"},
		{"元素不是对象", `[1]`, "形状不合法"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeBoardOps(json.RawMessage(tc.raw))
			if err == nil {
				t.Fatal("应拒绝")
			}
			if !errors.Is(err, ErrBoardOpInvalid) {
				t.Fatalf("err 应 Is(ErrBoardOpInvalid): %v", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误串应提到 %q: %v", tc.want, err)
			}
		})
	}
}

// nan64 造一个 NaN（JSON 写不出 NaN，但 Go 侧构造的 BoardOp 可以）。
func nan64() float64 {
	var z float64
	return z / z
}
