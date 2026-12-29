package acp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

func TestCancelDrainsQueuedPrompts(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t, WithCancelGrace(2*time.Second))

	_, chA := c.callAsync("session/prompt", promptParams(sid, "first"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	_, chB := c.callAsync("session/prompt", promptParams(sid, "second"))
	time.Sleep(30 * time.Millisecond)
	if got := fb.callQ.pop(func(m map[string]any) bool {
		s, _ := m["type"].(string)
		return s == "ask_batch"
	}, 50*time.Millisecond); got != nil {
		t.Fatalf("second prompt must wait in queue before cancel: %v", got)
	}

	c.notify("session/cancel", map[string]any{"sessionId": sid})
	// 排队中的 prompt 直接以 cancelled 收口（不会等前一轮结束再开新 ask_batch）
	respB := awaitResponse(t, chB, "queued prompt cancelled", 2*time.Second)
	if got := awaitResultField(t, respB, "stopReason"); got != "cancelled" {
		t.Fatalf("queued prompt stopReason = %q, want cancelled", got)
	}
	fb.waitCall(t, "interrupt", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	fb.emit(sid, emitAgentEnd("r1", "abort", "", ""))
	respA := awaitResponse(t, chA, "active prompt cancelled", 2*time.Second)
	if got := awaitResultField(t, respA, "stopReason"); got != "cancelled" {
		t.Fatalf("active prompt stopReason = %q, want cancelled", got)
	}
	time.Sleep(40 * time.Millisecond)
	if got := len(fb.callsOf("ask_batch")); got != 1 {
		t.Fatalf("cancelled queued prompt must never reach bridge, ask_batch calls = %d", got)
	}
}

func TestCancelIdleSessionDoesNotCallBridgeInterrupt(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	c.notify("session/cancel", map[string]any{"sessionId": sid})
	time.Sleep(80 * time.Millisecond)
	if got := len(fb.callsOf("interrupt")); got != 0 {
		t.Fatalf("idle session/cancel must not call bridge interrupt (avoid interrupt_fallback), got %d", got)
	}
}

func TestCancelBeforeAskReturnsDefersInterrupt(t *testing.T) {
	askSeen := make(chan struct{})
	release := make(chan struct{})
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "new_session":
			id, _ := payload["id"].(string)
			ws, _ := payload["workspace"].(string)
			b, _ := json.Marshal(map[string]any{"session_id": id, "workspace": ws})
			return b, "", nil
		case "ask_batch":
			close(askSeen)
			<-release
			return json.RawMessage(`{}`), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb, WithCancelGrace(2*time.Second))
	c.initialize(nil)
	sid := c.newSession(t.TempDir())

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "slow ask"))
	select {
	case <-askSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("ask_batch not called")
	}
	c.notify("session/cancel", map[string]any{"sessionId": sid})
	time.Sleep(60 * time.Millisecond)
	if got := len(fb.callsOf("interrupt")); got != 0 {
		t.Fatalf("interrupt must wait until ask_batch returns, got %d early interrupts", got)
	}
	close(release)
	interrupt := fb.waitCall(t, "interrupt", 2*time.Second)
	if interrupt["session_id"] != sid {
		t.Fatalf("interrupt payload = %v", interrupt)
	}
	fb.emit(sid, emitAgentEnd("r1", "abort", "", ""))
	resp := awaitResponse(t, respCh, "prompt cancelled", 2*time.Second)
	if got := awaitResultField(t, resp, "stopReason"); got != "cancelled" {
		t.Fatalf("stopReason = %q, want cancelled", got)
	}
}

