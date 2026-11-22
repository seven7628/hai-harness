// liveView-test.ts —— LiveView 纯模型的单测（node:test，无 DOM / 无 store / 无 Electron）。
//
// 为什么钉这些（计划 §12.1）：
//   · 转移表写错的后果全是**静默的** —— 事件被消费了、状态没动，用户看到的是「点了没
//     反应」或者「崩了却还写着 LIVE」。真复现一次要真视图 + 真崩溃 + 真 TTL。
//   · 单例键写错（用 artifactId / nodeId 而不是 boardId）会让「切节点」变成「新建会话」，
//     旧视图不被隐藏 → 同一块板上两个渲染进程同时显示（L3 红）。
//   · shouldSleep 写错会睡掉用户正在编辑的页面，或者睡掉崩溃现场（证据没了，重载变成重建）。
//
// 跑法：cd desktop/app && npm run test:live-view
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  LIVE_SLEEP_AFTER_MS,
  escLayerOf,
  isLiveActive,
  liveBadgeOf,
  liveKeyOf,
  nextLiveState,
  shouldSleep,
  type LiveSession,
  type LiveState,
  type LiveTarget,
} from './liveView'

const target = (over: Partial<LiveTarget> = {}): LiveTarget => ({
  boardId: 'art_board',
  nodeId: 'n1',
  artifactId: 'art_x',
  version: 3,
  resolvedVersion: 3,
  entry: 'index.html',
  srcPath: 'artifact:art_x@v3',
  sid: 's1',
  ...over,
})

const session = (over: Partial<LiveSession> = {}): LiveSession => ({
  target: target(),
  state: 'ready',
  epoch: 1,
  since: 1000,
  ...over,
})

// —— 一、转移表：合法路径 ——
// 逐条走「进入 → 建视图 → 文档落定 → 显示 → 编辑 → 发布 → 重载 → 回板 → 关闭」，
// 这是用户在板上双击一个节点、改一次稿、再返回的完整路径。
test('nextLiveState：进入 → 建视图 → 落定 → 显示', () => {
  assert.equal(nextLiveState('idle', { type: 'ENTER', target: target() }), 'mounting')
  assert.equal(nextLiveState('mounting', { type: 'VIEW_CREATED', viewId: 't12' }), 'loading')
  assert.equal(nextLiveState('loading', { type: 'DOC_COMMITTED' }), 'ready')
  assert.equal(nextLiveState('ready', { type: 'SHOW' }), 'live')
})

test('nextLiveState：显示 → 隐藏 → 再显示（返回 Board 不结束会话）', () => {
  assert.equal(nextLiveState('live', { type: 'HIDE' }), 'ready')
  assert.equal(nextLiveState('ready', { type: 'SHOW' }), 'live')
  // HIDE 幂等：已经 hidden 的会话再收一次 HIDE 仍是 ready（可见性 effect 会重复下发）
  assert.equal(nextLiveState('ready', { type: 'HIDE' }), 'ready')
})

test('nextLiveState：设计模式开 → 应用 → 发布 → 重载 → 落定', () => {
  assert.equal(nextLiveState('live', { type: 'DESIGN_ON' }), 'editing')
  assert.equal(nextLiveState('editing', { type: 'APPLY' }), 'publishing')
  assert.equal(nextLiveState('publishing', { type: 'PUBLISHED', version: 4 }), 'reloading')
  assert.equal(nextLiveState('reloading', { type: 'DOC_COMMITTED' }), 'live')
  assert.equal(nextLiveState('editing', { type: 'DESIGN_OFF' }), 'live')
})

test('nextLiveState：崩溃 / 版本回收 / 关闭', () => {
  assert.equal(nextLiveState('live', { type: 'PROCESS_GONE', reason: 'crashed' }), 'crashed')
  assert.equal(nextLiveState('loading', { type: 'LOAD_FAIL', error: '404' }), 'crashed')
  assert.equal(nextLiveState('live', { type: 'VERSION_GONE' }), 'pruned')
  assert.equal(nextLiveState('crashed', { type: 'RELOAD' }), 'reloading')
  assert.equal(nextLiveState('live', { type: 'TAB_CLOSED' }), 'closed')
  assert.equal(nextLiveState('live', { type: 'BOARD_CLOSED' }), 'closed')
  assert.equal(nextLiveState('ready', { type: 'BOARD_CLOSED' }), 'closed')
})

