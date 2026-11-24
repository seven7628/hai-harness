#!/usr/bin/env node
// P1-B 渲染会话 / 决策层的验收（计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md
// §3.1.4–3.1.5 / §4.3.3 / §4.4.3 / §4.5.2 / §4.5.3，不变量 I1/I3/I5/I8/I11/I15）。
//
// 为什么单独钉这几组（每一组都对应一类"在真窗口里很贵、在 Node 里很便宜"的 bug）：
//   ① displayScale 的区间端点：0.85/1.15 差一个 ulp 就是"该 live 的时候是快照"，而这种
//      差异只在某个具体帧宽 × 画布缩放下出现，靠手拖永远碰不到；
//   ② 面积 120×120 的判据：按乘积算会把 1000×100 的细条判成"够大"，于是发一次注定
//      没人能看清的整页截图；
//   ③ 遮挡：贴着边 / 零面积 / 量不出来 三种"边界"必须分别有确定结论（I8 只允许失败在
//      隐藏这一侧，但"零面积"是确定的不遮挡，混起来会让恢复永远卡住）；
//   ④ dpr 三档：跨档 = 换缓存条目，判错的表现是"放大后还是糊的"或者"缩略图请求了 3 倍图"；
//   ⑤ 转移矩阵：9 态 × 18 事件逐格断言（表就是规格，改一格就要有人签字）；
//   ⑥ epoch：迟到回包必须原样丢弃，否则"回到快照之后徽标又亮 LIVE"；
//   ⑦ I11：进 degraded/crashed 必须有 error.code（遮挡除外 —— 它不是失败）。
//
// 用法：cd desktop/app && npm run test:render-session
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
const eq = (actual, expected, m) => {
  const a = JSON.stringify(actual)
  const e = JSON.stringify(expected)
  if (a !== e) throw new Error(`断言失败: ${m}\n     实际: ${a}\n     期望: ${e}`)
  ok(m)
}

