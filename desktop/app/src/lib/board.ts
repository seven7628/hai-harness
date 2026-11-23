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

import { WB_HEAD_MIN_W, type WhiteboardElement, type WhiteboardScene, type WhiteboardTone } from './whiteboard'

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
 * 一块**空白**画布的线上文档（新建画布发给 bridge 的那份）。
 *
 * 必须显式带 `title`：bridge 在请求里没有 `board` 时自己写的默认文档是
 * `{"schema":1,"nodes":[]}`，而渲染侧 `boardFromWire` 只把 `title` 是字符串的文档
 * 当成合法 —— 新建出来的画布会直接显示「board.json 不是合法的画板文档」。
 * 放进 board.ts（而不是 lib/boardCreate.ts）是为了它能在 Node 测试里与
 * `boardFromWire` 做闭环，不必把 store/transport 拖进测试包。
 */
export function buildBlankCanvasDoc(title: string): BoardWireDoc {
  return { schema: BOARD_SCHEMA, title: String(title ?? ''), nodes: [], edges: [] }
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
 * 板头宽度（世界坐标）：只统计**非 Artifact** 元素。
 *
 * 与 boardToWhiteboard 的 elements 同一口径（ArtifactNode 不进旧场景，也就不撑宽板头）。
 * 画布每帧都要这个数：以前为了它把整块板转换一遍，500 节点 × 60fps 纯属白烧。
 */
export function boardHeadWidth(nodes: readonly BoardNode[]): number {
  let right = 0
  for (const n of nodes) {
    if (isArtifactNode(n)) continue
    right = Math.max(right, n.x + n.w)
  }
  return Math.max(WB_HEAD_MIN_W, right)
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
  // title 在存储契约里是**可缺省**的（Go 的 ValidateBoardDoc 只校验 schema/nodes，
  // 空板常量就是 `{"schema":1,"nodes":[]}`）。这里跟同一条契约：缺省 = 空标题，
  // 只有"给了但不是字符串"才是坏文档 —— 否则 bridge 自己写的空板会打不开。
  if (raw.title !== undefined && typeof raw.title !== 'string') return null
  if (!Array.isArray(raw.nodes)) return null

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
    title: typeof raw.title === 'string' ? raw.title : '',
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

// —— 节点生命周期健康（P1-6）——
//
// 为什么健康状态要**落在 store 里**、而不是渲染时现算：
//  1. 判「版本已回收 / 入口已失效」需要 bridge 的版本清单与 manifest 键（IPC）。渲染时算
//     等于每次重渲染发一次请求 —— 拖动一帧一次，把主进程打满；
//  2. 用户看到的是"这块板现在的样子"，它不该随一次偶然的重渲染抖动（同一节点两次渲染
//     得出两种结论，比没有结论更糟）；
//  3. 三个维度要能各自独立地"不知道"：查不到 ≠ 坏了。unknown 是本模块的一等状态，
//     UI 对 unknown **不显示任何告警** —— 把"还没查到"渲染成"版本已回收"是在撒谎。
//
// 纯函数的好处是能脱离浏览器验证（scripts/test-board.mjs）：判定表、优先级、
// "unknown 不误报"这些最容易写错的地方都在这里，store 只负责喂数据。

/** 版本健康：ok = 引用的版本还在版本库里；pruned = 被保留策略回收/从未存在。 */
export type NodeVersionHealth = 'ok' | 'pruned' | 'unknown'

/** 入口健康：ok = 节点引用的 entry 在这一版 manifest 里；missing = 那块板/文件没了。 */
export type NodeEntryHealth = 'ok' | 'missing' | 'unknown'

/** 封面健康：fresh = 当前有效版本有图；stale = 只有更旧版本的图（板子上留着旧画面）。 */
export type NodeCoverHealth = 'fresh' | 'stale' | 'unknown'

/**
 * 一个 ArtifactNode 的生命周期健康快照。
 *
 * `checkedAt` 是"什么时候判定的"（0 = 从未检查过）。它存在的理由：unknown 有两种，
 * 一种是"还没查"，一种是"查了但失败"。前者不该让任何按钮亮起来，后者值得重试一次 ——
 * 用时间戳区分，比再加一个字段/枚举诚实。
 */
export interface ArtifactNodeHealth {
  version: NodeVersionHealth
  entry: NodeEntryHealth
  cover: NodeCoverHealth
  checkedAt: number
}

/** 从未检查过：所有维度都是 unknown（UI 据此不显示角标、也不显示刷新按钮）。 */
export const UNKNOWN_NODE_HEALTH: ArtifactNodeHealth = {
  version: 'unknown',
  entry: 'unknown',
  cover: 'unknown',
  checkedAt: 0,
}

/**
 * 健康检查顺手带回来的"修复线索"：恢复动作要用，但不参与角标判定。
 *
 * 为什么与 health 分开：health 是**结论**（三态，UI 只读它出角标），meta 是**证据**
 * （默认入口、画板清单、latest）。混成一个对象会让"结论没变"的刷新也触发重渲染，
 * 也会让测试很难断言"这一项为什么是 ok"。
 */
export interface ArtifactNodeMeta {
  /** bridge 报的 latest（产物列表还没拉时的兜底：节点仍能按它取封面/切版本）。 */
  latest: number
  /** 那一版 manifest 声明的入口（「打开默认入口」用它，而不是 Latest 的入口）。 */
  defaultEntry: string
  /** 那一版的画板清单（「选择画板」用它；非 design 为空）。 */
  boards: { id: string; entry: string; title?: string }[]
}

/**
 * 入口路径规范化（只做**比较**用的归一，不改写文档）。
 *
 * manifest 键是工作区相对的 posix 路径（`artifacts/land/a.html`），而 Board 文档里的
 * entry 可能带 `./` 前缀或反斜杠（手写/Windows 上编辑过）。不做归一的话，同一个入口
 * 会因为一个 `./` 被判成"入口已失效" —— 这是最典型的误报来源。
 */
export function normEntryPath(entry: string | null | undefined): string {
  let p = String(entry ?? '').trim().replace(/\\/g, '/')
  while (p.startsWith('./')) p = p.slice(2)
  p = p.replace(/\/{2,}/g, '/')
  if (p.length > 1 && p.endsWith('/')) p = p.slice(0, -1)
  return p
}

/**
 * 版本健康判定。
 *
 * - follow latest（version=0）：只要解析出了 latest 就是 ok —— 没有"被回收的 pin"这回事；
 *   latest 未知（列表没拉/产物已删）就是 unknown，**不能**判成 pruned。
 * - pin：`versions` 是**权威清单**（bridge 的 artifact_cmd_get 回的是活着的版本）。
 *   不在清单里 = pruned；清单本身没有（undefined = 没查到/查失败）= unknown。
 *
 * 传空数组和传 undefined 是**两件事**：空数组是"这一版都没有"（产物已删/从未发布），
 * undefined 是"我不知道"。把两者混成一个真值判断，失败就会变成"版本已回收"。
 */
export function versionHealthOf(
  ref: Pick<BoardArtifactRef, 'version'> | null | undefined,
  versions: readonly { version: number }[] | undefined,
  latestVersion: number | null | undefined,
): NodeVersionHealth {
  if (!ref || !Number.isFinite(ref.version) || ref.version < 0) return 'unknown'
  if (isFollowLatest(ref)) {
    const latest = typeof latestVersion === 'number' && Number.isFinite(latestVersion) ? Math.floor(latestVersion) : 0
    return latest > 0 ? 'ok' : 'unknown'
  }
  if (!versions) return 'unknown'
  return versions.some((v) => Math.floor(Number(v?.version)) === ref.version) ? 'ok' : 'pruned'
}

/**
 * 入口健康判定：entry 必须在**这一版**的 manifest 键里。
 *
 * `entries` 缺省（老 bridge / 没查到）→ unknown，绝不按"清单为空"处理：那会把整块板上
 * 所有节点同时标成「入口已失效」。
 */
export function entryHealthOf(
  entry: string | null | undefined,
  entries: readonly string[] | undefined,
): NodeEntryHealth {
  const want = normEntryPath(entry)
  if (!want || !entries) return 'unknown'
  const set = new Set(entries.map((e) => normEntryPath(e)))
  return set.has(want) ? 'ok' : 'missing'
}

/**
 * 封面健康判定：**按产物 + 有效版本**看板子上缓存了哪一版的图。
 *
 * - 当前有效版本有图 → fresh；
 * - 当前版本没图、但同一产物**别的版本**有图 → stale（板子上留着一张旧画面，
 *   用户看到的不是这个节点指向的那一版）；
 * - 一张都没有 → unknown（"还没取到"不是"过期"，标成过期会让首次打开满屏告警）。
 */
export function coverHealthOf(
  artifactId: string,
  effectiveVersion: number,
  covers: Record<string, string> | null | undefined,
): NodeCoverHealth {
  const key = coverKeyFor(artifactId, effectiveVersion)
  if (!key) return 'unknown'
  const map = covers ?? {}
  if (map[key]) return 'fresh'
  const prefix = `${String(artifactId ?? '').trim()}@`
  for (const k of Object.keys(map)) {
    if (k.startsWith(prefix) && map[k]) return 'stale'
  }
  return 'unknown'
}

/** 需要用户处理的健康问题（角标的判据；顺序就是角标顺序，版本 > 入口 > 封面）。 */
export type NodeHealthIssue = 'pruned' | 'entry' | 'stale'

/**
 * 这个节点要显示哪些角标。
 *
 * 只认"确定的坏"，unknown 一律不出角标：健康检查本身会失败（IPC 断、bridge 旧），
 * 那种时候用户需要的是"再试一次"，不是一条假的"版本已回收"。
 */
export function nodeHealthIssues(h: ArtifactNodeHealth | null | undefined): NodeHealthIssue[] {
  if (!h) return []
  const out: NodeHealthIssue[] = []
  if (h.version === 'pruned') out.push('pruned')
  if (h.entry === 'missing') out.push('entry')
  if (h.cover === 'stale') out.push('stale')
  return out
}

/** 这个节点算不算"过期/异常"（顶部「刷新全部过期」的计数与单节点刷新按钮的判据）。 */
export function nodeHealthNeedsRefresh(h: ArtifactNodeHealth | null | undefined): boolean {
  return nodeHealthIssues(h).length > 0
}

/**
 * 整块板上有多少个节点需要关注。
 *
 * 只数**当前板上的**节点：健康表是按 nodeId 存的，换板后旧条目还会留一会儿
 * （见 store 的清理），拿表长直接当计数会把上一块板的节点算进来。
 */
export function countNodesNeedingRefresh(
  nodes: readonly BoardNode[] | null | undefined,
  health: Record<string, ArtifactNodeHealth> | null | undefined,
): number {
  if (!nodes || !health) return 0
  let n = 0
  for (const node of nodes) {
    if (!isArtifactNode(node)) continue
    if (nodeHealthNeedsRefresh(health[node.id])) n++
  }
  return n
}

/**
 * 节点当前应该按哪一版取封面/判版本。
 *
 * 单独一个入口（而不是各处自己 `ref.version || latest`）：健康判定、封面缓存键、
 * 刷新动作三处必须用**同一个** effective，否则刷完还是"过期"。
 * latest 优先取产物列表（不花 IPC），拿不到再退回 bridge 回包里的 latest。
 */
export function effectiveVersionFor(
  ref: Pick<BoardArtifactRef, 'version'> | null | undefined,
  items: readonly { id: string; latest?: number }[] | undefined,
  artifactId: string,
  bridgeLatest?: number,
): number {
  const latest = latestVersionOf(items, artifactId) || (Number(bridgeLatest) > 0 ? Math.floor(Number(bridgeLatest)) : 0)
  return resolvedArtifactVersion(ref, latest)
}
