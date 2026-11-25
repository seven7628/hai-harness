// artifact-snapshot.test.ts — 画布整页快照服务的纯逻辑单测（node:test，**不启动 Electron**）。
//
// 为什么这一份必须存在：这个模块最容易写错的四处都**不**在 Electron 里 ——
//   ① 缓存键（少一项 = 换版本/换 dpr 后拿到旧图，用户看到"改了没反应"）；
//   ② 请求校验（version 允许 0 = 拍 latest 却标成 v0；entry 允许 .. = 拍工作区外的东西）；
//   ③ 整页尺寸/预算决策（缩放算错 = 图比文档短，也就是用户最恨的"半页"）；
//   ④ 淘汰（磁盘 LRU / 200 条上限算错 = 要么永不回收，要么删掉正在看的图）。
// 真实采集另有一条原生 e2e（e2e/native/artifact_snapshot_e2e.cjs），这里只管纯函数与
// 索引/淘汰的落盘行为（临时目录，不碰真工作区）。
//
// 运行：esbuild bundle 后 node --test（见 package.json test:artifact-snapshot）。
import { test, after } from 'node:test'
import assert from 'node:assert/strict'
import * as fs from 'node:fs'
import * as os from 'node:os'
import * as path from 'node:path'
import {
  SNAPSHOT_MAX_BYTES,
  SNAPSHOT_MAX_PIXELS,
  SNAPSHOT_MAX_SIDE,
  SNAPSHOT_PER_ARTIFACT_MAX,
  SNAPSHOT_TEXTURE_SAFE_SIDE,
  captureSnapshot,
  decideSnapshotDownscale,
  isSnapshotFileName,
  listSnapshotIndexes,
  normalizeSnapshotEntry,
  planFullPageCapture,
  pruneSnapshots,
  readImageInfo,
  readSnapshotIndex,
  selectOverflowVictims,
  selectPruneVictims,
  snapshotCacheDir,
  snapshotFileName,
  snapshotHash,
  snapshotKey,
  validateSnapshotRequest,
  writeSnapshotIndex,
  type PruneCandidate,
  type SnapshotIndexFile,
  type SnapshotRequest,
} from './artifact-snapshot.ts'

const tmpRoots: string[] = []
const ORIGINAL_ARTIFACTS_DIR = process.env.HAI_ARTIFACTS_DIR
function tmpWorkspace(tag: string): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), `snap-${tag}-`))
  tmpRoots.push(dir)
  return dir
}
// 全局产物库根（迁移 §1）：每个用例自己给一个临时根，绝不读真实 ~/.go-code/artifacts。
// node:test 在同一个文件里顺序执行顶层用例，所以 process.env 的临时改法不会互相串。
function tmpRoot(tag: string): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), `snap-root-${tag}-`))
  process.env.HAI_ARTIFACTS_DIR = dir
  tmpRoots.push(dir)
  return dir
}
after(() => {
  for (const dir of tmpRoots) fs.rmSync(dir, { recursive: true, force: true })
  if (ORIGINAL_ARTIFACTS_DIR === undefined) delete process.env.HAI_ARTIFACTS_DIR
  else process.env.HAI_ARTIFACTS_DIR = ORIGINAL_ARTIFACTS_DIR
})

const ID = 'art_0123456789abcdef'
const ENTRY = 'landing/index.html'

function req(over: Partial<SnapshotRequest> = {}): SnapshotRequest {
  return {
    workspace: '/tmp/ws',
    artifactId: ID,
    version: 3,
    entry: ENTRY,
    viewport: { w: 393, h: 852, dpr: 1, fit: 'responsive', capture: 'full' },
    ...over,
  }
}

// ——————————————————————— ① 缓存键 ———————————————————————

test('snapshotKey：同一请求逐字相同，且与对象字段顺序无关', () => {
  const a = snapshotKey(req())
  const b = snapshotKey({ viewport: { h: 852, w: 393, capture: 'full', fit: 'responsive', dpr: 1 }, entry: ENTRY, version: 3, artifactId: ID, workspace: '/tmp/ws' })
  assert.equal(a, b)
  assert.equal(snapshotHash(a), snapshotHash(b))
  assert.equal(snapshotHash(a).length, 40)
})

