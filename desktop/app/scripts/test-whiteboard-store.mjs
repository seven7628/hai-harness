// 白板 store 的行为回归（真实 store + esbuild 打包，Node 直接跑，不需要浏览器）。
//
// 覆盖 Whiteboard Slice 1/2 修复里的 P0/P1 竞态：
//   1. open A 成功 → open B 挂起 → close：不许发 save(B)；
//   2. B get 失败 → saveArtifactNow 不发（否则空骨架 + 空 baseVersion 会覆盖新版本）；
//   3. applyOps 后立刻 open B，快进 1200ms：保存只能是 A 或丢弃，绝不能落到 B；
//   4. 自己保存的 artifact_published 不清空 past；内容一致的重载也不清；
//   5. VERSION_CONFLICT 不自动 reload，本地编辑与 error 都保留；
//   6. artifact 模式不写 localStorage（本地 demo 才写）。
//
// 用法：npm run test:whiteboard-store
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

// 1) localStorage shim：artifact 模式不该写它，用例要能数出写入次数。
const mem = new Map()
let writes = 0
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => { writes++; mem.set(k, String(v)) },
  removeItem: (k) => mem.delete(k),
}

// 2) 只把白板 store 的 `../transport` 换成可控桩：别的模块（useAppStore）仍用真实 mock。
const stubPlugin = {
  name: 'wb-transport-stub',
  setup(b) {
    b.onResolve({ filter: /^\.\.\/transport$/ }, (args) => {
      if (!args.importer.endsWith('/src/store/useWhiteboardStore.ts')) return null
      return { path: 'wb-transport', namespace: 'wb-stub' }
    })
    b.onLoad({ filter: /.*/, namespace: 'wb-stub' }, () => ({
      contents: 'exports.getTransport = () => globalThis.__WB_TRANSPORT__',
      loader: 'js',
    }))
  },
}

// mock transport 会 import 带 `?raw` / `?url` 后缀的静态资源（esbuild 不认识）。
const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

