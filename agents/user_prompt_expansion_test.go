package agents

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// TestUserPromptExpansionBlock 命令展开前 block：命令不生效（forceClear 未置位），
// 原因经 CommandResult 回传 —— 这是「用户在输入框敲 /clear 被自动化规则拦下」的可见面。
func TestUserPromptExpansionBlock(t *testing.T) {
	var got events.UserPromptExpansionContext
	var results []*events.CommandResult
	loop := NewAgentLoop()
	ac := &AgentContext{
		RunId: "r1",
		ctx:   context.Background(),
		Handler: func(_ context.Context, e events.Event) {
			if cr, ok := e.(*events.CommandResult); ok {
				results = append(results, cr)
			}
		},
	}
	_, ok := loop.executeCommand(ac, &RunOptions{
		UserPromptExpansion: func(_ context.Context, ec events.UserPromptExpansionContext) events.UserPromptExpansionResult {
			got = ec
			return events.UserPromptExpansionResult{Block: true, Reason: "clear is disabled by policy"}
		},
	}, core.NewCommandMessage("clear", ""))
	if ok {
		t.Fatal("blocked command must not produce an injected message")
	}
	if ac.forceClear {
		t.Fatal("blocked /clear must not take effect")
	}
	if got.CommandName != "clear" || got.CommandSource != "builtin" || got.RunId != "r1" {
		t.Fatalf("hook context = %+v", got)
	}
	if len(results) != 1 || results[0].Name != "clear" || results[0].Error != "clear is disabled by policy" {
		t.Fatalf("CommandResult = %+v", results)
	}
}

// TestUserPromptExpansionAllowRunsCommand 未 block：命令照常生效，且 hook 先于命令执行。
func TestUserPromptExpansionAllowRunsCommand(t *testing.T) {
	var duringClear bool
	var results []*events.CommandResult
	loop := NewAgentLoop()
	ac := &AgentContext{
		RunId: "r1",
		ctx:   context.Background(),
		Handler: func(_ context.Context, e events.Event) {
			if cr, ok := e.(*events.CommandResult); ok {
				results = append(results, cr)
			}
		},
	}
	_, ok := loop.executeCommand(ac, &RunOptions{
		UserPromptExpansion: func(_ context.Context, ec events.UserPromptExpansionContext) events.UserPromptExpansionResult {
			duringClear = ac.forceClear // 必须尚未生效
			return events.UserPromptExpansionResult{}
		},
	}, core.NewCommandMessage("clear", ""))
	if ok {
		t.Fatal("clear never injects a message")
	}
	if duringClear {
		t.Fatal("hook must run before the command takes effect")
	}
	if !ac.forceClear {
		t.Fatal("allowed /clear must take effect")
	}
	if len(results) != 1 || results[0].Error != "" || results[0].Result != "context cleared" {
		t.Fatalf("CommandResult = %+v", results)
	}
}

// TestUserPromptExpansionSource 内置 vs 自定义命令来源。
func TestUserPromptExpansionSource(t *testing.T) {
	cases := map[string]string{
		"compact": "builtin",
		"clear":   "builtin",
		"skills":  "builtin",
		"deploy":  "custom",
	}
	for name, want := range cases {
		if got := commandSource(name); got != want {
			t.Fatalf("commandSource(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestUserPromptExpansionPanicAllows 坏 hook panic 不得阻断命令（fail-open）。
func TestUserPromptExpansionPanicAllows(t *testing.T) {
	loop := NewAgentLoop()
	ac := &AgentContext{RunId: "r1", ctx: context.Background(), Handler: func(context.Context, events.Event) {}}
	loop.executeCommand(ac, &RunOptions{
		UserPromptExpansion: func(context.Context, events.UserPromptExpansionContext) events.UserPromptExpansionResult {
			panic("bad hook")
		},
	}, core.NewCommandMessage("clear", ""))
	if !ac.forceClear {
		t.Fatal("panic must not block the command")
	}
}
