package agents

// 产出卡的归属回归（2026-11 用户报障）：
//
//	① 别的会话 / 别的进程在 run 期间改了工作区 → 那 50 个 .go 文件被算成本轮产出。
//	   快照 diff 是**工作区级**的，它只知道「文件变了」，不知道「谁改的」。
//	② 子 run（agent_spawn / 后台任务）的 write_file 会同时流进父 run 的 handler，
//	   父 run 的 AgentEnd.Artifacts 因此混入子 run 的产出（不是同一个 AgentRunID）。
//
// 这两条的共同判据：**只有本 run 自己的写工具调用能产生产出**。
// 这里钉住三条：
//   - 只读 run（工具窗口内没有写）→ 0 条，即使工作区在 run 期间被外部改过；
//   - 本 run 的 bash 窗口内落盘 → 仍然要检出（§8.3 的 bash 通道不能丢）；
//   - 别的 run 的 hook diff → 不进本 run 的清单。

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

// attrHarness 一次 run 的归属现场：真实工作区 + 开始快照 + 采集器。
type attrHarness struct {
	t    *testing.T
	root string
	snap Snapshot
	col  *artifactCollector
	ctx  context.Context
}

func newAttrHarness(t *testing.T) *attrHarness {
	t.Helper()
	resetArtifactClaims() // 进程级归属表：用例之间不许互相污染
	root := t.TempDir()
	snap, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("开始快照失败: %v", err)
	}
	return &attrHarness{
		t:    t,
		root: root,
		snap: snap,
		col:  newArtifactCollectorForRun(root, "sess-1", "run-1"),
		ctx:  context.Background(),
	}
}

// handler 返回采集器包装后的事件入口（与 RunStream 同一条路径）。
func (h *attrHarness) handler() events.EventHandler {
	return h.col.wrap(func(context.Context, events.Event) {})
}

func (h *attrHarness) write(rel, content string) {
	h.t.Helper()
	p := filepath.Join(h.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		h.t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		h.t.Fatalf("write %s: %v", rel, err)
	}
}

// settle 收尾：全树快照 → diff → 吸收 → 汇总（生产路径的等价调用）。
func (h *attrHarness) settle() []core.Artifact {
	h.t.Helper()
	end, err := CaptureSnapshot(h.root, SnapshotOpts{})
	if err != nil {
		h.t.Fatalf("收尾快照失败: %v", err)
	}
	h.col.absorbChanges(DiffSnapshots(h.snap, end), h.root)
	items, _ := h.col.collect()
	return items
}

// TestArtifactsIgnoreForeignWritesDuringReadOnlyRun 复现用户截图：一轮只做只读操作
// （4 次 bash cat/echo），期间别的进程在工作区里新建了 50 个 .go 文件 → 本轮产出
// 必须是 0 条。判据是「文件 mtime 不在本 run 的任何写工具窗口内」。
func TestArtifactsIgnoreForeignWritesDuringReadOnlyRun(t *testing.T) {
	h := newAttrHarness(t)
	ev := h.handler()

	// 只读 bash：ToolStart → ToolResponse，没有 Diff，也不写盘。
	start := time.Now()
	ev(h.ctx, &events.ToolStart{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: start})
	// 只读命令立刻返回：窗口 = [start, 现在]。之后的一切落盘都不是本 run 干的。
	ev(h.ctx, &events.ToolResponse{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: time.Now()})

	// 外部进程在工具窗口之外落盘（用户截图里 18:17:16-20 那批文件）。
	time.Sleep(20 * time.Millisecond)
	h.write("agent-server-g/internal/evaluationmanagement/task_aggregate.go", "package evaluationmanagement\n")
	h.write("agent-server-g/cmd/admin_user/seed.go", "package main\n")

	items := h.settle()
	if len(items) != 0 {
		t.Fatalf("只读 run 不得把他人的落盘算成本轮产出，实得 %d 条: %v", len(items), pathsOf(items))
	}
}

// TestArtifactsIncludeWritesDuringOwnBashWindow 本 run 的 bash 在窗口内落盘仍要检出
// （§8.3 的 bash 通道：`pandoc -o out.html` / 构建 / 脚本写入）。
func TestArtifactsIncludeWritesDuringOwnBashWindow(t *testing.T) {
	h := newAttrHarness(t)
	ev := h.handler()

	start := time.Now()
	ev(h.ctx, &events.ToolStart{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: start})
	h.write("site/index.html", "<h1>bash 产物</h1>\n") // 窗口内
	ev(h.ctx, &events.ToolResponse{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: time.Now()})

	items := h.settle()
	got := artifactByPath(items, "site/index.html")
	if got == nil {
		t.Fatalf("本 run 的 bash 窗口内落盘必须检出：%v", pathsOf(items))
	}
}

