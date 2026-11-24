// 变体组（VariantGroup）的**纯模型**（P0-F2，计划 §2.3 / §2.6 / §3.2.1–3.2.5）。
//
// 不 import React / DOM / store / i18n：这里只有「文档进 → 新文档出」的函数，因此
// 每条规则都能在 Node 里逐条钉住（scripts/test-variant-group.mjs）。store 只负责
// 「调一次 = 一条历史 + 一次保存」，UI 只负责把结论画出来。
//
// 三条纪律（与 lib/board.ts / lib/boardOps.ts 同源）：
//   ① **不原地改输入**：所有函数都返回新文档；undo 栈直接持有旧 board，改它就是
//      "撤销回到一半"。没改动时返回**入参本身**（引用相等），store 据此不记空历史。
//   ② **非法输入返回错误码，不静默修正**：错误码由 UI 翻成文案（`cv.variant.err.*`），
//      模型里没有中文文案，也没有"猜用户想干什么"。
//   ③ **与 Go 的 ValidateBoardDoc 对齐**（artifacts/board.go: validateBoardGroups）：
//      坐标与轴不匹配、幽灵分组、一节点两组、悬空成员一律拒。前端比 Go 更严的地方
//      只有两处，都写在对应函数上（style 去重、组名 ≤80），见 §2.3 的一致性规则。
//
// —— 为什么 style 要去重、而 Go 不查 ——
// Go 只要求 style 非空且 ≤40，没要求组内唯一；但画布上成员靠 style 区分（chip 文案、
// 首现序排序），两个成员同 style 在 UI 上就是"两张一模一样的标签对不齐"。模型选择
// **创建/加入时就拒**（返回 duplicate-style），而不是事后校验报错：早拒能给出人话，
// 事后拒只会让用户存不了盘。已在文档偏差里记录。

import {
  isArtifactNode,
  type ArtifactNode,
  type ArtifactVariantRef,
  type BoardArtifactRef,
  type BoardDoc,
  type BoardFrame,
  type BoardNode,
  type VariantGroup,
  type VariantGroupAxis,
  type VariantGroupLayout,
} from './board'

/** 组名上限（与 artifact.label 同一个量级：一行字，不是正文）。 */
export const VARIANT_TITLE_MAX = 80
/** style 坐标上限（Go: boardMaxStyleRunes = 40）。 */
export const VARIANT_STYLE_MAX = 40
/** layout.gap 上限（Go: boardMaxGroupGap = 200）。 */
export const VARIANT_GAP_MAX = 200
/** 新建组的默认间距（计划 §2.3 的 groups[].layout 缺省）。 */
export const VARIANT_DEFAULT_GAP = 24
/** 复制节点的世界坐标偏移：完全重叠的副本看不见也点不中。 */
export const VARIANT_COPY_OFFSET = 24
/** 复制时的 label 后缀默认值。UI 传译好的文案（en = ' copy'），模型不 import i18n。 */
export const VARIANT_COPY_SUFFIX = ' 副本'
/** 没名字的成员用的 style 坐标模板（`变体 1`、`变体 2`…）。同样由 UI 决定是否翻译。 */
export const VARIANT_STYLE_TEMPLATE = '变体 {n}'

/**
 * 模型能返回的错误码（UI 翻 `cv.variant.err.<code>`）。
 *
 * 单独一套码而不是字符串原因：同一个失败在工具条、组头、右键菜单三处都要说人话，
 * 文案只该有一份；码也让测试能精确断言"为什么没生效"。
 */
export type VariantGroupErrorCode =
  /** selection 里没有可用节点 / 少于 2 个。 */
  | 'too-few'
  /** 混进了非 artifact 节点（卡片/文本/便签/形状）。 */
  | 'not-artifact'
  /** 节点已经在某个组里（一个节点最多属于一个组）。 */
  | 'already-grouped'
  /** 目标组不存在（或刚被解散）。 */
  | 'group-missing'
  /** 节点不存在。 */
  | 'member-missing'
  /** 传入的 id 不在目标组的 members 里（从组移除时）。 */
  | 'not-member'
  /** P0 不创建/不整理 matrix 组（二维矩阵留 P2）。 */
  | 'axis-unsupported'
  /** 断点宽度非法（≤0 / 非数）：breakpoint 组必须有可排序的宽度。 */
  | 'invalid-width'
  /** 同一断点组里出现重复宽度：列会重叠，按计划 §2.6 拒绝而不是静默改。 */
  | 'duplicate-breakpoint'
  /** 同一风格组里出现重复 style：成员在 UI 上无法区分。 */
  | 'duplicate-style'
  /** layout 非法（mode 枚举 / matrix 与 axis 的组合 / gap 不是 0..200 的整数）。 */
  | 'invalid-layout'
  /** 文档里没有这个节点（复制时）。 */
  | 'node-missing'
  /** 调用方指定/生成的组 id 已经被占用。 */
  | 'duplicate-group-id'

export type VariantGroupReason = 'breakpoint-conflict'

