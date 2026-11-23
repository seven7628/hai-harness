// Board 的**唯一**纯函数写入口（Design Workbench Phase 3，计划 §5.2 / §5.4）。
//
// 与 whiteboard.ts 的 applyOps 同一套纪律（Phase 2 的白板就是这么收敛的，Board 不另起
// 一套）：UI 手势与 Ask Agent 产出的 ops 走**同一条**校验 / 历史 / 持久化路径，所以
// Agent 不可能改出 UI 改不出来的坏状态，反之亦然。
//
// 本文件是纯函数模块：不 import React / DOM / store，`applyBoardOps` 不打日志、不抛异常。
// 约束与 Go 的 `ValidateBoardDoc`（artifacts/board.go）逐条对齐 —— 前端先挡掉的非法 op
// 不该在写盘时再被服务端拒一次，服务端的拒绝是最后一道闸，不是第一道。
//
// 判别形状（务必分清，这是 board.ts 反复强调的一条）：
//   · ops 里的节点是**渲染侧形状**：元素平铺 x/y/w/h、带 kind+type；ArtifactNode 带 frame；
//   · 线上形状（frame + 无 type）由 boardToWire 负责，本文件不碰。

import {
  parseArtifactRef,
  parseVariantRef,
  type ArtifactNode,
  type BoardArtifactRef,
  type BoardDoc,
  type BoardEdge,
  type BoardElement,
  type BoardFrame,
  type BoardNode,
} from './board'
import type { WhiteboardElement } from './whiteboard'

/** Artifact 引用的可改部分：artifactId 不可改（换产物 = 删掉重加，别偷偷改引用）。 */
export type BoardArtifactPatch = {
  version?: number
  entry?: string
  display?: NonNullable<BoardArtifactRef['display']>
}

/** 节点补丁：frame 是位置/尺寸，artifact 只对 ArtifactNode 有意义。 */
export interface BoardNodePatch {
  frame?: Partial<BoardFrame>
  artifact?: BoardArtifactPatch
}

/** 元素补丁：id / kind / type 不可改（见 applyBoardOps 的 update_element 分支）。 */
export type BoardElementPatch = Partial<WhiteboardElement>

export type BoardOp =
  | { op: 'add_node'; node: BoardNode }
  | { op: 'update_node'; nodeId: string; patch: BoardNodePatch }
  | { op: 'move_node'; nodeId: string; frame: Partial<BoardFrame> }
  | { op: 'remove_node'; nodeId: string }
  /**
   * 层级重排（P0-1 几何编辑）：把节点挪到 nodes 数组的末尾（front，画在最上）或开头
   * （back，画在最下）。层级 = 数组顺序，所以这是一条**顺序** op，不改节点内容。
   */
  | { op: 'reorder_node'; nodeId: string; to: 'front' | 'back' }
  /**
   * `edgeId` / `dashed` 是计划 §5.2 之外的两个**可选**字段：没有 edgeId，Agent 连完线
   * 就无法在下一轮 disconnect（自动 id 它拿不到）；没有 dashed，BoardEdge 的虚线段
   * 永远只能由 UI 生成。两者都是追加，不影响既有调用方。
   */
  | { op: 'connect'; from: string; to: string; label?: string; edgeId?: string; dashed?: boolean }
  | { op: 'disconnect'; edgeId: string }
  | { op: 'set_board_title'; title: string }

export type BoardElementOp =
  | { op: 'add_element'; element: WhiteboardElement }
  | { op: 'update_element'; id: string; patch: BoardElementPatch }
  | { op: 'remove_element'; id: string }

/** 一条 op 没生效的原因。`noop` 不是错误：改成了原样，不该记历史。 */
export type BoardOpSkipReason = 'invalid' | 'duplicate' | 'missing' | 'unknown' | 'noop'

export interface BoardOpSkipped {
  /** 在入参数组里的下标：混合批次里定位"第几条没生效"。 */
  index: number
  /** 原样的 op（可能是 Agent 发的脏 JSON，不要窄化成 BoardOp）。 */
  op: unknown
  reason: BoardOpSkipReason
}

export interface BoardOpsResult {
  /** 生效后的新文档；一条都没生效时是**入参本身**（引用相等，便于跳过重渲染）。 */
  board: BoardDoc
  /** 真正生效的 op 数（toast「已应用 N 处修改」用它，不是 ops.length）。 */
  applied: number
  skipped: BoardOpSkipped[]
}

const ELEMENT_KINDS = ['card', 'text', 'note', 'shape'] as const

function isRecord(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v)
}

function finite(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v)
}

