// 可编辑白板（Slice 1）：场景数据模型、操作收敛、箭头几何、视口数学、持久化键。
//
// 为什么所有手势都收敛成 `applyOps`（规格 §3）：UI 手势与 Agent 产出的 ops 走**同一条**
// 校验 / 历史 / 持久化路径。这样 Ask Agent 只要产出一段 JSON，就不需要第二套写入逻辑，
// 也不会出现「Agent 能改出 UI 改不出来的坏状态」。
//
// 本文件是纯函数模块（不碰 React / DOM / localStorage 之外的东西），node 侧测试直接 import：
// scripts/test-whiteboard.mjs 打的就是它。

export type WhiteboardTone = 'neutral' | 'blue' | 'green' | 'orange' | 'red' | 'violet'

export type WhiteboardTool =
  | 'select'
  | 'hand'
  | 'text'
  | 'card'
  | 'note'
  | 'shape'
  | 'arrow'
  | 'comment'

export interface WhiteboardRect {
  x: number
  y: number
  w: number
  h: number
}

export interface WhiteboardBase extends WhiteboardRect {
  id: string
  tone?: WhiteboardTone
  locked?: boolean
}

export interface WhiteboardCard extends WhiteboardBase {
  type: 'card'
  title: string
  body?: string
  radius?: number
}

export interface WhiteboardText extends WhiteboardBase {
  type: 'text'
  text: string
  /** 14 / 18 / 28 / 40（规格 §2）。渲染层按此给字号，section 标签用 12。 */
  size?: number
  weight?: number
  align?: 'left' | 'center'
}

export interface WhiteboardNote extends WhiteboardBase {
  type: 'note'
  text: string
  author?: string
}

export interface WhiteboardShape extends WhiteboardBase {
  type: 'shape'
  shape: 'rect' | 'ellipse'
  fill?: WhiteboardTone
  stroke?: boolean
  label?: string
}

export interface WhiteboardArrow {
  id: string
  type: 'arrow'
  from: string
  to: string
  label?: string
  dashed?: boolean
}

export type WhiteboardElement =
  | WhiteboardCard
  | WhiteboardText
  | WhiteboardNote
  | WhiteboardShape

export interface WhiteboardViewport {
  x: number
  y: number
  k: number
}

export interface WhiteboardScene {
  schema: 1
  title: string
  subtitle?: string
  elements: WhiteboardElement[]
  arrows: WhiteboardArrow[]
  viewport?: WhiteboardViewport
}

/** update 的 patch：四类元素的字段并集（id / type 不可改）。 */
export type WhiteboardPatch = Partial<Omit<WhiteboardCard, 'id' | 'type'>> &
  Partial<Omit<WhiteboardText, 'id' | 'type'>> &
  Partial<Omit<WhiteboardNote, 'id' | 'type'>> &
  Partial<Omit<WhiteboardShape, 'id' | 'type'>> & {
    /** 箭头专用（update 也认箭头 id）。 */
    dashed?: boolean
  }

export type WhiteboardOp =
  | { op: 'add'; element: WhiteboardElement }
  | { op: 'update'; id: string; patch: WhiteboardPatch }
  | { op: 'remove'; id: string }
  | { op: 'connect'; from: string; to: string; label?: string; dashed?: boolean }
  | { op: 'disconnect'; id: string }
  | { op: 'set_title'; title: string; subtitle?: string }

export const WHITEBOARD_SCHEMA = 1

export const TONES: WhiteboardTone[] = ['neutral', 'blue', 'green', 'orange', 'red', 'violet']

export const TOOLS: WhiteboardTool[] = ['select', 'hand', 'text', 'card', 'note', 'shape', 'arrow', 'comment']

/** 持久化键前缀（规格 §6：`go-code.whiteboard.v1.<workspace>`）。 */
export const WHITEBOARD_STORAGE_PREFIX = 'go-code.whiteboard.v1'

export function whiteboardStorageKey(workspace?: string | null): string {
  const ws = String(workspace ?? '').trim()
  return ws ? `${WHITEBOARD_STORAGE_PREFIX}.${ws}` : `${WHITEBOARD_STORAGE_PREFIX}.default`
}

// —— 布局常量（seed 与「新建元素」共用一套，改这里不会让两处漂移）——

export const WB_HEAD_H = 88
/** 板头最小宽度：标题再短也要留出「板名 + 工具」的位置。 */
export const WB_HEAD_MIN_W = 560
export const WB_CARD_W = 196
export const WB_CARD_H = 104
export const WB_CARD_GAP = 40
export const WB_SMALL_W = 264
export const WB_SMALL_H = 108
export const WB_SMALL_GAP = 24
export const WB_ROWS = { labels: 120, cards: 150, baseLabel: 300, small: 330 }

