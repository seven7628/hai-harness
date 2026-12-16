package media

// ComfyUI 后端（2026-12-10，本地图像生成）。
//
// 接口（ComfyUI 的事实标准，不依赖其 SDK）：
//
//	POST {base}/prompt             提交节点图 → {"prompt_id": "...", "node_errors": {...}}
//	GET  {base}/history/{id}       轮询结果 → {id: {"outputs": {"9": {"images": [...]}}, "status": {...}}}
//	GET  {base}/view?filename=&subfolder=&type=output   取图字节
//	GET  {base}/object_info/CheckpointLoaderSimple     （未指定 checkpoint 时）列出已装模型
//
// 为什么是「轮询 history」而不是 WebSocket 进度：阶段一的目标是把图像拿回来，
// 进度条画的是「已提交 → 采样中 → 收尾」（真实阶段，不编百分比）。WebSocket
// 的 `execution_cached` / `progress` 帧是下一步的事 —— 要它就得带重连的 WS 客户端，
// 而且 ComfyUI 的 WS 协议不带版本号，升级时会静默坏。
//
// 节点图是标准的 SD 文生图最小图（CheckpointLoaderSimple → CLIPTextEncode ×2 →
// EmptyLatentImage → KSampler → VAEDecode → SaveImage）。换 checkpoint 即可切模型。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// ComfyUI 默认值（ComfyUI 默认监听 8188）。
const (
	DefaultComfyUIBaseURL    = "http://127.0.0.1:8188"
	defaultComfyPollInterval = 400 * time.Millisecond
	maxComfyWorkflowSteps    = 50
	maxComfyImageBytes       = 40 << 20 // 单张取回上限（ComfyUI 输出可能是 4K PNG）
)

// ComfyUIBackend 本地 ComfyUI 适配器。
type ComfyUIBackend struct {
	BaseURL string
	// Checkpoint workflow 里的 ckpt_name；空 = 启动时取 /object_info 的第一个。
	Checkpoint string
	// Steps 采样步数（0 = 20）。
	Steps int
	// PollInterval 轮询 /history 的间隔（0 = 400ms）。
	PollInterval time.Duration
	// Seed 采样种子（0 = 每次随机）。
	Seed   int64
	Client *http.Client
}

func (b *ComfyUIBackend) Name() string { return "comfyui" }

func (b *ComfyUIBackend) Model() string {
	if strings.TrimSpace(b.Checkpoint) != "" {
		return b.Checkpoint
	}
	return "comfyui"
}

func (b *ComfyUIBackend) base() string {
	if strings.TrimSpace(b.BaseURL) == "" {
		return DefaultComfyUIBaseURL
	}
	return strings.TrimRight(strings.TrimSpace(b.BaseURL), "/")
}

func (b *ComfyUIBackend) client() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (b *ComfyUIBackend) pollInterval() time.Duration {
	if b.PollInterval > 0 {
		return b.PollInterval
	}
	return defaultComfyPollInterval
}

func (b *ComfyUIBackend) steps() int {
	if b.Steps > 0 {
		return b.Steps
	}
	return 20
}

