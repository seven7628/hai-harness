// 话筒（Composer 语音输入）的音频工具：PCM 采集 → 16k 单声道 Int16 → WAV。
//
// 为什么单独一份：话筒要「边说边出字」，录音过程中每 ~700ms 就把**当前累计的音频**
// 送去 STT 一次（不提交、不发送，只回显）；那需要渲染层自己拿到 PCM，而不是等
// MediaRecorder 停止后才拿到一整个 webm。采样/混音/头部的口径与实时语音的采集
// （useRealtimeVoice 的 ScriptProcessor）保持同一套实现，避免两份数学漂移。
//
// 采样率固定 16k：ASR 端点（本机 mlx_audio / 云端 OpenAI 兼容）都吃 16k 单声道 wav，
// 再高只是白传字节。

export const MIC_SAMPLE_RATE = 16000
/** 增量转写的节流间隔（毫秒）。
 *  本地 mlx_audio（Qwen3-ASR-0.6B）实测：3s→0.35s、15s→0.63s、30s→1.2s（RTF≈0.04），
 *  350ms 能稳定给出 ~3 次/秒的刷新（用户 2026-12 报「推送不够丝滑、有点卡」—— 原来 700ms
 *  一拍，加上按整拍调度，实际变成 0.7-1.4s 才蹦一次）；
 *  云端端点每发都要重传**累计**音频（按音频秒计费），间隔仍是 700ms。 */
export const MIC_PARTIAL_INTERVAL_LOCAL_MS = 350
export const MIC_PARTIAL_INTERVAL_CLOUD_MS = 700
/** 轮询节拍：必须比间隔小得多。原来直接把定时器设成间隔，上一发刚回来也要等下一个整拍
 *  （0.7s 拍 + 0.4s 请求 → 刷新变成 1.4s 一跳），这是「卡」的第二个来源。 */
export const MIC_PARTIAL_TICK_MS = 100
/** 累计音频短于这个就不发增量（几百毫秒的音频转不出东西，只是白花一次请求）。 */
export const MIC_PARTIAL_MIN_MS = 450

/** 浮点单声道 → Int16（按 ratio 降采样到 16k；ratio = ctx.sampleRate / 16000）。 */
export function downmixToInt16(input: Float32Array, ratio: number): Int16Array {
  const r = ratio > 0 ? ratio : 1
  const outLen = Math.max(1, Math.floor(input.length / r))
  const out = new Int16Array(outLen)
  for (let i = 0; i < outLen; i++) {
    const start = Math.floor(i * r)
    const end = Math.min(input.length, Math.floor((i + 1) * r))
    let sum = 0
    for (let j = start; j < end; j++) sum += input[j]
    const s = end > start ? sum / (end - start) : (input[start] ?? 0)
    const clamped = Math.max(-1, Math.min(1, s))
    out[i] = clamped < 0 ? clamped * 0x8000 : clamped * 0x7fff
  }
  return out
}

export function concatInt16(chunks: Int16Array[], total: number): Int16Array {
  const out = new Int16Array(total)
  let off = 0
  for (const c of chunks) {
    if (off >= total) break
    const n = Math.min(c.length, total - off)
    out.set(c.subarray(0, n), off)
    off += n
  }
  return out
}

export function int16Bytes(samples: Int16Array): Uint8Array {
  return new Uint8Array(samples.buffer, samples.byteOffset, samples.byteLength)
}

/** PCM16 → 带 44 字节 RIFF 头的 wav（单声道）。 */
export function pcm16ToWav(pcm: Uint8Array, sampleRate: number): Blob {
  const header = new ArrayBuffer(44)
  const v = new DataView(header)
  const writeStr = (off: number, s: string): void => {
    for (let i = 0; i < s.length; i++) v.setUint8(off + i, s.charCodeAt(i))
  }
  writeStr(0, 'RIFF')
  v.setUint32(4, 36 + pcm.byteLength, true)
  writeStr(8, 'WAVE')
  writeStr(12, 'fmt ')
  v.setUint32(16, 16, true)
  v.setUint16(20, 1, true)
  v.setUint16(22, 1, true)
  v.setUint32(24, sampleRate, true)
  v.setUint32(28, sampleRate * 2, true)
  v.setUint16(32, 2, true)
  v.setUint16(34, 16, true)
  writeStr(36, 'data')
  v.setUint32(40, pcm.byteLength, true)
  const body = pcm.buffer.slice(pcm.byteOffset, pcm.byteOffset + pcm.byteLength) as ArrayBuffer
  return new Blob([header, body], { type: 'audio/wav' })
}

export interface MicPartialDecision {
  /** 累计已采样的采样点数（16k 单声道） */
  totalSamples: number
  /** 上一次发出增量请求的时刻（ms）；0 = 还没发过 */
  lastAt: number
  /** 有一发还在途：不叠请求（本地 ASR 服务是串行的，实测两发并发 15s 音频要 2.2-2.9s，
   *  单发只要 0.63s —— 并发只会把刷新拖慢） */
  inFlight: boolean
  now: number
  /** 节流间隔（本地 350 / 云端 700） */
  intervalMs: number
}

/** 这一刻要不要发一发增量转写。纯函数：只由「够不够长 / 间隔到没到 / 有没有在途」决定。 */
export function shouldSendMicPartial(d: MicPartialDecision): boolean {
  if (d.inFlight) return false
  if (d.totalSamples * 1000 < MIC_PARTIAL_MIN_MS * MIC_SAMPLE_RATE) return false
  if (d.lastAt > 0 && d.now - d.lastAt < d.intervalMs) return false
  return true
}
