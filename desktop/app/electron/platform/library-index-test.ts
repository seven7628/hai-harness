// library-index-test.ts — 原生产物页扫描器（P0-11）的回归。纯 Node，不启动 Electron。
//
// 这一份钉的是 `docs/ARTIFACT_PLATFORM_V3_P0_IMPL_2026-11-26.md` §10 的行为，重点是那些
// **不会报错但结果是错的** 分支：
//   ① 版本号：`history/index.json` 的 `next-1`（v7 就是 v7，不是 v8、不是 0）；没有 history → v1；
//   ② 入口：`detect[0]`；`page` → `index.html`；manifest 缺失/坏 → null（不是空串）；
//   ③ 封面：`hai-thumb://thumb/<id>?v=<contentAt||updatedAt>`，v 要被 encodeURIComponent；
//      目录丢失时 null（UI 走 CSS 占位）；
//   ④ 目录丢失：卡片**仍然在**（folderMissing），版本退回 1，可定位/删除；
//   ⑤ 坏 JSON / 缺字段 / root 逃出 home（含符号链接逃逸）→ 跳过并**计数**，不许静默丢；
//   ⑥ 排序：updatedAt 降序，同值按 id 兜底（否则卡片列表自己在两次扫描间重排）；
//   ⑦ watch：300ms debounce、合并事件、stop 之后不再触发、库目录还没建时靠 home 兜底；
//      以及 **订阅后同一 tick 落下的记录**也必须看到 —— macOS 的 FSEvents 会吞掉 attach
//      窗口（~100ms）里的写入，这条当时是 3/3 挂掉的，靠 catch-up 才不会退回"页面永远空"；
//   ⑧ 性能：1k 条记录 ≤1s（文档目标 250ms，这里放宽以免 CI 抖动误报）。
//
// 运行（仓库 electron 测试的既有方式：esbuild bundle 后 node --test）：
//   npx esbuild electron/platform/library-index-test.ts --bundle --platform=node --format=cjs \
//     --outfile=/tmp/library-index.test.cjs && node --test /tmp/library-index.test.cjs

import { after, test } from 'node:test'
import assert from 'node:assert/strict'
import * as fs from 'node:fs'
import * as os from 'node:os'
import * as path from 'node:path'
import {
  LIBRARY_WATCH_DEBOUNCE_MS,
  entryOfManifest,
  parseRecord,
  recordOf,
  safeRoot,
  scanLibrary,
  scanLibraryDetailed,
  thumbUrl,
  typeTitleOf,
  versionOfIndex,
  watchLibrary,
} from './library-index'

// ─────────────────────────────── 夹具 ───────────────────────────────

const ARTIFACTS = 'artifacts'
const THUMBS = 'thumbnails'

const temps: string[] = []
function tmp(prefix: string): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), `hai-lib-${prefix}-`))
  temps.push(dir)
  return dir
}

after(() => {
  for (const dir of temps) {
    try {
      fs.rmSync(dir, { recursive: true, force: true })
    } catch {
      // 临时目录清不掉不影响结论（/tmp 自己会回收）
    }
  }
})

function writeJson(file: string, value: unknown): void {
  fs.mkdirSync(path.dirname(file), { recursive: true })
  fs.writeFileSync(file, JSON.stringify(value))
}

/** 建一个产物根：目录 + marker（`.artifact.json`）+ history/index.json。 */
function makeRoot(home: string, rel: string, opts: { marker?: unknown; next?: number | null } = {}): string {
  const root = path.join(home, rel)
  fs.mkdirSync(root, { recursive: true })
  if (opts.marker !== undefined) writeJson(path.join(root, '.artifact.json'), opts.marker)
  if (opts.next !== null) writeJson(path.join(root, 'history', 'index.json'), { format: 1, next: opts.next ?? 1, base: {}, versions: [], notices: [] })
  return root
}

/** 写一条 record（`<home>/artifacts/<id>.json`）。 */
function writeRecord(home: string, rec: Record<string, unknown>): void {
  writeJson(path.join(home, ARTIFACTS, `${String(rec.id)}.json`), rec)
}