test('snapshotKey：版本 / 入口 / 视口 / dpr / scheme 任一变化都必须换键（计划 §4.3.4）', () => {
  const base = snapshotKey(req())
  const variants: [string, SnapshotRequest, string?][] = [
    ['version', req({ version: 4 })],
    ['entry', req({ entry: 'artifacts/landing/about.html' })],
    ['w', req({ viewport: { w: 390, h: 852 } })],
    ['h', req({ viewport: { w: 393, h: 844 } })],
    ['dpr', req({ viewport: { w: 393, h: 852, dpr: 2 } })],
    ['fit', req({ viewport: { w: 393, h: 852, fit: 'fit' } })],
  ]
  for (const [label, variant] of variants) {
    assert.notEqual(snapshotKey(variant), base, `${label} 变了但键没变`)
  }
  assert.notEqual(snapshotKey(req(), 'dark'), base, 'scheme 变了但键没变')
})

test('snapshotKey：entry 先归一化（./a 与 a 是同一个入口，不该各存一份）', () => {
  const a = snapshotKey(req({ entry: 'artifacts/landing/index.html' }))
  const b = snapshotKey(req({ entry: ' artifacts/landing/index.html ' }))
  assert.equal(a, b)
  // 非法形状归一成空串：键仍然稳定（便于日志对照），但请求会在校验阶段被拒。
  assert.equal(normalizeSnapshotEntry('../etc/passwd'), '')
  assert.equal(snapshotKey(req({ entry: '../etc/passwd' })), snapshotKey(req({ entry: '/etc/passwd' })))
})

test('snapshotFileStem / fileName：sha1 前 16 位 + 尺寸 + dpr，且能被删除闸认出来', () => {
  const hash = snapshotHash(snapshotKey(req()))
  const name = snapshotFileName(hash, 393, 5000, 1, 'image/webp')
  assert.match(name, /^[0-9a-f]{16}-393x5000@1\.webp$/)
  assert.equal(isSnapshotFileName(name), true)
  assert.equal(isSnapshotFileName(`${hash.slice(0, 16)}-393x5000@1.png`), true)
  assert.equal(isSnapshotFileName(`${hash.slice(0, 16)}-393x5000@1.jpg`), true)
  // 删除闸：这些都必须被拒（索引文件可被写坏，prune 不能变成任意删除原语）
  for (const bad of ['../../etc/passwd', 'index.json', `.tmp-1-2`, `${hash.slice(0, 16)}-393x5000@4.webp`, `${hash.slice(0, 15)}-393x5000@1.webp`]) {
    assert.equal(isSnapshotFileName(bad), false, `不该认：${bad}`)
  }
})

// ——————————————————————— ② 请求校验 ———————————————————————

test('validateSnapshotRequest：合法请求被补全默认值（dpr 1 / fit responsive / capture full / scrollY 0）', () => {
  const r = validateSnapshotRequest({ workspace: '/tmp/ws', artifactId: ID, version: 7, entry: 'a/index.html', viewport: { w: 1440, h: 900 } })
  assert.equal(r.ok, true)
  if (!r.ok) return
  assert.deepEqual(r.value.viewport, { w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 })
  assert.equal(r.value.scheme, 'light')
  assert.equal(r.value.entry, 'a/index.html')
})

test('validateSnapshotRequest：version 必须 > 0（快照不允许 follow latest）', () => {
  for (const version of [0, -1, 1.5, Number.NaN, '3' as unknown as number]) {
    const r = validateSnapshotRequest({ ...req(), version })
    assert.equal(r.ok, false, `version=${String(version)} 不该通过`)
    if (!r.ok) assert.equal(r.code, 'BAD_REQUEST')
  }
})

test('validateSnapshotRequest：workspace 必须是非空绝对路径、artifactId 形状固定', () => {
  for (const workspace of ['', 'rel/ws', '   ']) {
    const r = validateSnapshotRequest({ ...req(), workspace })
    assert.equal(r.ok, false)
    if (!r.ok) assert.equal(r.code, 'BAD_REQUEST')
  }
  for (const artifactId of ['', 'art_', 'art_../x', 'ARTPROD_1', 'art_1/2']) {
    const r = validateSnapshotRequest({ ...req(), artifactId })
    assert.equal(r.ok, false)
    if (!r.ok) assert.equal(r.code, 'BAD_REQUEST')
  }
})

