package tools

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultMaxResponseSize = 20000
	defaultToolTimeout     = 5 * time.Minute

	// defaultMaxImageBytes 单张工具结果图片的 data URL 上限（3 MiB ≈ 2.2MB 原始字节）。
	// 取值依据：视觉模型的有效输入分辨率有限（长边 ~1568px 后收益骤减），
	// 而 data URL 会经 stdin 单行上限（bridge maxCommandLineBytes=4MiB）与
	// 会话 jsonl / 事件日志落盘——3MiB 是「够清晰 + 不撞任何链路闸门」的折中。
	defaultMaxImageBytes = 3 << 20
	// defaultMaxResultImages 单次工具结果携带图片数量上限（防一屏截图/整目录读图刷爆上下文）。
	defaultMaxResultImages = 4

	// defaultMaxMediaBytes 单个媒体资产的上限（按 MediaRef.Bytes 计；与 media.MaxAssetBytes
	// 同源：4K PNG 约 10-20MB，32MB 留足余量）。媒体块只有引用、没有 data URL，闸门按 ref
	// 登记的原始字节判。
	defaultMaxMediaBytes = 32 << 20
	// defaultMaxResultMedia 单次工具结果携带媒体数量上限（与图片同口径；image_gen 的 n 默认 1，
	// 模型要 4 张也放得下）。
	defaultMaxResultMedia = 4
)

// toolStuckTimeout 取消后等待工具退出的硬上限：工具忽略 ctx 时不再无限等待
// （V2 P1-RUNTIME-03：防 Session Shutdown / 进程退出被第三方工具拖住）。
//
// **是 var 不是 const**：回归网要跑「判卡死」这条路径（见 TestStuckToolReclaimsTimeoutBox），
// 按真实值 5 s 跑会把测试套件拖慢 5 秒；测试里临时改小、跑完还原。
var toolStuckTimeout = 5 * time.Second

// Engine 是 ToolEngine 的默认实现：注册、并发受限的顺序/并行执行、事件上报。
type Engine struct {
	tools       map[string]Tool
	maxParallel int
	maxResponse int
	// maxScriptResponse 脚本路径（编排脚本里的 tools.x(...)）单次结果硬上限（0 = 不限）。
	// 与 maxResponse 是两套口径：脚本要能零损耗读到完整结果，见 scriptTruncate。
	maxScriptResponse int
	// spillDir 截断落盘目录（"" = 不落盘）。见 WithSpillDir。
	spillDir       string
	spillMu        sync.Mutex    // 保护 spillLastSweep（清扫节流）
	spillLastSweep time.Time     // 上次清扫时间
	toolTimeout    time.Duration // 单次工具执行兜底超时（工具可经 ToolTimeoutProvider 覆盖）

	// 图片闸门（ToolImageProvider 产出经此过滤；0 = 不限）。
	maxImageBytes int // 单张图片 data URL 上限（默认 3MB ≈ 2.2MB 原始字节，视觉模型足够）
	maxImages     int // 单次工具结果图片数量上限（默认 4）

	// 媒体闸门（MediaSink 产出经此过滤；0 = 不限）。与图片闸门**各自独立**：
	// 媒体块只有 MediaRef（字节在 media.Store），按 ref.Bytes 判体积，不进 data URL 预算。
	maxMediaBytes int // 单个媒体资产上限（默认 32MB，与 media.MaxAssetBytes 同源）
	maxMediaCount int // 单次工具结果媒体数量上限（默认 4）

	// taskAlphabet/taskIDPrefix 工具任务 id 生成（tooltask-<8位随机>；事件/占位结果/
	// 前端关联同源）。随机 id 与 subagent 侧 newTaskID 同设计（registry.go taskIDAlphabet）：
	// Engine 随 loop 重建（重启/切模型/切 persona）而重新实例化，递增序列会跨代归零 →
	// tooltask-1/tooltask-2 被多代任务复用，前端按 taskId 匹配历史块时发生串卡
	//（2026-08-30 实证：历代 read_file/todo_add 块被新一代 promote 事件误翻转）。
	taskIDSeq uint64 // 随机 id 冲突兜底序号（crypto/rand 为主，seq 混入保证进程内绝对唯一）

	// onRegisterConflict 工具重名注册回调（宿主据此发事件警告）；nil = 不上报。
	// 见 RegisterTool：同名同实例静默通过（hidden 档依赖），同名异实例上报。
	onRegisterConflict func(RegisterConflict)

	// hidden 被宿主按策略撤下的工具名（仍留在 tools 里：Tools() 还能列出，但模型
	// 看不到、也调不到）。粘性：重注册同名工具不会自动恢复可见（MCP 重连/插件重注册
	// 之后策略依然生效）。
	//
	// 为什么不「同名重注册成 hidden wrapper」：Go 只提升接口自身声明的方法，包装会
	// 丢掉 ApprovalRequired / ToolTimeoutProvider / PerCallTimeout / ReadOnlyTool 等
	// 可选接口 —— 审批、时限、只读判定全部静默失效（P1-01 复审判定的 blocking）。
	hidden map[string]struct{}

	// toolFilter 动态策略钩子（nil = 全放行）。与 hidden 的分工：
	//   - hidden 是**装配时**按名字拍下的快照，粘、可诊断（Tools() 仍列出）；
	//   - toolFilter 按**工具本身**判定，覆盖装配之后才注册的工具（MCP 断线重连、
	//     插件热装）—— 那些名字此前不在快照里，只靠 hidden 会漏成「策略外工具」。
	// 两者在 GetTool 与 ToolParams 上等价生效（都硬拦：模型看不到、调不到）。
	// 必须是纯函数且快（在 RLock 内调用）；不允许回调里再取引擎锁（死锁）。
	toolFilter func(Tool) bool

	lock sync.RWMutex
}

// newTaskID 生成 tooltask-<8位随机小写字母数字>（crypto/rand；字母表与 subagent 一致，
// 去 0/o/1/l/i 歧义字符）。失败回退时间戳 + 进程内序号混合（仍保证唯一）。
func (e *Engine) newTaskID() string {
	const alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		for i := range b {
			b[i] = alphabet[int(b[i])%len(alphabet)]
		}
		return "tooltask-" + string(b[:])
	}
	// crypto/rand 失败（极罕见）：时间戳 + 进程内序号混合兜底
	e.lock.Lock()
	e.taskIDSeq++
	seq := e.taskIDSeq
	e.lock.Unlock()
	return fmt.Sprintf("tooltask-%08x%04x", time.Now().UnixNano()&0xffffffff, seq&0xffff)
}

type Option func(*Engine)

// WithMaxParallel 设置并行执行的最大并发数（默认 8）。
func WithMaxParallel(n int) Option {
	return func(e *Engine) { e.maxParallel = n }
}

// SetMaxParallel 运行时设置并行上限（AgentLoop 装配时把 WithMaxParallelTools 同步给引擎）。
func (e *Engine) SetMaxParallel(n int) {
	if n <= 0 {
		return // 非法值忽略（保持当前）
	}
	e.maxParallel = n
}

// WithMaxResponseSize 设置工具响应的最大截断长度（默认 20000，0 表示不截断）。
func WithMaxResponseSize(n int) Option {
	return func(e *Engine) { e.maxResponse = n }
}

// WithSpillDir 设置「截断即落盘」的目录（"" = 关闭，行为与历史逐字节相同）。
//
// 为什么需要它：truncate 只保留头尾各一半，**中段直接消失**——模型只能看到
// 「[省略 122 MB]」然后重跑命令。实测本机历史里 680 条结果被截断、累计丢掉
// 1.17 GB 中段（最惨单条 122 MB，来自 `grep -rn --include=*` 扫到巨型文件）。
// 落盘后模型拿到的是「头 + 尾 + 完整文本的路径」，可以按需分段读，不必重跑。
//
// 目录由引擎惰性创建（0700），文件名 spill-<调用id>-<随机>.txt（0600）：
// 系统临时目录（与 bash 的结构化 spill 同一套约定），**不在工作区内** ——
// 文件工具接受绝对路径，所以模型读得到；但它不该进 git status 也不该被 grep 扫到。
func WithSpillDir(dir string) Option {
	return func(e *Engine) { e.spillDir = dir }
}

// WithMaxScriptResponseSize 设置**脚本路径**单次工具结果的硬上限（默认 1 MiB）。
//
// 与 maxResponse（模型路径 20 KB 头尾截断）是两件事：脚本能读大结果、JSON.parse 后只
// 取一个字段（成本几十 token），所以在读的那一步截断等于把零成本场景变成不可用。
// 见 scriptTruncate 的注释。
func WithMaxScriptResponseSize(n int) Option {
	return func(e *Engine) { e.maxScriptResponse = n }
}

// WithToolTimeout 设置单次工具执行的兜底超时（默认 5m，0 表示不设超时）。
// 未实现 ToolTimeoutProvider 的工具统一受此限制 —— 防单个失控工具挂死整个 agent；
// 实现该接口的工具可覆盖（>0 用自身值，<0 显式不受限）。
func WithToolTimeout(d time.Duration) Option {
	return func(e *Engine) { e.toolTimeout = d }
}

// WithMaxImageBytes 设置单张工具结果图片的 data URL 上限（默认 3MiB，0 = 不限）。
// 超限图片不进模型上下文（结果文本附明示说明，模型可见后有据可依地调整策略）。
func WithMaxImageBytes(n int) Option {
	return func(e *Engine) { e.maxImageBytes = n }
}

// WithMaxResultImages 设置单次工具结果携带图片的数量上限（默认 4，0 = 不限）。
func WithMaxResultImages(n int) Option {
	return func(e *Engine) { e.maxImages = n }
}

// WithMaxMediaBytes 设置单个媒体资产的上限（默认 32MiB，0 = 不限）。
// 超限媒体不进结果块（结果文本附明示说明，模型可见后改参数重试）。
func WithMaxMediaBytes(n int) Option {
	return func(e *Engine) { e.maxMediaBytes = n }
}

// WithMaxResultMedia 设置单次工具结果携带媒体的数量上限（默认 4，0 = 不限）。
func WithMaxResultMedia(n int) Option {
	return func(e *Engine) { e.maxMediaCount = n }
}

func NewToolEngine(opts ...Option) *Engine {
	e := &Engine{
		tools:             make(map[string]Tool),
		hidden:            make(map[string]struct{}),
		maxParallel:       8,
		maxResponse:       defaultMaxResponseSize,
		maxScriptResponse: defaultMaxScriptResponseSize,
		toolTimeout:       defaultToolTimeout,
		maxImageBytes:     defaultMaxImageBytes,
		maxImages:         defaultMaxResultImages,
		maxMediaBytes:     defaultMaxMediaBytes,
		maxMediaCount:     defaultMaxResultMedia,
	}
	for _, o := range opts {
		o(e)
	}
	return e
}

// RegisterTool 注册工具。
//
// 重名处理（Phase 0 起）：**不再静默覆盖**。
//
//   - 同名**同实例**（同一指针）：静默通过。这是 exposure "hidden" 档的依赖 ——
//     工具无法注销，撤下一个工具靠「用同名重新注册」实现（对齐 pi：
//     工具不能 unregister，只能重注册为 hidden）。若把重名改成报错，等于禁掉
//     hidden 档。
//   - 同名**不同实例**：保留「后注册者胜出」的历史行为（保持既有语义与测试），
//     但通过 onRegisterConflict 钩子上报，供宿主发事件警告。诊断信息只在
//     真撞名时出现，不污染正常路径。
func (e *Engine) RegisterTool(ctx context.Context, tool Tool) {
	e.lock.Lock()
	prev, existed := e.tools[tool.Name()]
	e.tools[tool.Name()] = tool
	cb := e.onRegisterConflict
	e.lock.Unlock()

	if existed && !sameToolInstance(prev, tool) && cb != nil {
		cb(RegisterConflict{
			Name:     tool.Name(),
			Previous: toolIdentity(prev),
			Incoming: toolIdentity(tool),
		})
	}
}

// HideTool 按名字撤下工具（策略关闭）：模型不可见（不进 ToolParams）、也调不到
// （GetTool 报错，直呼与脚本编排两条路径都拦）。工具实例与它的全部可选接口保持
// 原样 —— 与「重注册成 hidden wrapper」相反，后者会让审批/时限/只读判定失效。
//
// 粘性：之后同名重注册（MCP 重连、插件热更新）不会把工具变回可见；要恢复必须显式
// ShowTool。未注册的名字是 no-op（调用方可以按 Tools() 清单批量撤）。
func (e *Engine) HideTool(name string) {
	e.lock.Lock()
	defer e.lock.Unlock()
	if _, ok := e.tools[name]; !ok {
		return
	}
	e.hidden[name] = struct{}{}
}

// ShowTool 恢复被 HideTool 撤下的工具（同名的下一次注册不会自动恢复，见 HideTool）。
// 只清 hidden 名表；toolFilter 是另一层策略（按工具本身判定），仍拒绝时工具照样不可见 ——
// 要真正放开必须同时清除 filter（SetToolFilter(nil)）。
func (e *Engine) ShowTool(name string) {
	e.lock.Lock()
	defer e.lock.Unlock()
	delete(e.hidden, name)
}

