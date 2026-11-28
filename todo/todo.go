// Package todo 会话级待办清单：长时运行的任务状态锚点。
//
// 设计（方案 B：独立于对话上下文）：
//   - todo 挂在 Session 状态上（State.Todo），随快照持久化 —— 崩溃恢复后精确还原；
//     压缩边界只**裁剪已完成条目**（PruneDone），未完成项原样保留，模型无需读工具；
//   - 工具实例无状态：每次执行从 context 动态获取会话 Store（WithStore 注入，
//     AgentLoop 在工具轮注入 ac.Todo），因此 todo 工具可跨 Session 共享注册；
//   - 依赖（blocked_by）为信息性提示：模型声明依赖关系，列表展示阻塞状态，
//     不做执行级强制（不限制模型灵活性）。
package todo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/seven7628/hai-harness/tools"
	"strings"
	"sync"
)

// storeCtxKey context 值键（独立于 events.ToolContext，避免包依赖环）。
type storeCtxKey struct{}

// WithStore 将会话待办 Store 注入工具执行 context（AgentLoop 工具轮调用）。
func WithStore(ctx context.Context, s *Store) context.Context {
	return context.WithValue(ctx, storeCtxKey{}, s)
}

// StoreFrom 取出会话待办 Store；未注入（无会话场景）返回 nil。
func StoreFrom(ctx context.Context) *Store {
	s, _ := ctx.Value(storeCtxKey{}).(*Store)
	return s
}

// Item 一条待办。
type Item struct {
	Id        string   `json:"id"`                   // 简短 id（t1/t2/...）
	Title     string   `json:"title"`                // 内容
	Done      bool     `json:"done"`                 // 是否完成
	BlockedBy []string `json:"blocked_by,omitempty"` // 依赖的 todo id
}

// Store 会话级待办列表（并发安全）。
type Store struct {
	mu    sync.Mutex
	items []Item
	next  int
}

func New() *Store { return &Store{next: 1} }

// Restore 从持久化快照恢复（NewSession 时调用）。
func (s *Store) Restore(items []Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = append([]Item{}, items...)
	s.next = 1
	for _, it := range s.items {
		if n := idNum(it.Id); n >= s.next {
			s.next = n + 1
		}
	}
}

// Clear 清空全部待办（兼容路径用：只有 Session 显式开启 TodoResetOnCompact 时才在
// 压缩边界清空，并把压缩前的清单快照以 system-reminder 注入上下文——见
// agents/prompt/reminder.go CompactTodoReminder。默认语义是 PruneDone：只裁掉
// 已完成项，未完成项跨压缩保留）。
func (s *Store) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items = nil
	s.next = 1
}

// Items 返回全部待办的副本（持久化快照用）。
func (s *Store) Items() []Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Item{}, s.items...)
}

// PruneDone 移除已完成的待办，返回被移除的条目（按原顺序；无已完成项时返回 nil）。
//
// 压缩边界调用（agent_loop.maybeCompact）：todo 是会话级独立状态、压缩不清空它
// （S1-F），但 **done 条目在压缩后没有任何信息量**——它们已经被摘要覆盖，留在
// 清单里只会随会话线性上涨（实测一条长会话压到 60+ 条，UI 面板与注入的
// [TodoSnapshot] 都从"当前计划"退化成一整份档案）。未完成条目是压缩后继续推进的
// 锚点，一律保留。
//
// id 不复用、不重排：blocked_by 与历史事件都按 id 引用，重排会让旧引用漂移。
// 依赖里指向被删条目的 id 一并摘掉——那些依赖已经完成，保留会让未完成项永远显示
// 成阻塞，且下一次 todo_update 会因"blocked_by 不存在"被拒。
func (s *Store) PruneDone() []Item {
	s.mu.Lock()
	defer s.mu.Unlock()

	gone := make(map[string]bool, len(s.items))
	removed := make([]Item, 0, len(s.items))
	kept := make([]Item, 0, len(s.items))
	for _, it := range s.items {
		if it.Done {
			removed = append(removed, it)
			gone[it.Id] = true
			continue
		}
		kept = append(kept, it)
	}
	if len(removed) == 0 {
		return nil
	}
	for i := range kept {
		if len(kept[i].BlockedBy) == 0 {
			continue
		}
		deps := make([]string, 0, len(kept[i].BlockedBy))
		for _, id := range kept[i].BlockedBy {
			if !gone[id] {
				deps = append(deps, id)
			}
		}
		kept[i].BlockedBy = nil
		if len(deps) > 0 {
			kept[i].BlockedBy = deps
		}
	}
	s.items = kept
	return removed
}

