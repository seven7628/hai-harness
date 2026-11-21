#!/usr/bin/env node
// S1 验收（store 侧，Node 直接跑）：预览选区 → Composer chip → 引用表。
//
// 这条链最容易出的三个错，都是"界面上看起来没问题"：
//   ① 解析把 kind='none'（用户清空选区）当成一条空 chip 留着 → 发送时带着空选区；
//   ② 删 chip 只删本地、不重报 → bridge 里还留着已删的 ref，下一条消息照样注入；
//   ③ 上报不带 replace → 旧 ref 永远删不掉（引用表是增量合并的）。
//
// 用法：cd desktop/app && npm run test:artifact-selection
import { build } from 'esbuild'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const selections = []
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactGet: async (req) => {
      // 版本清单：art_1 只有 v2/v3（v1 已被回收），供"chip 失效"用例判断。
      if (req.id === 'art_1') return { ok: true, versions: [{ version: 2, versionId: 'a' }, { version: 3, versionId: 'b' }], files: [], artifact: { id: 'art_1', latest: 3 } }
      return { ok: false, error: 'not found', code: 'NOT_FOUND' }
    },
    artifactSelectionSet: async (req) => {
      selections.push(req)
      return { ok: true }
    },
    embedStatus: async () => ({ ready: true, visible: true, attached: true, targets: [], activeId: null }),
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

