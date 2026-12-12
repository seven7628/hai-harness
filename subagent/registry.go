package subagent

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"github.com/seven7628/hai-harness/core"
	"strings"
	"sync"
	"time"
)

// taskIDAlphabet 随机 task id 字符集（小写字母+数字，去歧义字符 0/o/1/l/i）。
// 8 字符 × 32 字母表 = 40 bit 熵：跨 Registry/进程/会话碰撞概率可忽略，
// 彻底消除旧 task-N 递增序列在多 registry（每会话一个）下产生的 task-1/task-2 重复。
const taskIDAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// newTaskID 生成 task-<8位随机>（crypto/rand，不依赖 registry 共享递增序列）。
func newTaskID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 失败（极罕见）：回退时间戳混合，仍保证唯一性
		return fmt.Sprintf("task-%08x", time.Now().UnixNano()&0xffffffff)
	}
	for i := range b {
		b[i] = taskIDAlphabet[int(b[i])%len(taskIDAlphabet)]
	}
	return "task-" + string(b[:])
}

// 任务注册表（异步多 agent）：Session 持单例（WithRegistry 注入），
// 后台子任务跨 Run 生命周期存活（Run 结束子任务仍跑，结果自动回传主 Runtime）。
// 持久化语义：后台任务内存态——崩溃恢复后 AbandonAll 标记 abandoned
// （序列化运行中 goroutine 不现实，CC/Codex 同样不承诺，文档写明）。
//
// 批超时豁免：Wait 的阻塞与并发槽获取用 Session 级 ctx（SetSessionCtx 注入），
// 不走工具调用的批 ctx —— Wait 挂起超过 ToolBatchTimeout 不被整批误杀。
// 代价：槽满时等待**没有时限**（只有会话关闭能解除），所以容量是安全边界而非限速器
// ——默认放到 DefaultConcurrency（1000）见 slots.go；调小需自行承担「工具调用被槽卡住」。

// TaskStatus 后台任务状态。
type TaskStatus string

const (
	TaskRunning      TaskStatus = "running"
	TaskInterrupting TaskStatus = "interrupting"
	TaskCompleted    TaskStatus = "completed"
	TaskInterrupted  TaskStatus = "interrupted"
	TaskFailed       TaskStatus = "failed"
	TaskAbandoned    TaskStatus = "abandoned" // 崩溃恢复后（AbandonAll 标记）
)

// Task 一个后台子任务。
type Task struct {
	ID       string
	Name     string // 短标签（agent_spawn 的 name：这个 agent 在干什么）
	ToolName string
	Status   TaskStatus
	Result   string // 完成后最终回复
	Usage    core.Usage
	Err      error

	// outputFile journal 路径（"" = 未启用落盘）。构造期赋值（StartOptions.OutputFile）、
	// 发布（map 登记 + goroutine 启动）后不可变 → OutputFile() 免锁直读。
	// 勿改为运行中可写：那需要重审锁语义（docs/SUBAGENT_OUTPUT_JOURNAL_TASKOUTPUT.md §3.2）。
	outputFile string

	// parentTaskID 发起方后台任务 id（"" = 主 Agent 直派 / 同步子运行 = 无后台父）。
	// 子 agent 再派子 agent时，本任务终态投**这个父任务的 inbox**（父 loop 的 Poll drain
	// 在下个 stop 轮消费），不进主会话——否则主 Agent 会收到一条自己没派过的任务结果。
	// 构造期赋值、发布后不可变 → ParentTaskID() 免锁直读。
	parentTaskID string

	// resumedFrom 本任务由恢复哪个已结束任务而来（StartOptions.ResumedFrom；"" = 原生
	// 派发）。构造期赋值、发布后不可变 → ResumedFrom() 免锁直读，用于恢复链展示。
	resumedFrom string

	// acceptingDelivery 是否仍接收孙任务结果投递（deliverToParent）。构造期 true，
	// 子运行返回即刻由 closeDelivery 置 false（mu 保护）。
	// 语义：**只有还在跑的父 loop 才可能消费 inbox**——运行一结束，inbox 里再进来的
	// 消息就没人 drain 了（与 agent_send 同款的固有窗口，这里把它从"整个收尾期"
	// 收缩到"运行返回前的最后一步"）。置 false 后到达的结果自动回落到主会话。
	acceptingDelivery bool

	abort          func() // 子 Run 的 ac.Abort（OnRunning 捕获）——agent_interrupt 调用（非失败终止）
	abortRequested bool   // interrupt 早于 OnRunning 时的待处理请求（消除捕获窗口）

	done chan struct{}
	// inbox 任务消息队列（容量 16）：agent_send（用户/主 agent 的文本）与孙任务终态
	// （task_result 内容块）都经此投给运行中的任务，由 runBackground 的 Poll drain
	// 原样消费。**携带完整 Message 而非字符串**：终态结果因此与投主会话的
	// task_result 消息逐字同源，同享压缩截断（llm_compressor 的 task_result 3000
	// 字符上限）与 hasTaskTrace 任务痕迹判据——若降级为纯文本 user 消息，这两处
	// 护栏会在子 agent 里失效（大结果进压缩输入不再截断）。
	inbox chan core.Message

	waiting bool // 宿主 Wait 在途（结果已由 Wait 消费 → 完成时不触发 OnTaskDone）

	mu sync.Mutex // Status/Result/Usage/Err/abort/waiting 保护（后台 goroutine 写、主线程读）
}

// OutputFile 返回 journal 路径；构造期赋值、发布后不可变，免锁直读。
func (t *Task) OutputFile() string { return t.outputFile }

// closeDelivery 关闭本任务对孙任务结果的接收（子运行返回时调用，见 runBackground）：
// 运行已结束 → inbox 无人消费。此后到达的孙任务结果回落到主会话（Registry 收尾按
// 此判定），不静默留在一口没人读的信箱里。
func (t *Task) closeDelivery() {
	t.mu.Lock()
	t.acceptingDelivery = false
	t.mu.Unlock()
}

// setAbort 捕获子 Run 的中止句柄（OnRunning 回调里调用）。
// 若 interrupt 已先行（abortRequested），立即执行——消除「中断早于子 Run
// 启动」的丢失窗口。
func (t *Task) setAbort(f func()) {
	t.mu.Lock()
	t.abort = f
	req := t.abortRequested
	t.mu.Unlock()
	if req && f != nil {
		f()
	}
}

// hasTask 报告注册表是否已有该任务对象（跨进程恢复判定：无 → 需 adopt 重建）。
func (r *Registry) hasTask(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.tasks[id]
	return ok
}

