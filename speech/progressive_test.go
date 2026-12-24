package speech_test

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events/integration"
	. "github.com/seven7628/hai-harness/speech"
)

// unitProvider 流式 provider：每次 Recv 交付一片「自包含 WAV」（真机 mlx_audio 的形态）。
type unitProvider struct {
	mu     sync.Mutex
	units  [][]byte
	delay  time.Duration
	calls  int
	closed bool
	off    int
}

func (p *unitProvider) Name() string { return "unit" }
func (p *unitProvider) Capabilities() TTSCapabilities {
	return TTSCapabilities{Streaming: true, Formats: []string{"wav"}, SampleRates: []int{24000}}
}
func (p *unitProvider) Synthesize(context.Context, TTSSynthesizeRequest) (*TTSSynthesizeResult, error) {
	return nil, NewError(ErrCodeUnsupported, "unit provider is streaming only", false, nil)
}
func (p *unitProvider) Stream(ctx context.Context, _ TTSSynthesizeRequest) (TTSStream, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	return &unitStream{p: p, ctx: ctx}, nil
}

type unitStream struct {
	p   *unitProvider
	ctx context.Context
}

func (s *unitStream) Recv() (TTSStreamEvent, error) {
	if s.p.delay > 0 {
		select {
		case <-time.After(s.p.delay):
		case <-s.ctx.Done():
			return TTSStreamEvent{Err: s.ctx.Err()}, s.ctx.Err()
		}
	}
	s.p.mu.Lock()
	defer s.p.mu.Unlock()
	if s.p.off >= len(s.p.units) {
		return TTSStreamEvent{IsFinal: true}, io.EOF
	}
	u := s.p.units[s.p.off]
	s.p.off++
	return TTSStreamEvent{AudioDelta: u, Standalone: true}, nil
}

func (s *unitStream) Close() error { return nil }

func silentWAV(samples int) []byte {
	return BuildWAV(make([]byte, samples*2), 24000, 1)
}

// TestRuntimeStreamsStandaloneUnitsProgressively：段内流式 —— 每片立刻落盘并发布
// speech.segment.audio（offset 递增），最后 segment.ready 的 AudioRef 是合并后的整段音频。
func TestRuntimeStreamsStandaloneUnitsProgressively(t *testing.T) {
	provider := &unitProvider{
		units: [][]byte{silentWAV(2400), silentWAV(4800), silentWAV(1200)}, // 100ms / 200ms / 50ms
		delay: 30 * time.Millisecond,
	}
	policy := testPolicy()
	policy.Streaming = true
	col := &eventCollector{}
	st, err := NewLocalAudioStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(t, provider, st, policy, col.sink)
	publishText(rt, "resp_units", "段内流式测试。", 1)

	parts := col.waitCount(t, integration.TypeSpeechSegmentAudio, 3, 3*time.Second)
	ready := col.waitFor(t, integration.TypeSpeechSegmentReady, 3*time.Second)

	// 分片事件必须早于 ready（先到先播，ready 只补总时长）。
	all := col.snapshot()
	firstPart, readyAt := -1, -1
	for i, ev := range all {
		switch ev.Type {
		case integration.TypeSpeechSegmentAudio:
			if firstPart < 0 {
				firstPart = i
			}
		case integration.TypeSpeechSegmentReady:
			readyAt = i
		}
	}
	if firstPart < 0 || readyAt < 0 || firstPart > readyAt {
		t.Fatalf("part events must precede segment.ready (firstPart=%d ready=%d)", firstPart, readyAt)
	}

	var offsets []int64
	var totalDur int64
	for i, ev := range parts {
		p := ev.Payload.(integration.SpeechSegmentAudio)
		if p.PartIndex != i {
			t.Fatalf("part %d has PartIndex %d", i, p.PartIndex)
		}
		if p.Sequence != 1 || p.SegmentID == "" {
			t.Fatalf("part %d missing segment identity: %+v", i, p)
		}
		if p.AudioRef.SHA256 == "" || p.AudioRef.Kind != "audio" {
			t.Fatalf("part %d missing audio ref: %+v", i, p.AudioRef)
		}
		if _, err := st.Read(p.AudioRef); err != nil {
			t.Fatalf("part %d audio not stored: %v", i, err)
		}
		offsets = append(offsets, p.OffsetMs)
		totalDur += p.DurationMs
	}
	if offsets[0] != 0 || offsets[1] <= offsets[0] || offsets[2] <= offsets[1] {
		t.Fatalf("offsets must be increasing: %v", offsets)
	}

	rp := ready.Payload.(integration.SpeechSegmentReady)
	if rp.DurationMs != totalDur {
		t.Fatalf("ready duration = %dms, want sum of parts %dms", rp.DurationMs, totalDur)
	}
	full, err := st.Read(rp.AudioRef)
	if err != nil {
		t.Fatalf("ready audio not stored: %v", err)
	}
	// 300ms + 200ms + 50ms = 350ms 的合并音频。
	got := len(full)
	want := 44 + (2400+4800+1200)*2
	if got != want {
		t.Fatalf("combined wav = %d bytes, want %d", got, want)
	}
	if string(full[0:4]) != "RIFF" {
		t.Fatalf("combined audio is not a wav")
	}
}

// TestRuntimeStreamTimeoutMidUnitsStillFails：分片到达后卡住 → 仍按 stall 超时失败（不静默收尾）。
func TestRuntimeStreamTimeoutMidUnitsStillFails(t *testing.T) {
	provider := &hangingUnitProvider{}
	policy := testPolicy()
	policy.Streaming = true
	policy.RetryCount = 0
	policy.StreamStallTimeout = 40 * time.Millisecond
	policy.FirstAudioTimeout = 2 * time.Second
	policy.SegmentTimeout = 2 * time.Second
	col := &eventCollector{}
	rt := newTestRuntime(t, provider, nil, policy, col.sink)
	publishText(rt, "resp_hang", "卡住测试。", 1)
	col.waitCount(t, integration.TypeSpeechSegmentAudio, 1, 2*time.Second)
	failed := col.waitFor(t, integration.TypeSpeechTaskFailed, 3*time.Second)
	if code := failed.Payload.(integration.SpeechTaskFailed).ErrorCode; code != string(ErrCodeTimeout) {
		t.Fatalf("error code = %q, want timeout", code)
	}
}

type hangingUnitProvider struct{ sent bool }

func (h *hangingUnitProvider) Name() string { return "hanging" }
func (h *hangingUnitProvider) Capabilities() TTSCapabilities {
	return TTSCapabilities{Streaming: true, Formats: []string{"wav"}, SampleRates: []int{24000}}
}
func (h *hangingUnitProvider) Synthesize(context.Context, TTSSynthesizeRequest) (*TTSSynthesizeResult, error) {
	return nil, NewError(ErrCodeUnsupported, "streaming only", false, nil)
}
func (h *hangingUnitProvider) Stream(ctx context.Context, _ TTSSynthesizeRequest) (TTSStream, error) {
	return &hangingUnitStream{p: h, ctx: ctx}, nil
}

type hangingUnitStream struct {
	p   *hangingUnitProvider
	ctx context.Context
}

func (s *hangingUnitStream) Recv() (TTSStreamEvent, error) {
	if !s.p.sent {
		s.p.sent = true
		return TTSStreamEvent{AudioDelta: silentWAV(2400), Standalone: true}, nil
	}
	<-s.ctx.Done()
	return TTSStreamEvent{Err: s.ctx.Err()}, s.ctx.Err()
}
func (s *hangingUnitStream) Close() error { return nil }
