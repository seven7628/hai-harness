// Package asr provides ASR provider adapters. AliyunDashScopeProvider is the
// first real adapter (05 §3.2.1): qwen3-asr-flash via DashScope's
// OpenAI-compatible /compatible-mode/v1/chat/completions input_audio API.
package asr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

type AliyunDashScopeConfig struct {
	APIKey        string
	BaseURL       string // 默认 https://dashscope.aliyuncs.com
	WorkspaceID   string // 可选：X-DashScope-WorkSpace
	Model         string // 默认 qwen3-asr-flash
	Language      string // 可选（zh/en/auto）；空 = 让模型自动识别
	HTTPClient    *http.Client
	MaxAudioBytes int   // 默认 10 MiB（服务端上限）
	MaxAudioMs    int64 // 默认 5 分钟
}

type AliyunDashScopeProvider struct {
	cfg    AliyunDashScopeConfig
	client *http.Client
}

const (
	aliyunASRDefaultBaseURL  = "https://dashscope.aliyuncs.com"
	aliyunASRDefaultModel    = "qwen3-asr-flash"
	aliyunASREndpoint        = "/compatible-mode/v1/chat/completions"
	aliyunASRDefaultMaxBytes = 10 << 20
	aliyunASRDefaultMaxMs    = 5 * 60 * 1000
)