// ToolHidden 该名字当前是否被策略撤下。
func (e *Engine) ToolHidden(name string) bool {
	e.lock.RLock()
	defer e.lock.RUnlock()
	_, ok := e.hidden[name]
	return ok
}

// SetToolFilter 安装动态策略钩子（nil = 清除）。见 Engine.toolFilter。
// 调用方负责钩子的线程安全与幂等：它会在每次 GetTool / ToolParams 里被调用。
func (e *Engine) SetToolFilter(fn func(Tool) bool) {
	e.lock.Lock()
	defer e.lock.Unlock()
	e.toolFilter = fn
}

// hiddenByPolicy 该工具当前是否被策略挡住（调用方必须持锁）。
func (e *Engine) hiddenByPolicy(t Tool) bool {
	if _, hidden := e.hidden[t.Name()]; hidden {
		return true
	}
	return e.toolFilter != nil && !e.toolFilter(t)
}

// sameToolInstance 判断两次注册是否为同一实例（同名同实例静默通过 —— hidden 档依赖）。
//
// 为什么不能直接写 `prev != tool`：接口值比较在「两侧动态类型相同、且该类型不可比较」
// 时（如带切片/映射字段的值类型工具）会 **panic**。旧实现是无条件覆盖、不会 panic
// ——引入撞名检测不能把「原本能注册的工具」变成进程崩溃。故先比类型，再按可比性退化。
func sameToolInstance(a, b Tool) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb {
		return false // 类型不同 ⇒ 必是不同实现
	}
	if ta.Comparable() {
		return a == b // 指针/可比较值：直接比较（唯一能判定「同一实例」的情形）
	}
	// 不可比较的值类型：拿不到稳定实例标识，按「不同实例」处理
	//（宁多发一条警告，不可 panic）。
	return false
}

// RegisterConflict 一次工具重名注册的信息（供宿主发事件警告）。
type RegisterConflict struct {
	Name     string
	Previous string // 先注册者的类型标识（取不到则为空）
	Incoming string // 后注册者的类型标识
}

// SetRegisterConflictHook 设置重名注册回调（宿主据此发事件告警）。
// nil = 不上报（默认），此时重名行为与本改动前完全一致。
func (e *Engine) SetRegisterConflictHook(fn func(RegisterConflict)) {
	e.lock.Lock()
	e.onRegisterConflict = fn
	e.lock.Unlock()
}

// toolIdentity 取工具的类型标识（用于撞名诊断文本）。非指针类型退化为空串。
func toolIdentity(t Tool) string {
	if t == nil {
		return ""
	}
	if d := reflect.TypeOf(t); d != nil {
		return d.String()
	}
	return ""
}

func (e *Engine) GetTool(_ context.Context, name string) (Tool, error) {
	e.lock.RLock()
	defer e.lock.RUnlock()
	if _, hidden := e.hidden[name]; hidden {
		// 明确说「被策略关闭」而不是「not registered」：模型据此改用别的路径，
		// 也不会把名字当成拼写错误反复重试。
		return nil, fmt.Errorf("tool %q is disabled by policy", name)
	}
	if t, ok := e.tools[name]; ok {
		if e.hiddenByPolicy(t) {
			return nil, fmt.Errorf("tool %q is disabled by policy", name)
		}
		return t, nil
	}
	// 未命中 → 外来命名兜底：
	//  1) 无歧义别名（toolAliases）静默解析 —— 模型习惯 Claude Code 的 Bash/Read/Write/…，
	//     这些名字含义唯一，替它翻译不会猜错工具（目标未注册时照常报错，绝不返回 nil 工具）。
	//  2) 其余返回带「did you mean」建议的错误 —— 模型据此自我修正，而不是拿着
	//     "is not registered" 继续瞎猜别的名字（实测 4 次：Bash / TodoWrite / todobash / task_list_check）。
	// 歧义名（如 TodoWrite 既可能指 todo_add 也可能指 todo_update）**不**自动解析：
	// 猜错工具比报错更糟，只给建议。
	// 注意：本方法持 RLock，建议计算必须用下面的纯函数（再取锁即死锁）。
	if alias, ok := toolAliases[name]; ok {
		if t, ok := e.tools[alias]; ok {
			if e.hiddenByPolicy(t) {
				return nil, fmt.Errorf("tool %q is disabled by policy", name)
			}
			return t, nil
		}
	}
	names := make([]string, 0, len(e.tools))
	for n := range e.tools {
		names = append(names, n)
	}
	sort.Strings(names) // 清单顺序确定（错误文本可断言），同 ToolParams 的理由
	return nil, fmt.Errorf("tool %q is not registered%s", name, toolSuggestion(name, names))
}

// Tools 返回**全部已注册工具**的快照（含 deferred/hidden/model-only），按名字典序排序。
//
// 与 ToolParams 的分工（Phase 2）：ToolParams 只回**声明给模型**的档位
// （direct/model-only），而编排型工具（codemode）的目录要**全部**档位 —— 分层是它自己
// 的职责（BuildCatalog 按 exposure 判定「可编排 / 可列举」，见 exposure.go）。本方法是
// 那个「列出全部」的面，**不加任何过滤**：漏掉 deferred 会让 MCP 工具在脚本里不可达
// （那是它的设计用途），过滤 hidden 则让编排方无从知道注册表里还有什么。
//
// 顺序确定（同 ToolParams 的理由）：调用方会逐项投影进描述，map 遍历顺序随机会让同一
// 集合两次生成的字节不同 —— provider 前缀缓存按字节匹配，抖动即整段失效（pi #10212）。
//
// 快照语义：返回的切片与注册表解耦（后续注册不影响本次结果）；并发安全（RLock）。
// 只读注册表本身，不改任何既有行为；调用方**不要**在持本表的情况下调用
// RegisterTool（与 GetTool 同款：本方法已释放锁才返回）。
func (e *Engine) Tools() []Tool {
	e.lock.RLock()
	names := make([]string, 0, len(e.tools))
	for name := range e.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Tool, 0, len(names))
	for _, name := range names {
		out = append(out, e.tools[name])
	}
	e.lock.RUnlock()
	return out
}

// VisibleTools 已注册且**未被策略撤下**的工具（模型视角的注册表）。
//
// 与 Tools() 的差别只有一处：hidden 与 toolFilter 拒绝的工具不出现。给模型看的清单
// （codemode 目录、技能能力清单）必须用它 —— 否则撤下的工具虽然调不到（GetTool 拦），
// 却仍然出现在 codemode 描述里，等于告诉模型「有这个工具」，是误导（P1-01 复核）。
func (e *Engine) VisibleTools() []Tool {
	e.lock.RLock()
	names := make([]string, 0, len(e.tools))
	for name := range e.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]Tool, 0, len(names))
	for _, name := range names {
		t := e.tools[name]
		if e.hiddenByPolicy(t) {
			continue
		}
		out = append(out, t)
	}
	e.lock.RUnlock()
	return out
}

// toolAliases 常见「外来命名」→ 本 harness 工具名。只收无歧义的一对一映射：
// 歧义的（如 TodoWrite 既可能指 todo_add 也可能指 todo_update）不自动解析，
// 改为返回带建议的错误，避免替模型猜错工具。大小写敏感（"BASH"/"READ" 走建议路径）。
// 只影响 GetTool 的解析，**不改** ToolParams()（schema 清单仍是本 harness 的原名）。
var toolAliases = map[string]string{
	"Bash": "bash", "Read": "read_file", "Write": "write_file",
	"Edit": "edit_file", "Glob": "glob", "Grep": "grep",
}

const (
	// maxAvailableToolNames 错误里兜底列出的已注册工具名上限（防超长错误文本刷爆上下文）。
	maxAvailableToolNames = 20
	// minToolNameSimilarity 「像同一个工具」的最少相似度（B6 口径：公共前缀 + 最长公共
	// 子串合计值，低于此宁可不猜）。
	minToolNameSimilarity = 3
	// minFileStemSimilarity 「像同一个文件名」的最少**连续**相同字符数（stem 比较，
	// 低于此宁可不猜）：文件名词干很短，只共享 2 个字符（"nope" vs "notes" 的 "no"）
	// 不足以断定模型想读哪个文件。
	minFileStemSimilarity = 3
)

// toolSuggestion 组装「工具未注册」错误的补充说明：可选的 did-you-mean + 有界的可用清单。
// 纯函数：只读入参、不取锁（GetTool 持 RLock 时调用）。
// names 需已排序（GetTool 保证；排序只影响清单顺序，评分本身与顺序无关）。
func toolSuggestion(name string, names []string) string {
	if len(names) == 0 {
		return " (no tools are registered)"
	}
	list := names
	if len(list) > maxAvailableToolNames {
		list = list[:maxAvailableToolNames]
	}
	available := strings.Join(list, ", ")
	if len(names) > len(list) {
		available += fmt.Sprintf(", … (%d tools total)", len(names))
	}
	if best := suggestToolName(name, names); best != "" {
		return fmt.Sprintf("; did you mean %q? (available: %s)", best, available)
	}
	return fmt.Sprintf(" (available: %s)", available)
}

// suggestToolName 为未注册的工具名挑一个「最可能想用」的已注册名；无够像的候选返回 ""。
// 纯函数：只读入参、无锁、无副作用（可安全在 GetTool 的 RLock 内调用）。
// 评分 = 公共前缀长度 + 最长公共子串长度（大小写不敏感），要求至少 minToolNameSimilarity
// 个连续字符相同，否则宁可不猜：
//   - 公共前缀让 todobash → todo_add（而非只看子串命中的 bash）；
//   - 公共子串让 task_list_check → TaskList、check_read_file → read_file（前缀为 0 也能命中）。
//
// 同级取「公共前缀更长 → 公共子串更长 → 名字更短 → 字典序」，保证结果确定（可断言）。
func suggestToolName(name string, names []string) string {
	hits := rankNameMatches(name, names, 1, nil, toolNameCloseEnough)
	if len(hits) == 0 {
		return ""
	}
	return hits[0].name
}

// toolNameCloseEnough B6 原口径：公共前缀 + 最长公共子串合计 ≥ minToolNameSimilarity
// （工具名多是短复合词，前缀本身携带信息，故接受「前缀 + 子串」的合计分）。
func toolNameCloseEnough(m toolNameMatch) bool { return m.prefix+m.sub >= minToolNameSimilarity }

// rankNameMatches 是「工具名」与「文件名」两种 did-you-mean 建议共用的排序核心：
// 对每个候选按公共前缀长度 + 最长公共子串长度打分（大小写不敏感），用 accept 决定
// 「够不够像」，再按 betterThan 排序取前 limit 个（最好在前）。
// cmp 给出「比较用串」：nil = 用候选名本身（工具名场景）；文件名场景传入剥掉扩展名的
// stem（理由见 SuggestSimilarFileNames）。返回项的 name 始终是**原始候选名**（错误文案
// 里要展示的那个）。大小写不敏感全等的候选直接独占返回（最强信号，不再比分数）。
// 纯函数：只读入参、无锁、无副作用、不碰文件系统（GetTool 持 RLock 时也会调用）。
func rankNameMatches(target string, names []string, limit int, cmp func(string) string, accept func(toolNameMatch) bool) []toolNameMatch {
	if limit <= 0 {
		return nil
	}
	targetRunes := []rune(strings.ToLower(target))
	if len(targetRunes) == 0 {
		return nil // 空名无从比较：任何候选都是「0 分」，据它猜等于瞎猜
	}
	hits := make([]toolNameMatch, 0, len(names))
	for _, cand := range names {
		key := cand
		if cmp != nil {
			key = cmp(cand)
		}
		keyRunes := []rune(strings.ToLower(key))
		if len(keyRunes) == 0 {
			continue
		}
		prefix := commonRunePrefix(targetRunes, keyRunes)
		m := toolNameMatch{name: cand, runes: keyRunes, prefix: prefix, sub: 0}
		if prefix == len(targetRunes) && prefix == len(keyRunes) {
			return []toolNameMatch{m} // 全等：唯一合理答案
		}
		m.sub = longestCommonRunes(targetRunes, keyRunes)
		if !accept(m) {
			continue
		}
		hits = append(hits, m)
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].betterThan(hits[j]) })
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

// SuggestSimilarFileNames 为「路径不存在」挑出同目录下最像的条目名（≤limit 个，最好在前）；
// 无够像的候选返回 nil。与 suggestToolName 同源（同一打分、同一确定性排序、同一全等短路），
// 纯函数：只读入参、无锁、不碰文件系统 —— 目录由调用方（tools/builtin）读，
// 本函数不得取任何锁（GetTool 持 RLock 时也走这条路径）。
//
// 与工具名建议有两处刻意收紧，因为文件名比工具名短、且带固定后缀：
//   - 先剥扩展名（fileStem）再比：扩展名只有 2-4 字符，拿全名比时 ".go"/".md" 自身就够
//     3 字命中（"alpha.go" 会命中 "beta.go"），建议沦为噪声并可能把模型带到错文件上；
//   - 门槛只看最长公共**连续**子串（fileStemCloseEnough），不接受「1 字前缀 + 2 字子串」
//     这类弱重叠（"nope" vs "notes" 只共享 "no"）。
func SuggestSimilarFileNames(target string, names []string, limit int) []string {
	hits := rankNameMatches(target, names, limit, fileStem, fileStemCloseEnough)
	if len(hits) == 0 {
		return nil
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.name)
	}
	return out
}

