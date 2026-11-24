#!/usr/bin/env node
// P1-C1 画布内单 hot live 的验收（计划 docs/CANVAS_LIVE_ARTIFACTS_PLAN_2026-11-23.md
// §3.1.4–3.1.5 / §4.3 / §4.5 / §4.6.2，不变量 I1/I7/I8/I11/I15）。
//
// 为什么这些必须在纯层钉住（每条都对应一类"只有真窗口 + 真缩放才现形"的 bug）：
//   ① 页面区矩形（世界 → 窗口 client px）：错一个卡头高度，原生视图就会压住标题栏的
//      按钮（打开/版本/设备菜单全点不动），而截图里看不太出来；
//   ② I7 的 100% 闸：0.85 / 1.15 的画布缩放**不许**挂原生视图 —— 原生视图不能
//      "缩放但不重排"，挂上去就是页面按 391 宽重排一次，用户回来发现排版变了；
//   ③ 一个目标（I1）：切节点必须换世代、丢旧会话；迟到的回包不许把徽标点回 LIVE；
//   ④ URL 只能来自 artifact:preview：自造一个地址会被主进程的签发登记表拒掉，
//      在这里造等于制造一次必然失败；
//   ⑤ I15：底下没整页快照就不挂（否则挂载那几百毫秒是白卡片）；
//   ⑥ 遮挡（I8）：只许隐藏，不许缩小/移动；浮层撤走后必须能原地恢复。
//
// 用法：cd desktop/app && npm run test:canvas-live
// 退出码：全通过 0；任一断言失败非 0。
import { build } from 'esbuild'
import { mkdtempSync, writeFileSync } from 'node:fs'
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
const close = (actual, expected, m, tol = 1e-6) => {
  if (!(Math.abs(actual - expected) <= tol)) throw new Error(`断言失败: ${m}（实际 ${actual}，期望 ${expected}±${tol}）`)
  ok(m)
}

const dir = mkdtempSync(join(tmpdir(), 'canvas-live-'))
const entry = join(dir, 'entry.ts')
writeFileSync(entry, [
  `export * from ${JSON.stringify(join(__dirname, '../src/lib/canvasLive.ts'))}`,
  `export * from ${JSON.stringify(join(__dirname, '../src/lib/boardOverlay.ts'))}`,
  `export { zoomToFitScale, displayScale, LIVE_SCALE_MIN, LIVE_SCALE_MAX, inLiveScaleBand, shouldHideLive, rectsIntersect } from ${JSON.stringify(join(__dirname, '../src/lib/renderSession.ts'))}`,
].join('\n'))
const outfile = join(dir, 'canvas-live.cjs')
await build({
  entryPoints: [entry],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outfile,
  logLevel: 'silent',
})
const cl = require(outfile)

const {
  LIVE_VIEWPORT_TOLERANCE_CSS_PX,
  canvasPageAreaOf,
  pageAreaFromDom,
  canvasLiveGateOf,
  liveRectWire,
  liveRectChanged,
  canvasLiveOf,
  canvasLiveBadgeOf,
  canvasLiveHintsZoom,
  canvasLiveReasonKey,
  initialCanvasLive,
  applyCanvasLive,
  isCanvasLiveStale,
  canvasLiveBlocksEscape,
  canvasLiveNativeEvent,
  openCanvasLive,
  acquireOverlay,
  scanOccluders,
  rectOfElement,
  zoomToFitScale,
  displayScale,
  LIVE_SCALE_MIN,
  LIVE_SCALE_MAX,
  shouldHideLive,
  rectsIntersect,
} = cl

// —— 公共夹具（与 canvas_fullpage_e2e 的 fixture 同口径：手机 390×844，整页 5000）——
const VIEWPORT = { w: 390, h: 844 }
const HEAD = { top: 28, bottom: 1, side: 1 }
const FRAME = { x: 120, y: 200, w: 390, h: 2500 }
const CANVAS = { left: 100, top: 60 }

/** 100% 时的页面区（391 × 2491）。 */
const pageAreaAt = (k) => ({
  x: CANVAS.left + 40 + (FRAME.x + HEAD.side) * k,
  y: CANVAS.top + 20 + (FRAME.y + HEAD.top) * k,
  w: (FRAME.w - HEAD.side * 2) * k,
  h: (FRAME.h - HEAD.top - HEAD.bottom) * k,
})

