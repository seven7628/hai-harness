package acp

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

func startPromptApproval(t *testing.T, c *testClient, fb *fakeBridge, sid, toolCallID, name, args string) (chan map[string]any, map[string]any) {
	t.Helper()
	_, ch := c.callAsync("session/prompt", promptParams(sid, "run tool"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	fb.emit(sid, &events.ToolApprovalRequested{
		RunId: "r1", Id: toolCallID, Name: name, Arguments: args,
		EventType: events.ToolApprovalType,
	})
	req := c.nextServerRequest("session/request_permission", 2*time.Second)
	return ch, req
}

func TestPermissionAllowOnce(t *testing.T) {
	c, fb, sid, resolved := startSessionServer(t)

	respCh, req := startPromptApproval(t, c, fb, sid, "call-1", "bash", `{"command":"rm -rf build"}`)

	// 审批先于 tool_run_start 到达：先合成一个 pending 的 tool_call 卡片。
	upd := updateOf(t, c.nextUpdate(sid, 2*time.Second))
	if upd["sessionUpdate"] != "tool_call" || upd["toolCallId"] != "call-1" ||
		upd["title"] != "bash: rm -rf build" || upd["kind"] != "execute" || upd["status"] != "pending" {
		t.Fatalf("synthesized tool_call = %v", upd)
	}
	if mustMap(t, upd["rawInput"], "rawInput")["command"] != "rm -rf build" {
		t.Fatalf("rawInput = %v", upd["rawInput"])
	}

	params := mustMap(t, req["params"], "request_permission params")
	if params["sessionId"] != sid {
		t.Fatalf("sessionId = %v", params["sessionId"])
	}
	tc := mustMap(t, params["toolCall"], "toolCall")
	if tc["toolCallId"] != "call-1" || tc["title"] != "bash: rm -rf build" || tc["kind"] != "execute" {
		t.Fatalf("toolCall = %v", tc)
	}
	if mustMap(t, tc["rawInput"], "toolCall.rawInput")["command"] != "rm -rf build" {
		t.Fatalf("toolCall.rawInput = %v", tc["rawInput"])
	}
	opts := mustSlice(t, params["options"], "options")
	if len(opts) != 4 {
		t.Fatalf("options len = %d, want 4", len(opts))
	}
	wantKinds := []string{"allow_once", "allow_always", "reject_once", "reject_always"}
	for i, it := range opts {
		o := mustMap(t, it, "option")
		if o["kind"] != wantKinds[i] {
			t.Fatalf("option[%d].kind = %v, want %s", i, o["kind"], wantKinds[i])
		}
		if mustString(t, o["optionId"], "optionId") == "" || mustString(t, o["name"], "name") == "" {
			t.Fatalf("option[%d] missing optionId/name: %v", i, o)
		}
	}

	c.respond(req["id"], map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"},
	})
	approve := fb.waitCall(t, "approve", 2*time.Second)
	if approve["workspace"] != resolved || approve["session_id"] != sid || approve["id"] != "call-1" {
		t.Fatalf("approve payload: %v", approve)
	}
	if mustBool(t, approve["approve"], "approve") != true {
		t.Fatalf("approve = %v, want true", approve["approve"])
	}

	// 真正的 tool_run_start 到达：推进为 in_progress（不再重复发 tool_call）。
	fb.emit(sid, &events.ToolStart{
		Id: "call-1", Name: "bash", Arguments: `{"command":"rm -rf build"}`, RunId: "r1",
		EventType: events.ToolRunStartType,
	})
	upd = updateOf(t, c.nextUpdate(sid, 2*time.Second))
	if upd["sessionUpdate"] != "tool_call_update" || upd["status"] != "in_progress" || upd["toolCallId"] != "call-1" {
		t.Fatalf("tool_call_update after start = %v", upd)
	}

	fb.emit(sid, &events.ToolResponse{
		Id: "call-1", Name: "bash", Result: "done", RunId: "r1", EventType: events.ToolRunEndType,
	})
	upd = updateOf(t, c.nextUpdate(sid, 2*time.Second))
	if upd["sessionUpdate"] != "tool_call_update" || upd["status"] != "completed" {
		t.Fatalf("tool_call_update after end = %v", upd)
	}

	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}
}

func TestPermissionRejectOnce(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	respCh, req := startPromptApproval(t, c, fb, sid, "call-1", "bash", `{"command":"rm -rf build"}`)
	c.respond(req["id"], map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": "reject_once"},
	})
	approve := fb.waitCall(t, "approve", 2*time.Second)
	if approve["id"] != "call-1" || mustBool(t, approve["approve"], "approve") != false {
		t.Fatalf("approve payload: %v", approve)
	}
	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}
}

func TestPermissionCancelledOutcomeRejects(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	respCh, req := startPromptApproval(t, c, fb, sid, "call-1", "bash", `{"command":"x"}`)
	c.respond(req["id"], map[string]any{"outcome": map[string]any{"outcome": "cancelled"}})
	approve := fb.waitCall(t, "approve", 2*time.Second)
	if mustBool(t, approve["approve"], "approve") != false {
		t.Fatalf("cancelled outcome must reject: %v", approve)
	}
	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	awaitResponse(t, respCh, "prompt", 2*time.Second)
}