// fileStemCloseEnough 文件名门槛：至少 minFileStemSimilarity 个连续相同字符。
// 词干很短，两三字符的重叠信息量太低，宁可不猜（猜错文件比报错更糟，同 GetTool 取舍）。
func fileStemCloseEnough(m toolNameMatch) bool { return m.sub >= minFileStemSimilarity }

// fileStem 取目录条目的「词干」：去掉最后一个扩展名（"main_test.go" → "main_test"）。
// 无扩展名（Makefile）→ 整个名字；纯隐藏文件（.env / .gitignore）→ ""（无从比较：
// 拿 ".env" 与 ".eslintrc" 比只会产出噪声建议，调用方跳过空 stem）。
// 不用 filepath.Ext 的理由：它对 ".env" 返回整个名字（把文件名的全部当扩展名），
// 这里需要「无 stem = 不猜」的显式语义。
func fileStem(name string) string {
	base := filepath.Base(name)
	if dot := strings.LastIndex(base, "."); dot > 0 {
		return base[:dot]
	}
	if strings.HasPrefix(base, ".") {
		return ""
	}
	return base
}

// toolNameMatch 一次「未注册名 vs 已注册名」的相似度打分（suggestToolName 内部用）。
type toolNameMatch struct {
	name   string
	runes  []rune
	prefix int // 公共前缀长度
	sub    int // 最长公共连续子串长度
}

func (m toolNameMatch) score() int { return m.prefix + m.sub }

// betterThan 同级比较（全部相等时按字典序，保证确定性）。
func (m toolNameMatch) betterThan(o toolNameMatch) bool {
	switch {
	case m.score() != o.score():
		return m.score() > o.score()
	case m.prefix != o.prefix:
		return m.prefix > o.prefix
	case m.sub != o.sub:
		return m.sub > o.sub
	case len(m.runes) != len(o.runes):
		return len(m.runes) < len(o.runes)
	}
	return m.name < o.name
}

// commonRunePrefix 两个 rune 序列的公共前缀长度。
func commonRunePrefix(a, b []rune) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

// longestCommonRunes 最长公共连续子串长度（滚动 DP，O(len(a)·len(b))；工具名很短，开销可忽略）。
func longestCommonRunes(a, b []rune) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	best := 0
	for i := 1; i <= len(a); i++ {
		for j := range cur {
			cur[j] = 0 // 本行重置（prev/cur 交替复用）
		}
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				cur[j] = prev[j-1] + 1
				if cur[j] > best {
					best = cur[j]
				}
			}
		}
		prev, cur = cur, prev
	}
	return best
}

// ToolParams 返回所有已注册工具的厂商无关 schema，按工具名字典序排序。
// 排序是缓存命中的前提：map 遍历顺序随机，顺序抖动会让同一会话多轮请求的
// 工具 schema 前缀每次失配（provider 缓存按字节前缀匹配）。勿改为无序遍历。
// ToolParams 返回**声明给模型**的工具 schema 列表（exposure ∈ {direct, model-only}）。
//
// 排序与过滤的两条不变量（provider 侧缓存对 schema 抖动极敏感，见 e.tools 注释）：
//   - 名字排序固定（不随注册顺序/并发注册变化）；
//   - codemode/deferred/hidden 档**永不出现**在返回值里 —— hidden 是撤下工具的手段，
//     deferred 由 tool_search 现查（否则 MCP 工具会重新把描述撑爆，pi #10212）。
//
// 过滤之后交给 LoadoutProvider（编排型工具用它给已声明工具的描述追加「也可从脚本
// 调用」片段，对齐 pi prepareLoadout）。provider 按名字排序依次应用，保证可复现。
// maxToolDescriptionRunes 单条工具描述的字符上限（MCP/插件自述可能上千行；
// 前缀缓存与额度都按 token 付，保留能正确调用工具的部分即可）。
const maxToolDescriptionRunes = 1200

func clampToolDescription(desc string) string {
	r := []rune(desc)
	if len(r) <= maxToolDescriptionRunes {
		return desc
	}
	const tail = " …[truncated]"
	keep := maxToolDescriptionRunes - len([]rune(tail))
	return string(r[:keep]) + tail
}

func (e *Engine) ToolParams(ctx context.Context) ([]core.ToolSchema, error) {
	e.lock.RLock()
	names := make([]string, 0, len(e.tools))
	for name := range e.tools {
		names = append(names, name)
	}
	sort.Strings(names)

	schemas := make([]core.ToolSchema, 0, len(e.tools))
	providers := make([]string, 0, 1)
	for _, name := range names {
		t := e.tools[name]
		if e.hiddenByPolicy(t) {
			continue
		}
		if !DeclaredToModel(t) {
			continue
		}
		desc := t.Description()
		if cd, ok := t.(ContextDescriber); ok {
			// 按调用方上下文给描述。**描述必须与调用方状态无关**（静态字节）：
			// tools 是前缀缓存第一段，任何每请求变化的值（cwd 等）都会让整段
			// system+历史失效。动态状态（cwd）只走工具结果，见 tools/builtin/bash.go。
			desc = cd.DescribeFor(ctx)
		}
		// codemode 的描述是**工具目录**（可调用工具的清单/MCP 能力提示），不是说明
		// 文案；截断会删掉目录项，模型就看不到能调用的工具。它按目录大小自然变化，
		// 但只在工具集变化时变（本 Run 已由 frozenToolSchemas 冻结）。
		if t.Name() != "codemode" {
			desc = clampToolDescription(desc)
		}
		schemas = append(schemas, core.ToolSchema{
			Name:        t.Name(),
			Description: desc,
			Parameters:  t.Parameters(),
		})
		if _, ok := t.(LoadoutProvider); ok {
			providers = append(providers, name)
		}
	}
	e.lock.RUnlock()

	// loadout 钩子在锁外跑（实现方可能读别的工具表/查 MCP 连接状态，持锁调用极易死锁）。
	for _, name := range providers {
		e.lock.RLock()
		t := e.tools[name]
		e.lock.RUnlock()
		lp, ok := t.(LoadoutProvider)
		if !ok {
			continue // 快照期间的并发重注册：跳过而不是崩
		}
		if out := lp.PrepareLoadout(ctx, schemas); out != nil {
			schemas = out
		}
	}
	return schemas, nil
}

// Sequence 顺序执行，结果与输入调用顺序对齐（薄封装：审批 + runBatch 串行语义）。
// 执行前统一审批：需要人工确认的调用先收集、逐个请求决策（整轮暂停），
// 拒绝/超时的调用 Block 回传（不执行），其余正常执行。非并行工具（CanParallel=false）
// 在 runBatch 内按顺序启动（前一个完成后一个才开始），保持原串行语义。
func (e *Engine) Sequence(ctx context.Context, calls []core.ToolCall, handler events.EventHandler) ([]core.ToolResult, error) {
	decisions, err := e.preApprove(ctx, calls, handler)
	if err != nil {
		return nil, err
	}
	return e.runBatch(ctx, calls, handler, decisions, nil, 0), nil
}

// Parallel 并行执行（受 maxParallel 约束），结果与输入调用顺序对齐（薄封装：
// 审批 + runBatch 并行语义）。
// 审批语义与 Sequence 相同（执行前统一收集，并行组共享同一决策表）。
func (e *Engine) Parallel(ctx context.Context, calls []core.ToolCall, handler events.EventHandler) ([]core.ToolResult, error) {
	decisions, err := e.preApprove(ctx, calls, handler)
	if err != nil {
		return nil, err
	}
	return e.runBatch(ctx, calls, handler, decisions, nil, 0), nil
}

// RunBatch 批执行（agents.runTools 走此）：统一审批 + runBatch 核心，支持运行时 promote。
// batch 为批控制器（Session.PromoteTask 经此摘离运行中工具）；promoteAfter > 0 = 自动摘离阈值
// （决策 #5，默认关）。decisions 非 nil = 调用方已批前统一审批（跳过；runTools 传 nil，
// 由本方法审批——与 Sequence/Parallel 审批语义一致）。
func (e *Engine) RunBatch(ctx context.Context, calls []core.ToolCall, handler events.EventHandler,
	decisions map[string]bool, batch *BatchController, promoteAfter time.Duration) ([]core.ToolResult, error) {
	rich := make(map[string]approvalDecision, len(decisions))
	for id, ok := range decisions {
		rich[id] = approvalDecision{approved: ok}
	}
	if decisions == nil {
		var err error
		rich, err = e.preApprove(ctx, calls, handler)
		if err != nil {
			return nil, err
		}
	}
	return e.runBatch(ctx, calls, handler, rich, batch, promoteAfter), nil
}

