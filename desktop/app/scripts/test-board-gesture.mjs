#!/usr/bin/env node
// Board 的手势仲裁真值表（P2-13 T1 / T2 / T5）。
//
// 多指手势的 bug 几乎全是"状态组合"错：第二根手指落下时前一个手势还在不在、鼠标拖动
// 中途来了一根手指、三根手指里抬起一根。这些要真触屏才能复现，但**判定**本身是纯逻辑
// （lib/boardGesture.ts），所以在这里把组合钉住，画布只负责执行决定。
//
// 覆盖：
//   ① 单指触屏空白 = 框选（不是平移）；节点 = 拖动；手柄 = 缩放；端口 = 拉线；
//   ② 两根触屏 = pinch（id 升序、只在没有手势或"触屏单指手势"时接管）；
//   ③ 鼠标/笔的手势不被打断（第二根手指只登记）；
//   ④ 强制平移：空格 / 中键 / 笔的侧键（button 5）；
//   ⑤ pinch 数学：k' = k0·dist/dist0，锚点 = 两指中点，中点位移 = 视口平移；
//   ⑥ 第三根手指（P2-2）与上下文菜单落点（P2-4）：捏合中不再起新手势、菜单夹在画布内。
//
// 用法：cd desktop/app && node scripts/test-board-gesture.mjs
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
const near = (a, b, m) => assert(Math.abs(a - b) < 1e-9, `${m}（期望 ${b}，实际 ${a}）`)

