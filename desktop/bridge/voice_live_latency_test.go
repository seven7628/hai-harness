package main

// 真实延迟 trace（默认 skip，仅 VOICE_LIVE_TEST=1 时跑；ASR/TTS 可选阿里云或本机 mlx_audio）：
//
//	阿里云：VOICE_LIVE_TEST=1 ALIYUN_API_KEY=... \
//	  go test ./desktop/bridge -run TestVoiceLiveLatencyTrace -count=1 -v
//	本机 mlx_audio：VOICE_LIVE_TEST=1 VOICE_LIVE_TTS_PROVIDER=mlx_audio VOICE_LIVE_ASR_PROVIDER=mlx_audio \
//	  MLX_AUDIO_TTS_MODEL=<模型目录> MLX_AUDIO_ASR_MODEL=<模型目录> \
//	  go test ./desktop/bridge -run TestVoiceLiveLatencyTrace -count=1 -v
//
// 用真实 ASR + TTS 跑一轮完整 Voice Runtime 回合（LLM 用固定文本 stub，不消耗 LLM 额度；
// 若需真实 LLM 延迟，可在真实会话里看 VoiceLatencyPanel）。
// 产出走 voice/latency.go 的 TurnLatency 设计：silence_wait/asr/llm_start/first_words/
// first_sentence/first_sound/delivery 各阶段毫秒 + server_total_ms，并打印每段 ready 时间线
// 便于对比分段/并发策略：
//
//	VOICE_LIVE_REPLY_TEXT / VOICE_LIVE_FIRST_SEGMENT / VOICE_LIVE_MIN_SEGMENT /
//	VOICE_LIVE_MAX_SEGMENT / VOICE_LIVE_MAX_WAIT_MS / VOICE_LIVE_MAX_CONCURRENT /
//	VOICE_LIVE_SILENCE_MS / VOICE_LIVE_STUB_CHUNK_RUNES / VOICE_LIVE_STUB_CHUNK_MS /
//	VOICE_LIVE_TTS_VOICE
//
// 纪律：key 只从环境变量读，不打印、不写盘、不进日志；调用硬上限 2 次 TTS + 1 次 ASR，
// 文本 ≤16 字符。

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events/integration"
	"github.com/seven7628/hai-harness/speech"
	speechtts "github.com/seven7628/hai-harness/speech/tts"
	"github.com/seven7628/hai-harness/voice"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

type liveLatencyOut struct {
	mu           sync.Mutex
	events       []voice.ControlEvent
	audio        int
	firstAudioAt time.Time
}

func (o *liveLatencyOut) EmitControl(ev voice.ControlEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, ev)
}

func (o *liveLatencyOut) EmitAudio(frame voice.AudioFrame) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.audio++
	if o.firstAudioAt.IsZero() {
		o.firstAudioAt = time.Now()
	}
	return nil
}

func (o *liveLatencyOut) snapshot() []voice.ControlEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]voice.ControlEvent(nil), o.events...)
}

func (o *liveLatencyOut) waitControl(t *testing.T, timeout time.Duration, pred func(voice.ControlEvent) bool, what string) voice.ControlEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, ev := range o.snapshot() {
			if pred(ev) {
				return ev
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	types := make([]string, 0, len(o.snapshot()))
	for _, ev := range o.snapshot() {
		types = append(types, ev.Type)
	}
	t.Fatalf("timeout waiting for %s; events=%v", what, types)
	return voice.ControlEvent{}
}

type liveLatencyStore struct {
	mu      sync.Mutex
	records []voice.PersistedRecord
}

func (s *liveLatencyStore) Append(_ context.Context, _ string, rec voice.PersistedRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, rec)
	return nil
}

func (s *liveLatencyStore) Load(_ context.Context, _ string) ([]voice.PersistedRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]voice.PersistedRecord(nil), s.records...), nil
}

func (s *liveLatencyStore) Close() error { return nil }

type liveLLMConfig struct {
	Key      string
	BaseURL  string
	Model    string
	Protocol string // anthropic（默认）| openai（OpenAI 兼容 chat_completions）
	Thinking string // ""=端点默认, off=disabled, adaptive/low/high/max（anthropic）；openai 下 true/false → enable_thinking
	Effort   string
}

type liveLatencyAgent struct {
	rt               *voice.Runtime
	stubText         string
	llm              *liveLLMConfig
	mu               sync.Mutex
	err              error
	reasoningChars   int
	firstReasoningAt time.Time
	startedAt        time.Time
}

func (a *liveLatencyAgent) setErr(err error) {
	if err == nil {
		return
	}
	a.mu.Lock()
	if a.err == nil {
		a.err = err
	}
	a.mu.Unlock()
}

