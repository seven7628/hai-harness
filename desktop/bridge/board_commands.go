package main

// board_commands.go —— Design Workbench 的 Board 命令面（Phase 1 / Phase 4，计划 §3.4 §6.1）。
//
// 三条命令是 Board 文档（board.json）与版本库的全部接触面：
//
//	artifact_cmd_board_get   {workspace,id,version?}                        → {ok,id,version,versionId,entry,board}
//	artifact_cmd_board_save  {workspace,id,base_version?,board,session_id?}  → {ok,version,versionId,entry}
//	artifact_cmd_board_apply {workspace,id,base_version?,ops,session_id?}    → {ok,version,versionId,entry,applied,skipped}
//
// 它们**不是**白板命令的别名：type=board / board.json / ValidateBoardDoc / BOARD_* 码
// 都不一样。真正的实现（读序、写序、CAS、回滚、闭包、发布事件）在 artifact_commands.go
// 的 artifactCmdDocGet/Save 与三个 artifactDoc* helper —— 与白板共用一份，避免两套安全
// 逻辑漂移。
//
// get/save 是 Phase 1 的整份文档读写；apply 是 Phase 4 的结构化编辑（BoardOp 在
// artifacts/board_ops.go，纯函数）。前端靠 artifact_cmd_preview 的 design.type=board
// 分流到 Workbench。

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
)

// boardDocCommand Board 的文档命令参数。
//
// get 也校验（validateGet 非 nil）：Board 是**结构化文档**，坏文档不能像白板那样交给
// 前端按缺省值兜底 —— 节点/边的引用一旦缺失，画布会静默少东西，用户再保存就把坏
// 文档固化了。所以 get 失败回 BOARD_INVALID，前端应提示"这一版 Board 坏了"。
var boardDocCommand = artifactDocCommand{
	typ:          artifacts.TypeBoard,
	file:         artifacts.BoardFile,
	rootFor:      artifacts.BoardRootFor,
	validateGet:  artifacts.ValidateBoardDoc,
	validateSave: artifacts.ValidateBoardDoc,
	entryOK:      artifacts.IsBoardEntry,
	label:        " Board", // 前导空格是排版：中文文案里"不是Board"要写成"不是 Board"
	getNoun:      " Board 文档",
	saveNoun:     "文档",
	writeTarget:  " Board 文档",
	docDesc:      " Board 文档对象",
	payloadKey:   "board",
	replyKey:     "board",
	notFoundCode: codeBoardNotFound,
	invalidCode:  codeBoardInvalid,
}

// artifactCmdBoardGet `artifact_cmd_board_get`：读一个 Board 版本的文档（只读）。
//
// 失败码：NOT_FOUND（产物不在/不属于工作区）、BAD_REQUEST（不是 board 类型）、
// VERSION_GONE（版本被回收）、BOARD_NOT_FOUND（这一版没有 board.json）、
// BOARD_INVALID（文件在但不是合法 BoardDoc）。
//
// 回执里的 board 是版本快照里的**原样字节**（json.RawMessage）：不重排、不缩进，
// 前端保存时才不会出现"整份文件都变了"的假 diff。
func (m *manager) artifactCmdBoardGet(c command) {
	m.artifactCmdDocGet(c, boardDocCommand)
}

// artifactCmdBoardSave `artifact_cmd_board_save`：文档落盘 + 发布新版本。
//
// 失败码：BAD_REQUEST（board 缺失/不合法、不是 board 产物）、READONLY（另一实例持锁）、
// NOT_FOUND、VERSION_CONFLICT（base_version 过期，带 current_version）、ENTRY_OUTSIDE
// （入口推导出的路径逃出工作区）、TOO_LARGE / ENTRY_MISSING（闭包）。
//
// 任何失败都不产生新版本，且把磁盘上的旧字节恢复原样（本来没有 board.json 就删掉）。
func (m *manager) artifactCmdBoardSave(c command) {
	m.artifactCmdDocSave(c, boardDocCommand)
}

