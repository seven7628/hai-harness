package speech_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events/integration"
	. "github.com/seven7628/hai-harness/speech"
	"github.com/seven7628/hai-harness/speech/tts"
)

type eventCollector struct {
	mu     sync.Mutex
	events []integration.Event
}

func (c *eventCollector) sink(ev integration.Event) {
	c.mu.Lock()
	c.events = append(c.events, ev)
	c.mu.Unlock()
}

func (c *eventCollector) snapshot() []integration.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]integration.Event, len(c.events))
	copy(out, c.events)
	return out
}

func (c *eventCollector) waitFor(t *testing.T, typ integration.Type, timeout time.Duration) integration.Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, ev := range c.snapshot() {
			if ev.Type == typ {
				return ev
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s; events=%v", typ, typesOf(c.snapshot()))
	return integration.Event{}
}

func (c *eventCollector) waitCount(t *testing.T, typ integration.Type, n int, timeout time.Duration) []integration.Event {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var out []integration.Event
		for _, ev := range c.snapshot() {
			if ev.Type == typ {
				out = append(out, ev)
			}
		}
		if len(out) >= n {
			return out
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %d x %s; events=%v", n, typ, typesOf(c.snapshot()))
	return nil
}

func typesOf(evs []integration.Event) []integration.Type {
	out := make([]integration.Type, len(evs))
	for i, e := range evs {
		out[i] = e.Type
	}
	return out
}

func testPolicy() SpeechPolicy {
	p := DefaultPolicy()
	p.Enabled = true
	p.FirstSegmentLength = 8
	p.MaxSegmentLength = 20
	p.MinSegmentLength = 2
	p.MaxWaitDuration = 40 * time.Millisecond
	p.RetryBackoff = time.Millisecond
	p.FirstAudioTimeout = 2 * time.Second
	p.SegmentTimeout = 3 * time.Second
	return p
}

func newTestRuntime(t *testing.T, provider TTSProvider, store AudioStore, policy SpeechPolicy, sink EventSink) *Runtime {
	t.Helper()
	if store == nil {
		st, err := NewLocalAudioStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		store = st
	}
	rt, err := NewRuntime(RuntimeConfig{
		AgentSessionID: "s1", Workspace: "/ws",
		Voice:  VoiceSpec{Provider: "fake", Model: "fake-1", VoiceID: "Cherry", Format: "wav", SampleRate: 24000, Channels: 1},
		Policy: policy, Provider: provider, Store: store, Sink: sink,
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rt.Close(ctx)
	})
	return rt
}

func publishText(rt *Runtime, responseID, text string, gen uint64) {
	now := time.Now()
	rt.PublishResponse(ResponseEvent{Type: ResponseStarted, SessionID: "s1", RunID: "r1", ResponseID: responseID, Generation: gen, Timestamp: now})
	rt.PublishResponse(ResponseEvent{Type: ResponseContentDelta, SessionID: "s1", RunID: "r1", ResponseID: responseID, Generation: gen, Sequence: 1, Content: text, Timestamp: now})
	rt.PublishResponse(ResponseEvent{Type: ResponseContentCompleted, SessionID: "s1", RunID: "r1", ResponseID: responseID, Generation: gen, Content: text, Timestamp: now})
	rt.PublishResponse(ResponseEvent{Type: ResponseCompleted, SessionID: "s1", RunID: "r1", ResponseID: responseID, Generation: gen, Timestamp: now})
}

type stallProvider struct{}

func (stallProvider) Name() string { return "stall" }
func (stallProvider) Capabilities() TTSCapabilities {
	return TTSCapabilities{Streaming: true, Formats: []string{"wav"}, SampleRates: []int{24000}}
}
func (stallProvider) Synthesize(context.Context, TTSSynthesizeRequest) (*TTSSynthesizeResult, error) {
	return &TTSSynthesizeResult{Audio: make([]byte, 100), Format: "wav", Duration: time.Second}, nil
}
func (stallProvider) Stream(ctx context.Context, _ TTSSynthesizeRequest) (TTSStream, error) {
	return &stallStream{ctx: ctx}, nil
}

type stallStream struct {
	ctx  context.Context
	sent bool
}

func (s *stallStream) Recv() (TTSStreamEvent, error) {
	if !s.sent {
		s.sent = true
		return TTSStreamEvent{AudioDelta: make([]byte, 100)}, nil
	}
	<-s.ctx.Done()
	return TTSStreamEvent{Err: s.ctx.Err()}, s.ctx.Err()
}
func (s *stallStream) Close() error { return nil }

func TestRuntimeStreamStallAfterFirstDeltaTimesOut(t *testing.T) {
	policy := testPolicy()
	policy.Streaming = true
	policy.RetryCount = 0
	policy.FirstAudioTimeout = 2 * time.Second
	policy.StreamStallTimeout = 40 * time.Millisecond
	policy.SegmentTimeout = 2 * time.Second
	col := &eventCollector{}
	rt := newTestRuntime(t, stallProvider{}, nil, policy, col.sink)
	publishText(rt, "resp_stall", "卡住的流。", 1)
	failed := col.waitFor(t, integration.TypeSpeechTaskFailed, 2*time.Second)
	p := failed.Payload.(integration.SpeechTaskFailed)
	if p.ErrorCode != string(ErrCodeTimeout) {
		t.Fatalf("stall error code = %q, want timeout (%+v)", p.ErrorCode, p)
	}
}

func TestRuntimeSuccessEmitsOrderedEventsAndStoresAudio(t *testing.T) {
	provider := tts.NewFakeProvider(tts.FakeConfig{FixedDuration: 300 * time.Millisecond})
	col := &eventCollector{}
	st, err := NewLocalAudioStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt := newTestRuntime(t, provider, st, testPolicy(), col.sink)
	publishText(rt, "resp_1", "第一句话。第二句话！", 1)

	done := col.waitFor(t, integration.TypeSpeechTaskCompleted, 3*time.Second)
	if _, ok := done.Payload.(integration.SpeechTaskCompleted); !ok {
		t.Fatalf("completed payload = %T", done.Payload)
	}
	ready := col.waitCount(t, integration.TypeSpeechSegmentReady, 2, time.Second)
	if ready[0].Sequence != 1 || ready[1].Sequence != 2 {
		t.Fatalf("ready sequence not ordered: %d, %d", ready[0].Sequence, ready[1].Sequence)
	}
	first := ready[0].Payload.(integration.SpeechSegmentReady)
	if first.AudioRef.Kind != "audio" || first.AudioRef.SHA256 == "" || first.DurationMs <= 0 {
		t.Fatalf("ready payload missing audio ref: %+v", first)
	}
	if _, err := st.Read(first.AudioRef); err != nil {
		t.Fatalf("audio not stored: %v", err)
	}
	// 事件顺序：task.created 在 segment.created 前，task.completed 在 ready 后。
	all := col.snapshot()
	idx := map[integration.Type]int{}
	for i, ev := range all {
		if _, ok := idx[ev.Type]; !ok {
			idx[ev.Type] = i
		}
	}
	if !(idx[integration.TypeSpeechTaskCreated] < idx[integration.TypeSpeechSegmentCreated] &&
		idx[integration.TypeSpeechSegmentCreated] < idx[integration.TypeSpeechSegmentReady] &&
		idx[integration.TypeSpeechSegmentReady] < idx[integration.TypeSpeechTaskCompleted]) {
		t.Fatalf("unexpected event order: %v", typesOf(all))
	}
	if provider.Calls() != 2 {
		t.Fatalf("provider calls = %d, want 2 segments", provider.Calls())
	}
}

func TestRuntimeRetriesOnlyBeforeAnyAudioBytes(t *testing.T) {
	// 1) 一次性合成：未产出字节前失败一次 → 重试成功（总调用 2）。
	provider := tts.NewFakeProvider(tts.FakeConfig{
		FixedDuration: 100 * time.Millisecond, FailTimes: 1, FailCode: ErrCodeUnavailable, FailRetryable: true,
	})
	col := &eventCollector{}
	rt := newTestRuntime(t, provider, nil, testPolicy(), col.sink)
	publishText(rt, "resp_retry", "重试测试。", 1)
	col.waitFor(t, integration.TypeSpeechTaskCompleted, 3*time.Second)
	if provider.Calls() != 2 {
		t.Fatalf("calls = %d, want 2 (one retry)", provider.Calls())
	}
	syn := col.waitCount(t, integration.TypeSpeechSegmentSynthesizing, 2, time.Second)
	if len(syn) != 2 {
		t.Fatalf("synthesizing events = %d, want 2 attempts", len(syn))
	}

	// 2) 流式：已经产出字节后失败 → 不自动重试（调用 1 次，任务失败）。
	p2 := tts.NewFakeProvider(tts.FakeConfig{
		Streaming: true, FixedDuration: 200 * time.Millisecond, FailAfterBytes: 64,
		FailCode: ErrCodeUnavailable, FailRetryable: true,
	})
	col2 := &eventCollector{}
	p := testPolicy()
	p.Streaming = true
	rt2 := newTestRuntime(t, p2, nil, p, col2.sink)
	publishText(rt2, "resp_stream_fail", "流式失败测试。", 1)
	col2.waitFor(t, integration.TypeSpeechTaskFailed, 3*time.Second)
	if p2.Calls() != 1 {
		t.Fatalf("stream calls = %d, want 1（已产出字节不得重试）", p2.Calls())
	}
	failed := col2.waitCount(t, integration.TypeSpeechSegmentFailed, 1, time.Second)
	if failed[0].Payload.(integration.SpeechSegmentFailed).ErrorCode == "" {
		t.Fatalf("failed segment missing error code: %+v", failed[0].Payload)
	}
}

func TestRuntimeCancelEmitsCancelledAndStops(t *testing.T) {
	provider := tts.NewFakeProvider(tts.FakeConfig{Delay: 2 * time.Second, FixedDuration: 100 * time.Millisecond})
	col := &eventCollector{}
	rt := newTestRuntime(t, provider, nil, testPolicy(), col.sink)
	publishText(rt, "resp_cancel", "取消测试。", 1)
	col.waitFor(t, integration.TypeSpeechSegmentSynthesizing, 2*time.Second)
	rt.CancelResponse("resp_cancel", "user_stop")
	col.waitFor(t, integration.TypeSpeechTaskCancelled, 2*time.Second)
	// 取消后不得再有 segment.ready。
	for _, ev := range col.snapshot() {
		if ev.Type == integration.TypeSpeechSegmentReady {
			t.Fatalf("取消后仍发布 ready: %+v", ev)
		}
	}
}
