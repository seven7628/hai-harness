// 产物页「Ask HAI / Start a session」→ 宿主的会话选择回归（真实 store + esbuild，Node 直接跑）。
//
// 背景（2026-12 用户两次报障）：
//   ① Shell 的 Ask HAI 发 open_session，Electron 的 ipc 把它按「不认识的 type」静默丢掉
//      → 点了什么都没发生（所有产物类型通用）。那一跳现在在 e2e 里钉着。
//   ② 修好管道后**不能**自动跳到产物绑定的会话：用户可能在 Session1 里正写着东西。
//      产物不是只能绑一个会话 —— 点 Ask HAI 要弹出「用哪个会话聊」，四选一由人选。
//      本文件钉的就是 ②：open 只设置 askTarget、绝不切会话；每个选项各走各的路。
//
// 用法：npm run test:platform-chat
import { build } from 'esbuild'
import assert from 'node:assert'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)

// 1) shim localStorage（store 模块加载时读项目树/偏好）
const mem = new Map()
const localStorageShim = {
  getItem: (k) => (mem.has(k) ? mem.get(k) : null),
  setItem: (k, v) => mem.set(k, String(v)),
  removeItem: (k) => mem.delete(k),
  clear: () => mem.clear(),
}

// 2) 假宿主 api：store 的 `bridge` 是模块求值时就 claim 的常量，所以 fake 必须在
//    require(bundle) **之前**摆到 window.desktop 上（lib/bridge.ts 的探针兼容口）。
const pickCalls = []
const fakePlatform = {
  sessionPick: async (p) => {
    pickCalls.push(p)
    return { ok: true, data: { sessionId: `picked-${p.mode}`, workspace: '/mock/proj', mode: p.mode } }
  },
}
globalThis.window = {
  // 有桥 = 走 electron transport（其余命令都给个空实现：本测试只关心会话切换的状态机，
  // 不关心 new_session 的回执；真回执由 e2e 与 bridge 测试覆盖）。
  desktop: {
    platform: fakePlatform,
    command: async () => ({ ok: true }),
    onEvent: () => () => {},
    onExit: () => () => {},
  },
  addEventListener() {},
  removeEventListener() {},
  setTimeout: globalThis.setTimeout,
  clearTimeout: globalThis.clearTimeout,
  requestAnimationFrame: (fn) => globalThis.setTimeout(fn, 0),
  innerWidth: 1440,
  innerHeight: 900,
  desktop_claimed: true,
}
globalThis.localStorage = localStorageShim
window.localStorage = localStorageShim

// 3) esbuild 打包 store（含真实 mock transport）
const dir = mkdtempSync(join(tmpdir(), 'platform-chat-'))
const outfile = join(dir, 'store-bundle.cjs')
const assetPlugin = {
  name: 'asset-suffix',
  setup(b) {
    b.onResolve({ filter: /\?(raw|url|no-inline)$/ }, () => ({ path: 'asset', namespace: 'asset-stub' }))
    b.onLoad({ filter: /.*/, namespace: 'asset-stub' }, () => ({ contents: 'module.exports = ""', loader: 'js' }))
  },
}
// 入口要同时导出 store 与 uiBus：订阅方和投递方必须是**同一个模块实例**，
// 分开打包会各自拿到一份 listeners 表（测试就永远等不到 composer_quote）。
const entry = join(dir, 'entry.ts')
writeFileSync(
  entry,
  [
    `export * from ${JSON.stringify(join(__dirname, '../src/store/useAppStore.ts'))}`,
    `export { subscribeUI, resetUIBusForTest } from ${JSON.stringify(join(__dirname, '../src/lib/uiBus.ts'))}`,
  ].join('\n'),
)
await build({
  entryPoints: [entry],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
  plugins: [assetPlugin],
})
const { useAppStore, subscribeUI, resetUIBusForTest } = require(outfile)

const OWNER_WS = '/mock/proj'
const OWNER = 's_owner'

function setup(extra = {}) {
  useAppStore.setState({
    workspace: '/mock/other',
    activeSessionId: 's_here',
    sessions: [{ id: 's_here', title: 'here' }],
    projects: [
      { path: '/mock/other', sessions: [{ id: 's_here', title: 'here' }] },
      { path: OWNER_WS, sessions: [{ id: OWNER, title: 'owner' }] },
    ],
    recentSessions: [],
    artifactSessions: [],
    views: {},
    toast: undefined,
    askTarget: undefined,
    ...extra,
  })
}
const st = () => useAppStore.getState()

