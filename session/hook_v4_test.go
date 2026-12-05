package session

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// TestSessionStartInjectsOnce 会话级 system 注入：只派发一次、同一字符串（前缀缓存稳定）。
func TestSessionStartInjectsOnce(t *testing.T) {
	dir := t.TempDir()
	s, err := NewSession("s1", nil, nil, WithHookCwd(dir))
	if err != nil {
		t.Fatal(err)
	}
	var calls int
	var got events.SessionStartContext
	h := func(_ context.Context, sc events.SessionStartContext) string {
		calls++
		got = sc
		return "SESSION_EXTRA"
	}
	s.dispatchSessionStartOnce(context.Background(), h)
	s.dispatchSessionStartOnce(context.Background(), h)
	if calls != 1 {
		t.Fatalf("SessionStart fired %d times, want 1", calls)
	}
	if got.SessionId != "s1" || got.Cwd != dir || got.Source != "startup" {
		t.Fatalf("SessionStart context = %+v", got)
	}
	if s.systemExtraForRun() != "SESSION_EXTRA" {
		t.Fatalf("systemExtra = %q", s.systemExtraForRun())
	}
}

// TestUserPromptSubmitBlocksInput 拒绝的输入不入队、不落历史。
func TestUserPromptSubmitBlocksInput(t *testing.T) {
	s, err := NewSession("s1", nil, nil, WithHooks(&events.ToolHooks{
		UserPromptSubmit: func(context.Context, events.UserPromptSubmitContext) events.UserPromptSubmitResult {
			return events.UserPromptSubmitResult{Block: true, Reason: "no secrets in prompts"}
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	err = s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: "text", Content: "secret"}))
	if err == nil || !strings.Contains(err.Error(), "no secrets in prompts") {
		t.Fatalf("Ask error = %v", err)
	}
	if s.PendingCount() != 0 {
		t.Fatalf("blocked input queued: pending=%d", s.PendingCount())
	}
	if len(s.History()) != 0 {
		t.Fatalf("blocked input persisted: %+v", s.History())
	}
}

// TestUserPromptSubmitInjectsContext 注入串追加到本轮 user 消息，而不是 system。
func TestUserPromptSubmitInjectsContext(t *testing.T) {
	var gotPrompt string
	s, err := NewSession("s1", nil, nil, WithHooks(&events.ToolHooks{
		UserPromptSubmit: func(_ context.Context, uc events.UserPromptSubmitContext) events.UserPromptSubmitResult {
			gotPrompt = uc.Prompt
			return events.UserPromptSubmitResult{AdditionalContext: "REFERENCE: docs/x.md"}
		},
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Ask(context.Background(), core.NewUserMessage(core.Content{Type: "text", Content: "look at this"})); err != nil {
		t.Fatal(err)
	}
	batch, ok := s.takeBatch(context.Background())
	if !ok || len(batch) != 1 {
		t.Fatalf("batch = %+v ok=%v", batch, ok)
	}
	var text strings.Builder
	for _, c := range batch[0].Content {
		text.WriteString(c.Content)
	}
	if gotPrompt != "look at this" || !strings.Contains(text.String(), "REFERENCE: docs/x.md") {
		t.Fatalf("prompt=%q message=%q", gotPrompt, text.String())
	}
}

// TestFileChangedPanicIsContained 文件变更观测 panic 不能把 watcher/会话打挂。
func TestFileChangedPanicIsContained(t *testing.T) {
	s, err := NewSession("s1", nil, nil, WithHooks(&events.ToolHooks{
		FileChanged: func(context.Context, events.FileChangedContext) { panic("bad hook") },
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.dispatchFileChanged(events.FileChangedContext{Path: "/tmp/x", Event: "change"})
}
