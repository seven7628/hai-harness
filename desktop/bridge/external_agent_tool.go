package main

// external_agent_tool.go — 外部智能体（ACP）的模型侧工具。
//
// 与子 agent 的 agent_spawn / agent_send / agent_interrupt / agent_resume / TaskList
// 一一对应，只是外部智能体走 ACP（desktop/externalagent）且由 bridge 自己管任务表：
//
//	external_agent           派发任务（异步，立即返回 task_id；终态结果回注 inbox）
//	external_agent_send      给运行中的任务追加消息（当前回合结束后送进同一 ACP 会话）
//	external_agent_interrupt 停止运行中的任务（cancel → interrupted）
//	external_agent_resume    用同一个 task_id 续跑已结束的任务（ACP session/resume）
//	external_agent_list      列出已启用的外部智能体 + 本会话的外部任务
//
// 注册条件是「设置里至少启用了一个外部智能体」（registerExternalAgentTools）：
// 没启用 = 零常驻 schema。schema 字节稳定（不含启用清单 / cwd / 计数），动态清单
// 只出现在工具结果里 —— tools 段是 provider 前缀缓存的第一段。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/desktop/externalagent"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/tools"
)

// enabledExternalAgentsForTool 返回已启用且配了启动命令的外部智能体（内置目录在前、
// 自定义按 id 排序，与设置页清单同序）。
func enabledExternalAgentsForTool() []resolvedExternalAgent {
	settings := loadExternalAgentSettings()
	builtinIDs := map[string]bool{}
	out := make([]resolvedExternalAgent, 0, len(settings)+len(externalagent.BuiltinCatalog()))
	for _, entry := range externalagent.BuiltinCatalog() {
		builtinIDs[entry.ID] = true
		if r, ok := resolveExternalAgentWith(entry.ID, settings); ok && r.Enabled && strings.TrimSpace(r.Command) != "" {
			out = append(out, r)
		}
	}
	ids := make([]string, 0, len(settings))
	for id := range settings {
		if !builtinIDs[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		if r, ok := resolveExternalAgentWith(id, settings); ok && r.Enabled && strings.TrimSpace(r.Command) != "" {
			out = append(out, r)
		}
	}
	return out
}

func hasEnabledExternalAgent() bool { return len(enabledExternalAgentsForTool()) > 0 }

// selectExternalAgentForTool 解析 agent_id：省略时要求「唯一启用者」；多个启用者
// 明确报候选（让模型调用 external_agent_list 后重试），绝不猜。
func selectExternalAgentForTool(agentID string) (resolvedExternalAgent, error) {
	enabled := enabledExternalAgentsForTool()
	if len(enabled) == 0 {
		return resolvedExternalAgent{}, errors.New("no external agent is enabled — enable one in Settings → External agents (外部智能体) first")
	}
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		if len(enabled) == 1 {
			return enabled[0], nil
		}
		ids := make([]string, 0, len(enabled))
		for _, a := range enabled {
			ids = append(ids, a.ID)
		}
		return resolvedExternalAgent{}, fmt.Errorf("multiple external agents are enabled (%s) — call external_agent_list and pass agent_id", strings.Join(ids, ", "))
	}
	for _, a := range enabled {
		if a.ID == agentID {
			return a, nil
		}
	}
	if _, ok := resolveExternalAgent(agentID); ok {
		return resolvedExternalAgent{}, fmt.Errorf("external agent %q is not enabled — enable it in Settings → External agents", agentID)
	}
	return resolvedExternalAgent{}, fmt.Errorf("unknown external agent %q — call external_agent_list to see enabled agents", agentID)
}

// externalAgentToolBase 是五个工具共用的会话锚（workspace + sid）。运行期按需查
// bridgeSession（create 期间 bs 尚未入表，构造期持有指针会拿到 nil）。
type externalAgentToolBase struct {
	m         *manager
	workspace string
	sid       string
}

func (b externalAgentToolBase) session() *bridgeSession {
	if b.m == nil {
		return nil
	}
	return b.m.get(b.workspace, b.sid)
}

// taskForSession 取本会话名下的外部任务（找不到返回 nil，不跨会话借任务）。
func (b externalAgentToolBase) taskForSession(taskID string) *externalTask {
	t := externalTasksFor(b.m).get(strings.TrimSpace(taskID))
	if t == nil || t.bs == nil {
		return nil
	}
	if t.bs.id != b.sid || t.bs.workspace != b.workspace {
		return nil
	}
	return t
}

