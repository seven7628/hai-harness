// surface-index.ts —— `~/.go-code/surfaces/` 的**读**侧（PR-14 B）。
//
// 谁写这份目录：bridge（PR-13 的安装器，`desktop/bridge/surfaces.go`）。谁读：
//   · 主进程的 `hai-surface://` 协议（要 enabled 清单 + 扩展名判定）；
//   · `surface:index` IPC → 渲染层的 loader（要知道装了什么、hash 变没变）。
//
// 为什么不给渲染层直接读文件：渲染层没有 fs（预加载只开白名单 IPC），而且「哪些文件
// 可以给字节」这件事必须在主进程判 —— 那是安全边界，不是 UI 便利。
//
// 三处刻意的「不合并」：
//  1. **坏 manifest 不炸整份索引**：一条 error 只影响它自己（其余插件照常加载）。这与
//     bridge 侧「一条坏记录只丢它自己」是同一条纪律（PR-10 health）。
//  2. **不读 panel.js**：hash 已经在 index.json 里（安装时算的 sha256），主进程没有理由
//     为「知道版本变没变」再读一遍 256 KiB。
//  3. **不做校验兜底**：id 不在 `<id>` 目录名之外再拼一次；所有路径拼接只发生在
//     surfaceRoot() 之内（见 surface-protocol.ts 的 realpath 包含判断）。
import * as fs from 'node:fs'
import * as path from 'node:path'
import * as os from 'node:os'

/** 插件 id 的唯一判据（与 bridge 的 surfaceIDPattern 逐字相同）。 */
export const SURFACE_ID_RE = /^[a-z][a-z0-9-]{1,40}$/

/** manifest 缺省入口（与 bridge 的 surfaceDefaultEntry 逐字相同）。 */
export const DEFAULT_SURFACE_ENTRY = 'panel.js'

/** 缺省图标文件名（存在即用；模板 templates/surface/icon.svg 就是它）。 */
export const DEFAULT_SURFACE_ICON = 'icon.svg'

/** index.json 的磁盘协议版本（bridge 侧 surfaceIndexVersion）。不匹配 = 整份当损坏。 */
export const SURFACE_INDEX_VERSION = 1

/**
 * entries[].title 的两种写法（R16b）：`"总览"`（老）或 `{ zh: "总览", en: "Overview" }`。
 *
 * 与渲染层 src/transport/types.ts 的同名类型同构（preload 不能 import 渲染层代码，
 * 渲染层不能 import 主进程模块 —— 两处都得写）。
 */
export type SurfaceEntryTitle = string | { zh?: string; en?: string }

/**
 * manifest.entries[] 的一项（D-2 的入口声明）。
 *
 * 它是**manifest 字段，不是 index 字段**：index.json 的 schema 一个字节都不动，
 * 每次读索引时顺带从 `<id>/surface.json` 取一次（这正是本文件已经为 kind/commands/data
 * 做的事 —— 同一份声明只能有一个来源）。
 */
export interface SurfaceEntryDecl {
  id: string
  /**
   * 入口标题（R16b）：老的单字符串，或 `{ zh, en }`。
   *
   * 索引层**原样**往下传，不在这里选语言：选语言要读宿主当前语言，而索引是主进程按
   * 「磁盘上有什么」算出来的 —— 在这里选等于「切语言要重读一次索引」。选语言在渲染层
   * （surfaces/plugin/entries.ts 的 entryTitleText），它订阅语言变化。
   */
  title: SurfaceEntryTitle
  /** `<id>` 目录内的相对路径（缺省 = 没有图标，渲染层用 kind 图标） */
  icon?: string
  /** 菜单里的排序权重（缺省 100；升序） */
  order?: number
  /**
   * URL 型插件的页面路径（相对 `manifest.web.url`）：`/`、`/admin`、`#/admin`。
   * ESM 面板不读它（安装器也会拒）；这里只做形状防御，真正的路径纪律在 bridge。
   */
  path?: string
}

/** manifest.web.start：宿主替插件拉起前端服务的受控声明（2026-11）。 */
export interface SurfaceWebStartDecl {
  command: string
  args?: string[]
  /** 相对插件目录或绝对路径；缺省 = 插件目录 */
  cwd?: string
  env?: Record<string, string>
  /** 相对 web.url 的探活路径；缺省 = `/` */
  health?: string
  /** spawn 到就绪的上限；缺省 = 20000 */
  timeoutMs?: number
}

