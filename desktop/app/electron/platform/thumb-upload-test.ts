// thumb-upload-test.ts — 封面上传（P0-11 收尾）的纯 Node 回归：不启动 Electron。
//
// 钉的是「传错了比没传更糟」的那几条：
//   ① 请求形状：PUT /api/open-artifact.artifacts.thumbnail?id=&v=，Bearer token，JPEG body；
//   ② 上传前自检：id 形状 / JPEG SOI / 4 MB 上限 —— 不合格的请求根本不发出去；
//   ③ daemon 拒绝（4xx/5xx）与网络错误都折成 {ok:false}，**不抛**（封面不能带崩打开链路）；
//   ④ v 缺省是当前时间（缓存键每次上传都变）。
//
// 运行：npm run test:platform-thumb-upload

import { test } from 'node:test'
import assert from 'node:assert/strict'
import {
  THUMB_UPLOAD_MAX_BYTES,
  thumbnailEndpoint,
  uploadArtifactThumbnail,
} from './thumb-upload'

const JPEG = new Uint8Array([0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 0x4a, 0x46, 0x49, 0x46, 0xff, 0xd9])

type Call = { url: string; init: RequestInit }

function fakeFetch(handler: (c: Call) => { ok: boolean; status?: number; text?: string } | Error): { fetchImpl: typeof fetch; calls: Call[] } {
  const calls: Call[] = []
  const fetchImpl = (async (url: string | URL, init?: RequestInit) => {
    const call: Call = { url: String(url), init: init ?? {} }
    calls.push(call)
    const r = handler(call)
    if (r instanceof Error) throw r
    return {
      ok: r.ok,
      status: r.status ?? (r.ok ? 200 : 400),
      text: async () => r.text ?? '',
    }
  }) as unknown as typeof fetch
  return { fetchImpl, calls }
}

test('thumbnailEndpoint：id 进查询串、v 可省略', () => {
  const u = new URL(thumbnailEndpoint('http://127.0.0.1:4800', 'art_abc', 'v1'))
  assert.equal(u.pathname, '/api/open-artifact.artifacts.thumbnail')
  assert.equal(u.searchParams.get('id'), 'art_abc')
  assert.equal(u.searchParams.get('v'), 'v1')
  assert.equal(new URL(thumbnailEndpoint('http://127.0.0.1:4800', 'art_abc', '')).searchParams.get('v'), null)
})

test('uploadArtifactThumbnail：PUT + Bearer + image/jpeg + 原字节', async () => {
  const { fetchImpl, calls } = fakeFetch(() => ({ ok: true }))
  const r = await uploadArtifactThumbnail({
    baseUrl: 'http://127.0.0.1:4800',
    token: 'tok_123',
    id: 'art_abc',
    jpeg: JPEG,
    v: 'stamp-1',
    fetchImpl,
  })
  assert.deepEqual(r, { ok: true, v: 'stamp-1' })
  assert.equal(calls.length, 1)
  const { url, init } = calls[0]
  assert.ok(url.includes('id=art_abc'))
  assert.ok(url.includes('v=stamp-1'))
  assert.equal(init.method, 'PUT')
  const headers = init.headers as Record<string, string>
  assert.equal(headers.authorization, 'Bearer tok_123')
  assert.equal(headers['content-type'], 'image/jpeg')
  assert.deepEqual(new Uint8Array(init.body as Uint8Array), JPEG)
})

test('uploadArtifactThumbnail：v 缺省是当前时间（缓存键不能复用）', async () => {
  const { fetchImpl, calls } = fakeFetch(() => ({ ok: true }))
  const before = Date.now()
  const r = await uploadArtifactThumbnail({ baseUrl: 'http://127.0.0.1:4800', token: 't', id: 'art_a', jpeg: JPEG, fetchImpl })
  assert.equal(r.ok, true)
  const v = new URL(calls[0].url).searchParams.get('v') ?? ''
  assert.ok(Date.parse(v) >= before - 1000, v)
})

test('uploadArtifactThumbnail：非法 id / 非 JPEG / 超限都不发请求', async () => {
  const { fetchImpl, calls } = fakeFetch(() => ({ ok: true }))
  const base = { baseUrl: 'http://127.0.0.1:4800', token: 't', jpeg: JPEG, fetchImpl }

  const badId = await uploadArtifactThumbnail({ ...base, id: '../etc/passwd' })
  assert.equal(badId.ok, false)
  assert.equal(!badId.ok && badId.code, 'BAD_ID')

  const badJpeg = await uploadArtifactThumbnail({ ...base, id: 'art_a', jpeg: new Uint8Array([1, 2, 3, 4]) })
  assert.equal(!badJpeg.ok && badJpeg.code, 'NOT_JPEG')

  const huge = new Uint8Array(THUMB_UPLOAD_MAX_BYTES + 1)
  huge[0] = 0xff
  huge[1] = 0xd8
  const tooBig = await uploadArtifactThumbnail({ ...base, id: 'art_a', jpeg: huge })
  assert.equal(!tooBig.ok && tooBig.code, 'TOO_LARGE')

  assert.equal(calls.length, 0, '自检失败时不应发请求')
})

test('uploadArtifactThumbnail：HTTP 拒绝折成 ok:false（带 code 与响应片段）', async () => {
  const { fetchImpl } = fakeFetch(() => ({ ok: false, status: 413, text: 'body too large' }))
  const r = await uploadArtifactThumbnail({ baseUrl: 'http://127.0.0.1:4800', token: 't', id: 'art_a', jpeg: JPEG, fetchImpl })
  assert.equal(r.ok, false)
  assert.equal(!r.ok && r.code, 'HTTP_413')
  assert.match(!r.ok ? r.error : '', /body too large/)
})

test('uploadArtifactThumbnail：网络错误不抛', async () => {
  const { fetchImpl } = fakeFetch(() => new Error('ECONNREFUSED'))
  const r = await uploadArtifactThumbnail({ baseUrl: 'http://127.0.0.1:4800', token: 't', id: 'art_a', jpeg: JPEG, fetchImpl })
  assert.equal(r.ok, false)
  assert.equal(!r.ok && r.code, 'NETWORK')
  assert.match(!r.ok ? r.error : '', /ECONNREFUSED/)
})