/**
 * 一次变体操作的结论。
 *
 * 成功时 `board` 是**新文档**（无改动时是入参本身，`changed=false`）；失败时 `board`
 * 不提供 —— 调用方不该拿到一份"改了一半"的文档。
 */
export type VariantResult =
  | {
      ok: true
      board: BoardDoc
      changed: boolean
      groupId?: string
      /** 新建/复制的节点 id。 */
      nodeId?: string
      /**
       * 复制时副本是否进了源节点所在的组。
       * `false` 不是失败：副本照常创建，只是留在组外（原因见 `reason`）。
       */
      joined?: boolean
      reason?: VariantGroupReason
    }
  | { ok: false; error: VariantGroupErrorCode }

// —— 小工具（纯函数，逐条有测试）——

function fail(error: VariantGroupErrorCode): VariantResult {
  return { ok: false, error }
}

/** 按**码位**截断（不是 UTF-16 长度）：Go 侧用的是 `len([]rune(...))`，emoji 不能算 2。 */
export function takeRunes(s: string, max: number): string {
  const chars = Array.from(s)
  return chars.length <= max ? s : chars.slice(0, max).join('')
}

/** style 坐标的唯一归一化入口：trim + 截到 40 码位。 */
function clampStyle(v: string): string {
  return takeRunes(v.trim(), VARIANT_STYLE_MAX)
}

/** 组名归一化：trim + 截到 80 码位。空标题合法（= 渲染层回落默认文案）。 */
export function clampTitle(v: string): string {
  return takeRunes(String(v ?? '').trim(), VARIANT_TITLE_MAX)
}

function finite(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v)
}

/**
 * 成员的断点坐标：`artifact.viewport.w`，缺省用 `frame.w`（计划 §2.3）。
 *
 * 返回 0 = 不可用。frame 允许小数（拖手柄的中间值），但 breakpoint 必须是整数：
 * 四舍五入比"按浮点排序"稳定，也比拒绝整组可用（1080.4 的用户意图显然就是 1080）。
 * viewport.w 在 board.ts 的 normalizeArtifactViewport 里已经是整数，这里只是兜底。
 */
export function breakpointOf(node: ArtifactNode): number {
  const w = node.artifact.viewport?.w ?? node.frame.w
  if (!finite(w)) return 0
  const n = Math.round(w)
  return n > 0 ? n : 0
}

/**
 * 成员的风格坐标：优先 `artifact.label`，否则 `变体 N`。
 *
 * `fallback` 由调用方给（同一个组里只给**没名字**的成员递增编号），所以
 * [有名字, 没名字, 有名字, 没名字] 得到 [暖色, 变体 1, 冷色, 变体 2]，而不是
 * 按节点下标跳号（`变体 2`/`变体 4` 看起来像丢了两个成员）。
 */
export function styleOf(node: ArtifactNode, fallback: number): string {
  const label = clampStyle(node.artifact.label ?? '')
  if (label) return label
  return clampStyle(VARIANT_STYLE_TEMPLATE.replace('{n}', String(fallback)))
}

/** 节点所属组（按 `variant.groupId`；没有 variant 返回 undefined）。 */
export function groupOfNode(board: BoardDoc, nodeId: string): VariantGroup | undefined {
  const node = board.nodes.find((n) => n.id === nodeId)
  if (!node || !isArtifactNode(node) || !node.variant) return undefined
  return findGroup(board, node.variant.groupId)
}

export function findGroup(board: BoardDoc, groupId: string): VariantGroup | undefined {
  return (board.groups ?? []).find((g) => g.id === groupId)
}

/** 组的成员节点（按 members 顺序，跳过不存在的 id —— 读坏文档时不抛异常）。 */
export function memberNodesOf(board: BoardDoc, group: VariantGroup): ArtifactNode[] {
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const out: ArtifactNode[] = []
  for (const id of group.members) {
    const n = byId.get(id)
    if (n && isArtifactNode(n)) out.push(n)
  }
  return out
}

/**
 * 成员的**规范顺序**（计划 §2.3 规则 7）：style 按首现序、breakpoint 按数值升序、
 * matrix 按 (breakpoint 升序, style 首现序)。arrange 与组头成员数展示共用这一份。
 */
export function orderedMemberIds(board: BoardDoc, group: VariantGroup): string[] {
  const nodes = memberNodesOf(board, group)
  if (group.axis === 'style') return nodes.map((n) => n.id)
  // 首现序 = members 数组里的位置（读文档时的顺序就是写文档时的顺序）。
  const firstSeen = new Map<string, number>()
  nodes.forEach((n, i) => {
    const style = n.variant?.style ?? ''
    if (!firstSeen.has(style)) firstSeen.set(style, i)
  })
  const num = (n: ArtifactNode): number => n.variant?.breakpoint ?? 0
  return [...nodes]
    .sort((a, b) => {
      const d = num(a) - num(b)
      if (d) return d
      return (firstSeen.get(a.variant?.style ?? '') ?? 0) - (firstSeen.get(b.variant?.style ?? '') ?? 0)
    })
    .map((n) => n.id)
}

