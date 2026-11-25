package artifacts

// board_ops.go —— Board 的结构化编辑（Design Workbench Phase 4，计划 §6.1）。
//
// 为什么需要一层 op 而不是让调用方交整份 board.json：
//   - 前端拖一个节点只改 frame；交整份文档意味着"这一版没看到的字段"会被旧值覆盖，
//     两个人（用户 + Agent）同时改就会互相吃掉对方的改动；
//   - Agent 不该重写整份 JSON：模型生成 4 MiB 文档既贵又容易漏字段，而"把这三张卡
//     排成一行"本来就是几条相对编辑；
//   - op 的语义可以被**逐条**判定：一条不合法只跳过那一条，其余照常应用（skipped），
//     而不是整批失败 —— 但"一条都没成"必须失败，否则会写出一版什么都没变的新文档。
//
// 三条纪律（改这个文件前先读）：
//  1. **纯函数**：不碰磁盘、不碰版本库、不改入参。写序（原子写 + 回滚 + 发布）在
//     bridge（artifactDocCommit）与工具侧（board_apply），两条路径共用这里的语义。
//  2. **合法性只有一个判据**：入口过 ValidateBoardDoc，出口再过一次 ValidateBoardDoc。
//     任何一条 op 的检查都比它松是安全的（出口会兜住），比它紧才是 bug（合法文档
//     被拒）。所以这里刻意不校验坐标范围/tone/shape 这些渲染参数。
//  3. **fail closed**：出口校验失败时返回 error 而不是"差不多能用"的字节 —— 一份坏
//     Board 进了版本库，画布会静默少东西，用户再保存一次就把它固化了。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// BoardMaxOps 一次 apply 最多几条 op（工具 schema 的 maxItems 与校验共用它）。
//
// 比 design_apply 的 20 条宽：一次"把 30 个节点排成三行"是正常请求，而每条 op 只做
// O(n) 的线性查找。上限的作用只是拦住"用 op 重写整份文档"这种用法。
const BoardMaxOps = 200

// ErrBoardOpInvalid 一次 apply 的**请求**不成立（ops 为空/过多、形状不对）。
//
// 与 ErrBoardInvalid 分开：前者是调用方要改请求（BAD_REQUEST/INVALID_ARG），后者是
// 磁盘上那份文档坏了（BOARD_INVALID，"这一版 Board 坏了，去重新发布"）。两者的修法
// 不同，混成一个码会让模型去改错的东西。
var ErrBoardOpInvalid = errors.New("board ops invalid")

// BoardOp 一条结构化 Board 编辑（JSON 形状见计划 §6.1 / 契约 §5.2）。
//
// 字段取舍：
//   - node 是 add_node 的完整节点（kind 必填，id/frame 可省，由 node_id/frame 补）；
//   - node_id / edge_id 是定位键（snake_case 是 bridge 命令与 Agent 工具的协议）；
//   - frame 是**部分** frame（BoardFramePatch）：move_node 只改给了的字段；
//   - from/label 只给 connect 用；to 给 connect（对端 id）与 reorder_node（"front"|
//     "back"）共用 —— 前端契约 §5.2 就是这么定的，为 reorder_node 另加一个字段等于
//     两套协议，两边迟早各写一份解析；
//   - title 只给 set_board_title 用；
//   - element/id/patch 只为"明确拒绝元素级 op"而存在（见 boardApplyElementOp）。
//
// 为什么同时收 nodeId/edgeId：前端 TS 契约（§5.2）是 camelCase，Phase 3 的
// EditAdapter 会直接把 TS 对象发过来。只认 snake_case 的话，每条 op 都会因为
// "缺少 node_id"被静默 skip —— 那是"UI 上拖了没反应"级别的 bug，而错误文案里
// 一个字都看不出来。两种写法都给且不一致 → 跳过并说明（不猜哪个是对的）。
type BoardOp struct {
	Op     string           `json:"op"`
	Node   *BoardNode       `json:"node,omitempty"`
	NodeID string           `json:"node_id,omitempty"`
	Frame  *BoardFramePatch `json:"frame,omitempty"`
	From   string           `json:"from,omitempty"`
	To     string           `json:"to,omitempty"`
	Label  string           `json:"label,omitempty"`
	EdgeID string           `json:"edge_id,omitempty"`
	Title  string           `json:"title,omitempty"`

	// —— 前端 camelCase 别名（Phase 3 EditAdapter）——
	NodeIDCamel string `json:"nodeId,omitempty"`
	EdgeIDCamel string `json:"edgeId,omitempty"`

	// —— 元素级 op 的载荷（本轮不实现，只为给出可读的拒绝原因）——
	Element json.RawMessage `json:"element,omitempty"`
	ID      string          `json:"id,omitempty"`
	Patch   json.RawMessage `json:"patch,omitempty"`
}

