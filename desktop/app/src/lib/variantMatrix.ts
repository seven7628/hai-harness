// 断点矩阵（`axis:'matrix'` + `layout.mode:'matrix'`）的**纯模型**（P2-B，计划 §2.3 /
// §2.6 / §3.2.1 矩阵来源 / §3.6.6「一键整理变体组」/ §5.4-1）。
//
// 与 lib/variantGroup.ts、lib/variantCompare.ts 同一条纪律：
//   · **不原地改输入**：所有函数返回新文档；没改动时返回入参本身（引用相等），store
//     据此不记空历史。
//   · **非法输入返回错误码，不静默修正**：错误码由 UI 翻文案（`cv.matrix.err.*`），
//     模型里没有中文，也没有"猜用户想干什么"。
//   · **不 import React / DOM / store / i18n**：矩阵的每一条规则都能在 Node 里钉住
//     （scripts/test-variant-matrix.mjs）。
//
// 矩阵是什么（一句话）：**行 = 风格，列 = 断点宽度**。同一个格子里是一个独立的 artifact
// 节点（同一份产物、同一个版本、不同视口宽度），所以「4 列 × N 行」= 4N 个节点。
//
// 为什么"展开"是**复制行**而不是复制旧成员：风格组的每一行只代表一个产物引用；展开时
// 该行在其它宽度上的节点必须是**同一个引用**（artifactId / version / entry / display /
// label 原样），只把 viewport.w/h 换成那一列 —— 否则"同一个风格在 4 个宽度下的样子"就
// 变成了 4 份互不相干的产物，对比与淘汰都会失去意义（计划 §2.6 / §3.2.1）。
//
// 与 Go 的 ValidateBoardDoc 对齐（artifacts/board.go 的 validateBoardGroups）：
// `axis=matrix` 要求每个成员**同时**有非空 style 与 >0 的 breakpoint；`layout.mode` 必须
// 是 `matrix`（两个方向都拒）。前端比 Go 更严的地方有两处，都在函数上写明：
//   ① 同一 (style, breakpoint) 单元格重复 → 拒（Go 不查；但两格叠放等于用户看不到其中
//      一个成员，静默叠放比报错更糟）；
//   ② 已有宽度超过目标列数时**保留全部**（Go 不管列数；丢一列等于把成员挪到别人的宽度）。

import {
  DEVICE_PRESETS,
  defaultArtifactFrameSize,
  effectiveArtifactViewport,
  isArtifactNode,
  type ArtifactNode,
  type ArtifactVariantRef,
  type ArtifactViewport,
  type BoardArtifactRef,
  type BoardDoc,
  type BoardFrame,
  type BoardNode,
  type VariantGroup,
} from './board'
import {
  VARIANT_DEFAULT_GAP,
  VARIANT_GAP_MAX,
  VARIANT_STYLE_MAX,
  VARIANT_STYLE_TEMPLATE,
  breakpointOf,
  findGroup,
  groupBounds,
  memberNodesOf,
  takeRunes,
} from './variantGroup'

/**
 * 默认断点列（P2-B 口径）：390 / 744 / 1280 / 1440。
 *
 * 为什么是这四个而不是计划 §2.2 的 390/768/1024/1440：这三个宽度在 DEVICE_PRESETS 里
 * 有一一对应的设备（iPhone 16 393≈390、iPad mini 744、Laptop 1280、Desktop 1440），
 * 所以每一列的高度不用猜 —— 取预设高度就得到一张"像真机"的快照。768/1024 没有对应
 * 预设，只能按最近设备凑高度，列与列的高度比例会失真。
 */
export const MATRIX_DEFAULT_WIDTHS: readonly number[] = Object.freeze([390, 744, 1280, 1440])

/** 矩阵的行列间距（世界坐标 px）。与 `VARIANT_DEFAULT_GAP` 同一个值，但语义独立。 */
export const MATRIX_GAP = 24

/** 目标列数（默认 4 列）。 */
export const MATRIX_COLUMNS = 4

