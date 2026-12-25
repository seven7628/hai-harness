package voice

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events/integration"
)

// ─────────────────────────────── fakes ───────────────────────────────

type fakeAgent struct {
	mu        sync.Mutex
	submits   []SubmitTurnRequest
	reports   []SubmitBackgroundReportRequest
	cancels   []CancelRunRequest
	contexts  []ContextNote
	submitRes SubmitTurnResult
	submitErr error
	// reportResFn 按第 N 次调用（1 起）覆盖 SubmitBackgroundReport 结果（瞬态 busy 重试用例）。
	reportResFn func(call int, req SubmitBackgroundReportRequest) (SubmitTurnResult, error)
	// submitResFn 按第 N 次调用（1 起）覆盖 SubmitTurn 结果（会话忙退避重试用例）。
	submitResFn func(call int, req SubmitTurnRequest) (SubmitTurnResult, error)
}

func (f *fakeAgent) SubmitBackgroundReport(_ context.Context, req SubmitBackgroundReportRequest) (SubmitTurnResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reports = append(f.reports, req)
	if f.reportResFn != nil {
		return f.reportResFn(len(f.reports), req)
	}
	if f.submitErr != nil {
		return SubmitTurnResult{}, f.submitErr
	}
	res := f.submitRes
	if res.Status == "" {
		res.Status = SubmitAccepted
		if res.RunID == "" {
			res.RunID = "run_bg_1"
		}
	}
	return res, nil
}

func (f *fakeAgent) reportsSnapshot() []SubmitBackgroundReportRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SubmitBackgroundReportRequest(nil), f.reports...)
}

func (f *fakeAgent) SubmitTurn(_ context.Context, req SubmitTurnRequest) (SubmitTurnResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.submits = append(f.submits, req)
	if f.submitResFn != nil {
		return f.submitResFn(len(f.submits), req)
	}
	if f.submitErr != nil {
		return SubmitTurnResult{}, f.submitErr
	}
	res := f.submitRes
	if res.Status == "" {
		res.Status = SubmitAccepted
		res.RunID = "run_1"
	}
	return res, nil
}

func (f *fakeAgent) CancelRun(_ context.Context, req CancelRunRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancels = append(f.cancels, req)
	return nil
}

func (f *fakeAgent) InjectContext(_ context.Context, note ContextNote) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.contexts = append(f.contexts, note)
	return nil
}

func (f *fakeAgent) submitsSnapshot() []SubmitTurnRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]SubmitTurnRequest(nil), f.submits...)
}

func (f *fakeAgent) cancelsSnapshot() []CancelRunRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]CancelRunRequest(nil), f.cancels...)
}

type fakeSpeech struct {
	mu        sync.Mutex
	published []AgentResponseEvent
	cancelled []string
	cancelAll []string
	audio     []byte
	readErr   error
	readCalls int
}

func (f *fakeSpeech) PublishResponse(ev AgentResponseEvent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.published = append(f.published, ev)
}

func (f *fakeSpeech) CancelResponse(responseID, reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, responseID+":"+reason)
}

func (f *fakeSpeech) CancelAll(reason string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelAll = append(f.cancelAll, reason)
}

func (f *fakeSpeech) ReadAudio(_ context.Context, _ core.MediaRef) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readCalls++
	if f.readErr != nil {
		return nil, f.readErr
	}
	if len(f.audio) == 0 {
		return []byte("RIFFFAKE"), nil
	}
	return append([]byte(nil), f.audio...), nil
}

func (f *fakeSpeech) readCallsSnapshot() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.readCalls
}

func (f *fakeSpeech) setReadErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readErr = err
}

func (f *fakeSpeech) publishedSnapshot() []AgentResponseEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]AgentResponseEvent(nil), f.published...)
}

type fakeOut struct {
	mu     sync.Mutex
	events []ControlEvent
	audio  []AudioFrame
}

func (o *fakeOut) EmitControl(ev ControlEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, ev)
}

func (o *fakeOut) EmitAudio(frame AudioFrame) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	frame.Data = append([]byte(nil), frame.Data...)
	o.audio = append(o.audio, frame)
	return nil
}

func (o *fakeOut) eventsSnapshot() []ControlEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]ControlEvent(nil), o.events...)
}

func (o *fakeOut) audioSnapshot() []AudioFrame {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]AudioFrame(nil), o.audio...)
}

