// Package tts 放 TTS 适配器（端口定义在 speech 包）。FakeProvider 用于离线测试与
// 本地开发（不触网、密钥无关）；真实厂商适配器在后续阶段接入。
package tts

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/speech"
)

// FakeConfig 控制假 TTS 的延迟/失败/音频时长（测试故障注入用）。
type FakeConfig struct {
	Name           string
	SampleRate     int
	Channels       int
	PerRune        time.Duration // 每个 rune 的音频时长；默认 60ms
	FixedDuration  time.Duration // >0 时覆盖按字数计算的时长
	Delay          time.Duration // 一次性合成前等待
	StreamDelay    time.Duration // 流式每块间隔
	ChunkSize      int           // 流式每块字节数；默认 1024
	FailTimes      int           // 前 N 次调用失败（一次性与流式共用计数）
	FailCode       speech.ErrorCode
	FailMessage    string
	FailRetryable  bool
	FailAfterBytes int // 流式：先吐 N 字节再失败（验证已出字节不重试）
	Streaming      bool
}

// FakeProvider 内存假 TTS provider。
type FakeProvider struct {
	cfg   FakeConfig
	calls atomic.Int64
	mu    sync.Mutex
	fails int
}

func NewFakeProvider(cfg FakeConfig) *FakeProvider {
	if cfg.Name == "" {
		cfg.Name = "fake"
	}
	if cfg.SampleRate <= 0 {
		cfg.SampleRate = 24000
	}
	if cfg.Channels <= 0 {
		cfg.Channels = 1
	}
	if cfg.PerRune <= 0 {
		cfg.PerRune = 60 * time.Millisecond
	}
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = 1024
	}
	if cfg.FailCode == "" {
		cfg.FailCode = speech.ErrCodeUnavailable
	}
	if cfg.FailMessage == "" {
		cfg.FailMessage = "fake tts failure"
	}
	return &FakeProvider{cfg: cfg, fails: cfg.FailTimes}
}

func (p *FakeProvider) Name() string { return p.cfg.Name }

func (p *FakeProvider) Capabilities() speech.TTSCapabilities {
	return speech.TTSCapabilities{
		Streaming:    p.cfg.Streaming,
		Alignment:    false,
		MaxTextRunes: 600,
		Formats:      []string{"wav", "pcm_s16le", "opus"},
		SampleRates:  []int{p.cfg.SampleRate},
	}
}

// Calls 已调用次数（测试断言重试次数用）。
func (p *FakeProvider) Calls() int64 { return p.calls.Load() }

func (p *FakeProvider) nextFailure() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fails > 0 {
		p.fails--
		return speech.NewError(p.cfg.FailCode, p.cfg.FailMessage, p.cfg.FailRetryable, nil)
	}
	return nil
}

// Synthesize 一次性合成：返回确定性 WAV/PCM 音频。
func (p *FakeProvider) Synthesize(ctx context.Context, req speech.TTSSynthesizeRequest) (*speech.TTSSynthesizeResult, error) {
	p.calls.Add(1)
	if err := sleepCtx(ctx, p.cfg.Delay); err != nil {
		return nil, speech.NewError(speech.ErrCodeCancelled, "canceled", false, err)
	}
	if err := p.nextFailure(); err != nil {
		return nil, err
	}
	format := req.Format
	if format == "" {
		format = "wav"
	}
	sr := req.SampleRate
	if sr <= 0 {
		sr = p.cfg.SampleRate
	}
	ch := req.Channels
	if ch <= 0 {
		ch = p.cfg.Channels
	}
	dur := p.durationFor(req.Text)
	audio := p.buildAudio(format, sr, ch, dur)
	return &speech.TTSSynthesizeResult{Audio: audio, Format: format, Duration: dur}, nil
}

