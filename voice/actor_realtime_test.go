package voice

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// ─────────────────────── live-input 真流式 ASR 假实现 ───────────────────────

type fakeRealtimeSession struct {
	mu        sync.Mutex
	onPartial func(ASRPartial)
	frames    [][]byte
	cancelled bool
	feedErr   error
}

func (s *fakeRealtimeSession) Feed(pcm []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancelled {
		return errors.New("fake realtime: cancelled")
	}
	if s.feedErr != nil {
		return s.feedErr
	}
	s.frames = append(s.frames, append([]byte(nil), pcm...))
	return nil
}

func (s *fakeRealtimeSession) Cancel() {
	s.mu.Lock()
	s.cancelled = true
	s.mu.Unlock()
}

func (s *fakeRealtimeSession) emit(text string) {
	s.mu.Lock()
	cb := s.onPartial
	s.mu.Unlock()
	cb(ASRPartial{Text: text})
}

func (s *fakeRealtimeSession) frameCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.frames)
}

func (s *fakeRealtimeSession) isCancelled() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cancelled
}

func (s *fakeRealtimeSession) setFeedErr(err error) {
	s.mu.Lock()
	s.feedErr = err
	s.mu.Unlock()
}

type fakeRealtimeASR struct {
	*testASR
	rtMu     sync.Mutex
	opens    []ASRRealtimeOptions
	sessions []*fakeRealtimeSession
	openErr  error
	openGate chan struct{} // 非 nil 时 OpenRealtime 阻塞到 gate 被关（验证就绪前攒帧）
}

func newFakeRealtimeASR(text string) *fakeRealtimeASR {
	return &fakeRealtimeASR{testASR: newFakeASR(text)}
}

func (f *fakeRealtimeASR) Capabilities() ASRCapabilities {
	return ASRCapabilities{Realtime: true, MaxAudioMs: 300000}
}

func (f *fakeRealtimeASR) OpenRealtime(ctx context.Context, opts ASRRealtimeOptions) (ASRRealtimeSession, error) {
	f.rtMu.Lock()
	gate := f.openGate
	f.rtMu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	f.rtMu.Lock()
	defer f.rtMu.Unlock()
	f.opens = append(f.opens, opts)
	if f.openErr != nil {
		return nil, f.openErr
	}
	sess := &fakeRealtimeSession{onPartial: opts.OnPartial}
	f.sessions = append(f.sessions, sess)
	return sess, nil
}

func (f *fakeRealtimeASR) openCount() int {
	f.rtMu.Lock()
	defer f.rtMu.Unlock()
	return len(f.opens)
}

func (f *fakeRealtimeASR) session(i int) *fakeRealtimeSession {
	f.rtMu.Lock()
	defer f.rtMu.Unlock()
	if i >= len(f.sessions) {
		return nil
	}
	return f.sessions[i]
}

func (f *fakeRealtimeASR) lastOpen() ASRRealtimeOptions {
	f.rtMu.Lock()
	defer f.rtMu.Unlock()
	if len(f.opens) == 0 {
		return ASRRealtimeOptions{}
	}
	return f.opens[len(f.opens)-1]
}

func realtimeConfig(interval time.Duration) func(*SessionConfig) {
	return func(c *SessionConfig) {
		c.RealtimeASR = true
		c.PartialASRInterval = interval
		c.PartialASRMinAudio = 40 * time.Millisecond
		c.SemanticEndpoint = true
		c.SpeculativeASR = true
		c.SpeculativeASRProbeMs = 0
	}
}

