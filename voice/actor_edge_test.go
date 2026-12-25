package voice

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events/integration"
)

// 无文本的 LLM 响应（纯工具调用轮等）：speech 运行时不会建 task，也就没有
// SpeechTaskCompleted —— 响应必须自己收口（delivery-only），否则永远占着
// ActiveResponseID，turn 和后续排队轮全部卡死。
func TestEmptyAgentResponseCompletesTurn(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	turnID, responseID := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{
		Kind: AgentResponseCompletedEv, TurnID: turnID, RunID: "run_1", ResponseID: responseID,
		Text: "", Complete: true,
	}})
	ended := waitControlMatching(t, out, "voice.response.ended", func(ev ControlEvent) bool {
		return ev.Payload["response_id"] == responseID
	}, time.Second)
	if got := ended.Payload["reason"]; got != "delivered" {
		t.Fatalf("response.ended reason = %v, want delivered", got)
	}
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{
		Kind: AgentRunEndedEv, TurnID: turnID, RunID: "run_1", Status: "completed",
	}})
	out.waitControl(t, "voice.turn.completed", time.Second)
}

// newQueueRuntime 起一个用 seqAgent（每次提交分配独立 run id）的 runtime。
func newQueueRuntime(t *testing.T, agent AgentBridge) (*Runtime, *fakeOut) {
	t.Helper()
	out := &fakeOut{}
	cfg := SessionConfig{
		VoiceSessionID: "vs_edge", Workspace: "/tmp/ws", AgentSessionID: "sess_edge", Mode: "realtime_voice",
		Endpointing:   EndpointingConfig{Vad: VadEnergy, FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 120, SilenceMs: 600, MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100},
		InstanceEpoch: 9, SealWindow: 50 * time.Millisecond, ASRTimeout: 2 * time.Second,
	}
	rt, err := NewRuntime(cfg, agent, &fakeSpeech{}, out, &fakeStore{}, newFakeASR("你好。"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	out.waitControl(t, "voice.session.ready", time.Second)
	return rt, out
}

// queueTwoTurns 提交第 1 轮（run_1）并在其未收尾时把第 2 轮排进 pendingSubmits。
func queueTwoTurns(t *testing.T, rt *Runtime, agent *seqAgent) (t1, t2 string) {
	t.Helper()
	sendSpeechAndStop(t, rt, "in_e1", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 1 && s.Turns[0].AgentRunID == "run_1"
	}, 2*time.Second)
	sendSpeechAndStop(t, rt, "in_e2", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 2 && s.Turns[1].Status == TurnCommitted
	}, 2*time.Second)
	if got := agent.submitCount(); got != 1 {
		t.Fatalf("queued turn submitted early: submits=%d", got)
	}
	snap, _ := rt.Snapshot(context.Background())
	return snap.Turns[0].ID, snap.Turns[1].ID
}

// run 以 aborted 结束但没有 CancelReason/Interrupt（外部中止）：cancelTurn 走
// Committed/Processing 分支后必须放行排队轮（此前漏了 flushPendingSubmits）。
func TestRunAbortedWithoutReasonFlushesQueuedTurn(t *testing.T) {
	agent := &seqAgent{}
	rt, _ := newQueueRuntime(t, agent)
	t1, _ := queueTwoTurns(t, rt, agent)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{
		Kind: AgentRunEndedEv, TurnID: t1, RunID: "run_1", Status: "aborted",
	}})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		if agent.submitCount() == 2 && len(snap.Turns) >= 2 && snap.Turns[1].AgentRunID == "run_2" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, _ := rt.Snapshot(context.Background())
	t.Fatalf("queued turn not submitted after aborted run: submits=%d turns=%s", agent.submitCount(), turnStatuses(snap))
}

// 用户按停止后轮已是 Interrupted（turn.completed 已发），run 再以 failed 结束：
// failTurn 对终态轮是 no-op，但必须放行排队轮（否则队列永久卡住）。
func TestRunFailedAfterStopFlushesQueuedTurn(t *testing.T) {
	agent := &seqAgent{}
	rt, _ := newQueueRuntime(t, agent)
	t1, _ := queueTwoTurns(t, rt, agent)
	if err := rt.Send(MsgStop{Reason: InterruptUserStop}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 2 && s.Turns[0].Status == TurnInterrupted && s.Turns[1].Status == TurnCommitted
	}, 2*time.Second)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{
		Kind: AgentRunEndedEv, TurnID: t1, RunID: "run_1", Status: "failed",
	}})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		if agent.submitCount() == 2 && len(snap.Turns) >= 2 && snap.Turns[1].AgentRunID == "run_2" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, _ := rt.Snapshot(context.Background())
	t.Fatalf("queued turn not submitted after failed run of interrupted turn: submits=%d turns=%s", agent.submitCount(), turnStatuses(snap))
}

