#!/usr/bin/env node
// 断点矩阵纯模型的验收（P2-B，计划 §2.3 / §2.6 / §3.2.1 矩阵来源 / §3.6.6 / §5.4-1）。
//
// 钉住五件事：
//   ① 列的选择：现有宽度优先，不足用 390/744/1280/1440 补齐（已有跳过）、高度取
//      "同宽度成员 → 最近设备预设 → 900"、去重升序；
//   ② 展开：行 = 风格，列 = 断点；每行复用同一份 artifact 引用（只换视口宽高）；已存在
//      的 (style, width) 复用不重建；members 行优先；输入文档不变；
//   ③ 整理：列=断点升序、行=风格首现序，列宽/行高取该列/行的最大值，gap 生效，
//      **只改 x/y 不改 w/h**；
//   ④ 错误码：group-missing / axis-unsupported / already-matrix / no-style /
//      duplicate-cell / invalid-width / member-missing；
//   ⑤ Go 一致性：`axis=matrix` + `layout.mode=matrix`，每个成员 style 非空且 breakpoint
//      是 >0 的整数；经 boardToWire 往返后仍是同一份（线上形状）。
//
// 用法：cd desktop/app && npm run test:variant-matrix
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

const dir = mkdtempSync(join(tmpdir(), 'variant-matrix-'))
await build({
  entryPoints: [
    join(__dirname, '../src/lib/board.ts'),
    join(__dirname, '../src/lib/variantGroup.ts'),
    join(__dirname, '../src/lib/variantMatrix.ts'),
  ],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir: dir,
  outExtension: { '.js': '.cjs' },
  logLevel: 'silent',
})
const board = require(join(dir, 'board.cjs'))
const vg = require(join(dir, 'variantGroup.cjs'))
const vm = require(join(dir, 'variantMatrix.cjs'))

// —— 夹具 ——
function artNode(id, opts = {}) {
  const vp = opts.viewport === null
    ? null
    : { w: 390, h: 844, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0, ...(opts.viewport ?? {}) }
  return {
    id,
    kind: 'artifact',
    frame: { x: opts.x ?? 0, y: opts.y ?? 0, w: opts.w ?? 320, h: opts.h ?? 600 },
    artifact: {
      artifactId: opts.artifactId ?? `art_${id}`,
      version: opts.version ?? 1,
      entry: opts.entry ?? `artifacts/${id}/index.html`,
      display: 'snapshot',
      ...(vp ? { viewport: vp } : {}),
      ...(opts.label !== undefined ? { label: opts.label } : {}),
    },
    ...(opts.variant !== undefined ? { variant: opts.variant } : {}),
  }
}

function elNode(id) {
  return { id, kind: 'card', type: 'card', x: 0, y: 0, w: 10, h: 10, tone: 'neutral', title: '', body: '' }
}

function makeBoard(nodes, groups = []) {
  return { schema: 2, id: 'bd_1', title: '板', nodes, edges: [], ...(groups.length ? { groups } : {}) }
}

function styleGroup(members, extra = {}) {
  return { id: 'vg_a', title: '风格组', axis: 'style', layout: { mode: 'row', gap: 24 }, members, ...extra }
}

function matrixGroup(members, extra = {}) {
  return { id: 'vg_a', title: '矩阵', axis: 'matrix', layout: { mode: 'matrix', gap: 24 }, members, ...extra }
}

const clone = (v) => JSON.parse(JSON.stringify(v))
const w = (node) => node.artifact.viewport.w
const h = (node) => node.artifact.viewport.h
const byId = (doc, id) => doc.nodes.find((n) => n.id === id)