// BoardFramePatch 部分 frame（move_node / add_node 的 frame 字段）。
//
// 为什么不是 BoardFrame：契约是 Partial<BoardFrame>，而"没给"与"给了 0"必须能区分 ——
// 用 BoardFrame 的话 `{op:"move_node",node_id:"n1",frame:{w:300}}`（只想变宽）会把
// 节点拽到 (0,0)。指针是这一层唯一能表达"缺省"的方式。
type BoardFramePatch struct {
	X *float64 `json:"x,omitempty"`
	Y *float64 `json:"y,omitempty"`
	W *float64 `json:"w,omitempty"`
	H *float64 `json:"h,omitempty"`
}

// DecodeBoardOps 把一段 JSON（命令 payload 的 ops / 工具参数）解成 []BoardOp。
//
// **逐条严格解码**（DisallowUnknownFields）：一个拼错的字段名如果被静默忽略，结果
// 是"命令说成功、Board 没变"或者"节点被加到了 (0,0)"，而调用方拿到的回执里看不出
// 任何异常。形状错误是**整条请求**失败（调用方给 BAD_REQUEST/INVALID_ARG）；语义
// 错误（未知 op、节点不存在…）才进 skipped。
func DecodeBoardOps(raw json.RawMessage) ([]BoardOp, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, fmt.Errorf("%w: ops 为空（必须是 BoardOp 数组）", ErrBoardOpInvalid)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, fmt.Errorf("%w: ops 必须是 BoardOp 数组: %v", ErrBoardOpInvalid, err)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%w: ops 为空（至少一条）", ErrBoardOpInvalid)
	}
	if len(items) > BoardMaxOps {
		return nil, fmt.Errorf("%w: 一次最多 %d 条 op（收到 %d）", ErrBoardOpInvalid, BoardMaxOps, len(items))
	}
	ops := make([]BoardOp, 0, len(items))
	for i, item := range items {
		var op BoardOp
		dec := json.NewDecoder(bytes.NewReader(item))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&op); err != nil {
			return nil, fmt.Errorf("%w: ops[%d] 形状不合法: %v", ErrBoardOpInvalid, i, err)
		}
		ops = append(ops, op)
	}
	return ops, nil
}

// ApplyBoardOps 把一组 BoardOp 应用到一份 Board 文档上（纯函数）。
//
// 契约：
//   - raw 必须是一份合法的 BoardDoc（先过 DecodeBoardDoc：校验 + 归一成当前 schema；
//     不合法 → error，fail closed，一条 op 都不试 —— 坏文档上做相对编辑只会得到
//     另一份坏文档）；
//   - 单条 op 的语义问题**不抛**，进 skipped（`ops[i] <op>: <原因>`），其余继续；
//   - 一条都没应用上 → 返回 (nil, 0, skipped, nil)：调用方据此回 BAD_REQUEST，而不是
//     把"什么都没变"当成成功写一版新文档；
//   - 有 applied 时才 marshal 新文档，并且**再过一次** ValidateBoardDoc：出口校验
//     失败返回 error，绝不把坏文档交给调用方；
//   - 不 mutate raw，也不 mutate ops（节点里的 artifact 指针会深拷贝一份）。
func ApplyBoardOps(raw []byte, ops []BoardOp) (out []byte, applied int, skipped []string, err error) {
	// 解码一次同时完成两件事：校验 + 归一成当前 schema 形状（schema 1 / 2 板在内存里
	// 升级，见 DecodeBoardDoc）。所以下面写出的新文档**总是当前 schema** —— 对一份旧板
	// 做一次相对编辑就是一次升版，而内容不变（计划 §2.10 统一写最新）。
	doc, derr := DecodeBoardDoc(raw)
	if derr != nil {
		return nil, 0, nil, fmt.Errorf("现有 Board 不合法: %w", derr)
	}
	if len(ops) == 0 {
		return nil, 0, nil, fmt.Errorf("%w: ops 为空（至少一条）", ErrBoardOpInvalid)
	}
	if len(ops) > BoardMaxOps {
		return nil, 0, nil, fmt.Errorf("%w: 一次最多 %d 条 op（收到 %d）", ErrBoardOpInvalid, BoardMaxOps, len(ops))
	}

	skipped = make([]string, 0)
	for i, op := range ops {
		if why := boardApplyOp(&doc, op); why != "" {
			skipped = append(skipped, fmt.Sprintf("ops[%d] %s: %s", i, boardOpLabel(op), why))
			continue
		}
		applied++
	}
	if applied == 0 {
		return nil, 0, skipped, nil
	}
	// 删光节点的板仍然是合法文档（nodes 必须是数组），而 json.Unmarshal 出来的空
	// slice 在删到 0 个之后是 nil —— 不补这一行，出口校验会报"nodes 缺失"。
	if doc.Nodes == nil {
		doc.Nodes = []BoardNode{}
	}
	// 显式写当前 schema：DecodeBoardDoc 已经归一过，但"apply 的输出一定是当前版本"是
	// 这条路径的**契约**（bridge 的 apply 不走 prepareSave，出口只在这里）。少这一行，
	// 哪天 decode 的归一被改动，apply 就会把旧版本号原样写回版本库。
	doc.Schema = BoardSchema
	out, merr := json.Marshal(doc)
	if merr != nil {
		return nil, 0, skipped, fmt.Errorf("%w: 序列化失败: %v", ErrBoardOpInvalid, merr)
	}
	if verr := ValidateBoardDoc(out); verr != nil {
		// 每条 op 都自校验过，正常不会走到这里；真走到了就必须 fail closed：
		// 把这份字节写进版本库，画布会静默少东西。
		return nil, 0, skipped, fmt.Errorf("应用后的 Board 不合法（未写入）: %w", verr)
	}
	return out, applied, skipped, nil
}

