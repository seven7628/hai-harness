package main

// external_agent_runtime.go — 外部智能体任务运行时（ACP 子进程会话）。
//
// 一个外部任务 = 一条 task-xxx 身份 + 它的 ACP 会话（sessionId）+ 若干轮 Prompt：
//   TaskStarted(tool_name=external_agent) → AgentStart → ContentChunk / ReasoningChunk /
//   ToolStart / ToolResponse → AgentEnd + TaskEnd（与子 agent 同形，UI 任务卡同口径）。
//
// 生命周期与 subagent 的 agent_spawn / agent_send / agent_interrupt / agent_resume 对齐：
//   - start：第一轮 prompt 入队，worker 起 ACP 子进程并 Prompt；
//   - send：运行中的任务把新消息排到队列，当前回合结束后作为下一轮 prompt 送进同一个
//     ACP 会话（task 保持 running，不发 TaskEnd）；
//   - interrupt：取消当前回合（ACP Prompt 会发 session/cancel），收尾为 interrupted；
//   - resume：已结束的任务用同一个 task_id 续跑 —— 重起子进程，Spec.SessionID 让
//     ACP 客户端 session/resume 接回原会话，再送一条新 prompt（重发 TaskStarted 让
//     卡片从终态翻回 running）。bridge 重启后靠磁盘记录 adopt。
//
// 不注册进 subagent.Registry：registry 的 OnTaskDone 会把结果注入模型 inbox 并唤醒
// 主循环，其 Interrupt 也无法取消我们的子进程。这里维护自己的 taskID → *externalTask 表，
// 并由模型侧工具（external_agent*）决定是否把终态结果回注会话（deliverToModel）：
// 渲染层 Composer 发起的任务只走事件/任务卡，不进模型上下文。

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/desktop/externalagent"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/session"
	"github.com/seven7628/hai-harness/subagent"
)

// 与 subagent.newTaskID 相同字符集（去歧义 0/o/1/l/i），8 字符 40 bit 熵。
const externalTaskIDAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

const (
	externalTaskListLimit = 20
	externalTaskKeepMax   = 100
)

// externalResumeDefaultPrompt：external_agent_resume 省略 message 时的续跑指令
// （对齐 agent_resume 的「缺省接着把原任务做完」）。
const externalResumeDefaultPrompt = "Continue the original task from where you stopped. Do not repeat work that is already done; finish what remains."

type externalTask struct {
	id           string
	agentID      string
	name         string
	bs           *bridgeSession
	agent        resolvedExternalAgent
	workspace    string
	title        string
	sessionsRoot string

	mu             sync.Mutex
	status         string // running | interrupting | completed | failed | interrupted
	started        time.Time
	seq            uint64
	acpSessionID   string
	stretches      int
	result         string
	errMsg         string
	pending        []string
	workerActive   bool
	cancel         context.CancelFunc
	parentRun      string
	deliverToModel bool
	current        *externalTaskRun
}

// externalTaskOptions 是 startExternalTask 的可选开关。
type externalTaskOptions struct {
	// DeliverToModel 任务终态把结果作为 task_result 消息回注会话并唤醒 run loop
	//（模型侧工具 external_agent 用）；渲染层 Composer 发起的任务为 false。
	DeliverToModel bool
}

func (t *externalTask) currentStatus() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.status
}

func (t *externalTask) activeRun() *externalTaskRun {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.current
}

func (t *externalTask) parentRunValue() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.parentRun
}

func (t *externalTask) setAgent(a resolvedExternalAgent) {
	t.mu.Lock()
	t.agent = a
	t.mu.Unlock()
}

func (t *externalTask) setDeliverToModel(v bool) {
	t.mu.Lock()
	t.deliverToModel = v
	t.mu.Unlock()
}

func (t *externalTask) acpSessionIDValue() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.acpSessionID
}

func (t *externalTask) setACPSessionID(sid string) {
	if strings.TrimSpace(sid) == "" {
		return
	}
	t.mu.Lock()
	t.acpSessionID = sid
	t.mu.Unlock()
}

// emit 发一条任务级事件（TaskStarted / 结果回注相关的旁路）；会话关闭后一律丢弃。
func (t *externalTask) emit(e events.Event) {
	if t == nil || t.bs == nil {
		return
	}
	if t.bs.ctx != nil && t.bs.ctx.Err() != nil {
		return
	}
	t.bs.emit(e)
}