/** 找不到任何预设时的兜底视口高（与 DEFAULT_ARTIFACT_VIEWPORT.h 一致）。 */
export const MATRIX_FALLBACK_HEIGHT = 900

/**
 * 矩阵模型能返回的错误码（UI 翻 `cv.matrix.err.<code>`）。
 *
 * `axis-unsupported` / `invalid-width` / `group-missing` 与 `VariantGroupErrorCode` 同码
 * 同义（UI 的文案表可以合并）；`already-matrix` / `no-style` / `duplicate-cell` 是矩阵
 * 独有的三种失败。
 */
export type MatrixErrorCode =
  /** 文档里没有这个组（刚被解散 / 换板残留的 groupId）。 */
  | 'group-missing'
  /** 组不是 style 也不是 matrix（breakpoint 组不能展开成矩阵：列已经有了，行没有）。 */
  | 'axis-unsupported'
  /** 已经是 matrix 组：再展开一次只会多出重复节点。 */
  | 'already-matrix'
  /** 组里没有任何成员 / 成员的 style 坐标全空。 */
  | 'no-style'
  /** 同一 (style, breakpoint) 单元格出现两次：两格叠放，用户看不到其中一个。 */
  | 'duplicate-cell'
  /** 断点宽度非法（≤0 / 非整数）或一列都算不出来。 */
  | 'invalid-width'
  /** members 里列出的 id 在 nodes 里找不到 / 不是 artifact 节点。 */
  | 'member-missing'

/** 一次矩阵操作的结论：成功给新文档，失败只给码（调用方拿不到"改了一半"的文档）。 */
export type MatrixResult =
  | {
      ok: true
      board: BoardDoc
      changed: boolean
      groupId: string
      /** 新建的节点数（展开时）。 */
      added: number
      /** 复用的既有节点数（= 原有成员数）。 */
      reused: number
      /** 展开后的列（断点宽度升序）。 */
      columns: number[]
    }
  | { ok: false; error: MatrixErrorCode }

function fail(error: MatrixErrorCode): MatrixResult {
  return { ok: false, error }
}

function finite(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v)
}

/** style 坐标的归一化（与 variantGroup 内部的 clampStyle 同规则：trim + 40 码位）。 */
function clampStyle(v: string): string {
  return takeRunes(String(v ?? '').trim(), VARIANT_STYLE_MAX)
}

/** artifact 引用的深拷贝：组 `base` / 新节点的引用都不能与源节点共享 viewport 对象。 */
function cloneRef(ref: BoardArtifactRef): BoardArtifactRef {
  return {
    artifactId: ref.artifactId,
    version: ref.version,
    entry: ref.entry,
    ...(ref.display !== undefined ? { display: ref.display } : {}),
    ...(ref.viewport ? { viewport: { ...ref.viewport } } : {}),
    ...(ref.label !== undefined ? { label: ref.label } : {}),
  }
}

let seq = 0
/** 新节点 id：与 lib/variantGroup 同一种尾巴（`n_` + 时间 + 序号 + 随机）。 */
function freshNodeId(taken: (id: string) => boolean): string {
  for (let i = 0; i < 1000; i++) {
    seq = (seq + 1) % 0xffff
    const id = `n_${Date.now().toString(36)}${seq.toString(36)}${Math.random().toString(36).slice(2, 5)}`
    if (!taken(id)) return id
  }
  throw new Error('variant matrix: 无法生成唯一节点 id')
}

/** 单元格键：style 里允许出现分隔符，所以用一个不可能出现在 id 里的控制字符。 */
function cellKey(style: string, breakpoint: number): string {
  return `${style}\u0000${breakpoint}`
}

// —— 1. 断点列 ——

export interface MatrixBreakpoint {
  /** 设计视口宽（= variant.breakpoint，也是列的排序键）。 */
  w: number
  /** 设计视口高（同宽度已有成员用它；否则取最近的设备预设）。 */
  h: number
}