// Add 添加待办；blockedBy 引用不存在的 id 时报错（模型可见可修正）。
func (s *Store) Add(title string, blockedBy []string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(title) == "" {
		return "", errors.New("todo: title is required")
	}
	if err := s.checkDepsLocked(blockedBy); err != nil {
		return "", err
	}
	id := fmt.Sprintf("t%d", s.next)
	s.next++
	s.items = append(s.items, Item{Id: id, Title: title, BlockedBy: append([]string{}, blockedBy...)})
	return id, nil
}

// Update 更新待办（title/done/blockedBy 传 nil 表示不变）。
func (s *Store) Update(id string, title *string, done *bool, blockedBy *[]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].Id != id {
			continue
		}
		if blockedBy != nil {
			if err := s.checkDepsLocked(*blockedBy); err != nil {
				return err
			}
			s.items[i].BlockedBy = append([]string{}, *blockedBy...)
		}
		if title != nil {
			if strings.TrimSpace(*title) == "" {
				return errors.New("todo: title cannot be empty")
			}
			s.items[i].Title = *title
		}
		if done != nil {
			s.items[i].Done = *done
		}
		return nil
	}
	var ids []string
	for _, it := range s.items {
		ids = append(ids, it.Id)
	}
	if len(ids) == 0 {
		return fmt.Errorf("todo: id %q not found (the todo list is empty; use todo_add first)", id)
	}
	return fmt.Errorf("todo: id %q not found (current ids: %s)", id, strings.Join(ids, ", "))
}

// checkDepsLocked 校验依赖 id 均存在（持锁调用）。
func (s *Store) checkDepsLocked(ids []string) error {
	known := map[string]bool{}
	for _, it := range s.items {
		known[it.Id] = true
	}
	for _, id := range ids {
		if !known[id] {
			return fmt.Errorf("todo: blocked_by %q does not exist", id)
		}
	}
	return nil
}

