import { useCallback, useEffect, useRef, useState } from 'react'
import { bridge } from '../lib/bridge'
import { pcm16ToWav } from '../lib/micPcm'
import {
  activeStreamChunkIndex,
  chunkMetaKey,
  claimChunkMeta,
  forgetResponseMeta,
  planStreamStart,
  pruneDeadQueuedAudio,
  rememberChunkMeta,
  rememberDeadResponse,
  shouldEndInputFor,
  streamChunkDone,
  streamChunkDurationMs,
  streamFrameAction,
  streamPlayedMs,
} from './streamPlayback'
import { useVoiceStore, type RealtimeVoiceStatus, type RealtimeVoiceState } from './voiceStore'

// 实时语音（P2 realtime_voice Phase 1）：本地回环 WS + PTT 采集 + 音频播放 + 打断/停止。
// 音频只走 WS 二进制帧（22B 帧头 + WAV/PCM），不进 stdout/voice_event。
// 本 hook 不依赖 useAppStore：主窗口与桌宠窗口共用同一套状态机/播放逻辑。

export interface VoiceTicketData {
  voiceSessionId: string
  wsUrl: string
  ticket: string
  expiresIn: number
  instanceEpoch: number
  mode?: string
  bargeIn?: boolean
  endpointing?: Record<string, unknown>
}

export interface RealtimeVoiceRpc {
  ensureSession: (sessionId: string, workspace?: string) => Promise<{ ok: boolean; error?: string; data?: VoiceTicketData }>
  resumeTicket: (sessionId: string, workspace?: string, voiceSessionId?: string) => Promise<{ ok: boolean; error?: string; data?: VoiceTicketData }>
  closeSession: (sessionId: string, workspace?: string, voiceSessionId?: string) => Promise<{ ok: boolean; error?: string }>
}

export interface UseRealtimeVoiceOptions {
  sessionId?: string
  workspace?: string
  enabled: boolean
  api: RealtimeVoiceRpc
  t: (key: string) => string
}

export interface RealtimeVoiceController {
  status: RealtimeVoiceStatus
  transcript: string
  error?: string
  rt?: RealtimeVoiceState
  connecting: boolean
  localError?: string
  canStop: boolean
  onStop: () => void
  // 点击说话 / 静音（连续语音模式；桌宠与主窗口共用）
  micOn: boolean
  // 麦克风采集与输入通道都就绪（voice.input.started 已发出、音频帧在发）。
  // micOn 一按下就为 true；captureLive 之前界面应显示「准备麦克风…」而不是「正在听」。
  captureLive: boolean
  toggleMic: () => void
  // 停止采集/播放并关闭 WS（不关闭 bridge 会话；桌宠隐藏/被接管时用）
  disconnect: () => void
}

const AUDIO_HEADER_LEN = 22
const INPUT_HEADER_LEN = 8
const TARGET_SAMPLE_RATE = 16000
const FRAME_SAMPLES = 320 // 20ms @ 16k
// 采集已起、但 WS/input.started 还没就绪时本地先攒的预卷上限（1.2s = 60 帧）；
// 用户点完「点击说话」立刻开口，首句不丢（input 激活后按序补发）。
const PREROLL_MAX_SAMPLES = 19200
// 采集 worklet（音频线程采集 + 抗混叠 16k 重采样 + 分帧）：Vite 把 new URL(..., import.meta.url)
// 当静态资源处理（dev 直接服务源文件、build 拷贝成带 hash 的 asset）。
const MIC_WORKLET_URL = new URL('./micCaptureWorklet.js', import.meta.url).href

type MicCaptureHandle =
  | {
      kind: 'worklet'
      ctx: AudioContext
      stream: MediaStream
      source: MediaStreamAudioSourceNode
      node: AudioWorkletNode
      gain: GainNode
    }
  | {
      kind: 'script'
      ctx: AudioContext
      stream: MediaStream
      source: MediaStreamAudioSourceNode
      processor: ScriptProcessorNode
      gain: GainNode
    }

interface PendingChunkMeta {
  responseId: string
  generation: number
  chunkId: string
  chunkSeq: number
  text: string
  durationMs: number
  sampleRate: number
  codec: number
  // 段内流式：同一个 chunk 会有多帧音频（每帧一段独立 WAV，按 OffsetMs 排播）；
  // final=true 的元数据带来总时长，表示该 chunk 没有后续音频了。
  stream: boolean
  final: boolean
}

interface QueuedAudio {
  meta: PendingChunkMeta
  url: string
  durationMs: number
}

interface PlayingState {
  audio: HTMLAudioElement
  meta: PendingChunkMeta
  url: string
  timer: number
}

// StreamChunkState 是响应里一个 chunk 的流式播放状态。一个 response 的多个 chunk
// 共用同一条 Web Audio 时间轴（见 StreamingPlayback）：下一段 chunk 的帧经常在上一段
// 还没播完时就到了（合成比实时快），必须接续排播，绝不能「新 chunk 来了就停掉旧的」
// ——那会在每个 chunk 边界把上一句拦腰截断，听起来就是严重卡顿/跳字。
interface StreamChunkState {
  meta: PendingChunkMeta
  final: boolean
  // durationMs 来自该 chunk 的 final 元数据（0 = 还不知道总时长）。
  durationMs: number
  sources: number
  ended: number
  // startAt/endAt 是 ctx.currentTime 时间轴上的排播窗口（startAt=0 表示还没排到）。
  startAt: number
  endAt: number
  startSent: boolean
  completed: boolean
}

// StreamingPlayback 段内流式的无缝排播（Web Audio 定时接续，不给每帧留 onended 间隙）。
// 生命周期按 response+generation（不是按 chunk）：同一响应后续 chunk 的帧直接接在
// nextStartAt 之后，跨 chunk 也不留空隙。
interface StreamingPlayback {
  responseId: string
  generation: number
  ctx: AudioContext
  chunks: StreamChunkState[]
  sources: AudioBufferSourceNode[]
  inflightDecodes: number
  // 下一帧的排播时刻（ctx.currentTime 时间轴）。
  nextStartAt: number
  timer: number
  // decodeChain 让解码/排播严格按到达顺序串行：decodeAudioData 的 promise 不保证
  // 按调用顺序 resolve，乱序排播会把 0.32s 的片段拼错位。
  decodeChain: Promise<void>
}

export function statusLabelKey(status: RealtimeVoiceStatus): string {
  switch (status) {
    case 'connecting':
      return 'voice.status.connecting'
    case 'ready':
      return 'voice.status.ready'
    case 'listening':
      return 'voice.status.listening'
    case 'transcribing':
      return 'voice.status.transcribing'
    case 'thinking':
      return 'voice.status.thinking'
    case 'speaking':
      return 'voice.status.speaking'
    case 'interrupted':
      return 'voice.status.interrupted'
    case 'error':
      return 'voice.status.error'
    default:
      return 'voice.status.idle'
  }
}

export function localizeVoiceError(err: string | undefined, t: (k: string) => string): string | undefined {
  if (!err) return undefined
  switch (err) {
    case 'sequence_gap':
    case 'generation_mismatch':
    case 'server_restart':
    case 'stale_epoch':
    case 'active_response_mismatch':
    case 'session_closed':
    case 'session_failed':
    case 'resync_required':
      return t(`voice.resync.${err}`)
    default:
      return err
  }
}

function decodeAudioBlob(payload: Uint8Array, codec: number, sampleRate: number): Blob | null {
  if (codec === 1) return pcm16ToWav(payload, sampleRate || 24000)
  const copy = new Uint8Array(payload)
  const buf = copy.buffer as ArrayBuffer
  if (codec === 2) return new Blob([buf], { type: 'audio/wav' })
  if (codec === 3) return new Blob([buf], { type: 'audio/ogg' })
  if (codec === 4) return new Blob([buf], { type: 'audio/mpeg' })
  return null
}

