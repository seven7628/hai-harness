package main

// 实时语音（P2 realtime_voice）宿主装配：Voice Runtime ↔ Agent Session ↔ Speech Runtime。
// - 仅当 voice.mode=realtime_voice 且显式 voice_session_create 时才创建 runtime（text_only/text_speech 零开销）；
// - 语音事件经唯一 wire 类型 voice_event（不落盘）或本地 WS 下发；音频字节只走 WS 二进制帧；
// - 子 agent 运行不进入 Voice（只绑定根 run）；P2 barge_in 固定 false（manual_only）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/session"
	"github.com/seven7628/hai-harness/speech"
	"github.com/seven7628/hai-harness/voice"
)

type bridgeVoiceSession struct {
	voiceSessionID string
	instanceEpoch  uint64
	agentSession   *bridgeSession
	rt             *voice.Runtime
	transport      *voiceTransport

	mu         sync.Mutex
	runTurn    map[string]string // run_id -> voice turn_id
	runResp    map[string]string // run_id -> current response_id
	currentRun string

	closed    atomic.Bool
	closeOnce sync.Once
	dropNote  atomic.Bool
}

func newBridgeVoiceSession(id string, epoch uint64, bs *bridgeSession, rt *voice.Runtime, tr *voiceTransport) *bridgeVoiceSession {
	return &bridgeVoiceSession{
		voiceSessionID: id, instanceEpoch: epoch, agentSession: bs, rt: rt, transport: tr,
		runTurn: map[string]string{}, runResp: map[string]string{},
	}
}

func (vs *bridgeVoiceSession) setRuntime(rt *voice.Runtime) {
	vs.mu.Lock()
	vs.rt = rt
	vs.mu.Unlock()
}

func (vs *bridgeVoiceSession) runtime() *voice.Runtime {
	if vs == nil {
		return nil
	}
	vs.mu.Lock()
	defer vs.mu.Unlock()
	return vs.rt
}

func (vs *bridgeVoiceSession) close() {
	if vs == nil {
		return
	}
	vs.closeOnce.Do(func() {
		vs.closed.Store(true)
		if vs.transport != nil {
			vs.transport.close()
		}
		if rt := vs.runtime(); rt != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rt.Close(ctx)
			cancel()
		}
	})
}

// closeVoice 关闭并摘除会话上的 Voice 运行时（幂等）。
func (bs *bridgeSession) closeVoice() {
	if bs == nil {
		return
	}
	bs.voiceMu.Lock()
	vs := bs.voice
	bs.voice = nil
	bs.voiceMu.Unlock()
	if vs != nil {
		vs.close()
		if bs.m != nil && bs.m.voiceHostIfAny() != nil {
			bs.m.voiceHostIfAny().removeSession(vs.voiceSessionID)
		}
	}
}

func (bs *bridgeSession) currentVoice() *bridgeVoiceSession {
	if bs == nil {
		return nil
	}
	bs.voiceMu.Lock()
	defer bs.voiceMu.Unlock()
	return bs.voice
}

// voiceBusy reports whether the session has a live VoiceSession that must not
// be LRU-evicted (04 §4.2, 07 §1). Cheap: atomic/flag checks only.
func (bs *bridgeSession) voiceBusy() bool {
	vs := bs.currentVoice()
	if vs == nil || vs.closed.Load() {
		return false
	}
	rt := vs.runtime()
	if rt == nil {
		return true
	}
	return !rt.Terminal()
}

