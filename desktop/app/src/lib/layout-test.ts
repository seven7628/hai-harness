// 右栏布局换算单测（PR-01 验收；2026-11 收口为「右重 + 自定义」）
// 覆盖的是生产真正调用的三个函数：afterDrag / biasOfRatio / normalizeLayout。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  BIAS_RATIO,
  LEFT_YIELD_INITIAL,
  afterDrag,
  biasOfRatio,
  collapse,
  expand,
  leftYieldNext,
  normalizeLayout,
  rightShareOfWindow,
} from './layout'
import type { LeftYieldAction, LeftYieldState, RightLayout } from './layout'

const ratioOf = (l: RightLayout) => (l.open ? l.ratio : -1)

test('预设：expand 默认右重（唯一预设），比例 64', () => {
  assert.deepEqual(expand(), { open: true, bias: 'right', ratio: 64 })
  assert.equal(BIAS_RATIO.right, 64)
  assert.deepEqual(collapse, { open: false })
})

test('拖拽换算：layout 百分比 → 右栏占「除左栏外」的比例', () => {
  // 1200 宽三栏：左 236(19.67%) + 中 241(20.08%) + 右 723(60.25%)
  const expanded = afterDrag(60.25, 19.67)
  assert.deepEqual(expanded, { open: true, bias: 'custom', ratio: 75 })
  // 拖到 64%：吸附回 right 预设
  const snapped = afterDrag(51.4, 19.67)
  assert.deepEqual(snapped, { open: true, bias: 'right', ratio: 64 })
})

test('窄拖拽也要记账（旧守卫按像素比两次基准不同，会把 <25% 的真拖拽丢掉）', () => {
  // 右栏只有 15%：ratio = 15 / (100-20) ≈ 18.75 → 19，而不是被当成抖动
  const narrow = afterDrag(15, 20)
  assert.equal(narrow.open, true)
  assert.equal(biasOfRatio(narrow.open ? narrow.ratio : 0), 'custom')
  assert.equal(ratioOf(narrow), 19)
})

test('拖拽落在预设 ±1 内保留预设，否则标 custom', () => {
  assert.equal(biasOfRatio(64), 'right')
  const custom = afterDrag(41.7, 19.67)
  assert.equal(custom.open && custom.bias, 'custom')
  assert.equal(ratioOf(custom), 52)
})

test('已下线的 even / center 不再吸附（旧值 50/36 = custom）', () => {
  assert.equal(biasOfRatio(50), 'custom')
  assert.equal(biasOfRatio(36), 'custom')
  assert.equal(biasOfRatio(64), 'right')
  assert.equal(biasOfRatio(65), 'right')
})

test('极端输入被夹在 0..100', () => {
  assert.equal(ratioOf(afterDrag(-100, 236)), 0)
  assert.equal(ratioOf(afterDrag(999, 236)), 100)
  // 左栏占满也不除零
  assert.equal(afterDrag(10, 100).open, true)
})

test('老数据归一化：没有 rightLayout 时从 rightExpanded 推（默认右重）', () => {
  assert.deepEqual(normalizeLayout(undefined, true), expand('right'))
  assert.deepEqual(normalizeLayout(undefined, false), collapse)
  // 已下线的预设迁移到右重：老会话不能还停在 50%/36%
  assert.deepEqual(normalizeLayout(expand('right'), false), expand('right'))
  assert.deepEqual(
    normalizeLayout({ open: true, bias: 'even' as never, ratio: 50 }, true),
    expand('right'),
  )
  assert.deepEqual(
    normalizeLayout({ open: true, bias: 'center' as never, ratio: 36 }, true),
    expand('right'),
  )
  // 用户亲手拖出来的宽度不能被一次改版抹掉
  assert.deepEqual(
    normalizeLayout({ open: true, bias: 'custom', ratio: 42 }, true),
    { open: true, bias: 'custom', ratio: 42 },
  )
})
// —— 右栏让位（2026-12）：右栏占窗口 >=60% 时收左栏，<=52% 且左栏是规则收的才恢复 ——
//
// 用一台最小的「布局模拟器」驱动纯函数：每一步喂一次布局变化后的占比，规则返回
// collapse/restore 时同步改模拟的左栏状态 —— 与 App 里一致（leftExpanded 是动作的**结果**，
// 不是同一次的输入），否则测出来的时序和线上不是一回事。
type Step = { share: number; left?: boolean; pinned?: boolean; suppressed?: boolean }
function simulate(steps: Step[]): { actions: LeftYieldAction[]; left: boolean; state: LeftYieldState } {
  let st = LEFT_YIELD_INITIAL
  let left = true
  const actions: LeftYieldAction[] = []
  for (const s of steps) {
    if (s.left != null) left = s.left
    const r = leftYieldNext(st, {
      rightShare: s.share,
      leftExpanded: left,
      pinned: s.pinned ?? false,
      suppressed: s.suppressed ?? false,
    })
    st = r.state
    if (r.action === 'collapse') left = false
    if (r.action === 'restore') left = true
    actions.push(r.action)
  }
  return { actions, left, state: st }
}

test('让位：达到 60% 才收左栏（59% 不动）', () => {
  assert.deepEqual(simulate([{ share: 55 }, { share: 59 }]).actions, ['none', 'none'])
  const crossed = simulate([{ share: 55 }, { share: 61 }])
  assert.deepEqual(crossed.actions, ['none', 'collapse'])
  assert.equal(crossed.left, false, '左栏收成图标条')
  assert.equal(crossed.state.auto, true, '记成「规则收的」，才允许自动恢复')
})

