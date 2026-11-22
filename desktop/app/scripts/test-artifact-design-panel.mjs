#!/usr/bin/env node
// P1-7 属性面板的三个切片：**纯函数**单测（不碰 DOM、不跑 Electron）。
//
// 为什么这些要单独钉：ops 的形状是**协议**（bridge → artifacts/design_patch.go）。
// 服务端只认 5 条简写（DesignStyleProps = font-size / color / background-color /
// margin / padding），值里不许出现 `;{}<>`；写错一个字段名或值，整批 op 会一起
// 回 INVALID_OP —— 那是最难从 UI 上看出来的一类失败。
//
//   S1 Box model：`8px 16px` ↔ 四边、四边 → **最简**简写（能压就压）、拆不开的值
//     不许猜（calc()/斜杠 → null → 退回原始输入）、单边非法不提交。
//   S2 Token：草稿值 `var(--x)` 与令牌色板的高亮/色块映射（tokenNameOf / colorPreview
//     的判据在组件里，这里钉的是"面板不会把 var() 当成透明色"）。
//   S3 多选批量：字段 × 目标的笛卡尔积、缺 selector 整批放弃、绝不发 setText。
//
// 用法（与其它 test:artifact-* 同一形态；package.json 还没加脚本，先直接跑）：
//   cd desktop/app && node scripts/test-artifact-design-panel.mjs
import { build } from 'esbuild'
import { mkdtempSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const assert = (cond, m) => {
  if (!cond) throw new Error(`断言失败: ${m}`)
  pass++
  console.log(`  ✅ ${m}`)
}
const eq = (a, b, m) => assert(JSON.stringify(a) === JSON.stringify(b), `${m}（实际 ${JSON.stringify(a)}）`)

// 面板 import 了 store（useAppStore 的模块体在 import 时就会跑），所以宿主 API 的
// 最小 mock 必须先就位 —— 与 scripts/test-artifact-design.mjs 同一套（少几个用不到的）。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactPreview: async () => ({ ok: false, error: 'not used' }),
    artifactGet: async () => ({ ok: true, versions: [], files: [] }),
    embedStatus: async () => ({ ready: false, visible: false, attached: false, targets: [], activeId: null }),
    artifactEvaluate: async () => ({ ok: true, value: null }),
    artifactDesignApply: async () => ({ ok: false, error: 'not used' }),
    artifactCapture: async () => ({ ok: false, error: 'not used' }),
    artifactSelectionSet: async () => ({ ok: true }),
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

const dir = mkdtempSync(join(tmpdir(), 'artifact-design-panel-'))
const outfile = join(dir, 'panel.cjs')
await build({
  entryPoints: [join(__dirname, '../src/components/ArtifactDesignPanel.tsx')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  loader: { '.md': 'text', '.svg': 'text', '.png': 'dataurl' },
})
const { boxSidesOf, boxShorthand, opsOf, multiOpsOf, opsFor } = require(outfile)

/** 单元素读模型的最小形状（字段与 inspector.js 的 selectionInfo 一致）。 */
const info = (styles = {}, extra = {}) => ({
  selector: '#hero',
  dataSrc: 'artifacts/e2e/index.html:34:3',
  tag: 'h1',
  text: 'Hello',
  textEditable: true,
  styles,
  inline: '',
  editable: true,
  patched: 0,
  artifactId: 'art_1',
  version: 3,
  count: 1,
  ...extra,
})

/** 面板里的 Draft：styles 是单值字段，box 是四边草稿。 */
const draft = (styles = {}, box = { margin: ['', '', '', ''], padding: ['', '', '', ''] }, text = 'Hello') => ({
  text,
  styles: {
    'font-size': '',
    color: '',
    'background-color': '',
    margin: '',
    padding: '',
    ...styles,
  },
  box,
})

console.log('\n[1] S1 box model：简写 ↔ 四边')
eq(boxSidesOf('8px'), ['8px', '8px', '8px', '8px'], '1 值展开成四边')
eq(boxSidesOf('8px 16px'), ['8px', '16px', '8px', '16px'], '2 值 = 上下 / 左右')
eq(boxSidesOf('8px 16px 4px'), ['8px', '16px', '4px', '16px'], '3 值 = 上 / 左右 / 下')
eq(boxSidesOf('0 1px 2px 3px'), ['0', '1px', '2px', '3px'], '4 值按 T R B L')
eq(boxSidesOf(''), ['', '', '', ''], '空串 = 四条空边（不是 null）')
eq(boxSidesOf('calc(10px + 1em)'), null, 'calc() 拆不开 → null（不猜）')
eq(boxSidesOf('1rem / 2'), null, '带斜杠的值拆不开 → null')
eq(boxSidesOf('1px 2px 3px 4px 5px'), null, '超过 4 个值 → null')

const seed = ['0px', '0px', '16px', '0px']
eq(boxShorthand(['0px', '0px', '16px', '0px'], seed), '0px 0px 16px', '上下不同、左右相同 → 3 值')
eq(boxShorthand(['8px', '8px', '8px', '8px'], seed), '8px', '四边相同 → 压成 1 值')
eq(boxShorthand(['8px', '16px', '8px', '16px'], seed), '8px 16px', '上下相同 + 左右相同 → 2 值')
eq(boxShorthand(['1px', '2px', '3px', '4px'], seed), '1px 2px 3px 4px', '四边都不同 → 4 值')
eq(boxShorthand(['', '', '', ''], seed), '0px 0px 16px', '空边用 seed 补（清空 ≠ 写成空串）')
eq(boxShorthand(['12px', '', '', ''], ['0px', '0px', '0px', '0px']), '12px 0px 0px', '只改上边 → 其余边保持 0')
eq(boxShorthand(['12px', '(', '', ''], seed), null, '单边含括号 → null（不提交，页面不改坏）')

console.log('\n[2] S1 box model：ops')
// 未改动的四边草稿 = 现有值 → 不发 op（面板一出现就刷版本是最坏的回归）
eq(opsOf(info({ padding: '0px 0px 16px' }), draft({}, { margin: ['', '', '', ''], padding: ['0px', '0px', '16px', '0px'] })), [], '四边没改 → 不产生 op')
const padOp = opsOf(info({ padding: '0px' }), draft({}, { margin: ['', '', '', ''], padding: ['12px', '0px', '0px', '0px'] }))
eq(padOp, [{ op: 'setStyle', selector: '#hero', data_src: 'artifacts/e2e/index.html:34:3', tag: 'h1', prop: 'padding', value: '12px 0px 0px' }], '改上边 → 一条 padding 简写 op（服务端白名单内）')
assert(padOp.every((o) => !/[;{}<>]/.test(String(o.value))), 'op 的值不含服务端禁止的分隔符')
const rawOp = opsOf(info({ padding: 'calc(4px + 1em)' }), draft({ padding: 'calc(8px + 1em)' }, { margin: ['', '', '', ''], padding: ['', '', '', ''] }))
eq(rawOp, [{ op: 'setStyle', selector: '#hero', data_src: 'artifacts/e2e/index.html:34:3', tag: 'h1', prop: 'padding', value: 'calc(8px + 1em)' }], '拆不开的值走原始模式：整串比较、整串写回')
eq(opsOf(info({ padding: '0px' }), draft({}, { margin: ['', '', '', ''], padding: ['(', '', '', ''] })), [], '非法单边 → 这条属性不发（而不是写坏页面）')

console.log('\n[3] 单元素原有字段不受影响')
eq(opsOf(info({ 'font-size': '24px' }), draft({ 'font-size': '28px' })).length, 1, '字号改了 → 1 条 op')
eq(opsOf(info({ 'font-size': '24px' }), draft({ 'font-size': '24px' })), [], '字号没改 → 无 op')
eq(opsOf(info({}, { textEditable: false }), draft({}, undefined, 'Other')), [], '含子元素不能改文案（textEditable=false）')
const textOp = opsOf(info({}), draft({}, undefined, 'Hi'))
eq(textOp, [{ op: 'setText', selector: '#hero', data_src: 'artifacts/e2e/index.html:34:3', tag: 'h1', text: 'Hi' }], '改文案 → setText')

console.log('\n[4] S3 多选批量：字段 × 目标')
const multi = (targets, styles = {}) => ({
  ...info(styles),
  selector: '',
  dataSrc: '',
  tag: '',
  text: '',
  textEditable: false,
  count: targets.length,
  targets,
})
const tg = (sel, src) => ({ selector: sel, dataSrc: src, tag: 'p', textEditable: false, editable: true })
const mInfo = multi([tg('#hero', 'a.html:1:1'), tg('p', 'a.html:5:1')], {})
const mOps = multiOpsOf(mInfo, draft({ color: 'var(--color-fg)', 'font-size': '20px' }))
eq(mOps.length, 4, '2 个字段 × 2 个目标 = 4 条 op（一次提交）')
eq(mOps[0], { op: 'setStyle', selector: '#hero', data_src: 'a.html:1:1', tag: 'p', prop: 'font-size', value: '20px' }, '每条 op 带自己的 selector + data_src（字段序 = BATCH_PROPS）')
assert(mOps.some((o) => o.selector === 'p' && o.data_src === 'a.html:5:1' && o.prop === 'color' && o.value === 'var(--color-fg)'), '第二个目标拿到自己那条（var(--token) 原样落盘，L6 才认得）')
assert(mOps.every((o) => o.op === 'setStyle'), '批量绝不发 setText（每条的文案不一样）')
eq(multiOpsOf(mInfo, draft({})), [], '没改字段 → 无 op')
eq(multiOpsOf(mInfo, draft({ color: 'rgb(1, 2, 3)' })).length, 2, '只改一个字段 → 每个目标一条')
eq(multiOpsOf(multi([tg('', ''), tg('p', 'a.html:5:1')]), draft({ color: '#fff' })), [], '有目标没有 selector → 整批放弃（不留半批）')
eq(opsFor(mInfo, draft({ color: '#fff' })).length, 2, 'opsFor：多选走批量分支')
eq(opsFor(info({}), draft({}, undefined, 'Hi')).length, 1, 'opsFor：单选仍走逐字段分支')

// [5] inspector.js 的结构守卫（token 扫描）
//
// 这一段为什么是"读源码"而不是"跑一遍"：designTokens 的正确性压在**引擎行为**上
// （CSSStyleRule 有没有 cssRules、自定义属性是否被枚举、:root 的计算值能不能立刻读到），
// 在 Node 里没有真实 CSSOM 可测 —— 拿 mock 测只会测到 mock。真正的引擎级自检是
// `window.__HAI_INSPECTOR__.selfTest()`（artifacts/inspector.js 里，Electron e2e 的
// [5.4] 会调它）。
//
// 这里只钉那条**真机踩过的写法**：现代 Chrome 的普通 CSSStyleRule 也有 cssRules
// （CSS Nesting，空 CSSRuleList 但对象 truthy），一旦写成"有 cssRules 就只递归、不再读
// r.style"，`:root{--color-*}` 就永远读不到，designTokens() 恒返回 [] —— 表现只是
// "色板空了"，极难定位。写回这种形状必须被挡住。
const inspectorSrc = readFileSync(join(__dirname, '../../..', 'artifacts/inspector.js'), 'utf8')
assert(
  !/if\s*\(\s*r\.cssRules\s*\)\s*\{[^}]*walk\(\s*r\.cssRules\s*\)[^}]*continue/.test(inspectorSrc),
  'token 扫描不能"有 cssRules 就 continue"（CSSStyleRule 也有 cssRules）',
)
assert(/collectDecl\(\s*r\.style\s*\)/.test(inspectorSrc), '每条规则自己的 r.style 必须被读（collectDecl(r.style)）')
assert(/r\.cssRules\s*&&\s*r\.cssRules\.length/.test(inspectorSrc), '递归只在 cssRules 非空时发生（分组/嵌套规则）')
assert(/selfTest:\s*designTokensSelfTest/.test(inspectorSrc), '自检入口必须挂在 __HAI_INSPECTOR__ 上（e2e 用它钉引擎行为）')

console.log(`\n✅ ${pass} 条断言通过\n`)