/**
 * 与 `w` 最接近的设备预设高度（|Δw| 最小；并列取表里靠前的那个）。
 *
 * 用宽度找高度而不是按"手机/平板/桌面"分类：分类表一改就与预设表对不上，而宽度是
 * 预设自己的主键（§2.2 的表格）。
 */
function nearestPresetHeight(w: number): number {
  let best: number | null = null
  let bestDelta = Infinity
  for (const p of DEVICE_PRESETS) {
    const delta = Math.abs(p.w - w)
    if (delta < bestDelta) {
      bestDelta = delta
      best = p.h
    }
  }
  return best ?? MATRIX_FALLBACK_HEIGHT
}

export interface MatrixColumnsOptions {
  /** 补齐用的候选宽度（默认 MATRIX_DEFAULT_WIDTHS）。 */
  widths?: readonly number[]
  /** 目标列数（默认 4）。 */
  columns?: number
}

/**
 * 矩阵的列：4 列 `{w,h}`。
 *
 * 规则（逐条对应测试）：
 *   ① 现有成员的视口宽度**优先** —— 这些列已经在板上了，换成默认宽度等于把用户
 *      调过的视口悄悄改回去；
 *   ② 不足目标列数时用默认宽度补齐，**已有的宽度跳过**（不产生重复列）；
 *   ③ 高度：同宽度已有成员用它自己的 `viewport.h`；否则取最接近的设备预设高度
 *      （都没有就 900）；
 *   ④ 去重 + 升序。
 *
 * 已有宽度多于目标列数时**全部保留**（不丢列）：列是成员的断点坐标，砍掉一列就等于
 * 把一个成员留在矩阵外。详见文件头的"更严"说明②。
 */
export function matrixBreakpoints(
  board: BoardDoc,
  group: VariantGroup,
  opts: MatrixColumnsOptions = {},
): MatrixBreakpoint[] {
  const wanted = finite(opts.columns) && Number.isInteger(opts.columns) && opts.columns > 0
    ? opts.columns
    : MATRIX_COLUMNS
  const heights = new Map<number, number>()
  for (const node of memberNodesOf(board, group)) {
    const w = breakpointOf(node)
    if (!w || heights.has(w)) continue
    const viewport = effectiveArtifactViewport(node.artifact.viewport, node.frame)
    const h = Math.round(viewport.h)
    if (!finite(h) || h <= 0) continue
    heights.set(w, h)
  }
  const existing = [...heights.keys()].sort((a, b) => a - b)
  if (existing.length < wanted) {
    const candidates = [...new Set((opts.widths ?? MATRIX_DEFAULT_WIDTHS)
      .filter((w) => finite(w) && Number.isInteger(w) && w > 0))]
      .sort((a, b) => a - b)
    for (const w of candidates) {
      if (existing.length >= wanted) break
      if (heights.has(w)) continue
      heights.set(w, nearestPresetHeight(w))
      existing.push(w)
    }
  }
  return existing
    .sort((a, b) => a - b)
    .map((w) => ({ w, h: heights.get(w) ?? nearestPresetHeight(w) }))
}

// —— 2. 单元格 ——

export interface MatrixCell {
  style: string
  breakpoint: number
}

/**
 * 节点在矩阵里的行列坐标（只读）。
 *
 * 返回 null 的三种情况恰好就是 Go 判 `BOARD_INVALID` 的三种：不是 artifact 节点、
 * 没有 variant、style 空或 breakpoint 不是 >0 的整数。UI 与校验器共用这一份判据，
 * 不要各写一遍（两处判据分叉 = "画布说能排、保存说坏文档"）。
 */
export function matrixCellOf(node: BoardNode | null | undefined): MatrixCell | null {
  if (!node || !isArtifactNode(node) || !node.variant) return null
  const style = clampStyle(node.variant.style ?? '')
  if (!style) return null
  const breakpoint = node.variant.breakpoint
  if (!finite(breakpoint) || !Number.isInteger(breakpoint) || breakpoint <= 0) return null
  return { style, breakpoint }
}

