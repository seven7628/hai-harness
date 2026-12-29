package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/speech"
	speechtts "github.com/seven7628/hai-harness/speech/tts"
	"github.com/seven7628/hai-harness/voice"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

// wavDataPCM 取 PCM WAV 的 data chunk 负载。不能假设 44 字节头：ffmpeg 会插 LIST 等块
// （fixtures 里 data 从 70 开始）；把头部字节当 PCM 喂给流式模型会让开头失真
// （实测 26 字节头部噪声把「讨论一下」识别成「讨论伊夏」）。
func wavDataPCM(t *testing.T, wav []byte, path string) []byte {
	t.Helper()
	if len(wav) < 12 || string(wav[:4]) != "RIFF" || string(wav[8:12]) != "WAVE" {
		t.Fatalf("%s is not a PCM WAV", path)
	}
	for off := 12; off+8 <= len(wav); {
		id := string(wav[off : off+4])
		size := int(binary.LittleEndian.Uint32(wav[off+4 : off+8]))
		body := off + 8
		if id == "data" {
			if size <= 0 || body+size > len(wav) {
				t.Fatalf("%s: bad data chunk (size %d)", path, size)
			}
			return wav[body : body+size]
		}
		off = body + size + size%2
	}
	t.Fatalf("%s: no data chunk", path)
	return nil
}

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