const dir = mkdtempSync(join(tmpdir(), 'board-gesture-'))
await build({
  entryPoints: [
    join(__dirname, '../src/lib/boardGesture.ts'),
    join(__dirname, '../src/lib/boardMenu.ts'),
  ],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const { resolveGesture, pinchBaseAt, pinchViewport, pointerKindOf } = require(join(dir, 'boardGesture.cjs'))
const { ctxMenuPoint, CTX_MENU_W, CTX_MENU_H, CTX_MENU_MARGIN } = require(join(dir, 'boardMenu.cjs'))

const touch = (id, x = 0, y = 0) => ({ id, x, y, type: 'touch' })
const mouse = (id = 1) => ({ id, x: 0, y: 0, type: 'mouse' })
const pen = (id = 1) => ({ id, x: 0, y: 0, type: 'pen' })

console.log('gesture：指针类型窄化（T1）')
assert(pointerKindOf('touch') === 'touch', "pointerType 'touch' → touch")
assert(pointerKindOf('pen') === 'pen', "pointerType 'pen' → pen")
assert(pointerKindOf('mouse') === 'mouse', "pointerType 'mouse' → mouse")
assert(pointerKindOf(undefined) === 'mouse', '缺失 pointerType 退回 mouse（合成事件常见）')

console.log('gesture：单指针（T2 —— 单指触屏空白仍是框选）')
const one = [touch(7)]
assert(resolveGesture(one, { surface: 'blank' }).kind === 'marquee', '单指触屏空白 = 框选（不是平移）')
assert(resolveGesture(one, { surface: 'node' }).kind === 'drag', '单指触屏节点 = 拖动')
assert(resolveGesture(one, { surface: 'handle' }).kind === 'resize', '手柄 = 缩放')
assert(resolveGesture(one, { surface: 'port' }).kind === 'connect', '端口 = 拉线')
assert(resolveGesture(one, { surface: 'edge' }).kind === 'none', '连线上不起手势（点选/改标签由它自己处理）')
assert(resolveGesture([mouse()], { surface: 'blank' }).kind === 'marquee', '鼠标空白 = 框选')
assert(resolveGesture([mouse()], { surface: 'node' }).kind === 'drag', '鼠标节点 = 拖动')

console.log('gesture：强制平移')
assert(resolveGesture([mouse()], { surface: 'blank', space: true }).kind === 'pan', '空格 + 拖动 = 平移')
assert(resolveGesture([mouse()], { surface: 'node', button: 1 }).kind === 'pan', '中键 = 平移')
assert(resolveGesture([pen()], { surface: 'blank', button: 5 }).kind === 'pan', '笔的侧键（button 5）= 平移')

console.log('gesture：两指 pinch（T2）')
const two = [touch(9), touch(3)]
const d0 = resolveGesture(two, { surface: 'blank' })
assert(d0.kind === 'pinch', '两根触屏 = pinch')
assert(d0.pinchIds[0] === 3 && d0.pinchIds[1] === 9, 'pinch 的两根手指按 id 升序（不随事件顺序对调）')
assert(d0.cancelActive === false, '本来没有手势时不需要取消谁')

const dTouchDrag = resolveGesture(two, {
  surface: 'blank',
  active: { kind: 'drag', pointerId: 3, type: 'touch' },
})
assert(dTouchDrag.kind === 'pinch' && dTouchDrag.cancelActive === true,
  '触屏单指拖动中落下第二根手指 → 升级成 pinch，并取消拖动')

const dMouseDrag = resolveGesture([mouse(1), touch(2)], {
  surface: 'blank',
  active: { kind: 'drag', pointerId: 1, type: 'mouse' },
})
assert(dMouseDrag.kind === 'drag' && dMouseDrag.cancelActive === false,
  '鼠标拖动中来了根手指 → 仍是 drag（已有手势优先，手指只登记）')

console.log('gesture：已有手势时新指针只登记（T5）')
assert(resolveGesture([touch(1), touch(2)], {
  surface: 'blank',
  active: { kind: 'marquee', pointerId: 1, type: 'touch' },
}).kind === 'pinch', '触屏框选被第二根手指升级成 pinch')

assert(resolveGesture([touch(1), mouse(2)], {
  surface: 'node',
  active: { kind: 'marquee', pointerId: 1, type: 'touch' },
}).kind === 'marquee', '已有触屏框选 + 鼠标按下：仍是 marquee（不换手势）')

const dPinchAgain = resolveGesture([touch(1), touch(2), touch(3)], {
  surface: 'blank',
  active: { kind: 'pinch', pointerId: 1, type: 'touch' },
})
assert(dPinchAgain.kind === 'pinch' && dPinchAgain.cancelActive === false,
  'pinch 中落下第三根手指：仍是同一个 pinch，不重启（起点不能丢）')

assert(resolveGesture([mouse(1), mouse(2)], {
  surface: 'blank',
  active: { kind: 'pan', pointerId: 1, type: 'mouse' },
}).kind === 'pan', '平移中再按一个鼠标键：仍是 pan')

console.log('gesture：pinch 数学（k\' = k0 · dist/dist0，锚点 = 两指中点）')
{
  const base = pinchBaseAt({ x: 0, y: 0, k: 1 }, { x: 0, y: 0 }, { x: 100, y: 0 })
  near(base.mid.x, 50, '起点中点 x')
  near(base.mid.y, 0, '起点中点 y')
  near(base.dist, 100, '起点两指距离')

  // 两指拉开一倍：k 翻倍，起始中点下方的世界点仍在起始中点下方。
  const vp = pinchViewport(base, { x: 0, y: 0 }, { x: 200, y: 0 })
  near(vp.k, 2, '距离翻倍 → k 翻倍')
  // 起始中点 50 下方的世界点 = (50 - 0) / 1 = 50；缩放后应落在新中点 100 的正下方：
  // 50 * 2 + vp.x = 100  →  vp.x = 0。
  near(vp.x, 0, '中点位移与缩放锚点叠加后的 x')
  near(vp.y, 0, '没有纵向位移时 y 不动')
}
{
  // 纯平移：两指距离不变、整体右移 40 → 视口跟着右移 40，k 不变。
  const base = pinchBaseAt({ x: 10, y: 5, k: 1.5 }, { x: 0, y: 0 }, { x: 100, y: 0 })
  const vp = pinchViewport(base, { x: 40, y: 0 }, { x: 140, y: 0 })
  near(vp.k, 1.5, '两指同向平移：k 不变')
  near(vp.x, 50, '两指同向平移：视口跟着走 40')
  near(vp.y, 5, 'y 不变')
}
{
  // 缩小时同理：距离减半 → k 减半。
  const base = pinchBaseAt({ x: 0, y: 0, k: 2 }, { x: 0, y: 0 }, { x: 100, y: 0 })
  const vp = pinchViewport(base, { x: 25, y: 0 }, { x: 75, y: 0 })
  near(vp.k, 1, '距离减半 → k 减半')
  // 中点不动（都是 50），但 k 从 2 变 1：中点下方的世界点 (50-0)/2 = 25 要留在屏幕 50 上，
  // 所以视口 x 必须是 50 - 25×1 = 25（不是 0 —— 那会让画布在缩小时向左跳一格）。
  near(vp.x, 25, '中点不动时按锚点重算 x')
  near(25 * vp.k + vp.x, 50, '中点下方的世界点仍在原中点位置')
}
{
  // 退化：两指完全重合 → 不缩放（除 0 会得到 Infinity/NaN，视口直接坏掉）。
  const base = pinchBaseAt({ x: 0, y: 0, k: 1 }, { x: 10, y: 10 }, { x: 10, y: 10 })
  const vp = pinchViewport(base, { x: 10, y: 10 }, { x: 10, y: 10 })
  near(vp.k, 1, '两指重合：k 不变（不除 0）')
  near(vp.x, 0, '两指重合：x 不变')
  assert(Number.isFinite(vp.k) && Number.isFinite(vp.x) && Number.isFinite(vp.y), '两指重合不会产出 NaN/Infinity')
}
{
  // 锚点必须真的钉在起始中点：把缩放后的世界坐标反算回屏幕，应当落在**新**中点上
  // （两指一起右移 50，所以"起始中点下方那块世界"现在应该在新中点下方）。
  const base = pinchBaseAt({ x: 30, y: -20, k: 1 }, { x: 100, y: 100 }, { x: 200, y: 100 })
  const worldX = (base.mid.x - 30) / 1
  const vp = pinchViewport(base, { x: 100, y: 100 }, { x: 300, y: 100 })
  near(vp.k, 2, '带偏移视口：距离翻倍 → k 翻倍')
  near(worldX * vp.k + vp.x, 200, '起始中点下方的世界点跟到新中点下方（锚点 + 中点平移）')
}

console.log('gesture：第三根手指（P2-2）')
{
  // 捏合中落下第三根手指：仍是 pinch，但不给新的 pinchIds —— 画布据此**不能**继续往
  // 下走长按（否则捏合途中会弹出上下文菜单）。
  const d = resolveGesture([touch(1), touch(2), touch(3)], {
    surface: 'node',
    active: { kind: 'pinch', pointerId: 1, type: 'touch' },
  })
  assert(d.kind === 'pinch', '捏合中第三根手指：手势仍是 pinch')
  assert(d.pinchIds === null, '捏合中第三根手指：pinchIds 为 null（不重设起点，也不起长按）')
}

console.log('menu：上下文菜单落点（P2-4）')
{
  const rect = { left: 100, top: 50, width: 400, height: 300 }
  const mid = ctxMenuPoint(rect, { x: 150, y: 120 })
  assert(mid.x === 50 && mid.y === 70, '画布中间：菜单左上角 = 指针（画布相对坐标）')

  const br = ctxMenuPoint(rect, { x: 499, y: 349 })
  assert(br.x === 400 - CTX_MENU_W - CTX_MENU_MARGIN, '右下角：x 夹进画布（菜单不被 overflow:hidden 裁掉）')
  assert(br.y === 300 - CTX_MENU_H - CTX_MENU_MARGIN, '右下角：y 夹进画布')

  const tl = ctxMenuPoint(rect, { x: 90, y: 40 })
  assert(tl.x === CTX_MENU_MARGIN && tl.y === CTX_MENU_MARGIN, '画布外左上：夹到留白（菜单整体可见）')

  const tiny = ctxMenuPoint({ left: 0, top: 0, width: 80, height: 60 }, { x: 40, y: 30 })
  assert(tiny.x === CTX_MENU_MARGIN && tiny.y === CTX_MENU_MARGIN, '画布比菜单还小：落在留白，不产出负坐标')

  const none = ctxMenuPoint(null, { x: 150, y: 120 })
  assert(none.x === 150 && none.y === 120, '画布没量到尺寸：退回旧行为（client 坐标）')
}

console.log(`\n全部通过：${pass} 项`)
