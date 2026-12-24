package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func writeVoiceSettings(t *testing.T, body string) {
	t.Helper()
	dir := filepath.Dir(homeCfgPath("settings.json"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeCfgPath("settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func waitVoiceEvent(t *testing.T, buf *syncBuf, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range readAllLines(buf) {
			if line["event_type"] == string(events.VoiceEventType) && pred(line) {
				return line
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for voice_event; lines=%v", eventTypesOf(readAllLines(buf)))
	return nil
}

func eventTypesOf(lines []map[string]any) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		if et, ok := l["event_type"].(string); ok {
			out = append(out, et)
		}
	}
	return out
}

func voicePayload(t *testing.T, line map[string]any) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(line["payload"])
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("voice_event payload 解码失败: %v (%v)", err, line["payload"])
	}
	return payload
}

func TestP1TextOnlyZeroSpeechPath(t *testing.T) {
	m, buf := testManager(t)
	ws := t.TempDir()
	bs, err := m.create(ws, "s-textonly", "")
	if err != nil {
		t.Fatal(err)
	}
	if bs.speech != nil {
		t.Fatal("text_only 不应装配 speech runtime")
	}
	if _, err := os.Stat(speechAudioRoot()); err == nil {
		t.Fatalf("text_only 不应创建音频目录 %s", speechAudioRoot())
	}
	now := time.Now()
	bs.emit(&events.AgentStart{RunId: "r1", Timestamp: now, EventType: events.AgentStartType})
	bs.emit(&events.LLMStart{RunId: "r1", RequestId: "q1", ResponseId: "resp1", Model: "m", Timestamp: now, EventType: events.LLMStartType})
	bs.emit(&events.ContentChunk{RunId: "r1", RequestId: "q1", ResponseId: "resp1", Sequence: 1, Content: "你好。", Timestamp: now, EventType: events.ContentChunkType})
	bs.emit(&events.LLMEnd{RunId: "r1", RequestId: "q1", ResponseId: "resp1", Model: "m", Content: "你好。", FinishReason: core.FinishReasonStop, Timestamp: now, EventType: events.LLMEndType})
	bs.emit(&events.AgentEnd{RunId: "r1", FinishReason: core.FinishReasonStop, Timestamp: now, EventType: events.AgentEndType})
	for _, line := range readAllLines(buf) {
		if line["event_type"] == string(events.VoiceEventType) {
			t.Fatalf("text_only 不应产生 voice_event: %v", line)
		}
	}
}