/** 一个格子在世界坐标里的样子（测试与 UI 共用）。 */
export interface MatrixCellBox {
  style: string
  breakpoint: number
  nodeId: string
  frame: BoardFrame
}

export interface MatrixGrid {
  /** 列 = 断点宽度升序。 */
  columns: number[]
  /** 行 = style 首现序（members 里的出现顺序）。 */
  rows: string[]
  /** 每列的宽 = 该列成员 `frame.w` 的最大值（缺列时 0）。 */
  colWidths: number[]
  /** 每行的高 = 该行成员 `frame.h` 的最大值（缺行时 0）。 */
  rowHeights: number[]
  /** 组包围盒（世界坐标）；没有可用成员时 null。 */
  bounds: BoardFrame | null
  /** 现有格子（成员不完整时就是"实际存在的那些"）。 */
  cells: MatrixCellBox[]
}

type CellEntry = { node: ArtifactNode; style: string; breakpoint: number }

type CollectResult = { ok: true; cells: CellEntry[] } | { ok: false; error: MatrixErrorCode }

/**
 * 把组的 members 解析成"格子"，同时把坏数据挡在这里（arrange / grid 共用的唯一入口）。
 *
 * 顺序 = `group.members` 的顺序（写文档时就是行优先），行/列的首现序都从它来。
 */
function collectCells(board: BoardDoc, group: VariantGroup): CollectResult {
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const cells: CellEntry[] = []
  const seen = new Set<string>()
  for (const memberId of group.members) {
    const node = byId.get(memberId)
    if (!node || !isArtifactNode(node)) return { ok: false, error: 'member-missing' }
    const cell = matrixCellOf(node)
    if (!cell) {
      // 缺 style 与缺 breakpoint 是两种修法：前者补风格名，后者补断点宽度。
      const style = clampStyle(node.variant?.style ?? '')
      return { ok: false, error: style ? 'invalid-width' : 'no-style' }
    }
    const key = cellKey(cell.style, cell.breakpoint)
    if (seen.has(key)) return { ok: false, error: 'duplicate-cell' }
    seen.add(key)
    cells.push({ node, style: cell.style, breakpoint: cell.breakpoint })
  }
  return { ok: true, cells }
}

/** 行（style 首现序）与列（断点升序）的唯一计算入口。 */
function axesOf(cells: readonly CellEntry[]): { rows: string[]; columns: number[] } {
  const rows: string[] = []
  for (const c of cells) if (!rows.includes(c.style)) rows.push(c.style)
  const columns = [...new Set(cells.map((c) => c.breakpoint))].sort((a, b) => a - b)
  return { rows, columns }
}

/**
 * 矩阵的几何快照：列 / 行 / 列宽 / 行高 / 包围盒。
 *
 * 纯只读；组不存在或没有成员返回 null（UI 据此不画 `N 列 × M 行`）。坏数据（缺成员、
 * 重复格子）也返回 null —— 组头宁可不显示网格，也不要显示一个算错的。
 */
export function matrixGrid(board: BoardDoc, groupId: string): MatrixGrid | null {
  const group = findGroup(board, String(groupId ?? ''))
  if (!group) return null
  const collected = collectCells(board, group)
  if (!collected.ok) return null
  const cells = collected.cells
  if (!cells.length) return null
  const { rows, columns } = axesOf(cells)
  const colWidths = columns.map(() => 0)
  const rowHeights = rows.map(() => 0)
  const boxes: MatrixCellBox[] = []
  for (const c of cells) {
    const ci = columns.indexOf(c.breakpoint)
    const ri = rows.indexOf(c.style)
    colWidths[ci] = Math.max(colWidths[ci], c.node.frame.w)
    rowHeights[ri] = Math.max(rowHeights[ri], c.node.frame.h)
    boxes.push({ style: c.style, breakpoint: c.breakpoint, nodeId: c.node.id, frame: { ...c.node.frame } })
  }
  return { columns, rows, colWidths, rowHeights, bounds: groupBounds(board, groupId), cells: boxes }
}

