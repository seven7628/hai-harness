package main

// external_agent_runtime.go — 外部智能体任务运行时。
//
// 一个外部任务 = 一个 ACP 子进程会话，事件复用现有「外部子智能体」模型：
//   TaskStarted(tool_name=external_agent) → AgentStart(task_id=task-xxx, depth=1)
//   → ContentChunk / ReasoningChunk / ToolStart / ToolResponse
//   → AgentEnd + TaskEnd
//
// 不注册进 subagent.Registry：registry 的 OnTaskDone 会把结果注入模型 inbox 并唤醒
// 主循环，其 Interrupt 也无法取消我们的子进程。这里维护自己的 taskID → *externalTask 表。

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/desktop/externalagent"
	"github.com/seven7628/hai-harness/events"
)

// 与 subagent.newTaskID 相同字符集（去歧义 0/o/1/l/i），8 字符 40 bit 熵。
const externalTaskIDAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

const (
	externalTaskListLimit = 20
	externalTaskKeepMax   = 100
)

type externalTask struct {
	id      string
	runID   string
	agentID string
	name    string
	bs      *bridgeSession
	cancel  context.CancelFunc

	mu      sync.Mutex
	status  string
	started time.Time
	seq     uint64
}

func (t *externalTask) setStatus(status string) {
	t.mu.Lock()
	t.status = status
	t.mu.Unlock()
}

func (t *externalTask) currentStatus() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

type externalAgentTaskInfo struct {
	TaskID  string `json:"task_id"`
	AgentID string `json:"agent_id"`
	Name    string `json:"name"`
	Status  string `json:"status"`
}

type externalTaskManager struct {
	mu    sync.Mutex
	tasks map[string]*externalTask
	seq   uint64
}

// per-manager 注册表（包级 map，避免改 manager 结构体；一个桥进程只用一个 manager）。
var (
	externalTaskManagersMu sync.Mutex
	externalTaskManagers   = map[*manager]*externalTaskManager{}
)

func externalTasksFor(m *manager) *externalTaskManager {
	externalTaskManagersMu.Lock()
	defer externalTaskManagersMu.Unlock()
	tm := externalTaskManagers[m]
	if tm == nil {
		tm = &externalTaskManager{tasks: map[string]*externalTask{}}
		externalTaskManagers[m] = tm
	}
	return tm
}

func (tm *externalTaskManager) register(t *externalTask) {
	tm.mu.Lock()
	t.seq = tm.seq + 1
	tm.seq = t.seq
	tm.tasks[t.id] = t
	tm.pruneLocked()
	tm.mu.Unlock()
}

func (tm *externalTaskManager) get(id string) *externalTask {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	return tm.tasks[id]
}

// remove 从活跃表移除（当前保留已结束任务用于 list，测试/未来清理可使用）。
func (tm *externalTaskManager) remove(id string) {
	tm.mu.Lock()
	delete(tm.tasks, id)
	tm.mu.Unlock()
}

// pruneLocked 保留最近 externalTaskKeepMax 个任务，优先淘汰最老的已终态任务。
// 调用方持 tm.mu；锁序固定 tm.mu → t.mu。
func (tm *externalTaskManager) pruneLocked() {
	if len(tm.tasks) <= externalTaskKeepMax {
		return
	}
	finished := make([]*externalTask, 0, len(tm.tasks))
	for _, t := range tm.tasks {
		t.mu.Lock()
		st := t.status
		t.mu.Unlock()
		if st == "completed" || st == "failed" || st == "interrupted" {
			finished = append(finished, t)
		}
	}
	sort.Slice(finished, func(i, j int) bool { return finished[i].started.Before(finished[j].started) })
	for _, t := range finished {
		if len(tm.tasks) <= externalTaskKeepMax {
			break
		}
		delete(tm.tasks, t.id)
	}
}

func (tm *externalTaskManager) list() []externalAgentTaskInfo {
	tm.mu.Lock()
	tasks := make([]*externalTask, 0, len(tm.tasks))
	for _, t := range tm.tasks {
		tasks = append(tasks, t)
	}
	tm.mu.Unlock()
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].started.Equal(tasks[j].started) {
			return tasks[i].seq > tasks[j].seq
		}
		return tasks[i].started.After(tasks[j].started)
	})
	if len(tasks) > externalTaskListLimit {
		tasks = tasks[:externalTaskListLimit]
	}
	out := make([]externalAgentTaskInfo, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, externalAgentTaskInfo{
			TaskID:  t.id,
			AgentID: t.agentID,
			Name:    t.name,
			Status:  t.currentStatus(),
		})
	}
	return out
}

