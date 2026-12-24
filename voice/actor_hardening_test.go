package voice

import (
	"fmt"
	"testing"
	"time"
)

// waitControlMatching 轮询控制事件直到出现匹配 predicate 的一条。
func waitControlMatching(t *testing.T, out *fakeOut, typ string, match func(ControlEvent) bool, timeout time.Duration) ControlEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, ev := range out.eventsSnapshot() {
			if ev.Type == typ && match(ev) {
				return ev
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for control %q (matched); got %v", typ, controlTypes(out.eventsSnapshot()))
	return ControlEvent{}
}

// 响应音频已全部投递、但客户端从未回报播放（playback.started）时，看门狗必须把它判
// playback_timeout 并推进到下一条排队的响应 —— 否则这条响应永远占着 ActiveResponseID，
// 后续响应全部被饿死（2026-12 卡死：delivery=delivered/playback=idle 挂了 89s）。
func TestPlaybackTimeoutUnblocksQueuedResponse(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"), func(cfg *SessionConfig) {
		cfg.DeliveryCreditTimeout = 80 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	turnID, responseID := setupActiveResponse(t, rt, out, agent, speech)

	now := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "第一句。", Sequence: 1, Timestamp: now}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "第一句。", Complete: true, Timestamp: now}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "第一句。", 1000)
	sendTaskCompleted(t, rt, "task_1", responseID, 1, now)
	out.waitAudio(t, 1, 2*time.Second) // 投递完成，但没有任何 playback.* 回报
	// 客户端收到了音频（chunk_ack 会回收投递额度），却始终没有开始播放。
	_ = rt.Send(MsgChunkAck{ResponseID: responseID, ChunkSeq: 1, Generation: 1})

	// 同一 turn 的第二轮（如工具调用后的第二段回答）排队等 ActiveResponseID。
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseStartedEv, TurnID: turnID, RunID: "run_1", ResponseID: "resp_2", Model: "test-model"}})
	now2 := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: "resp_2", Text: "第二句。", Sequence: 1, Timestamp: now2}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: "resp_2", Text: "第二句。", Complete: true, Timestamp: now2}})
	sendReadyChunk(t, rt, "task_2", "seg_2", "resp_2", 2, 1, "第二句。", 1000)

	failed := waitControlMatching(t, out, "voice.response.failed", func(ev ControlEvent) bool {
		return ev.Payload["response_id"] == responseID
	}, 2*time.Second)
	if failed.Payload["code"] != "playback_timeout" {
		t.Fatalf("code = %v, want playback_timeout", failed.Payload["code"])
	}
	audio := out.waitAudio(t, 2, 2*time.Second)
	if audio[1].ResponseID != "resp_2" {
		t.Fatalf("second audio response = %q, want resp_2", audio[1].ResponseID)
	}
}

// 非流式 chunk 投递后既没有 chunk_ack 也没有播放回报：额度回收后响应仍卡着没有结束，
// 必须升级成投递失败并推进到下一条排队的响应。
func TestCreditTimeoutStalledResponseAdvances(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"), func(cfg *SessionConfig) {
		cfg.MaxInFlightChunks = 1
		cfg.DeliveryCreditTimeout = 60 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	turnID, responseID := setupActiveResponse(t, rt, out, agent, speech)

	now := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "第一句。", Sequence: 1, Timestamp: now}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "第一句。", Complete: true, Timestamp: now}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "第一句。", 1000)
	out.waitAudio(t, 1, 2*time.Second) // 不 chunk_ack、不回报播放

	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseStartedEv, TurnID: turnID, RunID: "run_1", ResponseID: "resp_2", Model: "test-model"}})
	now2 := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: "resp_2", Text: "第二句。", Sequence: 1, Timestamp: now2}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: "resp_2", Text: "第二句。", Complete: true, Timestamp: now2}})
	sendReadyChunk(t, rt, "task_2", "seg_2", "resp_2", 2, 1, "第二句。", 1000)

	failed := waitControlMatching(t, out, "voice.response.failed", func(ev ControlEvent) bool {
		return ev.Payload["response_id"] == responseID
	}, 2*time.Second)
	if failed.Payload["code"] != "delivery_timeout" {
		t.Fatalf("code = %v, want delivery_timeout", failed.Payload["code"])
	}
	audio := out.waitAudio(t, 2, 2*time.Second)
	if audio[1].ResponseID != "resp_2" {
		t.Fatalf("second audio response = %q, want resp_2", audio[1].ResponseID)
	}
}