func (o *fakeOut) waitControl(t *testing.T, typ string, timeout time.Duration) ControlEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, ev := range o.eventsSnapshot() {
			if ev.Type == typ {
				return ev
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for control %q; got %v", typ, controlTypes(o.eventsSnapshot()))
	return ControlEvent{}
}

func (o *fakeOut) waitControlAfter(t *testing.T, typ string, after int, timeout time.Duration) ControlEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		evs := o.eventsSnapshot()
		for i := after; i < len(evs); i++ {
			if evs[i].Type == typ {
				return evs[i]
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for control %q after %d; got %v", typ, after, controlTypes(o.eventsSnapshot()))
	return ControlEvent{}
}

func (o *fakeOut) waitAudio(t *testing.T, n int, timeout time.Duration) []AudioFrame {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		audio := o.audioSnapshot()
		if len(audio) >= n {
			return audio
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %d audio frames, got %d", n, len(o.audioSnapshot()))
	return nil
}

func controlTypes(evs []ControlEvent) []string {
	out := make([]string, len(evs))
	for i, ev := range evs {
		out[i] = ev.Type
	}
	return out
}

type fakeStore struct {
	mu      sync.Mutex
	records []PersistedRecord
}

func (s *fakeStore) Append(_ context.Context, _ string, rec PersistedRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, rec)
	return nil
}

func (s *fakeStore) Load(_ context.Context, _ string) ([]PersistedRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]PersistedRecord(nil), s.records...), nil
}

func (s *fakeStore) Close() error { return nil }

func (s *fakeStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.records)
}

// testASR is a local fake ASR provider (avoid importing voice/asr from the
// voice package tests, which would create an import cycle).
type testASRScript struct {
	Text string
	Err  error
}

type testASR struct {
	mu          sync.Mutex
	defaultText string
	queue       []testASRScript
	calls       int
	requests    []ASRRequest
}

func newFakeASR(text string) *testASR { return &testASR{defaultText: text} }

func scriptedError(err error) testASRScript  { return testASRScript{Err: err} }
func scriptedText(text string) testASRScript { return testASRScript{Text: text} }

func (f *testASR) Enqueue(scripts ...testASRScript) *testASR {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, scripts...)
	return f
}

func (f *testASR) Name() string                  { return "test-asr" }
func (f *testASR) Capabilities() ASRCapabilities { return ASRCapabilities{MaxAudioMs: 300000} }

func (f *testASR) Transcribe(ctx context.Context, req ASRRequest) (ASRResult, error) {
	f.mu.Lock()
	f.calls++
	f.requests = append(f.requests, req)
	var sc *testASRScript
	if len(f.queue) > 0 {
		v := f.queue[0]
		f.queue = f.queue[1:]
		sc = &v
	}
	def := f.defaultText
	f.mu.Unlock()
	select {
	case <-ctx.Done():
		return ASRResult{}, ctx.Err()
	default:
	}
	if sc != nil {
		if sc.Err != nil {
			return ASRResult{}, sc.Err
		}
		return ASRResult{Text: sc.Text, Language: "zh-CN"}, nil
	}
	if len(req.PCM) == 0 {
		return ASRResult{}, nil
	}
	return ASRResult{Text: def, Language: "zh-CN"}, nil
}

func (f *testASR) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *testASR) Requests() []ASRRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ASRRequest(nil), f.requests...)
}

// ─────────────────────────────── helpers ───────────────────────────────

func newTestRuntime(t *testing.T, asr ASRProvider, opts ...func(*SessionConfig)) (*Runtime, *fakeAgent, *fakeSpeech, *fakeOut, *fakeStore) {
	t.Helper()
	agent := &fakeAgent{}
	speech := &fakeSpeech{}
	out := &fakeOut{}
	store := &fakeStore{}
	cfg := SessionConfig{
		VoiceSessionID: "vs_1",
		Workspace:      "/tmp/ws",
		AgentSessionID: "sess_1",
		Mode:           "realtime_voice",
		// 测试喂的是 440Hz 正弦（pcmFrame），只有能量判据会当语音；Silero 判据的用例
		// 在 vad_silero_test.go（合成语音 / 噪声）与 vad_fixture_test.go（真实录音）。
		Endpointing: EndpointingConfig{
			Vad:     VadEnergy,
			FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 200, SilenceMs: 600,
			MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100,
		},
		InstanceEpoch: 7,
		SealWindow:    60 * time.Millisecond,
		ResumeGrace:   200 * time.Millisecond,
		ASRTimeout:    2 * time.Second,
	}
	for _, fn := range opts {
		fn(&cfg)
	}
	rt, err := NewRuntime(cfg, agent, speech, out, store, asr)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rt.Close(ctx)
	})
	return rt, agent, speech, out, store
}

