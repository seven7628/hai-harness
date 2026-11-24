#!/usr/bin/env node
// P1-D1 画布内 Design Mode 的验收（计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md
// §3.1.5「多元素」/ §3.6.1–3.6.3 / §4.5.2 / §4.9 与不变量 I1/I2/I8/I11/I14/I15）。
//
// 为什么这些必须在纯层与 store 层钉住（每条都对应一类"只有真窗口才现形"的 bug）：
//   ① 设计源键（`board:<boardId>:<nodeId>`）必须与标签的 `artifact:<id>@vN` **永不相交**：
//      相交 = 画布上的选区/撤销栈/面板会盖到 FocusView 标签上；
//   ② 一块板同时最多一个活跃 DesignSession（I2），且它必须属于当前 live 节点；
//      跨 frame 选择要**显式退出并说明**（I14），不是静默丢掉；
//   ③ `enabled` 只认 `inspector_enabled`（§5.1 不变式 1）；注入被拦 → blocked + code（I11）；
//   ④ 一次提交 = 一个新版本 = 一个撤销组；版本回写节点、旧快照失效、视图换 URL；
//   ⑤ 退出/live 退出/关板/换板/删节点都必须收干净（I12：不留下 stale 会话）。
//
// 用法：cd desktop/app && npm run test:canvas-design
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
const eq = (actual, expected, m) => {
  const a = JSON.stringify(actual)
  const e = JSON.stringify(expected)
  if (a !== e) throw new Error(`断言失败: ${m}\n     实际: ${a}\n     期望: ${e}`)
  ok(m)
}
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))
async function waitFor(fn, { timeout = 4000, label = '条件', interval = 25 } = {}) {
  const end = Date.now() + timeout
  let last
  while (Date.now() < end) {
    try {
      const v = await fn()
      if (v) return v
      last = v
    } catch (e) {
      last = e
    }
    await sleep(interval)
  }
  throw new Error(`等待超时：${label}${last instanceof Error ? `（${last.message}）` : ''}`)
}

// localStorage：store 里有少量持久化读（与本用例无关，给个内存实现即可）。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// —— 宿主 API 桩（设计与画布共用一条 transport 面）——
const calls = { evaluate: [], designApply: [], preview: [], renderOpen: [], renderClose: [] }
let dispatchEvent = () => {}
let nonce = 'nX'
let selectionInfo = {
  selector: 'h1',
  dataSrc: 'artifacts/page/index.html:4:3',
  tag: 'h1',
  text: 'Hello',
  textEditable: true,
  styles: { 'font-size': '24px', color: 'rgb(0, 0, 0)', 'background-color': 'rgba(0, 0, 0, 0)', margin: '0px', padding: '0px' },
  inline: '',
  editable: true,
  patched: 0,
  artifactId: 'art_x',
  version: 1,
  count: 1,
}
let autoAck = true
let designApplyImpl = async () => ({ ok: true, version: 2, changed: true, inverse: [] })

global.window = {
  desktop: {
    artifactEvaluate: async (req) => {
      calls.evaluate.push(req)
      const expr = String(req.expr ?? '')
      if (expr.includes('__inspector.js')) return { ok: true, value: nonce }
      if (expr.includes('setDesign(true)')) {
        if (autoAck && String(req.srcPath).startsWith('board:')) {
          const version = Number(useAppStoreRef?.getState?.().canvasDesign?.version ?? 0) || 1
          queueMicrotask(() => dispatchEvent({
            event_type: 'artifact_inspector',
            session_id: 's1',
            artifact: 'art_x',
            version,
            message: { type: 'inspector_enabled', payload: { nonce, artifactId: 'art_x', version } },
          }))
        }
        return { ok: true, value: true }
      }
      if (expr.includes('setDesign(false)')) return { ok: true, value: true }
      if (expr.includes('.selectionInfo')) return { ok: true, value: selectionInfo }
      if (expr.includes('.applyPreviewOps')) return { ok: true, value: { ok: true, count: 1 } }
      if (expr.includes('.revertPreviewOps')) return { ok: true, value: { ok: true, remaining: 0 } }
      if (expr.includes('i.clear()')) return { ok: true, value: true }
      return { ok: true, value: true }
    },
    artifactDesignApply: async (req) => {
      calls.designApply.push(req)
      return designApplyImpl(req)
    },
    artifactPreview: async (req) => {
      calls.preview.push(req)
      return { ok: true, url: `http://127.0.0.1:1/ws/art_x/${req.version ?? 1}/sig/index.html?e=1`, version: req.version ?? 1 }
    },
    artifactGet: async () => ({ ok: true, versions: [{ version: 1 }, { version: 2 }], artifact: { id: 'art_x', latest: 2 } }),
    onRenderState: () => () => {},
  },
}
let useAppStoreRef = null

