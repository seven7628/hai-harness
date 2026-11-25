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
const calls = { preview: [], open: [], openFile: [], rename: [], del: [] }
let previewReply = null
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactPreview: async (req) => {
      calls.preview.push(req)
      // previewReply 可以是函数：画板回退要验"第一次 ENTRY_MISSING、第二次成功"。
      if (typeof previewReply === 'function') return previewReply(req)
      return previewReply ?? { ok: true, url: `http://127.0.0.1:1/art/${req.id}/index.html`, viewToken: 'vt', expiresAt: '2030-01-01T00:00:00Z' }
    },
    embedOpenTarget: async (url, opts) => {
      calls.open.push({ url, opts })
      return { ok: true, state: { targets: [{ id: 'v1', url }], activeId: 'v1' } }
    },
    embedStatus: async () => ({ ready: true, visible: true, attached: true, targets: [], activeId: null }),
    // 改名（U1b 场景 ⑩）：标签标题要跟着改名走，这条链路从 IPC 回执开始验。
    artifactRename: async (req) => { calls.rename.push(req); return { ok: true } },
    // 删除（§27-21）：本条请求也必须带当前 workspace —— 它是「删除永远失败」那个
    // bug 的正身（bridge 的 artifact_cmd_delete 缺 workspace 直接 BAD_REQUEST）。
    artifactDelete: async (req) => { calls.del.push(req); return { ok: true } },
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
const { artifactStalenessOf, artifactTabTitle } = require(tabFile)

// 画板切换的判定（D3-A Slice 6a）同样是纯函数：标签/选中/missing/浮层定位。
const boardFile = join(dir, 'artifactBoards.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/artifactBoards.ts')],
  bundle: true, format: 'cjs', platform: 'node', outfile: boardFile, logLevel: 'silent',
})
const artifactBoards = require(boardFile)

const WS = '/mock/ws'
// 全局产物库根（Phase 2）：`$HOME/.go-code/artifacts`。列表/回执里的 root 就是它。
const ROOT = '/mock/home/.go-code/artifacts'
const ID = 'art_3f9a2c1b'

