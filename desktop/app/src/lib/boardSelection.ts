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
