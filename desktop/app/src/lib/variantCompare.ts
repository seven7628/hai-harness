// 变体组**对比模式**（P2-A，计划 §3.2.3 / §3.6.3 / §5.4-3）的纯模型。
//
// 与 lib/variantGroup.ts 同一条纪律：不 import React / DOM / store / i18n，只有
// 「文档 + 尺寸进 → 结论出」的函数，因此每条规则都能在 Node 里钉住
// （scripts/test-variant-compare.mjs）。store 只负责"保存视口 / 一次 commitBoard"，
// UI 只负责把结论画出来。
//
// 对比模式**不是文档状态**：它不写 board、不落盘、不进历史。这里没有任何写文档的函数
// —— 设基准走 store 里的一次 commitBoard，淘汰走既有 removeNodes，本文件只给判断。

import {
  isArtifactNode,
  type ArtifactNode,
  type BoardDoc,
  type BoardFrame,
  type BoardNode,
  type BoardViewport,
  type VariantGroup,
} from './board'
import {
  createVariantGroup,
  findGroup,
  groupBounds,
  orderedMemberIds,
  variantChipText,
  type VariantGroupErrorCode,
} from './variantGroup'

/** 对比墙的统一缩放档位：所有成员在 1:1 下比较，视觉差异才是真的差异。 */
export const COMPARE_K = 1
/** 顶部留白默认值（对比条高度 + 一点呼吸）：成员顶部不会被对比条压住。 */
export const COMPARE_TOP = 96
/** 顶部留白的下限：再小就是"贴边"，组头和对比条会打架。 */
export const COMPARE_TOP_MIN = 24
/** 顶部留白的上限：画布再高也不该把内容推到半屏以下。 */
export const COMPARE_TOP_MAX = 320
/** 恢复视口的合法缩放区间（与 clampZoom 同口径，防止恢复到一个"看不见东西"的档位）。 */
export const COMPARE_K_MIN = 0.05
export const COMPARE_K_MAX = 8

/**
 * 对比模式的前置条件错误码（store 透出，UI 翻 `cv.compare.err.<code>`）。
 *
 * 与 `VariantGroupErrorCode` 分开：那些是"写文档被拒"，这些是"进不了对比"。
 */
export type CompareIssueCode =
  /** 文档里没有这个组（刚被解散 / 换板残留的 groupId）。 */
  | 'group-missing'
  /** 可用成员 < 2：一个成员没有"对比"可言。 */
  | 'too-few'
  /** members 里有 id 在文档里找不到 / 不是 artifact 节点（读到坏文档）。 */
  | 'member-missing'

/** 一次进入对比的结论（store 用；UI 只需要 error）。 */
export type CompareEnterResult = { ok: true; groupId: string } | { ok: false; error: CompareIssueCode | 'not-ready' }

/** 成员的展示文案：坐标胶囊优先，其次产物 label，最后调用方给的兜底（`节点`）。 */
export function compareMemberLabel(node: ArtifactNode | null | undefined, fallback = ''): string {
  if (!node) return fallback
  const chip = variantChipText(node.variant)
  if (chip) return chip
  const label = String(node.artifact?.label ?? '').trim()
  return label || fallback
}

/** 组的成员节点（按 `orderedMemberIds` 的规范顺序），过滤掉不存在 / 非 artifact / 引用残缺的。 */
export function compareMembers(board: BoardDoc, groupId: string): ArtifactNode[] {
  const group = findGroup(board, groupId)
  if (!group) return []
  const byId = new Map<string, ArtifactNode>()
  for (const n of board.nodes) {
    if (isArtifactNode(n) && n.id && !byId.has(n.id)) byId.set(n.id, n)
  }
  const out: ArtifactNode[] = []
  for (const id of orderedMemberIds(board, group)) {
    const node = byId.get(id)
    if (!node) continue
    // 坏引用（没有产物 id）不参与对比：它连"看哪一份"都答不出来。
    if (!String(node.artifact?.artifactId ?? '').trim()) continue
    out.push(node)
  }
  return out
}

/**
 * 组的基准成员：按 `group.base` 的 (artifactId, version, entry) 找节点。
 *
 * 为什么按三元组而不是"第一个成员"：基准是用户显式设过的引用（计划 §3.2.4），
 * 成员被删/重排之后仍要能认出来；找不到就是 null（UI 不标"基准"），不猜。
 */