// A lost chunk_ack/playback event must not wedge the response forever: the
// per-chunk delivery credit is reclaimed after DeliveryCreditTimeout and the
// next ready chunk is dispatched.
func TestDeliveryCreditTimeoutRecovers(t *testing.T) {
	rt, agent, speech, out, _ := newTestRuntime(t, newFakeASR("你好。"), func(cfg *SessionConfig) {
		cfg.MaxInFlightChunks = 1
		cfg.DeliveryCreditTimeout = 40 * time.Millisecond
	})
	out.waitControl(t, "voice.session.ready", time.Second)
	_, responseID := setupActiveResponse(t, rt, out, agent, speech)
	now := time.Now()
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseDeltaEv, ResponseID: responseID, Text: "第一句。第二句。", Sequence: 1, Timestamp: now}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentResponseCompletedEv, ResponseID: responseID, Text: "第一句。第二句。", Complete: true, Timestamp: now}})
	sendReadyChunk(t, rt, "task_1", "seg_1", responseID, 1, 1, "第一句。", 1000)
	out.waitAudio(t, 1, 2*time.Second)
	// Do not ack seg_1. With MaxInFlightChunks=1, seg_2 cannot be dispatched
	// until the credit timeout reclaims seg_1.
	sendReadyChunk(t, rt, "task_1", "seg_2", responseID, 1, 2, "第二句。", 1000)
	out.waitAudio(t, 2, 2*time.Second)

	found := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !found {
		for _, ev := range out.eventsSnapshot() {
			if ev.Type == "voice.error" && ev.Payload["code"] == "delivery_timeout" {
				found = true
				break
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !found {
		t.Fatalf("missing delivery_timeout diagnostic; events=%v", controlTypes(out.eventsSnapshot()))
	}
}

// voice.global is reused for the process lifetime; terminal history must stay
// bounded so ledger snapshots / resume frames do not grow without bound.
func TestPruneHistoryBoundsLongSession(t *testing.T) {
	session := &VoiceSession{
		ID: "vs_long", Turns: map[string]*VoiceTurn{}, Responses: map[string]*VoiceResponse{},
		Interrupts: map[string]*InterruptRecord{},
	}
	r := &Runtime{
		session: session, ledger: NewLedger("vs_long"),
		responseEnded: map[string]bool{}, turnRunEnded: map[string]bool{}, turnCompletedSent: map[string]bool{},
		turnByRun: map[string]string{}, turnByResponse: map[string]string{},
		taskToResponse: map[string]string{}, taskCompleted: map[string]bool{},
		loadingChunks: map[string]bool{}, segToChunk: map[string]string{},
		inFlight: map[string]bool{}, creditTimers: map[string]*time.Timer{},
		latency: map[string]*latencyTrack{}, pendingCancel: map[string]InterruptReason{},
		asrStarted: map[string]bool{},
	}
	const total = 60
	for i := 0; i < total; i++ {
		tid := fmt.Sprintf("turn_%03d", i)
		rid := fmt.Sprintf("resp_%03d", i)
		session.Turns[tid] = &VoiceTurn{ID: tid, Status: TurnCompleted}
		session.TurnOrder = append(session.TurnOrder, tid)
		session.Responses[rid] = &VoiceResponse{ID: rid, TurnID: tid, Delivery: DeliveryFailed}
		session.ResponseOrder = append(session.ResponseOrder, rid)
		ir := &InterruptRecord{ID: fmt.Sprintf("int_%03d", i)}
		session.Interrupts[ir.ID] = ir
		session.InterruptOrder = append(session.InterruptOrder, ir.ID)
		r.ledger.EnsureResponse(ResponseRecord{ResponseID: rid, TurnID: tid, Delivery: DeliveryFailed})
		r.ledger.RecordInput(InputRecord{InputID: fmt.Sprintf("in_%03d", i)})
		r.taskToResponse[fmt.Sprintf("task_%03d", i)] = rid
		r.turnByResponse[rid] = tid
	}
	session.ActiveResponseID = fmt.Sprintf("resp_%03d", total-1)
	session.ActiveTurnID = fmt.Sprintf("turn_%03d", total-1)

	r.pruneHistory()

	if got := len(session.TurnOrder); got > maxSessionTurns {
		t.Fatalf("TurnOrder=%d > %d", got, maxSessionTurns)
	}
	if got := len(session.ResponseOrder); got > maxSessionResponses {
		t.Fatalf("ResponseOrder=%d > %d", got, maxSessionResponses)
	}
	if got := len(session.InterruptOrder); got > maxSessionInterrupts {
		t.Fatalf("InterruptOrder=%d > %d", got, maxSessionInterrupts)
	}
	if _, ok := session.Turns["turn_000"]; ok {
		t.Fatal("oldest turn should be pruned")
	}
	if _, ok := session.Responses["resp_000"]; ok {
		t.Fatal("oldest response should be pruned")
	}
	newestTurn := fmt.Sprintf("turn_%03d", total-1)
	newestResp := fmt.Sprintf("resp_%03d", total-1)
	if session.Turns[newestTurn] == nil || session.Responses[newestResp] == nil {
		t.Fatal("newest active entries must be kept")
	}
	if got := len(r.ledger.Order); got > maxLedgerResponses {
		t.Fatalf("ledger.Order=%d > %d", got, maxLedgerResponses)
	}
	if got := len(r.ledger.Inputs); got > maxLedgerInputs {
		t.Fatalf("ledger.Inputs=%d > %d", got, maxLedgerInputs)
	}
	if len(r.taskToResponse) > maxSessionResponses {
		t.Fatalf("taskToResponse leaked: %d", len(r.taskToResponse))
	}
}
