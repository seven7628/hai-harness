package acp

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func TestPromptStreamsUpdatesAndSettles(t *testing.T) {
	c, fb, sid, resolved := startSessionServer(t)

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "Hello"))
	ask := fb.waitCall(t, "ask_batch", 2*time.Second)
	if ask["workspace"] != resolved || ask["session_id"] != sid {
		t.Fatalf("ask_batch payload: %v", ask)
	}
	msgs := mustSlice(t, ask["messages"], "messages")
	if len(msgs) != 1 {
		t.Fatalf("messages len = %d, want 1", len(msgs))
	}
	content := mustSlice(t, mustMap(t, msgs[0], "messages[0]")["content"], "content")
	blk := mustMap(t, content[0], "content[0]")
	if blk["type"] != "text" || blk["content"] != "Hello" {
		t.Fatalf("unexpected text block: %v", blk)
	}

	fb.emit(sid, emitAgentStart(sid, "run-1", 1000))
	fb.emit(sid, emitContent(sid, "run-1", "Hello "))
	fb.emit(sid, &events.ReasoningChunk{RunId: "run-1", Content: "thinking", EventType: events.ReasoningChunkType})
	fb.emit(sid, &events.ContentChunk{RunId: "run-1", Content: "sub", AgentTaskId: "task-1", EventType: events.ContentChunkType})
	fb.emit(sid, &events.ToolStart{
		Id: "call-1", Name: "bash", Arguments: `{"command":"echo hi"}`, RunId: "run-1",
		EventType: events.ToolRunStartType,
	})
	fb.emit(sid, &events.ToolStart{
		Id: "call-sub", Name: "bash", Arguments: `{"command":"x"}`, RunId: "run-1", AgentTaskId: "task-1",
		EventType: events.ToolRunStartType,
	})
	fb.emit(sid, &events.ToolResponse{
		Id: "call-1", Name: "bash", Result: "hi\n", RunId: "run-1",
		Exec:      &core.ExecStatus{ExitCode: 0},
		EventType: events.ToolRunEndType,
	})
	end := emitAgentEnd("run-1", "stop", "", "")
	end.Usage = &core.Usage{Input: 100, Output: 20, Cost: core.Cost{Total: 1500, Priced: true}}
	fb.emit(sid, end)

	resp := awaitResponse(t, respCh, "prompt", 2*time.Second)
	if got := awaitResultField(t, resp, "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q, want end_turn", got)
	}

	// 5 条 update，顺序与翻译一致；子智能体事件被跳过。
	var updates []map[string]any
	for i := 0; i < 5; i++ {
		updates = append(updates, updateOf(t, c.nextUpdate(sid, 2*time.Second)))
	}

	if updates[0]["sessionUpdate"] != "agent_message_chunk" {
		t.Fatalf("update[0] = %v", updates[0])
	}
	txt := mustMap(t, updates[0]["content"], "content")
	if txt["type"] != "text" || txt["text"] != "Hello " {
		t.Fatalf("update[0].content = %v", txt)
	}

	if updates[1]["sessionUpdate"] != "agent_thought_chunk" {
		t.Fatalf("update[1] = %v", updates[1])
	}
	if mustMap(t, updates[1]["content"], "thought content")["text"] != "thinking" {
		t.Fatalf("update[1].content = %v", updates[1]["content"])
	}

	tc := updates[2]
	if tc["sessionUpdate"] != "tool_call" || tc["toolCallId"] != "call-1" || tc["title"] != "bash: echo hi" ||
		tc["kind"] != "execute" || tc["status"] != "in_progress" {
		t.Fatalf("tool_call update = %v", tc)
	}
	rawInput := mustMap(t, tc["rawInput"], "rawInput")
	if rawInput["command"] != "echo hi" {
		t.Fatalf("rawInput = %v", rawInput)
	}

	tu := updates[3]
	if tu["sessionUpdate"] != "tool_call_update" || tu["toolCallId"] != "call-1" || tu["status"] != "completed" {
		t.Fatalf("tool_call_update = %v", tu)
	}
	tcContent := mustSlice(t, tu["content"], "tool content")
	if len(tcContent) != 1 {
		t.Fatalf("tool content len = %d", len(tcContent))
	}
	tcItem := mustMap(t, tcContent[0], "content[0]")
	if tcItem["type"] != "content" {
		t.Fatalf("tool content type = %v", tcItem["type"])
	}
	inner := mustMap(t, tcItem["content"], "inner content")
	if inner["type"] != "text" || inner["text"] != "hi\n[exec: exit 0]" {
		t.Fatalf("tool result text = %v", inner)
	}

	usage := updates[4]
	if usage["sessionUpdate"] != "usage_update" {
		t.Fatalf("usage update = %v", usage)
	}
	if mustFloat(t, usage["used"], "used") != 120 || mustFloat(t, usage["size"], "size") != 1000 {
		t.Fatalf("usage used/size = %v/%v, want 120/1000", usage["used"], usage["size"])
	}
	cost := mustMap(t, usage["cost"], "cost")
	if amount := mustFloat(t, cost["amount"], "amount"); amount < 0.00149 || amount > 0.00151 {
		t.Fatalf("cost.amount = %v, want 0.0015", amount)
	}
	if cost["currency"] != "USD" {
		t.Fatalf("cost.currency = %v", cost["currency"])
	}

	// 不得再有多余 update（子智能体 chunk/tool 被跳过）。
	time.Sleep(40 * time.Millisecond)
	if extra := c.notifs.pop(func(m map[string]any) bool {
		params, _ := m["params"].(map[string]any)
		return params["sessionId"] == sid
	}, 10*time.Millisecond); extra != nil {
		t.Fatalf("unexpected extra update: %v", extra)
	}
}