// ——————————————————————————————————————————————
function rectMathCases() {
  console.log('\n[1] 页面区矩形（世界 → 窗口 client px，排除卡头）')
  const r = canvasPageAreaOf({
    canvas: CANVAS,
    viewport: { x: 40, y: 20, k: 1 },
    frame: FRAME,
    head: HEAD,
  })
  eq(r, { x: 261, y: 308, w: 388, h: 2471 }, 'k=1：页面区 = 画布原点 + 视口 + 节点 + 描边，高度扣掉卡头')
  // 卡头在**世界坐标**里，屏幕高度要乘 k：k=2 时它是 56px，不是 28px。
  const r2 = canvasPageAreaOf({
    canvas: CANVAS,
    viewport: { x: 40, y: 20, k: 2 },
    frame: FRAME,
    head: HEAD,
  })
  eq(r2, { x: 382, y: 536, w: 776, h: 4942 }, 'k=2：卡头与描边一起被缩放（不是屏幕常量）')
  close(r2.y - (CANVAS.top + 20 + FRAME.y * 2), 56, 'k=2 时卡头吃掉 56 屏幕 px（26+2 描边 × 2）')
  eq(canvasPageAreaOf({ canvas: CANVAS, viewport: { x: 0, y: 0, k: 0 }, frame: FRAME, head: HEAD }), null, 'k=0 → null（不猜）')
  eq(canvasPageAreaOf({ canvas: CANVAS, viewport: { x: 0, y: 0, k: 1 }, frame: { w: 0, h: 100 }, head: HEAD }), null, 'frame 宽 0 → null')
  eq(canvasPageAreaOf({ canvas: CANVAS, viewport: { x: 0, y: 0, k: 1 }, frame: FRAME, head: { top: NaN, bottom: 1, side: 1 } }), null, '卡头量不出来 → null（fail closed）')
  eq(canvasPageAreaOf({ canvas: CANVAS, viewport: { x: 0, y: 0, k: 1 }, frame: { x: 0, y: 0, w: 10, h: 10 }, head: { top: 28, bottom: 1, side: 1 } }), null, '扣掉卡头后高度 ≤0 → null')
  eq(pageAreaFromDom({ left: 10, top: 20, width: 0, height: 30 }), null, 'DOM 量到零面积 → null（确定事实，不当遮挡）')
  eq(pageAreaFromDom(null), null, '还没有 .board-node-shot → null（回退算式）')
  eq(pageAreaFromDom({ left: 10, top: 20, width: 390, height: 844 }), { x: 10, y: 20, w: 390, h: 844 }, 'DOM 矩形原样转成 RenderRect')
}

