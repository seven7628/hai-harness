#!/usr/bin/env node
// D3-A Slice 6b 验收（Node 直接跑，无需浏览器/Electron）：tokens lint 徽标。
//
// 这条链的失败模式全是"看起来没坏"，所以每一条单独钉：
//   ① 报告自带的 `ok` 是"没有 error 级问题"，**不是**命令成功 —— 有 3 个错误的成功报告
//      若被读成"检查失败"，徽标会永远显示一个错误入口，而真相是"这一版有 3 处要修"；
//   ② 同一版重复调用（StrictMode 双跑 / 两个徽标同时挂载）必须只发一次 IPC；
//   ③ 旧版本的响应晚到，绝不能盖掉新版本的报告（否则用户看的是上一版的错误数）；
//   ④ 非 design / 没有版本号 / 改稿在途 → 不发请求（bridge 会回 UNSUPPORTED，
//      工具条上多一个永远红的徽标比不显示更糟）；
//   ⑤ 截断（200 条上限 / 我们只列 30 条）必须如实说，不能把"只报了这些"当成"只有这些"。
//
// 用法：cd desktop/app && node scripts/test-artifact-lint.mjs
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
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

// 1) localStorage 垫片（store 模块加载时读偏好/标题覆盖）
const mem = new Map()
global.localStorage = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
}

// 2) mock window.desktop —— **必须在 require bundle 之前**摆好（store 求值即 claim 桥）。
//    这里刻意只给最小面：lint 走的是 bridge 直连（DesktopApi.artifactLint），
//    与 showItemInFolder/embedHide 同一条通路。
const calls = { lint: [] }
let lintReply = null
global.window = {
  desktop: {
    command: async () => ({ ok: true }),
    artifactLint: async (req) => {
      calls.lint.push(req)
      // 可以是函数：并发/乱序场景要控制"哪一次先回来"。
      if (typeof lintReply === 'function') return lintReply(req)
      return lintReply ?? { ok: true, artifact_id: req.id, version: req.version, counts: { error: 0, warn: 0 }, issues: [], boards: [], truncated: false, tokens: {}, warnings: [] }
    },
  },
}
global.window.__haiClaimHostApi = () => global.window.desktop ?? null

// 3) esbuild 打包真实 store + 徽标组件 → CJS → require。
//    组件走 SSR（react-dom/server）渲成字符串：不需要浏览器，也能钉住"哪个状态渲染成
//    哪个 DOM"（类名/计数/aria）—— 徽标最容易坏的地方正是"状态判定对了但渲染错了"。
//    store 与组件必须在**同一个 bundle** 里（两个 bundle = 两份 store 实例，测试设的状态
//    渲染时读不到）。
const dir = mkdtempSync(join(tmpdir(), 'artifact-lint-'))
const entryFile = join(dir, 'entry.tsx')
writeFileSync(entryFile, `
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { ArtifactLintBadge, ArtifactLintPopoverBody } from ${JSON.stringify(join(__dirname, '../src/components/ArtifactLintBadge.tsx'))}
export { useAppStore } from ${JSON.stringify(join(__dirname, '../src/store/useAppStore.ts'))}
export function renderBadge(srcPath) {
  return renderToStaticMarkup(createElement(ArtifactLintBadge, { srcPath }))
}
export function renderBody(props) {
  return renderToStaticMarkup(createElement(ArtifactLintPopoverBody, props))
}
`)
const outfile = join(dir, 'bundle.cjs')
await build({
  entryPoints: [entryFile],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  jsx: 'automatic',
  // 入口文件在 /tmp：bare import（react / react-dom）要显式给一条解析根，
  // 否则 esbuild 从 /tmp 往上找不到 node_modules。
  nodePaths: [join(__dirname, '../node_modules')],
  outfile,
  logLevel: 'silent',
  loader: { '.md': 'text', '.svg': 'text', '.png': 'dataurl' },
})
const { useAppStore, renderBadge, renderBody } = require(outfile)

// 4) 纯函数单独打包一份（store 包里没导出它们）
const libFile = join(dir, 'artifactLint.cjs')
await build({
  entryPoints: [join(__dirname, '../src/lib/artifactLint.ts')],
  bundle: true, format: 'cjs', platform: 'node', outfile: libFile, logLevel: 'silent',
})
const L = require(libFile)

