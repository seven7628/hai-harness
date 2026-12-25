package voice

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// seqAgent 每次 SubmitTurn 分配独立 run id（run_1、run_2…），用于验证串行提交队列。
type seqAgent struct {
	mu      sync.Mutex
	submits []SubmitTurnRequest
	reports []SubmitBackgroundReportRequest
	nextRun int
}

func (a *seqAgent) SubmitTurn(_ context.Context, req SubmitTurnRequest) (SubmitTurnResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.submits = append(a.submits, req)
	a.nextRun++
	return SubmitTurnResult{Status: SubmitAccepted, RunID: fmt.Sprintf("run_%d", a.nextRun)}, nil
}

func (a *seqAgent) SubmitBackgroundReport(_ context.Context, req SubmitBackgroundReportRequest) (SubmitTurnResult, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.reports = append(a.reports, req)
	a.nextRun++
	return SubmitTurnResult{Status: SubmitAccepted, RunID: fmt.Sprintf("run_%d", a.nextRun)}, nil
}

func (a *seqAgent) CancelRun(context.Context, CancelRunRequest) error { return nil }
func (a *seqAgent) InjectContext(context.Context, ContextNote) error  { return nil }

func (a *seqAgent) submitCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.submits)
}

func (a *seqAgent) submitsSnapshot() []SubmitTurnRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]SubmitTurnRequest(nil), a.submits...)
}

// 连续听（B0）：第二轮在上一轮还在 Processing 时完成转写/提交 → 必须排队，
// 等上一轮 run 结束才 SubmitTurn（否则第二句会被会话 pollInputs 当插话吞掉）。
func TestQueuedTurnSubmitWaitsForPreviousRun(t *testing.T) {
	agent := &seqAgent{}
	speech := &fakeSpeech{}
	out := &fakeOut{}
	store := &fakeStore{}
	cfg := SessionConfig{
		VoiceSessionID: "vs_q", Workspace: "/tmp/ws", AgentSessionID: "sess_q", Mode: "realtime_voice",
		Endpointing:   EndpointingConfig{Vad: VadEnergy, FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 120, SilenceMs: 600, MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100},
		InstanceEpoch: 1, SealWindow: 50 * time.Millisecond, ASRTimeout: 2 * time.Second,
	}
	rt, err := NewRuntime(cfg, agent, speech, out, store, newFakeASR("你好。"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	out.waitControl(t, "voice.session.ready", time.Second)

	sendSpeechAndStop(t, rt, "in_q1", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 1 && s.Turns[0].Status == TurnProcessing && agent.submitCount() == 1
	}, 2*time.Second)
	first := agent.submitsSnapshot()[0]
	// 第一轮还在 Processing（run_1 未结束）时，第二句说完并转写完成。
	sendSpeechAndStop(t, rt, "in_q2", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 2 && s.Turns[1].Status == TurnCommitted
	}, 2*time.Second)
	time.Sleep(50 * time.Millisecond)
	if got := agent.submitCount(); got != 1 {
		t.Fatalf("second turn submitted while first run active: submits=%d (queue must hold it)", got)
	}
	// 第一轮 run 收尾 → 自动提交第二轮。
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentTurnBound, TurnID: first.TurnID, RunID: "run_1"}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentRunEndedEv, TurnID: first.TurnID, RunID: "run_1", Status: "completed"}})
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return agent.submitCount() == 2 && s.Turns[1].AgentRunID == "run_2"
	}, 2*time.Second)
	subs := agent.submitsSnapshot()
	if subs[1].TurnID == subs[0].TurnID {
		t.Fatalf("queued turn reused previous turn id: %+v", subs)
	}
}

// slowSubmitAgent 第 1 次 SubmitTurn 阻塞到 release 关闭后返回 err（模拟提交在途 + 失败），
// 之后立即接受并分配 run_N。
type slowSubmitAgent struct {
	mu      sync.Mutex
	submits int
	reports int
	called  chan struct{}
	release chan struct{}
	err     error
}