// artifactCmdBoardApply `artifact_cmd_board_apply`：结构化 BoardOp → 新版本（Phase 4）。
//
// 入参 `{workspace, id, base_version?, ops:[BoardOp], session_id?}`；回执
// `{ok, version, versionId, entry, applied, skipped, based_on_version}`。
//
// 与 board_save 的差别只在"文档从哪来"：save 收前端算好的整份文档，apply 收一组结构化
// op、服务端读**这一版**的 board.json 再算。读序与 board_get 同一实现
// （artifactDocVersionBytes），写序与 board_save 同一实现（artifactDocCommit）——
// 这两处一旦各写一遍，"apply 不回滚 / apply 不校验"就是迟早的事。
//
// 为什么 apply 以**版本快照**为基准而不是磁盘源码：ops 是"相对用户眼前这一版"的编辑
// 意图。磁盘可能领先于版本库（Agent 刚 write_file 过、或用户手改过），拿它当基准会让
// 一次"改布局"把别人还没发布的改动一起发布出去。
//
// base_version 的语义与 board_save 一致（0/缺省 = 不校验），但 apply 多一层用处：它是
// "这组 op 是相对哪一版算的"的声明。给了且已过期 → VERSION_CONFLICT + current_version，
// 磁盘一个字节都不动（用户刷新后重试，而不是让 op 落在错的位置上）。
//
// 失败码：
//
//	BAD_REQUEST      ops 形状不对/为空；一条都没应用上（skipped 里带每条的原因）；
//	                 不是 board 产物；入口不是 board.json
//	BOARD_INVALID    这一版的 board.json 不合法（坏文档不参与 apply）
//	BOARD_NOT_FOUND  这一版里没有 board.json
//	VERSION_CONFLICT base_version 过期（带 current_version）
//	READONLY / NOT_FOUND / VERSION_GONE / ENTRY_OUTSIDE / TOO_LARGE 同 board_save
func (m *manager) artifactCmdBoardApply(c command) {
	ws, wsKey, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	rawID := strings.TrimSpace(str(c.Payload, "id"))
	if rawID == "" {
		rawID = strings.TrimSpace(str(c.Payload, "artifact_id"))
	}
	if rawID == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	ops, derr := decodeBoardOpsPayload(c.Payload["ops"])
	if derr != nil {
		m.respCode(c, false, derr.Error(), codeArtifactBadRequest, nil)
		return
	}
	st, a, ok := m.artifactDocTarget(c, boardDocCommand, ws, wsKey, rawID)
	if !ok {
		return
	}
	base := intNum(c.Payload, "base_version", 0)
	version := a.Latest
	if base > 0 {
		if base != a.Latest {
			m.respCode(c, false, fmt.Sprintf("这一版已过期（当前 v%d）", a.Latest), codeArtifactVersionConflict,
				map[string]any{"current_version": a.Latest})
			return
		}
		version = base
	}
	if version <= 0 {
		m.respCode(c, false, "这个产物还没有任何版本", codeArtifactVersionGone, nil)
		return
	}
	rawDoc, _, ok := m.artifactDocVersionBytes(c, boardDocCommand, st, a, version)
	if !ok {
		return
	}
	out, applied, skipped, aerr := artifacts.ApplyBoardOps(rawDoc, ops)
	if aerr != nil {
		code := codeArtifactBadRequest
		if errors.Is(aerr, artifacts.ErrBoardInvalid) {
			// 这一版的 board.json 本身坏了：改请求修不好，得重新发布这一版。
			code = codeBoardInvalid
		}
		m.respCode(c, false, aerr.Error(), code, nil)
		return
	}
	if applied == 0 {
		// 一条都没应用上：不写盘、不发布。"什么都没变"不是一版新文档 —— 写进去只会让
		// 用户在历史里看到一版假版本，而且下一次 get 拿到的字节与他看到的不一样。
		m.respCode(c, false, boardApplySkippedMessage(skipped), codeArtifactBadRequest,
			map[string]any{"applied": 0, "skipped": skipped})
		return
	}
	m.artifactDocCommit(c, boardDocCommand, ws, wsKey, st, a, out, map[string]any{
		"applied": applied,
		"skipped": skipped,
		// 基准版本：base_version 缺省时，调用方只能从这里知道 op 是相对哪一版算的。
		"based_on_version": version,
	})
}

// decodeBoardOpsPayload 解 payload.ops（[]any / json.RawMessage / []BoardOp）。
//
// 与 artifactDocBytes 同一个理由：stdin 主循环给的是 []any，测试/内部调用可以直接给
// json.RawMessage 或 []BoardOp。统一重新编码成 JSON 再走 artifacts.DecodeBoardOps
// （逐条严格解码，未知字段一律拒绝）—— 一条"字段名拼错但被忽略"的 op 会静默变成
// "命令说成功、Board 没变"。
func decodeBoardOpsPayload(v any) ([]artifacts.BoardOp, error) {
	switch t := v.(type) {
	case nil:
		return nil, errors.New("ops 为空（必须是 BoardOp 数组）")
	case json.RawMessage:
		return artifacts.DecodeBoardOps(t)
	case []byte:
		return artifacts.DecodeBoardOps(t)
	case []artifacts.BoardOp:
		if len(t) == 0 {
			return nil, errors.New("ops 为空（至少一条）")
		}
		return t, nil
	default:
		b, err := json.Marshal(v)
		if err != nil {
			return nil, fmt.Errorf("ops 序列化失败: %w", err)
		}
		return artifacts.DecodeBoardOps(b)
	}
}

// boardApplySkippedMessage 一条 op 都没应用上时的错误文案。
//
// 回执是给人/模型看的一句话：前 5 条原因进 message（模型据此改 op），全量在
// data.skipped（前端可展开）。
func boardApplySkippedMessage(skipped []string) string {
	if len(skipped) == 0 {
		return "没有一条 op 生效（Board 未改动）"
	}
	head := skipped
	if len(head) > 5 {
		head = head[:5]
	}
	msg := "没有一条 op 生效（Board 未改动）: " + strings.Join(head, "；")
	if len(skipped) > len(head) {
		msg += fmt.Sprintf("；…共 %d 条被跳过", len(skipped))
	}
	return msg
}
