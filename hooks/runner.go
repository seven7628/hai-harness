package hooks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultHandlerLimit = 8192
	maxEventInjectBytes = 16384
	// maxTimeoutSeconds 单条 handler 的超时上限（秒）。与 Claude 对齐到 600s 默认后，
	// 上限必须能表达「长任务」；3600s 是防泄漏的硬顶（不是推荐值）。
	maxTimeoutSeconds = 3600
	maxTimeout        = maxTimeoutSeconds * time.Second
	// sessionEndMaxTimeoutSeconds SessionEnd 的单条上限（对齐 Claude：默认 1.5s 总预算，
	// 单条 timeout 可把它抬到最多 60s）。会话关闭不能被一条清理脚本挂到小时级。
	sessionEndMaxTimeoutSeconds = 60
	// maxStatusMessageRunes statusMessage 的字符上限（Claude 的 statusMessage 是单行转圈文案）。
	maxStatusMessageRunes = 80

	// asyncWorkers 每会话 async 并发上限；asyncQueueLimit 队列上限（满了丢最旧？不——
	// 满了直接丢弃并报 dropped_queue_full，绝不阻塞派发线程）。
	asyncWorkers    = 4
	asyncQueueLimit = 64
	// asyncAnnounceDelay 超过这个时长仍未结束才发 hook_run_start：短 hook 不闪 UI。
	asyncAnnounceDelay = 200 * time.Millisecond
)

// globalAsyncSem 进程级 async 并发上限：多会话同时跑 async 时防止 fork 风暴。
var globalAsyncSem = make(chan struct{}, 32)

// dispatchSeq 进程内派发 id 序号（事件归属/并行去重用）。
var dispatchSeq atomic.Uint64

// Outcome 一次事件派发的聚合结果。聚合按**配置声明顺序**（不看完成顺序，抄 Crush）。
//
// async handler 不参与聚合：它们的结果走 AsyncResult 回调，本次派发立即返回。
type Outcome struct {
	Decision     Decision
	Reason       string
	UpdatedInput json.RawMessage
	ToolOutput   string // PostToolUse：可替换工具输出（可选能力）
	Contexts     []string
	SystemMsgs   []string
	Runs         []HookRun
	Warnings     []string
}

// asyncJob 一个待执行的 async handler。
type asyncJob struct {
	anchor     Anchor
	ev         Event
	p          Payload
	h          Handler
	dispatchID string
}

// Runner 执行外部命令 hook。并发安全（一次 Run 内多个工具可能同时派发）。
type Runner struct {
	// cfg 当前配置快照（v2：SetConfig 原子换指针，下一次派发生效）。
	// 一次 Dispatch 只 Load 一次 —— 同一派发内不会混用新旧配置。
	cfg     atomic.Pointer[Config]
	rev     atomic.Int64
	trust   *TrustStore
	audit   func(HookRun)
	journal *Journal
	// onStart 超过 announce 阈值仍未结束时回调（UI 实时状态）。
	onStart func(HookRun)
	// sink async 结果投递（宿主注入：回注对话 / 发事件 / 记日志）。
	sinkMu sync.RWMutex
	sink   func(AsyncResult)

	mu   sync.Mutex
	seen map[string]struct{} // 会话级注入去重

	// async 执行器（懒初始化；Close 取消全部在途任务）。
	asyncOnce sync.Once
	asyncQ    chan asyncJob
	asyncCtx  context.Context
	asyncStop context.CancelFunc
	closeOnce sync.Once
}

// NewRunner 构造执行器；audit 可为 nil。
func NewRunner(cfg *Config, trust *TrustStore, audit func(HookRun)) *Runner {
	if audit == nil {
		audit = func(HookRun) {}
	}
	r := &Runner{trust: trust, audit: audit, seen: map[string]struct{}{}}
	r.cfg.Store(cfg)
	return r
}

// SetConfig 热替换配置（保存后立即生效：下一次派发读新快照）。
// 返回新的配置版本号（单调递增，进 HookRun 供排查）。
func (r *Runner) SetConfig(cfg *Config) int64 {
	if r == nil {
		return 0
	}
	r.cfg.Store(cfg)
	return r.rev.Add(1)
}

