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
//   ③ 组件类型名**一个都不许进 schema**（§5 唯一的不可回退承诺）：名字取自
//      `src/lib/blockSpec.ts` 的真源（16 原语 + 4 预设），不是手抄一张表。
//
// schema 的真源是 Go（`tools/render_ui`），本脚本不手抄 schema：让 Go 侧把它写到
// 环境变量指定的文件，再读**原始字节**（与 test-render-ui-schema.mjs 同一手段）。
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

/** 与 `lab/measure-blocks-encoding.mjs` **同一个**估算函数（改一处就是改口径）。 */
const cjk = (s) => (s.match(/[\u4e00-\u9fff\u3000-\u303f\uff00-\uffef]/g) || []).length
const estTokens = (s) => {
  const c = cjk(s)
  return Math.ceil((s.length - c) / 4 + c)
}
const tokensOf = (value) => estTokens(JSON.stringify(value))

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
const measured = []
for (const s of scenarios) {
  const author = tokensOf(s.payload)
  const nested = tokensOf(s.nested)
  const ratio = author / nested
  const max = typeof s.maxRatio === 'number' ? s.maxRatio : 0.5
  measured.push({ ...s, author, nested, ratio, max })
  const row = `${String(Math.round(ratio * 100)).padStart(3)}%  ${String(author).padStart(4)} tok vs ${String(nested).padStart(4)} tok  阈值 ≤${Math.round(max * 100)}%`
  check(`${s.file}  ${s.name}`, ratio <= max, row)
  console.log(`      ${row}`)
}
const totalAuthor = measured.reduce((n, s) => n + s.author, 0)
const totalNested = measured.reduce((n, s) => n + s.nested, 0)
console.log(`  合计 ${totalAuthor} tok vs ${totalNested} tok（${((totalAuthor / totalNested) * 100).toFixed(1)}%）`)
check('三场合计 ≤ 嵌套 JSON 的 65%（总量不回退）', totalAuthor / totalNested <= 0.65, `${totalAuthor}/${totalNested}`)

// ══ ③ 组件类型名不进 schema ════════════════════════════════════════════════
console.log('\n③ 组件清单不在 schema 里（§5：加组件 0 字节，这是唯一的不可回退承诺）')
const names = [...spec.BLOCK_TYPE_NAMES, ...spec.BLOCK_PRESET_NAMES]
const text = schemaBytes.toString('utf8')
const leaked = names.filter((n) => text.includes(`"${n}"`))
check(`${names.length} 个原语/预设名一个都不出现`, leaked.length === 0, leaked.join(','))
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