// runBatch 逐调用建 toolTask 执行（决策 #2：每调用一个独立 goroutine + reparentable ctx），
// 等待可被 promote 摘离。返回结果与 calls 对齐：
//   - 正常完成 → 真实结果（与输入顺序一致）；
//   - promote 摘离 → 占位 {task_id,status:"running"}（真实结果稍后经 onDone 自动回传）；
//   - ctx 取消（run abort / 批超时）→ 未摘离任务取消（结果文本 = 取消原因），已摘离任务存活。
//
// 启动语义由工具自声明驱动：非并行工具（CanParallel=false）按序启动（前一个完成后一个
// 才开始——原 Sequence 语义）；并行工具立即启动，受 maxParallel 信号量约束（原 Parallel 语义）。
//
// **混批（同一批里既有串行又有并行工具）的确切语义**（这一段以前没写清，导致「串行工具
// 到底会不会和并行工具同时跑」只能靠读实现猜）：
//
//   - 串行工具只等**前一个串行工具**（同批里更早的并行工具**不等**）；
//   - 并行工具立即启动，彼此之间只受 maxParallel 信号量约束；
//   - ⇒ 同一批里，一个串行工具**可能与并行工具同时在跑**。
//
// 为什么不等并行工具（而不是做成严格互斥）：**promote 会把工具摘离成后台任务**。
// 严格互斥要求「串行工具开跑前，批里所有更早的任务都已结束」—— 而被摘离的并行工具
// 按设计要活到自然结束（可长达数分钟）⇒ 串行工具会被一个**已经摘离的后台任务**无限
// 拖住。现在的语义（只等前一个串行工具）与 promote 相容。
//
// 生产路径**根本不会混批**：agents.runTools 自己分桶 —— 先跑完串行桶（seq），再跑并行桶
// （par）（见 agents/agent_loop.go）。混批只在直接调 RunBatch 的第三方代码里出现。
// 想拿到「严格互斥」的语义，调用方自己分两批调即可（agents 就是这么做的）。
//
// promoteAfter > 0 时：运行超过阈值（工具可 DisableAutoPromote / AsyncPromoteAfter 覆盖）的
// 任务自动摘离（决策 #5）。batch nil = 不支持 promote（Sequence/Parallel 直跑语义）。
func (e *Engine) runBatch(ctx context.Context, calls []core.ToolCall, handler events.EventHandler,
	decisions map[string]approvalDecision, batch *BatchController, promoteAfter time.Duration) []core.ToolResult {

	results := make([]core.ToolResult, len(calls))
	tasks := make([]*toolTask, len(calls))
	doneCh := make(chan int, len(calls)) // 完成通知：goroutine 完成后投递下标（promote 后完成据 promoted 区分）
	var sem chan struct{}
	if e.maxParallel > 0 {
		sem = make(chan struct{}, e.maxParallel)
	}
	var promoteCh <-chan string
	if batch != nil {
		promoteCh = batch.promoteCh
	}

	pending := len(calls)
	// 一次性启动全部（promote 信号才能在任一任务运行期间被处理——串行等待必须移到
	// goroutine 内，否则慢的第一个串行工具会卡住启动循环，promote 无处响应）。
	// 串行语义（决策 #2 保留 Sequence）：非并行工具等上一个串行任务完成后再执行。
	// 串行判定分两层（2026-12「按具体命令 + 按资源」）：
	//   ① 调用级并发判定（tools.CallParallelizer）：只读命令连串行链都不进；
	//   ② 写调用之间按**资源键**排队（tools.CallResourceKeyer）：写不同文件的可并发，
	//      未声明资源（bash/脚本/插件）= 通配，与任何写调用冲突。
	// 冲突时等**最近一个冲突的前驱**，而不是「上一个串行调用」——后者让两个毫不相干
	// 的文件互相排队，却对 `edit_file a.go` 与 `bash: sed -i a.go` 无闸。
	isSerial := make([]bool, len(calls))
	serialPrev := make([]int, len(calls))
	keys := make([][]string, len(calls))
	for i, c := range calls {
		serialPrev[i] = -1
		tool, err := e.GetTool(ctx, c.Name)
		if err != nil {
			continue // 未注册：交给引擎标错，不参与调度
		}
		if ToolCanParallel(ctx, tool, c) {
			continue
		}
		isSerial[i] = true
		keys[i] = CallWriteResources(ctx, tool, c)
		for j := i - 1; j >= 0; j-- {
			if !isSerial[j] {
				continue // 只读调用不写，不构成资源冲突
			}
			if ResourcesConflict(keys[i], keys[j]) {
				serialPrev[i] = j
				break
			}
		}
	}

	launch := func(i int, c core.ToolCall) {
		rctx := core.NewReparentable(ctx)
		t := &toolTask{
			taskID: e.newTaskID(),
			index:  i,
			call:   c,
			rctx:   rctx,
			done:   make(chan struct{}),
		}
		// 单次任务时限：工具级 ToolTimeout/ToolTimeoutProvider 声明 → PerCallTimeout（读本次
		// 参数，如 bash timeout）覆盖，落在可摘离的 liftableTimeout 上——promote 时可 Lift
		// 解除（后台任务不限时），且解除对下层工具动态生效。
		taskCtx := context.Context(rctx.Context())
		if timeout := e.timeoutFor(ctx, c, false); timeout > 0 {
			t.lb = newLiftableTimeout(rctx.Context(), timeout)
			taskCtx = t.lb
		}
		t.taskCtx = taskCtx
		tasks[i], results[i].Id = t, c.Id
		if batch != nil {
			batch.mu.Lock()
			batch.tasks[t.taskID] = t
			batch.mu.Unlock()
		}
		go func(i int, t *toolTask) {
			// 收尾统一走 defer：**取消早退路径**（下面两处「等串行前驱 / 等信号量槽位」
			// 时被取消）原来直接 return，漏掉停表与退 watcher ⇒ 每次泄漏 1 个 timer
			// + 1 个 goroutine（rctx 的 watcher 最贵：长会话里能堆到几十万个，
			// 见 task.go release() 注释里的实测）。
			// 声明顺序 = 执行顺序的逆序（defer 是 LIFO）：先停表，再退 watcher。
			defer t.release()
			defer t.stopTimeout()
			// 串行批：等上一个串行任务完成（保持 Sequence 语义）；并行工具跳过。
			// 等待中取消 → 取消结果（防等待循环 deadlock）。
			if isSerial[i] && serialPrev[i] >= 0 {
				select {
				case <-tasks[serialPrev[i]].done:
				case <-rctx.Context().Done():
					t.result = core.ToolResult{Id: t.call.Id, Result: rctx.Context().Err().Error(), IsError: true}
					close(t.done)
					doneCh <- i
					return
				}
			}
			t.started.Store(time.Now().UnixNano())
			if sem != nil {
				select { // 信号量 ctx 感知：槽等待中取消 → 取消结果（防等待循环 deadlock）
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-rctx.Context().Done():
					t.result = core.ToolResult{Id: t.call.Id, Result: rctx.Context().Err().Error(), IsError: true}
					close(t.done)
					doneCh <- i
					return
				}
			}
			t.result = e.execute(t.taskCtx, t.call, handler, decisions, t.taskID)
			close(t.done)
			// promote 后完成：结果自动回传（close 之后保证结果已写；未摘离则不推、走收集）。
			// deliverOnce 与等待循环的 done-check 补发竞态安全（只交付一次）。
			if t.promoted.Load() && batch != nil {
				t.deliver(batch)
			}
			doneCh <- i
		}(i, t)
	}
	for i, c := range calls {
		launch(i, c)
	}

	// 自动摘离阈值（决策 #5）：每任务有效阈值 = 工具 AsyncPromoteAfter() 覆盖 / DisableAutoPromote
	// 禁用 / 否则批级 promoteAfter。deadline 锚 = 任务实际开始时间。
	autoAfter := make([]time.Duration, len(calls))
	autoAny := false
	for i, c := range calls {
		aa := promoteAfter
		if tool, err := e.GetTool(ctx, c.Name); err == nil {
			if da, ok := tool.(DisableAutoPromote); ok && da.DisableAutoPromote() {
				aa = 0 // 工具禁用自动摘离（用户主动 promote 仍可用）
			}
			if at, ok := tool.(AsyncPromoteAfter); ok {
				switch v := at.AsyncPromoteAfter(); {
				case v > 0:
					aa = v // 工具覆盖批级阈值
				case v < 0:
					aa = 0 // 显式禁用
				}
			}
		}
		autoAfter[i] = aa
		if aa > 0 {
			autoAny = true
		}
	}

	// markPromoted 摘离标记：promoted + Detach（存活过 run 结束/abort，决策 #3/#8）
	// + 解除时限（promote 后台任务 = 不限时，liftableTimeout.lift 对下层工具动态生效）。
	// 手动路径在 BatchController.Promote 同步执行（Promote 返回即已 Detach）；
	// 自动路径在定时器触发时执行。走 batch.detach（计数与手动路径统一、幂等）。
	markPromoted := func(t *toolTask) {
		if batch != nil {
			batch.detach(t)
			return
		}
		t.promoted.Store(true)
		t.rctx.Detach()
		if t.lb != nil {
			t.lb.lift()
		}
	}
	// finishPromote 占位结果 + pending-- + task_promoted 事件（每任务只写一次：
	// phOnce 保证手动信号与自动摘离、ctx 取消补写并发安全，不双重占位/不重复事件）。
	finishPromote := func(t *toolTask) {
		t.phOnce.Do(func() {
			results[t.index] = placeholderResult(t)
			pending--
			if handler != nil {
				handler(ctx, &events.TaskPromoted{
					TaskId:    t.taskID,
					Kind:      "tool",
					Name:      t.call.Name,
					Timestamp: time.Now(),
					EventType: events.TaskPromotedType,
				})
			}
		})
		// 竞态补发：promote 与完成同一瞬间（goroutine 的 promoted 检查先读到 false 而
		// 未交付）→ 此处已见 done → 补发交付（deliverOnce 保证只一次）。任务未完成则
		// 默认分支跳过，由 goroutine 完成路径交付。
		select {
		case <-t.done:
			if batch != nil {
				t.deliver(batch)
			}
		default:
		}
	}

	// 自动摘离定时器：武装到所有未摘离任务里最早的有效到期点；无 → 关闭（autoC nil）。
	var autoTimer *time.Timer
	autoC := func() <-chan time.Time {
		if autoTimer != nil {
			autoTimer.Stop()
			autoTimer = nil
		}
		if !autoAny {
			return nil
		}
		var next time.Time
		now := time.Now()
		for i, t := range tasks {
			if t == nil || t.promoted.Load() || autoAfter[i] <= 0 {
				continue
			}
			base := now
			if s := t.started.Load(); s > 0 {
				base = time.Unix(0, s)
			}
			// 未开始（串行批排队中）也武装：假设现在开始 → 定时器到 now+autoAfter 触发，
			// 触发时仍未开始则重武装（轮询直到任务真正开始，按实际开始时间计）。
			dl := base.Add(autoAfter[i])
			if !dl.After(now) {
				dl = now // 已到期：立即触发
			}
			if next.IsZero() || dl.Before(next) {
				next = dl
			}
		}
		if next.IsZero() {
			return nil
		}
		autoTimer = time.NewTimer(time.Until(next))
		return autoTimer.C
	}

	// 等待循环：收集已完成 / promote 摘离 / ctx 取消 / 自动摘离阈值
	for pending > 0 {
		select {
		case <-ctx.Done():
			// run abort / 批超时：未摘离任务取消；摘离任务不管（已 Detach，存活）
			for _, t := range tasks {
				if t != nil && !t.promoted.Load() {
					t.rctx.Cancel()
				}
			}
			// 硬上限等待（V2 P1-RUNTIME-03）：工具可能忽略 ctx 取消（第三方/插件工具
			// 不响应）——每个任务最多等 toolStuckTimeout（从取消起算），超时返回
			// tool_stuck 错误结果，绝不让 RunBatch 无限阻塞拖住 Session Shutdown / 进程退出。
			//
			// **共享一个 deadline**（改造前是「每个任务各等一次 toolStuckTimeout」
			// ⇒ 8 个不响应取消的工具 ⇒ 关停多等 8×5 = 40 s；而常量的注释读起来像
			// 「取消后等待工具退出的硬上限」= 5 s —— 读代码的人会以为 5 s，实际 40 s）。
			// 现在：所有任务共用一个 5 s 预算 ⇒ 最坏 5 s（与注释一致）。
			stuckDeadline := time.Now().Add(toolStuckTimeout)
			// abandon 判卡死后回收该任务的时限盒与 rctx watcher。
			//
			// 为什么：判卡死 = 这个任务被**放弃**（结果丢弃、工具 goroutine 仍挂着），
			// 而它的时限盒（timer + watcher）与 rctx 的 watcher goroutine 都会一直
			// 留着 ⇒ 每卡死一次漏一份。只对**未摘离**的任务做：摘离的是后台任务，
			// 它的 watcher 负责把「父取消」继续级联进去（停了就断链）。
			// 幂等：工具稍后返回时 goroutine 里的 defer 会再调一次（无害）。
			abandon := func(t *toolTask) {
				if t == nil {
					return
				}
				t.stopTimeout()
				t.release()
			}
			for i, t := range tasks {
				if t == nil {
					continue
				}
				if t.promoted.Load() {
					finishPromote(t) // 占位补写（promote 信号可能未及处理；phOnce 幂等）
					continue
				}
				remaining := time.Until(stuckDeadline)
				if remaining <= 0 {
					// 共享预算已用尽 ⇒ 后面的任务直接判卡住（不再各自等一轮）
					results[i] = toolStuckResult(t.call.Id)
					abandon(t)
					continue
				}
				select {
				case <-t.done:
					results[i] = t.result // 取消结果文本（execute 产出）
				case <-time.After(remaining):
					results[i] = toolStuckResult(t.call.Id)
					// 超时后不再等（goroutine 仍会结束，结果丢弃；进程不被拖住）
					abandon(t)
				}
			}
			if batch != nil {
				batch.release() // 批已返回：无在途摘离任务 → 立即回收（注销精确中断路由）
			}
			return results

		case id := <-promoteCh:
			batch.mu.Lock()
			t := batch.tasks[id]
			batch.mu.Unlock()
			if t != nil {
				finishPromote(t) // 标记 + Detach 已在 BatchController.Promote 同步完成
			}

		case i := <-doneCh:
			if tasks[i].promoted.Load() {
				continue // 已摘离：结果已走 onDone，占位已写入，不影响 pending
			}
			results[i] = tasks[i].result
			pending--

		case <-autoC():
			now := time.Now()
			for i, t := range tasks {
				if t == nil || t.promoted.Load() || autoAfter[i] <= 0 {
					continue
				}
				s := t.started.Load()
				if s > 0 && time.Unix(0, s).Add(autoAfter[i]).Before(now) {
					markPromoted(t)
					finishPromote(t)
				}
			}
		}
	}
	if batch != nil {
		batch.release() // 批已返回：无在途摘离任务 → 立即回收（注销精确中断路由）
	}
	return results
}

// DisableAutoPromote 可选接口（决策 #5）：工具声明永不被自动摘离（用户主动 promote 仍可用）。
type DisableAutoPromote interface {
	DisableAutoPromote() bool
}

// AsyncPromoteAfter 可选接口（决策 #5）：工具声明自动摘离阈值覆盖。
// >0 = 覆盖批级阈值；<0 = 显式禁用（同 DisableAutoPromote）；0 = 用批级阈值。
type AsyncPromoteAfter interface {
	AsyncPromoteAfter() time.Duration
}

// preApprove 工具轮执行前统一审批：收集需要确认的调用（ApprovalRequired 声明），
// 逐个发 ToolApprovalRequested 事件并等待用户决策。
// 返回 Id → 批准 的决策表（nil = 本轮无审批）；拒绝/超时 = false（调用将 Block）。
// approvalDecision 批前审批结论：approved + 「窗口用尽、无人决策」（后者必须与「拒绝」
// 分开措辞 —— 见 events.ErrApprovalTimeout）。
type approvalDecision struct {
	approved bool
	timedOut bool
	// reason 拒绝原因（hook deny 时带上来；空 = 沿用用户拒绝的默认文案）。
	reason string
}

