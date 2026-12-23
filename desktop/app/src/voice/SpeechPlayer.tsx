import { useEffect, useRef, useState } from 'react'
import { requestSpeechAudio, useAppStore } from '../store/useAppStore'
import { useVoiceStore, type SpeechSegmentView, type SpeechTaskView } from './voiceStore'

// 语音播报播放器（text_speech，本地 <audio> + data URL；不经网络/WS）。
// 仅播报当前活跃会话的 ready 段；失败原因写回 voiceStore 由 UI 可见（不静默转圈）。

interface CurrentPlayback {
  sessionId: string
  taskId: string
  segmentId: string
  audio: HTMLAudioElement
  objectUrl?: string
}

function revokePlaybackURL(cur: CurrentPlayback | null): void {
  if (!cur?.objectUrl) return
  try {
    URL.revokeObjectURL(cur.objectUrl)
  } catch {
    /* ignore */
  }
  cur.objectUrl = undefined
}

function findNextReady(sessionId: string): { task: SpeechTaskView; seg: SpeechSegmentView } | undefined {
  const session = useVoiceStore.getState().sessions[sessionId]
  if (!session) return undefined
  for (const taskId of session.taskOrder) {
    const task = session.tasks[taskId]
    if (!task || task.status === 'cancelled' || task.status === 'failed') continue
    const segIds = [...task.order].sort((a, b) => (task.segments[a]?.sequence ?? 0) - (task.segments[b]?.sequence ?? 0))
    for (const segId of segIds) {
      const seg = task.segments[segId]
      if (seg && seg.status === 'ready' && seg.audioRef?.sha256 && seg.audioRef.mime) {
        return { task, seg }
      }
    }
  }
  return undefined
}

export function SpeechPlayerHost(): null {
  const activeSessionId = useAppStore((s) => s.activeSessionId)
  const sessions = useVoiceStore((s) => s.sessions)
  const currentRef = useRef<CurrentPlayback | null>(null)
  const [, setPump] = useState(0)
  const mountedRef = useRef(true)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      const cur = currentRef.current
      if (cur) {
        try {
          cur.audio.pause()
        } catch {
          /* 已卸载/无效 audio：忽略 */
        }
        revokePlaybackURL(cur)
        currentRef.current = null
        // 卸载/切模式不能把段永远留在 playing（否则朗读按钮卡在「播报中…」且不再续播）。
        useVoiceStore.getState().setSegmentStatus(cur.sessionId, cur.taskId, cur.segmentId, 'ready')
      }
    }
  }, [])

  // 切会话：把当前正在播的段退回 ready（切回时继续播），不丢队列。
  useEffect(() => {
    return () => {
      const cur = currentRef.current
      if (!cur) return
      try {
        cur.audio.pause()
      } catch {
        /* ignore */
      }
      revokePlaybackURL(cur)
      currentRef.current = null
      useVoiceStore.getState().setSegmentStatus(cur.sessionId, cur.taskId, cur.segmentId, 'ready')
    }
  }, [activeSessionId])

  useEffect(() => {
    if (!activeSessionId) return
    // 当前任务被取消/失败 → 立即停播并标 cancelled（旧代次音频不得继续播）。
    const cur = currentRef.current
    if (cur) {
      const task = sessions?.[cur.sessionId]?.tasks?.[cur.taskId]
      if (task && (task.status === 'cancelled' || task.status === 'failed')) {
        try {
          cur.audio.pause()
        } catch {
          /* ignore */
        }
        revokePlaybackURL(cur)
        currentRef.current = null
        useVoiceStore.getState().setSegmentStatus(cur.sessionId, cur.taskId, cur.segmentId, 'cancelled')
      }
      return
    }
    const next = findNextReady(activeSessionId)
    if (!next) return
    const { task, seg } = next
    const ref = seg.audioRef
    if (!ref) return
    const sessionId = activeSessionId
    useVoiceStore.getState().setSegmentStatus(sessionId, task.id, seg.id, 'playing')
    const placeholder = new Audio()
    currentRef.current = { sessionId, taskId: task.id, segmentId: seg.id, audio: placeholder }
    void requestSpeechAudio({
      session_id: sessionId,
      sha256: ref.sha256,
      mime: ref.mime,
      bytes: ref.bytes,
      duration_ms: ref.duration_ms,
      alt: ref.alt,
    }).then(async (res) => {
      const cur = currentRef.current
      if (!mountedRef.current || !cur || cur.segmentId !== seg.id || cur.taskId !== task.id) return
      if (!res.ok || !res.data?.url) {
        const msg = res.error || '读取音频失败'
        currentRef.current = null
        useVoiceStore.getState().setSegmentStatus(sessionId, task.id, seg.id, 'failed', msg)
        useVoiceStore.getState().setSessionError(sessionId, msg)
        setPump((n) => n + 1)
        return
      }
      try {
        const resp = await fetch(res.data.url)
        if (!resp.ok) throw new Error(`读取音频失败 (${resp.status})`)
        let blob = await resp.blob()
        if (!blob.type && (res.data.mime || ref.mime)) {
          blob = new Blob([blob], { type: res.data.mime || ref.mime })
        }
        if (!mountedRef.current || currentRef.current !== cur) return
        const objectUrl = URL.createObjectURL(blob)
        cur.objectUrl = objectUrl
        const audio = new Audio(objectUrl)
        cur.audio = audio
        audio.onended = () => {
          if (currentRef.current !== cur) return
          currentRef.current = null
          revokePlaybackURL(cur)
          useVoiceStore.getState().setSegmentStatus(sessionId, task.id, seg.id, 'played')
          setPump((n) => n + 1)
        }
        audio.onerror = () => {
          if (currentRef.current !== cur) return
          currentRef.current = null
          revokePlaybackURL(cur)
          const msg = '音频播放失败'
          useVoiceStore.getState().setSegmentStatus(sessionId, task.id, seg.id, 'failed', msg)
          useVoiceStore.getState().setSessionError(sessionId, msg)
          setPump((n) => n + 1)
        }
        await audio.play().catch((err: unknown) => {
          if (currentRef.current !== cur) return
          currentRef.current = null
          revokePlaybackURL(cur)
          const msg = err instanceof Error ? err.message : '音频播放失败'
          useVoiceStore.getState().setSegmentStatus(sessionId, task.id, seg.id, 'failed', msg)
          useVoiceStore.getState().setSessionError(sessionId, msg)
          setPump((n) => n + 1)
        })
      } catch (err: unknown) {
        if (currentRef.current !== cur) return
        currentRef.current = null
        revokePlaybackURL(cur)
        const msg = err instanceof Error ? err.message : '读取音频失败'
        useVoiceStore.getState().setSegmentStatus(sessionId, task.id, seg.id, 'failed', msg)
        useVoiceStore.getState().setSessionError(sessionId, msg)
        setPump((n) => n + 1)
      }
    })
  }, [activeSessionId, sessions])

  return null
}
