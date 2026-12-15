#!/usr/bin/env node
// S5 性能探针：**先有数再优化**（docs/agentic-ui/40-blocks-baseline.md 的 S5 段就是它的输出）。
//
// 量的四件事（全部在真 Chromium 里、真产品代码上量，探针页见 lab/perf-blocks-probe/）：
//   ① 40 节点挂载：Card[Row[KeyValue,Alert]] + 12 个根层 Row —— 1 + 13 + 26 = 40 个节点，
//      从 `root.render()` 到**两帧之后**（React 提交 + 布局 + 绘制调度），20 次中位数 + p95。
//   ② 流式 200 次增量：
//        · 块树通道（`render_ui` 的 args 文本）：同一个 RenderUiPanel 实例逐次增长
//          → 块重挂次数（`data-block-tree-id` + MutationObserver）、总耗时、每次更新 p95、
//            首块出现时间 vs 整块出现时间；
//        · 对照组 oneshot（= 改造前的形态：文本没有成为完整 JSON 之前不交给面板）；
//        · `hai-ui` 围栏通道（协议 §4 载体 B）：同一个 Markdown 实例逐次增长
//          → 组件重挂次数、总耗时、p95、骨架 → 组件的出现时间。
//   ③ 主题切换：切 `data-theme` 前后块树根节点的 identity 是否保持（应为 0 次重挂）。
//   ④ 窄容器：560px 下 Row 折列、420px 仍折（既有断言的回归面）。
//
// 用法：
//   node lab/perf-blocks.mjs            人读（表格）
//   node lab/perf-blocks.mjs --json     机读（最后一行 `__JSON__{…}`，给 test:render-ui-perf 用）
// 退出码：0 量完了；1 测量本身失败（页面报错/断言不成立）；2 前置不满足（端口/编译/Chrome）。
//
// 为什么用 freePort 而不是写死端口：同一条链里可能有别的探针/开发者自己的 dev 实例，
// 撞上端口时 vite 会带 strictPort 直接退出，而探针会连上**别人的**页面 —— 那时的读数
// 既不是这个 worktree 的、也不是这段代码的（e2e/_serve.mjs 的文件头有完整复盘）。
import { spawn } from 'node:child_process'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { Browser } from './lib/browser.mjs'
import { padEnd, padStart, fixed } from './lib/fmt.mjs'
import { freePort, waitProbePage, ProbePrecondition } from '../e2e/_serve.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP = path.resolve(__dirname, '..')
const JSON_OUT = process.argv.includes('--json')
// 真 Chrome（读者机器上的那一个）：要量的是真机皮肤下的排版与绘制，不是 playwright 的 headless shell。
const CHANNEL = process.env.LAB_CHANNEL || 'chrome'
const PORT = await freePort()
const PROBE_URL = `http://localhost:${PORT}/lab/perf-blocks-probe/index.html`
const PROBE_MARKER = '<title>perf blocks probe</title>'
/** 20 次计时前的热身次数：首帧含模块求值/JIT/字体，算进去就成了「仪器启动成本」。 */
const WARMUP = Number(process.env.PERF_WARMUP ?? 2)
const REPS = Number(process.env.PERF_REPS ?? 20)
const STEPS = Number(process.env.PERF_STEPS ?? 200)

// ── 表格（按显示宽度补齐：中文表头占两列，String.padEnd 会让整张表错位） ──
const COL = (label, width, right = false) => ({ label, width, right })
const printTable = (cols, rows) => {
  const line = (cells) =>
    cells
      .map((c, i) => (cols[i].right ? padStart(c, cols[i].width) : padEnd(c, cols[i].width)))
      .join('  ')
      .trimEnd()
  console.log(line(cols.map((c) => c.label)))
  console.log(cols.map((c) => '─'.repeat(c.width)).join('  '))
  for (const r of rows) console.log(line(r))
}
const num = (v, d = 1) => fixed(v, d)