// Board store 的 `../transport` 换成可控桩（与 test-board-store 同一套做法）。
const boardTransportStub = {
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
const assetStub = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}
globalThis.__BOARD_TRANSPORT__ = {
  artifactBoardGet: async () => ({ ok: false, error: 'no get' }),
  artifactBoardSave: async () => ({ ok: true, version: 1 }),
  artifactCover: async () => ({ ok: false }),
  artifactGet: async () => ({ ok: true, versions: [{ version: 1 }], artifact: { id: 'art_x', latest: 1 } }),
  artifactSnapshot: async () => ({ ok: false }),
  renderOpen: async (req) => { calls.renderOpen.push(req); return { ok: true, sessionId: 'rl_new', state: 'mounting' } },
  renderClose: async (req) => { calls.renderClose.push(req); return { ok: true, closed: true } },
  artifactPreview: async (req) => { calls.preview.push(req); return { ok: true, url: 'http://127.0.0.1:1/ws/art_x/2/sig/index.html', version: 2 } },
}

const dir = mkdtempSync(join(tmpdir(), 'canvas-design-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export { useAppStore, dispatchEvent } from ${JSON.stringify(join(__dirname, '../src/store/useAppStore.ts'))}`,
  `export { useBoardStore } from ${JSON.stringify(join(__dirname, '../src/store/useBoardStore.ts'))}`,
  `export * from ${JSON.stringify(join(__dirname, '../src/lib/designSource.ts'))}`,
  `export * from ${JSON.stringify(join(__dirname, '../src/lib/canvasDesign.ts'))}`,
].join('\n'))
const outfile = join(dir, 'canvas-design.cjs')
await build({
  entryPoints: [entry],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  loader: { '.md': 'text', '.svg': 'text', '.png': 'dataurl' },
  plugins: [boardTransportStub, assetStub],
})
const mod = require(outfile)
const { useBoardStore, canvasDesignSrcPath, parseCanvasDesignSrc, isCanvasDesignSrc, applyCanvasDesignEvent, initialCanvasDesign, canvasDesignAcceptsInspectorEvent } = mod
const { useAppStore } = mod
useAppStoreRef = useAppStore
dispatchEvent = mod.dispatchEvent

// ——————————————————————————— 纯层 ———————————————————————————

console.log('\n[1] 设计源键：形状 / 拆分 / 拒绝')
{
  eq(canvasDesignSrcPath('art_board01', 'n1'), 'board:art_board01:n1', '生成 `board:<boardId>:<nodeId>`')
  eq(parseCanvasDesignSrc('board:art_board01:n1'), { boardId: 'art_board01', nodeId: 'n1' }, '拆解回两个 id')
  eq(parseCanvasDesignSrc('artifact:art_x@v3'), null, '产物标签键不是画布键')
  eq(parseCanvasDesignSrc('board:only-one'), null, '少一段 → 不是画布键')
  eq(parseCanvasDesignSrc('board:a:b:c'), null, '多一段 → 拒绝（拆开会有歧义）')
  eq(canvasDesignSrcPath('a:b', 'n1'), '', '含冒号的 id 不生成键')
  eq(canvasDesignSrcPath('', 'n1'), '', '空板 id 不生成键')
  assert(isCanvasDesignSrc('board:art_board01:n1') && !isCanvasDesignSrc('artifact:art_x@v3'), '形状判定与标签键互斥')
  assert(canvasDesignSrcPath('art_board01', 'n1') !== 'artifact:art_x@v1', '画布键与标签键永不相交（「源键隔离」的根）')
}

