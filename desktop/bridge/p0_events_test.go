package main

import (
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// P0：LLMCancelled 结算一次（带 response_id 的 LLMError{aborted} 不重复记账），
// 主 assistant 块收口并带 partial 正文；旧日志（无 response_id）保持旧路径。
func TestP0ReducerLLMCancelledSettlesOnce(t *testing.T) {
	ts := time.Now().Add(-time.Minute)
	u := &core.Usage{Input: 100, Output: 20}

	r := NewViewReducer()
	mustApply(t, r, evAgentStart(t, "r1", "", "主会话", "", ts))
	mustApply(t, r, evLLMStart(t, "r1", "q1", "m1", ts))
	mustApply(t, r, &events.ContentChunk{
		RunId: "r1", ResponseId: "resp_1", Sequence: 1, RequestId: "q1",
		Index: 0, Content: "hel", Timestamp: ts.Add(time.Second), EventType: events.ContentChunkType,
	})
	mustApply(t, r, &events.LLMError{
		RunId: "r1", ResponseId: "resp_1", RequestId: "q1", Model: "m1",
		Message: "context canceled", Attempt: 1, MaxAttempts: 3, WillRetry: false,
		ErrorKind: "aborted", Usage: u, Timestamp: ts.Add(2 * time.Second), EventType: events.LLMErrorType,
	})
	mustApply(t, r, &events.LLMCancelled{
		RunId: "r1", ResponseId: "resp_1", RequestId: "q1", Reason: events.CancelReasonUserStop,
		Content: "hello", Usage: u, Timestamp: ts.Add(2 * time.Second), EventType: events.LLMCancelledType,
	})
	mustApply(t, r, &events.AgentEnd{
		RunId: "r1", FinishReason: core.FinishReasonAbort,
		CancelReason: events.CancelReasonUserStop, CancelScope: events.CancelScopeLLMOnly,
		Timestamp: ts.Add(3 * time.Second), EventType: events.AgentEndType,
	})

	cp := r.Snapshot()
	if len(cp.Turns) != 1 {
		t.Fatalf("turns = %d, want 1（取消只记一次）", len(cp.Turns))
	}
	if cp.Turns[0].FinishReason != string(core.FinishReasonAbort) {
		t.Fatalf("turn finish_reason = %q", cp.Turns[0].FinishReason)
	}
	if cp.Usage.Input != 100 || cp.Usage.Output != 20 {
		t.Fatalf("usage = %+v, want once (100/20)", cp.Usage)
	}
	var assistant *Block
	for i := range cp.Blocks {
		if cp.Blocks[i].Kind == blockKindAssistant {
			assistant = &cp.Blocks[i]
		}
	}
	if assistant == nil || assistant.Text != "hello" || !assistant.Settled {
		t.Fatalf("assistant block = %+v, want settled text=hello", assistant)
	}
	for _, d := range cp.Diagnostics {
		if d.EventType == string(events.LLMCancelledType) {
			t.Fatalf("llm_cancelled 落进了未知事件诊断: %+v", d)
		}
	}
}

func TestP0ReducerOldLLMErrorAbortedStillSettles(t *testing.T) {
	ts := time.Now().Add(-time.Minute)
	u := &core.Usage{Input: 50, Output: 5}
	r := NewViewReducer()
	mustApply(t, r, evAgentStart(t, "r1", "", "主会话", "", ts))
	mustApply(t, r, evLLMStart(t, "r1", "q1", "m1", ts))
	mustApply(t, r, &events.LLMError{
		RunId: "r1", RequestId: "q1", Model: "m1", Message: "context canceled",
		Attempt: 1, WillRetry: false, ErrorKind: "aborted", Usage: u,
		Timestamp: ts.Add(time.Second), EventType: events.LLMErrorType,
	})
	cp := r.Snapshot()
	if len(cp.Turns) != 1 || cp.Usage.Input != 50 {
		t.Fatalf("legacy llm_error aborted should still settle: turns=%d usage=%+v", len(cp.Turns), cp.Usage)
	}
}

func TestP0ReducerToolApprovalResolvedExplicit(t *testing.T) {
	ts := time.Now()
	r := NewViewReducer()
	mustApply(t, r, &events.ToolApprovalRequested{
		RunId: "r1", Id: "c1", Name: "bash", Timestamp: ts, EventType: events.ToolApprovalType,
	})
	mustApply(t, r, &events.ToolApprovalResolved{
		RunId: "r1", Id: "c1", Name: "bash", Decision: events.ApprovalDecisionCancelled,
		Reason: "context canceled", Timestamp: ts, EventType: events.ToolApprovalResolvedType,
	})
	for _, d := range r.Snapshot().Diagnostics {
		if d.EventType == string(events.ToolApprovalResolvedType) {
			t.Fatalf("tool_approval_resolved 落进了未知事件诊断: %+v", d)
		}
	}
}

func TestP0ParseLegacyNewEvents(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	for _, line := range []string{
		`{"event_type":"llm_cancelled","run_id":"r1","response_id":"resp_1","reason":"user_stop","content":"x","reasoning":"y","timestamp":"2023-11-14T22:13:20Z"}`,
		`{"event_type":"tool_approval_resolved","run_id":"r1","id":"c1","name":"bash","decision":"cancelled","timestamp":"2023-11-14T22:13:20Z"}`,
		`{"event_type":"voice_event","kind":"speech","payload":{"type":"speech.segment.ready"},"timestamp":"2023-11-14T22:13:20Z"}`,
	} {
		ev, err := parseLegacyEvent(line)
		if err != nil || ev == nil {
			t.Fatalf("parseLegacyEvent(%s) = %v, %v", line, ev, err)
		}
	}
	_ = ts
}

// P0：metrics 口径 —— 取消（llm_cancelled）单列 attempt_aborted，不计 attempt_failed。
func TestP0EmitMetricsCancelNotFailed(t *testing.T) {
	store := testStore(t)
	buf := &syncBuf{}
	bs := &bridgeSession{
		id: "s-metrics", workspace: "/ws", provider: "deepseek",
		out: newOut(buf), metrics: store, reducer: NewViewReducer(),
	}
	u := core.Usage{Input: 10, Output: 2}
	bs.emit(&events.LLMError{
		RunId: "r1", ResponseId: "resp_1", RequestId: "q1", Model: "deepseek-v4-flash",
		Message: "context canceled", Attempt: 1, WillRetry: false, ErrorKind: "aborted",
		Usage: &u, Timestamp: time.Now(), EventType: events.LLMErrorType,
	})
	bs.emit(&events.LLMCancelled{
		RunId: "r1", ResponseId: "resp_1", RequestId: "q1", Reason: events.CancelReasonUserStop,
		Content: "x", Usage: &u, Timestamp: time.Now(), EventType: events.LLMCancelledType,
	})
	rep, err := store.Aggregate(MetricsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Stats.FailedAttempts != 0 {
		t.Fatalf("FailedAttempts = %d, want 0（取消不计 attempt_failed）", rep.Stats.FailedAttempts)
	}
	if rep.Stats.AbortedAttempts != 1 {
		t.Fatalf("AbortedAttempts = %d, want 1（llm_cancelled 单列）", rep.Stats.AbortedAttempts)
	}
	if out := buf.String(); !strings.Contains(out, `"event_type":"llm_cancelled"`) {
		t.Fatalf("stdout 未下发 llm_cancelled: %s", out)
	}
}