// observeVoice 在 bridgeSession.emit 的 dispatchMu 内调用：只做 O(1) 非阻塞映射入队。
func (bs *bridgeSession) observeVoice(e events.Event) {
	vs := bs.currentVoice()
	if vs == nil || vs.closed.Load() || e == nil {
		return
	}
	if _, ok := e.(*events.VoiceEvent); ok {
		return // 自己的输出不再回流
	}
	if agentTaskIDOf(e) != "" {
		return // 子智能体不进入 Voice 根 Turn
	}
	now := time.Now()
	switch ev := e.(type) {
	case *events.UserInputsConsumed:
		if ev.TurnId == "" {
			return
		}
		inputID := ""
		if len(ev.InputIds) > 0 {
			inputID = ev.InputIds[0]
		}
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentTurnBound, TurnID: ev.TurnId, InputID: inputID,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})

	case *events.AgentStart:
		if ev.ParentRunId != "" || ev.Depth > 0 || ev.TurnId == "" {
			return
		}
		inputID := ""
		if len(ev.InputIds) > 0 {
			inputID = ev.InputIds[0]
		}
		vs.mu.Lock()
		vs.runTurn[ev.RunId] = ev.TurnId
		vs.currentRun = ev.RunId
		vs.mu.Unlock()
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentTurnBound, TurnID: ev.TurnId, InputID: inputID, RunID: ev.RunId,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})

	case *events.LLMStart:
		if ev.AgentTaskId != "" {
			return
		}
		vs.mu.Lock()
		turnID := vs.runTurn[ev.RunId]
		respID := speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		if turnID != "" {
			vs.runResp[ev.RunId] = respID
		}
		vs.mu.Unlock()
		if turnID == "" {
			return
		}
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentResponseStartedEv, TurnID: turnID, RunID: ev.RunId,
			ResponseID: respID, Model: ev.Model, Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})

	case *events.ContentChunk:
		if ev.AgentTaskId != "" {
			return
		}
		vs.mu.Lock()
		turnID := vs.runTurn[ev.RunId]
		respID := vs.runResp[ev.RunId]
		vs.mu.Unlock()
		if turnID == "" {
			return
		}
		if respID == "" {
			respID = speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		}
		seq := ev.Sequence
		if seq == 0 {
			seq = uint64(ev.Index) + 1
		}
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentResponseDeltaEv, TurnID: turnID, RunID: ev.RunId,
			ResponseID: respID, Sequence: seq, Text: ev.Content,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})

	case *events.LLMEnd:
		if ev.AgentTaskId != "" {
			return
		}
		vs.mu.Lock()
		turnID := vs.runTurn[ev.RunId]
		respID := vs.runResp[ev.RunId]
		vs.mu.Unlock()
		if turnID == "" {
			return
		}
		if respID == "" {
			respID = speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		}
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentResponseCompletedEv, TurnID: turnID, RunID: ev.RunId,
			ResponseID: respID, Text: ev.Content, Complete: true,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})

	case *events.LLMCancelled:
		if ev.AgentTaskId != "" {
			return
		}
		vs.mu.Lock()
		turnID := vs.runTurn[ev.RunId]
		respID := vs.runResp[ev.RunId]
		vs.mu.Unlock()
		if turnID == "" {
			return
		}
		if respID == "" {
			respID = speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		}
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentResponseCancelledEv, TurnID: turnID, RunID: ev.RunId,
			ResponseID: respID, Text: ev.Content, CancelReason: ev.Reason,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})

	case *events.LLMError:
		if ev.WillRetry || ev.ErrorKind == "aborted" || ev.ErrorKind == "canceled" {
			return
		}
		if ev.AgentTaskId != "" {
			return
		}
		vs.mu.Lock()
		turnID := vs.runTurn[ev.RunId]
		respID := vs.runResp[ev.RunId]
		vs.mu.Unlock()
		if turnID == "" {
			return
		}
		if respID == "" {
			respID = speechResponseID(ev.ResponseId, ev.RequestId, ev.RunId)
		}
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentResponseFailedEv, TurnID: turnID, RunID: ev.RunId,
			ResponseID: respID, Status: ev.ErrorKind, Text: ev.Message,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})

	case *events.AgentEnd:
		if ev.ParentRunId != "" || ev.Depth > 0 {
			return
		}
		vs.mu.Lock()
		turnID := vs.runTurn[ev.RunId]
		delete(vs.runTurn, ev.RunId)
		delete(vs.runResp, ev.RunId)
		if vs.currentRun == ev.RunId {
			vs.currentRun = ""
		}
		vs.mu.Unlock()
		if turnID == "" {
			return
		}
		status := "completed"
		switch ev.FinishReason {
		case core.FinishReasonError:
			status = "failed"
		case core.FinishReasonAbort:
			status = "aborted"
		}
		vs.sendAgentEvent(voice.AgentEvent{
			Kind: voice.AgentRunEndedEv, TurnID: turnID, RunID: ev.RunId,
			Status: status, CancelReason: ev.CancelReason, Text: ev.Error,
			Timestamp: eventTimeOrNow(ev.Timestamp, now),
		})
	}
}