// —— 3. 整理 ——

export interface ArrangeMatrixOptions {
  /**
   * 左上角锚点（世界坐标）。缺省 = 组包围盒左上角。
   *
   * 展开时必须显式传"展开前的包围盒"：新节点的占位 frame 在 0/0，若此时再按包围盒
   * 算锚点，整组会被拽到画布原点 —— 用户摆好的位置就丢了。
   */
  origin?: { x: number; y: number }
  /** 行列间距；缺省用组的 `layout.gap`（再缺省 MATRIX_GAP）。 */
  gap?: number
}

/**
 * 按行列重排矩阵成员（一键整理，计划 §3.6.6）。
 *
 * 规则：
 *   · 列 = 成员 breakpoint 升序；行 = style 首现序；
 *   · 列宽 = 该列成员 `frame.w` 的最大值；行高 = 该行成员 `frame.h` 的最大值；
 *   · 从锚点起排：`x = 锚点 + Σ(前列宽 + gap)`、`y = 锚点 + Σ(前行高 + gap)`；
 *   · **只改 x/y，保持 w/h**：矩阵保留每个成员自己的断点宽度（绝不把 390 改成 768）；
 *   · 重复 (style, breakpoint) 返回 `duplicate-cell`（不静默叠放）；成员缺失/坏数据也返回错误。
 *
 * 允许"有空格的矩阵"：删掉一格之后剩下的成员照常归位，缺的那一列/行留白（计划
 * §5.4 的验收也只要求"剩下的一致"）。缺格不是错误 —— 那是用户删的。
 */
export function arrangeMatrixGroup(
  board: BoardDoc,
  groupId: string,
  opts: ArrangeMatrixOptions = {},
): MatrixResult {
  const group = findGroup(board, String(groupId ?? ''))
  if (!group) return fail('group-missing')
  if (group.axis !== 'matrix') return fail('axis-unsupported')
  const collected = collectCells(board, group)
  if (!collected.ok) return collected
  const cells = collected.cells
  if (!cells.length) return fail('no-style')

  const gap = finite(opts.gap) && Number.isInteger(opts.gap) && opts.gap >= 0 && opts.gap <= VARIANT_GAP_MAX
    ? opts.gap
    : finite(group.layout.gap) && Number.isInteger(group.layout.gap) && group.layout.gap >= 0 && group.layout.gap <= VARIANT_GAP_MAX
      ? group.layout.gap
      : MATRIX_GAP

  const { rows, columns } = axesOf(cells)
  const colWidths = columns.map(() => 0)
  const rowHeights = rows.map(() => 0)
  for (const c of cells) {
    const ci = columns.indexOf(c.breakpoint)
    const ri = rows.indexOf(c.style)
    colWidths[ci] = Math.max(colWidths[ci], c.node.frame.w)
    rowHeights[ri] = Math.max(rowHeights[ri], c.node.frame.h)
  }

  const bounds = groupBounds(board, group.id)
  const origin = opts.origin ?? (bounds ? { x: bounds.x, y: bounds.y } : { x: 0, y: 0 })
  const xs: number[] = []
  const ys: number[] = []
  let cursor = origin.x
  for (let i = 0; i < columns.length; i++) {
    xs.push(Math.round(cursor))
    cursor += colWidths[i] + gap
  }
  cursor = origin.y
  for (let i = 0; i < rows.length; i++) {
    ys.push(Math.round(cursor))
    cursor += rowHeights[i] + gap
  }

  const at = new Map<string, { x: number; y: number }>()
  for (const c of cells) {
    const ci = columns.indexOf(c.breakpoint)
    const ri = rows.indexOf(c.style)
    at.set(c.node.id, { x: xs[ci], y: ys[ri] })
  }

  let changed = false
  const nodes = board.nodes.map((n) => {
    if (!isArtifactNode(n)) return n
    const next = at.get(n.id)
    if (!next) return n
    if (n.frame.x === next.x && n.frame.y === next.y) return n
    changed = true
    return { ...n, frame: { ...n.frame, x: next.x, y: next.y } }
  })
  if (!changed) {
    return { ok: true, board, changed: false, groupId: group.id, added: 0, reused: cells.length, columns }
  }
  return {
    ok: true,
    board: { ...board, nodes },
    changed: true,
    groupId: group.id,
    added: 0,
    reused: cells.length,
    columns,
  }
}

