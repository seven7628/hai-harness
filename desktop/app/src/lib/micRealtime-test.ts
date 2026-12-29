// 话筒真流式辅助函数单测（node --test；esbuild 打包，见 package.json test:mic-realtime）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

import {
  MIC_REALTIME_SAMPLE_RATE,
  MicRealtimeSession,
  WS_OPEN,
  base64OfBytes,
  micRealtimeUrl,
  type RealtimeSocketLike,
} from './micRealtime'

test('micRealtimeUrl: http/https/ws 基址都归一成 /v1/realtime', () => {
  const stt = { base_url: 'http://127.0.0.1:8000', realtime_model: 'x-asr-zh-en-480ms' }
  assert.equal(
    micRealtimeUrl(stt, true),
    'ws://127.0.0.1:8000/v1/realtime?model=x-asr-zh-en-480ms',
  )
  assert.equal(
    micRealtimeUrl({ base_url: 'http://127.0.0.1:8000/v1', realtime_model: 'rt' }, true),
    'ws://127.0.0.1:8000/v1/realtime?model=rt',
  )
  assert.equal(
    micRealtimeUrl({ base_url: 'https://stt.local', realtime_model: 'rt' }, true),
    'wss://stt.local/v1/realtime?model=rt',
  )
})

test('micRealtimeUrl: realtime_base_url 优先于 base_url（本机 X-ASR sidecar :8001）', () => {
  assert.equal(
    micRealtimeUrl({ base_url: 'http://127.0.0.1:8000', realtime_base_url: 'http://127.0.0.1:8001', realtime_model: 'x-asr-zh-en-480ms' }, true),
    'ws://127.0.0.1:8001/v1/realtime?model=x-asr-zh-en-480ms',
  )
  // 显式写了但非法 → null（不静默回落 base_url，与 Go OpenRealtime 同口径）。
  assert.equal(
    micRealtimeUrl({ base_url: 'http://127.0.0.1:8000', realtime_base_url: 'not a url', realtime_model: 'rt' }, true),
    null,
  )
  // 空串 = 没写，回落 base_url。
  assert.equal(
    micRealtimeUrl({ base_url: 'http://127.0.0.1:8000', realtime_base_url: '  ', realtime_model: 'rt' }, true),
    'ws://127.0.0.1:8000/v1/realtime?model=rt',
  )
})

test('micRealtimeUrl: 非本机 / 没配流式模型 / 地址非法 → null（不启用）', () => {
  assert.equal(micRealtimeUrl({ base_url: 'http://127.0.0.1:8000', realtime_model: 'rt' }, false), null)
  assert.equal(micRealtimeUrl({ base_url: 'http://127.0.0.1:8000' }, true), null)
  assert.equal(micRealtimeUrl({ base_url: 'http://127.0.0.1:8000', realtime_model: '  ' }, true), null)
  assert.equal(micRealtimeUrl({ base_url: 'not a url', realtime_model: 'rt' }, true), null)
  assert.equal(micRealtimeUrl({ base_url: 'ftp://x', realtime_model: 'rt' }, true), null)
})

test('base64OfBytes 与 Buffer 一致（含跨分块长度）', () => {
  const small = new Uint8Array([0, 1, 2, 250, 255])
  assert.equal(base64OfBytes(small), Buffer.from(small).toString('base64'))
  const big = new Uint8Array(70000)
  for (let i = 0; i < big.length; i++) big[i] = i % 251
  assert.equal(base64OfBytes(big), Buffer.from(big).toString('base64'))
})

class FakeSocket implements RealtimeSocketLike {
  readyState = 0
  onopen: ((ev: unknown) => void) | null = null
  onmessage: ((ev: { data: unknown }) => void) | null = null
  onerror: ((ev: unknown) => void) | null = null
  onclose: ((ev: unknown) => void) | null = null
  sent: string[] = []
  closed = false
  send(data: string): void {
    this.sent.push(data)
  }
  close(): void {
    this.closed = true
  }
  open(): void {
    this.readyState = WS_OPEN
    this.onopen?.({})
  }
  emit(obj: unknown): void {
    this.onmessage?.({ data: JSON.stringify(obj) })
  }
  drop(): void {
    this.readyState = 3
    this.onclose?.({})
  }
}