/** 组的包围盒（世界坐标）；没有可用成员返回 null（= UI 不画框、不画组头）。 */
export function groupBounds(board: BoardDoc, groupId: string): BoardFrame | null {
  const group = findGroup(board, groupId)
  if (!group) return null
  const nodes = memberNodesOf(board, group)
  if (!nodes.length) return null
  let x0 = Infinity
  let y0 = Infinity
  let x1 = -Infinity
  let y1 = -Infinity
  for (const n of nodes) {
    x0 = Math.min(x0, n.frame.x)
    y0 = Math.min(y0, n.frame.y)
    x1 = Math.max(x1, n.frame.x + n.frame.w)
    y1 = Math.max(y1, n.frame.y + n.frame.h)
  }
  return { x: x0, y: y0, w: x1 - x0, h: y1 - y0 }
}

/** 节点上的坐标胶囊文案（style 原样，breakpoint 加 `@`；matrix 两者拼起来）。 */
export function variantChipText(ref: ArtifactVariantRef | null | undefined): string {
  if (!ref) return ''
  const parts: string[] = []
  if (ref.style) parts.push(ref.style)
  if (ref.breakpoint !== undefined) parts.push(`@${ref.breakpoint}`)
  return parts.join(' · ')
}

// —— 文档写入的公共部分 ——

/** 丢掉空 groups 数组：写盘时 schema 2 的最小文档不该多一个 `"groups": []`。 */
function withGroups(board: BoardDoc, groups: VariantGroup[]): BoardDoc {
  const { groups: _drop, ...rest } = board
  return groups.length ? { ...rest, groups } : rest
}

function withNodes(board: BoardDoc, nodes: BoardNode[]): BoardDoc {
  return { ...board, nodes }
}

/** 清掉节点的 variant（幽灵分组的唯一来源就是这里漏清）。 */
function withoutVariant(node: BoardNode): BoardNode {
  if (!isArtifactNode(node) || node.variant === undefined) return node
  const { variant: _drop, ...rest } = node
  return rest
}

/** artifact 引用的深拷贝：base 不能与成员节点共享 viewport 对象（改一处会串全板）。 */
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
/** 新 id：前缀 + 时间 + 序号 + 随机尾巴。唯一性仍由调用方对着文档查一遍（见 freshId）。 */
function rawId(prefix: string): string {
  seq = (seq + 1) % 0xffff
  return `${prefix}${Date.now().toString(36)}${seq.toString(36)}${Math.random().toString(36).slice(2, 5)}`
}

function freshId(prefix: string, taken: (id: string) => boolean): string {
  for (let i = 0; i < 1000; i++) {
    const id = rawId(prefix)
    if (!taken(id)) return id
  }
  // 1e-15 概率走到这里：宁可抛也不返回一个会覆盖别人节点的 id。
  throw new Error('variant group: 无法生成唯一 id')
}

/** layout 归一化：缺省 row/24；非整数 gap 与非法组合一律 null（由调用方报 invalid-layout）。 */
function normalizeLayout(axis: VariantGroupAxis, raw: Partial<VariantGroupLayout> | undefined): VariantGroupLayout | null {
  const mode = raw?.mode ?? 'row'
  if (mode !== 'row' && mode !== 'column' && mode !== 'matrix' && mode !== 'free') return null
  // Go 规则 6（两个方向都拒）：matrix 只与 matrix 同时出现。
  if (mode === 'matrix' && axis !== 'matrix') return null
  if (axis === 'matrix' && mode !== 'matrix') return null
  const gap = raw?.gap === undefined ? VARIANT_DEFAULT_GAP : raw.gap
  if (!finite(gap) || !Number.isInteger(gap) || gap < 0 || gap > VARIANT_GAP_MAX) return null
  return { mode, gap }
}

/** 组名 → 展示文案的唯一实现（空标题回落默认；UI 传 t() 的结果进来）。 */
export function groupTitleText(group: Pick<VariantGroup, 'title' | 'axis'>, fallback: string): string {
  const title = clampTitle(group.title ?? '')
  return title || fallback
}

// —— 1. 建组 ——

export interface CreateVariantGroupOptions {
  /** P0 只建一维组：`style`（默认）或 `breakpoint`。matrix 留 P2（传了返回 axis-unsupported）。 */
  axis?: 'style' | 'breakpoint'
  /** 组名；缺省空串 = 渲染层回落默认文案（`风格组` / `断点组`）。 */
  title?: string
  layout?: Partial<VariantGroupLayout>
  /** 显式 id（测试/导入用）；不给就生成 `vg_...`。 */
  id?: string
}

