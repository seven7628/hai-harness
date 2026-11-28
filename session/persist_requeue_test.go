package session

// persist_requeue_test.go —— 「会话里点过中断就再也发不出去 / Ask HAI 点了没反应」的根因回归。
//
// 现场（2026-11-27 用户的机器）：产物页的 wake 落进了项目会话的历史（用户消息可见），
// 但同一会话再也没有 user_inputs_consumed / agent_start —— run loop 在此之前就卡死了。
// 之后每次 Ask 都只是往 inbox 里塞，塞满 64 条后 Ask 返回 ErrQueueFull，daemon 的
// wake.deliver 也随之失败 —— 界面表现就是「点了没反应」。
//
// 卡死点：persist() 先把 inbox **破坏性**抽干（drainInputs）写进 State.Pending，再把 pending
// **阻塞式**塞回同一个 channel。抽干与回塞之间是开着的：运行中/收尾时新的输入照常入队，
// 回塞就可能塞不下；而这时没有任何人在消费（run loop 正等着下一次唤醒）——回塞永久阻塞，
// 它持有的是 Run 的那条 goroutine，于是下一次唤醒永远等不到消费。

import (
	"context"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// raceStore 在 SaveState（persist 抽干之后、回塞之前的那一步）往 inbox 里补两条输入，
// 模拟"运行中用户又点了两次"。这只复现时序，不依赖并发调度，因此是确定性的。
type raceStore struct {
	stubStore
	onSave func()
}

func (r *raceStore) SaveState(context.Context, string, *State) error {
	if r.onSave != nil {
		r.onSave()
	}
	return nil
}

// inbox 容量被压到 2：抽干 → 补两条 → 回塞两条就再也塞不下。
// 修复前 persist 永久阻塞（测试用超时判定）；修复后它不抽干，也就不存在回塞。
func TestPersistDoesNotBlockWhenInboxRefillsDuringSave(t *testing.T) {
	store := &raceStore{}
	s, err := NewSession("s-persist-requeue", nil, store)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	s.inbox = make(chan core.Message, 2) // 小容量：让"回塞"必然塞不下
	for i := 0; i < 2; i++ {
		if err := s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "queued"})); err != nil {
			t.Fatalf("Ask: %v", err)
		}
	}
	store.onSave = func() {
		// 此刻 inbox 已被抽干，这两条会占掉回塞的位置。
		for i := 0; i < 2; i++ {
			select {
			case s.inbox <- core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "concurrent"}):
			default:
			}
		}
	}

	done := make(chan error, 1)
	go func() { done <- s.persist(context.Background(), s.messages) }()
	select {
	case <-done:
		// 正常返回（无论有没有记录 persistErr）
	case <-time.After(2 * time.Second):
		t.Fatal("persist 在回塞 pending 时永久阻塞 —— run loop 就此卡死，后续 wake 全部无人消费")
	}
}

// 取消也一样：ctx 被取消时 pending 不能从队列里消失（消息不能丢）。
// 修复前：drainInputs 已经把消息抽走，回塞时 ctx.Done 与 send 同时就绪 → 可能直接丢。
func TestPersistKeepsPendingWhenContextCanceled(t *testing.T) {
	okStore := stubStore{}
	s, err := NewSession("s-persist-cancel", nil, okStore)
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: "queued"})); err != nil {
			t.Fatalf("Ask: %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = s.persist(ctx, s.messages)
	if got := s.PendingCount(); got != 3 {
		t.Fatalf("取消的 persist 弄丢了待消费输入: pending=%d, want 3", got)
	}
}
