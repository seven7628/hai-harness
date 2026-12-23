package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/speech"
)

// MLXAudioConfig 本机 mlx-audio 服务（Apple Silicon / MLX，Qwen3-TTS-12Hz-0.6B-CustomVoice）适配器配置。
// BaseURL 指向 mlx_audio.server（默认 http://127.0.0.1:8000）。
type MLXAudioConfig struct {
	BaseURL       string
	Model         string // 兜底模型（req.Voice.Model 为空时使用；须为服务端可解析的本地模型目录）
	DefaultVoice  string // 默认音色；空 = Vivian
	HTTPClient    *http.Client
	MaxAudioBytes int64
}

// MLXAudioProvider 走本机 mlx-audio 的 OpenAI 风格语音合成端点：
// POST /v1/audio/speech {model, input, voice, lang_code, instruct, response_format, stream:false}。
// 不支持流式（Capabilities.Streaming=false，Stream 显式失败）；错误分类与 AliyunDashScopeProvider 对齐。
type MLXAudioProvider struct {
	cfg    MLXAudioConfig
	client *http.Client
}

const (
	mlxAudioTTSDefaultBaseURL  = "http://127.0.0.1:8000"
	mlxAudioTTSEndpoint        = "/v1/audio/speech"
	mlxAudioTTSDefaultVoice    = "Vivian"
	mlxAudioTTSMaxTextRunes    = 600
	mlxAudioTTSDefaultMaxBytes = 32 << 20 // 32 MiB
	mlxAudioTTSSampleRate      = 24000
)

func NewMLXAudioProvider(cfg MLXAudioConfig) *MLXAudioProvider {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = mlxAudioTTSDefaultBaseURL
	}
	if strings.TrimSpace(cfg.DefaultVoice) == "" {
		cfg.DefaultVoice = mlxAudioTTSDefaultVoice
	}
	if cfg.MaxAudioBytes <= 0 {
		cfg.MaxAudioBytes = mlxAudioTTSDefaultMaxBytes
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 120 * time.Second}
	}
	return &MLXAudioProvider{cfg: cfg, client: client}
}

func (p *MLXAudioProvider) Name() string { return "mlx_audio" }

func (p *MLXAudioProvider) Capabilities() speech.TTSCapabilities {
	return speech.TTSCapabilities{
		Streaming:    false,
		Alignment:    false,
		MaxTextRunes: mlxAudioTTSMaxTextRunes,
		Formats:      []string{"wav"},
		SampleRates:  []int{mlxAudioTTSSampleRate},
		Instructions: true,
	}
}

type mlxAudioTTSRequest struct {
	Model          string `json:"model"`
	Input          string `json:"input"`
	Voice          string `json:"voice,omitempty"`
	LangCode       string `json:"lang_code,omitempty"`
	Instruct       string `json:"instruct,omitempty"`
	ResponseFormat string `json:"response_format,omitempty"`
	Stream         bool   `json:"stream"`
}

// mlxAudioTTSResponse 仅用于解析错误响应（FastAPI detail / 通用 message）。
type mlxAudioTTSResponse struct {
	Detail  json.RawMessage `json:"detail"`
	Message string          `json:"message"`
	Code    string          `json:"code"`
}

func (p *MLXAudioProvider) Synthesize(ctx context.Context, req speech.TTSSynthesizeRequest) (*speech.TTSSynthesizeResult, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, speech.NewError(speech.ErrCodeInvalidInput, "mlx_audio tts: 文本为空", false, nil)
	}
	if n := len([]rune(text)); n > mlxAudioTTSMaxTextRunes {
		return nil, speech.NewError(speech.ErrCodeInvalidInput,
			fmt.Sprintf("mlx_audio tts: 单次请求最多 %d 字符，当前 %d（请缩短分段）", mlxAudioTTSMaxTextRunes, n), false, nil)
	}
	model := strings.TrimSpace(req.Voice.Model)
	if model == "" {
		model = strings.TrimSpace(p.cfg.Model)
	}
	if model == "" {
		return nil, speech.NewError(speech.ErrCodeInvalidInput,
			"mlx_audio tts: model 未配置（需指向本机 Qwen3-TTS 模型目录，例如 …/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit）", false, nil)
	}
	voice := strings.TrimSpace(req.Voice.VoiceID)
	if voice == "" {
		voice = p.cfg.DefaultVoice
	}
	format := mlxAudioTTSFormat(req.Format)
	body := mlxAudioTTSRequest{
		Model:          model,
		Input:          text,
		Voice:          voice,
		LangCode:       mlxAudioTTSLanguage(req.Voice.Language),
		Instruct:       strings.TrimSpace(req.Voice.Instructions),
		ResponseFormat: format,
		Stream:         false,
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, speech.NewError(speech.ErrCodeInvalidInput, "mlx_audio tts: 请求编码失败", false, err)
	}
	endpoint := strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/") + mlxAudioTTSEndpoint
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, speech.NewError(speech.ErrCodeInvalidInput, "mlx_audio tts: 请求构造失败", false, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, mlxAudioTTSTransportError(ctx, err)
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, p.cfg.MaxAudioBytes+1))
	if readErr != nil {
		return nil, mlxAudioTTSTransportError(ctx, readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, mlxAudioTTSHTTPError(resp.StatusCode, respBody)
	}
	if int64(len(respBody)) > p.cfg.MaxAudioBytes {
		return nil, speech.NewError(speech.ErrCodeTooLarge,
			fmt.Sprintf("mlx_audio tts: 音频超过上限 %d 字节", p.cfg.MaxAudioBytes), false, nil)
	}
	if len(respBody) == 0 {
		return nil, speech.NewError(speech.ErrCodeUnavailable, "mlx_audio tts: 返回的音频为空", true, nil)
	}
	detected := detectAudioFormat(respBody, resp.Header.Get("Content-Type"))
	if detected == "" {
		detected = format
	}
	dur, _ := speech.ProbeDuration(respBody, speech.AudioFormat{Codec: detected, SampleRate: mlxAudioTTSSampleRate, Channels: 1})
	return &speech.TTSSynthesizeResult{Audio: respBody, Format: detected, Duration: dur}, nil
}

