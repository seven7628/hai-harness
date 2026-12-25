package tts

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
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
	// mlxAudioTTSStreamIntervalSecs 流式每片音频时长（秒）。服务端默认 2.0s 太粗
	// （一段 3.7s 语音只两片，首片 ~1.2s）；0.32s 实测首片 400~550ms。
	mlxAudioTTSStreamIntervalSecs = 0.32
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
		Streaming:    true,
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
	// StreamingInterval 每个流片覆盖的音频秒数（mlx-audio 服务端默认 2.0s：一段 3.7s 的
	// 语音只切两片，首片要等到 ~1.2s 才出）。实测 0.32s → 首片 400~550ms、每段 7~11 片。
	StreamingInterval float64 `json:"streaming_interval,omitempty"`
}

// mlxAudioTTSResponse 仅用于解析错误响应（FastAPI detail / 通用 message）。
type mlxAudioTTSResponse struct {
	Detail  json.RawMessage `json:"detail"`
	Message string          `json:"message"`
	Code    string          `json:"code"`
}

func (p *MLXAudioProvider) Synthesize(ctx context.Context, req speech.TTSSynthesizeRequest) (*speech.TTSSynthesizeResult, error) {
	raw, format, perr := p.prepareBody(req, false)
	if perr != nil {
		return nil, perr
	}
	endpoint := p.endpoint()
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

// Prewarm 预热本机 TTS 模型（mlx_audio.server lazy load：首个请求要载入模型 + 编译，
// 冷启 ~2–4s）。走 stream=true 只取首片就关闭：模型已载入、首片路径已热，
// 对服务端串行推理 worker 的占用也只是一次极短合成。
func (p *MLXAudioProvider) Prewarm(ctx context.Context) error {
	req := speech.TTSSynthesizeRequest{
		RequestID: "prewarm",
		Text:      "好",
		Voice: speech.VoiceSpec{
			Provider: "mlx_audio", Model: p.cfg.Model, VoiceID: p.cfg.DefaultVoice,
			Language: "zh-CN", Format: "wav",
		},
		Format: "wav", SampleRate: mlxAudioTTSSampleRate, Channels: 1,
	}
	st, err := p.Stream(ctx, req)
	if err != nil {
		return err
	}
	defer st.Close()
	for {
		ev, rerr := st.Recv()
		if len(ev.AudioDelta) > 0 {
			return nil
		}
		if rerr != nil || ev.IsFinal {
			return rerr
		}
	}
}

// Stream 流式合成：POST /v1/audio/speech 带 stream:true，服务端每个 streaming_interval
// 回一片独立 WAV（RIFF 头 + 负载）。这里按 WAV 单元切开，每片作为 Standalone delta 立刻交付，
// 首片就能播放（本机实测首片 ~217ms vs 整段 1460ms）。
func (p *MLXAudioProvider) Stream(ctx context.Context, req speech.TTSSynthesizeRequest) (speech.TTSStream, error) {
	body, format, err := p.prepareBody(req, true)
	if err != nil {
		return nil, err
	}
	// 流式响应不能被整体读超时掐断：复制 client 但去掉 Timeout（取消靠 ctx）。
	client := &http.Client{Transport: p.client.Transport}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint(), bytes.NewReader(body))
	if err != nil {
		return nil, speech.NewError(speech.ErrCodeInvalidInput, "mlx_audio tts: 请求构造失败", false, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, mlxAudioTTSTransportError(ctx, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return nil, mlxAudioTTSHTTPError(resp.StatusCode, respBody)
	}
	switch strings.ToLower(format) {
	case "", "wav":
	default:
		// 非 wav 流没有可切分的容器边界；退回一次性合成，不静默拼坏音频。
		resp.Body.Close()
		return nil, speech.NewError(speech.ErrCodeUnsupported,
			"mlx_audio tts: 流式仅支持 wav（response_format=wav），当前请求格式 "+format, false, nil)
	}
	return &mlxAudioStream{ctx: ctx, body: resp.Body, br: bufio.NewReaderSize(resp.Body, 64<<10),
		maxBytes: p.cfg.MaxAudioBytes, closer: resp.Body}, nil
}

// prepareBody 组装请求体（Synthesize 与 Stream 共用；stream=true 时强制 wav）。
func (p *MLXAudioProvider) prepareBody(req speech.TTSSynthesizeRequest, streaming bool) ([]byte, string, error) {
	text := strings.TrimSpace(req.Text)
	if text == "" {
		return nil, "", speech.NewError(speech.ErrCodeInvalidInput, "mlx_audio tts: 文本为空", false, nil)
	}
	if n := len([]rune(text)); n > mlxAudioTTSMaxTextRunes {
		return nil, "", speech.NewError(speech.ErrCodeInvalidInput,
			fmt.Sprintf("mlx_audio tts: 单次请求最多 %d 字符，当前 %d（请缩短分段）", mlxAudioTTSMaxTextRunes, n), false, nil)
	}
	model := strings.TrimSpace(req.Voice.Model)
	if model == "" {
		model = strings.TrimSpace(p.cfg.Model)
	}
	if model == "" {
		return nil, "", speech.NewError(speech.ErrCodeInvalidInput,
			"mlx_audio tts: model 未配置（需指向本机 Qwen3-TTS 模型目录，例如 …/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit）", false, nil)
	}
	voice := strings.TrimSpace(req.Voice.VoiceID)
	if voice == "" {
		voice = p.cfg.DefaultVoice
	}
	format := mlxAudioTTSFormat(req.Format)
	if streaming {
		format = "wav"
	}
	body := mlxAudioTTSRequest{
		Model:          model,
		Input:          text,
		Voice:          voice,
		LangCode:       mlxAudioTTSLanguage(req.Voice.Language),
		Instruct:       strings.TrimSpace(req.Voice.Instructions),
		ResponseFormat: format,
		Stream:         streaming,
	}
	if streaming {
		body.StreamingInterval = mlxAudioTTSStreamIntervalSecs
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, "", speech.NewError(speech.ErrCodeInvalidInput, "mlx_audio tts: 请求编码失败", false, err)
	}
	return raw, format, nil
}

func (p *MLXAudioProvider) endpoint() string {
	return strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/") + mlxAudioTTSEndpoint
}

// mlxAudioStream 把连续到达的 WAV 单元逐片交付（Recv 阻塞读下一片）。
type mlxAudioStream struct {
	ctx      context.Context
	br       *bufio.Reader
	body     io.ReadCloser
	closer   io.Closer
	maxBytes int64
	done     bool
	once     sync.Once
}

func (s *mlxAudioStream) Recv() (speech.TTSStreamEvent, error) {
	if s.done {
		return speech.TTSStreamEvent{}, io.EOF
	}
	unit, err := readWAVUnit(s.br, s.maxBytes)
	if err != nil {
		if errors.Is(err, io.EOF) {
			s.done = true
			return speech.TTSStreamEvent{IsFinal: true}, nil
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			s.done = true
			terr := speech.NewError(speech.ErrCodeUnavailable, "mlx_audio tts: 流式响应在音频单元中途断开", true, err)
			return speech.TTSStreamEvent{Err: terr}, terr
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
			s.ctx.Err() != nil {
			s.done = true
			terr := mlxAudioTTSTransportError(s.ctx, err)
			return speech.TTSStreamEvent{Err: terr}, terr
		}
		s.done = true
		terr := mlxAudioTTSTransportError(s.ctx, err)
		return speech.TTSStreamEvent{Err: terr}, terr
	}
	return speech.TTSStreamEvent{AudioDelta: unit, Standalone: true}, nil
}

func (s *mlxAudioStream) Close() error {
	var err error
	s.once.Do(func() {
		if s.body != nil {
			err = s.body.Close()
		}
	})
	return err
}

// readWAVUnit 从 WAV 字节流里读出一个自包含 WAV（全部前置 chunk + data 负载）。
// 流结束时返回 io.EOF（没有任何新字节）；半个单元截断返回 io.ErrUnexpectedEOF。
func readWAVUnit(br *bufio.Reader, maxBytes int64) ([]byte, error) {
	const wavHeaderLen = 12
	head := make([]byte, wavHeaderLen)
	if _, err := io.ReadFull(br, head); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, io.EOF // 结尾零散字节（服务端收尾），当成流结束
		}
		return nil, err
	}
	if string(head[0:4]) != "RIFF" || string(head[8:12]) != "WAVE" {
		return nil, speech.NewError(speech.ErrCodeUnavailable, "mlx_audio tts: 流式响应不是 WAV 单元", false, nil)
	}
	out := append([]byte(nil), head...)
	for {
		ch := make([]byte, 8)
		if _, err := io.ReadFull(br, ch); err != nil {
			return nil, err
		}
		id := string(ch[0:4])
		size := int64(binary.LittleEndian.Uint32(ch[4:8]))
		if size < 0 || size > maxBytes || int64(len(out))+8+size > maxBytes {
			return nil, speech.NewError(speech.ErrCodeTooLarge,
				fmt.Sprintf("mlx_audio tts: 流式分片超过上限 %d 字节", maxBytes), false, nil)
		}
		out = append(out, ch...)
		if id == "data" {
			payload := make([]byte, size)
			if _, err := io.ReadFull(br, payload); err != nil {
				return nil, err
			}
			out = append(out, payload...)
			if size%2 == 1 {
				// RIFF 规定奇数长度 chunk 后面补 1 字节；读掉并把 pad 留在该片里。
				pad := make([]byte, 1)
				if _, err := io.ReadFull(br, pad); err == nil {
					out = append(out, pad...)
				}
			}
			return out, nil
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(br, payload); err != nil {
			return nil, err
		}
		out = append(out, payload...)
	}
}

// Stream 非流式适配器不支持流式；能力协商（Capabilities.Streaming=false）后
// orchestrator 会走 Synthesize。直接调用必须显式失败，不静默返回空流。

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