func (t *externalTask) parentRunNow() string {
	if t == nil || t.bs == nil {
		return ""
	}
	pr := ""
	if t.bs.s != nil {
		pr = t.bs.s.ActiveRunID()
	}
	if pr == "" && t.bs.reducer != nil {
		pr = t.bs.reducer.LatestRootRunID()
	}
	return pr
}

func (t *externalTask) runIDForStretch(n int) string {
	if n <= 1 {
		return "extrun-" + t.id
	}
	return fmt.Sprintf("extrun-%s-r%d", t.id, n)
}

// claimTerminal 原子地把运行状态置为终态（此后 send 一律按终态拒绝）。
func (t *externalTask) claimTerminal(status string) {
	t.mu.Lock()
	t.status = status
	t.cancel = nil
	t.workerActive = false
	t.mu.Unlock()
}

// queueMessage 把新消息投给运行中的外部任务：当前回合结束后作为下一轮 prompt 送进
// 同一个 ACP 会话（task 保持 running，结果在收尾时统一回注）。
func (t *externalTask) queueMessage(message string) error {
	message = strings.TrimSpace(message)
	if message == "" {
		return errors.New("message is required")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	switch t.status {
	case "running":
		t.pending = append(t.pending, message)
		return nil
	case "interrupting":
		return fmt.Errorf("task %s is interrupting — wait for its final interrupted status", t.id)
	default:
		return fmt.Errorf("task %s already finished (%s) — use external_agent_resume to continue it with the same task_id", t.id, t.status)
	}
}

// requestInterrupt 请求停止运行中的任务（幂等：已在 interrupting 由 already=true 表示）。
func (t *externalTask) requestInterrupt() (already bool, err error) {
	t.mu.Lock()
	switch t.status {
	case "completed", "failed", "interrupted":
		st := t.status
		t.mu.Unlock()
		return false, fmt.Errorf("task %s already finished (%s)", t.id, st)
	case "interrupting":
		t.mu.Unlock()
		return true, nil
	}
	t.status = "interrupting"
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return false, nil
}

// resumeWith 恢复一个已结束的外部任务（同 task_id）：清掉上一轮终态并开始新一段运行。
// 需要任务已记录 ACP 会话 id（可 session/resume 接回）；message 空 = 默认续跑指令。
func (t *externalTask) resumeWith(message string) error {
	message = strings.TrimSpace(message)
	if message == "" {
		message = externalResumeDefaultPrompt
	}
	t.mu.Lock()
	switch t.status {
	case "running", "interrupting":
		st := t.status
		t.mu.Unlock()
		return fmt.Errorf("task %s is still %s — use external_agent_send to steer it or external_agent_interrupt to stop it", t.id, st)
	}
	if strings.TrimSpace(t.acpSessionID) == "" {
		t.mu.Unlock()
		return fmt.Errorf("task %s has no recorded ACP session to resume — start a new task instead", t.id)
	}
	t.pending = append(t.pending, message)
	t.mu.Unlock()
	t.startStretch(message)
	return nil
}

// startStretch 开始一段连续运行（首次 start 或一次 resume）：同步发 TaskStarted +
// AgentStart（占位事件先于任何任务内容事件），再起 worker。
func (t *externalTask) startStretch(prompt string) {
	parentRun := t.parentRunNow()
	t.mu.Lock()
	t.stretches++
	stretch := t.stretches
	t.status = "running"
	t.workerActive = true
	t.result = ""
	t.errMsg = ""
	t.parentRun = parentRun
	run := &externalTaskRun{
		task: t, bs: t.bs, agent: t.agent,
		runID:  t.runIDForStretch(stretch),
		taskID: t.id, parentRun: parentRun, started: time.Now(),
		tools: map[string]*externalToolState{},
	}
	t.current = run
	t.mu.Unlock()

	t.emit(&events.TaskStarted{
		RunId:     parentRun,
		TaskId:    t.id,
		ToolName:  "external_agent",
		Name:      t.name,
		Async:     true,
		Status:    "running",
		Timestamp: time.Now(),
		EventType: events.TaskStartedType,
	})
	t.emit(&events.AgentStart{
		RunId:       run.runID,
		TaskId:      t.id,
		Name:        t.name,
		Content:     prompt,
		Model:       t.agent.Name,
		ParentRunId: parentRun,
		Depth:       1,
		Timestamp:   time.Now(),
		EventType:   events.AgentStartType,
	})
	go t.worker(stretch, run)
}

// worker 驱动一段连续运行：按 pending 队列逐轮 Prompt 同一个 ACP 会话。
// 回合正常结束且队列还有消息 → 继续（同一会话，同一 AgentStart/AgentEnd 跨度）；
// 否则收尾为终态并退出。启动/恢复共享同一段逻辑，错误绝不静默。
func (t *externalTask) worker(stretch int, run *externalTaskRun) {
	base := context.Background()
	if t.bs != nil && t.bs.ctx != nil {
		base = t.bs.ctx
	}
	var sess externalagent.Session
	closeSess := func() {
		if sess == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = sess.Close(ctx)
		cancel()
		sess = nil
	}
	defer func() {
		closeSess()
		t.mu.Lock()
		if t.stretches == stretch && t.workerActive {
			t.workerActive = false
			t.cancel = nil
		}
		t.mu.Unlock()
	}()

	handlers := externalagent.Handlers{
		OnUpdate: func(u externalagent.Update) {
			if r := t.activeRun(); r != nil {
				r.onUpdate(u)
			}
		},
		OnPermission: func(ctx context.Context, req externalagent.PermissionRequest) (externalagent.PermissionDecision, error) {
			if r := t.activeRun(); r != nil {
				return r.onPermission(ctx, req)
			}
			return externalagent.PermissionDecision{Allow: false}, nil
		},
		OnElicitation: func(ctx context.Context, req externalagent.ElicitationRequest) (externalagent.ElicitationResponse, error) {
			if r := t.activeRun(); r != nil {
				return r.onElicitation(ctx, req)
			}
			return externalagent.ElicitationResponse{Action: "decline"}, nil
		},
	}

	for {
		t.mu.Lock()
		if t.stretches != stretch || !t.workerActive {
			t.mu.Unlock()
			return
		}
		if t.status != "running" {
			interrupting := t.status == "interrupting"
			t.mu.Unlock()
			if interrupting {
				t.claimTerminal("interrupted")
				t.finishStretch(run, core.FinishReasonAbort, "interrupted", "")
			}
			return
		}
		if len(t.pending) == 0 {
			t.mu.Unlock()
			t.claimTerminal("completed")
			t.finishStretch(run, core.FinishReasonStop, "completed", "")
			return
		}
		msg := t.pending[0]
		t.pending = t.pending[1:]
		t.mu.Unlock()

		if sess == nil {
			spec := externalagent.Spec{
				ID:          t.agent.ID,
				Name:        t.agent.Name,
				Command:     t.agent.Command,
				Args:        append([]string(nil), t.agent.Args...),
				Env:         cloneExternalAgentStringMap(t.agent.Env),
				Workspace:   t.workspace,
				AutoApprove: t.agent.AutoApprove,
				// 非空 = 接回上一次的 ACP 会话（resume）；空 = session/new。
				SessionID: t.acpSessionIDValue(),
			}
			s, err := externalagent.Start(context.Background(), spec, handlers)
			if err != nil {
				status := "failed"
				fr := core.FinishReasonError
				if t.bs != nil && t.bs.ctx != nil && t.bs.ctx.Err() != nil {
					status, fr = "interrupted", core.FinishReasonAbort
				}
				t.claimTerminal(status)
				t.finishStretch(run, fr, status, err.Error())
				return
			}
			sess = s
			if sid := strings.TrimSpace(s.SessionID()); sid != "" {
				t.setACPSessionID(sid)
				t.saveRecord()
			}
			// Start 握手期间可能已被请求停止/会话关闭：不进入 Prompt。
			t.mu.Lock()
			stopNow := t.status == "interrupting" || t.stretches != stretch
			t.mu.Unlock()
			if stopNow {
				closeSess()
				t.claimTerminal("interrupted")
				t.finishStretch(run, core.FinishReasonAbort, "interrupted", "")
				return
			}
		}

		turnCtx, cancel := context.WithCancel(base)
		t.mu.Lock()
		t.cancel = cancel
		t.mu.Unlock()

		res, perr := sess.Prompt(turnCtx, msg)
		turnErr := turnCtx.Err()
		cancel()

		t.mu.Lock()
		t.cancel = nil
		intRequested := t.status == "interrupting"
		t.mu.Unlock()

		switch {
		case intRequested || turnErr != nil || errors.Is(perr, context.Canceled) || errors.Is(perr, context.DeadlineExceeded):
			t.claimTerminal("interrupted")
			t.finishStretch(run, core.FinishReasonAbort, "interrupted", "")
			return
		case perr != nil:
			t.claimTerminal("failed")
			t.finishStretch(run, core.FinishReasonError, "failed", perr.Error())
			return
		case res.StopReason == "cancelled":
			t.claimTerminal("interrupted")
			t.finishStretch(run, core.FinishReasonAbort, "interrupted", "")
			return
		}

		// 本轮正常结束（end_turn 等）：队列里还有消息且状态仍 running → 继续同一 ACP 会话；
		// 否则原子地占住终态（此后 send 一律被拒绝）再收尾。
		fr := externalFinishReason(res.StopReason)
		t.mu.Lock()
		if res.StopReason == "end_turn" && len(t.pending) > 0 && t.status == "running" {
			t.mu.Unlock()
			continue
		}
		status := externalTaskStatusFor(fr)
		t.status = status
		t.cancel = nil
		t.workerActive = false
		if len(t.pending) > 0 {
			logExternalAgent("task %s finished (%s) with %d queued message(s) not delivered", t.id, status, len(t.pending))
			t.pending = nil
		}
		t.mu.Unlock()

		t.finishStretch(run, fr, status, "")
		return
	}
}

// finishStretch 收尾一段运行：落状态/落盘、让本段 run 发 AgentEnd + TaskEnd（任务卡
// 收敛），再按 deliverToModel 决定是否把结果回注会话并唤醒 run loop。
func (t *externalTask) finishStretch(run *externalTaskRun, fr core.FinishReason, status, errMsg string) {
	var text string
	if run != nil {
		run.mu.Lock()
		text = run.text.String()
		run.mu.Unlock()
	}
	t.mu.Lock()
	t.status = status
	t.result = text
	t.errMsg = errMsg
	t.workerActive = false
	t.mu.Unlock()
	t.saveRecord()
	if run != nil {
		run.finish(fr, status, errMsg)
	}
	t.deliverResult(text, status, errMsg)
}

// deliverResult 把模型侧工具发起的任务终态回注会话（task_result 消息 +
// TaskResultDelivered 事件），随后唤醒 run loop 取走结果续跑。语音会话先走语音
// 汇报轮（与子 agent OnTaskDone 同口径，见 main.go reg.SetOnTaskDone）。
func (t *externalTask) deliverResult(text, status, errMsg string) {
	if !t.deliverToModel || t.bs == nil || t.bs.s == nil {
		return
	}
	var err error
	if errMsg != "" {
		err = errors.New(errMsg)
	}
	if t.bs.reportTaskResultToVoice(t.id, t.name, text, status, core.Usage{}, err) {
		return
	}
	if perr := t.bs.s.PushTaskResultUsage(t.id, t.name, text, status, core.Usage{}, err); perr != nil {
		fmt.Fprintf(os.Stderr, "✗ push external task result %s: %v\n", t.id, perr)
	}
	t.bs.wakeRun()
}

// ── 磁盘记录（恢复 / 列表） ──────────────────────────────────────────────

// externalTaskRecord 是外部任务的磁盘记录：ACP 会话本身由 agent 那边持久
// （dsh 把会话存在自己的目录），我们只记住 task_id ↔ agent ↔ ACP sessionId。
type externalTaskRecord struct {
	TaskID       string `json:"task_id"`
	AgentID      string `json:"agent_id"`
	Name         string `json:"name"`
	Title        string `json:"title,omitempty"`
	ACPSessionID string `json:"acp_session_id,omitempty"`
	Status       string `json:"status"`
	Result       string `json:"result,omitempty"`
	Error        string `json:"error,omitempty"`
	StartedAt    int64  `json:"started_at"`
	UpdatedAt    int64  `json:"updated_at"`
}

// externalTaskRecordPath 布局：<sessionsRoot>/<sid>/external-agents/<taskID>.json。
// taskID / sid 都强校验（防路径穿越，与 journalPathFor 同一道保险）。
func externalTaskRecordPath(sessionsRoot, sid, taskID string) (string, error) {
	if strings.TrimSpace(sessionsRoot) == "" {
		return "", errors.New("no sessions root")
	}
	if !subagent.ValidTaskID(taskID) {
		return "", fmt.Errorf("invalid task id %q", taskID)
	}
	if err := session.ValidateSessionID(sid); err != nil {
		return "", err
	}
	return filepath.Join(sessionsRoot, sid, "external-agents", taskID+".json"), nil
}

func (t *externalTask) recordPath() (string, error) {
	sid := ""
	if t.bs != nil {
		sid = t.bs.id
	}
	return externalTaskRecordPath(t.sessionsRoot, sid, t.id)
}

func (t *externalTask) saveRecord() {
	path, err := t.recordPath()
	if err != nil || path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	t.mu.Lock()
	rec := externalTaskRecord{
		TaskID:       t.id,
		AgentID:      t.agentID,
		Name:         t.name,
		Title:        t.title,
		ACPSessionID: t.acpSessionID,
		Status:       t.status,
		Result:       t.result,
		Error:        t.errMsg,
		StartedAt:    t.started.UnixMilli(),
		UpdatedAt:    time.Now().UnixMilli(),
	}
	t.mu.Unlock()
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// externalTaskRecordsForSession 读出本会话目录下所有任务记录（列表/恢复用）。
func externalTaskRecordsForSession(sessionsRoot, sid string) []externalTaskRecord {
	if strings.TrimSpace(sessionsRoot) == "" {
		return nil
	}
	if err := session.ValidateSessionID(sid); err != nil {
		return nil
	}
	dir := filepath.Join(sessionsRoot, sid, "external-agents")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]externalTaskRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			continue
		}
		var rec externalTaskRecord
		if json.Unmarshal(raw, &rec) != nil || rec.TaskID == "" {
			continue
		}
		out = append(out, rec)
	}
	return out
}