// Generate 提交图 → 等 history → 取图字节（不落盘；落盘是调用方的事）。
func (b *ComfyUIBackend) Generate(ctx context.Context, req ImageGenerateRequest, onProgress func(ImageGenProgress)) ([]GeneratedImage, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, &ImageBackendError{Backend: "comfyui", Body: "prompt is empty"}
	}
	ckpt := strings.TrimSpace(b.Checkpoint)
	if ckpt == "" {
		var err error
		ckpt, err = b.firstCheckpoint(ctx)
		if err != nil {
			return nil, err
		}
	}
	w, h := parseImageSize(req.Size)
	n := req.N
	if n <= 0 {
		n = 1
	}
	seed := b.Seed
	if seed == 0 {
		seed = time.Now().UnixNano() & 0x7fffffff
	}
	steps := b.steps()
	if steps > maxComfyWorkflowSteps {
		steps = maxComfyWorkflowSteps
	}
	wf := comfyWorkflow(ckpt, prompt, w, h, n, steps, seed)

	if onProgress != nil {
		onProgress(ImageGenProgress{Stage: "submitted", Message: "queued in ComfyUI"})
	}
	promptID, err := b.submit(ctx, wf)
	if err != nil {
		return nil, err
	}
	if onProgress != nil {
		onProgress(ImageGenProgress{Stage: "sampling", Message: "ComfyUI sampling", Max: steps})
	}
	files, err := b.wait(ctx, promptID)
	if err != nil {
		return nil, err
	}
	out := make([]GeneratedImage, 0, len(files))
	for i, f := range files {
		if onProgress != nil {
			onProgress(ImageGenProgress{Stage: "saving", Value: i + 1, Max: len(files), Message: fmt.Sprintf("image %d/%d received", i+1, len(files))})
		}
		data, err := b.fetch(ctx, f)
		if err != nil {
			return nil, err
		}
		mime := comfyMimeOf(f.Filename, data)
		if mime == "" {
			return nil, &ImageBackendError{Backend: "comfyui", Body: "ComfyUI output is not a recognised image", Sentry: core.ErrUnsupportedMime}
		}
		out = append(out, GeneratedImage{Data: data, Mime: mime})
	}
	if len(out) == 0 {
		return nil, &ImageBackendError{Backend: "comfyui", Body: "ComfyUI returned no images"}
	}
	return out, nil
}

// firstCheckpoint 从 /object_info/CheckpointLoaderSimple 列出的已装模型里取第一个。
func (b *ComfyUIBackend) firstCheckpoint(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base()+"/object_info/CheckpointLoaderSimple", nil)
	if err != nil {
		return "", &ImageBackendError{Backend: "comfyui", Body: err.Error()}
	}
	resp, err := b.client().Do(req)
	if err != nil {
		return "", comfyTransportError(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: truncateErrBody(raw), Sentry: classifyComfyStatus(resp.StatusCode)}
	}
	// 形状：{"CheckpointLoaderSimple":{"input":{"required":{"ckpt_name":[["a.safetensors","b.safetensors"],{}]}}}}
	var info struct {
		Node struct {
			Input struct {
				Required struct {
					CkptName []json.RawMessage `json:"ckpt_name"`
				} `json:"required"`
			} `json:"input"`
		} `json:"CheckpointLoaderSimple"`
	}
	if err := json.Unmarshal(raw, &info); err != nil {
		return "", &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: "invalid object_info response: " + err.Error()}
	}
	if len(info.Node.Input.Required.CkptName) == 0 {
		return "", &ImageBackendError{Backend: "comfyui", Body: "no checkpoint declared by CheckpointLoaderSimple"}
	}
	var names []string
	if err := json.Unmarshal(info.Node.Input.Required.CkptName[0], &names); err != nil || len(names) == 0 {
		return "", &ImageBackendError{Backend: "comfyui", Body: "ComfyUI has no checkpoints installed"}
	}
	return names[0], nil
}

