#!/usr/bin/env node
// render_ui 工具 schema 的**字节快照** + 「组件清单不在 schema 里」的守护测试。
//
// 为什么必须钉住（docs/agentic-ui/40-blocks.md §5）：
//   `tools` 是缓存前缀的第一段。schema 一变，**所有会话**的全量前缀缓存立刻失效一次。
//   所以：加组件/改 props/加预设 → 改 registry 与 blockSpec.ts 就够了，schema 一个字节都不该动。
//   本脚本是这个承诺的棘轮：schema 字节的 sha256 写在 SNAPSHOT 里，动了就红。
//
// 第二条断言（真正容易被"顺手优化"破坏的那条）：`blocks.items` 必须是**空对象**、blocks 上
// 不能有 enum/oneOf/anyOf/$ref。有人为了编辑器自动补全把类型名写进 schema 时，这里先红 ——
// 那种改动的代价是每加一个组件毁一次全量前缀缓存，而收益只是补全。
// 名字的判定见 `_block-schema-names.mjs`：parameters 的字符串值里出现名字即红；description
// 只许出现常驻 8 名（8 名常驻是 §6 的设计，禁的是 enum —— W15-S1）。
//
// 取 schema 的方式：Go 是唯一真源（`tools/render_ui` 的 NewTool().Parameters()），所以让 Go
// 侧的一个测试把 schema 写到环境变量指定的文件，本脚本读**原始字节**再算 hash。
// 不用「手抄一份 schema 到 JS」—— 手抄的那份迟早和真源不一致，快照就成了摆设。
//
// 用法：cd desktop/app && npm run test:render-ui-schema
//      有意的改动后：`npm run test:render-ui-schema -- --print` 打印新 hash 再回填 SNAPSHOT。
// 退出码：0 全绿 / 1 断言失败 / 2 前置（go 工具链/仓库根）缺失
import { createHash } from 'node:crypto'
import { existsSync, mkdtempSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { spawnSync } from 'node:child_process'
import { createRequire } from 'node:module'
import { build } from 'esbuild'
import { NAMES_RULE, RESIDENT_NAMES, namesInText, namesInValues } from './_block-schema-names.mjs'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const ROOT = join(__dirname, '..', '..', '..') // desktop/app/scripts → 仓库根
const PRINT = process.argv.includes('--print')
const require = createRequire(import.meta.url)

// schema 的字节 sha256（name + description + parameters 的规范化 JSON）。
// 改动这里 = 承认「全量前缀缓存失效一次」；附上一句为什么（而不是悄悄回填）。
//
// 2026-12 · S2：常驻 8 名从 S1 的 9 个原语换成 S2 的「预设 + 吃数据的叶子」
// （KpiCard/LogTable/Compare/Card/Row/Table/Text/Progress），整条 schema 649→639 字节。
// 2026-12 · S3：常驻 8 名 = KpiCard LogTable Compare **Card Table Text Button Input**
//（Row/Progress 让位）。理由：S3 起积木能点了，而「能点」只有在常驻里看得见才会被用 ——
// 模型不知道有 Button，就永远画一张只能看的卡；Row/Progress 是布局与修饰，预设已覆盖
// 常见形态，catalog（S4）里查得到。**两条都是一次性的前缀缓存失效，值这个价**：常驻里
// 给出的是模型最常需要的入口，而不是 24 个名字（那会让每轮都多付钱，且 §5 作废）。
// 旧值 b4d9b90aed48ee107dfb9c91b582c42584465854bbf226807e4a0b78d7ba9c42（639 B）。
const SNAPSHOT = '5ee402df56f1ae9f0205c25391b824b30d58366714ca2b434b3c03a075416194'

if (!existsSync(join(ROOT, 'tools', 'render_ui'))) {
  console.error(`找不到 Go 真源：${join(ROOT, 'tools', 'render_ui')}`)
  process.exit(2)
}

const dir = mkdtempSync(join(tmpdir(), 'render-ui-schema-'))
const out = join(dir, 'schema.json')
const run = spawnSync('go', ['test', './tools/render_ui/', '-run', 'TestWriteSchemaSnapshot', '-count=1'], {
  cwd: ROOT,
  env: { ...process.env, RENDER_UI_SCHEMA_OUT: out },
  encoding: 'utf8',
})
if (run.status !== 0) {
  console.error('[test-render-ui-schema] go test 失败（schema 真源取不到）：')
  console.error(run.stdout || '')
  console.error(run.stderr || '')
  process.exit(2)
}
if (!existsSync(out)) {
  console.error('[test-render-ui-schema] Go 侧没有写出 schema（TestWriteSchemaSnapshot 没跑到？）')
  process.exit(2)
}

const bytes = readFileSync(out) // **原始字节**：不重新序列化（重排一次快照就失真了）
const sha = createHash('sha256').update(bytes).digest('hex')
const schema = JSON.parse(bytes.toString('utf8'))

let failed = 0
const check = (label, cond, detail = '') => {
  if (cond) console.log(`  ✅ ${label}`)
  else {
    failed++
    console.error(`  ❌ ${label}${detail ? ` —— ${detail}` : ''}`)
  }
}

const params = schema.parameters
const props = params?.properties ?? {}

console.log('\nrender_ui schema（真源：go test ./tools/render_ui/）')
console.log(`  sha256 = ${sha}`)
console.log(`  ${bytes.length} bytes · tools 段的第一段`)

check('sha256 快照与仓库里的一致（改 schema = 全量前缀缓存失效，必须显式承认）', sha === SNAPSHOT, `期望 ${SNAPSHOT}，实际 ${sha}`)
check('参数只有 version + blocks 两个字段', Object.keys(props).sort().join(',') === 'blocks,version', Object.keys(props).join(','))
check('blocks.items 是空对象（any）—— 组件清单不进 schema', JSON.stringify(props.blocks?.items) === '{}', JSON.stringify(props.blocks?.items))
check('blocks 上没有 enum/oneOf/anyOf/$ref', !['enum', 'oneOf', 'anyOf', '$ref'].some((k) => k in (props.blocks ?? {})), Object.keys(props.blocks ?? {}).join(','))
check('version.enum 是 [1]', JSON.stringify(props.version?.enum) === '[1]', JSON.stringify(props.version?.enum))
// 名字**从真源取**（W15-S7）：`src/lib/blockSpec.ts` 用 esbuild 打成 cjs 再读词表，
// 不再手抄一张 TYPE_NAMES —— 手抄的表迟早与真源不一致，而这条断言的全部价值就是「全都在」。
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
const TYPE_NAMES = [...spec.BLOCK_TYPE_NAMES, ...spec.BLOCK_PRESET_NAMES]

// 断言的口径（W15-S1，与 budget 脚本共用 `_block-schema-names.mjs`）：
//   ① parameters 的**字符串值**里出现组件名即红 —— 机器读的那半，出现名字只可能是
//      enum/oneOf/示例，那就是 §5 禁止的「组件清单进 schema」；
//   ② description 只许出现**常驻 8 名**（§6 的设计），其余名字出现即红 —— 禁的是把完整
//      词表抄进提示词。旧断言只查带引号的 `"Name"`，而 description 里的 8 个名字本来
//      就不带引号：一条看起来查得很宽、实际只查引号的断言。
const inParams = namesInValues(schema.parameters, TYPE_NAMES)
check(`parameters 的字符串值里不出现任何组件名（${TYPE_NAMES.length} 个原语/预设）—— ${NAMES_RULE}`, inParams.length === 0, inParams.join(','))
const inDesc = namesInText(schema.description, TYPE_NAMES)
const notResident = inDesc.filter((n) => !RESIDENT_NAMES.includes(n))
check(
  `description 只提常驻 ${RESIDENT_NAMES.length} 名，其余 ${TYPE_NAMES.length - RESIDENT_NAMES.length} 个名字一个都不出现`,
  notResident.length === 0,
  notResident.join(','),
)
check(`常驻 ${RESIDENT_NAMES.length} 名确实写在 description 里`, RESIDENT_NAMES.every((n) => inDesc.includes(n)), RESIDENT_NAMES.filter((n) => !inDesc.includes(n)).join(','))
check('description 是静态的（不含计数/会话/当前组件等按请求变化的内容）', typeof schema.description === 'string' && schema.description.length <= 220, `len=${schema.description?.length}`)

if (PRINT) console.log(`\n[test-render-ui-schema] --print：SNAPSHOT = '${sha}'`)

if (failed) {
  console.error(`\n[test-render-ui-schema] ${failed} 条失败`)
  process.exit(1)
}
console.log('\n[test-render-ui-schema] 全部通过')