// adoptExternalTask 读磁盘记录重建任务对象（bridge 重启后的 resume / list 用）。
func adoptExternalTask(bs *bridgeSession, taskID string) (*externalTask, error) {
	if bs == nil {
		return nil, errors.New("session unavailable")
	}
	ws := bs.runtime
	if ws == nil {
		return nil, errors.New("session runtime unavailable")
	}
	path, err := externalTaskRecordPath(ws.sessionsRoot(), bs.id, taskID)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("no external task record for %s", taskID)
	}
	var rec externalTaskRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("bad external task record %s: %w", taskID, err)
	}
	agent, ok := resolveExternalAgent(rec.AgentID)
	if !ok {
		return nil, fmt.Errorf("external agent %q for task %s is no longer configured", rec.AgentID, taskID)
	}
	name := rec.Name
	if strings.TrimSpace(name) == "" {
		name = externalTaskLabel(agent.Name, rec.Title, "")
	}
	t := &externalTask{
		id:             taskID,
		agentID:        rec.AgentID,
		name:           name,
		bs:             bs,
		agent:          agent,
		workspace:      bs.workspace,
		title:          rec.Title,
		sessionsRoot:   ws.sessionsRoot(),
		status:         rec.Status,
		started:        time.UnixMilli(rec.StartedAt),
		acpSessionID:   rec.ACPSessionID,
		result:         rec.Result,
		errMsg:         rec.Error,
		deliverToModel: true,
	}
	externalTasksFor(bs.m).register(t)
	return t, nil
}

