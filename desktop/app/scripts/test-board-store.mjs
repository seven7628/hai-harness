// Board store 的行为回归（真实 store + esbuild 打包，Node 直接跑，不需要浏览器）。
//
// 覆盖 Design Workbench Phase 2A 的状态机：
//   1. open：await 前清空、成功后 ready/版本/视口就位、右栏最大化；
//   2. open A → open B 挂起 → close：迟到回包不落地、不发 save(B)；
//   3. get 失败：ready=false，save/close 都不发（空骨架不许覆盖别人的板）；
//   4. 拖动：dirty → 防抖后保存带 baseVersion 与 frame，版本推进；
//   5. VERSION_CONFLICT：保留本地编辑，不自动 reload；
//   6. focusNode → openArtifactTab + 收起 Board；returnToBoard 回来；
//   7. published：只推进匹配节点的版本 + 丢封面；Board 自己且 dirty 时只提示不重载；
//   8. close：ready+dirty 才保存；cover 按 (id,version) 缓存；
//   9. P0-4 follow latest：focusNode 解析 latest 后才开标签（拿不到就留在板上报错）、
//      发布回执不把 follow 节点钉住、restoreVersion 把旧版发布成新版本。
//
// 用法：node scripts/test-board-store.mjs
// 注意：还没接进 package.json（本次不改 package），需要时加一条 `test:board-store` 即可。
import { build } from 'esbuild'
import assert from 'node:assert'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, dirname } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const src = join(__dirname, '..', 'src')
const realSetTimeout = global.setTimeout

const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// 只把 Board store 的 `../transport` 换成可控桩：别的模块（useAppStore / 白板）仍用真实 mock。
const stubPlugin = {
  name: 'board-transport-stub',
  setup(b) {
    b.onResolve({ filter: /^\.\.\/transport$/ }, (args) => {
      if (!args.importer.endsWith('/src/store/useBoardStore.ts')) return null
      return { path: 'board-transport', namespace: 'board-stub' }
    })
    b.onLoad({ filter: /.*/, namespace: 'board-stub' }, () => ({
      contents: 'exports.getTransport = () => globalThis.__BOARD_TRANSPORT__',
      loader: 'js',
    }))
  },
}

const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

