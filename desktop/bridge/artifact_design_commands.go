package main

// artifact_design_commands.go —— 设计模式「直接操作」的落盘命令（Design Mode D2-A）。
//
// 一条命令 = 用户在一次属性面板交互里改的一组 op（文案 + 若干条样式）。它不是 Agent
// 工具，而是**用户手势**：所以走 `artifact_cmd_` 命令面（与 artifact_cmd_publish 同一
// 条写路径），不经过模型、不产生聊天消息。
//
// 五条纪律（改这个文件前先读）：
//  1. **版本库是唯一写入者**（§5.3）：本文件只写**产物区源码**，新版本一律经
//     `Store.Publish` 产生。绝不手写 `.artifacts/`。
//  2. **改的是这一版的内容，不是磁盘现在的内容**。基线取自 `base_version` 的 blob
//     （用户眼前看到的就是它）；磁盘文件必须与 blob 逐字节一致，否则说明源码已被
//     别处改过（Agent 的 write_file），此时写回去会**静默吃掉别人的改动** → VERSION_CONFLICT。
//  3. **一个 op 列表 = 一个事务**：op 全部算完才动磁盘；写盘用临时文件 + 改名，任何一个
//     文件失败都把已经写过的恢复原字节。发布失败同样回滚源码。
//  4. **base_version 必须等于 Latest**（§17.6）：不等就 VERSION_CONFLICT，并把当前版本
//     回给前端（它要提示"这一版已过期，请刷新"）。
//  5. **失败不静默**：每一类失败都有 §6.7 的码（BAD_REQUEST / OLD_STR_NOT_FOUND /
//     VERSION_CONFLICT / READONLY / UNSUPPORTED），前端只按 code 分支。

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/seven7628/hai-harness/artifacts"
)

const (
	// artifactDesignMaxOps 一次请求最多几条 op：属性面板一次最多发 6 条（文案 + 5 条样式），
	// 上限留到 20 与 artifact_edit 的 EDITS_TOO_MANY 同一口径。
	artifactDesignMaxOps = 20
	// artifactDesignMaxValueLen 单条样式值的长度上限（超出必然是误用，不是真实 CSS）。
	artifactDesignMaxValueLen = 200
)

// artifactDesignOpCode 把 design_patch 的错误类别翻成 §6.7 的码。
func artifactDesignOpCode(err error) string {
	switch {
	case errors.Is(err, artifacts.ErrDesignTargetNotFound):
		return codeOldStrNotFound
	case errors.Is(err, artifacts.ErrDesignUnsupported):
		return codeArtifactUnsupported
	case errors.Is(err, artifacts.ErrDesignInvalidOp):
		return codeArtifactBadRequest
	}
	return codeArtifactBadRequest
}

