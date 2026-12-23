package tts

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/speech"
)

// AliyunDashScopeConfig 阿里云百炼（DashScope）TTS 适配器配置。
// APIKey 由宿主注入（keys.json 的 voice_speech 槽 / 受控 smoke 的 env），
// 不写回 settings、不进日志/事件/错误消息。
type AliyunDashScopeConfig struct {
	APIKey        string
	BaseURL       string // 默认 https://dashscope.aliyuncs.com（北京共享域名）
	WorkspaceID   string // 可选：X-DashScope-WorkSpace
	HTTPClient    *http.Client
	MaxAudioBytes int64 // 下载音频上限；<=0 用默认 32 MiB
}

// AliyunDashScopeProvider 非流式 qwen3-tts-flash 适配器：
// native HTTP 生成音频 URL → 下载 → 返回 WAV 字节与时长。
// 不把阿里云接口塞进 OpenAI /audio/speech 形状（05 §3.2.1）。
type AliyunDashScopeProvider struct {
	cfg    AliyunDashScopeConfig
	client *http.Client
}

const (
	aliyunDefaultBaseURL      = "https://dashscope.aliyuncs.com"
	aliyunTTSEndpoint         = "/api/v1/services/aigc/multimodal-generation/generation"
	aliyunTTSMaxTextRunes     = 600
	aliyunDefaultMaxAudioSize = 32 << 20 // 32 MiB
)

func NewAliyunDashScopeProvider(cfg AliyunDashScopeConfig) *AliyunDashScopeProvider {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = aliyunDefaultBaseURL
	}
	if cfg.MaxAudioBytes <= 0 {
		cfg.MaxAudioBytes = aliyunDefaultMaxAudioSize
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &AliyunDashScopeProvider{cfg: cfg, client: client}
}

func (p *AliyunDashScopeProvider) Name() string { return "aliyun_dashscope" }

func (p *AliyunDashScopeProvider) Capabilities() speech.TTSCapabilities {
	return speech.TTSCapabilities{
		Streaming:    false,
		Alignment:    false,
		MaxTextRunes: aliyunTTSMaxTextRunes,
		Formats:      []string{"wav"},
		SampleRates:  []int{24000},
	}
}

type aliyunTTSRequest struct {
	Model string         `json:"model"`
	Input aliyunTTSInput `json:"input"`
}

type aliyunTTSInput struct {
	Text         string `json:"text"`
	Voice        string `json:"voice"`
	LanguageType string `json:"language_type,omitempty"`
}

