package voice

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// 播报期的关键字打断（P1 barge-in，保守档）：
//
//	· 会话开 BargeIn 时，播报期麦克风不再被丢，而是进 bargein 引擎；
//	· 增量转写出现关键字（停一下/别说了…）→ 打断当前回复（user_barge_in）
//	  并把打断前的缓冲音频起成新一句（新 turn）；
//	· 转写文本若整段来自助手自己正在说的话（外放回声）→ 不触发。
func TestActorBargeInKeywordInterruptsPlayback(t *testing.T) {
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true
		c.PartialASRInterval = 600 * time.Millisecond
		c.PartialASRMinAudio = 100 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "好的，我马上处理。"}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "好的，我马上处理。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	sendInput(t, rt, "in_barge")
	asr.Enqueue(scriptedText("停一下")) // 播报期增量转写给到的文本
	for i := 0; i < 120; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_barge", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(4 * time.Millisecond)
	}
	ev := out.waitControl(t, "voice.barge_in", 2*time.Second)
	if got := ev.Payload["keyword"]; got != "停一下" {
		t.Fatalf("barge_in keyword = %v, want 停一下", got)
	}
	if got := ev.Payload["reason"]; got != "keyword" {
		t.Fatalf("barge_in reason = %v, want keyword", got)
	}
	// 当前回复必须被打断（原因 user_barge_in）。
	snap, err := rt.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	lr := snap.Ledger.Response(responseID)
	if lr == nil || lr.Delivery != DeliveryInterrupted {
		t.Fatalf("ledger delivery after barge-in = %+v, want interrupted", lr)
	}
	// 打断的那句话成为新的一句：新 turn 落在同一个 input 上。
	var newTurn *VoiceTurn
	for _, tn := range snap.Turns {
		if tn.InputID == "in_barge" {
			newTurn = tn
		}
	}
	if newTurn == nil {
		t.Fatalf("barge-in did not start a new turn on in_barge: %+v", snap.Turns)
	}
}

// 回声不触发：助手自己说的内容被麦克风录回来转写成同一段文字，不算用户打断。
func TestActorBargeInIgnoresAssistantEcho(t *testing.T) {
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true
		c.PartialASRInterval = 600 * time.Millisecond
		c.PartialASRMinAudio = 100 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "好的，我马上停止这个任务。"}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "好的，我马上停止这个任务。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	sendInput(t, rt, "in_echo")
	asr.Enqueue(scriptedText("我马上停止这个任务")) // 助手自己的话（含「停止」）
	for i := 0; i < 120; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_echo", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(4 * time.Millisecond)
	}
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.barge_in" {
			t.Fatalf("echo must not trigger barge-in: %+v", ev.Payload)
		}
	}
	snap, _ := rt.Snapshot(context.Background())
	if lr := snap.Ledger.Response(responseID); lr == nil || lr.Delivery == DeliveryInterrupted {
		t.Fatalf("echo interrupted the response: %+v", lr)
	}
}

// 播报正常结束后的 250ms 是回声尾巴：这段时间的麦克风帧不进 VAD（否则外放余音会
// 起一个 TooShort 的假回合）；超过之后恢复正常收音。
func TestActorBargeInEchoGraceAfterPlayback(t *testing.T) {
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true
		c.PartialASRInterval = 600 * time.Millisecond
		c.PartialASRMinAudio = 100 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "好的。"}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "好的。", 500)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	sendInput(t, rt, "in_tail")
	mark := len(out.eventsSnapshot())
	for i := 0; i < 20; i++ { // 回声尾巴：结束前 20 帧不该起回合
		if err := rt.Send(MsgAudioFrame{InputID: "in_tail", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "completed", PlayedMs: 500, AudioPositionMs: 500, PlaybackEpoch: 1}})
	for i := 0; i < 5; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_tail", Data: loudFrames(1)})
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(30 * time.Millisecond)
	for _, ev := range out.eventsSnapshot()[mark:] {
		if ev.Type == "voice.speech.started" {
			t.Fatalf("echo tail started a turn: %+v", ev.Payload)
		}
	}
	time.Sleep(300 * time.Millisecond) // 过了 grace 窗口
	for i := 0; i < 20; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_tail", Data: loudFrames(1)})
		time.Sleep(2 * time.Millisecond)
	}
	out.waitControl(t, "voice.speech.started", 2*time.Second)
}

// fixtureSpeechPCM 读真实录音（fixtures/short.wav，16k 单声道）截前 1.5s 当「用户开口」；
// 机器上没有 fixtures 时 skip（与 vad_fixture_test 同一约定）。
func fixtureSpeechPCM(t *testing.T, limitMs int) []byte {
	t.Helper()
	path := filepath.Join(fixtureDir(), "short.wav")
	if _, err := os.Stat(path); err != nil {
		t.Skipf("fixtures not available at %s: %v", fixtureDir(), err)
	}
	pcm, rate := readWAVPCM16(t, path)
	if rate != 16000 {
		t.Fatalf("fixture sample rate = %d, want 16000", rate)
	}
	if max := rate * 2 * limitMs / 1000; len(pcm) > max {
		pcm = pcm[:max]
	}
	return pcm
}

