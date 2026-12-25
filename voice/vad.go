package voice

import (
	"encoding/binary"
	"math"

	"github.com/seven7628/hai-harness/voice/vadsilero"
)

// VADEventType is emitted by the lightweight energy VAD/endpointer (06 §3.2).
type VADEventType string

const (
	VADSpeechStarted VADEventType = "speech_started"
	VADSpeechEnded   VADEventType = "speech_ended"
)

type VADEvent struct {
	Type              VADEventType   `json:"type"`
	Reason            EndpointReason `json:"reason,omitempty"`
	Audio             []byte         `json:"-"` // PCM bytes for the whole utterance
	DurationMs        int64          `json:"duration_ms,omitempty"`
	SpeechMs          int64          `json:"speech_ms,omitempty"`
	StartMs           int64          `json:"start_ms,omitempty"`
	EndMs             int64          `json:"end_ms,omitempty"`
	DetectMs          int64          `json:"detect_ms,omitempty"`
	TrailingSilenceMs int64          `json:"trailing_silence_ms,omitempty"`
	QualityDegraded   bool           `json:"quality_degraded,omitempty"`
	TooShort          bool           `json:"too_short,omitempty"`
}

// VAD 是语音前端判据 + 端点状态机。两个实现：
//   - SileroVAD（默认）：内嵌 Silero VNN 概率 ≥ 阈值判语音（噪声 0 帧误判、小音量不漏检）；
//   - EnergyVAD（fallback）：RMS 能量阈值（零依赖、可单测基线）。
//
// 权威端点始终在服务端裁决；PTT 调用方可 ForceEndpoint on input.stopped。
type VAD interface {
	Feed(pcm []byte) []VADEvent
	Flush() []VADEvent
	Reset()
	ForceEndpoint(reason EndpointReason) (VADEvent, bool)
	InSpeech() bool
	UtteranceSnapshot() []byte
	SpeechMs() int
	// TrailingSilenceMs 当前 utterance 已连续静音的毫秒数（非 speech 状态为 0）。
	// 供投机终稿 ASR 判断「疑似说完」的静音时长。
	TrailingSilenceMs() int
	SetSemanticSilenceMs(ms int)
	SilenceMs() int
}

type vadState int

const (
	vadIdle vadState = iota
	vadSpeech
	vadCooldown
)

// endpointer 是两种前端共用的端点状态机：帧重组、起始确认、preroll、静音/超长端点、
// 语义端点改写、冷却。判据（一帧是不是语音）由 judge 注入；judge == nil 时用 RMS 能量。
type endpointer struct {
	cfg EndpointingConfig
	// Audio format is inferred from sample rate/channels/frame size; default
	// 16k mono pcm16, 20ms (640 bytes).
	sampleRate int
	channels   int
	frameMs    int

	// judge 判断一帧（恰好一帧 PCM16）是否语音；nil = 能量阈值（RMS ≥ threshold()）。
	judge func(frame []byte) bool
	// resetJudge 清空判据的内部状态（Silero 的 LSTM + context）；null 表示无状态。
	resetJudge func()

	state      vadState
	noiseFloor float64
	loudStreak int
	silenceMs  int
	speechMs   int
	totalMs    int64
	utterance  []byte
	preroll    [][]byte
	prerollMs  int
	cooldownMs int
	pending    []byte
	lastReason EndpointReason
	// baseSilenceMs 是配置里的 silence_ms；semanticSilence 表示当前阈值被语义端点改写过
	// （说完了提前收 / 没说完多等），此时 endpoint_reason 记 semantic。
	baseSilenceMs   int
	semanticSilence bool
}

func newEndpointer(cfg EndpointingConfig, sampleRate, channels, frameMs int, judge func([]byte) bool, resetJudge func()) *endpointer {
	cfg = cfg.Normalize()
	if sampleRate <= 0 {
		sampleRate = 16000
	}
	if channels <= 0 {
		channels = 1
	}
	if frameMs <= 0 {
		frameMs = cfg.FrameMs
	}
	return &endpointer{
		cfg:           cfg,
		sampleRate:    sampleRate,
		channels:      channels,
		frameMs:       frameMs,
		judge:         judge,
		resetJudge:    resetJudge,
		noiseFloor:    0.002,
		baseSilenceMs: cfg.SilenceMs,
	}
}

// EnergyVAD 是确定性、零依赖的 RMS 能量前端 + 端点状态机（fallback 与单测基线）。
// 它的问题（噪声上 40–100% 帧误判、-20 dB 语音整句漏检）是换 Silero 的原因，
// 见 docs/vad-research-2026-12.md；需要它时把 EndpointingConfig.Vad 设成 "energy"。
type EnergyVAD struct{ *endpointer }

