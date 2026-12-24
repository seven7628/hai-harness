package vadsilero

import (
	"math"
	"os"
	"testing"
)

// GoldenBlocks 是黄金用例的块数（Blocks × 512 样本 = 1.28 s @16 kHz）。
const GoldenBlocks = 40

// goldenAudio 生成黄金用例音频（PCM16）：0–0.20s 数字静音；0.20–0.52s 稳态白噪
// （LCG 整数噪声，RMS≈0.02）；0.52–0.64s 静音；0.64–1.28s 合成「说话」（基频游走 +
// 11 个谐波 + 3Hz 音节包络）。不用 math/rand 也不依赖平台 libm（Go 的 math.Sin 是
// 纯 Go 实现），所以 arm64/amd64 上逐字节一致——期望概率就是拿这份 PCM 在官方
// fp32 ONNX + onnxruntime CPU 上跑出来、抄进 goldenProbs 的。
func goldenAudio() []int16 {
	n := GoldenBlocks * 512
	out := make([]int16, n)
	rng := uint32(20261224)
	nextNoise := func(rms float64) float64 {
		rng = rng*1664525 + 1013904223
		u := float64(rng>>8)/float64(1<<24)*2 - 1 // [-1,1)
		return u * rms * math.Sqrt(3)             // 均匀分布 RMS = rms
	}
	phase := 0.0
	for i := 0; i < n; i++ {
		tt := float64(i) / 16000
		var v float64
		switch {
		case i < 3200: // 0–0.20s 数字静音
			v = 0
		case i < 8320: // 0.20–0.52s 稳态白噪 RMS 0.02
			v = nextNoise(0.02)
		case i < 10240: // 0.52–0.64s 静音
			v = 0
		default: // 0.64s 起：合成语音
			env := 0.5 + 0.5*math.Sin(2*math.Pi*3.0*tt)
			f0 := 150 + 25*math.Sin(2*math.Pi*1.7*tt)
			phase += 2 * math.Pi * f0 / 16000
			for k := 1; k <= 11; k++ {
				v += (0.35 / float64(k)) * math.Sin(float64(k)*phase)
			}
			v = env*v*0.35 + nextNoise(0.004)
		}
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		out[i] = int16(math.Round(v * 32767))
	}
	return out
}

// TestDumpGoldenAudio 只在 GOLDEN_DUMP=<path> 时写一份 PCM16，用来重算 goldenProbs
// （配合 onnxruntime）：GOLDEN_DUMP=/tmp/g.pcm go test ./voice/vadsilero -run TestDumpGoldenAudio
func TestDumpGoldenAudio(t *testing.T) {
	path := os.Getenv("GOLDEN_DUMP")
	if path == "" {
		t.Skip("set GOLDEN_DUMP=<path> to dump golden audio")
	}
	pcm := goldenAudio()
	buf := make([]byte, len(pcm)*2)
	for i, s := range pcm {
		buf[i*2] = byte(uint16(s))
		buf[i*2+1] = byte(uint16(s) >> 8)
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s (%d samples)", path, len(pcm))
}
