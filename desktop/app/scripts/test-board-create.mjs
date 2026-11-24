#!/usr/bin/env node
// 多画布 MVP 的纯函数验收（Node 直接跑，不需要浏览器/Electron）：lib/boardCreate.ts。
//
// 钉三件事：
//   ① `buildCanvasDoc` 造出来的**就是** Go 的 BoardDoc 线上形状：schema 2、一个 kind=artifact
//      节点、frame 收在对象里、artifact 引用四个字段齐全、display=snapshot、没有渲染侧的
//      type/x/y 平铺字段（Go 的 ValidateBoardDoc 是 DisallowUnknownFields，多一个就 BAD_REQUEST）；
//   ② 版本归一化：>0 钉住、0 = 跟随最新、负数/NaN 归 0（负版本会被 Go 拒，NaN 会序列化成 null）；
//   ③ `createCanvas` 把文档原样交给 transport（标题 + 节点），失败路径不吞错。
//
// 用法：cd desktop/app && npm run test:board-create
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const src = join(__dirname, '..', 'src')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }

// localStorage 垫片：store / i18n 模块求值时会读偏好。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// boardCreate 只从 '../transport' 取 getTransport：换成可控桩，测试就能断言"发出去的请求"。
// （只桩 boardCreate 这一条边；store 内部那条边仍走真实实现，互不影响。）
const transportStub = {
  name: 'board-create-transport-stub',
  setup(b) {
    b.onResolve({ filter: /^\.\.\/transport$/ }, (args) => {
      if (!args.importer.endsWith('/src/lib/boardCreate.ts')) return null
      return { path: 'board-create-transport', namespace: 'board-create-stub' }
    })
    b.onLoad({ filter: /.*/, namespace: 'board-create-stub' }, () => ({
      contents: 'exports.getTransport = () => globalThis.__CANVAS_TRANSPORT__',
      loader: 'js',
    }))
  },
}

// 品牌资源（?raw/?url/?no-inline）在 Node 里没有意义：给空串。
const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

// 一个 bundle、一份模块实例：boardCreate 与 useAppStore 必须共用同一个 store
// （分两次打包会得到两份 zustand 状态，setState 写不到被测代码里）。
const dir = mkdtempSync(join(tmpdir(), 'board-create-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export { buildCanvasDoc, createCanvas, openCanvas, resolveCanvasList, shouldCloseArtifactsAfterCreate, canvasLabel } from ${JSON.stringify(join(src, 'lib/boardCreate.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
].join('\n'))
const outfile = join(dir, 'board-create.cjs')
await build({
  entryPoints: [entry],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  plugins: [transportStub, assetPlugin],
})
const app = require(outfile)

const NODE_REF = { artifactId: 'art_0123456789abcdef', version: 3, entry: 'artifacts/landing/index.html' }

function docCases() {
  const doc = app.buildCanvasDoc({ title: '落地页 · 画布', ...NODE_REF })
  assert(doc.schema === 2, 'schema 必须是当前版（2）')
  assert(doc.title === '落地页 · 画布', '标题原样写进文档')
  assert(Array.isArray(doc.nodes) && doc.nodes.length === 1, '只含一个节点')
  assert(Array.isArray(doc.edges) && doc.edges.length === 0, 'edges 是空数组（不是缺字段）')
  const n = doc.nodes[0]
  assert(n.kind === 'artifact', '节点判别键是 kind=artifact')
  assert(JSON.stringify(n.frame) === JSON.stringify({ x: 80, y: 80, w: 400, h: 250 }),
    'frame = 80,80,400,250（按缺省桌面视口比例，首张整页图回来后由 store 调成整页比例）')
  assert(JSON.stringify(n.artifact.viewport) === JSON.stringify({ w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }),
    '新画布节点带缺省桌面视口（整页 1x）')
  assert(n.artifact.artifactId === NODE_REF.artifactId, 'artifactId 原样')
  assert(n.artifact.version === 3, 'version 钉在 3')
  assert(n.artifact.entry === NODE_REF.entry, 'entry 原样')
  assert(n.artifact.display === 'snapshot', 'display 默认 snapshot')
  // 线上形状：渲染侧的 type / 平铺 x/y 都不许出现（Go 的 DisallowUnknownFields 会拒）。
  for (const k of ['type', 'x', 'y', 'w', 'h']) {
    assert(!(k in n), `节点不许带渲染侧字段 ${k}`)
  }
  const keys = Object.keys(n).sort().join(',')
  assert(keys === 'artifact,frame,id,kind', `节点键集 = ${keys}`)
  assert(/^n_[0-9a-z]+_[0-9a-z]{1,4}$/.test(n.id), `节点 id 形状（收到 ${n.id}）`)

  // id 唯一：两块画布同名同节点引用也不能撞 id。
  const a = app.buildCanvasDoc({ title: 'A', ...NODE_REF })
  const b = app.buildCanvasDoc({ title: 'B', ...NODE_REF })
  assert(a.nodes[0].id !== b.nodes[0].id, '两次构造的节点 id 不重复')
}