func newExternalTaskID(tm *externalTaskManager) string {
	for i := 0; i < 8; i++ {
		var b [8]byte
		var chars [8]byte
		if _, err := rand.Read(b[:]); err == nil {
			for j := range b {
				chars[j] = externalTaskIDAlphabet[int(b[j])%len(externalTaskIDAlphabet)]
			}
		} else {
			fallback := fmt.Sprintf("%08x", uint32(time.Now().UnixNano()))
			copy(chars[:], fallback)
		}
		id := "task-" + string(chars[:])
		if tm.get(id) == nil {
			return id
		}
	}
	return fmt.Sprintf("task-%08x", uint32(time.Now().UnixNano()))
}

func externalTaskLabel(agentName, title, prompt string) string {
	summary := strings.TrimSpace(title)
	if summary == "" {
		summary = strings.TrimSpace(prompt)
	}
	summary = strings.Join(strings.Fields(summary), " ")
	summary = truncateExternalRunes(summary, 40)
	agentName = strings.TrimSpace(agentName)
	switch {
	case summary == "":
		return agentName
	case agentName == "":
		return summary
	default:
		return agentName + " · " + summary
	}
}

func truncateExternalRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// externalToolState 跟踪一次 ACP tool_call 从 start 到 end 的映射。
type externalToolState struct {
	callID    string
	name      string
	args      string
	content   string
	index     int64
	started   bool
	responded bool
}

type externalTaskRun struct {
	task      *externalTask
	bs        *bridgeSession
	agent     resolvedExternalAgent
	prompt    string
	parentRun string
	runID     string
	taskID    string
	started   time.Time

	finishOnce sync.Once

	// emitMu 串行化「任务事件」与收尾：finish 拿到它后落 finished=true，
	// 之后仍在途的权限/提问回调即便再回来也不得往已收尾的任务里补发事件
	//（否则 Resolved 会落在 TaskEnd 之后，或 UI 停在一张永久审批卡上）。
	emitMu   sync.Mutex
	finished bool

	mu            sync.Mutex
	text          strings.Builder
	reasoning     strings.Builder
	contentIdx    int64
	contentSeq    uint64
	reasoningIdx  int64
	reasoningSeq  uint64
	nextToolIndex int64
	toolFallback  int64
	permFallback  int64
	elicSeq       int64
	tools         map[string]*externalToolState
	toolOrder     []string
	lastUsage     *externalagent.Usage
}

// startExternalTask 同步发出 TaskStarted + AgentStart，然后在后台拉起 ACP 子进程。
func startExternalTask(bs *bridgeSession, agent resolvedExternalAgent, prompt, title string) (*externalTask, error) {
	if bs == nil {
		return nil, errors.New("session unavailable")
	}
	if bs.ctx != nil && bs.ctx.Err() != nil {
		return nil, errors.New("session is closed")
	}
	tm := externalTasksFor(bs.m)
	taskID := newExternalTaskID(tm)
	runID := "extrun-" + taskID
	parentRun := ""
	if bs.s != nil {
		parentRun = bs.s.ActiveRunID()
	}
	if parentRun == "" && bs.reducer != nil {
		parentRun = bs.reducer.LatestRootRunID()
	}
	label := externalTaskLabel(agent.Name, title, prompt)

	baseCtx := context.Background()
	if bs.ctx != nil {
		baseCtx = bs.ctx
	}
	ctx, cancel := context.WithCancel(baseCtx)

	t := &externalTask{
		id: taskID, runID: runID, agentID: agent.ID, name: label,
		bs: bs, cancel: cancel, status: "running", started: time.Now(),
	}
	tm.register(t)

	bs.emit(&events.TaskStarted{
		RunId:     parentRun,
		TaskId:    taskID,
		ToolName:  "external_agent",
		Name:      label,
		Async:     true,
		Status:    "running",
		Timestamp: time.Now(),
		EventType: events.TaskStartedType,
	})
	bs.emit(&events.AgentStart{
		RunId:       runID,
		TaskId:      taskID,
		Name:        label,
		Content:     prompt,
		Model:       agent.Name,
		ParentRunId: parentRun,
		Depth:       1,
		Timestamp:   time.Now(),
		EventType:   events.AgentStartType,
	})

	run := &externalTaskRun{
		task: t, bs: bs, agent: agent, prompt: prompt, parentRun: parentRun,
		runID: runID, taskID: taskID, started: t.started,
		tools: map[string]*externalToolState{},
	}
	go runExternalTask(ctx, cancel, run)
	return t, nil
}

