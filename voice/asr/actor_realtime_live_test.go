package asr

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/voice"
)

// ───────────────────── 最小桥接（只为驱动 voice.Runtime） ─────────────────────

type liveAgent struct {
	mu        sync.Mutex
	submitted []voice.SubmitTurnRequest
}

func (a *liveAgent) SubmitTurn(_ context.Context, req voice.SubmitTurnRequest) (voice.SubmitTurnResult, error) {
	a.mu.Lock()
	a.submitted = append(a.submitted, req)
	a.mu.Unlock()
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted, RunID: "run_live"}, nil
}
func (a *liveAgent) SubmitBackgroundReport(context.Context, voice.SubmitBackgroundReportRequest) (voice.SubmitTurnResult, error) {
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted}, nil
}
func (a *liveAgent) CancelRun(context.Context, voice.CancelRunRequest) error { return nil }
func (a *liveAgent) InjectContext(context.Context, voice.ContextNote) error  { return nil }

func (a *liveAgent) lastText() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.submitted) == 0 {
		return ""
	}
	return a.submitted[len(a.submitted)-1].Text
}

type liveSpeech struct{}

func (liveSpeech) PublishResponse(voice.AgentResponseEvent) {}
func (liveSpeech) CancelResponse(string, string)            {}
func (liveSpeech) CancelAll(string)                         {}
func (liveSpeech) ReadAudio(context.Context, core.MediaRef) ([]byte, error) {
	return nil, errors.New("no audio")
}

type liveOut struct {
	mu     sync.Mutex
	events []voice.ControlEvent
}

func (o *liveOut) EmitControl(ev voice.ControlEvent) {
	o.mu.Lock()
	o.events = append(o.events, ev)
	o.mu.Unlock()
}
func (o *liveOut) EmitAudio(voice.AudioFrame) error { return nil }

func (o *liveOut) snapshot() []voice.ControlEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]voice.ControlEvent(nil), o.events...)
}