// TestSpeechMLXAudioLive 真实本机 mlx-audio 服务接线验收（默认跳过）：
// speechSettings → newSpeechProvider/newASRProvider → 真实 Synthesize / Transcribe。
// 它验证的是「宿主设置 → 构造器 → 真实服务」整条链（provider 单测只到构造器）。
//
//	MLX_AUDIO_LIVE=1 \
//	MLX_AUDIO_TTS_MODEL=/abs/path/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit \
//	MLX_AUDIO_ASR_MODEL=/abs/path/models/Qwen3-ASR-0.6B-8bit \
//	MLX_AUDIO_LIVE_WAV=/abs/path/fixtures/short.wav \
//	go test ./desktop/bridge -run TestSpeechMLXAudioLive -count=1 -v
func TestSpeechMLXAudioLive(t *testing.T) {
	if os.Getenv("MLX_AUDIO_LIVE") != "1" {
		t.Skip("set MLX_AUDIO_LIVE=1 to run against a real local mlx-audio server")
	}
	ttsModel := strings.TrimSpace(os.Getenv("MLX_AUDIO_TTS_MODEL"))
	asrModel := strings.TrimSpace(os.Getenv("MLX_AUDIO_ASR_MODEL"))
	wavPath := strings.TrimSpace(os.Getenv("MLX_AUDIO_LIVE_WAV"))
	if ttsModel == "" || asrModel == "" || wavPath == "" {
		t.Skip("set MLX_AUDIO_TTS_MODEL, MLX_AUDIO_ASR_MODEL and MLX_AUDIO_LIVE_WAV")
	}
	base := strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL"))
	settings := speechSettings{
		Enabled: true, Mode: SpeechModeRealtimeVoice,
		Provider: "mlx_audio", Model: ttsModel, VoiceID: "Vivian", Language: "zh-CN",
		StorageFormat: "wav", StorageSampleRate: 24000, StorageChannels: 1, TTSBaseURL: base,
		ASRProvider: "mlx_audio", ASRModel: asrModel, ASRBaseURL: base,
	}
	ttsProv, err := newSpeechProvider(settings, "")
	if err != nil {
		t.Fatalf("newSpeechProvider: %v", err)
	}
	asrProv, err := newASRProvider(settings, "")
	if err != nil {
		t.Fatalf("newASRProvider: %v", err)
	}
	voiceSpec := settings.toVoiceSpec()
	if voiceSpec.Provider != "mlx_audio" || voiceSpec.Model != ttsModel || voiceSpec.VoiceID != "Vivian" {
		t.Fatalf("toVoiceSpec = %+v", voiceSpec)
	}

	// TTS：用实时语音的首段策略（8 字）量一次真实首段合成耗时。
	firstText := "你好，我是你的软件工程助手。"
	ttsStart := time.Now()
	ttsRes, err := ttsProv.Synthesize(context.Background(), speech.TTSSynthesizeRequest{
		RequestID: "live_bridge_tts", Text: firstText, Voice: voiceSpec, Format: "wav",
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	ttsElapsed := time.Since(ttsStart)
	t.Logf("live bridge tts: bytes=%d duration=%s elapsed=%s voice=%s",
		len(ttsRes.Audio), ttsRes.Duration.Round(time.Millisecond), ttsElapsed.Round(time.Millisecond), voiceSpec.VoiceID)
	if len(ttsRes.Audio) < 1000 || ttsRes.Format != "wav" || string(ttsRes.Audio[:4]) != "RIFF" || ttsRes.Duration <= 0 {
		t.Fatalf("unexpected audio: format=%q bytes=%d dur=%s", ttsRes.Format, len(ttsRes.Audio), ttsRes.Duration)
	}

	// ASR：把真实 WAV 去头成 pcm16（与宿主输入口径一致）再转写。
	wav, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("read wav: %v", err)
	}
	pcm := wavDataPCM(t, wav, wavPath)
	asrStart := time.Now()
	asrRes, err := asrProv.Transcribe(context.Background(), voice.ASRRequest{
		InputID:    "live_bridge_asr",
		Format:     voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20},
		PCM:        pcm,
		DurationMs: int64(len(pcm)) * 1000 / (16000 * 2),
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	t.Logf("live bridge asr: text=%q language=%q elapsed=%s",
		asrRes.Text, asrRes.Language, time.Since(asrStart).Round(time.Millisecond))
	if strings.TrimSpace(asrRes.Text) == "" {
		t.Fatalf("empty transcript")
	}
}

func TestMLXAudioPolicyDefaults(t *testing.T) {
	// realtime_voice 默认：首段 8 / 最小 2 / 最大 15 / 150ms / 串行 1（本机 TTS 服务合批会拖慢短段）。
	rt := speechSettings{Mode: SpeechModeRealtimeVoice, Provider: "mlx_audio"}.toSpeechPolicy()
	if rt.FirstSegmentLength != 8 || rt.MinSegmentLength != 2 || rt.MaxSegmentLength != 15 ||
		rt.MaxWaitDuration != 150*time.Millisecond || rt.MaxConcurrent != 1 {
		t.Fatalf("mlx realtime policy = first=%d min=%d max=%d wait=%v concurrent=%d",
			rt.FirstSegmentLength, rt.MinSegmentLength, rt.MaxSegmentLength, rt.MaxWaitDuration, rt.MaxConcurrent)
	}
	// text_speech：同样首段/最大段/并发（wait 保持 300ms 默认）。
	ts := speechSettings{Mode: SpeechModeTextSpeech, Provider: "mlx_audio"}.toSpeechPolicy()
	if ts.FirstSegmentLength != 8 || ts.MinSegmentLength != 2 || ts.MaxSegmentLength != 15 ||
		ts.MaxWaitDuration != 300*time.Millisecond || ts.MaxConcurrent != 1 {
		t.Fatalf("mlx text_speech policy = first=%d min=%d max=%d wait=%v concurrent=%d",
			ts.FirstSegmentLength, ts.MinSegmentLength, ts.MaxSegmentLength, ts.MaxWaitDuration, ts.MaxConcurrent)
	}
	if p := (speechSettings{Mode: SpeechModeRealtimeVoice, Provider: "mlx-audio"}).toSpeechPolicy(); p.MinSegmentLength != 2 || p.MaxConcurrent != 1 {
		t.Fatalf("mlx alias policy = %+v", p)
	}
	// 显式用户配置优先。
	explicit := speechSettings{Mode: SpeechModeRealtimeVoice, Provider: "mlx_audio", Policy: speechPolicyConfig{
		FirstSegmentLength: 12, MinSegmentLength: 4, MaxSegmentLength: 30, MaxWaitMs: 400, MaxConcurrent: 2,
	}}.toSpeechPolicy()
	if explicit.FirstSegmentLength != 12 || explicit.MinSegmentLength != 4 || explicit.MaxSegmentLength != 30 ||
		explicit.MaxWaitDuration != 400*time.Millisecond || explicit.MaxConcurrent != 2 {
		t.Fatalf("explicit policy not preserved: %+v", explicit)
	}
	// 云端 provider 的 realtime 默认不受影响（min=4 / 并发 2 / max=60）。
	cloud := speechSettings{Mode: SpeechModeRealtimeVoice, Provider: "aliyun_dashscope"}.toSpeechPolicy()
	if cloud.MinSegmentLength != 4 || cloud.MaxConcurrent != 2 || cloud.MaxSegmentLength != 60 {
		t.Fatalf("aliyun realtime policy changed: %+v", cloud)
	}
}

// 本机 mlx 模型懒加载：语音配置落定（设置页保存 / 桌宠启动读配置）时后台预热 ASR+TTS，
// 把首请求的模型载入挪出用户的第一句；冷却期内不重复打预热请求。
func TestWarmLocalSpeechPrewarmsMLXProvidersOnce(t *testing.T) {
	var asrHits, ttsHits atomic.Int32
	unit := speech.BuildWAV(make([]byte, 24000), 24000, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/audio/transcriptions":
			asrHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"text": ""})
		case "/v1/audio/speech":
			ttsHits.Add(1)
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(unit)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m, buf := testManager(t)
	m.dispatch(command{Id: 9330, Type: CmdSpeechConfigSet, Payload: map[string]any{
		"mode": "realtime_voice", "barge_in": false,
		"provider": "mlx_audio", "model": "/opt/models/qwen3-tts",
		"voice_id": "Serena", "base_url": srv.URL,
		"asr": map[string]any{"provider": "mlx_audio", "model": "/opt/models/qwen3-asr", "base_url": srv.URL},
	}})
	if resp := waitCommandResponse(t, buf, 9330); resp["ok"] != true {
		t.Fatalf("speech_config_set failed: %v", resp)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && (asrHits.Load() == 0 || ttsHits.Load() == 0) {
		time.Sleep(5 * time.Millisecond)
	}
	if asrHits.Load() != 1 || ttsHits.Load() != 1 {
		t.Fatalf("warm hits asr=%d tts=%d, want 1/1", asrHits.Load(), ttsHits.Load())
	}
	// 冷却期内的 speech_config_get（桌宠/主窗挂载都会发）不得重复预热。
	m.dispatch(command{Id: 9331, Type: CmdSpeechConfigGet})
	if resp := waitCommandResponse(t, buf, 9331); resp["ok"] != true {
		t.Fatalf("speech_config_get failed: %v", resp)
	}
	time.Sleep(80 * time.Millisecond)
	if asrHits.Load() != 1 || ttsHits.Load() != 1 {
		t.Fatalf("cooldown warm hits asr=%d tts=%d, want 1/1", asrHits.Load(), ttsHits.Load())
	}
}

// 真流式 ASR（/v1/realtime）配置接线：voice.asr.realtime_model 解析 → 构造器 →
// provider 能力协商；以及 speech_settings_set 载荷的往返保留。
func TestSpeechSettingsRealtimeModelWiring(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	raw := `{"voice":{"mode":"realtime_voice","asr":{"provider":"mlx_audio","model":"/m/qwen3-asr","realtime_model":"x-asr-zh-en-480ms","realtime_base_url":"http://127.0.0.1:8001","base_url":"http://127.0.0.1:8000"}}}`
	if err := os.MkdirAll(home+"/.go-code", 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(home+"/.go-code/settings.json", []byte(raw), 0o600); err != nil {
		t.Fatalf("write settings: %v", err)
	}
	loaded, lerr := loadSpeechSettings()
	if lerr != nil {
		t.Fatalf("loadSpeechSettings: %v", lerr)
	}
	want := "x-asr-zh-en-480ms"
	if got := loaded.ASRRealtimeModel; got != want {
		t.Fatalf("realtime_model = %q, want %q", got, want)
	}
	if got := loaded.ASRRealtimeBaseURL; got != "http://127.0.0.1:8001" {
		t.Fatalf("realtime_base_url = %q", got)
	}
	// 构造器把 realtime_model 带进 provider：能力位 + 可选接口都成立。
	prov, err := newASRProvider(speechSettings{
		ASRProvider: "mlx_audio", ASRModel: "/m/qwen3-asr", ASRRealtimeModel: want,
		ASRRealtimeBaseURL: "http://127.0.0.1:8001",
		ASRBaseURL:         "http://127.0.0.1:8000",
	}, "")
	if err != nil {
		t.Fatalf("newASRProvider: %v", err)
	}
	if !prov.Capabilities().Realtime {
		t.Fatal("Capabilities().Realtime should be true with realtime_model")
	}
	if _, ok := voice.ASRRealtime(prov); !ok {
		t.Fatal("ASRRealtime must negotiate with realtime_model set")
	}
	// 没配 realtime_model：不启用真流式（回落伪流式/结果侧流式），但整段仍可用。
	prov2, err := newASRProvider(speechSettings{ASRProvider: "mlx_audio", ASRModel: "/m/qwen3-asr"}, "")
	if err != nil {
		t.Fatalf("newASRProvider without realtime: %v", err)
	}
	if prov2.Capabilities().Realtime {
		t.Fatal("Realtime capability must be false without realtime_model")
	}
	if _, ok := voice.ASRRealtime(prov2); ok {
		t.Fatal("ASRRealtime must not negotiate without realtime_model")
	}

	// speech_settings_set → apply → payload 往返保留 realtime_model。
	cur := speechSettings{Mode: SpeechModeRealtimeVoice, ASRProvider: "mlx_audio", ASRModel: "/m/qwen3-asr"}
	next, err := applySpeechSettingsPayload(cur, map[string]any{
		"asr": map[string]any{"realtime_model": want, "realtime_base_url": "http://127.0.0.1:8001"},
	})
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if next.ASRRealtimeModel != want {
		t.Fatalf("applied realtime_model = %q, want %q", next.ASRRealtimeModel, want)
	}
	if next.ASRRealtimeBaseURL != "http://127.0.0.1:8001" {
		t.Fatalf("applied realtime_base_url = %q", next.ASRRealtimeBaseURL)
	}
	payload := speechSettingsPayload(next, false)
	asrPayload, _ := payload["asr"].(map[string]any)
	if got, _ := asrPayload["realtime_model"].(string); got != want {
		t.Fatalf("payload realtime_model = %q, want %q", got, want)
	}
	if got, _ := asrPayload["realtime_base_url"].(string); got != "http://127.0.0.1:8001" {
		t.Fatalf("payload realtime_base_url = %q", got)
	}
}