// List 渲染待办清单（模型可读）：open/done 计数 + 依赖阻塞标记。
func (s *Store) List() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	open, done := 0, 0
	for _, it := range s.items {
		if it.Done {
			done++
		} else {
			open++
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[todo: %d open, %d done]\n", open, done)
	for _, it := range s.items {
		mark := "[ ]"
		if it.Done {
			mark = "[x]"
		}
		fmt.Fprintf(&b, "- %s %s %s", it.Id, mark, it.Title)
		if len(it.BlockedBy) > 0 {
			fmt.Fprintf(&b, " (blocked by %s)", strings.Join(it.BlockedBy, ", "))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// idNum 提取 id 中的数字部分（t1→1, t10→10, item-3→3）：restore 后续号不冲突。
func idNum(id string) int {
	n := 0
	for _, c := range id {
		if c >= '0' && c <= '9' {
			n = n*10 + int(c-'0')
		}
	}
	return n
}

// ---------- 工具（无状态实例：Store 从 ToolContext 动态获取） ----------

type todoTool struct {
	tools.BaseTool
	args  func(string) (any, error) // 参数解码
	build func(s *Store, a any) (string, error)
}

func (t *todoTool) ValidParams(_ context.Context, _, arguments string) error {
	_, err := t.args(arguments)
	if err != nil {
		return fmt.Errorf("%s: %w", t.Name_, err)
	}
	return nil
}

func (t *todoTool) Call(ctx context.Context, _, arguments string) (string, error) {
	a, err := t.args(arguments)
	if err != nil {
		return "", err
	}
	store := StoreFrom(ctx)
	if store == nil {
		return "", fmt.Errorf("%s: no session todo store (todo is session-scoped; inject via the Session run)", t.Name_)
	}
	return t.build(store, a)
}

// Tools 返回待办工具集（todo_add / todo_update），注册进引擎后生效。
// todo 刻意不设读工具：变更工具每次返回完整清单；压缩边界引擎把裁剪后的清单
// （只留未完成项）注入交接提醒的 [TodoSnapshot]（agent_loop.maybeCompact）——
// 模型任何时刻无需 todo_list。
func Tools() []tools.Tool {
	return []tools.Tool{
		&todoTool{
			BaseTool: tools.BaseTool{
				Name_:        "todo_add",
				Description_: "Add a todo item; returns the full updated list (with the new item id and progress stats). blocked_by optional: declare dependency on other todo ids (informational; affects list display).",
				Params_: tools.Obj(map[string]any{
					"title":      tools.Str("Todo content"),
					"blocked_by": tools.ArrayStr("Dependent todo ids (optional)"),
				}, "title"),
				CanParallel_: false,
				ReadOnly_:    true, // 会话状态非外部副作用：规划模式也要记 TODO
			},
			args: func(arguments string) (any, error) {
				var a struct {
					Title     string   `json:"title"`
					BlockedBy []string `json:"blocked_by"`
				}
				return a, json.Unmarshal([]byte(arguments), &a)
			},
			build: func(s *Store, av any) (string, error) {
				a := av.(struct {
					Title     string   `json:"title"`
					BlockedBy []string `json:"blocked_by"`
				})
				if _, err := s.Add(a.Title, a.BlockedBy); err != nil {
					return "", err
				}
				return s.List(), nil // 返回完整清单：变更后进度立即可见（对齐 CC TodoWrite）
			},
		},
		&todoTool{
			BaseTool: tools.BaseTool{
				Name_:        "todo_update",
				Description_: "Update a todo (locate by id): change title / mark done or reopen (done) / adjust dependencies. Only send the fields to change. Returns the full updated list (with progress stats). Todo lists are per-run: a subagent has its own list and does not inherit parent IDs — call todo_add first in a subagent, and never guess t1/t2 from the parent.",
				Params_: tools.Obj(map[string]any{
					"id":         tools.Str("Todo id (e.g. t1)"),
					"title":      tools.Str("New title (optional)"),
					"done":       tools.Map{"type": "boolean", "description": "true = mark done, false = reopen (optional)"},
					"blocked_by": tools.ArrayStr("New dependency list (optional)"),
				}, "id"),
				CanParallel_: false,
				ReadOnly_:    true, // 会话状态非外部副作用：规划模式也要记 TODO
			},
			args: func(arguments string) (any, error) {
				var a struct {
					Id        string    `json:"id"`
					Title     *string   `json:"title"`
					Done      *bool     `json:"done"`
					BlockedBy *[]string `json:"blocked_by"`
				}
				return a, json.Unmarshal([]byte(arguments), &a)
			},
			build: func(s *Store, av any) (string, error) {
				a := av.(struct {
					Id        string    `json:"id"`
					Title     *string   `json:"title"`
					Done      *bool     `json:"done"`
					BlockedBy *[]string `json:"blocked_by"`
				})
				if err := s.Update(a.Id, a.Title, a.Done, a.BlockedBy); err != nil {
					return "", err
				}
				return s.List(), nil // 返回完整清单：变更后进度立即可见（对齐 CC TodoWrite）
			},
		},
	}
}