test('validateSnapshotRequest：entry 越界与缺失分开报（ENTRY_OUTSIDE / ENTRY_MISSING）', () => {
  for (const entry of ['../outside.html', 'a/../../b.html', '/etc/passwd', 'C:/win.html']) {
    const r = validateSnapshotRequest({ ...req(), entry })
    assert.equal(r.ok, false, `${entry} 不该通过`)
    if (!r.ok) assert.equal(r.code, 'ENTRY_OUTSIDE')
  }
  for (const entry of ['', '   ', 'a//b.html', './a.html', 'a/./b.html', 'a\\b.html']) {
    const r = validateSnapshotRequest({ ...req(), entry })
    assert.equal(r.ok, false, `${JSON.stringify(entry)} 不该通过`)
    if (!r.ok) assert.equal(r.code, 'ENTRY_MISSING')
  }
})

test('validateSnapshotRequest：视口范围（计划 §2.2）与 dpr 档位（1/2/3，不连续）', () => {
  const bad: [string, Partial<SnapshotRequest['viewport']>][] = [
    ['w 159', { w: 159, h: 852 }],
    ['w 4097', { w: 4097, h: 852 }],
    ['h 119', { w: 393, h: 119 }],
    ['h 8193', { w: 393, h: 8193 }],
    ['w 小数', { w: 393.5, h: 852 }],
    ['dpr 0', { w: 393, h: 852, dpr: 0 as unknown as 1 }],
    ['dpr 1.5', { w: 393, h: 852, dpr: 1.5 as unknown as 1 }],
    ['dpr 4', { w: 393, h: 852, dpr: 4 as unknown as 1 }],
    ['fit 未知', { w: 393, h: 852, fit: 'zoom' as unknown as 'fit' }],
  ]
  for (const [label, viewport] of bad) {
    const r = validateSnapshotRequest({ ...req(), viewport: { ...req().viewport, ...viewport } })
    assert.equal(r.ok, false, `${label} 不该通过`)
    if (!r.ok) assert.equal(r.code, 'VIEWPORT_UNSUPPORTED', label)
  }
})

test('validateSnapshotRequest：capture=viewport 明确拒绝（不"顺手截整页"糊弄调用方）', () => {
  const r = validateSnapshotRequest({ ...req(), viewport: { w: 393, h: 852, capture: 'viewport' } })
  assert.equal(r.ok, false)
  if (!r.ok) {
    assert.equal(r.code, 'UNSUPPORTED')
    assert.match(r.message, /整页/)
  }
})

// ——————————————————————— ③ 整页尺寸与预算决策 ———————————————————————

test('planFullPageCapture：393×5000@1x 原样输出（整页高 = 文档高，不是视口高）', () => {
  const plan = planFullPageCapture({ viewportWidth: 393, documentHeight: 5000, dpr: 1 })
  assert.deepEqual(
    { w: plan.pixelWidth, h: plan.pixelHeight, scale: plan.rasterScale, scaled: plan.scaled },
    { w: 393, h: 5000, scale: 1, scaled: false },
  )
})

test('planFullPageCapture：dpr 2 是 2 倍像素，不是 2 倍视口', () => {
  const plan = planFullPageCapture({ viewportWidth: 1200, documentHeight: 3000, dpr: 2 })
  assert.deepEqual({ w: plan.pixelWidth, h: plan.pixelHeight, scale: plan.rasterScale }, { w: 2400, h: 6000, scale: 2 })
})

test('planFullPageCapture：1440×4000@2x 先撞 16MP 面积闸（2x 不是白拿的，计划 §2.2 只按需 2x）', () => {
  const plan = planFullPageCapture({ viewportWidth: 1440, documentHeight: 4000, dpr: 2 })
  assert.equal(plan.scaled, true)
  assert.ok(plan.rasterScale < 2)
  assert.ok(plan.pixelWidth * plan.pixelHeight <= SNAPSHOT_MAX_PIXELS * 1.002)
  assert.ok(Math.abs(1440 / 4000 - plan.pixelWidth / plan.pixelHeight) < 0.01)
})