// Rev 当前配置版本。
func (r *Runner) Rev() int64 {
	if r == nil {
		return 0
	}
	return r.rev.Load()
}

// SetJournal 挂上执行日志（nil 表示不记录）。返回自身以便链式装配。
func (r *Runner) SetJournal(j *Journal) *Runner {
	if r != nil {
		r.journal = j
	}
	return r
}

// SetStartObserver 挂上「开始执行」回调（超过 announce 阈值才触发）。
func (r *Runner) SetStartObserver(fn func(HookRun)) *Runner {
	if r != nil {
		r.onStart = fn
	}
	return r
}

// SetAsyncSink 挂上 async 结果回调（宿主的回注通道）。
func (r *Runner) SetAsyncSink(fn func(AsyncResult)) {
	if r == nil {
		return
	}
	r.sinkMu.Lock()
	r.sink = fn
	r.sinkMu.Unlock()
}

// Close 取消本 Runner 的全部在途 async 任务（会话关闭时调用）。
// 不关闭 asyncQ：避免与并发 submit 竞争 panic；worker 靠 ctx 退出。
func (r *Runner) Close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		r.mu.Lock()
		stop := r.asyncStop
		r.mu.Unlock()
		if stop != nil {
			stop()
		}
	})
}

// FileWatchNames 当前配置里 FileChanged 需要监听的字面文件名（`|` 已拆开、去重）。
// 只看有启用 command handler 的分组；空 / "*" / ".*" matcher 不展开 ——
// FileChanged 以文件名匹配为契约，递归监听整个 workspace 由调用方显式决定。
func (r *Runner) FileWatchNames() []string {
	if r == nil {
		return nil
	}
	cfg := r.cfg.Load()
	if cfg == nil || cfg.DisableAll {
		return nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, g := range cfg.Events[EventFileChanged] {
		enabled := false
		for _, h := range g.Hooks {
			if h.Kind() != "command" {
				continue
			}
			if h.Enabled == nil || *h.Enabled {
				enabled = true
				break
			}
		}
		if !enabled {
			continue
		}
		for _, name := range strings.Split(g.Matcher, "|") {
			name = strings.TrimSpace(name)
			if name == "" || name == "*" || name == ".*" {
				continue
			}
			if _, ok := seen[name]; ok {
				continue
			}
			seen[name] = struct{}{}
			out = append(out, name)
		}
	}
	return out
}

// Dispatch 派发一个事件：matcher 过滤 → 信任/开关过滤 → 去重 → 并行执行 → 按配置顺序聚合。
//
// async handler 提交后立即返回（不参与聚合）；sync handler 等全部结束后按配置顺序聚合。
func (r *Runner) Dispatch(ctx context.Context, ev Event, p Payload, mv MatchValue) Outcome {
	var out Outcome
	anchor, ok := ev.Anchor()
	if !ok {
		out.Warnings = append(out.Warnings, fmt.Sprintf("unknown event %q", ev))
		return out
	}
	if r == nil {
		return out
	}
	// 一次派发只读一次配置快照：派发内部绝不混用新旧配置。
	cfg := r.cfg.Load()
	if cfg == nil || cfg.DisableAll {
		return out
	}

	type plan struct {
		handler Handler
	}
	var syncPlans, asyncPlans []plan
	seenCmd := map[string]struct{}{}
	for _, g := range cfg.Events[ev] {
		if !matches(g.Matcher, mv, anchor.MatcherField, g.re) {
			continue
		}
		for _, h := range g.Hooks {
			if h.Enabled != nil && !*h.Enabled {
				continue
			}
			if h.Kind() != "command" {
				continue // 预留类型：validate 已告警
			}
			// 信任闸门（规范 §6）：用户级配置默认可信（写这个文件本身就是用户行为）；
			// 项目级配置（随仓库分发）必须显式信任，否则"打开别人的仓库即执行其命令"。
			// cfg.RequireTrust 可要求全部显式信任（高安全场景）。
			//
			// 信任按 **owner** 判定（owner 隔离）：同一条命令在 agent:a / group:g /
			// workspace:/p 下是三条独立授权。p.Owner 为空 → Check 一律未信任（不猜归属）。
			if !cfg.trustedByScope(g.scope) {
				if st := r.trust.Check(p.Owner, h.Command); st != TrustTrusted && st != TrustManaged {
					out.Warnings = append(out.Warnings, fmt.Sprintf(
						"hook %q not trusted (%s, scope=%s, owner=%s) — skipped",
						displayName(h), st, scopeLabel(g.scope), ownerLabel(p.Owner)))
					continue
				}
			}
			key := string(ev) + "\x00" + h.Command
			if _, dup := seenCmd[key]; dup {
				continue // 同事件同命令只跑一次
			}
			seenCmd[key] = struct{}{}
			// async 只允许 Context 事件；配置加载期已降级，这里再兜一层（防手写 Config）。
			// ForceAsync：Notification 这类挂在事件派发路径上的观测事件，同步跑会阻塞
			// UI —— 不看配置，一律进后台队列。
			isAsync := (h.Async && anchor.AsyncAllowed) || anchor.ForceAsync
			if isAsync {
				asyncPlans = append(asyncPlans, plan{handler: h})
			} else {
				syncPlans = append(syncPlans, plan{handler: h})
			}
		}
	}
	if len(syncPlans) == 0 && len(asyncPlans) == 0 {
		return out
	}

	dispatchID := fmt.Sprintf("%s-%d", ev, dispatchSeq.Add(1))
	p.DispatchID = dispatchID
	for _, pl := range asyncPlans {
		job := asyncJob{anchor: anchor, ev: ev, p: p, h: pl.handler, dispatchID: dispatchID}
		if !r.submitAsync(job) {
			run := HookRun{
				Event: ev, Name: displayName(pl.handler), Command: pl.handler.Command,
				Status: "dropped_queue_full", Async: true, At: time.Now(), Session: p.SessionID,
				RunID: p.RunID, AgentTaskID: p.AgentID, DispatchID: dispatchID,
				ToolName: p.ToolName, CallID: p.CallID, StatusMessage: pl.handler.StatusMessage,
				ConfigRev: r.rev.Load(),
			}
			r.record(run)
			r.emitAsyncResult(AsyncResult{
				Event: ev, Name: run.Name, Status: run.Status, Session: p.SessionID,
				RunID: p.RunID, AgentTaskID: p.AgentID, DispatchID: dispatchID,
				ToolName: p.ToolName, CallID: p.CallID, At: run.At,
			})
			out.Warnings = append(out.Warnings, fmt.Sprintf(
				"hook %q async queue full — dropped", run.Name))
		}
	}
	if len(syncPlans) == 0 {
		return out
	}

	results := make([]Outcome, len(syncPlans))
	runs := make([]HookRun, len(syncPlans))
	start := time.Now()
	var wg sync.WaitGroup
	for i := range syncPlans {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], runs[i] = r.runOne(ctx, anchor, ev, p, syncPlans[i].handler, false)
		}(i)
	}
	wg.Wait()
	// 本次派发真正阻塞 agent 的墙钟：并行 handler 共享同一个值（消费方按
	// DispatchID 去重累加，不会重复计算）。
	wallMs := time.Since(start).Milliseconds()
	for i := range runs {
		runs[i].DispatchWallMs = wallMs
		runs[i].DispatchID = dispatchID
	}

	// 按配置顺序聚合
	var injectedTotal int
	for i := range syncPlans {
		res := results[i]
		h := syncPlans[i].handler
		out.Runs = append(out.Runs, runs[i])
		r.record(runs[i])
		out.Warnings = append(out.Warnings, res.Warnings...)
		out.SystemMsgs = append(out.SystemMsgs, res.SystemMsgs...)

		if res.Decision > out.Decision {
			out.Decision = res.Decision
			if res.Reason != "" {
				out.Reason = res.Reason
			}
		}
		if len(res.UpdatedInput) > 0 && len(out.UpdatedInput) == 0 {
			out.UpdatedInput = res.UpdatedInput
		}
		if res.ToolOutput != "" && out.ToolOutput == "" {
			out.ToolOutput = res.ToolOutput
		}
		for _, c := range res.Contexts {
			if strings.TrimSpace(c) == "" {
				continue
			}
			limit := h.AdditionalContextLimit
			if limit <= 0 {
				limit = defaultHandlerLimit
			}
			c, truncated := truncateBytes(c, limit)
			if truncated {
				out.Warnings = append(out.Warnings,
					fmt.Sprintf("hook %q additionalContext truncated at %dB", displayName(h), limit))
			}
			if injectedTotal+len(c) > maxEventInjectBytes {
				out.Warnings = append(out.Warnings, "event additionalContext budget exhausted — remaining dropped")
				break
			}
			injectedTotal += len(c)
			out.Contexts = append(out.Contexts, markContext(displayName(h), c))
		}
	}
	return out
}