// —— 4. 展开（style 组 → 矩阵） ——

export interface ExpandMatrixOptions extends MatrixColumnsOptions {
  /** 行列间距（默认 MATRIX_GAP；越界回落默认，不因此拒绝整个操作）。 */
  gap?: number
}

/**
 * 把一个**风格组**一键展开成 `目标列数 × N 行` 的矩阵组（P2-B 主线）。
 *
 * 行 = 每个现有成员（style 坐标；空则用 `变体 N`）；列 = `matrixBreakpoints`。
 * 每个格子的来源：
 *   · 已存在同 (style, width) 的成员 → **复用**它，只补上 `breakpoint` 坐标；
 *   · 缺失的格子 → 复制该行的源成员（同 artifactId/version/entry/display/label），
 *     viewport = `{...源的 viewport, w: 列.w, h: 列.h}`，frame 先用
 *     `defaultArtifactFrameSize(viewport)` 的初始尺寸、坐标 0/0 占位（交给既有的
 *     `applyInitialSnapshotAspect` 在快照回来后按整页比例调整）；
 *   · 新节点 id 形如 `n_...`，variant = `{groupId, style, breakpoint}`。
 *
 * 组：`axis:'matrix'`、`layout:{mode:'matrix', gap:24}`、`members` 行优先
 * （style 首现序 × breakpoint 升序）、`base` 保留（没有则取首个成员的引用）。
 *
 * 最后调 `arrangeMatrixGroup` 排好（锚点 = 展开前的组包围盒左上角）。返回**新文档**，
 * 从不原地改输入。
 */
