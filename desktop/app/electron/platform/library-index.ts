// library-index.ts — 原生产物页（P0-11）的数据源：扫 `<home>/artifacts/*.json` 得到库列表。
//
// 为什么单独成模块：产物页「空着 / 少了几件 / 版本号不对」这三类 bug 的现场全在文件系统上 ——
// 记录坏不坏、root 还在不在、root 是不是逃出 home 的符号链接、history 到第几版、类型入口是哪个。
// 放进 main.ts 就只能起 Electron 做 e2e 才测得到；拆成**纯 Node**（不 import electron）后
// node:test 能直接造 fixture 盯住每一条（见 library-index-test.ts）。
//
// 数据源（docs/ARTIFACT_PLATFORM_V3_2026-11-26.md §7.1 / P0_IMPL §10）：
//   <home>/artifacts/<id>.json                             ArtifactRecord（id/type/root/title/project/owner/时间戳）
//   <home>/thumbnails/<id>.jpg                             封面字节（这里**不读**，只拼 hai-thumb:// URL，§7.6）
//   <home>/thumbnails/<id>.json                            {v}：封面的内容戳（缓存键；缺失退回记录时间戳）
//   <root>/.artifact.json                                  marker：type/id/release（可能没有 title）
//   <root>/history/index.json                              { next } → 版本号 = max(1, next-1)
//   <runtimeDir>/vendor/artifact-types/<type>/artifact-type.json  detect[0] → 入口
//
// 四条容易回退的约定：
//   ① **只读**：不建目录、不写记录、不碰产物目录、不跟随 root 内的符号链接读文件。home 是
//      daemon 的地盘（§2.3 数据所有权），Electron 只读。
//   ② **跳过要计数**（`LibraryScan.skipped`）：坏记录静默消失 = 用户以为产物没了。P0 界面不显示
//      计数，但字段必须在，否则这条信息链在 IPC 层就断了。
//   ③ `root` 必须在 `home` 下（realpath 判，防符号链接逃逸）。注意 **home 同时是 records 根和
//      （推荐配置下的）产物根** —— 用 OA 旧默认（产物在 `~/OpenArtifact`、home 是
//      `~/.agents/open-artifact`）会让每一条都判成逃逸、整页空着且不报错（见 §7.1「推荐把新
//      产物统一到 ~/.agents/artifacts」）。
//   ④ 不递归、不 stat 文件树：1k 条记录首屏 ≤250ms 靠的就是「每条 4~5 个 syscall + 类型
//      manifest 按 type 缓存」。文件数/大小是 P1 的异步任务（§7.1 第 6 条）。

import * as fs from 'node:fs'
import * as path from 'node:path'

/** records 目录名：`<home>/artifacts`（扁平，一条记录一个 `<id>.json`）。 */
const ARTIFACTS_DIR = 'artifacts'
/** 封面目录名：`<home>/thumbnails/<id>.jpg`。这里只用它决定 watcher 挂哪个目录。 */
const THUMBS_DIR = 'thumbnails'
/** 类型包目录名：`<runtimeDir>/vendor/artifact-types/<type>/artifact-type.json`。 */
const TYPES_DIR = 'vendor/artifact-types'
/** `page` 类型没有编辑器也没有 `detect`，入口固定 `index.html`（§7.1 第 4 条）。 */
const PAGE_TYPE = 'page'
const PAGE_ENTRY = 'index.html'
/** 封面协议名（§7.6）：`hai-thumb://thumb/<id>?v=<contentAt>`，v 变即新缓存键。 */
const THUMB_SCHEME = 'hai-thumb'
/** 产物身份串：深链 / 标签 / Board 节点共用（§7.1）。 */
const ITEM_KEY_PREFIX = 'open-artifact://artifact/'

/** 300ms debounce：daemon 写一条记录会连带 touch 一堆文件，逐事件重扫会把 CPU 打满（§10.4）。 */
export const LIBRARY_WATCH_DEBOUNCE_MS = 300