test('planFullPageCapture：超长页等比缩到安全长边（16320，不是 16384），宽高比不变（绝不截断）', () => {
  const docH = 40000
  const plan = planFullPageCapture({ viewportWidth: 393, documentHeight: docH, dpr: 1 })
  assert.equal(plan.scaled, true)
  // 16384 是规格上限，但"等于上限"会截出空图（GPU max_texture_size），所以实际封顶 16320。
  assert.equal(plan.pixelHeight, SNAPSHOT_TEXTURE_SAFE_SIDE)
  assert.ok(SNAPSHOT_TEXTURE_SAFE_SIDE < SNAPSHOT_MAX_SIDE)
  const ratioBefore = 393 / docH
  const ratioAfter = plan.pixelWidth / plan.pixelHeight
  assert.ok(Math.abs(ratioBefore - ratioAfter) < 0.01, `比例变了：${ratioBefore} → ${ratioAfter}`)
})

test('planFullPageCapture：总像素 16M 上限（4096×8192@3x 这种组合先撞面积闸）', () => {
  const plan = planFullPageCapture({ viewportWidth: 4096, documentHeight: 8192, dpr: 3 })
  assert.equal(plan.scaled, true)
  assert.ok(plan.pixelWidth <= SNAPSHOT_MAX_SIDE && plan.pixelHeight <= SNAPSHOT_MAX_SIDE)
  // 取整会带来一点点越界，允许 0.2% 的容差
  assert.ok(plan.pixelWidth * plan.pixelHeight <= SNAPSHOT_MAX_PIXELS * 1.002, `${plan.pixelWidth}×${plan.pixelHeight} 超了 16MP`)
  const ratioBefore = 4096 / 8192
  assert.ok(Math.abs(ratioBefore - plan.pixelWidth / plan.pixelHeight) < 0.01)
})

test('decideSnapshotDownscale：没超预算不动；超了按 sqrt(预算/字节) 一步到位并留余量', () => {
  assert.equal(decideSnapshotDownscale({ bytes: SNAPSHOT_MAX_BYTES, scale: 1, attempt: 0, pixelWidth: 393, pixelHeight: 5000 }).kind, 'ok')
  const d = decideSnapshotDownscale({ bytes: SNAPSHOT_MAX_BYTES * 4, scale: 1, attempt: 0, pixelWidth: 393, pixelHeight: 5000 })
  assert.equal(d.kind, 'downscale')
  if (d.kind !== 'downscale') return
  // sqrt(1/4)=0.5，再乘 0.92 余量 → 0.46 左右
  assert.ok(d.scale > 0.4 && d.scale < 0.5, `scale=${d.scale}`)
  assert.ok(d.projectedWidth < 393 && d.projectedHeight < 5000)
  // 投影必须保持宽高比
  assert.ok(Math.abs(d.projectedWidth / d.projectedHeight - 393 / 5000) < 0.01)
})

test('decideSnapshotDownscale：次数用尽 / 触底 / 空图都要给出明确的 give-up 原因', () => {
  const big = { bytes: SNAPSHOT_MAX_BYTES * 8, pixelWidth: 100, pixelHeight: 100 }
  const attempts = decideSnapshotDownscale({ ...big, scale: 1, attempt: 3 })
  assert.deepEqual(attempts, { kind: 'give-up', reason: 'attempts' })
  const floor = decideSnapshotDownscale({ ...big, scale: 0.1, attempt: 0 })
  assert.deepEqual(floor, { kind: 'give-up', reason: 'floor' })
  const empty = decideSnapshotDownscale({ ...big, bytes: 0, scale: 1, attempt: 0 })
  assert.deepEqual(empty, { kind: 'give-up', reason: 'empty' })
})

// ——————————————————————— ④ 图片头解析（回执宽高只认字节） ———————————————————————

function pngHeader(width: number, height: number): Buffer {
  const buf = Buffer.alloc(33)
  Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]).copy(buf, 0)
  buf.writeUInt32BE(13, 8)
  buf.write('IHDR', 12, 'ascii')
  buf.writeUInt32BE(width, 16)
  buf.writeUInt32BE(height, 20)
  return buf
}

