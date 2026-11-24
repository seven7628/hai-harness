// run-canvas-p1-e2e.mjs —— P1（画布内 live + 页内 Design）原生 e2e 的**顺序**总跑。
//
// 为什么需要它：P1 的验收面散在 10 个 `e2e/native/*.cjs` 里（§6.3 E2E-1…E2E-14 + P0 的
// schema 2 / 快照 / 设备 / 导出回归），每次合并前手敲 10 条命令既容易漏，也容易在第一条
// 失败时就停下 —— 而"最终门禁"要的是**全量**的失败清单，不是第一滴血。
//
// 它只做编排：一条条 `npm run <既有脚本>`，`stdio: 'inherit'` 直通，不重写任何断言、
// 不引入新的 Electron 引导，也不做重试（失败就该看见失败）。真正的测试仍在各自
// `e2e/native/*.cjs` 里，单跑仍然可用（见下面的 npm 脚本名）：
//   npm run e2e:canvas-live-layer:native
//   npm run e2e:canvas-live-switch:native
//   npm run e2e:canvas-design:native
//   npm run e2e:canvas-fullpage:native
//   npm run e2e:canvas-device-ui:native
//   npm run e2e:workbench-board:native
//   npm run e2e:workbench-board-edges:native
//   npm run e2e:workbench-board-export:native
//   npm run e2e:artifact-design:native
//   npm run e2e:artifact-snapshot:native
//
// 前置（缺一个就 exit 2，不把"没构建"伪装成"测试失败"）：
//   1. `npx vite build`           → desktop/app/dist/index.html
//   2. `npm run build:electron`   → desktop/app/dist-electron/main.js
//   3. `CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge`
//      （或把 GO_CODE_DESKTOP_BIN 指到任意一份 hai-bridge）
//
// 环境变量：HAI_E2E_SHOTS=<dir> 会让每条 suite 把截图落盘（与单跑一致）。
//
// 退出码：0 全绿 / 1 有 suite 失败 / 2 前置不满足。
import { spawnSync } from 'node:child_process'
import { existsSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const APP = join(dirname(fileURLToPath(import.meta.url)), '..')

/** 顺序 = 由窄到宽：live 层 → 画布交互 → 板文档 → 导出 → 设计 → 快照。 */
const SUITES = [
  { id: 'live-layer', script: 'e2e:canvas-live-layer:native', file: 'canvas_live_layer_e2e.cjs' },
  { id: 'live-switch', script: 'e2e:canvas-live-switch:native', file: 'canvas_live_switch_e2e.cjs' },
  { id: 'canvas-design', script: 'e2e:canvas-design:native', file: 'canvas_design_e2e.cjs' },
  { id: 'fullpage', script: 'e2e:canvas-fullpage:native', file: 'canvas_fullpage_e2e.cjs' },
  { id: 'device', script: 'e2e:canvas-device-ui:native', file: 'canvas_device_e2e.cjs' },
  { id: 'board', script: 'e2e:workbench-board:native', file: 'artifact_board_e2e.cjs' },
  { id: 'edges', script: 'e2e:workbench-board-edges:native', file: 'artifact_board_edges_e2e.cjs' },
  { id: 'export', script: 'e2e:workbench-board-export:native', file: 'artifact_board_export_e2e.cjs' },
  { id: 'artifact-design', script: 'e2e:artifact-design:native', file: 'artifact_design_e2e.cjs' },
  { id: 'artifact-snapshot', script: 'e2e:artifact-snapshot:native', file: 'artifact_snapshot_e2e.cjs' },
]

const BRIDGE = process.env.GO_CODE_DESKTOP_BIN || join(APP, 'dist', 'hai-bridge')
const missing = []
if (!existsSync(join(APP, 'dist', 'index.html'))) missing.push('desktop/app/dist/index.html（先 npx vite build）')
if (!existsSync(join(APP, 'dist-electron', 'main.js'))) missing.push('desktop/app/dist-electron/main.js（先 npm run build:electron）')
if (!existsSync(BRIDGE)) missing.push(`${BRIDGE}（先 CGO_ENABLED=0 go build -o desktop/app/dist/hai-bridge ./desktop/bridge）`)
if (missing.length) {
  console.error('⚠ 前置缺失，整轮不跑：')
  for (const m of missing) console.error('  · ' + m)
  process.exit(2)
}

const results = []
const started = Date.now()

for (const [i, suite] of SUITES.entries()) {
  const head = `[${i + 1}/${SUITES.length}] ${suite.id}`
  console.log(`\n${'━'.repeat(72)}\n━━━ ${head} —— npm run ${suite.script}  (${suite.file})\n${'━'.repeat(72)}\n`)
  const t0 = Date.now()
  const r = spawnSync('npm', ['run', '--silent', suite.script], {
    cwd: APP,
    stdio: 'inherit',
    // 每条 suite 自建临时 HOME/工作区；这里只保证 GO_CODE_DESKTOP_BIN 一致。
    env: { ...process.env, GO_CODE_DESKTOP_BIN: BRIDGE },
  })
  const ms = Date.now() - t0
  // 0 = 通过；1 = 断言失败；2 = 前置不满足（脚本自己的约定，见 §6.3）。
  // spawn 层面的错误（npm 不存在等）没有 status，统一按失败记。
  const code = r.error ? 1 : (r.status ?? 1)
  results.push({ id: suite.id, code, ms, error: r.error ? r.error.message : '' })
  const tag = code === 0 ? '✅ 通过' : code === 2 ? '⚠ 前置/中断 (2)' : `❌ 失败 (${code})`
  console.log(`\n━━━ ${head} → ${tag} · ${(ms / 1000).toFixed(1)}s\n`)
}

const total = ((Date.now() - started) / 1000).toFixed(1)
const failed = results.filter((r) => r.code !== 0)
console.log(`\n${'═'.repeat(72)}\nP1 画布 e2e 汇总（${total}s）\n${'═'.repeat(72)}`)
for (const r of results) {
  const tag = r.code === 0 ? '✅ 过程 0' : r.code === 2 ? '⚠ 过程 2（前置/中断）' : `❌ 过程 ${r.code}`
  console.log(`  ${r.id.padEnd(18)} ${tag}  ${(r.ms / 1000).toFixed(1)}s${r.error ? `  ${r.error}` : ''}`)
}
console.log(`\n  ${results.length - failed.length}/${results.length} 通过`)
if (failed.length) {
  console.log(`\n❌ 未通过：${failed.map((r) => r.id).join(', ')}`)
  process.exit(1)
}
console.log('\n✅ 全部通过')
process.exit(0)
