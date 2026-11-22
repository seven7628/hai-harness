package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/tools"
)

// 用户对**已结束**子 agent 说话（子会话输入框 → agent_send → 原地续跑）的归属回归。
//
// 2026-11 用户报障：「选择一个子智能体 Session（已完成），在它的 Chat 对话框发消息，
// 会话过程全部展示在了主 Session 中」。
//
// 根因：bridge 的 agent_send 续跑入口（wireAgentResume）自己造了一个空的
// ToolContext（run_id = ""），subagent 的 buildOptions 于是给出
// AgentStart.ParentRunId = "" —— 两侧 reducer（Go view_reducer / 前端 useAppStore）
// 都把「没有父 run」判成**新顶层 run**：清 trace、把这一轮的全部内容写进主转录。
// 续跑的是子智能体，它**永远不是**会话的顶层 run。
//
// 这里锁两件事：
//  1. 续跑时工具上下文必须带父 run id（wireAgentResume）；
//  2. 万一父 run id 缺席（旧事件 / 卡片被裁），depth>0 的 run 仍然只能落进子卡片，
//     不能再把整段过程倒进主会话（纵深防御，reducer 侧）。
func TestResumeParentRunIDWiring(t *testing.T) {
	ws := t.TempDir()
	m, buf := testManager(t)
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)
	if bs == nil {
		t.Fatal("session not found")
	}
	if bs.reducer == nil {
		bs.reducer = NewViewReducer()
	}

	base := time.Now().Add(-time.Minute)
	apply := func(ev events.Event) {
		t.Helper()
		if err := bs.reducer.ApplyPlain(ev); err != nil {
			t.Fatalf("apply %T: %v", ev, err)
		}
	}
	// 主 run + 它派出的子 agent（第一轮已结束）—— 与真实会话视图同形。
	apply(&events.AgentStart{RunId: "run-main", Depth: 0, Timestamp: base, EventType: events.AgentStartType})
	apply(&events.TaskStarted{TaskId: taskIDFixture, Name: "review", Status: "running", Timestamp: base, EventType: events.TaskStartedType})
	apply(&events.AgentStart{
		RunId: "sub-1", ParentRunId: "run-main", Depth: 1, TaskId: taskIDFixture, Name: "review",
		Timestamp: base.Add(time.Second), EventType: events.AgentStartType,
	})
	apply(&events.AgentEnd{
		RunId: "sub-1", ParentRunId: "run-main", Depth: 1, TaskId: taskIDFixture,
		FinishReason: core.FinishReasonStop, Timestamp: base.Add(2 * time.Second), EventType: events.AgentEndType,
	})

	// 用假工具替换 agent_resume，只为看 wireAgentResume 传下来的工具上下文。
	fake := &fakeResumeTool{taskID: taskIDFixture}
	bs.eng.RegisterTool(context.Background(), fake)
	wireAgentResume(bs, bs.eng)
	if bs.resumeTask == nil {
		t.Fatal("resumeTask 未接线（agent_resume 工具没被识别）")
	}

	if _, err := bs.resumeTask(context.Background(), taskIDFixture, "再改一下"); err != nil {
		t.Fatalf("resumeTask: %v", err)
	}
	if fake.gotRunID == "" {
		t.Fatal("续跑的工具上下文丢了 run_id → AgentStart.ParentRunId 为空 → 整轮被当成新顶层 run（用户报障）")
	}
	if fake.gotRunID != "run-main" {
		t.Fatalf("续跑的父 run = %q, want run-main（子 agent 原归属）", fake.gotRunID)
	}
	if fake.gotDepth != 0 {
		t.Fatalf("工具上下文 depth = %d, want 0（resume 自己 +1 得到子运行深度 1）", fake.gotDepth)
	}
	if fake.gotTaskID != "" {
		t.Fatalf("工具上下文 task_id = %q, want 空（父任务锚只对孙任务有意义）", fake.gotTaskID)
	}
}

