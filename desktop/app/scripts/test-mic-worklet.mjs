// 实时语音采集 worklet（src/voice/micCaptureWorklet.js）的纯 Node 回归：
// 用 vm 把生产文件跑在假的 AudioWorkletGlobalScope 里，喂合成音频检查
//   · 48k / 44.1k → 16k 的输出帧长（320=20ms）与帧数；
//   · 带内正弦（440Hz/1kHz）通过后频率不变、幅度合理；
//   · 带外高频（12kHz）被抗混叠低通压下去（不能折回 4kHz 混叠）。
// 用法：npm run test:mic-worklet
import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import vm from 'node:vm'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const src = readFileSync(`${__dirname}/../src/voice/micCaptureWorklet.js`, 'utf8')

function loadProcessor(inputRate) {
  let registered = null
  let messages = []
  class AudioWorkletProcessor {
    constructor() {
      this.port = { postMessage: (msg) => messages.push(msg) }
    }
  }
  const sandbox = {
    AudioWorkletProcessor,
    registerProcessor: (name, cls) => {
      if (name !== 'mic-capture') throw new Error(`unexpected processor name ${name}`)
      registered = cls
    },
    sampleRate: inputRate,
    Math,
    Float32Array,
    Int16Array,
  }
  vm.runInNewContext(src, sandbox, { filename: 'micCaptureWorklet.js' })
  assert.ok(registered, 'worklet must registerProcessor("mic-capture")')
  return {
    proc: new registered({ processorOptions: { targetRate: 16000, frameSamples: 320 } }),
    messages: () => messages,
  }
}

function feedTone(proc, inputRate, freqHz, seconds, amp = 0.5) {
  const total = Math.round(inputRate * seconds)
  const block = 128
  let n = 0
  while (n < total) {
    const len = Math.min(block, total - n)
    const buf = new Float32Array(len)
    for (let i = 0; i < len; i++) buf[i] = amp * Math.sin((2 * Math.PI * freqHz * (n + i)) / inputRate)
    proc.process([[buf]])
    n += len
  }
}

function flatten(messages) {
  const frames = messages()
  for (const f of frames) {
    assert.ok(f instanceof Int16Array, 'posted message must be Int16Array')
    assert.equal(f.length, 320, 'frame must be 20ms @16k = 320 samples')
  }
  const out = new Int16Array(frames.length * 320)
  frames.forEach((f, i) => out.set(f, i * 320))
  return out
}

function rms(samples) {
  let sum = 0
  for (let i = 0; i < samples.length; i++) {
    const v = samples[i] / 32768
    sum += v * v
  }
  return Math.sqrt(sum / Math.max(1, samples.length))
}

function zeroCrossings(samples) {
  let c = 0
  for (let i = 1; i < samples.length; i++) {
    if ((samples[i - 1] < 0 && samples[i] >= 0) || (samples[i - 1] >= 0 && samples[i] < 0)) c++
  }
  return c
}

test('48k → 16k：帧长 320、帧数≈时长×50、幅度/频率保持', () => {
  const { proc, messages } = loadProcessor(48000)
  feedTone(proc, 48000, 440, 0.5)
  const out = flatten(messages)
  const frames = messages().length
  assert.ok(frames >= 24 && frames <= 25, `frames=${frames}`)
  const r = rms(out)
  assert.ok(r > 0.25 && r < 0.45, `rms=${r}`)
  // 440Hz × ~0.48s ≈ 211 周期 ≈ 422 次过零
  const zc = zeroCrossings(out)
  assert.ok(zc > 390 && zc < 450, `zero crossings=${zc}`)
})

test('48k → 16k：12kHz 带外音被抗混叠低通压下去（不折回 4kHz）', () => {
  const { proc, messages } = loadProcessor(48000)
  feedTone(proc, 48000, 12000, 0.5)
  const out = flatten(messages)
  const alias = rms(out)
  assert.ok(alias < 0.03, `12kHz alias rms=${alias} (should be ≥24dB down)`)
})

test('44.1k → 16k 分数比率：频率不失真、帧数合理', () => {
  const { proc, messages } = loadProcessor(44100)
  feedTone(proc, 44100, 1000, 0.5)
  const out = flatten(messages)
  const frames = messages().length
  assert.ok(frames >= 23 && frames <= 25, `frames=${frames}`)
  // 1kHz × ~0.48s ≈ 480 周期 ≈ 960 次过零
  const zc = zeroCrossings(out)
  assert.ok(zc > 900 && zc < 1020, `zero crossings=${zc}`)
  const r = rms(out)
  assert.ok(r > 0.25 && r < 0.45, `rms=${r}`)
})