func TestLateUpdatesAfterCancelTimeoutDropped(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t, WithCancelGrace(60*time.Millisecond))

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "long"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	c.notify("session/cancel", map[string]any{"sessionId": sid})
	fb.waitCall(t, "interrupt", 2*time.Second)
	resp := awaitResponse(t, respCh, "grace timeout", 2*time.Second)
	if got := awaitResultField(t, resp, "stopReason"); got != "cancelled" {
		t.Fatalf("stopReason = %q, want cancelled", got)
	}

	// 新 turn 启动后，旧 run 的迟到 chunk / tool 事件必须丢弃，不得出现在 stdout。
	_, respCh2 := c.callAsync("session/prompt", promptParams(sid, "next"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, &events.ContentChunk{RunId: "r1", Content: "late ghost", EventType: events.ContentChunkType})
	fb.emit(sid, &events.ToolStart{Id: "call-late", Name: "bash", Arguments: "{}", RunId: "r1", EventType: events.ToolRunStartType})
	fb.emit(sid, &events.ContentChunk{RunId: "r1", Content: "late ghost 2", AgentTaskId: "", EventType: events.ContentChunkType})
	time.Sleep(60 * time.Millisecond)
	if c.notifs.has(func(m map[string]any) bool {
		params, _ := m["params"].(map[string]any)
		if params["sessionId"] != sid {
			return false
		}
		raw, _ := json.Marshal(params["update"])
		return strings.Contains(string(raw), "late ghost") || strings.Contains(string(raw), "call-late")
	}) {
		t.Fatal("late updates from settled run leaked to client")
	}
	if c.notifs.has(func(m map[string]any) bool {
		params, _ := m["params"].(map[string]any)
		upd, _ := params["update"].(map[string]any)
		return upd != nil && upd["sessionUpdate"] == "agent_message_chunk"
	}) {
		t.Fatal("unexpected agent_message_chunk while next prompt has produced nothing")
	}
	// 下一轮仍能正常收口
	fb.emit(sid, emitAgentStart(sid, "r2", 1000))
	fb.emit(sid, emitAgentEnd("r2", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh2, "next prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("next stopReason = %q", got)
	}
}

func TestStaleApprovalAutoDenied(t *testing.T) {
	t.Run("no active prompt", func(t *testing.T) {
		c, fb, sid, _ := startSessionServer(t)
		// 即便会话 allowlist 里有 bash，陈旧审批也不能被自动放行
		sess := c.srv.getSession(sid)
		sess.mu.Lock()
		sess.allowlist["bash"] = struct{}{}
		sess.mu.Unlock()
		fb.emit(sid, &events.ToolApprovalRequested{
			RunId: "stale-run", Id: "call-stale", Name: "bash", Arguments: `{"command":"ls"}`,
			EventType: events.ToolApprovalType,
		})
		approve := fb.waitCall(t, "approve", 2*time.Second)
		if approve["id"] != "call-stale" || mustBool(t, approve["approve"], "approve") != false {
			t.Fatalf("stale approval payload = %v, want approve=false", approve)
		}
		time.Sleep(60 * time.Millisecond)
		if c.srvReqs.has(func(m map[string]any) bool {
			method, _ := m["method"].(string)
			return method == "session/request_permission"
		}) {
			t.Fatal("stale approval must not be forwarded to client")
		}
	})

	t.Run("cancelling turn", func(t *testing.T) {
		c, fb, sid, _ := startSessionServer(t, WithCancelGrace(120*time.Millisecond))
		_, respCh := c.callAsync("session/prompt", promptParams(sid, "run"))
		fb.waitCall(t, "ask_batch", 2*time.Second)
		fb.emit(sid, emitAgentStart(sid, "r1", 1000))
		c.notify("session/cancel", map[string]any{"sessionId": sid})
		fb.waitCall(t, "interrupt", 2*time.Second)
		fb.emit(sid, &events.ToolApprovalRequested{
			RunId: "r1", Id: "call-cancel", Name: "bash", Arguments: `{"command":"ls"}`,
			EventType: events.ToolApprovalType,
		})
		approve := fb.waitCall(t, "approve", 2*time.Second)
		if approve["id"] != "call-cancel" || mustBool(t, approve["approve"], "approve") != false {
			t.Fatalf("cancelling-turn approval payload = %v, want approve=false", approve)
		}
		if c.srvReqs.has(func(m map[string]any) bool {
			method, _ := m["method"].(string)
			return method == "session/request_permission"
		}) {
			t.Fatal("approval during cancelling turn must not be forwarded to client")
		}
		fb.emit(sid, emitAgentEnd("r1", "abort", "", ""))
		awaitResponse(t, respCh, "prompt cancelled", 2*time.Second)
	})
}

func TestElicitationCancelledOnSessionCancel(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb, WithCancelGrace(120*time.Millisecond))
	c.initialize(map[string]any{"elicitation": map[string]any{"form": map[string]any{}}})
	sid := c.newSession(t.TempDir())

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "ask me"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	fb.emit(sid, &events.AskUserQuestion{
		Id:        "batch-cancel",
		RunId:     "r1",
		Questions: []events.QuestionItem{{Id: "q1", Question: "Which?"}},
		EventType: events.AskUserQuestionType,
	})
	_ = c.nextServerRequest("elicitation/create", 2*time.Second)

	c.notify("session/cancel", map[string]any{"sessionId": sid})
	payload := fb.waitCall(t, "answer_question", 2*time.Second)
	if payload["batch_id"] != "batch-cancel" {
		t.Fatalf("answer_question payload = %v", payload)
	}
	answers := mustSlice(t, payload["answers"], "answers")
	if len(answers) != 1 || mustMap(t, answers[0], "answer")["answer"] != elicitDeclinedFallback {
		t.Fatalf("answers = %v, want declined fallback", payload["answers"])
	}
	fb.emit(sid, emitAgentEnd("r1", "abort", "", ""))
	resp := awaitResponse(t, respCh, "prompt cancelled", 2*time.Second)
	if got := awaitResultField(t, resp, "stopReason"); got != "cancelled" {
		t.Fatalf("stopReason = %q, want cancelled", got)
	}
}

func TestParseBridgeKnownIgnoredEventPreserved(t *testing.T) {
	line := `{"event_type":"llm_start","session_id":"s1","model":"m","index":2}`
	ev, ok := parseBridgeEvent("llm_start", []byte(line))
	if !ok {
		t.Fatal("known ignored bridge event must parse (raw pass-through for exec)")
	}
	if ev.Type() != events.EventType("llm_start") {
		t.Fatalf("type = %q, want llm_start", ev.Type())
	}
	b, err := json.Marshal(ev)
	if err != nil {
		t.Fatalf("marshal raw event: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("raw event JSON invalid: %v", err)
	}
	if m["model"] != "m" || m["index"] != float64(2) || m["event_type"] != "llm_start" {
		t.Fatalf("raw event fields lost: %s", b)
	}
}
