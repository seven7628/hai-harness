#!/usr/bin/env node
// 画布会话（Canvas Session）的前端验收：`lib/canvasSession.ts` 的纯函数 + store 接线。
//
// 为什么这组用例必须存在（都是用户报的原 bug）：
//   ① 归属：画布 Ask 的消息必须发给**这块画布的会话**，而不是用户当前选中的项目会话
//      （旧实现 app.ask() 把整段板级 prompt 写进了项目会话）；
//   ② 不抢焦点：发送过程**不许**改 activeSessionId —— 用户正在画布上，右栏不该跳走；
//   ③ 路由：ask_batch 的 workspace 必须是**会话归属的那个工作区**（切项目后回来仍然对）；
//   ④ 可见：画布会话要能出现在左栏（canvas_artifact 标 + 排在普通会话之后）。
//
// 用法：cd desktop/app && node scripts/test-canvas-session.mjs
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
const eq = (a, b, m) => assert(JSON.stringify(a) === JSON.stringify(b), `${m}（实际 ${JSON.stringify(a)}）`)

// useAppStore 的持久化键会读写 localStorage（Node 里没有）。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}

const dir = mkdtempSync(join(tmpdir(), 'canvas-session-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export * as canvas from ${JSON.stringify(join(src, 'lib/canvasSession.ts'))}`,
  `export { useAppStore } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
  `export { __traceSpy } from ${JSON.stringify(join(src, 'store/useAppStore.ts'))}`,
].join('\n'))
const outfile = join(dir, 'canvas-session.cjs')
await build({
  entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile,
  logLevel: 'silent', plugins: [assetPlugin],
})
const { canvas, useAppStore, __traceSpy } = require(outfile)

const WS = '/tmp/canvas-session-ws'

// ————————————————————————— ① 纯函数 —————————————————————————

assert(canvas.canvasSessionTitle('首页改版', 'art_1') === '画布 · 首页改版', '标题 = 画布 · 画布名')
assert(canvas.canvasSessionTitle('  多  空格  ', 'art_1') === '画布 · 多 空格', '标题空白归一')
assert(canvas.canvasSessionTitle('', 'art_1') === '画布 · art_1', '没标题退回产物 id（不显示空标题会话）')
assert(canvas.canvasSessionTitle(undefined, '') === '画布', '连产物都没有时不抛、给最简标题')

const list = [
  { id: 's1', title: '普通对话' },
  { id: 's2', title: '画布 · 首页改版', canvasArtifact: 'art_1' },
  { id: 's3', title: '另一个对话' },
  { id: 's4', title: '画布 · 空 id', canvasArtifact: '' },
]
assert(canvas.isCanvasSession(list[1]) === true, 'canvasArtifact 非空 = 画布会话')
assert(canvas.isCanvasSession(list[0]) === false, '普通会话不是画布会话')
assert(canvas.isCanvasSession(list[3]) === false, 'canvasArtifact 空串不算画布会话（bridge 的空值口径）')
eq(canvas.splitCanvasSessions(list).canvas.map((x) => x.id), ['s2'], '分组：画布会话单独一组')
eq(canvas.splitCanvasSessions(list).regular.map((x) => x.id), ['s1', 's3', 's4'], '分组：其余保持原顺序')

// ————————————————————————— ② store：取/建会话 —————————————————————————

const app = () => useAppStore.getState()

const first = await app().canvasSessionFor('art_board', { workspace: WS, title: '画布 · 首页改版' })
assert(!!first && !!first.sid, 'canvasSessionFor 拿到了会话 id')
assert(first.workspace === WS, 'workspace 以回执为准')

const second = await app().canvasSessionFor('art_board', { workspace: WS, title: '画布 · 首页改版' })
assert(second.sid === first.sid, '同一个产物永远回同一个会话（幂等，不是每问一句新开一个）')

const other = await app().canvasSessionFor('art_other', { workspace: WS, title: '画布 · 另一个' })
assert(other.sid !== first.sid, '不同产物 = 不同会话')

// 左栏可见：会话必须并进项目树，并带 canvasArtifact 标
const proj = app().projects.find((p) => p.path === WS)
assert(!!proj, '会话所属工作区并进了项目树（左栏才能显示）')
const row = proj.sessions.find((s) => s.id === first.sid)
assert(!!row, '画布会话出现在会话列表里')
assert(row?.canvasArtifact === 'art_board', '列表条目带画布归属（左栏画布标的数据源）')
assert(row?.title === '画布 · 首页改版', '标题用画布名')

// 排序：画布会话排在普通会话之后（不挤掉用户的项目会话）
const ordered = proj.sessions
const firstCanvasIdx = ordered.findIndex((s) => s.canvasArtifact)
const lastPlainIdx = ordered.reduce((acc, s, i) => (s.canvasArtifact ? acc : i), -1)
assert(firstCanvasIdx === -1 || lastPlainIdx === -1 || firstCanvasIdx > lastPlainIdx, '画布会话整体排在普通会话之后')

// ————————————————————————— ③ store：targeted send —————————————————————————

const before = app().activeSessionId
__traceSpy.sent = []
app().askTo(first.sid, '把卡片标题改短')

const batch = (__traceSpy.sent ?? []).find((c) => c.type === 'ask_batch')
assert(!!batch, 'askTo 真的发出了 ask_batch')
eq(batch.payload.session_id, first.sid, '消息发给**画布会话**，不是 activeSessionId')
eq(batch.payload.workspace, WS, 'workspace = 会话归属的工作区（切项目后仍然发对地方）')
eq(batch.payload.messages?.[0]?.content?.[0]?.content, '把卡片标题改短', '正文原样发出')
assert(app().activeSessionId === before, '发送过程**没有**抢 activeSessionId（用户留在画布上）')

// 暂存队列被推走（不留一条永远"待发送"）
eq(app().views[first.sid]?.pendingQueue?.filter((q) => !q.pushed).length ?? 0, 0, '暂存队列已推送')

__traceSpy.sent = null
console.log(`\n全部通过（${pass} 条断言）`)
