package externalagent

// fake ACP agent helper: the test binary re-executes itself with
// GO_WANT_FAKE_ACP=1 in the environment and speaks JSON-RPC 2.0 over stdio.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

const fakeSessionID = "fake-session-1"

func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_FAKE_ACP") == "1" {
		os.Exit(runFakeACP())
	}
	os.Exit(m.Run())
}

func fakeWrite(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = os.Stdout.Write(b)
}

func fakeResult(id json.RawMessage, result any) {
	fakeWrite(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(append([]byte(nil), id...)),
		"result":  result,
	})
}

func fakeError(id json.RawMessage, code int, message string) {
	fakeWrite(map[string]any{
		"jsonrpc": "2.0",
		"id":      json.RawMessage(append([]byte(nil), id...)),
		"error":   map[string]any{"code": code, "message": message},
	})
}

func fakeNotify(method string, params any) {
	fakeWrite(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// fakeCurrentSessionID is the session id the fake agent announces in
// session/update (session/new gives fakeSessionID; a resumed session keeps the
// id the client passed in).
var fakeCurrentSessionID = fakeSessionID

func fakeSendUpdate(update map[string]any) {
	fakeNotify("session/update", map[string]any{"sessionId": fakeCurrentSessionID, "update": update})
}

func fakeTextChunk(text string) {
	fakeSendUpdate(map[string]any{
		"sessionUpdate": "agent_message_chunk",
		"content":       map[string]any{"type": "text", "text": text},
	})
}

func fakeRawString(m map[string]json.RawMessage, k string) string {
	var s string
	if raw, ok := m[k]; ok {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

func fakeRawID(m map[string]json.RawMessage) (int64, bool) {
	raw, ok := m["id"]
	if !ok {
		return 0, false
	}
	s := strings.TrimSpace(string(raw))
	if strings.HasPrefix(s, `"`) {
		var str string
		if json.Unmarshal(raw, &str) == nil {
			s = strings.TrimSpace(str)
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// awaitFakeResponse reads lines until the response for wantID arrives.
func awaitFakeResponse(lines <-chan map[string]json.RawMessage, wantID int64) (map[string]json.RawMessage, bool) {
	for m := range lines {
		if fakeRawString(m, "method") != "" {
			continue // notification (e.g. late session/cancel) — ignore here
		}
		id, ok := fakeRawID(m)
		if !ok || id != wantID {
			continue
		}
		return m, true
	}
	return nil, false
}

func runFakeACP() int {
	mode := os.Getenv("FAKE_ACP_MODE")
	lines := make(chan map[string]json.RawMessage, 16)
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var m map[string]json.RawMessage
			if json.Unmarshal([]byte(line), &m) != nil {
				continue
			}
			lines <- m
		}
		close(lines)
	}()

	var nextAgentReqID int64 = 100
	var pendingPromptID json.RawMessage
	var sessionCwd string
	resumedSessionID := ""

	for msg := range lines {
		method := fakeRawString(msg, "method")
		id := msg["id"]
		switch method {
		case "initialize":
			var params struct {
				ProtocolVersion    int `json:"protocolVersion"`
				ClientCapabilities struct {
					FS struct {
						ReadTextFile  bool `json:"readTextFile"`
						WriteTextFile bool `json:"writeTextFile"`
					} `json:"fs"`
					Terminal    bool `json:"terminal"`
					Elicitation *struct {
						Form map[string]any `json:"form"`
					} `json:"elicitation"`
				} `json:"clientCapabilities"`
			}
			_ = json.Unmarshal(msg["params"], &params)
			if params.ProtocolVersion != 1 || params.ClientCapabilities.Terminal ||
				params.ClientCapabilities.FS.ReadTextFile || params.ClientCapabilities.FS.WriteTextFile {
				fmt.Fprintln(os.Stderr, "bad initialize params")
				return 7
			}
			if mode == "elicitation" && (params.ClientCapabilities.Elicitation == nil || params.ClientCapabilities.Elicitation.Form == nil) {
				fmt.Fprintln(os.Stderr, "elicitation capability missing")
				return 9
			}
			if mode == "bad_version" {
				fakeResult(id, map[string]any{"protocolVersion": 2})
				continue
			}
			fakeResult(id, map[string]any{
				"protocolVersion":   1,
				"agentCapabilities": map[string]any{},
			})
		case "session/resume", "session/load":
			if mode != "resume_ok" {
				fakeError(id, -32601, "Method not found: "+method)
				continue
			}
			var params struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(msg["params"], &params)
			if params.SessionID == "" {
				fmt.Fprintln(os.Stderr, "bad resume params")
				return 11
			}
			resumedSessionID = params.SessionID
			fakeCurrentSessionID = params.SessionID
			fakeResult(id, map[string]any{})
		case "session/new":
			var params struct {
				Cwd        string            `json:"cwd"`
				McpServers []json.RawMessage `json:"mcpServers"`
			}
			_ = json.Unmarshal(msg["params"], &params)
			if params.Cwd == "" || params.McpServers == nil {
				fmt.Fprintln(os.Stderr, "bad session/new params")
				return 8
			}
			sessionCwd = params.Cwd
			fakeResult(id, map[string]any{"sessionId": fakeSessionID})
		case "session/prompt":
			if mode == "hang" {
				// Unresponsive agent: ignore stdin/EOF forever (Close must kill it).
				fakeTextChunk("hanging")
				for {
					time.Sleep(time.Second)
				}
			}
			switch mode {
			case "slow_cancel":
				pendingPromptID = append(json.RawMessage(nil), id...)
				fakeTextChunk("waiting")
			case "error_response":
				fakeError(id, -32000, "boom")
			case "refusal":
				fakeTextChunk("no")
				fakeResult(id, map[string]any{"stopReason": "refusal"})
			case "crash":
				fakeTextChunk("partial")
				fmt.Fprintln(os.Stderr, "panic: boom")
				return 2
			case "permission":
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call",
					"toolCallId":    "call-1",
					"title":         "bash: ls",
					"name":          "bash",
					"kind":          "execute",
					"rawInput":      map[string]any{"command": "ls"},
					"status":        "pending",
				})
				reqID := nextAgentReqID
				nextAgentReqID++
				fakeWrite(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"method":  "session/request_permission",
					"params": map[string]any{
						"sessionId": fakeSessionID,
						"toolCall": map[string]any{
							"toolCallId": "call-1",
							"title":      "bash: ls",
							"kind":       "execute",
							"rawInput":   map[string]any{"command": "ls"},
						},
						"options": []any{
							map[string]any{"optionId": "opt-allow-once", "name": "Allow once", "kind": "allow_once"},
							map[string]any{"optionId": "opt-allow-always", "name": "Always allow", "kind": "allow_always"},
							map[string]any{"optionId": "opt-reject-once", "name": "Reject", "kind": "reject_once"},
							map[string]any{"optionId": "opt-reject-always", "name": "Always reject", "kind": "reject_always"},
						},
					},
				})
				decision := "cancelled"
				if resp, ok := awaitFakeResponse(lines, reqID); ok {
					var r struct {
						Outcome struct {
							Outcome  string `json:"outcome"`
							OptionID string `json:"optionId"`
						} `json:"outcome"`
					}
					if json.Unmarshal(resp["result"], &r) == nil {
						if r.Outcome.Outcome == "selected" {
							decision = r.Outcome.OptionID
						}
					}
				}
				fakeTextChunk("decision=" + decision)
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			case "host_requests":
				reqID := nextAgentReqID
				nextAgentReqID++
				fakeWrite(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"method":  "elicitation/create",
					"params":  map[string]any{"message": "pick one"},
				})
				action := "no-response"
				if resp, ok := awaitFakeResponse(lines, reqID); ok {
					var r struct {
						Action string `json:"action"`
					}
					if json.Unmarshal(resp["result"], &r) == nil {
						action = r.Action
					}
				}
				fakeTextChunk("elicitation=" + action)

				reqID2 := nextAgentReqID
				nextAgentReqID++
				fakeWrite(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID2,
					"method":  "fs/read_text_file",
					"params":  map[string]any{"sessionId": fakeSessionID, "path": "/nope"},
				})
				code := 0
				if resp, ok := awaitFakeResponse(lines, reqID2); ok {
					if rawErr, has := resp["error"]; has {
						var r struct {
							Code int `json:"code"`
						}
						if json.Unmarshal(rawErr, &r) == nil {
							code = r.Code
						}
					}
				}
				fakeTextChunk(fmt.Sprintf("fs_error=%d", code))
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			case "elicitation":
				reqID := nextAgentReqID
				nextAgentReqID++
				fakeWrite(map[string]any{
					"jsonrpc": "2.0",
					"id":      reqID,
					"method":  "elicitation/create",
					"params": map[string]any{
						"sessionId": fakeSessionID,
						"message":   "pick config",
						"mode":      "form",
						"requestedSchema": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"choice": map[string]any{"type": "string", "enum": []any{"alpha", "beta"}},
								"note":   map[string]any{"type": "string", "title": "Note"},
							},
						},
					},
				})
				action := "no-response"
				content := ""
				if resp, ok := awaitFakeResponse(lines, reqID); ok {
					var r struct {
						Action  string          `json:"action"`
						Content json.RawMessage `json:"content"`
					}
					if json.Unmarshal(resp["result"], &r) == nil {
						action = r.Action
						content = strings.TrimSpace(string(r.Content))
					}
				}
				fakeTextChunk("elicit=" + action + " content=" + content)
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			case "resume_ok":
				fakeTextChunk("resumed:" + resumedSessionID)
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			case "noisy":
				// Non-JSON lines interleaved with valid JSON-RPC must be ignored,
				// not break the stream (plan D11).
				fmt.Fprintln(os.Stdout, "starting adapter...")
				fakeTextChunk("hi")
				fmt.Fprintln(os.Stdout, "{not json at all")
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			case "stderr_flood":
				// A single stderr line larger than any pipe buffer: if the client
				// stops draining, this write blocks forever and Prompt never
				// completes.
				fmt.Fprintln(os.Stderr, strings.Repeat("e", 2<<20))
				fakeTextChunk("flooded")
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			case "tool_progress":
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call",
					"toolCallId":    "call-p",
					"title":         "grep",
					"name":          "grep",
					"kind":          "search",
					"rawInput":      map[string]any{"q": "x"},
					"status":        "in_progress",
				})
				// Progress update without status (all ToolCallUpdate fields are
				// optional): must not be treated as a terminal result.
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call_update",
					"toolCallId":    "call-p",
					"content": []any{
						map[string]any{
							"type":    "content",
							"content": map[string]any{"type": "text", "text": "partial"},
						},
					},
				})
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call_update",
					"toolCallId":    "call-p",
					"status":        "completed",
				})
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			case "env":
				keys := []string{
					"HARNESS_API_KEY", "OTHER_API_TOKEN", "MY_SECRET", "PLAIN_TOKEN",
					"API_TOKEN", "FAKE_CONFIG_VAR", "USER_API_KEY", "HOME", "PATH",
				}
				vals := map[string]string{}
				for _, k := range keys {
					if v, ok := os.LookupEnv(k); ok {
						vals[k] = v
					}
				}
				payload, _ := json.Marshal(map[string]any{
					"env": vals,
					"cwd": sessionCwd,
				})
				fakeTextChunk("env:" + string(payload))
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			default: // happy
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "agent_thought_chunk",
					"content":       map[string]any{"type": "text", "text": "thinking..."},
				})
				fakeTextChunk("Hello")
				fakeTextChunk(" world")
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call",
					"toolCallId":    "call-1",
					"title":         "bash: ls",
					"name":          "bash",
					"kind":          "execute",
					"rawInput":      map[string]any{"command": "ls"},
					"status":        "in_progress",
				})
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call_update",
					"toolCallId":    "call-1",
					"status":        "completed",
					"content": []any{
						map[string]any{
							"type":    "content",
							"content": map[string]any{"type": "text", "text": "a.txt\nb.txt"},
						},
					},
				})
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call",
					"toolCallId":    "call-2",
					"title":         "bash: false",
					"name":          "bash",
					"kind":          "execute",
					"rawInput":      map[string]any{"command": "false"},
					"status":        "in_progress",
				})
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "tool_call_update",
					"toolCallId":    "call-2",
					"status":        "failed",
					"content": []any{
						map[string]any{
							"type":    "content",
							"content": map[string]any{"type": "text", "text": "boom"},
						},
					},
				})
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "usage_update",
					"used":          1200,
					"size":          200000,
					"cost":          map[string]any{"amount": 0.0123, "currency": "USD"},
				})
				fakeSendUpdate(map[string]any{
					"sessionUpdate": "plan",
					"entries": []any{
						map[string]any{"content": "step one", "status": "in_progress", "priority": "high"},
					},
				})
				fakeResult(id, map[string]any{"stopReason": "end_turn"})
			}
		case "session/cancel":
			if len(pendingPromptID) > 0 {
				fakeResult(pendingPromptID, map[string]any{"stopReason": "cancelled"})
				pendingPromptID = nil
			}
		}
	}
	return 0
}
