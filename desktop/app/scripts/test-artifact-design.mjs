#!/usr/bin/env node
// D0 验收（store 侧，Node 直接跑）：设计模式的状态机。
//
// 这条链全是"看起来开了、其实没开"的失败模式，所以每一条单独钉：
//   ① `enabled` 只能由 `inspector_enabled` 事件置位 —— 命令回 ok 不算（§5.1 不变式 1）；
//   ② 500ms 内没有握手 → blocked 且 wanted=false（否则按钮永远停在"正在开"）；
//   ③ `design_disabled` 回来 → wanted/enabled/busy 全清（页面关了就是关了）；
//   ④ 休眠标签唤醒（openArtifactTab 再走一次）不能把用户开着的设计模式重置掉；
//   ⑤ rebase 只点亮页面选中态（selectBySelector 第二参数 silent），不产生新的选区上报；
//   ⑥ 设计态属于 (srcPath, sid)：别的会话的事件不能落到这个标签上。
//
// 用法：cd desktop/app && npm run test:artifact-design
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
const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const calls = { preview: [], open: [], evaluate: [], capture: [], selectionSet: [] }
const DESIGN_OK = {
  mode: 'html', reason: 'HTML_OK', editable: true,
  entry: 'artifacts/landing/index.html', type: 'html', partial: false, max_elements: 8,
}
let previewReply = null
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactPreview: async (req) => {
      calls.preview.push(req)
      return previewReply ?? {
        ok: true, url: `http://127.0.0.1:1/art/${req.id}/index.html`,
        version: req.version ?? 3, versionId: 'vid3', design: DESIGN_OK,
      }
    },
    artifactGet: async () => ({ ok: true, versions: [{ version: 3, versionId: 'vid3' }], files: [], artifact: { id: 'art_1', latest: 3 } }),
    embedOpenTarget: async (url, opts) => {
      calls.open.push({ url, opts })
      return { ok: true, state: { targets: [{ id: 'v1', url }], activeId: 'v1' } }
    },
    embedStatus: async () => ({ ready: true, visible: true, attached: true, targets: [], activeId: null }),
    artifactEvaluate: async (req) => {
      calls.evaluate.push(req)
      return { ok: true, value: true }
    },
    artifactCapture: async (req) => {
      calls.capture.push(req)
      return { ok: true, dataUrl: 'data:image/png;base64,AA', width: 1, height: 1 }
    },
    artifactSelectionSet: async (req) => {
      calls.selectionSet.push(req)
      return { ok: true }
    },
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

const dir = mkdtempSync(join(tmpdir(), 'artifact-design-'))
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
const { useAppStore, dispatchEvent } = require(outfile)

const WS = '/mock/ws'
const SID = 's1'
// 真实事件带 artifact/version（宿主从预览 URL 里取，见 bridge 的 WithPreviewInspectorSink）；
// 少了它们，srcPathForArtifact 找不到标签，事件会被静默丢弃。
const inspect = (msg, extra = {}) => dispatchEvent({
  event_type: 'artifact_inspector',
  session_id: SID,
  artifact: 'art_1',
  version: 3,
  message: msg,
  ...extra,
})

function reset() {
  calls.preview.length = 0
  calls.open.length = 0
  calls.evaluate.length = 0
  calls.capture.length = 0
  calls.selectionSet.length = 0
  previewReply = null
  useAppStore.setState({
    workspace: WS,
    activeSessionId: SID,
    artifactDesign: {},
    artifactChips: [],
    artifactChipGone: {},
    toasts: [],
    toast: null,
  })
}

const srcOf = (id, version) => `artifact:${id}${version ? `@v${version}` : ''}`
const designOf = (id, version) => useAppStore.getState().artifactDesign[srcOf(id, version)]

async function openAndToggle(id, version) {
  const r = await useAppStore.getState().openArtifactTab(id, { ...(version ? { version } : {}), quiet: true })
  assert(r.ok, `打开产物应成功（实际 ${JSON.stringify(r)}）`)
  await useAppStore.getState().toggleArtifactDesign(srcOf(id, version))
  return designOf(id, version)
}

