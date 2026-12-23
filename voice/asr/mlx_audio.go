package asr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

// MLXAudioConfig 本机 mlx-audio 服务（Apple Silicon / MLX，Qwen3-ASR 0.6B）适配器配置。
// BaseURL 指向 mlx_audio.server（默认 http://127.0.0.1:8000）；Model 为服务端模型目录
// 或 mlx-audio 模型名（必填，缺省报 asr_invalid_input 而不是悄悄换模型）。
type MLXAudioConfig struct {
	BaseURL       string
	Model         string
	Language      string // 可选：zh / zh-CN / Chinese / auto；空 = 模型自动识别
	HTTPClient    *http.Client
	MaxAudioBytes int
	MaxAudioMs    int64
}

// MLXAudioProvider 走本机 mlx-audio 的 OpenAI 风格转写端点：
// POST /v1/audio/transcriptions（multipart：model + file=audio/wav + response_format=verbose_json）。
// 模型常驻本机、无网络与密钥；错误分类与 AliyunDashScopeProvider 对齐（voice.ASRError）。
type MLXAudioProvider struct {
	cfg    MLXAudioConfig
	client *http.Client
}

const (
	mlxAudioASRDefaultBaseURL  = "http://127.0.0.1:8000"
	mlxAudioASREndpoint        = "/v1/audio/transcriptions"
	mlxAudioASRDefaultMaxBytes = 64 << 20 // 服务端 /transcriptions 上传上限 64 MiB
	mlxAudioASRDefaultMaxMs    = 5 * 60 * 1000
)

func NewMLXAudioProvider(cfg MLXAudioConfig) *MLXAudioProvider {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = mlxAudioASRDefaultBaseURL
	}
	if cfg.MaxAudioBytes <= 0 {
		cfg.MaxAudioBytes = mlxAudioASRDefaultMaxBytes
	}
	if cfg.MaxAudioMs <= 0 {
		cfg.MaxAudioMs = mlxAudioASRDefaultMaxMs
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	return &MLXAudioProvider{cfg: cfg, client: client}
}

func (p *MLXAudioProvider) Name() string { return "mlx_audio" }

func (p *MLXAudioProvider) Capabilities() voice.ASRCapabilities {
	return voice.ASRCapabilities{
		Streaming:  false,
		MaxAudioMs: p.cfg.MaxAudioMs,
		Formats:    []string{"pcm16", "wav"},
	}
}

// mlxASRResponse 兼容 verbose_json 与 json 两种响应：language 可能是字符串或数组。
type mlxASRResponse struct {
	Text     string          `json:"text"`
	Language json.RawMessage `json:"language,omitempty"`
	Detail   json.RawMessage `json:"detail,omitempty"`
}

func (p *MLXAudioProvider) Transcribe(ctx context.Context, req voice.ASRRequest) (voice.ASRResult, error) {
	model := strings.TrimSpace(p.cfg.Model)
	if model == "" {
		return voice.ASRResult{}, asrErr("asr_invalid_input", false,
			errors.New("mlx_audio asr: model 未配置（需指向本机 Qwen3-ASR 模型目录，例如 …/models/Qwen3-ASR-0.6B-8bit）"))
	}
	if len(req.PCM) == 0 {
		return voice.ASRResult{}, nil
	}
	f := req.Format.Normalize()
	durationMs := req.DurationMs
	if durationMs <= 0 && f.SampleRate > 0 && f.Channels > 0 {
		durationMs = int64(len(req.PCM)) * 1000 / int64(f.SampleRate*f.Channels*2)
	}
	if durationMs > p.cfg.MaxAudioMs {
		return voice.ASRResult{}, asrErr("asr_invalid_input", false,
			fmt.Errorf("mlx_audio asr: 音频时长 %dms 超过上限 %dms（请缩短单次录音）", durationMs, p.cfg.MaxAudioMs))
	}
	wav, err := mlxASRAudio(req)
	if err != nil {
		return voice.ASRResult{}, asrErr("asr_invalid_input", false, err)
	}
	if len(wav) > p.cfg.MaxAudioBytes {
		return voice.ASRResult{}, asrErr("asr_invalid_input", false,
			fmt.Errorf("mlx_audio asr: 音频 %d 字节超过上限 %d 字节", len(wav), p.cfg.MaxAudioBytes))
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("model", model); err != nil {
		return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}
	// verbose_json 一次性拿到 text + 模型识别出的 language（json 只有 text）。
	if err := mw.WriteField("response_format", "verbose_json"); err != nil {
		return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}
	if lang := mlxASRLanguage(p.cfg.Language); lang != "" {
		if err := mw.WriteField("language", lang); err != nil {
			return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
		}
	}
	part, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}
	if _, err := part.Write(wav); err != nil {
		return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}
	if err := mw.Close(); err != nil {
		return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}

	endpoint := strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/") + mlxAudioASREndpoint
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 请求构造失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return voice.ASRResult{}, mlxASRTransportError(ctx, err)
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if readErr != nil {
		return voice.ASRResult{}, mlxASRTransportError(ctx, readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return voice.ASRResult{}, mlxASRHTTPError(resp.StatusCode, respBody)
	}
	var parsed mlxASRResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return voice.ASRResult{}, fmt.Errorf("mlx_audio asr: 响应不是合法 JSON（HTTP %d）: %w", resp.StatusCode, err)
	}
	lang := mlxASRParseLanguage(parsed.Language)
	if lang == "" {
		lang = mlxASRLanguage(p.cfg.Language)
	}
	return voice.ASRResult{
		Text:     strings.TrimSpace(parsed.Text),
		Language: lang,
		StartMs:  0,
		EndMs:    durationMs,
	}, nil
}