export const DEFAULT_VIEWPORT: WhiteboardViewport = { x: 48, y: 40, k: 1 }
export const ZOOM_MIN = 0.1
export const ZOOM_MAX = 4
export const ZOOM_STEPS = [0.1, 0.25, 0.5, 0.75, 1, 1.5, 2, 3, 4]

export const DEFAULT_SIZES: Record<'card' | 'text' | 'note' | 'shape', { w: number; h: number }> = {
  card: { w: 220, h: 120 },
  text: { w: 260, h: 40 },
  note: { w: 200, h: 140 },
  shape: { w: 200, h: 120 },
}

// —— 小工具 ——

const isNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v)

export function isTone(v: unknown): v is WhiteboardTone {
  return typeof v === 'string' && (TONES as string[]).includes(v)
}

export function elementLabel(el: WhiteboardElement): string {
  switch (el.type) {
    case 'card': return el.title || ''
    case 'text': return el.text || ''
    case 'note': return el.text || ''
    case 'shape': return el.label || ''
    default: return ''
  }
}

/** 可编辑字段：card 有 title/body，其余是单段 text。 */
export function editableFieldOf(el: WhiteboardElement): 'title' | 'body' | 'text' {
  if (el.type === 'card') return 'title'
  return 'text'
}

export function elementExists(scene: WhiteboardScene, id: string): boolean {
  return scene.elements.some((e) => e.id === id) || scene.arrows.some((a) => a.id === id)
}

/** 生成元素 id（UI 新建用；seed 用固定 id，方便测试与 Agent 引用）。 */
export function newElementId(prefix = 'el'): string {
  return `${prefix}_${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`
}

// —— 归一化 ——

function numOr(v: unknown, fallback: number): number {
  return isNum(v) ? v : fallback
}

/**
 * 把外部来的元素（Agent 的 add / update、localStorage 里的旧数据）收敛成可渲染的形状。
 * 宽容但不越权：只补必需字段、夹最小尺寸，不替用户改文案与坐标。
 */
export function normalizeElement(el: WhiteboardElement): WhiteboardElement {
  const base = {
    ...el,
    x: numOr(el.x, 0),
    y: numOr(el.y, 0),
    w: Math.max(24, numOr(el.w, 160)),
    h: Math.max(16, numOr(el.h, 80)),
    tone: isTone(el.tone) ? el.tone : undefined,
  }
  switch (el.type) {
    case 'card':
      return { ...base, type: 'card', title: typeof el.title === 'string' ? el.title : '', body: typeof el.body === 'string' ? el.body : undefined } as WhiteboardCard
    case 'text':
      return {
        ...base,
        type: 'text',
        text: typeof el.text === 'string' ? el.text : '',
        size: isNum(el.size) ? el.size : undefined,
        weight: isNum(el.weight) ? el.weight : undefined,
        align: el.align === 'center' ? 'center' : el.align === 'left' ? 'left' : undefined,
      } as WhiteboardText
    case 'note':
      return { ...base, type: 'note', text: typeof el.text === 'string' ? el.text : '', author: typeof el.author === 'string' ? el.author : undefined } as WhiteboardNote
    case 'shape':
      return {
        ...base,
        type: 'shape',
        shape: el.shape === 'ellipse' ? 'ellipse' : 'rect',
        fill: isTone(el.fill) ? el.fill : undefined,
        stroke: el.stroke === true,
        label: typeof el.label === 'string' ? el.label : undefined,
      } as WhiteboardShape
    default:
      return base as WhiteboardElement
  }
}

// —— 场景边界 / 视口 ——

/** 板头（标题 + 副标题）占据的世界矩形：fit 与空场景的兜底都靠它。 */
export function boardHeadBounds(scene: WhiteboardScene): WhiteboardRect {
  const right = scene.elements.reduce((m, e) => Math.max(m, e.x + e.w), 0)
  return { x: 0, y: 0, w: Math.max(WB_HEAD_MIN_W, right), h: WB_HEAD_H }
}

export function sceneBounds(scene: WhiteboardScene): WhiteboardRect {
  const rects: WhiteboardRect[] = scene.elements.map((e) => ({ x: e.x, y: e.y, w: e.w, h: e.h }))
  rects.push(boardHeadBounds(scene))
  let x1 = Infinity
  let y1 = Infinity
  let x2 = -Infinity
  let y2 = -Infinity
  for (const r of rects) {
    x1 = Math.min(x1, r.x)
    y1 = Math.min(y1, r.y)
    x2 = Math.max(x2, r.x + r.w)
    y2 = Math.max(y2, r.y + r.h)
  }
  if (!Number.isFinite(x1)) return { x: 0, y: 0, w: 1, h: 1 }
  return { x: x1, y: y1, w: Math.max(1, x2 - x1), h: Math.max(1, y2 - y1) }
}

export function clampZoom(k: number): number {
  if (!Number.isFinite(k)) return 1
  return Math.min(ZOOM_MAX, Math.max(ZOOM_MIN, k))
}

