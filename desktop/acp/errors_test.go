package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMapBridgeError(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		wantCode int
		wantData string
		wantSub  string
	}{
		{"nil", nil, 0, "", ""},
		{"session_not_found", &BridgeError{Code: "session_not_found", Message: "session not found"}, rpcSessionNotFound, codeUnknownSession, ""},
		{"invalid_mode", &BridgeError{Code: "invalid_mode", Message: "unknown mode"}, rpcInvalidParams, codeInvalidMode, "hitl"},
		{"provider_no_key", &BridgeError{Code: "provider_no_key", Message: "no key"}, rpcAuthRequired, codeAuthRequired, "provider"},
		{"provider_oauth", &BridgeError{Code: "provider_oauth_not_logged_in", Message: "oauth"}, rpcAuthRequired, codeAuthRequired, ""},
		{"unauthorized", &BridgeError{Code: "unauthorized", Message: "unauthorized"}, rpcAuthRequired, codeAuthRequired, ""},
		{"plugin_workspace_invalid", &BridgeError{Code: "plugin_workspace_invalid", Message: "bad plugin ws"}, rpcDenied, codeDenied, ""},
		{"denied", &BridgeError{Code: "denied", Message: "nope"}, rpcDenied, codeDenied, ""},
		{"bridge_timeout", &BridgeError{Code: "bridge_timeout", Message: "slow"}, rpcInternalError, codeBridgeTimeout, ""},
		{"bridge_unavailable", &BridgeError{Code: "bridge_unavailable", Message: "dead"}, rpcInternalError, codeBridgeUnavailable, ""},
		{"command_too_large", &BridgeError{Code: "command_too_large", Message: "big"}, rpcInvalidParams, codePromptTooLarge, ""},
		{"image_too_large", &BridgeError{Code: "image_too_large", Message: "big image"}, rpcInvalidParams, codeInvalidParams, ""},
		{"session_locked text", &BridgeError{Message: `session "s1" is locked by another instance`}, rpcSessionLocked, codeSessionLocked, "another HAI process"},
		{"session not found text", &BridgeError{Message: "session not found"}, rpcSessionNotFound, codeUnknownSession, ""},
		{"no api key text", &BridgeError{Message: "provider: no API key"}, rpcAuthRequired, codeAuthRequired, ""},
		{"title too long text", &BridgeError{Message: "标题过长（≤80 字）"}, rpcInvalidParams, codeInvalidParams, ""},
		{"unknown code passthrough", &BridgeError{Code: "weird_code", Message: "huh"}, rpcInternalError, "weird_code", ""},
		{"unknown text", &BridgeError{Message: "something odd"}, rpcInternalError, codeBridgeError, ""},
		{"context deadline", context.DeadlineExceeded, rpcInternalError, codeBridgeTimeout, ""},
		{"context canceled", context.Canceled, rpcInternalError, codeBridgeUnavailable, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := mapBridgeError(tc.err, "")
			if tc.err == nil {
				if got != nil {
					t.Fatalf("expected nil, got %#v", got)
				}
				return
			}
			if got == nil {
				t.Fatalf("expected error, got nil")
			}
			if got.Code != tc.wantCode {
				t.Fatalf("code = %d, want %d (message %q)", got.Code, tc.wantCode, got.Message)
			}
			m, _ := got.Data.(map[string]any)
			if m["code"] != tc.wantData {
				t.Fatalf("data.code = %v, want %s", m["code"], tc.wantData)
			}
			if tc.wantSub != "" && !strings.Contains(strings.ToLower(got.Message), strings.ToLower(tc.wantSub)) {
				t.Fatalf("message %q missing %q", got.Message, tc.wantSub)
			}
		})
	}
}

func TestMapBridgeErrorFallbackCode(t *testing.T) {
	got := mapBridgeError(errors.New("plain failure"), "invalid_mode")
	if got.Code != rpcInvalidParams {
		t.Fatalf("code = %d, want %d", got.Code, rpcInvalidParams)
	}
}

func TestMapRunError(t *testing.T) {
	e := mapRunError("boom", "rate_limit")
	if e.Code != rpcRunError || e.Message != "boom" {
		t.Fatalf("run error = %#v", e)
	}
	if m, _ := e.Data.(map[string]any); m["code"] != "rate_limit" {
		t.Fatalf("data.code = %v", m["code"])
	}
	e = mapRunError("", "")
	if e.Message != "agent run failed" {
		t.Fatalf("empty message = %q", e.Message)
	}
	if m, _ := e.Data.(map[string]any); m["code"] != "generic" {
		t.Fatalf("empty kind data.code = %v", m["code"])
	}
}

func TestServerBridgeTimeoutMapping(t *testing.T) {
	fb := newFakeBridge()
	fb.setHandler(func(ctx context.Context, typ string, payload map[string]any) (json.RawMessage, string, error) {
		if typ == "new_session" {
			<-ctx.Done()
			return nil, "", ctx.Err()
		}
		return json.RawMessage(`{}`), "", nil
	})
	c := startTestServer(t, fb, WithCallTimeout(50*time.Millisecond))
	c.initialize(nil)
	code, msg, dataCode := c.callError("session/new", map[string]any{"cwd": t.TempDir(), "mcpServers": []any{}})
	if code != rpcInternalError || dataCode != codeBridgeTimeout {
		t.Fatalf("timeout mapping: code=%d dataCode=%q msg=%q", code, dataCode, msg)
	}
}