/**
 * 把选中的 artifact 节点建成一个变体组。
 *
 * 规则（逐条对应测试）：
 *   · 只接受 artifact 节点、必须未分组、去重后 ≥2 个；
 *   · id 形如 `vg_...` 且不与现有组冲突；
 *   · `base` = 首个成员的 artifact 引用（深拷贝，version 语义沿用 pin/follow）；
 *   · 每个成员写 `node.variant = {groupId, style}` 或 `{groupId, breakpoint}`；
 *   · style 优先 `artifact.label`，否则 `变体 N`（只对没名字的成员递增编号）；
 *   · breakpoint 取 viewport.w（缺省 frame.w），必须 >0 整数；**重复宽度拒绝**；
 *   · 坐标与轴不匹配（组里混入 breakpoint 坐标等）在这里不可能发生 —— 坐标就是本函数写的。
 */
export function createVariantGroup(
  board: BoardDoc,
  nodeIds: readonly string[],
  opts: CreateVariantGroupOptions = {},
): VariantResult {
  const axis: VariantGroupAxis = opts.axis ?? 'style'
  if (axis !== 'style' && axis !== 'breakpoint') return fail('axis-unsupported')
  const layout = normalizeLayout(axis, opts.layout)
  if (!layout) return fail('invalid-layout')

  // 去重（保持首次出现的顺序 = style 首现序），再判够不够。
  const ids: string[] = []
  for (const raw of nodeIds) {
    const id = String(raw ?? '').trim()
    if (!id || ids.includes(id)) continue
    ids.push(id)
  }

  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const grouped = new Set<string>()
  for (const g of board.groups ?? []) for (const m of g.members) grouped.add(m)

  const members: ArtifactNode[] = []
  for (const id of ids) {
    const node = byId.get(id)
    if (!node) return fail('member-missing')
    if (!isArtifactNode(node)) return fail('not-artifact')
    // 双向判一遍：节点带 variant，或它已经在别人的 members 里（半坏文档）。
    if (node.variant || grouped.has(id)) return fail('already-grouped')
    members.push(node)
  }
  if (members.length < 2) return fail('too-few')

  const groupId = opts.id && opts.id.trim() ? opts.id.trim() : freshId('vg_', (id) => !!findGroup(board, id))
  if (findGroup(board, groupId)) return fail('duplicate-group-id')

  // 坐标：一次算完再写，任何一条不合法就整组不动（不留"建了一半"的组）。
  const variants = new Map<string, ArtifactVariantRef>()
  const styles = new Set<string>()
  const widths = new Set<number>()
  let unnamed = 0
  for (const node of members) {
    if (axis === 'style') {
      unnamed += node.artifact.label?.trim() ? 0 : 1
      const style = styleOf(node, unnamed)
      if (styles.has(style)) return fail('duplicate-style')
      styles.add(style)
      variants.set(node.id, { groupId, style })
      continue
    }
    const breakpoint = breakpointOf(node)
    if (!breakpoint) return fail('invalid-width')
    if (widths.has(breakpoint)) return fail('duplicate-breakpoint')
    widths.add(breakpoint)
    variants.set(node.id, { groupId, breakpoint })
  }

  const group: VariantGroup = {
    id: groupId,
    title: clampTitle(opts.title ?? ''),
    axis,
    layout,
    base: cloneRef(members[0].artifact),
    members: members.map((n) => n.id),
  }
  const nodes = board.nodes.map((n) => {
    const variant = variants.get(n.id)
    return variant ? ({ ...n, variant } as BoardNode) : n
  })
  return { ok: true, board: withGroups(withNodes(board, nodes), [...(board.groups ?? []), group]), changed: true, groupId }
}

// —— 2. 解散 / 移除成员 ——

/**
 * 解散组：删 `groups` 条目 + 清**每个成员**的 `node.variant`（计划 §3.2.4）。
 *
 * 只清 members 里列出的节点不够：坏文档里可能有"variant 指向本组但不在 members"
 * 的节点，留着它们解散后就变成幽灵分组。按 groupId 清 + 按 members 清，两侧都扫。
 */
export function dissolveVariantGroup(board: BoardDoc, groupId: string): VariantResult {
  const group = findGroup(board, groupId)
  if (!group) return fail('group-missing')
  const members = new Set(group.members)
  const nodes = board.nodes.map((n) => {
    if (!isArtifactNode(n) || !n.variant) return n
    if (n.variant.groupId !== groupId && !members.has(n.id)) return n
    return withoutVariant(n)
  })
  const groups = (board.groups ?? []).filter((g) => g.id !== groupId)
  return { ok: true, board: withGroups(withNodes(board, nodes), groups), changed: true, groupId }
}

/**
 * 从组里移除一个成员（淘汰/移出）。
 *
 * 最后一个成员被移除时**自动解散**（计划 §3.2.4：不留空组）—— 空组在画布上就是
 * 一个没有成员的虚线框，用户既点不中也删不掉。
 */
