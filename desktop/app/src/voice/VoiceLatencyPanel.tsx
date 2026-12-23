import { useEffect, useMemo, useRef, useState, type CSSProperties } from 'react'
import { useT } from '../i18n'
import {
  buildLatencyViewModel,
  formatLatencyMs,
  latencyTotalEstimated,
  latencyTotalMs,
  type LatencyGroupView,
} from './latencyModel'
import { latencyKey, type LatencyStageView, type LatencyTraceView } from './voiceStore'

interface VoiceLatencyPanelProps {
  latency?: LatencyTraceView
  history: LatencyTraceView[]
}

function statusLabel(status: string, t: (key: string) => string): string {
  switch (status) {
    case 'measuring':
      return t('voice.latency.measuring')
    case 'first_audio':
      return t('voice.latency.firstAudio')
    case 'failed':
      return t('voice.latency.failed')
    case 'cancelled':
      return t('voice.latency.cancelled')
    case 'completed':
      return t('voice.latency.noAudio')
    default:
      return t('voice.latency.measuring')
  }
}

function barStyle(row: LatencyStageView, totalMs: number): CSSProperties {
  const total = totalMs > 0 ? totalMs : Math.max(row.endMs, 1)
  const left = Math.max(0, Math.min(100, (row.startMs / total) * 100))
  if (row.durationMs <= 0) return { left: `${left}%`, width: '2px', opacity: 0.45 }
  const width = Math.max(1, (row.durationMs / total) * 100)
  return { left: `${left}%`, width: `${Math.min(width, 100 - left)}%` }
}

function stageDetail(stage: LatencyStageView, trace: LatencyTraceView | undefined, t: (key: string) => string): string {
  const providers = trace?.providers ?? {}
  switch (stage.key) {
    case 'silence_wait':
      return trace?.endpointReason ? t(`voice.latency.reason.${trace.endpointReason}`) : stage.detail || ''
    case 'asr':
      return providers.asr ? `${t('voice.latency.detail.asr')} · ${providers.asr}` : ''
    case 'llm_start':
    case 'first_words':
      return providers.llm ? `${t('voice.latency.detail.llm')} · ${providers.llm}` : ''
    case 'first_sentence':
      return t('voice.latency.detail.segmenter')
    case 'first_sound':
      return providers.tts ? `${t('voice.latency.detail.tts')} · ${providers.tts}` : ''
    case 'delivery':
      return t('voice.latency.detail.delivery')
    case 'playback_wait':
      return t('voice.latency.detail.playback')
    case 'uplink':
      return t('voice.latency.detail.uplink')
    default:
      return stage.detail || ''
  }
}

function groupSubtitle(group: LatencyGroupView, trace: LatencyTraceView | undefined, t: (key: string) => string): string {
  const providers = trace?.providers ?? {}
  switch (group.key) {
    case 'listening':
      return providers.asr ? `${t('voice.latency.detail.asr')} · ${providers.asr}` : ''
    case 'replying': {
      const parts: string[] = []
      if (providers.llm) parts.push(`${t('voice.latency.detail.llm')} · ${providers.llm}`)
      if (providers.tts) parts.push(`${t('voice.latency.detail.tts')} · ${providers.tts}`)
      return parts.join(' · ')
    }
    case 'delivery':
      return t('voice.latency.detail.deliveryPath')
    default:
      return ''
  }
}

function formatSetting(item: { key: string; value: number }, t: (key: string) => string): string {
  switch (item.key) {
    case 'silence_ms':
    case 'speech_start_ms':
    case 'min_speech_ms':
    case 'max_wait_ms':
      return `${Math.round(item.value)} ms`
    case 'first_segment_length':
      return `${Math.round(item.value)} ${t('voice.latency.unit.chars')}`
    case 'streaming':
      return item.value > 0 ? t('voice.latency.on') : t('voice.latency.off')
    default:
      return String(Math.round(item.value))
  }
}