// TestResumeParentRunIDFallbacks 视图里父 run 缺失时的两级兜底：任务自己上一轮
// 记下的父 run → 任务自己上一轮的 run id → 会话最近一个顶层 run。
// 任何一级都不允许回落到空串（空 = 新顶层 run，正是这次事故的形态）。
func TestResumeParentRunIDFallbacks(t *testing.T) {
	base := time.Now().Add(-time.Minute)

	t.Run("任务卡片上的父run", func(t *testing.T) {
		r := NewViewReducer()
		_ = r.ApplyPlain(&events.AgentStart{RunId: "run-main", Depth: 0, Timestamp: base, EventType: events.AgentStartType})
		_ = r.ApplyPlain(&events.TaskStarted{TaskId: taskIDFixture, Name: "review", Timestamp: base, EventType: events.TaskStartedType})
		_ = r.ApplyPlain(&events.AgentStart{RunId: "sub-1", ParentRunId: "run-main", Depth: 1, TaskId: taskIDFixture, Name: "review", Timestamp: base, EventType: events.AgentStartType})
		if got := r.ResumeParentRunID(taskIDFixture); got != "run-main" {
			t.Fatalf("父 run = %q, want run-main（卡片记下的派发归属）", got)
		}
	})

	t.Run("任务上一轮的run", func(t *testing.T) {
		// 视图里既没有该任务的父 run、也没有任何顶层 run（旧 checkpoint / 极旧事件）：
		// 用**该任务自己上一轮的 run id** 当父锚点，保证新一轮仍是子 run
		// （前端 agentTree 以 taskId 为身份，自指父会被打断成根，展示仍然正确）。
		r := NewViewReducer()
		_ = r.ApplyPlain(&events.TaskStarted{TaskId: taskIDFixture, Name: "review", Timestamp: base, EventType: events.TaskStartedType})
		_ = r.ApplyPlain(&events.AgentStart{RunId: "sub-1", Depth: 1, TaskId: taskIDFixture, Name: "review", Timestamp: base, EventType: events.AgentStartType})
		if got := r.ResumeParentRunID(taskIDFixture); got != "sub-1" {
			t.Fatalf("父 run = %q, want sub-1（该任务上一轮的 run id）", got)
		}
	})

	t.Run("旧形态续跑按最近顶层run补锚", func(t *testing.T) {
		// 上一轮就是「没有父 run 的续跑」（旧的 bug 形态）：投影侧补到最近顶层 run，
		// 于是下一轮续跑的父 run 直接恢复成真实归属 —— 旧会话也能自愈。
		r := NewViewReducer()
		_ = r.ApplyPlain(&events.AgentStart{RunId: "run-main", Depth: 0, Timestamp: base, EventType: events.AgentStartType})
		_ = r.ApplyPlain(&events.TaskStarted{TaskId: taskIDFixture, Name: "review", Timestamp: base, EventType: events.TaskStartedType})
		_ = r.ApplyPlain(&events.AgentStart{RunId: "sub-1", Depth: 1, TaskId: taskIDFixture, Name: "review", Timestamp: base, EventType: events.AgentStartType})
		if got := r.ResumeParentRunID(taskIDFixture); got != "run-main" {
			t.Fatalf("父 run = %q, want run-main（补锚后的真实归属）", got)
		}
		var card *Block
		blocks := r.Snapshot().Blocks
		for i := range blocks {
			if b := blocks[i]; b.Kind == blockKindAgent && b.RunID == "sub-1" {
				card = &b
			}
		}
		if card == nil || card.ParentRunID != "run-main" {
			t.Fatalf("旧形态续跑的卡片没有补上父 run: %+v", card)
		}
	})

	t.Run("会话最近顶层run", func(t *testing.T) {
		r := NewViewReducer()
		_ = r.ApplyPlain(&events.AgentStart{RunId: "run-1", Depth: 0, Timestamp: base, EventType: events.AgentStartType})
		_ = r.ApplyPlain(&events.AgentEnd{RunId: "run-1", Depth: 0, FinishReason: core.FinishReasonStop, Timestamp: base.Add(time.Second), EventType: events.AgentEndType})
		_ = r.ApplyPlain(&events.AgentStart{RunId: "run-2", Depth: 0, Timestamp: base.Add(2 * time.Second), EventType: events.AgentStartType})
		if got := r.LatestRootRunID(); got != "run-2" {
			t.Fatalf("最近顶层 run = %q, want run-2", got)
		}
		// 视图里根本没有这个任务 → 用会话最近一个顶层 run 当归属锚（绝不返回空串）。
		if got := r.ResumeParentRunID("task-zzzzzzzz"); got != "run-2" {
			t.Fatalf("未知任务的父 run = %q, want run-2", got)
		}
	})
}