console.log('\n[2] 会话状态机：enabled 只认确认事件；一次提交 = reload+1')
{
  let s = { ...initialCanvasDesign(), srcPath: 'board:b:n1', boardId: 'b', nodeId: 'n1', artifactId: 'art_x', baseVersion: 1, version: 1, state: 'enabling', epoch: 3 }
  eq(s.state, 'enabling', '初始是 enabling（不是 enabled）')
  s = applyCanvasDesignEvent(s, { type: 'ready', epoch: 3, nonce: 'n1x' })
  eq({ state: s.state, nonce: s.nonce }, { state: 'enabling', nonce: 'n1x' }, 'inspector_ready 只记 nonce，不置 enabled（不变式 1）')
  s = applyCanvasDesignEvent(s, { type: 'enabled', epoch: 3, nonce: 'n1x' })
  eq(s.state, 'enabled', 'inspector_enabled → enabled')
  s = applyCanvasDesignEvent(s, { type: 'applied', epoch: 3, version: 2 })
  eq({ state: s.state, version: s.version, baseVersion: s.baseVersion, reload: s.reload }, { state: 'reloading', version: 2, baseVersion: 2, reload: 1 }, '改稿成功 → reloading + 版本前移 + reload+1')
  s = applyCanvasDesignEvent(s, { type: 'reloaded', epoch: 3, nonce: 'n2x' })
  eq({ state: s.state, nonce: s.nonce }, { state: 'enabling', nonce: 'n2x' }, '视图重开 → enabling，并接受新文档 nonce')
  const stale = applyCanvasDesignEvent(s, { type: 'enabled', epoch: 2, nonce: 'n2x' })
  eq(stale.state, 'enabling', '旧世代的 enabled 被丢弃')
  const blocked = applyCanvasDesignEvent(s, { type: 'blocked', epoch: 3, code: 'INSPECTOR_TIMEOUT', reason: 'timeout' })
  eq({ state: blocked.state, code: blocked.code }, { state: 'blocked', code: 'INSPECTOR_TIMEOUT' }, '失败 → blocked + code')
  const closed = applyCanvasDesignEvent(blocked, { type: 'close', epoch: 4 })
  eq({ state: closed.state, srcPath: closed.srcPath, reload: closed.reload }, { state: 'idle', srcPath: '', reload: 0 }, 'close → idle 且 reload 归零')
}

console.log('\n[3] 事件归属：nonce 优先，握手窗口才按 (artifact, version) 认领')
{
  const base = { ...initialCanvasDesign(), srcPath: 'board:b:n1', boardId: 'b', nodeId: 'n1', artifactId: 'art_x', version: 2, baseVersion: 2, nonce: 'nA', state: 'enabled', epoch: 1 }
  assert(canvasDesignAcceptsInspectorEvent({ session: base, type: 'design_action', eventArtifact: 'art_x', eventVersion: 2, nonce: 'nA' }), 'nonce 一致的动作事件归画布会话')
  assert(!canvasDesignAcceptsInspectorEvent({ session: base, type: 'design_action', eventArtifact: 'art_x', eventVersion: 2, nonce: 'nB' }), 'nonce 不一致的动作事件不归画布（可能是 FocusView 标签）')
  assert(!canvasDesignAcceptsInspectorEvent({ session: base, type: 'design_action', eventArtifact: 'art_y', eventVersion: 2, nonce: 'nA' }), '别的产物的事件不归画布')
  assert(!canvasDesignAcceptsInspectorEvent({ session: base, type: 'design_action', eventArtifact: 'art_x', eventVersion: 1, nonce: 'nA' }), '版本不一致的事件不归画布')
  const enabling = { ...base, state: 'enabling', nonce: '' }
  assert(canvasDesignAcceptsInspectorEvent({ session: enabling, type: 'inspector_enabled', eventArtifact: 'art_x', eventVersion: 2, nonce: 'nZ' }), '握手窗口里 inspector_enabled 可按 (artifact, version) 认领')
  assert(!canvasDesignAcceptsInspectorEvent({ session: enabling, type: 'design_action', eventArtifact: 'art_x', eventVersion: 2, nonce: 'nZ' }), '握手窗口里动作事件仍必须 nonce 一致')
}

// ——————————————————————————— store 层 ———————————————————————————

const SRC = 'board:art_board:n1'

