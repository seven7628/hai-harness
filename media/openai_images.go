package media

// OpenAI Images 后端（2026-12-10；P2 图生图/编辑 2026-12-16）。
//
// 两个端点，都是 OpenAI 标准：
//   - 文生图：`POST {baseURL}/images/generations`（JSON）；
//   - 图生图/编辑：`POST {baseURL}/images/edits`（multipart/form-data，带参考图文件）。
// 这里**不**引入官方 SDK：一条 HTTP POST + 一个响应体，SDK 只会带来版本漂移
// （与 provider/ 各协议手写请求同一取舍）。
//
// 应答有两种形态：
//   - `b64_json`（gpt-image-*，以及请求里声明 response_format 的 dall-e）；
//   - `url`（dall-e 默认）—— 此时再 GET 一次把字节取回。取回时**不带 Authorization**
//     （URL 是上游签名的对象存储地址，把 API key 发给第三方主机是泄漏）。
//
// 编辑端点不是每个模型都有：dall-e-3 **没有** edits（MaxReferences=0），dall-e-2
// 收 1 张（`image`）；gpt-image-* 收多张（`image[]`，上限 16）。容量由
// MaxReferences 声明，工具在参数层就拦住（不会拿 400 当正常路径）。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// OpenAI 图像模型默认名（gpt-image-1 是 2026 年的当前代）。
const DefaultOpenAIImageModel = "gpt-image-1"

// maxImagesResponseBytes 图像响应的读取上限（base64 后 32MB 图约 43MB；4 张共
// 留余量）。超过即判上游异常，不无限读。
const maxImagesResponseBytes = 160 << 20

// maxFetchedImageBytes 从 url 拉回单张图的上限（与 Store 的 32MB 上限一致 + 余量）。
const maxFetchedImageBytes = 33 << 20

// maxOpenAIEditReferences gpt-image-* 编辑端点一次可带的参考图上限（OpenAI 文档：16）。
const maxOpenAIEditReferences = 16

// OpenAIImagesBackend POST /images/generations 与 /images/edits 后端。
type OpenAIImagesBackend struct {
	// BaseURL 形如 https://api.openai.com/v1（已含 /v1 或兼容网关的等价前缀）。
	BaseURL   string
	APIKey    string
	ModelName string
	// Client 可注入（测试用）；nil = 带 3min 超时的默认 client。
	Client *http.Client
}

func (b *OpenAIImagesBackend) Name() string { return "openai" }

func (b *OpenAIImagesBackend) Model() string {
	if strings.TrimSpace(b.ModelName) == "" {
		return DefaultOpenAIImageModel
	}
	return b.ModelName
}

// MaxReferences 实现 ReferenceCapacity：按模型声明编辑能力，未知模型不猜（0）。
func (b *OpenAIImagesBackend) MaxReferences() int {
	m := strings.ToLower(strings.TrimSpace(b.Model()))
	switch {
	case strings.HasPrefix(m, "dall-e-3"):
		return 0 // dall-e-3 没有 /images/edits
	case strings.HasPrefix(m, "dall-e-2"):
		return 1 // 单图 + 可选 mask
	case strings.HasPrefix(m, "gpt-image"):
		return maxOpenAIEditReferences
	}
	return 0
}

func (b *OpenAIImagesBackend) client() *http.Client {
	if b.Client != nil {
		return b.Client
	}
	return &http.Client{Timeout: 3 * time.Minute}
}