test('正好 60% 也达线（文件标签的默认宽度 = innerWidth * 0.6）', () => {
  // 文件标签的 60% 宽规则本来就是「右栏要一大块屏幕」：达线即让位，不是「>60 才让位」
  //（后者在 981px 这类窗口上会因为像素取整变成 60.04%，边界变得不可预测）。
  assert.deepEqual(simulate([{ share: 60 }]).actions, ['collapse'])
  assert.deepEqual(simulate([{ share: 59.9 }]).actions, ['none'])
})

test('停在线上不反复收：收起后占比变大，再来事件也不再动', () => {
  // 1440 窗口实测：左栏 236→44 后右栏占比从 ~62% 涨到 ~69%
  const r = simulate([{ share: 61 }, { share: 69 }, { share: 64 }, { share: 72 }])
  assert.deepEqual(r.actions, ['collapse', 'none', 'none', 'none'])
  assert.equal(r.left, false)
})

test('用户手动展开不被顶掉：死区里规则一直睡着，不会被再收一次', () => {
  const r = simulate([
    { share: 61 },             // 达线 → 收
    { share: 69 },             // 收起后的真实占比
    { share: 59, left: true }, // ⌘B 展开（右栏被挤回 59%）→ 死区里，状态不变，不能再收
    { share: 66 },             // 又拖过线：仍在「宽」区里（没回到 52 以下）→ 不重复动手
  ])
  assert.deepEqual(r.actions, ['collapse', 'none', 'none', 'none'])
  assert.equal(r.left, true, '用户的展开被保留')
  assert.equal(r.state.auto, false, '交还控制权：不再自动恢复')
})

test('恢复：回落到 52% 才展开（53% 不动），恢复后 auto 清空', () => {
  const r = simulate([{ share: 61 }, { share: 69 }, { share: 53 }, { share: 52 }])
  assert.deepEqual(r.actions, ['collapse', 'none', 'none', 'restore'])
  assert.equal(r.left, true)
  assert.equal(r.state.auto, false)
})

test('恢复后重新达线会再让位（规则不是一次性的）', () => {
  const r = simulate([{ share: 61 }, { share: 69 }, { share: 50 }, { share: 61 }])
  assert.deepEqual(r.actions, ['collapse', 'none', 'restore', 'collapse'])
})

test('用户自己收的左栏不会被自动恢复', () => {
  // auto=false：即便右栏回落到 20%，也只是「用户就想收着左栏」
  const r = simulate([{ share: 30, left: false }, { share: 20 }, { share: 45 }])
  assert.deepEqual(r.actions, ['none', 'none', 'none'])
  assert.equal(r.left, false)
})

test('固定（pin）时不收；解除固定后要先回到死区以下才重新生效', () => {
  const pinned = simulate([{ share: 61, pinned: true }])
  assert.deepEqual(pinned.actions, ['none'])
  assert.equal(pinned.left, true, 'pin 的面板不许被自动折叠')

  const after = simulate([
    { share: 61, pinned: true }, // 固定期间不动
    { share: 61 },               // 解除固定：仍在「宽」区里，不搞突然袭击
    { share: 58 },               // 死区：状态也不变
    { share: 50 },               // 掉出死区（重新上膛）
    { share: 63 },               // 新的达线 → 才收
  ])
  assert.deepEqual(after.actions, ['none', 'none', 'none', 'none', 'collapse'])
})

test('Hub / 最大化期间规则休眠：状态冻结，不收也不恢复', () => {
  const inHub = simulate([{ share: 61 }, { share: 69 }, { share: 30, suppressed: true }])
  assert.deepEqual(inHub.actions, ['collapse', 'none', 'none'])
  assert.equal(inHub.left, false, '休眠期间即使右栏变窄也不恢复')
  assert.equal(inHub.state.auto, true)
  // 退出 Hub 后（不再休眠）右栏本来就窄 → 这时才恢复
  const out = simulate([{ share: 61 }, { share: 69 }, { share: 30, suppressed: true }, { share: 30 }])
  assert.deepEqual(out.actions, ['collapse', 'none', 'none', 'restore'])
})

test('挂载首帧就超宽（恢复的会话 / 内嵌 viewport）也收', () => {
  assert.deepEqual(simulate([{ share: 75 }]).actions, ['collapse'])
  // 已收起时挂载（用户本来就收着）不动手
  assert.deepEqual(simulate([{ share: 75, left: false }]).actions, ['none'])
})

test('极端输入不越界：>100 / 负数都夹在 0..100', () => {
  assert.deepEqual(simulate([{ share: 999 }]).actions, ['collapse'])
  assert.deepEqual(simulate([{ share: -20 }]).actions, ['none'])
})

test('占比换算用窗口宽（不是 layout 百分比的分母）', () => {
  // 文件标签的默认宽度 = innerWidth * 0.6 → 正好 60.0%，达线（见上面那条用例）
  assert.equal(rightShareOfWindow(864, 1440), 60)
  // 同一块面板按 layout% 算会偏大（分母 1432 而不是 1440）：59.8% 会被判成 60.4%
  const pxOf = (share: number, win: number) => (share / 100) * win
  assert.equal(Math.round((pxOf(59.8, 1440) / (1440 - 8)) * 1000) / 10, 60.1)
  assert.equal(Math.round(rightShareOfWindow(pxOf(59.8, 1440), 1440) * 10) / 10, 59.8)
  // 窗口宽度为 0（Electron 最小化 / 首帧）不除零
  assert.equal(rightShareOfWindow(900, 0), 0)
})
