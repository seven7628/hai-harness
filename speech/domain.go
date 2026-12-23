// Package speech 是 Speech Bounded Context：把 Agent 的稳定响应事件转成
// SpeechTask / SpeechSegment，做确定性分段、TTS 合成与音频资产存储（05 §0）。
//
// 依赖方向：speech → core + events/integration；不 import agents/session/bridge；
// 适配器放 speech/tts 子包，由宿主注入端点/密钥/存储根目录。
package speech

import (
	"fmt"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events/integration"
)

// TaskStatus SpeechTask 状态（02 §3.2）。
type TaskStatus string

const (
	TaskCreated          TaskStatus = "created"
	TaskRunning          TaskStatus = "running"
	TaskCompleted        TaskStatus = "completed"
	TaskPartialCompleted TaskStatus = "partial_completed"
	TaskFailed           TaskStatus = "failed"
	TaskCancelling       TaskStatus = "cancelling"
	TaskCancelled        TaskStatus = "cancelled"
)

func (s TaskStatus) Terminal() bool {
	switch s {
	case TaskCompleted, TaskPartialCompleted, TaskFailed, TaskCancelled:
		return true
	}
	return false
}

// SegmentStatus SpeechSegment 状态（02 §3.2）。
type SegmentStatus string

const (
	SegmentPending      SegmentStatus = "pending"
	SegmentSynthesizing SegmentStatus = "synthesizing"
	SegmentReady        SegmentStatus = "ready"
	SegmentFailed       SegmentStatus = "failed"
	SegmentCancelled    SegmentStatus = "cancelled"
)

func (s SegmentStatus) Terminal() bool {
	switch s {
	case SegmentReady, SegmentFailed, SegmentCancelled:
		return true
	}
	return false
}

// FailurePolicy 单段失败后的任务策略（05 §2.4）。
type FailurePolicy string

const (
	FailureBestEffortSkip    FailurePolicy = "best_effort_skip"
	FailureStopOnSegmentFail FailurePolicy = "stop_on_segment_fail"
	FailureSpeakPlaceholder  FailurePolicy = "speak_placeholder"
)

// SpeechPolicy 任务创建时快照的不可变策略（改配置只影响下一次 Task）。
type SpeechPolicy struct {
	Enabled             bool
	Streaming           bool
	FirstSegmentLength  int
	MaxSegmentLength    int
	MinSegmentLength    int
	MaxWaitDuration     time.Duration
	MaxConcurrent       int
	GlobalMaxConcurrent int
	RetryCount          int
	AllowPartialOutput  bool
	FailurePolicy       FailurePolicy
	SpeakIntermediate   bool
	FirstAudioTimeout   time.Duration
	StreamStallTimeout  time.Duration
	SegmentTimeout      time.Duration
	RetryBackoff        time.Duration
	TableSummary        bool
	URLPolicy           string // label | skip | domain
	MaxQueue            int
	MaxPendingRunes     int
}

// DefaultPolicy 返回 05 §2.4 / 02 §3.1 的默认值。
func DefaultPolicy() SpeechPolicy {
	return SpeechPolicy{
		Enabled:             false,
		Streaming:           false,
		FirstSegmentLength:  24,
		MaxSegmentLength:    60,
		MinSegmentLength:    6,
		MaxWaitDuration:     300 * time.Millisecond,
		MaxConcurrent:       2,
		GlobalMaxConcurrent: 4,
		RetryCount:          1,
		AllowPartialOutput:  true,
		FailurePolicy:       FailureBestEffortSkip,
		SpeakIntermediate:   true,
		FirstAudioTimeout:   15 * time.Second,
		StreamStallTimeout:  20 * time.Second,
		SegmentTimeout:      60 * time.Second,
		RetryBackoff:        300 * time.Millisecond,
		URLPolicy:           "label",
		MaxQueue:            128,
		MaxPendingRunes:     600,
	}
}