// ——————————————————————————————————————————————
function gateCases() {
  console.log('\n[2] I7 的 100% 闸（页面区 ≡ 设计视口，±2 CSS px）')
  eq(LIVE_VIEWPORT_TOLERANCE_CSS_PX, 2, '宽容度是 2 CSS px（1px 描边左右各一）')

  const exact = canvasLiveGateOf({ pageArea: { x: 10, y: 20, w: 390, h: 844 }, viewport: VIEWPORT })
  assert(exact.ok, '尺寸精确相等 → 允许 live')
  eq(exact.rect, { x: 10, y: 20, w: 390, h: 844 }, '原生矩形 = 页面区左上角 + **设计视口**尺寸')
  eq([exact.dw, exact.dh], [0, 0], 'dw/dh 都是 0')

  const border = canvasLiveGateOf({ pageArea: { x: 10, y: 20, w: 388, h: 844 }, viewport: VIEWPORT })
  assert(border.ok, 'k=1 时 1px 描边让页面区窄 2px → 仍在宽容度内（否则永远挂不上）')
  eq(border.rect.w, 390, '矩形宽度仍钉在**设计视口宽**（不是页面区宽）：主进程比的是 bounds ≡ viewport')
  eq(border.dw, -2, 'dw = -2（描边）')

  const wide = canvasLiveGateOf({ pageArea: { x: 10, y: 20, w: 392, h: 844 }, viewport: VIEWPORT })
  assert(wide.ok, '+2px 也算达标（对称宽容度：多出的 2px 露着快照，不重排）')
  const wide3 = canvasLiveGateOf({ pageArea: { x: 10, y: 20, w: 393, h: 844 }, viewport: VIEWPORT })
  assert(!wide3.ok && wide3.reason === 'viewport-mismatch', '+3px → 不许 live（viewport-mismatch）')

  // §3.1.4 的两条边界：0.85 / 1.15 一定不许挂（原生视图不能"缩放但不重排"）。
  // 判据用**卡片分给页面的外框宽度**（frame.w × k，含 1px 描边）：k≠1 时描边会被放大，
  // 拿 shot 量测比视口会让"已经回到 100%"也挂不上（见 canvasLiveGateOf 的注释）。
  for (const k of [LIVE_SCALE_MIN, LIVE_SCALE_MAX, 0.9, 1.1, 0.42]) {
    const s = displayScale(FRAME, k, VIEWPORT)
    const area = pageAreaAt(k)
    const g = canvasLiveGateOf({ pageArea: area, viewport: VIEWPORT, frame: FRAME, canvasK: k })
    assert(!g.ok && g.reason === 'viewport-mismatch', `s=${s.toFixed(3)}（k=${k}）→ 页面外框 ${(FRAME.w * k).toFixed(1)}px ≠ ${VIEWPORT.w}px → 不许 live`)
    assert(g.rect === null, `s=${s.toFixed(3)} 时不给矩形（不然主进程会按这个 bounds 重排页面）`)
  }
  // ⌘0 / 双击之后：k = viewport.w / frame.w，卡片分给页面的外框宽度**恒等于**设计视口宽。
  // frame 高度按 1:3 的整页比例（手机 390×5000 那种）：⌘0 之后页面区必须仍比首屏高。
  for (const w of [240, 320, 390, 393, 786, 1440]) {
    const frame = { x: 0, y: 0, w, h: w * 3 }
    const k = zoomToFitScale(frame, VIEWPORT)
    const s = displayScale(frame, k, VIEWPORT)
    const g = canvasLiveGateOf({
      pageArea: { x: 10, y: 20, w: (w - 2) * k, h: frame.h * k - HEAD.top * k },
      viewport: VIEWPORT,
      frame,
      canvasK: k,
    })
    assert(Math.abs(s - 1) < 1e-9, `frame.w=${w} → ⌘0 的 s 恒为 1`)
    assert(g.ok && Math.abs(g.dw) < 1e-6, `frame.w=${w} → 回到 100% 时 dw=${g.dw}（应为 0，与描边被放大多少无关）`)
    eq(g.rect.w, 390, `frame.w=${w} → 原生矩形宽度仍是 390（I7 要求 bounds ≡ viewport）`)
    eq(g.rect.h, 844, `frame.w=${w} → 高度取设计视口高`)
  }
  // 卡片比首屏还矮（拉扁了）：s=1 也不许挂 —— 原生视图放不下整个设计视口，
  // 会被容器截断（那就不是"100% 可交互"，而是一个只能看到上半页的窗口）。
  const squat = canvasLiveGateOf({
    pageArea: { x: 0, y: 0, w: 388, h: 600 },
    viewport: VIEWPORT,
    frame: { x: 0, y: 0, w: 390, h: 629 },
    canvasK: 1,
  })
  assert(!squat.ok && squat.reason === 'viewport-mismatch', '卡片只有 600px 高的页面区（< 844）→ 不许 live')

  // 外框宽度与量测宽度的关系：s=1 时 shot 比外框窄 2k（描边），但不影响闸。
  const shotVsFrame = canvasLiveGateOf({ pageArea: pageAreaAt(1), viewport: VIEWPORT, frame: FRAME, canvasK: 1 })
  close(shotVsFrame.dw, 0, 's=1 且 k=1：外框 390 == 视口 390，dw=0', 1e-9)
  eq(shotVsFrame.rect.w, 390, '矩形仍钉在视口宽')
  const noFrame = canvasLiveGateOf({ pageArea: pageAreaAt(1), viewport: VIEWPORT })
  eq(noFrame.dw, -2, '没给 frame/k 时退回 shot 宽度（-2 = 1px 描边 ×2）—— 仍算达标')

  eq(canvasLiveGateOf({ pageArea: null, viewport: VIEWPORT }).reason, 'viewport-unknown', '量不出页面区 → viewport-unknown')
  eq(canvasLiveGateOf({ pageArea: { x: 0, y: 0, w: 390, h: 844 }, viewport: null }).reason, 'viewport-unknown', '没有设计视口 → viewport-unknown')
  const strict = canvasLiveGateOf({ pageArea: { x: 0, y: 0, w: 388, h: 844 }, viewport: VIEWPORT, tolerancePx: 0 })
  assert(!strict.ok, 'tolerancePx=0 时 2px 描边就不过（参数真的生效，不是写死的）')
  const fractional = canvasLiveGateOf({ pageArea: { x: 10.04, y: 20.06, w: 389.4, h: 844 }, viewport: VIEWPORT })
  eq(fractional.rect, { x: 10, y: 20.1, w: 390, h: 844 }, '矩形取整到 0.1px（避免高 DPI 上 1px 抖动）')
}

// ——————————————————————————————————————————————
function wireCases() {
  console.log('\n[3] 矩形下发（取整 + 变化阈值）')
  eq(liveRectWire({ x: 10.4, y: 20.6, w: 390.2, h: 844.5 }), { x: 10, y: 21, width: 390, height: 845 }, 'RenderRect → {x,y,width,height} 并四舍五入')
  eq(liveRectWire(null), null, 'null 矩形不下发')
  eq(liveRectWire({ x: 0, y: 0, w: 0, h: 10 }), null, '零宽不下发（主进程会回 empty-rect）')
  assert(!liveRectChanged({ x: 0, y: 0, w: 10, h: 10 }, { x: 0.4, y: 0.4, w: 10.4, h: 10.4 }), '变化 ≤1px 不发 IPC（§4.5.4）')
  assert(liveRectChanged({ x: 0, y: 0, w: 10, h: 10 }, { x: 1.6, y: 0, w: 10, h: 10 }), '>1px 才发')
  assert(!liveRectChanged(null, null), 'null → null 不算变化')
  assert(liveRectChanged(null, { x: 0, y: 0, w: 10, h: 10 }), '从无到有算变化')
}

// ——————————————————————————————————————————————
const keyOf = (version = 3) => ({
  artifactId: 'art_a',
  version,
  entry: 'artifacts/a/index.html',
  viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 },
  scheme: 'light',
})
const baseInput = (over = {}) => ({
  target: true,
  nodeId: 'n1',
  frame: FRAME,
  canvasK: 1,
  pageArea: pageAreaAt(1),
  viewport: VIEWPORT,
  key: keyOf(),
  snapshotReady: true,
  session: null,
  ...over,
})