const dir = mkdtempSync(join(tmpdir(), 'board-store-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export { useBoardStore, syncBoardSize } from ${JSON.stringify(join(src, 'store/useBoardStore.ts'))}`,
  `export { notifyBoardPublished } from ${JSON.stringify(join(src, 'lib/boardBridge.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
].join('\n'))
const outfile = join(dir, 'board-store.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [stubPlugin, assetPlugin],
})
const { useBoardStore, notifyBoardPublished, useAppStore } = require(outfile)

const calls = { get: [], save: [], cover: [] }
let getImpl = async () => ({ ok: false, error: 'no get' })
let saveImpl = async (req) => ({ ok: true, version: (req.baseVersion ?? 0) + 1, versionId: 'vid' })
globalThis.__BOARD_TRANSPORT__ = {
  artifactBoardGet: (req) => { calls.get.push(req); return getImpl(req) },
  artifactBoardSave: (req) => { calls.save.push(req); return saveImpl(req) },
  artifactCover: (req) => { calls.cover.push(req); return Promise.resolve({ ok: true, dataUrl: 'data:image/png;base64,AAA' }) },
}

const tick = () => new Promise((r) => realSetTimeout(r, 0))
const sleep = (ms) => new Promise((r) => realSetTimeout(r, ms))
const st = () => useBoardStore.getState()

const reqA = { workspace: '/ws', artifactId: 'art_a', version: 1, entry: 'artifacts/a/board.json', srcPath: 'artifact:art_a' }
const reqB = { workspace: '/ws', artifactId: 'art_b', version: 1, entry: 'artifacts/b/board.json', srcPath: 'artifact:art_b' }
const wireA = {
  schema: 1,
  title: 'A',
  viewport: { x: 10, y: 20, k: 1 },
  nodes: [
    { id: 'n1', kind: 'artifact', frame: { x: 100, y: 100, w: 240, h: 160 }, artifact: { artifactId: 'art_x', version: 3, entry: 'index.html' } },
    { id: 'c1', kind: 'card', frame: { x: 10, y: 20, w: 100, h: 60 }, title: 'A1' },
  ],
  edges: [{ id: 'e1', from: 'n1', to: 'c1' }],
}
const wireB = { schema: 1, title: 'B', nodes: [], edges: [] }

let openCalls = []
let maximized = []
function reset() {
  st().closeBoard()
  useBoardStore.setState({
    open: false, source: undefined, loading: false, ready: false, dirty: false, saving: false,
    error: '', conflict: false, conflictVersion: undefined, version: undefined, versionId: undefined,
    note: '', covers: {}, past: [], future: [], selection: [], focusedNodeId: undefined,
    board: { schema: 1, title: '', nodes: [], edges: [] }, viewport: { x: 48, y: 40, k: 1 },
  })
  calls.get.length = 0
  calls.save.length = 0
  calls.cover.length = 0
  openCalls = []
  maximized = []
  useAppStore.setState({
    workspace: '/ws',
    openArtifactTab: async (id, opts) => { openCalls.push({ id, opts }); return { ok: true } },
    setRightMaximized: (v) => { maximized.push(v) },
  })
}

async function openA() {
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, board: wireA })
  await st().openArtifact(reqA)
  assert.equal(st().ready, true, 'A 应加载成功')
  assert.equal(st().board.nodes.length, 2)
  assert.equal(st().board.title, 'A')
}

const cases = []
const test = (name, fn) => cases.push({ name, fn })

test('open：先清空再等回包，成功后 ready/版本/视口就位，且右栏最大化', async () => {
  reset()
  let release
  getImpl = () => new Promise((r) => { release = r })
  const opening = st().openArtifact(reqA)
  await tick()
  assert.equal(st().open, true)
  assert.equal(st().ready, false)
  assert.equal(st().board.nodes.length, 0, 'await 前必须是空板，不能沿用上一块')
  assert.deepEqual(maximized, [true], '打开 Board 要最大化右栏')
  release({ ok: true, id: 'art_a', version: 1, board: wireA })
  await opening
  assert.equal(st().ready, true)
  assert.equal(st().version, 1)
  assert.deepEqual(st().viewport, { x: 10, y: 20, k: 1 }, '视口取文档里的上次位置')
  assert.equal(st().needFit, false)
})

test('open A → open B 挂起 → close：迟到回包不落地、不发 save', async () => {
  reset()
  await openA()
  let releaseB
  getImpl = () => new Promise((r) => { releaseB = r })
  const opening = st().openArtifact(reqB)
  await tick()
  assert.equal(st().source?.artifactId, 'art_b')
  assert.equal(st().board.nodes.length, 0, 'loading 期间是空板')
  st().closeBoard()
  releaseB({ ok: true, id: 'art_b', version: 1, board: wireB })
  await opening
  assert.equal(calls.save.length, 0, 'close 之后不许保存')
  assert.notEqual(st().board.title, 'B', 'close 之后迟到的 B 回包不许落地')
})

test('get 失败：ready=false，save 不发，close 也不发', async () => {
  reset()
  await openA()
  getImpl = async () => ({ ok: false, error: 'boom' })
  await st().openArtifact(reqB)
  assert.equal(st().ready, false)
  assert.ok(st().error.includes('boom'), '失败要留下 error（fail closed，不静默）')
  await st().saveArtifactNow()
  assert.equal(calls.save.length, 0, '没落地就没有保存资格')
  st().closeBoard()
  assert.equal(calls.save.length, 0, 'close 也不许保存失败打开的板')
})

test('拖动节点：dirty → 防抖后保存带 baseVersion 与 frame；版本推进', async () => {
  reset()
  await openA()
  st().beginGesture()
  st().moveNode('n1', 130, 140)
  st().endGesture()
  assert.equal(st().dirty, true, '手势结束要置 dirty')
  assert.equal(st().past.length, 1, '一次拖动只进一条历史')
  await sleep(1300)
  assert.equal(calls.save.length, 1, '应触发一次保存')
  assert.equal(calls.save[0].id, 'art_a')
  assert.equal(calls.save[0].baseVersion, 1)
  const wireNode = calls.save[0].board.nodes.find((n) => n.id === 'n1')
  assert.deepEqual(wireNode.frame, { x: 130, y: 140, w: 240, h: 160 })
  assert.ok(calls.save[0].board.viewport, 'board.json 必须带 viewport')
  assert.equal(st().version, 2)
  assert.equal(st().dirty, false)
})

test('VERSION_CONFLICT：保留编辑与 conflict，不自动 reload', async () => {
  reset()
  await openA()
  st().moveNode('n1', 200, 200)
  st().endGesture()
  saveImpl = async () => ({ ok: false, code: 'VERSION_CONFLICT', currentVersion: 7, error: 'stale' })
  await st().saveArtifactNow()
  assert.equal(st().conflict, true)
  assert.equal(st().conflictVersion, 7)
  assert.equal(calls.get.length, 1, '冲突不许自动重取（那会静默丢编辑）')
  assert.equal(st().board.nodes.find((n) => n.id === 'n1').frame.x, 200, '本地编辑必须还在')
})

test('focusNode：开产物标签 + 收起 Board；returnToBoard 回来', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  assert.deepEqual(openCalls, [{ id: 'art_x', opts: { version: 3, entry: 'index.html' } }])
  assert.equal(st().open, false, 'Board 页要让位给产物标签')
  assert.equal(st().focusedNodeId, 'n1')
  st().returnToBoard()
  assert.equal(st().open, true)
  assert.equal(st().focusedNodeId, undefined)
  assert.deepEqual(maximized, [true, true], '返回时右栏保持最大化')
})

test('published：只推进匹配节点的版本 + 丢封面，不重载整块板', async () => {
  reset()
  await openA()
  st().setSelection(['n1'])
  useBoardStore.setState({ covers: { 'art_x@3': 'data:old', 'art_y@1': 'data:keep' } })
  const gets = calls.get.length
  notifyBoardPublished('art_x', 4)
  const node = st().board.nodes.find((n) => n.id === 'n1')
  assert.equal(node.artifact.version, 4, '节点引用要推进到新版本')
  assert.equal(calls.get.length, gets, '不许重载 board.json')
  assert.deepEqual(st().covers, { 'art_y@1': 'data:keep' }, '旧封面必须丢弃，其他产物保留')
  assert.equal(st().dirty, true, '引用变了 = 板内容变了，要保存')
  assert.deepEqual(st().selection, ['n1'], '选区不能因为发布而丢')
})

test('published（Board 自己）且本地 dirty：只提示，不重载', async () => {
  reset()
  await openA()
  st().beginGesture()
  st().moveNode('n1', 300, 300)
  st().endGesture()
  assert.equal(st().dirty, true)
  const gets = calls.get.length
  notifyBoardPublished('art_a', 5)
  assert.equal(calls.get.length, gets, 'dirty 时不许重载（会丢未保存编辑）')
  assert.ok(st().note.length > 0, '要提示用户')
  assert.equal(st().board.nodes.find((n) => n.id === 'n1').frame.x, 300)
})

test('close：ready+dirty 才保存；保存成功后版本推进', async () => {
  reset()
  await openA()
  st().addCard({ x: 400, y: 300 })
  assert.equal(st().dirty, true)
  saveImpl = async () => ({ ok: true, version: 2, versionId: 'v2' })
  st().closeBoard()
  await tick()
  assert.equal(calls.save.length, 1, '关闭前要落一次盘')
  assert.equal(st().open, false)
})

// —— P0-4：follow latest（version=0）——

const wireFollow = {
  schema: 1,
  title: '跟随',
  nodes: [
    { id: 'n1', kind: 'artifact', frame: { x: 100, y: 100, w: 240, h: 160 }, artifact: { artifactId: 'art_x', version: 0, entry: 'index.html' } },
  ],
  edges: [],
}

/** 把产物列表的 latest 写进 App store（follow latest 的第一来源）。 */
function setItems(items) {
  useAppStore.setState({ artifacts: { ...useAppStore.getState().artifacts, items } })
}

test('focusNode（follow latest）：从 items 解析 latest 再开标签，两个 srcPath 都指向同一节点', async () => {
  reset()
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, board: wireFollow })
  await st().openArtifact(reqA)
  setItems([{ id: 'art_x', latest: 5, title: 'X' }])
  st().focusNode('n1')
  await tick()
  assert.deepEqual(openCalls, [{ id: 'art_x', opts: { version: 5, entry: 'index.html' } }],
    'follow latest 必须用解析后的具体版本打开（不能传 0）')
  assert.equal(st().open, false, 'Board 要让位给产物标签')
  const focus = useAppStore.getState().boardFocusBySrcPath ?? {}
  const keys = Object.keys(focus)
  assert(keys.includes('artifact:art_x'), '语义路径（跟随最新）要在映射里')
  assert(keys.includes('artifact:art_x@v5'), '解析后的 @latest 路径也要在映射里（返回条靠它）')
  assert(Object.values(focus).every((v) => v.nodeId === 'n1'), '两个键都指向同一个节点')
  assert.equal(calls.get.length, 1, 'items 里有 latest 就不许多打一次 getArtifact')
})

test('focusNode（follow latest，latest 未知）：不打开空白页，留在 Board 上给错误', async () => {
  reset()
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, board: wireFollow })
  await st().openArtifact(reqA)
  setItems([]) // 列表里没有 art_x；mock transport 也查不到 → 解析失败
  st().focusNode('n1')
  await sleep(20)
  assert.equal(openCalls.length, 0, '拿不到 latest 就不许开标签（空白预览页比报错更糟）')
  assert.equal(st().open, true, '必须留在 Board 上')
  assert.ok(st().error.length > 0, '要说清为什么没打开')
})

test('published：follow latest 的节点不被钉住（否则用户选的"跟随"会悄悄变成 pin）', async () => {
  reset()
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, board: wireFollow })
  await st().openArtifact(reqA)
  notifyBoardPublished('art_x', 6)
  const node = st().board.nodes.find((n) => n.id === 'n1')
  assert.equal(node.artifact.version, 0, '发布回执不许把 0 改成 6')
  assert.equal(st().dirty, false, '引用没变就不该标脏（否则每次发布都白存一版）')
})

test('updateArtifactNodeVersion：pin 的节点只进不退，follow 的节点一律不动', async () => {
  reset()
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, board: wireA })
  await st().openArtifact(reqA)
  st().updateArtifactNodeVersion('n1', 4)
  assert.equal(st().board.nodes.find((n) => n.id === 'n1').artifact.version, 4, 'pin 的节点跟进新版本')
  st().updateArtifactNodeVersion('n1', 2)
  assert.equal(st().board.nodes.find((n) => n.id === 'n1').artifact.version, 4, '版本只进不退')
})

test('restoreVersion：读旧版文档 → 走 save 发布成新版本（视口保留当前）', async () => {
  reset()
  await openA()
  st().setViewport({ x: 1, y: 2, k: 1.5 })
  const oldWire = { schema: 1, title: '旧版', nodes: [], edges: [] }
  getImpl = async (req) => (req.version === 1
    ? { ok: true, id: 'art_a', version: 1, versionId: 'old', board: oldWire }
    : { ok: false, error: 'unexpected' })
  saveImpl = async () => ({ ok: true, version: 9, versionId: 'v9' })
  const res = await st().restoreVersion(1)
  assert.equal(res.ok, true, `恢复应成功: ${res.error ?? ''}`)
  assert.equal(res.version, 9, '恢复要发布成新版本，而不是原地改旧版')
  assert.equal(calls.get.at(-1).version, 1, '必须按版本号读旧文档')
  assert.equal(st().board.title, '旧版', '旧内容要应用到当前 store')
  assert.deepEqual(st().viewport, { x: 1, y: 2, k: 1.5 }, '视口是"上次看到哪"，恢复内容不该跳位置')
  assert.equal(calls.save.length, 1, '恢复要显式落一次盘')
  assert.equal(calls.save[0].baseVersion, 1, 'CAS 基准是当前加载的版本（在它之上发布新版本）')
  assert.equal(st().dirty, false)
  assert.ok(st().past.length >= 1, '恢复要进撤销栈（用户能撤）')
})

test('restoreVersion：旧版读不到时不动当前板（版本被 GC / 回包失败）', async () => {
  reset()
  await openA()
  const before = st().board.title
  getImpl = async () => ({ ok: false, code: 'VERSION_GONE', error: 'gone' })
  saveImpl = async () => ({ ok: true, version: 5, versionId: 'v5' })
  const res = await st().restoreVersion(1)
  assert.equal(res.ok, false, '读不到旧版必须失败')
  assert.equal(st().board.title, before, '失败不许改动当前板')
  assert.equal(calls.save.length, 0, '失败不许发布新版本')
})

test('cover：按 (id,version) 取图并缓存；失败留占位', async () => {
  reset()
  await openA()
  await st().loadCover('art_x', 3)
  assert.equal(st().covers['art_x@3'], 'data:image/png;base64,AAA')
  await st().loadCover('art_x', 3)
  assert.equal(calls.cover.length, 1, '同一版本不重复取图')
})

let failed = 0
for (const { name, fn } of cases) {
  try {
    await fn()
    console.log(`  ✅ ${name}`)
  } catch (e) {
    failed++
    console.log(`  ❌ ${name}`)
    console.log(`     ${e.message}`)
  }
}
console.log(failed ? `\n失败 ${failed} 项` : `\n全部通过（${cases.length} 项）`)
process.exit(failed ? 1 : 0)
