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

	// 流式：首片应远早于整段完成，每片都是可独立解码的 WAV。
	streamStart := time.Now()
	st, err := p.Stream(context.Background(), speech.TTSSynthesizeRequest{
		RequestID: "live_tts_1_stream",
		Text:      text,
		Voice:     speech.VoiceSpec{Provider: "mlx_audio", Model: model, VoiceID: voiceID, Language: "zh-CN", Format: "wav"},
		Format:    "wav",
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer st.Close()
	var firstAt time.Duration
	units, bytesTotal := 0, 0
	for {
		ev, rerr := st.Recv()
		if len(ev.AudioDelta) > 0 {
			if units == 0 {
				firstAt = time.Since(streamStart)
			}
			if !ev.Standalone {
				t.Fatalf("stream delta %d not standalone", units)
			}
			if string(ev.AudioDelta[0:4]) != "RIFF" {
				t.Fatalf("stream delta %d is not a WAV unit (%q)", units, string(ev.AudioDelta[0:4]))
			}
			if len(ev.AudioDelta) <= 500 {
				t.Fatalf("stream delta %d too small: %d bytes", units, len(ev.AudioDelta))
			}
			units++
			bytesTotal += len(ev.AudioDelta)
		}
		if rerr != nil {
			break
		}
		if ev.IsFinal {
			break
		}
	}
	t.Logf("live tts stream: units=%d bytes=%d first_unit=%s total=%s (whole=%s)",
		units, bytesTotal, firstAt.Round(time.Millisecond), time.Since(streamStart).Round(time.Millisecond), elapsed.Round(time.Millisecond))
	if units == 0 {
		t.Fatalf("stream returned no audio units")
	}
	if firstAt >= elapsed {
		t.Fatalf("stream first unit (%s) not faster than whole synthesis (%s)", firstAt, elapsed)
	}
}
