package voice

import (
	"errors"
	"testing"
	"time"
)

var errTestASR = errors.New("asr down")

// 说话过程中的增量转写：边说话边发 voice.transcript.partial，且
//
//	· 文本与上一次相同就不重发；
//	· 最终文本仍只走整段 ASR（voice.transcript.final / 一次 submit）；
//	· 增量转写失败不打断收音、不写错误态。
func TestActorEmitsTranscriptPartialWhileSpeaking(t *testing.T) {
	asr := newFakeASR("你在干").Enqueue(
		scriptedText("你在干"),
		scriptedText("你在干"),    // 与上一次相同：不重发
		scriptedText("你在干什么呢"), // 变化了：再发一条
	)
	rt, agent, _, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.PartialASRInterval = 25 * time.Millisecond
		c.PartialASRMinAudio = 60 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	// 说话中持续送帧：每 20ms 一帧，累计 60 帧（1.2s）。
	for i := 0; i < 60; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_1", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(3 * time.Millisecond)
	}
	first := out.waitControl(t, "voice.transcript.partial", 2*time.Second)
	if got := first.Payload["text"]; got != "你在干" {
		t.Fatalf("partial text = %v", got)
	}
	if got := first.Payload["final"]; got != false {
		t.Fatalf("partial final = %v, want false", got)
	}
	if _, ok := first.Payload["turn_id"]; !ok {
		t.Fatalf("partial payload missing turn_id: %+v", first.Payload)
	}
	// 等到出现变化后的第二条（重复文本不得重发）。
	deadline := time.Now().Add(3 * time.Second)
	texts := []string{}
	for time.Now().Before(deadline) {
		texts = texts[:0]
		for _, ev := range out.eventsSnapshot() {
			if ev.Type == "voice.transcript.partial" {
				texts = append(texts, ev.Payload["text"].(string))
			}
		}
		if len(texts) >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if len(texts) < 2 || texts[0] != "你在干" || texts[1] != "你在干什么呢" {
		t.Fatalf("partial sequence = %v, want [你在干 你在干什么呢]", texts)
	}
	for _, tx := range texts {
		if tx == "" {
			t.Fatal("empty partial text must not be emitted")
		}
	}
	if len(agent.submitsSnapshot()) != 0 {
		t.Fatalf("partial must not submit a turn: %+v", agent.submitsSnapshot())
	}

	// 说完 → 最终文本仍是一次整段 ASR + 一次 submit。
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
	out.waitControl(t, "voice.turn.committed", 2*time.Second)
	if len(agent.submitsSnapshot()) != 1 {
		t.Fatalf("submit count = %d, want 1", len(agent.submitsSnapshot()))
	}
}

// 增量转写失败：不写错误态、不取消回合，最终文本照常出现。
func TestActorPartialASRErrorIsSilent(t *testing.T) {
	asr := newFakeASR("好的").Enqueue(scriptedError(errTestASR), scriptedText("好的"))
	rt, _, _, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.PartialASRInterval = 25 * time.Millisecond
		c.PartialASRMinAudio = 60 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	for i := 0; i < 40; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_1", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(3 * time.Millisecond)
	}
	if err := rt.Send(MsgInputStopped{InputID: "in_1", Reason: "ptt"}); err != nil {
		t.Fatalf("Send stopped: %v", err)
	}
	out.waitControl(t, "voice.transcript.final", 2*time.Second)
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.error" {
			t.Fatalf("partial ASR error must stay silent, got %+v", ev.Payload)
		}
	}
}

// 关闭增量转写（Interval=0，默认）：说话过程中不得有任何 ASR 调用。
func TestActorPartialASROffByDefault(t *testing.T) {
	asr := newFakeASR("你好世界。")
	rt, _, _, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)

	sendInput(t, rt, "in_1")
	for i := 0; i < 30; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_1", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.transcript.partial" {
			t.Fatalf("partial emitted with interval disabled: %+v", ev.Payload)
		}
	}
	if n := asr.Calls(); n != 0 {
		t.Fatalf("ASR calls during speech = %d, want 0", n)
	}
}