export function expandStyleGroupToMatrix(
  board: BoardDoc,
  groupId: string,
  opts: ExpandMatrixOptions = {},
): MatrixResult {
  const id = String(groupId ?? '').trim()
  const group = id ? findGroup(board, id) : undefined
  if (!group) return fail('group-missing')
  if (group.axis === 'matrix') return fail('already-matrix')
  // breakpoint 组的列已经有了、行没有：展开成矩阵要先决定"哪些宽度算一个风格"，
  // 那是内容问题，不是布局问题 → 明确不支持，而不是猜。
  if (group.axis !== 'style') return fail('axis-unsupported')

  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const sources: { node: ArtifactNode; style: string }[] = []
  const styles = new Set<string>()
  let unnamed = 0
  for (const memberId of group.members) {
    const node = byId.get(memberId)
    if (!node || !isArtifactNode(node)) return fail('member-missing')
    const declared = clampStyle(node.variant?.style ?? '')
    const style = declared || clampStyle(VARIANT_STYLE_TEMPLATE.replace('{n}', String(++unnamed)))
    if (!style) return fail('no-style')
    // 两行同名 = 后面那一行的格子会与前面那一行重合（同 style + 同 width 只有一个位置）。
    if (styles.has(style)) return fail('duplicate-cell')
    styles.add(style)
    sources.push({ node, style })
  }
  if (!sources.length) return fail('no-style')

  const columns = matrixBreakpoints(board, group, opts)
  if (!columns.length) return fail('invalid-width')
  for (const col of columns) {
    if (!Number.isInteger(col.w) || col.w <= 0) return fail('invalid-width')
    if (!Number.isInteger(col.h) || col.h <= 0) return fail('invalid-width')
  }

  // 展开前的包围盒就是这组的"家"：先量下来，后面占位 frame 在 0/0 也不会把它拽走。
  const origin = groupBounds(board, group.id)

  // 既有成员按 (style, width) 索引：这就是"复用"的唯一判据。
  const existingCells = new Map<string, ArtifactNode>()
  for (const { node, style } of sources) {
    const w = breakpointOf(node)
    if (!w) return fail('invalid-width')
    existingCells.set(cellKey(style, w), node)
  }
  const taken = new Set(board.nodes.map((n) => n.id))
  const variants = new Map<string, ArtifactVariantRef>()
  const created: ArtifactNode[] = []
  /** 单元格键 → 节点 id（既有成员与新节点混在一张表里，行优先顺序从这里取）。 */
  const cells = new Map<string, string>()
  let added = 0
  let reused = 0
  for (const { node: source, style } of sources) {
    for (const col of columns) {
      const key = cellKey(style, col.w)
      const existing = existingCells.get(key)
      if (existing) {
        variants.set(existing.id, { groupId: group.id, style, breakpoint: col.w })
        cells.set(key, existing.id)
        reused += 1
        continue
      }
      const viewport: ArtifactViewport = {
        ...effectiveArtifactViewport(source.artifact.viewport, source.frame),
        w: col.w,
        h: col.h,
      }
      const size = defaultArtifactFrameSize(viewport)
      const nodeId = freshNodeId((candidate) => taken.has(candidate))
      taken.add(nodeId)
      const ref: BoardArtifactRef = {
        artifactId: source.artifact.artifactId,
        version: source.artifact.version,
        entry: source.artifact.entry,
        ...(source.artifact.display !== undefined ? { display: source.artifact.display } : {}),
        viewport,
        ...(source.artifact.label !== undefined ? { label: source.artifact.label } : {}),
      }
      created.push({
        id: nodeId,
        kind: 'artifact',
        // 0/0 占位：真坐标由下面的 arrangeMatrixGroup 一次性排好（初值不该被用户看见）。
        frame: { x: 0, y: 0, w: size.w, h: size.h },
        artifact: ref,
        variant: { groupId: group.id, style, breakpoint: col.w },
      })
      cells.set(key, nodeId)
      added += 1
    }
  }

  const members: string[] = []
  for (const { style } of sources) {
    for (const col of columns) {
      const nodeId = cells.get(cellKey(style, col.w))
      if (nodeId) members.push(nodeId)
    }
  }

  const gap = finite(opts.gap) && Number.isInteger(opts.gap) && opts.gap >= 0 && opts.gap <= VARIANT_GAP_MAX
    ? opts.gap
    : MATRIX_GAP
  const base = group.base ? cloneRef(group.base) : cloneRef(sources[0].node.artifact)
  const nextGroup: VariantGroup = {
    id: group.id,
    title: group.title ?? '',
    axis: 'matrix',
    layout: { mode: 'matrix', gap },
    base,
    members,
  }

  const nodes: BoardNode[] = board.nodes.map((n) => {
    const variant = variants.get(n.id)
    return variant ? ({ ...n, variant } as BoardNode) : n
  })
  const groups = (board.groups ?? []).map((g) => (g.id === group.id ? nextGroup : g))
  const expanded: BoardDoc = { ...board, nodes: [...nodes, ...created], groups }

  const arranged = arrangeMatrixGroup(expanded, group.id, {
    ...(origin ? { origin } : {}),
    gap,
  })
  if (!arranged.ok) return arranged
  return {
    ok: true,
    board: arranged.board,
    changed: true,
    groupId: group.id,
    added,
    reused,
    columns: columns.map((c) => c.w),
  }
}

// —— 5. 只读校验 ——

/**
 * 矩阵组的一致性问题码（只读诊断，不修文档、不抛异常）。
 *
 * 与 Go `ValidateBoardDoc` 的对应关系写在每个码上；`grid-hole` 是唯一**Go 允许**的码
 * （删掉一格是正常操作），所以 store 只在"刚展开完"这种"必须满格"的时机用它。
 */