func sendInput(t *testing.T, rt *Runtime, inputID string) {
	t.Helper()
	if err := rt.Send(MsgInputStarted{InputID: inputID, Format: AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}}); err != nil {
		t.Fatalf("Send input started: %v", err)
	}
}

func sendSpeechAndStop(t *testing.T, rt *Runtime, inputID string, frames int) {
	t.Helper()
	sendInput(t, rt, inputID)
	for i := 0; i < frames; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: inputID, Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
	}
	if err := rt.Send(MsgInputStopped{InputID: inputID, Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
}

func waitSnapshot(t *testing.T, rt *Runtime, pred func(*SessionSnapshot) bool, timeout time.Duration) *SessionSnapshot {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var last *SessionSnapshot
	for time.Now().Before(deadline) {
		snap, err := rt.Snapshot(context.Background())
		if err == nil && snap != nil {
			last = snap
			if pred(snap) {
				return snap
			}
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for snapshot condition; last=%+v", last)
	return nil
}

func speechEvent(t *testing.T, taskID, segmentID, responseID string, generation uint64, seq uint64, payload integration.Payload, ts time.Time) integration.Event {
	t.Helper()
	var typ integration.Type
	switch payload.(type) {
	case integration.SpeechTaskCreated:
		typ = integration.TypeSpeechTaskCreated
	case integration.SpeechTaskStarted:
		typ = integration.TypeSpeechTaskStarted
	case integration.SpeechSegmentCreated:
		typ = integration.TypeSpeechSegmentCreated
	case integration.SpeechSegmentSynthesizing:
		typ = integration.TypeSpeechSegmentSynthesizing
	case integration.SpeechSegmentAudio:
		typ = integration.TypeSpeechSegmentAudio
	case integration.SpeechSegmentReady:
		typ = integration.TypeSpeechSegmentReady
	case integration.SpeechSegmentFailed:
		typ = integration.TypeSpeechSegmentFailed
	case integration.SpeechSegmentCancelled:
		typ = integration.TypeSpeechSegmentCancelled
	case integration.SpeechTaskCompleted:
		typ = integration.TypeSpeechTaskCompleted
	case integration.SpeechTaskPartialCompleted:
		typ = integration.TypeSpeechTaskPartialCompleted
	case integration.SpeechTaskFailed:
		typ = integration.TypeSpeechTaskFailed
	case integration.SpeechTaskCancelled:
		typ = integration.TypeSpeechTaskCancelled
	default:
		t.Fatalf("unknown payload type %T", payload)
	}
	ev := integration.Event{Envelope: integration.Envelope{Type: typ, SegmentID: segmentID}, Payload: payload}
	ev = integration.SpeechEnvelope(ev, taskID, "sess_1", "run_1", responseID, generation, seq, ts)
	if err := ev.Validate(); err != nil {
		t.Fatalf("bad integration event: %v", err)
	}
	return ev
}

func setupActiveResponse(t *testing.T, rt *Runtime, out *fakeOut, agent *fakeAgent, speech *fakeSpeech) (turnID, responseID string) {
	t.Helper()
	sendSpeechAndStop(t, rt, "in_1", 12)
	out.waitControl(t, "voice.turn.committed", 2*time.Second)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		for _, tn := range s.Turns {
			if tn.Status == TurnProcessing {
				return true
			}
		}
		return false
	}, 2*time.Second)
	snap, _ := rt.Snapshot(context.Background())
	for _, tn := range snap.Turns {
		if tn.InputID == "in_1" {
			turnID = tn.ID
		}
	}
	if turnID == "" {
		t.Fatal("turn not found")
	}
	// Agent binds and starts a response.
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseStartedEv, TurnID: turnID, RunID: "run_1", ResponseID: "resp_1", Model: "test-model"}})
	ev := out.waitControl(t, "voice.response.started", 2*time.Second)
	responseID = ev.Payload["response_id"].(string)
	return turnID, responseID
}

func sendReadyChunk(t *testing.T, rt *Runtime, taskID, segmentID, responseID string, generation, seq uint64, text string, durationMs int64) {
	t.Helper()
	now := time.Now()
	ref, err := core.NewAudioRef(strings.Repeat("c", 64), "audio/wav", int64(len("RIFFFAKE")), durationMs, "audio/wav")
	if err != nil {
		t.Fatal(err)
	}
	_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, taskID, "", responseID, generation, 0, integration.SpeechTaskCreated{
		ResponseID: responseID, Generation: generation,
		Voice:  integration.VoiceSpecDTO{Provider: "fake", Model: "fake-tts", VoiceID: "v1"},
		Policy: integration.SpeechPolicyDTO{FirstSegmentLength: 24, MaxWaitMs: 300, MaxConcurrent: 2, RetryCount: 1},
	}, now)})
	_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, taskID, segmentID, responseID, generation, seq, integration.SpeechSegmentCreated{
		SegmentID: segmentID, Sequence: seq, Text: text, NormalizedText: text,
	}, now)})
	_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, taskID, segmentID, responseID, generation, seq, integration.SpeechSegmentReady{
		SegmentID: segmentID, Sequence: seq, Text: text, NormalizedText: text,
		AudioRef: ref, AudioFormat: integration.AudioFormat{Codec: "wav"}, DurationMs: durationMs,
	}, now)})
}

