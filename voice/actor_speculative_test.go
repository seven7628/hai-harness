package voice

import (
	"context"
	"sync"
	"testing"
	"time"
)

// 投机终稿（B1）：强句末 + 静音 ≥ probe 时提前对快照整段 ASR；
// 端点到来内容未变 → 直接复用（不再发第二次终稿请求），耗时明细标 reuse。
func TestSpeculativeASRReusesResultAtEndpoint(t *testing.T) {
	asr := newFakeASR("不应出现").
		Enqueue(scriptedText("你好。"), scriptedText("你好。")) // partial + speculative
	rt, _, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
		cfg.PartialASRInterval = 500 * time.Millisecond
		cfg.PartialASRMinAudio = 60 * time.Millisecond
		cfg.SemanticEndpoint = true
		cfg.SpeculativeASR = true
		cfg.SpeculativeASRProbeMs = 120
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_spec")
	for i := 0; i < 15; i++ { // 300ms 说话
		if err := rt.Send(MsgAudioFrame{InputID: "in_spec", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(8 * time.Millisecond)
	}
	out.waitControl(t, "voice.transcript.partial", 2*time.Second)
	for i := 0; i < 20; i++ { // 静音：6 帧触发投机，9 帧（180ms 强句末）端点
		if err := rt.Send(MsgAudioFrame{InputID: "in_spec", Data: silenceFrames1()}); err != nil {
			t.Fatalf("Send silence: %v", err)
		}
		time.Sleep(8 * time.Millisecond)
	}
	final := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := final.Payload["text"]; got != "你好。" {
		t.Fatalf("transcript.final text = %v, want 你好。", got)
	}
	if got := asr.Calls(); got != 2 {
		t.Fatalf("ASR calls = %d, want 2 (partial + speculative; no separate final)", got)
	}
	snap, err := rt.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Turns) == 0 {
		t.Fatalf("no turns in snapshot")
	}
	var reused bool
	for _, st := range snap.Turns[0].Latency.Stages {
		if st.Key == "asr" && st.Detail == "test-asr reuse" {
			reused = true
		}
	}
	if !reused {
		t.Fatalf("latency asr stage missing reuse detail: %+v", snap.Turns[0].Latency.Stages)
	}
}

// 投机终稿期间用户继续说（SpeechMs 增长）→ 快照作废；端点必须用新内容。
func TestSpeculativeASRDiscardedWhenUserResumesSpeech(t *testing.T) {
	asr := newFakeASR("备用").
		Enqueue(scriptedText("你好。"), scriptedText("旧文本。"), scriptedText("新文本。"), scriptedText("备用"))
	rt, _, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
		cfg.PartialASRInterval = 5 * time.Second // 只允许第一发增量转写
		cfg.PartialASRMinAudio = 60 * time.Millisecond
		cfg.SemanticEndpoint = true
		cfg.SpeculativeASR = true
		cfg.SpeculativeASRProbeMs = 120
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_spec2")
	for i := 0; i < 15; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_spec2", Data: loudFrames(1)})
		time.Sleep(8 * time.Millisecond)
	}
	out.waitControl(t, "voice.transcript.partial", 2*time.Second)
	for i := 0; i < 6; i++ { // 120ms 静音触发投机终稿
		_ = rt.Send(MsgAudioFrame{InputID: "in_spec2", Data: silenceFrames1()})
		time.Sleep(8 * time.Millisecond)
	}
	// 等投机那一发真的发出去并回包（旧文本。）
	deadline := time.Now().Add(2 * time.Second)
	for asr.Calls() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if asr.Calls() != 2 {
		t.Fatalf("speculative ASR did not fire: calls=%d", asr.Calls())
	}
	time.Sleep(30 * time.Millisecond)
	for i := 0; i < 4; i++ { // 用户又说了 → 快照作废
		_ = rt.Send(MsgAudioFrame{InputID: "in_spec2", Data: loudFrames(1)})
		time.Sleep(8 * time.Millisecond)
	}
	for i := 0; i < 30; i++ { // 重新静音：再投机 / 端点
		_ = rt.Send(MsgAudioFrame{InputID: "in_spec2", Data: silenceFrames1()})
		time.Sleep(8 * time.Millisecond)
	}
	final := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := final.Payload["text"]; got != "新文本。" {
		t.Fatalf("transcript.final text = %v, want 新文本。 (stale spec must not be reused)", got)
	}
}

// 投机终稿失败 → 端点回落正常整段 ASR（不静默失败、不丢轮次）。
func TestSpeculativeASRErrorFallsBackToNormalASR(t *testing.T) {
	asr := newFakeASR("备用").
		Enqueue(scriptedText("你好。"), scriptedError(errBoom{}), scriptedText("最终文本。"))
	rt, agent, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
		cfg.PartialASRInterval = 5 * time.Second
		cfg.PartialASRMinAudio = 60 * time.Millisecond
		cfg.SemanticEndpoint = true
		cfg.SpeculativeASR = true
		cfg.SpeculativeASRProbeMs = 120
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_spec3")
	for i := 0; i < 15; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_spec3", Data: loudFrames(1)})
		time.Sleep(8 * time.Millisecond)
	}
	out.waitControl(t, "voice.transcript.partial", 2*time.Second)
	for i := 0; i < 20; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_spec3", Data: silenceFrames1()})
		time.Sleep(8 * time.Millisecond)
	}
	final := out.waitControl(t, "voice.transcript.final", 2*time.Second)
	if got := final.Payload["text"]; got != "最终文本。" {
		t.Fatalf("transcript.final text = %v, want 最终文本。", got)
	}
	out.waitControl(t, "voice.turn.committed", 2*time.Second)
	if got := len(agent.submitsSnapshot()); got != 1 {
		t.Fatalf("agent submits = %d, want 1", got)
	}
}

