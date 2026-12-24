// Package vadsilero 是 Silero VAD v5（16 kHz）的纯 Go 推理实现：无 CGO、无第三方
// 依赖、权重内嵌（model/silero_vad.bin，1.24 MB）。它是 voice 包的默认前端判据，
// 用来替换原有的 RMS 能量阈值（EnergyVAD）：稳态噪声上 0 帧误判、低音量语音不漏检。
//
// 推理路径照官方 ONNX（silero_vad_16k_op15.onnx）逐算子复刻：
//
//	输入 576 = 上一块结尾 64 样本（context）+ 当前 512 样本
//	→ 右侧 reflect pad 64 → 640
//	→ STFT Conv1d(258 通道, k=256, stride=128) → 4 个时间帧
//	→ 幅度谱 sqrt(real²+imag²) [129 × 4]
//	→ encoder 4 层 Conv1d+ReLU（stride 1/2/2/1，k=3，pad=1）→ [128 × 1]
//	→ LSTMCell(128)（门序 i,f,g,o）→ ReLU → Conv1d(128→1) → Sigmoid
//
// 与 github.com/zserge/govad 的两处差异（都是「对齐 ONNX 数值」）：
//  1. 有 context：每块 512 样本前面接上一块的结尾 64 样本（govad 没有，直接 512 补 64）；
//  2. 权重来自官方 fp32 ONNX（weights_gen.py 导出），而 govad 自带的 silero_vad.bin 是
//     另一份数值分布明显不同的权重（probability 系统性偏低、onset 慢 0–200 ms）。
//
// 实测与 onnxruntime CPU（同一模型）逐帧最大概率偏差 ~1e-5（黄金用例见 vad_test.go）；
// 单帧耗时 ~0.5 ms（32 ms 音频 → RTF ≈ 1.6%）。
//
// 代码基于 zserge/govad（MIT，见同目录 LICENSE）改写；权重来自 Silero VAD v5
// （snakers4/silero-vad，MIT），由 weights_gen.py 从官方 fp32 ONNX 导出。
package vadsilero

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"os"
)

//go:embed model/silero_vad.bin
var defaultWeights []byte

const (
	// SamplesPerFrame 是一次推理需要的采样点数（16 kHz 下 32 ms）。
	SamplesPerFrame = 512

	contextSize = 64
	nFFT        = 256
	hopSize     = 128
	padSize     = 64
	cutoff      = nFFT/2 + 1 // 129
	stftCh      = 2 * cutoff // 258
	hidden      = 128
)

// VAD 是 16 kHz 单声道语音活动检测器。Process 返回语音概率 [0,1]。
// 实例不是并发安全的：一个 goroutine 一个实例（或外部加锁）。
type VAD struct {
	// 模型权重（行主序扁平存放，布局见 NewFromReader）
	stftW   []float32 // [258 × 1 × 256]
	conv1W  []float32 // [128 × 129 × 3]
	conv1B  []float32 // [128]
	conv2W  []float32 // [64 × 128 × 3]
	conv2B  []float32 // [64]
	conv3W  []float32 // [64 × 64 × 3]
	conv3B  []float32 // [64]
	conv4W  []float32 // [128 × 64 × 3]
	conv4B  []float32 // [128]
	lstmWIH []float32 // [512 × 128]
	lstmWHH []float32 // [512 × 128]
	lstmBIH []float32 // [512]
	lstmBHH []float32 // [512]
	finalW  []float32 // [128]
	finalB  float32

	// LSTM 隐状态 / cell 状态，跨块累积。
	h [hidden]float32
	c [hidden]float32
	// ctx 是上一块结尾的 64 个样本（ONNX 的 context 输入）。
	ctx [contextSize]float32

	// 复用的中间缓冲（避免每帧分配）。
	in576  [SamplesPerFrame + contextSize]float32
	padded [SamplesPerFrame + contextSize + padSize]float32
	mag    []float32
}

// New 用内嵌权重创建检测器。
func New() *VAD {
	v, err := NewFromReader(bytes.NewReader(defaultWeights))
	if err != nil {
		// 内嵌权重长度是编译期常量，走到这里说明仓库里的 model/silero_vad.bin 被截断。
		panic("vadsilero: embedded model is corrupt: " + err.Error())
	}
	return v
}