/** 空串/纯空白一律算缺：Go 侧 `strings.TrimSpace(x) == ""` 同样拒绝。 */
function nonEmpty(v: unknown): v is string {
  return typeof v === 'string' && v.trim() !== ''
}

function isElementKind(v: unknown): v is BoardElement['kind'] {
  return typeof v === 'string' && (ELEMENT_KINDS as readonly string[]).includes(v)
}

function isDisplay(v: unknown): v is NonNullable<BoardArtifactRef['display']> {
  return v === 'snapshot' || v === 'live' || v === 'design'
}

/** 0 尺寸节点在画布上不可选中、也不可拖拽 —— 与 ValidateBoardDoc 同一条判据。 */
function isFrame(v: unknown): v is BoardFrame {
  return isRecord(v) && finite(v.x) && finite(v.y) && finite(v.w) && finite(v.h) && v.w > 0 && v.h > 0
}

/** 节点当前的矩形（渲染侧两种形状的唯一读法）。 */
function rectOf(node: BoardNode): BoardFrame {
  return node.kind === 'artifact' ? node.frame : { x: node.x, y: node.y, w: node.w, h: node.h }
}

/**
 * frame 补丁的校验：只认 x/y/w/h 四个键，且必须至少给一个。
 *
 * 为什么键必须白名单：`move_node` 的语义是"只改位置"，放任意键进来就等于给了它改
 * artifact 引用的能力（`{op:'move_node', frame:{artifact:{...}}}`），那会把
 * "移动"与"换版本"两种历史语义混成一条。
 */
function readFramePatch(v: unknown): Partial<BoardFrame> | null {
  if (!isRecord(v)) return null
  const out: Partial<BoardFrame> = {}
  for (const key of Object.keys(v)) {
    if (key !== 'x' && key !== 'y' && key !== 'w' && key !== 'h') return null
    const n = v[key]
    if (n === undefined) continue
    if (!finite(n)) return null
    out[key] = n
  }
  return Object.keys(out).length ? out : null
}

/** 把 frame 补丁落到节点上；落完不合法（w/h ≤ 0、NaN）返回 null，由调用方 skip。 */
function withFramePatch(node: BoardNode, patch: Partial<BoardFrame>): BoardNode | null {
  if (node.kind === 'artifact') {
    const frame = { ...node.frame, ...patch }
    if (!isFrame(frame)) return null
    return { ...node, frame }
  }
  const next: BoardElement = {
    ...node,
    x: patch.x ?? node.x,
    y: patch.y ?? node.y,
    w: patch.w ?? node.w,
    h: patch.h ?? node.h,
  }
  if (!isFrame({ x: next.x, y: next.y, w: next.w, h: next.h })) return null
  return next
}

function sameRect(a: BoardNode, b: BoardNode): boolean {
  const ra = rectOf(a)
  const rb = rectOf(b)
  return ra.x === rb.x && ra.y === rb.y && ra.w === rb.w && ra.h === rb.h
}

/**
 * 新增节点的归一化（fail closed）。
 *
 * 只接受**渲染侧形状**：ArtifactNode 必须自带 frame + 完整 artifact 引用（version>=0，
 * 0 = follow latest、>0 = pin，见 board.ts 的 BoardArtifactRef）；
 * 元素节点必须平铺 x/y/w/h 且 kind/type 一致。多给的字段不原样透传（除了元素自己的
 * 内容字段）—— 一个手滑的 `artifact: {}` 挂在卡片上，写盘时会被 Go 的
 * DisallowUnknownFields 之外的路径放过，读回来就变成"卡片带 artifact 引用"的怪状态。
 */
function readNewNode(raw: unknown): BoardNode | null {
  if (!isRecord(raw) || !nonEmpty(raw.id)) return null
  const kind = raw.kind ?? raw.type
  if (kind === 'artifact') {
    if (!isFrame(raw.frame)) return null
    // 引用的校验只有一份（board.ts 的 parseArtifactRef）：viewport / label 是 schema 2
    // 的文档字段，Agent 的 add_node 带了就必须原样留下 —— 在这里另写一份闸，哪天
    // 两边不一致就会出现"命令放行、保存后字段没了"。
    const artifact = parseArtifactRef(raw.artifact)
    if (!artifact) return null
    const variant = raw.variant === undefined ? undefined : parseVariantRef(raw.variant)
    if (raw.variant !== undefined && !variant) return null
    const node: ArtifactNode = {
      id: raw.id,
      kind: 'artifact',
      frame: { x: raw.frame.x, y: raw.frame.y, w: raw.frame.w, h: raw.frame.h },
      artifact,
      ...(variant ? { variant } : {}),
    }
    return node
  }
  if (!isElementKind(kind)) return null
  return readElementNode(raw, kind)
}