/** 找到（或新建）某个 chunk 在本条流式时间轴上的状态。 */
function streamChunkFor(st: StreamingPlayback, meta: PendingChunkMeta): StreamChunkState {
  let chunk = st.chunks.find((c) => c.meta.chunkId === meta.chunkId)
  if (!chunk) {
    chunk = {
      meta,
      final: meta.final,
      durationMs: meta.durationMs > 0 ? meta.durationMs : 0,
      sources: 0,
      ended: 0,
      startAt: 0,
      endAt: 0,
      startSent: false,
      completed: false,
    }
    st.chunks.push(chunk)
  }
  return chunk
}

export function useRealtimeVoice(opts: UseRealtimeVoiceOptions): RealtimeVoiceController {
  const { sessionId: activeSessionId, workspace, enabled, api, t } = opts
  const rt = useVoiceStore((s) => (activeSessionId ? s.sessions[activeSessionId]?.realtime : undefined))
  const status: RealtimeVoiceStatus = rt?.status ?? 'idle'
  const bargeIn = rt?.bargeIn === true
  const transcript = rt?.transcriptFinal || rt?.transcriptPartial || ''
  const error = rt?.error

  const [micOn, setMicOn] = useState(false)
  const [captureLive, setCaptureLive] = useState(false)
  const [localError, setLocalError] = useState<string | undefined>(undefined)
  const [connecting, setConnecting] = useState(false)

  const wsRef = useRef<WebSocket | null>(null)
  const wsSessionRef = useRef<string | null>(null)
  const readyWaiterRef = useRef<{ resolve: () => void; reject: (e: Error) => void; timer?: number; ws?: WebSocket } | null>(null)
  const connectPromiseRef = useRef<Promise<boolean> | null>(null)
  const connectSessionRef = useRef<string | null>(null)
  const needsResumeRef = useRef(false)
  const clientSeqRef = useRef(0)
  const inputSeqRef = useRef(0)
  const inputIdRef = useRef<string | null>(null)
  const inputCounterRef = useRef(0)
  const captureGenRef = useRef(0)
  // 这次采集的系统回声消除是否真的生效（track.getSettings().echoCancellation）。
  // 随 voice.input.started 上报：服务端只有看到它为真才开打断融合路（否则只认
  // 关键字）—— 没 AEC 时外放回放在 VAD 眼里也是人声，融合路会一播报就自打断。
  const aecRef = useRef(false)
  const prevEnabledRef = useRef(enabled)
  const captureRef = useRef<MicCaptureHandle | null>(null)
  const capturePendingRef = useRef<Int16Array[]>([])
  const capturePendingLenRef = useRef(0)
  // 首次点击说话：连接/取麦/装 worklet 还在进行时采集已经在出帧 —— 先入本地预卷，
  // 等 voice.input.started 发出后补发（只在 arming 期间，避免把播放期回声带进下一轮）。
  const armingRef = useRef(false)
  const prerollRef = useRef<Int16Array[]>([])
  const prerollSamplesRef = useRef(0)
  const micOnRef = useRef(false)
  const inputActiveRef = useRef(false)
  const beginInputRef = useRef<() => boolean>(() => false)
  const endInputRef = useRef<(reason?: string, cancel?: boolean) => void>(() => undefined)
  const stopCaptureRef = useRef<(sendStopped: boolean, reason?: string, cancel?: boolean) => void>(() => undefined)
  const ownerLostRef = useRef(false)

  // currentGenRef 只记「见过的最大 generation」（chunk 元数据缺 generation 时的兜底）。
  // 不能拿它当「最新的响应才许播」的闸：一个 turn 可能连续产出多个响应（多次 LLM 轮），
  // 或用户连续快说让后续 turns 的响应排队 —— 服务端会先发后续响应的 response.started
  // 再发当前响应的音频，按 generation 丢旧帧会把正在等播放的响应直接饿死（2026-12 卡住）。
  const currentGenRef = useRef(0)
  // deadResponsesRef 记录已被打断/终结的 responseId：它们迟到的 chunk 元数据/音频帧一律丢弃。
  const deadResponsesRef = useRef<Set<string>>(new Set())
  const playbackEpochRef = useRef(1)
  const pendingMetaRef = useRef<Map<string, PendingChunkMeta>>(new Map())
  const queueRef = useRef<QueuedAudio[]>([])
  const playingRef = useRef<PlayingState | null>(null)
  const streamRef = useRef<StreamingPlayback | null>(null)
  const playbackCtxRef = useRef<AudioContext | null>(null)
  // responseBaseMsRef 的累加基准属于哪个 response：多响应排队时，只有下一个响应的
  // 首块音频真正到来才重置（voice.response.started 可能提前到达、不能在那里清零）。
  const responseBaseMsRef = useRef(0)
  const baseResponseRef = useRef<string | null>(null)
  // 首声耗时分解的本机侧计时：PTT 松开 → 首块到达 → 实际开始播放。
  const pttEndedAtRef = useRef<number | null>(null)
  const firstChunkAtRef = useRef<number | null>(null)
  const firstChunkResponseRef = useRef<string | null>(null)
  const firstPlayResponseRef = useRef<string | null>(null)

  const sendWS = useCallback((type: string, payload: Record<string, unknown>, generation?: number): boolean => {
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) return false
    clientSeqRef.current += 1
    const seq = clientSeqRef.current
    const vsid = useVoiceStore.getState().sessions[wsSessionRef.current ?? '']?.realtime?.voiceSessionId
    const env: Record<string, unknown> = {
      event_id: `c_${seq}`,
      type,
      voice_session_id: vsid,
      client_sequence: seq,
      timestamp: new Date().toISOString(),
      payload,
    }
    if (generation && generation > 0) env.generation = generation
    try {
      ws.send(JSON.stringify(env))
      return true
    } catch {
      return false
    }
  }, [])

  const revokeQueue = useCallback((): void => {
    for (const q of queueRef.current) {
      try {
        URL.revokeObjectURL(q.url)
      } catch {
        /* ignore */
      }
    }
    queueRef.current = []
  }, [])

  const stopStreamPlayback = useCallback((reason: string, report: boolean): void => {
    const st = streamRef.current
    if (!st) return
    streamRef.current = null
    window.clearInterval(st.timer)
    const now = st.ctx.currentTime
    // 中断按「此刻正在出声的 chunk」报（还没起播时取第一个已排播的 chunk）。
    let idx = activeStreamChunkIndex(st.chunks, now)
    if (idx < 0) idx = st.chunks.findIndex((c) => c.startSent)
    const active = idx >= 0 ? st.chunks[idx] : undefined
    for (const src of st.sources) {
      src.onended = null
      try {
        src.stop()
      } catch {
        /* ignore */
      }
    }
    if (report && active && active.startSent) {
      const playedMs = streamPlayedMs(now, active.startAt, streamChunkDurationMs(active))
      const base = responseBaseMsRef.current
      sendWS('voice.playback.interrupted', {
        response_id: active.meta.responseId,
        generation: active.meta.generation,
        chunk_id: active.meta.chunkId,
        chunk_seq: active.meta.chunkSeq,
        position_ms: base + playedMs,
        played_duration_ms: playedMs,
        audio_position_ms: base + playedMs,
        playback_epoch: playbackEpochRef.current,
        reason,
      }, active.meta.generation)
    }
  }, [sendWS])

  const stopPlayback = useCallback((reason: string, report: boolean): void => {
    stopStreamPlayback(reason, report)
    const cur = playingRef.current
    if (cur) {
      window.clearInterval(cur.timer)
      const playedMs = Math.min(cur.meta.durationMs || Infinity, Math.max(0, cur.audio.currentTime * 1000))
      try {
        cur.audio.pause()
      } catch {
        /* ignore */
      }
      if (report) {
        sendWS('voice.playback.interrupted', {
          response_id: cur.meta.responseId,
          generation: cur.meta.generation,
          chunk_id: cur.meta.chunkId,
          chunk_seq: cur.meta.chunkSeq,
          position_ms: responseBaseMsRef.current + playedMs,
          played_duration_ms: playedMs,
          audio_position_ms: responseBaseMsRef.current + playedMs,
          playback_epoch: playbackEpochRef.current,
          reason,
        }, cur.meta.generation)
      }
      try {
        URL.revokeObjectURL(cur.url)
      } catch {
        /* ignore */
      }
      playingRef.current = null
    }
    revokeQueue()
    pendingMetaRef.current.clear()
  }, [revokeQueue, sendWS, stopStreamPlayback])

  // ensureResponseBase 在某个 response 的首块音频开始播放时切换累加基准（只切一次）。
  const ensureResponseBase = useCallback((responseId: string): void => {
    if (baseResponseRef.current === responseId) return
    baseResponseRef.current = responseId
    responseBaseMsRef.current = 0
  }, [])

  const playNext = useCallback((): void => {
    // 段内流式时间轴还在排播时不抢播（流式 chunk 播完 maybeFinishStream 会再调）。
    if (playingRef.current || streamRef.current) return
    const next = queueRef.current.shift()
    if (!next) return
    const meta = next.meta
    if (deadResponsesRef.current.has(meta.responseId)) {
      URL.revokeObjectURL(next.url)
      playNext()
      return
    }
    ensureResponseBase(meta.responseId)
    const audio = new Audio(next.url)
    const startedAt = responseBaseMsRef.current
    const state: PlayingState = {
      audio,
      meta,
      url: next.url,
      timer: 0,
    }
    playingRef.current = state
    const sendStarted = (): void => {
      if (playingRef.current !== state) return
      const playKey = `${meta.responseId}:${meta.generation}`
      if (firstPlayResponseRef.current !== playKey) {
        firstPlayResponseRef.current = playKey
        const nowMs = performance.now()
        const chunkAt = firstChunkAtRef.current
        const endedAt = pttEndedAtRef.current
        const clientWaitMs = chunkAt != null ? Math.max(0, Math.round(nowMs - chunkAt)) : undefined
        const clientTotalMs = endedAt != null ? Math.max(0, Math.round(nowMs - endedAt)) : undefined
        if (activeSessionId && (clientWaitMs != null || clientTotalMs != null)) {
          useVoiceStore.getState().recordRealtimePlaybackLatency(activeSessionId, {
            responseId: meta.responseId,
            generation: meta.generation,
            ...(clientWaitMs != null ? { clientWaitMs } : {}),
            ...(clientTotalMs != null ? { clientTotalMs } : {}),
          })
        }
      }
      sendWS('voice.playback.started', {
        response_id: meta.responseId,
        generation: meta.generation,
        chunk_id: meta.chunkId,
        chunk_seq: meta.chunkSeq,
        playback_epoch: playbackEpochRef.current,
      }, meta.generation)
    }
    audio.onplaying = sendStarted
    audio.onended = (): void => {
      if (playingRef.current !== state) return
      window.clearInterval(state.timer)
      const duration = meta.durationMs > 0 ? meta.durationMs : Math.max(0, audio.duration * 1000 || 0)
      sendWS('voice.playback.completed', {
        response_id: meta.responseId,
        generation: meta.generation,
        chunk_id: meta.chunkId,
        chunk_seq: meta.chunkSeq,
        played_duration_ms: duration,
        audio_position_ms: startedAt + duration,
        playback_epoch: playbackEpochRef.current,
      }, meta.generation)
      responseBaseMsRef.current = startedAt + duration
      try {
        URL.revokeObjectURL(state.url)
      } catch {
        /* ignore */
      }
      playingRef.current = null
      playNext()
    }
    audio.onerror = (): void => {
      if (playingRef.current !== state) return
      window.clearInterval(state.timer)
      sendWS('voice.playback.interrupted', {
        response_id: meta.responseId,
        generation: meta.generation,
        chunk_id: meta.chunkId,
        chunk_seq: meta.chunkSeq,
        position_ms: startedAt,
        played_duration_ms: 0,
        audio_position_ms: startedAt,
        playback_epoch: playbackEpochRef.current,
        reason: 'playback_failed',
      }, meta.generation)
      try {
        URL.revokeObjectURL(state.url)
      } catch {
        /* ignore */
      }
      playingRef.current = null
      if (activeSessionId) {
        useVoiceStore.getState().setRealtimeStatus(activeSessionId, 'error', t('voice.playbackFailed'))
      }
      playNext()
    }
    state.timer = window.setInterval(() => {
      if (playingRef.current !== state) return
      const played = Math.min(meta.durationMs || Infinity, Math.max(0, audio.currentTime * 1000))
      sendWS('voice.playback.progress', {
        response_id: meta.responseId,
        generation: meta.generation,
        chunk_id: meta.chunkId,
        chunk_seq: meta.chunkSeq,
        status: 'playing',
        played_duration_ms: played,
        audio_position_ms: startedAt + played,
        playback_epoch: playbackEpochRef.current,
      }, meta.generation)
    }, 250)
    void audio.play().catch((err: unknown) => {
      if (playingRef.current !== state) return
      window.clearInterval(state.timer)
      try {
        URL.revokeObjectURL(state.url)
      } catch {
        /* ignore */
      }
      playingRef.current = null
      const msg = err instanceof Error ? err.message : t('voice.playbackFailed')
      if (activeSessionId) useVoiceStore.getState().setRealtimeStatus(activeSessionId, 'error', msg)
      playNext()
    })
  }, [activeSessionId, ensureResponseBase, sendWS, t])

  const ensurePlaybackCtx = useCallback((): AudioContext | null => {
    try {
      if (!playbackCtxRef.current) {
        const Ctor =
          window.AudioContext ??
          (window as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
        if (!Ctor) return null
        playbackCtxRef.current = new Ctor()
      }
      const ctx = playbackCtxRef.current
      if (ctx.state === 'suspended') void ctx.resume()
      return ctx
    } catch {
      return null
    }
  }, [])

  // 整条流式时间轴收口：所有 chunk 都收过口、没有在途解码 → 释放时间轴再取下一块。
  const maybeFinishStream = useCallback((st: StreamingPlayback): void => {
    if (streamRef.current !== st) return
    if (st.inflightDecodes > 0) return
    if (st.chunks.length === 0) return
    if (!st.chunks.every((c) => c.completed)) return
    streamRef.current = null
    window.clearInterval(st.timer)
    playNext()
  }, [playNext])

  // 单个 chunk 收口：收到 final 且本 chunk 的帧全部放完 → 报 playback.completed。
  // 各 chunk 按顺序各自收口（时间轴上首尾相接），不能等整条流式结束才一起报。
  const maybeCompleteChunk = useCallback((st: StreamingPlayback, chunk: StreamChunkState): void => {
    if (chunk.completed || !streamChunkDone(chunk)) return
    chunk.completed = true
    const duration = streamChunkDurationMs(chunk)
    const base = responseBaseMsRef.current
    sendWS('voice.playback.completed', {
      response_id: chunk.meta.responseId,
      generation: chunk.meta.generation,
      chunk_id: chunk.meta.chunkId,
      chunk_seq: chunk.meta.chunkSeq,
      played_duration_ms: duration,
      audio_position_ms: base + duration,
      playback_epoch: playbackEpochRef.current,
    }, chunk.meta.generation)
    responseBaseMsRef.current = base + duration
    maybeFinishStream(st)
  }, [maybeFinishStream, sendWS])

  // 段内流式的一帧：解码成 AudioBuffer，按 nextStartAt 无缝排到下一位（同一 response
  // 的所有 chunk 共用 nextStartAt，跨 chunk 也不留空隙）。
  const scheduleStreamFrame = useCallback((state: StreamingPlayback, chunk: StreamChunkState, blob: Blob): Promise<void> => {
    return blob
      .arrayBuffer()
      .then((ab) => state.ctx.decodeAudioData(ab))
      .then((audioBuf) => {
        if (streamRef.current !== state) return
        const ctx = state.ctx
        const src = ctx.createBufferSource()
        src.buffer = audioBuf
        src.connect(ctx.destination)
        const startAt = planStreamStart(ctx.currentTime, state.nextStartAt)
        src.start(startAt)
        state.nextStartAt = startAt + audioBuf.duration
        state.sources.push(src)
        chunk.sources += 1
        chunk.endAt = state.nextStartAt
        if (chunk.startAt <= 0) chunk.startAt = startAt
        src.onended = () => {
          if (streamRef.current !== state) return
          chunk.ended += 1
          maybeCompleteChunk(state, chunk)
          maybeFinishStream(state)
        }
        if (!chunk.startSent) {
          chunk.startSent = true
          const playKey = `${state.responseId}:${state.generation}`
          if (firstPlayResponseRef.current !== playKey) {
            firstPlayResponseRef.current = playKey
            const nowMs = performance.now()
            const chunkAt = firstChunkAtRef.current
            const endedAt = pttEndedAtRef.current
            const clientWaitMs = chunkAt != null ? Math.max(0, Math.round(nowMs - chunkAt)) : undefined
            const clientTotalMs = endedAt != null ? Math.max(0, Math.round(nowMs - endedAt)) : undefined
            if (activeSessionId && (clientWaitMs != null || clientTotalMs != null)) {
              useVoiceStore.getState().recordRealtimePlaybackLatency(activeSessionId, {
                responseId: state.responseId,
                generation: state.generation,
                ...(clientWaitMs != null ? { clientWaitMs } : {}),
                ...(clientTotalMs != null ? { clientTotalMs } : {}),
              })
            }
          }
          sendWS('voice.playback.started', {
            response_id: state.responseId,
            generation: state.generation,
            chunk_id: chunk.meta.chunkId,
            chunk_seq: chunk.meta.chunkSeq,
            playback_epoch: playbackEpochRef.current,
          }, state.generation)
        }
      })
      .catch(() => {
        if (streamRef.current !== state) return
        stopStreamPlayback('playback_failed', true)
        if (activeSessionId) useVoiceStore.getState().setRealtimeStatus(activeSessionId, 'error', t('voice.playbackFailed'))
      })
      .finally(() => {
        if (streamRef.current !== state) return
        state.inflightDecodes -= 1
        maybeFinishStream(state)
      })
  }, [activeSessionId, maybeCompleteChunk, maybeFinishStream, sendWS, stopStreamPlayback, t])

  // 段内流式的一帧入口：同一 response 的新 chunk 接在同一条时间轴上；只有换了
  // generation/response 才替换旧时间轴（旧响应被新响应顶掉），同响应的后续 chunk
  // 绝不能停掉正在播的上一段。
  const playStreamFrame = useCallback((meta: PendingChunkMeta, payload: Uint8Array, codec: number): void => {
    if (deadResponsesRef.current.has(meta.responseId)) return
    const ctx = ensurePlaybackCtx()
    const blob = decodeAudioBlob(payload, codec, meta.sampleRate)
    if (!ctx || !blob) {
      if (activeSessionId) useVoiceStore.getState().setRealtimeStatus(activeSessionId, 'error', t('voice.unsupportedAudio'))
      return
    }
    let st = streamRef.current
    if (st) {
      const action = streamFrameAction(st, meta)
      if (action === 'drop') return // 旧 generation 的迟到帧：丢弃
      if (action === 'supersede') {
        stopStreamPlayback('superseded', false)
        st = null
      }
      // 'append'：同一响应的后续 chunk，接在同一条时间轴后面（不能停掉正在播的上一段）。
    }
    if (!st) {
      ensureResponseBase(meta.responseId)
      const next: StreamingPlayback = {
        responseId: meta.responseId,
        generation: meta.generation,
        ctx,
        chunks: [],
        sources: [],
        inflightDecodes: 0,
        nextStartAt: 0,
        timer: 0,
        decodeChain: Promise.resolve(),
      }
      next.timer = window.setInterval(() => {
        if (streamRef.current !== next) return
        const now = next.ctx.currentTime
        const idx = activeStreamChunkIndex(next.chunks, now)
        if (idx < 0) return
        const chunk = next.chunks[idx]
        if (!chunk.startSent) return
        const played = streamPlayedMs(now, chunk.startAt, streamChunkDurationMs(chunk))
        sendWS('voice.playback.progress', {
          response_id: chunk.meta.responseId,
          generation: chunk.meta.generation,
          chunk_id: chunk.meta.chunkId,
          chunk_seq: chunk.meta.chunkSeq,
          status: 'playing',
          played_duration_ms: played,
          audio_position_ms: responseBaseMsRef.current + played,
          playback_epoch: playbackEpochRef.current,
        }, chunk.meta.generation)
      }, 250)
      streamRef.current = next
      st = next
    }
    const state = st
    const chunk = streamChunkFor(state, meta)
    state.inflightDecodes += 1
    // 串行解码：帧与帧、chunk 与 chunk 都按到达顺序排进时间轴。
    state.decodeChain = state.decodeChain.then(() => scheduleStreamFrame(state, chunk, blob))
  }, [activeSessionId, ensurePlaybackCtx, ensureResponseBase, scheduleStreamFrame, sendWS, stopStreamPlayback, t])

  const handleControl = useCallback((env: Record<string, unknown>): void => {
    const type = typeof env.type === 'string' ? env.type : ''
    const payload = (env.payload && typeof env.payload === 'object' && !Array.isArray(env.payload)
      ? (env.payload as Record<string, unknown>)
      : {})
    const gen = typeof env.generation === 'number' ? env.generation : 0
    if ((type === 'voice.session.ready' && !needsResumeRef.current) || type === 'voice.session.resumed' || type === 'voice.session.resync_required') {
      needsResumeRef.current = false
      const w = readyWaiterRef.current
      readyWaiterRef.current = null
      w?.resolve()
    }
    if (type === 'voice.response.started') {
      // 只记最大 generation：服务端可以连续创建多个排队响应（同一 turn 的多次 LLM 轮 /
      // 用户连续快说），后一个响应的 started 常在当前响应还在播时到达 —— 这里绝不能清
      // pendingMeta / 重置播放基准 / 停掉正在播的流，否则当前响应被饿死、整个会话卡住。
      if (gen > currentGenRef.current) currentGenRef.current = gen
    }
    if (type === 'voice.response.chunk') {
      const chunkId = typeof payload.chunk_id === 'string' ? payload.chunk_id : ''
      const chunkSeq = typeof payload.chunk_seq === 'number' ? payload.chunk_seq : 0
      const responseId = typeof payload.response_id === 'string' ? payload.response_id : ''
      const text = typeof payload.text === 'string' ? payload.text : ''
      const durationMs = typeof payload.duration_ms === 'number' ? payload.duration_ms : 0
      const fmt = (payload.audio_format && typeof payload.audio_format === 'object' && !Array.isArray(payload.audio_format))
        ? (payload.audio_format as Record<string, unknown>)
        : {}
      const sampleRate = typeof fmt.sample_rate === 'number' ? fmt.sample_rate : 24000
      const streamed = payload.stream === true
      const isFinal = payload.final === true
      if (gen > currentGenRef.current) currentGenRef.current = gen
      if (firstChunkAtRef.current == null || firstChunkResponseRef.current !== responseId) {
        firstChunkAtRef.current = performance.now()
        firstChunkResponseRef.current = responseId
      }
      if (chunkId && !(responseId && deadResponsesRef.current.has(responseId))) {
        const metaKey = chunkMetaKey(gen || currentGenRef.current, chunkSeq)
        const prev = pendingMetaRef.current.get(metaKey)
        const meta: PendingChunkMeta = {
          responseId, generation: gen || currentGenRef.current, chunkId, chunkSeq, text, durationMs, sampleRate, codec: 2,
          stream: streamed || prev?.stream === true,
          final: isFinal,
        }
        rememberChunkMeta(pendingMetaRef.current, deadResponsesRef.current, metaKey, meta)
        // 段内流式的收口元数据：补上总时长，并让已放完的该 chunk 立刻收口
        // （其余 chunk 的时间轴与收口状态互不影响）。
        const cur = streamRef.current
        if (cur && isFinal && cur.generation === meta.generation && cur.responseId === meta.responseId) {
          const chunk = cur.chunks.find((c) => c.meta.chunkId === chunkId)
          if (chunk) {
            chunk.final = true
            chunk.meta = { ...chunk.meta, ...meta, durationMs: durationMs > 0 ? durationMs : chunk.meta.durationMs }
            if (durationMs > 0) chunk.durationMs = durationMs
            maybeCompleteChunk(cur, chunk)
            maybeFinishStream(cur)
          }
        }
      }
    }
    // 服务端把响应判失败（如 playback_timeout / delivery_timeout：客户端没回报播放）：
    // 迟到帧一律丢弃、把这条响应已排队的音频/流清掉，别让晚期帧再响起或卡住下一条。
    if (type === 'voice.response.failed') {
      const responseId = typeof payload.response_id === 'string' ? payload.response_id : ''
      if (responseId) {
        rememberDeadResponse(deadResponsesRef.current, responseId)
        forgetResponseMeta(pendingMetaRef.current, responseId)
        queueRef.current = pruneDeadQueuedAudio(queueRef.current, deadResponsesRef.current, (url) => URL.revokeObjectURL(url))
        const st = streamRef.current
        if (st && st.responseId === responseId) stopStreamPlayback('response_failed', false)
        const cur = playingRef.current
        if (cur && cur.meta.responseId === responseId) {
          window.clearInterval(cur.timer)
          try {
            cur.audio.pause()
          } catch {
            /* ignore */
          }
          try {
            URL.revokeObjectURL(cur.url)
          } catch {
            /* ignore */
          }
          playingRef.current = null
          playNext()
        }
      }
    }
    if (type === 'voice.response.interrupted') {
      const reason = typeof payload.reason === 'string' ? payload.reason : 'server_interrupted'
      if (typeof payload.response_id === 'string' && payload.response_id) {
        rememberDeadResponse(deadResponsesRef.current, payload.response_id)
      }
      const hadPlaying = Boolean(playingRef.current || streamRef.current)
      stopPlayback(reason, true)
      if (!hadPlaying && typeof payload.response_id === 'string' && payload.response_id) {
        const pos = typeof payload.confirmed_position_ms === 'number' ? payload.confirmed_position_ms : 0
        sendWS('voice.playback.interrupted', {
          response_id: payload.response_id,
          generation: gen,
          position_ms: pos,
          played_duration_ms: 0,
          audio_position_ms: pos,
          playback_epoch: typeof payload.playback_epoch === 'number' ? payload.playback_epoch : playbackEpochRef.current,
          reason,
        }, gen)
      }
    }
    if (type === 'voice.session.resync_required' || type === 'voice.session.closed' || type === 'voice.session.suspended') {
      stopPlayback('session_lost', false)
      micOnRef.current = false
      setMicOn(false)
      stopCaptureRef.current(false)
      if (type === 'voice.session.resync_required' || type === 'voice.session.closed') {
        playbackEpochRef.current += 1
      }
    }
    // 响应已终结：清理还挂着的流式时间轴（正常路径上各 chunk 已在放完时收口清空；
    // 这里兜底 failed/cancelled 等收不到 final 元数据的路径，免得拖住下一块播放）。
    if (type === 'voice.response.ended') {
      const st = streamRef.current
      if (st && st.generation <= gen) stopStreamPlayback('response_ended', false)
      // 该响应的 chunk 元数据不会再被用到（后续响应按自己的 generation 建键）。
      const endedResponseId = typeof payload.response_id === 'string' ? payload.response_id : ''
      if (endedResponseId) {
        forgetResponseMeta(pendingMetaRef.current, endedResponseId)
      } else {
        for (const key of Array.from(pendingMetaRef.current.keys())) {
          if (key.startsWith(`${gen}:`)) pendingMetaRef.current.delete(key)
        }
      }
    }
    // 服务端 VAD 已端点：停止发送当前输入段（连续语音模式随后会在 ready 时开新段）。
    // 只结束事件对应的那一段：迟到/错配的 speech.ended 不能掐掉新开的 input。
    if (type === 'voice.speech.ended') {
      const endedInputId = typeof payload.input_id === 'string' ? payload.input_id : ''
      if (shouldEndInputFor(inputIdRef.current, endedInputId)) {
        endInputRef.current('endpoint', false)
      }
    }
  }, [maybeCompleteChunk, maybeFinishStream, playNext, sendWS, stopPlayback, stopStreamPlayback])

  const handleBinary = useCallback((buf: ArrayBuffer): void => {
    if (buf.byteLength < AUDIO_HEADER_LEN) return
    const v = new DataView(buf)
    if (v.getUint8(0) !== 0x48 || v.getUint8(1) !== 0x56) return
    const codec = v.getUint8(3)
    const lo = v.getUint32(6, true)
    const hi = v.getUint32(10, true)
    const generation = hi * 0x100000000 + lo
    const chunkSeq = v.getUint32(14, true)
    // 只按 chunk 元数据认领（响应已死/元数据被清才丢弃），不能按
    // 「generation 小于最新」丢帧 —— 排队响应会让 generation 先于音频到达。
    const meta = claimChunkMeta(pendingMetaRef.current, deadResponsesRef.current, generation, chunkSeq)
    if (!meta) return
    meta.codec = codec
    const payload = new Uint8Array(buf, AUDIO_HEADER_LEN)
    if (meta.stream) {
      // 段内流式：同一 chunk 多帧音频，Web Audio 定时无缝接续（不逐帧等 onended）。
      playStreamFrame(meta, payload, codec)
      sendWS('voice.chunk_ack', {
        response_id: meta.responseId,
        generation: meta.generation,
        chunk_id: meta.chunkId,
        chunk_seq: meta.chunkSeq,
        playback_epoch: playbackEpochRef.current,
      }, meta.generation)
      return
    }
    const blob = decodeAudioBlob(payload, codec, meta.sampleRate)
    if (!blob) {
      if (activeSessionId) useVoiceStore.getState().setRealtimeStatus(activeSessionId, 'error', t('voice.unsupportedAudio'))
      return
    }
    const url = URL.createObjectURL(blob)
    queueRef.current.push({ meta, url, durationMs: meta.durationMs })
    sendWS('voice.chunk_ack', {
      response_id: meta.responseId,
      generation: meta.generation,
      chunk_id: meta.chunkId,
      chunk_seq: meta.chunkSeq,
      playback_epoch: playbackEpochRef.current,
    }, meta.generation)
    playNext()
  }, [activeSessionId, playNext, playStreamFrame, sendWS, t])

  const closeWS = useCallback((target?: WebSocket): void => {
    const current = wsRef.current
    if (target && current && current !== target) {
      // Closing a stale socket: detach and close it without touching the live one.
      target.onopen = null
      target.onmessage = null
      target.onerror = null
      target.onclose = null
      try {
        target.close()
      } catch {
        /* ignore */
      }
      return
    }
    const ws = target ?? current
    if (wsRef.current === ws) {
      wsRef.current = null
      wsSessionRef.current = null
    }
    const waiter = readyWaiterRef.current
    if (waiter && (!ws || waiter.ws === ws)) {
      readyWaiterRef.current = null
      if (waiter.timer) window.clearTimeout(waiter.timer)
      waiter.reject(new Error('ws closed'))
    }
    if (ws) {
      ws.onopen = null
      ws.onmessage = null
      ws.onerror = null
      ws.onclose = null
      try {
        ws.close()
      } catch {
        /* ignore */
      }
    }
  }, [])

  const claimOwner = useCallback(async (): Promise<boolean> => {
    const api = bridge
    if (!api?.voiceClaimOwner) return true
    try {
      const r = await api.voiceClaimOwner()
      return r.ok && r.owner !== false
    } catch {
      return false
    }
  }, [])

  const connect = useCallback((sessionId: string): Promise<boolean> => {
    if (wsRef.current && wsRef.current.readyState === WebSocket.OPEN && wsSessionRef.current === sessionId) {
      return Promise.resolve(true)
    }
    if (connectPromiseRef.current && connectSessionRef.current === sessionId) {
      return connectPromiseRef.current
    }
    closeWS()
    const run = async (): Promise<boolean> => {
      setConnecting(true)
      try {
        // 同一 voice.global 只允许一个窗口持有 WS/麦克风；新持有者接管时旧窗口收 owner-lost。
        if (!(await claimOwner())) {
          const msg = t('voice.takenOver')
          useVoiceStore.getState().setRealtimeStatus(sessionId, 'error', msg)
          setLocalError(msg)
          return false
        }
        ownerLostRef.current = false
        const st = useVoiceStore.getState()
        const existing = st.sessions[sessionId]?.realtime
        let data = existing?.voiceSessionId
          ? (await api.resumeTicket(sessionId, workspace, existing.voiceSessionId)).data
          : undefined
        let resume = Boolean(data && existing?.voiceSessionId)
        if (!data) {
          const r = await api.ensureSession(sessionId, workspace)
          if (!r.ok || !r.data) {
            const msg = r.error || t('voice.connectFailed')
            st.setRealtimeStatus(sessionId, 'error', msg)
            setLocalError(msg)
            return false
          }
          data = r.data
          resume = false
        }
        const resetPatch = resume
          ? {}
          : {
              seenSequences: [],
              lastServerSequence: 0,
              generation: 0,
              responseId: undefined,
              turnId: undefined,
              transcriptFinal: '',
              transcriptPartial: '',
              chunks: {},
              chunkOrder: [],
              latency: undefined,
              latencyHistory: [],
            }
        useVoiceStore.getState().setRealtimeConnection(sessionId, {
          voiceSessionId: data.voiceSessionId,
          wsUrl: data.wsUrl,
          ticket: data.ticket,
          instanceEpoch: data.instanceEpoch,
          connected: false,
          status: 'connecting',
          bargeIn: data.bargeIn === true,
          ...(data.endpointing !== undefined ? { endpointing: data.endpointing } : {}),
          ...resetPatch,
        })
        const url = `${data.wsUrl}?ticket=${encodeURIComponent(data.ticket)}`
        const ws = new WebSocket(url)
        ws.binaryType = 'arraybuffer'
        wsRef.current = ws
        wsSessionRef.current = sessionId
        needsResumeRef.current = resume
        const readyPromise = new Promise<void>((resolve, reject) => {
          const waiter: { resolve: () => void; reject: (e: Error) => void; timer?: number; ws?: WebSocket } = {
            ws,
            resolve: () => {
              if (waiter.timer) window.clearTimeout(waiter.timer)
              if (readyWaiterRef.current === waiter) readyWaiterRef.current = null
              resolve()
            },
            reject: (e: Error) => {
              if (waiter.timer) window.clearTimeout(waiter.timer)
              if (readyWaiterRef.current === waiter) readyWaiterRef.current = null
              reject(e)
            },
          }
          readyWaiterRef.current = waiter
          waiter.timer = window.setTimeout(() => {
            if (readyWaiterRef.current === waiter) {
              readyWaiterRef.current = null
              reject(new Error(t('voice.readyTimeout')))
            }
          }, 4000)
        })
        ws.onopen = (): void => {
          if (!resume) return
          const cur = useVoiceStore.getState().sessions[sessionId]?.realtime
          const active = cur && (cur.status === 'speaking' || cur.status === 'thinking') ? cur.responseId ?? '' : ''
          sendWS('voice.session.resume', {
            last_server_sequence: cur?.lastServerSequence ?? 0,
            current_generation: cur?.generation ?? 0,
            active_response_id: active,
            playback_epoch: cur?.playbackEpoch ?? 1,
            confirmed_position_ms: 0,
            confirmed_chunk_seq: 0,
            instance_epoch: cur?.instanceEpoch ?? data.instanceEpoch,
          })
        }
        ws.onmessage = (ev: MessageEvent): void => {
          if (wsRef.current !== ws) return
          if (typeof ev.data === 'string') {
            try {
              const env = JSON.parse(ev.data) as Record<string, unknown>
              useVoiceStore.getState().applyVoiceEnvelope(sessionId, env)
              handleControl(env)
            } catch {
              /* malformed server frame: ignore, server reports protocol errors */
            }
          } else if (ev.data instanceof ArrayBuffer) {
            handleBinary(ev.data)
          }
        }
        ws.onerror = (): void => {
          const w = readyWaiterRef.current
          if (w && w.ws === ws) {
            w.reject(new Error(t('voice.wsError')))
          }
        }
        ws.onclose = (): void => {
          if (wsRef.current === ws) {
            wsRef.current = null
            wsSessionRef.current = null
          }
          const w = readyWaiterRef.current
          if (w && w.ws === ws) {
            w.reject(new Error(t('voice.wsClosed')))
          }
          // 断线必须停采集/播放并复位麦克风：否则 MediaStream 常开、PCM 永远堆积，
          // 且 UI 会把 status=idle 误显示成「正在听」。
          micOnRef.current = false
          setMicOn(false)
          stopCaptureRef.current(false)
          stopPlayback('ws_closed', false)
          if (ownerLostRef.current) {
            const msg = t('voice.takenOver')
            useVoiceStore.getState().setRealtimeStatus(sessionId, 'idle', msg)
            setLocalError(msg)
            return
          }
          const cur = useVoiceStore.getState().sessions[sessionId]?.realtime
          if (cur?.connected) {
            useVoiceStore.getState().setRealtimeConnection(sessionId, {
              connected: false,
              status: 'idle',
              error: t('voice.disconnected'),
            })
          }
        }
        try {
          await readyPromise
          return true
        } catch (err) {
          const msg = err instanceof Error ? err.message : t('voice.connectFailed')
          useVoiceStore.getState().setRealtimeStatus(sessionId, 'error', msg)
          setLocalError(msg)
          closeWS(ws)
          return false
        }
      } finally {
        setConnecting(false)
      }
    }
    const p = run()
    connectPromiseRef.current = p
    connectSessionRef.current = sessionId
    void p.finally(() => {
      if (connectPromiseRef.current === p) {
        connectPromiseRef.current = null
        connectSessionRef.current = null
      }
    }).catch(() => undefined)
    return p
  }, [api, claimOwner, closeWS, handleBinary, handleControl, sendWS, stopPlayback, t, workspace])

  const beginInput = useCallback((): boolean => {
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) return false
    if (inputIdRef.current) return true
    inputCounterRef.current += 1
    const inputId = `in_${Date.now()}_${inputCounterRef.current}`
    inputIdRef.current = inputId
    inputActiveRef.current = true
    inputSeqRef.current = 0
    capturePendingRef.current = []
    capturePendingLenRef.current = 0
    return sendWS('voice.input.started', {
      input_id: inputId,
      format: { codec: 'pcm16', sample_rate: TARGET_SAMPLE_RATE, channels: 1, frame_ms: 20 },
      echo_cancellation: aecRef.current,
    })
  }, [sendWS])
  beginInputRef.current = beginInput

  const endInputSegment = useCallback((reason = 'endpoint', cancel = false): void => {
    const id = inputIdRef.current
    if (reason !== 'mute') pttEndedAtRef.current = performance.now()
    inputActiveRef.current = false
    inputIdRef.current = null
    capturePendingRef.current = []
    capturePendingLenRef.current = 0
    prerollRef.current = []
    prerollSamplesRef.current = 0
    if (id) {
      sendWS(cancel ? 'voice.input.cancelled' : 'voice.input.stopped', { input_id: id, reason })
    }
  }, [sendWS])
  endInputRef.current = endInputSegment

  const stopCapture = useCallback((sendStopped: boolean, reason = 'ptt', cancel = false): void => {
    captureGenRef.current += 1
    const cap = captureRef.current
    captureRef.current = null
    inputActiveRef.current = false
    armingRef.current = false
    prerollRef.current = []
    prerollSamplesRef.current = 0
    setCaptureLive(false)
    aecRef.current = false
    if (sendStopped && inputIdRef.current) {
      sendWS(cancel ? 'voice.input.cancelled' : 'voice.input.stopped', { input_id: inputIdRef.current, reason })
    }
    inputIdRef.current = null
    capturePendingRef.current = []
    capturePendingLenRef.current = 0
    if (cap) {
      if (cap.kind === 'worklet') {
        try {
          cap.node.port.onmessage = null
        } catch {
          /* ignore */
        }
        try {
          cap.node.disconnect()
        } catch {
          /* ignore */
        }
      } else {
        try {
          cap.processor.disconnect()
        } catch {
          /* ignore */
        }
      }
      try {
        cap.source.disconnect()
      } catch {
        /* ignore */
      }
      try {
        cap.gain.disconnect()
      } catch {
        /* ignore */
      }
      try {
        cap.stream.getTracks().forEach((tr) => tr.stop())
      } catch {
        /* ignore */
      }
      void cap.ctx.close().catch(() => undefined)
    }
  }, [sendWS])
  stopCaptureRef.current = stopCapture

  const flushPcm = useCallback((samples: Int16Array): void => {
    if (!inputActiveRef.current || !inputIdRef.current) {
      // voice.input.started 还没发出（连接/取麦/装 worklet 进行中）：arming 期间先在本地
      // 预卷里攒着，激活后补发 —— 点完「点击说话」立即开口也不丢首句；其余时候直接丢。
      if (micOnRef.current && armingRef.current) {
        const pre = prerollRef.current
        pre.push(samples)
        prerollSamplesRef.current += samples.length
        while (prerollSamplesRef.current > PREROLL_MAX_SAMPLES && pre.length > 1) {
          const dropped = pre.shift()
          if (dropped) prerollSamplesRef.current -= dropped.length
        }
      }
      return
    }
    const ws = wsRef.current
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      // 先检查 socket 再缓冲：断线期间绝不能把 PCM 无限塞进 pending。
      capturePendingRef.current = []
      capturePendingLenRef.current = 0
      return
    }
    const pending = capturePendingRef.current
    pending.push(samples)
    capturePendingLenRef.current += samples.length
    while (capturePendingLenRef.current >= FRAME_SAMPLES) {
      const frame = new Int16Array(FRAME_SAMPLES)
      let filled = 0
      while (filled < FRAME_SAMPLES && pending.length > 0) {
        const head = pending[0]
        const need = FRAME_SAMPLES - filled
        if (head.length <= need) {
          frame.set(head, filled)
          filled += head.length
          pending.shift()
        } else {
          frame.set(head.subarray(0, need), filled)
          pending[0] = head.subarray(need)
          filled += need
        }
      }
      capturePendingLenRef.current -= FRAME_SAMPLES
      inputSeqRef.current += 1
      const out = new Uint8Array(INPUT_HEADER_LEN + FRAME_SAMPLES * 2)
      out[0] = 1 // ver
      out[1] = 1 // codec pcm16
      out[2] = 0
      out[3] = 0
      const dv = new DataView(out.buffer)
      dv.setUint32(4, inputSeqRef.current, true)
      const body = new DataView(out.buffer, INPUT_HEADER_LEN)
      for (let i = 0; i < FRAME_SAMPLES; i++) body.setInt16(i * 2, frame[i], true)
      try {
        ws.send(out.buffer)
      } catch {
        return
      }
    }
  }, [])

  // activateInput：确保输入已激活（发 voice.input.started），并补发 arming 期间的预卷音频。
  // 首帧在预卷里的顺序不变，input_seq 从 1 连续递增（服务端的 input_sequence_gap 校验不会报）。
  const activateInput = useCallback((): boolean => {
    if (!inputActiveRef.current) {
      if (!beginInputRef.current()) return false
    }
    if (armingRef.current) {
      armingRef.current = false
      const pre = prerollRef.current
      prerollRef.current = []
      prerollSamplesRef.current = 0
      for (const chunk of pre) flushPcm(chunk)
    }
    if (micOnRef.current) setCaptureLive(true)
    return true
  }, [flushPcm])

  const startCapture = useCallback(async (sessionId: string): Promise<void> => {
    if (captureRef.current) return
    const gen = ++captureGenRef.current
    // 连接（会话/ticket/WS）与本地采集（getUserMedia + AudioWorklet）并行起：
    // 用户点完「点击说话」立刻开口时，连接慢一点也不会漏掉首句 —— 采集先出帧进预卷
    // 缓冲，input.started 发出后 activateInput 立即补发（flushPcm / PREROLL_MAX_SAMPLES）。
    const connPromise = connect(sessionId)
    if (!navigator.mediaDevices?.getUserMedia) {
      void connPromise.catch(() => undefined)
      const msg = t('voice.micUnavailable')
      useVoiceStore.getState().setRealtimeStatus(sessionId, 'error', msg)
      setLocalError(msg)
      return
    }
    let stream: MediaStream
    try {
      // echoCancellation 必须是 true：全双工打断全靠它把外放 TTS 从麦克风信号里
      // 消掉（macOS/Chromium 走系统 AEC）。关掉它时播报期听到的「用户说话」其实
      // 是助手自己的声音，服务端只能退回关键字打断。
      stream = await navigator.mediaDevices.getUserMedia({
        audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true, autoGainControl: true },
      })
    } catch (err) {
      void connPromise.catch(() => undefined)
      const msg = err instanceof Error ? err.message : t('voice.micDenied')
      useVoiceStore.getState().setRealtimeStatus(sessionId, 'error', msg)
      setLocalError(msg)
      return
    }
    if (!micOnRef.current || gen !== captureGenRef.current) {
      stream.getTracks().forEach((tr) => tr.stop())
      return
    }
    // 以浏览器实际应用到的设置为准（平台不支持时 getSettings 会说 false）。
    aecRef.current = stream.getAudioTracks()[0]?.getSettings?.().echoCancellation === true
    const ctx = new AudioContext()
    void ctx.resume().catch(() => undefined)
    const source = ctx.createMediaStreamSource(stream)
    const gain = ctx.createGain()
    gain.gain.value = 0
    let attached = false
    // 首选 AudioWorklet：采集 + 抗混叠重采样 + 分帧全在音频线程（主线程卡顿不丢样）。
    // 音频线程采集是实时语音的最终 ASR 音频来源；ScriptProcessor 跑在主线程，解码 TTS
    // 帧/渲染气泡时丢输入缓冲，同一模型下识别会不如对话框话筒（MediaRecorder 在音频线程）。
    if (ctx.audioWorklet && typeof AudioWorkletNode !== 'undefined') {
      try {
        await ctx.audioWorklet.addModule(MIC_WORKLET_URL)
        if (!micOnRef.current || gen !== captureGenRef.current) {
          stream.getTracks().forEach((tr) => tr.stop())
          void ctx.close().catch(() => undefined)
          return
        }
        const node = new AudioWorkletNode(ctx, 'mic-capture', {
          numberOfInputs: 1,
          numberOfOutputs: 1,
          outputChannelCount: [1],
          channelCount: 1,
          channelCountMode: 'explicit',
          channelInterpretation: 'speakers',
          processorOptions: { targetRate: TARGET_SAMPLE_RATE, frameSamples: FRAME_SAMPLES },
        })
        node.port.onmessage = (ev: MessageEvent): void => {
          const data = ev.data
          if (data instanceof Int16Array) flushPcm(data)
          else if (data instanceof ArrayBuffer) flushPcm(new Int16Array(data))
        }
        source.connect(node)
        node.connect(gain)
        gain.connect(ctx.destination)
        captureRef.current = { kind: 'worklet', ctx, stream, source, node, gain }
        attached = true
      } catch {
        /* worklet 不可用（老环境/测试）：退回 ScriptProcessor */
      }
    }
    if (!attached) {
      const processor = ctx.createScriptProcessor(2048, 1, 1)
      const ratio = ctx.sampleRate / TARGET_SAMPLE_RATE
      processor.onaudioprocess = (ev: AudioProcessingEvent): void => {
        if (!micOnRef.current) return
        const input = ev.inputBuffer.getChannelData(0)
        const outLen = Math.max(1, Math.floor(input.length / ratio))
        const out = new Int16Array(outLen)
        for (let i = 0; i < outLen; i++) {
          const start = Math.floor(i * ratio)
          const end = Math.min(input.length, Math.floor((i + 1) * ratio))
          let sum = 0
          for (let j = start; j < end; j++) sum += input[j]
          const s = end > start ? sum / (end - start) : input[start] ?? 0
          const clamped = Math.max(-1, Math.min(1, s))
          out[i] = clamped < 0 ? clamped * 0x8000 : clamped * 0x7fff
        }
        flushPcm(out)
      }
      source.connect(processor)
      processor.connect(gain)
      gain.connect(ctx.destination)
      captureRef.current = { kind: 'script', ctx, stream, source, processor, gain }
    }
    const ok = await connPromise
    if (!ok || !micOnRef.current || gen !== captureGenRef.current) {
      if (gen === captureGenRef.current) stopCapture(false)
      return
    }
    if (!activateInput()) {
      const msg = t('voice.connectFailed')
      useVoiceStore.getState().setRealtimeStatus(sessionId, 'error', msg)
      setLocalError(msg)
      if (gen === captureGenRef.current) stopCapture(false)
    }
  }, [activateInput, connect, flushPcm, stopCapture, t])

  const onStop = useCallback((): void => {
    if (!activeSessionId) return
    if (micOnRef.current) {
      micOnRef.current = false
      setMicOn(false)
      stopCapture(true, 'mute', true)
    }
    sendWS('voice.response.stop', { reason: 'user_stop' })
    stopPlayback('user_stop', true)
    useVoiceStore.getState().setRealtimeStatus(activeSessionId, 'interrupted')
  }, [activeSessionId, sendWS, stopCapture, stopPlayback])

  const startMic = useCallback(async (): Promise<void> => {
    if (!activeSessionId || micOnRef.current) return
    micOnRef.current = true
    armingRef.current = true
    prerollRef.current = []
    prerollSamplesRef.current = 0
    setMicOn(true)
    setLocalError(undefined)
    await startCapture(activeSessionId)
    if (!micOnRef.current) return
    if (!captureRef.current) {
      micOnRef.current = false
      armingRef.current = false
      setMicOn(false)
      setCaptureLive(false)
      return
    }
    activateInput()
  }, [activeSessionId, activateInput, startCapture])

  const stopMic = useCallback((): void => {
    if (!micOnRef.current) return
    micOnRef.current = false
    setMicOn(false)
    stopCapture(true, 'mute', true)
  }, [stopCapture])

  const toggleMic = useCallback((): void => {
    if (micOnRef.current) stopMic()
    else void startMic()
  }, [startMic, stopMic])

  const disconnect = useCallback((): void => {
    micOnRef.current = false
    setMicOn(false)
    stopCaptureRef.current(false)
    stopPlayback('disconnect', false)
    closeWS()
    void bridge?.voiceReleaseOwner?.()
  }, [closeWS, stopPlayback])

  // 连续语音模式：一轮回答结束 / 空闲后自动开启下一段输入（直到用户静音）。
  // 开了 barge-in 时播报期（speaking/thinking）也保持输入在线——服务端要靠这段
  // 麦克风做关键字打断检测（voice.barge_in）；半双工时服务端仍会丢弃这些帧。
  useEffect(() => {
    if (!micOn || !activeSessionId) return
    if (!captureRef.current || inputActiveRef.current) return
    if (status === 'ready' || status === 'idle' || status === 'interrupted') {
      activateInput()
    } else if (bargeIn && (status === 'speaking' || status === 'thinking' || status === 'transcribing')) {
      // transcribing 也保持输入在线：端点后到终稿之间（ASR 200-300ms）不再断流，
      // 用户停顿后接着说不会丢句；服务端把新输入当下一轮（不取消正在转写的轮）。
      activateInput()
    }
  }, [micOn, activeSessionId, status, bargeIn, activateInput])

  // 切会话：停采集/播放/WS，避免音频串台。
  useEffect(() => {
    const deadResponses = deadResponsesRef.current
    return () => {
      micOnRef.current = false
      setMicOn(false)
      stopCapture(false)
      stopPlayback('session_switch', false)
      closeWS()
      void bridge?.voiceReleaseOwner?.()
      currentGenRef.current = 0
      deadResponses.clear()
      baseResponseRef.current = null
      responseBaseMsRef.current = 0
      needsResumeRef.current = false
      pttEndedAtRef.current = null
      firstChunkAtRef.current = null
      firstChunkResponseRef.current = null
      firstPlayResponseRef.current = null
    }
  }, [activeSessionId, closeWS, stopCapture, stopPlayback])

  useEffect(() => {
    return () => {
      micOnRef.current = false
      stopCapture(false)
      stopPlayback('unmount', false)
      closeWS()
      void bridge?.voiceReleaseOwner?.()
    }
  }, [closeWS, stopCapture, stopPlayback])

  // 另一窗口接管语音传输（voice:owner-lost）：立即停采集/播放并关闭本窗口 WS。
  useEffect(() => {
    const api = bridge
    if (!api?.onVoiceOwnerLost) return
    return api.onVoiceOwnerLost(() => {
      ownerLostRef.current = true
      micOnRef.current = false
      setMicOn(false)
      stopCaptureRef.current(false)
      stopPlayback('owner_lost', false)
      closeWS()
      const msg = t('voice.takenOver')
      setLocalError(msg)
      if (activeSessionId) {
        useVoiceStore.getState().setRealtimeStatus(activeSessionId, 'idle', msg)
      }
    })
  }, [activeSessionId, closeWS, stopPlayback, t])

  // 关闭实时语音模式时立即静音并停止采集。
  useEffect(() => {
    if (enabled) return
    micOnRef.current = false
    setMicOn(false)
    if (captureRef.current) stopCapture(false)
    stopPlayback('disabled', false)
    closeWS()
    void bridge?.voiceReleaseOwner?.()
  }, [enabled, closeWS, stopCapture, stopPlayback])

  // Leaving realtime_voice mode tears down the bridge voice session explicitly.
  useEffect(() => {
    const prev = prevEnabledRef.current
    prevEnabledRef.current = enabled
    if (prev && !enabled && activeSessionId) {
      void api.closeSession(activeSessionId, workspace)
    }
  }, [enabled, activeSessionId, workspace, api])

  return {
    status,
    transcript,
    error,
    rt,
    connecting,
    localError,
    canStop: status === 'speaking' || status === 'thinking' || status === 'listening' || status === 'transcribing',
    onStop,
    micOn,
    captureLive,
    toggleMic,
    disconnect,
  }
}

