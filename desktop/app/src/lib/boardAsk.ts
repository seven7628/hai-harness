// Board 的 Ask prompt（Design Workbench Phase 4，计划 §6.2 / 规格 §7、§16.7）。
//
// 纯函数模块：不 import React / DOM / store / bridge。prompt 是**唯一**跨进程的上下文
// 契约，所以它必须能脱离浏览器验证（scripts/test-board-ask.mjs 直接打它）。
//
// 三条纪律（都是被旧实现坑过的）：
//   ① 坐标必须进 prompt。省掉 x/y/w/h 的 Agent 只能靠猜，回一个「大致位置」等于没改；
//   ② 只给 id + 摘要，不给整份 board.json。整份文档进上下文会让模型倾向于"重写一遍"
//      而不是发 op，而重写会顺手改掉用户没提到的节点；
//   ③ 明确工具分层（规格 §16.5）：Board 层用 `board_apply`，产物内部 HTML 元素用
//      `artifact_design_apply`。两层混用是 Phase 4 最可能的错，所以在 prompt 里写成
//      判断规则，而不是让模型自己猜。
//
// 为什么不再要 JSON 代码块：Board/Design 的写入口都是 bridge 工具（`board_apply` /
// `artifact_design_apply`），前端**不解析**回复里的 ops（那会和 Agent 抢同一个文件）。
// 让模型回 JSON 只会诱导它把结果写在聊天里、而不真正落盘。

import { isArtifactNode, type BoardDoc, type BoardNode } from './board'
import type { SelectionRef } from './boardSelection'

/** Ask 需要的产物元数据：只够判断"能不能改内部元素"，不带内容字节。 */
export interface BoardAskArtifactMeta {
  artifactId: string
  /** 当前最新版本（Board 上的引用版本可能更旧，两者都要能看出来）。 */
  version?: number
  /** 产物类型：html / svg / image / pdf / react / board / whiteboard … */
  type?: string
  /** 能否做元素级编辑（只有 html/svg 为 true，其余走"不可编辑"提示）。 */
  editable?: boolean
  entry?: string
  title?: string
}

export interface BoardAskPromptInput {
  board: BoardDoc
  /** Board 自己的身份（产物 id）：SelectionRef 必带 boardId（规格 §5 规则 1）。 */
  boardId: string
  selection: readonly SelectionRef[]
  artifacts?: readonly BoardAskArtifactMeta[]
  instruction: string
}

/** 节点矩形：渲染侧两种形状（frame / 平铺 x-y-w-h）的唯一读法。 */
function rectOf(node: BoardNode): { x: number; y: number; w: number; h: number } {
  return node.kind === 'artifact'
    ? node.frame
    : { x: node.x, y: node.y, w: node.w, h: node.h }
}

/** 坐标统一取整：小数对 Agent 没有信息量，却会占 token 并让"原样保留"变难比对。 */
function box(r: { x: number; y: number; w: number; h: number }): string {
  return `x=${Math.round(r.x)} y=${Math.round(r.y)} w=${Math.round(r.w)} h=${Math.round(r.h)}`
}

function clip(s: string, max: number): string {
  const t = s.replace(/\s+/g, ' ').trim()
  return t.length > max ? `${t.slice(0, max)}…` : t
}

/** 元素的一行摘要：类型 + 可见文案（没有文案就只给类型）。 */
function elementLabel(node: BoardNode): string {
  if (node.kind === 'artifact') return ''
  switch (node.type) {
    case 'card':
      return clip(`${node.title ?? ''} / ${node.body ?? ''}`, 80)
    case 'text':
      return clip(node.text ?? '', 80)
    case 'note':
      return clip(node.text ?? '', 80)
    case 'shape':
      return clip(node.label ?? node.shape, 80)
    default:
      return ''
  }
}

/** 节点清单：id / kind / 坐标 / 产物引用。这是 Agent 能引用的**全部** id。 */
function nodeLines(board: BoardDoc): string[] {
  if (!board.nodes.length) return ['（空板，还没有任何节点）']
  return board.nodes.map((node) => {
    const r = box(rectOf(node))
    if (isArtifactNode(node)) {
      const a = node.artifact
      return `- ${node.id} | artifact | ${r} | artifact=${a.artifactId} v${a.version} entry=${a.entry || '(默认入口)'}`
    }
    const label = elementLabel(node)
    return `- ${node.id} | ${node.type} | ${r}${label ? ` | "${label}"` : ''}`
  })
}

