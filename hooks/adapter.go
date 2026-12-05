package hooks

import (
	"context"
	"encoding/json"
	"path/filepath"
	"time"

	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/owner"
)

// Dispatcher 是产品与内核之间的唯一入口：把外部命令 hook 适配成内核的
// events.ToolHooks（全部钩子就位），宿主只需一行：
//
//	session.WithHooks(dispatcher.ToolHooks(workspace, sessionID))
//
// 各事件的派发点（内核侧）：
//   - PreToolUse        agents/agent_loop.go（模式过滤后、审批前；可 Block / 改写入参）
//   - PostToolUse       agents/agent_loop.go runTools 尾部（逐工具，注入进结果文本）
//   - PostToolBatch     agents/agent_loop.go（批级回调）
//   - PreCompact        agents/agent_loop.go（注入压缩输入）
//   - Stop              agents/agent_loop.go（收尾门控，截断判定之前，带 8 次上限）
//   - SessionStart      session/session.go（每会话一次 → system 层注入）
//   - UserPromptSubmit  session/session.go Ask（注入本轮 user 消息 / 可拒绝输入）
//   - PermissionRequest/Denied agents/permission.go（审批闸门）
//   - TaskCreated/Completed subagent/subagent.go（仅后台 SubAgent 任务）
//   - UserPromptExpansion agents/commands.go（命令展开前）
//   - FileChanged       session/file_watch.go（workspace 字面文件名，强制异步）
type Dispatcher struct {
	runner   *Runner
	warn     func(name, message string)
	observer func(events.Event) // hook 生命周期事件（hook_run_start/end）出口
}

// NewDispatcher 构造派发器；warn 由产品注入（建议转成 events.ToolHookWarning）。
func NewDispatcher(cfg *Config, trust *TrustStore, warn func(name, message string)) *Dispatcher {
	d := &Dispatcher{warn: warn}
	d.runner = NewRunner(cfg, trust, d.emitRun)
	d.runner.SetStartObserver(d.emitStart)
	return d
}

// SetObserver 注入事件出口（hook_run_start / hook_run_end）。
// 与 warn 分开：warn 是异常通道，observer 是可观测通道（正常执行也发）。
func (d *Dispatcher) SetObserver(fn func(events.Event)) *Dispatcher {
	if d != nil {
		d.observer = fn
	}
	return d
}

// SetAsyncSink 注入 async 结果回调（宿主回注对话 / 发事件）。
func (d *Dispatcher) SetAsyncSink(fn func(AsyncResult)) *Dispatcher {
	if d != nil {
		d.runner.SetAsyncSink(fn)
	}
	return d
}

// Close 取消在途 async（会话关闭时调用）。
func (d *Dispatcher) Close() {
	if d != nil {
		d.runner.Close()
	}
}

// Runner 暴露只读的执行器（测试与干跑命令用）。
func (d *Dispatcher) Runner() *Runner { return d.runner }

// SetConfig 热替换配置：**下一次派发**生效（v2 契约）。
//
// 为什么不是重建 Dispatcher：一个会话长期持有一个 Dispatcher，在途的
// async hook 结果要回到同一个会话/同一个结果回调；重建会把它们变成孤儿。
// 一次派发内部 Runner 只 Load 一次配置，不会新旧混用。
func (d *Dispatcher) SetConfig(cfg *Config) int64 {
	if d == nil || d.runner == nil {
		return 0
	}
	return d.runner.SetConfig(cfg)
}

// Rev 当前配置版本（进 HookRun / hook_run_end，排查「为什么这次被拦」）。
func (d *Dispatcher) Rev() int64 {
	if d == nil || d.runner == nil {
		return 0
	}
	return d.runner.Rev()
}