// TestArtifactsIgnoreOtherRunsHookDiff 子 run 的 write_file 会流进父 run 的 handler
// （subagent.runSync 把 tc.Handler 原样交给子 RunStream）。父 run 的清单只认自己
// 的 RunId —— 子 run 的产出归它自己的卡片，不能重复计入父 run。
func TestArtifactsIgnoreOtherRunsHookDiff(t *testing.T) {
	h := newAttrHarness(t)
	ev := h.handler()

	// 子 run 的 write_file 回执（RunId 不同）。
	ev(h.ctx, &events.ToolResponse{
		Name: "write_file", RunId: "run-child",
		Diff: &core.FileDiff{Path: "child/out.md", Created: true, Size: 10, Lines: 1},
	})

	items, _ := h.col.collect()
	if len(items) != 0 {
		t.Fatalf("别的 AgentRun 的产出不得计入本 run：%v", pathsOf(items))
	}
}

// TestArtifactsIgnorePathClaimedByOtherSession 两个会话同时跑、写同一个工作区时，
// 快照 diff 两边都会看到对方的文件。工具回执带写入者身份（session/run），归属表
// 据此把「别的会话写的」从本会话的清单里剔掉 —— 这就是用户要的「按 SessionID 区分」。
func TestArtifactsIgnorePathClaimedByOtherSession(t *testing.T) {
	h := newAttrHarness(t)
	ev := h.handler()

	start := time.Now()
	ev(h.ctx, &events.ToolStart{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: start})

	// 另一个会话的 write_file：它的 handler 收不到本会话事件，只有归属表能证明
	// 「这个文件是 session-2 的」。
	other := newArtifactCollectorForRun(h.root, "sess-2", "run-2")
	other.observe(&events.ToolResponse{
		Name: "write_file", RunId: "run-2",
		Diff: &core.FileDiff{Path: "shared/x.go", Created: true, Size: 12, Lines: 1},
	})

	h.write("shared/x.go", "package shared\n") // 落盘时刻在本 run 的窗口内
	ev(h.ctx, &events.ToolResponse{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: time.Now()})

	items := h.settle()
	if artifactByPath(items, "shared/x.go") != nil {
		t.Fatalf("别的会话认领的文件不得计入本 run：%v", pathsOf(items))
	}
}

// TestArtifactsAllowPathClaimedBeforeRun 归属表只挡「本轮开始之后」的认领：
// 上一轮写过、本轮用 bash 又改了同一个文件，仍然是本轮的产出。
func TestArtifactsAllowPathClaimedBeforeRun(t *testing.T) {
	h := newAttrHarness(t)
	ev := h.handler()

	// 上一轮（更早的 run）写过这个文件：认领时刻早于本 run 开始。
	claimArtifactPath(h.col.absArtifactPath("site/old.html"), "sess-1", "run-old", h.col.startAt.Add(-time.Minute))

	start := time.Now()
	ev(h.ctx, &events.ToolStart{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: start})
	h.write("site/old.html", "<h1>本轮改的</h1>\n")
	ev(h.ctx, &events.ToolResponse{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: time.Now()})

	items := h.settle()
	if artifactByPath(items, "site/old.html") == nil {
		t.Fatalf("上一轮的认领不该挡住本轮的改写：%v", pathsOf(items))
	}
}