function reset() {
  try { useBoardStore.getState().closeBoard() } catch { /* 可能本来就关着 */ }
  useAppStore.getState().exitCanvasDesign('reset')
  calls.evaluate.length = 0
  calls.designApply.length = 0
  calls.preview.length = 0
  calls.renderOpen.length = 0
  calls.renderClose.length = 0
  nonce = 'nX'
  autoAck = true
  selectionInfo = { ...selectionInfo, count: 1, selector: 'h1' }
  designApplyImpl = async () => ({ ok: true, version: 2, changed: true, inverse: [] })
  useAppStore.setState({
    workspace: '/ws',
    activeSessionId: 's1',
    artifacts: { ...useAppStore.getState().artifacts, items: [{ id: 'art_x', title: 'X', type: 'html', latest: 1 }] },
    artifactDesign: {},
    artifactSelectionInfo: {},
    artifactDesignHistory: {},
    artifactViewMeta: {},
    artifactChips: [],
    boardSelectionRefs: [],
    canvasDesign: initialCanvasDesign(),
  })
  useBoardStore.setState({
    open: true,
    ready: true,
    source: { workspace: '/ws', artifactId: 'art_board', version: 1, entry: 'artifacts/b.json', srcPath: 'artifact:art_board' },
    board: {
      schema: 2,
      title: 'B',
      viewport: { x: 0, y: 0, k: 1 },
      nodes: [{
        id: 'n1',
        kind: 'artifact',
        frame: { x: 100, y: 100, w: 390, h: 844 },
        artifact: { artifactId: 'art_x', version: 1, entry: 'artifacts/page/index.html', viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } },
      }],
      edges: [],
    },
    selection: [],
    canvasLive: { nodeId: 'n1', sessionId: 'rl_1', epoch: 7, state: 'live', reason: 'live' },
    artifactNodeMeta: {},
    artifactNodeHealth: {},
    snapshots: {},
    snapshotErrors: {},
    past: [],
    future: [],
    note: '',
    dirty: false,
  })
}

/** 进设计并把 Inspector 的确认事件走一遍（autoAck=true 时由 evaluate 桩自动发）。 */
async function enterDesign() {
  const r = await useBoardStore.getState().requestCanvasDesign('n1')
  if (!r.ok) throw new Error(`进设计失败：${r.code} ${r.error}`)
  await waitFor(() => useAppStore.getState().canvasDesign.state === 'enabled', { label: '设计已启用' })
  return r
}

console.log('\n[4] 进入：只能在当前 live 目标上；源键是画布键')
reset()
{
  // 4.1 没有 live：显式拒绝（不是静默什么都不做）
  useBoardStore.setState({ canvasLive: { nodeId: undefined, sessionId: undefined, epoch: 8, state: 'idle', reason: 'idle' } })
  const denied = await useBoardStore.getState().requestCanvasDesign('n1')
  eq({ ok: denied.ok, code: denied.code }, { ok: false, code: 'NOT_LIVE' }, '没有 live 视图 → NOT_LIVE')
  eq(useAppStore.getState().canvasDesign.state, 'idle', '拒绝后没有留下会话')
  eq(calls.evaluate.length, 0, '拒绝时不向任何视图求值')

  // 4.2 live 目标不是这个节点：跨 frame 进入必须拒绝（I2/I14）
  useBoardStore.setState({ canvasLive: { nodeId: 'n2', sessionId: 'rl_1', epoch: 9, state: 'live', reason: 'live' } })
  const other = await useBoardStore.getState().requestCanvasDesign('n1')
  eq({ ok: other.ok, code: other.code }, { ok: false, code: 'NOT_LIVE' }, '不是当前 live 目标的节点 → NOT_LIVE')

  // 4.3 正常进入
  useBoardStore.setState({ canvasLive: { nodeId: 'n1', sessionId: 'rl_1', epoch: 10, state: 'live', reason: 'live' } })
  const r = await enterDesign()
  eq(r.srcPath, SRC, '设计源键是 `board:<boardId>:<nodeId>`')
  const d = useAppStore.getState().artifactDesign[SRC]
  assert(!!d && d.enabled && d.wanted && d.capability.mode === 'full', '合成 srcPath 上的设计槽已启用（面板可复用）')
  const setDesignCall = calls.evaluate.find((c) => String(c.expr).includes('setDesign(true)'))
  eq(setDesignCall?.srcPath, SRC, 'setDesign(true) 发到画布合成键（不是标签的 artifact:）')
  assert(!calls.evaluate.some((c) => String(c.srcPath).startsWith('artifact:')), '画布设计不会向任何产物标签求值（源键隔离）')
  eq(useAppStore.getState().canvasDesign.nonce, 'nX', '会话记下 live 文档的 nonce（事件归属凭据）')
}