function webpVp8x(width: number, height: number): Buffer {
  const buf = Buffer.alloc(40)
  buf.write('RIFF', 0, 'ascii')
  buf.writeUInt32LE(32, 4)
  buf.write('WEBP', 8, 'ascii')
  buf.write('VP8X', 12, 'ascii')
  buf.writeUIntLE(width - 1, 24, 3)
  buf.writeUIntLE(height - 1, 27, 3)
  return buf
}

function jpegHeader(width: number, height: number): Buffer {
  const buf = Buffer.alloc(32)
  buf[0] = 0xff
  buf[1] = 0xd8
  buf[2] = 0xff
  buf[3] = 0xe0
  buf.writeUInt16BE(16, 4) // APP0 段长 16 → 下一个 marker 在 20
  buf[20] = 0xff
  buf[21] = 0xc0
  buf.writeUInt16BE(11, 22)
  buf[24] = 8
  buf.writeUInt16BE(height, 25)
  buf.writeUInt16BE(width, 27)
  return buf
}

test('readImageInfo：png / webp(VP8X) / jpeg 都能读出真实尺寸，垃圾字节回 null', () => {
  assert.deepEqual(readImageInfo(pngHeader(393, 5000)), { mime: 'image/png', width: 393, height: 5000 })
  assert.deepEqual(readImageInfo(webpVp8x(786, 9280)), { mime: 'image/webp', width: 786, height: 9280 })
  assert.deepEqual(readImageInfo(jpegHeader(393, 5000)), { mime: 'image/jpeg', width: 393, height: 5000 })
  assert.equal(readImageInfo(Buffer.alloc(0)), null)
  assert.equal(readImageInfo(Buffer.from('not an image at all, really not')), null)
})

// ——————————————————————— ⑤ 缓存目录与索引 ———————————————————————

test('snapshotCacheDir：<globalRoot>/<id>/v<N>/snapshots，非法 id/version 直接抛', () => {
  const root = tmpRoot('dir')
  assert.equal(snapshotCacheDir(ID, 3), path.join(root, ID, 'v3', 'snapshots'))
  assert.throws(() => snapshotCacheDir('art_../x', 3))
  assert.throws(() => snapshotCacheDir(ID, 0))
  assert.throws(() => snapshotCacheDir(ID, 1.5))
  // 根不可用（空 HOME 且未设 HAI_ARTIFACTS_DIR）时也必须抛，而不是拼出一个相对路径。
  delete process.env.HAI_ARTIFACTS_DIR
  const origHome = process.env.HOME
  process.env.HOME = ''
  try {
    assert.throws(() => snapshotCacheDir(ID, 3))
  } finally {
    if (origHome === undefined) delete process.env.HOME
    else process.env.HOME = origHome
    process.env.HAI_ARTIFACTS_DIR = root
  }
})

test('readSnapshotIndex：缺失 / 坏 JSON / 坏条目都不抛，坏条目被丢掉（防止 file 字段越界）', async () => {
  tmpRoot('index')
  const dir = snapshotCacheDir(ID, 1)
  fs.mkdirSync(dir, { recursive: true })
  assert.deepEqual(readSnapshotIndex(dir), { schema: 1, entries: {} })

  fs.writeFileSync(path.join(dir, 'index.json'), '{ 这不是 json')
  assert.deepEqual(readSnapshotIndex(dir), { schema: 1, entries: {} })

  const hash = snapshotHash('k')
  const good = {
    file: `${hash.slice(0, 16)}-393x5000@1.webp`,
    width: 393, height: 5000, documentWidth: 393, documentHeight: 5000,
    dpr: 1, scale: 1, scaled: false, bytes: 1000, mime: 'image/webp' as const,
    entry: ENTRY, artifactId: ID, version: 1, createdAt: 1, lastAccessAt: 1, hits: 0,
  }
  fs.writeFileSync(path.join(dir, 'index.json'), JSON.stringify({
    schema: 1,
    entries: { good, escape: { ...good, file: '../../etc/passwd' }, badMime: { ...good, mime: 'image/gif' } },
  }))
  const parsed = readSnapshotIndex(dir)
  assert.deepEqual(Object.keys(parsed.entries), ['good'])
  assert.deepEqual(parsed.entries.good, good)

  const roundtrip: SnapshotIndexFile = { schema: 1, entries: { good } }
  await writeSnapshotIndex(dir, roundtrip)
  assert.deepEqual(readSnapshotIndex(dir), roundtrip)
})

