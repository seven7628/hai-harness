// Package voice implements the Voice bounded context (02 §4, 06):
// VoiceSession/VoiceTurn/VoiceResponse/SpeechChunk domain state machines,
// InteractionLedger, VAD/Endpointing, and the single-writer actor.
//
// Layering (04 §1): depends only on core + events/integration + stdlib.
// Never imports agents/session/speech/desktop.
package voice

import (
	"fmt"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// ─────────────────────────────── enums ───────────────────────────────

type SessionStatus string

const (
	SessionCreated      SessionStatus = "created"
	SessionInitializing SessionStatus = "initializing"
	SessionReady        SessionStatus = "ready"
	SessionActive       SessionStatus = "active"
	SessionSuspended    SessionStatus = "suspended"
	SessionClosing      SessionStatus = "closing"
	SessionClosed       SessionStatus = "closed"
	SessionFailed       SessionStatus = "failed"
)

type TurnStatus string

const (
	TurnCreated      TurnStatus = "created"
	TurnListening    TurnStatus = "listening"
	TurnTranscribing TurnStatus = "transcribing"
	TurnRecognized   TurnStatus = "recognized"
	TurnCommitted    TurnStatus = "committed"
	TurnProcessing   TurnStatus = "processing"
	TurnCompleted    TurnStatus = "completed"
	TurnCancelled    TurnStatus = "cancelled"
	TurnFailed       TurnStatus = "failed"
	TurnInterrupted  TurnStatus = "interrupted"
)

type DeliveryStatus string

const (
	DeliveryCreated     DeliveryStatus = "created"
	DeliveryReceiving   DeliveryStatus = "receiving"
	DeliveryDelivered   DeliveryStatus = "delivered"
	DeliveryCancelled   DeliveryStatus = "cancelled"
	DeliveryFailed      DeliveryStatus = "failed"
	DeliveryInterrupted DeliveryStatus = "interrupted"
)

type PlaybackStatus string

const (
	PlaybackIdle        PlaybackStatus = "idle"
	PlaybackBuffering   PlaybackStatus = "buffering"
	PlaybackPlaying     PlaybackStatus = "playing"
	PlaybackPaused      PlaybackStatus = "paused"
	PlaybackCompleted   PlaybackStatus = "completed"
	PlaybackInterrupted PlaybackStatus = "interrupted"
	PlaybackFailed      PlaybackStatus = "failed"
	PlaybackCancelled   PlaybackStatus = "cancelled"
)

type ChunkStatus string

const (
	ChunkPending     ChunkStatus = "pending"
	ChunkReady       ChunkStatus = "ready"
	ChunkDelivered   ChunkStatus = "delivered"
	ChunkPlaying     ChunkStatus = "playing"
	ChunkPlayed      ChunkStatus = "played"
	ChunkInterrupted ChunkStatus = "interrupted"
	ChunkCancelled   ChunkStatus = "cancelled"
	ChunkFailed      ChunkStatus = "failed"
)

type EndpointReason string

const (
	EndpointSilence     EndpointReason = "silence"
	EndpointMaxDuration EndpointReason = "max_duration"
	EndpointManual      EndpointReason = "manual"
	EndpointSemantic    EndpointReason = "semantic"
)

// TurnKind 区分用户语音轮（零值 = user，兼容旧记录）与后台任务汇报轮。
// background_report 轮没有用户录音/转写，由宿主把任务终态投进 voice 会话后
// 以同名 TurnID 关联 AgentStart（见 MsgBackgroundReport）。
type TurnKind string

const (
	TurnKindUser             TurnKind = "user"
	TurnKindBackgroundReport TurnKind = "background_report"
)

type InterruptReason string

const (
	InterruptUserBargeIn  InterruptReason = "user_barge_in"
	InterruptUserStop     InterruptReason = "user_stop"
	InterruptSessionClose InterruptReason = "session_shutdown"
	InterruptParentCancel InterruptReason = "parent_cancel"
	InterruptOther        InterruptReason = "other"
)

type SubmitStatus string

const (
	SubmitAccepted       SubmitStatus = "accepted"
	SubmitQueueFull      SubmitStatus = "queue_full"
	SubmitBudgetExceeded SubmitStatus = "budget_exceeded"
	SubmitHookBlocked    SubmitStatus = "hook_blocked"
	SubmitSessionClosed  SubmitStatus = "session_closed"
)

// ─────────────────────────────── errors ───────────────────────────────

// TransitionError is returned for any illegal state machine transition.
type TransitionError struct {
	Entity string
	From   string
	To     string
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("voice: illegal %s transition %q -> %q", e.Entity, e.From, e.To)
}

// ─────────────────────────────── value objects ───────────────────────────────

type AudioFormat struct {
	Codec      string `json:"codec"`
	SampleRate int    `json:"sample_rate,omitempty"`
	Channels   int    `json:"channels,omitempty"`
	FrameMs    int    `json:"frame_ms,omitempty"`
}

func (f AudioFormat) Normalize() AudioFormat {
	if f.Codec == "" {
		f.Codec = "pcm16"
	}
	if f.SampleRate <= 0 {
		f.SampleRate = 16000
	}
	if f.Channels <= 0 {
		f.Channels = 1
	}
	if f.FrameMs <= 0 {
		f.FrameMs = 20
	}
	return f
}

func (f AudioFormat) BytesPerFrame() int {
	n := f.SampleRate * f.FrameMs / 1000
	if n < 1 {
		n = 1
	}
	bytesPerSample := 2
	if f.Codec == "pcm8" {
		bytesPerSample = 1
	}
	return n * f.Channels * bytesPerSample
}

type TextRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

type Transcript struct {
	ID         string   `json:"transcript_id,omitempty"`
	InputID    string   `json:"input_id,omitempty"`
	TurnID     string   `json:"turn_id,omitempty"`
	Text       string   `json:"text"`
	Language   string   `json:"language,omitempty"`
	Confidence *float64 `json:"confidence,omitempty"` // nil = provider 未提供，不伪造 0
	Final      bool     `json:"final"`
	Revision   int      `json:"revision,omitempty"`
	StartMs    int64    `json:"start_ms,omitempty"`
	EndMs      int64    `json:"end_ms,omitempty"`
}

type PlaybackSnapshot struct {
	Status              PlaybackStatus `json:"status"`
	ConfirmedPositionMs int64          `json:"confirmed_position_ms"`
	ConfirmedChunkSeq   int64          `json:"confirmed_chunk_seq"`
	ConfirmedText       string         `json:"confirmed_text,omitempty"`
	PlaybackEpoch       uint64         `json:"playback_epoch,omitempty"`
	UpdatedAt           time.Time      `json:"updated_at,omitempty"`
}

type InterruptRecord struct {
	ID                  string          `json:"id"`
	TurnID              string          `json:"turn_id,omitempty"`
	ResponseID          string          `json:"response_id,omitempty"`
	Generation          uint64          `json:"generation"`
	Reason              InterruptReason `json:"reason"`
	AtMs                int64           `json:"at_ms"`
	ConfirmedPositionMs int64           `json:"confirmed_position_ms"`
	ConfirmedText       string          `json:"confirmed_text,omitempty"`
	PlaybackEpoch       uint64          `json:"playback_epoch,omitempty"`
	Settled             bool            `json:"settled"`
	SettlementUncertain bool            `json:"settlement_uncertain"`
	CreatedAt           time.Time       `json:"created_at"`
	SettledAt           *time.Time      `json:"settled_at,omitempty"`
}

type VoiceInput struct {
	ID              string         `json:"id"`
	Format          AudioFormat    `json:"format"`
	StartedAt       time.Time      `json:"started_at"`
	EndedAt         time.Time      `json:"ended_at,omitempty"`
	DurationMs      int64          `json:"duration_ms"`
	EndpointReason  EndpointReason `json:"endpoint_reason,omitempty"`
	Bytes           int            `json:"bytes"`
	QualityDegraded bool           `json:"quality_degraded,omitempty"`
	Transcript      Transcript     `json:"transcript,omitempty"`
}

type VoiceTurn struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	InputID   string `json:"input_id"`
	// Kind 空 = user（旧记录兼容）；background_report = 后台任务完成后的语音汇报轮。
	Kind TurnKind `json:"kind,omitempty"`
	// TaskID 后台任务 id（仅 background_report 轮有值）。
	TaskID      string           `json:"task_id,omitempty"`
	Status      TurnStatus       `json:"status"`
	Transcript  Transcript       `json:"transcript,omitempty"`
	CommittedAt *time.Time       `json:"committed_at,omitempty"`
	AgentRunID  string           `json:"agent_run_id,omitempty"`
	ResponseIDs []string         `json:"response_ids,omitempty"`
	Reason      string           `json:"reason,omitempty"`
	Interrupt   *InterruptRecord `json:"interrupt,omitempty"`
	Latency     *TurnLatency     `json:"latency,omitempty"`
	CreatedAt   time.Time        `json:"created_at"`
	UpdatedAt   time.Time        `json:"updated_at"`
}