// TestDetectWiringReadOnlyRunIgnoresForeignWrite 接线级复现（走真实 RunStream）：
// 一轮只调用一个**只读**工具，工具返回后外部进程在工作区落盘 → AgentEnd.Artifacts
// 必须为空。这条守的是「collector 用 run 身份创建」那几行接线：漏传 runID 时
// attributable 会退回全量行为，用例立刻变红。
func TestDetectWiringReadOnlyRunIgnoresForeignWrite(t *testing.T) {
	root := t.TempDir()
	p := &mockProvider{rounds: []func(handler func(e provider.StreamEvent) error) error{
		func(handler func(e provider.StreamEvent) error) error {
			return handler(provider.LLMEndEvent{
				FinishReason: core.FinishReasonToolCall,
				ToolCalls:    []core.ToolCall{{Id: "c1", Name: "fake_read", Arguments: `{}`}},
			})
		},
		func(handler func(e provider.StreamEvent) error) error {
			// 工具已经返回（窗口关闭）之后，外部进程落盘。
			if err := os.WriteFile(filepath.Join(root, "foreign.go"), []byte("package foreign\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "done"})
		},
	}}

	engine := tools.NewToolEngine(tools.WithMaxParallel(1))
	engine.RegisterTool(context.Background(), fakeReadTool{})

	loop := NewAgentLoop(
		WithProvider(p),
		WithToolEngine(engine),
		WithModel("mock-model"),
		WithMaxIterations(3),
		WithWorkingDir(root),
		WithSessionID("sess-1"),
	)
	handler, list := collectEvents()
	loop.Run(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "读一下"})}, handler)

	var end *events.AgentEnd
	for _, e := range *list {
		if ae, ok := e.(*events.AgentEnd); ok {
			end = ae
		}
	}
	if end == nil {
		t.Fatalf("未收到 AgentEnd")
	}
	if len(end.Artifacts) != 0 {
		t.Fatalf("只读 run 不得把外部落盘算成本轮产出：%v", pathsOf(end.Artifacts))
	}
}

// TestArtifactsIgnoreWritesOutsideBashCwdWithinWindow 用户截图里的精确形态：
// 一条 `cd <worktree> && rg ...` 的只读命令只跑了 100ms，但别的进程恰好在主树里
// 新建了两个文件（mtime 落在窗口内）。窗口 + bash 实际工作目录把归属收紧到
// 「这次调用能写到的那棵树」—— 主树不在 worktree 下，命令里也没点名 → 不是本轮的。
func TestArtifactsIgnoreWritesOutsideBashCwdWithinWindow(t *testing.T) {
	h := newAttrHarness(t)
	ev := h.handler()
	worktree := filepath.Join(h.root, "agent-server-g", "worktrees", "eval-p1")

	start := time.Now()
	ev(h.ctx, &events.ToolStart{
		Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: start,
		Arguments: `{"command":"cd agent-server-g/worktrees/eval-p1 && rg -n 'typed' ."}`,
	})
	h.write("agent-server-g/worktrees/eval-p1/internal/inside.go", "package internal\n")                        // 本 run 的树
	h.write("agent-server-g/internal/evaluationmanagement/task_aggregate.go", "package evaluationmanagement\n") // 主树（外部）
	ev(h.ctx, &events.ToolResponse{
		Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: time.Now(),
		Arguments: `{"command":"cd agent-server-g/worktrees/eval-p1 && rg -n 'typed' ."}`,
		Exec:      &core.ExecStatus{ExitCode: 0, Cwd: worktree},
	})

	items := h.settle()
	if artifactByPath(items, "agent-server-g/internal/evaluationmanagement/task_aggregate.go") != nil {
		t.Fatalf("bash 工作目录之外、命令里也没点名的落盘不得计入本 run：%v", pathsOf(items))
	}
	if artifactByPath(items, "agent-server-g/worktrees/eval-p1/internal/inside.go") == nil {
		t.Fatalf("bash 工作目录之内的落盘仍要检出：%v", pathsOf(items))
	}
}

// TestArtifactsIncludeCommandNamedPathOutsideBashCwd 工作目录之外、但命令文本点名的
// 路径仍是本 run 的产出（`pandoc a.md -o ../dist/out.html` 这类写法）。
func TestArtifactsIncludeCommandNamedPathOutsideBashCwd(t *testing.T) {
	h := newAttrHarness(t)
	ev := h.handler()
	worktree := filepath.Join(h.root, "worktree")
	cmd := `pandoc a.md -o ../out-docs/out.html`

	start := time.Now()
	ev(h.ctx, &events.ToolStart{Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: start, Arguments: `{"command":` + strconv.Quote(cmd) + `}`})
	h.write("out-docs/out.html", "<h1>pandoc</h1>\n")
	ev(h.ctx, &events.ToolResponse{
		Name: "bash", Id: "call-1", RunId: "run-1", Timestamp: time.Now(),
		Arguments: `{"command":` + strconv.Quote(cmd) + `}`,
		Exec:      &core.ExecStatus{ExitCode: 0, Cwd: worktree},
	})

	items := h.settle()
	if artifactByPath(items, "out-docs/out.html") == nil {
		t.Fatalf("命令文本点名的路径必须计入本 run：%v", pathsOf(items))
	}
}
