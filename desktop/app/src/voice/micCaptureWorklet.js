// micCaptureWorklet.js — 实时语音的麦克风采集（AudioWorklet，跑在音频线程）。
//
// 为什么不用 ScriptProcessorNode：它的 onaudioprocess 回调在主线程，主线程一忙
// （渲染气泡、解码 TTS 音频帧、React 更新）就会丢输入缓冲 —— 实时语音的最终文本
// 正是从这路 PCM 出来的，丢样/抖动听起来就是「同一模型，实时语音的 ASR 不如对话框
// 话筒」；对话框话筒的最终文本来自 MediaRecorder（音频线程），不受主线程卡顿影响。
// 所以这里把「采集 + 抗混叠降采样 + 切 20ms Int16 帧」都放进音频线程，主线程只收
// 已经切好的 16k 单声道帧。
//
// 重采样：流式多相 windowed-sinc 低通（32 抽头，截止 0.45×16000Hz）+ 分数相位
// 跨渲染量子连续。旧的盒子平均（2048 块各自 boxcar）在 8kHz 以上衰减不够，混叠
// 会把高频噪声折回语音带；且每块相位重置会在块边界留下不连续。
//
// 协议：port.postMessage(Int16Array(320)) —— 20ms @16k，主线程原样塞进 WS 帧。

const TAPS = 16 // 每侧抽头数；滤波器总长 2*TAPS
const PHASES = 128 // 分数相位量化

class MicCaptureProcessor extends AudioWorkletProcessor {
  constructor(options) {
    super()
    const opts = (options && options.processorOptions) || {}
    this.targetRate = opts.targetRate || 16000
    this.frameSamples = opts.frameSamples || 320
    this.inRate = sampleRate
    this.ratio = this.inRate / this.targetRate

    // 多相系数表：cutoff = 0.45 * targetRate（对输入采样率归一化），Blackman 窗 sinc。
    const fc = (0.45 * this.targetRate) / this.inRate
    const tapCount = 2 * TAPS
    this.table = new Float32Array(PHASES * tapCount)
    for (let p = 0; p < PHASES; p++) {
      const frac = p / PHASES
      const off = p * tapCount
      let sum = 0
      for (let j = 0; j < tapCount; j++) {
        const d = j - (TAPS - 1) - frac
        const u = 2 * fc * d
        const sinc = Math.abs(u) < 1e-9 ? 1 : Math.sin(Math.PI * u) / (Math.PI * u)
        const x = (j + frac) / (tapCount - 1)
        const win = 0.42 - 0.5 * Math.cos(2 * Math.PI * x) + 0.08 * Math.cos(4 * Math.PI * x)
        const h = 2 * fc * sinc * win
        this.table[off + j] = h
        sum += h
      }
      if (sum !== 0) {
        for (let j = 0; j < tapCount; j++) this.table[off + j] /= sum
      }
    }

    this.hist = new Float32Array(0)
    // pos 是下一个输出样本在 hist 坐标系里的浮点输入样本位置。
    // 初始放在 TAPS：先攒够滤波器需要的左侧历史（前 TAPS 个输入样本相当于预热）。
    this.pos = TAPS
    this.out = new Int16Array(this.frameSamples)
    this.outLen = 0
  }

  process(inputs) {
    const input = inputs[0] && inputs[0][0]
    if (!input || input.length === 0) return true

    const prev = this.hist
    const hist = new Float32Array(prev.length + input.length)
    hist.set(prev, 0)
    hist.set(input, prev.length)
    this.hist = hist
    const n = hist.length

    const tapCount = 2 * TAPS
    const table = this.table
    while (this.pos - (TAPS - 1) >= 0 && Math.floor(this.pos) + TAPS < n) {
      const i0 = Math.floor(this.pos)
      const frac = this.pos - i0
      let p = Math.round(frac * PHASES)
      if (p >= PHASES) p = PHASES - 1
      const off = p * tapCount
      const base = i0 - (TAPS - 1)
      let acc = 0
      for (let j = 0; j < tapCount; j++) acc += hist[base + j] * table[off + j]
      const c = acc < -1 ? -1 : acc > 1 ? 1 : acc
      this.out[this.outLen++] = c < 0 ? c * 0x8000 : c * 0x7fff
      if (this.outLen === this.frameSamples) {
        const frame = this.out
        // 主线程收 Int16Array（20ms @16k）；转移所有权避免拷贝。
        this.port.postMessage(frame, [frame.buffer])
        this.out = new Int16Array(this.frameSamples)
        this.outLen = 0
      }
      this.pos += this.ratio
    }

    // 丢掉滤波器已不再需要的左侧历史（保留 floor(pos)-(TAPS-1) 之后的部分）。
    const keepFrom = Math.max(0, Math.floor(this.pos) - (TAPS - 1))
    if (keepFrom > 0) {
      this.hist = hist.slice(keepFrom)
      this.pos -= keepFrom
    }
    return true
  }
}

registerProcessor('mic-capture', MicCaptureProcessor)
