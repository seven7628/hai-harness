package builtin

// board.go —— Board 的结构化编辑工具 board_apply / board_propose（Design Workbench Phase 4，计划 §6.1）。
//
// 两条工具共用同一份语义（artifacts.ApplyBoardOps）与同一段"算"的代码（planBoardOps），
// 差别只在最后一步：
//   - board_apply  把算好的文档写盘 + 发布新版本（显式直接应用，其他调用方）；
//   - board_propose 只把算好的文档回给调用方（preview board），**绝不写盘、不发布版本、
//     不发 published 事件** —— Ask 的提案流靠它：用户点「应用」之前磁盘一个字节都不变。
//
// 两条工具的边界都很窄：**只收 BoardOp**（布局/连线/标题），不收任意 JSON，也不收 HTML。
// 为什么值得单独一条工具，而不是让模型用 write_file + artifact_publish 重写 board.json：
//   - 整份重写会拿"这一版没看到的字段"的旧值覆盖别人刚做的改动（用户正在拖节点）；
//   - 模型生成 4 MiB 文档既贵又容易漏字段，而"把这三张卡排成一行"本来就是几条相对编辑；
//   - 结构化 op 能被**逐条**判定：一条不合法只跳过那一条（skipped 带原因），其余照常
//     应用 —— 整份 JSON 只能"全对或全错"，模型要重试就得重写整份文档。
//
// 与 bridge 的 artifact_cmd_board_apply 共用同一份语义（artifacts.ApplyBoardOps）与
// 同一套写序（原子写 → 回滚 → CollectClosure → PublishCollected）。两处唯一的差别是
// **基准从哪来**：
//   - bridge 的调用方是编辑器，它手里的文档就是某一版的字节 → 读版本快照；
//   - 工具的调用方是模型，它读的是产物区源码（source_get / read_file）→ 读源码。
//
// 这个差别是刻意的：§5.3 的纪律是"产物区是源码、版本库是快照，磁盘领先是正常状态"。
// 工具拿快照当基准，会把用户手改过、还没保存进版本库的内容改回去。
//
// 三条纪律：
//  1. **fail closed**：源码不是合法 BoardDoc 就一个字节都不写（BOARD_INVALID）；
//  2. **写失败必回滚**：写盘之后的任何失败（闭包超限、发布失败）都把旧字节放回去 ——
//     留着一份"改了但没进版本"的文件，用户会以为保存成功；
//  3. **永不抛异常**（§6.2）：失败回 `{ok:false, code, message}`，模型读 message，
//     脚本读 code 分流；
//  4. **提案不落地**：board_propose 走的是同一段 planBoardOps，之后**没有**写盘/发布/
//     事件调用 —— 这不是"记得别写"，是那段代码里根本没有写路径。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/tools"
)

// codeBoardInvalid 源码里的 board.json 不是合法 BoardDoc（与 bridge 的 BOARD_INVALID 同码）。
//
// 单独一个码而不是 INVALID_ARG：这不是"参数写错了"，是"磁盘上那份文档坏了"——
// 前者改 op 重试，后者要去修文件或重新发布，修法不同。
const codeBoardInvalid = "BOARD_INVALID"

type boardApplyTool struct {
	artifactTool
	s *artifactTools
}

// boardProposeTool board_propose：只算不写（Ask 的提案）。
//
// 为什么是独立一条工具而不是给 board_apply 加个 dry_run 参数：模型在同一个工具上
// "顺手"把 dry_run 写错就是一次真实写盘，而两条工具的名字本身就是意图声明 ——
// 而且 board_propose 在 plan 模式下也可见（ReadOnly_），dry_run 参数做不到这件事。
type boardProposeTool struct {
	artifactTool
	s *artifactTools
}

// boardFrameSchema 部分 frame 的 schema（x/y/w/h 全可选：move_node 只改给了的字段）。
func boardFrameSchema() tools.Map {
	return tools.Map{
		"type":                 "object",
		"description":          "Partial frame. move_node changes only the fields you give (omit x/y to resize in place). w/h must be > 0 when given.",
		"additionalProperties": false,
		"properties": map[string]any{
			"x": tools.Number("Left edge in board coordinates."),
			"y": tools.Number("Top edge in board coordinates."),
			"w": tools.Number("Width; must be > 0."),
			"h": tools.Number("Height; must be > 0."),
		},
	}
}