export function screenToWorld(vp: WhiteboardViewport, p: { x: number; y: number }): { x: number; y: number } {
  return { x: (p.x - vp.x) / vp.k, y: (p.y - vp.y) / vp.k }
}

export function worldToScreen(vp: WhiteboardViewport, p: { x: number; y: number }): { x: number; y: number } {
  return { x: p.x * vp.k + vp.x, y: p.y * vp.k + vp.y }
}

/**
 * 以屏幕锚点缩放：锚点下的世界点保持不动（规格 §4.4）。
 * 手写而不是引第三方：两行数学，测试里能直接钉住「锚点不动」。
 */
export function zoomViewportAt(
  vp: WhiteboardViewport,
  anchor: { x: number; y: number },
  nextK: number,
): WhiteboardViewport {
  const k = clampZoom(nextK)
  const world = screenToWorld(vp, anchor)
  return { k, x: anchor.x - world.x * k, y: anchor.y - world.y * k }
}

/** 适配：把场景塞进画布（留 padding），不放大超过 100%（42% 那种「一眼看全」才是目标）。 */
export function fitViewport(
  bounds: WhiteboardRect,
  size: { w: number; h: number },
  padding = 64,
): WhiteboardViewport {
  const availW = Math.max(40, size.w - padding * 2)
  const availH = Math.max(40, size.h - padding * 2)
  const k = clampZoom(Math.min(1, Math.min(availW / bounds.w, availH / bounds.h)))
  return {
    k,
    x: padding + (availW - bounds.w * k) / 2 - bounds.x * k,
    // 纵向偏上（0.35 而不是 0.5）：参考图里标题靠近画布顶部，垂直居中会让短白板显得「沉底」。
    y: padding + (availH - bounds.h * k) * 0.35 - bounds.y * k,
  }
}

// —— 箭头几何 ——

export function centerOf(r: WhiteboardRect): { x: number; y: number } {
  return { x: r.x + r.w / 2, y: r.y + r.h / 2 }
}

/**
 * 矩形**边缘**上离 `toward` 最近的点（规格 §4.5：起点/终点取边缘，不取中心）。
 * 做法：从中心朝目标发一条射线，与矩形边界求交 —— 对轴对齐矩形是闭式解，
 * 对角线上会自然落到角点，不会出现「箭头停在卡片中间」。
 */
export function rectEdgePoint(r: WhiteboardRect, toward: { x: number; y: number }): { x: number; y: number } {
  const c = centerOf(r)
  const dx = toward.x - c.x
  const dy = toward.y - c.y
  if (dx === 0 && dy === 0) return c
  const tx = dx === 0 ? Infinity : r.w / 2 / Math.abs(dx)
  const ty = dy === 0 ? Infinity : r.h / 2 / Math.abs(dy)
  const t = Math.min(tx, ty)
  if (!Number.isFinite(t)) return c
  return { x: c.x + dx * t, y: c.y + dy * t }
}

export interface ArrowEndpoints {
  x1: number
  y1: number
  x2: number
  y2: number
  mx: number
  my: number
}

/** 两个元素的边缘最近点（含中点，供标签定位）。 */
export function arrowEndpoints(from: WhiteboardRect, to: WhiteboardRect): ArrowEndpoints {
  const cf = centerOf(from)
  const ct = centerOf(to)
  const p1 = rectEdgePoint(from, ct)
  const p2 = rectEdgePoint(to, cf)
  return {
    x1: p1.x,
    y1: p1.y,
    x2: p2.x,
    y2: p2.y,
    mx: (p1.x + p2.x) / 2,
    my: (p1.y + p2.y) / 2,
  }
}

// —— applyOps ——

export interface SkippedOp {
  op: WhiteboardOp
  reason: 'invalid' | 'duplicate' | 'missing' | 'unknown'
}

export interface ApplyResult {
  scene: WhiteboardScene
  /** 真正生效的 op 数（toast「已应用 N 处修改」用它，不是 ops.length）。 */
  applied: number
  skipped: SkippedOp[]
}

function nextArrowId(arrows: WhiteboardArrow[]): string {
  let n = 0
  for (const a of arrows) {
    const m = /^a_(\d+)$/.exec(a.id)
    if (m) n = Math.max(n, Number(m[1]))
  }
  return `a_${n + 1}`
}

function patchArrow(a: WhiteboardArrow, patch: WhiteboardPatch): WhiteboardArrow {
  return {
    ...a,
    label: typeof patch.label === 'string' ? patch.label : a.label,
    dashed: typeof patch.dashed === 'boolean' ? patch.dashed : a.dashed,
  }
}

