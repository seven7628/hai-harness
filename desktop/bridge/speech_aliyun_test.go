package main

import (
	"strings"
	"testing"

	speechtts "github.com/seven7628/hai-harness/speech/tts"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

func TestSpeechConfigAliyunDashScopeWiring(t *testing.T) {
	m, buf := testManager(t)
	m.dispatch(command{Id: 9301, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"mode": "realtime_voice", "barge_in": false,
		"provider": "aliyun_dashscope", "model": "qwen3-tts-flash", "voice_id": "Cherry",
		"base_url": "https://dashscope-intl.aliyuncs.com", "workspace_id": "ws_tts",
		"api_key": "sk-aliyun-secret-xyz",
		"asr": map[string]any{
			"provider": "aliyun_dashscope", "model": "qwen3-asr-flash",
			"base_url": "https://dashscope.aliyuncs.com", "workspace_id": "ws_asr",
		},
	}})
	resp := waitCommandResponse(t, buf, 9301)
	if resp["ok"] != true {
		t.Fatalf("speech_config_set failed: %v", resp)
	}
	data := resp["data"].(map[string]any)
	if data["base_url"] != "https://dashscope-intl.aliyuncs.com" || data["workspace_id"] != "ws_tts" {
		t.Fatalf("payload missing tts endpoint fields: %v", data)
	}
	asr := data["asr"].(map[string]any)
	if asr["base_url"] != "https://dashscope.aliyuncs.com" || asr["workspace_id"] != "ws_asr" || asr["model"] != "qwen3-asr-flash" {
		t.Fatalf("payload missing asr endpoint fields: %v", asr)
	}
	if data["has_key"] != true {
		t.Fatalf("has_key = %v", data["has_key"])
	}
	if strings.Contains(buf.String(), "sk-aliyun-secret-xyz") || strings.Contains(buf.String(), `"api_key"`) {
		t.Fatalf("api_key leaked into output: %s", buf.String())
	}

	host := m.speechHostState()
	settings, err := host.snapshotSettings()
	if err != nil {
		t.Fatal(err)
	}
	prov, err := newSpeechProvider(settings, host.apiKeySnapshot())
	if err != nil {
		t.Fatalf("newSpeechProvider: %v", err)
	}
	if _, ok := prov.(*speechtts.AliyunDashScopeProvider); !ok || prov.Name() != "aliyun_dashscope" {
		t.Fatalf("tts provider = %T %q", prov, prov.Name())
	}
	asrProv, err := newASRProvider(settings, host.apiKeySnapshot())
	if err != nil {
		t.Fatalf("newASRProvider: %v", err)
	}
	if _, ok := asrProv.(*voiceasr.AliyunDashScopeProvider); !ok || asrProv.Name() != "aliyun_dashscope" {
		t.Fatalf("asr provider = %T %q", asrProv, asrProv.Name())
	}
	if caps := asrProv.Capabilities(); caps.Streaming || caps.MaxAudioMs != 5*60*1000 {
		t.Fatalf("asr caps = %+v", caps)
	}

	// speech_config_get 回显端点字段（不含密钥）。
	m.dispatch(command{Id: 9302, Type: CmdSpeechConfigGet})
	getResp := waitCommandResponse(t, buf, 9302)
	getData := getResp["data"].(map[string]any)
	if getData["base_url"] != "https://dashscope-intl.aliyuncs.com" {
		t.Fatalf("get payload = %v", getData)
	}
	if strings.Contains(buf.String(), "sk-aliyun-secret-xyz") {
		t.Fatalf("get leaked api_key")
	}
}

func TestSpeechConfigRejectsUnknownProvider(t *testing.T) {
	m, buf := testManager(t)
	m.dispatch(command{Id: 9311, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"mode": "text_speech", "provider": "no_such_provider",
	}})
	resp := waitCommandResponse(t, buf, 9311)
	if resp["ok"] == true || !strings.Contains(StringOrEmpty(resp["error"]), "尚未接入") {
		t.Fatalf("unknown provider must be rejected: %v", resp)
	}
	m.dispatch(command{Id: 9312, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"mode": "realtime_voice", "provider": "fake",
		"asr": map[string]any{"provider": "no_such_asr"},
	}})
	resp = waitCommandResponse(t, buf, 9312)
	if resp["ok"] == true || !strings.Contains(StringOrEmpty(resp["error"]), "尚未接入") {
		t.Fatalf("unknown asr provider must be rejected: %v", resp)
	}
}
