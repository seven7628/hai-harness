#!/usr/bin/env node
// Board 模型层的统一写入口验收（Design Workbench Phase 3，计划 §5.2–§5.4）。
//
// 打两份东西：
//   ① 纯函数（lib/boardOps.ts / lib/boardSelection.ts）—— 所有 op 的合法/非法、删节点
//      连带删边、不 mutate 输入、选区四变体的键唯一；
//   ② 真 store（useBoardStore）—— applyOps 只在有生效时才进历史/标脏、updateArtifactNode
//      Version 只进不退、没落地（ready=false）的板拒绝编辑。
//
// 为什么 store 这一段必须在这里测（而不是只测纯函数）：历史/脏标记/版本回退都是
// **状态机行为**，纯函数再对也可能被 store 接线接错（例如每次都 push 一条历史、
// 或者把 skipped 当 applied）。store 用 esbuild 打真实源码，只把 `../transport` 换成
// 可控桩（与 scripts/test-board-store.mjs 同一套做法）。
//
// 用法：cd desktop/app && node scripts/test-board-ops.mjs
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const src = join(__dirname, '..', 'src')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
const eq = (a, b, m) => assert(JSON.stringify(a) === JSON.stringify(b), `${m}（实际 ${JSON.stringify(a)}）`)

// localStorage：useBoardStore / useAppStore 的持久化键会读写它（Node 里没有）。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// 只替换 Board store 的 `../transport`：别的模块（useAppStore / 白板）仍用真实 mock。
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

// `?raw` / `?url` 这类资源后缀在 Node 里没法解析：给个空模块（与 test-board-store 一致）。
const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

