package main

import (
	"strings"
	"testing"

	speechtts "github.com/seven7628/hai-harness/speech/tts"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

func TestSpeechConfigMLXAudioWiring(t *testing.T) {
	m, buf := testManager(t)
	m.dispatch(command{Id: 9321, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"mode": "realtime_voice", "barge_in": false,
		"provider": "mlx_audio", "model": "/opt/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit",
		"voice_id": "Serena", "base_url": "http://127.0.0.1:8000",
		"asr": map[string]any{
			"provider": "mlx_audio", "model": "/opt/models/Qwen3-ASR-0.6B-8bit",
			"base_url": "http://127.0.0.1:8000",
		},
	}})
	resp := waitCommandResponse(t, buf, 9321)
	if resp["ok"] != true {
		t.Fatalf("speech_config_set failed: %v", resp)
	}
	data := resp["data"].(map[string]any)
	if data["provider"] != "mlx_audio" || data["voice_id"] != "Serena" {
		t.Fatalf("tts fields = %v", data)
	}
	asr := data["asr"].(map[string]any)
	if asr["provider"] != "mlx_audio" || asr["model"] != "/opt/models/Qwen3-ASR-0.6B-8bit" {
		t.Fatalf("asr fields = %v", asr)
	}
	if data["has_key"] == true {
		t.Fatalf("mlx_audio must not require an api key: %v", data["has_key"])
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
	if _, ok := prov.(*speechtts.MLXAudioProvider); !ok || prov.Name() != "mlx_audio" {
		t.Fatalf("tts provider = %T %q", prov, prov.Name())
	}
	asrProv, err := newASRProvider(settings, host.apiKeySnapshot())
	if err != nil {
		t.Fatalf("newASRProvider: %v", err)
	}
	if _, ok := asrProv.(*voiceasr.MLXAudioProvider); !ok || asrProv.Name() != "mlx_audio" {
		t.Fatalf("asr provider = %T %q", asrProv, asrProv.Name())
	}
}

func TestMLXAudioProviderAliases(t *testing.T) {
	for _, alias := range []string{"mlx", "mlx-audio", "MLX_AUDIO", "mlx_audio", "local_mlx"} {
		if got := normalizeSpeechProviderName(alias); got != "mlx_audio" {
			t.Fatalf("normalize(%q) = %q", alias, got)
		}
		if err := validateSpeechProviderName(alias); err != nil {
			t.Fatalf("validate(%q): %v", alias, err)
		}
	}
}

func TestMLXAudioProviderNeedsModel(t *testing.T) {
	_, err := newSpeechProvider(speechSettings{Provider: "mlx_audio"}, "")
	if err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("tts without model: %v", err)
	}
	_, err = newASRProvider(speechSettings{ASRProvider: "mlx_audio"}, "")
	if err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("asr without model: %v", err)
	}
	// 从 fake 切过来时遗留的占位模型名同样报配置错误。
	_, err = newSpeechProvider(speechSettings{Provider: "mlx_audio", Model: "fake-tts"}, "")
	if err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("tts with fake-tts placeholder: %v", err)
	}
	_, err = newASRProvider(speechSettings{ASRProvider: "mlx_audio", ASRModel: "fake-asr"}, "")
	if err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("asr with fake-asr placeholder: %v", err)
	}
}

func TestMLXAudioVoiceSpecDefaults(t *testing.T) {
	mlx := speechSettings{Provider: "mlx_audio", VoiceID: "", Model: "", Language: "zh-CN"}.toVoiceSpec()
	if mlx.VoiceID != "Vivian" {
		t.Fatalf("mlx default voice = %q", mlx.VoiceID)
	}
	if mlx.Model != "" {
		t.Fatalf("mlx model must stay empty (no fake-tts fallback): %q", mlx.Model)
	}
	aliyun := speechSettings{Provider: "aliyun_dashscope"}.toVoiceSpec()
	if aliyun.VoiceID != "Cherry" || aliyun.Model != "qwen3-tts-flash" {
		t.Fatalf("aliyun defaults = %+v", aliyun)
	}
	fake := speechSettings{}.toVoiceSpec()
	if fake.VoiceID != "Cherry" || fake.Model != "fake-tts" {
		t.Fatalf("fake defaults = %+v", fake)
	}
}