// record 落一次执行：审计回调（事件）+ journal（best-effort）。
func (r *Runner) record(run HookRun) {
	if r.audit != nil {
		r.audit(run)
	}
	r.journal.Append(run)
}

// submitAsync 非阻塞提交：队列满/已关闭 → false（调用方记 dropped_queue_full）。
func (r *Runner) submitAsync(job asyncJob) bool {
	r.ensureAsync()
	r.mu.Lock()
	q, ctx := r.asyncQ, r.asyncCtx
	r.mu.Unlock()
	if q == nil || ctx == nil || ctx.Err() != nil {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	default:
	}
	select {
	case q <- job:
		return true
	case <-ctx.Done():
		return false
	default:
		return false
	}
}

// ensureAsync 懒启动 async worker（每会话 4 个）。
func (r *Runner) ensureAsync() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asyncOnce.Do(func() {
		ctx, cancel := context.WithCancel(context.Background())
		r.asyncCtx, r.asyncStop = ctx, cancel
		r.asyncQ = make(chan asyncJob, asyncQueueLimit)
		for i := 0; i < asyncWorkers; i++ {
			go r.asyncWorker(ctx)
		}
	})
}

// asyncWorker 从队列取任务；进程级信号量限制总并发。
func (r *Runner) asyncWorker(ctx context.Context) {
	for {
		var job asyncJob
		select {
		case <-ctx.Done():
			return
		case job = <-r.asyncQ:
		}
		select {
		case globalAsyncSem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		r.runAsyncJob(ctx, job)
		<-globalAsyncSem
	}
}

// runAsyncJob 执行一条 async handler：结果不参与决策，只走 AsyncResult 回调。
func (r *Runner) runAsyncJob(ctx context.Context, job asyncJob) {
	out, run := r.runOne(ctx, job.anchor, job.ev, job.p, job.h, true)
	run.DispatchID = job.dispatchID
	if ctx.Err() != nil && run.Status == "error" {
		run.Status = "cancelled" // 会话关闭/进程收尾：不是 hook 的错
	}
	// async 从不阻塞 agent：DispatchWallMs 保持 0（区别于 sync 的派发墙钟）。
	r.record(run)

	res := AsyncResult{
		Event: job.ev, Name: run.Name, Status: run.Status, ExitCode: run.ExitCode,
		DurationMs: run.DurationMs, TimedOut: run.TimedOut,
		RunID: job.p.RunID, AgentTaskID: job.p.AgentID, DispatchID: job.dispatchID,
		ToolName: job.p.ToolName, CallID: job.p.CallID, Session: job.p.SessionID,
		Deliver: normalizeDeliver(job.h.Deliver), InjectedBytes: run.InjectedBytes,
		At: run.At,
	}
	if len(out.SystemMsgs) > 0 {
		res.SystemMessage = strings.Join(out.SystemMsgs, "\n")
	}
	if res.Deliver == DeliverContext {
		for _, c := range out.Contexts {
			if strings.TrimSpace(c) == "" {
				continue
			}
			limit := job.h.AdditionalContextLimit
			if limit <= 0 {
				limit = defaultHandlerLimit
			}
			c, _ = truncateBytes(c, limit)
			if len(res.AdditionalContext) > 0 {
				res.AdditionalContext += "\n\n"
			}
			if len(res.AdditionalContext)+len(c) > maxEventInjectBytes {
				break
			}
			res.AdditionalContext += c
		}
		res.InjectedBytes = len(res.AdditionalContext)
	}
	r.emitAsyncResult(res)
}

func (r *Runner) emitAsyncResult(res AsyncResult) {
	r.sinkMu.RLock()
	sink := r.sink
	r.sinkMu.RUnlock()
	if sink != nil {
		sink(res)
	}
}

// runOne 执行单个 handler。
// out 用命名返回值：调用方聚合 Decision/Contexts/SystemMsgs。
// 注意：本函数**不**落审计/日志 —— Dispatch 在知道派发墙钟后统一 record，
// async 在任务结束时 record。这样 DurationMs（本条）与 DispatchWallMs（派发）
// 两个口径不会互相污染。
func (r *Runner) runOne(ctx context.Context, a Anchor, ev Event, p Payload, h Handler, async bool) (out Outcome, run HookRun) {
	timeout, _ := h.TimeoutDuration(a)

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	run = HookRun{
		Event: ev, Name: displayName(h), Command: h.Command, Async: async,
		FailureMode: h.FailureMode, At: time.Now(), Session: p.SessionID,
		RunID: p.RunID, AgentTaskID: p.AgentID, DispatchID: p.DispatchID,
		ToolName: p.ToolName, CallID: p.CallID,
		StatusMessage: h.StatusMessage, TimeoutMs: timeout.Milliseconds(),
		ConfigRev: r.rev.Load(),
	}
	defer r.announceStart(run)()

	stdin, _ := json.Marshal(p)
	cmd := commandFor(cctx, h.Command) // 关键：必须用 CommandContext，否则超时只影响 cctx.Err()、杀不掉子进程
	// 工作目录 = 本次派发的项目目录（与 GOCODE_PROJECT_DIR 同一来源）。不设的话
	// 子进程继承 bridge 进程的 cwd —— 相对路径会写到应用目录，而不是用户项目。
	// 目录已删除/不可进入时保持继承 cwd（不因项目被删而让所有 hook 失败）。
	if p.Cwd != "" {
		if st, err := os.Stat(p.Cwd); err == nil && st.IsDir() {
			cmd.Dir = p.Cwd
		}
	}
	cmd.Stdin = bytes.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.Env = append(hookEnv(p.Cwd, h.BinDir),
		"GOCODE_PROJECT_DIR="+p.Cwd,
		"CLAUDE_PROJECT_DIR="+p.Cwd, // 兼容：按 Claude 写的 shim（如 Graft）无需改动
		"GOCODE_SESSION_ID="+p.SessionID,
		"GOCODE_EVENT="+string(ev),
	)

	start := time.Now()
	err := cmd.Run()
	run.DurationMs = time.Since(start).Milliseconds()
	run.ExitCode, run.TimedOut = 0, false
	cancelled := false
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			run.ExitCode = ee.ExitCode()
		} else {
			run.ExitCode = -1
		}
		if cctx.Err() == context.DeadlineExceeded {
			run.TimedOut = true
			run.ExitCode = -1
		} else if cctx.Err() == context.Canceled {
			cancelled = true
			run.ExitCode = -1
		}
	}

	// 权限类事件（PreToolUse/UserPromptSubmit）：非法输出 = 阻断；观测类：fail-open（规范 §4.4）
	strict := ev == EventPreToolUse || ev == EventUserPromptSubmit

	res, parseWarn := parseResult(stdout.Bytes())
	if parseWarn != "" {
		if strict {
			run.Status = "invalid_output_blocked"
			out.Decision = DecisionBlock
			out.Reason = "hook produced invalid output: " + parseWarn
			return out, run
		}
		run.Status = "invalid_output_ignored"
		out.Warnings = append(out.Warnings, parseWarn)
	}

	switch {
	case cancelled:
		run.Status = "cancelled"
		// 取消不按失败处理：会话关闭/用户停止时杀进程是预期行为。
		out.Warnings = append(out.Warnings, fmt.Sprintf("hook %q cancelled", displayName(h)))
		return out, run
	case run.TimedOut:
		run.Status = "timeout"
		if h.FailureClosed() {
			out.Decision = DecisionBlock
			out.Reason = fmt.Sprintf("hook %q timed out after %s", displayName(h), timeout)
		} else {
			out.Warnings = append(out.Warnings,
				fmt.Sprintf("hook %q timed out after %s — ignored", displayName(h), timeout))
		}
		return out, run
	case run.ExitCode == 2:
		run.Status = "blocked"
		out.Decision = DecisionBlock
		out.Reason = strings.TrimSpace(stderr.String())
		if out.Reason == "" {
			out.Reason = fmt.Sprintf("hook %q blocked (exit 2)", displayName(h))
		}
		return out, run
	case run.ExitCode != 0:
		run.Status = "error"
		msg := fmt.Sprintf("hook %q exited %d: %s", displayName(h), run.ExitCode, firstLine(stderr.String()))
		if h.FailureClosed() {
			out.Decision = DecisionBlock
			out.Reason = msg
		} else {
			out.Warnings = append(out.Warnings, msg)
		}
		return out, run
	}

	if res == nil {
		run.Status = "ok_no_output"
		return out, run
	}
	if res.SystemMessage != "" {
		out.SystemMsgs = append(out.SystemMsgs, res.SystemMessage)
	}
	if res.Decision == "block" || res.Decision == "deny" {
		run.Status = "blocked_json"
		out.Decision = DecisionBlock
		out.Reason = res.Reason
		return out, run
	}
	if so := res.HookSpecificOutput; so != nil {
		if so.HookEventName != "" && so.HookEventName != string(ev) {
			run.Status = "mismatched_event"
			out.Warnings = append(out.Warnings,
				fmt.Sprintf("hook %q hookEventName=%q mismatches event %q — fields ignored", displayName(h), so.HookEventName, ev))
			return out, run
		}
		if so.AdditionalContext != "" {
			out.Contexts = append(out.Contexts, so.AdditionalContext)
			run.InjectedBytes = len(so.AdditionalContext)
			run.SideEffect = "context"
		}
		switch strings.ToLower(so.PermissionDecision) {
		case "deny":
			out.Decision = DecisionBlock
			out.Reason = firstNonEmpty(so.PermissionDecisionReason, res.Reason, "denied by hook")
		case "ask":
			if out.Decision < DecisionAsk {
				out.Decision = DecisionAsk
				out.Reason = so.PermissionDecisionReason
			}
		case "allow":
			if out.Decision < DecisionAllow {
				out.Decision = DecisionAllow
			}
		}
		if len(so.UpdatedInput) > 0 {
			out.UpdatedInput = so.UpdatedInput
			if run.SideEffect == "" {
				run.SideEffect = "input"
			}
		}
		// PermissionRequest 的嵌套决策对象（Claude 同形）：
		// {"behavior":"allow|deny","message":"..."}。放最后，优先级高于
		// permissionDecision（后者是 PreToolUse 的兼容字段）。
		if so.Decision != nil {
			switch strings.ToLower(strings.TrimSpace(so.Decision.Behavior)) {
			case "allow":
				if out.Decision < DecisionAllow {
					out.Decision = DecisionAllow
				}
			case "deny":
				out.Decision = DecisionBlock
				out.Reason = firstNonEmpty(so.Decision.Message, res.Reason, "denied by PermissionRequest hook")
			case "ask":
				if out.Decision < DecisionAsk {
					out.Decision = DecisionAsk
					out.Reason = so.Decision.Message
				}
			}
		}
	}
	run.Status = "ok"
	return out, run
}