const WS = '/mock/ws'
const ID = 'art_3f9a2c1b'
const SRC = `artifact:${ID}`

const ISSUE = {
  rule: 'L1_COLOR_LITERAL', severity: 'error', file: 'artifacts/landing/boards/home.html',
  line: 12, col: 3, message: 'inline colour literal', snippet: '  color: #ff0000;\n  margin: 0;',
}

function designInfo(type = 'design') {
  return { mode: 'full', reason: 'DESIGN_OK', editable: true, entry: 'artifacts/landing/boards/home.html', type, partial: false, max_elements: 8, boards: [{ id: 'home', title: '首页', entry: 'artifacts/landing/boards/home.html' }] }
}

function reset(patch = {}) {
  calls.lint.length = 0
  lintReply = null
  useAppStore.setState({
    workspace: WS,
    activeSessionId: 's1',
    artifactLint: {},
    artifactViewMeta: {},
    artifactDesign: {},
    artifactDesignBusy: {},
    artifacts: { items: [{ id: ID, title: 'Landing', type: 'design', latest: 3 }], total: 1, loading: false, error: '', q: '', sort: 'updated', type: '', readonly: false },
    toast: null,
    ...patch,
  })
}

// —— 纯函数：回执 → 报告 ——
function helperCases() {
  console.log('\n· 纯函数（形状 / 计数 / 截断 / 排序 / 规则文案）')

  // ① 报告自带 ok=false（有 error）但形状是报告 —— 必须读成 ready，不是"命令失败"
  const withErrors = L.normalizeLintReply({
    ok: false, artifact_id: ID, version: 3, counts: { error: 1, warn: 2 }, issues: [ISSUE],
    boards: ['home'], truncated: false, tokens: { color: 12 }, warnings: ['no design system'],
  }, 3)
  assert(withErrors.ok === false && withErrors.counts.error === 1, '报告 ok=false 只表示"有 error 级问题"')
  assert(L.lintReplyLooksLikeReport({ ok: false, counts: { error: 1, warn: 0 } }) === true,
    '有 counts 的回执就是一份报告（即使 ok=false）')
  assert(L.lintReplyLooksLikeReport({ ok: false, error: 'boom', code: 'BAD_REQUEST' }) === false,
    '失败回执不是报告')

  // ② 形状补齐：缺 counts 从 issues 现算、缺 version 用请求版本兜底
  const derived = L.normalizeLintReply({ ok: true, issues: [ISSUE, { ...ISSUE, rule: 'L3_Z_INDEX', severity: 'warn', line: 3 }] }, 7)
  assert(derived.counts.error === 1 && derived.counts.warn === 1, '缺 counts 时必须从 issues 现算')
  assert(derived.version === 7, '回执没带版本时用请求版本兜底（否则徽标永远以为版本不匹配）')
  assert(derived.ok === false, '有 error 级问题时报告 ok=false（与 Go 的 rep.OK 同一条判据）')

  // ③ 脏数据不炸：未知字段/坏类型降级
  const dirty = L.normalizeLintReply({ ok: true, counts: { error: 'x', warn: 2 }, issues: [null, 42, { rule: 7, severity: 'fatal', line: '9' }], tokens: { a: 'nope', b: 3 } }, 1)
  // counts 里有一个坏值 → 整份 counts 作废、按 issues 现算（宁可重算，也不要一半可信的计数）
  assert(dirty.counts.warn === 3 && dirty.counts.error === 0 && dirty.issues.length === 3,
    '坏字段降级但不丢行（不能静默少报）')
  assert(dirty.issues[2].severity === 'warn' && dirty.issues[2].line === 9, '未知严重度按 warn、字符串行号转数字')
  assert(dirty.tokens.b === 3 && dirty.tokens.a === undefined, 'tokens 只收数字')

  // ④ 排序：error 优先，其次文件/行/列/规则
  const sorted = L.sortLintIssues([
    { ...ISSUE, rule: 'L3_Z_INDEX', severity: 'warn', file: 'b.html', line: 1 },
    { ...ISSUE, severity: 'error', file: 'z.html', line: 9 },
    { ...ISSUE, severity: 'error', file: 'a.html', line: 2 },
  ])
  assert(sorted[0].severity === 'error' && sorted[0].file === 'a.html', 'error 优先，再按文件字典序')
  assert(sorted[2].severity === 'warn', 'warn 排在所有 error 之后')

  // ⑤ 截断：limit 之外折成 hidden；bridge 的 truncated 单独如实保留
  const many = { ...withErrors, issues: Array.from({ length: 45 }, (_, i) => ({ ...ISSUE, line: i + 1 })), truncated: false }
  const cut = L.lintIssueRows(many, 30)
  assert(cut.rows.length === 30 && cut.total === 45 && cut.hidden === 15, '列 30 条、其余折成 hidden（不静默丢）')
  assert(cut.truncated === true, 'hidden > 0 也算"结果不完整"')
  const bridgeCut = L.lintIssueRows({ ...many, issues: [ISSUE], truncated: true }, 30)
  assert(bridgeCut.truncated === true && bridgeCut.hidden === 0, 'bridge 的 truncated 与"我们没列完"是两件事，都要保留')

  // ⑥ 位置/片段/规则文案
  assert(L.lintIssueLocation(ISSUE) === 'artifacts/landing/boards/home.html:12:3', '完整位置 file:line:col')
  assert(L.lintIssueWhere(ISSUE) === 'home.html:12', '行内短位置只留文件名（浮层只有 ~348px）')
  assert(L.lintSnippetText(ISSUE.snippet) === 'color: #ff0000; margin: 0;', 'snippet 折成一行并去空白')
  assert(L.lintSnippetText('x'.repeat(200), 10).length === 10, 'snippet 限长含省略号')
  const tZh = (k) => (k === 'artifacts.lint.rule.L1_COLOR_LITERAL' ? '颜色字面量' : k)
  assert(L.lintRuleLabel('L1_COLOR_LITERAL', tZh) === '颜色字面量', '已知规则查表')
  assert(L.lintRuleLabel('L9_FUTURE_RULE', tZh) === 'L9_FUTURE_RULE', '未知规则原样显示 id（协议常量比"未知问题"有用）')

  // ⑦ 徽标形态：非 design / 无版本 → hidden；版本不匹配 → loading（旧报告不冒充新版本）
  const ready = { status: 'ready', version: 3, seq: 1, report: withErrors }
  assert(L.lintBadgeModel({ isDesign: false, version: 3, entry: ready }).kind === 'hidden', '非 design 不渲染')
  assert(L.lintBadgeModel({ isDesign: true, version: 0, entry: ready }).kind === 'hidden', '没有版本号不渲染')
  assert(L.lintBadgeModel({ isDesign: true, version: 3, entry: undefined }).kind === 'loading', '还没拉过 → 骨架')
  assert(L.lintBadgeModel({ isDesign: true, version: 4, entry: ready }).kind === 'loading', '条目版本 ≠ 当前版本 → 骨架（不是旧数字）')
  const issuesModel = L.lintBadgeModel({ isDesign: true, version: 3, entry: ready })
  assert(issuesModel.kind === 'issues' && issuesModel.errors === 1 && issuesModel.warns === 2, '有错误 → issues 计数')
  assert(L.lintBadgeModel({ isDesign: true, version: 3, entry: { ...ready, report: { ...withErrors, counts: { error: 0, warn: 0 }, issues: [] } } }).kind === 'clean', '零问题 → clean')
  assert(L.lintBadgeModel({ isDesign: true, version: 3, entry: { status: 'error', version: 3, seq: 2, error: 'boom' } }).kind === 'error', '失败 → 错误入口')
  assert(L.lintBadgeModel({ isDesign: true, version: 3, entry: { status: 'unsupported', version: 3, seq: 3 } }).kind === 'unsupported', '能力缺失 → unsupported（组件据此不渲染）')

  // ⑧ 目标判定：四种不发请求的理由
  const base = { srcPath: SRC, type: 'design', pinned: 0, viewVersion: 3 }
  assert(L.lintTargetOf(base).ok === true && L.lintTargetOf(base).version === 3, 'design + 有版本 → 可以跑')
  assert(L.lintTargetOf({ ...base, type: 'html' }).reason === 'not-design', 'html 产物不跑 lint')
  assert(L.lintTargetOf({ ...base, srcPath: 'src/app.ts' }).reason === 'not-artifact', '普通文件标签不跑 lint')
  assert(L.lintTargetOf({ ...base, viewVersion: 0 }).reason === 'no-version', '没有版本号不跑 lint')
  assert(L.lintTargetOf({ ...base, publishing: true }).reason === 'publishing', '改稿在途 → 等新版本')
  assert(L.lintTargetOf({ ...base, pinned: 5 }).version === 5, '钉住版本的标签按钉住的那一版查')

  // ⑨ i18n：六条规则的文案两种语言都要有；组件里用到的 artifacts.lint.* 键一个都不能缺
  const i18nSrc = readFileSync(join(__dirname, '../src/i18n.ts'), 'utf8')
  for (const rule of L.LINT_RULES) {
    const hits = i18nSrc.split(`'artifacts.lint.rule.${rule}'`).length - 1
    assert(hits === 2, `规则 ${rule} 的文案在 zh/en 各一条（实际 ${hits}）`)
  }
  const badgeSrc = readFileSync(join(__dirname, '../src/components/ArtifactLintBadge.tsx'), 'utf8')
  const keys = [...new Set([...badgeSrc.matchAll(/t\('(artifacts\.lint\.[a-zA-Z.]+)'\)/g)].map((m) => m[1]))]
  const missing = keys.filter((k) => i18nSrc.split(`'${k}'`).length - 1 < 2)
  assert(missing.length === 0, `组件用到的 lint 文案键都在 zh/en 里（缺：${missing.join(', ') || '无'}）`)
  assert(keys.length >= 12, `组件确实用了一批 lint 文案键（实际 ${keys.length} 个）`)
}