// ===== 1：Ask HAI 只弹选择器，**绝不**自己切会话 =====
setup()
st().openPlatformChat({
  action: 'open',
  session: OWNER,
  workspace: OWNER_WS,
  artifactId: 'art_x',
  title: 'Slides 示例',
  tabId: 'tab1',
})
assert.strictEqual(st().activeSessionId, 's_here', 'Ask HAI 不能把用户从当前会话带走')
assert.strictEqual(st().workspace, '/mock/other', 'Ask HAI 不能切工作区')
const target = st().askTarget
assert.ok(target, '必须弹出「用哪个会话聊」')
assert.strictEqual(target.ownerSession, OWNER)
assert.strictEqual(target.ownerWorkspace, OWNER_WS)
assert.strictEqual(target.project, OWNER_WS, '产物在已登记项目里 → 允许基于项目新建')
assert.strictEqual(target.title, 'Slides 示例')
console.log('PASS 1：Ask HAI 只弹选择器，不切会话/工作区')

// ===== 2：产物不在已登记项目里 → 不给「基于项目新建」（选项要能解释清楚） =====
setup()
st().openPlatformChat({ action: 'open', session: 's_elsewhere', workspace: '/not/a/project', artifactId: 'art_y' })
assert.strictEqual(st().askTarget?.project, '', '不在项目里的产物不该给出「基于项目新建」')
assert.strictEqual(st().activeSessionId, 's_here')
console.log('PASS 2：不在项目里的产物降级为「产物专属会话」')

// ===== 3：选择器里的「就在当前会话问」= 插一份产物引用进草稿，不切会话 =====
setup()
const quotes = []
resetUIBusForTest()
subscribeUI('composer_quote', (d) => quotes.push(d))
st().openPlatformChat({ action: 'open', session: OWNER, workspace: OWNER_WS, artifactId: 'art_z', title: '白板示例' })
await st().chooseAskTarget('current')
assert.strictEqual(st().activeSessionId, 's_here', '「就在当前会话问」不能切会话')
assert.strictEqual(quotes.length, 1, '必须把产物引用插进当前草稿')
assert.match(quotes[0].text, /白板示例/, JSON.stringify(quotes[0]))
assert.match(quotes[0].text, /open-artifact:\/\/artifact\/art_z/, JSON.stringify(quotes[0]))
assert.strictEqual(quotes[0].source?.id, 'artifact:art_z')
assert.ok(!st().askTarget, '选完要收起选择器')
console.log('PASS 3：「就在当前会话问」引用产物、不切会话')

// ===== 4：「原会话 / 产物会话」各走各的 mode，选完真的切过去 =====
// （没有"基于产物新建"：产物专属会话是唯一绑定，见 bridge 的 TestPlatformSessionPickArtifactIsUniqueBinding）
for (const [choice, mode] of [
  ['owner', 'owner'],
  ['artifact', 'artifact'],
]) {
  setup()
  pickCalls.length = 0
  st().openPlatformChat({ action: 'open', session: OWNER, workspace: OWNER_WS, artifactId: 'art_q', title: 'Q' })
  await st().chooseAskTarget(choice)
  assert.strictEqual(pickCalls.length, 1, `${choice} 应调用一次 platform_session_pick`)
  assert.strictEqual(pickCalls[0].mode, mode, `${choice} → mode=${mode}`)
  assert.strictEqual(pickCalls[0].artifactId, 'art_q')
  assert.strictEqual(st().activeSessionId, `picked-${mode}`, `${choice} 应切到回执里的会话`)
  assert.strictEqual(st().workspace, '/mock/proj', `${choice} 应按回执切工作区`)
}
console.log('PASS 4：原会话 / 产物会话 各走各的 mode')

// ===== 5：取消 = 什么都不做（不切会话、不插草稿） =====
setup()
pickCalls.length = 0
st().openPlatformChat({ action: 'open', session: OWNER, workspace: OWNER_WS, artifactId: 'art_c' })
st().closeAskTarget()
assert.ok(!st().askTarget)
assert.strictEqual(st().activeSessionId, 's_here')
assert.strictEqual(pickCalls.length, 0)
console.log('PASS 5：取消不改变任何状态')

// ===== 6：评论/提问求和（ask）只提示，不抢当前会话 =====
setup()
st().openPlatformChat({ action: 'ask', session: OWNER, workspace: OWNER_WS, artifactId: 'art_a' })
assert.strictEqual(st().activeSessionId, 's_here', 'ask 不能把用户切走')
assert.strictEqual(st().toast?.kind, 'ok')
assert.ok(String(st().toast?.msg || '').length > 0, 'ask 要有可见提示（不静默）')
console.log('PASS 6：ask 只提示、不切会话')

// ===== 7：空产物页「Start a session」—— 在产物的项目里开新会话并带走 prompt =====
setup()
st().openPlatformChat({ action: 'new', session: OWNER, workspace: OWNER_WS, prompt: 'Take over artifact' })
assert.strictEqual(st().workspace, OWNER_WS, 'Start a session 应落在产物的项目里')
assert.strictEqual(st().activeSessionId, undefined, 'Start a session 应是新会话（等 new_session 响应）')
assert.ok(!st().toast, `不该有错误提示：${JSON.stringify(st().toast)}`)
console.log('PASS 7：Start a session 在项目里开新会话')

console.log('\n✅ platform chat store 回归全部通过')