export function removeVariantMember(board: BoardDoc, groupId: string, nodeId: string): VariantResult {
  const group = findGroup(board, groupId)
  if (!group) return fail('group-missing')
  if (!group.members.includes(nodeId)) return fail('not-member')
  const members = group.members.filter((id) => id !== nodeId)
  if (!members.length) {
    // 走解散：顺带清掉可能残留的 variant（members 已经空了，dissolve 仍按 groupId 扫）。
    return dissolveVariantGroup(board, groupId)
  }
  const nodes = board.nodes.map((n) => (n.id === nodeId ? withoutVariant(n) : n))
  const groups = (board.groups ?? []).map((g) => (g.id === groupId ? { ...g, members } : g))
  return { ok: true, board: withGroups(withNodes(board, nodes), groups), changed: true, groupId }
}

// —— 3. 加入成员 ——

/**
 * 往已有组里追加成员（工具条「加入组」/ 组头）。
 *
 * 只加**未分组** artifact；坐标按组轴补：
 *   · style：label 或 `变体 N`（N 接着组里已有的编号往后数），与现有 style 重复则拒；
 *   · breakpoint：viewport.w，与现有宽度重复则拒（列重叠 = 组排不出来）。
 * matrix 组留 P2：往二维组里加一个节点要先决定它落哪一行哪一列，P0 没有 matrix UI，
 * 静默选一格比不做更糟 → axis-unsupported。
 */
export function addVariantMembers(board: BoardDoc, groupId: string, nodeIds: readonly string[]): VariantResult {
  const group = findGroup(board, groupId)
  if (!group) return fail('group-missing')
  if (group.axis === 'matrix') return fail('axis-unsupported')

  const requested = nodeIds.map((raw) => String(raw ?? '').trim()).filter(Boolean)
  const ids: string[] = []
  for (const id of requested) {
    if (ids.includes(id) || group.members.includes(id)) continue
    ids.push(id)
  }
  // 全部已经在组里 = 幂等成功（不记空历史）；一个都没给才是调用方用错了。
  if (!ids.length) {
    return requested.length ? { ok: true, board, changed: false, groupId } : fail('too-few')
  }

  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const grouped = new Set<string>()
  for (const g of board.groups ?? []) for (const m of g.members) grouped.add(m)

  const added: ArtifactNode[] = []
  for (const id of ids) {
    const node = byId.get(id)
    if (!node) return fail('member-missing')
    if (!isArtifactNode(node)) return fail('not-artifact')
    if (node.variant || grouped.has(id)) return fail('already-grouped')
    added.push(node)
  }

  const existing = memberNodesOf(board, group)
  const styles = new Set<string>()
  const widths = new Set<number>()
  let unnamed = 0
  for (const n of existing) {
    const v = n.variant
    if (!v) continue
    if (v.style !== undefined) styles.add(v.style)
    if (v.breakpoint !== undefined) widths.add(v.breakpoint)
    if (v.style !== undefined && !(n.artifact.label ?? '').trim()) unnamed++
  }

  const variants = new Map<string, ArtifactVariantRef>()
  for (const node of added) {
    if (group.axis === 'style') {
      unnamed += node.artifact.label?.trim() ? 0 : 1
      const style = styleOf(node, unnamed)
      if (styles.has(style)) return fail('duplicate-style')
      styles.add(style)
      variants.set(node.id, { groupId, style })
      continue
    }
    const breakpoint = breakpointOf(node)
    if (!breakpoint) return fail('invalid-width')
    if (widths.has(breakpoint)) return fail('duplicate-breakpoint')
    widths.add(breakpoint)
    variants.set(node.id, { groupId, breakpoint })
  }

  const nodes = board.nodes.map((n) => {
    const variant = variants.get(n.id)
    return variant ? ({ ...n, variant } as BoardNode) : n
  })
  const groups = (board.groups ?? []).map((g) =>
    g.id === groupId ? { ...g, members: [...g.members, ...added.map((n) => n.id)] } : g,
  )
  return { ok: true, board: withGroups(withNodes(board, nodes), groups), changed: true, groupId }
}

// —— 4. 改名 / 改布局 ——

/**
 * 改组名。空标题**允许**（计划 §3.2.4：组名可空，渲染层回落 `风格组`/`断点组`），
 * 超 80 码位按码位截断（与 artifact.label 同规则；安静截断比"保存时被 Go 拒"好）。
 */
export function renameVariantGroup(board: BoardDoc, groupId: string, title: string): VariantResult {
  const group = findGroup(board, groupId)
  if (!group) return fail('group-missing')
  const next = clampTitle(title)
  if (next === (group.title ?? '')) return { ok: true, board, changed: false, groupId }
  const groups = (board.groups ?? []).map((g) => (g.id === groupId ? { ...g, title: next } : g))
  return { ok: true, board: withGroups(board, groups), changed: true, groupId }
}

/**
 * 改组的排布（row/column/free，gap 0..200 整数）。
 *
 * matrix 只允许配 axis=matrix，axis=matrix 也只允许 mode=matrix（Go 规则 6 两个方向
 * 都拒）。P0 没有 matrix 组的创建入口，所以这条在这里只是**不放过坏输入**。
 */
