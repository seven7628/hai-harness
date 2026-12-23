import { getTransport } from '../transport'
import type { RealtimeVoiceRpc, VoiceTicketData } from './useRealtimeVoice'

// 桌宠窗口等轻量渲染层使用的语音 RPC：不依赖 useAppStore 的 pending 表。
// 命令 id 用高位随机基址，避免与主窗口 store 的小整数 id 撞车；主进程会把
// 桌宠发出的 command_response 只路由回桌宠窗口（见 electron/main.ts）。

// 全局实时语音智能体（桌宠）的固定会话 id：与 bridge voice_global.go 的 voiceGlobalSessionID 一致。
// 它不属于任何工作区/项目会话；voiceRpc 在请求里发 {global:true}，bridge 侧用固定会话与持久历史。
export const VOICE_GLOBAL_SESSION_ID = 'voice.global'

let voiceCmdSeq = 1_000_000_000_000 + Math.floor(Math.random() * 1_000_000) * 1000

function nextVoiceCommandId(): number {
  voiceCmdSeq += 1
  return voiceCmdSeq
}

export interface VoiceCommandResult<T = Record<string, unknown>> {
  ok: boolean
  error?: string
  code?: string
  data?: T
}

export function sendVoiceCommand<T = Record<string, unknown>>(
  type: string,
  payload: Record<string, unknown> = {},
  timeoutMs = 15_000,
): Promise<VoiceCommandResult<T>> {
  const transport = getTransport()
  const id = nextVoiceCommandId()
  return new Promise((resolve) => {
    let settled = false
    let timer: ReturnType<typeof setTimeout> | undefined
    const off = transport.onEvent((line) => {
      try {
        const ev = JSON.parse(line) as {
          event_type?: string
          id?: number
          ok?: boolean
          error?: string
          code?: string
          data?: unknown
        }
        if (ev.event_type !== 'command_response' || ev.id !== id) return
        finish({
          ok: ev.ok === true,
          error: ev.error,
          code: ev.code,
          data: (ev.data && typeof ev.data === 'object' && !Array.isArray(ev.data)
            ? ev.data as T
            : undefined),
        })
      } catch {
        /* 非 JSON / 其他事件忽略 */
      }
    })
    const finish = (res: VoiceCommandResult<T>): void => {
      if (settled) return
      settled = true
      if (timer) clearTimeout(timer)
      off()
      resolve(res)
    }
    timer = setTimeout(() => finish({ ok: false, error: `语音命令超时: ${type}` }), timeoutMs)
    Promise.resolve(transport.send({ id, type, payload }))
      .then((r) => {
        if (r && r.ok === false) finish({ ok: false, error: r.error || '语音命令发送失败' })
      })
      .catch((err: unknown) => {
        finish({ ok: false, error: err instanceof Error ? err.message : String(err) })
      })
  })
}

function parseTicketData(d: unknown): VoiceTicketData | undefined {
  if (!d || typeof d !== 'object' || Array.isArray(d)) return undefined
  const r = d as Record<string, unknown>
  const wsUrl = typeof r.ws_url === 'string' ? r.ws_url : ''
  const ticket = typeof r.ticket === 'string' ? r.ticket : ''
  const voiceSessionId = typeof r.voice_session_id === 'string' ? r.voice_session_id : ''
  if (!wsUrl || !ticket || !voiceSessionId) return undefined
  return {
    voiceSessionId,
    wsUrl,
    ticket,
    expiresIn: typeof r.expires_in === 'number' ? r.expires_in : 30,
    instanceEpoch: typeof r.instance_epoch === 'number' ? r.instance_epoch : 0,
    mode: typeof r.mode === 'string' ? r.mode : undefined,
    bargeIn: r.barge_in === true,
    endpointing: (r.endpointing && typeof r.endpointing === 'object' && !Array.isArray(r.endpointing))
      ? r.endpointing as Record<string, unknown>
      : undefined,
  }
}

const isGlobalVoice = (sessionId: string): boolean => sessionId === VOICE_GLOBAL_SESSION_ID

function voiceTargetPayload(sessionId: string, workspace?: string): Record<string, unknown> {
  if (isGlobalVoice(sessionId)) return { global: true }
  return {
    session_id: sessionId,
    ...(workspace ? { workspace } : {}),
  }
}

export const VOICE_RPC_API: RealtimeVoiceRpc = {
  ensureSession: async (sessionId, workspace) => {
    const r = await sendVoiceCommand('voice_session_create', voiceTargetPayload(sessionId, workspace))
    if (!r.ok) return { ok: false, error: r.error || '实时语音会话创建失败' }
    const data = parseTicketData(r.data)
    if (!data) return { ok: false, error: '实时语音会话响应缺少 ws_url/ticket' }
    return { ok: true, data }
  },
  resumeTicket: async (sessionId, workspace, voiceSessionId) => {
    const r = await sendVoiceCommand('voice_session_resume_ticket', {
      ...voiceTargetPayload(sessionId, workspace),
      ...(voiceSessionId ? { voice_session_id: voiceSessionId } : {}),
    })
    if (!r.ok) return { ok: false, error: r.error || '语音续票失败' }
    const data = parseTicketData(r.data)
    if (!data) return { ok: false, error: '实时语音续票响应缺少 ws_url/ticket' }
    return { ok: true, data }
  },
  closeSession: async (sessionId, workspace, voiceSessionId) => {
    const r = await sendVoiceCommand('voice_session_close', {
      ...voiceTargetPayload(sessionId, workspace),
      ...(voiceSessionId ? { voice_session_id: voiceSessionId } : {}),
    })
    return { ok: r.ok, error: r.error }
  },
}

export async function speechConfigGet(): Promise<VoiceCommandResult> {
  return sendVoiceCommand('speech_config_get', {})
}

export async function speechConfigSet(payload: Record<string, unknown>): Promise<VoiceCommandResult> {
  return sendVoiceCommand('speech_config_set', payload)
}

export async function speechSpeak(sessionId: string, workspace: string, text: string): Promise<VoiceCommandResult> {
  return sendVoiceCommand('speech_speak', { session_id: sessionId, workspace, text })
}