function decisionCases() {
  console.log('\n[4] 决策（P1-B 阈值 + I7 闸 + 遮挡 + I15）')
  const idle = canvasLiveOf(baseInput())
  eq([idle.mode, idle.reason], ['mounting', 'mounting'], '几何达标 + 有快照 + 无会话 → mounting（= 现在该挂）')
  eq(idle.badge, 'mounting', '角标：挂载中…')
  eq(idle.rect, { x: pageAreaAt(1).x, y: pageAreaAt(1).y, w: 390, h: 844 }, '原生矩形 = 页面区左上角 + 设计视口')
  assert(!idle.liveVisible, '还没挂 → 不显示')
  assert(idle.liveAlive, '但视图该存在（liveAlive）')

  const live = canvasLiveOf(baseInput({ session: { exists: true, state: 'live' } }))
  eq([live.mode, live.badge, live.liveVisible], ['live', 'live', true], '会话已 live → 可见')
  const mounting = canvasLiveOf(baseInput({ session: { exists: true, state: 'mounting' } }))
  eq([mounting.mode, mounting.badge, mounting.liveVisible], ['mounting', 'mounting', false], '首帧未提交 → 挂载中（不提前亮 LIVE，I11）')

  const noSnap = canvasLiveOf(baseInput({ snapshotReady: false }))
  eq([noSnap.mode, noSnap.reason, noSnap.rect], ['snapshot', 'snapshot-pending', null], 'I15：底下没整页快照 → 不挂（不出现白卡片）')

  const noVersion = canvasLiveOf(baseInput({ key: keyOf(0) }))
  eq([noVersion.mode, noVersion.reason, noVersion.rect], ['degraded', 'version-unresolved', null], 'I3：版本 0（follow 未解析）→ 不挂 + 说原因')

  const scaleOut = canvasLiveOf(baseInput({ canvasK: 0.8, pageArea: pageAreaAt(0.8) }))
  eq([scaleOut.mode, scaleOut.badge, scaleOut.reason], ['snapshot', 'snapshot', 'scale-out'], 's=0.8（出档）→ 快照（不是降级）')
  assert(canvasLiveHintsZoom(scaleOut.reason), '档位不对 → 给「放大到 100% 可交互」的提示')

  const atLow = canvasLiveOf(baseInput({ canvasK: LIVE_SCALE_MIN, pageArea: pageAreaAt(LIVE_SCALE_MIN) }))
  eq([atLow.mode, atLow.reason], ['snapshot', 'viewport-mismatch'], 's=0.85（档内但尺寸不对）→ 快照 + viewport-mismatch')
  assert(atLow.rect === null, '0.85 一定不给矩形（不许重排页面）')
  const atHigh = canvasLiveOf(baseInput({ canvasK: LIVE_SCALE_MAX, pageArea: pageAreaAt(LIVE_SCALE_MAX) }))
  eq([atHigh.mode, atHigh.reason], ['snapshot', 'viewport-mismatch'], 's=1.15 同一条结论')

  const tooSmall = canvasLiveOf(baseInput({ frame: { x: 0, y: 0, w: 60, h: 60 }, pageArea: { x: 0, y: 0, w: 58, h: 30 } }))
  eq([tooSmall.mode, tooSmall.reason], ['placeholder', 'node-too-small'], '节点太小 → placeholder（P1-B 的降级阶梯）')

  // 遮挡（I8）：只隐藏，不销毁、不缩不挪。
  const occluded = canvasLiveOf(baseInput({
    session: { exists: true, state: 'live' },
    occluders: [{ x: 0, y: 0, w: 5000, h: 5000 }],
  }))
  eq([occluded.mode, occluded.reason, occluded.liveVisible], ['degraded', 'occluded', false], '浮层相交 → degraded/occluded + 隐藏')
  eq(occluded.badge, 'degraded', '角标：已降级（I11）')
  assert(!!occluded.rect, '视图保活（rect 仍在）：浮层撤走要能原地恢复')
  eq(occluded.rect, { x: pageAreaAt(1).x, y: pageAreaAt(1).y, w: 390, h: 844 }, '保活的矩形与之前完全一致（不缩不挪）')
  const unoccluded = canvasLiveOf(baseInput({ session: { exists: true, state: 'live' }, occluders: [{ x: -500, y: -500, w: 10, h: 10 }] }))
  eq([unoccluded.mode, unoccluded.liveVisible], ['live', true], '不相交的浮层不影响（不是"有浮层就藏"）')
  const pending = canvasLiveOf(baseInput({ session: { exists: true, state: 'live' }, pendingOverlay: true }))
  eq([pending.mode, pending.reason], ['degraded', 'pending-overlay'], '浮层开着但量不出来 → 按遮挡处理（保守侧）')
  const blurred = canvasLiveOf(baseInput({ session: { exists: true, state: 'live' }, hold: 'window-blur' }))
  eq([blurred.mode, blurred.reason, blurred.liveVisible], ['degraded', 'window-blur', false], '窗口失焦 → 隐藏 + 原因')
  assert(!!blurred.rect, '失焦也只藏不销毁（回来要快）')
  // 恢复：同一份几何、去掉遮挡 → 立刻回到 live（120ms 的宽限由控制器的 rAF 节流负责）。
  const restored = canvasLiveOf(baseInput({ session: { exists: true, state: 'live' }, occluders: [] }))
  eq([restored.mode, restored.liveVisible], ['live', true], '遮挡消失 → 原地恢复（不重建会话）')

  // 崩溃：会话还在，但"保不活" → 不许留 rect（否则会拿一个没有渲染进程的会话反复发 rect）。
  const crashed = canvasLiveOf(baseInput({ session: { exists: true, state: 'degraded', reason: 'process-gone' } }))
  eq([crashed.mode, crashed.reason, crashed.rect, crashed.liveAlive], ['degraded', 'process-gone', null, false], '渲染进程没了 → degraded/process-gone，且不保活（I11）')
  assert(canvasLiveHintsZoom(crashed.reason) === false, '崩溃不给"放大到 100%"（那是误导）')
  // 失焦：会话保活（回来要快），但可见性 false。
  const held = canvasLiveOf(baseInput({ session: { exists: true, state: 'degraded', reason: 'window-blur' }, hold: 'window-blur' }))
  eq([held.mode, held.reason, held.liveVisible], ['degraded', 'window-blur', false], '失焦 → 只藏（保活）')
  assert(!!held.rect, '失焦时 rect 仍在（恢复不用重新量）')

  const notTarget = canvasLiveOf(baseInput({ target: false, session: { exists: false } }))
  eq([notTarget.mode, notTarget.rect, notTarget.liveAlive], ['snapshot', null, false], '非目标节点：快照是对的，不申请视图（I1）')

  eq(canvasLiveBadgeOf({ mode: 'snapshot', reason: 'scale-out' }), 'snapshot', '角标映射：快照')
  eq(canvasLiveBadgeOf({ mode: 'degraded', reason: 'mount-failed' }), 'degraded', '角标映射：已降级')
  eq(canvasLiveBadgeOf({ mode: 'placeholder', reason: 'node-too-small' }), 'snapshot', 'placeholder 也报快照（不吓人）')
  assert(!canvasLiveHintsZoom('mount-failed'), '挂载失败不给"放大到 100%"（那是误导）')
  for (const r of ['live', 'mounting', 'idle', 'scale-out', 'viewport-mismatch', 'occluded', 'window-blur', 'unsupported', 'board-closed']) {
    assert(typeof canvasLiveReasonKey(r) === 'string' && canvasLiveReasonKey(r).length > 0, `reason ${r} 有 i18n 键`)
  }
}

