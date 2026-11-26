#!/usr/bin/env node
// Board Ask 的纯函数 + 接线验收（Design Workbench Phase 3 §5.5–§5.7 / Phase 4 §6.2–§6.4）。
//
// 三段：
//   ① `lib/boardAsk.ts` 的 prompt：坐标 / refs / 工具名 / 空选区仍有 Board 摘要 / 不含旧指令；
//   ② `lib/boardSelection.ts`：selectionRefsForBoard 的四变体与去重、chip → html ref 的收敛；
//   ③ 真 store 的接线：applyArtifactSelection 命中/未命中 boardFocus 映射（旧 chip 语义不变）、
//      published handler 清 busy。
//
// 为什么 store 段必须打真源码：映射命中、refs 清空、busy 解除都是**状态机行为**，纯函数
// 再对也可能被接线接错（例如未命中时忘了清 refs，旧选区会漂到下一块板）。
//
// 用法：cd desktop/app && node scripts/test-board-ask.mjs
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

// 只替换 Board store 的 `../transport`（与 test-board-ops.mjs 同一套做法）。
// 回包一律 ok:false：这些用例关心的是"清 busy / 不动文档"，不是重载成功后的形状。
const stubPlugin = {
  name: 'board-transport-stub',
  setup(b) {
    b.onResolve({ filter: /^\.\.\/transport$/ }, (args) => {
      if (!args.importer.endsWith('/src/store/useBoardStore.ts')) return null
      return { path: 'board-transport', namespace: 'board-stub' }
    })
    b.onLoad({ filter: /.*/, namespace: 'board-stub' }, () => ({
      contents: [
        'const reply = async () => ({ ok: false, error: "stub" })',
        'exports.getTransport = () => ({',
        '  artifactBoardGet: reply, artifactBoardSave: reply, artifactCover: reply,',
        '  artifactBoardApply: reply, artifactDesignApply: reply,',
        '})',
      ].join('\n'),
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

const dir = mkdtempSync(join(tmpdir(), 'board-ask-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export * as ask from ${JSON.stringify(join(src, 'lib/boardAsk.ts'))}`,
  `export * as sel from ${JSON.stringify(join(src, 'lib/boardSelection.ts'))}`,
  `export * as boardLib from ${JSON.stringify(join(src, 'lib/board.ts'))}`,
  `export * as bridge from ${JSON.stringify(join(src, 'lib/boardBridge.ts'))}`,
  `export { useBoardStore } from ${JSON.stringify(join(src, 'store/useBoardStore.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
].join('\n'))
const outfile = join(dir, 'board-ask.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [stubPlugin, assetPlugin],
})
const { ask, sel, boardLib, bridge, useBoardStore, useAppStore } = require(outfile)

// —— 固定夹具：一块板 = 1 个 ArtifactNode + 1 个便签 + 1 条边 ——
const board = {
  schema: 1,
  title: '设计评审板',
  nodes: [
    {
      id: 'n_home',
      kind: 'artifact',
      frame: { x: 120, y: 80, w: 480, h: 320 },
      artifact: { artifactId: 'art_home', version: 3, entry: 'home/index.html' },
    },
    {
      id: 'el_note',
      kind: 'note',
      type: 'note',
      x: 640, y: 96, w: 200, h: 120,
      text: '这里要改标题',
    },
  ],
  edges: [{ id: 'e1', from: 'n_home', to: 'el_note', label: '待改' }],
}

const artifactRef = { kind: 'artifact', boardId: 'art_board', nodeId: 'n_home', artifactId: 'art_home', version: 3, entry: 'home/index.html' }
const htmlRef = { kind: 'html_element', boardId: 'art_board', nodeId: 'n_home', artifactId: 'art_home', version: 3, selector: '#hero > h1', nid: 'nid_7' }

const cases = []
const test = (name, fn) => cases.push({ name, fn })

// ————————————————————————— ① prompt —————————————————————————

test('buildBoardAskPrompt：含坐标 / nodeId / 工具名', () => {
  const p = ask.buildBoardAskPrompt({
    board, boardId: 'art_board', selection: [artifactRef, htmlRef], instruction: '把标题改短',
  })
  assert(p.includes('x=120 y=80 w=480 h=320'), '节点坐标进 prompt（不靠猜位置）')
  assert(p.includes('x=640 y=96 w=200 h=120'), '元素坐标同样进 prompt')
  assert(p.includes('n_home'), 'ArtifactNode id 进 prompt')
  assert(p.includes('el_note'), 'BoardElement id 进 prompt')
  assert(p.includes('art_home'), 'artifactId 进 prompt')
  assert(p.includes('v3'), '引用版本进 prompt')
  assert(p.includes('home/index.html'), 'entry 进 prompt')
  assert(p.includes('board_apply'), 'Board 层写入口写成 board_apply')
  assert(p.includes('artifact_edit'), '产物内部写入口写成 artifact_edit（真实存在的 Agent 工具）')
  assert(!p.includes('artifact_design_apply'), '不再指向不存在的 artifact_design_apply（悬空工具 = 画布不动）')
  assert(p.includes('`board_apply`'), '工具名带反引号（模型更容易照抄）')
  assert(p.includes('#hero > h1'), 'html_element 的 selector 进 prompt')
  assert(p.includes('nid_7'), 'html_element 的 nid 进 prompt')
  assert(p.includes('把标题改短'), '用户要求原样带上')
  assert(p.includes('art_board'), 'boardId 进 prompt')
})

test('buildBoardAskPrompt：不含旧的「只输出 JSON 代码块」指令', () => {
  const p = ask.buildBoardAskPrompt({ board, boardId: 'art_board', selection: [], instruction: 'x' })
  assert(!p.includes('只输出一个'), '没有旧的「只输出一个 …」指令')
  assert(!p.includes('```json'), '没有 json 代码块模板')
  assert(!p.includes('"ops"'), '没有本地 ops DSL 的示例')
  assert(p.includes('JSON 代码块'), '明确禁止回 JSON 代码块')
  assert(p.includes('不要整份重写 board.json'), '明确禁止整份重写')
})

test('buildBoardAskPrompt：常量只写一次 / 选区行不重复 boardId', () => {
  const p = ask.buildBoardAskPrompt({
    board, boardId: 'art_board', selection: [artifactRef, htmlRef], instruction: 'x',
  })
  const boardMentions = p.split('board=art_board').length - 1
  assert(boardMentions === 1, `boardId 只应出现一次（实际 ${boardMentions} 次）—— 每行重复既费 token 又会误导模型`)
  assert(!p.includes('board=art_board | node='), '选区行里不再抄 boardId')
  // 同一份产物能力只写一遍：Type/editable 只在能力段出现
  const editableMentions = p.split('editable=').length - 1
  assert(editableMentions === 1, `editable 只出现在能力清单一次（实际 ${editableMentions} 次）`)
})

test('buildBoardAskPrompt：体积预算（信息多 = 模型漏要点）', () => {
  const p = ask.buildBoardAskPrompt({
    board, boardId: 'art_board', selection: [artifactRef, htmlRef], instruction: '把标题改短',
  })
  assert(p.length < 1400, `prompt 过长（${p.length} 字符）：精简前同夹具约 1600+`)
})

test('buildBoardAskPrompt：空选区仍含 Board 摘要', () => {
  const p = ask.buildBoardAskPrompt({ board, boardId: 'art_board', selection: [], instruction: '排成一行' })
  assert(p.includes('设计评审板'), '标题仍在')
  assert(p.includes('n_home') && p.includes('el_note'), '节点清单仍在（Agent 得先知道板上有什么）')
  assert(p.includes('整块 Board'), '空选区写明「整块 Board」')
  assert(!p.includes('html_element |'), '空选区不产生假 ref 行')
})

test('buildBoardAskPrompt：空板 / 无产物也给出可读摘要', () => {
  const empty = boardLib.emptyBoard()
  const p = ask.buildBoardAskPrompt({ board: empty, boardId: 'art_empty', selection: [], instruction: '加一张卡片' })
  assert(p.includes('空板'), '空板有一句说明而不是空段落')
  assert(p.includes('没有引用任何产物'), '无产物也有说明')
  assert(p.includes('(未命名)'), '空标题有占位')
})

test('buildBoardAskPrompt：产物元数据（type/editable）进 prompt', () => {
  const p = ask.buildBoardAskPrompt({
    board, boardId: 'art_board', selection: [],
    artifacts: [{ artifactId: 'art_home', version: 5, type: 'html', editable: true, entry: 'index.html', title: '首页' }],
    instruction: 'x',
  })
  assert(p.includes('type=html'), 'type 进 prompt')
  assert(p.includes('editable=true'), 'editable 进 prompt')
  assert(p.includes('latest=v5'), 'latest 与引用版本分开写')
  assert(p.includes('"首页"'), '产物标题进 prompt')
})

// ————————————————————————— ② SelectionRef —————————————————————————

test('selectionRefsForBoard：artifact / element 两种变体', () => {
  const refs = sel.selectionRefsForBoard(board, ['n_home', 'el_note'], 'art_board')
  eq(refs.length, 2, '两个节点 → 两条 ref')
  eq(refs[0], artifactRef, 'ArtifactNode → kind=artifact（带 version/entry）')
  eq(refs[1], { kind: 'board_element', boardId: 'art_board', elementId: 'el_note' }, '普通元素 → kind=board_element')
})

test('selectionRefsForBoard：未知 id / 无 boardId / 重复 / 顺序', () => {
  eq(sel.selectionRefsForBoard(board, ['ghost', 'n_home'], 'art_board').length, 1, '未知 id 静默丢弃')
  eq(sel.selectionRefsForBoard(board, ['n_home'], ''), [], '没有 boardId → 空（fail closed）')
  eq(sel.selectionRefsForBoard(board, ['n_home', 'n_home'], 'art_board').length, 1, '重复选中合并')
  const order = sel.selectionRefsForBoard(board, ['el_note', 'n_home'], 'art_board')
  eq(order.map((r) => r.kind), ['board_element', 'artifact'], '顺序 = 用户选中顺序')
  // 没有版本的 ArtifactNode 是无效选区（规格 §5 规则 2）
  const bad = { ...board, nodes: [{ ...board.nodes[0], artifact: { artifactId: 'art_home', version: 0, entry: 'x' } }] }
  eq(sel.selectionRefsForBoard(bad, ['n_home'], 'art_board'), [], 'version=0 的 ArtifactNode 不进选区')
})

test('htmlSelectionRefsFromChips：元素 chip → html_element，其余丢弃', () => {
  const chips = [
    { key: 'k1', refId: 'r1', artifactId: 'art_home', version: 3, kind: 'element', selector: '#hero', dataNid: 'nid_1', label: 'h1' },
    { key: 'k2', refId: 'r2', artifactId: 'art_home', version: 3, kind: 'text', text: '一段文字', label: '文本' },
    { key: 'k3', refId: 'r3', artifactId: 'art_home', version: 0, kind: 'element', selector: '#x', label: 'h2' },
    { key: 'k4', refId: 'r4', artifactId: 'art_home', version: 3, kind: 'element', selector: '#hero', dataNid: 'nid_1', label: 'dup' },
  ]
  const refs = sel.htmlSelectionRefsFromChips(chips, { boardId: 'art_board', nodeId: 'n_home' })
  eq(refs.length, 1, '只有元素级 + 有版本 + 有 selector 的 chip 能转')
  eq(refs[0], { ...htmlRef, selector: '#hero', nid: 'nid_1' }, 'nid 优先保留，重复项合并')
  eq(sel.htmlSelectionRefsFromChips(chips, { boardId: '', nodeId: 'n_home' }), [], '没有 boardId → 空（fail closed）')
})

// ————————————————————————— ③ store 接线 —————————————————————————

test('applyArtifactSelection：命中 boardFocus → 产出 boardSelectionRefs（旧 chip 不变）', () => {
  const app = useAppStore.getState()
  useAppStore.setState({ workspace: '/w', activeSessionId: 's1' })
  app.setBoardFocus({
    srcPaths: ['artifact:art_home@v3', 'artifact:art_home'],
    boardId: 'art_board',
    nodeId: 'n_home',
  })
  eq(useAppStore.getState().boardFocusBoardId, 'art_board', '映射写入 boardFocusBoardId')
  const msg = {
    type: 'artifact_selection',
    payload: {
      artifactId: 'art_home', version: 3, kind: 'element',
      refs: [{ selector: '#hero > h1', dataNid: 'nid_7' }],
    },
  }
  useAppStore.getState().applyArtifactSelection('/w', msg, 's1', 'artifact:art_home@v3')
  const st = useAppStore.getState()
  eq(st.artifactChips.length, 1, '旧 chip 仍然生成（预览标签行为不变）')
  eq(st.boardSelectionRefs, [htmlRef], '映射命中 → html_element ref 落到 boardSelectionRefs')
})

test('applyArtifactSelection：未命中 boardFocus → refs 清空（旧语义）', () => {
  useAppStore.getState().setBoardFocus({ srcPaths: ['artifact:art_home@v3'], boardId: 'art_board', nodeId: 'n_home' })
  useAppStore.setState({ boardSelectionRefs: [htmlRef] })
  const msg = { payload: { artifactId: 'art_other', version: 2, kind: 'element', refs: [{ selector: '#x' }] } }
  useAppStore.getState().applyArtifactSelection('/w', msg, 's1', 'artifact:art_other@v2')
  const st = useAppStore.getState()
  eq(st.artifactChips.length, 1, '普通预览标签照样出 chip')
  eq(st.boardSelectionRefs, [], '未命中 → refs 清空（不许把旧选区漂过来）')
})

test('applyArtifactSelection：老桥不带 srcPath 时按 chip 的 artifact/version 命中映射', () => {
  useAppStore.getState().setBoardFocus({ srcPaths: ['artifact:art_home'], boardId: 'art_board', nodeId: 'n_home' })
  useAppStore.getState().applyArtifactSelection('/w', {
    payload: { artifactId: 'art_home', version: 0, kind: 'element', refs: [{ selector: '#hero > h1', dataNid: 'nid_7' }] },
  }, 's1')
  eq(useAppStore.getState().boardSelectionRefs, [], 'version=0 的 chip 仍然转不出 ref（fail closed）')
})

test('clearBoardFocus：换板/返回时清映射与 refs', () => {
  useAppStore.getState().setBoardFocus({ srcPaths: ['artifact:art_home'], boardId: 'art_board', nodeId: 'n_home' })
  useAppStore.setState({ boardSelectionRefs: [htmlRef] })
  useAppStore.getState().clearBoardFocus()
  const st = useAppStore.getState()
  eq(st.boardFocusBySrcPath, {}, '映射清空')
  eq(st.boardFocusBoardId, undefined, 'boardFocusBoardId 清空')
  eq(st.boardSelectionRefs, [], 'refs 清空')
})

test('useBoardStore：ask 字段默认关闭；setAgentBusy(true) 后 published 清 busy', async () => {
  const b = useBoardStore.getState()
  eq(b.askOpen, false, 'askOpen 默认关')
  eq(b.agentBusy, false, 'agentBusy 默认关')
  eq(b.agentNote, '', 'agentNote 默认空')
  useBoardStore.setState({
    source: { workspace: '/w', artifactId: 'art_board', version: 1, entry: 'board.json', srcPath: 'artifact:art_board' },
    ready: true, open: true, dirty: false, version: 1,
    board: { ...board, title: 'B' },
  })
  b.setAskOpen(true)
  eq(useBoardStore.getState().askOpen, true, 'setAskOpen 生效')
  b.setAgentBusy(true)
  eq(useBoardStore.getState().agentBusy, true, 'busy 置位')
  // 板上引用的产物发布 → 清 busy（不重载整块板，但 Ask 的闭环确实结束了）
  bridge.notifyBoardPublished('art_home', 4)
  eq(useBoardStore.getState().agentBusy, false, '引用产物发布 → busy 清除')
  eq(useBoardStore.getState().agentNote, '', 'note 清空')
  // 与这块板无关的产物发布：不许清（否则别人的发布会把本地 Ask 显示成已完成）
  b.setAgentBusy(true)
  bridge.notifyBoardPublished('art_unrelated', 9)
  eq(useBoardStore.getState().agentBusy, true, '无关产物发布不清 busy')
  b.setAgentBusy(false)
  b.setAskOpen(false)
})

test('published 在 Ask 期间推进 pinned 节点（谁发起谁 rebase）', () => {
  const b = useBoardStore.getState()
  const fixture = () => ({
    source: { workspace: '/w', artifactId: 'art_board', version: 1, entry: 'board.json', srcPath: 'artifact:art_board' },
    ready: true, open: true, dirty: false, version: 1,
    board: { ...board, title: 'B' },
    saving: false,
  })
  const versionOf = () => {
    const n = useBoardStore.getState().board.nodes.find((x) => x.id === 'n_home')
    return n?.artifact?.version
  }
  useBoardStore.setState({ ...fixture(), note: '', agentBusy: false })
  useBoardStore.getState().setAgentBusy(false)

  // ① 不在 Ask 期间（别处/别的会话发布）：G4 必须守住 —— 用户钉住 v3 做对照，
  //    别人发一版不该把它偷偷推到 v5。
  bridge.notifyBoardPublished('art_home', 5)
  eq(versionOf(), 3, '别处发布：pinned 节点保持原版本（G4 回归）')

  // ② Ask 期间（用户当轮明确要求）：新版本必须落到画布上，否则就是
  //    「Agent 说改好了、画布一个像素没动」——用户报障的那条。
  useBoardStore.setState(fixture())
  useBoardStore.getState().setAgentBusy(true)
  bridge.notifyBoardPublished('art_home', 6)
  eq(versionOf(), 6, 'Ask 期间的发布 → 节点 rebase 到新版本')
  assert(useBoardStore.getState().note.includes('v6'), 'note 说明改动已落到画布')
  useBoardStore.getState().setAgentBusy(false)
  useBoardStore.setState(fixture())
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
