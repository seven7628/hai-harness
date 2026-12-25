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
// ── 响应分帧元数据（chunk 元数据 ↔ 二进制音频帧的认领）──
//
// 一次语音会话里服务端可以同时存在多条响应：同一 turn 的多次 LLM 轮（工具调用后的
// 第二段回答）、用户连续快说排队的新 turn。它们的 voice.response.started 会在当前
// 响应还没播/正在播时先到，所以：
//   · 新响应 started 绝不能清空旧响应的 chunk 元数据，也不能重置播放基准；
//   · 二进制帧的认领只看「这个 generation:seq 的元数据在不在 / 响应是否已死」，
//     绝不按「generation 小于当前最大 generation」丢帧 —— 那会把正在等播放的响应
//     直接饿死，整个会话听起来就是卡住（2026-12 卡住实证：gen7 音频被 gen9 的
//     started 顶掉，89s 没有一声，直到用户按停止）。
export interface ChunkMetaOwner {
  responseId: string
  generation: number
}

export function chunkMetaKey(generation: number, chunkSeq: number): string {
  return `${generation}:${chunkSeq}`
}

/** 记录一条 chunk 元数据：已死响应（被打断/失败）不再登记；别的响应的元数据不动。 */
export function rememberChunkMeta<T extends ChunkMetaOwner>(
  pending: Map<string, T>,
  dead: ReadonlySet<string>,
  key: string,
  meta: T,
): void {
  if (!key || !meta.responseId) return
  if (dead.has(meta.responseId)) return
  pending.set(key, meta)
}

/** 认领一个二进制音频帧对应的元数据：不存在或响应已死才丢弃（不看 generation 新旧）。 */
export function claimChunkMeta<T extends ChunkMetaOwner>(
  pending: Map<string, T>,
  dead: ReadonlySet<string>,
  generation: number,
  chunkSeq: number,
): T | null {
  const meta = pending.get(chunkMetaKey(generation, chunkSeq))
  if (!meta) return null
  if (dead.has(meta.responseId)) return null
  return meta
}

/** 删掉某个响应的全部 chunk 元数据（响应终结/failed 时）。 */
export function forgetResponseMeta<T extends ChunkMetaOwner>(pending: Map<string, T>, responseId: string): void {
  if (!responseId) return
  for (const [key, meta] of Array.from(pending.entries())) {
    if (meta.responseId === responseId) pending.delete(key)
  }
}

/** 丢掉已死响应还排在普通音频队列里的条目（并 revoke 它们的 object URL）。 */
export function pruneDeadQueuedAudio<T extends { meta: ChunkMetaOwner; url: string }>(
  queue: T[],
  dead: ReadonlySet<string>,
  revoke: (url: string) => void,
): T[] {
  const keep: T[] = []
  for (const q of queue) {
    if (dead.has(q.meta.responseId)) {
      try {
        revoke(q.url)
      } catch {
        /* ignore */
      }
      continue
    }
    keep.push(q)
  }
  return keep
}
/**
 * 服务端 voice.speech.ended 只结束它对应的输入段：迟到的旧段 ended（例如静音后快速
 * 重新开麦，旧段的端点事件才到）不能把当前新开的 input 掐掉（会发错 input.stopped，
 * 服务端 ForceEndpoint 把新一句提前结束）。缺 input_id 的老服务端沿用旧行为。
 */
export function shouldEndInputFor(currentInputId: string | null, endedInputId: string): boolean {
  if (!currentInputId) return false
  if (!endedInputId) return true
  return currentInputId === endedInputId
}

/**
 * 记录已死（被打断/失败）响应 id：迟到帧一律丢弃。长会话里打断很频繁，集合要有界，
 * 只留最近 max 个（最老的响应早已收尾，不会再迟到帧）。
 */
export function rememberDeadResponse(dead: Set<string>, responseId: string, max = 128): void {
  if (!responseId) return
  dead.add(responseId)
  while (dead.size > max) {
    const oldest = dead.values().next().value
    if (oldest === undefined) break
    dead.delete(oldest)
  }
}
