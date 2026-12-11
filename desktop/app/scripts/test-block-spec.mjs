#!/usr/bin/env node
// 块树规范（lib/blockSpec.ts）的验收脚本 —— 共享 fixture + 单测。
//
// 为什么要有它（同 `testdata/widgets` 的理由）：同一条声明有两个消费者 ——
//   Go：`go test ./tools/render_ui/`（工具调用时校验，模型当轮拿到可教错误）
//   TS：`npm run test:block-spec`（渲染时再校验，防 registry/消息漂移）
// 两套校验器漂移一次的表现是「工具收了、组件画不出来」或「前端能画、模型被拒」，
// 用户看到的就是一块空白。防漂移的唯一手段是**两端读同一批文件**（testdata/blocks/*.json）。
//
// 本脚本做四件事：
//   ① 逐条跑共享 fixture：expect/code 必须两端一致；`build:"cycle"` 的用例两端各构造一次
//      自引用（JSON 写不出环）。
//   ② registry 不变量（24 个原语 × 6 个必需字段 + fallback/a11y 走 t()）。
//   ③ **渲染层事实**：a11y 声明真的被 BlockTree 的展开路径消费（role / aria-label /
//      aria-level / data-a11y），且 `render` 里没有第二套手写 role（2026-12 复核 B3）。
//   ④ 用 esbuild 打包 blockSpec-test.ts，`node --test` 跑 fixture 覆盖不到的边界。
//
// 用法：cd desktop/app && npm run test:block-spec
// 退出码：0 全绿 / 1 有失败 / 2 前置缺失（fixture 目录不在）
import { build } from 'esbuild'
import assert from 'node:assert'
import { existsSync, mkdtempSync, readFileSync, readdirSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { spawnSync } from 'node:child_process'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

// 仓库根 = desktop/app/scripts → ../../..
const FIXTURE_DIR = join(__dirname, '..', '..', '..', 'testdata', 'blocks')
if (!existsSync(FIXTURE_DIR)) {
  console.error(`找不到 fixture 目录：${FIXTURE_DIR}`)
  process.exit(2)
}

const dir = mkdtempSync(join(tmpdir(), 'block-spec-'))
const libOut = join(dir, 'blockSpec.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/blockSpec.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: libOut,
  logLevel: 'silent',
})
const spec = require(libOut)

// ── ① 共享 fixture ────────────────────────────────────────────────────────────
console.log('\n共享 fixture：testdata/blocks/*.json（Go 侧 go test ./tools/render_ui 读同一批文件）')

const files = readdirSync(FIXTURE_DIR).filter((f) => f.endsWith('.json')).sort()
const fixtures = files.map((f) => {
  try {
    return { file: f, ...JSON.parse(readFileSync(join(FIXTURE_DIR, f), 'utf8')) }
  } catch (e) {
    throw new Error(`${f} 不是合法 JSON：${e.message}`)
  }
})

let pass = 0
let failed = 0
const ok = (m) => {
  pass++
  console.log(`  ✅ ${m}`)
}
const bad = (m) => {
  failed++
  console.error(`  ❌ ${m}`)
}

/** fixture 自身的形状（Go 侧结构体读同一批字段名，拼错一个就是静默跳过）。 */
function checkShape(f) {
  assert.ok(typeof f.name === 'string' && f.name.trim(), `${f.file}: name 必填`)
  assert.ok(f.expect === 'accept' || f.expect === 'reject', `${f.file}: expect 必须是 accept|reject`)
  assert.ok(typeof f.why === 'string' && f.why.trim(), `${f.file}: why 必填（一句话说明为什么）`)
  assert.ok(f.payload && typeof f.payload === 'object' && !Array.isArray(f.payload), `${f.file}: payload 必须是对象`)
  if (f.expect === 'reject') assert.ok(typeof f.code === 'string' && f.code, `${f.file}: reject 必须写 code`)
  if (f.build !== undefined) assert.equal(f.build, 'cycle', `${f.file}: build 只支持 "cycle"`)
}

/** `build:"cycle"`：把 blocks[0] 自己塞进自己的子节点（两端同一构造）。 */
function cyclePayload(payload) {
  const root = payload.blocks[0]
  assert.ok(Array.isArray(root), 'cycle fixture 的 blocks[0] 必须是数组')
  root.push(root)
  return payload
}