// NewFromFile 从文件读取权重（格式同 NewFromReader）。
func NewFromFile(path string) (*VAD, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("vadsilero: open weights: %w", err)
	}
	defer f.Close()
	return NewFromReader(f)
}

// NewFromReader 读取一段连续的小端 float32 权重（weights_gen.py 导出的格式）。
func NewFromReader(r io.Reader) (*VAD, error) {
	v := &VAD{}
	var err error
	if v.stftW, err = readF32(r, 258*1*256); err != nil {
		return nil, fmt.Errorf("stftW: %w", err)
	}
	if v.conv1W, err = readF32(r, 128*129*3); err != nil {
		return nil, fmt.Errorf("conv1W: %w", err)
	}
	if v.conv1B, err = readF32(r, 128); err != nil {
		return nil, fmt.Errorf("conv1B: %w", err)
	}
	if v.conv2W, err = readF32(r, 64*128*3); err != nil {
		return nil, fmt.Errorf("conv2W: %w", err)
	}
	if v.conv2B, err = readF32(r, 64); err != nil {
		return nil, fmt.Errorf("conv2B: %w", err)
	}
	if v.conv3W, err = readF32(r, 64*64*3); err != nil {
		return nil, fmt.Errorf("conv3W: %w", err)
	}
	if v.conv3B, err = readF32(r, 64); err != nil {
		return nil, fmt.Errorf("conv3B: %w", err)
	}
	if v.conv4W, err = readF32(r, 128*64*3); err != nil {
		return nil, fmt.Errorf("conv4W: %w", err)
	}
	if v.conv4B, err = readF32(r, 128); err != nil {
		return nil, fmt.Errorf("conv4B: %w", err)
	}
	if v.lstmWIH, err = readF32(r, 512*128); err != nil {
		return nil, fmt.Errorf("lstmWIH: %w", err)
	}
	if v.lstmWHH, err = readF32(r, 512*128); err != nil {
		return nil, fmt.Errorf("lstmWHH: %w", err)
	}
	if v.lstmBIH, err = readF32(r, 512); err != nil {
		return nil, fmt.Errorf("lstmBIH: %w", err)
	}
	if v.lstmBHH, err = readF32(r, 512); err != nil {
		return nil, fmt.Errorf("lstmBHH: %w", err)
	}
	if v.finalW, err = readF32(r, 128); err != nil {
		return nil, fmt.Errorf("finalW: %w", err)
	}
	fb, err := readF32(r, 1)
	if err != nil {
		return nil, fmt.Errorf("finalB: %w", err)
	}
	v.finalB = fb[0]
	v.mag = make([]float32, cutoff*4)
	return v, nil
}

// Reset 清空 LSTM 状态与 context：下一块当作一段新音频的开头（新的一轮录音）。
func (v *VAD) Reset() {
	v.h = [hidden]float32{}
	v.c = [hidden]float32{}
	v.ctx = [contextSize]float32{}
}