func (e *Engine) preApprove(ctx context.Context, calls []core.ToolCall, handler events.EventHandler) (map[string]approvalDecision, error) {
	tc := events.ToolContextFrom(ctx)
	if tc == nil || tc.Approver == nil {
		// 没有审批通道：普通工具维持现状（不审批）；MandatoryApproval 工具必须 fail-closed，
		// 否则「当前会话没注入 approver」就是一条静默绕过强制审批的路径。
		blocked := map[string]approvalDecision{}
		for _, c := range calls {
			tool, err := e.GetTool(ctx, c.Name)
			if err != nil {
				continue
			}
			if ma, ok := tool.(MandatoryApproval); ok && ma.MandatoryApproval(ctx, c) {
				blocked[c.Id] = approvalDecision{approved: false}
			}
		}
		if len(blocked) > 0 {
			return blocked, nil
		}
		return nil, nil // 未注入审批（现状：不审批）
	}
	var pending []core.ToolCall
	approvers := make(map[string]events.Approver, len(calls))
	for _, c := range calls {
		if tool, err := e.GetTool(ctx, c.Name); err == nil {
			needs := false
			mandatory := false
			if ar, ok := tool.(ApprovalRequired); ok && ar.RequiresApproval(ctx, c) {
				needs = true // 工具自声明需审批（如 bash）——现状路径
			}
			// 宿主级强制审批：**先于**模式策略判定，且策略不能把 true 改回 false。
			// 只给插件写工具这类「第三方代码 + 不可逆副作用」用；只读工具不实现。
			if ma, ok := tool.(MandatoryApproval); ok && ma.MandatoryApproval(ctx, c) {
				needs = true
				mandatory = true
			}
			if !mandatory && tc != nil {
				if ap, ok := tc.Approver.(events.ApprovalPolicy); ok {
					// 模式策略覆盖：Auto → 不发起审批；Block/Required → 纳入审批通道
					// （能让 manual 模式强制审批不自声明的 write/edit）
					needs = ap.NeedsApproval(c)
				}
			}
			if needs {
				pending = append(pending, c)
				if mandatory {
					// 强制审批必须绕过 modeApprover（Auto 会同步 true），直接等会话审批器。
					approvers[c.Id] = unwrapApprover(tc.Approver)
				} else {
					approvers[c.Id] = tc.Approver
				}
			}
		}
	}
	if len(pending) == 0 {
		return nil, nil
	}
	decisions := make(map[string]approvalDecision, len(pending))
	for _, c := range pending {
		// 只有 ContextualApprover 能在注册阶段感知当前运行 ctx；Session 级
		// approvalWaiter 会在这里等待 FIFO 队首，因此非队首请求不会提前发事件。
		var (
			wait func(context.Context) (bool, error)
			err  error
		)
		approver := approvers[c.Id]
		if approver == nil {
			approver = tc.Approver
		}
		decided := false
		if da, ok := approver.(events.DecidedApprover); ok {
			// v4：hook/PermissionRequest 可在注册阶段直接 allow/deny —— 没有「等人」
			// 这件事，因此不再发 ToolApprovalRequested。
			wait, decided, err = da.BeginApprovalDecided(ctx, c)
		} else if ca, ok := approver.(events.ContextualApprover); ok {
			wait, err = ca.BeginApprovalWithContext(ctx, c)
		} else {
			// 兼容旧 Approver：保持原有「注册后发事件」调用协议。
			wait = approver.BeginApproval(c)
		}
		if err != nil {
			return nil, err
		}
		if wait == nil {
			return nil, fmt.Errorf("approver returned nil wait function for call %q", c.Id)
		}
		requested := handler != nil && !decided
		if requested {
			handler(ctx, events.WithAgentTaskID(ctx, &events.ToolApprovalRequested{
				RunId:        tc.RunId,
				RequestId:    c.RequestId,
				Id:           c.Id,
				Index:        c.Index,
				Name:         c.Name,
				Arguments:    c.Arguments,
				ParentCallId: c.ParentCallId,
				Depth:        c.Depth,
				Timestamp:    time.Now(),
				EventType:    events.ToolApprovalType,
			}))
		}
		// 审批收口事件（03 §7.1）：与 requested 成对；取消/超时/拒绝都必须收口，
		// 否则 UI 审批卡悬空（tools/engine.go 旧实现只在 ToolResponse 时清）。
		emitResolved := func(decision, reason string) {
			if !requested {
				return // 未发过 requested（hook 直接决策 / 无 handler）：没有可收口的卡
			}
			handler(ctx, events.WithAgentTaskID(ctx, &events.ToolApprovalResolved{
				RunId:     tc.RunId,
				Id:        c.Id,
				Name:      c.Name,
				Decision:  decision,
				Reason:    reason,
				Timestamp: time.Now(),
				EventType: events.ToolApprovalResolvedType,
			}))
		}
		ok, err := wait(ctx)
		var denied *events.ApprovalDeniedError
		if errors.As(err, &denied) {
			// 带原因的拒绝（PermissionRequest hook）：不中断整批，按拒绝结果回传模型。
			emitResolved(events.ApprovalDecisionDenied, denied.Error())
			decisions[c.Id] = approvalDecision{approved: false, reason: denied.Error()}
			continue
		}
		if errors.Is(err, events.ErrApprovalTimeout) {
			// 窗口用尽、用户没做决定：记「超时未决」并继续处理本批其余调用
			//（不是本轮审批失败 —— abort 等真错误才中断）。
			emitResolved(events.ApprovalDecisionTimeout, events.ErrApprovalTimeout.Error())
			decisions[c.Id] = approvalDecision{timedOut: true}
			continue
		}
		if err != nil {
			// 取消（ctx 取消 / 会话关闭）等：先收口审批卡，再把错误上抛（runTools 设 ac.Err）。
			emitResolved(events.ApprovalDecisionCancelled, err.Error())
			return nil, err // 打断（ctx 取消）等：本轮审批失败
		}
		if ok {
			emitResolved(events.ApprovalDecisionApproved, "")
		} else {
			emitResolved(events.ApprovalDecisionDenied, "")
		}
		decisions[c.Id] = approvalDecision{approved: ok}
	}
	return decisions, nil
}

// approverUnwrapper 模式/策略包装器可实现的解包协议（agents.modeApprover 实现）。
// tools 只认结构，不 import agents（避免循环依赖）。
type approverUnwrapper interface {
	Unwrap() events.Approver
}

// unwrapApprover 剥掉所有策略包装，拿到真正等待用户的审批器；
// 强制审批（MandatoryApproval）必须用它，否则 Auto 模式会当场同步批准。
func unwrapApprover(a events.Approver) events.Approver {
	for i := 0; i < 16; i++ {
		u, ok := a.(approverUnwrapper)
		if !ok {
			return a
		}
		next := u.Unwrap()
		if next == nil || next == a {
			return a
		}
		a = next
	}
	return a
}

// timeoutFor 单次调用的时限：工具级 ToolTimeout/ToolTimeoutProvider 声明 → PerCallTimeout
// （可读本次参数，如 bash timeout）覆盖。返回 0 = 不限时。时限由 runBatch 落到
// liftableTimeout 上（promote 可解除），execute 不再自行 WithTimeout（防双层定时器
// 快照——lift 只对最外层生效）。
//
// nested = 这是**编排脚本发起**的子调用（ExecuteOne，Depth>0）。子调用不套引擎默认
// 兜底：它的墙钟 owner 是编排方（codemode 的脚本预算 / ExecScope，超时由 clock 取消
// runCtx 级联），引擎默认在中间再插一道 5 分钟闸会把「远端本来要等 9 分钟」永远切断
// ——2026-11 实测：`wait_task{timeout_s:540}` 在 5m 处报 context deadline exceeded，
// 而 codemode 自己 ToolTimeout()=-1、脚本预算 10m，两边谁都没打算在 5m 收手。
// 工具**自己声明**的时限（bash 的 ToolTimeout/PerCallTimeout 等）对子调用照常生效 ——
// 那是工具契约，不是引擎兜底。
func (e *Engine) timeoutFor(ctx context.Context, c core.ToolCall, nested bool) time.Duration {
	timeout := e.toolTimeout
	declared := false
	tool, err := e.GetTool(ctx, c.Name)
	if err != nil {
		if nested {
			return 0 // 未知工具：调用本身会立刻失败，不必再挂一个兜底计时器
		}
		return timeout
	}
	if tp, ok := tool.(ToolTimeoutProvider); ok {
		switch t := tp.ToolTimeout(); {
		case t > 0:
			timeout, declared = t, true // 工具声明自身时限（信任工具作者）
		case t < 0:
			timeout, declared = 0, true // 显式不受限（如子 agent：生命周期由 abort/ctx 级联管理）
		}
	}
	if pt, ok := tool.(PerCallTimeout); ok {
		if v := pt.TimeoutForArgs(c.Arguments); v != 0 {
			timeout, declared = v, true
		}
	}
	if nested && !declared {
		return 0
	}
	return timeout
}

// truncatedRepairUnsafe 补全末尾结构可能改变语义的工具：这些工具一旦执行就会
// 写盘/起进程，不能拿“补出来的”参数冒险。只读工具（read_file/grep）补全后最多
// 多一次 not found，代价低，保持自动修复。
func truncatedRepairUnsafe(name string) bool {
	switch name {
	case "bash", "write_file", "edit_file":
		return true
	}
	return false
}

