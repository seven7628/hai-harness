package acp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSessionLoadReplaysHistoryBeforeResult(t *testing.T) {
	loadData := `{
	  "session_id":"existing-session",
	  "workspace":"/w",
	  "view_checkpoint":{
	    "blocks":[
	      {"kind":"user","id":1,"text":"hi","contents":[{"type":"image","content":"data:image/png;base64,QUJD","mime_type":"image/png"}]},
	      {"kind":"assistant","id":2,"thinking":"hmm","text":"hello"},
	      {"kind":"tool","id":3,"tool_id":"t1","name":"bash","args":"{\"command\":\"ls\"}","result":"out","status":"done",
	       "diff":{"path":"a.go","added":2,"removed":1,"unified":"--- a\n+++ b"}},
	      {"kind":"agent","id":4,"text":"sub"},
	      {"kind":"system","id":5,"text":"sys"},
	      {"kind":"error","id":6,"text":"err"},
	      {"kind":"user","id":7,"text":"second"},
	      {"kind":"tool","id":8,"tool_id":"t2","name":"write_file","args":"{\"path\":\"x\"}","is_error":true,"result":"fail","status":"done"}
	    ]
	  }
	}`
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			return json.RawMessage(`{"sessions":[{"id":"existing-session","title":"Existing","updated_at":1700000000000}]}`), "", nil
		case "new_session":
			return json.RawMessage(loadData), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	c.initialize(nil)
	raw := t.TempDir()
	resolved, _ := normalizeCwd(raw)

	reqID, resp := c.sendRequest("session/load", map[string]any{
		"cwd": raw, "sessionId": "existing-session", "mcpServers": []any{},
	})
	if errObj, ok := resp["error"]; ok && errObj != nil {
		t.Fatalf("session/load returned error: %v", errObj)
	}
	res := mustMap(t, resp["result"], "result")
	modes := mustMap(t, res["modes"], "modes")
	if modes["currentModeId"] != "auto" {
		t.Fatalf("currentModeId = %v", modes["currentModeId"])
	}

	call := fb.waitCall(t, "new_session", 2*time.Second)
	if call["workspace"] != resolved || call["id"] != "existing-session" || mustFloat(t, call["blocks_limit"], "blocks_limit") != float64(defaultHistoryLimit) {
		t.Fatalf("new_session payload = %v", call)
	}

	// 所有回放 update 必须排在 session/load 响应之前（按 stdout 到达顺序检查）。
	rawMsgs := c.rawMsgs.snapshot()
	responseIdx := -1
	for i, m := range rawMsgs {
		if id, ok := m["id"].(float64); ok && int64(id) == reqID {
			responseIdx = i
			break
		}
	}
	if responseIdx < 0 {
		t.Fatal("response not found in raw message log")
	}
	replayCount := 0
	for i, m := range rawMsgs {
		method, _ := m["method"].(string)
		if method != "session/update" {
			continue
		}
		params, _ := m["params"].(map[string]any)
		sid, _ := params["sessionId"].(string)
		if sid != "existing-session" {
			continue
		}
		upd, _ := params["update"].(map[string]any)
		if upd != nil && upd["sessionUpdate"] == "available_commands_update" {
			continue
		}
		if i > responseIdx {
			t.Fatalf("replay update at index %d arrived after the session/load response at %d: %v", i, responseIdx, upd)
		}
		replayCount++
	}
	if replayCount != 9 {
		t.Fatalf("replay update count = %d, want 9", replayCount)
	}

	// 逐条断言回放顺序与字段。
	next := func() map[string]any {
		return updateOf(t, c.nextUpdate("existing-session", 2*time.Second))
	}
	u := next()
	if u["sessionUpdate"] != "user_message_chunk" || mustMap(t, u["content"], "user content")["text"] != "hi" {
		t.Fatalf("update 1 = %v", u)
	}
	u = next()
	img := mustMap(t, u["content"], "image content")
	if u["sessionUpdate"] != "user_message_chunk" || img["type"] != "image" || img["data"] != "QUJD" || img["mimeType"] != "image/png" {
		t.Fatalf("update 2 = %v", u)
	}
	u = next()
	if u["sessionUpdate"] != "agent_thought_chunk" || mustMap(t, u["content"], "thought")["text"] != "hmm" {
		t.Fatalf("update 3 = %v", u)
	}
	u = next()
	if u["sessionUpdate"] != "agent_message_chunk" || mustMap(t, u["content"], "message")["text"] != "hello" {
		t.Fatalf("update 4 = %v", u)
	}
	u = next()
	if u["sessionUpdate"] != "tool_call" || u["toolCallId"] != "t1" || u["title"] != "bash: ls" ||
		u["kind"] != "execute" || u["status"] != "completed" {
		t.Fatalf("update 5 = %v", u)
	}
	u = next()
	if u["sessionUpdate"] != "tool_call_update" || u["toolCallId"] != "t1" || u["status"] != "completed" {
		t.Fatalf("update 6 = %v", u)
	}
	toolContent := mustSlice(t, u["content"], "tool content")
	inner := mustMap(t, mustMap(t, toolContent[0], "tool content item")["content"], "tool text")
	wantText := "out\n[diff] a.go (+2 -1)\n--- a\n+++ b"
	if inner["text"] != wantText {
		t.Fatalf("tool text = %q, want %q", inner["text"], wantText)
	}
	u = next()
	if u["sessionUpdate"] != "user_message_chunk" || mustMap(t, u["content"], "user")["text"] != "second" {
		t.Fatalf("update 7 = %v", u)
	}
	u = next()
	if u["sessionUpdate"] != "tool_call" || u["toolCallId"] != "t2" || u["title"] != "write_file: x" ||
		u["kind"] != "edit" || u["status"] != "failed" {
		t.Fatalf("update 8 = %v", u)
	}
	u = next()
	if u["sessionUpdate"] != "tool_call_update" || u["toolCallId"] != "t2" || u["status"] != "failed" {
		t.Fatalf("update 9 = %v", u)
	}
	if txt := mustMap(t, mustMap(t, mustSlice(t, u["content"], "content")[0], "item")["content"], "text")["text"]; txt != "fail" {
		t.Fatalf("failed tool text = %v", txt)
	}

	// session/load 响应后补发 available_commands_update
	after := updateOf(t, c.nextUpdate("existing-session", 2*time.Second))
	if after["sessionUpdate"] != "available_commands_update" {
		t.Fatalf("expected available_commands_update after load, got %v", after["sessionUpdate"])
	}
}