type openAIImagesRequest struct {
	Model          string `json:"model"`
	Prompt         string `json:"prompt"`
	N              int    `json:"n,omitempty"`
	Size           string `json:"size,omitempty"`
	Quality        string `json:"quality,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
}

type openAIImagesResponse struct {
	Data []struct {
		B64JSON       string `json:"b64_json"`
		URL           string `json:"url"`
		RevisedPrompt string `json:"revised_prompt"`
	} `json:"data"`
}

// Generate 调用 /images/generations（文生图）或 /images/edits（图生图）并回传字节
// （不落盘 —— 落盘是调用方的事）。
func (b *OpenAIImagesBackend) Generate(ctx context.Context, req ImageGenerateRequest, onProgress func(ImageGenProgress)) ([]GeneratedImage, error) {
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		return nil, &ImageBackendError{Backend: "openai", Body: "prompt is empty"}
	}
	n := req.N
	if n <= 0 {
		n = 1
	}
	model := b.Model()
	body := openAIImagesRequest{Model: model, Prompt: prompt, N: n, Size: req.Size, Quality: req.Quality}
	// gpt-image-* 恒返回 b64_json 且不接受 response_format（传了会 400 Unknown parameter）；
	// dall-e 系默认返回 url，显式要 b64 省一次下载往返。
	if strings.HasPrefix(strings.ToLower(model), "dall-e") {
		body.ResponseFormat = "b64_json"
	}
	var httpReq *http.Request
	var err error
	if len(req.References) > 0 {
		httpReq, err = b.buildEditsRequest(ctx, body, req.References)
	} else {
		httpReq, err = b.buildGenerationsRequest(ctx, body)
	}
	if err != nil {
		return nil, err
	}
	if onProgress != nil {
		onProgress(ImageGenProgress{Stage: "submitted", Message: "request submitted"})
	}
	resp, err := b.client().Do(httpReq)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &ImageBackendError{Backend: "openai", Sentry: core.ErrMediaTimeout}
		}
		return nil, &ImageBackendError{Backend: "openai", Body: err.Error()}
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxImagesResponseBytes+1))
	if err != nil {
		return nil, &ImageBackendError{Backend: "openai", Status: resp.StatusCode, Body: err.Error()}
	}
	if len(respBody) > maxImagesResponseBytes {
		return nil, &ImageBackendError{Backend: "openai", Status: resp.StatusCode, Body: "response exceeds size limit", Sentry: core.ErrMediaTooLarge}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &ImageBackendError{
			Backend: "openai", Status: resp.StatusCode,
			Body: truncateErrBody(respBody), Sentry: classifyOpenAIImageError(resp.StatusCode, string(respBody)),
		}
	}
	var parsed openAIImagesResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, &ImageBackendError{Backend: "openai", Status: resp.StatusCode, Body: "invalid JSON response: " + err.Error()}
	}
	if len(parsed.Data) == 0 {
		return nil, &ImageBackendError{Backend: "openai", Status: resp.StatusCode, Body: "response contained no images"}
	}
	out := make([]GeneratedImage, 0, len(parsed.Data))
	for i, item := range parsed.Data {
		if onProgress != nil {
			onProgress(ImageGenProgress{Stage: "saving", Value: i + 1, Max: len(parsed.Data), Message: fmt.Sprintf("image %d/%d received", i+1, len(parsed.Data))})
		}
		data, mime, err := b.imageBytes(ctx, item.B64JSON, item.URL)
		if err != nil {
			return nil, err
		}
		out = append(out, GeneratedImage{Data: data, Mime: mime, RevisedPrompt: item.RevisedPrompt})
	}
	return out, nil
}

func (b *OpenAIImagesBackend) endpoint(path string) string {
	return strings.TrimRight(strings.TrimSpace(b.BaseURL), "/") + path
}

func (b *OpenAIImagesBackend) buildGenerationsRequest(ctx context.Context, body openAIImagesRequest) (*http.Request, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint("/images/generations"), bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	return httpReq, nil
}

// buildEditsRequest 构造 multipart /images/edits 请求。
//
// 字段口径：单张参考图用 `image`；多张用 `image[]`（OpenAI multipart 数组约定）。
// 每张的 Content-Type 按真实图片类型写 —— 都写 octet-stream 时部分网关会拒收。
func (b *OpenAIImagesBackend) buildEditsRequest(ctx context.Context, body openAIImagesRequest, refs []ReferenceImage) (*http.Request, error) {
	if capN := b.MaxReferences(); capN == 0 {
		return nil, &ImageBackendError{
			Backend: "openai",
			Body:    fmt.Sprintf("model %q does not support image editing (reference images)", b.Model()),
			Sentry:  core.ErrMediaUnsupportedMod,
		}
	} else if len(refs) > capN {
		return nil, &ImageBackendError{
			Backend: "openai",
			Body:    fmt.Sprintf("model %q accepts at most %d reference image(s), got %d", b.Model(), capN, len(refs)),
		}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	field := func(name, value string) error {
		if value == "" {
			return nil
		}
		return mw.WriteField(name, value)
	}
	if err := field("model", body.Model); err != nil {
		return nil, err
	}
	if err := field("prompt", body.Prompt); err != nil {
		return nil, err
	}
	if body.N > 0 {
		if err := field("n", fmt.Sprintf("%d", body.N)); err != nil {
			return nil, err
		}
	}
	if err := field("size", body.Size); err != nil {
		return nil, err
	}
	if err := field("quality", body.Quality); err != nil {
		return nil, err
	}
	if err := field("response_format", body.ResponseFormat); err != nil {
		return nil, err
	}
	fileField := "image"
	if len(refs) > 1 {
		fileField = "image[]"
	}
	for i, ref := range refs {
		mime, err := referenceMime(ref)
		if err != nil {
			return nil, &ImageBackendError{Backend: "openai", Body: fmt.Sprintf("reference %d: %v", i, err), Sentry: core.ErrUnsupportedMime}
		}
		if len(ref.Data) == 0 {
			return nil, &ImageBackendError{Backend: "openai", Body: fmt.Sprintf("reference %d is empty", i)}
		}
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="reference-%d.%s"`, fileField, i, core.MediaExt(mime)))
		hdr.Set("Content-Type", mime)
		part, err := mw.CreatePart(hdr)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(ref.Data); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, b.endpoint("/images/edits"), &buf)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	if b.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+b.APIKey)
	}
	return httpReq, nil
}

