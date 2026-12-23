package agents

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/seven7628/hai-harness/agents/prompt"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/media"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/skills"
	"github.com/seven7628/hai-harness/todo"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/workdir"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config 是 AgentLoop 的不可变配置，创建时经 Option 构建，跨多次 Run 复用。
// MediaStore 媒体库接口（*media.Store 满足）。nil = 媒体输出不可用：
// 收到终图时如实报 media_unsupported，**不静默丢图**。
//
// Read 是请求组装侧用的（Wire=inline 的块要把字节读出来发出去，见
// agents/media_wire.go）；Put 是终图落盘侧用的。
type MediaStore interface {
	Put(ctx context.Context, data []byte, mime, alt string, origin *core.MediaOrigin) (core.MediaRef, error)
	Read(sha string) ([]byte, error)
}

type Config struct {
	Provider   provider.Provider
	ToolEngine tools.ToolEngine
	MediaStore MediaStore

	// 模型默认参数，每轮构建 StreamRequest 的取值来源
	Model           string
	ReasoningEffort provider.ReasoningEffortLevel
	// ServiceTier 服务档位（"priority" / "flex" / 端点自定义值；"" = 不发）。
	// 只有端点/模型声明支持且用户显式选择时才会写进请求体（provider.ResolveServiceTier）。
	ServiceTier string
	Temperature *float64
	TopP        *float64
	MaxTokens   int64
	// RetainReasoning 推理内容回传开关：nil = 按模型名自动判断（autoRetainReasoning）；
	// true = 全量回传（opencode 网关等上游要求所有思考模型回传 reasoning_content，
	// 缺失 400——bridge buildLoop 对 opencode provider 强制开启）；false = 一律丢弃。
	RetainReasoning *bool

	// SessionID 会话稳定标识（2026-09 新增）：Responses prompt cache key + session affinity
	// 头用（对齐 pi options.sessionId）。空 = 不启用。bridge 装配时 WithSessionID 注入。
	SessionID string

	// ImageOutput 本会话模型声明了图像输出（ModelInfo.Outputs 含 "image"）。
	// bridge 装配时按当前模型定一次（会话级 —— hosted tool 属于 tools 缓存段，
	// 会话中途改它 = 整段前缀失效，见设计文档 §4.2/§5.9 第 4 条）。
	// true 时每次请求带 Output（Responses 翻译成 tools:[{type:"image_generation"}]）。
	ImageOutput bool

	// ProviderName 本 loop 绑定的 provider 名（价表/模型元数据 Lookup 用）。bridge
	// 装配时 WithProviderName 注入；空 = StreamRequest.Provider 缺省 → 注册表按模型名
	// 全局兜底（旧调用兼容）。
	ProviderName string

	// ProviderSem 限制同时进行的上游调用数（P6-03）。nil = 不限（默认）。
	// 进程级共享：bridge 把同一个实例注入所有 loop，11 并发 run 的请求总闸门。
	ProviderSem *ProviderSemaphore

	// 运行边界
	MaxIterations int // 单次运行的最大轮数（防失控护栏）；0 = 不限制，
	// 失控兜底交给成本预算（Session WithMaxCost）或外部取消
	MaxParallelTools int // 工具并发上限
	// AsyncPromoteAfter 工具运行超过该阈值自动摘离为后台任务（0 = 关，默认；决策 #5）。
	// 与 RunOptions.AsyncPromoteAfter 是「loop 级默认 / 单次运行覆盖」的关系：RunOptions 里
	// 非零值优先，零值 = 用本字段。为什么要有 loop 级：宿主只有一个装配点
	//（codeAgentTuning），不该让每个 RunOptions 组装处各抄一遍。
	AsyncPromoteAfter time.Duration
	LLMTimeout        time.Duration // 可选挂死兜底：整轮 LLM 调用（含流）总时限；
	// 0 = 不限制（bridge 生产装配显式传 0 —— 空闲由 StreamStallTimeout 兜底，流开始后
	// 不限总时长）。NewAgentLoop 默认 90s，仅测试/旧调用方未覆盖时生效。
	// FirstChunkTimeout **可选**的首事件闸（默认 0 = 关，2026-12 客户端类口径）。
	//
	// 客户端类（Cursor / Claude Code 等）不设激进的 TTFT 闸：长预填、长思考、网关排队
	// 都可能让首个 token 等上几分钟，切掉重试既拿不到更快的结果，还要重传整份 prompt。
	// 默认由 StreamStallTimeout 统一兜底（它从请求发出就开始计时，见下）；本字段只留给
	// 「我想比 3min 更早发现上游无响应」的显式配置（settings agent.first_chunk_timeout）。
	// 0 = 不启用（默认）。
	FirstChunkTimeout time.Duration

	// StreamStallTimeout 空闲预算（默认 3min）：**从请求发出开始计时**，任意两个 provider
	// 事件之间（含「还没有第一个事件」这段）最大静默时长。命中 = 上游连接挂死/静默，
	// 本次尝试以可重试的 provider.StreamStallError（尚无事件时归因成首事件超时）终止。
	//
	// **不界总时长**：每个事件重置计时，持续产出的长 reasoning / 大文档生成命中不了。
	// 0 = 不限制。
	StreamStallTimeout time.Duration

	MaxRetries       int           // LLM 调用失败的最大尝试次数（含首次，默认 3；1 = 不重试）
	Backoff          Backoff       // 重试退避策略（nil = DefaultBackoff 指数+抖动）
	ToolBatchTimeout time.Duration // 整批工具执行超时（区别于 tools.WithToolTimeout 的单工具兜底）
	// EnablePostToolNudge 启用「工具轮后空回复轮」的一次性续跑提醒（问题十三）。
	// 零值 = 不启用（默认：空轮即结束，维持原语义）——空轮无法区分「卡住」与
	// 「已完成但静默」，是否兜底由宿主按模型特性显式开启（WithPostToolNudgeEnabled）。
	EnablePostToolNudge bool
	// CompactBackoff 自动压缩失败后的退避时长（R3/C3.2；WithCompactBackoff 配置）：
	// 失败后该窗口内不触发自动压缩。零值 = 不退避。
	CompactBackoff time.Duration
	// HandoffReminderAsUser 压缩交接提醒以 user 角色注入（H2，兼容单 system 网关）。
	HandoffReminderAsUser bool
	// GoalAlignmentReminderRounds 连续无进展的 LLM 决策轮数；0 = 禁用。
	// 「进展」不止写文件（见 resetGoalAlignmentAfterSuccessfulWrite 的白名单）。
	GoalAlignmentReminderRounds int

	ContextWindow     int64
	CompressThreshold float64
	// CompressMargin 触发安全余量：预估偏低（字符/4 近似误差、工具参数等）
	// 会延迟触发导致超窗，按比例提前触发（默认 10%）
	CompressMargin float64

	// BaseSystemPrompt SDK 行为契约层（默认 DefaultSystemPrompt，字节最稳定，
	// 置于产品层/Agent.md/技能之前）。WithBaseSystemPrompt("") 可禁用；产品层
	// 内容（输出规范/人格/环境）用 WithSystemPrompt 拼接在其后。
	BaseSystemPrompt string

	SystemPrompt string

	// WorkingDir 当前工作区目录（Current Workspace 环境层）。注入系统提示词，向模型
	// 声明文件操作的根目录（对齐 Codex/Claude 形态：模型需要知道 cwd 才能正确解析
	// 相对路径、定位文件）。空 = 不注入该层。参与拼接（composeSystemPrompt 层1c）。
	WorkingDir string

	// AgentMDFiles 显式项目指令文件（工作记忆层，顺序即注入顺序）；缺失/不可读静默跳过。
	// AgentMDDirs 递归发现根（AGENTS.md/CLAUDE.md 协议，根优先排序）；可与显式文件叠加。
	AgentMDFiles []string
	AgentMDDirs  []string

	// MemoryInjection Project Memory 索引段（Step 3 启动注入的**成品文本**，由宿主
	// 预先算好放在这里）；空 = 不注入该层。
	//
	// 为什么宿主预渲染而不是本层去调 memory.Bootstrap：
	//  ① composeSystemPrompt 每轮循环都会重跑（见 appendLoadedSkill / 上下文压缩后
	//     的重建），而 Bootstrap 要跑 git 解析身份 + 读索引，放这里等于每轮多一次
	//     子进程 + N 次读盘。
	//  ② 本层不认识"记忆目录"这个产品概念（同 AgentMDFiles / binaryHint 的分层理由）。
	//
	// 宿主侧的开关语义（关闭 = 完全不注入，而不是注入一段"请勿使用记忆"）在
	// memory.Bootstrap 内闭环，本层只负责把**可能为空**的成品文本拼进去。
	MemoryInjection string

	// UserAgentMDDir 用户级指令目录（~/.agents，跨工作区）；只取该目录**本层那一个**
	// AGENTS.md / CLAUDE.md（非递归，见 discoverUserAgentMD）。空 = 无用户级层。
	//
	// 分层语义 = **顺序拼接，不做覆盖**：用户级在最前（优先级最低），其后是显式文件、
	// 最后是工作区递归发现的各层。刻意不实现「工作区同名文件覆盖用户级」——用户级装的是
	// 个人全局偏好（"一律用中文回答"），工作区装的是项目约定；让项目根文件把个人偏好顶掉
	// 是静默丢用户配置。对齐 Codex / Claude Code 的 global-then-project 拼接语义。
	UserAgentMDDir string

	// Skills 技能注册表（渐进披露的发现来源：清单注入系统提示词），nil 表示无技能
	Skills *skills.Registry

	// SkillCaps 技能能力面（宿主按**本会话选中模型**+工具集算好）。
	// nil = 不过滤（老宿主/测试/CLI）；非 nil 时清单与 /skills load 都按它过滤，
	// 与 load_skill 工具用同一份（见 skills.LoadSkillTool.WithCapabilities）。
	//
	// 为什么放在 Config 而不是塞进 skills.Registry：注册表是**每工作区共享**的
	// （多会话复用同一实例），而能力面是**每会话**的（切换模型会变）。把每会话的
	// 东西写进共享注册表，等于让 A 会话的模型决定 B 会话能看到哪些技能。
	SkillCaps *skills.Capabilities

	// Subagents 自定义 subagent 注册表（渐进披露的发现来源：清单注入系统提示词），
	// nil 表示无自定义 subagent。spawn_agent 工具在工具引擎侧注册（subagent 包）。
	Subagents SubagentLister

	// Compressor 上下文压缩策略，nil 表示不压缩
	Compressor Compressor

	// TodoResetOnCompact 压缩时清空会话 todo 的兼容选项（S1-F，默认 false）：
	// 默认语义——压缩只替换 Messages 并**裁掉已完成条目**（todo.Store.PruneDone），
	// 未完成项是压缩后继续推进的锚点，跨压缩保留、不需要模型重建；true = 恢复旧语义
	//（整份快照注入 + Clear + CompactTodoReminder，见 maybeCompact）。
	TodoResetOnCompact bool

	// RefExtractor 可选的 @引用内容抽取钩子（当前用于 PDF：抽出文本注入 FileContent）。
	// nil = 不抽取 —— PDF 保持旧行为（压缩流报「二进制，不读内容」/未压缩把源码当正文）。
	// 由宿主（desktop/bridge）经 WithRefExtractor 注入：抽取要真解析格式，属宿主能力面，
	// 本包不认识 Python/办公格式（理由与协议见 refextract.go）。
	RefExtractor RefExtractor
}

type Option func(*Config)

func WithProvider(p provider.Provider) Option {
	return func(c *Config) { c.Provider = p }
}

func WithToolEngine(te tools.ToolEngine) Option {
	return func(c *Config) { c.ToolEngine = te }
}

// WithMediaStore 注入媒体落盘（bridge 装配时传 *media.Store）。
func WithMediaStore(ms MediaStore) Option {
	return func(c *Config) { c.MediaStore = ms }
}

func WithModel(m string) Option {
	return func(c *Config) { c.Model = m }
}

func WithReasoningEffort(e provider.ReasoningEffortLevel) Option {
	return func(c *Config) { c.ReasoningEffort = e }
}

func WithTemperature(t float64) Option {
	return func(c *Config) { c.Temperature = &t }
}

func WithTopP(t float64) Option {
	return func(c *Config) { c.TopP = &t }
}

func WithMaxTokens(n int64) Option {
	return func(c *Config) { c.MaxTokens = n }
}

// WithRetainReasoning 强制/关闭推理内容回传（覆盖按模型名自动判断）：
// 思考模型（deepseek/glm/qwen 等）工具调用回传缺失 reasoning_content 会 400，
// opencode 网关等上游对全部思考模型有此要求，宿主应显式开启。
func WithRetainReasoning(b bool) Option {
	return func(c *Config) { c.RetainReasoning = &b }
}

// WithSessionID 注入会话稳定标识（Responses prompt cache key + session affinity 头）。
func WithSessionID(sid string) Option {
	return func(c *Config) { c.SessionID = sid }
}

// WithImageOutput 声明本会话模型支持图像输出（按 outputs 门控；会话级固定）。
// 会话中途开关 hosted tool = 改 tools 缓存段 = 整段前缀失效（设计文档 §5.9 第 4 条）。
func WithImageOutput(on bool) Option {
	return func(c *Config) { c.ImageOutput = on }
}

// WithProviderName 绑定本 loop 的 provider 名（价表/模型元数据 Lookup 用）。
// bridge 装配时注入（主 loop/子 agent/压缩器共用）；不设 = StreamRequest.Provider
// 缺省 → 注册表按模型名全局兜底（旧调用/测试兼容）。
func WithProviderName(name string) Option {
	return func(c *Config) { c.ProviderName = name }
}

func WithMaxIterations(n int) Option {
	return func(c *Config) { c.MaxIterations = n }
}

// WithPostToolNudgeEnabled 启用工具轮后空轮的一次性续跑提醒（问题十三）。
// 默认不启用；对「工具结果返回后常静默 stop」的模型建议开启。
func WithPostToolNudgeEnabled() Option {
	return func(c *Config) { c.EnablePostToolNudge = true }
}

// WithCompactBackoff 设置自动压缩失败后的退避时长（R3/C3.2）：失败后该窗口内不再
// 触发自动压缩（forced 手动压缩不受限），防"压缩失败 → 上下文继续涨 → 立刻再试"
// 的失控循环（实测 211k/231k 失控样本）。0 = 不退避（旧行为）。建议 3min。
func WithCompactBackoff(d time.Duration) Option {
	return func(c *Config) { c.CompactBackoff = d }
}

// WithHandoffReminderAsUser 将压缩交接提醒以 user 角色注入（H2/目录 §10.7）：
// 兼容只接受一条 system 消息的网关（压缩边界一次注入多条 system 时摘要可能被
// 丢弃或 400）。默认 false = system 角色（语义正确）；纯说明性注记降级 user 无损。
func WithHandoffReminderAsUser() Option {
	return func(c *Config) { c.HandoffReminderAsUser = true }
}

func WithGoalAlignmentReminderRounds(n int) Option {
	return func(c *Config) { c.GoalAlignmentReminderRounds = n }
}

func WithMaxParallelTools(n int) Option {
	return func(c *Config) { c.MaxParallelTools = n }
}
func WithLLMTimeout(d time.Duration) Option {
	return func(c *Config) { c.LLMTimeout = d }
}

// WithFirstChunkTimeout 设置首字预算（每次尝试独立计时；0 = 不限制）。
// 语义与取值理由见 Config.FirstChunkTimeout。
func WithFirstChunkTimeout(d time.Duration) Option {
	return func(c *Config) { c.FirstChunkTimeout = d }
}

// promoteAfterFor 在 effectivePromoteAfter 之上加一道**结果回收**闸：没有 TaskSink
// （onDone == nil）时永不摘离。
//
// 为什么这道闸不能省：摘离的语义是「调用方先拿到占位结果，真实结果稍后经 TaskSink 回传」。
// 没有 sink 的宿主（子 agent 的 RunOptions、部分测试）摘离后结果无处可去 —— 模型看到
// running 占位就以为任务在后台跑，而实际上它既不会回来，也没人知道它跑完了。
func promoteAfterFor(run, loop time.Duration, hasSink bool) time.Duration {
	if !hasSink {
		return 0
	}
	return effectivePromoteAfter(run, loop)
}

// effectivePromoteAfter 解析一次运行生效的自动摘离阈值（毫秒级 Duration；0 = 关）。
//
// 两级：RunOptions（单次运行，非零优先）→ Config（loop 级默认，宿主装配点单一来源）。
// 负值是**显式关闭**哨兵（与工具级 AsyncPromoteAfter 同款语义）：调用方想压过 loop 级默认
// 关掉时必须能表达「这一次不要摘离」，用 0 表达不了（0 已经被解释成「没声明」）。
func effectivePromoteAfter(run, loop time.Duration) time.Duration {
	if run < 0 {
		return 0
	}
	if run > 0 {
		return run
	}
	if loop < 0 {
		return 0
	}
	return loop
}

// WithAsyncPromoteAfter 设置自动摘离阈值（0 = 关；语义与取值理由见 Config.AsyncPromoteAfter）。
func WithAsyncPromoteAfter(d time.Duration) Option {
	return func(c *Config) { c.AsyncPromoteAfter = d }
}

// WithStreamStallTimeout 设置流内停滞预算（每次尝试独立计时；0 = 不限制）。
// 语义与取值理由见 Config.StreamStallTimeout。
func WithStreamStallTimeout(d time.Duration) Option {
	return func(c *Config) { c.StreamStallTimeout = d }
}

func WithMaxRetries(n int) Option {
	return func(c *Config) { c.MaxRetries = n }
}

func WithToolBatchTimeout(d time.Duration) Option {
	return func(c *Config) { c.ToolBatchTimeout = d }
}

func WithContextWindow(n int64) Option {
	return func(c *Config) { c.ContextWindow = n }
}

func WithCompressThreshold(t float64) Option {
	return func(c *Config) { c.CompressThreshold = t }
}

// defaultCompressThreshold 压缩阈值缺省（占上下文窗口比例）。2026-08-30 实测 0.72 会让
// 子 Agent 高频压缩 + 重读循环，回退到 0.8；宿主（bridge）按用户设置覆盖，未配置时用本值。
const defaultCompressThreshold = 0.8

// SetCompressThreshold 会话期间切换自动压缩触发阈值（占上下文窗口比例）：下一次
// 压缩判定生效（触发线 = ContextWindow × Threshold），不重建 loop/会话。与
// SetContextWindow 同属「运行边界配置」，宿主经 settings 的 agent.compress_threshold
// 热更新。
//
// 钳到 (0,1]：两侧都要挡，因为它们都让压缩**静默永不触发**，而那不是"配错了"该有的
// 表现 —— 是无声的失效：
//   - `!(t > 0)`：0 / 负数 / NaN（Go 里 NaN 的所有比较都是 false，所以这一句顺带
//     覆盖 NaN，不用另写 IsNaN）
//   - `t > 1`：>1 与 +Inf。int64(窗口 × 3) 远超窗口，或 int64(窗口 × +Inf) 饱和成
//     MaxInt64 —— 触发线永远够不着，压缩再也不跑。
//
// 与 bridge 读设置时的 agentSettings.compressThreshold() 完全同口径（两处独立钳，
// 防任一处漏；这是导出的 SDK 方法，保证不能依赖"某个调用方恰好会挡"）。
func (a *AgentLoop) SetCompressThreshold(t float64) {
	if !(t > 0) || t > 1 {
		t = defaultCompressThreshold
	}
	a.cfgMu.Lock()
	a.cfg.CompressThreshold = t
	a.cfgMu.Unlock()
}

// CompressThreshold 当前自动压缩阈值（只读；宿主侧可访问的出口）。
// 与私有 currentCompressThreshold 读同一份状态（后者只服务 maybeCompact 的触发线
// 计算，包外取不到）。当前生产调用方只有测试与宿主自校验 —— 与 SetContextWindow
// 这类 setter 配对存在：宿主改完阈值后若要确认落到哪个 loop，读这里。
// 注意 ContextWindow 没有对应的 public getter（宿主只在装配期读 providerConfig），
// 所以这对 getter 的覆盖面是刻意不对称的，不是漏了一个。
func (a *AgentLoop) CompressThreshold() float64 {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg.CompressThreshold
}

// currentCompressThreshold 压缩触发线计算用的当前阈值。
// **必须**经 cfgMu 读：CompressThreshold 是运行期可写字段（SetCompressThreshold）——
// 这是 cfg 里第一个「压缩相关」的可写字段，直接摸 a.cfg 会在 bridge 命令 goroutine
// 热更与 maybeCompact（run goroutine）之间构成数据竞争。其余 cfg 字段仍只读，
// 直接读 a.cfg 没问题，这个不行。
func (a *AgentLoop) currentCompressThreshold() float64 {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg.CompressThreshold
}

func WithCompressMargin(m float64) Option {
	return func(c *Config) { c.CompressMargin = m }
}

// WithTodoResetOnCompact 恢复"压缩即清空会话 todo"的旧语义（S1-F 兼容选项）：
// 压缩成功后快照注入 + Store.Clear + prompt.CompactTodoReminder，模型用
// todo_add/todo_update 重建。默认 false：压缩只裁掉已完成条目（PruneDone），
// 未完成项保留。
func WithTodoResetOnCompact(b bool) Option {
	return func(c *Config) { c.TodoResetOnCompact = b }
}

func WithSystemPrompt(s string) Option {
	return func(c *Config) { c.SystemPrompt = s }
}

// WithRefExtractor 注入 @引用内容抽取钩子（当前用于 PDF：抽取文本作为 FileContent 正文）。
//
// 为什么是宿主注入而不是内置：抽取依赖受管 Python 运行时 + pypdf + 沙箱，都是宿主
// 的能力面，agents 包不 import tools/runtime/sandbox（分层）。风格同
// tools/builtin.FileTools.WithBinaryHint：库定义协议与调用时机，实现由装配点提供。
//
// 不注入（nil）时行为与本选项存在之前逐字节一致：PDF 走既有 二进制/文本 判定。
// 三态协议（抽到 / 无文本层 / 抽取器不可用）见 RefExtractor 注释。
func WithRefExtractor(fn RefExtractor) Option {
	return func(c *Config) { c.RefExtractor = fn }
}

// WithWorkingDir 注入当前工作区目录（Current Workspace 环境层）。向模型声明文件操作
// 的根目录（cwd），使它能力图解析相对路径 / 定位文件。空串不注入该层。
// 区别于 WithAgentMDDir：后者管工作记忆（AGENTS.md/CLAUDE.md）的发现根；本选项是把
// 工作目录本身写进系统提示词（行为契约之后、工作记忆之前的层1c）。
func WithWorkingDir(dir string) Option {
	return func(c *Config) { c.WorkingDir = dir }
}