/**
 * 扫描并发上限：1k 条记录串行约 5 个 syscall/条，16 路并发足够快，又不会把 fd 打爆（EMFILE）。
 * 结果按输入下标的顺序回填，所以 items/skipped 的次序仍是目录序，可复现。
 */
const SCAN_CONCURRENCY = 16

// ─────────────────────────────── 类型 ───────────────────────────────

export interface LibraryOwner {
  /** owner session id：这件产物属于哪个会话。 */
  session: string
  /**
   * 是否「活」着。扫描只读磁盘，恒 false —— liveness 来自 session registry（P0-07），
   * 由 IPC 层回填；在这里猜一个 true 只会让 UI 显示一个假的绿点。
   */
  live: boolean
}

/** 库列表里的一张卡片。字段口径对齐 P0_IMPL §10.1（files/bytes/trashed 是 P1）。 */
export interface LibraryItem {
  id: string
  /** `open-artifact://artifact/<id>`：跨标签/Board 节点的稳定身份。 */
  key: string
  title: string
  type: string
  /** 人看的类型名（marker/manifest 的 title，缺了退回 type 本身 —— 不写类型枚举，见 §14 评审点）。 */
  typeTitle: string
  /** 来源项目（会话的工作区）；没有项目时 null。 */
  project: string | null
  /** 产物目录绝对路径（record 原样，未经 realpath 改写）。 */
  root: string
  /** 记录里的更新时间（ISO 串；缺 updatedAt 时退回 createdAt；都没有是空串）。 */
  updatedAt: string
  /** 内容时间戳：封面缓存键（`?v=`）用它，没有则 null。 */
  contentAt: string | null
  /** `max(1, history/index.json.next - 1)`；目录丢失时恒 1。 */
  version: number
  /** 类型 manifest 的 `detect[0]`（`page` → `index.html`）；解析不出来是 null。 */
  entry: string | null
  /** `hai-thumb://thumb/<id>?v=<contentAt||updatedAt>`；目录丢失时 null（卡片走 CSS 占位）。 */
  coverUrl: string | null
  /** root 不存在（或不是目录、或读不了）→ 卡片仍然展示，给「定位/删除记录」用。 */
  folderMissing: boolean
  owner: LibraryOwner | null
}

/** 一条记录为什么没进列表。P0 只落到 `skipped`，不弹窗。 */
export type LibrarySkipReason = 'bad-json' | 'missing-field' | 'outside-home' | 'unreadable'

export interface LibrarySkip {
  /** records 目录下的文件名（`<id>.json`），不是绝对路径。 */
  file: string
  reason: LibrarySkipReason
}

/** `<home>/artifacts` 的状态：区分「还没建库」和「读不了」，别都显示成"暂无产物"。 */
export type RecordsDirState = 'ok' | 'missing' | 'unreadable'

export interface LibraryScan {
  items: LibraryItem[]
  /** 被跳过的记录（坏 JSON / 缺字段 / root 逃出 home）。**不许静默丢点**，所以单独回。 */
  skipped: LibrarySkip[]
  recordsDir: RecordsDirState
}

/** 归一化后的 ArtifactRecord：只留扫描要用的字段，缺字段的已在 parse 阶段被杀掉。 */
export interface LibraryRecord {
  id: string
  type: string
  /** 绝对路径（相对路径会让 realpath 校验形同虚设，parse 阶段直接拒）。 */
  root: string
  title: string
  project: string | null
  createdAt: string
  updatedAt: string
  contentAt: string | null
  /** owner 归一化成 session id（原始 owner 可能是 `{session}` 或裸字符串）。 */
  ownerSession: string | null
}

export type LibraryParseFailure = Extract<LibrarySkipReason, 'bad-json' | 'missing-field'>

export type LibraryParseResult =
  | { ok: true; record: LibraryRecord }
  | { ok: false; reason: LibraryParseFailure }

// ─────────────────────────────── 小工具（纯） ───────────────────────────────

function asObject(value: unknown): Record<string, unknown> | null {
  return value && typeof value === 'object' && !Array.isArray(value) ? (value as Record<string, unknown>) : null
}