/** 选区清单：每个 ref 都摊平成一行，字段名与 SelectionRef 一致（Agent 可直接引用）。 */
function selectionLines(selection: readonly SelectionRef[]): string[] {
  if (!selection.length) return ['（无选区 = 用户指的是整块 Board）']
  return selection.map((ref) => {
    switch (ref.kind) {
      case 'board_node':
        return `- board_node | board=${ref.boardId} | node=${ref.nodeId}`
      case 'artifact':
        return `- artifact | board=${ref.boardId} | node=${ref.nodeId} | artifact=${ref.artifactId} v${ref.version} entry=${ref.entry}`
      case 'html_element':
        return `- html_element | board=${ref.boardId} | node=${ref.nodeId} | artifact=${ref.artifactId} v${ref.version}`
          + ` | selector=${ref.selector}${ref.nid ? ` | nid=${ref.nid}` : ''}`
      case 'board_element':
        return `- board_element | board=${ref.boardId} | element=${ref.elementId}`
    }
  })
}

/** 产物元数据清单：type/editable 决定"能不能用 artifact_design_apply"。 */
function artifactLines(artifacts: readonly BoardAskArtifactMeta[]): string[] {
  if (!artifacts.length) return ['（本板没有引用任何产物）']
  return artifacts.map((a) => {
    const parts = [`- ${a.artifactId}`]
    if (a.title) parts.push(`"${clip(a.title, 60)}"`)
    parts.push(`type=${a.type || 'unknown'}`)
    parts.push(`editable=${a.editable === true ? 'true' : 'false'}`)
    if (a.version && a.version > 0) parts.push(`latest=v${a.version}`)
    if (a.entry) parts.push(`entry=${a.entry}`)
    return parts.join(' | ')
  })
}

/**
 * 拼一条 Board 的 Ask prompt。
 *
 * 空选区也**必须**带 Board 摘要：用户没选东西时说"把三个页面排成一行"，Agent 得先知道
 * 这块板上有什么。所以 nodeLines/artifactLines 永远渲染（空板/无产物时给一句说明），
 * 而不是把整段省略掉 —— 省略会让模型以为"没有上下文"。
 */
export function buildBoardAskPrompt(input: BoardAskPromptInput): string {
  const { board, boardId, selection, artifacts, instruction } = input
  const title = board.title.trim() || '(未命名)'
  const lines = [
    `你在编辑一块 Board（画板）文档：${title}（board=${boardId || '(未知)'}）。`,
    '',
    '这块板上的节点（id 是唯一可引用身份，坐标是世界坐标）：',
    ...nodeLines(board),
    '',
    '用户当前选区（SelectionRef，跨 Board 不共享）：',
    ...selectionLines(selection),
    '',
    '被引用的产物（元数据；内容不在上下文里）：',
    ...artifactLines(artifacts ?? []),
    '',
    '落盘方式（按层级选工具，不要越层）：',
    '- 布局 / 移动 / 缩放 / 连线 / 板标题 / 便签与卡片（Board 层）→ 调用工具 `board_apply`，发 BoardOp：'
      + 'move_node / update_node / add_node / remove_node / connect / disconnect / set_board_title / add_element / update_element / remove_element。',
    '- 产物内部的 HTML / SVG 元素（改文案、颜色、字号、样式）→ 调用工具 `artifact_design_apply`，'
      + '用上面的 node → artifact/version/selector 定位；baseVersion 用 Board 上引用的那个版本。',
    '- 不要重写整份 board.json，也不要自己拼文件路径：Board 的写入口只有 `board_apply`。',
    '- 不要回复 JSON 代码块；用一两句话说明你改了哪些节点/元素、以及没能改的原因。',
    '',
    '约束：',
    '- 只改用户提到的节点/元素，未提及的一律保持原样（尤其 id、坐标、产物版本）。',
    '- id 只能用上面清单里已有的；新增节点用 n_ / el_ 前缀，并说明新增了什么。',
    '- 产物类型 editable=false（图片/PDF/React/白板）时不要尝试元素级修改，直接说明原因。',
    '- 工具失败就如实报告失败原因，不要声称已经改好。',
    '',
    `用户要求：${instruction.trim()}`,
  ]
  return lines.join('\n')
}
