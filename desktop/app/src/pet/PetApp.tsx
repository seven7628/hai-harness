import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { PointerEvent as ReactPointerEvent, MouseEvent as ReactMouseEvent } from 'react'
import { bridge } from '../lib/bridge'
import { getTransport } from '../transport'
import type { AppSettings, VoiceSettings } from '../transport/types'
import { HostLangProvider } from '../host/lang'
import { applyTheme } from '../lib/theme'
import { useT } from '../i18n'
import { useRealtimeVoice, localizeVoiceError, statusLabelKey } from '../voice/useRealtimeVoice'
import { VOICE_GLOBAL_SESSION_ID, VOICE_RPC_API, speechConfigGet, speechConfigSet } from '../voice/voiceRpc'
import { useVoiceStore } from '../voice/voiceStore'
import { ASR_PROVIDERS, TTS_PROVIDERS, defaultTtsVoice, isAliyunProvider, isMLXAudioProvider, ttsVoiceLabel, ttsVoiceOptions } from '../lib/ttsVoices'
import { derivePetBubble } from './petBubble'
import AgentSigil from '../hub/AgentSigil'
import { LUNA_PALETTE } from '../hub/lunaAvatar'
import './pet.css'

// 桌宠窗口三档尺寸（主进程以右下角为锚点缩放，宠物图标屏幕位置不动）：
// 紧凑态只放一个可拖动的宠物图标 + 说话/静音按钮；有最新对话时向左上展开气泡；
// 右键设置再展开成设置卡片。
const PET_W = 168
const PET_H = 168
const BUBBLE_W = 340
const BUBBLE_H = 300
const SETTINGS_W = 380
const SETTINGS_H = 600
const BUBBLE_IDLE_MS = 20_000

const ACTIVE_STATUSES = new Set(['listening', 'transcribing', 'thinking', 'speaking', 'connecting'])

// 桌宠图标 = Hub 现成的 Luna 球面头像（AgentSigil + vendor 引擎），不另画一张脸。
// 身份色固定 palette 蓝（用户指定）；状态只映射到引擎表情：干活中 → inspecting，报错 → surprised。
const PET_AVATAR_COLOR = LUNA_PALETTE.blue
function petAvatarState(status: string): 'idle' | 'working' | 'needs_attention' | 'offline' {
  if (status === 'error') return 'needs_attention'
  return ACTIVE_STATUSES.has(status) ? 'working' : 'idle'
}

function providerDefaultModel(provider: string, kind: 'tts' | 'asr'): string {
  if (provider === 'aliyun_dashscope') return kind === 'tts' ? 'qwen3-tts-flash' : 'qwen3-asr-flash'
  if (isMLXAudioProvider(provider)) return ''
  return kind === 'tts' ? 'fake-tts' : 'fake-asr'
}

export default function PetApp(): React.ReactElement {
  const [settings, setSettings] = useState<AppSettings | undefined>(undefined)
  const transport = getTransport()

  const reload = useCallback(async () => {
    try {
      const s = await transport.settingsGet()
      setSettings(s)
    } catch {
      /* 保持已有设置 */
    }
  }, [transport])

  useEffect(() => {
    void reload()
    const onFocus = (): void => { void reload() }
    window.addEventListener('focus', onFocus)
    return () => window.removeEventListener('focus', onFocus)
  }, [reload])

  useEffect(() => {
    applyTheme(settings?.theme ?? 'system')
  }, [settings?.theme])

  // 主窗口只转发 voice_event 与桌宠自己的 command_response；这里把 voice_event
  // 投影进 voiceStore（与主窗口 dispatchEvent 的 voice_event 分支同一口径）。
  useEffect(() => {
    return transport.onEvent((line) => {
      try {
        const raw = JSON.parse(line) as Record<string, unknown>
        if (raw.event_type !== 'voice_event') return
        const sid = typeof raw.session_id === 'string' ? raw.session_id : ''
        // 桌宠只展示全局语音会话；其他会话的 voice_event 不进它的 store（避免每次克隆大对象）。
        if (sid !== VOICE_GLOBAL_SESSION_ID) return
        const kind = typeof raw.kind === 'string' ? raw.kind : ''
        let payload = raw.payload
        if (typeof payload === 'string') {
          try {
            payload = JSON.parse(payload) as unknown
          } catch {
            payload = {}
          }
        }
        const ev = (payload && typeof payload === 'object' && !Array.isArray(payload)
          ? { ...(payload as Record<string, unknown>) }
          : {}) as Record<string, unknown>
        if (kind === 'error') ev.message = ev.message ?? raw.message
        useVoiceStore.getState().applyVoiceEvent(sid, kind, ev)
      } catch {
        /* 非 JSON / 其他事件忽略 */
      }
    })
  }, [transport])

  return (
    <HostLangProvider lang={settings?.lang ?? 'zh'}>
      <PetShell settings={settings} onReload={reload} />
    </HostLangProvider>
  )
}

