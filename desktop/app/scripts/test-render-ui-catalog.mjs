#!/usr/bin/env node
// `ui_catalog` 目录（tools/render_ui/catalog.json）的**单一真相**验收 + 全表 token 预算。
//
// 为什么要有它（docs/agentic-ui/40-blocks.md §5/§6）：
//   常驻只留 8 个名字，完整 28 个类型靠 `ui_catalog` 按需查。两个前提必须钉住，否则
//   「加组件 0 字节常驻」是句空话：
//     ① 目录与代码词表**完全相等**（多一个 = 模型会写一个不存在的类型；少一个 = 它永远
//        不知道那个类型存在）。这是本脚本的第一条断言，也是唯一一条不可能靠人工 review 守住的。
//     ② 全表 ≤600 token（工具结果不是提示词；但一次查完比分 5 次查便宜，所以给它一个上限）。
//
// 四条断言：
//   ① 名字集合：catalog.json vs blockSpec.ts 的 24 原语 + 4 预设 vs registry 的 24 条 —— 三者对齐；
//   ② 每条都有 when/whenNot/required（模型靠 when 选类型，不靠 desc）；
//   ②-b 每条 required **逐条等于** blockSpec.ts 的 props 声明（口径 = Go 的 requiredOf）；
//   ③ desc ≤60 字符（全表 28 行 = 28 句，超了就是一次工具调用多付钱）；
//   ④ 全表渲染成工具结果 ≤600 token（口径 = lab/measure-blocks-encoding.mjs 的 est）。
//   ⑤ registry 的 description **就是**目录里的 desc（不许两套：S4 前这里有 24 句手写描述）。
//
// 全表的**字节**由 Go 写（`TestWriteCatalogSnapshot`），本脚本只读：目录渲染只有 Go 一个实现，
// JS 里再写一遍 = 第二个真相（与 schema 快照同一手段）。
//
// 用法：cd desktop/app && node scripts/test-render-ui-catalog.mjs
// 退出码：0 全绿 / 1 断言失败 / 2 前置缺失（go / 仓库根 / 目录文件）
import { build } from 'esbuild'
import { existsSync, mkdtempSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { spawnSync } from 'node:child_process'
import { createRequire } from 'node:module'
import { est } from '../lab/measure-blocks-encoding.mjs'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const ROOT = join(__dirname, '..', '..', '..') // desktop/app/scripts → 仓库根
const CATALOG_PATH = join(ROOT, 'tools', 'render_ui', 'catalog.json')
const RESIDENT_DESC_MAX = 600 // 全表 token 上限（见文件头 ④）
const require = createRequire(import.meta.url)

if (!existsSync(join(ROOT, 'tools', 'render_ui'))) {
  console.error(`找不到 Go 真源：${join(ROOT, 'tools', 'render_ui')}`)
  process.exit(2)
}
if (!existsSync(CATALOG_PATH)) {
  console.error(`找不到目录：${CATALOG_PATH}`)
  process.exit(2)
}

let failed = 0
const check = (label, cond, detail = '') => {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    failed++
    console.error(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

// ── 目录（唯一真相）────────────────────────────────────────────────────────
const catalog = JSON.parse(readFileSync(CATALOG_PATH, 'utf8'))
const entries = Array.isArray(catalog.types) ? catalog.types : []
const catalogNames = entries.map((e) => e.name)

// ── TS 词表 + registry（esbuild 打成 cjs 再读；不手抄）──────────────────────
const dir = mkdtempSync(join(tmpdir(), 'render-ui-catalog-'))
const specOut = join(dir, 'blockSpec.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/blockSpec.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: specOut,
  logLevel: 'silent',
})
const spec = require(specOut)

// registry 只要「有哪些类型 + description」；它的渲染依赖（markdown/katex）用与
// test-block-spec 相同的 two 个 loader/外置选项打包（不然 node 侧打不动 CSS/字体）。
const regOut = join(dir, 'registry.cjs')
await build({
  entryPoints: [join(__dirname, '../src/components/blocks/registry.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: regOut,
  logLevel: 'silent',
  loader: { '.css': 'empty' },
  external: ['shiki', 'mermaid'],
})
const registry = require(regOut).BLOCK_REGISTRY

// ══ ① 名字集合：三份对齐 ═══════════════════════════════════════════════════
console.log('\n① 名字集合（catalog.json ⇄ blockSpec.ts ⇄ registry.ts）')
const specNames = [...spec.BLOCK_TYPE_NAMES, ...spec.BLOCK_PRESET_NAMES]
const registryNames = [...registry.keys()]
const same = (a, b) => [...a].sort().join(',') === [...b].sort().join(',')
check(`目录 ${catalogNames.length} 条 = 24 原语 + 4 预设（blockSpec 的 ${specNames.length} 个）`, same(catalogNames, specNames),
  `只在目录：${catalogNames.filter((n) => !specNames.includes(n))}；只在词表：${specNames.filter((n) => !catalogNames.includes(n))}`)
check(`目录里的原语 = registry 的 ${registryNames.length} 条（预设不在 registry：它们展开成原语）`,
  same(catalogNames.filter((n) => !spec.BLOCK_PRESET_NAMES.includes(n)), registryNames),
  `只在目录：${catalogNames.filter((n) => !registryNames.includes(n) && !spec.BLOCK_PRESET_NAMES.includes(n))}；只在 registry：${registryNames.filter((n) => !catalogNames.includes(n))}`)
check('名字不重复', new Set(catalogNames).size === catalogNames.length)
const groups = new Set(entries.map((e) => e.group))
check(`group 只用 ${catalog.groups.join('|')}`, [...groups].every((g) => catalog.groups.includes(g)), [...groups].join(','))

// ══ ② 每条都有 when/whenNot/required ══════════════════════════════════════
console.log('\n② 每条都有 when / whenNot / required（模型靠 when 选类型）')
for (const e of entries) {
  check(
    `${e.name}: when/whenNot/required`,
    typeof e.when === 'string' && e.when.trim() && typeof e.whenNot === 'string' && e.whenNot.trim() && Array.isArray(e.required),
    JSON.stringify({ when: e.when, whenNot: e.whenNot, required: e.required }),
  )
}

// ══ ②-b required 必须等于代码 props 声明里的 required 位 ════════════════════
// 口径与 Go 的 `TestCatalogEntriesComplete`（catalog_test.go 的 `requiredOf`）**同一条**：
// 预设先查预设表、再查原语表，按 props 的声明顺序取 `required` 的那些名字，顺序也要一致。
// 为什么非要这条（2026-12 实测）：把 `Image.required` 改成 `[]` 时 Go 红、TS 全绿 ——
// 目录的 required 只在 Go 侧被校验，TS 侧只断言过 `Array.isArray`，两端的闸门就缺了一半。
console.log('\n②-b required = blockSpec.ts 的 props 声明（与 Go 的 requiredOf 同一口径）')
const requiredOf = (name) => {
  const def = spec.blockPreset(name) ?? spec.blockTypeDef(name)
  if (!def) return null
  return def.props.filter((p) => p.required).map((p) => p.name)
}
for (const e of entries) {
  const code = requiredOf(e.name)
  if (!code) {
    check(`${e.name}: blockSpec.ts 里有声明`, false, `目录有 ${e.name}，代码没有（① 已红，这里给出处）`)
    continue
  }
  check(
    `${e.name}: required = [${code.join(', ')}]`,
    JSON.stringify(e.required) === JSON.stringify(code),
    `目录 ${JSON.stringify(e.required)}，代码 ${JSON.stringify(code)}`,
  )
}

console.log('\n③ desc ≤60 字符（全表 28 行 = 28 句，每句都要能扫）')
const longest = entries.map((e) => ({ name: e.name, n: [...e.desc].length })).sort((a, b) => b.n - a.n)[0]
check(`最长一条 ${longest.name} = ${longest.n} 字符`, longest.n <= 60, String(longest.n))

// ══ ④ 全表 ≤600 token（Go 渲染、JS 只读字节）═══════════════════════════════
console.log('\n④ 全表渲染成工具结果 ≤600 token（口径：ASCII/4 + CJK×1）')
const snapOut = join(dir, 'catalog.json')
const run = spawnSync('go', ['test', './tools/render_ui/', '-run', 'TestWriteCatalogSnapshot', '-count=1'], {
  cwd: ROOT,
  env: { ...process.env, RENDER_UI_CATALOG_OUT: snapOut },
  encoding: 'utf8',
})
if (run.status !== 0 || !existsSync(snapOut)) {
  console.error('[test-render-ui-catalog] 取不到目录渲染真源（go test 失败）：')
  console.error(run.stdout || '')
  console.error(run.stderr || '')
  process.exit(2)
}
const snap = JSON.parse(readFileSync(snapOut, 'utf8'))
const fullTokens = est(snap.full)
check(`全表 ${[...snap.full].length} 字符 / ${fullTokens} token ≤ ${RESIDENT_DESC_MAX}`, fullTokens <= RESIDENT_DESC_MAX, String(fullTokens))
for (const g of catalog.groups) {
  const text = snap.groups[g] ?? ''
  console.log(`      group=${g.padEnd(8)} ${est(text).toString().padStart(3)} token`)
}
const perType = snap.names.map((n) => est(snap.details[n]))
const maxType = Math.max(...perType)
console.log(`      单类型 ${snap.names.length} 条：${Math.min(...perType)}–${maxType} token（按需查一次）`)
check('单类型详情都含 签名 / 子节点 / when / whenNot / 例', snap.names.every((n) => {
  const d = snap.details[n]
  return d.includes('签名: ') && d.includes('子节点: ') && d.includes('when: ') && d.includes('whenNot: ') && d.includes('例: ')
}), snap.names.filter((n) => !snap.details[n].includes('例: ')).join(','))
check('预设都给出展开深度（too_deep 的自纠依据）', spec.BLOCK_PRESET_NAMES.every((n) => /展开: .*（深 \d+/.test(snap.details[n])),
  spec.BLOCK_PRESET_NAMES.filter((n) => !/展开: /.test(snap.details[n])).join(','))

// ══ ⑤ registry 的 description 就是目录里的 desc（不许两套）════════════════
console.log('\n⑤ registry.description = 目录 desc（S4：删掉 registry 里 24 句手写描述）')
const descMismatch = [...registry.values()].filter((e) => e.description !== entries.find((c) => c.name === e.type)?.desc)
check(`registry ${registryNames.length} 条的 description 全部来自 catalog.json`, descMismatch.length === 0,
  descMismatch.map((e) => e.type).join(','))
check('没有空描述（空描述 = 目录缺了这一条）', [...registry.values()].every((e) => e.description.trim()))

console.log(
  `\n[test-render-ui-catalog] ${entries.length} 个类型 / 全表 ${fullTokens} token / ` +
    `最长 desc ${longest.n} 字符 / registry ${registryNames.length} 条`,
)
if (failed) {
  console.error(`\n[test-render-ui-catalog] ${failed} 条失败`)
  process.exit(1)
}
console.log('[test-render-ui-catalog] 全部通过')
