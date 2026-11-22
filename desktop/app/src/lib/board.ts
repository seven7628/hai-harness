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
 * 对某个 Artifact 的引用（不复制内容字节）。
 *
 * version 的两种语义（P0-4）：
 *   · `> 0` = **pin** 到这一版。默认形状：Board 的价值是旧文档能复现当时的画面，
 *     所以新建引用一律写具体版本；
 *   · `=== 0` = **follow latest**。作者显式选的"跟随最新"：评审页/总览页这类节点
 *     永远要看当前实现。旧 Board 的 version>0 行为完全不变 —— 它只会在作者亲手点了
 *     "跟随最新"之后才随最新漂，那是用户意图，不是实现偷偷漂移。
 *   · `< 0` 非法（Go 侧同样拒）：它不是"比最新更早"，只是坏数据。
 *
 * 线上形状不新增字段（schema 不升）：0 就是唯一表达 follow latest 的方式。
 * 兼容是单向的：旧 board 永远能读；没放宽校验的旧 bridge 读到 0 会按 BOARD_INVALID
 * 拒绝整份文档（fail closed，不会悄悄改成 v1）。0 只在用户显式选"跟随最新"时写盘，
 * 所以代价是"老客户端打不开显式跟随最新的板"，而不是"旧板被改写"。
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
  // 0 = follow latest（合法）；负版本是坏数据。**不能**把 <=0 一律拒：那会让"跟随最新"
  // 的节点在读取时整块板判成坏文档（boardFromWire 是 fail closed 的）。
  if (!isFiniteNumber(v.version) || v.version < 0) return null
  return {
    artifactId: v.artifactId,
    version: Math.floor(v.version),
    entry: v.entry,
    ...(v.display === 'snapshot' || v.display === 'live' || v.display === 'design' ? { display: v.display } : {}),
  }
}

// —— 版本语义（P0-4）：0 = follow latest，>0 = pin ——
//
// 这三个纯函数是"一个引用到底指哪一版"的**唯一**判据：节点卡片、封面缓存键、版本菜单、
// focus 打开产物标签都从这里取，任何一处自己写 `version || latest` 都会分叉（0 是 falsy，
// 于是 `0 || latest` 恰好对、`latest || 0` 恰好错，改天有人换个顺序就静默出 bug）。

/** 这个引用是否跟随最新（version === 0）。负版本按非法处理：不当作 follow。 */
export function isFollowLatest(ref: Pick<BoardArtifactRef, 'version'> | null | undefined): boolean {
  return ref?.version === 0
}

/**
 * 引用实际指向的版本：pin 时就是它自己；follow latest 时是传入的 latest。
 *
 * latest 未知（列表还没拉/产物已删/别的会话）时返回 **0**，调用方据此显示"等待最新
 * 版本"并给占位 —— 绝不把 0 当成真实版本号渲染成 `v0`，那会让用户以为产物只有 v0。
 */
export function resolvedArtifactVersion(
  ref: Pick<BoardArtifactRef, 'version'> | null | undefined,
  latestVersion: number | null | undefined,
): number {
  if (!ref) return 0
  if (!isFollowLatest(ref)) return ref.version > 0 ? ref.version : 0
  const latest = typeof latestVersion === 'number' && Number.isFinite(latestVersion) ? Math.floor(latestVersion) : 0
  return latest > 0 ? latest : 0
}

/**
 * 封面的缓存键：**必须**用 effective version（见 resolvedArtifactVersion）。
 *
 * 用原始 ref.version 拼 `id@0` 会让所有跟随最新的节点共用一个"v0 封面"槽位：先是
 * 永远取不到图，之后若有人把某张图写进这个键，所有产物都会显示同一张封面。
 * effective 为 0（latest 未知）时返回空串 = 不缓存/不请求。
 */
export function coverKeyFor(artifactId: string, effectiveVersion: number): string {
  const id = (artifactId ?? '').trim()
  if (!id || !(effectiveVersion > 0)) return ''
  return `${id}@${effectiveVersion}`
}

/**
 * 从产物列表（`artifacts.items`）里取某产物的 latest；查不到/列表还没拉 → 0。
 *
 * 列表只带 latest（`ArtifactListItem.latest`），所以这是"不花 IPC 就能知道最新版本"的
 * 唯一来源。0 是"不知道"而不是"没有版本"：产物至少有一版才会出现在列表里。
 */
export function latestVersionOf(
  items: readonly { id: string; latest?: number }[] | undefined,
  artifactId: string,
): number {
  const hit = items?.find((it) => it.id === artifactId)
  const latest = hit?.latest
  return typeof latest === 'number' && Number.isFinite(latest) && latest > 0 ? Math.floor(latest) : 0
}