// TestResumedSubRunWithoutParentStaysInCard reducer 侧的纵深防御：
// 父 run id 缺席时，depth>0 的 run 仍然只能是子 run（卡片 + 自己的 item），
// 不能重置会话 trace、不能往主转录写正文/工具行。
func TestResumedSubRunWithoutParentStaysInCard(t *testing.T) {
	r := NewViewReducer()
	base := time.Now().Add(-time.Minute)
	apply := func(ev events.Event) {
		t.Helper()
		if err := r.ApplyPlain(ev); err != nil {
			t.Fatalf("apply %T: %v", ev, err)
		}
	}

	// —— 主 run 已有正文 ——
	apply(&events.AgentStart{RunId: "run-main", Depth: 0, Timestamp: base, EventType: events.AgentStartType})
	apply(&events.ContentChunk{RunId: "run-main", RequestId: "req-main", Content: "主会话正文", Timestamp: base.Add(time.Second), EventType: events.ContentChunkType})
	apply(&events.AgentEnd{RunId: "run-main", Depth: 0, FinishReason: core.FinishReasonStop, Timestamp: base.Add(2 * time.Second), EventType: events.AgentEndType})

	// —— 子 agent 第一轮：有父 run ——
	apply(&events.TaskStarted{TaskId: taskIDFixture, Name: "review", Status: "running", Timestamp: base.Add(3 * time.Second), EventType: events.TaskStartedType})
	apply(&events.AgentStart{RunId: "sub-1", ParentRunId: "run-main", Depth: 1, TaskId: taskIDFixture, Name: "review", Timestamp: base.Add(4 * time.Second), EventType: events.AgentStartType})
	apply(&events.AgentEnd{RunId: "sub-1", ParentRunId: "run-main", Depth: 1, TaskId: taskIDFixture, FinishReason: core.FinishReasonStop, Timestamp: base.Add(5 * time.Second), EventType: events.AgentEndType})

	// —— 用户对已结束子 agent 说话：续跑那一轮**没有**父 run id（事故形态）——
	apply(&events.AgentStart{RunId: "sub-2", Depth: 1, TaskId: taskIDFixture, Name: "review", Timestamp: base.Add(6 * time.Second), EventType: events.AgentStartType})
	apply(&events.AgentUserMessage{TaskId: taskIDFixture, RunId: "sub-2", Text: "再改一下", Timestamp: base.Add(7 * time.Second), EventType: events.AgentUserMessageType})
	apply(&events.ContentChunk{RunId: "sub-2", RequestId: "req-2", Content: "续跑正文", Timestamp: base.Add(8 * time.Second), EventType: events.ContentChunkType})
	apply(&events.ToolStart{RunId: "sub-2", Id: "tool-1", Name: "bash", Timestamp: base.Add(9 * time.Second), EventType: events.ToolRunStartType})

	// 续跑还在跑：「正在跑的顶层 run」必须是空（主 run 已收尾），不能把这个没有父锚点的
	// 子 run 当成会话本身 —— 那会让运行条/收尾判定读到别人的状态。
	if got := r.LiveRootRunID(); got != "" {
		t.Fatalf("LiveRootRunID = %q, want 空（子 run 不是顶层 run）", got)
	}

	apply(&events.AgentEnd{RunId: "sub-2", Depth: 1, TaskId: taskIDFixture, FinishReason: core.FinishReasonStop, Timestamp: base.Add(10 * time.Second), EventType: events.AgentEndType})

	cp := r.Snapshot()
	for _, b := range cp.Blocks {
		switch b.Kind {
		case blockKindAssistant:
			if strings.Contains(b.Text, "续跑正文") {
				t.Fatalf("续跑正文进了主转录（run_id=%s）：子会话的过程必须留在子卡片里", b.RunID)
			}
		case blockKindTool:
			if b.ToolID == "tool-1" {
				t.Fatalf("续跑的工具行进了主转录（tool_id=%s）：子会话的过程必须留在子卡片里", b.ToolID)
			}
		}
	}

	// 主 run 还在（续跑没有把它顶掉），且「最近的顶层 run」仍是它。
	hasMain := false
	for _, n := range cp.RunNodes {
		if n.ID == "run-main" {
			hasMain = true
		}
	}
	if !hasMain {
		t.Fatalf("主 run 节点被续跑顶掉了: %+v", cp.RunNodes)
	}
	if got := r.LatestRootRunID(); got != "run-main" {
		t.Fatalf("LatestRootRunID = %q, want run-main", got)
	}

	// 续跑那一轮有自己的卡片，内容都在卡片里。
	var card *Block
	for i := range cp.Blocks {
		if cp.Blocks[i].Kind == blockKindAgent && cp.Blocks[i].RunID == "sub-2" {
			card = &cp.Blocks[i]
			break
		}
	}
	if card == nil {
		t.Fatalf("续跑那一轮没有 agent 卡片: %+v", cp.Blocks)
	}
	if card.TaskID != taskIDFixture {
		t.Fatalf("续跑卡片 task_id = %q, want %q", card.TaskID, taskIDFixture)
	}
	var texts []string
	for _, it := range card.Items {
		texts = append(texts, it.Text)
	}
	joined := strings.Join(texts, "|")
	if !strings.Contains(joined, "续跑正文") || !strings.Contains(joined, "再改一下") {
		t.Fatalf("续跑卡片缺内容: %q", joined)
	}
}

