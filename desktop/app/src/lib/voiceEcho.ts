// 主窗口输入框里的「语音识别回显」判定（用户 2026-12 决策 A：只回显，不写草稿、不发送）。
//
// 抽成纯函数是因为「什么时候显示 / 什么时候隐去」是产品决定，写死在 Composer 的 JSX 里
// 没法测：改错一个状态就会变成「说完了文本还赖在输入框里」或「回答都开始了还挂着旧字幕」。
// 语音唯一入口是桌宠，主窗口只读 voice.global 这一条实时状态。

export interface VoiceEchoInput {
  status?: string
  transcriptPartial?: string
  transcriptFinal?: string
}

export interface VoiceEchoView {
  /** 要显示的文本（partial 优先，没有就用终稿）；空串 = 什么都不画 */
  text: string
  /** true = 说话中（还在长字），false = 已经落到终稿 */
  live: boolean
  show: boolean
}

// 只有「这一轮还没开始回答」时才回显：回答一旦开始（speaking / ready / interrupted / error），
// 输入框就该空着等用户打字，不能挂着上一句的识别文本。
const ECHO_STATUSES = new Set(['listening', 'transcribing', 'thinking'])

export function voiceEchoOf(rt: VoiceEchoInput | null | undefined, focused = false): VoiceEchoView {
  if (!rt || focused) return { text: '', live: false, show: false }
  const partial = rt.transcriptPartial ?? ''
  const text = partial || rt.transcriptFinal || ''
  if (text === '' || !ECHO_STATUSES.has(rt.status ?? '')) return { text: '', live: false, show: false }
  return { text, live: partial !== '', show: true }
}

// 话筒（Composer 自己的录音）的增量识别文本：录音中就显示，live=true（还在长字）；
// 停止后到整段落定前 live=false（不再呼吸，但文本不闪掉）。
export function micEchoOf(partial: string, recording: boolean): VoiceEchoView {
  const text = partial.trim()
  if (!text) return { text: '', live: false, show: false }
  return { text, live: recording, show: true }
}