function writeRawRecord(home: string, name: string, raw: string): void {
  fs.mkdirSync(path.join(home, ARTIFACTS), { recursive: true })
  fs.writeFileSync(path.join(home, ARTIFACTS, name), raw)
}

/** 类型包：`<runtime>/vendor/artifact-types/<type>/artifact-type.json`（真实 runtime 布局）。 */
function makeManifest(runtime: string, type: string, manifest: unknown): void {
  writeJson(path.join(runtime, 'vendor', 'artifact-types', type, 'artifact-type.json'), manifest)
}

async function sleep(ms: number): Promise<void> {
  await new Promise((resolve) => setTimeout(resolve, ms))
}

async function waitFor(pred: () => boolean, ms: number, what: string): Promise<void> {
  const started = Date.now()
  while (!pred()) {
    if (Date.now() - started > ms) throw new Error(`等待超时（${ms}ms）：${what}`)
    await sleep(20)
  }
}

// ─────────────────────────────── 主路径：3 条 seed ───────────────────────────────

test('scanLibrary：3 条 seed（v7 / entry / cover / folderMissing / 排序 / owner）', async () => {
  const home = tmp('home')
  const runtime = tmp('rt')
  fs.mkdirSync(path.join(home, ARTIFACTS), { recursive: true })
  fs.mkdirSync(path.join(home, THUMBS), { recursive: true })
  makeManifest(runtime, 'slides', { slug: 'slides', title: '幻灯片', detect: ['project/deck.json'] })

  // ① slides，history.next=8 → v7，marker 与 record 类型一致
  const deckRoot = makeRoot(home, 'roots/deck', { marker: { type: 'slides', id: 'art_deck', release: '0.17.0' }, next: 8 })
  writeRecord(home, {
    id: 'art_deck',
    root: deckRoot,
    type: 'slides',
    title: 'Demo deck',
    project: '/tmp/demo-project',
    createdAt: '2026-11-20T10:00:00Z',
    updatedAt: '2026-11-26T10:00:00Z',
    contentAt: '2026-11-26T09:00:00Z',
    owner: { session: 'sess_1' },
  })

  // ② page：入口固定 index.html，没有 contentAt → 封面的 v 退回 updatedAt；更新的时间 → 排第一
  const siteRoot = makeRoot(home, 'roots/site', { marker: { type: 'page' }, next: 4 })
  writeRecord(home, {
    id: 'art_site',
    root: siteRoot,
    type: 'page',
    title: 'Site',
    project: null,
    createdAt: '2026-11-21T00:00:00Z',
    updatedAt: '2026-11-27T00:00:00Z',
    owner: null,
  })

  // ③ 目录丢了：卡片仍在（folderMissing），版本退回 1，封面 null，标题退回目录名
  writeRecord(home, {
    id: 'art_gone',
    root: path.join(home, 'roots', 'gone'),
    type: 'slides',
    project: null,
    createdAt: '2026-11-01T00:00:00Z',
    updatedAt: '2026-11-01T00:00:00Z',
    owner: { session: 'sess_2' },
  })

  const scan = await scanLibraryDetailed(home, runtime)
  assert.equal(scan.recordsDir, 'ok')
  assert.deepEqual(scan.skipped, [], '三条 seed 都不该被跳过')
  assert.equal(scan.items.length, 3)

  // updatedAt 降序：11-27 → 11-26 → 11-01
  assert.deepEqual(scan.items.map((i) => i.id), ['art_site', 'art_deck', 'art_gone'])

  const deck = scan.items[1]
  assert.equal(deck.version, 7, 'history.next=8 → 已有 7 版')
  assert.equal(deck.entry, 'project/deck.json', '入口取类型 manifest 的 detect[0]')
  assert.equal(deck.key, 'open-artifact://artifact/art_deck')
  assert.equal(deck.title, 'Demo deck')
  assert.equal(deck.type, 'slides')
  assert.equal(deck.typeTitle, '幻灯片', '类型显示名取 manifest.title')
  assert.equal(deck.project, '/tmp/demo-project')
  assert.equal(deck.root, deckRoot)
  assert.equal(deck.updatedAt, '2026-11-26T10:00:00Z')
  assert.equal(deck.contentAt, '2026-11-26T09:00:00Z')
  assert.equal(deck.coverUrl, 'hai-thumb://thumb/art_deck?v=2026-11-26T09%3A00%3A00Z', '封面 v 用 contentAt 且要转义')
  assert.equal(deck.folderMissing, false)
  assert.deepEqual(deck.owner, { session: 'sess_1', live: false }, '扫描只读磁盘，live 恒 false')

  const site = scan.items[0]
  assert.equal(site.entry, 'index.html', 'page 类型没有 manifest，入口固定 index.html')
  assert.equal(site.version, 3)
  assert.equal(site.contentAt, null)
  assert.equal(site.coverUrl, 'hai-thumb://thumb/art_site?v=2026-11-27T00%3A00%3A00Z', '没有 contentAt 时 v 用 updatedAt')
  assert.equal(site.owner, null)

  const gone = scan.items[2]
  assert.equal(gone.folderMissing, true)
  assert.equal(gone.version, 1, '目录丢失时版本退回 1（不读 history）')
  assert.equal(gone.coverUrl, null, '目录丢失没有封面可指 → null（UI 走 CSS 占位）')
  assert.equal(gone.entry, 'project/deck.json', '入口只看类型，不依赖目录在不在')
  assert.equal(gone.title, 'gone', '没有 title 时用目录名兜底')
})