console.log('\n[5] 单 active frame：第二条会话 / FocusView 里开着的设计都拒绝')
reset()
{
  await enterDesign()
  // 5.1 切到另一个节点（直接换 live 目标）→ 旧会话必须收（I2）
  useBoardStore.setState({ canvasLive: { nodeId: 'n2', sessionId: 'rl_2', epoch: 11, state: 'live', reason: 'live' } })
  const switched = await useBoardStore.getState().requestCanvasDesign('n2')
  eq(switched.code, 'NO_NODE', '未知节点 → NO_NODE（不猜）')
  eq(useAppStore.getState().canvasDesign.nodeId, 'n1', '失败的请求不会偷走会话')

  // 5.2 FocusView 标签上已经开着设计 → 拒绝（一块板同时只有一个 DesignSession）
  useAppStore.setState({
    artifactDesign: {
      ...useAppStore.getState().artifactDesign,
      'artifact:art_y@v1': { sid: 's1', capability: { mode: 'full', reason: '', editable: true, entry: '', type: 'html', partial: false, max_elements: 0 }, wanted: true, enabled: true, inspector: 'ready', busy: false },
    },
  })
  useAppStore.getState().exitCanvasDesign('case-5')
  useBoardStore.setState({ canvasLive: { nodeId: 'n1', sessionId: 'rl_3', epoch: 12, state: 'live', reason: 'live' } })
  useAppStore.setState({ boardFocusBySrcPath: { 'artifact:art_y@v1': { boardId: 'art_board', nodeId: 'n_other' } } })
  const busy = await useBoardStore.getState().requestCanvasDesign('n1')
  eq({ ok: busy.ok, code: busy.code }, { ok: false, code: 'DESIGN_BUSY' }, '别的节点的 FocusView 设计会话 → DESIGN_BUSY')
  eq(useAppStore.getState().canvasDesign.state, 'idle', '被拒时不创建第二条会话')

  // 5.3 同一个节点的 FocusView 设计会话 → 搬到画布上（不是拒绝）
  autoAck = true
  useAppStore.setState({
    artifactDesign: {
      'artifact:art_y@v1': { sid: 's1', capability: { mode: 'full', reason: '', editable: true, entry: '', type: 'html', partial: false, max_elements: 0 }, wanted: true, enabled: true, inspector: 'ready', busy: false },
    },
    boardFocusBySrcPath: { 'artifact:art_y@v1': { boardId: 'art_board', nodeId: 'n1' } },
  })
  useBoardStore.setState({ canvasLive: { nodeId: 'n1', sessionId: 'rl_3b', epoch: 13, state: 'live', reason: 'live' } })
  const taken = await useBoardStore.getState().requestCanvasDesign('n1')
  eq({ ok: taken.ok }, { ok: true }, '同一个节点的 FocusView 设计会话被搬到画布（不拒绝）')
  eq(useAppStore.getState().artifactDesign['artifact:art_y@v1'].wanted, false, '旧标签的设计意图已收（仍然只有一个 DesignSession）')
  useAppStore.setState({ boardFocusBySrcPath: {} })
  useAppStore.getState().exitCanvasDesign('case-5b')
}

console.log('\n[6] 一次提交 = 一个新版本 = 一个撤销组 + 节点回写 + 快照失效')
reset()
{
  await enterDesign()
  // 旧版本的快照（版本回写后必须失效，不能让旧图冒充新版本）
  useBoardStore.setState({ snapshots: { 'art_x|artifacts/page/index.html|390x844|light': { dataUrl: 'data:old', width: 390, height: 844, documentHeight: 844, dpr: 1, at: 1 } } })
  const ops = [{ op: 'setStyle', selector: 'h1', prop: 'font-size', value: '32px' }]
  const apply = await useAppStore.getState().applyArtifactDesignOps(SRC, ops)
  eq({ ok: apply.ok, version: apply.version }, { ok: true, version: 2 }, '提交成功并回到新版本号')
  eq(calls.designApply.length, 1, '只发一次 design_apply（一个撤销组）')
  eq(calls.designApply[0].base_version, 1, 'base_version = 进入设计时那一版')
  eq(useAppStore.getState().canvasDesign.state, 'reloading', '会话进入 reloading（等新文档接上 Inspector）')
  eq(useAppStore.getState().canvasDesign.version, 2, '会话版本前移到 v2')
  eq(useAppStore.getState().canvasDesign.reload, 1, 'reload+1：控制器的换 URL 信号')
  eq(useAppStore.getState().artifactViewMeta[SRC].version, 2, '读模型的版本前移（下一次提交的 base_version）')
  eq(useBoardStore.getState().board.nodes[0].artifact.version, 2, 'pinned 节点回写到 v2')
  eq(Object.keys(useBoardStore.getState().snapshots), [], '旧版本的快照缓存被清空（会按新版本重截）')
  eq(useAppStore.getState().artifactDesignHistory[SRC]?.undo?.length, 1, '撤销栈只有一组（不是每条 op 一组）')
  assert(!useAppStore.getState().artifacts.items.some((it) => it.id === 'art_x' && it.latest === 1), '产物列表的 latest 一起前移（follow 节点才能解析到新版本）')
}

