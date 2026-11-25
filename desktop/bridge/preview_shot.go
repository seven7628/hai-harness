package main

// preview_shot.go —— 预览视图截图（preview_screenshot 的地基，§17.7）。
//
// 为什么单独一条通道（不复用 preview_eval）：eval 的响应预算是 256KB，而一张"能看清
// 像素"的截图 200–400KB、base64 后更大。塞进 eval 只会让两边都变得可疑：
// eval 要么被截图撑爆上限，要么截图被 eval 的上限截断成半张图。
//
// 链路与 eval 同构（三步，缺一不可）：
//
//	bridge 工具 → 事件 `preview_shot_request{id, src_path, selector, full_page}`
//	→ 渲染层调 IPC `artifact:capture` → Electron capturePage
//	→ 渲染层回命令 `artifact_cmd_preview_shot_result{id, data_url|error}`
//
// 为什么落盘而不是直接把 data URL 交给工具：工具结果里塞一个几百 KB 的 data URL 会进
// 事件日志与会话文件（一次截图 = 几百 KB 的 jsonl）；而模型真正需要的是"看一眼"，
// 走 ImageSink 的图片块即可。文件是**临时证据**（1 小时清扫），不是产物。

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	// previewShotTimeout 单次截图上限：比 eval（5s）宽 —— 整页截图要等布局与字体稳定，
	// 页面里还有图片在解码。超时后工具必须能失败退出（不能让一次截图挂住 run）。
	previewShotTimeout = 8 * time.Second
)

const (
	// previewShotMaxBytes 落盘前的字节上限：超过 1MB 说明这不是"看一眼"，是原图。
	// 上限的意义是别让模型的一次调用把上下文与磁盘一起撑大。
	previewShotMaxBytes = 1 << 20
	// previewShotTTL 截图文件在 <globalRoot>/scratch/preview-shots/ 里活多久（1 小时）。
	previewShotTTL = time.Hour
)

// previewShotResult 渲染层回传的一次截图结果（DataURL 为 `data:image/png;base64,…`）。
type previewShotResult struct {
	DataURL string
	Width   int
	Height  int
	Err     string
}

// previewShotHub 请求/应答表（按 id 关联；超时即删，不留悬挂等待者）。
//
// 与 previewEvalHub 同构但**不共用**：两条通道的超时、上限、负载形态都不同，
// 合表会让"截图超时把 eval 一起拖死"成为可能。
type previewShotHub struct {
	mu      sync.Mutex
	seq     uint64
	pending map[string]chan previewShotResult
}

// newRequest 登记一条请求，返回 id 与等待通道（缓冲 1：交付方永不阻塞）。
func (h *previewShotHub) newRequest() (string, chan previewShotResult) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pending == nil {
		h.pending = map[string]chan previewShotResult{}
	}
	h.seq++
	id := fmt.Sprintf("ps_%d", h.seq)
	ch := make(chan previewShotResult, 1)
	h.pending[id] = ch
	return id, ch
}

// deliver 交付结果；未知 id（迟到/重复/超时后到）直接丢 —— 不 panic、不日志噪音。
func (h *previewShotHub) deliver(id string, res previewShotResult) bool {
	h.mu.Lock()
	ch := h.pending[id]
	if ch != nil {
		delete(h.pending, id)
	}
	h.mu.Unlock()
	if ch == nil {
		return false
	}
	select {
	case ch <- res:
	default: // 已经有人交付过（重复回包）
	}
	return true
}

// forget 撤回一条请求（超时/取消时调用，避免表随失败的调用无界增长）。
func (h *previewShotHub) forget(id string) {
	h.mu.Lock()
	delete(h.pending, id)
	h.mu.Unlock()
}