// boardOpLabel 回执里的 op 名字（空 op 用占位符，避免日志里出现 "ops[2] : "）。
func boardOpLabel(op BoardOp) string {
	if name := strings.TrimSpace(op.Op); name != "" {
		return name
	}
	return "(空 op)"
}

// boardApplyOp 应用一条 op；成功返回空串，失败返回给用户看的原因。
func boardApplyOp(doc *BoardDoc, op BoardOp) string {
	switch strings.TrimSpace(op.Op) {
	case "add_node":
		return boardAddNode(doc, op)
	case "move_node":
		return boardMoveNode(doc, op)
	case "remove_node":
		return boardRemoveNode(doc, op)
	case "reorder_node":
		return boardReorderNode(doc, op)
	case "connect":
		return boardConnect(doc, op)
	case "disconnect":
		return boardDisconnect(doc, op)
	case "set_board_title":
		return boardSetTitle(doc, op)
	case "add_element", "update_element", "remove_element":
		return boardApplyElementOp(strings.TrimSpace(op.Op))
	case "":
		return "op 为空（支持 add_node/move_node/remove_node/reorder_node/connect/disconnect/set_board_title）"
	default:
		return fmt.Sprintf("未知 op %q（支持 add_node/move_node/remove_node/reorder_node/connect/disconnect/set_board_title）",
			strings.TrimSpace(op.Op))
	}
}

// boardApplyElementOp 元素级 op 的明确拒绝（Phase 4 只做布局/连线/标题）。
//
// 为什么要"认得但拒绝"而不是当成未知 op：模型的直觉是"改这个卡片上的文字" →
// add_element/update_element，而卡片上的文字其实是 HTML 元素的文案，该走
// artifact_design_apply。给一句能照做的话，比一句"未知 op"少一轮试错。
func boardApplyElementOp(name string) string {
	return name + " 未实现：Board 只支持布局/连线/标题（add_node/move_node/remove_node/" +
		"reorder_node/connect/disconnect/set_board_title）；改卡片里的 HTML 元素（文案/样式）用 artifact_design_apply"
}