func NewEnergyVAD(cfg EndpointingConfig, sampleRate, channels int) *EnergyVAD {
	// 静音下限跟判据走：能量判据要 400ms（否则 340ms 句内停顿会切句），Silero 300ms。
	cfg.Vad = VadEnergy
	cfg = cfg.Normalize()
	return &EnergyVAD{newEndpointer(cfg, sampleRate, channels, cfg.FrameMs, nil, nil)}
}

// SileroVAD 用内嵌 Silero VNN 的概率做前端判据（16 kHz 单声道，帧长 32 ms = 512 样本）。
// 帧长由判据决定（Silero 只吃 512 样本一块），对外协议帧长（input format.frame_ms=20）
// 不变：Feed 内部把任意长度的分片重组成 32 ms 帧。
type SileroVAD struct{ *endpointer }

// sileroFrameMs 是一帧 Silero 推理对应的音频时长（512 样本 @16k，32 ms）。
const sileroFrameMs = 32

// sileroThreshold 是判语音的概率阈值。官方默认 0.5：实测稳态噪声（白噪/粉噪/带通）
// 峰值 0.06–0.22，留 2 倍以上余量；纯 Go 与 onnxruntime 的最大偏差 ~1e-5。
const sileroThreshold = 0.5

// NewSileroVAD 建 Silero 前端。sampleRate/channels 必须是 16000/1（Silero v5 16k 模型
// 只支持它）；其它格式请走 NewVAD（会退到 EnergyVAD）。
func NewSileroVAD(cfg EndpointingConfig, sampleRate, channels int) *SileroVAD {
	cfg.Vad = VadSilero
	cfg = cfg.Normalize()
	det := vadsilero.New()
	buf := make([]float32, vadsilero.SamplesPerFrame)
	judge := func(frame []byte) bool {
		n := len(frame) / 2
		if n > len(buf) {
			n = len(buf)
		}
		for i := 0; i < n; i++ {
			buf[i] = float32(int16(binary.LittleEndian.Uint16(frame[i*2:]))) / 32768.0
		}
		return det.Process(buf) >= sileroThreshold
	}
	return &SileroVAD{newEndpointer(cfg, sampleRate, channels, sileroFrameMs, judge, det.Reset)}
}

// speechProber 用 Silero 对 16 kHz 单声道 PCM16 分片给出「当前是否人声」的概率，
// 不跑端点状态机 —— 播报期的打断检测（actor_bargein.go）用它当语音判据，和端点
// 用同一个内嵌模型，而不是两套口径（旧的打断融合路只有自适应 RMS 能量）。
//
// 帧长由模型定（512 样本 = 32 ms），调用方按协议帧长（20 ms）喂进来即可，
// Feed 内部重组；不足一帧的余量留到下一发。
type speechProber struct {
	det     *vadsilero.VAD
	buf     []float32
	pending []byte
	prob    float64
}

func newSpeechProber() *speechProber {
	return &speechProber{det: vadsilero.New(), buf: make([]float32, vadsilero.SamplesPerFrame)}
}

// Feed 追加一段 PCM 并跑完所有凑满 32 ms 的帧，返回最新的语音概率。
func (p *speechProber) Feed(pcm []byte) float64 {
	const frameBytes = vadsilero.SamplesPerFrame * 2
	p.pending = append(p.pending, pcm...)
	for len(p.pending) >= frameBytes {
		frame := p.pending[:frameBytes]
		for i := 0; i < vadsilero.SamplesPerFrame; i++ {
			p.buf[i] = float32(int16(binary.LittleEndian.Uint16(frame[i*2:]))) / 32768.0
		}
		p.prob = float64(p.det.Process(p.buf))
		p.pending = p.pending[frameBytes:]
	}
	if len(p.pending) == 0 {
		p.pending = nil
	} else if cap(p.pending) > frameBytes*4 {
		// 别让底下的切片窗口一直缩进大数组
		p.pending = append([]byte(nil), p.pending...)
	}
	return p.prob
}

func (p *speechProber) Reset() {
	p.det.Reset()
	p.pending = nil
	p.prob = 0
}

// NewVAD 按 EndpointingConfig.Vad 挑前端判据：
//   - "" / "silero"：SileroVAD（默认），但只支持 16 kHz 单声道，其它格式退 EnergyVAD；
//   - "energy"：EnergyVAD。
func NewVAD(cfg EndpointingConfig, sampleRate, channels int) VAD {
	if IsSileroVad(cfg.Vad) && sampleRate == 16000 && channels == 1 {
		return NewSileroVAD(cfg, sampleRate, channels)
	}
	return NewEnergyVAD(cfg, sampleRate, channels)
}

func (v *endpointer) frameBytes() int {
	n := v.sampleRate * v.frameMs / 1000
	if n < 1 {
		n = 1
	}
	return n * v.channels * 2
}

