// 板级评论的纯模型（P2-D，契约 §2.2）。
//
// 这一层只做**数组 → 数组**的事：校验、增删改、编号、居中视口。不 import React/DOM，
// 也不碰 store/bridge —— scripts/test-board-comments.mjs 直接打它（esbuild → cjs → node）。
//
// 为什么把评论的"操作"单独放一份，而不是塞进 lib/board.ts：
//   · board.ts 管的是**文档形状**（wire ↔ render、schema 闸门），它必须与 Go 的
//     ValidateBoardDoc 一一对应；
//   · 这里是**编辑语义**（"加一条评论"、"解决"、"重开"），Go 侧没有对应实现
//     （评论是前端编辑出来的，bridge 只校验形状）。
//   两者混在一起，会让"Go 侧加一个字段"变成"要在这份文件里找操作"。
//
// 所有函数都是**纯函数**：不改入参（返回新数组），失败返回 { ok:false, error } 而不是抛
// 异常 —— store 要把 error 翻成一句人话给用户看。

import {
  BOARD_COMMENT_AUTHOR_MAX,
  BOARD_COMMENT_BODY_MAX,
  BOARD_COMMENT_COORD_MAX,
  BOARD_COMMENT_ID_MAX,
  BOARD_COMMENT_ID_RE,
  BOARD_MAX_COMMENTS,
  type BoardComment,
} from './board'

export type CommentResult =
  | { ok: true; comments: BoardComment[]; changed: boolean }
  | { ok: false; error: CommentError }

/** 失败原因（store 用它选 i18n 文案，组件不自己编字符串）。 */
export type CommentError =
  | 'invalid-id'
  | 'invalid-coord'
  | 'empty-body'
  | 'body-too-long'
  | 'author-too-long'
  | 'not-found'
  | 'too-many'
  | 'invalid-time'

/** 新建评论的输入：钉点世界坐标 + 可选锚点。 */
export interface CommentDraft {
  x: number
  y: number
  nodeId?: string
}

const fail = (error: CommentError): CommentResult => ({ ok: false, error })
const done = (comments: BoardComment[], changed: boolean): CommentResult => ({ ok: true, comments, changed })

/** 正文归一化：只 trim 前后空白（用户写的换行与缩进是他的排版）。 */
export function normalizeCommentBody(raw: string): string {
  return String(raw ?? '').replace(/\r\n?/g, '\n').trim()
}

/** 正文是否合法（trim 后 1..2000 字符）。 */
export function commentBodyIssue(raw: string): CommentError | null {
  const text = normalizeCommentBody(raw)
  if (!text) return 'empty-body'
  if ([...text].length > BOARD_COMMENT_BODY_MAX) return 'body-too-long'
  return null
}

/** 作者名归一化（空串 = 没有作者，不写进文档）。 */
export function normalizeCommentAuthor(raw: string | undefined): string {
  return String(raw ?? '').trim()
}

/** 钉点坐标是否合法（有限且 |v| ≤ 1e7）。 */
export function commentCoordOK(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v) && Math.abs(v) <= BOARD_COMMENT_COORD_MAX
}

/**
 * 钉点坐标的归一化：世界坐标可以是小数，保留两位就够（0.01px 的精度远超人眼与像素）。
 *
 * 为什么要收敛而不是原样存：指针位置带着亚像素噪声，`x: 120.40000000000002` 这种值会
 * 让同一块板在两次保存之间产生 diff，而且 e2e 里没法断言坐标。
 */
export function roundCommentCoord(v: number): number {
  return Math.round(v * 100) / 100
}

/** 评论 id 是否合法（1..64 个 [A-Za-z0-9_-]）。 */
export function commentIDOK(id: unknown): id is string {
  return typeof id === 'string' && BOARD_COMMENT_ID_RE.test(id)
}

/**
 * 生成一个不冲突的评论 id（`c_<时间基>`，冲突就加序号）。
 *
 * 不用随机数：随机 id 让 e2e 与日志无法复现（"这条评论"每次跑都是另一个 id）。
 * 时间基取 createdAt 的 36 进制 + 一个递增序号，可读且稳定。
 */
export function nextCommentID(comments: readonly BoardComment[], at: number): string {
  const taken = new Set(comments.map((c) => c.id))
  const base = `c_${Math.max(0, Math.floor(at)).toString(36)}`
  let id = base.slice(0, BOARD_COMMENT_ID_MAX)
  let n = 2
  while (taken.has(id)) {
    const suffix = `_${n}`
    id = base.slice(0, BOARD_COMMENT_ID_MAX - suffix.length) + suffix
    n++
  }
  return id
}

/**
 * 加一条评论（追加到末尾：数组顺序 = 创建顺序，编号按 createdAt 排序算，见 commentNumbering）。
 *
 * `at` 是 createdAt（epoch ms）。测试里传固定值，运行时不传 = Date.now()。
 */
