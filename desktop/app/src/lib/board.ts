// Board 文档的渲染侧模型（Design Workbench Phase 1，计划 §3.7）。
//
// 本文件是**纯函数模块**：不 import React / DOM / localStorage，也不碰 bridge。
// scripts/test-board.mjs 直接打它（esbuild → cjs → node），所以这里放的都是能脱离
// 浏览器验证的东西：形状、判别键、与旧白板场景的双向转换。
//
// 为什么需要它，而不是继续用 WhiteboardScene：
//   · 旧场景只有 elements/arrows，没有"引用某个 Artifact 某一版"的节点；
//   · Board 的节点要能是 artifact 也可以是元素，判别键必须是**一个字段**（kind）；
//   · Phase 2 要复用现有 Canvas 渲染，所以 BoardElement 的字段与 WhiteboardElement
//     一一对应，只多一个 kind —— 这样渲染层几乎不用改，改的是 store。
//
// 两个判别键（kind / type）同时存在，是刻意的过渡态：
//   BoardNode 用 kind（Board 的判别键，与 board.json 对齐），
//   现有渲染与 store 用 type（WhiteboardElement 的判别键）。
//   boardFromWhiteboard 补 kind，boardToWhiteboard 把 kind 写回 type —— 组件迁移时
//   只需要改读哪个键，不需要同时改字段名。
//
// ⚠️ 这个 BoardDoc 是**渲染侧形状**，不是 board.json 的线上形状：
//   1. 元素是平铺的 x/y/w/h，Go 侧 BoardNode 是 `frame:{x,y,w,h}`；
//   2. 节点同时带 type 与 kind，Go 侧只认 kind（ValidateBoardDoc 用
//      DisallowUnknownFields，多一个字段就是坏文档）；
//   3. 渲染侧 type 是旧 Canvas 的判别键，写盘前必须去掉。
//   `boardToWire` / `boardFromWire` 是唯一的线上适配层：store 写盘前过 `boardToWire`，
//   读回后过 `boardFromWire`。不要让组件自己拼 frame —— 那等于把两套形状散到全项目。

import type { WhiteboardElement, WhiteboardScene, WhiteboardTone } from './whiteboard'

export type BoardFrame = { x: number; y: number; w: number; h: number }

/** 视口：与 WhiteboardViewport 同形（缩放/平移数学由 whiteboard.ts 复用）。 */
export type BoardViewport = { x: number; y: number; k: number }

/** 色调与白板同一份枚举：同一个画布，不该有两套配色词表。 */
export type BoardTone = WhiteboardTone

/**
 * 对某个 Artifact **某一版**的引用（不复制内容字节）。
 *
 * version 必须 > 0（Go 侧同样强制）：Board 的价值是旧文档能复现当时的画面，
 * 跟着 latest 漂的引用会让同一份 Board 在不同时间长得不一样。
 */
export interface BoardArtifactRef {
  artifactId: string
  version: number
  entry: string
  /** 渲染提示：snapshot（默认）/ live / design。 */
  display?: 'snapshot' | 'live' | 'design'
}

/** 画布上的 Artifact 节点。 */
export interface ArtifactNode {
  id: string
  kind: 'artifact'
  frame: BoardFrame
  artifact: BoardArtifactRef
}

// BoardElement 复用现有元素形状，但补一个 kind（BoardNode 的判别键）。
// 现有 WhiteboardElement 用 type；转换函数负责 type ↔ kind，组件迁移时只改判别键。
export type BoardElement = WhiteboardElement & { kind: WhiteboardElement['type'] }

export type BoardNode = ArtifactNode | BoardElement

/**
 * 连线。
 *
 * 没有 `type` 字段（旧白板箭头是 `{type:'arrow'}`）：Board 的 edges 里只可能是连线，
 * 判别键是冗余的；而 Go 侧 BoardEdge 没有这个字段且校验器 fail closed（未知字段即
 * 坏文档），所以 boardFromWhiteboard 会把它剥掉、boardToWhiteboard 再补回来。
 */
export interface BoardEdge {
  id: string
  from: string
  to: string
  label?: string
  dashed?: boolean
}

export interface BoardDoc {
  schema: 1
  title: string
  /** 旧白板场景的副标题（画布头部在渲染）。Go 侧 BoardDoc 已保留该可选字段。 */
  subtitle?: string
  viewport?: BoardViewport
  nodes: BoardNode[]
  edges: BoardEdge[]
}

