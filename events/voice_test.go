package events

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestVoiceEventJSONAndStamp(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()
	ev := &VoiceEvent{
		Kind: VoiceEventKindSpeech, RunId: "r1", ResponseID: "resp1", Generation: 2,
		ServerSequence: 3, Payload: json.RawMessage(`{"type":"speech.segment.ready"}`),
		Timestamp: ts, EventType: VoiceEventType,
	}
	if ev.Type() != VoiceEventType {
		t.Fatalf("Type = %q", ev.Type())
	}
	StampAgentTaskID(ev, "task-1")
	if ev.AgentTaskId != "task-1" {
		t.Fatalf("VoiceEvent 未盖章: %+v", ev)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"event_type":"voice_event"`, `"kind":"speech"`, `"response_id":"resp1"`,
		`"generation":2`, `"server_sequence":3`, `"payload":{"type":"speech.segment.ready"}`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("VoiceEvent JSON 缺 %s: %s", want, raw)
		}
	}
	// 空可选字段 omitempty（未关联的 error 事件不膨胀）
	raw, _ = json.Marshal(&VoiceEvent{Kind: VoiceEventKindError, EventType: VoiceEventType, Timestamp: ts})
	for _, key := range []string{"run_id", "response_id", "generation", "server_sequence", "payload"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatalf("空字段 %s 被序列化: %s", key, raw)
		}
	}
}
