package acp

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestSessionResumeNoReplayAndBlocksLimit(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			return json.RawMessage(`{"sessions":[{"id":"resume-1","title":"R","updated_at":123}]}`), "", nil
		case "new_session":
			id, _ := payload["id"].(string)
			ws, _ := payload["workspace"].(string)
			b, _ := json.Marshal(map[string]any{
				"session_id": id, "workspace": ws, "blocks_limit": payload["blocks_limit"],
				"view_checkpoint": map[string]any{"blocks": []any{
					map[string]any{"kind": "user", "id": 1, "text": "old history"},
				}},
			})
			return b, "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	c.initialize(nil)
	raw := t.TempDir()
	resolved, _ := normalizeCwd(raw)

	reqID, resp := c.sendRequest("session/resume", map[string]any{
		"sessionId": "resume-1", "cwd": raw, "mcpServers": []any{},
	})
	if errObj, ok := resp["error"]; ok && errObj != nil {
		t.Fatalf("session/resume error: %v", errObj)
	}
	res := mustMap(t, resp["result"], "result")
	modes := mustMap(t, res["modes"], "modes")
	if modes["currentModeId"] != "auto" {
		t.Fatalf("currentModeId = %v", modes["currentModeId"])
	}

	listCall := fb.waitCall(t, "list", 2*time.Second)
	if listCall["workspace"] != resolved {
		t.Fatalf("list workspace = %v", listCall["workspace"])
	}
	newCall := fb.waitCall(t, "new_session", 2*time.Second)
	if newCall["id"] != "resume-1" || newCall["workspace"] != resolved {
		t.Fatalf("new_session payload = %v", newCall)
	}
	if mustFloat(t, newCall["blocks_limit"], "blocks_limit") != 1 {
		t.Fatalf("resume must request minimal projection (blocks_limit=1), got %v", newCall["blocks_limit"])
	}

	// resume 不回放历史：响应之前不得有 user_message_chunk / agent_message_chunk
	rawMsgs := c.rawMsgs.snapshot()
	responseIdx := -1
	for i, m := range rawMsgs {
		if id, ok := m["id"].(float64); ok && int64(id) == reqID {
			responseIdx = i
			break
		}
	}
	if responseIdx < 0 {
		t.Fatal("resume response not found")
	}
	for i, m := range rawMsgs {
		method, _ := m["method"].(string)
		if method != "session/update" || i > responseIdx {
			continue
		}
		params, _ := m["params"].(map[string]any)
		upd, _ := params["update"].(map[string]any)
		if upd != nil && upd["sessionUpdate"] != "available_commands_update" {
			t.Fatalf("resume must not replay history, saw update before response: %v", upd)
		}
	}
	after := updateOf(t, c.nextUpdate("resume-1", 2*time.Second))
	if after["sessionUpdate"] != "available_commands_update" {
		t.Fatalf("expected available_commands_update after resume, got %v", after)
	}

	// 恢复后的会话可以直接 prompt
	_, respCh := c.callAsync("session/prompt", promptParams("resume-1", "hello"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit("resume-1", emitAgentStart("resume-1", "r1", 1000))
	fb.emit("resume-1", emitAgentEnd("r1", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}
}

func TestSessionResumeErrors(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			return json.RawMessage(`{"sessions":[{"id":"known-1"},{"id":"active-1"}]}`), "", nil
		case "new_session":
			id, _ := payload["id"].(string)
			ws, _ := payload["workspace"].(string)
			b, _ := json.Marshal(map[string]any{"session_id": id, "workspace": ws})
			return b, "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	c.initialize(nil)
	cwd := t.TempDir()

	// 不存在的会话 → -32002 + data.sessionId，不调用 new_session
	resp := c.call("session/resume", map[string]any{"sessionId": "ghost", "cwd": cwd, "mcpServers": []any{}})
	code, _, dataCode := awaitError(t, resp)
	if code != rpcSessionNotFound || dataCode != codeUnknownSession {
		t.Fatalf("unknown resume: code=%d dataCode=%q", code, dataCode)
	}
	data, _ := resp["error"].(map[string]any)["data"].(map[string]any)
	if data["sessionId"] != "ghost" {
		t.Fatalf("error data = %v", data)
	}
	if got := len(fb.callsOf("new_session")); got != 0 {
		t.Fatalf("unknown resume must not call bridge new_session, got %d", got)
	}

	// mcpServers 非空
	code, _, dataCode = c.callError("session/resume", map[string]any{
		"sessionId": "known-1", "cwd": cwd, "mcpServers": []any{map[string]any{"name": "x"}},
	})
	if code != rpcInvalidParams || dataCode != codeMCPServersUnsupported {
		t.Fatalf("mcpServers: code=%d dataCode=%q", code, dataCode)
	}
	// 非法 sessionId
	code, _, dataCode = c.callError("session/resume", map[string]any{"sessionId": "../escape", "cwd": cwd, "mcpServers": []any{}})
	if code != rpcInvalidParams || dataCode != codeInvalidParams {
		t.Fatalf("bad sessionId: code=%d dataCode=%q", code, dataCode)
	}
	// 不支持的参数
	code, _, dataCode = c.callError("session/resume", map[string]any{
		"sessionId": "known-1", "cwd": cwd, "mcpServers": []any{},
		"additionalDirectories": []any{t.TempDir()},
	})
	if code != rpcInvalidParams || dataCode != codeUnsupportedParameter {
		t.Fatalf("additionalDirectories: code=%d dataCode=%q", code, dataCode)
	}

	// 已在本连接活跃的会话 → session_locked
	res := c.callResult("session/resume", map[string]any{"sessionId": "known-1", "cwd": cwd, "mcpServers": []any{}})
	_ = res
	_, _ = c.callAsync("session/prompt", promptParams("known-1", "busy"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	code, _, dataCode = c.callError("session/resume", map[string]any{"sessionId": "known-1", "cwd": cwd, "mcpServers": []any{}})
	if code != rpcSessionLocked || dataCode != codeSessionLocked {
		t.Fatalf("active resume: code=%d dataCode=%q", code, dataCode)
	}
	fb.emit("known-1", emitAgentEnd("r1", "stop", "", ""))
}

func TestSessionResumeIdempotentWhenAlreadyLoaded(t *testing.T) {
	var createdID string
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			if createdID == "" {
				return json.RawMessage(`{"sessions":[]}`), "", nil
			}
			b, _ := json.Marshal(map[string]any{"sessions": []map[string]any{{"id": createdID}}})
			return b, "", nil
		case "new_session":
			id, _ := payload["id"].(string)
			if createdID == "" {
				return json.RawMessage(`{"session_id":"` + id + `"}`), "", nil
			}
			createdID = id
			ws, _ := payload["workspace"].(string)
			b, _ := json.Marshal(map[string]any{"session_id": id, "workspace": ws})
			return b, "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	c.initialize(nil)
	cwd := t.TempDir()
	// 先 new 一个会话：捕获生成的 id
	_, resp := c.sendRequest("session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}})
	res := mustMap(t, resp["result"], "result")
	createdID = mustString(t, res["sessionId"], "sessionId")
	// 吃掉 available_commands_update
	c.nextUpdate(createdID, 2*time.Second)

	_, resp2 := c.sendRequest("session/resume", map[string]any{"sessionId": createdID, "cwd": cwd, "mcpServers": []any{}})
	if errObj, ok := resp2["error"]; ok && errObj != nil {
		t.Fatalf("resume existing idle: %v", errObj)
	}
	if got := len(fb.callsOf("new_session")); got != 1 {
		t.Fatalf("idempotent resume must not re-create session, new_session calls = %d", got)
	}
	c.nextUpdate(createdID, 2*time.Second)
}