func TestPromptImageBlockConversion(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)

	_, respCh := c.callAsync("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt": []any{
			map[string]any{"type": "text", "text": "look"},
			map[string]any{"type": "image", "data": "QUJD", "mimeType": "image/png"},
		},
	})
	ask := fb.waitCall(t, "ask_batch", 2*time.Second)
	content := mustSlice(t, mustMap(t, mustSlice(t, ask["messages"], "messages")[0], "msg")["content"], "content")
	img := mustMap(t, content[1], "image block")
	if img["type"] != "image" {
		t.Fatalf("image type = %v", img["type"])
	}
	if img["content"] != "data:image/png;base64,QUJD" || img["mime_type"] != "image/png" {
		t.Fatalf("image block = %v", img)
	}
	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}

	// 不支持的 audio → -32602 unsupported_content_block
	code, _, dataCode := c.callError("session/prompt", map[string]any{
		"sessionId": sid,
		"prompt":    []any{map[string]any{"type": "audio", "data": "AA==", "mimeType": "audio/wav"}},
	})
	if code != rpcInvalidParams || dataCode != codeUnsupportedContentBlock {
		t.Fatalf("audio block: code=%d dataCode=%q", code, dataCode)
	}

	// 空 prompt → invalid_params
	code, _, dataCode = c.callError("session/prompt", map[string]any{"sessionId": sid, "prompt": []any{}})
	if code != rpcInvalidParams || dataCode != codeInvalidParams {
		t.Fatalf("empty prompt: code=%d dataCode=%q", code, dataCode)
	}
}

func TestPromptFinishReasonMapping(t *testing.T) {
	cases := []struct{ reason, want string }{
		{"stop", "end_turn"},
		{"length", "max_tokens"},
		{"max_iterations", "max_turn_requests"},
		{"content_filter", "refusal"},
		{"abort", "cancelled"},
		{"tool_call", "end_turn"},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			c, fb, sid, _ := startSessionServer(t)
			_, respCh := c.callAsync("session/prompt", promptParams(sid, "go"))
			fb.waitCall(t, "ask_batch", 2*time.Second)
			fb.emit(sid, emitAgentStart(sid, "r1", 1000))
			fb.emit(sid, emitAgentEnd("r1", tc.reason, "", ""))
			resp := awaitResponse(t, respCh, "prompt", 2*time.Second)
			if got := awaitResultField(t, resp, "stopReason"); got != tc.want {
				t.Fatalf("finish_reason=%s → stopReason=%q, want %q", tc.reason, got, tc.want)
			}
		})
	}
}