// Normalize 补齐零值/越界字段（不改变显式合法值）。
func (p SpeechPolicy) Normalize() SpeechPolicy {
	d := DefaultPolicy()
	if p.FirstSegmentLength <= 0 {
		p.FirstSegmentLength = d.FirstSegmentLength
	}
	if p.MaxSegmentLength <= 0 {
		p.MaxSegmentLength = d.MaxSegmentLength
	}
	if p.MaxSegmentLength > 200 {
		p.MaxSegmentLength = 200
	}
	if p.MinSegmentLength <= 0 {
		p.MinSegmentLength = d.MinSegmentLength
	}
	if p.MinSegmentLength > p.MaxSegmentLength {
		p.MinSegmentLength = p.MaxSegmentLength
	}
	if p.FirstSegmentLength > p.MaxSegmentLength {
		p.FirstSegmentLength = p.MaxSegmentLength
	}
	if p.MaxWaitDuration <= 0 {
		p.MaxWaitDuration = d.MaxWaitDuration
	}
	if p.MaxConcurrent <= 0 {
		p.MaxConcurrent = d.MaxConcurrent
	}
	if p.GlobalMaxConcurrent <= 0 {
		p.GlobalMaxConcurrent = d.GlobalMaxConcurrent
	}
	if p.RetryCount < 0 {
		p.RetryCount = 0
	}
	if p.FailurePolicy == "" {
		p.FailurePolicy = d.FailurePolicy
	}
	if p.FirstAudioTimeout <= 0 {
		p.FirstAudioTimeout = d.FirstAudioTimeout
	}
	if p.StreamStallTimeout <= 0 {
		p.StreamStallTimeout = d.StreamStallTimeout
	}
	if p.SegmentTimeout <= 0 {
		p.SegmentTimeout = d.SegmentTimeout
	}
	if p.RetryBackoff <= 0 {
		p.RetryBackoff = d.RetryBackoff
	}
	if p.URLPolicy == "" {
		p.URLPolicy = d.URLPolicy
	}
	if p.MaxQueue <= 0 {
		p.MaxQueue = d.MaxQueue
	}
	if p.MaxQueue > 256 {
		p.MaxQueue = 256
	}
	if p.MaxPendingRunes <= 0 {
		p.MaxPendingRunes = d.MaxPendingRunes
	}
	if p.MaxPendingRunes < p.MaxSegmentLength*3 {
		p.MaxPendingRunes = p.MaxSegmentLength * 3
	}
	return p
}

// Validate 校验策略（配置入口用；空/非法值给可操作错误）。
func (p SpeechPolicy) Validate() error {
	if p.FailurePolicy != "" {
		switch p.FailurePolicy {
		case FailureBestEffortSkip, FailureStopOnSegmentFail, FailureSpeakPlaceholder:
		default:
			return fmt.Errorf("speech: unknown failure_policy %q", p.FailurePolicy)
		}
	}
	if p.MaxSegmentLength > 200 {
		return fmt.Errorf("speech: max_segment_length %d > 200", p.MaxSegmentLength)
	}
	if p.MaxConcurrent < 0 || p.GlobalMaxConcurrent < 0 || p.RetryCount < 0 {
		return fmt.Errorf("speech: negative concurrency/retry")
	}
	return nil
}

func (p SpeechPolicy) DTO() integration.SpeechPolicyDTO {
	n := p.Normalize()
	return integration.SpeechPolicyDTO{
		Streaming:           n.Streaming,
		FirstSegmentLength:  n.FirstSegmentLength,
		MaxSegmentLength:    n.MaxSegmentLength,
		MinSegmentLength:    n.MinSegmentLength,
		MaxWaitMs:           n.MaxWaitDuration.Milliseconds(),
		MaxConcurrent:       n.MaxConcurrent,
		RetryCount:          n.RetryCount,
		AllowPartialOutput:  n.AllowPartialOutput,
		SpeakIntermediate:   n.SpeakIntermediate,
		FailurePolicy:       string(n.FailurePolicy),
		FirstAudioTimeoutMs: n.FirstAudioTimeout.Milliseconds(),
		StreamStallMs:       n.StreamStallTimeout.Milliseconds(),
		SegmentTimeoutMs:    n.SegmentTimeout.Milliseconds(),
	}
}

// VoiceSpec 只含非秘密参数；端点/密钥在宿主 TTS 适配器持有。
type VoiceSpec struct {
	Provider     string
	Model        string
	VoiceID      string
	Language     string
	Instructions string
	Format       string
	SampleRate   int
	Channels     int
	Speed        float64
	Pitch        float64
}