/**
 * 唯一的写入口：add / update / remove / connect / disconnect / set_title。
 *
 * 不变式：
 *   · 删除元素一定连带删掉它的箭头（否则画布上留下指向虚空的线，重新添加同 id 又会诈尸）；
 *   · id 永不改（Agent 用 id 引用元素，改了下一轮就找不到）；
 *   · 一条 op 都不生效时返回**原对象**（React 不重渲、历史不多一条空快照）。
 */
export function applyOps(scene: WhiteboardScene, ops: WhiteboardOp[]): ApplyResult {
  let elements = scene.elements.slice()
  let arrows = scene.arrows.slice()
  let title = scene.title
  let subtitle = scene.subtitle
  let applied = 0
  const skipped: SkippedOp[] = []

  for (const op of ops) {
    if (!op || typeof op !== 'object' || typeof (op as { op?: unknown }).op !== 'string') {
      skipped.push({ op: op as WhiteboardOp, reason: 'invalid' })
      continue
    }
    switch (op.op) {
      case 'add': {
        const el = op.element
        if (!el || typeof el.id !== 'string' || !el.id || typeof el.type !== 'string') {
          skipped.push({ op, reason: 'invalid' })
          break
        }
        if (elements.some((e) => e.id === el.id)) {
          skipped.push({ op, reason: 'duplicate' })
          break
        }
        elements = [...elements, normalizeElement(el)]
        applied++
        break
      }
      case 'update': {
        const patch = (op.patch ?? {}) as WhiteboardPatch
        const i = elements.findIndex((e) => e.id === op.id)
        if (i >= 0) {
          elements = elements.slice()
          elements[i] = normalizeElement({ ...elements[i], ...patch, id: elements[i].id, type: elements[i].type } as WhiteboardElement)
          applied++
          break
        }
        const ai = arrows.findIndex((a) => a.id === op.id)
        if (ai >= 0) {
          arrows = arrows.slice()
          arrows[ai] = patchArrow(arrows[ai], patch)
          applied++
          break
        }
        skipped.push({ op, reason: 'missing' })
        break
      }
      case 'remove': {
        const hadEl = elements.some((e) => e.id === op.id)
        const hadArrow = arrows.some((a) => a.id === op.id || a.from === op.id || a.to === op.id)
        if (!hadEl && !hadArrow) {
          skipped.push({ op, reason: 'missing' })
          break
        }
        elements = elements.filter((e) => e.id !== op.id)
        arrows = arrows.filter((a) => a.id !== op.id && a.from !== op.id && a.to !== op.id)
        applied++
        break
      }
      case 'connect': {
        if (typeof op.from !== 'string' || typeof op.to !== 'string' || op.from === op.to) {
          skipped.push({ op, reason: 'invalid' })
          break
        }
        if (!elements.some((e) => e.id === op.from) || !elements.some((e) => e.id === op.to)) {
          skipped.push({ op, reason: 'missing' })
          break
        }
        if (arrows.some((a) => a.from === op.from && a.to === op.to)) {
          skipped.push({ op, reason: 'duplicate' })
          break
        }
        arrows = [...arrows, {
          id: nextArrowId(arrows),
          type: 'arrow',
          from: op.from,
          to: op.to,
          label: typeof op.label === 'string' && op.label ? op.label : undefined,
          dashed: op.dashed === true || undefined,
        }]
        applied++
        break
      }
      case 'disconnect': {
        if (!arrows.some((a) => a.id === op.id)) {
          skipped.push({ op, reason: 'missing' })
          break
        }
        arrows = arrows.filter((a) => a.id !== op.id)
        applied++
        break
      }
      case 'set_title': {
        if (typeof op.title !== 'string' || !op.title.trim()) {
          skipped.push({ op, reason: 'invalid' })
          break
        }
        title = op.title
        subtitle = typeof op.subtitle === 'string' ? op.subtitle : subtitle
        applied++
        break
      }
      default:
        skipped.push({ op: op as WhiteboardOp, reason: 'unknown' })
    }
  }

  if (!applied) return { scene, applied: 0, skipped }
  return { scene: { ...scene, title, subtitle, elements, arrows }, applied, skipped }
}

/** 删除选中元素（含箭头）：UI 的删除键与工具条删除都走它，保证与 remove op 同语义。 */
export function removeElements(scene: WhiteboardScene, ids: string[]): WhiteboardScene {
  if (!ids.length) return scene
  const ops: WhiteboardOp[] = ids.map((id) => ({ op: 'remove', id }))
  return applyOps(scene, ops).scene
}

// —— 持久化 ——

export interface WhiteboardSave {
  scene: WhiteboardScene
  viewport?: WhiteboardViewport
  updatedAt: number
}

/**
 * 空场景：**新白板的默认内容**，也是 artifact 场景到达前的占位。
 * 绝不能用上一块白板的 scene 顶替（会把 A 写进 B）。
 * 空板是合法场景（schema + 空 elements），所以新板能正常保存/发布。
 */
