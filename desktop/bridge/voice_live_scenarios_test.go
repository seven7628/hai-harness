package main

// 真实语音场景验证台（默认 skip，仅 VOICE_LIVE_TEST=1 时跑）：
//
//	真实 ASR（X-ASR-zh-en /v1/realtime :8001 给说话中回显 + Qwen3-ASR 整段终稿 :8000）
//	真实 TTS（mlx_audio :8000，段内流式）
//	真实 Speech Runtime + Voice Runtime（配置对齐 bridge voiceSessionCreateCmd + toSpeechPolicy）
//	可控 Agent（流式文本 + 真实取消语义；LLM 本身是确定性的本地 stub，避免外网额度/波动）
//	模拟客户端：按真实客户端协议回 chunk_ack / playback.started|progress|completed|interrupted，
//	  并在虚拟时间轴上播报音频（可按播放时长收口）；模拟麦克风按 20ms 帧喂 PCM，
//	  连续听时在 voice.speech.ended 后重开 input（与桌宠 useRealtimeVoice 一致）。
//
// 目的：在没有人工点麦克风的情况下精确控制「何时开口 / 何时打断 / 打断几次」，
// 量出各阶段时延、打断触发/停播时延、端点检测结果与多轮/多打断行为。
//
// 模型路径：MLX_AUDIO_ASR_MODEL / MLX_AUDIO_TTS_MODEL（缺省用 ~/workspace/local-speech/models 下的目录）。

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events/integration"
	"github.com/seven7628/hai-harness/speech"
	speechtts "github.com/seven7628/hai-harness/speech/tts"
	"github.com/seven7628/hai-harness/voice"
	voiceasr "github.com/seven7628/hai-harness/voice/asr"
)

// ───────────────────────── 事件 / 音频收集 ─────────────────────────

type simEvent struct {
	at time.Time
	ev voice.ControlEvent
}

type simAudio struct {
	at    time.Time
	frame voice.AudioFrame
}

// simOut 实现 voice.Outbound（非阻塞：只追加切片 + 唤醒信号）。
type simOut struct {
	mu     sync.Mutex
	events []simEvent
	audios []simAudio
	wake   chan struct{}
}

func newSimOut() *simOut { return &simOut{wake: make(chan struct{}, 1)} }

func (o *simOut) signal() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *simOut) EmitControl(ev voice.ControlEvent) {
	o.mu.Lock()
	o.events = append(o.events, simEvent{at: time.Now(), ev: ev})
	o.mu.Unlock()
	o.signal()
}

func (o *simOut) EmitAudio(frame voice.AudioFrame) error {
	cp := frame
	cp.Data = append([]byte(nil), frame.Data...)
	o.mu.Lock()
	o.audios = append(o.audios, simAudio{at: time.Now(), frame: cp})
	o.mu.Unlock()
	o.signal()
	return nil
}

func (o *simOut) eventsSnapshot() []simEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]simEvent(nil), o.events...)
}

func (o *simOut) audiosSnapshot() []simAudio {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]simAudio(nil), o.audios...)
}

