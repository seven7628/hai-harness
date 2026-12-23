import type { LatencyStageView, LatencyTraceView } from './voiceStore'

export interface LatencyGroupView {
  key: 'listening' | 'replying' | 'delivery'
  rows: LatencyStageView[]
  startMs: number
  endMs: number
  durationMs: number
}

export interface LatencyViewModel {
  rows: LatencyStageView[]
  groups: LatencyGroupView[]
  totalMs: number
  totalKind: 'measured' | 'estimated'
  serverTotalMs: number
  uplinkMs: number
  settings: Array<{ key: string; value: number }>
}

const GROUP_STAGE_KEYS: Array<{ key: LatencyGroupView['key']; stages: string[] }> = [
  { key: 'listening', stages: ['uplink', 'silence_wait', 'asr'] },
  { key: 'replying', stages: ['llm_start', 'first_words', 'first_sentence', 'first_sound'] },
  { key: 'delivery', stages: ['delivery', 'playback_wait'] },
]

const SETTING_KEYS = [
  'silence_ms',
  'speech_start_ms',
  'min_speech_ms',
  'first_segment_length',
  'max_wait_ms',
  'retry_count',
  'streaming',
] as const

function maxStageEnd(stages: LatencyStageView[]): number {
  let end = 0
  for (const s of stages) {
    if (s.endMs > end) end = s.endMs
  }
  return end
}

export function latencyTotalMs(trace?: LatencyTraceView): number {
  if (!trace) return 0
  const server = trace.serverTotalMs > 0 ? trace.serverTotalMs : maxStageEnd(trace.stages ?? [])
  const serverPlusWait = Math.max(0, server + (trace.clientWaitMs ?? 0))
  return Math.max(Math.max(0, trace.clientTotalMs ?? 0), serverPlusWait)
}

export function latencyTotalEstimated(trace?: LatencyTraceView): boolean {
  if (!trace) return true
  const server = trace.serverTotalMs > 0 ? trace.serverTotalMs : maxStageEnd(trace.stages ?? [])
  const serverPlusWait = Math.max(0, server + (trace.clientWaitMs ?? 0))
  return trace.clientTotalMs == null || trace.clientTotalMs < serverPlusWait
}

export function buildLatencyViewModel(trace?: LatencyTraceView): LatencyViewModel {
  const rawStages = trace?.stages ?? []
  const serverTotalMs = trace?.serverTotalMs && trace.serverTotalMs > 0 ? trace.serverTotalMs : maxStageEnd(rawStages)
  const clientWait = trace?.clientWaitMs
  const clientTotal = trace?.clientTotalMs
  const serverPlusWait = serverTotalMs + Math.max(0, clientWait ?? 0)
  // 本机端到端总耗时 = 上行/其他 + 服务端首声 + 本机播放等待。
  // 差值只在两端都有实测、且客户端锚点不早于服务端时才算（估算是为了解释
  // 总耗时，不冒充实测；PTT 停顿后 VAD 先端点时客户端锚点可能偏晚）。
  const uplinkMs = clientTotal != null && clientWait != null && clientTotal >= serverPlusWait
    ? Math.max(0, clientTotal - serverTotalMs - clientWait)
    : 0

  const rows: LatencyStageView[] = []
  if (uplinkMs > 0) {
    rows.push({
      key: 'uplink',
      durationMs: uplinkMs,
      startMs: 0,
      endMs: uplinkMs,
      kind: 'estimated',
    })
  }
  for (const s of rawStages) {
    rows.push({ ...s, startMs: s.startMs + uplinkMs, endMs: s.endMs + uplinkMs })
  }
  if (clientWait != null) {
    const start = uplinkMs + serverTotalMs
    rows.push({
      key: 'playback_wait',
      durationMs: Math.max(0, clientWait),
      startMs: start,
      endMs: start + Math.max(0, clientWait),
      kind: 'measured',
    })
  }

  const groups: LatencyGroupView[] = []
  for (const g of GROUP_STAGE_KEYS) {
    const groupRows: LatencyStageView[] = []
    for (const key of g.stages) {
      const row = rows.find((r) => r.key === key)
      if (row) groupRows.push(row)
    }
    if (groupRows.length === 0) continue
    let start = Number.POSITIVE_INFINITY
    let end = 0
    for (const r of groupRows) {
      if (r.startMs < start) start = r.startMs
      if (r.endMs > end) end = r.endMs
    }
    if (!Number.isFinite(start)) start = 0
    groups.push({ key: g.key, rows: groupRows, startMs: start, endMs: end, durationMs: Math.max(0, end - start) })
  }

  const settings: Array<{ key: string; value: number }> = []
  if (trace?.settings) {
    for (const key of SETTING_KEYS) {
      const value = trace.settings[key]
      if (typeof value === 'number' && Number.isFinite(value)) settings.push({ key, value })
    }
  }

  const measuredTotal = clientTotal != null && clientTotal >= serverPlusWait
  const totalMs = measuredTotal ? Math.max(0, clientTotal) : serverPlusWait
  return {
    rows,
    groups,
    totalMs,
    totalKind: measuredTotal ? 'measured' : 'estimated',
    serverTotalMs,
    uplinkMs,
    settings,
  }
}

export function formatLatencyMs(ms: number, estimated = false): string {
  if (!Number.isFinite(ms) || ms < 0) return '—'
  const rounded = Math.round(ms)
  const text = rounded < 1000 ? `${rounded} ms` : `${(rounded / 1000).toFixed(2)} s`
  return estimated ? `~${text}` : text
}
