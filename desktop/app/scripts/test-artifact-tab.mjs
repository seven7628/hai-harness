#!/usr/bin/env node
// U1 验收（store 侧，Node 直接跑，无需浏览器/Electron）：产物卡片 → 预览标签。
//
// 这条链的失败模式全是"静默退化"，所以必须单独钉：
//   ① 点了卡片却走 `openFile(entry)`（U1 之前的降级）：html 产物打开的是**源码**，
//      用户以为"产物坏了"，而代码看起来一切正常；
//   ② 走预览但**没带版本**：卡片上写着 v3，打开却是 latest（别的会话刚发布 v4 就会被顶掉）；
//   ③ 视图池身份没有 srcPath：每点一次多一个标签（同一产物开 5 个），直到撞上池上限；
//   ④ 版本被回收（VERSION_GONE）时给了"产物不存在"：用户按提示去重建产物，白干。
//
// 用法：cd desktop/app && npm run test:artifact-tab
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

// 2) mock window.desktop —— **必须在 require bundle 之前**摆好：
//    store 模块求值时按"有没有宿主桥"选 transport（有 → electronTransport）。
//    这里刻意选 electron 档：U1 要验的正是 `artifactPreview` + `embedOpenTarget` 这两条
//    IPC，不是浏览器 mock。
const calls = { preview: [], open: [], openFile: [] }
let previewReply = null
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactPreview: async (req) => {
      calls.preview.push(req)
      return previewReply ?? { ok: true, url: `http://127.0.0.1:1/art/${req.id}/index.html`, viewToken: 'vt', expiresAt: '2030-01-01T00:00:00Z' }
    },
    embedOpenTarget: async (url, opts) => {
      calls.open.push({ url, opts })
      return { ok: true, state: { targets: [{ id: 'v1', url }], activeId: 'v1' } }
    },
    embedStatus: async () => ({ ready: true, visible: true, attached: true, targets: [], activeId: null }),
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

// 3) esbuild 打包真实 store → CJS → require
const dir = mkdtempSync(join(tmpdir(), 'artifact-tab-'))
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

// 过期横幅判定（E4）是纯函数，单独打包一份（store 包里没导出它）。
const tabFile = join(dir, 'artifactTab.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/artifactTab.ts')],
  bundle: true, format: 'cjs', platform: 'node', outfile: tabFile, logLevel: 'silent',
})
const { artifactStalenessOf } = require(tabFile)

const WS = '/mock/ws'
const ID = 'art_3f9a2c1b'

function reset() {
  calls.preview.length = 0
  calls.open.length = 0
  calls.openFile.length = 0
  previewReply = null
  useAppStore.setState({
    workspace: WS,
    activeSessionId: 's1',
    rightExpanded: false,
    artifactViewMeta: {},
    toasts: [],
  })
  // 负面断言的道具：如果实现退回 openFile 降级，这条 spy 会记下来。
  useAppStore.setState({
    openFile: (p) => { calls.openFile.push(p) },
  })
}