// ——————————————————————————————————————————————
function sessionCases() {
  console.log('\n[5] 会话切片（恰好一个目标 / 世代 / 清理）')
  let s = initialCanvasLive()
  eq([s.state, s.nodeId, s.epoch], ['idle', undefined, 1], '初始：idle / 无目标')

  s = applyCanvasLive(s, { type: 'target', epoch: 2, nodeId: 'n1' })
  eq([s.nodeId, s.state, s.sessionId], ['n1', 'mounting', undefined], 'target → mounting')
  const same = applyCanvasLive(s, { type: 'target', epoch: 2, nodeId: 'n1' })
  assert(same === s, '同节点同世代重复点击 → 幂等（不重开、不闪）')

  s = applyCanvasLive(s, { type: 'opened', epoch: 2, sessionId: 's1' })
  eq([s.sessionId, s.state], ['s1', 'mounting'], 'opened → 记会话 id')
  s = applyCanvasLive(s, { type: 'native', epoch: 2, sessionId: 's1', state: 'live', reason: 'live' })
  eq([s.state, s.sessionId], ['live', 's1'], 'native live → live')

  const stale = applyCanvasLive(s, { type: 'native', epoch: 1, sessionId: 's1', state: 'degraded', reason: 'process-gone' })
  assert(stale === s, '旧 epoch 的事件原样丢弃（迟到的回包不许改状态）')
  const wrongSession = applyCanvasLive(s, { type: 'native', epoch: 2, sessionId: 'sOLD', state: 'closed', reason: 'replaced' })
  assert(wrongSession === s, '会话 id 对不上 → 丢弃（replace 时旧会话的 closed）')

  // I1：切到另一个节点 —— 旧 sessionId 立刻作废，同一时刻只有一个目标。
  s = applyCanvasLive(s, { type: 'target', epoch: 3, nodeId: 'n2' })
  eq([s.nodeId, s.sessionId, s.state], ['n2', undefined, 'mounting'], '切目标 → 旧会话作废（同时只有一个 live 目标）')
  assert(isCanvasLiveStale(s, 2), '旧世代被判定为 stale')

  s = applyCanvasLive(s, { type: 'opened', epoch: 3, sessionId: 's2' })
  s = applyCanvasLive(s, { type: 'native', epoch: 3, sessionId: 's2', state: 'live', reason: 'live' })
  s = applyCanvasLive(s, { type: 'view', epoch: 3, alive: true, visible: false, reason: 'occluded' })
  eq([s.state, s.reason], ['hidden', 'occluded'], '遮挡 → hidden（会话还在）')
  s = applyCanvasLive(s, { type: 'view', epoch: 3, alive: true, visible: true, reason: 'live' })
  eq(s.state, 'live', '遮挡消失 → live（不需要重建）')

  // 几何越界：销毁（不是藏）—— sessionId 要留着给控制器 close。
  s = applyCanvasLive(s, { type: 'gate', epoch: 3, ok: false, reason: 'scale-out' })
  eq([s.state, s.sessionId, s.reason], ['closed', 's2', 'scale-out'], '几何不达标 → closed + 保留 sessionId 等 close')
  s = applyCanvasLive(s, { type: 'released', epoch: 3, reason: 'scale-out' })
  eq([s.state, s.nodeId, s.sessionId, s.reason], ['degraded', 'n2', undefined, 'scale-out'], '关闭完成 → 目标留着（条件恢复可自动重挂）')

  // Esc：明确退出 → 目标也清掉，绝不允许"过一会儿自己亮回来"。
  const esc = applyCanvasLive(s, { type: 'exit', epoch: 4, reason: 'escape' })
  eq([esc.state, esc.reason], ['closed', 'escape'], 'exit → closed（先把 sessionId 交给控制器）')
  const rel = applyCanvasLive(esc, { type: 'released', epoch: 4, reason: 'escape' })
  eq([rel.state, rel.nodeId, rel.sessionId], ['idle', undefined, undefined], 'released(escape) → idle + 目标清空')

  // 关板/换板：一次清干净（elapsed 大跳跃的 epoch 也不会复活）。
  const cleaned = applyCanvasLive(rel, { type: 'cleanup', epoch: 9, reason: 'board-closed' })
  eq([cleaned.state, cleaned.nodeId, cleaned.sessionId, cleaned.epoch], ['idle', undefined, undefined, 9], 'cleanup → 全清 + 新世代')
  assert(isCanvasLiveStale(cleaned, 4), '清理之后旧世代的回包全部作废')

  const badge = applyCanvasLive(applyCanvasLive(initialCanvasLive(), { type: 'target', epoch: 2, nodeId: 'n1' }), { type: 'degrade', epoch: 2, reason: 'mount-failed' })
  assert(badge.badge === undefined, '切片本身不带 badge（由 canvasLiveBadgeOf 派生，避免两份事实）')

  // 主进程事件 → 切片（reason 收口）
  const ev = canvasLiveNativeEvent({ epoch: 2, sessionId: 's1', state: 'hidden', reason: 'window-blur' })
  eq([ev.type, ev.state, ev.reason], ['native', 'hidden', 'window-blur'], 'window-blur → 粘滞原因（不自动恢复）')
  const crashed = canvasLiveNativeEvent({ epoch: 2, sessionId: 's1', state: 'crashed', reason: 'render-gone' })
  eq([crashed.state, crashed.reason], ['degraded', 'process-gone'], 'crashed → degraded/process-gone（I11）')
  const closedEv = canvasLiveNativeEvent({ epoch: 2, sessionId: 's1', state: 'closed', reason: 'replaced' })
  eq(closedEv.reason, 'replaced', 'replace 的 closed 有独立原因')
}