func (vs *bridgeVoiceSession) sendAgentEvent(ev voice.AgentEvent) {
	rt := (*voice.Runtime)(nil)
	if vs != nil {
		rt = vs.runtime()
	}
	if rt == nil {
		return
	}
	if err := rt.Send(voice.MsgAgentEvent{Event: ev}); err != nil {
		// 这里运行在 bridgeSession.emit 的 dispatchMu 内：绝不能同步 emitVoiceError
		// （bs.emit 会重入同一把非重入锁，整条会话事件管线自锁）。改为合并式异步上报，
		// 等 emit 释放锁后再发 voice_event。
		if vs.dropNote.CompareAndSwap(false, true) {
			go func() {
				defer vs.dropNote.Store(false)
				if vs.closed.Load() || vs.agentSession == nil {
					return
				}
				vs.agentSession.emitVoiceError("voice_queue_full", fmt.Sprintf("语音事件队列已满: %v", err))
			}()
		}
	}
}

// emitVoiceControl 把 Voice 控制事件映射成唯一 UI wire 类型 voice_event（不落盘）。
func (vs *bridgeVoiceSession) emitVoiceControl(ev voice.ControlEvent) {
	if vs == nil || vs.agentSession == nil || vs.closed.Load() {
		return
	}
	if vs.agentSession.m != nil {
		vs.agentSession.m.voiceMetrics.observeControl(ev.Type, ev.Payload)
	}
	raw, err := json.Marshal(map[string]any{
		"type": ev.Type, "payload": ev.Payload, "generation": ev.Generation,
		"server_sequence": ev.ServerSequence, "timestamp": ev.Timestamp,
	})
	if err != nil {
		return
	}
	kind := voiceEventKindFor(ev.Type)
	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}
	turnID, _ := ev.Payload["turn_id"].(string)
	respID, _ := ev.Payload["response_id"].(string)
	seq := uint64(0)
	if ev.ServerSequence > 0 {
		seq = uint64(ev.ServerSequence)
	}
	vs.agentSession.emit(&events.VoiceEvent{
		Kind: kind, VoiceSessionID: vs.voiceSessionID, Generation: ev.Generation,
		TurnID: turnID, ResponseID: respID, ServerSequence: seq,
		Payload: raw, Timestamp: ts, EventType: events.VoiceEventType,
	})
}

func voiceEventKindFor(typ string) string {
	switch {
	case strings.HasPrefix(typ, "voice.session."):
		return events.VoiceEventKindSession
	case strings.HasPrefix(typ, "voice.transcript."), strings.HasPrefix(typ, "voice.speech."), strings.HasPrefix(typ, "voice.input."):
		return events.VoiceEventKindTranscript
	case strings.HasPrefix(typ, "voice.turn."), strings.HasPrefix(typ, "voice.background."):
		return events.VoiceEventKindTurn
	case strings.HasPrefix(typ, "voice.response.chunk"):
		return events.VoiceEventKindChunk
	case strings.HasPrefix(typ, "voice.playback."):
		return events.VoiceEventKindPlayback
	case typ == "voice.latency":
		return events.VoiceEventKindResponse
	case strings.HasPrefix(typ, "voice.response."):
		return events.VoiceEventKindResponse
	case typ == "voice.error":
		return events.VoiceEventKindError
	default:
		return events.VoiceEventKindResponse
	}
}

// ─────────────────────────────── AgentBridge adapter ───────────────────────────────

type voiceAgentBridge struct {
	bs *bridgeSession
	vs *bridgeVoiceSession
}

