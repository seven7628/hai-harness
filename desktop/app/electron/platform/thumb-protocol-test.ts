// thumb-protocol 的单测：id 白名单 + 真读盘（临时 home）+ 协议翻译层。
// 重点不是「能读到图」，而是「**读不到**别的东西」：`..`、别的 host、别的 scheme、
// 目录、超大文件、写方法 —— 每一条都是一个目录读取 / 内存放大的入口。
import assert from 'node:assert/strict'
import { mkdtemp, mkdir, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { after, before, test } from 'node:test'
import {
  handleThumbRequest,
  installThumbProtocol,
  isThumbId,
  registerSchemesAsPrivileged,
  THUMB_CACHE_CONTROL,
  THUMB_HOST,
  THUMB_MIME,
  THUMB_SCHEME,
  THUMB_SCHEME_PRIVILEGES,
  thumbFileFor,
  type ThumbProtocolLike,
  type ThumbSchemeRegistrar,
} from './thumb-protocol.ts'

const JPEG = new Uint8Array([0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 0x4a, 0x46, 0x49, 0x46, 0xff, 0xd9])

let home = ''
let thumbs = ''

before(async () => {
  home = await mkdtemp(join(tmpdir(), 'hai-thumb-'))
  thumbs = join(home, 'thumbnails')
  await mkdir(thumbs, { recursive: true })
  await writeFile(join(thumbs, 'art_ok-1.jpg'), JPEG)
  // 同一目录里放一张「不是封面」的大文件 与 一个同名目录
  await writeFile(join(thumbs, 'big.jpg'), new Uint8Array(64))
  await mkdir(join(thumbs, 'art_dir.jpg'))
  // home 根下放一个诱饵：任何形式的路径穿越都会先撞到它
  await writeFile(join(home, 'secret.jpg'), new Uint8Array([0x73, 0x65, 0x63]))
})

after(async () => {
  if (home) await rm(home, { recursive: true, force: true })
})

test('isThumbId：只允许 [A-Za-z0-9_-]+', () => {
  for (const id of ['art_ok-1', 'a', 'A1_b-2', '-', '_', 'x'.repeat(64)]) assert.equal(isThumbId(id), true, id)
  for (const id of ['', '..', '.', 'a.b', 'a/b', 'a b', 'a%2e', 'a+b', 'a:b', 'ä', 'a\nb', '../art_ok-1']) {
    assert.equal(isThumbId(id), false, JSON.stringify(id))
  }
})

test('thumbFileFor：非法 id 不产生路径', () => {
  assert.equal(thumbFileFor('/h', 'art_1'), join('/h', 'thumbnails', 'art_1.jpg'))
  assert.equal(thumbFileFor('/h', '../secret'), null)
  assert.equal(thumbFileFor('/h', 'art_1/../../secret'), null)
})

test('handleThumbRequest：命中 → 200 + image/jpeg + immutable', async () => {
  const r = await handleThumbRequest(home, { method: 'GET', url: `hai-thumb://${THUMB_HOST}/art_ok-1?v=2026-11-26` })
  assert.equal(r.status, 200)
  assert.equal(r.headers['content-type'], THUMB_MIME)
  assert.equal(r.headers['cache-control'], THUMB_CACHE_CONTROL)
  assert.equal(r.headers['content-length'], String(JPEG.length))
  assert.deepEqual(Array.from(r.body ?? []), Array.from(JPEG))
})

test('handleThumbRequest：HEAD 只有头（不给字节）', async () => {
  const r = await handleThumbRequest(home, { method: 'HEAD', url: `hai-thumb://${THUMB_HOST}/art_ok-1` })
  assert.equal(r.status, 200)
  assert.equal(r.body, undefined)
  assert.equal(r.headers['content-length'], String(JPEG.length))
})

test('handleThumbRequest：没有封面 → 404（不回显路径）', async () => {
  for (const id of ['art_missing', 'art_ok']) {
    const r = await handleThumbRequest(home, { method: 'GET', url: `hai-thumb://${THUMB_HOST}/${id}` })
    assert.equal(r.status, 404, id)
    assert.doesNotMatch(new TextDecoder().decode(r.body ?? new Uint8Array()), /thumbnails|hai-thumb-/)
  }
})

test('handleThumbRequest：目录 / 超大文件都当 404', async () => {
  const dir = await handleThumbRequest(home, { method: 'GET', url: `hai-thumb://${THUMB_HOST}/art_dir` })
  assert.equal(dir.status, 404)
  const big = await handleThumbRequest(home, { method: 'GET', url: `hai-thumb://${THUMB_HOST}/big` }, { maxBytes: 8 })
  assert.equal(big.status, 404)
})

test('handleThumbRequest：路径穿越 / NUL / 绝对路径都 400', async () => {
  const urls = [
    `hai-thumb://${THUMB_HOST}/..%2F..%2Fsecret`,
    `hai-thumb://${THUMB_HOST}/%2e%2e`,
    `hai-thumb://${THUMB_HOST}/..`,
    `hai-thumb://${THUMB_HOST}/%2Fetc%2Fpasswd`,
    `hai-thumb://${THUMB_HOST}/art%5Fok-1%00`, // 合法 id + NUL 尾巴
    `hai-thumb://${THUMB_HOST}/art%ZZ`, // 非法百分号编码
    `hai-thumb://${THUMB_HOST}/`,
    `hai-thumb://${THUMB_HOST}`,
  ]
  for (const url of urls) {
    const r = await handleThumbRequest(home, { method: 'GET', url })
    assert.equal(r.status, 400, url)
  }
})

test('handleThumbRequest：别的 host / 别的 scheme 一律拒', async () => {
  assert.equal((await handleThumbRequest(home, { method: 'GET', url: `hai-thumb://evil/art_ok-1` })).status, 403)
  assert.equal((await handleThumbRequest(home, { method: 'GET', url: `hai-thumb://thumb.evil/art_ok-1` })).status, 403)
  assert.equal((await handleThumbRequest(home, { method: 'GET', url: `file://${home}/thumbnails/art_ok-1.jpg` })).status, 400)
  assert.equal((await handleThumbRequest(home, { method: 'GET', url: `https://example.com/art_ok-1` })).status, 400)
  assert.equal((await handleThumbRequest(home, { method: 'GET', url: 'not a url' })).status, 400)
  assert.equal((await handleThumbRequest(home, { method: 'GET', url: '' })).status, 400)
})

test('handleThumbRequest：只读（非 GET/HEAD → 405）', async () => {
  for (const method of ['POST', 'PUT', 'DELETE', 'PATCH']) {
    const r = await handleThumbRequest(home, { method, url: `hai-thumb://${THUMB_HOST}/art_ok-1` })
    assert.equal(r.status, 405, method)
    assert.equal(r.headers.allow, 'GET, HEAD')
  }
})

test('scheme 特权：standard+secure+fetch+cors（ready 之前注册的那一份）', () => {
  assert.equal(THUMB_SCHEME_PRIVILEGES.scheme, THUMB_SCHEME)
  assert.equal(THUMB_SCHEME_PRIVILEGES.privileges.standard, true)
  assert.equal(THUMB_SCHEME_PRIVILEGES.privileges.secure, true)
  assert.equal(THUMB_SCHEME_PRIVILEGES.privileges.supportFetchAPI, true)
  assert.equal(THUMB_SCHEME_PRIVILEGES.privileges.corsEnabled, true)
})

test('registerSchemesAsPrivileged：把 hai-thumb 交给 Electron（一次）', () => {
  const seen: Array<ReadonlyArray<{ scheme: string }>> = []
  const fake: ThumbSchemeRegistrar = { registerSchemesAsPrivileged: (schemes) => seen.push(schemes) }
  registerSchemesAsPrivileged(fake)
  assert.equal(seen.length, 1)
  assert.deepEqual(seen[0].map((s) => s.scheme), [THUMB_SCHEME])
})

test('installThumbProtocol：Request → Response 的翻译是真的（假 protocol 也走真读盘）', async () => {
  let handler: ((req: { method: string; url: string }) => Response | Promise<Response>) | null = null
  const fake: ThumbProtocolLike = { handle: (scheme, h) => {
    assert.equal(scheme, THUMB_SCHEME)
    handler = h
  } }
  installThumbProtocol(home, fake)
  assert.ok(handler)

  const ok = await handler({ method: 'GET', url: `hai-thumb://${THUMB_HOST}/art_ok-1?v=1` })
  assert.equal(ok.status, 200)
  assert.equal(ok.headers.get('content-type'), THUMB_MIME)
  assert.equal(ok.headers.get('cache-control'), THUMB_CACHE_CONTROL)
  assert.deepEqual(Array.from(new Uint8Array(await ok.arrayBuffer())), Array.from(JPEG))

  const miss = await handler({ method: 'GET', url: `hai-thumb://${THUMB_HOST}/art_nope` })
  assert.equal(miss.status, 404)
  assert.equal(miss.headers.get('cache-control'), 'no-store')
})