func (s *artifactTools) boardApplyBase() tools.BaseTool {
	return tools.BaseTool{
		Name_: "board_apply",
		Description_: "Apply structured BoardOps to a Board artifact (type=board, entry board.json) and publish a new version. " +
			"Use this to change LAYOUT, CONNECTIONS and the board TITLE. To change HTML elements inside a card (text, styles, attributes) keep using artifact_design_apply — this tool never accepts arbitrary JSON or HTML. " +
			"Ops (all applied in order; a bad op is skipped with a reason instead of failing the batch): " +
			"add_node {node:{id?,kind,frame:{x,y,w,h},...}, node_id?, frame?} (kind is artifact|card|text|note|shape; artifact nodes need artifact:{artifactId,version>0,entry}; id must be unique); " +
			"move_node {node_id, frame:{x?,y?,w?,h?}} (frame only — the artifact reference and text are untouched); " +
			"remove_node {node_id} (edges touching it are removed too); " +
			"connect {from, to, edge_id?, label?} (both ends must exist, no self-loops, edge ids are unique; edge_id is allocated when omitted); " +
			"disconnect {edge_id}; " +
			"set_board_title {title} (non-empty). " +
			"Element-level ops (add_element/update_element/remove_element) are not implemented and are skipped with a pointer to artifact_design_apply. " +
			"base_version is optional: when given it must equal the current latest version, otherwise VERSION_CONFLICT (with current_version) and nothing is written. " +
			"Failures: INVALID_ARG (ops shape/all ops skipped), BOARD_INVALID (the board source is not a valid BoardDoc), ENTRY_MISSING, ARTIFACT_NOT_FOUND, PUBLISH_FAILED, TOO_LARGE. " +
			"Returns {ok, artifact_id, version, version_id, entry, applied, skipped} on success; skipped lists \"ops[i] <op>: <reason>\" for the ops that did not apply.",
		Params_: tools.Obj(map[string]any{
			"board_id": tools.Str("Board artifact id (\"art_…\", from artifact_publish / artifact_refs_get). Required."),
			"base_version": tools.Map{
				"type":        "integer",
				"minimum":     1,
				"description": "Optional CAS guard: the board version your ops are based on. If the board has moved on you get VERSION_CONFLICT with current_version and nothing is written.",
			},
			"ops": tools.Map{
				"type":        "array",
				"minItems":    1,
				"maxItems":    artifacts.BoardMaxOps,
				"description": "Ordered BoardOps (at most 200). Each is one object with an \"op\" field; unknown fields are rejected.",
				"items": tools.Map{
					"type":                 "object",
					"additionalProperties": false,
					"required":             []string{"op"},
					"properties": map[string]any{
						"op": tools.Map{
							"type": "string",
							"enum": []string{"add_node", "move_node", "remove_node", "connect", "disconnect", "set_board_title"},
							"description": "add_node | move_node | remove_node | connect | disconnect | set_board_title. " +
								"(add_element/update_element/remove_element are rejected: use artifact_design_apply for HTML elements.)",
						},
						"node": tools.Map{
							"type":                 "object",
							"description":          "add_node only: the node to add (kind required, id/frame may be given here or via node_id/frame).",
							"additionalProperties": false,
							"properties": map[string]any{
								"id":    tools.Str("Node id (unique in the board; may be omitted when node_id is given)."),
								"kind":  tools.Str("artifact | card | text | note | shape."),
								"frame": tools.Map{"type": "object", "description": "Full frame {x,y,w,h}; w/h must be > 0."},
								"artifact": tools.Map{
									"type":                 "object",
									"description":          "kind=artifact only: the artifact version this node pins.",
									"additionalProperties": false,
									"required":             []string{"artifactId", "version", "entry"},
									"properties": map[string]any{
										"artifactId": tools.Str("Artifact id (\"art_…\")."),
										"version":    tools.Map{"type": "integer", "minimum": 1, "description": "Artifact version this node pins (must be > 0)."},
										"entry":      tools.Str("Entry path inside the artifact, globally relative to the artifacts root (e.g. \"landing/index.html\")."),
										"display":    tools.Str("Optional render hint: snapshot (default) | live | design."),
									},
								},
								"title":  tools.Str("card/title text."),
								"body":   tools.Str("card body text."),
								"text":   tools.Str("text node content."),
								"author": tools.Str("note author."),
								"label":  tools.Str("shape label."),
								"tone":   tools.Str("Optional color tone (rendering hint)."),
								"shape":  tools.Str("shape kind (rendering hint)."),
							},
						},
						"node_id": tools.Str("Target node id (move_node / remove_node; may also fill add_node's id)."),
						"frame":   boardFrameSchema(),
						"from":    tools.Str("connect: source node id."),
						"to":      tools.Str("connect: target node id."),
						"edge_id": tools.Str("Edge id (connect: optional, allocated when omitted; disconnect: required)."),
						"label":   tools.Str("connect: optional edge label."),
						"title":   tools.Str("set_board_title: the new board title (non-empty)."),
					},
				},
			},
		}, "board_id", "ops"),
		CanParallel_: false, // 同一个 Board 串行（与 artifact_edit 同一条纪律）
		ReadOnly_:    false,
	}
}

