package asr

// 真流式（live-input）ASR：/v1/realtime WebSocket（协议兼容 mlx_audio.server）。
//
// 本机默认后端是 X-ASR-zh-en 的 sherpa-onnx CPU sidecar（:8001，见
// ~/workspace/local-speech/xasr_realtime_server.py）；mlx_audio.server 的 /v1/realtime 也
// 是同一个协议。/v1/audio/transcriptions 那条路与它不同（先读完整个 multipart body 再解码，
// 流式只是「结果侧」逐 token）：
//   - /v1/realtime 是 OpenAI Realtime 兼容的持续会话：客户端把 PCM 帧当音频流喂进去，
//     服务端模型做增量解码（mlx-audio 0.6.13 里 nemotron_asr / voxtral_realtime /
//     fish_omni 有；Qwen3-ASR **没有**，连上去会回 error 事件后关闭）；
//   - `conversation.item.input_audio_transcription.delta` 吐的是 append-only 的 token
//     （已经确认的字不会回头改写）——这正是「可以变，但确认过的不能再变」的形态。
//
// 本 provider 只做「说话中的回显」：不 commit、不取 completed（终稿仍由调用方走整段
// Transcribe，精度更高）。会话失败（非流式模型 / 服务不可达 / 队列满）返回错误，
// 调用方自动回落伪流式（快照重转）。

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"nhooyr.io/websocket"

	"github.com/seven7628/hai-harness/voice"
)

const (
	mlxRealtimePath           = "/v1/realtime"
	mlxRealtimeOutQueue       = 256 // 20ms 帧 ≈ 5s 缓冲；满 = 服务端跟不上，判失败回落
	mlxRealtimeDialTimeout    = 30 * time.Second
	mlxRealtimeWriteTimeout   = 10 * time.Second
	mlxRealtimeReadLimitBytes = 1 << 20
)

