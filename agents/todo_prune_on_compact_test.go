package agents

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/todo"
)

// compactPruneFixture 造一份"完成 + 未完成混排"的会话清单，返回 store 与两个 id：
// doneID（已完成）、openID（未完成，依赖 doneID）。
func compactPruneFixture(t *testing.T) (st *todo.Store, doneID, openID string) {
	t.Helper()
	st = todo.New()
	id, err := st.Add("已完成 A", nil)
	if err != nil {
		t.Fatal(err)
	}
	v := true
	if err := st.Update(id, nil, &v, nil); err != nil {
		t.Fatal(err)
	}
	openID, err = st.Add("待办 B", []string{id})
	if err != nil {
		t.Fatal(err)
	}
	// 再一条已完成，确保裁剪不是"最后一条恰好没删"的假绿。
	id2, err := st.Add("已完成 C", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Update(id2, nil, &v, nil); err != nil {
		t.Fatal(err)
	}
	return st, id, openID
}

// stopAfterOneRound 返回一个"一轮就正常结束"的 mock provider。
func stopAfterOneRound() *mockProvider {
	return &mockProvider{rounds: []func(handler func(e provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "ok"})
		},
	}}
}

// runCompactWithTodo 跑一次会触发压缩的运行（预算 100 token），返回上下文与事件流。
func runCompactWithTodo(t *testing.T, loop *AgentLoop, st *todo.Store) (*AgentContext, []events.Event) {
	t.Helper()
	handler, list := collectEvents()
	ac := loop.RunStream(
		context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		handler,
		&RunOptions{Todo: st},
	)
	return ac, *list
}

// 压缩边界只删已完成待办：未完成项（含被裁掉的依赖）保留，事件里的快照同步变短。
//
// 用户口径（2026-11）：长会话反复压缩时 TODO 只增不减，UI 面板与注入的
// [TodoSnapshot] 都从"当前计划"变成"一整份档案"（实测 60+ 条）。done 条目已被
// 摘要覆盖，压缩后没有信息量，应当移除。
func TestCompactPrunesDoneTodos(t *testing.T) {
	st, doneID, openID := compactPruneFixture(t)

	loop := NewAgentLoop(
		WithProvider(stopAfterOneRound()),
		WithCompressor(&countingCompressor{}),
		WithContextWindow(125), // 预算 = 125 × 0.8 = 100 → 首轮即压缩
	)
	ac, list := runCompactWithTodo(t, loop, st)

	items := st.Items()
	if len(items) != 1 || items[0].Id != openID {
		t.Fatalf("压缩后清单 = %+v, want 只剩 %s", items, openID)
	}
	if len(items[0].BlockedBy) != 0 {
		t.Fatalf("已完成依赖 %s 应从 blocked_by 摘掉：%+v", doneID, items[0])
	}

	var ce *events.CompressEnd
	for _, e := range list {
		if x, ok := e.(*events.CompressEnd); ok {
			ce = x
		}
	}
	if ce == nil {
		t.Fatal("没有 compress_end 事件")
	}
	if len(ce.Todos) != 1 || ce.Todos[0].Id != openID {
		t.Fatalf("compress_end.Todos = %+v, want 只剩 %s（宿主面板据此刷新）", ce.Todos, openID)
	}

	// 交接提醒里的 [TodoSnapshot] 是压缩后模型看到的权威清单：不能含已完成项，
	// 否则模型会继续围着旧条目打转、清单也白裁。
	snap := todoSnapshotMessage(t, ac)
	if strings.Contains(snap, "已完成 A") || strings.Contains(snap, "已完成 C") {
		t.Fatalf("交接提醒仍含已完成条目：\n%s", snap)
	}
	if !strings.Contains(snap, "待办 B") {
		t.Fatalf("交接提醒丢了未完成条目：\n%s", snap)
	}
}

// neverCompact 永不触发压缩（对照臂：普通轮次不动清单）。
type neverCompact struct{}

func (neverCompact) ShouldCompact(context.Context, CompressStats) bool { return false }

func (neverCompact) Compact(_ context.Context, m []core.Message) (CompressResult, error) {
	return CompressResult{Messages: m}, nil
}

// 裁剪与压缩是同一件事的两面：没有压缩就没有裁剪（普通轮次不动清单）。
func TestNoCompactKeepsDoneTodos(t *testing.T) {
	st, doneID, _ := compactPruneFixture(t)

	loop := NewAgentLoop(
		WithProvider(stopAfterOneRound()),
		WithCompressor(neverCompact{}),
	)
	runCompactWithTodo(t, loop, st)

	items := st.Items()
	if len(items) != 3 {
		t.Fatalf("未压缩时清单不该被裁：%+v", items)
	}
	found := false
	for _, it := range items {
		if it.Id == doneID && it.Done {
			found = true
		}
	}
	if !found {
		t.Fatalf("已完成条目 %s 不应消失：%+v", doneID, items)
	}
}

// 兼容路径不变：TodoResetOnCompact=true 仍然整份清空 + 注入 CompactTodoReminder
// （老产品依赖"压缩即清空"，不能因为默认语义改成裁剪而被改掉）。
func TestCompactTodoResetStillClearsAll(t *testing.T) {
	st, _, _ := compactPruneFixture(t)

	loop := NewAgentLoop(
		WithProvider(stopAfterOneRound()),
		WithCompressor(&countingCompressor{}),
		WithContextWindow(125),
		WithTodoResetOnCompact(true),
	)
	ac, _ := runCompactWithTodo(t, loop, st)

	if items := st.Items(); len(items) != 0 {
		t.Fatalf("兼容路径应清空清单：%+v", items)
	}
	joined := messagesText(ac)
	if !strings.Contains(joined, "Session todos were cleared on compaction") {
		t.Fatalf("兼容路径应注入 CompactTodoReminder：\n%s", joined)
	}
}

// todoSnapshotMessage 取压缩后交接提醒里 [TodoSnapshot] 所在的那条消息。
func todoSnapshotMessage(t *testing.T, ac *AgentContext) string {
	t.Helper()
	for _, m := range ac.Messages {
		if txt := messageText(m); strings.Contains(txt, "[TodoSnapshot]") {
			return txt
		}
	}
	t.Fatalf("压缩后上下文里没有 [TodoSnapshot]：\n%s", messagesText(ac))
	return ""
}

// messagesText 拼出压缩后全部消息的文本（失败信息用）。
func messagesText(ac *AgentContext) string {
	var b strings.Builder
	for _, m := range ac.Messages {
		b.WriteString(messageText(m))
		b.WriteString("\n---\n")
	}
	return b.String()
}