for (const f of fixtures) {
  try {
    checkShape(f)
    const payload = f.build === 'cycle' ? cyclePayload(structuredClone(f.payload)) : f.payload
    const r = spec.validateRenderUiArgs(payload)
    if (f.expect === 'accept') {
      assert.ok(r.ok, `应当接受，实际拒绝 ${r.code}: ${r.message}`)
      ok(`${f.file}  accept`)
    } else {
      assert.ok(!r.ok, '应当拒绝，实际通过')
      assert.equal(r.code, f.code, `错误码应为 ${f.code}，实际 ${r.code}: ${r.message}`)
      ok(`${f.file}  reject → ${r.code}`)
    }
  } catch (e) {
    bad(`${f.file}  ${e.message}`)
  }
}

// 覆盖度下限（防止有人"顺手删一条"把防漂移能力削掉）。
try {
  const accepts = fixtures.filter((f) => f.expect === 'accept')
  const rejects = fixtures.filter((f) => f.expect === 'reject')
  assert.ok(fixtures.length >= 12, `至少 12 条（现在 ${fixtures.length}）`)
  assert.ok(accepts.length >= 5, `至少 5 条合法（现在 ${accepts.length}）`)
  assert.ok(rejects.length >= 7, `至少 7 条非法（现在 ${rejects.length}）`)
  const codes = new Set(rejects.map((f) => f.code))
  for (const c of spec.BLOCK_ERROR_CODES) assert.ok(codes.has(c), `fixture 缺错误码 ${c}`)
  const types = new Set()
  for (const f of accepts) {
    const r = spec.normalizeBlockTree(f.payload.blocks, { strict: false })
    if (r.ok) for (const n of r.nodes) collect(n, types)
  }
  for (const t of spec.BLOCK_TYPE_NAMES) assert.ok(types.has(t), `accept fixture 缺类型 ${t}`)
  ok(`覆盖度：${fixtures.length} 条（${accepts.length} accept / ${rejects.length} reject），8 个错误码 + 24 个原语都有用例`)
} catch (e) {
  bad(`覆盖度：${e.message}`)
}

// ── ①-c children:'text' 的多段正文：**join 成一段**，不是只画第一段（W15-B2）
//
// 为什么单独钉：fixture 只能表达「收不收」（`490-text-multi-paragraph.json` 是 accept），
// 而这里要被抓住的缺陷是「收了但只画第一段」—— 那在验收 fixture 里是完全绿的。
console.log("\nchildren:'text' 的多段正文（空行 join，不是取第一段）")
try {
  const r = spec.normalizeBlockTree([['Alert', { level: 'info' }, '第一段', '第二段']])
  assert.ok(r.ok, `多段正文必须被接受：${r.message}`)
  assert.deepEqual(r.nodes[0].children, ['第一段\n\n第二段'], '两段正文必须 join 成一个字符串（空行分隔）')
  const one = spec.normalizeBlockTree([['Text', {}, '只有一段']])
  assert.ok(one.ok && one.nodes[0].children.join() === '只有一段', '单段正文不受影响')
  const empty = spec.normalizeBlockTree([['Text', {}]])
  assert.ok(empty.ok && empty.nodes[0].children.length === 0, '没有正文的 Text 仍是空子节点（不凭空造空串）')
  // Tabs 的两种病两种药：空页签条 = props_invalid；放正文 = children_invalid。
  // strict = 工具调用路径（模型写的那一次）；宽容模式留给旧消息回放（见 §8）。
  const emptyTabs = spec.normalizeBlockTree([['Tabs', {}]], { strict: true })
  assert.equal(emptyTabs.ok ? 'ACCEPT' : emptyTabs.code, 'props_invalid', '空 Tabs 必须 props_invalid')
  const textTabs = spec.normalizeBlockTree([['Tabs', {}, '正文']], { strict: true })
  assert.equal(textTabs.ok ? 'ACCEPT' : textTabs.code, 'children_invalid', 'Tabs 里的字符串子节点必须 children_invalid')
  assert.ok(!textTabs.ok && textTabs.message.includes('Tabs 只接受 Tab'), `文案必须点名「Tabs 只接受 Tab」：${textTabs.message}`)
  ok("多段正文空行 join；空 Tabs → props_invalid；Tabs 放正文 → children_invalid（点名 Tabs 只接受 Tab）")
} catch (e) {
  bad(`多段正文 / Tabs 子节点：${e.message}`)
}

function collect(node, into) {
  into.add(node.type)
  for (const c of node.children) if (typeof c !== 'string') collect(c, into)
}