// execute 单次工具调用全流程：参数校验 → 拦截 → 执行 → 截断，全程事件上报。
// 实现 ToolUsageProvider 的工具（如子 agent）用量随结果与事件回传。
// 超时兜底：runBatch 已按本调用时限包了 liftableTimeout（见 timeoutFor 注释）；
// 防单个失控工具挂死整个 agent（LLM 调用有超时+重试，工具调用同样必须有兜底）。
// taskID 为该调用在批内的工具任务 id（tooltask-<seq>；ToolStart 携带，前端关联后台任务）。
func (e *Engine) execute(ctx context.Context, call core.ToolCall, handler events.EventHandler, decisions map[string]approvalDecision, taskID string) core.ToolResult {
	// 审批决策：拒绝/超时未决 = Block 回传（模型可见后可自行调整）。
	// 两者措辞必须不同：超时是「没人决策」，不是「用户否决」——否则模型会以为用户否掉了它
	//（用户报障同一原则：「超时之后要让 LLM 在上下文里知道用户未填写，否则模型会很疑惑」）。
	if decisions != nil {
		if d, exists := decisions[call.Id]; exists && !d.approved {
			msg := "user rejected the tool call (approval denied)"
			if d.reason != "" {
				msg = d.reason
			}
			if d.timedOut {
				msg = "approval timed out with no decision from the user: nobody approved or rejected this call in time, so it did NOT run. " +
					"Tell the user it is still pending (they may have been away or still reading), then either ask again or propose an alternative — do not treat this as a rejection."
			}
			return e.finish(ctx, handler, call, finishInput{result: msg, isErr: true})
		}
	}

	tool, err := e.GetTool(ctx, call.Name)
	if err != nil {
		return e.finish(ctx, handler, call, finishInput{result: err.Error(), isErr: true})
	}

	if handler != nil {
		tc := events.ToolContextFrom(ctx)
		handler(ctx, events.WithAgentTaskID(ctx, &events.ToolStart{
			RequestId:    call.RequestId,
			Index:        call.Index,
			Id:           call.Id,
			Name:         call.Name,
			Arguments:    call.Arguments, // 实际执行的参数 JSON（UI 展示「传了什么」）
			RunId:        runOf(tc),
			TaskId:       taskID,
			ParentCallId: call.ParentCallId,
			Depth:        call.Depth,
			Timestamp:    time.Now(),
			EventType:    events.ToolRunStartType,
		}))
	}

	// 参数语法修复（jsonpair）：LLM 的 tool arguments 常有流式截断/单引号/尾逗号等
	// 语法问题，先做语法级安全修复（只动语法不动语义，修不出合法 JSON 则原样回退），
	// 再用修复后的参数校验+执行。历史 ToolCall 保留原参（审计），ToolResponse.Arguments
	// 带实际执行参数（与 PreToolUse 改写同语义）。
	repairedArgs, repairedTruncated := RepairArgumentsWithInfo(call.Arguments)
	call.Arguments = repairedArgs
	if repairedTruncated && truncatedRepairUnsafe(call.Name) {
		return e.finish(ctx, handler, call, finishInput{
			result: "invalid params: arguments look truncated (auto-repair would have appended missing quotes/braces); re-send the full arguments instead of a partial one",
			isErr:  true,
		})
	}

	if err := tool.ValidParams(ctx, call.Name, call.Arguments); err != nil {
		// 明确回传失败原因：合法 JSON 但缺 schema 必填字段 → 中央层列出缺失字段
		//（全部工具 Parameters() 都声明 required，无需改各工具手写校验器）；
		// 非合法 JSON → 提示语法仍非法（修复失败）。
		msg := "invalid params: " + err.Error()
		if hint := missingFieldsHint(tool, call.Arguments); hint != "" {
			msg += "; " + hint
		} else if !json.Valid([]byte(call.Arguments)) {
			msg += "; arguments is not valid JSON (auto-repair failed)"
		}
		return e.finish(ctx, handler, call, finishInput{result: msg, isErr: true})
	}

	// 写守卫（V2 §8.2 / M16）：Exposure 守卫（GetTool）之后、真正调工具之前。
	//
	// 位置的三条理由：
	//  1. 在 GetTool 之后 —— 守卫拿到的是**解析过的**工具名（别名 Write→write_file
	//     已归位），且未注册工具仍走它一贯的 "not registered" 结果，不被守卫话术盖掉；
	//  2. 在 ValidParams 之后 —— 参数已做过语法修复，守卫读到的是实际要执行的 args；
	//  3. 在 BeforeCall / callTool 之前 —— 被拒的调用**不产生任何副作用**（不写盘、
	//     不起进程），但不能跳过 ToolStart/ToolResponse（finish 会发），否则 UI 上
	//     这次调用凭空消失，模型也看不到拒绝原因。
	//
	// 覆盖范围：ExecuteOne（CodeMode 脚本的 tools.write_file(...) 与子 agent）最终也
	// 走这里，因此一处装配即覆盖 direct + nested。
	// 嵌套记录槽：本次调用**自己**那一个 recorder（已有则沿用外层 —— 嵌套调用经
	// ExecuteOne 进来时不能新建，否则记录被切碎）。放在所有工具可见的 ctx 派生之前，
	// 保证 BeforeCall/Call/AfterCall 看到的是同一个 ctx。
	//
	// 为什么是引擎建而不是编排工具建：Tool.Call 只返回 (string, error)，工具没有任何
	// 通道把自己的 NestedCalls/嵌套用量写回 ToolResult；只有「引擎建、工具读」这条路
	// 才能让 finish() 拿到同一份 recorder（对齐 ImageSink/ExecSink 的槽范式）。
	// 非编排工具不碰它，finish 取到空记录 → NestedCalls 恒 nil，零行为变化。
	ctx = events.EnsureNestedRecorder(ctx)

	// 拦截点：BeforeCall 返回 Block 时跳过执行（如用户确认场景）
	if resp := tool.BeforeCall(ctx, call); resp.Block {
		return e.finish(ctx, handler, call, finishInput{result: "blocked: " + resp.Reasoning, isErr: true})
	}

	defer tool.AfterCall(ctx, call)

	// 结构化结果槽：**每次调用一个**，工具在 Call 内写、这里读一次。
	// 为什么必须是 ctx 槽而不是工具实例字段：主 agent 与后台子 agent 共享同一个 ToolEngine
	//（见 desktop/bridge），同一工具实例会被并发调用 —— 实例字段会互相清空/串味
	//（评审实测 3/300 复现「脚本路径拿到 nil，退化成 20KB 文本」）。
	structuredSink := &StructuredSink{}
	// 图片收集槽：每次调用独立（放 ctx）——并行批不得共享暂存，否则结果会张冠李戴
	//（见 tools.ImageSink 注释）。工具经 ImageSinkFrom(ctx).Add(...) 报告图片。
	sink := &ImageSink{}
	// 媒体收集槽：同为每次调用独立放 ctx。工具经 MediaSinkFrom(ctx).Add(...) 报告
	// 带 MediaRef 的媒体块（image_gen 等）—— 与 ImageSink 的内联 data URL 图片分开两槽。
	mediaSink := &MediaSink{}
	// 命令执行结局收集槽：同为「每次调用独立放 ctx」范式（ExecSink）——命令类工具
	// （bash 等）在 Call 内上报退出码/超时，引擎据此把「失败/超时」升级为结构化信号，
	// 而 **Call 仍返回 nil error**（否则下面 err != nil 分支会丢弃整个 out，非目标 1）。
	execSink := &ExecSink{}
	// 变更 diff 收集槽：同为「每次调用独立放 ctx」范式（DiffSink）——write/edit/
	// 文件工具在 Call 内上报本次调用对文件的变更。改造前它们把 diff 存在**工具实例
	// 字段**上 ⇒ 主 agent 与后台子 agent 并发时互相清空/串味（产出卡挂错文件）。
	diffSink := &DiffSink{}
	// 当前调用的 tooltask-* id 注入工具 ctx：bash 起常驻进程时据此发 TaskPromoted/
	// TaskEnd（让进程在会话里成为可见任务）。嵌套调用不经 execute ⇒ 拿不到这个 id。
	ctx = events.WithCallTaskID(ctx, taskID)
	out, err := callTool(tool, WithMediaSink(WithDiffSink(WithExecSink(WithImageSink(WithStructuredSink(ctx, structuredSink), sink), execSink), diffSink), mediaSink), call)
	if err != nil {
		return e.finish(ctx, handler, call, finishInput{result: err.Error(), isErr: true})
	}

	// 槽位读数：只有声明了 OutputSchemaProvider 的工具才认（未声明者写槽也不生效，
	// 契约与描述生成对齐）。nil = 退回文本路径。
	var structured []byte
	if _, ok := tool.(OutputSchemaProvider); ok {
		structured = structuredSink.Content()
	}
	usage := core.Usage{}
	if up, ok := tool.(ToolUsageProvider); ok {
		usage = up.Usage() // 子 agent 类工具回传本次执行用量
	}
	var diff *core.FileDiff
	if d, ok := diffSink.Diff(); ok {
		diff = d // ctx 槽优先（write/edit 已迁移到这里）
	} else if dp, ok := tool.(ToolDiffProvider); ok {
		diff = dp.Diff() // 兼容：仍在用实例字段的旧工具
	}
	// 执行结局（命令类工具经 ExecSink 上报；非命令类 ok=false → 结构体 nil，行为不变）。
	// 判定规则：超时/取消（输出为部分）必判失败；**非零退出只在工具声明
	// 「退出码=命令结果」之外才判失败**（SetExitAsResult：bash 声明了——git merge 冲突、
	// go build 失败都是命令的结果，不是工具坏了；codemode 没声明，脚本非零退出仍是失败）。
	// 无论是否 IsError，退出码/管道各段状态都进 ExecStatus（UI/遥测/模型输出都有）。
	// 注意：isErr 只影响 IsError/事件 code，**不影响 r.ToolError** —— 工具执行类失败不在此处
	// 写结构化 ToolError（只有工具自己产出的 TOOL_ERROR 信封才写）。
	// 2026-09-18（C5）更新：去重守卫（repeated_failed_call）**不再依赖 ToolError** —— 改为
	// per-run 失败账本（记录**所有** IsError 结果）+ **收窄的拦截条件**（「紧邻的上一轮工具轮」
	// 且「其间无状态变更」）。合法重跑（改完代码再 go build/go test）由「状态变更即清账」保护，
	// 见 agents/fileledger.go 的 failureLedger 与 FIX_PLAN_BATCH1.md 非目标 2。
	var execStatus *core.ExecStatus
	isErr := false
	if cmdText, code, timedOut, canceled, ok := execSink.Exit(); ok {
		pipeline := execSink.Pipeline()
		execStatus = &core.ExecStatus{ExitCode: code, TimedOut: timedOut, Canceled: canceled, Cwd: execSink.Cwd(), Pipeline: pipeline}
		// 先看每一段：`go test … | tail` 的整体退出码是 tail 的 0，单看 code
		// 会把测试失败记成成功。pipelineFailure 只把 build/test 等非良性段
		// 升级为失败，`grep | head` / `go test | grep` 的良性 1 不误伤。
		//
		// 多语句命令（`a | b; c | d`）由 bash 工具逐条采集，这里逐条生成说明；
		// 旧路径（只有 Pipeline 没有 records，如测试注入）按整条命令一条处理。
		records := execSink.PipelineRecords()
		if len(records) == 0 && len(pipeline) > 0 {
			records = []PipelineRecord{{Command: cmdText, Statuses: pipeline}}
		}
		pipelineBad := false
		var pipelineNotices []string
		for _, rec := range records {
			prefix := ""
			if len(records) > 1 {
				prefix = fmt.Sprintf("statement %d: ", rec.Index+1)
			}
			if bad, notice := pipelineFailureMsg(rec.Command, rec.Statuses, prefix); bad {
				pipelineBad = true
				pipelineNotices = append(pipelineNotices, notice)
			}
		}
		if pipelineBad {
			out += strings.Join(pipelineNotices, "")
		}
		benignNonzero := code != 0 && benignNonZeroExit(cmdText, code, out, pipeline)
		// 退出码只是命令结果（bash 声明）⇒ 只记 Outcome，不判 IsError。
		failOnExit := !execSink.ExitAsResult()
		switch {
		case timedOut:
			isErr = true // 超时：输出为部分，必须判失败
			execStatus.Outcome = "timeout"
		case canceled:
			isErr = true // 用户中断/会话关闭：不是命令自身失败
			execStatus.Outcome = "canceled"
		case pipelineBad:
			isErr = failOnExit
			execStatus.Outcome = "command_failed"
		case code != 0 && !benignNonzero:
			isErr = failOnExit // 真实失败（go build/test/lint 等）
			execStatus.Outcome = "command_failed"
		case code != 0 && benignNonzero:
			execStatus.Outcome = "benign_nonzero"
		default:
			execStatus.Outcome = "ok"
		}
	}
	// 图片类工具（read_file 读图 / 截图 / MCP image）回传图片内容块：文本照常截断，
	// 图片按 maxImageBytes 逐张过闸（超限丢弃 + 文本说明，模型知道有图但拿不到，
	// 比静默塞爆上下文好——对齐 provider.DowngradeImages 的「明示降级」语义）。
	// 失败路径同样过 truncate（超时的部分输出可能超长）。
	//
	// SkipTruncateProvider 是唯一的豁免：编排型工具（codemode）的输出预算由它自己
	// 按 max_output_tokens + spill 管理，被引擎再砍一刀会让「脚本已按模型要求筛过」
	// 的输出反而缺尾（设计文档 §4.2 阻断项 B）。豁免**只对文本**生效，图片闸门照旧。
	//
	// 脚本路径（codemode 的 tools.x(...)）另走 scriptTruncate：那里**不打洞**（见其注释）。
	text := out
	switch st, ok := tool.(SkipTruncateProvider); {
	case ok && st.SkipTruncate():
		// 自管预算（codemode 本体：max_output_tokens + spill）
	case IsScriptCall(ctx):
		text = e.scriptTruncate(out, call.Id)
	default:
		// 工具级响应上限：只有「内容必须连续」的工具实现（read_file）。
		// 默认仍是全局 20 KB 头尾截断；不豁免会 把 500 行切成前 10 KB + 后 10 KB。
		limit := e.maxResponse
		if rl, ok := tool.(ResponseLimitProvider); ok {
			if v := rl.ResponseLimit(); v > 0 {
				limit = v
			}
		}
		text = e.truncateTo(out, call.Id, limit)
	}
	text, images := e.limitImages(text, sink)
	text, mediaBlocks := e.limitMedia(text, mediaSink)
	return e.finish(ctx, handler, call, finishInput{
		result:     text,
		isErr:      isErr,
		usage:      usage,
		diff:       diff,
		images:     images,
		media:      mediaBlocks,
		exec:       execStatus,
		structured: structured,
	})
}

// limitImages 取本次调用收集的图片并做体积/数量闸门（tools.ImageSink）。
// 返回 (结果文本, 图片块)：无图片 → 文本原样、图片 nil。
// 被丢弃的图片在文本追加说明——模型明确知道「有图但我看不到」，可自行调整
// （降分辨率 / 换文本路径），而不是完全无从察觉。
func (e *Engine) limitImages(text string, sink *ImageSink) (string, []core.Content) {
	imgs := sink.Images()
	if len(imgs) == 0 {
		return text, nil
	}
	kept := make([]core.Content, 0, len(imgs))
	dropped := 0
	for _, c := range imgs {
		if c.Type != core.ContentTypeImage || c.Content == "" {
			continue
		}
		if e.maxImages > 0 && len(kept) >= e.maxImages {
			dropped++
			continue
		}
		if e.maxImageBytes > 0 && len(c.Content) > e.maxImageBytes {
			dropped++
			continue
		}
		kept = append(kept, c)
	}
	if dropped == 0 {
		return text, kept
	}
	note := fmt.Sprintf("\n\n[%d image(s) omitted: exceeds the per-image or per-result size/count limit (max %s/image, %d images/result)]",
		dropped, humanBytes(e.maxImageBytes), e.maxImages)
	if len(kept) == 0 {
		return text + note, nil
	}
	return text + note, kept
}

// limitMedia 取本次调用收集的媒体块并做体积/数量闸门（tools.MediaSink）。
// 与 limitImages 同一条纪律：被丢弃的写进结果文本（模型知道有产出但拿不到），
// 不静默。
//
// 字节按 MediaRef.Bytes 判（块里没有 data URL —— 字节在 media.Store 里）。
// 没有 Ref 的块不进这个槽（MediaSink.Add 已过滤）。
func (e *Engine) limitMedia(text string, sink *MediaSink) (string, []core.Content) {
	blocks := sink.Media()
	if len(blocks) == 0 {
		return text, nil
	}
	kept := make([]core.Content, 0, len(blocks))
	dropped := 0
	for _, c := range blocks {
		if e.maxMediaCount > 0 && len(kept) >= e.maxMediaCount {
			dropped++
			continue
		}
		if c.Ref != nil && e.maxMediaBytes > 0 && c.Ref.Bytes > int64(e.maxMediaBytes) {
			dropped++
			continue
		}
		kept = append(kept, c)
	}
	if dropped == 0 {
		return text, kept
	}
	note := fmt.Sprintf("\n\n[%d media item(s) omitted: exceeds the per-item or per-result size/count limit (max %s/item, %d media/result)]",
		dropped, humanBytes(e.maxMediaBytes), e.maxMediaCount)
	if len(kept) == 0 {
		return text + note, nil
	}
	return text + note, kept
}

// humanBytes 人类可读字节数（错误提示用）。
func humanBytes(n int) string {
	switch {
	case n <= 0:
		return "unlimited"
	case n >= 1<<20:
		return fmt.Sprintf("%dMB", n>>20)
	default:
		return fmt.Sprintf("%dKB", n>>10)
	}
}