// WithAgentMDFiles 注入显式项目指令文件（工作记忆层）；顺序即注入顺序。
// 缺失/不可读文件静默跳过（与 skills 损坏跳过同风格）。
func WithAgentMDFiles(files ...string) Option {
	return func(c *Config) { c.AgentMDFiles = files }
}

// WithAgentMDDir 递归发现项目指令文件（AGENTS.md / CLAUDE.md，根优先排序）。
// 每次运行前重读：文件变更在下一次运行自动生效（字节稳定不变时缓存命中不受影响）。
func WithAgentMDDir(dir string) Option {
	return func(c *Config) { c.AgentMDDirs = append(c.AgentMDDirs, dir) }
}

// WithUserAgentMDDir 注入用户级指令目录（~/.agents）：只取该目录本层的单个
// AGENTS.md / CLAUDE.md（非递归），拼在**工作记忆层最前**（优先级最低）。
// 与 WithAgentMDDir 的分工：后者是工作区递归发现根，本选项是跨工作区的个人全局层。
func WithUserAgentMDDir(dir string) Option {
	return func(c *Config) { c.UserAgentMDDir = dir }
}

func WithSkills(reg *skills.Registry) Option {
	return func(c *Config) { c.Skills = reg }
}

// WithSkillCapabilities 注入本会话技能能力面（按选中模型 + 工具集算好；见
// Config.SkillCaps）。不调用 = 不过滤。切换模型后宿主重建 loop 时重新注入。
func WithSkillCapabilities(caps *skills.Capabilities) Option {
	return func(c *Config) { c.SkillCaps = caps }
}

// WithMemoryInjection 注入 Project Memory 索引段（Step 3）。参数是**成品文本**，
// 由宿主预先调 memory.Bootstrap 算好（见 Config.MemoryInjection 的理由）。
// 空串 / 不调本选项 = 不注入该层。
func WithMemoryInjection(text string) Option {
	return func(c *Config) { c.MemoryInjection = text }
}

func WithCompressor(comp Compressor) Option {
	return func(c *Config) { c.Compressor = comp }
}

// AgentContext 是一次 Run 的运行状态，由 Run 创建并返回。
type AgentContext struct {
	RunId string // 本次运行唯一标识（事件流关联 / 断点恢复锚点）

	// ParentRunId 发起方运行的 RunId（子 agent 场景，经 RunOptions 注入）；空 = 根运行
	ParentRunId string
	Depth       int    // 运行深度（根 = 0）
	Name        string // 运行的短标签（子 agent 名，RunOptions.Name 注入）；空 = 无标签

	// AgentTaskId 本次运行所属的**子智能体身份**（后台任务 id `task-xxx`；
	// 经 RunOptions.TaskId 注入）。空 = 主会话运行 / 同步子运行。
	//
	// 用途：本运行发出的事件一律盖上这个标记（见 emit），让消费方能**按子智能体**
	// 直接归组，而不必先扫 agent_start 走 run 树。
	// 语义与命名理由见 events/agentlabel.go（`task_id` 在 events 里已是三义，不能复用）。
	AgentTaskId string

	// workKey 是本次运行的 **cwd 分区键**（workdir.Key）。
	//
	// 与 AgentTaskId 不同：AgentTaskId 是「子智能体身份」（空 = 主会话运行 / 同步子运行），
	// workKey 是「哪个 agent 的目录」—— 同步子运行也要有**独立**分区，否则它的 cd
	// 会改掉主 agent 的目录（键为空 = 主 agent 的分区）。
	workKey string

	Handler events.EventHandler // 本次运行的事件消费者

	Messages   []core.Message // 当前上下文，每轮追加/压缩
	RunHistory []core.Message // 本轮产生的消息（注入的 system/assistant 回复/工具回执，压缩不影响），供会话完整历史落盘
	Iteration  int            // 当前轮数

	// inputMark @引用展开边界：ac.Messages 中已展开过的消息下标。streamOnce 只展开
	// [inputMark:] 的 user 消息（本轮新增输入），历史 user 消息不重复展开（防上下文
	// 膨胀与 refs_loaded 重复）。Poll 追加输入后更新；压缩替换 Messages 后重置。
	inputMark int

	// Todo 会话级待办清单（经 RunOptions 注入，随工具上下文暴露给 todo 工具）
	Todo *todo.Store

	// Approver 人工确认接口（经 RunOptions 注入，随工具上下文暴露给引擎）
	Approver events.Approver

	// Mode 本次运行的模式（经 RunOptions 注入；toolSchemas 过滤与 runTools
	// 防御据此翻译工具可见性，见 mode.go）
	Mode *Mode

	// batch 当前工具批控制器（runTools 期间持有；Session.PromoteTask 经
	// PromoteToolTask 摘离运行中工具为后台任务）。atomic.Pointer：Session
	//（其他 goroutine）并发读取，runTools 写/清（批结束摘除，防 stale promote）。
	batch atomic.Pointer[tools.BatchController]

	ctx     context.Context // per-run 控制信号
	cancel  context.CancelFunc
	aborted atomic.Bool

	// 取消归因/范围（AbortWithReason 写入；零值 = 旧 Abort()/旧日志）。
	cancelMu     sync.Mutex
	cancelReason string
	cancelScope  string

	// toolAborted 本次运行是否**死在工具执行中间**（工具批在跑时 ctx 被取消：
	// abort / Shutdown / 父取消）。会话用它给 session_closed 记账（设计 v2 的
	// 「1 abandoned mid-tool」）——「被打断在思考阶段」不算这一类，两者对用户
	// 是不同的事实（一个丢了工具结果，一个只是没说完）。
	toolAborted atomic.Bool

	Usage core.Usage // 累计用量与成本（含压缩调用；Cost 内嵌于 Usage）

	// failures 本 Run 工具失败账本（C5 去重守卫 + C6 压缩交接 [RecentFailures] 的
	// **共享前置件**）：对**所有** IsError 结果记账（不要求 ToolError 信封 —— bash 与
	// 散文错误因此才进得来；兜底分类器不写 ToolResult.ToolError 的既有决策未动），
	// 记录工具名 + 首行摘要 + code（可空）+ 工具轮序号。
	// 去重拦截只认「紧邻的上一轮工具轮 + 其间无状态变更」（见 runTools / failureLedger
	// .blockedIn）——**绝不**因「本 Run 内失败过」永久拦截：go build / go test 的合法
	// 重跑必须放行（batch1 书面决策）。
	failures *failureLedger
	// toolRound 工具轮序号（runTools 调用序，1 起）：C5「紧邻的上一轮工具轮」的判据
	// 来源。只有**含工具调用**的轮推进它（纯文本/纯推理轮不是工具轮，不推进）——
	// 因此「紧邻」的语义是「上一次工具执行」，不是「上一次 LLM 轮」。
	toolRound int

	// postToolNudgePending 工具轮后的空回复轮续跑提醒（问题十三）：stop 分支检测到
	// 「上一轮执行过工具 + 本轮无可见输出」时置位，streamOnce 组装请求时注入 ephemeral
	// 提醒并清位——一次 Run 仅一次机会（再空则按现状结束，防死循环）。
	postToolNudgePending bool
	// postToolNudgeUsed 本次 Run 是否已用过空轮续跑提醒（仅一次，防死循环）。
	postToolNudgeUsed bool
	// stopHookBlocks Stop hook（hooks 能力扩展）要求"继续回合"的已用次数：带上限
	// （maxStopHookBlocks = 8，对标 Claude Code 的连续 block 上限），超出即放行结束
	// —— 一个写错的 hook 不能把会话卡死在循环里。
	stopHookBlocks int
	// overflowRetryUsed 本次 Run 是否已用过 overflow 强制压缩重试（R2/C7，一次性）。
	overflowRetryUsed bool
	// compactBackoffUntil 自动压缩失败退避截止时间（R3/C3.2；零值 = 无退避）。
	compactBackoffUntil time.Time
	// afterTools 上一 LLM 轮是否执行了工具批（空轮 nudge 的触发条件之一）。
	afterTools bool
	// goalAlignmentRounds 是本次 Run 的连续**无进展**轮数（进展判据见
	// resetGoalAlignmentAfterSuccessfulWrite / progressToolResult）。
	goalAlignmentRounds int
	// 每个连续无修改区间只注入一次；成功 edit/write 后随计数一起清零。
	goalAlignmentReminderInjected bool
	// sawAssistantText 本次 Run 是否产出过**任何** assistant 文本（A1(b)：每轮
	// round.content trim 后非空即置位）。只升不降——中途有输出就算有输出，不因收尾轮
	// 为空而回退。**自 C9（2026-09-18 主会话裁定）起它不再是 RunSilentEnd 的发射判据**，
	// 只作为 RunSilentEnd.SawAssistantText 回传给消费者，区分两种静默形态：
	// false = 全程一句话没说（A1）、true = 说过话但最后没交付（C2）；是否发射改看
	// 「收尾轮无文本」（见下方 stop 检查点处的裁定说明）。
	sawAssistantText bool
	est              *estimator

	// forceCompact 强制压缩标志（命令框架：compact 命令置位，本轮结算段
	// maybeCompact(forced=true) 直接压缩，跳过 ShouldCompact 预估）
	forceCompact bool
	// compactHasBody 本批 compact 命令之后是否还有用户正文（session_send 的
	// command + text）。在 injectCommands 消费命令的那一刻按**原始批次**算，
	// 不能用 inputMark（Run 入口恒 0，会把历史正文误当本批）。
	compactHasBody bool

	// forceClear 清空上下文标志（命令框架：clear 命令置位；循环顶部清空全部历史
	// 仅保留 system，然后 Stop 结束本轮——上下文已空无需再跑 LLM，下轮从零开始）
	forceClear bool

	// stopped 策略性终止标志（E：PostToolBatch 返回 true 经 Stop() 置位；
	// 本轮工具批收尾后循环自然终止，AgentEnd finishReason=stop 非失败）。
	// 与 aborted 的区别：不取消 ctx、不中断任何执行；跨 goroutine 终止用 Abort。
	// 同 goroutine（loop 主体）读写。
	stopped bool

	// toolSchemaCache 本次运行的**工具表快照**（nil = 尚未取）。
	//
	// 为什么按 Run 冻结：tools 是 provider 前缀缓存的第一段，schema 字节必须逐轮稳定。
	// 引擎允许运行期注册工具（office / 插件 / surface 连接后补注册），每请求重算会把
	// 「插件刚上线」变成一次整段前缀失效；本 Run 内冻结后，新工具下一轮 Run 才可见。
	toolSchemaCache []core.ToolSchema

	// fileLedger 引擎侧文件账本（S1-B，per-Run）：工具调用触达的文件路径与最后操作。
	// 压缩时渲染 [FileLedger] 进压缩输入 + 交接提醒；压缩后不 reset（元数据，
	// 不携带消息下标，不随 Messages 替换失效）。
	fileLedger *fileLedger

	// FinalResponse 最终回复文本（stop 结束轮的 LLM 输出；子 agent 工具取此作为结果）
	FinalResponse string

	// Err 本次运行的最终错误（重试耗尽或不可重试），nil 表示成功
	Err error
}

// emit 发射事件：先盖上本次运行的**子智能体身份**（ac.AgentTaskId），再交给 Handler。
//
// 为什么在**发射点**盖章，而不是包一层 Handler：
// 子运行继承父的 Handler（`tc.Handler`），包一层的话**外层先执行** ⇒ 父的 id 会覆盖
// 子的 id ⇒ 嵌套派发（子智能体再派孙任务）时归属错乱。
// 发射点是最内层（谁发谁盖），天然拿到**最具体**的身份。
//
// 谁盖章、盖什么：ac.AgentTaskId = RunOptions.TaskId（后台子运行 = `task-xxx`；
// 主会话运行 / 同步子运行为空 ⇒ 不盖 ⇒ **事件 JSON 逐字节不变**）。
// 语义与命名理由见 events/agentlabel.go。
func (ac *AgentContext) emit(ev events.Event) {
	if ac.AgentTaskId != "" {
		events.StampAgentTaskID(ev, ac.AgentTaskId)
	}
	ac.Handler(ac.ctx, ev)
}

// Abort 中断当前轮后退出（兼容入口：等价于 AbortWithReason(other, llm_only)）。
func (ac *AgentContext) Abort() {
	ac.AbortWithReason(events.CancelReasonOther, events.CancelScopeLLMOnly)
}

// AbortWithReason 带归因/范围的中断（Voice barge-in / 用户停止 / 会话关闭 / 父取消）。
// 归因只记录事实，不改变取消语义：aborted=true + cancel ctx；AgentEnd 携带 cancel_reason/
// cancel_scope，llm_cancelled.reason 同步使用该归因。
func (ac *AgentContext) AbortWithReason(reason, scope string) {
	if reason == "" {
		reason = events.CancelReasonOther
	}
	if scope == "" {
		scope = events.CancelScopeLLMOnly
	}
	ac.cancelMu.Lock()
	ac.cancelReason = reason
	ac.cancelScope = scope
	ac.cancelMu.Unlock()
	ac.aborted.Store(true)
	ac.cancel()
}

// CancelInfo 返回最近一次取消的归因/范围（空 = 从未 AbortWithReason/Abort）。
func (ac *AgentContext) CancelInfo() (reason, scope string) {
	ac.cancelMu.Lock()
	defer ac.cancelMu.Unlock()
	return ac.cancelReason, ac.cancelScope
}

// Cancel 立即取消整次运行。
func (ac *AgentContext) Cancel() {
	ac.cancel()
}

// IsAborted 是否收到中断请求。
// ToolAborted 本次运行是否死在工具执行中间（见 toolAborted 字段）。
func (ac *AgentContext) ToolAborted() bool { return ac.toolAborted.Load() }

func (ac *AgentContext) IsAborted() bool {
	return ac.aborted.Load()
}

// Stop 策略性终止本次运行（E：PostToolBatch 返回 true 时由 loop 调用）。
// 与 Abort 不同：不取消 ctx、不中断执行，本轮工具批正常收尾后循环自然终止
// （AgentEnd finishReason=stop，非失败）。同 goroutine 读写（loop 主体）。
func (ac *AgentContext) Stop() { ac.stopped = true }

// IsStopped 是否收到策略性终止请求。
func (ac *AgentContext) IsStopped() bool { return ac.stopped }

// Context 返回本次运行的根上下文。
func (ac *AgentContext) Context() context.Context {
	return ac.ctx
}

// PromoteToolTask 摘离当前运行中的工具任务为后台任务（Session.PromoteTask 入口）：
// 返回 true = 已摘离（主 loop 立即拿到占位结果并继续；原任务后台完成 → 结果自动回传
// 主会话，见 RunOptions.TaskSink）；false = 无此运行中的工具任务（批已结束/未知 id）。
func (ac *AgentContext) PromoteToolTask(taskID string) bool {
	b := ac.batch.Load()
	return b != nil && b.Promote(taskID)
}

// CompressStats 压缩触发评估输入（由 AgentLoop 计算）。
type CompressStats struct {
	EstimatedTokens int64 // 预估 token：上轮请求精确 Input + 新增消息字符/自适应系数
	Budget          int64 // 触发线（窗口 × 阈值）
}

// CompressResult 压缩结果；Usage 为压缩调用的用量（含成本，计入运行结算）。
type CompressResult struct {
	// Summary 是给 UI 展示的摘要正文；Messages 中的摘要消息可能被系统提醒包裹，
	// 因此由压缩器单独返回，避免客户端只能显示消息数和 token。
	Summary  string         // 面向用户展示的 Markdown 摘要正文
	Messages []core.Message // 压缩后上下文（[system, 摘要...]）
	Model    string         // 生成摘要的模型
	Usage    core.Usage     // 压缩调用用量（**成功那次**；含成本，计入运行结算）
	// FailedUsage 失败/重试尝试的已产生用量累计（含成本 µUSD，2026-09-23 决策：
	// 失败尝试也要记账）。压缩输入是整段上下文，失败一次可能白烧大量 input token。
	// 与 Usage 分开存：Usage.Input 是**压缩后上下文锚点**（est.observe），混入失败尝试会
	// 让锚点虚高、压缩触发错乱。两条路径都计入运行结算（addUsage），合计 = 本次压缩总花费。
	FailedUsage core.Usage
	// Warnings 压缩质量警告（S1-G 护栏）：摘要缺失关键节（Main Requests and
	// Intent / Current Task / File Context）等；前端折叠提示，不阻断压缩。
	Warnings []string
	// Analysis 压缩器 <analysis> 块留档（O1，2026-08-24 方案 G7）：仅观测——
	// 进事件日志与会话 jsonl 的 compaction 记录，绝不进 Messages/上下文。
	Analysis string
}

// Compressor 是上下文压缩策略，允许自定义实现并通过 WithCompressor 注入。
type Compressor interface {
	// ShouldCompact 判断当前上下文是否达到压缩条件。
	ShouldCompact(ctx context.Context, stats CompressStats) bool
	// Compact 执行压缩，返回压缩后的消息；失败时调用方降级为不压缩。
	Compact(ctx context.Context, messages []core.Message) (CompressResult, error)
}

// AgentLoop 是事件驱动的 Agent 运行时，只持有不可变 Config，可安全并发执行多个 Run。
type AgentLoop struct {
	cfg Config

	// 运行时可变配置：effort/model/max_tokens/contextWindow/goalAlignmentReminderRounds 会话期间可切换，下一次 LLM 请求生效
	// （初始值 = cfg 对应字段；与 Mode 同为"运行中快照、下轮生效"的运行边界配置）
	effortMu    sync.RWMutex
	effort      provider.ReasoningEffortLevel
	serviceTier string // 服务档位（与 effort 同一把锁：都是「下轮生效」的请求级参数）
	modelMu     sync.RWMutex
	model       string
	// 单次输出上限 / 上下文窗口：随模型切换联动（SetMaxTokens/SetContextWindow），
	// 运行中的 Run 下一轮 LLM 立即读到新值（streamOnce / maybeCompact 均按 current 取值）
	cfgMu                       sync.RWMutex
	maxTokens                   int64
	contextWindow               int64
	goalAlignmentMu             sync.RWMutex
	goalAlignmentReminderRounds int
	enablePostToolNudge         bool
	// maxParallelOnce 并发上限同步（runTools 首轮执行一次，防重复设置与并发竞争）
	maxParallelOnce sync.Once
}

func NewAgentLoop(opts ...Option) *AgentLoop {
	cfg := Config{
		// 单次运行最大轮数（防失控护栏）。真实长时任务（调研/实现/测试/迭代）轮次需求大，
		// 护栏只作极端失控的兜底，真正失控交给成本预算（Session WithMaxCost）或外部取消。
		// 截断时以 FinishReasonMaxIterations 明确暴露（绝不伪装成自然 stop），客户端据此
		// 提示「已达轮数上限、任务未完成，可继续」而非误判为完成。
		MaxIterations:    1000,
		MaxParallelTools: 8,
		LLMTimeout:       90 * time.Second,
		// 默认不设首事件闸（客户端类口径）：空闲由 StreamStallTimeout 统一兜底。
		// 想更早发现「上游完全无响应」时显式配置 settings agent.first_chunk_timeout。
		FirstChunkTimeout: 0,
		// 空闲预算 3min（2026-09-22 定策，2026-12 扩到覆盖首个事件）：远超健康流的块
		// 间隔（秒级），又明显短于用户的容忍阈值。反馈样本（GLM）：流中段静默 >5min。
		StreamStallTimeout: 3 * time.Minute,
		// 3 次尝试（含首次）：客户端类的做法是「连接/响应头失败重试一次、流中断不盲目
		// 重跑」；11 次 + 1s 固定退避会把一次网络故障放大成重试风暴（真实事件日志：
		// 1210/1226 次 transport 重试都是 1s 间隔）。
		MaxRetries:        3,
		ContextWindow:     128000,
		CompressThreshold: defaultCompressThreshold,
		CompressMargin:    0.1,
		BaseSystemPrompt:  DefaultSystemPrompt,
	}
	for _, o := range opts {
		o(&cfg)
	}
	return &AgentLoop{
		cfg:                         cfg,
		effort:                      cfg.ReasoningEffort,
		serviceTier:                 cfg.ServiceTier,
		model:                       cfg.Model,
		maxTokens:                   cfg.MaxTokens,
		contextWindow:               cfg.ContextWindow,
		goalAlignmentReminderRounds: cfg.GoalAlignmentReminderRounds,
		enablePostToolNudge:         cfg.EnablePostToolNudge,
	}
}

// SetReasoningEffort 会话期间切换思考档位：下一次 LLM 请求生效，不重建 loop/会话。
func (a *AgentLoop) SetReasoningEffort(e provider.ReasoningEffortLevel) {
	a.effortMu.Lock()
	a.effort = e
	a.effortMu.Unlock()
}

func (a *AgentLoop) currentEffort() provider.ReasoningEffortLevel {
	a.effortMu.RLock()
	defer a.effortMu.RUnlock()
	return a.effort
}

// SetServiceTier 会话期间切换服务档位：下一次 LLM 请求生效；"" = 不发（回默认档）。
func (a *AgentLoop) SetServiceTier(tier string) {
	a.effortMu.Lock()
	a.serviceTier = tier
	a.effortMu.Unlock()
}

func (a *AgentLoop) currentServiceTier() string {
	a.effortMu.RLock()
	defer a.effortMu.RUnlock()
	return a.serviceTier
}

// SystemPromptText 下一次请求的完整系统提示词（宿主「提示词预览」自检用：
// 预览拼出来的文本必须与这里逐字节相等，否则「用户看到的 = 模型看到的」不成立）。
// 含 Base/产品层/Current Workspace/AGENTS.md/记忆/技能清单，按真实拼接顺序。
func (a *AgentLoop) SystemPromptText() string { return a.composeSystemPrompt() }

// Model 当前模型名（会话面板/重建后自检用；与 SetModel 同一把锁）。
func (a *AgentLoop) Model() string { return a.currentModel() }

// ReasoningEffort 当前推理档位（同上）。
func (a *AgentLoop) ReasoningEffort() provider.ReasoningEffortLevel { return a.currentEffort() }

// SetModel 会话期间切换模型：下一次 LLM 请求生效，不重建 loop/会话
// （与 effort 同为运行边界配置；事件 Model 字段读 currentModel 保持同步）。
func (a *AgentLoop) SetModel(m string) {
	a.modelMu.Lock()
	a.model = m
	a.modelMu.Unlock()
}

func (a *AgentLoop) currentModel() string {
	a.modelMu.RLock()
	defer a.modelMu.RUnlock()
	return a.model
}