func sendTaskCompleted(t *testing.T, rt *Runtime, taskID, responseID string, generation uint64, ts time.Time) {
	t.Helper()
	_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, taskID, "", responseID, generation, 0, integration.SpeechTaskCompleted{}, ts)})
}

// ─────────────────────────────── tests ───────────────────────────────

func TestActorPTTLoopMockASRAndSpeech(t *testing.T) {
	asr := newFakeASR("你好世界。")
	rt, agent, speech, out, store := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)

	turnID, responseID := setupActiveResponse(t, rt, out, agent, speech)
	if len(agent.submitsSnapshot()) != 1 || agent.submitsSnapshot()[0].Text != "你好世界。" {
		t.Fatalf("submit = %+v", agent.submitsSnapshot())
	}
	if len(asr.Requests()) != 1 || len(asr.Requests()[0].PCM) == 0 {
		t.Fatalf("ASR requests = %+v", asr.Requests())
	}
	out.waitControl(t, "voice.transcript.final", time.Second)

	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "你好世界。"}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "你好世界。", Complete: true}})
	if len(speech.publishedSnapshot()) == 0 {
		t.Fatal("speech bridge received no response events")
	}

	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "你好世界。", 1000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	audio := out.waitAudio(t, 1, 2*time.Second)
	if string(audio[0].Data) != "RIFFFAKE" || audio[0].Generation != 1 || audio[0].ChunkSeq != 1 {
		t.Fatalf("audio frame = %+v", audio[0])
	}
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())

	// Client playback facts: started -> progress -> completed.
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "progress", PlayedMs: 400, AudioPositionMs: 400, PlaybackEpoch: 1}})
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "completed", PlayedMs: 1000, AudioPositionMs: 1000, PlaybackEpoch: 1}})
	out.waitControl(t, "voice.response.ended", 2*time.Second)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentRunEndedEv, TurnID: turnID, RunID: "run_1", Status: "completed"}})
	done := out.waitControl(t, "voice.turn.completed", 2*time.Second)
	if done.Payload["status"] != "completed" {
		t.Fatalf("turn completed payload = %+v", done.Payload)
	}

	snap, err := rt.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	lr := snap.Ledger.Response(responseID)
	if lr == nil {
		t.Fatal("ledger response missing")
	}
	if lr.Playback != PlaybackCompleted || lr.ConfirmedText != "你好世界。" || lr.ConfirmedPositionMs != 1000 {
		t.Fatalf("ledger = %+v", lr)
	}
	if store.count() == 0 {
		t.Fatal("expected persisted records")
	}
}

func TestActorStopInterruptsAndSeals(t *testing.T) {
	asr := newFakeASR("讲个长故事。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	turnID, responseID := setupActiveResponse(t, rt, out, agent, speech)

	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "讲个长故事。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "progress", PlayedMs: 800, AudioPositionMs: 800, PlaybackEpoch: 1}})
	// Wait until progress is applied before stopping.
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.ConfirmedPositionMs == 800
	}, 2*time.Second)

	_ = rt.Send(MsgStop{Reason: InterruptUserStop})
	intr := out.waitControl(t, "voice.response.interrupted", 2*time.Second)
	if intr.Payload["reason"] != string(InterruptUserStop) || intr.Payload["stop_playback"] != true || intr.Payload["settlement_pending"] != true {
		t.Fatalf("interrupted payload = %+v", intr.Payload)
	}
	if intr.Payload["confirmed_position_ms"].(int64) != 800 {
		t.Fatalf("confirmed_position_ms = %v, want 800", intr.Payload["confirmed_position_ms"])
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(agent.cancelsSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if len(agent.cancelsSnapshot()) != 1 || agent.cancelsSnapshot()[0].Reason != InterruptUserStop {
		t.Fatalf("cancel calls = %+v", agent.cancelsSnapshot())
	}
	speech.mu.Lock()
	cancelled := append([]string(nil), speech.cancelled...)
	speech.mu.Unlock()
	if len(cancelled) != 1 || !strings.HasPrefix(cancelled[0], responseID+":") {
		t.Fatalf("speech cancel = %v", cancelled)
	}

	// Old generation settlement receipt inside seal window.
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "interrupted", PlayedMs: 800, AudioPositionMs: 800, PlaybackEpoch: 1, Reason: "user_stop"}})
	out.waitControl(t, "voice.response.ended", 2*time.Second)
	snap, _ := rt.Snapshot(context.Background())
	lr := snap.Ledger.Response(responseID)
	if !lr.Sealed || lr.SettlementUncertain {
		t.Fatalf("ledger should be sealed and settled: %+v", lr)
	}
	if lr.Interrupted == nil || !lr.Interrupted.Settled {
		t.Fatalf("interrupt not settled: %+v", lr.Interrupted)
	}
	// Session generation must be fenced above the old response generation.
	if snap.Generation <= 1 {
		t.Fatalf("generation fence not bumped: %d", snap.Generation)
	}
	_ = turnID
}

