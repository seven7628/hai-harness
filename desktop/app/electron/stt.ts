// stt.ts — 话筒（语音输入）转写请求的**纯规划**：settings.stt → 端点 / 表单字段 / 请求头。
//
// 为什么单独拆出来：main.ts 的 transcribeAudio 走 Electron net.fetch（单测起不来），
// 而「要不要带 Authorization」「要不要 response_format=json」这类判据正是容易写错的地方：
//   · 本机 mlx_audio（Qwen3-ASR）服务无密钥，要求显式 `response_format=json`
//     —— 不传时默认回 `application/x-ndjson` 流，JSON.parse 必然失败；
//   · 云端 OpenAI 兼容端点仍按 base_url/model/api_key 三件套齐全才发。
// 判据全部基于**显式配置**（stt.vendor 是否本机 provider），不靠 base_url 猜主机。
//
// provider 别名与 renderer 的 src/lib/ttsVoices.ts（isMLXAudioProvider）保持一致：
// fake / aliyun_dashscope / mlx_audio。这里不能 import src（tsconfig.electron rootDir=electron）。

export interface SttSettingsLike {
  enabled?: boolean
  base_url?: string
  model?: string
  api_key?: string
  vendor?: string
}

export interface SttPlan {
  url: string
  model: string
  /** 仅云端端点带 Authorization；本机服务不带（也不该有）密钥。 */
  headers: Record<string, string>
  /** multipart 里 file 之后依次写入的文本字段（model / response_format）。 */
  fields: [string, string][]
  /** true = 本机 mlx_audio 服务（无密钥、response_format=json）。 */
  local: boolean
}

export type SttPlanResult = { ok: true; plan: SttPlan } | { ok: false; error: string }

/** 本机 mlx_audio provider 别名（大小写/连字符归一，与 ttsVoices.isMLXAudioProvider 同口径）。 */
export function isLocalSttVendor(vendor: string | undefined): boolean {
  const p = (vendor ?? '').trim().toLowerCase()
  return p === 'mlx' || p === 'mlx-audio' || p === 'mlx_audio' || p === 'local_mlx'
}

/** 端点根是否指向本机（127.0.0.1 / localhost / ::1）。只在 stt.vendor 缺失（手写配置/旧配置）
 *  时作为兜底判据：设置页的 vendorId 本来就按 base_url 反查预设，若主进程不按同一判据，
 *  会出现「设置页说已启用、Composer 却因缺 key 不显示话筒」的分裂。有显式 vendor 就以它为准。 */
export function isLoopbackBaseUrl(baseUrl: string | undefined): boolean {
  const m = /^[a-zA-Z]+:\/\/([^/:\]]+|\[[^\]]+\])(?::\d+)?(?:\/|$)/.exec((baseUrl ?? '').trim())
  if (!m) return false
  const host = m[1].toLowerCase()
  return host === '127.0.0.1' || host === 'localhost' || host === '[::1]' || host === '::1'
}

/** settings.stt 是否本机服务：显式 provider 优先；缺 vendor 时按 loopback 端点兜底。 */
export function sttIsLocalService(stt: SttSettingsLike | undefined): boolean {
  const vendor = (stt?.vendor ?? '').trim()
  if (vendor) return isLocalSttVendor(vendor)
  return isLoopbackBaseUrl(stt?.base_url)
}

/** 录音扩展名（由 MIME 推断；用于 multipart 的 filename，服务端按内容解析）。 */
export function sttAudioExt(mimeType: string | undefined): string {
  const m = (mimeType ?? '').toLowerCase()
  if (m.includes('webm')) return 'webm'
  if (m.includes('ogg')) return 'ogg'
  if (m.includes('mp4') || m.includes('m4a')) return 'm4a'
  return 'wav'
}

/** 端点根：本机 mlx_audio 只挂 /v1 前缀路由（`/audio/transcriptions` 实测 404），
 *  用户只填 `http://127.0.0.1:8000` 时补 `/v1`；已有路径（…/v1、…/proxy/v1）原样保留。 */
export function sttEndpointRoot(baseUrl: string, local: boolean): string {
  const base = baseUrl.trim().replace(/\/+$/, '')
  if (!local) return base
  const m = /^([a-zA-Z]+:\/\/[^/]+)(\/.*)?$/.exec(base)
  if (!m) return base
  const rest = (m[2] ?? '').replace(/\/+$/, '')
  return rest ? `${m[1]}${rest}` : `${m[1]}/v1`
}

/** settings.stt → 转写请求规划；配置不全返回可读错误（不静默回落任何端点）。 */
export function planSttTranscription(stt: SttSettingsLike | undefined): SttPlanResult {
  const baseUrl = (stt?.base_url ?? '').trim().replace(/\/+$/, '')
  const model = (stt?.model ?? '').trim()
  const apiKey = (stt?.api_key ?? '').trim()
  const local = sttIsLocalService(stt)
  if (!baseUrl || !model) {
    return { ok: false, error: '语音模型未配置（设置 → 通用设置 → 语音输入）' }
  }
  if (!local && !apiKey) {
    return { ok: false, error: '语音模型未配置 API Key（设置 → 通用设置 → 语音输入）' }
  }
  const fields: [string, string][] = [['model', model]]
  if (local) fields.push(['response_format', 'json'])
  return {
    ok: true,
    plan: {
      url: `${sttEndpointRoot(baseUrl, local)}/audio/transcriptions`,
      model,
      headers: local ? {} : { Authorization: `Bearer ${apiKey}` },
      fields,
      local,
    },
  }
}

/** multipart/form-data 请求体（纯函数）：file 段在前，文本字段（model / response_format）在后。
 *  单独拆出来才能在 Node 单测里把字节拆回各段核对——手拼 multipart 的换行/dash 边界
 *  写错时服务端只会回 400 或干脆把 model 读成空串，肉眼很难发现。 */
export function buildSttBody(
  boundary: string,
  audio: ArrayBuffer | Uint8Array,
  mimeType: string,
  fields: [string, string][],
): Uint8Array {
  const enc = new TextEncoder()
  const ext = sttAudioExt(mimeType)
  const head = enc.encode(
    `--${boundary}\r\n` +
      `Content-Disposition: form-data; name="file"; filename="recording.${ext}"\r\n` +
      `Content-Type: ${mimeType}\r\n\r\n`,
  )
  let tail = '\r\n'
  for (const [name, value] of fields) {
    tail += `--${boundary}\r\nContent-Disposition: form-data; name="${name}"\r\n\r\n${value}\r\n`
  }
  tail += `--${boundary}--\r\n`
  const field = enc.encode(tail)
  const bytes = audio instanceof Uint8Array ? audio : new Uint8Array(audio)
  const body = new Uint8Array(head.byteLength + bytes.byteLength + field.byteLength)
  body.set(head, 0)
  body.set(bytes, head.byteLength)
  body.set(field, head.byteLength + bytes.byteLength)
  return body
}