func (v VoiceSpec) Normalize() VoiceSpec {
	if v.Format == "" {
		v.Format = "wav"
	}
	if v.SampleRate <= 0 {
		v.SampleRate = 24000
	}
	if v.Channels <= 0 {
		v.Channels = 1
	}
	if v.Language == "" {
		v.Language = "zh-CN"
	}
	if v.Speed <= 0 {
		v.Speed = 1.0
	}
	return v
}

func (v VoiceSpec) DTO() integration.VoiceSpecDTO {
	n := v.Normalize()
	return integration.VoiceSpecDTO{
		Provider: n.Provider, Model: n.Model, VoiceID: n.VoiceID, Language: n.Language,
		Instructions: n.Instructions, Format: n.Format, SampleRate: n.SampleRate,
		Channels: n.Channels, Speed: n.Speed, Pitch: n.Pitch,
	}
}

// AudioFormat 音频编码参数（存储/交付元数据）。
type AudioFormat struct {
	Codec      string
	SampleRate int
	Channels   int
	FrameMs    int
}

func (f AudioFormat) Normalize() AudioFormat {
	if f.Codec == "" {
		f.Codec = "wav"
	}
	if f.SampleRate <= 0 {
		f.SampleRate = 24000
	}
	if f.Channels <= 0 {
		f.Channels = 1
	}
	return f
}

func (f AudioFormat) DTO() integration.AudioFormat {
	n := f.Normalize()
	return integration.AudioFormat{Codec: n.Codec, SampleRate: n.SampleRate, Channels: n.Channels, FrameMs: n.FrameMs}
}

// TextRange 原文 rune 区间（End exclusive）。
type TextRange struct {
	Start int
	End   int
}

func (r TextRange) DTO() integration.TextRange {
	return integration.TextRange{Start: r.Start, End: r.End}
}

// TextAudioAlignment 细粒度字-音对齐（可空；不伪造）。
type TextAudioAlignment struct {
	TextStartRune int
	TextEndRune   int
	AudioStartMs  int64
	AudioEndMs    int64
	Word          string
}

func (a TextAudioAlignment) DTO() integration.TextAudioAlignment {
	return integration.TextAudioAlignment{
		TextStartRune: a.TextStartRune, TextEndRune: a.TextEndRune,
		AudioStartMs: a.AudioStartMs, AudioEndMs: a.AudioEndMs, Word: a.Word,
	}
}

// SpeechTask 是聚合根（每个 Response+Generation 一个；空文本不创建）。
type SpeechTask struct {
	ID             string
	Workspace      string
	AgentSessionID string
	RunID          string
	ResponseID     string
	Generation     uint64
	Status         TaskStatus
	Voice          VoiceSpec
	Policy         SpeechPolicy
	Segments       []*SpeechSegment
	SegmentCount   int
	ReadyCount     int
	FailedCount    int
	ErrorCode      string
	CancelReason   string
	CreatedAt      time.Time
	StartedAt      *time.Time
	CompletedAt    *time.Time
}

// SpeechSegment 是任务内合成单元（Sequence 1 起，创建后不可变）。
type SpeechSegment struct {
	ID                string
	TaskID            string
	ResponseID        string
	Sequence          uint64
	Text              string
	NormalizedText    string
	SourceRange       TextRange
	Status            SegmentStatus
	Attempt           int
	AudioRef          *core.MediaRef
	AudioFormat       AudioFormat
	AudioDuration     time.Duration
	DurationEstimated bool
	Alignment         []TextAudioAlignment
	ErrorCode         string
	CreatedAt         time.Time
	ReadyAt           *time.Time
}

// TaskIDFor 生成确定性的 TaskID（同 Response+Generation 幂等）。
func TaskIDFor(responseID string, generation uint64) string {
	id := strings.TrimSpace(responseID)
	if id == "" {
		id = "unknown"
	}
	if generation == 0 {
		return "spt_" + id
	}
	return fmt.Sprintf("spt_%s_g%d", id, generation)
}

// SegmentIDFor 生成确定性的 SegmentID。
func SegmentIDFor(taskID string, seq uint64) string {
	return fmt.Sprintf("%s_s%d", taskID, seq)
}
