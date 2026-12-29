package acp

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitializeCapabilities(t *testing.T) {
	fb := newFakeBridge()
	c := startTestServer(t, fb)

	res := c.callResult("initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		},
		"clientInfo": map[string]any{"name": "test-client", "version": "1.0"},
	})
	if got := mustFloat(t, res["protocolVersion"], "protocolVersion"); got != 1 {
		t.Fatalf("protocolVersion = %v, want 1", got)
	}
	caps := mustMap(t, res["agentCapabilities"], "agentCapabilities")
	if !mustBool(t, caps["loadSession"], "loadSession") {
		t.Fatal("loadSession must be true")
	}
	prompt := mustMap(t, caps["promptCapabilities"], "promptCapabilities")
	if !mustBool(t, prompt["image"], "image") {
		t.Fatal("promptCapabilities.image must be true")
	}
	if mustBool(t, prompt["audio"], "audio") {
		t.Fatal("promptCapabilities.audio must be false")
	}
	if mustBool(t, prompt["embeddedContext"], "embeddedContext") {
		t.Fatal("promptCapabilities.embeddedContext must be false")
	}
	sessCaps := mustMap(t, caps["sessionCapabilities"], "sessionCapabilities")
	if _, ok := sessCaps["list"].(map[string]any); !ok {
		t.Fatalf("sessionCapabilities.list must be an object, got %v", sessCaps["list"])
	}
	if _, ok := sessCaps["title"].(map[string]any); !ok {
		t.Fatalf("sessionCapabilities.title must be an object, got %v", sessCaps["title"])
	}
	if _, ok := sessCaps["resume"].(map[string]any); !ok {
		t.Fatalf("sessionCapabilities.resume must be an object, got %v", sessCaps["resume"])
	}
	if _, ok := sessCaps["close"]; ok {
		t.Fatal("must not advertise sessionCapabilities.close")
	}
	if _, ok := sessCaps["delete"]; ok {
		t.Fatal("must not advertise sessionCapabilities.delete")
	}
	auth := mustSlice(t, res["authMethods"], "authMethods")
	if len(auth) != 0 {
		t.Fatalf("authMethods must be empty, got %v", auth)
	}
	info := mustMap(t, res["agentInfo"], "agentInfo")
	if info["name"] != "hai-harness" {
		t.Fatalf("agentInfo.name = %v", info["name"])
	}
	if info["version"] != Version {
		t.Fatalf("agentInfo.version = %v, want %v", info["version"], Version)
	}
}

func TestInitializeProtocolNegotiationAndValidation(t *testing.T) {
	fb := newFakeBridge()
	c := startTestServer(t, fb)

	// 客户端声明更高版本 → 回自己支持的版本（schema InitializeResponse 语义）。
	res := c.callResult("initialize", map[string]any{"protocolVersion": 7})
	if got := mustFloat(t, res["protocolVersion"], "protocolVersion"); got != ProtocolVersion {
		t.Fatalf("protocolVersion = %v, want %v", got, ProtocolVersion)
	}

	// 缺 protocolVersion → invalid_params
	code, _, dataCode := c.callError("initialize", map[string]any{})
	if code != rpcInvalidParams || dataCode != codeInvalidParams {
		t.Fatalf("missing protocolVersion: code=%d dataCode=%q", code, dataCode)
	}

	// authenticate 未广告 → method_not_found
	code, _, dataCode = c.callError("authenticate", map[string]any{"methodId": "x"})
	if code != rpcMethodNotFound || dataCode != codeMethodNotFound {
		t.Fatalf("authenticate: code=%d dataCode=%q", code, dataCode)
	}
}

