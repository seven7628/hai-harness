// Board 的 Ask prompt（Design Workbench Phase 4，计划 §6.2 / 规格 §7、§16.7）。
//
// 纯函数模块：不 import React / DOM / store / bridge。prompt 是**唯一**跨进程的上下文
// 契约，所以它必须能脱离浏览器验证（scripts/test-board-ask.mjs 直接打它）。
//
// 三条纪律（都是被旧实现坑过的）：
//   ① 坐标必须进 prompt。省掉 x/y/w/h 的 Agent 只能靠猜，回一个「大致位置」等于没改；
//   ② 只给 id + 摘要，不给整份 board.json。整份文档进上下文会让模型倾向于"重写一遍"
//      而不是发 op，而重写会顺手改掉用户没提到的节点；
//   ③ 明确工具分层（规格 §16.5）：Board 层用 `board_propose`（提案，用户确认后才落地），
//      产物内部 HTML 元素用 `artifact_design_apply`。两层混用是 Phase 4 最可能的错，
//      所以在 prompt 里写成判断规则，而不是让模型自己猜。
//
// 为什么不再要 JSON 代码块：Board/Design 的写入口都是 bridge 工具（`board_propose` /
// `board_apply` / `artifact_design_apply`），前端**不解析**回复里的 ops（那会和 Agent
// 抢同一个文件）。让模型回 JSON 只会诱导它把结果写在聊天里、而不真正落盘。
//
// P0-3 起 prompt 指向的是 board_propose：它只算不写，回执里有 preview board + ops；
// 前端把提案条给用户，点「应用」才走 useBoardStore.applyOps（与拖拽同一条写序）。
// `board_apply` 仍然保留给"用户明确要求直接应用"的场景 —— prompt 里必须写清楚这条
// 边界，否则模型会两边都调，一次提案变成两次写盘。

import { BOARD_SCHEMA, boardFromWire, isArtifactNode, type BoardDoc, type BoardNode } from './board'
import type { BoardElementOp, BoardOp } from './boardOps'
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
    '- 布局 / 移动 / 缩放 / 连线 / 板标题 / 便签与卡片（Board 层）→ 调用工具 `board_propose`，发 BoardOp：'
      + 'move_node / add_node / remove_node / connect / disconnect / set_board_title。'
      + '提案只算不写：用户会在输入条上看到摘要并点「应用」，点了之后才产生新版本。',
    '- 只有用户**明确要求直接改、不用确认**时才用 `board_apply`（同一组 BoardOp，立刻落盘并发布）；'
      + '其余情况一律先提案，不要替用户点「应用」。',
    '- 产物内部的 HTML / SVG 元素（改文案、颜色、字号、样式）→ 调用工具 `artifact_design_apply`，'
      + '用上面的 node → artifact/version/selector 定位；baseVersion 用 Board 上引用的那个版本。',
    '- 不要重写整份 board.json，也不要自己拼文件路径：Board 的写入口只有 `board_propose` / `board_apply`。',
    '- 不要回复 JSON 代码块；用一两句话说明这次提案会改哪些节点/元素、以及没能改的原因。',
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
// ————————————————————————— 提案回执（P0-3） —————————————————————————
//
// Ask 的提案流是「模型调 board_propose → 工具只算不写 → 前端把回执变成提案条 →
// 用户点应用才落地」。这一段只做**纯函数**的三件事：解回执、把 ops 归一化成前端契约、
// 数一下这次提案动了多少东西 —— 组件里不出现任何 JSON 形状判断。

/** 一次提案变更的计数（摘要用）。`nodes` 是去重后的节点数，`edges` 是连线条数。 */
export interface BoardProposalChangeCounts {
  nodes: number
  edges: number
  title: boolean
}

/**
 * 一条 `board_propose` 回执解析后的形状。
 *
 * `ok=false` 不是"解析失败"（那返回 null）：它是工具**明确拒绝**了这个提案
 * （ops 全被跳过、版本冲突、文档坏了…），提案条只显示原因、不出现可点的「应用」。
 */
