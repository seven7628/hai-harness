package subagent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/agents"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
)

func taskHookTool(t *testing.T) (*Registry, *Tool) {
	t.Helper()
	childLoop := agents.NewAgentLoop(agents.WithProvider(&mockProvider{rounds: []func(*provider.StreamRequest, func(provider.StreamEvent) error) error{stopRound}}))
	reg := NewRegistry()
	reg.SetSessionCtx(context.Background())
	t.Cleanup(func() { _ = reg.Close(context.Background()) })
	return reg, NewBackgroundTool(Spec{Name: "subagent_explore", Description: "d", Loop: childLoop, Background: true}, func() context.Context { return context.Background() }, reg)
}

// TestTaskCreatedBlocked 创建前 hook block：任务不启动、无 TaskStarted、原因回传模型。
func TestTaskCreatedBlocked(t *testing.T) {
	_, tool := taskHookTool(t)
	evs := &safeEvents{}
	var got events.TaskCreatedContext
	hooks := &events.ToolHooks{TaskCreated: func(_ context.Context, tc events.TaskCreatedContext) events.TaskCreatedResult {
		got = tc
		return events.TaskCreatedResult{Block: true, Reason: "subagents disabled in this workspace"}
	}}
	_, err := tool.Call(events.WithToolContext(context.Background(), "parent", 0, evs.handler(), nil, hooks), "", `{"name":"explore","task":"分析 X"}`)
	if err == nil || !strings.Contains(err.Error(), "subagents disabled") {
		t.Fatalf("err = %v, want blocked reason", err)
	}
	if got.TaskId == "" || got.TaskSubject == "" || got.TaskDescription != "分析 X" {
		t.Fatalf("TaskCreated context = %+v", got)
	}
	time.Sleep(50 * time.Millisecond)
	for _, e := range evs.snapshot() {
		if _, ok := e.(*events.TaskStarted); ok {
			t.Fatal("blocked task must not emit TaskStarted")
		}
	}
}

// TestTaskCompletedBlocked 完成前 hook block：TaskEnd 转 failed，原因回传父会话。
func TestTaskCompletedBlocked(t *testing.T) {
	_, tool := taskHookTool(t)
	evs := &safeEvents{}
	var created, completed int
	hooks := &events.ToolHooks{
		TaskCreated: func(context.Context, events.TaskCreatedContext) events.TaskCreatedResult {
			created++
			return events.TaskCreatedResult{}
		},
		TaskCompleted: func(_ context.Context, tc events.TaskCompletedContext) events.TaskCompletedResult {
			completed++
			if tc.Status != "completed" || tc.Result != "ok" {
				t.Errorf("TaskCompleted context = %+v", tc)
			}
			return events.TaskCompletedResult{Block: true, Reason: "result rejected by policy"}
		},
	}
	if _, err := tool.Call(events.WithToolContext(context.Background(), "parent", 0, evs.handler(), nil, hooks), "", `{"name":"explore","task":"t"}`); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hasTaskEnd(evs.snapshot(), "failed") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if created != 1 || completed != 1 {
		t.Fatalf("created=%d completed=%d, want 1/1", created, completed)
	}
	for _, e := range evs.snapshot() {
		if te, ok := e.(*events.TaskEnd); ok && te.Status == "failed" {
			if !strings.Contains(te.Error, "result rejected by policy") {
				t.Fatalf("TaskEnd.Error = %q", te.Error)
			}
			return
		}
	}
	t.Fatal("failed TaskEnd not emitted")
}