function strOf(value: unknown): string {
  return typeof value === 'string' ? value.trim() : ''
}

/** 去掉尾部分隔符（`/Users/me/` → `/Users/me`），`/` 自己保持不变。 */
function stripTrailingSep(p: string): string {
  let out = p
  while (out.length > 1 && (out.endsWith('/') || out.endsWith(path.sep))) out = out.slice(0, -1)
  return out
}

/** 类型名要进路径（`vendor/artifact-types/<type>/…`）：只收字母数字下划线短横，挡住 `../` 逃逸。 */
function safeType(type: string): boolean {
  return /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/.test(type)
}

/**
 * 入口归一化：`./index.html` → `index.html`；含 `..` 段或绝对路径直接拒
 * （入口会被拼进视图 URL，`../../etc/passwd` 这种 manifest 不能被信）。
 */
function normalizeEntry(value: unknown): string | null {
  if (typeof value !== 'string') return null
  let out = value.trim().replace(/\\/g, '/')
  while (out.startsWith('./')) out = out.slice(2)
  out = out.trim().replace(/^\/+/, '')
  if (!out) return null
  if (out.split('/').some((seg) => seg === '' || seg === '.' || seg === '..')) return null
  return out
}

function ownerSessionOf(owner: unknown): string | null {
  if (typeof owner === 'string') return strOf(owner) || null
  const o = asObject(owner)
  return o ? strOf(o.session) || null : null
}

// ─────────────────────────────── 纯函数（可测面） ───────────────────────────────

/**
 * 记录 → 归一化结果，或「为什么不能用」。
 *
 * 缺 id/root/type 一律 `missing-field`：这三样缺任何一个，卡片就没法打开（id 是身份、root 是
 * 内容、type 决定入口），留着只会变成一张点了没反应的卡片。
 */
export function parseRecord(raw: unknown): LibraryParseResult {
  if (typeof raw !== 'string') return { ok: false, reason: 'bad-json' }
  let parsed: unknown
  try {
    // 自家写的记录一般没 BOM，但 Windows 上手改过的记录会带；带 BOM 的 JSON.parse 直接抛。
    parsed = JSON.parse(raw.charCodeAt(0) === 0xfeff ? raw.slice(1) : raw)
  } catch {
    return { ok: false, reason: 'bad-json' }
  }
  const record = recordOf(parsed)
  return record ? { ok: true, record } : { ok: false, reason: 'missing-field' }
}

/** 已解析对象 → 归一化记录（`parseRecord` 的字段校验那半，单独导出方便直接测）。 */
export function recordOf(value: unknown): LibraryRecord | null {
  const o = asObject(value)
  if (!o) return null
  const id = strOf(o.id)
  const root = strOf(o.root)
  const type = strOf(o.type)
  if (!id || !root || !type) return null
  // 相对路径会按进程 cwd 解析，realpath 包含判断就成了摆设 —— 记录里只认绝对路径。
  if (!path.isAbsolute(root)) return null
  const createdAt = strOf(o.createdAt) || strOf(o.created_at)
  return {
    id,
    type,
    root,
    title: strOf(o.title),
    project: strOf(o.project) || null,
    createdAt,
    updatedAt: strOf(o.updatedAt) || strOf(o.updated_at) || createdAt,
    contentAt: strOf(o.contentAt) || null,
    ownerSession: ownerSessionOf(o.owner),
  }
}

/**
 * `<root>/history/index.json` 的 `next` → 版本号：`max(1, next - 1)`。
 *
 * `next` 是「下一个要写的版本号」，所以已有版本是 `next-1`；没有 history（刚创建、还没发布
 * 过）就是初始 v1。字符串数字（手改过的 index）也认，NaN/Infinity 退回 1 —— 版本号是要显示
 * 给人看的，出现 `0` 或 `NaN` 比显示 1 更坏。
 */