// waitEvent 等到满足 pred 的控制事件出现（返回该事件）。
func (o *simOut) waitEvent(t *testing.T, timeout time.Duration, what string, pred func(simEvent) bool) simEvent {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		for _, e := range o.eventsSnapshot() {
			if pred(e) {
				return e
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	var types []string
	for _, e := range o.eventsSnapshot() {
		typ := e.ev.Type
		if typ == "voice.barge_in" || typ == "voice.error" || typ == "voice.turn.cancelled" || typ == "voice.turn.failed" ||
			typ == "voice.response.interrupted" || typ == "voice.response.failed" || typ == "voice.response.ended" ||
			typ == "voice.speech.ended" || typ == "voice.turn.committed" || typ == "voice.turn.completed" ||
			typ == "voice.transcript.final" {
			typ += "(" + fmt.Sprint(e.ev.Payload["reason"], e.ev.Payload["code"], e.ev.Payload["too_short"]) + ")"
		}
		types = append(types, typ)
	}
	t.Fatalf("timeout waiting for %s (%v); events=%v", what, timeout, types)
	return simEvent{}
}

func (o *simOut) countEvents(typ string) int {
	n := 0
	for _, e := range o.eventsSnapshot() {
		if e.ev.Type == typ {
			n++
		}
	}
	return n
}

func (o *simOut) eventsOf(typ string) []simEvent {
	var out []simEvent
	for _, e := range o.eventsSnapshot() {
		if e.ev.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// ───────────────────────── 模拟客户端（ack / 播放时间轴 / 麦克风） ─────────────────────────

type simChunk struct {
	metaKey    string
	respID     string
	chunkID    string
	gen        uint64
	seq        uint64
	stream     bool
	final      bool
	metaDurMs  float64
	framesMs   float64
	startAt    time.Time
	started    bool
	completed  bool
	progressAt time.Time
	firstFrame bool
}

func (c *simChunk) durMs() float64 {
	if c.metaDurMs > 0 {
		return c.metaDurMs
	}
	return c.framesMs
}

func (c *simChunk) endAt() time.Time {
	if c.startAt.IsZero() {
		return time.Time{}
	}
	d := c.durMs()
	if d <= 0 {
		d = 100 // 未知时长兜底（不应发生）
	}
	return c.startAt.Add(time.Duration(d * float64(time.Millisecond)))
}

type simResp struct {
	id         string
	gen        uint64
	dead       bool
	deadReason string
	chunks     map[string]*simChunk // key: fmt("%d:%d", gen, seq)
	order      []string
	cursorEnd  time.Time
	baseMs     float64
	firstPlay  time.Time
}

type micSeg struct {
	label string
	pcm   []byte
	off   int
}

type micSegLog struct {
	onset   time.Time
	last    time.Time
	fedMs   int
	dropped int
}

type simClient struct {
	rt  *voice.Runtime
	out *simOut
	t   *testing.T

	mu sync.Mutex
	// 开关
	aec          bool
	autoInput    bool
	format       voice.AudioFormat
	eventCursor  int
	audioCursor  int
	inputID      string
	inputCounter int
	pendingOpen  bool
	closed       bool

	// 录制/断言用
	resps       map[string]*simResp
	playedAt    map[string]time.Time // response_id -> 第一次 playback.started 的时刻
	playEndAt   map[string]time.Time // response_id -> 最后一块 completed 的时刻（近似整条播完）
	stopAt      map[string]time.Time // response_id -> 被打断/失败时客户端停播的时刻
	interrupted map[string]float64   // response_id -> 停播时已播毫秒
	chunkDone   map[string]time.Time // "resp:seq" -> playback.completed 时刻
	segments    map[string][]*micSegLog
	segQueue    []*micSeg
	curSeg      *micSeg
	curLog      *micSegLog
	nextMicAt   time.Time
	framesSent  int
	bytesSent   int
	// 错误记录
	errors []string
	done   chan struct{}
	wg     sync.WaitGroup
}

func newSimClient(t *testing.T, rt *voice.Runtime, out *simOut, aec bool) *simClient {
	c := &simClient{
		rt: rt, out: out, t: t, aec: aec, autoInput: true,
		format:      voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20},
		resps:       map[string]*simResp{},
		playedAt:    map[string]time.Time{},
		playEndAt:   map[string]time.Time{},
		stopAt:      map[string]time.Time{},
		interrupted: map[string]float64{},
		chunkDone:   map[string]time.Time{},
		segments:    map[string][]*micSegLog{},
		done:        make(chan struct{}),
	}
	c.wg.Add(1)
	go c.loop()
	return c
}

func (c *simClient) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
	close(c.done)
	c.wg.Wait()
}

func (c *simClient) send(msg any) {
	if err := c.rt.Send(msg); err != nil && !errors.Is(err, context.Canceled) {
		c.recordErr("rt.Send(%T): %v", msg, err)
	}
}

func (c *simClient) recordErr(format string, args ...any) {
	c.mu.Lock()
	c.errors = append(c.errors, fmt.Sprintf(format, args...))
	c.mu.Unlock()
}

// Say 往「麦克风」里排一段语音（排在当前段之后；中间空隙由静音帧填满，节拍 20ms/帧）。
func (c *simClient) Say(label string, pcm []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.segQueue = append(c.segQueue, &micSeg{label: label, pcm: append([]byte(nil), pcm...)})
}

func (c *simClient) segLog(label string) *micSegLog {
	c.mu.Lock()
	defer c.mu.Unlock()
	ls := c.segments[label]
	if len(ls) == 0 {
		return nil
	}
	cp := *ls[len(ls)-1]
	return &cp
}

// waitSegFed 等到指定 label 的语音帧全部喂进麦克风（返回日志快照）。
func (c *simClient) waitSegFed(label string, timeout time.Duration) *micSegLog {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		lg := c.segLog(label)
		if lg != nil && lg.fedMs > 0 {
			c.mu.Lock()
			cur := c.curSeg
			done := cur == nil || cur.label != label
			c.mu.Unlock()
			if done {
				return lg
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	return c.segLog(label)
}

func (c *simClient) waitInputActive(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		ok := c.inputID != ""
		c.mu.Unlock()
		if ok {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

func (c *simClient) waitPlayed(respID string, timeout time.Duration) (time.Time, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		at, ok := c.playedAt[respID]
		c.mu.Unlock()
		if ok {
			return at, true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Time{}, false
}

func (c *simClient) waitPlayEnd(respID string, timeout time.Duration) (time.Time, bool) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		at, ok := c.playEndAt[respID]
		c.mu.Unlock()
		if ok {
			return at, true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return time.Time{}, false
}

func (c *simClient) stoppedAt(respID string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.stopAt[respID]
	return at, ok
}

func (c *simClient) loop() {
	defer c.wg.Done()
	tk := time.NewTicker(5 * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-c.out.wake:
		case <-tk.C:
		}
		c.pump()
	}
}

func (c *simClient) pump() {
	now := time.Now()
	// 1) 新事件
	c.out.mu.Lock()
	evStart := c.eventCursor
	evTotal := len(c.out.events)
	var evs []simEvent
	if evTotal > evStart {
		evs = append(evs, c.out.events[evStart:evTotal]...)
	}
	c.eventCursor = evTotal
	auStart := c.audioCursor
	auTotal := len(c.out.audios)
	var aus []simAudio
	if auTotal > auStart {
		aus = append(aus, c.out.audios[auStart:auTotal]...)
	}
	c.audioCursor = auTotal
	c.out.mu.Unlock()

	c.mu.Lock()
	for _, e := range evs {
		c.onEventLocked(e, now)
	}
	for _, a := range aus {
		c.onAudioLocked(a, now)
	}
	c.tickPlaybackLocked(now)
	c.tickMicLocked(now)
	c.mu.Unlock()
}

func (c *simClient) newInputIDLocked() string {
	c.inputCounter++
	return fmt.Sprintf("in_%d", c.inputCounter)
}

func (c *simClient) openInputLocked() {
	if c.inputID != "" || !c.autoInput {
		return
	}
	id := c.newInputIDLocked()
	c.inputID = id
	c.nextMicAt = time.Now().Add(20 * time.Millisecond)
	c.send(voice.MsgInputStarted{InputID: id, Format: c.format, PTT: true, AEC: c.aec})
}

func (c *simClient) onEventLocked(e simEvent, now time.Time) {
	ev := e.ev
	switch ev.Type {
	case "voice.session.ready":
		c.openInputLocked()
	case "voice.input.accepted":
		if id, _ := ev.Payload["input_id"].(string); id != "" {
			c.inputID = id
		}
	case "voice.speech.ended":
		ended, _ := ev.Payload["input_id"].(string)
		if c.inputID != "" && (ended == "" || ended == c.inputID) {
			id := c.inputID
			c.inputID = "" // 旧 input 结束；下一拍重开新 input（与桌宠连续听一致）
			c.send(voice.MsgInputStopped{InputID: id, Reason: "endpoint"})
			c.pendingOpen = true
		}
	case "voice.response.started":
		if rid, _ := ev.Payload["response_id"].(string); rid != "" {
			gen := numU64(ev.Payload["generation"])
			if c.resps[rid] == nil {
				c.resps[rid] = &simResp{id: rid, gen: gen, chunks: map[string]*simChunk{}}
			} else if gen != 0 {
				c.resps[rid].gen = gen
			}
		}
	case "voice.response.chunk":
		c.onChunkMetaLocked(ev.Payload)
	case "voice.response.interrupted":
		c.onResponseDeadLocked(ev.Payload, "interrupted", now)
	case "voice.response.failed":
		c.onResponseDeadLocked(ev.Payload, "failed", now)
	case "voice.response.ended":
		// 响应正常收口：时间轴自然播完即可；不标记 dead（可能还有收口后到达的元数据）。
	case "voice.session.closed", "voice.session.resource_required":
		c.recordErr("session event %s", ev.Type)
	}
}

func (c *simClient) onChunkMetaLocked(p map[string]any) {
	respID := strAny(p["response_id"])
	chunkID := strAny(p["chunk_id"])
	seq := numU64(p["chunk_seq"])
	gen := numU64(p["generation"])
	stream, _ := p["stream"].(bool)
	final, _ := p["final"].(bool)
	dur := float64(numU64(p["duration_ms"]))
	if respID == "" || seq == 0 {
		return
	}
	r := c.resps[respID]
	if r == nil {
		r = &simResp{id: respID, gen: gen, chunks: map[string]*simChunk{}}
		c.resps[respID] = r
	}
	if r.dead {
		return
	}
	key := fmt.Sprintf("%d:%d", gen, seq)
	ch := r.chunks[key]
	if ch == nil {
		ch = &simChunk{metaKey: key, respID: respID, chunkID: chunkID, gen: gen, seq: seq, stream: stream}
		r.chunks[key] = ch
		r.order = append(r.order, key)
	}
	if chunkID != "" {
		ch.chunkID = chunkID
	}
	if stream {
		ch.stream = true
	}
	if !stream {
		ch.final = true
	}
	if dur > 0 {
		ch.metaDurMs = dur
	}
	if final {
		ch.final = true
		if dur > 0 {
			ch.metaDurMs = dur
		}
	}
}

func (c *simClient) onResponseDeadLocked(p map[string]any, kind string, now time.Time) {
	respID := strAny(p["response_id"])
	gen := numU64(p["generation"])
	epoch := numU64(p["playback_epoch"])
	if epoch == 0 {
		epoch = 1
	}
	if respID == "" {
		return
	}
	r := c.resps[respID]
	if r == nil {
		r = &simResp{id: respID, gen: gen, chunks: map[string]*simChunk{}}
		c.resps[respID] = r
	}
	if r.dead {
		return
	}
	r.dead = true
	r.deadReason = kind

	// 找正在播 / 已起播的块。
	var active *simChunk
	for _, key := range r.order {
		ch := r.chunks[key]
		if ch.started && !ch.completed {
			active = ch
		}
	}
	if kind == "interrupted" {
		if active != nil {
			played := clampMs(float64(now.Sub(active.startAt).Milliseconds()), active.durMs())
			c.interrupted[respID] = played
			c.stopAt[respID] = now
			c.send(voice.MsgPlayback{Progress: voice.PlaybackProgress{
				ResponseID: respID, Generation: gen, ChunkID: active.chunkID, ChunkSeq: active.seq,
				Status: "interrupted", PlayedMs: int64(played), AudioPositionMs: int64(played), PlaybackEpoch: epoch,
			}})
		} else {
			// 还没有任何块起播（在途/缓冲中）：像真实客户端那样补一条 0 进度回执，
			// 让服务端的 settlement_pending 收口（否则要等 SealWindow 定时器）。
			pos := int64(numU64(p["confirmed_position_ms"]))
			c.interrupted[respID] = 0
			c.stopAt[respID] = now
			c.send(voice.MsgPlayback{Progress: voice.PlaybackProgress{
				ResponseID: respID, Generation: gen,
				Status: "interrupted", PlayedMs: 0, AudioPositionMs: pos, PlaybackEpoch: epoch,
			}})
		}
	} else {
		c.stopAt[respID] = now
	}
}

func (c *simClient) onAudioLocked(a simAudio, now time.Time) {
	fr := a.frame
	r := c.resps[fr.ResponseID]
	if r == nil {
		r = &simResp{id: fr.ResponseID, gen: fr.Generation, chunks: map[string]*simChunk{}}
		c.resps[fr.ResponseID] = r
	}
	if r.dead {
		return // 已死响应的迟到帧：丢弃（客户端 deadResponses 语义）
	}
	key := fmt.Sprintf("%d:%d", fr.Generation, uint64(fr.ChunkSeq))
	ch := r.chunks[key]
	if ch == nil {
		// 没有元数据的帧：真实客户端也会丢弃（claimChunkMeta 返回 null）。
		return
	}
	// 每次收到音频帧都回 chunk_ack（释放投递额度）——与真实客户端一致。
	c.send(voice.MsgChunkAck{
		ResponseID: fr.ResponseID, ChunkID: ch.chunkID, ChunkSeq: ch.seq,
		Generation: fr.Generation, PlaybackEpoch: 1,
	})
	dur := audioFrameDurationMs(fr)
	if dur <= 0 {
		dur = 100
	}
	ch.framesMs += dur
	if !ch.firstFrame {
		ch.firstFrame = true
		if ch.startAt.IsZero() {
			base := now.Add(35 * time.Millisecond) // 模拟 decodeAudioData + AudioContext 起播余量
			if r.cursorEnd.After(base) {
				base = r.cursorEnd
			}
			ch.startAt = base
		}
	}
	if !ch.stream {
		ch.final = true
	}
	// 整条响应时间轴尾部顺延：本块结束晚于 cursorEnd 时更新。
	if end := ch.startAt.Add(time.Duration(ch.durMs() * float64(time.Millisecond))); end.After(r.cursorEnd) {
		r.cursorEnd = end
	}
	// 非流式块：头部元数据已带 duration_ms，但若帧时长更长/未知，按解析值更新。
	if !ch.stream && ch.framesMs > ch.metaDurMs {
		ch.metaDurMs = ch.framesMs
	}
}

func (c *simClient) tickPlaybackLocked(now time.Time) {
	for _, r := range c.resps {
		if r.dead {
			continue
		}
		// 按 seq 顺序推进（map 遍历顺序随机，先按 order 排序收集）
		for _, key := range r.order {
			ch := r.chunks[key]
			if ch.completed || ch.startAt.IsZero() {
				continue
			}
			if !ch.started && !now.Before(ch.startAt) {
				ch.started = true
				if r.firstPlay.IsZero() {
					r.firstPlay = now
					c.playedAt[r.id] = now
				}
				c.send(voice.MsgPlayback{Progress: voice.PlaybackProgress{
					ResponseID: r.id, Generation: ch.gen, ChunkID: ch.chunkID, ChunkSeq: ch.seq,
					Status: "started", PlaybackEpoch: 1,
				}})
				ch.progressAt = now.Add(250 * time.Millisecond)
			}
			if !ch.started {
				continue
			}
			dur := ch.durMs()
			if ch.progressAt.IsZero() {
				ch.progressAt = now.Add(250 * time.Millisecond)
			}
			if now.After(ch.progressAt) && now.Before(ch.endAt()) {
				played := clampMs(float64(now.Sub(ch.startAt).Milliseconds()), dur)
				c.send(voice.MsgPlayback{Progress: voice.PlaybackProgress{
					ResponseID: r.id, Generation: ch.gen, ChunkID: ch.chunkID, ChunkSeq: ch.seq,
					Status: "progress", PlayedMs: int64(played), AudioPositionMs: int64(r.baseMs + played),
					PlaybackEpoch: 1,
				}})
				ch.progressAt = now.Add(250 * time.Millisecond)
			}
			if ch.final && !now.Before(ch.endAt()) {
				ch.completed = true
				done := ch.endAt()
				c.chunkDone[fmt.Sprintf("%s:%d", r.id, ch.seq)] = done
				if prev, ok := c.playEndAt[r.id]; !ok || done.After(prev) {
					c.playEndAt[r.id] = done
				}
				r.baseMs += dur
				c.send(voice.MsgPlayback{Progress: voice.PlaybackProgress{
					ResponseID: r.id, Generation: ch.gen, ChunkID: ch.chunkID, ChunkSeq: ch.seq,
					Status: "completed", PlayedMs: int64(dur), AudioPositionMs: int64(r.baseMs),
					PlaybackEpoch: 1,
				}})
			}
		}
	}
}

const simFrameBytes = 640 // 20ms @16k mono pcm16

func (c *simClient) tickMicLocked(now time.Time) {
	if c.pendingOpen && c.inputID == "" {
		c.pendingOpen = false
		c.openInputLocked()
	}
	if c.inputID == "" {
		return
	}
	if c.nextMicAt.IsZero() {
		c.nextMicAt = now
	}
	if now.Sub(c.nextMicAt) > 40*time.Millisecond {
		c.nextMicAt = now // 落后太多不追帧（保持实时节奏）
	}
	for !now.Before(c.nextMicAt) {
		frame := make([]byte, simFrameBytes)
		if c.curSeg == nil && len(c.segQueue) > 0 {
			c.curSeg = c.segQueue[0]
			c.segQueue = c.segQueue[1:]
			c.curLog = &micSegLog{}
			c.segments[c.curSeg.label] = append(c.segments[c.curSeg.label], c.curLog)
		}
		if c.curSeg != nil {
			remain := c.curSeg.pcm[c.curSeg.off:]
			n := simFrameBytes
			if len(remain) < n {
				n = len(remain)
			}
			copy(frame[:n], remain[:n])
			if n < simFrameBytes {
				for i := n; i < simFrameBytes; i += 2 {
					frame[i], frame[i+1] = 0, 0
				}
			}
			if c.curLog.onset.IsZero() {
				c.curLog.onset = c.nextMicAt
			}
			c.curSeg.off += n
			c.curLog.last = c.nextMicAt.Add(20 * time.Millisecond)
			c.curLog.fedMs += 20
			if c.curSeg.off >= len(c.curSeg.pcm) {
				c.curSeg = nil
				c.curLog = nil
			}
		}
		c.send(voice.MsgAudioFrame{InputID: c.inputID, Data: frame})
		c.framesSent++
		c.bytesSent += len(frame)
		c.nextMicAt = c.nextMicAt.Add(20 * time.Millisecond)
	}
}

// ───────────────────────── 脚本化 Agent（模拟 LLM 流式 + 取消语义） ─────────────────────────

type agentReply struct {
	Text         string
	FirstDelay   time.Duration // SubmitTurn 后到第一个 delta 的延迟（模拟 LLM TTFT / 思考）
	ChunkRunes   int
	ChunkEvery   time.Duration
	NoResponseOn bool // 可选：先不响应（测试“思考中被打断”）
}

type agentSubmitRec struct {
	At     time.Time
	TurnID string
	Text   string
	Reply  string
}

type agentCancelRec struct {
	At     time.Time
	RunID  string
	TurnID string
}

type scriptAgent struct {
	mu       sync.Mutex
	rt       *voice.Runtime
	replies  []agentReply
	replyIdx int
	submits  []agentSubmitRec
	cancels  []agentCancelRec
	ignored  []string
	runs     map[string]context.CancelFunc
	runTurn  map[string]string
	runResp  map[string]string
	runSeq   int
	respSeq  int
	ctx      context.Context
	wg       sync.WaitGroup
	onSubmit func(req voice.SubmitTurnRequest)
}

func newScriptAgent(ctx context.Context) *scriptAgent {
	return &scriptAgent{ctx: ctx, runs: map[string]context.CancelFunc{}, runTurn: map[string]string{}, runResp: map[string]string{}}
}

func (a *scriptAgent) addReplies(rs ...agentReply) {
	a.mu.Lock()
	a.replies = append(a.replies, rs...)
	a.mu.Unlock()
}

func (a *scriptAgent) SubmitTurn(_ context.Context, req voice.SubmitTurnRequest) (voice.SubmitTurnResult, error) {
	a.mu.Lock()
	if a.replyIdx >= len(a.replies) {
		a.ignored = append(a.ignored, req.Text)
		a.mu.Unlock()
		return voice.SubmitTurnResult{Status: voice.SubmitAccepted, RunID: "run_none"}, nil
	}
	rep := a.replies[a.replyIdx]
	a.replyIdx++
	a.runSeq++
	runID := fmt.Sprintf("run_%d", a.runSeq)
	a.respSeq++
	respID := fmt.Sprintf("resp_%d", a.respSeq)
	runCtx, cancel := context.WithCancel(a.ctx)
	a.runs[runID] = cancel
	a.runTurn[runID] = req.TurnID
	a.runResp[runID] = respID
	a.submits = append(a.submits, agentSubmitRec{At: time.Now(), TurnID: req.TurnID, Text: req.Text, Reply: rep.Text})
	cb := a.onSubmit
	a.mu.Unlock()
	if cb != nil {
		cb(req)
	}
	a.wg.Add(1)
	go a.run(runCtx, req, runID, respID, rep)
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted, RunID: runID}, nil
}

func (a *scriptAgent) run(ctx context.Context, req voice.SubmitTurnRequest, runID, respID string, rep agentReply) {
	defer a.wg.Done()
	send := func(ev voice.AgentEvent) {
		if a.rt == nil {
			return
		}
		ev.TurnID, ev.RunID, ev.ResponseID, ev.Timestamp = req.TurnID, runID, respID, time.Now()
		_ = a.rt.Send(voice.MsgAgentEvent{Event: ev})
	}
	if rep.NoResponseOn {
		// 模拟「还在 thinking、尚未产生 response」：只等取消/超时。
		<-ctx.Done()
		send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, Status: "cancelled"})
		return
	}
	send(voice.AgentEvent{Kind: voice.AgentResponseStartedEv, Model: "script-agent"})
	if rep.FirstDelay > 0 {
		tm := time.NewTimer(rep.FirstDelay)
		select {
		case <-ctx.Done():
			tm.Stop()
			a.recordCancel(runID, req.TurnID)
			send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, Status: "cancelled"})
			return
		case <-tm.C:
		}
	}
	runes := []rune(rep.Text)
	chunk := rep.ChunkRunes
	if chunk <= 0 {
		chunk = 4
	}
	every := rep.ChunkEvery
	if every <= 0 {
		every = 25 * time.Millisecond
	}
	var seq uint64
	var acc strings.Builder
	for i := 0; i < len(runes); i += chunk {
		end := i + chunk
		if end > len(runes) {
			end = len(runes)
		}
		part := string(runes[i:end])
		acc.WriteString(part)
		seq++
		send(voice.AgentEvent{Kind: voice.AgentResponseDeltaEv, Sequence: seq, Text: part})
		if end < len(runes) {
			tm := time.NewTimer(every)
			select {
			case <-ctx.Done():
				tm.Stop()
				a.recordCancel(runID, req.TurnID)
				send(voice.AgentEvent{Kind: voice.AgentResponseCancelledEv, Text: acc.String(), CancelReason: "user_barge_in"})
				send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, Status: "cancelled"})
				return
			case <-tm.C:
			}
		}
	}
	send(voice.AgentEvent{Kind: voice.AgentResponseCompletedEv, Text: acc.String(), Complete: true})
	send(voice.AgentEvent{Kind: voice.AgentRunEndedEv, Status: "completed"})
	a.mu.Lock()
	delete(a.runs, runID)
	a.mu.Unlock()
}