func (a *liveLatencyAgent) lastErr() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

func (a *liveLatencyAgent) SubmitTurn(ctx context.Context, req voice.SubmitTurnRequest) (voice.SubmitTurnResult, error) {
	go a.run(ctx, req)
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted, RunID: "live_run"}, nil
}
func (a *liveLatencyAgent) CancelRun(context.Context, voice.CancelRunRequest) error { return nil }
func (a *liveLatencyAgent) InjectContext(context.Context, voice.ContextNote) error  { return nil }
func (a *liveLatencyAgent) SubmitBackgroundReport(context.Context, voice.SubmitBackgroundReportRequest) (voice.SubmitTurnResult, error) {
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted}, nil
}

func (a *liveLatencyAgent) send(ev voice.AgentEvent) {
	if a.rt == nil {
		return
	}
	_ = a.rt.Send(voice.MsgAgentEvent{Event: ev})
}

func (a *liveLatencyAgent) run(ctx context.Context, req voice.SubmitTurnRequest) {
	if a.llm == nil {
		a.send(voice.AgentEvent{Kind: voice.AgentResponseStartedEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Model: "live-llm-stub", Timestamp: time.Now()})
		// 可选模拟 LLM 流式吐字（VOICE_LIVE_STUB_CHUNK_RUNES / _MS）：一次性 delta 会让
		// 分段器在 Flush 时同时提交所有段（时序不真实）；实时语音里首段在第一个句读就到了。
		runes := []rune(a.stubText)
		chunkRunes := envInt("VOICE_LIVE_STUB_CHUNK_RUNES")
		chunkDelay := time.Duration(envInt("VOICE_LIVE_STUB_CHUNK_MS")) * time.Millisecond
		if chunkRunes > 0 && chunkDelay > 0 && chunkRunes < len(runes) {
			var seq uint64
			for i := 0; i < len(runes); i += chunkRunes {
				end := i + chunkRunes
				if end > len(runes) {
					end = len(runes)
				}
				seq++
				a.send(voice.AgentEvent{Kind: voice.AgentResponseDeltaEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: string(runes[i:end]), Sequence: seq, Timestamp: time.Now()})
				if end < len(runes) {
					timer := time.NewTimer(chunkDelay)
					select {
					case <-ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
				}
			}
		} else {
			a.send(voice.AgentEvent{Kind: voice.AgentResponseDeltaEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: a.stubText, Sequence: 1, Timestamp: time.Now()})
		}
		a.send(voice.AgentEvent{Kind: voice.AgentResponseCompletedEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: a.stubText, Complete: true, Timestamp: time.Now()})
		a.send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, TurnID: req.TurnID, RunID: "live_run", Status: "completed", Timestamp: time.Now()})
		return
	}
	if err := a.runRealLLM(ctx, req); err != nil {
		a.setErr(err)
		a.send(voice.AgentEvent{Kind: voice.AgentResponseFailedEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: err.Error(), Status: "failed", Timestamp: time.Now()})
		a.send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, TurnID: req.TurnID, RunID: "live_run", Status: "failed", Timestamp: time.Now()})
	}
}

