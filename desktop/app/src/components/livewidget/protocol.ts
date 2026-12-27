// Live widget v2 协议（docs/agentic-ui/86-live-widget-v2-plan.md §5）：
// 宿主 ↔ sandbox iframe（opaque origin）之间 postMessage 的常量、形状与校验。
//
// 纯函数、无 React / 无 DOM 依赖 —— 可被 node 单测直接 import。
// 校验顺序与协议 §5.3 一致：来源（e.source，在调用方做）→ 版本闸 → 形状/上限 → 幂等（调用方）。

export const LIVE_HTML_MAX_BYTES = 256 * 1024
export const LIVE_ACTION_TEXT_MAX = 2000
export const LIVE_ACTION_DATA_MAX = 4096
export const LIVE_STATE_MAX = 16 * 1024
export const LIVE_ERROR_MAX = 500
export const LIVE_DOWNLOAD_MAX = 8 * 1024 * 1024

/** widget 实例 id / 动作 id 形状（与 v1 REPLY_ID_RE 同一字符集）。 */
export const LIVE_ID_RE = /^[A-Za-z0-9_-]{1,64}$/
export const LIVE_ACTION_ID_RE = /^[A-Za-z0-9_-]{1,40}$/

/** `window.hai` 能发的动作闭集（`prompt`/`submit` → 待发送条；其余 → 宿主副作用）。 */
export const LIVE_ACTIONS = ['prompt', 'submit', 'link', 'notify', 'download', 'resize'] as const
export type LiveAction = (typeof LIVE_ACTIONS)[number]

export function utf8Bytes(s: string): number {
  try {
    return new TextEncoder().encode(s).length
  } catch {
    return s.length * 2
  }
}

export function isPlainRecord(v: unknown): v is Record<string, unknown> {
  return Boolean(v) && typeof v === 'object' && !Array.isArray(v)
}

/** widget → 宿主：`__haiact` 信封（§5.2）。 */
export interface HaiActMessage {
  __haiact: 1
  ui_id: string
  id: string
  action: LiveAction
  text?: string
  payload?: unknown
}

/** widget → 宿主：运行时错误上报（§5.5）。 */
export interface HaiErrorMessage {
  __hai: 1
  t: 'error'
  message: string
}

/** widget → 宿主：`hai.setState` 的状态回传（§5.6）。 */
export interface HaiStateMessage {
  __hai: 1
  t: 'state'
  values: Record<string, unknown>
}

/** 宿主侧保存的 widget 状态（会话内、内存态；不建服务端状态库）。 */
export interface LiveWidgetState {
  values: Record<string, unknown>
  answered?: boolean
}

/** store 的 key：会话 + 实例（`\0` 分隔，避免两段拼起来的歧义）。 */
export function liveWidgetStateKey(sessionId: string, uiId: string): string {
  return `${sessionId ?? ''}\u0000${uiId}`
}

export type ActValidation = { ok: true; act: HaiActMessage } | { ok: false; reason: string }

/** 校验 `__haiact`（第 2/3 道闸：版本 + 形状；第 1 道 e.source 在组件里做）。 */
export function validateActInput(raw: unknown, uiId: string): ActValidation {
  if (!isPlainRecord(raw)) return { ok: false, reason: 'not_object' }
  if (raw.__haiact !== 1) return { ok: false, reason: 'bad_version' }
  if (typeof uiId !== 'string' || !uiId || raw.ui_id !== uiId) return { ok: false, reason: 'ui_id_mismatch' }
  const id = raw.id
  if (typeof id !== 'string' || !LIVE_ACTION_ID_RE.test(id)) return { ok: false, reason: 'bad_id' }
  const action = raw.action
  if (typeof action !== 'string' || !(LIVE_ACTIONS as readonly string[]).includes(action)) {
    return { ok: false, reason: 'bad_action' }
  }
  const text = raw.text
  if (text !== undefined && (typeof text !== 'string' || text.length > LIVE_ACTION_TEXT_MAX)) {
    return { ok: false, reason: 'bad_text' }
  }
  const payload = raw.payload
  if (payload !== undefined) {
    if (!isPlainRecord(payload)) return { ok: false, reason: 'bad_payload' }
    try {
      if (utf8Bytes(JSON.stringify(payload) ?? '') > LIVE_ACTION_DATA_MAX) return { ok: false, reason: 'payload_too_large' }
    } catch {
      return { ok: false, reason: 'bad_payload' }
    }
  }
  return {
    ok: true,
    act: {
      __haiact: 1,
      ui_id: uiId,
      id,
      action: action as LiveAction,
      ...(text === undefined ? {} : { text }),
      ...(payload === undefined ? {} : { payload }),
    },
  }
}

function stripControlChars(s: string): string {
  let out = ''
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i)
    if (c < 32 && c !== 9 && c !== 10 && c !== 13) continue
    out += s[i]
  }
  return out
}

export function validateHaiError(raw: unknown): HaiErrorMessage | null {
  if (!isPlainRecord(raw) || raw.__hai !== 1 || raw.t !== 'error') return null
  if (typeof raw.message !== 'string') return null
  const msg = stripControlChars(raw.message).trim()
  if (!msg || msg.length > LIVE_ERROR_MAX) return null
  return { __hai: 1, t: 'error', message: msg }
}

export function validateHaiState(raw: unknown): HaiStateMessage | null {
  if (!isPlainRecord(raw) || raw.__hai !== 1 || raw.t !== 'state') return null
  if (!isPlainRecord(raw.values)) return null
  try {
    if (utf8Bytes(JSON.stringify(raw.values) ?? '') > LIVE_STATE_MAX) return null
  } catch {
    return null
  }
  return { __hai: 1, t: 'state', values: raw.values }
}

export function isHttpUrl(v: unknown): v is string {
  return typeof v === 'string' && /^https?:\/\//i.test(v.trim())
}

/** download 文件名：去掉路径分隔符与控制字符；空名回退 download。 */
export function sanitizeDownloadName(v: unknown): string {
  const base = typeof v === 'string' ? v.split(/[\\/]/).pop() ?? '' : ''
  let clean = ''
  for (const ch of stripControlChars(base)) {
    if ('<>:"|?*'.includes(ch)) continue
    clean += ch
  }
  clean = clean.trim().slice(0, 120)
  return clean || 'download'
}

/** 「让 AI 修复」的宿主模板（§5.5）。title / id 都过形状限制，纯文本。 */
export function fixPrompt(title: string, uiId: string, message: string): string {
  const t = (typeof title === 'string' && title.trim() ? title : '可视化').replace(/\s+/g, ' ').trim().slice(0, 80)
  const m = (typeof message === 'string' ? message : '').trim().slice(0, LIVE_ERROR_MAX)
  return `修复上一个可视化「${t}」的运行时错误：${m}\n（请保持 <meta name="hai-id" content="${uiId}"> 重发这个 \`\`\`html 围栏）`
}