export function emptyWhiteboardScene(): WhiteboardScene {
  return { schema: WHITEBOARD_SCHEMA, title: '', elements: [], arrows: [] }
}

/**
 * 宽松校验：坏数据（手改过的 localStorage、旧版本）宁可丢，也不要让白板打不开。
 *
 * 契约以 Go 的 `ValidateWhiteboardScene` 为准：**elements 必填**，title / arrows 可省
 * （Agent 只写 elements 也能发布）。以前这里要求 title+arrows，于是 Go 放过的场景
 * 前端打不开 —— 校验器比生产者更严就是"合法产物打不开"的 bug。
 */
export function isWhiteboardScene(v: unknown): v is WhiteboardScene {
  if (!v || typeof v !== 'object') return false
  const s = v as Partial<WhiteboardScene>
  if (s.schema !== WHITEBOARD_SCHEMA) return false
  if (!Array.isArray(s.elements)) return false
  if (s.title !== undefined && typeof s.title !== 'string') return false
  if (s.arrows !== undefined && !Array.isArray(s.arrows)) return false
  return true
}

/**
 * 把 bridge / localStorage 里的一份 JSON 值收敛成场景（artifact 版入口）。
 * 与 parseSavedScene 的区别：输入已经是对象（whiteboard.json），不是存档包装。
 * title / arrows 缺失时补默认值，与 Go 校验器的"可省"保持一致。
 */
export function parseSceneValue(v: unknown): WhiteboardScene | null {
  if (!isWhiteboardScene(v)) return null
  const arrows = Array.isArray(v.arrows) ? v.arrows : []
  return {
    ...v,
    title: typeof v.title === 'string' ? v.title : '',
    elements: v.elements
      .filter((e) => e && typeof e.id === 'string' && typeof e.type === 'string')
      .map((e) => normalizeElement(e)),
    arrows: arrows.filter((a) => a && typeof a.id === 'string' && typeof a.from === 'string' && typeof a.to === 'string'),
  }
}

/**
 * 场景内容指纹（不含 viewport）：判断"重载回来的内容是否与本地相同"。
 *
 * 为什么需要：自己保存也会触发 artifact_published，若只看版本号就 reload，会把用户的
 * past/future 清空 —— 刚改完一版就撤销不了。内容一致时保留历史，只是把版本号对齐。
 *
 * 为什么要**键排序**：bridge 保存时把 scene 重新编码（map 的键按字典序），回读的元素
 * 键序与本地对象不同；直接 JSON.stringify 会把同一份内容判成"变了"。
 */
function stableValue(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(stableValue)
  if (v && typeof v === 'object') {
    const out: Record<string, unknown> = {}
    for (const k of Object.keys(v as Record<string, unknown>).sort()) {
      out[k] = stableValue((v as Record<string, unknown>)[k])
    }
    return out
  }
  return v
}

export function sceneContentKey(scene: WhiteboardScene): string {
  return JSON.stringify(stableValue({
    title: scene.title ?? '',
    subtitle: scene.subtitle ?? '',
    elements: scene.elements,
    arrows: scene.arrows,
  }))
}

export function parseSavedScene(raw: string | null | undefined): WhiteboardSave | null {
  if (!raw) return null
  try {
    const data = JSON.parse(raw) as Partial<WhiteboardSave> & { scene?: unknown }
    const scene = parseSceneValue(data.scene)
    if (!scene) return null
    const vp = data.viewport ?? scene.viewport
    const viewport = vp && isNum(vp.x) && isNum(vp.y) && isNum(vp.k)
      ? { x: vp.x, y: vp.y, k: clampZoom(vp.k) }
      : undefined
    return { scene, viewport, updatedAt: isNum(data.updatedAt) ? data.updatedAt : 0 }
  } catch {
    return null
  }
}

export function serializeScene(scene: WhiteboardScene, viewport?: WhiteboardViewport): string {
  const payload: WhiteboardSave = {
    scene: viewport ? { ...scene, viewport } : scene,
    viewport,
    updatedAt: Date.now(),
  }
  return JSON.stringify(payload)
}

// —— Seed：参考图 1「大模型训练知识地图」——

/**
 * 示例模板「大模型训练知识地图」：**不是新板默认内容**，由用户主动插入
 * （store 的 `insertExampleTemplate`）。新板默认空白见 `emptyWhiteboardScene`。
 * 版式对照参考图：标题/副标题 → 分组小标题 → 一排带箭头的卡片 → 一组小卡片。
 * 坐标全部由上面的布局常量算出来，改常量即可整体重排。
 */