export function setVariantGroupLayout(
  board: BoardDoc,
  groupId: string,
  layout: Partial<VariantGroupLayout>,
): VariantResult {
  const group = findGroup(board, groupId)
  if (!group) return fail('group-missing')
  const next = normalizeLayout(group.axis, layout)
  if (!next) return fail('invalid-layout')
  if (group.layout.mode === next.mode && group.layout.gap === next.gap) {
    return { ok: true, board, changed: false, groupId }
  }
  const groups = (board.groups ?? []).map((g) => (g.id === groupId ? { ...g, layout: next } : g))
  return { ok: true, board: withGroups(board, groups), changed: true, groupId }
}

// —— 5. 整理（重排 frame）——

/**
 * 按 `layout.mode` 重排成员 frame（计划 §3.2.4 / §3.6.6 的「一键整理变体组」）。
 *
 * 规则：
 *   · 起点 = 组的包围盒左上角（不跳到别处：用户摆的位置就是组的家）；
 *   · row 横排、column 纵排，间距 `layout.gap`；**每个成员的 w/h 不变**；
 *   · 顺序 = `orderedMemberIds`（style 首现序 / breakpoint 数值升序 / matrix 二维）；
 *   · `mode='free'` = 用户手动摆放，整理是空操作（返回 changed=false）；
 *   · **不改 viewport、不重截**：P0 最小闭环只动 frame。style 组统一到 base 的 viewport
 *     是计划 §3.6.6 的完整语义，但它要重截 N 张图（几百 MB 解码 + 原生视图让位），
 *     留 P1；这里只有 frame 重排，所以 `arrange` 永远不会改变成员渲染的是哪一版/哪个宽度。
 */
export function arrangeVariantGroup(board: BoardDoc, groupId: string): VariantResult {
  const group = findGroup(board, groupId)
  if (!group) return fail('group-missing')
  if (group.layout.mode === 'free') return { ok: true, board, changed: false, groupId }
  if (group.axis === 'matrix' || group.layout.mode === 'matrix') return fail('axis-unsupported')

  const order = orderedMemberIds(board, group)
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const nodes = order.map((id) => byId.get(id)).filter((n): n is ArtifactNode => !!n && isArtifactNode(n))
  if (nodes.length < 2) return { ok: true, board, changed: false, groupId }
  const bounds = groupBounds(board, groupId)
  if (!bounds) return { ok: true, board, changed: false, groupId }

  const gap = group.layout.gap
  const moves = new Map<string, { x: number; y: number }>()
  let cursorX = bounds.x
  let cursorY = bounds.y
  for (const n of nodes) {
    if (group.layout.mode === 'column') {
      moves.set(n.id, { x: Math.round(bounds.x), y: Math.round(cursorY) })
      cursorY += n.frame.h + gap
    } else {
      moves.set(n.id, { x: Math.round(cursorX), y: Math.round(bounds.y) })
      cursorX += n.frame.w + gap
    }
  }
  let changed = false
  const nextNodes = board.nodes.map((n) => {
    const at = moves.get(n.id)
    if (!at || !isArtifactNode(n)) return n
    if (n.frame.x === at.x && n.frame.y === at.y) return n
    changed = true
    return { ...n, frame: { ...n.frame, x: at.x, y: at.y } }
  })
  if (!changed) return { ok: true, board, changed: false, groupId }
  return { ok: true, board: withNodes(board, nextNodes), changed: true, groupId }
}

// —— 6. 复制节点 ——

export interface DuplicateVariantNodeOptions {
  /** label 后缀；UI 传译好的文案。缺省 ` 副本`。 */
  suffix?: string
}

/**
 * 复制一个 artifact 节点（右键「复制」/ ⌘D）。
 *
 * 与旧右键复制（直接 `applyOps(add_node)`，把 variant 原样带过去却不加 members）的
 * 差别就在**分组**：那条路径会造出"variant 指向组、members 里没有它"的幽灵变体，
 * 保存时被 Go 判 BOARD_INVALID。这个函数是复制 artifact 的唯一入口。
 *
 * 分组规则：
 *   · 未分组 → 普通副本；
 *   · **style 组** → 追加进同组，style 坐标 = 原坐标 + 后缀（重名时再补 ` 2`/` 3`…）；
 *   · **breakpoint 组**（含 matrix）→ 副本**不进组**。理由：副本的 viewport 与源节点
 *     相同 ⇒ 断点宽度必然重复，而重复宽度在本模型里是硬错误（列会重叠）。为了"复制
 *     成功"强行塞进去，等于把一次复制变成一份存不下的文档；所以副本留在组外（
 *     `joined:false, reason:'breakpoint-conflict'`），用户改完宽度再用「加入组」。
 *   · 源节点的 variant 指向一个不存在的组（坏文档）→ 副本按未分组处理，不带 variant。
 *
 * label：源有 label 就加后缀（≤80 码位）；源没有 label 就不编一个（卡片头本来就回落到
 * 入口名，凭空写一个「副本」既不是名字也占掉了回退）。
 */
