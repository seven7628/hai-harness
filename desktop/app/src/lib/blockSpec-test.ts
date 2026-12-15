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
  BLOCK_INTERACTIVE_TYPES,
  BLOCK_NAMED_CONTROLS,
  BLOCK_TYPE_NAMES,
  blockSignature,
  blockTypeDef,
  canInteractPartial,
  expandPresets,
  canonicalJson,
  deriveBlockTreeId,
  normalizeBlockTree,
  parsePartialBlockTree,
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

test('词表是闭集：24 个原语 + 4 个预设，签名可读（错误回教只返那一个类型）', () => {
  assert.deepEqual(BLOCK_TYPE_NAMES, [
    'Card', 'Row', 'Column', 'Text', 'Heading', 'Badge', 'Divider', 'KeyValue', 'Alert',
    'Table', 'List', 'Code', 'Image', 'Tabs', 'Tab', 'Progress',
    'Button', 'Input', 'Textarea', 'Select', 'Checkbox', 'Radio', 'Slider', 'Switch',
  ])
  assert.deepEqual(BLOCK_PRESET_NAMES, ['KpiCard', 'LogTable', 'Compare', 'Steps'])
  // 交互原语名单必须与词表**同时**长大（渲染层的 disabled 传播与 e2e 都读它）。
  assert.deepEqual([...BLOCK_INTERACTIVE_TYPES].sort(), ['Button', 'Checkbox', 'Input', 'Radio', 'Select', 'Slider', 'Switch', 'Textarea'])
  assert.deepEqual([...BLOCK_NAMED_CONTROLS].sort(), ['Checkbox', 'Input', 'Radio', 'Select', 'Slider', 'Switch', 'Textarea'])
  assert.equal(blockSignature('Alert'), 'Alert { level?: info|warn|error, title?: string }')
  assert.equal(blockSignature('KeyValue'), 'KeyValue { items: [[label,value]] 1-12, layout?: rows|grid }')
  assert.equal(blockSignature('Button'), 'Button { label: string, action: 1-40 位 [a-z0-9-], submit?: own|collect, variant?: primary|secondary|danger, payload?: object（≤2 KB，submit=own 时发送） }')
  assert.match(blockSignature('Chart'), /没有这个类型/)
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

test('S3 交互原语：动作 id 形状、collect 的树级前提、Slider 区间、输入控件没有 action', () => {
  const run = (blocks: unknown) => validateRenderUiArgs({ version: 1, blocks })
  const rejects: [string, unknown, string][] = [
    ['Button 缺 action', [['Button', { label: '重试' }]], 'props_invalid'],
    ['action 含大写/空格', [['Button', { label: '重试', action: 'Retry Now' }]], 'props_invalid'],
    ['action 超 40 位', [['Button', { label: 'x', action: 'a'.repeat(41) }]], 'props_invalid'],
    ['collect + payload', [['Input', { label: 'a', name: 'a' }], ['Button', { label: 'x', action: 'go', submit: 'collect', payload: { a: 1 } }]], 'props_invalid'],
    ['payload 不是对象', [['Button', { label: 'x', action: 'go', payload: 'str' }]], 'props_invalid'],
    ['Input 缺 label（a11y 硬要求）', [['Input', { name: 'a' }]], 'props_invalid'],
    ['name 形状非法（大写）', [['Input', { label: 'a', name: 'Who' }]], 'props_invalid'],
    ['Select 空选项', [['Select', { label: 'a', options: [] }]], 'props_invalid'],
    ['Radio 缺 name', [['Radio', { label: 'a', options: [['x', 'X'], ['y', 'Y']] }]], 'props_invalid'],
    ['Radio 只有 1 项（不是选择）', [['Radio', { label: 'a', name: 'r', options: [['x', 'X']] }]], 'props_invalid'],
    ['Slider 反向区间', [['Slider', { label: 'a', min: 10, max: 5 }]], 'props_invalid'],
    ['Slider value 越界', [['Slider', { label: 'a', min: 0, max: 10, value: 11 }]], 'props_invalid'],
    ['collect 但树里没有 name', [['Button', { label: '提交', action: 'go', submit: 'collect' }]], 'props_invalid'],
  ]
  for (const [why, blocks, code] of rejects) {
    const r = run(blocks)
    assert.equal(r.ok, false, `${why} 必须拒绝`)
    if (!r.ok) assert.equal(r.code, code, `${why}：${r.code} / ${r.message}`)
  }

  // 正例：同一棵树里「带 name 的输入 + collect 按钮」必须通过（这是 S3 的主形态）。
  const okTree = run([
    ['Card', {}, ['Input', { label: '负责人', name: 'owner' }], ['Button', { label: '保存', action: 'save-settings', submit: 'collect' }]],
  ])
  assert.ok(okTree.ok, JSON.stringify(okTree))

  // 「只有 Button 会出站」的结构证据：输入控件的 props 词表里**没有 action**（多写一个
  // action 就是 props_invalid）—— 输入控件不可能被声明成能发消息的东西。
  for (const type of BLOCK_NAMED_CONTROLS) {
    const props: Record<string, unknown> = { label: 'x', action: 'go' }
    if (type === 'Radio') props.options = [['a', 'A'], ['b', 'B']]
    if (type === 'Select') props.options = [['a', 'A']]
    const r = run([type === 'Radio' ? ['Radio', { ...props, name: 'r' }] : [type, props]])
    assert.equal(r.ok, false, `${type} 不该有 action prop`)
    if (!r.ok) assert.equal(r.code, 'props_invalid', `${type}: ${r.code}`)
  }
  // Button 是唯一的动作出口：`action` 在 Button 的词表里且必填。
  assert.ok(blockTypeDef('Button')?.props.some((p) => p.name === 'action' && p.required))
  for (const type of BLOCK_NAMED_CONTROLS) {
    assert.equal(blockTypeDef(type)?.props.some((p) => p.name === 'action'), false, `${type} 的词表里出现了 action`)
  }
})

test('Button.payload 的 2 KB 是精确边界（2048 过 / 2049 拒，与 Go 同一口径）', () => {
  // {"blob":"…"} 的 canonicalJson 字节数 = 9 + n + 2：n=2037 → 2048，n=2038 → 2049。
  const mk = (n: number) =>
    validateRenderUiArgs({ version: 1, blocks: [['Button', { label: 'go', action: 'go', payload: { blob: 'x'.repeat(n) } }]] })
  assert.ok(mk(2037).ok, 'payload 恰好 2048 字节必须通过（协议 §2 的 value 上限）')
  const over = mk(2038)
  assert.equal(over.ok, false, 'payload 2049 字节必须拒绝')
  if (!over.ok) assert.equal(over.code, 'props_invalid')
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

// ─────────────────────────── S5：流式部分解析 ───────────────────────────

/** 40 节点的固定树（与 lab/perf-blocks-probe 同一个形状）：13 个顶层根 + 27 个后代。 */
const TREE40 = {
  version: 1,
  blocks: [
    ['Card', { title: '40 节点基线' },
      ['Row', {}, ['KeyValue', { items: [['QPS', '6120']] }], ['Alert', { level: 'info' }, '第 1 行']]],
    ...Array.from({ length: 12 }, (_, i) => [
      'Row', {},
      ['KeyValue', { items: [['QPS', String(6121 + i)]] }],
      ['Alert', { level: 'info' }, `第 ${i + 2} 行`],
    ]),
  ],
}

test('parsePartialBlockTree：闭合后与一次性解析**逐字节相同**（流式态 ≠ 终态就是闪烁）', () => {
  const text = JSON.stringify(TREE40)
  const one = normalizeBlockTree(TREE40.blocks, { strict: false })
  assert.ok(one.ok)
  const part = parsePartialBlockTree(text)
  assert.equal(part.closed, true, '整段文本已经是一个合法 JSON')
  assert.equal(part.tailIncomplete, false, '数组已闭合：尾部不该再留骨架')
  assert.equal(part.complete, 13)
  if (!one.ok) return
  // 逐字节：canonicalJson 与 JSON.stringify 都要相等（后者是 DOM props 的来源）。
  assert.equal(canonicalJson(part.nodes), canonicalJson(one.nodes))
  assert.equal(JSON.stringify(part.nodes), JSON.stringify(one.nodes))
  assert.equal(part.nodes.length, one.nodes.length)
})

test('parsePartialBlockTree：**任意字节边界**切出来的前缀都是终态的逐字节前缀', () => {
  const text = JSON.stringify(TREE40)
  const one = normalizeBlockTree(TREE40.blocks, { strict: false })
  assert.ok(one.ok)
  // 根对象是紧凑 JSON 且 blocks 是最后一个键：倒数第二个字符就是数组的收尾 `]`。
  assert.ok(text.endsWith(']}'))
  const arrClose = text.length - 2
  let sawPartial = 0
  for (let cut = 0; cut < text.length; cut++) {
    const p = parsePartialBlockTree(text.slice(0, cut))
    assert.equal(p.closed, false, `cut=${cut} 不该被当成闭合`)
    assert.ok(p.nodes.length <= 13)
    // 前缀性质：画出来的每一块都必须与终态同位置的那一块逐字节相同。
    assert.equal(JSON.stringify(p.nodes), JSON.stringify(one.nodes.slice(0, p.nodes.length)), `cut=${cut} 的前缀与终态不一致`)
    // 尾部骨架的判据只看**数组有没有闭合**（不是「13 个根齐了」：数组还开着就还能再来一个）。
    if (cut > arrClose) assert.equal(p.tailIncomplete, false, `cut=${cut}：数组已闭合，不该再有骨架`)
    else assert.equal(p.tailIncomplete, true, `cut=${cut}：数组还开着，必须有骨架`)
    if (p.nodes.length > 0 && p.nodes.length < 13) sawPartial += 1
  }
  assert.ok(sawPartial > 100, `大多数切点应该已经能画出「部分」块树（实得 ${sawPartial}）`)
})

test('parsePartialBlockTree：半截元素不画（末尾一个不完整的元组 = 骨架，不是猜出来的块）', () => {
  const text = '{"version":1,"blocks":[["Card",{"title":"A"}],["Row",{},["KeyValue",{"items":[["QP'
  const p = parsePartialBlockTree(text)
  assert.equal(p.closed, false)
  assert.equal(p.tailIncomplete, true)
  assert.equal(p.nodes.length, 1, '第一个元组已闭合 → 先画它；第二个只有半截') 
  assert.equal(p.nodes[0]?.type, 'Card')
})

test('parsePartialBlockTree：扫描器认得出 \\" 不是字符串结束', () => {
  // 正文里有一个转义的引号：整段仍然是一个完整元组（1 个节点，title 原样）。
  const text = '{"version":1,"blocks":[["Alert",{"title":"a\\"b"}, "正文"]]}'
  const p = parsePartialBlockTree(text)
  assert.equal(p.closed, true)
  assert.equal(p.nodes.length, 1, '把 \\" 当结束就会把这一块当成坏元组丢掉')
  assert.equal((p.nodes[0]?.props as { title?: string }).title, 'a"b')
  // 同一个字符串**没写完**（转义引号之后文本断了）：既不能认成闭合，也不能画出半截元素。
  const cut = text.slice(0, text.indexOf('b"') + 1)
  const q = parsePartialBlockTree(cut)
  assert.equal(q.closed, false)
  assert.equal(q.nodes.length, 0)
  assert.equal(q.tailIncomplete, true)
})

test('parsePartialBlockTree：没到 blocks 数组 / 空文本 / 裸数组 —— 三种宽容形态', () => {
  assert.deepEqual(parsePartialBlockTree(''), { nodes: [], tailIncomplete: true, complete: 0, closed: false })
  assert.deepEqual(parsePartialBlockTree('{"vers'), { nodes: [], tailIncomplete: true, complete: 0, closed: false })
  assert.equal(parsePartialBlockTree('{"version":1,"blocks":[]}').nodes.length, 0)
  const bare = parsePartialBlockTree('[["Divider"]]')
  assert.equal(bare.closed, true)
  assert.equal(bare.nodes[0]?.type, 'Divider')
})

test('parsePartialBlockTree：number 读到文本末尾算不完整（12 → 128 的经典坑）', () => {
  const p = parsePartialBlockTree('{"version":1,"blocks":[["Progress",{"value":4')
  assert.equal(p.nodes.length, 0)
  assert.equal(p.tailIncomplete, true)
  const q = parsePartialBlockTree('{"version":1,"blocks":[["Progress",{"value":42}]]')
  assert.equal(q.nodes.length, 1)
  assert.equal(q.closed, false, '根对象还没闭合')
  assert.equal(q.tailIncomplete, false, 'blocks 数组已闭合 → 尾部没有骨架')
})

// ── B1（W18 阻塞）：最后一个字节窗口里**不可点** ──────────────────────────────
//
// 现场：`{"version":1,"blocks":[…]} ` 的收尾括号还没到 —— 数组已闭 ⇒ `tailIncomplete=false`
// （骨架撤了、看不出「还在长」），根对象未闭 ⇒ nodes 是前缀规范的产物，实例 id 是临时的。
// 只按 `streaming` 判的话这颗树是「看起来齐了、能点」，点下去 stage 的 `ui_id` 在终态里
// 不存在（chip 找不到实例、去重键对不上）。所以判据必须再看 `closed`。
test('canInteractPartial：数组已闭、根对象未闭 ⇒ 不可交互（B1 的最后一字节窗口）', () => {
  // 真实的窗口：数组闭合、根对象差一个 `}`。
  const window = parsePartialBlockTree('{"version":1,"blocks":[["Progress",{"value":42}]]')
  assert.equal(window.closed, false, '前置：根对象未闭')
  assert.equal(window.tailIncomplete, false, '前置：这正是「骨架已撤、只按 streaming 判就会放行」的那一帧')
  assert.equal(window.nodes.length, 1, '前置：已经画出 1 块（所以树看起来是完整的）')

  const asResult = { streaming: window.tailIncomplete, closed: window.closed }
  assert.equal(canInteractPartial(true, asResult), false, 'closed=false 的 partial 结果必须不可交互')

  // 三条判据各自独立生效（删掉任何一项都要能红）。
  assert.equal(canInteractPartial(true, { streaming: true, closed: true }), false, '还在长 ⇒ 不可点')
  assert.equal(canInteractPartial(true, { streaming: false, closed: false }), false, '没闭合 ⇒ 不可点')
  assert.equal(canInteractPartial(false, { streaming: false, closed: true }), false, '只读面 ⇒ 不可点')
  // 唯一放行的组合：作用域允许 + 不再长 + 已经是合法 JSON（= 终态的那一份字节）。
  assert.equal(canInteractPartial(true, { streaming: false, closed: true }), true, '闭合且不再长 ⇒ 可点')

  // 终态（严格路径）走的也是同一个判据：`closed:true` 的那一份必须原样放行。
  const closed = parsePartialBlockTree('{"version":1,"blocks":[["Progress",{"value":42}]]}')
  assert.equal(closed.closed, true, '前置：整段文本已是合法 JSON')
  assert.equal(canInteractPartial(true, { streaming: closed.tailIncomplete, closed: closed.closed }), true)
})