// hookEnv 子进程环境：在全局环境上把 BinDir 前置到 PATH。
//
// 为什么不是替换整个 PATH：Python/Node 之外，hook 仍要用 git/gofmt/系统命令；
// BinDir 只负责「优先解析」，找不到时继续走全局 PATH。空 BinDir = 全局环境原样。
func hookEnv(cwd, binDir string) []string {
	env := append([]string{}, os.Environ()...)
	dir := resolveBinDir(binDir, cwd)
	if dir == "" {
		return env
	}
	path := os.Getenv("PATH")
	if path == "" {
		path = dir
	} else {
		path = dir + string(os.PathListSeparator) + path
	}
	return setEnv(env, "PATH", path)
}

// resolveBinDir 展开 ~ / 相对路径。相对路径以项目根为基准（与 cmd.Dir 一致），
// 这样项目配置可以写 `binDir: ".venv/bin"` 而不依赖宿主进程的 cwd。
func resolveBinDir(dir, cwd string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			dir = filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(dir, "~"), string(filepath.Separator)))
		}
	}
	if !filepath.IsAbs(dir) && cwd != "" {
		dir = filepath.Join(cwd, dir)
	}
	return filepath.Clean(dir)
}

// setEnv 替换（而不是追加重复）环境变量；Windows 的 Path/PATH 大小写不敏感。
func setEnv(env []string, key, val string) []string {
	out := make([]string, 0, len(env)+1)
	for _, e := range env {
		k := e
		if i := strings.IndexByte(e, '='); i >= 0 {
			k = e[:i]
		}
		if strings.EqualFold(k, key) {
			continue
		}
		out = append(out, e)
	}
	return append(out, key+"="+val)
}