const dir = mkdtempSync(join(tmpdir(), 'wb-store-'))
const entry = join(dir, 'entry.ts')
// 测试入口把 store 和 published 桥一起 re-export：同一个 bundle 里才是同一个模块实例。
writeFileSync(entry, [
  `export { useWhiteboardStore, syncWhiteboardSize } from ${JSON.stringify(join(src, 'store/useWhiteboardStore.ts'))}`,
  `export { notifyWhiteboardPublished } from ${JSON.stringify(join(src, 'lib/whiteboardBridge.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
  `export { seedWhiteboard, emptyWhiteboardScene } from ${JSON.stringify(join(src, 'lib/whiteboard.ts'))}`,
].join('\n'))
const outfile = join(dir, 'wb-store.cjs')
await build({
  entryPoints: [entry],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  plugins: [stubPlugin, assetPlugin],
})
const { useWhiteboardStore, notifyWhiteboardPublished, useAppStore, seedWhiteboard, emptyWhiteboardScene } = require(outfile)

// 模块的**初始** state（任何 reset/用例之前）：新板默认必须是空板，不能是示例知识地图。
const initialState = useWhiteboardStore.getState()

// —— 可控 transport ——
const calls = { get: [], save: [] }
let getImpl = async () => ({ ok: false, error: 'no get' })
let saveImpl = async (req) => ({ ok: true, version: (req.baseVersion ?? 0) + 1, versionId: 'vid' })
globalThis.__WB_TRANSPORT__ = {
  artifactWhiteboardGet: (req) => { calls.get.push(req); return getImpl(req) },
  artifactWhiteboardSave: (req) => { calls.save.push(req); return saveImpl(req) },
}

const tick = () => new Promise((r) => realSetTimeout(r, 0))
const sleep = (ms) => new Promise((r) => realSetTimeout(r, ms))
const st = () => useWhiteboardStore.getState()

const reqA = {
  workspace: '/ws', artifactId: 'art_a', version: 1,
  entry: 'artifacts/a/whiteboard.json', srcPath: 'artifact:art_a',
}
const reqB = {
  workspace: '/ws', artifactId: 'art_b', version: 1,
  entry: 'artifacts/b/whiteboard.json', srcPath: 'artifact:art_b',
}
const sceneA = {
  schema: 1, title: 'A',
  elements: [{ id: 'c1', type: 'card', x: 10, y: 20, w: 100, h: 60, title: 'A1' }],
  arrows: [],
}
const sceneB = {
  schema: 1, title: 'B',
  elements: [{ id: 'b1', type: 'note', x: 0, y: 0, w: 120, h: 80, text: 'B1' }],
  arrows: [],
}
const empty = () => ({ schema: 1, title: '', elements: [], arrows: [] })

function reset() {
  // closeWhiteboard 会清掉模块级定时器/令牌（这是被测行为的一部分），再手动归零 state。
  st().closeWhiteboard()
  useAppStore.setState({ workspace: '/ws' })
  useWhiteboardStore.setState({
    open: false, source: undefined, loading: false, ready: false, dirty: false, saving: false,
    error: '', conflict: false, conflictVersion: undefined, version: undefined, versionId: undefined,
    scene: empty(), past: [], future: [], selection: [], scope: '/ws',
  })
  calls.get.length = 0
  calls.save.length = 0
  writes = 0
}

async function openA() {
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: reqA.entry, scene: sceneA })
  await st().openArtifact(reqA)
  assert.equal(st().ready, true, 'A 应加载成功')
  assert.equal(st().scene.title, 'A')
}

// 本地 demo 的存档按工作区分桶：每个用例换一个干净 scope，避免上一个用例写下的存档串进来。
const wbKey = (scope) => `go-code.whiteboard.v1.${scope}`
function freshScope(scope) {
  mem.delete(wbKey(scope))
  useAppStore.setState({ workspace: scope })
  return scope
}

const cases = []
const test = (name, fn) => cases.push({ name, fn })

// —— 新板默认空白 + 示例模板 ——
// 用户报的 bug：新建白板总自动出现「大模型训练知识地图」。产品决定新板默认空白，
// 知识地图保留为示例模板，由用户主动插入（store 动作 insertExampleTemplate）。
test('store 初始 scene 是空板（不是知识地图）', async () => {
  assert.equal(initialState.scene.schema, 1)
  assert.equal(initialState.scene.title, '', '初始标题必须为空')
  assert.equal(initialState.scene.elements.length, 0, '初始不能有元素')
  assert.equal(initialState.scene.arrows.length, 0, '初始不能有箭头')
  assert.equal(initialState.dirty, false, '空板不算未保存修改')
  assert.equal(initialState.open, false)
})

test('没有存档时 openWhiteboard 打开空板，不是知识地图', async () => {
  reset()
  freshScope('/ws-blank')
  st().openWhiteboard()
  assert.equal(st().open, true)
  assert.equal(st().ready, true, '本地 demo 打开即 ready')
  assert.equal(st().scene.title, '', '无存档的新板标题必须为空')
  assert.notEqual(st().scene.title, '大模型训练知识地图', '不许再自动塞示例知识地图')
  assert.equal(st().scene.elements.length, 0, '新板没有元素')
  assert.equal(st().scene.arrows.length, 0, '新板没有箭头')
  assert.equal(st().past.length, 0, '空板打开不该产生历史')
})

test('insertExampleTemplate：插入知识地图，一步 undo 回到空板', async () => {
  reset()
  freshScope('/ws-template')
  st().openWhiteboard()
  assert.equal(st().scene.elements.length, 0, '起点是空板')

  const tpl = seedWhiteboard()
  st().insertExampleTemplate()
  assert.equal(st().scene.title, '大模型训练知识地图', '插入后就是示例知识地图')
  assert.equal(st().scene.elements.length, tpl.elements.length, '元素与 seed 一致')
  assert.equal(st().scene.arrows.length, tpl.arrows.length, '箭头与 seed 一致')
  assert.equal(st().dirty, true, '插入模板算未保存修改')
  assert.equal(st().past.length, 1, '当前场景必须进 past（可撤销）')
  assert.equal(st().future.length, 0, '插入后 future 清空')

  st().undo()
  assert.equal(st().scene.title, '', 'undo 必须回到空板')
  assert.equal(st().scene.elements.length, 0, 'undo 后没有元素')
  assert.equal(st().scene.arrows.length, 0, 'undo 后没有箭头')

  st().redo()
  assert.equal(st().scene.title, '大模型训练知识地图', 'redo 回到示例模板')

  // 已经是示例再点一次：不制造「撤销后什么都没变」的历史
  const pastBefore = st().past.length
  st().insertExampleTemplate()
  assert.equal(st().past.length, pastBefore, '重复插入示例不该再记一条历史')
})

test('insertExampleTemplate 不直接发布：只置 dirty，交给现有防抖保存链路', async () => {
  reset()
  await openA()
  const savesBefore = calls.save.length
  st().insertExampleTemplate()
  assert.equal(calls.save.length, savesBefore, '插入模板不许同步发版本（只改本地文档）')
  assert.equal(st().dirty, true, '要标脏，否则保存链路不会发')
  await sleep(1300)
  assert.equal(calls.save.length, savesBefore + 1, '防抖到期后走现有保存链路')
  assert.equal(calls.save.at(-1).id, 'art_a', '保存目标仍是当前白板')
  assert.equal(calls.save.at(-1).scene.title, '大模型训练知识地图', '发出去的是模板内容，不是空骨架')
})

// ————————————————————————————————————————————————————————————————
test('open A → open B 挂起 → close：不发 save(B)', async () => {
  reset()
  useAppStore.setState({ workspace: '/ws' })
  await openA()

  let releaseB
  getImpl = () => new Promise((resolve) => { releaseB = resolve })
  const opening = st().openArtifact(reqB)
  await tick()
  assert.equal(st().source?.artifactId, 'art_b', 'B 已成为当前文档')
  assert.equal(st().ready, false, 'B 还在 loading：ready 必须为 false')
  assert.equal(st().scene.elements.length, 0, 'loading 期间是空骨架，不能沿用 A 的场景')

  st().closeWhiteboard()
  assert.equal(st().open, false)
  releaseB({ ok: true, id: 'art_b', version: 1, scene: sceneB })
  await opening
  assert.equal(calls.save.length, 0, 'close 不许发 save(B)')
  assert.notEqual(st().scene.title, 'B', 'close 之后迟到的 B 回包不许落地')
})

test('B get 失败：saveArtifactNow 不发，close 也不发', async () => {
  reset()
  await openA()
  getImpl = async () => ({ ok: false, error: 'boom' })
  await st().openArtifact(reqB)
  assert.equal(st().ready, false)
  assert.ok(st().error.includes('boom'), '失败要留下 error')
  await st().saveArtifactNow()
  assert.equal(calls.save.length, 0, '没落地就没有保存资格（baseVersion 为空时 CAS 挡不住）')
  st().closeWhiteboard()
  assert.equal(calls.save.length, 0, 'close 也不许保存失败打开的白板')
})

test('applyOps 后立刻 open B：1200ms 后的保存只能是 A 或丢弃', async () => {
  reset()
  await openA()
  st().applyOps([{ op: 'update', id: 'c1', patch: { title: 'A1-edited' } }])
  assert.equal(st().dirty, true, '场景变更要置 dirty')

  let releaseB
  getImpl = () => new Promise((resolve) => { releaseB = resolve })
  const opening = st().openArtifact(reqB)
  await tick()

  // 快进超过 artifact 防抖窗口：A 的定时器已被 openArtifact 清掉，绝不能发给 B。
  await sleep(1300)
  assert.equal(calls.save.length, 0, '换文档后上一块的定时器必须作废')

  releaseB({ ok: true, id: 'art_b', version: 1, scene: sceneB })
  await opening
  assert.equal(st().source?.artifactId, 'art_b')
  assert.equal(calls.save.length, 0)
})

test('applyOps 留在 A：防抖后保存目标是 A，且带 baseVersion', async () => {
  reset()
  await openA()
  st().applyOps([{ op: 'update', id: 'c1', patch: { title: 'A1-edited' } }])
  await sleep(1300)
  assert.equal(calls.save.length, 1, 'A 的编辑应触发一次保存')
  assert.equal(calls.save[0].id, 'art_a')
  assert.equal(calls.save[0].baseVersion, 1)
  assert.equal(st().version, 2)
  assert.equal(st().dirty, false, '保存成功后 dirty 归零')
})

test('自己保存的 published 不清空 past；同内容重载也保留历史', async () => {
  reset()
  await openA()
  st().applyOps([{ op: 'update', id: 'c1', patch: { title: 'A1-edited' } }])
  assert.equal(st().past.length, 1)

  // 先让防抖保存跑完（v2），再单独测「保存中 published 先到」的事件顺序。
  await sleep(1300)
  assert.equal(st().version, 2)
  assert.equal(st().dirty, false)

  let releaseSave
  saveImpl = () => new Promise((resolve) => { releaseSave = resolve })
  const saving = st().saveArtifactNow()
  await tick()
  assert.equal(st().saving, true)
  notifyWhiteboardPublished('art_a', 3)
  await tick()
  assert.equal(st().past.length, 1, 'saving 期间的 published 不许触发 reload（否则撤销历史消失）')

  releaseSave({ ok: true, version: 3, versionId: 'a3' })
  await saving
  assert.equal(st().version, 3)
  assert.equal(st().past.length, 1, '保存回执只对齐版本号，不动历史')

  // 内容一致的重载（Agent 重写了同样的场景）：版本推进但历史保留。
  getImpl = async () => ({ ok: true, id: 'art_a', version: 4, versionId: 'a4', scene: st().scene })
  notifyWhiteboardPublished('art_a', 4)
  await tick()
  await tick()
  assert.equal(st().version, 4, 'published 推进版本')
  assert.equal(st().past.length, 1, '内容一致时 reload 不清历史')
})

test('VERSION_CONFLICT 不自动 reload：保留编辑/error，显式动作才丢弃', async () => {
  reset()
  await openA()
  st().applyOps([{ op: 'update', id: 'c1', patch: { title: 'mine' } }])
  const getsBefore = calls.get.length
  saveImpl = async () => ({ ok: false, code: 'VERSION_CONFLICT', error: 'stale', currentVersion: 5 })
  await st().saveArtifactNow()

  assert.equal(calls.get.length, getsBefore, '冲突时不许自动 reload（那会静默抹掉本地编辑）')
  assert.equal(st().conflict, true)
  assert.ok(st().error.includes('v5'), '冲突文案要带服务端版本')
  assert.equal(st().scene.elements[0].title, 'mine', '本地编辑必须还在')
  assert.equal(st().dirty, true)

  // 显式「加载最新版（丢弃我的修改）」
  const serverScene = { ...sceneA, elements: [{ ...sceneA.elements[0], title: 'server' }] }
  getImpl = async () => ({ ok: true, id: 'art_a', version: 5, versionId: 'a5', scene: serverScene })
  await st().resolveConflict()
  assert.equal(st().conflict, false)
  assert.equal(st().scene.elements[0].title, 'server')
  assert.equal(st().past.length, 0, '显式丢弃后历史清空')
})

test('普通保存失败后，下一次编辑允许重试（error 不永久卡死）', async () => {
  reset()
  await openA()
  saveImpl = async () => ({ ok: false, code: 'BOOM', error: 'disk full' })
  await st().saveArtifactNow()
  assert.ok(st().error.includes('disk full'))
  assert.equal(st().conflict, false, '普通失败不是冲突')

  const before = calls.save.length
  saveImpl = async (req) => ({ ok: true, version: (req.baseVersion ?? 0) + 1 })
  st().applyOps([{ op: 'update', id: 'c1', patch: { title: 'retry' } }])
  await st().saveArtifactNow()
  assert.equal(calls.save.length, before + 1, '编辑清掉旧 error 后应能重试保存')
  assert.equal(st().error, '')
})

test('artifact 模式不写 localStorage；本地 demo 继续写', async () => {
  reset()
  await openA()
  st().applyOps([{ op: 'update', id: 'c1', patch: { title: 'x' } }])
  st().saveNow()
  assert.equal(writes, 0, 'artifact 模式的唯一真源是 whiteboard.json，不该写 localStorage')

  reset()
  st().openWhiteboard()
  st().addAt('card', { x: 10, y: 10 })
  st().saveNow()
  assert.ok(writes > 0, '本地 demo 仍要落 localStorage')
})

// ————————————————————————————————————————————————————————————————
let failed = 0
for (const tc of cases) {
  try {
    await tc.fn()
    console.log(`  ✅ ${tc.name}`)
  } catch (e) {
    failed++
    console.error(`  ❌ ${tc.name}\n     ${e?.stack ?? e}`)
  }
}
console.log(`\n${failed ? `失败 ${failed} 项` : `全部通过（${cases.length} 项）`}`)
process.exit(failed ? 1 : 0)