/** manifest.tools[]：插件声明的工具（只取「叫什么、是不是全局」，input schema 不进索引）。 */
export interface SurfaceToolDecl {
  name: string
  /** "plugin"（缺省）= 只在插件自己的虚拟 Project 会话；"global" = 注册进所有会话。 */
  scope: 'plugin' | 'global'
}

/** manifest.web：URL 型插件的根地址（2026-11）。 */
export interface SurfaceWebDecl {
  url: string
  /** 可选：宿主自动启动的服务（MCP server 同一心智：配置命令，连上去） */
  start?: SurfaceWebStartDecl
  /** 允许申请的浏览器权限（目前只支持 media） */
  permissions?: string[]
}

export interface SurfaceIndexItem {
  id: string
  version: string
  /** 内容修订（copy=全部常规文件 / dev=受追踪文件；bridge 安装时算的） */
  hash: string
  enabled: boolean
  /** manifest 声明的 kind（必须等于 `plugin:<id>`，loader 校验；坏 manifest 时缺省） */
  kind?: string
  /**
   * manifest.name 的显示名（zh → en → 任意一个非空）。只在**零入口**时被用到：
   * 那时宿主合成一个默认入口，标题取它（再退到 id，见渲染层 surfaces/plugin/entries.ts）。
   */
  name?: string
  /** manifest.entries[]（声明顺序原样保留；排序是渲染层的事，见 order） */
  entries: SurfaceEntryDecl[]
  /** manifest.commands：插件声明要调的宿主命令（白名单的一半） */
  commands: string[]
  /** manifest.data：插件声明要订阅的事件 type（host.onEvent 的闸门；本地 op 走 uiBus） */
  data: string[]
  /** manifest.entry：`<id>` 目录内的相对路径（缺省 panel.js；PR-13 允许改名，如 dist/panel.js） */
  entry: string
  /** manifest.icon：`<id>` 目录内的相对路径（如 icon.svg）；缺省 = 没有图标 */
  icon?: string
  /**
   * manifest.web：URL 型插件（没有 panel.js，宿主用原生视图打开 web.url + entries[].path）。
   * 缺省 = ESM 面板，loader 走 import(panel.js) 那条老路。
   */
  web?: SurfaceWebDecl
  /**
   * manifest.tools[]（只留名字与 scope）。
   *
   * 用途是 `/` 菜单的「插件工具」分组与「N 个工具」计数 —— 模型面的 schema 仍由
   * bridge 从 manifest 现读，索引这里**不复制** input（复制一份就会有两份真相）。
   */
  tools?: SurfaceToolDecl[]
  /** 这份 manifest 读不出来时的原因（loader 跳过它、ui_inspect 里能看到） */
  error?: string
}

export interface SurfaceIndex {
  version: number
  items: SurfaceIndexItem[]
}

let rootOverride = ''

/** configureSurfaceRoot 主进程在 ready 后调一次（`<cfgDir>/surfaces`，与 bridge 的 HOME 对齐）。 */
export function configureSurfaceRoot(dir: string): void {
  rootOverride = dir
}

/** surfaceRoot 生产根目录：`~/.go-code/surfaces`（多实例模式下由 configureSurfaceRoot 覆盖）。 */
export function surfaceRoot(): string {
  return rootOverride || path.join(os.homedir(), '.go-code', 'surfaces')
}

