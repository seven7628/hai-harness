#!/usr/bin/env node
// 变体组对比模式纯模型的验收（P2-A，计划 §3.2.3 / §3.6.3 / §5.4-3）。
//
// 钉住四件事：
//   ① 对比视口 = k=1 + 水平居中 + 顶部留白（clamp）；非法尺寸不返回 NaN 视口；
//   ② 成员顺序与"坏文档过滤"（组不存在 / 悬空成员 / 非 artifact / 空产物引用）；
//   ③ 基准解析（artifactId + version + entry 三元组；版本 0 = 跟随最新也认）；
//   ④ 恢复视口的校验（缩放区间、有限数、缺字段）。
//
// 用法：cd desktop/app && npm run test:variant-compare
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
const eq = (a, b, m) => {
  if (JSON.stringify(a) === JSON.stringify(b)) return ok(m)
  throw new Error(`断言失败: ${m}（${JSON.stringify(a)} ≠ ${JSON.stringify(b)}）`)
}

const dir = mkdtempSync(join(tmpdir(), 'variant-compare-'))
await build({
  entryPoints: [
    join(__dirname, '../src/lib/board.ts'),
    join(__dirname, '../src/lib/variantGroup.ts'),
    join(__dirname, '../src/lib/variantCompare.ts'),
  ],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const vc = require(join(dir, 'variantCompare.cjs'))

// —— 夹具 ——
function artNode(id, opts = {}) {
  return {
    id,
    kind: 'artifact',
    frame: { x: opts.x ?? 0, y: opts.y ?? 0, w: opts.w ?? 320, h: opts.h ?? 600 },
    artifact: {
      artifactId: opts.artifactId ?? `art_${id}`,
      version: opts.version ?? 1,
      entry: opts.entry ?? `artifacts/${id}/index.html`,
      display: 'snapshot',
      ...(opts.label !== undefined ? { label: opts.label } : {}),
    },
    ...(opts.variant !== undefined ? { variant: opts.variant } : {}),
  }
}

function makeBoard(nodes, groups = []) {
  return { schema: 2, id: 'bd_1', title: '板', nodes, edges: [], ...(groups.length ? { groups } : {}) }
}

function styleGroup(members, extra = {}) {
  return { id: 'vg_a', title: '风格组', axis: 'style', layout: { mode: 'row', gap: 24 }, members, ...extra }
}

try {
  // —— 1. 常量 ——
  eq(vc.COMPARE_K, 1, 'COMPARE_K = 1（对比墙统一档位）')
  eq(vc.COMPARE_TOP, 96, 'COMPARE_TOP 默认 96')
  assert(vc.COMPARE_TOP_MIN < vc.COMPARE_TOP && vc.COMPARE_TOP < vc.COMPARE_TOP_MAX, 'TOP 的 clamp 区间包住默认值')
  eq(vc.COMPARE_K_MIN, 0.05, '恢复缩放下限 0.05')
  eq(vc.COMPARE_K_MAX, 8, '恢复缩放上限 8')

  // —— 2. compareViewportFor：居中 / 留白 / 边界 ——
  {
    const vp = vc.compareViewportFor({ x: 100, y: 40, w: 900, h: 1200 }, { w: 1200, h: 800 })
    eq(vp.k, 1, 'k 恒为 1')
    eq(vp.x, (1200 - 900) / 2 - 100, 'x 水平居中：(size.w-w)/2-x = 50')
    eq(vp.x, 50, '居中数值 50')
    eq(vp.y, 96 - 40, 'y = 顶部留白 - bounds.y = 56')
  }
  {
    // 包围盒比画布宽：居中后 x 为负（左右对称裁掉），这是"整组可见"的唯一做法。
    const vp = vc.compareViewportFor({ x: 0, y: 0, w: 1600, h: 600 }, { w: 1000, h: 800 })
    eq(vp.x, (1000 - 1600) / 2, '超宽组：x = -300（对称溢出）')
    assert(vp.x < 0, '超宽组居中后左溢')
  }
  {
    const vp = vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: 1000, h: 800 }, { top: 200 })
    eq(vp.y, 200, '自定义 top 生效')
    eq(vp.x, (1000 - 320) / 2, '自定义 top 不影响水平居中')
  }
  {
    const vp = vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: 1000, h: 800 }, { top: 1 })
    eq(vp.y, vc.COMPARE_TOP_MIN, 'top 过小 → clamp 到 MIN')
  }
  {
    const vp = vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: 1000, h: 800 }, { top: 9999 })
    eq(vp.y, vc.COMPARE_TOP_MAX, 'top 过大 → clamp 到 MAX')
  }
  {
    const vp = vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: 1000, h: 800 }, { top: Number.NaN })
    eq(vp.y, vc.COMPARE_TOP, 'top 非数 → 回落默认')
  }
  {
    // 小窗（h=120）：留白不超过一半，否则内容全在画布外。
    const vp = vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: 600, h: 120 })
    eq(vp.y, 60, '画布很矮时 top 夹到 size.h/2')
  }
  assert(vc.compareViewportFor(null, { w: 100, h: 100 }) === null, 'bounds=null → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: 0, h: 600 }, { w: 100, h: 100 }) === null, 'w=0 → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 0 }, { w: 100, h: 100 }) === null, 'h=0 → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: -320, h: 600 }, { w: 100, h: 100 }) === null, '负宽 → null')
  assert(vc.compareViewportFor({ x: Number.NaN, y: 0, w: 320, h: 600 }, { w: 100, h: 100 }) === null, 'NaN 坐标 → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: Infinity, h: 600 }, { w: 100, h: 100 }) === null, 'Infinity 宽 → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: 0, h: 100 }) === null, 'size.w=0 → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: 100, h: -1 }) === null, 'size.h<0 → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, { w: Number.NaN, h: 100 }) === null, 'size 非数 → null')
  assert(vc.compareViewportFor({ x: 0, y: 0, w: 320, h: 600 }, null) === null, 'size=null → null')

  // —— 3. compareMembers：顺序 + 过滤 ——
  {
    const nodes = [
      artNode('a', { x: 0, variant: { groupId: 'vg_a', style: '暖色' } }),
      artNode('b', { x: 400, variant: { groupId: 'vg_a', style: '冷色' } }),
      artNode('c', { x: 800, variant: { groupId: 'vg_a', style: '衬线' } }),
      artNode('x', { x: 1200 }),
    ]
    const board = makeBoard(nodes, [styleGroup(['a', 'b', 'c'])])
    eq(vc.compareMembers(board, 'vg_a').map((n) => n.id), ['a', 'b', 'c'], 'style 组按 members 首现序')
    // members 顺序与文档顺序相反：输出跟 members 走，不跟 nodes 数组走。
    const board2 = makeBoard(nodes, [styleGroup(['c', 'a', 'b'])])
    eq(vc.compareMembers(board2, 'vg_a').map((n) => n.id), ['c', 'a', 'b'], '顺序以 members 为准')
    eq(vc.compareMembers(board, 'vg_none'), [], '组不存在 → 空数组')
    const dangling = makeBoard(nodes, [styleGroup(['a', 'ghost', 'b'])])
    eq(vc.compareMembers(dangling, 'vg_a').map((n) => n.id), ['a', 'b'], '悬空成员被过滤')
    const nonArtifact = makeBoard(
      [...nodes, { id: 'el1', kind: 'card', type: 'card', x: 0, y: 0, w: 100, h: 100, tone: 'neutral', title: '', body: '' }],
      [styleGroup(['a', 'el1', 'b'])],
    )
    eq(vc.compareMembers(nonArtifact, 'vg_a').map((n) => n.id), ['a', 'b'], '非 artifact 成员被过滤')
    const badRef = makeBoard(
      [artNode('a', { artifactId: '' }), artNode('b', { variant: { groupId: 'vg_a', style: '冷色' } })],
      [styleGroup(['a', 'b'])],
    )
    eq(vc.compareMembers(badRef, 'vg_a').map((n) => n.id), ['b'], '空 artifactId 的坏引用被过滤')
  }
  {
    // breakpoint 组：按宽度升序（orderedMemberIds 的规范顺序），对比墙也是这一序。
    const nodes = [
      artNode('wide', { w: 768, variant: { groupId: 'vg_bp', breakpoint: 768 } }),
      artNode('phone', { w: 390, variant: { groupId: 'vg_bp', breakpoint: 390 } }),
      artNode('tablet', { w: 1024, variant: { groupId: 'vg_bp', breakpoint: 1024 } }),
    ]
    const board = makeBoard(nodes, [
      { id: 'vg_bp', title: '', axis: 'breakpoint', layout: { mode: 'row', gap: 24 }, members: ['wide', 'phone', 'tablet'] },
    ])
    eq(vc.compareMembers(board, 'vg_bp').map((n) => n.id), ['phone', 'wide', 'tablet'], 'breakpoint 组按宽度升序')
  }

  // —— 4. compareMemberLabel ——
  {
    eq(vc.compareMemberLabel(artNode('a', { variant: { groupId: 'g', style: '暖色' } })), '暖色', 'label：style 胶囊')
    eq(vc.compareMemberLabel(artNode('a', { variant: { groupId: 'g', breakpoint: 390 } })), '@390', 'label：breakpoint 胶囊')
    eq(vc.compareMemberLabel(artNode('a', { label: '首页' })), '首页', 'label：无 variant → 产物 label')
    eq(vc.compareMemberLabel(artNode('a', { label: '  首页  ' })), '首页', 'label：trim')
    eq(vc.compareMemberLabel(artNode('a')), '', 'label：什么都没有 → 空串（由调用方给兜底）')
    eq(vc.compareMemberLabel(artNode('a'), '节点'), '节点', 'label：兜底文案')
    eq(vc.compareMemberLabel(null, '节点'), '节点', 'label：null 节点 → 兜底')
    eq(vc.compareMemberLabel(undefined), '', 'label：undefined → 空串')
  }

  // —— 5. compareBaseMember ——
  {
    const nodes = [
      artNode('a', { artifactId: 'art_x', version: 1, entry: 'artifacts/x/index.html', variant: { groupId: 'vg_a', style: '暖色' } }),
      artNode('b', { artifactId: 'art_x', version: 2, entry: 'artifacts/x/index.html', variant: { groupId: 'vg_a', style: '冷色' } }),
    ]
    const base = { artifactId: 'art_x', version: 2, entry: 'artifacts/x/index.html', display: 'snapshot' }
    const board = makeBoard(nodes, [styleGroup(['a', 'b'], { base })])
    const group = board.groups[0]
    eq(vc.compareBaseMember(board, group)?.id, 'b', 'base 按三元组命中（version 2）')
    eq(vc.compareBaseMember(board, { ...group, base: { ...base, version: 1 } })?.id, 'a', '改 version 命中另一个成员')
    assert(vc.compareBaseMember(board, { ...group, base: { ...base, version: 3 } }) === null, 'version 不存在 → null')
    assert(vc.compareBaseMember(board, { ...group, base: { ...base, entry: 'other.html' } }) === null, 'entry 不同 → null')
    assert(vc.compareBaseMember(board, { ...group, base: undefined }) === null, '没有 base → null')
    assert(vc.compareBaseMember(board, null) === null, 'group=null → null')
    assert(vc.compareBaseMember(board, { ...group, base: { ...base, artifactId: '' } }) === null, '空 artifactId → null')
    // base 指向组外节点：不算基准（基准必须是成员）。
    const outsider = makeBoard(
      [...nodes, artNode('out', { artifactId: 'art_y', version: 1, entry: 'artifacts/y/index.html' })],
      [styleGroup(['a', 'b'], { base: { artifactId: 'art_y', version: 1, entry: 'artifacts/y/index.html' } })],
    )
    assert(vc.compareBaseMember(outsider, outsider.groups[0]) === null, 'base 指向非成员 → null')
    // 跟随最新（version 0）：base 与节点都是 0 时仍要认得出。
    const follow = makeBoard(
      [artNode('f', { artifactId: 'art_z', version: 0, entry: 'artifacts/z/index.html', variant: { groupId: 'vg_f', style: 'x' } })],
      [styleGroup(['f'], { id: 'vg_f', base: { artifactId: 'art_z', version: 0, entry: 'artifacts/z/index.html' } })],
    )
    eq(vc.compareBaseMember(follow, follow.groups[0])?.id, 'f', 'version 0（跟随最新）也能认出基准')
  }

  // —— 6. compareViewportRestore ——
  {
    eq(vc.compareViewportRestore({ x: 12.5, y: -30, k: 0.5 }), { x: 12.5, y: -30, k: 0.5 }, '合法视口原样返回')
    eq(vc.compareViewportRestore({ x: 0, y: 0, k: 0.05 }), { x: 0, y: 0, k: 0.05 }, 'k=下限 0.05 合法')
    eq(vc.compareViewportRestore({ x: 0, y: 0, k: 8 }), { x: 0, y: 0, k: 8 }, 'k=上限 8 合法')
    assert(vc.compareViewportRestore({ x: 0, y: 0, k: 0.049 }) === null, 'k<0.05 → null')
    assert(vc.compareViewportRestore({ x: 0, y: 0, k: 8.01 }) === null, 'k>8 → null')
    assert(vc.compareViewportRestore({ x: 0, y: 0, k: Number.NaN }) === null, 'k 非数 → null')
    assert(vc.compareViewportRestore({ x: Number.NaN, y: 0, k: 1 }) === null, 'x 非数 → null')
    assert(vc.compareViewportRestore({ x: 0, y: Infinity, k: 1 }) === null, 'y 无穷 → null')
    assert(vc.compareViewportRestore({ x: 0, y: 0 } ) === null, '缺 k → null')
    assert(vc.compareViewportRestore(null) === null, 'null → null')
    assert(vc.compareViewportRestore(undefined) === null, 'undefined → null')
    const v = { x: 1, y: 2, k: 3 }
    const r = vc.compareViewportRestore(v)
    assert(r !== v, '返回副本（不把 store 里的旧对象再塞回去）')
    eq(r, { x: 1, y: 2, k: 3 }, '副本内容相同')
  }

  // —— 7. compareIssue ——
  {
    const nodes = [
      artNode('a', { variant: { groupId: 'vg_a', style: '暖色' } }),
      artNode('b', { variant: { groupId: 'vg_a', style: '冷色' } }),
    ]
    const board = makeBoard(nodes, [styleGroup(['a', 'b'])])
    assert(vc.compareIssue(board, 'vg_a') === null, '两个成员 → 可进对比')
    eq(vc.compareIssue(board, 'vg_none'), 'group-missing', '组不存在 → group-missing')
    eq(vc.compareIssue(board, ''), 'group-missing', '空 groupId → group-missing')
    eq(vc.compareIssue(makeBoard(nodes, [styleGroup(['a'])]), 'vg_a'), 'too-few', '单成员 → too-few')
    eq(vc.compareIssue(makeBoard(nodes, [styleGroup([])]), 'vg_a'), 'too-few', '空组 → too-few')
    eq(vc.compareIssue(makeBoard(nodes, [styleGroup(['a', 'ghost'])]), 'vg_a'), 'member-missing', '悬空成员 → member-missing')
    const withCard = makeBoard(
      [...nodes, { id: 'el1', kind: 'card', type: 'card', x: 0, y: 0, w: 10, h: 10, tone: 'neutral', title: '', body: '' }],
      [styleGroup(['a', 'el1'])],
    )
    eq(vc.compareIssue(withCard, 'vg_a'), 'member-missing', '卡片成员 → member-missing')
    eq(vc.compareIssue(makeBoard([artNode('a', { artifactId: '' }), artNode('b')], [styleGroup(['a', 'b'])]), 'vg_a'), 'member-missing', '坏产物引用 → member-missing')
  }

  // —— 8. compareBounds 与 compareViewportFor 的组合（进对比的完整算式） ——
  {
    const nodes = [
      artNode('a', { x: 40, y: 100, w: 320, h: 600, variant: { groupId: 'vg_a', style: '暖色' } }),
      artNode('b', { x: 400, y: 100, w: 320, h: 600, variant: { groupId: 'vg_a', style: '冷色' } }),
    ]
    const board = makeBoard(nodes, [styleGroup(['a', 'b'])])
    const bounds = vc.compareBounds(board, 'vg_a')
    eq(bounds, { x: 40, y: 100, w: 680, h: 600 }, 'compareBounds = 组包围盒')
    const vp = vc.compareViewportFor(bounds, { w: 1200, h: 800 })
    eq(vp.k, 1, '组合：k=1')
    eq(vp.x, (1200 - 680) / 2 - 40, '组合：x = 220')
    eq(vp.y, 96 - 100, '组合：y = -4')
    assert(vc.compareBounds(board, 'vg_none') === null, 'compareBounds 不存在的组 → null')
  }
  // —— 9. planComparePair：⌥+点击 / 右键「与当前对比」的计划（P2-5） ——
  {
    const plain = [artNode('a'), artNode('b')]
    eq(vc.planComparePair(makeBoard(plain), ['a'], 'b'), { kind: 'group', ids: ['a', 'b'] },
      '两个未分组 artifact → 先建 style 组（对手在前、被点的在后）')
  }
  {
    // 顺序契约：对手在前、被点的在后（风格首现序 = 用户的选中序）。
    const nodes = [artNode('a'), artNode('b')]
    const plan = vc.planComparePair(makeBoard(nodes), ['b'], 'a')
    eq(plan, { kind: 'group', ids: ['b', 'a'] }, '对手(b) 在前、被点的(a) 在后')
  }
  {
    // 点到的节点已经有组 → 直接进那个组（不管选区是谁）。
    const nodes = [
      artNode('a', { variant: { groupId: 'vg_a', style: '暖色' } }),
      artNode('b', { variant: { groupId: 'vg_a', style: '冷色' } }),
      artNode('c'),
    ]
    const board = makeBoard(nodes, [styleGroup(['a', 'b'])])
    eq(vc.planComparePair(board, [], 'b'), { kind: 'enter', groupId: 'vg_a' }, '点到的节点有组 → 进它的组')
    eq(vc.planComparePair(board, ['c'], 'b'), { kind: 'enter', groupId: 'vg_a' }, '有组时忽略"另一个选中"')
    // 悬空的 groupId（半坏文档）→ 明确报错，别进不存在的语境。
    const stale = makeBoard([artNode('a', { variant: { groupId: 'vg_gone', style: 'x' } })])
    eq(vc.planComparePair(stale, [], 'a'), { kind: 'blocked', reason: 'group-missing' }, '组 id 悬空 → group-missing')
  }
  {
    const nodes = [
      artNode('a', { variant: { groupId: 'vg_a', style: '暖色' } }),
      artNode('b', { variant: { groupId: 'vg_a', style: '冷色' } }),
      artNode('c'),
    ]
    const board = makeBoard(nodes, [styleGroup(['a', 'b'])])
    // 对手已经在别的组里：不偷偷并组（会破坏那个组的不变量）。
    eq(vc.planComparePair(board, ['a'], 'c'), { kind: 'blocked', reason: 'already-grouped' }, '对手已在别的组 → already-grouped')
    // 凑不成一对：没有对手 / 对手不止一个 / 点的是普通元素 → select（静默退回普通点击）。
    eq(vc.planComparePair(board, [], 'c'), { kind: 'select' }, '没有对手 → select')
    eq(vc.planComparePair(board, ['a', 'b'], 'c'), { kind: 'select' }, '多个对手 → select（不替用户挑）')
    const withCard = makeBoard([...nodes, { id: 'el1', kind: 'card', type: 'card', x: 0, y: 0, w: 10, h: 10, tone: 'neutral', title: '', body: '' }])
    eq(vc.planComparePair(withCard, ['c'], 'el1'), { kind: 'select' }, '点普通元素 → select（不替用户多选）')
    eq(vc.planComparePair(withCard, ['el1'], 'c'), { kind: 'select' }, '对手是普通元素 → select')
    eq(vc.planComparePair(makeBoard([artNode('a', { artifactId: '' }), artNode('b')]), ['a'], 'b'), { kind: 'select' },
      '坏产物引用（artifactId 空）不算一对')
  }
  {
    // 两个同名风格：建组会被拒（duplicate-style），计划阶段就报出来（不写半个组）。
    const nodes = [artNode('a', { label: '主视觉' }), artNode('b', { label: '主视觉' })]
    eq(vc.planComparePair(makeBoard(nodes), ['a'], 'b'), { kind: 'blocked', reason: 'duplicate-style' },
      '同名风格 → 计划阶段就 duplicate-style')
    const okPair = [artNode('a', { label: '主视觉' }), artNode('b', { label: '暗色' })]
    eq(vc.planComparePair(makeBoard(okPair), ['a'], 'b'), { kind: 'group', ids: ['a', 'b'] }, '不同名 → 可建组')
  }

  // —— 10. compareFailKey：失败码 → 翻译键（两族共用一条出口） ——
  eq(vc.compareFailKey('duplicate-style'), 'cv.compare.err.duplicate-style', 'duplicate-style 走对比族的说法')
  eq(vc.compareFailKey('already-grouped'), 'cv.compare.err.already-grouped', 'already-grouped 走对比族的说法')
  eq(vc.compareFailKey('group-missing'), 'cv.compare.err.group-missing', 'group-missing 走对比族')
  eq(vc.compareFailKey('too-few'), 'cv.compare.err.too-few', 'too-few 走对比族')
  eq(vc.compareFailKey('member-missing'), 'cv.compare.err.member-missing', 'member-missing 走对比族')
  eq(vc.compareFailKey('not-ready'), 'cv.compare.err.not-ready', 'not-ready 走对比族')
  eq(vc.compareFailKey('inconsistent'), 'cv.variant.err.inconsistent', '其余建组码走变体组族')
  eq(vc.compareFailKey('invalid-width'), 'cv.variant.err.invalid-width', '断点宽度码原样走变体组族')
} catch (e) {
  console.error(`\n❌ ${e.message}`)
  process.exit(1)
}

console.log(`\n✅ test-variant-compare: ${pass} 项断言全部通过`)
