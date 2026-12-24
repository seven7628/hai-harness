// 段内流式无缝排播判据（src/voice/streamPlayback.ts）回归。
// 用法：npm run test:voice-stream
import assert from 'node:assert/strict'
import test from 'node:test'

import {
  STREAM_START_LEAD_MS,
  planStreamStart,
  streamCompletionMs,
  streamPlayedMs,
  streamReadyToFinish,
} from './streamPlayback'

test('planStreamStart 紧接上一帧（无缝），不重复加起步余量', () => {
  // 上一帧排到 10.00s；现在是 9.5s（还早）→ 下一帧就从 10.00s 起，不插入空隙。
  assert.equal(planStreamStart(9.5, 10.0), 10.0)
  // 第一帧（nextStartAt=0）→ 现在 + 20ms 余量。
  assert.equal(planStreamStart(5.0, 0), 5.0 + STREAM_START_LEAD_MS / 1000)
})

test('planStreamStart 来不及到达时顺延，不排到过去', () => {
  // 上一帧本应在 10.00s 结束，但现在是 10.5s（解码/网络慢了）→ 顺延到 now+20ms。
  const at = planStreamStart(10.5, 10.0)
  assert.equal(at, 10.5 + STREAM_START_LEAD_MS / 1000)
  assert.ok(at > 10.5)
})

test('streamPlayedMs 不超过整段时长，时长未知时不设上限', () => {
  assert.equal(streamPlayedMs(12.0, 10.0, 1500), 1500)
  assert.equal(streamPlayedMs(11.0, 10.0, 1500), 1000)
  assert.equal(streamPlayedMs(9.0, 10.0, 1500), 0)
  assert.equal(streamPlayedMs(13.0, 10.0, 0), 3000)
})

test('streamCompletionMs 优先用 final 元数据的总时长', () => {
  assert.equal(streamCompletionMs(11.5, 10.0, 2400), 2400)
  assert.equal(streamCompletionMs(11.5, 10.0, 0), 1500)
})

test('streamReadyToFinish：final + 无在途解码 + 全部播完才收口', () => {
  const allDone = { final: true, inflightDecodes: 0, sources: 3, ended: 3 }
  assert.equal(streamReadyToFinish(allDone), true)
  // 少了 final：还不知道有没有后续帧。
  assert.equal(streamReadyToFinish({ ...allDone, final: false }), false)
  // final 到了但最后一帧还在解码 → 提前收口会吞尾音。
  assert.equal(streamReadyToFinish({ ...allDone, inflightDecodes: 1 }), false)
  // 还有帧没放完。
  assert.equal(streamReadyToFinish({ ...allDone, ended: 2 }), false)
  // 一帧都没接到时间轴上。
  assert.equal(streamReadyToFinish({ final: true, inflightDecodes: 0, sources: 0, ended: 0 }), false)
})