function reset() {
  calls.preview.length = 0
  calls.open.length = 0
  calls.openFile.length = 0
  calls.rename.length = 0
  calls.del.length = 0
  previewReply = null
  useAppStore.setState({
    workspace: WS,
    activeSessionId: 's1',
    rightExpanded: false,
    artifactViewMeta: {},
    // 列表也要清：标签标题优先取 artifacts.items 的 title（U1b），上一条场景留下的
    // 条目会让下一条场景读到别人的名字。
    artifacts: { items: [], total: 0, loading: false, error: '', q: '', sort: 'updated', type: '', readonly: false },
    toasts: [],
    // 真实的 toast 键是 `toast`（单条）。不清掉会让"这次到底弹没弹"读到上一条。
    toast: null,
    artifactGone: {},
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

  // ===== 场景 5b：标签标题（U1b）=====
  await titleCases(artifactTabTitle)

  // ===== 场景 5c：删除（U1c，workspace 契约 + 局部更新）=====
  await deleteCases()

  // ===== 场景 6：画板切换（D3-A Slice 6a）=====
  await boardTabCases()

  // ===== 场景 7：画板判定/浮层定位（纯函数）=====
  await boardPureCases(artifactBoards)

  console.log(`PASS ${pass} 项断言（U1 产物预览标签 + E4 过期判定 + U1b 标签标题 + U1c 删除 + D3-A 画板切换）`)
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

// —— U1b：标签标题（用户看到的那一行字）——
//
// 这条链坏起来"看起来一切正常"：标签写着「产物 · v2」，而卡片上明明叫「Landing」。
// 三种退化各有各的成因，必须逐条钉住：
//   · 只认打开时写下的 meta → 用户改名后标签永远叫旧名字；
//   · meta 里压根没写 title（从卡片/画板点进来时不带 title）→ 退化成 i18n 的「产物」；
//   · 反过来只认列表 → 列表还没拉到（重启恢复 / 别的会话）时连上次的名字都丢了。
// 条目形状按 Phase 2（全局库）：entry 是全局相对 `<slug>/…`，`workspace` 是**来源**工作区
// （第一次发布时记录，跨工作区发布不覆盖），`root` 是全局库根 —— 卡片上的来源 badge 用它。
const TITLE_ITEM = (title) => ({
  id: ID, title, entry: 'landing/index.html', type: 'html', latest: 3,
  fileCount: 1, totalBytes: 0, coverVersion: 0, coverHash: '',
  workspace: WS, root: ROOT,
})

async function titleCases(tabTitleOf) {
  const FB = '产物'

  // ① 列表里有 title → 「Title · v2」
  assert(tabTitleOf({ srcPath: `artifact:${ID}@v2`, items: [TITLE_ITEM('Landing')], fallback: FB }) === 'Landing · v2',
    '列表里有 title 时标签必须是「Title · v2」')
  // ② 列表还没拉到（重启恢复/别的会话/已删除）→ 退到打开时记下的 meta
  assert(tabTitleOf({ srcPath: `artifact:${ID}@v2`, items: [], meta: { title: 'Studio', version: 4 }, fallback: FB }) === 'Studio · v4',
    '列表没有这条时沿用 meta 的标题，版本认预览回执的 v4（不是 srcPath 钉住的 v2）')
  // ③ 什么都没有 → 旧的 fallback（与 U1 之前逐字一致，版本照旧追加）
  assert(tabTitleOf({ srcPath: `artifact:${ID}@v2`, items: [], fallback: FB }) === '产物 · v2',
    '没有标题时退回 i18n 的「产物」并保留版本后缀')
  assert(tabTitleOf({ srcPath: `artifact:${ID}`, items: [], fallback: FB }) === '产物',
    '跟随 latest（没有版本）时不追加 · vN')
  // ④ 改名 → 已开标签跟着用新 title（meta 里的旧名字不能赢）
  assert(tabTitleOf({ srcPath: `artifact:${ID}@v3`, items: [TITLE_ITEM('Landing 2025')], meta: { title: 'Landing', version: 3 }, fallback: FB }) === 'Landing 2025 · v3',
    '改名后已开标签要显示新 title（meta 是打开那一刻的快照，不能压过当前列表）')
  // ⑤ 空白 title 不算标题（别把「  · v2」摆到标签上）
  assert(tabTitleOf({ srcPath: `artifact:${ID}`, items: [TITLE_ITEM('   ')], meta: { title: 'Studio' }, fallback: FB }) === 'Studio',
    '列表里的空白 title 要跳过，继续往下退')
  // ⑥ 普通 web / 文件标签不受影响（本函数当场让位给各自 provider）
  assert(tabTitleOf({ srcPath: 'file:///ws/a.html', items: [TITLE_ITEM('Landing')], fallback: FB }) === undefined,
    '非产物标签必须返回 undefined（文件名/页面标题的规则不归这里管）')

  // ⑦ store 侧：opts.title 缺省时也要把**当前列表的 title**写进 meta —— 否则 meta 为空，
  //    标签就退化成「产物」（这条 bug 的另一半）。
  reset()
  useAppStore.setState({ artifacts: { ...useAppStore.getState().artifacts, items: [TITLE_ITEM('Landing')] } })
  await useAppStore.getState().openArtifactTab(ID, { version: 3 })
  const metaA = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v3`]
  assert(metaA?.title === 'Landing',
    `不带 title 打开时 meta 要从当前列表补上标题（否则标签退化成「产物」）：实际 ${JSON.stringify(metaA)}`)

  // ⑧ 改名后再重开（刷新/唤醒/改稿）→ meta 跟着新名字走，不是上次的旧快照
  useAppStore.setState({ artifacts: { ...useAppStore.getState().artifacts, items: [TITLE_ITEM('Landing 2025')] } })
  await useAppStore.getState().openArtifactTab(ID, { version: 3 })
  const metaB = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v3`]
  assert(metaB?.title === 'Landing 2025',
    `改名后重开必须写新 title（否则 meta 把旧名字钉死）：实际 ${JSON.stringify(metaB)}`)

  // ⑨ 列表拉不到时重开 → 沿用上次的标题（不能把已有名字抹成空）
  useAppStore.setState({ artifacts: { ...useAppStore.getState().artifacts, items: [] } })
  await useAppStore.getState().openArtifactTab(ID, { version: 3 })
  const metaC = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v3`]
  assert(metaC?.title === 'Landing 2025',
    `列表为空时重开要沿用上次的标题（不能被清成空串）：实际 ${JSON.stringify(metaC)}`)

  // ⑩ 改名（renameArtifact）必须换**新引用**：RightPanel 的订阅按引用比较，原地改字段
  //    不会触发重渲 —— 那样标签会一直停在旧名字上（provider 读得再对也没人问它）。
  useAppStore.setState({ artifacts: { ...useAppStore.getState().artifacts, items: [TITLE_ITEM('Landing 2025')] } })
  const itemsBefore = useAppStore.getState().artifacts.items
  const renamed = await useAppStore.getState().renameArtifact(ID, 'Landing 2026')
  assert(renamed.ok && calls.rename[0]?.title === 'Landing 2026',
    `改名要真的发给 bridge：实际 ${JSON.stringify(calls.rename)}`)
  // ⑩b 请求里必须带**当前工作区**：产物库已经是全局的（`<root>/<slug>/…`），但写类命令仍要
  //     workspace 做审计/预览会话；artifact_cmd_rename 缺 workspace 直接 BAD_REQUEST ——
  //     少这一个字段，用户看到的就是「改名/删除失败：workspace 为空（产物命令必须绑定工作区）」。
  assert(calls.rename[0]?.workspace === useAppStore.getState().workspace,
    `改名请求必须带当前 workspace（缺了 bridge 必回 BAD_REQUEST）：实际 ${JSON.stringify(calls.rename[0])}`)
  assert(useAppStore.getState().artifacts.items !== itemsBefore,
    '改名必须换新的 items 引用（原地改字段的话订阅不触发，标签不会重渲）')
  // ⑪ 改名后**不重开**，标签就该显示新 title（meta 里还是旧名字，这是这条 bug 的正身）
  assert(tabTitleOf({
    srcPath: `artifact:${ID}@v3`,
    items: useAppStore.getState().artifacts.items,
    meta: useAppStore.getState().artifactViewMeta[`artifact:${ID}@v3`],
    fallback: FB,
  }) === 'Landing 2026 · v3', '改名后（不重开标签）直接显示新 title')
}

// —— U1c：删除（store 侧，§27-21）——
//
// 与改名同一条契约：**workspace 必填**。这条 bug 的现场是「卡片还在 + toast 一句
// 『删除失败：workspace 为空（产物命令必须绑定工作区）』」—— 渲染层少传一个字段，
// bridge 在 artifactWorkspace 就 return 了，磁盘上一条命令都没执行。
//
// 要钉住的三件事：① 请求带的是**当前**工作区；② 成功后只摘掉被删的那一张（total 同步）；
// ③ 没有工作区时**不发请求**（静默发空串 = 把契约错误甩给用户去看 bridge 文案）。
async function deleteCases() {
  const other = 'art_1111aaaa'
  reset()
  useAppStore.setState({
    artifacts: {
      ...useAppStore.getState().artifacts,
      items: [TITLE_ITEM('Landing'), { ...TITLE_ITEM('Studio'), id: other }],
      total: 2,
    },
  })
  const del = await useAppStore.getState().deleteArtifact(ID, true)
  assert(del.ok === true, `删除要成功：实际 ${JSON.stringify(del)}`)
  assert(calls.del[0]?.workspace === useAppStore.getState().workspace,
    `删除请求必须带当前 workspace（缺了 bridge 必回 BAD_REQUEST）：实际 ${JSON.stringify(calls.del[0])}`)
  assert(calls.del[0]?.id === ID && calls.del[0]?.deleteFiles === true,
    `删除请求的 id / deleteFiles 要透传（用户勾了「同时删除源码」）：实际 ${JSON.stringify(calls.del[0])}`)
  const afterDel = useAppStore.getState().artifacts
  assert(afterDel.items.length === 1 && afterDel.items[0]?.id === other && afterDel.total === 1,
    `删除后只摘掉这一张、total 同步减一：实际 ${JSON.stringify({ items: afterDel.items.map((i) => i.id), total: afterDel.total })}`)

  // 默认不删源码：不勾选时请求里必须是显式 false（旧的 undefined 会被 bridge 当成 false，
  // 但让「勾没勾」在请求里可见，才能在 mock/bridge 漂移时立刻发现）。
  reset()
  useAppStore.setState({ artifacts: { ...useAppStore.getState().artifacts, items: [TITLE_ITEM('Landing')], total: 1 } })
  await useAppStore.getState().deleteArtifact(ID)
  assert(calls.del[0]?.deleteFiles === false,
    `没勾「同时删除源码」时请求必须显式 false：实际 ${JSON.stringify(calls.del[0])}`)

  // 没有工作区 → 当场失败，**不**发请求（与 refreshArtifacts 的「未选择工作区」同一口径）
  reset()
  useAppStore.setState({ workspace: '' })
  const noWsDel = await useAppStore.getState().deleteArtifact(ID)
  const noWsRename = await useAppStore.getState().renameArtifact(ID, 'Landing 2027')
  assert(noWsDel.ok === false && noWsDel.error === '没有工作区',
    `没有工作区时删除要给一句人话，而不是空 workspace 请求：实际 ${JSON.stringify(noWsDel)}`)
  assert(noWsRename.ok === false && noWsRename.error === '没有工作区',
    `没有工作区时改名同样要短路：实际 ${JSON.stringify(noWsRename)}`)
  assert(calls.del.length === 0 && calls.rename.length === 0,
    `没有工作区时一条命令都不该发出去：实际 ${JSON.stringify({ del: calls.del, rename: calls.rename })}`)
  reset()
}

// —— D3-A Slice 6a：画板切换（store 侧）——
//
// 这条链的失败模式同样全是"看起来没坏"：
//   · entry 没送到 bridge → 预览停在默认板（用户以为"切了没生效"）；
//   · 切板改变了 srcPath → 同一产物多出一条标签（撞上视图池上限才发现）；
//   · 重开（刷新/唤醒/改稿）不沿用 entry → 用户切到 pricing 后一改稿又跳回首页；
//   · 画板被删后停在宿主 404 文本 → "预览坏了"，没有任何线索指向"这块板没了"。
const BOARD_A = 'studio/boards/home.html'
const BOARD_B = 'studio/boards/pricing.html'
const BOARDS = [
  { id: 'home', title: '首页', order: 0, entry: BOARD_A },
  { id: 'pricing', title: '定价', order: 1, entry: BOARD_B },
]
const designReply = (board) => ({
  mode: 'full', reason: 'DESIGN_OK', editable: true, entry: BOARD_A, type: 'design',
  partial: false, max_elements: 8, board, boards: BOARDS,
})

async function boardTabCases() {
  const open = () => useAppStore.getState().openArtifactTab

  // 6a：带 entry 打开 → 请求带 entry、身份不变、选择落到 meta
  reset()
  previewReply = (req) => ({
    ok: true, url: `http://127.0.0.1:1/art/${req.id}/boards/pricing.html`,
    viewToken: 'vt', expiresAt: '2030-01-01T00:00:00Z', version: 4, versionId: 'vid4', design: designReply('pricing'),
  })
  const r6 = await open()(ID, { version: 4, entry: BOARD_B, title: 'Studio' })
  assert(r6.ok, `切画板应成功，实际 ${JSON.stringify(r6)}`)
  assert(calls.preview.length === 1, `切画板只该取一次预览首跳（实际 ${calls.preview.length} 次）`)
  assert(calls.preview[0].entry === BOARD_B,
    `画板入口必须随请求下发给 bridge（否则预览停在默认板）：实际 ${JSON.stringify(calls.preview[0])}`)
  assert(calls.open.length === 1 && calls.open[0].opts.srcPath === `artifact:${ID}@v4`,
    `切画板不得改变视图池身份（否则同一产物会多出第二个标签）：实际 ${JSON.stringify(calls.open[0]?.opts)}`)
  const metaA = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v4`]
  assert(metaA?.entry === BOARD_B, `选中的画板要按 srcPath 记下来（刷新/重开都靠它）：实际 ${JSON.stringify(metaA)}`)
  assert(metaA?.title === 'Studio' && metaA?.version === 4,
    `标签标题/版本不能因为切画板而丢：实际 ${JSON.stringify(metaA)}`)

  // 6b：不带 entry 重开（刷新/唤醒/改稿重开）→ 沿用上次选中的画板
  //     这里**不能** reset：要验的正是"同一个 srcPath 上记住的选择"。
  calls.preview.length = 0
  calls.open.length = 0
  previewReply = (req) => ({
    ok: true, url: `http://127.0.0.1:1/art/${req.id}/boards/pricing.html`,
    version: 4, design: designReply('pricing'),
  })
  await open()(ID, { version: 4 })
  assert(calls.preview[0].entry === BOARD_B,
    `重开必须沿用上次选中的画板（否则"切了板又自己跳回去"）：实际 ${JSON.stringify(calls.preview[0])}`)
  const metaB = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v4`]
  assert(metaB?.title === 'Studio', `重开不带 title 时沿用上次标题（否则标签名退化成"产物"）：实际 ${JSON.stringify(metaB)}`)

  // 6c：显式切回默认入口（entry: ''）→ 请求不带 entry，meta 清空
  reset()
  previewReply = { ok: true, url: 'http://127.0.0.1:1/art/x/index.html', version: 4, design: designReply('') }
  await open()(ID, { version: 4, entry: '' })
  assert(!('entry' in calls.preview[0]), `切回默认入口时不该把 entry 写进请求：实际 ${JSON.stringify(calls.preview[0])}`)
  const metaC = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v4`]
  assert(metaC?.entry === '', `切回默认入口要显式写空串（不是"键不存在"）：实际 ${JSON.stringify(metaC)}`)

  // 6d：选中的画板没了（ENTRY_MISSING）→ 退回默认入口 + 明确说明，不停在 404
  reset()
  previewReply = (req) => (req.entry
    ? { ok: false, error: `${req.entry} not found`, code: 'ENTRY_MISSING' }
    : { ok: true, url: 'http://127.0.0.1:1/art/x/index.html', version: 4, design: designReply('') })
  const r6d = await open()(ID, { version: 4, entry: BOARD_B })
  assert(r6d.ok === true, `画板被删时应退回默认入口打开，而不是整条失败：实际 ${JSON.stringify(r6d)}`)
  assert(calls.preview.length === 2, `应恰好重试一次（首次带 entry、失败后不带）：实际 ${calls.preview.length} 次`)
  assert(calls.preview[0].entry === BOARD_B && !('entry' in calls.preview[1]),
    `重试必须是"不带 entry"的默认入口：实际 ${JSON.stringify(calls.preview.map((c) => c.entry))}`)
  const toast6d = useAppStore.getState().toast
  assert(/不在了|gone/i.test(String(toast6d?.msg ?? '')),
    `画板消失必须给出说法（否则用户只看到一块别的板）：实际 ${JSON.stringify(toast6d)}`)
  assert(/定价/.test(String(toast6d?.msg ?? '')), `提示里要指名是哪块板（从旧 boards 列表取标题）：实际 ${JSON.stringify(toast6d)}`)
  const metaD = useAppStore.getState().artifactViewMeta[`artifact:${ID}@v4`]
  assert(metaD?.entry === '', `失效的画板选择必须清掉（否则每次重开都白跑一次失败请求）：实际 ${JSON.stringify(metaD)}`)
  assert(calls.open.length === 1, `退回默认入口后仍只开一个视图（实际 ${calls.open.length} 次）`)

  // 6e：默认入口本身缺失（没有选画板）→ 不重试，直接失败
  reset()
  previewReply = { ok: false, error: 'entry missing', code: 'ENTRY_MISSING' }
  const r6e = await open()(ID, { version: 4, quiet: true })
  assert(r6e.ok === false && calls.preview.length === 1,
    `没有选画板时不该重试第二次（实际 ${calls.preview.length} 次）`)
}

