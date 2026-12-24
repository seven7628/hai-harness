// 输入框的「语音识别文本」口径（用户 2026-12 决策 A + 后续「不要分两层」）：
//
// 只有一个面 —— **输入框本身**。识别文本直接画在 textarea 里（值 = 原草稿 + 识别文本），
// 盒子复用运行中那套呼吸动效（`.composer[data-live]`），不再另起一条「回显条」。
//
// 两个来源共用一个显示位：
//   · 本窗口话筒（正在录音）：显示「录音前的草稿 + 当前增量」，停止时提交进草稿；
//   · 桌宠实时语音（voice.global）：只显示，**不进草稿、不参与发送**（发送走语音会话）。
//
// 抽成纯函数是因为「什么时候显示/隐去」是产品决定，写死在 JSX 里没法测：改错一个状态
// 就会变成「说完了文本还赖在输入框里」或「回答都开始了还挂着旧字幕」。

export interface VoiceEchoInput {
  status?: string
  transcriptPartial?: string
  transcriptFinal?: string
}

export interface VoiceEchoView {
  /** 要显示的文本；空串 = 不接管输入框 */
  text: string
  /** true = 还在长字（说话中 / 录音中） */
  live: boolean
  show: boolean
}

// 桌宠实时语音只在「这一轮还没开始回答」时显示：回答一旦开始（speaking / ready /
// interrupted / error），输入框就该回到用户自己的草稿，不能挂着上一句的识别文本。
const ECHO_STATUSES = new Set(['listening', 'transcribing', 'thinking'])

export function voiceEchoOf(rt: VoiceEchoInput | null | undefined, focused = false): VoiceEchoView {
  if (!rt || focused) return { text: '', live: false, show: false }
  const partial = rt.transcriptPartial ?? ''
  const text = partial || rt.transcriptFinal || ''
  if (text === '' || !ECHO_STATUSES.has(rt.status ?? '')) return { text: '', live: false, show: false }
  return { text, live: partial !== '', show: true }
}

/** 把一句话接到草稿末尾：原草稿末尾不是空白就补一个空格（与「语音文本进草稿」同一口径）。 */
export function appendDraftText(base: string, seg: string): string {
  if (!seg) return base
  if (!base) return seg
  return base + (/\s$/.test(base) ? '' : ' ') + seg
}

export interface ComposerPreviewInput {
  /** 录音开始那一刻的草稿（冻结）：增量文本接在它后面显示 */
  micBase: string
  /** 话筒当前的增量识别文本（空 = 还没识别出字） */
  micLive: string
  recording: boolean
  petEcho: VoiceEchoView
}

/**
 * 输入框此刻要显示什么：
 *   · 话筒在录音且已出字 → 原草稿 + 增量（live=true，停止时提交进草稿）；
 *   · 否则看桌宠实时语音（只显示，不进草稿）；
 *   · 都没有 → 交给输入框自己的草稿（show=false）。
 */
export function composerPreviewOf(input: ComposerPreviewInput): VoiceEchoView {
  if (input.recording && input.micLive.trim() !== '') {
    return { text: appendDraftText(input.micBase, input.micLive.trim()), live: true, show: true }
  }
  if (input.petEcho.show) return input.petEcho
  return { text: '', live: false, show: false }
}

/**
 * 增量识别文本的合并：**只挡回退**。
 *
 * 每次增量都是把**整段音频重转一遍**，模型偶尔会给出比上一版更短的结果（这一版少吃了一个
 * 词）。直接整个替换，输入框里的字就会往回缩一下 —— 看着像卡了一下。这里只在「新版本是上一版
 * 的前缀、而且更短」时保留上一版；其余一律以新版本为准（模型改写前面的词就跟着改，
 * 硬留着旧字会和后面的内容接不上）。停止时整段转写会把整句重新润色成终稿。
 */
export function stabilizeTranscript(prev: string, next: string): string {
  if (!prev) return next
  if (next.length < prev.length && prev.startsWith(next)) return prev
  return next
}
