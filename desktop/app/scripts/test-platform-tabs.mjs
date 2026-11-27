#!/usr/bin/env node
// 产物标签的「重启恢复」契约（P0-10 / DoD「重启 → tab 恢复」）。
//
// 为什么必须钉住：原生视图的 embed URL 里带**一次性 ticket**（`oa_view`），进程一退就作废。
// 持久化如果顺手把 url/viewId 存进去，症状不会当场出现 —— 下次启动才白屏，排查时
// 很难联想到「存了过期的票」。所以契约是：
//   ① 存储形态只留 artifactId（+ key/title/type/srcPath），**绝不**含 viewId / url；
//   ② 恢复出来的标签是 `status: 'opening'`、没有池身份；
//   ③ restorePlatformArtifactTabs 对每个这种标签重新 view.open 拿新票；
//   ④ 已有 viewId 的标签不重复开（否则每次启动都多开一个原生视图）；
//   ⑤ 重新开票失败 → 标签进 error 态，而不是永远转圈。
//
// 用法：cd desktop/app && node scripts/test-platform-tabs.mjs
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
const eq = (actual, expected, m) => {
  if (actual !== expected) {
    throw new Error(`断言失败: ${m}\n     期望: ${JSON.stringify(expected)}\n     实际: ${JSON.stringify(actual)}`)
  }
  ok(`${m}（= ${JSON.stringify(actual)}）`)
}

// 1) 桩（必须在 require bundle 之前）：localStorage + preload 交接。
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

const openCalls = []
const reopenCalls = []
const platform = {
  enabled: true,
  open: async (p) => {
    openCalls.push(p)
    if (p.artifactId === 'art_bad') {
      return { ok: false, code: 'VIEW_OPEN_FAILED', error: 'daemon said no' }
    }
    return { ok: true, data: { tabId: p.tabId, viewId: `v-${p.artifactId}`, title: `T-${p.artifactId}` } }
  },
  close: async () => ({ ok: true }),
  activate: async () => ({ ok: true }),
  rect: async () => ({ ok: true }),
  visible: async () => ({ ok: true }),
  reopen: async (tabId) => {
    reopenCalls.push(tabId)
    if (tabId === 'art_bad') return { ok: false, code: 'REOPEN_FAILED', error: 'no ticket' }
    return { ok: true, data: { viewId: `v-reopen-${tabId}` } }
  },
  adopt: async () => ({ ok: true }),
  sessions: async () => ({ ok: true, data: { items: [] } }),
  theme: async () => ({ ok: true }),
  libraryList: async () => ({ ok: true, data: { items: [] } }),
  status: async () => ({ ok: true, data: { state: 'ready' } }),
  onEvent: () => () => {},
}

global.window = {
  innerWidth: 1600,
  __haiClaimHostApi: () => ({
    platform,
    command: async () => ({ ok: true }),
    startupMark: async () => true,
  }),
  setTimeout: (...a) => setTimeout(...a),
  clearTimeout: (...a) => clearTimeout(...a),
}

const dir = mkdtempSync(join(tmpdir(), 'platform-tabs-'))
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
const { useAppStore, toPersistedTab, fromPersistedTab } = require(outfile)

const WS = '/mock/ws'
const S1 = 's1'
const st = () => useAppStore.getState()
const reset = (patch = {}) => {
  useAppStore.setState({
    workspace: WS,
    activeSessionId: S1,
    views: {},
    tabsByScope: {},
    projects: [{ path: WS, sessions: [{ id: S1, title: 'A' }] }],
    recentSessions: [],
    rightExpanded: false,
    rightLayout: { open: false },
    leftExpanded: true,
    settings: st().settings,
    ...patch,
  })
}
const setTabs = (tabs, activeId) => {
  useAppStore.setState({ tabsByScope: { [S1]: { tabs, activeId: activeId ?? tabs[0]?.id ?? null } } })
}
const tabIn = (id) => {
  const s = st()
  return s.tabsByScope[S1]?.tabs.find((t) => t.id === id)
}

const artifactTab = (id, extra = {}) => ({
  id,
  kind: 'web',
  srcPath: `oa-artifact:${id}`,
  artifactId: id,
  artifactKey: `open-artifact://artifact/${id}`,
  title: `T-${id}`,
  type: 'slides',
  status: 'ready',
  viewId: `v-old-${id}`,
  ...extra,
})

