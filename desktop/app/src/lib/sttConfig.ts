// sttConfig.ts — 话筒（语音输入）配置判据的 renderer 侧副本。
//
// 主进程有一份同构实现：electron/stt.ts（transcribeAudio 用）。两份不能合并，因为
// tsconfig.electron 的 rootDir=electron、src 的 include 只有 src —— 主进程 import 不到 src，
// renderer 也不该把 Electron 侧文件拉进打包。所以判据刻意只有这几行，并且
// electron/stt.test.ts 里的「两份实现结果一致」用例强制断言两边在全部用例上等价，
// 防止一边改了另一边忘。

export interface SttConfigLike {
  vendor?: string
  base_url?: string
}

/** 本机 mlx_audio provider 别名（与 ttsVoices.isMLXAudioProvider / electron/stt.ts 同口径）。 */
export function isLocalSttVendor(vendor: string | undefined): boolean {
  const p = (vendor ?? '').trim().toLowerCase()
  return p === 'mlx' || p === 'mlx-audio' || p === 'mlx_audio' || p === 'local_mlx'
}

/** 端点是否指向本机（127.0.0.1 / localhost / ::1）。 */
export function isLoopbackBaseUrl(baseUrl: string | undefined): boolean {
  const m = /^[a-zA-Z]+:\/\/([^/:\]]+|\[[^\]]+\])(?::\d+)?(?:\/|$)/.exec((baseUrl ?? '').trim())
  if (!m) return false
  const host = m[1].toLowerCase()
  return host === '127.0.0.1' || host === 'localhost' || host === '[::1]' || host === '::1'
}

/** 话筒配置是否指向本机服务：显式 vendor 优先；缺 vendor（手写/旧配置）按 loopback 兜底。
 *  设置页与 Composer 必须共用这一个判据，否则会出现「设置页说已启用、Composer 却因缺 key
 *  不显示话筒」。 */
export function sttIsLocalService(stt: SttConfigLike | undefined): boolean {
  const vendor = (stt?.vendor ?? '').trim()
  if (vendor) return isLocalSttVendor(vendor)
  return isLoopbackBaseUrl(stt?.base_url)
}

/** 录音扩展名（由 MIME 推断；multipart 的 filename）。 */
export function sttAudioExt(mimeType: string | undefined): string {
  const m = (mimeType ?? '').toLowerCase()
  if (m.includes('webm')) return 'webm'
  if (m.includes('ogg')) return 'ogg'
  if (m.includes('mp4') || m.includes('m4a')) return 'm4a'
  return 'wav'
}

/** 端点根：本机 mlx_audio 只挂 /v1 前缀路由（/audio/transcriptions 实测 404），
 *  裸 host 补 /v1；已有路径原样保留；云端原样返回。 */
export function sttEndpointRoot(baseUrl: string, local: boolean): string {
  const base = baseUrl.trim().replace(/\/+$/, '')
  if (!local) return base
  const m = /^([a-zA-Z]+:\/\/[^/]+)(\/.*)?$/.exec(base)
  if (!m) return base
  const rest = (m[2] ?? '').replace(/\/+$/, '')
  return rest ? `${m[1]}${rest}` : `${m[1]}/v1`
}