func (v *endpointer) bytesToMs(n int) int {
	bytesPerMs := float64(v.sampleRate*v.channels*2) / 1000.0
	if bytesPerMs <= 0 {
		return 0
	}
	return int(math.Round(float64(n) / bytesPerMs))
}

func (v *endpointer) threshold() float64 {
	if v.cfg.Adaptive {
		t := v.noiseFloor * 3.0
		if t < v.cfg.EnergyThreshold {
			t = v.cfg.EnergyThreshold
		}
		return t
	}
	return v.cfg.EnergyThreshold
}

// isSpeech 判定一帧是否语音：注入了 judge 用 judge，否则用 RMS 能量阈值。
func (v *endpointer) isSpeech(frame []byte, rms float64) bool {
	if v.judge != nil {
		return v.judge(frame)
	}
	return rms >= v.threshold()
}

// SetSemanticSilenceMs 用语义端点提示改写本次端点的静音阈值；ms<=0 回到基础阈值。
// 只影响当前 VAD 实例（每次 input started 都会新建），不污染配置。
func (v *endpointer) SetSemanticSilenceMs(ms int) {
	if ms <= 0 || ms == v.baseSilenceMs {
		v.cfg.SilenceMs = v.baseSilenceMs
		v.semanticSilence = false
		return
	}
	v.cfg.SilenceMs = ms
	v.semanticSilence = true
}

// SilenceMs 返回当前生效的静音阈值（语义端点改写后是改写值）。
func (v *endpointer) SilenceMs() int { return v.cfg.SilenceMs }

// TrailingSilenceMs 返回当前 utterance 已连续静音的毫秒数（只在 speech 状态有意义）。
func (v *endpointer) TrailingSilenceMs() int {
	if v.state != vadSpeech {
		return 0
	}
	return v.silenceMs
}

// Reset clears per-utterance state; call when a new PTT input begins.
func (v *endpointer) Reset() {
	v.state = vadIdle
	v.loudStreak = 0
	v.silenceMs = 0
	v.speechMs = 0
	v.totalMs = 0
	v.utterance = nil
	v.preroll = nil
	v.prerollMs = 0
	v.cooldownMs = 0
	v.pending = nil
	if v.resetJudge != nil {
		v.resetJudge()
	}
}

// Feed consumes PCM16 bytes (any size; frames are reassembled internally) and
// returns zero or more VAD events. When VADSpeechEnded is returned, Audio
// carries the complete utterance PCM (including preroll).
func (v *endpointer) Feed(pcm []byte) []VADEvent {
	if len(pcm) == 0 {
		return nil
	}
	v.pending = append(v.pending, pcm...)
	fb := v.frameBytes()
	var out []VADEvent
	for len(v.pending) >= fb {
		frame := make([]byte, fb)
		copy(frame, v.pending[:fb])
		v.pending = v.pending[fb:]
		if ev, ok := v.feedFrame(frame); ok {
			out = append(out, ev)
		}
	}
	return out
}

func (v *endpointer) feedFrame(frame []byte) (VADEvent, bool) {
	rms := pcmRMS(frame)
	frameMs := v.frameMs
	if v.state == vadCooldown {
		if v.cooldownMs > 0 {
			v.cooldownMs -= frameMs
			return VADEvent{}, false
		}
		v.state = vadIdle
	}
	switch v.state {
	case vadIdle:
		if v.cfg.Adaptive && v.judge == nil {
			// Track noise floor only while idle; slow EMA avoids swallowing first syllables.
			v.noiseFloor = v.noiseFloor*0.95 + rms*0.05
			if v.noiseFloor < 0.0005 {
				v.noiseFloor = 0.0005
			}
		}
		v.pushPreroll(frame)
		if v.isSpeech(frame, rms) {
			v.loudStreak++
			if v.loudStreak >= v.cfg.SpeechStartFrames {
				v.state = vadSpeech
				v.speechMs = v.loudStreak * frameMs
				v.silenceMs = 0
				v.utterance = make([]byte, 0, len(frame)*64)
				for _, pf := range v.preroll {
					v.utterance = append(v.utterance, pf...)
				}
				v.totalMs = int64(v.bytesToMs(len(v.utterance)))
				v.preroll = nil
				v.prerollMs = 0
				// The trigger frame is already the last preroll entry (pushPreroll
				// runs before this branch), so it is already in utterance.
				return VADEvent{
					Type:       VADSpeechStarted,
					StartMs:    v.totalMs - int64(v.bytesToMs(len(frame))),
					DurationMs: v.totalMs,
					DetectMs:   int64(v.speechMs),
				}, true
			}
		} else {
			v.loudStreak = 0
		}
		return VADEvent{}, false

	case vadSpeech:
		v.utterance = append(v.utterance, frame...)
		v.totalMs = int64(v.bytesToMs(len(v.utterance)))
		if v.isSpeech(frame, rms) {
			v.silenceMs = 0
			v.speechMs += frameMs
		} else {
			v.silenceMs += frameMs
		}
		if v.totalMs >= int64(v.cfg.MaxUtteranceMs) {
			return v.end(EndpointMaxDuration), true
		}
		if v.silenceMs >= v.cfg.SilenceMs {
			if v.speechMs < v.cfg.MinSpeechMs {
				// Too short: emit a deterministic speech_ended with TooShort so
				// the actor can cancel the already-started turn (no dangling turn).
				ev := v.end(EndpointSilence)
				ev.TooShort = true
				ev.Audio = nil
				return ev, true
			}
			reason := EndpointSilence
			if v.semanticSilence {
				reason = EndpointSemantic
			}
			return v.end(reason), true
		}
		return VADEvent{}, false
	}
	return VADEvent{}, false
}

