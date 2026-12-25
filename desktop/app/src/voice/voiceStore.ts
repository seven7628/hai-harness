import { create } from 'zustand'

// 语音渲染层状态：
//   · speech（P1 text_speech）：voice_event(kind=speech) 的 Task/Segment 投影；
//   · realtime（P2 realtime_voice）：voice_event(kind=voice/*) 与本地 WS 控制帧的会话投影。
// 与 useAppStore 分开，避免 dispatchEvent 与播放器互相 import 形成环。

export interface SpeechAudioRefView {
  sha256: string
  mime: string
  bytes?: number
  duration_ms?: number
  alt?: string
}

export type SpeechSegmentStatus =
  | 'pending'
  | 'synthesizing'
  | 'ready'
  | 'playing'
  | 'played'
  | 'failed'
  | 'cancelled'

export interface SpeechSegmentView {
  id: string
  sequence: number
  text: string
  normalizedText?: string
  audioRef?: SpeechAudioRefView
  durationMs?: number
  status: SpeechSegmentStatus
  errorCode?: string
  errorMessage?: string
}

export interface SpeechTaskView {
  id: string
  responseId: string
  generation?: number
  status: string // created | running | completed | partial_completed | failed | cancelled
  segments: Record<string, SpeechSegmentView>
  order: string[]
  errorCode?: string
  errorMessage?: string
  updatedAt: number
}

export type RealtimeVoiceStatus =
  | 'idle'
  | 'connecting'
  | 'ready'
  | 'listening'
  | 'transcribing'
  | 'thinking'
  | 'speaking'
  | 'interrupted'
  | 'error'

export interface RealtimeChunkView {
  id: string
  sequence: number
  text: string
  status: string
  durationMs: number
  playedMs: number
  errorCode?: string
}

export type LatencyStageKind = 'measured' | 'estimated' | 'setting'

export interface LatencyStageView {
  key: string
  durationMs: number
  startMs: number
  endMs: number
  kind: LatencyStageKind
  detail?: string
}

export interface LatencyTraceView {
  turnId?: string
  inputId?: string
  responseId?: string
  generation?: number
  status: string
  anchor: string
  endpointReason?: string
  serverTotalMs: number
  stages: LatencyStageView[]
  settings?: Record<string, number>
  providers?: Record<string, string>
  updatedAt?: string
  // 客户端本机测量（收到首块 → 开始播放 / PTT 松开 → 开始播放）
  clientWaitMs?: number
  clientTotalMs?: number
}

export interface RealtimeVoiceState {
  voiceSessionId?: string
  instanceEpoch?: number
  wsUrl?: string
  ticket?: string
  connected: boolean
  status: RealtimeVoiceStatus
  transcriptPartial: string
  transcriptFinal: string
  turnId?: string
  // 当前轮类型：'user'（用户语音）| 'background_report'（后台任务完成后的口头汇报，
  // 没有用户转写；由 voice.turn.started{kind} 标记）。
  turnKind?: string
  // 后台任务（voice.background.task / background_report 轮）投影：task_id → 状态。
  backgroundTaskId?: string
  backgroundTaskName?: string
  backgroundTasks?: Record<string, { taskId: string; name: string; phase: string; status?: string; turnId?: string }>
  // 归属门忽略原因（voice.turn.ignored：echo/low_confidence/backchannel/ambient）。
  ignoredReason?: string
  responseId?: string
  generation: number
  playbackEpoch: number
  chunks: Record<string, RealtimeChunkView>
  chunkOrder: string[]
  error?: string
  lastServerSequence: number
  seenSequences: number[]
  bargeIn: boolean
  endpointing?: Record<string, unknown>
  latency?: LatencyTraceView
  latencyHistory: LatencyTraceView[]
}

export interface SpeechSessionView {
  tasks: Record<string, SpeechTaskView>
  taskOrder: string[]
  activeTaskId?: string
  error?: string
  realtime: RealtimeVoiceState
}

interface VoiceStoreState {
  sessions: Record<string, SpeechSessionView>
  applyVoiceEvent: (sessionId: string, kind: string, ev: Record<string, unknown>) => void
  applyVoiceEnvelope: (sessionId: string, env: Record<string, unknown>) => void
  applyVoiceControl: (sessionId: string, type: string, payload: Record<string, unknown>, generation?: number, serverSequence?: number) => void
  recordRealtimePlaybackLatency: (sessionId: string, patch: {
    responseId?: string
    generation?: number
    clientWaitMs?: number
    clientTotalMs?: number
  }) => void
  setRealtimeConnection: (sessionId: string, patch: Partial<RealtimeVoiceState>) => void
  setRealtimeStatus: (sessionId: string, status: RealtimeVoiceStatus, error?: string) => void
  setSegmentStatus: (sessionId: string, taskId: string, segmentId: string, status: SpeechSegmentStatus, error?: string) => void
  setSessionError: (sessionId: string, error?: string) => void
  clearSession: (sessionId: string) => void
}