func (a *scriptAgent) recordCancel(runID, turnID string) {
	a.mu.Lock()
	a.cancels = append(a.cancels, agentCancelRec{At: time.Now(), RunID: runID, TurnID: turnID})
	a.mu.Unlock()
}

func (a *scriptAgent) CancelRun(_ context.Context, req voice.CancelRunRequest) error {
	a.mu.Lock()
	cancel := a.runs[req.RunID]
	turnID := a.runTurn[req.RunID]
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// 对「尚未产出 response」的 thinking 轮也记录一次取消（run goroutine 里也会记）。
	if cancel == nil && turnID != "" {
		a.recordCancel(req.RunID, turnID)
	}
	return nil
}

func (a *scriptAgent) InjectContext(context.Context, voice.ContextNote) error { return nil }
func (a *scriptAgent) SubmitBackgroundReport(context.Context, voice.SubmitBackgroundReportRequest) (voice.SubmitTurnResult, error) {
	return voice.SubmitTurnResult{Status: voice.SubmitAccepted}, nil
}

func (a *scriptAgent) submitSnapshot() []agentSubmitRec {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]agentSubmitRec(nil), a.submits...)
}

func (a *scriptAgent) cancelSnapshot() []agentCancelRec {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]agentCancelRec(nil), a.cancels...)
}