/**
 * board.json 的节点形状（线上形状）。
 *
 * ArtifactNode 在渲染侧本来就带 frame；元素节点在渲染侧是平铺 x/y/w/h，
 * 写盘时收进 frame，并去掉旧 Canvas 的 type 判别键（Go 的 DisallowUnknownFields
 * 会把它当坏文档）。这是一个**判别联合**，不是 `Record<string, unknown>`：
 * 拼错字段名应该在 tsc 就失败，而不是等 bridge 的 BAD_REQUEST。
 */
export type BoardWireNode =
  | Omit<ArtifactNode, 'frame'> & { frame: BoardFrame }
  | Omit<BoardElement, 'x' | 'y' | 'w' | 'h' | 'type'> & { frame: BoardFrame }

export interface BoardWireDoc {
  schema: 1
  title: string
  subtitle?: string
  viewport?: BoardViewport
  nodes: BoardWireNode[]
  edges: BoardEdge[]
}

/** 与 Go 的 boardSchema 是同一个数：两边不一致时，写盘的那一侧会被校验器拒绝。 */
export const BOARD_SCHEMA = 1

/** 空白板：新建 Board 的起点（也是 store 在场景到达前的占位）。 */
export function emptyBoard(): BoardDoc {
  return { schema: BOARD_SCHEMA, title: '', nodes: [], edges: [] }
}

/**
 * 判别一个节点是不是 Artifact 节点。
 *
 * 只认 kind 而不是"有没有 artifact 字段"：字段可以手写、可以来自旧数据，判别键不行。
 */
export function isArtifactNode(n: BoardNode): n is ArtifactNode {
  return n.kind === 'artifact'
}

/** 旧 whiteboard.json → BoardDoc（兼容读取，不丢元素/箭头）。 */
export function boardFromWhiteboard(scene: WhiteboardScene): BoardDoc {
  return {
    schema: BOARD_SCHEMA,
    title: scene.title,
    // 条件展开而不是 subtitle: undefined：JSON.stringify 会丢掉 undefined 值，
    // 但对象形状里有这个键会让"键存在性"判断（in / hasOwnProperty）失真。
    ...(scene.subtitle !== undefined ? { subtitle: scene.subtitle } : {}),
    ...(scene.viewport ? { viewport: scene.viewport } : {}),
    // 旧元素用 type；BoardNode 用 kind 判别，转换时补上，渲染字段原样保留。
    nodes: scene.elements.map((e) => ({ ...e, kind: e.type })),
    // 箭头剥掉 type='arrow'：它由"在 edges 里"隐含，留着会让 Go 侧校验器按未知字段拒绝。
    // 其余字段（id/from/to/label/dashed 以及将来加的）原样保留。
    edges: scene.arrows.map(({ type: _type, ...rest }) => rest),
  }
}

/** BoardDoc → 旧 WhiteboardScene（Phase 2 复用现有 Canvas 渲染）。 */
export function boardToWhiteboard(board: BoardDoc): WhiteboardScene {
  return {
    schema: BOARD_SCHEMA,
    title: board.title,
    ...(board.subtitle !== undefined ? { subtitle: board.subtitle } : {}),
    ...(board.viewport ? { viewport: board.viewport } : {}),
    // 反向转换：kind → type；其余字段原样保留。ArtifactNode 不属于 scene.elements
    // （它由 ArtifactNodeView 单独渲染，塞进 elements 会让旧渲染器按未知 type 丢掉）。
    elements: board.nodes
      .filter((n): n is BoardElement => !isArtifactNode(n))
      .map((n) => {
        const { kind, ...rest } = n
        // type 放在展开之后：kind 是唯一权威（手写文档里可能留着与 kind 不一致的旧 type）。
        // 断言不会造出非法成员 —— kind 的取值域就是 WhiteboardElement['type']。
        return { ...rest, type: kind } as WhiteboardElement
      }),
    // 箭头补回 type='arrow'：旧渲染器与旧 store 都以它为判别键。
    arrows: board.edges.map((e) => ({ ...e, type: 'arrow' as const })),
  }
}

/**
 * 渲染侧 BoardDoc → board.json 线上形状。
 *
 * 唯一允许做 frame 化 / 去 type 的地方。store 保存与 Agent 工具写盘都走它；
 * 组件与 store 内部只认 BoardDoc 的平铺坐标。
 */