func NewAliyunDashScopeProvider(cfg AliyunDashScopeConfig) *AliyunDashScopeProvider {
	if strings.TrimSpace(cfg.BaseURL) == "" {
		cfg.BaseURL = aliyunASRDefaultBaseURL
	}
	if strings.TrimSpace(cfg.Model) == "" {
		cfg.Model = aliyunASRDefaultModel
	}
	if cfg.MaxAudioBytes <= 0 {
		cfg.MaxAudioBytes = aliyunASRDefaultMaxBytes
	}
	if cfg.MaxAudioMs <= 0 {
		cfg.MaxAudioMs = aliyunASRDefaultMaxMs
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	return &AliyunDashScopeProvider{cfg: cfg, client: client}
}

func (p *AliyunDashScopeProvider) Name() string { return "aliyun_dashscope" }

func (p *AliyunDashScopeProvider) Capabilities() voice.ASRCapabilities {
	return voice.ASRCapabilities{
		Streaming:  false,
		MaxAudioMs: p.cfg.MaxAudioMs,
		Formats:    []string{"pcm16", "wav", "webm", "ogg"},
	}
}

type aliyunASRRequest struct {
	Model      string             `json:"model"`
	Messages   []aliyunASRMessage `json:"messages"`
	Stream     bool               `json:"stream"`
	ASROptions *aliyunASROptions  `json:"asr_options,omitempty"`
}

type aliyunASRMessage struct {
	Role    string             `json:"role"`
	Content []aliyunASRContent `json:"content"`
}

type aliyunASRContent struct {
	Type       string               `json:"type"`
	InputAudio *aliyunASRInputAudio `json:"input_audio,omitempty"`
}

type aliyunASRInputAudio struct {
	Data string `json:"data"`
}

type aliyunASROptions struct {
	Language  string `json:"language,omitempty"`
	EnableITN bool   `json:"enable_itn,omitempty"`
}

type aliyunASRResponse struct {
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	RequestID string `json:"request_id"`
	Error     *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *AliyunDashScopeProvider) Transcribe(ctx context.Context, req voice.ASRRequest) (voice.ASRResult, error) {
	key := strings.TrimSpace(p.cfg.APIKey)
	if key == "" {
		return voice.ASRResult{}, asrErr("asr_auth", false, errors.New("aliyun_dashscope asr: API key 未配置（请在设置中填写语音密钥，或通过 keys.json voice_speech 注入）"))
	}
	if len(req.PCM) == 0 {
		return voice.ASRResult{}, nil
	}
	durationMs := req.DurationMs
	if durationMs <= 0 {
		f := req.Format.Normalize()
		if f.SampleRate > 0 && f.Channels > 0 {
			durationMs = int64(len(req.PCM)) * 1000 / int64(f.SampleRate*f.Channels*2)
		}
	}
	if durationMs > p.cfg.MaxAudioMs {
		return voice.ASRResult{}, asrErr("asr_invalid_input", false, fmt.Errorf("aliyun_dashscope asr: 音频时长 %dms 超过上限 %dms（请缩短单次录音）", durationMs, p.cfg.MaxAudioMs))
	}
	audio, mime, err := aliyunASRAudio(req)
	if err != nil {
		return voice.ASRResult{}, err
	}
	if len(audio) > p.cfg.MaxAudioBytes {
		return voice.ASRResult{}, asrErr("asr_invalid_input", false, fmt.Errorf("aliyun_dashscope asr: 音频 %d 字节超过上限 %d 字节", len(audio), p.cfg.MaxAudioBytes))
	}
	dataURI := "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(audio)
	body := aliyunASRRequest{
		Model:  p.cfg.Model,
		Stream: false,
		Messages: []aliyunASRMessage{{
			Role: "user",
			Content: []aliyunASRContent{{
				Type:       "input_audio",
				InputAudio: &aliyunASRInputAudio{Data: dataURI},
			}},
		}},
	}
	if lang := aliyunASRLanguage(p.cfg.Language); lang != "" {
		body.ASROptions = &aliyunASROptions{Language: lang, EnableITN: true}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return voice.ASRResult{}, fmt.Errorf("aliyun_dashscope asr: 请求编码失败: %w", err)
	}
	endpoint := joinAliyunURL(p.cfg.BaseURL, aliyunASREndpoint)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return voice.ASRResult{}, fmt.Errorf("aliyun_dashscope asr: 请求构造失败: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+key)
	httpReq.Header.Set("Content-Type", "application/json")
	if ws := strings.TrimSpace(p.cfg.WorkspaceID); ws != "" {
		httpReq.Header.Set("X-DashScope-WorkSpace", ws)
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return voice.ASRResult{}, aliyunASRTransportError(ctx, err, key)
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if readErr != nil {
		return voice.ASRResult{}, aliyunASRTransportError(ctx, readErr, key)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return voice.ASRResult{}, aliyunASRHTTPError(resp.StatusCode, respBody, key)
	}
	var parsed aliyunASRResponse
	if err := json.Unmarshal(respBody, &parsed); err != nil {
		return voice.ASRResult{}, fmt.Errorf("aliyun_dashscope asr: 响应不是合法 JSON（HTTP %d）: %w", resp.StatusCode, err)
	}
	if parsed.Error != nil && (parsed.Error.Message != "" || parsed.Error.Code != "") {
		msg := strings.TrimSpace(parsed.Error.Code + ": " + parsed.Error.Message)
		return voice.ASRResult{}, fmt.Errorf("aliyun_dashscope asr: %s", aliyunTruncate(aliyunRedact(msg, key), 240))
	}
	if len(parsed.Choices) == 0 {
		msg := strings.TrimSpace(parsed.Message)
		if msg == "" {
			msg = "响应缺少 choices"
		}
		return voice.ASRResult{}, fmt.Errorf("aliyun_dashscope asr: %s", aliyunTruncate(aliyunRedact(msg, key), 240))
	}
	text := strings.TrimSpace(aliyunASRContentText(parsed.Choices[0].Message.Content))
	return voice.ASRResult{
		Text:     text,
		Language: aliyunASRLanguage(p.cfg.Language),
		StartMs:  0,
		EndMs:    durationMs,
	}, nil
}

func aliyunASRAudio(req voice.ASRRequest) ([]byte, string, error) {
	f := req.Format.Normalize()
	codec := strings.ToLower(strings.TrimSpace(f.Codec))
	switch codec {
	case "pcm16", "pcm", "pcm_s16le", "audio/pcm":
		return wrapPCM16WAV(req.PCM, f.SampleRate, f.Channels), "audio/wav", nil
	case "wav", "audio/wav":
		if len(req.PCM) >= 12 && string(req.PCM[0:4]) == "RIFF" && string(req.PCM[8:12]) == "WAVE" {
			return req.PCM, "audio/wav", nil
		}
		return wrapPCM16WAV(req.PCM, f.SampleRate, f.Channels), "audio/wav", nil
	case "webm", "audio/webm":
		return req.PCM, "audio/webm", nil
	case "ogg", "opus", "ogg_opus", "audio/ogg":
		return req.PCM, "audio/ogg", nil
	default:
		return nil, "", fmt.Errorf("aliyun_dashscope asr: 不支持的音频格式 %q（支持 pcm16/wav/webm/ogg）", f.Codec)
	}
}

func wrapPCM16WAV(pcm []byte, sampleRate, channels int) []byte {
	if sampleRate <= 0 {
		sampleRate = 16000
	}
	if channels <= 0 {
		channels = 1
	}
	buf := make([]byte, 44+len(pcm))
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+len(pcm)))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(buf[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(buf[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(len(pcm)))
	copy(buf[44:], pcm)
	return buf
}

func aliyunASRContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Text != "" {
				if b.Len() > 0 {
					b.WriteString("\n")
				}
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

func aliyunASRLanguage(language string) string {
	l := strings.ToLower(strings.TrimSpace(language))
	switch {
	case l == "", l == "auto":
		return ""
	case strings.HasPrefix(l, "zh"), l == "chinese", l == "cn":
		return "zh"
	case strings.HasPrefix(l, "en"), l == "english":
		return "en"
	default:
		return l
	}
}

func joinAliyunURL(base, endpoint string) string {
	b := strings.TrimRight(strings.TrimSpace(base), "/")
	e := strings.TrimSpace(endpoint)
	if b == "" {
		b = aliyunASRDefaultBaseURL
	}
	for _, prefix := range []string{"/api/v1", "/compatible-mode/v1"} {
		b = strings.TrimSuffix(b, prefix)
	}
	if !strings.HasPrefix(e, "/") {
		e = "/" + e
	}
	return b + e
}

func aliyunASRTransportError(ctx context.Context, err error, key string) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return asrErr("asr_cancelled", false, fmt.Errorf("aliyun_dashscope asr: 已取消: %w", err))
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return asrErr("asr_timeout", true, fmt.Errorf("aliyun_dashscope asr: 请求超时: %w", err))
	}
	var uerr *url.Error
	if errors.As(err, &uerr) && uerr.Timeout() {
		return asrErr("asr_timeout", true, fmt.Errorf("aliyun_dashscope asr: 请求超时: %w", err))
	}
	return asrErr("asr_unavailable", true, fmt.Errorf("aliyun_dashscope asr: 网络请求失败: %s", aliyunTruncate(aliyunRedact(err.Error(), key), 200)))
}

func aliyunASRHTTPError(status int, body []byte, key string) error {
	var parsed struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &parsed)
	detail := strings.TrimSpace(parsed.Message)
	if parsed.Code != "" {
		detail = strings.TrimSpace(parsed.Code + ": " + detail)
	}
	if detail == "" {
		detail = strings.TrimSpace(string(body))
	}
	detail = aliyunTruncate(aliyunRedact(detail, key), 240)
	if detail == "" {
		detail = http.StatusText(status)
	}
	hint := ""
	code := "asr_unavailable"
	retryable := true
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		hint = "（请检查 API key）"
		code, retryable = "asr_auth", false
	case status == http.StatusTooManyRequests:
		hint = "（触发限流，请稍后重试）"
		code, retryable = "asr_rate_limit", true
	case status >= 400 && status < 500:
		code, retryable = "asr_invalid_input", false
	case status >= 500:
		code, retryable = "asr_unavailable", true
	}
	return asrErr(code, retryable, fmt.Errorf("aliyun_dashscope asr: HTTP %d%s: %s", status, hint, detail))
}

func asrErr(code string, retryable bool, err error) error {
	if err == nil {
		return nil
	}
	return &voice.ASRError{Code: code, Message: err.Error(), Retryable: retryable, Cause: err}
}

func aliyunRedact(s, secret string) string {
	if secret != "" && strings.Contains(s, secret) {
		return strings.ReplaceAll(s, secret, "[redacted]")
	}
	return s
}

func aliyunTruncate(s string, max int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

var _ voice.ASRProvider = (*AliyunDashScopeProvider)(nil)