func (o *liveOut) partials() []string {
	var out []string
	for _, ev := range o.snapshot() {
		if ev.Type != "voice.transcript.partial" {
			continue
		}
		if s, ok := ev.Payload["text"].(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func waitEvent(t *testing.T, out *liveOut, typ string, timeout time.Duration) voice.ControlEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, ev := range out.snapshot() {
			if ev.Type == typ {
				return ev
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for event %s", typ)
	return voice.ControlEvent{}
}

// TestVoiceActorRealtimeASRLive 端到端验收（默认跳过）：真实 /v1/realtime 流式服务
// （X-ASR-zh-en sidecar :8001）+ voice.Runtime actor（VAD → 流式 partial → 端点整段终稿）。
//
// 断言：说话中通过真流式会话拿到 ≥2 条 append-only partial（后一条以前一条为前缀），
// 且终稿来自整段 ASR（与 provider.Transcribe 一致，不是流式文本）。
//
//	VOICE_LIVE_TEST=1 \
//	MLX_AUDIO_ASR_MODEL=/abs/path/models/Qwen3-ASR-0.6B-8bit \
//	MLX_AUDIO_REALTIME_BASE_URL=http://127.0.0.1:8001 \
//	MLX_AUDIO_REALTIME_MODEL=x-asr-zh-en-480ms \
//	MLX_AUDIO_LIVE_WAV=/abs/path/fixtures/zh2.wav \
//	go test ./voice/asr -run TestVoiceActorRealtimeASRLive -count=1 -v
func TestVoiceActorRealtimeASRLive(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("set VOICE_LIVE_TEST=1 to run against a real local mlx-audio server")
	}
	wholeModel := strings.TrimSpace(os.Getenv("MLX_AUDIO_ASR_MODEL"))
	rtModel := strings.TrimSpace(os.Getenv("MLX_AUDIO_REALTIME_MODEL"))
	wavPath := strings.TrimSpace(os.Getenv("MLX_AUDIO_LIVE_WAV"))
	if wholeModel == "" || rtModel == "" || wavPath == "" {
		t.Skip("set MLX_AUDIO_ASR_MODEL, MLX_AUDIO_REALTIME_MODEL and MLX_AUDIO_LIVE_WAV")
	}
	wav, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("read wav: %v", err)
	}
	pcm := wavPCM(t, wav, wavPath)
	const sr = 16000
	format := voice.AudioFormat{Codec: "pcm16", SampleRate: sr, Channels: 1, FrameMs: 20}

	provider := NewMLXAudioProvider(MLXAudioConfig{
		BaseURL:         strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL")),
		Model:           wholeModel,
		RealtimeModel:   rtModel,
		RealtimeBaseURL: strings.TrimSpace(os.Getenv("MLX_AUDIO_REALTIME_BASE_URL")),
	})
	wantWhole, err := provider.Transcribe(context.Background(), voice.ASRRequest{
		InputID: "whole", Format: format, PCM: pcm, DurationMs: int64(len(pcm)) * 1000 / (sr * 2),
	})
	if err != nil {
		t.Fatalf("whole Transcribe: %v", err)
	}

	agent := &liveAgent{}
	out := &liveOut{}
	rt, err := voice.NewRuntime(voice.SessionConfig{
		VoiceSessionID: "vs_live_rt",
		Workspace:      t.TempDir(),
		AgentSessionID: "sess_live_rt",
		Mode:           "realtime_voice",
		Endpointing: voice.EndpointingConfig{
			Vad: voice.VadEnergy, FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 200,
			SilenceMs: 600, MaxUtteranceMs: 30000, PrerollMs: 300, EnergyThreshold: 0.02,
		},
		InstanceEpoch:      7,
		SealWindow:         60 * time.Millisecond,
		ResumeGrace:        200 * time.Millisecond,
		ASRTimeout:         10 * time.Second,
		PartialASRMinAudio: 200 * time.Millisecond,
		// 关掉伪流式（快照重转）与投机终稿：partial 只能来自真流式会话。
		PartialASRInterval:  0,
		PartialASRStreaming: false,
		RealtimeASR:         true,
		SemanticEndpoint:    true,
		SpeculativeASR:      false,
	}, agent, liveSpeech{}, out, nil, provider)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer func() { _ = rt.Close(context.Background()) }()
	waitEvent(t, out, "voice.session.ready", 2*time.Second)

	if err := rt.Send(voice.MsgInputStarted{InputID: "in_live", Format: format}); err != nil {
		t.Fatalf("input started: %v", err)
	}
	start := time.Now()
	frameBytes := sr / 1000 * 2 * 20
	for off := 0; off < len(pcm); off += frameBytes {
		end := off + frameBytes
		if end > len(pcm) {
			end = len(pcm)
		}
		if err := rt.Send(voice.MsgAudioFrame{InputID: "in_live", Data: pcm[off:end]}); err != nil {
			t.Fatalf("audio frame: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	audioDur := time.Since(start)
	// 说话过程中就应该有 partial（先等一会，还没端点）。
	deadline := time.Now().Add(1200 * time.Millisecond)
	for len(out.partials()) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(out.partials()) == 0 {
		t.Fatalf("no streaming partial during speech (audio %v)", audioDur)
	}
	var speechPartials int
	for _, p := range out.partials() {
		if p != "" {
			speechPartials++
		}
	}
	if speechPartials < 2 {
		t.Fatalf("want >=2 partials while speaking, got %d: %v", speechPartials, out.partials())
	}

	if err := rt.Send(voice.MsgInputStopped{InputID: "in_live", Reason: "ptt"}); err != nil {
		t.Fatalf("input stopped: %v", err)
	}
	fin := waitEvent(t, out, "voice.transcript.final", 8*time.Second)
	gotFinal, _ := fin.Payload["text"].(string)
	if strings.TrimSpace(gotFinal) != strings.TrimSpace(wantWhole.Text) {
		t.Fatalf("final = %q, want whole ASR %q", gotFinal, wantWhole.Text)
	}

	// 说话中的 partial 必须 append-only（后一条以前一条为前缀）。
	seen := make([]string, 0, len(out.partials()))
	for _, ev := range out.snapshot() {
		if ev.Type == "voice.transcript.final" {
			break // 只看终点前的 partial
		}
		if ev.Type == "voice.transcript.partial" {
			if s, ok := ev.Payload["text"].(string); ok && s != "" {
				seen = append(seen, s)
			}
		}
	}
	for i := 1; i < len(seen); i++ {
		if !strings.HasPrefix(seen[i], seen[i-1]) {
			t.Fatalf("partial %d not append-only: %q -> %q (all: %v)", i, seen[i-1], seen[i], seen)
		}
	}
	t.Logf("audio=%v partials=%d last_partial=%q final=%q", audioDur, len(seen), seen[len(seen)-1], gotFinal)
}
