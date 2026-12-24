// 段内流式音频的无缝排播判据（纯函数；useRealtimeVoice 的 Web Audio 排播调用这里）。
//
// 服务端把一个语音段拆成 ~0.32s 一片的独立 WAV 帧依次下发（同一 chunk_id，offset 递增）。
// 客户端必须把这些帧按 ctx 时间轴接续起来：每帧的起播时刻取「上一帧的结束时刻」，
// 只有来不及到达（已经落后于当前时间 + 20ms 起步余量）时才顺延，不能每帧都等一次
// onended —— 那样每 0.32s 会被切出一个可闻的空隙。

/** 首帧相对当前时刻的起步余量（毫秒）：留一点解码/调度的余量，太紧会被浏览器吞掉开头。 */
export const STREAM_START_LEAD_MS = 20

/** 下一帧在 AudioContext 时间轴（秒）上的起播时刻：尽量紧接着上一帧，落后了才顺延。 */
export function planStreamStart(now: number, nextStartAt: number, leadMs: number = STREAM_START_LEAD_MS): number {
  return Math.max(now + leadMs / 1000, nextStartAt)
}

/** 已播时长（毫秒），超过整段时长时夹到整段（durationMs<=0 = 时长未知，不设上限）。 */
export function streamPlayedMs(now: number, startedAt: number, durationMs: number): number {
  const cap = durationMs > 0 ? durationMs : Number.POSITIVE_INFINITY
  return Math.min(cap, Math.max(0, Math.round((now - startedAt) * 1000)))
}

/** 收口要报给服务端的整段时长（毫秒）：优先用 final 元数据给的总时长，否则按排播算出。 */
export function streamCompletionMs(nextStartAt: number, startedAt: number, durationMs: number): number {
  if (durationMs > 0) return durationMs
  return Math.max(0, Math.round((nextStartAt - startedAt) * 1000))
}

export interface StreamProgressState {
  /** 已收到 final 元数据（这一段没有后续帧了）。 */
  final: boolean
  /** 还在解码、尚未接到时间轴上的帧数。 */
  inflightDecodes: number
  /** 已经接进时间轴（含已播完）的帧数。 */
  sources: number
  /** 已经播完（onended）的帧数。 */
  ended: number
}

/**
 * 是否可以收口这一段的 playback.completed：
 * 必须收到 final、没有在途解码、至少有一帧、且所有帧都已放完。
 * 少了 inflightDecodes 这一条会在「final 先到、最后一帧还在解码」时提前收口并吞掉尾音。
 */
export function streamReadyToFinish(s: StreamProgressState): boolean {
  if (!s.final) return false
  if (s.inflightDecodes > 0) return false
  if (s.sources === 0) return false
  return s.ended >= s.sources
}