export function compareBaseMember(board: BoardDoc, group: VariantGroup | null | undefined): ArtifactNode | null {
  const base = group?.base
  if (!base || !String(base.artifactId ?? '').trim()) return null
  const members = new Set(group?.members ?? [])
  const entry = String(base.entry ?? '')
  const version = Number(base.version)
  for (const n of board.nodes) {
    if (!isArtifactNode(n) || !members.has(n.id)) continue
    const ref = n.artifact
    if (ref.artifactId !== base.artifactId) continue
    if (Number(ref.version) !== (Number.isFinite(version) ? version : 0)) continue
    if (String(ref.entry ?? '') !== entry) continue
    return n
  }
  return null
}

function finite(n: unknown): n is number {
  return typeof n === 'number' && Number.isFinite(n)
}

/** 顶部留白归一化：非法值回落默认，再夹到 [MIN, MAX]，且不超过画布一半（小窗也不贴顶）。 */
function clampTop(raw: unknown, sizeH: number): number {
  const value = finite(raw) ? raw : COMPARE_TOP
  const clamped = Math.min(COMPARE_TOP_MAX, Math.max(COMPARE_TOP_MIN, value))
  const half = sizeH > 0 ? sizeH / 2 : clamped
  return Math.min(clamped, half)
}

/**
 * 对比视口：`k=1`，水平居中（`x=(size.w-bounds.w)/2-bounds.x`），顶部留 `top`。
 *
 * 为什么只水平居中、不垂直居中：成员是整页卡片，高度可能是可视区的好几倍；垂直居中
 * 会把页面顶部推出画布（原生视图越界会被裁，I7）。贴顶 + 顶部留白是唯一稳定的。
 *
 * 尺寸/包围盒非法（非有限数、非正宽高）返回 null —— 调用方按"还没量好"处理，
 * 不要拿一个 NaN 视口去 set。
 */
export function compareViewportFor(
  bounds: BoardFrame | null | undefined,
  size: { w: number; h: number } | null | undefined,
  opts: { top?: number } = {},
): BoardViewport | null {
  if (!bounds || !size) return null
  if (!finite(bounds.x) || !finite(bounds.y) || !finite(bounds.w) || !finite(bounds.h)) return null
  if (!(bounds.w > 0) || !(bounds.h > 0)) return null
  if (!finite(size.w) || !finite(size.h)) return null
  if (!(size.w > 0) || !(size.h > 0)) return null
  const top = clampTop(opts.top, size.h)
  return {
    k: COMPARE_K,
    x: (size.w - bounds.w) / 2 - bounds.x,
    y: top - bounds.y,
  }
}

/** 保存的视口能不能原样恢复：形状/有限数/缩放区间任一不满足 → null（不恢复，别把画布搞丢）。 */
export function compareViewportRestore(saved: BoardViewport | null | undefined): BoardViewport | null {
  if (!saved || typeof saved !== 'object') return null
  const { x, y, k } = saved
  if (!finite(x) || !finite(y) || !finite(k)) return null
  if (k < COMPARE_K_MIN || k > COMPARE_K_MAX) return null
  return { x, y, k }
}

/**
 * 进入对比的前置条件（store 的防御闸）：返回错误码或 null。
 *
 * 三条分开报是为了让人话准确：「组不存在」和「只有一个成员」对用户是两个不同的
 * 修复动作（前者去重建组，后者再加一张卡）。
 */
export function compareIssue(board: BoardDoc, groupId: string): CompareIssueCode | null {
  const id = String(groupId ?? '')
  if (!id) return 'group-missing'
  const group = findGroup(board, id)
  if (!group) return 'group-missing'
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  for (const memberId of group.members) {
    const node = byId.get(memberId)
    if (!node || !isArtifactNode(node)) return 'member-missing'
    if (!String(node.artifact?.artifactId ?? '').trim()) return 'member-missing'
  }
  if (compareMembers(board, id).length < 2) return 'too-few'
  return null
}

/** 组包围盒（给 store 算对比视口用；不存在/无成员 → null）。 */
export function compareBounds(board: BoardDoc, groupId: string): BoardFrame | null {
  return groupBounds(board, groupId)
}

// —— ⌥+点击 / 右键「与当前对比」：**一对节点**进对比 ——

