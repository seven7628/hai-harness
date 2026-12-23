package events

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// P0 事件增量（03 §7.1）：新字段全部 omitempty —— 旧构造点/旧日志 JSON 逐字节不变。
func TestP0IncrementJSONCompatibility(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()

	// LLMEnd 不填 response_id：序列化里不出现该键（旧事件字节稳定）。
	raw, err := json.Marshal(&LLMEnd{
		RunId: "r1", Content: "hi", FinishReason: "stop", Model: "m",
		Timestamp: ts, EventType: LLMEndType,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "response_id") {
		t.Fatalf("omitempty 失效，空 response_id 被序列化: %s", raw)
	}
	if strings.Contains(string(raw), "cancel_") {
		t.Fatalf("llm_end 不应出现 cancel 字段: %s", raw)
	}

	// AgentStart/AgentEnd/UserInputsConsumed：空增量字段同样不出现。
	for _, ev := range []Event{
		&AgentStart{RunId: "r1", Timestamp: ts, EventType: AgentStartType},
		&AgentEnd{RunId: "r1", Timestamp: ts, EventType: AgentEndType},
		&UserInputsConsumed{SessionId: "s1", Timestamp: ts, EventType: UserInputsConsumedType},
	} {
		b, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"input_ids", "turn_id", "sources", "cancel_reason", "cancel_scope"} {
			if strings.Contains(string(b), `"`+key+`"`) {
				t.Fatalf("%T 空字段 %s 被序列化: %s", ev, key, b)
			}
		}
	}

	// 填值后出现。
	raw, _ = json.Marshal(&LLMStart{RunId: "r1", ResponseId: "resp_1", Timestamp: ts, EventType: LLMStartType})
	if !strings.Contains(string(raw), `"response_id":"resp_1"`) {
		t.Fatalf("response_id 未序列化: %s", raw)
	}
	raw, _ = json.Marshal(&AgentEnd{RunId: "r1", CancelReason: CancelReasonUserStop, CancelScope: CancelScopeLLMOnly, Timestamp: ts, EventType: AgentEndType})
	if !strings.Contains(string(raw), `"cancel_reason":"user_stop"`) || !strings.Contains(string(raw), `"cancel_scope":"llm_only"`) {
		t.Fatalf("cancel_* 未序列化: %s", raw)
	}

	// golden：不填新字段的旧构造点逐字节等于 P0 之前的 JSON（omitempty 证明）。
	golden := []struct {
		ev   Event
		want string
	}{
		{
			&LLMStart{RunId: "r1", Model: "m", Timestamp: ts, EventType: LLMStartType},
			`{"run_id":"r1","model":"m","timestamp":"2023-11-14T22:13:20Z","event_type":"llm_start"}`,
		},
		{
			&ContentChunk{RunId: "r1", RequestId: "q1", Index: 0, Content: "hi", Timestamp: ts, EventType: ContentChunkType},
			`{"run_id":"r1","request_id":"q1","index":0,"content":"hi","event_type":"content_chunk","timestamp":"2023-11-14T22:13:20Z"}`,
		},
		{
			&ReasoningChunk{RunId: "r1", RequestId: "q1", Index: 1, Content: "think", Timestamp: ts, EventType: ReasoningChunkType},
			`{"run_id":"r1","request_id":"q1","index":1,"content":"think","event_type":"reasoning_chunk","timestamp":"2023-11-14T22:13:20Z"}`,
		},
	}
	for _, g := range golden {
		got, err := json.Marshal(g.ev)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != g.want {
			t.Fatalf("%T 旧事件字节不再一致:\n got: %s\nwant: %s", g.ev, got, g.want)
		}
	}

	// chunk 的 response_id / sequence 也是 omitempty；填值后正常出现。
	raw, _ = json.Marshal(&ContentChunk{
		RunId: "r1", ResponseId: "resp_1", Sequence: 2, RequestId: "q1", Index: 1, Content: "hi",
		Timestamp: ts, EventType: ContentChunkType,
	})
	if !strings.Contains(string(raw), `"response_id":"resp_1"`) || !strings.Contains(string(raw), `"sequence":2`) {
		t.Fatalf("chunk response_id/sequence 未序列化: %s", raw)
	}
}

// TestP0LLMCancelledEventSize 记录 llm_cancelled 落 events.jsonl 的实测体积（08 §3.4）：
// 取消要保存已生成全文（权威事实），是 P0 唯一显著日志增量；这里钉住典型规模并留数。
func TestP0LLMCancelledEventSize(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	for _, runes := range []int{100, 1000} {
		raw, err := json.Marshal(&LLMCancelled{
			RunId: "r1", ResponseId: "resp_1", RequestId: "q1",
			Reason: CancelReasonUserBargeIn, Content: strings.Repeat("中", runes),
			Timestamp: ts, EventType: LLMCancelledType,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("llm_cancelled content=%d runes -> %d bytes", runes, len(raw))
		if runes == 1000 && len(raw) > 4096 {
			t.Fatalf("llm_cancelled 1000 字体积 %d 超出预期上限 4096", len(raw))
		}
	}
}

func TestP0NewEventTypesAndStamp(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	c := &LLMCancelled{
		RunId: "r1", RequestId: "q1", ResponseId: "resp_1", Reason: CancelReasonUserStop,
		Content: "partial", Reasoning: "think", Timestamp: ts, EventType: LLMCancelledType,
	}
	if c.Type() != LLMCancelledType {
		t.Fatalf("Type = %q", c.Type())
	}
	StampAgentTaskID(c, "task-1")
	if c.AgentTaskId != "task-1" {
		t.Fatalf("LLMCancelled 未盖章: %+v", c)
	}
	raw, _ := json.Marshal(c)
	for _, want := range []string{`"event_type":"llm_cancelled"`, `"response_id":"resp_1"`, `"reason":"user_stop"`, `"content":"partial"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("LLMCancelled JSON 缺 %s: %s", want, raw)
		}
	}

	r := &ToolApprovalResolved{
		RunId: "r1", Id: "call-1", Name: "bash", Decision: ApprovalDecisionCancelled,
		Reason: "context canceled", Timestamp: ts, EventType: ToolApprovalResolvedType,
	}
	if r.Type() != ToolApprovalResolvedType {
		t.Fatalf("Type = %q", r.Type())
	}
	StampAgentTaskID(r, "task-2")
	if r.AgentTaskId != "task-2" {
		t.Fatalf("ToolApprovalResolved 未盖章: %+v", r)
	}
	raw, _ = json.Marshal(r)
	for _, want := range []string{`"event_type":"tool_approval_resolved"`, `"decision":"cancelled"`, `"reason":"context canceled"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("ToolApprovalResolved JSON 缺 %s: %s", want, raw)
		}
	}
}