// ChunkPart 段内流式的一段音频：自带容器头、可独立解码播放（本机 TTS 每 ~0.32s 一片）。
// OffsetMs 是它在整段里的起点，Voice 侧按 Index 顺序发二进制帧。
type ChunkPart struct {
	Index      int           `json:"index"`
	AudioRef   core.MediaRef `json:"audio_ref"`
	OffsetMs   int64         `json:"offset_ms"`
	DurationMs int64         `json:"duration_ms"`
}

type SpeechChunk struct {
	ID                  string         `json:"id"`
	ResponseID          string         `json:"response_id"`
	SegmentID           string         `json:"segment_id,omitempty"`
	Sequence            uint64         `json:"sequence"`
	TextRange           TextRange      `json:"text_range,omitempty"`
	SpeakText           string         `json:"speak_text,omitempty"`
	Status              ChunkStatus    `json:"status"`
	AudioRef            *core.MediaRef `json:"audio_ref,omitempty"`
	AudioFormat         AudioFormat    `json:"audio_format,omitempty"`
	DurationMs          int64          `json:"duration_ms"`
	PlayedMs            int64          `json:"played_ms"`
	PlaybackEpoch       uint64         `json:"playback_epoch,omitempty"`
	ErrorCode           string         `json:"error_code,omitempty"`
	Delivered           bool           `json:"delivered,omitempty"`
	Acked               bool           `json:"acked,omitempty"`
	DeliveryUnconfirmed bool           `json:"delivery_unconfirmed,omitempty"`
	// Parts 段内流式到位的分片（按 Index 升序）；空 = 一次性交付的普通 chunk。
	Parts          []ChunkPart `json:"parts,omitempty"`
	PartsDelivered int         `json:"parts_delivered,omitempty"`
	// StreamFinal 已向客户端发过「本段没有后续音频」的收口元数据。
	StreamFinal bool                 `json:"stream_final,omitempty"`
	Alignment   []TextAudioAlignment `json:"alignment,omitempty"`
	CreatedAt   time.Time            `json:"created_at"`
	DeliveredAt *time.Time           `json:"delivered_at,omitempty"`
	PlayingAt   *time.Time           `json:"playing_at,omitempty"`
	CompletedAt *time.Time           `json:"completed_at,omitempty"`
}