// callTool 执行工具 Call 并把 panic 转为错误（工具崩溃不炸 agent 主流程，
// 错误进结果文本回传 LLM —— 模型可见后可自行调整）。
func callTool(tool Tool, ctx context.Context, call core.ToolCall) (out string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("tool %s panicked: %v", call.Name, r)
		}
	}()
	// 逐次注入调用 id（复制 ToolContext，见 events.WithCallId 的并发理由）：
	// 工具发「归属于本行」的事件（ToolOutput 的 tail 帧）全靠它。
	return tool.Call(events.WithCallId(ctx, call.Id), call.Name, call.Arguments)
}

// finishInput finish 的入参（字段多，用具名结构避免位置参数拼错）。
type finishInput struct {
	result     string
	isErr      bool
	usage      core.Usage
	diff       *core.FileDiff
	images     []core.Content   // 图片类工具产出的内容块（ToolImageProvider）
	media      []core.Content   // 媒体类工具产出的引用块（MediaSink；带 MediaRef，无字节）
	exec       *core.ExecStatus // 命令类工具的执行结局（ExecSink 旁路；nil = 不适用/未采集）
	structured []byte           // 结构化结果原文（OutputSchemaProvider；nil = 无）
}

// finish 构造结果并发出 ToolResponse 事件。
// Arguments 携带实际执行的参数（PreToolUse 改写后；历史 ToolCall 保留原参——审计用）。
// diff 为本次执行对文件的变更（ToolDiffProvider 产出；事件层携带，不进 LLM 上下文）。
func (e *Engine) finish(ctx context.Context, handler events.EventHandler, call core.ToolCall, in finishInput) core.ToolResult {
	// 嵌套记录汇入：编排型工具（codemode）经 ExecuteOne 发起子调用时，子调用的记录
	// 都挂在 ctx 的 NestedRecorder 上；到这里一次性取出挂到 ToolResult + 事件。
	//
	// 只在**最外层**调用（call.Depth == 0）取出：嵌套子调用也走同一个 finish，
	// 若它们也TakeRecord 会把累积记录提前清空。call.Depth 由 ExecuteOne 按
	// opts.Depth 填入，天然是这个判别式。
	//
	// 嵌套用量在**同一处**合并进本结果的 Usage：这是嵌套调用用量进入会话结算的
	// 唯一通道（嵌套调用不经 runBatch，AgentLoop 的父累加看不到它们），故合并一次
	// 不会与父累加重复计数。编排工具**不得**再把这份用量经 ToolUsageProvider
	// 上报一遍（那才会双计）——契约写在 tools/nested.go 的 ExecuteOne godoc 里。
	var nested []core.NestedCallRecord
	var hostOps *core.HostOps
	todoWrites := 0
	if call.Depth == 0 {
		if rec := events.NestedRecorderFrom(ctx); rec != nil {
			nested = rec.TakeRecord()
			in.usage = in.usage.Add(rec.TakeUsage())
			// 保留操作计数：与记录同源（同一个 recorder），但**独立**取出 —— 它不受
			// NestedMaxCalls 限额影响（见 core.NestedRecorder.TakeHostOps）。
			// 零值不挂指针：普通工具的事件里不该出现 `"host_ops":{}` 这种噪声。
			if h := rec.TakeHostOps(); !h.IsZero() {
				hostOps = &h
			}
			// 脚本里的 todo_* 改过清单吗？同样是**计数**而不是翻记录（记录会被限额丢弃，
			// 见 core.NestedRecorder.MarkTodoWrite）。
			todoWrites = rec.TakeTodoWrites()
		}
	} else if strings.HasPrefix(call.Name, "todo_") {
		// 嵌套 todo_*（编排脚本内，Depth>0）：自己不发工具事件，把「清单被改过」记到
		// 外层 recorder 上 —— 外层编排工具（codemode）收尾时据此代发待办快照。
		if rec := events.NestedRecorderFrom(ctx); rec != nil {
			rec.MarkTodoWrite()
		}
	}
	r := core.ToolResult{Id: call.Id, Result: in.result, IsError: in.isErr, Usage: in.usage, Blocks: buildResultBlocks(in.result, in.images, in.media), Exec: in.exec, NestedCalls: nested, Structured: in.structured}
	if hostOps != nil {
		r.HostOps = *hostOps
	}
	// 待办快照：属主 = **发起本次调用的运行**（ToolContext.Todos 由 AgentLoop 按 ac.Todo
	// 注入）。取在这里而不是工具里：工具实例是共享的、且不需要知道"现在是谁在调用我"；
	// 同时宿主拿到的是与该 run 的 run_id 严格配对的清单。
	//
	// 只取最外层（Depth==0），且有两种来源：
	//   - 本次调用就是 todo_*（模型直呼）；
	//   - 本次是编排调用、脚本里跑过 todo_*（todoWrites>0）—— 嵌套调用按契约不发事件，
	//     快照若不由外层代发就整条丢失（用户 2026-11 报障：codemode 里标完成，待办面板不动）。
	var todoSnap []events.TodoSnapshot
	if call.Depth == 0 && (todoWrites > 0 || strings.HasPrefix(call.Name, "todo_")) {
		if tc := events.ToolContextFrom(ctx); tc != nil && tc.Todos != nil {
			todoSnap = tc.Todos()
		}
	}
	if in.isErr {
		r.ToolError = parseToolError(in.result)
	}
	if handler != nil {
		tc := events.ToolContextFrom(ctx)
		// 事件 code：信封优先，否则兜底分类（兜底只进事件/遥测，绝不写 r.ToolError ——
		// 见 fallbackErrorCode 注释与 FIX_PLAN_BATCH1.md 非目标 2）。
		code := errorCode(r.ToolError)
		if code == "" && in.isErr {
			// 结构化结局优先：Exec.Outcome 是 engine 已经归一化的事实（command_failed /
			// timeout / canceled …），比再从 Result 文本猜稳定得多；尤其管道失败时
			// 整体 exit_code 可能是 0，文本里只有 FAIL。取消仍先于文本兜底（B5 语义）。
			if in.exec != nil {
				switch in.exec.Outcome {
				case "command_failed":
					// 命令失败时优先保留更具体的文本分类（file_not_found / shell_syntax /
					// policy_block / git_error …）；都没有才落通用的 command_failed。
					if c := fallbackErrorCode(in.result); c != "unclassified" {
						code = c
					} else {
						code = "command_failed"
					}
				case "timeout":
					code = "timeout"
				case "canceled":
					code = errorCodeCanceled
				}
			}
			if code == "" {
				if in.exec != nil && in.exec.Canceled {
					code = errorCodeCanceled
				} else {
					code = fallbackErrorCode(in.result)
				}
			}
		}
		handler(ctx, events.WithAgentTaskID(ctx, &events.ToolResponse{
			RequestId:    call.RequestId,
			Index:        call.Index,
			Id:           call.Id,
			Name:         call.Name,
			RunId:        runOf(tc),
			Arguments:    call.Arguments,
			Result:       r.Result,
			IsError:      r.IsError,
			ErrorCode:    code,
			Changed:      errorChanged(r.ToolError),
			Retryable:    errorRetryable(r.ToolError),
			NextAction:   errorNextAction(r.ToolError),
			Recovery:     errorRecovery(r.ToolError),
			Diff:         in.diff,
			Images:       in.images,
			Media:        in.media,
			Usage:        &r.Usage,
			Exec:         in.exec,
			ParentCallId: call.ParentCallId,
			Depth:        call.Depth,
			NestedCalls:  nested,
			HostOps:      hostOps,
			Todos:        todoSnap,
			Timestamp:    time.Now(),
			EventType:    events.ToolRunEndType,
		}))
	}
	return r
}

// buildResultBlocks 组装结果的完整内容块：文本块（结果文本）+ 图片块 + 媒体块。
// 无图片也无媒体 → nil（保持 Result 单文本语义，ToolResult.Blocks 空 = 纯文本，向后兼容）。
// 媒体块排在图片之后：文本投影（Result）只取文本，UI 按块顺序渲染。
func buildResultBlocks(text string, images []core.Content, media []core.Content) []core.Content {
	if len(images) == 0 && len(media) == 0 {
		return nil
	}
	blocks := make([]core.Content, 0, len(images)+len(media)+1)
	if text != "" {
		blocks = append(blocks, core.Content{Type: core.ContentTypeText, Content: text})
	}
	blocks = append(blocks, images...)
	return append(blocks, media...)
}

// runOf 取工具事件所属 run（事件自包含：主/子 agent 并发工具归属）。
// run 上下文经 WithToolContext 注入（agents.runTools）；无上下文（独立引擎调用）→ 空。
func runOf(tc *events.ToolContext) string {
	if tc == nil {
		return ""
	}
	return tc.RunId
}

// truncate 头尾保留 + 中段省略量显式量化。
// 为什么不是纯 s[:max]：对 grep/find，前 N 字节只是按路径字母序最早的命中（与相关性无关）；
// 对编译/测试输出，诊断信息总在尾部（FAIL/堆栈）——纯头部截断会把最关键的一段整段丢掉。
// 模型必须同时知道三件事：总量、看到了多少、省略了多少（用户 2026-09-18 明确要求）。
func (e *Engine) truncate(s string, callID string) string {
	return e.truncateTo(s, callID, e.maxResponse)
}

// truncateTo 按指定上限执行头尾截断（truncate 的通用形态）。
// max <= 0 = 不限；read_file 经 ResponseLimitProvider 传入自己的上限。
func (e *Engine) truncateTo(s string, callID string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	head := max / 2
	tail := max - head
	headEnd := cutPrefixUTF8(s, head) // 不劈裂多字节字符
	tailStart := cutSuffixUTF8(s, tail)
	if tailStart <= headEnd {
		return s[:headEnd] + fmt.Sprintf("\n\n[... %d bytes omitted ...]", len(s)-headEnd)
	}
	omitted := tailStart - headEnd
	// 落盘（spillDir 配置了才做）：中段本来会被**永久丢弃**，落盘把它变成「可读的事实」。
	// 文案差异只在「去哪拿」：有文件就给他路径与分页方法，没有就沿用历史上那句
	// 「Narrow the output to see it all」——没落盘却让人去读文件是纯粹的谎话。
	if path := e.spillText(callID, s); path != "" {
		return s[:headEnd] + fmt.Sprintf(
			"\n\n[... %d bytes omitted from the middle (%.2f%% of %d bytes total); showing the first %d and the last %d bytes — both ends are present, the middle is not. The **full** output is written to %s — read the missing middle from that file (read_file with start_line/end_line for line-oriented logs; for a huge single line use `sed -n`/`tail -c`/`grep` on that path) instead of re-running this command. That path is valid for %d hours ...]\n\n",
			omitted, 100*float64(omitted)/float64(len(s)), len(s), headEnd, len(s)-tailStart, path, spillTTLHours) +
			s[tailStart:]
	}
	return s[:headEnd] + fmt.Sprintf(
		"\n\n[... %d bytes omitted from the middle (%.2f%% of %d bytes total); showing the first %d and the last %d bytes — both ends are present, the middle is not. Narrow the output to see it all (e.g. `head`/`-l`/`wc`, a smaller path or pattern) ...]\n\n",
		omitted, 100*float64(omitted)/float64(len(s)), len(s), headEnd, len(s)-tailStart) +
		s[tailStart:]
}

// defaultMaxScriptResponseSize 脚本路径单次工具结果的默认硬上限（1 MiB，与 bash 的
// 结构化输出上限 maxBashStructuredOutput 同量级）。
const defaultMaxScriptResponseSize = 1 << 20

// scriptTruncate 脚本路径（编排脚本里的 tools.x(...)）的结果闸门：**绝不打洞**。
//
// 为什么不能复用 truncate：它在中间塞一段「[... N bytes omitted from the middle ...]」，
// 那是**值的一部分** —— 对 JSON 结果等于把返回值破坏成非法 JSON。实测（MCP
// search_scenarios(limit=100)）：原文 20427 字节被挖掉 427 字节，脚本 JSON.parse 直接
// SyntaxError("Bad control character")，脚本只能靠 s.includes("bytes omitted") 嗅探；
// 而脚本完全有能力读 100 KB、parse 后只 text() 一个字段（成本几十 token）。读的那一步
// 被破坏，等于把「零成本」变成「不可用」，还把「内容太多」这条信息写成了数据。
//
// 所以：<= 上限零损耗；> 上限则**整条**落盘并只回一句带路径的说明（不返回半截数据 ——
// 半截 JSON 比一句说明危险得多：前者会被当成真值用，后者 parse 必失败、必然被看见）。
func (e *Engine) scriptTruncate(s, callID string) string {
	limit := e.maxScriptResponse
	if limit <= 0 || len(s) <= limit {
		return s
	}
	if path := e.spillText(callID, s); path != "" {
		return fmt.Sprintf(
			"[tool result not inlined: %d bytes exceeds the %d-byte script limit. The full text "+
				"was written to %s — read it from the script (tools.read_file with start_line/end_line) "+
				"or narrow the tool's own output (limit/pagination), then call it again. "+
				"This note **replaces** the result: no partial data is returned on purpose, so a "+
				"JSON.parse here fails loudly instead of silently seeing half an object.]",
			len(s), limit, path)
	}
	return fmt.Sprintf(
		"[tool result not inlined: %d bytes exceeds the %d-byte script limit and it could not be "+
			"saved to disk — narrow the tool's own output (limit/pagination) and call it again. "+
			"No partial data is returned on purpose.]", len(s), limit)
}

