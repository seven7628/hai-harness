package integration

import (
	"time"

	"github.com/seven7628/hai-harness/core"
)

// Speech 集成事件类型（03 §3.3）。Speech 上下文只拥有 Segment 与音频资产；
// Chunk/播放投影属于 Voice。
const (
	TypeSpeechTaskCreated          Type = "speech.task.created"
	TypeSpeechTaskStarted          Type = "speech.task.started"
	TypeSpeechSegmentCreated       Type = "speech.segment.created"
	TypeSpeechSegmentSynthesizing  Type = "speech.segment.synthesizing"
	TypeSpeechSegmentAudio         Type = "speech.segment.audio"
	TypeSpeechSegmentReady         Type = "speech.segment.ready"
	TypeSpeechSegmentFailed        Type = "speech.segment.failed"
	TypeSpeechSegmentCancelled     Type = "speech.segment.cancelled"
	TypeSpeechTaskCompleted        Type = "speech.task.completed"
	TypeSpeechTaskPartialCompleted Type = "speech.task.partial_completed"
	TypeSpeechTaskFailed           Type = "speech.task.failed"
	TypeSpeechTaskCancelled        Type = "speech.task.cancelled"
)

// VoiceSpecDTO / SpeechPolicyDTO 是跨上下文快照（非秘密参数；端点与密钥在宿主适配器）。
type VoiceSpecDTO struct {
	Provider     string  `json:"provider,omitempty"`
	Model        string  `json:"model,omitempty"`
	VoiceID      string  `json:"voice_id,omitempty"`
	Language     string  `json:"language,omitempty"`
	Instructions string  `json:"instructions,omitempty"`
	Format       string  `json:"format,omitempty"`
	SampleRate   int     `json:"sample_rate,omitempty"`
	Channels     int     `json:"channels,omitempty"`
	Speed        float64 `json:"speed,omitempty"`
	Pitch        float64 `json:"pitch,omitempty"`
}

type SpeechPolicyDTO struct {
	Streaming           bool   `json:"streaming,omitempty"`
	FirstSegmentLength  int    `json:"first_segment_length,omitempty"`
	MaxSegmentLength    int    `json:"max_segment_length,omitempty"`
	MinSegmentLength    int    `json:"min_segment_length,omitempty"`
	MaxWaitMs           int64  `json:"max_wait_ms,omitempty"`
	MaxConcurrent       int    `json:"max_concurrent,omitempty"`
	RetryCount          int    `json:"retry_count,omitempty"`
	AllowPartialOutput  bool   `json:"allow_partial_output,omitempty"`
	SpeakIntermediate   bool   `json:"speak_intermediate,omitempty"`
	FailurePolicy       string `json:"failure_policy,omitempty"`
	FirstAudioTimeoutMs int64  `json:"first_audio_timeout_ms,omitempty"`
	StreamStallMs       int64  `json:"stream_stall_timeout_ms,omitempty"`
	SegmentTimeoutMs    int64  `json:"segment_timeout_ms,omitempty"`
}

type TextRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type AudioFormat struct {
	Codec      string `json:"codec"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
	FrameMs    int    `json:"frame_ms,omitempty"`
}

type TextAudioAlignment struct {
	TextStartRune int    `json:"text_start_rune"`
	TextEndRune   int    `json:"text_end_rune"`
	AudioStartMs  int64  `json:"audio_start_ms"`
	AudioEndMs    int64  `json:"audio_end_ms"`
	Word          string `json:"word,omitempty"`
}

type SpeechTaskCreated struct {
	ResponseID string          `json:"response_id"`
	Generation uint64          `json:"generation,omitempty"`
	Voice      VoiceSpecDTO    `json:"voice"`
	Policy     SpeechPolicyDTO `json:"policy"`
}

func (SpeechTaskCreated) payloadType() Type { return TypeSpeechTaskCreated }

type SpeechTaskStarted struct {
	SpeechTaskID string `json:"speech_task_id"`
}

func (SpeechTaskStarted) payloadType() Type { return TypeSpeechTaskStarted }

type SpeechSegmentCreated struct {
	SegmentID      string    `json:"segment_id"`
	Sequence       uint64    `json:"sequence"`
	Text           string    `json:"text"`
	NormalizedText string    `json:"normalized_text,omitempty"`
	SourceRange    TextRange `json:"source_range"`
}

func (SpeechSegmentCreated) payloadType() Type { return TypeSpeechSegmentCreated }

type SpeechSegmentSynthesizing struct {
	SegmentID string `json:"segment_id"`
	Attempt   int    `json:"attempt"`
}

func (SpeechSegmentSynthesizing) payloadType() Type { return TypeSpeechSegmentSynthesizing }

// SpeechSegmentAudio 段内流式：段还没合成完就到位的一片自包含音频（可独立解码/播放）。
// Voice 侧按 PartIndex 顺序渐进投递；segment.ready 仍在本段全部分片之后到达（给总时长/对齐）。
type SpeechSegmentAudio struct {
	SegmentID   string        `json:"segment_id"`
	Sequence    uint64        `json:"sequence"`
	PartIndex   int           `json:"part_index"`
	AudioRef    core.MediaRef `json:"audio_ref"`
	AudioFormat AudioFormat   `json:"audio_format"`
	OffsetMs    int64         `json:"offset_ms"`
	DurationMs  int64         `json:"duration_ms"`
}

func (SpeechSegmentAudio) payloadType() Type { return TypeSpeechSegmentAudio }

type SpeechSegmentReady struct {
	SegmentID         string               `json:"segment_id"`
	Sequence          uint64               `json:"sequence"`
	Text              string               `json:"text"`
	NormalizedText    string               `json:"normalized_text,omitempty"`
	SourceRange       TextRange            `json:"source_range"`
	AudioRef          core.MediaRef        `json:"audio_ref"`
	AudioFormat       AudioFormat          `json:"audio_format"`
	DurationMs        int64                `json:"duration_ms"`
	Alignment         []TextAudioAlignment `json:"alignment,omitempty"`
	DurationEstimated bool                 `json:"duration_estimated,omitempty"`
}

func (SpeechSegmentReady) payloadType() Type { return TypeSpeechSegmentReady }

type SpeechSegmentFailed struct {
	SegmentID string `json:"segment_id"`
	Sequence  uint64 `json:"sequence"`
	Text      string `json:"text"`
	ErrorCode string `json:"error_code"`
	Message   string `json:"message,omitempty"`
	Retryable bool   `json:"retryable,omitempty"`
	Skipped   bool   `json:"skipped,omitempty"`
}

func (SpeechSegmentFailed) payloadType() Type { return TypeSpeechSegmentFailed }

type SpeechSegmentCancelled struct {
	SegmentID string `json:"segment_id"`
	Sequence  uint64 `json:"sequence"`
	Reason    string `json:"reason,omitempty"`
}

func (SpeechSegmentCancelled) payloadType() Type { return TypeSpeechSegmentCancelled }

type SpeechTaskCompleted struct {
	SegmentCount    int   `json:"segment_count"`
	TotalDurationMs int64 `json:"total_duration_ms"`
}

func (SpeechTaskCompleted) payloadType() Type { return TypeSpeechTaskCompleted }

type SpeechTaskPartialCompleted struct {
	ReadyCount     int      `json:"ready_count"`
	FailedCount    int      `json:"failed_count"`
	FailedSegments []string `json:"failed_segments,omitempty"`
}

func (SpeechTaskPartialCompleted) payloadType() Type { return TypeSpeechTaskPartialCompleted }

type SpeechTaskFailed struct {
	ErrorCode      string   `json:"error_code"`
	Message        string   `json:"message,omitempty"`
	FailedSegments []string `json:"failed_segments,omitempty"`
}

func (SpeechTaskFailed) payloadType() Type { return TypeSpeechTaskFailed }

type SpeechTaskCancelled struct {
	Reason string `json:"reason,omitempty"`
}

func (SpeechTaskCancelled) payloadType() Type { return TypeSpeechTaskCancelled }

// SpeechEventID 生成稳定的 Speech 集成事件 ID（按 Task/Segment/Type/Attempt 去重）。
func SpeechEventID(taskID, segmentID string, typ Type, seq uint64) string {
	s := "speech:" + taskID + ":" + string(typ)
	if segmentID != "" {
		s += ":" + segmentID
	}
	if seq > 0 {
		s += ":" + itoa(seq)
	}
	return s
}

func itoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// SpeechEnvelope 构造 Speech 集成事件信封（Source=speech，补齐关联 ID）。
func SpeechEnvelope(ev Event, taskID, sessionID, runID, responseID string, generation uint64, sequence uint64, ts time.Time) Event {
	if ts.IsZero() {
		ts = time.Now()
	}
	segmentID := ev.Envelope.SegmentID
	ev.Envelope = Envelope{
		EventID:        SpeechEventID(taskID, segmentID, ev.Type, sequence),
		Type:           ev.Type,
		Version:        Version,
		Source:         SourceSpeech,
		AgentSessionID: sessionID,
		RunID:          runID,
		ResponseID:     responseID,
		SpeechTaskID:   taskID,
		SegmentID:      segmentID,
		Generation:     generation,
		Sequence:       sequence,
		CorrelationID:  runID,
		Timestamp:      ts,
	}
	if ev.Envelope.CorrelationID == "" {
		ev.Envelope.CorrelationID = responseID
	}
	if ev.Envelope.CorrelationID == "" {
		ev.Envelope.CorrelationID = taskID
	}
	return ev
}