let server
let browser
try {
  // ── vite（真 product 代码，不 esbuild 单文件：CSS/字体/container query 都要真的走一遍） ──
  server = spawn(
    'node',
    [path.join(APP, 'node_modules', 'vite', 'bin', 'vite.js'), '--port', String(PORT), '--strictPort'],
    { cwd: APP, stdio: 'pipe', env: { ...process.env, VITE_PORT: String(PORT) } },
  )
  let viteErr = ''
  server.stderr.on('data', (d) => {
    viteErr += String(d)
    if (!/ready in|Local:/.test(String(d))) process.stderr.write(d)
  })
  await waitProbePage(PROBE_URL, { marker: PROBE_MARKER, probe: 'lab/perf-blocks', child: server })

  try {
    browser = await Browser.launch({ width: 1440, height: 1000, channel: CHANNEL })
  } catch (e) {
    throw new ProbePrecondition(
      `无法启动 Chrome（channel:'${CHANNEL}'）—— 装 Chrome，或 LAB_CHANNEL=chromium node lab/perf-blocks.mjs：${e?.message ?? e}`,
    )
  }
  const page = await browser.newPage({ width: 1440, height: 1000 })
  const pageErrors = []
  page.on('pageerror', (e) => pageErrors.push('pageerror: ' + e.message))
  page.on('console', (m) => {
    const t = m.text()
    if (m.type() === 'error' && !/ERR_NAME_NOT_RESOLVED|Failed to load resource|DevTools/.test(t)) pageErrors.push(t.slice(0, 240))
  })
  await page.goto(PROBE_URL, { waitUntil: 'domcontentloaded' })
  await page.waitForFunction(() => Boolean(window.__perf?.ready), null, { timeout: 30_000 })
  const P = (fn, arg) => page.evaluate(fn, arg)

  const tree = await P(() => window.__perf.tree)
  const out = { url: PROBE_URL, channel: CHANNEL, tree, errors: pageErrors }

  // ── ① 40 节点挂载 ──────────────────────────────────────────────────────
  if (WARMUP > 0) await P((n) => window.__perf.mount40(n), WARMUP)
  out.mount = await P((n) => window.__perf.mount40(n), REPS)

  // ── ② 流式 200 次增量 ──────────────────────────────────────────────────
  out.streamBlocks = await P((o) => window.__perf.streamBlocks(o), { steps: STEPS, mode: 'partial' })
  out.streamOneShot = await P((o) => window.__perf.streamBlocks(o), { steps: STEPS, mode: 'oneshot' })
  out.streamFence = await P((o) => window.__perf.streamFence(o), { steps: STEPS })
  // 流式态 == 终态（解析层 + 渲染层逐字节）—— 这条是「不许闪烁」的判据，测试脚本也读它。
  out.parity = await P(() => window.__perf.parity())

  // ── ③ 主题切换 ─────────────────────────────────────────────────────────
  await P(() => window.__perf.mountThemeTree())
  out.theme = await P(() => window.__perf.themeSwitch(4))

  // ── ④ 窄容器 ───────────────────────────────────────────────────────────
  out.narrow = await P(() => window.__perf.narrow())

  if (pageErrors.length) throw new Error(`探针页有报错（读数不可信）：\n  ${pageErrors.join('\n  ')}`)

  if (JSON_OUT) {
    console.log('__JSON__' + JSON.stringify(out))
  } else {
    console.log(`\n探针：${PROBE_URL}（channel=${CHANNEL}）`)
    console.log(`树：${tree.nodes} 节点 · ${tree.roots} 个顶层根 · ${tree.chars} 字符 · 类型 ${tree.types.join('/')}`)

    console.log(`\n① 40 节点挂载（${out.mount.n} 次，热身 ${WARMUP} 次不计）—— 挂载 → 两帧之后`)
    printTable(
      [COL('中位数', 10, true), COL('p95', 10, true), COL('min', 8, true), COL('max', 8, true), COL('均值', 8, true)],
      [[num(out.mount.median) + ' ms', num(out.mount.p95) + ' ms', num(out.mount.min) + ' ms', num(out.mount.max) + ' ms', num(out.mount.mean) + ' ms']],
    )

    console.log(`\n② 流式 ${STEPS} 次增量（块树通道 = render_ui 的 args 文本，同一个面板实例）`)
    printTable(
      [
        COL('通道', 26),
        COL('总耗时', 11, true),
        COL('更新 p95', 11, true),
        COL('首块', 11, true),
        COL('整块', 11, true),
        COL('挂载', 6, true),
        COL('重挂', 6, true),
      ],
      [
        ['partial（本次改造）', num(out.streamBlocks.total) + ' ms', num(out.streamBlocks.perUpdate.p95) + ' ms', out.streamBlocks.firstAt == null ? '—' : num(out.streamBlocks.firstAt) + ' ms', out.streamBlocks.allAt == null ? '—' : num(out.streamBlocks.allAt) + ' ms', String(out.streamBlocks.mounts), String(out.streamBlocks.remounts)],
        ['oneshot（改造前形态）', num(out.streamOneShot.total) + ' ms', num(out.streamOneShot.perUpdate.p95) + ' ms', out.streamOneShot.firstAt == null ? '—' : num(out.streamOneShot.firstAt) + ' ms', out.streamOneShot.allAt == null ? '—' : num(out.streamOneShot.allAt) + ' ms', String(out.streamOneShot.mounts), String(out.streamOneShot.remounts)],
      ],
    )
    console.log('   （首块/整块 = 从第一次增量起的墙钟；整块还要求尾部骨架消失）')

    console.log(`\n②b 流式 ${STEPS} 次增量（\`hai-ui\` 围栏通道 = 协议 §4 载体 B，同一个 Markdown 实例）`)
    printTable(
      [
        COL('总耗时', 11, true),
        COL('更新 p95', 11, true),
        COL('骨架出现', 12, true),
        COL('组件出现', 12, true),
        COL('挂载', 6, true),
        COL('重挂', 6, true),
      ],
      [[
        num(out.streamFence.total) + ' ms',
        num(out.streamFence.perUpdate.p95) + ' ms',
        out.streamFence.firstAt == null ? '—' : num(out.streamFence.firstAt) + ' ms',
        out.streamFence.allAt == null ? '—' : num(out.streamFence.allAt) + ' ms',
        String(out.streamFence.mounts),
        String(out.streamFence.remounts),
      ]],
    )

    console.log(`\n③ 主题切换（${out.theme.switches} 次 ink↔paper）`)
    printTable(
      [COL('重挂', 6, true), COL('identity', 10), COL('底色变了', 10), COL('耗时', 10, true)],
      [[String(out.theme.remounts), out.theme.identityHeld ? '保持' : '丢了', out.theme.bgChanged ? '是' : '否', num(out.theme.ms) + ' ms']],
    )
    console.log(`   卡面底色：${out.theme.bgs.join(' → ')}`)

    console.log('\n④ 窄容器（Row 折列，阈值 560px）')
    printTable(
      [COL('1200px', 10), COL('560px', 10), COL('420px', 10), COL('KeyValue 列 1200px', 20, true), COL('560px', 8, true)],
      [[out.narrow.wide, out.narrow.at560, out.narrow.at420, String(out.narrow.kvColsWide), String(out.narrow.kvColsAt560)]],
    )

    console.log('\n②c 流式态 == 终态（闭合后与一次性解析逐字节相同）')
    printTable(
      [COL('nodes 相等', 11), COL('HTML 相等', 10), COL('骨架已清', 10), COL('流式字节', 10, true), COL('直传字节', 10, true)],
      [[
        out.parity.nodesEqual ? '是' : '否',
        out.parity.htmlEqual ? '是' : '否',
        out.parity.streamingFlagCleared ? '是' : '否',
        String(out.parity.streamedLen),
        String(out.parity.directLen),
      ]],
    )

    console.log('\n结论（阈值与理由见 40-blocks-baseline.md §S5 与 test:render-ui-perf）')
    console.log(`  40 节点中位数 ${num(out.mount.median)} ms / p95 ${num(out.mount.p95)} ms`)
    console.log(`  块树流式重挂 ${out.streamBlocks.remounts} 次；主题切换重挂 ${out.theme.remounts} 次`)
  }
} catch (e) {
  if (e instanceof ProbePrecondition) {
    console.error(`\n[perf-blocks] 前置未满足（exit 2）：${e.message}`)
    process.exitCode = 2
  } else {
    console.error('\n[perf-blocks] 测量失败（exit 1）：', e)
    process.exitCode = 1
  }
} finally {
  try {
    await browser?.close()
  } catch {
    /* 已关闭 */
  }
  try {
    server?.kill('SIGTERM')
  } catch {
    /* 已退出 */
  }
}
if (process.exitCode == null) process.exitCode = 0