function versionCases() {
  const v = (x) => app.buildCanvasDoc({ title: '', ...NODE_REF, version: x }).nodes[0].artifact.version
  assert(v(0) === 0, '0 = 跟随最新')
  assert(v(-2) === 0, '负版本归 0（Go 拒负版本）')
  assert(v(Number.NaN) === 0, 'NaN 归 0（否则序列化成 null）')
  assert(v(2.9) === 2, '小数向下取整')
  assert(v('4') === 4, '数字字符串也能用')
  const empty = app.buildCanvasDoc({ title: '', artifactId: '', version: 0, entry: '' })
  assert(empty.nodes[0].artifact.artifactId === '', '空引用原样保留（校验交给 bridge）')
}

function artifactsPageCases() {
  // 产物页「新建画布」的成败分支：成功关页（否则 Board 被全屏产物页盖住），失败留页。
  assert(app.shouldCloseArtifactsAfterCreate({ ok: true }) === true, '新建画布成功 → 关闭产物页')
  assert(app.shouldCloseArtifactsAfterCreate({ ok: false }) === false, '新建画布失败 → 留在产物页')
  assert(app.shouldCloseArtifactsAfterCreate({ ok: false, error: 'boom' }) === false, '失败带 error 也不关页')
}

function labelCases() {
  const untitled = '未命名画布'
  const L = (o) => app.canvasLabel({ fallback: untitled, ...o })

  // P1：当前画布改的是 Board 文档标题（顶栏就地编辑），产物标题不会跟着变。
  assert(L({ current: true, docTitle: '产品评审', artifactTitle: '未命名画布' }) === '产品评审',
    '当前画布优先显示文档标题（不是旧产物名）')
  assert(L({ current: true, docTitle: '  Board E2E 标题  ', artifactTitle: 'Board' }) === 'Board E2E 标题',
    '文档标题首尾空白被修剪')
  assert(L({ current: true, docTitle: '', artifactTitle: '未命名画布' }) === '未命名画布',
    '文档标题为空 → 回退产物标题')
  assert(L({ current: true, docTitle: '   ', artifactTitle: '' }) === untitled,
    '文档标题只有空白 → 回退「未命名画布」，不显示空白')
  assert(L({ current: true }) === untitled, '两个标题都缺 → 未命名画布')

  // 其它画布没有文档标题可读：仍用列表里的产物标题，当前板的文档标题不能串过去。
  assert(L({ current: false, docTitle: '产品评审', artifactTitle: '另一块画布' }) === '另一块画布',
    '其它画布仍显示产物标题（不串当前板的文档标题）')
  assert(L({ current: false, docTitle: '产品评审', artifactTitle: '' }) === untitled,
    '其它画布没有产物标题 → 未命名画布')
}

