package session

import (
	"errors"
	"testing"

	"github.com/seven7628/hai-harness/subagent"
	"github.com/seven7628/hai-harness/tools"
)

// InterruptTask 的 tooltask-* 路由：批控制器没有这个任务时，兜底查工具层登记的
// 常驻进程停止入口（bash run_in_background 起完进程就返回，不在批控制器里）。
// 命中 → 调用 kill；未知 taskId 仍报 ErrTaskNotFound（不静默成功）。
func TestInterruptTaskProcessFallback(t *testing.T) {
	s, err := NewSession("s-proc-int", nil, nil)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	killed := 0
	un := tools.RegisterProcessTask("tooltask-proc-test", func() { killed++ })
	defer un()

	if err := s.InterruptTask("tooltask-proc-test"); err != nil {
		t.Fatalf("进程任务应被中断路由命中: %v", err)
	}
	if killed != 1 {
		t.Fatalf("kill 回调调用次数 = %d, want 1", killed)
	}
	if err := s.InterruptTask("tooltask-nope"); !errors.Is(err, subagent.ErrTaskNotFound) {
		t.Fatalf("未知 taskId 应 ErrTaskNotFound, got %v", err)
	}
}