// ——————————————————————————————————————————————
function escCases() {
  console.log('\n[5.5] Esc 仲裁（层级 3 只在"真有东西可退"时生效）')
  const target = (state, extra = {}) => ({
    nodeId: 'n1',
    epoch: 2,
    state,
    reason: 'idle',
    ...extra,
  })
  // 有会话（视图已建：可见 / 挂首帧 / 被遮挡藏起来）→ 吃。
  for (const state of ['live', 'mounting', 'hidden']) {
    assert(canvasLiveBlocksEscape(target(state, { sessionId: 's1' })), `${state} + 会话 → Esc 先退 live`)
    assert(canvasLiveBlocksEscape(target(state)), `${state}（会话 id 还没回填）也算有东西可退`)
  }
  // 「意图」而不是「层」：点了卡片但几何不达标 / 已经关掉 → 不许多吃一次 Esc。
  for (const state of ['idle', 'degraded', 'closed']) {
    assert(!canvasLiveBlocksEscape(target(state)), `${state} 且没有会话 → Esc 必须落到下游（清选区/关浮层）`)
  }
  assert(!canvasLiveBlocksEscape(initialCanvasLive()), '初始切片不吞 Esc')
  assert(!canvasLiveBlocksEscape(null), '没有切片也不吞')
  // 复现 artifact_board_e2e [1.8] 的那条：点过卡片（留下降级目标）之后 Esc 仍要清选区。
  let st = applyCanvasLive(initialCanvasLive(), { type: 'target', epoch: 2, nodeId: 'n1' })
  st = applyCanvasLive(st, { type: 'gate', epoch: 2, ok: false, reason: 'scale-out' })
  eq([st.state, st.nodeId], ['degraded', 'n1'], '点击后留下的是降级目标（快照 + 角标）')
  assert(!canvasLiveBlocksEscape(st), '这种状态 Esc 不吞（选区照常清空）')
  // 真 live 起来之后 Esc 仍然先退 live（P1-C 行为不退化）。
  let live = applyCanvasLive(initialCanvasLive(), { type: 'target', epoch: 2, nodeId: 'n1' })
  live = applyCanvasLive(live, { type: 'opened', epoch: 2, sessionId: 's1' })
  assert(canvasLiveBlocksEscape(live), '挂上会话之后 Esc = 退出 live')
  // 关板把目标清空但会话还在 → 仍然要吃（否则视图没人关）。
  const closing = applyCanvasLive(live, { type: 'cleanup', epoch: 3, reason: 'board-closed' })
  assert(canvasLiveBlocksEscape(closing), 'cleanup 之后会话还在 → 仍算有东西可退')
}

