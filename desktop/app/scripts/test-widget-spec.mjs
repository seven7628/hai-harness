#!/usr/bin/env node
// 组件规范 v1（lib/widgetSpec.ts）的验收脚本 —— 共享 fixture + 单测。
//
// 为什么要有这个脚本（docs/agentic-ui/10-protocol.md §9）：
//   载体 A（ask_user）与载体 B（```hai-ui）是同一套词表的两条入口，两套校验器漂移一次
//   就是「工具收了、组件渲染不了」。防漂移的唯一手段是**两边跑同一批文件**：
//     Go：go test ./tools/question -run WidgetFixtures   （W2，读 testdata/widgets/*.json）
//     TS：npm run test:widget-spec                       （本脚本）
//   任何一边放宽上限/改字段名，这里先红。
//
// 本脚本做两件事：
//   ① 逐条跑 `target:"component"` 的 fixture：accept/reject 必须与 expect 一致，
//      reject 若标了 `code` 还要与错误码一致（错误码是 Go 侧同一批字符串）。
//      `target:"tool"` 的 fixture 语义归 Go（ValidParams），这里只做结构检查 —— TS 侧
//      不去猜 Go 的接受规则，否则两边会为了"谁对"吵架。
//   ② 用 esbuild 把 widgetSpec-test.ts 打包成临时模块，再 `node --test` 跑纯单测
//      （fixture 覆盖不到的边界：id 派生稳定性、状态派生、编解码往返）。
//
// 用法：cd desktop/app && node scripts/test-widget-spec.mjs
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
const FIXTURE_DIR = join(__dirname, '..', '..', '..', 'testdata', 'widgets')
if (!existsSync(FIXTURE_DIR)) {
  console.error(`找不到 fixture 目录：${FIXTURE_DIR}`)
  process.exit(2)
}

const dir = mkdtempSync(join(tmpdir(), 'widget-spec-'))
const TARGETS = ['component', 'tool']
const EXPECTS = ['accept', 'reject']

// ── 打包被测模块（纯函数，无 React / 无 store → 直接 require 真实源码）────────────────
const libOut = join(dir, 'widgetSpec.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/widgetSpec.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: libOut,
  logLevel: 'silent',
})
const spec = require(libOut)

// ── ① 共享 fixture ────────────────────────────────────────────────────────────
console.log('\n共享 fixture：testdata/widgets/*.json（Go 侧读同一批文件）')

const files = readdirSync(FIXTURE_DIR)
  .filter((f) => f.endsWith('.json'))
  .sort()
const fixtures = files.map((f) => {
  const p = join(FIXTURE_DIR, f)
  try {
    return { file: f, ...JSON.parse(readFileSync(p, 'utf8')) }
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

/** fixture 自身的形状检查（W2 的 Go 结构体读同一批字段名，拼错一个就是静默跳过）。 */
function checkFixtureShape(f) {
  const where = f.file
  assert.ok(typeof f.name === 'string' && f.name.trim(), `${where}: name 必填`)
  assert.ok(TARGETS.includes(f.target), `${where}: target 必须是 ${TARGETS.join('|')}`)
  assert.ok(EXPECTS.includes(f.expect), `${where}: expect 必须是 ${EXPECTS.join('|')}`)
  assert.ok(typeof f.why === 'string' && f.why.trim(), `${where}: why 必填（一句话说明为什么）`)
  assert.ok(f.payload && typeof f.payload === 'object' && !Array.isArray(f.payload), `${where}: payload 必须是对象`)
  if (f.code !== undefined) {
    assert.ok(f.expect === 'reject', `${where}: code 只对 reject 有意义`)
    assert.ok(typeof f.code === 'string' && f.code.trim(), `${where}: code 必须是非空字符串`)
  }
  if (f.target === 'component') {
    // target:component 的 payload 就是一份 ComponentSpec（不含 v/id）
    assert.ok(!('v' in f.payload) && !('id' in f.payload), `${where}: component payload 不含 v/id（那是围栏信封）`)
  } else {
    // target:tool 的 payload 是 ask_user 的完整参数
    assert.ok(Array.isArray(f.payload.questions), `${where}: tool payload 必须有 questions 数组`)
    for (const [i, q] of f.payload.questions.entries()) {
      assert.ok(q && typeof q === 'object' && !Array.isArray(q), `${where}: questions[${i}] 必须是对象`)
      assert.ok(typeof q.question === 'string', `${where}: questions[${i}].question 必须是字符串`)
    }
  }
}

for (const f of fixtures) {
  try {
    checkFixtureShape(f)
    if (f.target !== 'component') {
      ok(`${f.file}  结构合法（语义由 Go 侧 ValidParams 断言：expect=${f.expect}）`)
      continue
    }
    const r = spec.validateComponent(f.payload)
    if (f.expect === 'accept') {
      assert.ok(r.ok, `应当接受，实际拒绝 ${r.code}: ${r.message}`)
      ok(`${f.file}  accept`)
    } else {
      assert.ok(!r.ok, '应当拒绝，实际通过')
      if (f.code) assert.equal(r.code, f.code, `错误码应为 ${f.code}，实际 ${r.code}`)
      ok(`${f.file}  reject → ${r.code}`)
    }
  } catch (e) {
    bad(`${f.file}  ${e.message}`)
  }
}

// 覆盖度下限（防止有人"顺手删一条"把防漂移能力削掉）
{
  const comp = fixtures.filter((f) => f.target === 'component')
  const accepts = comp.filter((f) => f.expect === 'accept')
  const rejects = comp.filter((f) => f.expect === 'reject')
  try {
    assert.ok(comp.length >= 12, `target:component 至少 12 条（现在 ${comp.length}）`)
    assert.ok(accepts.length >= 5, `至少 5 条合法（现在 ${accepts.length}）`)
    assert.ok(rejects.length >= 7, `至少 7 条非法（现在 ${rejects.length}）`)
    for (const [kind, label] of [
      ['choice', 'choice'],
      ['multi', 'multi'],
      ['confirm', 'confirm'],
      ['form', 'form'],
      ['text', 'text'],
    ]) {
      assert.ok(accepts.some((f) => f.payload.kind === kind), `五个合法 kind 都要有：缺 ${label}`)
    }
    ok(`覆盖度：${comp.length} 条 component（${accepts.length} accept / ${rejects.length} reject）+ ${fixtures.length - comp.length} 条 tool`)
  } catch (e) {
    bad(`覆盖度：${e.message}`)
  }
}

// ── ② 单测（fixture 覆盖不到的边界）────────────────────────────────────────────
console.log('\n单元测试：src/lib/widgetSpec-test.ts（node:test）')
const testOut = join(dir, 'widgetSpec-test.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/widgetSpec-test.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: testOut,
  logLevel: 'silent',
})
const run = spawnSync(process.execPath, ['--test', testOut], { stdio: 'inherit' })
const testsOk = run.status === 0

console.log(`\n[test-widget-spec] fixture 断言 ${pass} 组通过${failed ? `，${failed} 组失败` : ''}`)
if (failed || !testsOk) {
  console.error(`[test-widget-spec] 失败：fixture ${failed} 组，单测 exit=${run.status}`)
  process.exit(1)
}
console.log('[test-widget-spec] 全部通过')
