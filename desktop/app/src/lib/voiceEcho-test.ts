// 输入框语音回显口径单测：钉住「什么时候显示 / 隐去」这条产品决定（决策 A：只回显）。
import test from 'node:test'
import assert from 'node:assert/strict'
import { micEchoOf, voiceEchoOf } from './voiceEcho'

test('说话中显示增量文本，live=true', () => {
  const v = voiceEchoOf({ status: 'listening', transcriptPartial: '你好', transcriptFinal: '' })
  assert.deepEqual(v, { text: '你好', live: true, show: true })
})

test('增量优先于终稿（同一轮里 partial 更新更快）', () => {
  const v = voiceEchoOf({ status: 'listening', transcriptPartial: '你好世', transcriptFinal: '旧的一句' })
  assert.equal(v.text, '你好世')
  assert.equal(v.live, true)
})

test('transcribing / thinking 仍回显，落终稿后 live=false', () => {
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

test('没有文本 / 没有实时状态时不画空条', () => {
  assert.equal(voiceEchoOf(undefined).show, false)
  assert.equal(voiceEchoOf(null).show, false)
  assert.equal(voiceEchoOf({ status: 'listening', transcriptPartial: '', transcriptFinal: '' }).show, false)
})

test('正在看子智能体时不回显（那是另一个输入目标）', () => {
  const v = voiceEchoOf({ status: 'listening', transcriptPartial: '你好' }, true)
  assert.deepEqual(v, { text: '', live: false, show: false })
})

test('话筒增量：录音中显示且 live=true，停止后（还在整段转写）仍显示但不呼吸', () => {
  assert.deepEqual(micEchoOf('你好', true), { text: '你好', live: true, show: true })
  assert.deepEqual(micEchoOf('你好', false), { text: '你好', live: false, show: true })
})

test('话筒增量：空文本不画空条（还没识别出字 / 已清空）', () => {
  assert.deepEqual(micEchoOf('', true), { text: '', live: false, show: false })
  assert.deepEqual(micEchoOf('   ', true), { text: '', live: false, show: false })
})
