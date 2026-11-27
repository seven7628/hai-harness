// electron/platform/thumb-upload.ts — 把视图截图写成 daemon 的产物封面（P0-11 收尾）。
//
// 平台的分工：daemon **不自己生成封面**，它只提供 `artifacts.thumbnail` 的读写口
// （`PUT /api/open-artifact.artifacts.thumbnail?id=&v=`，body 必须是 JPEG，≤4 MB）。
// 也就是说封面必须由「能看见页面的一方」——我们，WebContentsView 的宿主——截出来上传。
// 之前只做了 URL 通道（hai-thumb）没做写入端，于是产物页卡片上是一个碎图。
//
// 这个模块只做 HTTP 那一半（纯 Node、可注入 fetch、单测不启动 Electron）；
// 截图在 artifact-view.ts（captureArtifactView），触发时机在 ipc.ts（页面加载完/重新可见）。
import { isThumbId } from './thumb-protocol'

/** daemon 读 body 的上限是 4 MB（`readBody(req, 4 << 20)`）；超过会被整包拒绝。 */
export const THUMB_UPLOAD_MAX_BYTES = 4 * 1024 * 1024
/** JPEG 的 SOI 标记：daemon 也校验它（`ff d8`），这里先挡一次，省一个往返。 */
const JPEG_SOI = [0xff, 0xd8]

export type ThumbUploadResult = { ok: true; v: string } | { ok: false; code: string; error: string }

export interface ThumbUploadOptions {
  /** daemon 的 origin：`http://127.0.0.1:<port>`（来自 daemon.json）。 */
  baseUrl: string
  /** daemon.json 的 token。 */
  token: string
  id: string
  jpeg: Uint8Array
  /** 内容戳：写进 URL 查询串，同时由 daemon 记进 `<id>.json` 供库页做缓存键。 */
  v?: string
  fetchImpl?: typeof fetch
}

/** `PUT /api/open-artifact.artifacts.thumbnail?id=<id>&v=<stamp>`。 */
export function thumbnailEndpoint(baseUrl: string, id: string, v: string): string {
  const u = new URL('/api/open-artifact.artifacts.thumbnail', baseUrl)
  u.searchParams.set('id', id)
  if (v) u.searchParams.set('v', v)
  return u.toString()
}

function isJpeg(bytes: Uint8Array): boolean {
  return bytes.length >= 4 && bytes[0] === JPEG_SOI[0] && bytes[1] === JPEG_SOI[1]
}

/**
 * 上传一张封面。失败**不抛**（封面是锦上添花，不能让它把打开产物的链路带崩），
 * 全部折成 `{ok:false, code, error}` 供调用方记日志。
 */
export async function uploadArtifactThumbnail(o: ThumbUploadOptions): Promise<ThumbUploadResult> {
  if (!isThumbId(o.id)) return { ok: false, code: 'BAD_ID', error: `invalid artifact id: ${o.id}` }
  if (!isJpeg(o.jpeg)) return { ok: false, code: 'NOT_JPEG', error: 'screenshot is not a JPEG' }
  if (o.jpeg.length > THUMB_UPLOAD_MAX_BYTES) {
    return { ok: false, code: 'TOO_LARGE', error: `thumbnail is ${o.jpeg.length} bytes (max ${THUMB_UPLOAD_MAX_BYTES})` }
  }
  const v = o.v?.trim() || new Date().toISOString()
  const doFetch = o.fetchImpl ?? fetch
  try {
    const res = await doFetch(thumbnailEndpoint(o.baseUrl, o.id, v), {
      method: 'PUT',
      headers: {
        authorization: `Bearer ${o.token}`,
        'content-type': 'image/jpeg',
      },
      body: o.jpeg,
    })
    if (!res.ok) {
      const text = await res.text().catch(() => '')
      return { ok: false, code: `HTTP_${res.status}`, error: text.slice(0, 300) || `HTTP ${res.status}` }
    }
    return { ok: true, v }
  } catch (e) {
    return { ok: false, code: 'NETWORK', error: (e as Error)?.message ?? String(e) }
  }
}
