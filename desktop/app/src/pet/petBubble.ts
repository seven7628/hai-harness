// 桌宠气泡展示逻辑（纯函数）：把实时语音状态 + 文案输入映射成气泡显示/回声/正文/色调。
// 单独成文件是为了能离线回归（scripts/test-pet-bubble.mjs，esbuild + node，无需浏览器）。
//
// 关键行为（2026-12 真实场景验收修复）：
//   连续语音模式（麦克风常开）一轮回答播完后，runtime 会继续听下一段（status=listening）。
//   此时 rt 里还留着上一轮的 transcriptFinal 与 assistant chunks。旧逻辑把 listening 一律
//   当成「用户正在说话」，气泡回退显示用户自己的话（或「我在听…」），刚播完的助手回答立刻
//   看不见了。现在：listening 且上一轮已收口（有 final、没有新的 partial、有助手文本）时，
//   气泡展示上一轮问答（echo 头 + 助手回答），新一轮 speech.started 清空 final 后自动恢复。

export interface PetBubbleStrings {
  listening: string
  transcribing: string
  thinking: string
  speaking: string
  connecting: string
  error: string
}

export interface PetBubbleInput {
  visualStatus: string
  isActive: boolean
  micOn: boolean
  userText: string
  assistantText: string
  /** rt.transcriptPartial 非空：用户正在说、ASR 还没出 final */
  partialActive: boolean
  /** rt.transcriptFinal（已收口的用户一句） */
  settledUserText: string
  shownError: string
  hasTurnText: boolean
  bubbleHidden: boolean
  showSettings: boolean
  strings: PetBubbleStrings
}

export type PetBubbleRole = 'user' | 'agent' | ''

export interface PetBubbleView {
  showEcho: boolean
  bubbleMain: string
  showBubble: boolean
  /** 气泡色调 class：说话人是谁——人（认音/识别）用 is-user，Agent 播报用 is-agent。 */
  bubbleTone: string
  /** 当前说话人：user = 人在说/正在识别；agent = Agent 在播报；空 = 无人正在说（含上一轮回放）。 */
  bubbleRole: PetBubbleRole
}

/** 气泡只显示最新一条回复；长回复保留尾部（正在说出的最新内容）。 */
export function tailForBubble(text: string, max = 180): string {
  const s = text.trim()
  if (s.length <= max) return s
  return '…' + s.slice(-max)
}

export function derivePetBubble(inp: PetBubbleInput): PetBubbleView {
  const u = inp.userText.trim()
  const a = inp.assistantText.trim()
  const err = inp.shownError.trim()
  const s = inp.strings
  // 上一轮已经收口：有 transcriptFinal、没有新的 partial、且已有助手回复。
  const lastTurnSettled = Boolean(inp.settledUserText.trim() && a && !inp.partialActive)
  const showEcho = Boolean(u && a) && inp.visualStatus !== 'error' && (
    !inp.isActive || (inp.visualStatus === 'listening' && lastTurnSettled)
  )

  let bubbleMain: string
  if (showEcho) bubbleMain = tailForBubble(a)
  else if (inp.visualStatus === 'listening') bubbleMain = u || s.listening
  else if (inp.visualStatus === 'transcribing') bubbleMain = u || s.transcribing
  else if (inp.visualStatus === 'thinking') bubbleMain = u || s.thinking
  else if (inp.visualStatus === 'speaking') bubbleMain = tailForBubble(a || s.speaking)
  else if (inp.visualStatus === 'connecting') bubbleMain = s.connecting
  else if (inp.visualStatus === 'error') bubbleMain = err || s.error
  else if (a) bubbleMain = tailForBubble(a)
  else if (u) bubbleMain = tailForBubble(u)
  else bubbleMain = err

  const showBubble = !inp.showSettings && (
    inp.isActive || inp.visualStatus === 'error' || Boolean(err) || (inp.hasTurnText && !inp.bubbleHidden)
  )
  // 说话人颜色：人声（收音/识别）与 Agent 播报用两种色调 + 气泡里的角色胶囊双重编码；
  // 回放上一轮问答（showEcho）或错误态不标说话人。
  let bubbleRole: PetBubbleRole = ''
  if (inp.visualStatus === 'error') bubbleRole = ''
  else if (showEcho) bubbleRole = ''
  else if (inp.visualStatus === 'listening' || inp.visualStatus === 'transcribing') bubbleRole = 'user'
  else if (inp.visualStatus === 'speaking') bubbleRole = 'agent'
  const bubbleTone = inp.visualStatus === 'error'
    ? ' is-error'
    : (bubbleRole === 'user' ? ' is-user' : (bubbleRole === 'agent' ? ' is-agent' : ''))
  return { showEcho, bubbleMain, showBubble, bubbleTone, bubbleRole }
}
