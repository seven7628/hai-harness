// 语音播报渲染层投影（voiceStore）行为回归：voice_event → 任务/段状态、失败可见、播放状态。
// 用法：npm run test:voice
import { build } from 'esbuild'
import assert from 'node:assert'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'

const __dirname = fileURLToPath(new URL('.', import.meta.url))
const require = createRequire(import.meta.url)
const dir = mkdtempSync(join(tmpdir(), 'voice-store-'))
const outdir = join(dir, 'build')
await build({
  entryPoints: [
    join(__dirname, '../src/voice/voiceStore.ts'),
    join(__dirname, '../src/voice/latencyModel.ts'),
  ],
  bundle: true,
  format: 'cjs',
  platform: 'node',
  outdir,
  logLevel: 'silent',
})
const { useVoiceStore } = require(join(outdir, 'voiceStore.js'))
const { buildLatencyViewModel, formatLatencyMs, latencyTotalMs, latencyTotalEstimated } = require(join(outdir, 'latencyModel.js'))

const sid = 's1'
const apply = (kind, ev) => useVoiceStore.getState().applyVoiceEvent(sid, kind, ev)

apply('speech', {
  type: 'speech.task.created',
  speech_task_id: 'spt_resp1_g1',
  response_id: 'resp1',
  generation: 1,
  payload: { response_id: 'resp1', generation: 1 },
})
apply('speech', {
  type: 'speech.segment.created',
  speech_task_id: 'spt_resp1_g1',
  segment_id: 'seg1',
  sequence: 1,
  payload: { segment_id: 'seg1', sequence: 1, text: '你好。' },
})
apply('speech', {
  type: 'speech.segment.ready',
  speech_task_id: 'spt_resp1_g1',
  segment_id: 'seg1',
  sequence: 1,
  payload: {
    segment_id: 'seg1', sequence: 1, text: '你好。', duration_ms: 300,
    audio_ref: { sha256: 'a'.repeat(64), mime: 'audio/wav', bytes: 1000, duration_ms: 300, alt: '语音合成片段' },
  },
})
apply('speech', {
  type: 'speech.task.completed',
  speech_task_id: 'spt_resp1_g1',
  response_id: 'resp1',
  generation: 1,
  payload: { segment_count: 1, total_duration_ms: 300 },
})
let sess = useVoiceStore.getState().sessions[sid]
let task = sess.tasks['spt_resp1_g1']
assert.equal(task.status, 'completed')
assert.equal(task.segments.seg1.status, 'ready')
assert.equal(task.segments.seg1.audioRef.mime, 'audio/wav')
assert.equal(task.segments.seg1.audioRef.sha256, 'a'.repeat(64))
assert.equal(sess.activeTaskId, 'spt_resp1_g1')

useVoiceStore.getState().setSegmentStatus(sid, 'spt_resp1_g1', 'seg1', 'playing')
assert.equal(useVoiceStore.getState().sessions[sid].tasks['spt_resp1_g1'].segments.seg1.status, 'playing')
useVoiceStore.getState().setSegmentStatus(sid, 'spt_resp1_g1', 'seg1', 'played')
assert.equal(useVoiceStore.getState().sessions[sid].tasks['spt_resp1_g1'].segments.seg1.status, 'played')

// 任务失败：错误码/消息必须落进状态（UI 显示原因，不是转圈）
apply('speech', {
  type: 'speech.task.failed',
  speech_task_id: 'spt_resp2_g1',
  response_id: 'resp2',
  payload: { error_code: 'tts_timeout', message: 'tts timeout' },
})
sess = useVoiceStore.getState().sessions[sid]
task = sess.tasks['spt_resp2_g1']
assert.equal(task.status, 'failed')
assert.equal(task.errorCode, 'tts_timeout')
assert.equal(task.errorMessage, 'tts timeout')
assert.equal(sess.error, 'tts timeout')

// kind=error（配置/宿主错误）可见
apply('error', { code: 'speech_config_invalid', message: 'bad config' })
assert.equal(useVoiceStore.getState().sessions[sid].error, 'bad config')

// 取消：段/任务状态都落 cancelled
apply('speech', { type: 'speech.task.created', speech_task_id: 'spt_resp3', response_id: 'resp3', payload: {} })
apply('speech', { type: 'speech.segment.created', speech_task_id: 'spt_resp3', segment_id: 'seg3', sequence: 1, payload: { text: 'x' } })
apply('speech', { type: 'speech.segment.cancelled', speech_task_id: 'spt_resp3', segment_id: 'seg3', sequence: 1, payload: {} })
apply('speech', { type: 'speech.task.cancelled', speech_task_id: 'spt_resp3', response_id: 'resp3', payload: { reason: 'user_stop' } })
task = useVoiceStore.getState().sessions[sid].tasks['spt_resp3']
assert.equal(task.status, 'cancelled')
assert.equal(task.segments.seg3.status, 'cancelled')

