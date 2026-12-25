package session

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/agents"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// 语音汇报轮：task_result 输入显式携带 TurnID → Run 的 AgentStart.TurnId 必须透出，
// 语音 actor 才能把这次 run 绑回 background_report 轮（A：前后台拆分）。
func TestRunCarriesTurnIDFromTaskResultInput(t *testing.T) {
	loop := agents.NewAgentLoop(agents.WithProvider(p0StopProvider{}), agents.WithModel("m1"))
	var mu sync.Mutex
	var delivered *events.TaskResultDelivered
	s, err := NewSession("s-voice-report", loop, nil, WithEventHandler(func(_ context.Context, e events.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev, ok := e.(*events.TaskResultDelivered); ok {
			delivered = ev
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })

	if err := s.PushVoiceReport("task-1", "查天气", "晴，25 度", "completed", core.Usage{}, nil, "turn_report_1"); err != nil {
		t.Fatalf("PushVoiceReport: %v", err)
	}
	if s.PendingCount() != 1 {
		t.Fatalf("PendingCount = %d, want 1", s.PendingCount())
	}
	var started *events.AgentStart
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Run(ctx, func(_ context.Context, e events.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev, ok := e.(*events.AgentStart); ok && ev.ParentRunId == "" {
			started = ev
		}
	}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if started == nil || started.TurnId != "turn_report_1" {
		t.Fatalf("AgentStart.TurnId = %+v, want turn_report_1", started)
	}
	if delivered == nil || delivered.Result != "晴，25 度" || delivered.Status != "completed" || delivered.TaskId != "task-1" {
		t.Fatalf("TaskResultDelivered = %+v", delivered)
	}
}

// 语音汇报轮投给模型的 task_result 正文有上限（4000 rune），事件里的 Result 保留全文。
func TestPushVoiceReportTruncatesModelMessageOnly(t *testing.T) {
	var mu sync.Mutex
	var delivered *events.TaskResultDelivered
	s, err := NewSession("s-voice-report-trunc", nil, nil, WithEventHandler(func(_ context.Context, e events.Event) {
		mu.Lock()
		defer mu.Unlock()
		if ev, ok := e.(*events.TaskResultDelivered); ok {
			delivered = ev
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })

	full := strings.Repeat("结", maxVoiceReportMessageRunes+500)
	if err := s.PushVoiceReport("task-long", "长任务", full, "completed", core.Usage{}, nil, "turn_report_long"); err != nil {
		t.Fatalf("PushVoiceReport: %v", err)
	}
	mu.Lock()
	if delivered == nil || delivered.Result != full {
		t.Fatalf("TaskResultDelivered must keep full result (len=%d, got len=%d)", len(full), len(delivered.Result))
	}
	mu.Unlock()

	entries, ok := s.takeBatchEntries(context.Background())
	if !ok || len(entries) != 1 {
		t.Fatalf("takeBatchEntries = %v ok=%v", entries, ok)
	}
	if entries[0].meta.TurnID != "turn_report_long" || entries[0].meta.Source != "voice_background" {
		t.Fatalf("entry meta = %+v", entries[0].meta)
	}
	var text strings.Builder
	for _, c := range entries[0].msg.Content {
		text.WriteString(c.Content)
	}
	body := text.String()
	if !strings.Contains(body, "后台任务结果已截断") {
		t.Fatalf("model message missing truncation notice: %q", body[:min(len(body), 200)])
	}
	if strings.Contains(body, full) {
		t.Fatalf("model message must not contain the full 4500-rune result")
	}
}

// promoted 工具任务：会话装配了拦截钩子 → 走语音汇报（不落默认 PushTaskResultUsage）。
func TestToolTaskResultInterceptTakesOverDelivery(t *testing.T) {
	var mu sync.Mutex
	var got struct {
		taskID, name, status, result string
		calls                        int
	}
	s, err := NewSession("s-voice-intercept", nil, nil, WithTaskResultIntercept(
		func(taskID, name, result, status string, _ core.Usage, _ error) bool {
			mu.Lock()
			defer mu.Unlock()
			got.calls++
			got.taskID, got.name, got.result, got.status = taskID, name, result, status
			return true
		}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	s.toolTaskSink("tooltask-a", core.ToolResult{Result: "done"}, false)
	mu.Lock()
	defer mu.Unlock()
	if got.calls != 1 || got.taskID != "tooltask-a" || got.status != "completed" || got.result != "done" {
		t.Fatalf("intercept got = %+v", got)
	}
	if s.PendingCount() != 0 {
		t.Fatalf("PendingCount = %d, want 0 (intercept took over)", s.PendingCount())
	}
}