export interface BoardProposal {
  ok: boolean
  /** 工具算出来的生效条数（不是 ops.length：部分跳过时两者不同）。 */
  applied: number
  /** 没生效的 op 原因（`ops[i] <op>: <why>`，工具原样回传）。 */
  skipped: string[]
  /** 归一化到前端契约的 op（可直接交给 useBoardStore.applyOps）。 */
  ops: (BoardOp | BoardElementOp)[]
  /** 这次提案改了什么（节点去重 / 连线条数 / 是否改标题）。 */
  changed: BoardProposalChangeCounts
  /** 工具回的 preview board（渲染侧）；解不出来时 null（不影响应用）。 */
  preview: BoardDoc | null
  basedOnVersion?: number
  entry?: string
  code?: string
  message?: string
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v)
}

function text(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

function finiteNumber(v: unknown): number {
  return typeof v === 'number' && Number.isFinite(v) ? v : 0
}

/** 工具回执是 JSON 文本；不是 JSON 对象（崩溃串/空串）时返回 null。 */
function jsonObject(raw: string): Record<string, unknown> | null {
  const s = raw.trim()
  if (!s.startsWith('{')) return null
  try {
    const v: unknown = JSON.parse(s)
    return isRecord(v) ? v : null
  } catch {
    return null
  }
}

const FRAME_KEYS = ['x', 'y', 'w', 'h'] as const

/** 部分 frame：只认 x/y/w/h 四个键，且至少给一个（与 Go 的 BoardFramePatch 同口径）。 */
function framePatch(v: unknown): { x?: number; y?: number; w?: number; h?: number } | null {
  if (!isRecord(v)) return null
  const out: { x?: number; y?: number; w?: number; h?: number } = {}
  for (const key of FRAME_KEYS) {
    const n = v[key]
    if (n === undefined) continue
    if (typeof n !== 'number' || !Number.isFinite(n)) return null
    out[key] = n
  }
  return Object.keys(out).length ? out : null
}

/**
 * 线上形状的节点 → 渲染侧 BoardNode。
 *
 * 复用 boardFromWire（wire→render 的唯一实现）：提案里的 add_node 与读盘时的节点是
 * 同一种形状，各写一遍就会出现"存进去的能显示、提案加的不显示"。
 */
function nodeFromWire(raw: Record<string, unknown>): BoardNode | null {
  // 包一份**当前** schema 的最小文档：提案里的节点是 schema 2 形状（可能带 viewport /
  // label / variant），套 schema 1 会被"旧文档不许出现新字段"那条闸拒掉。
  return boardFromWire({ schema: BOARD_SCHEMA, title: '', nodes: [raw], edges: [] })?.nodes[0] ?? null
}

/**
 * 工具回传的 ops → 前端 BoardOp（可直接交给 applyBoardOps）。
 *
 * 只认 Go 侧真正实现的六种 op：`update_node` 与元素级 op 在服务端已被跳过，这里也
 * 不交给 applyOps —— 前端多应用一条 Go 没算进去的 op，就是"预览与落地不一致"。
 * 定位键两种写法都收（Go 同时认 node_id / nodeId）。
 */
export function normalizeBoardProposalOps(raw: readonly unknown[]): (BoardOp | BoardElementOp)[] {
  const out: (BoardOp | BoardElementOp)[] = []
  for (const item of raw) {
    if (!isRecord(item)) continue
    switch (text(item.op).trim()) {
      case 'add_node': {
        if (!isRecord(item.node)) break
        const node: Record<string, unknown> = { ...item.node }
        // id / frame 也可能写在 op 的同一层（Go 的 add_node 两种写法都收）：补齐再解。
        if (!node.id) node.id = text(item.node_id) || text(item.nodeId)
        if (!node.frame && isRecord(item.frame)) node.frame = item.frame
        const render = nodeFromWire(node)
        if (render) out.push({ op: 'add_node', node: render })
        break
      }
      case 'move_node': {
        const nodeId = text(item.nodeId) || text(item.node_id)
        const frame = framePatch(item.frame)
        if (nodeId && frame) out.push({ op: 'move_node', nodeId, frame })
        break
      }
      case 'remove_node': {
        const nodeId = text(item.nodeId) || text(item.node_id)
        if (nodeId) out.push({ op: 'remove_node', nodeId })
        break
      }
      case 'connect': {
        const from = text(item.from)
        const to = text(item.to)
        if (!from || !to) break
        const label = text(item.label)
        const edgeId = text(item.edgeId) || text(item.edge_id)
        out.push({
          op: 'connect',
          from,
          to,
          ...(label ? { label } : {}),
          ...(edgeId ? { edgeId } : {}),
          ...(item.dashed === true ? { dashed: true } : {}),
        })
        break
      }
      case 'disconnect': {
        const edgeId = text(item.edgeId) || text(item.edge_id)
        if (edgeId) out.push({ op: 'disconnect', edgeId })
        break
      }
      case 'set_board_title': {
        if (typeof item.title === 'string') out.push({ op: 'set_board_title', title: item.title })
        break
      }
      default:
        break
    }
  }
  return out
}

/** 这次提案动了什么（摘要文案用）：节点按 id 去重，连线按条数。 */
export function proposalChangeCounts(
  ops: readonly (BoardOp | BoardElementOp)[],
): BoardProposalChangeCounts {
  const nodes = new Set<string>()
  let edges = 0
  let title = false
  for (const op of ops) {
    switch (op.op) {
      case 'add_node':
        nodes.add(op.node.id)
        break
      case 'move_node':
      case 'remove_node':
        nodes.add(op.nodeId)
        break
      case 'connect':
      case 'disconnect':
        edges++
        break
      case 'set_board_title':
        title = true
        break
      default:
        break
    }
  }
  return { nodes: nodes.size, edges, title }
}

function proposalPreview(raw: unknown): BoardDoc | null {
  if (!isRecord(raw)) return null
  // Go 的 BoardDoc.title 是 omitempty：空标题的板缺这个键，而 boardFromWire 要求它是
  // 字符串（宽进但不猜）。补一个空串再解，比在这里重写一遍 wire→render 安全。
  return boardFromWire({ ...raw, title: typeof raw.title === 'string' ? raw.title : '' })
}

/**
 * 解一条 board_propose 的工具回执。
 *
 * 返回 null = **不是**一条提案回执（不是 JSON 对象 / 没有 ok 字段）。返回 ok=false 的
 * BoardProposal = 工具明确拒绝了提案，调用方应显示 message 且不给「应用」。
 *
 * argsText 是工具调用的入参（可选）：极少数回执会漏掉 ops，此时用模型发来的那份兜底。
 */
export function parseBoardProposal(resultText: string, argsText = ''): BoardProposal | null {
  const res = jsonObject(resultText)
  if (!res || typeof res.ok !== 'boolean') return null
  const args = jsonObject(argsText)
  const rawOps = Array.isArray(res.ops)
    ? res.ops
    : args && Array.isArray(args.ops)
      ? args.ops
      : []
  const ops = normalizeBoardProposalOps(rawOps)
  const skipped = Array.isArray(res.skipped)
    ? res.skipped.filter((s): s is string => typeof s === 'string' && s.trim() !== '')
    : []
  const applied = finiteNumber(res.applied)
  const basedOn = finiteNumber(res.based_on_version)
  const entry = text(res.entry)
  const code = text(res.code)
  const message = text(res.message)
  return {
    ok: res.ok === true && applied > 0 && ops.length > 0,
    applied,
    skipped,
    ops,
    changed: proposalChangeCounts(ops),
    preview: proposalPreview(res.preview),
    ...(basedOn > 0 ? { basedOnVersion: basedOn } : {}),
    ...(entry ? { entry } : {}),
    ...(code ? { code } : {}),
    ...(message ? { message } : {}),
  }
}