const dir = mkdtempSync(join(tmpdir(), 'board-ops-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export * as ops from ${JSON.stringify(join(src, 'lib/boardOps.ts'))}`,
  `export * as sel from ${JSON.stringify(join(src, 'lib/boardSelection.ts'))}`,
  `export { useBoardStore } from ${JSON.stringify(join(src, 'store/useBoardStore.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
  `export { applyEditOps } from ${JSON.stringify(join(src, 'lib/editAdapter.ts'))}`,
].join('\n'))
const outfile = join(dir, 'board-ops.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [stubPlugin, assetPlugin],
})
const { ops: boardOps, sel, useBoardStore, useAppStore, applyEditOps } = require(outfile)

// —— ① 纯函数：applyBoardOps ——

const node = (id, x, y, w = 100, h = 60) => ({ id, kind: 'card', type: 'card', x, y, w, h, title: id })
const artNode = (id, x, y, version = 3) => ({
  id,
  kind: 'artifact',
  frame: { x, y, w: 240, h: 160 },
  artifact: { artifactId: 'art_x', version, entry: 'index.html' },
})
const doc = (nodes, edges = []) => ({ schema: 1, title: 'T', nodes, edges })

const cases = []
const test = (name, fn) => cases.push({ name, fn })

test('add_node：合法节点落地，非法（重 id / 0 尺寸 / 缺 artifact 引用）全进 skipped', () => {
  const base = doc([node('c1', 0, 0)])
  const r = boardOps.applyBoardOps(base, [
    { op: 'add_node', node: node('c2', 10, 10) },
    { op: 'add_node', node: node('c1', 20, 20) }, // duplicate
    { op: 'add_node', node: node('c3', 0, 0, 0, 60) }, // w=0 → invalid
    // P0-4：0 = follow latest 是合法引用；只有负版本是坏数据。
    { op: 'add_node', node: { id: 'a9', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'art_x', version: -1, entry: 'i.html' } } }, // version<0
    { op: 'add_node', node: { id: 'a8', kind: 'artifact', frame: { x: 0, y: 0, w: 10, h: 10 }, artifact: { artifactId: 'art_x', version: 2 } } }, // 缺 entry
    { op: 'add_node', node: { id: 'c4', kind: 'wat', x: 0, y: 0, w: 10, h: 10 } }, // 未知 kind
  ])
  assert(r.applied === 1, '只有 c2 生效')
  assert(r.board.nodes.length === 2, 'nodes 只多一个')
  assert(r.skipped.length === 5, '五条非法 op 全进 skipped（不抛异常）')
  assert(r.skipped.every((s) => typeof s.index === 'number'), 'skipped 带原下标')
  assert(r.skipped[0].reason === 'duplicate', '重 id → duplicate')
  assert(r.skipped[1].reason === 'invalid', '0 尺寸 → invalid')
  eq(r.skipped.map((s) => s.reason), ['duplicate', 'invalid', 'invalid', 'invalid', 'invalid'], '原因序列')
})

test('add_node / update_node：version=0（跟随最新）合法，且能被切成 pin 再切回 0', () => {
  const r = boardOps.applyBoardOps(doc([]), [
    { op: 'add_node', node: artNode('a1', 0, 0, 0) },
  ])
  assert(r.applied === 1, 'version=0 的 ArtifactNode 必须能落地（follow latest 是显式语义）')
  assert(r.board.nodes[0].artifact.version === 0, '落地后仍是 0（不是被补成 latest）')

  const pinned = boardOps.applyBoardOps(r.board, [
    { op: 'update_node', nodeId: 'a1', patch: { artifact: { version: 4 } } },
  ])
  assert(pinned.applied === 1 && pinned.board.nodes[0].artifact.version === 4, '选具体版本 = pin 到该版')

  const follow = boardOps.applyBoardOps(pinned.board, [
    { op: 'update_node', nodeId: 'a1', patch: { artifact: { version: 0 } } },
  ])
  assert(follow.applied === 1 && follow.board.nodes[0].artifact.version === 0, '「跟随最新」写 0 必须生效')

  const bad = boardOps.applyBoardOps(follow.board, [
    { op: 'update_node', nodeId: 'a1', patch: { artifact: { version: -2 } } },
  ])
  assert(bad.applied === 0 && bad.skipped[0].reason === 'invalid', '负版本仍然被拒')
})

test('add_node：ArtifactNode 引用完整时落地，display 非法就丢掉（不整条拒绝）', () => {
  const r = boardOps.applyBoardOps(doc([]), [
    { op: 'add_node', node: artNode('a1', 0, 0) },
    { op: 'add_node', node: { ...artNode('a2', 300, 0), artifact: { artifactId: 'art_y', version: 2, entry: 'p.html', display: 'weird' } } },
  ])
  assert(r.applied === 2, '两个 artifact 节点都落地')
  const a2 = r.board.nodes.find((n) => n.id === 'a2')
  assert(a2.artifact.display === undefined, '非法 display 被剥掉')
  assert(a2.artifact.version === 2, '版本保留')
})

test('move_node：只改 frame，不动 artifact 引用；元素映射到平铺 x/y/w/h', () => {
  const base = doc([artNode('a1', 0, 0), node('c1', 5, 5)])
  const r = boardOps.applyBoardOps(base, [
    { op: 'move_node', nodeId: 'a1', frame: { x: 40, y: 50 } },
    { op: 'move_node', nodeId: 'c1', frame: { x: 7, w: 130 } },
    // frame 里塞 artifact 键 = 想借"移动"改引用：白名单拒绝。
    { op: 'move_node', nodeId: 'a1', frame: { x: 1, artifact: { version: 9 } } },
    { op: 'move_node', nodeId: 'nope', frame: { x: 1 } },
    { op: 'move_node', nodeId: 'c1', frame: { w: 0 } },
    { op: 'move_node', nodeId: 'c1', frame: { x: 7 } }, // 已是这个值 → noop
  ])
  assert(r.applied === 2, '只有两条真的改了')
  const a1 = r.board.nodes.find((n) => n.id === 'a1')
  eq(a1.frame, { x: 40, y: 50, w: 240, h: 160 }, 'artifact 节点 frame 只改 x/y')
  eq(a1.artifact, { artifactId: 'art_x', version: 3, entry: 'index.html' }, 'artifact 引用一个字段都没变')
  const c1 = r.board.nodes.find((n) => n.id === 'c1')
  eq({ x: c1.x, y: c1.y, w: c1.w, h: c1.h }, { x: 7, y: 5, w: 130, h: 60 }, '元素坐标平铺更新')
  eq(r.skipped.map((s) => s.reason), ['invalid', 'missing', 'invalid', 'noop'], '四条都没生效')
})

test('update_node：改 artifact 版本（可回退=固定版本）/ frame；身份字段一律拒绝', () => {
  const base = doc([artNode('a1', 0, 0), node('c1', 0, 0)])
  const r = boardOps.applyBoardOps(base, [
    { op: 'update_node', nodeId: 'a1', patch: { artifact: { version: 1 } } },
    { op: 'update_node', nodeId: 'c1', patch: { frame: { w: 200, h: 120 } } },
    { op: 'update_node', nodeId: 'a1', patch: { artifact: { version: 2 } } }, // 已是 v1 → 改成 v2 算生效
    { op: 'update_node', nodeId: 'a1', patch: { artifact: { version: 2 } } }, // 再改一次同值 → noop
    { op: 'update_node', nodeId: 'a1', patch: { kind: 'card' } }, // 身份字段
    { op: 'update_node', nodeId: 'c1', patch: { artifact: { version: 5 } } }, // 元素没有 artifact
    { op: 'update_node', nodeId: 'c1', patch: {} }, // 空补丁
    { op: 'update_node', nodeId: 'nope', patch: { frame: { x: 1 } } },
  ])
  assert(r.applied === 3, '三条生效')
  const a1 = r.board.nodes.find((n) => n.id === 'a1')
  assert(a1.artifact.version === 2, '固定版本允许回退再前移')
  const c1 = r.board.nodes.find((n) => n.id === 'c1')
  eq({ w: c1.w, h: c1.h }, { w: 200, h: 120 }, '元素 frame 补丁生效')
  eq(r.skipped.map((s) => s.reason), ['noop', 'invalid', 'invalid', 'noop', 'missing'], '拒绝原因')
})

test('remove_node：节点没了，相关 edges 一并删掉（别的边保留）', () => {
  const base = doc(
    [node('c1', 0, 0), node('c2', 200, 0), node('c3', 400, 0)],
    [
      { id: 'e1', from: 'c1', to: 'c2' },
      { id: 'e2', from: 'c2', to: 'c3' },
      { id: 'e3', from: 'c1', to: 'c3' },
    ],
  )
  const r = boardOps.applyBoardOps(base, [{ op: 'remove_node', nodeId: 'c2' }])
  assert(r.applied === 1, '删除生效')
  assert(r.board.nodes.length === 2, '节点少了 c2')
  eq(r.board.edges.map((e) => e.id), ['e3'], '只留下与 c2 无关的那条边')
  assert(base.edges.length === 3, '输入文档的 edges 没被就地改（不 mutate）')
})

test('connect / disconnect：自连与不存在的端点拒绝，edge id 唯一，自动 id 递增', () => {
  const base = doc([node('c1', 0, 0), node('c2', 200, 0)], [{ id: 'e_1', from: 'c1', to: 'c2' }])
  const r = boardOps.applyBoardOps(base, [
    { op: 'connect', from: 'c1', to: 'c1' }, // 自连
    { op: 'connect', from: 'c1', to: 'ghost' }, // 端点不存在
    { op: 'connect', from: 'c1', to: 'c2', label: '依赖' }, // 自动 id → e_2
    { op: 'connect', from: 'c2', to: 'c1', edgeId: 'e_1' }, // id 撞车
    { op: 'connect', from: 'c2', to: 'c1', edgeId: 'x9' }, // 指定 id
    { op: 'disconnect', edgeId: 'nope' },
  ])
  assert(r.applied === 2, '两条连线生效')
  eq(r.board.edges.map((e) => e.id), ['e_1', 'e_2', 'x9'], '自动 id 接在最大 e_N 之后')
  assert(r.board.edges[1].label === '依赖', 'label 保留')
  eq(r.skipped.map((s) => s.reason), ['invalid', 'missing', 'duplicate', 'missing'], '四条拒绝原因')

  const r2 = boardOps.applyBoardOps(r.board, [{ op: 'disconnect', edgeId: 'e_2' }])
  eq(r2.board.edges.map((e) => e.id), ['e_1', 'x9'], 'disconnect 按 edgeId 精确删除')
})

test('set_board_title：空标题合法（新建板就是空标题），同值算 noop', () => {
  const r = boardOps.applyBoardOps(doc([]), [
    { op: 'set_board_title', title: '新的板名' },
    { op: 'set_board_title', title: '新的板名' },
    { op: 'set_board_title', title: 42 },
  ])
  assert(r.applied === 1, '只有第一条生效')
  assert(r.board.title === '新的板名', '标题落地')
  eq(r.skipped.map((s) => s.reason), ['noop', 'invalid'], '同值 noop / 非字符串 invalid')
  const blank = { ...doc([]), title: '' }
  const empty = boardOps.applyBoardOps(blank, [{ op: 'set_board_title', title: '' }])
  assert(empty.applied === 0 && empty.skipped[0].reason === 'noop', '标题本来就是空串 → noop')
  assert(boardOps.applyBoardOps(doc([]), [{ op: 'set_board_title', title: '' }]).applied === 1, '非空标题清空算生效')
})

test('add / update / remove_element：kind 由 type 补齐，身份字段不可改，删元素连带删边', () => {
  const base = doc([node('c1', 0, 0), artNode('a1', 300, 0)], [{ id: 'e1', from: 'c1', to: 'a1' }])
  const r = boardOps.applyBoardOps(base, [
    { op: 'add_element', element: { id: 'n1', type: 'note', x: 10, y: 10, w: 120, h: 80, text: 'hi' } },
    { op: 'add_element', element: { id: 'n1', type: 'note', x: 10, y: 10, w: 120, h: 80, text: 'dup' } },
    { op: 'add_element', element: { id: 'n2', type: 'arrow', x: 0, y: 0, w: 10, h: 10 } }, // 不是元素类型
    { op: 'update_element', id: 'n1', patch: { text: 'changed', tone: 'blue' } },
    { op: 'update_element', id: 'n1', patch: { id: 'n9' } }, // 改 id
    { op: 'update_element', id: 'n1', patch: { kind: 'card' } }, // 改 kind
    { op: 'update_element', id: 'a1', patch: { text: 'x' } }, // ArtifactNode 不是元素
    { op: 'update_element', id: 'n1', patch: { w: 0 } }, // 非法尺寸
    { op: 'update_element', id: 'n1', patch: { text: 'changed' } }, // 同值 → noop
    { op: 'remove_element', id: 'a1' }, // ArtifactNode 不许当元素删
    { op: 'remove_element', id: 'ghost' },
  ])
  assert(r.applied === 2, 'add + update 各一条')
  const n1 = r.board.nodes.find((n) => n.id === 'n1')
  assert(n1.kind === 'note' && n1.type === 'note', 'kind 与 type 都是 note')
  assert(n1.text === 'changed' && n1.tone === 'blue', '内容与色调都更新了')
  eq(r.skipped.map((s) => s.reason), ['duplicate', 'invalid', 'invalid', 'invalid', 'invalid', 'invalid', 'noop', 'invalid', 'missing'], '九条拒绝')

  const r2 = boardOps.applyBoardOps(r.board, [{ op: 'remove_element', id: 'c1' }])
  assert(r2.applied === 1, '删元素生效')
  eq(r2.board.edges, [], '指向 c1 的边一并删掉')
})

test('批量：未知 op / 非对象 / 缺 op 字段 → unknown/invalid，其余照常应用', () => {
  const r = boardOps.applyBoardOps(doc([node('c1', 0, 0)]), [
    { op: 'teleport' },
    null,
    { nodeId: 'c1' },
    { op: 'add_node', node: node('c2', 10, 10) },
  ])
  assert(r.applied === 1, '只有 add_node 生效')
  eq(r.skipped.map((s) => s.reason), ['unknown', 'invalid', 'invalid'], '三种坏输入都不抛异常')
})

test('不 mutate 输入：深比较原文档不变，且返回的是新对象', () => {
  const base = doc([node('c1', 0, 0), artNode('a1', 300, 0)], [{ id: 'e1', from: 'c1', to: 'a1' }])
  const before = JSON.stringify(base)
  const r = boardOps.applyBoardOps(base, [
    { op: 'move_node', nodeId: 'c1', frame: { x: 99, y: 99 } },
    { op: 'update_node', nodeId: 'a1', patch: { artifact: { version: 7 } } },
    { op: 'remove_node', nodeId: 'c1' },
  ])
  assert(JSON.stringify(base) === before, '入参文档一个字节都没变')
  assert(r.board !== base, '生效时返回新文档对象')
  assert(r.board.nodes !== base.nodes, 'nodes 是新数组')
  const c1 = base.nodes.find((n) => n.id === 'c1')
  assert(c1.x === 0 && c1.y === 0, '原节点对象也没被就地改')
  assert(base.edges.length === 1, '原 edges 保留')
})

test('一条都没生效时返回入参本身（引用相等，不造空快照）', () => {
  const base = doc([node('c1', 0, 0)])
  const r = boardOps.applyBoardOps(base, [{ op: 'move_node', nodeId: 'ghost', frame: { x: 1 } }])
  assert(r.applied === 0 && r.board === base, '同一引用')
})

// —— ① 纯函数：SelectionRef ——

test('selectionKey：四变体各自稳定且互不相同', () => {
  const refs = [
    { kind: 'board_node', boardId: 'b1', nodeId: 'n1' },
    { kind: 'artifact', boardId: 'b1', nodeId: 'n1', artifactId: 'art_x', version: 3, entry: 'index.html' },
    { kind: 'html_element', boardId: 'b1', nodeId: 'n1', artifactId: 'art_x', version: 3, selector: 'h1', nid: 'nid_7' },
    { kind: 'board_element', boardId: 'b1', elementId: 'c1' },
  ]
  const keys = refs.map(sel.selectionKey)
  eq(keys, ['b1:node:n1', 'b1:artifact:n1@3', 'b1:html:n1@3:nid_7', 'b1:el:c1'], '四种键的形状')
  assert(new Set(keys).size === 4, '四变体互不撞键')
  assert(sel.selectionKey(refs[0]) === keys[0], '同一个 ref 永远同一个键')
  assert(sel.isSameSelection(refs[1], { ...refs[1] }), '同内容不同对象视为同一选区')
  assert(!sel.isSameSelection(refs[1], { ...refs[1], version: 4 }), '版本不同就不是同一选区')
  assert(!sel.isSameSelection(refs[0], refs[3]), '跨 kind 不同')
  assert(sel.selectionKey({ ...refs[2], nid: undefined }) === 'b1:html:n1@3:h1', '没有 nid 时退回 selector')
})

test('htmlSelectionRef：字段齐全，nid 可选且不带空键', () => {
  const withNid = sel.htmlSelectionRef({ boardId: 'b1', nodeId: 'n1', artifactId: 'art_x', version: 3, selector: 'h1', nid: 'nid_7' })
  eq(withNid, {
    kind: 'html_element', boardId: 'b1', nodeId: 'n1', artifactId: 'art_x', version: 3, selector: 'h1', nid: 'nid_7',
  }, '带 nid 的字段')
  const plain = sel.htmlSelectionRef({ boardId: 'b1', nodeId: 'n1', artifactId: 'art_x', version: 3, selector: 'h1' })
  assert(!('nid' in plain), '没有 nid 时不留空键')
  assert(sel.selectionKey(plain) === 'b1:html:n1@3:h1', '键退回 selector')
})

test('selectionRefsForBoard：follow latest 解析成具体版本；解析不出来就丢弃', () => {
  const board = doc([artNode('a1', 0, 0, 0), artNode('a2', 0, 0, 3)])
  // 缺省（没有 resolver）：version=0 的节点按"没有版本"丢弃，既有行为不变。
  const plain = sel.selectionRefsForBoard(board, ['a1', 'a2'], 'b1')
  assert(plain.length === 1 && plain[0].nodeId === 'a2', '没有 resolver 时只留 pin 住的节点')
  // 给了 resolver：follow 的节点带上解析后的版本（Agent 需要具体版本才能落 design op）。
  const resolved = sel.selectionRefsForBoard(board, ['a1', 'a2'], 'b1', () => 7)
  assert(resolved.length === 2, '解析成功时 follow 节点也进选区')
  assert(resolved[0].version === 7, 'ref.version 是解析后的具体版本，不是 0')
  // 解析失败（产物已删）：仍然丢弃 —— 一条 version=0 的 ref 落不了地。
  const gone = sel.selectionRefsForBoard(board, ['a1'], 'b1', () => 0)
  assert(gone.length === 0, '解析不出来就丢弃')
})

// —— ② 真 store：applyOps / updateArtifactNodeVersion ——

const realSetTimeout = global.setTimeout
const st = () => useBoardStore.getState()
const tick = () => new Promise((r) => realSetTimeout(r, 0))

const calls = { get: [], save: [], cover: [] }
const req = { workspace: '/ws', artifactId: 'art_a', version: 1, entry: 'artifacts/a/board.json', srcPath: 'artifact:art_a' }
const wire = {
  schema: 1,
  title: 'A',
  nodes: [
    { id: 'n1', kind: 'artifact', frame: { x: 100, y: 100, w: 240, h: 160 }, artifact: { artifactId: 'art_x', version: 3, entry: 'index.html' } },
    { id: 'c1', kind: 'card', frame: { x: 10, y: 20, w: 100, h: 60 }, title: 'A1' },
  ],
  edges: [{ id: 'e1', from: 'n1', to: 'c1' }],
}
globalThis.__BOARD_TRANSPORT__ = {
  artifactBoardGet: (r) => { calls.get.push(r); return Promise.resolve({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: req.entry, board: wire }) },
  artifactBoardSave: (r) => { calls.save.push(r); return Promise.resolve({ ok: true, version: (r.baseVersion ?? 0) + 1, versionId: 'vid' }) },
  artifactCover: (r) => { calls.cover.push(r); return Promise.resolve({ ok: true, dataUrl: 'data:image/png;base64,AAA' }) },
}

async function reset() {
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
  useAppStore.setState({
    workspace: '/ws',
    openArtifactTab: async () => ({ ok: true }),
    setRightMaximized: () => {},
  })
  await st().openArtifact(req)
  if (!st().ready) throw new Error('store 打开 Board 失败（桩没接上）')
}

test('store.applyOps：有生效才进历史/标脏；全被跳过时原样不动', async () => {
  await reset()
  assert(st().ready && st().board.nodes.length === 2, 'Board 已落地')
  const before = st().board
  const past0 = st().past.length

  const noop = st().applyOps([{ op: 'move_node', nodeId: 'ghost', frame: { x: 1 } }])
  assert(noop.applied === 0 && noop.skipped.length === 1, '全跳过时如实返回 skipped')
  assert(st().board === before, '没生效就不换 board 引用')
  assert(st().past.length === past0, '没生效不进历史')
  assert(st().dirty === false, '没生效不标脏')

  const r = st().applyOps([{ op: 'move_node', nodeId: 'c1', frame: { x: 50, y: 60 } }])
  assert(r.applied === 1, '移动生效')
  assert(st().board !== before, '生效后 board 是新对象')
  assert(st().past.length === past0 + 1, '进一条历史')
  assert(st().dirty === true, '标脏（之后由防抖保存落盘）')
  const c1 = st().board.nodes.find((n) => n.id === 'c1')
  assert(c1.x === 50 && c1.y === 60, '坐标真的改了')

  st().undo()
  const back = st().board.nodes.find((n) => n.id === 'c1')
  assert(back.x === 10, '撤销回到 applyOps 之前（历史里是整份文档快照）')
})

test('store.applyOps：未落地的板拒绝编辑（不把空骨架写成用户的板）', async () => {
  await reset()
  st().closeBoard()
  useBoardStore.setState({ ready: false })
  const before = st().board
  const r = st().applyOps([{ op: 'add_element', element: { id: 'n9', type: 'note', x: 0, y: 0, w: 100, h: 80, text: 'x' } }])
  assert(r.applied === 0, 'ready=false 时 applied=0')
  assert(st().board === before, '骨架没被改（引用都没换）')
  assert(!st().board.nodes.some((n) => n.id === 'n9'), '新元素没进文档')
})

test('store.updateArtifactNodeVersion：只改匹配节点版本 + 丢封面；版本不回退', async () => {
  await reset()
  await st().loadCover('art_x', 3)
  assert(st().covers['art_x@3'] === 'data:image/png;base64,AAA', '旧版本封面先缓存上')

  st().updateArtifactNodeVersion('n1', 4)
  const n1 = st().board.nodes.find((n) => n.id === 'n1')
  assert(n1.artifact.version === 4, '钉住版本前移')
  assert(st().covers['art_x@3'] === undefined, '旧版本封面被丢掉（不能挂到新版本号上）')
  assert(st().dirty === true, '标脏')
  assert(st().board.nodes.length === 2, '只改这一个节点')

  const c1 = st().board.nodes.find((n) => n.id === 'c1')
  assert(c1.x === 10 && c1.title === 'A1', '元素节点不受影响')

  st().updateArtifactNodeVersion('n1', 2)
  assert(st().board.nodes.find((n) => n.id === 'n1').artifact.version === 4, '版本不回退')

  st().updateArtifactNodeVersion('c1', 9)
  assert(st().board.nodes.find((n) => n.id === 'c1').artifact === undefined, '非 ArtifactNode 不动')
})

// —— ③ editAdapter.applyEditOps（真 store + 可控 design 回执）——

const SRC = 'artifact:art_x@v3'

async function adapterSetup(reply) {
  await reset()
  const designCalls = []
  useAppStore.setState({
    artifactViewMeta: { [SRC]: { title: 'x', version: 3, entry: 'index.html' } },
    applyArtifactDesignOps: async (srcPath, ops) => { designCalls.push({ srcPath, ops }); return reply },
  })
  return designCalls
}

test('applyEditOps：Board 先应用、design 后应用，成功后把节点钉到新版本', async () => {
  const designCalls = await adapterSetup({ ok: true, version: 4, changed: true })
  const r = await applyEditOps(
    [
      { op: 'move_node', nodeId: 'c1', frame: { x: 50, y: 60 } },
      { op: 'design', ops: [{ op: 'setText', selector: 'h1', text: 'X' }] },
    ],
    { boardId: 'art_a', nodeId: 'n1', artifactId: 'art_x', baseVersion: 3 },
  )
  assert(r.ok && r.applied === 2, '两段都生效（1 条 Board + 1 条元素 op）')
  assert(r.version === 4, '回执版本带回调用方')
  assert(designCalls.length === 1 && designCalls[0].srcPath === SRC, 'design 走钉住版本的 srcPath')
  eq(designCalls[0].ops, [{ op: 'setText', selector: 'h1', text: 'X' }], '元素级 ops 原样透传')
  assert(st().board.nodes.find((n) => n.id === 'c1').x === 50, 'Board 那一段真的落地了')
  assert(st().board.nodes.find((n) => n.id === 'n1').artifact.version === 4, '节点版本前移到 4')
})

test('applyEditOps：follow latest 的节点用 latest 当基准（baseVersion=0 不是"缺参数"）', async () => {
  await reset()
  // 把 n1 切成 follow latest，并把产物列表的 latest 写进 App store。
  st().applyOps([{ op: 'update_node', nodeId: 'n1', patch: { artifact: { version: 0 } } }])
  assert(st().board.nodes.find((n) => n.id === 'n1').artifact.version === 0, '节点已跟随最新')
  const designCalls = []
  useAppStore.setState({
    artifacts: { ...useAppStore.getState().artifacts, items: [{ id: 'art_x', latest: 5 }] },
    artifactViewMeta: { 'artifact:art_x@v5': { title: 'x', version: 5, entry: 'index.html' } },
    applyArtifactDesignOps: async (srcPath, ops) => { designCalls.push({ srcPath, ops }); return { ok: true, version: 6, changed: true } },
  })
  const r = await applyEditOps(
    [{ op: 'design', ops: [{ op: 'setText', selector: 'h1', text: 'X' }] }],
    // 调用方按节点引用填 baseVersion 时只会得到 0（follow latest 没有具体版本）。
    { boardId: 'art_a', nodeId: 'n1', artifactId: 'art_x', baseVersion: 0 },
  )
  assert(r.ok, `follow latest 应该能改稿: ${r.error ?? ''}`)
  assert(designCalls.length === 1 && designCalls[0].srcPath === 'artifact:art_x@v5', '基准解析成当前 latest 的 srcPath')
  assert(st().board.nodes.find((n) => n.id === 'n1').artifact.version === 0, '改稿成功后节点仍然跟随最新（不被钉住）')
})

test('applyEditOps：design 失败时返回已应用的 Board 数 + error（不假装全成功）', async () => {
  await adapterSetup({ ok: false, error: 'boom', code: 'VERSION_CONFLICT' })
  const r = await applyEditOps(
    [
      { op: 'move_node', nodeId: 'c1', frame: { x: 70, y: 80 } },
      { op: 'design', ops: [{ op: 'setStyle', selector: 'h1', prop: 'color', value: '#f00' }] },
    ],
    { boardId: 'art_a', nodeId: 'n1', artifactId: 'art_x', baseVersion: 3 },
  )
  assert(r.ok === false && r.applied === 1, 'applied 记的是 Board 那一截')
  assert(r.error === 'boom' && r.code === 'VERSION_CONFLICT', '错误与类别如实带回')
  assert(st().board.nodes.find((n) => n.id === 'c1').x === 70, 'Board 改动保留（不回滚已生效的部分）')
  assert(st().board.nodes.find((n) => n.id === 'n1').artifact.version === 3, '失败时节点版本不动')
})

test('applyEditOps：缺 nodeId/artifactId/baseVersion 明确失败，不静默跳过 design', async () => {
  await adapterSetup({ ok: true, version: 4, changed: true })
  const r = await applyEditOps(
    [{ op: 'design', ops: [{ op: 'setText', selector: 'h1', text: 'X' }] }],
    { boardId: 'art_a' },
  )
  assert(r.ok === false && r.code === 'MISSING_CTX', '缺上下文 → MISSING_CTX')
  assert(r.applied === 0, '一条都没生效')
})

test('applyEditOps：预览没在该版本打开 / 版本不一致 → 明确拒绝（不拿错的基准去改）', async () => {
  await adapterSetup({ ok: true, version: 4, changed: true })
  useAppStore.setState({ artifactViewMeta: {} })
  const missing = await applyEditOps(
    [{ op: 'design', ops: [{ op: 'setText', selector: 'h1', text: 'X' }] }],
    { boardId: 'art_a', nodeId: 'n1', artifactId: 'art_x', baseVersion: 3 },
  )
  assert(missing.ok === false && missing.code === 'PREVIEW_NOT_OPEN', '没有预览 → PREVIEW_NOT_OPEN')

  useAppStore.setState({ artifactViewMeta: { [SRC]: { title: 'x', version: 2, entry: 'index.html' } } })
  const drift = await applyEditOps(
    [{ op: 'design', ops: [{ op: 'setText', selector: 'h1', text: 'X' }] }],
    { boardId: 'art_a', nodeId: 'n1', artifactId: 'art_x', baseVersion: 3 },
  )
  assert(drift.ok === false && drift.code === 'VERSION_MISMATCH', '标签版本与 baseVersion 不一致 → VERSION_MISMATCH')
})

test('applyEditOps：板不对/节点引用不对时拒绝（不许写到别的板或别的产物上）', async () => {
  await adapterSetup({ ok: true, version: 4, changed: true })
  const wrongBoard = await applyEditOps(
    [{ op: 'move_node', nodeId: 'c1', frame: { x: 1 } }],
    { boardId: 'art_other' },
  )
  assert(wrongBoard.ok === false && wrongBoard.code === 'BOARD_MISMATCH', 'boardId 不匹配 → BOARD_MISMATCH')
  assert(st().board.nodes.find((n) => n.id === 'c1').x === 10, '板没被改')

  const wrongArt = await applyEditOps(
    [{ op: 'design', ops: [{ op: 'setText', selector: 'h1', text: 'X' }] }],
    { boardId: 'art_a', nodeId: 'n1', artifactId: 'art_other', baseVersion: 3 },
  )
  assert(wrongArt.ok === false && wrongArt.code === 'NODE_MISMATCH', '节点引用别的产物 → NODE_MISMATCH')
})

test('applyEditOps：空批次 / Board 段全被跳过时不发 design', async () => {
  const designCalls = await adapterSetup({ ok: true, version: 4, changed: true })
  const empty = await applyEditOps([], { boardId: 'art_a' })
  assert(empty.ok === false && empty.code === 'EMPTY', '空批次直接失败')

  const r = await applyEditOps(
    [
      { op: 'move_node', nodeId: 'ghost', frame: { x: 1 } },
      { op: 'design', ops: [{ op: 'setText', selector: 'h1', text: 'X' }] },
    ],
    { boardId: 'art_a', nodeId: 'n1', artifactId: 'art_x', baseVersion: 3 },
  )
  assert(r.ok === false && r.code === 'NO_BOARD_OP', 'Board 段全跳过 → NO_BOARD_OP')
  assert(designCalls.length === 0, 'Board 没落地就不改稿（不留半截状态）')
  assert(r.skipped && r.skipped.length === 1 && r.skipped[0].reason === 'missing', 'skipped 如实带回')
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
console.log(failed ? `\n失败 ${failed} 项` : `\n全部通过（${cases.length} 项 / ${pass} 条断言）`)
process.exit(failed ? 1 : 0)