test('nextLiveState：activating 能出得去（同 srcPath 复用后必须能回到 ready/live）', () => {
  // 文档的类型与 §3.3 都有 activating，但 §15.3 的表漏了它的出边；不补就永远出不来。
  assert.equal(nextLiveState('activating', { type: 'DOC_COMMITTED' }), 'ready')
  assert.equal(nextLiveState('activating', { type: 'SHOW' }), 'live')
  assert.equal(nextLiveState('activating', { type: 'PROCESS_GONE', reason: 'x' }), 'crashed')
  assert.equal(nextLiveState('activating', { type: 'TAB_CLOSED' }), 'closed')
})

// —— 二、转移表：非法路径必须 null（不许静默吞） ——
test('nextLiveState：非法转移一律 null', () => {
  const illegal: [LiveState, Parameters<typeof nextLiveState>[1]][] = [
    ['loading', { type: 'DESIGN_ON' }],          // 页面还没落定，不可能在设计
    ['loading', { type: 'APPLY' }],              // 没进编辑就不可能发布
    ['mounting', { type: 'DOC_COMMITTED' }],     // 视图还没建，哪来的文档
    ['pruned', { type: 'RELOAD' }],              // 版本被回收，重载救不回来（要换版本）
    ['pruned', { type: 'SHOW' }],
    ['closed', { type: 'SHOW' }],                // 终态
    ['closed', { type: 'RELOAD' }],
    ['crashed', { type: 'SHOW' }],               // 崩溃的视图不许直接显示
    ['publishing', { type: 'DESIGN_ON' }],
    ['idle', { type: 'SHOW' }],
  ]
  for (const [cur, ev] of illegal) {
    assert.equal(nextLiveState(cur, ev), null, `${cur} 收到 ${ev.type} 必须是 null`)
  }
})

test('nextLiveState：未知状态也返回 null（脏数据不许崩）', () => {
  assert.equal(nextLiveState('bogus' as LiveState, { type: 'SHOW' }), null)
})

// —— 三、单例键 ——
test('liveKeyOf：键 = boardId（同板同节点稳定；同板换节点仍是同一个会话）', () => {
  assert.equal(liveKeyOf(target()), 'art_board')
  assert.equal(liveKeyOf(target({ nodeId: 'n2' })), 'art_board', '切节点不换会话（epoch+1）')
  assert.equal(liveKeyOf(target({ srcPath: 'artifact:art_x@v4' })), 'art_board', '换版本也不换会话')
})

test('liveKeyOf：不同板不撞；空 boardId = 不能建会话', () => {
  assert.notEqual(liveKeyOf(target({ boardId: 'art_other' })), liveKeyOf(target()))
  assert.equal(liveKeyOf(target({ boardId: '' })), '')
  assert.equal(liveKeyOf(target({ boardId: '  ' })), '')
  // 同一产物挂两块板：键仍按板分（Q6：latest + pinned 并存不是切换）
  assert.notEqual(liveKeyOf(target({ boardId: 'b1' })), liveKeyOf(target({ boardId: 'b2' })))
})

// —— 四、徽标 ——
test('liveBadgeOf：mounting/live/editing/error 四态映射', () => {
  assert.equal(liveBadgeOf('mounting'), 'opening')
  assert.equal(liveBadgeOf('loading'), 'opening')
  assert.equal(liveBadgeOf('reloading'), 'opening')
  assert.equal(liveBadgeOf('activating'), 'opening')
  assert.equal(liveBadgeOf('live'), 'live')
  assert.equal(liveBadgeOf('editing'), 'live', '编辑中仍是这个节点的 LIVE（页面还在）')
  assert.equal(liveBadgeOf('publishing'), 'live', '发布中页面仍然可读')
  assert.equal(liveBadgeOf('ready'), 'live', '回到 Board 但会话没结束：徽标留着，用户能回去')
  assert.equal(liveBadgeOf('stale'), 'stale')
  assert.equal(liveBadgeOf('pruned'), 'pruned')
  assert.equal(liveBadgeOf('crashed'), 'crashed')
  assert.equal(liveBadgeOf('closed'), null)
  assert.equal(liveBadgeOf('idle'), null)
  assert.equal(liveBadgeOf(undefined), null)
})

test('isLiveActive：只有 idle/closed 不算活着', () => {
  assert.equal(isLiveActive(undefined), false)
  assert.equal(isLiveActive('idle'), false)
  assert.equal(isLiveActive('closed'), false)
  for (const s of ['mounting', 'loading', 'ready', 'live', 'editing', 'publishing', 'reloading', 'stale', 'pruned', 'crashed'] as LiveState[]) {
    assert.equal(isLiveActive(s), true, `${s} 仍占着这块板（返回条要在）`)
  }
})