// announceStart 超过 announce 阈值仍未结束时回调一次（短 hook 不闪 UI）。
// 返回 stop：调用方 defer 执行，结束即关闭 done（避免 start 晚于 end）。
func (r *Runner) announceStart(run HookRun) func() {
	if r.onStart == nil {
		return func() {}
	}
	done := make(chan struct{})
	info := run
	go func() {
		t := time.NewTimer(asyncAnnounceDelay)
		defer t.Stop()
		select {
		case <-t.C:
			select {
			case <-done:
				return // 已经结束：不发 start
			default:
				r.onStart(info)
			}
		case <-done:
		}
	}()
	// 最多存在一个「刚过阈值」的 start 与 end 的窄竞态，
	// 消费方按 DispatchID 合并即可（end 永远有，start 可能没有）。
	return func() { close(done) }
}

// parseResult 解析 stdout：必须是单个 JSON 对象；否则返回告警字符串（调用方按事件分档处理）。
func parseResult(b []byte) (*Result, string) {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 {
		return nil, ""
	}
	if trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return nil, "stdout is not a JSON object"
	}
	var res Result
	if err := json.Unmarshal(trimmed, &res); err != nil {
		return nil, "stdout JSON parse error: " + err.Error()
	}
	return &res, ""
}

// DedupInject 会话级注入去重（Graft 的 novelty gate 同理）；返回 true = 此前未注入过。
func (r *Runner) DedupInject(ev Event, ctx string) bool {
	sum := sha256.Sum256([]byte(ctx))
	key := string(ev) + ":" + hex.EncodeToString(sum[:8])
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.seen[key]; ok {
		return false
	}
	r.seen[key] = struct{}{}
	return true
}

func markContext(name, body string) string { return "[hook:" + name + "]\n" + body }

// scopeLabel 告警里展示的来源层级（空 = 代码内构造的配置）。
func scopeLabel(scope string) string {
	if scope == "" {
		return "inline"
	}
	return scope
}

// ownerLabel 告警里展示的信任归属（空 = 未绑定归属 → 信任闸门判未信任）。
func ownerLabel(id string) string {
	if id == "" {
		return "unbound"
	}
	return id
}

func displayName(h Handler) string {
	if strings.TrimSpace(h.Name) != "" {
		return h.Name
	}
	return firstLine(h.Command)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func firstNonEmpty(vs ...string) string {
	for _, v := range vs {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