// —— D3-A Slice 6a：判定与浮层定位（纯函数）——
async function boardPureCases(lib) {
  const { boardLabel, boardSelectionOf, boardSwitcherMode, placeBoardPopover, entryLabel, sameEntry } = lib
  const B = [
    { id: 'home', title: '首页', entry: BOARD_A },
    { id: 'pricing', entry: BOARD_B },
  ]
  // 形态：0 块不画、1 块静态 chip、2 块以上才给切换器
  assert(boardSwitcherMode(undefined) === 'none' && boardSwitcherMode([]) === 'none',
    '没有画板信息时不渲染任何控件（老 bridge 也要安静）')
  assert(boardSwitcherMode([B[0]]) === 'chip', '单板退化成静态 chip（点开只有一项的菜单是噪音）')
  assert(boardSwitcherMode(B) === 'menu', '多板才给切换器')
  // 标签：title 优先，缺省回 id（design.json 是标注，缺了也要能显示）
  assert(boardLabel(B[0]) === '首页' && boardLabel(B[1]) === 'pricing' && boardLabel(undefined) === '',
    '画板名 = 标题 || id（缺标题不能显示空按钮）')
  assert(entryLabel('studio/boards/pricing.html') === 'pricing', '入口兜底名 = 文件名去扩展名')
  // 选中：entry（意图）优先于 bridge 的 boardId；入口不在清单 → missing
  assert(boardSelectionOf(B, BOARD_B, 'home').active?.id === 'pricing',
    'entry 是用户意图，优先于上一次打开留下的 boardId')
  assert(boardSelectionOf(B, '', 'home').active?.id === 'home', '没有 entry 时按 boardId 认当前板')
  assert(boardSelectionOf(B, 'studio/boards/gone.html', '').missing === true,
    '入口不在清单 → missing（UI 说明原因，而不是让勾无处可落）')
  assert(boardSelectionOf([], 'studio/boards/gone.html', '').missing === false,
    '没有画板清单时不说"板没了"（老 bridge 的 boards 为空，那是未知不是消失）')
  // 路径归一化：两种写法指向同一个文件
  assert(sameEntry('./x/boards/a.html', 'x//boards/a.html'),
    '入口比较要归一化（bridge 两种写法都认，前端别把同一块板当成两块）')
  // 浮层定位
  const vp = { width: 1400, height: 900 }
  const anchor = { left: 900, top: 40, right: 1040, bottom: 68 }
  const down = placeBoardPopover(anchor, { width: 248, height: 220 }, vp)
  assert(down.placement === 'down' && down.top === 74 && down.left === 900,
    `空间足够时贴着锚点向下展开：实际 ${JSON.stringify(down)}`)
  const edge = placeBoardPopover({ left: 1350, top: 40, right: 1390, bottom: 68 }, { width: 248, height: 220 }, vp)
  assert(edge.left === vp.width - 8 - 248,
    `贴右边缘要夹回视口（右侧栏默认就在右边）：实际 ${JSON.stringify(edge)}`)
  const up = placeBoardPopover({ left: 100, top: 800, right: 200, bottom: 828 }, { width: 248, height: 220 }, vp)
  assert(up.placement === 'up' && up.top === 800 - 6 - 220,
    `下方放不下要翻到上方（面板被压矮时）：实际 ${JSON.stringify(up)}`)
  const tall = placeBoardPopover({ left: 100, top: 100, right: 200, bottom: 128 }, { width: 248, height: 400 }, { width: 1400, height: 300 })
  assert(tall.maxHeight === 300 - 8 - 134,
    `上下都放不下时按可用高度钳制（菜单内部滚动，绝不溢出视口）：实际 ${JSON.stringify(tall)}`)
}