// adopt 跨进程恢复：注册表里没有该任务对象时，按 journal 身份**重建一个终态占位**，
// 供 restart 原地续跑（restart 只认 r.tasks 里的对象）。
//
// 状态取 TaskInterrupted 作为「上一进程未收尾」的保守落点——它既非 running
// （restart 会拒绝）也非 completed（避免误报「已完成」），语义上最贴近事实：
// 进程没了，任务无从收尾。resumedFrom 记为自身，TaskList 一眼看出这是续跑。
// outputFile 由调用方传入（journal 路径解析器在 Tool 侧，Registry 不持有它）。
func (r *Registry) adopt(id, name, toolName, outputFile string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return errors.New("task registry closed")
	}
	if _, ok := r.tasks[id]; ok {
		return nil // 竞态：已被别处重建
	}
	r.tasks[id] = &Task{
		ID:                id,
		Name:              name,
		ToolName:          toolName,
		Status:            TaskInterrupted,
		outputFile:        outputFile,
		resumedFrom:       id,
		acceptingDelivery: false,
		done:              make(chan struct{}),
		inbox:             make(chan core.Message, 16),
	}
	return nil
}

// usageSnapshot 读取当前累计用量的快照（mu 保护；checkpoint 落盘用）。
func (t *Task) usageSnapshot() core.Usage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Usage
}

// addUsage 把一轮已完成 LLMEnd 的用量实时入账到任务（runBackground 的 handler 包装调用）。
// 意义：子任务未达终态时（会话/宿主提前结束、后台任务被切断），其已完成轮的用量
// 仍计入 Registry.TotalUsage —— 否则这些已计费 token 只进事件流、不进 Session.Usage
// 聚合（真实场景验证 2026-08-16：审查子 agent 3 轮 23,001 token 因此丢失）。
// 任务完成时 Start 收尾会用 run 返回值覆盖 t.Usage（权威全量），增量仅对 running 阶段有意义。
func (t *Task) addUsage(u core.Usage) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Usage.Input += u.Input
	t.Usage.Output += u.Output
	t.Usage.CacheRead += u.CacheRead
	t.Usage.CacheWrite += u.CacheWrite
	t.Usage.Reasoning += u.Reasoning
	t.Usage.TotalTokens += u.TotalTokens
	t.Usage.Cost.Input += u.Cost.Input
	t.Usage.Cost.Output += u.Cost.Output
	t.Usage.Cost.CacheRead += u.Cost.CacheRead
	t.Usage.Cost.CacheWrite += u.Cost.CacheWrite
	t.Usage.Cost.Total += u.Cost.Total
}

// Abort 调子 Run 的 ac.Abort（AgentEnd finishReason=abort，非失败）；
// 无论子 Run 是否已启动都记录请求，供任务收尾判定 interrupted；子 Run 尚未启动
// （abort 未捕获）时，OnRunning 捕获后立即执行。
func (t *Task) Abort() {
	t.mu.Lock()
	t.abortRequested = true
	f := t.abort
	t.mu.Unlock()
	if f != nil {
		f()
	}
}

