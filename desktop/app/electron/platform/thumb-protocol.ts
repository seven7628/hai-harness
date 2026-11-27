// electron/platform/thumb-protocol.ts — `hai-thumb://thumb/<id>`：产物封面的字节通道（§7.6）。
//
// 封面是产物库里唯一的图片流量（每张卡片一张），所以它需要一条**能缓存**、**只读**、
// **认得出内容变化**的通道：
//   · `file://` 在打包后不可用（渲染进程是 http://localhost），也不该给 renderer 一个
//     任意路径读取器；
//   · `data:` URL 要把每张封面塞进 DOM/索引 JSON，1k 条产物 = 几十 MB 字符串；
//   · 所以用自定义协议 + 内容指纹查询串（`?v=<contentAt>`）：URL 变 = 缓存键变，
//     `immutable` 才是安全的（§7.6 的「v 变即新缓存键」）。
//
// 安全边界（与 media-protocol / surface-protocol 同一条纪律，逐条对应）：
//   1. 只 GET/HEAD（405 其它）——这条通道不能变成写通道；
//   2. host 必须恰好是 `thumb`（403 其它），不能借道去别的 host；
//   3. `<id>` 只允许 `[A-Za-z0-9_-]+`，**先解码一次再校验** —— `%2e%2e` 解出 `..` 会被
//      正则拒（正则里没有点、没有斜杠，所以「解一次再匹配」不构成二次解码漏洞）；
//   4. 路径由 `join(home, 'thumbnails', '<id>.jpg')` 拼出，id 无分隔符 ⇒ 结构上无法逃出
//      `thumbnails/`；不接受调用方给路径；
//   5. 必须是普通文件且大小有上限（封面是缩略图；一个 200MB 的"封面"只说明文件不对）；
//   6. 任何读失败都 404，不回显路径、不回显错误信息（否则就是目录探测通道）。
//
// `handleThumbRequest` 是生产入口（协议层只做 Request↔Response 翻译），纯 Node 可测，
// 所以 `thumb-protocol-test.ts` 不需要启动 Electron。
import { readFile, stat } from 'node:fs/promises'
import { join } from 'node:path'

export const THUMB_SCHEME = 'hai-thumb'
/** URL 的 host 段固定为 `thumb`：`hai-thumb://thumb/<id>?v=<contentAt>`。 */
export const THUMB_HOST = 'thumb'
export const THUMB_MIME = 'image/jpeg'
/** 内容指纹在 URL 里 ⇒ 同一个 URL 的字节永不改变，可以 immutable。 */
export const THUMB_CACHE_CONTROL = 'private, max-age=31536000, immutable'
/** 封面是缩略图；超过这个尺寸的文件不是封面（读进主进程内存没有意义）。 */
export const THUMB_MAX_BYTES = 8 * 1024 * 1024

/**
 * `registerSchemesAsPrivileged` 的入参必须在 app ready **之前**交给 Electron，所以它是
 * 一个导出的常量（与 MEDIA_SCHEME_PRIVILEGES / SURFACE_SCHEME_PRIVILEGES 同一时序要求）：
 *   · standard —— 有 host/path（`thumb` 在 host 段），且是独立 origin；
 *   · secure   —— 视作安全上下文（否则混合内容策略会拦掉 `http://localhost` 页面里的图）；
 *   · supportFetchAPI / corsEnabled —— renderer 用 `<img>` 就够，但要让 fetch 探针
 *     （e2e）能读状态码；CORS 头在响应里统一放开。
 */
export const THUMB_SCHEME_PRIVILEGES = {
  scheme: THUMB_SCHEME,
  privileges: { standard: true, secure: true, supportFetchAPI: true, corsEnabled: true },
} as const

const THUMB_ID_RE = /^[A-Za-z0-9_-]+$/

/** artifactId 形状（平台 id）：`art_[A-Za-z0-9_-]+` 也落在这个集合里。 */
export function isThumbId(id: string): boolean {
  return THUMB_ID_RE.test(id)
}

/** 合法 id → `<home>/thumbnails/<id>.jpg`；非法 → null（调用方必须当成 400）。 */
export function thumbFileFor(home: string, id: string): string | null {
  return isThumbId(id) ? join(home, 'thumbnails', `${id}.jpg`) : null
}