type TextAudioAlignment struct {
	TextStartRune int    `json:"text_start_rune"`
	TextEndRune   int    `json:"text_end_rune"`
	AudioStartMs  int64  `json:"audio_start_ms"`
	AudioEndMs    int64  `json:"audio_end_ms"`
	Word          string `json:"word,omitempty"`
}

type VoiceResponse struct {
	ID                string           `json:"id"`
	TurnID            string           `json:"turn_id"`
	RunID             string           `json:"run_id,omitempty"`
	AgentResponseID   string           `json:"response_id,omitempty"`
	SpeechTaskID      string           `json:"speech_task_id,omitempty"`
	Generation        uint64           `json:"generation"`
	Delivery          DeliveryStatus   `json:"delivery"`
	Playback          PlaybackStatus   `json:"playback"`
	DeliveryOnly      bool             `json:"delivery_only,omitempty"`
	GeneratedText     string           `json:"generated_text,omitempty"`
	GeneratedComplete bool             `json:"generated_complete,omitempty"`
	Chunks            []*SpeechChunk   `json:"chunks,omitempty"`
	Snapshot          PlaybackSnapshot `json:"snapshot,omitempty"`
	Interrupt         *InterruptRecord `json:"interrupt,omitempty"`
	ErrorCode         string           `json:"error_code,omitempty"`
	Reason            string           `json:"reason,omitempty"`
	Sealed            bool             `json:"sealed,omitempty"`
	CreatedAt         time.Time        `json:"created_at"`
	UpdatedAt         time.Time        `json:"updated_at"`
}