func TestActorSealTimeoutMarksUncertain(t *testing.T) {
	asr := newFakeASR("长故事。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) { c.SealWindow = 30 * time.Millisecond })
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "长故事。", 2000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgStop{Reason: InterruptUserStop})
	out.waitControl(t, "voice.response.interrupted", 2*time.Second)
	ended := out.waitControl(t, "voice.response.ended", 2*time.Second)
	if ended.Payload["settlement_uncertain"] != true {
		t.Fatalf("ended payload = %+v, want settlement_uncertain", ended.Payload)
	}
	snap, _ := rt.Snapshot(context.Background())
	lr := snap.Ledger.Response(responseID)
	if !lr.Sealed || !lr.SettlementUncertain {
		t.Fatalf("ledger should be sealed uncertain: %+v", lr)
	}
}

func TestActorInterruptSealWindowWaitsForReceipt(t *testing.T) {
	asr := newFakeASR("讲个长故事。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) { c.SealWindow = 120 * time.Millisecond })
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "讲个长故事。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "progress", PlayedMs: 500, AudioPositionMs: 500, PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.ConfirmedPositionMs == 500
	}, 2*time.Second)

	_ = rt.Send(MsgStop{Reason: InterruptUserStop})
	out.waitControl(t, "voice.response.interrupted", 2*time.Second)
	// In-process speech cancel echo must NOT seal the response: the seal window
	// is reserved for the client's old-generation settlement receipt.
	_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, "task_1", "", responseID, 1, 0, integration.SpeechTaskCancelled{Reason: "user_stop"}, time.Now())})
	time.Sleep(15 * time.Millisecond)
	snap, _ := rt.Snapshot(context.Background())
	lr := snap.Ledger.Response(responseID)
	if lr == nil || lr.Sealed {
		t.Fatalf("speech cancel must not seal before receipt/window: %+v", lr)
	}
	// Receipt inside the window settles and seals.
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "interrupted", PlayedMs: 700, AudioPositionMs: 700, PlaybackEpoch: 1, Reason: "user_stop"}})
	out.waitControl(t, "voice.response.ended", 2*time.Second)
	snap, _ = rt.Snapshot(context.Background())
	lr = snap.Ledger.Response(responseID)
	if !lr.Sealed || lr.SettlementUncertain || lr.ConfirmedPositionMs != 700 {
		t.Fatalf("receipt should settle and seal: %+v", lr)
	}
}

func TestActorSuspendRequeuesUnackedAndResumeDelivers(t *testing.T) {
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "你好。", 1000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	snap, _ := rt.Snapshot(context.Background())
	gen := snap.Generation
	// Suspend before the client acks: unacked delivered chunk is requeued.
	_ = rt.Send(MsgSuspend{Reason: "ws_closed", ConnEpoch: 1})
	out.waitControl(t, "voice.session.suspended", time.Second)
	snap, _ = rt.Snapshot(context.Background())
	lr := snap.Ledger.Response(responseID)
	if lr == nil || len(lr.Chunks) == 0 {
		t.Fatal("ledger missing")
	}
	if lr.Chunks[0].Delivered || lr.Chunks[0].Status != ChunkReady {
		t.Fatalf("unacked chunk should be requeued: %+v", lr.Chunks[0])
	}
	_ = rt.Send(MsgResume{InstanceEpoch: 7, CurrentGeneration: gen, ActiveResponseID: responseID, ConnEpoch: 2})
	out.waitControl(t, "voice.session.resumed", time.Second)
	out.waitAudio(t, 2, 2*time.Second)
}

