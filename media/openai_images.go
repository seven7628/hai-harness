package media

// OpenAI Images 后端（2026-12-10）。
//
// 走的是 OpenAI 标准的图像生成端点：`POST {baseURL}/images/generations`。
// 这里**不**引入官方 SDK：一条 HTTP POST + 一个响应体，SDK 只会带来版本漂移
// （与 provider/ 各协议手写请求同一取舍）。
//
// 应答有两种形态：
//   - `b64_json`（gpt-image-*，以及请求里声明 response_format 的 dall-e）；
//   - `url`（dall-e 默认）—— 此时再 GET 一次把字节取回。取回时**不带 Authorization**
//     （URL 是上游签名的对象存储地址，把 API key 发给第三方主机是泄漏）。

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

// OpenAIImagesBackend POST /images/generations 后端。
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

// Generate 调用 /images/generations 并回传字节（不落盘 —— 落盘是调用方的事）。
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
	if strings.HasPrefix(model, "dall-e") {
		body.ResponseFormat = "b64_json"
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	endpoint := strings.TrimRight(strings.TrimSpace(b.BaseURL), "/") + "/images/generations"
	if onProgress != nil {
		onProgress(ImageGenProgress{Stage: "submitted", Message: "request submitted"})
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+b.APIKey)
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