export function seedWhiteboard(): WhiteboardScene {
  const rowY = WB_ROWS.cards
  const cardX = (i: number): number => i * (WB_CARD_W + WB_CARD_GAP)
  const smallX = (i: number): number => i * (WB_SMALL_W + WB_SMALL_GAP)

  const elements: WhiteboardElement[] = [
    // 分组小标题（text + size 12 → 渲染成 section label）
    { id: 'lbl-pre', type: 'text', x: 0, y: WB_ROWS.labels, w: 620, h: 20, text: '预训练阶段：学知识', size: 12, weight: 600 },
    { id: 'lbl-post', type: 'text', x: cardX(3), y: WB_ROWS.labels, w: 460, h: 20, text: '后训练阶段：学做助手', size: 12, weight: 600 },

    // 主链路 5 张卡（规格 §9.1：5 张横向卡片 + 箭头）
    {
      id: 'el-data', type: 'card', x: cardX(0), y: rowY, w: WB_CARD_W, h: WB_CARD_H, tone: 'neutral',
      title: '数据准备',
      body: '网页 / 书籍 / 代码\n清洗 · 去重 · 过滤\n分词成 token',
    },
    {
      id: 'el-pretrain', type: 'card', x: cardX(1), y: rowY, w: WB_CARD_W, h: WB_CARD_H, tone: 'blue',
      title: '预训练',
      body: '预测下一个 token\n万亿级数据量\n学到语言和知识',
    },
    {
      id: 'el-midtrain', type: 'card', x: cardX(2), y: rowY, w: WB_CARD_W, h: WB_CARD_H, tone: 'neutral',
      title: '中期训练',
      body: '扩展上下文\n高质量数据退火\n补充领域知识',
    },
    {
      id: 'el-sft', type: 'card', x: cardX(3), y: rowY, w: WB_CARD_W, h: WB_CARD_H, tone: 'green',
      title: '监督微调 SFT',
      body: '指令 + 回答示范\n学会对话格式\n数据少而精',
    },
    {
      id: 'el-align', type: 'card', x: cardX(4), y: rowY, w: WB_CARD_W, h: WB_CARD_H, tone: 'green',
      title: '做好对齐',
      body: 'RLHF / DPO\n人类比较哪个更好\n更有用、更安全',
    },

    // 基础组
    { id: 'lbl-base', type: 'text', x: 0, y: WB_ROWS.baseLabel, w: 520, h: 20, text: '贯穿始终的基础知识', size: 12, weight: 600 },
    {
      id: 'el-k1', type: 'card', x: smallX(0), y: WB_ROWS.small, w: WB_SMALL_W, h: WB_SMALL_H, tone: 'neutral',
      title: 'Transformer 架构',
      body: '· 自注意力机制\n· Decoder-only 结构\n· 位置编码 RoPE',
    },
    {
      id: 'el-k2', type: 'card', x: smallX(1), y: WB_ROWS.small, w: WB_SMALL_W, h: WB_SMALL_H, tone: 'neutral',
      title: 'Scaling Law',
      body: '· 参数、数据、算力的配比\n· Chinchilla：约 20 token/参数\n· 小模型预测大模型效果',
    },
    {
      id: 'el-k3', type: 'card', x: smallX(2), y: WB_ROWS.small, w: WB_SMALL_W, h: WB_SMALL_H, tone: 'neutral',
      title: '分布式训练',
      body: '· 数据 / 张量 / 流水线并行\n· ZeRO 切分优化器状态\n· 千卡 GPU 集群通信',
    },
    {
      id: 'el-k4', type: 'card', x: smallX(3), y: WB_ROWS.small, w: WB_SMALL_W, h: WB_SMALL_H, tone: 'neutral',
      title: '训练稳定性',
      body: '· BF16 混合精度\n· AdamW + 学习率预热衰减\n· 处理 loss 尖峰',
    },
  ]

  const arrows: WhiteboardArrow[] = [
    { id: 'a_1', type: 'arrow', from: 'el-data', to: 'el-pretrain' },
    { id: 'a_2', type: 'arrow', from: 'el-pretrain', to: 'el-midtrain' },
    { id: 'a_3', type: 'arrow', from: 'el-midtrain', to: 'el-sft' },
    { id: 'a_4', type: 'arrow', from: 'el-sft', to: 'el-align' },
  ]

  return {
    schema: WHITEBOARD_SCHEMA,
    title: '大模型训练知识地图',
    subtitle: '先预训练学知识，再后训练学做助手',
    elements,
    arrows,
  }
}