func TestActorStaleSuspendAfterResumeIgnored(t *testing.T) {
	rt, _, _, out, _ := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	_ = rt.Send(MsgResume{InstanceEpoch: 7, CurrentGeneration: 0, ActiveResponseID: "", ConnEpoch: 2})
	out.waitControl(t, "voice.session.resumed", time.Second)
	_ = rt.Send(MsgSuspend{Reason: "ws_closed", ConnEpoch: 1})
	time.Sleep(20 * time.Millisecond)
	snap, _ := rt.Snapshot(context.Background())
	if snap.Status == SessionSuspended {
		t.Fatalf("stale suspend (epoch 1) after resume (epoch 2) must be ignored: %s", snap.Status)
	}
}

func TestActorTooShortUtteranceCancelsTurn(t *testing.T) {
	asr := newFakeASR("不会调用")
	rt, agent, _, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_short")
	// 3 loud frames (60ms) < MinSpeechMs (200ms), then enough silence to endpoint.
	for i := 0; i < 3; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_short", Data: loudFrames(1)})
	}
	for i := 0; i < 32; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_short", Data: silenceFrames(1)})
	}
	cancelled := out.waitControl(t, "voice.turn.cancelled", 2*time.Second)
	if cancelled.Payload["reason"] != "too_short" {
		t.Fatalf("too-short turn reason = %v", cancelled.Payload["reason"])
	}
	if asr.Calls() != 0 || len(agent.submitsSnapshot()) != 0 {
		t.Fatal("too-short utterance must not call ASR/submit")
	}
}

// TooShort 端点也必须发 voice.speech.ended：客户端靠它结束当前输入段并在 ready 后
// 重新开新 input；缺了它浏览器仍往旧 input 发帧，服务端 inputEndpointDone 后全丢 →
// 连接还在但麦克风永久失聪（2026-12 真实语音 corner case）。
func TestTooShortEndpointEmitsSpeechEnded(t *testing.T) {
	rt, _, _, out, _ := newTestRuntime(t, newFakeASR("不会调用"))
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_ts")
	for i := 0; i < 3; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_ts", Data: loudFrames(1)})
	}
	for i := 0; i < 32; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_ts", Data: silenceFrames1()})
	}
	ended := out.waitControl(t, "voice.speech.ended", 2*time.Second)
	if got := ended.Payload["input_id"]; got != "in_ts" {
		t.Fatalf("speech.ended input_id = %v, want in_ts", got)
	}
	cancelled := out.waitControl(t, "voice.turn.cancelled", 2*time.Second)
	if got := cancelled.Payload["reason"]; got != "too_short" {
		t.Fatalf("cancel reason = %v, want too_short", got)
	}
	// 客户端按 speech.ended 结束旧 input 并开新 input；新 input 必须正常收音（未失聪）。
	_ = rt.Send(MsgInputStopped{InputID: "in_ts", Reason: "endpoint"})
	sendSpeechAndStop(t, rt, "in_ts2", 20)
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
}

func TestActorASRFailuresAndNoSpeech(t *testing.T) {
	t.Run("asr error", func(t *testing.T) {
		asr := newFakeASR("")
		asr.Enqueue(scriptedError(errors.New("boom")))
		rt, agent, _, out, _ := newTestRuntime(t, asr)
		out.waitControl(t, "voice.session.ready", time.Second)
		sendSpeechAndStop(t, rt, "in_err", 12)
		failed := out.waitControl(t, "voice.turn.failed", 2*time.Second)
		if failed.Payload["reason"] != "asr_error" {
			t.Fatalf("failed payload = %+v", failed.Payload)
		}
		if len(agent.submitsSnapshot()) != 0 {
			t.Fatal("ASR failure must not submit")
		}
	})
	t.Run("empty transcript", func(t *testing.T) {
		asr := newFakeASR("")
		asr.Enqueue(scriptedText("   "))
		rt, agent, _, out, _ := newTestRuntime(t, asr)
		out.waitControl(t, "voice.session.ready", time.Second)
		sendSpeechAndStop(t, rt, "in_empty", 12)
		cancelled := out.waitControl(t, "voice.turn.cancelled", 2*time.Second)
		if cancelled.Payload["reason"] != "no_speech" {
			t.Fatalf("cancelled payload = %+v", cancelled.Payload)
		}
		if len(agent.submitsSnapshot()) != 0 {
			t.Fatal("empty transcript must not submit")
		}
	})
	t.Run("silent input", func(t *testing.T) {
		asr := newFakeASR("不会调用")
		rt, agent, _, out, _ := newTestRuntime(t, asr)
		out.waitControl(t, "voice.session.ready", time.Second)
		sendInput(t, rt, "in_silent")
		for i := 0; i < 10; i++ {
			_ = rt.Send(MsgAudioFrame{InputID: "in_silent", Data: silenceFrames(1)})
		}
		_ = rt.Send(MsgInputStopped{InputID: "in_silent", Reason: "ptt"})
		cancelled := out.waitControl(t, "voice.turn.cancelled", 2*time.Second)
		if cancelled.Payload["reason"] != "no_speech" {
			t.Fatalf("cancelled payload = %+v", cancelled.Payload)
		}
		if asr.Calls() != 0 {
			t.Fatalf("silent input must not call ASR, calls=%d", asr.Calls())
		}
		if len(agent.submitsSnapshot()) != 0 {
			t.Fatal("silent input must not submit")
		}
	})
}