function listCases() {
  const art = (id, type, title) => ({
    id, type, title, entry: `artifacts/${id}/board.json`, latest: 1, fileCount: 1, totalBytes: 1,
    coverVersion: 0, coverHash: '', updatedAt: '', entryMissing: false,
  })
  const boards = [art('art_board1', 'board', '画布一'), art('art_board2', 'board', '画布二')]
  // 缺陷场景：产物页按类型筛成 HTML，artifacts.items 里一块 Board 都没有。
  const pageItems = [art('art_page', 'html', '页面')]

  const own = app.resolveCanvasList(boards, pageItems)
  assert(own.length === 2 && own[0].id === 'art_board1', '切换器自己的 Board 列表不受产物页筛选影响')
  assert(own === boards, '自己的列表原样返回（不在渲染期复制）')

  // 拉取失败（null）才回退：仍然只取 Board，HTML 不会混进画布菜单。
  const fallback = app.resolveCanvasList(null, [...pageItems, ...boards])
  assert(fallback.length === 2 && fallback.every((b) => b.type === 'board'), '回退列表仍按 type=board 过滤')
  assert(fallback.map((b) => b.id).join(',') === 'art_board1,art_board2', '回退列表保留 Board 顺序')

  // 成功但空列表：不拿页面列表充数（空态显示「暂无画布」）。
  assert(app.resolveCanvasList([], pageItems).length === 0, '空列表就是空（不回退）')
}

async function createCases() {
  const calls = []
  let reply = { ok: false, error: 'boom', code: 'BAD_REQUEST' }
  globalThis.__CANVAS_TRANSPORT__ = {
    artifactBoardCreate: async (req) => { calls.push(req); return reply },
  }
  const store = app.useAppStore
  const toasts = []
  store.setState({ showToast: (msg, kind) => { toasts.push({ msg, kind }) } })

  // 没有工作区：不发请求，直接失败 + toast（不猜一个空 workspace 去换误导性错误）。
  store.setState({ workspace: '' })
  const noWs = await app.createCanvas()
  assert(noWs.ok === false, '没有工作区时 createCanvas 失败')
  assert(calls.length === 0, '没有工作区时不发 artifactBoardCreate')

  // 有工作区 + 带节点：请求里是"标题 + 一份只含该节点的 BoardDoc"。
  store.setState({ workspace: '/ws' })
  const r = await app.createCanvas({ title: '落地页 · 画布', node: NODE_REF })
  assert(r.ok === false && r.error.includes('boom'), 'transport 失败要原样带回 error')
  assert(calls.length === 1, '有工作区时发一次 artifactBoardCreate')
  const req = calls[0]
  assert(req.workspace === '/ws', 'workspace 来自 store')
  assert(req.title === '落地页 · 画布', '标题透传')
  assert(req.board && req.board.schema === 2, 'board 是完整文档（schema 2）')
  assert(req.board.nodes.length === 1 && req.board.nodes[0].artifact.artifactId === NODE_REF.artifactId, 'board 里就是那个产物节点')
  assert(toasts.length >= 1 && toasts[toasts.length - 1].kind === 'error', '失败要 toast')

  // 空白画布：显式写一份带 title 的 schema 2 空板（P0-A 起不再依赖 bridge 默认空板），标题缺省「未命名画布」。
  calls.length = 0
  await app.createCanvas()
  assert(calls.length === 1 && calls[0].board && calls[0].board.schema === 2, '空白画布带合法 schema 2 空板')
  assert(Array.isArray(calls[0].board.nodes) && calls[0].board.nodes.length === 0, '空白画布的 nodes 为空')
  assert(calls[0].title === '未命名画布', `缺省标题（收到 ${calls[0].title}）`)

  // openCanvas 是动作（真正的打开链路依赖宿主 bridge，不在 Node 里跑）。
  assert(typeof app.openCanvas === 'function', 'openCanvas 导出')
}

async function main() {
  console.log('多画布 MVP（lib/boardCreate）')
  docCases()
  versionCases()
  artifactsPageCases()
  labelCases()
  listCases()
  await createCases()
  console.log(`\n全部通过（${pass} 项）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
})