// Stream 非流式适配器不支持流式；能力协商（Capabilities.Streaming=false）后
// orchestrator 会走 Synthesize。直接调用必须显式失败，不静默返回空流。
func (p *MLXAudioProvider) Stream(ctx context.Context, req speech.TTSSynthesizeRequest) (speech.TTSStream, error) {
	return nil, speech.NewError(speech.ErrCodeUnsupported,
		"mlx_audio tts: 当前适配器不支持流式合成（Capabilities.Streaming=false）", false, nil)
}

// mlxAudioTTSFormat 规整请求格式；空/未知回落 wav（服务端支持 wav/flac/mp3/ogg/opus/vorbis/webm）。
func mlxAudioTTSFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "mp3", "audio/mpeg":
		return "mp3"
	case "flac":
		return "flac"
	case "ogg", "oga":
		return "ogg"
	case "opus":
		return "opus"
	case "webm":
		return "webm"
	case "wav", "audio/wav", "":
		return "wav"
	default:
		return "wav"
	}
}

// mlxAudioTTSLanguage 把配置语言映射成 Qwen3-TTS 的 lang_code（服务端键为小写语言名）；
// 空/auto 返回空（请求里省略，模型自动）。
func mlxAudioTTSLanguage(language string) string {
	l := strings.ToLower(strings.TrimSpace(language))
	switch {
	case l == "", l == "auto":
		return ""
	case strings.HasPrefix(l, "zh"), l == "chinese", l == "cn", l == "yue", l == "cantonese":
		return "chinese"
	case strings.HasPrefix(l, "en"), l == "english":
		return "english"
	case strings.HasPrefix(l, "ja"), l == "japanese":
		return "japanese"
	case strings.HasPrefix(l, "ko"), l == "korean":
		return "korean"
	case strings.HasPrefix(l, "de"), l == "german":
		return "german"
	case strings.HasPrefix(l, "fr"), l == "french":
		return "french"
	case strings.HasPrefix(l, "ru"), l == "russian":
		return "russian"
	case strings.HasPrefix(l, "pt"), l == "portuguese":
		return "portuguese"
	case strings.HasPrefix(l, "es"), l == "spanish":
		return "spanish"
	case strings.HasPrefix(l, "it"), l == "italian":
		return "italian"
	case l == "beijing_dialect":
		return "beijing_dialect"
	case l == "sichuan_dialect":
		return "sichuan_dialect"
	default:
		return strings.ReplaceAll(l, "-", "_")
	}
}

func mlxAudioTTSTransportError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return speech.NewError(speech.ErrCodeCancelled, "mlx_audio tts: 已取消", false, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return speech.NewError(speech.ErrCodeTimeout, "mlx_audio tts: 请求超时", true, err)
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Timeout() {
		return speech.NewError(speech.ErrCodeTimeout, "mlx_audio tts: 请求超时", true, err)
	}
	return speech.NewError(speech.ErrCodeUnavailable,
		"mlx_audio tts: 本机语音服务不可达（先启动 mlx_audio.server，默认 http://127.0.0.1:8000）: "+
			truncateMessage(err.Error(), 200), true, err)
}

func mlxAudioTTSHTTPError(status int, body []byte) *speech.Error {
	detail := mlxAudioTTSDetail(body)
	if detail == "" {
		detail = http.StatusText(status)
	}
	detail = truncateMessage(detail, 240)
	msg := fmt.Sprintf("mlx_audio tts: HTTP %d: %s", status, detail)
	code := speech.ErrCodeUnavailable
	retryable := true
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		code, retryable = speech.ErrCodeAuth, false
	case status == http.StatusTooManyRequests:
		code, retryable = speech.ErrCodeRateLimit, true
	case status == http.StatusNotFound:
		msg = fmt.Sprintf("mlx_audio tts: HTTP %d: %s（检查 model 路径与本地模型是否已下载）", status, detail)
		code, retryable = speech.ErrCodeUnsupported, false
	case status >= 400 && status < 500:
		code, retryable = speech.ErrCodeInvalidInput, false
	case status >= 500:
		code, retryable = speech.ErrCodeUnavailable, true
	}
	return speech.NewError(code, msg, retryable, nil)
}

func mlxAudioTTSDetail(body []byte) string {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return ""
	}
	var parsed mlxAudioTTSResponse
	if err := json.Unmarshal(trimmed, &parsed); err == nil {
		if len(parsed.Detail) > 0 {
			var s string
			if err := json.Unmarshal(parsed.Detail, &s); err == nil && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
			return strings.TrimSpace(string(parsed.Detail))
		}
		if m := strings.TrimSpace(parsed.Message); m != "" {
			if c := strings.TrimSpace(parsed.Code); c != "" {
				return c + ": " + m
			}
			return m
		}
	}
	return string(trimmed)
}

var _ speech.TTSProvider = (*MLXAudioProvider)(nil)