func TestSessionNewSuccess(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb)
	c.initialize(nil)

	raw := t.TempDir()
	resolved, rerr := normalizeCwd(raw)
	if rerr != nil {
		t.Fatalf("normalizeCwd: %v", rerr.Message)
	}
	res := c.callResult("session/new", map[string]any{"cwd": raw, "mcpServers": []any{}})
	sid := mustString(t, res["sessionId"], "sessionId")
	if len(sid) != 32 {
		t.Fatalf("sessionId length = %d (%q), want 32 hex chars", len(sid), sid)
	}
	if _, err := hex.DecodeString(sid); err != nil {
		t.Fatalf("sessionId is not hex: %v", err)
	}
	modes := mustMap(t, res["modes"], "modes")
	if modes["currentModeId"] != "auto" {
		t.Fatalf("currentModeId = %v, want auto", modes["currentModeId"])
	}
	avail := mustSlice(t, modes["availableModes"], "availableModes")
	if len(avail) != 3 {
		t.Fatalf("availableModes len = %d, want 3", len(avail))
	}
	var ids []string
	for _, it := range avail {
		m := mustMap(t, it, "mode")
		ids = append(ids, mustString(t, m["id"], "mode.id"))
		if mustString(t, m["name"], "mode.name") == "" {
			t.Fatal("mode name must not be empty")
		}
	}
	if strings.Join(ids, ",") != "hitl,auto,full-access" {
		t.Fatalf("availableModes ids = %v", ids)
	}

	payload := fb.waitCall(t, "new_session", 2*time.Second)
	if payload["workspace"] != resolved {
		t.Fatalf("new_session workspace = %v, want %v", payload["workspace"], resolved)
	}
	if payload["id"] != sid {
		t.Fatalf("new_session id = %v, want %s", payload["id"], sid)
	}
	if _, has := payload["blocks_limit"]; has {
		t.Fatalf("session/new must not pass blocks_limit, got %v", payload)
	}

	notif := c.nextUpdate(sid, 2*time.Second)
	upd := updateOf(t, notif)
	if upd["sessionUpdate"] != "available_commands_update" {
		t.Fatalf("expected available_commands_update, got %v", upd["sessionUpdate"])
	}
	cmds := mustSlice(t, upd["availableCommands"], "availableCommands")
	if len(cmds) != 3 {
		t.Fatalf("availableCommands len = %d, want 3", len(cmds))
	}
	var names []string
	for _, it := range cmds {
		m := mustMap(t, it, "command")
		names = append(names, mustString(t, m["name"], "command.name"))
		if mustString(t, m["description"], "command.description") == "" {
			t.Fatal("command description must not be empty")
		}
	}
	if strings.Join(names, ",") != "compact,summary,clear" {
		t.Fatalf("command names = %v", names)
	}
}

func TestSessionNewRejectsMCPServers(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb)
	raw := t.TempDir()

	code, msg, dataCode := c.callError("session/new", map[string]any{
		"cwd":        raw,
		"mcpServers": []any{map[string]any{"name": "fs", "command": "mcp-fs"}},
	})
	if code != rpcInvalidParams || dataCode != codeMCPServersUnsupported {
		t.Fatalf("code=%d dataCode=%q msg=%q", code, dataCode, msg)
	}
	if !strings.Contains(strings.ToLower(msg), "mcp") {
		t.Fatalf("message should mention MCP: %q", msg)
	}
	if got := len(fb.callsOf("new_session")); got != 0 {
		t.Fatalf("bridge new_session must not be called on mcpServers rejection, got %d calls", got)
	}
}

func TestSessionNewInvalidCwdAndParams(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb)

	filePath := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		params map[string]any
		code   int
		data   string
	}{
		{"relative", map[string]any{"cwd": "relative/path", "mcpServers": []any{}}, rpcInvalidParams, codeInvalidCwd},
		{"missing", map[string]any{"cwd": filepath.Join(t.TempDir(), "nope"), "mcpServers": []any{}}, rpcInvalidParams, codeInvalidCwd},
		{"not a dir", map[string]any{"cwd": filePath, "mcpServers": []any{}}, rpcInvalidParams, codeInvalidCwd},
		{"empty", map[string]any{"cwd": "", "mcpServers": []any{}}, rpcInvalidParams, codeInvalidCwd},
		{"wrong type", map[string]any{"cwd": 42, "mcpServers": []any{}}, rpcInvalidParams, codeInvalidParams},
		{"bad mcp type", map[string]any{"cwd": t.TempDir(), "mcpServers": "nope"}, rpcInvalidParams, codeInvalidParams},
		{"unsupported additionalDirectories", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}, "additionalDirectories": []any{t.TempDir()}}, rpcInvalidParams, codeUnsupportedParameter},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, msg, dataCode := c.callError("session/new", tc.params)
			if code != tc.code || dataCode != tc.data {
				t.Fatalf("code=%d msg=%q dataCode=%q, want code=%d data=%q", code, msg, dataCode, tc.code, tc.data)
			}
		})
	}
	if got := len(fb.callsOf("new_session")); got != 0 {
		t.Fatalf("bridge new_session must not be called for invalid params, got %d", got)
	}
}