// artifactCmdDesignApply `artifact_cmd_design_apply`：把属性面板的 op 落到源码并发布新版本。
//
// 入参：`{workspace, id, base_version, ops:[{op, selector?, data_src?, tag?, text?, prop?, value?, remove?}], session_id?}`
// 回执：`{ok, artifact_id, version, version_id, changed, applied:[…], inverse:[…], files:[…]}`
//
// applied/inverse 是**服务端从源码读出的**结果（旧值不在请求里）：前端的撤销栈直接存
// inverse，撤销时原样发回来 —— 客户端不需要（也不该）自己推断"原来那条 inline 声明是什么"。
func (m *manager) artifactCmdDesignApply(c command) {
	ws, wsKey, ok := m.artifactWorkspace(c)
	if !ok {
		return
	}
	id := artifacts.ArtifactID(strings.TrimSpace(str(c.Payload, "id")))
	if strings.TrimSpace(string(id)) == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	base := intNum(c.Payload, "base_version", 0)
	if base <= 0 {
		m.respCode(c, false, "base_version 必须 >= 1（改稿必须绑定用户看到的那个版本）", codeArtifactBadRequest, nil)
		return
	}
	ops, err := decodeDesignOps(c.Payload["ops"])
	if err != nil {
		m.respCode(c, false, err.Error(), codeArtifactBadRequest, nil)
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
	art, gerr := st.Get(id)
	if gerr != nil {
		artifactRespErr(c, m, gerr)
		return
	}
	if art.Latest != base {
		m.respCode(c, false, fmt.Sprintf("这一版已过期（当前 v%d）", art.Latest), codeArtifactVersionConflict,
			designConflictPayload(st, id, art.Latest, ops))
		return
	}
	man, merr := st.ReadManifest(id, base)
	if merr != nil {
		artifactRespErr(c, m, merr)
		return
	}
	// partial（>2MB / frameset）页面没有 data-src，源码定位不成立 —— 与 UI 的能力判定
	// 用同一个函数，避免"按钮说不可编辑、命令却能改"。
	//
	// design 的门槛与页面型产物不同：它的入口可能只是封面页（产物根的 index.html），
	// 真正可编辑的单元是 boards/ 里的画板。拿封面页的能力判整块板子，会让"从 index.html
	// 发布的设计稿"每一块板都改不了（DESIGN_PARTIAL）—— 只要这一版有画板就放行，
	// 具体改哪一块由 ops 的 data_src/selector 定位。
	if entryBytes, rerr := st.ReadVersionFile(id, base, man.Entry); rerr == nil {
		info := artifacts.DesignCapability(art, man, artifacts.InjectionPartial(entryBytes))
		allowed := info.Mode == artifacts.DesignFull
		if art.Type == artifacts.TypeDesign {
			allowed = len(info.Boards) > 0
			if !allowed {
				info.Reason = artifacts.ReasonDesignPartial
			}
		}
		if !allowed {
			m.respCode(c, false, "这个产物不支持直接改稿（"+string(info.Reason)+"）", codeArtifactUnsupported, nil)
			return
		}
	}

	// 改稿范围 = 产物根（design 是 boards/ 的父目录）。D3-A Slice 1 之前这里是
	// "入口同目录"：画板在 boards/ 下、入口在产物根，于是**每一块画板都改不了**。
	// 用闭包同一个根（ArtifactRootFor）而不是自己再拼一遍路径，避免"能改但发布时
	// 被闭包丢掉"这种半截语义。
	artifactRoot := artifacts.ArtifactRootFor(man.Entry, art.Type)
	// 源码在**全局根**下（`<root>/<slug>/...`）：写盘位置与闭包都必须以它为基准，
	// 不能用调用方活动工作区（跨工作区改稿时那条路径根本不存在）。
	root, rerr := ensureArtifactGlobalRoot()
	if rerr != nil {
		m.respCode(c, false, "全局产物根不可用: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}

	// ① 按文件分组（一次面板交互通常只碰一个文件；多页产物可能碰多个）。
	order := make([]string, 0, 2)
	grouped := map[string][]artifacts.DesignOp{}
	for _, op := range ops {
		rel, _, _, ok := artifacts.ParseDataSrc(op.DataSrc)
		if !ok {
			// 没有 data-src：只允许 `#id` 降级定位，且必须在入口文件里。
			rel = man.Entry
		}
		if _, seen := grouped[rel]; !seen {
			order = append(order, rel)
		}
		grouped[rel] = append(grouped[rel], op)
	}

	// ② 全部在内存里算完（任何一条失败 → 一个字节都不写）。
	type fileEdit struct {
		rel     string
		abs     string
		old     []byte
		new     []byte
		applied []artifacts.DesignOp
		inverse []artifacts.DesignOp
	}
	edits := make([]fileEdit, 0, len(order))
	allApplied := make([]artifacts.DesignOp, 0, len(ops))
	allInverse := make([]artifacts.DesignOp, 0, len(ops))
	for _, rel := range order {
		if _, inVersion := man.Files[rel]; !inVersion {
			m.respCode(c, false, "选中的元素不在这一版的文件清单里: "+rel, codeOldStrNotFound, nil)
			return
		}
		if !artifactDesignEditableFile(rel) {
			m.respCode(c, false, "只能直接改页面文件（html/xhtml/svg）: "+rel, codeArtifactUnsupported, nil)
			return
		}
		// 闭包之外的文件在发布时会被静默丢掉 —— 宁可在写盘前拒绝，也不能让一次属性
		// 面板改稿把产物里别的文件从新版本里删掉。
		if !artifacts.RelUnderRoot(rel, artifactRoot) {
			m.respCode(c, false, "改稿只能落在产物根（"+artifactRoot+"）之内: "+rel, codeArtifactUnsupported, nil)
			return
		}
		blob, berr := st.ReadVersionFile(id, base, rel)
		if berr != nil {
			artifactRespErr(c, m, berr)
			return
		}
		// stamp 版本：blob 带 data-nid、磁盘源码不带（stamp 只改入库字节）。
		//
		// 基线比对用**去 stamp 后的源码**；但 ApplyDesignOps 必须跑在 **blob** 上：
		// data_src 的 line:col 是预览页（也就是 stamped blob）里的坐标，先去掉
		// data-nid 会让同一行后面元素的列号整体前移，改稿会落到相邻元素上。
		// 改完再把输出去 stamp 写回磁盘，源码仍然保持"没有 data-nid"的形态。
		stamped := man.Kind == artifacts.KindStamp || man.Stamp != nil
		source := blob
		applyBase := blob
		if stamped {
			source = artifacts.StripStampedBytes(blob)
			applyBase = blob
		} else {
			applyBase = source
		}
		abs, jerr := artifactJoinRoot(root, rel)
		if jerr != nil {
			m.respCode(c, false, jerr.Error(), codeArtifactEntryOutside, nil)
			return
		}
		disk, derr := os.ReadFile(abs)
		if derr != nil {
			// 源码文件不见了：改稿无从落盘。这不是"冲突"，是产物区被删了。
			m.respCode(c, false, "源码文件不存在: "+rel, codeArtifactEntryMissing, nil)
			return
		}
		// 源码里如果本来就有合法 data-nid（stamp 会 adopt 而不是新加），两边都
		// 归一化后再比，避免把"源码自带的 id"误判成磁盘被改。
		diskBase := disk
		if stamped {
			diskBase = artifacts.StripStampedBytes(disk)
		}
		if !bytes.Equal(diskBase, source) {
			// 纪律 2：磁盘已经不是用户看到的那一版。写回去会吃掉别人的改动。
			//
			// P1-9：这一支也带冲突详情 —— 但读的是**版本库里的这一版**（== base），
			// 不是磁盘。磁盘是"别人的新源码"，坐标已经漂移（data-src 是 stamped blob
			// 的坐标），拿它算"最新值"会指到别的元素上；版本库的字节与用户的坐标同源，
			// 读出来的是"版本里的现值"，正好是用户该拿来对照的那一列。
			m.respCode(c, false, "源码已被改动（磁盘与 v"+fmt.Sprint(base)+" 不一致），请刷新后重试",
				codeArtifactVersionConflict, designConflictPayload(st, id, art.Latest, ops))
			return
		}
		out, res, aerr := artifacts.ApplyDesignOps(applyBase, rel, grouped[rel])
		if aerr != nil {
			m.respCode(c, false, designErrMessage(aerr, rel), artifactDesignOpCode(aerr), nil)
			return
		}
		if stamped {
			out = artifacts.StripStampedBytes(out)
		}
		edits = append(edits, fileEdit{rel: rel, abs: abs, old: disk, new: out, applied: res.Applied, inverse: res.Inverse})
		allApplied = append(allApplied, res.Applied...)
		allInverse = append(allInverse, res.Inverse...)
	}
	changed := false
	for _, e := range edits {
		if !bytes.Equal(e.old, e.new) {
			changed = true
			break
		}
	}
	if !changed {
		// 改成原样（例如把文案改回原文案）：不产生空版本，也不写盘。
		m.resp(c, true, "", map[string]any{
			"ok":          true,
			"artifact_id": string(art.ID),
			"version":     art.Latest,
			"version_id":  man.VersionID,
			"changed":     false,
			"applied":     allApplied,
			"inverse":     allInverse,
			"files":       []string{},
		})
		return
	}

	// ③ 写盘：临时文件 + 改名；任何一步失败都把已写的恢复原字节。
	written := make([]fileEdit, 0, len(edits))
	for _, e := range edits {
		if bytes.Equal(e.old, e.new) {
			continue
		}
		if werr := artifactWriteFileAtomic(e.abs, e.new); werr != nil {
			for _, w := range written {
				_ = artifactWriteFileAtomic(w.abs, w.old)
			}
			m.respCode(c, false, "写源码失败: "+werr.Error(), codeArtifactBadRequest, nil)
			return
		}
		written = append(written, e)
	}
	rollback := func() {
		for _, w := range written {
			_ = artifactWriteFileAtomic(w.abs, w.old)
		}
	}

	// ④ 发布新版本（唯一写序，§5.7）：闭包与 artifact_cmd_publish 同一实现
	// （design 递归产物根，其余入口目录）。Design 走 PublishStamped 补 data-nid。
	files, closure, cerr := artifacts.CollectClosure(root, man.Entry, art.Type)
	if cerr != nil {
		rollback()
		if errors.Is(cerr, artifacts.ErrClosureTooLarge) {
			m.respCode(c, false, "产物超出上限: "+cerr.Error(), codeArtifactTooLarge, nil)
			return
		}
		m.respCode(c, false, "收集发布文件失败: "+cerr.Error(), codeArtifactBadRequest, nil)
		return
	}
	pubArt, ver, perr := st.PublishCollected(artifacts.PublishRequest{
		WSKey:      wsKey,
		Scope:      artifacts.ScopeGlobal,
		Entry:      man.Entry,
		Type:       art.Type,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser,
	}, closure.Root)
	if perr != nil {
		rollback()
		artifactRespErr(c, m, perr)
		return
	}
	if h := m.previewHostIfAny(ws); h != nil {
		h.Reload(pubArt.ID)
	}
	m.rememberPublishedArtifact(ws, strings.TrimSpace(str(c.Payload, "session_id")), pubArt.ID, pubArt.Latest)
	m.out.writeLine(map[string]any{
		"event_type":  "artifact_published",
		"workspace":   ws,
		"session_id":  strings.TrimSpace(str(c.Payload, "session_id")),
		"artifact_id": string(pubArt.ID),
		"version":     pubArt.Latest,
	})
	writtenRel := make([]string, 0, len(written))
	for _, w := range written {
		writtenRel = append(writtenRel, w.rel)
	}
	m.resp(c, true, "", map[string]any{
		"ok":          true,
		"artifact_id": string(pubArt.ID),
		"version":     pubArt.Latest,
		"version_id":  ver.VersionID,
		"changed":     pubArt.Latest != base,
		"applied":     allApplied,
		"inverse":     allInverse,
		"files":       writtenRel,
	})
}

// designConflictRow 冲突面板的一行：一条本地 op 在**最新版**里的现值（P1-9）。
//
// 只带展示要用的字段：前端已经把本地 op 原文留在自己手里，这里多回一份只会让
// "本地值"和"最新值"在两个地方各有一份真相。
type designConflictRow struct {
	Index    int    `json:"index"`
	Op       string `json:"op"`
	Selector string `json:"selector,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Prop     string `json:"prop,omitempty"`
	// setStyle 的最新值；setText 用 LatestText（两个字段分开，前端不用按 op 猜）。
	LatestValue  string `json:"latest_value,omitempty"`
	LatestText   string `json:"latest_text,omitempty"`
	LatestFound  bool   `json:"latest_found"`
	LatestAbsent bool   `json:"latest_absent,omitempty"`
	// 读不到/定位失败的原因。**不影响** latest_found 的语义：这里是"我们读不出来"，
	// false 才是"这一版里没有这个元素"。
	LatestError string `json:"latest_error,omitempty"`
}

// designConflictPayload VERSION_CONFLICT 的响应体：当前版本 + 逐条 op 的最新值。
//
// 为什么详情由 bridge 算而不是前端算：最新版的字节只在版本库里，前端手上的读模型是
// **用户看的那一版**的活 DOM —— 拿它当"最新值"会把冲突说反（用户会以为自己改的
// 正是最新值）。这里复用改稿本身的定位（ApplyDesignOps 的单 op 形态）：读出来的
// old_text/old_value 就是最新版里这个字段的现值。
//
// 详情读不出来**不影响**冲突本身：响应体仍然带 current_version，前端据此显示
// "最新值读不到"，而不是"元素被删了"。
func designConflictPayload(st *artifacts.Store, id artifacts.ArtifactID, version int, ops []artifacts.DesignOp) map[string]any {
	body := map[string]any{"current_version": version}
	if st == nil || version < 1 || len(ops) == 0 {
		return body
	}
	man, err := st.ReadManifest(id, version)
	if err != nil {
		return body
	}
	rows := designConflictRows(ops, man.Entry, func(rel string) ([]byte, error) {
		return st.ReadVersionFile(id, version, rel)
	})
	if len(rows) == 0 {
		return body
	}
	body["conflict"] = map[string]any{"latest_version": version, "rows": rows}
	return body
}

// designConflictRows 逐条 op 读出"这一版里这个字段现在是什么"。
//
// 每条 op **独立**跑（而不是整批一次）：一条定位失败（元素被删/改了结构）不该让其余
// 行的最新值一起丢掉 —— 多选批量时用户还要靠那些行判断保留哪几条。
func designConflictRows(ops []artifacts.DesignOp, entry string, read func(rel string) ([]byte, error)) []designConflictRow {
	rows := make([]designConflictRow, 0, len(ops))
	for i, op := range ops {
		row := designConflictRow{
			Index:    i,
			Op:       op.Op,
			Selector: op.Selector,
			Tag:      op.Tag,
			Prop:     strings.ToLower(strings.TrimSpace(op.Prop)),
		}
		rel := entry
		if r, _, _, ok := artifacts.ParseDataSrc(op.DataSrc); ok {
			rel = r
		}
		src, err := read(rel)
		if err != nil {
			row.LatestError = "读不到这一版的文件: " + rel
			rows = append(rows, row)
			continue
		}
		_, res, aerr := artifacts.ApplyDesignOps(src, rel, []artifacts.DesignOp{op})
		if aerr != nil {
			row.LatestError = designErrMessage(aerr, rel)
			rows = append(rows, row)
			continue
		}
		row.LatestFound = true
		if len(res.Applied) == 1 {
			row.LatestText = res.Applied[0].OldText
			row.LatestValue = res.Applied[0].OldValue
			// 逆操作是"删掉这条声明" = 最新版里本来就没有它（新增 ≠ 改成空值）。
			if len(res.Inverse) == 1 && res.Inverse[0].Remove {
				row.LatestAbsent = true
			}
		}
		rows = append(rows, row)
	}
	return rows
}

// decodeDesignOps 解 payload.ops（[]any → []DesignOp），并做条数/字段的基本校验。
//
// 为什么不用 mapstructure 之类：这里的形状是固定的 8 个字段，JSON 往返一次最省事，
// 而且能复用 artifacts.DesignOp 的 json tag（少一份手写映射 = 少一处漂移）。
func decodeDesignOps(raw any) ([]artifacts.DesignOp, error) {
	list, ok := raw.([]any)
	if !ok || len(list) == 0 {
		return nil, errors.New("ops 为空")
	}
	if len(list) > artifactDesignMaxOps {
		return nil, fmt.Errorf("一次最多 %d 条 op", artifactDesignMaxOps)
	}
	buf, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("ops 序列化失败: %w", err)
	}
	var ops []artifacts.DesignOp
	if err := json.Unmarshal(buf, &ops); err != nil {
		return nil, fmt.Errorf("ops 形状不合法: %w", err)
	}
	for i, op := range ops {
		if strings.TrimSpace(op.Op) == "" {
			return nil, fmt.Errorf("ops[%d].op 为空", i)
		}
		if len(op.Value) > artifactDesignMaxValueLen {
			return nil, fmt.Errorf("ops[%d].value 过长（>%d）", i, artifactDesignMaxValueLen)
		}
		if strings.TrimSpace(op.DataSrc) == "" && strings.TrimSpace(op.Selector) == "" {
			return nil, fmt.Errorf("ops[%d] 既没有 data_src 也没有 selector（无法定位）", i)
		}
	}
	return ops, nil
}

// artifactDesignEditableFile 只有页面文档能直接改稿（HTML/XHTML/SVG）。
//
// 为什么不放开 .css/.js：op 模型是"元素级"的（data-src 指向标签），对样式表/脚本
// 没有元素可定位；让它们进来只会得到一堆 OLD_STR_NOT_FOUND。
func artifactDesignEditableFile(rel string) bool {
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm", ".xhtml", ".svg":
		return true
	}
	return false
}

// designErrMessage 给前端一句能直接展示的话（错误码已经表达了类别）。
//
// 为什么不直接把 err.Error() 抛给用户：服务端的内部错误串是给排障看的（`design: invalid op`），
// 面板 toast 里出现它只会让人以为"改稿坏了"，而实际是"这个值不是合法 CSS"。
func designErrMessage(err error, rel string) string {
	switch {
	case errors.Is(err, artifacts.ErrDesignTargetNotFound):
		return "选中的元素在 " + rel + " 里找不到了（可能已改版，请刷新预览）"
	case errors.Is(err, artifacts.ErrDesignUnsupported):
		return "这个元素不能直接改（含子元素或没有内容），请改外层容器或用聊天改稿"
	case errors.Is(err, artifacts.ErrDesignInvalidOp):
		return "这个值不能直接写入（只支持字号/颜色/背景色/外边距/内边距的合法 CSS 值）"
	}
	return err.Error()
}

// artifactWriteFileAtomic tmp + rename：绝不留下写一半的源码文件（与 artifact_edit
// 的工具侧同一手法；权限沿用原文件，避免改稿把 0644 变成 0600）。
func artifactWriteFileAtomic(abs string, data []byte) error {
	dir := filepath.Dir(abs)
	mode := os.FileMode(0o644)
	if info, err := os.Stat(abs); err == nil {
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".artifact-design-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, abs); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// ———————————————————————— 设计系统（D3-A Slice 3） ————————————————————————

// artifactCmdDesignGet `artifact_cmd_design_get`：读产物的设计系统（只读，实施计划 §5）。
//
// 入参：`{workspace, id, token?, component?}`
// 回执：`{ok, artifact_id, schema, path, hash, token_count, component_count, truncated,
// warnings, tokens, components}`；给了 token/component 时只回那一条。
//
// 为什么和 Agent 工具 designsystem_get 走同一个 artifacts.LoadDesignSystem：读取顺序
// （产物区源码优先、store 镜像兜底）与解析规则只能有一份 —— 两处各写一遍，模型和用户
// 就会看到"同一个文件、两个结论"。错误码也逐字相同（DESIGN_SYSTEM_INVALID /
// TOKEN_NOT_FOUND / COMPONENT_NOT_FOUND / NOT_FOUND）。
//
// 只读：不过 artifactWriteGate，也不碰任何文件。
func (m *manager) artifactCmdDesignGet(c command) {
	ws, _, ok := m.artifactOptionalWorkspace(c)
	if !ok {
		return
	}
	// id 是其他产物命令的叫法；artifact_id 与工具参数同名，两个都收（脚本/模型各用各的）。
	rawID := strings.TrimSpace(str(c.Payload, "id"))
	if rawID == "" {
		rawID = strings.TrimSpace(str(c.Payload, "artifact_id"))
	}
	id := artifacts.ArtifactID(rawID)
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	token := strings.TrimSpace(str(c.Payload, "token"))
	component := strings.TrimSpace(str(c.Payload, "component"))
	if token != "" && component != "" {
		m.respCode(c, false, "token 与 component 只能给一个", codeArtifactBadRequest, nil)
		return
	}
	st, err := m.artifactStore(ws)
	if err != nil {
		m.respCode(c, false, "打开产物库失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	a, err := st.Get(id)
	if err != nil {
		artifactRespErr(c, m, err)
		return
	}
	// 全局库：不按来源工作区拒绝（WSKey 只是 badge/审计）。源码根是**全局根**，
	// 不是调用方活动工作区 —— 否则跨工作区打开时"源码优先"这一路永远读不到文件。
	globalRoot, rerr := artifactGlobalRoot()
	if rerr != nil {
		m.respCode(c, false, "全局产物根不可用: "+rerr.Error(), codeArtifactBadRequest, nil)
		return
	}
	ds, src, lerr := artifacts.LoadDesignSystem(globalRoot, st, a)
	if lerr != nil {
		switch {
		case errors.Is(lerr, artifacts.ErrDesignSystemInvalid):
			m.respCode(c, false, lerr.Error(), codeArtifactDesignSystemInvalid, nil)
		case errors.Is(lerr, artifacts.ErrDesignSystemNotFound):
			m.respCode(c, false, lerr.Error(), codeArtifactNotFound, nil)
		default:
			m.respCode(c, false, "读取设计系统失败: "+lerr.Error(), codeArtifactBadRequest, nil)
		}
		return
	}
	if token != "" {
		lk := ds.LookupToken(token)
		if !lk.Found {
			if len(lk.Candidates) > 0 {
				m.respCode(c, false, "token 名 \""+token+"\" 有歧义，请用其中一种写法: "+strings.Join(lk.Candidates, ", "),
					codeArtifactBadRequest, map[string]any{"candidates": lk.Candidates})
				return
			}
			m.respCode(c, false, "token 不存在: "+token, codeArtifactTokenNotFound, nil)
			return
		}
		m.respDesignData(c, artifacts.BuildDesignSystemTokenResult(id, src, ds, lk.Token))
		return
	}
	if component != "" {
		comp, found := ds.Component(component)
		if !found {
			m.respCode(c, false, "组件不存在: "+component, codeArtifactComponentNotFound, nil)
			return
		}
		m.respDesignData(c, artifacts.BuildDesignSystemComponentResult(id, src, ds, comp))
		return
	}
	m.respDesignData(c, artifacts.BuildDesignSystemSnapshot(id, src, ds, artifacts.DesignSystemBudgetChars))
}

// respDesignData 把一个设计系统读模型结构体回给调用方。
//
// 结构体 tag 是唯一契约（全量 / 单 token / 单组件共用信封）：手抄 map 就等于维护三份
// 会漂移的 JSON 形状。转 map 而不是直接 marshal，是为了走 m.resp 的统一回包通道。
func (m *manager) respDesignData(c command, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		m.respCode(c, false, "编码设计系统失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	var data map[string]any
	// UseNumber：token 值里可能有大整数（z 分类），走 float64 会改掉它的字面量。
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&data); err != nil {
		m.respCode(c, false, "编码设计系统失败: "+err.Error(), codeArtifactBadRequest, nil)
		return
	}
	m.resp(c, true, "", data)
}