func TestActorInputCancelledNoASR(t *testing.T) {
	asr := newFakeASR("不应调用")
	rt, agent, _, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_cancel")
	for i := 0; i < 10; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_cancel", Data: loudFrames(1)})
	}
	out.waitControl(t, "voice.speech.started", time.Second)
	if err := rt.Send(MsgInputCancelled{InputID: "in_cancel", Reason: "mute"}); err != nil {
		t.Fatalf("Send cancelled: %v", err)
	}
	ev := out.waitControl(t, "voice.input.cancelled", time.Second)
	if ev.Payload["input_id"] != "in_cancel" || ev.Payload["reason"] != "mute" {
		t.Fatalf("input.cancelled payload = %+v", ev.Payload)
	}
	turnCancelled := out.waitControl(t, "voice.turn.cancelled", time.Second)
	if turnCancelled.Payload["reason"] != "cancelled" {
		t.Fatalf("turn.cancelled payload = %+v", turnCancelled.Payload)
	}
	time.Sleep(30 * time.Millisecond)
	if asr.Calls() != 0 {
		t.Fatalf("cancelled input must not call ASR, calls=%d", asr.Calls())
	}
	if len(agent.submitsSnapshot()) != 0 {
		t.Fatal("cancelled input must not submit")
	}
	// A new input after cancel must work normally.
	sendSpeechAndStop(t, rt, "in_after_cancel", 12)
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if asr.Calls() != 1 {
		t.Fatalf("new input after cancel should call ASR once, calls=%d", asr.Calls())
	}
}

func TestActorResumeAndResync(t *testing.T) {
	rt, _, _, out, _ := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_activate")
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool { return s.Status == SessionActive }, time.Second)
	_ = rt.Send(MsgSuspend{Reason: "ws_closed"})
	out.waitControl(t, "voice.session.suspended", time.Second)

	_ = rt.Send(MsgResume{InstanceEpoch: 999, LastServerSequence: 3, CurrentGeneration: 0})
	bad := out.waitControl(t, "voice.session.resync_required", time.Second)
	if bad.Payload["reason"] != "server_restart" {
		t.Fatalf("resync reason = %v", bad.Payload["reason"])
	}

	_ = rt.Send(MsgResume{InstanceEpoch: 7, LastServerSequence: 3, CurrentGeneration: 0})
	good := out.waitControl(t, "voice.session.resumed", time.Second)
	if good.Payload["last_server_sequence"].(int64) != 3 {
		t.Fatalf("resumed payload = %+v", good.Payload)
	}
	if _, ok := good.Payload["snapshot"].(*SessionSnapshot); !ok {
		t.Fatalf("resumed snapshot missing: %T", good.Payload["snapshot"])
	}

	before := len(out.eventsSnapshot())
	_ = rt.Send(MsgResume{InstanceEpoch: 7, LastServerSequence: 3, CurrentGeneration: 99})
	gm := out.waitControlAfter(t, "voice.session.resync_required", before, time.Second)
	if gm.Payload["reason"] != "generation_mismatch" {
		t.Fatalf("generation resync reason = %v", gm.Payload["reason"])
	}
}

func TestActorHalfDuplexIgnoresMicDuringPlayback(t *testing.T) {
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "你好。", 2000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	// Half-duplex: new microphone input during active output must not create a turn.
	before := len(agent.submitsSnapshot())
	sendSpeechAndStop(t, rt, "in_while_playing", 12)
	time.Sleep(100 * time.Millisecond)
	if len(agent.submitsSnapshot()) != before {
		t.Fatalf("half-duplex must ignore mic during playback")
	}
	snap, _ := rt.Snapshot(context.Background())
	for _, tn := range snap.Turns {
		if tn.InputID == "in_while_playing" {
			t.Fatalf("unexpected turn created during playback: %+v", tn)
		}
	}
}