// emit 发一条任务事件：任务已收尾 / 会话已关闭后一律丢弃。
// 会话关闭（stopSession 会关事件日志句柄）后继续 emit 会重新打开 events 文件；
// 收尾后的迟到事件（如取消时才返回的审批结果）则会排在 TaskEnd 之后。
func (r *externalTaskRun) emit(e events.Event) {
	r.emitMu.Lock()
	defer r.emitMu.Unlock()
	if r.finished {
		return
	}
	r.emitRaw(e)
}

func (r *externalTaskRun) emitRaw(e events.Event) {
	if r.bs == nil {
		return
	}
	if r.bs.ctx != nil && r.bs.ctx.Err() != nil {
		return
	}
	r.bs.emit(e)
}

func runExternalTask(ctx context.Context, cancel context.CancelFunc, run *externalTaskRun) {
	defer cancel()
	defer func() {
		if p := recover(); p != nil {
			run.finish(core.FinishReasonError, "failed", fmt.Sprintf("external agent panic: %v", p))
		}
	}()

	spec := externalagent.Spec{
		ID:          run.agent.ID,
		Name:        run.agent.Name,
		Command:     run.agent.Command,
		Args:        append([]string(nil), run.agent.Args...),
		Env:         cloneExternalAgentStringMap(run.agent.Env),
		Workspace:   run.bs.workspace,
		AutoApprove: run.agent.AutoApprove,
	}
	sess, err := externalagent.Start(ctx, spec, externalagent.Handlers{
		OnUpdate:      run.onUpdate,
		OnPermission:  run.onPermission,
		OnElicitation: run.onElicitation,
	})
	if err != nil {
		if ctx.Err() != nil {
			run.finish(core.FinishReasonAbort, "interrupted", "")
			return
		}
		run.finish(core.FinishReasonError, "failed", err.Error())
		return
	}
	sessClosed := false
	// 防御：异常路径（panic 等）也不能把子进程留在后台。
	defer func() {
		if sessClosed {
			return
		}
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = sess.Close(closeCtx)
		closeCancel()
	}()

	res, promptErr := sess.Prompt(ctx, run.prompt)
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = sess.Close(closeCtx)
	closeCancel()
	sessClosed = true

	if ctx.Err() != nil {
		run.finish(core.FinishReasonAbort, "interrupted", "")
		return
	}
	if promptErr != nil {
		run.finish(core.FinishReasonError, "failed", promptErr.Error())
		return
	}
	if res.StopReason == "cancelled" {
		run.finish(core.FinishReasonAbort, "interrupted", "")
		return
	}
	fr := externalFinishReason(res.StopReason)
	run.finish(fr, externalTaskStatusFor(fr), "")
}

func externalFinishReason(stopReason string) core.FinishReason {
	switch stopReason {
	case "max_tokens":
		return core.FinishReasonLength
	case "max_turn_requests":
		return core.FinishReasonMaxIterations
	case "refusal":
		return core.FinishReasonContentFilter
	case "cancelled":
		return core.FinishReasonAbort
	default:
		return core.FinishReasonStop
	}
}

func externalTaskStatusFor(fr core.FinishReason) string {
	switch fr {
	case core.FinishReasonError:
		return "failed"
	case core.FinishReasonAbort:
		return "interrupted"
	default:
		return "completed"
	}
}

