package tools

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// pipelineMockTool 模拟命令类工具：把命令的退出码/管道分段状态上报到 ExecSink。
// resultOnly = true 时与 bash 同口径（退出码是命令结果，不是工具调用失败）。
type pipelineMockTool struct {
	name       string
	resultOnly bool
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
		sink.SetExitAsResult(m.resultOnly)
		sink.SetPipeline([]int{1, 0})
	}
	return "--- FAIL: TestX", nil
}
func (m *pipelineMockTool) AfterCall(context.Context, core.ToolCall) {}

// TestPipelineStageFailureIsNoticeNotError bash 同款（ExitAsResult）：
// `go test … | tail` 的 go test 段失败只产出说明 + Outcome=command_failed，
// **不判 IsError** —— 命令跑完了，退出码是结果；把它标成工具失败会让模型/UI
// 把一次正常调用当成工具坏了（用户 2026-11 报障：git merge 冲突被标失败）。
func TestPipelineStageFailureIsNoticeNotError(t *testing.T) {
	e := NewToolEngine()
	e.RegisterTool(context.Background(), &pipelineMockTool{name: "pipe", resultOnly: true})
	handler, list := collectHandler()
	res, err := e.Sequence(context.Background(), []core.ToolCall{{Id: "c1", Name: "pipe", Arguments: `{}`}}, handler)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("results = %d", len(res))
	}
	if res[0].IsError {
		t.Fatalf("退出码是命令结果，不应判 IsError: %+v", res[0])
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
	if got == nil || got.IsError {
		t.Fatalf("事件不应标记 IsError: %+v", got)
	}
	if got.ErrorCode != "" {
		t.Fatalf("事件 ErrorCode = %q, want 空（不是工具错误）", got.ErrorCode)
	}
	if got.Exec == nil || len(got.Exec.Pipeline) != 2 {
		t.Fatalf("事件 Exec.Pipeline 丢失: %+v", got.Exec)
	}
}

// TestPipelineStageFailureDefaultStillError 未声明 ExitAsResult 的工具（codemode 等）：
// 非零退出仍是工具调用失败 —— 这条钉住「只有显式声明的工具才放宽」，不是全局放宽。
func TestPipelineStageFailureDefaultStillError(t *testing.T) {
	e := NewToolEngine()
	e.RegisterTool(context.Background(), &pipelineMockTool{name: "pipe"})
	handler, _ := collectHandler()
	res, err := e.Sequence(context.Background(), []core.ToolCall{{Id: "c1", Name: "pipe", Arguments: `{}`}}, handler)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || !res[0].IsError {
		t.Fatalf("未声明 ExitAsResult 的工具应仍判 IsError: %+v", res)
	}
}