// Process 对恰好 SamplesPerFrame(512) 个 [-1,1] 的 16 kHz 样本做一次推理，
// 返回语音概率。块必须按时间顺序喂；跨块状态（LSTM + context）自动维护。
func (v *VAD) Process(samples []float32) float32 {
	if len(samples) != SamplesPerFrame {
		panic(fmt.Sprintf("vadsilero: expected %d samples, got %d", SamplesPerFrame, len(samples)))
	}

	// 1. input = [ctx(64) | samples(512)]，右侧 reflect pad 64 → 640。
	copy(v.in576[:contextSize], v.ctx[:])
	copy(v.in576[contextSize:], samples)
	copy(v.ctx[:], samples[SamplesPerFrame-contextSize:])
	n := len(v.in576)
	copy(v.padded[:n], v.in576[:])
	for i := 0; i < padSize; i++ {
		v.padded[n+i] = v.in576[n-2-i]
	}

	// 2. STFT Conv1d：[1 × 640] → [258 × 4]（stride 128）。
	const stftTime = 4
	stftOut := conv1d(v.padded[:], 1, n+padSize, v.stftW, stftCh, nFFT, nil, hopSize, 0)

	// 3. 幅度谱：[258 × 4] → [129 × 4]。
	for i := 0; i < cutoff; i++ {
		for t := 0; t < stftTime; t++ {
			re := stftOut[i*stftTime+t]
			im := stftOut[(cutoff+i)*stftTime+t]
			v.mag[i*stftTime+t] = float32(math.Sqrt(float64(re*re + im*im)))
		}
	}

	// 4. Encoder：[129 × 4] → [128 × 4] → [64 × 2] → [64 × 1] → [128 × 1]。
	c1 := conv1d(v.mag, cutoff, stftTime, v.conv1W, 128, 3, v.conv1B, 1, 1)
	reluInPlace(c1)
	c2 := conv1d(c1, 128, stftTime, v.conv2W, 64, 3, v.conv2B, 2, 1)
	reluInPlace(c2)
	c3 := conv1d(c2, 64, 2, v.conv3W, 64, 3, v.conv3B, 2, 1)
	reluInPlace(c3)
	c4 := conv1d(c3, 64, 1, v.conv4W, 128, 3, v.conv4B, 1, 1)
	reluInPlace(c4)

	// 5. LSTMCell（输入是 c4[:, 0]）。
	v.lstmCell(c4[:hidden])

	// 6. 输出头：ReLU(h) → 线性(128→1) → Sigmoid。
	var logit float32
	for i := 0; i < hidden; i++ {
		hi := v.h[i]
		if hi < 0 {
			hi = 0
		}
		logit += hi * v.finalW[i]
	}
	logit += v.finalB
	return sigmoidf(logit)
}

// --- 内部算子 ---

// conv1d 做 1-D 卷积（行主序扁平）。
//
//	input:  [inCh × inLen]
//	weight: [outCh × inCh × k]
//	bias:   [outCh] 或 nil
//
// 返回 [outCh × outLen]，outLen = (inLen + 2·padding − k) / stride + 1。
func conv1d(input []float32, inCh, inLen int, weight []float32, outCh, k int, bias []float32, stride, padding int) []float32 {
	outLen := (inLen+2*padding-k)/stride + 1
	out := make([]float32, outCh*outLen)
	for oc := 0; oc < outCh; oc++ {
		var b float32
		if bias != nil {
			b = bias[oc]
		}
		for t := 0; t < outLen; t++ {
			sum := b
			startPos := t*stride - padding
			for ic := 0; ic < inCh; ic++ {
				wBase := oc*inCh*k + ic*k
				iBase := ic * inLen
				for ki := 0; ki < k; ki++ {
					pos := startPos + ki
					if pos >= 0 && pos < inLen {
						sum += weight[wBase+ki] * input[iBase+pos]
					}
				}
			}
			out[oc*outLen+t] = sum
		}
	}
	return out
}

func reluInPlace(x []float32) {
	for i := range x {
		if x[i] < 0 {
			x[i] = 0
		}
	}
}

// lstmCell 更新 v.h / v.c（门序 i, f, g, o；bias = BIH + BHH）。
func (v *VAD) lstmCell(x []float32) {
	var gates [4 * hidden]float32
	for j := 0; j < 4*hidden; j++ {
		sum := v.lstmBIH[j] + v.lstmBHH[j]
		base := j * hidden
		for k := 0; k < hidden; k++ {
			sum += x[k]*v.lstmWIH[base+k] + v.h[k]*v.lstmWHH[base+k]
		}
		gates[j] = sum
	}
	for i := 0; i < hidden; i++ {
		ig := sigmoidf(gates[i])
		fg := sigmoidf(gates[hidden+i])
		gg := tanhf(gates[2*hidden+i])
		og := sigmoidf(gates[3*hidden+i])
		v.c[i] = fg*v.c[i] + ig*gg
		v.h[i] = og * tanhf(v.c[i])
	}
}

func sigmoidf(x float32) float32 {
	return 1.0 / (1.0 + float32(math.Exp(float64(-x))))
}

func tanhf(x float32) float32 {
	return float32(math.Tanh(float64(x)))
}

func readF32(r io.Reader, n int) ([]float32, error) {
	buf := make([]byte, n*4)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	out := make([]float32, n)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(buf[i*4:]))
	}
	return out, nil
}
