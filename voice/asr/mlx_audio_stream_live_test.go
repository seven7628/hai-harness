package asr

import (
	"context"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

// TestMLXAudioStreamTranscribeLive 真实本机 mlx-audio 服务验收（默认跳过）。
//
// 证明两件事：
//  1. 结果侧流式的「首个字」明显早于整段转写返回（边说话边出字的延迟收益）；
//  2. 流式累加出来的文本与整段转写一致（最终文本仍由整段 ASR 给，这里只验等价）。
//
// 注意：mlx_audio.server 的 /v1/audio/transcriptions 会先读完整个 multipart body 再推理，
// 所以这里不测「边上传边出字」（那条 HTTP 端点做不到，见 mlx_audio.go 的 buildRequest 说明）。
//
//	VOICE_LIVE_TEST=1 \
//	MLX_AUDIO_ASR_MODEL=/abs/path/models/Qwen3-ASR-0.6B-8bit \
//	MLX_AUDIO_LIVE_WAV=/abs/path/fixtures/medium.wav \
//	go test ./voice/asr -run TestMLXAudioStreamTranscribeLive -count=1 -v
func TestMLXAudioStreamTranscribeLive(t *testing.T) {
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("set VOICE_LIVE_TEST=1 to run against a real local mlx-audio server")
	}
	model := strings.TrimSpace(os.Getenv("MLX_AUDIO_ASR_MODEL"))
	wavPath := strings.TrimSpace(os.Getenv("MLX_AUDIO_LIVE_WAV"))
	if model == "" || wavPath == "" {
		t.Skip("set MLX_AUDIO_ASR_MODEL and MLX_AUDIO_LIVE_WAV")
	}
	wav, err := os.ReadFile(wavPath)
	if err != nil {
		t.Fatalf("read wav: %v", err)
	}
	if len(wav) <= 44 || string(wav[0:4]) != "RIFF" {
		t.Fatalf("%s is not a PCM WAV", wavPath)
	}
	pcm := wav[44:]
	req := voice.ASRRequest{
		InputID:    "live_stream_1",
		Format:     voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20},
		PCM:        pcm,
		DurationMs: int64(len(pcm)) * 1000 / (16000 * 1 * 2),
	}
	p := NewMLXAudioProvider(MLXAudioConfig{
		BaseURL:  strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL")),
		Model:    model,
		Language: "Chinese",
	})
	sp, ok := voice.ASRStreaming(p)
	if !ok {
		t.Fatal("mlx_audio provider must negotiate streaming")
	}
	// 两条路径各预热一次（首轮含模型预热/缓存），不计入统计。
	if _, err := p.Transcribe(context.Background(), req); err != nil {
		t.Fatalf("warmup Transcribe: %v", err)
	}
	if err := sp.StreamTranscribe(context.Background(), req, func(voice.ASRPartial) {}); err != nil {
		t.Fatalf("warmup StreamTranscribe: %v", err)
	}

	// 交替采样（同一次运行里 plain / stream 成对测），避免机器上别的任务单独拖慢某一条路径。
	const runs = 3
	plain := make([]time.Duration, 0, runs)
	firstText := make([]time.Duration, 0, runs)
	total := make([]time.Duration, 0, runs)
	var plainText, streamText string
	faster := 0
	for i := 0; i < runs; i++ {
		start := time.Now()
		res, err := p.Transcribe(context.Background(), req)
		if err != nil {
			t.Fatalf("Transcribe: %v", err)
		}
		plainDur := time.Since(start)
		plain = append(plain, plainDur)
		plainText = res.Text

		start = time.Now()
		var first time.Duration
		deltas := 0
		final := ""
		err = sp.StreamTranscribe(context.Background(), req, func(part voice.ASRPartial) {
			if part.Final {
				final = part.Text
				return
			}
			if first == 0 && strings.TrimSpace(part.Text) != "" {
				first = time.Since(start)
			}
			deltas++
		})
		if err != nil {
			t.Fatalf("StreamTranscribe: %v", err)
		}
		streamDur := time.Since(start)
		if first == 0 {
			t.Fatalf("stream produced no partial before final (text=%q)", final)
		}
		firstText = append(firstText, first)
		total = append(total, streamDur)
		streamText = final
		if first < plainDur {
			faster++
		}
		t.Logf("round %d: plain total=%s | stream first=%s total=%s deltas=%d",
			i, plainDur.Round(time.Millisecond), first.Round(time.Millisecond), streamDur.Round(time.Millisecond), deltas)
	}

	if strings.TrimSpace(plainText) == "" {
		t.Fatal("empty transcript from plain ASR")
	}
	if streamText != plainText {
		t.Fatalf("stream text = %q, plain text = %q（同音频应当一致）", streamText, plainText)
	}
	medPlain, medFirst, medTotal := medianDuration(plain), medianDuration(firstText), medianDuration(total)
	t.Logf("median: plain=%s stream_first=%s stream_total=%s (audio=%dms, faster rounds=%d/%d)",
		medPlain.Round(time.Millisecond), medFirst.Round(time.Millisecond), medTotal.Round(time.Millisecond),
		req.DurationMs, faster, runs)
	// 服务端空闲时首个字约为整段耗时的一半；这里要求至少 2/3 轮次严格更早（容忍机器上偶发的排队抖动）。
	if faster < 2 {
		t.Fatalf("stream first partial 只有 %d/%d 轮早于整段转写（median %s vs %s）", faster, runs, medFirst, medPlain)
	}
}

func medianDuration(ds []time.Duration) time.Duration {
	cp := append([]time.Duration(nil), ds...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	return cp[len(cp)/2]
}