function str(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

function strList(v: unknown): string[] {
  if (!Array.isArray(v)) return []
  return v.filter((x): x is string => typeof x === 'string' && x.trim() !== '').map((x) => x.trim())
}

/**
 * relInDir 只接受**目录内相对路径**：绝对路径 / 上跳 / 反斜杠一律不收。
 *
 * 协议侧（surface-protocol.ts）同样会拒；这里先挡一次是为了让索引里的字段本身是可信的
 * （渲染层拿到 entry/icon 后会直接拼 `hai-surface://<id>/<rel>`，不信任就等于每次拼都判一遍）。
 * 从 readSurfaceIndex 的循环里提到模块级是 R16 的事：entries[].icon 也要走同一条口径。
 */
function relInDir(v: unknown): string {
  const rel = str(v).trim()
  if (!rel || path.isAbsolute(rel) || rel.includes('\\') || rel.split('/').includes('..')) return ''
  return rel
}

/**
 * manifest.entries[] 的**防御性**解析（守方是渲染层）：bridge 在安装期已经校验过形状
 * （≤20 / id 合法且唯一 / title 非空且每种语言 ≤64 / icon 在目录内），但 `~/.go-code/surfaces/` 是
 * 用户自己的目录 —— 手改一份 surface.json 不该让整份索引读不出来（与「坏 manifest 不炸
 * 整份索引」同一条纪律，见文件头第 1 条）。
 *
 * 处置是**丢这一项**，不是丢整个插件：一条坏 entry 只少一个入口，插件本身照常加载
 * （零入口时宿主会给默认入口 —— D-2 的硬约束兜住了「一个都不剩」）。
 */
const MAX_ENTRIES = 20
const MAX_ENTRY_TITLE = 64

/**
 * entries[].title 的两种写法都收（R16b），形状不对就返回 null（= 丢这一项）。
 *
 * 长度按 **rune** 截断（`[...s]` 而不是 s.slice）：bridge 装的是「每个语言 ≤64 个字符」，
 * 这里若按 UTF-16 码元截，一个 emoji/多字节字符会被劈成两半（渲染出替换符）。
 * 语言只认 zh/en，与 bridge 的校验同一套（多出来的键在安装期就被判成「一个非空都没有」）。
 */
function parseEntryTitle(v: unknown): SurfaceEntryTitle | null {
  const clamp = (x: unknown): string => [...str(x).trim()].slice(0, MAX_ENTRY_TITLE).join('')
  if (typeof v === 'string') {
    const s = clamp(v)
    return s ? s : null
  }
  if (!v || typeof v !== 'object' || Array.isArray(v)) return null
  const m = v as Record<string, unknown>
  const out: { zh?: string; en?: string } = {}
  const zh = clamp(m.zh)
  const en = clamp(m.en)
  if (zh) out.zh = zh
  if (en) out.en = en
  return out.zh || out.en ? out : null
}

/** manifest.web.start 的防御性解析：形状/数值不对 → 整个 web 视为坏（不赌一半能跑）。 */
function parseWebStart(v: unknown): SurfaceWebStartDecl | undefined {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return undefined
  const m = v as Record<string, unknown>
  const command = str(m.command).trim()
  if (!command || /[\0\r\n]/.test(command) || [...command].length > 512) return undefined
  const argsRaw = Array.isArray(m.args) ? m.args : []
  if (argsRaw.length > 32) return undefined
  const args: string[] = []
  for (const a of argsRaw) {
    const x = str(a)
    if (/[\0\r\n]/.test(x) || [...x].length > 2048) return undefined
    args.push(x)
  }
  const cwd = str(m.cwd).trim()
  if (cwd && (/[\0\r\n]/.test(cwd) || [...cwd].length > 4096)) return undefined
  if (cwd && !path.isAbsolute(cwd) && cwd.replace(/\\/g, '/').split('/').includes('..')) return undefined
  const envRaw = m.env && typeof m.env === 'object' && !Array.isArray(m.env) ? (m.env as Record<string, unknown>) : {}
  const env: Record<string, string> = {}
  let envCount = 0
  for (const [k, val] of Object.entries(envRaw)) {
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(k)) return undefined
    const sval = str(val)
    if (sval.includes('\0') || sval.length > 4096) return undefined
    if (++envCount > 32) return undefined
    env[k] = sval
  }
  const health = str(m.health).trim()
  if (health) {
    if (/[\\\0\r\n\t]/.test(health)) return undefined
    if (health.startsWith('//')) return undefined
    try {
      const u = new URL(health)
      if (u.protocol || u.host || u.username || u.password) return undefined
    } catch {
      /* 相对路径（含 ?/#）合法 */
    }
    if (health.split('/').includes('..')) return undefined
  }
  const timeoutRaw = typeof m.timeout_ms === 'number' ? m.timeout_ms : 0
  if (!Number.isFinite(timeoutRaw) || (timeoutRaw !== 0 && (timeoutRaw < 1000 || timeoutRaw > 60000))) return undefined
  return {
    command,
    ...(args.length ? { args } : {}),
    ...(cwd ? { cwd } : {}),
    ...(Object.keys(env).length ? { env } : {}),
    ...(health ? { health } : {}),
    ...(timeoutRaw ? { timeoutMs: timeoutRaw } : {}),
  }
}