/** 新建元素（UI 的「卡片/文字/便签/形状/评论」工具）：坐标 = 以点击点为中心。 */
export function makeElement(
  type: 'card' | 'text' | 'note' | 'shape',
  at: { x: number; y: number },
  copy: { title: string; text: string; note: string; author: string },
): WhiteboardElement {
  const size = DEFAULT_SIZES[type]
  const x = Math.round(at.x - size.w / 2)
  const y = Math.round(at.y - size.h / 2)
  const id = newElementId('el')
  switch (type) {
    case 'card':
      return { id, type: 'card', x, y, w: size.w, h: size.h, tone: 'neutral', title: copy.title, body: '' }
    case 'text':
      return { id, type: 'text', x, y, w: size.w, h: size.h, text: copy.text, size: 18, weight: 600 }
    case 'note':
      return { id, type: 'note', x, y, w: size.w, h: size.h, tone: 'orange', text: copy.note }
    case 'shape':
      return { id, type: 'shape', x, y, w: size.w, h: size.h, shape: 'rect', tone: 'blue', stroke: true, label: '' }
    default:
      return { id, type: 'note', x, y, w: size.w, h: size.h, tone: 'orange', text: copy.note, author: copy.author }
  }
}

/** 评论工具：带作者的便签（规格 §4.2「评论 = 在点击位置创建 note」）。 */
export function makeComment(
  at: { x: number; y: number },
  copy: { note: string; author: string },
): WhiteboardNote {
  const size = DEFAULT_SIZES.note
  return {
    id: newElementId('el'),
    type: 'note',
    x: Math.round(at.x - size.w / 2),
    y: Math.round(at.y - size.h / 2),
    w: size.w,
    h: size.h,
    tone: 'orange',
    text: copy.note,
    author: copy.author,
  }
}

// —— Ask Agent：prompt 与回复解析 ——

function truncate(s: string, n: number): string {
  const flat = s.replace(/\s+/g, ' ').trim()
  return flat.length > n ? `${flat.slice(0, n)}…` : flat
}

/** 场景摘要（规格 §5.2：省略坐标以省 token；选中元素另给全量）。 */
export function sceneSummary(scene: WhiteboardScene, maxElements = 80): string {
  const els = scene.elements.slice(0, maxElements).map((e) => {
    const tone = e.tone ?? 'neutral'
    const label = truncate(elementLabel(e), 48)
    return `- ${e.id} | ${e.type} | ${label || '(空)'} | ${tone}`
  })
  const arrows = scene.arrows.map((a) => `- ${a.id}: ${a.from} → ${a.to}${a.label ? ` (${a.label})` : ''}`)
  const more = scene.elements.length > maxElements ? `\n（另有 ${scene.elements.length - maxElements} 个元素省略）` : ''
  return [
    `标题：${scene.title}`,
    scene.subtitle ? `副标题：${scene.subtitle}` : '',
    `元素：\n${els.join('\n') || '（无）'}${more}`,
    `箭头：\n${arrows.join('\n') || '（无）'}`,
  ].filter(Boolean).join('\n')
}

export interface AskPromptInput {
  scene: WhiteboardScene
  selection: string[]
  instruction: string
  /** 有 artifact 时走「改文件 + 发布」；没有时走「回复 JSON ops」（本地 demo）。 */
  artifact?: { artifactId: string; entry: string }
}

/**
 * Ask Agent 的 prompt 契约（规格 §5.2）。
 *
 * 两种模式**互斥**，不能同时教：
 *   · artifact（有 source）：唯一写入路径是「读 whiteboard.json → 只改需要的字段 →
 *     write_file 写回完整文件 → artifact_publish」。这里绝不能出现 ops DSL：模型会
 *     二选一，而只回 ops 不写文件时画布不会变（P1-6 的双写冲突）。
 *   · 本地 demo（无 source）：没有文件可写，才回 ```json ops 让 UI 应用。
 *
 * artifact 模式直接给**带坐标的完整 JSON**（白板很小），而不是省略坐标的摘要：
 * 摘要会让模型"重写整个文件"时自己编坐标，版式当场被毁。
 */
