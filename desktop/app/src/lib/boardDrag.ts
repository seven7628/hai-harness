// Board 拖拽（P1-5）：产物选择器 / 产物管理页 → 画布。
//
// 为什么单独一个纯函数模块（而不是写在 BoardPage / BoardCanvas 里）：
//   · 拖拽载荷是**跨组件、跨页面**的协议（picker 与 ArtifactsPage 都要写，BoardCanvas
//     要读）。协议写两遍就会一边加字段、另一边不认，症状是"拖了没反应"；
//   · 落点换算（client → 世界坐标）与「越界忽略」是同一条规则，测试要在 Node 里直接钉住
//     （E2E 只能证明"某一次拖拽落对了"，覆盖不到 k≠1 / 落在画布外）；
//   · 本文件不 import React / DOM：只吃数字和字符串，esbuild 打出来就能跑。
import { screenToWorld } from './whiteboard'

/**
 * 拖拽载荷的 MIME（唯一实现）。
 *
 * 为什么用自定义 MIME 而不是 `text/plain`：画布只该接受"产物"这一种拖拽源，浏览器里
 * 还有拖文件、拖文本、拖链接；用 `text/plain` 就等于把整条 drop 通道对任意来源开放
 * （用户从浏览器拖一段文字到画布，会得到一个 artifactId 是那行字的坏节点）。
 * `text/plain` 仍然写一份（便于调试/外部工具识别），但**读的时候只认自定义 MIME**。
 */
export const BOARD_ARTIFACT_MIME = 'application/x-hai-artifact'

/** 拖拽载荷：与 `addArtifactNode({artifactId, version, entry})` 一一对应。 */
export interface BoardDragPayload {
  artifactId: string
  /** 0 = 跟随最新（P0-4 的语义值），> 0 = 固定版本。负数是坏数据。 */
  version: number
  entry: string
  /** 只用于拖拽预览/日志，不参与文档写入。 */
  title?: string
}

/** 画布在屏幕上的矩形（getBoundingClientRect 的子集）。 */
export interface BoardDropRect {
  left: number
  top: number
  width: number
  height: number
}

/** 视口（与 whiteboard.ts 的 WhiteboardViewport 同形；这里只声明用到的三个数）。 */
export interface BoardDropViewport {
  x: number
  y: number
  k: number
}

function isFiniteNum(n: unknown): n is number {
  return typeof n === 'number' && Number.isFinite(n)
}

/**
 * 把载荷编成 dragstart 的字符串。
 *
 * 只保留协议字段（不整包透传调用方的对象）：多出来的字段将来会变成"某个调用点偷偷
 * 塞了 entry 覆盖"，而拖拽的语义是"把这个产物这一版放上板"，没有第二个自由度。
 */
export function encodeBoardDrag(payload: BoardDragPayload): string {
  const out: BoardDragPayload = {
    artifactId: String(payload.artifactId ?? ''),
    version: Math.floor(Number(payload.version) || 0),
    entry: String(payload.entry ?? ''),
  }
  const title = typeof payload.title === 'string' ? payload.title.trim() : ''
  if (title) out.title = title
  return JSON.stringify(out)
}

/**
 * 解析 drop 的载荷；不合法一律返回 null（调用方安全忽略）。
 *
 * 校验口径与 addArtifactNode 一致：artifactId / entry 非空、version 是 **≥0 的整数**。
 * 负版本不是"更早的版本"（Go 侧 ValidateBoardDoc 同样拒绝），缺字段的载荷是别的页面
 * 写错了协议 —— 两种都不该在画布上留一个永远打不开的节点。
 */
export function parseBoardDrag(raw: unknown): BoardDragPayload | null {
  if (typeof raw !== 'string' || !raw.trim()) return null
  let v: unknown
  try {
    v = JSON.parse(raw)
  } catch {
    return null
  }
  if (!v || typeof v !== 'object' || Array.isArray(v)) return null
  const o = v as Record<string, unknown>
  const artifactId = typeof o.artifactId === 'string' ? o.artifactId.trim() : ''
  const entry = typeof o.entry === 'string' ? o.entry.trim() : ''
  const version = typeof o.version === 'number' && Number.isFinite(o.version) ? Math.floor(o.version) : NaN
  if (!artifactId || !entry) return null
  if (!Number.isInteger(version) || version < 0) return null
  const title = typeof o.title === 'string' && o.title.trim() ? o.title.trim() : undefined
  return { artifactId, version, entry, ...(title ? { title } : {}) }
}

/**
 * client 坐标 → 世界坐标（画布落点）。
 *
 * 返回 null = 这次 drop 不该落地：视口/矩形坏了（k ≤ 0、尺寸为 0），或指针根本不在
 * 画布矩形里（拖到顶栏/右栏松手）。"越界就忽略"比"夹到边缘"诚实 —— 夹边会让用户
 * 以为自己的落点被尊重了，实际节点跑到了别处。
 *
 * 坐标系与 BoardCanvas.pointerWorld 完全一致：先减画布左上角（client → 画布局部屏幕
 * 像素），再按 viewport 反变换。两条路径必须同一套数学，否则"拖进来的位置"会和
 * "点一下加的位置"差一个画布偏移。
 */
export function boardDropPoint(
  vp: BoardDropViewport,
  rect: BoardDropRect | null | undefined,
  client: { x: number; y: number },
): { x: number; y: number } | null {
  if (!rect) return null
  if (!isFiniteNum(vp?.x) || !isFiniteNum(vp?.y) || !isFiniteNum(vp?.k) || vp.k <= 0) return null
  if (!isFiniteNum(rect.left) || !isFiniteNum(rect.top) || !isFiniteNum(rect.width) || !isFiniteNum(rect.height)) return null
  if (rect.width <= 0 || rect.height <= 0) return null
  if (!isFiniteNum(client?.x) || !isFiniteNum(client?.y)) return null
  const local = { x: client.x - rect.left, y: client.y - rect.top }
  // 边界按闭区间：正好压在画布边上松手算落在画布内（用户看到的是"在边上"）。
  if (local.x < 0 || local.y < 0 || local.x > rect.width || local.y > rect.height) return null
  return screenToWorld(vp, local)
}

/** 选择器/产物页里可拖拽的最小形状（ArtifactListItem 的子集）。 */
export interface BoardArtifactSearchItem {
  id: string
  title?: string
  entry?: string
  type?: string
}

/**
 * 产物搜索过滤：标题 / entry / type / id，大小写不敏感，多关键词空格分隔（AND）。
 *
 * 为什么是多关键词而不是整串 includes：产物标题常常是"设计评审 · 首页"，用户输入
 * "评审 首页"时整串匹配会一条都不剩。分词后逐个命中更接近人的直觉，而且不需要索引。
 *
 * 空查询返回原数组（引用相等）：调用方可以据此跳过重排，列表不会因为"搜索框还空着"
 * 每敲一个字符就重建一次。
 */
export function filterBoardArtifacts<T extends BoardArtifactSearchItem>(items: readonly T[], query: string): T[] {
  const q = String(query ?? '').trim().toLowerCase()
  if (!q) return items as T[]
  const terms = q.split(/\s+/).filter(Boolean)
  return items.filter((it) => {
    const hay = `${it.title ?? ''}\n${it.entry ?? ''}\n${it.type ?? ''}\n${it.id ?? ''}`.toLowerCase()
    return terms.every((term) => hay.includes(term))
  })
}