// ToolHooks 把外部 hook 适配成内核的 events.ToolHooks（v2 七事件 + v3 五事件）。
//
// dispatchScope 一次装配的绑定上下文。
//
// owner 是**信任判定的归属**（owner 隔离）：同一条 project 级 hook 命令在
// workspace:/a、agent:x、group:g 下是三条独立授权，互不继承。cwd/sessionID 只影响
// hook 子进程的运行环境与 payload，不参与授权。
type dispatchScope struct {
	cwd       string
	sessionID string
	owner     string
}

// cwd/sessionID 在构造时绑定：cwd 作为 hook 子进程的工作目录与 GOCODE_PROJECT_DIR，
// sessionID 用于 payload.session_id（会话内去重/统计）。
//
// 兼容入口：owner 按 cwd 派生为 workspace:<cwd>（**不是**全局）—— 旧的 ToolHooks 调用方
// 自动获得「按工作区隔离」的最小安全语义；Hub 会话必须走 ToolHooksFor 显式给 agent/group。
func (d *Dispatcher) ToolHooks(cwd, sessionID string) *events.ToolHooks {
	return d.ToolHooksFor(cwd, sessionID, owner.Workspace(cwd))
}

// ToolHooksFor 绑定 owner 的装配入口（Hub DM → agent:<id>；群聊 → group:<g>；
// 项目会话 → workspace:<path>）。owner 为空/非法时信任闸门一律判未信任（不猜归属）。
func (d *Dispatcher) ToolHooksFor(cwd, sessionID, ownerID string) *events.ToolHooks {
	sc := dispatchScope{cwd: cwd, sessionID: sessionID, owner: ownerID}
	return &events.ToolHooks{
		PreToolUse:          d.preToolUse(sc),
		PostToolUse:         d.postToolUse(sc),
		PostToolUseFailure:  d.postToolUseFailure(sc),
		PostToolBatch:       d.postToolBatch(sc),
		PreCompact:          d.preCompact(sc),
		Stop:                d.stop(sc),
		StopFailure:         d.stopFailure(sc),
		SessionStart:        d.sessionStart(sc),
		SessionEnd:          d.sessionEnd(sc),
		UserPromptSubmit:    d.userPromptSubmit(sc),
		PostCompact:         d.postCompact(sc),
		Notification:        d.notification(sc),
		PermissionRequest:   d.permissionRequest(sc),
		PermissionDenied:    d.permissionDenied(sc),
		TaskCreated:         d.taskCreated(sc),
		TaskCompleted:       d.taskCompleted(sc),
		UserPromptExpansion: d.userPromptExpansion(sc),
		FileChanged:         d.fileChanged(sc),
		FileWatchNames:      d.FileWatchNames,
	}
}

// FileWatchNames 当前配置里 FileChanged 的字面文件名（`|` 已拆开、去重）。
// 空/通配 matcher 不展开 —— FileChanged 的契约是「按文件名监听」，不是递归全盘。
func (d *Dispatcher) FileWatchNames() []string {
	if d == nil || d.runner == nil {
		return nil
	}
	return d.runner.FileWatchNames()
}

// ── 各事件钩子的实现（ToolHooks 与 On* 方法共用同一份逻辑）──────────────────

// enrich 把工具上下文里的归属键补进 payload（事件/日志用；不进 stdin 契约）。
func enrich(ctx context.Context, p *Payload) *Payload {
	if tc := events.ToolContextFrom(ctx); tc != nil {
		p.RunID = tc.RunId
		if p.CallID == "" {
			p.CallID = tc.CallId
		}
		if tc.TaskId != "" {
			p.AgentID = tc.TaskId
		}
	}
	return p
}