// SetMaxTokens 会话期间切换单次输出上限：下一次 LLM 请求生效，不重建 loop/会话
// （与 model/effort 同为运行边界配置；随模型切换联动，见 bridge switch_model）。
func (a *AgentLoop) SetMaxTokens(n int64) {
	a.cfgMu.Lock()
	a.maxTokens = n
	a.cfgMu.Unlock()
}

func (a *AgentLoop) currentMaxTokens() int64 {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.maxTokens
}

// SetContextWindow 会话期间切换上下文窗口：下一次压缩判定生效（压缩触发线
// ContextWindow × Threshold 随之变化）。随模型切换联动（1M 模型切走/切回）。
func (a *AgentLoop) SetContextWindow(n int64) {
	a.cfgMu.Lock()
	a.contextWindow = n
	a.cfgMu.Unlock()
}

func (a *AgentLoop) currentContextWindow() int64 {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.contextWindow
}

// ContextWindow 当前上下文窗口（随模型切换联动；只读）。
// 宿主用它与主 loop 的一致性校验：子 loop（Explore/spawn）必须拷贝同窗口配置，不得缺省
// （缺省 = 128k 默认，1M 模型下压缩触发线错误）。
func (a *AgentLoop) ContextWindow() int64 {
	return a.currentContextWindow()
}

// Compressor 当前压缩器（可能为 nil = 不压缩；只读）。
// 宿主用它校验"子 loop 与主 loop 同配置但独立实例"（拷贝而非共享 —— 共享同一实例
// 会让子/主运行的压缩互相影响配置与状态）。
func (a *AgentLoop) Compressor() Compressor {
	return a.cfg.Compressor
}

// SetGoalAlignmentReminderRounds 会话期间切换目标一致性提醒阈值：下一次 LLM 请求生效。
// 0 表示禁用；负数按禁用处理。该 setter 只更新运行时阈值，不重置当前 Run 的计数状态。
func (a *AgentLoop) SetGoalAlignmentReminderRounds(n int) {
	if n < 0 {
		n = 0
	}
	a.goalAlignmentMu.Lock()
	a.goalAlignmentReminderRounds = n
	a.goalAlignmentMu.Unlock()
}

func (a *AgentLoop) currentGoalAlignmentReminderRounds() int {
	a.goalAlignmentMu.RLock()
	defer a.goalAlignmentMu.RUnlock()
	return a.goalAlignmentReminderRounds
}

// SetFirstChunkTimeout 会话期间切换首字预算（负数按 0 处理）：**下一次 LLM 请求**生效，
// 不重建 loop/会话。宿主 = bridge 的 set_first_chunk_timeout 命令与 reload_settings 热更。
//
// 为什么默认值要宽到 90s：首字预算**每次尝试独立计时**，而重试不会让同一个慢模型变快
// （同样的网关排队/同样的链路）。30s 时弱网/长首字模型（GLM、Claude 长思考、跨境链路、
// 企业代理）每轮都在 30s 被切 → 重试 10 次全废 → 用户侧恒表现为「总是异常」，最终
// 11×(30s+1s) ≈ 5.7min 后归因成供应商侧故障。详见 Config.FirstChunkTimeout。
//
// 为何必须经 cfgMu：FirstChunkTimeout 是运行期可写字段，而 streamOnce 在 run goroutine
// 上读它 —— 与 SetCompressThreshold 同型（该注释模式见 currentCompressThreshold）。
// 为 0 = 关掉看门狗（**不推荐**：那会让「上游完全无响应」重新变成无限等待，正是 2026-09-18
// 实测 187s 静默挂死的成因）。
func (a *AgentLoop) SetFirstChunkTimeout(d time.Duration) {
	if d < 0 {
		d = 0
	}
	a.cfgMu.Lock()
	a.cfg.FirstChunkTimeout = d
	a.cfgMu.Unlock()
}

// FirstChunkTimeout 当前首字预算（只读）。宿主改完后用它确认落到哪个 loop（与
// SetFirstChunkTimeout 配对；装配期也可用于三宿主一致性校验）。
func (a *AgentLoop) FirstChunkTimeout() time.Duration {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg.FirstChunkTimeout
}

// currentFirstChunkTimeout streamOnce 专用的加锁读取（理由同 currentCompressThreshold）。
func (a *AgentLoop) currentFirstChunkTimeout() time.Duration {
	a.cfgMu.RLock()
	defer a.cfgMu.RUnlock()
	return a.cfg.FirstChunkTimeout
}

// RunOptions 运行选项（RunStream 参数）。
type RunOptions struct {
	// ParentRunId 发起方运行的 RunId（子 agent 场景，由 SubAgent 工具注入）；空 = 根运行。
	// Depth 运行深度（根 = 0）：父子事件流沿此重建调用树。
	ParentRunId string
	Depth       int
	// Name 运行的短标签（子 agent 名，SubAgent 工具注入 agent_spawn 的 name）；空 = 无标签。
	// 前端 AgentStart 事件据此展示子 agent 名。
	Name string

	// TaskId 后台任务 id（异步 SubAgent/Explore 的 runBackground 注入 tk.ID）：AgentStart/
	// AgentEnd 事件据此携带，供前端把运行与任务卡片确定性关联（停止按钮/结果回填/去重）。
	// 空 = 同步运行 / 非后台任务。
	TaskId string

	// InputIds/TurnId 本批输入的精确关联（03 §7.1）：Session.Run 从 takeBatch 的输入元数据
	// 带入，AgentStart 原样透传；空 = 旧调用方/无语音元数据。
	InputIds []string
	TurnId   string

	// ParentTaskId 发起方**后台任务** id（子→孙派发时 = 发起方子智能体的 task_id；
	// SubAgent 工具从 ToolContext.TaskId 注入）。随 AgentStart 下发，卡片从运行事件就能
	// 拿到归属，不依赖 task_started 占位卡还在不在窗口里。空 = 主 Agent 直派 / 同步子运行。
	ParentTaskId string

	// NoPromptEcho 不补发「子运行初始 Prompt」事件（Source=prompt 的 AgentUserMessage）。
	// 只给一种运行用：以落盘上下文续跑、且本轮**没有**新初始指令的（用户对已结束子 agent
	// 说话 —— 那句话走 inbox，Poll 会照常发它自己那条 AgentUserMessage）。此时 input 的
	// 最后一条 user 消息是上一轮的历史，补发等于把旧话当成新指令重复一遍（见 agent_loop
	// 里补发点的注释）。
	NoPromptEcho bool

	// Todo 会话级待办清单（todo 工具经此注入工具上下文）；nil = 无会话待办。
	Todo *todo.Store

	// Approver 人工确认接口（HITL）：工具轮执行前需要审批的调用会逐个请求确认。
	// nil = 不审批（现状）。
	Approver events.Approver

	// Mode 本次运行的模式（三维执行策略：工具可见性/审批决策/行为提示）。
	// 由注入边界组装（Session 快照当前模式 / subagent 按 Spec 指定）；nil = 现状
	// （全工具 + 工具自声明审批 + 无模式提示）。整个 Run 期间不变（快照语义：
	// 运行中切换模式只影响下一次 Run）。
	Mode *Mode

	// Poll 每轮 LLM End 自然结束（finish=stop）时的插话检查点；工具调用轮不插话。nil = 不插话。
	Poll func(ctx context.Context) []core.Message
	// OnRunning 运行开始后回调（ac 已就绪），供外层持有运行句柄（如打断）。
	OnRunning func(ac *AgentContext)
	// OnTurn 每轮结束检查点回调（ac 已含本轮产出：assistant 回复/工具回执/插话输入），
	// 供外层做增量持久化 —— 长时运行崩溃恢复的粒度 = 轮。
	OnTurn func(ac *AgentContext)

	// CommandHandler 自定义命令执行器（命令框架）：注入段剥出的非内置命令
	//（compact/skills 走内核路径）经此回调；nil = 未知命令报错。
	// Session.RegisterCommand 注册表经闭包注入（session → agents 单向依赖）。
	CommandHandler func(ctx context.Context, name string, args string) error

	// PreToolUse 工具执行前回调（E：模式过滤后、审批前；可拒绝、可改写输入）。
	// PostToolBatch 工具批执行后回调（E：返回 true = 策略性终止，AgentEnd stop）。
	// PreCompact 压缩前回调（E：返回串注入压缩输入，摘要可见、输出不含）。
	// 子 agent 继承通道：ToolContext.Hooks（subagent 组装子 RunOptions 时透传，
	// Spec.DisableHookInherit 可关）。
	PreToolUse    events.PreToolUseHook
	PostToolBatch events.PostToolBatchHook
	PreCompact    events.PreCompactHook

	// v4 审批闸门：由 Session 包装进 Approver；子 agent 通过 ToolContext.Approver
	// 继承同一个包装，不需要再复制一份（避免 hook 双跑）。
	PermissionRequest events.PermissionRequestHook
	PermissionDenied  events.PermissionDeniedHook

	// v4 后台子 agent 任务生命周期（只有 SubAgent 任务；不是 TODO）。
	TaskCreated   events.TaskCreatedHook
	TaskCompleted events.TaskCompletedHook

	// v4 用户命令展开前（仅主智能体；命令由 Session 执行）。
	UserPromptExpansion events.UserPromptExpansionHook

	// 以下为 hooks 能力扩展（2026-09-20，见 docs/graft-integration/05-hooks-能力设计规范.md）。
	// 全部为 nil 时行为与扩展前完全一致（向后兼容）：

	// PostToolUse 工具**成功**落定后回调（逐工具粒度）：注入串追加到该结果文本尾部。
	// v3 起失败走 PostToolUseFailure（Claude 同义）；失败结果不再触发本钩子。
	PostToolUse events.PostToolUseHook
	// PostToolUseFailure 工具失败（IsError）后回调：注入串追加到失败结果，提供修复线索。
	PostToolUseFailure events.PostToolUseFailureHook
	// PostCompact 压缩成功后回调（输出忽略，用于观测/外部索引重建）。
	PostCompact events.PostCompactHook
	// Stop 收尾门控点（截断判定之前）：可要求"再跑一轮"（带上限，见 AgentContext.stopHookBlocks）。
	Stop events.StopHook
	// SystemExtra 每 Run 追加到系统提示词（**在 Mode.SystemHint 之前**）的额外内容。
	// 用途：hooks 的 SessionStart 注入——会话内保持稳定即不破坏 provider 前缀缓存；
	// 不要用它做"每轮变化"的注入（那会每轮击穿缓存，应该走 user 消息）。
	SystemExtra func() string

	// TaskSink 摘离（promote）工具任务完成回调（Session 接线 → PushTaskResultStatus）：
	// 运行中的长工具/同步子 agent 被摘离为后台任务后，完成后真实结果经此回调回传主会话
	//（模型下轮续跑）。interrupted = 该任务经精确中断（InterruptTask）终止——终态为
	// interrupted 而非 failed/completed，结果/错误文本仍完整保留。nil = 摘离结果仅事件
	//（ToolResponse），不推回（决策 #6）。
	TaskSink func(taskID string, r core.ToolResult, interrupted bool)
	// AsyncPromoteAfter 工具运行超过此阈值自动摘离为后台任务；0 = 关（默认，决策 #5）。
	// 用户主动 promote（Session.PromoteTask → bridge promote_task）恒可用，不受此影响。
	AsyncPromoteAfter time.Duration

	// TaskState 后台任务状态渲染回调（S1-B 交接提醒的 [TaskStates] 段来源）：
	// 压缩成功后注入的 CompactHandoffReminder 里附在途任务状态（id/名称/最后已知状态），
	// 续跑模型由此知道哪些任务还挂着（未见终态 = running，不得假设完成）。
	// 由 Session 组装时闭包取 Registry().List() 渲染；nil（子 agent 运行等无 Registry
	// 场景）= 不注入该段。
	TaskState func() string

	// BatchCreated 批控制器创建回调（Session 接线 → 注册 tooltask-* 精确中断路由）：
	// runTools 创建控制器后、RunBatch 前调用——任务启动即可被精确中断。
	// BatchClosed 批控制器回收回调（Session 接线 → 注销）：runBatch 返回且批内全部
	// 已摘离任务交付完成后触发一次（防注册表泄漏；零摘离批在 runBatch 返回即触发）。
	// 二者均 nil = 中断路由不可用（直接运行、无宿主的场景）。
	BatchCreated func(b *tools.BatchController)
	BatchClosed  func(b *tools.BatchController)

	// ArtifactVersions 产物版本投影的来源（Artifacts V2 §12.2 M7）：在 collector.collect()
	// 之后、AgentEnd 发出之前调用一次，返回值原样放进 AgentEnd.ArtifactVersions。
	//
	// 为什么是可选回调而不是 agents 直接读版本库：Store 在宿主手里（按工作区缓存、
	// 生命周期比 loop 长），agents 包也不该认识产物区的写入语义。nil = 不填充
	// （SDK 独立使用 / 未接版本库的宿主）——字段因此必须可空，这是设计允许的状态，
	// 不是「忘了接线」的静默降级：旧日志里这个字段本来就为空。
	ArtifactVersions func() []events.ArtifactVersionRef
}

// Run 执行一次 agent 运行（无插话），返回携带最终状态与累计结果的 AgentContext。
func (a *AgentLoop) Run(ctx context.Context, input []core.Message, handler events.EventHandler) *AgentContext {
	return a.RunStream(ctx, input, handler, nil)
}