console.log('\n[7] 换版本后的新文档：重新接上 Inspector（nonce 换新）')
reset()
{
  await enterDesign()
  nonce = 'nY'
  autoAck = false
  designApplyImpl = async () => ({ ok: true, version: 2, changed: true, inverse: [] })
  eq((await useAppStore.getState().applyArtifactDesignOps(SRC, [{ op: 'setStyle', selector: 'h1', prop: 'color', value: 'red' }])).ok, true, '再次提交成功')
  // 旧文档的迟到 disabled 不许收会话（reloading 期间）
  dispatchEvent({ event_type: 'artifact_inspector', session_id: 's1', artifact: 'art_x', version: 1, message: { type: 'inspector_disabled', payload: { nonce: 'nX', artifactId: 'art_x', version: 1 } } })
  await sleep(30)
  eq(useAppStore.getState().canvasDesign.state, 'reloading', '旧文档的迟到 inspector_disabled 被忽略')
  // 新文档 ready → 应自动补发 setDesign(true)（generic handler），这里手动确认事件
  autoAck = true
  dispatchEvent({ event_type: 'artifact_inspector', session_id: 's1', artifact: 'art_x', version: 2, message: { type: 'inspector_ready', payload: { nonce: 'nY', artifactId: 'art_x', version: 2 } } })
  await waitFor(() => useAppStore.getState().canvasDesign.state === 'enabled', { label: '新文档重新启用设计' })
  eq(useAppStore.getState().canvasDesign.nonce, 'nY', '新文档的 nonce 被采纳（事件归属不串）')
  eq(calls.evaluate.filter((c) => String(c.expr).includes('setDesign(true)')).length >= 2, true, '换版本后确实重新注入了一次')
}

console.log('\n[8] 退出 / live 退出 / 跨 frame 选择 / 关板：都必须收干净')
reset()
{
  await enterDesign()
  useAppStore.setState({ artifactChips: [{ artifactId: 'art_x', version: 1, selector: 'h1', key: 'k1' }] })
  useAppStore.getState().exitCanvasDesign('escape')
  eq(useAppStore.getState().canvasDesign.state, 'idle', '退出后回 idle')
  assert(!useAppStore.getState().artifactDesign[SRC], '合成 srcPath 的设计槽被拆掉（不留 stale 会话）')
  assert(calls.evaluate.some((c) => String(c.expr).includes('setDesign(false)')), '退出时向页面发 setDesign(false)')
  eq(useAppStore.getState().artifactChips.length, 0, '这次会话选出来的 chips 一起清（不会带进下一条消息）')

  // live 退出 → 设计会话收
  await enterDesign()
  useBoardStore.getState().exitCanvasLive('escape')
  eq(useAppStore.getState().canvasDesign.state, 'idle', 'live 退出 → 设计会话同时收（I2）')

  // 跨 frame 选择 → 显式退出 + 说明
  useBoardStore.setState({ canvasLive: { nodeId: 'n1', sessionId: 'rl_4', epoch: 20, state: 'live', reason: 'live' } })
  await enterDesign()
  useBoardStore.getState().select('n_other', true)
  eq(useAppStore.getState().canvasDesign.state, 'idle', '画布上 ⇧ 点到另一个节点 → 设计退出（跨 frame 拒绝）')
  assert(/同一个页面/.test(useBoardStore.getState().note), `跨 frame 有可见说明：${useBoardStore.getState().note}`)

  // 关板 → 设计会话收
  useBoardStore.setState({ canvasLive: { nodeId: 'n1', sessionId: 'rl_5', epoch: 21, state: 'live', reason: 'live' } })
  await enterDesign()
  useBoardStore.getState().closeBoard()
  eq(useAppStore.getState().canvasDesign.state, 'idle', '关板 → 设计会话同时收（I12）')
}

