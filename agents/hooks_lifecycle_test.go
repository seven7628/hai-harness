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

// TestPreToolUseRewritesArguments 改写后的参数必须真正用于执行（历史保留原参）。
func TestPreToolUseRewritesArguments(t *testing.T) {
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), echoTool{})
	loop := NewAgentLoop(WithProvider(toolCallThenStop("echo")), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))
	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{PreToolUse: func(context.Context, events.PreToolUseContext) events.PreToolUseResult {
			return events.PreToolUseResult{UpdatedArguments: `{"x":2}`}
		}},
	)
	if !hasToolText(ac, `{"x":2}`) {
		t.Fatalf("rewritten arguments not used: %+v", ac.Messages)
	}
}

// TestPostToolUseReplaceResult ReplaceResult 必须替换模型看到的结果（脱敏/裁剪）。
func TestPostToolUseReplaceResult(t *testing.T) {
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), echoTool{})
	loop := NewAgentLoop(WithProvider(toolCallThenStop("echo")), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))
	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{PostToolUse: func(context.Context, events.PostToolUseContext) events.PostToolUseResult {
			return events.PostToolUseResult{ReplaceResult: "redacted"}
		}},
	)
	if !hasToolText(ac, "redacted") || hasToolText(ac, "echo:echo") {
		t.Fatalf("ReplaceResult not applied: %+v", ac.Messages)
	}
}

// TestPostToolBatchSeesEntireBatch 批级钩子要拿到批内全部结果（不是逐条）。
func TestPostToolBatchSeesEntireBatch(t *testing.T) {
	engine := tools.NewToolEngine()
	engine.RegisterTool(context.Background(), echoTool{})
	loop := NewAgentLoop(WithProvider(toolCallThenStop("echo")), WithToolEngine(engine), WithModel("mock-model"), WithMaxIterations(3))
	var got []events.ToolRunResult
	loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{PostToolBatch: func(_ context.Context, results []events.ToolRunResult) bool {
			got = append(got, results...)
			return false
		}},
	)
	if len(got) != 1 || got[0].Name != "echo" || !strings.Contains(got[0].Result, "echo:echo") {
		t.Fatalf("PostToolBatch results = %+v", got)
	}
}

// TestStopHookSeesFinalAssistant Stop 在自然收尾前派发，能看到本轮最终文本。
func TestStopHookSeesFinalAssistant(t *testing.T) {
	loop := NewAgentLoop(WithProvider(&mockProvider{rounds: []func(func(provider.StreamEvent) error) error{
		func(handler func(provider.StreamEvent) error) error {
			_ = handler(provider.LLMStartEvent{})
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "final answer"})
		},
	}}), WithModel("mock-model"), WithMaxIterations(2))
	var got events.StopContext
	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		func(context.Context, events.Event) {},
		&RunOptions{Stop: func(_ context.Context, sc events.StopContext) events.StopResult {
			got = sc
			return events.StopResult{}
		}},
	)
	if got.LastAssistant != "final answer" || got.RunId != ac.RunId {
		t.Fatalf("Stop context = %+v, run=%s", got, ac.RunId)
	}
}