func (d *Dispatcher) preToolUse(sc dispatchScope) events.PreToolUseHook {
	return func(ctx context.Context, pc events.PreToolUseContext) events.PreToolUseResult {
		out := d.runner.Dispatch(ctx, EventPreToolUse, *enrich(ctx, &Payload{
			SessionID:     sc.sessionID,
			Cwd:           sc.cwd,
			Owner:         sc.owner,
			HookEventName: string(EventPreToolUse),
			ToolName:      pc.Call.Name,
			ToolUseID:     pc.Call.Id,
			ToolInput:     json.RawMessage(pc.Arguments),
			CallID:        pc.Call.Id,
		}), MatchValue{ToolName: pc.Call.Name})
		d.report(EventPreToolUse, out)
		res := events.PreToolUseResult{Decision: out.Decision.toToolDecision(), Reason: out.Reason}
		// 注入：阻断时进拒绝原因，执行后追加到工具结果（agents/agent_loop.go）。
		if text, _ := BuildInject(out.Contexts, maxEventInjectBytes); text != "" {
			res.AdditionalContext = text
		}
		// 改写只在非阻断时生效（阻断时引擎根本不会执行该调用）
		if len(out.UpdatedInput) > 0 && out.Decision != DecisionBlock {
			res.UpdatedArguments = string(out.UpdatedInput)
		}
		return res
	}
}

func (d *Dispatcher) postToolUse(sc dispatchScope) events.PostToolUseHook {
	return func(ctx context.Context, pc events.PostToolUseContext) events.PostToolUseResult {
		out := d.runner.Dispatch(ctx, EventPostToolUse, *enrich(ctx, &Payload{
			SessionID:     sc.sessionID,
			Cwd:           sc.cwd,
			Owner:         sc.owner,
			HookEventName: string(EventPostToolUse),
			ToolName:      pc.Call.Name,
			ToolUseID:     pc.Call.Id,
			ToolInput:     json.RawMessage(pc.Arguments),
			ToolResponse:  &ToolResponse{IsError: pc.IsError, Text: pc.Result},
			CallID:        pc.Call.Id,
		}), MatchValue{ToolName: pc.Call.Name})
		d.report(EventPostToolUse, out)
		text, _ := BuildInject(out.Contexts, maxEventInjectBytes)
		return events.PostToolUseResult{
			AdditionalContext: text,
			ReplaceResult:     out.ToolOutput,
		}
	}
}

// postToolUseFailure 工具失败后的固定动作（与 PostToolUse 同一条注入通道，
// 只是事件名与输入字段不同；工具已经失败，结果不能再替换）。
func (d *Dispatcher) postToolUseFailure(sc dispatchScope) events.PostToolUseFailureHook {
	return func(ctx context.Context, pc events.PostToolUseContext) events.PostToolUseResult {
		out := d.runner.Dispatch(ctx, EventPostToolUseFailure, *enrich(ctx, &Payload{
			SessionID:     sc.sessionID,
			Cwd:           sc.cwd,
			Owner:         sc.owner,
			HookEventName: string(EventPostToolUseFailure),
			ToolName:      pc.Call.Name,
			ToolUseID:     pc.Call.Id,
			ToolInput:     json.RawMessage(pc.Arguments),
			ToolResponse:  &ToolResponse{IsError: true, Text: pc.Result},
			Error:         pc.Result,
			IsInterrupt:   ctx.Err() != nil,
			CallID:        pc.Call.Id,
		}), MatchValue{ToolName: pc.Call.Name})
		d.report(EventPostToolUseFailure, out)
		text, _ := BuildInject(out.Contexts, maxEventInjectBytes)
		return events.PostToolUseResult{AdditionalContext: text}
	}
}

// stopFailure 运行失败后的观测钩子：输出被忽略（与 Claude 同义），
// 失败/超时仍走 d.report 的告警通道，不静默。
func (d *Dispatcher) stopFailure(sc dispatchScope) events.StopFailureHook {
	return func(ctx context.Context, sf events.StopFailureContext) {
		out := d.runner.Dispatch(ctx, EventStopFailure, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventStopFailure),
			Error:         sf.Error, ErrorDetails: sf.ErrorDetails,
			LastAssistant: sf.LastAssistant, RunID: sf.RunId,
		}), MatchValue{Error: sf.Error})
		d.report(EventStopFailure, out)
	}
}