// ——————————————————————— ⑥ 淘汰数学（纯函数） ———————————————————————

function candidate(key: string, bytes: number, lastAccessAt: number, artifactId = ID, version = 1): PruneCandidate {
  return {
    key,
    file: `${key.padEnd(16, '0').slice(0, 16)}-393x5000@1.webp`,
    absPath: `/tmp/global-artifacts/${artifactId}/v${version}/snapshots/${key}.webp`,
    bytes,
    lastAccessAt,
    artifactId,
    version,
  }
}

test('selectPruneVictims：预算内不删；超预算按最久未访问先删', () => {
  const list = [candidate('a', 400, 300), candidate('b', 400, 100), candidate('c', 400, 200)]
  const under = selectPruneVictims(list, 1200)
  assert.deepEqual(under.victims, [])
  assert.equal(under.remainingBytes, 1200)

  const over = selectPruneVictims(list, 700)
  assert.deepEqual(over.victims.map((v) => v.key), ['b', 'c'])
  assert.equal(over.freedBytes, 800)
  assert.equal(over.remainingBytes, 400, 'remainingBytes 必须 = 总字节 - 释放字节')
})

test('selectPruneVictims：被引用的键跳过（画布正在看的图不能被 GC 掉）', () => {
  const list = [candidate('a', 400, 100), candidate('b', 400, 200), candidate('c', 400, 300)]
  const sel = selectPruneVictims(list, 0, ['a'])
  assert.deepEqual(sel.victims.map((v) => v.key), ['b', 'c'])
  assert.equal(sel.keptBytes, 400)
})

test('selectOverflowVictims：每产物 200 条，多余的按最旧先删（与全局预算分开）', () => {
  const list: PruneCandidate[] = []
  for (let i = 0; i < 205; i++) list.push(candidate(`k${String(i).padStart(3, '0')}`, 10, i))
  const victims = selectOverflowVictims(list, SNAPSHOT_PER_ARTIFACT_MAX)
  assert.equal(victims.length, 5)
  assert.deepEqual(victims.map((v) => v.key), ['k000', 'k001', 'k002', 'k003', 'k004'])
  // 不同产物各自计数
  const mixed = [...list, ...list.map((c) => ({ ...c, key: `o${c.key}`, artifactId: 'art_ffffffff' }))]
  assert.equal(selectOverflowVictims(mixed, 200).length, 10)
})

// ——————————————————————— ⑦ prune 落盘（临时目录） ———————————————————————

function seedSnapshot(artifactId: string, version: number, key: string, bytes: number, lastAccessAt: number): string {
  const dir = snapshotCacheDir(artifactId, version)
  fs.mkdirSync(dir, { recursive: true })
  const hash = snapshotHash(key)
  const file = snapshotFileName(hash, 393, 5000, 1, 'image/webp')
  fs.writeFileSync(path.join(dir, file), Buffer.alloc(bytes, 7))
  const index = readSnapshotIndex(dir)
  index.entries[key] = {
    file, width: 393, height: 5000, documentWidth: 393, documentHeight: 5000,
    dpr: 1, scale: 1, scaled: false, bytes, mime: 'image/webp',
    entry: ENTRY, artifactId, version, createdAt: lastAccessAt, lastAccessAt, hits: 0,
  }
  fs.writeFileSync(path.join(dir, 'index.json'), JSON.stringify(index))
  return path.join(dir, file)
}

test('listSnapshotIndexes：只认全局根下的 <art_*>/v<N>/snapshots（不扫 blobs / 非版本目录）', () => {
  const root = tmpRoot('list')
  seedSnapshot(ID, 1, 'k1', 10, 1)
  seedSnapshot(ID, 2, 'k2', 10, 2)
  fs.mkdirSync(path.join(root, 'blobs', 'ab'), { recursive: true })
  fs.mkdirSync(path.join(root, 'not-an-artifact', 'v1', 'snapshots'), { recursive: true })
  const found = listSnapshotIndexes().map((x) => `${x.artifactId}@v${x.version}`).sort()
  assert.deepEqual(found, [`${ID}@v1`, `${ID}@v2`])
  // 根不存在时回空表（不抛）：GC 在没有产物库的机器上也要能跑。
  process.env.HAI_ARTIFACTS_DIR = path.join(root, 'nowhere')
  assert.deepEqual(listSnapshotIndexes(), [])
  process.env.HAI_ARTIFACTS_DIR = root
})