func waitForSession(t *testing.T, f *fakeRealtimeASR, n int, timeout time.Duration) *fakeRealtimeSession {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if sess := f.session(n); sess != nil {
			return sess
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for realtime session #%d", n)
	return nil
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// 说话中：真流式会话收到开口前预卷 + 每一帧；partial 是 append-only（前缀不回退、
// 不发重）；端点后关会话、终稿只走整段 ASR（流式不产生终稿）。
func TestActorRealtimeASRAppendOnlyPartialsAndWholeFinal(t *testing.T) {
	asr := newFakeRealtimeASR("最终整段文本")
	rt, agent, _, out, _ := newTestRuntime(t, asr, realtimeConfig(10*time.Millisecond))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	const frames = 20
	feedSpeechFrames(t, rt, "in_1", frames, 2*time.Millisecond)

	sess := waitForSession(t, asr, 0, 2*time.Second)
	// 会话就绪后攒下的帧（含 3 帧开口前预卷）全部补喂，顺序与数量都要对。
	waitFor(t, "all frames fed", 2*time.Second, func() bool { return sess.frameCount() == frames })
	want := loudFrames(1)
	sess.mu.Lock()
	for i, f := range sess.frames {
		if string(f) != string(want) {
			sess.mu.Unlock()
			t.Fatalf("frame %d mismatch: got %d bytes want %d", i, len(f), len(want))
		}
	}
	sess.mu.Unlock()

	// append-only 累计文本：逐条发 partial；前缀回退/重复不发。
	sess.emit("你在")
	waitPartialText(t, out, "你在", 2*time.Second)
	sess.emit("你在干什么")
	waitPartialText(t, out, "你在干什么", 2*time.Second)
	sess.emit("你在")    // 前缀：不发
	sess.emit("你在干什么") // 重复：不发
	time.Sleep(30 * time.Millisecond)
	if got := partialTexts(out); len(got) != 2 {
		t.Fatalf("partials = %v, want 2 条 append-only", got)
	}

	// 说话中不得有 final；伪流式/投机终稿（整段 Transcribe）一次都不能发。
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.transcript.final" {
			t.Fatalf("unexpected final while speaking: %+v", ev.Payload)
		}
	}
	if n := asr.Calls(); n != 0 {
		t.Fatalf("whole-snapshot Transcribe calls while speaking = %d, want 0", n)
	}
	if n := len(agent.submitsSnapshot()); n != 0 {
		t.Fatalf("submits while speaking = %d, want 0", n)
	}

	// 端点：关流式会话，终稿来自整段 ASR（不是流式文本）。
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	fin := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := fin.Payload["text"]; got != "最终整段文本" {
		t.Fatalf("final text = %v, want 最终整段文本", got)
	}
	waitFor(t, "realtime session cancelled", 2*time.Second, sess.isCancelled)
	if n := asr.Calls(); n != 1 {
		t.Fatalf("whole-snapshot Transcribe calls = %d, want 1", n)
	}
	// 端点之后到达的残留 partial 不得再发。
	sess.emit("你在干什么啊")
	time.Sleep(30 * time.Millisecond)
	if got := partialTexts(out); len(got) != 2 {
		t.Fatalf("partial after endpoint: %v", got)
	}
}

// 会话打开失败（非流式模型/服务不可达）：本 input 回落伪流式（快照重转），
// 终稿照常；下一条 input 重新尝试真流式。
func TestActorRealtimeASRFallsBackToSnapshotPartials(t *testing.T) {
	asr := newFakeRealtimeASR("最终整段文本")
	asr.openErr = errors.New("model does not support streaming")
	rt, _, _, out, _ := newTestRuntime(t, asr, realtimeConfig(10*time.Millisecond))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	deadline := time.Now().Add(2 * time.Second)
	for i := 0; time.Now().Before(deadline); i++ {
		feedSpeechFrames(t, rt, "in_1", 4, 25*time.Millisecond)
		if len(partialTexts(out)) > 0 {
			break
		}
	}
	if len(partialTexts(out)) == 0 {
		t.Fatal("expected fallback snapshot partials")
	}
	if n := asr.openCount(); n != 1 {
		t.Fatalf("OpenRealtime calls = %d, want 1（失败后本 input 不再重试）", n)
	}
	if n := asr.Calls(); n == 0 {
		t.Fatal("expected snapshot Transcribe calls after fallback")
	}
	// 说够 MinSpeechMs（太小会按 too_short 取消）再停。
	feedSpeechFrames(t, rt, "in_1", 8, 2*time.Millisecond)

	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	fin := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := fin.Payload["text"]; got != "最终整段文本" {
		t.Fatalf("final text = %v", got)
	}

	// 下一条 input：失败标记重置，重新尝试真流式。
	asr.rtMu.Lock()
	asr.openErr = nil
	asr.rtMu.Unlock()
	sendInput(t, rt, "in_2")
	feedSpeechFrames(t, rt, "in_2", 10, 2*time.Millisecond)
	waitFor(t, "second realtime open", 2*time.Second, func() bool { return asr.openCount() == 2 })
}