// mlxRealtimeWSURL 把 OpenAI 风格的 HTTP 基址换算成 /v1/realtime 的 WS 地址。
//
// 基址的三种常见写法都要认：http://host:port、http://host:port/v1（OpenAI 兼容约定）、
// 以及已经是 ws(s):// 的地址。查询参数只带 model（服务端据此选模型，模型不在
// /v1/models 列表里也能按需载入）。
func mlxRealtimeWSURL(baseURL, model string) (string, error) {
	base := strings.TrimSpace(baseURL)
	if base == "" {
		base = mlxAudioASRDefaultBaseURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("mlx_audio realtime: 基址不是合法 URL: %q", baseURL)
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", fmt.Errorf("mlx_audio realtime: 不支持的基址协议 %q", u.Scheme)
	}
	path := strings.TrimRight(u.Path, "/")
	switch {
	case strings.HasSuffix(path, "/v1"):
		path += "/realtime"
	case path == "":
		path = mlxRealtimePath
	default:
		path += mlxRealtimePath
	}
	u.Path = path
	q := u.Query()
	q.Set("model", model)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// OpenRealtime 打开一条 live-input 流式会话（见 voice.ASRRealtimeProvider）。
//
// 会话生命周期由返回的 ASRRealtimeSession 掌管：后台读协程把 delta 累加成累计文本
// 回调 opts.OnPartial；写协程把 Feed 的 PCM 帧编码成 input_audio_buffer.append。
func (p *MLXAudioProvider) OpenRealtime(ctx context.Context, opts voice.ASRRealtimeOptions) (voice.ASRRealtimeSession, error) {
	model := strings.TrimSpace(p.cfg.RealtimeModel)
	if model == "" {
		return nil, asrErr("asr_invalid_input", false, errors.New(
			"mlx_audio realtime: 未配置 realtime_model（流式模型，例如 x-asr-zh-en-480ms）"))
	}
	format := opts.Format.Normalize()
	if format.Codec != "" && format.Codec != "pcm16" {
		return nil, asrErr("asr_invalid_input", false,
			fmt.Errorf("mlx_audio realtime: 只支持 pcm16（收到 %q）", format.Codec))
	}
	if format.Channels > 1 {
		return nil, asrErr("asr_invalid_input", false,
			fmt.Errorf("mlx_audio realtime: 只支持单声道（收到 %d 声道）", format.Channels))
	}
	rate := format.SampleRate
	if rate <= 0 {
		rate = 16000
	}
	realtimeBase := strings.TrimSpace(p.cfg.RealtimeBaseURL)
	if realtimeBase == "" {
		realtimeBase = p.cfg.BaseURL
	}
	wsURL, err := mlxRealtimeWSURL(realtimeBase, model)
	if err != nil {
		return nil, asrErr("asr_invalid_input", false, err)
	}

	dialCtx := ctx
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		dialCtx, cancel = context.WithTimeout(ctx, mlxRealtimeDialTimeout)
		defer cancel()
	}
	conn, _, err := websocket.Dial(dialCtx, wsURL, nil)
	if err != nil {
		return nil, mlxRealtimeDialError(ctx, err)
	}
	conn.SetReadLimit(mlxRealtimeReadLimitBytes)

	// 第一条事件：session.created（模型载入/校验在前，可能秒级）；非流式模型会先回
	// error 事件再关闭连接（"model ... does not support streaming"）。
	firstType, err := mlxRealtimeReadFirstEvent(dialCtx, conn)
	if err != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return nil, err
	}
	_ = firstType

	// 声明输入格式（客户端采样率）：缺了这个 session.update 服务端按默认 24k 接收并
	// 线性重采样 16k→24k→16k，识别质量明显下降（实测「测试」变「此学」）。
	// turn_detection 保持 null = 手动模式：不 commit，只吃 delta。
	update := map[string]any{
		"type": "session.update",
		"session": map[string]any{
			"model": model,
			"audio": map[string]any{
				"input": map[string]any{
					"format":         map[string]any{"type": "audio/pcm", "rate": rate},
					"turn_detection": nil,
				},
			},
		},
	}
	rawUpdate, merr := json.Marshal(update)
	if merr != nil {
		_ = conn.Close(websocket.StatusInternalError, "")
		return nil, asrErr("asr_invalid_input", false, fmt.Errorf("mlx_audio realtime: 请求编码失败: %w", merr))
	}
	wctx, wcancel := context.WithTimeout(dialCtx, mlxRealtimeWriteTimeout)
	werr := conn.Write(wctx, websocket.MessageText, rawUpdate)
	wcancel()
	if werr != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "")
		return nil, mlxRealtimeDialError(ctx, werr)
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &mlxRealtimeSession{
		conn:   conn,
		opts:   opts,
		ctx:    sessCtx,
		cancel: sessCancel,
		out:    make(chan []byte, mlxRealtimeOutQueue),
		done:   make(chan struct{}),
	}
	if opts.OnPartial == nil {
		s.opts.OnPartial = func(voice.ASRPartial) {}
	}
	go s.writeLoop()
	go s.readLoop()
	return s, nil
}

// mlxRealtimeReadFirstEvent 读会话第一条事件，把它归一成可判定的错误：
// error 事件 → 不可重试的配置错误（模型不支持流式）或服务错误；连接失败 → 传输错误。
func mlxRealtimeReadFirstEvent(ctx context.Context, conn *websocket.Conn) (string, error) {
	_, data, err := conn.Read(ctx)
	if err != nil {
		return "", mlxRealtimeDialError(ctx, err)
	}
	var ev mlxRealtimeEvent
	if uerr := json.Unmarshal(data, &ev); uerr != nil {
		return "", asrErr("asr_unavailable", true, fmt.Errorf("mlx_audio realtime: 握手事件不是合法 JSON: %s", aliyunTruncate(string(data), 200)))
	}
	if ev.Type == "error" {
		msg := mlxASRStreamError(ev.Error)
		code, retryable := "asr_unavailable", true
		if strings.Contains(msg, "does not support streaming") {
			code, retryable = "asr_invalid_input", false
		}
		return "", asrErr(code, retryable, fmt.Errorf("mlx_audio realtime: 服务端拒绝会话: %s", aliyunTruncate(msg, 240)))
	}
	return ev.Type, nil
}

// mlxRealtimeEvent 是 /v1/realtime 服务端事件里本 provider 关心的字段。
type mlxRealtimeEvent struct {
	Type       string          `json:"type"`
	Delta      string          `json:"delta"`
	Transcript string          `json:"transcript"`
	Error      json.RawMessage `json:"error"`
}

