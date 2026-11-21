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
	if art.WSKey != wsKey {
		// 产物 id 是 wsKey+entry 派生的，跨工作区撞 id 说明调用方给错了 workspace。
		m.respCode(c, false, "产物不属于这个工作区", codeArtifactNotFound, nil)
		return
	}
	if art.Latest != base {
		m.respCode(c, false, fmt.Sprintf("这一版已过期（当前 v%d）", art.Latest), codeArtifactVersionConflict,
			map[string]any{"current_version": art.Latest})
		return
	}
	man, merr := st.ReadManifest(id, base)
	if merr != nil {
		artifactRespErr(c, m, merr)
		return
	}
	// partial（>2MB / frameset）页面没有 data-src，源码定位不成立 —— 与 UI 的能力判定
	// 用同一个函数，避免"按钮说不可编辑、命令却能改"。
	if entryBytes, rerr := st.ReadVersionFile(id, base, man.Entry); rerr == nil {
		if info := artifacts.DesignCapability(art, man, artifacts.InjectionPartial(entryBytes)); info.Mode != artifacts.DesignFull {
			m.respCode(c, false, "这个产物不支持直接改稿（"+string(info.Reason)+"）", codeArtifactUnsupported, nil)
			return
		}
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
		// 当前发布闭包仍是「入口目录、非递归」（D2-A 沿用既有 artifact_cmd_publish 口径）。
		// 编辑闭包之外的文件会在发布时被静默丢掉 —— 宁可在写盘前拒绝，也不能让一次
		// 属性面板改稿把多页产物的子页面从新版本里删掉。D3-A 的递归 Closure 落地后放开。
		if path.Dir(rel) != path.Dir(man.Entry) {
			m.respCode(c, false, "改稿暂只支持入口同目录文件（递归闭包在 D3-A）: "+rel, codeArtifactUnsupported, nil)
			return
		}
		blob, berr := st.ReadVersionFile(id, base, rel)
		if berr != nil {
			artifactRespErr(c, m, berr)
			return
		}
		abs, jerr := artifactJoinWorkspace(ws, rel)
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
		if !bytes.Equal(disk, blob) {
			// 纪律 2：磁盘已经不是用户看到的那一版。写回去会吃掉别人的改动。
			m.respCode(c, false, "源码已被改动（磁盘与 v"+fmt.Sprint(base)+" 不一致），请刷新后重试",
				codeArtifactVersionConflict, map[string]any{"current_version": art.Latest})
			return
		}
		out, res, aerr := artifacts.ApplyDesignOps(blob, rel, grouped[rel])
		if aerr != nil {
			m.respCode(c, false, designErrMessage(aerr, rel), artifactDesignOpCode(aerr), nil)
			return
		}
		edits = append(edits, fileEdit{rel: rel, abs: abs, old: blob, new: out, applied: res.Applied, inverse: res.Inverse})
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

	// ④ 发布新版本（唯一写序，§5.7）：闭包与 artifact_cmd_publish 同一口径
	// （入口所在目录的常规文件）。
	files, ferr := artifactCollectClosure(ws, man.Entry)
	if ferr != nil {
		rollback()
		m.respCode(c, false, "收集发布文件失败: "+ferr.Error(), codeArtifactBadRequest, nil)
		return
	}
	pubArt, ver, perr := st.Publish(artifacts.PublishRequest{
		WSKey:      wsKey,
		Entry:      man.Entry,
		Type:       art.Type,
		Files:      files,
		DeclaredBy: artifacts.DeclaredByUser,
	})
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

// artifactCollectClosure 收集入口目录的常规文件（与 artifact_cmd_publish 同一口径：
// 隐藏文件/临时文件不是产物的一部分）。
func artifactCollectClosure(ws, entryRel string) (map[string][]byte, error) {
	abs, err := artifactJoinWorkspace(ws, entryRel)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Dir(abs))
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte, len(entries))
	var total int64
	for _, e := range entries {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		rel := path.Join(path.Dir(entryRel), e.Name())
		p, jerr := artifactJoinWorkspace(ws, rel)
		if jerr != nil {
			return nil, jerr
		}
		info, ierr := e.Info()
		if ierr != nil {
			return nil, ierr
		}
		if info.Size() > artifactMaxFileBytes {
			return nil, fmt.Errorf("文件过大（>50MB）: %s", rel)
		}
		total += info.Size()
		if total > artifactMaxTotalBytes {
			return nil, errors.New("产物总体积超过 200MB")
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil, rerr
		}
		files[rel] = data
	}
	if len(files) == 0 {
		return nil, errors.New("入口所在目录没有可发布的文件")
	}
	return files, nil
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