type aliyunTTSResponse struct {
	Output struct {
		FinishReason string `json:"finish_reason"`
		Audio        struct {
			URL       string `json:"url"`
			Data      string `json:"data"`
			ID        string `json:"id"`
			ExpiresAt int64  `json:"expires_at"`
		} `json:"audio"`
	} `json:"output"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
}

func (p *AliyunDashScopeProvider) Synthesize(ctx context.Context, req speech.TTSSynthesizeRequest) (*speech.TTSSynthesizeResult, error) {
	key := strings.TrimSpace(p.cfg.APIKey)
	if key == "" {
		return nil, speech.NewError(speech.ErrCodeAuth,
			"aliyun_dashscope tts: API key 未配置（请在设置中填写语音密钥，或通过 keys.json voice_speech 注入）", false, nil)
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 文本为空", false, nil)
	}
	if n := len([]rune(text)); n > aliyunTTSMaxTextRunes {
		return nil, speech.NewError(speech.ErrCodeInvalidInput,
			fmt.Sprintf("aliyun_dashscope tts: 单次请求最多 %d 字符，当前 %d（请缩短分段）", aliyunTTSMaxTextRunes, n), false, nil)
	}
	model := strings.TrimSpace(req.Voice.Model)
	if model == "" {
		model = "qwen3-tts-flash"
	}
	voice := strings.TrimSpace(req.Voice.VoiceID)
	if voice == "" {
		voice = "Cherry"
	}
	body := aliyunTTSRequest{
		Model: model,
		Input: aliyunTTSInput{
			Text:         text,
			Voice:        voice,
			LanguageType: aliyunLanguageType(req.Voice.Language),
		},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 请求编码失败", false, err)
	}
	endpoint := joinDashScopeURL(p.cfg.BaseURL, aliyunTTSEndpoint)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 请求构造失败", false, err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+key)
	httpReq.Header.Set("Content-Type", "application/json")
	if ws := strings.TrimSpace(p.cfg.WorkspaceID); ws != "" {
		httpReq.Header.Set("X-DashScope-WorkSpace", ws)
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return nil, dashScopeTransportError(ctx, "aliyun_dashscope tts", err, key)
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if readErr != nil {
		return nil, dashScopeTransportError(ctx, "aliyun_dashscope tts", readErr, key)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, dashScopeHTTPError("aliyun_dashscope tts", resp.StatusCode, respBody, key)
	}
	var parsed aliyunTTSResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return nil, speech.NewError(speech.ErrCodeUnavailable,
			fmt.Sprintf("aliyun_dashscope tts: 响应不是合法 JSON（HTTP %d）", resp.StatusCode), true, err)
	}
	audioURL := strings.TrimSpace(parsed.Output.Audio.URL)
	var data []byte
	format := "wav"
	contentType := ""
	switch {
	case audioURL != "":
		data, contentType, err = p.downloadAudio(ctx, audioURL)
		if err != nil {
			return nil, err
		}
	case strings.TrimSpace(parsed.Output.Audio.Data) != "":
		data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(parsed.Output.Audio.Data))
		if err != nil {
			return nil, speech.NewError(speech.ErrCodeUnavailable, "aliyun_dashscope tts: 音频 base64 解码失败", true, err)
		}
	default:
		msg := strings.TrimSpace(parsed.Message)
		if msg == "" {
			msg = "响应缺少 output.audio.url"
		}
		return nil, speech.NewError(speech.ErrCodeUnavailable,
			"aliyun_dashscope tts: "+redactSecret(truncateMessage(msg, 200), key), true, nil)
	}
	if len(data) == 0 {
		return nil, speech.NewError(speech.ErrCodeUnavailable, "aliyun_dashscope tts: 下载到的音频为空", true, nil)
	}
	if int64(len(data)) > p.cfg.MaxAudioBytes {
		return nil, speech.NewError(speech.ErrCodeTooLarge,
			fmt.Sprintf("aliyun_dashscope tts: 音频超过上限 %d 字节", p.cfg.MaxAudioBytes), false, nil)
	}
	format = detectAudioFormat(data, contentType)
	dur, _ := speech.ProbeDuration(data, speech.AudioFormat{Codec: format, SampleRate: 24000, Channels: 1})
	return &speech.TTSSynthesizeResult{Audio: data, Format: format, Duration: dur}, nil
}

func (p *AliyunDashScopeProvider) downloadAudio(ctx context.Context, audioURL string) ([]byte, string, error) {
	if err := validateDashScopeAudioURL(audioURL, p.cfg.BaseURL); err != nil {
		return nil, "", err
	}
	// 预签名 URL 可能是第三方 OSS 域名：**绝不**把 DashScope API key 带到下载请求上。
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, audioURL, nil)
	if err != nil {
		return nil, "", speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 音频 URL 非法", false, err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, "", dashScopeTransportError(ctx, "aliyun_dashscope tts download", err, p.cfg.APIKey)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
		return nil, "", dashScopeHTTPError("aliyun_dashscope tts download", resp.StatusCode, body, p.cfg.APIKey)
	}
	limit := p.cfg.MaxAudioBytes
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, "", dashScopeTransportError(ctx, "aliyun_dashscope tts download", err, p.cfg.APIKey)
	}
	if int64(len(data)) > limit {
		return nil, "", speech.NewError(speech.ErrCodeTooLarge,
			fmt.Sprintf("aliyun_dashscope tts: 音频超过上限 %d 字节", limit), false, nil)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// Stream 非流式适配器不支持流式；能力协商（Capabilities.Streaming=false）后
// orchestrator 会走 Synthesize。直接调用必须显式失败，不静默返回空流。
func (p *AliyunDashScopeProvider) Stream(ctx context.Context, req speech.TTSSynthesizeRequest) (speech.TTSStream, error) {
	return nil, speech.NewError(speech.ErrCodeUnsupported,
		"aliyun_dashscope tts: 当前适配器不支持流式合成（Capabilities.Streaming=false）", false, nil)
}

func aliyunLanguageType(language string) string {
	l := strings.ToLower(strings.TrimSpace(language))
	switch {
	case l == "":
		return ""
	case strings.HasPrefix(l, "zh"), l == "chinese", l == "cn":
		return "Chinese"
	case strings.HasPrefix(l, "en"), l == "english":
		return "English"
	default:
		return "Auto"
	}
}

func joinDashScopeURL(base, endpoint string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	e := strings.TrimSpace(endpoint)
	if b == "" {
		b = aliyunDefaultBaseURL
	}
	// base 可能被用户填成带版本前缀的形式（共享给 ASR 的 /compatible-mode/v1，
	// 或 native 的 /api/v1）。统一剥到域名根，再按各接口拼自己的版本前缀。
	for _, prefix := range []string{"/api/v1", "/compatible-mode/v1"} {
		b = strings.TrimSuffix(b, prefix)
	}
	if !strings.HasPrefix(e, "/") {
		e = "/" + e
	}
	return b + e
}

// validateDashScopeAudioURL：下载地址来自 provider 响应，不能盲目请求任意内网地址。
// 与配置的 base_url 同 host 时放行（含 http 本地测试）；跨 host 要求 https 且拒绝
// loopback/私网/链路本地地址。
func validateDashScopeAudioURL(raw, base string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 音频 URL 非法", false, err)
	}
	baseHost := ""
	if bu, berr := url.Parse(joinDashScopeURL(base, "")); berr == nil {
		baseHost = bu.Hostname()
	}
	host := strings.ToLower(u.Hostname())
	sameHost := baseHost != "" && strings.EqualFold(host, baseHost)
	aliyunHost := host == "aliyuncs.com" || strings.HasSuffix(host, ".aliyuncs.com")
	if !sameHost {
		// DashScope 真实响应会把音频放在 OSS 预签名地址（*.aliyuncs.com），历史上可能是 http；
		// 跨 host 的 http 只放行阿里云域名，其余必须 https。任何 host 都拒绝本机/内网。
		if u.Scheme != "https" && !aliyunHost {
			return speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 音频 URL 必须使用 https", false, nil)
		}
		if host == "localhost" || strings.HasSuffix(host, ".local") {
			return speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 音频 URL 指向本机地址", false, nil)
		}
		if ip := net.ParseIP(host); ip != nil {
			if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
				return speech.NewError(speech.ErrCodeInvalidInput, "aliyun_dashscope tts: 音频 URL 指向内网地址", false, nil)
			}
		}
	}
	return nil
}

func dashScopeTransportError(ctx context.Context, scope string, err error, key string) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return speech.NewError(speech.ErrCodeCancelled, scope+": 已取消", false, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return speech.NewError(speech.ErrCodeTimeout, scope+": 请求超时", true, err)
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Timeout() {
		return speech.NewError(speech.ErrCodeTimeout, scope+": 请求超时", true, err)
	}
	return speech.NewError(speech.ErrCodeUnavailable, scope+": 网络请求失败: "+truncateMessage(redactSecret(err.Error(), key), 200), true, err)
}

func dashScopeHTTPError(scope string, status int, body []byte, key string) *speech.Error {
	var parsed struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(body, &parsed)
	detail := strings.TrimSpace(parsed.Message)
	if parsed.Code != "" {
		detail = strings.TrimSpace(parsed.Code + ": " + detail)
	}
	if detail == "" {
		detail = strings.TrimSpace(string(body))
	}
	detail = truncateMessage(redactSecret(detail, key), 240)
	if detail == "" {
		detail = http.StatusText(status)
	}
	msg := fmt.Sprintf("%s: HTTP %d: %s", scope, status, detail)
	code := speech.ErrCodeUnavailable
	retryable := true
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		code, retryable = speech.ErrCodeAuth, false
	case status == http.StatusTooManyRequests:
		code, retryable = speech.ErrCodeRateLimit, true
	case status == http.StatusNotFound:
		code, retryable = speech.ErrCodeUnsupported, false
	case status >= 400 && status < 500:
		lower := strings.ToLower(detail)
		if strings.Contains(lower, "model") && (strings.Contains(lower, "not found") || strings.Contains(lower, "unsupported") || strings.Contains(lower, "not exist")) {
			code, retryable = speech.ErrCodeUnsupported, false
		} else {
			code, retryable = speech.ErrCodeInvalidInput, false
		}
	case status >= 500:
		code, retryable = speech.ErrCodeUnavailable, true
	}
	return speech.NewError(code, msg, retryable, nil)
}

func redactSecret(s, secret string) string {
	if secret != "" && strings.Contains(s, secret) {
		s = strings.ReplaceAll(s, secret, "[redacted]")
	}
	return s
}

func truncateMessage(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

func detectAudioFormat(data []byte, contentType string) string {
	if len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		return "wav"
	}
	ct := strings.ToLower(contentType)
	switch {
	case strings.Contains(ct, "mpeg") || strings.Contains(ct, "mp3"):
		return "mp3"
	case strings.Contains(ct, "ogg") || strings.Contains(ct, "opus"):
		return "opus"
	case strings.Contains(ct, "wav"):
		return "wav"
	case strings.Contains(ct, "webm"):
		return "webm"
	default:
		return "wav"
	}
}

var _ speech.TTSProvider = (*AliyunDashScopeProvider)(nil)