export function versionOfIndex(index: unknown): number {
  const o = asObject(index)
  if (!o) return 1
  const raw = typeof o.next === 'number' ? o.next : typeof o.next === 'string' ? Number(o.next) : Number.NaN
  if (!Number.isFinite(raw)) return 1
  return Math.max(1, Math.trunc(raw) - 1)
}

/**
 * 类型 manifest → 入口：`detect[0]`；`page` 固定 `index.html`；找不到 → null。
 *
 * 注意这是**唯一**跟类型名有关的分支（`page` 没有编辑器、没有 detect），不是类型枚举：
 * 其它类型一律走 manifest，新增类型不需要改这里（§14 评审点：出现 `switch(type)` 就驳回）。
 */
export function entryOfManifest(type: string, manifest: unknown): string | null {
  if (type === PAGE_TYPE) return PAGE_ENTRY
  const o = asObject(manifest)
  const detect = o?.detect
  if (!Array.isArray(detect) || detect.length === 0) return null
  return normalizeEntry(detect[0])
}

/**
 * 类型显示名：manifest.title/name → marker.title → type 本身。
 *
 * 顺序与 §10.2 的 `marker?.title ?? rec.type` 相反，是因为**字段语义**：这个字段是「类型」
 * 的名字，只有类型 manifest 能权威地声明它；marker.title（若哪天有）是**这件产物**的标题，
 * 拿来当类型徽章会和卡片标题重复。两者都没有时落到 type 本身 —— 宁可显示 `slides`，也不要
 * 空白，更不要在本模块里维护一张类型中文名表（那正是 §14 说的类型枚举）。
 * 记录里本来就没有 typeTitle（`protocol/src/library.ts` 的 ArtifactRecord 只到 type/typeRelease）；
 * 文档里的 marker 也只有 type/id/release，所以对真实数据两者等价。
 */
export function typeTitleOf(type: string, marker: unknown, manifest: unknown): string {
  const m = asObject(manifest)
  const fromManifest = strOf(m?.title) || strOf(m?.name)
  if (fromManifest) return fromManifest
  const fromMarker = strOf(asObject(marker)?.title)
  if (fromMarker) return fromMarker
  return type
}

/**
 * 封面 URL（§7.6）：`hai-thumb://thumb/<id>?v=<contentAt>`。`v` 变即新缓存键，
 * 所以没有时间戳时**不拼空 `?v=`**（那会让所有卡片共用一个缓存键）。
 */
export function thumbUrl(id: string, v: string | null | undefined): string {
  const key = encodeURIComponent(id)
  const stamp = typeof v === 'string' ? v.trim() : ''
  return stamp ? `${THUMB_SCHEME}://thumb/${key}?v=${encodeURIComponent(stamp)}` : `${THUMB_SCHEME}://thumb/${key}`
}

/**
 * root 是否落在 home 里（realpath 之后判，符号链接逃逸就卡在这）。
 *
 * `home` 必须是 **realpath 过的规范路径**：home 本身是符号链接时（`~/.agents` → 外挂盘），
 * 不规范化会把所有正常产物判成逃逸。`home` 自身也算命中（record 指到库根不危险，且 §10.3
 * 的判定就是「等于 home 或在其下」）。
 */
export function safeRoot(real: unknown, home: unknown): boolean {
  const r = typeof real === 'string' ? real.trim() : ''
  const h = typeof home === 'string' ? home.trim() : ''
  if (!r || !h) return false
  if (!path.isAbsolute(r) || !path.isAbsolute(h)) return false
  const hn = stripTrailingSep(h)
  if (r === hn) return true
  return r.startsWith(hn.endsWith(path.sep) ? hn : hn + path.sep)
}

// ─────────────────────────────── 扫描 ───────────────────────────────

/**
 * 封面的内容戳：daemon 在 `<home>/thumbnails/<id>.json` 里记 `{v, at}`（上传时写），
 * 用它做 `hai-thumb://…?v=` 的缓存键 —— 封面重截了 v 就变，`immutable` 才安全。
 * 老产物/没截过封面时退回记录自己的时间戳（与 P0 原来的口径一致）。
 */