// —— store：拉取纪律 ——
async function storeCases() {
  console.log('\n· store.fetchArtifactLint（每版一次 / 在途去重 / 旧响应不覆盖）')

  // ① 非 design：不发请求
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo('html'), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  const r1 = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(r1.ok === false && r1.code === 'UNSUPPORTED', `非 design 必须明确回 UNSUPPORTED（实际 ${JSON.stringify(r1)}）`)
  assert(calls.lint.length === 0, `非 design 不得发 IPC（实际 ${calls.lint.length} 次）`)
  assert(!useAppStore.getState().artifactLint[SRC], '非 design 不写缓存（徽标不该记住一个假的 unsupported）')

  // ② design + 版本：一次 IPC，payload 带 workspace/id/version
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  lintReply = { ok: true, artifact_id: ID, version: 3, version_id: 'vid3', kind: 'stamp', boards: ['home'], counts: { error: 1, warn: 2 }, issues: [ISSUE], truncated: false, tokens: { color: 4 }, warnings: [] }
  const r2 = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(r2.ok === true && r2.status === 'ready', `成功拉取应回 ready（实际 ${JSON.stringify({ ok: r2.ok, status: r2.status })}）`)
  assert(calls.lint.length === 1, `应恰好一次 IPC（实际 ${calls.lint.length}）`)
  assert(calls.lint[0].workspace === WS && calls.lint[0].id === ID && calls.lint[0].version === 3,
    `payload 必须带 workspace/id/version：${JSON.stringify(calls.lint[0])}`)
  const cachedEntry = useAppStore.getState().artifactLint[SRC]
  assert(cachedEntry.status === 'ready' && cachedEntry.version === 3 && cachedEntry.report.counts.error === 1, '缓存条目记版本与报告')

  // ③ 同版本再来：缓存命中，不再发 IPC
  const r3 = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(r3.cached === true && calls.lint.length === 1, `同版本必须命中缓存（实际又发了 ${calls.lint.length - 1} 次）`)

  // ④ 并发：两个调用同时发起，只发一次
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  lintReply = async () => {
    await sleep(30)
    return { ok: true, artifact_id: ID, version: 3, counts: { error: 0, warn: 0 }, issues: [], boards: [], truncated: false, tokens: {}, warnings: [] }
  }
  const [a, b] = await Promise.all([
    useAppStore.getState().fetchArtifactLint(SRC),
    useAppStore.getState().fetchArtifactLint(SRC),
  ])
  assert(calls.lint.length === 1, `并发两次只能发一次 IPC（实际 ${calls.lint.length} 次）`)
  assert(a.ok === true && b.ok === true, '两个调用都要拿到结果（复用同一个 promise）')

  // ⑤ 旧版本的响应晚到：不得覆盖新版本的报告
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  let releaseV3
  const v3Gate = new Promise((r) => { releaseV3 = r })
  lintReply = async (req) => {
    if (req.version === 3) {
      await v3Gate
      return { ok: true, artifact_id: ID, version: 3, counts: { error: 9, warn: 0 }, issues: [], boards: [], truncated: false, tokens: {}, warnings: [] }
    }
    return { ok: true, artifact_id: ID, version: 4, counts: { error: 0, warn: 0 }, issues: [], boards: [], truncated: false, tokens: {}, warnings: [] }
  }
  const p3 = useAppStore.getState().fetchArtifactLint(SRC) // v3 挂在路上
  // 发布 → 标签版本前移 → 徽标按新版本再拉一次
  useAppStore.setState({ artifactViewMeta: { [SRC]: { title: 'Landing', version: 4 } } })
  await useAppStore.getState().fetchArtifactLint(SRC)
  assert(useAppStore.getState().artifactLint[SRC].version === 4, '新版本先到：缓存记 v4')
  releaseV3()
  await p3
  const afterStale = useAppStore.getState().artifactLint[SRC]
  assert(afterStale.version === 4 && afterStale.report.counts.error === 0,
    `v3 的旧响应不得覆盖 v4（实际 version=${afterStale.version} error=${afterStale.report?.counts.error}）`)

  // ⑥ 报告带 ok=false（有 error）但形状完整：必须读成 ready（不是"检查失败"）
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  lintReply = { ok: false, artifact_id: ID, version: 3, counts: { error: 3, warn: 1 }, issues: [ISSUE], boards: ['home'], truncated: false, tokens: {}, warnings: [] }
  const r6 = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(r6.status === 'ready', `"检查出问题"不是"检查失败"（实际 ${r6.status}）`)
  assert(useAppStore.getState().artifactLint[SRC].report.counts.error === 3, '报告照常写入（错误数就是结论）')

  // ⑦ 失败回执：error 状态 + 原因（不弹 toast，但原因要在）
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  lintReply = { ok: false, error: 'bridge 忙', code: 'BAD_REQUEST' }
  const r7 = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(r7.status === 'error' && /bridge/.test(useAppStore.getState().artifactLint[SRC].error ?? ''),
    `失败回执 → error + 原因（实际 ${JSON.stringify(r7)}）`)
  assert(useAppStore.getState().toast === null, '后台检查失败不弹 toast（不打断用户）')

  // ⑧ 通道不存在（旧 preload）：unsupported，徽标不渲染
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  const savedLint = global.window.desktop.artifactLint
  delete global.window.desktop.artifactLint
  const r8 = await useAppStore.getState().fetchArtifactLint(SRC)
  global.window.desktop.artifactLint = savedLint
  assert(r8.status === 'unsupported', `没有通道 → unsupported（实际 ${r8.status}）`)
  assert(L.lintBadgeModel({ isDesign: true, version: 3, entry: useAppStore.getState().artifactLint[SRC] }).kind === 'unsupported',
    '徽标据 unsupported 不渲染（能力缺失不是 lint 失败）')
  // 而且必须**落缓存**：否则每次渲染都重试一次，徽标永远停在骨架屏上
  const again8 = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(again8.cached === true && useAppStore.getState().artifactLint[SRC].status === 'unsupported',
    '没有通道也要落缓存（否则徽标永远在骨架屏）')

  // ⑧b 有通道但没有工作区：落 error（不是永远在查）
  reset()
  useAppStore.setState({
    workspace: '',
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  const r8b = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(r8b.status === 'error' && calls.lint.length === 0, `没有工作区 → error 且不发 IPC（实际 ${r8b.status}）`)
  assert(L.lintBadgeModel({ isDesign: true, version: 3, entry: useAppStore.getState().artifactLint[SRC] }).kind === 'error',
    '没有工作区时徽标给错误入口，而不是永远转骨架')

  // ⑨ 改稿在途：不发请求（现在拉到的新版本还没生成）
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: true, enabled: true, inspector: 'ready', busy: true } },
    artifactDesignBusy: { [SRC]: true },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  const r9 = await useAppStore.getState().fetchArtifactLint(SRC)
  assert(r9.code === 'BUSY' && calls.lint.length === 0, `改稿在途不发请求（实际 code=${r9.code} 请求 ${calls.lint.length} 次）`)

  // ⑩ force：用户显式点「重新检查」→ 绕过缓存
  reset()
  useAppStore.setState({
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
    artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
  })
  await useAppStore.getState().fetchArtifactLint(SRC)
  await useAppStore.getState().fetchArtifactLint(SRC, { force: true })
  assert(calls.lint.length === 2, `force 必须重拉一次（实际 ${calls.lint.length} 次）`)

  // ⑪ 版本前移时设计态搬家：lint 缓存不跟过去（新版本要重新查）
  reset()
  useAppStore.setState({
    artifactLint: { [SRC]: { status: 'ready', version: 3, seq: 1, report: L.normalizeLintReply({ counts: { error: 1, warn: 0 }, issues: [ISSUE] }, 3) } },
    artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: true, enabled: true, inspector: 'ready', busy: false } },
  })
  useAppStore.getState().moveDesignState(SRC, `${SRC}@v4`)
  assert(!useAppStore.getState().artifactLint[SRC], '搬家后旧 srcPath 的 lint 缓存要删掉（否则永远留一个旧版本的报告）')
  assert(!useAppStore.getState().artifactLint[`${SRC}@v4`], '新 srcPath 不继承旧版本报告（挂载时按 v4 自己拉）')
}