// RunStream 执行一次 agent 运行，支持插话与运行句柄回调（见 RunOptions）。
func (a *AgentLoop) RunStream(ctx context.Context, input []core.Message, handler events.EventHandler, opts *RunOptions) *AgentContext {
	if handler == nil {
		handler = func(context.Context, events.Event) {}
	}
	if opts == nil {
		opts = &RunOptions{}
	}

	// 产出采集（Artifacts）：包装 handler 旁路记录 write/edit 类工具的落盘变更，
	// 供 AgentEnd.Artifacts 携带（宿主的「本次产出」卡片）。在此处包装而非工具调用点
	// 埋点：一个点覆盖主/子 agent（子 agent 经 agent_spawn 走自己的 RunStream），
	// 且不侵入 runTools/engine（不改工具执行链路）。
	//
	// runID 先于采集器生成：采集器要按 RunId 过滤 —— 子 run 的事件会经
	// subagent.runSync 原样流进父 handler，不判 RunId 就会把子 run 的产出
	// 重复记到父 run 的清单里（用户 2026-11「前一轮的结果汇总到后一轮」）。
	runID := newRunID()
	collector := newArtifactCollectorForRun(a.cfg.WorkingDir, a.cfg.SessionID, runID)
	handler = collector.wrap(handler)

	// 变更检测通道（设计文档 §8.3，D13「文件系统是唯一事实源」）：
	// 工具 hook 只能**归因**（bash 重定向、构建、脚本、rm/mv 一个都不经过它），
	// 所以「本轮改了什么」由开始快照 ↔ 收尾快照的差集发现，watcher 只负责把收尾
	// 那次遍历从全树缩到脏目录。两者都在这里建立：早于任何工具执行。
	startSnap, snapOK := Snapshot{}, false
	if strings.TrimSpace(a.cfg.WorkingDir) != "" {
		snap, snapErr := CaptureSnapshot(a.cfg.WorkingDir, SnapshotOpts{})
		if snapErr != nil {
			// 快照失败不阻断 run：只剩 hook 单通道（会漏 bash/脚本写入），但运行照旧。
			logArtifactDetect("开始快照失败，本轮退化为 hook 单通道: %v", snapErr)
		} else {
			startSnap, snapOK = snap, true
		}
	}
	// NewChangeWatch 失败不返回错误（降级对象 + nil）：fsnotify 起不来是预期情形，
	// 收尾走纯快照模式（R22）。defer 覆盖 abort/error/正常三种退出路径。
	watcher, _ := NewChangeWatch(a.cfg.WorkingDir, WatchOpts{})
	defer func() { _ = watcher.Close() }()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	todoStore := opts.Todo
	if todoStore == nil {
		// 独立待办：未注入（子 agent / 直接运行）时每次运行自带一份独立 store，
		// 随运行销毁不持久化 —— 子 agent 不继承父的待办，有自己独立的 TODO 管理。
		todoStore = todo.New()
	}
	ac := &AgentContext{
		RunId:       runID,
		Handler:     handler,
		ctx:         runCtx,
		cancel:      cancel,
		ParentRunId: opts.ParentRunId,
		Depth:       opts.Depth,
		Name:        opts.Name,
		Todo:        todoStore,
		Approver:    opts.Approver,
		Mode:        opts.Mode,
		est:         &estimator{},
		failures:    newFailureLedger(),
	}
	// 子智能体身份（后台任务 id）：本运行发出的事件都盖上它（见 emit）。
	// 空 = 主会话运行 / 同步子运行 ⇒ 不盖 ⇒ 事件 JSON 逐字节不变。
	ac.AgentTaskId = opts.TaskId
	ac.fileLedger = newFileLedger()

	// 命令消费（B）：剥出内部指令消息执行 —— 必须在 system 注入之前
	//（指令消息是 system 角色且 messageText 为空——command 块不在 text/summary
	// 白名单——若不先剥出会被下方的「内容比较替换」当旧 system 覆盖，命令丢失）。
	// 命令的上下文产物（skills load 的技能指令）随本步原位落进消息列表：**不进
	// system 提示词**（那是缓存前缀首段，中途改它 = 整段上下文重写缓存，见
	// core.NewSkillMessage）。
	input = a.injectCommands(ac, opts, input)

	// 系统提示词注入：分层组装（行为契约 base + 产品层 + 工作记忆 Agent.md + 技能清单）
	// + 模式提示 Mode.SystemHint（最尾部：模式切换只影响尾段，稳定前缀保持缓存命中）。
	// 首条非 system / 为空 → 前置注入；是 system 但内容不同 → 原位替换
	// （恢复会话时 SystemPrompt/Agent.md/技能变更自动生效）；内容相同 → 不动
	// （字节稳定 = provider 前缀缓存命中，零历史噪音）。不修改调用方切片。
	systemChanged := false
	systemPrompt := a.composeSystemPrompt()
	// hooks 能力扩展：SystemExtra（如 SessionStart 注入的仓库图谱定向）追加在
	// Mode.SystemHint **之前** —— 模式提示保持最尾部（模式切换只影响尾段），
	// SystemExtra 在会话内稳定 → provider 前缀缓存不受影响。
	if opts != nil && opts.SystemExtra != nil {
		if extra := strings.TrimSpace(opts.SystemExtra()); extra != "" {
			if systemPrompt != "" {
				systemPrompt += "\n\n"
			}
			systemPrompt += extra
		}
	}
	if opts.Mode != nil && opts.Mode.SystemHint != "" {
		if systemPrompt != "" {
			systemPrompt += "\n\n"
		}
		systemPrompt += opts.Mode.SystemHint
	}
	if systemPrompt != "" {
		switch {
		case len(input) == 0 || input[0].Role != core.System:
			input = append([]core.Message{core.NewSystemMessage(systemPrompt)}, input...)
			systemChanged = true
		case messageText(input[0]) != systemPrompt:
			input[0] = core.NewSystemMessage(systemPrompt)
			systemChanged = true
		}
	}
	ac.Messages = append([]core.Message(nil), input...)
	// @引用展开边界（AgentHarness 层）：只展开「本次新增的 user 输入」，不重复展开
	// 历史 user 消息（否则每次请求都重新展开全部历史引用 → 上下文膨胀 + LLM 困惑 +
	// refs_loaded 重复通知）。inputMark 记录待展开消息的起始下标：初始输入从 0 展开；
	// Poll 追加新输入后更新为追加位置；压缩/clear 后重置。
	ac.inputMark = 0
	if systemChanged {
		ac.RunHistory = append(ac.RunHistory, input[0])
	}
	if opts != nil && opts.OnRunning != nil {
		opts.OnRunning(ac)
	}

	startTime := time.Now()
	ac.Handler(ac.ctx, &events.AgentStart{
		Index:        0,
		Content:      firstUserInput(input),
		RunId:        ac.RunId,
		Name:         ac.Name,
		TaskId:       opts.TaskId,       // 后台任务 id（前端任务卡片关联锚；空 = 非后台任务）
		ParentTaskId: opts.ParentTaskId, // 发起方任务 id（子→孙派发）：卡片的归属锚
		ParentRunId:  ac.ParentRunId,
		Depth:        ac.Depth,
		Model:        a.currentModel(),
		// ContextWindow 上报（问题六）：前端占比分母单一事实源（1M 热切换后本地表滞后）
		ContextWindow: a.currentContextWindow(),
		InputIds:      append([]string(nil), opts.InputIds...),
		TurnId:        opts.TurnId,
		Timestamp:     time.Now(),
		EventType:     events.AgentStartType,
	})
	// 子运行的初始输入（主智能体派给它的 Prompt）在 AgentStart **之后**补一条 user 消息
	// 事件：子会话转录此前只有 assistant 输出，第一条 user（「我派的活」）永久空缺
	// （2026-11-04 用户报障）。初始 prompt 原先只进 checkpoint/journal，没有走事件流；
	// 唯一的 AgentUserMessage 发出点在 subagent 的 Poll（只覆盖 inbox 投递）。
	//
	// 时机是硬约束：两侧 reducer（Go view_reducer / 前端 appendAgentUser）都只往
	// **已存在的 agent 卡片**追加 user 项，早于 AgentStart 发出会被静默丢弃。
	// 门控 ParentRunId 非空（= 子运行）：主会话的用户输入走 UserInputsConsumed，
	// 这里补发会双份。NoPromptEcho 再排除一种子运行：初始 input 是**落盘的旧上下文**、
	// 本轮没有新指令（用户对已结束子 agent 说话，那句话走 inbox 由 Poll 自己发事件）——
	// 补发只会把历史里最后一条 user 消息当成新指令重复一遍。
	if ac.ParentRunId != "" && !opts.NoPromptEcho {
		if promptText := firstUserInput(input); promptText != "" {
			ac.Handler(ac.ctx, &events.AgentUserMessage{
				RunId:     ac.RunId,
				TaskId:    opts.TaskId,
				Text:      promptText,
				Source:    events.AgentUserSourcePrompt,
				Timestamp: time.Now(),
				EventType: events.AgentUserMessageType,
			})
		}
	}

	lastContent := ""
	lastReasoning := ""
	var allToolCalls []core.ToolCall // 本轮所有工具调用（跨轮累计，供 AgentEnd 聚合）
	for ac.Iteration = 1; a.cfg.MaxIterations <= 0 || ac.Iteration <= a.cfg.MaxIterations; ac.Iteration++ {
		if ac.IsAborted() || ac.IsStopped() {
			break
		}

		// 每轮 LLM Start 前：尝试收集暂存用户输入（方案点1——每轮 Start 收集一波用户
		// Messages 拼到数组末尾）。复用 Poll 插话回调 drain inbox（并发出 UserInputsConsumed
		// 确认）；无输入则无操作。与 stop 边界插话互补：此处覆盖工具调用轮，让用户运行中
		// 连发的消息下一轮 LLM Start 就进上下文（而不用等到 stop 边界/run 结束）。
		if opts != nil && opts.Poll != nil {
			if inputs := opts.Poll(ac.ctx); len(inputs) > 0 {
				ac.Messages = append(ac.Messages, inputs...)
				ac.inputMark = len(ac.Messages) - len(inputs) // @展开边界：新输入从这开始
				a.onTurn(ac, opts)                            // 检查点：本轮输入已就绪
			}
		}

		// 运行中命令消费（B）：Poll 插话检查点注入的输入可能含命令消息
		//（onTurn 检查点先于本点，Session persist 过滤兜底双保险——指令消息不持久化）
		ac.Messages = a.injectCommands(ac, opts, ac.Messages)

		// clear 命令（B）：清空全部上下文历史，仅保留首条 system（系统提示词每轮
		// 由 composeSystemPrompt 重建，保留只为首条不变量；其余含旧摘要全部丢弃），
		// 然后 Stop 结束本轮——上下文已空，无需再跑 LLM，下轮从零开始。
		if ac.forceClear {
			ac.forceClear = false
			if len(ac.Messages) > 0 && ac.Messages[0].Role == core.System {
				ac.Messages = ac.Messages[:1]
			} else {
				ac.Messages = nil
			}
			ac.inputMark = len(ac.Messages) // clear 后无待展开原文
			ac.Stop()
			continue // 下轮顶部 IsStopped → break
		}

		// 已加载技能的历史注入（B）：见 injectCommands —— 命令产出的技能指令
		// 原位替换指令消息落在对话尾部（不进 system：system 是缓存前缀首段，
		// 中途加层会让整段上下文重写缓存，见 core.NewSkillMessage）。

		forced := ac.forceCompact
		ac.forceCompact = false
		// 同批 compact + 用户正文（session_send 的 command + text）：压缩后必须继续
		// 跑一轮，否则正文因 Stop 永远没有模型回答。
		// 正文在压缩后还剩多少取决于压缩器（llm_compressor.Compact 的上游契约，
		// 此处不改）：默认 LatestUserMaxTokens（8k 估算 token）以内由 latestUser
		// 块逐字保留；超过上限则并入压缩输入，压缩后只剩摘要要点、原文不再保留。
		// 两种情形都必须继续 —— 摘要 + 交接提醒足以接着回答，Stop 则连这一轮都没有。
		// 纯 /compact（命令之后没有新用户内容）仍保持「独立操作」语义。
		continueAfterCompact := forced && ac.compactHasBody
		ac.compactHasBody = false
		a.maybeCompact(ac, opts, forced)
		// 手动压缩是独立操作：只有命令、没有正文时停在当前状态，等待用户下一条输入；
		// 同批带正文则继续当前轮（见上）。
		if forced && !continueAfterCompact {
			ac.Stop()
			continue
		}

		// 本轮 LLM 调用（聚合结果经 roundResult 填充，重试复用同一结构）
		var round roundResult
		err := a.streamWithRetry(ac, &round)
		if err != nil {
			// R2/C7 overflow 重试：上下文超限错误 → 强制压缩一次 → 重试本轮。
			// 每 Run 限一次（overflowRetryUsed）：再超限说明压缩后仍放不下或压缩
			// 失败，原样暴露错误（最坏退化为现状）。
			if !ac.overflowRetryUsed && a.cfg.Compressor != nil && isContextOverflowError(err) {
				ac.overflowRetryUsed = true
				a.maybeCompact(ac, opts, true)
				continue
			}
			ac.Err = err
			break
		}
		lastContent, lastReasoning = round.content, round.reasoning
		// A1(b) 零输出 run 的可见化：本轮是否产出过 assistant 文本（trim 后非空）。
		// 只看聚合后的 round.content —— 流式增量只走事件，最终文本由 LLMEnd.Content 携带。
		// 「产出过可见交付」= 有文本**或**有媒体。纯图回复（正文为空）也是交付：
		// 只看文本会让画完图的运行被记成「全程没说一句话」（2026-12 走查 D 类问题）。
		if strings.TrimSpace(round.content) != "" || len(round.media) > 0 {
			ac.sawAssistantText = true
		}
		// 一次成功的 LLMStart → LLMEnd 是一轮 Agent 决策。Provider 重试只有
		// 最终成功返回后才到达这里，因此同一逻辑轮只计一次。
		a.recordGoalAlignmentLLMRound(ac)

		if round.finishReason != core.FinishReasonToolCall || len(round.toolCalls) == 0 {
			// 工具轮后的空回复轮续跑（问题十三）：部分推理模型在工具结果回写后输出
			// 「仅 reasoning、无 content 无工具调用」的空轮即 stop——任务被静默中断，
			// 用户必须再输入才继续。此处注入一次性 ephemeral 提醒让模型继续；
			// 再空则按现状结束（防死循环）。非工具轮后的空轮维持原语义。
			if round.content == "" && len(round.media) == 0 && a.enablePostToolNudge && ac.afterTools && !ac.postToolNudgePending && !ac.postToolNudgeUsed {
				ac.postToolNudgePending = true
				ac.postToolNudgeUsed = true
				ac.afterTools = false
				continue
			}
			ac.afterTools = false
			if opts != nil && opts.Poll != nil {
				// 空回复轮（模型只思考/无可见文本、无工具调用）不回写上下文 —— 否则
				// 历史里多一条空 assistant 消息，下一轮回传时上游 400 "content or
				// tool_calls must be set"（opencode 网关 2026-08-17 实证）。
				if round.content != "" || len(round.media) > 0 {
					assistantMsg := core.NewAssistantMessageWithSignature(
						assistantBlocks(round),
						round.reasoning, round.reasoningSignature,
						nil,
					)
					assistantMsg.Model = a.currentModel() // 同模型 thinking 回传判断（对齐 pi isSameModel）
					assistantMsg.AssistantBlocks = round.blocks
					ac.Messages = append(ac.Messages, assistantMsg)
					ac.RunHistory = append(ac.RunHistory, assistantMsg)
				}
				if inputs := opts.Poll(ac.ctx); len(inputs) > 0 {
					ac.Messages = append(ac.Messages, inputs...)
					a.onTurn(ac, opts) // 检查点：本轮产出 + 插话输入已就绪
					continue
				}
			} else {
				// 非流式模式：最终回复只计入本轮历史（不回写上下文，保持 Messages 语义）
				if round.content != "" || round.reasoning != "" || len(round.media) > 0 {
					sigMsg := core.NewAssistantMessageWithSignature(
						assistantBlocks(round),
						round.reasoning, round.reasoningSignature,
						nil,
					)
					sigMsg.Model = a.currentModel() // 同模型 thinking 回传判断（对齐 pi isSameModel）
					sigMsg.AssistantBlocks = round.blocks
					ac.RunHistory = append(ac.RunHistory, sigMsg)
				}
			}
			// 收尾门控（2026-10 决策：已删除两道「引擎替模型决定再跑一轮」的门控）
			//
			// 删除的是：① R1/B2 在途任务提醒（旧 agent_loop 门控 3，PendingTasksNudge）；
			// ② A4/B4 收尾前完成度检查（旧门控 4，TodoGate / IncompleteTodosReminder）。
			//
			// 为什么删（会话日志实测，925 个会话快照）：
			//  - 门控 3 触发 461 次，其中 344 次（74.6%）清单里 0 个在途任务 —— 它消费的是
			//    session.taskStateSnapshot（reg.List() 全量台账，终态任务也在内、registry
			//    只增不删），却当成「有在途任务」的布尔判据，于是在什么都没跑的时候也注入
			//    "Background tasks are still running"，并把已完成任务列成在途。
			//  - 这些误报开出 184 次后续工具轮（bash 141），另有 190 次纯文字轮补白
			//    （88.5KB）——模型只能自己找活干，甚至回头推翻上一条正确结论。
			//  - 门控 4 判据没错，但代价结构错：145 次触发里 123 次的下一轮只调了
			//    todo_update（记账），用最贵的机制做最廉价的记账。
			//
			// 为什么删了不丢东西：后台任务结果经 registry.OnTaskDone → Session.PushTaskResult
			// （入 inbox）→ bridge 的 bs.wakeRun()（desktop/bridge/main.go，注释「空闲续跑」）
			// 唤醒 run loop 起**新 Run**，模型照样看到结果——投递不依赖本 loop 还活着。
			// 语义差异：结果到达现在是「AgentEnd 之后的新 Run（AgentStart）」，而不是同一个
			// Run 里莫名多一轮。
			//
			// 保留：Stop hook（外部显式声明「继续」，见下）与工具轮空回复续跑（模型侧空轮，
			// 非引擎替模型判断）。子 loop 的在途孙任务门控（subagent.go，判据用
			// InFlightDescendants 且按 running/interrupting 过滤）不动。
			// Stop（hooks 能力扩展）：本轮收尾门控（在截断判定之前）。
			// 外部 hook 可要求"再跑一轮"（社区里 Stop-hook loop 类工具的用法：让 agent
			// 继续未完成的工作）。三重护栏缺一不可：① 只在收尾门控生效（abort /
			// ctx 取消 / 更早的出错路径在此前已 break —— 那些属打断，不该再拖一轮；
			// 注意截断判定在本门控**之后**，所以截断轮也会先派发 Stop，
			// LastAssistant 可能为空）；② 每 Run 次数上限 maxStopHookBlocks=8
			// （对标 Claude Code 的连续 block 上限）；③ hook panic → 视为"不继续"
			// （坏 hook 不得卡住会话）。
			if opts != nil && opts.Stop != nil && !ac.IsAborted() && ac.ctx.Err() == nil &&
				ac.stopHookBlocks < maxStopHookBlocks {
				cont, panicked := callStop(opts.Stop, ac.ctx, events.StopContext{
					RunId:         ac.RunId,
					LastAssistant: round.content,
					Iteration:     int64(ac.Iteration),
				})
				if panicked {
					toolHookWarning(ac, "Stop", "hook panicked, treated as no-continue")
				}
				if cont.Continue {
					ac.stopHookBlocks++
					reason := strings.TrimSpace(cont.Reason)
					if reason == "" {
						reason = "the hook asked you to keep working on the current task"
					}
					ac.Messages = append(ac.Messages, core.NewSystemMessage(fmt.Sprintf(
						"<system-reminder>A Stop hook asked this turn to keep going (%d/%d):\n%s\n</system-reminder>",
						ac.stopHookBlocks, maxStopHookBlocks, reason)))
					a.onTurn(ac, opts) // 检查点：提醒已就绪
					continue
				}
			}
			// 输出被上限截断、零可见内容 → **等价于「什么都没有」的收尾**，如实报错终止
			// （2026-09-24，用户裁定「不该让引擎提醒/续跑，截断就该如实报错」）。
			//
			// 形态（实测，三个子 agent 同一病）：finish_reason=length、content 为空、输出
			// 预算全花在 reasoning 上（opencode2/deepseek-v4.1-flash 配 max_tokens=12800，
			// 单轮 reasoning 3.6 万字符）。此前与「模型自己说完就停」完全同形，循环按自然
			// stop 收尾 → **零交付却报成功**：子 agent 状态 completed、结果为空串，主 agent
			// 当成"已完成"继续往下走，用户看到任务莫名结束且全程无任何报错。
			//
			// 为什么判定放在这里（Stop 门控之后、静默结束事件之前）：
			//   - 收尾轮无文本 + 无工具调用 ⇒ 本次 Run 没有任何可交付物，唯一诚实的终态是失败；
			//   - 先于静默结束事件：截断是更强的判据（引擎已知上游为何切断），报错即可，
			//     不必再叠加一条"静默结束"读数；
			//   - 在 Stop 门控之后：若 Stop hook 要求继续，上面已 continue，本轮不会
			//     走到截断报错；若 hook 不继续，截断仍如实报错。引擎自身不因截断自动
			//     重试（重试装不下同一份答案），但外部 hook 可以显式要求继续（上限 8）
			//     ——那是用户策略，不是引擎替模型重试。
			//
			// 不重试：截断是**配置与任务的匹配问题**（输出预算 < 该任务需要的答案量），
			// 重试装不下同一份答案，只会再烧一轮 token。不判永久错误：调大 max_tokens /
			// 拆小任务后同一请求完全可能成功，它不该被 MarkPermanent 的语义污染。
			if round.finishReason == core.FinishReasonLength && strings.TrimSpace(round.content) == "" && len(round.media) == 0 {
				ac.Err = &provider.OutputTruncatedError{
					Limit:            a.currentMaxTokens(),
					ReasoningChars:   len(round.reasoning),
					HadAssistantText: ac.sawAssistantText,
				}
				break
			}
			// A1(b)/C9 静默结束的可见事件（**只加可观测性，不改模型行为**）：走到 stop
			// 检查点意味着模型这一轮既没产出文本、也没发起工具调用 —— 即**没有交付最终
			// 答复** —— 用户与宿主看不到任何最终回复，此前这种「静默结束」在事件流里没有
			// 任何痕迹（B4 收尾门控不覆盖该形态：从未建过 todo ⇒ 不触发）。
			//
			// 判据为何是「收尾轮无文本」而非「全程无文本」（C9，2026-09-18 主会话裁定）：
			// 旧判据（ac.sawAssistantText == false）会漏掉「说了话、干了活、最后没交付」这
			// 一形态 —— 当天 C2 委派（task-4mm4rucv）静默死亡，轨迹里 round 67 明确有文本
			//（"Now let me write the C2.3 quantification document:"）、跑满 72 轮、改动落盘
			// 完整，却没有送达任何报告：按旧判据这次死亡根本不会被记录，而它恰恰是最需要
			// 被记录的形态。放宽后两种形态仍可拆分：事件里的 SawAssistantText
			//（= ac.sawAssistantText）区分「全程一句话没说」（A1，基线 31/1.3%）与
			// 「说过话但最后没交付」（C2，基线 85/3.5%）。
			//
			// 这里只把静默结束变成可见事实，不注入提醒/nudge（模型可见的兜底是 A1(a) 的
			// postToolNudge，另一项工作）。
			// 为什么不是「失败」：IsError / AgentEnd 语义都不动 —— 静默结束也可能是
			// 用户主动放弃或本就不需要回复，把它报成 error 会污染失败率读数。
			// 守卫同 B4 门控：abort / ctx 取消属打断而非自然收尾，不发事件；
			// 出错路径（ac.Err != nil）在上面就已 break，到不了这里。
			if strings.TrimSpace(round.content) == "" && len(round.media) == 0 && !ac.IsAborted() && ac.ctx.Err() == nil {
				a.emitRunSilentEnd(ac, len(allToolCalls))
			}
			a.onTurn(ac, opts)
			break
		}

		allToolCalls = append(allToolCalls, round.toolCalls...)
		results, err := a.runTools(ac, opts, round.toolCalls)
		if err != nil {
			// R2：工具批/审批等待因 ctx 取消或 approver 关闭返回 err 时，必须落到 ac.Err，
			// 否则 RunStream 以 stop 收尾（Session 还会误记 consumed）。abort 路径的
			// FinishReason 仍由 ac.IsAborted() 优先判为 abort（非失败）。
			ac.Err = err
			break
		}
		if results == nil {
			break
		}
		// LLM 轮已经计数；工具执行结束后仅处理成功 write/edit 的清零。
		a.resetGoalAlignmentAfterSuccessfulWrite(ac, round.toolCalls, results)

		// 工具结果按 Id 回写上下文，进入下一轮（assistant 消息完整回传 Reasoning/ToolCalls，
		// 推理模型如 DeepSeek 在工具调用场景要求完整回传，否则 400）
		assistantMsg := core.NewAssistantMessageWithSignature(
			assistantBlocks(round),
			round.reasoning, round.reasoningSignature,
			round.toolCalls,
		)
		assistantMsg.Model = a.currentModel() // 同模型 thinking 回传判断（对齐 pi isSameModel）
		assistantMsg.AssistantBlocks = round.blocks
		ac.Messages = append(ac.Messages, assistantMsg)
		ac.RunHistory = append(ac.RunHistory, assistantMsg)
		byId := make(map[string]core.ToolResult, len(results))
		for _, r := range results {
			byId[r.Id] = r
		}
		for _, tc := range round.toolCalls {
			if r, ok := byId[tc.Id]; ok {
				// 工具结果原样入历史：引擎侧已在工具执行层做单结果截断（20KB），
				// 上下文预算只由压缩（compress_threshold）治理 —— 不再做任何
				// 历史改写型「瘦身」，否则每轮都会打断前缀缓存。
				text := r.Result
				// 图片类工具结果（read_file 读图 / 截图 / MCP image）：图片块随 tool
				// 消息原样入上下文（模型可见）。
				// 媒体块按 Wire 分发（2026-12-10）：
				//   inline → 字节随 tool 消息进上下文（模型要真的看见像素）；
				//   ref    → 只在结果文本里附占位符，不发块。
				// 旧消息没有 Wire 字段，core.WireOf 会把 image 推导成 inline —— 行为不变。
				var images []core.Content
				var placeholders []string
				for _, b := range r.Blocks {
					if !core.IsMediaType(b.Type) {
						continue
					}
					switch core.WireOf(b) {
					case core.WireInline:
						images = append(images, b)
					default:
						if b.Placeholder != "" {
							placeholders = append(placeholders, b.Placeholder)
						}
					}
				}
				if len(placeholders) > 0 {
					text = strings.TrimRight(text, "\n") + "\n" + strings.Join(placeholders, "\n")
				}
				toolMsg := core.NewToolMessageWithImages(tc.Id, text, images)
				// 文件账本记账（S1-B）：append 前记录 read/write 类工具触达的路径；
				// bash 等不记（避免误报）
				recordFileOps(ac, tc)
				ac.Messages = append(ac.Messages, toolMsg)
				ac.RunHistory = append(ac.RunHistory, toolMsg)
			}
		}
		ac.afterTools = true // 空轮 nudge 触发条件（问题十三）：标记上一轮为工具轮
		a.onTurn(ac, opts)   // 检查点：工具轮产出已回写
	}

	// 护栏截断时 for 的后置自增会让 Iteration 多 1，归一到实际执行轮数（不限制时跳过）。
	// hitMaxIter = 因 MaxIterations 护栏截断（模型仍在工具循环中就被强制终止），
	// 而非模型自然 stop / abort / error。自然 stop 时 Iteration ≤ MaxIterations，
	// 此处恒为 false；截断时最后一次工具批把 Iteration 推到 MaxIterations+1 → true。
	hitMaxIter := a.cfg.MaxIterations > 0 && ac.Iteration > a.cfg.MaxIterations
	if hitMaxIter {
		ac.Iteration = a.cfg.MaxIterations
	}

	// AgentEnd：整次运行的结算（与单次 LLMEnd 的区别见 events.AgentEnd 注释）
	endReason := core.FinishReasonStop
	errMsg := ""
	errKind := ""
	cancelReason, cancelScope := ac.CancelInfo()
	switch {
	case ac.IsAborted():
		endReason = core.FinishReasonAbort // 主动打断（如用户插话中断），非失败
		ac.Err = nil                       // abort 非失败：清掉 ctx 取消等错误，避免子 agent/后台任务把它当失败
	case ac.Err != nil:
		endReason = core.FinishReasonError
		errMsg = ac.Err.Error()
		errKind = llmErrorKind(ac, ac.Err) // 类型标签：rate_limit/permanent/canceled|aborted/generic
	case ac.IsStopped():
		endReason = core.FinishReasonStop // 策略性终止（PostToolBatch 等）：正常 stop
	case hitMaxIter:
		// 达到轮数护栏被截断：任务未完成、无最终答复，须以 distinct reason 暴露，
		// 否则 UI 会误判为自然 stop「完成」——用户只能靠再次输入「继续」续跑。
		endReason = core.FinishReasonMaxIterations
	}
	if endReason != core.FinishReasonAbort {
		cancelReason, cancelScope = "", ""
	}
	usage := ac.Usage
	ac.FinalResponse = lastContent
	// 收尾检测（§8.3.6）：**先停 watcher 再定稿** —— 边扫边变会让「读到的 size」
	// 与「稍后的事件」互相矛盾，先停事件流再读盘才能得到一致的一帧。
	// Close 幂等，上面的 defer 仍会再调一次（abort 早退路径也停）。
	_ = watcher.Close()
	if snapOK {
		// rescan 范围：watcher 可用且没溢出 → 只扫脏目录；否则（降级 / 事件溢出 /
		// 根本没建起来）→ 全树兜底。这条分支就是 R22 的「双通道」实现：watcher 只是
		// 增量，权威永远由这次快照给出。
		opts := SnapshotOpts{}
		if !watcher.Degraded() && !watcher.Dropped() {
			opts.OnlyDirs = watcher.DirtyDirs()
		}
		rescan, rescanErr := CaptureSnapshot(a.cfg.WorkingDir, opts)
		if rescanErr != nil {
			logArtifactDetect("收尾快照失败，本轮只有 hook 通道: %v", rescanErr)
		} else {
			// bash/构建/脚本/rm/mv 的写入只可能出现在这里；与 hook delta 的合并
			// 规则见 absorbChanges（路径并集、created 取并集、size/hash 以盘为准）。
			// 快照是**工作区级**的：absorbChanges 会再按 mtime/窗口/他人认领过滤掉
			// 别的会话、别的 run、外部进程的落盘（2026-11 归属修正）。
			// 用 Detail 版本而不是 DiffSnapshots：快照没看全（条目上限截断）这件事
			// 必须留下痕迹 —— 否则「没变」和「没看全」在清单上长得一模一样（§6.3-3）。
			diff := DiffSnapshotsDetail(startSnap, rescan)
			collector.absorbChanges(diff.Changes, a.cfg.WorkingDir)
			if diff.Partial() {
				// 只写诊断日志：不新增事件、不改前端契约（两侧的误报已由 diff 按覆盖度
				// 抑制，这里补的是「这份清单完整吗」这个结论本身）。
				logArtifactDetect("快照覆盖不完整（old.Partial=%v new.Partial=%v，条目上限 %d）：本轮产出清单可能漏报，已发现变更 %d 条",
					diff.OldPartial, diff.NewPartial, snapshotMaxEntries, len(diff.Changes))
			}
		}
	}

	// 产出汇总（纯内存，见 agents/artifacts.go）：在任何结束原因下都携带——
	// 中断/失败前写入的文件是真实产出，不应因为 run 未正常结束而丢失。
	artifacts, artifactsTruncated := collector.collect()
	// 版本投影（§12.2 M7）：宿主钩子；nil = 空（字段可空是设计允许的）。
	var artifactVersions []events.ArtifactVersionRef
	if opts.ArtifactVersions != nil {
		artifactVersions = opts.ArtifactVersions()
	}
	ac.Handler(ac.ctx, &events.AgentEnd{
		Index:              int64(ac.Iteration),
		Content:            lastContent,
		Reasoning:          lastReasoning,
		ToolCalls:          allToolCalls,
		FinishReason:       endReason,
		Usage:              &usage,
		Error:              errMsg,
		ErrorKind:          errKind,
		Artifacts:          artifacts,
		ArtifactsTruncated: artifactsTruncated,
		ArtifactVersions:   artifactVersions,
		RunId:              ac.RunId,
		TaskId:             opts.TaskId, // 与 AgentStart 同源：前端终态收敛兜底锚点
		ParentRunId:        ac.ParentRunId,
		Depth:              ac.Depth,
		Model:              a.currentModel(),
		CancelReason:       cancelReason,
		CancelScope:        cancelScope,
		Timestamp:          time.Now(),
		DurationMS:         time.Since(startTime).Milliseconds(),
		EventType:          events.AgentEndType,
	})

	return ac
}