// ── external_agent（派发） ────────────────────────────────────────────────

const externalAgentSpawnDesc = `Dispatch a task to an enabled external coding agent (ACP — e.g. DSH, Codex, Claude Code; configure them in Settings → External agents).
It runs in the background and this call returns immediately with a task_id (status "started"). The external agent CANNOT see this conversation, so prompt must be a complete, self-contained task brief (role, goal, constraints, steps, output). Its final answer is pushed back later as a task_result message — do not wait, poll, or dispatch the same task twice.
Omit agent_id when exactly one external agent is enabled; otherwise call external_agent_list first and pass one of the enabled ids. Continue a finished task with external_agent_resume (same task_id); steer a running one with external_agent_send; stop it with external_agent_interrupt.`

type externalAgentSpawnArgs struct {
	AgentID string `json:"agent_id"`
	Prompt  string `json:"prompt"`
	Title   string `json:"title"`
}

type externalAgentSpawnTool struct{ externalAgentToolBase }

func (t *externalAgentSpawnTool) Name() string        { return "external_agent" }
func (t *externalAgentSpawnTool) Description() string { return externalAgentSpawnDesc }
func (t *externalAgentSpawnTool) CanParallel() bool   { return false }

func (t *externalAgentSpawnTool) Parameters() any {
	return tools.Obj(map[string]any{
		"prompt": tools.Str("Complete, self-contained task brief for the external agent (it cannot see this conversation)."),
		"agent_id": map[string]any{
			"type":        "string",
			"description": "Enabled external agent id (see external_agent_list). May be omitted when exactly one external agent is enabled.",
		},
		"title": map[string]any{
			"type":        "string",
			"maxLength":   40,
			"description": "Optional short label (max 40 chars) for the task card; derived from the prompt when omitted.",
		},
	}, "prompt")
}

func (t *externalAgentSpawnTool) ValidParams(_ context.Context, _, arguments string) error {
	var a externalAgentSpawnArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return fmt.Errorf("external_agent: %w", err)
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return fmt.Errorf("external_agent: prompt is required (a complete, self-contained task brief)")
	}
	if len([]rune(strings.TrimSpace(a.Title))) > 40 {
		return fmt.Errorf("external_agent: title too long (max 40 chars)")
	}
	return nil
}

func (t *externalAgentSpawnTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}

func (t *externalAgentSpawnTool) AfterCall(context.Context, core.ToolCall) {}

func (t *externalAgentSpawnTool) Call(_ context.Context, _, arguments string) (string, error) {
	var a externalAgentSpawnArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.Prompt) == "" {
		return "", errors.New("external_agent: prompt is required (a complete, self-contained task brief)")
	}
	bs := t.session()
	if bs == nil {
		return "", errors.New("external_agent: session unavailable")
	}
	agent, err := selectExternalAgentForTool(a.AgentID)
	if err != nil {
		return "", fmt.Errorf("external_agent: %w", err)
	}
	installed, _, derr := externalagent.Detect(agent.Command)
	if derr != nil {
		return "", fmt.Errorf("external_agent: 检测命令 %q 失败: %v", agent.Command, derr)
	}
	if !installed {
		return "", fmt.Errorf("external_agent: %s 的启动命令不可用: %s（已查 PATH 与 ~/.local/bin 等常见目录）", agent.ID, agent.Command)
	}
	task, err := startExternalTask(bs, agent, strings.TrimSpace(a.Prompt), strings.TrimSpace(a.Title), externalTaskOptions{DeliverToModel: true})
	if err != nil {
		return "", fmt.Errorf("external_agent: %w", err)
	}
	return jsonResult(map[string]any{
		"status":   "started",
		"task_id":  task.id,
		"agent_id": task.agentID,
		"name":     task.name,
		"note":     "runs in the background; its final result will arrive later as a task_result message. Use external_agent_send / external_agent_interrupt / external_agent_resume with this task_id.",
	}), nil
}

// ── external_agent_send（给运行中的任务发消息） ────────────────────────────

const externalAgentSendDesc = `Send a follow-up message TO a RUNNING external agent task (one-way).
The ACP agent cannot be steered mid-turn: the message is queued and delivered as the next prompt in the same ACP session as soon as the current turn ends; the task stays running and its final result is pushed back automatically when it finishes.
Only works on a RUNNING task: for a finished task use external_agent_resume (with the same task_id); for a failed/dispatch error start a new task with external_agent.`