// sessionEnd 会话关闭：必须快速完成（Anchor 默认 1.5s），输出忽略。
func (d *Dispatcher) sessionEnd(sc dispatchScope) events.SessionEndHook {
	return func(ctx context.Context, se events.SessionEndContext) {
		out := d.runner.Dispatch(ctx, EventSessionEnd, Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventSessionEnd), Reason: se.Reason,
		}, MatchValue{Reason: se.Reason})
		d.report(EventSessionEnd, out)
	}
}

// postCompact 压缩成功后的观测钩子；输出忽略。
func (d *Dispatcher) postCompact(sc dispatchScope) events.PostCompactHook {
	return func(ctx context.Context, pc events.PostCompactContext) {
		out := d.runner.Dispatch(ctx, EventPostCompact, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventPostCompact),
			Trigger:       pc.Trigger, CompactSummary: pc.CompactSummary, RunID: pc.RunId,
		}), MatchValue{Trigger: pc.Trigger})
		d.report(EventPostCompact, out)
	}
}

// notification 宿主通知（审批/提问）：Anchor 强制异步，调用方在事件路径上
// 不会被 hook 阻塞；输出忽略。
func (d *Dispatcher) notification(sc dispatchScope) events.NotificationHook {
	return func(ctx context.Context, nc events.NotificationContext) {
		out := d.runner.Dispatch(ctx, EventNotification, Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName:    string(EventNotification),
			NotificationType: nc.Type, Title: nc.Title, Message: nc.Message,
		}, MatchValue{NotificationType: nc.Type})
		d.report(EventNotification, out)
	}
}

// permissionRequest 审批前决策：allow/deny 直接决定，ask/无输出回落人工。
func (d *Dispatcher) permissionRequest(sc dispatchScope) events.PermissionRequestHook {
	return func(ctx context.Context, pc events.PermissionRequestContext) events.PermissionRequestResult {
		out := d.runner.Dispatch(ctx, EventPermissionRequest, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventPermissionRequest),
			ToolName:      pc.ToolName, ToolUseID: pc.CallId, ToolInput: json.RawMessage(pc.Arguments), CallID: pc.CallId,
		}), MatchValue{ToolName: pc.ToolName})
		d.report(EventPermissionRequest, out)
		switch out.Decision {
		case DecisionBlock:
			return events.PermissionRequestResult{Decision: events.PermissionDeny, Reason: out.Reason}
		case DecisionAllow:
			return events.PermissionRequestResult{Decision: events.PermissionAllow}
		default:
			return events.PermissionRequestResult{Decision: events.PermissionAsk}
		}
	}
}

// permissionDenied 拒绝后的观测钩子；输出忽略。
func (d *Dispatcher) permissionDenied(sc dispatchScope) events.PermissionDeniedHook {
	return func(ctx context.Context, pc events.PermissionDeniedContext) {
		out := d.runner.Dispatch(ctx, EventPermissionDenied, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventPermissionDenied),
			ToolName:      pc.ToolName, ToolUseID: pc.CallId, ToolInput: json.RawMessage(pc.Arguments),
			CallID: pc.CallId, Reason: pc.Reason,
		}), MatchValue{ToolName: pc.ToolName})
		d.report(EventPermissionDenied, out)
	}
}

// taskCreated 后台 SubAgent 任务创建前；block = 不启动。
func (d *Dispatcher) taskCreated(sc dispatchScope) events.TaskCreatedHook {
	return func(ctx context.Context, tc events.TaskCreatedContext) events.TaskCreatedResult {
		out := d.runner.Dispatch(ctx, EventTaskCreated, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventTaskCreated),
			TaskId:        tc.TaskId, TaskSubject: tc.TaskSubject, TaskDescription: tc.TaskDescription,
		}), MatchValue{})
		d.report(EventTaskCreated, out)
		if out.Decision == DecisionBlock {
			return events.TaskCreatedResult{Block: true, Reason: out.Reason}
		}
		return events.TaskCreatedResult{}
	}
}

