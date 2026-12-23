package tts

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/speech"
)

// TestMLXAudioTTSLive 真实本机 mlx-audio 服务验收（默认跳过；需要已启动 mlx_audio.server）。
//
//	MLX_AUDIO_LIVE=1 \
//	MLX_AUDIO_TTS_MODEL=/abs/path/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit \
//	go test ./speech/tts -run TestMLXAudioTTSLive -count=1 -v
func TestMLXAudioTTSLive(t *testing.T) {
	if os.Getenv("MLX_AUDIO_LIVE") != "1" {
		t.Skip("set MLX_AUDIO_LIVE=1 to run against a real local mlx-audio server")
	}
	model := strings.TrimSpace(os.Getenv("MLX_AUDIO_TTS_MODEL"))
	if model == "" {
		t.Skip("set MLX_AUDIO_TTS_MODEL")
	}
	base := strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL"))
	text := strings.TrimSpace(os.Getenv("MLX_AUDIO_LIVE_TEXT"))
	if text == "" {
		text = "你好，我是你的软件工程助手。"
	}
	voiceID := strings.TrimSpace(os.Getenv("MLX_AUDIO_LIVE_VOICE"))
	if voiceID == "" {
		voiceID = "Vivian"
	}
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: base, Model: model})
	start := time.Now()
	res, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{
		RequestID: "live_tts_1",
		Text:      text,
		Voice:     speech.VoiceSpec{Provider: "mlx_audio", Model: model, VoiceID: voiceID, Language: "zh-CN", Format: "wav"},
		Format:    "wav",
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	elapsed := time.Since(start)
	t.Logf("live tts: bytes=%d format=%s duration=%s elapsed=%s (voice=%s)", len(res.Audio), res.Format, res.Duration.Round(time.Millisecond), elapsed.Round(time.Millisecond), voiceID)
	if res.Format != "wav" || len(res.Audio) < 1000 || string(res.Audio[0:4]) != "RIFF" {
		t.Fatalf("unexpected audio: format=%q bytes=%d", res.Format, len(res.Audio))
	}
	if res.Duration <= 0 {
		t.Fatalf("zero duration")
	}

	// 显式流式仍应报 unsupported（能力协商 Streaming=false）。
	if _, err := p.Stream(context.Background(), speech.TTSSynthesizeRequest{Text: text}); err == nil {
		t.Fatalf("Stream must return unsupported")
	} else if code := speech.ErrorCodeOf(err); code != speech.ErrCodeUnsupported {
		t.Fatalf("Stream code = %s (%v)", code, err)
	}
}