// referenceMime 参考图的真实 mime：**只按魔数嗅探**，不信声明的 mime（改个名的
// 文本文件会被声明成 image/png 上传到上游，那是拿错误类型去撞 400）。白名单与
// core.MediaExt 同源。
func referenceMime(ref ReferenceImage) (string, error) {
	if m := sniffImageMime(ref.Data); m != "" {
		return m, nil
	}
	declared := strings.ToLower(strings.TrimSpace(ref.Mime))
	if declared == "" {
		declared = "(unknown)"
	}
	return "", fmt.Errorf("reference is not a supported image (png/jpeg/webp/gif), declared %s", declared)
}

func (b *OpenAIImagesBackend) imageBytes(ctx context.Context, b64, url string) ([]byte, string, error) {
	if b64 != "" {
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, "", &ImageBackendError{Backend: "openai", Body: "invalid base64 image: " + err.Error()}
		}
		mime := sniffImageMime(data)
		if mime == "" {
			return nil, "", &ImageBackendError{Backend: "openai", Body: "response is not a recognised image", Sentry: core.ErrUnsupportedMime}
		}
		return data, mime, nil
	}
	if url == "" {
		return nil, "", &ImageBackendError{Backend: "openai", Body: "image item has neither b64_json nor url"}
	}
	// 不在默认 client 上带 Authorization：这是第三方对象存储的签名 URL。
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, "", &ImageBackendError{Backend: "openai", Body: err.Error()}
	}
	resp, err := b.client().Do(req)
	if err != nil {
		return nil, "", &ImageBackendError{Backend: "openai", Body: err.Error()}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", &ImageBackendError{Backend: "openai", Status: resp.StatusCode, Body: "image download failed"}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchedImageBytes+1))
	if err != nil {
		return nil, "", &ImageBackendError{Backend: "openai", Body: err.Error()}
	}
	if len(data) > maxFetchedImageBytes {
		return nil, "", &ImageBackendError{Backend: "openai", Body: "image exceeds size limit", Sentry: core.ErrMediaTooLarge}
	}
	mime := sniffImageMime(data)
	if mime == "" {
		return nil, "", &ImageBackendError{Backend: "openai", Body: "downloaded file is not a recognised image", Sentry: core.ErrUnsupportedMime}
	}
	return data, mime, nil
}

// classifyOpenAIImageError 把 HTTP 状态 + 响应体翻译成哨兵错误（nil = 未分类）。
func classifyOpenAIImageError(status int, body string) error {
	low := strings.ToLower(body)
	switch {
	case strings.Contains(low, "content_policy") || strings.Contains(low, "content policy") ||
		strings.Contains(low, "safety") || strings.Contains(low, "moderation") || strings.Contains(low, "refused"):
		return core.ErrMediaRefused
	case status == http.StatusPaymentRequired || strings.Contains(low, "insufficient_quota") ||
		strings.Contains(low, "billing") || strings.Contains(low, "quota"):
		return core.ErrMediaQuota
	case status == http.StatusTooManyRequests:
		return core.ErrMediaQuota
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return core.ErrMediaTimeout
	}
	return nil
}

// SniffImageMime 导出给宿主用：把用户上传的 data URL 落库前先验明正身（像素内容
// 与声明的 mime 可能不一致）。返回 "" = 不是本阶段支持的图像。
func SniffImageMime(data []byte) string { return sniffImageMime(data) }

// sniffImageMime 按魔数判图片类型（不信任响应头）。返回 "" = 不是可识别的图像 ——
// 调用方按 media_unsupported 拒绝（不把一段非图片字节当 png 存进媒体库）。
func sniffImageMime(data []byte) string {
	ct := http.DetectContentType(data)
	switch {
	case strings.HasPrefix(ct, "image/png"):
		return "image/png"
	case strings.HasPrefix(ct, "image/jpeg"):
		return "image/jpeg"
	case strings.HasPrefix(ct, "image/webp"):
		return "image/webp"
	case strings.HasPrefix(ct, "image/gif"):
		return "image/gif"
	}
	return ""
}

// truncateErrBody 错误体截断（安全：错误体进事件与 UI，不该是几百 KB 的 HTML）。
func truncateErrBody(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 600 {
		return s[:600] + "…"
	}
	return s
}