// taskCompleted 后台 SubAgent 任务完成、交付前；block = 终态转 failed。
func (d *Dispatcher) taskCompleted(sc dispatchScope) events.TaskCompletedHook {
	return func(ctx context.Context, tc events.TaskCompletedContext) events.TaskCompletedResult {
		out := d.runner.Dispatch(ctx, EventTaskCompleted, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventTaskCompleted),
			TaskId:        tc.TaskId, TaskSubject: tc.TaskSubject, TaskDescription: tc.TaskDescription,
			TaskStatus: tc.Status, TaskResult: tc.Result, TaskError: tc.Error,
		}), MatchValue{})
		d.report(EventTaskCompleted, out)
		if out.Decision == DecisionBlock {
			return events.TaskCompletedResult{Block: true, Reason: out.Reason}
		}
		return events.TaskCompletedResult{}
	}
}

// userPromptExpansion 用户命令展开前；block = 命令不生效。
func (d *Dispatcher) userPromptExpansion(sc dispatchScope) events.UserPromptExpansionHook {
	return func(ctx context.Context, ec events.UserPromptExpansionContext) events.UserPromptExpansionResult {
		out := d.runner.Dispatch(ctx, EventUserPromptExpansion, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventUserPromptExpansion),
			CommandName:   ec.CommandName, CommandArgs: ec.CommandArgs, CommandSource: ec.CommandSource,
		}), MatchValue{CommandName: ec.CommandName})
		d.report(EventUserPromptExpansion, out)
		if out.Decision == DecisionBlock {
			return events.UserPromptExpansionResult{Block: true, Reason: out.Reason}
		}
		return events.UserPromptExpansionResult{}
	}
}

// fileChanged 文件变更（workspace 内被 watch 的字面文件名）。
// 强制异步由 runner 的 Anchor.ForceAsync 保证；本方法只负责组 payload 与匹配。
func (d *Dispatcher) fileChanged(sc dispatchScope) events.FileChangedHook {
	return func(ctx context.Context, fc events.FileChangedContext) {
		// matcher 用相对 workspace 的路径（同时兼容 basename）；payload 用绝对路径。
		rel := fc.Path
		if sc.cwd != "" {
			if r, err := filepath.Rel(sc.cwd, fc.Path); err == nil {
				rel = filepath.ToSlash(r)
			}
		}
		out := d.runner.Dispatch(ctx, EventFileChanged, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner,
			HookEventName: string(EventFileChanged),
			FilePath:      fc.Path,
			FileEvent:     fc.Event,
		}), MatchValue{FilePath: rel})
		d.report(EventFileChanged, out)
	}
}

func (d *Dispatcher) postToolBatch(sc dispatchScope) events.PostToolBatchHook {
	return func(ctx context.Context, _ []events.ToolRunResult) bool {
		out := d.runner.Dispatch(ctx, EventPostToolBatch, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner, HookEventName: string(EventPostToolBatch),
		}), MatchValue{})
		d.report(EventPostToolBatch, out)
		// 外部 hook 不允许终止整个运行（终止只走 abort 语义）：返回值恒 false。
		// 需要"别结束"的场景用 Stop 钩子（有上限护栏）。
		return false
	}
}

func (d *Dispatcher) preCompact(sc dispatchScope) events.PreCompactHook {
	return func(ctx context.Context) string {
		out := d.runner.Dispatch(ctx, EventPreCompact, *enrich(ctx, &Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner, HookEventName: string(EventPreCompact),
		}), MatchValue{})
		d.report(EventPreCompact, out)
		text, _ := BuildInject(out.Contexts, maxEventInjectBytes)
		return text
	}
}