test('封面 v：thumbnails/<id>.json 的 v 优先于记录时间戳（重截封面必须换缓存键）', async () => {
  const home = tmp('home')
  const runtime = tmp('rt')
  const root = makeRoot(home, 'roots/deck', { marker: { type: 'slides' }, next: 2 })
  writeRecord(home, {
    id: 'art_deck',
    root,
    type: 'slides',
    title: 'D',
    project: null,
    createdAt: '2026-11-20T10:00:00Z',
    updatedAt: '2026-11-26T10:00:00Z',
    contentAt: '2026-11-26T09:00:00Z',
    owner: null,
  })
  fs.mkdirSync(path.join(home, THUMBS), { recursive: true })
  writeJson(path.join(home, THUMBS, 'art_deck.json'), { v: 'stamp-9', at: '2026-11-26T10:05:00Z' })

  const items = await scanLibrary(home, runtime)
  assert.equal(items[0]?.coverUrl, 'hai-thumb://thumb/art_deck?v=stamp-9')
})

test('scanLibrary：marker 的类型优先于 record（记录可能落后于磁盘），入口跟着 marker 走', async () => {
  const home = tmp('marker')
  const runtime = tmp('rt')
  makeManifest(runtime, 'slides', { title: '幻灯片', detect: ['project/deck.json'] })
  // 记录说是 slides（旧类型），磁盘 marker 说已经是 page
  const root = makeRoot(home, 'roots/migrated', { marker: { type: 'page', id: 'art_m' } })
  writeRecord(home, { id: 'art_m', root, type: 'slides', title: 'Migrated', updatedAt: '2026-11-26T10:00:00Z' })

  const [item] = await scanLibrary(home, runtime)
  assert.equal(item.entry, 'index.html', 'marker 说 page → 入口按 page 解析')
  assert.equal(item.type, 'slides', '卡片徽章仍用记录里的 type（§10.2）')
  assert.equal(item.typeTitle, 'slides', '类型名与徽章同源一致，不混用别的类型的显示名')
})

// ─────────────────────────────── 跳过与安全 ───────────────────────────────