// boardAddNode 新增一个节点。
//
// id 的唯一性/引用的完整性/frame 的合法性全部在这里先判一遍（而不是等出口校验）：
// 出口校验只能给"board.nodes[3].frame 非法"，说不清是哪条 op 造成的。
func boardAddNode(doc *BoardDoc, op BoardOp) string {
	if op.Node == nil {
		return "缺少 node（add_node 必须带节点对象：kind 必填，frame 的 w/h 必填）"
	}
	n := *op.Node
	if n.Artifact != nil {
		// 深拷贝：ops 是调用方的切片，apply 之后它还要用（工具要回显 skipped）。
		// 让文档和入参共享 *BoardArtifactRef，等于给"不 mutate 入参"留一个后门。
		ref := *n.Artifact
		n.Artifact = &ref
	}
	nid, why := boardOpNodeID(op)
	if why != "" {
		return why
	}
	id, why := pickAlias("node.id", n.ID, "node_id", nid)
	if why != "" {
		return why
	}
	if id == "" {
		return "缺少节点 id（node.id 或 node_id 必须给一个）"
	}
	if boardNodeIndex(doc, id) >= 0 {
		return fmt.Sprintf("节点 id %q 已存在（id 是连线引用的唯一键，必须唯一）", id)
	}
	n.ID = id
	if op.Frame != nil {
		f, fwhy := patchBoardFrame(n.Frame, op.Frame)
		if fwhy != "" {
			return fwhy
		}
		n.Frame = f
	}
	if why := checkBoardFrame(n.Frame); why != "" {
		return why
	}
	switch n.Kind {
	case "artifact":
		if n.Artifact == nil {
			return "kind=artifact 的节点必须带 artifact 引用 {artifactId, version, entry}"
		}
		n.Artifact.ArtifactID = strings.TrimSpace(n.Artifact.ArtifactID)
		n.Artifact.Entry = strings.TrimSpace(n.Artifact.Entry)
		if n.Artifact.ArtifactID == "" {
			return "artifact.artifactId 为空"
		}
		if n.Artifact.Version < 0 {
			// 0 = follow latest（合法，见 BoardArtifactRef）；负版本只是坏数据。
			return fmt.Sprintf("artifact.version = %d，不能为负（0 = 跟随最新，>0 = 固定版本）",
				n.Artifact.Version)
		}
		if n.Artifact.Entry == "" {
			return "artifact.entry 为空"
		}
	case "card", "text", "note", "shape":
		// 文案/色调/形状可缺省：刚加上、还没填内容也是合法节点。
	default:
		return fmt.Sprintf("kind = %q 不认识（只支持 artifact/card/text/note/shape）", n.Kind)
	}
	doc.Nodes = append(doc.Nodes, n)
	return ""
}

// boardMoveNode 只改 frame，不碰 artifact 引用/文案（契约 §5.2）。
func boardMoveNode(doc *BoardDoc, op BoardOp) string {
	id, why := boardOpNodeID(op)
	if why != "" {
		return why
	}
	if id == "" {
		return "缺少 node_id"
	}
	idx := boardNodeIndex(doc, id)
	if idx < 0 {
		return fmt.Sprintf("节点 %q 不存在", id)
	}
	if op.Frame == nil {
		return "缺少 frame（至少要给 x/y 或 w/h）"
	}
	f, fwhy := patchBoardFrame(doc.Nodes[idx].Frame, op.Frame)
	if fwhy != "" {
		return fwhy
	}
	if fwhy := checkBoardFrame(f); fwhy != "" {
		return fwhy
	}
	doc.Nodes[idx].Frame = f
	return ""
}

// boardRemoveNode 删节点，并**连带删掉**引用它的连线。
//
// 不连带删的后果不是"少一条线"，而是出口校验直接失败：悬空 edge 会让整次 apply
// 回 error，用户看到"删一个节点失败"却看不出原因。
func boardRemoveNode(doc *BoardDoc, op BoardOp) string {
	id, why := boardOpNodeID(op)
	if why != "" {
		return why
	}
	if id == "" {
		return "缺少 node_id"
	}
	idx := boardNodeIndex(doc, id)
	if idx < 0 {
		return fmt.Sprintf("节点 %q 不存在", id)
	}
	nodes := make([]BoardNode, 0, len(doc.Nodes)-1)
	nodes = append(nodes, doc.Nodes[:idx]...)
	nodes = append(nodes, doc.Nodes[idx+1:]...)
	doc.Nodes = nodes
	edges := make([]BoardEdge, 0, len(doc.Edges))
	for _, e := range doc.Edges {
		if e.From == id || e.To == id {
			continue
		}
		edges = append(edges, e)
	}
	doc.Edges = edges
	return ""
}

