package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

func TestResolveBridgePathOrder(t *testing.T) {
	dir := t.TempDir()
	exe := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	notExec := filepath.Join(dir, "plain.txt")
	if err := os.WriteFile(notExec, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	explicit := exe("explicit-bridge")
	envBridge := exe("env-bridge")
	exeDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(exeDir, "hai-bridge")
	if err := os.WriteFile(sibling, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pathBridge := exe("path-bridge")

	cases := []struct {
		name       string
		explicit   string
		env        string
		executable string
		lookPath   string
		want       string
		wantErr    bool
	}{
		{"explicit wins", explicit, envBridge, filepath.Join(exeDir, "hai-acp"), pathBridge, explicit, false},
		{"explicit invalid does not fall through", notExec, envBridge, filepath.Join(exeDir, "hai-acp"), pathBridge, "", true},
		{"env when explicit empty", "", envBridge, filepath.Join(exeDir, "hai-acp"), pathBridge, envBridge, false},
		{"env invalid errors", "", filepath.Join(dir, "missing"), filepath.Join(exeDir, "hai-acp"), pathBridge, "", true},
		{"sibling of executable", "", "", filepath.Join(exeDir, "hai-acp"), pathBridge, sibling, false},
		{"path lookup last", "", "", filepath.Join(dir, "nowhere", "hai-acp"), pathBridge, pathBridge, false},
		{"not found", "", "", filepath.Join(dir, "nowhere", "hai-acp"), "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveBridgePathWith(
				tc.explicit,
				func(string) string { return tc.env },
				func() (string, error) { return tc.executable, nil },
				func(string) (string, error) {
					if tc.lookPath == "" {
						return "", errors.New("not found")
					}
					return tc.lookPath, nil
				},
			)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got path %q", got)
				}
				var be *BridgeError
				if !errors.As(err, &be) || be.Code != codeBridgeUnavailable {
					t.Fatalf("expected bridge_unavailable BridgeError, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("path = %q, want %q", got, tc.want)
			}
		})
	}
}

func newTestBridgeClientParser() (*BridgeClient, *[]string) {
	var mu sync.Mutex
	var received []string
	c := &BridgeClient{
		pending: map[int64]chan bridgeCallResult{},
		logf:    func(string, ...any) {},
	}
	c.SetEventHandler(func(sessionID string, ev events.Event) {
		mu.Lock()
		received = append(received, fmt.Sprintf("%s:%s", sessionID, ev.Type()))
		mu.Unlock()
	})
	return c, &received
}

func TestBridgeClientHandleCommandResponse(t *testing.T) {
	c, _ := newTestBridgeClientParser()

	ch := make(chan bridgeCallResult, 1)
	c.pending[7] = ch
	c.handleLine([]byte(`{"event_type":"command_response","id":7,"ok":true,"error":"","data":{"session_id":"s1"},"workspace":"/w"}`))
	select {
	case res := <-ch:
		if res.err != nil {
			t.Fatalf("unexpected error: %v", res.err)
		}
		if !strings.Contains(string(res.data), `"session_id":"s1"`) {
			t.Fatalf("data = %s", res.data)
		}
	default:
		t.Fatal("pending call not resolved")
	}

	// ok=true + code（如 interrupt_fallback）：err 仍为 nil，code 透出给调用方
	ch2 := make(chan bridgeCallResult, 1)
	c.pending[8] = ch2
	c.handleLine([]byte(`{"event_type":"command_response","id":8,"ok":true,"error":"fallback","code":"interrupt_fallback","data":{"interrupted":1}}`))
	res := <-ch2
	if res.err != nil || res.code != "interrupt_fallback" {
		t.Fatalf("code response: err=%v code=%q", res.err, res.code)
	}

	// ok=false：真正的错误，携带 bridge code
	ch3 := make(chan bridgeCallResult, 1)
	c.pending[9] = ch3
	c.handleLine([]byte(`{"event_type":"command_response","id":9,"ok":false,"error":"session not found","code":"session_not_found"}`))
	res = <-ch3
	var be *BridgeError
	if !errors.As(res.err, &be) || be.Code != "session_not_found" || be.Message != "session not found" {
		t.Fatalf("error response: %v", res.err)
	}

	// 无 pending 的响应（如 id=0 的广播错误）只计数，不 panic
	c.handleLine([]byte(`{"event_type":"command_response","id":0,"ok":false,"error":"command line too long"}`))
	if c.unexpectedResponse.Load() != 1 {
		t.Fatalf("unexpectedResponse = %d, want 1", c.unexpectedResponse.Load())
	}
}