// buildSkillManifest 组装技能清单（渐进披露的发现阶段：仅元数据注入系统提示词）。
// caps = 本会话能力面（nil = 不过滤）：能力不足的技能**不进清单**，
// 否则模型会加载一段注定做不成的流程（见 skills/capability.go 的动机）。
func buildSkillManifest(reg *skills.Registry, caps *skills.Capabilities) string {
	list := reg.ListFor(caps)
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(prompt.SkillManifestHeader)
	for _, s := range list {
		fmt.Fprintf(&b, "- %s: %s\n", s.Name, s.Description)
	}
	return b.String()
}

// recordGoalAlignmentLLMRound 记录一次成功的 Agent LLM 决策轮。
// 计数单位是逻辑上的 LLMStart → LLMEnd；Provider 重试在 streamWithRetry
// 内部完成，只有最终成功返回才会调用本方法，因此不会重复计数。
// 达到阈值后计数饱和，提醒注入后不再递增，直到有进展的工具批清零
// （resetGoalAlignmentAfterSuccessfulWrite；判据见 progressToolResult）。
func (a *AgentLoop) recordGoalAlignmentLLMRound(ac *AgentContext) {
	threshold := a.currentGoalAlignmentReminderRounds()
	if threshold <= 0 || ac.goalAlignmentReminderInjected || ac.goalAlignmentRounds >= threshold {
		return
	}
	ac.goalAlignmentRounds++
}

// resetGoalAlignmentAfterSuccessfulWrite 在工具批结束后按 ToolCall ID 匹配结果，
// 判定本批是否取得**进展**；有进展则清零连续无进展轮数并重新开始计算。
// 失败调用、结果乱序或白名单外的工具都不清零。
//
// 函数名保留历史：判据原先**只认**成功的 write_file/edit_file，现已扩展为「有进展」的
// 工具白名单（见 progressToolResult）——名字里的 SuccessfulWrite 是旧判据的残留，
// 改名的收益小于让审阅者按旧名对照方案的成本，故留名不留语义。
//
// 为何放宽（**刻意的取舍**，勿轻易收回）：实践读数 322 次提醒影响 157/251 = 62% 的
// 会话、`round` 字段恒等于阈值（min=p50=p90=max），说明判据太窄 —— 提醒与真实漂移
// 无关，而提醒是**软干预**（一次性、ephemeral、不进历史），每次误报都要注入上下文并
// 打断读研究型会话。放宽必然降低「真漂移」的检出率（模型可以靠刷 todo、空跑 test 来
// 规避提醒）——这是**故意**的：当前误报的代价高于一次漏报。
// 阈值语义、提醒文案与 B4 收尾门控都不在本函数职责内，均未改动。
func (a *AgentLoop) resetGoalAlignmentAfterSuccessfulWrite(ac *AgentContext, calls []core.ToolCall, results []core.ToolResult) {
	byID := make(map[string]core.ToolResult, len(results))
	for _, r := range results {
		byID[r.Id] = r
	}
	for _, tc := range calls {
		r, ok := byID[tc.Id]
		if !ok || r.IsError {
			continue // 无结果（乱序/未回传）或失败调用：不算进展
		}
		if !progressToolResult(tc, r) {
			continue
		}
		ac.goalAlignmentRounds = 0
		ac.goalAlignmentReminderInjected = false
		return
	}
}

// progressToolResult 判定一次**成功**（!IsError）的工具调用是否算「进展」。
//
// 白名单与理由：
//   - write_file / edit_file：产物已落盘（现状判据，未变）；
//   - todo_add / todo_update：计划被显式推进（模型自己声明了进展）；
//   - agent_spawn：委派已启动（本身就是行动，不是空转）；
//   - agent_resume：把已结束的任务续起来 —— 同 agent_spawn，是行动而非空转；
//   - TaskOutput：拿到了子任务**终态**结论（只看进度不算——见 hasTerminalTaskStatus）；
//   - bash：验证动作（构建/测试类命令——见 isVerifyCommand）。
//
// 注：方案里还列了 todo_delete，但本仓 todo.Tools() 只定义 add/update（无删除工具），
// 登记一个不存在的名字属死代码，故不列入；将来真有该工具时漏列只会退化到「多提醒一次」。
//
// 白名单外的工具（read_file/grep/TaskList/...）一律不算进展 —— 只读研究型会话仍会被提醒，
// 这正是护栏要保留的行为（防止「纯读空转」被判为进展）。
func progressToolResult(tc core.ToolCall, r core.ToolResult) bool {
	switch tc.Name {
	case "write_file", "edit_file", "todo_add", "todo_update", "agent_spawn", "agent_resume":
		return true
	case "TaskOutput":
		return hasTerminalTaskStatus(r.Result)
	case "bash":
		// bash 的非零退出**不再**标 IsError（退出码是命令结果，见 ExecSink.ExitAsResult），
		// 但「验证命令失败」当然不算进展 —— outcome 是引擎归一化后的事实，比再解析
		// 输出文本可靠。没有 ExecStatus（旧事件/直调）时退回只看命令形态。
		if r.Exec != nil && r.Exec.Outcome == "command_failed" {
			return false
		}
		return isVerifyCommand(tc.Arguments)
	}
	return false
}

// terminalTaskStatusMarkers 子任务终态（subagent.TaskStatus）：跑完了才算「拿到结论」。
var terminalTaskStatusMarkers = []string{"completed", "failed", "interrupted", "abandoned"}

// hasTerminalTaskStatus 判定 TaskOutput 的结果文本是否带子任务**终态**结论。
// 结果形如 {"task_id":"task-1","status":"completed",...}（subagent/task_output.go 用
// json.Marshal 产出，紧凑无空格），故按结构化字段匹配而不是裸词匹配：
// 裸词会把 running 任务的 journal 正文里出现的 "completed" 也算成结论。
// running / interrupting（只看了一眼进度）不计进展。
func hasTerminalTaskStatus(result string) bool {
	for _, st := range terminalTaskStatusMarkers {
		if strings.Contains(result, `"status":"`+st+`"`) {
			return true
		}
	}
	return false
}

// verifyCommandMarkers bash「构建/测试类」判定的白名单（小写子串匹配）。
//
// **保守取舍（写在代码里，勿放宽成「任意 bash」）**：白名单外一律**不**计入进展
// ⇒ 行为退化到「现状」（可能多提醒一次），不会把 `ls`/`cat`/`git log` 这类浏览动作
// 当成验证而引入**新的**误报。判不出来就不算进展：新语言/新构建工具（如 bazel、mise run）
// 未被收录时会少清零一次，代价是软提醒，可接受；漏收录的补救成本远低于认错命令。
var verifyCommandMarkers = []string{
	"go build", "go test", "go vet",
	"npm test", "npm run build",
	"pytest", "cargo build", "cargo test",
	"make ", "tsc", "ruff", "eslint",
}

// isVerifyCommand 判定一次 bash 调用是否构建/测试类命令（= 验证动作 = 进展）。
// 参数解析失败（非法 JSON / 无 command 字段）返回 false：判不出来就不算进展。
func isVerifyCommand(arguments string) bool {
	var a struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal([]byte(arguments), &a); err != nil {
		return false
	}
	cmd := strings.ToLower(a.Command)
	if cmd == "" {
		return false
	}
	for _, m := range verifyCommandMarkers {
		if strings.Contains(cmd, m) {
			return true
		}
	}
	return false
}

// emitRunSilentEnd 发出「静默结束」事件（A1(b)；判据已按 C9 裁定放宽为「收尾轮无文本」，
// 裁定理由见 stop 检查点处注释）。本项是**可观测性**，不改任何模型可见行为、
// 不改 AgentEnd / IsError 语义。
//
// SawAssistantText 负责拆分两种形态：false = 全程一句话没说（A1 形态）；
// true = 中途说过话、收尾轮却没交付最终答复（C2 形态）。
//
// nil-safe：RunStream 已把 nil handler 包成空函数（独立用 SDK 的调用方不传 handler），
// 此处再防一手，避免有人绕过 RunStream 直接构造 AgentContext 时 panic。
func (a *AgentLoop) emitRunSilentEnd(ac *AgentContext, toolCalls int) {
	if ac.Handler == nil {
		return // 无消费者：静默跳过（与既有事件一致）
	}
	ac.emit(&events.RunSilentEnd{
		RunId:            ac.RunId,
		Rounds:           ac.Iteration, // 此处即最终轮号（自然结束，未被 MaxIterations 截断）
		ToolCalls:        toolCalls,
		HadToolCalls:     toolCalls > 0,
		SawAssistantText: ac.sawAssistantText, // true = 「说过话但最后没交付」（C2 形态）
		Timestamp:        time.Now(),
		EventType:        events.RunSilentEndType,
	})
}

// onTurn 触发每轮检查点回调。集中封装 nil 判断，避免运行循环遗漏回调。
func (a *AgentLoop) onTurn(ac *AgentContext, opts *RunOptions) {
	if opts != nil && opts.OnTurn != nil {
		opts.OnTurn(ac)
	}
}

// maxStopHookBlocks Stop hook（hooks 能力扩展）单次 Run 内"要求继续回合"的次数上限。
// 对标 Claude Code 的连续 block 上限（默认 8，超限强制结束回合）：注入型 hook 写错、
// 或 Stop-hook loop 类工具陷入自激时，这是最后一道护栏。
const maxStopHookBlocks = 8

// newRunID 生成一次运行唯一标识（8 字节随机 hex）。
func newRunID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// newResponseID 生成一个逻辑 LLM 轮次锚（与 run_id 区分前缀，便于日志/语音侧辨认）。
func newResponseID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("resp_%d", time.Now().UnixNano())
	}
	return "resp_" + hex.EncodeToString(b)
}

// composeSystemPrompt 组装分层 system 提示词（单条消息，拼接序固定）：
//
//	层1a 行为契约 cfg.BaseSystemPrompt（SDK 拥有，默认 DefaultSystemPrompt，字节最稳定）
//	层1b 产品层   cfg.SystemPrompt（输出规范/人格/环境，WithSystemPrompt 拼接）
//	层1c 环境层   cfg.WorkingDir（Current Workspace，WithWorkingDir 注入；动态 per-workspace）
//	层2 工作记忆  Agent.md 文件块（显式文件 + 递归发现；字节稳定于文件不变）
//	层3 动态层    技能清单（buildSkillManifest，进程内稳定）
//	层4 动态层    自定义 subagent 清单（buildSubagentManifest，进程内稳定）
//
// 稳定字节在前 = provider 前缀缓存命中最大化；任一层变化只影响其后的前缀。
// 每次运行重读 Agent.md（AgentLoop 不可变约束，不做本地缓存）；内容未变则拼接
// 结果逐字节相同，缓存命中不受重读影响。
func (a *AgentLoop) composeSystemPrompt() string {
	var b strings.Builder
	// 层1a：SDK 行为契约（恒非空，除非 WithBaseSystemPrompt("") 显式禁用）
	if a.cfg.BaseSystemPrompt != "" {
		b.WriteString(a.cfg.BaseSystemPrompt)
	}
	// 层1b：产品层
	if a.cfg.SystemPrompt != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(a.cfg.SystemPrompt)
	}
	// 层1c：Current Workspace（环境信息；向模型声明文件操作根目录）
	if a.cfg.WorkingDir != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString("## Current Workspace\n- " + a.cfg.WorkingDir)
	}
	// 工作记忆（**加载顺序即优先级**：越靠后越优先，冲突时后者更受重视）：
	//
	//	1. 用户级（~/.agents 单文件）—— 跨工作区的个人全局偏好，优先级最低
	//	2. 显式文件（AgentMDFiles，顺序即注入序，RelPath 显示为文件路径）
	//	3. 工作区递归发现（AgentMDDirs，根优先：根 → 子目录，深者更具体）
	//
	// 用户级刻意**在前**：个人偏好是"背景设定"，项目约定才是"当前任务规则"。
	//
	// 顺序即优先级（后者离指令更近、冲突时更晚的更受重视），刻意不做"工作区覆盖
	// 用户级"：用户级装个人偏好、工作区装项目约定，顶掉前者 = 静默丢用户配置。
	//
	// 代价（知情取舍）：前缀缓存的失效面 —— 改工作区任一 AGENTS.md 会连带作废
	// 其后所有层。放在最前是"最易变的内容在最稳定的前缀里"，对命中率最不友好。
	// 但反过来把用户级放最后会让"个人偏好"看起来比"项目约定"更权威，语义更糟；
	// 且个人文件通常数月不动，实际抖动源仍是工作区文件。故维持现状。
	var files []agentMDFile
	files = append(files, discoverUserAgentMD(a.cfg.UserAgentMDDir)...)
	for _, f := range a.cfg.AgentMDFiles {
		if content, err := os.ReadFile(f); err == nil {
			abs := f
			if a, err := filepath.Abs(f); err == nil {
				abs = a
			}
			files = append(files, agentMDFile{Name: filepath.Base(f), RelPath: f, Content: string(content), Abs: abs})
		}
	}
	for _, dir := range a.cfg.AgentMDDirs {
		files = append(files, discoverAgentMD(dir)...)
	}
	files = dedupeAgentMDByPath(files)
	if mem := composeWorkingMemory(files); mem != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(mem)
	}
	// Project Memory 索引（Step 3）。位置在工作记忆**之后**：官方要求"与 AGENTS.md
	// 同级或其后"，而工作记忆是模型的项目指令、索引是模型的**自己写下的**东西，
	// 后者放在指令之后，读序上更接近"指令 → 我记的东西"。
	// 空串 = 无记忆 / 开关关闭（关闭由宿主不填本字段表达，本层不做二次判定，
	// 免得"注入一段叫模型别用记忆"那种仍占 context 的半开半关）。
	if a.cfg.MemoryInjection != "" {
		if b.Len() > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(a.cfg.MemoryInjection)
	}
	// 技能清单（buildSkillManifest 自带 \n\n 前缀）
	if a.cfg.Skills != nil {
		b.WriteString(buildSkillManifest(a.cfg.Skills, a.cfg.SkillCaps))
	}
	// 自定义 subagent 清单（buildSubagentManifest 自带 \n\n 前缀；渐进披露）
	if a.cfg.Subagents != nil {
		b.WriteString(buildSubagentManifest(a.cfg.Subagents))
	}
	return b.String()
}

// firstUserInput 取最近一条 user 消息的文本，作为 AgentStart 的输入摘要。
// 取「最后一条」而非首条：input 含全量历史（Session 组装），首条 user 恒为
// 最早任务（多任务场景误导审计——trace 实证 2026-08-10）；尾部 user = 本次
// 输入（插话/子 agent/恢复场景语义均正确）。
func firstUserInput(messages []core.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		if m := messages[i]; m.Role == core.User && len(m.Content) > 0 {
			// 取第一个正文块（text）：跳过 mesh_from/command 等提示块——agent_start 的
			// content 摘要应反映用户实际说了什么，而非"[来自远程会话 node://...]"。
			for _, c := range m.Content {
				if c.Type == core.ContentTypeText {
					return c.Content
				}
			}
			return m.Content[0].Content
		}
	}
	return ""
}

// roundResult 一轮 LLM 调用的聚合结果（translate 填充；streamWithRetry 重试复用同一结构）。
type roundResult struct {
	toolCalls          []core.ToolCall
	finishReason       core.FinishReason
	content            string
	reasoning          string
	reasoningSignature string                // Anthropic thinking signature（多轮回传）
	blocks             []core.AssistantBlock // 原始响应块顺序（interleaved thinking 回传）
	// media 本轮产出的媒体块（本阶段只有图像）。**预览帧不进这里**——它们只走事件，
	// 永不进上下文（与 ToolOutput 同一条纪律）。终态才 append，顺序保真。
	media []core.Content
	// responseId 逻辑 LLM 轮次锚（每轮一个，跨 provider attempt 稳定）；requestId 是
	// 单次 attempt 的请求 id。P0：所有 llm_* 事件都带 response_id。
	responseId string
	// llmStarted/responseTerminal 响应终态不变量（03 §7.1）：LLMStart 发出后必须且只能
	// 有 LLMEnd / 最终 LLMError / LLMCancelled 之一。llmStarted 由 translate 置位；
	// 取消路径据此决定是否补发 LLMCancelled（避免给没有 start 的尝试发取消终态）。
	llmStarted       bool
	responseTerminal bool
	// contentSeq/reasoningSeq Response 内增量序号（1 起；跨 attempt 连续）。
	contentSeq   uint64
	reasoningSeq uint64
	// lastAttemptUsage 本次 attempt 失败时上游已产生的用量（PartialUsage）；取消时
	// 写入 LLMCancelled.Usage（LLMError 同时保留一份给旧消费者，新消费者只计一次）。
	lastAttemptUsage *core.Usage
	// requestId 本次尝试的请求 id（provider 的 LLMStart 带来；首事件前就失败时为空）。
	// 每个 attempt 重置一次：重试 = 新 request id，失败事件要归到**自己那次**。
	requestId string
	// llmStartAt / firstDeltaAt 本次尝试的「请求发出」与「第一个任意增量」时刻。
	// 两者之差 = 这次调用的 TTFT（含工具调用轮：它的首字是 tool_call 增量，没有正文
	// chunk 也没有 reasoning chunk）。每个 attempt 重置一次（见 streamOnce）。
	llmStartAt   time.Time
	firstDeltaAt time.Time
}

// mediaOutputRequest 本会话的媒体输出请求；模型未声明图像输出 → nil。
//
// PartialImages=2：让 Responses 回两帧预览（「预览 k/N」的真实数据源）。
// 它是 hosted tool 声明的一部分、属于 tools 缓存段 —— 会话级固定，不随轮次变。
func (a *AgentLoop) mediaOutputRequest() *provider.MediaOutputRequest {
	if !a.cfg.ImageOutput {
		return nil
	}
	return &provider.MediaOutputRequest{
		Modalities: []string{"text", "image"},
		Image:      &provider.ImageOutRequest{PartialImages: 2},
	}
}

// assistantBlocks 把一轮的文本 + 媒体变成内容块。
//
// 媒体块在这里**定型**（这是缓存不变量的落点）：
//   - Wire=ref：助手自己刚产出的图，不需要再看一遍像素；要重挂时由用户在尾部追加消息；
//   - Placeholder 由 media.RenderPlaceholder 生成（纯函数 + golden 测试），它进历史、
//     进压缩输入、进缓存前缀，所以必须逐字节稳定。
//
// 空文本 + 无媒体时仍回一条空 text 块 —— 保持旧行为（纯工具调用轮的 assistant 消息
// 本来就是这样；上游要求 content 或 tool_calls 至少一个）。
func assistantBlocks(round roundResult) []core.Content {
	if round.content == "" && len(round.media) == 0 {
		return []core.Content{{Type: core.ContentTypeText, Content: ""}}
	}
	out := make([]core.Content, 0, len(round.media)+1)
	if round.content != "" {
		out = append(out, core.Content{Type: core.ContentTypeText, Content: round.content})
	}
	out = append(out, round.media...)
	return out
}