func (r *externalTaskRun) finish(fr core.FinishReason, status, errMsg string) {
	r.finishOnce.Do(func() {
		r.task.setStatus(status)
		r.emitMu.Lock()
		defer r.emitMu.Unlock()
		r.finished = true
		r.closeOpenTools("外部智能体未返回该工具的结果（任务结束时仍未收口）")

		r.mu.Lock()
		text := r.text.String()
		reasoning := r.reasoning.String()
		r.mu.Unlock()

		durationMS := time.Since(r.started).Milliseconds()
		ae := &events.AgentEnd{
			Content:      text,
			Reasoning:    reasoning,
			FinishReason: fr,
			RunId:        r.runID,
			Model:        r.agent.Name,
			Timestamp:    time.Now(),
			DurationMS:   durationMS,
			TaskId:       r.taskID,
			ParentRunId:  r.parentRun,
			Depth:        1,
			EventType:    events.AgentEndType,
		}
		if errMsg != "" {
			ae.Error = errMsg
			ae.ErrorKind = "external_error"
		}
		r.emitRaw(ae)
		r.emitRaw(&events.TaskEnd{
			RunId:     r.parentRun,
			TaskId:    r.taskID,
			Status:    status,
			Result:    text,
			Error:     errMsg,
			Timestamp: time.Now(),
			EventType: events.TaskEndType,
		})
	})
}

// closeOpenTools 必须由 finish 在持有 emitMu 时调用（它用 emitRaw 绕过 finished 闸门）。
func (r *externalTaskRun) closeOpenTools(reason string) {
	type pendingTool struct {
		callID, name, args string
		index              int64
	}
	var pending []pendingTool
	r.mu.Lock()
	for _, id := range r.toolOrder {
		st := r.tools[id]
		if st == nil || !st.started || st.responded {
			continue
		}
		st.responded = true
		pending = append(pending, pendingTool{st.callID, st.name, st.args, st.index})
	}
	r.mu.Unlock()
	for _, p := range pending {
		r.emitRaw(&events.ToolResponse{
			RequestId:   "ext-1",
			Index:       p.index,
			Id:          p.callID,
			Name:        p.name,
			RunId:       r.runID,
			AgentTaskId: r.taskID,
			Arguments:   p.args,
			Result:      reason,
			IsError:     true,
			Timestamp:   time.Now(),
			EventType:   events.ToolRunEndType,
		})
	}
}

func (r *externalTaskRun) onUpdate(u externalagent.Update) {
	switch u.Kind {
	case "text":
		if u.Text == "" {
			return
		}
		r.mu.Lock()
		idx := r.contentIdx
		r.contentIdx++
		r.contentSeq++
		seq := r.contentSeq
		r.text.WriteString(u.Text)
		r.mu.Unlock()
		r.emit(&events.ContentChunk{
			RunId:       r.runID,
			AgentTaskId: r.taskID,
			RequestId:   "ext-1",
			Sequence:    seq,
			Index:       idx,
			Content:     u.Text,
			Timestamp:   time.Now(),
			EventType:   events.ContentChunkType,
		})
	case "reasoning":
		if u.Text == "" {
			return
		}
		r.mu.Lock()
		idx := r.reasoningIdx
		r.reasoningIdx++
		r.reasoningSeq++
		seq := r.reasoningSeq
		r.reasoning.WriteString(u.Text)
		r.mu.Unlock()
		r.emit(&events.ReasoningChunk{
			RunId:       r.runID,
			AgentTaskId: r.taskID,
			RequestId:   "ext-1",
			Sequence:    seq,
			Index:       idx,
			Content:     u.Text,
			Timestamp:   time.Now(),
			EventType:   events.ReasoningChunkType,
		})
	case "tool_start":
		r.onToolStart(u)
	case "tool_end":
		r.onToolEnd(u)
	case "usage":
		if u.Usage != nil {
			r.mu.Lock()
			r.lastUsage = u.Usage
			r.mu.Unlock()
		}
	case "plan":
		// P0: plan updates are not projected onto our stable view.
	}
}

func externalAgentToolName(u externalagent.Update) string {
	if n := strings.TrimSpace(u.ToolName); n != "" {
		return n
	}
	if t := strings.TrimSpace(u.ToolTitle); t != "" {
		return t
	}
	if k := strings.TrimSpace(u.ToolKind); k != "" {
		return "external." + k
	}
	return "external.tool"
}