// ── ①-b 预设只是糖：expandsTo 的逐字节比对（Go 侧 TestPresetExpansionIsSugar 读同一批文件）
//
// 预设不是第二套渲染器：展开结果必须与**手写等价原语**的 canonicalJson 完全相同。
// 「看起来一样」不算数 —— 字节口径才是 8 KB 上限与实例 id 的种子。
console.log('\n预设展开：testdata/blocks/*.json 的 expandsTo（逐字节）')
try {
  let sugar = 0
  for (const f of fixtures) {
    if (!f.expandsTo) continue
    sugar++
    const got = spec.canonicalJson(spec.expandPresets(f.payload.blocks))
    const exp = spec.canonicalJson(f.expandsTo.blocks)
    assert.equal(got, exp, `${f.file}：预设展开结果与手写原语不是逐字节相同`)
    ok(`${f.file}  展开 === 手写原语（${Buffer.byteLength(got, 'utf8')} 字节 / ${got.length} rune）`)
  }
  assert.ok(sugar >= 1, 'fixture 里必须有一条 expandsTo（预设糖的逐字节断言）')
  for (const name of spec.BLOCK_PRESET_NAMES) {
    assert.ok(fixtures.some((f) => JSON.stringify(f.payload).includes(`"${name}"`)), `fixture 缺预设 ${name}`)
  }
  ok('4 个预设都有用例，且展开结果逐字节等于手写原语')
} catch (e) {
  bad(`预设展开：${e.message}`)
}

// ── ② registry 不变量（§11：没有 fallback 不许进 registry）────────────────────
//
// 渲染表是 React 组件，不能进纯函数单测 —— 但它的**契约**可以：esbuild 把 registry.ts
// 打成 cjs（react 一起打进去）后逐条断言。少一个字段 = 该组件在 props 非法时会变空白。
//
// a11y 的口径（2026-12 复核 B3）：每块**声明** role + 可访问名，但正文块（Text）
// 刻意返回 `{}`（role="generic" 会打断读屏节奏）。所以这里不再要求「每块必须有 role」，
// 而是要求「声明 → DOM 属性」这条链可展开且一致（`a11yProps` 是唯一展开点）。
console.log('\n注册表：src/components/blocks/registry.ts（24 个原语 × 6 个必需字段 + a11y 展开）')

// 探针模块：registry + a11y 展开 + 真 i18n（zh/en）+ react-dom/server，**同一个** React
// 实例（否则 HostLangProvider 的 context 与渲染器不是一个 —— 见 test-host-seams.mjs）。
const probeOut = join(dir, 'blocks-probe.cjs')
await build({
  stdin: {
    contents: `
import * as React from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { HostLangProvider } from './host/lang.tsx'
import { useT } from './i18n.ts'
import { BLOCK_REGISTRY } from './components/blocks/registry.ts'
import { a11yProps, withBlockA11y } from './components/blocks/a11y.ts'

function Probe({ sink }) { sink.t = useT(); return null }

/** 当前 locale 的 t（真字典；缺键会回退成 key 本身，测试据此判「漏翻译」）。 */
export function tFor(lang) {
  const sink = { t: null }
  renderToStaticMarkup(React.createElement(HostLangProvider, { lang }, React.createElement(Probe, { sink })))
  return sink.t
}

/** 按渲染层的真实路径产出一个块的静态标记：render → a11y 统一展开。 */
export function renderBlock(type, node, t, opts = {}) {
  const entry = BLOCK_REGISTRY.get(type)
  const el = entry.render({ node, body: opts.body ?? null, children: null, parts: opts.parts ?? [], renderText: (s) => s, t })
  const a = opts.a11y ? opts.a11y(node, t) : entry.a11y(node, t)
  // 真产品里整棵树都在 HostLangProvider 下（CodeBlock 这类复用组件自己调 useT）；
  // 探针必须给同一个 locale，否则 en 断言会被「复制/复制代码」这类内置文案误伤。
  return renderToStaticMarkup(
    React.createElement(
      HostLangProvider,
      { lang: opts.lang ?? 'zh' },
      React.createElement(React.Fragment, null, withBlockA11y(el, a)),
    ),
  )
}

export { BLOCK_REGISTRY, a11yProps }
`,
    resolveDir: join(__dirname, '..', 'src'),
    sourcefile: 'blocks-probe-entry.tsx',
    loader: 'tsx',
  },
  bundle: true,
  platform: 'node',
  format: 'cjs',
  outfile: probeOut,
  logLevel: 'silent',
  loader: { '.css': 'empty' },
  // Code/Image 复用 markdown 的组件；它们的可选重依赖（shiki 语法包 / mermaid）只在浏览器里
  // **动态** import，外置掉就不必真去打包几 MB 的引擎（静态渲染也不会执行到）。
  // katex 是静态依赖（rehype-katex），必须打包 —— 输出在 /tmp，外置会 MODULE_NOT_FOUND。
  external: ['shiki', 'mermaid'],
})
// Code 块复用 markdown 的 CodeBlock（useLayoutEffect / KaTeX 是浏览器侧依赖）：node 静态
// 渲染会打两条**已知无害**的 SSR 警告 —— 只过滤这两条，其他 React 报错照常打印。
const SSR_NOISE = /useLayoutEffect does nothing on the server|KaTeX doesn't work in quirks mode/
const rawConsoleError = console.error.bind(console)
console.error = (...args) => {
  if (SSR_NOISE.test(String(args[0]))) return
  rawConsoleError(...args)
}