function PetShell({ settings, onReload }: { settings?: AppSettings; onReload: () => Promise<void> }): React.ReactElement {
  const t = useT()
  const transport = getTransport()
  const [showSettings, setShowSettings] = useState(false)
  const [hasKey, setHasKey] = useState(false)
  const [notice, setNotice] = useState('')
  const [error, setError] = useState('')
  const [bubbleHidden, setBubbleHidden] = useState(false)

  const [realtimeOn, setRealtimeOn] = useState(false)
  const [bargeVad, setBargeVad] = useState(false)
  const [asrProvider, setAsrProvider] = useState('fake')
  const [asrModel, setAsrModel] = useState('fake-asr')
  const [asrBaseUrl, setAsrBaseUrl] = useState('')
  const [asrWorkspaceId, setAsrWorkspaceId] = useState('')
  const [ttsProvider, setTtsProvider] = useState('fake')
  const [ttsModel, setTtsModel] = useState('fake-tts')
  const [voiceId, setVoiceId] = useState('Cherry')
  const [ttsBaseUrl, setTtsBaseUrl] = useState('')
  const [ttsWorkspaceId, setTtsWorkspaceId] = useState('')
  const [apiKey, setApiKey] = useState('')
  const [saving, setSaving] = useState(false)

  const voice = settings?.voice
  const voiceMode = voice?.mode ?? (voice?.enabled ? 'text_speech' : 'text_only')
  // 实时语音智能体是全局的（不绑工作区/项目会话）：桌宠永远连 voice.global 这条持久会话。
  const realtimeEnabled = voiceMode === 'realtime_voice'
  const rtVoice = useRealtimeVoice({
    sessionId: VOICE_GLOBAL_SESSION_ID,
    workspace: '',
    enabled: realtimeEnabled,
    api: VOICE_RPC_API,
    t,
  })
  const { status, transcript, connecting, canStop, onStop, micOn, captureLive, toggleMic, disconnect } = rtVoice
  const rt = rtVoice.rt

  // 桌宠窗口被隐藏时停麦克风/播放并关闭 WS（隐藏后没有可见指示，不能留热麦）。
  useEffect(() => {
    return bridge?.onPetVisibility?.((p) => {
      if (!p.visible) disconnect()
    })
  }, [disconnect])

  const refreshKeyStatus = useCallback(async () => {
    const r = await speechConfigGet()
    if (r.ok && r.data) setHasKey(r.data.has_key === true)
  }, [])

  useEffect(() => {
    void refreshKeyStatus()
  }, [refreshKeyStatus])

  // 只保留「最新一轮对话」的助手回复：新回复开始时替换，流式分块累积。
  const assistantChunks = useMemo(() => {
    if (!rt) return ''
    return rt.chunkOrder.map((id) => rt.chunks[id]?.text ?? '').join('').trim()
  }, [rt])
  const [lastAssistant, setLastAssistant] = useState('')
  useEffect(() => {
    if (assistantChunks) setLastAssistant(assistantChunks)
  }, [assistantChunks])
  useEffect(() => {
    if (status === 'listening' || status === 'transcribing') setLastAssistant('')
  }, [status])
  const userText = (rt?.transcriptPartial || rt?.transcriptFinal || transcript || '').trim()
  const assistantText = (assistantChunks || lastAssistant).trim()
  const shownError = rtVoice.localError || localizeVoiceError(rtVoice.error, t) || error
  // 有错误时不得把 idle 伪装成 listening（否则断线/被接管时气泡仍显示「我在听」）。
  const baseStatus = shownError && status === 'idle' ? 'error' : status
  // 点下「点击说话」到采集真正出声之间（连接/取麦/装 worklet）显示「正在准备麦克风…」，
  // 不能先显示「正在听」—— 否则用户以为可以说了，首句却没收进去（2026-12 实证）。
  const arming = micOn && !captureLive && !shownError && (status === 'ready' || status === 'idle' || status === 'connecting')
  const visualStatus = arming
    ? 'connecting'
    : !shownError && micOn && (status === 'ready' || status === 'idle')
      ? 'listening'
      : baseStatus
  const statusText = micOn && visualStatus === 'listening'
    ? t('pet.listeningNow')
    : arming
      ? t('pet.preparing')
      : t(statusLabelKey(baseStatus))
  const canTalk = voiceMode === 'realtime_voice' && !showSettings
  const isActive = ACTIVE_STATUSES.has(visualStatus)

  // 气泡：活跃状态/错误时一定显示；空闲时保留最新一轮 BUBBLE_IDLE_MS 后收起（只显示最新的对话）。
  const hasTurnText = Boolean(userText || assistantText)
  useEffect(() => {
    if (showSettings) return
    if (isActive || visualStatus === 'error' || !hasTurnText) {
      setBubbleHidden(false)
      return
    }
    const timer = window.setTimeout(() => setBubbleHidden(true), BUBBLE_IDLE_MS)
    return () => window.clearTimeout(timer)
  }, [showSettings, isActive, visualStatus, hasTurnText, userText, assistantText])

  const { showEcho, bubbleMain, showBubble, bubbleTone, bubbleRole } = derivePetBubble({
    visualStatus,
    isActive,
    micOn,
    userText,
    assistantText,
    partialActive: Boolean(rt?.transcriptPartial && rt.transcriptPartial.trim()),
    settledUserText: rt?.transcriptFinal ?? '',
    shownError: shownError ?? '',
    hasTurnText,
    bubbleHidden,
    showSettings,
    strings: {
      listening: t('pet.bubble.listening'),
      transcribing: t('pet.bubble.transcribing'),
      thinking: t('pet.bubble.thinking'),
      speaking: t('pet.bubble.speaking'),
      connecting: t('pet.bubble.connecting'),
      error: t('pet.bubble.error'),
    },
  })

  // 窗口尺寸：设置 > 气泡 > 紧凑图标。主进程以右下角为锚点缩放。
  const winW = showSettings ? SETTINGS_W : showBubble ? BUBBLE_W : PET_W
  const winH = showSettings ? SETTINGS_H : showBubble ? BUBBLE_H : PET_H
  useEffect(() => {
    void bridge?.petSetSize?.({ width: winW, height: winH })
  }, [winW, winH])

  // 透明区域点击穿透：只有指针落在宠物/气泡/按钮上时才接收点击，其余区域让给下方窗口。
  const ignoreRef = useRef<boolean | null>(null)
  useEffect(() => {
    const apply = (ignore: boolean): void => {
      if (ignoreRef.current === ignore) return
      ignoreRef.current = ignore
      bridge?.petSetIgnoreMouse?.(ignore)
    }
    if (showSettings) {
      apply(false)
      return
    }
    const onMove = (e: MouseEvent): void => {
      const el = document.elementFromPoint(e.clientX, e.clientY)
      apply(!el?.closest('.pet-avatar, .pet-controls, .pet-bubble'))
    }
    const onLeave = (): void => apply(true)
    window.addEventListener('mousemove', onMove)
    document.addEventListener('mouseleave', onLeave)
    apply(true)
    return () => {
      window.removeEventListener('mousemove', onMove)
      document.removeEventListener('mouseleave', onLeave)
    }
  }, [showSettings])

  const syncDrafts = useCallback(() => {
    const v = settings?.voice ?? {}
    setRealtimeOn((v.mode ?? (v.enabled ? 'text_speech' : 'text_only')) === 'realtime_voice')
    setBargeVad(v.barge_in_vad === true)
    setAsrProvider(v.asr?.provider ?? 'fake')
    setAsrModel(v.asr?.model ?? providerDefaultModel(v.asr?.provider ?? '', 'asr'))
    setAsrBaseUrl(v.asr?.base_url ?? '')
    setAsrWorkspaceId(v.asr?.workspace_id ?? '')
    setTtsProvider(v.speech?.provider ?? 'fake')
    setTtsModel(v.speech?.model ?? providerDefaultModel(v.speech?.provider ?? '', 'tts'))
    setVoiceId(v.speech?.voice_id ?? defaultTtsVoice(v.speech?.provider))
    setTtsBaseUrl(v.speech?.base_url ?? '')
    setTtsWorkspaceId(v.speech?.workspace_id ?? '')
    setApiKey('')
    setNotice('')
    setError('')
  }, [settings])

  const openSettings = (): void => {
    syncDrafts()
    void refreshKeyStatus()
    setShowSettings(true)
  }

  useEffect(() => {
    if (!showSettings) return
    const onKey = (e: KeyboardEvent): void => {
      if (e.key === 'Escape') setShowSettings(false)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [showSettings])

  const saveSettings = async (): Promise<void> => {
    if (!settings || saving) return
    setSaving(true)
    setNotice('')
    setError('')
    try {
      if (realtimeOn && isMLXAudioProvider(asrProvider) && (!asrModel.trim() || asrModel.trim() === 'fake-asr')) {
        setError(t('pet.needModel'))
        setSaving(false)
        return
      }
      if (isMLXAudioProvider(ttsProvider) && (!ttsModel.trim() || ttsModel.trim() === 'fake-tts')) {
        setError(t('pet.needModel'))
        setSaving(false)
        return
      }
      const cur = settings.voice ?? {}
      const mode = realtimeOn
        ? 'realtime_voice'
        : (cur.mode === 'realtime_voice' ? 'text_only' : (cur.mode ?? 'text_only'))
      const nextVoice: VoiceSettings = {
        ...cur,
        enabled: mode !== 'text_only',
        mode,
        barge_in: true,
        barge_in_vad: bargeVad,
        asr: {
          ...(cur.asr ?? {}),
          provider: asrProvider.trim() || 'fake',
          model: asrModel.trim() || providerDefaultModel(asrProvider.trim(), 'asr'),
          streaming: false,
          base_url: asrBaseUrl.trim(),
          workspace_id: asrWorkspaceId.trim(),
        },
        speech: {
          ...(cur.speech ?? {}),
          provider: ttsProvider.trim() || 'fake',
          model: ttsModel.trim() || providerDefaultModel(ttsProvider.trim(), 'tts'),
          voice_id: voiceId.trim() || defaultTtsVoice(ttsProvider),
          base_url: ttsBaseUrl.trim(),
          workspace_id: ttsWorkspaceId.trim(),
          storage_format: cur.speech?.storage_format ?? 'wav',
          storage_sample_rate: cur.speech?.storage_sample_rate ?? 24000,
          storage_channels: cur.speech?.storage_channels ?? 1,
          policy: cur.speech?.policy ?? {},
        },
      }
      const saved = await transport.settingsSet({ voice: nextVoice })
      if (!saved.ok) {
        setError(saved.error || t('pet.saveFailed'))
        return
      }
      const sp = nextVoice.speech ?? {}
      const payload: Record<string, unknown> = {
        enabled: nextVoice.enabled === true,
        mode: nextVoice.mode ?? (nextVoice.enabled ? 'text_speech' : 'text_only'),
        provider: sp.provider,
        model: sp.model,
        voice_id: sp.voice_id,
        ...(sp.language !== undefined ? { language: sp.language } : {}),
        ...(sp.storage_format !== undefined ? { storage_format: sp.storage_format } : {}),
        ...(sp.storage_sample_rate !== undefined ? { storage_sample_rate: sp.storage_sample_rate } : {}),
        ...(sp.storage_channels !== undefined ? { storage_channels: sp.storage_channels } : {}),
        ...(sp.policy !== undefined ? { policy: sp.policy } : {}),
        base_url: sp.base_url || '',
        workspace_id: sp.workspace_id || '',
        barge_in: true,
        barge_in_vad: bargeVad,
        ...(nextVoice.endpointing !== undefined ? { endpointing: nextVoice.endpointing } : {}),
        asr: nextVoice.asr,
        ...(apiKey.trim() ? { api_key: apiKey.trim() } : {}),
      }
      const res = await speechConfigSet(payload)
      if (!res.ok) {
        await transport.settingsSet({ voice: cur })
        setError(res.error || t('pet.saveFailed'))
        return
      }
      if (res.data && typeof res.data.has_key === 'boolean') setHasKey(res.data.has_key)
      else if (apiKey.trim()) setHasKey(true)
      setApiKey('')
      await onReload()
      setNotice(t('pet.saved'))
    } catch (e) {
      setError(e instanceof Error ? e.message : t('pet.saveFailed'))
    } finally {
      setSaving(false)
    }
  }

  const enableRealtime = async (): Promise<void> => {
    if (!settings) return
    setError('')
    try {
      const cur = settings.voice ?? {}
      const next: VoiceSettings = { ...cur, enabled: true, mode: 'realtime_voice', barge_in: true }
      const saved = await transport.settingsSet({ voice: next })
      if (!saved.ok) {
        setError(saved.error || t('pet.saveFailed'))
        return
      }
      const res = await speechConfigSet({ enabled: true, mode: 'realtime_voice', barge_in: true })
      if (!res.ok) {
        await transport.settingsSet({ voice: cur })
        setError(res.error || t('pet.saveFailed'))
        return
      }
      setRealtimeOn(true)
      await onReload()
    } catch (e) {
      setError(e instanceof Error ? e.message : t('pet.saveFailed'))
    }
  }

  const onRootContextMenu = (e: ReactMouseEvent<HTMLDivElement>): void => {
    const target = e.target as HTMLElement | null
    // 设置面板里的输入框保留原生右键（粘贴密钥/地址）；其余位置右键切换设置。
    if (target?.closest('.pet-settings')) return
    e.preventDefault()
    if (showSettings) setShowSettings(false)
    else openSettings()
  }

  // 宠物图标：按住拖动移动悬浮窗；轻点切换「点击说话 / 静音」。
  const dragRef = useRef<{ pointerId: number; startX: number; startY: number; dragging: boolean } | null>(null)
  const dragMoveRef = useRef<{ x: number; y: number } | null>(null)
  const dragRafRef = useRef<number | null>(null)
  const flushDragMove = useCallback((): void => {
    if (dragRafRef.current != null) {
      cancelAnimationFrame(dragRafRef.current)
      dragRafRef.current = null
    }
    const p = dragMoveRef.current
    dragMoveRef.current = null
    if (p && dragRef.current?.dragging) bridge?.petDragMove?.(p)
  }, [])
  useEffect(() => () => {
    if (dragRafRef.current != null) cancelAnimationFrame(dragRafRef.current)
    dragRafRef.current = null
  }, [])
  const onPetPointerDown = (e: ReactPointerEvent<HTMLDivElement>): void => {
    if (e.button !== 0 || showSettings) return
    e.preventDefault()
    try {
      e.currentTarget.setPointerCapture(e.pointerId)
    } catch {
      /* ignore */
    }
    dragRef.current = { pointerId: e.pointerId, startX: e.screenX, startY: e.screenY, dragging: false }
  }
  const onPetPointerMove = (e: ReactPointerEvent<HTMLDivElement>): void => {
    const d = dragRef.current
    if (!d || d.pointerId !== e.pointerId) return
    const dx = e.screenX - d.startX
    const dy = e.screenY - d.startY
    if (!d.dragging && Math.hypot(dx, dy) > 5) {
      d.dragging = true
      bridge?.petDragStart?.({ x: d.startX, y: d.startY })
    }
    if (d.dragging) {
      dragMoveRef.current = { x: e.screenX, y: e.screenY }
      if (dragRafRef.current == null) {
        dragRafRef.current = requestAnimationFrame(() => {
          dragRafRef.current = null
          const p = dragMoveRef.current
          dragMoveRef.current = null
          if (p && dragRef.current?.dragging) bridge?.petDragMove?.(p)
        })
      }
    }
  }
  const onPetPointerUp = (e: ReactPointerEvent<HTMLDivElement>): void => {
    const d = dragRef.current
    if (!d || d.pointerId !== e.pointerId) return
    if (d.dragging) {
      flushDragMove()
      dragRef.current = null
      bridge?.petDragEnd?.()
      return
    }
    dragRef.current = null
    // 轻点宠物：未启用→启用实时语音；否则切换麦克风（点击说话 / 静音）。
    if (voiceMode !== 'realtime_voice') void enableRealtime()
    else if (canTalk) toggleMic()
  }
  const onPetPointerCancel = (e: ReactPointerEvent<HTMLDivElement>): void => {
    const d = dragRef.current
    if (!d || d.pointerId !== e.pointerId) return
    if (d.dragging) {
      flushDragMove()
      bridge?.petDragEnd?.()
    }
    dragRef.current = null
  }

  const micLabel = micOn ? t('pet.mute') : t('pet.tapToTalk')
  const avatarTitle = canTalk
    ? (micOn ? t('pet.muteHint') : t('pet.talkHint'))
    : t('pet.rightClickSettings')

  return (
    <div
      className={`pet-app pet-status-${visualStatus}${showSettings ? ' is-settings-open' : ''}${micOn ? ' is-mic-on' : ''}${showBubble ? ' is-expanded' : ''}`}
      onContextMenu={onRootContextMenu}
    >
      {!showSettings ? (
        <>
          {showBubble ? (
            <div
              className={`pet-bubble${bubbleTone}`}
              role="status"
              aria-live="polite"
              title={bubbleMain}
              data-speaker={bubbleRole || undefined}
            >
              {bubbleRole ? (
                <div className="pet-bubble-role" aria-hidden="true">
                  <span className="pet-bubble-role-dot" />
                  {bubbleRole === 'user' ? t('pet.you') : t('pet.agent')}
                </div>
              ) : null}
              {showEcho ? (
                <div className="pet-bubble-user">
                  <span className="pet-bubble-who">{t('pet.you')}</span>
                  <span className="pet-bubble-user-text">{userText}</span>
                </div>
              ) : null}
              <div className="pet-bubble-main">{bubbleMain}</div>
            </div>
          ) : null}

          <div className="pet-dock">
            <div
              className={`pet-avatar${canTalk ? ' is-interactive' : ''}${micOn ? ' is-mic-on' : ''}`}
              data-status={visualStatus}
              role="button"
              tabIndex={-1}
              aria-label={avatarTitle}
              title={avatarTitle}
              onPointerDown={onPetPointerDown}
              onPointerMove={onPetPointerMove}
              onPointerUp={onPetPointerUp}
              onPointerCancel={onPetPointerCancel}
            >
              <AgentSigil
                agentId="voice.global"
                state={petAvatarState(visualStatus)}
                size={100}
                status={false}
                color={PET_AVATAR_COLOR}
                className="pet-luna"
              />
              <span className={`pet-pulse ${visualStatus}`} />
              {visualStatus === 'speaking' ? (
                <span className="pet-wave" aria-hidden="true"><i /><i /><i /><i /></span>
              ) : null}
              {micOn ? (
                <span className="pet-live-badge" aria-hidden="true"><i /><i /><i /></span>
              ) : null}
            </div>

            <div className="pet-controls">
              {voiceMode !== 'realtime_voice' ? (
                <button type="button" className="pet-btn primary" data-pet-action="enable-realtime" onClick={() => { void enableRealtime() }}>
                  {t('pet.enableRealtime')}
                </button>
              ) : (
                <>
                  <button
                    type="button"
                    className={`pet-btn pet-mic-btn${micOn ? ' is-on' : ''}`}
                    data-pet-action="mic"
                    data-mic-on={micOn ? '1' : '0'}
                    aria-pressed={micOn}
                    onClick={toggleMic}
                    title={micOn ? t('pet.muteHint') : t('pet.talkHint')}
                  >
                    <span className="pet-mic" aria-hidden="true" />
                    {micLabel}
                  </button>
                  {canStop ? (
                    <button type="button" className="pet-btn pet-stop-btn" onClick={onStop} title={t('pet.stop')}>
                      {t('pet.stop')}
                    </button>
                  ) : null}
                </>
              )}
            </div>

            <div className="pet-status-line" aria-live="polite">
              {isActive || connecting ? statusText : ''}
            </div>
          </div>
        </>
      ) : (
        <div className="pet-settings" role="dialog" aria-label={t('pet.settings')}>
          <div className="pet-settings-head">
            <strong>{t('pet.settings')}</strong>
            <span className={`pet-key-badge${hasKey ? ' is-set' : ''}`}>
              {hasKey ? t('pet.keySet') : t('pet.keyMissing')}
            </span>
            <span className="pet-dragbar-grow" />
            <button
              type="button"
              className="pet-icon-btn"
              aria-label={t('pet.close')}
              title={t('pet.close')}
              onClick={() => setShowSettings(false)}
            >
              ×
            </button>
          </div>
          <div className="pet-settings-scroll">
            <label className="pet-toggle">
              <input
                type="checkbox"
                checked={realtimeOn}
                onChange={(e) => setRealtimeOn(e.target.checked)}
              />
              <span>{t('pet.enableRealtime')}</span>
            </label>
            <label className="pet-toggle">
              <input
                type="checkbox"
                checked={bargeVad}
                onChange={(e) => setBargeVad(e.target.checked)}
              />
              <span>{t('settings.speech.bargeVad')}</span>
            </label>
            <div className="pet-hint">{t('settings.speech.bargeVad.desc')}</div>

            <div className="pet-section-title">{t('pet.asr')}</div>
            <label className="pet-field">
              <span>{t('pet.provider')}</span>
              <input
                data-pet-field="asr-provider"
                list="pet-asr-providers"
                value={asrProvider}
                onChange={(e) => {
                  const v = e.target.value
                  setAsrProvider(v)
                  if (v === 'aliyun_dashscope' && (!asrModel.trim() || asrModel === 'fake-asr')) setAsrModel('qwen3-asr-flash')
                  else if (isMLXAudioProvider(v) && (!asrModel.trim() || asrModel === 'fake-asr' || asrModel === 'qwen3-asr-flash')) setAsrModel('')
                  else if (v === 'fake' && asrModel === 'qwen3-asr-flash') setAsrModel('fake-asr')
                }}
                placeholder="fake / aliyun_dashscope / mlx_audio"
              />
            </label>
            <datalist id="pet-asr-providers">
              {ASR_PROVIDERS.map((p) => <option key={p} value={p} />)}
            </datalist>
            <label className="pet-field">
              <span>{t('pet.model')}</span>
              <input data-pet-field="asr-model" value={asrModel} onChange={(e) => setAsrModel(e.target.value)} placeholder={isMLXAudioProvider(asrProvider) ? '本地模型目录（…/models/Qwen3-ASR-0.6B-8bit）' : 'fake-asr / qwen3-asr-flash'} />
            </label>
            {isAliyunProvider(asrProvider) || isMLXAudioProvider(asrProvider) ? (
              <label className="pet-field">
                <span>{t('pet.baseUrl')}</span>
                <input data-pet-field="asr-base-url" value={asrBaseUrl} onChange={(e) => setAsrBaseUrl(e.target.value)} placeholder={isMLXAudioProvider(asrProvider) ? 'http://127.0.0.1:8000' : 'https://dashscope.aliyuncs.com'} />
              </label>
            ) : null}
            {isAliyunProvider(asrProvider) ? (
              <label className="pet-field">
                <span>{t('pet.workspaceId')}</span>
                <input data-pet-field="asr-workspace-id" value={asrWorkspaceId} onChange={(e) => setAsrWorkspaceId(e.target.value)} placeholder="ws_…" />
              </label>
            ) : null}

            <div className="pet-section-title">{t('pet.tts')}</div>
            <label className="pet-field">
              <span>{t('pet.provider')}</span>
              <input
                data-pet-field="tts-provider"
                list="pet-tts-providers"
                value={ttsProvider}
                onChange={(e) => {
                  const v = e.target.value
                  setTtsProvider(v)
                  if (v === 'aliyun_dashscope' && (!ttsModel.trim() || ttsModel === 'fake-tts')) setTtsModel('qwen3-tts-flash')
                  else if (isMLXAudioProvider(v) && (!ttsModel.trim() || ttsModel === 'fake-tts' || ttsModel === 'qwen3-tts-flash')) setTtsModel('')
                  else if (v === 'fake' && ttsModel === 'qwen3-tts-flash') setTtsModel('fake-tts')
                  const opts = ttsVoiceOptions(v)
                  if (opts.length > 0 && !opts.some((o) => o.id === voiceId.trim())) setVoiceId(defaultTtsVoice(v))
                }}
                placeholder="fake / aliyun_dashscope / mlx_audio"
              />
            </label>
            <datalist id="pet-tts-providers">
              {TTS_PROVIDERS.map((p) => <option key={p} value={p} />)}
            </datalist>
            <label className="pet-field">
              <span>{t('pet.model')}</span>
              <input data-pet-field="tts-model" value={ttsModel} onChange={(e) => setTtsModel(e.target.value)} placeholder={isMLXAudioProvider(ttsProvider) ? '本地模型目录（…/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit）' : 'fake-tts / qwen3-tts-flash'} />
            </label>
            <label className="pet-field">
              <span>{t('pet.voice')}</span>
              {ttsVoiceOptions(ttsProvider, voiceId).length > 0 ? (
                <select
                  data-pet-field="tts-voice"
                  value={voiceId}
                  onChange={(e) => setVoiceId(e.target.value)}
                >
                  {ttsVoiceOptions(ttsProvider, voiceId).map((o) => (
                    <option key={o.id} value={o.id}>{ttsVoiceLabel(ttsProvider, o.id, t)}</option>
                  ))}
                </select>
              ) : (
                <input
                  data-pet-field="tts-voice"
                  value={voiceId}
                  onChange={(e) => setVoiceId(e.target.value)}
                  placeholder={defaultTtsVoice(ttsProvider)}
                />
              )}
            </label>
            {isAliyunProvider(ttsProvider) || isMLXAudioProvider(ttsProvider) ? (
              <label className="pet-field">
                <span>{t('pet.baseUrl')}</span>
                <input data-pet-field="tts-base-url" value={ttsBaseUrl} onChange={(e) => setTtsBaseUrl(e.target.value)} placeholder={isMLXAudioProvider(ttsProvider) ? 'http://127.0.0.1:8000' : 'https://dashscope.aliyuncs.com'} />
              </label>
            ) : null}
            {isAliyunProvider(ttsProvider) ? (
              <label className="pet-field">
                <span>{t('pet.workspaceId')}</span>
                <input data-pet-field="tts-workspace-id" value={ttsWorkspaceId} onChange={(e) => setTtsWorkspaceId(e.target.value)} placeholder="ws_…" />
              </label>
            ) : null}

            <div className="pet-section-title">{t('pet.key')}</div>
            <label className="pet-field">
              <span>{t('pet.apiKey')}</span>
              <input
                data-pet-field="api-key"
                type="password"
                value={apiKey}
                onChange={(e) => setApiKey(e.target.value)}
                placeholder={hasKey ? '••••••••（留空保持不变）' : 'sk-…'}
                autoComplete="off"
              />
            </label>
            <div className="pet-hint">{t('pet.keyHint')}</div>
          </div>
          <div className="pet-settings-actions">
            <button type="button" className="pet-btn" data-pet-action="hide" onClick={() => { void bridge?.petHide?.() }}>
              {t('pet.hide')}
            </button>
            <span className="pet-dragbar-grow" />
            <button type="button" className="pet-btn" onClick={() => setShowSettings(false)}>{t('pet.close')}</button>
            <button type="button" className="pet-btn primary" data-pet-action="save" disabled={saving} onClick={() => { void saveSettings() }}>
              {saving ? t('pet.saving') : t('pet.save')}
            </button>
          </div>
          {notice ? <div className="pet-notice" role="status">{notice}</div> : null}
          {error ? <div className="pet-error" role="alert">{error}</div> : null}
        </div>
      )}
    </div>
  )
}