// boardReorderNode 把节点挪到 nodes 末尾（front，画在最上）或开头（back，画在最下）。
//
// 层级 = 数组顺序（前端按顺序画，后面的盖住前面的），所以这是一条**顺序** op：只动
// 位置，不碰 frame/artifact/文案。`to` 复用 connect 的字段（前端契约 §5.2），不给
// reorder 另加一个字段。
//
// 已经在端点时返回原因（= skipped）而不是"成功但没变"：一条什么都没改的 applied 会
// 让调用方写出一版字节相同的新版本 —— 历史里多一条假版本，undo 也多一步。
func boardReorderNode(doc *BoardDoc, op BoardOp) string {
	id, why := boardOpNodeID(op)
	if why != "" {
		return why
	}
	if id == "" {
		return "缺少 node_id（reorder_node 必须给要重排的节点 id）"
	}
	// 只去空白、不折叠大小写：前端 applyBoardOps 认的也是字面量 'front'|'back'，
	// 两边宽严不一，就会出现"服务端 applied、UI 上没动"这种只在某些输入下复现的差异。
	to := strings.TrimSpace(op.To)
	if to == "" {
		return `缺少 to（reorder_node 需要 to="front" 或 "back"）`
	}
	if to != "front" && to != "back" {
		return fmt.Sprintf("to = %q 不认识（只支持 front（画在最上）/back（画在最下））", to)
	}
	idx := boardNodeIndex(doc, id)
	if idx < 0 {
		return fmt.Sprintf("节点 %q 不存在", id)
	}
	if to == "front" && idx == len(doc.Nodes)-1 {
		return fmt.Sprintf("节点 %q 已经在最上层（nodes 末尾，无需重排）", id)
	}
	if to == "back" && idx == 0 {
		return fmt.Sprintf("节点 %q 已经在最下层（nodes 开头，无需重排）", id)
	}
	n := doc.Nodes[idx]
	// 新切片而不是原地搬：rest 的容量足够，append 不会写回 doc.Nodes 的底层数组 ——
	// 搬移过程中 idx 两侧的节点一个都不能被覆盖。
	rest := make([]BoardNode, 0, len(doc.Nodes))
	rest = append(rest, doc.Nodes[:idx]...)
	rest = append(rest, doc.Nodes[idx+1:]...)
	if to == "front" {
		doc.Nodes = append(rest, n)
	} else {
		doc.Nodes = append([]BoardNode{n}, rest...)
	}
	return ""
}

// boardConnect 连一条线。
//
// edge id 缺省时由服务端分配（nextBoardEdgeID）：模型只知道"把这两张卡连起来"，
// 让它顺手编一个 id 再保证全表唯一只会多一次失败；前端拖线时自带 id，两条路径都成立。
func boardConnect(doc *BoardDoc, op BoardOp) string {
	from := strings.TrimSpace(op.From)
	to := strings.TrimSpace(op.To)
	if from == "" || to == "" {
		return "缺少 from/to（connect 必须给两端节点 id）"
	}
	if from == to {
		return fmt.Sprintf("不能自连（from 与 to 都是 %q）", from)
	}
	if boardNodeIndex(doc, from) < 0 {
		return fmt.Sprintf("from 引用了不存在的节点 %q", from)
	}
	if boardNodeIndex(doc, to) < 0 {
		return fmt.Sprintf("to 引用了不存在的节点 %q", to)
	}
	eid, why := boardOpEdgeID(op)
	if why != "" {
		return why
	}
	if eid == "" {
		eid = nextBoardEdgeID(doc)
	}
	if boardEdgeIndex(doc, eid) >= 0 {
		return fmt.Sprintf("edge id %q 已存在（连线 id 必须唯一）", eid)
	}
	doc.Edges = append(doc.Edges, BoardEdge{
		ID:    eid,
		From:  from,
		To:    to,
		Label: strings.TrimSpace(op.Label),
	})
	return ""
}

// boardDisconnect 按 edge id 删线。
func boardDisconnect(doc *BoardDoc, op BoardOp) string {
	eid, why := boardOpEdgeID(op)
	if why != "" {
		return why
	}
	if eid == "" {
		return "缺少 edge_id（disconnect 必须给要删的连线 id）"
	}
	idx := boardEdgeIndex(doc, eid)
	if idx < 0 {
		return fmt.Sprintf("连线 %q 不存在", eid)
	}
	doc.Edges = append(doc.Edges[:idx], doc.Edges[idx+1:]...)
	return ""
}

// boardSetTitle 改画布标题。
//
// 空标题被拒（而不是"清空成空串"）：Board 卡片在产物列表里靠 title 认，清空之后
// 用户只能靠 artifact id 找它。
func boardSetTitle(doc *BoardDoc, op BoardOp) string {
	title := strings.TrimSpace(op.Title)
	if title == "" {
		return "标题不能为空（set_board_title 需要非空 title）"
	}
	doc.Title = title
	return ""
}