type errBoom struct{}

func (errBoom) Error() string { return "asr boom" }

// gatedASR 第 blockCall 次 Transcribe 阻塞到 release 关闭或 ctx 取消（模拟 ASR 在途）。
// canceled 记录阻塞中被 ctx 取消过 —— 投机终稿被作废时必须能掐掉在途那一发。
type gatedASR struct {
	mu        sync.Mutex
	calls     int
	blockCall int
	text      string
	release   chan struct{}
	canceled  bool
}

func newGatedASR(text string, blockCall int) *gatedASR {
	return &gatedASR{text: text, blockCall: blockCall, release: make(chan struct{})}
}

func (g *gatedASR) Name() string                  { return "gated-asr" }
func (g *gatedASR) Capabilities() ASRCapabilities { return ASRCapabilities{MaxAudioMs: 300000} }

func (g *gatedASR) Transcribe(ctx context.Context, _ ASRRequest) (ASRResult, error) {
	g.mu.Lock()
	g.calls++
	n := g.calls
	g.mu.Unlock()
	if n == g.blockCall {
		select {
		case <-g.release:
		case <-ctx.Done():
			g.mu.Lock()
			g.canceled = true
			g.mu.Unlock()
			return ASRResult{}, ctx.Err()
		}
	}
	return ASRResult{Text: g.text, Language: "zh-CN"}, nil
}

func (g *gatedASR) Calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

func (g *gatedASR) BlockedCanceled() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.canceled
}

// 端点后投机终稿还在途 → 客户端换新 input（真实连续听：speech.ended → stopped →
// 下一段 started）。此时必须回落正常整段 ASR，绝不能把轮次永久丢在 Transcribing。
func TestSpeculativeASREndpointSurvivesNewInput(t *testing.T) {
	asr := newGatedASR("你好。", 2) // 第 1 发 partial，第 2 发投机（阻塞）
	rt, agent, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
		cfg.PartialASRInterval = 5 * time.Second
		cfg.PartialASRMinAudio = 60 * time.Millisecond
		cfg.SemanticEndpoint = true
		cfg.SpeculativeASR = true
		cfg.SpeculativeASRProbeMs = 120
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_sp1")
	for i := 0; i < 15; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_sp1", Data: loudFrames(1)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(8 * time.Millisecond)
	}
	out.waitControl(t, "voice.transcript.partial", 2*time.Second)
	for i := 0; i < 12; i++ { // 120ms 触发投机（第 2 发阻塞），180ms 端点到来等它
		_ = rt.Send(MsgAudioFrame{InputID: "in_sp1", Data: silenceFrames1()})
		time.Sleep(8 * time.Millisecond)
	}
	out.waitControl(t, "voice.speech.ended", 2*time.Second)
	_ = rt.Send(MsgInputStopped{InputID: "in_sp1", Reason: "endpoint"})
	sendInput(t, rt, "in_sp2")
	deadline := time.Now().Add(2 * time.Second)
	for len(agent.submitsSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := len(agent.submitsSnapshot()); got != 1 {
		snap, _ := rt.Snapshot(context.Background())
		t.Fatalf("turn stuck after new input: agent submits=%d turns=%s", got, turnStatuses(snap))
	}
}

// TooShort 端点取消聆听轮时必须掐掉在途投机终稿（否则占着串行 ASR worker 拖慢下一句）。
func TestSpeculativeASRCancelledOnTooShortEndpoint(t *testing.T) {
	asr := newGatedASR("你好。", 2)
	rt, _, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
		cfg.PartialASRInterval = 5 * time.Second
		cfg.PartialASRMinAudio = 60 * time.Millisecond
		cfg.SemanticEndpoint = true
		cfg.SpeculativeASR = true
		cfg.SpeculativeASRProbeMs = 120
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_short")
	for i := 0; i < 8; i++ { // 160ms 语音 < MinSpeechMs 200 → 端点判 TooShort
		if err := rt.Send(MsgAudioFrame{InputID: "in_short", Data: loudFrames(1)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(8 * time.Millisecond)
	}
	out.waitControl(t, "voice.transcript.partial", 2*time.Second)
	for i := 0; i < 12; i++ { // 120ms 触发投机（第 2 发阻塞），180ms TooShort 端点
		_ = rt.Send(MsgAudioFrame{InputID: "in_short", Data: silenceFrames1()})
		time.Sleep(8 * time.Millisecond)
	}
	cancelled := out.waitControl(t, "voice.turn.cancelled", 2*time.Second)
	if got := cancelled.Payload["reason"]; got != "too_short" {
		t.Fatalf("cancel reason = %v, want too_short", got)
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for !asr.BlockedCanceled() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !asr.BlockedCanceled() {
		t.Fatal("in-flight speculative ASR not cancelled on too_short endpoint")
	}
}

func turnStatuses(snap *SessionSnapshot) string {
	if snap == nil {
		return "<nil>"
	}
	out := ""
	for _, t := range snap.Turns {
		out += t.ID + ":" + string(t.Status) + " "
	}
	return out
}