/**
 * 一对节点进对比的计划。
 *
 * | kind      | 含义                                                     | 调用方的动作 |
 * |-----------|----------------------------------------------------------|--------------|
 * | `enter`   | 点到的节点已经在某个组里                                  | 直接进这个组 |
 * | `group`   | 两个都是未分组的 artifact，且**能**建成一个 style 组       | 先建组（一次 commitBoard）再进 |
 * | `select`  | 凑不成一对（只选了一个 / 点了非 artifact / 选中里不止一个候选） | **静默**退回普通点击选中 |
 * | `blocked` | 用户明确要比，但文档当前不允许（对手在别的组 / 风格撞名…）  | toast 出确切原因 |
 *
 * 为什么把「能不能建组」也算在这里：`createVariantGroup` 的失败码很具体
 * （`duplicate-style` / `already-grouped` …），而"建了一半的组"是绝不能落盘的。
 * 在计划阶段先跑一次真校验，store 执行时再跑一次 —— 两次输入相同，结论相同。
 */
export type ComparePairPlan =
  | { kind: 'enter'; groupId: string }
  | { kind: 'group'; ids: [string, string] }
  | { kind: 'select' }
  | { kind: 'blocked'; reason: ComparePairBlock }

/** 一对节点进不了对比的原因：建组族的码 + 进对比族的码，两族都可能有。 */
export type ComparePairBlock = VariantGroupErrorCode | CompareIssueCode

/** 一对节点进对比的结果码：`no-pair` 不是错误（调用方退回普通选中，不要 toast）。 */
export type ComparePairError = ComparePairBlock | 'no-pair' | 'not-ready' | 'inconsistent'

function usableArtifact(node: BoardNode | undefined): node is ArtifactNode {
  return !!node && isArtifactNode(node) && !!String(node.artifact?.artifactId ?? '').trim()
}

/**
 * 「⌥+点击的 clicked 与当前选区里那一个比」的计划（纯函数）。
 *
 * 三条规则，按顺序命中：
 *   ① 点到的节点**已经有组** → 进它自己的组。用户显式分过的组就是他的对比语境，
 *      这时再去看第二个节点是谁只会制造歧义（plan §3.2.3：一个节点只属于一个组）。
 *   ② 没组：拿选区里**唯一**的那个别的 artifact 当对手。
 *      对手也已经有组 → 不偷偷并组（会破坏那个组的不变量），报 `already-grouped`。
 *   ③ 两个都干净 → 先用 `createVariantGroup` 真校验一次 style 组，能建就建，不能建就报码。
 */
export function planComparePair(
  board: BoardDoc,
  selection: readonly string[],
  clickedId: string,
): ComparePairPlan {
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const clicked = byId.get(String(clickedId ?? ''))
  if (!usableArtifact(clicked)) return { kind: 'select' }

  const own = String(clicked.variant?.groupId ?? '')
  if (own) {
    // 组 id 在文档里找不到 = 半坏文档：报"组不在了"，别进一个不存在的语境。
    if (!findGroup(board, own)) return { kind: 'blocked', reason: 'group-missing' }
    return { kind: 'enter', groupId: own }
  }

  const partners: ArtifactNode[] = []
  const seen = new Set<string>()
  for (const id of selection) {
    if (id === clicked.id || seen.has(id)) continue
    seen.add(id)
    const n = byId.get(id)
    if (usableArtifact(n)) partners.push(n)
  }
  // 0 个：没有对手可谈"对比"；>1 个：不替用户挑。两种都退回普通选中。
  if (partners.length !== 1) return { kind: 'select' }
  const partner = partners[0]
  if (String(partner.variant?.groupId ?? '')) return { kind: 'blocked', reason: 'already-grouped' }

  const trial = createVariantGroup(board, [partner.id, clicked.id], { axis: 'style' })
  if (!trial.ok) return { kind: 'blocked', reason: trial.error }
  return { kind: 'group', ids: [partner.id, clicked.id] }
}

/**
 * 失败码 → 翻译键。
 *
 * 两族错误码共用一条出口，UI 不必知道"这个码是谁给的"：
 *   · 进对比族（group-missing / too-few / member-missing / not-ready）走 `cv.compare.err.*`；
 *   · 建组族走 `cv.variant.err.*`，但 `duplicate-style` / `already-grouped` 换成更贴"对比"的说法。
 */
export function compareFailKey(code: string): string {
  if (code === 'duplicate-style') return 'cv.compare.err.duplicate-style'
  if (code === 'already-grouped') return 'cv.compare.err.already-grouped'
  if (code === 'group-missing' || code === 'too-few' || code === 'member-missing' || code === 'not-ready') {
    return `cv.compare.err.${code}`
  }
  return `cv.variant.err.${code}`
}