export function duplicateArtifactNode(
  board: BoardDoc,
  nodeId: string,
  opts: DuplicateVariantNodeOptions = {},
): VariantResult {
  const src = board.nodes.find((n) => n.id === nodeId)
  if (!src) return fail('node-missing')
  if (!isArtifactNode(src)) return fail('not-artifact')
  const suffix = opts.suffix ?? VARIANT_COPY_SUFFIX
  const id = freshId('n_', (newId) => board.nodes.some((n) => n.id === newId))

  const label = (src.artifact.label ?? '').trim()
    ? takeRunes(`${src.artifact.label}${suffix}`, VARIANT_TITLE_MAX)
    : undefined

  let variant: ArtifactVariantRef | undefined
  let joined = false
  let reason: VariantGroupReason | undefined
  const sourceGroup = src.variant ? findGroup(board, src.variant.groupId) : undefined
  if (src.variant && !sourceGroup) {
    // 坏文档：variant 指向不存在的组。副本不继承幽灵坐标（否则复制就复制了坏数据）。
    variant = undefined
  } else if (sourceGroup && src.variant) {
    if (sourceGroup.axis === 'style') {
      const taken = new Set(memberNodesOf(board, sourceGroup).map((n) => n.variant?.style ?? ''))
      const base = clampStyle(`${src.variant.style ?? styleOf(src, 1)}${suffix}`) || styleOf(src, 1)
      let style = base
      for (let i = 2; taken.has(style) && i < 1000; i++) style = clampStyle(`${base} ${i}`)
      variant = { groupId: sourceGroup.id, style }
      joined = true
    } else {
      // breakpoint / matrix：副本宽度必然与源相同（同 viewport）⇒ 不加组。
      reason = 'breakpoint-conflict'
      joined = false
    }
  }

  const copy: ArtifactNode = {
    id,
    kind: 'artifact',
    frame: {
      ...src.frame,
      x: Math.round(src.frame.x + VARIANT_COPY_OFFSET),
      y: Math.round(src.frame.y + VARIANT_COPY_OFFSET),
    },
    artifact: {
      ...cloneRef(src.artifact),
      ...(label !== undefined ? { label } : {}),
    },
    ...(variant ? { variant } : {}),
  }

  let next = withNodes(board, [...board.nodes, copy])
  let groupId: string | undefined
  const joinedGroupId = variant?.groupId
  if (joinedGroupId) {
    groupId = joinedGroupId
    const groups = (board.groups ?? []).map((g) =>
      g.id === joinedGroupId ? { ...g, members: [...g.members, id] } : g,
    )
    next = withGroups(next, groups)
  }
  return { ok: true, board: next, changed: true, nodeId: id, groupId, joined, ...(reason ? { reason } : {}) }
}

// —— 7. 删节点后的清理 ——

/**
 * 删除节点后的组清理（store 的 `removeNodes` / `remove_node` op 都要调）。
 *
 * 三件事：把已不存在的 id 从 members 里剔掉、清掉节点的 variant、删空组。
 * 返回入参本身（`changed=false`）当没有任何变化 —— store 不必多记一条历史。
 *
 * 为什么在这里也接受"文档里本来就不存在的 id"：删除 op 可能一次删多个，调用方
 * 只传"被删掉的 id"，不保证它们都还在文档里（重复点删除/撤销后重放）。
 */
export function pruneVariantGroups(board: BoardDoc, removedNodeIds: readonly string[]): VariantResult {
  const removed = new Set(removedNodeIds.filter(Boolean))
  const existing = new Set(board.nodes.map((n) => n.id))
  const alive = (id: string): boolean => existing.has(id) && !removed.has(id)

  let changed = false
  const groups: VariantGroup[] = []
  for (const g of board.groups ?? []) {
    const members = g.members.filter(alive)
    if (members.length === g.members.length) {
      groups.push(g)
      continue
    }
    changed = true
    if (members.length) groups.push({ ...g, members })
  }

  // 存活组里的成员集合（双向一致性判据）。
  const kept = new Map<string, Set<string>>()
  for (const g of groups) kept.set(g.id, new Set(g.members))
  const nodes = board.nodes.map((n) => {
    if (!isArtifactNode(n) || !n.variant) return n
    if (removed.has(n.id)) return n
    const members = kept.get(n.variant.groupId)
    // 组没了 / 自己不在 members 里 / 成员表里已经没有它 → 清掉 variant。
    if (members && members.has(n.id)) return n
    changed = true
    return withoutVariant(n)
  })

  if (!changed) return { ok: true, board, changed: false }
  return { ok: true, board: withGroups(withNodes(board, nodes), groups), changed: true }
}

// —— 8. 只读校验（测试 + store 防御）——

/**
 * 校验问题码。与 `VariantGroupErrorCode` 分开：这些是**读到坏文档**时的形状诊断，
 * 不是某次操作被拒的原因（有的码在操作里根本不会出现，比如 ghost-group）。
 */
