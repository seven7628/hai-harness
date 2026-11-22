// 统一选区（Design Workbench Phase 3，计划 §5.1 / 规格 §5）。
//
// 纯函数模块：**不 import** React / DOM / store。SelectionRef 是 UI 手势、Design Mode
// 的 chip、Artifacts 多选与 Ask Agent 之间唯一的身份契约 —— 它只描述"选了什么"，
// 不携带内容字节，也不携带文件路径（规格 §5 规则 4：Ask 只收 ref + 摘要）。
//
// 四条规则（规格 §5）：
//   ① 必须带 boardId：跨 Board 不共享（两块板上的同 id 节点是两回事）；
//   ② 涉及 Artifact 的选区必须带 artifactId + version + entry —— 没有版本的选区无效；
//   ③ HTML 元素带 selector，有 nid 就带上（重定位比 CSS 选择器稳）；
//   ④ 选区不持久化：BoardDoc 只存节点/元素，选中状态是会话内的事。
//
// 为什么不用一个宽结构体（所有字段可选）+ kind 字段：那样每个读点都要自己判"这个字段
// 该不该在"，漏判的症状是 Ask prompt 里出现半条 ref（有 nodeId 没 version）。四变体
// 判别联合让"缺字段"在编译期就红，运行期只剩 DOM 事件那一个入口需要收敛。

import type { BoardDoc } from './board'
import type { ArtifactChip } from './artifactSelection'

export type SelectionRef =
  | { kind: 'board_node'; boardId: string; nodeId: string }
  | { kind: 'artifact'; boardId: string; nodeId: string; artifactId: string; version: number; entry: string }
  | {
      kind: 'html_element'
      boardId: string
      nodeId: string
      artifactId: string
      version: number
      selector: string
      nid?: string
    }
  | { kind: 'board_element'; boardId: string; elementId: string }

/**
 * 选区的稳定唯一键：同一个 ref 永远同一个字符串，不同 ref 不许撞。
 *
 * 用途是**去重与比较**（多选时"这两个 chip 是不是同一个东西"、Agent 回执对账），
 * 不是持久化键 —— 版本变化会得到不同的键（`...@3` → `...@4`），这正是我们要的：
 * 改稿后的选区指向新版本，不能和旧版本的选区合并。
 *
 * 分隔符假设 id 里不含 `:`（Board/Artifact/节点 id 都是 `art_x` / `n_xxx` 这类）。
 */
export function selectionKey(ref: SelectionRef): string {
  switch (ref.kind) {
    case 'board_node':
      return `${ref.boardId}:node:${ref.nodeId}`
    case 'artifact':
      return `${ref.boardId}:artifact:${ref.nodeId}@${ref.version}`
    case 'html_element':
      // nid 优先：同一个元素在改稿后 CSS 选择器可能变（行号重排），nid 是页内稳定锚点。
      return `${ref.boardId}:html:${ref.nodeId}@${ref.version}:${ref.nid ?? ref.selector}`
    case 'board_element':
      return `${ref.boardId}:el:${ref.elementId}`
  }
}

/** 两个选区是不是同一个（键相等）。多选去重 / chip 高亮都走它。 */
export function isSameSelection(a: SelectionRef | undefined, b: SelectionRef | undefined): boolean {
  if (!a || !b) return a === b
  return selectionKey(a) === selectionKey(b)
}

/**
 * DOM 选区事件 → SelectionRef。
 *
 * `nodeId` 必须由 FocusView 的映射提供（`boardFocusBySrcPath`），**不能猜**：
 * 普通预览标签里的 DOM 选区没有 Board 归属，只能当预览 chip 用，不许进 Ask
 * （计划 §5.1：没有 nodeId 的 DOM 选区不允许进入 Ask）。所以这个函数的入参里
 * nodeId 是必填的 —— 调用方拿不到 nodeId 时就不该调它。
 *
 * `nid` 用条件展开：没有就不要有键（`nid: undefined` 会让序列化后的 ref 多一个
 * 空字段，和"本来就没有"分不清）。
 */
export function htmlSelectionRef(input: {
  boardId: string
  nodeId: string
  artifactId: string
  version: number
  selector: string
  nid?: string
}): SelectionRef {
  return {
    kind: 'html_element',
    boardId: input.boardId,
    nodeId: input.nodeId,
    artifactId: input.artifactId,
    version: input.version,
    selector: input.selector,
    ...(input.nid ? { nid: input.nid } : {}),
  }
}
// —— Phase 3 UI 接线（计划 §5.5 / §6.2） ——
//
// 下面两个函数是"画布选中 → SelectionRef"与"DOM 选区 chip → SelectionRef"的唯一收敛点。
// 两者都在这里（而不是各自组件里）是因为它们必须**同一套规则**：id 不认识就丢、没有
// 版本就丢、重复就合并。散到组件里之后，两处漏一条判据的表现是 Agent 收到半条 ref。