// ——————————————————————————————————————————————
async function openCases() {
  console.log('\n[6] 挂载编排（preview → render:open；URL 只来自 preview）')
  const rect = { x: 261, y: 308, w: 390, h: 844 }
  const target = {
    workspace: '/ws',
    boardId: 'art_board',
    nodeId: 'n1',
    artifactId: 'art_a',
    version: 3,
    entry: 'artifacts/a/index.html',
    viewport: { w: 390, h: 844 },
  }
  const SIGNED = 'http://127.0.0.1:54321/ws/art_a/3/<sig>/artifacts/a/index.html?e=1732'
  const calls = []
  const deps = (over = {}) => ({
    resolve: async () => { calls.push('resolve'); return over.resolve ?? { ok: true, target } },
    preview: async (t) => { calls.push(['preview', t.version]); return over.preview ?? { ok: true, url: SIGNED, version: 3 } },
    open: async (req) => { calls.push(['open', req]); return over.open ?? { ok: true, sessionId: 's1', state: 'mounting' } },
  })

  calls.length = 0
  const good = await openCanvasLive(deps(), { rect })
  eq(calls.map((c) => (Array.isArray(c) ? c[0] : c)), ['resolve', 'preview', 'open'], '次序：解析 → 取签名 URL → render:open')
  assert(good.ok && good.sessionId === 's1', '成功 → 会话 id')
  eq(good.request.url, SIGNED, 'render:open 的 url 与 preview 回执**逐字相同**（不自造）')
  eq(good.request.replace, true, 'replace: true（单视图就地切换，I1）')
  eq(good.request.viewport, { w: 390, h: 844 }, 'viewport 用设计视口（I7 的排版宽高）')
  eq(good.request.rect, { x: 261, y: 308, width: 390, height: 844 }, 'rect 取整成 {x,y,width,height}')
  eq([good.request.workspace, good.request.artifactId, good.request.version, good.request.entry], ['/ws', 'art_a', 3, 'artifacts/a/index.html'], '归属字段逐字透传')
  eq(good.request.nodeId, 'n1', 'nodeId 带上（主进程的事件/日志用）')
  eq(good.request.srcPath, 'artifact:art_a@v3', 'srcPath 与 Design Mode 同一口径')
  assert(!JSON.stringify(good.request).includes('file://'), '不会出现 file:// 之类的自造地址')

  calls.length = 0
  const noVersion = await openCanvasLive(deps({ resolve: { ok: true, target: { ...target, version: 0 } } }), { rect })
  eq([noVersion.ok, noVersion.reason, noVersion.code], [false, 'version-unresolved', 'NO_VERSION'], '版本 0 → 拒绝（I3）')
  eq(calls, ['resolve'], '版本没解析出来 → 一次 IPC 都不发')

  calls.length = 0
  const previewFail = await openCanvasLive(deps({ preview: { ok: false, code: 'VERSION_GONE', error: '这一版被回收了' } }), { rect })
  eq([previewFail.ok, previewFail.reason, previewFail.code], [false, 'mount-failed', 'VERSION_GONE'], 'preview 失败 → mount-failed + 错误码（I11）')
  eq(calls.map((c) => (Array.isArray(c) ? c[0] : c)), ['resolve', 'preview'], 'preview 失败 → 绝不 open')

  calls.length = 0
  const noUrl = await openCanvasLive(deps({ preview: { ok: true, version: 3 } }), { rect })
  eq([noUrl.ok, noUrl.reason], [false, 'mount-failed'], 'preview 回 ok 但没有 url → 拒绝 open')
  eq(calls.map((c) => (Array.isArray(c) ? c[0] : c)), ['resolve', 'preview'], '没有 URL 就不 open（不拿空地址去换一个更难懂的错）')

  calls.length = 0
  const resolvedLatest = await openCanvasLive(deps({ preview: { ok: true, url: SIGNED, version: 7 } }), { rect })
  eq(resolvedLatest.request.version, 7, '用 preview 回执里的真实版本（follow latest 时就是它）')
  eq(resolvedLatest.request.srcPath, 'artifact:art_a@v7', 'srcPath 跟着真实版本')

  calls.length = 0
  const openFail = await openCanvasLive(deps({ open: { ok: false, code: 'URL_NOT_ISSUED', message: '不是本进程签发的' } }), { rect })
  eq([openFail.ok, openFail.reason, openFail.code], [false, 'mount-failed', 'URL_NOT_ISSUED'], 'render:open 失败 → mount-failed + 主进程错误码')
  const noSession = await openCanvasLive(deps({ open: { ok: true, state: 'mounting' } }), { rect })
  eq([noSession.ok, noSession.code], [false, 'OPEN_FAILED'], '回执里没有 sessionId → 当失败（不然永远收不掉）')

  const badResolve = await openCanvasLive(deps({ resolve: { ok: false, reason: 'node-gone' } }), { rect })
  eq([badResolve.ok, badResolve.reason], [false, 'node-gone'], '解析失败 → 原因原样上抛')
  const badViewport = await openCanvasLive(deps({ resolve: { ok: true, target: { ...target, viewport: { w: 0, h: 0 } } } }), { rect })
  eq([badViewport.ok, badViewport.reason, badViewport.code], [false, 'viewport-unknown', 'NO_VIEWPORT'], '没有设计视口 → 不挂')
  const badWorkspace = await openCanvasLive(deps({ resolve: { ok: true, target: { ...target, workspace: '' } } }), { rect })
  eq([badWorkspace.ok, badWorkspace.code], [false, 'BAD_TARGET'], '没有工作区 → 不挂（归属必须齐全）')
}