func (a *scriptAgent) wait() { a.wg.Wait() }

// ───────────────────────── 场景环境装配 ─────────────────────────

type scenarioOpts struct {
	BargeInVAD bool
	AEC        bool
	SilenceMs  int // 0 = 默认（Silero 300）
	Replies    []agentReply
}

type liveScenario struct {
	t        *testing.T
	out      *simOut
	sim      *simClient
	rt       *voice.Runtime
	speechRT *speech.Runtime
	agent    *scriptAgent
	store    *speech.MemoryAudioStore
	speechEv []speechEvRec
	speechMu sync.Mutex
}

type speechEvRec struct {
	at  time.Time
	typ string
}

func scenarioEnv(t *testing.T, name string) (asrModel, ttsModel, mlxBase, rtBase, rtModel string) {
	t.Helper()
	home, _ := os.UserHomeDir()
	def := func(env, rel string) string {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
		p := filepath.Join(home, "workspace", "local-speech", "models", rel)
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return ""
	}
	asrModel = def("MLX_AUDIO_ASR_MODEL", "Qwen3-ASR-0.6B-8bit")
	ttsModel = def("MLX_AUDIO_TTS_MODEL", "Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit")
	mlxBase = strings.TrimSpace(os.Getenv("MLX_AUDIO_BASE_URL"))
	if mlxBase == "" {
		mlxBase = "http://127.0.0.1:8000"
	}
	rtBase = strings.TrimSpace(os.Getenv("MLX_AUDIO_REALTIME_BASE_URL"))
	if rtBase == "" {
		rtBase = "http://127.0.0.1:8001"
	}
	rtModel = strings.TrimSpace(os.Getenv("MLX_AUDIO_REALTIME_MODEL"))
	if rtModel == "" {
		rtModel = "x-asr-zh-en-480ms"
	}
	if asrModel == "" || ttsModel == "" {
		t.Skipf("%s: 需要 MLX_AUDIO_ASR_MODEL / MLX_AUDIO_TTS_MODEL（本机模型目录）", name)
	}
	return
}

