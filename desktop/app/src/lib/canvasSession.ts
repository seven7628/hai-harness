// canvasSession —— 画布/产物会话的纯函数（无 React / DOM / store 依赖，可直接单测）。
//
// 归属模型：**一个产物（画布）= 一个会话**。bridge 侧是 artifactId → sid 的绑定表
// （desktop/bridge/canvas_sessions.go），前端只负责三件小事：
//   ① 起个用户看得懂的标题（左栏里要能一眼认出"这是哪块画布的对话"）；
//   ② 认出会话列表里哪些是画布会话（画布会话排在普通项目会话之后，且带标）；
//   ③ 在需要分组时把它们从普通会话流里摘出来（不混进"最近会话"）。
//
// 为什么这些要单独成模块：它们是**展示口径**，而口径一旦散落在 LeftPanel 的两套渲染
// （宽/窄形态）里，就会各写一遍、慢慢分叉 —— 分叉的表现是"宽形态里有画布标、窄形态没有"。

/** 会话列表里最小可见形状（bridge 的 canvas_artifact → SessionMeta.canvasArtifact）。 */
export interface CanvasSessionLike {
  id: string
  title?: string
  canvasArtifact?: string
  updatedAt?: number
  pinned?: boolean
}

/** 这条会话是不是画布会话（属于某个产物）。 */
export function isCanvasSession(s: CanvasSessionLike | null | undefined): boolean {
  return !!s && typeof s.canvasArtifact === 'string' && s.canvasArtifact !== ''
}

/**
 * 画布会话的标题：`画布 · <画布名>`。
 *
 * 前缀是刻意的：左栏是纯文本列表，没有图标就很难区分"这块画布的对话"和"项目里的对话"；
 * 而画布名本身（Board.title）通常就是用户自己起的，最容易被认出来。
 * 没有标题时退回 artifactId —— 显示一个空标题的会话比显示一串 id 更糟：用户点不进去也删不掉。
 */
export function canvasSessionTitle(boardTitle: string | undefined | null, artifactId: string): string {
  const name = String(boardTitle ?? '').replace(/\s+/g, ' ').trim()
  if (name) return `画布 · ${name}`
  const id = String(artifactId ?? '').trim()
  return id ? `画布 · ${id}` : '画布'
}

/**
 * 把会话列表拆成「普通项目会话 / 画布会话」两组（各自保持传入顺序）。
 *
 * 用途：左栏分组与测试断言。分组不排序 —— 排序口径在 store 的 sortSessions 里
 * （画布会话整体排最后），这里只做归类，改一处不会同时改掉两件事。
 */
export function splitCanvasSessions<T extends CanvasSessionLike>(list: readonly T[]): { regular: T[]; canvas: T[] } {
  const regular: T[] = []
  const canvas: T[] = []
  for (const s of list ?? []) (isCanvasSession(s) ? canvas : regular).push(s)
  return { regular, canvas }
}