// isContextOverflowError 识别上下文超限类错误（R2/C7）：优先用 provider 层的
// 错误分类（ContextExceededError / ClassifyError），未分类的裸错误再按上游常见
// 文案兜底匹配。误判代价可控：多做一次强制压缩后重试（每 Run 一次）。
func isContextOverflowError(err error) bool {
	if err == nil {
		return false
	}
	if provider.ClassifyError(err) == provider.ErrorKindContextExceeded {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, kw := range []string{
		"context length", "maximum context", "context window",
		"too many tokens", "input length", "token limit",
	} {
		if strings.Contains(msg, kw) {
			return true
		}
	}
	return false
}

// streamWithRetry 发起一轮 LLM 调用，失败时自动重试（最多 MaxRetries 次尝试）。
// 每次失败发 LLMError 事件（WillRetry 标记是否还有机会）。
//
// 重试纪律（2026-12 客户端类口径，取代早期的「11 次 + 首字降档 + 空等预算」）：
//   - 只有**还没产出任何语义增量**（content / reasoning / tool 参数）时才可能自动重试；
//     已经生成过内容还整轮重跑，会丢弃已生成内容、重发整份 prompt、UI 可能再流一遍；
//   - 「一个事件都没等到」（FirstChunkTimeoutError）最多试 **2 次**：第一次可能是网关
//     抖动，第二次还拿不到任何事件就说明这条路没在响应，再等只是让用户继续盯着；
//   - 其余可重试错误（transport / 429 / 5xx）走满 MaxRetries（bridge 装配为 3）。
func (a *AgentLoop) streamWithRetry(ac *AgentContext, r *roundResult) error {
	maxAttempts := a.cfg.MaxRetries
	if maxAttempts <= 0 {
		maxAttempts = 1
	}
	if r.responseId == "" {
		r.responseId = newResponseID() // 逻辑轮次锚：跨 attempt 稳定
	}
	for attempt := 1; ; attempt++ {
		// 中断守卫：abort 已请求则立即以 ctx 错误结束，不再发起/重试任何 LLM 调用。
		// 保证客户端中断（Abort）立即生效 —— 不依赖 provider 对取消的感知时机。
		// 若上一 attempt 已发过 LLMStart 但尚未终态（如退避等待中取消），补发 LLMCancelled。
		if ac.IsAborted() {
			a.emitLLMCancelledIfNeeded(ac, r, nil)
			return ac.ctx.Err()
		}
		r.requestId = "" // 新 attempt：上一次的 request id 不能串到这次的失败事件上
		r.lastAttemptUsage = nil
		receivedEnd, err := a.streamOnce(ac, r)
		// 校验契约：一轮调用必须收到 LLMEnd 事件，否则视为失败（防「假成功」）
		if err == nil && !receivedEnd {
			err = errors.New("provider stream ended without LLMEnd event")
		}
		// 上下文超限识别兜底：provider 层分类漏包（自定义 provider / 流中错误帧）时
		// 由本层补齐 —— 超限必须不重试（重试只会再发同一份超限上下文）且语义化为
		// ContextExceededError（前端据此输出"上下文为什么结束"的专门提示）。
		if err != nil {
			err = provider.DetectContextExceeded(err)
		}
		if err == nil {
			return nil
		}

		// 已经产出过任何语义增量（正文 / 思考 / 工具参数）→ 不自动重试。
		// 重试 = 丢掉这些内容、用同一份 prompt 再生成一遍；用户看到的是「输出到一半突然重来」。
		// 这类失败交给前端展示部分输出 + 「重试」按钮（用户自己决定）。
		// 取消（用户中断/会话关闭）不算「partial 抑制重试」：那是用户/系统的动作，
		// 文案走 llmErrorKind 的 aborted/canceled 分支，不能追加「宿主没重试」的说明。
		partial := !errors.Is(err, context.Canceled) && !r.firstDeltaAt.IsZero()
		willRetry := attempt < maxAttempts && retryable(err) && !partial && !ac.IsAborted()

		// 「一个事件都没等到」最多试 2 次（客户端类：连接/首事件失败重试一次就够）。
		// FirstChunkTimeout 与 StreamStall 都算（后者在首事件前由 streamOnce 统一归因成前者，
		// 这里两种都收，防止自定义 provider 直接返回 StreamStall 时绕开上限）。
		var fcErr *provider.FirstChunkTimeoutError
		var stErr *provider.StreamStallError
		if (errors.As(err, &fcErr) || errors.As(err, &stErr)) && attempt >= 2 {
			willRetry = false
		}

		// 上游重试提示（Retry-After / x-should-retry，2026-10）：服务器说了算 ——
		//   - `x-should-retry: false` → 不重试（别再撞）；
		//   - `Retry-After` 超过 MaxRetryAfter → 不重试（硬限流/配额，等下去不会好转）；
		//   - 否则等待时长取 max(本地退避, 服务器要求)，避免「退了但还在限流窗口内」。
		hint, hasHint := provider.RetryHintOf(err)
		if hasHint {
			if hint.ShouldRetry != nil && !*hint.ShouldRetry {
				willRetry = false
			}
			if hint.HasAfter && hint.After > MaxRetryAfter {
				willRetry = false
			}
		}
		// 退避等待时长（不重试则为 0）；事件先发，消费者立即看到错误与等待窗口
		delay := time.Duration(0)
		if willRetry {
			backoff := a.cfg.Backoff
			if backoff == nil {
				backoff = DefaultBackoff
			}
			delay = backoff(attempt, err)
			if hasHint && hint.HasAfter && hint.After > delay {
				delay = hint.After
			}
		}
		// 失败尝试的已产生用量（上游已计费，如 Anthropic message_start 就带 input）：
		// 计入运行结算 + 随事件上抛。契约：**每次尝试各自记账一次** —— 失败尝试走本事件，
		// 成功那次走 LLMEnd.Usage，两者相加 = 本轮真实花费（不重复计）。
		var partialUsage *core.Usage
		if u, ok := provider.PartialUsage(err); ok {
			ac.addUsage(u)
			partialUsage = &u
			r.lastAttemptUsage = &u
		}
		// 文案：partial 时把「为什么不自动重试」说清楚（否则用户只看到上游原文，
		// 以为宿主漏了重试）。这是宿主观察到的事实，不是对上游的归因。
		msg := err.Error()
		if partial {
			msg += "（重试会丢弃已生成内容，故未自动重试）"
		}
		cancelErr := errors.Is(err, context.Canceled) || ac.IsAborted()
		ac.emit(&events.LLMError{
			RunId:         ac.RunId,
			ResponseId:    r.responseId, // 逻辑轮次锚（跨 attempt 稳定）
			Model:         a.currentModel(),
			RequestId:     r.requestId, // 失败 attempt 的请求 id（空 = 首事件前就失败）
			Message:       msg,
			Attempt:       attempt,
			MaxAttempts:   maxAttempts, // 总次数上限：前端显示「第 N/M 次失败 → 重试第 N+1/M 次」
			WillRetry:     willRetry,
			RetryDelayMs:  delay.Milliseconds(),
			ErrorKind:     llmErrorKind(ac, err), // 取消来源等：前端据此输出专门提示
			PartialOutput: partial,
			Usage:         partialUsage,
			Timestamp:     time.Now(),
			EventType:     events.LLMErrorType,
		})
		if cancelErr {
			// 取消时 Response 终态是 LLMCancelled（LLMError 仅 attempt 级记录）。
			// 已产出内容/用量随 LLMCancelled 携带；未发过 LLMStart 时无 Response 终态可补。
			a.emitLLMCancelledIfNeeded(ac, r, partialUsage)
		}
		if !willRetry {
			r.responseTerminal = true
			return err
		}
		// ctx 感知的退避等待：等待中取消 = 本轮以 ctx 错误结束（与 provider 层语义一致）
		select {
		case <-time.After(delay):
		case <-ac.ctx.Done():
			a.emitLLMCancelledIfNeeded(ac, r, nil)
			return ac.ctx.Err()
		}
	}
}

// emitLLMCancelledIfNeeded 在取消路径补发 Response 级取消终态（03 §7.1）。
// 只有已发过 LLMStart 且尚未收到 Response 终态时才发；LLMError{aborted/canceled}
// 仍是 attempt 级记录。Content/Reasoning 取本轮流式累计的 partial 全文；usage 只传
// 本次取消 attempt 的 partial usage（前序失败 attempt 的用量已在各自 LLMError 记账，
// 不重复）。
func (a *AgentLoop) emitLLMCancelledIfNeeded(ac *AgentContext, r *roundResult, usage *core.Usage) {
	if r == nil || !r.llmStarted || r.responseTerminal {
		return
	}
	reason, _ := ac.CancelInfo()
	if reason == "" {
		reason = events.CancelReasonOther
	}
	var up *core.Usage
	if usage != nil {
		u := *usage
		up = &u
	}
	ac.emit(&events.LLMCancelled{
		RunId:      ac.RunId,
		RequestId:  r.requestId,
		ResponseId: r.responseId,
		Reason:     reason,
		Content:    r.content,
		Reasoning:  r.reasoning,
		Usage:      up,
		Timestamp:  time.Now(),
		EventType:  events.LLMCancelledType,
	})
	r.responseTerminal = true
}

// retryable 判断错误是否值得重试：用户取消与永久错误不重试。
func retryable(err error) bool {
	return !errors.Is(err, context.Canceled) && !provider.IsPermanent(err)
}

// llmErrorKind 分类本轮失败的错误标签；与 provider.ClassifyError 的唯一差别是
// **取消的来源**（2026-09-24）：
//
//   - provider.ErrorKindAborted —— 用户主动中断（点停止 / agent_interrupt 取消任务）。
//     Abort() 同时置 aborted 标志与 cancel()，而会话关闭（Session.Close → sessionCancel）
//     与后台任务超时只 cancel ctx、不置标志 —— 标志是两者的唯一区分点。
//   - provider.ErrorKindCanceled —— 系统侧取消：会话关闭、后台任务终止/超时等。用户没按停止，
//     也没有重试机会可言（ctx 已死，重试只会立刻再失败）。
//
// 两者的 err 都是 context.Canceled 且都不重试，但对用户的归因截然不同：共用 canceled 时
// UI 只能输出「重试已耗尽」（其实第 1 次就终止，一次都没重试），用户读到的却是「重试机制没了」。
func llmErrorKind(ac *AgentContext, err error) string {
	if errors.Is(err, context.Canceled) && ac.IsAborted() {
		return provider.ErrorKindAborted
	}
	return provider.ClassifyError(err)
}

// streamOnce 发起一轮模型调用，把 LLM 事件翻译为 Agent 事件，并聚合进 r。
// 返回值 receivedEnd 表示本轮是否收到过 LLMEndEvent。
// 超时策略（2026-12 客户端类口径，只有两段，勿再加层）：
//   - 空闲看门狗 StreamStallTimeout（默认 3min，本函数实现）：**请求发出即计时**，
//     任意两个 provider 事件之间静默超过预算 → 本次尝试终止；尚未收到任何事件时归因为
//     provider.FirstChunkTimeoutError，收到过事件则是 StreamStallError（两者都可重试）。
//   - LLMTimeout（Config）可选整轮挂死兜底：>0 时生效；bridge 生产装配传 0。
//   - FirstChunkTimeout 是**可选**的额外首事件闸（默认 0 = 关）：只有用户显式配置
//     settings agent.first_chunk_timeout 时才比 3min 空闲预算更早触发。
func (a *AgentLoop) streamOnce(ac *AgentContext, r *roundResult) (bool, error) {
	// P6-03：provider 并发信号量。**在空闲看门狗之前**排队 —— 等槽位的时间不是
	// 「上游无响应」，不该计入空闲预算（否则并发被限流时会成片误报超时）。
	if sem := a.cfg.ProviderSem; sem != nil {
		if err := sem.Acquire(ac.ctx); err != nil {
			return false, err
		}
		defer sem.Release()
	}
	streamCtx := ac.ctx
	streamCancel := func() {}
	if a.cfg.LLMTimeout > 0 {
		streamCtx, streamCancel = context.WithTimeout(ac.ctx, a.cfg.LLMTimeout)
	}
	defer streamCancel()

	// 可选的首事件闸（默认关，见 Config.FirstChunkTimeout）：到点 cancel 掉本次尝试
	// （cause 带上策略值，供翻译/文案使用）。计时器在首个 provider 事件到达时 Stop。
	streamCtx, cancelCause := context.WithCancelCause(streamCtx)
	defer cancelCause(context.Canceled) // 释放：cancel 函数必须被调用，避免 ctx 泄漏
	var firstChunkTimer *time.Timer
	if d := a.currentFirstChunkTimeout(); d > 0 {
		firstChunkTimer = time.AfterFunc(d, func() {
			cancelCause(provider.NewFirstChunkTimeoutError(d, nil))
		})
		defer firstChunkTimer.Stop()
	}
	// 空闲看门狗（2026-09-22 引入，2026-12 扩到覆盖「还没有第一个事件」）：**请求发出
	// 即开始计时**，此后每个 provider 事件重置；静默超过预算 → 以可重试的
	// provider.StreamStallError 终止本次尝试。这样默认配置下不存在「响应头到了但一个
	// 事件都不来，永远挂着」的窗口（首事件闸默认关，靠它兜底）。
	stall := newStreamStallWatch(a.cfg.StreamStallTimeout, cancelCause)
	defer stall.stop()
	// gotFirstEvent 与 receivedEnd 同一线程假设：本仓 provider 都在 Stream 内同步调用
	// handler（SDK Recv 循环），故无需加锁。
	gotFirstEvent := false
	// 首字耗时按**每次尝试**重算：重试 = 新的一次调用，上一次的首字不能串进来。
	r.llmStartAt, r.firstDeltaAt = time.Time{}, time.Time{}

	receivedEnd := false
	requestMessages := append([]core.Message(nil), ac.Messages...)
	// @引用展开（AgentHarness 层，2026-08）：用户消息原文里的 @./path 在请求前展开成
	// FilePath/Dir 文本块。展开后**同步写回 ac.Messages**（每条消息只展开一次，历史不
	// 重复展开 → 上下文不膨胀、refs_loaded 不重复）；user_inputs_consumed 事件已在展开
	// 前用原文发出（客户端回显原文），展开只影响 LLM 请求与后续恢复（历史不回显展开，
	// 用户已确认不做兼容）。
	// 只展开 [inputMark:]（本轮新增输入）；展开后 inputMark 前移到末尾。
	from := ac.inputMark
	if from < 0 {
		from = 0
	}
	if from < len(requestMessages) {
		expandUserRefsInMessages(ac, requestMessages[from:], a.cfg.WorkingDir, a.cfg.RefExtractor)
		// 展开结果只回写 [from:] 区间（避免整体替换导致后续 ephemeral append 污染
		// ac.Messages）；历史 [0:from] 保持原文/已展开内容不变。
		for i := from; i < len(requestMessages); i++ {
			ac.Messages[i] = requestMessages[i]
		}
		ac.inputMark = len(requestMessages) // 边界前移：本轮输入已展开
	}
	// 计数达到阈值后只注入一次；下一次有进展的工具批（写文件/todo/委派/验证命令）
	// 会在后续请求前把它重新打开。
	threshold := a.currentGoalAlignmentReminderRounds()
	if threshold > 0 && ac.goalAlignmentRounds >= threshold && !ac.goalAlignmentReminderInjected {
		requestMessages = append(requestMessages, core.Message{Role: core.User, Content: []core.Content{{Type: core.ContentTypeText, Content: prompt.GoalAlignmentReminder}}})
		ac.emit(&events.GoalAlignmentReminder{RunId: ac.RunId, Round: ac.goalAlignmentRounds, EventType: events.GoalAlignmentReminderType})
		ac.goalAlignmentReminderInjected = true
	}
	// 工具轮后空轮的续跑提醒（问题十三）：ephemeral user 消息，不落历史（同
	// GoalAlignmentReminder 模式），仅本次请求可见。
	if ac.postToolNudgePending {
		ac.postToolNudgePending = false
		requestMessages = append(requestMessages, core.Message{Role: core.User, Content: []core.Content{{Type: core.ContentTypeText, Content: prompt.PostToolContinueNudge}}})
	}
	ac.est.beginRequest(len(requestMessages)) // 压缩预估锚点：本次请求对应的消息数
	// 媒体 wire 形态展开（§5.4）：带 Ref 的块按出生时冻结的 Wire 展开成线上形态
	// （inline → 从媒体库读字节发出去；ref → 只发占位符）。无 Ref 的消息不复制。
	// 读不到字节 = media_missing 硬失败（永久，不重试）—— 不发一个「图不在」的请求。
	wireMessages, err := a.materializeMediaForRequest(requestMessages)
	if err != nil {
		return false, err
	}
	req := &provider.StreamRequest{
		Model:    a.currentModel(),
		Provider: a.cfg.ProviderName,
		Config: &provider.RequestConfig{
			Effort:          a.currentEffort(),
			ServiceTier:     a.currentServiceTier(),
			Temperature:     a.cfg.Temperature,
			TopP:            a.cfg.TopP,
			MaxTokens:       a.currentMaxTokens(),
			RetainReasoning: a.cfg.RetainReasoning,
		},
		SessionID: a.cfg.SessionID, // Responses prompt cache key + session affinity（空 = 不启用）
		Messages:  wireMessages,
		// 图像输出（本会话模型声明可生图时）：Responses 翻译成 tools:[{type:"image_generation"}]。
		// Output=nil 时请求字节与今天逐字节相同（golden 单测钉在 provider/responses）。
		Output: a.mediaOutputRequest(),
		// schema 装配带上 cwd 分区键：工具**执行**时按它取本调用方的 cwd。
		// 描述层不得输出 cwd（tools 是缓存第一段，动态 schema = 整段前缀失效）；
		// 当前目录由工具结果里的 cd 回执承载。
		Tools: a.frozenToolSchemas(streamCtx, ac),
	}

	err = a.cfg.Provider.Stream(streamCtx, req, func(e provider.StreamEvent) error {
		// 首字到达：解除看门狗（幂等，可重复 Stop）。此后本次尝试不再受首字预算约束 ——
		// 长 reasoning / 大文档生成跑到数分钟也不会被切（策略边界只到「首个事件」）。
		if !gotFirstEvent {
			gotFirstEvent = true
			if firstChunkTimer != nil {
				firstChunkTimer.Stop()
			}
		}
		// 首字时刻：第一个**任意增量**（正文 / 思考 / 工具调用参数）都算首字 —— 工具调用轮
		// 的首字就是它的 tool_call 增量，它没有正文 chunk 也没有 reasoning chunk。
		// LLMStart 不算：那是请求发出，不是第一个 token。首个事件若是 LLMEnd（非流式上游），
		// 首字与整段同时到达，按整段耗时记（这是真实的等待）。
		if r.firstDeltaAt.IsZero() {
			if _, isStart := e.(provider.LLMStartEvent); !isStart {
				r.firstDeltaAt = time.Now()
			}
		}
		// 中断守卫：abort 已请求 → 立即以 ctx 错误终止 provider 流，忽略其后缓冲内容。
		// 关键：go-openai 等 provider 的流式 reader 会 bufio 缓冲 SSE 行——ctx 取消只关闭
		// 连接，但已缓冲进内存的 reasoning/content 行仍会被 Recv 逐行吐出；若这里返回 nil，
		// 这些缓冲内容会继续 translate 成事件发给客户端（即「已中断后仍持续流式输出」）。
		// handler 返回错误时 provider 的 Stream 会立即 return，切断后续缓冲 chunk。
		if ac.IsAborted() {
			return ac.ctx.Err()
		}
		// 事件即活动：重置流内停滞看门狗（首个事件启动计时，其后每个事件重置）。
		stall.touch()
		a.translate(ac, e, &receivedEnd, r)
		return nil
	})
	// 停滞看门狗的取消在 provider 侧同样只表现为「context canceled」—— 按 cause 翻译成
	// 可重试的上游故障（理由同首字超时：绝不以 context.Canceled 上抛，会被 retryable()
	// 判成用户中断而不重试）。仅在流真以错误收场（err != nil）时替换：若本轮已收到
	// LLMEnd（err == nil），迟到的看门狗不得把一次成功的调用改判成失败。
	if err != nil {
		if stallErr, ok := context.Cause(streamCtx).(*provider.StreamStallError); ok {
			if !gotFirstEvent {
				// 一个事件都没到：沿用「首事件超时」的归因与文案（同一个病：上游静默），
				// 预算值如实是空闲预算（默认 3min）。
				ft := provider.NewFirstChunkTimeoutError(stallErr.Timeout, err)
				return receivedEnd, ft
			}
			stallErr.SetCause(err)
			return receivedEnd, stallErr
		}
	}
	// 首字超时翻译：看门狗已经把 ctx cancel 掉，provider 侧只会报「context canceled」——
	// 直接上抛会被 retryable() 判成用户中断（不重试），也会让用户看到无信息量的取消文案。
	// 因此以 cause 为准替换成可重试的上游侧错误。仅在「一个事件都没到」时才替换：
	// 已收到首字说明是流内其它失败（或正常结束），与首字预算无关。
	if !gotFirstEvent {
		if ft, ok := context.Cause(streamCtx).(*provider.FirstChunkTimeoutError); ok {
			ft.SetCause(err) // 底层错误进文案（诊断用；取消语义由 SetCause 剥离）
			return receivedEnd, ft
		}
	}
	return receivedEnd, err
}

// translate 把 provider 的 LLM 事件翻译为 agents 层 Agent 事件（聚合进 r）。
func (a *AgentLoop) translate(ac *AgentContext, e provider.StreamEvent, receivedEnd *bool, r *roundResult) {
	switch ev := e.(type) {
	case provider.LLMStartEvent:
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = time.Now() // provider 未设置时间戳时兜底
		}
		r.requestId = ev.RequestId // 失败事件据此归轮（见 roundResult.requestId）
		r.llmStartAt = ts          // 首字耗时的起点（与 firstDeltaAt 配对，见 LLMEnd.TTFTMs）
		r.llmStarted = true
		ac.emit(&events.LLMStart{
			RunId:      ac.RunId, // 事件自包含：多并发 agent 归属
			ResponseId: r.responseId,
			Model:      ev.Model,
			RequestId:  ev.RequestId,
			Timestamp:  ts,
			EventType:  events.LLMStartType,
		})
	case provider.LLMContentDeltaEvent:
		r.content += ev.Delta // 取消时作为 LLMCancelled.Content 的 partial 全文
		r.contentSeq++
		ac.emit(&events.ContentChunk{
			RunId:      ac.RunId,
			ResponseId: r.responseId,
			Sequence:   r.contentSeq,
			RequestId:  ev.RequestId,
			Index:      ev.Index,
			Content:    ev.Delta,
			EventType:  events.ContentChunkType,
			Timestamp:  time.Now(),
		})
	case provider.LLMReasoningDeltaEvent:
		r.reasoning += ev.Delta // 取消时作为 LLMCancelled.Reasoning 的 partial 全文
		r.reasoningSeq++
		ac.emit(&events.ReasoningChunk{
			RunId:      ac.RunId,
			ResponseId: r.responseId,
			Sequence:   r.reasoningSeq,
			RequestId:  ev.RequestId,
			Index:      ev.Index,
			Content:    ev.Delta,
			EventType:  events.ReasoningChunkType,
			Timestamp:  time.Now(),
		})
	case provider.LLMMediaStartEvent:
		ts := time.Now()
		ac.emit(&events.MediaStart{
			RunId: ac.RunId, RequestId: ev.RequestId, Part: ev.Part,
			Kind: ev.Kind, Mime: ev.Mime, Total: ev.Total, Origin: ev.Origin,
			Timestamp: ts, EventType: events.MediaStartType,
		})
	case provider.LLMMediaPreviewEvent:
		// 纯展示层：降采样后透传，不进 round.media（帧永不进上下文、永不落盘）。
		// 降采样失败（损坏帧）→ 发一个空帧（只更新计数），绝不把原始大图塞进事件。
		var dataURL string
		if len(ev.Data) > 0 {
			if small, mime, err := media.DownscaleJPEG(ev.Data, 0, 0); err == nil {
				dataURL = "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(small)
			}
		}
		ac.emit(&events.MediaPreview{
			RunId: ac.RunId, RequestId: ev.RequestId, Part: ev.Part,
			Index: ev.Index, Total: ev.Total, Data: dataURL, Last: ev.Last,
			Timestamp: time.Now(), EventType: events.MediaPreviewType,
		})
	case provider.LLMMediaEndEvent:
		// 终态：**原始字节**落盘（不重编码 —— sha 是内容身份），再进上下文。
		// 助手产出的媒体一律 Wire=ref（见 assistantBlocks 的注释）。
		var refPtr *core.MediaRef
		status, errMsg, code := ev.Status, ev.Error, ev.Code
		if status == "completed" {
			switch {
			case len(ev.Data) == 0:
				status, code, errMsg = "failed", "media_unsupported", "upstream returned no image bytes"
			case a.cfg.MediaStore == nil:
				// 没接媒体库：如实报错。静默丢图 = 用户看到「生成成功」但什么都没有。
				status, code, errMsg = "failed", "media_unsupported", "media store not configured"
			default:
				alt := strings.TrimSpace(ev.Origin.Prompt)
				if alt == "" {
					alt = "generated image"
				}
				ref, err := a.cfg.MediaStore.Put(ac.ctx, ev.Data, ev.Mime, alt, &ev.Origin)
				if err != nil {
					status, code, errMsg = "failed", mediaErrCode(err), err.Error()
				} else {
					ref.Width, ref.Height = ev.Width, ev.Height
					refPtr = &ref
					r.media = append(r.media, core.Content{
						Type:        ref.Kind,
						Ref:         refPtr,
						MimeType:    ref.Mime,
						Placeholder: media.RenderPlaceholder(ref),
						Wire:        core.WireRef,
					})
				}
			}
		}
		ac.emit(&events.MediaEnd{
			RunId: ac.RunId, RequestId: ev.RequestId, Part: ev.Part,
			Media: refPtr, Status: status, Error: errMsg, ErrorCode: code,
			Timestamp: time.Now(), EventType: events.MediaEndType,
		})
	case provider.LLMToolCallStartEvent, provider.LLMToolCallDeltaEvent:
		// 工具调用增量不逐条透传，由 LLMEnd 聚合后统一触发工具执行
	case provider.LLMEndEvent:
		*receivedEnd = true
		r.responseTerminal = true
		r.toolCalls = ev.ToolCalls
		fr := ev.FinishReason
		if fr == "" {
			fr = core.FinishReasonStop // provider 未报告结束原因时按 stop 处理（防假成功边缘）
		}
		r.finishReason = fr
		r.content = ev.Content
		r.reasoning = ev.Reasoning
		r.reasoningSignature = ev.ReasoningSignature // Anthropic thinking signature（多轮回传）
		r.blocks = ev.AssistantBlocks                // 原始块顺序（thinking/text/tool_use）
		ac.addUsage(ev.Usage)
		ac.est.calibrate(&ev.Usage, ac.Messages) // 自适应校准字符→token 系数（压缩预估随运行收敛更准）
		if ev.Usage.Input > 0 {
			ac.est.observe(ev.Usage.Input) // 真实 input：下一轮压缩触发依据
		}
		usage := ev.Usage
		ts := ev.Timestamp
		if ts.IsZero() {
			ts = time.Now() // provider 未设置时间戳时兜底
		}
		// 零值用量不伪造（问题九）：上游未回 usage 时序列化为 null 而非 {"Input":0,…}，
		// 客户端据此保留上一轮上下文占用而非清零；聚合侧 addUsage(零值) 无副作用。
		var usagePtr *core.Usage
		if usage.Input > 0 || usage.Output > 0 || usage.Reasoning > 0 {
			u := usage
			usagePtr = &u
		}
		ac.emit(&events.LLMEnd{
			RunId:        ac.RunId, // 事件自包含：用量按 run 归集
			ResponseId:   r.responseId,
			Content:      ev.Content,
			Reasoning:    ev.Reasoning,
			ToolCalls:    ev.ToolCalls,
			FinishReason: ev.FinishReason,
			Usage:        usagePtr,
			TTFTMs:       roundTTFTMs(r),
			Model:        ev.Model,
			RequestId:    ev.RequestId,
			Timestamp:    ts,
			EventType:    events.LLMEndType,
		})
	}
}