func newLiveScenario(t *testing.T, opts scenarioOpts) *liveScenario {
	t.Helper()
	if os.Getenv("VOICE_LIVE_TEST") != "1" {
		t.Skip("VOICE_LIVE_TEST != 1: live voice scenario disabled")
	}
	asrModel, ttsModel, mlxBase, rtBase, rtModel := scenarioEnv(t, t.Name())
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// 真实 provider
	ttsProv := speechtts.NewMLXAudioProvider(speechtts.MLXAudioConfig{BaseURL: mlxBase, Model: ttsModel})
	asrProv := voiceasr.NewMLXAudioProvider(voiceasr.MLXAudioConfig{
		BaseURL: mlxBase, Model: asrModel, RealtimeModel: rtModel, RealtimeBaseURL: rtBase,
	})

	// 真实 Speech Runtime（生产 realtime_voice + mlx_audio 策略：首段 8 / min 2 / max 15 / 150ms / 并发 1 / 段内流式）
	settings := speechSettings{
		Enabled: true, Mode: SpeechModeRealtimeVoice, Provider: "mlx_audio", Model: ttsModel,
		TTSBaseURL: mlxBase, VoiceID: "Vivian", Language: "zh-CN", StorageFormat: "wav", StorageSampleRate: 24000, StorageChannels: 1,
	}
	policy := settings.toSpeechPolicy()
	voiceSpec := speech.VoiceSpec{
		Provider: "mlx_audio", Model: ttsModel, VoiceID: "Vivian", Language: "zh-CN", Format: "wav", SampleRate: 24000, Channels: 1,
	}
	store := speech.NewMemoryAudioStore()
	sc := &liveScenario{t: t, out: newSimOut(), store: store}
	speechBridge := &liveLatencySpeechBridge{store: store}
	var vrt *voice.Runtime
	speechRT, err := speech.NewRuntime(speech.RuntimeConfig{
		AgentSessionID: "live-scenario", Workspace: "live-scenario",
		Voice: voiceSpec, Policy: policy, Provider: ttsProv, Store: store,
		Sink: func(ev integration.Event) {
			sc.speechMu.Lock()
			sc.speechEv = append(sc.speechEv, speechEvRec{at: time.Now(), typ: fmt.Sprint(ev.Type)})
			sc.speechMu.Unlock()
			if vrt != nil {
				_ = vrt.Send(voice.MsgSpeechEvent{Event: ev})
			}
		},
	})
	if err != nil {
		t.Fatalf("speech.NewRuntime: %v", err)
	}
	sc.speechRT = speechRT
	speechBridge.rt = speechRT
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ccancel()
		_ = speechRT.Close(cctx)
	})

	ep := voice.EndpointingConfig{}
	if opts.SilenceMs > 0 {
		ep.SilenceMs = opts.SilenceMs
	}
	// 与 desktop/bridge/voice_commands.go 的 voiceSessionCreateCmd 对齐。
	cfg := voice.SessionConfig{
		VoiceSessionID:        "vs_live_scenario",
		Workspace:             "live-scenario",
		AgentSessionID:        "live-scenario",
		Mode:                  SpeechModeRealtimeVoice,
		BargeIn:               true,
		BargeInVAD:            opts.BargeInVAD,
		Endpointing:           ep,
		InstanceEpoch:         1,
		SealWindow:            500 * time.Millisecond,
		ResumeGrace:           45 * time.Second,
		ASRTimeout:            30 * time.Second,
		PartialASRInterval:    600 * time.Millisecond,
		PartialASRMinAudio:    200 * time.Millisecond,
		PartialASRStreaming:   true,
		RealtimeASR:           true,
		SemanticEndpoint:      true,
		SemanticCompleteMs:    280,
		SemanticStrongMs:      180,
		SemanticContinueMs:    600,
		SpeculativeASR:        true,
		SpeculativeASRProbeMs: 120,
		Gate:                  voice.GateConfig{Echo: true},
		MaxInFlightChunks:     4,
		DeliveryCreditTimeout: 8 * time.Second,
		Persistence:           false,
	}
	agent := newScriptAgent(ctx)
	agent.addReplies(opts.Replies...)
	sc.agent = agent
	vrt, err = voice.NewRuntime(cfg, agent, speechBridge, sc.out, &liveLatencyStore{}, asrProv)
	if err != nil {
		t.Fatalf("voice.NewRuntime: %v", err)
	}
	sc.rt = vrt
	agent.rt = vrt
	t.Cleanup(func() {
		cctx, ccancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer ccancel()
		_ = vrt.Close(cctx)
	})
	sc.out.waitEvent(t, 5*time.Second, "voice.session.ready", func(e simEvent) bool { return e.ev.Type == "voice.session.ready" })
	sc.sim = newSimClient(t, vrt, sc.out, opts.AEC)
	t.Cleanup(sc.sim.Close)
	if !sc.sim.waitInputActive(3 * time.Second) {
		t.Fatalf("simulated input did not become active")
	}
	sc.out.waitEvent(t, 3*time.Second, "voice.input.accepted", func(e simEvent) bool { return e.ev.Type == "voice.input.accepted" })
	return sc
}