export function boardToWire(board: BoardDoc): BoardWireDoc {
  const nodes: BoardWireNode[] = board.nodes.map((n) => {
    if (isArtifactNode(n)) return { ...n, frame: { ...n.frame } }
    const { type: _type, x, y, w, h, ...rest } = n
    return { ...rest, frame: { x, y, w, h } }
  })
  return {
    schema: BOARD_SCHEMA,
    title: board.title,
    ...(board.subtitle !== undefined ? { subtitle: board.subtitle } : {}),
    ...(board.viewport ? { viewport: { ...board.viewport } } : {}),
    nodes,
    // edges 没有 type；显式拷贝，避免把未来加的渲染字段带进 Go 的 fail-closed 校验。
    edges: board.edges.map((e) => ({
      id: e.id,
      from: e.from,
      to: e.to,
      ...(e.label !== undefined ? { label: e.label } : {}),
      ...(e.dashed !== undefined ? { dashed: e.dashed } : {}),
    })),
  }
}

/**
 * board.json 线上形状 → 渲染侧 BoardDoc。
 *
 * 宽进：同时接受线上 frame 和旧白板平铺 x/y/w/h（兼容手写/旧转换器写出的文件）。
 * 但坏到无法渲染的节点直接返回 null，让调用方显示"文档损坏"，而不是画半块板。
 */
export function boardFromWire(raw: unknown): BoardDoc | null {
  if (!isRecord(raw) || raw.schema !== BOARD_SCHEMA) return null
  if (typeof raw.title !== 'string' || !Array.isArray(raw.nodes)) return null

  const nodes: BoardNode[] = []
  for (const value of raw.nodes) {
    if (!isRecord(value) || typeof value.id !== 'string' || !value.id.trim()) return null
    const frame = readFrame(value.frame) ?? readFrame(value)
    if (!frame) return null
    if (value.kind === 'artifact') {
      const artifact = readArtifactRef(value.artifact)
      if (!artifact) return null
      nodes.push({ id: value.id, kind: 'artifact', frame, artifact })
      continue
    }
    const kind = value.kind ?? value.type
    if (!isElementKind(kind)) return null
    // 去掉线上专有字段与旧 type，再补渲染侧平铺坐标与 type。
    const { frame: _frame, type: _type, artifact: _artifact, ...rest } = value
    nodes.push({
      ...rest,
      id: value.id,
      kind,
      type: kind,
      x: frame.x,
      y: frame.y,
      w: frame.w,
      h: frame.h,
    } as BoardElement)
  }

  const edges: BoardEdge[] = []
  if (raw.edges !== undefined) {
    if (!Array.isArray(raw.edges)) return null
    for (const value of raw.edges) {
      if (!isRecord(value) || typeof value.id !== 'string' || typeof value.from !== 'string' || typeof value.to !== 'string') {
        return null
      }
      edges.push({
        id: value.id,
        from: value.from,
        to: value.to,
        ...(typeof value.label === 'string' ? { label: value.label } : {}),
        ...(typeof value.dashed === 'boolean' ? { dashed: value.dashed } : {}),
      })
    }
  }

  const viewport = readViewport(raw.viewport)
  return {
    schema: BOARD_SCHEMA,
    title: raw.title,
    ...(typeof raw.subtitle === 'string' ? { subtitle: raw.subtitle } : {}),
    ...(viewport ? { viewport } : {}),
    nodes,
    edges,
  }
}

function isRecord(v: unknown): v is Record<string, unknown> {
  return !!v && typeof v === 'object' && !Array.isArray(v)
}

function isFiniteNumber(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v)
}

function isElementKind(v: unknown): v is BoardElement['kind'] {
  return v === 'card' || v === 'text' || v === 'note' || v === 'shape'
}

function readFrame(v: unknown): BoardFrame | null {
  if (!isRecord(v)) return null
  const { x, y, w, h } = v
  if (!isFiniteNumber(x) || !isFiniteNumber(y) || !isFiniteNumber(w) || !isFiniteNumber(h)) return null
  return { x, y, w, h }
}

function readViewport(v: unknown): BoardViewport | null {
  if (!isRecord(v)) return null
  const { x, y, k } = v
  if (!isFiniteNumber(x) || !isFiniteNumber(y) || !isFiniteNumber(k) || k <= 0) return null
  return { x, y, k }
}

function readArtifactRef(v: unknown): BoardArtifactRef | null {
  if (!isRecord(v) || typeof v.artifactId !== 'string' || !v.artifactId.trim()) return null
  if (typeof v.entry !== 'string' || !v.entry.trim()) return null
  if (!isFiniteNumber(v.version) || v.version <= 0) return null
  return {
    artifactId: v.artifactId,
    version: Math.floor(v.version),
    entry: v.entry,
    ...(v.display === 'snapshot' || v.display === 'live' || v.display === 'design' ? { display: v.display } : {}),
  }
}
