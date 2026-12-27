// Live widget 身份：`<meta name="hai-id">`（显式，修复重发时复用）+ 内容寻址派生
// （`hw-<8hex>`，与 `deriveWidgetId` 同一条纪律；见 86-live-widget-v2-plan.md §2.4）。
import { deriveLiveWidgetId } from '../../lib/widgetSpec'
import { LIVE_ID_RE } from './protocol'

function decodeEntities(s: string): string {
  return s
    .replace(/&amp;/g, '&')
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
}

const META_ID_RE = /<meta\b[^>]*\bname\s*=\s*(?:"hai-id"|'hai-id'|hai-id)[^>]*>/i
const CONTENT_RE = /\bcontent\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))/i
const TITLE_RE = /<title[^>]*>([\s\S]*?)<\/title>/i

/** 解析 html 里的显式 id 与 title（纯字符串；不依赖 DOM，可单测）。 */
export function liveWidgetMeta(code: string): { id?: string; title?: string } {
  const src = typeof code === 'string' ? code : ''
  let id: string | undefined
  const m = META_ID_RE.exec(src)
  if (m) {
    const c = CONTENT_RE.exec(m[0])
    const raw = (c?.[1] ?? c?.[2] ?? c?.[3] ?? '').trim()
    if (LIVE_ID_RE.test(raw)) id = raw
  }
  let title: string | undefined
  const tm = TITLE_RE.exec(src)
  if (tm) {
    const t = decodeEntities(tm[1]).replace(/\s+/g, ' ').trim().slice(0, 80)
    if (t) title = t
  }
  return { ...(id ? { id } : {}), ...(title ? { title } : {}) }
}

/** 实例 id：显式 meta 优先，否则由 (blockId, 围栏内容) 内容寻址派生。 */
export function resolveLiveWidgetId(blockId: string | undefined, code: string): string {
  return liveWidgetMeta(code).id ?? deriveLiveWidgetId(blockId ?? '', code)
}