/**
 * Board 画布上的选中 id → SelectionRef[]。
 *
 * `boardId` 必须由调用方给（store 的 `source.artifactId`）：BoardDoc 里**没有**自己的 id
 * —— 身份属于文档所在的产物，硬塞进 board.json 会让同一份内容复制到别的产物后认错自己。
 * 没有 boardId 时返回空数组而不是伪造一个：规格 §5 规则 1 说没有 boardId 的选区无效，
 * fail closed 比给 Agent 一条不能落地的 ref 好（后者会变成"改了但没生效"）。
 *
 * 顺序 = 用户选中的顺序（chips 与 prompt 都按它渲染，跳序会让"第一个"失去意义）；
 * 不认识的 id 静默丢弃（选中态可能比节点多活一帧：节点刚被删）。
 */
export function selectionRefsForBoard(
  board: BoardDoc,
  selection: readonly string[],
  boardId?: string,
  /**
   * follow latest（version=0）的节点要带哪个具体版本进 ref。
   *
   * 缺省 = 不解析，这种节点按"没有版本"丢弃（P0-4 之前的行为）。要支持 follow latest
   * 的选区，调用方传 `(id) => latestVersionOf(artifacts.items, id)` —— 解析不出来仍然
   * 丢弃：给 Agent 一条 version=0 的 ref 等于让它去改"不知道哪一版"。
   */
  resolveVersion?: (artifactId: string) => number,
): SelectionRef[] {
  const bid = String(boardId ?? '').trim()
  if (!bid) return []
  const byId = new Map(board.nodes.map((n) => [n.id, n]))
  const out: SelectionRef[] = []
  const seen = new Set<string>()
  for (const raw of selection ?? []) {
    const node = byId.get(String(raw ?? ''))
    if (!node) continue
    // ArtifactNode 的引用没有版本 = 无效选区（规格 §5 规则 2）：宁可少一条，不给半条。
    // follow latest（0）先尝试解析成具体版本；解析不出来就按"没有版本"丢弃。
    let version = node.kind === 'artifact' ? node.artifact.version : 0
    if (node.kind === 'artifact' && version === 0) {
      version = Math.floor(Number(resolveVersion?.(node.artifact.artifactId) ?? 0) || 0)
    }
    if (node.kind === 'artifact' && (!node.artifact.artifactId || !(version > 0))) continue
    const ref: SelectionRef = node.kind === 'artifact'
      ? {
          kind: 'artifact',
          boardId: bid,
          nodeId: node.id,
          artifactId: node.artifact.artifactId,
          version,
          entry: node.artifact.entry,
        }
      : { kind: 'board_element', boardId: bid, elementId: node.id }
    const key = selectionKey(ref)
    if (seen.has(key)) continue
    seen.add(key)
    out.push(ref)
  }
  return out
}

/**
 * 预览里的 DOM 选区 chip → html_element SelectionRef[]。
 *
 * 只有**元素级** chip 能转：文本/框选没有稳定 selector（重定位靠不住，规格 §5 规则 3），
 * 版本为 0 的 chip 指向"不知道哪一版"，同样丢弃。`focus` 是 `boardFocusBySrcPath` 的
 * 命中项 —— 它证明这条选区属于 Board 上的某个节点，这是它进入 Ask 的唯一凭据。
 *
 * nid 用条件展开（见 htmlSelectionRef）：没有就不要有键。
 */
export function htmlSelectionRefsFromChips(
  chips: readonly ArtifactChip[],
  focus: { boardId: string; nodeId: string },
): SelectionRef[] {
  const boardId = String(focus.boardId ?? '').trim()
  const nodeId = String(focus.nodeId ?? '').trim()
  if (!boardId || !nodeId) return []
  const out: SelectionRef[] = []
  const seen = new Set<string>()
  for (const chip of chips ?? []) {
    const selector = String(chip?.selector ?? '').trim()
    const artifactId = String(chip?.artifactId ?? '').trim()
    const version = Number(chip?.version ?? 0) || 0
    if (!selector || !artifactId || version <= 0) continue
    const ref = htmlSelectionRef({
      boardId,
      nodeId,
      artifactId,
      version,
      selector,
      ...(chip.dataNid ? { nid: chip.dataNid } : {}),
    })
    const key = selectionKey(ref)
    if (seen.has(key)) continue
    seen.add(key)
    out.push(ref)
  }
  return out
}
