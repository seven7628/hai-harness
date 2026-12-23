// 桌宠气泡展示逻辑回归（纯函数 petBubble）：连续语音模式一轮播完后气泡应保留助手回复，
// 而不是回退显示用户自己的话（2026-12 真实场景验收修复）。
// 用法：npm run test:pet-bubble
import { build } from 'esbuild'
import assert from 'node:assert'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const outdir = mkdtempSync(join(tmpdir(), 'pet-bubble-'))
await build({
  entryPoints: [join(__dirname, '../src/pet/petBubble.ts')],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir,
  logLevel: 'silent',
})
const { derivePetBubble, tailForBubble } = require(join(outdir, 'petBubble.js'))

const strings = {
  listening: '我在听…',
  transcribing: '正在识别…',
  thinking: '让我想想…',
  speaking: '我在回答…',
  connecting: '连接语音中…',
  error: '语音出了点问题',
}
const base = {
  visualStatus: 'listening',
  isActive: true,
  micOn: true,
  userText: '你好，请用一句话介绍你自己。',
  assistantText: '我是你的软件工程助手，能帮你写代码和调试。',
  partialActive: false,
  settledUserText: '你好，请用一句话介绍你自己。',
  shownError: '',
  hasTurnText: true,
  bubbleHidden: false,
  showSettings: false,
  strings,
}
const view = (patch) => derivePetBubble({ ...base, ...patch })

let passed = 0
function check(name, cond) {
  assert.ok(cond, name)
  passed++
  console.log(`PASS ${name}`)
}

// 1) 修复点：麦克风常开、上一轮已收口（listening）→ 展示上一轮问答（echo + 助手回复）
{
  const v = view({})
  check('listening 收口后保留助手回复为气泡正文', v.bubbleMain === base.assistantText)
  check('listening 收口后显示用户回声头（echo）', v.showEcho === true)
  check('listening 收口后气泡保持可见', v.showBubble === true)
  check('listening 收口后（回放上一轮）不标说话人、中性色调', v.bubbleTone === '' && v.bubbleRole === '')
}

// 1b) 说话人颜色：人声（listening/transcribing）→ is-user；Agent 播报（speaking）→ is-agent
{
  const listening = view({ userText: '今天', partialActive: true, settledUserText: '' })
  check('人声收音：is-user + role=user', listening.bubbleTone === ' is-user' && listening.bubbleRole === 'user')
  const transcribing = view({ visualStatus: 'transcribing', isActive: true, userText: '', settledUserText: '' })
  check('ASR 识别中：is-user + role=user', transcribing.bubbleTone === ' is-user' && transcribing.bubbleRole === 'user')
  const speaking = view({ visualStatus: 'speaking', isActive: true, assistantText: '正在播报的回答' })
  check('Agent 播报：is-agent + role=agent', speaking.bubbleTone === ' is-agent' && speaking.bubbleRole === 'agent')
  const thinking = view({ visualStatus: 'thinking', isActive: true })
  check('思考中：中性（不冒充任何一方在说话）', thinking.bubbleTone === '' && thinking.bubbleRole === '')
  const err = view({ visualStatus: 'error', isActive: false, shownError: '网络断开' })
  check('错误：is-error 且不标说话人', err.bubbleTone === ' is-error' && err.bubbleRole === '')
}

// 2) 用户开始新一句（partial 到达）→ 立刻显示用户正在说的话，不叠上一轮回复
{
  const v = view({ userText: '今天', partialActive: true, settledUserText: '' })
  check('新一句 partial：不显示 echo', v.showEcho === false)
  check('新一句 partial：正文是用户正在说的话', v.bubbleMain === '今天')
}

// 3) 刚开麦还没说话（无文本）→ 占位文案
{
  const v = view({ userText: '', assistantText: '', hasTurnText: false, settledUserText: '' })
  check('空态：占位「我在听…」', v.bubbleMain === strings.listening)
}

// 4) 识别中 / 思考中 → 显示用户原话，不显示上一轮回复
{
  const transcribing = view({ visualStatus: 'transcribing', isActive: true, userText: '', settledUserText: '', partialActive: false })
  check('transcribing：占位「正在识别…」', transcribing.bubbleMain === strings.transcribing && !transcribing.showEcho)
  const thinking = view({ visualStatus: 'thinking', isActive: true })
  check('thinking：显示用户 final', thinking.bubbleMain === base.userText && !thinking.showEcho)
}

// 5) 播报中 → 显示助手（流式）文本
{
  const v = view({ visualStatus: 'speaking', isActive: true, userText: '问题', settledUserText: '问题', assistantText: '正在说的回答' })
  check('speaking：显示助手回答', v.bubbleMain === '正在说的回答' && !v.showEcho)
}

// 6) 麦克风关闭（非活跃）且一轮已结束 → echo + 助手回复
{
  const v = view({ visualStatus: 'ready', isActive: false, micOn: false })
  check('mic 关：echo 展示问答', v.showEcho === true && v.bubbleMain === base.assistantText)
  check('mic 关：20s 折叠后气泡隐藏', view({ visualStatus: 'ready', isActive: false, micOn: false, bubbleHidden: true }).showBubble === false)
}

// 7) 出错优先显示错误
{
  const v = view({ visualStatus: 'error', isActive: false, shownError: '网络断开' })
  check('error：显示错误文案', v.bubbleMain === '网络断开' && v.bubbleTone === ' is-error')
}

// 8) 长回复截尾、设置面板展开时气泡隐藏
{
  const long = 'x'.repeat(300)
  check('tailForBubble 截尾保留尾部', tailForBubble(long, 180).startsWith('…') && tailForBubble(long, 180).length === 181)
  check('设置面板展开：气泡隐藏', view({ showSettings: true }).showBubble === false)
}

console.log(`PET_BUBBLE_TEST_PASS (${passed} checks)`)
