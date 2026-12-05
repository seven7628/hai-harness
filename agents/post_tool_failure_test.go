package agents

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

type failTool struct{}

func (failTool) Name() string                                      { return "fail" }
func (failTool) Description() string                               { return "always fails" }
func (failTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (failTool) CanParallel() bool                                 { return false }
func (failTool) ValidParams(context.Context, string, string) error { return nil }
func (failTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (failTool) Call(context.Context, string, string) (string, error) {
	return "", errors.New("boom")
}
func (failTool) AfterCall(context.Context, core.ToolCall) {}

func toolCallThenStop(tool string) *mockProvider {
	return &mockProvider{rounds: []func(func(provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			_ = handler(provider.LLMStartEvent{})
			return handler(provider.LLMEndEvent{
				FinishReason: core.FinishReasonToolCall,
				ToolCalls:    []core.ToolCall{{Id: "c1", Index: 0, Name: tool, Arguments: `{}`}},
			})
		},
		func(handler func(e provider.StreamEvent) error) error {
			_ = handler(provider.LLMStartEvent{})
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
		},
	}}
}

// TestPostToolUseFailureSplitsFromPostToolUse v3：工具失败走 PostToolUseFailure，
// 成功走 PostToolUse；失败注入要进入模型看到的工具结果。
func TestPostToolUseFailureSplitsFromPostToolUse(t *testing.T) {
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), failTool{})
	loop := NewAgentLoop(WithProvider(toolCallThenStop("fail")), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))

	var post, failure int
	var failureRes events.PostToolUseResult
	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{
			PostToolUse: func(context.Context, events.PostToolUseContext) events.PostToolUseResult {
				post++
				return events.PostToolUseResult{}
			},
			PostToolUseFailure: func(_ context.Context, pc events.PostToolUseContext) events.PostToolUseResult {
				failure++
				if !pc.IsError {
					t.Errorf("failure hook got IsError=false")
				}
				failureRes = events.PostToolUseResult{AdditionalContext: "check the input"}
				return failureRes
			},
		},
	)
	if post != 0 || failure != 1 {
		t.Fatalf("post=%d failure=%d, want 0/1", post, failure)
	}
	found := false
	for _, m := range ac.Messages {
		if m.Role != core.Tool {
			continue
		}
		for _, c := range m.Content {
			if strings.Contains(c.Content, "boom") && strings.Contains(c.Content, "check the input") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("failure context missing from tool result: %+v", ac.Messages)
	}
}

// TestPostToolUseStillRunsOnSuccess 成功路径不受分流影响。
func TestPostToolUseStillRunsOnSuccess(t *testing.T) {
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), echoTool{})
	loop := NewAgentLoop(WithProvider(toolCallThenStop("echo")), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))

	var post, failure int
	loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{
			PostToolUse: func(context.Context, events.PostToolUseContext) events.PostToolUseResult {
				post++
				return events.PostToolUseResult{}
			},
			PostToolUseFailure: func(context.Context, events.PostToolUseContext) events.PostToolUseResult {
				failure++
				return events.PostToolUseResult{}
			},
		},
	)
	if post != 1 || failure != 0 {
		t.Fatalf("post=%d failure=%d, want 1/0", post, failure)
	}
}