export type VariantGroupIssueCode =
  | 'group-duplicate-id'
  | 'member-missing'
  | 'member-not-artifact'
  | 'node-in-multiple-groups'
  | 'ghost-group'
  | 'ghost-variant'
  | 'member-no-variant'
  | 'variant-mismatch'
  | 'variant-axis-mismatch'
  | 'duplicate-breakpoint'
  | 'duplicate-style'
  /** P2-B：矩阵组里同一 (style, breakpoint) 出现两次（两格叠放 = 有一个成员看不见）。 */
  | 'duplicate-cell'
  | 'layout-axis-mismatch'
  | 'title-too-long'

export interface VariantGroupIssue {
  code: VariantGroupIssueCode
  groupId?: string
  nodeId?: string
}

/**
 * 文档里所有变体组的不一致（计划 §2.3 的一致性规则 1–8 + §2.6 的坐标规则）。
 *
 * 纯只读：不改输入、不抛异常、不修文档。`groupIds` 可限定只检查某几个组（store 每次
 * 操作后只校验**受影响的那个组**，这样用户手上已有的历史坏数据不会挡住新操作）。
 */
export function variantGroupIssues(board: BoardDoc, opts: { groupIds?: readonly string[] } = {}): VariantGroupIssue[] {
  const issues: VariantGroupIssue[] = []
  const only = opts.groupIds ? new Set(opts.groupIds) : null
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const seen = new Set<string>()
  const memberOf = new Map<string, string>()

  for (const g of board.groups ?? []) {
    if (seen.has(g.id)) {
      issues.push({ code: 'group-duplicate-id', groupId: g.id })
      continue
    }
    seen.add(g.id)
    if (only && !only.has(g.id)) continue
    if (g.title !== undefined && takeRunes(String(g.title).trim(), VARIANT_TITLE_MAX + 1).length > VARIANT_TITLE_MAX) {
      issues.push({ code: 'title-too-long', groupId: g.id })
    }
    const layout = normalizeLayout(g.axis, g.layout)
    if (!layout) issues.push({ code: 'layout-axis-mismatch', groupId: g.id })
    const styles = new Set<string>()
    const widths = new Set<number>()
    /** matrix 组的已占用单元格（style ⨯ breakpoint）。 */
    const cells = new Set<string>()
    for (const id of g.members) {
      const node = byId.get(id)
      if (!node) {
        issues.push({ code: 'member-missing', groupId: g.id, nodeId: id })
        continue
      }
      if (!isArtifactNode(node)) {
        issues.push({ code: 'member-not-artifact', groupId: g.id, nodeId: id })
        continue
      }
      const prev = memberOf.get(id)
      if (prev !== undefined && prev !== g.id) {
        issues.push({ code: 'node-in-multiple-groups', groupId: g.id, nodeId: id })
      }
      memberOf.set(id, g.id)
      const v = node.variant
      if (!v) {
        issues.push({ code: 'member-no-variant', groupId: g.id, nodeId: id })
        continue
      }
      if (v.groupId !== g.id) {
        issues.push({ code: 'variant-mismatch', groupId: g.id, nodeId: id })
      }
      if (g.axis === 'style') {
        if (!v.style || v.breakpoint !== undefined) {
          issues.push({ code: 'variant-axis-mismatch', groupId: g.id, nodeId: id })
        } else {
          if (styles.has(v.style)) issues.push({ code: 'duplicate-style', groupId: g.id, nodeId: id })
          styles.add(v.style)
        }
        continue
      }
      if (g.axis === 'matrix') {
        // P2-B：Go 的 matrix 规则是"style 与 >0 的 breakpoint **同时**存在"（多一个都不算
        // 少，少一个就是坐标与轴不匹配）。重复只按 (style, breakpoint) 判 —— 同一行不同
        // 宽度、同一列不同风格都是合法的，重复的只有"同一格"。
        if (!v.style || !v.breakpoint || v.breakpoint <= 0 || !Number.isInteger(v.breakpoint)) {
          issues.push({ code: 'variant-axis-mismatch', groupId: g.id, nodeId: id })
          continue
        }
        const key = `${v.style}\u0000${v.breakpoint}`
        if (cells.has(key)) issues.push({ code: 'duplicate-cell', groupId: g.id, nodeId: id })
        cells.add(key)
        continue
      }
      if (!v.breakpoint || v.breakpoint <= 0 || !Number.isInteger(v.breakpoint) || v.style !== undefined) {
        issues.push({ code: 'variant-axis-mismatch', groupId: g.id, nodeId: id })
        continue
      }
      if (widths.has(v.breakpoint)) issues.push({ code: 'duplicate-breakpoint', groupId: g.id, nodeId: id })
      widths.add(v.breakpoint)
    }
  }

  for (const n of board.nodes) {
    if (!isArtifactNode(n) || !n.variant) continue
    const gid = n.variant.groupId
    const group = findGroup(board, gid)
    if (!group) {
      issues.push({ code: 'ghost-group', nodeId: n.id })
      continue
    }
    if (only && !only.has(gid)) continue
    if (memberOf.get(n.id) !== gid && !group.members.includes(n.id)) {
      issues.push({ code: 'ghost-variant', groupId: gid, nodeId: n.id })
    }
  }
  return issues
}
