#!/usr/bin/env node
// 代码面（右栏编辑器 / 最终文件 / 终端尾巴）的底板契约。
//
// 2026-11 用户报障：「右侧侧边栏编辑文件的时候变黑了……又复现了」。
// 根因不是某个值写错，而是**令牌语义**被铺开了：
//   · --code-bg 在 runtime 皮肤里是「行内代码的暖色底纹」(rgba(232,112,20,.15))；
//   · 编辑器正文 / .fp-code / 终端尾巴是**大面积代码面**，必须用主题凹陷层
//     --code-block-bg（= --paper-3）。
// 把前者铺到后者上，亮色主题是一块橙板，深色主题叠成近黑的褐板 —— 两次都「看起来
// 像主题坏了」，但 CSS 单看每条都对。这条脚本守的是语义，不是某个色值：
//   ① 大面积代码面只许引用 --code-block-bg；
//   ② --code-block-bg 必须在 :root 有定义（不依赖 runtime 皮肤层加载顺序）；
//   ③ --code-bg 继续保持「行内代码」语义，别用改成不透明的办法掩盖问题；
//   ④ shiki 自带底色必须被抹平，语法色才落在我们的代码面上（代码主题只管配色）。
import { readFileSync } from 'fs'
import path from 'path'
import { fileURLToPath } from 'url'
import postcss from 'postcss'

const APP = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const indexRel = process.env.CODE_SURFACE_CSS || 'src/index.css'
const index = readFileSync(path.resolve(APP, indexRel), 'utf8')
const root = postcss.parse(index)

let bad = 0
const fail = (m) => { bad++; console.error(`❌ ${m}`) }
const ok = (m) => console.log(`  ✅ ${m}`)

// ① 大面积代码面 → --code-block-bg
const SURFACES = [
  '.editor-body',
  '.fp-code',
  '.fp-code .fp-ln',
  '.tool-row .tool-tail',
  '.htmlblock.source-mode .cb-body .shiki',
  '.q-preview',
]
const saw = new Set()
root.walkRules((rule) => {
  const selector = rule.selector.replace(/\s+/g, ' ').trim()
  if (!SURFACES.includes(selector)) return
  saw.add(selector)
  const bg = rule.nodes.find((n) => n.type === 'decl' && (n.prop === 'background' || n.prop === 'background-color'))
  if (!bg) return fail(`${selector}: 缺少 background 声明`)
  if (!bg.value.includes('--code-block-bg')) {
    fail(`${selector}: background=${bg.value} —— 大面积代码面必须用 --code-block-bg（--code-bg 是行内代码语义）`)
  }
})
for (const s of SURFACES) if (!saw.has(s)) fail(`找不到规则 ${s}（选择器被改名/删掉时这条契约要跟着更新）`)
if (saw.size === SURFACES.length) ok(`${SURFACES.length} 个代码面都引用 --code-block-bg`)

// ② :root 定义 --code-block-bg（允许值是 var(--paper-3)，不锁具体色值）
let defined = false
root.walkRules(':root', (rule) => {
  rule.walkDecls('--code-block-bg', (d) => { defined = d.value.trim() === 'var(--paper-3)' })
})
if (defined) ok(':root 的 --code-block-bg = var(--paper-3)')
else fail(':root 缺少 --code-block-bg: var(--paper-3)（离开 runtime 皮肤层就会退化成透明/无底色）')

// ③ 行内代码的 --code-bg 语义不能被「调暗」掩盖
const tokens = readFileSync(path.resolve(APP, 'src/runtime-tokens.css'), 'utf8')
if (/--code-bg:\s*var\(--rt-code-bg\)/.test(tokens)) ok('runtime 皮肤：--code-bg 仍指向行内代码底纹')
else fail('runtime-tokens.css: --code-bg 不再指向 --rt-code-bg（行内代码语义被改掉了）')

// ④ shiki 底色抹平：语法色落在代码面上
let flat = false
root.walkRules('.fp-code .shiki', (rule) => {
  rule.walkDecls('background', (d) => { if (d.important && d.value === 'transparent') flat = true })
})
if (flat) ok('.fp-code .shiki 的 shiki 底色被抹平（transparent !important）')
else fail('.fp-code .shiki 必须 background: transparent !important，否则代码主题自带色板会盖住主题代码面')

if (bad) {
  console.error(`\n代码面契约失败：${bad} 条`)
  process.exit(1)
}
console.log('\n代码面契约通过')