// stop 是收尾门控的适配：内核在**截断判定之前**派发本钩子（见 EventStop 契约），
// 所以截断轮也会走到这里（LastAssistant 可能为空）。exit 2 / decision=block →
// Continue=true，内核续跑一轮（上限 8）——截断轮因此可被外部 hook 要求继续；
// 引擎自身不自动重试截断。abort / ctx 取消 / 更早的出错路径不进入本钩子。
func (d *Dispatcher) stop(scope dispatchScope) events.StopHook {
	return func(ctx context.Context, sc events.StopContext) events.StopResult {
		out := d.runner.Dispatch(ctx, EventStop, *enrich(ctx, &Payload{
			SessionID: scope.sessionID, Cwd: scope.cwd, Owner: scope.owner, HookEventName: string(EventStop),
			TurnID: sc.RunId, RunID: sc.RunId, LastAssistant: sc.LastAssistant,
		}), MatchValue{})
		d.report(EventStop, out)
		if out.Decision == DecisionBlock {
			// 上限由内核侧计数（AgentContext.stopHookBlocks，8 次）—— hook 无需自知。
			return events.StopResult{Continue: true, Reason: firstNonEmpty(out.Reason, "continue requested by hook")}
		}
		return events.StopResult{}
	}
}

func (d *Dispatcher) sessionStart(scope dispatchScope) events.SessionStartHook {
	return func(ctx context.Context, sc events.SessionStartContext) string {
		out := d.runner.Dispatch(ctx, EventSessionStart, Payload{
			SessionID: scope.sessionID, Cwd: scope.cwd, Owner: scope.owner, HookEventName: string(EventSessionStart),
			Source: sc.Source,
		}, MatchValue{Source: sc.Source})
		d.report(EventSessionStart, out)
		text, _ := BuildInject(out.Contexts, maxEventInjectBytes)
		return text
	}
}

func (d *Dispatcher) userPromptSubmit(sc dispatchScope) events.UserPromptSubmitHook {
	return func(ctx context.Context, up events.UserPromptSubmitContext) events.UserPromptSubmitResult {
		out := d.runner.Dispatch(ctx, EventUserPromptSubmit, Payload{
			SessionID: sc.sessionID, Cwd: sc.cwd, Owner: sc.owner, HookEventName: string(EventUserPromptSubmit),
			Prompt: up.Prompt,
		}, MatchValue{Prompt: up.Prompt})
		d.report(EventUserPromptSubmit, out)
		if out.Decision == DecisionBlock {
			return events.UserPromptSubmitResult{Block: true, Reason: firstNonEmpty(out.Reason, "blocked by hook")}
		}
		text, _ := BuildInject(out.Contexts, maxEventInjectBytes)
		return events.UserPromptSubmitResult{AdditionalContext: text}
	}
}

// ── 便捷方法（供不装配 events.ToolHooks 的宿主直接调用）──────────────────

// OnSessionStart 直接派发 SessionStart（返回 system 层注入文本）。
func (d *Dispatcher) OnSessionStart(ctx context.Context, p Payload, source string) string {
	return d.sessionStart(dispatchScope{cwd: p.Cwd, sessionID: p.SessionID, owner: p.Owner})(ctx, events.SessionStartContext{Source: source})
}

// OnUserPromptSubmit 直接派发 UserPromptSubmit。
func (d *Dispatcher) OnUserPromptSubmit(ctx context.Context, p Payload) (inject string, blocked bool, reason string) {
	res := d.userPromptSubmit(dispatchScope{cwd: p.Cwd, sessionID: p.SessionID, owner: p.Owner})(ctx, events.UserPromptSubmitContext{Prompt: p.Prompt})
	return res.AdditionalContext, res.Block, res.Reason
}