type mlxRealtimeSession struct {
	conn   *websocket.Conn
	opts   voice.ASRRealtimeOptions
	ctx    context.Context
	cancel context.CancelFunc

	out  chan []byte // PCM 帧（to input_audio_buffer.append）
	done chan struct{}

	closeOnce sync.Once
	errMu     sync.Mutex
	err       error

	// 读协程独占：累计文本（append-only）与上次已回调的文本（去重）。
	acc      strings.Builder
	lastText string
}

// Feed 实现 voice.ASRRealtimeSession：不阻塞地把一帧 PCM 排进发送队列。
func (s *mlxRealtimeSession) Feed(pcm []byte) error {
	if len(pcm) == 0 {
		return nil
	}
	select {
	case <-s.done:
		return s.Err()
	default:
	}
	cp := make([]byte, len(pcm))
	copy(cp, pcm)
	select {
	case s.out <- cp:
		return nil
	case <-s.done:
		return s.Err()
	default:
		return asrErr("asr_unavailable", false, errors.New("mlx_audio realtime: 发送队列已满（服务端跟不上）"))
	}
}

// Cancel 实现 voice.ASRRealtimeSession：关闭连接（幂等）。
func (s *mlxRealtimeSession) Cancel() {
	s.fail(asrErr("asr_cancelled", false, errors.New("mlx_audio realtime: 会话已取消")))
}

// Err 返回会话的终止原因（nil = 仍在正常运行）。
func (s *mlxRealtimeSession) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}

func (s *mlxRealtimeSession) fail(err error) {
	s.closeOnce.Do(func() {
		s.errMu.Lock()
		s.err = err
		s.errMu.Unlock()
		close(s.done)
		s.cancel()
		go func() {
			_ = s.conn.Close(websocket.StatusNormalClosure, "")
		}()
	})
}

func (s *mlxRealtimeSession) writeLoop() {
	for {
		select {
		case <-s.done:
			return
		case <-s.ctx.Done():
			return
		case pcm := <-s.out:
			raw, err := json.Marshal(map[string]any{
				"type":  "input_audio_buffer.append",
				"audio": base64.StdEncoding.EncodeToString(pcm),
			})
			if err != nil {
				continue
			}
			wctx, cancel := context.WithTimeout(s.ctx, mlxRealtimeWriteTimeout)
			werr := s.conn.Write(wctx, websocket.MessageText, raw)
			cancel()
			if werr != nil {
				s.fail(mlxRealtimeSessionError(s.ctx, "发送", werr))
				return
			}
		}
	}
}

func (s *mlxRealtimeSession) readLoop() {
	for {
		_, data, err := s.conn.Read(s.ctx)
		if err != nil {
			s.fail(mlxRealtimeSessionError(s.ctx, "接收", err))
			return
		}
		var ev mlxRealtimeEvent
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		switch ev.Type {
		case "conversation.item.input_audio_transcription.delta":
			if ev.Delta == "" {
				continue
			}
			s.acc.WriteString(ev.Delta)
			text := strings.TrimSpace(s.acc.String())
			if text == "" || text == s.lastText {
				continue
			}
			s.lastText = text
			s.opts.OnPartial(voice.ASRPartial{Text: text, Language: s.opts.Language})
		case "error":
			msg := mlxASRStreamError(ev.Error)
			s.fail(asrErr("asr_unavailable", true,
				fmt.Errorf("mlx_audio realtime: 服务端错误: %s", aliyunTruncate(msg, 240))))
			return
		}
	}
}

func mlxRealtimeSessionError(ctx context.Context, op string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return asrErr("asr_cancelled", false, fmt.Errorf("mlx_audio realtime: 已取消: %w", err))
	}
	return asrErr("asr_unavailable", false,
		fmt.Errorf("mlx_audio realtime: 连接中断（%s）: %s", op, aliyunTruncate(err.Error(), 200)))
}

func mlxRealtimeDialError(ctx context.Context, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
		return asrErr("asr_cancelled", false, fmt.Errorf("mlx_audio realtime: 已取消: %w", err))
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return asrErr("asr_timeout", true, fmt.Errorf("mlx_audio realtime: 建连超时: %w", err))
	}
	return asrErr("asr_unavailable", true,
		fmt.Errorf("mlx_audio realtime: 本机流式语音服务 /v1/realtime 不可达（先启动 X-ASR sidecar / mlx_audio.server）: %s",
			aliyunTruncate(err.Error(), 200)))
}
