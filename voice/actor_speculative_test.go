package voice

import (
	"context"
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