type externalAgentSendArgs struct {
	TaskID  string `json:"task_id"`
	Message string `json:"message"`
}

type externalAgentSendTool struct{ externalAgentToolBase }

func (t *externalAgentSendTool) Name() string        { return "external_agent_send" }
func (t *externalAgentSendTool) Description() string { return externalAgentSendDesc }
func (t *externalAgentSendTool) CanParallel() bool   { return true }

func (t *externalAgentSendTool) Parameters() any {
	return tools.Obj(map[string]any{
		"task_id": tools.Str("External agent task id (task-XXXXXXXX, from external_agent / external_agent_list)"),
		"message": tools.Str("Message to deliver to the running external agent task"),
	}, "task_id", "message")
}

func (t *externalAgentSendTool) ValidParams(_ context.Context, _, arguments string) error {
	var a externalAgentSendArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return fmt.Errorf("external_agent_send: %w", err)
	}
	if strings.TrimSpace(a.TaskID) == "" || strings.TrimSpace(a.Message) == "" {
		return fmt.Errorf("external_agent_send: task_id and message are required")
	}
	return nil
}

func (t *externalAgentSendTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}

func (t *externalAgentSendTool) AfterCall(context.Context, core.ToolCall) {}

func (t *externalAgentSendTool) Call(_ context.Context, _, arguments string) (string, error) {
	var a externalAgentSendArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.TaskID) == "" || strings.TrimSpace(a.Message) == "" {
		return "", errors.New("external_agent_send: task_id and message are required")
	}
	task := t.taskForSession(a.TaskID)
	if task == nil {
		return "", fmt.Errorf("external_agent_send: no external task %s in this session — check external_agent_list", strings.TrimSpace(a.TaskID))
	}
	msg := strings.TrimSpace(a.Message)
	if err := task.queueMessage(msg); err != nil {
		return "", fmt.Errorf("external_agent_send: %w", err)
	}
	// TaskMessage 事件（与 agent_send 同一审计口径：谁在什么时机发了什么）。
	if bs := t.session(); bs != nil && task.parentRunValue() != "" {
		bs.emit(&events.TaskMessage{
			RunId:     task.parentRunValue(),
			TaskId:    task.id,
			Message:   msg,
			Timestamp: time.Now(),
			EventType: events.TaskMessageType,
		})
	}
	return jsonResult(map[string]any{
		"task_id": task.id,
		"status":  "queued",
		"note":    "delivered to the external agent as the next prompt after its current turn ends; the final result will be pushed back as a task_result message.",
	}), nil
}

// ── external_agent_interrupt（停止） ───────────────────────────────────────

const externalAgentInterruptDesc = `Request interruption of a RUNNING external agent task: the current ACP turn is cancelled (session/cancel) and the task ends with status "interrupted". A successful call means the request was accepted (status "interrupting"); the final interrupted status is pushed back automatically to whoever delegated the task. Interruption is not a failure, but the task is not completed. Use external_agent_resume with the same task_id to continue it later.`

type externalAgentTaskArgs struct {
	TaskID string `json:"task_id"`
}

type externalAgentInterruptTool struct{ externalAgentToolBase }

func (t *externalAgentInterruptTool) Name() string        { return "external_agent_interrupt" }
func (t *externalAgentInterruptTool) Description() string { return externalAgentInterruptDesc }
func (t *externalAgentInterruptTool) CanParallel() bool   { return true }

func (t *externalAgentInterruptTool) Parameters() any {
	return tools.Obj(map[string]any{
		"task_id": tools.Str("External agent task id (task-XXXXXXXX)"),
	}, "task_id")
}

func (t *externalAgentInterruptTool) ValidParams(_ context.Context, _, arguments string) error {
	var a externalAgentTaskArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return fmt.Errorf("external_agent_interrupt: %w", err)
	}
	if strings.TrimSpace(a.TaskID) == "" {
		return fmt.Errorf("external_agent_interrupt: task_id is required")
	}
	return nil
}

func (t *externalAgentInterruptTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}

func (t *externalAgentInterruptTool) AfterCall(context.Context, core.ToolCall) {}

