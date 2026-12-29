// 话筒的 live-input 真流式增量显示（本机 /v1/realtime WebSocket，默认接本机
// sherpa-onnx 的 X-ASR-zh-en sidecar，:8001）。
//
// 旧的增量回显是「每 350ms 把**累计音频**整段重转一次」——模型每次都会重新解码整句，
// 大小写/标点/断句/尾巴每隔几百毫秒翻一次，用户看到字一直在删了又加（2026-12 报障）。
// 真流式把录音 PCM 帧**持续**喂给 /v1/realtime：模型（如 X-ASR-zh-en）增量解码，
// delta 是 append-only 的 token，已经显示过的字不会再被改写。
// 配置判据只看显式配置：本机 provider + settings.stt.realtime_model（空 = 不启用）。
//
// 终稿不在这里：停止录音后仍走原来的整段转写（Qwen3-ASR，更准），一次性把回显润色成终稿。

export const MIC_REALTIME_SAMPLE_RATE = 16000
/** 建连期间最多缓冲多久的音频（模型冷载时 session.created 可能要几秒）。 */
export const MIC_REALTIME_BUFFER_MS = 12000

export interface MicRealtimeSettingsLike {
  base_url?: string
  /** 流式端点根（可选）：空 = 与 base_url 同一个服务；本机 X-ASR sidecar 是 :8001。 */
  realtime_base_url?: string
  realtime_model?: string
}

/**
 * 由 settings.stt 算 /v1/realtime 的 WS 地址；不启用（非本机 / 没配流式模型 / 地址非法）
 * 返回 null。显式 realtime_base_url 优先于 base_url（与 Go 侧
 * voice/asr/mlx_audio_realtime.go 的 OpenRealtime 同口径：写了就不回落）。
 * 路径口径与 mlxRealtimeWSURL 一致：基址 http://host:8000、http://host:8000/v1 都归一到 /v1/realtime。
 */
export function micRealtimeUrl(stt: MicRealtimeSettingsLike | undefined, isLocal: boolean): string | null {
  const model = (stt?.realtime_model ?? '').trim()
  const base = (stt?.realtime_base_url ?? '').trim() || (stt?.base_url ?? '').trim()
  if (!isLocal || !model || !base) return null
  let u: URL
  try {
    u = new URL(base)
  } catch {
    return null
  }
  if (u.protocol === 'http:') u.protocol = 'ws:'
  else if (u.protocol === 'https:') u.protocol = 'wss:'
  else if (u.protocol !== 'ws:' && u.protocol !== 'wss:') return null
  const path = u.pathname.replace(/\/+$/, '')
  u.pathname = path.endsWith('/v1') ? `${path}/realtime` : path ? `${path}/v1/realtime` : '/v1/realtime'
  u.search = ''
  u.hash = ''
  u.searchParams.set('model', model)
  return u.toString()
}

/** Uint8Array → base64（分块，避免 btoa 参数过长栈溢出）。 */
export function base64OfBytes(bytes: Uint8Array): string {
  let out = ''
  // 分块长度必须是 3 的倍数：btoa 每块单独补齐，块长非 3 倍数会插错 '='。
  const CHUNK = 0x7ffe
  for (let i = 0; i < bytes.length; i += CHUNK) {
    const sub = bytes.subarray(i, Math.min(i + CHUNK, bytes.length))
    let s = ''
    for (let j = 0; j < sub.length; j++) s += String.fromCharCode(sub[j])
    out += btoa(s)
  }
  return out
}

/** 最小 WebSocket 依赖面（方便单测注入假实现）。 */
export interface RealtimeSocketLike {
  readyState: number
  onopen: ((ev: unknown) => void) | null
  onmessage: ((ev: { data: unknown }) => void) | null
  onerror: ((ev: unknown) => void) | null
  onclose: ((ev: unknown) => void) | null
  send(data: string): void
  close(): void
}

export const WS_OPEN = 1

export interface MicRealtimeCallbacks {
  /** 累计文本（append-only；文本变化才回调）。 */
  onText: (text: string) => void
  /** 会话失败（建连失败 / 服务端 error / 意外断开）。只回调一次；之后不再有 onText。 */
  onFail: (reason: string) => void
}