export function addComment(
  comments: readonly BoardComment[],
  draft: CommentDraft,
  opts: { body: string; author?: string; at?: number; id?: string } = { body: '' },
): CommentResult {
  if (comments.length >= BOARD_MAX_COMMENTS) return fail('too-many')
  if (!commentCoordOK(draft.x) || !commentCoordOK(draft.y)) return fail('invalid-coord')
  const bodyIssue = commentBodyIssue(opts.body)
  if (bodyIssue) return fail(bodyIssue)
  const author = normalizeCommentAuthor(opts.author)
  if ([...author].length > BOARD_COMMENT_AUTHOR_MAX) return fail('author-too-long')
  const at = Math.floor(opts.at ?? Date.now())
  if (!Number.isFinite(at) || at <= 0) return fail('invalid-time')
  const id = opts.id ?? nextCommentID(comments, at)
  if (!commentIDOK(id)) return fail('invalid-id')
  if (comments.some((c) => c.id === id)) return fail('invalid-id')
  const nodeId = String(draft.nodeId ?? '').trim()
  const next: BoardComment = {
    id,
    x: roundCommentCoord(draft.x),
    y: roundCommentCoord(draft.y),
    ...(nodeId ? { nodeId } : {}),
    body: normalizeCommentBody(opts.body),
    ...(author ? { author } : {}),
    createdAt: at,
  }
  return done([...comments, next], true)
}

/** 改正文（空正文 = 拒绝，不是"删掉这条"）。 */
export function updateCommentBody(comments: readonly BoardComment[], id: string, body: string): CommentResult {
  const i = comments.findIndex((c) => c.id === id)
  if (i < 0) return fail('not-found')
  const issue = commentBodyIssue(body)
  if (issue) return fail(issue)
  const text = normalizeCommentBody(body)
  const cur = comments[i]
  if (cur.body === text) return done([...comments], false)
  const next = [...comments]
  next[i] = { ...cur, body: text }
  return done(next, true)
}

/**
 * 解决（记下时间）。已经解决 = 无变化（不刷新 resolvedAt）。
 *
 * 为什么"已解决再点解决"不算变化：它会让**一次点击**变成一条历史 + 一次保存，
 * 而文档内容其实一个字都没变 —— 用户撤销一次却看不到任何不同。
 */
export function resolveComment(comments: readonly BoardComment[], id: string, at?: number): CommentResult {
  const i = comments.findIndex((c) => c.id === id)
  if (i < 0) return fail('not-found')
  const cur = comments[i]
  if (cur.resolvedAt !== undefined) return done([...comments], false)
  const stamp = Math.floor(at ?? Date.now())
  if (!Number.isFinite(stamp) || stamp <= 0) return fail('invalid-time')
  const next = [...comments]
  next[i] = { ...cur, resolvedAt: stamp }
  return done(next, true)
}

/** 重开（去掉 resolvedAt）。本来就没解决 = 无变化。 */
export function reopenComment(comments: readonly BoardComment[], id: string): CommentResult {
  const i = comments.findIndex((c) => c.id === id)
  if (i < 0) return fail('not-found')
  const cur = comments[i]
  if (cur.resolvedAt === undefined) return done([...comments], false)
  const next = [...comments]
  const { resolvedAt: _drop, ...rest } = cur
  next[i] = rest
  return done(next, true)
}

/** 删除一条（二次确认由 UI 负责，模型不做"软删除"）。 */
export function removeComment(comments: readonly BoardComment[], id: string): CommentResult {
  const i = comments.findIndex((c) => c.id === id)
  if (i < 0) return fail('not-found')
  return done(comments.filter((_, k) => k !== i), true)
}

/**
 * 钉点编号：按 createdAt 升序（同刻按 id 兜底），返回 id → 序号（从 1 开始）。
 *
 * 编号是"第几早的那条评论"，**不随解决/重开变化**（已解决的评论仍然占着它的号 —— 用户
 * 在对话里说"看 3 号"时，3 号不会因为把 3 号解决了就变成别的评论）。
 *
 * 删除会让后面的号前移（1..N 始终密集）：留空档的话，用户看到"1、2、4"只会以为 3 号
 * 丢了；而删掉的评论本来就不在板上了，"第 4 条"前移成"第 3 条"没有任何歧义。
 */
export function commentNumbering(comments: readonly BoardComment[]): Map<string, number> {
  const sorted = [...comments].sort(compareComments)
  const out = new Map<string, number>()
  sorted.forEach((c, i) => out.set(c.id, i + 1))
  return out
}

/** 创建顺序（createdAt 升序，同刻按 id 升序保证确定性）。 */
export function compareComments(a: BoardComment, b: BoardComment): number {
  if (a.createdAt !== b.createdAt) return a.createdAt - b.createdAt
  return a.id < b.id ? -1 : a.id > b.id ? 1 : 0
}