// boardOpNodeID 取 op 的节点 id（node_id / nodeId 两种写法）；冲突返回原因。
func boardOpNodeID(op BoardOp) (string, string) {
	return pickAlias("node_id", op.NodeID, "nodeId", op.NodeIDCamel)
}

// boardOpEdgeID 同 boardOpNodeID，取连线 id。
func boardOpEdgeID(op BoardOp) (string, string) {
	return pickAlias("edge_id", op.EdgeID, "edgeId", op.EdgeIDCamel)
}

// pickAlias 合并同一语义的两种写法（snake_case / camelCase、node.id / node_id）。
//
// 两种写法都给且不同 → 拒绝（不猜哪个是对的）：猜错的代价是把节点加到错的位置或
// 连错两张卡，而回执里看不出来。只给一个时原样返回（两侧都去空白：模型常在 id 里
// 带空格，而"n1 "与"n1"在连线里是两个不同的键）。
func pickAlias(nameA, valA, nameB, valB string) (string, string) {
	a := strings.TrimSpace(valA)
	b := strings.TrimSpace(valB)
	switch {
	case a != "" && b != "" && a != b:
		return "", nameA + " 与 " + nameB + " 不一致（只给一个）"
	case a != "":
		return a, ""
	default:
		return b, ""
	}
}

// patchBoardFrame 把部分 frame 叠到现有 frame 上；返回新 frame 或拒绝原因。
//
// x/y 直接覆盖（0 是合法坐标）；w/h 必须 > 0 才能覆盖 —— 0/负数在 BoardDoc 里是
// 坏文档（0 尺寸节点不可选中），所以不能"先设成 0、稍后再量"。
func patchBoardFrame(cur BoardFrame, p *BoardFramePatch) (BoardFrame, string) {
	out := cur
	if p.X != nil {
		if !finite(*p.X) {
			return cur, "frame.x 非法（必须是有限数）"
		}
		out.X = *p.X
	}
	if p.Y != nil {
		if !finite(*p.Y) {
			return cur, "frame.y 非法（必须是有限数）"
		}
		out.Y = *p.Y
	}
	if p.W != nil {
		if !finite(*p.W) || *p.W <= 0 {
			return cur, fmt.Sprintf("frame.w = %v 非法（必须 > 0）", *p.W)
		}
		out.W = *p.W
	}
	if p.H != nil {
		if !finite(*p.H) || *p.H <= 0 {
			return cur, fmt.Sprintf("frame.h = %v 非法（必须 > 0）", *p.H)
		}
		out.H = *p.H
	}
	return out, ""
}

// checkBoardFrame 与 ValidateBoardDoc 的 frame 规则逐字一致（w/h 必须 > 0）。
func checkBoardFrame(f BoardFrame) string {
	if !finite(f.X) || !finite(f.Y) {
		return "frame.x/y 非法（必须是有限数）"
	}
	if !finite(f.W) || !finite(f.H) || f.W <= 0 || f.H <= 0 {
		return fmt.Sprintf("frame 非法（w=%v h=%v，必须 > 0）", f.W, f.H)
	}
	return ""
}

// boardNodeIndex 按 id 找节点下标（-1 = 不存在）。
//
// 线性扫描而不是维护 map：一次 apply 最多 200 条 op、文档最多 4 MiB，O(n·m) 在这个
// 量级上是几万次比较；而 map 与 slice 双份状态一旦漏同步，就是"删了节点、连线还
// 挂着"这类只有出口校验才拦得住的 bug。
func boardNodeIndex(doc *BoardDoc, id string) int {
	for i := range doc.Nodes {
		if doc.Nodes[i].ID == id {
			return i
		}
	}
	return -1
}

// boardEdgeIndex 按 id 找连线下标（-1 = 不存在）。
func boardEdgeIndex(doc *BoardDoc, id string) int {
	for i := range doc.Edges {
		if doc.Edges[i].ID == id {
			return i
		}
	}
	return -1
}

// nextBoardEdgeID 分配一个空闲的连线 id（e1, e2, …）。
//
// 确定性（同一份文档 + 同一组 op → 同一个 id）是刻意的：随机会让"同样的输入产出
// 不同的版本字节"，版本库的去重与测试的回放都会失效。
func nextBoardEdgeID(doc *BoardDoc) string {
	for i := 1; ; i++ {
		id := fmt.Sprintf("e%d", i)
		if boardEdgeIndex(doc, id) < 0 {
			return id
		}
	}
}