type VoiceSession struct {
	ID               string                      `json:"id"`
	Workspace        string                      `json:"workspace"`
	AgentSessionID   string                      `json:"agent_session_id"`
	Mode             string                      `json:"mode"`
	BargeIn          bool                        `json:"barge_in"`
	Status           SessionStatus               `json:"status"`
	Generation       uint64                      `json:"generation"`
	InstanceEpoch    uint64                      `json:"instance_epoch"`
	CreatedAt        time.Time                   `json:"created_at"`
	UpdatedAt        time.Time                   `json:"updated_at"`
	Turns            map[string]*VoiceTurn       `json:"turns,omitempty"`
	TurnOrder        []string                    `json:"turn_order,omitempty"`
	Responses        map[string]*VoiceResponse   `json:"responses,omitempty"`
	ResponseOrder    []string                    `json:"response_order,omitempty"`
	ActiveTurnID     string                      `json:"active_turn_id,omitempty"`
	ActiveResponseID string                      `json:"active_response_id,omitempty"`
	Interrupts       map[string]*InterruptRecord `json:"interrupts,omitempty"`
	InterruptOrder   []string                    `json:"interrupt_order,omitempty"`
	ClosedAt         *time.Time                  `json:"closed_at,omitempty"`
	CloseReason      string                      `json:"close_reason,omitempty"`
}

// ─────────────────────────────── state machine tables ───────────────────────────────

func CanTransitionSession(from, to SessionStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case SessionCreated:
		return to == SessionInitializing || to == SessionClosing || to == SessionFailed
	case SessionInitializing:
		return to == SessionReady || to == SessionClosing || to == SessionFailed
	case SessionReady:
		return to == SessionActive || to == SessionClosing || to == SessionFailed
	case SessionActive:
		return to == SessionSuspended || to == SessionClosing || to == SessionFailed
	case SessionSuspended:
		return to == SessionActive || to == SessionClosing || to == SessionFailed
	case SessionClosing:
		return to == SessionClosed
	case SessionClosed, SessionFailed:
		return false
	default:
		return false
	}
}

func CanTransitionTurn(from, to TurnStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case TurnCreated:
		return to == TurnListening || to == TurnCancelled || to == TurnFailed
	case TurnListening:
		return to == TurnTranscribing || to == TurnCancelled || to == TurnFailed
	case TurnTranscribing:
		return to == TurnRecognized || to == TurnCancelled || to == TurnFailed
	case TurnRecognized:
		return to == TurnCommitted || to == TurnCancelled || to == TurnFailed
	case TurnCommitted:
		return to == TurnProcessing || to == TurnCancelled || to == TurnFailed || to == TurnInterrupted
	case TurnProcessing:
		return to == TurnCompleted || to == TurnCancelled || to == TurnFailed || to == TurnInterrupted
	case TurnCompleted:
		return to == TurnInterrupted
	case TurnInterrupted:
		return to == TurnCompleted
	case TurnCancelled, TurnFailed:
		return false
	default:
		return false
	}
}

func CanTransitionDelivery(from, to DeliveryStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case DeliveryCreated:
		return to == DeliveryReceiving || to == DeliveryCancelled || to == DeliveryFailed || to == DeliveryInterrupted
	case DeliveryReceiving:
		return to == DeliveryDelivered || to == DeliveryCancelled || to == DeliveryFailed || to == DeliveryInterrupted
	case DeliveryDelivered:
		return to == DeliveryCancelled || to == DeliveryFailed || to == DeliveryInterrupted
	case DeliveryCancelled, DeliveryFailed, DeliveryInterrupted:
		return false
	default:
		return false
	}
}