test('MicRealtimeSession: 建连期间缓冲 → open 后先 session.update 再按序补发 → delta 累计 append-only', () => {
  let sock!: FakeSocket
  const texts: string[] = []
  const fails: string[] = []
  const sess = new MicRealtimeSession('ws://x/v1/realtime?model=rt', {
    onText: (t) => texts.push(t),
    onFail: (r) => fails.push(r),
  }, () => {
    sock = new FakeSocket()
    return sock
  })
  // 建连中：两帧先缓冲，不直接 send
  sess.sendPcm(new Uint8Array([1, 2]))
  sess.sendPcm(new Uint8Array([3, 4]))
  assert.equal(sock.sent.length, 0)

  sock.open()
  const msgs = sock.sent.map((s) => JSON.parse(s))
  assert.equal(msgs.length, 3)
  assert.equal(msgs[0].type, 'session.update')
  assert.equal(msgs[0].session.audio.input.format.rate, MIC_REALTIME_SAMPLE_RATE)
  assert.equal(msgs[0].session.audio.input.turn_detection, null)
  assert.equal(msgs[1].type, 'input_audio_buffer.append')
  assert.equal(Buffer.from(msgs[1].audio, 'base64').toString('hex'), '0102')
  assert.equal(Buffer.from(msgs[2].audio, 'base64').toString('hex'), '0304')

  // 就绪后直接发送
  sess.sendPcm(new Uint8Array([5, 6]))
  assert.equal(sock.sent.length, 4)

  // delta 是 token 增量：累计 + 去空白；重复/空白不回调
  sock.emit({ type: 'conversation.item.input_audio_transcription.delta', delta: '你' })
  sock.emit({ type: 'conversation.item.input_audio_transcription.delta', delta: '好' })
  sock.emit({ type: 'conversation.item.input_audio_transcription.delta', delta: ' ' })
  sock.emit({ type: 'item.added' })
  assert.deepEqual(texts, ['你', '你好'])
  assert.deepEqual(fails, [])

  sess.close()
  assert.equal(sock.closed, true)
  // close 之后不再回调
  sock.emit({ type: 'conversation.item.input_audio_transcription.delta', delta: '!' })
  sock.emit({ type: 'error', error: { message: 'late' } })
  assert.deepEqual(texts, ['你', '你好'])
  assert.deepEqual(fails, [])
})

test('MicRealtimeSession: 服务端 error / 断开只回调一次 onFail，之后不再发帧/回调', () => {
  let sock!: FakeSocket
  const texts: string[] = []
  const fails: string[] = []
  const sess = new MicRealtimeSession('ws://x', {
    onText: (t) => texts.push(t),
    onFail: (r) => fails.push(r),
  }, () => {
    sock = new FakeSocket()
    return sock
  })
  sock.open()
  sock.emit({ type: 'error', error: { message: "model 'qwen3' does not support streaming" } })
  assert.equal(fails.length, 1)
  assert.match(fails[0], /does not support streaming/)
  sock.drop()
  sock.emit({ type: 'conversation.item.input_audio_transcription.delta', delta: 'x' })
  const sentBefore = sock.sent.length
  sess.sendPcm(new Uint8Array([1, 2]))
  assert.equal(sock.sent.length, sentBefore, 'failed session must not send')
  assert.deepEqual(texts, [])
  assert.equal(fails.length, 1)
})

