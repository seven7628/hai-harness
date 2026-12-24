package main

import (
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

// text_speech 的音频 store 是每会话内存 store：speech_audio_get / speech_speak
// 只带 session_id（渲染层真实 payload）也必须命中该会话，而不是落到 host.store 猜。
func TestSpeechAudioGetAndSpeakResolveBySessionIDOnly(t *testing.T) {
	m, buf := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"text_speech","speech":{"provider":"fake","model":"fake-tts","voice_id":"Cherry","storage_format":"wav","storage_sample_rate":24000,"storage_channels":1,"policy":{"first_segment_length":8,"max_segment_length":30,"min_segment_length":2,"max_wait_ms":50,"retry_count":0}}}}`)
	ws := t.TempDir()
	bs, err := m.create(ws, "s-nows", "")
	if err != nil {
		t.Fatal(err)
	}
	if bs.speech == nil {
		t.Fatal("text_speech 应装配 speech runtime")
	}
	now := time.Now()
	bs.emit(&events.AgentStart{RunId: "r-nows", Timestamp: now, EventType: events.AgentStartType})
	bs.emit(&events.LLMStart{RunId: "r-nows", RequestId: "q-nows", ResponseId: "resp_nows", Model: "m", Timestamp: now, EventType: events.LLMStartType})
	bs.emit(&events.ContentChunk{RunId: "r-nows", RequestId: "q-nows", ResponseId: "resp_nows", Sequence: 1, Index: 0, Content: "你好。", Timestamp: now, EventType: events.ContentChunkType})
	bs.emit(&events.LLMEnd{RunId: "r-nows", RequestId: "q-nows", ResponseId: "resp_nows", Model: "m", Content: "你好。", FinishReason: core.FinishReasonStop, Timestamp: now, EventType: events.LLMEndType})
	bs.emit(&events.AgentEnd{RunId: "r-nows", FinishReason: core.FinishReasonStop, Timestamp: now, EventType: events.AgentEndType})
	ready := waitVoiceEvent(t, buf, func(line map[string]any) bool {
		p := voicePayload(t, line)
		return p["type"] == "speech.segment.ready"
	})
	pl, _ := voicePayload(t, ready)["payload"].(map[string]any)
	ref, _ := pl["audio_ref"].(map[string]any)
	if ref == nil || ref["sha256"] == "" {
		t.Fatalf("missing audio_ref: %v", pl)
	}

	// No workspace field (exactly what SpeechPlayer sends).
	m.dispatch(command{Id: 8801, Type: CmdSpeechAudioGet, Payload: map[string]any{
		"session_id": "s-nows", "sha256": ref["sha256"], "mime": ref["mime"],
		"bytes": ref["bytes"], "duration_ms": ref["duration_ms"],
	}})
	resp := waitCommandResponse(t, buf, 8801)
	if resp["ok"] != true {
		t.Fatalf("speech_audio_get without workspace failed: %v", resp)
	}
	data, _ := resp["data"].(map[string]any)
	url, _ := data["url"].(string)
	if url == "" {
		t.Fatalf("missing audio url: %v", data)
	}
	httpResp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET audio: %v", err)
	}
	body, _ := io.ReadAll(httpResp.Body)
	_ = httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK || len(body) == 0 {
		t.Fatalf("audio response status=%d bytes=%d", httpResp.StatusCode, len(body))
	}

	// speech_speak with session_id only must not materialize a cwd workspace.
	m.dispatch(command{Id: 8802, Type: CmdSpeechSpeak, Payload: map[string]any{
		"session_id": "s-nows", "text": "手动朗读。",
	}})
	resp2 := waitCommandResponse(t, buf, 8802)
	if resp2["ok"] != true {
		t.Fatalf("speech_speak without workspace failed: %v", resp2)
	}
	if len(m.workspaces) != 1 {
		t.Fatalf("speech_speak must not create phantom workspaces: %d", len(m.workspaces))
	}
}

func TestSpeechAudioGetRejectsTraversalSessionID(t *testing.T) {
	m, buf := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"text_speech","speech":{"provider":"fake","model":"fake-tts","voice_id":"Cherry","storage_format":"wav"}}}`)
	ws := t.TempDir()
	sha := strings.Repeat("a", 64)
	m.dispatch(command{Id: 8811, Type: CmdSpeechAudioGet, Payload: map[string]any{
		"workspace": ws, "session_id": "../../../../tmp/evil-bargein-probe",
		"sha256": sha, "mime": "audio/wav", "bytes": 4, "duration_ms": 1,
	}})
	resp := waitCommandResponse(t, buf, 8811)
	if resp["ok"] == true {
		t.Fatalf("traversal session_id must be rejected: %v", resp)
	}
	if _, err := os.Stat(filepath.Join(os.TempDir(), "evil-bargein-probe")); err == nil {
		t.Fatal("traversal session_id created a directory outside speechAudioRoot")
	}
}

