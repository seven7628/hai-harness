#!/usr/bin/env node
// 左栏折叠状态（lib/leftPanelState）的纯函数验收。
//
// 钉住的是三条用户看得见的行为（都曾经是 bug）：
//   ① 折叠状态**持久化**：刷新/重启后回到原来的展开状态（以前是组件 state，一刷就没）；
//   ② 「展开更多」与折叠**正交**：折叠再展开不许把它重置回 5 条（旧代码里明确重置过）；
//   ③ 分组展开态（插件/产物会话）也持久化，且按分组 id 分别记，互不覆盖。
//
// 用法：cd desktop/app && node scripts/test-left-panel-state.mjs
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

// 可控的 localStorage（Node 里没有；测试要能注入坏数据）
const mem = new Map()
const ls = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
  clear: () => mem.clear(),
}
global.localStorage = ls

const dir = mkdtempSync(join(tmpdir(), 'left-panel-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, `export * as st from ${JSON.stringify(join(src, 'lib/leftPanelState.ts'))}`)
const outfile = join(dir, 'left-panel.cjs')
await build({ entryPoints: [entry], bundle: true, format: 'cjs', platform: 'node', outfile, logLevel: 'silent' })
const { st } = require(outfile)

// —— ① 持久化 ——
eq(st.loadLeftPanelState(), { open: {}, more: {}, groups: {} }, '没写过 → 三张空表')
st.saveLeftPanelState({ open: { '/w/a': false } })
eq(st.loadLeftPanelState().open, { '/w/a': false }, '折叠状态落盘并在读回时保持（刷新不丢）')
st.saveLeftPanelState({ open: { '/w/a': true } })
eq(st.loadLeftPanelState().open, { '/w/a': true }, '再展开也落盘')

// —— ② 展开更多 与 折叠 正交 ——
st.saveLeftPanelState({ more: { '/w/a': true } })
st.saveLeftPanelState({ open: { '/w/a': false } })     // 折叠
const mid = st.loadLeftPanelState()
eq(mid.more, { '/w/a': true }, '折叠不影响「展开更多」')
eq(mid.open, { '/w/a': false }, '折叠本身生效')
st.saveLeftPanelState({ open: { '/w/a': true } })      // 再展开
const after = st.loadLeftPanelState()
eq(after.more, { '/w/a': true }, '展开回去后「展开更多」仍在（旧的组件 state 会在这里被重置）')

// —— ③ 分组展开态（插件 / 产物会话）——
assert(st.groupOpen('plugins', false) === false, '没记过 → 用调用方缺省值')
st.setGroupOpen('plugins', true)
assert(st.groupOpen('plugins') === true, '插件分组展开态持久化')
assert(st.groupOpen('artifactSessions', false) === false, '分组之间互不影响（产物会话仍是缺省收起）')
st.setGroupOpen('artifactSessions', true)
const both = st.loadLeftPanelState()
eq(both.groups, { plugins: true, artifactSessions: true }, '两个分组各自记录、互不覆盖')
eq(both.open, { '/w/a': true }, '写分组不会踩掉工作区折叠表')

// —— 坏数据：一律回退空表，不许让左栏点不动 ——
mem.set(st.LEFT_PANEL_STATE_KEY, '{not json')
eq(st.loadLeftPanelState(), { open: {}, more: {}, groups: {} }, '坏 JSON → 空表')
mem.set(st.LEFT_PANEL_STATE_KEY, JSON.stringify({ open: { a: 1, b: 'x', c: true }, more: null, groups: { p: false } }))
const cleaned = st.loadLeftPanelState()
eq(cleaned.open, { c: true }, '只保留 boolean 值（数字/字符串不会污染 ?? 判定）')
eq(cleaned.more, {}, 'null 表 → 空表')
eq(cleaned.groups, { p: false }, '合法的 false 保留（false 与"没记过"语义不同）')

// —— 上区抽屉：同一时间只开一个（"工作区不被顶没"的结构性保证）——
eq(st.toggleGroupAccordion({}, 'plugins'), { plugins: true }, '空表 → 开插件')
eq(st.toggleGroupAccordion({ plugins: true }, 'artifactSessions'), { plugins: false, artifactSessions: true },
  '开另一个抽屉会先关掉当前抽屉（两个同时展开 = 工作区被顶掉）')
eq(st.toggleGroupAccordion({ plugins: true, artifactSessions: false }, 'plugins'), { plugins: false, artifactSessions: false },
  '点已展开的抽屉 = 收起它（保留 false 记录，与"没记过"区分）')
eq(st.toggleGroupAccordion({ plugins: false, artifactSessions: true }, 'artifactSessions'), { plugins: false, artifactSessions: false },
  '再点第二个抽屉 = 收起，不会顺手打开别的')

// —— 历史数据收敛：两个抽屉都 true → 启动时只留一个 ——
eq(st.singleOpenGroup({ plugins: true, artifactSessions: true }), { plugins: true, artifactSessions: false },
  '旧数据两个都展开 → 收敛成一个（否则启动即"工作区被顶没"）')
eq(st.singleOpenGroup({}), {}, '空表原样')
eq(st.singleOpenGroup({ plugins: false, artifactSessions: false }), { plugins: false, artifactSessions: false },
  '全收起保持全收起')

// —— 会话分组投影 ——
const rows = [
  { id: 's1', updatedAt: 100 },
  { id: 's2', updatedAt: 300, canvasArtifact: 'art_1' },
  { id: 's3', updatedAt: 200 },
  { id: 's4', updatedAt: 400, canvasArtifact: 'art_2' },
]
const grouped = st.groupSessionsByKind(rows)
eq(grouped.plain.map((x) => x.id), ['s1', 's3'], '普通会话与产物会话分开（各自不挤占对方的 5 条名额）')
eq(st.byRecentDesc(grouped.canvas).map((x) => x.id), ['s4', 's2'], '产物会话按最近活跃倒序')
eq(st.byRecentDesc(grouped.plain).map((x) => x.id), ['s3', 's1'], '普通会话同样按最近活跃倒序')
eq(st.byRecentDesc([{ id: 'b' }, { id: 'a' }]).map((x) => x.id), ['b', 'a'], '缺 updatedAt 的按 id 倒序（与 store 口径一致）')

console.log(`\n全部通过（${pass} 条断言）`)
