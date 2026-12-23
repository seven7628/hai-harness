// Package integration 定义跨 Bounded Context 的 Published Language 事件信封与载荷
// （03 §3）。只依赖标准库与 core；不 import events（避免把 wire 契约与集成契约耦合）。
//
// 进程内事件是强类型载荷（不 double-marshal）；JSON 只在落盘/跨进程边界产生。
package integration

import (
	"errors"
	"fmt"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// Type 集成事件类型（点分命名，如 agent.response.content.delta）。
type Type string

// Source 事件发布方。
type Source string

const (
	SourceAgent  Source = "agent"
	SourceSpeech Source = "speech"
	SourceVoice  Source = "voice"
	SourceHost   Source = "host"

	// Version 当前协议版本（破坏性变更升版本或换 Type）。
	Version = 1
)

// Agent Response / Run 集成事件类型（03 §3.2）。
const (
	TypeAgentResponseStarted          Type = "agent.response.started"
	TypeAgentResponseContentDelta     Type = "agent.response.content.delta"
	TypeAgentResponseContentCompleted Type = "agent.response.content.completed"
	TypeAgentResponseCompleted        Type = "agent.response.completed"
	TypeAgentResponseCancelled        Type = "agent.response.cancelled"
	TypeAgentResponseFailed           Type = "agent.response.failed"
	TypeAgentRunCancelled             Type = "agent.run.cancelled"
	TypeAgentRunCompleted             Type = "agent.run.completed"
	TypeAgentRunFailed                Type = "agent.run.failed"
)

// Envelope 跨上下文事件信封（03 §3.1）。关联 ID 只填与本事件有关的，禁止制造假关联。
type Envelope struct {
	EventID string `json:"event_id"`
	Type    Type   `json:"type"`
	Version int    `json:"event_version"`
	Source  Source `json:"source"`

	VoiceSessionID string `json:"voice_session_id,omitempty"`
	AgentSessionID string `json:"agent_session_id,omitempty"`
	TurnID         string `json:"turn_id,omitempty"`
	InputID        string `json:"input_id,omitempty"`
	RunID          string `json:"run_id,omitempty"`
	ResponseID     string `json:"response_id,omitempty"`
	SpeechTaskID   string `json:"speech_task_id,omitempty"`
	SegmentID      string `json:"segment_id,omitempty"`
	ChunkID        string `json:"chunk_id,omitempty"`

	Generation uint64 `json:"generation,omitempty"` // 交付代次；仅交付/播放相关事件必填
	Sequence   uint64 `json:"sequence,omitempty"`   // 流内序号；含义由 Type 决定（03 §4）

	CorrelationID string `json:"correlation_id"`
	CausationID   string `json:"causation_id,omitempty"`

	Timestamp time.Time `json:"timestamp"`
}

// Event 强类型集成事件。
type Event struct {
	Envelope
	Payload Payload `json:"payload"`
}

// Payload 载荷接口：绑定 Type，防止错配。
type Payload interface {
	payloadType() Type
}

// Validate 校验信封必填字段与 Type/Payload 匹配（构造器/边界调用）。
func (e Event) Validate() error {
	if e.EventID == "" {
		return errors.New("integration: event_id is required")
	}
	if e.Type == "" {
		return errors.New("integration: type is required")
	}
	if e.Version != Version {
		return fmt.Errorf("integration: unsupported event_version %d (want %d)", e.Version, Version)
	}
	switch e.Source {
	case SourceAgent, SourceSpeech, SourceVoice, SourceHost:
	default:
		return fmt.Errorf("integration: unknown source %q", e.Source)
	}
	if e.Timestamp.IsZero() {
		return errors.New("integration: timestamp is required")
	}
	if e.Payload == nil {
		return errors.New("integration: payload is required")
	}
	if got := e.Payload.payloadType(); got != e.Type {
		return fmt.Errorf("integration: payload type %q does not match envelope type %q", got, e.Type)
	}
	return nil
}

// ResponseSource 进程内订阅 Agent 稳定事件子集（03 §1.1 / §7.1）的端口。
//
// 实现约束（P1 落地）：
//   - 只订阅 llm_start/content_chunk/llm_end/llm_error/llm_cancelled/agent_end；
//   - 必须非阻塞：可重建的增量允许合并/丢弃，终态不可静默丢；绝不得反压 Agent 流式读取；
//   - 订阅按会话隔离，Close 幂等；消费者慢时自行缓冲或上报诊断。
//
// 返回的 cancel 关闭订阅并释放资源；buffer <= 0 由实现取默认值。
type ResponseSource interface {
	SubscribeResponseEvents(sessionID string, buffer int) (<-chan Event, func())
}

// ---- Agent Response / Run 载荷 ----

type AgentResponseStarted struct {
	RunID      string    `json:"run_id"`
	ResponseID string    `json:"response_id"`
	Model      string    `json:"model,omitempty"`
	StartedAt  time.Time `json:"started_at"`
}

func (AgentResponseStarted) payloadType() Type { return TypeAgentResponseStarted }

type AgentResponseContentDelta struct {
	ResponseID string `json:"response_id"`
	Sequence   uint64 `json:"sequence"`
	Delta      string `json:"delta"`
}

func (AgentResponseContentDelta) payloadType() Type { return TypeAgentResponseContentDelta }

type AgentResponseContentCompleted struct {
	ResponseID string `json:"response_id"`
	Content    string `json:"content"`
	Partial    bool   `json:"partial,omitempty"`
}

func (AgentResponseContentCompleted) payloadType() Type { return TypeAgentResponseContentCompleted }

type AgentResponseCompleted struct {
	ResponseID   string      `json:"response_id"`
	FinishReason string      `json:"finish_reason"`
	Usage        *core.Usage `json:"usage,omitempty"`
}

func (AgentResponseCompleted) payloadType() Type { return TypeAgentResponseCompleted }

type AgentResponseCancelled struct {
	ResponseID    string      `json:"response_id"`
	Reason        string      `json:"reason"`
	GeneratedText string      `json:"generated_text"`
	Usage         *core.Usage `json:"usage,omitempty"`
}

func (AgentResponseCancelled) payloadType() Type { return TypeAgentResponseCancelled }

type AgentResponseFailed struct {
	ResponseID  string `json:"response_id"`
	ErrorKind   string `json:"error_kind,omitempty"`
	Message     string `json:"message"`
	PartialText string `json:"partial_text,omitempty"`
}

func (AgentResponseFailed) payloadType() Type { return TypeAgentResponseFailed }

type AgentRunCancelled struct {
	RunID      string `json:"run_id"`
	ResponseID string `json:"response_id,omitempty"`
	Reason     string `json:"reason"`
	Scope      string `json:"scope,omitempty"`
}

func (AgentRunCancelled) payloadType() Type { return TypeAgentRunCancelled }

type AgentRunCompleted struct {
	RunID        string `json:"run_id"`
	FinishReason string `json:"finish_reason"`
}

func (AgentRunCompleted) payloadType() Type { return TypeAgentRunCompleted }

type AgentRunFailed struct {
	RunID        string `json:"run_id"`
	FinishReason string `json:"finish_reason"`
	ErrorKind    string `json:"error_kind,omitempty"`
	Error        string `json:"error,omitempty"`
}

func (AgentRunFailed) payloadType() Type { return TypeAgentRunFailed }