async function main() {
  console.log('\n—— A. 存储形态只留 artifactId，不留一次性 ticket ——')
  {
    reset()
    const tab = artifactTab('art_deck')
    setTabs([tab])
    const snap = toPersistedTab(tab, st())
    eq(snap?.artifactId, 'art_deck', 'A1 artifactId 进了存储')
    eq(snap?.kind, 'web', 'A2 kind=web')
    assert(!('viewId' in snap), 'A3 viewId 不落盘（池身份不跨进程）')
    assert(!('url' in snap), 'A4 url 不落盘（embed URL 带一次性 ticket）')
    assert(!JSON.stringify(snap).includes('oa_view'), 'A5 序列化里没有 oa_view')
    eq(snap?.artifactKey, 'open-artifact://artifact/art_deck', 'A6 artifactKey 保留（标签身份）')
  }

  console.log('\n—— B. 恢复出来是「待开票」态，不是 ready ——')
  {
    const snap = { id: 'x', kind: 'web', artifactId: 'art_deck', artifactKey: 'open-artifact://artifact/art_deck', title: 'T', type: 'slides', srcPath: 'oa-artifact:art_deck' }
    const tab = fromPersistedTab(snap, 'tab_new')
    eq(tab.status, 'opening', 'B1 status=opening')
    eq(tab.artifactId, 'art_deck', 'B2 artifactId 还原')
    assert(!tab.viewId, 'B3 没有 viewId')
    eq(tab.id, 'tab_new', 'B4 id 由恢复器分配（旧 id 不复用）')
  }

  console.log('\n—— C. restorePlatformArtifactTabs 只给**当前激活**的那张开票（LRU：其余按需加载） ——')
  {
    reset()
    openCalls.length = 0
    const ready = artifactTab('art_a', { viewId: 'v-live' })
    const pending = artifactTab('art_b', { viewId: undefined, status: 'evicted' })
    // 恢复出来的标签是 'opening'：restore 必须把它改成 evicted，否则永远挂着「正在打开…」
    const other = artifactTab('art_c', { viewId: undefined, status: 'opening' })
    setTabs([ready, pending, other], 'art_b')

    st().restorePlatformArtifactTabs()
    await new Promise((r) => setTimeout(r, 30))

    eq(openCalls.length, 1, 'C1 只开当前激活的那张（不在启动时把 8 个标签全开一遍）')
    eq(openCalls[0]?.artifactId, 'art_b', 'C2 开的是激活且缺票的那条')
    eq(openCalls[0]?.tabId, 'art_b', 'C3 tabId 透传（同一标签复用）')
    eq(tabIn('art_b')?.viewId, 'v-art_b', 'C4 新票写回标签')
    eq(tabIn('art_b')?.status, 'ready', 'C5 开票成功 → ready')
    eq(tabIn('art_a')?.viewId, 'v-live', 'C6 已有视图原样保留')
    eq(tabIn('art_c')?.viewId, undefined, 'C7 非激活的等切过去再开（仍是 evicted）')
    eq(tabIn('art_c')?.status, 'evicted', 'C8 非激活标签保持 evicted 态')
  }

  console.log('\n—— E. 池满被淘汰的标签：切回来时 reopenArtifactTab 重新加载 ——')
  {
    reset()
    reopenCalls.length = 0
    setTabs([artifactTab('art_d', { viewId: undefined, status: 'evicted' })], 'art_d')
    st().reopenArtifactTab('art_d')
    eq(tabIn('art_d')?.status, 'opening', 'E1 先回到 opening（不显示旧错误）')
    await new Promise((r) => setTimeout(r, 30))
    eq(reopenCalls[0], 'art_d', 'E2 调的是 platform.reopen(tabId)')
    eq(tabIn('art_d')?.viewId, 'v-reopen-art_d', 'E3 新池身份写回标签')
    eq(tabIn('art_d')?.status, 'ready', 'E4 加载成功 → ready')
  }

  console.log('\n—— F. 重新加载失败 → error（不永远转圈） ——')
  {
    reset()
    setTabs([artifactTab('art_bad', { viewId: undefined, status: 'evicted' })], 'art_bad')
    st().reopenArtifactTab('art_bad')
    await new Promise((r) => setTimeout(r, 30))
    eq(tabIn('art_bad')?.status, 'error', 'F1 失败 → error')
    assert((tabIn('art_bad')?.error || '').includes('no ticket'), 'F2 错误文案保留')
  }

  console.log('\n—— D. 开票失败进 error 态（不永远转圈） ——')
  {
    reset()
    openCalls.length = 0
    setTabs([artifactTab('art_bad', { viewId: undefined, status: 'opening' })])
    st().restorePlatformArtifactTabs()
    await new Promise((r) => setTimeout(r, 30))
    eq(tabIn('art_bad')?.status, 'error', 'D1 失败 → error')
    assert((tabIn('art_bad')?.error || '').includes('daemon said no'), 'D2 错误文案保留（含 code/error）')
  }

  console.log(`\n✅ platform tabs：${pass} 项全过`)
}

main().catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exit(1)
})
