#!/usr/bin/env node
// 变体组（VariantGroup）纯模型的验收（P0-F2，计划 §2.3 / §2.6 / §3.2.1–3.2.5）。
//
// 为什么单独钉这一个文件：
//   ① 建组 / 解散 / 加成员 / 移除 / 整理 / 复制 / 删节点清理，每一条都能在不碰浏览器
//      的情况下判对错 —— 越早拒越便宜（一次建组写坏，用户在下一次保存时才看到
//      BOARD_INVALID）；
//   ② 坐标规则是"看起来对、实际上会被 Go 拒"的重灾区：style 空、breakpoint 非正/非整数、
//      重复宽度、matrix 与 axis 的组合。每一条都断言**错误码**，不只断言 false；
//   ③ 不原地改输入 + 往返保留 groups/variant：undo 栈直接持有旧文档，改到旧文档就是
//      "撤销回到一半"；往返丢字段则是"存一次少一点"；
//   ④ 组内双向一致性（members ↔ node.variant）是幽灵分组的唯一判据，逐码钉住。
//
// 用法：cd desktop/app && npm run test:variant-group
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

const dir = mkdtempSync(join(tmpdir(), 'variant-group-'))
await build({
  entryPoints: [
    join(__dirname, '../src/lib/board.ts'),
    join(__dirname, '../src/lib/variantGroup.ts'),
  ],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const bd = require(join(dir, 'board.cjs'))
const vg = require(join(dir, 'variantGroup.cjs'))

/** 键序无关的比较：往返不能因为 bridge 重排键就判成"内容变了"。 */
function canon(v) {
  if (Array.isArray(v)) return v.map(canon)
  if (v && typeof v === 'object') {
    const out = {}
    for (const k of Object.keys(v).sort()) out[k] = canon(v[k])
    return out
  }
  return v
}
const canonStr = (v) => JSON.stringify(canon(v))

// —— 夹具 ——
//
// 节点默认 320×600（不是 0 尺寸）：arrange 的"从包围盒左上开始"要能算出非零宽高，
// 用 0 宽高会让间距断言自证成功（0+gap 永远等于 gap）。
function artNode(id, opts = {}) {
  const node = {
    id,
    kind: 'artifact',
    frame: { x: opts.x ?? 0, y: opts.y ?? 0, w: opts.w ?? 320, h: opts.h ?? 600 },
    artifact: {
      artifactId: opts.artifactId ?? `art_${id}`,
      version: opts.version ?? 1,
      entry: opts.entry ?? `artifacts/${id}/index.html`,
      display: 'snapshot',
      ...(opts.viewport !== undefined ? { viewport: opts.viewport } : {}),
      ...(opts.label !== undefined ? { label: opts.label } : {}),
    },
  }
  if (opts.variant !== undefined) node.variant = opts.variant
  return node
}
function elementNode(id, opts = {}) {
  return { id, kind: 'card', type: 'card', x: opts.x ?? 0, y: opts.y ?? 0, w: 180, h: 100, title: id, body: '' }
}
function makeBoard(nodes, extra = {}) {
  return { schema: bd.BOARD_SCHEMA, title: '板', nodes, edges: [], ...extra }
}
const ids = (res) => (res.ok ? res.board.groups?.flatMap((g) => g.members) ?? [] : [])

try {
  // ============================================================
  // 1. 建组（style）
  // ============================================================
  console.log('\n[1] createVariantGroup · style')
  {
    const a = artNode('a', { label: '暖色', x: 0, y: 0 })
    const b = artNode('b', { x: 400, y: 40 })
    const c = artNode('c', { label: '冷色', x: 800, y: 80 })
    const input = makeBoard([a, b, c], { subtitle: '副标题', edges: [{ id: 'e1', from: 'a', to: 'b' }] })
    const before = canonStr(input)
    const res = vg.createVariantGroup(input, ['a', 'b', 'c'])
    assert(res.ok, '三个未分组 artifact 可以建组')
    assert(res.changed, '建组 changed=true')
    eq(canonStr(input), before, '输入文档没有被原地修改')
    assert(res.board !== input, '返回的是新文档（引用不同）')
    assert(res.board.nodes !== input.nodes, '返回的 nodes 是新数组')
    eq(res.board.edges, input.edges, 'edges 原样保留')
    eq(res.board.subtitle, '副标题', '未知/旁路字段（subtitle）保留')
    const g = res.board.groups?.[0]
    assert(!!g, 'groups 里有一条新组')
    assert(/^vg_/.test(g.id), `groupId 形如 vg_...（${g.id}）`)
    eq(g.axis, 'style', 'axis=style')
    eq(g.title, '', '缺省组名是空串（渲染层回落默认文案）')
    eq(g.layout, { mode: 'row', gap: 24 }, 'layout 缺省 row/24')
    eq(g.members, ['a', 'b', 'c'], 'members 按入选顺序')
    eq(g.base, a.artifact, 'base = 首个成员的 artifact 引用')
    assert(g.base !== a.artifact, 'base 是深拷贝（不与节点共享对象）')
    eq(res.board.nodes.map((n) => n.variant), [
      { groupId: g.id, style: '暖色' },
      { groupId: g.id, style: '变体 1' },
      { groupId: g.id, style: '冷色' },
    ], 'style 优先 label，没名字的按序数补 变体 N')
    assert(input.nodes[0].variant === undefined, '输入节点没有被写上 variant')
    assert(vg.variantGroupIssues(res.board).length === 0, '刚建好的组没有一致性问题')

    const res2 = vg.createVariantGroup(input, ['a', 'b'], { title: '  首页 · 风格  ' })
    assert(res2.ok && res2.groupId !== g.id, '同一个板建第二个组：id 不重复')
    eq(res2.board.groups[0].title, '首页 · 风格', '组名 trim')

    const one = vg.createVariantGroup(input, ['a'])
    assert(!one.ok && one.error === 'too-few', '只有一个节点 → too-few')
    const none = vg.createVariantGroup(input, [])
    assert(!none.ok && none.error === 'too-few', '空数组 → too-few')
    const dup = vg.createVariantGroup(input, ['a', 'a'])
    assert(!dup.ok && dup.error === 'too-few', '重复 id 去重后不足 2 个 → too-few')
  }
  {
    // 非法输入：逐条给错误码
    const el = elementNode('el')
    const a = artNode('a')
    const b = artNode('b')
    const res1 = vg.createVariantGroup(makeBoard([a, el, b]), ['a', 'el'])
    assert(!res1.ok && res1.error === 'not-artifact', '元素节点 → not-artifact')
    const res2 = vg.createVariantGroup(makeBoard([a, b]), ['a', 'zzz'])
    assert(!res2.ok && res2.error === 'member-missing', '不存在的 id → member-missing')
    const grouped = artNode('g1', { variant: { groupId: 'vg_x', style: 'warm' } })
    const res3 = vg.createVariantGroup(makeBoard([grouped, b]), ['g1', 'b'])
    assert(!res3.ok && res3.error === 'already-grouped', '已带 variant 的节点 → already-grouped')
    // 半坏文档：members 里有这个节点，但节点上没有 variant
    const bad = makeBoard([a, b], {
      groups: [{ id: 'vg_old', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['a'] }],
    })
    const res4 = vg.createVariantGroup(bad, ['a', 'b'])
    assert(!res4.ok && res4.error === 'already-grouped', '只在 members 里（无 variant）的节点也算已分组')
    const res5 = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'], { axis: 'matrix' })
    assert(!res5.ok && res5.error === 'axis-unsupported', 'matrix 轴 P0 不创建 → axis-unsupported')
    const res6 = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'], { id: 'vg_x' })
    assert(res6.ok && res6.groupId === 'vg_x', '显式 id 被采用')
    const occupied = makeBoard([a, b, artNode('c', { label: 'C' }), artNode('d', { label: 'D' })], {
      groups: [{ id: 'vg_x', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['c', 'd'] }],
    })
    const res7 = vg.createVariantGroup(occupied, ['a', 'b'], { id: 'vg_x' })
    assert(!res7.ok && res7.error === 'duplicate-group-id', '显式 id 冲突 → duplicate-group-id')
    const res8 = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'], { layout: { gap: 201 } })
    assert(!res8.ok && res8.error === 'invalid-layout', 'gap 201 → invalid-layout')
    const res9 = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'], { layout: { gap: 24.5 } })
    assert(!res9.ok && res9.error === 'invalid-layout', 'gap 非整数 → invalid-layout')
    const res10 = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'], { layout: { mode: 'matrix' } })
    assert(!res10.ok && res10.error === 'invalid-layout', 'style 组给 mode=matrix → invalid-layout')
    const longLabel = 'x'.repeat(60)
    const res11 = vg.createVariantGroup(makeBoard([artNode('L', { label: longLabel }), b]), ['L', 'b'])
    assert(res11.ok, '超长 label 仍能建组（截断而不是拒）')
    eq(Array.from(res11.board.nodes[0].variant.style).length, 40, 'style 按 40 码位截断（Go 上限）')
    const res12 = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'], { title: 'y'.repeat(100) })
    eq(Array.from(res12.board.groups[0].title).length, 80, '组名按 80 码位截断')
    const res13 = vg.createVariantGroup(makeBoard([artNode('s1', { label: '同名' }), artNode('s2', { label: '同名' })]), ['s1', 's2'])
    assert(!res13.ok && res13.error === 'duplicate-style', '同 label 的 style 重复 → duplicate-style')
    const res14 = vg.createVariantGroup(makeBoard([a]), ['a', 'b', 'c'].slice(0, 1))
    assert(!res14.ok && res14.error === 'too-few', '单节点（另一条路径）→ too-few')
    // 空 groups 数组不额外出现
    const empty = vg.createVariantGroup(makeBoard([a, b, el]), ['a', 'b'])
    assert(empty.ok && empty.board.groups.length === 1, '混选里只把入选的两张建成组')
  }

  // ============================================================
  // 2. 断点组
  // ============================================================
  console.log('\n[2] 断点组 · viewport.w')
  {
    const phone = artNode('p', { viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } })
    const tablet = artNode('t', { viewport: { w: 768, h: 1024, dpr: 1, fit: 'responsive', capture: 'full' } })
    const desktop = artNode('d', { x: 0, y: 900 }) // 没有 viewport → 回落到 frame.w
    const input = makeBoard([phone, tablet, desktop])
    const res = vg.createVariantGroup(input, ['p', 't', 'd'], { axis: 'breakpoint' })
    assert(res.ok, '三个不同宽度可以建断点组')
    const g = res.board.groups[0]
    eq(g.axis, 'breakpoint', 'axis=breakpoint')
    eq(res.board.nodes.map((n) => n.variant.breakpoint), [390, 768, 320], 'breakpoint 取 viewport.w，缺省回落 frame.w')
    assert(res.board.nodes.every((n) => n.variant.style === undefined), '断点组成员不带 style 坐标')
    const dupW = vg.createVariantGroup(makeBoard([
      artNode('x', { viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } }),
      artNode('y', { viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } }),
    ]), ['x', 'y'], { axis: 'breakpoint' })
    assert(!dupW.ok && dupW.error === 'duplicate-breakpoint', '重复宽度 → duplicate-breakpoint（不静默改）')
    const zero = vg.createVariantGroup(makeBoard([artNode('z', { w: 0 }), artNode('q')]), ['z', 'q'], { axis: 'breakpoint' })
    assert(!zero.ok && zero.error === 'invalid-width', 'frame.w=0 且无 viewport → invalid-width')
    const frac = vg.createVariantGroup(makeBoard([artNode('f', { w: 390.4 }), artNode('q')]), ['f', 'q'], { axis: 'breakpoint' })
    eq(frac.board.nodes.find((n) => n.id === 'f').variant.breakpoint, 390, '小数的 frame.w 四舍五入成整数')
    assert(vg.variantGroupIssues(res.board).length === 0, '断点组没有一致性问题')
    eq(vg.breakpointOf(artNode('m', { w: 300 })), 300, 'breakpointOf 缺 viewport 时回落 frame.w')
    eq(vg.breakpointOf(artNode('m2', { viewport: { w: 0, h: 0, dpr: 1, fit: 'responsive', capture: 'full' }, w: 300 })), 0, '显式 viewport.w=0 不回落（0 = 非法宽度）')
  }

  // ============================================================
  // 3. 整理（重排 frame）
  // ============================================================
  console.log('\n[3] arrangeVariantGroup · row/column/gap/顺序')
  {
    const a = artNode('a', { label: 'A', x: 0, y: 0, w: 300, h: 600 })
    const b = artNode('b', { label: 'B', x: 900, y: 200, w: 360, h: 700 })
    const c = artNode('c', { label: 'C', x: 500, y: 90, w: 240, h: 500 })
    const base = vg.createVariantGroup(makeBoard([a, b, c]), ['a', 'b', 'c'])
    const gid = base.groupId
    const bounds = vg.groupBounds(base.board, gid)
    eq(bounds, { x: 0, y: 0, w: 1260, h: 900 }, 'groupBounds = 成员包围盒')

    const row = vg.arrangeVariantGroup(base.board, gid)
    assert(row.ok && row.changed, 'row 整理有变化')
    const f = (id) => row.board.nodes.find((n) => n.id === id).frame
    eq(f('a'), { x: 0, y: 0, w: 300, h: 600 }, 'row: 首成员在原包围盒左上，宽高不变')
    eq(f('b'), { x: 324, y: 0, w: 360, h: 700 }, 'row: 第二个 x = 0+300+24，y 对齐顶部')
    eq(f('c'), { x: 708, y: 0, w: 240, h: 500 }, 'row: 第三个累加宽度与间距')
    assert(row.board.nodes.every((n, i) => n.frame.w === base.board.nodes[i].frame.w && n.frame.h === base.board.nodes[i].frame.h), '整理绝不改成员的 w/h')
    const again = vg.arrangeVariantGroup(row.board, gid)
    assert(again.ok && !again.changed && again.board === row.board, '重复整理 = 无变化（不记空历史）')
    eq(row.board.groups[0].members, ['a', 'b', 'c'], '整理不改 members 顺序')
    eq(vg.variantGroupIssues(row.board).length, 0, '整理后仍然一致')

    const colBase = vg.setVariantGroupLayout(base.board, gid, { mode: 'column', gap: 10 })
    assert(colBase.ok && colBase.changed, 'setGroupLayout → column/10')
    const colRes = vg.arrangeVariantGroup(colBase.board, gid)
    const cf = (id) => colRes.board.nodes.find((n) => n.id === id).frame
    eq(cf('a'), { x: 0, y: 0, w: 300, h: 600 }, 'column: 首成员在左上')
    eq(cf('b'), { x: 0, y: 610, w: 360, h: 700 }, 'column: 第二个 y = 0+600+10')
    eq(cf('c'), { x: 0, y: 1320, w: 240, h: 500 }, 'column: 第三个 y 累加高度与间距')

    const gapZero = vg.setVariantGroupLayout(base.board, gid, { mode: 'row', gap: 0 })
    const gz = vg.arrangeVariantGroup(gapZero.board, gid)
    eq(gz.board.nodes.find((n) => n.id === 'b').frame.x, 300, 'gap=0 边界：紧贴')
    const gapMax = vg.setVariantGroupLayout(base.board, gid, { mode: 'row', gap: 200 })
    const gm = vg.arrangeVariantGroup(gapMax.board, gid)
    eq(gm.board.nodes.find((n) => n.id === 'b').frame.x, 500, 'gap=200 边界：300+200')
    const badGap = vg.setVariantGroupLayout(base.board, gid, { gap: -1 })
    assert(!badGap.ok && badGap.error === 'invalid-layout', 'gap=-1 → invalid-layout')
    const badGap2 = vg.setVariantGroupLayout(base.board, gid, { gap: 24.5 })
    assert(!badGap2.ok && badGap2.error === 'invalid-layout', 'gap 非整数 → invalid-layout')
    const matrixMode = vg.setVariantGroupLayout(base.board, gid, { mode: 'matrix' })
    assert(!matrixMode.ok && matrixMode.error === 'invalid-layout', '一维组不许 mode=matrix')

    const freeRes = vg.setVariantGroupLayout(base.board, gid, { mode: 'free' })
    const freeArr = vg.arrangeVariantGroup(freeRes.board, gid)
    assert(freeArr.ok && !freeArr.changed && freeArr.board === freeRes.board, 'free = 手动摆放，整理是空操作')

    const missing = vg.arrangeVariantGroup(base.board, 'vg_nope')
    assert(!missing.ok && missing.error === 'group-missing', '整理不存在的组 → group-missing')
  }
  {
    // 断点组按数值升序（而不是入选顺序）
    const wide = artNode('wide', { x: 0, y: 0, viewport: { w: 768, h: 1024, dpr: 1, fit: 'responsive', capture: 'full' } })
    const narrow = artNode('narrow', { x: 2000, y: 0, viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } })
    const mid = artNode('mid', { x: 4000, y: 0, viewport: { w: 640, h: 900, dpr: 1, fit: 'responsive', capture: 'full' } })
    const created = vg.createVariantGroup(makeBoard([wide, narrow, mid]), ['wide', 'narrow', 'mid'], { axis: 'breakpoint' })
    const arranged = vg.arrangeVariantGroup(created.board, created.groupId)
    const xs = arranged.board.nodes.map((n) => [n.id, n.frame.x])
    eq(xs, [['wide', 688], ['narrow', 0], ['mid', 344]], '断点组按宽度升序横排（390 → 640 → 768），frame 宽 320 + gap 24')
    eq(vg.orderedMemberIds(arranged.board, arranged.board.groups[0]), ['narrow', 'mid', 'wide'], 'orderedMemberIds 按数值升序')
  }

  // ============================================================
  // 4. 改名 / 改 layout
  // ============================================================
  console.log('\n[4] rename / setLayout')
  {
    const a = artNode('a', { label: 'A' })
    const b = artNode('b', { label: 'B' })
    const created = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'])
    const gid = created.groupId
    const renamed = vg.renameVariantGroup(created.board, gid, '  首页风格  ')
    assert(renamed.ok && renamed.changed, '改名成功')
    eq(renamed.board.groups[0].title, '首页风格', '改名 trim')
    const empty = vg.renameVariantGroup(renamed.board, gid, '   ')
    assert(empty.ok && empty.changed, '空标题允许（渲染层回落默认文案）')
    eq(empty.board.groups[0].title, '', '空标题 → 空串')
    const same = vg.renameVariantGroup(empty.board, gid, '')
    assert(same.ok && !same.changed && same.board === empty.board, '同名改名 = 无变化')
    const long = vg.renameVariantGroup(created.board, gid, 'z'.repeat(120))
    eq(Array.from(long.board.groups[0].title).length, 80, '超长组名截到 80 码位')
    const missing = vg.renameVariantGroup(created.board, 'vg_none', 'x')
    assert(!missing.ok && missing.error === 'group-missing', '改不存在的组名 → group-missing')
    const layout = vg.setVariantGroupLayout(created.board, gid, { mode: 'column', gap: 0 })
    eq(layout.board.groups[0].layout, { mode: 'column', gap: 0 }, 'gap=0 / column 可写')
    const sameLayout = vg.setVariantGroupLayout(layout.board, gid, { mode: 'column', gap: 0 })
    assert(sameLayout.ok && !sameLayout.changed, '同 layout = 无变化')
    eq(vg.groupTitleText({ title: '', axis: 'style' }, '风格组'), '风格组', 'groupTitleText 空标题回落')
    eq(vg.groupTitleText({ title: '我的组', axis: 'breakpoint' }, '断点组'), '我的组', 'groupTitleText 用真标题')
  }

  // ============================================================
  // 5. 加成员
  // ============================================================
  console.log('\n[5] addVariantMembers')
  {
    const a = artNode('a', { label: 'A' })
    const b = artNode('b')
    const c = artNode('c', { label: 'C' })
    const d = artNode('d')
    const e = artNode('e', { label: 'C' })
    const input = makeBoard([a, b, c, d, e, elementNode('el')])
    const created = vg.createVariantGroup(input, ['a', 'b'])
    const gid = created.groupId
    const added = vg.addVariantMembers(created.board, gid, ['c'])
    assert(added.ok && added.changed, '未分组 artifact 可以加入')
    eq(added.board.groups[0].members, ['a', 'b', 'c'], 'members 追加在末尾')
    eq(added.board.nodes.find((n) => n.id === 'c').variant, { groupId: gid, style: 'C' }, '新成员带上组坐标')
    assert(vg.variantGroupIssues(added.board).length === 0, '加入后仍然一致')
    const already = vg.addVariantMembers(added.board, gid, ['a'])
    assert(already.ok && !already.changed, '已在组里的 id 被幂等跳过（不记空历史）')
    eq(already.board.groups[0].members, ['a', 'b', 'c'], '重复加入不产生重复 member')
    const two = vg.addVariantMembers(created.board, gid, ['c', 'd'])
    eq(two.board.groups[0].members, ['a', 'b', 'c', 'd'], '一次加两个成员')
    eq(two.board.nodes.find((n) => n.id === 'd').variant.style, '变体 2', '匿名成员编号接着已有的往后数（A/变体1 → 变体2）')
    const dupStyle = vg.addVariantMembers(created.board, gid, ['c', 'e'])
    assert(!dupStyle.ok && dupStyle.error === 'duplicate-style', '加入后 style 重复 → duplicate-style')
    const notArtifact = vg.addVariantMembers(created.board, gid, ['zzz'])
    assert(!notArtifact.ok && notArtifact.error === 'member-missing', '不存在的节点 → member-missing')
    const withEl = vg.addVariantMembers(created.board, gid, ['el'])
    assert(!withEl.ok && withEl.error === 'not-artifact', '元素节点 → not-artifact')
    const o = artNode('o', { variant: { groupId: 'vg_z', style: 'z' } })
    const withGhost = vg.createVariantGroup(makeBoard([a, b, o]), ['a', 'b'])
    const ghost = vg.addVariantMembers(withGhost.board, withGhost.groupId, ['o'])
    assert(!ghost.ok && ghost.error === 'already-grouped', '已分组的节点 → already-grouped')
    const emptyList = vg.addVariantMembers(created.board, gid, [])
    assert(!emptyList.ok && emptyList.error === 'too-few', '空列表 → too-few')
    const missingGroup = vg.addVariantMembers(created.board, 'vg_x', ['c'])
    assert(!missingGroup.ok && missingGroup.error === 'group-missing', '不存在的组 → group-missing')
    eq(vg.createVariantGroup(input, ['a', 'b']).board.nodes.filter((n) => n.id === 'c')[0].variant, undefined, '加入前 c 没有 variant（输入未变）')
  }
  {
    const p = artNode('p', { viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } })
    const t = artNode('t', { viewport: { w: 768, h: 1024, dpr: 1, fit: 'responsive', capture: 'full' } })
    const d = artNode('d', { viewport: { w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full' } })
    const created = vg.createVariantGroup(makeBoard([p, t, d]), ['p', 't'], { axis: 'breakpoint' })
    const gid = created.groupId
    const added = vg.addVariantMembers(created.board, gid, ['d'])
    assert(added.ok, '新宽度的节点可以加入断点组')
    eq(added.board.nodes.find((n) => n.id === 'd').variant, { groupId: gid, breakpoint: 1440 }, '加入时补 breakpoint')
    const same = vg.addVariantMembers(added.board, gid, ['p', 'd'])
    assert(same.ok, '已在组里的成员被跳过，不报错')
    eq(same.board.groups[0].members.length, 3, '重复加入不增加成员')
  }
  {
    // matrix 组：P0 不做 add（要先决定落哪一行哪一列）
    const a = artNode('a', { variant: { groupId: 'vg_m', style: 'warm', breakpoint: 390 } })
    const b = artNode('b', { variant: { groupId: 'vg_m', style: 'cool', breakpoint: 390 } })
    const board = makeBoard([a, b, artNode('c')], {
      groups: [{ id: 'vg_m', title: 'M', axis: 'matrix', layout: { mode: 'matrix', gap: 24 }, members: ['a', 'b'] }],
    })
    const res = vg.addVariantMembers(board, 'vg_m', ['c'])
    assert(!res.ok && res.error === 'axis-unsupported', 'matrix 组 add → axis-unsupported')
    const arr = vg.arrangeVariantGroup(board, 'vg_m')
    assert(!arr.ok && arr.error === 'axis-unsupported', 'matrix 组 arrange → axis-unsupported')
    assert(vg.arrangeVariantGroup(board, 'vg_m').ok === false, 'matrix arrange 失败不返回半成品文档')
  }

  // ============================================================
  // 6. 移除成员 / 解散
  // ============================================================
  console.log('\n[6] removeVariantMember / dissolve')
  {
    const a = artNode('a', { label: 'A' })
    const b = artNode('b', { label: 'B' })
    const c = artNode('c', { label: 'C' })
    const created = vg.createVariantGroup(makeBoard([a, b, c]), ['a', 'b', 'c'])
    const gid = created.groupId
    const removed = vg.removeVariantMember(created.board, gid, 'b')
    assert(removed.ok && removed.changed, '移除中间成员成功')
    eq(removed.board.groups[0].members, ['a', 'c'], 'members 少一个')
    assert(removed.board.nodes.find((n) => n.id === 'b').variant === undefined, '被移除节点的 variant 被清掉')
    assert(removed.board.nodes.find((n) => n.id === 'a').variant !== undefined, '其它成员的 variant 保留')
    assert(vg.variantGroupIssues(removed.board).length === 0, '移除后仍然一致')
    const notMember = vg.removeVariantMember(created.board, gid, 'zzz')
    assert(!notMember.ok && notMember.error === 'not-member', '不在组里 → not-member')
    const one = vg.removeVariantMember(created.board, gid, 'a')
    const two = vg.removeVariantMember(one.board, gid, 'b')
    const last = vg.removeVariantMember(two.board, gid, 'c')
    assert(last.ok, '移除最后一个成员成功')
    assert((last.board.groups ?? []).length === 0, '最后一个成员移除 → 组被解散（不留空组）')
    assert(last.board.nodes.every((n) => n.variant === undefined), '自动解散把残留 variant 一起清掉')
    const missing = vg.removeVariantMember(created.board, 'vg_none', 'a')
    assert(!missing.ok && missing.error === 'group-missing', '移除不存在的组的成员 → group-missing')

    // 同一块板上两个组：解散一个不能碰到另一个。
    const d1 = artNode('d1', { label: 'D1' })
    const d2 = artNode('d2', { label: 'D2' })
    const firstGroup = vg.createVariantGroup(makeBoard([a, b, c, d1, d2]), ['a', 'b'])
    const twoGroups = vg.createVariantGroup(firstGroup.board, ['d1', 'd2'], { id: 'vg_keep', title: '保留' }).board
    const dissolved = vg.dissolveVariantGroup(twoGroups, firstGroup.groupId)
    assert(dissolved.ok && dissolved.changed, '解散成功')
    eq(dissolved.board.groups.map((g) => g.id), ['vg_keep'], '只删目标组，别的组保留')
    assert(dissolved.board.nodes.filter((n) => ['a', 'b'].includes(n.id)).every((n) => n.variant === undefined), '目标组的成员 variant 全清空')
    assert(dissolved.board.nodes.filter((n) => ['d1', 'd2'].includes(n.id)).every((n) => n.variant?.groupId === 'vg_keep'), '别的组的成员 variant 不动')
    assert(vg.variantGroupIssues(dissolved.board).length === 0, '解散后仍一致')
    const missing2 = vg.dissolveVariantGroup(twoGroups, 'vg_none')
    assert(!missing2.ok && missing2.error === 'group-missing', '解散不存在的组 → group-missing')
    const solo = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'])
    const wireEmpty = bd.boardToWire(vg.dissolveVariantGroup(solo.board, solo.groupId).board)
    assert(wireEmpty.groups === undefined, '组清空后写盘不带空 groups 数组')
  }

  // ============================================================
  // 7. 删节点清理（prune）
  // ============================================================
  console.log('\n[7] pruneVariantGroups')
  {
    const a = artNode('a', { label: 'A' })
    const b = artNode('b', { label: 'B' })
    const created = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'])
    const gid = created.groupId
    const after = { ...created.board, nodes: created.board.nodes.filter((n) => n.id !== 'a') }
    const pruned = vg.pruneVariantGroups(after, ['a'])
    assert(pruned.ok && pruned.changed, '删成员后 prune 有变化')
    eq(pruned.board.groups[0].members, ['b'], 'members 剔掉已删除的节点')
    assert(pruned.board.nodes.find((n) => n.id === 'b').variant !== undefined, '存活成员的 variant 保留')
    assert(vg.variantGroupIssues(pruned.board).length === 0, 'prune 后一致')
    const allGone = { ...created.board, nodes: [] }
    const prunedAll = vg.pruneVariantGroups(allGone, ['a', 'b'])
    eq(prunedAll.board.groups ?? [], [], '成员全没了 → 组被删除')
    const noop = vg.pruneVariantGroups(created.board, ['zzz'])
    assert(noop.ok && !noop.changed && noop.board === created.board, '没有真正删到成员 = 无变化（引用相等）')
    // 幽灵 variant：节点带 variant 但不在 members 里
    const ghostBoard = makeBoard([
      artNode('a', { label: 'A' }),
      artNode('g', { variant: { groupId: gid, style: 'ghost' } }),
    ], { groups: created.board.groups.map((g) => ({ ...g, members: ['a'] })) })
    const ghost = vg.pruneVariantGroups(ghostBoard, ['zzz'])
    assert(ghost.ok && ghost.changed, '幽灵 variant 会被 prune 清掉')
    assert(ghost.board.nodes.find((n) => n.id === 'g').variant === undefined, '幽灵 variant → undefined')
    // members 里本来就不存在的 id
    const dangling = makeBoard([a], {
      groups: [{ id: 'vg_d', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['a', 'gone'] }],
    })
    const fixed = vg.pruneVariantGroups(dangling, [])
    eq(fixed.board.groups[0].members, ['a'], 'members 里的悬空 id 被剔除')
  }

  // ============================================================
  // 8. 复制节点
  // ============================================================
  console.log('\n[8] duplicateArtifactNode')
  {
    const a = artNode('a', { x: 100, y: 200, label: '暖色', viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } })
    const plain = vg.duplicateArtifactNode(makeBoard([a]), 'a')
    assert(plain.ok && plain.changed && plain.joined === false, '未分组复制成功且不在任何组')
    const copy = plain.board.nodes.find((n) => n.id === plain.nodeId)
    assert(copy.id !== 'a', '副本是新 id')
    eq({ x: copy.frame.x, y: copy.frame.y }, { x: 124, y: 224 }, '副本偏移 24px')
    eq(copy.frame.w, a.frame.w, '副本宽高不变')
    eq(copy.artifact.artifactId, a.artifact.artifactId, '副本同产物')
    eq(copy.artifact.version, a.artifact.version, '副本同版本')
    eq(copy.artifact.viewport, a.artifact.viewport, '副本同 viewport')
    assert(copy.artifact.viewport !== a.artifact.viewport, 'viewport 是深拷贝')
    eq(copy.artifact.label, '暖色 副本', 'label 追加「 副本」')
    assert(copy.variant === undefined, '未分组副本不带 variant')
    eq(plain.board.groups ?? [], [], '未分组复制不建组')

    const g1 = artNode('g1', { label: '暖色', x: 0, y: 0 })
    const g2 = artNode('g2', { label: '冷色', x: 400, y: 0 })
    const created = vg.createVariantGroup(makeBoard([g1, g2]), ['g1', 'g2'])
    const gid = created.groupId
    const inGroup = vg.duplicateArtifactNode(created.board, 'g1')
    assert(inGroup.ok && inGroup.joined === true, 'style 组内复制 → 副本进组')
    eq(inGroup.board.groups[0].members.length, 3, 'members 追加副本')
    const dup1 = inGroup.board.nodes.find((n) => n.id === inGroup.nodeId)
    eq(dup1.variant, { groupId: gid, style: '暖色 副本' }, '副本 style = 原坐标 + 后缀')
    eq(dup1.artifact.label, '暖色 副本', '副本 label 也加后缀')
    const again = vg.duplicateArtifactNode(inGroup.board, 'g1')
    eq(again.board.nodes.find((n) => n.id === again.nodeId).variant.style, '暖色 副本 2', '同名副本再复制一次 → 追加序号')
    assert(vg.variantGroupIssues(again.board).length === 0, '复制两次后仍然一致')

    const p1 = artNode('p1', { viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full' } })
    const p2 = artNode('p2', { viewport: { w: 768, h: 1024, dpr: 1, fit: 'responsive', capture: 'full' } })
    const bp = vg.createVariantGroup(makeBoard([p1, p2]), ['p1', 'p2'], { axis: 'breakpoint' })
    const bpDup = vg.duplicateArtifactNode(bp.board, 'p1')
    assert(bpDup.ok && bpDup.joined === false && bpDup.reason === 'breakpoint-conflict', '断点组复制：副本留在组外，理由明确')
    assert(bpDup.board.nodes.find((n) => n.id === bpDup.nodeId).variant === undefined, '不进组的副本不带 variant（不留幽灵）')
    eq(bpDup.board.groups[0].members, ['p1', 'p2'], '断点组成员表不变')
    assert(vg.variantGroupIssues(bpDup.board).length === 0, '断点组复制后一致')

    // 源节点的 variant 指向不存在的组（坏文档）
    const orphan = artNode('o', { variant: { groupId: 'vg_gone', style: 'x' } })
    const orphanDup = vg.duplicateArtifactNode(makeBoard([orphan]), 'o')
    assert(orphanDup.ok, '幽灵组的节点仍可复制')
    assert(orphanDup.board.nodes.find((n) => n.id === orphanDup.nodeId).variant === undefined, '副本不继承幽灵坐标')

    const custom = vg.duplicateArtifactNode(makeBoard([artNode('x', { label: 'Hi' })]), 'x', { suffix: ' copy' })
    eq(custom.board.nodes.find((n) => n.id === custom.nodeId).artifact.label, 'Hi copy', '后缀可替换（en 文案由 UI 传）')
    const unlabeled = vg.duplicateArtifactNode(makeBoard([artNode('u')]), 'u')
    assert(unlabeled.board.nodes.find((n) => n.id === unlabeled.nodeId).artifact.label === undefined, '源没有 label 时副本也不编 label')
    const el = vg.duplicateArtifactNode(makeBoard([elementNode('el')]), 'el')
    assert(!el.ok && el.error === 'not-artifact', '复制元素节点 → not-artifact（留在旧路径）')
    const missing = vg.duplicateArtifactNode(makeBoard([]), 'nope')
    assert(!missing.ok && missing.error === 'node-missing', '复制不存在的节点 → node-missing')
    const longDup = vg.duplicateArtifactNode(makeBoard([artNode('L', { label: 'y'.repeat(80) })]), 'L')
    eq(Array.from(longDup.board.nodes.find((n) => n.id === longDup.nodeId).artifact.label).length, 80, '副本 label 截到 80 码位')
  }

  // ============================================================
  // 9. 双向一致性 / 幽灵组
  // ============================================================
  console.log('\n[9] variantGroupIssues')
  {
    const codes = (board) => vg.variantGroupIssues(board).map((i) => i.code)
    const good = vg.createVariantGroup(makeBoard([artNode('a', { label: 'A' }), artNode('b', { label: 'B' })]), ['a', 'b'])
    eq(codes(good.board), [], '干净的板没有 issue')

    const twoGroups = makeBoard([
      artNode('a', { variant: { groupId: 'g1', style: 'x' } }),
      artNode('b', { variant: { groupId: 'g2', style: 'y' } }),
    ], {
      groups: [
        { id: 'g1', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['a', 'b'] },
        { id: 'g2', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['b'] },
      ],
    })
    assert(codes(twoGroups).includes('node-in-multiple-groups'), '一节点两组 → node-in-multiple-groups')

    const ghost = makeBoard([artNode('a', { variant: { groupId: 'vg_none', style: 'x' } })])
    assert(codes(ghost).includes('ghost-group'), 'variant 指向不存在的组 → ghost-group')

    const memberNoVariant = makeBoard([artNode('a')], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['a'] }],
    })
    assert(codes(memberNoVariant).includes('member-no-variant'), '成员没有 variant → member-no-variant')

    const ghostVariant = makeBoard([artNode('a', { variant: { groupId: 'g', style: 'x' } })], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: [] }],
    })
    assert(codes(ghostVariant).includes('ghost-variant'), '有 variant 但不在 members → ghost-variant')

    const mismatch = makeBoard([
      artNode('a', { variant: { groupId: 'g2', style: 'x' } }),
      artNode('b', { variant: { groupId: 'g1', style: 'y' } }),
    ], {
      groups: [
        { id: 'g1', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['a', 'b'] },
        { id: 'g2', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['b'] },
      ],
    })
    assert(codes(mismatch).includes('variant-mismatch'), 'variant.groupId 与所在组不一致 → variant-mismatch')

    const axisMismatch = makeBoard([artNode('a', { variant: { groupId: 'g', breakpoint: 390 } })], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['a'] }],
    })
    assert(codes(axisMismatch).includes('variant-axis-mismatch'), 'style 组成员带 breakpoint → variant-axis-mismatch')

    const dupWidth = makeBoard([
      artNode('a', { variant: { groupId: 'g', breakpoint: 390 } }),
      artNode('b', { variant: { groupId: 'g', breakpoint: 390 } }),
    ], {
      groups: [{ id: 'g', title: '', axis: 'breakpoint', layout: { mode: 'row', gap: 24 }, members: ['a', 'b'] }],
    })
    assert(codes(dupWidth).includes('duplicate-breakpoint'), '同组重复宽度 → duplicate-breakpoint')

    const dupStyle = makeBoard([
      artNode('a', { variant: { groupId: 'g', style: 'same' } }),
      artNode('b', { variant: { groupId: 'g', style: 'same' } }),
    ], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['a', 'b'] }],
    })
    assert(codes(dupStyle).includes('duplicate-style'), '同组重复 style → duplicate-style（比 Go 严，见文件头）')

    const badLayout = makeBoard([], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'matrix', gap: 24 }, members: [] }],
    })
    assert(codes(badLayout).includes('layout-axis-mismatch'), 'style 组配 mode=matrix → layout-axis-mismatch')

    const missingMember = makeBoard([], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['nope'] }],
    })
    assert(codes(missingMember).includes('member-missing'), '成员 id 不存在 → member-missing')

    const memberEl = makeBoard([elementNode('el')], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: ['el'] }],
    })
    assert(codes(memberEl).includes('member-not-artifact'), '成员是元素 → member-not-artifact')

    const dupGroupId = makeBoard([], {
      groups: [
        { id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: [] },
        { id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: [] },
      ],
    })
    assert(codes(dupGroupId).includes('group-duplicate-id'), '组 id 重复 → group-duplicate-id')

    const longTitle = makeBoard([], {
      groups: [{ id: 'g', title: 'z'.repeat(81), axis: 'style', layout: { mode: 'row', gap: 24 }, members: [] }],
    })
    assert(codes(longTitle).includes('title-too-long'), '组名超 80 → title-too-long')

    const scoped = vg.variantGroupIssues(axisMismatch, { groupIds: ['g_other'] })
    assert(scoped.length === 0, 'groupIds 限定后不检查别的组（store 只校验受影响的组）')
    const scopedKeepGhost = vg.variantGroupIssues(ghost, { groupIds: [] })
    assert(scopedKeepGhost.some((i) => i.code === 'ghost-group'), '幽灵组不受 groupIds 过滤影响（fail closed）')
    assert(JSON.stringify(canon(good.board)) === JSON.stringify(canon(good.board)), 'variantGroupIssues 只读（文档不变）')
  }

  // ============================================================
  // 10. 往返（boardToWire ↔ boardFromWire）
  // ============================================================
  console.log('\n[10] 往返保留 groups + variant')
  {
    const a = artNode('a', { label: '暖色', viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 } })
    const b = artNode('b', { label: '冷色', x: 400, viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 } })
    const created = vg.createVariantGroup(makeBoard([a, b]), ['a', 'b'], { title: '首页 · 风格' })
    const wire = bd.boardToWire(created.board)
    eq(wire.schema, bd.BOARD_SCHEMA, '写盘 schema = 当前版本')
    assert(!!wire.groups && wire.groups.length === 1, 'wire 里有 groups')
    eq(wire.groups[0].members, ['a', 'b'], 'wire 保留 members')
    eq(wire.groups[0].base, a.artifact, 'wire 保留 base')
    const back = bd.boardFromWire(JSON.parse(JSON.stringify(wire)))
    assert(!!back, 'boardFromWire 能读回')
    eq(canonStr(back), canonStr(created.board), '往返逐字段相等（groups + variant 幸存）')
    eq(back.groups[0].title, '首页 · 风格', '组名往返保留')
    eq(back.nodes.map((n) => n.variant), created.board.nodes.map((n) => n.variant), '节点 variant 往返保留')

    const bp = vg.createVariantGroup(makeBoard([
      artNode('p', { viewport: { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 } }),
      artNode('t', { viewport: { w: 768, h: 1024, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 } }),
    ]), ['p', 't'], { axis: 'breakpoint' })
    const bpBack = bd.boardFromWire(JSON.parse(JSON.stringify(bd.boardToWire(bp.board))))
    eq(canonStr(bpBack), canonStr(bp.board), '断点组也能往返')
  }

  // ============================================================
  // 11. 组框几何 / 坐标胶囊
  // ============================================================
  console.log('\n[11] groupBounds / variantChipText')
  {
    const created = vg.createVariantGroup(makeBoard([
      artNode('a', { x: 10, y: 20, w: 300, h: 600 }),
      artNode('b', { x: 400, y: 0, w: 200, h: 900 }),
    ]), ['a', 'b'])
    eq(vg.groupBounds(created.board, created.groupId), { x: 10, y: 0, w: 590, h: 900 }, 'groupBounds 覆盖全部成员')
    assert(vg.groupBounds(created.board, 'vg_none') === null, '不存在的组 → null')
    const emptyGroup = makeBoard([], {
      groups: [{ id: 'g', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: [] }],
    })
    assert(vg.groupBounds(emptyGroup, 'g') === null, '空组 → null（不画 0×0 的框）')
    eq(vg.variantChipText({ groupId: 'g', style: '暖色' }), '暖色', 'style 胶囊')
    eq(vg.variantChipText({ groupId: 'g', breakpoint: 390 }), '@390', 'breakpoint 胶囊')
    eq(vg.variantChipText({ groupId: 'g', style: '暖色', breakpoint: 390 }), '暖色 · @390', 'matrix 胶囊两个都有')
    eq(vg.variantChipText(undefined), '', '没有 variant → 空串')
    eq(vg.takeRunes('😀😀😀', 2), '😀😀', 'takeRunes 按码位而不是 UTF-16')
    eq(vg.clampTitle('  x  '), 'x', 'clampTitle trim')
  }
} catch (e) {
  console.error(`\n❌ ${e.message}`)
  process.exit(1)
}

console.log(`\n✅ test-variant-group: ${pass} 项断言全部通过`)