// mlxASRAudio 把请求音频封装成服务端接受的 WAV（仅 pcm16/wav；服务端会做重采样）。
func mlxASRAudio(req voice.ASRRequest) ([]byte, error) {
	f := req.Format.Normalize()
	switch strings.ToLower(strings.TrimSpace(f.Codec)) {
	case "pcm16", "pcm", "pcm_s16le", "audio/pcm":
		return wrapPCM16WAV(req.PCM, f.SampleRate, f.Channels), nil
	case "wav", "audio/wav":
		if len(req.PCM) >= 12 && string(req.PCM[0:4]) == "RIFF" && string(req.PCM[8:12]) == "WAVE" {
			return req.PCM, nil
		}
		return wrapPCM16WAV(req.PCM, f.SampleRate, f.Channels), nil
	default:
		return nil, fmt.Errorf("mlx_audio asr: 不支持的音频格式 %q（支持 pcm16/wav）", f.Codec)
	}
}

// mlxASRLanguage 把配置语言规整成服务端接受的值；空/auto 返回空（交给模型自动识别）。
func mlxASRLanguage(language string) string {
	l := strings.TrimSpace(language)
	if l == "" || strings.EqualFold(l, "auto") {
		return ""
	}
	return l
}

// mlxASRParseLanguage 解析 verbose_json 的 language 字段（数组 ["Chinese"] 或字符串）。
func mlxASRParseLanguage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var arr []string
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
		return strings.TrimSpace(arr[0])
	}
	return ""
}

func mlxASRTransportError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return asrErr("asr_cancelled", false, fmt.Errorf("mlx_audio asr: 已取消: %w", err))
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return asrErr("asr_timeout", true, fmt.Errorf("mlx_audio asr: 请求超时: %w", err))
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Timeout() {
		return asrErr("asr_timeout", true, fmt.Errorf("mlx_audio asr: 请求超时: %w", err))
	}
	return asrErr("asr_unavailable", true,
		fmt.Errorf("mlx_audio asr: 本机语音服务不可达（先启动 mlx_audio.server，默认 http://127.0.0.1:8000）: %s",
			aliyunTruncate(err.Error(), 200)))
}

func mlxASRHTTPError(status int, body []byte) error {
	detail := mlxASRDetail(body)
	if detail == "" {
		detail = http.StatusText(status)
	}
	hint := ""
	code := "asr_unavailable"
	retryable := true
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		code, retryable = "asr_auth", false
	case status == http.StatusTooManyRequests:
		hint, code, retryable = "（服务繁忙，请稍后重试）", "asr_rate_limit", true
	case status == http.StatusNotFound:
		hint, code, retryable = "（检查 model 路径与本地模型是否已下载）", "asr_invalid_input", false
	case status >= 400 && status < 500:
		code, retryable = "asr_invalid_input", false
	case status >= 500:
		code, retryable = "asr_unavailable", true
	}
	return asrErr(code, retryable,
		fmt.Errorf("mlx_audio asr: HTTP %d%s: %s", status, hint, aliyunTruncate(detail, 240)))
}

// mlxASRDetail 提取 FastAPI 风格错误详情（{"detail":"…"} / {"detail":{…}} / {"message":"…"}）。
func mlxASRDetail(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var parsed struct {
		Detail  json.RawMessage `json:"detail"`
		Message string          `json:"message"`
		Code    string          `json:"code"`
	}
	if err := json.Unmarshal(trimmed, &parsed); err == nil {
		if len(parsed.Detail) > 0 {
			var s string
			if err := json.Unmarshal(parsed.Detail, &s); err == nil && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
			return strings.TrimSpace(string(parsed.Detail))
		}
		if msg := strings.TrimSpace(parsed.Message); msg != "" {
			if code := strings.TrimSpace(parsed.Code); code != "" {
				return code + ": " + msg
			}
			return msg
		}
	}
	return string(trimmed)
}

var _ voice.ASRProvider = (*MLXAudioProvider)(nil)