test('pruneSnapshots：超预算删最旧的、保留 keepKeys、清掉"文件已不在"的索引条目', async () => {
  const root = tmpRoot('prune')
  const f1 = seedSnapshot(ID, 1, 'oldest', 400, 100)
  const f2 = seedSnapshot(ID, 1, 'middle', 400, 200)
  const f3 = seedSnapshot(ID, 2, 'newest', 400, 300)
  // 索引里塞一条文件已经不存在的条目
  const dir1 = snapshotCacheDir(ID, 1)
  const index = readSnapshotIndex(dir1)
  index.entries.ghost = { ...index.entries.middle, file: snapshotFileName(snapshotHash('ghost'), 393, 5000, 1, 'image/webp') }
  fs.writeFileSync(path.join(dir1, 'index.json'), JSON.stringify(index))
  // 一个非本服务写的文件：不能被删
  const foreign = path.join(dir1, 'notes.txt')
  fs.writeFileSync(foreign, 'keep me')

  const kept = await pruneSnapshots(root, 800, { keepKeys: ['newest'] })
  assert.equal(kept.ok, true)
  if (!kept.ok) return
  // 总 1200，预算 800 → 只需释放 400；最久未访问的 oldest 一条就够（不多删）。
  assert.equal(kept.removed, 1)
  assert.equal(kept.freedBytes, 400)
  assert.equal(kept.remainingBytes, 800)
  assert.equal(kept.droppedEntries, 1)
  assert.equal(fs.existsSync(f1), false)
  assert.equal(fs.existsSync(f2), true)
  assert.equal(fs.existsSync(f3), true)
  assert.equal(fs.existsSync(foreign), true, '非本服务文件不能删')
  const after = readSnapshotIndex(dir1)
  assert.deepEqual(Object.keys(after.entries).sort(), ['middle'])
  const afterV2 = readSnapshotIndex(snapshotCacheDir(ID, 2))
  assert.deepEqual(Object.keys(afterV2.entries).sort(), ['newest'])
})

test('pruneSnapshots：坏 workspace 回 BAD_REQUEST；全局根不存在回 NOT_FOUND（都不抛）', async () => {
  const root = tmpRoot('prune-bad')
  const bad = await pruneSnapshots('rel/ws', 1000)
  assert.equal(bad.ok, false)
  if (!bad.ok) assert.equal(bad.code, 'BAD_REQUEST')
  // 空 workspace 放行（读类命令可以不带 workspace）——库位置与 workspace 无关。
  const emptyWs = await pruneSnapshots('', 1000)
  assert.equal(emptyWs.ok, true)
  process.env.HAI_ARTIFACTS_DIR = path.join(root, 'definitely-not-here')
  const missing = await pruneSnapshots(root, 1000)
  assert.equal(missing.ok, false)
  if (!missing.ok) assert.equal(missing.code, 'NOT_FOUND')
  process.env.HAI_ARTIFACTS_DIR = root
})

// ——————————————————————— ⑧ captureSnapshot 的前置拒绝（到这里之前不碰 Electron） ———————————————————————

test('captureSnapshot：请求非法 → 直接回错误码，不建窗口', async () => {
  const bad = await captureSnapshot({ ...req(), version: 0 })
  assert.equal(bad.ok, false)
  if (!bad.ok) assert.equal(bad.code, 'BAD_REQUEST')
})

