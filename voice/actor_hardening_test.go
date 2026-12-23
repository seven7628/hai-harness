package voice

import (
	"fmt"
	"testing"
	"time"
)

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