// ── 管理器 ────────────────────────────────────────────────────────────────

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

// all 返回当前表里的任务对象（列表工具按会话过滤用）。
func (tm *externalTaskManager) all() []*externalTask {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	out := make([]*externalTask, 0, len(tm.tasks))
	for _, t := range tm.tasks {
		out = append(out, t)
	}
	return out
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

// startExternalTask 登记任务（TaskStarted + AgentStart 由 startStretch 同步发出），
// 然后在后台拉起 ACP 子进程。
func startExternalTask(bs *bridgeSession, agent resolvedExternalAgent, prompt, title string, opts externalTaskOptions) (*externalTask, error) {
	if bs == nil {
		return nil, errors.New("session unavailable")
	}
	if bs.ctx != nil && bs.ctx.Err() != nil {
		return nil, errors.New("session is closed")
	}
	tm := externalTasksFor(bs.m)
	taskID := newExternalTaskID(tm)
	label := externalTaskLabel(agent.Name, title, prompt)
	sessionsRoot := ""
	if ws := bs.runtime; ws != nil {
		sessionsRoot = ws.sessionsRoot()
	}
	t := &externalTask{
		id:             taskID,
		agentID:        agent.ID,
		name:           label,
		bs:             bs,
		agent:          agent,
		workspace:      bs.workspace,
		title:          title,
		sessionsRoot:   sessionsRoot,
		status:         "running",
		started:        time.Now(),
		deliverToModel: opts.DeliverToModel,
		pending:        []string{prompt},
	}
	tm.register(t)
	t.saveRecord()
	t.startStretch(prompt)
	return t, nil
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