try {
  // ============================================================
  // 1. matrixBreakpoints —— 列怎么选
  // ============================================================
  console.log('\n[1] matrixBreakpoints：列与高度')
  {
    const a = artNode('a', { variant: { groupId: 'vg_a', style: '暖色' }, viewport: { w: 390, h: 844 } })
    const b = artNode('b', { variant: { groupId: 'vg_a', style: '冷色' }, viewport: { w: 1440, h: 900 } })
    const g = styleGroup(['a', 'b'])
    const cols = vm.matrixBreakpoints(makeBoard([a, b], [g]), g)
    eq(cols.map((c) => c.w), [390, 744, 1280, 1440], '已有 390/1440 → 补 744/1280，升序去重')
    eq(cols[0].h, 844, '同宽度已有成员 → 用它自己的视口高（844，不是预设 852）')
    eq(cols[3].h, 900, '同宽度已有成员 1440 → 用它自己的视口高 900')
    eq(cols[1].h, 1133, '补齐的 744 → 最近的 iPad mini 预设高 1133')
    eq(cols[2].h, 800, '补齐的 1280 → 最近的 Laptop 预设高 800')
    assert(cols.length === 4, '默认恰好 4 列')
    assert(new Set(cols.map((c) => c.w)).size === 4, '列宽不重复')

    // 已有 3 个 → 只补 1 个（768 不在默认表里，所以补 1280）
    const c = artNode('c', { variant: { groupId: 'vg_a', style: '中性' }, viewport: { w: 768, h: 1024 } })
    const board3 = makeBoard([a, b, c], [styleGroup(['a', 'b', 'c'])])
    const cols3 = vm.matrixBreakpoints(board3, styleGroup(['a', 'b', 'c']))
    eq(cols3.map((x) => x.w), [390, 744, 768, 1440], '已有 3 个宽度 → 只补默认表里第一个缺的（744）')
    eq(cols3.find((x) => x.w === 768).h, 1024, '768 这一列用成员自己的 1024，不按预设猜')
    eq(cols3.find((x) => x.w === 744).h, 1133, '补齐的 744 取 iPad mini 预设高')

    // 没有成员 → 4 个默认列，高度全取预设
    const empty = vm.matrixBreakpoints(makeBoard([]), styleGroup([]))
    eq(empty.map((x) => x.w), [390, 744, 1280, 1440], '空组 → 4 个默认列')
    eq(empty.map((x) => x.h), [852, 1133, 800, 900], '空组高度全取设备预设')

    // 去重：两个成员同宽只出一列
    const d1 = artNode('d1', { variant: { groupId: 'vg_a', style: 'A' }, viewport: { w: 744, h: 1133 } })
    const d2 = artNode('d2', { variant: { groupId: 'vg_a', style: 'B' }, viewport: { w: 744, h: 1133 } })
    const colsDup = vm.matrixBreakpoints(makeBoard([d1, d2], [styleGroup(['d1', 'd2'])]), styleGroup(['d1', 'd2']))
    eq(colsDup.filter((x) => x.w === 744).length, 1, '两个成员同宽 → 只出一列')
    eq(colsDup.length, 4, '同宽去重后仍然补齐到 4 列')

    // 已有宽度 > 4：全部保留（不丢列，详见文件头"更严"②）
    const nodes5 = [390, 744, 1280, 1440, 1024].map((width, i) =>
      artNode(`m${i}`, { variant: { groupId: 'vg_a', style: `s${i}` }, viewport: { w: width, h: 800 } }))
    const cols5 = vm.matrixBreakpoints(
      makeBoard(nodes5, [styleGroup(nodes5.map((n) => n.id))]),
      styleGroup(nodes5.map((n) => n.id)),
    )
    eq(cols5.map((x) => x.w), [390, 744, 1024, 1280, 1440], '已有 5 个宽度 → 5 列全保留（不砍列）')

    // columns / widths 选项
    const two = vm.matrixBreakpoints(makeBoard([]), styleGroup([]), { columns: 2 })
    eq(two.map((x) => x.w), [390, 744], 'columns:2 → 只取最小的两列')
    const custom = vm.matrixBreakpoints(makeBoard([]), styleGroup([]), { widths: [1024, 360, 1280], columns: 3 })
    eq(custom.map((x) => x.w), [360, 1024, 1280], '自定义候选宽度按升序补齐（输入顺序无关）')
    eq(custom.length, 3, '自定义候选 + columns:3 → 3 列')

    // 无 viewport 的旧节点：宽度取 frame.w，高度取 frame.h
    const legacy = artNode('L', { variant: { groupId: 'vg_a', style: '旧' }, viewport: null, w: 500, h: 700 })
    const colsLegacy = vm.matrixBreakpoints(makeBoard([legacy], [styleGroup(['L'])]), styleGroup(['L']))
    assert(colsLegacy.some((x) => x.w === 500), '没有 viewport 的成员用 frame.w 当宽度')
    eq(colsLegacy.find((x) => x.w === 500).h, 700, '没有 viewport 的成员用 frame.h 当高度')

    // 非法宽度被跳过（frame.w 为 0），其余照常
    const zero = artNode('Z', { variant: { groupId: 'vg_a', style: '零' }, viewport: null, w: 0, h: 0 })
    const colsZero = vm.matrixBreakpoints(makeBoard([zero], [styleGroup(['Z'])]), styleGroup(['Z']))
    eq(colsZero.map((x) => x.w), [390, 744, 1280, 1440], '非法宽度（0）被跳过，仍补满 4 列')
  }

  // ============================================================
  // 2. expandStyleGroupToMatrix —— 2 行 × 4 列
  // ============================================================
  console.log('\n[2] expandStyleGroupToMatrix：2 行 × 4 列 = 8 个节点')
  const expanded = (() => {
    const a = artNode('n_a', {
      x: 100, y: 200, label: '暖色', variant: { groupId: 'vg_a', style: '暖色' }, viewport: { w: 390, h: 844 },
    })
    const b = artNode('n_b', {
      x: 468, y: 200, label: '冷色', variant: { groupId: 'vg_a', style: '冷色' }, viewport: { w: 390, h: 844 },
    })
    const g = styleGroup(['n_a', 'n_b'], { base: { artifactId: 'art_n_a', version: 1, entry: 'artifacts/n_a/index.html' } })
    const doc = makeBoard([a, b, elNode('card1')], [g])
    const before = clone(doc)
    const r = vm.expandStyleGroupToMatrix(doc, 'vg_a')
    assert(r.ok, '展开成功')
    assert(r.changed === true, '展开 = changed:true（axis 变了）')
    eq(r.added, 6, '新增 6 个节点（8 格 - 2 个复用）')
    eq(r.reused, 2, '复用 2 个既有成员')
    eq(r.columns, [390, 744, 1280, 1440], '返回的列 = 4 个断点宽度')
    eq(clone(doc), before, '**输入文档不变**（纯函数）')
    eq(r.board.nodes.length, 9, '原 2 节点 + 6 新节点 + 1 卡片 = 9')
    eq(r.board.groups.length, 1, '组仍然是 1 个（没有新建组）')
    const grp = r.board.groups[0]
    eq(grp.axis, 'matrix', 'group.axis → matrix')
    eq(grp.layout, { mode: 'matrix', gap: 24 }, 'layout → {mode:matrix, gap:24}')
    eq(grp.members.length, 8, 'members 有 8 个（行优先，卡片不在里面）')
    eq(grp.title, '风格组', '组名保留')
    eq(grp.base.artifactId, 'art_n_a', 'base 保留既有引用')
    eq(vg.variantGroupIssues(r.board).length, 0, '展开后 variantGroupIssues 干净')
    assert(vm.matrixIssue(r.board, 'vg_a') === null, '展开后 matrixIssue 干净（满格）')
    eq(r.board.nodes.filter((n) => n.kind === 'artifact').length, 8, 'artifact 节点 = 8')
    eq(r.board.nodes.filter((n) => n.kind === 'card').length, 1, '卡片原样保留')
    return { doc, r, grp }
  })()

  {
    const { r, grp } = expanded
    const cells = grp.members.map((id) => byId(r.board, id))
    assert(cells.every((n) => n && n.kind === 'artifact'), 'members 里每个 id 都能解析到 artifact 节点')
    assert(cells.every((n) => n.variant && n.variant.groupId === 'vg_a'), '每格 variant.groupId = 组 id')
    assert(cells.every((n) => typeof n.variant.style === 'string' && n.variant.style.length > 0), '每格 style 非空')
    assert(cells.every((n) => Number.isInteger(n.variant.breakpoint) && n.variant.breakpoint > 0), '每格 breakpoint 是 >0 整数')
    eq(cells.map((n) => n.variant.style), ['暖色', '暖色', '暖色', '暖色', '冷色', '冷色', '冷色', '冷色'], 'members 行优先（暖色 4 格后冷色 4 格）')
    eq(cells.map((n) => n.variant.breakpoint), [390, 744, 1280, 1440, 390, 744, 1280, 1440], '每行的列按断点升序')

    const rowWarm = cells.slice(0, 4)
    const rowCool = cells.slice(4)
    assert(rowWarm.every((n) => n.artifact.artifactId === 'art_n_a'), '第 1 行 4 格都是同一个 artifactId')
    assert(rowCool.every((n) => n.artifact.artifactId === 'art_n_b'), '第 2 行 4 格都是同一个 artifactId')
    assert(rowWarm.every((n) => n.artifact.version === 1), '第 1 行 4 格版本相同（pinned v1）')
    assert(rowWarm.every((n) => n.artifact.entry === 'artifacts/n_a/index.html'), '第 1 行 4 格 entry 相同')
    assert(rowWarm.every((n) => n.artifact.label === '暖色'), '第 1 行 4 格 label 相同')
    assert(rowWarm.every((n) => n.artifact.display === 'snapshot'), '第 1 行 4 格 display 相同')
    eq(rowWarm.map(w), [390, 744, 1280, 1440], '第 1 行视口宽 = 四列宽')
    eq(rowCool.map(w), [390, 744, 1280, 1440], '第 2 行视口宽 = 四列宽')
    eq(rowWarm.map(h), [844, 1133, 800, 900], '第 1 行视口高 = 每列的高（同宽成员 844 优先）')
    eq(rowCool.map(h), [844, 1133, 800, 900], '第 2 行视口高同样按列')
    eq(rowWarm[1].artifact.viewport.dpr, 1, '新格子沿用源的 dpr')
    eq(rowWarm[1].artifact.viewport.capture, 'full', '新格子沿用源的 capture')
    eq(rowWarm[1].artifact.viewport.fit, 'responsive', '新格子沿用源的 fit')

    // 复用：原节点 id 还在，没有被复制一份
    const reusedIds = r.board.nodes.filter((n) => n.kind === 'artifact').map((n) => n.id)
    assert(reusedIds.includes('n_a') && reusedIds.includes('n_b'), '原有节点 id 仍存在（复用而非重建）')
    const reusedA = byId(r.board, 'n_a')
    eq(reusedA.variant.breakpoint, 390, '原成员补上了 breakpoint 坐标')
    eq(reusedA.variant.style, '暖色', '原成员 style 坐标不变')
    eq(reusedA.frame.x, 100, '原成员排在第 1 列（x = 组左边界）')
    eq(reusedA.frame.y, 200, '原成员排在第 1 行（y = 组上边界）')
    eq(reusedA.frame.w, 320, '复用成员保持自己的 w（宽度不改）')
    eq(reusedA.frame.h, 600, '复用成员保持自己的 h')

    // 新节点 id 前缀
    const newIds = reusedIds.filter((id) => id !== 'n_a' && id !== 'n_b')
    eq(newIds.length, 6, '新节点 6 个')
    assert(newIds.every((id) => id.startsWith('n_')), '新节点 id 形如 n_...')

    // 初始尺寸 = defaultArtifactFrameSize(列视口)，随后只有 x/y 被整理改过
    const warm1280 = rowWarm[2]
    const size1280 = board.defaultArtifactFrameSize({ w: 1280, h: 800, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 })
    eq({ w: warm1280.frame.w, h: warm1280.frame.h }, size1280, '新格子 frame 尺寸 = defaultArtifactFrameSize(视口)')
    const size1440 = board.defaultArtifactFrameSize({ w: 1440, h: 900, dpr: 1, fit: 'responsive', capture: 'full', scrollY: 0 })
    eq({ w: rowWarm[3].frame.w, h: rowWarm[3].frame.h }, size1440, '1440 列同样按首帧规则给尺寸')

    // 整理后的几何：列 gap 24、行 gap 24、列宽取该列最大、行高取该行最大
    const colWidths = [0, 1, 2, 3].map((i) => Math.max(rowWarm[i].frame.w, rowCool[i].frame.w))
    eq(colWidths, [320, 400, 400, 400], '列宽 = 该列成员 frame.w 最大值')
    const xs = [rowWarm[0].frame.x, rowWarm[1].frame.x, rowWarm[2].frame.x, rowWarm[3].frame.x]
    eq(xs, [100, 100 + 320 + 24, 100 + 320 + 24 + 400 + 24, 100 + 320 + 24 + 400 + 24 + 400 + 24], '列 x 按 gap 24 依次排开')
    eq(rowCool.map((n) => n.frame.x), xs, '两行的 x 完全对齐（同一列同一 x）')
    const rowHeight0 = Math.max(...rowWarm.map((n) => n.frame.h))
    eq(rowHeight0, 609, '第 1 行高 = 该行最大 h（744 列的 609）')
    eq(rowCool[0].frame.y, 200 + rowHeight0 + 24, '第 2 行 y = 第 1 行锚点 + 行高 + gap 24')
    assert(rowWarm.every((n) => n.frame.y === 200), '第 1 行所有格子 y 相同')
    assert(rowCool.every((n) => n.frame.y === rowCool[0].frame.y), '第 2 行所有格子 y 相同')

    // 展开前的组包围盒 = 展开后的左上角（不把用户摆好的位置拽到原点）
    eq([rowWarm[0].frame.x, rowWarm[0].frame.y], [100, 200], '左上角仍是展开前组包围盒的左上角（未跳到 0/0）')
  }

  // ============================================================
  // 3. 复用 / 不同列宽的行 / 原地不改
  // ============================================================
  console.log('\n[3] 复用与不同宽度的行')
  {
    // 两个风格本来就在不同宽度：各自复用自己那一格，缺的补齐
    const a = artNode('x', { x: 0, y: 0, label: 'A', variant: { groupId: 'vg_a', style: 'A' }, viewport: { w: 390, h: 844 } })
    const b = artNode('y', { x: 400, y: 0, label: 'B', variant: { groupId: 'vg_a', style: 'B' }, viewport: { w: 1440, h: 900 } })
    const doc = makeBoard([a, b], [styleGroup(['x', 'y'])])
    const before = clone(doc)
    const r = vm.expandStyleGroupToMatrix(doc, 'vg_a')
    assert(r.ok, '不同起始宽度的风格组也能展开')
    eq(r.added, 6, '新增 6 个（每行 3 个）')
    eq(r.reused, 2, '复用 2 个')
    eq(clone(doc), before, '输入文档不变（再次确认）')
    const grp = r.board.groups[0]
    eq(grp.members.length, 8, '仍然 8 个成员')
    const cells = grp.members.map((id) => byId(r.board, id))
    eq(cells[0].id, 'x', '第 1 行第 1 列复用 x')
    assert(cells[4].id !== 'y', '第 2 行第 1 列是新节点（y 本来在 1440 列）')
    eq(cells[7].id, 'y', '第 2 行第 4 列复用 y')
    eq(cells[7].artifact.viewport.w, 1440, 'y 仍是 1440 宽（没被改成默认列）')
    eq(new Set(cells.map((n) => `${n.variant.style}|${n.variant.breakpoint}`)).size, 8, '8 个格子互不重复')
    assert(vm.matrixIssue(r.board, 'vg_a') === null, '满格且一致')
    eq(vg.variantGroupIssues(r.board).length, 0, 'variantGroupIssues 也干净')

    // 展开时的源引用不共享对象（改新节点的 viewport 不影响源）
    const first = cells[1]
    const second = cells[0]
    assert(first.artifact.viewport !== second.artifact.viewport, '新格子的 viewport 不与源共享对象')

    // 再次展开同一个组 → already-matrix
    const again = vm.expandStyleGroupToMatrix(r.board, 'vg_a')
    assert(!again.ok && again.error === 'already-matrix', '已经是矩阵 → already-matrix（不重复加节点）')
  }

  // ============================================================
  // 4. arrangeMatrixGroup —— 只改 x/y，列宽/行高取最大
  // ============================================================
  console.log('\n[4] arrangeMatrixGroup：二维归位')
  {
    const mk = (id, style, bp, frame) => artNode(id, { ...frame, variant: { groupId: 'vg_a', style, breakpoint: bp } })
    const nodes = [
      mk('a390', 'A', 390, { x: 500, y: 500, w: 300, h: 400 }),
      mk('a744', 'A', 744, { x: 0, y: 0, w: 310, h: 410 }),
      mk('a1280', 'A', 1280, { x: 0, y: 0, w: 320, h: 420 }),
      mk('a1440', 'A', 1440, { x: 0, y: 0, w: 330, h: 430 }),
      mk('b390', 'B', 390, { x: 0, y: 0, w: 300, h: 440 }),
      mk('b744', 'B', 744, { x: 0, y: 0, w: 310, h: 450 }),
      mk('b1280', 'B', 1280, { x: 0, y: 0, w: 320, h: 460 }),
      mk('b1440', 'B', 1440, { x: 0, y: 0, w: 330, h: 470 }),
    ]
    const doc = makeBoard(nodes, [matrixGroup(nodes.map((n) => n.id))])
    const before = clone(doc)
    const r = vm.arrangeMatrixGroup(doc, 'vg_a')
    assert(r.ok && r.changed, '整理成功且 has change')
    eq(clone(doc), before, '整理不原地改输入')
    const at = (id) => byId(r.board, id).frame
    eq([at('a390').x, at('a744').x, at('a1280').x, at('a1440').x], [0, 324, 658, 1002], 'x = Σ(前列宽 + 24)')
    eq([at('b390').x, at('b744').x, at('b1280').x, at('b1440').x], [0, 324, 658, 1002], '同一列同一 x（两行对齐）')
    eq([at('a390').y, at('a744').y, at('a1280').y, at('a1440').y], [0, 0, 0, 0], '第 1 行 y = 0')
    eq([at('b390').y, at('b744').y, at('b1280').y, at('b1440').y], [454, 454, 454, 454], '第 2 行 y = 行高 430 + 24')
    eq([at('a390').w, at('a390').h], [300, 400], '保持自己的 w/h（不只改位置）')
    eq([at('b1440').w, at('b1440').h], [330, 470], '第 2 行最后一格也保持 w/h')
    eq([at('a390').y, at('a390').x], [0, 0], '原在 500/500 的成员被拉回矩阵网格')

    const grid = vm.matrixGrid(r.board, 'vg_a')
    eq(grid.columns, [390, 744, 1280, 1440], 'matrixGrid.columns = 断点升序')
    eq(grid.rows, ['A', 'B'], 'matrixGrid.rows = 风格首现序')
    eq(grid.colWidths, [300, 310, 320, 330], 'matrixGrid.colWidths = 每列最大 w')
    eq(grid.rowHeights, [430, 470], 'matrixGrid.rowHeights = 每行最大 h')
    eq(grid.bounds, { x: 0, y: 0, w: 1002 + 330, h: 454 + 470 }, 'matrixGrid.bounds = 组包围盒')
    eq(grid.cells.length, 8, 'matrixGrid.cells = 8 格')

    // 幂等：再整理一次不再产生变化
    const again = vm.arrangeMatrixGroup(r.board, 'vg_a')
    assert(again.ok && again.changed === false, '再整理一次 → changed:false（不记空历史）')
    assert(again.board === r.board, '无改动时返回入参本身（引用相等）')

    // gap 来自 layout.gap
    const wide = makeBoard(nodes, [matrixGroup(nodes.map((n) => n.id), { layout: { mode: 'matrix', gap: 40 } })])
    const wr = vm.arrangeMatrixGroup(wide, 'vg_a')
    eq(byId(wr.board, 'a744').frame.x, 300 + 40, 'layout.gap=40 → 第 2 列 x = 300 + 40')

    // 显式 origin
    const shifted = vm.arrangeMatrixGroup(doc, 'vg_a', { origin: { x: 1000, y: 2000 } })
    eq([byId(shifted.board, 'a390').frame.x, byId(shifted.board, 'a390').frame.y], [1000, 2000], 'opts.origin 覆盖锚点')
    eq(byId(shifted.board, 'b390').frame.y, 2000 + 430 + 24, 'origin 下第 2 行仍按行高 + gap')

    // 缺格（删掉一个成员）仍能整理：剩下的格子归位，空出一格
    const holed = makeBoard(nodes.filter((n) => n.id !== 'a744'), [
      matrixGroup(nodes.map((n) => n.id).filter((id) => id !== 'a744')),
    ])
    const hr = vm.arrangeMatrixGroup(holed, 'vg_a')
    assert(hr.ok, '缺一格仍能整理（删格子是用户操作，不是坏数据）')
    eq(byId(hr.board, 'a1280').frame.x, 658, '缺格不改变其它列的位置（列宽仍按存在的成员算）')
    assert(vm.matrixIssue(hr.board, 'vg_a') === 'grid-hole', '缺格在 matrixIssue 里报 grid-hole（Go 允许，仅提示）')
  }

  // ============================================================
  // 5. 错误码
  // ============================================================
  console.log('\n[5] 错误码')
  {
    const miss = vm.expandStyleGroupToMatrix(makeBoard([]), 'vg_none')
    assert(!miss.ok && miss.error === 'group-missing', '组不存在 → group-missing')

    const bpNodes = [
      artNode('p', { variant: { groupId: 'vg_a', breakpoint: 390 }, viewport: { w: 390, h: 844 } }),
      artNode('q', { variant: { groupId: 'vg_a', breakpoint: 744 }, viewport: { w: 744, h: 1133 } }),
    ]
    const bpDoc = makeBoard(bpNodes, [{ id: 'vg_a', title: '', axis: 'breakpoint', layout: { mode: 'row', gap: 24 }, members: ['p', 'q'] }])
    const bpRes = vm.expandStyleGroupToMatrix(bpDoc, 'vg_a')
    assert(!bpRes.ok && bpRes.error === 'axis-unsupported', '断点组 → axis-unsupported（列已有、行没有）')
    eq(clone(bpDoc), makeBoard(bpNodes, [{ id: 'vg_a', title: '', axis: 'breakpoint', layout: { mode: 'row', gap: 24 }, members: ['p', 'q'] }]), '失败时文档一点没动')

    const mtx = makeBoard([], [matrixGroup([])])
    const mtxRes = vm.expandStyleGroupToMatrix(mtx, 'vg_a')
    assert(!mtxRes.ok && mtxRes.error === 'already-matrix', 'matrix 组 → already-matrix')

    const emptyStyle = makeBoard([], [styleGroup([])])
    const noStyle = vm.expandStyleGroupToMatrix(emptyStyle, 'vg_a')
    assert(!noStyle.ok && noStyle.error === 'no-style', '空风格组 → no-style（没有行可展开）')

    const dupStyleDoc = makeBoard([
      artNode('d1', { variant: { groupId: 'vg_a', style: '同名' } }),
      artNode('d2', { variant: { groupId: 'vg_a', style: '同名' } }),
    ], [styleGroup(['d1', 'd2'])])
    const dupStyle = vm.expandStyleGroupToMatrix(dupStyleDoc, 'vg_a')
    assert(!dupStyle.ok && dupStyle.error === 'duplicate-cell', '两行同名风格 → duplicate-cell（格子会重合）')

    const badWidthDoc = makeBoard([
      artNode('w1', { variant: { groupId: 'vg_a', style: '宽' }, viewport: null, w: 0, h: 0 }),
    ], [styleGroup(['w1'])])
    const badWidth = vm.expandStyleGroupToMatrix(badWidthDoc, 'vg_a')
    assert(!badWidth.ok && badWidth.error === 'invalid-width', '成员没有可用的断点宽度 → invalid-width')

    const missingMemberDoc = makeBoard([], [styleGroup(['ghost'])])
    const missingMember = vm.expandStyleGroupToMatrix(missingMemberDoc, 'vg_a')
    assert(!missingMember.ok && missingMember.error === 'member-missing', 'members 里有不存在的 id → member-missing')

    // arrange 的错误码
    const notMatrix = vm.arrangeMatrixGroup(makeBoard([], [styleGroup([])]), 'vg_a')
    assert(!notMatrix.ok && notMatrix.error === 'axis-unsupported', 'arrange 非 matrix 组 → axis-unsupported')
    const arrMissing = vm.arrangeMatrixGroup(makeBoard([], [matrixGroup([])]), 'vg_a')
    assert(!arrMissing.ok && arrMissing.error === 'no-style', 'arrange 空矩阵 → no-style')
    const arrGhost = vm.arrangeMatrixGroup(makeBoard([], [matrixGroup(['ghost'])]), 'vg_a')
    assert(!arrGhost.ok && arrGhost.error === 'member-missing', 'arrange 悬空成员 → member-missing')
    const dupCells = makeBoard([
      artNode('c1', { variant: { groupId: 'vg_a', style: 'X', breakpoint: 390 } }),
      artNode('c2', { variant: { groupId: 'vg_a', style: 'X', breakpoint: 390 } }),
    ], [matrixGroup(['c1', 'c2'])])
    const arrDup = vm.arrangeMatrixGroup(dupCells, 'vg_a')
    assert(!arrDup.ok && arrDup.error === 'duplicate-cell', 'arrange 同一格两次 → duplicate-cell（不静默叠放）')
    const arrBadBp = makeBoard([
      artNode('bp', { variant: { groupId: 'vg_a', style: 'X', breakpoint: 390.5 } }),
    ], [matrixGroup(['bp'])])
    const arrBad = vm.arrangeMatrixGroup(arrBadBp, 'vg_a')
    assert(!arrBad.ok && arrBad.error === 'invalid-width', 'arrange 断点非整数 → invalid-width')
    const arrNoStyle = makeBoard([
      artNode('ns', { variant: { groupId: 'vg_a', breakpoint: 390 } }),
    ], [matrixGroup(['ns'])])
    const arrNo = vm.arrangeMatrixGroup(arrNoStyle, 'vg_a')
    assert(!arrNo.ok && arrNo.error === 'no-style', 'arrange 成员缺 style → no-style')
    const arrMissingGroup = vm.arrangeMatrixGroup(makeBoard([]), 'vg_none')
    assert(!arrMissingGroup.ok && arrMissingGroup.error === 'group-missing', 'arrange 组不存在 → group-missing')
  }

  // ============================================================
  // 6. matrixCellOf / matrixGrid / matrixIssue
  // ============================================================
  console.log('\n[6] 只读校验与网格快照')
  {
    eq(vm.matrixCellOf(artNode('c', { variant: { groupId: 'g', style: 'A', breakpoint: 390 } })), { style: 'A', breakpoint: 390 }, 'matrixCellOf 双坐标齐全 → 坐标')
    assert(vm.matrixCellOf(artNode('c', { variant: { groupId: 'g', style: 'A' } })) === null, 'matrixCellOf 缺 breakpoint → null')
    assert(vm.matrixCellOf(artNode('c', { variant: { groupId: 'g', breakpoint: 390 } })) === null, 'matrixCellOf 缺 style → null')
    assert(vm.matrixCellOf(artNode('c', { variant: { groupId: 'g', style: 'A', breakpoint: 0 } })) === null, 'matrixCellOf breakpoint=0 → null')
    assert(vm.matrixCellOf(artNode('c', { variant: { groupId: 'g', style: 'A', breakpoint: -390 } })) === null, 'matrixCellOf 负 breakpoint → null')
    assert(vm.matrixCellOf(elNode('el')) === null, 'matrixCellOf 元素节点 → null')
    assert(vm.matrixCellOf(undefined) === null, 'matrixCellOf undefined → null')
    eq(vm.matrixCellOf(artNode('c', { variant: { groupId: 'g', style: '  空格  ', breakpoint: 390 } })), { style: '空格', breakpoint: 390 }, 'matrixCellOf 去首尾空格')

    assert(vm.matrixGrid(makeBoard([]), 'vg_none') === null, 'matrixGrid 组不存在 → null')
    assert(vm.matrixGrid(makeBoard([], [matrixGroup([])]), 'vg_a') === null, 'matrixGrid 没有成员 → null')

    const { r } = expanded
    const codes = (doc) => vm.matrixIssue(doc, 'vg_a')
    const good = clone(r.board)
    assert(codes(good) === null, '展开后的矩阵：matrixIssue = null')
    const asStyle = clone(good)
    asStyle.groups[0] = { ...asStyle.groups[0], axis: 'style' }
    eq(codes(asStyle), 'not-matrix', 'axis 不是 matrix → not-matrix')
    const badLayout = clone(good)
    badLayout.groups[0] = { ...badLayout.groups[0], layout: { mode: 'row', gap: 24 } }
    eq(codes(badLayout), 'layout-invalid', 'axis=matrix 配 mode=row → layout-invalid（Go 两个方向都拒）')
    const badGap = clone(good)
    badGap.groups[0] = { ...badGap.groups[0], layout: { mode: 'matrix', gap: 500 } }
    eq(codes(badGap), 'layout-invalid', 'gap 超 200 → layout-invalid')
    const missMember = clone(good)
    missMember.groups[0].members = [...missMember.groups[0].members.slice(0, 7), 'nope']
    eq(codes(missMember), 'member-missing', '成员 id 不存在 → member-missing')
    const elMember = clone(good)
    elMember.groups[0].members = [...elMember.groups[0].members.slice(0, 7), 'card1']
    eq(codes(elMember), 'member-not-artifact', '成员是卡片 → member-not-artifact')
    const noVariant = clone(good)
    const nvId = noVariant.groups[0].members[3]
    noVariant.nodes = noVariant.nodes.map((n) => (n.id === nvId ? { ...n, variant: undefined } : n))
    eq(codes(noVariant), 'member-no-variant', '成员没有 variant → member-no-variant')
    const mismatch = clone(good)
    const mmId = mismatch.groups[0].members[2]
    mismatch.nodes = mismatch.nodes.map((n) => (n.id === mmId ? { ...n, variant: { ...n.variant, groupId: 'vg_z' } } : n))
    eq(codes(mismatch), 'variant-group-mismatch', 'variant.groupId 与组不一致 → variant-group-mismatch')
    const cellBad = clone(good)
    const cbId = cellBad.groups[0].members[5]
    cellBad.nodes = cellBad.nodes.map((n) => (n.id === cbId ? { ...n, variant: { groupId: 'vg_a', style: '暖色' } } : n))
    eq(codes(cellBad), 'cell-invalid', '成员缺 breakpoint → cell-invalid（Go：matrix 双坐标都要有）')
    const dupCell = clone(good)
    const dupId = dupCell.groups[0].members[1]
    const dupSrc = dupCell.nodes.find((n) => n.id === dupCell.groups[0].members[0])
    dupCell.nodes = dupCell.nodes.map((n) => (n.id === dupId ? { ...n, variant: { ...dupSrc.variant } } : n))
    eq(codes(dupCell), 'duplicate-cell', '同一 (style, breakpoint) 两次 → duplicate-cell')
    const ghost = clone(good)
    ghost.groups[0].members = ghost.groups[0].members.slice(0, 7)
    eq(codes(ghost), 'ghost-variant', '有 variant 却不在 members → ghost-variant')
    const twoGroups = clone(good)
    twoGroups.groups = [
      ...twoGroups.groups,
      { id: 'vg_b', title: '', axis: 'style', layout: { mode: 'row', gap: 24 }, members: [twoGroups.groups[0].members[0]] },
    ]
    eq(codes(twoGroups), 'member-in-multiple-groups', '同一节点属于两个组 → member-in-multiple-groups')
    const hole = clone(good)
    const dropped = hole.groups[0].members[7]
    hole.groups[0].members = hole.groups[0].members.slice(0, 7)
    // 真删节点再删成员：留下带 variant 的孤儿会先触发 ghost-variant，不是缺格。
    hole.nodes = hole.nodes.filter((n) => n.id !== dropped)
    eq(codes(hole), 'grid-hole', '缺一格 → grid-hole（Go 允许，只有"刚展开完"必须是满的）')
  }

  // ============================================================
  // 7. Go 一致性：axis / layout.mode / 双坐标 + 线上往返
  // ============================================================
  console.log('\n[7] 与 Go 的 ValidateBoardDoc 对齐（线上形状往返）')
  {
    const { r } = expanded
    const wire = board.boardToWire(r.board)
    eq(wire.schema, board.BOARD_SCHEMA, '线上 schema = 当前版本')
    eq(wire.groups.length, 1, '线上 groups 1 个')
    eq(wire.groups[0].axis, 'matrix', "groups[0].axis = 'matrix'")
    eq(wire.groups[0].layout, { mode: 'matrix', gap: 24 }, "groups[0].layout.mode = 'matrix'")
    eq(wire.groups[0].members.length, 8, '线上 members 8 个')
    const wireArtifacts = wire.nodes.filter((n) => n.kind === 'artifact')
    eq(wireArtifacts.length, 8, '线上 artifact 节点 8 个')
    assert(wireArtifacts.every((n) => n.variant && typeof n.variant.style === 'string' && n.variant.style.trim().length > 0),
      'Go 规则：每个矩阵成员 style 非空')
    assert(wireArtifacts.every((n) => Number.isInteger(n.variant.breakpoint) && n.variant.breakpoint > 0),
      'Go 规则：每个矩阵成员 breakpoint 是 >0 的整数')
    assert(wireArtifacts.every((n) => n.variant.groupId === wire.groups[0].id), 'Go 规则：variant.groupId 指向存在的组')
    assert(wireArtifacts.every((n) => wire.groups[0].members.includes(n.id)), 'Go 规则：每个带 variant 的节点都在 members 里')
    assert(wireArtifacts.every((n) => n.artifact.viewport && n.artifact.viewport.w > 0 && n.artifact.viewport.h > 0),
      'Go 规则：每个成员都有正数 viewport')
    eq([...new Set(wireArtifacts.map((n) => n.variant.breakpoint))].sort((a, b) => a - b), [390, 744, 1280, 1440], '线上断点集合 = 4 列')
    eq([...new Set(wireArtifacts.map((n) => n.variant.style))], ['暖色', '冷色'], '线上风格集合 = 2 行')

    const back = board.boardFromWire(wire)
    assert(back !== null, 'boardFromWire 能读回矩阵板')
    eq(back.groups[0].axis, 'matrix', '往返后 axis 仍是 matrix')
    eq(back.groups[0].layout, { mode: 'matrix', gap: 24 }, '往返后 layout 仍是 matrix/24')
    eq(back.groups[0].members, r.board.groups[0].members, '往返后 members 顺序一致（行优先）')
    eq(back.nodes.filter((n) => n.kind === 'artifact').map((n) => n.variant), wireArtifacts.map((n) => n.variant),
      '往返后每格的 variant 双坐标一字不差')
    eq(vm.matrixIssue(back, 'vg_a'), null, '往返后矩阵仍然满格一致')
    eq(board.boardToWire(back).groups, wire.groups, '再写一次线上形状完全相同（幂等）')
  }

  // ============================================================
  // 8. 与 F2 的一维整理互不干扰
  // ============================================================
  console.log('\n[8] 一维整理对 matrix 组仍然拒绝（分流在 store 层）')
  {
    const a = artNode('m1', { variant: { groupId: 'vg_a', style: 'A', breakpoint: 390 }, viewport: { w: 390, h: 844 } })
    const b = artNode('m2', { variant: { groupId: 'vg_a', style: 'A', breakpoint: 744 }, viewport: { w: 744, h: 1133 } })
    const doc = makeBoard([a, b], [matrixGroup(['m1', 'm2'])])
    const oneD = vg.arrangeVariantGroup(doc, 'vg_a')
    assert(!oneD.ok && oneD.error === 'axis-unsupported', 'arrangeVariantGroup 对 matrix 组仍返回 axis-unsupported')
    const laid = vm.arrangeMatrixGroup(doc, 'vg_a')
    assert(laid.ok, '二维整理可用')
    eq(byId(laid.board, 'm2').frame.x, 320 + 24, '同一行两列按列宽 + gap 排开')
    eq(byId(laid.board, 'm2').frame.y, byId(laid.board, 'm1').frame.y, '同一风格（同一行）y 相同')

    // 组头整理按钮的两条路径：store 分流，模型各自拒绝对方的轴
    const styleDoc = makeBoard([
      artNode('s1', { variant: { groupId: 'vg_s', style: 'A' } }),
      artNode('s2', { variant: { groupId: 'vg_s', style: 'B' } }),
    ], [styleGroup(['s1', 's2'], { id: 'vg_s' })])
    const mOnStyle = vm.arrangeMatrixGroup(styleDoc, 'vg_s')
    assert(!mOnStyle.ok && mOnStyle.error === 'axis-unsupported', 'arrangeMatrixGroup 对 style 组返回 axis-unsupported')
    const sOnStyle = vg.arrangeVariantGroup(styleDoc, 'vg_s')
    assert(sOnStyle.ok, '一维整理对 style 组照常可用（未破坏 F2）')
  }
} catch (e) {
  console.error(`\n❌ ${e.message}`)
  process.exit(1)
}

console.log(`\n✅ test-variant-matrix: ${pass} 项断言全部通过`)
