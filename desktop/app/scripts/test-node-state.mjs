#!/usr/bin/env node
// 节点状态轴的验收（P0-F1；计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md
// §3.4.1–3.4.4、§3.5、§3.6.1、§5.2 验收第 6 条）。
//
// 为什么这一层必须逐格钉住：
//   ① "17 个基态"是**闭集**：少一个 = e2e 逐态截图拍不到；多一个 = 样式表里没有它的规则，
//      卡片会停在上一态的视觉上（这种 bug 只在真窗口里看得见，Mocha/CSS lint 都不报）；
//   ② 优先级链是 9 层，最容易错的是"两条轴同时成立时谁赢"（LIVE + 版本已回收 / 生成中 +
//      快照已有 / 设计模式 + live）。这类组合在真实使用里各占几秒，人工点不出来；
//   ③ 装饰轴必须与基态**正交**：选了 3 个节点的同时还在生成，状态不能因为选中就变了；
//   ④ fail safe：脏数据（旧 schema、将来的新枚举值）必须退到 placeholder，不许抛错也不许
//      冒充 snapshot（一张空卡片看起来"有图"比报错更糟）；
//   ⑤ 动效必须有 prefers-reduced-motion 的静态替代（§3.5），且颜色只能用令牌
//      （只有 error 允许 --danger；version-gone/entry-missing 不许红）。
//
// 用法：cd desktop/app && npm run test:node-state
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import postcss from 'postcss'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const APP = join(__dirname, '..')

let pass = 0
const ok = (m) => { pass++; console.log(`  ✅ ${m}`) }
const assert = (cond, m) => { if (!cond) throw new Error(`断言失败: ${m}`); ok(m) }
const eq = (actual, expected, m) => {
  const a = JSON.stringify(actual)
  const e = JSON.stringify(expected)
  if (a !== e) throw new Error(`断言失败: ${m}\n     实际: ${a}\n     期望: ${e}`)
  ok(m)
}