func (b *voiceAgentBridge) SubmitTurn(ctx context.Context, req voice.SubmitTurnRequest) (voice.SubmitTurnResult, error) {
	if b == nil || b.bs == nil || b.bs.s == nil {
		return voice.SubmitTurnResult{Status: voice.SubmitSessionClosed, Error: "session unavailable"}, nil
	}
	// 会话正在跑别的 run（例如项目会话里用户同时打字聊天）：不能把语音输入塞进 inbox ——
	// Session.pollInputs 会把它当插话吃掉，语音轮拿不到自己的 AgentStart/响应，
	// 永远停在 committed 堵死后续队列。返回瞬态忙，actor 会退避重试到会话空闲。
	if b.bs.s.IsRunning() {
		return voice.SubmitTurnResult{Status: voice.SubmitQueueFull, Error: "session busy"}, nil
	}
	msg := core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: req.Text})
	err := b.bs.s.Submit(ctx, session.Input{
		ID: req.InputID, TurnID: req.TurnID, Source: "voice", Message: msg, ReceivedAt: req.Timestamp,
	})
	if err == nil {
		// Submit 只入 inbox，不唤醒 runLoop；与 Ask/其它宿主入口一致，必须显式唤醒。
		b.bs.wakeRun()
		return voice.SubmitTurnResult{Status: voice.SubmitAccepted}, nil
	}
	switch {
	case errors.Is(err, session.ErrSessionClosed):
		return voice.SubmitTurnResult{Status: voice.SubmitSessionClosed, Error: err.Error()}, nil
	case errors.Is(err, session.ErrBudgetExceeded):
		return voice.SubmitTurnResult{Status: voice.SubmitBudgetExceeded, Error: err.Error()}, nil
	case errors.Is(err, session.ErrQueueFull):
		return voice.SubmitTurnResult{Status: voice.SubmitQueueFull, Error: err.Error()}, nil
	default:
		var hookErr *session.HookBlockedError
		if errors.As(err, &hookErr) {
			return voice.SubmitTurnResult{Status: voice.SubmitHookBlocked, Error: err.Error()}, nil
		}
		return voice.SubmitTurnResult{}, err
	}
}

func (b *voiceAgentBridge) SubmitBackgroundReport(_ context.Context, req voice.SubmitBackgroundReportRequest) (voice.SubmitTurnResult, error) {
	if b == nil || b.bs == nil || b.bs.s == nil {
		return voice.SubmitTurnResult{Status: voice.SubmitSessionClosed, Error: "session unavailable"}, nil
	}
	// 会话正在跑别的 run（文本输入/上一轮未收尾）时不能把 task_result 塞进 inbox：
	// Session.pollInputs 会把它当插话插进当前回答，汇报轮也拿不到自己的 AgentStart。
	if b.bs.s.IsRunning() {
		return voice.SubmitTurnResult{Status: voice.SubmitQueueFull, Error: "session busy"}, nil
	}
	var rerr error
	if req.Error != "" {
		rerr = errors.New(req.Error)
	}
	err := b.bs.s.PushVoiceReport(req.TaskID, req.Name, req.Result, req.Status, req.Usage, rerr, req.TurnID)
	if err == nil {
		b.bs.wakeRun()
		return voice.SubmitTurnResult{Status: voice.SubmitAccepted}, nil
	}
	switch {
	case errors.Is(err, session.ErrSessionClosed):
		return voice.SubmitTurnResult{Status: voice.SubmitSessionClosed, Error: err.Error()}, nil
	case errors.Is(err, session.ErrBudgetExceeded):
		return voice.SubmitTurnResult{Status: voice.SubmitBudgetExceeded, Error: err.Error()}, nil
	case errors.Is(err, session.ErrQueueFull):
		return voice.SubmitTurnResult{Status: voice.SubmitQueueFull, Error: err.Error()}, nil
	default:
		return voice.SubmitTurnResult{}, err
	}
}

