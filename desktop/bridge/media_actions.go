package main

// 媒体卡片的宿主动作（2026-12-16，P2）：
//
//   - media_save          「保存到工作区」：把媒体库里的图复制到 <workspace>/assets/（重名加后缀）；
//   - media_save_artifact 「保存为产物」：经 Open Artifact 的 Artifact 工具建一个 page 产物，
//     写 index.html + 图片文件（媒体 → 产物的升级路径，设计文档 §3.5）。
//
// 两个命令都只从媒体库的 sha 取字节（媒体库是唯一真相源），不信任渲染层传来的路径。

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"html"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/media"
	"github.com/seven7628/hai-harness/platform"
)

// workspaceKnown 该路径是不是已登记/已装配的工作区（保存目标必须是用户的工作区）。
func (m *manager) workspaceKnown(path string) bool {
	if m == nil {
		return false
	}
	path = filepath.Clean(strings.TrimSpace(path))
	if path == "" || path == "." || !filepath.IsAbs(path) {
		return false
	}
	m.mu.Lock()
	_, ok := m.workspaces[path]
	m.mu.Unlock()
	if ok {
		return true
	}
	if m.wsReg != nil {
		for _, e := range m.wsReg.list() {
			if e.Path == path {
				return true
			}
		}
	}
	// 产物根（平台会话）与插件虚拟 Project 的运行时不在 m.workspaces 里，但它们的
	// 根就是会话的 workspace（与 m.runtime 的判据一致）。
	if w := m.platformWire(); w != nil {
		w.mu.Lock()
		_, ok := w.runtimeByRoot[path]
		w.mu.Unlock()
		if ok {
			return true
		}
	}
	if id := pluginIDFromHomePath(path); id != "" {
		m.mu.Lock()
		_, ok := m.pluginRuntimes[id]
		m.mu.Unlock()
		if ok {
			return true
		}
	}
	return false
}

// handleMediaSave 「保存到工作区」：复制到 <ws>/assets/image-<sha16>.<ext>（重名加后缀）。
func (m *manager) handleMediaSave(c command, ws string) {
	ws = filepath.Clean(strings.TrimSpace(ws))
	if ws == "" || !filepath.IsAbs(ws) {
		m.respCode(c, false, "workspace 为空", "invalid_workspace", nil)
		return
	}
	if !m.workspaceKnown(ws) {
		m.respCode(c, false, "工作区未登记: "+ws, "invalid_workspace", nil)
		return
	}
	sha := strings.ToLower(strings.TrimSpace(str(c.Payload, "sha")))
	if sha == "" {
		m.respCode(c, false, "sha 为空", "invalid_arguments", nil)
		return
	}
	st := sharedMediaStore()
	if st == nil {
		m.respCode(c, false, "媒体库不可用", "media_unsupported", nil)
		return
	}
	if _, err := st.Path(sha); err != nil {
		m.respCode(c, false, "媒体库里找不到这张图: "+err.Error(), "media_missing", nil)
		return
	}
	dest := filepath.Join(ws, "assets")
	base := "image-" + strings.TrimPrefix(core.MediaIDOf(sha), "med_")
	out, err := st.CopyTo(sha, dest, base)
	if err != nil {
		m.respCode(c, false, "保存失败: "+err.Error(), "media_save_failed", nil)
		return
	}
	rel, rerr := filepath.Rel(ws, out)
	if rerr != nil {
		rel = out
	}
	m.resp(c, true, "", map[string]any{"path": out, "rel": filepath.ToSlash(rel)})
}

// artifactToolCaller 是 tools.call 的最小接口（*platform.Client 满足；测试注入假实现）。
type artifactToolCaller interface {
	CallWithTimeout(ctx context.Context, timeout time.Duration, method string, params any, out any) error
}

// mediaArtifactResult 两次 publish 用到的结果字段。
type mediaArtifactResult struct {
	URL     string `json:"url"`
	ViewURL string `json:"view_url"`
}