// CodeBlock 经 useResolvedTheme 在 useState 初值里读 document；这里是 node 侧静态标记
//（不是真 DOM），给一个最小 shim —— 真 DOM 路径由 e2e:blocks 覆盖。
if (typeof globalThis.document === 'undefined') {
  globalThis.document = {
    documentElement: {
      getAttribute: () => 'paper',
      setAttribute: () => {},
      style: { setProperty: () => {}, removeProperty: () => {} },
    },
  }
}
const probe = require(probeOut)
const { BLOCK_REGISTRY, a11yProps } = probe
const tZh = probe.tFor('zh')
const tEn = probe.tFor('en')

// 每个原语一份**合法** props（`{}` 不再通用于必填字段的 S2 原语）。
const VALID = {
  KeyValue: { items: [['a', 'b']] },
  Table: { cols: [['a', 'A']], rows: [['1']] },
  List: { items: [['a']] },
  Code: { code: 'x' },
  Image: { src: 'https://example.com/x.png', alt: 'pic' },
  Tab: { label: 'A' },
  Progress: { value: 42 },
  // ── S3：8 个交互原语（label 是 a11y 硬要求，所以除 Radio 外都必填）──────────────
  Button: { label: 'Retry', action: 'retry' },
  Input: { label: 'Name', name: 'who' },
  Textarea: { label: 'Notes', name: 'notes' },
  Select: { label: 'Pick', name: 'pick', options: [['a', 'A']] },
  Checkbox: { label: 'Agree', name: 'agree' },
  Radio: { label: 'Group', name: 'level', options: [['a', 'A'], ['b', 'B']] },
  Slider: { label: 'Level', name: 'level' },
  Switch: { label: 'On', name: 'on' },
}
try {
  assert.equal(BLOCK_REGISTRY.size, 24, `registry 必须恰好 24 个原语（现在 ${BLOCK_REGISTRY.size}）`)
  const names = [...BLOCK_REGISTRY.keys()].sort()
  assert.deepEqual(names, [...spec.BLOCK_TYPE_NAMES].sort(), 'registry 与 blockSpec 的词表必须一致（多一个少一个都是漂移）')
  for (const [type, e] of BLOCK_REGISTRY) {
    assert.equal(e.type, type, `${type}: type 字段必须与键一致`)
    assert.ok(typeof e.description === 'string' && e.description.trim(), `${type}: 缺 description`)
    assert.ok(Array.isArray(e.props), `${type}: 缺 props（校验口径）`)
    assert.equal(typeof e.validate, 'function', `${type}: 缺 props 校验函数`)
    assert.equal(typeof e.a11y, 'function', `${type}: 缺 a11y`)
    const a = e.a11y({ type, props: {}, children: [] }, tZh)
    assert.ok(a && typeof a === 'object', `${type}: a11y 必须返回声明对象`)
    assert.ok(a.role === undefined || (typeof a.role === 'string' && a.role), `${type}: role 要么是字符串、要么显式省略`)
    const attrs = a11yProps(a)
    assert.equal(attrs['data-a11y'], a.role ?? 'none', `${type}: a11yProps 的 data-a11y 必须 = role ?? "none"`)
    assert.equal(attrs.role, a.role, `${type}: a11yProps 必须原样展开 role`)
    if (a.label !== undefined) {
      assert.ok(a.label.trim(), `${type}: 可访问名不能是空串`)
      assert.ok(!a.label.startsWith('blocks.'), `${type}: 可访问名没翻译（拿到的是 key: ${a.label}）`)
      assert.equal(attrs['aria-label'], a.label, `${type}: a11yProps 必须展开 aria-label`)
    }
    assert.equal(typeof e.fallback, 'function', `${type}: 缺 fallback`)
    const fb = e.fallback({}, tZh)
    assert.ok(typeof fb === 'string' && fb.trim(), `${type}: fallback 必须返回非空纯文本（§8 绝不空白）`)
    assert.ok(!fb.startsWith('blocks.'), `${type}: fallback 没翻译（拿到的是 key: ${fb}）`)
    assert.equal(typeof e.render, 'function', `${type}: 缺 render`)
    // 非法 props 必须被该类型的 validate 拒掉（否则 fallback 那条路径永远不会走到）
    if (type === 'Alert') assert.equal(e.validate({ level: 'fatal' })?.code, 'props_invalid', 'Alert 必须拒绝非法 level')
    if (type === 'Card') assert.equal(e.validate({ style: {} })?.code, 'props_invalid', 'Card 必须拒绝样式逃逸')
    if (type === 'Image') assert.equal(e.validate({ src: 'x.png' })?.code, 'props_invalid', 'Image 缺 alt 必须拒绝')
    if (type === 'Progress') assert.equal(e.validate({ value: 101 })?.code, 'props_invalid', 'Progress 越界必须拒绝')
    if (type === 'Table') assert.equal(e.validate({ rows: [] })?.code, 'props_invalid', 'Table 缺 cols 必须拒绝')
    assert.equal(e.validate(VALID[type] ?? {}), null, `${type}: 合法 props 必须通过`)
  }
  ok('24 个原语全部有 {type, description, props, validate, a11y(声明), fallback(非空、已翻译), render}')

  // ── S3：交互原语的必填 / 形状 / 跨字段规则 ────────────────────────────────────
  //
  // 共享 fixture 已经两端各钉一次（testdata/blocks/4xx-*），这里补的是**registry 暴露的
  // 入口**（渲染层的逐块降级就靠 `validateBlockNode`）：它必须与工具侧报同一个码，否则
  // 「工具收了、屏幕上 fallback」这类漂移没人会发现。
  const NODE = (type, props) => ({ type, props, children: [] })
  const badNode = (type, props) => spec.validateBlockNode(NODE(type, props))?.code
  assert.equal(badNode('Button', { label: 'x' }), 'props_invalid', 'Button 缺 action 必须拒绝（没有动作的按钮按下去只能凭空造一个 id）')
  assert.equal(badNode('Button', { label: 'x', action: 'Retry!' }), 'props_invalid', 'action 形状非法必须拒绝（大写/标点不是动作 id）')
  assert.equal(badNode('Button', { label: 'x', action: 'go', submit: 'collect', payload: { a: 1 } }), 'props_invalid', 'collect 不接受 payload（会被静默丢掉）')
  assert.equal(badNode('Select', { label: 'x', options: [] }), 'props_invalid', 'Select 空选项必须拒绝（下拉里什么都没有）')
  assert.equal(badNode('Radio', { label: 'x', options: [['a', 'A'], ['b', 'B']] }), 'props_invalid', 'Radio 缺 name 必须拒绝（没有组名 = N 个独立复选框）')
  assert.equal(badNode('Slider', { label: 'x', min: 10, max: 5 }), 'props_invalid', 'Slider 反向区间必须拒绝')
  assert.equal(badNode('Slider', { label: 'x', min: 0, max: 10, value: 11 }), 'props_invalid', 'Slider 越界值必须拒绝（浏览器会静默夹到边界）')
  // 树级：collect 而树里一个 name 都没有 → 按下去只能发 {}。
  const lonelyCollect = spec.validateRenderUiArgs({
    version: 1,
    blocks: [['Card', {}, ['Button', { label: '提交', action: 'submit-form', submit: 'collect' }]]],
  })
  assert.equal(lonelyCollect.ok, false, 'collect 但树里没有 name 必须拒绝')
  assert.equal(lonelyCollect.code, 'props_invalid', `错误码应为 props_invalid，实际 ${lonelyCollect.code}`)
  const withName = spec.validateRenderUiArgs({
    version: 1,
    blocks: [['Card', {}, ['Input', { label: '名字', name: 'who' }], ['Button', { label: '提交', action: 'submit-form', submit: 'collect' }]]],
  })
  assert.equal(withName.ok, true, `有 name 的输入时 collect 必须通过（${withName.message ?? ''}）`)
  ok('S3：Button/Select/Radio/Slider 的必填·形状·跨字段规则与 collect 树级规则都拒绝得干净')
} catch (e) {
  bad(`registry 不变量：${e.message}`)
}

