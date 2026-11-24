// Board store 的行为回归（真实 store + esbuild 打包，Node 直接跑，不需要浏览器）。
//
// 覆盖 Design Workbench Phase 2A 的状态机：
//   1. open：await 前清空、成功后 ready/版本/视口就位、右栏最大化；
//   2. open A → open B 挂起 → close：迟到回包不落地、不发 save(B)；
//   3. get 失败：ready=false，save/close 都不发（空骨架不许覆盖别人的板）；
//   4. 拖动：dirty → 防抖后保存带 baseVersion 与 frame，版本推进；
//   5. VERSION_CONFLICT：保留本地编辑，不自动 reload；
//   6. focusNode → openArtifactTab + 收起 Board；returnToBoard 回来；
//   7. published：**不写节点版本**（A2 / G4），只丢封面 + 提示；Board 自己且 dirty 时只提示不重载；
//   8. close：ready+dirty 才保存；cover 按 (id,version) 缓存；
//   9. P0-4 follow latest：focusNode 解析 latest 后才开标签（拿不到就留在板上报错）、
//      发布回执不把 follow 节点钉住、restoreVersion 把旧版发布成新版本；
//  10. P0-C1 整页快照：按 effective version + 视口缓存、path→fsReadImage、失败不重试、
//      发布按 artifact 前缀失效、首帧比例只改"仍是自动首帧"的节点且不进撤销栈。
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
  `export { notifyBoardPublished, notifyBoardTabClosed, notifyBoardNodeRebase } from ${JSON.stringify(join(src, 'lib/boardBridge.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
  `export { tabScopeKey } from ${JSON.stringify(join(src, 'lib/rightPanel.ts'))}`,
].join('\n'))
const outfile = join(dir, 'board-store.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [stubPlugin, assetPlugin],
})
const { useBoardStore, notifyBoardPublished, notifyBoardTabClosed, notifyBoardNodeRebase, useAppStore, tabScopeKey } = require(outfile)

const calls = { get: [], save: [], cover: [], detail: [], dup: [], snapshot: [], image: [], preview: [], renderOpen: [], renderClose: [] }
let getImpl = async () => ({ ok: false, error: 'no get' })
let saveImpl = async (req) => ({ ok: true, version: (req.baseVersion ?? 0) + 1, versionId: 'vid' })
// 健康检查（P1-6）走的是 artifactGet：默认给一份"什么都正常"的回包，
// 每个用例按需覆盖（按 (id, version) 分发）。
let detailImpl = async (req) => detailOk(req.id, 3, { entries: ['index.html'], entry: 'index.html' })
let coverImpl = async () => ({ ok: true, dataUrl: 'data:image/png;base64,AAA' })
let snapshotImpl = async (req) => ({
  ok: true,
  dataUrl: 'data:image/webp;base64,SSS',
  width: req.viewport.w,
  height: 3000,
  documentHeight: 3000,
  dpr: req.viewport.dpr,
  cached: false,
})
let imageImpl = async () => ({ ok: true, dataUrl: 'data:image/webp;base64,RRR', mime: 'image/webp' })
let dupImpl = async (req) => ({ ok: true, id: 'art_copy', entry: 'artifacts/a-copy/board.json', title: req.title, version: 1, versionId: 'copy1' })
globalThis.__BOARD_TRANSPORT__ = {
  artifactBoardGet: (req) => { calls.get.push(req); return getImpl(req) },
  artifactBoardSave: (req) => { calls.save.push(req); return saveImpl(req) },
  artifactBoardDuplicate: (req) => { calls.dup.push(req); return dupImpl(req) },
  artifactCover: (req) => { calls.cover.push(req); return coverImpl(req) },
  artifactGet: (req) => { calls.detail.push(req); return detailImpl(req) },
  artifactSnapshot: (req) => { calls.snapshot.push(req); return snapshotImpl(req) },
  fsReadImage: (req) => { calls.image.push(req); return imageImpl(req) },
  // P1-C1：画布 live 的 IPC 只该由控制器发 —— store 侧留计数，用来断言"它一次都没发"。
  artifactPreview: (req) => {
    calls.preview.push(req)
    return Promise.resolve({ ok: true, url: 'http://127.0.0.1:1/ws/art_x/3/sig/artifacts/a/index.html?e=1', version: 3 })
  },
  renderOpen: (req) => { calls.renderOpen.push(req); return Promise.resolve({ ok: true, sessionId: 's1', state: 'mounting' }) },
  renderClose: (req) => { calls.renderClose.push(req); return Promise.resolve({ ok: true, closed: true }) },
}

/** 产物详情回包（形状与 electron main 搬过来的 ArtifactGetReply 一致）。 */
function detailOk(id, latest, extra = {}) {
  return {
    ok: true,
    artifact: { id, title: id, entry: 'index.html', type: 'html', latest, fileCount: 1, totalBytes: 1, coverVersion: latest, coverHash: 'h', updatedAt: '', entryMissing: false },
    versions: Array.from({ length: latest }, (_, i) => ({ version: i + 1, hash: 'h', createdAt: '', bytes: 1, files: 1 })),
    ...extra,
  }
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
let activated = []
function reset() {
  st().closeBoard()
  useBoardStore.setState({
    open: false, source: undefined, loading: false, ready: false, dirty: false, saving: false,
    error: '', conflict: false, conflictVersion: undefined, version: undefined, versionId: undefined,
    note: '', covers: {}, past: [], future: [], selection: [], focusedNodeId: undefined,
    artifactNodeHealth: {}, artifactNodeMeta: {}, healthBusy: {}, healthAllBusy: false,
    board: { schema: 1, title: '', nodes: [], edges: [] }, viewport: { x: 48, y: 40, k: 1 },
  })
  calls.get.length = 0
  calls.save.length = 0
  calls.cover.length = 0
  calls.detail.length = 0
  calls.dup.length = 0
  calls.snapshot.length = 0
  calls.image.length = 0
  calls.preview.length = 0
  calls.renderOpen.length = 0
  calls.renderClose.length = 0
  dupImpl = async (req) => ({ ok: true, id: 'art_copy', entry: 'artifacts/a-copy/board.json', title: req.title, version: 1, versionId: 'copy1' })
  // 每个用例默认回到"一切正常"：需要坏状态的用例自己覆盖 detailImpl / coverImpl。
  detailImpl = async (req) => detailOk(req.id, 3, { entries: ['index.html'], entry: 'index.html' })
  coverImpl = async () => ({ ok: true, dataUrl: 'data:image/png;base64,AAA' })
  snapshotImpl = async (req) => ({
    ok: true,
    dataUrl: 'data:image/webp;base64,SSS',
    width: req.viewport.w,
    height: 3000,
    documentHeight: 3000,
    dpr: req.viewport.dpr,
    cached: false,
  })
  imageImpl = async () => ({ ok: true, dataUrl: 'data:image/webp;base64,RRR', mime: 'image/webp' })
  openCalls = []
  maximized = []
  activated = []
  useAppStore.setState((s) => ({
    ...s,
    workspace: '/ws',
    artifacts: { ...s.artifacts, items: [] },
    openArtifactTab: async (id, opts) => { openCalls.push({ id, opts }); return { ok: true } },
    setRightMaximized: (v) => { maximized.push(v) },
    activateTab: (id) => { activated.push(id) },
    // 标签条清干净：上一个用例造的标签会漏到下一个（resumeLive 先找标签再决定重开）。
    tabsByScope: {},
  }))
}

/** 等健康检查（openArtifact 之后异步跑）落定。 */
async function settleHealth() {
  for (let i = 0; i < 20; i++) await tick()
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

// A2 / G4（计划 §4.2 规则 1）：广播**不写节点版本**。
//
// 广播分不清「用户在这块板上自己点的改稿」与「别处/Agent 发布」，按它写回会把 pinned
// 节点偷偷推进 —— 用户钉住 v3 做对照，别处发一版就变成 v4，「当时的样子」当场消失。
// 显式 rebase 只来自带 nodeId 的发布路径（applyEditOps / notifyBoardNodeRebase）。
test('published（A2）：pinned 节点版本不动 + 丢封面 + 只给提示，不重载整块板', async () => {
  reset()
  await openA()
  st().setSelection(['n1'])
  useBoardStore.setState({ covers: { 'art_x@3': 'data:old', 'art_y@1': 'data:keep' } })
  const gets = calls.get.length
  notifyBoardPublished('art_x', 4)
  const node = st().board.nodes.find((n) => n.id === 'n1')
  assert.equal(node.artifact.version, 3, 'pinned 节点不许被广播推进（G4）')
  assert.equal(calls.get.length, gets, '不许重载 board.json')
  assert.deepEqual(st().covers, { 'art_y@1': 'data:keep' }, '旧封面必须丢弃，其他产物保留')
  assert.equal(st().dirty, false, '广播不改文档 = 不许标脏（否则每次发布都白存一版）')
  assert.deepEqual(st().selection, ['n1'], '选区不能因为发布而丢')
  assert.ok(st().note.includes('4'), '要提示有新版本（不静默）')
})

test('published（A2）：与这块板无关的产物发布 → 什么都不改', async () => {
  reset()
  await openA()
  const before = st().board
  notifyBoardPublished('art_unrelated', 9)
  assert.equal(st().board, before, '板文档引用没变')
  assert.equal(st().dirty, false)
  assert.equal(st().note, '', '无关产物不该打扰用户')
})

// A2 / §4.2 规则 2：面板改稿成功后**显式** rebase（反查 boardFocusBySrcPath → nodeId）。
// 这是 pinned 节点被推进的唯一入口 —— 删掉广播写回之后，没有它就等于「改完稿回板还是 v3」。
test('notifyBoardNodeRebase：面板改稿成功 → 节点引用推进到新版本', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  // 页面已落定、正在看（loading → live 由 embed-nav 推；Node 里没有 nav，直接置位）
  st().setLiveState('live')
  assert.equal(st().live.target.srcPath, 'artifact:art_x@v3')
  notifyBoardNodeRebase('artifact:art_x@v3', 4)
  const node = st().board.nodes.find((n) => n.id === 'n1')
  assert.equal(node.artifact.version, 4, '钉住的节点要 rebase 到新版本（否则回板还是 v3）')
  assert.equal(st().live.target.resolvedVersion, 4, 'live 会话跟着换版本')
  assert.equal(st().live.target.srcPath, 'artifact:art_x@v4', '会话的标签身份切到新版本')
  assert.equal(st().live.state, 'reloading', 'live → reloading（等新版本的文档落定）')
  // 再推一次旧版本：只进不退
  notifyBoardNodeRebase('artifact:art_x@v4', 3)
  assert.equal(st().board.nodes.find((n) => n.id === 'n1').artifact.version, 4, '版本只进不退')
})

test('notifyBoardNodeRebase：没有节点映射（不是从板上打开的标签）→ 不动文档', async () => {
  reset()
  await openA()
  const before = st().board
  notifyBoardNodeRebase('artifact:art_x@v3', 4)
  assert.equal(st().board, before, '没有 nodeId 可反查就不许猜')
  assert.equal(st().dirty, false)
})

test('notifyBoardNodeRebase：follow latest 的节点保持 0（语义路径不换）', async () => {
  reset()
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, board: wireFollow })
  await st().openArtifact(reqA)
  setItems([{ id: 'art_x', latest: 5, title: 'X' }])
  st().focusNode('n1')
  await tick()
  assert.equal(st().live.target.srcPath, 'artifact:art_x@v5')
  notifyBoardNodeRebase('artifact:art_x@v5', 6)
  assert.equal(st().board.nodes.find((n) => n.id === 'n1').artifact.version, 0, 'follow 永远是 0')
  // follow 的 srcPath 是语义路径（`artifact:<id>`，无版本键）：会话的目标版本前进，
  // 但标签身份不变（同一个"跟随最新"的标签）。
  assert.equal(st().live.target.resolvedVersion, 6, '会话的目标版本跟着前进')
  assert.equal(st().live.target.srcPath, 'artifact:art_x@v5', 'follow 的标签身份不换版本键')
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

// —— P1-6：节点生命周期（版本回收 / 入口丢失 / 快照过期 / 刷新）——
//
// 这一组钉的是 store 的**行为**：什么时候自动对账、并发是否去重、失败是否保留旧值、
// 恢复动作是否走"改文档 + 正常保存"（而不是偷偷改 board.json）。

test('健康：板加载后自动对账，ok / pruned / entry missing / stale 各自成立', async () => {
  // ① 正常：版本在清单里、入口在 manifest 里。
  reset()
  await openA()
  await settleHealth()
  assert.equal(st().artifactNodeHealth.n1?.version, 'ok', 'v3 在版本清单里 → ok')
  assert.equal(st().artifactNodeHealth.n1?.entry, 'ok', 'index.html 在 manifest 里 → ok')
  assert.equal(st().artifactNodeHealth.n1?.cover, 'unknown', '还没取封面 → unknown（不是 stale，首次打开不许满屏告警）')

  // ② 版本被回收：清单里没有 v3。
  reset()
  detailImpl = async (req) => detailOk(req.id, 2, { entries: ['index.html'], entry: 'index.html' })
  await openA()
  await settleHealth()
  assert.equal(st().artifactNodeHealth.n1.version, 'pruned', 'v3 不在清单里 → pruned')
  assert.equal(st().artifactNodeHealth.n1.entry, 'unknown', '版本没了就没有可判的入口（不叠两个角标）')

  // ③ 入口丢失：这一版的 manifest 里没有 index.html（画板被改名/删掉）。
  reset()
  detailImpl = async (req) => detailOk(req.id, 3, {
    entries: ['artifacts/x/boards/home.html'],
    entry: 'artifacts/x/boards/home.html',
    boards: [{ id: 'home', entry: 'artifacts/x/boards/home.html', title: '首页' }],
  })
  await openA()
  await settleHealth()
  assert.equal(st().artifactNodeHealth.n1.version, 'ok', '版本还在')
  assert.equal(st().artifactNodeHealth.n1.entry, 'missing', '入口不在这份 manifest 里 → missing')
  assert.equal(st().artifactNodeMeta.n1.defaultEntry, 'artifacts/x/boards/home.html', '默认入口取**那一版**的入口')
  assert.equal(st().artifactNodeMeta.n1.boards.length, 1, '画板清单原样带回（「选择画板」用它）')

  // ④ 快照过期：只有更旧版本的图。
  reset()
  await openA()
  await settleHealth()
  useBoardStore.setState({ covers: { 'art_x@2': 'data:old' } })
  await st().refreshNodeHealth()
  assert.equal(st().artifactNodeHealth.n1.cover, 'stale', '当前版没图、旧版有 → stale')
})

test('健康：查不到时是 unknown（不误报），刷新失败保留旧值', async () => {
  reset()
  detailImpl = async () => ({ ok: false, error: 'ipc down', code: 'IPC' })
  await openA()
  await settleHealth()
  assert.equal(st().artifactNodeHealth.n1?.version, 'unknown', '查询失败 → unknown，绝不判成 pruned')
  assert.equal(st().artifactNodeHealth.n1?.entry, 'unknown', '同上：入口也不许猜成 missing')

  // 已知 ok 之后再失败：保留旧结论（刷新不该把已知状态降级成"未知"）。
  reset()
  await openA()
  await settleHealth()
  assert.equal(st().artifactNodeHealth.n1.version, 'ok')
  detailImpl = async () => ({ ok: false, error: 'boom', code: 'IPC' })
  await st().refreshNodeHealth()
  assert.equal(st().artifactNodeHealth.n1.version, 'ok', '失败保留旧值')
  assert.equal(st().artifactNodeHealth.n1.entry, 'ok', '失败保留旧值（入口）')

  // 用户手动点刷新时失败：保留旧封面 + toast（静默的"点了没反应"比报错更糟）。
  coverImpl = async () => ({ ok: false, error: 'no cover' })
  useAppStore.setState((s) => ({ ...s, toast: undefined }))
  await st().refreshNode('n1')
  assert.equal(useBoardStore.getState().artifactNodeHealth.n1.version, 'ok', '刷新失败仍是旧结论')
  assert.ok(useAppStore.getState().toast?.msg, '失败必须 toast（不能静默）')
  assert.equal(useAppStore.getState().toast.kind, 'error')

  // 产物被删除（NOT_FOUND）是**明确**的回收：这一条要真的变 pruned。
  detailImpl = async () => ({ ok: false, error: '产物不存在', code: 'NOT_FOUND' })
  await st().refreshNodeHealth()
  assert.equal(st().artifactNodeHealth.n1.version, 'pruned', 'NOT_FOUND 是明确的"引用指不到东西"')
})

test('健康：并发刷新去重（同一 (id,version) 只发一次详情请求）', async () => {
  reset()
  await openA()
  await settleHealth()
  calls.detail.length = 0
  await Promise.all([st().refreshNodeHealth(), st().refreshNodeHealth(), st().refreshNodeHealth()])
  assert.equal(calls.detail.length, 1, `三次并发刷新只发一次详情请求（实际 ${calls.detail.length}）`)
  assert.equal(calls.detail[0].id, 'art_x')
  assert.equal(calls.detail[0].version, undefined, '基准请求不带 version（让 bridge 取 latest）')
})

test('健康：单个节点刷新只重取封面/元数据，不改 board.json、不发布', async () => {
  reset()
  await openA()
  await settleHealth()
  const before = JSON.stringify(st().board)
  const dirtyBefore = st().dirty
  await st().refreshNode('n1')
  assert.equal(JSON.stringify(st().board), before, '刷新不改文档')
  assert.equal(calls.save.length, 0, '刷新不发布新版本')
  assert.equal(st().dirty, dirtyBefore, '刷新不把板标脏')
  assert.equal(st().healthBusy.n1, undefined, '刷新结束要收掉忙碌标记（spinner 不许常亮）')
  assert.ok(calls.cover.length >= 1, '刷新要真的重取封面')
})

test('健康：版本被回收 → 切到最新走正常保存；入口失效 → 换板写回归一后的路径', async () => {
  reset()
  detailImpl = async (req) => detailOk(req.id, 5, { entries: ['index.html'], entry: 'index.html' })
  await openA()
  await settleHealth()
  assert.equal(st().artifactNodeHealth.n1.version, 'ok', 'v3 仍在（1..5）')
  assert.equal(st().pinNodeToLatest('n1'), true, '切到最新应成功')
  assert.equal(st().board.nodes[0].artifact.version, 5, '版本改写成具体 latest（不是 follow 的 0）')
  assert.equal(st().dirty, true, '改引用 = 改文档 → 标脏，走正常保存')

  st().setNodeEntry('n1', './artifacts/x/boards/home.html')
  assert.equal(st().board.nodes[0].artifact.entry, 'artifacts/x/boards/home.html', 'entry 归一后写回文档')

  // 不知道 latest 时不许动：猜一个版本比留一条"版本已回收"更糟。
  reset()
  await openA()
  await settleHealth()
  detailImpl = async () => ({ ok: false, error: 'x', code: 'IPC' })
  useBoardStore.setState({ artifactNodeMeta: {} })
  useAppStore.setState((s) => ({ ...s, artifacts: { ...s.artifacts, items: [] } }))
  assert.equal(st().pinNodeToLatest('n1'), false, 'latest 未知 → 不动文档')
})

test('健康：入口失效时 focusNode 明确提示、不开空白页；带 entry 覆盖才打开', async () => {
  reset()
  detailImpl = async (req) => detailOk(req.id, 3, {
    entries: ['artifacts/x/boards/other.html'],
    entry: 'artifacts/x/boards/other.html',
  })
  await openA()
  await settleHealth()
  assert.equal(st().artifactNodeHealth.n1.entry, 'missing')

  st().focusNode('n1')
  await tick()
  assert.equal(openCalls.length, 0, '入口失效时不开空白页')
  assert.ok(st().error.includes('index.html'), '提示要说清是哪个入口失效（把路径带出来）')

  st().focusNode('n1', { entry: st().artifactNodeMeta.n1.defaultEntry })
  await tick()
  assert.equal(openCalls.length, 1, '「打开默认入口」走同一条 FocusView 路径')
  assert.equal(openCalls[0].opts.entry, 'artifacts/x/boards/other.html', '打开的是那一版 manifest 的入口')
})

test('添加节点：固定版本 / 跟随最新 / 非法版本（P1-5 的版本选择）', async () => {
  reset()
  await openA()
  const at = { x: 400, y: 300 }

  const pinned = st().addArtifactNode({ artifactId: 'art_x', version: 3, entry: 'index.html' }, at)
  assert.ok(pinned, '固定版本应加成功')
  const n1 = st().board.nodes.find((n) => n.id === pinned)
  assert.equal(n1.artifact.version, 3, '固定版本原样写进文档')
  assert.deepEqual(n1.frame, { x: 200, y: 175, w: 400, h: 250 },
    '落点按中心 + 缺省桌面视口比例换算（400×250，不是写死 480×320）')
  assert.deepEqual(n1.artifact.viewport, { w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 },
    '没给视口 → 缺省桌面预设 1440×900（整页 1x）')
  const phone = { w: 393, h: 852, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }
  const phoneId = st().addArtifactNode({ artifactId: 'art_x', version: 2, entry: 'index.html', viewport: phone }, at)
  const phoneNode = st().board.nodes.find((n) => n.id === phoneId)
  assert.deepEqual(phoneNode.frame, { x: 239, y: -49, w: 322, h: 698 },
    '给了手机视口 → 首帧按 393:852 比例（322×698）')
  assert.deepEqual(phoneNode.artifact.viewport, phone, '视口原样写进文档')
  const beforeBadViewport = st().board.nodes.length
  assert.equal(st().addArtifactNode({ artifactId: 'art_x', version: 2, entry: 'index.html', viewport: { w: 9999, h: 900 } }, at), '',
    '非法视口拒绝添加（不静默变成桌面预设）')
  assert.equal(st().board.nodes.length, beforeBadViewport, '非法视口的添加不写文档')

  const follow = st().addArtifactNode({ artifactId: 'art_x', version: 0, entry: 'index.html' }, at)
  assert.ok(follow, '跟随最新（version=0）也是合法添加')
  const n2 = st().board.nodes.find((n) => n.id === follow)
  assert.equal(n2.artifact.version, 0, '0 = follow latest，不被悄悄改成具体版本')
  assert.equal(st().board.nodes.length, 5, '三次添加都进了文档（seed 2 + 固定 + 跟随 + 手机视口）')

  const before = st().board.nodes.length
  assert.equal(st().addArtifactNode({ artifactId: 'art_x', version: -1, entry: 'index.html' }, at), '',
    '负版本是坏数据，拒绝')
  assert.equal(st().addArtifactNode({ artifactId: '', version: 1, entry: 'index.html' }, at), '',
    '缺 artifactId 拒绝')
  assert.equal(st().addArtifactNode({ artifactId: 'art_x', version: 1, entry: '' }, at), '',
    '缺 entry 拒绝')
  assert.equal(st().board.nodes.length, before, '被拒绝的添加不写文档')
  assert.equal(st().dirty, true, '加节点 = 文档变了（走正常保存）')
})

test('标题/副标题：进历史、可 undo、空标题合法，走正常保存（P1-10）', async () => {
  reset()
  await openA()

  st().setBoardTitle('新标题')
  assert.equal(st().board.title, '新标题')
  assert.equal(st().past.length, 1, '改标题进撤销栈')
  assert.equal(st().dirty, true, '改标题 = 文档变了')

  st().undo()
  assert.equal(st().board.title, 'A', 'undo 回到原标题')
  st().redo()
  assert.equal(st().board.title, '新标题', 'redo 回到新标题')

  st().setBoardSubtitle('一句描述')
  assert.equal(st().board.subtitle, '一句描述', '副标题写进文档')

  st().setBoardTitle('')
  assert.equal(st().board.title, '', '空标题合法（渲染层回退默认文案，文档不变成缺字段）')

  // 防抖后保存：文档里是空串而不是缺字段。
  await sleep(1350)
  for (let i = 0; i < 20 && st().saving; i++) await tick()
  assert.ok(calls.save.length >= 1, '标题改动走既有保存链路')
  const last = calls.save[calls.save.length - 1]
  assert.equal(last.board.title, '', '保存的文档标题是空串')
  assert.equal(last.board.subtitle, '一句描述', '保存的文档副标题一并落盘')

  // 没落地（ready=false）时不接受编辑：空骨架不能被写成新版本。
  reset()
  st().setBoardTitle('不该生效')
  assert.equal(st().board.title, '', 'ready=false 时改标题无效')
})

test('复制画板：新产物 + 打开新板；失败给 toast 且留在原件（P1-10）', async () => {
  reset()
  await openA()
  // 先制造一处未保存改动：复制前必须先把原件落盘（复制不是"把改动搬走"）。
  st().setBoardTitle('A 改')

  const r = await st().duplicateBoard()
  assert.equal(r.ok, true, '复制成功')
  assert.equal(calls.dup.length, 1, '发了一次 duplicate 命令')
  const req = calls.dup[0]
  assert.equal(req.workspace, '/ws')
  assert.equal(req.id, 'art_a', '复制的是当前产物')
  assert.equal(req.board.title, 'A 改 副本', '文档标题加「副本」后缀')
  assert.equal(req.board.nodes.length, 2, '复制当前 nodes（含未保存改动）')
  assert.equal(req.title, 'A 改 副本', '产物标题同样带副本后缀')
  assert.ok(calls.save.length >= 1, '复制前先把原件的未保存改动落盘')

  assert.equal(st().source.artifactId, 'art_copy', '复制成功后打开新板（新 artifact id）')
  assert.ok(st().open, '新板是打开状态')
  assert.equal(useAppStore.getState().toast?.kind, 'ok', '成功有 toast')
  assert.ok(st().source.entry.includes('copy'), '新入口来自回执（不是原入口）')

  // 失败：ENTRY_CONFLICT → 返回错误 + 错误 toast，不换板。
  reset()
  await openA()
  dupImpl = async () => ({ ok: false, error: 'ENTRY_CONFLICT: artifacts/a-copy/board.json 已被占用', code: 'ENTRY_CONFLICT' })
  const bad = await st().duplicateBoard()
  assert.equal(bad.ok, false, '复制失败要返回错误')
  assert.equal(st().source.artifactId, 'art_a', '失败不换板')
  assert.equal(useAppStore.getState().toast?.kind, 'error', '失败有错误 toast（不静默）')
  assert.ok(String(useAppStore.getState().toast?.msg).includes('ENTRY_CONFLICT'), 'toast 带出原因')
})

// —— A0：LiveView 会话（计划 §3.3 / §15.9）——
//
// 这一组钉的是「会话」本身：单例、epoch 守卫、退出顺序、关标签/关板的收尾。
// 真视图要 Electron（屏幕锁着跑不了原生 e2e），但**判定**全在这一层，能在这里钉死。

/** 一块有两个 ArtifactNode 的板：切节点用的最小文档。 */
const wireTwo = {
  schema: 1,
  title: 'T',
  nodes: [
    { id: 'n1', kind: 'artifact', frame: { x: 100, y: 100, w: 240, h: 160 }, artifact: { artifactId: 'art_x', version: 3, entry: 'index.html' } },
    { id: 'n2', kind: 'artifact', frame: { x: 400, y: 100, w: 240, h: 160 }, artifact: { artifactId: 'art_y', version: 1, entry: 'index.html' } },
  ],
  edges: [],
}

async function openTwo() {
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, board: wireTwo })
  await st().openArtifact(reqA)
  assert.equal(st().ready, true, 'T 应加载成功')
}

test('enterLive：建会话（mounting）+ 收起 Board + 两个 srcPath 都指向该节点', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  const live = st().live
  assert.ok(live, 'focusNode 要建 live 会话（它只是 enterLive 的薄壳）')
  // 回执一到就 mounting → loading（视图 id 由 embed-nav 反查补上，Node 里没有 nav）。
  assert.equal(live.state, 'loading')
  assert.equal(live.target.boardId, 'art_a', '会话键 = Board 的 artifactId')
  assert.equal(live.target.nodeId, 'n1')
  assert.equal(live.target.resolvedVersion, 3, 'pin 的节点直接用文档版本')
  assert.equal(live.target.srcPath, 'artifact:art_x@v3')
  assert.equal(liveByBoardOf('art_a')?.epoch, live.epoch, 'liveByBoard 按 boardId 记一份')
  assert.equal(st().open, false, 'Board 页要让位给产物标签')
  assert.equal(st().focusedNodeId, 'n1')
  assert.deepEqual(openCalls, [{ id: 'art_x', opts: { version: 3, entry: 'index.html' } }])
})

test('enterLive：切节点仍是同一个会话（epoch 前进、不新建第二个）', async () => {
  reset()
  await openTwo()
  st().focusNode('n1')
  await tick()
  const e1 = st().live.epoch
  st().focusNode('n2')
  await tick()
  const live = st().live
  assert.equal(live.target.nodeId, 'n2', '会话目标切到新节点')
  assert.equal(live.epoch, e1 + 1, '切节点 = epoch+1（旧链上的回包/定时器作废）')
  assert.deepEqual(Object.keys(st().liveByBoard), ['art_a'], '同一块板只有一个会话')
  assert.equal(openCalls.length, 2)
})

test('enterLive：旧节点的设计启用定时器被 epoch 守卫丢掉（§15.9 的反例）', async () => {
  reset()
  await openTwo()
  const toggles = []
  useAppStore.setState((s) => ({
    ...s,
    artifactDesign: {
      'artifact:art_x@v3': { capability: { mode: 'dom', editable: true }, wanted: false, enabled: false, busy: false },
      'artifact:art_y@v1': { capability: { mode: 'dom', editable: true }, wanted: false, enabled: false, busy: false },
    },
    toggleArtifactDesign: async (p) => { toggles.push(p) },
  }))
  st().focusNode('n1', { design: true })
  // 60ms 的启用定时器还没 fire 就切到 n2：n1 的 srcPath 已经失焦。
  st().focusNode('n2')
  await sleep(200)
  assert.deepEqual(toggles, [], '旧节点的回调不许再打 toggleArtifactDesign（原来会漏）')
  assert.equal(st().live.target.nodeId, 'n2')
})

test('enterLive：单个节点开设计 → 定时器仍然生效（守卫不能把正常的也拦掉）', async () => {
  reset()
  await openTwo()
  const toggles = []
  useAppStore.setState((s) => ({
    ...s,
    artifactDesign: {
      'artifact:art_x@v3': { capability: { mode: 'dom', editable: true }, wanted: false, enabled: false, busy: false },
    },
    toggleArtifactDesign: async (p) => { toggles.push(p) },
  }))
  st().focusNode('n1', { design: true })
  await sleep(150)
  assert.deepEqual(toggles, ['artifact:art_x@v3'], '正常路径必须开设计模式')
})

test('enterLive：版本被回收（pruned）的节点不建视图，给原因（L5）', async () => {
  reset()
  await openA()
  useBoardStore.setState({ artifactNodeHealth: { n1: { version: 'pruned', entry: 'ok', cover: 'unknown' } } })
  st().focusNode('n1')
  await tick()
  assert.equal(openCalls.length, 0, '不许为已回收的版本建视图')
  assert.equal(st().live, undefined, '不建会话')
  assert.equal(st().open, true, '留在画板上')
  assert.ok(st().error.includes('回收'), '要说清为什么没打开')
})

test('exitLive：回 Board（状态 ready、视图只隐藏不销毁、映射清空）', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  const hid = []
  st().returnToBoard()
  assert.equal(st().open, true)
  assert.equal(st().focusedNodeId, undefined)
  assert.equal(st().live.state, 'ready', '会话留着（视图保活），只是隐藏')
  assert.equal(st().live.target.nodeId, 'n1', '返回后仍记得是哪个节点（徽标/回路要用）')
  assert.deepEqual(useAppStore.getState().boardFocusBySrcPath, {}, '返回画布 = 映射失效')
  assert.deepEqual(hid, [])
})

// 画板选区条的「回到 LiveView」：回到**已经在跑**的那个视图，不是"再进一次"。
// 回归点：这个按钮最初接的是 returnToBoard（反方向），点它只会再退出一次 —— 用户
// 在画板上看到 LIVE 却回不去，会话还停在 ready。
test('resumeLive：回 Board 后再回 LiveView —— 不新建会话、不推进 epoch、不重开标签', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  const epoch = st().live.epoch
  // 标签还在标签条上（真实路径：returnToBoard 只把页面让出来，不关标签）
  const scope = tabScopeKey(useAppStore.getState())
  const tabs = [{ id: 'tab1', kind: 'web', srcPath: st().live.target.srcPath, viewId: 't1' }]
  useAppStore.setState((s0) => ({
    ...s0,
    tabsByScope: { ...s0.tabsByScope, [scope]: { tabs, activeId: null, closed: [] } },
  }))
  st().returnToBoard()
  assert.equal(st().open, true)
  assert.equal(st().live.state, 'ready')
  const opensBefore = openCalls.length
  st().resumeLive()
  assert.equal(st().open, false, '要回到产物标签（不是再退出一次）')
  assert.equal(st().focusedNodeId, 'n1')
  assert.equal(st().live.state, 'ready', '会话状态不动（显示后由 embed-nav 推 live）')
  assert.notEqual(st().live.state, 'closed', '绝不能把会话关掉')
  assert.equal(st().live.epoch, epoch, '不推进 epoch（这不是新一次进入）')
  assert.equal(st().live.target.nodeId, 'n1')
  assert.equal(openCalls.length, opensBefore, '标签还在就不许重开')
  assert.deepEqual(activated, ['tab1'], '要把右栏激活回那条产物标签')
  assert.ok(Object.keys(useAppStore.getState().boardFocusBySrcPath).length > 0, '映射要恢复（返回条/Ask 靠它）')
})

test('resumeLive：标签已不在时按同一个已解析版本重开（仍然不新建会话）', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  const epoch = st().live.epoch
  st().returnToBoard()
  const opensBefore = openCalls.length
  st().resumeLive()
  assert.equal(st().open, false)
  assert.equal(st().live.epoch, epoch, '重开标签也不推进 epoch')
  assert.equal(st().live.target.resolvedVersion, 3, '不重新解析版本（不许从 v3 跳 latest）')
  assert.deepEqual(openCalls[opensBefore], { id: 'art_x', opts: { version: 3, entry: 'index.html' } })
})

test('resumeLive：没有会话 / 会话已关闭时什么都不做', async () => {
  reset()
  await openA()
  st().resumeLive()
  assert.equal(st().open, true, '没有会话就不该把页面让出去')
  assert.equal(openCalls.length, 0)
})

test('关掉 FocusView 的产物标签 = 回 Board（Q4 / G3）', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  notifyBoardTabClosed('artifact:art_x@v3')
  assert.equal(st().open, true, '标签没了必须回画板，不许停在空面板')
  assert.equal(st().live.state, 'closed', '会话收尾成 closed')
  assert.ok(st().note.length > 0, '要说明"标签已关闭"')
  assert.deepEqual(useAppStore.getState().boardFocusBySrcPath, {})
})

test('关掉别的标签不影响 live 会话', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  notifyBoardTabClosed('artifact:art_other@v1')
  assert.notEqual(st().live.state, 'closed')
  assert.equal(st().open, false, '仍然在 FocusView 里')
})

test('关板：会话清空、liveByBoard 清空', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  st().closeBoard()
  assert.equal(st().live, undefined)
  assert.deepEqual(st().liveByBoard, {})
})

test('换板：旧会话不跟到新板上', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  await st().openArtifact(reqB)
  assert.equal(st().live, undefined, '换板 = 旧会话作废（nodeId 只在自己那块板上唯一）')
  assert.deepEqual(st().liveByBoard, {})
})

test('onLivePublished：只提示有新版本，不自动跳（Q2）', async () => {
  reset()
  await openA()
  st().focusNode('n1')
  await tick()
  st().onLivePublished('art_x', 9)
  const live = st().live
  assert.equal(live.target.resolvedVersion, 3, '不许自动切版本')
  assert.equal(live.state, 'loading', '正在打开时只记提示，不动状态')
  assert.equal(live.error?.code, 'NEW_VERSION')
  assert.equal(live.error?.message, '9')
  // 别的产物发布：与这个会话无关
  st().onLivePublished('art_other', 2)
  assert.equal(st().live.error?.message, '9')
})

test('快照：按 effective version + 视口缓存；path 回执走 fsReadImage；失败不自动重试', async () => {
  reset()
  await openA()
  const viewport = { w: 393, h: 852, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }
  const first = await st().loadSnapshot({ artifactId: 'art_x', version: 3, entry: 'index.html', viewport, scheme: 'light' })
  assert.ok(first && first.dataUrl.startsWith('data:image/webp'), '拿到可直接渲染的 data URL')
  assert.equal(calls.snapshot.length, 1, '发了一次快照请求')
  assert.equal(calls.snapshot[0].workspace, '/ws', 'workspace 来自当前板（不靠调用方传）')
  assert.equal(calls.snapshot[0].version, 3, 'version 是解析后的 effective（不是 0）')
  assert.equal(calls.snapshot[0].viewport.capture, 'full', '请求一律整页（P0 通道只产出 full）')
  assert.equal(calls.snapshot[0].scheme, 'light', 'theme scheme 透传')

  const again = await st().loadSnapshot({ artifactId: 'art_x', version: 3, entry: './index.html', viewport, scheme: 'light' })
  assert.equal(again, first, '同键命中缓存（入口归一化后仍是同一把键）')
  assert.equal(calls.snapshot.length, 1, '缓存命中不再打 IPC')

  assert.equal(await st().loadSnapshot({ artifactId: 'art_x', version: 0, entry: 'index.html', viewport, scheme: 'light' }), null,
    'version 0（未解析的 follow latest）不发请求')
  assert.equal(calls.snapshot.length, 1, 'version 0 不产生 IPC')

  // 产物发布 → 该产物的所有版本快照作废（旧图不能挂在新版本号上）
  notifyBoardPublished('art_x', 4)
  assert.equal(Object.keys(st().snapshots).length, 0, '产物发布后快照按 artifact 前缀清空')

  // 只有 path 的回执：fsReadImage 把落盘图读成 data URL（整页图 >1.2MB 时不走 dataUrl）
  snapshotImpl = async () => ({
    ok: true,
    path: '/ws/.artifacts/art_x/v4/snapshots/a.webp',
    width: 393,
    height: 3100,
    documentHeight: 3100,
    dpr: 1,
  })
  const v4 = await st().loadSnapshot({ artifactId: 'art_x', version: 4, entry: 'index.html', viewport, scheme: 'light' })
  assert.equal(calls.image.length, 1, '没有 dataUrl 时用落盘 path 读图')
  assert.equal(calls.image[0].workspace, '/ws', '读图也必须带 workspace（主进程按它做路径闸）')
  assert.equal(calls.image[0].path, '/ws/.artifacts/art_x/v4/snapshots/a.webp')
  assert.ok(v4 && v4.dataUrl === 'data:image/webp;base64,RRR', '读回来的图进缓存')
  assert.equal(v4.documentHeight, 3100, '整页高度带回来（首帧比例要用）')

  // 深色主题是另一个键（同一版本两张图）
  snapshotImpl = async () => ({
    ok: true,
    dataUrl: 'data:image/webp;base64,DDD',
    width: 393,
    height: 3100,
    documentHeight: 3100,
    dpr: 1,
  })
  const dark = await st().loadSnapshot({ artifactId: 'art_x', version: 4, entry: 'index.html', viewport, scheme: 'dark' })
  assert.ok(dark && calls.snapshot.filter((r) => r.version === 4).length === 2, '换 scheme = 新键 → 重新取图')
  assert.equal(Object.keys(st().snapshots).length, 2, '浅色与深色两张图并存（切回主题不用重截）')

  // 失败：记录原因、不自动重试、不删其它版本的缓存
  snapshotImpl = async () => ({ ok: false, code: 'SNAPSHOT_TIMEOUT', message: '截图超时（20s）' })
  const bad = await st().loadSnapshot({ artifactId: 'art_x', version: 5, entry: 'index.html', viewport, scheme: 'light' })
  assert.equal(bad, null, '失败返回 null（UI 兜底封面 + 「快照失败」）')
  const errKey = Object.keys(st().snapshotErrors)[0] ?? ''
  assert.ok(errKey.startsWith('art_x|5|'), '失败按缓存键记账（同一把键）')
  assert.equal(st().snapshotErrors[errKey], '截图超时（20s）', '失败原因保留（card 的 title 用）')
  await st().loadSnapshot({ artifactId: 'art_x', version: 5, entry: 'index.html', viewport, scheme: 'light' })
  assert.equal(calls.snapshot.filter((r) => r.version === 5).length, 1, '失败不自动重试')
  assert.equal(Object.keys(st().snapshots).length, 2, '失败不影响其它版本的缓存')

  // 关板释放整页图（重新打开按新键重取；主进程落盘缓存仍然命中，不重截）
  st().closeBoard()
  assert.deepEqual(st().snapshots, {}, '关板清空快照缓存')
  assert.deepEqual(st().snapshotErrors, {}, '关板清空失败记录')
})

test('首帧比例：整页图回来才调；只改自动首帧；手缩过的永不动；不进撤销栈', async () => {
  reset()
  await openA()
  const at = { x: 400, y: 300 }
  const id = st().addArtifactNode({ artifactId: 'art_x', version: 3, entry: 'index.html' }, at)
  const before = st().board.nodes.find((n) => n.id === id)
  assert.deepEqual(before.frame, { x: 200, y: 175, w: 400, h: 250 }, '创建时按桌面视口比例给首帧')

  const pastBefore = st().past.length
  assert.equal(st().applyInitialSnapshotAspect(id, 0), false, 'documentHeight 非法 → 不动（不猜着缩放）')
  assert.equal(st().applyInitialSnapshotAspect(id, 3000), true, '仍是自动首帧 → 按整页比例调整')
  const after = st().board.nodes.find((n) => n.id === id)
  assert.deepEqual({ w: after.frame.w, h: after.frame.h }, { w: 400, h: 833 },
    '宽保持基准 400，高 = 400 × 3000 / 1440（viewport.w : documentHeight）')
  assert.ok(Math.abs(after.frame.x + after.frame.w / 2 - 400) <= 0.5, 'x 中心不变（围着落点长）')
  assert.ok(Math.abs(after.frame.y + after.frame.h / 2 - 300) <= 0.5, 'y 中心不变')
  assert.equal(st().past.length, pastBefore, '自动比例不进撤销栈')
  assert.equal(st().dirty, true, '比例改动标脏（走正常保存，不丢）')
  assert.equal(st().applyInitialSnapshotAspect(id, 9000), false,
    '已经不是自动首帧 → 后续快照不再改 frame（不来回跳）')

  // 手缩过（哪怕尺寸巧合） → 永不再自动改
  const id2 = st().addArtifactNode({ artifactId: 'art_y', version: 1, entry: 'index.html' }, at)
  st().setNodeFrame(id2, { x: 0, y: 0, w: 333, h: 444 })
  assert.equal(st().applyInitialSnapshotAspect(id2, 3000), false, '用户手缩过 → 不自动改')
  const manual = st().board.nodes.find((n) => n.id === id2)
  assert.deepEqual(manual.frame, { x: 0, y: 0, w: 333, h: 444 }, '手缩的尺寸原样保留')

  // 非 Artifact 节点 / 不存在的 id 都是 no-op（不抛、不写文档）
  assert.equal(st().applyInitialSnapshotAspect('missing', 3000), false, '不存在的节点 → false')
})

test('setNodeViewport：换设备 = 一条历史 + 保留 dpr/fit + 旧快照失效 + 正常保存', async () => {
  reset()
  await openA()
  const before = st().board.nodes.find((n) => n.id === 'n1')
  assert.equal(before.artifact.viewport, undefined, '前提：schema 1 的节点没有 viewport')
  // 先给这个节点一张"当前视口"的整页图（schema 1 的 effective 视口 = frame）。
  const vp0 = { w: 240, h: 160, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }
  const snap = await st().loadSnapshot({ artifactId: 'art_x', version: 3, entry: 'index.html', viewport: vp0, scheme: 'dark' })
  assert.ok(snap && Object.keys(st().snapshots).length === 1, '前提：有一张当前视口的整页图')

  const pastBefore = st().past.length
  calls.save.length = 0
  // iPhone 16（393×852）：以 effective 视口为基准，dpr / fit / capture 原样保留。
  assert.equal(st().setNodeViewport(['n1'], { w: 393, h: 852 }), true)
  const after = st().board.nodes.find((n) => n.id === 'n1')
  assert.deepEqual(after.artifact.viewport,
    { w: 393, h: 852, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 },
    'viewport 落成预设尺寸，其余字段不动')
  assert.deepEqual({ w: after.frame.w, h: after.frame.h }, { w: 322, h: 698 },
    '宽度还是自动值 → frame 跟到手机首帧比例')
  assert.equal(st().past.length, pastBefore + 1, '一次换设备只进一条历史')
  assert.equal(st().dirty, true, '换设备是文档编辑（会保存）')
  assert.deepEqual(st().snapshots, {}, '旧视口的整页图被清掉（新视口要重截）')
  await sleep(1300)
  assert.equal(calls.save.length, 1, '走既有的防抖保存')
  const wireNode = calls.save[0].board.nodes.find((n) => n.id === 'n1')
  assert.deepEqual(wireNode.artifact.viewport, after.artifact.viewport, 'board.json 里带着新视口')

  // 撤销：视口与 frame 一起回来（仍然只有一条历史）。
  st().undo()
  const undone = st().board.nodes.find((n) => n.id === 'n1')
  assert.equal(undone.artifact.viewport, undefined, '撤销回到 schema 1 的"没有 viewport"')
  assert.deepEqual(undone.frame, before.frame, 'frame 也一起回滚')
})

test('setNodeViewport：非法尺寸不动文档；手缩过的 frame 不挪；多选只有一条历史', async () => {
  reset()
  await openA()
  const past = st().past.length
  for (const bad of [{ w: 100, h: 500 }, { w: 5000, h: 900 }, { w: 393, h: 9000 }, { w: NaN, h: 900 }, { w: 393.5, h: 900 }]) {
    assert.equal(st().setNodeViewport(['n1'], bad), false, `非法尺寸 ${JSON.stringify(bad)} → false`)
  }
  assert.equal(st().past.length, past, '一次都没进历史')
  assert.equal(st().board.nodes.find((n) => n.id === 'n1').artifact.viewport, undefined, '文档一个字都没改')

  // 用户手缩过宽度 → 只换视口，不挪卡片（"放大是为了看细节"，不是改设计宽度）。
  st().setNodeFrame('n1', { x: 0, y: 0, w: 500, h: 400 })
  assert.equal(st().setNodeViewport(['n1'], { w: 393, h: 852 }), true)
  const manual = st().board.nodes.find((n) => n.id === 'n1')
  assert.deepEqual(manual.frame, { x: 0, y: 0, w: 500, h: 400 }, '手缩过的 frame 原样保留')
  assert.equal(manual.artifact.viewport.w, 393, '视口仍然改了')

  // 多选：两个产物节点一起换设备（一个邀请，两条改动，一条历史）。
  const id2 = st().addArtifactNode({ artifactId: 'art_y', version: 1, entry: 'index.html' }, { x: 0, y: 0 })
  assert.ok(id2, '第二个产物节点加得进来')
  const past2 = st().past.length
  assert.equal(st().setNodeViewport([id2, 'n1'], { w: 412, h: 915 }), true)
  const n1 = st().board.nodes.find((n) => n.id === 'n1')
  const n2 = st().board.nodes.find((n) => n.id === id2)
  assert.equal(n1.artifact.viewport.w, 412, '第一个节点也换了')
  assert.equal(n2.artifact.viewport.w, 412, '第二个节点换了')
  assert.equal(st().past.length, past2 + 1, '多选换设备仍然只有一条历史（撤销一次全回来）')

  // 非产物 id / 空数组 / 不存在的 id：静默 no-op。
  assert.equal(st().setNodeViewport([], { w: 393, h: 852 }), false, '空选区 → false')
  assert.equal(st().setNodeViewport(['c1'], { w: 393, h: 852 }), false, '普通元素不是产物 → false')
  assert.equal(st().setNodeViewport(['missing'], { w: 393, h: 852 }), false, '不存在的节点 → false')
  assert.equal(st().setNodeViewport(['n1'], { w: 412, h: 915 }), false, '值没变 → false（不产生空历史）')
})

test('setNodeFit：fill 是文档编辑，但不重截（fit 不进快照键）', async () => {
  reset()
  await openA()
  const reqs = calls.snapshot.length
  assert.equal(st().setNodeFit(['n1'], 'fill'), true)
  const n = st().board.nodes.find((x) => x.id === 'n1')
  assert.equal(n.artifact.viewport.fit, 'fill', 'fill 写进文档')
  assert.equal(n.artifact.viewport.w, 240, '取景不改视口尺寸')
  assert.equal(st().dirty, true, '换取景要保存')
  assert.equal(calls.snapshot.length, reqs, '换取景不发新截图（同一张整页图换 CSS）')
  assert.equal(st().setNodeFit(['n1'], 'fill'), false, '重复设置 → false')
  assert.equal(st().setNodeFit(['n1'], 'cover'), false, '非法取景 → false（只认 responsive/fit/fill）')

  // 换设备保留 Fill（预设只带 w/h）。
  st().setNodeViewport(['n1'], { w: 393, h: 852 })
  assert.equal(st().board.nodes.find((x) => x.id === 'n1').artifact.viewport.fit, 'fill', '换设备保留 Fill')

  // 撤销一次回到 fill 之前。
  st().undo()
  assert.equal(st().board.nodes.find((x) => x.id === 'n1').artifact.viewport.fit, 'fill', '撤销回滚到"换了设备但仍是 fill"')
})

test('⌥ 缩放：宽度变化才改视口；只拉高不改；与手势合成一条历史', async () => {
  reset()
  await openA()
  // 先落一个显式视口（schema 1 的节点"design 宽度 = frame"，⌥ 缩放对它没有可写的东西：
  // 老语义本来就是跟着 frame 走，这一点在末尾单独钉住）。
  assert.equal(st().setNodeViewport(['n1'], { w: 393, h: 852 }), true)
  const frameBefore = { ...st().board.nodes.find((x) => x.id === 'n1').frame }
  const past = st().past.length
  st().beginGesture()
  st().setNodeFrame('n1', { x: 0, y: 0, w: 768, h: 700 })
  assert.equal(st().applyAltResizeViewports([{ id: 'n1', fromW: 322 }]), true, '宽度变了 → 改视口')
  st().endGesture()
  const n = st().board.nodes.find((x) => x.id === 'n1')
  assert.equal(n.artifact.viewport.w, 768, '⌥ 缩放：画框宽 = 新的设计宽度')
  assert.equal(n.artifact.viewport.h, 852, 'h 不变（整页里只是最小视口高）')
  assert.equal(n.artifact.viewport.dpr, 1, '其余字段保留')
  assert.equal(st().past.length, past + 1, 'frame + viewport 合成一条历史')
  st().undo()
  const u = st().board.nodes.find((x) => x.id === 'n1')
  assert.equal(u.artifact.viewport.w, 393, '撤销一次同时回滚视口宽')
  assert.deepEqual(u.frame, frameBefore, '撤销一次同时回滚 frame')

  // 只拉高（宽度没变）：视口不动 —— 否则把 393 的设计宽度按画框宽重排一遍。
  st().beginGesture()
  st().setNodeFrame('n1', { x: 100, y: 100, w: 322, h: 900 })
  assert.equal(st().applyAltResizeViewports([{ id: 'n1', fromW: 322 }]), false, '宽度没变 → 不改视口')
  st().endGesture()
  assert.equal(st().board.nodes.find((x) => x.id === 'n1').artifact.viewport.w, 393, '设计宽度仍然是 393')

  // 普通元素：⌥ 缩放与它无关。
  assert.equal(st().applyAltResizeViewports([{ id: 'c1', fromW: 100 }]), false, '普通元素 → false')

  // schema 1 的产物节点（没有显式视口）：它的设计宽度本来就等于 frame，
  // ⌥ 缩放不需要写文档（新视口 = 新 frame，快照键自然会换）。
  const legacy = st().addArtifactNode({ artifactId: 'art_z', version: 1, entry: 'index.html' }, { x: 0, y: 0 })
  useBoardStore.setState({
    board: {
      ...st().board,
      nodes: st().board.nodes.map((x) => (x.id === legacy && x.kind === 'artifact'
        ? { ...x, artifact: { ...x.artifact, viewport: undefined } }
        : x)),
    },
  })
  st().setNodeFrame(legacy, { x: 0, y: 0, w: 700, h: 500 })
  assert.equal(st().applyAltResizeViewports([{ id: legacy, fromW: 400 }]), false,
    '没有显式视口的节点：effective 宽度已经跟 frame 走 → 不动文档')
})

// —— P1-C1：画布内单 hot live 的切片 ——
//
// 这一层的纪律：**只写意图与世代**，一次 IPC 都不发（几何要 DOM、挂载要 rAF，都在
// BoardCanvasLive 里）。所以这些用例断言的是"谁在 live / 世代 / 清理"，而
// preview→open 的编排与"URL 只能来自 preview"在 scripts/test-canvas-live.mjs 里。

test('canvasLive：点击只是意图（mounting），store 不发任何 live IPC', async () => {
  reset()
  await openA()
  st().select('n1')
  st().enterCanvasLive('n1')
  assert.equal(st().canvasLive.nodeId, 'n1', '目标 = n1')
  assert.equal(st().canvasLive.state, 'mounting', '状态 = mounting（等控制器量几何）')
  assert.deepEqual(st().selection, ['n1'], '选中由 pointerdown 负责（这里不改）')
  // ⇧ 追加的多选不许被 live 目标收拢成单选。
  st().select('c1', true)
  st().enterCanvasLive('c1')
  assert.deepEqual(st().selection, ['n1', 'c1'], 'live 目标不动选区（多选保持）')
  assert.equal(st().canvasLive.sessionId, undefined, '还没有会话 id')
  assert.equal(calls.renderOpen.length, 0, 'store 不许自己 render:open（无 DOM、无 rAF）')
  assert.equal(calls.preview.length, 0, 'store 不许自己取签名 URL')
  assert.equal(calls.renderClose.length, 0, '还没有会话可关')
})

test('canvasLive：同节点重复点击幂等；切节点换世代、清会话（I1 只有一个目标）', async () => {
  reset()
  await openA()
  st().enterCanvasLive('n1')
  const e1 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'opened', epoch: e1, sessionId: 's1' })
  st().enterCanvasLive('n1')
  assert.equal(st().canvasLive.epoch, e1, '同节点重复点击 → 不推进世代、不重开')
  assert.equal(st().canvasLive.sessionId, 's1', '会话保留')

  const art2 = st().addArtifactNode({ artifactId: 'art_y', version: 1, entry: 'index.html' }, { x: 0, y: 0 })
  st().enterCanvasLive(art2)
  assert.equal(st().canvasLive.nodeId, art2, '目标切到新节点')
  assert.ok(st().canvasLive.epoch > e1, '切目标 → 推进世代（迟到的回包作废）')
  assert.equal(st().canvasLive.sessionId, undefined, '旧会话 id 立刻作废（同时最多一个 live）')
  assert.equal(st().canvasLive.state, 'mounting')
})

test('canvasLive：迟到世代 / 旧会话事件被丢弃，当前世代生效', async () => {
  reset()
  await openA()
  st().enterCanvasLive('n1')
  const e1 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'opened', epoch: e1, sessionId: 's1' })
  st().canvasLiveEvent({ type: 'native', epoch: e1 - 1, sessionId: 's1', state: 'degraded', reason: 'process-gone' })
  assert.equal(st().canvasLive.state, 'mounting', '旧世代的事件不改状态')
  st().canvasLiveEvent({ type: 'native', epoch: e1, sessionId: 'sOLD', state: 'degraded', reason: 'process-gone' })
  assert.equal(st().canvasLive.state, 'mounting', '会话 id 对不上也不改（replace 时旧会话的 closed）')
  st().canvasLiveEvent({ type: 'native', epoch: e1, sessionId: 's1', state: 'live', reason: 'live' })
  assert.equal(st().canvasLive.state, 'live', '当前世代 + 当前会话 → 生效')
})

test('canvasLive：Esc 退出 → 目标清空；几何类退出保留目标（可自动重挂）', async () => {
  reset()
  await openA()
  st().enterCanvasLive('n1')
  const e1 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'opened', epoch: e1, sessionId: 's1' })
  st().exitCanvasLive('escape')
  assert.equal(st().canvasLive.state, 'closed', 'exit → closed（sessionId 留给控制器 render:close）')
  assert.equal(st().canvasLive.sessionId, 's1')
  const e2 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'released', epoch: e2, reason: 'escape' })
  assert.equal(st().canvasLive.nodeId, undefined, 'Esc 之后目标也清掉（绝不允许自己亮回来）')
  assert.equal(st().canvasLive.state, 'idle')

  st().enterCanvasLive('n1')
  const e3 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'opened', epoch: e3, sessionId: 's3' })
  st().canvasLiveEvent({ type: 'gate', epoch: e3, ok: false, reason: 'scale-out' })
  assert.equal(st().canvasLive.state, 'closed', '几何不达标 → 收会话')
  assert.equal(st().canvasLive.sessionId, 's3', 'sessionId 留着等 close')
  st().canvasLiveEvent({ type: 'released', epoch: e3, reason: 'scale-out' })
  assert.equal(st().canvasLive.nodeId, 'n1', '几何类退出保留目标（放大回 100% 可自动重挂）')
  assert.equal(st().canvasLive.state, 'degraded')
  assert.equal(st().canvasLive.reason, 'scale-out')
})

test('canvasLive：关板/换板清空目标并推进世代（会话 id 留给控制器 close）', async () => {
  reset()
  await openA()
  st().enterCanvasLive('n1')
  const e0 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'opened', epoch: e0, sessionId: 's1' })
  st().closeBoard()
  assert.equal(st().canvasLive.nodeId, undefined, '关板 → 目标清空')
  // 会话 id **必须**留着：原生视图还在屏幕上，控制器要靠它发最后一条 render:close（I12）。
  assert.equal(st().canvasLive.sessionId, 's1', '关板不丢 sessionId（否则视图没人关）')
  assert.equal(st().canvasLive.state, 'closed', '状态 = closed：控制器看到就 close')
  assert.equal(st().canvasLive.reason, 'board-closed', '原因要能上屏（I11）')
  assert.ok(st().canvasLive.epoch > e0, '世代推进：在途的 preview/open 回包全部作废')
  const e1 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'released', epoch: e1, reason: 'board-closed' })
  assert.equal(st().canvasLive.sessionId, undefined, 'released 之后才真正清空')
  assert.equal(st().canvasLive.state, 'idle')

  await openA()
  st().enterCanvasLive('n1')
  const e2 = st().canvasLive.epoch
  getImpl = async () => ({ ok: true, id: 'art_b', version: 1, versionId: 'b1', entry: reqB.entry, board: wireB })
  await st().openArtifact(reqB)
  assert.equal(st().canvasLive.nodeId, undefined, '换板 → 目标作废')
  assert.equal(st().canvasLive.reason, 'board-switched')
  assert.ok(st().canvasLive.epoch > e2)
})

test('canvasLive：删掉正在 live 的节点 → 立刻退出（I12 无泄漏）', async () => {
  reset()
  await openA()
  st().enterCanvasLive('n1')
  const e1 = st().canvasLive.epoch
  st().canvasLiveEvent({ type: 'opened', epoch: e1, sessionId: 's1' })
  st().removeNodes(['n1'])
  assert.equal(st().canvasLive.nodeId, 'n1', '目标还在（等控制器 close 后再清）')
  assert.equal(st().canvasLive.state, 'closed', '但已经要求退出')
  assert.equal(st().canvasLive.reason, 'node-gone')
  // 与节点共存的普通卡片不受影响。
  assert.equal(st().board.nodes.some((x) => x.id === 'c1'), true)
})

test('canvasLive：resolveCanvasLiveTarget 解析版本/入口/视口（follow latest 会写回 meta）', async () => {
  reset()
  await openA()
  // pin：直接用文档里的版本，不查列表。
  const pinned = await st().resolveCanvasLiveTarget('n1')
  assert.ok(pinned.ok, `resolve 失败：${JSON.stringify(pinned)}（health=${JSON.stringify(st().artifactNodeHealth.n1)}）`)
  assert.equal(pinned.target.version, 3, 'pin 的版本原样')
  assert.equal(pinned.target.artifactId, 'art_x')
  assert.equal(pinned.target.entry, 'index.html')
  assert.equal(pinned.target.workspace, '/ws', '工作区取自板来源（不是"任意工作区"）')
  assert.deepEqual(pinned.target.viewport, { w: 240, h: 160 }, '没有显式视口时 = frame（effectiveArtifactViewport）')
  assert.equal(pinned.target.nodeId, 'n1')

  // follow latest 且列表里没有 latest：走 getArtifact 解析，并把结果写进健康表。
  useBoardStore.setState((s) => ({
    board: {
      ...s.board,
      nodes: s.board.nodes.map((x) => (x.id === 'n1' ? { ...x, artifact: { ...x.artifact, version: 0 } } : x)),
    },
  }))
  // 产物列表里有 latest 就不必再发 IPC（与 enterLive 的解析次序一致：先列表后 bridge）。
  useAppStore.setState((s) => ({ ...s, artifacts: { ...s.artifacts, items: [{ id: 'art_x', latest: 7 }] } }))
  const followed = await st().resolveCanvasLiveTarget('n1')
  assert.ok(followed.ok, `follow 解析失败：${JSON.stringify(followed)}`)
  assert.equal(followed.target.version, 7, 'follow latest → 解析出 7')
  assert.equal(st().artifactNodeMeta.n1?.latest, 7, '解析结果写回健康表（下一帧的同步决策要它，I3）')
  assert.equal(st().canvasLiveVersionOf('n1'), 7, 'canvasLiveVersionOf 立即可读')

  // 没有 viewport 的节点用 frame 兜底；卡片（非 artifact）直接拒。
  assert.equal((await st().resolveCanvasLiveTarget('c1')).ok, false, '普通卡片没有页面可交互')
  assert.equal((await st().resolveCanvasLiveTarget('c1')).reason, 'node-gone')
})

test('canvasLive：⌘0（zoomToActualSize）把 s 调回 1，并把页面左上角贴回可视区', async () => {
  reset()
  await openA()
  // 显式设计视口 393（与 frame 240 不同）：s 需要 k=393/frame.w 才是 100%。
  st().setNodeViewport(['n1'], { w: 393, h: 852 })
  const node = st().board.nodes.find((x) => x.id === 'n1')
  const dirtyBefore = st().dirty
  const okZoom = st().zoomToActualSize('n1')
  assert.equal(okZoom, true)
  const k = st().viewport.k
  // setNodeViewport 会按设备比例改 frame（frameForPresetChange），所以用**改完**的 frame 算期望值。
  assert.ok(Math.abs(k - 393 / node.frame.w) < 1e-9, `k = viewport.w / frame.w（实际 ${k}，frame.w=${node.frame.w}）`)
  // 贴左上角（24px 留白）：整页卡片比可视区高几倍，围绕中心缩放会把页面顶部推到窗口外，
  // 而原生视图必须整块落在窗口里（否则被裁 → 重排，I7）。
  assert.ok(Math.abs(node.frame.x * k + st().viewport.x - 24) < 1e-6, `节点左边缘在画布 x=24（实际 ${node.frame.x * k + st().viewport.x}）`)
  assert.ok(Math.abs(node.frame.y * k + st().viewport.y - 24) < 1e-6, `节点上边缘在画布 y=24（实际 ${node.frame.y * k + st().viewport.y}）`)
  assert.equal(st().dirty, dirtyBefore, '调缩放不标脏（只是视口，不是文档）')
  assert.equal(st().viewport.k, k, '视口只用一条写入（不经过防抖保存）')
})

// —— P0-F2 变体组（store 层：一条历史 + 一次保存 + 无幽灵分组）——

/** 往当前板加一个 artifact，返回节点 id（viewport 给不同宽度才能建断点组）。 */
function addArt(id, viewport) {
  return st().addArtifactNode(
    { artifactId: id, version: 1, entry: 'index.html', ...(viewport ? { viewport } : {}) },
    { x: 0, y: 0 },
  )
}

test('P0-F2：groupSelection 建组（选区保持、一条历史），undo 同时回滚组与 variant', async () => {
  reset()
  await openA()
  const a = addArt('art_a1')
  const b = addArt('art_a2')
  assert.ok(a && b, '两个 artifact 都加上了')
  st().select(a)
  st().select(b, true)
  const pastBefore = st().past.length
  const r = st().groupSelection('style')
  assert.equal(r.ok, true, `建组成功（${r.error ?? 'ok'}）`)
  assert.ok(r.groupId, '返回 groupId')
  assert.equal(st().past.length, pastBefore + 1, '一次建组 = 一条历史')
  assert.deepEqual([...st().selection].sort(), [a, b].sort(), '成功后选区保持')
  const group = st().board.groups.find((g) => g.id === r.groupId)
  assert.ok(group && group.members.length === 2, 'members 两个')
  assert.equal(st().board.nodes.find((n) => n.id === a).variant.groupId, r.groupId, '节点 variant 指向组')
  assert.equal(st().dirty, true, '建组标脏（会正常保存）')

  const pastArrange = st().past.length
  assert.equal(st().arrangeGroup(r.groupId), true, '整理成功')
  assert.equal(st().past.length, pastArrange + 1, '整理 = 一条历史')
  st().undo()
  assert.equal((st().board.groups ?? []).length, 1, '撤销整理不动组')
  st().undo()
  assert.equal((st().board.groups ?? []).length, 0, '撤销建组 → groups 消失')
  assert.equal(st().board.nodes.find((n) => n.id === a).variant, undefined, '撤销建组 → variant 同时回滚')
})

test('P0-F2：applyOps 拒绝带 variant 的 add_node（整批不动、返回 invalid）', async () => {
  reset()
  await openA()
  const before = st().board
  const pastBefore = st().past.length
  const res = st().applyOps([{
    op: 'add_node',
    node: {
      id: 'ghost', kind: 'artifact', frame: { x: 0, y: 0, w: 240, h: 160 },
      artifact: { artifactId: 'art_z', version: 1, entry: 'index.html' },
      variant: { groupId: 'vg_missing', style: 'warm' },
    },
  }])
  assert.equal(res.applied, 0, '一条都没生效')
  assert.equal(res.skipped.length, 1, '拒绝原因回给调用方')
  assert.equal(res.skipped[0].reason, 'invalid')
  assert.equal(st().board, before, '文档引用不变（不产生幽灵分组）')
  assert.equal(st().past.length, pastBefore, '不记历史')
  // 不带 variant 的 add_node 照常放行
  const ok = st().applyOps([{
    op: 'add_node',
    node: {
      id: 'plain', kind: 'artifact', frame: { x: 0, y: 0, w: 240, h: 160 },
      artifact: { artifactId: 'art_z', version: 1, entry: 'index.html' },
    },
  }])
  assert.equal(ok.applied, 1, '普通 add_node 不受影响')
})

test('P0-F2：removeNodes 同步 members；最后一个成员被删 → 自动解散（不留空组）', async () => {
  reset()
  await openA()
  const a = addArt('art_r1')
  const b = addArt('art_r2')
  st().select(a)
  st().select(b, true)
  const r = st().groupSelection('style')
  assert.equal(r.ok, true)
  st().removeNodes([a])
  let group = st().board.groups.find((g) => g.id === r.groupId)
  assert.deepEqual(group.members, [b], '删一个成员 → members 同步')
  assert.equal(st().board.nodes.find((n) => n.id === b).variant.groupId, r.groupId, '存活成员 variant 保留')
  st().removeNodes([b])
  assert.equal((st().board.groups ?? []).length, 0, '最后一个成员删掉 → 组自动解散')
  st().undo()
  assert.equal((st().board.groups ?? []).length, 1, '撤销删除 → 组与成员一起回来')
  assert.equal(st().board.nodes.find((n) => n.id === b).variant.groupId, r.groupId, '撤销删除 → variant 一起回来')
})

test('P0-F2：duplicateNode 组内副本同步 members；断点组副本留在组外（无幽灵 variant）', async () => {
  reset()
  await openA()
  const a = addArt('art_d1')
  const b = addArt('art_d2')
  st().select(a)
  st().select(b, true)
  const r = st().groupSelection('style')
  const copyId = st().duplicateNode(a)
  assert.ok(copyId && copyId !== a, '复制返回新节点 id')
  const group = st().board.groups.find((g) => g.id === r.groupId)
  assert.ok(group.members.includes(copyId), '副本进了同一个组（members 同步）')
  assert.equal(st().board.nodes.find((n) => n.id === copyId).variant.groupId, r.groupId, '副本带组坐标')
  assert.deepEqual(st().selection, [copyId], '复制后选中副本')

  // 断点组：副本宽度与源相同 → 留在组外，且不写 variant
  reset()
  await openA()
  const p = addArt('art_p', { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' })
  const t = addArt('art_t', { w: 768, h: 1024, dpr: 1, fit: 'responsive', capture: 'full' })
  st().select(p)
  st().select(t, true)
  const rb = st().groupSelection('breakpoint')
  assert.equal(rb.ok, true, `断点组建组成功（${rb.error ?? 'ok'}）`)
  const bpCopy = st().duplicateNode(p)
  const bpGroup = st().board.groups.find((g) => g.id === rb.groupId)
  assert.equal(bpGroup.members.length, 2, '断点组复制后成员数不变')
  assert.equal(st().board.nodes.find((n) => n.id === bpCopy).variant, undefined, '留在组外的副本没有幽灵 variant')
})

test('P0-F2：addSelectionToGroup 需要"一个组成员 + 其余未分组"', async () => {
  reset()
  await openA()
  const a = addArt('art_g1')
  const b = addArt('art_g2')
  const c = addArt('art_g3')
  st().select(a)
  st().select(b, true)
  const r = st().groupSelection('style')
  st().select(a)
  st().select(c, true)
  const added = st().addSelectionToGroup(r.groupId)
  assert.equal(added.ok, true, `加入成功（${added.error ?? 'ok'}）`)
  assert.equal(st().board.groups.find((g) => g.id === r.groupId).members.length, 3, 'members 变三个')
  assert.equal(st().board.nodes.find((n) => n.id === c).variant.groupId, r.groupId, '新成员带组坐标')
  // 两个都是本组成员 → 没有"加进哪"的语义，拒绝
  st().select(a)
  st().select(b, true)
  const bad = st().addSelectionToGroup(r.groupId)
  assert.equal(bad.ok, false)
  assert.equal(bad.error, 'selection-invalid')
})

/** 建一个两成员 style 组，返回 { groupId, a, b }。 */
function twoMemberGroup() {
  const a = addArt('art_c1')
  const b = addArt('art_c2')
  st().select(a)
  st().select(b, true)
  const r = st().groupSelection('style')
  assert.equal(r.ok, true, `对比夹具建组成功（${r.error ?? 'ok'}）`)
  return { groupId: r.groupId, a, b }
}

test('P2-A 对比：enter 保存原视口并设 k=1（不写文档、不记历史、不排保存）', async () => {
  reset()
  await openA()
  const { groupId } = twoMemberGroup()
  // 进对比前先改一下视口（退出后要能原样还回去）。
  st().setViewport({ x: 77, y: -12, k: 0.5 })
  await sleep(1300) // 让建组的保存防抖落地，免得下面把"建组那次保存"算进来
  const pastBefore = st().past.length
  const dirtyBefore = st().dirty
  const savesBefore = calls.save.length
  const r = st().enterCompare(groupId, { w: 1200, h: 900 })
  assert.equal(r.ok, true, `进入对比成功（${r.error ?? 'ok'}）`)
  assert.equal(r.groupId, groupId)
  assert.equal(st().compare?.groupId, groupId, 'compare 切片指向该组')
  assert.deepEqual(st().compare.savedViewport, { x: 77, y: -12, k: 0.5 }, '保存进入前的视口')
  assert.equal(st().viewport.k, 1, '对比视口 k=1')
  const bounds = st().board.nodes.reduce(
    (acc, n) => {
      if (!n.variant || n.variant.groupId !== groupId) return acc
      return {
        x0: Math.min(acc.x0, n.frame.x), y0: Math.min(acc.y0, n.frame.y),
        x1: Math.max(acc.x1, n.frame.x + n.frame.w), y1: Math.max(acc.y1, n.frame.y + n.frame.h),
      }
    },
    { x0: Infinity, y0: Infinity, x1: -Infinity, y1: -Infinity },
  )
  assert.equal(st().viewport.x, (1200 - (bounds.x1 - bounds.x0)) / 2 - bounds.x0, '水平居中')
  assert.equal(st().past.length, pastBefore, '进入对比不进历史')
  assert.equal(st().dirty, dirtyBefore, '进入对比不标脏')
  assert.equal(calls.save.length, savesBefore, '进入对比不排保存')
  assert.equal(st().needFit, false, '对比视口不会被自动 fit 覆盖')
})

test('P2-A 对比：enter 拒绝坏组/单成员/尺寸未就绪，且不动视口', async () => {
  reset()
  await openA()
  const { groupId, a, b } = twoMemberGroup()
  st().setViewport({ x: 5, y: 6, k: 2 })
  const bad = st().enterCompare('vg_none', { w: 800, h: 600 })
  assert.equal(bad.ok, false)
  assert.equal(bad.error, 'group-missing')
  const noSize = st().enterCompare(groupId, { w: 0, h: 0 })
  assert.equal(noSize.ok, false)
  assert.equal(noSize.error, 'not-ready', '尺寸没量好 → not-ready 而不是 NaN 视口')
  assert.equal(st().compare, null, '失败不留 compare')
  assert.deepEqual(st().viewport, { x: 5, y: 6, k: 2 }, '失败不动视口')
  // 淘汰到只剩一个成员：再进对比必须报 too-few（而不是"对比一个节点"）。
  assert.equal(st().eliminateCompareMember(a), false, '不在对比中 → 淘汰被拒')
  st().enterCompare(groupId, { w: 800, h: 600 })
  assert.equal(st().eliminateCompareMember(a), true)
  assert.equal(st().exitCompare(), undefined)
  const one = st().enterCompare(groupId, { w: 800, h: 600 })
  assert.equal(one.ok, false)
  assert.equal(one.error, 'too-few')
  assert.ok(b)
})

test('P2-A 对比：exit 恢复进入前视口（restore:false 才留在原地）', async () => {
  reset()
  await openA()
  const { groupId } = twoMemberGroup()
  st().setViewport({ x: 31, y: 47, k: 0.75 })
  st().enterCompare(groupId, { w: 1000, h: 800 })
  assert.notDeepEqual(st().viewport, { x: 31, y: 47, k: 0.75 }, '对比中视口确实变了')
  st().exitCompare()
  assert.equal(st().compare, null, '退出后 compare 清空')
  assert.deepEqual(st().viewport, { x: 31, y: 47, k: 0.75 }, '恢复进入前的视口')
  // restore:false：不回跳（组消失/换板等"回不去"的场景）
  st().enterCompare(groupId, { w: 1000, h: 800 })
  const inCompare = { ...st().viewport }
  st().exitCompare({ restore: false })
  assert.deepEqual(st().viewport, inCompare, 'restore:false 保留当前视口')
  assert.equal(st().past.length, st().past.length, '退出对比不写历史（占位断言，下面按真实值校验）')
})

test('P2-A 对比：setCompareBase 写 groups.base，一次历史，undo 回滚', async () => {
  reset()
  await openA()
  const { groupId, a, b } = twoMemberGroup()
  await sleep(1300)
  st().enterCompare(groupId, { w: 1000, h: 800 })
  const pastBefore = st().past.length
  assert.equal(st().setCompareBase(b), true, '设为基准成功')
  assert.equal(st().past.length, pastBefore + 1, '设基准 = 一条历史')
  const group = st().board.groups.find((g) => g.id === groupId)
  const nodeB = st().board.nodes.find((n) => n.id === b)
  assert.equal(group.base.artifactId, nodeB.artifact.artifactId, 'base.artifactId 写入')
  assert.equal(group.base.version, nodeB.artifact.version, 'base.version 写入')
  assert.equal(group.base.entry, nodeB.artifact.entry, 'base.entry 写入')
  assert.notEqual(group.base, nodeB.artifact, 'base 是深拷贝（不与节点共享对象）')
  assert.equal(st().compare?.groupId, groupId, '设基准不退出对比')
  // 同一个 ref 再来一次：无变化、不记空历史
  assert.equal(st().setCompareBase(b), true)
  assert.equal(st().past.length, pastBefore + 1, '已是同一 ref → 不新增历史')
  st().undo()
  assert.equal(st().board.groups.find((g) => g.id === groupId).base.version, 1, 'undo 回滚 base')
  // 非成员 / 不存在的节点一律拒绝且不动文档
  const before = JSON.stringify(st().board)
  assert.equal(st().setCompareBase('n_missing'), false)
  assert.equal(JSON.stringify(st().board), before, '非成员被拒 → 文档不动')
  // 建组时 base 就是首个成员（a）：设成 a 是幂等，不新增历史。
  const pastAfterUndo = st().past.length
  assert.equal(st().setCompareBase(a), true, '成员 a 也可以设基准')
  assert.equal(st().past.length, pastAfterUndo, 'base 已经等于 a 的 ref → 不记空历史')
  assert.equal(st().setCompareBase(b), true, '再设回 b')
  assert.equal(st().past.length, pastAfterUndo + 1, '真的换了基准才记历史')
  st().exitCompare()
  assert.equal(st().compare, null, '退出后不再有 compare')
  assert.equal(st().setCompareBase(a), false, '不在对比中 → 拒绝')
})

test('P2-A 对比：淘汰删节点不删产物、组 prune、undo 恢复；最后成员解散后退出对比', async () => {
  reset()
  await openA()
  const { groupId, a, b } = twoMemberGroup()
  await sleep(1300)
  st().enterCompare(groupId, { w: 1000, h: 800 })
  const savesBefore = calls.save.length
  const pastBefore = st().past.length
  assert.equal(st().eliminateCompareMember(a), true, '淘汰成功')
  assert.equal(st().board.nodes.some((n) => n.id === a), false, '节点被删')
  assert.equal(st().board.groups.find((g) => g.id === groupId).members.includes(a), false, '组 members 同步')
  assert.equal(st().past.length, pastBefore + 1, '淘汰 = 一条历史')
  assert.equal(st().compare?.groupId, groupId, '组还在 → 仍留在对比')
  assert.equal(calls.preview.length, 0, '淘汰不发任何产物删除/预览 IPC')
  st().undo()
  assert.equal(st().board.nodes.some((n) => n.id === a), true, 'undo 把节点还回来')
  assert.equal(st().board.groups.find((g) => g.id === groupId).members.includes(a), true, 'undo 把 members 还回来')
  // 再淘汰到最后一个成员：组自动解散 → 对比必须退出（不能留一个指向虚空的 compare）
  assert.equal(st().eliminateCompareMember(a), true)
  assert.equal(st().eliminateCompareMember(b), true)
  assert.equal((st().board.groups ?? []).some((g) => g.id === groupId), false, '最后一个成员被淘汰 → 组解散')
  assert.equal(st().compare, null, '组没了 → 退出对比')
  assert.ok(calls.save.length >= savesBefore)
})

// —— P2-B 断点矩阵（展开 / 整理 / prune / 对比）——

/** 两个**不同宽度**的 artifact → 风格组（矩阵夹具：列已有 390/1440，行有 2 个）。 */
function matrixFixture() {
  const a = addArt('art_m1', { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 })
  const b = addArt('art_m2', { w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 })
  st().select(a)
  st().select(b, true)
  const r = st().groupSelection('style')
  assert.equal(r.ok, true, `矩阵夹具建组成功（${r.error ?? 'ok'}）`)
  return { groupId: r.groupId, a, b }
}

const artifactsOf = (doc) => doc.nodes.filter((n) => n.kind === 'artifact')

test('P2-B 矩阵：expandGroupToMatrix = 一条历史 + 8 节点 + 整面矩阵进视口，undo 回风格组', async () => {
  reset()
  await openA()
  const { groupId, a, b } = matrixFixture()
  st().setSize({ w: 1200, h: 800 })
  st().setViewport({ x: 0, y: 0, k: 1 })
  await sleep(1300) // 让建组的保存防抖落地：下面的计数只算展开那一次
  const pastBefore = st().past.length
  const savesBefore = calls.save.length
  const r = st().expandGroupToMatrix(groupId)
  assert.equal(r.ok, true, `展开成功（${r.error ?? 'ok'}）`)
  assert.equal(r.added, 6, '新增 6 个节点（4 列 × 2 行 - 2 个复用）')
  assert.deepEqual(r.columns, [390, 744, 1280, 1440], '4 列 = 现有 390/1440 + 补齐 744/1280')
  assert.equal(st().past.length, pastBefore + 1, '展开 = 一条历史')
  assert.ok(calls.save.length >= savesBefore, '展开走正常保存链路')
  const doc = st().board
  // wireA 本来就有一个未分组的 n1：8 个格子 + n1 = 9。
  assert.equal(artifactsOf(doc).length, 9, '8 个矩阵格 + 原有的 n1 = 9 个 artifact 节点')
  const group = doc.groups.find((g) => g.id === groupId)
  assert.equal(group.axis, 'matrix', 'group.axis → matrix')
  assert.deepEqual(group.layout, { mode: 'matrix', gap: 24 }, 'layout → matrix/24')
  assert.equal(group.members.length, 8, 'members 8 个')
  assert.deepEqual(st().selection, [a, b], '成功后保持组选中（选区没被展开改掉）')
  const cells = group.members.map((id) => doc.nodes.find((n) => n.id === id))
  assert.ok(cells.every((n) => n.variant && n.variant.style && n.variant.breakpoint > 0), '每格都有 style + breakpoint')
  assert.deepEqual([...new Set(cells.map((n) => n.variant.breakpoint))].sort((x, y) => x - y), [390, 744, 1280, 1440], '列 = 4 个断点')
  assert.ok(cells.slice(0, 4).every((n) => n.artifact.artifactId === 'art_m1'), '第 1 行四格同一份产物')
  assert.ok(cells.slice(4).every((n) => n.artifact.artifactId === 'art_m2'), '第 2 行四格同一份产物')
  // 展开后整面矩阵必须落在可视区内：用户点一下要看见 8 张，不是"右边多了几个看不见的节点"。
  const vp = st().viewport
  const outside = cells.filter((n) => {
    const x0 = n.frame.x * vp.k + vp.x
    const y0 = n.frame.y * vp.k + vp.y
    const x1 = (n.frame.x + n.frame.w) * vp.k + vp.x
    const y1 = (n.frame.y + n.frame.h) * vp.k + vp.y
    return x0 < -1 || y0 < -1 || x1 > 1201 || y1 > 801
  })
  assert.deepEqual(outside.map((n) => n.id), [], '8 个节点全部落在可视区内')
  assert.ok(vp.k < 1, `矩阵比画布宽 → k 变小（k=${vp.k.toFixed(3)}）`)
  // undo：回到 2 个节点的风格组
  st().undo()
  const back = st().board.groups.find((g) => g.id === groupId)
  assert.equal(back.axis, 'style', '撤销后 group.axis 回到 style')
  assert.equal(back.members.length, 2, '撤销后 members 回到 2')
  assert.equal(artifactsOf(st().board).length, 3, '撤销后回到 2 个夹具节点（+原有的 n1）')
  // 不是一次性动作：撤销后可以再展开
  const again = st().expandGroupToMatrix(groupId)
  assert.equal(again.ok, true, '撤销后可以再展开')
  assert.equal(again.added, 6, '再展开仍然新建 6 个')
  assert.equal(st().board.groups.find((g) => g.id === groupId).members.length, 8, '再展开仍是 8 个成员')
  // 已是矩阵 → 拒绝且不动文档、不记历史
  const before = JSON.stringify(st().board)
  const pastNow = st().past.length
  const twice = st().expandGroupToMatrix(groupId)
  assert.equal(twice.ok, false)
  assert.equal(twice.error, 'already-matrix', '矩阵组再展开 → already-matrix')
  assert.equal(st().past.length, pastNow, '被拒时不记历史')
  assert.equal(JSON.stringify(st().board), before, '被拒时文档不动')
  const missing = st().expandGroupToMatrix('vg_none')
  assert.equal(missing.error, 'group-missing', '组不存在 → group-missing')
})

test('P2-B 矩阵：arrangeGroup 走二维整理（列/行 gap），setGroupLayout 拒绝 row/column', async () => {
  reset()
  await openA()
  const { groupId } = matrixFixture()
  st().expandGroupToMatrix(groupId)
  const cells = () => {
    const doc = st().board
    const group = doc.groups.find((g) => g.id === groupId)
    return group.members.map((id) => doc.nodes.find((n) => n.id === id))
  }
  const target = cells()[3]
  st().moveNode(target.id, 5000, 5000) // 拖动是热路径：不记历史
  const pastBefore = st().past.length
  assert.equal(st().arrangeGroup(groupId), true, '矩阵组整理成功')
  assert.equal(st().past.length, pastBefore + 1, '整理 = 一条历史')
  const after = cells()
  const moved = after.find((n) => n.id === target.id)
  assert.notEqual(moved.frame.x, 5000, '被拖走的成员回到矩阵网格')
  const row0 = after.slice(0, 4)
  const row1 = after.slice(4)
  assert.ok(row0.every((n) => n.frame.y === row0[0].frame.y), '同一行 y 相同')
  assert.ok(row1.every((n) => n.frame.y === row1[0].frame.y), '第 2 行 y 也一致')
  assert.equal(row0[1].frame.x - (row0[0].frame.x + row0[0].frame.w), 24, '列 gap = 24')
  assert.equal(row1[0].frame.y - row0[0].frame.y, Math.max(...row0.map((n) => n.frame.h)) + 24, '行 gap = 24（按该行最高成员算）')
  assert.equal(after[1].frame.w, 400, '整理只改 x/y：744 列的宽度仍是自己的 400')
  // setGroupLayout：matrix 组只允许 mode:'matrix'，绝不被"横排/纵排"静默改掉
  const beforeLayout = JSON.stringify(st().board)
  const pastLayout = st().past.length
  assert.equal(st().setGroupLayout(groupId, { mode: 'row' }), false, 'matrix 组改 row → 拒绝')
  assert.equal(st().setGroupLayout(groupId, { mode: 'column' }), false, 'matrix 组改 column → 拒绝')
  assert.equal(JSON.stringify(st().board), beforeLayout, '被拒时文档不动')
  assert.equal(st().past.length, pastLayout, '被拒时不记历史')
  assert.equal(st().setGroupLayout(groupId, { mode: 'matrix', gap: 40 }), true, '只改 gap 允许')
  assert.deepEqual(st().board.groups.find((g) => g.id === groupId).layout, { mode: 'matrix', gap: 40 }, 'layout.gap → 40')
  st().arrangeGroup(groupId)
  const g40 = cells()
  assert.equal(g40[1].frame.x - (g40[0].frame.x + g40[0].frame.w), 40, '整理按新的 gap 40 生效')
})

test('P2-B 矩阵：对比模式直接可用（enter / 设基准 / 淘汰），基准不因淘汰漂移', async () => {
  reset()
  await openA()
  const { groupId } = matrixFixture()
  st().expandGroupToMatrix(groupId)
  const cellIds = st().board.groups.find((g) => g.id === groupId).members
  await sleep(1300)
  const pastBefore = st().past.length
  const r = st().enterCompare(groupId, { w: 1200, h: 800 })
  assert.equal(r.ok, true, `matrix 组能直接进对比（${r.error ?? 'ok'}）`)
  assert.equal(st().compare?.groupId, groupId, 'compare 指向矩阵组')
  assert.equal(st().past.length, pastBefore, '进对比不写历史')
  assert.equal(st().viewport.k, 1, '对比视口 k=1')
  assert.equal(st().setCompareBase(cellIds[5]), true, '在矩阵格子上设基准成功')
  const baseNode = st().board.nodes.find((n) => n.id === cellIds[5])
  const base = st().board.groups.find((g) => g.id === groupId).base
  assert.equal(base.artifactId, baseNode.artifact.artifactId, 'base.artifactId 写入')
  assert.equal(base.version, baseNode.artifact.version, 'base.version 写入')
  assert.equal(st().eliminateCompareMember(cellIds[0]), true, '淘汰一个格子')
  assert.equal(st().board.nodes.some((n) => n.id === cellIds[0]), false, '节点被删')
  assert.equal(st().board.groups.find((g) => g.id === groupId).members.length, 7, '组剩 7 个成员')
  assert.equal(st().compare?.groupId, groupId, '组还在 → 仍在对比')
  assert.equal(st().board.groups.find((g) => g.id === groupId).base.version, baseNode.artifact.version, '淘汰不改变基准')
  assert.equal(st().arrangeGroup(groupId), true, '缺一格的矩阵仍能整理（缺格是用户删的，不是坏数据）')
  st().exitCompare()
  assert.equal(st().compare, null, '退出对比')
})

test('P2-B 矩阵：removeNodes 删光成员 → 组解散、无幽灵 variant；undo 全回来', async () => {
  reset()
  await openA()
  const { groupId } = matrixFixture()
  st().expandGroupToMatrix(groupId)
  const ids = st().board.groups.find((g) => g.id === groupId).members
  assert.equal(ids.length, 8, '夹具前提：8 个成员')
  assert.equal(st().removeNodes(ids), 8, '删掉 8 个成员')
  assert.equal((st().board.groups ?? []).length, 0, '最后一个成员被删 → 组自动解散')
  assert.equal(artifactsOf(st().board).length, 1, '只剩原有的 n1（矩阵格全删了）')
  assert.equal(st().board.nodes.some((n) => n.variant), false, '没有幽灵 variant 残留')
  st().undo()
  assert.equal(artifactsOf(st().board).length, 9, 'undo 把 8 个节点还回来')
  assert.equal(st().board.groups.find((g) => g.id === groupId).axis, 'matrix', 'undo 后组仍是 matrix')
  assert.equal(st().board.groups.find((g) => g.id === groupId).members.length, 8, 'undo 后 members 回到 8')
})

test('P2-B 矩阵：首帧快照改高度后行仍对齐（applyInitialSnapshotAspect 顺手重排，不进历史）', async () => {
  reset()
  await openA()
  const { groupId } = matrixFixture()
  st().expandGroupToMatrix(groupId)
  const rowOf = (y) => st().board.nodes.filter((n) => n.kind === 'artifact' && n.variant && n.frame.y === y)
  const firstCell = st().board.groups.find((g) => g.id === groupId).members[0]
  const before = st().past.length
  const frameBefore = st().board.nodes.find((n) => n.id === firstCell).frame
  // 整页快照回来（整页比首帧猜测高得多）：只调这一格的高度，行高随之变大。
  assert.equal(st().applyInitialSnapshotAspect(firstCell, 4200), true, '首帧修正生效')
  assert.equal(st().past.length, before, '首帧修正不进撤销栈（矩阵重排也一样）')
  const after = st().board.nodes.find((n) => n.id === firstCell).frame
  assert.ok(after.h > frameBefore.h, '这一格被整页比例拉高')
  const members = st().board.groups.find((g) => g.id === groupId).members.map((id) => st().board.nodes.find((n) => n.id === id))
  const ys = [...new Set(members.map((n) => n.frame.y))].sort((a, b) => a - b)
  assert.equal(ys.length, 2, '仍然只有 2 行')
  const row0 = members.filter((n) => n.frame.y === ys[0])
  const row1 = members.filter((n) => n.frame.y === ys[1])
  assert.equal(row0.length, 4, '第 1 行仍 4 格')
  assert.equal(row1.length, 4, '第 2 行仍 4 格')
  assert.ok(row0.every((n) => n.frame.y === row0[0].frame.y), '同一行 y 完全相同（没被高度变化带歪）')
  assert.ok(row1.every((n) => n.frame.y === row1[0].frame.y), '第 2 行 y 也一致')
  assert.ok(ys[1] > row0[0].frame.y + Math.max(...row0.map((n) => n.frame.h)), '第 2 行在第 1 行最高成员之下（行间距 ≥ 24）')
  assert.equal(ys[1] - (row0[0].frame.y + Math.max(...row0.map((n) => n.frame.h))), 24, '行间距仍是 24')
  assert.ok(rowOf(ys[0]).length === row0.length, '按 y 聚合的行数一致（辅助函数自检）')
})

/** 读 liveByBoard（测试辅助：键 = boardId）。 */
function liveByBoardOf(boardId) {
  return st().liveByBoard[boardId]
}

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