// handleMediaSaveArtifact 「保存为产物」：建一个 page 产物，把图放进它的文件夹并
// 写一个最小展示页。daemon 未连接 / Artifact 工具未列出 → 明确报 platform_unavailable
// （不静默失败）。ws = 命令的顶层工作区（Caller.Workspace 的兜底来源）。
func (m *manager) handleMediaSaveArtifact(c command, ws string) {
	sha := strings.ToLower(strings.TrimSpace(str(c.Payload, "sha")))
	if sha == "" {
		m.respCode(c, false, "sha 为空", "invalid_arguments", nil)
		return
	}
	st := sharedMediaStore()
	if st == nil {
		m.respCode(c, false, "媒体库不可用", "media_unsupported", nil)
		return
	}
	rec, ok := st.LookupID(core.MediaIDOf(sha))
	if !ok || rec.SHA != sha {
		rec = media.Record{SHA: sha}
	}
	if _, err := st.Path(sha); err != nil {
		m.respCode(c, false, "媒体库里找不到这张图: "+err.Error(), "media_missing", nil)
		return
	}
	data, err := st.Read(sha)
	if err != nil || len(data) == 0 {
		m.respCode(c, false, "读取媒体文件失败", "media_missing", nil)
		return
	}
	mime := rec.Mime
	if mime == "" {
		mime = media.SniffImageMime(data)
	}
	if core.MediaExt(mime) == "" {
		m.respCode(c, false, "不支持的图像类型: "+mime, "media_unsupported", nil)
		return
	}
	cl := platformClientForEngine()
	if cl == nil {
		m.respCode(c, false, "平台未连接（Open Artifact daemon 不可用）", "platform_unavailable", nil)
		return
	}
	if _, ok := cl.Catalog().Get("Artifact"); !ok {
		m.respCode(c, false, "平台的 Artifact 工具不可用", "platform_unavailable", nil)
		return
	}
	title := strings.TrimSpace(str(c.Payload, "title"))
	if title == "" {
		title = mediaArtifactTitle(rec, sha)
	}
	alt := rec.Alt
	if strings.TrimSpace(alt) == "" {
		alt = title
	}
	callerWS := strings.TrimSpace(str(c.Payload, "workspace"))
	if callerWS == "" {
		callerWS = strings.TrimSpace(ws)
	}
	res, err := publishMediaArtifact(context.Background(), cl, platform.Caller{
		Session:   str(c.Payload, "session_id"),
		Workspace: callerWS,
	}, title, data, mime, alt)
	if err != nil {
		code := "media_artifact_failed"
		if pc := string(platform.CodeOf(err)); pc != "" {
			code = pc
		}
		m.respCode(c, false, "保存为产物失败: "+err.Error(), code, nil)
		return
	}
	m.resp(c, true, "", map[string]any{"url": res.URL, "view_url": res.ViewURL})
}

// publishMediaArtifact 两步 publish：先建 page 产物拿到 url，再写 index.html + 图片。
// 写成独立函数是为了能用假 caller 单测（不依赖真 daemon）。
func publishMediaArtifact(ctx context.Context, caller artifactToolCaller, info platform.Caller, title string, data []byte, mime, alt string) (mediaArtifactResult, error) {
	if caller == nil {
		return mediaArtifactResult{}, errors.New("platform client is nil")
	}
	ext := core.MediaExt(mime)
	if ext == "" {
		return mediaArtifactResult{}, fmt.Errorf("unsupported mime %q", mime)
	}
	if strings.TrimSpace(title) == "" {
		title = "Generated image"
	}
	call := func(args map[string]any, out *mediaArtifactResult) error {
		var raw mediaArtifactResult
		params := platform.ToolCallParams{Name: "Artifact", Arguments: args, Caller: info}
		if err := caller.CallWithTimeout(ctx, platform.ToolCallTimeout, "tools.call", params, &raw); err != nil {
			return err
		}
		*out = raw
		return nil
	}
	var created mediaArtifactResult
	if err := call(map[string]any{
		"action":   "publish",
		"type_url": "open-artifact://type/page",
		"title":    title,
		"location": "home",
		"open":     "after_first_write",
	}, &created); err != nil {
		return mediaArtifactResult{}, err
	}
	if strings.TrimSpace(created.URL) == "" {
		return mediaArtifactResult{}, errors.New("platform returned no artifact url")
	}
	imgFile := "image." + ext
	var updated mediaArtifactResult
	if err := call(map[string]any{
		"action": "publish",
		"url":    created.URL,
		"files": map[string]any{
			"index.html": mediaArtifactHTML(title, alt, imgFile),
			imgFile: map[string]any{
				"content":  base64.StdEncoding.EncodeToString(data),
				"encoding": "base64",
			},
		},
	}, &updated); err != nil {
		return mediaArtifactResult{}, err
	}
	out := created
	if updated.URL != "" {
		out.URL = updated.URL
	}
	if updated.ViewURL != "" {
		out.ViewURL = updated.ViewURL
	}
	return out, nil
}

// mediaArtifactTitle 产物标题：优先 Origin.Prompt 的第一行（截 60 rune），否则按 id 命名。
func mediaArtifactTitle(rec media.Record, sha string) string {
	if rec.Origin != nil {
		p := strings.TrimSpace(rec.Origin.Prompt)
		if p != "" {
			if i := strings.IndexByte(p, '\n'); i >= 0 {
				p = strings.TrimSpace(p[:i])
			}
			if utf8.RuneCountInString(p) > 60 {
				r := []rune(p)
				p = string(r[:60]) + "…"
			}
			if p != "" {
				return p
			}
		}
	}
	return "Generated image " + core.MediaIDOf(sha)
}

// mediaArtifactHTML 最小展示页：居中显示原图（深浅主题都不突兀的中性底）。
// 资源只用同目录的相对文件名（产物文件夹内的相对 URL 由 daemon 直接服务）。
func mediaArtifactHTML(title, alt, imgFile string) string {
	return `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<title>` + html.EscapeString(title) + `</title>
<style>
html,body{margin:0;height:100%;background:#1a1a19}
body{display:flex;align-items:center;justify-content:center}
img{display:block;max-width:100%;max-height:100%;object-fit:contain}
</style>
</head>
<body>
<img src="` + html.EscapeString(imgFile) + `" alt="` + html.EscapeString(alt) + `">
</body>
</html>
`
}
