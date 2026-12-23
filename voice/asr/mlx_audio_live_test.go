package asr

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

// TestMLXAudioASRLive 真实本机 mlx-audio 服务验收（默认跳过；需要已启动 mlx_audio.server）。
//
//	MLX_AUDIO_LIVE=1 \
//	MLX_AUDIO_ASR_MODEL=/abs/path/models/Qwen3-ASR-0.6B-8bit \
//	MLX_AUDIO_LIVE_WAV=/abs/path/fixtures/short.wav \
//	go test ./voice/asr -run TestMLXAudioASRLive -count=1 -v
func TestMLXAudioASRLive(t *testing.T) {
	if os.Getenv("MLX_AUDIO_LIVE") != "1" {
		t.Skip("set MLX_AUDIO_LIVE=1 to run against a real local mlx-audio server")
	}
	model := strings.TrimSpace(os.Getenv("MLX_AUDIO_ASR_MODEL"))
	wavPath := strings.TrimSpace(os.Getenv("MLX_AUDIO_LIVE_WAV"))
	if model == "" || wavPath == "" {
		t.Skip("set MLX_AUDIO_ASR_MODEL and MLX_AUDIO_LIVE_WAV")
	}
	base := strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL"))
	wav, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("read wav: %v", err)
	}
	if len(wav) <= 44 || string(wav[0:4]) != "RIFF" {
		t.Fatalf("%s is not a PCM WAV", wavPath)
	}
	pcm := wav[44:]
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: base, Model: model})
	start := time.Now()
	res, err := p.Transcribe(context.Background(), voice.ASRRequest{
		InputID:    "live_asr_1",
		Format:     voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20},
		PCM:        pcm,
		DurationMs: int64(len(pcm)) * 1000 / (16000 * 1 * 2),
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	t.Logf("live asr: text=%q language=%q elapsed=%s", res.Text, res.Language, time.Since(start).Round(time.Millisecond))
	if strings.TrimSpace(res.Text) == "" {
		t.Fatalf("empty transcript")
	}
}
