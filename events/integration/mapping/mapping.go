// Package mapping 把现有 events 包的稳定 wire 事件映射为 events/integration 的
// Published Language（纯函数、无运行时副作用；03 §3.2 / §7.1）。
//
// 依赖方向：mapping → events + events/integration；events 本身不 import integration。
package mapping

import (
	"fmt"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/events/integration"
)

// Context 宿主提供的关联元数据（ID/Generation/Causation/Timestamp 由调用方决定）。
// EventID 为空时映射器会按来源事件生成稳定 ID（纯函数，便于测试/重放）。
type Context struct {
	EventID string

	VoiceSessionID string
	AgentSessionID string
	TurnID         string
	InputID        string
	Generation     uint64
	CausationID    string
	Timestamp      time.Time
}

// FromEvent 将一条 wire 事件映射为零/一条/多条集成事件（LLMEnd/LLMCancelled 各两条）。
// 返回空切片表示该 wire 事件不在稳定子集内（如 reasoning_chunk、可重试的 llm_error）。
func FromEvent(ev events.Event, ctx Context) ([]integration.Event, error) {
	if ev == nil {
		return nil, nil
	}
	var out []integration.Event
	add := func(typ integration.Type, payload integration.Payload, suffix string) {
		out = append(out, buildEvent(typ, ev, ctx, payload, suffix))
	}

	switch e := ev.(type) {
	case *events.LLMStart:
		respID := responseID(e.ResponseId, e.RequestId)
		add(integration.TypeAgentResponseStarted, integration.AgentResponseStarted{
			RunID:      e.RunId,
			ResponseID: respID,
			Model:      e.Model,
			StartedAt:  eventTime(e.Timestamp, ctx),
		}, "")

	case *events.ContentChunk:
		respID := responseID(e.ResponseId, e.RequestId)
		seq := e.Sequence
		if seq == 0 {
			// 旧日志兼容：Index 是 per-request 0 起序号，映射为 1 起 Sequence（03 §4.1）。
			seq = uint64(e.Index) + 1
		}
		add(integration.TypeAgentResponseContentDelta, integration.AgentResponseContentDelta{
			ResponseID: respID,
			Sequence:   seq,
			Delta:      e.Content,
		}, fmt.Sprintf(".%d", seq))

	case *events.ReasoningChunk:
		// reasoning 默认不进 Speech（03 §3.2）：不在稳定子集内。
		return nil, nil

	case *events.LLMEnd:
		respID := responseID(e.ResponseId, e.RequestId)
		add(integration.TypeAgentResponseContentCompleted, integration.AgentResponseContentCompleted{
			ResponseID: respID,
			Content:    e.Content,
			Partial:    false,
		}, ".content")
		add(integration.TypeAgentResponseCompleted, integration.AgentResponseCompleted{
			ResponseID:   respID,
			FinishReason: string(e.FinishReason),
			Usage:        e.Usage,
		}, ".response")

	case *events.LLMCancelled:
		respID := responseID(e.ResponseId, e.RequestId)
		add(integration.TypeAgentResponseContentCompleted, integration.AgentResponseContentCompleted{
			ResponseID: respID,
			Content:    e.Content,
			Partial:    true,
		}, ".content")
		add(integration.TypeAgentResponseCancelled, integration.AgentResponseCancelled{
			ResponseID:    respID,
			Reason:        e.Reason,
			GeneratedText: e.Content,
			Usage:         e.Usage,
		}, ".cancelled")

	case *events.LLMError:
		// 可重试的中间失败不是 Response 终态；取消类由 LLMCancelled 表达（取消≠失败）。
		if e.WillRetry {
			return nil, nil
		}
		if e.ErrorKind == "aborted" || e.ErrorKind == "canceled" {
			return nil, nil
		}
		respID := responseID(e.ResponseId, e.RequestId)
		add(integration.TypeAgentResponseFailed, integration.AgentResponseFailed{
			ResponseID: respID,
			ErrorKind:  e.ErrorKind,
			Message:    e.Message,
		}, "")

	case *events.AgentEnd:
		switch e.FinishReason {
		case core.FinishReasonAbort:
			add(integration.TypeAgentRunCancelled, integration.AgentRunCancelled{
				RunID:  e.RunId,
				Reason: e.CancelReason,
				Scope:  e.CancelScope,
			}, "")
		case core.FinishReasonError:
			add(integration.TypeAgentRunFailed, integration.AgentRunFailed{
				RunID:        e.RunId,
				FinishReason: string(e.FinishReason),
				ErrorKind:    e.ErrorKind,
				Error:        e.Error,
			}, "")
		default:
			add(integration.TypeAgentRunCompleted, integration.AgentRunCompleted{
				RunID:        e.RunId,
				FinishReason: string(e.FinishReason),
			}, "")
		}
	}

	return out, nil
}

