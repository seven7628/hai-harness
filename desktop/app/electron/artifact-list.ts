// artifact-list.ts — `artifact:list` / `artifact:get` 的**纯**请求/回执映射。
//
// 为什么单独成模块：这两个处理器是「全局产物库」迁移里最容易悄悄回退的一处 ——
// 迁移前 list 必带 workspace（版本库在工作区里），迁移后版本库是全局的，list 无
// workspace 也必须能跑；同时回执里的 `root`（全局库根）与每项的 `workspace`
// （这件产物来自哪个工作区）是管理页「来源」badge 的唯一依据，白名单裁剪掉它，
// 界面就会把所有产物显示成同一个来源。纯函数放这里，node:test 能直接盯住字段。
//
// 字段口径（bridge ⇄ 主进程）：
//   · 请求：workspace 可选（有值 = 按工作区过滤/审计，无值 = 全局列表）；
//   · 回执：root（全局库绝对路径）、items[].workspace（来源工作区绝对路径）。
//     两者都**原样透传**，老 bridge 没有这些字段时保持缺省（不是空串）。

/** 每页上限，对齐 §27-22（60）：前端不传时也不该让 bridge 回无穷多。 */
export const ARTIFACT_LIST_PAGE_MAX = 60

export type ArtifactItemWire = {
  id: string
  title: string
  entry: string
  type: string
  latest: number
  fileCount: number
  totalBytes: number
  coverVersion: number
  coverHash: string
  updatedAt: string
  entryMissing: boolean
  /** 来源工作区（全局库下同一件产物可能被多个工作区引用）；空 = bridge 没给。 */
  workspace?: string
}

const str = (v: unknown): string => (typeof v === 'string' ? v : '')
const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) ? v : 0)

export type ArtifactListRequestLike = {
  workspace?: string
  q?: string
  type?: string
  sort?: string
  cursor?: string
  limit?: number
}

/**
 * 请求 → bridge payload。
 *
 * workspace **不再必填**：空 = 全局列表。有值才带（空串带下去会被 bridge 当成
 * "工作区为空"从而报 BAD_REQUEST —— 那正是迁移后"产物页打不开"的形状）。
 */
export function artifactListPayload(req: ArtifactListRequestLike | undefined): Record<string, unknown> {
  const workspace = String(req?.workspace ?? '').trim()
  return {
    ...(workspace ? { workspace } : {}),
    ...(req?.q ? { q: String(req.q) } : {}),
    ...(req?.type ? { type: String(req.type) } : {}),
    ...(req?.sort ? { sort: String(req.sort) } : {}),
    ...(req?.cursor ? { cursor: String(req.cursor) } : {}),
    limit: typeof req?.limit === 'number' && req.limit > 0 ? Math.min(req.limit, ARTIFACT_LIST_PAGE_MAX) : ARTIFACT_LIST_PAGE_MAX,
  }
}

/** get 的 payload：id 必填，workspace/version 可选（老行为不变，只是去掉空 workspace）。 */
export function artifactGetPayload(req: { workspace?: string; id?: string; version?: number } | undefined): Record<string, unknown> {
  const workspace = String(req?.workspace ?? '').trim()
  const version = typeof req?.version === 'number' && req.version > 0 ? req.version : 0
  return {
    ...(workspace ? { workspace } : {}),
    id: String(req?.id ?? '').trim(),
    ...(version ? { version } : {}),
  }
}

/**
 * 单条产物（list 的 items[] 与 get 的 artifact）。
 *
 * 没有 id 的条目一律丢（三个用户面靠 id 认同一件产物）；`workspace` 原样搬 ——
 * 它决定管理页上那张「来源」badge，裁掉就恒显示"全局库"。
 */
export function artifactItemOf(v: unknown): ArtifactItemWire | null {
  if (!v || typeof v !== 'object') return null
  const o = v as Record<string, unknown>
  const id = str(o.id)
  if (!id) return null
  const workspace = str(o.workspace)
  return {
    id,
    title: str(o.title),
    entry: str(o.entry),
    type: str(o.type),
    latest: num(o.latest),
    fileCount: num(o.file_count),
    totalBytes: num(o.total_bytes),
    coverVersion: num(o.cover_version),
    coverHash: str(o.cover_hash),
    updatedAt: str(o.updated_at),
    entryMissing: o.entry_missing === true,
    ...(workspace ? { workspace } : {}),
  }
}

export function artifactItemsOf(v: unknown): ArtifactItemWire[] {
  if (!Array.isArray(v)) return []
  return v.map(artifactItemOf).filter((x): x is ArtifactItemWire => x !== null)
}

/** 全局库根的透传（list/get 共用）：只在 bridge 真给了非空字符串时出现。 */
export function artifactRootOf(v: unknown): string {
  return typeof v === 'object' && v !== null ? str((v as Record<string, unknown>).root) : ''
}

export type ArtifactListReplyWire = {
  ok: true
  items: ArtifactItemWire[]
  total: number
  nextCursor?: string
  readonly: boolean
  root?: string
}

/** list 回执：items 逐条映射 + 顶层 root/total/nextCursor/readonly 原样透传。 */
export function artifactListReply(data: Record<string, unknown> | undefined): ArtifactListReplyWire {
  const d = data ?? {}
  const items = artifactItemsOf(d.items)
  const root = artifactRootOf(d)
  return {
    ok: true,
    items,
    total: typeof d.total === 'number' ? d.total : items.length,
    ...(typeof d.next_cursor === 'string' && d.next_cursor ? { nextCursor: d.next_cursor } : {}),
    // 只读 = 工作区不可写（只读挂载 / 另一个实例持锁）。缺省按可写处理：
    // 真写失败有 READONLY 错误码兜底，不会出现「按钮亮着却写不进去还静默」。
    readonly: d.readonly === true,
    ...(root ? { root } : {}),
  }
}