func TestBridgeClientHandleEventLinesAndNoise(t *testing.T) {
	c, received := newTestBridgeClientParser()

	c.handleLine([]byte("not json at all"))
	if c.badLines.Load() != 1 {
		t.Fatalf("badLines = %d, want 1", c.badLines.Load())
	}

	c.handleLine([]byte(`{"event_type":"content_chunk","session_id":"s1","content":"hi"}`))
	if len(*received) != 1 || (*received)[0] != "s1:content_chunk" {
		t.Fatalf("events received = %v", *received)
	}

	// 无 session_id 的 app 级事件：忽略并计数
	c.handleLine([]byte(`{"event_type":"bridge_ready"}`))
	if c.ignoredNoSession.Load() != 1 {
		t.Fatalf("ignoredNoSession = %d, want 1", c.ignoredNoSession.Load())
	}

	// 已知但 ACP 不翻译的事件：不记未知，但原样交给消费方（exec stream-json 用）
	c.handleLine([]byte(`{"event_type":"llm_start","session_id":"s1"}`))
	if c.unknownEventTypes.Load() != 0 {
		t.Fatalf("known ignored event counted as unknown: %d", c.unknownEventTypes.Load())
	}
	if len(*received) != 2 || (*received)[1] != "s1:llm_start" {
		t.Fatalf("raw known event not routed: %v", *received)
	}

	// 未知事件类型：容忍并计数，不 panic
	c.handleLine([]byte(`{"event_type":"mystery_event","session_id":"s1"}`))
	if c.unknownEventTypes.Load() != 1 {
		t.Fatalf("unknownEventTypes = %d, want 1", c.unknownEventTypes.Load())
	}

	// 缺 event_type 的行：坏行
	c.handleLine([]byte(`{"session_id":"s1"}`))
	if c.badLines.Load() != 2 {
		t.Fatalf("badLines = %d, want 2", c.badLines.Load())
	}
	if len(*received) != 2 {
		t.Fatalf("unexpected extra events: %v", *received)
	}
}

// TestBridgeClientHelperProcess 是假 bridge 进程（由 TestBridgeClientSpawn 拉起）。
func TestBridgeClientHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_FAKE_BRIDGE") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, "helper stderr line")
	fmt.Println("not-json-noise")
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	for sc.Scan() {
		var req struct {
			ID   int64  `json:"id"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		switch req.Type {
		case "fail":
			fmt.Printf(`{"event_type":"command_response","id":%d,"ok":false,"error":"boom","code":"denied"}`+"\n", req.ID)
		case "slow":
			time.Sleep(250 * time.Millisecond)
			fmt.Printf(`{"event_type":"command_response","id":%d,"ok":true,"error":"","data":{"slow":true}}`+"\n", req.ID)
		default:
			fmt.Printf(`{"event_type":"content_chunk","session_id":"s1","content":"yo"}` + "\n")
			fmt.Printf(`{"event_type":"mystery_event","session_id":"s1"}` + "\n")
			fmt.Printf(`{"event_type":"command_response","id":%d,"ok":true,"error":"","data":{"echo":%q}}`+"\n", req.ID, req.Type)
		}
	}
	os.Exit(0)
}

type safeBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *safeBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestBridgeClientSpawnCallAndClose(t *testing.T) {
	stderr := &safeBuffer{}
	cfg := BridgeConfig{
		Path:   os.Args[0],
		Args:   []string{"-test.run=TestBridgeClientHelperProcess$"},
		Env:    append(os.Environ(), "GO_WANT_FAKE_BRIDGE=1"),
		Stderr: stderr,
	}
	c, err := startBridgeClient(cfg)
	if err != nil {
		t.Fatalf("startBridgeClient: %v", err)
	}
	defer c.Close()

	eventsCh := make(chan string, 4)
	c.SetEventHandler(func(sessionID string, ev events.Event) {
		eventsCh <- sessionID + ":" + string(ev.Type())
	})

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	data, code, err := c.Call(ctx, "echo", map[string]any{"x": 1})
	if err != nil {
		t.Fatalf("Call(echo): %v", err)
	}
	if code != "" {
		t.Fatalf("code = %q, want empty", code)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil || parsed["echo"] != "echo" {
		t.Fatalf("echo data = %s (err %v)", data, err)
	}

	// 助手在响应之前写了一条 content_chunk（含 session_id）→ 必须已路由给 handler。
	select {
	case ev := <-eventsCh:
		if ev != "s1:content_chunk" {
			t.Fatalf("event = %q, want s1:content_chunk", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for routed event")
	}
	if c.unknownEventTypes.Load() < 1 {
		t.Fatalf("unknown event type line not counted: %d", c.unknownEventTypes.Load())
	}
	if c.badLines.Load() < 1 {
		t.Fatalf("non-JSON line not counted: %d", c.badLines.Load())
	}

	// ok=false 映射为 *BridgeError
	_, _, err = c.Call(ctx, "fail", nil)
	var be *BridgeError
	if !errors.As(err, &be) || be.Code != "denied" || be.Message != "boom" {
		t.Fatalf("fail Call err = %v", err)
	}

	// 超时：ctx deadline → bridge_timeout
	slowCtx, slowCancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer slowCancel()
	_, _, err = c.Call(slowCtx, "slow", nil)
	if !errors.As(err, &be) || be.Code != codeBridgeTimeout {
		t.Fatalf("slow Call err = %v, want bridge_timeout", err)
	}

	// stderr 按行带前缀转发（绝不出现在 stdout 协议流里）。
	deadline := time.Now().Add(2 * time.Second)
	for {
		if strings.Contains(stderr.String(), "[hai-bridge] helper stderr line") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("bridge stderr not forwarded with prefix: %q", stderr.String())
		}
		time.Sleep(10 * time.Millisecond)
	}

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// 关闭后新的调用必须立即失败（bridge_unavailable）。
	_, _, err = c.Call(context.Background(), "echo", nil)
	if !errors.As(err, &be) || be.Code != codeBridgeUnavailable {
		t.Fatalf("Call after Close err = %v, want bridge_unavailable", err)
	}
}