func (p *FakeProvider) durationFor(text string) time.Duration {
	if p.cfg.FixedDuration > 0 {
		return p.cfg.FixedDuration
	}
	n := len([]rune(text))
	if n <= 0 {
		n = 1
	}
	return time.Duration(n) * p.cfg.PerRune
}

func (p *FakeProvider) buildAudio(format string, sampleRate, channels int, dur time.Duration) []byte {
	samples := int(int64(sampleRate) * int64(dur) / int64(time.Second))
	if samples < 1 {
		samples = 1
	}
	pcmBytes := samples * channels * 2
	if format == "pcm_s16le" || format == "pcm" || format == "pcm16" {
		return make([]byte, pcmBytes) // 静音 PCM（确定性、体积小）
	}
	// WAV 44 字节头 + 静音 PCM（合法容器，Chromium 可播放）。
	buf := make([]byte, 44+pcmBytes)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+pcmBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(buf[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(buf[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate*channels*2))
	binary.LittleEndian.PutUint16(buf[32:34], uint16(channels*2))
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(pcmBytes))
	return buf
}

// Stream 流式合成（按 ChunkSize 分块）。
func (p *FakeProvider) Stream(ctx context.Context, req speech.TTSSynthesizeRequest) (speech.TTSStream, error) {
	p.calls.Add(1)
	if err := sleepCtx(ctx, p.cfg.Delay); err != nil {
		return nil, speech.NewError(speech.ErrCodeCancelled, "canceled", false, err)
	}
	if err := p.nextFailure(); err != nil {
		return nil, err
	}
	format := req.Format
	if format == "" {
		format = "wav"
	}
	sr := req.SampleRate
	if sr <= 0 {
		sr = p.cfg.SampleRate
	}
	ch := req.Channels
	if ch <= 0 {
		ch = p.cfg.Channels
	}
	data := p.buildAudio(format, sr, ch, p.durationFor(req.Text))
	return &fakeStream{
		ctx: ctx, data: data, chunkSize: p.cfg.ChunkSize, delay: p.cfg.StreamDelay,
		failAfter: p.cfg.FailAfterBytes, failCode: p.cfg.FailCode, failMsg: p.cfg.FailMessage,
	}, nil
}

type fakeStream struct {
	ctx       context.Context
	data      []byte
	chunkSize int
	delay     time.Duration
	failAfter int
	failCode  speech.ErrorCode
	failMsg   string
	off       int
	closed    bool
	mu        sync.Mutex
}

func (s *fakeStream) Recv() (speech.TTSStreamEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return speech.TTSStreamEvent{}, io.EOF
	}
	if err := s.ctx.Err(); err != nil {
		return speech.TTSStreamEvent{Err: err}, err
	}
	if s.delay > 0 {
		if err := sleepCtx(s.ctx, s.delay); err != nil {
			return speech.TTSStreamEvent{Err: err}, err
		}
	}
	if s.failAfter > 0 && s.off >= s.failAfter {
		return speech.TTSStreamEvent{Err: speech.NewError(s.failCode, s.failMsg, false, nil)},
			speech.NewError(s.failCode, s.failMsg, false, nil)
	}
	if s.off >= len(s.data) {
		return speech.TTSStreamEvent{}, io.EOF
	}
	end := s.off + s.chunkSize
	if end > len(s.data) {
		end = len(s.data)
	}
	if s.failAfter > 0 && end > s.failAfter {
		end = s.failAfter
	}
	chunk := append([]byte(nil), s.data[s.off:end]...)
	s.off = end
	final := s.off >= len(s.data) && s.failAfter == 0
	return speech.TTSStreamEvent{AudioDelta: chunk, IsFinal: final}, nil
}

func (s *fakeStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Ensure FakeProvider implements the port.
var _ speech.TTSProvider = (*FakeProvider)(nil)

// ErrFakeNotStreaming 可用于测试能力协商（当前 Fake 总是可 Stream）。
var ErrFakeNotStreaming = errors.New("fake tts: streaming disabled")