func TestSessionList(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(_ context.Context, typ string, _ map[string]any) (json.RawMessage, string, error) {
		if typ == "list" {
			return json.RawMessage(`{"sessions":[{"id":"s-1","title":"First","updated_at":1700000000000,"pinned":false,"running":false},{"id":"s-2","title":"","updated_at":0}]}`), "", nil
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb)
	raw := t.TempDir()
	resolved, _ := normalizeCwd(raw)

	res := c.callResult("session/list", map[string]any{"cwd": raw})
	sessions := mustSlice(t, res["sessions"], "sessions")
	if len(sessions) != 2 {
		t.Fatalf("sessions len = %d, want 2", len(sessions))
	}
	first := mustMap(t, sessions[0], "sessions[0]")
	if first["sessionId"] != "s-1" || first["cwd"] != resolved || first["title"] != "First" {
		t.Fatalf("unexpected first session: %v", first)
	}
	wantUpdated := time.UnixMilli(1700000000000).UTC().Format(time.RFC3339)
	if first["updatedAt"] != wantUpdated {
		t.Fatalf("updatedAt = %v, want %v", first["updatedAt"], wantUpdated)
	}
	second := mustMap(t, sessions[1], "sessions[1]")
	if _, has := second["updatedAt"]; has {
		t.Fatalf("updatedAt must be omitted when updated_at=0: %v", second)
	}
	if _, has := second["title"]; has {
		t.Fatalf("empty title should be omitted: %v", second)
	}

	call := fb.waitCall(t, "list", 2*time.Second)
	if call["workspace"] != resolved {
		t.Fatalf("list workspace = %v, want %v", call["workspace"], resolved)
	}

	// 缺 cwd → cwd_required（P0 明确报错，不跨工作区）
	code, _, dataCode := c.callError("session/list", map[string]any{})
	if code != rpcInvalidParams || dataCode != codeCwdRequired {
		t.Fatalf("missing cwd: code=%d dataCode=%q", code, dataCode)
	}
	code, _, dataCode = c.callError("session/list", map[string]any{"cwd": "relative"})
	if code != rpcInvalidParams || dataCode != codeInvalidCwd {
		t.Fatalf("invalid cwd: code=%d dataCode=%q", code, dataCode)
	}
}

func TestSessionSetTitle(t *testing.T) {
	c, fb, sid, resolved := startSessionServer(t)

	res := c.callResult("session/set_title", map[string]any{"sessionId": sid, "title": "  New Title  "})
	if res["title"] != "New Title" {
		t.Fatalf("title = %v, want trimmed New Title", res["title"])
	}
	call := fb.waitCall(t, "session_rename", 2*time.Second)
	if call["workspace"] != resolved || call["session_id"] != sid || call["title"] != "New Title" {
		t.Fatalf("unexpected session_rename payload: %v", call)
	}
	notif := c.nextUpdate(sid, 2*time.Second)
	upd := updateOf(t, notif)
	if upd["sessionUpdate"] != "session_info_update" || upd["title"] != "New Title" {
		t.Fatalf("unexpected session_info_update: %v", upd)
	}
	if _, ok := upd["updatedAt"].(string); !ok {
		t.Fatalf("session_info_update.updatedAt missing: %v", upd)
	}

	// 未知会话 → -32002 Resource not found + data.sessionId（schema 推荐形态）
	code, _, dataCode := c.callError("session/set_title", map[string]any{"sessionId": "nope", "title": "x"})
	if code != rpcSessionNotFound || dataCode != codeUnknownSession {
		t.Fatalf("unknown session: code=%d dataCode=%q", code, dataCode)
	}
	// 空标题（trim 后）→ -32602（不能把 bridge 的「空标题=清除覆盖」透传成成功）
	code, _, dataCode = c.callError("session/set_title", map[string]any{"sessionId": sid, "title": "   "})
	if code != rpcInvalidParams || dataCode != codeInvalidParams {
		t.Fatalf("empty title: code=%d dataCode=%q", code, dataCode)
	}

	// bridge 拒绝（标题过长）→ invalid_params
	fb.setHandler(func(_ context.Context, typ string, _ map[string]any) (json.RawMessage, string, error) {
		if typ == "session_rename" {
			return nil, "", &BridgeError{Message: "标题过长（≤80 字）"}
		}
		return json.RawMessage(`{}`), "", nil
	})
	code, msg, dataCode := c.callError("session/set_title", map[string]any{"sessionId": sid, "title": strings.Repeat("x", 100)})
	if code != rpcInvalidParams || dataCode != codeInvalidParams || !strings.Contains(msg, "标题过长") {
		t.Fatalf("bridge title error: code=%d dataCode=%q msg=%q", code, dataCode, msg)
	}
}

func TestSessionSetMode(t *testing.T) {
	c, fb, sid, resolved := startSessionServer(t)

	res := c.callResult("session/set_mode", map[string]any{"sessionId": sid, "modeId": "full-access"})
	if len(res) != 0 {
		t.Fatalf("set_mode result should be empty object, got %v", res)
	}
	call := fb.waitCall(t, "switch_mode", 2*time.Second)
	if call["workspace"] != resolved || call["session_id"] != sid || call["mode"] != "full-access" {
		t.Fatalf("unexpected switch_mode payload: %v", call)
	}
	notif := c.nextUpdate(sid, 2*time.Second)
	upd := updateOf(t, notif)
	if upd["sessionUpdate"] != "current_mode_update" || upd["currentModeId"] != "full-access" {
		t.Fatalf("unexpected current_mode_update: %v", upd)
	}

	// 本地校验非法模式
	code, msg, dataCode := c.callError("session/set_mode", map[string]any{"sessionId": sid, "modeId": "yolo"})
	if code != rpcInvalidParams || dataCode != codeInvalidMode || !strings.Contains(msg, "hitl") {
		t.Fatalf("invalid mode: code=%d dataCode=%q msg=%q", code, dataCode, msg)
	}
	if got := len(fb.callsOf("switch_mode")); got != 1 {
		t.Fatalf("switch_mode must not be called for invalid mode, got %d calls", got)
	}

	// bridge 返回 invalid_mode 也映射为 -32602 invalid_mode
	fb.setHandler(func(_ context.Context, typ string, _ map[string]any) (json.RawMessage, string, error) {
		if typ == "switch_mode" {
			return nil, "invalid_mode", &BridgeError{Code: "invalid_mode", Message: "unknown mode \"bogus\""}
		}
		return json.RawMessage(`{}`), "", nil
	})
	code, _, dataCode = c.callError("session/set_mode", map[string]any{"sessionId": sid, "modeId": "hitl"})
	if code != rpcInvalidParams || dataCode != codeInvalidMode {
		t.Fatalf("bridge invalid_mode: code=%d dataCode=%q", code, dataCode)
	}

	// 未知会话
	code, _, dataCode = c.callError("session/set_mode", map[string]any{"sessionId": "missing", "modeId": "auto"})
	if code != rpcSessionNotFound || dataCode != codeUnknownSession {
		t.Fatalf("unknown session: code=%d dataCode=%q", code, dataCode)
	}
	// 缺 modeId → invalid_params
	code, _, dataCode = c.callError("session/set_mode", map[string]any{"sessionId": sid})
	if code != rpcInvalidParams || dataCode != codeInvalidParams {
		t.Fatalf("missing modeId: code=%d dataCode=%q", code, dataCode)
	}
}

func TestJSONRPCErrorsAndEdges(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb)

	// 未知方法
	code, _, dataCode := c.callError("no/such_method", map[string]any{})
	if code != rpcMethodNotFound || dataCode != codeMethodNotFound {
		t.Fatalf("unknown method: code=%d dataCode=%q", code, dataCode)
	}

	// 未知会话（prompt / cancel-request）
	code, _, dataCode = c.callError("session/prompt", promptParams("missing-session", "hi"))
	if code != rpcSessionNotFound || dataCode != codeUnknownSession {
		t.Fatalf("unknown session prompt: code=%d dataCode=%q", code, dataCode)
	}

	// 畸形 JSON → -32700（id 为 null）
	c.writeRaw("{not json")
	resp := c.rawMsgs.pop(func(m map[string]any) bool {
		_, hasErr := m["error"]
		return hasErr && m["id"] == nil
	}, 2*time.Second)
	if resp == nil {
		t.Fatal("expected parse error response with id null")
	}
	code, _, dataCode = awaitError(t, resp)
	if code != rpcParseError || dataCode != codeParseError {
		t.Fatalf("parse error: code=%d dataCode=%q", code, dataCode)
	}

	// 合法 JSON 但不是对象 → -32600
	c.writeRaw("[]")
	resp = c.rawMsgs.pop(func(m map[string]any) bool {
		_, hasErr := m["error"]
		return hasErr && m["id"] == nil
	}, 2*time.Second)
	if resp == nil {
		t.Fatal("expected invalid request response")
	}
	code, _, dataCode = awaitError(t, resp)
	if code != rpcInvalidRequest || dataCode != codeInvalidRequest {
		t.Fatalf("non-object request: code=%d dataCode=%q", code, dataCode)
	}

	// 错误 jsonrpc 版本 → -32600
	c.writeRaw(`{"jsonrpc":"1.0","id":99,"method":"initialize","params":{"protocolVersion":1}}`)
	resp = c.rawMsgs.pop(func(m map[string]any) bool {
		id, _ := m["id"].(float64)
		_, hasErr := m["error"]
		return hasErr && id == 99
	}, 2*time.Second)
	if resp == nil {
		t.Fatal("expected invalid request for wrong jsonrpc")
	}
	code, _, _ = awaitError(t, resp)
	if code != rpcInvalidRequest {
		t.Fatalf("wrong jsonrpc version: code=%d", code)
	}

	// 有 id 无 method 无 result/error → -32600（echo id）
	c.writeRaw(`{"jsonrpc":"2.0","id":77}`)
	resp = c.rawMsgs.pop(func(m map[string]any) bool {
		id, _ := m["id"].(float64)
		_, hasErr := m["error"]
		return hasErr && id == 77
	}, 2*time.Second)
	if resp == nil {
		t.Fatal("expected invalid request for missing method")
	}
	code, _, _ = awaitError(t, resp)
	if code != rpcInvalidRequest {
		t.Fatalf("missing method: code=%d", code)
	}

	// 字符串 id 原样回显
	c.writeRaw(`{"jsonrpc":"2.0","id":"req-abc","method":"initialize","params":{"protocolVersion":1}}`)
	resp = c.rawMsgs.pop(func(m map[string]any) bool {
		return m["id"] == "req-abc"
	}, 2*time.Second)
	if resp == nil {
		t.Fatal("expected response echoing string id")
	}
	if _, ok := resp["result"].(map[string]any); !ok {
		t.Fatalf("string id response missing result: %v", resp)
	}

	// 未知通知不回复，且不破坏后续请求
	c.notify("unknown/notification", map[string]any{"x": 1})
	res2 := c.callResult("initialize", map[string]any{"protocolVersion": 1})
	if mustFloat(t, res2["protocolVersion"], "protocolVersion") != 1 {
		t.Fatalf("server broken after unknown notification")
	}

	// 非 JSON 的响应行不会炸 server（命令行里多余空行/非对象）
	c.writeRaw(`{"jsonrpc":"2.0","method":"session/cancel"}`) // 缺 sessionId 的通知：忽略
	if got := c.callResult("initialize", map[string]any{"protocolVersion": 1}); got == nil {
		t.Fatal("server must stay alive")
	}
}