func (v *endpointer) pushPreroll(frame []byte) {
	cp := append([]byte(nil), frame...)
	v.preroll = append(v.preroll, cp)
	v.prerollMs += v.frameMs
	limitFrames := v.cfg.PrerollMs / v.frameMs
	if limitFrames < 1 {
		limitFrames = 1
	}
	for len(v.preroll) > limitFrames {
		v.preroll = v.preroll[1:]
		v.prerollMs -= v.frameMs
	}
}

func (v *endpointer) end(reason EndpointReason) VADEvent {
	ev := VADEvent{
		Type:              VADSpeechEnded,
		Reason:            reason,
		Audio:             append([]byte(nil), v.utterance...),
		DurationMs:        int64(v.bytesToMs(len(v.utterance))),
		SpeechMs:          int64(v.speechMs),
		EndMs:             int64(v.bytesToMs(len(v.utterance))),
		TrailingSilenceMs: int64(v.silenceMs),
	}
	v.lastReason = reason
	v.utterance = nil
	v.preroll = nil
	v.prerollMs = 0
	v.loudStreak = 0
	v.silenceMs = 0
	v.speechMs = 0
	v.totalMs = 0
	if v.cfg.CooldownMs > 0 {
		v.state = vadCooldown
		v.cooldownMs = v.cfg.CooldownMs
	} else {
		v.state = vadIdle
	}
	return ev
}

func (v *endpointer) resetAfterEndpoint() {
	v.utterance = nil
	v.preroll = nil
	v.prerollMs = 0
	v.loudStreak = 0
	v.silenceMs = 0
	v.speechMs = 0
	v.totalMs = 0
	if v.cfg.CooldownMs > 0 {
		v.state = vadCooldown
		v.cooldownMs = v.cfg.CooldownMs
	} else {
		v.state = vadIdle
	}
}

// ForceEndpoint ends the current utterance immediately (PTT release / manual
// stop). Returns false when no speech is active.
func (v *endpointer) ForceEndpoint(reason EndpointReason) (VADEvent, bool) {
	if v.state != vadSpeech {
		v.Reset()
		return VADEvent{}, false
	}
	if v.speechMs < v.cfg.MinSpeechMs {
		v.resetAfterEndpoint()
		return VADEvent{}, false
	}
	if reason == "" {
		reason = EndpointManual
	}
	return v.end(reason), true
}

// Flush appends any residual pending bytes shorter than a frame and returns the
// current utterance duration (used by PTT release before ForceEndpoint).
func (v *endpointer) Flush() []VADEvent {
	fb := v.frameBytes()
	if len(v.pending) == 0 {
		return nil
	}
	// Pad the final partial frame with zeros so RMS/energy still applies.
	pad := make([]byte, fb)
	copy(pad, v.pending)
	v.pending = nil
	if ev, ok := v.feedFrame(pad); ok {
		return []VADEvent{ev}
	}
	return nil
}

func (v *endpointer) InSpeech() bool { return v.state == vadSpeech }

// UtteranceSnapshot 复制当前 utterance 已累积的 PCM（不在说话中返回 nil）。
// 只给「边说话边出字」的增量转写用：必须在 actor goroutine 里调用（vad 无锁）。
func (v *endpointer) UtteranceSnapshot() []byte {
	if v.state != vadSpeech || len(v.utterance) == 0 {
		return nil
	}
	return append([]byte(nil), v.utterance...)
}

func (v *endpointer) SpeechMs() int { return v.speechMs }

func pcmRMS(pcm []byte) float64 {
	n := len(pcm) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		s := int16(binary.LittleEndian.Uint16(pcm[i*2 : i*2+2]))
		f := float64(s) / 32768.0
		sum += f * f
	}
	return math.Sqrt(sum / float64(n))
}