/** 元素节点归一化：kind 与 type 都写成同一个值（渲染层读 type，Board 读 kind）。 */
function readElementNode(raw: Record<string, unknown>, kind: BoardElement['kind']): BoardElement | null {
  if (!nonEmpty(raw.id)) return null
  const { frame: _frame, artifact: _artifact, variant: _variant, type: _type, ...rest } = raw
  const { x, y, w, h } = rest
  if (!finite(x) || !finite(y) || !finite(w) || !finite(h) || w <= 0 || h <= 0) return null
  return { ...rest, id: raw.id, kind, type: kind, x, y, w, h } as BoardElement
}

/** 自动连线 id：`e_1`、`e_2`…（与 whiteboard 的 `a_N` 同一个习惯，方便人读）。 */
function nextEdgeId(edges: readonly BoardEdge[]): string {
  let n = 0
  for (const e of edges) {
    const m = /^e_(\d+)$/.exec(e.id)
    if (m) n = Math.max(n, Number(m[1]))
  }
  return `e_${n + 1}`
}

/** 补丁里"真的改了值"的键（undefined 视作没给；值比较走 JSON，够用且不挑类型）。 */
function patchChanges(target: Record<string, unknown>, patch: Record<string, unknown>): boolean {
  return Object.keys(patch).some((k) => {
    const v = patch[k]
    if (v === undefined) return false
    return JSON.stringify(target[k]) !== JSON.stringify(v)
  })
}

/**
 * 唯一写入口：add_node / update_node / move_node / reorder_node / remove_node / connect /
 * disconnect / set_board_title / add_element / update_element / remove_element。
 *
 * 不变式（每一条都对应一个曾经踩过的坑）：
 *   · **不 mutate 输入**：所有改动都在新数组/新节点对象上做，输入 board 及其节点引用原样保留
 *     （undo 的 past 栈直接持有旧 board，改到它就是"撤销回到一半"）；
 *   · **一条都没生效时返回入参本身**：React 不重渲、历史不多一条空快照；
 *   · **删节点连带删相关 edges**：留下指向虚空的线，下次添加同 id 节点就会"诈尸"连上；
 *   · **id 永不变**：Agent 用 id 引用节点/连线，改了下一轮就找不到；
 *   · **非法 op 进 skipped，不抛异常**：一批里坏一条不该让整批消失（Agent 会一次发一打）；
 *   · 每条 op 的失败原因只有 invalid / duplicate / missing / unknown / noop 五种，
 *     调用方（adapter / Ask）据此说人话，不自己猜。
 */