test('MicRealtimeSession: 连接失败（error 事件）也走 onFail；closed 后 onclose 不报错', () => {
  let sock!: FakeSocket
  const fails: string[] = []
  const sess = new MicRealtimeSession('ws://x', {
    onText: () => undefined,
    onFail: (r) => fails.push(r),
  }, () => {
    sock = new FakeSocket()
    return sock
  })
  sock.onerror?.({})
  assert.equal(fails.length, 1)
  const sess2 = new MicRealtimeSession('ws://x', {
    onText: () => undefined,
    onFail: (r) => fails.push(r),
  }, () => {
    sock = new FakeSocket()
    return sock
  })
  sess2.close()
  sock.drop()
  assert.equal(fails.length, 1, 'close() 之后的断开不算失败')
  sess.close()
})


const sleep = (ms: number) => new Promise((r) => setTimeout(r, ms))

test('MicRealtimeSession: 真实 /v1/realtime 服务（VOICE_LIVE_TEST=1 才跑）', async (t) => {
  if (process.env.VOICE_LIVE_TEST !== '1') {
    t.skip('set VOICE_LIVE_TEST=1 (needs mlx_audio.server + streaming model)')
    return
  }
  const model = process.env.MLX_AUDIO_REALTIME_MODEL ?? ''
  const wavPath = process.env.MLX_AUDIO_LIVE_WAV ?? ''
  if (!model || !wavPath) {
    t.skip('set MLX_AUDIO_REALTIME_MODEL and MLX_AUDIO_LIVE_WAV')
    return
  }
  const base = process.env.MLX_AUDIO_REALTIME_BASE_URL || process.env.MLX_AUDIO_BASE_URL || 'http://127.0.0.1:8000'
  const url = micRealtimeUrl({ base_url: process.env.MLX_AUDIO_BASE_URL || 'http://127.0.0.1:8000', realtime_base_url: base, realtime_model: model }, true)
  assert.ok(url, 'micRealtimeUrl must produce a ws url')

  // 读 16k 单声道 s16le wav（data chunk）
  const wav = readFileSync(wavPath)
  const dataIdx = wav.indexOf(Buffer.from('data'))
  assert.ok(dataIdx > 0, 'wav must have a data chunk')
  const pcm = wav.subarray(dataIdx + 8, dataIdx + 8 + wav.readUInt32LE(dataIdx + 4))

  const texts: string[] = []
  const fails: string[] = []
  const sess = new MicRealtimeSession(url, {
    onText: (text) => texts.push(text),
    onFail: (reason) => fails.push(reason),
  })
  const frame = (MIC_REALTIME_SAMPLE_RATE * 2 * 20) / 1000
  const started = Date.now()
  let firstAt = 0
  for (let off = 0; off < pcm.length; off += frame) {
    sess.sendPcm(new Uint8Array(pcm.subarray(off, Math.min(off + frame, pcm.length))))
    await sleep(20)
    if (!firstAt && texts.length > 0) firstAt = Date.now() - started
  }
  const audioMs = (pcm.length / 2 / MIC_REALTIME_SAMPLE_RATE) * 1000
  const deadline = Date.now() + 2500
  while (texts.length === 0 && Date.now() < deadline) await sleep(20)
  sess.close()

  assert.deepEqual(fails, [], 'session must not fail')
  assert.ok(texts.length >= 2, `want >=2 append-only partials, got ${JSON.stringify(texts)}`)
  for (let i = 1; i < texts.length; i++) {
    assert.ok(texts[i].startsWith(texts[i - 1]), `not append-only: ${texts[i - 1]} -> ${texts[i]}`)
    assert.ok(texts[i].length > texts[i - 1].length, 'partial must grow')
  }
  assert.ok(firstAt > 0 && firstAt < audioMs + 500, `first text at ${firstAt}ms (audio ${audioMs}ms)`)
  assert.ok(texts[texts.length - 1].length >= 4, `last text too short: ${texts[texts.length - 1]}`)
  console.log(`  live: audio=${Math.round(audioMs)}ms first_text=${firstAt}ms partials=${texts.length} last=${JSON.stringify(texts[texts.length - 1])}`)
})
