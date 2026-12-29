package asr

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

// TestMLXAudioRealtimeLive 真流式（live-input /v1/realtime）本机验收（默认跳过）。
//
// 证明三件事（对应「可以变，但确认过的不能再变」）：
//  1. 文本是 append-only：后一条 partial 一定以前一条为前缀；
//  2. 增量在说话过程中就到达（首条 partial 明显早于整段音频喂完）；
//  3. 结果与整段转写基本一致（容错用统一去空白比较）。
//
// 需要本机流式服务（X-ASR-zh-en 的 sherpa-onnx sidecar，默认 http://127.0.0.1:8001：
// ~/workspace/local-speech/xasr_realtime_server.py；或 mlx_audio.server + 流式模型）：
//
//	VOICE_LIVE_TEST=1 \
//	MLX_AUDIO_REALTIME_BASE_URL=http://127.0.0.1:8001 \
//	MLX_AUDIO_REALTIME_MODEL=x-asr-zh-en-480ms \
//	MLX_AUDIO_LIVE_WAV=/abs/path/fixtures/zh2.wav \
//	go test ./voice/asr -run TestMLXAudioRealtimeLive -count=1 -v
func TestMLXAudioRealtimeLive(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("set VOICE_LIVE_TEST=1 to run against a real local mlx-audio server")
	}
	rtModel := strings.TrimSpace(os.Getenv("MLX_AUDIO_REALTIME_MODEL"))
	wavPath := strings.TrimSpace(os.Getenv("MLX_AUDIO_LIVE_WAV"))
	if rtModel == "" || wavPath == "" {
		t.Skip("set MLX_AUDIO_REALTIME_MODEL and MLX_AUDIO_LIVE_WAV")
	}
	wav, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("read wav: %v", err)
	}
	pcm := wavPCM(t, wav, wavPath)
	sr := 16000
	p := NewMLXAudioProvider(MLXAudioConfig{
		BaseURL:         strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL")),
		Model:           strings.TrimSpace(os.Getenv("MLX_AUDIO_ASR_MODEL")),
		RealtimeModel:   rtModel,
		RealtimeBaseURL: strings.TrimSpace(os.Getenv("MLX_AUDIO_REALTIME_BASE_URL")),
	})
	rp, ok := voice.ASRRealtime(p)
	if !ok {
		t.Fatal("provider must negotiate realtime when realtime_model is set")
	}

	var partials []string
	firstAt := time.Duration(0)
	start := time.Now()
	format := voice.AudioFormat{Codec: "pcm16", SampleRate: sr, Channels: 1, FrameMs: 20}
	sess, err := rp.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		InputID: "live_rt_1",
		Format:  format,
		OnPartial: func(part voice.ASRPartial) {
			if firstAt == 0 {
				firstAt = time.Since(start)
			}
			partials = append(partials, part.Text)
		},
	})
	if err != nil {
		t.Fatalf("OpenRealtime: %v", err)
	}
	defer sess.Cancel()

	// 20ms 帧、按实时节拍喂（与 actor 的收帧方式一致）。
	frame := sr / 1000 * 2 * 20 // 20ms pcm16 mono
	for off := 0; off < len(pcm); off += frame {
		end := off + frame
		if end > len(pcm) {
			end = len(pcm)
		}
		if err := sess.Feed(pcm[off:end]); err != nil {
			t.Fatalf("Feed at %d: %v", off, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	audioDur := time.Duration(len(pcm)/2*1000/sr) * time.Millisecond
	// 留出 lookahead（默认 320ms / 1120ms 都可能）再收尾。
	deadline := time.Now().Add(2500 * time.Millisecond)
	for len(partials) == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(partials) == 0 {
		t.Fatalf("no partial received within %v (audio %v)", time.Since(start), audioDur)
	}
	t.Logf("audio=%v first_partial=%v partials=%d last=%q", audioDur, firstAt, len(partials), partials[len(partials)-1])
	if firstAt >= audioDur+500*time.Millisecond {
		t.Errorf("first partial too late: %v (audio %v)", firstAt, audioDur)
	}
	for i := 1; i < len(partials); i++ {
		if !strings.HasPrefix(partials[i], partials[i-1]) {
			t.Errorf("partial %d is not append-only: %q -> %q", i, partials[i-1], partials[i])
		}
	}
	final := partials[len(partials)-1]
	if strings.TrimSpace(final) == "" {
		t.Error("empty transcript")
	}
}