func (a *slowSubmitAgent) SubmitTurn(ctx context.Context, _ SubmitTurnRequest) (SubmitTurnResult, error) {
	a.mu.Lock()
	a.submits++
	n := a.submits
	a.mu.Unlock()
	if n == 1 {
		select {
		case a.called <- struct{}{}:
		default:
		}
		select {
		case <-a.release:
		case <-ctx.Done():
			return SubmitTurnResult{}, ctx.Err()
		}
		return SubmitTurnResult{}, a.err
	}
	return SubmitTurnResult{Status: SubmitAccepted, RunID: fmt.Sprintf("run_%d", n)}, nil
}

func (a *slowSubmitAgent) SubmitBackgroundReport(context.Context, SubmitBackgroundReportRequest) (SubmitTurnResult, error) {
	a.mu.Lock()
	a.reports++
	n := a.reports
	a.mu.Unlock()
	return SubmitTurnResult{Status: SubmitAccepted, RunID: fmt.Sprintf("run_bg_%d", n)}, nil
}

func (a *slowSubmitAgent) CancelRun(context.Context, CancelRunRequest) error { return nil }
func (a *slowSubmitAgent) InjectContext(context.Context, ContextNote) error  { return nil }

func (a *slowSubmitAgent) submitCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.submits
}

// 提交在途时按停止（思考中），随后提交失败：该轮已是 Interrupted 且从未有过 run。
// 若不把「无 run 可等」记进 turnRunEnded，submitBlocked 会永久等一个不会结束的 run，
// 之后所有用户轮都被挡在 pendingSubmits 里没回复。
func TestStopDuringInFlightSubmitFailureDoesNotWedgeQueue(t *testing.T) {
	agent := &slowSubmitAgent{
		called: make(chan struct{}, 1), release: make(chan struct{}),
		err: errors.New("submit rejected"),
	}
	out := &fakeOut{}
	cfg := SessionConfig{
		VoiceSessionID: "vs_subfail", Workspace: "/tmp/ws", AgentSessionID: "sess_subfail", Mode: "realtime_voice",
		Endpointing:   EndpointingConfig{Vad: VadEnergy, FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 120, SilenceMs: 600, MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100},
		InstanceEpoch: 4, SealWindow: 50 * time.Millisecond, ASRTimeout: 2 * time.Second,
	}
	rt, err := NewRuntime(cfg, agent, &fakeSpeech{}, out, &fakeStore{}, newFakeASR("你好。"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	out.waitControl(t, "voice.session.ready", time.Second)

	sendSpeechAndStop(t, rt, "in_sf1", 20)
	select {
	case <-agent.called:
	case <-time.After(2 * time.Second):
		t.Fatal("SubmitTurn never started")
	}
	if err := rt.Send(MsgStop{Reason: InterruptUserStop}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 1 && s.Turns[0].Status == TurnInterrupted
	}, 2*time.Second)
	close(agent.release)
	// 提交失败回来之后再说下一句：必须能提交，不能被「Interrupted 但没 run」挡住。
	sendSpeechAndStop(t, rt, "in_sf2", 20)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		if agent.submitCount() >= 2 && len(snap.Turns) >= 2 && snap.Turns[1].AgentRunID == "run_2" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, _ := rt.Snapshot(context.Background())
	t.Fatalf("queue wedged after interrupted turn's submit failed: submits=%d turns=%s", agent.submitCount(), turnStatuses(snap))
}

// 连续听：上一轮未收尾时可能排队 ≥2 条用户轮；队首提交不能被「排在后面的排队轮」
// 当成在途 Committed 轮挡住 —— 否则两条以上排队轮互相锁死，之后所有输入全部无回复
// （2026-12-25 真机报障：第一句答完，后面三句全是 committed 无响应）。
func TestMultipleQueuedTurnsSubmitInOrder(t *testing.T) {
	agent := &seqAgent{}
	speech := &fakeSpeech{}
	out := &fakeOut{}
	store := &fakeStore{}
	cfg := SessionConfig{
		VoiceSessionID: "vs_multi", Workspace: "/tmp/ws", AgentSessionID: "sess_multi", Mode: "realtime_voice",
		Endpointing:   EndpointingConfig{Vad: VadEnergy, FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 120, SilenceMs: 600, MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100},
		InstanceEpoch: 3, SealWindow: 50 * time.Millisecond, ASRTimeout: 2 * time.Second,
	}
	rt, err := NewRuntime(cfg, agent, speech, out, store, newFakeASR("你好。"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	out.waitControl(t, "voice.session.ready", time.Second)

	sendSpeechAndStop(t, rt, "in_m1", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 1 && s.Turns[0].AgentRunID == "run_1"
	}, 2*time.Second)
	sendSpeechAndStop(t, rt, "in_m2", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 2 && s.Turns[1].Status == TurnCommitted
	}, 2*time.Second)
	sendSpeechAndStop(t, rt, "in_m3", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 3 && s.Turns[2].Status == TurnCommitted
	}, 2*time.Second)
	if got := agent.submitCount(); got != 1 {
		t.Fatalf("queued turns submitted early: submits=%d", got)
	}
	snap, _ := rt.Snapshot(context.Background())
	t1, t2 := snap.Turns[0].ID, snap.Turns[1].ID
	// turn1 run 收尾 → 队首 turn2 必须立刻提交（不能被 turn3 挡住）。
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentRunEndedEv, TurnID: t1, RunID: "run_1", Status: "completed"}})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ = rt.Snapshot(context.Background())
		if agent.submitCount() == 2 && len(snap.Turns) >= 3 && snap.Turns[1].AgentRunID == "run_2" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if agent.submitCount() != 2 {
		t.Fatalf("queue head blocked by later queued turns: submits=%d turns=%s", agent.submitCount(), turnStatuses(snap))
	}
	// turn2 run 收尾 → turn3 提交。
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentRunEndedEv, TurnID: t2, RunID: "run_2", Status: "completed"}})
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ = rt.Snapshot(context.Background())
		if agent.submitCount() == 3 && len(snap.Turns) >= 3 && snap.Turns[2].AgentRunID == "run_3" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("third queued turn not submitted: submits=%d turns=%s", agent.submitCount(), turnStatuses(snap))
}

