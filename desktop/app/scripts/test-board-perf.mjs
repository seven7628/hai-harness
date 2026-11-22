// Board 性能回归（P2-11）：用真实 store 在 Node 里量「一次手势写多少次状态」。
//
// 为什么量通知数而不是毫秒：一次 `set()` = 一次全量订阅通知 = 一次 React 重渲。这个数字
// 与机器快慢无关，是**结构性的**；毫秒只能看趋势（CI 机器差十倍，断言毫秒等于掷骰子）。
// 所以这里对通知数/历史条数做硬断言，耗时只打印。
//
// 三条口径：
//   · 通知数 = zustand `subscribe` 被调用次数（每次 `set()` 一次）；
//   · 全量 map = 每次写入都 `nodes.map` 一遍整块板，通知数 × 节点数就是这一轮扫过的节点量；
//   · 历史条数 = `past.length` 的增量（一次手势 / 一次连按只能进一条）。
//
// 用法：node scripts/test-board-perf.mjs
// 注意：与 test-board-store.mjs 同一套 harness（esbuild 打包真实 store + 传输层桩），
// 但**不打开文档**：这里只量热路径，open 的异步回包与 1.2s 落盘防抖都只会污染计时。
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

// 只把 Board store 的 `../transport` 换成桩：别的模块（useAppStore / 白板）仍用真实 mock。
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

const dir = mkdtempSync(join(tmpdir(), 'board-perf-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export { useBoardStore } from ${JSON.stringify(join(src, 'store/useBoardStore.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
].join('\n'))
const outfile = join(dir, 'board-perf.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [stubPlugin, assetPlugin],
})
const { useBoardStore, useAppStore } = require(outfile)

// 传输层不该被碰到：碰到就说明热路径偷偷发了 IPC（那是性能问题，也是逻辑问题）。
globalThis.__BOARD_TRANSPORT__ = new Proxy({}, {
  get: (_t, key) => () => {
    throw new Error(`热路径不该调 transport.${String(key)}`)
  },
})
useAppStore.setState((s) => ({ ...s, workspace: '/ws', artifacts: { ...s.artifacts, items: [] } }))

const sleep = (ms) => new Promise((r) => realSetTimeout(r, ms))
const st = () => useBoardStore.getState()

// —— 夹具：500 节点（每 5 个一个 ArtifactNode）、选中 50 个 ——
const NODES = 500
const SELECTED = 50
const REPS = 20

function makeBoard() {
  const nodes = []
  for (let i = 0; i < NODES; i++) {
    const x = (i % 25) * 260
    const y = Math.floor(i / 25) * 200
    if (i % 5 === 0) {
      nodes.push({
        id: `n${i}`, kind: 'artifact', frame: { x, y, w: 240, h: 160 },
        artifact: { artifactId: `art_${i}`, version: 1, entry: 'index.html' },
      })
    } else {
      nodes.push({ id: `n${i}`, kind: 'card', type: 'card', x, y, w: 200, h: 120, title: `card ${i}` })
    }
  }
  return { schema: 1, title: 'perf', nodes, edges: [] }
}

function reset() {
  const board = makeBoard()
  useBoardStore.setState({
    open: false, source: undefined, ready: true, loading: false, dirty: false,
    error: '', conflict: false, note: '', past: [], future: [],
    board, viewport: { x: 48, y: 40, k: 1 }, selection: board.nodes.slice(0, SELECTED).map((n) => n.id),
    size: { w: 1440, h: 900 },
  })
}

/** 数一次同步写入期间 store 通知了几次（= 几次 React 重渲）。 */
function countNotifications(fn) {
  let n = 0
  const unsub = useBoardStore.subscribe(() => { n++ })
  try {
    fn()
  } finally {
    unsub()
  }
  return n
}

/** 模拟一次手势：begin → 热路径（只数这一段）→ end（手势结束的那一条历史）。 */
function gesture(fn) {
  const s = st()
  s.beginGesture()
  const notif = countNotifications(fn)
  st().endGesture()
  return notif
}