func TestP1TextSpeechFakeFlowAndVoiceEvent(t *testing.T) {
	m, buf := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"text_speech","speech":{"provider":"fake","model":"fake-tts","voice_id":"Cherry","storage_format":"wav","storage_sample_rate":24000,"storage_channels":1,"policy":{"first_segment_length":8,"max_segment_length":30,"min_segment_length":2,"max_wait_ms":50,"retry_count":0}}}}`)
	ws := t.TempDir()
	bs, err := m.create(ws, "s-speech", "")
	if err != nil {
		t.Fatal(err)
	}
	if bs.speech == nil {
		t.Fatal("text_speech 应装配 speech runtime")
	}
	now := time.Now()
	bs.emit(&events.AgentStart{RunId: "r-p1", Timestamp: now, EventType: events.AgentStartType})
	bs.emit(&events.LLMStart{RunId: "r-p1", RequestId: "q-p1", ResponseId: "resp_p1", Model: "m1", Timestamp: now, EventType: events.LLMStartType})
	bs.emit(&events.ContentChunk{RunId: "r-p1", RequestId: "q-p1", ResponseId: "resp_p1", Sequence: 1, Index: 0, Content: "第一句话。", Timestamp: now, EventType: events.ContentChunkType})
	bs.emit(&events.LLMEnd{RunId: "r-p1", RequestId: "q-p1", ResponseId: "resp_p1", Model: "m1", Content: "第一句话。", FinishReason: core.FinishReasonStop, Timestamp: now, EventType: events.LLMEndType})
	bs.emit(&events.AgentEnd{RunId: "r-p1", FinishReason: core.FinishReasonStop, Timestamp: now, EventType: events.AgentEndType})

	completed := waitVoiceEvent(t, buf, func(line map[string]any) bool {
		p := voicePayload(t, line)
		return p["type"] == "speech.task.completed"
	})
	if completed["response_id"] != "resp_p1" || completed["generation"].(float64) <= 0 {
		t.Fatalf("voice_event 关联字段缺失: %v", completed)
	}
	ready := waitVoiceEvent(t, buf, func(line map[string]any) bool {
		p := voicePayload(t, line)
		return p["type"] == "speech.segment.ready"
	})
	p := voicePayload(t, ready)
	pl, _ := p["payload"].(map[string]any)
	if pl == nil {
		t.Fatalf("segment.ready 缺 payload: %v", p)
	}
	audioRef, _ := pl["audio_ref"].(map[string]any)
	if audioRef == nil || audioRef["sha256"] == "" || audioRef["mime"] != "audio/wav" {
		t.Fatalf("audio_ref 缺失/错误: %v", pl)
	}

	// voice_event 不落盘（events.jsonl）
	evPath := filepath.Join(wsEventsDir(ws), "s-speech.jsonl")
	raw, err := os.ReadFile(evPath)
	if err == nil && strings.Contains(string(raw), `"voice_event"`) {
		t.Fatalf("voice_event 不应写入 events.jsonl: %s", string(raw))
	}

	// speech_audio_get 返回一次性回环 URL；音频字节不再进 stdout NDJSON（03 §7.4）
	m.dispatch(command{Id: 9001, Type: CmdSpeechAudioGet, Payload: map[string]any{
		"workspace": ws, "session_id": "s-speech",
		"sha256": audioRef["sha256"], "mime": audioRef["mime"],
		"bytes": audioRef["bytes"], "duration_ms": audioRef["duration_ms"],
	}})
	var resp map[string]any
	for _, line := range readAllLines(buf) {
		if line["event_type"] == "command_response" && line["id"] == float64(9001) {
			resp = line
		}
	}
	if resp == nil || resp["ok"] != true {
		t.Fatalf("speech_audio_get 响应缺失/失败: %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	audioURL, _ := data["url"].(string)
	if audioURL == "" {
		t.Fatalf("speech_audio_get 缺音频 URL: %v", data)
	}
	if _, hasB64 := data["data_base64"]; hasB64 {
		t.Fatalf("speech_audio_get 不应把 base64 音频放进 stdout: %v", data)
	}
	httpResp, err := http.Get(audioURL)
	if err != nil {
		t.Fatalf("音频 URL 请求失败: %v", err)
	}
	decoded, err := io.ReadAll(httpResp.Body)
	_ = httpResp.Body.Close()
	if err != nil || len(decoded) == 0 {
		t.Fatalf("音频 URL 读取失败: %v", err)
	}
	// 一次性票据：第二次请求必须被拒绝
	again, err := http.Get(audioURL)
	if err == nil {
		_ = again.Body.Close()
		if again.StatusCode == http.StatusOK {
			t.Fatalf("speech audio ticket 应为一次性")
		}
	}

	// speech_speak 手动朗读走同一流水线
	m.dispatch(command{Id: 9002, Type: CmdSpeechSpeak, Payload: map[string]any{
		"workspace": ws, "session_id": "s-speech", "text": "手动朗读。",
	}})
	manual := waitVoiceEvent(t, buf, func(line map[string]any) bool {
		p := voicePayload(t, line)
		return p["type"] == "speech.task.completed" && strings.HasPrefix(StringOrEmpty(line["response_id"]), "manual_")
	})
	if manual["response_id"] == "" {
		t.Fatalf("manual speak 未产生 response_id: %v", manual)
	}
}

func StringOrEmpty(v any) string {
	s, _ := v.(string)
	return s
}

// barge_in 现在接受（关键字打断，见 voice/actor_bargein.go），默认仍为 false。
func TestP1SpeechConfigAcceptsBargeInKeywordOnly(t *testing.T) {
	m, buf := testManager(t)
	m.dispatch(command{Id: 9201, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"mode": "realtime_voice", "barge_in": true,
	}})
	var resp map[string]any
	for _, line := range readAllLines(buf) {
		if line["event_type"] == "command_response" && line["id"] == float64(9201) {
			resp = line
		}
	}
	if resp == nil || resp["ok"] != true {
		t.Fatalf("barge_in=true must be accepted: %v", resp)
	}
	m.dispatch(command{Id: 9202, Type: CmdSpeechConfigSet, Payload: map[string]any{"barge_in": false}})
	for _, line := range readAllLines(buf) {
		if line["event_type"] == "command_response" && line["id"] == float64(9202) {
			resp = line
		}
	}
	if resp["ok"] != true {
		t.Fatalf("barge_in=false must be accepted: %v", resp)
	}
}

// barge_in 缺省跟模式走：realtime_voice（settings.json 里没有 barge_in 键）默认开
// —— 全双工，播报期可以直接说话打断；显式 false 仍然是半双工（播报期丢麦）。
func TestSpeechSettingsBargeInDefaultsOnForRealtimeVoice(t *testing.T) {
	_, _ = testManager(t) // 隔离 HOME
	cases := []struct {
		name string
		body string
		want bool
	}{
		{"realtime_voice 缺省", `{"voice":{"mode":"realtime_voice"}}`, true},
		{"realtime_voice 显式 false", `{"voice":{"mode":"realtime_voice","barge_in":false}}`, false},
		{"realtime_voice 显式 true", `{"voice":{"mode":"realtime_voice","barge_in":true}}`, true},
		{"text_speech 缺省", `{"voice":{"mode":"text_speech"}}`, false},
		{"text_only 缺省", `{"voice":{"mode":"text_only"}}`, false},
	}
	for _, tc := range cases {
		writeVoiceSettings(t, tc.body)
		got, err := loadSpeechSettings()
		if err != nil {
			t.Fatalf("%s: loadSpeechSettings: %v", tc.name, err)
		}
		if got.BargeIn != tc.want {
			t.Fatalf("%s: barge_in = %v, want %v", tc.name, got.BargeIn, tc.want)
		}
		if got.BargeInVAD {
			t.Fatalf("%s: barge_in_vad 缺省必须是 false（外放/开放空间会自打断）", tc.name)
		}
	}
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","barge_in":true,"barge_in_vad":true}}`)
	got, err := loadSpeechSettings()
	if err != nil || !got.BargeInVAD {
		t.Fatalf("barge_in_vad=true 读盘失败: %v %+v", err, got)
	}
}