// OnPostToolUse 直接派发 PostToolUse。
func (d *Dispatcher) OnPostToolUse(ctx context.Context, p Payload) (inject string, replaceOutput string) {
	pc := events.PostToolUseContext{Arguments: string(p.ToolInput)}
	if p.ToolResponse != nil {
		pc.Result, pc.IsError = p.ToolResponse.Text, p.ToolResponse.IsError
	}
	res := d.postToolUse(dispatchScope{cwd: p.Cwd, sessionID: p.SessionID, owner: p.Owner})(ctx, pc)
	return res.AdditionalContext, res.ReplaceResult
}

// OnStop 直接派发 Stop。
func (d *Dispatcher) OnStop(ctx context.Context, p Payload) (continueTurn bool, reason string) {
	res := d.stop(dispatchScope{cwd: p.Cwd, sessionID: p.SessionID, owner: p.Owner})(ctx, events.StopContext{RunId: p.TurnID})
	return res.Continue, res.Reason
}

// ── 审计 ────────────────────────────────────────────────────────────────

// emitRun 每次 handler 执行都回调一次。
//
// 口径（2026-11 修）：异常一律上报；正常结束**原本一律静默**（注释说"走日志"，
// 而日志并不存在），于是"hook 到底跑没跑"在界面与磁盘上都答不出来。现在按副作用
// 分档：注入了上下文 / 改了工具输入 / 替换了输出的，模型看得到而用户看不到来源，
// 必须报；纯粹跑完没说话的仍然静默（PostToolUse 每个工具一次，报了就是刷屏）。
// 全量记录落在 Journal 里，供事后追问。
func (d *Dispatcher) emitStart(run HookRun) {
	if d == nil || d.observer == nil {
		return
	}
	d.observer(&events.HookRunStart{
		RunId:         run.RunID,
		AgentTaskId:   run.AgentTaskID,
		DispatchId:    run.DispatchID,
		Event:         string(run.Event),
		Name:          run.Name,
		ToolName:      run.ToolName,
		CallId:        run.CallID,
		StatusMessage: run.StatusMessage,
		TimeoutMs:     run.TimeoutMs,
		ConfigRev:     run.ConfigRev,
		Async:         run.Async,
		StartedAt:     run.At,
		Timestamp:     time.Now(),
		EventType:     events.HookRunStartType,
	})
}

func (d *Dispatcher) emitRun(run HookRun) {
	if d == nil {
		return
	}
	// 可观测通道：正常结束也发（统计/实时归属靠它）。
	if d.observer != nil {
		d.observer(&events.HookRunEnd{
			RunId:          run.RunID,
			AgentTaskId:    run.AgentTaskID,
			DispatchId:     run.DispatchID,
			Event:          string(run.Event),
			Name:           run.Name,
			ToolName:       run.ToolName,
			CallId:         run.CallID,
			Status:         run.Status,
			ExitCode:       run.ExitCode,
			DurationMs:     run.DurationMs,
			DispatchWallMs: run.DispatchWallMs,
			InjectedBytes:  run.InjectedBytes,
			SideEffect:     run.SideEffect,
			TimedOut:       run.TimedOut,
			Async:          run.Async,
			ConfigRev:      run.ConfigRev,
			Timestamp:      time.Now(),
			EventType:      events.HookRunEndType,
		})
	}
	// 告警通道：只有异常/有副作用的跑法才打扰用户（其余靠 journal 与统计）。
	if d.warn == nil {
		return
	}
	switch run.Status {
	case "ok", "ok_no_output", "cancelled":
		// cancelled：会话关闭/用户停止时杀进程是预期行为，不打扰用户。
		if run.SideEffect == "" {
			return
		}
	}
	d.warn("hook:"+run.Name, run.Format())
}

// report 把聚合告警升级为内核可见的 ToolHookWarning（经产品注入的 warn）。
func (d *Dispatcher) report(ev Event, out Outcome) {
	if d.warn == nil {
		return
	}
	for _, w := range out.Warnings {
		d.warn(string(ev), w)
	}
}