/** 面板列表的顺序：未解决的在前（新的在上），已解决的在后（新解决的在上）。 */
export function sortCommentsForPanel(comments: readonly BoardComment[]): BoardComment[] {
  const unresolved = comments.filter((c) => c.resolvedAt === undefined)
  const resolved = comments.filter((c) => c.resolvedAt !== undefined)
  unresolved.sort((a, b) => b.createdAt - a.createdAt || (a.id < b.id ? 1 : -1))
  resolved.sort((a, b) => (b.resolvedAt ?? 0) - (a.resolvedAt ?? 0) || (a.id < b.id ? 1 : -1))
  return [...unresolved, ...resolved]
}

/** 面板/画布上要显示哪些（"显示已解决"关掉时只留未解决）。 */
export function visibleComments(comments: readonly BoardComment[], showResolved: boolean): BoardComment[] {
  return showResolved ? [...comments] : comments.filter((c) => c.resolvedAt === undefined)
}

/** 未解决 / 已解决条数（面板标题与工具条角标共用）。 */
export function commentCounts(comments: readonly BoardComment[]): { open: number; resolved: number } {
  let open = 0
  let resolved = 0
  for (const c of comments) {
    if (c.resolvedAt === undefined) open++
    else resolved++
  }
  return { open, resolved }
}

/**
 * 让某个钉点居中的视口（世界坐标 → 屏幕）。
 *
 * 只改 x/y，**不改 k**：用户已经调好的缩放不该因为"点了一条评论"被重置（对比模式那种
 * 强制 k=1 是另一回事）。尺寸还没量好（0×0）时返回 null，调用方保持原视口 —— 拿 0 尺寸
 * 算出来的视口是 NaN。
 */
export function commentFocusViewport(
  pin: { x: number; y: number },
  size: { w: number; h: number },
  k: number,
): { x: number; y: number; k: number } | null {
  if (!(size.w > 40) || !(size.h > 40)) return null
  if (!commentCoordOK(pin.x) || !commentCoordOK(pin.y)) return null
  if (!Number.isFinite(k) || k <= 0) return null
  return { x: size.w / 2 - k * pin.x, y: size.h / 2 - k * pin.y, k }
}

/**
 * 时间显示（面板/评论卡）：同一天只显示时分，否则带日期。
 *
 * 纯函数（不碰 Intl 的 locale 数据以外的环境），`lang` 只用来选 zh 的"今天/昨天"。
 * 传 now 而不是读 Date.now()：测试要能钉住"同一天"的判定。
 */
export function formatCommentTime(at: number, lang: string, now = Date.now()): string {
  if (!Number.isFinite(at) || at <= 0) return ''
  const d = new Date(at)
  const n = new Date(now)
  const sameDay = d.getFullYear() === n.getFullYear() && d.getMonth() === n.getMonth() && d.getDate() === n.getDate()
  const hh = String(d.getHours()).padStart(2, '0')
  const mm = String(d.getMinutes()).padStart(2, '0')
  if (sameDay) return `${hh}:${mm}`
  const mo = String(d.getMonth() + 1).padStart(2, '0')
  const dd = String(d.getDate()).padStart(2, '0')
  if (lang === 'zh') {
    if (d.getFullYear() === n.getFullYear()) return `${mo}-${dd} ${hh}:${mm}`
    return `${d.getFullYear()}-${mo}-${dd} ${hh}:${mm}`
  }
  return d.getFullYear() === n.getFullYear() ? `${mo}-${dd} ${hh}:${mm}` : `${d.getFullYear()}-${mo}-${dd} ${hh}:${mm}`
}

/**
 * 整表校验（保存前的最后一道闸）：返回第一个问题，null = 全表合法。
 *
 * store 在 commitBoard 之前用它兜底：模型层的每个操作都自校验过，但**历史数据**
 * （别的客户端写的、手改的）可能不合规 —— 那种板不该被本进程再存一次。
 */
export function commentListIssue(comments: readonly BoardComment[]): CommentError | null {
  if (comments.length > BOARD_MAX_COMMENTS) return 'too-many'
  const ids = new Set<string>()
  for (const c of comments) {
    if (!commentIDOK(c.id) || ids.has(c.id)) return 'invalid-id'
    ids.add(c.id)
    if (!commentCoordOK(c.x) || !commentCoordOK(c.y)) return 'invalid-coord'
    const issue = commentBodyIssue(c.body)
    if (issue) return issue
    if ([...normalizeCommentAuthor(c.author)].length > BOARD_COMMENT_AUTHOR_MAX) return 'author-too-long'
    if (!Number.isInteger(c.createdAt) || c.createdAt <= 0) return 'invalid-time'
    if (c.resolvedAt !== undefined && (!Number.isInteger(c.resolvedAt) || c.resolvedAt <= 0)) return 'invalid-time'
  }
  return null
}