// ── ③ 渲染层事实：a11y 真的被消费，且没有第二套手写 role ────────────────────
//
// 2026-12 复核 B3 的原始缺陷：registry 里有 9 处 a11y 定义、**零读取**，role 全在各块
// render 里手写（探针实测 Text tag=div role=null）。本节钉住修好之后的事实：
//   · 每个块的 DOM 根元素都带 `data-a11y`（role 或 "none"），值 = 声明；
//   · Text 明确「刻意无角色」，Alert(error) 是 role=alert；
//   · 把 a11y 换成空声明后 DOM 里**不得**再有任何 role/aria 属性 ⇒ render 没有手写第二套。
console.log('\n渲染层：a11y 声明 → 块根元素（唯一展开点 = components/blocks/a11y.ts）')
try {
  // props 一律用 ASCII（en locale 那一节要断言「DOM 里没有中文」，中文只能来自字典）。
  const NODES = {
    Card: { type: 'Card', props: { title: 'Today' }, children: [] },
    Row: { type: 'Row', props: {}, children: [] },
    Column: { type: 'Column', props: {}, children: [] },
    Text: { type: 'Text', props: {}, children: [] },
    Heading: { type: 'Heading', props: { level: 2 }, children: [] },
    Badge: { type: 'Badge', props: { tone: 'success' }, children: [] },
    Divider: { type: 'Divider', props: {}, children: [] },
    KeyValue: { type: 'KeyValue', props: { items: [['a', 'b']] }, children: [] },
    Alert: { type: 'Alert', props: { level: 'error' }, children: [] },
    Table: { type: 'Table', props: { cols: [['a', 'A']], rows: [['1']], caption: 'Log' }, children: [] },
    List: { type: 'List', props: { items: [['a']] }, children: [] },
    Code: { type: 'Code', props: { code: 'x', language: 'go' }, children: [] },
    Image: { type: 'Image', props: { src: 'https://example.com/x.png', alt: 'pic' }, children: [] },
    Tabs: { type: 'Tabs', props: {}, children: [] },
    Tab: { type: 'Tab', props: { label: 'A' }, children: [] },
    Progress: { type: 'Progress', props: { value: 42 }, children: [] },
    // ── S3：交互原语的块根都是 wrapper，语义在控件自己身上（见 registry 的注释）──
    Button: { type: 'Button', props: { label: 'Retry', action: 'retry' }, children: [] },
    Input: { type: 'Input', props: { label: 'Name', name: 'who', value: 'a' }, children: [] },
    Textarea: { type: 'Textarea', props: { label: 'Notes', name: 'notes' }, children: [] },
    Select: { type: 'Select', props: { label: 'Pick', name: 'pick', options: [['a', 'A']] }, children: [] },
    Checkbox: { type: 'Checkbox', props: { label: 'Agree', name: 'agree' }, children: [] },
    Radio: { type: 'Radio', props: { label: 'Choice', name: 'pick', options: [['a', 'A'], ['b', 'B']] }, children: [] },
    Slider: { type: 'Slider', props: { label: 'Level', name: 'level' }, children: [] },
    Switch: { type: 'Switch', props: { label: 'Enable', name: 'enable' }, children: [] },
  }
  const rootTag = (html) => html.slice(0, html.indexOf('>') + 1)
  for (const [type, node] of Object.entries(NODES)) {
    const a = BLOCK_REGISTRY.get(type).a11y(node, tZh)
    const tag = rootTag(probe.renderBlock(type, node, tZh, { body: type === 'Text' ? '正文' : null }))
    assert.ok(tag.includes(`data-a11y="${a.role ?? 'none'}"`), `${type}: 块根缺少 data-a11y（声明没被展开）: ${tag}`)
    if (a.role) assert.ok(tag.includes(`role="${a.role}"`), `${type}: 块根缺少 role="${a.role}": ${tag}`)
    else assert.ok(!tag.includes('role='), `${type}: 刻意无角色却出现了 role: ${tag}`)
  }
  ok('24 个原语的声明都被展开到块根（role 与 data-a11y 一致）')

  // Text：正文块**刻意**没有 role（role="generic" 会打断读屏节奏），必须显式宣告。
  const textTag = rootTag(probe.renderBlock('Text', NODES.Text, tZh, { body: '一段正文' }))
  assert.ok(textTag.includes('data-a11y="none"') && !textTag.includes('role='), `Text 必须 data-a11y="none" 且无 role: ${textTag}`)
  ok('Text（正文）刻意无角色：data-a11y="none" 明说「这不是漏了」')

  // Alert：error 才用 role=alert（S7 的代码侧证据；e2e 另有浏览器级断言）。
  const alertError = rootTag(probe.renderBlock('Alert', NODES.Alert, tZh, { body: '炸了' }))
  const alertWarn = rootTag(probe.renderBlock('Alert', { type: 'Alert', props: { level: 'warn' }, children: [] }, tZh, { body: '慢' }))
  assert.ok(alertError.includes('role="alert"') && alertWarn.includes('role="status"'), `Alert 角色错了: ${alertError} / ${alertWarn}`)
  ok('Alert(level=error) → role="alert"，warn/info → role="status"')

  // Heading：语义层级说真话（DOM 标签低一档，aria-level 是 2）。
  const h2 = probe.renderBlock('Heading', NODES.Heading, tZh, { body: '小节' })
  assert.ok(h2.startsWith('<h3') && h2.includes('aria-level="2"'), `Heading level=2 → <h3 aria-level="2">: ${rootTag(h2)}`)
  ok('Heading：DOM 标签低一档，aria-level 报真值（2 → <h3 aria-level="2">）')

  // Table.cols 的 key **可选**（W15-S3）：一元组按列下标补 key，两元组原样用。
  // 两种写法的分界线在 `data-col` 上（key 的唯一消费者），也是「key 从没被读过」的反证。
  const tblOne = probe.renderBlock('Table', { type: 'Table', props: { cols: [['时间'], ['级别']], rows: [['09:12', 'ERROR']] }, children: [] }, tZh)
  const tblTwo = probe.renderBlock('Table', { type: 'Table', props: { cols: [['ts', '时间']], rows: [['09:12']] }, children: [] }, tZh)
  const colsOf = (html) => [...html.matchAll(/data-col="([^"]*)"/g)].map((m) => m[1])
  assert.deepEqual(colsOf(tblOne), ['0', '1'], `一元组 cols 必须按列下标补 key：${colsOf(tblOne)}`)
  assert.deepEqual(colsOf(tblTwo), ['ts'], `两元组 cols 的 key 必须原样用：${colsOf(tblTwo)}`)
  ok('Table.cols：一元组补下标 key（0/1），两元组原样（ts）—— 两种写法都进 data-col')

  // Progress：role=progressbar + aria-valuenow/min/max（读屏念「42%」，不是「一根条」）。
  const prog = rootTag(probe.renderBlock('Progress', NODES.Progress, tZh))
  assert.ok(
    prog.includes('role="progressbar"') && prog.includes('aria-valuenow="42"') && prog.includes('aria-valuemin="0"') && prog.includes('aria-valuemax="100"'),
    `Progress 的 ARIA 值不对: ${prog}`,
  )
  ok('Progress → role=progressbar + aria-valuenow=42/0/100（值必须被读屏念出来）')

  // Image：可访问名来自 `<img alt>`（标准做法）；块根**刻意无角色**，不再叠一层 role=img
  //（否则 wrapper 与内层 <img> 各算一个 img，读屏念两遍）。缺 alt 在 props 校验阶段就拒了。
  const imgHtml = probe.renderBlock('Image', NODES.Image, tZh)
  assert.ok(imgHtml.includes('alt="pic"'), `Image 的 <img> 必须带 alt: ${imgHtml}`)
  assert.ok(rootTag(imgHtml).includes('data-a11y="none"'), `Image 的块根必须刻意无角色: ${rootTag(imgHtml)}`)
  ok('Image → <img alt="…"> 提供可访问名，块根 data-a11y="none"（不重复声明）')

  // KeyValue layout=grid → 可访问名是「指标组」（KpiCard 展开成的横向指标组）。
  const grid = rootTag(
    probe.renderBlock('KeyValue', { type: 'KeyValue', props: { items: [['a', 'b']], layout: 'grid' }, children: [] }, tZh),
  )
  assert.ok(grid.includes('data-layout="grid"') && grid.includes('aria-label="指标组"'), `layout=grid 的可访问名不对: ${grid}`)
  ok('KeyValue(layout=grid) → data-layout=grid + 可访问名「指标组」')

  // i18n：可访问名走 t()（zh 中文 / en 英文）—— 英文 locale 下读屏不得再念中文。
  const rowZh = rootTag(probe.renderBlock('Row', NODES.Row, tZh))
  const rowEn = rootTag(probe.renderBlock('Row', NODES.Row, tEn))
  assert.ok(rowZh.includes('aria-label="并排"') && rowEn.includes('aria-label="side by side"'), `Row 的可访问名没走 t(): ${rowZh} / ${rowEn}`)
  ok('可访问名走 t()：zh「并排」/ en "side by side"')

  const CJK = /[\u4e00-\u9fff\u3000-\u303f\uff00-\uffef]/
  // 内容换成 ASCII（只看**框架自己**产出的文案：role/aria/fallback，不是测试数据的标题）。
  const EN_NODES = structuredClone(NODES)
  EN_NODES.Card.props.title = 'Today'
  for (const [type, node] of Object.entries(EN_NODES)) {
    const html = probe.renderBlock(type, node, tEn, { body: type === 'Text' ? 'text' : null, lang: 'en' })
    assert.ok(!CJK.test(html), `${type}: en locale 下渲染结果里还有中文（读屏会念中文）: ${html}`)
    const fb = BLOCK_REGISTRY.get(type).fallback(type === 'KeyValue' ? { items: [['a', 'b']] } : {}, tEn)
    assert.ok(!CJK.test(fb), `${type}: en locale 下 fallback 还有中文: ${fb}`)
  }
  ok('en locale：24 个原语的 DOM 与 fallback 都不含中文')

  // 反向钉子：a11y 换成空声明后**块根**不得再有 role/aria-* ⇒ render 没有手写第二套。
  //
  // 只钉块根：复合组件的**内部** ARIA（tablist/tab/aria-selected、th 的 aria-sort）是
  // 组件结构的一部分，不是「这块对读屏是什么」的第二份声明；两件事混在一起钉会让
  // Tabs/Table 这类正确的实现被判红。
  for (const [type, node] of Object.entries(NODES)) {
    const tag = rootTag(probe.renderBlock(type, node, tZh, { a11y: () => ({}) }))
    assert.ok(!/role=|aria-label|aria-level|aria-valuenow/.test(tag), `${type}: 块根还有手写的 role/aria-*（两套声明会分叉）: ${tag}`)
  }
  ok('反向钉子：a11y 置空后块根没有任何 role/aria-*（render 不再手写）')

  // 唯一展开点：BlockTree 必须走 withBlockA11y（而不是自己拼 role）。
  const treeSrc = readFileSync(join(__dirname, '..', 'src', 'components', 'blocks', 'BlockTree.tsx'), 'utf8')
  assert.ok(treeSrc.includes('withBlockA11y(') && treeSrc.includes('entry.a11y(node, t)'), 'BlockTree 没有走 a11y 统一展开')
  assert.ok(!/'aria-label'|role="|role=/.test(treeSrc), 'BlockTree 里出现了手写的 role/aria-label（应只由 a11y.ts 展开）')
  ok('BlockTree 只经 a11y 统一展开（withBlockA11y + entry.a11y，无手写 role）')
} catch (e) {
  bad(`渲染层 a11y：${e.message}`)
}

// ── ③b 静态守卫：**只有 Button 出站**（协议 §1 红线）─────────────────────────
//
// `stage(...)` 是交互原语里唯一一条「组件 → 待发送条」的出口。7 个输入控件一旦自己调它，
// 就等于给模型开了一条读者看不见的信道（协议 §1：输入只改本地态、不持久、不回传）。
// 而这种回归**屏幕上完全正常** —— 只是读者打字时悄悄多发一条消息。所以钉在源码上：
// 整个文件恰好 1 处 `stage(`，且落在 `ButtonView` 内（行区间判定，够用且不引解析器）。
console.log('\n静态守卫：只有 Button 出站（interactive.tsx 的 stage( 唯一且在 ButtonView 内）')
try {
  const interSrc = readFileSync(join(__dirname, '..', 'src', 'components', 'blocks', 'interactive.tsx'), 'utf8')
  const interLines = interSrc.split('\n')
  const hits = interLines.flatMap((l, i) => (l.includes('stage(') ? [i + 1] : []))
  assert.equal(hits.length, 1, `stage( 必须恰好 1 处（现在 ${hits.length} 处，第 ${hits.join('/')} 行）：输入控件不得自己出站`)
  const btnLine = interLines.findIndex((l) => /^(export )?function ButtonView\b/.test(l)) + 1
  assert.ok(btnLine > 0, '找不到 function ButtonView —— 守卫失去锚点（等于没钉）')
  const nextFnLine = interLines.findIndex((l, i) => i + 1 > btnLine && /^(export )?function \w+/.test(l)) + 1
  assert.ok(nextFnLine > btnLine, 'ButtonView 之后没有下一个函数 —— 行区间不成立（守卫无法判定归属）')
  assert.ok(
    hits[0] > btnLine && hits[0] < nextFnLine,
    `stage( 在第 ${hits[0]} 行，必须落在 ButtonView 内（第 ${btnLine}–${nextFnLine - 1} 行）`,
  )
  ok(`interactive.tsx：stage( 唯一（第 ${hits[0]} 行）且在 ButtonView（第 ${btnLine}–${nextFnLine - 1} 行）内`)
} catch (e) {
  bad(`只有 Button 出站：${e.message}`)
}

// ── ④ 单测 ────────────────────────────────────────────────────────────────────
console.log('\n单元测试：src/lib/blockSpec-test.ts（node:test）')
const testOut = join(dir, 'blockSpec-test.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/blockSpec-test.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: testOut,
  logLevel: 'silent',
})
const run = spawnSync(process.execPath, ['--test', testOut], { stdio: 'inherit' })
const testsOk = run.status === 0

console.log(`\n[test-block-spec] fixture 断言 ${pass} 组通过${failed ? `，${failed} 组失败` : ''}`)
if (failed || !testsOk) {
  console.error(`[test-block-spec] 失败：fixture ${failed} 组，单测 exit=${run.status}`)
  process.exit(1)
}
console.log('[test-block-spec] 全部通过')