test('scanLibrary：坏 JSON / 缺字段 / root 逃逸都被跳过并计数，好记录照常出', async () => {
  const home = tmp('skip')
  const runtime = tmp('rt')
  const outside = tmp('outside')
  fs.mkdirSync(path.join(home, 'roots'), { recursive: true })
  makeManifest(runtime, 'page', { slug: 'page' })

  const goodRoot = makeRoot(home, 'roots/good', { marker: { type: 'page' }, next: 2 })
  writeRecord(home, { id: 'art_good', root: goodRoot, type: 'page', title: 'Good', updatedAt: '2026-11-26T10:00:00Z' })

  writeRawRecord(home, 'art_bad.json', '{"id":"art_bad",') // 坏 JSON
  writeJson(path.join(home, ARTIFACTS, 'art_bare.json'), { title: '没有 root/type' }) // 缺字段
  writeJson(path.join(home, ARTIFACTS, 'art_rel.json'), { id: 'art_rel', root: 'roots/rel', type: 'page' }) // 相对路径
  writeJson(path.join(home, ARTIFACTS, 'art_out.json'), { id: 'art_out', root: outside, type: 'page' }) // home 外
  // 符号链接逃逸：路径在 home 下，真实路径在外面
  fs.symlinkSync(outside, path.join(home, 'roots', 'escape'))
  writeJson(path.join(home, ARTIFACTS, 'art_escape.json'), { id: 'art_escape', root: path.join(home, 'roots', 'escape'), type: 'page' })

  // 噪声：不该进 skipped，也不该影响 items
  fs.writeFileSync(path.join(home, ARTIFACTS, 'notes.txt'), 'x')
  fs.writeFileSync(path.join(home, ARTIFACTS, '.hidden.json'), '{"id":"h"}')
  fs.mkdirSync(path.join(home, ARTIFACTS, 'art_dir.json'))

  const scan = await scanLibraryDetailed(home, runtime)
  assert.deepEqual(scan.items.map((i) => i.id), ['art_good'])
  const reasons = new Map(scan.skipped.map((s) => [s.file, s.reason]))
  assert.equal(reasons.get('art_bad.json'), 'bad-json')
  assert.equal(reasons.get('art_bare.json'), 'missing-field')
  assert.equal(reasons.get('art_rel.json'), 'missing-field', '相对 root 会让 realpath 校验失效 → 直接拒')
  assert.equal(reasons.get('art_out.json'), 'outside-home')
  assert.equal(reasons.get('art_escape.json'), 'outside-home', '符号链接逃逸必须判成 outside-home')
  assert.equal(reasons.has('notes.txt'), false)
  assert.equal(reasons.has('.hidden.json'), false)
  assert.equal(reasons.has('art_dir.json'), false)
  assert.equal(scan.skipped.length, 5)
})

test('scanLibraryDetailed：没建库是 missing，读不了是 unreadable（别都显示"暂无产物"）', async () => {
  const runtime = tmp('rt')
  const home = tmp('dirs')

  const missing = await scanLibraryDetailed(home, runtime)
  assert.equal(missing.recordsDir, 'missing')
  assert.deepEqual(missing.items, [])
  assert.deepEqual(missing.skipped, [])

  const dir = path.join(home, ARTIFACTS)
  fs.mkdirSync(dir, { recursive: true })
  fs.chmodSync(dir, 0o000)
  try {
    // root/ACL 环境里 chmod 挡不住，那就只能测 missing；能挡住的机器上必须严格判 unreadable。
    let permissionDenied = false
    try {
      fs.readdirSync(dir)
    } catch {
      permissionDenied = true
    }
    const unreadable = await scanLibraryDetailed(home, runtime)
    assert.equal(unreadable.items.length, 0)
    if (permissionDenied) assert.equal(unreadable.recordsDir, 'unreadable')
  } finally {
    fs.chmodSync(dir, 0o755)
  }
})

// ─────────────────────────────── 纯函数 ───────────────────────────────