// —— 组件：SSR 渲染出的 DOM（状态 → 类名/计数/aria）——
function renderCases() {
  console.log('\n· 徽标渲染（SSR：状态 → 类名 / 计数 / aria）')

  // 静音 React 的 "useLayoutEffect does nothing on the server"：这里刻意用 SSR 验静态形状。
  const origError = console.error
  const render = (srcPath) => {
    console.error = () => {}
    try {
      return renderBadge(srcPath)
    } finally {
      console.error = origError
    }
  }

  const readyEntry = { status: 'ready', version: 3, seq: 1, report: L.normalizeLintReply({ ok: false, artifact_id: ID, version: 3, counts: { error: 1, warn: 2 }, issues: [ISSUE], boards: ['home'], tokens: { color: 4 } }, 3) }
  // zustand v5 的 SSR 快照取的是 **initial state**（不是当前 state），所以渲染前要把
  // 初始状态对象就地改成目标状态。这是**测试侧的垫片**：浏览器里 useSyncExternalStore
  // 走的是 getState，生产代码不依赖它。
  const mount = (patch) => {
    const next = {
      workspace: WS,
      artifactLint: {},
      artifactDesign: { [SRC]: { sid: 's1', capability: designInfo(), wanted: false, enabled: false, inspector: 'ready', busy: false } },
      artifactViewMeta: { [SRC]: { title: 'Landing', version: 3 } },
      ...patch,
    }
    useAppStore.setState(next)
    Object.assign(useAppStore.getInitialState(), next)
  }

  // ① 有错误：错误点 + 计数、提醒点 + 计数，aria 带版本与数量
  mount({ artifactLint: { [SRC]: readyEntry } })
  let html = render(SRC)
  assert(/class="at-lint issues/.test(html), `有错误 → issues 形态（实际 ${html.slice(0, 80)}）`)
  assert((html.match(/at-lint-dot err/g) ?? []).length === 1 && /class="at-lint-num">1</.test(html), '错误点 + 计数 1')
  assert((html.match(/at-lint-dot warn/g) ?? []).length === 1 && /class="at-lint-num">2</.test(html), '提醒点 + 计数 2')
  assert(/aria-label="v3：1 个错误、2 个提醒/.test(html), `aria 要说清版本与数量（实际 ${html.match(/aria-label="[^"]*"/)?.[0]}）`)
  assert(!/vv\d/.test(html), `版本号不能叠成 "vv3"（模板自带 v 前缀，实际 ${html.match(/v+v\d+/)?.[0] ?? '无'}）`)
  assert(/aria-haspopup="dialog"/.test(html) && /aria-expanded="false"/.test(html), '触发钮声明弹出层（关闭时不占 aria-expanded=true）')
  assert(!/at-lint-pop/.test(html), '关闭时不得渲染浮层（不挡预览）')

  // ② 干净：勾，不显示 0
  mount({ artifactLint: { [SRC]: { ...readyEntry, report: L.normalizeLintReply({ ok: true, artifact_id: ID, version: 3, counts: { error: 0, warn: 0 }, issues: [], boards: ['home'] }, 3) } } })
  html = render(SRC)
  assert(/class="at-lint clean/.test(html) && /at-lint-check/.test(html), '零问题 → clean + 勾')
  assert(!/at-lint-num/.test(html), '干净状态不显示 0（勾本身就是结论）')

  // ③ 失败：紧凑错误入口，原因在 title 里
  mount({ artifactLint: { [SRC]: { status: 'error', version: 3, seq: 2, error: 'bridge 忙' } } })
  html = render(SRC)
  assert(/class="at-lint error/.test(html) && /at-lint-bang/.test(html), '失败 → 紧凑错误入口（不是坏徽标）')
  assert(/title="检查失败：bridge 忙"/.test(html), '失败原因在 title 里（不是只说"失败"）')
  assert(!/title="Lint failed/.test(html), '中文界面不串英文（title 走 i18n 模板，不拼全角冒号）')

  // ④ 加载中：骨架 + aria-busy
  mount({ artifactLint: {} })
  html = render(SRC)
  assert(/class="at-lint loading/.test(html) && /aria-busy="true"/.test(html), '加载中 → 骨架 + aria-busy')
  assert((html.match(/at-lint-skel/g) ?? []).length === 2, '骨架是两根安静的小条（不是转圈）')

  // ⑤ 非 design / 没有版本 / 能力缺失：什么都不渲染
  mount({ artifactLint: { [SRC]: readyEntry }, artifactDesign: { [SRC]: { sid: 's1', capability: designInfo('html'), wanted: false, enabled: false, inspector: 'ready', busy: false } } })
  assert(render(SRC) === '', 'html 产物不渲染徽标')
  mount({ artifactLint: { [SRC]: readyEntry }, artifactViewMeta: { [SRC]: { title: 'Landing', version: 0 } } })
  assert(render(SRC) === '', '没有版本号不渲染徽标')
  mount({ artifactLint: { [SRC]: { status: 'unsupported', version: 3, seq: 1 } } })
  assert(render(SRC) === '', '能力缺失（旧 preload）不渲染徽标')

  // ⑥ 版本前移：旧报告不冒充新版本（退回骨架，而不是显示 v3 的 1 个错误）
  mount({ artifactLint: { [SRC]: readyEntry }, artifactViewMeta: { [SRC]: { title: 'Landing', version: 4 } } })
  html = render(SRC)
  assert(/class="at-lint loading/.test(html), 'v3 的报告不得当成 v4 显示（退回骨架）')
}

// —— 浮层内容：SSR 渲染（列表 / 截断说明 / warnings / 空态 / 失败态）——
function popoverCases() {
  console.log('\n· 浮层内容（SSR：列表 / N more / 截断 / warnings / 空态 / 失败）')

  const origError = console.error
  const renderBodySafe = (props) => {
    console.error = () => {}
    try {
      return renderBody(props)
    } finally {
      console.error = origError
    }
  }
  const modelOf = (report) => L.lintBadgeModel({ isDesign: true, version: 3, entry: { status: 'ready', version: 3, seq: 1, report } })
  const propsOf = (report, opts = {}) => ({
    model: modelOf(report),
    report,
    rows: L.lintIssueRows(report, opts.limit ?? 30),
    activeIdx: 0,
    copiedIdx: -1,
    popId: 'pop',
    onActive: () => {},
    rowRef: () => {},
    onCopy: () => {},
    onRetry: () => {},
    onClose: () => {},
  })

  // ① 45 条 → 列 30、其余折成「还有 15 条未列出」
  const many = L.normalizeLintReply({
    ok: false, artifact_id: ID, version: 3, counts: { error: 45, warn: 0 },
    issues: Array.from({ length: 45 }, (_, i) => ({ ...ISSUE, line: i + 1 })),
    boards: ['home', 'pricing'], tokens: { color: 4, space: 2 }, truncated: false, warnings: [],
  }, 3)
  let html = renderBodySafe(propsOf(many))
  assert((html.match(/role="option"/g) ?? []).length === 30, `最多列 30 条（实际 ${(html.match(/role="option"/g) ?? []).length}）`)
  assert(/还有 15 条未列出/.test(html), '没列出来的 15 条要如实说（少报比不报更危险）')
  assert(/2 块画板 · 2 个 token/.test(html), `脚注写清检查范围（实际 ${html.match(/\d+ 块画板[^<]*/)?.[0]}）`)
  assert(/45 个错误/.test(html) && /0 个提醒/.test(html), '头部计数与报告一致')
  assert(!/报告被截断/.test(html), 'bridge 没截断时不说"被截断"')

  // ② bridge 截断：单独一句（与"我们没列完"不是一回事）
  const truncated = L.normalizeLintReply({ ok: false, artifact_id: ID, version: 3, counts: { error: 1, warn: 0 }, issues: [ISSUE], truncated: true, warnings: ['3 个画板超过 2MB，没有扫描'] }, 3)
  html = renderBodySafe(propsOf(truncated))
  assert(/报告被截断了/.test(html), 'truncated=true 必须如实说明')
  assert(/超过 2MB，没有扫描/.test(html) && /报告说明/.test(html), 'warnings 单列一块（不是混进问题列表）')
  assert(!/还有 \d+ 条未列出/.test(html), '只有 1 条时不说"还有 N 条"')

  // ③ 单条问题的行内信息：规则文案 / 文件:行 / 消息 / 片段 / aria
  html = renderBodySafe(propsOf(truncated))
  assert(/颜色字面量/.test(html), '规则 id 翻成文案（不把 L1_COLOR_LITERAL 直接摆给用户）')
  assert(/home.html:12/.test(html), '行内短位置是 文件:行')
  assert(/title="artifacts\/landing\/boards\/home.html:12:3/.test(html), '完整位置在 title 里（含列）')
  assert(/inline colour literal/.test(html), '消息正文要显示')
  assert(/color: #ff0000; margin: 0;/.test(html), 'snippet 折成一行显示')
  assert(/aria-label="错误：颜色字面量，位置 home.html:12。inline colour literal"/.test(html), `行的 aria 要读得懂（实际 ${html.match(/aria-label="错误[^"]*"/)?.[0]}）`)
  assert(/aria-selected="true"/.test(html) && /tabindex="0"/.test(html), '当前行是唯一的 Tab 位（roving tabindex）')
  assert(/role="listbox"/.test(html), '列表有 listbox 语义')

  // ④ 干净：空态文案，不出现列表
  const clean = L.normalizeLintReply({ ok: true, artifact_id: ID, version: 3, counts: { error: 0, warn: 0 }, issues: [], boards: ['home'], tokens: {}, warnings: [] }, 3)
  html = renderBodySafe(propsOf(clean))
  assert(/这一版没有发现问题/.test(html), '干净态给结论，不是空白')
  assert(!/role="listbox"/.test(html), '干净态不渲染空列表')

  // ⑤ 失败：原因 + 重试，且不假装是报告
  html = renderBodySafe({
    model: { kind: 'error', errors: 0, warns: 0, version: 3, error: 'bridge 忙' },
    report: undefined,
    rows: { rows: [], total: 0, hidden: 0, truncated: false },
    activeIdx: 0, copiedIdx: -1, popId: 'pop',
    onActive: () => {}, rowRef: () => {}, onCopy: () => {}, onRetry: () => {}, onClose: () => {},
  })
  assert(/role="alert"/.test(html) && /bridge 忙/.test(html), '失败态是 alert + 真实原因')
  assert(/检查是只读的旁路/.test(html), '失败态要说清"不影响预览/发布"（别让用户以为产物坏了）')
  assert(/重新检查/.test(html), '失败态给重试入口')

  // ⑥ 加载中：骨架 + 状态语义
  html = renderBodySafe({
    model: { kind: 'loading', errors: 0, warns: 0, version: 3 },
    report: undefined,
    rows: { rows: [], total: 0, hidden: 0, truncated: false },
    activeIdx: 0, copiedIdx: -1, popId: 'pop',
    onActive: () => {}, rowRef: () => {}, onCopy: () => {}, onRetry: () => {}, onClose: () => {},
  })
  assert(/role="status"/.test(html) && /aria-busy="true"/.test(html) && /正在检查这一版/.test(html), '加载态有 role=status + 文案')
}

async function main() {
  assert(typeof useAppStore.getState().fetchArtifactLint === 'function', 'store 必须有 fetchArtifactLint（D3-A Slice 6b）')
  helperCases()
  await storeCases()
  renderCases()
  popoverCases()
  console.log(`\nPASS ${pass} 项断言（D3-A Slice 6b tokens lint 徽标）`)
}

main().catch((e) => {
  console.error(`\nFAIL: ${e?.message ?? e}`)
  process.exit(1)
})
