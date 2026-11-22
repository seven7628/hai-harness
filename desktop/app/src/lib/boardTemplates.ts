// Board 模板（P1-10）：空白 / 产品评审 / 知识地图。
//
// 为什么模板是**纯函数 + 数据**，不是一段 JSX：
//   · 模板产出的是一份 BoardDoc（节点 + 连线 + 标题），它必须能被 undo、被保存、被
//     board.json 校验器接受 —— 这三件事都只认文档，不认渲染；
//   · 测试要在 Node 里直接钉住"节点数/连线端点/标题"，不需要浏览器；
//   · 应用模板 = **替换整份文档**（走 store 的 commitBoard），不是往画布上撒节点：
//     撒节点会留下旧内容，"套模板"和"再加几个卡片"就成了两件分不清的事。
//
// 节点 id 用固定前缀（rv_ / km_）：整份替换意味着不会与旧节点撞 id，固定 id 让模板
// 可复现（同一模板两次应用得到同一份文档），测试也才能直接断言端点。
import type { BoardDoc, BoardEdge, BoardElement, BoardNode } from './board'

export type BoardTemplateId = 'blank' | 'review' | 'knowledge'

export interface BoardTemplateDef {
  id: BoardTemplateId
  /** i18n key（菜单标签）。文案在 i18n.ts，不在这里硬编码中文。 */
  nameKey: string
  /** i18n key（菜单副标题：一句话说明这个模板给什么）。 */
  descKey: string
}

/** 菜单顺序 = 从"最少内容"到"最多结构"：空白永远排第一。 */
export const BOARD_TEMPLATES: readonly BoardTemplateDef[] = [
  { id: 'blank', nameKey: 'bd.tpl.blank', descKey: 'bd.tpl.blankDesc' },
  { id: 'review', nameKey: 'bd.tpl.review', descKey: 'bd.tpl.reviewDesc' },
  { id: 'knowledge', nameKey: 'bd.tpl.knowledge', descKey: 'bd.tpl.knowledgeDesc' },
]

/** 判断一个 id 是不是已知模板（菜单点击/外部调用都要过这道闸）。 */
export function isBoardTemplateId(v: unknown): v is BoardTemplateId {
  return v === 'blank' || v === 'review' || v === 'knowledge'
}

function card(id: string, x: number, y: number, w: number, h: number, title: string, body: string, tone: BoardElement['tone']): BoardElement {
  return { id, kind: 'card', type: 'card', x, y, w, h, title, body, tone }
}

function note(id: string, x: number, y: number, w: number, h: number, text: string, tone: BoardElement['tone']): BoardElement {
  return { id, kind: 'note', type: 'note', x, y, w, h, text, tone }
}

function text(id: string, x: number, y: number, w: number, h: number, value: string): BoardElement {
  return { id, kind: 'text', type: 'text', x, y, w, h, text: value, size: 28, weight: 600, align: 'left', tone: 'neutral' }
}

function edge(id: string, from: string, to: string, label?: string): BoardEdge {
  return { id, from, to, ...(label ? { label } : {}) }
}

/**
 * 模板内容（每次调用返回**新对象**）。
 *
 * 不复用一份模块级常量：模板应用到画布后用户会继续编辑这些节点，共享对象会让下一次
 * "套同一个模板"拿到被改过的内容（而且 store 的不可变更新也建立在"对象不共享"上）。
 */
function templateBody(id: BoardTemplateId): { nodes: BoardNode[]; edges: BoardEdge[] } {
  if (id === 'review') {
    return {
      nodes: [
        text('rv_title', 80, 120, 520, 48, '产品评审'),
        card('rv_bg', 80, 200, 260, 140, '背景', '为什么要做这次改动？用户/业务上的问题是什么。', 'blue'),
        card('rv_plan', 380, 200, 260, 140, '方案', '我们准备怎么做：范围、关键取舍、上线节奏。', 'green'),
        card('rv_risk', 680, 200, 260, 140, '风险', '最可能出问题的地方，以及兜底方案。', 'orange'),
        note('rv_decision', 80, 380, 300, 120, '结论：待评审后补充（谁、什么时候、做什么）。', 'violet'),
      ],
      edges: [
        edge('rv_e1', 'rv_bg', 'rv_plan', '推导'),
        edge('rv_e2', 'rv_plan', 'rv_risk', '评估'),
        edge('rv_e3', 'rv_plan', 'rv_decision', '结论'),
      ],
    }
  }
  if (id === 'knowledge') {
    return {
      nodes: [
        card('km_core', 400, 300, 240, 120, '主题', '把要整理的知识点写在这里，再从中心发散。', 'blue'),
        card('km_1', 80, 120, 220, 110, '概念', '定义 / 边界 / 容易混淆的说法。', 'green'),
        card('km_2', 400, 100, 220, 110, '方法', '怎么做：步骤、检查清单。', 'green'),
        card('km_3', 720, 120, 220, 110, '案例', '真实例子与结果。', 'orange'),
        card('km_4', 80, 460, 220, 110, '工具', '用到的工具与替代方案。', 'violet'),
        card('km_5', 720, 460, 220, 110, '资源', '延伸阅读、参考链接。', 'violet'),
        note('km_todo', 400, 470, 240, 110, '待补充：还没想清楚的部分。', 'orange'),
      ],
      edges: [
        edge('km_e1', 'km_core', 'km_1'),
        edge('km_e2', 'km_core', 'km_2'),
        edge('km_e3', 'km_core', 'km_3'),
        edge('km_e4', 'km_core', 'km_4'),
        edge('km_e5', 'km_core', 'km_5'),
      ],
    }
  }
  return { nodes: [], edges: [] }
}

/**
 * 把模板应用到一份文档上（纯函数）：**保留标题/副标题**，替换 nodes/edges。
 *
 * 为什么保留标题：模板是"内容骨架"，标题是用户对这块板的命名（可能已经改成
 * "Q3 评审"）。清空它等于替用户做了一次重命名；空白板模板也一样 —— 需求是
 * "清空 nodes/edges，保留/可编辑 title"。
 */
export function applyBoardTemplate(board: BoardDoc, id: BoardTemplateId): BoardDoc {
  const body = templateBody(id)
  return { ...board, nodes: body.nodes, edges: body.edges }
}

/** 板是否为空（nodes 与 edges 都空）：应用模板前要不要确认，只看它。 */
export function boardIsEmpty(board: BoardDoc): boolean {
  return board.nodes.length === 0 && board.edges.length === 0
}

/**
 * 复制一份文档并改标题（纯函数）。
 *
 * 节点/连线 id **保持不变**：复制出来的是另一个产物（新 artifact id / 新 entry），
 * id 的唯一性作用域是文档，不是工作区。重排 id 反而要重写所有 edge 端点，多一次
 * 出错的机会，收益为零。
 */
export function duplicateBoardDoc(board: BoardDoc, title: string): BoardDoc {
  return {
    ...board,
    title,
    nodes: board.nodes.map((n) => (n.kind === 'artifact'
      ? { ...n, frame: { ...n.frame }, artifact: { ...n.artifact } }
      : { ...n })),
    edges: board.edges.map((e) => ({ ...e })),
  }
}