const dir = mkdtempSync(join(tmpdir(), 'artifact-selection-'))
const outfile = join(dir, 'store-bundle.cjs')
await build({
  entryPoints: [join(__dirname, '../src/store/useAppStore.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  loader: { '.md': 'text', '.svg': 'text', '.png': 'dataurl' },
})
const { useAppStore } = require(outfile)

// 纯函数直接从打包产物里取不到（未导出），所以用它驱动 store 的那条真实路径：
// 把一条 inspector 消息塞进事件分支不可行（handler 在闭包里），改为直接构造 chips
// 的**产物**形状并用公开动作验证同步语义；解析本身的用例见下面 chipsFromSelectionMessage
// 的等价断言（通过 require 源文件编译的单文件产物）。
const parseFile = join(dir, 'artifactSelection.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/artifactSelection.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: parseFile,
  logLevel: 'silent',
})
const { chipsFromSelectionMessage, selectionRefPayloadOf } = require(parseFile)

const msg = (payload) => ({ v: 1, type: 'selection_changed', seq: 1, payload })

async function main() {
  // ===== 解析：元素 / 文本 / 框选 / 清空 =====
  const element = chipsFromSelectionMessage(msg({
    artifactId: 'art_1', version: 3, kind: 'element',
    refs: [{ kind: 'element', selector: '#hero > h1', tag: 'h1', text: '标题' }],
  }))
  assert(element.length === 1, `元素选区应产出 1 条 chip（实际 ${element.length}）`)
  assert(element[0].key === 'art_1:element:#hero > h1', `去重键不含 version（同元素跨版本要替换）：实际 ${element[0].key}`)
  assert(element[0].label.includes('h1'), `chip 文案要能认出是哪个元素：实际 ${element[0].label}`)
  assert(element[0].version === 3, 'chip 必须带版本（上报时钉住用户看到的那一版）')

  const none = chipsFromSelectionMessage(msg({ artifactId: 'art_1', version: 3, kind: 'none', refs: [] }))
  assert(none.length === 0, 'kind=none（用户清空选区）必须产出空 chips，不能留一个空壳')

  const textSel = chipsFromSelectionMessage(msg({
    artifactId: 'art_1', version: 1, kind: 'text',
    refs: [{ kind: 'text', text: '一段被引用的正文' }],
  }))
  assert(textSel.length === 1 && textSel[0].label.includes('一段'), `文本选区 chip 文案应是引文：实际 ${textSel[0]?.label}`)

  const region = chipsFromSelectionMessage(msg({
    artifactId: 'art_1', version: 1, kind: 'region',
    refs: [{ kind: 'region', rect: { left: 1, top: 2, width: 300, height: 120 } }],
  }))
  assert(region[0]?.label === '300×120', `框选 chip 应显示尺寸：实际 ${region[0]?.label}`)

  // 无定位字段 → 丢（模型拿到也无法定位）
  const blind = chipsFromSelectionMessage(msg({ artifactId: 'art_1', version: 1, kind: 'element', refs: [{ kind: 'element' }] }))
  assert(blind.length === 0, '没有 selector/rect/text 的 ref 必须丢弃（否则模型照着瞎改）')

  // 重复 ref 去重
  const dup = chipsFromSelectionMessage(msg({
    artifactId: 'art_1', version: 1, kind: 'element',
    refs: [{ kind: 'element', selector: '#a' }, { kind: 'element', selector: '#a' }],
  }))
  assert(dup.length === 1, `同一元素重复上报应去重（实际 ${dup.length}）`)

  // 无 artifactId → 空（不能上报一个没有身份的选区）
  assert(chipsFromSelectionMessage(msg({ kind: 'element', refs: [{ selector: '#a' }] })).length === 0,
    '缺 artifactId 必须产出空 chips')

  // 上报载荷只带定位/内容，不带 chip 文案以外的东西
  const payload = selectionRefPayloadOf(element)
  assert(payload.length === 1 && payload[0].artifactId === 'art_1' && payload[0].selector === '#hero > h1' && payload[0].kind === 'element',
    `上报载荷只带定位/内容字段（实际 ${JSON.stringify(payload)}）`)

  // ===== store：删除 chip → 全量重报（replace）=====
  useAppStore.setState({
    workspace: '/mock/ws',
    activeSessionId: 's1',
    artifactChips: element,
    toast: null,
  })
  selections.length = 0
  useAppStore.getState().removeArtifactChip(element[0].key)
  await new Promise((r) => setTimeout(r, 50)) // syncArtifactChips 是即发即忘
  assert(useAppStore.getState().artifactChips.length === 0, '删 chip 后本地列表应清空')
  assert(selections.length === 1, `删 chip 必须重报一次（实际 ${selections.length} 次）`)
  assert(selections[0].replace === true, '上报必须带 replace=true（引用表以本次为全量真值，否则旧 ref 删不掉）')
  assert(selections[0].refs.length === 0 && selections[0].session_id === 's1',
    `重报的内容应是"剩下的一条都没了"：实际 ${JSON.stringify(selections[0])}`)

  // ===== store：两个 chip 删一个 → 剩下那条仍在 =====
  const two = chipsFromSelectionMessage(msg({
    artifactId: 'art_1', version: 2, kind: 'elements',
    refs: [{ kind: 'element', selector: '#a' }, { kind: 'element', selector: '#b' }],
  }))
  useAppStore.setState({ artifactChips: two })
  selections.length = 0
  useAppStore.getState().removeArtifactChip(two[0].key)
  await new Promise((r) => setTimeout(r, 50))
  assert(selections.length === 1 && selections[0].refs.length === 1 && selections[0].refs[0].selector === '#b',
    `应只重报剩下那条（#b）：实际 ${JSON.stringify(selections[0]?.refs)}`)

  // ===== 没有活跃会话 → 不发送（不制造孤儿上报）=====
  useAppStore.setState({ activeSessionId: undefined, artifactChips: element })
  selections.length = 0
  await useAppStore.getState().syncArtifactChips()
  assert(selections.length === 0, '没有会话时不该上报（引用表按会话隔离）')

  // ===== 事件路径（applyArtifactSelection）：跨工作区丢弃 / none 清空 / 正常设置 =====
  useAppStore.setState({ workspace: '/mock/ws', activeSessionId: 's1', artifactChips: [], toast: null })
  selections.length = 0
  useAppStore.getState().applyArtifactSelection('/other/ws', msg({
    artifactId: 'art_1', version: 1, kind: 'element', refs: [{ kind: 'element', selector: '#x' }],
  }))
  await new Promise((r) => setTimeout(r, 30))
  assert(useAppStore.getState().artifactChips.length === 0 && selections.length === 0,
    '别的会话/工作区的选区事件必须整条丢弃（不设 chip、不上报）')

  useAppStore.getState().applyArtifactSelection('/mock/ws', msg({
    artifactId: 'art_1', version: 2, kind: 'element', refs: [{ kind: 'element', selector: '#hero' }],
  }))
  await new Promise((r) => setTimeout(r, 30))
  assert(useAppStore.getState().artifactChips.length === 1, '本工作区的选区事件应设置 chip')
  assert(selections.length === 1 && selections[0].replace === true && selections[0].refs.length === 1,
    `事件到达后必须立刻全量同步给 bridge：${JSON.stringify(selections[0])}`)

  // 尾斜杠不算不同工作区（同一目录的两种写法）
  useAppStore.getState().applyArtifactSelection('/mock/ws/', msg({
    artifactId: 'art_1', version: 2, kind: 'element', refs: [{ kind: 'element', selector: '#hero' }],
  }))
  assert(useAppStore.getState().artifactChips.length === 1, '尾斜杠差异不该把事件丢掉')

  // kind='none'（用户清空选区）→ chips 清空 + 全量重报（清空也是一种状态）
  selections.length = 0
  useAppStore.getState().applyArtifactSelection('/mock/ws', msg({ artifactId: 'art_1', version: 2, kind: 'none', refs: [] }))
  await new Promise((r) => setTimeout(r, 30))
  assert(useAppStore.getState().artifactChips.length === 0, 'kind=none 必须清空 chips')
  assert(selections.length === 1 && selections[0].refs.length === 0 && selections[0].replace === true,
    '清空也必须上报（replace + 空 refs），否则桥里还留着旧选区')

  // ===== chip 失效标记（§5.6）：引用的版本已被回收 → 标红；仍在的版本不标 =====
  // 注意：选区消息是**全量**语义（每次替换），所以 v1 与 v3 必须分两次上报、各自校验。
  useAppStore.setState({
    workspace: '/mock/ws', activeSessionId: 's1', artifactChips: [], artifactChipGone: {}, toast: null,
  })
  useAppStore.getState().applyArtifactSelection('/mock/ws', msg({
    artifactId: 'art_1', version: 1, kind: 'element', refs: [{ kind: 'element', selector: '#old' }],
  }))
  await new Promise((r) => setTimeout(r, 80))
  let gone = useAppStore.getState().artifactChipGone
  assert(Object.keys(gone).some((k) => k.includes('#old')), `v1 已被回收 → chip 必须标失效：${JSON.stringify(gone)}`)

  useAppStore.getState().applyArtifactSelection('/mock/ws', msg({
    artifactId: 'art_1', version: 3, kind: 'element', refs: [{ kind: 'element', selector: '#new' }],
  }))
  await new Promise((r) => setTimeout(r, 80))
  gone = useAppStore.getState().artifactChipGone
  assert(!Object.keys(gone).some((k) => k.includes('#new')), `v3 仍在 → 不该标失效：${JSON.stringify(gone)}`)

  // 产物整个查不到（NOT_FOUND）→ 不标（交给发送时的错误码，避免列表未同步时误标）
  useAppStore.getState().applyArtifactSelection('/mock/ws', msg({
    artifactId: 'art_404', version: 1, kind: 'element', refs: [{ kind: 'element', selector: '#x' }],
  }))
  await new Promise((r) => setTimeout(r, 80))
  gone = useAppStore.getState().artifactChipGone
  assert(!Object.keys(gone).some((k) => k.includes('art_404')), '产物查不到时不要瞎标失效')

  console.log(`PASS ${pass} 项断言（S1 选区 chip）`)
}

main().catch((e) => {
  console.error('FAIL', e instanceof Error ? e.message : e)
  process.exit(1)
})
