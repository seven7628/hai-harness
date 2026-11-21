package main

// preview_eval.go —— 在预览视图里执行 JS 的请求/应答通道（preview_locate/inspect 的地基）。
//
// 为什么要这条通道：`preview_locate`（selector → nid/rect）与 `preview_inspect`（nid →
// computed styles）读的都是**运行时**事实，静态解析 HTML 得不到（样式继承、布局、脚本改写）。
// 而能在预览页里执行 JS 的只有 Electron 主进程（WebContentsView.executeJavaScript）。
//
// 链路（三步，缺一不可）：
//   bridge 工具 → 事件 `preview_eval_request{id, src_path, expr}` → 渲染层收到后调 IPC
//   `artifact:evaluate` → 主进程 executeJavaScript → 渲染层回命令 `preview_eval_result{id,…}`
//
// 为什么不让工具直接打 HTTP 到预览宿主：宿主是**只读静态服务**（§19.1），给它开一个
// "执行任意 JS"的端点等于把只读边界改成 RCE 面；执行能力留在 Electron 主进程。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

var (
	// previewEvalTimeout 单次求值上限：页面卡死/视图不在时工具必须能失败退出，
	// 不能让模型的一次工具调用把 run 挂住（工具层还有 5min 兜底，但那是最后一道）。
	previewEvalTimeout = 5 * time.Second
	// previewEvalMaxResponse 返回 JSON 的字节上限：截图走 image 通道，不走这里。
	previewEvalMaxResponse = 256 << 10
)

// ErrPreviewEvalUnavailable 找不到可求值的视图（没打开预览 / Electron 通道不可用）。
//
// 单独一个错误：工具要把它翻译成"请先在右栏打开这个产物"的**行动建议**，
// 而不是一句笼统的内部错误。
var ErrPreviewEvalUnavailable = errors.New("preview eval unavailable: no matching preview view")

// previewEvalResult 渲染层回传的一次求值结果。
type previewEvalResult struct {
	Value json.RawMessage
	Err   string
}

// previewEvalReq 一条在途请求。
type previewEvalReq struct {
	ch chan previewEvalResult
}

// previewEvalHub 请求/应答表（按 id 关联；超时即删，不留悬挂等待者）。
type previewEvalHub struct {
	mu      sync.Mutex
	seq     uint64
	pending map[string]*previewEvalReq
}

// newRequest 登记一条请求，返回 id 与等待通道。
func (h *previewEvalHub) newRequest() (string, *previewEvalReq) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.pending == nil {
		h.pending = map[string]*previewEvalReq{}
	}
	h.seq++
	id := fmt.Sprintf("pe_%d", h.seq)
	r := &previewEvalReq{ch: make(chan previewEvalResult, 1)}
	h.pending[id] = r
	return id, r
}

// deliver 交付结果；未知 id（迟到/重复）直接丢 —— 不 panic、不日志噪音。
func (h *previewEvalHub) deliver(id string, res previewEvalResult) bool {
	h.mu.Lock()
	r := h.pending[id]
	if r != nil {
		delete(h.pending, id)
	}
	h.mu.Unlock()
	if r == nil {
		return false
	}
	select {
	case r.ch <- res:
	default: // 已经有人交付过（重复回包）
	}
	return true
}

func (h *previewEvalHub) forget(id string) {
	h.mu.Lock()
	delete(h.pending, id)
	h.mu.Unlock()
}

// evalInPreview 在指定预览视图里执行 expr 并等结果。
//
// srcPath 用**产物标签的 srcPath**（`artifact:<id>[@vN]`）：它已经是视图池的身份键，
// 渲染层据此找到唯一视图；传空 = 当前激活的预览视图（模型最常见的场景）。
func (m *manager) evalInPreview(ctx context.Context, srcPath, expr string) (json.RawMessage, error) {
	if expr == "" {
		return nil, errors.New("preview eval: empty expression")
	}
	id, req := m.previewEval.newRequest()
	m.out.writeLine(map[string]any{
		"event_type": "preview_eval_request",
		"id":         id,
		"src_path":   srcPath,
		"expr":       expr,
	})
	timeout := time.NewTimer(previewEvalTimeout)
	defer timeout.Stop()
	select {
	case <-ctx.Done():
		m.previewEval.forget(id)
		return nil, ctx.Err()
	case <-timeout.C:
		m.previewEval.forget(id)
		return nil, ErrPreviewEvalUnavailable
	case res := <-req.ch:
		if res.Err != "" {
			return nil, errors.New(res.Err)
		}
		if len(res.Value) > previewEvalMaxResponse {
			return nil, fmt.Errorf("preview eval: response too large (%d bytes)", len(res.Value))
		}
		return res.Value, nil
	}
}

// artifactCmdPreviewEvalResult 渲染层回包（内部命令，不对 UI 暴露）。
func (m *manager) artifactCmdPreviewEvalResult(c command) {
	id := str(c.Payload, "id")
	if id == "" {
		m.respCode(c, false, "id 为空", codeArtifactBadRequest, nil)
		return
	}
	var value json.RawMessage
	if v, ok := c.Payload["value"]; ok && v != nil {
		if b, err := json.Marshal(v); err == nil {
			value = b
		}
	}
	delivered := m.previewEval.deliver(id, previewEvalResult{Value: value, Err: str(c.Payload, "error")})
	m.resp(c, true, "", map[string]any{"delivered": delivered})
}