func (s *liveScenario) waitTurnCompleted(turnID string, timeout time.Duration) simEvent {
	s.t.Helper()
	return s.out.waitEvent(s.t, timeout, "turn completed "+turnID, func(e simEvent) bool {
		if e.ev.Type != "voice.turn.completed" && e.ev.Type != "voice.turn.failed" && e.ev.Type != "voice.turn.cancelled" {
			return false
		}
		if turnID != "" {
			if got, _ := e.ev.Payload["turn_id"].(string); got != turnID {
				return false
			}
		}
		return true
	})
}

func (s *liveScenario) latencyFor(turnID string) *voice.TurnLatency {
	for _, e := range s.out.eventsOf("voice.latency") {
		tr, _ := e.ev.Payload["latency"].(*voice.TurnLatency)
		if tr == nil || (turnID != "" && tr.TurnID != turnID) {
			continue
		}
		if tr.Status == "first_audio" {
			return tr
		}
	}
	return nil
}

func (s *liveScenario) latencyAnyFor(turnID string) *voice.TurnLatency {
	var last *voice.TurnLatency
	for _, e := range s.out.eventsOf("voice.latency") {
		tr, _ := e.ev.Payload["latency"].(*voice.TurnLatency)
		if tr == nil || (turnID != "" && tr.TurnID != turnID) {
			continue
		}
		last = tr
	}
	return last
}