func (b *ComfyUIBackend) submit(ctx context.Context, wf map[string]any) (string, error) {
	body, err := json.Marshal(map[string]any{"prompt": wf, "client_id": "hai-harness"})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base()+"/prompt", bytes.NewReader(body))
	if err != nil {
		return "", &ImageBackendError{Backend: "comfyui", Body: err.Error()}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := b.client().Do(req)
	if err != nil {
		return "", comfyTransportError(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: err.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: truncateErrBody(raw), Sentry: classifyComfyStatus(resp.StatusCode)}
	}
	var parsed struct {
		PromptID   string                     `json:"prompt_id"`
		NodeErrors map[string]json.RawMessage `json:"node_errors"`
		Error      json.RawMessage            `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", &ImageBackendError{Backend: "comfyui", Body: "invalid /prompt response: " + err.Error()}
	}
	if parsed.PromptID == "" {
		msg := truncateErrBody(raw)
		// 工作流 / checkpoint 名不对不是「生成被拒」，是配置问题：不给 Sentinel，
		// 让用户按原文改配置（错误文本必须有原因，绝不空话）。
		return "", &ImageBackendError{Backend: "comfyui", Body: "ComfyUI rejected the workflow: " + msg}
	}
	return parsed.PromptID, nil
}

// comfyImageRef history 里的一张输出图（/view 的三个查询参数）。
type comfyImageRef struct {
	Filename  string `json:"filename"`
	Subfolder string `json:"subfolder"`
	Type      string `json:"type"`
}

// wait 轮询 /history/{id} 直到有输出或失败；ctx 到期即返回。
func (b *ComfyUIBackend) wait(ctx context.Context, promptID string) ([]comfyImageRef, error) {
	endpoint := b.base() + "/history/" + url.PathEscape(promptID)
	ticker := time.NewTicker(b.pollInterval())
	defer ticker.Stop()
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, &ImageBackendError{Backend: "comfyui", Body: err.Error()}
		}
		resp, err := b.client().Do(req)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, &ImageBackendError{Backend: "comfyui", Sentry: core.ErrMediaTimeout, Body: "timed out waiting for ComfyUI"}
			}
			if ctx.Err() != nil {
				return nil, err
			}
			return nil, comfyTransportError(err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if readErr != nil {
			return nil, &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: readErr.Error()}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: truncateErrBody(raw), Sentry: classifyComfyStatus(resp.StatusCode)}
		}
		var history map[string]struct {
			Outputs map[string]struct {
				Images []comfyImageRef `json:"images"`
			} `json:"outputs"`
			Status struct {
				StatusStr string            `json:"status_str"`
				Completed bool              `json:"completed"`
				Messages  []json.RawMessage `json:"messages"`
			} `json:"status"`
		}
		if err := json.Unmarshal(raw, &history); err != nil {
			return nil, &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: "invalid /history response: " + err.Error()}
		}
		if entry, ok := history[promptID]; ok {
			if entry.Status.StatusStr == "error" {
				return nil, &ImageBackendError{
					Backend: "comfyui",
					Body:    "ComfyUI execution failed: " + comfyStatusMessage(entry.Status.Messages),
					Sentry:  classifyComfyExecution(entry.Status.Messages),
				}
			}
			var out []comfyImageRef
			for _, node := range entry.Outputs {
				for _, img := range node.Images {
					if img.Filename != "" {
						out = append(out, img)
					}
				}
			}
			if len(out) > 0 {
				return out, nil
			}
			if entry.Status.Completed {
				// 完成但无输出：别空转（等下去只会撞超时）。
				return nil, &ImageBackendError{Backend: "comfyui", Body: "ComfyUI completed with no image outputs"}
			}
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, &ImageBackendError{Backend: "comfyui", Sentry: core.ErrMediaTimeout, Body: "timed out waiting for ComfyUI"}
			}
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (b *ComfyUIBackend) fetch(ctx context.Context, ref comfyImageRef) ([]byte, error) {
	q := url.Values{}
	q.Set("filename", ref.Filename)
	q.Set("subfolder", ref.Subfolder)
	q.Set("type", ref.Type)
	if ref.Type == "" {
		q.Set("type", "output")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.base()+"/view?"+q.Encode(), nil)
	if err != nil {
		return nil, &ImageBackendError{Backend: "comfyui", Body: err.Error()}
	}
	resp, err := b.client().Do(req)
	if err != nil {
		return nil, comfyTransportError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: truncateErrBody(raw), Sentry: classifyComfyStatus(resp.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxComfyImageBytes+1))
	if err != nil {
		return nil, &ImageBackendError{Backend: "comfyui", Status: resp.StatusCode, Body: err.Error()}
	}
	if len(data) > maxComfyImageBytes {
		return nil, &ImageBackendError{Backend: "comfyui", Body: "image exceeds size limit", Sentry: core.ErrMediaTooLarge}
	}
	return data, nil
}

// comfyWorkflow 标准 SD 文生图最小图（节点号稳定：测试按号断言）。
func comfyWorkflow(ckpt, prompt string, width, height, batch, steps int, seed int64) map[string]any {
	return map[string]any{
		"3": map[string]any{
			"class_type": "KSampler",
			"inputs": map[string]any{
				"seed": seed, "steps": steps, "cfg": 7.0, "sampler_name": "euler", "scheduler": "normal", "denoise": 1.0,
				"model": []any{"4", 0}, "positive": []any{"6", 0}, "negative": []any{"7", 0}, "latent_image": []any{"5", 0},
			},
		},
		"4": map[string]any{"class_type": "CheckpointLoaderSimple", "inputs": map[string]any{"ckpt_name": ckpt}},
		"5": map[string]any{"class_type": "EmptyLatentImage", "inputs": map[string]any{"width": width, "height": height, "batch_size": batch}},
		"6": map[string]any{"class_type": "CLIPTextEncode", "inputs": map[string]any{"text": prompt, "clip": []any{"4", 1}}},
		"7": map[string]any{"class_type": "CLIPTextEncode", "inputs": map[string]any{"text": "", "clip": []any{"4", 1}}},
		"8": map[string]any{"class_type": "VAEDecode", "inputs": map[string]any{"samples": []any{"3", 0}, "vae": []any{"4", 2}}},
		"9": map[string]any{"class_type": "SaveImage", "inputs": map[string]any{"filename_prefix": "hai-harness", "images": []any{"8", 0}}},
	}
}

// parseImageSize "1024x1024" → (1024, 1024)；空/auto/非法 → 1024²（上游默认）。
func parseImageSize(size string) (int, int) {
	s := strings.ToLower(strings.TrimSpace(size))
	if s == "" || s == "auto" {
		return 1024, 1024
	}
	parts := strings.SplitN(s, "x", 2)
	if len(parts) != 2 {
		return 1024, 1024
	}
	w, err1 := strconv.Atoi(parts[0])
	h, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || w <= 0 || h <= 0 || w > 4096 || h > 4096 {
		return 1024, 1024
	}
	return w, h
}

func classifyComfyStatus(status int) error {
	switch status {
	case http.StatusTooManyRequests:
		return core.ErrMediaQuota
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return core.ErrMediaTimeout
	}
	return nil
}

// classifyComfyExecution 执行失败的消息里若是 OOM/配额类给哨兵（无则 nil）。
func classifyComfyExecution(msgs []json.RawMessage) error {
	text := strings.ToLower(comfyStatusMessage(msgs))
	switch {
	case strings.Contains(text, "out of memory"), strings.Contains(text, "oom"):
		return core.ErrMediaQuota
	case strings.Contains(text, "timeout"), strings.Contains(text, "timed out"):
		return core.ErrMediaTimeout
	}
	return nil
}

// comfyStatusMessage 把 status.messages 里的可读部分拼出来（ComfyUI 形如
// [["execution_error", {"exception_message": "..."}], ...]）。
func comfyStatusMessage(msgs []json.RawMessage) string {
	var parts []string
	for _, m := range msgs {
		var arr []json.RawMessage
		if json.Unmarshal(m, &arr) != nil || len(arr) < 2 {
			continue
		}
		var kind string
		if json.Unmarshal(arr[0], &kind) != nil {
			continue
		}
		var detail struct {
			ExceptionMessage string `json:"exception_message"`
		}
		if json.Unmarshal(arr[1], &detail) == nil && detail.ExceptionMessage != "" {
			parts = append(parts, kind+": "+detail.ExceptionMessage)
		} else if kind == "execution_interrupted" {
			parts = append(parts, kind)
		}
	}
	if len(parts) == 0 {
		return "unknown execution error"
	}
	out := strings.Join(parts, "; ")
	if len(out) > 600 {
		out = out[:600] + "…"
	}
	return out
}

func comfyTransportError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return &ImageBackendError{Backend: "comfyui", Sentry: core.ErrMediaTimeout, Body: "ComfyUI request timed out"}
	}
	return &ImageBackendError{Backend: "comfyui", Body: err.Error()}
}

// comfyMimeOf 按文件名后缀定 mime（ComfyUI 输出的文件后缀是权威的）；后缀缺失
// 时退回魔数嗅探；都不是 → ""（调用方按 media_unsupported 拒绝）。
func comfyMimeOf(filename string, data []byte) string {
	low := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(low, ".png"):
		return "image/png"
	case strings.HasSuffix(low, ".jpg"), strings.HasSuffix(low, ".jpeg"):
		return "image/jpeg"
	case strings.HasSuffix(low, ".webp"):
		return "image/webp"
	}
	return sniffImageMime(data)
}
