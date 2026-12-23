package mapping

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/events/integration"
)

func TestFromEventAgentResponseMapping(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	ctx := Context{EventID: "evt_test", AgentSessionID: "s1", TurnID: "turn-1", InputID: "inp-1", Timestamp: ts}

	// llm_start → response.started（response_id 优先，旧日志回退 request_id）
	evs, err := FromEvent(&events.LLMStart{
		RunId: "r1", ResponseId: "resp_1", RequestId: "req_1", Model: "m1",
		Timestamp: ts, EventType: events.LLMStartType,
	}, ctx)
	if err != nil || len(evs) != 1 {
		t.Fatalf("llm_start -> %d events, err=%v", len(evs), err)
	}
	if evs[0].Type != integration.TypeAgentResponseStarted || evs[0].EventID != "evt_test" {
		t.Fatalf("unexpected envelope: %+v", evs[0].Envelope)
	}
	if p, ok := evs[0].Payload.(integration.AgentResponseStarted); !ok || p.ResponseID != "resp_1" || p.Model != "m1" {
		t.Fatalf("unexpected payload: %+v", evs[0].Payload)
	}
	if err := evs[0].Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}

	// content_chunk → content.delta：优先 Sequence，旧日志用 Index+1
	evs, _ = FromEvent(&events.ContentChunk{
		RunId: "r1", ResponseId: "resp_1", Sequence: 3, Index: 99, Content: "你",
		Timestamp: ts, EventType: events.ContentChunkType,
	}, ctx)
	if len(evs) != 1 {
		t.Fatalf("content_chunk -> %d", len(evs))
	}
	p := evs[0].Payload.(integration.AgentResponseContentDelta)
	if p.Sequence != 3 || evs[0].Sequence != 3 || p.Delta != "你" {
		t.Fatalf("content delta = %+v / seq=%d", p, evs[0].Sequence)
	}
	// 同一 Response 的相邻 chunk 必须拿到不同 EventID（否则接收方幂等表吞增量）。
	evs2, _ := FromEvent(&events.ContentChunk{
		RunId: "r1", ResponseId: "resp_1", Sequence: 4, Index: 100, Content: "好",
		Timestamp: ts, EventType: events.ContentChunkType,
	}, ctx)
	if len(evs2) != 1 || evs2[0].EventID == evs[0].EventID {
		t.Fatalf("chunk EventID 重复: %q vs %q", evs[0].EventID, evs2[0].EventID)
	}
	evs, _ = FromEvent(&events.ContentChunk{
		RunId: "r1", RequestId: "req_old", Index: 4, Content: "x",
		Timestamp: ts, EventType: events.ContentChunkType,
	}, ctx)
	p = evs[0].Payload.(integration.AgentResponseContentDelta)
	if p.ResponseID != "req_old" || p.Sequence != 5 {
		t.Fatalf("legacy fallback = %+v", p)
	}

	// reasoning_chunk 默认不进 Speech
	if evs, _ := FromEvent(&events.ReasoningChunk{RunId: "r1", Timestamp: ts, EventType: events.ReasoningChunkType}, ctx); len(evs) != 0 {
		t.Fatalf("reasoning_chunk should not map, got %d", len(evs))
	}

	// llm_end → content.completed + response.completed（两条）
	u := &core.Usage{Input: 10, Output: 2}
	evs, _ = FromEvent(&events.LLMEnd{
		RunId: "r1", ResponseId: "resp_1", RequestId: "req_1", Content: "完成",
		FinishReason: core.FinishReasonStop, Usage: u, Timestamp: ts, EventType: events.LLMEndType,
	}, ctx)
	if len(evs) != 2 {
		t.Fatalf("llm_end -> %d events, want 2", len(evs))
	}
	if evs[0].Type != integration.TypeAgentResponseContentCompleted || evs[1].Type != integration.TypeAgentResponseCompleted {
		t.Fatalf("types = %q / %q", evs[0].Type, evs[1].Type)
	}
	if evs[0].EventID == evs[1].EventID {
		t.Fatalf("两条映射事件必须有不同 EventID: %q", evs[0].EventID)
	}
	for _, e := range evs {
		if err := e.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
	}

	// llm_error：will_retry=true 不映射；取消类不映射；最终失败映射 response.failed
	if evs, _ := FromEvent(&events.LLMError{RunId: "r1", ResponseId: "resp_1", WillRetry: true, Timestamp: ts, EventType: events.LLMErrorType}, ctx); len(evs) != 0 {
		t.Fatalf("retryable llm_error should not map, got %d", len(evs))
	}
	if evs, _ := FromEvent(&events.LLMError{RunId: "r1", ResponseId: "resp_1", ErrorKind: "aborted", Timestamp: ts, EventType: events.LLMErrorType}, ctx); len(evs) != 0 {
		t.Fatalf("aborted llm_error should not map as failed, got %d", len(evs))
	}
	evs, _ = FromEvent(&events.LLMError{RunId: "r1", ResponseId: "resp_1", ErrorKind: "permanent", Message: "boom", Timestamp: ts, EventType: events.LLMErrorType}, ctx)
	if len(evs) != 1 || evs[0].Type != integration.TypeAgentResponseFailed {
		t.Fatalf("final llm_error -> %+v", evs)
	}
}

func TestFromEventCancelledAndRunEnd(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	ctx := Context{AgentSessionID: "s1", TurnID: "turn-1", Timestamp: ts}

	evs, _ := FromEvent(&events.LLMCancelled{
		RunId: "r1", ResponseId: "resp_1", RequestId: "req_1", Reason: "user_barge_in",
		Content: "半句", Reasoning: "想", Timestamp: ts, EventType: events.LLMCancelledType,
	}, ctx)
	if len(evs) != 2 {
		t.Fatalf("llm_cancelled -> %d events, want 2", len(evs))
	}
	cc, ok := evs[0].Payload.(integration.AgentResponseContentCompleted)
	if !ok || !cc.Partial || cc.Content != "半句" {
		t.Fatalf("content.completed = %+v", evs[0].Payload)
	}
	cancelled, ok := evs[1].Payload.(integration.AgentResponseCancelled)
	if !ok || cancelled.Reason != "user_barge_in" || cancelled.GeneratedText != "半句" {
		t.Fatalf("response.cancelled = %+v", evs[1].Payload)
	}
	for _, e := range evs {
		if err := e.Validate(); err != nil {
			t.Fatalf("Validate: %v", err)
		}
	}

	// AgentEnd abort → run.cancelled（带 reason/scope）
	evs, _ = FromEvent(&events.AgentEnd{
		RunId: "r1", FinishReason: core.FinishReasonAbort,
		CancelReason: events.CancelReasonUserBargeIn, CancelScope: events.CancelScopeLLMOnly,
		Timestamp: ts, EventType: events.AgentEndType,
	}, ctx)
	if len(evs) != 1 || evs[0].Type != integration.TypeAgentRunCancelled {
		t.Fatalf("agent_end abort -> %+v", evs)
	}
	rc := evs[0].Payload.(integration.AgentRunCancelled)
	if rc.Reason != events.CancelReasonUserBargeIn || rc.Scope != events.CancelScopeLLMOnly {
		t.Fatalf("run.cancelled = %+v", rc)
	}
	if err := evs[0].Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
}