export function applyBoardOps(board: BoardDoc, ops: readonly unknown[]): BoardOpsResult {
  let nodes = board.nodes
  let edges = board.edges
  let title = board.title
  let applied = 0
  const skipped: BoardOpSkipped[] = []

  const skip = (index: number, op: unknown, reason: BoardOpSkipReason): void => {
    skipped.push({ index, op, reason })
  }

  ops.forEach((rawOp, index) => {
    if (!isRecord(rawOp) || typeof rawOp.op !== 'string') {
      skip(index, rawOp, 'invalid')
      return
    }
    const op = rawOp.op
    switch (op) {
      case 'add_node': {
        const node = readNewNode(rawOp.node)
        if (!node) return skip(index, rawOp, 'invalid')
        if (nodes.some((n) => n.id === node.id)) return skip(index, rawOp, 'duplicate')
        nodes = [...nodes, node]
        applied++
        return
      }
      case 'move_node': {
        const nodeId = rawOp.nodeId
        const patch = readFramePatch(rawOp.frame)
        if (!nonEmpty(nodeId) || !patch) return skip(index, rawOp, 'invalid')
        const i = nodes.findIndex((n) => n.id === nodeId)
        if (i < 0) return skip(index, rawOp, 'missing')
        const next = withFramePatch(nodes[i], patch)
        if (!next) return skip(index, rawOp, 'invalid')
        if (sameRect(nodes[i], next)) return skip(index, rawOp, 'noop')
        nodes = nodes.map((n, j) => (j === i ? next : n))
        applied++
        return
      }
      case 'update_node': {
        const nodeId = rawOp.nodeId
        const patch = rawOp.patch
        if (!nonEmpty(nodeId) || !isRecord(patch)) return skip(index, rawOp, 'invalid')
        // id / kind / type / artifactId 一律不可改：身份字段变了，引用它的连线与选区全部失效。
        if ('id' in patch || 'kind' in patch || 'type' in patch || 'artifactId' in patch) {
          return skip(index, rawOp, 'invalid')
        }
        const i = nodes.findIndex((n) => n.id === nodeId)
        if (i < 0) return skip(index, rawOp, 'missing')
        const node = nodes[i]
        const keys = Object.keys(patch).filter((k) => (patch as Record<string, unknown>)[k] !== undefined)
        if (!keys.length) return skip(index, rawOp, 'noop')
        if (keys.some((k) => k !== 'frame' && k !== 'artifact')) return skip(index, rawOp, 'invalid')
        let next: BoardNode | null = node
        if (patch.frame !== undefined) {
          const fp = readFramePatch(patch.frame)
          if (!fp || !next) return skip(index, rawOp, 'invalid')
          next = withFramePatch(next, fp)
          if (!next) return skip(index, rawOp, 'invalid')
        }
        if (patch.artifact !== undefined) {
          if (!isRecord(patch.artifact) || node.kind !== 'artifact') return skip(index, rawOp, 'invalid')
          const ap = patch.artifact
          const allowed = ['version', 'entry', 'display']
          if (Object.keys(ap).some((k) => !allowed.includes(k))) return skip(index, rawOp, 'invalid')
          const art: BoardArtifactRef = { ...node.artifact }
          if (ap.version !== undefined) {
            // 0 = 跟随最新（P0-4），>0 = 钉住。这条分支就是版本菜单的两个动作：
            // 「切换到此版本」写具体版本，「跟随最新」写 0。
            if (!finite(ap.version) || ap.version < 0) return skip(index, rawOp, 'invalid')
            // 版本**允许**回退：`update_node` 就是「固定版本」动作的入口（计划 §5.6），
            // 用户主动钉回旧版本是合法编辑；只有 store 的 updateArtifactNodeVersion
            // （设计改稿后跟进新版本）不许回退，且不许把 follow latest 的节点钉住。
            art.version = Math.floor(ap.version)
          }
          if (ap.entry !== undefined) {
            if (!nonEmpty(ap.entry)) return skip(index, rawOp, 'invalid')
            art.entry = ap.entry
          }
          if (ap.display !== undefined) {
            if (!isDisplay(ap.display)) return skip(index, rawOp, 'invalid')
            art.display = ap.display
          }
          next = { ...node, artifact: art }
        }
        if (!next) return skip(index, rawOp, 'invalid')
        // frame 的比较走矩形（元素是平铺字段），artifact 的比较走对象值。
        const frameSame = patch.frame === undefined || sameRect(node, next)
        const artSame = patch.artifact === undefined ||
          JSON.stringify(node.kind === 'artifact' ? node.artifact : null) ===
            JSON.stringify(next.kind === 'artifact' ? next.artifact : null)
        if (frameSame && artSame) return skip(index, rawOp, 'noop')
        nodes = nodes.map((n, j) => (j === i ? next : n))
        applied++
        return
      }
      case 'remove_node': {
        const nodeId = rawOp.nodeId
        if (!nonEmpty(nodeId)) return skip(index, rawOp, 'invalid')
        if (!nodes.some((n) => n.id === nodeId)) return skip(index, rawOp, 'missing')
        nodes = nodes.filter((n) => n.id !== nodeId)
        // 连带删边：指向已删节点的线在画布上画不出来，留在文档里只会在下次加同 id 时诈尸。
        edges = edges.filter((e) => e.from !== nodeId && e.to !== nodeId)
        applied++
        return
      }
      case 'reorder_node': {
        const nodeId = rawOp.nodeId
        const to = rawOp.to
        if (!nonEmpty(nodeId) || (to !== 'front' && to !== 'back')) return skip(index, rawOp, 'invalid')
        const i = nodes.findIndex((n) => n.id === nodeId)
        if (i < 0) return skip(index, rawOp, 'missing')
        // 已经在端点 = 没生效：不记历史，也不动数组（否则 undo 会「撤到同一份文档」）。
        if (to === 'front' ? i === nodes.length - 1 : i === 0) return skip(index, rawOp, 'noop')
        const node = nodes[i]
        const rest = nodes.filter((_, j) => j !== i)
        nodes = to === 'front' ? [...rest, node] : [node, ...rest]
        applied++
        return
      }
      case 'connect': {
        const from = rawOp.from
        const to = rawOp.to
        if (!nonEmpty(from) || !nonEmpty(to) || from === to) return skip(index, rawOp, 'invalid')
        if (!nodes.some((n) => n.id === from) || !nodes.some((n) => n.id === to)) {
          return skip(index, rawOp, 'missing')
        }
        const wantId = rawOp.edgeId === undefined ? '' : rawOp.edgeId
        if (wantId !== '' && !nonEmpty(wantId)) return skip(index, rawOp, 'invalid')
        if (wantId && edges.some((e) => e.id === wantId)) return skip(index, rawOp, 'duplicate')
        const label = typeof rawOp.label === 'string' && rawOp.label.trim() ? rawOp.label : undefined
        const edge: BoardEdge = {
          id: wantId || nextEdgeId(edges),
          from,
          to,
          ...(label ? { label } : {}),
          ...(rawOp.dashed === true ? { dashed: true } : {}),
        }
        edges = [...edges, edge]
        applied++
        return
      }
      case 'disconnect': {
        const edgeId = rawOp.edgeId
        if (!nonEmpty(edgeId)) return skip(index, rawOp, 'invalid')
        if (!edges.some((e) => e.id === edgeId)) return skip(index, rawOp, 'missing')
        edges = edges.filter((e) => e.id !== edgeId)
        applied++
        return
      }
      case 'set_board_title': {
        // 空标题是合法的（新建板就是空标题），所以这里只校验类型 —— 与 whiteboard 的
        // set_title 不同：那边的标题是画面的一部分，空标题等于没内容。
        if (typeof rawOp.title !== 'string') return skip(index, rawOp, 'invalid')
        if (rawOp.title === title) return skip(index, rawOp, 'noop')
        title = rawOp.title
        applied++
        return
      }
      case 'add_element': {
        const raw = rawOp.element
        if (!isRecord(raw)) return skip(index, rawOp, 'invalid')
        const kind = raw.kind ?? raw.type
        if (!isElementKind(kind)) return skip(index, rawOp, 'invalid')
        const node = readElementNode(raw, kind)
        if (!node) return skip(index, rawOp, 'invalid')
        if (nodes.some((n) => n.id === node.id)) return skip(index, rawOp, 'duplicate')
        nodes = [...nodes, node]
        applied++
        return
      }
      case 'update_element': {
        const id = rawOp.id
        const patch = rawOp.patch
        if (!nonEmpty(id) || !isRecord(patch)) return skip(index, rawOp, 'invalid')
        // id / kind / type 不可改（规格 §6：update 不许改身份字段）。
        if ('id' in patch || 'kind' in patch || 'type' in patch) return skip(index, rawOp, 'invalid')
        const i = nodes.findIndex((n) => n.id === id)
        if (i < 0) return skip(index, rawOp, 'missing')
        const node = nodes[i]
        // ArtifactNode 不是元素：改它的内容要走 update_node（改引用），不能混进来。
        if (node.kind === 'artifact') return skip(index, rawOp, 'invalid')
        const keys = Object.keys(patch).filter((k) => (patch as Record<string, unknown>)[k] !== undefined)
        if (!keys.length) return skip(index, rawOp, 'noop')
        const next = readElementNode(
          { ...(node as unknown as Record<string, unknown>), ...(patch as Record<string, unknown>) },
          node.kind,
        )
        if (!next) return skip(index, rawOp, 'invalid')
        if (!patchChanges(node as unknown as Record<string, unknown>, patch as Record<string, unknown>)) {
          return skip(index, rawOp, 'noop')
        }
        nodes = nodes.map((n, j) => (j === i ? next : n))
        applied++
        return
      }
      case 'remove_element': {
        const id = rawOp.id
        if (!nonEmpty(id)) return skip(index, rawOp, 'invalid')
        const node = nodes.find((n) => n.id === id)
        if (!node) return skip(index, rawOp, 'missing')
        if (node.kind === 'artifact') return skip(index, rawOp, 'invalid')
        nodes = nodes.filter((n) => n.id !== id)
        edges = edges.filter((e) => e.from !== id && e.to !== id)
        applied++
        return
      }
      default:
        skip(index, rawOp, 'unknown')
    }
  })

  // 一条都没生效：返回入参本身（引用相等），别造一个内容一样的新文档骗 React 重渲染。
  if (!applied) return { board, applied: 0, skipped }
  return { board: { ...board, title, nodes, edges }, applied, skipped }
}

/** skipped 的人话摘要（adapter 报错时用；不替调用方决定文案细节）。 */
export function describeSkipped(skipped: readonly BoardOpSkipped[]): string {
  if (!skipped.length) return ''
  return skipped.map((s) => `#${s.index} ${s.reason}`).join('、')
}
