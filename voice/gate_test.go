package voice

import (
	"testing"
	"time"
)

func TestGateDecideRules(t *testing.T) {
	now := time.Now()
	conf := func(v float64) *float64 { return &v }
	cases := []struct {
		name string
		cfg  GateConfig
		in   GateInput
		want GateDecision
	}{
		{
			name: "echo while output active",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "好的，我马上处理。", OutputActive: true, RecentAssistantTexts: []string{"好的，我马上处理一下。"}, Now: now},
			want: GateEcho,
		},
		{
			name: "echo just after playback ended",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "马上处理", OutputEndedAt: now.Add(-500 * time.Millisecond), RecentAssistantTexts: []string{"好的，我马上处理。"}, Now: now},
			want: GateEcho,
		},
		{
			name: "echo window expired",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "马上处理", OutputEndedAt: now.Add(-5 * time.Second), RecentAssistantTexts: []string{"好的，我马上处理。"}, Now: now},
			want: GateAddress,
		},
		{
			name: "single char not treated as echo",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "马", OutputActive: true, RecentAssistantTexts: []string{"马上处理。"}, Now: now},
			want: GateAddress, // 1 字回声不做包含判定（可能被回放识别成「好」）
		},
		{
			name: "low confidence",
			cfg:  GateConfig{LowConfidence: 0.4},
			in:   GateInput{Text: "今天天气", Confidence: conf(0.2), Now: now},
			want: GateLowConfidence,
		},
		{
			name: "confidence above threshold",
			cfg:  GateConfig{LowConfidence: 0.4},
			in:   GateInput{Text: "今天天气", Confidence: conf(0.9), Now: now},
			want: GateAddress,
		},
		{
			name: "backchannel during playback always ignored",
			cfg:  GateConfig{},
			in:   GateInput{Text: "嗯嗯", OutputActive: true, Now: now},
			want: GateBackchannel,
		},
		{
			name: "backchannel idle kept as answer by default",
			cfg:  GateConfig{},
			in:   GateInput{Text: "好的", Now: now},
			want: GateAddress,
		},
		{
			name: "backchannel idle ignored when configured",
			cfg:  GateConfig{BackchannelIdle: true},
			in:   GateInput{Text: "好的，", Now: now},
			want: GateBackchannel,
		},
		{
			name: "backchannel does not swallow real sentence",
			cfg:  GateConfig{BackchannelIdle: true},
			in:   GateInput{Text: "好的帮我打开设置", Now: now},
			want: GateAddress,
		},
		{
			name: "ambient ignored outside attention",
			cfg:  GateConfig{Ambient: true},
			in:   GateInput{Text: "帮我打开设置", AttentionActive: false, Now: now},
			want: GateAmbient,
		},
		{
			name: "ambient accepted inside attention",
			cfg:  GateConfig{Ambient: true},
			in:   GateInput{Text: "帮我打开设置", AttentionActive: true, Now: now},
			want: GateAddress,
		},
		{
			name: "echo wins over backchannel",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "好的好的", OutputActive: true, RecentAssistantTexts: []string{"好的好的，马上。"}, Now: now},
			want: GateEcho,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.cfg.Decide(c.in); got != c.want {
				t.Fatalf("Decide = %s, want %s", got, c.want)
			}
		})
	}
}

func TestGateDisabledPassesEverything(t *testing.T) {
	cfg := GateConfig{} // 零值：全部关闭
	if cfg.Enabled() {
		t.Fatalf("zero GateConfig must be disabled")
	}
	if got := cfg.Decide(GateInput{Text: "嗯嗯", OutputActive: false}); got != GateAddress {
		t.Fatalf("zero gate with idle utterance = %s, want addressed", got)
	}
}

// actor 侧：归属门命中 → 不提交 Agent，发 voice.turn.ignored + turn.cancelled(ignored:*)。
func TestActorGateIgnoresBackchannel(t *testing.T) {
	asr := newFakeASR("好的")
	rt, agent, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
		cfg.Gate = GateConfig{BackchannelIdle: true}
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	sendSpeechAndStop(t, rt, "in_gate", 20)
	ignored := out.waitControl(t, "voice.turn.ignored", 2*time.Second)
	if got := ignored.Payload["reason"]; got != string(GateBackchannel) {
		t.Fatalf("ignored reason = %v, want %s", got, GateBackchannel)
	}
	if got := len(agent.submitsSnapshot()); got != 0 {
		t.Fatalf("agent submits = %d, want 0 (ignored turn must not reach LLM)", got)
	}
}

func TestActorGateTranscriptEchoUsesRecentResponse(t *testing.T) {
	rt, _, _, out, _ := newTestRuntime(t, newFakeASR("x"), func(cfg *SessionConfig) {
		cfg.Gate = GateConfig{Echo: true}
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	// actor 空闲时直接布置最近响应（无并发访问）。
	rt.session.Responses["resp_gate"] = &VoiceResponse{
		ID: "resp_gate", TurnID: "t0", GeneratedText: "好的，我马上处理这件事。",
		Delivery: DeliveryDelivered, Playback: PlaybackPlaying,
	}
	rt.session.ResponseOrder = []string{"resp_gate"}
	rt.session.ActiveResponseID = "resp_gate"
	if got := rt.gateTranscript("我马上处理", nil); got != GateEcho {
		t.Fatalf("gateTranscript(echo) = %s, want echo", got)
	}
	if got := rt.gateTranscript("明天天气怎么样", nil); got != GateAddress {
		t.Fatalf("gateTranscript(normal) = %s, want addressed", got)
	}
}