export function buildAskPrompt({ scene, selection, instruction, artifact }: AskPromptInput): string {
  const byId = new Map(scene.elements.map((e) => [e.id, e]))
  const picked = selection.map((id) => byId.get(id)).filter((e): e is WhiteboardElement => !!e)
  const pickedText = picked.length
    ? picked.map((e) => `- ${e.id} | ${e.type} | ${truncate(elementLabel(e), 80)}`).join('\n')
    : '（无，用户没有选中元素）'

  if (artifact) {
    return [
      `你在编辑白板文件 ${artifact.entry}（artifact ${artifact.artifactId}）。`,
      '步骤：',
      `1. 先用 read_file 读 ${artifact.entry}，以磁盘上的内容为准。`,
      '2. 只改需要改的字段；**保留所有元素的 x/y/w/h 与未涉及的元素**，不要重排、不要删掉没提到的卡片。',
      `3. 用 write_file 把**完整**的 whiteboard.json 写回（JSON 对象；schema=1 与 elements 必填，title/arrows 可省略）。`,
      `4. 再调用 artifact_publish：entry=${artifact.entry}，type=whiteboard。只有发布成功，画布才会更新。`,
      '不要只回复 JSON 代码块；不要用 update/add 之类的 ops 语法，也不要 remove + add 重建元素。',
      '',
      '元素类型与字段：',
      '  card  {title, body, tone}',
      '  text  {text, size}',
      '  note  {text, author}',
      '  shape {shape:"rect"|"ellipse", label, tone}',
      'tone 取值：neutral | blue | green | orange | red | violet',
      'id 保持不变；新增元素用 el_ 前缀的新 id，不要与已有 id 重复。',
      '',
      '当前场景（完整 JSON，含坐标；按它保留未改动部分）：',
      JSON.stringify(scene, null, 2),
      '',
      '选中元素：',
      pickedText,
      '',
      `用户要求：${instruction}`,
    ].join('\n')
  }

  return [
    '你在编辑一块结构化白板。只输出一个 ```json 代码块，不要解释，不要输出别的代码块。',
    '格式：{"ops":[{"op":"update","id":"...","patch":{"title":"..."}}]}',
    '可用 op：add / update / remove / connect / disconnect / set_title。',
    '元素类型与字段：',
    '  card  {title, body, tone}',
    '  text  {text, size}',
    '  note  {text, author}',
    '  shape {shape:"rect"|"ellipse", label, tone}',
    'tone 取值：neutral | blue | green | orange | red | violet',
    'add 必须带完整元素，例如 {"op":"add","element":{"id":"el_new1","type":"card","x":0,"y":0,"w":196,"h":104,"title":"…","body":"…","tone":"blue"}}',
    'connect 形如 {"op":"connect","from":"el_a","to":"el_b","label":"可选"}',
    'set_title 形如 {"op":"set_title","title":"…","subtitle":"…"}',
    'id 只能用下面场景里已有的 id；新增元素用 el_ 前缀的新 id，不要与已有 id 重复。',
    '改文案/改色/移动都优先用 update（只给要改的字段），不要 remove + add 重建元素。',
    '',
    '当前场景（省略坐标以省 token）：',
    sceneSummary(scene),
    '',
    '选中元素：',
    pickedText,
    '',
    `用户要求：${instruction}`,
  ].join('\n')
}

export interface ParsedOps {
  ops: WhiteboardOp[]
  error?: 'no_json' | 'bad_json' | 'no_ops'
}

function asOps(v: unknown): WhiteboardOp[] {
  if (!v || typeof v !== 'object') return []
  const raw = (v as { ops?: unknown }).ops
  if (!Array.isArray(raw)) return []
  const out: WhiteboardOp[] = []
  for (const item of raw) {
    if (!item || typeof item !== 'object') continue
    const op = (item as { op?: unknown }).op
    if (typeof op !== 'string') continue
    if (op === 'add' && !(item as { element?: unknown }).element) continue
    if (op === 'update' && typeof (item as { id?: unknown }).id !== 'string') continue
    if (op === 'remove' && typeof (item as { id?: unknown }).id !== 'string') continue
    if (op === 'disconnect' && typeof (item as { id?: unknown }).id !== 'string') continue
    if (op === 'connect' && (typeof (item as { from?: unknown }).from !== 'string' || typeof (item as { to?: unknown }).to !== 'string')) continue
    if (op === 'set_title' && typeof (item as { title?: unknown }).title !== 'string') continue
    out.push(item as WhiteboardOp)
  }
  return out
}

/**
 * 从 Agent 回复里取 ops。认三种形态（宽进）：
 *   ① ```json … ``` 围栏（契约形态，可能夹在解释文字里，取第一个能解析出 ops 的）；
 *   ② 裸 JSON 对象（模型偶尔忘了围栏）；
 *   ③ 顶层 key 是 whiteboard_ops 的变体。
 * 解析不出来时给出原因，UI 据此提示「Agent 没有返回可应用的操作」而不是静默失败。
 */
export function parseOpsFromText(text: string): ParsedOps {
  const src = String(text ?? '')
  if (!src.trim()) return { ops: [], error: 'no_json' }

  const fences = [...src.matchAll(/```(?:json|JSON)?\s*([\s\S]*?)```/g)].map((m) => m[1])
  const candidates: string[] = [...fences]
  const firstBrace = src.indexOf('{')
  const lastBrace = src.lastIndexOf('}')
  if (firstBrace >= 0 && lastBrace > firstBrace) candidates.push(src.slice(firstBrace, lastBrace + 1))

  let sawJson = false
  for (const raw of candidates) {
    let parsed: unknown
    try {
      parsed = JSON.parse(raw.trim())
    } catch {
      continue
    }
    sawJson = true
    if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
      const obj = parsed as { ops?: unknown; whiteboard_ops?: unknown }
      const ops = asOps(obj.ops !== undefined ? obj : { ops: obj.whiteboard_ops })
      if (ops.length) return { ops }
    }
  }
  return { ops: [], error: sawJson ? 'no_ops' : fences.length ? 'bad_json' : 'no_json' }
}
