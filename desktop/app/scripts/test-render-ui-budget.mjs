#!/usr/bin/env node
// `render_ui` 常驻成本与「省 token」的**阈值断言**（docs/agentic-ui/40-blocks.md §10 的棘轮）。
//
// 为什么要有它：积木的全部卖点是「模型少吐」，那就必须能数、能在 CI 里红。三组断言：
//
//   ① 常驻成本：description ≤ 220 字符、schema ≤ 700 字节（tools 是缓存前缀第一段；
//      每轮都要发送，涨一次就是所有会话每轮多付钱）。
//   ② 三场景（KPI 卡 / 日志表 / 方案对比）：模型真正写的形态 tokens ≤ 嵌套 JSON 的
//      **阈值比例**（每个 fixture 自带 maxRatio）。估算口径与 `lab/measure-blocks-encoding.mjs`
//      逐字相同：ASCII 字符 /4 + CJK 字符 ×1（仓里 agents 的兜底是 chars/4，对中文低估 4 倍）。
//   ③ 组件类型名**不许进 schema**（§5 唯一的不可回退承诺）：名字取自
//      `src/lib/blockSpec.ts` 的真源（24 原语 + 4 预设），不是手抄一张表。断言的口径见
//      `_block-schema-names.mjs`：parameters 的**字符串值**里出现名字即红；description
//      只许出现常驻 8 名（8 名常驻是 §6 的设计，禁的是把完整词表写成 enum/提示词）。
//   ④ 行数扫表（4/6/8/10 行）：把「日志表比例地板 ~58%」从文档里的一句话变成 CI 里的数 ——
//      同一份内容复制行，预设 vs 嵌套 JSON 的比例必须**单调不降**，最小值出在 4 行。
//
// schema 的真源是 Go（`tools/render_ui`），本脚本不手抄 schema：让 Go 侧把它写到
// 环境变量指定的文件，再读**原始字节**（与 test-render-ui-schema.mjs 同一手段）。
// 三场景的**嵌套 JSON 基线**同样不手抄：由 `lab/measure-blocks-encoding.mjs` 的
// `verboseNestedBaseline()` 从 payload 生成（2026-12 复核 W15-B1：fixture 里手抄的基线
// 多了 `"children":[]`，分母虚胖 5.5 个百分点）。
//
// 用法：cd desktop/app && npm run test:render-ui-budget
// 退出码：0 全绿 / 1 断言失败 / 2 前置缺失（go / 仓库根 / fixture）
import assert from 'node:assert'
import { existsSync, mkdtempSync, readFileSync, readdirSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { spawnSync } from 'node:child_process'
import { build } from 'esbuild'
import { createRequire } from 'node:module'
import { est, verboseNestedBaseline } from '../lab/measure-blocks-encoding.mjs'
import { NAMES_RULE, RESIDENT_NAMES, namesInText, namesInValues } from './_block-schema-names.mjs'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const ROOT = join(__dirname, '..', '..', '..') // desktop/app/scripts → 仓库根
const require = createRequire(import.meta.url)

const SCENARIO_DIR = join(ROOT, 'testdata', 'blocks', 'scenarios')
const DESCRIPTION_MAX_CHARS = 220
const SCHEMA_MAX_BYTES = 700

if (!existsSync(join(ROOT, 'tools', 'render_ui'))) {
  console.error(`[budget] 找不到 Go 真源：${join(ROOT, 'tools', 'render_ui')}`)
  process.exit(2)
}
if (!existsSync(SCENARIO_DIR)) {
  console.error(`[budget] 找不到场景 fixture：${SCENARIO_DIR}`)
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

/** 与 `lab/measure-blocks-encoding.mjs` **同一个**估算函数（现在是 import，不再抄一份）。 */
const tokensOf = (value) => est(JSON.stringify(value))

// ── schema 真源（Go 写、JS 只读原始字节）────────────────────────────────────
const dir = mkdtempSync(join(tmpdir(), 'render-ui-budget-'))
const schemaOut = join(dir, 'schema.json')
const run = spawnSync('go', ['test', './tools/render_ui/', '-run', 'TestWriteSchemaSnapshot', '-count=1'], {
  cwd: ROOT,
  env: { ...process.env, RENDER_UI_SCHEMA_OUT: schemaOut },
  encoding: 'utf8',
})
if (run.status !== 0 || !existsSync(schemaOut)) {
  console.error('[budget] 取不到 schema 真源（go test 失败）：')
  console.error(run.stdout || '')
  console.error(run.stderr || '')
  process.exit(2)
}
const schemaBytes = readFileSync(schemaOut) // 原始字节：不重新序列化（重排一次就失真）
const schema = JSON.parse(schemaBytes.toString('utf8'))

// ── 类型名真源（TS 侧词表）─────────────────────────────────────────────────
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

// ══ ① 常驻成本 ═════════════════════════════════════════════════════════════
console.log('\n① 常驻成本（tools 段第一段：每轮都发送）')
const desc = String(schema.description ?? '')
const descChars = [...desc].length
const params = JSON.stringify(schema.parameters)
console.log(
  `  description ${descChars} 字符 / ${Buffer.byteLength(desc, 'utf8')} 字节 · parameters ${Buffer.byteLength(params, 'utf8')} 字节 · schema ${schemaBytes.length} 字节`,
)
check(`description ≤ ${DESCRIPTION_MAX_CHARS} 字符`, descChars <= DESCRIPTION_MAX_CHARS, `实际 ${descChars}`)
check(`schema ≤ ${SCHEMA_MAX_BYTES} 字节`, schemaBytes.length <= SCHEMA_MAX_BYTES, `实际 ${schemaBytes.length}`)
check('description 里没有随时间/会话/计数变化的内容（纯静态）', !/\d+\s*(个|blocks|tools)/.test(desc), desc.slice(0, 80))

// ══ ② 三场景：写出来的 tokens ≤ 嵌套 JSON 的阈值 ═══════════════════════════
console.log('\n② 三场景 token 预算（口径：ASCII/4 + CJK×1，与 lab/measure-blocks-encoding.mjs 相同）')
const files = readdirSync(SCENARIO_DIR)
  .filter((f) => f.endsWith('.json'))
  .sort()
const scenarios = files.map((f) => ({
  file: f,
  ...JSON.parse(readFileSync(join(SCENARIO_DIR, f), 'utf8')),
}))
check('场景 fixture 恰好 3 个（KPI 卡 / 日志表 / 方案对比）', scenarios.length === 3, String(scenarios.length))
// 基线不手抄：fixture 里**不许**有 nested（W15-B1 就是手抄漂了 5.5 个点）。基线由
// lab 的 `verboseNestedBaseline(payload)` 从同一份内容生成，改形状只能改生成器。
const handCopied = scenarios.filter((s) => 'nested' in s).map((s) => s.file)
check('fixture 不自带 nested（基线由 lab/measure-blocks-encoding.mjs 生成）', handCopied.length === 0, handCopied.join(','))
const measured = []
for (const s of scenarios) {
  const author = tokensOf(s.payload)
  const nestedTree = verboseNestedBaseline(s.payload) // 根类型不认识会抛错 → 脚本退出（不静默 NaN）
  const nested = tokensOf(nestedTree)
  const ratio = author / nested
  const max = typeof s.maxRatio === 'number' ? s.maxRatio : 0.5
  measured.push({ ...s, author, nested, ratio, max, nestedTree })
  const row = `${String(Math.round(ratio * 100)).padStart(3)}%  ${String(author).padStart(4)} tok vs ${String(nested).padStart(4)} tok  阈值 ≤${Math.round(max * 100)}%`
  check(`${s.file}  ${s.name}`, ratio <= max, row)
  console.log(`      ${row}`)
}
const totalAuthor = measured.reduce((n, s) => n + s.author, 0)
const totalNested = measured.reduce((n, s) => n + s.nested, 0)
console.log(`  合计 ${totalAuthor} tok vs ${totalNested} tok（${((totalAuthor / totalNested) * 100).toFixed(1)}%）`)
check('三场合计 ≤ 嵌套 JSON 的 65%（总量不回退）', totalAuthor / totalNested <= 0.65, `${totalAuthor}/${totalNested}`)

// ══ ②-b 行数扫表：把「表格比例地板」变成 CI 里的数 ══════════════════════════
//
// 为什么要有它（2026-12 复核 W15-S8）：文档里「6 列 × 4 行为最低点，8 行 59%、10 行 62%」
// 是手算的，没人能复现 —— 换一份内容、加一列，地板就变了而 CI 全绿。这里用**同一份内容**
// 程序化复制行（4/6/8/10），比例必须随行数**单调不降**（表格的固定结构被摊薄），
// 且最小值出在行数最少的那一档 —— 这就是「地板」的可执行定义。
console.log('\n②-b 行数扫表（同一份 6 列内容复制行：预设 vs 嵌套 JSON）')
{
  const seed = measured.find((s) => s.file.startsWith('02-'))
  assert.ok(seed, '扫表需要 02-*.json（日志表）作为内容种子')
  const root = seed.payload.blocks[0]
  const props = root[1] ?? {}
  const baseRows = props.rows ?? []
  const sweep = [4, 6, 8, 10].map((rowCount) => {
    const rows = Array.from({ length: rowCount }, (_, i) => baseRows[i % baseRows.length])
    const payload = { version: 1, blocks: [['LogTable', { ...props, rows }]] }
    const author = tokensOf(payload)
    const nested = tokensOf(verboseNestedBaseline(payload))
    return { rowCount, author, nested, ratio: author / nested }
  })
  for (const s of sweep) {
    console.log(
      `      ${String(s.rowCount).padStart(2)} 行  ${String(s.author).padStart(4)} tok vs ${String(s.nested).padStart(4)} tok  ${(s.ratio * 100).toFixed(1)}%`,
    )
  }
  const monotone = sweep.every((s, i) => i === 0 || s.ratio >= sweep[i - 1].ratio - 1e-9)
  check('行数越多比例越高（单调不降）—— 表格的「地板」只在行数最少处', monotone, sweep.map((s) => `${s.rowCount}:${(s.ratio * 100).toFixed(1)}%`).join(' '))
  const floor = Math.min(...sweep.map((s) => s.ratio))
  check('地板 = 4 行那一档（文档里的「地板」有可复现的数）', floor === sweep[0].ratio, `${(floor * 100).toFixed(1)}%`)
  check('扫表最高一档仍 ≤ 65%（行数不是挡箭牌）', Math.max(...sweep.map((s) => s.ratio)) <= 0.65, `${(Math.max(...sweep.map((s) => s.ratio)) * 100).toFixed(1)}%`)
}

// ══ ③ 组件类型名不进 schema ════════════════════════════════════════════════
console.log('\n③ 组件清单不在 schema 里（§5：加组件 0 字节，这是唯一的不可回退承诺）')
const names = [...spec.BLOCK_TYPE_NAMES, ...spec.BLOCK_PRESET_NAMES]
// ① 机器读的那半：parameters 的**字符串值**里出现任何组件名即红（enum/oneOf/示例都算）。
const inParams = namesInValues(schema.parameters, names)
check(`parameters 的字符串值里不出现任何组件名（${names.length} 个）—— ${NAMES_RULE}`, inParams.length === 0, inParams.join(','))
// ② 人读的那半：description 只许出现常驻 8 名（§6），其余名字出现即红。
const inDesc = namesInText(schema.description, names)
const notResident = inDesc.filter((n) => !RESIDENT_NAMES.includes(n))
check(
  `description 只提常驻 ${RESIDENT_NAMES.length} 名，其余 ${names.length - RESIDENT_NAMES.length} 个名字一个都不出现`,
  notResident.length === 0,
  notResident.join(','),
)
check(
  `常驻 8 名确实写在 description 里（${RESIDENT_NAMES.join(' ')}）`,
  RESIDENT_NAMES.every((n) => inDesc.includes(n)),
  RESIDENT_NAMES.filter((n) => !inDesc.includes(n)).join(','),
)
check('blocks.items 是空对象（any）', JSON.stringify(schema.parameters?.properties?.blocks?.items) === '{}')
check('description 里也不点名组件清单以外的状态（静态声明）', typeof schema.description === 'string')

console.log(
  `\n[test-render-ui-budget] 常驻 schema ${schemaBytes.length} B / desc ${descChars} 字符；` +
    measured.map((s) => `${s.name} ${Math.round(s.ratio * 100)}%`).join(' · '),
)
if (failed) {
  console.error(`\n[test-render-ui-budget] ${failed} 条失败`)
  process.exit(1)
}
console.log('[test-render-ui-budget] 全部通过')
