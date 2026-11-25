package main

// board_commands.go —— Design Workbench 的 Board 命令面（Phase 1 / Phase 4，计划 §3.4 §6.1）。
//
// 三条命令是 Board 文档（board.json）与版本库的全部接触面：
//
//	artifact_cmd_board_get   {workspace,id,version?}                        → {ok,id,version,versionId,entry,board,schemaUpgraded}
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
//
// **schema 1 / 2 / 3**（计划 §2.3 / §2.10，P2-D 契约 §2）：三条命令都**读** 1、2、3。
// 写盘：
//   - save 与 apply 一律写 schema 3（save 的 prepareSave = BoardDocToCurrentSchema，apply
//     的出口在 ApplyBoardOps 里归一）—— 这是"统一写最新"的落点；
//   - board_create 的空白板直接是 3；带 payload 的 create / board_duplicate 保留调用方
//     字节原样（导入契约），下一次 save 才升 3。
// 读到比 3 新的文档 → BOARD_SCHEMA_NEWER（升级客户端，绝不降级写回）。

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
)

// boardDocCommand Board 的文档命令参数。
//
// get 也校验（validateGet 非 nil）：Board 是**结构化文档**，坏文档不能像白板那样交给
// 前端按缺省值兜底 —— 节点/边的引用一旦缺失，画布会静默少东西，用户再保存就把坏
// 文档固化了。所以 get 失败回 BOARD_INVALID，前端应提示"这一版 Board 坏了"。
var boardDocCommand = artifactDocCommand{
	typ:         artifacts.TypeBoard,
	file:        artifacts.BoardFile,
	rootFor:     artifacts.BoardRootFor,
	validateGet: artifacts.ValidateBoardDoc,
	// save 走 prepareSave（BoardDocToCurrentSchema）：它一趟解码完成校验 + 把 schema 1/2 升成 3。
	// 不设 validateSave 是刻意的 —— 两个钩子同时存在时，很容易出现"校验的是 A 字节、
	// 写盘的是 B 字节"（这里 A/B 就差 schema 一个数字，但那正是本轮要统一的东西）。
	prepareSave:  artifacts.BoardDocToCurrentSchema,
	getExtra:     boardGetExtra,
	newerCode:    codeBoardSchemaNewer,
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

// boardGetExtra board_get 回执里的 schemaUpgraded（计划 §4.6.4）。
//
// 语义只有一个：**回来的这份字节比当前 schema 旧**（`schema < BoardSchema`，即 1 或 2），
// 也就是这块板还没升到 3。读是兼容的（前端 boardFromWire 接受 1/2/3，读到旧板就在内存里
// 升），下一次 save 会写 3（bridge 的 prepareSave 负责）。为什么不在 get 里就把字节改成 3
// 再回给前端：get 的承诺是"版本里是什么就回什么"（不重编码，否则保存时会出现用户没改过的
// 整份 diff），而"要不要升级"是前端的决定 —— 它也可能只是想只读展示。
//
// 判据用 `<` 而不是 `== BoardSchemaLegacy`：schema 2 板同样是"旧板，下次保存升 3"，前端
// 的提示（bd.schemaUpgraded）不该因为它是 2 就沉默 —— 否则同一句文案对 1 说、对 2 不说，
// 用户看到的界面自相矛盾。
//
// 字段名 camelCase，与前端 ArtifactBoardGetReply.schemaUpgraded 对齐。
func boardGetExtra(raw []byte) (map[string]any, error) {
	schema, err := artifacts.BoardDocSchema(raw)
	if err != nil {
		return nil, err
	}
	return map[string]any{"schemaUpgraded": schema < artifacts.BoardSchema}, nil
}

// artifactCmdBoardGet `artifact_cmd_board_get`：读一个 Board 版本的文档（只读）。
//
// 失败码：NOT_FOUND（产物不在/不属于工作区）、BAD_REQUEST（不是 board 类型）、
// VERSION_GONE（版本被回收）、BOARD_NOT_FOUND（这一版没有 board.json）、
// BOARD_INVALID（文件在但不是合法 BoardDoc）、BOARD_SCHEMA_NEWER（schema 比本进程新）。
//
// 回执多一个 schemaUpgraded：true = 这份字节比当前 schema 旧（1 或 2；读兼容，下次保存
// 写 3），false = 已经是 schema 3。见 boardGetExtra。
//
// 回执里的 board 是版本快照里的**原样字节**（json.RawMessage）：不重排、不缩进，
// 前端保存时才不会出现"整份文件都变了"的假 diff。
func (m *manager) artifactCmdBoardGet(c command) {
	m.artifactCmdDocGet(c, boardDocCommand)
}

// artifactCmdBoardSave `artifact_cmd_board_save`：文档落盘 + 发布新版本。
//
// 失败码：BAD_REQUEST（board 缺失/不合法、不是 board 产物）、BOARD_SCHEMA_NEWER、
// READONLY（另一实例持锁）、NOT_FOUND、VERSION_CONFLICT（base_version 过期，带
// current_version）、ENTRY_OUTSIDE（入口推导出的路径逃出工作区）、TOO_LARGE /
// ENTRY_MISSING（闭包）。
//
// **写盘一律 schema 3**（prepareSave = BoardDocToCurrentSchema）：请求里是 schema 1 / 2 时
// 先升级（只改 schema 这个数字，内容不变），是 schema 3 时字节原样落盘，比 3 新时回
// BOARD_SCHEMA_NEWER。CAS（base_version）判定在归一之后，语义不变。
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
		m.respCode(c, false, aerr.Error(), docErrCode(boardDocCommand, aerr, code), nil)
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

// ————————————————————————————— 复制画板（P1-10） —————————————————————————————

// boardCopyEntryCandidates 复制画板时按源入口派生新入口（纯函数，测试直接钉）。
//
// 规则：同目录下 `<basename>-copy`、`<basename>-copy-2` … `<basename>-copy-N`，每个都是
// `<dir>/board.json`。为什么不用随机 id：用户在文件树里看到的是目录名，`-copy` 一眼能
// 认出来源；随机后缀在产物列表里等于一串无名目录。冲突由调用方按"磁盘 + 版本库"判，
// 这里只负责**候选顺序**（顺序稳定才可测、也才可复现）。
func boardCopyEntryCandidates(srcEntry string, max int) []string {
	if max <= 0 {
		max = 1
	}
	root := artifacts.BoardRootFor(srcEntry) // 全局相对：`<slug>`（或 `<slug>/sub`）
	parent, base := "", strings.TrimSuffix(artifacts.BoardFile, path.Ext(artifacts.BoardFile))
	if root != "" {
		// 顶层 slug（`bd/board.json`）的 parent 是 "."，path.Join 会把它折叠掉；
		// 不能在这里把 base 退回 "board"，否则每个副本都想叫 board-copy。
		parent, base = path.Dir(root), path.Base(root)
	}
	out := make([]string, 0, max)
	for i := 0; i < max; i++ {
		name := base + "-copy"
		if i > 0 {
			name = fmt.Sprintf("%s-copy-%d", base, i+1)
		}
		out = append(out, path.Join(parent, name, artifacts.BoardFile))
	}
	return out
}

// artifactCmdBoardDuplicate `artifact_cmd_board_duplicate`：把当前画板复制成**新产物**。
//
// 入参 `{workspace, id, board?, title?, entry?, session_id?}`；回执
// `{ok, id, entry, version, versionId, title}`。
//
// 为什么是"新产物"而不是"再存一版"：复制板的用途是"在这份基础上开一个平行分支"
// （改标题、换内容、不污染原件）。同一产物里多一版做不到这件事 —— 版本是线性的，
// 而且打开哪一版都是同一张卡片。
//
// 文档字节从哪来（两种都给）：
//   - payload.board 优先：那是用户**眼前**这份，含还没保存的本地编辑。复制丢编辑等于
//     让"复制一份再改"丢掉刚做的改动；
//   - 没给就读 Latest 版本快照（与 board_get 同一读序）。
//
// 写序：校验文档 → 选不冲突的新入口（磁盘与版本库都要空）→ 原子写新文件 →
// CollectClosure → PublishCollected。失败回滚 = 删掉刚写的文件与空目录 —— 不能留下
// 一个"没发布过但会被下一次 publish 带走"的 board.json。
//
// 失败码：BAD_REQUEST（不是 board 产物/id 为空/入口不是 artifacts/ 下的 board.json）、
// BOARD_INVALID（文档不合法）、ENTRY_CONFLICT（目标入口已被文件或产物占用）、
// READONLY / NOT_FOUND / VERSION_GONE / BOARD_NOT_FOUND / TOO_LARGE / ENTRY_MISSING。
func (m *manager) artifactCmdBoardDuplicate(c command) {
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
	st, a, ok := m.artifactDocTarget(c, boardDocCommand, ws, wsKey, rawID)
	if !ok {
		return
	}

	var doc []byte
	fromPayload := false
	if raw, has := c.Payload["board"]; has && raw != nil {
		b, derr := artifactDocBytes(raw, boardDocCommand)
		if derr != nil {
			m.respCode(c, false, derr.Error(), codeArtifactBadRequest, nil)
			return
		}
		doc = b
		fromPayload = true
	} else {
		if a.Latest <= 0 {
			m.respCode(c, false, "这个产物还没有任何版本", codeArtifactVersionGone, nil)
			return
		}
		b, _, ok := m.artifactDocVersionBytes(c, boardDocCommand, st, a, a.Latest)
		if !ok {
			return
		}
		doc = b
	}
	if verr := artifacts.ValidateBoardDoc(doc); verr != nil {
		// 与 board_save 同一口径：请求里带来的文档不合法 = BAD_REQUEST（改 JSON 再试）；
		// 版本库里的既成事实才用 BOARD_INVALID。两者混用会让前端文案指错方向。
		code := codeArtifactBadRequest
		if !fromPayload && errors.Is(verr, artifacts.ErrBoardInvalid) {
			code = codeBoardInvalid
		}
		m.respCode(c, false, "Board 文档不合法: "+verr.Error(), docErrCode(boardDocCommand, verr, code), nil)
		return
	}

	root, rerr := ensureArtifactGlobalRoot()
	if rerr != nil {
		m.respCode(c, false, "全局产物根不可用: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}
	entry, eerr := m.boardDuplicateEntry(root, st, a.Entry, strings.TrimSpace(str(c.Payload, "entry")))
	if eerr != nil {
		code := codeArtifactBadRequest
		if errors.Is(eerr, errBoardEntryConflict) {
			code = codeArtifactEntryConflict
		}
		m.respCode(c, false, eerr.Error(), code, nil)
		return
	}
	abs, jerr := artifactJoinRoot(root, entry)
	if jerr != nil {
		m.respCode(c, false, jerr.Error(), codeArtifactEntryOutside, nil)
		return
	}
	dir := filepath.Dir(abs)
	created := false
	if _, serr := os.Stat(dir); errors.Is(serr, os.ErrNotExist) {
		created = true // 目录是这次建的：回滚时只删空目录，不碰别人的文件
	}
	if merr := os.MkdirAll(dir, 0o755); merr != nil {
		m.respCode(c, false, "创建画板目录失败: "+merr.Error(), codeArtifactBadRequest, nil)
		return
	}
	if werr := artifactWriteFileAtomic(abs, doc); werr != nil {
		if created {
			_ = os.Remove(dir)
		}
		m.respCode(c, false, "写入新画板失败: "+werr.Error(), codeArtifactBadRequest, nil)
		return
	}
	rollback := func() {
		_ = os.Remove(abs)
		if created {
			_ = os.Remove(dir) // 只删空目录；目录里已有别的文件时 Remove 会失败，那正是想要的
		}
	}

	files, closure, cerr := artifacts.CollectClosure(root, entry, artifacts.TypeBoard)
	if cerr != nil {
		rollback()
		switch {
		case errors.Is(cerr, artifacts.ErrClosureTooLarge):
			m.respCode(c, false, "产物超出上限: "+cerr.Error(), codeArtifactTooLarge, nil)
		case errors.Is(cerr, artifacts.ErrEntryMissing):
			m.respCode(c, false, "入口所在目录没有可发布的文件", codeArtifactEntryMissing, nil)
		default:
			m.respCode(c, false, "读取入口目录失败: "+cerr.Error(), codeArtifactBadRequest, nil)
		}
		return
	}

	title := strings.TrimSpace(str(c.Payload, "title"))
	if title == "" {
		// 调用方没给标题（脚本/工具）：给一个可辨认的默认值，而不是沿用原件标题 ——
		// 产物列表里两张同名卡片，用户分不出哪张是副本。
		title = strings.TrimSpace(a.Title) + " copy"
	}
	pubArt, ver, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      entry,
		Type:       artifacts.TypeBoard,
		Title:      title,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser, // IPC 命令 = 用户点的「复制画板」
	}, closure.Root)
	if perr != nil {
		rollback()
		artifactRespErr(c, m, perr)
		return
	}
	sessionID := strings.TrimSpace(str(c.Payload, "session_id"))
	m.rememberPublishedArtifact(ws, sessionID, pubArt.ID, pubArt.Latest)
	// 与 save/publish 同一条事件：其他窗口的产物卡片据此刷新版本号/未读点。
	//
	// `id` 与 `artifact_id` **两个都带**：产物事件在渲染层有两条读法 ——
	// artifact_cover_ready 一系（applyArtifactEvent）读 `id`，artifact_published 一系
	// （noteArtifactPublished / boardBridge）读 `artifact_id`。只写一个，换一条读法就
	// 静默丢事件（"复制成功但列表里没有"）。这是新产物，字段宁多勿少。
	//
	// 注意：artifact_published 本身**不会**往产物列表插卡片（渲染层只更新已有条目），
	// 所以复制成功后由调用方（useBoardStore.duplicateBoard）显式 refreshArtifacts()。
	m.out.writeLine(map[string]any{
		"event_type":  "artifact_published",
		"workspace":   ws,
		"session_id":  sessionID,
		"id":          string(pubArt.ID),
		"artifact_id": string(pubArt.ID),
		"version":     pubArt.Latest,
	})
	m.resp(c, true, "", map[string]any{
		"ok":        true,
		"id":        string(pubArt.ID),
		"entry":     pubArt.Entry,
		"title":     pubArt.Title,
		"version":   pubArt.Latest,
		"versionId": ver.VersionID,
	})
}

// errBoardEntryConflict 复制板的目标入口已被占用（文件或已有产物）。
var errBoardEntryConflict = errors.New("board copy entry conflict")

// boardDuplicateEntry 选一个不冲突的新入口：显式 entry 优先，否则按候选顺序找空位。
//
// 冲突判据是**两处都空**：磁盘上没有同名文件（否则会覆盖别人的源码），版本库里也没有
// 同 entry 的产物（否则复制会变成"往原产物再发一版"，把用户的副本写进原件历史）。
func (m *manager) boardDuplicateEntry(root string, st *artifacts.Store, srcEntry, rawExplicit string) (string, error) {
	taken := func(rel string) bool {
		return boardEntryTaken(root, st, rel)
	}
	if rawExplicit != "" {
		rel, err := m.artifactRelFromPayload(root, rawExplicit)
		if err != nil {
			return "", fmt.Errorf("目标入口不合法: %w", err)
		}
		// 全局相对入口：不再要求 `artifacts/` 前缀，只要求它是 board.json 的产物根。
		if !artifacts.IsBoardEntry(rel) {
			return "", fmt.Errorf("目标入口必须是 %s（收到 %s）", artifacts.BoardFile, rel)
		}
		if taken(rel) {
			return "", fmt.Errorf("%w: %s 已被占用（换一个目录名，或先删掉那个画板）", errBoardEntryConflict, rel)
		}
		return rel, nil
	}
	for _, rel := range boardCopyEntryCandidates(srcEntry, 50) {
		if !taken(rel) {
			return rel, nil
		}
	}
	return "", fmt.Errorf("%w: 找不到可用的副本目录（已试 50 个 -copy 后缀）", errBoardEntryConflict)
}

// ————————————————————————————— 新建画布（多画布 MVP） —————————————————————————————

// boardEntryTaken 入口是否已被占用：磁盘上有同名文件，或版本库里已有同 entry 的产物。
//
// 两处都要查：只看磁盘会"往已有产物再发一版"（用户的新画布被塞进别人的历史），
// 只看版本库会覆盖一份没发布过的 board.json（别人的本地草稿直接没了）。
func boardEntryTaken(root string, st *artifacts.Store, rel string) bool {
	if rel == "" {
		return true
	}
	// 全局坐标系：同一个 entry 在所有工作区是同一个产物（LookupEntry 的键不含 wsKey）。
	if _, ok := st.LookupEntry(rel); ok {
		return true
	}
	if _, err := st.Get(artifacts.NewArtifactIDForEntry(rel)); err == nil {
		return true
	}
	abs, jerr := artifactJoinRoot(root, rel)
	if jerr != nil {
		return true
	}
	if _, serr := os.Stat(abs); serr == nil {
		return true
	}
	return false
}

// boardCreateEntryCandidates 新建画布的候选入口（纯函数，测试直接钉）。
//
// 顺序固定：`board/board.json`、`board-2/board.json` … （**全局相对**，不再有
// `artifacts/` 前缀）名字里不带随机串 —— 用户在文件树里看到的目录名就是"第几块画布"，
// 随机后缀等于一串无名目录；顺序稳定才可测、也才可复现。冲突由调用方按
// "磁盘 + 版本库"判（全局唯一）。
func boardCreateEntryCandidates(max int) []string {
	if max <= 0 {
		max = 1
	}
	out := make([]string, 0, max)
	for i := 0; i < max; i++ {
		name := "board"
		if i > 0 {
			name = fmt.Sprintf("board-%d", i+1)
		}
		out = append(out, path.Join(name, artifacts.BoardFile))
	}
	return out
}

// artifactCmdBoardCreate `artifact_cmd_board_create`：新建一块画布（新的 type=board 产物）。
//
// 入参 `{workspace, title?, board?, session_id?}`；回执
// `{ok, id, entry, title, version, versionId}`。
//
// 文档从哪来（两种都给）：
//   - payload.board：调用方拼好的完整文档（"画布模式"把当前产物作为唯一节点）；
//     先 ValidateBoardDoc，通过后用它的**字节原样**落盘 —— 重编码会让用户拿到的
//     文档与请求里那份不完全一致（键序/数字格式），出问题时无从对账。这是导入/复制
//     路径的既定契约：进来的 schema 1 就写 1，下一次 save 才升 3（board_save 的
//     prepareSave 是"统一写最新"的唯一实现处）；
//   - 缺省：一份合法空板 `{"schema":3,"nodes":[]}`（title/edges 都可缺省）。新建的板
//     出生就是 schema 3（统一写最新，计划 §2.10）。
//
// 写序：校验文档 → 选不冲突的新入口（磁盘与版本库都要空）→ 原子写 → CollectClosure →
// PublishCollected。失败回滚 = 删掉刚写的文件与本次新建的空目录 —— 不能留下一个
// "没发布过但会被下一次 publish 带走"的 board.json（与 board_duplicate 同一条纪律）。
//
// 失败码：BAD_REQUEST（workspace 为空/文档不合法/入口都试完了）、ENTRY_CONFLICT（50 个
// 候选都被占用）、READONLY（另一个实例持锁）、TOO_LARGE / ENTRY_MISSING（闭包）、
// 其余经 artifactRespErr 归一。
func (m *manager) artifactCmdBoardCreate(c command) {
	ws, wsKey, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	if err := m.artifactWriteGate(ws); err != nil {
		artifactRespErr(c, m, err)
		return
	}
	st, serr := m.artifactStore(ws)
	if serr != nil {
		m.respCode(c, false, "打开产物库失败: "+serr.Error(), codeArtifactBadRequest, nil)
		return
	}
	root, rerr := ensureArtifactGlobalRoot()
	if rerr != nil {
		m.respCode(c, false, "全局产物根不可用: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}

	// 空白画布直接写成当前 schema（统一写最新，计划 §2.10）：新建的板不该一出生就是"旧板"。
	doc := []byte(`{"schema":3,"nodes":[]}`)
	if raw, has := c.Payload["board"]; has && raw != nil {
		b, derr := artifactDocBytes(raw, boardDocCommand)
		if derr != nil {
			m.respCode(c, false, derr.Error(), codeArtifactBadRequest, nil)
			return
		}
		// 请求里带来的文档不合法 = BAD_REQUEST（改 JSON 再试），不是版本库里的既成事实；
		// schema 比本进程新 → BOARD_SCHEMA_NEWER（这份字节我们没能力安全改写）。
		if verr := artifacts.ValidateBoardDoc(b); verr != nil {
			m.respCode(c, false, "Board 文档不合法: "+verr.Error(),
				docErrCode(boardDocCommand, verr, codeArtifactBadRequest), nil)
			return
		}
		doc = b
	} else if verr := artifacts.ValidateBoardDoc(doc); verr != nil {
		// 空板常量本身不合法 = 本进程的 bug。这里仍然校验一次：常量被改坏时要在
		// 写盘之前就炸，而不是发布一份前端打不开的文档。
		m.respCode(c, false, "空白画布文档不合法: "+verr.Error(), codeArtifactBadRequest, nil)
		return
	}

	entry := ""
	for _, rel := range boardCreateEntryCandidates(50) {
		if !boardEntryTaken(root, st, rel) {
			entry = rel
			break
		}
	}
	if entry == "" {
		m.respCode(c, false, fmt.Sprintf("%v: 找不到可用的画布目录（已试 50 个 board-N）", errBoardEntryConflict), codeArtifactEntryConflict, nil)
		return
	}
	abs, jerr := artifactJoinRoot(root, entry)
	if jerr != nil {
		m.respCode(c, false, jerr.Error(), codeArtifactEntryOutside, nil)
		return
	}
	dir := filepath.Dir(abs)
	created := false
	if _, statErr := os.Stat(dir); errors.Is(statErr, os.ErrNotExist) {
		created = true // 目录是这次建的：回滚时只删空目录，不碰别人的文件
	}
	if merr := os.MkdirAll(dir, 0o755); merr != nil {
		m.respCode(c, false, "创建画布目录失败: "+merr.Error(), codeArtifactBadRequest, nil)
		return
	}
	if werr := artifactWriteFileAtomic(abs, doc); werr != nil {
		if created {
			_ = os.Remove(dir)
		}
		m.respCode(c, false, "写入新画布失败: "+werr.Error(), codeArtifactBadRequest, nil)
		return
	}
	rollback := func() {
		_ = os.Remove(abs)
		if created {
			_ = os.Remove(dir) // 只删空目录；目录里已有别的文件时 Remove 会失败，那正是想要的
		}
	}

	files, closure, cerr := artifacts.CollectClosure(root, entry, artifacts.TypeBoard)
	if cerr != nil {
		rollback()
		switch {
		case errors.Is(cerr, artifacts.ErrClosureTooLarge):
			m.respCode(c, false, "产物超出上限: "+cerr.Error(), codeArtifactTooLarge, nil)
		case errors.Is(cerr, artifacts.ErrEntryMissing):
			m.respCode(c, false, "入口所在目录没有可发布的文件", codeArtifactEntryMissing, nil)
		default:
			m.respCode(c, false, "读取入口目录失败: "+cerr.Error(), codeArtifactBadRequest, nil)
		}
		return
	}

	title := strings.TrimSpace(str(c.Payload, "title"))
	if title == "" {
		title = "Board"
	}
	pubArt, ver, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      entry,
		Type:       artifacts.TypeBoard,
		Title:      title,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser, // IPC 命令 = 用户点的「新建画布 / 画布模式」
	}, closure.Root)
	if perr != nil {
		rollback()
		artifactRespErr(c, m, perr)
		return
	}
	sessionID := strings.TrimSpace(str(c.Payload, "session_id"))
	m.rememberPublishedArtifact(ws, sessionID, pubArt.ID, pubArt.Latest)
	// 与 save/publish/duplicate 同一条事件；`id` 与 `artifact_id` 两个都带（渲染层有两条
	// 读法，只写一个会让另一条静默丢事件）。artifact_published 不会往产物列表插卡片，
	// 所以调用方（lib/boardCreate.ts）成功后显式 refreshArtifacts()。
	m.out.writeLine(map[string]any{
		"event_type":  "artifact_published",
		"workspace":   ws,
		"session_id":  sessionID,
		"id":          string(pubArt.ID),
		"artifact_id": string(pubArt.ID),
		"version":     pubArt.Latest,
	})
	m.resp(c, true, "", map[string]any{
		"ok":        true,
		"id":        string(pubArt.ID),
		"entry":     pubArt.Entry,
		"title":     pubArt.Title,
		"version":   pubArt.Latest,
		"versionId": ver.VersionID,
	})
}
