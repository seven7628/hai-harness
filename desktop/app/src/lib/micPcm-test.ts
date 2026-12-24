// 话筒增量转写的音频口径单测：钉住「什么时候发增量」「PCM/WAV 头对不对」。
// 这两处错了不会抛异常 —— 只会变成「说了半天输入框里没字」或「端点回 400」。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  MIC_PARTIAL_INTERVAL_CLOUD_MS,
  MIC_PARTIAL_INTERVAL_LOCAL_MS,
  MIC_PARTIAL_MIN_MS,
  MIC_SAMPLE_RATE,
  concatInt16,
  downmixToInt16,
  int16Bytes,
  pcm16ToWav,
  shouldSendMicPartial,
} from './micPcm'

test('48k → 16k 降采样：长度按 ratio 缩，幅度不削顶', () => {
  const input = new Float32Array(4800).fill(0.5)
  const out = downmixToInt16(input, 3)
  assert.equal(out.length, 1600)
  // 0.5 * 0x7fff ≈ 16383
  assert.ok(Math.abs(out[0] - 16383) <= 1, `got ${out[0]}`)
})

test('负半周用 0x8000 对称，±1 不溢出', () => {
  const out = downmixToInt16(new Float32Array([-1, 1]), 1)
  assert.equal(out[0], -32768)
  assert.equal(out[1], 32767)
})

test('ratio < 1（采样率低于 16k）不会产生空数组', () => {
  const out = downmixToInt16(new Float32Array([0.1, 0.2]), 0.5)
  assert.ok(out.length >= 1)
})

test('拼接累计音频：按总长对齐，缺的不补脏数据', () => {
  const out = concatInt16([new Int16Array([1, 2]), new Int16Array([3])], 3)
  assert.deepEqual(Array.from(out), [1, 2, 3])
})

test('WAV 头：RIFF/WAVE/fmt/data + 16k 单声道 16bit 字节率', () => {
  const pcm = int16Bytes(new Int16Array([0, 1, -1, 2]))
  const blob = pcm16ToWav(pcm, MIC_SAMPLE_RATE)
  assert.equal(blob.type, 'audio/wav')
  assert.equal(blob.size, 44 + pcm.byteLength)
  return blob.arrayBuffer().then((buf) => {
    const v = new DataView(buf)
    const str = (off: number, n: number): string => {
      let s = ''
      for (let i = 0; i < n; i++) s += String.fromCharCode(v.getUint8(off + i))
      return s
    }
    assert.equal(str(0, 4), 'RIFF')
    assert.equal(str(8, 4), 'WAVE')
    assert.equal(str(12, 4), 'fmt ')
    assert.equal(v.getUint16(20, true), 1) // PCM
    assert.equal(v.getUint16(22, true), 1) // mono
    assert.equal(v.getUint32(24, true), 16000)
    assert.equal(v.getUint32(28, true), 16000 * 2)
    assert.equal(v.getUint16(34, true), 16)
    assert.equal(str(36, 4), 'data')
    assert.equal(v.getUint32(40, true), pcm.byteLength)
    assert.equal(v.getUint32(4, true), 36 + pcm.byteLength)
  })
})

test('增量转写闸门：太短不发、间隔没到不发、有在途不发', () => {
  const minSamples = Math.ceil((MIC_PARTIAL_MIN_MS * MIC_SAMPLE_RATE) / 1000)
  const I = MIC_PARTIAL_INTERVAL_LOCAL_MS
  // 刚开口：不够最短音频
  assert.equal(shouldSendMicPartial({ totalSamples: minSamples - 1, lastAt: 0, inFlight: false, now: 1000, intervalMs: I }), false)
  // 够长了、还没发过 → 发
  assert.equal(shouldSendMicPartial({ totalSamples: minSamples, lastAt: 0, inFlight: false, now: 1000, intervalMs: I }), true)
  // 间隔没到
  assert.equal(
    shouldSendMicPartial({ totalSamples: minSamples * 3, lastAt: 1000, inFlight: false, now: 1000 + I - 1, intervalMs: I }),
    false,
  )
  // 间隔到了 → 发
  assert.equal(
    shouldSendMicPartial({ totalSamples: minSamples * 3, lastAt: 1000, inFlight: false, now: 1000 + I, intervalMs: I }),
    true,
  )
  // 上一发还在途：再长也不叠请求（本地 ASR 串行，并发只会更慢）
  assert.equal(
    shouldSendMicPartial({ totalSamples: minSamples * 10, lastAt: 1000, inFlight: true, now: 99_999, intervalMs: I }),
    false,
  )
})

test('本地的节流间隔比云端短（本土重传不花钱、要更跟手）', () => {
  assert.ok(MIC_PARTIAL_INTERVAL_LOCAL_MS < MIC_PARTIAL_INTERVAL_CLOUD_MS)
  // 本地间隔下，0.45s 音频之后每 0.35s 就能再发一发 → 每秒近 3 次刷新
  const minSamples = Math.ceil((MIC_PARTIAL_MIN_MS * MIC_SAMPLE_RATE) / 1000)
  assert.equal(
    shouldSendMicPartial({ totalSamples: minSamples * 2, lastAt: 0, inFlight: false, now: 1, intervalMs: MIC_PARTIAL_INTERVAL_LOCAL_MS }),
    true,
  )
  assert.equal(
    shouldSendMicPartial({ totalSamples: minSamples * 2, lastAt: 0, inFlight: false, now: 1, intervalMs: MIC_PARTIAL_INTERVAL_CLOUD_MS }),
    true,
  )
})