// boardProposeBase board_propose 的 schema：与 board_apply **同一份参数表**。
//
// 复用而不是抄一份：两条工具收的是同一组 op，参数表一旦各写一遍，模型会看到两套
// 略有差异的字段说明，"提案能过、应用被拒"就成了随机事件。
func (s *artifactTools) boardProposeBase() tools.BaseTool {
	base := s.boardApplyBase()
	base.Name_ = "board_propose"
	base.Description_ = "Validate a set of structured BoardOps and return the RESULTING board as a proposal — " +
		"nothing is written, no new version is published, and the board on disk stays byte-identical. " +
		"The user sees a proposal bar in the Board Ask panel and decides whether to apply it. " +
		"Use this for LAYOUT, CONNECTIONS and the board TITLE. To change HTML elements inside a card (text, styles, attributes) keep using artifact_design_apply — this tool never accepts arbitrary JSON or HTML. " +
		"Ops (same shape and same semantics as board_apply; a bad op is skipped with a reason instead of failing the batch): " +
		"add_node {node:{id?,kind,frame:{x,y,w,h},...}, node_id?, frame?} (kind is artifact|card|text|note|shape; artifact nodes need artifact:{artifactId,version>0,entry}; id must be unique); " +
		"move_node {node_id, frame:{x?,y?,w?,h?}} (frame only — the artifact reference and text are untouched); " +
		"remove_node {node_id} (edges touching it are removed too); " +
		"connect {from, to, edge_id?, label?} (both ends must exist, no self-loops, edge ids are unique; edge_id is allocated when omitted); " +
		"disconnect {edge_id}; " +
		"set_board_title {title} (non-empty). " +
		"Element-level ops (add_element/update_element/remove_element) are not implemented and are skipped with a pointer to artifact_design_apply. " +
		"base_version is optional: when given it must equal the current latest version, otherwise VERSION_CONFLICT (with current_version) and nothing is computed. " +
		"Failures: INVALID_ARG (ops shape/all ops skipped), BOARD_INVALID (the board source is not a valid BoardDoc), ENTRY_MISSING, ARTIFACT_NOT_FOUND. " +
		"Returns {ok, artifact_id, entry, based_on_version, applied, skipped, ops, preview} — preview is the board document you would get; ops is the normalized list to apply. " +
		"After proposing, tell the user in one short sentence what will change and let them confirm in the panel; do not call board_apply for the same change unless the user explicitly asks you to apply it directly."
	base.ReadOnly_ = true
	return base
}

