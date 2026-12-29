package asr

import (
	"bufio"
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
	BaseURL  string
	Model    string
	Language string // 可选：zh / zh-CN / Chinese / auto；空 = 模型自动识别
	// RealtimeModel 是 /v1/realtime 的 live-input 流式模型（如
	// x-asr-zh-en-480ms，或 mlx 的流式模型名）。空 = 不具备真流式能力
	// （Capabilities().Realtime=false），调用方留在伪流式/整段。
	// 整段 Transcribe 仍用 Model（Qwen3-ASR 中文更准，终稿走它）。
	RealtimeModel string
	// RealtimeBaseURL 是 /v1/realtime 服务地址（可不同于 BaseURL：本机默认流式后端是
	// sherpa-onnx 的 X-ASR sidecar，跑在 8001；整段转写仍在 mlx_audio.server 8000）。
	// 空 = 与 BaseURL 同址。
	RealtimeBaseURL string
	HTTPClient      *http.Client
	MaxAudioBytes   int
	MaxAudioMs      int64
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
		// 结果侧流式（stream=true → application/x-ndjson）。注意上传侧不是流式，
		// 见 buildRequest 的说明。
		Streaming: true,
		// 真流式（live-input WebSocket /v1/realtime）：只在配置了 realtime_model 时成立。
		Realtime:   strings.TrimSpace(p.cfg.RealtimeModel) != "",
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

// buildRequest 构造 /v1/audio/transcriptions 的 multipart 请求。
//
//	stream=false → response_format=verbose_json（一次拿到 text + 模型识别的 language）
//	stream=true  → 只给 stream=true，不带 response_format（服务端默认 application/x-ndjson，
//	               逐 token 吐 {text,start,end,is_final,language} 行）
//
// ⚠ 上传侧**不是**流式：mlx_audio.server 的 stt_transcriptions 先 `await file.read()` 把整个
// multipart body 读完、再 audio_read 解析出完整 WAV，之后才提交推理。所以「边说话边上传、
// 边识别」在这条 HTTP 端点做不到（慢速 chunked 上传实测：响应首行出现在 body 收完之后）。
// 流的只是**结果**：body 送达后，同一次请求的 token 逐条返回 —— 首个 token 比整段响应早。
// 服务端另有一条真流式的 WebSocket /v1/realtime（create_streaming_session 协议），
// Qwen3-ASR 目前没有实现它，这里用不上。
func (p *MLXAudioProvider) buildRequest(ctx context.Context, req voice.ASRRequest, stream bool) (*http.Request, int64, error) {
	model := strings.TrimSpace(p.cfg.Model)
	if model == "" {
		return nil, 0, asrErr("asr_invalid_input", false,
			errors.New("mlx_audio asr: model 未配置（需指向本机 Qwen3-ASR 模型目录，例如 …/models/Qwen3-ASR-0.6B-8bit）"))
	}
	f := req.Format.Normalize()
	durationMs := req.DurationMs
	if durationMs <= 0 && f.SampleRate > 0 && f.Channels > 0 {
		durationMs = int64(len(req.PCM)) * 1000 / int64(f.SampleRate*f.Channels*2)
	}
	if durationMs > p.cfg.MaxAudioMs {
		return nil, 0, asrErr("asr_invalid_input", false,
			fmt.Errorf("mlx_audio asr: 音频时长 %dms 超过上限 %dms（请缩短单次录音）", durationMs, p.cfg.MaxAudioMs))
	}
	wav, err := mlxASRAudio(req)
	if err != nil {
		return nil, 0, asrErr("asr_invalid_input", false, err)
	}
	if len(wav) > p.cfg.MaxAudioBytes {
		return nil, 0, asrErr("asr_invalid_input", false,
			fmt.Errorf("mlx_audio asr: 音频 %d 字节超过上限 %d 字节", len(wav), p.cfg.MaxAudioBytes))
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	field := func(k, v string) error {
		if werr := mw.WriteField(k, v); werr != nil {
			return fmt.Errorf("mlx_audio asr: 请求编码失败: %w", werr)
		}
		return nil
	}
	if err := field("model", model); err != nil {
		return nil, 0, err
	}
	if stream {
		if err := field("stream", "true"); err != nil {
			return nil, 0, err
		}
	} else if err := field("response_format", "verbose_json"); err != nil {
		// verbose_json 一次性拿到 text + 模型识别出的 language（json 只有 text）。
		return nil, 0, err
	}
	if lang := mlxASRLanguage(p.cfg.Language); lang != "" {
		if err := field("language", lang); err != nil {
			return nil, 0, err
		}
	}
	part, err := mw.CreateFormFile("file", "audio.wav")
	if err != nil {
		return nil, 0, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}
	if _, err := part.Write(wav); err != nil {
		return nil, 0, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}
	if err := mw.Close(); err != nil {
		return nil, 0, fmt.Errorf("mlx_audio asr: 请求编码失败: %w", err)
	}

	endpoint := strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/") + mlxAudioASREndpoint
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, 0, fmt.Errorf("mlx_audio asr: 请求构造失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", mw.FormDataContentType())
	return httpReq, durationMs, nil
}

// Prewarm 预热本机模型（mlx_audio.server 是 lazy load：首个请求要把 ASR 模型载入内存，
// 冷启 ~2–4s）。用一小段静音 PCM 走同一条 /v1/audio/transcriptions 路径，不产生副作用；
// 配了 realtime_model 时再开/关一条 /v1/realtime 会话，把流式模型也载入内存
// （否则第一句话的增量显示要等模型冷载）。
func (p *MLXAudioProvider) Prewarm(ctx context.Context) error {
	f := voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1}
	pcm := make([]byte, 16000*2/5) // 200ms 静音
	_, err := p.Transcribe(ctx, voice.ASRRequest{InputID: "prewarm", Format: f, PCM: pcm})
	if err != nil {
		return err
	}
	if strings.TrimSpace(p.cfg.RealtimeModel) != "" {
		if sess, rerr := p.OpenRealtime(ctx, voice.ASRRealtimeOptions{InputID: "prewarm", Format: f}); rerr == nil {
			sess.Cancel()
		}
	}
	return nil
}

func (p *MLXAudioProvider) Transcribe(ctx context.Context, req voice.ASRRequest) (voice.ASRResult, error) {
	if len(req.PCM) == 0 && strings.TrimSpace(p.cfg.Model) != "" {
		return voice.ASRResult{}, nil
	}
	httpReq, durationMs, err := p.buildRequest(ctx, req, false)
	if err != nil {
		return voice.ASRResult{}, err
	}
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

// StreamTranscribe 走结果侧流式转写：同一次请求里服务端逐 token 吐结果，这里累加成
// 累计文本逐条回调 onPartial（文本变化才回调），最后恰好一条 Final。
//
// 契约见 voice.ASRStreamProvider：onPartial 在返回前同步调用；错误分类与 Transcribe 一致
// （asr_invalid_input / asr_cancelled / asr_timeout / asr_unavailable）；已经回调过的文本
// 不因后段失败而回收。
func (p *MLXAudioProvider) StreamTranscribe(ctx context.Context, req voice.ASRRequest, onPartial func(voice.ASRPartial)) error {
	if onPartial == nil {
		onPartial = func(voice.ASRPartial) {}
	}
	if len(req.PCM) == 0 && strings.TrimSpace(p.cfg.Model) != "" {
		return nil
	}
	httpReq, _, err := p.buildRequest(ctx, req, true)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(httpReq)
	if err != nil {
		return mlxASRTransportError(ctx, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return mlxASRHTTPError(resp.StatusCode, body)
	}
	return mlxASRReadStream(ctx, resp.Body, mlxASRLanguage(p.cfg.Language), onPartial)
}

// mlxASRStreamLine 是 ndjson 的一行。三种形状都要认：
//   - 流式模型：{text（token 增量）, start, end, is_final, language}
//   - 不支持 stream 的模型：整段结果对象 {text, language, segments, ...}（没有 is_final）
//   - 流内推理失败：{error:{message, type}}（服务端 ndjson_errors=True）
type mlxASRStreamLine struct {
	Text     string          `json:"text"`
	IsFinal  *bool           `json:"is_final,omitempty"`
	Language json.RawMessage `json:"language,omitempty"`
	Detail   json.RawMessage `json:"detail,omitempty"`
	Error    json.RawMessage `json:"error,omitempty"`
}

// mlxASRStreamError 取流内错误行的可读文案（服务端给 {message,type}，也容忍裸字符串）。
func mlxASRStreamError(raw json.RawMessage) string {
	var obj struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil {
		if m := strings.TrimSpace(obj.Message); m != "" {
			return m
		}
		if t := strings.TrimSpace(obj.Type); t != "" {
			return t
		}
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	if msg := strings.TrimSpace(string(bytes.TrimSpace(raw))); msg != "" && msg != "null" {
		return msg
	}
	return "unknown stream error"
}

// mlxASRReadStream 按行解析 ndjson 并把 token 增量累加成累计文本回调出去。
//
// 容错（都有用例）：空行 / 非 JSON 行忽略；空 text 不回调；is_final 之后的文本按乱序/重复
// 忽略；重复的 is_final 只发一条 Final；没有 is_final 的流（整段对象或提前 EOF）在 EOF 处
// 补一条 Final；空文本不发 Final。
func mlxASRReadStream(ctx context.Context, body io.Reader, fallbackLang string, onPartial func(voice.ASRPartial)) error {
	reader := bufio.NewReader(body)
	var acc strings.Builder
	lang := fallbackLang
	lastEmitted := ""
	finished := false // 已见 is_final
	finalSent := false
	sendFinal := func() {
		if finalSent {
			return
		}
		finalSent = true
		if text := strings.TrimSpace(acc.String()); text != "" {
			onPartial(voice.ASRPartial{Text: text, Language: lang, Final: true})
		}
	}
	for {
		line, readErr := reader.ReadString('\n')
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			var ev mlxASRStreamLine
			if uerr := json.Unmarshal([]byte(trimmed), &ev); uerr == nil {
				if raw := bytes.TrimSpace(ev.Error); len(raw) > 0 && string(raw) != "null" {
					return asrErr("asr_unavailable", true,
						fmt.Errorf("mlx_audio asr: 流式推理失败: %s",
							aliyunTruncate(mlxASRStreamError(raw), 240)))
				}
				if len(ev.Detail) > 0 {
					return asrErr("asr_invalid_input", false,
						fmt.Errorf("mlx_audio asr: 服务端拒绝流式请求: %s",
							aliyunTruncate(mlxASRDetail([]byte(trimmed)), 240)))
				}
				if l := mlxASRParseLanguage(ev.Language); l != "" {
					lang = l
				}
				if !finished {
					if ev.Text != "" {
						acc.WriteString(ev.Text)
						if text := strings.TrimSpace(acc.String()); text != "" && text != lastEmitted {
							lastEmitted = text
							onPartial(voice.ASRPartial{Text: text, Language: lang})
						}
					}
					if ev.IsFinal != nil && *ev.IsFinal {
						finished = true
						sendFinal()
					}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return mlxASRTransportError(ctx, readErr)
		}
	}
	sendFinal()
	return nil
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

var (
	_ voice.ASRProvider       = (*MLXAudioProvider)(nil)
	_ voice.ASRStreamProvider = (*MLXAudioProvider)(nil)
)