func TestSessionLoadBlocksPage(t *testing.T) {
	newData := `{"view_checkpoint":{"blocks":[{"kind":"assistant","id":50,"text":"new"}]},"blocks_has_more":true,"blocks_cursor":50}`
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			return json.RawMessage(`{"sessions":[{"id":"paged-session"}]}`), "", nil
		case "new_session":
			return json.RawMessage(newData), "", nil
		case "blocks_page":
			return json.RawMessage(`{"blocks":[{"kind":"user","id":10,"text":"old"}],"cursor":0,"has_more":false,"total":2}`), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb, WithHistoryLimit(10))
	c.initialize(nil)
	raw := t.TempDir()
	resolved, _ := normalizeCwd(raw)

	res := c.callResult("session/load", map[string]any{
		"cwd": raw, "sessionId": "paged-session", "mcpServers": []any{},
	})
	if res["modes"] == nil {
		t.Fatalf("missing modes: %v", res)
	}
	page := fb.waitCall(t, "blocks_page", 2*time.Second)
	if page["workspace"] != resolved || page["session_id"] != "paged-session" ||
		mustFloat(t, page["before_id"], "before_id") != 50 {
		t.Fatalf("blocks_page payload = %v", page)
	}
	if mustFloat(t, page["limit"], "limit") <= 0 {
		t.Fatalf("blocks_page limit = %v", page["limit"])
	}

	u1 := updateOf(t, c.nextUpdate("paged-session", 2*time.Second))
	if u1["sessionUpdate"] != "user_message_chunk" || mustMap(t, u1["content"], "content")["text"] != "old" {
		t.Fatalf("first replay update = %v, want older block first", u1)
	}
	u2 := updateOf(t, c.nextUpdate("paged-session", 2*time.Second))
	if u2["sessionUpdate"] != "agent_message_chunk" || mustMap(t, u2["content"], "content")["text"] != "new" {
		t.Fatalf("second replay update = %v", u2)
	}
	// 随手吃掉 available_commands_update
	c.nextUpdate("paged-session", 2*time.Second)
}

