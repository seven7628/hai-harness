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

// ── 多 chunk 的流式响应（一个 response 的多个 chunk 共用一条时间轴）──
//
// 服务端按 chunk 顺序把 ~0.32s 的音频片连发；下一 chunk 的第一片经常在上一 chunk
// 还没播完时就到了（合成比实时快）。客户端必须把这些片接在同一条时间轴上依次
// 排播，不能「新 chunk 来了就把正在播的旧 chunk 停掉」——那会在每个 chunk 边界
// 把上一句拦腰截断（2026-12 报障：桌宠 TTS 播报严重卡顿/跳字）。

/** 单个 chunk 的排播进度（ctx.currentTime 时间轴，秒）。 */
export interface StreamChunkProgress {
  /** 本 chunk 首帧的起播时刻（0 = 还没排进时间轴）。 */
  startAt: number
  /** 本 chunk 最后一帧排播的结束时刻。 */
  endAt: number
  /** final 元数据给出的本 chunk 总时长（毫秒，0 = 还不知道）。 */
  durationMs: number
  /** 收到该 chunk 的 final 元数据（不会再有后续帧）。 */
  final: boolean
  /** 已排进时间轴的帧数 / 已放完（onended）的帧数。 */
  sources: number
  ended: number
}

/**
 * 一个 chunk 是否可以收口它的 playback.completed：
 * final 元数据已到、至少排进过一帧、且本 chunk 的所有帧都放完。
 * 不看整个 stream 的在途解码——后面 chunk 的解码不能拖住前面 chunk 的收口。
 */
export function streamChunkDone(c: StreamChunkProgress): boolean {
  return c.final && c.sources > 0 && c.ended >= c.sources
}

/** chunk 的实际时长（毫秒）：优先 final 元数据，否则按排播时间轴估算（跨 chunk 无空隙）。 */
export function streamChunkDurationMs(c: StreamChunkProgress): number {
  return streamCompletionMs(c.endAt, c.startAt, c.durationMs)
}

/**
 * 此刻正在出声的 chunk 下标：`startAt <= now` 的最后一个（chunk 首尾相接，
 * 所以最后一个已起播的就是当前 chunk）；还没有任何 chunk 起播时返回 -1。
 */
export function activeStreamChunkIndex(chunks: ReadonlyArray<StreamChunkProgress>, now: number): number {
  let idx = -1
  for (let i = 0; i < chunks.length; i++) {
    const c = chunks[i]
    if (c.startAt > 0 && c.startAt <= now) idx = i
  }
  return idx
}

/** 流式时间轴的归属：一个 response 的一次 generation。 */
export interface StreamOwner {
  responseId: string
  generation: number
}

export type StreamFrameAction = 'create' | 'append' | 'supersede' | 'drop'

/**
 * 新到一帧流式音频时，当前时间轴该怎么处理：
 *   - 没有时间轴 → create；
 *   - 同一 response 的同一 generation（不管是不是下一个 chunk）→ append（接在同一条
 *     时间轴后面，绝不停止上一段）；
 *   - 更新的 generation（新响应顶掉旧响应）→ supersede；
 *   - 更旧的 generation（迟到的旧帧）→ drop。
 */
export function streamFrameAction(current: StreamOwner | null, incoming: StreamOwner): StreamFrameAction {
  if (!current) return 'create'
  if (current.responseId === incoming.responseId && current.generation === incoming.generation) return 'append'
  if (incoming.generation < current.generation) return 'drop'
  return 'supersede'
}
