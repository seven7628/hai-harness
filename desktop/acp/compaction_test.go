package acp

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func TestParseClientCapabilitiesCompaction(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"advertised", `{"session":{"compaction":{}}}`, true},
		{"absent session", `{}`, false},
		{"null session", `{"session":null}`, false},
		{"null compaction", `{"session":{"compaction":null}}`, false},
		{"garbage compaction", `{"session":{"compaction":true}}`, false},
		{"with elicitation", `{"elicitation":{"form":{}},"session":{"compaction":{}}}`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caps := parseClientCapabilities(json.RawMessage(tc.raw))
			if caps.compaction != tc.want {
				t.Fatalf("compaction = %v, want %v", caps.compaction, tc.want)
			}
		})
	}
}

func TestCompactionUpdateGoldenJSON(t *testing.T) {
	cases := []struct {
		name string
		upd  compactionUpdate
		want string
	}{
		{
			name: "in_progress",
			upd:  compactionUpdate{SessionUpdate: "compaction_update", CompactionID: "compaction-1", Status: "in_progress"},
			want: `{"sessionUpdate":"compaction_update","compactionId":"compaction-1","status":"in_progress"}`,
		},
		{
			name: "completed_summary",
			upd: compactionUpdate{
				SessionUpdate: "compaction_update",
				CompactionID:  "compaction-1",
				Status:        "completed",
				Summary:       []textContentBlock{{Type: "text", Text: "summary text"}},
			},
			want: `{"sessionUpdate":"compaction_update","compactionId":"compaction-1","status":"completed","summary":[{"type":"text","text":"summary text"}]}`,
		},
		{
			name: "failed",
			upd: compactionUpdate{
				SessionUpdate: "compaction_update",
				CompactionID:  "compaction-2",
				Status:        "failed",
				Error:         "boom",
			},
			want: `{"sessionUpdate":"compaction_update","compactionId":"compaction-2","status":"failed","error":"boom"}`,
		},
		{
			name: "cancelled",
			upd:  compactionUpdate{SessionUpdate: "compaction_update", CompactionID: "compaction-3", Status: "cancelled"},
			want: `{"sessionUpdate":"compaction_update","compactionId":"compaction-3","status":"cancelled"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, err := json.Marshal(tc.upd)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(b) != tc.want {
				t.Fatalf("golden mismatch:\n got: %s\nwant: %s", b, tc.want)
			}
		})
	}
}

func startCompactionSession(t *testing.T, advertise bool) (*testClient, *fakeBridge, string) {
	t.Helper()
	fb := newFakeBridge()
	fb.setHandler(defaultNewSessionHandler)
	c := startTestServer(t, fb)
	var caps map[string]any
	if advertise {
		caps = map[string]any{"session": map[string]any{"compaction": map[string]any{}}}
	}
	c.initialize(caps)
	sid := c.newSession(t.TempDir())
	return c, fb, sid
}

func TestCompactionUpdatesRequireClientCapability(t *testing.T) {
	c, fb, sid := startCompactionSession(t, false)
	_, respCh := c.callAsync("session/prompt", promptParams(sid, "compact me"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	fb.emit(sid, &events.CompressStart{Before: 10, Reason: "manual", RunId: "r1", EventType: events.CompressStartType})
	fb.emit(sid, &events.CompressEnd{Before: 10, After: 2, Summary: "s", RunId: "r1", EventType: events.CompressEndType})
	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))
	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}
	time.Sleep(40 * time.Millisecond)
	if c.notifs.has(func(m map[string]any) bool {
		params, _ := m["params"].(map[string]any)
		upd, _ := params["update"].(map[string]any)
		return upd != nil && upd["sessionUpdate"] == "compaction_update"
	}) {
		t.Fatal("must not send compaction_update when client did not advertise session.compaction")
	}
}

func TestCompactionUpdatesLifecycleAndIDs(t *testing.T) {
	c, fb, sid := startCompactionSession(t, true)
	_, respCh := c.callAsync("session/prompt", promptParams(sid, "compact me"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	// 子智能体的压缩事件不翻译
	fb.emit(sid, &events.CompressStart{Before: 5, RunId: "r1", AgentTaskId: "task-1", EventType: events.CompressStartType})
	fb.emit(sid, &events.CompressEnd{Before: 5, After: 1, RunId: "r1", AgentTaskId: "task-1", EventType: events.CompressEndType})

	fb.emit(sid, &events.CompressStart{Before: 10, Reason: "manual", RunId: "r1", EventType: events.CompressStartType})
	fb.emit(sid, &events.CompressEnd{Before: 10, After: 2, Summary: "short summary", RunId: "r1", EventType: events.CompressEndType})
	// 第二次压缩失败
	fb.emit(sid, &events.CompressStart{Before: 20, Reason: "automatic", RunId: "r1", EventType: events.CompressStartType})
	fb.emit(sid, &events.CompressEnd{Before: 20, After: 20, Error: "upstream exploded", RunId: "r1", EventType: events.CompressEndType})
	// 第三次被上下文取消失败
	fb.emit(sid, &events.CompressStart{Before: 30, Reason: "automatic", RunId: "r1", EventType: events.CompressStartType})
	fb.emit(sid, &events.CompressEnd{Before: 30, After: 30, Error: "context canceled", RunId: "r1", EventType: events.CompressEndType})
	fb.emit(sid, emitAgentEnd("r1", "stop", "", ""))

	if got := awaitResultField(t, awaitResponse(t, respCh, "prompt", 2*time.Second), "stopReason"); got != "end_turn" {
		t.Fatalf("stopReason = %q", got)
	}
	next := func() map[string]any {
		return updateOf(t, c.nextUpdate(sid, 2*time.Second))
	}
	u := next()
	if u["sessionUpdate"] != "compaction_update" || u["compactionId"] != "compaction-1" || u["status"] != "in_progress" {
		t.Fatalf("update 1 = %v", u)
	}
	u = next()
	if u["sessionUpdate"] != "compaction_update" || u["compactionId"] != "compaction-1" || u["status"] != "completed" {
		t.Fatalf("update 2 = %v", u)
	}
	sum := mustSlice(t, u["summary"], "summary")
	if len(sum) != 1 || mustMap(t, sum[0], "summary[0]")["type"] != "text" ||
		mustMap(t, sum[0], "summary[0]")["text"] != "short summary" {
		t.Fatalf("summary = %v", u["summary"])
	}
	if _, hasErr := u["error"]; hasErr {
		t.Fatalf("completed update must not carry error: %v", u)
	}
	u = next()
	if u["status"] != "in_progress" || u["compactionId"] != "compaction-2" {
		t.Fatalf("update 3 = %v", u)
	}
	u = next()
	if u["status"] != "failed" || u["compactionId"] != "compaction-2" || u["error"] != "upstream exploded" {
		t.Fatalf("update 4 = %v", u)
	}
	u = next()
	if u["status"] != "in_progress" || u["compactionId"] != "compaction-3" {
		t.Fatalf("update 5 = %v", u)
	}
	u = next()
	if u["status"] != "cancelled" || u["compactionId"] != "compaction-3" || u["error"] != "context canceled" {
		t.Fatalf("update 6 = %v", u)
	}
}

func TestCompactionDanglingClosedOnTurnEnd(t *testing.T) {
	c, fb, sid := startCompactionSession(t, true)
	_, respCh := c.callAsync("session/prompt", promptParams(sid, "compact me"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	fb.emit(sid, &events.CompressStart{Before: 10, RunId: "r1", EventType: events.CompressStartType})
	// 没等到 compress_end：turn 以运行错误结束，压缩实体必须收到终态（不能停在 in_progress）
	fb.emit(sid, emitAgentEnd("r1", "error", "provider down", "permanent"))

	resp := awaitResponse(t, respCh, "prompt error", 2*time.Second)
	if code, _, _ := awaitError(t, resp); code != rpcRunError {
		t.Fatalf("prompt error code = %d, want %d", code, rpcRunError)
	}
	u1 := updateOf(t, c.nextUpdate(sid, 2*time.Second))
	if u1["sessionUpdate"] != "compaction_update" || u1["status"] != "in_progress" {
		t.Fatalf("update 1 = %v", u1)
	}
	u2 := updateOf(t, c.nextUpdate(sid, 2*time.Second))
	if u2["sessionUpdate"] != "compaction_update" || u2["status"] != "failed" || u2["error"] != "provider down" {
		t.Fatalf("dangling compaction terminal update = %v", u2)
	}
	if u2["compactionId"] != u1["compactionId"] {
		t.Fatalf("compactionId changed: %v → %v", u1["compactionId"], u2["compactionId"])
	}
}

func TestCompactionUsageUpdateStillAfterCompaction(t *testing.T) {
	// 现有 usage_update 行为不受压缩通知影响（依赖 agent_end usage + context window）
	c, fb, sid := startCompactionSession(t, true)
	_, respCh := c.callAsync("session/prompt", promptParams(sid, "hi"))
	fb.waitCall(t, "ask_batch", 2*time.Second)
	fb.emit(sid, emitAgentStart(sid, "r1", 1000))
	end := emitAgentEnd("r1", "stop", "", "")
	end.Usage = &core.Usage{Input: 10, Output: 5}
	fb.emit(sid, end)
	awaitResponse(t, respCh, "prompt", 2*time.Second)
	u := updateOf(t, c.nextUpdate(sid, 2*time.Second))
	if u["sessionUpdate"] != "usage_update" {
		t.Fatalf("expected usage_update, got %v", u)
	}
}