func TestReadBoundedLine(t *testing.T) {
	// 小缓冲强制触发 bufio.ErrBufferFull 分片
	raw := "abc\r\n" + strings.Repeat("x", 25) + "\n" + "ok\n" + "tail"
	r := bufio.NewReaderSize(strings.NewReader(raw), 4)

	line, err := readBoundedLine(r, 10)
	if err != nil || string(line) != "abc" {
		t.Fatalf("line1 = %q err=%v", line, err)
	}
	_, err = readBoundedLine(r, 10)
	if err != errLineTooLong {
		t.Fatalf("overlong line err = %v, want errLineTooLong", err)
	}
	line, err = readBoundedLine(r, 10)
	if err != nil || string(line) != "ok" {
		t.Fatalf("line3 = %q err=%v", line, err)
	}
	// 末尾无换行的行
	line, err = readBoundedLine(r, 10)
	if err != nil || string(line) != "tail" {
		t.Fatalf("final line = %q err=%v", line, err)
	}
	if _, err = readBoundedLine(r, 10); err == nil {
		t.Fatal("expected EOF after final line")
	}
}

func TestIDKeyNormalization(t *testing.T) {
	keyInt, ok := idKey(json.RawMessage(`41`))
	keyFloat, ok2 := idKey(json.RawMessage(`41.0`))
	keyStr, ok3 := idKey(json.RawMessage(`"41"`))
	if !ok || !ok2 || !ok3 {
		t.Fatalf("idKey rejected valid ids")
	}
	if keyInt != canonicalIntID(41) || keyFloat != keyInt {
		t.Fatalf("numeric id keys: %q vs %q vs %q", keyInt, keyFloat, canonicalIntID(41))
	}
	if keyStr == keyInt {
		t.Fatalf("string and numeric ids must not collide: %q", keyStr)
	}
	if _, ok := idKey(json.RawMessage(`null`)); ok {
		t.Fatal("null id must not be treated as present")
	}
}

func TestRPCWriterConcurrentCompleteLines(t *testing.T) {
	buf := &safeBuffer{}
	w := newRPCWriter(buf)
	const n = 40
	done := make(chan struct{})
	for i := 0; i < n; i++ {
		i := i
		go func() {
			defer func() { done <- struct{}{} }()
			m := map[string]any{
				"jsonrpc": "2.0",
				"method":  "session/update",
				"params":  map[string]any{"i": i, "text": strings.Repeat("x", 200)},
			}
			if err := w.write(m); err != nil {
				t.Errorf("write: %v", err)
			}
		}()
	}
	for i := 0; i < n; i++ {
		<-done
	}
	lines := strings.Split(strings.TrimSuffix(buf.String(), "\n"), "\n")
	if len(lines) != n {
		t.Fatalf("lines = %d, want %d", len(lines), n)
	}
	seen := map[int]bool{}
	for _, ln := range lines {
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("partial interleaved line: %q", ln)
		}
		params := m["params"].(map[string]any)
		seen[int(params["i"].(float64))] = true
	}
	if len(seen) != n {
		t.Fatalf("unique lines = %d, want %d", len(seen), n)
	}

	// marshalLine 不转义 HTML 字符
	line, err := marshalLine(textContentBlock{Type: "text", Text: "<b>a&b</b>"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(line), `\u003c`) || !strings.Contains(string(line), "<b>") {
		t.Fatalf("HTML unexpectedly escaped: %s", line)
	}
}

func TestErrorCodesMatchSchema(t *testing.T) {
	// docs/acp-schema.json ErrorCode: -32000 Authentication required, -32002 Resource not found.
	if rpcAuthRequired != -32000 {
		t.Fatalf("rpcAuthRequired = %d, want -32000 (schema Authentication required)", rpcAuthRequired)
	}
	if rpcSessionNotFound != -32002 {
		t.Fatalf("rpcSessionNotFound = %d, want -32002 (schema Resource not found)", rpcSessionNotFound)
	}
	e := errUnknownSession("sid-1")
	if e.Code != rpcSessionNotFound || e.Data.(map[string]any)["code"] != codeUnknownSession {
		t.Fatalf("errUnknownSession = %#v", e)
	}
	if e.Data.(map[string]any)["sessionId"] != "sid-1" {
		t.Fatalf("errUnknownSession data = %v, want sessionId", e.Data)
	}
	auth := mapBridgeError(&BridgeError{Code: "provider_no_key", Message: "no key"}, "")
	if auth.Code != -32000 {
		t.Fatalf("auth bridge error code = %d, want -32000", auth.Code)
	}
	if m := auth.Data.(map[string]any); m["code"] != codeAuthRequired {
		t.Fatalf("auth data.code = %v", m)
	}
	run := mapRunError("boom", "rate_limit")
	if run.Code == rpcAuthRequired || run.Code == rpcSessionNotFound {
		t.Fatalf("run error code %d must not collide with schema-defined codes", run.Code)
	}
}