// roundTTFTMs 本次尝试的首字耗时（LLMStart → 第一个任意增量）。
// 缺任一端（没有 LLMStart / 一个增量都没到 —— 首字超时、被中断）→ 0（缺省，不编）。
func roundTTFTMs(r *roundResult) int64 {
	if r.llmStartAt.IsZero() || r.firstDeltaAt.IsZero() {
		return 0
	}
	d := r.firstDeltaAt.Sub(r.llmStartAt)
	if d <= 0 {
		return 0
	}
	return d.Milliseconds()
}

// hasUserBody 命令之后（原始批次的切片）是否还有需要模型继续处理的内容。
// 用于区分「纯 /compact」与「compact + 正文」：前者压缩完就停，后者要继续回答。
//
// 不是所有非 text 块都是正文，也不是所有非 text 块都不是正文：
//   - 算正文：text（去空白非空）、image（有 URL/data URL —— image-only 也要继续本轮）、
//     task_result（后台任务结果必须继续被处理：core/message.go 约定 provider 按文本
//     送出、「模型看到 Markdown 结果续跑」，Stop 会把这次回推整个吞掉）；
//   - 不算正文：空块、纯命令/技能/摘要块（command / skill / summary）、纯注入提示
//     （hub_task / hub_group_wake / mesh_from）—— 这些是引擎替用户补的上下文，
//     不是这一批要回答的东西。按「非 text 即正文」判会让「/compact + 群唤醒」
//     压缩完白跑一轮模型（还可能凭空回答用户没说过的任务）。
//
// 与 session.collectUserContents 的口径不同：那个判「有没有用户输入」（标题/UI 用，
// task_result 不算输入），这里判「有没有活要干」（task_result 有活要干）。
// 用白名单而非黑名单：将来新增的块类型默认不算正文 —— 宁可少跑一轮
// （用户再发一句即可），也不能替用户凭空开一轮模型调用。
func hasUserBody(msgs []core.Message) bool {
	for _, m := range msgs {
		// 命令消息恒为 Role=System（core.NewCommandMessage），Role 判据已能挡住；
		// 再查一次是纵深防御（防将来出现 user 角色的命令消息），且 IsCommandMessage
		// 只查首块 —— 块级排除由下面的白名单负责，不在这里扩大语义。
		if m.Role != core.User || m.IsCommandMessage() {
			continue
		}
		for _, c := range m.Content {
			switch c.Type {
			case core.ContentTypeText:
				if strings.TrimSpace(c.Content) != "" {
					return true
				}
			case core.ContentTypeTaskResult:
				// 不是用户说的话，但有活要干：任务结果必须继续被处理（见上）。
				if strings.TrimSpace(c.Content) != "" {
					return true
				}
			case core.ContentTypeImage:
				// image-only（无 text 正文）也是用户输入：截图/图片提问必须继续本轮。
				if strings.TrimSpace(c.Content) != "" {
					return true
				}
			}
		}
	}
	return false
}

// maybeCompact 每轮 LLM 调用前按预估 token 触发压缩（LLMStart 前检查点）。
// 压缩结果替换上下文；压缩调用的用量计入运行结算（Usage/Cost），失败降级为不压缩。
// forced = 强制压缩（命令框架：compact 命令），跳过 ShouldCompact 预估直接压缩；
// 空历史语义复用（无可压缩 → CompressEnd 带说明，不报错、不中断运行）。
// 压缩成功后：todo 默认只裁掉已完成条目（PruneDone；未完成项是压缩后的推进锚点，
// WithTodoResetOnCompact=true 时恢复旧语义：整份快照注入 + Clear + CompactTodoReminder）
// + 注入统一交接提醒（CompactHandoffReminder，含文件账本/任务状态/裁剪后的 todo 段）。
func (a *AgentLoop) maybeCompact(ac *AgentContext, opts *RunOptions, forced bool) {
	if a.cfg.Compressor == nil {
		return
	}
	// R3/C3.2 失败退避：上次自动压缩失败后的窗口期内不再自动压缩（forced 手动
	// 压缩不受限）——防"失败 → 上下文继续涨 → 立刻重试"的失控循环。
	if !forced && a.cfg.CompactBackoff > 0 && !ac.compactBackoffUntil.IsZero() && time.Now().Before(ac.compactBackoffUntil) {
		return
	}

	// PreCompact 注入（E）：压缩前保留关键上下文 —— 注入串作为 assistant 消息
	// 插在最后一段连续 user 块之前（进压缩输入、出压缩输出，见 injectPreCompactContext）；
	// panic 兜底按空串处理（无注入）。压缩失败降级时注入串随压缩一起丢弃（无副作用）。
	messages := ac.Messages
	if opts != nil && opts.PreCompact != nil {
		inject, panicked := callPreCompact(opts.PreCompact, ac.ctx)
		if panicked {
			toolHookWarning(ac, "PreCompact", "hook panicked, treated as empty")
		}
		if inject != "" {
			messages = injectPreCompactContext(messages, inject)
		}
	}
	// 引擎侧文件账本（S1-B）注入压缩输入（与 PreCompact 同位置）：摘要 LLM 可见
	// [FileLedger] 权威清单（SummaryPrompt 条款要求照抄），File Context 不再依赖
	// 模型从工具参数里自行提取。注入串进压缩输入、出压缩输出（输出侧由
	// CompactHandoffReminder 携带同一清单）。
	if ac.fileLedger != nil {
		if ledger := ac.fileLedger.render(); ledger != "" {
			messages = injectPreCompactContext(messages, ledger)
		}
	}
	// @引用展开（AgentHarness 层）：压缩输入必须与 LLM 请求同口径——压缩器看到
	// 的是展开后上下文（FilePath/Dir 块），摘要才不丢被引用文件语义；否则压缩后
	// 模型上下文丢失引用内容（与 streamOnce 请求展开同函数，幂等）。
	// 只展开 [inputMark:]（本轮新增），历史引用不重复展开（与 streamOnce 对齐）；
	// 此处不发 refs_loaded 事件（压缩路径非用户可见的请求展开，避免重复通知）。
	if len(messages) > 0 {
		expanded := append([]core.Message(nil), messages...)
		from := ac.inputMark
		if from < 0 {
			from = 0
		}
		if from < len(expanded) {
			expandUserRefsInMessagesEmit(ac, expanded[from:], a.cfg.WorkingDir, a.cfg.RefExtractor, false)
		}
		messages = expanded
	}
	// 压缩元数据三块双侧注入·输入侧（L3/§10.6/§7B B3）：[FileLedger] 之后依次
	// 注入 [TodoSnapshot]（SummaryPromptV2 Task List 节的逐字照抄源）与 [TaskStates]
	// （Background Tasks 权威源，同时是 B3 动态护栏的触发条件）。TodoResetOnCompact=true
	// 的兼容路径不注入 [TodoSnapshot]——快照由 CompactTodoReminder 携带，防双份；
	// [TaskStates] 不受该开关影响。空块省略（无 todo / 无任务 = 不注入）。
	if !a.cfg.TodoResetOnCompact && ac.Todo != nil && len(ac.Todo.Items()) > 0 {
		messages = injectPreCompactContext(messages,
			"[TodoSnapshot] (authoritative session task list)\n"+ac.Todo.List())
	}
	if opts != nil && opts.TaskState != nil {
		if snap := opts.TaskState(); snap != "" {
			messages = injectPreCompactContext(messages, snap)
		}
	}

	estimated := ac.est.estimate(messages)
	if a.cfg.CompressMargin > 0 {
		// 安全余量：宁早勿晚，防预估低估导致超窗
		estimated = int64(float64(estimated) * (1 + a.cfg.CompressMargin))
	}
	stats := CompressStats{
		EstimatedTokens: estimated,
		Budget:          int64(float64(a.currentContextWindow()) * a.currentCompressThreshold()),
	}
	if !forced && !a.cfg.Compressor.ShouldCompact(ac.ctx, stats) {
		return
	}

	// before 用原上下文长度（不含注入串——注入串不持久化，事件语义对齐压缩产物）
	before := len(ac.Messages)
	// 压缩前的上下文 token 估算：与 CompressEnd.CtxTokens 同一口径（请求组装口径），
	// 两者成对才构成"压缩把上下文从多少压到多少"。必须在 Compact 替换消息**之前**取。
	beforeTokens := a.RequestTokens(ac.ctx, ac.Messages, ac.Mode)
	reason := "automatic"
	if forced {
		reason = "manual"
	}
	ac.emit(&events.CompressStart{Before: before, Reason: reason, RunId: ac.RunId, Timestamp: time.Now(), EventType: events.CompressStartType})
	result, err := a.cfg.Compressor.Compact(ac.ctx, messages)
	if err != nil {
		// 失败退避（R3/C3.2）：记录退避截止，窗口内不再自动重试
		if a.cfg.CompactBackoff > 0 {
			ac.compactBackoffUntil = time.Now().Add(a.cfg.CompactBackoff)
		}
		// 失败压缩的**已产生用量**也要进账（2026-09-23 决策「失败尝试也要记账」）：
		// 压缩输入是整段上下文，失败一次可能白烧大量 input token —— 事件带 Usage，
		// 会话成本（reducer）与 metrics 都不丢；SDK 侧同步累计（与成功路径同口径）。
		var failUsage *core.Usage
		if !result.FailedUsage.IsZero() {
			ac.addUsage(result.FailedUsage)
			u := result.FailedUsage
			failUsage = &u
		}
		// 失败降级：保持原上下文（绝不丢消息），错误经事件暴露，下轮再试
		ac.emit(&events.CompressEnd{
			Before: before,
			After:  before,
			Reason: reason,
			RunId:  ac.RunId,
			// 未变上下文大小（请求组装口径：含工具/MCP schema 与系统提示词，
			// 与 ctx 分区面板同源 —— 只算消息会漏掉几千 token 的前缀）
			CtxTokens: a.RequestTokens(ac.ctx, ac.Messages, ac.Mode),
			// 失败降级：上下文未变，前后相同（前端据此不画配比条）
			CtxTokensBefore: beforeTokens,
			Usage:           failUsage,
			Error:           err.Error(),
			Todos:           ac.todoSnapshot(),
			Timestamp:       time.Now(),
			EventType:       events.CompressEndType,
		})
		return
	}
	// 压缩产物也要满足工具批次不变量：近窗（KeepRecentMessages）可能把压缩输入里
	// 注入的元数据 assistant 消息连同被顶开的工具批一起留下来（2026-11-04 实证：
	// assistant → tool → tool → assistant([TodoSnapshot]) → tool）。请求层的
	// NormalizeToolBatches 是最后一道闸，但落盘的上下文（record / UI / 下一轮组装）
	// 也必须是合法的，否则每次请求都靠翻译层救火、UI 还会显示悬空回执。
	ac.Messages = core.NormalizeToolBatches(result.Messages)
	ac.inputMark = len(ac.Messages) // 压缩替换 Messages：@展开边界重置（摘要无待展开原文）
	// 压缩边界裁剪已完成待办（2026-11）：todo 是会话级独立状态、压缩不清空它（S1-F），
	// 但 done 条目压缩后没有信息量——它们已被摘要覆盖，留在清单里只会随会话线性上涨
	// （实测长会话 60+ 条，UI 面板与 [TodoSnapshot] 都从"当前计划"变成"档案"）。
	// 未完成条目一律保留；依赖已完成条目的 blocked_by 由 PruneDone 摘掉。
	// 必须在 renderCompactHandoff 之前：交接提醒里的 [TodoSnapshot] 要反映裁剪后的清单，
	// CompressEnd.Todos 也据此刷新宿主面板（checkpoint 同一快照落盘）。
	if ac.Todo != nil && !a.cfg.TodoResetOnCompact {
		ac.Todo.PruneDone()
	}
	// 压缩后统一交接提醒（S1-B/S1-E，替代单句 CompactContinueReminder 的注入定位）：
	// 模型看到 [system, 摘要, TaskAnchorReminder?, 近窗?, 最新输入]，提醒它从摘要继续、
	// 不重启重做；原始任务目标以 TaskAnchorReminder 为权威；文件账本/在途任务状态/
	// todo 快照附在段尾（任一为空则省略）。H2：兼容单 system 网关时可配 user 角色。
	handoff := core.NewSystemMessage(a.renderCompactHandoff(ac, opts))
	if a.cfg.HandoffReminderAsUser {
		handoff = core.NewUserMessage(core.Content{Type: "text", Content: a.renderCompactHandoff(ac, opts)})
	}
	ac.Messages = append(ac.Messages, handoff)
	// 会话 todo 的默认语义已在上面执行：只裁掉已完成条目（PruneDone），未完成项跨压缩
	// 保留——todo 是会话级独立状态（Session.State.Todo 持久化、UI 面板数据源），
	// 压缩没有清空它的技术必要性。向后兼容：WithTodoResetOnCompact(true) 恢复旧语义
	//（整份快照注入 + Clear + CompactTodoReminder，模型用 todo_add/todo_update 重建）。
	if ac.Todo != nil && a.cfg.TodoResetOnCompact {
		if items := ac.Todo.Items(); len(items) > 0 {
			snapshot := ac.Todo.List()
			ac.Todo.Clear()
			ac.Messages = append(ac.Messages, core.NewSystemMessage(fmt.Sprintf(prompt.CompactTodoReminder, snapshot)))
		}
	}
	// 压缩成本计入运行结算（用户规格：压缩计入成本）
	ac.addUsage(result.Usage)
	// 失败重试的已产生用量同样进账（上游已计费）—— 但**不进锚点**（est.observe 只用
	// 成功那次的 Input，混入失败尝试会让压缩后上下文锚点虚高、触发错乱）。
	if !result.FailedUsage.IsZero() {
		ac.addUsage(result.FailedUsage)
	}
	// 压缩后上下文的基础 = 压缩调用输入（后续预估延续精确值）
	ac.est.observe(result.Usage.Input) // 压缩后锚点重置为压缩调用真实输入
	// 事件口径：本次压缩**总花费**（成功那次 + 失败重试的已产生用量）—— 展示与 metrics
	// 都按这个数看；单轮口径（哪次有价）在 metrics 行里逐条可查。
	evUsage := result.Usage
	if !result.FailedUsage.IsZero() {
		evUsage = evUsage.Add(result.FailedUsage)
	}
	ac.emit(&events.CompressEnd{
		Before: before,
		After:  len(ac.Messages),
		Reason: reason,
		RunId:  ac.RunId,
		// 压后有效上下文大小（前端 ctx 环数据源；请求组装口径，含前缀 —— 见 RequestTokens）
		CtxTokens:       a.RequestTokens(ac.ctx, ac.Messages, ac.Mode),
		CtxTokensBefore: beforeTokens,
		Model:           result.Model,
		Summary:         result.Summary,
		Usage:           &evUsage,
		Warnings:        result.Warnings,
		Analysis:        result.Analysis, // O1/G7：压缩器决策过程留档（仅观测）
		Todos:           ac.todoSnapshot(),
		Timestamp:       time.Now(),
		EventType:       events.CompressEndType,
	})
	// PostCompact（v3）：压缩成功后的观测点。输出忽略；panic 不拖垮运行。
	if opts != nil && opts.PostCompact != nil {
		trigger := "auto"
		if forced {
			trigger = "manual"
		}
		if panicked := callPostCompact(opts.PostCompact, ac.ctx, events.PostCompactContext{
			RunId: ac.RunId, Trigger: trigger, CompactSummary: result.Summary,
		}); panicked {
			toolHookWarning(ac, "PostCompact", "hook panicked, ignored")
		}
	}
}

// estimator 压缩触发的 token 预估状态（值对象，AgentContext.est 持有）：
// 上轮请求的精确 Input 锚点 + 字符→token 自适应系数 —— 结合 Usage 精确值与
// 用户输入的实际字符密度，预估随运行收敛更准。
type estimator struct {
	ratio           float64 // 字符→token 系数（先验 4.0；保留仅作观测，无读者）
	lastInputTokens int64   // 上轮请求的精确 Input token（压缩触发唯一依据）
	requestMsgCount int     // 本次请求的消息数（校准分母与锚点对应）
}

// beginRequest 记录本次请求的消息数（streamOnce 发起时调用）。
func (e *estimator) beginRequest(msgCount int) { e.requestMsgCount = msgCount }

// observe 记录上轮请求的精确 Input（LLMEnd 后调用）——压缩触发的真实 usage 锚点。
func (e *estimator) observe(input int64) {
	e.lastInputTokens = input
}

// calibrate 自适应校准字符→token 系数（指数平滑，抑制单轮噪声）。
// 注意：2026-08-30 起 estimate 改用「真实 usage + 固定 /4」策略，ratio 不再参与
// 压缩预估（实测自适应在中文/代码场景偏低导致高估提前压缩）。calibrate 保留
// 仅作观测（ratio 字段暂无人读），后续可整体清理。
// 观察值 = 本轮请求消息的字符数 / 实际 Input token。异常值钳制（字符/token 合理区间
// [0.5, 16]，防超短请求或畸形 usage 带偏）；首轮向 4.0 先验平滑（单轮小样本直接采用会带偏）。
func (e *estimator) calibrate(usage *core.Usage, msgs []core.Message) {
	if usage == nil || usage.Input <= 0 || e.requestMsgCount <= 0 {
		return
	}
	n := e.requestMsgCount
	if n > len(msgs) {
		n = len(msgs)
	}
	chars := int64(0)
	for i := 0; i < n; i++ {
		chars += messageChars(msgs[i])
	}
	if chars <= 0 {
		return
	}
	observed := float64(chars) / float64(usage.Input)
	if observed < 0.5 || observed > 16 {
		return
	}
	if e.ratio <= 0 {
		e.ratio = 4.0
	}
	e.ratio = 0.7*e.ratio + 0.3*observed
}

// estimate 返回当前上下文 token：**完全以上轮请求的真实 Input（usage 精确值）为准**，
// 不叠加任何新增消息估算——压缩触发只信真实 usage，杜绝预估误差。
// 首轮（尚无真实 usage 锚点）冷启动用全量字符/4 估算兜底（此时尚未有任何精确值，
// 只能估算；一旦上轮 LLM 调用返回，后续全部走真实值）。
func (e *estimator) estimate(msgs []core.Message) int64 {
	if e.lastInputTokens > 0 {
		return e.lastInputTokens
	}
	return int64(float64(messagesChars(msgs)) / 4)
}

// estimateMessagesTokens 消息集估算（字符/4 近似 token，固定系数 —— 用于
// LatestUserMaxTokens 等独立阈值判断，不参与压缩预估的自适应）。
func estimateMessagesTokens(msgs []core.Message) int64 {
	return int64(float64(messagesChars(msgs)) / 4)
}

// 图片视觉 Token 估算：DeepSeek vision 模型按图像分块计费，不能把 data URL/Base64
// 字符长度当作文本。单图使用保守的 1600 visual tokens，参与上下文压缩预估。
const estimatedImageTokens = int64(1600)

func messageChars(m core.Message) int64 {
	var chars int64
	for _, c := range m.Content {
		if c.Type == core.ContentTypeImage {
			chars += estimatedImageTokens * 4 // 与字符/token 估算口径保持一致
			continue
		}
		chars += int64(len(c.Content))
	}
	chars += int64(len(m.Reasoning))
	for _, tc := range m.ToolCalls {
		chars += int64(len(tc.Name) + len(tc.Arguments))
	}
	return chars
}