// esbuild 打包真实模块 → CJS → require（与 scripts/test-board.mjs 同一套习惯）。
// renderSession.ts 只 import board.ts / whiteboard.ts 两个纯模块，所以能直接在 Node 跑。
const dir = mkdtempSync(join(tmpdir(), 'render-session-'))
await build({
  entryPoints: [join(__dirname, '../src/lib/renderSession.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const rs = require(join(dir, 'renderSession.cjs'))

const {
  LIVE_SCALE_MIN, LIVE_SCALE_MAX, MIN_LIVE_NODE_SIDE, SNAPSHOT_DPRS,
  DPR_LOW_SCALE_MAX, DPR_MID_SCALE_MAX,
  hotSwitchDelayMs, selectionMovementThresholdPx, occluderRestoreDelayMs,
  displayScale, inLiveScaleBand, chooseSnapshotDpr, renderGeometryOf,
  rectsIntersect, shouldHideLive,
  renderKeyOf, snapshotViewportForScale, zoomToFitScale,
  initialRenderSession, nextRenderState, stepRenderSession, isStaleEpoch,
  liveEligibilityOf, decideRender, liveConflicts,
  isSelectionTap, tapIntentOf,
} = rs

// —— 共用夹具 ——

const VIEWPORT = { w: 400, h: 300, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 }
const keyParts = (over = {}) => ({
  artifactId: 'art_1', version: 3, entry: 'index.html', viewport: VIEWPORT, scheme: 'dark', ...over,
})
/** 默认：目标、s=1（frame 400 × k 1 / viewport 400）、400×400 屏幕矩形、无浮层。 */
const input = (over = {}) => ({
  target: true,
  frame: { w: 400, h: 400 },
  canvasK: 1,
  key: keyParts(),
  origin: { x: 0, y: 0 },
  occluders: [],
  ...over,
})
const session = (state, over = {}) => ({ state, epoch: 1, ...over })

// ——————————————————————————————————————————————
// 1. 显示比例：公式、宽度规则、端点
// ——————————————————————————————————————————————
function scaleCases() {
  console.log('\n1. displayScale（宽度规则 s = frame.w × k / viewport.w）')
  eq(displayScale({ w: 400 }, 1, { w: 400 }), 1, '100%：frame 400 / viewport 400 / k1')
  eq(displayScale({ w: 200 }, 2, { w: 400 }), 1, '200% 缩放下 frame 200 也是 s=1（k 与 frame 可互换）')
  eq(displayScale({ w: 340 }, 1, { w: 400 }), 0.85, '下端点：340/400 = 0.85')
  eq(displayScale({ w: 460 }, 1, { w: 400 }), 1.15, '上端点：460/400 = 1.15')

  // 高度规则（frame.h × k / viewport.h）在同一 frame 上给出**不同**答案 —— 这正是不能用它的原因。
  const frame = { w: 340, h: 100 }
  const byWidth = displayScale(frame, 1, VIEWPORT)
  const byHeight = (frame.h * 1) / VIEWPORT.h
  assert(byWidth !== byHeight, `宽度规则与高度规则在 letterbox 上必须不同（宽 ${byWidth.toFixed(4)} vs 高 ${byHeight.toFixed(4)}）`)
  assert(byWidth === 0.85 && byHeight < 0.34, '同一帧：宽度判"可 live"，高度判"太小"—— 说明为什么选宽度规则')

  // 非法输入一律 0（fail closed：0 不在任何区间里，永远不进 live）
  eq(displayScale({ w: 400 }, 0, { w: 400 }), 0, 'k=0 → 0')
  eq(displayScale({ w: 400 }, 1, null), 0, 'viewport 缺失 → 0')
  eq(displayScale({ w: 400 }, 1, { w: 0 }), 0, 'viewport.w=0 → 0')
  eq(displayScale(null, 1, { w: 400 }), 0, 'frame 缺失 → 0')
  eq(displayScale({ w: 400 }, NaN, { w: 400 }), 0, 'k=NaN → 0')
  eq(displayScale({ w: 400 }, -1, { w: 400 }), 0, 'k<0 → 0')

  console.log('\n   区间边界表（viewport.w=400, k=1）')
  console.log('   ┌────────────┬──────────┬──────────┬──────────┐')
  console.log('   │ frame.w    │    s     │  live?   │ 模式     │')
  console.log('   ├────────────┼──────────┼──────────┼──────────┤')
  const rows = [
    [339.96, 0.8499], [340, 0.85], [400, 1], [460, 1.15], [460.04, 1.1501], [200, 0.5],
  ]
  // 模式列用 ready 会话（= 快照已就绪、只差挂载），否则全是 snapshot-pending，看不出差别。
  for (const [fw, s] of rows) {
    const v = displayScale({ w: fw }, 1, { w: 400 })
    const d = decideRender(input({ frame: { w: fw, h: 400 }, session: session('ready') }))
    console.log(`   │ ${String(fw).padEnd(10)} │ ${v.toFixed(4).padEnd(8)} │ ${String(inLiveScaleBand(v)).padEnd(8)} │ ${d.mode.padEnd(8)} │`)
  }
  console.log('   └────────────┴──────────┴──────────┴──────────┘')

  assert(inLiveScaleBand(0.8499) === false, 's=0.8499 不在区间（下端开）')
  assert(inLiveScaleBand(LIVE_SCALE_MIN) === true, `s=${LIVE_SCALE_MIN} 在区间（含端点）`)
  assert(inLiveScaleBand(1) === true, 's=1 在区间')
  assert(inLiveScaleBand(LIVE_SCALE_MAX) === true, `s=${LIVE_SCALE_MAX} 在区间（含端点）`)
  assert(inLiveScaleBand(1.1501) === false, 's=1.1501 不在区间（上端开）')
  assert(inLiveScaleBand(0) === false && inLiveScaleBand(NaN) === false, 's=0 / NaN 一律不在区间')
  const ready = session('ready')
  eq(decideRender(input({ frame: { w: 340, h: 400 }, session: ready })).mode, 'mounting', 's=0.85 的边界上给 mounting')
  eq(decideRender(input({ frame: { w: 339.96, h: 400 }, session: ready })).mode, 'snapshot', 's=0.8499 给 snapshot')
  eq(decideRender(input({ frame: { w: 460, h: 400 }, session: ready })).mode, 'mounting', 's=1.15 的边界上给 mounting')
  eq(decideRender(input({ frame: { w: 460.04, h: 400 }, session: ready })).mode, 'snapshot', 's=1.1501 给 snapshot')
}

// ——————————————————————————————————————————————
// 2. dpr 三档
// ——————————————————————————————————————————————
function dprCases() {
  console.log('\n2. chooseSnapshotDpr（<0.35→1；0.35..<1.2→2；≥1.2→3）')
  const table = [
    [0.1, 1], [0.3499999, 1], [0.35, 2], [0.5, 2], [1, 2], [1.1999999, 2], [1.2, 3], [2, 3], [50, 3],
    [0, 1], [-1, 1], [NaN, 1], [Infinity, 1],
  ]
  console.log('   ┌──────────────┬─────┐')
  console.log('   │    s         │ dpr │')
  console.log('   ├──────────────┼─────┤')
  for (const [s] of table) {
    console.log(`   │ ${String(s).padEnd(12)} │  ${chooseSnapshotDpr(s)}  │`)
  }
  console.log('   └──────────────┴─────┘')
  for (const [s, want] of table) {
    eq(chooseSnapshotDpr(s), want, `chooseSnapshotDpr(${s}) = ${want}`)
  }
  eq(SNAPSHOT_DPRS, [1, 2, 3], '只有 1/2/3 三档（不做连续 DPR）')
  eq(DPR_LOW_SCALE_MAX, 0.35, '低档阈值 0.35')
  eq(DPR_MID_SCALE_MAX, 1.2, '中档阈值 1.2')
  for (const s of [0.2, 0.4, 1, 1.5, 4]) {
    assert(chooseSnapshotDpr(s) <= 3, `dpr 被 plan 的上限 3 封顶（s=${s}）`)
  }
}

// ——————————————————————————————————————————————
// 3. 面积 120×120 与 placeholder
// ——————————————————————————————————————————————
function areaCases() {
  console.log('\n3. 节点面积（屏幕 px，宽高**各自** ≥120）')
  const g = (w, h, k = 1) => renderGeometryOf({ frame: { w, h }, canvasK: k, viewport: VIEWPORT })
  assert(g(120, 120).tooSmall === false, '120×120 不算太小（含端点）')
  assert(g(120, 119.9).tooSmall === true, '120×119.9 算太小')
  assert(g(119.9, 120).tooSmall === true, '119.9×120 算太小')
  assert(g(1000, 100).tooSmall === true, '1000×100 算太小（乘积够大也不行：点不准、读不出）')
  assert(g(120, 120, 0.5).tooSmall === true, 'frame 240×240 在 k=0.5 下显示 120×120 → 恰好不小')
  assert(g(240, 240, 0.4999).tooSmall === true, 'k=0.4999 时显示 119.98 → 太小')
  eq(decideRender(input({ frame: { w: 119, h: 400 } })).mode, 'placeholder', '太小 → placeholder（不请求快照）')
  eq(decideRender(input({ frame: { w: 119, h: 400 } })).reason, 'node-too-small', 'placeholder 的原因可读')
  eq(decideRender(input({ frame: { w: 119, h: 400 } })).liveAlive, false, 'placeholder 不挂视图')
  eq(decideRender(input({ frame: { w: 1000, h: 100 } })).mode, 'placeholder', '细条也是 placeholder')
  assert(decideRender(input({ frame: { w: 400, h: 400 }, key: keyParts({ version: 0 }) })).mode !== 'placeholder',
    '面积够但版本为 0：不归 placeholder 管（版本另有结论）')
}

// ——————————————————————————————————————————————
// 4. 遮挡（I8）
// ——————————————————————————————————————————————
function occlusionCases() {
  console.log('\n4. shouldHideLive / rectsIntersect（I8：任一相交即隐藏）')
  const node = { x: 100, y: 100, w: 300, h: 200 }
  const table = [
    [null, false, '没有浮层'],
    [[], false, '空列表'],
    [[{ x: 0, y: 0, w: 50, h: 50 }], false, '远处的浮层'],
    [[{ x: 400, y: 100, w: 10, h: 10 }], false, '贴右缘（x+w == 节点 x）：不算相交'],
    [[{ x: 399, y: 100, w: 10, h: 10 }], true, '压进右缘 1px'],
    [[{ x: 100, y: 300, w: 10, h: 10 }], false, '贴下缘（y+h == 节点下缘）：不算相交'],
    [[{ x: 100, y: 299, w: 10, h: 10 }], true, '压进下缘 1px'],
    [[{ x: 0, y: 0, w: 1000, h: 1000 }], true, '完全包住节点'],
    [[{ x: 100, y: 100, w: 1, h: 1 }], true, '左上角 1×1 也算（盖住一角就露出错位）'],
    [[null], true, '浮层开着但量不出矩形 → 保守按遮挡'],
    [[undefined], true, 'undefined 同上'],
    [[{ x: NaN, y: 0, w: 10, h: 10 }], true, '坐标 NaN → 保守按遮挡'],
    [[{ x: 0, y: 0, w: 0, h: 50 }], false, '量出来是零面积 → 确定不遮挡'],
    [[{ x: 0, y: 0, w: 10, h: 10 }, { x: 200, y: 150, w: 5, h: 5 }], true, '列表里任意一个相交即可'],
  ]
  console.log('   ┌──────────────────────────────────────────────┬────────┐')
  console.log('   │ 浮层                                         │ 隐藏?  │')
  console.log('   ├──────────────────────────────────────────────┼────────┤')
  for (const [overlays, , name] of table) {
    console.log(`   │ ${name.padEnd(44)} │ ${String(shouldHideLive(node, overlays)).padEnd(6)} │`)
  }
  console.log('   └──────────────────────────────────────────────┴────────┘')
  for (const [overlays, want, name] of table) {
    eq(shouldHideLive(node, overlays), want, `遮挡：${name}`)
  }

  assert(rectsIntersect({ x: 0, y: 0, w: 10, h: 10 }, { x: 10, y: 0, w: 10, h: 10 }) === false, 'rectsIntersect 半边开区间：贴边不算')
  assert(rectsIntersect({ x: 0, y: 0, w: 10, h: 10 }, { x: 9, y: 0, w: 10, h: 10 }) === true, 'rectsIntersect 重叠 1px 算')
  assert(rectsIntersect({ x: 0, y: 0, w: 0, h: 10 }, { x: 0, y: 0, w: 10, h: 10 }) === false, 'rectsIntersect 零面积矩形不算')
  eq(shouldHideLive({ x: 0, y: 0, w: 0, h: 0 }, [null]), false, '没有可隐藏的矩形时，未决浮层不该判隐藏')

  // 决策层：遮挡 = 隐藏（不是缩小/移动），视图保活
  const occluded = decideRender(input({
    origin: { x: 0, y: 0 },
    occluders: [{ x: 10, y: 10, w: 50, h: 50 }],
    session: session('live'),
  }))
  eq(occluded.mode, 'degraded', '遮挡时即使会话还写着 live 也只报 degraded')
  eq(occluded.reason, 'occluded', '原因是 occluded（可以落成「被浮层挡住」的角标）')
  eq(occluded.liveVisible, false, '遮挡 → 视图不可见（I8：不是缩小、不是移动）')
  eq(occluded.liveAlive, true, '遮挡 → 视图保活（关掉浮层 120ms 内原地恢复）')
  eq(decideRender(input({ pendingOverlay: true, session: session('live') })).mode, 'degraded', '未决浮层同样降级')
  eq(decideRender(input({ pendingOverlay: true })).reason, 'pending-overlay', '未决浮层的原因可读')
  eq(decideRender(input({ pendingOverlay: true, session: session('live') })).liveAlive, true, '未决浮层 + 已有视图 → 保活')
  eq(decideRender(input({ pendingOverlay: true })).liveAlive, false, '未决浮层但没有视图 → 不为此新建视图')
  eq(decideRender(input({ occluders: [{ x: 0, y: 0, w: 10, h: 10 }] })).liveAlive, false,
    '本来就没挂视图时，遮挡不产生"保活"（不该为隐藏而先建一个渲染进程）')
  eq(decideRender(input({ occluders: [{ x: 0, y: 0, w: 10, h: 10 }], session: session('ready') })).liveAlive, false,
    '遮挡 + ready（还没挂）→ 不保活')
  eq(decideRender(input({ occluders: [{ x: 0, y: 0, w: 10, h: 10 }], session: session('mounting') })).liveAlive, true,
    '遮挡 + mounting（已经在建）→ 保活并隐藏，不销毁重来')
}

// ——————————————————————————————————————————————
// 5. RenderKey（I3 / I5：复用 snapshotKeyFor，不复制键格式）
// ——————————————————————————————————————————————
function keyCases() {
  console.log('\n5. RenderKey（复用 board.snapshotKeyFor）')
  const k1 = renderKeyOf(keyParts())
  eq(k1, renderKeyOf(keyParts()), '同输入 → 逐字节相同的键')
  assert(k1.includes('art_1') && k1.includes('|3|') && k1.includes('index.html'), `键里带 artifact/版本/入口：${k1}`)
  assert(renderKeyOf(keyParts({ version: 0 })) === '', 'version=0（follow latest 未解析）→ 空键（不发请求）')
  assert(renderKeyOf(keyParts({ version: 4 })) !== k1, '版本变 → 键变（I3）')
  assert(renderKeyOf(keyParts({ entry: 'about.html' })) !== k1, '入口变 → 键变')
  assert(renderKeyOf(keyParts({ viewport: { ...VIEWPORT, w: 393 } })) !== k1, 'viewport.w 变 → 键变（I5）')
  assert(renderKeyOf(keyParts({ viewport: { ...VIEWPORT, dpr: 2 } })) !== k1, 'viewport.dpr 变 → 键变（跨档换缓存）')
  assert(renderKeyOf(keyParts({ viewport: { ...VIEWPORT, fit: 'fill' } })) === k1, 'fit 不进键（纯 CSS 取景，不该重截）')
  assert(renderKeyOf(keyParts({ viewport: { ...VIEWPORT, capture: 'viewport' } })) !== k1, 'capture 进键')
  assert(renderKeyOf(keyParts({ scheme: 'light' })) !== k1, 'scheme 变 → 键变')
  assert(renderKeyOf(keyParts({ viewport: null })) === '', 'viewport 缺失 → 空键')
  eq(k1.split('|')[1], '3', '版本槽位是解析后的版本（3），不是 follow latest 的 0')

  // frame 不进键：同一节点从 400 拉到 500，键必须一模一样（I5）
  const a = decideRender(input({ frame: { w: 400, h: 400 } }))
  const b = decideRender(input({ frame: { w: 500, h: 500 }, canvasK: 0.8 }))
  eq(a.key, b.key, 'frame / k 变化不改键（只改显示）')
  eq(a.displayScale, b.displayScale, 'frame 400×k1 与 frame 500×k0.8 的 s 相同')

  const vp = { w: 393, h: 852, dpr: 2, fit: 'fill', capture: 'viewport', scrollY: 33 }
  eq(snapshotViewportForScale(vp, 1.3), { w: 393, h: 852, dpr: 3, fit: 'fill', capture: 'full', scrollY: 33 },
    'snapshotViewportForScale：capture 归 full + dpr 按显示档位（3）')
  eq(snapshotViewportForScale(vp, 0.5).dpr, 2, 'snapshotViewportForScale：s=0.5 → dpr 2')
  eq(snapshotViewportForScale(vp, 0.2).dpr, 1, 'snapshotViewportForScale：缩略图档 → dpr 1')
  eq(vp.dpr, 2, 'snapshotViewportForScale 不修改入参')
}

// ——————————————————————————————————————————————
// 6. 决策矩阵：六条 live 条件 + 会话状态
// ——————————————————————————————————————————————
function decisionCases() {
  console.log('\n6. decideRender：六条 live 条件 + 会话状态')
  /** 断言 mode/reason/visible/alive 四元组，少写一行就少一次"只测了 mode"。 */
  const four = (inp, mode, reason, visible, alive, name) => {
    const d = decideRender(inp)
    eq([d.mode, d.reason, d.liveVisible, d.liveAlive], [mode, reason, visible, alive], name)
    return d
  }

  four(input(), 'snapshot', 'snapshot-pending', false, false, '条件全满足但没有会话 → 等图（表也不允许 idle 直接 MOUNT）')
  four(input({ session: session('capturing') }), 'snapshot', 'snapshot-pending', false, false,
    'capturing + 条件满足 → 先把图拿到再挂（I15：视图底下不许空白）')
  four(input({ session: session('ready') }), 'mounting', 'mounting', false, true, 'ready + 条件满足 → mounting（如今该挂）')
  four(input({ session: session('mounting') }), 'mounting', 'mounting', false, true, 'mounting → mounting')
  four(input({ session: session('live') }), 'live', 'live', true, true, 'live → live（唯一 liveVisible=true 的分支）')
  four(input({ target: false }), 'snapshot', 'not-target', false, false, '非目标 → 快照（不是降级）')
  four(input({ target: false, session: session('live') }), 'snapshot', 'not-target', false, false,
    '非目标但会话还写着 live → 只报快照、liveAlive=false（I1：切节点必须先释放）')
  four(input({ frame: { w: 200, h: 400 } }), 'snapshot', 'scale-out', false, false, 's=0.5 → 快照 + 档位角标')
  four(input({ frame: { w: 200, h: 400 }, session: session('live') }), 'snapshot', 'scale-out', false, false,
    '档位出区间时即使会话是 live 也只报快照（不信任滞后的会话）')
  four(input({ frame: { w: 100, h: 400 } }), 'placeholder', 'node-too-small', false, false, '太小 → placeholder')
  four(input({ key: keyParts({ version: 0 }) }), 'degraded', 'version-unresolved', false, false,
    'follow latest 未解析 → degraded（I3：不许拿 v0 去请求）')
  four(input({ key: keyParts({ viewport: null }) }), 'snapshot', 'viewport-unknown', false, false,
    'viewport 缺失 → 算不出 s，按快照处理且不挂视图')
  four(input({ session: session('crashed', { reason: 'process-gone', epoch: 3 }) }), 'degraded', 'process-gone', false, false,
    'crashed → degraded（不能因为条件满足就报 live）')
  four(input({ session: session('degraded', { reason: 'mount-failed' }) }), 'degraded', 'mount-failed', false, false,
    'degraded(mount-failed) → degraded，视图不保活')
  four(input({ session: session('degraded', { reason: 'occluded' }) }), 'degraded', 'occluded', false, true,
    'degraded(occluded) 且此刻无浮层：会话优先，等 UNOCCLUDED（不自动自愈）')
  four(input({ session: session('degraded', {}) }), 'degraded', 'mount-failed', false, false,
    'degraded 没写成因 → 兜底 mount-failed（绝不留在"加载中"，I11）')
  four(input({ session: session('closed') }), 'snapshot', 'session-closed', false, false, 'closed → 只剩快照')
  four(input({ session: session('live', { key: 'art_1|2|index.html|400|300|1|full|0|dark' }) }), 'degraded', 'stale-key', false, true,
    '会话挂的是旧 key（版本被 rebase）→ degraded + 保活等重挂，不报 live')

  // 多个条件同时不满足时的判定次序：尺寸 > 版本 > 视口 > 档位 > 未决浮层 > 遮挡
  eq(decideRender(input({ frame: { w: 100, h: 100 }, occluders: [null] })).reason, 'node-too-small', '次序：尺寸先于遮挡')
  eq(decideRender(input({ key: keyParts({ version: 0 }), frame: { w: 100, h: 100 } })).reason, 'node-too-small', '次序：尺寸先于版本')
  eq(decideRender(input({ key: keyParts({ version: 0 }), frame: { w: 200, h: 400 } })).reason, 'version-unresolved', '次序：版本先于档位')
  eq(decideRender(input({ frame: { w: 200, h: 400 }, occluders: [null] })).reason, 'scale-out', '次序：档位先于遮挡')
  eq(decideRender(input({ pendingOverlay: true, occluders: [null] })).reason, 'pending-overlay', '次序：未决浮层先于遮挡')

  // 决策里没有任何缩放字段（⌘0 是独立命令）
  eq(Object.keys(decideRender(input())).sort(),
    ['displayScale', 'key', 'liveAlive', 'liveVisible', 'mode', 'reason', 'snapshotDpr', 'state'],
    'decideRender 的返回没有 k / viewport / zoom 字段（决策永不改用户的缩放）')

  // liveEligibilityOf：只回答"能不能"，不看 target
  eq(liveEligibilityOf(input({ target: false })).ok, true, 'liveEligibilityOf 不看 target（资格≠被选中）')
  eq(liveEligibilityOf(input({ target: false })).reason, 'live', '资格满足时 reason=live')
  eq(liveEligibilityOf(input({ frame: { w: 200, h: 400 } })), {
    ok: false, reason: 'scale-out', displayScale: 0.5, snapshotDpr: 2, tooSmall: false, occluded: false,
  }, 'liveEligibilityOf 给出第一个不满足的条件 + 几何结论')
  eq(liveEligibilityOf(input({ occluders: [{ x: 0, y: 0, w: 10, h: 10 }] })).occluded, true, 'liveEligibilityOf 带遮挡结论')
  assert(decideRender(input()).snapshotDpr >= 1 && decideRender(input()).snapshotDpr <= 3, '决策带 dpr 结论（1..3）')

  // I1：一块板最多一个 live
  const three = [
    { nodeId: 'n1', mode: 'live' }, { nodeId: 'n2', mode: 'snapshot' }, { nodeId: 'n3', mode: 'mounting' },
  ]
  eq(liveConflicts(three), [], 'I1：只有一个 live → 合规')
  eq(liveConflicts([...three, { nodeId: 'n4', mode: 'live' }, { nodeId: 'n5', mode: 'live' }]), ['n4', 'n5'],
    'I1：第二个及以后的 live 都被点出来')
  eq(liveConflicts([]), [], 'I1：空板合规')
}

// ——————————————————————————————————————————————
// 7. 转移矩阵：9 态 × 18 事件逐格断言
// ——————————————————————————————————————————————
const EVENTS = [
  'MEASURE', 'MEASURED', 'UNRESOLVED', 'CAPTURED', 'CAPTURE_FAILED', 'KEY_CHANGED',
  'MOUNT', 'DOC_COMMITTED', 'MOUNT_FAILED', 'PROCESS_GONE',
  'SCALE_OUT', 'OCCLUDED', 'UNOCCLUDED', 'DESELECT', 'TOO_SMALL', 'LEAVE_VIEWPORT', 'RETRY', 'CLOSE',
]
const STATES = ['idle', 'measuring', 'capturing', 'ready', 'mounting', 'live', 'degraded', 'crashed', 'closed']

/** 期望矩阵（独立重述一遍规格；不引用模块里的表，否则等于自己跟自己比）。 */
const EXPECTED = {
  idle: { MEASURE: 'measuring', TOO_SMALL: 'idle', LEAVE_VIEWPORT: 'idle', CLOSE: 'closed' },
  measuring: {
    MEASURED: 'capturing', CAPTURED: 'ready', UNRESOLVED: 'degraded', KEY_CHANGED: 'measuring',
    TOO_SMALL: 'idle', LEAVE_VIEWPORT: 'idle', CLOSE: 'closed',
  },
  capturing: {
    CAPTURED: 'ready', CAPTURE_FAILED: 'degraded', UNRESOLVED: 'degraded', KEY_CHANGED: 'capturing',
    TOO_SMALL: 'idle', LEAVE_VIEWPORT: 'idle', CLOSE: 'closed',
  },
  ready: {
    MOUNT: 'mounting', KEY_CHANGED: 'capturing', SCALE_OUT: 'ready', DESELECT: 'ready',
    OCCLUDED: 'ready', TOO_SMALL: 'idle', LEAVE_VIEWPORT: 'idle', CLOSE: 'closed',
  },
  mounting: {
    DOC_COMMITTED: 'live', MOUNT_FAILED: 'degraded', PROCESS_GONE: 'crashed', SCALE_OUT: 'ready',
    DESELECT: 'ready', OCCLUDED: 'degraded', KEY_CHANGED: 'ready', TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'ready', CLOSE: 'closed',
  },
  live: {
    SCALE_OUT: 'ready', DESELECT: 'ready', OCCLUDED: 'degraded', UNOCCLUDED: 'live',
    MOUNT_FAILED: 'degraded', PROCESS_GONE: 'crashed', KEY_CHANGED: 'capturing',
    TOO_SMALL: 'idle', LEAVE_VIEWPORT: 'ready', CLOSE: 'closed',
  },
  degraded: {
    UNOCCLUDED: 'live', RETRY: 'measuring', DESELECT: 'ready', CAPTURED: 'ready',
    KEY_CHANGED: 'capturing', PROCESS_GONE: 'crashed', TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle', CLOSE: 'closed',
  },
  crashed: {
    RETRY: 'mounting', PROCESS_GONE: 'crashed', DESELECT: 'ready', TOO_SMALL: 'idle',
    LEAVE_VIEWPORT: 'idle', CLOSE: 'closed',
  },
  closed: {},
}

function transitionCases() {
  console.log('\n7. 转移矩阵（9 态 × 18 事件，逐格对比期望表）')
  let cells = 0
  let defined = 0
  for (const st of STATES) {
    for (const ev of EVENTS) {
      const want = EXPECTED[st]?.[ev]
      const got = nextRenderState(st, { type: ev })
      cells++
      if (want !== undefined) defined++
      if ((got ?? undefined) !== want) {
        throw new Error(`转移不符: ${st} --${ev}--> 期望 ${want ?? '(不接受)'}，实际 ${got ?? '(不接受)'}`)
      }
    }
  }
  ok(`逐格对比通过（${cells} 格，其中 ${defined} 格有转移）`)
  eq(defined, 61, '转移总格数 61（改表必须同时改这里与期望矩阵）')

  // 打印成表格，便于 review 时一眼看出"哪个事件没有任何状态接受"
  console.log('\n   ' + 'state'.padEnd(10) + EVENTS.map((e) => e.slice(0, 6).padEnd(7)).join(''))
  for (const st of STATES) {
    const row = EVENTS.map((e) => (EXPECTED[st]?.[e] ? '✓' : '·').padEnd(7)).join('')
    console.log('   ' + st.padEnd(10) + row)
  }
  for (const ev of EVENTS) {
    assert(STATES.some((st) => EXPECTED[st]?.[ev]), `事件 ${ev} 至少有一个状态接受（没有死事件）`)
  }
  for (const st of STATES) {
    if (st === 'closed') continue
    assert(Object.keys(EXPECTED[st]).length > 0, `状态 ${st} 有出边（没有死状态）`)
  }
  eq(Object.keys(EXPECTED.closed).length, 0, 'closed 是终态（只有 CLOSE 之后的行为由调用方负责）')
  for (const st of STATES) {
    for (const to of Object.values(EXPECTED[st])) {
      assert(STATES.includes(to), `转移目标 ${to} 是合法状态`)
    }
  }
  // 计划 §4.3.3 的六条主线，单独点名（防"矩阵整体被平移"这种事）
  eq(nextRenderState('ready', { type: 'MOUNT' }), 'mounting', '§4.3.3: ready --MOUNT--> mounting')
  eq(nextRenderState('mounting', { type: 'DOC_COMMITTED' }), 'live', '§4.3.3: mounting --DOC_COMMITTED--> live')
  eq(nextRenderState('mounting', { type: 'MOUNT_FAILED' }), 'degraded', '§4.3.3: mounting --MOUNT_FAILED--> degraded')
  eq(nextRenderState('live', { type: 'SCALE_OUT' }), 'ready', '§3.1.4: live --SCALE_OUT--> ready')
  eq(nextRenderState('live', { type: 'OCCLUDED' }), 'degraded', '§4.5.2: live --OCCLUDED--> degraded')
  eq(nextRenderState('crashed', { type: 'RETRY' }), 'mounting', '§4.3.3: crashed --RETRY--> mounting')
  eq(nextRenderState('live', { type: 'PROCESS_GONE' }), 'crashed', '§4.3.3: live --PROCESS_GONE--> crashed')
  eq(nextRenderState('live', { type: 'CLOSE' }), 'closed', 'I12: 任何状态 --CLOSE--> closed')
}

// ——————————————————————————————————————————————
// 8. stepRenderSession：epoch / reason / error（I11）
// ——————————————————————————————————————————————
function stepCases() {
  console.log('\n8. stepRenderSession：epoch 守卫、成因收口、错误码')

  /** 夹具：按顺序推事件，任何一步没落地就炸（夹具错和实现错要能分开）。 */
  const advance = (cur, ev, at) => {
    const step = stepRenderSession(cur, ev, at)
    if (step.status !== 'applied') throw new Error(`夹具失败: ${cur.state} --${ev.type}--> ${step.status}`)
    return step.session
  }
  const measuringOf = () => advance(initialRenderSession(), { type: 'MEASURE' })
  const capturingOf = () => advance(measuringOf(), { type: 'MEASURED', key: 'K1' })
  const readyOf = () => advance(capturingOf(), { type: 'CAPTURED', key: 'K1' })
  const mountingOf = () => advance(readyOf(), { type: 'MOUNT' })
  const liveOf = () => {
    const m = mountingOf()
    return advance(m, { type: 'DOC_COMMITTED', epoch: m.epoch })
  }

  const s0 = initialRenderSession()
  eq(s0, { state: 'idle', epoch: 1 }, '新会话：idle + epoch 1（0/undefined 永远不是合法世代）')

  let r = stepRenderSession(s0, { type: 'MEASURE' }, 1000)
  eq(r.status, 'applied', 'MEASURE 落地')
  eq([r.session.state, r.session.epoch, r.session.since], ['measuring', 1, 1000], 'measuring / epoch 不变 / since 写入')
  eq(r.from, 'idle', '回执带 from，便于日志')

  r = stepRenderSession(r.session, { type: 'MEASURED', key: 'K1' }, 1010)
  eq([r.session.state, r.session.epoch, r.session.key], ['capturing', 1, 'K1'], 'MEASURED → capturing（epoch 不推进，同一轮）')

  // 迟到回包：epoch 对不上 → stale，会话一个字节都不动
  const staleInFlight = stepRenderSession(r.session, { type: 'CAPTURED', epoch: 2, key: 'K9' })
  eq(staleInFlight.status, 'stale', 'epoch 不符 → stale')
  eq(staleInFlight.session, r.session, 'stale 的会话原样返回（连 key 都不写）')

  r = stepRenderSession(r.session, { type: 'CAPTURED', epoch: 1, key: 'K1' }, 1020)
  eq([r.session.state, r.session.epoch], ['ready', 1], 'CAPTURED → ready')

  r = stepRenderSession(r.session, { type: 'MOUNT' }, 1030)
  eq([r.session.state, r.session.epoch], ['mounting', 2], 'MOUNT 推进 epoch（新的一轮挂载）')
  eq(stepRenderSession(initialRenderSession(), { type: 'MOUNT' }).status, 'ignored', 'idle 收 MOUNT → ignored（没图不挂，I15）')

  eq(stepRenderSession(r.session, { type: 'DOC_COMMITTED', epoch: 1 }).status, 'stale',
    '用上一轮的 epoch 交 DOC_COMMITTED → stale（否则旧视图能把会话点亮）')
  r = stepRenderSession(r.session, { type: 'DOC_COMMITTED', epoch: 2 }, 1040)
  eq([r.session.state, r.session.epoch, r.session.reason], ['live', 2, 'live'], 'DOC_COMMITTED → live')

  // 遮挡：降级但**不是失败**
  r = stepRenderSession(r.session, { type: 'OCCLUDED' }, 1050)
  eq([r.session.state, r.session.reason], ['degraded', 'occluded'], 'OCCLUDED → degraded(occluded)')
  eq(r.session.error, undefined, '遮挡不写 error（I11 的错误码只给真正的失败）')
  eq(r.session.epoch, 2, '遮挡不推进 epoch（视图还在，只是隐藏）')
  r = stepRenderSession(r.session, { type: 'UNOCCLUDED' })
  eq(r.session.state, 'live', '遮挡型降级 + UNOCCLUDED → 回到 live（原地恢复）')

  // 挂载失败：必须有 code
  r = stepRenderSession(r.session, { type: 'MOUNT_FAILED' }, 1060)
  eq([r.session.state, r.session.reason, r.session.error.code], ['degraded', 'mount-failed', 'MOUNT_FAILED'],
    'MOUNT_FAILED 没有 code 时兜底 MOUNT_FAILED（I11）')
  eq(stepRenderSession(initialRenderSession(), { type: 'MOUNT_FAILED', code: 'X' }).status, 'ignored',
    'idle 收 MOUNT_FAILED → ignored（没挂过就没有"挂载失败"）')
  const failedMount = stepRenderSession(mountingOf(), { type: 'MOUNT_FAILED', code: 'LOAD_TIMEOUT', message: '8s' })
  eq(failedMount.session.error, { code: 'LOAD_TIMEOUT', message: '8s' }, 'MOUNT_FAILED 保留调用方的 code/message')
  eq(stepRenderSession(failedMount.session, { type: 'UNOCCLUDED' }).status, 'ignored',
    'mount-failed 的会话收到 UNOCCLUDED → ignored（阶梯不许凭空往上跳）')
  eq(stepRenderSession(failedMount.session, { type: 'UNOCCLUDED' }).session.state, 'degraded', 'ignored 时状态不变')

  // 版本解析失败 / 取图失败
  const unresolved = stepRenderSession(measuringOf(), { type: 'UNRESOLVED' })
  eq([unresolved.session.state, unresolved.session.reason, unresolved.session.error.code],
    ['degraded', 'version-unresolved', 'VERSION_UNRESOLVED'], 'UNRESOLVED → degraded + VERSION_UNRESOLVED')
  eq(unresolved.session.epoch, 1, 'UNRESOLVED 不推进 epoch（同一轮）')
  const captureFailed = stepRenderSession(capturingOf(), { type: 'CAPTURE_FAILED', code: 'SNAPSHOT_TIMEOUT' })
  eq([captureFailed.session.reason, captureFailed.session.error.code], ['capture-failed', 'SNAPSHOT_TIMEOUT'],
    'CAPTURE_FAILED 带 code')

  // 崩溃
  const live = liveOf()
  const gone = stepRenderSession(live, { type: 'PROCESS_GONE', code: 'RENDERER_GONE', message: 'oom' })
  eq([gone.session.state, gone.session.reason, gone.session.error.code], ['crashed', 'process-gone', 'RENDERER_GONE'],
    'PROCESS_GONE → crashed + code')
  eq(gone.session.error.message, 'oom', '崩溃原因保留（崩溃现场是证据）')
  eq(gone.session.epoch, live.epoch + 1, 'PROCESS_GONE 推进 epoch（旧视图的回包作废）')

  // 重试：crashed → mounting（视图还在池里）；degraded → measuring（重新取图）
  r = stepRenderSession(gone.session, { type: 'RETRY' }, 2000)
  eq([r.session.state, r.session.epoch, r.session.reason, r.session.error],
    ['mounting', gone.session.epoch + 1, undefined, undefined],
    'crashed --RETRY--> mounting（epoch+1，旧 error 清掉）')
  r = stepRenderSession(unresolved.session, { type: 'RETRY' })
  eq([r.session.state, r.session.epoch], ['measuring', 2], 'degraded --RETRY--> measuring（重新取图，不是直接挂）')

  // KEY_CHANGED：换 key = 换缓存条目 + 作废在途（即使状态没变）
  const measuring = measuringOf()
  r = stepRenderSession(measuring, { type: 'KEY_CHANGED', key: 'K2' }, 3000)
  eq([r.session.state, r.session.key, r.session.epoch], ['measuring', 'K2', 2],
    'KEY_CHANGED 自环（measuring → measuring）也推进 epoch：在途的旧图必须作废')
  eq(stepRenderSession(measuring, { type: 'KEY_CHANGED' }).session.epoch, 1,
    'KEY_CHANGED 但没给新 key（或 key 没变）→ 不推进')
  eq(stepRenderSession(capturingOf(), { type: 'KEY_CHANGED', key: 'K1' }).session.epoch, 1,
    'KEY_CHANGED 但 key 与当前相同 → 不推进')

  // 释放路径：任何"关掉视图"的转移都必须推进 epoch
  for (const [from, ev] of [['live', 'SCALE_OUT'], ['live', 'DESELECT'], ['live', 'TOO_SMALL'], ['mounting', 'SCALE_OUT']]) {
    const before = session(from, { epoch: 5, reason: 'live' })
    const step = stepRenderSession(before, { type: ev })
    eq(step.status, 'applied', `${from} --${ev}--> 落地`)
    eq(step.session.epoch, 6, `${from} --${ev}--> epoch+1（视图被释放，迟到回包必须作废）`)
    eq(step.session.reason, undefined, `${from} --${ev}--> 不留陈旧成因`)
  }
  // 自环不推进 epoch
  eq(stepRenderSession(session('ready', { epoch: 4 }), { type: 'SCALE_OUT' }).session.epoch, 4,
    '自环（ready 收 SCALE_OUT）不推进 epoch')
  eq(stepRenderSession(session('live', { epoch: 4 }), { type: 'UNOCCLUDED' }).session.epoch, 4,
    '自环（live 收 UNOCCLUDED）不推进 epoch')

  // CLOSE 终态
  r = stepRenderSession(session('live', { epoch: 7 }), { type: 'CLOSE' })
  eq([r.session.state, r.session.epoch], ['closed', 8], 'CLOSE → closed + epoch+1')
  eq(stepRenderSession(r.session, { type: 'CLOSE' }).status, 'ignored', 'closed 再收 CLOSE → ignored')
  eq(stepRenderSession(r.session, { type: 'MEASURE' }).status, 'ignored', 'closed 是终态（重建请开新会话）')

  // 非法事件：保持原样、不抛错
  const weird = stepRenderSession(session('idle', { epoch: 3 }), { type: 'DOC_COMMITTED', epoch: 3 })
  eq([weird.status, weird.session.state, weird.session.epoch], ['ignored', 'idle', 3], 'idle 收 DOC_COMMITTED → ignored')

  // isStaleEpoch
  eq(isStaleEpoch({ state: 'live', epoch: 4 }, 4), false, 'isStaleEpoch：相同 → 不 stale')
  eq(isStaleEpoch({ state: 'live', epoch: 4 }, 3), true, 'isStaleEpoch：不同 → stale')
  eq(isStaleEpoch({ state: 'live', epoch: 4 }, undefined), false, '没带 epoch 的同步事件不算 stale')
  eq(isStaleEpoch({ state: 'live', epoch: 4 }, null), false, 'epoch=null 同上')
  eq(isStaleEpoch(null, 1), true, '没有会话 → 任何结果都 stale')
}

// ——————————————————————————————————————————————
// 9. 点选 / 热切换（§3.1.5）
// ——————————————————————————————————————————————
function tapCases() {
  console.log('\n9. 点选阈值与热切换意图（§3.1.5）')
  eq(hotSwitchDelayMs, 120, 'hotSwitchDelayMs = 120')
  eq(selectionMovementThresholdPx, 4, 'selectionMovementThresholdPx = 4')
  eq(occluderRestoreDelayMs, 120, 'occluderRestoreDelayMs = 120（与热切换是两件事）')
  eq([LIVE_SCALE_MIN, LIVE_SCALE_MAX, MIN_LIVE_NODE_SIDE], [0.85, 1.15, 120], '阈值常量与计划一致')

  assert(isSelectionTap(0, 0) === true, '原地按下抬起 → 点选')
  assert(isSelectionTap(3.99, 0) === true, '移动 3.99px → 点选')
  assert(isSelectionTap(4, 0) === false, '移动 4px → 拖动（阈值不含端点）')
  assert(isSelectionTap(2.8, 2.8) === true, '位移 3.96px（对角）→ 点选')
  assert(isSelectionTap(2.83, 2.83) === false, '位移 4.0024px（对角）→ 拖动')
  assert(isSelectionTap(NaN, 0) === false, 'NaN 位移 → 不是点选（fail closed）')

  const live = decideRender(input({ session: session('live') }))
  const outOfBand = decideRender(input({ frame: { w: 200, h: 400 } }))
  const occluded = decideRender(input({ occluders: [{ x: 0, y: 0, w: 10, h: 10 }] }))

  eq(tapIntentOf({ dx: 0, dy: 0, decision: live }), { tap: true, select: true, hotSwitch: true, zoomToFit: false },
    '单击可交互节点 → 选中 + 热切换（120ms 由调用方计时）')
  eq(tapIntentOf({ dx: 0, dy: 0, decision: outOfBand }), { tap: true, select: true, hotSwitch: false, zoomToFit: false },
    '单击档位不对的节点 → 只选中（不许偷偷改缩放）')
  eq(tapIntentOf({ dx: 0, dy: 0, decision: occluded, doubleTap: true }), { tap: true, select: true, hotSwitch: false, zoomToFit: true },
    '双击不可交互节点 → zoom to fit（s=1）再热切换')
  eq(tapIntentOf({ dx: 0, dy: 0, decision: live, doubleTap: true }), { tap: true, select: true, hotSwitch: false, zoomToFit: false },
    '双击可交互节点 → 不进 zoom（双击的语义交给打开标签）')
  eq(tapIntentOf({ dx: 20, dy: 0, decision: live }), { tap: false, select: false, hotSwitch: false, zoomToFit: false },
    '拖动 → 画布处理，三件事都不做')

  eq(zoomToFitScale({ w: 400 }, { w: 400 }), 1, 'zoomToFitScale：s=1 的 frame 不需要改缩放')
  eq(zoomToFitScale({ w: 200 }, { w: 400 }), 2, 'zoomToFitScale：frame 200 → k=2 让 s=1')
  eq(zoomToFitScale({ w: 400 }, { w: 200 }), 0.5, 'zoomToFitScale：frame 400 → k=0.5 让 s=1')
  eq(zoomToFitScale({ w: 20 }, { w: 400 }), 4, 'zoomToFitScale 受画布上限 4 约束')
  eq(zoomToFitScale({ w: 4000 }, { w: 400 }), 0.1, 'zoomToFitScale 受画布下限 0.1 约束')
  eq(zoomToFitScale({ w: 0 }, { w: 400 }), 1, 'zoomToFitScale 非法输入 → 1（不动缩放）')
}

// ——————————————————————————————————————————————
async function main() {
  console.log('▶ 渲染会话 / 决策层（P1-B）')
  scaleCases()
  dprCases()
  areaCases()
  occlusionCases()
  keyCases()
  decisionCases()
  transitionCases()
  stepCases()
  tapCases()
  console.log(`\n全部通过（${pass} 项）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
})