function nodeRect(n) {
  return n.kind === 'artifact' ? n.frame : { x: n.x, y: n.y, w: n.w, h: n.h }
}

/** 每轮换一个偏移量：坐标不变时热路径会早退，测出来的是「什么都没做」。 */
const offset = (rep) => (rep + 1) * 8

const rows = []
/**
 * 跑 REPS 轮，取通知数 / 耗时平均值。预热一轮不计时（JIT 与首次分配不进趋势）。
 *
 * `setup` 在计时/计通知**之外**跑：真实 flushGesture 的手柄矩形来自手势开始时的
 * `origins`，不在热路径里现查。把它算进去会让两边同样变慢，反而看不出 store 侧的差别。
 */
async function bench(label, fn, { history = 1, setup } = {}) {
  reset()
  fn(0, setup ? setup() : undefined)
  let notif = 0
  const t0 = process.hrtime.bigint()
  for (let rep = 0; rep < REPS; rep++) {
    reset()
    const ctx = setup ? setup() : undefined
    notif += fn(rep, ctx)
    // 一次手势 / 一次连按只能进一条历史：多一条就是撤销栈被逐帧写穿。
    if (history > 0) assert.equal(st().past.length, history, `${label}：历史条数应为 ${history}，实际 ${st().past.length}`)
  }
  const ms = Number(process.hrtime.bigint() - t0) / 1e6 / REPS
  rows.push({ label, notif: notif / REPS, map: (notif / REPS) * NODES, ms })
}

/** 选中节点的当前矩形：手势开始时抓一次，热路径只做加法（与 d.origins 同形）。 */
const selRects = () => {
  const s = st()
  const m = new Map()
  for (const id of s.selection) m.set(id, nodeRect(s.board.nodes.find((n) => n.id === id)))
  return m
}

// —— ① 基线：逐节点写（flushGesture 改造前的形状）——
const perNodeMove = (rep, rects) => {
  const d = offset(rep)
  return gesture(() => {
    for (const [id, r] of rects) st().moveNode(id, r.x + d, r.y + d)
  })
}

const perNodeFrame = (rep, rects) => {
  const d = offset(rep)
  return gesture(() => {
    for (const [id, r] of rects) st().setNodeFrame(id, { x: r.x, y: r.y, w: r.w + d, h: r.h + d })
  })
}

// —— ② 批量：一次手势 = 一次通知（S2 之后 flushGesture 的形状）——
const batchMove = (rep, rects) => {
  const d = offset(rep)
  return gesture(() => {
    const updates = []
    for (const [id, r] of rects) updates.push({ id, x: r.x + d, y: r.y + d })
    st().moveNodes(updates)
  })
}

const batchFrame = (rep, rects) => {
  const d = offset(rep)
  return gesture(() => {
    const updates = []
    for (const [id, r] of rects) updates.push({ id, frame: { x: r.x, y: r.y, w: r.w + d, h: r.h + d } })
    st().setNodeFrames(updates)
  })
}

assert.equal(typeof st().moveNodes, 'function', 'store 应提供批量动作 moveNodes')
assert.equal(typeof st().setNodeFrames, 'function', 'store 应提供批量动作 setNodeFrames')

await bench(`逐节点 moveNode ×${SELECTED}（基线）`, perNodeMove, { setup: selRects })
await bench(`逐节点 setNodeFrame ×${SELECTED}（基线）`, perNodeFrame, { setup: selRects })
await bench(`moveNodes(${SELECTED})（批量）`, batchMove, { setup: selRects })
await bench(`setNodeFrames(${SELECTED})（批量）`, batchFrame, { setup: selRects })