// ───────────────────────── 小工具 ─────────────────────────

func strAny(v any) string {
	s, _ := v.(string)
	return s
}

func numU64(v any) uint64 {
	switch x := v.(type) {
	case uint64:
		return x
	case uint32:
		return uint64(x)
	case int:
		if x < 0 {
			return 0
		}
		return uint64(x)
	case int64:
		if x < 0 {
			return 0
		}
		return uint64(x)
	case float64:
		if x < 0 {
			return 0
		}
		return uint64(x)
	}
	return 0
}

func clampMs(v, max float64) float64 {
	if v < 0 {
		return 0
	}
	if max > 0 && v > max {
		return max
	}
	return v
}

// audioFrameDurationMs 解析音频帧时长（WAV：RIFF fmt/data；PCM16：按 16k 单声道估算）。
func audioFrameDurationMs(fr voice.AudioFrame) float64 {
	data := fr.Data
	if fr.Codec == 2 && len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WAVE" {
		pos := 12
		var sampleRate, channels, bits int
		var dataSize int
		for pos+8 <= len(data) {
			id := string(data[pos : pos+4])
			size := int(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
			pos += 8
			if size < 0 || pos+size > len(data) {
				size = len(data) - pos
			}
			body := data[pos : pos+size]
			switch id {
			case "fmt ":
				if len(body) >= 16 {
					channels = int(binary.LittleEndian.Uint16(body[2:4]))
					sampleRate = int(binary.LittleEndian.Uint32(body[4:8]))
					bits = int(binary.LittleEndian.Uint16(body[14:16]))
				}
			case "data":
				dataSize = len(body)
			}
			pos += size
			if size%2 == 1 {
				pos++
			}
		}
		if sampleRate > 0 && channels > 0 && bits > 0 && dataSize > 0 {
			return float64(dataSize) / float64(sampleRate*channels*(bits/8)) * 1000
		}
	}
	// pcm16 16k mono 兜底
	return float64(len(data)) / 2.0 / 16.0
}