async function main() {
  // ===== ① 只有 inspector_enabled 才 enabled =====
  reset()
  let d = await openAndToggle('art_1', 3)
  assert(d.wanted === true && d.busy === true && d.enabled === false,
    `点击后应是 wanted=true/busy=true/enabled=false（等握手）：${JSON.stringify(d)}`)
  const enableExpr = calls.evaluate.at(-1)?.expr ?? ''
  assert(enableExpr.includes('__HAI_INSPECTOR__.setDesign') && enableExpr.includes('setDesign(true)'),
    `必须走 setDesign(true)（enable() 只开引用模式，胶囊/样式/8 条上限都不生效）：实际 ${enableExpr}`)
  assert(calls.evaluate.at(-1)?.sid === SID, `求值必须带 sid（同一 srcPath 在两个会话各有一块视图）：${JSON.stringify(calls.evaluate.at(-1))}`)

  inspect({ type: 'inspector_enabled', payload: {} })
  d = designOf('art_1', 3)
  assert(d.enabled === true && d.busy === false && d.inspector === 'ready',
    `inspector_enabled 才置 enabled：${JSON.stringify(d)}`)

  // ===== ④ 休眠唤醒（openArtifactTab 再走一次）保留 wanted =====
  const r2 = await useAppStore.getState().openArtifactTab('art_1', { version: 3, quiet: true })
  assert(r2.ok, '唤醒应成功')
  d = designOf('art_1', 3)
  assert(d.wanted === true,
    `唤醒不能重置 wanted（否则用户开着的设计模式被静默关掉）：${JSON.stringify(d)}`)
  assert(d.enabled === false && d.inspector === 'unknown' && d.busy === false,
    `唤醒后页面状态未知：enabled/inspector/busy 必须打回（实际 ${JSON.stringify(d)}）`)
  assert(d.sid === SID, `设计态必须记下归属会话：${JSON.stringify(d)}`)

  // ===== ③ design_disabled → wanted/enabled/busy 全清 =====
  inspect({ type: 'design_disabled', payload: {} })
  d = designOf('art_1', 3)
  assert(d.wanted === false && d.enabled === false && d.busy === false,
    `design_disabled 必须清掉意图与状态（页面关了就是关了）：${JSON.stringify(d)}`)

  // ===== ② 500ms 无事件 → blocked 且 wanted=false =====
  reset()
  await openAndToggle('art_2', 3)
  assert(calls.evaluate.length === 1, '开设计模式应求值一次')
  const t0 = Date.now()
  await sleep(650)
  assert(Date.now() - t0 >= 500, '兜底等待至少 500ms')
  d = designOf('art_2', 3)
  assert(d.inspector === 'blocked' && d.wanted === false && d.busy === false,
    `500ms 没握手必须落 blocked 且清 wanted（不能停在"看起来还在开"）：${JSON.stringify(d)}`)

  // ===== ⑤ rebase：silent 点亮，不产生新的选区上报 =====
  reset()
  await useAppStore.getState().openArtifactTab('art_1', { quiet: true })
  const chips = [
    { key: 'art_1:element:index.html:#hero', refId: 'ref_a', artifactId: 'art_1', version: 3, page: 'index.html', kind: 'element', selector: '#hero', label: 'h1' },
    { key: 'art_1:element:about.html:#hero', refId: 'ref_b', artifactId: 'art_1', version: 3, page: 'about.html', kind: 'element', selector: '#hero', label: 'h1' },
  ]
  useAppStore.setState({ artifactChips: chips, artifactChipGone: {} })
  calls.evaluate.length = 0
  calls.selectionSet.length = 0
  await useAppStore.getState().rebaseArtifactChips('art_1', 4, 'vid4')
  const rebaseExpr = calls.evaluate.map((c) => c.expr).join('\n')
  assert(rebaseExpr.includes('selectBySelector') && /selectBySelector\([^)]*,true\)/.test(rebaseExpr),
    `rebase 必须静默（第二参数 true），否则每次重定位都覆盖用户选区：实际 ${rebaseExpr}`)
  assert(/selectBySelectors\(.*\[.*#hero.*\],true\)/.test(rebaseExpr),
    `多选恢复必须最后批量点亮（逐条只留最后一个高亮）：实际 ${rebaseExpr}`)
  // rebase 更新的是 chip 的 version/versionId；必须**全量 replace 同步一次**，否则
  // bridge 里的引用还指向旧版本，模型拿到的 version_id 与用户看到的不一致。
  // 关键不是"零同步"，而是"同步的是当前 chip 全量、不是 inspector 的最后一条"。
  assert(calls.selectionSet.length === 1,
    `rebase 必须把新版本同步给 bridge（且只同步一次）：实际 ${calls.selectionSet.length} 次`)
  const synced = calls.selectionSet.at(-1)?.refs ?? []
  assert(calls.selectionSet.at(-1)?.replace === true && synced.length === 2,
    `rebase 的同步必须是 current chips 全量：${JSON.stringify(calls.selectionSet.at(-1))}`)
  const afterChips = useAppStore.getState().artifactChips
  assert(afterChips.length === 2 && afterChips[0].refId === 'ref_a' && afterChips[1].refId === 'ref_b',
    `rebase 不得把多条 chip 折成一条：${JSON.stringify(afterChips.map((c) => c.refId))}`)

  // ===== ⑥ 别的会话的 inspector 事件不生效 =====
  reset()
  await useAppStore.getState().openArtifactTab('art_1', { quiet: true })
  inspect({ type: 'inspector_ready', payload: {} })
  assert(designOf('art_1')?.inspector === 'ready', '本会话的握手应生效')
  useAppStore.setState({ activeSessionId: 's2' })
  inspect({ type: 'inspector_enabled', payload: {} }, { session_id: 's1' })
  assert(designOf('art_1')?.enabled === false,
    `别的会话的 inspector_enabled 不能点亮当前标签（§6.8）：${JSON.stringify(designOf('art_1'))}`)

  // ===== ⑦ full_page：必须把 fullPage 原样交给主进程，且不再量 selector rect =====
  reset()
  useAppStore.setState({ lastPreviewSrcPath: { [SID]: 'artifact:art_1@v3' } })
  calls.evaluate.length = 0
  calls.capture.length = 0
  await useAppStore.getState().forwardPreviewShot({
    id: 'ps_full', src_path: 'artifact:art_1@v3', selector: 'h1', full_page: true,
  })
  const fullReq = calls.capture.at(-1)
  assert(fullReq?.fullPage === true && fullReq?.rect === undefined,
    `full_page 必须带 fullPage=true 且不带 rect（main 侧两者互斥）：${JSON.stringify(fullReq)}`)
  assert(calls.evaluate.length === 0,
    `full_page 不该再为 selector 量 rect（量了也只会被 main 拒）：实际 ${calls.evaluate.length} 次 eval`)
  calls.evaluate.length = 0
  calls.capture.length = 0
  await useAppStore.getState().forwardPreviewShot({
    id: 'ps_area', src_path: 'artifact:art_1@v3', selector: 'h1',
  })
  assert(calls.capture.at(-1)?.fullPage === undefined,
    `普通截图不能带 fullPage：${JSON.stringify(calls.capture.at(-1))}`)

  console.log(`PASS ${pass} 项断言（D0 设计模式状态机）`)
}

main().catch((e) => {
  console.error('FAIL', e instanceof Error ? e.message : e)
  process.exit(1)
})