const SPEECH_EVENT_TYPES = new Set([
  'speech.task.created',
  'speech.task.started',
  'speech.task.completed',
  'speech.task.partial_completed',
  'speech.task.failed',
  'speech.task.cancelled',
  'speech.segment.created',
  'speech.segment.synthesizing',
  'speech.segment.ready',
  'speech.segment.failed',
  'speech.segment.cancelled',
])

function asRecord(v: unknown): Record<string, unknown> | undefined {
  return v && typeof v === 'object' && !Array.isArray(v) ? (v as Record<string, unknown>) : undefined
}

function str(v: unknown): string {
  return typeof v === 'string' ? v : ''
}

function num(v: unknown): number | undefined {
  return typeof v === 'number' && Number.isFinite(v) ? v : undefined
}

export function emptyRealtime(): RealtimeVoiceState {
  return {
    connected: false,
    status: 'idle',
    transcriptPartial: '',
    transcriptFinal: '',
    generation: 0,
    playbackEpoch: 0,
    chunks: {},
    chunkOrder: [],
    lastServerSequence: 0,
    seenSequences: [],
    bargeIn: false,
    latencyHistory: [],
  }
}

function ensureSession(s: VoiceStoreState, sessionId: string): SpeechSessionView {
  return s.sessions[sessionId] ?? { tasks: {}, taskOrder: [], realtime: emptyRealtime() }
}

function ensureTask(session: SpeechSessionView, taskId: string, responseId: string, generation?: number): SpeechTaskView {
  const existing = session.tasks[taskId]
  if (existing) {
    if (responseId && !existing.responseId) existing.responseId = responseId
    if (generation != null && existing.generation == null) existing.generation = generation
    return { ...existing }
  }
  return {
    id: taskId,
    responseId,
    generation,
    status: 'created',
    segments: {},
    order: [],
    updatedAt: Date.now(),
  }
}

function cloneLatencyTrace(t?: LatencyTraceView): LatencyTraceView | undefined {
  if (!t) return undefined
  return {
    ...t,
    stages: (t.stages ?? []).map((s) => ({ ...s })),
    ...(t.settings ? { settings: { ...t.settings } } : {}),
    ...(t.providers ? { providers: { ...t.providers } } : {}),
  }
}

function cloneRealtime(rt: RealtimeVoiceState | undefined): RealtimeVoiceState {
  const base = rt ?? emptyRealtime()
  return {
    ...base,
    chunks: { ...base.chunks },
    chunkOrder: [...base.chunkOrder],
    seenSequences: [...(base.seenSequences ?? [])],
    latency: cloneLatencyTrace(base.latency),
    latencyHistory: (base.latencyHistory ?? []).map((t) => cloneLatencyTrace(t)).filter((t): t is LatencyTraceView => Boolean(t)),
  }
}

function parseLatency(raw: Record<string, unknown> | undefined): LatencyTraceView | undefined {
  if (!raw) return undefined
  const stagesRaw = Array.isArray(raw.stages) ? raw.stages : []
  const stages: LatencyStageView[] = []
  for (const item of stagesRaw) {
    const r = asRecord(item)
    if (!r) continue
    const key = str(r.key)
    if (!key) continue
    const kindRaw = str(r.kind)
    const kind: LatencyStageKind = kindRaw === 'estimated' ? 'estimated' : kindRaw === 'setting' ? 'setting' : 'measured'
    const durationMs = Math.max(0, num(r.duration_ms) ?? 0)
    const startMs = Math.max(0, num(r.start_ms) ?? 0)
    const endMs = Math.max(startMs, num(r.end_ms) ?? startMs + durationMs)
    stages.push({
      key,
      durationMs,
      startMs,
      endMs,
      kind,
      ...(str(r.detail) ? { detail: str(r.detail) } : {}),
    })
  }
  const settings: Record<string, number> = {}
  const settingsRaw = asRecord(raw.settings)
  if (settingsRaw) {
    for (const [k, v] of Object.entries(settingsRaw)) {
      const n = num(v)
      if (n != null) settings[k] = n
    }
  }
  const providers: Record<string, string> = {}
  const providersRaw = asRecord(raw.providers)
  if (providersRaw) {
    for (const [k, v] of Object.entries(providersRaw)) {
      const s = str(v)
      if (s) providers[k] = s
    }
  }
  return {
    ...(str(raw.turn_id) ? { turnId: str(raw.turn_id) } : {}),
    ...(str(raw.input_id) ? { inputId: str(raw.input_id) } : {}),
    ...(str(raw.response_id) ? { responseId: str(raw.response_id) } : {}),
    ...(num(raw.generation) != null ? { generation: num(raw.generation) } : {}),
    status: str(raw.status) || 'measuring',
    anchor: str(raw.anchor) || 'speech_end',
    ...(str(raw.endpoint_reason) ? { endpointReason: str(raw.endpoint_reason) } : {}),
    serverTotalMs: Math.max(0, num(raw.server_total_ms) ?? 0),
    stages,
    ...(Object.keys(settings).length > 0 ? { settings } : {}),
    ...(Object.keys(providers).length > 0 ? { providers } : {}),
    ...(str(raw.updated_at) ? { updatedAt: str(raw.updated_at) } : {}),
  }
}