// 连续听（B0）：思考中按停止键只能打断在跑的轮（turn1），不能打断排队未提交的
// 新一轮（turn2 → Interrupted 且永远没有 run 结束 → submitBlocked 永久卡死）；
// 旧 run 收尾后排队轮必须立刻提交（turn.completed 在打断时已发过也不能漏 flush）。
func TestStopDuringThinkingInterruptsRunningTurnNotQueued(t *testing.T) {
	agent := &seqAgent{}
	speech := &fakeSpeech{}
	out := &fakeOut{}
	store := &fakeStore{}
	cfg := SessionConfig{
		VoiceSessionID: "vs_stopq", Workspace: "/tmp/ws", AgentSessionID: "sess_stopq", Mode: "realtime_voice",
		Endpointing:   EndpointingConfig{Vad: VadEnergy, FrameMs: 20, SpeechStartFrames: 3, MinSpeechMs: 120, SilenceMs: 600, MaxUtteranceMs: 30000, CooldownMs: 0, PrerollMs: 100},
		InstanceEpoch: 2, SealWindow: 50 * time.Millisecond, ASRTimeout: 2 * time.Second,
	}
	rt, err := NewRuntime(cfg, agent, speech, out, store, newFakeASR("你好。"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rt.Close(context.Background()) })
	out.waitControl(t, "voice.session.ready", time.Second)

	sendSpeechAndStop(t, rt, "in_s1", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 1 && s.Turns[0].Status == TurnProcessing && s.Turns[0].AgentRunID == "run_1"
	}, 2*time.Second)
	firstID := func() string {
		snap, _ := rt.Snapshot(context.Background())
		return snap.Turns[0].ID
	}()
	sendSpeechAndStop(t, rt, "in_s2", 15)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 2 && s.Turns[1].Status == TurnCommitted
	}, 2*time.Second)
	if got := agent.submitCount(); got != 1 {
		t.Fatalf("queued turn submitted early: submits=%d", got)
	}
	// 思考中（还没有任何 response）按停止。
	if err := rt.Send(MsgStop{Reason: InterruptUserStop}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) >= 2 && s.Turns[0].Status == TurnInterrupted && s.Turns[1].Status == TurnCommitted
	}, 2*time.Second)
	// 旧 run 收尾 → 排队轮必须提交（run_2 绑定到 turn2）。
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{Kind: AgentRunEndedEv, TurnID: firstID, RunID: "run_1", Status: "aborted", CancelReason: "user_stop"}})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, _ := rt.Snapshot(context.Background())
		if agent.submitCount() == 2 && len(snap.Turns) >= 2 && snap.Turns[1].AgentRunID == "run_2" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	snap, _ := rt.Snapshot(context.Background())
	t.Fatalf("queued turn not submitted after interrupted run ended: submits=%d turns=%s", agent.submitCount(), turnStatuses(snap))
}

