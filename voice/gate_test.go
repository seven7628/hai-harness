package voice

import (
	"context"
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
			in:   GateInput{Text: "我马上处理", OutputEndedAt: now.Add(-500 * time.Millisecond), RecentAssistantTexts: []string{"好的，我马上处理。"}, Now: now},
			want: GateEcho,
		},
		{
			name: "echo window expired",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "我马上处理", OutputEndedAt: now.Add(-5 * time.Second), RecentAssistantTexts: []string{"好的，我马上处理。"}, Now: now},
			want: GateAddress,
		},
		{
			// 常见短回答（「继续」「开心」「打开设置」）常整段落进助手刚说的问句里：
			// 不能当回声吞掉（播报结束 2s 内用户正常回答必须提交）。
			name: "short reply not treated as echo",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "继续", OutputEndedAt: now.Add(-800 * time.Millisecond), RecentAssistantTexts: []string{"要我现在继续吗？"}, Now: now},
			want: GateAddress,
		},
		{
			name: "four char reply not treated as echo",
			cfg:  GateConfig{Echo: true},
			in:   GateInput{Text: "打开设置", OutputEndedAt: now.Add(-800 * time.Millisecond), RecentAssistantTexts: []string{"要我帮你打开设置吗？"}, Now: now},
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
			name: "echo wins over low confidence",
			cfg:  GateConfig{Echo: true, LowConfidence: 0.4},
			in:   GateInput{Text: "我马上处理", Confidence: conf(0.1), OutputActive: true, RecentAssistantTexts: []string{"好的，我马上处理。"}, Now: now},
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

// 播报刚结束 2s 内的话筒内容若整段来自助手刚说的话：actor 必须按 echo 忽略。
// 回归：outputEndedAt 只在「播报期来了麦克风帧」时才被写、播报结束 250ms 后又被清零，
// 真实半双工（播报期无输入帧）与播报后正常收音都拿不到时间戳 → 回声直接进了 LLM。
func TestActorGateEchoAfterPlaybackEnded(t *testing.T) {
	asr := newFakeASR("备用").Enqueue(scriptedText("开始。"), scriptedText("我马上处理"))
	rt, agent, _, out, _ := newTestRuntime(t, asr, func(cfg *SessionConfig) {
		cfg.Gate = GateConfig{Echo: true}
	})
	out.waitControl(t, "voice.session.ready", time.Second)

	sendSpeechAndStop(t, rt, "in_echo0", 12)
	out.waitControl(t, "voice.turn.committed", 2*time.Second)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) == 1 && s.Turns[0].Status == TurnProcessing
	}, 2*time.Second)
	snap, _ := rt.Snapshot(context.Background())
	turnID := snap.Turns[0].ID

	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseStartedEv, TurnID: turnID, RunID: "run_1", ResponseID: "resp_echo", Model: "test-model"}})
	started := out.waitControl(t, "voice.response.started", 2*time.Second)
	respID, _ := started.Payload["response_id"].(string)
	gen, _ := started.Payload["generation"].(uint64)
	if respID == "" || gen == 0 {
		t.Fatalf("response.started payload = %+v", started.Payload)
	}
	const reply = "好的，我马上处理这件事。"
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: respID, Text: reply}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: respID, Text: reply, Complete: true}})
	sendReadyChunk(t, rt, "task_echo", "seg_echo", respID, gen, 1, reply, 1000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_echo", respID, gen, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: respID, Generation: gen, ChunkID: "seg_echo", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: respID, Generation: gen, ChunkID: "seg_echo", ChunkSeq: 1, Status: "progress", PlayedMs: 400, AudioPositionMs: 400, PlaybackEpoch: 1}})
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: respID, Generation: gen, ChunkID: "seg_echo", ChunkSeq: 1, Status: "completed", PlayedMs: 1000, AudioPositionMs: 1000, PlaybackEpoch: 1}})
	out.waitControl(t, "voice.response.ended", 2*time.Second)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentRunEndedEv, TurnID: turnID, RunID: "run_1", Status: "completed"}})
	out.waitControl(t, "voice.turn.completed", 2*time.Second)

	// 播报结束 300ms 后麦克风重新收音（期间有帧流过），用户/外放说出助手刚说过的话。
	sendInput(t, rt, "in_echo1")
	for i := 0; i < 6; i++ { // 6 × 50ms = 300ms：越过 250ms 回声尾巴，但仍在 gate 的 2s 窗内
		_ = rt.Send(MsgAudioFrame{InputID: "in_echo1", Data: silenceFrames1()})
		time.Sleep(50 * time.Millisecond)
	}
	for i := 0; i < 15; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_echo1", Data: loudFrames(1)})
		time.Sleep(8 * time.Millisecond)
	}
	_ = rt.Send(MsgInputStopped{InputID: "in_echo1", Reason: "ptt"})
	ignored := out.waitControl(t, "voice.turn.ignored", 2*time.Second)
	if got := ignored.Payload["reason"]; got != string(GateEcho) {
		t.Fatalf("ignored reason = %v, want echo", got)
	}
	if got := len(agent.submitsSnapshot()); got != 1 {
		t.Fatalf("agent submits = %d, want 1 (echo must not reach LLM)", got)
	}
}