export interface ThumbRequestLike {
  method: string
  url: string
}

export interface ThumbResponse {
  status: number
  headers: Record<string, string>
  body?: Uint8Array
}

function plain(status: number, reason: string, extra: Record<string, string> = {}): ThumbResponse {
  return {
    status,
    headers: { 'content-type': 'text/plain; charset=utf-8', 'cache-control': 'no-store', ...extra },
    body: new TextEncoder().encode(reason + '\n'),
  }
}

/**
 * 协议的生产实现。`opts.maxBytes` 只给单测用（避免为了测「大文件被拒」写 8MB 临时文件）。
 */
export async function handleThumbRequest(
  home: string,
  req: ThumbRequestLike,
  opts: { maxBytes?: number } = {},
): Promise<ThumbResponse> {
  const method = String(req?.method ?? 'GET').toUpperCase()
  if (method !== 'GET' && method !== 'HEAD') return plain(405, `method ${method || '(empty)'} not allowed`, { allow: 'GET, HEAD' })

  let u: URL
  try {
    u = new URL(String(req?.url ?? ''))
  } catch {
    return plain(400, 'bad url')
  }
  if (u.protocol !== `${THUMB_SCHEME}:`) return plain(400, 'bad scheme')
  if (u.host !== THUMB_HOST) return plain(403, 'bad host')

  let id: string
  try {
    // 只解一次码：解出来的结果要**直接**过白名单正则（不含 `.` `/` `%`），所以
    // `%2e%2e` → `..` → 400，不存在「解两次才危险」的空档。
    id = decodeURIComponent(u.pathname.replace(/^\/+/, ''))
  } catch {
    return plain(400, 'bad id')
  }
  const file = thumbFileFor(home, id)
  if (!file) return plain(400, 'bad id')

  const maxBytes = opts.maxBytes ?? THUMB_MAX_BYTES
  try {
    const st = await stat(file)
    if (!st.isFile()) return plain(404, 'not found')
    if (st.size > maxBytes) return plain(404, 'not found')
    const headers = {
      'content-type': THUMB_MIME,
      'cache-control': THUMB_CACHE_CONTROL,
      'content-length': String(st.size),
      'access-control-allow-origin': '*',
    }
    if (method === 'HEAD') return { status: 200, headers }
    const bytes = await readFile(file)
    return { status: 200, headers, body: bytes }
  } catch {
    // 不存在 / 没权限 / 读了一半被删：一律 404，不带任何路径信息。
    return plain(404, 'not found')
  }
}

// —— Electron 接线（生产侧只有这几行；纯 Node 单测注入假 protocol） ——

/** `protocol` 只需要 handle（测试注入假实现）。 */
export interface ThumbProtocolLike {
  handle(scheme: string, handler: (request: { method: string; url: string }) => Response | Promise<Response>): void
}

/** `protocol` 只需要 registerSchemesAsPrivileged（测试注入假实现）。 */
export interface ThumbSchemeRegistrar {
  registerSchemesAsPrivileged(schemes: ReadonlyArray<{ scheme: string; privileges: Record<string, boolean> }>): void
}

type ElectronApi = typeof import('electron')

function electron(): ElectronApi {
  return require('electron') as ElectronApi
}

/**
 * 必须在 `app.whenReady()` **之前**调用（Electron 的硬要求：ready 之后再注册 scheme 不生效，
 * 表现是 `<img src="hai-thumb://...">` 一直 404 且控制台只有一句 "Not allowed")。
 */
export function registerSchemesAsPrivileged(proto?: ThumbSchemeRegistrar): void {
  const p = proto ?? (electron().protocol as unknown as ThumbSchemeRegistrar)
  p.registerSchemesAsPrivileged([THUMB_SCHEME_PRIVILEGES])
}

/** ready 之后调用一次：把 `home` 绑到协议上（home 变了要重新装，见 P0-14 的多 home 议题）。 */
export function installThumbProtocol(home: string, proto?: ThumbProtocolLike): void {
  const p = proto ?? (electron().protocol as unknown as ThumbProtocolLike)
  p.handle(THUMB_SCHEME, async (request) => {
    const r = await handleThumbRequest(home, { method: request.method, url: request.url })
    return new Response(r.body ?? null, { status: r.status, headers: r.headers })
  })
}
