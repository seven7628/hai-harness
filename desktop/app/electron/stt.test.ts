// stt.test.ts — 话筒转写请求规划单测（node:test，纯 Node 不启动 Electron）。
// 覆盖两条端点：本机 mlx_audio（无密钥 + response_format=json）与云端 OpenAI 兼容（必须带 key）。
import { test } from 'node:test'
import assert from 'node:assert/strict'
import { buildSttBody, isLocalSttVendor, isLoopbackBaseUrl, planSttTranscription, sttAudioExt, sttEndpointRoot, sttIsLocalService } from './stt'
import * as renderer from '../src/lib/sttConfig'

test('本机 mlx_audio：无 api_key 也能规划，且显式带 response_format=json', () => {
  const r = planSttTranscription({
    enabled: true,
    vendor: 'mlx_audio',
    base_url: 'http://127.0.0.1:8000/',
    model: '/Users/x/models/Qwen3-ASR-0.6B-8bit',
  })
  assert.equal(r.ok, true)
  if (!r.ok) return
  assert.equal(r.plan.local, true)
  // 本机服务只挂 /v1 前缀路由（/audio/transcriptions 实测 404）→ 根补 /v1
  assert.equal(r.plan.url, 'http://127.0.0.1:8000/v1/audio/transcriptions')
  assert.deepEqual(r.plan.headers, {})
  assert.deepEqual(r.plan.fields, [
    ['model', '/Users/x/models/Qwen3-ASR-0.6B-8bit'],
    ['response_format', 'json'],
  ])
})

test('本机 provider 别名归一（mlx / mlx-audio / local_mlx / 大小写）', () => {
  for (const v of ['mlx', 'mlx-audio', 'mlx_audio', 'local_mlx', 'MLX_AUDIO']) {
    assert.equal(isLocalSttVendor(v), true, v)
    assert.equal(planSttTranscription({ vendor: v, base_url: 'http://127.0.0.1:8000', model: 'm' }).ok, true)
  }
  assert.equal(isLocalSttVendor('openai'), false)
  assert.equal(isLocalSttVendor(undefined), false)
})

test('云端端点：缺 api_key 报错；齐全则带 Authorization 且不带 response_format', () => {
  const missing = planSttTranscription({ enabled: true, base_url: 'https://api.openai.com/v1', model: 'whisper-1' })
  assert.equal(missing.ok, false)
  if (!missing.ok) assert.match(missing.error, /API Key/)
  const ok = planSttTranscription({
    enabled: true,
    vendor: 'openai',
    base_url: 'https://api.openai.com/v1',
    model: 'whisper-1',
    api_key: 'sk-test',
  })
  assert.equal(ok.ok, true)
  if (!ok.ok) return
  assert.equal(ok.plan.local, false)
  assert.deepEqual(ok.plan.headers, { Authorization: 'Bearer sk-test' })
  assert.deepEqual(ok.plan.fields, [['model', 'whisper-1']])
  assert.equal(ok.plan.url, 'https://api.openai.com/v1/audio/transcriptions')
})

test('缺 base_url 或 model 一律报「未配置」（不回落任何默认端点）', () => {
  assert.equal(planSttTranscription(undefined).ok, false)
  assert.equal(planSttTranscription({ vendor: 'mlx_audio', base_url: '', model: 'm' }).ok, false)
  assert.equal(planSttTranscription({ vendor: 'mlx_audio', base_url: 'http://127.0.0.1:8000', model: ' ' }).ok, false)
  // 本机 provider 也不许悄悄缺 model（服务端要求模型目录）
  const noModel = planSttTranscription({ vendor: 'mlx_audio', base_url: 'http://127.0.0.1:8000' })
  assert.equal(noModel.ok, false)
})

test('本机端点根：裸 host 补 /v1，已有路径原样保留；云端不动', () => {
  assert.equal(sttEndpointRoot('http://127.0.0.1:8000', true), 'http://127.0.0.1:8000/v1')
  assert.equal(sttEndpointRoot('http://127.0.0.1:8000/', true), 'http://127.0.0.1:8000/v1')
  assert.equal(sttEndpointRoot('http://127.0.0.1:8000/v1', true), 'http://127.0.0.1:8000/v1')
  assert.equal(sttEndpointRoot('http://127.0.0.1:8000/proxy/v1', true), 'http://127.0.0.1:8000/proxy/v1')
  assert.equal(sttEndpointRoot('https://api.openai.com/v1', false), 'https://api.openai.com/v1')
  const local = planSttTranscription({ vendor: 'mlx_audio', base_url: 'http://127.0.0.1:8000', model: 'm' })
  assert.equal(local.ok, true)
  if (local.ok) assert.equal(local.plan.url, 'http://127.0.0.1:8000/v1/audio/transcriptions')
})