func CanTransitionPlayback(from, to PlaybackStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case PlaybackIdle:
		return to == PlaybackBuffering || to == PlaybackInterrupted || to == PlaybackFailed || to == PlaybackCancelled
	case PlaybackBuffering:
		return to == PlaybackPlaying || to == PlaybackPaused || to == PlaybackCompleted || to == PlaybackInterrupted || to == PlaybackFailed || to == PlaybackCancelled
	case PlaybackPlaying:
		return to == PlaybackPaused || to == PlaybackBuffering || to == PlaybackCompleted || to == PlaybackInterrupted || to == PlaybackFailed || to == PlaybackCancelled
	case PlaybackPaused:
		return to == PlaybackPlaying || to == PlaybackBuffering || to == PlaybackCompleted || to == PlaybackInterrupted || to == PlaybackFailed || to == PlaybackCancelled
	case PlaybackCompleted, PlaybackInterrupted, PlaybackFailed, PlaybackCancelled:
		return false
	default:
		return false
	}
}

func CanTransitionChunk(from, to ChunkStatus) bool {
	if from == to {
		return true
	}
	switch from {
	case ChunkPending:
		return to == ChunkReady || to == ChunkCancelled || to == ChunkFailed
	case ChunkReady:
		return to == ChunkDelivered || to == ChunkPlaying || to == ChunkCancelled || to == ChunkFailed
	case ChunkDelivered:
		return to == ChunkPlaying || to == ChunkInterrupted || to == ChunkCancelled || to == ChunkFailed
	case ChunkPlaying:
		return to == ChunkPlayed || to == ChunkInterrupted || to == ChunkCancelled || to == ChunkFailed
	case ChunkPlayed:
		return to == ChunkInterrupted
	case ChunkInterrupted:
		return false
	case ChunkCancelled, ChunkFailed:
		return false
	default:
		return false
	}
}

func transitionSession(s *VoiceSession, to SessionStatus) error {
	if !CanTransitionSession(s.Status, to) {
		return &TransitionError{Entity: "session", From: string(s.Status), To: string(to)}
	}
	s.Status = to
	return nil
}

func transitionTurn(t *VoiceTurn, to TurnStatus) error {
	if !CanTransitionTurn(t.Status, to) {
		return &TransitionError{Entity: "turn", From: string(t.Status), To: string(to)}
	}
	t.Status = to
	return nil
}

func transitionDelivery(r *VoiceResponse, to DeliveryStatus) error {
	if !CanTransitionDelivery(r.Delivery, to) {
		return &TransitionError{Entity: "response.delivery", From: string(r.Delivery), To: string(to)}
	}
	r.Delivery = to
	return nil
}

func transitionPlayback(r *VoiceResponse, to PlaybackStatus) error {
	if !CanTransitionPlayback(r.Playback, to) {
		return &TransitionError{Entity: "response.playback", From: string(r.Playback), To: string(to)}
	}
	r.Playback = to
	return nil
}

func transitionChunk(c *SpeechChunk, to ChunkStatus) error {
	if !CanTransitionChunk(c.Status, to) {
		return &TransitionError{Entity: "chunk", From: string(c.Status), To: string(to)}
	}
	c.Status = to
	return nil
}

func (s *VoiceSession) Terminal() bool {
	return s.Status == SessionClosed || s.Status == SessionFailed
}

func (t *VoiceTurn) Terminal() bool {
	return t.Status == TurnCompleted || t.Status == TurnCancelled || t.Status == TurnFailed || t.Status == TurnInterrupted
}

func (r *VoiceResponse) TerminalDelivery() bool {
	return r.Delivery == DeliveryDelivered || r.Delivery == DeliveryCancelled || r.Delivery == DeliveryFailed || r.Delivery == DeliveryInterrupted
}

func (r *VoiceResponse) TerminalPlayback() bool {
	return r.Playback == PlaybackCompleted || r.Playback == PlaybackInterrupted || r.Playback == PlaybackFailed || r.Playback == PlaybackCancelled
}
