#!/usr/bin/env node
// 「生成 N 个风格」的验收（P2-C，契约 §1）：纯模型 + 真 store 接线。
//
// 三段：
//   ① `lib/boardGenerate.ts` 纯模型：数量归一化 / 槽位规划 / 下一个槽 / 落位节点 / prompt；
//   ② 普通 Ask prompt **零回归**（生成模式的 prompt 只是"普通 prompt + 追加一段"）；
//   ③ 真 store：startGeneration 的入口纪律、published handler 的消费顺序、
//      落位 + 建组只占**一条**撤销历史、取消/超时/源节点删除的收尾与提示。
//
// 为什么 store 段必须打真源码：这里的关键性质全是状态机行为 —— "第一次落位进历史、
// 后续不进"、"生成期间 busy 不许被清"、"保存回声不许当成生成结果"。纯函数全对也可能
// 被接线接错，而那三种错都会在真机上表现成"撤销要按 N 次"或"占位被提前收掉"。
//
// 用法：cd desktop/app && node scripts/test-board-generate.mjs
import { build } from 'esbuild'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const src = join(__dirname, '..', 'src')
const realSetTimeout = global.setTimeout

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
const eq = (a, b, m) => assert(JSON.stringify(a) === JSON.stringify(b), `${m}（实际 ${JSON.stringify(a)}）`)
const eqNum = (a, b, m) => assert(a === b, `${m}（实际 ${JSON.stringify(a)}，期望 ${JSON.stringify(b)}）`)

// localStorage：useBoardStore / useAppStore 的持久化键会读写它（Node 里没有）。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// 只替换 Board store 的 `../transport`（与 test-board-store.mjs / test-board-ask.mjs 同一套做法）。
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