test('录音扩展名由 MIME 推断', () => {
  assert.equal(sttAudioExt('audio/webm;codecs=opus'), 'webm')
  assert.equal(sttAudioExt('audio/ogg;codecs=opus'), 'ogg')
  assert.equal(sttAudioExt('audio/mp4'), 'm4a')
  assert.equal(sttAudioExt('audio/wav'), 'wav')
  assert.equal(sttAudioExt(undefined), 'wav')
})

test('multipart 组装：file 段在前，文本字段在后，结尾只有一条 --boundary--', () => {
  const boundary = '----HAI-STT-abc'
  const audio = new Uint8Array([1, 2, 3, 4])
  const body = buildSttBody(boundary, audio, 'audio/webm;codecs=opus', [
    ['model', '/models/Qwen3-ASR-0.6B-8bit'],
    ['response_format', 'json'],
  ])
  const text = Buffer.from(body).toString('latin1')
  assert.match(text, /name="file"; filename="recording.webm"/)
  assert.match(text, /Content-Type: audio\/webm;codecs=opus\r\n\r\n/)
  assert.match(text, /name="model"\r\n\r\n\/models\/Qwen3-ASR-0\.6B-8bit\r\n/)
  assert.match(text, /name="response_format"\r\n\r\njson\r\n/)
  // 结尾只有一条闭合 boundary（多一条会让服务端把尾段当畸形 part）
  assert.equal(text.split(`--${boundary}--`).length, 2)
  assert.ok(text.endsWith(`--${boundary}--\r\n`))
  // 音频字节原样落在 file 段里
  assert.equal(Buffer.from(body).includes(Buffer.from(audio)), true)
})

test('缺 vendor 时按 loopback 端点兜底判本机（与设置页按 base_url 反查预设同口径）', () => {
  assert.equal(isLoopbackBaseUrl('http://127.0.0.1:8000'), true)
  assert.equal(isLoopbackBaseUrl('http://localhost:8770/v1'), true)
  assert.equal(isLoopbackBaseUrl('http://[::1]:8000'), true)
  assert.equal(isLoopbackBaseUrl('https://api.openai.com/v1'), false)
  assert.equal(isLoopbackBaseUrl(''), false)
  // 显式 vendor 优先：vendor=openai 但地址写成本机 → 仍按云端（要 key）
  assert.equal(sttIsLocalService({ vendor: 'openai', base_url: 'http://127.0.0.1:8000' }), false)
  assert.equal(sttIsLocalService({ base_url: 'http://127.0.0.1:8000' }), true)
  const planned = planSttTranscription({ base_url: 'http://127.0.0.1:8000', model: 'm' })
  assert.equal(planned.ok, true)
  if (planned.ok) {
    assert.equal(planned.plan.local, true)
    assert.deepEqual(planned.plan.fields, [['model', 'm'], ['response_format', 'json']])
  }
})

test('主进程与 renderer 的判据两份实现结果一致（防一边改了另一边忘）', () => {
  const vendors = ['mlx', 'mlx-audio', 'mlx_audio', 'local_mlx', 'MLX_AUDIO', 'openai', 'custom', '', undefined]
  for (const v of vendors) {
    assert.equal(isLocalSttVendor(v), renderer.isLocalSttVendor(v), `vendor=${String(v)}`)
  }
  const urls = [
    'http://127.0.0.1:8000',
    'http://127.0.0.1:8000/v1',
    'http://localhost:8770/v1',
    'http://[::1]:8000',
    'https://api.openai.com/v1',
    'http://127.0.0.1:8000/proxy/v1',
    '',
  ]
  for (const u of urls) {
    assert.equal(isLoopbackBaseUrl(u), renderer.isLoopbackBaseUrl(u), `loopback ${u}`)
    for (const local of [true, false]) {
      assert.equal(sttEndpointRoot(u, local), renderer.sttEndpointRoot(u, local), `root ${u} local=${local}`)
    }
  }
  const cfgs = [
    { vendor: 'mlx_audio', base_url: 'http://127.0.0.1:8000' },
    { vendor: 'openai', base_url: 'http://127.0.0.1:8000' },
    { base_url: 'http://127.0.0.1:8000' },
    { base_url: 'https://api.openai.com/v1' },
    {},
    undefined,
  ]
  for (const c of cfgs) {
    assert.equal(sttIsLocalService(c), renderer.sttIsLocalService(c), `service ${JSON.stringify(c)}`)
  }
  for (const mime of ['audio/webm;codecs=opus', 'audio/ogg;codecs=opus', 'audio/mp4', 'audio/wav', undefined]) {
    assert.equal(sttAudioExt(mime), renderer.sttAudioExt(mime), `ext ${String(mime)}`)
  }
})