test('captureSnapshot：全局根 / 版本 manifest / 入口源码三种缺失各自给对的码', async () => {
  const ws = tmpWorkspace('capture')
  const root = tmpRoot('capture')
  // 全局根不存在 → NOT_FOUND（workspace 在不在都不影响：库不在工作区里了）。
  process.env.HAI_ARTIFACTS_DIR = path.join(root, 'nope')
  const noRoot = await captureSnapshot(req({ workspace: ws }))
  assert.equal(noRoot.ok, false)
  if (!noRoot.ok) assert.equal(noRoot.code, 'NOT_FOUND')
  process.env.HAI_ARTIFACTS_DIR = root

  // 根在、版本不在
  fs.mkdirSync(path.join(root, ID, 'v3'), { recursive: true })
  const noManifest = await captureSnapshot(req({ workspace: ws }))
  assert.equal(noManifest.ok, false)
  if (!noManifest.ok) assert.equal(noManifest.code, 'NOT_FOUND')

  // manifest 在、入口不在这一版
  fs.writeFileSync(path.join(root, ID, 'v3', 'manifest.json'), JSON.stringify({ entry: ENTRY, files: { 'other.html': 'h' } }))
  const notInVersion = await captureSnapshot(req({ workspace: ws }))
  assert.equal(notInVersion.ok, false)
  if (!notInVersion.ok) assert.equal(notInVersion.code, 'ENTRY_MISSING')

  // 入口在这一版、但源码树里没有（钉住的版本还在，源码漂了）→ 也是 ENTRY_MISSING，
  // 但**不建窗口**（不能拿一个 404 页面去截一张"成功"的图）。
  fs.writeFileSync(path.join(root, ID, 'v3', 'manifest.json'), JSON.stringify({ entry: ENTRY, files: { [ENTRY]: 'h' } }))
  const noSource = await captureSnapshot(req({ workspace: ws }))
  assert.equal(noSource.ok, false)
  if (!noSource.ok) assert.equal(noSource.code, 'ENTRY_MISSING')
  assert.equal(fs.existsSync(snapshotCacheDir(ID, 3)), false, '前置校验失败时不该建缓存目录')

  // 源码是软链、真实目标在根外 → ENTRY_OUTSIDE（不让截图去读根外文件）。
  const outside = tmpWorkspace('outside')
  fs.writeFileSync(path.join(outside, 'secret.html'), '<html></html>')
  fs.mkdirSync(path.join(root, ENTRY, '..'), { recursive: true })
  fs.symlinkSync(path.join(outside, 'secret.html'), path.join(root, ENTRY))
  const escape = await captureSnapshot(req({ workspace: ws }))
  assert.equal(escape.ok, false)
  if (!escape.ok) assert.equal(escape.code, 'ENTRY_OUTSIDE')
})

// ——————————————————————— ⑨ 通道名不许漂（main.ts ⇄ preload.ts） ———————————————————————
//
// 三条 IPC 的名字在两个文件里各写一次（ipcMain.handle / ipcRenderer.invoke）。写错一个
// 字母的后果是「渲染层永远拿不到快照」，而这在 tsc 里完全看不出来（两个字符串互不相干）。
// 这条测试把两份源码读出来逐字比对，顺带确认新通道都过了 isTrustedIpcSender —— 少了它，
// 任何渲染进程（包括内嵌网页）都能让主进程去截工作区的页面。

test('IPC 通道名在 main.ts 与 preload.ts 里逐字一致，且都过了 isTrustedIpcSender', () => {
  const root = process.cwd()
  const mainPath = path.join(root, 'electron', 'main.ts')
  const preloadPath = path.join(root, 'electron', 'preload.ts')
  if (!fs.existsSync(mainPath) || !fs.existsSync(preloadPath)) {
    // 从别的 cwd 跑（直接 node --test /tmp/xxx.cjs）时跳过，而不是假红。
    return
  }
  const main = fs.readFileSync(mainPath, 'utf8')
  const preload = fs.readFileSync(preloadPath, 'utf8')
  for (const channel of ['artifact:snapshot', 'artifact:snapshot-batch', 'artifact:snapshot-gc']) {
    const at = main.indexOf(`ipcMain.handle('${channel}'`)
    assert.ok(at >= 0, `main.ts 没有注册 ${channel}`)
    assert.match(main.slice(at, at + 400), /isTrustedIpcSender\(e\)/, `${channel} 没有来源校验`)
    assert.ok(preload.includes(`ipcRenderer.invoke('${channel}'`), `preload.ts 没有转发 ${channel}`)
  }
})