// blockingASR 第一次 Transcribe 阻塞到 release 关闭（模拟 ASR 在途），之后立即返回。
type blockingASR struct {
	release chan struct{}
	once    sync.Once
	mu      sync.Mutex
	calls   int
}

func (b *blockingASR) Name() string                  { return "blocking-asr" }
func (b *blockingASR) Capabilities() ASRCapabilities { return ASRCapabilities{MaxAudioMs: 300000} }
func (b *blockingASR) Transcribe(ctx context.Context, _ ASRRequest) (ASRResult, error) {
	b.mu.Lock()
	b.calls++
	call := b.calls
	b.mu.Unlock()
	if call == 1 {
		select {
		case <-b.release:
		case <-ctx.Done():
			return ASRResult{}, ctx.Err()
		}
	}
	return ASRResult{Text: "你好。", Language: "zh-CN"}, nil
}

// 连续听（B0）：新一轮 input 在前一轮还在 Transcribing 时打开，不能把前一轮
// 以 superseded 取消（此前 onInputStarted 会杀掉正在转写的轮次 → 用户停顿后
// 接着说会丢句）。
func TestNewInputDoesNotCancelTranscribingTurn(t *testing.T) {
	asr := &blockingASR{release: make(chan struct{})}
	rt, _, _, out, _ := newTestRuntime(t, asr)
	out.waitControl(t, "voice.session.ready", time.Second)
	sendSpeechAndStop(t, rt, "in_t1", 12)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) == 1 && s.Turns[0].Status == TurnTranscribing
	}, 2*time.Second)
	firstTurnID := func() string {
		snap, err := rt.Snapshot(context.Background())
		if err != nil || len(snap.Turns) == 0 {
			return ""
		}
		return snap.Turns[0].ID
	}()
	// 前一轮还在转写时立即打开下一段 input 并说话。
	sendInput(t, rt, "in_t2")
	for i := 0; i < 12; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_t2", Data: loudFrames(1)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(4 * time.Millisecond)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(out.eventsSnapshot()) > 0 {
			for _, ev := range out.eventsSnapshot() {
				if ev.Type == "voice.speech.started" {
					if tid, _ := ev.Payload["turn_id"].(string); tid != "" && tid != firstTurnID {
						goto started
					}
				}
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("second speech did not start a new turn")
started:
	snap, err := rt.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if snap.Turns[0].Status != TurnTranscribing {
		t.Fatalf("transcribing turn status = %s, want transcribing (must not be superseded)", snap.Turns[0].Status)
	}
	close(asr.release)
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return s.Turns[0].Status == TurnCompleted || s.Turns[0].Status == TurnProcessing
	}, 2*time.Second)
}
