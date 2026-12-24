package vadsilero

import (
	"bytes"
	"math"
	"testing"
)

// goldenProbs 是 goldenAudio()（golden_gen_test.go）那份 40 块 PCM16 在官方 fp32
// ONNX + onnxruntime CPU（1.19 / CPUExecutionProvider，sr=16000）上逐块的输出概率。
// 用途：锁住「Go 推理 == 官方 ONNX」——任何算子/权重/padding 改动都会在这里掉红。
// 重算方式：GOLDEN_DUMP=/tmp/g.pcm go test . -run TestDumpGoldenAudio，再拿那份 PCM
// 跑 ONNX（见 docs/vad-research-2026-12.md §5）。
var goldenProbs = []float32{
	0.010820, 0.013652, 0.012060, 0.013015, 0.017409,
	0.021473, 0.170241, 0.098880, 0.063141, 0.064218,
	0.094808, 0.077689, 0.058328, 0.051612, 0.052675,
	0.050726, 0.024272, 0.026620, 0.016917, 0.011150,
	0.895111, 0.803476, 0.769639, 0.760998, 0.734586,
	0.641241, 0.672477, 0.850925, 0.662366, 0.576035,
	0.663546, 0.483996, 0.481001, 0.532305, 0.537754,
	0.529327, 0.624808, 0.837628, 0.817176, 0.501101,
}

func pcmToFrames(pcm []int16) [][]float32 {
	n := len(pcm) / SamplesPerFrame
	out := make([][]float32, n)
	for i := 0; i < n; i++ {
		f := make([]float32, SamplesPerFrame)
		for j := range f {
			f[j] = float32(pcm[i*SamplesPerFrame+j]) / 32768.0
		}
		out[i] = f
	}
	return out
}

func TestGoldenMatchesONNXRuntime(t *testing.T) {
	frames := pcmToFrames(goldenAudio())
	if len(frames) != len(goldenProbs) || len(goldenProbs) != GoldenBlocks {
		t.Fatalf("golden mismatch: %d frames vs %d probs", len(frames), len(goldenProbs))
	}
	v := New()
	var maxDiff float64
	for i, f := range frames {
		got := v.Process(f)
		d := math.Abs(float64(got - goldenProbs[i]))
		if d > maxDiff {
			maxDiff = d
		}
		if d > 1e-3 {
			t.Errorf("frame %d: prob=%.6f, onnxruntime=%.6f (diff %.2e)", i, got, goldenProbs[i], d)
		}
	}
	t.Logf("max |go - onnxruntime| = %.2e over %d frames", maxDiff, len(goldenProbs))
}

// 静音必须几乎为 0：这是「空闲时不会凭空起一句话」的底。
func TestSilenceIsNotSpeech(t *testing.T) {
	v := New()
	sil := make([]float32, SamplesPerFrame)
	for i := 0; i < 20; i++ {
		if p := v.Process(sil); p > 0.1 {
			t.Fatalf("silence block %d: prob=%.3f, want < 0.1", i, p)
		}
	}
}

// 稳态噪声不能判成语音（EnergyVAD 在粉噪/白噪上 40-100% 帧误判）：
// golden 的 0.20–0.52s 是 RMS 0.02 白噪（第 6..16 块），概率峰值 0.17。
func TestSteadyNoiseStaysBelowThreshold(t *testing.T) {
	v := New()
	var maxP float32
	for i, f := range pcmToFrames(goldenAudio()) {
		p := v.Process(f)
		if i >= 6 && i <= 16 {
			if p > maxP {
				maxP = p
			}
			if p >= 0.5 {
				t.Fatalf("noise block %d: prob=%.3f >= 0.5", i, p)
			}
		}
	}
	t.Logf("steady white noise (rms 0.02) max prob = %.3f", maxP)
}

// 合成「说话」段（第 20 块起）必须显著高于阈值。
func TestSpeechLikeSignalDetected(t *testing.T) {
	v := New()
	high := 0
	for i, f := range pcmToFrames(goldenAudio()) {
		p := v.Process(f)
		if i >= 20 && p >= 0.5 {
			high++
		}
	}
	if high < 5 {
		t.Fatalf("speech-like segment: only %d frames >= 0.5, want >= 5", high)
	}
}

// Reset 必须回到全新实例的状态（LSTM + context 都清）。
func TestResetMatchesFreshInstance(t *testing.T) {
	frames := pcmToFrames(goldenAudio())
	v := New()
	for _, f := range frames[:30] {
		v.Process(f)
	}
	if p := v.Process(frames[0]); math.Abs(float64(p-goldenProbs[0])) < 1e-3 {
		t.Fatalf("stale state leaked: after 30 blocks, frame 0 prob=%.4f still equals fresh %.4f", p, goldenProbs[0])
	}
	v.Reset()
	if p := v.Process(frames[0]); math.Abs(float64(p-goldenProbs[0])) > 1e-3 {
		t.Fatalf("after Reset frame 0: prob=%.6f, want %.6f", p, goldenProbs[0])
	}
}

// Process 的参数契约（与 govad 一致：只接受 512 个样本）。
func TestProcessRejectsWrongLength(t *testing.T) {
	v := New()
	defer func() {
		if recover() == nil {
			t.Fatalf("Process with wrong length must panic")
		}
	}()
	v.Process(make([]float32, 100))
}

// 内嵌权重的字节数不变（换了 ONNX 版本要重新跑 weights_gen.py 并更新 golden）。
func TestEmbeddedWeightsSize(t *testing.T) {
	const wantBytes = 309633 * 4
	if len(defaultWeights) != wantBytes {
		t.Fatalf("embedded weights = %d bytes, want %d", len(defaultWeights), wantBytes)
	}
	if _, err := NewFromReader(bytes.NewReader(nil)); err == nil {
		t.Fatalf("NewFromReader on empty input must error")
	}
}

func BenchmarkProcess(b *testing.B) {
	v := New()
	frame := make([]float32, SamplesPerFrame)
	for i := range frame {
		frame[i] = 0.05 * float32(math.Sin(float64(i)*0.07))
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		v.Process(frame)
	}
}