/** manifest.web 的防御性解析：只认 http/https 根地址（query/fragment/userinfo 一律拒）。 */
function parseWeb(v: unknown): SurfaceWebDecl | undefined {
  if (!v || typeof v !== 'object' || Array.isArray(v)) return undefined
  const raw = str((v as Record<string, unknown>).url).trim()
  if (!raw || /\s/.test(raw)) return undefined
  try {
    const u = new URL(raw)
    if ((u.protocol !== 'http:' && u.protocol !== 'https:') || !u.host) return undefined
    if (u.username || u.password || u.search || u.hash) return undefined
    const perms = strList((v as Record<string, unknown>).permissions).filter((p) => p === 'media')
    // tool_api：宿主直连插件服务执行全局工具的路径（只收单斜杠相对路径，与 bridge 同口径）。
    const apiRaw = str((v as Record<string, unknown>).tool_api).trim()
    const toolApi = /^\/(?!\/)/.test(apiRaw) && !/[\s?#]/.test(apiRaw) ? apiRaw : ''
    const startRaw = (v as Record<string, unknown>).start
    const start = startRaw === undefined ? undefined : parseWebStart(startRaw)
    if (startRaw !== undefined && !start) return undefined
    return { url: raw, ...(start ? { start } : {}), ...(perms.length ? { permissions: perms } : {}), ...(toolApi ? { tool_api: toolApi } : {}) }
  } catch {
    return undefined
  }
}

/** entries[].path 的防御性解析：只收相对路径（不许 scheme/host/上跳/反斜杠）。 */
function parseAppPath(v: unknown): string | undefined {
  const p = str(v).trim()
  if (!p || /[\\\0]/.test(p)) return undefined
  try {
    const u = new URL(p)
    if (u.protocol || u.host) return undefined
  } catch {
    // 相对路径不是绝对 URL：new URL 会抛，这正是合法情况
  }
  if (p.split('/').includes('..')) return undefined
  if (p.startsWith('//')) return undefined
  return p
}

function parseEntries(v: unknown): SurfaceEntryDecl[] {
  if (!Array.isArray(v)) return []
  const out: SurfaceEntryDecl[] = []
  const seen = new Set<string>()
  for (const raw of v) {
    if (out.length >= MAX_ENTRIES) break
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) continue
    const m = raw as Record<string, unknown>
    const id = str(m.id).trim()
    if (!SURFACE_ID_RE.test(id) || seen.has(id)) continue
    const title = parseEntryTitle(m.title)
    if (!title) continue
    seen.add(id)
    const decl: SurfaceEntryDecl = { id, title }
    const icon = relInDir(m.icon)
    if (icon) decl.icon = icon
    if (typeof m.order === 'number' && Number.isFinite(m.order)) decl.order = m.order
    const appPath = parseAppPath(m.path)
    if (appPath) decl.path = appPath
    else if (m.path !== undefined && str(m.path).trim() !== '') continue // 坏 path = 丢这一项
    out.push(decl)
  }
  return out
}

/** manifest.tools 的防御性解析：名字必须与 bridge 的 surfaceToolNamePattern 同形。 */
const SURFACE_TOOL_NAME_RE = /^[a-z][a-z0-9_]{0,40}$/

function parseTools(v: unknown): SurfaceToolDecl[] {
  if (!Array.isArray(v)) return []
  const out: SurfaceToolDecl[] = []
  const seen = new Set<string>()
  for (const raw of v) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) continue
    const m = raw as Record<string, unknown>
    const name = str(m.name).trim()
    if (!SURFACE_TOOL_NAME_RE.test(name) || name.includes('__') || seen.has(name)) continue
    seen.add(name)
    out.push({ name, scope: str(m.scope).trim().toLowerCase() === 'global' ? 'global' : 'plugin' })
  }
  return out
}

/** manifest.name 的显示名：zh → en → 任意一个非空（兜底顺序与 i18n 的主语言一致）。 */
function displayName(v: unknown): string {
  if (typeof v === 'string') return v.trim()
  if (!v || typeof v !== 'object' || Array.isArray(v)) return ''
  const m = v as Record<string, unknown>
  for (const k of ['zh', 'en']) {
    const s = str(m[k]).trim()
    if (s) return s
  }
  for (const k of Object.keys(m)) {
    const s = str(m[k]).trim()
    if (s) return s
  }
  return ''
}

