package voice

import (
	"context"
	"testing"
	"time"
)

// 后台任务完成 → background_report 轮：actor 建轮、调 AgentBridge 提交（带 TurnID）、
// Agent 事件按 TurnID 绑定回来，run 结束即 turn.completed（A：前后台拆分闭环）。
func TestBackgroundReportTurnSubmitsAndCompletes(t *testing.T) {
	rt, agent, _, out, _ := newTestRuntime(t, newFakeASR("x"))
	out.waitControl(t, "voice.session.ready", time.Second)
	if err := rt.Send(MsgBackgroundReport{
		TurnID: "turn_report_1", TaskID: "task_1", Name: "查天气",
		Result: "晴，25 度", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	started := out.waitControl(t, "voice.turn.started", 2*time.Second)
	if got := started.Payload["kind"]; got != string(TurnKindBackgroundReport) {
		t.Fatalf("voice.turn.started kind = %v, want background_report", got)
	}
	if got := started.Payload["task_id"]; got != "task_1" {
		t.Fatalf("voice.turn.started task_id = %v, want task_1", got)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(agent.reportsSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	reports := agent.reportsSnapshot()
	if len(reports) != 1 {
		t.Fatalf("SubmitBackgroundReport calls = %d, want 1", len(reports))
	}
	if reports[0].TurnID != "turn_report_1" || reports[0].TaskID != "task_1" || reports[0].Result != "晴，25 度" || reports[0].Status != "completed" {
		t.Fatalf("report request mismatch: %+v", reports[0])
	}
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		turn := s.Turns[0]
		return turn != nil && turn.Kind == TurnKindBackgroundReport && turn.AgentRunID == "run_bg_1"
	}, 2*time.Second)

	// run 结束（无语音响应文本也应正常收敛为 completed）
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{
		Kind: AgentTurnBound, TurnID: "turn_report_1", RunID: "run_bg_1",
	}})
	_ = rt.Send(MsgAgentEvent{Event: AgentEvent{
		Kind: AgentRunEndedEv, TurnID: "turn_report_1", RunID: "run_bg_1", Status: "completed",
	}})
	completed := out.waitControl(t, "voice.turn.completed", 2*time.Second)
	if got := completed.Payload["turn_id"]; got != "turn_report_1" {
		t.Fatalf("completed turn_id = %v", got)
	}
	snap, err := rt.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Turns[0].Status; got != TurnCompleted {
		t.Fatalf("report turn status = %s, want completed", got)
	}
	if len(agent.submitsSnapshot()) != 0 {
		t.Fatalf("report must not use SubmitTurn (user submit): %+v", agent.submitsSnapshot())
	}
}

