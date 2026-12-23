package events

import (
	"encoding/json"
	"time"
)

// VoiceEvent 面向 UI 的语音/播报状态事件（03 §7.3）。
//
// 这是唯一新增的语音 wire 类型：高频、短命、**不落盘**（加入 bridge 的
// isStreamingChunkType 等价判定）、不进 checkpoint；ViewReducer 显式忽略。
// 音频字节永远不进本事件（只带 core.MediaRef 等引用，载荷由宿主/UI 约定）。
type VoiceEvent struct {
	// RunId 所属运行（事件自包含）；子智能体事件也遵守 agent_task_id 盖章不变式。
	RunId       string `json:"run_id,omitempty"`
	AgentTaskId string `json:"agent_task_id,omitempty"`

	Kind           string          `json:"kind"` // session | speech | transcript | turn | response | chunk | playback | ledger | error
	VoiceSessionID string          `json:"voice_session_id,omitempty"`
	TurnID         string          `json:"turn_id,omitempty"`
	ResponseID     string          `json:"response_id,omitempty"`
	Generation     uint64          `json:"generation,omitempty"`
	ServerSequence uint64          `json:"server_sequence,omitempty"`
	Payload        json.RawMessage `json:"payload,omitempty"`

	Timestamp time.Time `json:"timestamp"`
	EventType EventType `json:"event_type"`
}

func (v *VoiceEvent) Type() EventType { return v.EventType }

// VoiceEventKind 取值（UI 按 kind 路由；未识别的 kind 前端忽略）。
const (
	VoiceEventKindSession    = "session"
	VoiceEventKindSpeech     = "speech"
	VoiceEventKindTranscript = "transcript"
	VoiceEventKindTurn       = "turn"
	VoiceEventKindResponse   = "response"
	VoiceEventKindChunk      = "chunk"
	VoiceEventKindPlayback   = "playback"
	VoiceEventKindLedger     = "ledger"
	VoiceEventKindError      = "error"
)