func responseID(responseID, requestID string) string {
	if responseID != "" {
		return responseID
	}
	return requestID // 旧日志回退（03 §3.2）
}

func eventTime(ts time.Time, ctx Context) time.Time {
	if !ctx.Timestamp.IsZero() {
		return ctx.Timestamp
	}
	if !ts.IsZero() {
		return ts
	}
	return time.Now()
}

func buildEvent(typ integration.Type, ev events.Event, ctx Context, payload integration.Payload, suffix string) integration.Event {
	ts := ctx.Timestamp
	if ts.IsZero() {
		ts = sourceTime(ev)
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	eventID := ctx.EventID
	if eventID == "" {
		eventID = defaultEventID(ev, typ, suffix)
	} else if suffix != "" {
		eventID += suffix
	}
	corr := ctx.TurnID
	if corr == "" {
		corr = ctx.InputID
	}
	env := integration.Envelope{
		EventID:        eventID,
		Type:           typ,
		Version:        integration.Version,
		Source:         integration.SourceAgent,
		VoiceSessionID: ctx.VoiceSessionID,
		AgentSessionID: ctx.AgentSessionID,
		TurnID:         ctx.TurnID,
		InputID:        ctx.InputID,
		Generation:     ctx.Generation,
		CorrelationID:  corr,
		CausationID:    ctx.CausationID,
		Timestamp:      ts,
	}
	switch p := payload.(type) {
	case integration.AgentResponseStarted:
		env.RunID = p.RunID
		env.ResponseID = p.ResponseID
	case integration.AgentResponseContentDelta:
		env.ResponseID = p.ResponseID
		env.Sequence = p.Sequence
	case integration.AgentResponseContentCompleted:
		env.ResponseID = p.ResponseID
	case integration.AgentResponseCompleted:
		env.ResponseID = p.ResponseID
	case integration.AgentResponseCancelled:
		env.ResponseID = p.ResponseID
	case integration.AgentResponseFailed:
		env.ResponseID = p.ResponseID
	case integration.AgentRunCancelled:
		env.RunID = p.RunID
	case integration.AgentRunCompleted:
		env.RunID = p.RunID
	case integration.AgentRunFailed:
		env.RunID = p.RunID
	}
	if env.RunID == "" {
		env.RunID = sourceRunID(ev)
	}
	if env.CorrelationID == "" {
		env.CorrelationID = env.RunID
		if env.CorrelationID == "" {
			env.CorrelationID = env.ResponseID
		}
	}
	return integration.Event{Envelope: env, Payload: payload}
}

func sourceRunID(ev events.Event) string {
	switch e := ev.(type) {
	case *events.LLMStart:
		return e.RunId
	case *events.ContentChunk:
		return e.RunId
	case *events.LLMEnd:
		return e.RunId
	case *events.LLMCancelled:
		return e.RunId
	case *events.LLMError:
		return e.RunId
	case *events.AgentEnd:
		return e.RunId
	default:
		return ""
	}
}

func sourceTime(ev events.Event) time.Time {
	switch e := ev.(type) {
	case *events.LLMStart:
		return e.Timestamp
	case *events.ContentChunk:
		return e.Timestamp
	case *events.ReasoningChunk:
		return e.Timestamp
	case *events.LLMEnd:
		return e.Timestamp
	case *events.LLMError:
		return e.Timestamp
	case *events.LLMCancelled:
		return e.Timestamp
	case *events.AgentEnd:
		return e.Timestamp
	}
	return time.Time{}
}

func defaultEventID(ev events.Event, typ integration.Type, suffix string) string {
	runID, respID := "", ""
	switch e := ev.(type) {
	case *events.LLMStart:
		runID, respID = e.RunId, responseID(e.ResponseId, e.RequestId)
	case *events.ContentChunk:
		runID, respID = e.RunId, responseID(e.ResponseId, e.RequestId)
	case *events.LLMEnd:
		runID, respID = e.RunId, responseID(e.ResponseId, e.RequestId)
	case *events.LLMCancelled:
		runID, respID = e.RunId, responseID(e.ResponseId, e.RequestId)
	case *events.LLMError:
		runID, respID = e.RunId, responseID(e.ResponseId, e.RequestId)
	case *events.AgentEnd:
		runID = e.RunId
	}
	id := fmt.Sprintf("agent:%s:%s:%s", runID, respID, typ)
	if suffix != "" {
		id += suffix
	}
	return id
}
