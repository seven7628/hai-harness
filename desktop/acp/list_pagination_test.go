package acp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSessionListCursorPaginationDeterministic(t *testing.T) {
	fb := newFakeBridge()
	const rows = `{"sessions":[
		{"id":"s-b","title":"B","updated_at":200},
		{"id":"s-a","title":"A","updated_at":200},
		{"id":"s-c","title":"C","updated_at":300},
		{"id":"s-d","title":"D","updated_at":100}
	]}`
	fb.setHandler(func(_ context.Context, typ string, _ map[string]any) (json.RawMessage, string, error) {
		if typ == "list" {
			return json.RawMessage(rows), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb, WithListPageSize(2))
	raw := t.TempDir()
	c.initialize(nil)

	res1 := c.callResult("session/list", map[string]any{"cwd": raw})
	page1 := mustSlice(t, res1["sessions"], "sessions")
	if len(page1) != 2 {
		t.Fatalf("page1 len = %d, want 2", len(page1))
	}
	var got1 []string
	for _, it := range page1 {
		got1 = append(got1, mustString(t, mustMap(t, it, "session")["sessionId"], "sessionId"))
	}
	if strings.Join(got1, ",") != "s-c,s-a" {
		t.Fatalf("page1 ids = %v, want [s-c s-a] (updatedAt desc, id asc tie-break)", got1)
	}
	cursor, _ := res1["nextCursor"].(string)
	if cursor == "" {
		t.Fatal("expected nextCursor for page1")
	}

	res2 := c.callResult("session/list", map[string]any{"cwd": raw, "cursor": cursor})
	page2 := mustSlice(t, res2["sessions"], "sessions")
	if len(page2) != 2 {
		t.Fatalf("page2 len = %d, want 2", len(page2))
	}
	var got2 []string
	for _, it := range page2 {
		got2 = append(got2, mustString(t, mustMap(t, it, "session")["sessionId"], "sessionId"))
	}
	if strings.Join(got2, ",") != "s-b,s-d" {
		t.Fatalf("page2 ids = %v, want [s-b s-d]", got2)
	}
	if _, has := res2["nextCursor"]; has {
		t.Fatalf("last page must omit nextCursor: %v", res2)
	}

	// 游标超出末尾：返回空数组（不是 null）且无 nextCursor。
	res3 := c.callResult("session/list", map[string]any{"cwd": raw, "cursor": encodeListCursor(4)})
	page3, ok := res3["sessions"].([]any)
	if !ok || len(page3) != 0 {
		t.Fatalf("beyond-end page = %v, want empty array", res3["sessions"])
	}
	if _, has := res3["nextCursor"]; has {
		t.Fatalf("beyond-end must not return nextCursor: %v", res3)
	}
}

func TestSessionListInvalidCursor(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, _ map[string]any) (json.RawMessage, string, error) {
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	raw := t.TempDir()

	badCursors := []string{
		"not-base64!!",
		base64.RawURLEncoding.EncodeToString([]byte(`{"v":2,"o":0}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"o":-1}`)),
		base64.RawURLEncoding.EncodeToString([]byte(`not-json`)),
	}
	for _, cursor := range badCursors {
		code, _, dataCode := c.callError("session/list", map[string]any{"cwd": raw, "cursor": cursor})
		if code != rpcInvalidParams || dataCode != codeInvalidCursor {
			t.Fatalf("cursor %q: code=%d dataCode=%q, want %d/%s", cursor, code, dataCode, rpcInvalidParams, codeInvalidCursor)
		}
	}
	if got := len(fb.callsOf("list")); got != 0 {
		t.Fatalf("invalid cursor must not call bridge list, got %d calls", got)
	}
}

func TestSessionListRememberWorkspaceForSetTitle(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		switch typ {
		case "list":
			return json.RawMessage(`{"sessions":[{"id":"listed-session","title":"Old","updated_at":100}]}`), "", nil
		case "session_rename":
			b, _ := json.Marshal(map[string]any{"changed": true, "sessions": []any{}})
			return b, "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	raw := t.TempDir()
	resolved, _ := normalizeCwd(raw)
	c.initialize(nil)

	res := c.callResult("session/list", map[string]any{"cwd": raw})
	if len(mustSlice(t, res["sessions"], "sessions")) != 1 {
		t.Fatalf("list sessions = %v", res)
	}
	// 会话不在本连接活跃（没 load 过），但 set_title 应能通过 list 记住的 workspace 完成
	titleRes := c.callResult("session/set_title", map[string]any{"sessionId": "listed-session", "title": "Renamed"})
	if titleRes["title"] != "Renamed" {
		t.Fatalf("set_title result = %v", titleRes)
	}
	call := fb.waitCall(t, "session_rename", 2*time.Second)
	if call["workspace"] != resolved || call["session_id"] != "listed-session" || call["title"] != "Renamed" {
		t.Fatalf("session_rename payload = %v", call)
	}
	upd := updateOf(t, c.nextUpdate("listed-session", 2*time.Second))
	if upd["sessionUpdate"] != "session_info_update" || upd["title"] != "Renamed" {
		t.Fatalf("session_info_update = %v", upd)
	}

	// 从未见过的会话 → -32002 + data.sessionId
	resp := c.call("session/set_title", map[string]any{"sessionId": "never-seen", "title": "x"})
	code, _, dataCode := awaitError(t, resp)
	if code != rpcSessionNotFound || dataCode != codeUnknownSession {
		t.Fatalf("unknown set_title: code=%d dataCode=%q", code, dataCode)
	}
	errObj, _ := resp["error"].(map[string]any)
	data, _ := errObj["data"].(map[string]any)
	if data["sessionId"] != "never-seen" {
		t.Fatalf("error data = %v, want sessionId never-seen", data)
	}
}