func TestPromptErrorFinishIsJSONRPCError(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "go"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	fb.emit(sid, emitAgentEnd("r1", "error", "upstream overloaded", "rate_limit"))
	resp := awaitResponse(t, respCh, "prompt error", 2*time.Second)
	code, msg, dataCode := awaitError(t, resp)
	if code != rpcRunError || msg != "upstream overloaded" || dataCode != "rate_limit" {
		t.Fatalf("error finish: code=%d msg=%q dataCode=%q", code, msg, dataCode)
	}
	if _, hasResult := resp["result"]; hasResult {
		t.Fatalf("error finish must not carry a stopReason result: %v", resp)
	}

	// 空 Error：仍不伪造 stopReason，data.code 兜底 generic
	_, respCh2 := c.callAsync("session/prompt", promptParams(sid, "go again"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r2", 1000))
	fb.emit(sid, emitAgentEnd("r2", "error", "", ""))
	code, msg, dataCode = awaitError(t, awaitResponse(t, respCh2, "prompt error 2", 2*time.Second))
	if code != rpcRunError || msg != "agent run failed" || dataCode != "generic" {
		t.Fatalf("empty error finish: code=%d msg=%q dataCode=%q", code, msg, dataCode)
	}
}

func TestPromptSessionRunErrorSettles(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "go"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	fb.emit(sid, &events.SessionRunError{
		SessionId: sid, Error: "provider down", ErrorKind: "permanent", EventType: events.SessionRunErrorType,
	})
	resp := awaitResponse(t, respCh, "run error", 2*time.Second)
	code, msg, dataCode := awaitError(t, resp)
	if code != rpcRunError || msg != "provider down" || dataCode != "permanent" {
		t.Fatalf("session_run_error: code=%d msg=%q dataCode=%q", code, msg, dataCode)
	}

	// r1 的迟到 agent_end 不得结算下一个 prompt。
	_, respCh2 := c.callAsync("session/prompt", promptParams(sid, "again"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentEnd("r1", "abort", "", ""))
	select {
	case r := <-respCh2:
		t.Fatalf("late agent_end for r1 settled prompt2: %v", r)
	case <-time.After(60 * time.Millisecond):
	}
	fb.emit(sid, emitAgentStart(sid, "r2", 1000))
	fb.emit(sid, emitAgentEnd("r2", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh2, "prompt2", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("prompt2 stopReason = %q", got)
	}
}

func TestPromptQueueSerializesTurns(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)

	_, chA := c.callAsync("session/prompt", promptParams(sid, "first"))
	p1 := fb.waitCall(t, "ask_batch", 2*time.Second)
	firstBlocks := mustSlice(t, mustMap(t, mustSlice(t, p1["messages"], "messages")[0], "msg")["content"], "content")
	if mustMap(t, firstBlocks[0], "first block")["content"] != "first" {
		t.Fatalf("first ask_batch payload: %v", p1)
	}

	_, chB := c.callAsync("session/prompt", promptParams(sid, "second"))
	if got := fb.callQ.pop(func(m map[string]any) bool {
		s, _ := m["type"].(string)
		return s == "ask_batch"
	}, 80*time.Millisecond); got != nil {
		t.Fatalf("second prompt reached bridge before first agent_end: %v", got)
	}

	fb.emit(sid, emitAgentStart(sid, "rA", 1000))
	fb.emit(sid, emitAgentEnd("rA", "stop", "", ""))
	respA := awaitResponse(t, chA, "prompt A", 2*time.Second)
	if got := awaitResultField(t, respA, "stopReason"); got != "end_turn" {
		t.Fatalf("A stopReason = %q", got)
	}
	select {
	case r := <-chB:
		t.Fatalf("prompt B resolved before it started: %v", r)
	default:
	}

	p2 := fb.waitCall(t, "ask_batch", 2*time.Second)
	secondBlocks := mustSlice(t, mustMap(t, mustSlice(t, p2["messages"], "messages")[0], "msg")["content"], "content")
	if mustMap(t, secondBlocks[0], "second block")["content"] != "second" {
		t.Fatalf("second ask_batch payload: %v", p2)
	}
	fb.emit(sid, emitAgentStart(sid, "rB", 1000))
	fb.emit(sid, emitAgentEnd("rB", "stop", "", ""))
	respB := awaitResponse(t, chB, "prompt B", 2*time.Second)
	if got := awaitResultField(t, respB, "stopReason"); got != "end_turn" {
		t.Fatalf("B stopReason = %q", got)
	}
}

func TestCancelSettlesWithAbort(t *testing.T) {
	c, fb, sid, resolved := startSessionServer(t)

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "long task"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))

	c.notify("session/cancel", map[string]any{"sessionId": sid})
	interrupt := fb.waitCall(t, "interrupt", 2*time.Second)
	if interrupt["workspace"] != resolved || interrupt["session_id"] != sid {
		t.Fatalf("interrupt payload: %v", interrupt)
	}
	fb.emit(sid, emitAgentEnd("r1", "abort", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "cancelled prompt", 2*time.Second), "stopReason"); got != "cancelled" {
		t.Fatalf("stopReason = %q, want cancelled", got)
	}
}

func TestCancelInterruptFallbackSettlesCancelled(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		if typ == "new_session" {
			id, _ := payload["id"].(string)
			ws, _ := payload["workspace"].(string)
			b, _ := json.Marshal(map[string]any{"session_id": id, "workspace": ws})
			return b, "", nil
		}
		if typ == "interrupt" {
			return json.RawMessage(`{"interrupted":1,"fallback":true}`), "interrupt_fallback", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	c.initialize(nil)
	sid := c.newSession(t.TempDir())

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "long task"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	c.notify("session/cancel", map[string]any{"sessionId": sid})
	// bridge 回 ok=true + code=interrupt_fallback → 不等 agent_end，立刻以 cancelled 收口。
	resp := awaitResponse(t, respCh, "interrupt_fallback", 2*time.Second)
	if got := awaitResultField(t, resp, "stopReason"); got != "cancelled" {
		t.Fatalf("stopReason = %q, want cancelled", got)
	}
}

func TestCancelGraceTimeoutSettlesAndIgnoresLateEvents(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t, WithCancelGrace(80*time.Millisecond))

	_, respCh := c.callAsync("session/prompt", promptParams(sid, "long task"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	c.notify("session/cancel", map[string]any{"sessionId": sid})
	fb.waitCall(t, "interrupt", 2*time.Second)

	// bridge 不再发 agent_end：80ms 后由 grace 计时器以 cancelled 收口。
	resp := awaitResponse(t, respCh, "grace timeout", 2*time.Second)
	if got := awaitResultField(t, resp, "stopReason"); got != "cancelled" {
		t.Fatalf("stopReason = %q, want cancelled", got)
	}

	// 下一个 prompt 启动后，r1 的迟到 agent_end 必须被忽略。
	_, respCh2 := c.callAsync("session/prompt", promptParams(sid, "next"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentEnd("r1", "abort", "", ""))
	select {
	case r := <-respCh2:
		t.Fatalf("late agent_end for r1 settled next prompt: %v", r)
	case <-time.After(60 * time.Millisecond):
	}
	fb.emit(sid, emitAgentStart(sid, "r2", 1000))
	fb.emit(sid, emitAgentEnd("r2", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh2, "next prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("next stopReason = %q", got)
	}
}

func TestPromptSlashCommandRoutesToBridge(t *testing.T) {
	c, fb, sid, resolved := startSessionServer(t)

	// /compact → bridge compact（不起 ask_batch）
	_, ch := c.callAsync("session/prompt", promptParams(sid, "/compact"))
	call := fb.waitCall(t, "compact", 2*time.Second)
	if call["workspace"] != resolved || call["session_id"] != sid {
		t.Fatalf("compact payload: %v", call)
	}
	fb.emit(sid, emitAgentStart(sid, "rc", 1000))
	fb.emit(sid, emitAgentEnd("rc", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, ch, "compact prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("compact stopReason = %q", got)
	}

	// /summary → command line=/summary
	_, ch2 := c.callAsync("session/prompt", promptParams(sid, " /summary "))
	cmd := fb.waitCall(t, "command", 2*time.Second)
	if cmd["line"] != "/summary" {
		t.Fatalf("command line = %v, want /summary", cmd["line"])
	}
	fb.emit(sid, emitAgentStart(sid, "rs", 1000))
	fb.emit(sid, &events.CommandResult{Name: "compact", Result: "compressed", EventType: events.CommandResultType})
	fb.emit(sid, emitAgentEnd("rs", "stop", "", ""))
	resp2 := awaitResponse(t, ch2, "summary prompt", 2*time.Second)
	if got := awaitResultField(t, resp2, "stopReason"); got != "end_turn" {
		t.Fatalf("summary stopReason = %q", got)
	}
	upd := updateOf(t, c.nextUpdate(sid, 2*time.Second))
	if upd["sessionUpdate"] != "agent_message_chunk" {
		t.Fatalf("command_result update = %v", upd)
	}
	if mustMap(t, upd["content"], "content")["text"] != "compressed" {
		t.Fatalf("command_result text = %v", upd["content"])
	}
	if got := len(fb.callsOf("ask_batch")); got != 0 {
		t.Fatalf("slash commands must not use ask_batch, got %d ask_batch calls", got)
	}
}
