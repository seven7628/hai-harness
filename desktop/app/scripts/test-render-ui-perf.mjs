#!/usr/bin/env node
// `test:render-ui-perf` —— S5 的性能门槛（防回退）。
//
// 它不是一份重写过的测量：数字**只有一个来源** —— `lab/perf-blocks.mjs`（真 Chromium、
// 真产品组件、真皮肤）。本脚本只做两件事：跑它、比阈值。这样「文档里的数」与「门槛里的数」
// 永远是同一条命令跑出来的，不会出现「基线说是 33ms、门槛实际量的是另一段代码」。
//
// 四条断言（阈值理由见 docs/agentic-ui/40-blocks-baseline.md §S5）：
//   ① 40 节点挂载：中位数 ≤ 80ms、p95 ≤ 150ms
//      —— 本机实测中位数 33ms / p95 35ms 时定的 80/150（2.4× / 4.3× 余量）：CI 机器、
//      别的 macOS/Chrome 版本、后台编译都会让绝对值里浮，但 40 个节点的量级不会浮到 80ms
//      还叫「没变差」。再往上调就等于承认「这块可以慢一倍」。
//   ② 流式 200 次增量：块树重挂次数 = **0**（读者屏幕上那棵树不许被卸载重建）
//   ③ 主题切换：块树重挂次数 = **0**（切主题只该换颜色，不该换元素）
//   ④ 流式态 == 终态：闭合后的 `.blk-tree` 与直传整段 args 的 outerHTML 逐字节相同
//      （不同 = 闭合那一刻重挂/闪烁，也就是「跳一下」本身）
//
// 用法：cd desktop/app && npm run test:render-ui-perf
// 退出码：0 全绿 / 1 断言失败 / 2 前置不满足（Chrome/vite/端口 —— 见 lab/perf-blocks.mjs 的 2）
import { spawnSync } from 'node:child_process'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')

// 阈值（唯一出处；改这里必须同时改 baseline 文档的那张表与理由）
const MAX_MEDIAN_MS = 80
const MAX_P95_MS = 150
const MAX_STREAM_REMOUNTS = 0
const MAX_THEME_REMOUNTS = 0

const run = spawnSync(process.execPath, [path.join(APP, 'lab', 'perf-blocks.mjs'), '--json'], {
  cwd: APP,
  encoding: 'utf8',
  env: { ...process.env },
  maxBuffer: 32 * 1024 * 1024,
})
if (run.stderr) process.stderr.write(run.stderr)
if (run.status === 2) {
  console.error('\n[test:render-ui-perf] 前置未满足（exit 2）：Chrome / vite / 端口不可用。')
  console.error('  这是环境问题，不是性能回退：先按上面的提示装 Chrome，再重跑。')
  process.exit(2)
}
const line = String(run.stdout ?? '')
  .split('\n')
  .reverse()
  .find((l) => l.startsWith('__JSON__'))
if (!line) {
  console.error('[test:render-ui-perf] 探针没有输出读数（lab/perf-blocks.mjs 失败）—— 见上面的 stderr')
  if (run.stdout) console.error(run.stdout.slice(-4000))
  process.exit(run.status === 0 ? 1 : 2)
}
let out
try {
  out = JSON.parse(line.slice('__JSON__'.length))
} catch (e) {
  console.error('[test:render-ui-perf] 读数不是合法 JSON：', e.message)
  process.exit(1)
}

const fails = []
const check = (label, ok, detail) => {
  console.log(`  ${ok ? '✅' : '❌'} ${label}${detail ? ` —— ${detail}` : ''}`)
  if (!ok) fails.push(label)
}
const f = (v, d = 1) => Number(v).toFixed(d)

console.log(`\n测量：${out.url}（channel=${out.channel}）`)
console.log(`40 节点树：${out.tree.nodes} 节点 · ${out.tree.roots} 个顶层根 · ${out.tree.chars} 字符`)
console.log(`  挂载样本（ms）：${out.mount.samples.join(' ')}`)