// boardOpPlan 一批 BoardOp 在内存里算好的结果（**已校验、未落盘**）。
//
// board_apply 与 board_propose 的差别只有最后一步：前者把 out 写盘并发布，后者原样
// 回给调用方。把"算"与"落地"分成两段，是为了让提案真的不可能碰磁盘 —— 不是靠纪律，
// 而是因为这一段代码里根本没有写路径。
type boardOpPlan struct {
	art     artifacts.Artifact
	rel     string
	abs     string
	old     []byte
	out     []byte
	ops     []artifacts.BoardOp
	applied int
	skipped []string
}

// planBoardOps 解析参数 → 定位产物 → 读基准源码 → 在内存里应用 ops。
//
// 失败返回 (nil, 回执 JSON)：码与文案与 board_apply 完全一致 —— 提案与应用收的是
// 同一组 op、走的是同一份校验，两边各写一遍必然出现"提案能过、应用被拒"。
func (s *artifactTools) planBoardOps(arguments string) (*boardOpPlan, string) {
	var args struct {
		BoardID     string          `json:"board_id"`
		BaseVersion int             `json:"base_version"`
		Ops         json.RawMessage `json:"ops"`
	}
	if err := json.Unmarshal([]byte(arguments), &args); err != nil {
		return nil, fail(codeInvalidArg, "invalid arguments: "+err.Error())
	}
	id := artifacts.ArtifactID(strings.TrimSpace(args.BoardID))
	if id == "" {
		return nil, fail(codeInvalidArg, "board_id is required")
	}
	// 先解 ops：形状错误是纯请求问题，不必打开版本库。
	ops, oerr := artifacts.DecodeBoardOps(args.Ops)
	if oerr != nil {
		return nil, fail(codeInvalidArg, oerr.Error())
	}
	if s.d.Store == nil {
		return nil, fail(codeStoreUnavailable, "artifact store is not wired in this host")
	}
	art, gerr := s.d.Store.Get(id)
	if gerr != nil {
		if errors.Is(gerr, artifacts.ErrArtifactNotFound) {
			return nil, fail(codeArtifactNotFound, "board not found: "+string(id))
		}
		return nil, fail(codeStoreUnavailable, "read artifact: "+gerr.Error())
	}
	if art.Type != artifacts.TypeBoard {
		return nil, fail(codeInvalidArg, "artifact "+string(id)+" is type="+art.Type+", not a board (use artifact_edit for HTML artifacts)")
	}
	if !artifacts.IsBoardEntry(art.Entry) {
		// 入口名不是 board.json 的 type=board 产物：写盘位置无从推导，只能重新发布。
		return nil, fail(codeInvalidArg, "board artifact entry is "+art.Entry+", expected "+artifacts.BoardFile+
			" (re-publish it with a board.json entry)")
	}
	// §6.4 冲突判定：base 与 latest 不同 → 拒绝（不回滚、不猜）。工具读的是源码，
	// 所以这里比的是"模型看到的版本"与"版本库的当前版本"；两者不一致说明 Board 已经
	// 被别人改过，op 里的相对编辑可能落在错的位置上。
	if args.BaseVersion > 0 && args.BaseVersion != art.Latest {
		return nil, failWith(codeVersionConflict,
			fmt.Sprintf("board moved on: your ops are based on v%d but the latest is v%d", args.BaseVersion, art.Latest),
			map[string]any{
				"current_version": art.Latest,
				"hint":            "re-read the board (source_get " + art.Entry + "), then retry with base_version=" + fmt.Sprint(art.Latest),
			})
	}
	rel, rerr := s.entryRel(art.Entry)
	if rerr != nil {
		return nil, fail(codeEntryOutside, "board entry must be <slug>/... under the global artifacts root: "+art.Entry)
	}
	abs := s.entryAbs(rel)
	old, rerr := os.ReadFile(abs)
	if rerr != nil {
		// 源码不见了：apply 无从下手。这不是"冲突"，是产物区被删了。
		return nil, fail(codeEntryMissing, "cannot read "+rel+": "+rerr.Error())
	}
	out, applied, skipped, aerr := artifacts.ApplyBoardOps(old, ops)
	if aerr != nil {
		if errors.Is(aerr, artifacts.ErrBoardInvalid) {
			return nil, fail(codeBoardInvalid, "board source is not a valid BoardDoc: "+aerr.Error())
		}
		return nil, fail(codeInvalidArg, aerr.Error())
	}
	if applied == 0 {
		// 一条都没应用上：不写盘、不发布（"什么都没变"不是一版新文档），也不给可点的提案。
		return nil, failWith(codeInvalidArg, boardApplySkippedMessage(skipped),
			map[string]any{"applied": 0, "skipped": skipped})
	}
	return &boardOpPlan{art: art, rel: rel, abs: abs, old: old, out: out, ops: ops, applied: applied, skipped: skipped}, ""
}

