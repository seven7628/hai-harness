package voice

import (
	"testing"
	"time"
)

func TestSemanticHintOf(t *testing.T) {
	cases := []struct {
		text string
		want semanticHint
	}{
		{"", semanticNeutral},
		{"你好，请用一句话介绍你自己。", semanticStrong},
		{"帮我把今天下午三点的会议改到明天上午十点，然后通知所有参与者。", semanticStrong},
		{"今天天气怎么样？", semanticStrong},
		{"你能帮我看看吗", semanticComplete},
		{"这样就行吧", semanticComplete},
		{"帮我把今天下午三点的会议改到明天上午十点，", semanticContinuing},
		{"我觉得吧，", semanticContinuing},
		{"我想问一下、", semanticContinuing},
		{"然后", semanticContinuing},
		{"因为", semanticContinuing},
		{"你在干什么呢", semanticComplete},
		{"这样啊！", semanticStrong},
		{"可以吗", semanticComplete},
		{"打开设置页面", semanticNeutral},
		{"帮我把会议改到明天", semanticNeutral},
	}
	for _, c := range cases {
		if got := semanticHintOf(c.text); got != c.want {
			t.Errorf("semanticHintOf(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

// 语义端点直接改的是 VAD 的静音阈值：说完了 280ms 就收、没说完等到 600ms。
func TestVADSemanticSilenceThreshold(t *testing.T) {
	run := func(threshold int, silenceFrames int) (VADEvent, int) {
		v := NewEnergyVAD(EndpointingConfig{}, 16000, 1)
		v.Feed(loudFrames(20)) // 400ms 说话
		v.SetSemanticSilenceMs(threshold)
		for i := 1; i <= silenceFrames; i++ {
			for _, ev := range v.Feed(silenceFrames1()) {
				if ev.Type == VADSpeechEnded {
					return ev, i
				}
			}
		}
		return VADEvent{}, 0
	}
	// 说完了：280ms → 第 14 帧端点，原因记 semantic。
	ev, frames := run(280, 40)
	if ev.Type != VADSpeechEnded || ev.Reason != EndpointSemantic || frames != 14 {
		t.Fatalf("complete-sentence endpoint = %+v at frame %d, want semantic at frame 14", ev.Reason, frames)
	}
	// 话没说完：600ms → 第 30 帧。
	ev, frames = run(600, 40)
	if ev.Type != VADSpeechEnded || ev.Reason != EndpointSemantic || frames != 30 {
		t.Fatalf("continuing endpoint = %+v at frame %d, want semantic at frame 30", ev.Reason, frames)
	}
	// 回到基础阈值（400ms → 第 20 帧，原因 silence）。
	v := NewEnergyVAD(EndpointingConfig{}, 16000, 1)
	v.Feed(loudFrames(20))
	v.SetSemanticSilenceMs(280)
	v.SetSemanticSilenceMs(0)
	if got := v.SilenceMs(); got != 400 {
		t.Fatalf("silence after reset = %d, want 400", got)
	}
	var got VADEvent
	idx := 0
	for i := 1; i <= 40 && got.Type == ""; i++ {
		for _, ev := range v.Feed(silenceFrames1()) {
			if ev.Type == VADSpeechEnded {
				got, idx = ev, i
			}
		}
	}
	if got.Reason != EndpointSilence || idx != 20 {
		t.Fatalf("base endpoint = %+v at frame %d, want silence at frame 20", got.Reason, idx)
	}
}

func silenceFrames1() []byte { return make([]byte, 640) }

// actor 侧：增量转写文本一到就改写阈值，端点原因随之为 semantic。
func TestActorAppliesSemanticEndpoint(t *testing.T) {
	cases := []struct {
		name        string
		partial     string
		silenceFeed int // 先喂这么多静音帧
		wantEnded   bool
		wantReason  string
	}{
		{"strong-shortens-180", "你好，请用一句话介绍你自己。", 10, true, string(EndpointSemantic)},
		{"weak-complete-still-280", "你能帮我看看吗", 10, false, ""},
		{"weak-complete-fires-by-280", "你能帮我看看吗", 15, true, string(EndpointSemantic)},
		{"continuing-extends", "帮我把今天下午三点的会议改到明天上午十点，", 15, false, ""},
		{"neutral-keeps-base", "帮我把会议改到明天", 15, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			asr := newFakeASR(c.partial)
			rt, _, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
				cfg.PartialASRInterval = 25 * time.Millisecond
				cfg.PartialASRMinAudio = 60 * time.Millisecond
				cfg.SemanticEndpoint = true
			})
			out.waitControl(t, "voice.session.ready", time.Second)
			sendInput(t, rt, "in_sem")
			for i := 0; i < 25; i++ { // 500ms 说话
				if err := rt.Send(MsgAudioFrame{InputID: "in_sem", Data: loudFrames(1)}); err != nil {
					t.Fatalf("Send frame: %v", err)
				}
				time.Sleep(2 * time.Millisecond)
			}
			out.waitControl(t, "voice.transcript.partial", 2*time.Second)
			for i := 0; i < c.silenceFeed; i++ {
				if err := rt.Send(MsgAudioFrame{InputID: "in_sem", Data: silenceFrames1()}); err != nil {
					t.Fatalf("Send silence: %v", err)
				}
				time.Sleep(2 * time.Millisecond)
			}
			time.Sleep(80 * time.Millisecond)
			var ended *ControlEvent
			for _, ev := range out.eventsSnapshot() {
				if ev.Type == "voice.speech.ended" {
					e := ev
					ended = &e
				}
			}
			if c.wantEnded {
				if ended == nil {
					t.Fatalf("expected speech.ended within %dms of silence", c.silenceFeed*20)
				}
				if got := ended.Payload["reason"]; got != c.wantReason {
					t.Fatalf("speech.ended reason = %v, want %v", got, c.wantReason)
				}
				return
			}
			if ended != nil {
				t.Fatalf("unexpected speech.ended at %dms silence (reason=%v)", c.silenceFeed*20, ended.Payload["reason"])
			}
		})
	}
}