async function main() {
  assert(typeof useAppStore.getState().openArtifactTab === 'function', 'store 必须有 openArtifactTab（U1）')

  // ===== 场景 1：带版本打开 → 预览首跳 + 来源标记（srcPath 钉版本）=====
  reset()
  const r1 = await useAppStore.getState().openArtifactTab(ID, { version: 3, title: 'Landing' })
  assert(r1.ok, `打开应成功，实际 ${JSON.stringify(r1)}`)
  assert(calls.openFile.length === 0, `不得退回 openFile 降级（实际调了 ${JSON.stringify(calls.openFile)}）`)
  assert(calls.preview.length === 1, `应恰好取一次预览首跳（实际 ${calls.preview.length} 次）`)
  assert(calls.preview[0].id === ID && calls.preview[0].version === 3,
    `预览必须带产物 id 与**卡片上那一版**：实际 ${JSON.stringify(calls.preview[0])}`)
  assert(calls.open.length === 1, `应恰好建/激活一个视图（实际 ${calls.open.length} 次）`)
  const target = calls.open[0].opts ?? {}
  assert(target.srcPath === `artifact:${ID}@v3`,
    `视图池身份必须是 srcPath=artifact:<id>@v3（否则同一产物每点一次多一个标签）：实际 ${target.srcPath}`)
  assert(target.activate === true, '用户点击必须激活视图（activate:true）')
  assert(target.sid === 's1', `视图必须归属当前会话（实际 sid=${target.sid}）`)
  assert(/^http:\/\/127\.0\.0\.1:/.test(calls.open[0].url),
    `必须交给内嵌视图一条 HTTP 预览地址（不是 file://，也不是 iframe）：实际 ${calls.open[0].url}`)
  const meta = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v3`]
  assert(meta?.title === 'Landing' && meta?.version === 3,
    `标签栏标题/版本要记在 store（页面自己的 <title> 分不清 v2/v3）：实际 ${JSON.stringify(meta)}`)
  assert(useAppStore.getState().rightExpanded === true, '打开产物预览必须展开右栏（focusBrowserForPreview）')

  // ===== 场景 2：不带版本 → 跟随 latest（srcPath 无 @v）=====
  reset()
  await useAppStore.getState().openArtifactTab(ID)
  assert(calls.preview[0].version === undefined,
    `不带版本时不该把 version 写进 payload（让它按 latest 解析）：实际 ${JSON.stringify(calls.preview[0])}`)
  assert(calls.open[0].opts.srcPath === `artifact:${ID}`,
    `跟随 latest 的身份键是 artifact:<id>：实际 ${calls.open[0].opts.srcPath}`)

  // ===== 场景 3：版本已回收 → 明确文案 + 不建视图 =====
  reset()
  previewReply = { ok: false, error: 'version 3 not found', code: 'VERSION_GONE' }
  const r3 = await useAppStore.getState().openArtifactTab(ID, { version: 3 })
  assert(r3.ok === false, '版本被回收时必须失败（不能静默开一个空白标签）')
  assert(calls.open.length === 0, `失败时不得建视图（实际 ${calls.open.length} 次）`)
  const toast3 = useAppStore.getState().toast
  assert(!!toast3 && /回收|pruned/i.test(String(toast3.msg ?? toast3.message ?? toast3.text ?? '')),
    `VERSION_GONE 必须给"版本已回收"的说法（不能提示产物不存在）：实际 ${JSON.stringify(toast3)}`)

  // ===== 场景 4：浏览器档（没有宿主桥）→ 失败但不崩 =====
  reset()
  const saved = global.window.desktop.embedOpenTarget
  delete global.window.desktop.embedOpenTarget
  const r4 = await useAppStore.getState().openArtifactTab(ID, { quiet: true })
  global.window.desktop.embedOpenTarget = saved
  assert(r4.ok === false, '没有内嵌视图通道时必须明确失败（quiet 下不弹 toast）')
  assert(calls.preview.length === 0, `没有视图通道时不该白取一次预览：实际 ${calls.preview.length} 次`)

  // ===== 场景 4b：VERSION_GONE → 标签失效标记（404 横幅的数据源）=====
  reset()
  previewReply = { ok: false, error: 'version 99 not found', code: 'VERSION_GONE' }
  await useAppStore.getState().openArtifactTab(ID, { version: 99, quiet: true })
  const goneKeys = Object.keys(useAppStore.getState().artifactGone ?? {})
  assert(goneKeys.includes(`artifact:${ID}@v99`),
    `版本被回收时必须记下失效标记（否则标签里显示的是宿主 404 文本）：实际 ${JSON.stringify(goneKeys)}`)

  // ===== 场景 4c：发布事件的未读语义（§20.3 会话作用域）=====
  reset()
  useAppStore.setState({ artifactUnread: {} })
  // 当前会话的发布 → 不加未读（卡片就在眼前）
  useAppStore.getState().noteArtifactPublished(WS, 's1', 'art_1')
  assert(Object.keys(useAppStore.getState().artifactUnread).length === 0, '当前会话发布不该产生未读点')
  // 别的会话的发布 → 未读 +1，且累加
  useAppStore.getState().noteArtifactPublished(WS, 's2', 'art_1')
  useAppStore.getState().noteArtifactPublished(WS, 's2', 'art_2')
  assert(useAppStore.getState().artifactUnread.art_1 === 1 && useAppStore.getState().artifactUnread.art_2 === 1,
    `别的会话发布应产生未读：${JSON.stringify(useAppStore.getState().artifactUnread)}`)
  // 别的 workspace → 丢弃
  useAppStore.getState().noteArtifactPublished('/other/ws', 's2', 'art_9')
  assert(useAppStore.getState().artifactUnread.art_9 === undefined, '别的工作区的发布事件必须丢弃')
  // 进管理页 = 已看 → 清空
  useAppStore.getState().openArtifacts()
  assert(Object.keys(useAppStore.getState().artifactUnread).length === 0, '进管理页必须清空未读')

  // ===== 场景 5：过期横幅判定（E4）=====
  await stalenessCases(artifactStalenessOf)

  console.log(`PASS ${pass} 项断言（U1 产物预览标签 + E4 过期判定）`)
}

main().catch((e) => {
  console.error('FAIL', e instanceof Error ? e.message : e)
  process.exit(1)
})

// E4：过期横幅的判定（纯函数，挂在同一个脚本里 —— 它只服务产物标签）。
async function stalenessCases(stalenessOf) {
  const items = [{ id: 'art_1', latest: 5 }]
  const stale = stalenessOf('artifact:art_1@v3', items)
  assert(stale?.version === 3 && stale?.latest === 5, `钉住 v3 而最新 v5 → 应判过期：${JSON.stringify(stale)}`)
  assert(stalenessOf('artifact:art_1@v5', items) === undefined, '已是最新（v5）不该显示过期横幅')
  assert(stalenessOf('artifact:art_1', items) === undefined, '跟随 latest 的标签永远不算过期')
  assert(stalenessOf('artifact:art_9@v1', items) === undefined, '库里查不到该产物时不要瞎猜（交给 404）')
  assert(stalenessOf('file:///ws/a.html', items) === undefined, '非产物标签不受影响')
  assert(stalenessOf('artifact:art_1@v3', undefined) === undefined, '列表还没拉到时不算过期')
}