async function thumbStampOf(home: string, id: string): Promise<string> {
  const side = await readJsonFile(path.join(home, THUMBS_DIR, `${id}.json`))
  return strOf(asObject(side)?.v)
}

async function readJsonFile(file: string): Promise<unknown> {
  try {
    const raw = await fs.promises.readFile(file, 'utf8')
    return JSON.parse(raw.charCodeAt(0) === 0xfeff ? raw.slice(1) : raw) as unknown
  } catch {
    // 不存在 / 坏 JSON / 无权限：对调用方都是「没有这个信息」，不是异常。
    return null
  }
}

/** 有限并发的 map：结果按输入下标回填（保持目录序，诊断输出可复现）。 */
async function mapPool<T, R>(items: readonly T[], limit: number, fn: (item: T) => Promise<R>): Promise<R[]> {
  const out = new Array<R>(items.length)
  let next = 0
  const worker = async (): Promise<void> => {
    for (;;) {
      const i = next++
      if (i >= items.length) return
      out[i] = await fn(items[i])
    }
  }
  const n = Math.max(1, Math.min(limit, items.length))
  await Promise.all(Array.from({ length: n }, worker))
  return out
}

type Scanned = { file: string; item: LibraryItem } | { file: string; reason: LibrarySkipReason }

/**
 * 全量扫描（含诊断）。IPC/UI 用 `scanLibrary`，想知道「为什么少了几张卡」用这个。
 */
export interface ScanLibraryOptions {
  /** 产物根允许的基目录（默认 = OA home）。主进程传 user home：产物默认在 ~/OpenArtifact 或 ~/.agents/artifacts。 */
  rootsBase?: string
}