export type MatrixIssueCode =
  /** 文档里没有这个组。 */
  | 'group-missing'
  /** 组不是 matrix（拿一维组当矩阵查）。 */
  | 'not-matrix'
  /** axis=matrix 但 layout.mode ≠ matrix / gap 越界（Go：BOARD_INVALID，两个方向都拒）。 */
  | 'layout-invalid'
  /** members 里的 id 在 nodes 里找不到（Go 规则 1）。 */
  | 'member-missing'
  /** members 里的节点不是 artifact（Go 规则 1）。 */
  | 'member-not-artifact'
  /** 成员没有 variant（Go 规则 6：成员必须带坐标）。 */
  | 'member-no-variant'
  /** 成员的 variant.groupId 与所在组不一致（Go 规则 6）。 */
  | 'variant-group-mismatch'
  /** style 或 breakpoint 缺失/类型错（Go：matrix 要求两者都有）。 */
  | 'cell-invalid'
  /** 同一 (style, breakpoint) 出现两次（Go 不查；前端更严，栈叠的格子看不见）。 */
  | 'duplicate-cell'
  /** 有 variant 指向本组但不在 members 里（Go 规则 4：幽灵变体）。 */
  | 'ghost-variant'
  /** 同一节点出现在两个组里（Go 规则 2）。 */
  | 'member-in-multiple-groups'
  /** 行 × 列有空格（Go 允许；只有"刚展开完"才必须是满的）。 */
  | 'grid-hole'

/**
 * 矩阵组的第一个问题（按"先结构后坐标"的顺序报，便于测试与 UI 说人话）。
 *
 * 为什么只返回第一个：调用方（store）只需要"能不能用"，测试要精确断言哪条规则先触发；
 * 一次列出全部问题在矩阵里会成倍放大（8 个格子 × 4 条规则）。
 */
export function matrixIssue(board: BoardDoc, groupId: string): MatrixIssueCode | null {
  const group = findGroup(board, String(groupId ?? ''))
  if (!group) return 'group-missing'
  if (group.axis !== 'matrix') return 'not-matrix'
  if (group.layout.mode !== 'matrix') return 'layout-invalid'
  if (!finite(group.layout.gap) || !Number.isInteger(group.layout.gap) || group.layout.gap < 0 || group.layout.gap > VARIANT_GAP_MAX) {
    return 'layout-invalid'
  }
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const cells = new Set<string>()
  const styles: string[] = []
  const widths = new Set<number>()
  const inGroup = new Set(group.members)
  for (const memberId of group.members) {
    const node = byId.get(memberId)
    if (!node) return 'member-missing'
    if (!isArtifactNode(node)) return 'member-not-artifact'
    if (!node.variant) return 'member-no-variant'
    if (node.variant.groupId !== group.id) return 'variant-group-mismatch'
    const cell = matrixCellOf(node)
    if (!cell) return 'cell-invalid'
    const key = cellKey(cell.style, cell.breakpoint)
    if (cells.has(key)) return 'duplicate-cell'
    cells.add(key)
    if (!styles.includes(cell.style)) styles.push(cell.style)
    widths.add(cell.breakpoint)
  }
  // 规则 2：一个节点最多属于一个组。
  for (const other of board.groups ?? []) {
    if (other.id === group.id) continue
    for (const memberId of other.members) if (inGroup.has(memberId)) return 'member-in-multiple-groups'
  }
  // 规则 4：幽灵变体（有 variant 指向本组，却不在 members 里）。
  for (const n of board.nodes) {
    if (!isArtifactNode(n) || !n.variant) continue
    if (n.variant.groupId === group.id && !inGroup.has(n.id)) return 'ghost-variant'
  }
  if (!group.members.length) return 'grid-hole'
  // 满格判据：格子数 = 行数 × 列数（重复已被上面挡掉）。
  if (cells.size !== styles.length * widths.size) return 'grid-hole'
  return null
}