// TaskInfo TaskList 枚举项 / Snapshot 单任务快照。
type TaskInfo struct {
	ID         string     `json:"task_id"`
	Kind       string     `json:"kind,omitempty"` // agent = 子 agent；tool = promoted 工具任务（tooltask-*）
	Name       string     `json:"name,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
	Status     TaskStatus `json:"status"`
	Error      string     `json:"error,omitempty"`
	OutputFile string     `json:"output_file,omitempty"` // journal 路径（"" = 未启用落盘）
	// ParentTaskID 派发方任务 id（子 agent 派孙任务时 = 该子 agent 的 task id；
	// 主 Agent 直派 / 同步子运行为空）。让 TaskList 能对账派发链（孙任务挂在谁名下）。
	ParentTaskID string `json:"parent_task_id,omitempty"`
	// ResumedFrom 本任务由恢复哪个已结束任务而来（agent_resume；空 = 原生派发）。
	// 恢复链可追溯：TaskList 一眼看出「这是 task-xxx 的续跑」而不是一条新任务。
	ResumedFrom string `json:"resumed_from,omitempty"`
}

// Kind 取值：TaskList/压缩交接 [TaskStates] 里区分子 agent 与 promoted 工具任务
// （后者结果自动回传主会话、无 output_file，TaskOutput 不适用）。
const (
	TaskKindAgent = "agent"
	TaskKindTool  = "tool"
)

// ToolTaskInfo promoted 工具任务（tooltask-*）枚举项：宿主（Session）经
// SetToolTaskProvider 注入拉取闭包，与子 agent 任务在 TaskList / [TaskStates] 合并展示。
type ToolTaskInfo struct {
	ID           string
	Name         string
	Interrupting bool
}

// ToolTaskResult promoted 工具任务完成后的持久化结果（从会话 task_result 历史恢复）。
// Result 原样返回（不截断）；Status 与 TaskStatus 同口径（completed / failed /
// interrupted / abandoned / canceled / declined）。Error 仅 failed 时有值。
type ToolTaskResult struct {
	TaskID string
	Name   string
	Status string
	Result string
	Error  string
}

var (
	// ErrTaskNotFound 任务不存在（未知 taskId）。
	ErrTaskNotFound = errors.New("task not found")
	// ErrTaskFinished 任务已结束/被弃置（agent_send 投递给非 running 任务）。
	ErrTaskFinished = errors.New("task already finished")
	// ErrTaskInboxFull 任务消息队列已满（非阻塞写丢弃）。
	ErrTaskInboxFull = errors.New("task inbox full")
	// ErrTaskAbandoned 任务已弃置（恢复场景，Wait 拒绝）。
	ErrTaskAbandoned = errors.New("task abandoned")
)

// mergeUsage 合并两份用量（逐项相加）。注册表回收任务时用它把用量累计到
// accumulatedUsage（回收不丢账）。
func mergeUsage(a, b core.Usage) core.Usage {
	a.Input += b.Input
	a.Output += b.Output
	a.CacheRead += b.CacheRead
	a.CacheWrite += b.CacheWrite
	a.Reasoning += b.Reasoning
	a.TotalTokens += b.TotalTokens
	a.Cost.Input += b.Cost.Input
	a.Cost.Output += b.Cost.Output
	a.Cost.CacheRead += b.Cost.CacheRead
	a.Cost.CacheWrite += b.Cost.CacheWrite
	a.Cost.Total += b.Cost.Total
	return a
}

// finishedTask 是已结束任务的紧凑终态摘要（几十字节，不是 Task 对象）。
//
// 保留哪些字段：够回答「这个任务后来怎么样了」的查询 —— 状态、身份、归属、
// 用量、journal 路径（还原完整内容用）。**不**保留 channel/mutex/goroutine 绑定
// 状态（那是 Task 对象的部分，也是它占内存的根源）。
type finishedTask struct {
	name         string
	toolName     string
	status       TaskStatus
	parentTaskID string
	resumedFrom  string
	usage        core.Usage
	outputFile   string
	err          error
	result       string
	finishedAt   time.Time
}

// task 把摘要还原成一个**终态**Task 对象（供 get/Snapshot 的调用方使用）。
// 注意：这个 Task 是「壳」——它的 inbox/done 是新建的空通道，没有等待者；
// 它的作用只是承载状态字段（parentTaskID/status/usage 等）。
func (f finishedTask) task(id string) *Task {
	return &Task{
		ID:                id,
		Name:              f.name,
		ToolName:          f.toolName,
		Status:            f.status,
		Result:            f.result,
		Usage:             f.usage,
		Err:               f.err,
		outputFile:        f.outputFile,
		parentTaskID:      f.parentTaskID,
		resumedFrom:       f.resumedFrom,
		acceptingDelivery: false,
		done:              make(chan struct{}),
		inbox:             make(chan core.Message, 1),
	}
}

// finishedTaskCap / finishedTaskTTL 是终态摘要的保留上限（条数 / 时长）。
//
// 为什么要上限：摘要虽小，但「只增不减」的问题不能重演（见 Registry.finished 的注释）。
// 超出时按结束顺序淘汰最旧的 —— 完整内容仍在 journal 里，按 task id 随时能还原。
const (
	finishedTaskCap = 20000
	finishedTaskTTL = 24 * time.Hour
)

// SetTaskRehydrator 注入「按 task id 从 journal 还原已结束任务」的回落器。
//
// 用途：注册表不再保留已结束任务的对象（见 Registry.finished），但工具侧仍可能
// 按 id 查历史任务（TaskOutput / agent_resume / TaskList）。宿主提供这个回落器：
// 给 task id → 从 journal 读出终态（状态/结果/用量）→ 交回一个终态 Task。
//
// 回落器会在**注册表锁之外**被调用（它要读文件）——实现方不必自己加锁。
func (r *Registry) SetTaskRehydrator(fn func(taskID string) (*Task, bool)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rehydrate = fn
}

// reclaimTask 任务终态后回收：终态摘要进 finished、用量累计进 accumulatedUsage、
// 从 tasks 删除。完整内容按 task id 从 journal 还原（宿主注入的回落器）。
//
// 调用时机：任务终态确定、结果已投递之后（runAndFinalize 末尾）。
func (r *Registry) reclaimTask(t *Task) {
	if t == nil {
		return
	}
	t.mu.Lock()
	ft := finishedTask{
		name:         t.Name,
		toolName:     t.ToolName,
		status:       t.Status,
		parentTaskID: t.parentTaskID,
		resumedFrom:  t.resumedFrom,
		usage:        t.Usage,
		outputFile:   t.outputFile,
		err:          t.Err,
		result:       t.Result,
		finishedAt:   time.Now(),
	}
	t.mu.Unlock()

	r.mu.Lock()
	if _, live := r.tasks[t.ID]; live {
		delete(r.tasks, t.ID)
		r.finishedOrder = append(r.finishedOrder, t.ID)
		r.finished[t.ID] = ft
		// 用量累计（口径与 TotalUsage 一致：弃置的任务不计）。
		if ft.status != TaskAbandoned {
			r.accumulatedUsage = mergeUsage(r.accumulatedUsage, ft.usage)
		}
		r.evictFinishedLocked()
	}
	r.mu.Unlock()
}

// evictFinishedLocked 按数量/时长淘汰最旧的终态摘要（调用方持 r.mu）。
func (r *Registry) evictFinishedLocked() {
	cutoff := time.Now().Add(-finishedTaskTTL)
	for len(r.finishedOrder) > 0 {
		id := r.finishedOrder[0]
		ft, ok := r.finished[id]
		if !ok {
			r.finishedOrder = r.finishedOrder[1:]
			continue
		}
		if len(r.finishedOrder) <= finishedTaskCap && ft.finishedAt.After(cutoff) {
			return // 都还新鲜
		}
		delete(r.finished, id)
		r.finishedOrder = r.finishedOrder[1:]
	}
}

// Registry 后台任务注册表（并发安全）。
// defaultAsyncTaskTimeout 后台子 agent 任务的执行上限（超时 = 终止并按「超时」上报，
// 与逻辑失败区分）。默认 12h 是刻意的宽松值：1h 会砍掉仍在推进的长任务
// （大型迁移/长构建/长回归），而长时运行正是本 harness 的定位。
// 可用 SetAsyncTimeout 覆盖；不提供「无限」——无上限任务会一直占并发槽。
const defaultAsyncTaskTimeout = 12 * time.Hour

type Registry struct {
	mu    sync.Mutex
	tasks map[string]*Task
	// finished 是已结束任务的**紧凑终态摘要**（task id → 摘要）。
	//
	// 为什么不是把 Task 对象一直留着（2026-11-09 实测事故）：Task 带 channel/mutex/
	// goroutine 绑定状态，而注册表**只增不减**（全包没有一处 delete）→ 进程长跑时
	// 表涨到 65 万条（bridge 内存 2.5GB），且 List/TotalUsage/AbandonAll 每次都要
	// 遍历全表（还在持有 r.mu 时遍历 → 别的路径全排队；实测有 goroutine 在 r.mu 上
	// 等了 75 分钟，整条 dispatch 停摆 → 桌面端「所有工作区会话数都是 0」）。
	//
	// 现在的分工：tasks 只留「还在跑的」；已结束的进 finished（摘要，几十字节），
	// 完整内容（结果/轮次历史/产出文件）按 task id 从 **journal 还原**
	// （见 SetTaskRehydrator 与 agent_resume 的 journal 路径）。
	finished map[string]finishedTask
	// finishedOrder 是 finished 的插入序（= 结束序）：用于按时间/数量淘汰最旧的。
	finishedOrder []string
	// accumulatedUsage 是「已被回收的任务」的用量累计 —— 回收时不丢账
	// （TotalUsage = accumulatedUsage + 仍在表中的任务用量）。
	accumulatedUsage core.Usage
	// rehydrate 是宿主注入的「按 task id 从 journal 还原已结束任务」的回落器
	// （nil = 不注入 → 已结束任务只能靠 finished 摘要）。
	rehydrate    func(taskID string) (*Task, bool)
	sessionCtx   context.Context                                                                   // 批超时豁免的等待 ctx（Session 注入；nil = Background）
	onTaskDone   func(taskID, name, result string, status TaskStatus, usage core.Usage, err error) // 任务完成回调（宿主接线：自动回传主 Runtime）
	slots        *SlotPool                                                                         // 主池：写型子 agent（agent_spawn 等）
	auxSlots     *SlotPool                                                                         // 辅池：只读/轻量子 agent（宿主经 AuxSlots() 取用，如 subagent_explore）
	asyncCtx     context.Context
	asyncCancel  context.CancelFunc
	asyncTimeout time.Duration // 后台任务执行上限（0 = defaultAsyncTaskTimeout）
	wg           sync.WaitGroup
	closed       bool

	// promoted 工具任务（tooltask-*）接入点（Session 组装时接线；nil = 未接线）：
	// toolTasks 枚举在途已摘离任务（TaskList / [TaskStates] 合并展示）；
	// toolTaskInterrupt 精确中断路由（agent_interrupt → Session.InterruptTask → 批控制器）。
	toolTasks         func() []ToolTaskInfo
	toolTaskResult    func(string) (ToolTaskResult, bool)
	toolTaskInterrupt func(taskID string) error
}

// SetToolTaskProvider 注入 promoted 工具任务枚举闭包（Session 组装时接线；nil = 清除）。
func (r *Registry) SetToolTaskProvider(fn func() []ToolTaskInfo) {
	r.mu.Lock()
	r.toolTasks = fn
	r.mu.Unlock()
}

// SetToolTaskInterrupt 注入 promoted 工具任务精确中断路由（Session 组装时接线）。
func (r *Registry) SetToolTaskInterrupt(fn func(taskID string) error) {
	r.mu.Lock()
	r.toolTaskInterrupt = fn
	r.mu.Unlock()
}

// SetToolTaskResultProvider 注入 promoted 工具任务的持久化结果查询（Session 组装时接线）。
// 在途任务走 ToolTaskByID；已交付任务从会话 task_result 历史恢复，进程重启后仍可查。
func (r *Registry) SetToolTaskResultProvider(fn func(taskID string) (ToolTaskResult, bool)) {
	r.mu.Lock()
	r.toolTaskResult = fn
	r.mu.Unlock()
}

// ToolTaskByID 按 id 查询「在途的已摘离后台工具任务」（tooltask-*）。第二个返回值 = 是否找到。
// 这类任务没有 Task 实例（无 journal/无 done 通道），只有宿主提供的枚举闭包可查。
// 已交付任务不在在途集合内；查结果用 ToolTaskResultByID（持久化历史）。
func (r *Registry) ToolTaskByID(id string) (ToolTaskInfo, bool) {
	r.mu.Lock()
	fn := r.toolTasks
	r.mu.Unlock()
	if fn == nil {
		return ToolTaskInfo{}, false
	}
	for _, t := range fn() {
		if t.ID == id {
			return t, true
		}
	}
	return ToolTaskInfo{}, false
}

// ToolTaskResultByID 按 id 查询已交付的 promoted 工具任务结果。宿主把会话里持久化的
// task_result 消息接进来，因此进程重启 / 任务早已从在途集合消失后仍能查到。
func (r *Registry) ToolTaskResultByID(id string) (ToolTaskResult, bool) {
	r.mu.Lock()
	fn := r.toolTaskResult
	r.mu.Unlock()
	if fn == nil {
		return ToolTaskResult{}, false
	}
	return fn(id)
}

// InFlightDescendants 返回 parentID 名下仍在途的后台任务（running / interrupting），
// 按创建序（List 序）。派发链上的**后代**——子 agent 用它判断"我还有没等完的孙任务"。
// 只认直接后代（parentTaskID == parentID）：兄弟任务/主会话的其他任务与本 agent 无关，
// 混进来会让子 agent 为主会话的无关任务操心。未知 parentID = 空。
func (r *Registry) InFlightDescendants(parentID string) []TaskInfo {
	if parentID == "" {
		return nil
	}
	var out []TaskInfo
	for _, ti := range r.List() {
		if ti.ParentTaskID == parentID && (ti.Status == TaskRunning || ti.Status == TaskInterrupting) {
			out = append(out, ti)
		}
	}
	return out
}

// NewRegistry 创建注册表（主/辅两个并发槽池：默认容量 DefaultConcurrency = 1000，
// 可经 SetConcurrency / SetAuxConcurrency 运行期调整）。
func NewRegistry() *Registry {
	ctx, cancel := context.WithCancel(context.Background())
	return &Registry{
		tasks:        make(map[string]*Task),
		finished:     make(map[string]finishedTask),
		slots:        NewSlotPool(DefaultConcurrency),
		auxSlots:     NewSlotPool(DefaultConcurrency),
		asyncCtx:     ctx,
		asyncCancel:  cancel,
		asyncTimeout: defaultAsyncTaskTimeout,
	}
}

// SetConcurrency 调整主池容量（写型子 agent；<=0 = 恢复默认）。
// 在途任务不受影响（各自归还自己获取的池）；对之后的新派发立即生效。
func (r *Registry) SetConcurrency(n int) { r.slots.SetCapacity(n) }

// Concurrency 主池当前容量。
func (r *Registry) Concurrency() int { return r.slots.Capacity() }

// SetAuxConcurrency 调整辅池容量（只读/轻量子 agent，如 subagent_explore；<=0 = 恢复默认）。
func (r *Registry) SetAuxConcurrency(n int) { r.auxSlots.SetCapacity(n) }

// AuxConcurrency 辅池当前容量。
func (r *Registry) AuxConcurrency() int { return r.auxSlots.Capacity() }

// AuxSlots 辅池（宿主把它注入轻量工具的 Spec.Slots：explore 类任务占满辅池时，
// 主池的 agent_spawn 不被饿死——分池理由见 slots.go）。
func (r *Registry) AuxSlots() *SlotPool { return r.auxSlots }

// SetAsyncTimeout 覆盖后台子 agent 任务的执行上限（<=0 = 恢复默认 12h）。
// 大型迁移/长构建等单任务远超默认值的场景由宿主显式放大；
// 时间点语义 = 任务从入槽开跑起算（不含排队等待）。
func (r *Registry) SetAsyncTimeout(d time.Duration) {
	if d <= 0 {
		d = defaultAsyncTaskTimeout
	}
	r.mu.Lock()
	r.asyncTimeout = d
	r.mu.Unlock()
}

// currentAsyncTimeout 读取当前上限（未设置 → 默认）。
func (r *Registry) currentAsyncTimeout() time.Duration {
	r.mu.Lock()
	d := r.asyncTimeout
	r.mu.Unlock()
	if d <= 0 {
		return defaultAsyncTaskTimeout
	}
	return d
}

// SetSessionCtx 注入 Session 级 ctx：Wait 阻塞与槽等待豁免批超时的依据
// （Session 组装时调用；nil = 不注入，Wait 用 Background）。
func (r *Registry) SetSessionCtx(ctx context.Context) {
	r.mu.Lock()
	r.sessionCtx = ctx
	r.mu.Unlock()
}

// SetOnTaskDone 注入任务完成回调（线程安全；宿主组装时调用）。任务收尾时若
// 未被 AbandonAll 弃置且无宿主 Wait 在途 → 携最终状态与用量调用一次。
// usage = 该任务全量用量（含成本 µUSD，与 TaskEnd.Usage / Registry.Task.Usage 同源）——
// 宿主据此把「任务花了多少」随结果一并回传（Session.PushTaskResultUsage → 事件携
// TaskResultDelivered.Usage）；后台任务成本不实现 ToolUsageProvider 单通道，
// 本回调即宿主在**结果返回时刻**拿到用量的唯一入口。
// 宿主接线典型动作：Session.PushTaskResultUsage 推结果进主会话 + 唤醒 run loop。
func (r *Registry) SetOnTaskDone(fn func(taskID, name, result string, status TaskStatus, usage core.Usage, err error)) {
	r.mu.Lock()
	r.onTaskDone = fn
	r.mu.Unlock()
}

// waitCtx 批超时豁免的等待 ctx。
func (r *Registry) waitCtx() context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessionCtx != nil {
		return r.sessionCtx
	}
	return context.Background()
}

// StartOptions 后台任务启动参数（结构化，避免 Start* 方法签名继续膨胀）。
type StartOptions struct {
	ToolName string
	Name     string
	// TaskID 调用方预生成的 id（v4 TaskCreated hook 在启动前需要 task_id）。
	// 空 = 由 Registry 生成；非空时必须唯一。
	TaskID    string
	OnStarted func(taskID string) // 任务登记后、goroutine 启动前同步回调（TaskStarted 占位契约）
	// Slots 本任务使用的并发槽池（nil = Registry 主池）。宿主可注入独立池
	// （如 Registry.AuxSlots()）让不同工具族互不饿死。
	Slots *SlotPool
	// JournalPath journal 路径解析器：start() 在 Task 构造期调用（此处才拿到生成 id），
	// 产物随构造赋值 → 发布前就绪、无竞态窗口；返回错误/nil 解析器 = 不落盘。
	JournalPath func(taskID string) (string, error)
	// ParentTaskID 发起本任务的后台任务 id（子 agent 用 agent_spawn 派孙任务时 = 该子
	// agent 自己的 task id，由 ToolContext.TaskId 透传）。非空 → 终态结果投该父任务的
	// inbox（父 loop 消费），不触发 OnTaskDone（主会话推送）。父已结束/未知时自动回落
	// OnTaskDone，结果不丢（见 deliverToParent）。
	ParentTaskID string
	// ResumedFrom 本任务由恢复哪个已结束任务而来（agent_resume；"" = 原生派发）。
	// 仅供展示与追溯（TaskList/TaskInfo 透出恢复链）——不参与投递判定。
	ResumedFrom string
	// ReuseTaskID 复用已存在的 task id（会话级恢复的原地续跑路径，agent_resume）：
	// 非空时不新生成 id，而是把**同一个 task 对象**从终态重新驱动（见 Registry.resume）。
	// 语义要点（为什么不是「新建一条任务」）：
	//   - 同一 task_id、同一 Name/ToolName/ParentTaskID 与派发链——前端卡片、TaskList、
	//     结果回传都认同一个身份，恢复链无需靠 ResumedFrom 拼接；
	//   - journal 是 append-only：续跑在同一份 `<taskId>.jsonl` 追加新的 start 记录，
	//     跨进程时「最后一条 start + 它的 turn/result」即最后一个生命周期。
	ReuseTaskID string
	// InitialInbox 在任务登记后、goroutine 启动前预置的 inbox 消息。用于「用户对已结束
	// 子 agent 说话」：先原地续跑，再把这句话交给第一次 Poll —— 与运行中 agent_send
	// 走同一条 AgentUserMessage/转录链路，不会因为「恢复指令」而绕过事件。
	InitialInbox []core.Message
}

// Start 启动后台任务：并发槽阻塞获取（ctx 感知——调用方传 Session 级 ctx，
// 与批 ctx 无关，槽满排队不被批超时误杀）。run 在独立 goroutine 执行，
// 任务对象经参数传入（闭包引用返回值会撞「Start 返回前 goroutine 先跑」竞态）。
//
// 注意：槽满时本调用会**同步阻塞在调用方 goroutine**（历史上这是主 Agent 被
// 卡死的根因，见 slots.go DefaultConcurrency 注释）——调用方若是工具 Call，
// 整个工具批都会挂住。默认容量已抬到 1000，宿主也可按需调小/调大。
func (r *Registry) Start(parent context.Context, name string, run func(context.Context, *Task) (string, core.Usage, error)) (*Task, error) {
	return r.StartToolWithOptions(parent, StartOptions{Name: name}, run)
}

// StartTool starts a task while retaining its originating tool name for clients.
func (r *Registry) StartTool(parent context.Context, toolName, name string, run func(context.Context, *Task) (string, core.Usage, error)) (*Task, error) {
	return r.StartToolWithOptions(parent, StartOptions{ToolName: toolName, Name: name}, run)
}

// StartToolWithOnStarted 同 StartTool，额外在「任务登记后、goroutine 启动前」同步回调
// onStarted(taskID)：宿主借此先发 TaskStarted 事件 —— 保证「占位事件先于任何子运行事件」
// 的顺序契约（否则 agent_start 可能先到，前端拿不到 task_id 关联、任务卡无停止按钮）。
func (r *Registry) StartToolWithOnStarted(parent context.Context, toolName, name string, onStarted func(taskID string), run func(context.Context, *Task) (string, core.Usage, error)) (*Task, error) {
	return r.StartToolWithOptions(parent, StartOptions{ToolName: toolName, Name: name, OnStarted: onStarted}, run)
}

// StartToolWithOptions 结构化启动入口：JournalPath 解析器在 Task 构造期被调用
// （拿到生成 id），产物发布前就绪，供 TaskList/TaskOutput 透出。
func (r *Registry) StartToolWithOptions(parent context.Context, o StartOptions, run func(context.Context, *Task) (string, core.Usage, error)) (*Task, error) {
	return r.start(parent, o, run)
}

func (r *Registry) start(parent context.Context, o StartOptions, run func(context.Context, *Task) (string, core.Usage, error)) (*Task, error) {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return nil, errors.New("task registry closed")
	}
	// 会话级恢复的原地续跑（agent_resume）：复用已有 task 对象重跑，而不是新建。
	// 走独立函数是因为「对象来源」与「done 通道重建」两处与新建路径本质不同；
	// 收尾语义仍共用 runAndFinalize。
	if o.ReuseTaskID != "" {
		return r.restart(parent, o, run)
	}
	pool := o.Slots
	if pool == nil {
		pool = r.slots
	}
	release, err := pool.Acquire(parent)
	if err != nil {
		return nil, err
	}
	id := o.TaskID
	if id == "" {
		id = newTaskID()
	}
	// 预生成 id 的唯一性检查（正常 newTaskID 极低碰撞；调用方显式给 id 时更要守住）。
	r.mu.Lock()
	_, exists := r.tasks[id]
	r.mu.Unlock()
	if exists {
		release()
		return nil, fmt.Errorf("duplicate task id %q", id)
	}
	// journal 路径构造期解析（此处才拿得到生成 id）；失败降级为空（不落盘、任务照跑）
	outputFile := ""
	if o.JournalPath != nil {
		if p, perr := o.JournalPath(id); perr == nil {
			outputFile = p
		}
	}
	t := &Task{
		ID:                id,
		Name:              o.Name,
		ToolName:          o.ToolName,
		Status:            TaskRunning,
		outputFile:        outputFile, // 构造期赋值：早于 map 登记与 goroutine 启动，发布后不可变
		parentTaskID:      o.ParentTaskID,
		resumedFrom:       o.ResumedFrom,
		acceptingDelivery: true, // 子运行返回时 closeDelivery 关闭
		done:              make(chan struct{}),
		inbox:             make(chan core.Message, 16),
	}
	r.mu.Lock()
	r.tasks[id] = t
	r.mu.Unlock()

	// 预置 inbox 必须在 goroutine 启动前完成：子运行第一次 Poll 一定看得到。
	if err := pushInitialInbox(t, o.InitialInbox); err != nil {
		r.mu.Lock()
		delete(r.tasks, id)
		r.mu.Unlock()
		release()
		return nil, err
	}

	// 先于 goroutine 启动回调：TaskStarted（占位）必然先于子运行事件（agent_start 等）到达宿主
	if o.OnStarted != nil {
		o.OnStarted(id)
	}

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() { // 释放槽 + 打开 done（Wait 阻塞点）
			release()
			close(t.done)
		}()
		r.runAndFinalize(t, run)
	}()
	return t, nil
}

// pushInitialInbox 把预置消息非阻塞写入任务 inbox。容量不足时返回 ErrTaskInboxFull
// （调用方必须回滚任务状态，不能留下「running 但消息没进去」的半启动任务）。
func pushInitialInbox(t *Task, msgs []core.Message) error {
	for _, m := range msgs {
		select {
		case t.inbox <- m:
		default:
			return ErrTaskInboxFull
		}
	}
	return nil
}

// restart 原地续跑：把**已结束的同一个任务**重新驱动（agent_resume 的会话级恢复路径）。
//
// 与新建路径（start）的差别只有三处：
//   - 对象来源：复用 r.tasks[o.ReuseTaskID] 而非 newTaskID() 造新对象；
//   - done 通道：终态时已 close，重跑需**重新分配**一个（Wait/TaskOutput 的阻塞点）；
//   - 终态清零：Result/Err/abort 复位，否则新生命周期读到上一轮的残留值。
//
// 终态可回 running 是本路径存在的**前提**——即刻意推翻「done 一次性关闭」的旧契约。
// 旧契约的理由（终态已推送、复活会推两条终态）在会话级恢复下不再成立：这里的语义是
// 「同一个 agent 又跑了一轮」，宿主本就按同一 task_id 续看（重发 TaskStarted 让卡片
// 回到 running）。**保留的边界**：running/interrupting 的任务不可续（那是 agent_send /
// agent_interrupt 的活，并发写同一 ctx 会互相踩）——闸门在 agent_resume 入口判定。
func (r *Registry) restart(parent context.Context, o StartOptions, run func(context.Context, *Task) (string, core.Usage, error)) (*Task, error) {
	r.mu.Lock()
	t := r.tasks[o.ReuseTaskID]
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return nil, errors.New("task registry closed")
	}
	if t == nil {
		return nil, fmt.Errorf("%w: %s", ErrTaskNotFound, o.ReuseTaskID)
	}

	// 状态复位 + done 通道重建：必须在槽获取（可能长时间阻塞）**之前**完成，这样
	// Wait/TaskOutput 一被唤醒看到的就是「running + 全新 done」的一致视图。若先
	// Acquire 再重建，等待者可能读到旧 done（已关闭）而立刻返回上一轮的陈旧终态。
	t.mu.Lock()
	if t.Status == TaskRunning || t.Status == TaskInterrupting {
		t.mu.Unlock()
		return nil, fmt.Errorf("task %s is still %s — not resumable while running", t.ID, t.Status)
	}
	t.Status = TaskRunning
	t.Result = ""
	t.Err = nil
	t.abort = nil
	t.abortRequested = false
	t.acceptingDelivery = true // 续跑期重新接收孙任务结果投递（上一轮 closeDelivery 已关）
	t.resumedFrom = o.ResumedFrom
	t.done = make(chan struct{})
	t.mu.Unlock()

	pool := o.Slots
	if pool == nil {
		pool = r.slots
	}
	release, err := pool.Acquire(parent)
	if err != nil {
		// 槽获取失败：本次续跑**没有开始**。不能把任务留在 running（TaskList 会显示
		// 「在跑」却永远等不到结果），故如实回退为 failed + 原因，并打开 done 释放等待者。
		t.mu.Lock()
		t.Status = TaskFailed
		t.Err = err
		t.mu.Unlock()
		close(t.done)
		return nil, err
	}

	// 预置 inbox 必须在 goroutine 启动前完成；失败时把已置 running 的任务如实回退，
	// 否则 TaskList 会显示一个永远等不到结果的「在跑」任务。
	if err := pushInitialInbox(t, o.InitialInbox); err != nil {
		t.mu.Lock()
		t.Status = TaskFailed
		t.Err = err
		t.mu.Unlock()
		close(t.done)
		release()
		return nil, err
	}

	// TaskStarted（同一 id 重发）：前端据 task_started 把卡片从终态翻回 running
	if o.OnStarted != nil {
		o.OnStarted(t.ID)
	}

	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer func() {
			release()
			t.mu.Lock()
			d := t.done
			t.mu.Unlock()
			close(d)
		}()
		r.runAndFinalize(t, run)
	}()
	return t, nil
}

// runAndFinalize 执行子运行并结算终态（新建与续跑共用，防两条路径终态语义漂移）：
// 超时归因、终态判定、waiting/abandoned 短路、子→孙投递与主会话回传。
func (r *Registry) runAndFinalize(t *Task, run func(context.Context, *Task) (string, core.Usage, error)) {
	limit := r.currentAsyncTimeout()
	ctx, cancel := context.WithTimeout(r.asyncCtx, limit)
	defer cancel()
	result, usage, err := run(ctx, t)
	// 超时与逻辑失败区分：时限到点被终止时，err 往往是裸的
	// "context deadline exceeded"，用户会误读为任务本身出错而不知该放大上限还是改方向。
	// 用 r.asyncCtx.Err() 排除「会话关闭/AbandonAll 主动取消」这一类（那种不算超时）。
	if err != nil && ctx.Err() == context.DeadlineExceeded && r.asyncCtx.Err() == nil {
		err = fmt.Errorf("background task exceeded its time limit (%s) and was stopped; %w — the rounds completed so far are kept in its journal (readable via TaskOutput); split the task into smaller ones, or ask the user to raise the background-task limit in settings", limit, err)
	}
	t.mu.Lock()
	abandoned := t.Status == TaskAbandoned // AbandonAll 已标记 → 不改终态、不通知（防往新会话乱推）
	status := t.Status
	if !abandoned {
		t.Result, t.Usage, t.Err = result, usage, err
		switch {
		case t.abortRequested:
			status = TaskInterrupted
		case err != nil:
			status = TaskFailed
		default:
			status = TaskCompleted
		}
		t.Status = status
	}
	waiting := t.waiting // 宿主 Wait 在途：结果已由 Wait 消费，不重复推送
	t.mu.Unlock()
	if abandoned || waiting {
		return
	}
	// 子 agent 再派子 agent：结果投回**发起方子 agent 的 inbox**（其 Poll drain
	// 在下个 stop 轮消费）——不进主会话，避免主 Agent 收到一条自己没派过的任务
	// 结果而误判/重复委派。父已结束/未知/inbox 满 → 返回 false，回落主会话推送
	//（宁可主会话收到一条，也不让结果彻底丢失）。
	if t.parentTaskID != "" && r.deliverToParent(t, result, status, err) {
		return
	}
	if r.onTaskDone != nil {
		// usage 同源 t.Usage（run 返回值已在上方写入）——回调里不再读 t，避免锁外读竞态
		r.onTaskDone(t.ID, t.Name, result, status, usage, err)
	}
	// 终态已定、结果已投递 → 回收任务对象（终态摘要进 finished，用量累计）。
	// 完整内容按 task id 从 journal 还原（宿主注入的回落器，见 SetTaskRehydrator）。
	r.reclaimTask(t)
}

// ParentTaskIDOf 返回某任务发起方的后台任务 id（"" = 主 Agent 直派 / 未知）。
// 宿主用它给终态事件标注归属（孙任务的结果不该在主会话里显示成「主会话自己的活」）。
func (r *Registry) ParentTaskIDOf(taskID string) string {
	if r == nil || taskID == "" {
		return ""
	}
	// 快路径：终态摘要里有 parentTaskID，不必走 get（更不必读 journal）。
	// 这条路径很热 —— 宿主给每个终态事件标归属都调它。
	r.mu.Lock()
	t, live := r.tasks[taskID]
	ft, done := r.finished[taskID]
	r.mu.Unlock()
	if live {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.parentTaskID
	}
	if done {
		return ft.parentTaskID
	}
	tt, err := r.get(taskID)
	if err != nil {
		return ""
	}
	tt.mu.Lock()
	defer tt.mu.Unlock()
	return tt.parentTaskID
}

// deliverToParent 把任务终态投回发起方子 agent 的 inbox（子→孙派发的结果通道）。
// 父仍在 running 且仍接收投递（acceptingDelivery）时非阻塞写入并返回 true；父未知/
// 已收尾/已关闭接收/inbox 满（16）返回 false，调用方回落到 OnTaskDone（主会话）——
// 宁可主会话多收一条，也不让结果彻底丢失。
// 判据与写入同持父任务锁：与父侧 closeDelivery 严格互斥，杜绝"写进了没人读的信箱"。
// 投递的是 core.NewTaskResultMessageWithStatus —— 与 Session.PushTaskResult 同一个
// 构造器，主会话与子 loop 拿到的是同一种消息（内容块类型也同源，非仅文案相同）。
func (r *Registry) deliverToParent(t *Task, result string, status TaskStatus, err error) bool {
	parent, gerr := r.get(t.parentTaskID)
	if gerr != nil {
		return false
	}
	// 与 Session.PushTaskResult 同一个构造器 → 与主会话 task_result 消息逐字同源
	msg := core.NewTaskResultMessageWithStatus(t.ID, t.Name, result, string(status), err)
	parent.mu.Lock()
	defer parent.mu.Unlock()
	if parent.Status != TaskRunning || !parent.acceptingDelivery {
		return false
	}
	select {
	case parent.inbox <- msg:
		return true
	default:
		return false // inbox 满（16 条未消费）：回落主会话
	}
}

// Send 向任务投递消息（agent_send）：非阻塞写 Task.inbox（满则丢弃返回
// ErrTaskInboxFull——工具层转结果文本回传 LLM）。已结束/未知任务报错。
func (r *Registry) Send(id, msg string) error {
	t, err := r.get(id)
	if err != nil {
		return err
	}
	t.mu.Lock()
	done := t.Status != TaskRunning
	t.mu.Unlock()
	if done {
		return ErrTaskFinished
	}
	select {
	// agent_send 送的是"别人对你说的话"（非任务结果）→ user 文本消息，与投递前语义一致
	case t.inbox <- core.NewUserMessage(core.Content{Type: core.ContentTypeText, Content: msg}):
		return nil
	default:
		return ErrTaskInboxFull
	}
}

// Wait 阻塞等待任务完成（宿主可选 API，不再面向模型——agent_wait 已移除，结果自动回传）：
// 用 Session 级 ctx（豁免批超时）。返回子运行最终回复与错误（abort 非失败：Err 为空）。
// 在途 Wait 置 waiting：任务完成时跳过 OnTaskDone（结果已由 Wait 消费，不重复推送）。
func (r *Registry) Wait(id string) (string, error) {
	// 已结束的任务：终态摘要里就有结果/错误 —— **立即返回**。
	// （不能走 get：被回收后 get 给的是合成壳，它的 done 通道永远是新的、不会关 → 永久阻塞。
	//  这正是 2026-11-09 改回收后 TestBackgroundTaskContextExceededFails 挂住的原因。）
	r.mu.Lock()
	ft, done := r.finished[id]
	r.mu.Unlock()
	if done {
		if ft.status == TaskAbandoned {
			return "", ErrTaskAbandoned
		}
		return ft.result, ft.err
	}
	t, err := r.get(id)
	if err != nil {
		return "", err
	}
	t.mu.Lock()
	abandoned := t.Status == TaskAbandoned
	if !abandoned {
		t.waiting = true
	}
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.waiting = false
		t.mu.Unlock()
	}()
	if abandoned {
		return "", ErrTaskAbandoned
	}
	select {
	case <-t.done:
	case <-r.waitCtx().Done():
		return "", r.waitCtx().Err()
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Result, t.Err
}

// Interrupt 中断任务（agent_interrupt）：先原子标记 interrupting，再调子 Run 的
// ac.Abort。调用成功表示请求已受理；最终状态在子 Run 收尾后变为 interrupted。
// tooltask-*（promoted 工具任务）不在本注册表 —— 路由宿主精确中断
// （Session.InterruptTask → 批控制器取消该任务自身 ctx）；未接线 → 明确未知任务错误。
func (r *Registry) Interrupt(id string) error {
	if strings.HasPrefix(id, "tooltask-") {
		r.mu.Lock()
		fn := r.toolTaskInterrupt
		r.mu.Unlock()
		if fn == nil {
			return ErrTaskNotFound
		}
		return fn(id)
	}
	t, err := r.get(id)
	if err != nil {
		return err
	}
	t.mu.Lock()
	if t.Status != TaskRunning {
		t.mu.Unlock()
		return ErrTaskFinished
	}
	t.Status = TaskInterrupting
	t.mu.Unlock()
	t.Abort()
	return nil
}

// List 枚举全部任务（TaskList / 压缩交接 [TaskStates]）：子 agent 注册表任务 +
// 宿主注入的 promoted 工具任务（tooltask-*，在途已摘离）合并同榜 —— 后台任务一处可见。
//
// 锁纪律：**不在持有 r.mu 时拿 t.mu，也不调用宿主注入的闭包**。
// 原来这里是「持 r.mu 遍历全部任务、逐个 t.mu.Lock()」——任务表只增不减（见
// r.tasks 的注释），临界区是 O(任务数) 的，期间任何走 Registry.get() 的路径
// （ParentTaskIDOf 是宿主给终态事件标注归属的必经路径）全部排队。
// 2026-11-09 实测：bridge 跑 18h 后有 goroutine 在 r.mu 上等了 75 分钟，
// 整条串行 dispatch 停摆 → 桌面端「所有工作区会话数都是 0、无法切会话」。
// 现在改成：锁内只取任务指针快照，释放 r.mu 后再逐个取 t.mu。
func (r *Registry) List() []TaskInfo {
	r.mu.Lock()
	tasks := make([]*Task, 0, len(r.tasks))
	for _, t := range r.tasks {
		tasks = append(tasks, t)
	}
	// 已结束任务的终态摘要（任务对象已被回收 → 摘要代替，见 Registry.finished）。
	fin := make([]finishedTask, 0, len(r.finished))
	finIDs := make([]string, 0, len(r.finished))
	for id, ft := range r.finished {
		fin = append(fin, ft)
		finIDs = append(finIDs, id)
	}
	toolTasks := r.toolTasks
	r.mu.Unlock()

	out := make([]TaskInfo, 0, len(tasks)+len(fin))
	for _, t := range tasks {
		t.mu.Lock()
		info := t.info()
		if t.Err != nil {
			info.Error = t.Err.Error()
		}
		out = append(out, info)
		t.mu.Unlock()
	}
	for i, ft := range fin {
		info := TaskInfo{
			ID:           finIDs[i],
			Kind:         TaskKindAgent,
			Name:         ft.name,
			ToolName:     ft.toolName,
			Status:       ft.status,
			OutputFile:   ft.outputFile,
			ParentTaskID: ft.parentTaskID,
			ResumedFrom:  ft.resumedFrom,
		}
		if ft.err != nil {
			info.Error = ft.err.Error()
		}
		out = append(out, info)
	}
	if toolTasks != nil {
		// 宿主注入的枚举闭包：同样在锁外调用（它可能回头访问注册表）。
		for _, tt := range toolTasks() {
			st := TaskRunning
			if tt.Interrupting {
				st = TaskInterrupting
			}
			out = append(out, TaskInfo{
				ID:       tt.ID,
				Kind:     TaskKindTool,
				Name:     tt.Name,
				ToolName: tt.Name,
				Status:   st,
			})
		}
	}
	return out
}

// Snapshot 单任务快照（TaskOutput 的数据源）：任意状态任务可得（含 abandoned ——
// get 对全状态返回对象，见 registry.go 底部）；未知 id → ErrTaskNotFound。
// 组装规则与 List 一致（Error 含 t.Err 文本）。
func (r *Registry) Snapshot(id string) (TaskInfo, error) {
	t, err := r.get(id)
	if err != nil {
		return TaskInfo{}, err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	info := t.info()
	if t.Err != nil {
		info.Error = t.Err.Error()
	}
	return info, nil
}

// Done 返回任务完成时关闭的通道（宿主/工具阻塞等待用）。
// 未知任务返回 nil（调用方按「无法等待」处理，退回快照语义）。
func (r *Registry) Done(id string) <-chan struct{} {
	t, err := r.get(id)
	if err != nil {
		return nil
	}
	return t.done
}

// info 组装 TaskInfo（调用方需已持 t.mu；outputFile 不可变字段直读亦安全）。
func (t *Task) info() TaskInfo {
	return TaskInfo{
		ID:           t.ID,
		Kind:         TaskKindAgent,
		Name:         t.Name,
		ToolName:     t.ToolName,
		Status:       t.Status,
		OutputFile:   t.outputFile,
		ParentTaskID: t.parentTaskID, // 构造期不可变，免锁直读
		ResumedFrom:  t.resumedFrom,  // 构造期不可变，免锁直读
	}
}

// ResumedFrom 返回本任务的恢复来源 id（构造期赋值、发布后不可变，免锁直读）。
func (t *Task) ResumedFrom() string { return t.resumedFrom }

// Close cancels all asynchronous tasks and waits for their goroutines to exit.
func (r *Registry) Close(ctx context.Context) error {
	r.mu.Lock()
	if !r.closed {
		r.closed = true
		r.asyncCancel()
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// 同进程共享注册表的场景下旧任务仍会跑到 done，但新 Session 经 Wait 拒绝）。
func (r *Registry) AbandonAll(reason string) {
	// 锁纪律同 List：锁内只取快照，逐个 t.mu 在锁外取（见 List 的注释）。
	r.mu.Lock()
	tasks := make([]*Task, 0, len(r.tasks))
	for _, t := range r.tasks {
		tasks = append(tasks, t)
	}
	r.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		if t.Status == TaskRunning {
			t.Status = TaskAbandoned
		}
		t.mu.Unlock()
	}
}

// TotalUsage 全部任务用量合计（Session.Usage/Cost 合成——后台任务成本跨 Run 不丢；
// 不持久化，恢复后随 AbandonAll 丢弃）。
// 统计口径：除 TaskAbandoned 外，执行中（含 interrupting）的已完成轮增量和所有终态
// 都计入。目的：会话/宿主在后台任务未完成时提前结束，
// 其已完成轮的已计费 token 仍完整反映在 Session.Usage（真实场景验证 2026-08-16：
// 审查子 agent 3 轮 23,001 token 此前因此丢失，见 registry.go Task.addUsage）。
func (r *Registry) TotalUsage() core.Usage {
	// 锁纪律同 List：锁内只取快照，逐个 t.mu 在锁外取（见 List 的注释）。
	r.mu.Lock()
	tasks := make([]*Task, 0, len(r.tasks))
	for _, t := range r.tasks {
		tasks = append(tasks, t)
	}
	// 已被回收的任务的用量（回收时不丢账 —— 见 Registry.accumulatedUsage）。
	u := r.accumulatedUsage
	r.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		if t.Status == TaskRunning || t.Status == TaskInterrupting || t.Status == TaskCompleted || t.Status == TaskInterrupted || t.Status == TaskFailed {
			u.Input += t.Usage.Input
			u.Output += t.Usage.Output
			u.CacheRead += t.Usage.CacheRead
			u.CacheWrite += t.Usage.CacheWrite
			u.Reasoning += t.Usage.Reasoning
			u.TotalTokens += t.Usage.TotalTokens
			u.Cost.Input += t.Usage.Cost.Input
			u.Cost.Output += t.Usage.Cost.Output
			u.Cost.CacheRead += t.Usage.Cost.CacheRead
			u.Cost.CacheWrite += t.Usage.Cost.CacheWrite
			u.Cost.Total += t.Usage.Cost.Total
		}
		t.mu.Unlock()
	}
	return u
}

// get 按 id 查任务（三级：还在跑 → 终态摘要 → journal 还原）。
//
// 锁纪律：锁只用来读表；**回落器（读文件）在锁外调用** —— 见 Registry.rehydrate。
func (r *Registry) get(id string) (*Task, error) {
	r.mu.Lock()
	t, ok := r.tasks[id]
	if !ok {
		ft, ok2 := r.finished[id]
		rehydrate := r.rehydrate
		r.mu.Unlock()
		if ok2 {
			return ft.task(id), nil
		}
		// 最后回落：宿主注入的 journal 还原（跨进程 / 摘要已被淘汰）。
		if rehydrate != nil {
			if rt, ok3 := rehydrate(id); ok3 {
				return rt, nil
			}
		}
		return nil, fmt.Errorf("%w: %s", ErrTaskNotFound, id)
	}
	r.mu.Unlock()
	return t, nil
}