const dir = mkdtempSync(join(tmpdir(), 'node-state-'))
await build({
  entryPoints: [join(APP, 'src/lib/nodeState.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const ns = require(join(dir, 'nodeState.cjs'))

const {
  RENDER_AXIS, ACTIVITY_AXIS, HEALTH_AXIS, SOCIAL_AXIS, DECORATION_AXIS,
  BASE_STATES, BASE_STATE_COUNT, DECORATION_COUNT, NODE_STATE_PRIORITY,
  resolveNodeState, nodeStateAttributes, nodeStateBusy, nodeStateAlert, nodeStateChipKey, dataState,
  nodeStateAxes, boardNodeState,
} = ns

/** 只取判定结论里我们关心的那一小块（断言失败时的差异更好读）。 */
const at = (input) => {
  const s = resolveNodeState(input)
  return { state: s.state, base: s.base, decoration: s.decoration, multi: s.multi }
}
const stateOf = (input) => resolveNodeState(input).state

// —— 每个基态的"最小可产出输入"（17 条，顺序同 BASE_STATES）——
// 这张表同时是"17 个基态都可产出"的证明：少一条，下面 [B] 就会红。
const SAMPLE_INPUTS = {
  empty: { render: 'empty' },
  placeholder: { render: 'placeholder' },
  loading: { render: 'loading' },
  snapshot: { render: 'snapshot' },
  live: { render: 'live' },
  stream: { render: 'stream' },
  generating: { render: 'snapshot', activity: 'generating' },
  editing: { render: 'live', activity: 'editing' },
  publishing: { render: 'live', activity: 'publishing' },
  complete: { render: 'snapshot', activity: 'complete' },
  stale: { render: 'snapshot', health: 'stale' },
  newer: { render: 'snapshot', health: 'newer' },
  'version-gone': { render: 'snapshot', health: 'version-gone' },
  'entry-missing': { render: 'snapshot', health: 'entry-missing' },
  offline: { render: 'snapshot', health: 'offline' },
  'read-only': { render: 'snapshot', health: 'read-only' },
  error: { render: 'live', health: 'error' },
}

console.log('\n[1] 轴与基态是文档里的那一组值（§3.4.1 / §3.4.3）')
eq(RENDER_AXIS, ['empty', 'placeholder', 'loading', 'snapshot', 'live', 'stream'], 'render 轴 6 值')
eq(ACTIVITY_AXIS, ['idle', 'generating', 'editing', 'publishing', 'complete'], 'activity 轴 5 值（含默认 idle）')
eq(HEALTH_AXIS, ['ok', 'stale', 'newer', 'version-gone', 'entry-missing', 'offline', 'read-only', 'error'], 'health 轴 8 值（含默认 ok）')
eq(SOCIAL_AXIS, ['none', 'hover', 'selected', 'focused', 'multi'], 'social 轴 5 值（multi 是修饰位）')
eq(DECORATION_AXIS, ['selected', 'hover', 'focused'], '装饰态 3 个（与 social 的 multi 区分开）')
eq(DECORATION_COUNT, 3, '契约常量 DECORATION_COUNT = 3')
eq(BASE_STATE_COUNT, 17, '契约常量 BASE_STATE_COUNT = 17')
eq(BASE_STATES.length, 17, 'BASE_STATES 恰好 17 条')
eq(new Set(BASE_STATES).size, 17, 'BASE_STATES 无重复')
{
  // 17 = render 6 + activity 4（去掉默认 idle）+ health 7（去掉默认 ok）。
  const fromRender = RENDER_AXIS.filter((v) => BASE_STATES.includes(v))
  const fromActivity = ACTIVITY_AXIS.filter((v) => v !== 'idle' && BASE_STATES.includes(v))
  const fromHealth = HEALTH_AXIS.filter((v) => v !== 'ok' && BASE_STATES.includes(v))
  eq(fromRender.length, 6, 'render 贡献 6 个基态')
  eq(fromActivity.length, 4, 'activity 贡献 4 个基态（idle 是默认值，不算）')
  eq(fromHealth.length, 7, 'health 贡献 7 个基态（ok 是默认值，不算）')
  eq(fromRender.length + fromActivity.length + fromHealth.length, 17, '6 + 4 + 7 = 17')
}
eq(NODE_STATE_PRIORITY.length, 16, '优先级链 16 条规则（complete 是叠加层，不参与裁决）')
eq(
  NODE_STATE_PRIORITY.filter((s) => !BASE_STATES.includes(s)),
  [],
  '优先级链里的每个值都是合法基态',
)
eq(
  BASE_STATES.filter((s) => s !== 'complete' && !NODE_STATE_PRIORITY.includes(s)),
  [],
  '除 complete 外每个基态都在优先级链里（否则永远产不出来）',
)

console.log('\n[2] 17 个基态逐个可产出')
eq(BASE_STATES.map((s) => dataState(SAMPLE_INPUTS[s])), [...BASE_STATES], 'dataState() 与 resolveNodeState().state 是同一张表')
for (const state of BASE_STATES) {
  const input = SAMPLE_INPUTS[state]
  assert(!!input, `${state}: 有最小输入样本`)
  eq(stateOf(input), state, `${state}: resolveNodeState → ${state}`)
  assert(BASE_STATES.includes(stateOf(input)), `${state}: 产出值在闭集内`)
}

console.log('\n[3] 优先级链：两条轴同时成立时谁赢（§3.4.2）')
// 第 1 层：error 压过一切
for (const render of RENDER_AXIS) {
  for (const activity of ACTIVITY_AXIS) {
    if (activity === 'complete') continue
    eq(stateOf({ render, activity, health: 'error' }), 'error', `error 压过 render=${render} activity=${activity}`)
  }
}
eq(stateOf({ render: 'live', activity: 'generating', health: 'error' }), 'error', 'error 压过 generating')
eq(stateOf({ render: 'live', activity: 'editing', health: 'error' }), 'error', 'error 压过 editing')
// 第 2–4 层：health 的拦截态压过 activity 与 render
for (const h of ['version-gone', 'entry-missing', 'offline']) {
  eq(stateOf({ render: 'live', health: h }), h, `${h} 压过 live`)
  eq(stateOf({ render: 'live', activity: 'generating', health: h }), h, `${h} 压过 generating`)
  eq(stateOf({ render: 'live', activity: 'editing', health: h }), h, `${h} 压过 editing`)
  eq(stateOf({ render: 'live', activity: 'publishing', health: h }), h, `${h} 压过 publishing`)
  eq(stateOf({ render: 'snapshot', health: h }), h, `${h} 压过 snapshot`)
}
eq(stateOf({ health: 'error' }), 'error', 'error 的默认渲染态也仍然是 error')
eq(stateOf({ render: 'live', health: 'version-gone' }), 'version-gone', 'version-gone 压过 live（不显示假 LIVE）')
eq(stateOf({ render: 'snapshot', health: 'entry-missing' }), 'entry-missing', 'entry-missing 压过 snapshot')
// 第 5–7 层：activity 压过 render
eq(stateOf({ render: 'live', activity: 'generating' }), 'generating', 'generating 压过 live')
eq(stateOf({ render: 'live', activity: 'editing' }), 'editing', 'editing 压过 live')
eq(stateOf({ render: 'live', activity: 'publishing' }), 'publishing', 'publishing 压过 live')
eq(stateOf({ render: 'snapshot', activity: 'generating' }), 'generating', 'generating 压过 snapshot')
eq(stateOf({ render: 'snapshot', activity: 'editing' }), 'editing', 'editing 压过 snapshot')
eq(stateOf({ render: 'snapshot', activity: 'publishing' }), 'publishing', 'publishing 压过 snapshot')
// 第 8 层：live 压过三条建议态（用户正看着真实页面）
for (const h of ['stale', 'newer', 'read-only']) {
  eq(stateOf({ render: 'live', health: h }), 'live', `live 压过建议态 ${h}`)
  eq(stateOf({ render: 'stream', health: h }), 'stream', `stream 压过建议态 ${h}`)
}
// 建议态内部：画面过期 > 有新版本 > 只读（健康轴收敛顺序）
eq(nodeStateAxes({ cover: 'stale', newerVersion: 3 }).health, 'stale', '同时 stale + newer 时留 stale（更"关于当前画面"）')
eq(nodeStateAxes({ newerVersion: 3, readOnly: true }).health, 'newer', '同时 newer + read-only 时留 newer')
eq(nodeStateAxes({ readOnly: true }).health, 'read-only', '只有只读时才是 read-only')
// 第 9 层：render 尾部
eq(stateOf({ render: 'snapshot' }), 'snapshot', '无更高优先级时 snapshot 是默认基态')
eq(stateOf({ render: 'placeholder' }), 'placeholder', 'placeholder')
eq(stateOf({ render: 'loading' }), 'loading', 'loading')
eq(stateOf({ render: 'empty' }), 'empty', 'empty')
eq(stateOf({ render: 'empty', health: 'stale' }), 'empty', 'empty 没有可建议的对象（不变成 stale）')

console.log('\n[4] complete 是叠加层，不是新的优先级（§3.4.3）')
eq(at({ render: 'snapshot', activity: 'complete' }), { state: 'complete', base: 'snapshot', decoration: 'none', multi: false }, 'snapshot + complete → 展示 complete，base 仍是 snapshot')
eq(at({ render: 'live', activity: 'complete' }), { state: 'complete', base: 'live', decoration: 'none', multi: false }, 'live + complete → complete')
eq(at({ render: 'stream', activity: 'complete' }), { state: 'complete', base: 'stream', decoration: 'none', multi: false }, 'stream + complete → complete')
eq(stateOf({ render: 'snapshot', activity: 'complete', health: 'error' }), 'error', 'complete 不许盖掉 error')
eq(stateOf({ render: 'snapshot', activity: 'complete', health: 'stale' }), 'stale', 'complete 不许盖掉建议态')
eq(stateOf({ render: 'loading', activity: 'complete' }), 'loading', '画面还没就绪时不叠 complete')

console.log('\n[5] 装饰轴与基态正交（17 × 5 组合）')
{
  const socials = ['none', 'hover', 'selected', 'focused', 'multi']
  let bad = []
  for (const state of BASE_STATES) {
    for (const social of socials) {
      const r = resolveNodeState({ ...SAMPLE_INPUTS[state], social })
      if (r.state !== state) bad.push(`${state}+${social}→${r.state}`)
    }
  }
  eq(bad, [], '17 个基态 × 5 个 social 值：基态一个都不变')
  eq(resolveNodeState({ render: 'snapshot', social: 'none' }).decoration, 'none', 'social=none → decoration 不写')
  eq(resolveNodeState({ render: 'snapshot', social: 'hover' }).decoration, 'hover', 'hover')
  eq(resolveNodeState({ render: 'snapshot', social: 'selected' }).decoration, 'selected', 'selected')
  eq(resolveNodeState({ render: 'snapshot', social: 'focused' }).decoration, 'focused', 'focused')
  eq(resolveNodeState({ render: 'snapshot', social: 'multi' }).decoration, 'selected', 'multi 是 selected 的修饰位（不是第 4 个装饰）')
  eq(resolveNodeState({ render: 'snapshot', social: 'focused' }).decoration, 'focused', 'focused 压过 selected 的视觉（同一个节点只画一个装饰）')
}

console.log('\n[6] multi 修饰位')
{
  const a = nodeStateAttributes(resolveNodeState({ render: 'snapshot', social: 'selected', multi: true }))
  eq(a['data-decoration'], 'selected', '选中 + 多选：装饰仍是 selected')
  eq(a['data-multi'], '1', '选中 + 多选：data-multi=1')
  eq(nodeStateAttributes(resolveNodeState({ render: 'snapshot', social: 'multi' }))['data-multi'], '1', 'social=multi 直接给 data-multi=1')
  eq(nodeStateAttributes(resolveNodeState({ render: 'snapshot', social: 'focused', multi: true }))['data-multi'], '1', '多选里被聚焦的卡片仍带 data-multi（它确实选中着）')
  eq(nodeStateAttributes(resolveNodeState({ render: 'snapshot', social: 'selected' }))['data-multi'], undefined, '单选不写 data-multi')
  eq(nodeStateAttributes(resolveNodeState({ render: 'snapshot', social: 'hover', multi: true }))['data-multi'], undefined, 'multi 只修饰选中，不修饰悬停')
  eq(nodeStateAttributes(resolveNodeState({ render: 'snapshot' }))['data-decoration'], undefined, 'none 不写 data-decoration')
}

console.log('\n[7] data-* 契约（§3.4.4 + 任务口径）')
{
  const r = resolveNodeState({ render: 'loading', activity: 'idle', health: 'ok', social: 'selected', multi: true })
  const a = nodeStateAttributes(r)
  eq(a['data-state'], 'loading', 'data-state = 基态')
  eq(a['data-render-mode'], 'loading', 'data-render-mode = 渲染轴原值')
  eq(a['data-activity'], 'idle', 'data-activity = 动作轴原值')
  eq(a['data-health'], 'ok', 'data-health = 健康轴原值')
  eq(a['data-decoration'], 'selected', 'data-decoration = 装饰')
  eq(a['data-multi'], '1', 'data-multi = 多选修饰')
  eq(Object.keys(a).sort(), ['data-activity', 'data-decoration', 'data-health', 'data-multi', 'data-render-mode', 'data-state'], '契约只有这 6 个键（多一个就是偷偷加了没人读的属性）')
  // live + stale：基态是 live，但 data-health 仍然如实说 stale（角标/边色靠它）。
  const liveStale = nodeStateAttributes(resolveNodeState({ render: 'live', health: 'stale' }))
  eq([liveStale['data-state'], liveStale['data-health']], ['live', 'stale'], 'live + stale：state=live、health=stale（信息不丢）')
}

console.log('\n[8] a11y 映射（§3.4.3 a11y 列）')
for (const s of BASE_STATES) {
  const busy = nodeStateBusy(resolveNodeState(SAMPLE_INPUTS[s]))
  const want = s === 'loading' || s === 'generating' || s === 'publishing'
  eq(busy, want, `${s}: aria-busy=${want}`)
}
eq(nodeStateAlert(resolveNodeState({ render: 'placeholder', health: 'error' })), true, 'error → role=alert')
eq(nodeStateAlert(resolveNodeState({ render: 'placeholder', health: 'offline' })), true, 'offline → role=alert')
eq(nodeStateAlert(resolveNodeState({ render: 'snapshot', health: 'version-gone' })), false, '版本已回收不播报成错误（不是 alert）')
{
  const chipped = BASE_STATES.filter((s) => nodeStateChipKey(s))
  eq(chipped, ['stream', 'generating', 'editing', 'publishing', 'complete', 'offline', 'read-only'], '只有"骨架/角标说不清"的 7 个基态出胶囊')
  for (const s of chipped) assert(/^bd\.state\./.test(nodeStateChipKey(s)), `${s}: 胶囊走 bd.state.* 命名空间`)
}

console.log('\n[9] 未知输入 fail safe（不抛错、不冒充 snapshot）')
{
  eq(at(), { state: 'placeholder', base: 'placeholder', decoration: 'none', multi: false }, '无入参 → placeholder')
  eq(at(null), { state: 'placeholder', base: 'placeholder', decoration: 'none', multi: false }, 'null → placeholder')
  eq(stateOf({}), 'placeholder', '空对象 → placeholder')
  for (const bad of ['bogus', 42, {}, [], true, NaN]) {
    eq(stateOf({ render: bad }), 'placeholder', `render=${String(bad)} → placeholder`)
    eq(resolveNodeState({ render: 'snapshot', activity: bad }).activity, 'idle', `activity=${String(bad)} → idle`)
    eq(resolveNodeState({ render: 'snapshot', health: bad }).health, 'ok', `health=${String(bad)} → ok`)
    eq(resolveNodeState({ render: 'snapshot', social: bad }).decoration, 'none', `social=${String(bad)} → none`)
  }
  eq(stateOf({ render: 'snapshot', health: 'PRUNED' }), 'snapshot', '大小写不匹配也不算健康问题（fail safe 到正常画面）')
  // 全组合穷举：6 × 5 × 8 = 240 种轴组合，产物必须永远在闭集内。
  const bad = []
  for (const render of RENDER_AXIS) {
    for (const activity of ACTIVITY_AXIS) {
      for (const health of HEALTH_AXIS) {
        const s = resolveNodeState({ render, activity, health })
        if (!BASE_STATES.includes(s.state) || !BASE_STATES.includes(s.base)) bad.push(`${render}/${activity}/${health}→${s.state}`)
      }
    }
  }
  eq(bad, [], '240 种轴组合全部落在 17 个基态的闭集内')
}

console.log('\n[10] 当前数据源 → 轴（store 事实映射）')
{
  eq(boardNodeState({}).state, 'snapshot', '默认：有引用、健康、无快照错误 → snapshot')
  eq(boardNodeState({ version: 'pruned' }).state, 'version-gone', 'health.version=pruned → version-gone')
  eq(boardNodeState({ entry: 'missing' }).state, 'entry-missing', 'health.entry=missing → entry-missing')
  eq(boardNodeState({ cover: 'stale' }).state, 'stale', 'health.cover=stale → stale')
  eq(boardNodeState({ newerVersion: 0 }).state, 'snapshot', 'newerVersion=0 不算有新版本')
  eq(boardNodeState({ newerVersion: 3 }).state, 'newer', 'newerVersion>0 → newer')
  eq(boardNodeState({ version: 'pruned', snapshot: 'fail' }).state, 'version-gone', '版本已回收 + 快照失败 → version-gone（不是 error：修复动作完全不同）')
  eq(boardNodeState({ entry: 'missing', snapshot: 'fail' }).state, 'entry-missing', '入口失效 + 快照失败 → entry-missing')
  eq(boardNodeState({ offline: true, snapshot: 'fail' }).state, 'offline', '离线 + 快照失败 → offline')
  eq(boardNodeState({ liveState: 'crashed' }).state, 'error', 'live crashed → error')
  eq(boardNodeState({ liveState: 'pruned' }).state, 'version-gone', 'live pruned → version-gone')
  eq(boardNodeState({ liveState: 'stale' }).state, 'stale', 'live stale → stale')
  for (const s of ['ready', 'live', 'editing', 'publishing']) {
    eq(boardNodeState({ liveState: s }).state, s === 'editing' || s === 'publishing' ? s : 'live', `live=${s} → ${s === 'editing' || s === 'publishing' ? s : 'live'}`)
  }
  eq(boardNodeState({ liveState: 'mounting' }).state, 'snapshot', 'live mounting 还不算 live（视图没上屏）')
  eq(boardNodeState({ canvasLiveState: 'live' }).state, 'live', '画布 live 会话 live → live')
  eq(boardNodeState({ canvasDesignState: 'enabling' }).state, 'editing', '设计会话 enabling → editing')
  eq(boardNodeState({ canvasDesignState: 'enabled' }).state, 'editing', '设计会话 enabled → editing')
  eq(boardNodeState({ canvasDesignState: 'reloading' }).state, 'publishing', '设计会话 reloading → publishing')
  eq(boardNodeState({ canvasDesignState: 'blocked' }).state, 'read-only', '设计会话 blocked → read-only（§3.4.3）')
  eq(boardNodeState({ snapshot: 'ok' }).state, 'snapshot', '快照 ok → snapshot')
  eq(boardNodeState({ snapshot: 'loading' }).state, 'loading', '快照 pending → loading')
  eq(boardNodeState({ snapshot: 'none' }).state, 'loading', '快照还没请求 → loading')
  eq(boardNodeState({ snapshot: 'fail', hasFallback: true }).state, 'placeholder', '快照失败但有兜底封面 → placeholder（不套红框）')
  eq(boardNodeState({ snapshot: 'fail', hasFallback: false }).state, 'error', '快照失败且没有兜底封面 → error')
  eq(boardNodeState({ snapshot: 'fail' }).state, 'error', '快照失败且没说明有没有兜底 → 按 error 处理（宁可报错也不静默）')
  eq(boardNodeState({ hasReference: false }).state, 'empty', '没有引用 → empty')
  eq(boardNodeState({ generating: true }).state, 'generating', 'P2 生成意图 → generating')
  eq(boardNodeState({ complete: true }).state, 'complete', '一次性已更新 → complete')
  eq(boardNodeState({ stream: true }).state, 'stream', 'P2 帧流 → stream')
  eq(boardNodeState({ offline: true }).state, 'offline', '离线事实 → offline')
  eq(boardNodeState({ readOnly: true }).state, 'read-only', '只读事实 → read-only')
  eq(boardNodeState({ error: true }).state, 'error', '显式错误 → error')
  // 组合：画布 live + 设计开启 + 快照仍在 → editing（设计压过 live）
  eq(boardNodeState({ canvasLiveState: 'live', canvasDesignState: 'enabled', snapshot: 'ok' }).state, 'editing', '画布 live + 设计开启 → editing')
  // 装饰由事实推出
  eq(boardNodeState({ selected: true, hover: true }).decoration, 'selected', 'selected 压过 hover')
  eq(boardNodeState({ selected: true, focused: true }).decoration, 'focused', 'focused 压过 selected')
  eq(boardNodeState({ selected: true, multi: true }).multi, true, '多选是 selected 的修饰位')
  eq(nodeStateAxes({ hover: true }).social, 'hover', '只有悬停 → social=hover')
  eq(nodeStateAxes({}).social, 'none', '什么都没有 → social=none')
}

// —— 静态接线与样式 ——

const view = readFileSync(join(APP, 'src/components/board/ArtifactNodeView.tsx'), 'utf8')
const css = readFileSync(join(APP, 'src/components/board/board.css'), 'utf8')
const i18n = readFileSync(join(APP, 'src/i18n.ts'), 'utf8')

console.log('\n[11] 组件接线（属性只有一处拼，旧属性一个不少）')
{
  assert(view.includes('{...nodeStateAttributes(nodeState)}'), '根节点展开 nodeStateAttributes（属性名不散落）')
  assert(/aria-busy=\{[^}]*nodeStateBusy\(nodeState\)/.test(view), 'aria-busy 接上 nodeStateBusy')
  assert(/\{\.\.\.\(liveActive \|\| selected \? \{ 'aria-current': true as const \} : \{\}\)\}/.test(view), 'aria-current 跟真实选中/live（group 上不用 aria-selected）')
  assert(view.includes('data-board-node-state-chip'), '状态胶囊有 e2e 钩子')
  for (const legacy of [
    'data-board-node-health', 'data-board-node-snapshot', 'data-canvas-live', 'data-canvas-live-reason',
    'data-live-state', 'data-board-node-size', 'data-board-node-fit', 'is-selected', 'has-health', 'is-pruned',
  ]) {
    assert(view.includes(legacy), `旧契约仍在：${legacy}`)
  }
  assert(view.includes('onPointerEnter') && view.includes('onPointerLeave'), 'hover 由 enter/leave 判定（拖动中不抖）')
  assert(view.includes("matches?.(':focus-visible')"), 'focused 只认键盘可见焦点（与 :focus-visible 同判据）')
}

console.log('\n[12] 样式表（静态覆盖 + 令牌纪律 + reduced-motion）')
{
  const BEGIN = '/* P0-F1 state-axis begin */'
  const END = '/* P0-F1 state-axis end */'
  const i0 = css.indexOf(BEGIN)
  const i1 = css.indexOf(END)
  assert(i0 >= 0 && i1 > i0, '状态轴样式块有起止标记（测试才能只测这一块）')
  const block = css.slice(i0, i1)
  const root = postcss.parse(block)

  // ① 17 个基态各有选择器
  const selectors = []
  root.walkRules((r) => selectors.push(r.selector.replace(/\s+/g, ' ')))
  const joined = selectors.join('\n')
  for (const s of BASE_STATES) {
    assert(joined.includes(`.board-node[data-state="${s}"]`), `17 个基态各有规则：${s}`)
  }
  // ② 3 个装饰 + multi 修饰位
  for (const d of DECORATION_AXIS) {
    assert(joined.includes(`.board-node[data-decoration="${d}"]`), `装饰态有规则：${d}`)
  }
  assert(joined.includes('.board-node[data-decoration="selected"][data-multi="1"]'), 'data-multi 有独立的视觉（不是只写属性）')

  // ③ 令牌纪律：本块不许出现硬编码颜色
  const literals = block.match(/#[0-9a-fA-F]{3,8}\b|\brgba?\(|\bhsla?\(/g) || []
  eq(literals, [], '状态块里没有硬编码色值（只用 var(--…) + color-mix）')
  // ④ 只有 error 允许 --danger；version-gone / entry-missing 必须中性
  const ruleOf = (sel) => {
    const r = root.nodes.find((n) => n.type === 'rule' && n.selector.replace(/\s+/g, ' ').startsWith(sel))
    return r ? r.toString() : ''
  }
  assert(ruleOf('.board-node[data-state="error"]').includes('var(--danger)'), 'error 用 --danger')
  for (const s of ['version-gone', 'entry-missing', 'stale', 'newer', 'offline', 'read-only']) {
    const body = ruleOf(`.board-node[data-state="${s}"]`)
    assert(!body.includes('--danger'), `${s} 不许用 --danger（不是"出错了"）`)
  }
  // ⑤ reduced-motion：本块里的每条动画都有静态替代
  const animated = new Set()
  const reduced = new Set()
  root.walkRules((r) => {
    let p = r.parent
    let inReduced = false
    while (p) {
      if (p.type === 'atrule' && /prefers-reduced-motion/.test(p.params)) inReduced = true
      p = p.parent
    }
    const hasAnim = r.nodes.some((d) => d.type === 'decl' && d.prop === 'animation' && d.value !== 'none')
    for (const sel of r.selectors) {
      const s = sel.replace(/\s+/g, ' ').trim()
      if (inReduced) reduced.add(s)
      else if (hasAnim) animated.add(s)
    }
  })
  assert(animated.size >= 3, `状态块里至少有 3 条动画（实际 ${animated.size}）`)
  const missing = [...animated].filter((s) => !reduced.has(s))
  eq(missing, [], '每条状态动画在 prefers-reduced-motion 下都有静态替代')
  for (const s of ['generating', 'loading', 'publishing', 'complete']) {
    assert([...animated].some((sel) => sel.includes(`data-state="${s}"`)), `${s} 的动效已声明`)
  }

  // ⑥ 整份 board.css 的硬约束（P0 验收：快照永远 contain，不裁切）
  const all = postcss.parse(css)
  const shot = all.nodes.find((n) => n.type === 'rule' && n.selector.trim() === '.board-node-shot img')
  assert(!!shot, '.board-node-shot img 规则仍在')
  assert(shot.toString().includes('object-fit: contain'), '快照仍然是 object-fit: contain（不裁切/不拉伸）')
}

console.log('\n[13] i18n：胶囊文案中英成对')
for (const s of ['generating', 'editing', 'publishing', 'complete', 'offline', 'readOnly', 'stream']) {
  const key = `'bd.state.${s}'`
  const hits = i18n.split(key).length - 1
  eq(hits, 2, `bd.state.${s} 中英各一条（实际 ${hits}）`)
}

console.log(`\n全部通过（${pass} 项）`)