// speech_config_set 切到 realtime_voice 而 payload 没带 barge_in 时同样默认开；
// 显式 false 仍然以 payload 为准。
func TestApplySpeechSettingsPayloadBargeInFollowsMode(t *testing.T) {
	cur := speechSettings{Mode: SpeechModeTextOnly}
	next, err := applySpeechSettingsPayload(cur, map[string]any{"mode": "realtime_voice"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !next.BargeIn {
		t.Fatalf("switch to realtime_voice without barge_in must default true")
	}
	off, err := applySpeechSettingsPayload(cur, map[string]any{"mode": "realtime_voice", "barge_in": false})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if off.BargeIn {
		t.Fatalf("explicit barge_in=false must stay false")
	}
	// 已经在 realtime_voice 时改别的字段（没带 mode/barge_in）保持原值。
	keep, err := applySpeechSettingsPayload(speechSettings{Mode: SpeechModeRealtimeVoice, BargeIn: false}, map[string]any{"language": "zh"})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if keep.BargeIn {
		t.Fatalf("unrelated update must not flip barge_in")
	}
	// barge_in_vad 只能显式打开，且不随其他字段更新被翻动。
	if keep.BargeInVAD {
		t.Fatalf("barge_in_vad 缺省必须是 false")
	}
	vadOn, err := applySpeechSettingsPayload(keep, map[string]any{"barge_in_vad": true})
	if err != nil || !vadOn.BargeInVAD {
		t.Fatalf("barge_in_vad=true 必须被接受: %v %+v", err, vadOn)
	}
	vadOff, err := applySpeechSettingsPayload(vadOn, map[string]any{"barge_in_vad": false})
	if err != nil || vadOff.BargeInVAD {
		t.Fatalf("barge_in_vad=false 必须被接受: %v %+v", err, vadOff)
	}
	again, err := applySpeechSettingsPayload(vadOn, map[string]any{"language": "zh"})
	if err != nil || !again.BargeInVAD {
		t.Fatalf("unrelated update must not flip barge_in_vad: %v %+v", err, again)
	}
}

func TestP1SpeechConfigCommandKeyNotEchoed(t *testing.T) {
	m, buf := testManager(t)
	m.dispatch(command{Id: 9101, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"mode": "text_speech", "provider": "fake", "model": "fake-tts",
		"api_key": "sk-speech-secret-xyz", "policy": map[string]any{"max_segment_length": 40},
	}})
	var setResp map[string]any
	for _, line := range readAllLines(buf) {
		if line["event_type"] == "command_response" && line["id"] == float64(9101) {
			setResp = line
		}
	}
	if setResp == nil || setResp["ok"] != true {
		t.Fatalf("speech_config_set 失败: %v", setResp)
	}
	if strings.Contains(buf.String(), "sk-speech-secret-xyz") {
		t.Fatal("api_key 不得出现在任何输出/事件里")
	}
	data := setResp["data"].(map[string]any)
	if data["has_key"] != true || data["mode"] != "text_speech" {
		t.Fatalf("speech_config_set 回执 = %v", data)
	}
	if _, has := data["api_key"]; has {
		t.Fatalf("speech_config_set 回执不得回显 api_key: %v", data)
	}
	// 下一次会话创建生效（无需重建进程）
	ws := t.TempDir()
	bs, err := m.create(ws, "s-after-set", "")
	if err != nil {
		t.Fatal(err)
	}
	if bs.speech == nil {
		t.Fatal("speech_config_set 后新会话应装配 speech runtime")
	}
}