func (t *boardApplyTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	plan, failed := t.s.planBoardOps(arguments)
	if failed != "" {
		return failed, nil
	}
	// §5.7 写序：先源码、后版本库。写盘之后任何失败都回滚旧字节。
	if werr := writeFileAtomic(plan.abs, plan.out); werr != nil {
		return fail(codePublishFailed, "write "+plan.rel+": "+werr.Error()), nil
	}
	rollback := func() { _ = writeFileAtomic(plan.abs, plan.old) }
	files, closure, cerr := t.s.collectClosure(plan.art.Entry, plan.art.Type)
	if cerr != nil {
		rollback()
		if errors.Is(cerr, artifacts.ErrClosureTooLarge) {
			return fail(codeTooLarge, cerr.Error()), nil
		}
		return fail(codePublishFailed, cerr.Error()), nil
	}
	res, published := t.s.publishFiles(plan.art.Entry, files, closure, "", plan.art.Type)
	if !published {
		rollback()
		return res, nil
	}
	// 把"这次到底改了哪几条"补进成功结果：脚本据此决定下一步，模型据此确认自己的 op
	// 有没有被静默跳过（部分跳过仍然是成功，但必须看得见）。
	var decoded map[string]any
	if err := json.Unmarshal([]byte(res), &decoded); err == nil {
		decoded["entry"] = plan.art.Entry
		decoded["applied"] = plan.applied
		decoded["skipped"] = plan.skipped
		return artifactJSON(decoded), nil
	}
	return res, nil
}

// boardProposeTool.Call 只算不写：返回 preview board + applied/skipped + 归一化后的 ops。
//
// 这里**刻意没有**写盘/发布/事件调用：Ask 的提案流要求"用户点应用之前，磁盘与版本库
// 一个字节都不变"，而这条工具是模型唯一能触达 Board 布局的入口。前端拿到回执后把
// ops 交给 useBoardStore.applyOps（与用户拖拽同一条写路径），落地才发生。
func (t *boardProposeTool) Call(_ context.Context, _ string, arguments string) (string, error) {
	plan, failed := t.s.planBoardOps(arguments)
	if failed != "" {
		return failed, nil
	}
	// preview 直接解**应用后的字节**（与 board_apply 将要写的那份完全相同），不重算一遍：
	// 另算一份就有"预览与落地不一致"的空间。
	var preview artifacts.BoardDoc
	if err := json.Unmarshal(plan.out, &preview); err != nil {
		return fail(codeBoardInvalid, "preview decode failed: "+err.Error()), nil
	}
	return ok(map[string]any{
		"artifact_id":      string(plan.art.ID),
		"entry":            plan.art.Entry,
		"based_on_version": plan.art.Latest,
		"applied":          plan.applied,
		"skipped":          plan.skipped,
		"ops":              plan.ops,
		"preview":          preview,
		"note":             "proposal only — nothing was written and no version was published",
	}), nil
}

// boardApplySkippedMessage 一条 op 都没应用上时的错误文案（与 bridge 同一口径：
// 前 5 条原因进 message，全量在 skipped）。
func boardApplySkippedMessage(skipped []string) string {
	if len(skipped) == 0 {
		return "no op applied (the board is unchanged)"
	}
	head := skipped
	if len(head) > 5 {
		head = head[:5]
	}
	msg := "no op applied (the board is unchanged): " + strings.Join(head, "; ")
	if len(skipped) > len(head) {
		msg += fmt.Sprintf("; …%d ops skipped in total", len(skipped))
	}
	return msg
}