func TestSessionLoadRejectsActiveSession(t *testing.T) {
	c, fb, sid, _ := startSessionServer(t)
	_, _ = c.callAsync("session/prompt", promptParams(sid, "running"))
	fb.waitCall(t, "ask_batch", 2*time.Second)

	code, _, dataCode := c.callError("session/load", map[string]any{
		"cwd": t.TempDir(), "sessionId": sid, "mcpServers": []any{},
	})
	if code != rpcSessionLocked || dataCode != codeSessionLocked {
		t.Fatalf("loading active session: code=%d dataCode=%q", code, dataCode)
	}
	if !strings.Contains(dataCode, "locked") {
		t.Fatalf("expected session_locked, got %q", dataCode)
	}
}

func TestSessionLoadRejectsMCPServersAndBadSessionID(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb)
	cwd := t.TempDir()

	code, _, dataCode := c.callError("session/load", map[string]any{
		"cwd": cwd, "sessionId": "s1", "mcpServers": []any{map[string]any{"name": "mcp"}},
	})
	if code != rpcInvalidParams || dataCode != codeMCPServersUnsupported {
		t.Fatalf("load mcpServers: code=%d dataCode=%q", code, dataCode)
	}
	code, _, dataCode = c.callError("session/load", map[string]any{
		"cwd": cwd, "sessionId": "../escape", "mcpServers": []any{},
	})
	if code != rpcInvalidParams || dataCode != codeInvalidParams {
		t.Fatalf("load bad sessionId: code=%d dataCode=%q", code, dataCode)
	}
}

func TestSessionLoadUnknownSessionIsResourceNotFound(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		if typ == "list" {
			return json.RawMessage(`{"sessions":[]}`), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	c.initialize(nil)
	resp := c.call("session/load", map[string]any{
		"cwd": t.TempDir(), "sessionId": "ghost-session", "mcpServers": []any{},
	})
	code, _, dataCode := awaitError(t, resp)
	if code != rpcSessionNotFound || dataCode != codeUnknownSession {
		t.Fatalf("unknown load: code=%d dataCode=%q, want %d/%s", code, dataCode, rpcSessionNotFound, codeUnknownSession)
	}
	data, _ := resp["error"].(map[string]any)["data"].(map[string]any)
	if data["sessionId"] != "ghost-session" {
		t.Fatalf("error data.sessionId = %v, want ghost-session", data)
	}
	if got := len(fb.callsOf("new_session")); got != 0 {
		t.Fatalf("unknown load must not call bridge new_session, got %d calls", got)
	}
}

func TestSessionLoadReplayUserTextNotDuplicated(t *testing.T) {
	loadData := `{
	  "session_id":"u-session",
	  "workspace":"/w",
	  "view_checkpoint":{"blocks":[
	    {"kind":"user","id":1,"text":"hello world","contents":[
	      {"type":"text","content":"hello world"},
	      {"type":"image","content":"data:image/png;base64,QUJD","mime_type":"image/png"}
	    ]},
	    {"kind":"user","id":2,"text":"(附件)","contents":[
	      {"type":"image","content":"data:image/png;base64,QUJD","mime_type":"image/png"}
	    ]}
	  ]}
	}`
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			return json.RawMessage(`{"sessions":[{"id":"u-session"}]}`), "", nil
		case "new_session":
			return json.RawMessage(loadData), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	c.initialize(nil)
	c.callResult("session/load", map[string]any{
		"cwd": t.TempDir(), "sessionId": "u-session", "mcpServers": []any{},
	})
	var texts []string
	var images int
	for i := 0; i < 3; i++ {
		u := updateOf(t, c.nextUpdate("u-session", 2*time.Second))
		if u["sessionUpdate"] != "user_message_chunk" {
			t.Fatalf("unexpected update %d: %v", i, u)
		}
		content := mustMap(t, u["content"], "content")
		switch content["type"] {
		case "text":
			texts = append(texts, mustString(t, content["text"], "text"))
		case "image":
			images++
		}
	}
	if len(texts) != 1 || texts[0] != "hello world" {
		t.Fatalf("user text replay = %v, want exactly [hello world] (no duplicate, no placeholder)", texts)
	}
	if images != 2 {
		t.Fatalf("image replay count = %d, want 2", images)
	}
}