export function latencyKey(t?: LatencyTraceView): string {
  if (!t) return ''
  if (t.turnId) return `turn:${t.turnId}`
  if (t.responseId) return `resp:${t.responseId}:${t.generation ?? 0}`
  return ''
}

function latencyMatches(a: LatencyTraceView, b: LatencyTraceView): boolean {
  if (a.turnId && b.turnId) return a.turnId === b.turnId
  if (a.responseId && b.responseId) {
    return a.responseId === b.responseId && (!a.generation || !b.generation || a.generation === b.generation)
  }
  if (!a.responseId || !b.responseId) {
    // Client-only skeleton may merge into the current measuring trace (which
    // may not have a response id yet); otherwise two uncorrelated traces are
    // kept apart.
    if (!a.turnId && !b.turnId) return true
    if (!a.responseId && !b.turnId) return true
    if (!b.responseId && !a.turnId) return true
    return false
  }
  return false
}

function mergeLatency(prev: LatencyTraceView | undefined, next: LatencyTraceView): LatencyTraceView {
  const base = prev && latencyMatches(prev, next) ? prev : undefined
  const merged: LatencyTraceView = { ...(base ?? {}), ...next }
  if (base) {
    if (next.clientWaitMs == null && base.clientWaitMs != null) merged.clientWaitMs = base.clientWaitMs
    if (next.clientTotalMs == null && base.clientTotalMs != null) merged.clientTotalMs = base.clientTotalMs
    if ((!next.stages || next.stages.length === 0) && base.stages?.length) {
      merged.stages = base.stages
      if (next.serverTotalMs === 0) merged.serverTotalMs = base.serverTotalMs
    }
    if (!next.settings && base.settings) merged.settings = base.settings
    if (!next.providers && base.providers) merged.providers = base.providers
    if (next.status === 'measuring' && base.status && base.status !== 'measuring') merged.status = base.status
  }
  return merged
}

function upsertLatency(rt: RealtimeVoiceState, incoming: LatencyTraceView, fromClient = false): void {
  const history = (rt.latencyHistory ?? []).map((t) => cloneLatencyTrace(t)).filter((t): t is LatencyTraceView => Boolean(t))
  const current = rt.latency
  const matchesCurrent = Boolean(current && latencyMatches(current, incoming))
  if (matchesCurrent && current) {
    const merged = mergeLatency(current, incoming)
    rt.latency = merged
    const idx = history.findIndex((h) => latencyMatches(h, merged))
    if (idx >= 0) history[idx] = mergeLatency(history[idx], merged)
    else history.push(cloneLatencyTrace(merged)!)
  } else if (fromClient) {
    const idx = history.findIndex((h) => latencyMatches(h, incoming))
    if (idx >= 0) {
      history[idx] = mergeLatency(history[idx], incoming)
    } else if (!current || !current.responseId) {
      const merged = mergeLatency(current, incoming)
      rt.latency = merged
      history.push(cloneLatencyTrace(merged)!)
    }
  } else {
    const idx = history.findIndex((h) => latencyMatches(h, incoming))
    const merged = idx >= 0 ? mergeLatency(history[idx], incoming) : cloneLatencyTrace(incoming)!
    rt.latency = merged
    if (idx >= 0) history[idx] = merged
    else history.push(cloneLatencyTrace(merged)!)
  }
  if (history.length > 12) history.splice(0, history.length - 12)
  rt.latencyHistory = history
}

// 新 VoiceSession 的 server_sequence 从 1 重新开始；旧去重表/快照必须清掉，
// 否则新会话的 ready/transcript/chunk 全会被当作重复事件丢弃。
function resetRealtimeSessionState(rt: RealtimeVoiceState): void {
  rt.seenSequences = []
  rt.lastServerSequence = 0
  rt.generation = 0
  rt.responseId = undefined
  rt.turnId = undefined
  rt.transcriptPartial = ''
  rt.transcriptFinal = ''
  rt.chunks = {}
  rt.chunkOrder = []
  rt.error = undefined
  rt.latency = undefined
  rt.latencyHistory = []
}