// P2 realtime_voice 投影：server_sequence 去重 + 状态机 + 字幕/块/打断/失败可见
const rtApply = (env) => useVoiceStore.getState().applyVoiceEnvelope(sid, env)
rtApply({ type: 'voice.session.ready', server_sequence: 1, payload: { voice_session_id: 'vs_1', instance_epoch: 42, barge_in: false, endpointing: { silence_ms: 600 } } })
let rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'ready')
assert.equal(rt.connected, true)
assert.equal(rt.voiceSessionId, 'vs_1')
assert.equal(rt.instanceEpoch, 42)
// duplicate server_sequence ignored
rtApply({ type: 'voice.speech.started', server_sequence: 1, payload: { turn_id: 't1' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.status, 'ready')
rtApply({ type: 'voice.input.accepted', server_sequence: 2, payload: { input_id: 'in1' } })
rtApply({ type: 'voice.speech.started', server_sequence: 3, payload: { turn_id: 't1' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'listening')
assert.equal(rt.turnId, 't1')
rtApply({ type: 'voice.speech.ended', server_sequence: 4, payload: { turn_id: 't1' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.status, 'transcribing')
rtApply({ type: 'voice.transcript.final', server_sequence: 5, payload: { turn_id: 't1', text: '你好世界。' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'thinking')
assert.equal(rt.transcriptFinal, '你好世界。')
rtApply({ type: 'voice.turn.committed', server_sequence: 6, payload: { turn_id: 't1', text: '你好世界。' } })
rtApply({ type: 'voice.response.started', server_sequence: 7, generation: 1, payload: { response_id: 'resp1', turn_id: 't1', generation: 1 } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.responseId, 'resp1')
assert.equal(rt.generation, 1)
rtApply({ type: 'voice.response.chunk', server_sequence: 8, generation: 1, payload: { response_id: 'resp1', chunk_id: 'seg1', chunk_seq: 1, text: '你好世界。', duration_ms: 1000 } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'speaking')
assert.equal(rt.chunks.seg1.status, 'ready')
assert.equal(rt.chunkOrder[0], 'seg1')
rtApply({ type: 'voice.response.chunk.updated', server_sequence: 9, generation: 1, payload: { response_id: 'resp1', chunk_id: 'seg1', chunk_seq: 1, status: 'played', played_ms: 1000, duration_ms: 1000 } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.chunks.seg1.status, 'played')
rtApply({ type: 'voice.response.ended', server_sequence: 10, generation: 1, payload: { response_id: 'resp1', reason: 'completed' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.status, 'ready')
// 关键字打断（voice.barge_in）：上一句增量字幕清空，状态由随后的 interrupted 决定
rtApply({ type: 'voice.transcript.partial', server_sequence: 10.5, payload: { input_id: 'in1', turn_id: 't1', text: '停一' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.transcriptPartial, '停一')
rtApply({ type: 'voice.barge_in', server_sequence: 10.6, payload: { input_id: 'in1', reason: 'keyword', keyword: '停一下' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.transcriptPartial, '')
// interrupt path + stale generation/chunk status
rtApply({ type: 'voice.response.interrupted', server_sequence: 11, generation: 2, payload: { response_id: 'resp2', generation: 2, reason: 'user_stop' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.status, 'interrupted')
rtApply({ type: 'voice.response.failed', server_sequence: 12, generation: 2, payload: { response_id: 'resp2', code: 'tts_failed', error: 'tts failed' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'error')
assert.equal(rt.error, 'tts failed')
// no_speech 可见
rtApply({ type: 'voice.turn.cancelled', server_sequence: 13, payload: { reason: 'no_speech' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'ready')
assert.equal(rt.error, '未识别到语音')
// voice_event kind 映射（桥把 voice.error 映射成 kind=error，payload 里带 voice.* type）
apply('error', { type: 'voice.error', server_sequence: 15, payload: { code: 'asr_error', message: 'asr boom' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'error')
assert.equal(rt.error, 'asr boom')
// resync clears partial state and exposes reason
rtApply({ type: 'voice.session.resync_required', server_sequence: 16, payload: { reason: 'sequence_gap', snapshot: { generation: 3 } } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.error, 'sequence_gap')
assert.equal(rt.generation, 3)
assert.equal(rt.transcriptFinal, '')

// New VoiceSession: server_sequence restarts at 1; old dedupe table must reset.
rtApply({ type: 'voice.session.ready', server_sequence: 1, payload: { voice_session_id: 'vs_2', instance_epoch: 43, barge_in: false } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.voiceSessionId, 'vs_2')
assert.equal(rt.status, 'ready')
assert.equal(rt.seenSequences.includes(1), true)
rtApply({ type: 'voice.input.accepted', server_sequence: 2, payload: { input_id: 'in2' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.status, 'listening')
// Duplicate ready seq 1 for the same session is ignored.
rtApply({ type: 'voice.session.ready', server_sequence: 1, payload: { voice_session_id: 'vs_2' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.status, 'listening')

// Interrupted clears chunk state; resumed restores snapshot transcript/chunks.
rtApply({ type: 'voice.response.started', server_sequence: 3, generation: 5, payload: { response_id: 'resp9', generation: 5 } })
rtApply({ type: 'voice.response.chunk', server_sequence: 4, generation: 5, payload: { response_id: 'resp9', chunk_id: 'c1', chunk_seq: 1, text: '旧块', duration_ms: 500 } })
rtApply({ type: 'voice.response.interrupted', server_sequence: 5, generation: 5, payload: { response_id: 'resp9', generation: 5, reason: 'user_stop' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'interrupted')
assert.deepEqual(rt.chunks, {})
rtApply({
  type: 'voice.session.resumed',
  server_sequence: 6,
  payload: {
    snapshot: {
      voice_session_id: 'vs_2',
      generation: 6,
      active_turn_id: 't9',
      active_response_id: 'resp9',
      turns: [{ id: 't9', transcript: { text: '恢复字幕' } }],
      responses: [{ id: 'resp9', chunks: [{ id: 'c1', sequence: 1, speak_text: '恢复块', status: 'delivered', duration_ms: 500, played_ms: 0 }] }],
    },
  },
})
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'ready')
assert.equal(rt.transcriptFinal, '恢复字幕')
assert.equal(rt.chunks.c1.text, '恢复块')
assert.equal(rt.chunks.c1.status, 'delivered')
assert.equal(rt.chunkOrder[0], 'c1')

// ── 实时语音首声延迟分解：voice.latency 投影 / 本机测量合并 / 历史 / 会话重置 ──
const sidLat = 's_lat'
const latApply = (env) => useVoiceStore.getState().applyVoiceEnvelope(sidLat, env)
latApply({ type: 'voice.session.ready', server_sequence: 1, payload: { voice_session_id: 'vs_lat', endpointing: { silence_ms: 600 } } })
const latencyTrace = {
  turn_id: 't_lat1',
  input_id: 'in_lat1',
  response_id: 'resp_lat1',
  generation: 1,
  status: 'first_audio',
  anchor: 'speech_end',
  endpoint_reason: 'manual',
  server_total_ms: 1110,
  stages: [
    { key: 'silence_wait', duration_ms: 600, start_ms: 0, end_ms: 600, kind: 'measured' },
    { key: 'asr', duration_ms: 150, start_ms: 600, end_ms: 750, kind: 'measured' },
    { key: 'llm_start', duration_ms: 50, start_ms: 750, end_ms: 800, kind: 'measured' },
    { key: 'first_words', duration_ms: 100, start_ms: 800, end_ms: 900, kind: 'measured' },
    { key: 'first_sentence', duration_ms: 20, start_ms: 900, end_ms: 920, kind: 'measured' },
    { key: 'first_sound', duration_ms: 180, start_ms: 920, end_ms: 1100, kind: 'measured' },
    { key: 'delivery', duration_ms: 10, start_ms: 1100, end_ms: 1110, kind: 'measured' },
  ],
  settings: { silence_ms: 600, speech_start_ms: 60, first_segment_length: 24, max_wait_ms: 300, streaming: 0 },
  providers: { asr: 'fake', llm: 'test-model', tts: 'fake/fake-tts' },
}
latApply({
  type: 'voice.latency', server_sequence: 2, generation: 1,
  payload: { turn_id: 't_lat1', response_id: 'resp_lat1', latency: latencyTrace },
})
let rtLat = useVoiceStore.getState().sessions[sidLat].realtime
assert.equal(rtLat.latency.turnId, 't_lat1')
assert.equal(rtLat.latency.status, 'first_audio')
assert.equal(rtLat.latency.stages.length, 7)
assert.equal(rtLat.latency.providers.llm, 'test-model')
assert.equal(rtLat.latencyHistory.length, 1)

// 本机播放等待 / 到耳总计合并进同一轮，且不能覆盖服务端阶段与状态。
useVoiceStore.getState().recordRealtimePlaybackLatency(sidLat, {
  responseId: 'resp_lat1', generation: 1, clientWaitMs: 25, clientTotalMs: 1200,
})
rtLat = useVoiceStore.getState().sessions[sidLat].realtime
assert.equal(rtLat.latency.clientWaitMs, 25)
assert.equal(rtLat.latency.clientTotalMs, 1200)
assert.equal(rtLat.latency.status, 'first_audio')
assert.equal(rtLat.latency.stages.length, 7)

let vm = buildLatencyViewModel(rtLat.latency)
assert.equal(vm.totalMs, 1200)
assert.equal(vm.totalKind, 'measured')
assert.equal(vm.uplinkMs, 65) // 1200 - 1110 - 25
assert.deepEqual(vm.groups.map((g) => g.key), ['listening', 'replying', 'delivery'])
assert.equal(vm.groups[0].rows.find((r) => r.key === 'uplink').kind, 'estimated')
assert.equal(vm.groups[2].rows.find((r) => r.key === 'playback_wait').durationMs, 25)
assert.equal(vm.settings.find((s) => s.key === 'silence_ms').value, 600)
assert.equal(formatLatencyMs(1234, true), '~1.23 s')
assert.equal(formatLatencyMs(42), '42 ms')
assert.equal(latencyTotalMs(rtLat.latency), 1200)
assert.equal(latencyTotalEstimated(rtLat.latency), false)

// 客户端锚点偏晚（PTT 停顿后 VAD 先端点）：不能用更小的 clientTotal 截断总耗时。
const lateAnchorVm = buildLatencyViewModel({ ...rtLat.latency, clientWaitMs: 25, clientTotalMs: 500 })
assert.equal(lateAnchorVm.uplinkMs, 0)
assert.equal(lateAnchorVm.totalMs, 1135)
assert.equal(lateAnchorVm.totalKind, 'estimated')

// 服务端后续 latency 更新保留本机测量。
latApply({
  type: 'voice.latency', server_sequence: 3, generation: 1,
  payload: { turn_id: 't_lat1', response_id: 'resp_lat1', latency: { ...latencyTrace, status: 'first_audio' } },
})
rtLat = useVoiceStore.getState().sessions[sidLat].realtime
assert.equal(rtLat.latency.clientTotalMs, 1200)
assert.equal(rtLat.latency.clientWaitMs, 25)

// 新的一轮成为当前 trace，旧轮保留在历史里。
latApply({
  type: 'voice.latency', server_sequence: 4, generation: 2,
  payload: {
    turn_id: 't_lat2', response_id: 'resp_lat2',
    latency: {
      ...latencyTrace, turn_id: 't_lat2', response_id: 'resp_lat2', generation: 2,
      status: 'measuring', server_total_ms: 100,
      stages: [{ key: 'silence_wait', duration_ms: 100, start_ms: 0, end_ms: 100, kind: 'measured' }],
    },
  },
})
rtLat = useVoiceStore.getState().sessions[sidLat].realtime
assert.equal(rtLat.latency.turnId, 't_lat2')
assert.equal(rtLat.latencyHistory.length, 2)
assert.equal(rtLat.latencyHistory[0].turnId, 't_lat1')
assert.equal(rtLat.latencyHistory[1].turnId, 't_lat2')

// 新 VoiceSession（server_sequence 从 1 重来）清空当前 trace 与历史。
latApply({ type: 'voice.session.ready', server_sequence: 1, payload: { voice_session_id: 'vs_lat_new' } })
rtLat = useVoiceStore.getState().sessions[sidLat].realtime
assert.equal(rtLat.latency, undefined)
assert.equal(rtLat.latencyHistory.length, 0)

// resume 快照里的 turn.latency 可以恢复面板。
const sidResume = 's_lat_resume'
useVoiceStore.getState().applyVoiceEnvelope(sidResume, {
  type: 'voice.session.ready', server_sequence: 1, payload: { voice_session_id: 'vs_lr' },
})
useVoiceStore.getState().applyVoiceEnvelope(sidResume, {
  type: 'voice.session.resumed', server_sequence: 2,
  payload: {
    snapshot: {
      voice_session_id: 'vs_lr', generation: 1,
      turns: [{
        id: 't_resume',
        latency: {
          turn_id: 't_resume', status: 'first_audio', anchor: 'speech_end', server_total_ms: 500,
          stages: [{ key: 'asr', duration_ms: 100, start_ms: 0, end_ms: 100, kind: 'measured' }],
        },
      }],
    },
  },
})
const rtResume = useVoiceStore.getState().sessions[sidResume].realtime
assert.equal(rtResume.latency.turnId, 't_resume')
assert.equal(rtResume.latency.serverTotalMs, 500)
assert.equal(rtResume.latencyHistory.length, 1)

// voice.transcript.partial：说话中的增量回显，只覆盖 transcriptPartial ——
// 不改状态、不动终稿（终稿只由 voice.transcript.final 落）。
rtApply({ type: 'voice.transcript.partial', server_sequence: 50, payload: { turn_id: 't9', text: '再说一句' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.transcriptPartial, '再说一句')
assert.equal(rt.transcriptFinal, '恢复字幕')
assert.equal(rt.status, 'ready')
// 说话中的自然序列：started → partial（逐次覆盖）→ ended → final（清 partial）
rtApply({ type: 'voice.speech.started', server_sequence: 51, payload: { turn_id: 't10' } })
rtApply({ type: 'voice.transcript.partial', server_sequence: 52, payload: { turn_id: 't10', text: '你好' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.transcriptPartial, '你好')
assert.equal(rt.status, 'listening')
rtApply({ type: 'voice.transcript.partial', server_sequence: 53, payload: { turn_id: 't10', text: '你好世界' } })
assert.equal(useVoiceStore.getState().sessions[sid].realtime.transcriptPartial, '你好世界')
// speech.ended → transcribing 之间保留最后一段增量（否则输入框/气泡先清空再蹦终稿，闪一下）
rtApply({ type: 'voice.speech.ended', server_sequence: 54, payload: { turn_id: 't10' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'transcribing')
assert.equal(rt.transcriptPartial, '你好世界')
rtApply({ type: 'voice.transcript.final', server_sequence: 55, payload: { turn_id: 't10', text: '你好世界。' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.transcriptFinal, '你好世界。')
assert.equal(rt.transcriptPartial, '')
// 放弃的回合（no_speech）必须清 partial，不能把上一段残留文本留在界面上
rtApply({ type: 'voice.speech.started', server_sequence: 56, payload: { turn_id: 't11' } })
rtApply({ type: 'voice.transcript.partial', server_sequence: 57, payload: { turn_id: 't11', text: '嗯' } })
rtApply({ type: 'voice.turn.cancelled', server_sequence: 58, payload: { turn_id: 't11', reason: 'no_speech' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'ready')
assert.equal(rt.transcriptPartial, '')

// 后台任务汇报轮（M1）：voice.turn.started{kind:background_report} → 清用户转写/进 thinking，
// voice.background.task 投影任务状态，voice.turn.ignored 清回显且不写红色错误。
rtApply({
  type: 'voice.turn.started', server_sequence: 60,
  payload: { turn_id: 't_bg', kind: 'background_report', task_id: 'task_9', task_name: '查天气', status: 'completed' },
})
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'thinking')
assert.equal(rt.turnId, 't_bg')
assert.equal(rt.turnKind, 'background_report')
assert.equal(rt.backgroundTaskId, 'task_9')
assert.equal(rt.backgroundTaskName, '查天气')
rtApply({
  type: 'voice.background.task', server_sequence: 61,
  payload: { phase: 'submitting', task_id: 'task_9', task_name: '查天气', turn_id: 't_bg', status: 'completed' },
})
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.backgroundTasks.task_9.phase, 'submitting')
assert.equal(rt.backgroundTasks.task_9.turnId, 't_bg')
rtApply({
  type: 'voice.turn.ignored', server_sequence: 62,
  payload: { turn_id: 't_ign', reason: 'backchannel', text: '嗯嗯' },
})
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'ready')
assert.equal(rt.ignoredReason, 'backchannel')
assert.equal(rt.error, undefined)
// 归属门忽略后的 turn.cancelled(ignored:*) 也不应写错误
rtApply({ type: 'voice.turn.cancelled', server_sequence: 63, payload: { turn_id: 't_ign', reason: 'ignored:backchannel' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.error, undefined)
// 转写中按停止（turn.cancelled reason=user_stop）也是正常取消，不写红色错误态
rtApply({ type: 'voice.turn.cancelled', server_sequence: 64, payload: { turn_id: 't_stop', reason: 'user_stop' } })
rt = useVoiceStore.getState().sessions[sid].realtime
assert.equal(rt.status, 'ready')
assert.equal(rt.error, undefined)

console.log('VOICE_STORE_TEST_PASS')
process.exit(0)
