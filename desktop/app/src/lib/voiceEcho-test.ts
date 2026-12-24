// 输入框语音文本口径单测：钉住「什么时候显示 / 隐去」「话筒增量怎么接在草稿后面」。
import test from 'node:test'
import assert from 'node:assert/strict'
import { appendDraftText, composerPreviewOf, stabilizeTranscript, voiceEchoOf } from './voiceEcho'

const NO_PET = { text: '', live: false, show: false }

test('说话中显示增量文本，live=true', () => {
  const v = voiceEchoOf({ status: 'listening', transcriptPartial: '你好', transcriptFinal: '' })
  assert.deepEqual(v, { text: '你好', live: true, show: true })
})

test('增量优先于终稿（同一轮里 partial 更新更快）', () => {
  const v = voiceEchoOf({ status: 'listening', transcriptPartial: '你好世', transcriptFinal: '旧的一句' })
  assert.equal(v.text, '你好世')
  assert.equal(v.live, true)
})

test('transcribing / thinking 仍显示，落终稿后 live=false', () => {
  assert.equal(voiceEchoOf({ status: 'transcribing', transcriptPartial: '你好' }).show, true)
  const settled = voiceEchoOf({ status: 'thinking', transcriptPartial: '', transcriptFinal: '你好世界。' })
  assert.deepEqual(settled, { text: '你好世界。', live: false, show: true })
})

test('回答一开始（speaking / ready）就隐去，不挂上一句的字幕', () => {
  for (const status of ['speaking', 'ready', 'interrupted', 'error', 'idle']) {
    const v = voiceEchoOf({ status, transcriptPartial: '', transcriptFinal: '你好世界。' })
    assert.deepEqual(v, { text: '', live: false, show: false }, status)
  }
})

test('没有文本 / 没有实时状态时不接管输入框', () => {
  assert.equal(voiceEchoOf(undefined).show, false)
  assert.equal(voiceEchoOf(null).show, false)
  assert.equal(voiceEchoOf({ status: 'listening', transcriptPartial: '', transcriptFinal: '' }).show, false)
})

test('正在看子智能体时不显示桌宠语音文本（那是另一个输入目标）', () => {
  const v = voiceEchoOf({ status: 'listening', transcriptPartial: '你好' }, true)
  assert.deepEqual(v, { text: '', live: false, show: false })
})

test('草稿拼接：空草稿直接是增量；非空补一个空格；已有空白不再补', () => {
  assert.equal(appendDraftText('', '你好'), '你好')
  assert.equal(appendDraftText('我的问题：', '你好'), '我的问题： 你好')
  assert.equal(appendDraftText('我的问题： ', '你好'), '我的问题： 你好')
  assert.equal(appendDraftText('已有草稿', ''), '已有草稿')
})

test('录音中：输入框显示「原草稿 + 增量」，live=true（复用运行中呼吸动效）', () => {
  const v = composerPreviewOf({ micBase: '我的问题：', micLive: '你好', recording: true, petEcho: NO_PET })
  assert.deepEqual(v, { text: '我的问题： 你好', live: true, show: true })
})

test('录音中还没出字 / 已停止：不接管输入框（交回草稿，不闪空）', () => {
  assert.equal(composerPreviewOf({ micBase: '', micLive: '', recording: true, petEcho: NO_PET }).show, false)
  assert.equal(composerPreviewOf({ micBase: '', micLive: '你好', recording: false, petEcho: NO_PET }).show, false)
})

test('话筒优先于桌宠语音文本（同一时间只有一个面）', () => {
  const pet = { text: '桌宠那句', live: true, show: true }
  const v = composerPreviewOf({ micBase: '', micLive: '话筒这句', recording: true, petEcho: pet })
  assert.equal(v.text, '话筒这句')
  assert.equal(v.live, true)
  const petOnly = composerPreviewOf({ micBase: '', micLive: '', recording: false, petEcho: pet })
  assert.deepEqual(petOnly, pet)
})

test('不回退：新版本变短时已显示的字不删，追加时原样跟最新', () => {
  // 正常的追加
  assert.equal(stabilizeTranscript('你好', '你好世界'), '你好世界')
  // 一模一样 / 上一版为空
  assert.equal(stabilizeTranscript('你好', '你好'), '你好')
  assert.equal(stabilizeTranscript('', '你好'), '你好')
  // 新版本变短（这一版少吃了一个词）→ 已显示的字留着，不回缩
  assert.equal(stabilizeTranscript('你好世界', '你好'), '你好世界')
  // 模型在前面改了词：以新版本为准（硬留旧字会和后面接不上）
  assert.equal(stabilizeTranscript('你好世界', '尼好世界啊'), '尼好世界啊')
})
