#!/usr/bin/env node
// 产物封面的懒生成链（store 侧，Node 直接跑，无需浏览器/Electron）。
//
// 这条链的失败模式**全是静默的**，所以必须单独钉：
//   ① 请求漏了 workspace → bridge 回 BAD_REQUEST → 卡片永远停在 DESIGN 占位，
//      而 UI 只是"没图"，看起来像"还没生成"（就是这次报的 bug）；
//   ② coverHash 为空就 `continue` → 懒生成整条链没有触发点（captureArtifactCover
//      在主进程里没有任何调用者）；
//   ③ 回来之后不写回列表项 → 下一次渲染又认为"没有封面" → 每轮重截一张图；
//   ④ 失败不记忆 → 别的卡成功一次（covers 变化）就把这张坏页面重截一次；
//   ⑤ "封面待更新"（coverVersion < latest）命中旧图缓存 → 角标永远不消失。
//
// 用法：cd desktop/app && npm run test:artifact-cover
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

// 1) localStorage 垫片（store 模块加载时读偏好/标题覆盖）
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// 2) mock window.desktop —— **必须在 require bundle 之前**摆好（store 求值时按
//    "有没有宿主桥"选 transport）。这里选 electron 档：要验的正是主进程的
//    artifact:cover-data 这条 IPC（不是浏览器 mock）。
const calls = { cover: [] }
// 每次请求按队列取一个回执；队列空了就回一张"刚生成好"的图（大多数场景都够用）。
let replies = []
const nextReply = (req) => {
  if (replies.length > 0) return replies.shift()
  const version = req.version && req.version > 0 ? req.version : 1
  return {
    ok: true,
    dataUrl: `data:image/png;base64,cover-${req.id}-v${version}`,
    bytes: 32,
    hash: `hash-${req.id}-v${version}`,
    version,
  }
}
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactCover: async (req) => {
      calls.cover.push(req)
      return nextReply(req)
    },
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

