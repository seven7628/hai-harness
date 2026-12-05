package agents

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

// TestPreToolUseAdditionalContextInjected PreToolUse 的 additionalContext 要追加到
// 该调用的工具结果（模型下一轮可见），而不是被丢弃。
func TestPreToolUseAdditionalContextInjected(t *testing.T) {
	p := &mockProvider{rounds: []func(func(provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			_ = handler(provider.LLMStartEvent{})
			return handler(provider.LLMEndEvent{
				FinishReason: core.FinishReasonToolCall,
				ToolCalls:    []core.ToolCall{{Id: "c1", Index: 0, Name: "echo", Arguments: `{"x":1}`}},
			})
		},
		func(handler func(e provider.StreamEvent) error) error {
			_ = handler(provider.LLMStartEvent{})
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
		},
	}}
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), echoTool{})
	loop := NewAgentLoop(WithProvider(p), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))

	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{PreToolUse: func(context.Context, events.PreToolUseContext) events.PreToolUseResult {
			return events.PreToolUseResult{AdditionalContext: "pre-context"}
		}},
	)
	for _, m := range ac.Messages {
		if m.Role != core.Tool {
			continue
		}
		for _, c := range m.Content {
			if strings.Contains(c.Content, "echo:echo") && strings.Contains(c.Content, "pre-context") {
				return
			}
		}
	}
	t.Fatalf("PreToolUse context missing from tool result: %+v", ac.Messages)
}

// TestPreToolUseAdditionalContextOnBlock 阻断时 context 并入拒绝原因（模型看到为什么 + 提示）。
func TestPreToolUseAdditionalContextOnBlock(t *testing.T) {
	p := &mockProvider{rounds: []func(func(provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			_ = handler(provider.LLMStartEvent{})
			return handler(provider.LLMEndEvent{
				FinishReason: core.FinishReasonToolCall,
				ToolCalls:    []core.ToolCall{{Id: "c1", Index: 0, Name: "echo", Arguments: `{}`}},
			})
		},
		func(handler func(e provider.StreamEvent) error) error {
			_ = handler(provider.LLMStartEvent{})
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
		},
	}}
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), echoTool{})
	loop := NewAgentLoop(WithProvider(p), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))

	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{PreToolUse: func(context.Context, events.PreToolUseContext) events.PreToolUseResult {
			return events.PreToolUseResult{Decision: events.ToolDecisionBlock, Reason: "denied", AdditionalContext: "use rg instead"}
		}},
	)
	for _, m := range ac.Messages {
		if m.Role != core.Tool {
			continue
		}
		for _, c := range m.Content {
			if strings.Contains(c.Content, "denied") && strings.Contains(c.Content, "use rg instead") {
				return
			}
		}
	}
	t.Fatalf("blocked context missing: %+v", ac.Messages)
}
