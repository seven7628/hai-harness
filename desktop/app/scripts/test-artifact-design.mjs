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

const calls = { preview: [], open: [], evaluate: [], capture: [], selectionSet: [], designApply: [] }
const DESIGN_OK = {
  mode: 'html', reason: 'HTML_OK', editable: true,
  entry: 'artifacts/landing/index.html', type: 'html', partial: false, max_elements: 8,
}
let previewReply = null
// D2-A：previewLatest 跟着 design_apply 的新版本走 —— 应用成功后再 openArtifactTab 时
// mock 的 artifactPreview 必须回**新**版本，否则 viewMeta 会退回旧版（真实 bridge 会回最新）。
let previewLatest = 3
// 属性面板的读模型（模拟 inspector 的 selectionInfo()）。
let selectionInfoReply = {
  selector: '#hero', dataSrc: 'artifacts/landing/index.html:4:3', tag: 'h1',
  text: 'Hello', textEditable: true,
  styles: { 'font-size': '24px', color: 'rgb(0, 0, 0)', 'background-color': 'rgba(0, 0, 0, 0)', margin: '0px', padding: '0px' },
  inline: '', editable: true, patched: 0, artifactId: 'art_1', version: 3,
}
// design_apply 的回执（测试逐个覆盖）。
let designApplyReply = null
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactPreview: async (req) => {
      calls.preview.push(req)
      return previewReply ?? {
        ok: true, url: `http://127.0.0.1:1/art/${req.id}/index.html`,
        version: req.version ?? previewLatest, versionId: `vid${req.version ?? previewLatest}`, design: DESIGN_OK,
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
      const expr = String(req.expr ?? '')
      // 页面侧三个 D2-A 入口按表达式分派（真实实现见 artifacts/inspector.js）：
      //   selectionInfo()      → 读模型
      //   applyPreviewOps(ops) → {ok, count}
      //   revertPreviewOps()   → {ok, remaining}
      if (expr.includes('.selectionInfo')) return { ok: true, value: selectionInfoReply }
      if (expr.includes('.applyPreviewOps')) return { ok: true, value: { ok: true, count: 1 } }
      if (expr.includes('.revertPreviewOps')) return { ok: true, value: { ok: true, remaining: 0 } }
      return { ok: true, value: true }
    },
    artifactDesignApply: async (req) => {
      calls.designApply.push(req)
      if (designApplyReply) return designApplyReply
      const version = (req.base_version ?? 0) + 1
      previewLatest = version
      return {
        ok: true, artifact_id: req.id, version, versionId: `vid${version}`, changed: true,
        applied: req.ops, inverse: req.ops.map((op) => (op.op === 'setText'
          ? { op: 'setText', selector: op.selector, data_src: op.data_src, tag: op.tag, text: 'Hello' }
          : { op: 'setStyle', selector: op.selector, data_src: op.data_src, tag: op.tag, prop: op.prop, remove: true })),
        files: ['artifacts/landing/index.html'],
      }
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
// P1-9 冲突行的纯模型（单独一个 bundle：它不依赖 store/transport，单测直接喂字面量）。
const conflictOut = join(dir, 'conflict-bundle.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/designConflict.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile: conflictOut,
  logLevel: 'silent',
})
const C = require(conflictOut)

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
  calls.designApply.length = 0
  previewReply = null
  previewLatest = 3
  designApplyReply = null
  selectionInfoReply = {
    selector: '#hero', dataSrc: 'artifacts/landing/index.html:4:3', tag: 'h1',
    text: 'Hello', textEditable: true,
    styles: { 'font-size': '24px', color: 'rgb(0, 0, 0)', 'background-color': 'rgba(0, 0, 0, 0)', margin: '0px', padding: '0px' },
    inline: '', editable: true, patched: 0, artifactId: 'art_1', version: 3,
  }
  useAppStore.setState({
    workspace: WS,
    activeSessionId: SID,
    artifactDesign: {},
    artifactChips: [],
    artifactChipGone: {},
    artifactSelectionInfo: {},
    artifactDesignPatches: {},
    artifactDesignHistory: {},
    artifactDesignBusy: {},
    artifactDesignConflict: {},
    artifactViewMeta: {},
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

  // ===== ⑧ D2-A：乐观预览 → 落盘 → 新版本（顺序与 base_version 都不能错）=====
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  useAppStore.setState({
    artifactChips: [{ key: 'art_1:element:index.html:#hero', refId: 'ref_a', artifactId: 'art_1', version: 3, page: 'index.html', kind: 'element', selector: '#hero', label: 'h1' }],
  })
  calls.evaluate.length = 0
  const info = await useAppStore.getState().refreshDesignSelection(srcOf('art_1'))
  assert(info?.selector === '#hero' && info?.dataSrc === 'artifacts/landing/index.html:4:3',
    `selectionInfo 必须原样落到 store（面板的读模型只有这一个来源）：${JSON.stringify(info)}`)
  assert((calls.evaluate.at(-1)?.expr ?? '').includes('selectionInfo'),
    `读属性必须走页面的 selectionInfo()：${calls.evaluate.at(-1)?.expr}`)
  calls.evaluate.length = 0
  calls.designApply.length = 0
  const ops = [{ op: 'setText', selector: '#hero', data_src: 'artifacts/landing/index.html:4:3', tag: 'h1', text: 'Hi there' }]
  const res = await useAppStore.getState().applyArtifactDesignOps(srcOf('art_1'), ops)
  assert(res.ok && res.version === 4, `改稿应成功并回新版本：${JSON.stringify(res)}`)
  const exprs = calls.evaluate.map((c) => c.expr)
  const iPreview = exprs.findIndex((e) => e.includes('applyPreviewOps'))
  assert(iPreview >= 0, `必须先做乐观预览（applyPreviewOps）：${exprs.join(' | ')}`)
  assert(calls.designApply.length === 1, `一次改稿只发一条 design_apply：${calls.designApply.length}`)
  const req1 = calls.designApply[0]
  assert(req1.base_version === 3,
    `base_version 必须是**用户眼前那一版**（不是 latest 猜测）：${JSON.stringify(req1)}`)
  assert(req1.workspace === WS && req1.id === 'art_1' && req1.ops.length === 1,
    `design_apply 的入参形状不对：${JSON.stringify(req1)}`)
  assert(req1.session_id === SID, `design_apply 必须带会话（发布事件要落回这个会话）：${JSON.stringify(req1)}`)
  const st1 = useAppStore.getState()
  assert((st1.artifactDesignPatches[srcOf('art_1')] ?? []).length === 1,
    `乐观预览必须记账（新版本重载后才清）：${JSON.stringify(st1.artifactDesignPatches)}`)
  assert(st1.artifactViewMeta[srcOf('art_1')]?.version === 4,
    `改稿成功后 viewMeta 必须前移（下一次改稿的 base_version 靠它）：${JSON.stringify(st1.artifactViewMeta[srcOf('art_1')])}`)
  const hist1 = st1.artifactDesignHistory[srcOf('art_1')]
  assert(hist1?.undo?.length === 1 && hist1.undo[0].version === 4 && hist1.undo[0].inverseOps.length === 1,
    `必须压一条撤销记录（version = 改稿后的版本）：${JSON.stringify(hist1)}`)
  assert(hist1.undo[0].inverseOps[0].text === 'Hello',
    `逆操作必须来自服务端（不是前端推断）：${JSON.stringify(hist1.undo[0].inverseOps)}`)

  // 新版本重载（inspector_ready）→ 乐观补丁记账清空 + 属性重读。
  calls.evaluate.length = 0
  inspect({ type: 'inspector_ready', payload: {} })
  await sleep(30)
  const st2 = useAppStore.getState()
  assert((st2.artifactDesignPatches[srcOf('art_1')] ?? []).length === 0,
    `新版本重载后必须清掉乐观补丁记账（否则面板永远显示"未保存"）：${JSON.stringify(st2.artifactDesignPatches)}`)
  assert((calls.evaluate.map((c) => c.expr).join('\n')).includes('selectionInfo'),
    `重载后必须重读属性（DOM 已换成新版本）：${calls.evaluate.map((c) => c.expr).join(' | ')}`)

  // ===== ⑨ 桥失败：还原预览 + toast + 不留撤销记录 =====
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  calls.evaluate.length = 0
  designApplyReply = { ok: false, error: '这一版已过期', code: 'VERSION_CONFLICT', current_version: 7 }
  const bad = await useAppStore.getState().applyArtifactDesignOps(srcOf('art_1'), ops)
  assert(!bad.ok && bad.code === 'VERSION_CONFLICT', `失败必须原样回错误码：${JSON.stringify(bad)}`)
  const exprs2 = calls.evaluate.map((c) => c.expr)
  assert(exprs2.some((e) => e.includes('revertPreviewOps')),
    `桥失败必须还原乐观预览（不能留半份改动）：${exprs2.join(' | ')}`)
  assert((useAppStore.getState().artifactDesignPatches[srcOf('art_1')] ?? []).length === 0,
    '失败后不能留下补丁记账')
  assert(!useAppStore.getState().artifactDesignHistory[srcOf('art_1')],
    '失败不能压撤销记录')
  const toastMsg = String(useAppStore.getState().toast?.msg ?? '')
  assert(toastMsg.includes('7'), `VERSION_CONFLICT 的 toast 要说明当前版本（用户该做的是刷新）：${toastMsg}`)
  assert(useAppStore.getState().artifactDesignBusy[srcOf('art_1')] === false,
    '失败后 busy 必须复位（否则面板永久禁用）')

  // ===== ⑩ 撤销/重做：发 inverse 作为**新版本**，redo 再发原 ops =====
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  calls.designApply.length = 0
  await useAppStore.getState().applyArtifactDesignOps(srcOf('art_1'), ops)
  assert(calls.designApply.length === 1 && calls.designApply[0].base_version === 3, '第一次改稿 base=3')
  calls.designApply.length = 0
  const undoRes = await useAppStore.getState().undoArtifactDesign(srcOf('art_1'))
  assert(undoRes.ok && undoRes.version === 5, `撤销应产生新版本（不回退版本号）：${JSON.stringify(undoRes)}`)
  assert(calls.designApply.length === 1 && calls.designApply[0].base_version === 4,
    `撤销必须以上一次改稿的版本为 base：${JSON.stringify(calls.designApply[0])}`)
  assert(calls.designApply[0].ops[0].text === 'Hello',
    `撤销发的是服务端回的 inverseOps：${JSON.stringify(calls.designApply[0].ops)}`)
  let h = useAppStore.getState().artifactDesignHistory[srcOf('art_1')]
  assert(h.undo.length === 0 && h.redo.length === 1,
    `撤销后条目应移到 redo：${JSON.stringify(h)}`)
  calls.designApply.length = 0
  const redoRes = await useAppStore.getState().redoArtifactDesign(srcOf('art_1'))
  assert(redoRes.ok, `重做应成功：${JSON.stringify(redoRes)}`)
  assert(calls.designApply[0].ops[0].text === 'Hi there',
    `重做发的是原来的 ops：${JSON.stringify(calls.designApply[0].ops)}`)
  h = useAppStore.getState().artifactDesignHistory[srcOf('art_1')]
  assert(h.undo.length === 1 && h.redo.length === 0, `重做后条目应回到 undo：${JSON.stringify(h)}`)

  // 撤销遇到版本冲突 → 明确清栈（不静默留一条点不动的记录）。
  designApplyReply = { ok: false, error: 'stale', code: 'VERSION_CONFLICT', current_version: 9 }
  const undoBad = await useAppStore.getState().undoArtifactDesign(srcOf('art_1'))
  assert(!undoBad.ok && undoBad.code === 'VERSION_CONFLICT', `撤销冲突要回 VERSION_CONFLICT：${JSON.stringify(undoBad)}`)
  h = useAppStore.getState().artifactDesignHistory[srcOf('art_1')]
  assert(h.undo.length === 0 && h.redo.length === 0,
    `撤销失败（版本被取代）必须明确清栈：${JSON.stringify(h)}`)

  // ===== ⑪ 钉住版本的标签（点卡片打开的就是这条）：能改，改完切到新版本 =====
  // 不切的话这条标签的 URL 永远指向 vN —— 用户"改成功了却看不到结果"，比拒绝更糟。
  reset()
  await useAppStore.getState().openArtifactTab('art_1', { version: 3, quiet: true })
  await useAppStore.getState().toggleArtifactDesign(srcOf('art_1', 3))
  inspect({ type: 'inspector_enabled', payload: {} })
  calls.designApply.length = 0
  const pinnedRes = await useAppStore.getState().applyArtifactDesignOps(srcOf('art_1', 3), ops)
  assert(pinnedRes.ok && pinnedRes.version === 4, `钉住标签的改稿应成功：${JSON.stringify(pinnedRes)}`)
  assert(calls.designApply.length === 1 && calls.designApply[0].base_version === 3,
    `钉住标签的 base_version 是它钉住的那一版：${JSON.stringify(calls.designApply[0])}`)
  const newSrc = srcOf('art_1', 4)
  assert(!!useAppStore.getState().artifactDesign[newSrc]?.wanted,
    `新版本标签必须继承设计态（否则面板一开就退出设计模式）：${JSON.stringify(useAppStore.getState().artifactDesign[newSrc])}`)
  assert(!useAppStore.getState().artifactDesign[srcOf('art_1', 3)] &&
    !useAppStore.getState().artifactDesignHistory[srcOf('art_1', 3)],
    `旧版本标签的状态必须搬走而不是复制（否则重开 v3 会继承 wanted/撤销栈）`)
  assert((useAppStore.getState().artifactDesignHistory[newSrc]?.undo ?? []).length === 1,
    `撤销栈必须跟着标签搬到新版本（不能静默清空）：${JSON.stringify(useAppStore.getState().artifactDesignHistory[newSrc])}`)
  assert(useAppStore.getState().artifactViewMeta[newSrc]?.version === 4,
    `新标签的版本必须是改稿后的版本：${JSON.stringify(useAppStore.getState().artifactViewMeta[newSrc])}`)
  const tabsNow = useAppStore.getState().tabsByScope['/mock/ws']?.tabs ?? []
  assert(!tabsNow.some((t) => t.kind === 'web' && t.srcPath === srcOf('art_1', 3)),
    `旧版本标签必须被关掉（不能一次改稿留下两个标签）：${JSON.stringify(tabsNow.map((t) => t.srcPath))}`)

  // ===== ⑫ 撤销栈上限 20（新改动清 redo）=====
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  for (let i = 0; i < 25; i++) {
    const r = await useAppStore.getState().applyArtifactDesignOps(srcOf('art_1'), [
      { op: 'setStyle', selector: '#hero', data_src: 'artifacts/landing/index.html:4:3', prop: 'color', value: `rgb(0, 0, ${i})` },
    ])
    assert(r.ok, `第 ${i + 1} 次改稿应成功`)
  }
  h = useAppStore.getState().artifactDesignHistory[srcOf('art_1')]
  assert(h.undo.length === 20, `撤销栈上限 20（不能无限长）：${h.undo.length}`)
  assert(h.redo.length === 0, '新改动必须清空 redo')
  assert(h.undo.at(-1).version === 28, `栈顶是最近一次改稿的版本：${h.undo.at(-1).version}`)

  // ===== ⑬ 无选区 / 设计模式关：没有读模型，也没有面板 =====
  reset()
  selectionInfoReply = null
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  const none = await useAppStore.getState().refreshDesignSelection(srcOf('art_1'))
  assert(none === undefined, `没有单元素选区时读模型必须是 undefined：${JSON.stringify(none)}`)
  assert(useAppStore.getState().artifactSelectionInfo[srcOf('art_1')] === undefined,
    '没有选区不能留下一个假的读模型')
  useAppStore.setState({ artifactDesign: {} })
  calls.evaluate.length = 0
  const off = await useAppStore.getState().refreshDesignSelection(srcOf('art_1'))
  assert(off === undefined && calls.evaluate.length === 0,
    `设计模式没开时不该为读属性唤醒视图：${calls.evaluate.length} 次求值`)

  // ===== ⑭ P1-9 冲突 diff：行构造 / 勾选 / rebase 以 latest 为 base / 放弃 =====
  //
  // 冲突的核心不是"报错"，而是**不丢用户已经打的字**：每一条 op 都要有一行、默认勾上、
  // 能单独取消，重试只发勾中的那些。纯函数部分先单独钉（不经过 store）。
  const conflictOps = [
    { op: 'setText', selector: '#hero', data_src: 'artifacts/landing/index.html:4:3', tag: 'h1', text: 'Hi' },
    { op: 'setStyle', selector: '#hero', data_src: 'artifacts/landing/index.html:4:3', tag: 'h1', prop: 'font-size', value: '32px' },
    { op: 'setStyle', selector: '#hero', data_src: 'artifacts/landing/index.html:4:3', tag: 'h1', prop: 'color', value: '#fff' },
  ]
  const detail3 = [
    { index: 0, latest_text: 'Hello', latest_found: true },
    { index: 1, latest_value: '24px', latest_found: true },
    { index: 2, latest_found: true, latest_absent: true },
  ]
  const rows0 = C.conflictRowsOf(conflictOps, detail3)
  assert(rows0.length === 3 && rows0.every((r) => r.checked),
    `一条 op 一行、默认全勾（默认应用本地改动）：${JSON.stringify(rows0.map((r) => r.checked))}`)
  assert(rows0[0].kind === 'text' && rows0[0].local === 'Hi' && rows0[0].latest === 'Hello',
    `文案行要同时带本地值与最新值：${JSON.stringify(rows0[0])}`)
  assert(rows0[1].kind === 'style' && rows0[1].prop === 'font-size' && rows0[1].latest === '24px',
    `样式行要带属性名与最新值：${JSON.stringify(rows0[1])}`)
  assert(rows0[2].latestAbsent === true, '最新版里没有这条声明要标 latestAbsent（新增 ≠ 空值）')
  assert(rows0[1].key !== rows0[2].key && rows0.every((r) => !!r.tag && !!r.selector),
    `行键要唯一、行里要带 tag/selector：${JSON.stringify(rows0.map((r) => r.key))}`)
  // 没有详情（老 bridge）≠ 元素没了：latestFound=false 且 latestError 为空，文案由面板区分。
  const noDetail = C.conflictRowsOf(conflictOps)
  assert(noDetail.length === 3 && noDetail.every((r) => !r.latestFound && r.latestError === ''),
    `没有详情时不能伪造成"元素没了"：${JSON.stringify(noDetail.map((r) => r.latestFound))}`)
  // 全选 / 全不选 / 单行（取消勾选只影响提交，不改 op 原文）。
  assert(C.setAllConflictRows(rows0, false).every((r) => !r.checked), '全不选')
  assert(C.setAllConflictRows(C.setAllConflictRows(rows0, false), true).every((r) => r.checked), '全选')
  const partRows = C.toggleConflictRow(rows0, rows0[1].key, false)
  assert(C.conflictSelectionOf(partRows).selected === 2 && C.conflictSelectionOf(partRows).total === 3,
    `部分选择要能算出来（已选 2/3）：${JSON.stringify(C.conflictSelectionOf(partRows))}`)
  const partOps = C.conflictOpsOf(partRows)
  assert(partOps.length === 2 && partOps[0].op === 'setText' && partOps[1].prop === 'color',
    `选中的 ops 必须按原顺序（跳过没勾的那条）：${JSON.stringify(partOps)}`)
  assert(C.toggleConflictRow(partRows, rows0[1].key, true)[1].op.value === '32px',
    '取消勾选再勾回来必须还是原来那条 op（不能改写本地值）')
  // rebase 的 base：latest 优先；拿不到 latest 才退回本地 base。
  assert(C.conflictBaseVersionOf({ baseVersion: 3, latestVersion: 7 }) === 7,
    'rebase 必须以 latest 为 base（用本地 base 等于再撞一次同一个冲突）')
  assert(C.conflictBaseVersionOf({ baseVersion: 3, latestVersion: 0 }) === 3,
    '拿不到 latest 时退回本地 base（让服务端判，不编版本号）')
  // 第二次冲突：行重建但勾选沿用（否则"部分应用"失败一次就白选）。
  const carried = C.carryConflictChecks(partRows, C.conflictRowsOf(conflictOps, detail3))
  assert(carried[1].checked === false && carried[0].checked === true,
    `重试失败重建行时必须沿用勾选：${JSON.stringify(carried.map((r) => r.checked))}`)

  // —— store：VERSION_CONFLICT → 冲突现场（本地 base + latest + 逐条行），页面已还原 ——
  const conflictReply = (latest, rows) => ({
    ok: false, error: '这一版已过期', code: 'VERSION_CONFLICT', current_version: latest,
    conflict: { latest_version: latest, rows },
  })
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  const src = srcOf('art_1')
  const ops2 = conflictOps.slice(0, 2)
  designApplyReply = conflictReply(7, detail3.slice(0, 2))
  const badC = await useAppStore.getState().applyArtifactDesignOps(src, ops2)
  assert(!badC.ok && badC.code === 'VERSION_CONFLICT', `冲突要原样回错误码：${JSON.stringify(badC)}`)
  let cf = useAppStore.getState().artifactDesignConflict[src]
  assert(cf && cf.baseVersion === 3 && cf.latestVersion === 7,
    `冲突现场必须记下"本地基于哪版"与 latest（否则重试会撞同一版）：${JSON.stringify(cf)}`)
  assert(cf.rows.length === 2 && cf.rows.every((r) => r.checked),
    `每条本地 op 一行、默认勾选：${JSON.stringify(cf.rows.map((r) => r.checked))}`)
  assert(cf.rows[0].latest === 'Hello' && cf.rows[1].latest === '24px',
    `行里要带服务端回的最新值：${JSON.stringify(cf.rows.map((r) => r.latest))}`)
  assert(cf.rebaseTried === false && cf.error === '', '首次冲突还没重试过（面板要给一次机会）')
  assert((useAppStore.getState().artifactDesignPatches[src] ?? []).length === 0,
    '冲突后页面已还原，乐观补丁记账必须清空')

  // —— rebase：只发勾中的 ops，base = latest，成功清现场 ——
  useAppStore.getState().toggleArtifactDesignConflictRow(src, cf.rows[1].key, false)
  cf = useAppStore.getState().artifactDesignConflict[src]
  assert(cf.rows[1].checked === false && cf.rows[0].checked === true, '取消勾选要落到 store')
  designApplyReply = null
  calls.designApply.length = 0
  const rbOk = await useAppStore.getState().rebaseArtifactDesignConflict(src)
  assert(rbOk.ok && rbOk.version === 8, `rebase 成功应产生新版本：${JSON.stringify(rbOk)}`)
  assert(calls.designApply.length === 1, `rebase 只发一条请求：${calls.designApply.length}`)
  assert(calls.designApply[0].base_version === 7,
    `rebase 的 base_version 必须是 latest（不是本地 3）：${JSON.stringify(calls.designApply[0].base_version)}`)
  assert(calls.designApply[0].ops.length === 1 && calls.designApply[0].ops[0].op === 'setText',
    `只提交勾中的改动（未勾的那条不能偷偷带上）：${JSON.stringify(calls.designApply[0].ops)}`)
  assert(useAppStore.getState().artifactDesignConflict[src] === undefined,
    'rebase 成功必须清掉冲突现场')

  // —— rebase 再冲突：保留面板 + 原因，且只给一次机会 ——
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  designApplyReply = conflictReply(7, detail3.slice(0, 2))
  await useAppStore.getState().applyArtifactDesignOps(src, ops2)
  calls.designApply.length = 0
  const rbBad = await useAppStore.getState().rebaseArtifactDesignConflict(src)
  assert(!rbBad.ok && rbBad.code === 'VERSION_CONFLICT', `重试再冲突要回 VERSION_CONFLICT：${JSON.stringify(rbBad)}`)
  cf = useAppStore.getState().artifactDesignConflict[src]
  assert(!!cf, '重试失败**必须保留面板**（不能把用户挑好的改动丢掉）')
  assert(cf.rebaseTried === true && cf.error !== '', `重试失败要记下原因：${JSON.stringify(cf.error)}`)
  assert(cf.rows.length === 2, `重试失败行不能丢：${JSON.stringify(cf.rows.length)}`)
  const rbAgain = await useAppStore.getState().rebaseArtifactDesignConflict(src)
  assert(!rbAgain.ok && rbAgain.code === 'CONFLICT_RETRY_EXHAUSTED',
    `只重试一次（第二次点不能再发请求）：${JSON.stringify(rbAgain)}`)
  assert(calls.designApply.length === 1, `重试次数必须是 1（实际 ${calls.designApply.length}）`)

  // —— 放弃本地：清现场 + 刷 latest，**不写盘** ——
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  designApplyReply = conflictReply(7, detail3.slice(0, 2))
  await useAppStore.getState().applyArtifactDesignOps(src, ops2)
  calls.designApply.length = 0
  calls.preview.length = 0
  previewLatest = 7
  await useAppStore.getState().discardArtifactDesignConflict(src)
  assert(useAppStore.getState().artifactDesignConflict[src] === undefined, '放弃必须清掉冲突现场')
  assert(calls.designApply.length === 0, `放弃**不写盘**（不能再发 design_apply）：${calls.designApply.length}`)
  assert(calls.preview.length >= 1, '放弃要重新打开预览（否则用户还盯着旧版页面）')
  assert(useAppStore.getState().artifactViewMeta[src]?.version === 7,
    `放弃后 viewMeta 必须前移到 latest：${JSON.stringify(useAppStore.getState().artifactViewMeta[src])}`)
  assert((useAppStore.getState().artifactDesignPatches[src] ?? []).length === 0, '放弃要清乐观补丁记账')

  // —— 撤销遇到冲突**不进**冲突面板（它是"搬栈"，由撤销自己清栈）——
  reset()
  await openAndToggle('art_1')
  inspect({ type: 'inspector_enabled', payload: {} })
  await useAppStore.getState().applyArtifactDesignOps(src, [conflictOps[0]])
  designApplyReply = conflictReply(9, detail3.slice(0, 1))
  const undoBadC = await useAppStore.getState().undoArtifactDesign(src)
  assert(!undoBadC.ok && undoBadC.code === 'VERSION_CONFLICT', '撤销冲突照旧回 VERSION_CONFLICT')
  assert(useAppStore.getState().artifactDesignConflict[src] === undefined,
    '撤销/重做的冲突不该进冲突面板（用户没有"待 rebase 的本地改动"）')

  // —— 钉住 v3 的标签 + 放弃：换到 latest 标签（关旧开新，设计态跟着搬）——
  reset()
  const pinned = srcOf('art_1', 3)
  await useAppStore.getState().openArtifactTab('art_1', { version: 3, quiet: true })
  await useAppStore.getState().toggleArtifactDesign(pinned)
  inspect({ type: 'inspector_enabled', payload: {} })
  designApplyReply = conflictReply(7, detail3.slice(0, 1))
  await useAppStore.getState().applyArtifactDesignOps(pinned, [conflictOps[0]])
  assert(!!useAppStore.getState().artifactDesignConflict[pinned], '钉住标签也要有冲突现场')
  previewLatest = 7
  await useAppStore.getState().discardArtifactDesignConflict(pinned)
  const latestSrc = srcOf('art_1', 7)
  assert(useAppStore.getState().artifactDesignConflict[pinned] === undefined, '放弃要清掉钉住标签的冲突')
  assert(!!useAppStore.getState().artifactDesign[latestSrc]?.wanted,
    `钉住标签放弃后要换到 latest 标签（设计态跟着搬）：${JSON.stringify(useAppStore.getState().artifactDesign[latestSrc])}`)
  assert(useAppStore.getState().artifactViewMeta[latestSrc]?.version === 7,
    `latest 标签的版本必须是 7：${JSON.stringify(useAppStore.getState().artifactViewMeta[latestSrc])}`)
  const tabsAfter = useAppStore.getState().tabsByScope[WS]?.tabs ?? []
  assert(!tabsAfter.some((t) => t.kind === 'web' && t.srcPath === pinned),
    `旧版本标签必须关掉（不能一次放弃留下两个标签）：${JSON.stringify(tabsAfter.map((t) => t.srcPath))}`)

  console.log(`PASS ${pass} 项断言（D0 设计模式状态机 + D2-A 直接操作 + P1-9 冲突 diff）`)
}

main().catch((e) => {
  console.error('FAIL', e instanceof Error ? e.message : e)
  process.exit(1)
})