const dir = mkdtempSync(join(tmpdir(), 'board-generate-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export * as gen from ${JSON.stringify(join(src, 'lib/boardGenerate.ts'))}`,
  `export * as ask from ${JSON.stringify(join(src, 'lib/boardAsk.ts'))}`,
  `export * as boardLib from ${JSON.stringify(join(src, 'lib/board.ts'))}`,
  `export * as vg from ${JSON.stringify(join(src, 'lib/variantGroup.ts'))}`,
  `export * as bridge from ${JSON.stringify(join(src, 'lib/boardBridge.ts'))}`,
  `export { useBoardStore } from ${JSON.stringify(join(src, 'store/useBoardStore.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
].join('\n'))
const outfile = join(dir, 'board-generate.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [stubPlugin, assetPlugin],
})
const { gen, ask, boardLib, vg, bridge, useBoardStore, useAppStore } = require(outfile)

// —— 夹具：一块板 = 1 个 ArtifactNode（源）+ 1 个便签 + 1 条边 ——
const SOURCE = {
  id: 'n_src',
  kind: 'artifact',
  frame: { x: 120, y: 80, w: 480, h: 320 },
  artifact: {
    artifactId: 'art_home',
    version: 3,
    entry: 'artifacts/home/index.html',
    display: 'snapshot',
    viewport: { w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 },
  },
}
const NOTE = { id: 'el_note', kind: 'note', type: 'note', x: 640, y: 96, w: 200, h: 120, text: '便签' }
const wireBoard = {
  // 不写死 schema 号：夹具跟 lib/board.ts 的当前常量走（升 schema 时这条脚本不用改）。
  schema: boardLib.BOARD_SCHEMA,
  title: '生成验收板',
  viewport: { x: 40, y: 20, k: 1 },
  nodes: [SOURCE, NOTE],
  edges: [{ id: 'e1', from: 'n_src', to: 'el_note' }],
}
const req = { workspace: '/ws', artifactId: 'art_board', version: 1, entry: 'artifacts/b/board.json', srcPath: 'artifact:art_board' }

const cases = []
const test = (name, fn) => cases.push({ name, fn })

// ═════════════════════════ ① 纯模型 ═════════════════════════

test('clampGenCount：2/3/4 合法，非法回落 3，越界夹到区间', () => {
  eqNum(gen.clampGenCount(2), 2, '2 合法')
  eqNum(gen.clampGenCount(3), 3, '3 合法')
  eqNum(gen.clampGenCount(4), 4, '4 合法')
  eqNum(gen.clampGenCount(undefined), gen.GEN_COUNT_DEFAULT, '缺省 = 3')
  eqNum(gen.clampGenCount(NaN), gen.GEN_COUNT_DEFAULT, 'NaN 回落默认')
  eqNum(gen.clampGenCount(1), gen.GEN_COUNT_MIN, '1 夹到下限 2')
  eqNum(gen.clampGenCount(9), gen.GEN_COUNT_MAX, '9 夹到上限 4')
  eqNum(gen.clampGenCount(3.7), 3, '小数向下取整')
  assert(gen.GEN_COUNT_DEFAULT === 3, '默认数量就是 3')
})

test('planGenerationSlots：源节点右侧 24px 起横排，尺寸与源 frame 相同', () => {
  const slots = gen.planGenerationSlots(SOURCE.frame, 3)
  eqNum(slots.length, 3, '3 个槽')
  eq(slots.map((s) => s.index), [0, 1, 2], '序号 0 起连续')
  eq(slots.map((s) => s.label), ['风格 1', '风格 2', '风格 3'], 'label 从「风格 1」开始')
  eqNum(slots[0].frame.x, SOURCE.frame.x + SOURCE.frame.w + gen.GEN_SLOT_GAP, '第一格在源节点右侧 + 24')
  eqNum(slots[0].frame.y, SOURCE.frame.y, '与源节点同 top')
  eq(slots.map((s) => [s.frame.w, s.frame.h]), [[480, 320], [480, 320], [480, 320]], '尺寸复制源 frame')
  eqNum(slots[1].frame.x - slots[0].frame.x, 480 + gen.GEN_SLOT_GAP, '相邻两格间距 = 宽 + 24')
  // 数量越界同样归一化：1 → 2 格，9 → 4 格（绝不按用户输入造出 9 个槽）。
  eqNum(gen.planGenerationSlots(SOURCE.frame, 1).length, 2, '1 → 2 格')
  eqNum(gen.planGenerationSlots(SOURCE.frame, 9).length, 4, '9 → 4 格')
})

function makeIntent(over = {}) {
  return {
    id: 'i1',
    boardId: 'art_board',
    sourceNodeId: 'n_src',
    artifactId: 'art_home',
    baseVersion: 3,
    entry: 'artifacts/home/index.html',
    display: 'snapshot',
    viewport: { w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 },
    count: 3,
    slots: gen.planGenerationSlots(SOURCE.frame, 3),
    landed: [],
    brief: '暖色 / 冷色 / 极简',
    startedAt: 1,
    ...over,
  }
}

test('nextGenerationSlot：只认「比基线新、没消费过、还有空槽」的版本', () => {
  const intent = makeIntent()
  assert(gen.nextGenerationSlot(intent, 3) === null, '等于基线版本 → 不落位（旧版本不算生成结果）')
  assert(gen.nextGenerationSlot(intent, 2) === null, '更旧的版本 → 不落位')
  assert(gen.nextGenerationSlot(intent, 0) === null, 'version=0（follow latest 哨兵）→ 不落位')
  assert(gen.nextGenerationSlot(intent, NaN) === null, 'NaN → 不落位')
  eqNum(gen.nextGenerationSlot(intent, 4).index, 0, 'v4 → 第 1 格')
  const after = { ...intent, landed: [{ index: 0, nodeId: 'gen_i1_0', version: 4 }] }
  assert(gen.nextGenerationSlot(after, 4) === null, '同一版本重复事件 → 不再落位')
  eqNum(gen.nextGenerationSlot(after, 5).index, 1, 'v5 → 第 2 格')
  const full = {
    ...intent,
    landed: [
      { index: 0, nodeId: 'gen_i1_0', version: 4 },
      { index: 1, nodeId: 'gen_i1_1', version: 5 },
      { index: 2, nodeId: 'gen_i1_2', version: 6 },
    ],
  }
  assert(gen.nextGenerationSlot(full, 7) === null, '槽位到齐后 → 多出来的版本不落位')
  eq(gen.pendingSlots(full), [], '到齐后没有待落位的槽')
  eq(gen.pendingSlots(after).map((s) => s.index), [1, 2], 'pendingSlots 只给没落位的')
})

test('buildGeneratedNode：pin 发布版本、复制 entry/display/viewport、label = 风格 i', () => {
  const intent = makeIntent()
  const node = gen.buildGeneratedNode(intent, intent.slots[1], 5)
  eqNum(node.id, 'gen_i1_1', 'id = gen_<intentId>_<i>')
  eqNum(node.kind, 'artifact', 'kind = artifact')
  eq(node.frame, intent.slots[1].frame, 'frame 就是槽位（落位不跳位置）')
  eqNum(node.artifact.version, 5, 'version pin 到发布版本')
  eqNum(node.artifact.artifactId, 'art_home', '同一 artifactId')
  eqNum(node.artifact.entry, intent.entry, '复制 entry')
  eqNum(node.artifact.display, 'snapshot', '复制 display')
  eq(node.artifact.viewport, intent.viewport, '复制 viewport')
  eqNum(node.artifact.label, '风格 2', 'label = 风格 2（不是源的 label）')
  // label 必须是唯一风格名：变体组的 style 坐标取它（重复 = duplicate-style，整组建不起来）。
  const labels = intent.slots.map((s) => gen.buildGeneratedNode(intent, s, 4 + s.index).artifact.label)
  eqNum(new Set(labels).size, labels.length, 'N 个落位节点的 label 互不相同')
  assert(!('variant' in node), '落位节点不带 variant（分组由 finishGeneration 统一做）')
})

test('buildGeneratedNode：version 非法时不写 follow latest（0 会让"这一版"消失）', () => {
  const intent = makeIntent()
  const node = gen.buildGeneratedNode(intent, intent.slots[0], 0)
  assert(node.artifact.version > 0, 'version=0 被兜成 1（绝不写 0）')
})

test('landedNodeIds：只认还在板上的 artifact 节点', () => {
  const intent = makeIntent({
    landed: [
      { index: 0, nodeId: 'gen_i1_0', version: 4 },
      { index: 1, nodeId: 'gen_i1_1', version: 5 },
    ],
  })
  const board = {
    schema: 1,
    title: '',
    nodes: [
      { ...gen.buildGeneratedNode(intent, intent.slots[0], 4) },
      { id: 'el_note', kind: 'note', type: 'note', x: 0, y: 0, w: 10, h: 10 },
    ],
    edges: [],
  }
  eq(gen.landedNodeIds(intent, board), ['gen_i1_0'], '被删掉的那一格不算')
})

test('buildGenerationPrompt：普通 Ask 段一字不改 + 追加生成模式', () => {
  const intent = makeIntent()
  const base = {
    board: wireBoard,
    boardId: 'art_board',
    selection: [{ kind: 'artifact', boardId: 'art_board', nodeId: 'n_src', artifactId: 'art_home', version: 3, entry: 'artifacts/home/index.html' }],
    artifacts: [{ artifactId: 'art_home', version: 3, type: 'html', editable: true, entry: 'artifacts/home/index.html' }],
    instruction: '暖色 / 冷色 / 极简',
  }
  const plain = ask.buildBoardAskPrompt(base)
  const prompt = gen.buildGenerationPrompt({ ...base, intent })
  assert(prompt.startsWith(plain), '生成 prompt 以普通 Ask prompt 为前缀（一字不改）')
  assert(plain.includes('board_propose'), '普通 Ask 仍然教模型用 board_propose')
  assert(prompt.includes('生成模式'), '追加了「生成模式」段')
  assert(prompt.includes('art_home'), 'prompt 里有目标 artifactId')
  assert(prompt.includes('v3'), 'prompt 里有基线版本（只许发布更新的版本）')
  assert(prompt.includes('3 个风格') || prompt.includes('出 3 个'), 'prompt 里有数量 3')
  assert(prompt.includes('风格 1') && prompt.includes('风格 3'), 'prompt 里按顺序列出每个风格')
  assert(prompt.includes('不要**调用 `board_propose`'), 'prompt 明确禁止用 board_propose 加节点')
  assert(prompt.includes('暖色 / 冷色 / 极简'), '用户 brief 原话进了 prompt')
  assert(prompt.includes('x=120 y=80'), '节点坐标仍在 prompt 里（板级上下文没丢）')
})

test('buildGenerationPrompt：brief 为空也发得出去（兜底要求写清楚）', () => {
  const intent = makeIntent({ brief: '' })
  const prompt = gen.buildGenerationPrompt({
    board: wireBoard,
    boardId: 'art_board',
    selection: [],
    artifacts: [],
    instruction: '',
    intent,
  })
  assert(prompt.includes('生成模式'), '空 brief 仍然进生成模式')
  assert(prompt.includes('彼此明显不同'), '空 brief 给兜底要求（否则 N 个版本没意义）')
  assert(prompt.includes('用户要求：'), '普通 Ask 的收尾行仍在（模型不会因为空 brief 丢上下文）')
})

// ═════════════════════════ ② 真 store 接线 ═════════════════════════

const calls = { get: [], save: [] }
let getImpl = async () => ({ ok: true, id: 'art_board', version: 1, versionId: 'b1', entry: req.entry, board: wireBoard })
let saveVersion = 1
let saveImpl = async () => ({ ok: true, version: ++saveVersion, versionId: `v${saveVersion}` })

globalThis.__BOARD_TRANSPORT__ = {
  artifactBoardGet: (r) => { calls.get.push(r); return getImpl(r) },
  artifactBoardSave: (r) => { calls.save.push(r); return saveImpl(r) },
  artifactCover: async () => ({ ok: true, dataUrl: 'data:image/png;base64,AAA' }),
  artifactGet: async (r) => ({
    ok: true,
    artifact: { id: r.id, title: r.id, entry: 'index.html', type: 'html', latest: 9, fileCount: 1, totalBytes: 1, coverVersion: 9, coverHash: 'h', updatedAt: '', entryMissing: false },
    versions: [{ version: 9, hash: 'h', createdAt: '', bytes: 1, files: 1 }],
  }),
  artifactSnapshot: async (r) => ({ ok: true, dataUrl: 'data:image/webp;base64=SSS', width: r.viewport.w, height: 3000, documentHeight: 3000, dpr: 1, cached: false }),
  fsReadImage: async () => ({ ok: true, dataUrl: 'data:image/webp;base64=RRR', mime: 'image/webp' }),
  artifactPreview: async () => ({ ok: true, url: 'http://127.0.0.1:1/x' }),
  renderOpen: async () => ({ ok: true, sessionId: 's1', state: 'mounting' }),
  renderClose: async () => ({ ok: true, closed: true }),
}

const tick = () => new Promise((r) => realSetTimeout(r, 0))
const sleep = (ms) => new Promise((r) => realSetTimeout(r, ms))
const st = () => useBoardStore.getState()

async function settle(n = 24) {
  for (let i = 0; i < n; i++) await tick()
}

function resetStore() {
  st().closeBoard()
  useBoardStore.setState({
    open: false, source: undefined, loading: false, ready: false, dirty: false, saving: false,
    error: '', conflict: false, conflictVersion: undefined, version: undefined, versionId: undefined,
    note: '', covers: {}, past: [], future: [], selection: [], focusedNodeId: undefined,
    artifactNodeHealth: {}, artifactNodeMeta: {}, healthBusy: {}, healthAllBusy: false,
    board: boardLib.emptyBoard(), viewport: { x: 48, y: 40, k: 1 }, size: { w: 1200, h: 800 },
    generation: null, agentBusy: false, agentNote: '',
  })
  calls.get.length = 0
  calls.save.length = 0
  saveVersion = 1
  getImpl = async () => ({ ok: true, id: 'art_board', version: 1, versionId: 'b1', entry: req.entry, board: wireBoard })
  saveImpl = async () => ({ ok: true, version: ++saveVersion, versionId: `v${saveVersion}` })
  useAppStore.setState((s) => ({
    ...s,
    workspace: '/ws',
    artifacts: { ...s.artifacts, items: [] },
    openArtifactTab: async () => ({ ok: true }),
    setRightMaximized: () => {},
    activateTab: () => {},
    tabsByScope: {},
    toast: null,
  }))
}

/** 打开夹具板并把源节点选中（生成意图的唯一合法前置）。 */
async function openAndSelect() {
  resetStore()
  await st().openArtifact(req)
  await settle()
  useBoardStore.setState({ selection: ['n_src'] })
  assert(st().ready === true, '板已加载（ready）')
  eqNum(st().board.nodes.length, 2, '夹具板有 2 个节点')
}

const artifactsOf = () => st().board.nodes.filter((n) => n.kind === 'artifact' && n.id.startsWith('gen_'))
const groupsOf = () => st().board.groups ?? []

test('startGeneration：必须恰好选中一个 artifact 节点（0/2/元素都拒绝）', async () => {
  await openAndSelect()
  useBoardStore.setState({ selection: [] })
  eq(st().startGeneration({ count: 3 }), { ok: false, error: 'need-source' }, '没选中 → need-source')
  useBoardStore.setState({ selection: ['n_src', 'el_note'] })
  eq(st().startGeneration({ count: 3 }), { ok: false, error: 'need-source' }, '多选 → need-source')
  useBoardStore.setState({ selection: ['el_note'] })
  eq(st().startGeneration({ count: 3 }), { ok: false, error: 'need-source' }, '选中元素 → need-source')
  eqNum(st().generation, null, '被拒的请求不留意图')
})

test('startGeneration：只动临时态（不 commit / 不标脏 / 不排保存），槽位与基线版本就位', async () => {
  await openAndSelect()
  const before = st().board
  const r = st().startGeneration({ count: 3, brief: '  暖色   冷色  ' })
  assert(r.ok === true, '发起成功')
  eqNum(st().board, before, '文档引用没变（占位不是文档内容）')
  eqNum(st().past.length, 0, '没进撤销栈')
  eqNum(st().dirty, false, '没标脏')
  await settle()
  eqNum(calls.save.length, 0, '没排保存（占位不写盘）')
  const g = st().generation
  eqNum(g.count, 3, 'count=3')
  eqNum(g.baseVersion, 3, '基线版本 = 源节点 pin 的版本')
  eqNum(g.sourceNodeId, 'n_src', '记住源节点')
  eqNum(g.artifactId, 'art_home', '记住 artifactId')
  eqNum(g.slots.length, 3, '3 个槽位')
  eqNum(g.landed.length, 0, '还没落位')
  eqNum(g.brief, '暖色 冷色', 'brief 归一化（折叠空白）')
  eq(r.intent.id, st().generation.id, '返回的意图就是存下来的那条')
})

test('startGeneration：follow latest 用 latest 当基线；没有版本 / 引用自身都拒绝', async () => {
  await openAndSelect()
  // follow latest：节点 version=0，列表里的 latest=7 → 基线 7（只消费 >7 的发布）。
  useBoardStore.setState({
    board: { ...st().board, nodes: st().board.nodes.map((n) => (n.id === 'n_src' ? { ...n, artifact: { ...n.artifact, version: 0 } } : n)) },
  })
  useAppStore.setState((s) => ({ ...s, artifacts: { ...s.artifacts, items: [{ id: 'art_home', title: 'home', type: 'html', latest: 7 }] } }))
  const r1 = st().startGeneration({ count: 2 })
  assert(r1.ok === true, 'follow latest 可以发起')
  eqNum(st().generation.baseVersion, 7, '基线 = latest 7')
  st().cancelGeneration()

  // 列表里也没有 latest → 分不出"哪个是新的"，必须拒绝。
  useAppStore.setState((s) => ({ ...s, artifacts: { ...s.artifacts, items: [] } }))
  eq(st().startGeneration({ count: 2 }), { ok: false, error: 'no-version' }, '没有基线版本 → no-version')

  // 源节点引用的是这块板自己：board.json 的保存回声会被当成生成结果 → 拒绝。
  useBoardStore.setState({
    board: { ...st().board, nodes: st().board.nodes.map((n) => (n.id === 'n_src' ? { ...n, artifact: { ...n.artifact, artifactId: 'art_board', version: 2 } } : n)) },
  })
  eq(st().startGeneration({ count: 2 }), { ok: false, error: 'self-reference' }, '引用画布自身 → self-reference')
})

test('startGeneration：busy 时不许再开一条意图', async () => {
  await openAndSelect()
  st().setAgentBusy(true)
  eq(st().startGeneration({ count: 3 }), { ok: false, error: 'busy' }, 'busy → 拒绝')
  st().setAgentBusy(false)
  assert(st().startGeneration({ count: 3 }).ok === true, '解除 busy 后可以发起')
  eq(st().startGeneration({ count: 4 }), { ok: false, error: 'busy' }, '已有一条意图 → 拒绝第二条')
  st().cancelGeneration()
})

test('consumeGenerationPublish：只吃「同 artifactId 的新版本」，旧版本/无关产物不落位', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  eqNum(st().consumeGenerationPublish('art_other', 9), false, '无关产物 → 不消费')
  eqNum(st().consumeGenerationPublish('art_home', 3), false, '等于基线版本 → 不消费')
  eqNum(st().consumeGenerationPublish('art_home', 2), false, '更旧的版本 → 不消费')
  eqNum(artifactsOf().length, 0, '一条都没落位')
  eqNum(st().consumeGenerationPublish('art_home', 4), true, 'v4 → 消费并落位')
  eqNum(artifactsOf().length, 1, '落位 1 个真节点')
  eqNum(st().consumeGenerationPublish('art_home', 4), false, '同一版本重复事件 → 不重复落位')
  eqNum(artifactsOf().length, 1, '仍然只有 1 个')
  st().cancelGeneration()
})

test('落位：节点 pin 发布版本、label=风格 i，整次意图只占一条撤销历史', async () => {
  await openAndSelect()
  const before = st().board
  st().startGeneration({ count: 3, brief: '暖 / 冷 / 极简' })
  const ids = []
  for (const v of [4, 5, 6]) {
    assert(st().consumeGenerationPublish('art_home', v) === true, `v${v} 落位`)
    await settle()
    ids.push(`gen_${st().generation ? st().generation.id : ''}_${v - 4}`)
  }
  const nodes = artifactsOf()
  eqNum(nodes.length, 3, '3 个落位节点')
  eq(nodes.map((n) => n.artifact.version), [4, 5, 6], 'version pin 到各自的发布版本（不是 0 / 不是 latest）')
  eq(nodes.map((n) => n.artifact.label), ['风格 1', '风格 2', '风格 3'], 'label = 风格 1..3')
  eqNum(nodes[0].artifact.entry, SOURCE.artifact.entry, '复制源 entry')
  eq(nodes[0].artifact.viewport, SOURCE.artifact.viewport, '复制源 viewport')
  eqNum(st().generation, null, '到齐后意图清掉')
  eqNum(st().past.length, 1, '整次意图只压了一条历史')
  // 一条 Cmd+Z 回到生成前（节点数、组、标题全部回退）。
  st().undo()
  eqNum(st().board.nodes.length, before.nodes.length, '一次撤销回到生成前（节点数）')
  eqNum((st().board.groups ?? []).length, 0, '一次撤销把组也带走了')
  eqNum(artifactsOf().length, 0, '没有残留的生成节点')
})

test('到齐后自动建 style 组：row / gap 24 / base = 首个成员 / members = 落位顺序', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  for (const v of [4, 5, 6]) { st().consumeGenerationPublish('art_home', v); await settle() }
  const groups = groupsOf()
  eqNum(groups.length, 1, '恰好 1 个组')
  const g = groups[0]
  eqNum(g.axis, 'style', 'axis = style')
  eqNum(g.layout.mode, 'row', 'layout = row')
  eqNum(g.layout.gap, 24, 'gap = 24')
  eqNum(g.members.length, 3, '3 个成员')
  eqNum(g.base.version, 4, 'base = 首个落位（v4）')
  eqNum(g.base.artifactId, 'art_home', 'base 指向同一个产物')
  // 成员顺序 = 落位顺序（= 槽位顺序），并且每个节点都带 variant.groupId。
  const members = g.members.map((id) => st().board.nodes.find((n) => n.id === id))
  eq(members.map((n) => n.artifact.version), [4, 5, 6], 'members 按落位顺序')
  assert(members.every((n) => n.variant && n.variant.groupId === g.id), '每个成员都带 variant.groupId')
  eq(members.map((n) => n.variant.style), ['风格 1', '风格 2', '风格 3'], 'variant.style 与 label 一致')
  eqNum(vg.variantGroupIssues(st().board, { groupIds: [g.id] }).length, 0, '组自洽（没有 members/坐标轴问题）')
})

test('只落位 1 个：不建组，节点保留', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  st().finishGeneration('ask-end')
  eqNum(artifactsOf().length, 1, '落位的那 1 个保留')
  eqNum(groupsOf().length, 0, '不建组（1 个成员没有可对照的对象）')
  eqNum(st().note, '生成结束：已落位 1/3 个风格', '收尾提示说明只落位了 1/3')
})

test('取消：清剩余占位、已落位保留并建组，迟到发布不再落位', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  st().consumeGenerationPublish('art_home', 5)
  await settle()
  eqNum(st().generation.landed.length, 2, '取消前落了 2 个')
  st().cancelGeneration()
  eqNum(st().generation, null, '取消后意图清空（剩余占位消失）')
  eqNum(artifactsOf().length, 2, '已落位的 2 个保留')
  eqNum(groupsOf().length, 1, '≥2 时取消也建组')
  eqNum(groupsOf()[0].members.length, 2, '组里有 2 个成员')
  eqNum(st().note, '', '取消是显式动作，不弹错误提示')
  eqNum(st().consumeGenerationPublish('art_home', 6), false, '迟到的发布不再落位')
  eqNum(artifactsOf().length, 2, '节点数不变')
})

test('超时：90s 口径（测试用短超时）收尾 —— 0 个 → bd.gen.none，部分 → bd.gen.partial', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3, timeoutMs: 15 })
  await sleep(60)
  await settle()
  eqNum(st().generation, null, '到点清掉意图')
  eqNum(st().note, '没有收到新的发布，未生成任何风格', '0 个 → bd.gen.none')
  eqNum(artifactsOf().length, 0, '没有节点落位')

  await openAndSelect()
  st().startGeneration({ count: 3, timeoutMs: 15 })
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  await sleep(60)
  await settle()
  eqNum(st().generation, null, '到点清掉意图（已落位的那格保留）')
  eqNum(st().note, '生成结束：已落位 1/3 个风格', '部分 → bd.gen.partial')
  eqNum(artifactsOf().length, 1, '已落位保留')
})

test('Ask 结束：意图收尾时 busy 一起落下；生成期间 published 不许提前清 busy', async () => {
  await openAndSelect()
  // 与 UI 同序：先发起意图（此时还没 busy），再提交 prompt 置 busy。
  assert(st().startGeneration({ count: 3 }).ok === true, '意图已发起')
  st().setAgentBusy(true)
  // 板自己发布（保存回声）→ 生成不消费，也不许把 busy 清掉（清了 BoardAsk 就会收尾，
  // 剩下的占位跟着消失）。
  bridge.notifyBoardPublished('art_board', st().version ?? 1)
  eqNum(st().agentBusy, true, '生成期间 published 不清 busy')
  eqNum(st().generation?.landed.length, 0, '回声不落位')
  // Ask 结束（BoardAsk 的兜底走 finishGeneration('ask-end')）：意图收尾 + busy 落下。
  st().finishGeneration('ask-end')
  eqNum(st().generation, null, 'Ask 结束 → 意图收尾')
  eqNum(st().note, '没有收到新的发布，未生成任何风格', '0 个落位 → bd.gen.none')
  eqNum(st().agentBusy, false, 'busy 也清了')
})

test('published handler：生成期间不清 busy（否则第一个落位就把占位收掉）', async () => {
  await openAndSelect()
  assert(st().startGeneration({ count: 3 }).ok === true, '意图已发起')
  st().setAgentBusy(true)
  bridge.notifyBoardPublished('art_home', 4)
  eqNum(artifactsOf().length, 1, '第一份发布落位')
  eqNum(st().agentBusy, true, '还在生成 → busy 不清')
  assert(st().generation !== null, '意图还在（剩余 2 个占位）')
  bridge.notifyBoardPublished('art_home', 5)
  bridge.notifyBoardPublished('art_home', 6)
  eqNum(artifactsOf().length, 3, '三份发布全部落位')
  eqNum(st().generation, null, '到齐 → 意图清空')
  eqNum(st().agentBusy, false, '到齐之后 busy 才清')
})

test('published handler：保存回声（板自己）不算生成结果；saving 期间也不丢落位', async () => {
  await openAndSelect()
  const started = st().startGeneration({ count: 2 })
  assert(started.ok === true, `意图已发起（${JSON.stringify(started)}）`)
  eqNum(st().consumeGenerationPublish('art_home', 4), true, 'v4 落位')
  await settle()
  // 自己保存 board.json 的发布回声：artifactId = 板自己 → 绝不能当成"第 2 个风格"。
  // 回声 = 自己这次保存发布的版本（== 当前版本），走不到「别人发布了新版 → 重载」那条路。
  bridge.notifyBoardPublished('art_board', st().version ?? 1)
  await settle()
  eqNum(artifactsOf().length, 1, '板自己的发布回声不落位')
  eqNum(st().generation?.landed.length, 1, '生成账本也没被回声推进')
  // saving 中到达的真发布仍要落位（消费在 saving 早退之前）。
  useBoardStore.setState({ saving: true })
  eqNum(st().consumeGenerationPublish('art_home', 5), true, 'saving 期间照样消费')
  useBoardStore.setState({ saving: false })
  eqNum(artifactsOf().length, 2, '第 2 个落位')
})

test('源节点删除 → sourceGone 收尾；换板 → 只丢临时态', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  st().removeNodes(['n_src'])
  eqNum(st().generation, null, '源节点没了 → 意图收尾')
  eqNum(st().note, '源卡片已被删除，生成已取消', '提示 bd.gen.sourceGone')
  eqNum(artifactsOf().length, 1, '已落位的保留（只有 1 个 → 不建组）')
  eqNum(groupsOf().length, 0, '1 个成员不建组')

  await openAndSelect()
  st().startGeneration({ count: 3 })
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  st().closeBoard()
  eqNum(st().generation, null, '关板 → 意图丢弃')
  eqNum(st().note, '', '关板不提示（板都没了）')
})

test('落位立刻落盘：第一次落位就发了一次保存（用户关窗不丢）', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  calls.save.length = 0
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  assert(calls.save.length >= 1, '落位后立刻保存（不等 1.2s 防抖）')
  const wire = calls.save[0].board
  assert(wire.nodes.some((n) => String(n.id).startsWith('gen_')), '落盘的文档里已经有生成节点')
})

test('生成期间撤销掉先前的落位 → 历史链断了就重新压一条（那一格能撤回去）', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  eqNum(st().past.length, 1, '第一格压了一条历史')
  // 用户在生成期间按 Cmd+Z：板回到生成前（past 空），落位账本仍有 1 格。
  st().undo()
  eqNum(st().past.length, 0, '撤销后 past 空')
  eqNum(artifactsOf().length, 0, '落位节点被撤销掉了')
  st().consumeGenerationPublish('art_home', 5)
  await settle()
  eqNum(st().past.length, 1, '链断了 → 新的落位重新压一条历史')
  st().undo()
  eqNum(st().board.nodes.length, 2, '再撤一次回到生成前（不会撤不动）')
})

test('落位节点不参与框选/选择：它只由发布驱动，选中集合不变', async () => {
  await openAndSelect()
  st().startGeneration({ count: 3 })
  st().consumeGenerationPublish('art_home', 4)
  await settle()
  eq(st().selection, ['n_src'], '选区保持源节点（落位不抢选区）')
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
// 清掉可能还挂着的定时器（意图超时），否则进程会等 90s。
st().cancelGeneration()
console.log(failed ? `\n失败 ${failed} 项` : `\n全部通过（${cases.length} 项 / ${pass} 条断言）`)
process.exit(failed ? 1 : 0)
