// font-protocol.ts —— `hai-font://<file>`：Live widget iframe 的本地字体字节通道。
//
// 为什么需要它：打包后的渲染进程是 `file://` 文档（electron/main.ts: loadFile(dist/index.html)），
// 而 Live widget 运行在 `sandbox="allow-scripts"`（opaque origin）的 srcdoc iframe 里 ——
// Chromium 以「Not allowed to load local resource」拒绝它加载 file:// 字体（2026-12-27
// e2e:live-widget 实测）。自定义协议 + CORS 放行是唯一不削弱沙箱（不恢复 allow-same-origin）
// 的通道；与 hai-surface / hai-media 同一条纪律：
//   1. 只 GET/HEAD（405 其它）；
//   2. 文件名**白名单**（4 个固定文件）—— 不是任意文件读取通道；
//   3. 只从 `dist/assets` 读（Vite 给文件加 hash 后缀，按前缀匹配）；
//   4. 响应带 `Access-Control-Allow-Origin: *`（字体加载强制 CORS，null origin 也要放行）。
import * as fs from 'node:fs'
import * as path from 'node:path'

export const FONT_SCHEME = 'hai-font'

/** registerSchemesAsPrivileged 的入参（必须 app ready 之前交给 Electron，同 media/surface）。 */
export const FONT_SCHEME_PRIVILEGES = {
  scheme: FONT_SCHEME,
  privileges: { standard: true, secure: true, supportFetchAPI: true, corsEnabled: true },
} as const

/** 白名单：`hai-font://<name>` 的 host 段（tokenBridge.fontAssetUrl 写死这四个）。 */
export const FONT_FILES = [
  'ibm-plex-sans-latin.woff2',
  'ibm-plex-mono-400.woff2',
  'ibm-plex-mono-500.woff2',
  'ibm-plex-mono-600.woff2',
] as const

const FONT_SET: ReadonlySet<string> = new Set(FONT_FILES)

/**
 * 名字 → dist/assets 里的实际文件（纯函数，单测直接调）。
 * Vite 打包后是 `ibm-plex-sans-latin-<hash>.woff2`；dev 构建未打包时是原名 —— 两种都认。
 * 不在白名单 / 不存在 / 不是普通文件 → null（404）。
 */
export function resolveFontFile(name: string, assetsDir: string): string | null {
  const clean = String(name || '').trim().toLowerCase()
  if (!FONT_SET.has(clean)) return null
  const base = clean.replace(/\.woff2$/, '')
  let entries: string[]
  try {
    entries = fs.readdirSync(assetsDir)
  } catch {
    return null
  }
  const hit = entries.find((e) => e === clean) ?? entries.find((e) => e.startsWith(`${base}-`) && e.endsWith('.woff2'))
  if (!hit) return null
  const abs = path.join(assetsDir, hit)
  try {
    if (!fs.statSync(abs).isFile()) return null
  } catch {
    return null
  }
  return abs
}

/** 请求 → 响应描述（纯函数，单测直接调；main 里的 protocol.handle 只做翻译）。 */
export function handleFontRequest(
  req: { method?: string; url?: string },
  assetsDir: string,
): { status: number; headers: Record<string, string>; file?: string } {
  const method = (req.method || 'GET').toUpperCase()
  if (method !== 'GET' && method !== 'HEAD') return { status: 405, headers: { Allow: 'GET, HEAD' } }
  let name: string
  try {
    name = new URL(String(req.url || '')).hostname
  } catch {
    return { status: 400, headers: {} }
  }
  const file = resolveFontFile(name, assetsDir)
  if (!file) return { status: 404, headers: {} }
  return {
    status: 200,
    file,
    headers: {
      'Content-Type': 'font/woff2',
      // 字体加载强制 CORS（srcdoc 的 origin 是 null）：不给这个头，浏览器直接拒。
      'Access-Control-Allow-Origin': '*',
      'Cache-Control': 'public, max-age=31536000, immutable',
    },
  }
}

export function installFontProtocol(assetsDir: string, proto?: { handle: (scheme: string, h: (r: { method: string; url: string }) => Response | Promise<Response>) => void }): void {
  const protocol = proto ?? (require('electron') as typeof import('electron')).protocol
  protocol.handle(FONT_SCHEME, (request) => {
    const r = handleFontRequest({ method: request.method, url: request.url }, assetsDir)
    if (!r.file) return new Response(null, { status: r.status, headers: r.headers })
    let body: Buffer
    try {
      body = fs.readFileSync(r.file)
    } catch {
      return new Response(null, { status: 404 })
    }
    const headers = { ...r.headers, 'Content-Length': String(body.length) }
    return new Response(request.method.toUpperCase() === 'HEAD' ? null : new Uint8Array(body), { status: 200, headers })
  })
}