// 客户端声明 AEC（input.started 带 AEC）+ 用户真的开口（真实录音）：融合路
// （Silero 语音概率 + 频谱 + 回声门）持续够 bargeInMinSpeechMs 就直接打断，
// 不需要说关键字 —— 这就是全双工打断。
func TestActorBargeInFusedInterruptsOnSpeechWithAEC(t *testing.T) {
	pcm := fixtureSpeechPCM(t, 1500)
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true
		c.BargeInVAD = true
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "好的，我马上处理。"}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "好的，我马上处理。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	if err := rt.Send(MsgInputStarted{InputID: "in_fused",
		Format: AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}, AEC: true}); err != nil {
		t.Fatalf("Send input started: %v", err)
	}
	const frameBytes = 640
	for off := 0; off+frameBytes <= len(pcm); off += frameBytes {
		if err := rt.Send(MsgAudioFrame{InputID: "in_fused", Data: pcm[off : off+frameBytes]}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	ev := out.waitControl(t, "voice.barge_in", 2*time.Second)
	if got := ev.Payload["reason"]; got != "fused" {
		t.Fatalf("barge_in reason = %v, want fused", got)
	}
	if kw, _ := ev.Payload["keyword"].(string); kw != "" {
		t.Fatalf("fused trigger must not carry a keyword: %q", kw)
	}
	snap, err := rt.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if lr := snap.Ledger.Response(responseID); lr == nil || lr.Delivery != DeliveryInterrupted {
		t.Fatalf("ledger delivery after fused barge-in = %+v, want interrupted", lr)
	}
}

// 客户端没声明 AEC（老客户端/平台不支持）：只认关键字 —— 同一段真实人声也不开
// 融合路，否则外放 TTS 回来（Silero p≈0.96）一播报就自打断。
func TestActorBargeInFusedRequiresAEC(t *testing.T) {
	pcm := fixtureSpeechPCM(t, 1500)
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true
		c.BargeInVAD = true // 开了 VAD 自动打断，但客户端没声明 AEC → 仍只认关键字
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "好的，我马上处理。"}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "好的，我马上处理。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	sendInput(t, rt, "in_noaec") // AEC=false（默认）
	const frameBytes = 640
	for off := 0; off+frameBytes <= len(pcm); off += frameBytes {
		if err := rt.Send(MsgAudioFrame{InputID: "in_noaec", Data: pcm[off : off+frameBytes]}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.barge_in" {
			t.Fatalf("no-AEC session must stay keyword-only: %+v", ev.Payload)
		}
	}
	snap, _ := rt.Snapshot(context.Background())
	if lr := snap.Ledger.Response(responseID); lr == nil || lr.Delivery == DeliveryInterrupted {
		t.Fatalf("no-AEC session interrupted the response: %+v", lr)
	}
}

// 有 AEC 的融合路下，播报期没人说话（Silero 不把 440Hz 正弦当人声）就不跑打断
// ASR：本机 mlx_audio.server 的 ASR 与 TTS 串行共享同一个推理 worker，空转的
// 打断转写会抢占 TTS 生成，把流式播报拖出卡顿（2026-12 报障）。
func TestActorBargeInFusedSkipsASRWhenNoSpeech(t *testing.T) {
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true
		c.BargeInVAD = true
		c.PartialASRInterval = 600 * time.Millisecond
		c.PartialASRMinAudio = 100 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "好的，我马上处理。"}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "好的，我马上处理。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	baseline := asr.Calls()
	if err := rt.Send(MsgInputStarted{InputID: "in_silent",
		Format: AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}, AEC: true}); err != nil {
		t.Fatalf("Send input started: %v", err)
	}
	// 30 帧 = 600ms 播报期音频（> PartialASRMinAudio 100ms；门槛不过时第一发就会打 ASR）。
	for i := 0; i < 30; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_silent", Data: loudFrames(1)}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(4 * time.Millisecond)
	}
	if got := asr.Calls() - baseline; got != 0 {
		reqs := asr.Requests()
		t.Fatalf("barge-in ASR ran %d times during non-speech playback, want 0 (shares the TTS inference worker); reqs=%+v", got, reqs[len(reqs)-got:])
	}
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.barge_in" {
			t.Fatalf("non-speech must not trigger barge_in: %+v", ev.Payload)
		}
	}
}

// VAD 自动打断是 opt-in：即使客户端声明了 AEC，只要会话没开 BargeInVAD（默认关），
// 播报期真实人声也不走融合路 —— 外放 + 开放空间下它就是靠不住（2026-12 报障）。
func TestActorBargeInFusedRequiresOptInVAD(t *testing.T) {
	pcm := fixtureSpeechPCM(t, 1500)
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true // BargeInVAD 保持默认 false
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "好的，我马上处理。"}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "好的，我马上处理。", 3000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: responseID, Generation: 1, ChunkID: "seg_1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(responseID)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	if err := rt.Send(MsgInputStarted{InputID: "in_optin",
		Format: AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20}, AEC: true}); err != nil {
		t.Fatalf("Send input started: %v", err)
	}
	const frameBytes = 640
	for off := 0; off+frameBytes <= len(pcm); off += frameBytes {
		if err := rt.Send(MsgAudioFrame{InputID: "in_optin", Data: pcm[off : off+frameBytes]}); err != nil {
			t.Fatalf("Send frame: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.barge_in" {
			t.Fatalf("BargeInVAD=false must stay keyword-only: %+v", ev.Payload)
		}
	}
	snap, _ := rt.Snapshot(context.Background())
	if lr := snap.Ledger.Response(responseID); lr == nil || lr.Delivery == DeliveryInterrupted {
		t.Fatalf("VAD opt-in off still interrupted: %+v", lr)
	}
}