// runRealLLM 用配置的真实 LLM 流式调用（anthropic /v1/messages 或 OpenAI 兼容 /chat/completions），
// 把 first delta / completed 作为 AgentEvent 喂给 Voice Runtime，从而让
// voice.latency 的 llm_start / first_words / first_sentence 记录真实 LLM 延迟。
func (a *liveLatencyAgent) runRealLLM(ctx context.Context, req voice.SubmitTurnRequest) error {
	if a.llm.Protocol == "openai" {
		return a.runRealOpenAI(ctx, req)
	}
	startedAt := time.Now()
	a.mu.Lock()
	a.startedAt = startedAt
	a.mu.Unlock()
	a.send(voice.AgentEvent{Kind: voice.AgentResponseStartedEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Model: a.llm.Model, Timestamp: startedAt})
	endpoint := strings.TrimRight(a.llm.BaseURL, "/") + "/v1/messages"
	reqBody := map[string]any{
		"model":      a.llm.Model,
		"max_tokens": 64,
		"stream":     true,
		"messages": []any{
			map[string]any{"role": "user", "content": "请只回复一句很短的话：你好，我在。"},
		},
	}
	switch a.llm.Thinking {
	case "off", "disabled":
		reqBody["thinking"] = map[string]any{"type": "disabled"}
	case "adaptive", "on":
		reqBody["thinking"] = map[string]any{"type": "adaptive"}
	}
	effort := a.llm.Effort
	if effort == "" {
		switch a.llm.Thinking {
		case "low", "high", "max":
			effort = a.llm.Thinking
		}
	}
	if effort != "" {
		reqBody["output_config"] = map[string]any{"effort": effort}
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("x-api-key", a.llm.Key)
	httpReq.Header.Set("anthropic-version", "2023-06-01")
	httpReq.Header.Set("content-type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(httpReq)
	if err != nil {
		return fmt.Errorf("llm request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		limited := make([]byte, 512)
		n, _ := resp.Body.Read(limited)
		return fmt.Errorf("llm HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(limited[:n])))
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	var full strings.Builder
	var seq uint64
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev struct {
			Type  string `json:"type"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		if ev.Type == "error" {
			msg := strings.TrimSpace(ev.Error.Type + ": " + ev.Error.Message)
			return fmt.Errorf("llm stream error: %s", msg)
		}
		if ev.Type == "content_block_delta" && (ev.Delta.Type == "thinking_delta" || ev.Delta.Type == "reasoning_delta") && ev.Delta.Text != "" {
			a.mu.Lock()
			a.reasoningChars += len([]rune(ev.Delta.Text))
			if a.firstReasoningAt.IsZero() {
				a.firstReasoningAt = time.Now()
			}
			a.mu.Unlock()
			continue
		}
		if ev.Type != "content_block_delta" || ev.Delta.Type != "text_delta" || ev.Delta.Text == "" {
			continue
		}
		full.WriteString(ev.Delta.Text)
		seq++
		a.send(voice.AgentEvent{Kind: voice.AgentResponseDeltaEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: ev.Delta.Text, Sequence: seq, Timestamp: time.Now()})
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("llm stream read: %w", err)
	}
	text := strings.TrimSpace(full.String())
	if text == "" {
		return errors.New("llm returned empty text")
	}
	a.send(voice.AgentEvent{Kind: voice.AgentResponseCompletedEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: text, Complete: true, Timestamp: time.Now()})
	a.send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, TurnID: req.TurnID, RunID: "live_run", Status: "completed", Timestamp: time.Now()})
	return nil
}

// runRealOpenAI 走 OpenAI 兼容 /chat/completions（如 DashScope compatible-mode），
// 支持 enable_thinking（true/false）用于对比思考档位对首字延迟的影响。
func (a *liveLatencyAgent) runRealOpenAI(ctx context.Context, req voice.SubmitTurnRequest) error {
	startedAt := time.Now()
	a.mu.Lock()
	a.startedAt = startedAt
	a.mu.Unlock()
	a.send(voice.AgentEvent{Kind: voice.AgentResponseStartedEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Model: a.llm.Model, Timestamp: startedAt})
	endpoint := strings.TrimRight(a.llm.BaseURL, "/") + "/chat/completions"
	reqBody := map[string]any{
		"model":      a.llm.Model,
		"max_tokens": 64,
		"stream":     true,
		"messages": []any{
			map[string]any{"role": "user", "content": "请只回复一句很短的话：你好，我在。"},
		},
	}
	switch strings.ToLower(a.llm.Thinking) {
	case "false", "off", "disabled":
		reqBody["enable_thinking"] = false
	case "true", "on":
		reqBody["enable_thinking"] = true
	}
	body, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Authorization", "Bearer "+a.llm.Key)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(httpReq)
	if err != nil {
		return fmt.Errorf("llm request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		limited := make([]byte, 512)
		n, _ := resp.Body.Read(limited)
		return fmt.Errorf("llm HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(limited[:n])))
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	var full strings.Builder
	var seq uint64
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev struct {
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
				} `json:"delta"`
			} `json:"choices"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		if ev.Error != nil && ev.Error.Message != "" {
			return fmt.Errorf("llm stream error: %s", ev.Error.Message)
		}
		for _, ch := range ev.Choices {
			if ch.Delta.ReasoningContent != "" {
				a.mu.Lock()
				a.reasoningChars += len([]rune(ch.Delta.ReasoningContent))
				if a.firstReasoningAt.IsZero() {
					a.firstReasoningAt = time.Now()
				}
				a.mu.Unlock()
			}
			if ch.Delta.Content == "" {
				continue
			}
			full.WriteString(ch.Delta.Content)
			seq++
			a.send(voice.AgentEvent{Kind: voice.AgentResponseDeltaEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: ch.Delta.Content, Sequence: seq, Timestamp: time.Now()})
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("llm stream read: %w", err)
	}
	text := strings.TrimSpace(full.String())
	if text == "" {
		return errors.New("llm returned empty text")
	}
	a.send(voice.AgentEvent{Kind: voice.AgentResponseCompletedEv, TurnID: req.TurnID, RunID: "live_run", ResponseID: "live_resp", Text: text, Complete: true, Timestamp: time.Now()})
	a.send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, TurnID: req.TurnID, RunID: "live_run", Status: "completed", Timestamp: time.Now()})
	return nil
}

type liveLatencySpeechBridge struct {
	rt    *speech.Runtime
	store speech.AudioStore
}

func (b *liveLatencySpeechBridge) PublishResponse(ev voice.AgentResponseEvent) {
	if b == nil || b.rt == nil {
		return
	}
	var typ speech.ResponseEventType
	switch ev.Type {
	case voice.AgentResponseStarted:
		typ = speech.ResponseStarted
	case voice.AgentResponseContentDelta:
		typ = speech.ResponseContentDelta
	case voice.AgentResponseContentCompleted:
		typ = speech.ResponseContentCompleted
	case voice.AgentResponseCompleted:
		typ = speech.ResponseCompleted
	case voice.AgentResponseCancelled:
		typ = speech.ResponseCancelled
	case voice.AgentResponseFailed:
		typ = speech.ResponseFailed
	case voice.AgentRunCancelled:
		typ = speech.RunCancelled
	default:
		return
	}
	b.rt.PublishResponse(speech.ResponseEvent{
		Type: typ, SessionID: "live", RunID: ev.RunID, ResponseID: ev.ResponseID,
		Generation: ev.Generation, Sequence: ev.Sequence, Content: ev.Content,
		Partial: ev.Partial, Reason: ev.Reason, ErrorKind: ev.ErrorKind,
		Message: ev.Message, Timestamp: ev.Timestamp,
	})
}

func (b *liveLatencySpeechBridge) CancelResponse(responseID, reason string) {
	if b != nil && b.rt != nil {
		b.rt.CancelResponse(responseID, reason)
	}
}
func (b *liveLatencySpeechBridge) CancelAll(reason string) {
	if b != nil && b.rt != nil {
		b.rt.CancelAll(reason)
	}
}
func (b *liveLatencySpeechBridge) ReadAudio(_ context.Context, ref core.MediaRef) ([]byte, error) {
	if b == nil || b.store == nil {
		return nil, errors.New("speech store unavailable")
	}
	return b.store.Read(ref)
}

// wavToPCM16Mono16k 把 TTS 返回的 WAV（16-bit PCM）解成 Voice 输入要求的 16k 单声道 PCM。
func wavToPCM16Mono16k(data []byte) ([]byte, error) {
	if len(data) < 44 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return nil, errors.New("not a RIFF/WAVE payload")
	}
	pos := 12
	var sampleRate, channels, bits int
	var pcm []byte
	for pos+8 <= len(data) {
		id := string(data[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
		pos += 8
		if size < 0 || pos+size > len(data) {
			size = len(data) - pos
		}
		chunk := data[pos : pos+size]
		switch id {
		case "fmt ":
			if len(chunk) < 16 {
				return nil, errors.New("short fmt chunk")
			}
			format := int(binary.LittleEndian.Uint16(chunk[0:2]))
			channels = int(binary.LittleEndian.Uint16(chunk[2:4]))
			sampleRate = int(binary.LittleEndian.Uint32(chunk[4:8]))
			bits = int(binary.LittleEndian.Uint16(chunk[14:16]))
			if format != 1 || bits != 16 {
				return nil, fmt.Errorf("unsupported wav format=%d bits=%d", format, bits)
			}
		case "data":
			pcm = chunk
		}
		pos += size
		if size%2 == 1 {
			pos++
		}
	}
	if sampleRate <= 0 || channels <= 0 || len(pcm) == 0 {
		return nil, errors.New("wav missing fmt/data")
	}
	frames := len(pcm) / (2 * channels)
	mono := make([]int16, frames)
	for i := 0; i < frames; i++ {
		var sum int32
		for c := 0; c < channels; c++ {
			off := (i*channels + c) * 2
			sum += int32(int16(binary.LittleEndian.Uint16(pcm[off : off+2])))
		}
		mono[i] = int16(sum / int32(channels))
	}
	const targetRate = 16000
	outFrames := int(float64(frames) * float64(targetRate) / float64(sampleRate))
	if outFrames < 1 {
		outFrames = 1
	}
	out := make([]byte, outFrames*2)
	for i := 0; i < outFrames; i++ {
		src := float64(i) * float64(sampleRate) / float64(targetRate)
		idx := int(src)
		if idx >= frames-1 {
			idx = frames - 1
		}
		frac := src - float64(idx)
		v := float64(mono[idx])
		if idx+1 < frames {
			v += (float64(mono[idx+1]) - v) * frac
		}
		if v > 32767 {
			v = 32767
		}
		if v < -32768 {
			v = -32768
		}
		binary.LittleEndian.PutUint16(out[i*2:i*2+2], uint16(int16(v)))
	}
	return out, nil
}

// liveLatencyProviders 按 VOICE_LIVE_TTS_PROVIDER / VOICE_LIVE_ASR_PROVIDER 选 provider：
// 默认 aliyun_dashscope（需 ALIYUN_API_KEY/DASHSCOPE_API_KEY）；mlx_audio 走本机
// mlx_audio.server（MLX_AUDIO_TTS_MODEL / MLX_AUDIO_ASR_MODEL / MLX_AUDIO_BASE_URL，无需 key）。
func liveLatencyProviders(t *testing.T) (speech.TTSProvider, voice.ASRProvider, speech.VoiceSpec) {
	t.Helper()
	ttsName := strings.ToLower(strings.TrimSpace(os.Getenv("VOICE_LIVE_TTS_PROVIDER")))
	if ttsName == "" {
		ttsName = "aliyun_dashscope"
	}
	asrName := strings.ToLower(strings.TrimSpace(os.Getenv("VOICE_LIVE_ASR_PROVIDER")))
	if asrName == "" {
		asrName = "aliyun_dashscope"
	}
	key := strings.TrimSpace(os.Getenv("ALIYUN_API_KEY"))
	if key == "" {
		key = strings.TrimSpace(os.Getenv("DASHSCOPE_API_KEY"))
	}
	aliyunBase := strings.TrimSpace(os.Getenv("VOICE_LIVE_BASE_URL"))
	mlxBase := strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL"))
	voiceOverride := strings.TrimSpace(os.Getenv("VOICE_LIVE_TTS_VOICE"))

	var ttsProv speech.TTSProvider
	var voiceSpec speech.VoiceSpec
	switch ttsName {
	case "aliyun_dashscope":
		if key == "" {
			t.Skip("VOICE_LIVE_TEST=1 but ALIYUN_API_KEY/DASHSCOPE_API_KEY is not set")
		}
		ttsProv = speechtts.NewAliyunDashScopeProvider(speechtts.AliyunDashScopeConfig{APIKey: key, BaseURL: aliyunBase})
		voiceSpec = speech.VoiceSpec{Provider: "aliyun_dashscope", Model: "qwen3-tts-flash", VoiceID: "Cherry", Language: "zh-CN", Format: "wav", SampleRate: 24000, Channels: 1}
	case "mlx_audio":
		model := strings.TrimSpace(os.Getenv("MLX_AUDIO_TTS_MODEL"))
		if model == "" {
			t.Skip("mlx_audio 需要 MLX_AUDIO_TTS_MODEL（本机模型目录）")
		}
		voiceSpec = speech.VoiceSpec{Provider: "mlx_audio", Model: model, VoiceID: "Vivian", Language: "zh-CN", Format: "wav", SampleRate: 24000, Channels: 1}
		ttsProv = speechtts.NewMLXAudioProvider(speechtts.MLXAudioConfig{BaseURL: mlxBase, Model: model})
	default:
		t.Fatalf("unsupported VOICE_LIVE_TTS_PROVIDER=%q", ttsName)
	}
	if voiceOverride != "" {
		voiceSpec.VoiceID = voiceOverride
	}

	var asrProv voice.ASRProvider
	switch asrName {
	case "aliyun_dashscope":
		if key == "" {
			t.Skip("VOICE_LIVE_TEST=1 but ALIYUN_API_KEY/DASHSCOPE_API_KEY is not set")
		}
		asrProv = voiceasr.NewAliyunDashScopeProvider(voiceasr.AliyunDashScopeConfig{APIKey: key, BaseURL: aliyunBase, Model: "qwen3-asr-flash"})
	case "mlx_audio":
		model := strings.TrimSpace(os.Getenv("MLX_AUDIO_ASR_MODEL"))
		if model == "" {
			t.Skip("mlx_audio 需要 MLX_AUDIO_ASR_MODEL（本机模型目录）")
		}
		asrProv = voiceasr.NewMLXAudioProvider(voiceasr.MLXAudioConfig{BaseURL: mlxBase, Model: model})
	default:
		t.Fatalf("unsupported VOICE_LIVE_ASR_PROVIDER=%q", asrName)
	}
	return ttsProv, asrProv, voiceSpec
}

func TestVoiceLiveLatencyTrace(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("VOICE_LIVE_TEST != 1; live latency trace disabled")
	}
	ttsProvider, asrProvider, voiceSpec := liveLatencyProviders(t)
	const inputText = "你好"
	replyText := strings.TrimSpace(os.Getenv("VOICE_LIVE_REPLY_TEXT"))
	if replyText == "" {
		replyText = "你好，我在。"
	}
	var llmCfg *liveLLMConfig
	if llmKey := strings.TrimSpace(os.Getenv("VOICE_LIVE_LLM_KEY")); llmKey != "" {
		llmBase := strings.TrimSpace(os.Getenv("VOICE_LIVE_LLM_BASE_URL"))
		if llmBase == "" {
			llmBase = "https://api.minimax.cn/anthropic"
		}
		llmModel := strings.TrimSpace(os.Getenv("VOICE_LIVE_LLM_MODEL"))
		if llmModel == "" {
			llmModel = "DeepSeek-Flash"
		}
		llmCfg = &liveLLMConfig{
			Key: llmKey, BaseURL: llmBase, Model: llmModel,
			Protocol: strings.ToLower(strings.TrimSpace(os.Getenv("VOICE_LIVE_LLM_PROTOCOL"))),
			Thinking: strings.TrimSpace(os.Getenv("VOICE_LIVE_LLM_THINKING")),
			Effort:   strings.TrimSpace(os.Getenv("VOICE_LIVE_LLM_EFFORT")),
		}
	}
	if len([]rune(inputText)) > 16 || len([]rune(replyText)) > 64 {
		t.Fatal("live latency smoke text exceeds hard cap")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// 1) 先用真实 TTS 造一段用户语音（用于喂给真实 ASR；耗时单独打印，不计入回合延迟）。
	t0 := time.Now()
	userAudio, err := ttsProvider.Synthesize(ctx, speech.TTSSynthesizeRequest{
		Text:   inputText,
		Voice:  voiceSpec,
		Format: "wav",
	})
	genTTSMs := time.Since(t0).Milliseconds()
	if err != nil {
		t.Fatalf("live TTS (input audio) failed: %v", err)
	}
	if userAudio == nil || len(userAudio.Audio) == 0 {
		t.Fatal("live TTS returned empty input audio")
	}
	pcm16k, err := wavToPCM16Mono16k(userAudio.Audio)
	if err != nil {
		t.Fatalf("decode TTS wav: %v", err)
	}

	// 2) 组装真实 Voice Runtime + 真实 Speech Runtime（真实 TTS 合成回复音频；LLM 为固定文本 stub）。
	out := &liveLatencyOut{}
	store := speech.NewMemoryAudioStore()
	speechBridge := &liveLatencySpeechBridge{store: store}
	var vrt *voice.Runtime
	policy := speech.DefaultPolicy()
	policy.Enabled = true
	if v := envInt("VOICE_LIVE_FIRST_SEGMENT"); v > 0 {
		policy.FirstSegmentLength = v
	}
	if v := envInt("VOICE_LIVE_MIN_SEGMENT"); v > 0 {
		policy.MinSegmentLength = v
	}
	if v := envInt("VOICE_LIVE_MAX_SEGMENT"); v > 0 {
		policy.MaxSegmentLength = v
	}
	if v := envInt("VOICE_LIVE_MAX_WAIT_MS"); v > 0 {
		policy.MaxWaitDuration = time.Duration(v) * time.Millisecond
	}
	if v := envInt("VOICE_LIVE_MAX_CONCURRENT"); v > 0 {
		policy.MaxConcurrent = v
	}
	// 段内流式（provider 按片交付）：本机 mlx_audio 默认开；VOICE_LIVE_STREAMING=0/1 可显式关/开。
	if v := envInt("VOICE_LIVE_STREAMING"); v > 0 {
		policy.Streaming = true
	} else if strings.TrimSpace(os.Getenv("VOICE_LIVE_STREAMING")) != "0" &&
		strings.EqualFold(strings.TrimSpace(os.Getenv("VOICE_LIVE_TTS_PROVIDER")), "mlx_audio") {
		policy.Streaming = true
	}
	silenceMs := envInt("VOICE_LIVE_SILENCE_MS")
	if silenceMs <= 0 {
		silenceMs = 500
	}
	type speechMark struct {
		typ       integration.Type
		at        time.Time
		segmentID string
		seq       uint64
		text      string
		durMs     int64
	}
	var speechMu sync.Mutex
	var speechMarks []speechMark
	speechStarted := time.Now()
	speechRT, err := speech.NewRuntime(speech.RuntimeConfig{
		AgentSessionID: "live-latency", Workspace: "live-latency",
		Voice:    voiceSpec,
		Policy:   policy,
		Provider: ttsProvider,
		Store:    store,
		Sink: func(ev integration.Event) {
			m := speechMark{typ: ev.Type, at: time.Now()}
			switch ev.Type {
			case integration.TypeSpeechSegmentCreated:
				if p, ok := ev.Payload.(integration.SpeechSegmentCreated); ok {
					m.segmentID, m.seq, m.text = p.SegmentID, p.Sequence, p.NormalizedText
				}
			case integration.TypeSpeechSegmentReady:
				if p, ok := ev.Payload.(integration.SpeechSegmentReady); ok {
					m.segmentID, m.seq, m.text, m.durMs = p.SegmentID, p.Sequence, p.NormalizedText, p.DurationMs
				}
			}
			speechMu.Lock()
			speechMarks = append(speechMarks, m)
			speechMu.Unlock()
			if vrt != nil {
				_ = vrt.Send(voice.MsgSpeechEvent{Event: ev})
			}
		},
	})
	if err != nil {
		t.Fatalf("speech.NewRuntime: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = speechRT.Close(closeCtx)
	})
	speechBridge.rt = speechRT

	agent := &liveLatencyAgent{stubText: replyText, llm: llmCfg}
	vrt, err = voice.NewRuntime(voice.SessionConfig{
		VoiceSessionID: "vs_live_latency",
		Workspace:      "live-latency",
		AgentSessionID: "live-latency",
		Mode:           "realtime_voice",
		BargeIn:        false,
		Endpointing: voice.EndpointingConfig{
			FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 100, SilenceMs: silenceMs,
			MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100,
		},
		InstanceEpoch: 1,
		SealWindow:    100 * time.Millisecond,
		ResumeGrace:   2 * time.Second,
		ASRTimeout:    60 * time.Second,
	}, agent, speechBridge, out, &liveLatencyStore{}, asrProvider)
	if err != nil {
		t.Fatalf("voice.NewRuntime: %v", err)
	}
	t.Cleanup(func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer closeCancel()
		_ = vrt.Close(closeCtx)
	})
	agent.rt = vrt
	out.waitControl(t, 5*time.Second, func(ev voice.ControlEvent) bool { return ev.Type == "voice.session.ready" }, "voice.session.ready")

	// 3) 真实音频喂入 Voice Runtime（pcm16 16k，20ms/帧 = 640 字节）。
	if err := vrt.Send(voice.MsgInputStarted{InputID: "live_in", Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}}); err != nil {
		t.Fatalf("input started: %v", err)
	}
	const frameBytes = 320 * 2
	for off := 0; off < len(pcm16k); off += frameBytes {
		end := off + frameBytes
		if end > len(pcm16k) {
			end = len(pcm16k)
		}
		frame := make([]byte, frameBytes)
		copy(frame, pcm16k[off:end])
		if err := vrt.Send(voice.MsgAudioFrame{InputID: "live_in", Data: frame}); err != nil {
			t.Fatalf("audio frame: %v", err)
		}
	}
	if err := vrt.Send(voice.MsgInputStopped{InputID: "live_in", Reason: "ptt"}); err != nil {
		t.Fatalf("input stopped: %v", err)
	}

	// 4) 等真实 ASR 完成并提交 turn，再用固定文本触发回复（LLM 延迟≈0；TTS 真实联网）。
	committed := out.waitControl(t, 60*time.Second, func(ev voice.ControlEvent) bool {
		return ev.Type == "voice.turn.committed"
	}, "voice.turn.committed")
	turnID, _ := committed.Payload["turn_id"].(string)
	if turnID == "" {
		t.Fatalf("voice.turn.committed missing turn_id: %+v", committed.Payload)
	}
	finalEv := out.waitControl(t, 5*time.Second, func(ev voice.ControlEvent) bool {
		return ev.Type == "voice.transcript.final"
	}, "voice.transcript.final")
	finalText, _ := finalEv.Payload["text"].(string)
	if strings.TrimSpace(finalText) == "" {
		t.Fatal("live ASR returned empty transcript")
	}

	// 绑定响应由 liveLatencyAgent.SubmitTurn 触发：未配置 VOICE_LIVE_LLM_KEY 时用固定文本 stub；
	// 配置后走真实 MiniMax DeepSeek-Flash 流式调用（LLM 延迟进入 voice.latency）。
	_ = turnID

	var lat *voice.TurnLatency
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		for _, ev := range out.snapshot() {
			if ev.Type != "voice.latency" {
				continue
			}
			tr, _ := ev.Payload["latency"].(*voice.TurnLatency)
			if tr != nil && tr.Status == "first_audio" {
				lat = tr
			}
		}
		if lat != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lat == nil {
		types := make([]string, 0, len(out.snapshot()))
		for _, ev := range out.snapshot() {
			types = append(types, ev.Type)
		}
		t.Fatalf("no first_audio voice.latency event; events=%v agentErr=%v", types, agent.lastErr())
	}
	parts := make([]string, 0, len(lat.Stages))
	for _, st := range lat.Stages {
		parts = append(parts, fmt.Sprintf("%s=%dms", st.Key, st.DurationMs))
	}
	llmMode := "stub"
	reasoningChars := 0
	reasoningMs := int64(0)
	if llmCfg != nil {
		llmMode = llmCfg.Model + "/thinking=" + llmCfg.Thinking
		if llmCfg.Thinking == "" {
			llmMode = llmCfg.Model + "/thinking=default"
		}
		if llmCfg.Effort != "" {
			llmMode += "/effort=" + llmCfg.Effort
		}
		agent.mu.Lock()
		reasoningChars = agent.reasoningChars
		if !agent.firstReasoningAt.IsZero() && !agent.startedAt.IsZero() {
			reasoningMs = agent.firstReasoningAt.Sub(agent.startedAt).Milliseconds()
		}
		agent.mu.Unlock()
	}
	// 等 Speech Task 收尾（如已到达），统计分段数、首段 ready 与总合成跨度（并行度证据）。
	waitMS := envInt("VOICE_LIVE_WAIT_TASK_MS")
	if waitMS <= 0 {
		waitMS = 15000
	}
	deadline = time.Now().Add(time.Duration(waitMS) * time.Millisecond)
	for time.Now().Before(deadline) {
		speechMu.Lock()
		done := false
		for _, m := range speechMarks {
			if m.typ == integration.TypeSpeechTaskCompleted || m.typ == integration.TypeSpeechTaskPartialCompleted || m.typ == integration.TypeSpeechTaskFailed {
				done = true
				break
			}
		}
		speechMu.Unlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	speechMu.Lock()
	segCreated, segReady, segSynth := 0, 0, 0
	firstReadyMs, lastReadyMs, taskDoneMs := int64(-1), int64(-1), int64(-1)
	type readySeg struct {
		Seq     uint64
		ReadyMs int64
		DurMs   int64
		Text    string
	}
	var timeline []readySeg
	for _, m := range speechMarks {
		ms := m.at.Sub(speechStarted).Milliseconds()
		switch m.typ {
		case integration.TypeSpeechSegmentCreated:
			segCreated++
		case integration.TypeSpeechSegmentSynthesizing:
			segSynth++
		case integration.TypeSpeechSegmentReady:
			segReady++
			if firstReadyMs < 0 {
				firstReadyMs = ms
			}
			lastReadyMs = ms
			timeline = append(timeline, readySeg{Seq: m.seq, ReadyMs: ms, DurMs: m.durMs, Text: m.text})
		case integration.TypeSpeechTaskCompleted, integration.TypeSpeechTaskPartialCompleted, integration.TypeSpeechTaskFailed:
			if taskDoneMs < 0 {
				taskDoneMs = ms
			}
		}
	}
	speechMu.Unlock()
	t.Logf("live latency: llm=%s reasoning_chars=%d first_reasoning_ms=%d tts_input_gen_ms=%d asr_chars=%d server_total_ms=%d stages=[%s] providers=%v settings=%v",
		llmMode, reasoningChars, reasoningMs, genTTSMs, len([]rune(finalText)), lat.ServerTotalMs, strings.Join(parts, " "), lat.Providers, lat.Settings)
	firstAudioMs := int64(-1)
	out.mu.Lock()
	if !out.firstAudioAt.IsZero() {
		firstAudioMs = out.firstAudioAt.Sub(speechStarted).Milliseconds()
	}
	audioFrames := out.audio
	out.mu.Unlock()
	t.Logf("live tts: policy(first=%d min=%d max=%d max_wait_ms=%d concurrent=%d streaming=%v) segments_created=%d synthesizing=%d ready=%d first_ready_ms=%d last_ready_ms=%d task_done_ms=%d audio_frames=%d first_audio_ms=%d",
		policy.FirstSegmentLength, policy.MinSegmentLength, policy.MaxSegmentLength, policy.MaxWaitDuration.Milliseconds(), policy.MaxConcurrent, policy.Streaming,
		segCreated, segSynth, segReady, firstReadyMs, lastReadyMs, taskDoneMs, audioFrames, firstAudioMs)
	if len(timeline) > 0 {
		segs := make([]string, 0, len(timeline))
		for _, s := range timeline {
			segs = append(segs, fmt.Sprintf("#%d ready=%dms dur=%dms %q", s.Seq, s.ReadyMs, s.DurMs, s.Text))
		}
		t.Logf("live tts segments: %s", strings.Join(segs, " | "))
	}
	if len(lat.Stages) == 0 || lat.Stages[len(lat.Stages)-1].Key != "delivery" {
		t.Fatalf("incomplete latency stages: %+v", lat.Stages)
	}
	_ = ctx
}

func envInt(name string) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0
	}
	return n
}