// 会话中途失败（Feed 报错）：立刻回落；残留帧的交由伪流式接管，终稿照常。
func TestActorRealtimeASRFailureFallsBackMidUtterance(t *testing.T) {
	asr := newFakeRealtimeASR("最终整段文本")
	rt, _, _, out, _ := newTestRuntime(t, asr, realtimeConfig(10*time.Millisecond))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	feedSpeechFrames(t, rt, "in_1", 10, 2*time.Millisecond)
	sess := waitForSession(t, asr, 0, 2*time.Second)
	sess.emit("你好")
	waitPartialText(t, out, "你好", 2*time.Second)

	sess.setFeedErr(errors.New("connection lost"))
	deadline := time.Now().Add(2 * time.Second)
	for i := 0; time.Now().Before(deadline); i++ {
		feedSpeechFrames(t, rt, "in_1", 4, 20*time.Millisecond)
		// 伪流式接手后会发出快照整段的 partial（"最终整段文本"）
		for _, tx := range partialTexts(out) {
			if tx == "最终整段文本" {
				goto fellBack
			}
		}
	}
	t.Fatalf("fallback snapshot partial not seen; partials=%v", partialTexts(out))
fellBack:
	waitFor(t, "failed realtime session cancelled", 2*time.Second, sess.isCancelled)
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
}

// 会话就绪前（慢建连）到达的帧先攒着，就绪后按序补喂（不丢开口那几帧）。
func TestActorRealtimeASRBuffersFramesWhileOpening(t *testing.T) {
	asr := newFakeRealtimeASR("最终")
	gate := make(chan struct{})
	asr.openGate = gate
	rt, _, _, out, _ := newTestRuntime(t, asr, realtimeConfig(10*time.Millisecond))
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	const frames = 12
	feedSpeechFrames(t, rt, "in_1", frames, 2*time.Millisecond)
	if n := asr.openCount(); n != 0 {
		t.Fatalf("OpenRealtime returned before gate: %d", n)
	}
	close(gate)
	sess := waitForSession(t, asr, 0, 2*time.Second)
	waitFor(t, "buffered frames flushed", 2*time.Second, func() bool { return sess.frameCount() == frames })
	sess.emit("你好")
	waitPartialText(t, out, "你好", 2*time.Second)
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
}

// 打断后新的一句也要走真流式：新会话从头开一条，不接上一句的残句。
func TestActorRealtimeASRNewUtteranceAfterEndpoint(t *testing.T) {
	asr := newFakeRealtimeASR("整段")
	rt, _, _, out, _ := newTestRuntime(t, asr, realtimeConfig(10*time.Millisecond), func(c *SessionConfig) {
		c.BargeIn = true
	})
	out.waitControl(t, "voice.session.ready", time.Second)

	// 第一句
	sendInput(t, rt, "in_1")
	feedSpeechFrames(t, rt, "in_1", 12, 2*time.Millisecond)
	sess1 := waitForSession(t, asr, 0, 2*time.Second)
	sess1.emit("第一句")
	waitPartialText(t, out, "第一句", 2*time.Second)
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
	waitFor(t, "session1 cancelled", 2*time.Second, sess1.isCancelled)

	// 第二句：新会话、新文本从空开始
	sendInput(t, rt, "in_2")
	feedSpeechFrames(t, rt, "in_2", 12, 2*time.Millisecond)
	sess2 := waitForSession(t, asr, 1, 2*time.Second)
	sess2.emit("第二句")
	waitPartialText(t, out, "第二句", 2*time.Second)
	got := partialTexts(out)
	if len(got) != 2 || got[0] != "第一句" || got[1] != "第二句" {
		t.Fatalf("partials = %v", got)
	}
	// 会话 1 的残留 partial 不得混进第二句。
	sess1.emit("第一句啊")
	time.Sleep(30 * time.Millisecond)
	if got := partialTexts(out); len(got) != 2 {
		t.Fatalf("stale partial from old session: %v", got)
	}
}
