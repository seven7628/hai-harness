package tools

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

type pipelineMockTool struct {
	name string
}

func (m *pipelineMockTool) Name() string                                      { return m.name }
func (m *pipelineMockTool) Description() string                               { return "pipeline mock" }
func (m *pipelineMockTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (m *pipelineMockTool) CanParallel() bool                                 { return true }
func (m *pipelineMockTool) ValidParams(context.Context, string, string) error { return nil }
func (m *pipelineMockTool) BeforeCall(context.Context, core.ToolCall) BeforeToolCallResponse {
	return BeforeToolCallResponse{}
}
func (m *pipelineMockTool) Call(ctx context.Context, _, _ string) (string, error) {
	if sink := ExecSinkFrom(ctx); sink != nil {
		sink.SetExit("go test ./... | tail -20", 0, false, false)
		sink.SetPipeline([]int{1, 0})
	}
	return "--- FAIL: TestX", nil
}
func (m *pipelineMockTool) AfterCall(context.Context, core.ToolCall) {}

func TestEngineMarksPipelineStageFailure(t *testing.T) {
	e := NewToolEngine()
	e.RegisterTool(context.Background(), &pipelineMockTool{name: "pipe"})
	handler, list := collectHandler()
	res, err := e.Sequence(context.Background(), []core.ToolCall{{Id: "c1", Name: "pipe", Arguments: `{}`}}, handler)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || !res[0].IsError {
		t.Fatalf("管道中 go test 失败应判 IsError，实际 %+v", res)
	}
	if res[0].Exec == nil || len(res[0].Exec.Pipeline) != 2 || res[0].Exec.Pipeline[0] != 1 {
		t.Fatalf("Exec.Pipeline 未回填: %+v", res[0].Exec)
	}
	if res[0].Exec.Outcome != "command_failed" {
		t.Fatalf("Exec.Outcome = %q, want command_failed", res[0].Exec.Outcome)
	}
	var got *events.ToolResponse
	for _, ev := range *list {
		if tr, ok := ev.(*events.ToolResponse); ok {
			got = tr
		}
	}
	if got == nil || !got.IsError {
		t.Fatalf("事件未标记 IsError: %+v", got)
	}
	if got.Exec == nil || len(got.Exec.Pipeline) != 2 {
		t.Fatalf("事件 Exec.Pipeline 丢失: %+v", got.Exec)
	}
	if got.ErrorCode != "command_failed" {
		t.Fatalf("事件 ErrorCode = %q, want command_failed", got.ErrorCode)
	}
}