func (b *voiceAgentBridge) CancelRun(ctx context.Context, req voice.CancelRunRequest) error {
	if b == nil || b.bs == nil || b.bs.s == nil {
		return nil
	}
	// Only cancel the run that is actually active right now; a late cancel for
	// an old run must never abort a newer text/voice run (04 §5.3).
	if req.RunID != "" {
		cur := b.bs.s.ActiveRunID()
		if cur == "" || cur != req.RunID {
			return voice.ErrStaleRun
		}
	}
	reason := string(req.Reason)
	if reason == "" {
		reason = events.CancelReasonOther
	}
	scope := req.Scope
	if scope == "" {
		scope = events.CancelScopeLLMOnly
	}
	b.bs.s.InterruptWithReason(reason, scope)
	return nil
}

func (b *voiceAgentBridge) InjectContext(_ context.Context, note voice.ContextNote) error {
	if b == nil || b.bs == nil || b.bs.s == nil {
		return nil
	}
	// Append a system message at the next turn boundary (never rewrite old
	// messages / provider prefix). 06 §4.2 step 6 / P2-6.
	prefix := "[语音播放覆盖] "
	text := prefix + note.Note
	if note.Coverage != "note_only" && strings.TrimSpace(note.ConfirmedText) != "" {
		text = prefix + "用户实际只听到以下已确认前缀：\n" + note.ConfirmedText + "\n" + note.Note
	}
	return b.bs.s.InjectSystemMessage(text)
}

// ─────────────────────────────── SpeechBridge adapter ───────────────────────────────

type voiceSpeechBridge struct {
	bs *bridgeSession
}

func (b *voiceSpeechBridge) PublishResponse(ev voice.AgentResponseEvent) {
	if b == nil || b.bs == nil {
		return
	}
	ss := b.bs.speech
	if ss == nil || ss.closed.Load() {
		return
	}
	var typ speech.ResponseEventType
	switch ev.Type {
	case voice.AgentResponseStarted:
		typ = speech.ResponseStarted
	case voice.AgentResponseContentDelta:
		typ = speech.ResponseContentDelta
	case voice.AgentResponseContentCompleted:
		typ = speech.ResponseContentCompleted
	case voice.AgentResponseCompleted:
		typ = speech.ResponseCompleted
	case voice.AgentResponseCancelled:
		typ = speech.ResponseCancelled
	case voice.AgentResponseFailed:
		typ = speech.ResponseFailed
	case voice.AgentRunCancelled:
		typ = speech.RunCancelled
	default:
		return
	}
	ss.rt.PublishResponse(speech.ResponseEvent{
		Type: typ, SessionID: b.bs.id, RunID: ev.RunID, ResponseID: ev.ResponseID,
		Generation: ev.Generation, Sequence: ev.Sequence, Content: ev.Content,
		Partial: ev.Partial, Reason: ev.Reason, ErrorKind: ev.ErrorKind,
		Message: ev.Message, Timestamp: ev.Timestamp,
	})
}

func (b *voiceSpeechBridge) CancelResponse(responseID, reason string) {
	if b == nil || b.bs == nil || b.bs.speech == nil {
		return
	}
	b.bs.speech.rt.CancelResponse(responseID, reason)
}

func (b *voiceSpeechBridge) CancelAll(reason string) {
	if b == nil || b.bs == nil || b.bs.speech == nil {
		return
	}
	b.bs.speech.rt.CancelAll(reason)
}

func (b *voiceSpeechBridge) ReadAudio(ctx context.Context, ref core.MediaRef) ([]byte, error) {
	if b == nil || b.bs == nil || b.bs.m == nil {
		return nil, errors.New("voice: host unavailable")
	}
	var store speech.AudioStore
	if b.bs.speech != nil {
		store = b.bs.speech.store
	}
	if store == nil {
		host := b.bs.m.speechHostState()
		_, st, _, err := host.ensureDepsFor(b.bs.workspace, b.bs.id)
		if err != nil {
			return nil, err
		}
		store = st
	}
	if store == nil {
		return nil, errors.New("voice: audio store unavailable")
	}
	return store.Read(ref)
}
