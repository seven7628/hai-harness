package session

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// TestTaskResultByIDReadsPersistedHistory 钉住 promoted 工具任务的「完成后仍可查」：
// 终态与结果来自会话 history 里的 task_result 消息（落盘后进程重启仍能恢复）。
func TestTaskResultByIDReadsPersistedHistory(t *testing.T) {
	msg := core.NewTaskResultMessageWithStatus("tooltask-a1b2c3d4", "bash", "ok\nline2", "completed", nil)
	s := &Session{history: []core.Message{msg}}

	got, ok := s.taskResultByID("tooltask-a1b2c3d4")
	if !ok {
		t.Fatal("应能从持久化 history 恢复 task_result")
	}
	if got.Status != "completed" || got.Name != "bash" {
		t.Fatalf("status/name 解析错误: %+v", got)
	}
	if got.Result != "ok\nline2" {
		t.Fatalf("result = %q, want %q", got.Result, "ok\nline2")
	}
	if strings.Contains(got.Result, "——") {
		t.Fatalf("result 不应包含尾部行为提示: %q", got.Result)
	}
}

func TestTaskResultByIDFailedCarriesError(t *testing.T) {
	msg := core.NewTaskResultMessageWithStatus("tooltask-deadbeef", "bash", "", "failed", errTestBoom)
	s := &Session{history: []core.Message{msg}}

	got, ok := s.taskResultByID("tooltask-deadbeef")
	if !ok {
		t.Fatal("failed task_result 也应能查")
	}
	if got.Status != "failed" || got.Error == "" || got.Result == "" {
		t.Fatalf("failed 结果应带 error/result: %+v", got)
	}
}

type errTestBoomT struct{}

func (errTestBoomT) Error() string { return "boom" }

var errTestBoom = errTestBoomT{}

func TestTaskResultByIDUnknownNotFound(t *testing.T) {
	s := &Session{history: []core.Message{core.NewTaskResultMessageWithStatus("tooltask-other", "bash", "x", "completed", nil)}}
	if _, ok := s.taskResultByID("tooltask-missing"); ok {
		t.Fatal("不存在的 id 不应命中")
	}
}

// TestRegistryToolTaskResultWiredToSessionHistory 验证装配：TaskOutput 通过 Registry
// 查询时，拿到的就是 Session 里已持久化的 task_result 历史（不是另一份内存表）。
func TestRegistryToolTaskResultWiredToSessionHistory(t *testing.T) {
	s, err := NewSession("s-task-result-wiring", nil, stubStore{})
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if err := s.PushTaskResult("tooltask-wired", "bash", "wired output", nil); err != nil {
		t.Fatalf("PushTaskResult: %v", err)
	}
	got, ok := s.Registry().ToolTaskResultByID("tooltask-wired")
	if !ok {
		t.Fatal("Registry 未接到 Session 的持久化 task_result")
	}
	if got.Status != "completed" || got.Result != "wired output" {
		t.Fatalf("unexpected result: %+v", got)
	}
}
