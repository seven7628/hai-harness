package main

import (
	"testing"
	"time"

	"github.com/seven7628/hai-harness/events"
)

// TestReducerHookTimingAttachesToToolBlock hook 运行/耗时挂到工具行：
//   - start → HookRunning/StartedAt/TimeoutMs；
//   - end → 清运行态、HookStatus、HookMs（DispatchWallMs 按 DispatchId 去重）；
//   - async end（DispatchWallMs=0）不增加回合阻塞时长。
func TestReducerHookTimingAttachesToToolBlock(t *testing.T) {
	r := NewViewReducer()
	now := time.Now()
	r.Apply(&events.ToolStart{Id: "t1", Name: "bash", RunId: "run-1", Timestamp: now, EventType: events.ToolRunStartType}, EventMeta{})
	r.Apply(&events.HookRunStart{
		CallId: "t1", Name: "gofmt", StatusMessage: "格式化中", DispatchId: "d1",
		StartedAt: now, TimeoutMs: 600000, EventType: events.HookRunStartType,
	}, EventMeta{})

	find := func() Block {
		cp := r.Snapshot()
		for _, b := range cp.Blocks {
			if b.Kind == blockKindTool && b.ToolID == "t1" {
				return b
			}
		}
		t.Fatal("tool block not found")
		return Block{}
	}

	b := find()
	if b.HookRunning != "格式化中" || b.HookTimeoutMs != 600000 || b.HookStartedAt == 0 {
		t.Fatalf("start not attached: %+v", b)
	}

	// 同一派发的两个 handler：DispatchWallMs 只计一次。
	r.Apply(&events.HookRunEnd{
		CallId: "t1", Name: "gofmt", DispatchId: "d1", Status: "ok",
		DurationMs: 80, DispatchWallMs: 80, EventType: events.HookRunEndType,
	}, EventMeta{})
	r.Apply(&events.HookRunEnd{
		CallId: "t1", Name: "eslint", DispatchId: "d1", Status: "ok",
		DurationMs: 90, DispatchWallMs: 80, EventType: events.HookRunEndType,
	}, EventMeta{})
	b = find()
	if b.HookRunning != "" || b.HookStatus != "ok" || b.HookMs != 80 {
		t.Fatalf("end not settled: %+v", b)
	}

	// async：不阻塞 agent，不得累加 HookMs。
	r.Apply(&events.HookRunEnd{
		CallId: "t1", Name: "slow", DispatchId: "d2", Status: "ok",
		DurationMs: 4000, DispatchWallMs: 0, Async: true, EventType: events.HookRunEndType,
	}, EventMeta{})
	if got := find().HookMs; got != 80 {
		t.Fatalf("async hook must not add to HookMs: %d", got)
	}
}

// TestReducerHookBeforeToolStartIsKept PreToolUse 的 end 先于 ToolStart 到达：
// 暂存到 pendingHookMs，工具块一出现就补上（否则「工具还没开始」那段耗时永远丢了）。
func TestReducerHookBeforeToolStartIsKept(t *testing.T) {
	r := NewViewReducer()
	r.Apply(&events.HookRunEnd{
		CallId: "t1", Name: "guard", DispatchId: "d1", Status: "ok",
		DurationMs: 40, DispatchWallMs: 40, EventType: events.HookRunEndType,
	}, EventMeta{})
	r.Apply(&events.ToolStart{Id: "t1", Name: "bash", RunId: "run-1", Timestamp: time.Now(), EventType: events.ToolRunStartType}, EventMeta{})
	cp := r.Snapshot()
	for _, b := range cp.Blocks {
		if b.Kind == blockKindTool && b.ToolID == "t1" {
			if b.HookMs != 40 || b.HookStatus != "ok" {
				t.Fatalf("pending hook timing not applied: %+v", b)
			}
			return
		}
	}
	t.Fatal("tool block not found")
}

// TestReducerAsyncHookNotShownAsRunning async 不阻塞回合：start 不得把工具行画成运行中。
func TestReducerAsyncHookNotShownAsRunning(t *testing.T) {
	r := NewViewReducer()
	r.Apply(&events.ToolStart{Id: "t1", Name: "bash", RunId: "run-1", Timestamp: time.Now(), EventType: events.ToolRunStartType}, EventMeta{})
	r.Apply(&events.HookRunStart{
		CallId: "t1", Name: "slow", DispatchId: "d1", Async: true,
		StartedAt: time.Now(), TimeoutMs: 600000, EventType: events.HookRunStartType,
	}, EventMeta{})
	for _, b := range r.Snapshot().Blocks {
		if b.Kind == blockKindTool && b.ToolID == "t1" && b.HookRunning != "" {
			t.Fatalf("async hook must not be shown as running: %+v", b)
		}
	}
}

// TestReducerHookIgnoresSubagentRuns 本期只做主智能体：子 agent 的 hook 事件
// （AgentTaskId 非空）不得挂到主视图的工具行，也不得污染 pendingHookMs。
func TestReducerHookIgnoresSubagentRuns(t *testing.T) {
	r := NewViewReducer()
	r.Apply(&events.ToolStart{Id: "t1", Name: "bash", RunId: "run-1", Timestamp: time.Now(), EventType: events.ToolRunStartType}, EventMeta{})
	r.Apply(&events.HookRunStart{
		CallId: "t1", AgentTaskId: "tk-sub", Name: "gofmt", DispatchId: "d1",
		StartedAt: time.Now(), TimeoutMs: 600000, EventType: events.HookRunStartType,
	}, EventMeta{})
	r.Apply(&events.HookRunEnd{
		CallId: "t1", AgentTaskId: "tk-sub", DispatchId: "d1", Status: "ok",
		DurationMs: 500, DispatchWallMs: 500, EventType: events.HookRunEndType,
	}, EventMeta{})
	cp := r.Snapshot()
	for _, b := range cp.Blocks {
		if b.Kind == blockKindTool && b.ToolID == "t1" {
			if b.HookRunning != "" || b.HookMs != 0 || b.HookStatus != "" {
				t.Fatalf("subagent hook leaked into main view: %+v", b)
			}
			return
		}
	}
	t.Fatal("tool block not found")
}