// 批量动作必须继承逐条调用的三条语义：早退、NaN/非正尺寸校验、未知 id 不写。
{
  reset()
  const ids = st().selection
  const rects = selRects()
  const same = ids.map((id) => ({ id, x: rects.get(id).x, y: rects.get(id).y }))
  assert.equal(countNotifications(() => st().moveNodes(same)), 0, '坐标没变的批量拖动不许通知')
  const bad = ids.map((id) => ({ id, frame: { x: NaN, y: 0, w: 10, h: 10 } }))
  assert.equal(countNotifications(() => st().setNodeFrames(bad)), 0, 'NaN 矩形必须被挡掉')
  const tiny = ids.map((id) => ({ id, frame: { x: 0, y: 0, w: 0, h: 10 } }))
  assert.equal(countNotifications(() => st().setNodeFrames(tiny)), 0, '非正尺寸必须被挡掉')
  assert.equal(countNotifications(() => st().moveNodes([{ id: 'nope', x: 1, y: 2 }])), 0, '未知 id 不许写')
  // 混在合法批次里的坏条目只丢自己，其余照常落地。
  const mixed = [{ id: ids[0], x: 40, y: 40 }, { id: ids[1], x: NaN, y: 0 }]
  assert.equal(countNotifications(() => st().moveNodes(mixed)), 1, '合法条目仍要落地（一次通知）')
  assert.equal(nodeRect(st().board.nodes[0]).x, 40, '第一条应落到 (40,40)')
}

// —— ③ nudge 连按：10 次按键只合并成一条历史 ——
reset()
await sleep(650) // 模块级合并窗口（600ms）跨用例共享：先让它过期，本用例才有确定的起点
{
  const before = st().board.nodes[0]
  const x0 = nodeRect(before).x
  const past0 = st().past.length
  const notif = countNotifications(() => {
    for (let i = 0; i < 10; i++) st().nudge(1, 0)
  })
  assert.equal(st().past.length, past0 + 1, `nudge 连按 10 次应只进一条历史，实际 ${st().past.length - past0}`)
  assert.equal(nodeRect(st().board.nodes[0]).x, x0 + 10, 'nudge 连按 10 次应累计位移 10px')
  assert.equal(notif, 10, `nudge 每次都要重渲（10 次），实际 ${notif}`)
  rows.push({ label: 'nudge 连按 10 次（合并历史）', notif, map: notif * NODES, ms: 0, note: '历史 1 条' })
}

// —— 报表：只打印，不断言毫秒 ——
const width = (s) => [...s].reduce((w, ch) => w + (/[\u4e00-\u9fff]/.test(ch) ? 2 : 1), 0)
const pad = (s, n) => s + ' '.repeat(Math.max(0, n - width(s)))

console.log(`\nBoard 性能基线 · ${NODES} 节点 / 选中 ${SELECTED} · ${REPS} 次平均（毫秒只看趋势）\n`)
console.log(`  ${pad('路径', 34)}${pad('通知', 10)}${pad('全量 map', 12)}耗时`)
for (const r of rows) {
  const notif = `${r.notif.toFixed(r.notif % 1 ? 1 : 0)} 次`
  console.log(`  ${pad(r.label, 34)}${pad(notif, 10)}${pad(`${r.map.toFixed(0)} 次`, 12)}${r.ms ? `${r.ms.toFixed(2)} ms` : '—'}${r.note ? `  · ${r.note}` : ''}`)
}
console.log('')

// 基线口径：逐节点写 = 每个选中节点一条通知（这正是要消掉的 O(N×M)）。
assert.equal(rows[0].notif, SELECTED, `逐节点 moveNode 的通知数应等于选中节点数 ${SELECTED}`)
assert.equal(rows[1].notif, SELECTED, `逐节点 setNodeFrame 的通知数应等于选中节点数 ${SELECTED}`)
// 批量口径：整段手势只通知一次 —— 与选中节点数无关（500 个选中也一样）。
assert.equal(rows[2].notif, 1, 'moveNodes 一次手势只该通知一次')
assert.equal(rows[3].notif, 1, 'setNodeFrames 一次手势只该通知一次')
console.log(`✓ 逐节点写 = ${SELECTED} 次通知；批量写 = 1 次通知（全量 nodes.map ${SELECTED} 次 → 1 次）\n`)