// messagesChars 消息集字符数合计。
func messagesChars(msgs []core.Message) int64 {
	var n int64
	for _, m := range msgs {
		n += messageChars(m)
	}
	return n
}

// toolCallKey 工具调用去重键：sha256(工具名 \0 参数) 的 hex。
// 同一 (name,args) 在**不同轮**里产生同一个键——正是「同一调用重复失败」的判定对象
// （C5 用；键本身不落盘、不进事件，只在 Run 生命周期内使用）。
func toolCallKey(name, args string) string {
	sum := sha256.Sum256([]byte(name + "\x00" + args))
	return hex.EncodeToString(sum[:])
}

// runTools 按 CanParallel 分组执行工具调用；引擎缺失或没有可执行工具时返回 nil（调用方终止本轮）。
//
// 执行链（含 E hooks）：分桶（seq/par/blocked）→ 模式过滤 AllowTool → PreToolUse
// （可 Block / 改写参数）→ WithToolContext → 引擎执行（内部审批：看到改写后参数）→
// PostToolBatch（批后策略性终止）。hooks 顺序 = 调用顺序（确定性）。
func (a *AgentLoop) runTools(ac *AgentContext, opts *RunOptions, calls []core.ToolCall) ([]core.ToolResult, error) {
	if a.cfg.ToolEngine == nil {
		return nil, nil
	}

	// C5：工具轮序号推进（本函数一次调用 = 一轮工具轮）。去重判定与失败记账都以它
	// 为「紧邻上一轮工具轮」的判据（ac.toolRound-1）；引擎缺失/无可执行工具时上面
	// 已提前返回，不推进——没执行过工具就不是工具轮。
	ac.toolRound++

	// 并发上限单一配置源（V2 P2-RUNTIME-04）：WithMaxParallelTools 是 AgentLoop 的
	// 对外配置，但实际并发由引擎内部 maxParallel 控制——首次执行时把配置同步给引擎
	//（引擎实现 SetMaxParallel 接口才生效；mock 引擎无此方法则保持自身默认）。
	a.maxParallelOnce.Do(func() {
		if e, ok := a.cfg.ToolEngine.(interface{ SetMaxParallel(int) }); ok {
			e.SetMaxParallel(a.cfg.MaxParallelTools)
		}
	})

	type blockedCall struct {
		call   core.ToolCall
		reason string
	}
	var seq, par []core.ToolCall
	var blockedCalls []blockedCall       // 模式/hook 拒绝（IsError 回传，不走审批）
	var blockedResults []core.ToolResult // 拒绝结果（调用方按 Id 回写，顺序无关）
	// PreToolUse additionalContext（v2）：按 callID 暂存，执行后追加到该调用结果；
	// 阻断时并入拒绝原因。模型下一轮能看到，与 Claude 语义对齐。
	preContext := map[string]string{}
	// 只读声明表（工具名 → 是否自报只读）：C5 失败账本的清理判据用它
	// （见 recordToolOutcomes/mayChangeState）。与模式过滤同源（isReadOnly）：
	// 工具自报只读是唯一可信来源，未声明 = 非只读 = 可能改工作区。
	readOnlyByName := make(map[string]bool, len(calls))
	for _, c := range calls {
		// C5 去重守卫（换键后的拦截条件）：键仍是 (工具名, 参数) 的 sha256，但命中要求
		// **该键在紧邻的上一轮工具轮里也失败过**且其间无状态变更（清理规则保证后者）。
		// 刻意收窄：本 Run 内更早的失败不拦（`go build`/`go test` 的合法重跑），
		// RetryWithSameArguments=true 的信封永不拦（既有语义），同轮内重复不拦。
		key := toolCallKey(c.Name, c.Arguments)
		if prev, ok := ac.failures.blockedIn(key, ac.toolRound); ok {
			blockedResults = append(blockedResults, prev.blockedResult(c.Id))
			continue
		}
		t, err := a.cfg.ToolEngine.GetTool(ac.ctx, c.Name)
		if err != nil {
			// 未注册的工具：交给引擎标 IsError 结果
			// 破坏 assistant+tool_calls 配对（DeepSeek 等要求完整回传，否则 400）
			seq = append(seq, c)
			continue
		}
		readOnlyByName[c.Name] = isReadOnly(t)
		if ac.Mode != nil && ac.Mode.AllowTool != nil && !ac.Mode.AllowTool(t) {
			// 模式防御与 schema 过滤同源（同一份 AllowTool）：plan 模式语义是
			// 禁止而非待审，直接拒绝结果回传，模型可见后自行调整。
			// 模式过滤在 hook 之前（hook 不得放宽模式硬约束——allow 不绕过 Block）
			reason := "blocked: tool is not available in the current mode"
			if ac.Mode.BlockReason != nil {
				if custom := strings.TrimSpace(ac.Mode.BlockReason(t)); custom != "" {
					reason = custom // 产品层说清原因（如群 readonly），模型据此改路
				}
			}
			blockedCalls = append(blockedCalls, blockedCall{c, reason})
			continue
		}

		// PreToolUse（E）：模式过滤后、执行前（审批在引擎内 preApprove，看到改写后
		// 参数——安全语义正确）。Block → 并入拒绝桶（与模式 block 同构：IsError 回传）；
		// UpdatedArguments → 改写执行参数（历史 ToolCall 保留原参，审计经
		// ToolResponse.Arguments 查实际执行）；非法 JSON → 回退原参 + 警告事件；
		// 回调 panic → 按 allow 处理 + 警告事件（不 kill 运行）。
		if opts != nil && opts.PreToolUse != nil {
			res, panicked := callPreToolUse(opts.PreToolUse, ac.ctx, events.PreToolUseContext{
				Call:      c,
				Arguments: c.Arguments,
			})
			if panicked {
				toolHookWarning(ac, "PreToolUse:"+c.Name, "hook panicked, treated as allow")
			}
			if res.AdditionalContext != "" {
				preContext[c.Id] = res.AdditionalContext
			}
			switch res.Decision {
			case events.ToolDecisionBlock:
				reason := res.Reason
				if reason == "" {
					reason = "blocked by PreToolUse hook"
				}
				blockedCalls = append(blockedCalls, blockedCall{c, reason})
				continue
			default:
				if res.UpdatedArguments != "" && res.UpdatedArguments != c.Arguments {
					if json.Valid([]byte(res.UpdatedArguments)) {
						c.Arguments = res.UpdatedArguments
					} else {
						// 非法 JSON：回退原参 + 事件警告（不 kill）
						toolHookWarning(ac, "PreToolUse:"+c.Name,
							"invalid UpdatedArguments JSON, using original arguments")
					}
				}
			}
		}

		// 分桶与引擎同源：调用级判定优先（bash 只读命令可以进并行桶）。
		// 两处判定必须一致，否则会出现「被分进并行桶、执行时又被串行等」（白等）或
		// 反过来「并行桶里混进独占调用」。
		//
		// 顺序语义与既有的 read_file/write_file 分桶一致：**并行桶在串行桶之后**跑。
		// 所以同一批里的只读命令可能看到串行桶里刚写完的状态；两组调用必须互不依赖 ——
		// 这是模型侧的契约（「独立的调用才一起发」），不是宿主能替它保证的事。
		if tools.ToolCanParallel(ac.ctx, t, c) {
			par = append(par, c)
		} else {
			seq = append(seq, c)
		}
	}
	if len(blockedCalls) > 0 {
		results := make([]core.ToolResult, 0, len(blockedCalls))
		for _, b := range blockedCalls {
			reason := b.reason
			if ctxText := preContext[b.call.Id]; ctxText != "" {
				if reason != "" {
					reason += "\n\n"
				}
				reason += ctxText
			}
			results = append(results, core.ToolResult{
				Id:      b.call.Id,
				Result:  reason,
				IsError: true,
			})
		}
		if len(seq)+len(par) == 0 {
			return results, nil
		}
		blockedResults = results
	}
	if len(seq)+len(par) == 0 {
		// 全部调用都被去重守卫拦下：拦截结果**必须回传**。否则调用方 `results == nil`
		// 直接把本轮当作「无结果」结束运行（`if err != nil || results == nil { break }`），
		// 模型永远看不到拦截文案 —— 守卫退化成一次静默终止，与「拦截必须自带可操作出路」
		// 的设计意图正好相反。与上面模式/hook 拒绝桶完全同构（那条路径同样 return results）。
		if len(blockedResults) > 0 {
			return blockedResults, nil
		}
		return nil, nil
	}

	// 整批工具执行超时预算；注入工具上下文（子 agent 类工具据此关联父事件流/继承
	// hooks）与会话待办/审批
	var hooks *events.ToolHooks
	taskID := ""
	if opts != nil {
		hooks = &events.ToolHooks{
			PreToolUse:    opts.PreToolUse,
			PostToolBatch: opts.PostToolBatch,
			PreCompact:    opts.PreCompact,
			TaskCreated:   opts.TaskCreated,
			TaskCompleted: opts.TaskCompleted,
		}
		taskID = opts.TaskId // 本次运行的后台任务 id（空 = 主 Agent 运行）：子 agent 派子 agent时
		// spawn 工具据此把孙任务结果投回本 loop 的 inbox，而非主会话（见 subagent.Tool.runBackground）
	}
	taskID = cwdPartitionKey(taskID, ac.RunId, ac.Depth)
	ac.workKey = taskID
	ctx := events.WithToolContextForRunTask(ac.ctx, ac.RunId, ac.ParentRunId, taskID, ac.Depth, ac.Handler, ac.Approver, hooks)
	ctx = todo.WithStore(ctx, ac.Todo)
	// 待办快照的属主 = 本运行（ac.Todo）：主 run 是会话清单，子 agent 是它自己那份。
	// 引擎在 todo_* 工具结束时取用，挂到 ToolResponse.Todos（宿主按 run_id 落档）。
	ctx = events.WithTodoSnapshot(ctx, ac.todoSnapshot)
	cancel := func() {}
	if a.cfg.ToolBatchTimeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, a.cfg.ToolBatchTimeout)
	}
	defer cancel()

	// 批控制器：运行时 promote 的摘离入口（Session.PromoteTask → ac.PromoteToolTask →
	// batch.Promote）与精确中断入口（Session.InterruptTask → batch.Interrupt）。
	// onDone = TaskSink（Session 接线 → PushTaskResultStatus 自动回传）；nil = 摘离结果仅
	// 事件（ToolResponse）、不推回。生命周期：BatchCreated 注册（任务可被精确中断）→
	// 批内全部摘离任务交付完成 → BatchClosed 注销（防 Session 注册表泄漏）。
	var onDone func(taskID string, r core.ToolResult, interrupted bool)
	var promoteAfter time.Duration
	if opts != nil {
		onDone = opts.TaskSink
		promoteAfter = opts.AsyncPromoteAfter
	}
	// 没有结果回收通道（TaskSink）时**一律不摘离**：摘离后调用方拿到的是占位
	// `{task_id,status:"running"}`，真实结果只能经 TaskSink 回传 —— 没有 sink 就没人收，
	// 结果凭空消失，模型以为任务还在跑。子 agent 的 RunOptions 不带 TaskSink，
	// 而 loop 级阈值对三个宿主（主/spawn/explore）通用，这道闸必须在这一层，
	// 否则默认开 120s 会让子 agent 里所有超过 2 分钟的工具静默丢结果。
	promoteAfter = promoteAfterFor(promoteAfter, a.cfg.AsyncPromoteAfter, onDone != nil)
	batch := tools.NewBatchController(len(seq)+len(par), onDone)
	if opts != nil {
		if opts.BatchCreated != nil {
			opts.BatchCreated(batch)
		}
		if opts.BatchClosed != nil {
			batch.SetOnIdle(opts.BatchClosed)
		}
	}
	ac.batch.Store(batch)
	defer ac.batch.Store(nil)

	var results []core.ToolResult
	if len(seq) > 0 {
		r, err := a.cfg.ToolEngine.RunBatch(ctx, seq, ac.Handler, nil, batch, promoteAfter)
		if err != nil {
			return nil, err
		}
		results = append(results, r...)
	}
	if len(par) > 0 {
		r, err := a.cfg.ToolEngine.RunBatch(ctx, par, ac.Handler, nil, batch, promoteAfter)
		if err != nil {
			return nil, err
		}
		results = append(results, r...)
	}
	// 「死在工具上」的判据：工具批刚跑完，而这次运行的 ctx 已经取消（abort /
	// Shutdown / 父取消）—— 取消落在工具执行期间，而不是思考/流式输出期间。
	// 只记事实，不改行为（记账在会话层，见 Session.recordRunOutcome）。
	if ac.ctx.Err() != nil {
		ac.toolAborted.Store(true)
	}
	// 子 agent 类工具的用量计入父运行结算（成本传导 → AgentEnd/Session 预算）
	for _, r := range results {
		ac.addUsage(r.Usage)
	}
	// 失败账本落账（C5 去重索引 + C6 交接段共享同一份记录）：**所有** IsError 结果都记
	// （不要求 ToolError 信封——bash/散文错误因此才进得来；信封可用时额外留
	// next_action/fix 供拦截文案用），随后按状态变更清理（见 recordToolOutcomes 注释）。
	// 位置与旧记录点一致（批末、回写前）：账本描述的是「这一轮工具执行发生了什么」。
	recordToolOutcomes(ac, calls, results, readOnlyByName)
	// PreToolUse additionalContext：追加到**执行过**的调用结果（模型的下一轮可见）。
	// 放在账本之后：失败分类看的是原始结果，不被注入文案污染。
	for i := range results {
		if ctxText := preContext[results[i].Id]; ctxText != "" {
			if results[i].Result != "" {
				results[i].Result += "\n\n"
			}
			results[i].Result += ctxText
		}
	}
	if len(blockedResults) > 0 {
		results = append(blockedResults, results...)
	}

	// PostToolBatch（E）：批后收尾检查点——true = 策略性终止本轮运行
	//（ac.Stop()：AgentEnd finishReason=stop 非失败；panic 兜底按 false）。
	// 工具结果已全部回传（调用方按 Id 回写），stop 轮上下文完整。
	if opts != nil && opts.PostToolBatch != nil {
		nameById := make(map[string]string, len(calls))
		for _, c := range calls {
			nameById[c.Id] = c.Name
		}
		batch := make([]events.ToolRunResult, 0, len(results))
		for _, r := range results {
			batch = append(batch, events.ToolRunResult{
				Name:    nameById[r.Id],
				CallID:  r.Id,
				IsError: r.IsError,
				Result:  r.Result,
			})
		}
		stop, panicked := callPostToolBatch(opts.PostToolBatch, ac.ctx, batch)
		if panicked {
			toolHookWarning(ac, "PostToolBatch", "hook panicked, treated as false")
		}
		if stop {
			ac.Stop()
		}
	}

	// PostToolUse（hooks 能力扩展）：**逐工具**结果落定后回调 —— 注入串追加到该结果
	// 文本尾部，模型下一轮必然读到（Graft 的 blast radius「谁依赖刚改的文件」挂这里）。
	// 位置在 PostToolBatch 之后：批级回调看到的是原始结果（其结果语义不变），注入只影响
	// 回写上下文的内容。被拦下的调用（blockedResults，未真正执行）不派发 —— 与
	// Claude Code 的 PostToolUse=「成功执行后」语义一致（失败/拒绝另有事件位）。
	// PostToolUse / PostToolUseFailure（v3 起按结果分流，对齐 Claude）：
	//   - 成功 → PostToolUse（可注入/替换结果）；
	//   - IsError → PostToolUseFailure（只注入修复线索，不替换结果）。
	// 被拦下的调用（blockedResults，未真正执行）两者都不派发。
	if opts != nil && (opts.PostToolUse != nil || opts.PostToolUseFailure != nil) {
		blockedIDs := make(map[string]struct{}, len(blockedResults))
		for _, r := range blockedResults {
			blockedIDs[r.Id] = struct{}{}
		}
		callById := make(map[string]core.ToolCall, len(calls))
		for _, c := range calls {
			callById[c.Id] = c
		}
		for i := range results {
			if _, blocked := blockedIDs[results[i].Id]; blocked {
				continue
			}
			c, ok := callById[results[i].Id]
			if !ok {
				continue // 无对应调用（引擎合成结果等）：不派发
			}
			pc := events.PostToolUseContext{
				Call:      c,
				Arguments: c.Arguments,
				Result:    results[i].Result,
				IsError:   results[i].IsError,
			}
			if results[i].IsError {
				if opts.PostToolUseFailure == nil {
					continue
				}
				res, panicked := callPostToolUseFailure(opts.PostToolUseFailure, ac.ctx, pc)
				if panicked {
					toolHookWarning(ac, "PostToolUseFailure:"+c.Name, "hook panicked, injection skipped")
					continue
				}
				if res.AdditionalContext != "" {
					if results[i].Result != "" {
						results[i].Result += "\n\n"
					}
					results[i].Result += res.AdditionalContext
				}
				continue
			}
			if opts.PostToolUse == nil {
				continue
			}
			res, panicked := callPostToolUse(opts.PostToolUse, ac.ctx, pc)
			if panicked {
				toolHookWarning(ac, "PostToolUse:"+c.Name, "hook panicked, injection skipped")
				continue
			}
			if res.ReplaceResult != "" {
				results[i].Result = res.ReplaceResult
			}
			if res.AdditionalContext != "" {
				if results[i].Result != "" {
					results[i].Result += "\n\n"
				}
				results[i].Result += res.AdditionalContext
			}
		}
	}
	return results, nil
}

// toolSchemas 收集已注册工具的厂商无关 schema，供 provider 生成工具定义。
// toolSchemas 返回注入请求的工具 schema，按模式过滤并保持稳定序：
//   - 引擎已按名字典序输出（缓存命中的前提，见 Engine.ToolParams）；
//   - 只读桶（ReadOnlyTool 声明）恒在前、修改桶在后 —— plan/normal 共享只读前缀，
//     模式切换的缓存失配点被压到修改桶（+ 尾部 SystemHint）；
//   - mode.AllowTool 返回 false 的工具整体不注入（LLM 不可见）。
//
// cwdPartitionKey 计算本次运行的 **cwd 分区键**（R6，2026-11-19）。
//
// 两条路：
//   - 后台子运行 / 主运行：直接用 opts.TaskId（主运行为空 = workdir.MainKey）；
//   - **同步子运行**（subagent.runSync 不设 opts.TaskId，但 Depth > 0）必须合成一个
//     唯一键，否则键为空 = 主 agent 的分区 ⇒ 子 agent 的 cd 会改掉主 agent 的目录。
//
// 键用 RunId+Depth：RunId 每次 Run 唯一（够区分不同同步子运行），Depth 区分嵌套层；
// 该子运行内稳定（同步子运行只跑一个 Run）。
func cwdPartitionKey(taskID, runID string, depth int) string {
	if taskID == "" && depth > 0 {
		return fmt.Sprintf("sync:%s:%d", runID, depth)
	}
	return taskID
}

// frozenToolSchemas 本 Run 的工具表快照（首次请求时取，之后逐字复用）。
//
// 运行期注册工具（office / 插件 / surface 连接）不改变本 Run 的 schema：tools 是
// provider 前缀缓存第一段，中途变一次 = 整段 system+历史按全价重读。新工具下一轮
// Run 可见；工具执行仍按名字查引擎（已注册即可调用），快照只决定模型看到什么。
func (a *AgentLoop) frozenToolSchemas(ctx context.Context, ac *AgentContext) []core.ToolSchema {
	if ac.toolSchemaCache == nil {
		ac.toolSchemaCache = a.toolSchemas(workdir.WithKey(ctx, ac.workKey), ac.Mode)
	}
	return ac.toolSchemaCache
}

func (a *AgentLoop) toolSchemas(ctx context.Context, mode *Mode) []core.ToolSchema {
	if a.cfg.ToolEngine == nil {
		return nil
	}
	schemas, err := a.cfg.ToolEngine.ToolParams(ctx)
	if err != nil {
		return nil
	}
	// 分桶恒生效（只读桶在前）：plan/normal 共享只读前缀，模式切换的缓存
	// 失配点被压到修改桶。AllowTool nil = 不过滤但同样分桶。
	readOnly := make([]core.ToolSchema, 0, len(schemas))
	mutation := make([]core.ToolSchema, 0, len(schemas))
	for _, s := range schemas {
		t, err := a.cfg.ToolEngine.GetTool(ctx, s.Name)
		if err != nil {
			continue
		}
		if mode != nil && mode.AllowTool != nil && !mode.AllowTool(t) {
			continue // 模式不可见
		}
		if isReadOnly(t) {
			readOnly = append(readOnly, s)
		} else {
			mutation = append(mutation, s)
		}
	}
	return append(readOnly, mutation...) // 只读桶在前，修改桶在后
}

// addUsage 把单轮用量与成本累加到 AgentContext（Usage.Cost 与 Cost 保持同步，
// 子 agent 等经 ToolResult.Usage 的传导同样落入两个字段）。
func (ac *AgentContext) addUsage(u core.Usage) {
	ac.Usage = ac.Usage.Add(u)
}

// todoSnapshot 本运行待办清单的事件层投影（events.ToolContext.Todos 的实现）。
// nil 安全：ac 或 ac.Todo 缺失时返回 nil（宿主按「本条事件不带快照」处理）。
func (ac *AgentContext) todoSnapshot() []events.TodoSnapshot {
	if ac == nil || ac.Todo == nil {
		return nil
	}
	items := ac.Todo.Items()
	if len(items) == 0 {
		// 空清单是事实（用户刚清空），不是「没有快照」：返回非 nil 空切片，
		// 让宿主把 [] 原样写进事件，而不是回退读会话清单（子 agent 会因此显示
		// 主会话的 TODO）。
		return []events.TodoSnapshot{}
	}
	out := make([]events.TodoSnapshot, 0, len(items))
	for _, it := range items {
		out = append(out, events.TodoSnapshot{
			Id: it.Id, Title: it.Title, Done: it.Done,
			BlockedBy: append([]string{}, it.BlockedBy...),
		})
	}
	return out
}

// mediaErrCode 把落盘错误映射成宿主可用的分类码（重试 / 换模型 / 调参数）。
func mediaErrCode(err error) string {
	switch {
	case errors.Is(err, core.ErrMediaTooLarge):
		return "media_too_large"
	case errors.Is(err, core.ErrUnsupportedMime), errors.Is(err, core.ErrUnsupportedKind):
		return "media_unsupported"
	default:
		return "media_store_failed"
	}
}
