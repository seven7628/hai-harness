#!/usr/bin/env node
// 板级评论（P2-D，契约 §2）的验收：**纯模型 + store**。
//
// 两段：
//   A. lib/boardComments.ts + lib/board.ts 的纯函数 —— 校验 / 增删改 / 编号 / 居中 / 往返；
//   B. useBoardStore 的真实 store —— 每个文档动作 = 一次 commitBoard（一条历史 + 一次保存），
//      临时态（草稿 / 模式 / 卡片）不产生历史、不排保存。
//
// 为什么 store 也要打：这一轮的坑几乎都在"哪一步进历史、哪一步落盘"上（空历史、双历史、
// 打字即保存）。纯函数证明不了这些，e2e 又太贵（要起 Electron）。
//
// 用法：cd desktop/app && npm run test:board-comments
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
const realSetTimeout = global.setTimeout

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
// 键序无关的比较：往返断言关心的是"内容一样"，不是"字段顺序一样"。
const canon = (v) => (Array.isArray(v) ? v.map(canon)
  : v && typeof v === 'object' ? Object.fromEntries(Object.keys(v).sort().map((k) => [k, canon(v[k])]))
    : v)
const eq = (a, b, m) => {
  if (JSON.stringify(canon(a)) === JSON.stringify(canon(b))) return ok(m)
  throw new Error(`断言失败: ${m}（${JSON.stringify(canon(a))} ≠ ${JSON.stringify(canon(b))}）`)
}

// ============================ A. 纯模型 ============================

