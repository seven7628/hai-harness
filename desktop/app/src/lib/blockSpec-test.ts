// blockSpec-test.ts —— 块树规范的单测（fixture 覆盖不到的边界）。
//
// 跑法：`npm run test:block-spec`（esbuild 打成 cjs + node --test）。
// fixture（`testdata/blocks/*.json`，Go 与 TS 共读）管「两端对同一份输入报同一个码」；
// 本文件管 fixture 写不出来的东西：实例 id 的稳定性、规范化糖、宽容模式的取舍。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  BLOCK_MAX_BYTES,
  BLOCK_PRESET_NAMES,
  BLOCK_TYPE_NAMES,
  blockSignature,
  expandPresets,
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
  const strict = validateRenderUiArgs({ version: 1, blocks: [['Chart', { type: 'bar' }]] })
  assert.equal(strict.ok, false)
  if (!strict.ok) assert.equal(strict.code, 'unknown_type')

  const lenient = normalizeBlockTree([['Chart', { type: 'bar' }]], { strict: false })
  assert.ok(lenient.ok)
  assert.equal(lenient.nodes[0].type, 'Chart')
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

test('词表是闭集：16 个原语 + 4 个预设，签名可读（错误回教只返那一个类型）', () => {
  assert.deepEqual(BLOCK_TYPE_NAMES, [
    'Card', 'Row', 'Column', 'Text', 'Heading', 'Badge', 'Divider', 'KeyValue', 'Alert',
    'Table', 'List', 'Code', 'Image', 'Tabs', 'Tab', 'Progress',
  ])
  assert.deepEqual(BLOCK_PRESET_NAMES, ['KpiCard', 'LogTable', 'Compare', 'Steps'])
  assert.equal(blockSignature('Alert'), 'Alert { level?: info|warn|error, title?: string }')
  assert.equal(blockSignature('KeyValue'), 'KeyValue { items: [[label,value]] 1-12, layout?: rows|grid }')
  assert.match(blockSignature('Chart'), /S2 没有这个类型/)
})

test('S2 原语的硬规则：Image.alt 必填、Table 行宽 = 列数、Progress 0-100、List 不能空、Tabs 只吃 Tab', () => {
  const rejects: [string, unknown, unknown][] = [
    ['Table', { rows: [['a']] }, 'props_invalid'], // 缺 cols
    ['Table', { cols: [['a', 'A'], ['b', 'B']], rows: [['1']] }, 'props_invalid'], // 行宽 ≠ 列数
    ['Image', { src: 'x.png' }, 'props_invalid'], // 缺 alt
    ['Progress', { value: 101 }, 'props_invalid'],
    ['Progress', { value: -1 }, 'props_invalid'],
    ['List', { ordered: true, items: [] }, 'props_invalid'],
    ['Tabs', {}, ['Text', {}, '不是页签']], // 只吃 Tab
  ]
  for (const [type, props, extra] of rejects) {
    const kid = Array.isArray(extra) ? [extra] : []
    const code = Array.isArray(extra) ? 'children_invalid' : String(extra)
    const r = validateRenderUiArgs({ version: 1, blocks: [[type, props, ...kid]] })
    assert.equal(r.ok, false, `${type} 必须拒绝`)
    if (!r.ok) assert.equal(r.code, code, `${type} 错误码：${r.code} / ${r.message}`)
  }
  // 正例（防止「一律拒绝」写死成坏规则）：Tabs 里放 Tab 合法。
  const okTabs = validateRenderUiArgs({ version: 1, blocks: [['Tabs', {}, ['Tab', { label: 'A' }, '正文']]] })
  assert.ok(okTabs.ok, JSON.stringify(okTabs))
})

test('预设只是糖：展开结果与手写原语逐字节相同（canonicalJson 相等）', () => {
  const preset = ['KpiCard', { title: '今日', stats: [['QPS', '6.2k']], alert: ['warn', '慢'] }]
  const handwritten = [
    'Card', { title: '今日' },
    ['KeyValue', { items: [['QPS', '6.2k']], layout: 'grid' }],
    ['Alert', { level: 'warn' }, '慢'],
  ]
  assert.equal(canonicalJson(expandPresets([preset])), canonicalJson([handwritten]))

  // KpiCard 展开成**横向指标组**（KeyValue layout=grid）：KPI 的正确密度是 2-4 列大字，
  // 不是 4 行竖排的设置页形态（2026-12 设计输入）。layout 是呈现变体，不新增类型。
  assert.ok(JSON.stringify(expandPresets([preset])).includes('"layout":"grid"'), 'KpiCard 必须展开成 layout=grid')
  const badLayout = validateRenderUiArgs({ version: 1, blocks: [['KeyValue', { items: [['a', 'b']], layout: 'wide' }]] })
  assert.equal(badLayout.ok, false)
  if (!badLayout.ok) assert.equal(badLayout.code, 'props_invalid')

  // 带预设的树通过校验后，节点数与类型读数按**展开后**的原语算（糖不是节点）。
  const r = validateRenderUiArgs({ version: 1, blocks: [preset] })
  assert.ok(r.ok, JSON.stringify(r))
  if (r.ok) {
    assert.deepEqual(r.stats.types, ['Card', 'KeyValue', 'Alert'])
    assert.equal(r.stats.nodes, 3)
  }

  // 预设的 props 错误必须指着预设自己的字段（不是展开后的 KeyValue.items）。
  const bad = validateRenderUiArgs({ version: 1, blocks: [['KpiCard', { stats: 'x' }]] })
  assert.equal(bad.ok, false)
  if (!bad.ok) assert.match(bad.message, /KpiCard\.stats/)
})