// —— 五、TTL ——
test('shouldSleep：TTL 内不休眠、到点休眠', () => {
  const s = session({ state: 'ready', since: 1_000 })
  assert.equal(shouldSleep(s, 1_000 + LIVE_SLEEP_AFTER_MS - 1), false, '差 1ms 还不睡')
  assert.equal(shouldSleep(s, 1_000 + LIVE_SLEEP_AFTER_MS), true, '到点就睡')
  assert.equal(shouldSleep(s, 1_000 + LIVE_SLEEP_AFTER_MS * 3), true)
  // ttl 可覆盖（测试/校准用）
  assert.equal(shouldSleep(s, 1_500, 600), false)
  assert.equal(shouldSleep(s, 1_600, 600), true)
})

test('shouldSleep：在用的状态一律不睡', () => {
  const now = 1_000 + LIVE_SLEEP_AFTER_MS * 10
  for (const st of ['mounting', 'loading', 'activating', 'live', 'editing', 'publishing', 'reloading'] as LiveState[]) {
    assert.equal(shouldSleep(session({ state: st, since: 1_000 }), now), false, `${st} 不许休眠`)
  }
})

test('shouldSleep：crashed 永不休眠（崩溃现场是证据）', () => {
  assert.equal(shouldSleep(session({ state: 'crashed', since: 1_000 }), 1_000 + LIVE_SLEEP_AFTER_MS * 100), false)
})

test('shouldSleep：stale/pruned 也算闲置（视图留着没用，睡掉省内存）', () => {
  const now = 1_000 + LIVE_SLEEP_AFTER_MS
  assert.equal(shouldSleep(session({ state: 'stale', since: 1_000 }), now), true)
  assert.equal(shouldSleep(session({ state: 'pruned', since: 1_000 }), now), true)
})

test('shouldSleep：没有会话 / 时间戳非法 = 不睡（宁可多留，不许误睡）', () => {
  assert.equal(shouldSleep(undefined, 1e12), false)
  assert.equal(shouldSleep(session({ since: 0 }), 1e12), false)
  assert.equal(shouldSleep(session({ since: Number.NaN }), 1e12), false)
  assert.equal(shouldSleep(session({ since: 1_000 }), Number.NaN), false)
})

// —— 六、Esc 分层（§11.1）——
//
// 这一段是**回归**：第一版拿 `e.defaultPrevented` 当消费标记，而宿主链挂在 document 的
// 捕获阶段、菜单的 onKeyDown 在 React 根容器的冒泡阶段 —— 捕获永远先到、标记永远是
// false。后果：宿主里任何菜单开着时按 Esc，菜单没关，LiveView 先退了。

test('escLayerOf：宿主浮层优先 —— 菜单开着时整条链让位', () => {
  // 这是那条回归：live + 菜单开着 → null（让菜单自己关），而不是 'exit-live'。
  assert.equal(
    escLayerOf({ hostPopupOpen: true, liveActive: true, designPanelOpen: false, askOpen: false }),
    null,
    '菜单开着时不许退出 LiveView',
  )
  assert.equal(
    escLayerOf({ hostPopupOpen: true, liveActive: true, designPanelOpen: true, askOpen: true }),
    null,
    '浮层优先于所有宿主层（包括属性面板与 Ask）',
  )
})

test('escLayerOf：属性面板 → Ask → 退出 LiveView 的顺序', () => {
  const base = { hostPopupOpen: false, liveActive: true, designPanelOpen: false, askOpen: false }
  assert.equal(escLayerOf({ ...base, designPanelOpen: true }), 'design-panel', '面板最先收')
  assert.equal(escLayerOf({ ...base, designPanelOpen: true, askOpen: true }), 'design-panel', '面板优先于 Ask')
  assert.equal(escLayerOf({ ...base, askOpen: true }), 'ask', '其次收 Ask（不退出 LiveView）')
  assert.equal(escLayerOf(base), 'exit-live', '最后才是退出 LiveView')
})

test('escLayerOf：没有 live 会话且 Ask 关着 → 这条链什么都不做', () => {
  assert.equal(escLayerOf({ hostPopupOpen: false, liveActive: false, designPanelOpen: false, askOpen: false }), null)
  // 没有会话但 Ask 开着（产物标签里叫出来的）：Esc 仍然只收 Ask
  assert.equal(escLayerOf({ hostPopupOpen: false, liveActive: false, designPanelOpen: false, askOpen: true }), 'ask')
})