// maxSpillBytes 单次落盘上限（256 MiB）。实测最坏的一条是 122 MB（`grep -rn --include=*`
// 扫到巨型文件）—— 上限存在的意义不是「省空间」而是不让一次手滑把盘写满。
// 超限 = 不落盘（退回历史文案），不报错：截断本来就是兜底路径，落盘是它的增强。
const maxSpillBytes = 256 << 20

// 落盘目录的**回收**策略（2026-11-17，第 5 步）。
//
// 问题：spillText 每次截断写一个文件（0600），但**没有任何清理器** ——
// 目录只增不减（引擎注释自陈「实测本机历史里 680 条结果被截断、累计丢掉 1.17 GB」）。
// macOS 的 $TMPDIR 会被系统回收（几天），但 Linux 的 /tmp 可能长期不清 ⇒ 无界增长。
//
// 两条规则：
//   - **TTL**：超过 spillTTLHours 的文件删掉（路径早已交给模型读过，没人再回头）；
//   - **总量**：超过 spillMaxTotalBytes 就按「最旧先删」回收（单条截断最多 256 MiB，
//     几次大输出就能顶到几 GB）。
//
// 清扫是**低频**的（两次之间至少 spillSweepIntervalMinutes）且**异步**跑
// （目录多时是上千次 readdir，不能挂在工具调用的关键路径上）。
const (
	spillTTLHours             = 24
	spillMaxTotalBytes        = 2 << 30 // 2 GiB
	spillSweepIntervalMinutes = 5
)

// spillText 把**未截断**的全文写进 spillDir，返回绝对路径；失败/未配置返回 ""。
//
// 纪律：
//   - 失败一律静默（磁盘满/目录不可写/清理器抢跑）：截断照旧，模型看到的是历史文案；
//   - 文件 0600、目录 0700（工具输出可能含密钥）；
//   - 文件名带调用 id，便于把上下文里的路径和某次工具调用对上；
//   - 落盘的是 `s`（未截断全文），不是截断后的文本 —— 否则落盘毫无意义。
func (e *Engine) spillText(callID, s string) string {
	if e.spillDir == "" || len(s) > maxSpillBytes {
		return ""
	}
	if err := os.MkdirAll(e.spillDir, 0o700); err != nil {
		return ""
	}
	f, err := os.CreateTemp(e.spillDir, "spill-"+safeFileToken(callID)+"-*.txt")
	if err != nil {
		return ""
	}
	path := f.Name()
	if _, err := f.WriteString(s); err != nil {
		f.Close()
		os.Remove(path) // 半截文件比没有文件更糟：路径在手却读不全
		return ""
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return ""
	}
	// 回收：异步 + 低频（不能挂在工具调用的关键路径上）。
	e.maybeSweepSpill()
	return path
}

// maybeSweepSpill 按节流触发落盘目录的回收清扫（异步）。
//
// 节流：两次清扫之间至少间隔 spillSweepIntervalMinutes —— 清扫要遍历整个目录
// （每个文件一次 stat），而截断并不频繁。
func (e *Engine) maybeSweepSpill() {
	if e.spillDir == "" {
		return
	}
	now := time.Now()
	e.spillMu.Lock()
	if !e.spillLastSweep.IsZero() && now.Sub(e.spillLastSweep) < spillSweepIntervalMinutes*time.Minute {
		e.spillMu.Unlock()
		return
	}
	e.spillLastSweep = now
	dir := e.spillDir
	e.spillMu.Unlock()
	go sweepSpillDir(dir, now, spillMaxTotalBytes)
}

// sweepSpillDir 清扫落盘目录：先删过期文件，再按「最旧先删」把总量压回上限。
//
// 失败一律忽略（回收是尽力而为，绝不能影响工具调用）。
func sweepSpillDir(dir string, now time.Time, maxTotalBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		mod  time.Time
	}
	var items []item
	var total int64
	cutoff := now.Add(-spillTTLHours * time.Hour)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			_ = os.Remove(filepath.Join(dir, e.Name())) // 过期：直接删
			continue
		}
		items = append(items, item{path: filepath.Join(dir, e.Name()), size: info.Size(), mod: info.ModTime()})
		total += info.Size()
	}
	if total <= maxTotalBytes {
		return
	}
	// 超总量：按最旧先删。
	sort.Slice(items, func(i, j int) bool { return items[i].mod.Before(items[j].mod) })
	for _, it := range items {
		if total <= maxTotalBytes {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
		}
	}
}

// SweepSpillRoot 清扫落盘根目录下的**全部会话目录**（会话作用域的资源回收）。
//
// 为什么要有这个公开入口（2026-11-18 资源有界化第 2 步）：清扫的**触发点**
// 不能挂在 Engine 上 —— Engine 随模型/人格切换重建 ⇒ **活得比资源短** ⇒
// 会话一死，最后一次清扫永远不发生 ⇒ 会话目录永久留下（实测 72 个 / 43MB）。
// ⇒ 收尾点必须挂在**会话**上（开始/结束各一次）⇒ 由宿主显式调用。
//
// 规则（与既有的单目录清扫同口径）：
//   - 文件超过 TTL ⇒ 删；
//   - 总量超上限 ⇒ 按最旧先删；
//   - 目录空了 ⇒ 删（空壳不留）。
//
// 异步跑（目录多时是上千次 readdir/stat，不能挂在会话关键路径上）。
// 失败一律忽略（回收是尽力而为）。
func SweepSpillRoot(root string) {
	if root == "" {
		return
	}
	go func() {
		now := time.Now()
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(root, e.Name())
			sweepSpillDir(dir, now, spillMaxTotalBytes)
			// 目录空了 ⇒ 删（会话结束 + 文件被回收 ⇒ 目录也不留）。
			_ = os.Remove(dir) // 非空目录会返回 ENOTEMPTY，忽略即可
		}
	}()
}

// toolStuckResult 构造「工具不响应取消」的结果（共享超时预算用尽时也用它）。
func toolStuckResult(callID string) core.ToolResult {
	return core.ToolResult{
		Id:      callID,
		IsError: true,
		// 「avoid this tool」把原因归给工具，而真实原因常是「这次调用太大/太慢」；
		// 且取消后本轮通常直接结束，重复同一个调用没有意义。
		Result: "TOOL_ERROR\ncode: tool_stuck\nnext_action: rerun_in_background\ndetail: the call did not return within its cancellation window\nfix: if you still need this work, re-run it with run_in_background=true (or a narrower scope: fewer paths/lines); do not repeat the same call in this run",
	}
}

// safeFileToken 把调用 id 变成文件名安全片段（调用 id 来自 provider，可能是任意字符串）。
// 只保留 [A-Za-z0-9._-]，其余替换成 '_'，最长 64。
func safeFileToken(s string) string {
	if s == "" {
		return "call"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
		if b.Len() >= 64 {
			break
		}
	}
	out := b.String()
	if out == "" {
		return "call"
	}
	return out
}

// cutPrefixUTF8 返回 <= n 且落在 rune 边界上的长度。
func cutPrefixUTF8(s string, n int) int {
	if n <= 0 {
		return 0
	}
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// cutSuffixUTF8 返回起始下标 i，使 len(s)-i <= n 且 i 落在 rune 边界上。
func cutSuffixUTF8(s string, n int) int {
	if n <= 0 {
		return len(s)
	}
	i := len(s) - n
	if i < 0 {
		return 0
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}

// parseToolError extracts the stable metadata emitted by builtin tools.
// 精简格式缺省值：Changed="false"、Retryable=true、RetryWithSameArguments=false
// ——与现网所有 recoveryError 调用点取值一致；重复失败调用拦截
// （agents：!RetryWithSameArguments 才记 hash）依赖该缺省，勿改。
func parseToolError(result string) *core.ToolError {
	// 参数校验失败路径会把信封前置 "invalid params: "（见 ValidParams 分支）——
	// 先剥掉再判定，否则整类「参数非法」错误的 code/next_action/fix 全丢
	//（实测 2026-09-18：92 次，invalid_line_range 88 + missing_required_argument 4）。
	result = strings.TrimPrefix(result, "invalid params: ")
	if !strings.HasPrefix(result, "TOOL_ERROR\n") {
		return nil
	}
	e := &core.ToolError{Changed: "false", Retryable: true}
	for _, line := range strings.Split(result, "\n") {
		parts := strings.SplitN(line, ": ", 2)
		if len(parts) != 2 {
			continue
		}
		switch parts[0] {
		case "code":
			e.Code = parts[1]
		case "changed":
			e.Changed = parts[1]
		case "retryable":
			e.Retryable = parts[1] == "true"
		case "retry_with_same_arguments":
			e.RetryWithSameArguments = parts[1] == "true"
		case "next_action":
			e.NextAction = parts[1]
		case "fix":
			e.Recovery = parts[1]
		case "recovery": // 旧格式兼容（历史快照重放场景）
			e.Recovery = parts[1]
		}
	}
	return e
}

func errorCode(e *core.ToolError) string {
	if e == nil {
		return ""
	}
	return e.Code
}
func errorChanged(e *core.ToolError) string {
	if e == nil {
		return ""
	}
	return e.Changed
}
func errorRetryable(e *core.ToolError) bool { return e != nil && e.Retryable }
func errorNextAction(e *core.ToolError) string {
	if e == nil {
		return ""
	}
	return e.NextAction
}
func errorRecovery(e *core.ToolError) string {
	if e == nil {
		return ""
	}
	return e.Recovery
}

// 事件 code（ToolResponse.ErrorCode）只有两个来源：工具信封显式声明的 code（parseToolError）
// 与引擎推导（下面这个常量 + fallbackErrorCode 的文本分类）。两者都**只进事件/遥测**，
// 绝不写 ToolResult.ToolError（见 fallbackErrorCode 注释）。
const (
	// errorCodeCanceled 父 ctx 被取消（用户中断 / 会话关闭 / 后台任务中断）——结构化事实
	// Exec.Canceled，不是命令自身的问题，也不该建议调大 timeout（B5 刚把取消与超时分开）。
	errorCodeCanceled = "canceled"
)

// fallbackErrorCode 为没有 TOOL_ERROR 信封的错误推导一个稳定 code，仅用于事件/遥测
// （ErrorCode/Retryable 字段），**不写入 ToolResult.ToolError** —— 后者是
// repeated_failed_call 守卫的判定依据，必须保持「只有工具显式声明才纳入」的保守范围
// （见 FIX_PLAN_BATCH1.md 非目标 2）。
// 事件 code 全集（本函数 + 结构化先验 errorCodeCanceled + 工具信封）：
// canceled / file_not_found / path_not_allowed / not_a_file / transport_error / timeout /
// unknown_tool / unclassified（以及各工具信封自报的 code，如 invalid_line_range）。
func fallbackErrorCode(result string) string {
	r := strings.ToLower(result)
	switch {
	case strings.Contains(r, "too many open files"):
		return "resource_exhausted"
	case strings.Contains(r, "选区任务"):
		return "policy_block"
	case strings.Contains(r, "high-risk command rejected"):
		return "policy_block"
	case strings.Contains(r, "does not support background"), strings.Contains(r, "不支持后台运行"):
		return "unsupported_capability"
	case strings.Contains(r, "is not a git repository"), strings.Contains(r, "git_worktree:"):
		return "git_error"
	case strings.Contains(r, "file not found"), strings.Contains(r, "文件不存在"),
		strings.Contains(r, "no such file or directory"):
		return "file_not_found"
	case strings.Contains(r, "escapes workspace root"), strings.Contains(r, "is protected"):
		return "path_not_allowed"
	case strings.Contains(r, "is a directory"):
		return "not_a_file"
	case strings.Contains(r, "transport error"), strings.Contains(r, "transport closed"):
		return "transport_error"
	case strings.Contains(r, "context canceled"), strings.Contains(r, "context cancelled"):
		return "canceled"
	case strings.Contains(r, "deadline exceeded"), strings.Contains(r, "timed out"), strings.Contains(r, "timeout"):
		return "timeout"
	case strings.Contains(r, "syntax error"):
		return "shell_syntax"
	case strings.Contains(r, "todo: id"):
		return "stale_id"
	case strings.Contains(r, "already finished"):
		return "task_finished"
	case strings.Contains(r, "task not found"),
		(strings.Contains(r, "promoted tool task") && strings.Contains(r, "not found")):
		return "task_not_found"
	case strings.Contains(r, "name too long"):
		return "invalid_params"
	case strings.Contains(r, "invalid params"):
		return "invalid_params"
	case strings.Contains(r, "no module named"):
		return "missing_dependency"
	case strings.Contains(r, "python_runtime_unavailable"):
		return "runtime_unavailable"
	case strings.Contains(r, "is not registered"):
		return "unknown_tool"
	case strings.Contains(r, "unknown tool"):
		return "unknown_tool"
	default:
		return "unclassified"
	}
}