func (r *externalTaskRun) onToolStart(u externalagent.Update) {
	r.mu.Lock()
	toolID := strings.TrimSpace(u.ToolID)
	if toolID == "" {
		r.toolFallback++
		toolID = fmt.Sprintf("call-%d", r.toolFallback)
	}
	callID := "ext-" + r.taskID + "-" + toolID
	name := externalAgentToolName(u)
	args := u.RawInput
	if args == "" {
		args = "{}"
	}
	st := r.tools[toolID]
	if st != nil && st.started {
		if n := strings.TrimSpace(u.ToolName); n != "" {
			st.name = n
		}
		if u.RawInput != "" {
			st.args = u.RawInput
		}
		r.mu.Unlock()
		return
	}
	if st == nil {
		st = &externalToolState{}
		r.tools[toolID] = st
		r.toolOrder = append(r.toolOrder, toolID)
	}
	idx := r.nextToolIndex
	r.nextToolIndex++
	st.callID = callID
	st.name = name
	st.args = args
	if u.Content != "" {
		st.content = u.Content
	}
	st.index = idx
	st.started = true
	r.mu.Unlock()

	r.emit(&events.ToolStart{
		RequestId:   "ext-1",
		Index:       idx,
		Id:          callID,
		Name:        name,
		RunId:       r.runID,
		AgentTaskId: r.taskID,
		Timestamp:   time.Now(),
		Arguments:   args,
		EventType:   events.ToolRunStartType,
	})
}

func (r *externalTaskRun) onToolEnd(u externalagent.Update) {
	status := strings.ToLower(strings.TrimSpace(u.Status))
	// Only a terminal status closes the tool row. ToolCallUpdate omits unchanged
	// fields, so a status-less progress update (or pending/in_progress) must keep
	// the row open and may only stash the latest content.
	terminal := status == "completed" || status == "failed"
	type toolEvent struct {
		callID, name, args string
		index              int64
		isError            bool
	}
	r.mu.Lock()
	toolID := strings.TrimSpace(u.ToolID)
	if toolID == "" {
		for i := len(r.toolOrder) - 1; i >= 0; i-- {
			if st := r.tools[r.toolOrder[i]]; st != nil && !st.responded {
				toolID = r.toolOrder[i]
				break
			}
		}
	}
	if toolID == "" {
		r.toolFallback++
		toolID = fmt.Sprintf("call-%d", r.toolFallback)
	}
	st := r.tools[toolID]
	if !terminal {
		if st != nil {
			if u.Content != "" {
				st.content = u.Content
			}
			if u.RawInput != "" && (st.args == "" || st.args == "{}") {
				st.args = u.RawInput
			}
			if n := strings.TrimSpace(u.ToolName); n != "" && (st.name == "" || strings.HasPrefix(st.name, "external.")) {
				st.name = n
			}
		}
		r.mu.Unlock()
		return
	}
	if st == nil {
		st = &externalToolState{callID: "ext-" + r.taskID + "-" + toolID}
		r.tools[toolID] = st
		r.toolOrder = append(r.toolOrder, toolID)
	}
	if st.responded {
		r.mu.Unlock()
		return
	}
	needStart := !st.started
	if needStart {
		name := strings.TrimSpace(u.ToolName)
		if name == "" {
			name = strings.TrimSpace(u.ToolTitle)
		}
		if name == "" {
			name = strings.TrimSpace(u.ToolKind)
		}
		if name == "" {
			name = "external.tool"
		}
		st.callID = "ext-" + r.taskID + "-" + toolID
		st.name = name
		st.args = u.RawInput
		if st.args == "" {
			st.args = "{}"
		}
		st.index = r.nextToolIndex
		r.nextToolIndex++
		st.started = true
	} else {
		if st.name == "" || strings.HasPrefix(st.name, "external.") {
			if n := strings.TrimSpace(u.ToolName); n != "" {
				st.name = n
			} else if t := strings.TrimSpace(u.ToolTitle); t != "" {
				st.name = t
			}
		}
		if st.args == "" || st.args == "{}" {
			if u.RawInput != "" {
				st.args = u.RawInput
			}
		}
	}
	st.responded = true
	ev := toolEvent{
		callID: st.callID, name: st.name, args: st.args, index: st.index,
		isError: u.IsError || status == "failed",
	}
	result := u.Content
	if result == "" {
		result = st.content // preserve content from an earlier (progress) update
	}
	r.mu.Unlock()

	if needStart {
		r.emit(&events.ToolStart{
			RequestId:   "ext-1",
			Index:       ev.index,
			Id:          ev.callID,
			Name:        ev.name,
			RunId:       r.runID,
			AgentTaskId: r.taskID,
			Timestamp:   time.Now(),
			Arguments:   ev.args,
			EventType:   events.ToolRunStartType,
		})
	}
	r.emit(&events.ToolResponse{
		RequestId:   "ext-1",
		Index:       ev.index,
		Id:          ev.callID,
		Name:        ev.name,
		RunId:       r.runID,
		AgentTaskId: r.taskID,
		Arguments:   ev.args,
		Result:      result,
		IsError:     ev.isError,
		Timestamp:   time.Now(),
		EventType:   events.ToolRunEndType,
	})
}