// fixturePCM 读取 16k 单声道 pcm16 WAV fixture 的 PCM（data chunk）。
func fixturePCM(t *testing.T, name string) []byte {
	t.Helper()
	dir := strings.TrimSpace(os.Getenv("VOICE_FIXTURE_DIR"))
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, "workspace", "local-speech", "fixtures")
	}
	path := filepath.Join(dir, name)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("fixture %s 不可用: %v", path, err)
	}
	if len(raw) < 12 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		t.Fatalf("%s: not RIFF/WAVE", path)
	}
	for off := 12; off+8 <= len(raw); {
		id := string(raw[off : off+4])
		size := int(binary.LittleEndian.Uint32(raw[off+4 : off+8]))
		body := off + 8
		if id == "data" {
			if body+size > len(raw) {
				size = len(raw) - body
			}
			return raw[body : body+size]
		}
		off = body + size + (size & 1)
	}
	t.Fatalf("%s: no data chunk", path)
	return nil
}

var _ = speechtts.MLXAudioConfig{}

// ───────────────────────── 基准用例：单轮全链路 ─────────────────────────

func TestVoiceLiveScenarioSingleTurn(t *testing.T) {
	sc := newLiveScenario(t, scenarioOpts{
		Replies: []agentReply{{
			Text: "你好，我在。今天有什么可以帮你的？", FirstDelay: 250 * time.Millisecond,
			ChunkRunes: 3, ChunkEvery: 30 * time.Millisecond,
		}},
	})
	sc.sim.Say("u1", fixturePCM(t, "zh1.wav"))
	lg := sc.sim.waitSegFed("u1", 8*time.Second)
	if lg == nil {
		t.Fatal("u1 not fed")
	}
	fin := sc.waitNth(t, "voice.transcript.final", 1, 10*time.Second, nil)
	text := strAny(fin.ev.Payload["text"])
	if !strings.Contains(text, "语音识别") {
		t.Errorf("final text=%q want contains 语音识别", text)
	}
	started := sc.waitNth(t, "voice.response.started", 1, 10*time.Second, nil)
	respID := strAny(started.ev.Payload["response_id"])
	turnID := strAny(started.ev.Payload["turn_id"])
	playedAt, ok := sc.sim.waitPlayed(respID, 15*time.Second)
	if !ok {
		t.Fatalf("no playback started for %s", respID)
	}
	ended := sc.waitRespEnded(t, respID, 25*time.Second)
	done := sc.waitTurnEvent(t, turnID, 5*time.Second)
	if strAny(ended.ev.Payload["reason"]) != "completed" {
		t.Errorf("response ended=%q want completed", strAny(ended.ev.Payload["reason"]))
	}
	if strAny(done.ev.Payload["status"]) != "completed" {
		t.Errorf("turn status=%q want completed", strAny(done.ev.Payload["status"]))
	}
	// 段内流式：客户端应收到多片音频帧且总时长与整段一致（chunk 状态最终 played）。
	audios := sc.out.audiosSnapshot()
	if len(audios) < 4 {
		t.Errorf("expected streamed audio frames, got %d", len(audios))
	}
	t.Logf("final=%q resp=%s | speech end→first play=%dms | %s | frames=%d",
		text, respID, dtMs(lg.last, playedAt), fmtLatency(sc.latencyFor(turnID)), len(audios))
	sc.assertNoSimErrors(t)
	if n := sc.out.countEvents("voice.error"); n > 0 {
		t.Errorf("unexpected voice.error events: %d", n)
	}
}