/**
 * readSurfaceIndex 读 index.json + 每个 `<id>/surface.json`。
 *
 * 空态是 `{version:1, items:[]}`（不是 null）：IPC 的消费者按 `.items` 直接迭代，
 * 「目录还不存在」是最常被走到的分支（新用户一次都没装过插件）。
 * 整份 index.json 坏/版本不符 → 同样回空列表：宁可「一个插件都没有」，也不要
 * 让主进程因为磁盘上的一份 JSON 抛异常（那会把协议与 IPC 一起带黑）。
 */
export function readSurfaceIndex(root: string = surfaceRoot()): SurfaceIndex {
  const empty: SurfaceIndex = { version: SURFACE_INDEX_VERSION, items: [] }
  let raw: string
  try {
    raw = fs.readFileSync(path.join(root, 'index.json'), 'utf8')
  } catch {
    return empty
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return empty
  }
  const idx = parsed as { version?: unknown; items?: unknown }
  if (typeof idx?.version !== 'number' || idx.version !== SURFACE_INDEX_VERSION) return empty
  if (!Array.isArray(idx.items)) return empty

  const items: SurfaceIndexItem[] = []
  for (const rawItem of idx.items) {
    if (!rawItem || typeof rawItem !== 'object') continue
    const it = rawItem as Record<string, unknown>
    const id = str(it.id)
    if (!SURFACE_ID_RE.test(id)) continue // 目录名不合法 → 整条跳过（绝不用它拼路径）
    const item: SurfaceIndexItem = {
      id,
      version: str(it.version),
      hash: str(it.hash),
      enabled: it.enabled === true,
      commands: [],
      data: [],
      entry: DEFAULT_SURFACE_ENTRY,
      entries: [],
    }
    // manifest 是**声明**的来源（kind / commands / data / icon）。它坏掉不该让这条
    // 从清单里消失（用户还看得见「装了什么、为什么不能用」），所以带上 error 照发。
    try {
      const mfRaw = fs.readFileSync(path.join(root, id, 'surface.json'), 'utf8')
      const mf = JSON.parse(mfRaw) as Record<string, unknown>
      item.kind = str(mf.kind)
      item.commands = strList(mf.commands)
      item.data = strList(mf.data)
      // entries / name 是 R16 的入口声明（D-2）：**只读 manifest，不改 index.json 的 schema** ——
      // 入口是「插件声明了什么」，不是「store 记了什么」。
      item.entries = parseEntries(mf.entries)
      const tools = parseTools(mf.tools)
      if (tools.length > 0) item.tools = tools
      const name = displayName(mf.name)
      if (name) item.name = name
      const web = parseWeb(mf.web)
      if (mf.web !== undefined && !web) item.error = 'manifest.web 非法（url 只允许 http/https 根；start/health/cwd/env 形状需合法）'
      else if (web) item.web = web
      // URL 型插件没有 panel.js：entry 保持缺省值只是给诊断看，loader 不会 import 它。
      item.entry = relInDir(mf.entry) || DEFAULT_SURFACE_ENTRY
      // 图标：manifest 显式声明的优先；没声明但目录里**有** icon.svg 就用它
      //（01-design §5.6 的模板本来就带这个文件名 —— 让「拷模板」自动有图标）。
      const declaredIcon = relInDir(mf.icon)
      if (declaredIcon) item.icon = declaredIcon
      else if (fs.existsSync(path.join(root, id, DEFAULT_SURFACE_ICON))) item.icon = DEFAULT_SURFACE_ICON
      if (!SURFACE_ID_RE.test(str(mf.id)) || str(mf.id) !== id) {
        item.error = `surface.json 的 id 与目录名不一致（${str(mf.id) || '空'} ≠ ${id}）`
      } else if (!item.kind) {
        item.error = 'surface.json 缺少 kind'
      }
    } catch (e) {
      item.error = `surface.json 读不出来：${e instanceof Error ? e.message : String(e)}`
    }
    items.push(item)
  }
  return { version: SURFACE_INDEX_VERSION, items }
}