test('versionOfIndex：next-1，缺 history/坏值一律 v1', () => {
  assert.equal(versionOfIndex({ format: 1, next: 8, base: {}, versions: [] }), 7)
  assert.equal(versionOfIndex({ next: 1 }), 1, '刚发布 v1 时 next=1 —— 不能算成 0')
  assert.equal(versionOfIndex({ next: 0 }), 1)
  assert.equal(versionOfIndex({ next: 2.9 }), 1, '非整数按整数部分算')
  assert.equal(versionOfIndex({ next: '5' }), 4, '字符串数字也认（手改过的 index）')
  assert.equal(versionOfIndex({ next: Number.NaN }), 1)
  assert.equal(versionOfIndex({ next: 'abc' }), 1)
  assert.equal(versionOfIndex({}), 1)
  assert.equal(versionOfIndex(null), 1)
  assert.equal(versionOfIndex('nope'), 1)
})

test('entryOfManifest：page → index.html；否则 detect[0]；缺/非法 → null', () => {
  assert.equal(entryOfManifest('page', null), 'index.html', 'page 没有 manifest')
  assert.equal(entryOfManifest('slides', { detect: ['project/deck.json'] }), 'project/deck.json')
  assert.equal(entryOfManifest('slides', { detect: ['./index.html'] }), 'index.html')
  assert.equal(entryOfManifest('slides', { detect: [] }), null)
  assert.equal(entryOfManifest('slides', {}), null)
  assert.equal(entryOfManifest('slides', null), null)
  assert.equal(entryOfManifest('slides', { detect: [42] }), null)
  assert.equal(entryOfManifest('slides', { detect: [''] }), null, '空串不是入口')
  assert.equal(entryOfManifest('slides', { detect: ['../etc/passwd'] }), null, '入口会被拼进视图 URL，不许上跳')
  assert.equal(entryOfManifest('slides', { detect: ['a/../../b'] }), null)
})

test('thumbUrl：v 进查询串并转义；没有时间戳时不拼空 ?v=', () => {
  assert.equal(thumbUrl('art_1', '2026-11-26T09:00:00Z'), 'hai-thumb://thumb/art_1?v=2026-11-26T09%3A00%3A00Z')
  assert.equal(thumbUrl('art_1', ''), 'hai-thumb://thumb/art_1')
  assert.equal(thumbUrl('art_1', null), 'hai-thumb://thumb/art_1')
  assert.equal(thumbUrl('art_1', undefined), 'hai-thumb://thumb/art_1')
  assert.equal(thumbUrl('a b?x=1', 'v'), 'hai-thumb://thumb/a%20b%3Fx%3D1?v=v', 'id 也要转义，不能注入查询串')
})

test('safeRoot：只认 home 之内；home 尾斜杠/自身都不误判', () => {
  const home = path.join(path.sep, 'Users', 'me')
  assert.equal(safeRoot(path.join(home, 'artifacts', 'x'), home), true)
  assert.equal(safeRoot(home, home), true, '等于 home 也算命中（§10.3）')
  assert.equal(safeRoot(path.join(home, 'a', 'b', 'c'), home), true)
  assert.equal(safeRoot(`${home}-evil/x`, home), false, '前缀相同但不是子目录')
  assert.equal(safeRoot(path.join(home, '..', 'other'), home), false)
  assert.equal(safeRoot(path.join(home, 'x'), `${home}${path.sep}`), true, 'home 带尾斜杠不能把一切判成逃逸')
  assert.equal(safeRoot(path.join(home, 'x'), '/'), true)
  assert.equal(safeRoot('relative/x', home), false, '相对路径不认')
  assert.equal(safeRoot(path.join(home, 'x'), 'relative'), false)
  assert.equal(safeRoot('', home), false)
  assert.equal(safeRoot(null, home), false)
})