/**
 * 一条话筒流式会话：打开 → 声明 16k 输入 → 持续 append PCM 帧 → delta 累加成累计文本。
 * 建连期间（含模型冷载）到达的 PCM 先缓冲，连接就绪后按序补发（不吞开口那几秒）。
 */
export class MicRealtimeSession {
  private ws: RealtimeSocketLike
  private acc = ''
  private lastText = ''
  private closed = false
  private failed = false
  private opened = false
  private pending: Uint8Array[] = []
  private pendingMs = 0

  constructor(
    url: string,
    private cb: MicRealtimeCallbacks,
    wsFactory: (u: string) => RealtimeSocketLike = (u) => new WebSocket(u) as unknown as RealtimeSocketLike,
  ) {
    this.ws = wsFactory(url)
    this.ws.onopen = () => {
      if (this.closed) return
      // 先声明输入格式（16k 单声道 pcm16）再补发缓冲帧：会话按顺序处理。
      try {
        this.ws.send(JSON.stringify({
          type: 'session.update',
          session: { audio: { input: { format: { type: 'audio/pcm', rate: MIC_REALTIME_SAMPLE_RATE }, turn_detection: null } } },
        }))
      } catch {
        this.fail('send failed')
        return
      }
      this.opened = true
      const pending = this.pending
      this.pending = []
      this.pendingMs = 0
      for (const pcm of pending) this.sendAppend(pcm)
    }
    this.ws.onmessage = (ev) => {
      if (this.closed || this.failed) return
      const raw = typeof ev.data === 'string' ? ev.data : ''
      if (!raw) return
      let msg: { type?: string; delta?: string; error?: { message?: string } | string }
      try {
        msg = JSON.parse(raw)
      } catch {
        return
      }
      if (msg.type === 'conversation.item.input_audio_transcription.delta') {
        if (typeof msg.delta === 'string' && msg.delta) {
          this.acc += msg.delta
          const text = this.acc.trim()
          if (text && text !== this.lastText) {
            this.lastText = text
            this.cb.onText(text)
          }
        }
        return
      }
      if (msg.type === 'error') {
        const m = msg.error
        const detail = typeof m === 'string' ? m : (m?.message ?? '')
        this.fail(detail || 'realtime error')
      }
    }
    this.ws.onerror = () => this.fail('websocket error')
    this.ws.onclose = () => {
      if (!this.closed) this.fail('websocket closed')
    }
  }

  /** 发送一段 16k 单声道 PCM16。连接未就绪时先缓冲（超上限丢最旧）。 */
  sendPcm(bytes: Uint8Array): void {
    if (this.closed || this.failed || bytes.length === 0) return
    if (this.opened && this.ws.readyState === WS_OPEN) {
      this.sendAppend(bytes)
      return
    }
    this.pending.push(bytes)
    this.pendingMs += (bytes.length / 2 / MIC_REALTIME_SAMPLE_RATE) * 1000
    while (this.pendingMs > MIC_REALTIME_BUFFER_MS && this.pending.length > 1) {
      const drop = this.pending.shift()
      if (drop) this.pendingMs -= (drop.length / 2 / MIC_REALTIME_SAMPLE_RATE) * 1000
    }
  }

  private sendAppend(bytes: Uint8Array): void {
    try {
      this.ws.send(JSON.stringify({ type: 'input_audio_buffer.append', audio: base64OfBytes(bytes) }))
    } catch {
      this.fail('send failed')
    }
  }

  private fail(reason: string): void {
    if (this.failed || this.closed) return
    this.failed = true
    this.pending = []
    this.pendingMs = 0
    this.cb.onFail(reason)
  }

  /** 关闭会话（幂等；停止录音/组件卸载时调用）。不再触发回调。 */
  close(): void {
    if (this.closed) return
    this.closed = true
    this.pending = []
    this.pendingMs = 0
    try {
      this.ws.close()
    } catch {
      /* ignore */
    }
  }
}
