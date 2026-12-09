// blockSpec-test.ts —— 块树规范的单测（fixture 覆盖不到的边界）。
//
// 跑法：`npm run test:block-spec`（esbuild 打成 cjs + node --test）。
// fixture（`testdata/blocks/*.json`，Go 与 TS 共读）管「两端对同一份输入报同一个码」；
// 本文件管 fixture 写不出来的东西：实例 id 的稳定性、规范化糖、宽容模式的取舍。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  BLOCK_MAX_BYTES,
  BLOCK_TYPE_NAMES,
  blockSignature,
  canonicalJson,
  deriveBlockTreeId,
  normalizeBlockTree,
  validateRenderUiArgs,
} from './blockSpec'

test('deriveBlockTreeId：纯函数、内容寻址、形状稳定', () => {
  const a = deriveBlockTreeId('block-7', '["Card",{}]')
  assert.match(a, /^bt-[0-9a-f]{8}$/)
  assert.equal(a, deriveBlockTreeId('block-7', '["Card",{}]'), '同输入必须同输出（重放/刷新/两进程一致）')
  assert.notEqual(a, deriveBlockTreeId('block-8', '["Card",{}]'), '换消息块 = 换实例')
  assert.notEqual(a, deriveBlockTreeId('block-7', '["Card",{"title":"x"}]'), '内容变了就是新内容（不是新序号）')
})

test('canonicalJson：键排序 + 无空白 + 环返回 null', () => {
  assert.equal(canonicalJson({ b: 1, a: '<x>', c: ['s', true, null] }), '{"a":"<x>","b":1,"c":["s",true,null]}')
  assert.equal(canonicalJson(['Card', { title: '今日' }]), '["Card",{"title":"今日"}]')
  const cyc: unknown[] = ['Card', {}]
  cyc.push(cyc)
  assert.equal(canonicalJson(cyc), null, '环必须返回 null（交给逐节点校验报 cycle），不能爆栈')
})

test('规范化糖：省掉 props 槽 / null 槽都当缺省', () => {
  const bare = validateRenderUiArgs({ version: 1, blocks: [['Divider']] })
  assert.ok(bare.ok)
  assert.deepEqual(bare.blocks[0], { type: 'Divider', props: {}, children: [] })

  const nul = validateRenderUiArgs({ version: 1, blocks: [['Card', null, '正文']] })
  assert.ok(nul.ok)
  assert.deepEqual(nul.blocks[0].children, ['正文'])

  // props 槽口直接写了子节点（模型最常犯的一种）→ 当子节点用，不是 bad_shape。
  const skipped = validateRenderUiArgs({ version: 1, blocks: [['Card', ['Text', {}, 'x']]] })
  assert.ok(skipped.ok)
  assert.equal((skipped.blocks[0].children[0] as { type: string }).type, 'Text')
})

test('对象形态：旧消息回放可读，新输出不必写', () => {
  const r = validateRenderUiArgs({
    version: 1,
    blocks: [{ $: 'Card', title: '旧', children: ['正文', { $: 'KeyValue', items: [['a', 'b']] }] }],
  })
  assert.ok(r.ok)
  assert.equal(r.blocks[0].type, 'Card')
  assert.equal((r.blocks[0].children[1] as { type: string }).type, 'KeyValue')
})

test('宽容模式：未知类型保留成节点（渲染层要画 details + chip，不能整块丢掉）', () => {
  const strict = validateRenderUiArgs({ version: 1, blocks: [['Table', { cols: [] }]] })
  assert.equal(strict.ok, false)
  if (!strict.ok) assert.equal(strict.code, 'unknown_type')

  const lenient = normalizeBlockTree([['Table', { cols: [] }]], { strict: false })
  assert.ok(lenient.ok)
  assert.equal(lenient.nodes[0].type, 'Table')
})

test('规范化成功后的类型顺序用于面板读数（首次出现顺序，去重）', () => {
  const r = validateRenderUiArgs({
    version: 1,
    blocks: [['Card', {}, ['Alert', {}, 'x'], ['Alert', {}, 'y'], ['KeyValue', { items: [['a', 'b']] }]]],
  })
  assert.ok(r.ok)
  assert.deepEqual(r.stats.types, ['Card', 'Alert', 'KeyValue'])
  assert.equal(r.stats.nodes, 4)
})

test('8 KB 边界：拒绝而不是截断', () => {
  const okArgs = { version: 1, blocks: [['Card', { title: 'a'.repeat(BLOCK_MAX_BYTES - 200) }]] }
  assert.ok(validateRenderUiArgs(okArgs).ok, '边界内必须通过')
  const over = validateRenderUiArgs({ version: 1, blocks: [['Card', { title: 'a'.repeat(BLOCK_MAX_BYTES + 100) }]] })
  assert.equal(over.ok, false)
  if (!over.ok) assert.equal(over.code, 'too_large')
})

test('version 不是 1 → bad_shape；blocks 不是数组 → bad_shape', () => {
  const v2 = validateRenderUiArgs({ version: 2, blocks: [] })
  assert.equal(v2.ok, false)
  if (!v2.ok) assert.equal(v2.code, 'bad_shape')
  const notArr = validateRenderUiArgs({ version: 1, blocks: {} })
  assert.equal(notArr.ok, false)
  if (!notArr.ok) assert.equal(notArr.code, 'bad_shape')
})

test('词表是闭集：9 个原语，签名可读（错误回教只返那一个类型）', () => {
  assert.deepEqual(BLOCK_TYPE_NAMES, ['Card', 'Row', 'Column', 'Text', 'Heading', 'Badge', 'Divider', 'KeyValue', 'Alert'])
  assert.equal(blockSignature('Alert'), 'Alert { level?: info|warn|error, title?: string }')
  assert.equal(blockSignature('KeyValue'), 'KeyValue { items: [[label,value]] }')
  assert.match(blockSignature('Tabs'), /S1 没有这个类型/)
})