function fenceRealtimeSession(rt: RealtimeVoiceState, type: string, payload: Record<string, unknown>): void {
  if (type === 'voice.session.ready') {
    const sid = str(payload.voice_session_id)
    if (sid && rt.voiceSessionId && sid !== rt.voiceSessionId) {
      resetRealtimeSessionState(rt)
      rt.voiceSessionId = sid
    }
    return
  }
  if (type === 'voice.session.closed') {
    resetRealtimeSessionState(rt)
    rt.voiceSessionId = undefined
  }
}

function realtimeStatusAfterTurnCompleted(
  current: RealtimeVoiceStatus,
  payload: Record<string, unknown>,
): { status: RealtimeVoiceStatus; error?: string } {
  const st = str(payload.status)
  if (st === 'interrupted') return { status: 'interrupted' }
  if (st === 'failed') return { status: 'error', error: str(payload.reason) || str(payload.message) || '语音轮次失败' }
  if (st === 'cancelled') return { status: 'ready' }
  if (current === 'thinking' || current === 'transcribing' || current === 'listening') return { status: 'ready' }
  return { status: current }
}

function applySnapshotToRealtime(rt: RealtimeVoiceState, snap: Record<string, unknown>): void {
  const g = num(snap.generation)
  if (g != null) rt.generation = g
  const sid = str(snap.voice_session_id)
  if (sid) rt.voiceSessionId = sid
  const activeTurnId = str(snap.active_turn_id)
  const turns = Array.isArray(snap.turns) ? snap.turns : []
  let turn: Record<string, unknown> | undefined
  for (const item of turns) {
    const tr = asRecord(item)
    if (tr && str(tr.id) === activeTurnId) turn = tr
  }
  if (!turn && turns.length > 0) turn = asRecord(turns[turns.length - 1])
  for (const item of turns) {
    const tr = asRecord(item)
    if (!tr) continue
    const lat = parseLatency(asRecord(tr.latency))
    if (lat) upsertLatency(rt, lat)
  }
  const transcript = asRecord(turn?.transcript)
  if (transcript && str(transcript.text)) {
    rt.transcriptFinal = str(transcript.text)
    rt.transcriptPartial = ''
  }
  const activeRespId = str(snap.active_response_id)
  const responses = Array.isArray(snap.responses) ? snap.responses : []
  let resp: Record<string, unknown> | undefined
  for (const item of responses) {
    const rr = asRecord(item)
    if (rr && str(rr.id) === activeRespId) resp = rr
  }
  if (!resp && activeRespId) {
    for (const item of responses) {
      const rr = asRecord(item)
      if (rr && str(rr.response_id) === activeRespId) resp = rr
    }
  }
  if (resp) {
    rt.responseId = str(resp.id) || str(resp.response_id) || rt.responseId
    const chunks = Array.isArray(resp.chunks) ? resp.chunks : []
    const nextChunks: Record<string, RealtimeChunkView> = {}
    const order: string[] = []
    for (const item of chunks) {
      const ch = asRecord(item)
      if (!ch) continue
      const id = str(ch.id) || str(ch.chunk_id)
      if (!id) continue
      const seq = num(ch.sequence) ?? num(ch.chunk_seq) ?? 0
      nextChunks[id] = {
        id,
        sequence: seq,
        text: str(ch.speak_text) || str(ch.text) || '',
        status: str(ch.status) || 'ready',
        durationMs: num(ch.duration_ms) ?? 0,
        playedMs: num(ch.played_ms) ?? 0,
        ...(str(ch.error_code) ? { errorCode: str(ch.error_code) } : {}),
      }
      order.push(id)
    }
    order.sort((a, b) => (nextChunks[a]?.sequence ?? 0) - (nextChunks[b]?.sequence ?? 0))
    rt.chunks = nextChunks
    rt.chunkOrder = order
  }
}

