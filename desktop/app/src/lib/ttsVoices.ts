// 共享的 TTS 供应商与音色预设（设置弹窗 + 桌宠设置面板共用）。
// 供应商名与 bridge 的 normalizeSpeechProviderName 保持一致：fake / aliyun_dashscope / mlx_audio。

export interface TtsVoiceOption {
  id: string
}

export const TTS_PROVIDERS = ['fake', 'aliyun_dashscope', 'mlx_audio'] as const
export const ASR_PROVIDERS = ['fake', 'aliyun_dashscope', 'mlx_audio'] as const

// 阿里云百炼 qwen3-tts-flash 预设音色
const ALIYUN_TTS_VOICES: TtsVoiceOption[] = [
  { id: 'Cherry' },
  { id: 'Ethan' },
  { id: 'Nofish' },
  { id: 'Chelsie' },
  { id: 'Serena' },
  { id: 'Dylan' },
]

// Qwen3-TTS-12Hz-0.6B-CustomVoice（mlx-audio）的 9 个预设音色（模型 config 的 spk_id）
export const MLX_TTS_VOICES: TtsVoiceOption[] = [
  { id: 'Vivian' },
  { id: 'Serena' },
  { id: 'Uncle_Fu' },
  { id: 'Dylan' },
  { id: 'Eric' },
  { id: 'Ryan' },
  { id: 'Aiden' },
  { id: 'Ono_Anna' },
  { id: 'Sohee' },
]

const norm = (p: string | undefined): string => (p ?? '').trim().toLowerCase()

export function isAliyunProvider(provider: string | undefined): boolean {
  const p = norm(provider)
  return p === 'aliyun' || p === 'dashscope' || p === 'aliyun_dashscope'
}

export function isMLXAudioProvider(provider: string | undefined): boolean {
  const p = norm(provider)
  return p === 'mlx' || p === 'mlx-audio' || p === 'mlx_audio' || p === 'local_mlx'
}

/** 该 provider 的音色下拉选项；current 不在预设里时保留为第一项（不丢已存值）。 */
export function ttsVoiceOptions(provider: string | undefined, current?: string): TtsVoiceOption[] {
  let base: TtsVoiceOption[] = []
  if (isAliyunProvider(provider)) base = ALIYUN_TTS_VOICES
  else if (isMLXAudioProvider(provider)) base = MLX_TTS_VOICES
  if (base.length === 0) return []
  const cur = (current ?? '').trim()
  if (cur && !base.some((v) => v.id === cur)) return [{ id: cur }, ...base]
  return base
}

export function defaultTtsVoice(provider: string | undefined): string {
  return isMLXAudioProvider(provider) ? 'Vivian' : 'Cherry'
}

/** mlx 预设音色带描述用 i18n key；其它返回 null → 直接显示 id。 */
export function mlxVoiceLabelKey(provider: string | undefined, id: string): string | null {
  if (!isMLXAudioProvider(provider)) return null
  if (!MLX_TTS_VOICES.some((v) => v.id === id)) return null
  return `voice.mlx.${id}`
}

/** 音色 label：有翻译时用翻译，否则回落 id（t() 对未知 key 返回 key 本身）。 */
export function ttsVoiceLabel(provider: string | undefined, id: string, t: (key: string) => string): string {
  const key = mlxVoiceLabelKey(provider, id)
  if (!key) return id
  const s = t(key)
  return s === key ? id : s
}