console.log('\n[9] 注入失败：blocked + code，绝不停在"看起来在开"')
reset()
{
  autoAck = false
  const p = useBoardStore.getState().requestCanvasDesign('n1')
  await waitFor(() => useAppStore.getState().canvasDesign.state === 'enabling', { label: '进入 enabling' })
  const r = await p
  eq({ ok: r.ok, code: r.code }, { ok: false, code: 'INSPECTOR_TIMEOUT' }, '1.5s 没有 inspector_enabled → INSPECTOR_TIMEOUT')
  const cd = useAppStore.getState().canvasDesign
  eq({ state: cd.state, code: cd.code }, { state: 'blocked', code: 'INSPECTOR_TIMEOUT' }, '会话落到 blocked（带 code）')
  assert(!!cd.reason, `blocked 带人话原因：${cd.reason}`)
  // 重试：同一份 live 文档再注入一次（不重开视图）
  autoAck = true
  const retry = await useAppStore.getState().retryCanvasDesign()
  eq({ ok: retry.ok }, { ok: true }, '重试成功（不需要重开视图）')
  eq(useAppStore.getState().canvasDesign.state, 'enabled', '重试后回到 enabled')
}

console.log('\n[10] 源键隔离：会话退出后的迟到提交不得改别人的稿')
reset()
{
  await enterDesign()
  useAppStore.getState().exitCanvasDesign('case-10')
  const before = calls.designApply.length
  const r = await useAppStore.getState().applyArtifactDesignOps(SRC, [{ op: 'setStyle', selector: 'h1', prop: 'color', value: 'red' }])
  eq({ ok: r.ok, code: r.code }, { ok: false, code: 'BAD_REQUEST' }, '不是当前会话的键 → BAD_REQUEST')
  eq(calls.designApply.length, before, '没有向 bridge 发任何改稿请求')

  // 非 nonce 的动作事件不会落到画布会话（可能是标签的）
  useBoardStore.setState({ canvasLive: { nodeId: 'n1', sessionId: 'rl_6', epoch: 22, state: 'live', reason: 'live' } })
  await enterDesign()
  const beforeAction = useAppStore.getState().artifactDesignUiAction[SRC]
  dispatchEvent({ event_type: 'artifact_inspector', session_id: 's1', artifact: 'art_x', version: 1, message: { type: 'design_action', payload: { nonce: 'other', action: 'text' } } })
  await sleep(20)
  eq(useAppStore.getState().artifactDesignUiAction[SRC], beforeAction, 'nonce 不一致的 design_action 不被画布会话消费')
}

console.log('\n[11] follow-latest：回写不改 pin，只前移 latest 记忆 + 失效旧快照')
reset()
{
  useBoardStore.setState((s) => ({
    board: { ...s.board, nodes: s.board.nodes.map((n) => ({ ...n, artifact: { ...n.artifact, version: 0 } })) },
    artifactNodeMeta: { n1: { latest: 1 } },
    snapshots: { 'art_x|artifacts/page/index.html|390x844|light': { dataUrl: 'data:old', width: 390, height: 844, documentHeight: 844, dpr: 1, at: 1 } },
  }))
  await enterDesign()
  const r = await useAppStore.getState().applyArtifactDesignOps(SRC, [{ op: 'setStyle', selector: 'h1', prop: 'color', value: 'blue' }])
  eq(r.ok, true, 'follow 节点也能改稿')
  eq(useBoardStore.getState().board.nodes[0].artifact.version, 0, '不把 follow latest 偷偷写成 pin（G4）')
  eq(useBoardStore.getState().artifactNodeMeta.n1.latest, 2, 'latest 记忆前移到 v2')
  eq(useBoardStore.getState().canvasLiveVersionOf('n1'), 2, '画布解析到 v2（快照/视图都会换）')
  eq(Object.keys(useBoardStore.getState().snapshots), [], '旧快照失效')
}

console.log(`\n全部通过（${pass} 项）`)