function applyControl(rt: RealtimeVoiceState, type: string, payload: Record<string, unknown>, generation?: number): void {
  const gen = num(generation) ?? num(payload.generation)
  switch (type) {
    case 'voice.session.ready': {
      rt.connected = true
      rt.status = 'ready'
      rt.error = undefined
      rt.voiceSessionId = str(payload.voice_session_id) || rt.voiceSessionId
      rt.instanceEpoch = num(payload.instance_epoch) ?? rt.instanceEpoch
      rt.bargeIn = payload.barge_in === true
      const ep = asRecord(payload.endpointing)
      if (ep) rt.endpointing = ep
      break
    }
    case 'voice.session.resumed': {
      rt.connected = true
      rt.status = 'ready'
      rt.error = undefined
      const snap = asRecord(payload.snapshot)
      if (snap) applySnapshotToRealtime(rt, snap)
      break
    }
    case 'voice.session.resync_required': {
      rt.connected = true
      rt.status = 'ready'
      rt.error = str(payload.reason) || 'resync_required'
      rt.transcriptPartial = ''
      rt.transcriptFinal = ''
      rt.responseId = undefined
      rt.chunks = {}
      rt.chunkOrder = []
      const snap = asRecord(payload.snapshot)
      if (snap) applySnapshotToRealtime(rt, snap)
      break
    }
    case 'voice.session.suspended':
      rt.connected = false
      rt.status = 'idle'
      break
    case 'voice.session.closed':
      rt.connected = false
      rt.status = 'idle'
      break
    case 'voice.session.failed':
      rt.connected = false
      rt.status = 'error'
      rt.error = str(payload.reason) || '语音会话失败'
      break
    case 'voice.input.accepted':
      if (rt.status === 'idle' || rt.status === 'ready' || rt.status === 'interrupted') rt.status = 'listening'
      rt.error = undefined
      break
    case 'voice.speech.started':
      rt.status = 'listening'
      rt.turnId = str(payload.turn_id) || rt.turnId
      rt.turnKind = 'user'
      rt.backgroundTaskId = undefined
      rt.backgroundTaskName = undefined
      rt.ignoredReason = undefined
      rt.transcriptPartial = ''
      rt.transcriptFinal = ''
      rt.error = undefined
      break
    case 'voice.speech.ended':
      // 不清 transcriptPartial：endpointing 判定结束到 voice.transcript.final 之间还有一段
      // ASR 时延（本地 0.3-0.6s），这段里保留最后一段增量文本，输入框/气泡才不会先清空再
      // 蹦出终稿（闪一下）。终稿由 final 清 partial，放弃的回合由 turn.cancelled 清。
      rt.status = 'transcribing'
      break
    case 'voice.transcript.partial': {
      // 说话中的增量转写（Go actor 每 ~600ms 发一次）：只做回显，不改状态、不动终稿；
      // 终稿仍由 voice.transcript.final 落（它会把 partial 清空）。
      const text = str(payload.text)
      if (!text) break
      rt.transcriptPartial = text
      break
    }
    case 'voice.transcript.final':
      rt.status = 'thinking'
      rt.turnId = str(payload.turn_id) || rt.turnId
      rt.turnKind = 'user'
      rt.backgroundTaskId = undefined
      rt.backgroundTaskName = undefined
      rt.ignoredReason = undefined
      rt.transcriptFinal = str(payload.text)
      rt.transcriptPartial = ''
      rt.error = undefined
      break
    case 'voice.turn.started': {
      rt.turnId = str(payload.turn_id) || rt.turnId
      const kind = str(payload.kind)
      if (kind === 'background_report') {
        // 后台任务完成后的口头汇报轮：无用户转写，直接进入处理/播报。
        rt.turnKind = 'background_report'
        rt.backgroundTaskId = str(payload.task_id) || rt.backgroundTaskId
        rt.backgroundTaskName = str(payload.task_name) || rt.backgroundTaskName
        rt.transcriptPartial = ''
        rt.transcriptFinal = ''
        rt.ignoredReason = undefined
        rt.status = 'thinking'
        rt.error = undefined
      } else {
        rt.turnKind = 'user'
        rt.backgroundTaskId = undefined
        rt.backgroundTaskName = undefined
      }
      break
    }
    case 'voice.background.task': {
      const taskId = str(payload.task_id)
      if (!taskId) break
      const prev = rt.backgroundTasks?.[taskId]
      const next = {
        taskId,
        name: str(payload.task_name) || prev?.name || taskId,
        phase: str(payload.phase) || prev?.phase || '',
        status: str(payload.status) || prev?.status,
        turnId: str(payload.turn_id) || prev?.turnId,
      }
      rt.backgroundTasks = { ...(rt.backgroundTasks ?? {}), [taskId]: next }
      if (next.phase === 'submitting' && next.turnId) {
        rt.backgroundTaskId = taskId
        rt.backgroundTaskName = next.name
      }
      break
    }
    case 'voice.turn.ignored':
      // 归属门过滤（回声/低置信度/附和词/非对己）：不提交 LLM，清掉回显等下一句。
      rt.status = 'ready'
      rt.transcriptPartial = ''
      rt.transcriptFinal = ''
      rt.ignoredReason = str(payload.reason) || 'ignored'
      rt.error = undefined
      break
    case 'voice.turn.committed':
      rt.status = 'thinking'
      rt.turnId = str(payload.turn_id) || rt.turnId
      rt.turnKind = 'user'
      if (str(payload.text)) rt.transcriptFinal = str(payload.text)
      rt.error = undefined
      break
    case 'voice.turn.completed': {
      const next = realtimeStatusAfterTurnCompleted(rt.status, payload)
      rt.status = next.status
      if (next.error) rt.error = next.error
      break
    }
    case 'voice.turn.cancelled': {
      rt.status = 'ready'
      rt.transcriptPartial = ''
      const reason = str(payload.reason)
      // 用户静音取消（cancelled）、superseded、归属门忽略都不是错误，不写红色错误态。
      rt.error = reason === 'no_speech' ? '未识别到语音' : reason && reason !== 'superseded' && reason !== 'cancelled' && reason !== 'user_stop' && !reason.startsWith('ignored:') ? reason : undefined
      break
    }
    case 'voice.turn.failed':
      rt.status = 'error'
      rt.error = str(payload.message) || str(payload.reason) || '语音处理失败'
      break
    case 'voice.latency': {
      const raw = asRecord(payload.latency) ?? payload
      const trace = parseLatency(raw)
      if (trace) upsertLatency(rt, trace)
      break
    }
    case 'voice.response.started':
      rt.status = 'thinking'
      rt.responseId = str(payload.response_id) || rt.responseId
      if (gen != null && gen > 0) rt.generation = gen
      rt.chunks = {}
      rt.chunkOrder = []
      rt.error = undefined
      break
    case 'voice.response.chunk': {
      const id = str(payload.chunk_id)
      if (!id) break
      const seq = num(payload.chunk_seq) ?? 0
      const existing = rt.chunks[id]
      rt.chunks[id] = {
        id,
        sequence: seq,
        text: str(payload.text) || existing?.text || '',
        status: 'ready',
        durationMs: num(payload.duration_ms) ?? existing?.durationMs ?? 0,
        playedMs: existing?.playedMs ?? 0,
      }
      if (!rt.chunkOrder.includes(id)) rt.chunkOrder.push(id)
      rt.status = 'speaking'
      rt.responseId = str(payload.response_id) || rt.responseId
      if (gen != null && gen > 0) rt.generation = gen
      break
    }
    case 'voice.response.chunk.updated': {
      const id = str(payload.chunk_id)
      if (!id) break
      const existing = rt.chunks[id] ?? { id, sequence: num(payload.chunk_seq) ?? 0, text: '', status: 'ready', durationMs: 0, playedMs: 0 }
      rt.chunks[id] = {
        ...existing,
        status: str(payload.status) || existing.status,
        playedMs: num(payload.played_ms) ?? existing.playedMs,
        durationMs: num(payload.duration_ms) ?? existing.durationMs,
        errorCode: str(payload.error_code) || existing.errorCode,
      }
      if (!rt.chunkOrder.includes(id)) rt.chunkOrder.push(id)
      if (rt.chunks[id].status === 'playing') rt.status = 'speaking'
      break
    }
    case 'voice.barge_in':
      // 用户在播报期用关键字打断：上一句的增量字幕立刻清掉，接下来是新的一句。
      rt.transcriptPartial = ''
      break
    case 'voice.response.interrupted':
      rt.status = 'interrupted'
      rt.responseId = str(payload.response_id) || rt.responseId
      if (gen != null && gen > 0) rt.generation = gen
      rt.chunks = {}
      rt.chunkOrder = []
      break
    case 'voice.response.ended': {
      const reason = str(payload.reason)
      if (reason === 'failed') {
        rt.status = 'error'
        rt.error = str(payload.code) || '语音播报失败'
      } else if (reason === 'interrupted') {
        rt.status = 'interrupted'
      } else {
        if (rt.status === 'speaking' || rt.status === 'thinking') rt.status = 'ready'
      }
      break
    }
    case 'voice.response.failed':
      rt.status = 'error'
      rt.error = str(payload.error) || str(payload.code) || '语音响应失败'
      break
    case 'voice.error':
      rt.error = str(payload.message) || str(payload.code) || '语音错误'
      if (str(payload.code) !== 'mic_ignored_during_playback') rt.status = 'error'
      break
    default:
      break
  }
}

