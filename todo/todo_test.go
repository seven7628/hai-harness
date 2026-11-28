package todo

import (
	"strings"
	"testing"
)

// addTodo 加一条并返回 id（测试辅助）。
func addTodo(t *testing.T, s *Store, title string, blockedBy ...string) string {
	t.Helper()
	id, err := s.Add(title, blockedBy)
	if err != nil {
		t.Fatalf("Add(%q): %v", title, err)
	}
	return id
}

// markDone 把一条标记为完成（测试辅助）。
func markDone(t *testing.T, s *Store, id string) {
	t.Helper()
	v := true
	if err := s.Update(id, nil, &v, nil); err != nil {
		t.Fatalf("Update(%q, done): %v", id, err)
	}
}

// PruneDone 只移除已完成项：未完成项原样保留，顺序不变，done 计数归零。
func TestPruneDoneRemovesOnlyCompleted(t *testing.T) {
	s := New()
	a := addTodo(t, s, "已完成 A")
	markDone(t, s, a)
	b := addTodo(t, s, "待办 B")
	c := addTodo(t, s, "已完成 C")
	markDone(t, s, c)

	removed := s.PruneDone()
	if len(removed) != 2 || removed[0].Id != a || removed[1].Id != c {
		t.Fatalf("removed = %+v, want [%s %s]", removed, a, c)
	}
	items := s.Items()
	if len(items) != 1 || items[0].Id != b || items[0].Title != "待办 B" {
		t.Fatalf("items = %+v, want 只剩 %s", items, b)
	}
	if got := s.List(); got != "[todo: 1 open, 0 done]\n- "+b+" [ ] 待办 B\n" {
		t.Fatalf("List() = %q", got)
	}
}

// 依赖指向被裁掉的条目时一并摘掉：那些依赖已经完成，保留会让未完成项永远显示成
// 阻塞，且下一次 todo_update 会因"blocked_by 不存在"被拒。
func TestPruneDoneStripsSatisfiedDependencies(t *testing.T) {
	s := New()
	a := addTodo(t, s, "已完成 A")
	markDone(t, s, a)
	b := addTodo(t, s, "待办 B", a)
	keep := addTodo(t, s, "待办 C")
	c := addTodo(t, s, "待办 D", keep, a) // 一条保留依赖 + 一条已完成依赖

	s.PruneDone()

	items := s.Items()
	if len(items) != 3 {
		t.Fatalf("items = %+v", items)
	}
	if len(items[0].BlockedBy) != 0 {
		t.Fatalf("%s 的依赖应清空：%+v", b, items[0])
	}
	if len(items[2].BlockedBy) != 1 || items[2].BlockedBy[0] != keep {
		t.Fatalf("%s 应只剩保留依赖 %s：%+v", c, keep, items[2])
	}
	// 摘干净之后 Update 不再因"依赖不存在"被拒（旧依赖仍留在列表里就会）。
	if err := s.Update(items[0].Id, nil, nil, nil); err != nil {
		t.Fatalf("prune 后 Update 失败：%v", err)
	}
}

// id 不复用、不重排：blocked_by 与历史事件都按 id 引用。
func TestPruneDoneKeepsIDs(t *testing.T) {
	s := New()
	a := addTodo(t, s, "A")
	markDone(t, s, a)
	addTodo(t, s, "B")

	s.PruneDone()

	if got := addTodo(t, s, "C"); got != "t3" {
		t.Fatalf("prune 后新 id = %q, want t3（不复用已删的 t1）", got)
	}
}

// 没有已完成项时不动数据、返回 nil（调用点据此不产生任何"变化"语义）。
func TestPruneDoneNoopWhenNothingDone(t *testing.T) {
	s := New()
	addTodo(t, s, "A")
	addTodo(t, s, "B")

	if removed := s.PruneDone(); removed != nil {
		t.Fatalf("removed = %+v, want nil", removed)
	}
	if items := s.Items(); len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}

	empty := New()
	if removed := empty.PruneDone(); removed != nil {
		t.Fatalf("空清单 removed = %+v, want nil", removed)
	}
}

// TestUpdateMissingIDListsCurrentIDs 回归：错误只写 id not found，模型拿不到有效 id，
// 在子 agent（独立 store）里会反复猜 t1..t5。错误必须列当前 id。
func TestUpdateMissingIDListsCurrentIDs(t *testing.T) {
	s := New()
	a := addTodo(t, s, "A")
	if err := s.Update("t99", nil, nil, nil); err == nil {
		t.Fatal("不存在的 id 应报错")
	} else if !strings.Contains(err.Error(), a) {
		t.Fatalf("错误应列出当前 id %q: %v", a, err)
	}
	empty := New()
	if err := empty.Update("t1", nil, nil, nil); err == nil {
		t.Fatal("空列表应报错")
	} else if !strings.Contains(err.Error(), "todo_add") {
		t.Fatalf("空列表错误应提示先用 todo_add: %v", err)
	}
}