export async function scanLibraryDetailed(home: string, runtimeDir: string, opts: ScanLibraryOptions = {}): Promise<LibraryScan> {
  const dir = path.join(home, ARTIFACTS_DIR)
  let entries: fs.Dirent[]
  try {
    entries = await fs.promises.readdir(dir, { withFileTypes: true })
  } catch (err) {
    const code = (err as NodeJS.ErrnoException)?.code
    // 首启时库还没建：这是空库，不是故障。其余（EACCES/ENOTDIR）要让上层知道，别显示"暂无产物"。
    return { items: [], skipped: [], recordsDir: code === 'ENOENT' ? 'missing' : 'unreadable' }
  }

  // home 自己也要 realpath：它是符号链接时（外挂盘上的 .agents），未规范化的前缀匹配会全灭。
  const homeReal = await fs.promises.realpath(home).catch(() => home)
  const rootsBase = opts.rootsBase?.trim() || home
  const rootsReal = await fs.promises.realpath(rootsBase).catch(() => rootsBase)

  // 类型 manifest 按 type 缓存（1k 条记录通常只有 ~8 种类型）：少读 992 次文件，
  // 也是「1k 条 ≤250ms」的主要来源。缓存的是 Promise，并发下也不会重复读。
  const typeCache = new Map<string, Promise<unknown>>()
  const loadTypeManifest = (type: string): Promise<unknown> => {
    let p = typeCache.get(type)
    if (!p) {
      const usable = type === PAGE_TYPE ? false : Boolean(runtimeDir) && safeType(type)
      p = usable ? readJsonFile(path.join(runtimeDir, TYPES_DIR, type, 'artifact-type.json')) : Promise.resolve(null)
      typeCache.set(type, p)
    }
    return p
  }

  const names = entries
    // 只收扁平文件（§7.1：`<home>/artifacts/<id>.json`）；不递归、不碰隐藏文件。
    .filter((e) => !e.isDirectory() && !e.name.startsWith('.') && e.name.endsWith('.json'))
    .map((e) => e.name)

  const scanned = await mapPool(names, SCAN_CONCURRENCY, async (file): Promise<Scanned> => {
    let raw: string
    try {
      raw = await fs.promises.readFile(path.join(dir, file), 'utf8')
    } catch {
      return { file, reason: 'unreadable' }
    }
    const parsed = parseRecord(raw)
    if (!parsed.ok) return { file, reason: parsed.reason }
    const rec = parsed.record

    // root 在不在：stat 跟随符号链接（root 本身是链接时按目标判，再交给 realpath 判归属）。
    let folderMissing = false
    let real = ''
    try {
      const st = await fs.promises.stat(rec.root)
      if (st.isDirectory()) real = await fs.promises.realpath(rec.root)
      else folderMissing = true
    } catch {
      folderMissing = true
    }
    if (!folderMissing && !safeRoot(real, rootsReal)) {
      // 逃出 home（符号链接 / 手工改过的记录）：不展示、不打开。跳过而不是当 folderMissing，
      // 否则用户会看到一张"文件夹丢失"的卡，点开却是个 home 外的目录。
      return { file, reason: 'outside-home' }
    }

    // marker 是磁盘上的类型真相（record 可能是迁移前的旧类型）；读不到就退回 record.type。
    const marker = folderMissing ? null : await readJsonFile(path.join(rec.root, '.artifact.json'))
    const markerType = strOf(asObject(marker)?.type)
    // 注意：`type` 字段仍按 §10.2 用 record 的值（记录是库的索引），只有**入口查表的类型**
    // 跟着 marker 走 —— 两者不一致时以磁盘为准去解析入口，卡片才打得开。
    const manifestType = markerType || rec.type
    const manifest = await loadTypeManifest(manifestType)

    const version = folderMissing
      ? 1
      : versionOfIndex(await readJsonFile(path.join(rec.root, 'history', 'index.json')))
    const thumbStamp = folderMissing ? '' : await thumbStampOf(home, rec.id)

    return {
      file,
      item: {
        id: rec.id,
        key: `${ITEM_KEY_PREFIX}${rec.id}`,
        // 记录里没标题时用目录名（slug）兜底，再不行用 id：卡片上永远有字。
        title: rec.title || path.basename(rec.root) || rec.id,
        type: rec.type,
        // 类型名只在「读到的就是 record 那个类型」时才信 manifest：marker 的类型迁移过时，
        // 拿新类型的显示名配旧类型的徽章是错的一半（入口已按 manifestType 解析，见上）。
        typeTitle: typeTitleOf(rec.type, markerType === rec.type ? marker : null, manifestType === rec.type ? manifest : null),
        project: rec.project,
        root: rec.root,
        updatedAt: rec.updatedAt,
        contentAt: rec.contentAt,
        version,
        entry: entryOfManifest(manifestType, manifest),
        // 目录没了就没有封面可指：给 null，UI 走类型色占位（§7.6「没有封面 → CSS 占位」）。
        coverUrl: folderMissing ? null : thumbUrl(rec.id, thumbStamp || rec.contentAt || rec.updatedAt),
        folderMissing,
        owner: rec.ownerSession ? { session: rec.ownerSession, live: false } : null,
      },
    }
  })

  const items: LibraryItem[] = []
  const skipped: LibrarySkip[] = []
  for (const s of scanned) {
    if ('item' in s) items.push(s.item)
    else skipped.push({ file: s.file, reason: s.reason })
  }

  // 新的在前；同一时间戳按 id 兜底，顺序稳定（否则卡片列表会在两次扫描间自己重排）。
  items.sort((a, b) => b.updatedAt.localeCompare(a.updatedAt) || a.id.localeCompare(b.id))
  // 同 id 只留一张（排序后第一条就是最新的）：`<id>.json` 是惯例，但手工拷进 records 目录的
  // 副本会让 React key 撞车，整列表渲染错乱。
  const seen = new Set<string>()
  const unique = items.filter((it) => (seen.has(it.id) ? false : (seen.add(it.id), true)))

  return { items: unique, skipped, recordsDir: 'ok' }
}

/** 库列表（IPC/UI 的唯一入口）：扫描失败/缺目录都回空数组，不抛。 */
export async function scanLibrary(home: string, runtimeDir: string, opts: ScanLibraryOptions = {}): Promise<LibraryItem[]> {
  return (await scanLibraryDetailed(home, runtimeDir, opts)).items
}

