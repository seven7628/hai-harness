package agents

// RunOptions.ArtifactVersions 的填充点（Artifacts V2 §12.2 M7 / T2）。
//
// 断言的是**契约而非实现**：回调被调用一次、返回值原样进入 AgentEnd；回调为 nil 时
// 字段留空且不报错（SDK 独立使用与旧日志都靠这条）。

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
)

// TestAgentEndCarriesArtifactVersions 宿主回调 → AgentEnd.ArtifactVersions 原样透传。
func TestAgentEndCarriesArtifactVersions(t *testing.T) {
	p := &mockProvider{rounds: []func(handler func(e provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			if err := handler(provider.LLMStartEvent{}); err != nil {
				return err
			}
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
		},
	}}
	loop := NewAgentLoop(WithProvider(p), WithModel("mock-model"))
	handler, list := collectEvents()

	called := 0
	want := []events.ArtifactVersionRef{
		{Path: "artifacts/report/index.html", ArtifactID: "art_1", Version: 2, VersionID: "v2"},
	}
	loop.RunStream(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})}, handler,
		&RunOptions{ArtifactVersions: func() []events.ArtifactVersionRef {
			called++
			return want
		}})

	if called != 1 {
		t.Fatalf("ArtifactVersions callback must run exactly once, ran %d times", called)
	}
	end := lastAgentEnd(t, *list)
	if len(end.ArtifactVersions) != 1 {
		t.Fatalf("AgentEnd.ArtifactVersions = %v", end.ArtifactVersions)
	}
	got := end.ArtifactVersions[0]
	if got != want[0] {
		t.Fatalf("passed through %+v, want %+v", got, want[0])
	}
}

// TestAgentEndArtifactVersionsNilHookIsEmpty 未接线的宿主：字段留空，运行照常结束。
func TestAgentEndArtifactVersionsNilHookIsEmpty(t *testing.T) {
	p := &mockProvider{rounds: []func(handler func(e provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			if err := handler(provider.LLMStartEvent{}); err != nil {
				return err
			}
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "ok"})
		},
	}}
	loop := NewAgentLoop(WithProvider(p), WithModel("mock-model"))
	handler, list := collectEvents()

	loop.RunStream(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})}, handler, &RunOptions{})

	end := lastAgentEnd(t, *list)
	if len(end.ArtifactVersions) != 0 {
		t.Fatalf("nil hook must leave versions empty, got %v", end.ArtifactVersions)
	}
	if end.FinishReason != core.FinishReasonStop {
		t.Fatalf("run must still finish normally, got %v", end.FinishReason)
	}
}

func lastAgentEnd(t *testing.T, list []events.Event) *events.AgentEnd {
	t.Helper()
	for i := len(list) - 1; i >= 0; i-- {
		if e, ok := list[i].(*events.AgentEnd); ok {
			return e
		}
	}
	t.Fatal("no AgentEnd event emitted")
	return nil
}