func (t *externalAgentInterruptTool) Call(_ context.Context, _, arguments string) (string, error) {
	var a externalAgentTaskArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return "", err
	}
	if strings.TrimSpace(a.TaskID) == "" {
		return "", errors.New("external_agent_interrupt: task_id is required")
	}
	task := t.taskForSession(a.TaskID)
	if task == nil {
		return "", fmt.Errorf("external_agent_interrupt: no external task %s in this session — check external_agent_list", strings.TrimSpace(a.TaskID))
	}
	if _, err := task.requestInterrupt(); err != nil {
		return "", fmt.Errorf("external_agent_interrupt: %w", err)
	}
	return jsonResult(map[string]any{
		"task_id": task.id,
		"status":  "interrupting",
		"message": "interrupt request accepted; final interrupted status will be pushed back automatically to whoever delegated the task",
	}), nil
}

// ── external_agent_resume（恢复已结束的任务） ──────────────────────────────

const externalAgentResumeDesc = `Resume a FINISHED external agent task (same task_id) and continue its ACP conversation — the agent reopens its own persisted session (ACP session/resume), so it keeps the full prior context instead of a summary.
Use when a task was interrupted, failed, or after a bridge restart; check its result first and do not resume work that already delivered the right answer. Cannot resume a running task (use external_agent_send / external_agent_interrupt). The message is delivered as the next prompt; omit it to continue the original task. The result is pushed back automatically; the task keeps its id.`

type externalAgentResumeArgs struct {
	TaskID  string `json:"task_id"`
	Message string `json:"message"`
}

type externalAgentResumeTool struct{ externalAgentToolBase }

func (t *externalAgentResumeTool) Name() string        { return "external_agent_resume" }
func (t *externalAgentResumeTool) Description() string { return externalAgentResumeDesc }
func (t *externalAgentResumeTool) CanParallel() bool   { return false }

func (t *externalAgentResumeTool) Parameters() any {
	return tools.Obj(map[string]any{
		"task_id": tools.Str("Finished external task id (task-XXXXXXXX, from external_agent / external_agent_list)"),
		"message": map[string]any{
			"type":        "string",
			"description": "Optional message/prompt for this continuation; omit to continue the original task.",
		},
	}, "task_id")
}

func (t *externalAgentResumeTool) ValidParams(_ context.Context, _, arguments string) error {
	var a externalAgentResumeArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return fmt.Errorf("external_agent_resume: %w", err)
	}
	if strings.TrimSpace(a.TaskID) == "" {
		return fmt.Errorf("external_agent_resume: task_id is required")
	}
	return nil
}

func (t *externalAgentResumeTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}

func (t *externalAgentResumeTool) AfterCall(context.Context, core.ToolCall) {}

func (t *externalAgentResumeTool) Call(_ context.Context, _, arguments string) (string, error) {
	var a externalAgentResumeArgs
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return "", err
	}
	taskID := strings.TrimSpace(a.TaskID)
	if taskID == "" {
		return "", errors.New("external_agent_resume: task_id is required")
	}
	bs := t.session()
	if bs == nil {
		return "", errors.New("external_agent_resume: session unavailable")
	}
	task := t.taskForSession(taskID)
	if task == nil {
		// bridge 重启后内存表是空的：按磁盘记录 adopt（记录里有 ACP 会话 id）。
		adopted, err := adoptExternalTask(bs, taskID)
		if err != nil {
			return "", fmt.Errorf("external_agent_resume: %w — check external_agent_list", err)
		}
		task = adopted
	}
	if agent, ok := resolveExternalAgent(task.agentID); ok {
		if !agent.Enabled {
			return "", fmt.Errorf("external_agent_resume: external agent %q is not enabled — enable it in Settings → External agents first", task.agentID)
		}
		task.setAgent(agent)
	}
	task.setDeliverToModel(true)
	if err := task.resumeWith(a.Message); err != nil {
		return "", fmt.Errorf("external_agent_resume: %w", err)
	}
	return jsonResult(map[string]any{
		"status":   "resumed",
		"task_id":  task.id,
		"agent_id": task.agentID,
		"note":     "the task is running again in the background; its final result will be pushed back as a task_result message.",
	}), nil
}

// ── external_agent_list（清单） ────────────────────────────────────────────

const externalAgentListDesc = `List the enabled external agents (id, name) and the external agent tasks of this session (task_id, agent_id, name, status; resumable=true means the task has an ACP session that external_agent_resume can reopen).
Use it to pick an agent_id for external_agent, or to recover a task_id for external_agent_send / external_agent_interrupt / external_agent_resume.`

type externalAgentListTool struct{ externalAgentToolBase }