func TestActorCloseReleasesAndPersists(t *testing.T) {
	rt, _, speech, out, store := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := rt.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}
	closed := out.waitControl(t, "voice.session.closed", time.Second)
	if closed.Payload["reason"] != "host_close" {
		t.Fatalf("closed reason = %v", closed.Payload["reason"])
	}
	if len(speech.cancelAll) == 0 {
		t.Fatal("speech.CancelAll not called")
	}
	if store.count() == 0 {
		t.Fatal("no persisted records")
	}
}
func TestActorStopDuringThinkingCancelsTurn(t *testing.T) {
	rt, agent, _, out, _ := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	sendSpeechAndStop(t, rt, "in_think", 12)
	out.waitControl(t, "voice.turn.committed", 2*time.Second)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		for _, tn := range s.Turns {
			if tn.Status == TurnProcessing {
				return true
			}
		}
		return false
	}, 2*time.Second)
	_ = rt.Send(MsgStop{Reason: InterruptUserStop})
	out.waitControl(t, "voice.turn.completed", 2*time.Second)
	deadline := time.Now().Add(2 * time.Second)
	for len(agent.cancelsSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if len(agent.cancelsSnapshot()) != 1 {
		t.Fatalf("cancel calls = %+v", agent.cancelsSnapshot())
	}
	snap, _ := rt.Snapshot(context.Background())
	for _, tn := range snap.Turns {
		if tn.InputID == "in_think" && tn.Status != TurnInterrupted {
			t.Fatalf("turn status = %s, want interrupted", tn.Status)
		}
	}
}
func TestActorEmitsLatencyTraceOnFirstAudio(t *testing.T) {
	asr := newFakeASR("你好世界。")
	rt, agent, speech, out, store := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	turnID, responseID := setupActiveResponse(t, rt, out, agent, speech)

	now := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "你好世界。", Sequence: 1, Timestamp: now}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "你好世界。", Complete: true, Timestamp: now.Add(5 * time.Millisecond)}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "你好世界。", 1000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)

	var lat *TurnLatency
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, ev := range out.eventsSnapshot() {
			if ev.Type != "voice.latency" {
				continue
			}
			if tr, ok := ev.Payload["latency"].(*TurnLatency); ok && tr != nil && tr.Status == "first_audio" {
				lat = tr
			}
		}
		if lat != nil {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if lat == nil {
		t.Fatalf("no first_audio latency event; events=%v", controlTypes(out.eventsSnapshot()))
	}
	wantKeys := []string{"silence_wait", "asr", "llm_start", "first_words", "first_sentence", "first_sound", "delivery"}
	if len(lat.Stages) != len(wantKeys) {
		t.Fatalf("stages = %+v, want keys %v", lat.Stages, wantKeys)
	}
	for i, k := range wantKeys {
		if lat.Stages[i].Key != k || lat.Stages[i].Kind != LatencyMeasured {
			t.Fatalf("stage[%d] = %+v, want %s measured", i, lat.Stages[i], k)
		}
	}
	if lat.Providers["asr"] != "test-asr" || lat.Providers["llm"] != "test-model" || lat.Providers["tts"] != "fake/fake-tts" {
		t.Fatalf("providers = %+v", lat.Providers)
	}
	if lat.Settings["silence_ms"] != 600 || lat.Settings["first_segment_length"] != 24 {
		t.Fatalf("settings = %+v", lat.Settings)
	}
	if lat.ServerTotalMs < 0 {
		t.Fatalf("server_total_ms = %d", lat.ServerTotalMs)
	}

	snap, err := rt.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tn := range snap.Turns {
		if tn.ID == turnID {
			found = tn.Latency != nil && tn.Latency.Status == "first_audio"
		}
	}
	if !found {
		t.Fatalf("turn latency not attached to snapshot: %+v", snap.Turns)
	}
	store.mu.Lock()
	persisted := false
	for _, rec := range store.records {
		if rec.Type == "turn" && strings.Contains(string(rec.Data), `"latency"`) {
			persisted = true
			break
		}
	}
	store.mu.Unlock()
	if !persisted {
		t.Fatal("turn latency was not persisted")
	}
}

func TestActorEmitsCancelledLatencyWhenStoppedBeforeFirstAudio(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	_, _ = setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgStop{Reason: InterruptUserStop})
	var got *TurnLatency
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, ev := range out.eventsSnapshot() {
			if ev.Type != "voice.latency" {
				continue
			}
			if tr, ok := ev.Payload["latency"].(*TurnLatency); ok && tr != nil && tr.Status == "cancelled" {
				got = tr
			}
		}
		if got != nil {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	if got == nil {
		t.Fatalf("no cancelled latency event; events=%v", controlTypes(out.eventsSnapshot()))
	}
}
