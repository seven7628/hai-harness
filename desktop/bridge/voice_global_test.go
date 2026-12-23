package main

import (
	"testing"
)

// 全局实时语音智能体：voice_session_create 发 {global:true} 时不依赖任何 workspace/项目会话，
// 使用固定的全局会话（voice.global）与 runtimeGlobal 运行时；重复 create 复用同一会话。
func TestGlobalVoiceSessionCreateWithoutWorkspace(t *testing.T) {
	m, buf := testManager(t)
	writeVoiceSettings(t, `{"voice":{"mode":"realtime_voice","barge_in":false,"endpointing":{"silence_ms":500,"min_speech_ms":180},"asr":{"provider":"fake","model":"fake-asr"},"speech":{"provider":"fake","model":"fake-tts","voice_id":"Cherry","storage_format":"wav"}}}`)

	m.dispatch(command{Id: 101, Type: CmdVoiceSessionCreate, Payload: map[string]any{"global": true}})
	resp := waitCommandResponse(t, buf, 101)
	if resp["ok"] != true {
		t.Fatalf("global voice_session_create failed: %+v; lines=%v", resp, readAllLines(buf))
	}
	data, _ := resp["data"].(map[string]any)
	if data == nil {
		t.Fatalf("global create response missing data: %+v", resp)
	}
	if data["agent_session_id"] != voiceGlobalSessionID {
		t.Fatalf("agent_session_id = %v, want %s", data["agent_session_id"], voiceGlobalSessionID)
	}
	vsID1, _ := data["voice_session_id"].(string)
	if vsID1 == "" || data["ws_url"] == "" || data["ticket"] == "" {
		t.Fatalf("global create response missing fields: %+v", data)
	}
	bs := m.globalVoiceSessionIfExists()
	if bs == nil || bs.id != voiceGlobalSessionID {
		t.Fatalf("global voice session not created: %+v", bs)
	}
	if bs.runtime == nil || bs.runtime.kind != runtimeGlobal {
		t.Fatalf("global voice runtime kind = %+v, want runtimeGlobal", bs.runtime)
	}
	if bs.currentVoice() == nil {
		t.Fatal("global voice session has no voice runtime")
	}
	if len(m.workspaces) != 0 {
		t.Fatalf("global voice must not create project workspaces: %d", len(m.workspaces))
	}
	// 固定 home 可被 m.get 按全局地址命中（不创建项目 runtime）。
	if got := m.get(voiceAgentHome(), voiceGlobalSessionID); got != bs {
		t.Fatalf("m.get(global home, global sid) = %p, want %p", got, bs)
	}

	// 再次 create 复用同一个 voice session。
	m.dispatch(command{Id: 102, Type: CmdVoiceSessionCreate, Payload: map[string]any{"global": true}})
	resp2 := waitCommandResponse(t, buf, 102)
	if resp2["ok"] != true {
		t.Fatalf("second global create failed: %+v", resp2)
	}
	if got := resp2["data"].(map[string]any)["voice_session_id"]; got != vsID1 {
		t.Fatalf("second create voice_session_id = %v, want %s", got, vsID1)
	}

	// status / close 同样只发 global 即可寻址。
	m.dispatch(command{Id: 103, Type: CmdVoiceSessionStatus, Payload: map[string]any{"global": true}})
	st := waitCommandResponse(t, buf, 103)
	if st["ok"] != true || st["data"].(map[string]any)["active"] != true {
		t.Fatalf("global status = %+v", st)
	}
	m.dispatch(command{Id: 104, Type: CmdVoiceSessionClose, Payload: map[string]any{"global": true}})
	closed := waitCommandResponse(t, buf, 104)
	if closed["ok"] != true || closed["data"].(map[string]any)["closed"] != true {
		t.Fatalf("global close = %+v", closed)
	}
}
