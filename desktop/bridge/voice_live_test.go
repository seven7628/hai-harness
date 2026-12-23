package main

// 受控真实 API smoke（09 §0 第 6 条 / 05 §3.2.1）：
//   VOICE_LIVE_TEST=1 ALIYUN_API_KEY=... go test ./desktop/bridge -run TestVoiceLiveAliyunSmoke -count=1 -v
//
// 纪律：只有显式 opt-in 才联网；密钥只从环境变量读，不打印、不写盘、不进日志/事件；
// 调用数/字符数/音频时长硬上限写在测试里（1 次 TTS + 1 次 ASR、文本 ≤16 字符、音频 ≤5s）。

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/speech"
	speechtts "github.com/seven7628/hai-harness/speech/tts"
	"github.com/seven7628/hai-harness/voice"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

func TestVoiceLiveAliyunSmoke(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("VOICE_LIVE_TEST != 1; live Aliyun smoke disabled")
	}
	key := strings.TrimSpace(os.Getenv("ALIYUN_API_KEY"))
	if key == "" {
		key = strings.TrimSpace(os.Getenv("DASHSCOPE_API_KEY"))
	}
	if key == "" {
		t.Skip("VOICE_LIVE_TEST=1 but ALIYUN_API_KEY/DASHSCOPE_API_KEY is not set")
	}
	baseURL := strings.TrimSpace(os.Getenv("VOICE_LIVE_BASE_URL")) // 可选：国际站等
	const text = "你好"
	if len([]rune(text)) > 16 {
		t.Fatalf("live smoke text exceeds hard cap")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	ttsProvider := speechtts.NewAliyunDashScopeProvider(speechtts.AliyunDashScopeConfig{
		APIKey:  key,
		BaseURL: baseURL,
	})
	ttsStart := time.Now()
	ttsRes, err := ttsProvider.Synthesize(ctx, speech.TTSSynthesizeRequest{
		Text:   text,
		Voice:  speech.VoiceSpec{Provider: "aliyun_dashscope", Model: "qwen3-tts-flash", VoiceID: "Cherry", Language: "zh-CN"},
		Format: "wav",
	})
	if err != nil {
		t.Fatalf("live TTS failed: %v", err)
	}
	ttsWallMs := time.Since(ttsStart).Milliseconds()
	if ttsRes == nil || len(ttsRes.Audio) == 0 {
		t.Fatal("live TTS returned empty audio")
	}
	durMs := ttsRes.Duration.Milliseconds()
	if durMs <= 0 {
		durMs = 1000
	}
	if durMs > 5000 {
		t.Fatalf("live TTS audio duration %dms exceeds live-smoke cap 5000ms", durMs)
	}

	asrProvider := voiceasr.NewAliyunDashScopeProvider(voiceasr.AliyunDashScopeConfig{
		APIKey:  key,
		BaseURL: baseURL,
		Model:   "qwen3-asr-flash",
	})
	asrStart := time.Now()
	asrRes, err := asrProvider.Transcribe(ctx, voice.ASRRequest{
		InputID:    "live_smoke",
		Format:     voice.AudioFormat{Codec: "wav", SampleRate: 24000, Channels: 1, FrameMs: 20},
		PCM:        ttsRes.Audio,
		DurationMs: durMs,
	})
	if err != nil {
		t.Fatalf("live ASR failed: %v", err)
	}
	asrWallMs := time.Since(asrStart).Milliseconds()
	if strings.TrimSpace(asrRes.Text) == "" {
		t.Fatal("live ASR returned empty transcript")
	}
	t.Logf("live smoke ok: tts_wall_ms=%d tts_bytes=%d tts_audio_ms=%d asr_wall_ms=%d asr_chars=%d", ttsWallMs, len(ttsRes.Audio), durMs, asrWallMs, len([]rune(asrRes.Text)))
}