func TestPermissionAllowAlwaysSuppressesNextRequest(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	respCh, req := startPromptApproval(t, c, fb, sid, "call-1", "bash", `{"command":"ls"}`)

	c.respond(req["id"], map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": "allow_always"},
	})
	approve := fb.waitCall(t, "approve", 2*time.Second)
	if approve["id"] != "call-1" || mustBool(t, approve["approve"], "approve") != true {
		t.Fatalf("first approve: %v", approve)
	}
	if !c.srv.getSession(sid).allowlisted("bash") {
		t.Fatal("bash must be added to the session allowlist after allow_always")
	}

	// 结算第一个工具（清掉 toolCalls 记录并排空它产生的两条 update）。
	fb.emit(sid, &events.ToolStart{
		Id: "call-1", Name: "bash", Arguments: `{"command":"ls"}`, RunId: "r1",
		EventType: events.ToolRunStartType,
	})
	c.nextUpdate(sid, 2*time.Second)
	fb.emit(sid, &events.ToolResponse{
		Id: "call-1", Name: "bash", Result: "ok", RunId: "r1", EventType: events.ToolRunEndType,
	})
	c.nextUpdate(sid, 2*time.Second)

	// 第二个同名工具审批：直接 approve=true，不再向客户端发 request_permission。
	fb.emit(sid, &events.ToolApprovalRequested{
		RunId: "r1", Id: "call-2", Name: "bash", Arguments: `{"command":"pwd"}`,
		EventType: events.ToolApprovalType,
	})
	approve2 := fb.waitCall(t, "approve", 2*time.Second)
	if approve2["id"] != "call-2" || mustBool(t, approve2["approve"], "approve") != true {
		t.Fatalf("auto approve payload: %v", approve2)
	}
	time.Sleep(60 * time.Millisecond)
	if c.srvReqs.has(func(m map[string]any) bool {
		method, _ := m["method"].(string)
		return method == "session/request_permission"
	}) {
		t.Fatal("allow_always must suppress the second request_permission")
	}

	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	awaitResponse(t, respCh, "prompt", 2*time.Second)
}

func TestPermissionResolvedByBridgeBeforeClientAnswer(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	respCh, req := startPromptApproval(t, c, fb, sid, "call-1", "bash", `{"command":"ls"}`)

	fb.emit(sid, &events.ToolApprovalResolved{
		RunId: "r1", Id: "call-1", Name: "bash", Decision: "timeout",
		EventType: events.ToolApprovalResolvedType,
	})
	cancelNotif := c.notifs.pop(func(m map[string]any) bool {
		method, _ := m["method"].(string)
		return method == "$/cancel_request"
	}, 2*time.Second)
	if cancelNotif == nil {
		t.Fatal("expected $/cancel_request notification to the client")
	}
	params := mustMap(t, cancelNotif["params"], "cancel params")
	if mustFloat(t, params["requestId"], "requestId") != mustFloat(t, req["id"], "req id") {
		t.Fatalf("$/cancel_request requestId = %v, want %v", params["requestId"], req["id"])
	}

	// 客户端迟到的答复必须被忽略，不得再发第二次 approve。
	c.respond(req["id"], map[string]any{
		"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"},
	})
	time.Sleep(80 * time.Millisecond)
	if got := len(fb.callsOf("approve")); got != 0 {
		t.Fatalf("late client answer must not send approve, got %d approve calls", got)
	}

	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	awaitResponse(t, respCh, "prompt", 2*time.Second)
}

func TestPermissionInvalidClientResponsesReject(t *testing.T) {
	cases := []struct {
		name   string
		answer func(c *testClient, id any)
	}{
		{"unknown option", func(c *testClient, id any) {
			c.respond(id, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "bogus"}})
		}},
		{"unknown outcome", func(c *testClient, id any) {
			c.respond(id, map[string]any{"outcome": map[string]any{"outcome": "weird"}})
		}},
		{"malformed result", func(c *testClient, id any) {
			c.respond(id, map[string]any{"outcome": "not-an-object"})
		}},
		{"jsonrpc error", func(c *testClient, id any) {
			c.respondError(id, -32603, "client failed")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, fb, sid, _ := startSessionServer(t)
			respCh, req := startPromptApproval(t, c, fb, sid, "call-1", "bash", `{"command":"ls"}`)
			tc.answer(c, req["id"])
			approve := fb.waitCall(t, "approve", 2*time.Second)
			if mustBool(t, approve["approve"], "approve") != false {
				t.Fatalf("invalid client response must reject: %v", approve)
			}
			fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
			awaitResponse(t, respCh, "prompt", 2*time.Second)
		})
	}
}

func TestPermissionClientDisconnectRejectsAndInterrupts(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	_, req := startPromptApproval(t, c, fb, sid, "call-1", "bash", `{"command":"ls"}`)
	if req == nil {
		t.Fatal("expected pending permission request")
	}

	// 客户端断开（stdin EOF）→ 取消挂起审批（approve=false）并中断会话。
	c.close()

	approves := fb.callsOf("approve")
	if len(approves) != 1 {
		t.Fatalf("expected exactly 1 approve call on disconnect, got %d: %v", len(approves), approves)
	}
	if approves[0]["id"] != "call-1" || mustBool(t, approves[0]["approve"], "approve") != false {
		t.Fatalf("disconnect approve payload: %v", approves[0])
	}
	interrupts := fb.callsOf("interrupt")
	if len(interrupts) == 0 {
		t.Fatal("expected interrupt on client disconnect for a running session")
	}
	if interrupts[0]["session_id"] != sid {
		t.Fatalf("interrupt session_id = %v, want %s", interrupts[0]["session_id"], sid)
	}
}