test('parseRecord：字段归一化 + 三类拒绝（坏 JSON / 缺字段 / 非字符串）', () => {
  const ok = parseRecord(
    JSON.stringify({
      id: ' art_1 ',
      root: path.join(path.sep, 'tmp', 'r'),
      type: 'slides',
      title: 'T',
      project: ' /ws ',
      createdAt: '2026-11-20T10:00:00Z',
      contentAt: '2026-11-26T09:00:00Z',
      owner: { session: ' sess_1 ' },
    }),
  )
  assert.equal(ok.ok, true)
  if (ok.ok) {
    assert.deepEqual(ok.record, {
      id: 'art_1',
      type: 'slides',
      root: path.join(path.sep, 'tmp', 'r'),
      title: 'T',
      project: '/ws',
      createdAt: '2026-11-20T10:00:00Z',
      updatedAt: '2026-11-20T10:00:00Z', // 缺 updatedAt → 退回 createdAt（排序要有值）
      contentAt: '2026-11-26T09:00:00Z',
      ownerSession: 'sess_1',
    })
  }

  assert.deepEqual(parseRecord('{"id":"x",'), { ok: false, reason: 'bad-json' })
  assert.deepEqual(parseRecord(undefined), { ok: false, reason: 'bad-json' })
  assert.deepEqual(parseRecord(JSON.stringify({ id: 'x', type: 'page' })), { ok: false, reason: 'missing-field' })
  assert.deepEqual(
    parseRecord(JSON.stringify({ id: 'x', type: 'page', root: 'relative/path' })),
    { ok: false, reason: 'missing-field' },
    '相对 root 会按 cwd 解析，realpath 校验形同虚设',
  )
  assert.deepEqual(parseRecord(JSON.stringify([1, 2])), { ok: false, reason: 'missing-field' })

  // BOM：Windows 上手改过的记录会带，JSON.parse 会直接抛
  const bom = `\uFEFF${JSON.stringify({ id: 'art_bom', root: path.join(path.sep, 'tmp', 'bom'), type: 'page' })}`
  assert.equal(parseRecord(bom).ok, true)
})

test('recordOf：owner 容忍 {session} 与裸字符串；空 project → null', () => {
  const base = { id: 'a', root: path.join(path.sep, 'r'), type: 'page' }
  assert.equal(recordOf({ ...base, owner: 'sess_x' })?.ownerSession, 'sess_x')
  assert.equal(recordOf({ ...base, owner: { session: 'sess_y' } })?.ownerSession, 'sess_y')
  assert.equal(recordOf({ ...base, owner: null })?.ownerSession, null)
  assert.equal(recordOf({ ...base, owner: { session: '  ' } })?.ownerSession, null)
  assert.equal(recordOf({ ...base, project: '' })?.project, null)
  assert.equal(recordOf(null), null)
})

test('typeTitleOf：manifest 优先，marker 次之，最后退回 type（不维护类型名表）', () => {
  assert.equal(typeTitleOf('slides', null, { title: '幻灯片' }), '幻灯片')
  assert.equal(typeTitleOf('slides', { title: 'Marker 名' }, { title: '幻灯片' }), '幻灯片')
  assert.equal(typeTitleOf('slides', { title: 'Marker 名' }, null), 'Marker 名')
  assert.equal(typeTitleOf('slides', { type: 'slides' }, { detect: [] }), 'slides')
  assert.equal(typeTitleOf('custom-x', null, null), 'custom-x')
})

// ─────────────────────────────── watch ───────────────────────────────