func TestEmptyWorkspaceAddressingDoesNotCreateProjectRuntime(t *testing.T) {
	m, _ := testManager(t)
	if got := m.get("", "s1"); got != nil {
		t.Fatalf("m.get(\"\", sid) = %p, want nil", got)
	}
	if got := m.runtime(""); got != nil {
		t.Fatalf("m.runtime(\"\") = %p, want nil", got)
	}
	if len(m.workspaces) != 0 {
		t.Fatalf("empty path created project runtimes: %d", len(m.workspaces))
	}
}

func TestRealtimeVoicePolicyFastFirstSegment(t *testing.T) {
	m, _ := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","speech":{"provider":"fake","model":"fake-tts"}}}`)
	settings, err := loadSpeechSettings()
	if err != nil {
		t.Fatal(err)
	}
	p := settings.toSpeechPolicy()
	if p.FirstSegmentLength != 8 || p.MinSegmentLength != 4 || p.MaxWaitDuration != 150*time.Millisecond {
		t.Fatalf("realtime policy defaults = first=%d min=%d wait=%v", p.FirstSegmentLength, p.MinSegmentLength, p.MaxWaitDuration)
	}
	// Explicit user policy wins.
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","speech":{"provider":"fake","model":"fake-tts","policy":{"first_segment_length":20,"min_segment_length":6,"max_wait_ms":400}}}}`)
	settings, err = loadSpeechSettings()
	if err != nil {
		t.Fatal(err)
	}
	p = settings.toSpeechPolicy()
	if p.FirstSegmentLength != 20 || p.MinSegmentLength != 6 || p.MaxWaitDuration != 400*time.Millisecond {
		t.Fatalf("explicit policy not preserved: first=%d min=%d wait=%v", p.FirstSegmentLength, p.MinSegmentLength, p.MaxWaitDuration)
	}
	_ = m
}

// 段内流式：本机 mlx_audio 默认开（provider 现在能按片交付），显式 streaming=false 仍然优先。
func TestMLXAudioDefaultsToStreamingPolicy(t *testing.T) {
	m, _ := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","speech":{"provider":"mlx_audio","model":"/opt/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit"}}}`)
	settings, err := loadSpeechSettings()
	if err != nil {
		t.Fatal(err)
	}
	if p := settings.toSpeechPolicy(); !p.Streaming {
		t.Fatalf("mlx_audio default policy must stream (segment-internal streaming)")
	}
	// fake provider 不支持流式；不要凭空打开。
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","speech":{"provider":"fake","model":"fake-tts"}}}`)
	settings, err = loadSpeechSettings()
	if err != nil {
		t.Fatal(err)
	}
	if p := settings.toSpeechPolicy(); p.Streaming {
		t.Fatalf("fake provider must not default to streaming")
	}
	// 显式关：用户写 streaming=false 时不得被默认值覆盖。
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","speech":{"provider":"mlx_audio","model":"/opt/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit","policy":{"streaming":false}}}}`)
	settings, err = loadSpeechSettings()
	if err != nil {
		t.Fatal(err)
	}
	if p := settings.toSpeechPolicy(); p.Streaming {
		t.Fatalf("explicit policy.streaming=false must win over mlx_audio default")
	}
	_ = m
}
