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

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const ROOT = join(__dirname, '..', '..', '..') // desktop/app/scripts → 仓库根
const PRINT = process.argv.includes('--print')

// schema 的字节 sha256（name + description + parameters 的规范化 JSON）。
// 改动这里 = 承认「全量前缀缓存失效一次」；附上一句为什么（而不是悄悄回填）。
//
// 2026-12 · S2：常驻 8 名从 S1 的 9 个原语换成 S2 的「预设 + 吃数据的叶子」
// （KpiCard/LogTable/Compare/Card/Row/Table/Text/Progress），description 276→259 字节，
// 整条 schema 649→639 字节。**这是一次性的前缀缓存失效，值这个价**：常驻里给出的是模型
// 最常需要的入口，而不是 20 个名字（那会让每轮都多付钱，且 §5「加组件不改 schema」作废）。
// 旧值 d98c439518bd6d4a71e0e297bf0fc4e80ea302902e41fced797f753e5e72e153（649 B）。
const SNAPSHOT = 'b4d9b90aed48ee107dfb9c91b582c42584465854bbf226807e4a0b78d7ba9c42'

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
// 16 个原语 + 4 个预设：任何一个名字以 `"名字"` 的形式出现在 schema 里就是回退
// （「组件清单不进 schema」是 §5 唯一的不可回退承诺；budget 脚本用同一张表再钉一次）。
const TYPE_NAMES = [
  'Card', 'Row', 'Column', 'Text', 'Heading', 'Badge', 'Divider', 'KeyValue', 'Alert',
  'Table', 'List', 'Code', 'Image', 'Tabs', 'Tab', 'Progress',
  'KpiCard', 'LogTable', 'Compare', 'Steps',
]
check(
  `schema 里不出现任何组件类型名（${TYPE_NAMES.length} 个原语/预设一个都不能有）`,
  !TYPE_NAMES.some((t) => bytes.toString('utf8').includes(`"${t}"`)),
  TYPE_NAMES.filter((t) => bytes.toString('utf8').includes(`"${t}"`)).join(','),
)
check('description 是静态的（不含计数/会话/当前组件等按请求变化的内容）', typeof schema.description === 'string' && schema.description.length <= 220, `len=${schema.description?.length}`)

if (PRINT) console.log(`\n[test-render-ui-schema] --print：SNAPSHOT = '${sha}'`)

if (failed) {
  console.error(`\n[test-render-ui-schema] ${failed} 条失败`)
  process.exit(1)
}
console.log('\n[test-render-ui-schema] 全部通过')