console.log('\n① 40 节点挂载（挂载 → 两帧之后）')
check(
  `中位数 ≤ ${MAX_MEDIAN_MS}ms`,
  out.mount.median <= MAX_MEDIAN_MS,
  `实测 ${f(out.mount.median)}ms（${out.mount.n} 次，min ${f(out.mount.min)} / max ${f(out.mount.max)}）`,
)
check(`p95 ≤ ${MAX_P95_MS}ms`, out.mount.p95 <= MAX_P95_MS, `实测 ${f(out.mount.p95)}ms`)

console.log('\n② 流式 200 次增量（块树通道）')
check(
  `块重挂次数 = ${MAX_STREAM_REMOUNTS}`,
  out.streamBlocks.remounts <= MAX_STREAM_REMOUNTS,
  `实测 ${out.streamBlocks.remounts} 次（挂载 ${out.streamBlocks.mounts} 次 · 顶层 ${out.streamBlocks.roots} 个根）`,
)
check(
  '已完整的块先出现（首块 < 整块）',
  out.streamBlocks.firstAt != null && out.streamBlocks.allAt != null && out.streamBlocks.firstAt < out.streamBlocks.allAt,
  `首块 ${f(out.streamBlocks.firstAt)}ms / 整块 ${f(out.streamBlocks.allAt)}ms（总 ${f(out.streamBlocks.total)}ms）`,
)
check(
  '改造后比一次性出现更早（首块 < 对照组）',
  out.streamOneShot.firstAt != null && out.streamBlocks.firstAt != null && out.streamBlocks.firstAt < out.streamOneShot.firstAt,
  `partial ${f(out.streamBlocks.firstAt)}ms vs oneshot ${f(out.streamOneShot.firstAt)}ms`,
)
check(
  '每次更新 p95 ≤ 40ms（单帧预算内）',
  out.streamBlocks.perUpdate.p95 <= 40,
  `实测 ${f(out.streamBlocks.perUpdate.p95)}ms`,
)

console.log('\n③ 主题切换')
check(
  `块重挂次数 = ${MAX_THEME_REMOUNTS}`,
  out.theme.remounts <= MAX_THEME_REMOUNTS,
  `实测 ${out.theme.remounts} 次（${out.theme.switches} 次切换）`,
)
check('块树根节点 identity 保持', out.theme.identityHeld === true, `identityHeld=${out.theme.identityHeld}`)
check('主题真的切换了（卡面底色变了）', out.theme.bgChanged === true, out.theme.bgs.join(' → '))

console.log('\n④ 流式态 == 终态（闭合后与一次性解析逐字节相同）')
check('解析层 nodes 相等', out.parity.nodesEqual === true, `streamedLen=${out.parity.streamedLen}`)
check('渲染层 HTML 逐字节相等', out.parity.htmlEqual === true, `${out.parity.streamedLen}B vs ${out.parity.directLen}B`)
check('闭合后骨架已清', out.parity.streamingFlagCleared === true)

console.log('\n⑤ 窄容器（回归：既有断言的同一面）')
check('1200px：Row 不折（row）', out.narrow.wide === 'row', out.narrow.wide)
check('560px：Row 折列（column）', out.narrow.at560 === 'column', out.narrow.at560)
check('560px：KeyValue(grid) 折成 2 列', out.narrow.kvColsAt560 === 2, String(out.narrow.kvColsAt560))

if (out.errors?.length) {
  console.error('\n探针页报错：')
  for (const e of out.errors) console.error('  ' + e)
  fails.push('探针页报错')
}

if (fails.length) {
  console.error(`\n[test:render-ui-perf] ${fails.length} 条断言失败：${fails.join('；')}`)
  process.exit(1)
}
console.log('\n[test:render-ui-perf] 全部通过')