test('watchLibrary：订阅后立刻落记录也能刷新（FSEvents 的 attach 窗口），事件合并，stop 之后静默', async () => {
  const home = tmp('watch')
  const runtime = tmp('rt')
  makeManifest(runtime, 'slides', { title: '幻灯片', detect: ['project/deck.json'] })
  fs.mkdirSync(path.join(home, ARTIFACTS), { recursive: true })
  fs.mkdirSync(path.join(home, THUMBS), { recursive: true })

  let calls = 0
  const stop = watchLibrary(home, () => {
    calls++
  })
  try {
    // 关键时序：**订阅之后同一 tick 就写**。macOS 的 FSEvents 会吞掉这个窗口里的写入，
    // 所以断言不能只看「有没有回调」，要看到回调时记录已经扫得到（catch-up 关掉了竞态）。
    const started = Date.now()
    for (let i = 0; i < 3; i++) {
      writeRawRecord(
        home,
        `art_w${i}.json`,
        JSON.stringify({ id: `art_w${i}`, root: path.join(home, 'roots', `w${i}`), type: 'slides', updatedAt: `2026-11-2${i}T00:00:00Z` }),
      )
    }
    await waitFor(() => calls >= 1, 3000, '写入记录后的 library:changed')
    const elapsed = Date.now() - started
    const burst = calls
    const items = await scanLibrary(home, runtime)
    assert.equal(items.length, 3, '回调时必须已经能扫到这三条 —— 否则页面永远停在空列表')

    // debounce：3 次写不能被当成 3 次刷新（fs.watch 一条记录能发好几个事件）
    assert.ok(burst <= 2, `3 次写应合并成 1~2 次回调，实际 ${burst}`)
    assert.ok(elapsed >= LIBRARY_WATCH_DEBOUNCE_MS - 100, `首次回调 ${elapsed}ms < debounce，说明没合并`)
    assert.ok(elapsed <= 3000, `首次回调 ${elapsed}ms，太慢`)

    stop()
    const frozen = calls
    writeRawRecord(home, 'art_late.json', JSON.stringify({ id: 'art_late', root: home, type: 'page' }))
    await sleep(LIBRARY_WATCH_DEBOUNCE_MS + 500)
    assert.equal(calls, frozen, 'stop 之后不许再回调')
  } finally {
    stop()
  }
})

test('watchLibrary：库目录还不存在时先盯 home，daemon 一建库就触发（否则首启页面永远空）', async () => {
  const home = tmp('watch-late')
  let calls = 0
  const stop = watchLibrary(home, () => {
    calls++
  })
  try {
    await sleep(LIBRARY_WATCH_DEBOUNCE_MS + 100)
    const beforeMkdir = calls

    fs.mkdirSync(path.join(home, ARTIFACTS), { recursive: true })
    fs.mkdirSync(path.join(home, THUMBS), { recursive: true })
    fs.writeFileSync(
      path.join(home, ARTIFACTS, 'art_first.json'),
      JSON.stringify({ id: 'art_first', root: path.join(home, 'roots', 'first'), type: 'page', updatedAt: '2026-11-26T10:00:00Z' }),
    )
    await waitFor(() => calls > beforeMkdir, 4000, '库目录建出来后的第一次回调')
  } finally {
    stop()
  }
})

// ─────────────────────────────── 性能 ───────────────────────────────

test('1k 条记录扫描 ≤1s（文档目标 250ms，这里钉的是"别退化成秒级"）', async (t) => {
  const home = tmp('perf')
  const runtime = tmp('rt')
  makeManifest(runtime, 'slides', { title: '幻灯片', detect: ['project/deck.json'] })

  // 20 个真实根共享给 1000 条记录：只考扫描成本（stat/realpath/读 marker+history），
  // 不把建 1000 个目录的时间算进来。
  const roots: string[] = []
  for (let i = 0; i < 20; i++) {
    roots.push(makeRoot(home, `roots/r${String(i).padStart(2, '0')}`, { marker: { type: 'slides' }, next: 3 }))
  }

  const total = 1000
  for (let i = 0; i < total; i++) {
    const id = `art_${String(i).padStart(4, '0')}`
    writeRawRecord(
      home,
      `${id}.json`,
      JSON.stringify({
        id,
        root: roots[i % roots.length],
        type: 'slides',
        title: `Item ${i}`,
        createdAt: '2026-11-20T10:00:00Z',
        updatedAt: `2026-11-26T10:00:${String(i % 60).padStart(2, '0')}Z`,
        contentAt: '2026-11-26T09:00:00Z',
      }),
    )
  }

  const started = Date.now()
  const items = await scanLibrary(home, runtime)
  const ms = Date.now() - started

  assert.equal(items.length, total)
  assert.equal(items[0].version, 2, '共享根的 history.next=3 → v2')
  t.diagnostic(`1k records scan: ${ms}ms`)
  assert.ok(ms <= 1000, `1k 条扫描 ${ms}ms，超过 1s 宽松线（文档目标 250ms）`)
})