// shotInPreview 让渲染层截一张图，bridge 负责落盘与清理，返回 PNG 的**绝对路径**
// 与像素尺寸。
//
// 尺寸为什么由这里读而不是让渲染层顺路带回来：渲染层的 width/height 是"请求参数"，
// 而落盘字节的 IHDR 是**图本身**的事实；两者不一致时以图为准（工具结果要能解释
// "为什么这张图这么大"）。解析失败只回 0（不因此判整次截图失败）。
//
// ws 是工作区根（只做事件归因；落盘位置跟全局产物根走，见下）；srcPath 用产物标签的 srcPath
// （`artifact:<id>[@vN]`），渲染层据此找到唯一视图；空 = 当前激活的预览视图。
func (m *manager) shotInPreview(ctx context.Context, ws, srcPath, selector string, fullPage bool) (string, int, int, error) {
	id, ch := m.previewShot.newRequest()
	m.out.writeLine(map[string]any{
		"event_type": "preview_shot_request",
		"id":         id,
		"src_path":   srcPath,
		"selector":   selector,
		"full_page":  fullPage,
	})
	t := time.NewTimer(previewShotTimeout)
	defer t.Stop()
	var res previewShotResult
	select {
	case <-ctx.Done():
		m.previewShot.forget(id)
		return "", 0, 0, ctx.Err()
	case <-t.C:
		m.previewShot.forget(id)
		return "", 0, 0, errors.New("screenshot timeout: 预览视图没有响应（是否已关闭？）")
	case res = <-ch:
	}
	if res.Err != "" {
		return "", 0, 0, errors.New(res.Err)
	}
	raw, err := decodePNGDataURL(res.DataURL)
	if err != nil {
		return "", 0, 0, err
	}
	if len(raw) > previewShotMaxBytes {
		return "", 0, 0, fmt.Errorf("screenshot too large: %d bytes (limit %d)", len(raw), previewShotMaxBytes)
	}
	// 落点跟全局根走（工作区不再有 `.artifacts/`）：scratch/ 是库里唯一的临时区，
	// 截图与产物源码/版本库分开，1 小时清扫（见 previewShotTTL）。
	root, rerr := ensureArtifactGlobalRoot()
	if rerr != nil {
		return "", 0, 0, rerr
	}
	dir := filepath.Join(root, "scratch", "preview-shots")
	// 0700/0600：截图里可能有用户私有页面内容，只给本进程读。
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", 0, 0, err
	}
	path := filepath.Join(dir, id+".png")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return "", 0, 0, err
	}
	sweepShots(dir, previewShotTTL)
	w, h := pngDimensions(raw)
	return path, w, h, nil
}

// pngDimensions 从 IHDR 读宽高（PNG 前 8 字节是签名，紧接着 4 字节长度 + "IHDR" +
// 4 字节宽 + 4 字节高，全是大端）。不是 PNG / 太短 → (0, 0)。
func pngDimensions(raw []byte) (int, int) {
	const need = 24
	if len(raw) < need || string(raw[12:16]) != "IHDR" || string(raw[1:4]) != "PNG" {
		return 0, 0
	}
	w := int(binary.BigEndian.Uint32(raw[16:20]))
	h := int(binary.BigEndian.Uint32(raw[20:24]))
	if w < 0 || h < 0 {
		return 0, 0
	}
	return w, h
}

// decodePNGDataURL 解 data URL；只认 png（工具声明的 MimeType 是 image/png，
// 收到 jpeg 说明渲染层的参数漂了，早点失败比给模型一张错图好）。
func decodePNGDataURL(s string) ([]byte, error) {
	const p = "data:image/png;base64,"
	if !strings.HasPrefix(s, p) {
		return nil, errors.New("not a png data URL")
	}
	return base64.StdEncoding.DecodeString(s[len(p):])
}

// sweepShots 删掉 ttl 之前的截图：截图是临时证据，不是产物。
//
// 失败静默（目录不可读/删不掉）：清扫是优化，不该让"这次截图成功"变成错误。
func sweepShots(dir string, ttl time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-ttl)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// artifactCmdPreviewShotResult 渲染层回包（内部命令，不对 UI 暴露）。
func (m *manager) artifactCmdPreviewShotResult(c command) {
	id := str(c.Payload, "id")
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	delivered := m.previewShot.deliver(id, previewShotResult{
		DataURL: str(c.Payload, "data_url"),
		Width:   intNum(c.Payload, "width", 0),
		Height:  intNum(c.Payload, "height", 0),
		Err:     str(c.Payload, "error"),
	})
	m.resp(c, true, "", map[string]any{"delivered": delivered})
}
