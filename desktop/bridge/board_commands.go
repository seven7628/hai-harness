package main

// board_commands.go —— Design Workbench 的 Board 命令面（Phase 1，计划 §3.4）。
//
// 两条命令是 Board 文档（board.json）与版本库的全部接触面：
//
//	artifact_cmd_board_get  {workspace,id,version?}                  → {ok,id,version,versionId,entry,board}
//	artifact_cmd_board_save {workspace,id,base_version?,board,session_id?} → {ok,version,versionId,entry}
//
// 它们**不是**白板命令的别名：type=board / board.json / ValidateBoardDoc / BOARD_* 码
// 都不一样。真正的实现（读序、写序、CAS、回滚、闭包、发布事件）在 artifact_commands.go
// 的 artifactCmdDocGet/Save —— 与白板共用一份，避免两套安全逻辑漂移。
//
// Phase 1 只做后端接线：没有 Workbench UI、没有 BoardCanvas、不切换现有白板页面。
// 前端靠 artifact_cmd_preview 的 design.type=board 分流（Phase 2 才决定怎么打开）。

import "github.com/seven7628/hai-harness/artifacts"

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