// ——————————————————————————————————————————————
function occluderCases() {
  console.log('\n[7] 遮挡扫描（DOM 标注 + 框选手势 + 未决浮层）')
  /** 假 document：只让「浮层标注」那个选择器命中（框选手势另行构造）。 */
  const makeDoc = (rects, sel = '[data-board-occluder="1"]') => ({
    querySelectorAll: (s) => (s !== sel ? [] : rects.map((r) => ({
      getBoundingClientRect: () => ({ left: r.x, top: r.y, width: r.w, height: r.h }),
    }))),
  })
  const scan1 = scanOccluders(makeDoc([{ x: 10, y: 20, w: 100, h: 50 }]))
  eq(scan1.rects, [{ x: 10, y: 20, w: 100, h: 50 }], '标注的浮层 → 实测矩形')
  assert(!scan1.pending, '量到了就不是"未决"')
  assert(rectsIntersect(scan1.rects[0], { x: 50, y: 40, w: 10, h: 10 }), '相交判据复用 P1-B 的 rectsIntersect')
  assert(shouldHideLive({ x: 50, y: 40, w: 10, h: 10 }, scan1.rects), 'P1-B 的 shouldHideLive 直接吃这份矩形')
  const zero = scan1.rects
  assert(!shouldHideLive({ x: 0, y: 0, w: 100, h: 100 }, [{ x: 100, y: 0, w: 10, h: 10 }]), '贴边不算相交（否则贴边的面板永远恢复不了）')
  assert(zero.length === 1, '零面积不会进 rects（确定事实，不是"不知道"）')
  const scanZero = scanOccluders(makeDoc([{ x: 10, y: 20, w: 0, h: 0 }]))
  eq(scanZero.rects, [], '零面积浮层 → 不进 rects')
  assert(scanZero.pending, '开着一个却量不出来 → pending（I8 只许藏到安全侧）')
  const noDoc = scanOccluders(null)
  assert(!noDoc.pending, '没有 DOM 且没有浮层 → 不算遮挡')
  const release = acquireOverlay()
  const withOverlay = scanOccluders(null)
  assert(withOverlay.pending, '有浮层开着但量不出来（没有 DOM）→ pending')
  release()
  assert(!scanOccluders(null).pending, '浮层关掉 → 不再 pending（计数不泄漏）')
  const shade = { getBoundingClientRect: () => ({ left: 100, top: 100, width: 20, height: 20 }) }
  const marqueeDoc = {
    querySelectorAll: (s) => (s.indexOf('data-board-marquee') >= 0 ? [shade] : []),
  }
  const gesture = scanOccluders(marqueeDoc)
  eq(gesture.rects, [{ x: 100, y: 100, w: 20, h: 20 }], '框选矩形（手势遮挡）也进扫描：拖框时原生视图必须让位')
  eq(rectOfElement(null), null, 'null 元素 → null')
}

// ——————————————————————————————————————————————
async function main() {
  console.log('▶ 画布内单 hot live（P1-C1）')
  rectMathCases()
  gateCases()
  wireCases()
  decisionCases()
  sessionCases()
  escCases()
  await openCases()
  occluderCases()
  console.log(`\n全部通过（${pass} 项）`)
}

main().catch((e) => {
  console.error(`\n❌ ${e.message}`)
  process.exitCode = 1
})