// 说完立刻按停止（还没端点 / 端点已到但 ASR 在途）：停止必须取消这一轮，
// 不能等 ASR 回来后又提交给 agent 生成回复。
func TestStopDuringTranscribingCancelsTurn(t *testing.T) {
	asr := &blockingASR{release: make(chan struct{})}
	rt, agent, _, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	sendSpeechAndStop(t, rt, "in_tr", 12)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) == 1 && s.Turns[0].Status == TurnTranscribing
	}, 2*time.Second)
	if err := rt.Send(MsgStop{Reason: InterruptUserStop}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) == 1 && s.Turns[0].Status == TurnCancelled
	}, 2*time.Second)
	close(asr.release)
	time.Sleep(100 * time.Millisecond)
	if got := len(agent.submitsSnapshot()); got != 0 {
		t.Fatalf("stopped transcribing turn still submitted to agent: submits=%d", got)
	}
}

// 段内流式分片读盘失败：不能在「失败 → 重新 deliverReadyChunks → 再读」里忙等，
// 失败一次后跳过该 chunk，等 task 完成按 speech_no_audio 收口。
func TestPartAudioReadFailureDoesNotRetryForever(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"))
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	now := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "第一句话有点长。", Sequence: 1, Timestamp: now}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "第一句话有点长。", Complete: true, Timestamp: now}})
	speech.setReadErr(errors.New("disk error"))

	taskID, segmentID, gen, seq := "task_pf", "seg_pf", uint64(1), uint64(1)
	send := func(payload integration.Payload) {
		_ = rt.Send(MsgSpeechEvent{Event: speechEvent(t, taskID, segmentID, responseID, gen, seq, payload, time.Now())})
	}
	send(integration.SpeechTaskCreated{
		ResponseID: responseID, Generation: gen,
		Voice:  integration.VoiceSpecDTO{Provider: "mlx_audio", Model: "qwen3-tts", VoiceID: "Serena"},
		Policy: integration.SpeechPolicyDTO{FirstSegmentLength: 16, MaxWaitMs: 300, MaxConcurrent: 1},
	})
	send(integration.SpeechSegmentCreated{SegmentID: segmentID, Sequence: seq, Text: "第一句话有点长。"})
	ref, err := core.NewAudioRef(strings.Repeat("a", 64), "audio/wav", 15404, 320, "audio/wav")
	if err != nil {
		t.Fatal(err)
	}
	send(integration.SpeechSegmentAudio{
		SegmentID: segmentID, Sequence: seq, PartIndex: 0, AudioRef: ref,
		AudioFormat: integration.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1},
		OffsetMs:    0, DurationMs: 320,
	})
	waitControlMatching(t, out, "voice.response.chunk.updated", func(ev ControlEvent) bool {
		return ev.Payload["chunk_id"] == segmentID && ev.Payload["status"] == string(ChunkFailed)
	}, 2*time.Second)
	time.Sleep(80 * time.Millisecond)
	if calls := speech.readCallsSnapshot(); calls > 2 {
		t.Fatalf("failed part audio retried %d times (busy loop)", calls)
	}
	send(integration.SpeechSegmentReady{
		SegmentID: segmentID, Sequence: seq, Text: "第一句话有点长。",
		AudioRef: ref, AudioFormat: integration.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1}, DurationMs: 320,
	})
	sendTaskCompleted(t, rt, taskID, responseID, gen, time.Now())
	failed := waitControlMatching(t, out, "voice.response.failed", func(ev ControlEvent) bool {
		return ev.Payload["response_id"] == responseID
	}, 2*time.Second)
	if got := failed.Payload["code"]; got != "speech_no_audio" {
		t.Fatalf("response.failed code = %v, want speech_no_audio", got)
	}
}