export function VoiceLatencyPanel({ latency, history }: VoiceLatencyPanelProps): React.ReactElement {
  const t = useT()
  const [selectedKey, setSelectedKey] = useState<string | null>(null)
  const [copied, setCopied] = useState(false)
  const copiedTimerRef = useRef<number | null>(null)
  useEffect(() => () => {
    if (copiedTimerRef.current != null) window.clearTimeout(copiedTimerRef.current)
  }, [])
  const trace = useMemo(() => {
    if (!selectedKey) return latency
    return history.find((h) => latencyKey(h) === selectedKey) ?? latency
  }, [selectedKey, history, latency])
  const vm = useMemo(() => buildLatencyViewModel(trace), [trace])
  const activeKey = latencyKey(trace)
  const recent = history.slice(-6)
  const hasData = Boolean(trace && (vm.rows.length > 0 || vm.totalMs > 0 || trace.status !== 'measuring'))

  const copy = async (): Promise<void> => {
    if (!trace || !navigator.clipboard?.writeText) return
    try {
      await navigator.clipboard.writeText(JSON.stringify(trace, null, 2))
      setCopied(true)
      if (copiedTimerRef.current != null) window.clearTimeout(copiedTimerRef.current)
      copiedTimerRef.current = window.setTimeout(() => {
        copiedTimerRef.current = null
        setCopied(false)
      }, 1500)
    } catch {
      /* clipboard unavailable: leave the button state unchanged */
    }
  }

  return (
    <section className="voice-latency" aria-label={t('voice.latency.title')}>
      <div className="voice-latency-head">
        <div className="voice-latency-heading">
          <div className="voice-latency-title">{t('voice.latency.title')}</div>
          <div className="voice-latency-sub">{t('voice.latency.subtitle')}</div>
        </div>
        <div className="voice-latency-total">
          <div className={`voice-latency-total-value${vm.totalKind === 'estimated' ? ' is-estimated' : ''}`}>
            {vm.totalMs > 0 ? formatLatencyMs(vm.totalMs, vm.totalKind === 'estimated') : '—'}
          </div>
          <div className="voice-latency-status">{statusLabel(trace?.status ?? 'measuring', t)}</div>
        </div>
      </div>

      <div className="voice-latency-meta">
        <div className="voice-latency-legend" aria-label={t('voice.latency.legend')}>
          <span className="voice-latency-legend-item">
            <i className="voice-latency-swatch" data-kind="measured" aria-hidden="true" />
            {t('voice.latency.legend.measured')}
          </span>
          <span className="voice-latency-legend-item">
            <i className="voice-latency-swatch" data-kind="estimated" aria-hidden="true" />
            {t('voice.latency.legend.estimated')}
          </span>
          <span className="voice-latency-legend-item">
            <i className="voice-latency-swatch" data-kind="setting" aria-hidden="true" />
            {t('voice.latency.legend.setting')}
          </span>
        </div>
        <button type="button" className="voice-latency-copy" onClick={() => void copy()} disabled={!trace}>
          {copied ? t('voice.latency.copied') : t('voice.latency.copy')}
        </button>
      </div>

      {!hasData ? (
        <div className="voice-latency-empty">{trace ? t('voice.latency.measuring') : t('voice.latency.empty')}</div>
      ) : (
        <>
          {vm.groups.map((g) => {
            const subtitle = groupSubtitle(g, trace, t)
            return (
              <div className="voice-latency-group" key={g.key}>
                <div className="voice-latency-group-head">
                  <div className="voice-latency-group-title">
                    <div className="voice-latency-group-name">{t(`voice.latency.group.${g.key}`)}</div>
                    {subtitle ? <div className="voice-latency-group-sub">{subtitle}</div> : null}
                  </div>
                  <div className="voice-latency-track voice-latency-group-track" aria-hidden="true">
                    {g.rows.map((r) => (
                      <span key={r.key} className="voice-latency-bar" data-kind={r.kind} style={barStyle(r, vm.totalMs)} />
                    ))}
                  </div>
                  <span className="voice-latency-group-total">{formatLatencyMs(g.durationMs)}</span>
                </div>
                {g.rows.map((r) => {
                  const detail = stageDetail(r, trace, t)
                  const name = t(`voice.latency.stage.${r.key}`)
                  return (
                    <div className="voice-latency-row" key={r.key} data-kind={r.kind}>
                      <div className="voice-latency-row-label">
                        <div className="voice-latency-row-name">{name}</div>
                        {detail ? <div className="voice-latency-row-detail" title={detail}>{detail}</div> : null}
                      </div>
                      <div className="voice-latency-track voice-latency-row-track">
                        <span
                          className="voice-latency-bar"
                          data-kind={r.kind}
                          style={barStyle(r, vm.totalMs)}
                          title={`${name} ${formatLatencyMs(r.durationMs, r.kind === 'estimated')}`}
                        />
                      </div>
                      <span className="voice-latency-row-value">{formatLatencyMs(r.durationMs, r.kind === 'estimated')}</span>
                    </div>
                  )
                })}
              </div>
            )
          })}

          <div className="voice-latency-total-row">
            <span className="voice-latency-total-label">
              {t(vm.totalKind === 'measured' ? 'voice.latency.total' : 'voice.latency.estimatedTotal')}
            </span>
            <div className="voice-latency-track" aria-hidden="true">
              {vm.rows.map((r) => (
                <span key={r.key} className="voice-latency-bar" data-kind={r.kind} style={barStyle(r, vm.totalMs)} />
              ))}
            </div>
            <span className="voice-latency-total-inline">{formatLatencyMs(vm.totalMs, vm.totalKind === 'estimated')}</span>
          </div>

          {vm.settings.length > 0 ? (
            <div className="voice-latency-settings">
              <span className="voice-latency-settings-title">{t('voice.latency.settings')}</span>
              {vm.settings.map((item) => (
                <span className="voice-latency-setting" key={item.key}>
                  <i className="voice-latency-swatch" data-kind="setting" aria-hidden="true" />
                  {t(`voice.latency.setting.${item.key}`)} {formatSetting(item, t)}
                </span>
              ))}
            </div>
          ) : null}
        </>
      )}

      {recent.length > 1 ? (
        <div className="voice-latency-history">
          <span className="voice-latency-history-label">{t('voice.latency.history')}</span>
          {recent.map((h, i) => {
            const key = latencyKey(h)
            const total = latencyTotalMs(h)
            const estimated = latencyTotalEstimated(h)
            const index = history.length - recent.length + i + 1
            return (
              <button
                key={key || `h-${i}`}
                type="button"
                className="voice-latency-history-btn"
                aria-pressed={key === activeKey}
                onClick={() => setSelectedKey(key)}
                title={formatLatencyMs(total, estimated)}
              >
                #{index} {formatLatencyMs(total, estimated)}
              </button>
            )
          })}
        </div>
      ) : null}
    </section>
  )
}