// 3) esbuild 打包真实 store → CJS → require
const dir = mkdtempSync(join(tmpdir(), 'artifact-cover-'))
const outfile = join(dir, 'store-bundle.cjs')
await build({
  entryPoints: [join(__dirname, '../src/store/useAppStore.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  loader: { '.md': 'text', '.svg': 'text', '.png': 'dataurl' },
})
const { useAppStore } = require(outfile)

const WS = '/mock/ws'
// 全局产物库根与**来源**工作区：Phase 2 的列表项带这两个字段（卡片上的来源 badge 用
// workspace，封面/预览的落点用 root）。这里刻意让来源 ≠ 当前工作区 —— 全局库的要点就是
// "别的工区发布的产物，在当前工区照样能取封面"。
const ROOT = '/mock/home/.go-code/artifacts'
const SRC_WS = '/mock/ws-b'

/** item 造一条列表项（字段与 bridge 的 artifact_cmd_list 对齐）。 */
function item(patch) {
  return {
    id: 'art_00000001',
    title: 'Demo',
    entry: 'demo/boards/home.html',
    type: 'design',
    latest: 1,
    fileCount: 3,
    totalBytes: 100,
    coverVersion: 0,
    coverHash: '',
    updatedAt: '2026-11-20T00:00:00Z',
    entryMissing: false,
    workspace: SRC_WS,
    root: ROOT,
    ...patch,
  }
}

function reset(items, workspace = WS) {
  calls.cover.length = 0
  replies = []
  useAppStore.setState({
    workspace,
    artifacts: { ...useAppStore.getState().artifacts, items, total: items.length, loading: false, error: '', readonly: false },
    artifactCovers: new Map(),
  })
}

const state = () => useAppStore.getState()
const itemOf = (id) => state().artifacts.items.find((it) => it.id === id)

async function main() {
  assert(typeof state().loadArtifactCover === 'function', 'store 必须有 loadArtifactCover')

  // ===== 场景 1：没有封面（coverHash 空）→ 请求必须带 workspace + latest =====
  const A = 'art_0000000a'
  reset([item({ id: A, latest: 2 })])
  await state().loadArtifactCover(A)
  assert(calls.cover.length === 1, `没有封面也必须请求（实际 ${calls.cover.length} 次）`)
  assert(itemOf(A).workspace === SRC_WS && itemOf(A).workspace !== WS,
    '列表项的来源工作区可以不是当前工作区（全局库：别的工区发布的产物照样能取封面）')
  const r1 = calls.cover[0]
  assert(r1.workspace === WS, `请求必须带 workspace（漏了 bridge 直接 BAD_REQUEST）：${JSON.stringify(r1)}`)
  assert(r1.id === A, `请求必须带产物 id：${JSON.stringify(r1)}`)
  assert(r1.version === 2, `没有封面时请求的是**最新版**（实际 ${r1.version}）`)
  assert(r1.force !== true, '懒加载不是"重拍"，不能带 force')
  assert(itemOf(A).coverHash === `hash-${A}-v2`, `成功后必须把 coverHash 写回列表项：${itemOf(A).coverHash}`)
  assert(itemOf(A).coverVersion === 2, `成功后必须把 coverVersion 写回列表项：${itemOf(A).coverVersion}`)
  assert(state().artifactCovers.get(`${A}@hash-${A}-v2`) === `data:image/png;base64,cover-${A}-v2`,
    '缓存键必须是 `${id}@${hash}`（卡片按 coverHash 查这张图）')

  // ===== 场景 2：已经取过的封面 → 不再发请求 =====
  await state().loadArtifactCover(A)
  assert(calls.cover.length === 1, `缓存命中不该再发请求（实际 ${calls.cover.length} 次）`)

  // ===== 场景 3：封面待更新（coverVersion < latest）→ 必须问服务端，不能吃旧图缓存 =====
  const B = 'art_0000000b'
  reset([item({ id: B, latest: 3, coverHash: `hash-${B}-v2`, coverVersion: 2 })])
  // 旧图已经在缓存里：键是 `${id}@hash-v2`，而请求会拿 coverHash 当 want —— 命中它就是旧图。
  useAppStore.setState({ artifactCovers: new Map([[`${B}@hash-${B}-v2`, 'data:image/png;base64,old']]) })
  await state().loadArtifactCover(B, `hash-${B}-v2`, 3)
  assert(calls.cover.length === 1, `"封面待更新"必须请求最新版（实际 ${calls.cover.length} 次）`)
  assert(calls.cover[0].version === 3, `请求的必须是 latest（实际 ${calls.cover[0].version}）`)
  assert(itemOf(B).coverVersion === 3, `新封面回来后 coverVersion 要前进到 3（实际 ${itemOf(B).coverVersion}）`)
  assert(itemOf(B).coverHash === `hash-${B}-v3`, `新封面回来后 coverHash 要换成新值（实际 ${itemOf(B).coverHash}）`)

  // ===== 场景 4：失败 → 留占位、不写回、**不重试**（§27-19）=====
  const C = 'art_0000000c'
  reset([item({ id: C, latest: 1 })])
  replies = [{ ok: false, error: '该版本还没有封面', code: 'NOT_FOUND' }]
  await state().loadArtifactCover(C)
  assert(calls.cover.length === 1, `失败也要发过一次（实际 ${calls.cover.length} 次）`)
  assert(itemOf(C).coverHash === '' && itemOf(C).coverVersion === 0, '失败不得改写列表项（保持占位）')
  assert(state().artifactCovers.size === 0, '失败不得往封面缓存里塞空值')
  await state().loadArtifactCover(C)
  assert(calls.cover.length === 1, `失败不重试：第二次调用不该再发请求（实际 ${calls.cover.length} 次）`)

  // ===== 场景 5：没有工作区 → 不发请求（发了也只能拿 BAD_REQUEST）=====
  const D = 'art_0000000d'
  reset([item({ id: D })], '')
  await state().loadArtifactCover(D)
  assert(calls.cover.length === 0, `没有 workspace 时不该发请求（实际 ${calls.cover.length} 次）`)

  // ===== 场景 6：重新生成封面 → force=true（否则只会拿回同一张图）=====
  const E = 'art_0000000e'
  reset([item({ id: E, latest: 4, coverHash: `hash-${E}-v4`, coverVersion: 4 })])
  const regen = await state().regenerateArtifactCover(E)
  assert(regen.ok, `重拍应成功：${JSON.stringify(regen)}`)
  assert(calls.cover.length === 1 && calls.cover[0].force === true,
    `重拍必须带 force:true（实际 ${JSON.stringify(calls.cover[0] ?? null)}）`)
  assert(calls.cover[0].workspace === WS, '重拍同样必须带 workspace')
  assert(calls.cover[0].version === 4, `重拍请求的是 latest（实际 ${calls.cover[0].version}）`)

  console.log(`\n全部通过（${pass} 条断言）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e instanceof Error ? e.message : e}`)
  process.exit(1)
})