// 用户正在说话（input 未端点/activeTurn 未终态）时，后台结果排队，不插进当前轮；
// 输入取消/轮次结束后再提交。
func TestBackgroundReportDeferredWhileUserListening(t *testing.T) {
	rt, agent, _, out, _ := newTestRuntime(t, newFakeASR("x"))
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_bg")
	for i := 0; i < 8; i++ {
		if err := rt.Send(MsgAudioFrame{InputID: "in_bg", Data: loudFrames(1)}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	out.waitControl(t, "voice.speech.started", 2*time.Second)
	if err := rt.Send(MsgBackgroundReport{
		TurnID: "turn_report_2", TaskID: "task_2", Name: "后台任务", Result: "ok", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	queued := out.waitControl(t, "voice.background.task", 2*time.Second)
	if got := queued.Payload["phase"]; got != "queued" {
		t.Fatalf("first background task phase = %v, want queued", got)
	}
	time.Sleep(40 * time.Millisecond)
	if got := len(agent.reportsSnapshot()); got != 0 {
		t.Fatalf("report submitted while user still talking: %d", got)
	}
	// 排队期不得发 report 轮的 turn.started（否则客户端会把正在听的状态切成 thinking）。
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.turn.started" && ev.Payload["kind"] == string(TurnKindBackgroundReport) {
			t.Fatalf("queued report must not emit voice.turn.started before submission")
		}
	}
	if err := rt.Send(MsgInputCancelled{InputID: "in_bg", Reason: "test"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(agent.reportsSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := len(agent.reportsSnapshot()); got != 1 {
		t.Fatalf("report not submitted after input cancelled: %d", got)
	}
}

// 提交失败（会话忙/关闭）不静默：轮次 failed + 事件原因。
func TestBackgroundReportSubmitFailureSurfaces(t *testing.T) {
	rt, agent, _, out, _ := newTestRuntime(t, newFakeASR("x"))
	agent.submitErr = errBoom{}
	out.waitControl(t, "voice.session.ready", time.Second)
	if err := rt.Send(MsgBackgroundReport{
		TurnID: "turn_report_3", TaskID: "task_3", Name: "失败任务", Result: "r", Status: "failed", Error: "boom",
	}); err != nil {
		t.Fatal(err)
	}
	failed := out.waitControl(t, "voice.turn.failed", 2*time.Second)
	if got := failed.Payload["turn_id"]; got != "turn_report_3" {
		t.Fatalf("failed turn_id = %v", got)
	}
	if got := failed.Payload["reason"]; got != "submit_error" {
		t.Fatalf("failed reason = %v, want submit_error", got)
	}
}

// 会话忙（SubmitQueueFull）是瞬态：后台汇报重试提交，不丢结果、不重发 turn.started。
func TestBackgroundReportRetriesWhileSessionBusy(t *testing.T) {
	rt, agent, _, out, _ := newTestRuntime(t, newFakeASR("x"))
	agent.reportResFn = func(call int, _ SubmitBackgroundReportRequest) (SubmitTurnResult, error) {
		if call == 1 {
			return SubmitTurnResult{Status: SubmitQueueFull, Error: "session busy"}, nil
		}
		return SubmitTurnResult{Status: SubmitAccepted, RunID: "run_bg_retry"}, nil
	}
	out.waitControl(t, "voice.session.ready", time.Second)
	if err := rt.Send(MsgBackgroundReport{
		TurnID: "turn_report_retry", TaskID: "task_retry", Name: "后台任务", Result: "ok", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(agent.reportsSnapshot()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := len(agent.reportsSnapshot()); got != 2 {
		t.Fatalf("report submit attempts = %d, want 2 (busy must retry, not drop)", got)
	}
	starts := 0
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.turn.started" {
			starts++
		}
	}
	if starts != 1 {
		t.Fatalf("voice.turn.started emitted %d times during retry, want 1", starts)
	}
	waitSnapshot(t, rt, func(s *SessionSnapshot) bool {
		return len(s.Turns) == 1 && s.Turns[0].AgentRunID == "run_bg_retry"
	}, 2*time.Second)
}

// 会话持久忙 → 重试用尽后失败必须可见：voice.turn.failed + voice.background.task dropped。
func TestBackgroundReportQueueFullExhaustedFailsVisibly(t *testing.T) {
	rt, agent, _, out, _ := newTestRuntime(t, newFakeASR("x"))
	agent.reportResFn = func(_ int, _ SubmitBackgroundReportRequest) (SubmitTurnResult, error) {
		return SubmitTurnResult{Status: SubmitQueueFull, Error: "session busy"}, nil
	}
	out.waitControl(t, "voice.session.ready", time.Second)
	if err := rt.Send(MsgBackgroundReport{
		TurnID: "turn_report_busy", TaskID: "task_busy", Name: "忙任务", Result: "r", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	_ = out.waitControl(t, "voice.turn.failed", 4*time.Second)
	var dropped map[string]any
	for _, ev := range out.eventsSnapshot() {
		if ev.Type == "voice.background.task" && ev.Payload["phase"] == "dropped" {
			dropped = ev.Payload
		}
	}
	if dropped == nil || dropped["task_id"] != "task_busy" || dropped["reason"] != string(SubmitQueueFull) {
		t.Fatalf("missing dropped background.task event: %+v", dropped)
	}
}

// 常开麦 idle（有 input 但没在说话）不阻塞报告：不能把 currentInput 存在当「正在说话」。
func TestBackgroundReportNotBlockedByIdleOpenInput(t *testing.T) {
	rt, agent, _, out, _ := newTestRuntime(t, newFakeASR("x"))
	out.waitControl(t, "voice.session.ready", time.Second)
	sendInput(t, rt, "in_idle") // 麦克风已开但 VAD 还没检测到语音
	time.Sleep(20 * time.Millisecond)
	if err := rt.Send(MsgBackgroundReport{
		TurnID: "turn_report_idle", TaskID: "task_idle", Name: "后台",
		Result: "ok", Status: "completed",
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(agent.reportsSnapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := len(agent.reportsSnapshot()); got != 1 {
		t.Fatalf("report blocked by idle open input: submits=%d", got)
	}
}
