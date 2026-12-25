// 段内流式无缝排播判据（src/voice/streamPlayback.ts）回归。
// 用法：npm run test:voice-stream
import assert from 'node:assert/strict'
import test from 'node:test'

import {
  STREAM_START_LEAD_MS,
  activeStreamChunkIndex,
  chunkMetaKey,
  claimChunkMeta,
  forgetResponseMeta,
  planStreamStart,
  pruneDeadQueuedAudio,
  rememberChunkMeta,
  rememberDeadResponse,
  shouldEndInputFor,
  streamChunkDone,
  streamChunkDurationMs,
  streamCompletionMs,
  streamFrameAction,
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

test('streamChunkDone：只有 final + 至少一帧 + 本 chunk 全部放完才收口', () => {
  const base = { startAt: 10, endAt: 10.32, durationMs: 320, final: true, sources: 1, ended: 0 }
  assert.equal(streamChunkDone(base), false) // 最后一帧还没放完
  assert.equal(streamChunkDone({ ...base, ended: 1 }), true)
  assert.equal(streamChunkDone({ ...base, ended: 1, final: false }), false) // 还有后续帧
  assert.equal(streamChunkDone({ ...base, ended: 0, sources: 0 }), false)
})

test('streamChunkDurationMs：优先 final 元数据，否则按排播窗口估算', () => {
  assert.equal(streamChunkDurationMs({ startAt: 10, endAt: 10.32, durationMs: 320, final: true, sources: 1, ended: 1 }), 320)
  assert.equal(streamChunkDurationMs({ startAt: 10, endAt: 11.0, durationMs: 0, final: true, sources: 3, ended: 3 }), 1000)
  assert.equal(streamChunkDurationMs({ startAt: 0, endAt: 0, durationMs: 0, final: false, sources: 0, ended: 0 }), 0)
})

test('activeStreamChunkIndex：按 ctx 时间轴找此刻正在出声的 chunk（跨 chunk 首尾相接）', () => {
  const chunks = [
    { startAt: 10.0, endAt: 10.96, durationMs: 960, final: true, sources: 3, ended: 3 },
    { startAt: 10.96, endAt: 13.92, durationMs: 2960, final: true, sources: 9, ended: 5 },
    { startAt: 13.92, endAt: 14.24, durationMs: 320, final: false, sources: 1, ended: 0 },
  ]
  assert.equal(activeStreamChunkIndex(chunks, 9.9), -1) // 还没起播
  assert.equal(activeStreamChunkIndex(chunks, 10.1), 0)
  assert.equal(activeStreamChunkIndex(chunks, 10.96), 1) // 边界即切到下一段
  assert.equal(activeStreamChunkIndex(chunks, 12.0), 1)
  assert.equal(activeStreamChunkIndex(chunks, 14.1), 2)
})

test('跨 chunk 接续排播：下一段 chunk 的第一帧接在上一段末尾，不截断也不留空隙', () => {
  // 场景：chunk1 两帧（0.32s each）排到 10.64；chunk2 第一帧在 10.2s 到达（chunk1 还在播）——
  // 时间轴按 planStreamStart 继续往后排 10.64，而不是从 now 重新起一条时间轴。
  const frames = [
    { arrive: 10.0, dur: 0.32 },
    { arrive: 10.15, dur: 0.32 },
    { arrive: 10.2, dur: 0.32 }, // chunk2 第一帧
    { arrive: 10.35, dur: 0.32 }, // chunk2 第二帧
  ]
  let nextStartAt = 0
  const starts: number[] = []
  for (const f of frames) {
    const startAt = planStreamStart(f.arrive, nextStartAt)
    starts.push(startAt)
    nextStartAt = startAt + f.dur
  }
  assert.equal(starts[0], 10.0 + STREAM_START_LEAD_MS / 1000)
  assert.equal(starts[1], starts[0] + 0.32)
  assert.equal(starts[2], starts[1] + 0.32) // 跨 chunk：紧接上一帧
  assert.equal(starts[3], starts[2] + 0.32)
})

test('streamFrameAction：同响应的后续 chunk 接在同一条时间轴，绝不顶掉上一段', () => {
  const cur = { responseId: 'resp1', generation: 3 }
  // 同一响应下一段 chunk（responseId/generation 相同）→ 追加，不能 stop 正在播的 chunk1。
  assert.equal(streamFrameAction(cur, { responseId: 'resp1', generation: 3 }), 'append')
  // 还没有时间轴 → 新建。
  assert.equal(streamFrameAction(null, { responseId: 'resp1', generation: 3 }), 'create')
  // 更新的 generation（新响应）→ 顶掉旧时间轴。
  assert.equal(streamFrameAction(cur, { responseId: 'resp2', generation: 4 }), 'supersede')
  // 旧 generation 的迟到帧 → 丢弃（不能把新响应截断）。
  assert.equal(streamFrameAction(cur, { responseId: 'resp0', generation: 2 }), 'drop')
})
// ── 响应分帧元数据认领（排队响应/多轮响应不互相饿死）──
// 回归 2026-12 卡住：gen7 的音频帧被后来到的 gen8/gen9 response.started 顶掉，
// 89s 一声不出。认领只按「元数据在不在 + 响应是否已死」，与 generation 新旧无关。

test('claimChunkMeta：更新的 generation 先 started，旧响应的帧照样能认领', () => {
  const pending = new Map<string, { responseId: string; generation: number }>()
  const dead = new Set<string>()
  // 服务器先发 gen7 的 chunk 元数据；紧接着 gen8 / gen9 的 response.started 已到（客户端只记最大 gen）。
  rememberChunkMeta(pending, dead, chunkMetaKey(7, 1), { responseId: 'resp_7', generation: 7 })
  const meta = claimChunkMeta(pending, dead, 7, 1)
  assert.equal(meta?.responseId, 'resp_7')
  // 同 generation+seq 的另一条响应元数据（元数据 key 唯一，不会串）
  rememberChunkMeta(pending, dead, chunkMetaKey(9, 1), { responseId: 'resp_9', generation: 9 })
  assert.equal(claimChunkMeta(pending, dead, 7, 1)?.responseId, 'resp_7')
  assert.equal(claimChunkMeta(pending, dead, 9, 1)?.responseId, 'resp_9')
  assert.equal(claimChunkMeta(pending, dead, 8, 1), null)
})

test('rememberChunkMeta / claimChunkMeta：已死响应的元数据不登记、迟到帧丢弃', () => {
  const pending = new Map<string, { responseId: string; generation: number }>()
  const dead = new Set<string>(['resp_dead'])
  rememberChunkMeta(pending, dead, chunkMetaKey(3, 1), { responseId: 'resp_dead', generation: 3 })
  assert.equal(pending.size, 0)
  pending.set(chunkMetaKey(3, 1), { responseId: 'resp_dead', generation: 3 })
  assert.equal(claimChunkMeta(pending, dead, 3, 1), null)
})

test('rememberChunkMeta：新响应 started 不会清掉别的响应元数据（没有清空入口）', () => {
  const pending = new Map<string, { responseId: string; generation: number }>()
  const dead = new Set<string>()
  rememberChunkMeta(pending, dead, chunkMetaKey(7, 1), { responseId: 'resp_7', generation: 7 })
  // 新响应 started 只是另一条事件：这里再登记 gen8 的元数据，gen7 的必须还在。
  rememberChunkMeta(pending, dead, chunkMetaKey(8, 1), { responseId: 'resp_8', generation: 8 })
  assert.equal(pending.get(chunkMetaKey(7, 1))?.responseId, 'resp_7')
  assert.equal(claimChunkMeta(pending, dead, 7, 1)?.responseId, 'resp_7')
})

test('forgetResponseMeta：只清该响应，同 generation 键前缀兜底不误伤其他响应', () => {
  const pending = new Map<string, { responseId: string; generation: number }>()
  const dead = new Set<string>()
  rememberChunkMeta(pending, dead, chunkMetaKey(7, 1), { responseId: 'resp_7', generation: 7 })
  rememberChunkMeta(pending, dead, chunkMetaKey(8, 1), { responseId: 'resp_8', generation: 8 })
  forgetResponseMeta(pending, 'resp_7')
  assert.equal(claimChunkMeta(pending, dead, 7, 1), null)
  assert.equal(claimChunkMeta(pending, dead, 8, 1)?.responseId, 'resp_8')
})

test('pruneDeadQueuedAudio：丢掉已死响应的排队音频并 revoke，保留其他响应', () => {
  const revoked: string[] = []
  const queue = [
    { meta: { responseId: 'resp_dead', generation: 7 }, url: 'blob:dead-1' },
    { meta: { responseId: 'resp_live', generation: 9 }, url: 'blob:live-1' },
    { meta: { responseId: 'resp_dead', generation: 7 }, url: 'blob:dead-2' },
  ]
  const keep = pruneDeadQueuedAudio(queue, new Set(['resp_dead']), (u) => revoked.push(u))
  assert.deepEqual(keep.map((q) => q.url), ['blob:live-1'])
  assert.deepEqual(revoked, ['blob:dead-1', 'blob:dead-2'])
})

test('shouldEndInputFor：只结束匹配的 input，迟到旧段 ended 不掐新 input', () => {
  assert.equal(shouldEndInputFor('in_2', 'in_1'), false)
  assert.equal(shouldEndInputFor('in_1', 'in_1'), true)
  assert.equal(shouldEndInputFor('in_1', ''), true) // 兼容不带 input_id 的旧服务端
  assert.equal(shouldEndInputFor(null, 'in_1'), false)
  assert.equal(shouldEndInputFor(null, ''), false)
})

test('rememberDeadResponse：集合有界（只留最近 max 个）且幂等', () => {
  const dead = new Set<string>()
  for (let i = 0; i < 150; i++) rememberDeadResponse(dead, `resp_${i}`, 128)
  assert.equal(dead.size, 128)
  assert.equal(dead.has('resp_0'), false)
  assert.equal(dead.has('resp_21'), false)
  assert.equal(dead.has('resp_22'), true)
  assert.equal(dead.has('resp_149'), true)
  rememberDeadResponse(dead, 'resp_149', 128)
  assert.equal(dead.size, 128)
  rememberDeadResponse(dead, '', 128)
  assert.equal(dead.size, 128)
})