// 连续听（input 跨响应不换）：上一段播报结束必须清掉 barge 缓冲/节拍/转写，
// 否则下一段播报的第一帧会带着上一段残留音频立刻触发打断 ASR。
func TestBargeStateResetsAcrossResponses(t *testing.T) {
	asr := newFakeASR("你好。")
	rt, agent, speech, out, _ := newTestRuntime(t, asr, func(c *SessionConfig) {
		c.BargeIn = true
		c.PartialASRInterval = 5 * time.Millisecond
		c.PartialASRMinAudio = 100 * time.Millisecond // 5 帧（3200B）才够一次打断 ASR
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	turnID, resp1 := setupActiveResponse(t, rt, out, agent, speech)
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: resp1, Text: "好的，我马上处理。"}})
	sendReadyChunk(t, rt, "task_br1", "seg_br1", resp1, 1, 1, "好的，我马上处理。", 1000)
	out.waitControl(t, "voice.response.chunk", 2*time.Second)
	out.waitAudio(t, 1, 2*time.Second)
	sendTaskCompleted(t, rt, "task_br1", resp1, 1, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: resp1, Generation: 1, ChunkID: "seg_br1", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response(resp1)
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	sendInput(t, rt, "in_cont")
	base := asr.Calls()
	for i := 0; i < 4; i++ { // 4 帧 = 80ms：不够一次打断 ASR，但会留在 bargeBuf 里
		_ = rt.Send(MsgAudioFrame{InputID: "in_cont", Data: loudFrames(1)})
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if asr.Calls() != base {
		t.Fatalf("barge ASR ran on 80ms audio")
	}
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: resp1, Generation: 1, ChunkID: "seg_br1", ChunkSeq: 1, Status: "completed", PlayedMs: 1000, AudioPositionMs: 1000, PlaybackEpoch: 1}})
	out.waitControl(t, "voice.response.ended", 2*time.Second)

	// 第二个响应（同一 input 保持打开，不再发 input.started）。
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseStartedEv, TurnID: turnID, RunID: "run_1", ResponseID: "resp_br2"}})
	started := waitControlMatching(t, out, "voice.response.started", func(ev ControlEvent) bool {
		return ev.Payload["response_id"] == "resp_br2"
	}, 2*time.Second)
	gen2 := started.Generation
	if gen2 == 0 {
		gen2, _ = started.Payload["generation"].(uint64)
	}
	if gen2 == 0 {
		t.Fatal("response.started missing generation")
	}
	sendReadyChunk(t, rt, "task_br2", "seg_br2", "resp_br2", gen2, 1, "继续。", 1000)
	out.waitAudio(t, 2, 2*time.Second)
	sendTaskCompleted(t, rt, "task_br2", "resp_br2", gen2, time.Now())
	_ = rt.Send(MsgPlayback{Progress: PlaybackProgress{ResponseID: "resp_br2", Generation: gen2, ChunkID: "seg_br2", ChunkSeq: 1, Status: "started", PlaybackEpoch: 1}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		lr := s.Ledger.Response("resp_br2")
		return lr != nil && lr.Playback == PlaybackPlaying
	}, 2*time.Second)

	base = asr.Calls()
	_ = rt.Send(MsgAudioFrame{InputID: "in_cont", Data: loudFrames(1)}) // 1 帧 = 20ms
	time.Sleep(40 * time.Millisecond)
	if got := asr.Calls() - base; got != 0 {
		t.Fatalf("stale barge buffer from previous response triggered ASR on 1 frame (%d calls)", got)
	}
	// 正对照：攒够本次的 100ms 后应当触发。
	for i := 0; i < 4; i++ {
		_ = rt.Send(MsgAudioFrame{InputID: "in_cont", Data: loudFrames(1)})
		time.Sleep(2 * time.Millisecond)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && asr.Calls() == base {
		time.Sleep(5 * time.Millisecond)
	}
	if asr.Calls() == base {
		t.Fatalf("barge ASR never ran after fresh 100ms audio")
	}
}

// 项目会话里有别的 run 在跑（用户同时打字）：SubmitTurn 返回 SubmitQueueFull（瞬态忙），
// actor 必须退避重试直到空闲，不能失败也不能把输入塞进正在跑的 run。
func TestUserSubmitBusyRetriesUntilAccepted(t *testing.T) {
	agent := &fakeAgent{}
	agent.submitResFn = func(call int, _ SubmitTurnRequest) (SubmitTurnResult, error) {
		if call <= 2 {
			return SubmitTurnResult{Status: SubmitQueueFull, Error: "session busy"}, nil
		}
		return SubmitTurnResult{Status: SubmitAccepted, RunID: "run_busy_ok"}, nil
	}
	rt, out := newQueueRuntime(t, agent)
	sendSpeechAndStop(t, rt, "in_busy", 15)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		if len(agent.submitsSnapshot()) >= 3 && len(snap.Turns) >= 1 && snap.Turns[0].AgentRunID == "run_busy_ok" {
			for _, ev := range out.eventsSnapshot() {
				if ev.Type == "voice.turn.failed" || ev.Type == "voice.turn.completed" {
					t.Fatalf("turn must stay active across busy retries, got %s %+v", ev.Type, ev.Payload)
				}
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _ := rt.Snapshot(context.Background())
	t.Fatalf("busy submit did not recover: submits=%d turns=%s", len(agent.submitsSnapshot()), turnStatuses(snap))
}