func (t *externalAgentListTool) Name() string        { return "external_agent_list" }
func (t *externalAgentListTool) Description() string { return externalAgentListDesc }
func (t *externalAgentListTool) CanParallel() bool   { return true }
func (t *externalAgentListTool) Parameters() any     { return tools.Obj(map[string]any{}) }

func (t *externalAgentListTool) ValidParams(context.Context, string, string) error { return nil }

func (t *externalAgentListTool) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}

func (t *externalAgentListTool) AfterCall(context.Context, core.ToolCall) {}

func (t *externalAgentListTool) Call(_ context.Context, _, _ string) (string, error) {
	bs := t.session()
	if bs == nil {
		return "", errors.New("external_agent_list: session unavailable")
	}
	agents := make([]map[string]any, 0, 4)
	for _, a := range enabledExternalAgentsForTool() {
		agents = append(agents, map[string]any{
			"id":          a.ID,
			"name":        a.Name,
			"description": a.Description,
		})
	}

	type taskRow struct {
		TaskID    string `json:"task_id"`
		AgentID   string `json:"agent_id"`
		Name      string `json:"name"`
		Status    string `json:"status"`
		Resumable bool   `json:"resumable,omitempty"`
		startedAt int64
	}
	rows := map[string]taskRow{}
	for _, task := range externalTasksFor(t.m).all() {
		if task.bs == nil || task.bs.id != t.sid || task.bs.workspace != t.workspace {
			continue
		}
		task.mu.Lock()
		row := taskRow{
			TaskID: task.id, AgentID: task.agentID, Name: task.name, Status: task.status,
			Resumable: strings.TrimSpace(task.acpSessionID) != "" && task.status != "running" && task.status != "interrupting",
			startedAt: task.started.UnixMilli(),
		}
		task.mu.Unlock()
		rows[task.id] = row
	}
	// 磁盘记录补全（bridge 重启后内存表是空的）：内存里有的一致状态优先。
	sessionsRoot := ""
	if ws := bs.runtime; ws != nil {
		sessionsRoot = ws.sessionsRoot()
	}
	for _, rec := range externalTaskRecordsForSession(sessionsRoot, t.sid) {
		if _, ok := rows[rec.TaskID]; ok {
			continue
		}
		rows[rec.TaskID] = taskRow{
			TaskID: rec.TaskID, AgentID: rec.AgentID, Name: rec.Name, Status: rec.Status,
			Resumable: strings.TrimSpace(rec.ACPSessionID) != "" && rec.Status != "running" && rec.Status != "interrupting",
			startedAt: rec.UpdatedAt,
		}
	}
	tasks := make([]taskRow, 0, len(rows))
	for _, r := range rows {
		tasks = append(tasks, r)
	}
	sort.Slice(tasks, func(i, j int) bool {
		if tasks[i].startedAt != tasks[j].startedAt {
			return tasks[i].startedAt > tasks[j].startedAt
		}
		return tasks[i].TaskID < tasks[j].TaskID
	})
	// 不把内部排序字段写进结果。
	clean := make([]map[string]any, 0, len(tasks))
	for _, r := range tasks {
		m := map[string]any{"task_id": r.TaskID, "agent_id": r.AgentID, "name": r.Name, "status": r.Status}
		if r.Resumable {
			m["resumable"] = true
		}
		clean = append(clean, m)
	}
	return jsonResult(map[string]any{"agents": agents, "tasks": clean}), nil
}

func jsonResult(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// registerExternalAgentTools 注册外部智能体模型侧工具（仅当至少启用了一个外部
// 智能体；未启用 = 零常驻 schema）。每次 buildLoop / rebuildLoop 都要重新注册
// （引擎换代后工具必须重新挂上）。
func (m *manager) registerExternalAgentTools(eng *tools.Engine, workspace, sid string) {
	if m == nil || eng == nil || !hasEnabledExternalAgent() {
		return
	}
	base := externalAgentToolBase{m: m, workspace: workspace, sid: sid}
	ctx := context.Background()
	eng.RegisterTool(ctx, &externalAgentSpawnTool{base})
	eng.RegisterTool(ctx, &externalAgentSendTool{base})
	eng.RegisterTool(ctx, &externalAgentInterruptTool{base})
	eng.RegisterTool(ctx, &externalAgentResumeTool{base})
	eng.RegisterTool(ctx, &externalAgentListTool{base})
}