func (r *externalTaskRun) onPermission(ctx context.Context, req externalagent.PermissionRequest) (externalagent.PermissionDecision, error) {
	if r.agent.AutoApprove {
		return externalagent.PermissionDecision{Allow: true}, nil
	}
	if r.bs == nil || r.bs.s == nil {
		return externalagent.PermissionDecision{Allow: false}, nil
	}
	acpCallID := strings.TrimSpace(req.CallID)
	r.mu.Lock()
	if acpCallID == "" {
		r.permFallback++
		acpCallID = fmt.Sprintf("perm-%d", r.permFallback)
	}
	r.mu.Unlock()
	callID := "ext-" + r.taskID + "-" + acpCallID

	toolLabel := strings.TrimSpace(req.Title)
	if toolLabel == "" {
		toolLabel = strings.TrimSpace(req.Kind)
	}
	if toolLabel == "" {
		toolLabel = acpCallID
	}
	name := "external." + r.agent.ID + "." + toolLabel
	args := req.RawInput
	if args == "" {
		args = "{}"
	}

	// 注册先行：先登记审批通道拿到 wait，再发 ToolApprovalRequested。
	wait, err := r.bs.s.RequestApproval(ctx, core.ToolCall{Id: callID, Name: name, Arguments: args})
	if err != nil {
		// 无审批通道（会话未启用/已关闭/重复 id）→ 直接拒绝，不发无人收口的审批事件。
		logExternalAgent("task %s: approval channel unavailable for %s: %v; denying", r.taskID, callID, err)
		return externalagent.PermissionDecision{Allow: false}, nil
	}
	r.emit(&events.ToolApprovalRequested{
		RunId:       r.runID,
		AgentTaskId: r.taskID,
		Id:          callID,
		Name:        name,
		Arguments:   args,
		Timestamp:   time.Now(),
		EventType:   events.ToolApprovalType,
	})
	approved, werr := wait(ctx)
	decision := events.ApprovalDecisionDenied
	reason := ""
	switch {
	case werr == nil && approved:
		decision = events.ApprovalDecisionApproved
	case werr == nil && !approved:
		decision = events.ApprovalDecisionDenied
	case errors.Is(werr, events.ErrApprovalTimeout):
		decision = events.ApprovalDecisionTimeout
		reason = werr.Error()
	case ctx.Err() != nil || errors.Is(werr, context.Canceled) || errors.Is(werr, context.DeadlineExceeded):
		decision = events.ApprovalDecisionCancelled
		if werr != nil {
			reason = werr.Error()
		}
	default:
		decision = events.ApprovalDecisionDenied
		if werr != nil {
			reason = werr.Error()
		}
	}
	// 与 Requested 成对：任何结局都必须发 Resolved，否则 UI 审批卡永久悬挂。
	// （任务已收尾/会话已关闭时 r.emit 会丢弃它，此时也没有 UI 卡片可悬了。）
	r.emit(&events.ToolApprovalResolved{
		RunId:       r.runID,
		AgentTaskId: r.taskID,
		Id:          callID,
		Name:        name,
		Decision:    decision,
		Reason:      reason,
		Timestamp:   time.Now(),
		EventType:   events.ToolApprovalResolvedType,
	})
	return externalagent.PermissionDecision{Allow: decision == events.ApprovalDecisionApproved}, nil
}