// taskIDFixture 合法后台任务 id（Registry 生成格式：task-<8 位小写字母数字>）。
const taskIDFixture = "task-ab12cd34"

// fakeResumeTool 冒充 agent_resume，只记录 wireAgentResume 传下来的工具上下文。
type fakeResumeTool struct {
	taskID     string
	gotRunID   string
	gotTaskID  string
	gotDepth   int
	callFailed bool
}

func (f *fakeResumeTool) Name() string        { return "agent_resume" }
func (f *fakeResumeTool) Description() string { return "fake" }
func (f *fakeResumeTool) Parameters() any     { return map[string]any{"type": "object"} }
func (f *fakeResumeTool) CanParallel() bool   { return true }
func (f *fakeResumeTool) ValidParams(context.Context, string, string) error {
	return nil
}
func (f *fakeResumeTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (f *fakeResumeTool) AfterCall(context.Context, core.ToolCall) {}

func (f *fakeResumeTool) Call(ctx context.Context, _ string, _ string) (string, error) {
	f.capture(ctx)
	return `{"task_id":"` + f.taskID + `"}`, nil
}

// ResumeWithMessage 与真实 agent_resume 同签名：wireAgentResume 靠它做接口断言。
func (f *fakeResumeTool) ResumeWithMessage(ctx context.Context, _, _ string) (string, error) {
	f.capture(ctx)
	return f.taskID, nil
}

func (f *fakeResumeTool) capture(ctx context.Context) {
	if tc := events.ToolContextFrom(ctx); tc != nil {
		f.gotRunID = tc.RunId
		f.gotTaskID = tc.TaskId
		f.gotDepth = tc.Depth
	}
}