// ─────────────────────────────── watch ───────────────────────────────

/**
 * 盯 `<home>/artifacts` + `<home>/thumbnails`，300ms debounce 后调 `onChange`（无参）。
 *
 * **回调语义是「去重扫」，不是「增量」**，有两次会触发：
 *   ① 订阅后约 300ms 补一次（catch-up，见函数末尾注释）—— FSEvents 会吞掉 attach 窗口里的写入；
 *   ② 之后每次（合并过的）文件事件。
 *
 * 为什么回调无参：重扫要 `runtimeDir`，而 watcher 不该知道运行时布局；主进程那边就是
 * `watchLibrary(home, () => void scanLibrary(home, runtime).then(send))`。
 * 回调抛错会被吞掉 —— 一次 send 失败不能让 watcher 死掉（此后页面就再也不刷新了）。
 *
 * `persistent: false`：不因此拖住进程退出（Electron 主进程和 node:test 都需要这个）。
 */
export function watchLibrary(home: string, onChange: () => void): () => void {
  const artifactsDir = path.join(home, ARTIFACTS_DIR)
  const thumbsDir = path.join(home, THUMBS_DIR)
  const watched = new Map<string, fs.FSWatcher>()
  let timer: ReturnType<typeof setTimeout> | null = null
  let stopped = false

  const drop = (dir: string): void => {
    const w = watched.get(dir)
    if (!w) return
    watched.delete(dir)
    try {
      w.close()
    } catch {
      // 已经关过了
    }
  }

  const ensure = (dir: string): void => {
    if (stopped || watched.has(dir)) return
    try {
      const w = fs.watch(dir, { persistent: false }, () => schedule())
      // 目录被删/被换掉时 watcher 会发 'error'；不接住就是 uncaughtException（主进程直接崩）。
      w.on('error', () => {
        drop(dir)
        retarget()
      })
      watched.set(dir, w)
    } catch {
      // 目录还不存在（首启，daemon 还没建库）—— 交给 home 兜底，见 retarget。
    }
  }

  // 两个真目录还没建出来之前先盯着 home：daemon 首次启动会 mkdir artifacts/ + thumbnails/，
  // 不挂 home 就永远收不到第一个事件 —— 页面一直空着，用户只会以为"没有产物"。
  // 两个真目录都挂上后立刻撤掉 home：产物根通常在 home 下，编辑产物会狂发事件。
  const retarget = (): void => {
    if (stopped) return
    ensure(artifactsDir)
    ensure(thumbsDir)
    if (watched.has(artifactsDir) && watched.has(thumbsDir)) drop(home)
    else ensure(home)
  }

  const fire = (): void => {
    timer = null
    if (stopped) return
    retarget() // 期间目录可能被删/被建：先把 watcher 对齐，再让调用方重扫
    try {
      onChange()
    } catch {
      // 见函数注释：调用方自己的错不让 watcher 死
    }
  }

  const schedule = (): void => {
    if (stopped) return
    if (timer) clearTimeout(timer)
    timer = setTimeout(fire, LIBRARY_WATCH_DEBOUNCE_MS)
    timer.unref?.()
  }

  retarget()
  // 订阅后先补一次（catch-up），这一枪不是多余的：macOS 的 FSEvents 在 watcher 刚挂上的
  // ~100ms 内会**吞掉事件**（本机实测：attach 后同一 tick 写入的记录，3 秒内一次回调都没有；
  // 隔 120ms 再写就 100% 收得到）。不补这一次，首启时 daemon 刚落下的第一件产物就永远不会出现 ——
  // 页面空着、不报错，用户只会以为"没有产物"。
  // 代价是订阅后约 300ms 有一次幂等重扫；所以这个回调的语义是「去重扫」，不是「增量」。
  schedule()

  return () => {
    if (stopped) return
    stopped = true
    if (timer) {
      clearTimeout(timer)
      timer = null
    }
    for (const dir of [...watched.keys()]) drop(dir)
  }
}