export const useVoiceStore = create<VoiceStoreState>((set) => ({
  sessions: {},

  applyVoiceEvent: (sessionId, kind, ev) =>
    set((state) => {
      const session = { ...ensureSession(state, sessionId) }
      const evType = str(ev.type)
      // 实时语音控制事件：桥把 kind 映射为 session/transcript/turn/response/chunk/playback/error，
      // payload 里带真实 voice.* 类型；统一按 ev.type 识别，kind='voice' 也兼容。
      if (kind === 'voice' || (kind !== 'speech' && evType.startsWith('voice.'))) {
        const seq = num(ev.server_sequence)
        const payload = asRecord(ev.payload) ?? {}
        const gen = num(ev.generation)
        const rt = cloneRealtime(session.realtime)
        fenceRealtimeSession(rt, evType, payload)
        if (seq != null && seq > 0) {
          if (rt.seenSequences.includes(seq)) return state
          rt.seenSequences = [...rt.seenSequences, seq].slice(-512)
          if (seq > rt.lastServerSequence) rt.lastServerSequence = seq
        }
        applyControl(rt, evType, payload, gen)
        return { sessions: { ...state.sessions, [sessionId]: { ...session, realtime: rt } } }
      }
      if (kind === 'error') {
        const msg = str(ev.message) || str(ev.error) || '语音播报错误'
        return { sessions: { ...state.sessions, [sessionId]: { ...session, error: msg } } }
      }
      if (kind !== 'speech') return state
      const type = str(ev.type)
      if (!SPEECH_EVENT_TYPES.has(type)) return state
      const inner = asRecord(ev.payload) ?? {}
      const taskId = str(ev.speech_task_id) || str(inner.speech_task_id) || str(ev.task_id)
      if (!taskId) return state
      const responseId = str(ev.response_id) || str(inner.response_id)
      const generation = num(ev.generation) ?? num(inner.generation)
      const task = ensureTask(session, taskId, responseId, generation)
      const segments = { ...task.segments }
      const order = [...task.order]
      const segId = str(ev.segment_id) || str(inner.segment_id)
      const seq = num(ev.sequence) ?? num(inner.sequence) ?? 0
      const now = Date.now()
      let next: SpeechTaskView = { ...task, updatedAt: now }
      const upsertSegment = (patch: Partial<SpeechSegmentView> & { id: string }) => {
        const cur = segments[patch.id] ?? {
          id: patch.id,
          sequence: patch.sequence ?? seq,
          text: patch.text ?? '',
          status: 'pending' as SpeechSegmentStatus,
        }
        segments[patch.id] = { ...cur, ...patch }
        if (!order.includes(patch.id)) order.push(patch.id)
      }
      switch (type) {
        case 'speech.task.created':
          next = { ...next, status: 'created' }
          session.activeTaskId = taskId
          session.error = undefined
          break
        case 'speech.task.started':
          next = { ...next, status: 'running' }
          session.error = undefined
          break
        case 'speech.segment.created':
          if (segId) {
            upsertSegment({
              id: segId,
              sequence: seq,
              text: str(inner.text),
              normalizedText: str(inner.normalized_text) || undefined,
              status: 'pending',
            })
          }
          break
        case 'speech.segment.synthesizing':
          if (segId) upsertSegment({ id: segId, sequence: seq, status: 'synthesizing' })
          break
        case 'speech.segment.ready':
          if (segId) {
            const ref = asRecord(inner.audio_ref)
            upsertSegment({
              id: segId,
              sequence: seq,
              text: str(inner.text) || segments[segId]?.text || '',
              status: 'ready',
              audioRef: ref
                ? {
                    sha256: str(ref.sha256),
                    mime: str(ref.mime),
                    bytes: num(ref.bytes),
                    duration_ms: num(ref.duration_ms),
                    alt: str(ref.alt) || undefined,
                  }
                : undefined,
              durationMs: num(inner.duration_ms),
            })
          }
          break
        case 'speech.segment.failed':
          if (segId) {
            upsertSegment({
              id: segId,
              sequence: seq,
              text: str(inner.text) || segments[segId]?.text || '',
              status: 'failed',
              errorCode: str(inner.error_code) || undefined,
              errorMessage: str(inner.message) || undefined,
            })
            next.errorCode = str(inner.error_code) || next.errorCode
            next.errorMessage = str(inner.message) || next.errorMessage
          }
          break
        case 'speech.segment.cancelled':
          if (segId) upsertSegment({ id: segId, sequence: seq, status: 'cancelled' })
          break
        case 'speech.task.completed':
          next = { ...next, status: 'completed' }
          break
        case 'speech.task.partial_completed':
          next = { ...next, status: 'partial_completed' }
          break
        case 'speech.task.failed':
          next = {
            ...next,
            status: 'failed',
            errorCode: str(inner.error_code) || next.errorCode,
            errorMessage: str(inner.message) || next.errorMessage,
          }
          session.error = next.errorMessage || next.errorCode
          break
        case 'speech.task.cancelled':
          next = { ...next, status: 'cancelled' }
          break
        default:
          break
      }
      next = { ...next, segments, order }
      session.tasks = { ...session.tasks, [taskId]: next }
      if (!session.taskOrder.includes(taskId)) session.taskOrder = [...session.taskOrder, taskId]
      return { sessions: { ...state.sessions, [sessionId]: session } }
    }),

  applyVoiceEnvelope: (sessionId, env) => {
    const type = str(env.type)
    if (!type) return
    const payload = asRecord(env.payload) ?? {}
    const generation = num(env.generation)
    const seq = num(env.server_sequence)
    useVoiceStore.getState().applyVoiceControl(sessionId, type, payload, generation, seq)
  },

  applyVoiceControl: (sessionId, type, payload, generation, serverSequence) =>
    set((state) => {
      const session = { ...ensureSession(state, sessionId) }
      const rt = cloneRealtime(session.realtime)
      fenceRealtimeSession(rt, type, payload)
      if (serverSequence != null && serverSequence > 0) {
        if (rt.seenSequences.includes(serverSequence)) return state
        rt.seenSequences = [...rt.seenSequences, serverSequence].slice(-512)
        if (serverSequence > rt.lastServerSequence) rt.lastServerSequence = serverSequence
      }
      applyControl(rt, type, payload, generation)
      return { sessions: { ...state.sessions, [sessionId]: { ...session, realtime: rt } } }
    }),

  recordRealtimePlaybackLatency: (sessionId, patch) =>
    set((state) => {
      const session = { ...ensureSession(state, sessionId) }
      const rt = cloneRealtime(session.realtime)
      const incoming: LatencyTraceView = {
        status: 'measuring',
        anchor: 'speech_end',
        serverTotalMs: 0,
        stages: [],
        ...(patch.responseId ? { responseId: patch.responseId } : {}),
        ...(patch.generation != null ? { generation: patch.generation } : {}),
        ...(patch.clientWaitMs != null ? { clientWaitMs: Math.max(0, Math.round(patch.clientWaitMs)) } : {}),
        ...(patch.clientTotalMs != null ? { clientTotalMs: Math.max(0, Math.round(patch.clientTotalMs)) } : {}),
      }
      upsertLatency(rt, incoming, true)
      return { sessions: { ...state.sessions, [sessionId]: { ...session, realtime: rt } } }
    }),

  setRealtimeConnection: (sessionId, patch) =>
    set((state) => {
      const session = { ...ensureSession(state, sessionId) }
      const prev = cloneRealtime(session.realtime)
      const rt = { ...prev, ...patch }
      // voice_session_create 的 ready 可能先经 stdout voice_event 到达；随后的
      // setRealtimeConnection({connected:false,status:'connecting'}) 不能把它盖回连接中，
      // 否则 WS 上重复 server_sequence 的 ready 会被去重丢弃，状态永久卡 connecting。
      if (
        patch.voiceSessionId &&
        patch.voiceSessionId === prev.voiceSessionId &&
        prev.connected &&
        prev.status === 'ready' &&
        patch.status === 'connecting'
      ) {
        rt.connected = true
        rt.status = 'ready'
      }
      return { sessions: { ...state.sessions, [sessionId]: { ...session, realtime: rt } } }
    }),

  setRealtimeStatus: (sessionId, status, error) =>
    set((state) => {
      const session = { ...ensureSession(state, sessionId) }
      const rt = cloneRealtime(session.realtime)
      rt.status = status
      if (error !== undefined) rt.error = error
      return { sessions: { ...state.sessions, [sessionId]: { ...session, realtime: rt } } }
    }),

  setSegmentStatus: (sessionId, taskId, segmentId, status, error) =>
    set((state) => {
      const session = state.sessions[sessionId]
      const task = session?.tasks[taskId]
      const seg = task?.segments[segmentId]
      if (!session || !task || !seg) return state
      const nextSeg: SpeechSegmentView = {
        ...seg,
        status,
        ...(error ? { errorMessage: error } : {}),
      }
      const nextTask: SpeechTaskView = {
        ...task,
        segments: { ...task.segments, [segmentId]: nextSeg },
        ...(status === 'failed' && error ? { errorMessage: error, errorCode: task.errorCode || 'playback_failed' } : {}),
        updatedAt: Date.now(),
      }
      const nextSession: SpeechSessionView = {
        ...session,
        tasks: { ...session.tasks, [taskId]: nextTask },
        ...(status === 'failed' && error ? { error } : {}),
      }
      return { sessions: { ...state.sessions, [sessionId]: nextSession } }
    }),

  setSessionError: (sessionId, error) =>
    set((state) => {
      const session = { ...ensureSession(state, sessionId), error }
      return { sessions: { ...state.sessions, [sessionId]: session } }
    }),

  clearSession: (sessionId) =>
    set((state) => {
      const next = { ...state.sessions }
      delete next[sessionId]
      return { sessions: next }
    }),
}))