const dir = mkdtempSync(join(tmpdir(), 'board-comments-'))
await build({
  entryPoints: [
    join(src, 'lib/board.ts'),
    join(src, 'lib/boardComments.ts'),
  ],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const bd = require(join(dir, 'board.cjs'))
const cm = require(join(dir, 'boardComments.cjs'))

// —— 夹具 ——
const AT = 1763000000000 // 固定时间基（2026-11-13 左右），让编号/往返可复现
const c1 = (over = {}) => ({ id: 'c_1', x: 100, y: 200, body: '这里留白太多', createdAt: AT, ...over })

console.log('\n[1/6] 常量与形状')
eq(bd.BOARD_SCHEMA, 3, '当前 schema = 3（写入口径）')
eq(bd.BOARD_READABLE_SCHEMAS, [1, 2, 3], '读 1 / 2 / 3（旧板必须继续打开）')
eq(bd.BOARD_SCHEMA_COMMENTS, 3, 'comments 进入 schema 的版本 = 3')
eq([bd.BOARD_MAX_COMMENTS, bd.BOARD_COMMENT_BODY_MAX, bd.BOARD_COMMENT_AUTHOR_MAX, bd.BOARD_COMMENT_ID_MAX, bd.BOARD_COMMENT_COORD_MAX],
  [200, 2000, 80, 64, 1e7], '上限与 Go 侧一一对应（200 / 2000 / 80 / 64 / 1e7）')
assert(bd.BOARD_COMMENT_ID_RE.test('c_1-A') && !bd.BOARD_COMMENT_ID_RE.test('c 1') && !bd.BOARD_COMMENT_ID_RE.test('评论'),
  'id 只认 [A-Za-z0-9_-]（进 DOM 的 data 属性与选择器）')
assert(bd.BOARD_COMMENT_ID_RE.test('a'.repeat(64)) && !bd.BOARD_COMMENT_ID_RE.test('a'.repeat(65)),
  'id 长度 1..64')

console.log('\n[2/6] addComment：正文 / 坐标 / 作者 / 上限')
{
  const empty = []
  const r = cm.addComment(empty, { x: 120.456, y: -40 }, { body: '  这里再紧一点  ', author: ' 阿珂 ', at: AT })
  assert(r.ok && r.changed, '合法输入加得上')
  assert(empty.length === 0, '不改入参（纯函数）')
  const c = r.comments[0]
  eq([c.body, c.author, c.x, c.y, c.createdAt], ['这里再紧一点', '阿珂', 120.46, -40, AT], '正文/作者 trim，坐标收敛到 0.01')
  assert(cm.commentIDOK(c.id), `自动生成的 id 合法（${c.id}）`)
  assert(cm.commentListIssue(r.comments) === null, '加完的整表能过 commentListIssue')
}
{
  const a = cm.addComment([], { x: 0, y: 0 }, { body: 'a', at: AT })
  const b = cm.addComment(a.comments, { x: 0, y: 0 }, { body: 'b', at: AT })
  assert(a.comments[0].id !== b.comments[1].id, '同一毫秒的两条评论 id 不冲突')
  assert(cm.nextCommentID(a.comments, AT) === b.comments[1].id, 'id 生成是确定性的（可复现，e2e/日志能对上）')
}
{
  eq(cm.addComment([], { x: 0, y: 0 }, { body: '   ', at: AT }), { ok: false, error: 'empty-body' }, '空正文（含全空白）拒绝')
  eq(cm.addComment([], { x: 0, y: 0 }, { body: '字'.repeat(2001), at: AT }), { ok: false, error: 'body-too-long' }, '正文 2001 字符拒绝')
  eq(cm.addComment([], { x: 0, y: 0 }, { body: '字'.repeat(2000), at: AT }).ok, true, '正文恰好 2000 字符可以')
  eq(cm.addComment([], { x: 0, y: 0 }, { body: 'a', at: AT, author: 'a'.repeat(81) }), { ok: false, error: 'author-too-long' },
    '作者 81 字符拒绝')
  eq(cm.addComment([], { x: 1e7 + 1, y: 0 }, { body: 'a', at: AT }), { ok: false, error: 'invalid-coord' }, 'x 超 1e7 拒绝')
  eq(cm.addComment([], { x: 0, y: 0 }, { body: 'a', at: 0 }), { ok: false, error: 'invalid-time' }, 'createdAt = 0 拒绝')
  eq(cm.addComment([], { x: 0, y: 0 }, { body: 'a', at: AT, id: 'a b' }), { ok: false, error: 'invalid-id' }, '非法 id 拒绝')
  eq(cm.addComment([c1()], { x: 0, y: 0 }, { body: 'a', at: AT, id: 'c_1' }), { ok: false, error: 'invalid-id' }, '重复 id 拒绝')
  const full = Array.from({ length: 200 }, (_, i) => c1({ id: `c_${i}`, createdAt: AT + i }))
  eq(cm.addComment(full, { x: 0, y: 0 }, { body: 'a', at: AT + 999 }), { ok: false, error: 'too-many' }, '满 200 条后拒绝第 201 条')
  eq(cm.addComment(Array.from({ length: 199 }, (_, i) => c1({ id: `c_${i}`, createdAt: AT + i })),
    { x: 0, y: 0 }, { body: 'a', at: AT + 999 }).ok, true, '第 200 条可以加')
}
{
  const r = cm.addComment([], { x: 10, y: 20, nodeId: 'n1' }, { body: '锚在这张卡上', at: AT })
  eq(r.comments[0].nodeId, 'n1', '恰好选中一个节点时记下 nodeId')
  const noAnchor = cm.addComment([], { x: 10, y: 20, nodeId: '  ' }, { body: 'a', at: AT })
  assert(!('nodeId' in noAnchor.comments[0]), '空锚点归一化成缺省（不写空串）')
}

console.log('\n[3/6] 改正文 / 解决 / 重开 / 删除：无变化不产生历史')
{
  const base = [c1(), c1({ id: 'c_2', createdAt: AT + 10, body: '已改' })]
  eq(cm.updateCommentBody(base, 'c_1', '  改好的正文 '), { ok: true, comments: [c1({ body: '改好的正文' }), base[1]], changed: true },
    '改正文 trim 后写回')
  eq(cm.updateCommentBody(base, 'c_1', '这里留白太多').changed, false, '正文没变 = changed:false（不记空历史）')
  eq(cm.updateCommentBody(base, 'c_1', ''), { ok: false, error: 'empty-body' }, '改成空正文拒绝')
  eq(cm.updateCommentBody(base, 'c_x', 'a'), { ok: false, error: 'not-found' }, '不存在的 id 报 not-found')

  const res = cm.resolveComment(base, 'c_1', AT + 100)
  eq(res.comments[0].resolvedAt, AT + 100, '解决写入 resolvedAt')
  eq(cm.resolveComment(res.comments, 'c_1', AT + 200).changed, false, '重复解决 = changed:false（不刷新时间）')
  const re = cm.reopenComment(res.comments, 'c_1')
  assert(re.ok && re.changed && !('resolvedAt' in re.comments[0]), '重开删掉 resolvedAt')
  eq(cm.reopenComment(re.comments, 'c_1').changed, false, '重复重开 = changed:false')
  eq(cm.removeComment(base, 'c_1').comments.length, 1, '删除只删一条')
  eq(cm.removeComment(base, 'c_x'), { ok: false, error: 'not-found' }, '删不存在的 id 报 not-found')
}

console.log('\n[4/6] 编号 / 排序 / 计数 / 居中视口 / 时间')
{
  // 编号按 createdAt（不是数组顺序）：用户在对话里说"看 3 号"必须永远指同一条。
  const list = [c1({ id: 'c_b', createdAt: AT + 20 }), c1({ id: 'c_a', createdAt: AT }), c1({ id: 'c_c', createdAt: AT + 10 })]
  const n = cm.commentNumbering(list)
  eq([n.get('c_a'), n.get('c_c'), n.get('c_b')], [1, 2, 3], '编号按 createdAt 升序')
  const afterDelete = cm.commentNumbering(list.filter((c) => c.id !== 'c_c'))
  eq([afterDelete.get('c_a'), afterDelete.get('c_b')], [1, 2], '删掉中间那条后编号密集前移（不留空档）')
  const resolvedList = [c1({ id: 'c_a', createdAt: AT }), c1({ id: 'c_b', createdAt: AT + 1, resolvedAt: AT + 2 })]
  eq([cm.commentNumbering(resolvedList).get('c_b')], [2], '解决不改变编号（3 号解决了还是 3 号）')

  const mixed = [c1({ id: 'c_u1', createdAt: AT }), c1({ id: 'c_r1', createdAt: AT + 1, resolvedAt: AT + 5 })]
  eq(cm.sortCommentsForPanel(mixed).map((c) => c.id), ['c_u1', 'c_r1'], '面板：未解决在前')
  eq(cm.visibleComments(mixed, false).map((c) => c.id), ['c_u1'], '不显示已解决时只剩未解决')
  eq(cm.commentCounts(mixed), { open: 1, resolved: 1 }, '计数 open/resolved')

  const vp = cm.commentFocusViewport({ x: 400, y: 300 }, { w: 1000, h: 600 }, 2)
  eq(vp, { x: 500 - 2 * 400, y: 300 - 2 * 300, k: 2 }, '居中：屏幕中心对应钉点，缩放不变')
  eq(cm.commentFocusViewport({ x: 0, y: 0 }, { w: 0, h: 0 }, 1), null, '尺寸没量好 → null（不拿 0 算 NaN）')
  eq(cm.commentFocusViewport({ x: 0, y: 0 }, { w: 1000, h: 600 }, 0), null, 'k = 0 → null')

  const now = new Date(2026, 10, 24, 15, 30).getTime()
  eq(cm.formatCommentTime(new Date(2026, 10, 24, 9, 5).getTime(), 'zh', now), '09:05', '同一天只显示时分')
  eq(cm.formatCommentTime(new Date(2026, 10, 20, 9, 5).getTime(), 'zh', now), '11-20 09:05', '同年不同天带日期')
  eq(cm.formatCommentTime(0, 'zh', now), '', '没有时间就不显示')
}

console.log('\n[5/6] 线上往返（board.json schema 3）')
{
  const doc = { schema: 3, title: '评审板', nodes: [], edges: [], comments: [c1(), c1({ id: 'c_2', createdAt: AT + 10, resolvedAt: AT + 20, author: '阿珂' })] }
  const parsed = bd.boardFromWire(doc)
  assert(!!parsed, 'schema 3 带 comments 能读')
  eq(parsed.comments.length, 2, '两条评论都读进来了')
  eq(parsed.comments[1].resolvedAt, AT + 20, 'resolvedAt 原样')
  const wire = bd.boardToWire(parsed)
  eq(wire.schema, 3, '写 schema 3')
  eq(wire.comments, doc.comments, '往返逐字段相等（键序无关）')
  eq(bd.boardToWire({ ...parsed, comments: [] }).comments, undefined, '空 comments 不写进字节（删掉最后一条 = 从来没有）')
  eq(bd.boardToWire({ ...parsed, comments: undefined }).comments, undefined, '缺省 comments 不写')

  // 空数组归一化成缺省：读回来是 undefined，再写出去也不带这个键。
  const fromEmpty = bd.boardFromWire({ schema: 3, nodes: [], edges: [], comments: [] })
  eq(fromEmpty.comments, undefined, '读入空数组 → 归一化成缺省')
}
{
  // 旧 schema 里出现 comments 一律拒（哪怕空数组）：声明 2、内容 3 只可能是坏数据。
  eq(bd.boardFromWire({ schema: 2, nodes: [], edges: [], comments: [] }), null, 'schema 2 + comments:[] → null')
  eq(bd.boardFromWire({ schema: 2, nodes: [], edges: [], comments: [c1()] }), null, 'schema 2 + 一条评论 → null')
  eq(bd.boardFromWire({ schema: 1, nodes: [], edges: [], comments: [] }), null, 'schema 1 + comments → null')
  eq(bd.boardFromWire({ schema: 4, nodes: [], edges: [], comments: [c1()] }), null, 'schema 4（更新版本）→ null（等客户端升级）')
}
{
  const bad = (patch) => bd.boardFromWire({ schema: 3, nodes: [], edges: [], comments: [{ ...c1(), ...patch }] })
  eq(bad({ id: 'a b' }), null, '坏 id → null')
  eq(bad({ x: 1e7 + 1 }), null, 'x 超上限 → null')
  eq(bad({ y: Number.POSITIVE_INFINITY }), null, 'y 非有限 → null')
  eq(bad({ body: '  ' }), null, '空正文 → null')
  eq(bad({ body: '字'.repeat(2001) }), null, '正文超长 → null')
  eq(bad({ author: 'a'.repeat(81) }), null, '作者超长 → null')
  eq(bad({ createdAt: 0 }), null, 'createdAt = 0 → null')
  eq(bad({ createdAt: 1.5 }), null, 'createdAt 非整数 → null')
  eq(bad({ resolvedAt: 0 }), null, 'resolvedAt = 0 → null')
  eq(bd.boardFromWire({ schema: 3, nodes: [], edges: [], comments: [c1(), c1()] }), null, '重复 id → null')
  eq(bd.boardFromWire({ schema: 3, nodes: [], edges: [], comments: {} }), null, 'comments 不是数组 → null')
  eq(bd.boardFromWire({ schema: 3, nodes: [], edges: [], comments: [null] }), null, 'comments 里有 null → null')
  eq(bd.boardFromWire({ schema: 3, nodes: [], edges: [], comments: Array.from({ length: 201 }, (_, i) => c1({ id: `c_${i}` })) }),
    null, '201 条 → null')
}

console.log('\n[6/6] 纯模型收尾：整表校验')
{
  eq(cm.commentListIssue([]), null, '空表合法')
  eq(cm.commentListIssue([c1()]), null, '合法一条')
  eq(cm.commentListIssue([c1(), c1()]), 'invalid-id', '重复 id')
  eq(cm.commentListIssue([c1({ body: '' })]), 'empty-body', '空正文')
  eq(cm.commentListIssue([c1({ createdAt: -1 })]), 'invalid-time', '负时间')
  eq(cm.commentListIssue(Array.from({ length: 201 }, (_, i) => c1({ id: `c_${i}`, createdAt: AT + i }))), 'too-many', '超 200 条')
}

// ============================ B. store ============================

console.log('\n[7/9] store 装配（真实 store + esbuild，Node 直接跑）')

const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const stubPlugin = {
  name: 'board-transport-stub',
  setup(b) {
    b.onResolve({ filter: /^\.\.\/transport$/ }, (args) => {
      if (!args.importer.endsWith('/src/store/useBoardStore.ts')) return null
      return { path: 'board-transport', namespace: 'board-stub' }
    })
    b.onLoad({ filter: /.*/, namespace: 'board-stub' }, () => ({
      contents: 'exports.getTransport = () => globalThis.__BOARD_TRANSPORT__',
      loader: 'js',
    }))
  },
}
const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

const storeDir = mkdtempSync(join(tmpdir(), 'board-comments-store-'))
const entry = join(storeDir, 'entry.ts')
writeFileSync(entry, [
  `export { useBoardStore } from ${JSON.stringify(join(src, 'store/useBoardStore.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
  `export { boardToWire } from ${JSON.stringify(join(src, 'lib/board.ts'))}`,
].join('\n'))
const outfile = join(storeDir, 'board-comments-store.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [stubPlugin, assetPlugin],
})
const { useBoardStore, useAppStore, boardToWire } = require(outfile)

const calls = { get: [], save: [] }
let getImpl = async () => ({ ok: false, error: 'no get' })
let saveImpl = async (req) => ({ ok: true, version: (req.baseVersion ?? 0) + 1, versionId: 'vid' })
globalThis.__BOARD_TRANSPORT__ = {
  artifactBoardGet: (req) => { calls.get.push(req); return getImpl(req) },
  artifactBoardSave: (req) => { calls.save.push(req); return saveImpl(req) },
  artifactGet: async () => ({
    ok: true,
    artifact: { id: 'art_a', title: 'a', entry: 'index.html', type: 'html', latest: 1, fileCount: 1, totalBytes: 1, coverVersion: 1, coverHash: 'h', updatedAt: '', entryMissing: false },
    versions: [{ version: 1, hash: 'h', createdAt: '', bytes: 1, files: 1 }],
  }),
  artifactCover: async () => ({ ok: true, dataUrl: 'data:image/png;base64,AAA' }),
  artifactSnapshot: async (req) => ({ ok: true, dataUrl: 'data:image/webp;base64,SSS', width: req.viewport.w, height: 900, documentHeight: 900, dpr: req.viewport.dpr, cached: false }),
  fsReadImage: async () => ({ ok: true, dataUrl: 'data:image/webp;base64=RRR', mime: 'image/webp' }),
}

const tick = () => new Promise((r) => realSetTimeout(r, 0))
const sleep = (ms) => new Promise((r) => realSetTimeout(r, ms))
// 保存是防抖的（ARTIFACT_SAVE_DEBOUNCE = 1200ms）：等它落地，否则断言看的是"还没保存"。
const SAVE_DEBOUNCE = 1300
const st = () => useBoardStore.getState()
const req = { workspace: '/ws', artifactId: 'art_a', version: 1, entry: 'artifacts/a/board.json', srcPath: 'artifact:art_a' }
// seed 一块 **schema 2** 板（没有 comments）：e2e 与这条纯测都从这里出发。
const wire2 = {
  schema: 2,
  title: '评审板',
  viewport: { x: 10, y: 20, k: 1 },
  nodes: [{ id: 'n1', kind: 'card', frame: { x: 100, y: 100, w: 240, h: 160 }, title: '卡片' }],
  edges: [],
}

async function openBoard() {
  useAppStore.setState((s) => ({
    ...s,
    workspace: '/ws',
    artifacts: { ...s.artifacts, items: [] },
    openArtifactTab: async () => ({ ok: true }),
    setRightMaximized: () => {},
    activateTab: () => {},
    tabsByScope: {},
  }))
  getImpl = async () => ({ ok: true, id: 'art_a', version: 1, versionId: 'a1', entry: req.entry, board: wire2, schemaUpgraded: true })
  await st().openArtifact(req)
  // 真实环境里这个尺寸由画布的 ResizeObserver 写入（syncBoardSize）；纯测里直接给。
  useBoardStore.setState({ size: { w: 1000, h: 600 } })
  for (let i = 0; i < 20; i++) await tick()
  assert(st().ready === true, 'seed 的 schema 2 板能打开（旧板照读）')
  assert(st().board.comments === undefined, 'schema 2 板没有 comments（不凭空造空数组）')
  assert(st().schemaUpgraded === true, 'schema 2 也报 schemaUpgraded（2 是旧板，下次保存升 3）')
}


await openBoard()
const openedVersion = st().version

console.log('\n[8/9] store：临时态不碰文档（模式 / 草稿 / 卡片）')
{
  const past0 = st().past.length
  st().setCommentMode(true)
  assert(st().commentMode === true, '进评论模式')
  assert(st().commentsPanelOpen === true, '进模式时面板自动展开')
  eq([st().past.length, calls.save.length], [past0, 0], '进模式：不进历史、不排保存')
  assert(st().board.comments === undefined, '进模式不改文档')

  st().openCommentDraft({ x: 320, y: 240 })
  assert(!!st().commentDraft && st().commentDraft.x === 320, '点空白开草稿（世界坐标）')
  st().setCommentDraftBody('写了一半')
  eq([st().past.length, calls.save.length], [past0, 0], '打字：不进历史、不排保存')
  st().openCommentDraft({ x: 400, y: 300 })
  eq(st().commentDraft.body, '写了一半', '点别处换钉点：正文保留（点错不丢字）')
  st().cancelCommentDraft()
  assert(st().commentDraft === null, '取消草稿')
  eq([st().past.length, calls.save.length], [past0, 0], '取消草稿也不进历史')

  st().setCommentMode(false)
  assert(st().commentMode === false, '退出评论模式')
}

console.log('\n[9/9] store：每个文档动作 = 一次 commitBoard（一条历史 + 一次保存）')
{
  // ① 新建：空正文 → 拒绝，不动文档。
  st().setCommentMode(true)
  st().openCommentDraft({ x: 320, y: 240 }, 'n1')
  const past0 = st().past.length
  eq([st().saveCommentDraft(), st().commentError], [false, 'empty-body'], '空正文保存被拒（给出原因码）')
  eq([st().past.length, st().board.comments], [past0, undefined], '被拒的保存不动文档')

  // ② 保存一条 → 一条历史 + 一次保存。
  st().setCommentDraftBody('这里留白太多')
  assert(st().saveCommentDraft('阿珂') === true, '保存成功')
  const one = st().board.comments
  eq(one.length, 1, '评论落进文档')
  eq([one[0].body, one[0].author, one[0].x, one[0].nodeId], ['这里留白太多', '阿珂', 320, 'n1'], '正文/作者/坐标/锚点都对')
  eq([st().past.length, st().dirty], [past0 + 1, true], '一次 commitBoard = 一条历史 + 标脏')
  eq(st().commentDraft, null, '保存后草稿清空')
  eq(st().activeCommentId, one[0].id, '保存后打开这条评论的卡片')
  const cid = one[0].id
  await sleep(SAVE_DEBOUNCE)
  eq(calls.save.length, 1, '一次保存请求（防抖后）')
  const savedWire = boardToWire(st().board)
  eq(savedWire.schema, 3, '保存写 schema 3（旧板第一次保存就升版）')
  eq(savedWire.comments.length, 1, '保存的载荷带 comments')
  eq(calls.save[0].board.schema, 3, '发给 bridge 的那份也是 schema 3')

  // ③ 解决：一次 commit；重复解决不再 commit。
  const pastR = st().past.length
  assert(st().resolveBoardComment(cid) === true, '解决成功')
  assert(st().board.comments[0].resolvedAt > 0, '写入 resolvedAt')
  eq(st().past.length, pastR + 1, '解决 = 一条历史')
  const resolvedAt = st().board.comments[0].resolvedAt
  assert(st().resolveBoardComment(cid) === true, '重复解决返回 true（幂等）')
  eq([st().past.length, st().board.comments[0].resolvedAt], [pastR + 1, resolvedAt], '重复解决不产生历史、不刷新时间')

  // ④ 重开：一次 commit；resolvedAt 消失。
  assert(st().reopenBoardComment(cid) === true, '重开成功')
  assert(!('resolvedAt' in st().board.comments[0]), 'resolvedAt 被删掉')
  eq(st().past.length, pastR + 2, '重开 = 一条历史')
  st().reopenBoardComment(cid)
  eq(st().past.length, pastR + 2, '重复重开不产生历史')

  // ⑤ 撤销：一次 ⌘Z 回到"加评论之前"（评论是文档内容，跟着历史走）。
  st().resolveBoardComment(cid)
  const beforeUndo = st().past.length
  st().undo()
  eq(st().past.length, beforeUndo - 1, '撤销一次退一条历史')
  assert(st().board.comments[0].resolvedAt === undefined, '撤销把"解决"退回去了')

  // ⑥ 居中：只改视口，不进历史、不改文档。
  const pastF = st().past.length
  st().focusBoardComment(cid)
  eq(st().viewport, { x: 500 - 320, y: 300 - 240, k: 1 }, '点条目居中：钉点落在画布中心（k 不变）')
  eq([st().past.length, st().dirty], [pastF, true], '居中不动历史、不动脏标记')

  // ⑦ 删除：一次 commit；删光后 comments 从字节里消失。
  assert(st().deleteBoardComment(cid) === true, '删除成功')
  eq(st().board.comments, undefined, '删光后 comments 归一化成缺省')
  eq(boardToWire(st().board).comments, undefined, '字节里不带 comments 键（空数组省略）')
  eq(st().activeCommentId, undefined, '删掉打开着的那条 → 卡片自动收起')
  eq(st().deleteBoardComment(cid), false, '删不存在的评论返回 false')

  // ⑧ 未知 id 的错误码。
  eq(st().resolveBoardComment('c_nope'), false, '解决不存在的评论返回 false')
  eq(st().commentError, 'not-found', '错误码是 not-found（组件据此翻文案）')

  // ⑨ 200 条上限：满表后再加被拒，且不动文档。
  let many = []
  for (let i = 0; i < 200; i++) many.push({ id: `c_${i}`, x: i, y: i, body: `第 ${i} 条`, createdAt: AT + i })
  useBoardStore.setState({ board: { ...st().board, comments: many } })
  st().setCommentMode(true)
  st().openCommentDraft({ x: 1, y: 1 })
  st().setCommentDraftBody('第 201 条')
  const pastM = st().past.length
  eq([st().saveCommentDraft(), st().commentError], [false, 'too-many'], '满 200 条后拒绝')
  eq([st().past.length, st().board.comments.length], [pastM, 200], '被拒时文档不变')

  // ⑩ 关板：评论的临时态一起收。
  st().closeBoard()
  eq([st().commentMode, st().commentDraft, st().activeCommentId], [false, null, undefined], '关板清掉评论临时态')
}

console.log(`\n全部通过（${pass} 项）`)
console.log(`（载入时的板版本 v${openedVersion}，保存走 board_save 的 schema 3 路径）`)
