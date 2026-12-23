import { useState } from 'react'
import { closeVoiceSession, ensureVoiceSession, requestVoiceResumeTicket, useAppStore } from '../store/useAppStore'
import { useHubStore } from '../hub/useHubStore'
import { VOICE_GLOBAL_SESSION_ID } from './voiceRpc'
import { useT } from '../i18n'
import { VoiceLatencyPanel } from './VoiceLatencyPanel'
import { formatLatencyMs, latencyTotalEstimated, latencyTotalMs } from './latencyModel'
import { localizeVoiceError, statusLabelKey, useRealtimeVoice, type RealtimeVoiceRpc } from './useRealtimeVoice'

// 主窗口的实时语音 PTT 面板（逻辑在 useRealtimeVoice，桌宠窗口复用同一 hook）。
const STORE_VOICE_API: RealtimeVoiceRpc = {
  ensureSession: (sessionId, workspace) => ensureVoiceSession(sessionId, workspace),
  resumeTicket: (sessionId, workspace, voiceSessionId) => requestVoiceResumeTicket(sessionId, workspace, voiceSessionId),
  closeSession: (sessionId, workspace, voiceSessionId) => closeVoiceSession(sessionId, workspace, voiceSessionId),
}

export function VoicePTT(): React.ReactElement | null {
  const t = useT()
  const voiceMode = useAppStore((s) => s.settings.voice?.mode)
  const inSkills = useAppStore((s) => s.inSkills)
  const inCron = useAppStore((s) => s.inCron)
  const inArtifacts = useAppStore((s) => s.inArtifacts)
  const hubOpen = useHubStore((s) => s.open)
  // 实时语音智能体是全局的：主窗口语音面板与桌宠共用 voice.global 会话，不绑项目工作区。
  const voice = useRealtimeVoice({
    sessionId: VOICE_GLOBAL_SESSION_ID,
    workspace: '',
    enabled: voiceMode === 'realtime_voice',
    api: STORE_VOICE_API,
    t,
  })
  const { status, transcript, error, rt, connecting, localError, canStop, onStop, micOn, toggleMic } = voice
  const [latencyOpen, setLatencyOpen] = useState(true)

  if (voiceMode !== 'realtime_voice' || inSkills || inCron || inArtifacts || hubOpen) return null

  const shownError = localError || localizeVoiceError(error, t)
  const latency = rt?.latency
  const latencyHistory = rt?.latencyHistory ?? []
  const latencyTotal = latencyTotalMs(latency)
  const latencyEstimated = latencyTotalEstimated(latency)
  return (
    <div
      className={`voice-ptt-panel${status === 'error' ? ' is-error' : ''}${latencyOpen ? ' is-latency-open' : ''}`}
      data-status={status}
    >
      <div className="voice-ptt-head">
        <span className={`voice-ptt-dot ${status}`} aria-hidden="true" />
        <span className="voice-ptt-status" role="status" aria-live="polite">{t(statusLabelKey(status))}</span>
        <span className="voice-ptt-grow" />
        {connecting ? <span className="voice-ptt-hint">{t('voice.status.connecting')}</span> : null}
        <button
          type="button"
          className="voice-latency-toggle"
          aria-expanded={latencyOpen}
          onClick={() => setLatencyOpen((v) => !v)}
          title={t('voice.latency.title')}
        >
          {t('voice.latency.toggle')}
          {latencyTotal > 0 ? ` ${formatLatencyMs(latencyTotal, latencyEstimated)}` : ''}
        </button>
      </div>
      {transcript ? <div className="voice-ptt-transcript">{transcript}</div> : null}
      {shownError ? <div className="voice-ptt-error" role="alert">{shownError}</div> : null}
      {latencyOpen ? <VoiceLatencyPanel latency={latency} history={latencyHistory} /> : null}
      <div className="voice-ptt-actions">
        <button
          type="button"
          className={`voice-ptt-talk${micOn ? ' is-on' : ''}`}
          onClick={toggleMic}
          onContextMenu={(e) => e.preventDefault()}
          aria-pressed={micOn}
          data-voice-mic={micOn ? '1' : '0'}
          aria-label={micOn ? t('voice.ptt.mute') : t('voice.ptt.talk')}
          title={micOn ? t('voice.ptt.mute') : t('voice.ptt.talk')}
        >
          {micOn ? t('voice.ptt.mute') : t('voice.ptt.talk')}
        </button>
        {canStop ? (
          <button type="button" className="voice-ptt-stop" onClick={onStop} title={t('voice.stop.title')}>
            {t('voice.stop')}
          </button>
        ) : null}
      </div>
    </div>
  )
}
