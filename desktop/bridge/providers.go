// provider 配置（桌面端多 provider 热切换）。
// 非密钥部分（active / base_url / models 窗口）来自 ~/.go-code/settings.json；
// API key 来自 Electron 注入的环境变量（boot）或 set_provider 命令（运行中热切换）。
// 热切换：set_provider 更新配置 → rebuildAll 重建全部会话 loop（复用 switch_persona 的 rebuild 模式）。
package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/provider/anthropic"
	"github.com/seven7628/hai-harness/provider/auth"
	"github.com/seven7628/hai-harness/provider/auth/oauth"
	"github.com/seven7628/hai-harness/provider/responses"
	"github.com/seven7628/hai-harness/session/remote"
	"github.com/seven7628/hai-harness/subagent"
)

const defaultContextWindow = 128000

// sandboxSettings settings.json 顶层 sandbox 段（桌面端命令沙箱）。
//
// Mode: "none"（进程隔离直通）| "seatbelt"（系统沙箱，缺省）。"seatbelt" 是历史值，
// 语义是「开启本地沙箱后端」：macOS 用 Seatbelt、Linux 用 bubblewrap，由 sandbox.New 分发。
//
// SensitivePaths: 追加进沙箱策略的强制 deny 路径（绝对路径或相对 home）。
// WriteHome: 允许写入 home（用户级包安装：pip/npm/go/cargo）。默认 true（缺省放宽，
// 否则命令装不了已装包）；安全兜底 = bash 静态高危拦截 + 敏感路径 deny 读写 + WithRelease 放行门。
type sandboxSettings struct {
	Mode           string   `json:"mode"`
	SensitivePaths []string `json:"sensitive_paths,omitempty"`
	WriteHome      *bool    `json:"write_home,omitempty"` // 指针：区分「未配置」与「false」
}

type agentSettings struct {
	ReminderRounds int `json:"reminder_rounds"`
	// MaxSubagents / MaxExploreSubagents 子 agent 并发槽上限（0/缺失 = 默认
	// subagent.DefaultConcurrency = 1000）。主池 = agent_spawn（写型子 agent），
	// 辅池 = subagent_explore（只读）——分池避免 explore 占满饿死 spawn。
	// 2026-09-20 加固：原硬编码 4 太小，槽满会让工具调用同步阻塞 → 主 Agent 整批挂死。
	MaxSubagents        int `json:"max_subagents"`
	MaxExploreSubagents int `json:"max_explore_subagents"`

	// MaxConcurrentProviderCalls 同时打到上游的请求数上限（P6-03 provider 信号量）。
	// 缺失/<=0 = 不限（保持旧行为）；群聊 11 并发时把它设成 4~8 可以显著减少 429。
	// 指针字段：0 与「没写」都要能表达（0 = 显式不限）。
	MaxConcurrentProviderCalls *int `json:"max_concurrent_provider_calls,omitempty"`

	// CompressThreshold 自动压缩触发阈值（占上下文窗口比例，0.8 = 80%）。
	// 缺失/≤0 = 用 codeAgentCompressThreshold 默认值（用户未配置时行为不变）。
	// 用**指针**字段承载「未配置」语义：0.0 本身不是合法阈值（等于永不压缩），
	// 与「没写这一项」必须可区分。
	CompressThreshold *float64 `json:"compress_threshold,omitempty"`

	// ContextBudgetTokens 全局上下文**软上限**（tokens；0/缺失 = 不设上限）。
	//
	// 为什么需要（2026-12，Token Plan 额度）：模型窗口 1M ≠ 每轮都该发 1M。
	// agent 长任务里上下文会长到 200k+，而订阅套餐按输入 token 计额度（缓存命中
	// 也计数），每轮重发整个历史 → 额度掉得极快（实测 72 次调用 9.6M input）。
	// 设成 128000/64000 会把「压缩触发线 = min(窗口, 上限) × compress_threshold」
	// 拉低，用压缩把上下文压在预算内 —— 这是纯压缩方案，不改写历史。
	//
	// 只影响 agent 的窗口判定（压缩/展示/max_tokens 钳制），不改变模型真实能力。
	// **没有按 Provider 的内置默认值**：不写就是模型真实窗口（1M 模型就是 1M）。
	ContextBudgetTokens *int `json:"context_budget_tokens,omitempty"`

	// FirstChunkTimeoutSec 可选的**首事件闸**秒数（2026-12 客户端类口径）：单次 LLM
	// 尝试从请求发出到收到首个 provider 事件的上限；首字一到即解除，流开始后**不限总
	// 时长**（长 reasoning / 大文档生成不受切）。
	//
	// 缺失 / 0 / 负数 / >900 = **关**（默认）：客户端类不设激进 TTFT 闸，空闲由
	// StreamStallTimeout（3min，从请求发出即计时）统一兜底。>0 才启用「比 3min 更早
	// 发现上游完全无响应」的闸（弱网/长思考模型可显式调宽，但一般不需要开）。
	//
	// 历史（2026-10）：默认 30s 对弱网/长首字模型过于苛刻 —— 每次尝试独立计时，重试
	// 不会让慢模型变快，每轮都在 30s 被切成「上游故障」。2026-12 起默认直接关掉，
	// 不再用「调宽到 90s」掩盖「本就不该有激进闸」这件事。语义详见 agents.Config.FirstChunkTimeout。
	FirstChunkTimeoutSec *int `json:"first_chunk_timeout,omitempty"`

	// AsyncPromoteAfterSec 工具运行超过该秒数**自动摘离**为后台任务（缺失 = 默认 120s；0 = 关）。
	// 语义：主 loop 不再钉死在一次长工具上 —— 超过阈值的调用返回占位
	// `{task_id,status:"running"}`（提示词里已有这条契约），真实结果稍后经
	// task_result 推回，模型下轮续跑。
	//
	// 为什么**默认开 120s**（2026-10 用户决策）：摘离会改变模型的回合结构（一次调用变成
	// 「占位 + 稍后回传」两段），阈值太低会把常态的 10~30s 构建推进后台、制造无谓往返；
	// 120s 只碰真正的长跑（全量测试、数据迁移、外部 API 长轮询），而在那之前主 loop 已经
	// 被钉死几分钟——两害相权，默认摘离更好。显式写 0 = 关。
	//
	// 实测参考（本机 83346 条工具结果）：bash 命令中位长度 303~460 字符、codemode p50
	// 0.17s、95 次 codemode 调用最长 2.0s —— 也就是说默认阈值对**日常**调用无影响，
	// 只在真正卡住时兜底。
	AsyncPromoteAfterSec *int `json:"async_promote_after_seconds,omitempty"`
}

// 自动摘离阈值的钳制区间（秒）。下界 10s：低于它的「长工具」与常态无异，摘离只会制造
// 占位往返；上界 1h：再长就等于关闭，不如显式写 0。
const (
	// asyncPromoteDefaultSec 未配置时的默认阈值（语义见 agentSettings.AsyncPromoteAfterSec）。
	asyncPromoteDefaultSec = 120
	asyncPromoteMinSec     = 10
	asyncPromoteMaxSec     = 3600
)

// asyncPromoteAfterOf 读到生效的自动摘离阈值。
//
// 三态语义（指针字段存在的理由）：
//   - 缺失（nil）→ 默认 120s（用户 2026-10 决策：默认开）；
//   - 显式 0 / 负值 → **关**（想要旧行为的人必须能表达「别摘离我」）；
//   - 正数 → 钳到 [10s, 1h]。
func asyncPromoteAfterOf(sec *int) time.Duration {
	if sec == nil {
		return asyncPromoteDefaultSec * time.Second
	}
	if *sec <= 0 {
		return 0
	}
	v := *sec
	if v < asyncPromoteMinSec {
		v = asyncPromoteMinSec
	}
	if v > asyncPromoteMaxSec {
		v = asyncPromoteMaxSec
	}
	return time.Duration(v) * time.Second
}

// MaxFirstChunkTimeoutSec 首字预算的钳制上界（秒）：防误配成 3600s 这种「其实等于关掉」
// 的值 —— 首字预算过宽会让「上游完全无响应」重新变成长时间无反馈的等待，正是 2026-09-18
// 实测 187s 静默挂死的成因。报错/兜底优于静默接受：攒越久越难发现。
const MaxFirstChunkTimeoutSec = 900

// firstChunkTimeout 生效首事件闸（秒 → Duration）。未配置 / 0 / 负数 / >900 = 0（关）。
// 合法区间 [0, 900]：0 = 关闭（默认；空闲交给 StreamStallTimeout），>900 视为误配
// （重新变回无反馈的长等待，正是 2026-09-18 实测 187s 静默挂死的成因）。
func (s agentSettings) firstChunkTimeout() time.Duration {
	// 默认 0 = 不设首事件闸（2026-12 客户端类口径）：空闲由 StreamStallTimeout（3min，
	// 从请求发出即计时）统一兜底。显式配置 >0 才启用这个「更早发现上游无响应」的闸。
	if s.FirstChunkTimeoutSec == nil {
		return 0
	}
	sec := *s.FirstChunkTimeoutSec
	if sec < 0 || sec > MaxFirstChunkTimeoutSec {
		return 0
	}
	return time.Duration(sec) * time.Second
}

// compressThreshold 生效阈值（未配置/非法 → 默认 codeAgentCompressThreshold）。
// 合法区间 (0, 1)：0 与负数按默认（防误配成永不压缩），>1 也按默认（阈值必须在
// 窗口比例内，写 3 只会让压缩永不触发）。
func (s agentSettings) compressThreshold() float64 {
	if s.CompressThreshold == nil {
		return codeAgentCompressThreshold
	}
	t := *s.CompressThreshold
	if !(t > 0) || t > 1 {
		return codeAgentCompressThreshold
	}
	return t
}

// contextBudgetTokens 生效的上下文软上限（0 = 不设上限）。
//
// 下限 16k：再小连系统提示词+工具表都放不下，压缩会在每次请求后立刻再触发
// （死循环）。上限不设：1M/2M 模型由用户自己决定。
func (s agentSettings) contextBudgetTokens() int64 {
	if s.ContextBudgetTokens == nil || *s.ContextBudgetTokens <= 0 {
		return 0
	}
	n := int64(*s.ContextBudgetTokens)
	if n < 16000 {
		return 16000
	}
	return n
}

// maxSubagents 主池上限（<=0 = 默认）。
func (s agentSettings) maxSubagents() int {
	if s.MaxSubagents <= 0 {
		return subagent.DefaultConcurrency
	}
	return s.MaxSubagents
}

// maxExploreSubagents 辅池上限（<=0 = 默认）。
func (s agentSettings) maxExploreSubagents() int {
	if s.MaxExploreSubagents <= 0 {
		return subagent.DefaultConcurrency
	}
	return s.MaxExploreSubagents
}

// providerConcurrency 生效的 provider 并发上限（<=0 = 不限）。上限 64：再大就等于
// 不限，还会掩盖配置错误。
func (s agentSettings) providerConcurrency() int {
	if s.MaxConcurrentProviderCalls == nil {
		return 0
	}
	n := *s.MaxConcurrentProviderCalls
	if n <= 0 {
		return 0
	}
	if n > 64 {
		return 64
	}
	return n
}

func loadAgentSettings() agentSettings {
	out := agentSettings{ReminderRounds: 30}
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return out
	}
	var root struct {
		Agent *agentSettings `json:"agent"`
	}
	if json.Unmarshal(raw, &root) == nil && root.Agent != nil && root.Agent.ReminderRounds >= 0 {
		out = *root.Agent
	}
	return out
}

// → true（放宽，用户决策 2026-08-16）。平台沙箱后端在装配时不可用（缺
// sandbox-exec / bwrap，或构造期探测失败）再降级 NoSandbox。
func loadSandboxSettings() sandboxSettings {
	ss := sandboxSettings{Mode: "seatbelt"}
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return ss
	}
	var outer struct {
		Sandbox json.RawMessage `json:"sandbox"`
	}
	if json.Unmarshal(raw, &outer) != nil || outer.Sandbox == nil {
		return ss
	}
	var s sandboxSettings
	if json.Unmarshal(outer.Sandbox, &s) != nil {
		return ss // 坏 sandbox 配置回默认 seatbelt
	}
	if s.Mode == "none" || s.Mode == "seatbelt" {
		ss.Mode = s.Mode
	}
	ss.SensitivePaths = s.SensitivePaths
	if s.WriteHome != nil {
		ss.WriteHome = s.WriteHome
	}
	return ss
}

// loadComputerApprovedApps 读 Computer Use 已授权 App 集合（显示名）。
// 来源：settings.json permissions.computer_approved_apps（唯一入口——旧 allowed_apps
// open 白名单已随「权限」设置页移除而废弃，不再兜底）。字段缺失/坏值/空 → 空集合
// （全部拒绝，安全默认——用户显式授权后才放行）。
// 返回值转 map 便于 Executor 门禁 O(1) 判定。
func loadComputerApprovedApps() map[string]bool {
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return map[string]bool{}
	}
	var outer struct {
		Permissions map[string]json.RawMessage `json:"permissions"`
	}
	if json.Unmarshal(raw, &outer) != nil {
		return map[string]bool{}
	}
	var src []string
	if permRaw, ok := outer.Permissions["computer_approved_apps"]; ok {
		_ = json.Unmarshal(permRaw, &src) // 坏值 → src 空（安全默认）
	}
	out := make(map[string]bool, len(src))
	for _, a := range src {
		if a != "" {
			out[a] = true
		}
	}
	return out
}

// cronSettings settings.json 顶层 cron 段（桌面端定时任务功能）。
//
// 字段是**三态**（*bool，GO-11）：nil = 磁盘上根本没有这个键（未设置），true/false = 用户
// 显式选择。为什么不能沿用 bool：JSON 反序列化进零值结构体时「缺键」与「显式 false」
// 得到同一个值（false），于是「升级后只带 auto_clean 的 settings.json」= 定时任务被静默
// 关掉 —— 用户看不到任何提示，只是模型工具表里 CronCreate 们突然消失了。
//
// 默认值只能由「缺键」触发，因此读侧统一走 enabledOn/autoCleanOn（nil → 默认），
// 而不是让零值碰巧等于默认值。
//
// Enabled: 是否开启定时任务工具 + 触发调度（缺省 true，用户决策 2026-08-19）。
// AutoClean: 是否自动清理 N 天前的派生会话文件（缺省 true；只删派生会话文件，
// 任务定义 cron.json 与运行账本 cron_runs.jsonl 保留）。
type cronSettings struct {
	Enabled   *bool `json:"enabled,omitempty"`
	AutoClean *bool `json:"auto_clean,omitempty"`
}

// 缺省值（用户决策 2026-08-19：全开）。只在这里定义一次，读侧与种子值共用。
const (
	cronEnabledDefault   = true
	cronAutoCleanDefault = true
)

// enabledOn 生效值：未设置（nil，含 JSON null）→ 缺省 true；显式 false 才关。
func (cs cronSettings) enabledOn() bool { return boolDefault(cs.Enabled, cronEnabledDefault) }

// autoCleanOn 同上（AutoClean 缺省 true）。
func (cs cronSettings) autoCleanOn() bool { return boolDefault(cs.AutoClean, cronAutoCleanDefault) }

// boolDefault 三态取值：nil → def，否则取指针值。
func boolDefault(v *bool, def bool) bool {
	if v == nil {
		return def
	}
	return *v
}

// cronSettingsDefaults 缺省全开的设置（种子值与坏配置回退共用同一份）。
func cronSettingsDefaults() cronSettings {
	return cronSettings{
		Enabled:   boolPtr(cronEnabledDefault),
		AutoClean: boolPtr(cronAutoCleanDefault),
	}
}

// loadCronSettings 读定时任务设置：未配置/坏配置 → 默认全开
// （Enabled=true, AutoClean=true，用户决策 2026-08-19）。
//
// 先赋默认值再 Unmarshal（GO-11）：缺键保留种子值，只有磁盘上显式写下的键才改变结果。
// 两层保护是刻意的——种子值管正常路径，enabledOn/autoCleanOn 管任何零值 cronSettings
// （测试或未来新增的调用点手写结构体时也不会被读成「关」）。
func loadCronSettings() cronSettings {
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return cronSettingsDefaults()
	}
	var outer struct {
		Cron json.RawMessage `json:"cron"`
	}
	if json.Unmarshal(raw, &outer) != nil || outer.Cron == nil {
		return cronSettingsDefaults()
	}
	// 种子 = 默认全开；Unmarshal 只覆盖磁盘上出现的键。
	c := cronSettingsDefaults()
	if json.Unmarshal(outer.Cron, &c) != nil {
		return cronSettingsDefaults() // 坏配置回默认全开（不返回半解析结果）
	}
	return c
}

// loadUILang 读界面语言（settings.json 顶层 lang；zh/en）。缺省/坏配置 → "zh"
// （产品默认界面语言）。供 mesh_from 来源提示等后端 i18n 文案使用。
func loadUILang() string {
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return "zh"
	}
	var outer struct {
		Lang string `json:"lang"`
	}
	if json.Unmarshal(raw, &outer) != nil {
		return "zh"
	}
	if outer.Lang == "en" {
		return "en"
	}
	return "zh"
}

// meshSettings settings.json 顶层 mesh 段（Session Mesh 会话间通信能力开关）。
// 类型归属：remote.Settings 定义在 session/remote/config.go（与 Gateway 同包，
// 防 desktop↔session 循环依赖）；本文件只负责「读 JSON → 产出 remote.Settings」。
type meshSettings struct {
	SessionEnabled bool            `json:"session_enabled"` // C1：本机多 Session 互聊工具
	RemoteEnabled  bool            `json:"remote_enabled"`  // C2：远程多节点互通（依赖 SessionEnabled）
	Remote         remote.Settings `json:"remote"`          // 远程网关配置（listen/peers/token）
}

// loadMeshSettings 读 Session Mesh 设置：未配置/坏配置 → 全关
// （安全默认，与 cron 的默认全开相反——「开启后注册工具」需求）。
// 依赖约束：remote_enabled 依赖 session_enabled（远程消息最终落在本机会话）。
func loadMeshSettings() meshSettings {
	ms := meshSettings{} // 默认全关
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return ms
	}
	var outer struct {
		Mesh json.RawMessage `json:"mesh"`
	}
	if json.Unmarshal(raw, &outer) != nil || outer.Mesh == nil {
		return ms
	}
	var m meshSettings
	if json.Unmarshal(outer.Mesh, &m) != nil {
		return ms // 坏配置回默认全关
	}
	if !m.SessionEnabled {
		m.RemoteEnabled = false // 依赖约束
	}
	// 默认值补齐：listen_addr 缺省 127.0.0.1:17890（与前端表单默认一致）。
	// 缺省为空会导致 Gateway.startServer 判定"纯客户端不监听"——远程开而本机不可连。
	if m.Remote.ListenAddr == "" {
		m.Remote.ListenAddr = defaultMeshListenAddr
	}
	return m
}

// defaultMeshListenAddr 本机 mesh 监听缺省地址（仅回环，防意外暴露；与前端默认一致）。
const defaultMeshListenAddr = "127.0.0.1:17890"

// meshNodeID 本机 Session Mesh 节点标识：settings mesh.remote.node_id 非 auto 用之；
// "auto"（缺省）→ 读 ~/.go-code/mesh_node_id，不存在则生成 UUID v4 持久化。
// 节点 id 全局唯一，用于 node://<node-id>/<session-id> 远程寻址去歧义。
// meshNodeIDCache 进程内缓存：写盘失败时也保持进程内稳定（N10 修复），
// 避免每次调用生成新 UUID 导致 node:// 寻址漂移。
var meshNodeIDCache string

func meshNodeID() string {
	if meshNodeIDCache != "" {
		return meshNodeIDCache
	}
	ms := loadMeshSettings()
	if ms.Remote.NodeID != "" && ms.Remote.NodeID != "auto" {
		meshNodeIDCache = ms.Remote.NodeID
		return meshNodeIDCache
	}
	path := homeCfgPath("mesh_node_id")
	if b, err := os.ReadFile(path); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			meshNodeIDCache = s
			return s
		}
	}
	id := newUUID()
	meshNodeIDCache = id
	_ = os.WriteFile(path, []byte(id), 0o600) // 节点标识非敏感但防误读，0600；写失败则进程内仍稳定
	return id
}

// newUUID 生成 UUID v4（crypto/rand；失败回退时间戳+随机十六进制）。
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		b[6] = (b[6] & 0x0f) | 0x40 // version 4
		b[8] = (b[8] & 0x3f) | 0x80 // variant 10
		return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	}
	return fmt.Sprintf("node-%d-%x", time.Now().UnixNano(), time.Now().UnixNano()&0xffff)
}

// defaultMaxTokens 单次输出上限兜底（未配置/未知模型）：保持现状 8192。
const defaultMaxTokens = 8192

// OpenAI 兼容接入协议（Provider 面板可选；三协议均已实现：chat-completions / responses / anthropic）。
const (
	protocolChatCompletions = "chat_completions"
	protocolResponses       = "responses"
	protocolAnthropic       = "anthropic"
)

type providerConfig struct {
	mu      sync.Mutex
	active  string            // "deepseek" | "openai" | "opencode" | "kimi" | "zhipu" | 自定义
	baseURL map[string]string // provider → base url
	apiKey  map[string]string // provider → key（内存；env / payload 注入 / legacy settings）
	// keyInjected provider → 该 key 是**命令 payload 注入**的（BR-08：set_provider / switch_model /
	// list_models / provider_billing 随命令带 key，key 由 Electron 从 keys.json 取）。
	// loadSettings 只按 settings.json 重算「settings 来源」的 key：注入值必须保留——否则
	// 保存新 key 后紧跟的 loadSettings、或随便一次 reload_settings（切沙箱/浏览器引擎）都会
	// 把内存里的新 key 清掉（回退 spawn 时的旧 env key）或被 settings 残留的旧明文顶回去
	// （401 / 轮换不生效）。
	keyInjected map[string]bool
	models      map[string]map[string]int64                  // provider → model → context window（tokens）
	maxTokens   map[string]map[string]int64                  // provider → model → 单次输出上限（tokens）
	protocol    map[string]string                            // provider → OpenAI 接入协议
	compat      map[string]provider.OpenAICompatCapabilities // provider → chat-completions 能力
	// 新增（2026-08 provider 优化）：
	inputTypes map[string]map[string][]string // provider → model → ["text","image"]（前端 input_types；bridge 现开始消费）
	registry   *provider.Registry             // 模型元数据注册表（内置真实常量 + settings 覆盖；依赖注入）
	// usage 口径标注（2026-09-21）：provider → input_tokens 是否已含缓存（settings
	// usage_input_includes_cache）。存在 = 用户显式标注（覆盖协议默认与响应形状嗅探）；
	// 不存在 = 自动（anthropic 协议按官方语义相加，OpenAI 形状网关靠响应自报字段判定）。
	usageIncl map[string]bool
	// cacheTTL provider → Anthropic 缓存断点 TTL 是否为 1h（settings cache_ttl_1h）。
	// 存在 = 用户显式标注（覆盖端点默认：官方 1h / 兼容 5m）；不存在 = 自动。
	cacheTTL map[string]bool
	// 新增（2026-08 OAuth 订阅登录）：
	authType   map[string]string          // provider → "api_key"（默认）| "oauth"（settings auth_type）
	oauthStore *auth.Store                // OAuth 凭证存储（~/.go-code/oauth.json）
	oauthFlow  map[string]auth.Flow       // provider → flow（懒构造缓存）
	oauthTrans map[string]*auth.Transport // provider → OAuth 注入 transport（缓存）
	// 端点自描述（GET /models 带回来的 cost / limit / modalities；见 provider/model_catalog.go）：
	// provider → model → 价 / 元数据。进程内有效，价格由前端 providerSave 落到 settings.prices。
	// 权威性：用户手填价 > 端点自报价 > 内置表（同一 host 的多条产品线价不同，端点最清楚）。
	endpointPrices map[string]map[string]provider.ModelPrice
	endpointMeta   map[string]map[string]provider.ModelCatalogEntry
	// directoryPrices 目录价源（models.dev / openrouter）的归一结果：provider → model → 价。
	// 与 endpointPrices 分开存：端点自报价优先，目录补的是它没有的**结构**
	//（上下文阶梯 / 思考独立价），两者归属不同（见 withDirectoryStructure）。
	directoryPrices map[string]map[string]provider.ModelPrice
}

func homeCfgPath(name string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return name
	}
	return filepath.Join(home, ".go-code", name)
}

// builtinFiveDefaultTables 内置 5 家（deepseek/openai/opencode/kimi/zhipu）的默认模型表，
// 从 providers.json（注册表单一事实源）派生，消除手工维护漂移：
//   - models：预设模型清单 → context_window（首次打开/未配置时的展示模型）
//   - maxTokens：模型真实 max_tokens
//   - inputTypes：模型真实输入模态（含 image → ["text","image"]；纯文本 → 不列出，
//     由注册表默认兜底）
func builtinFiveDefaultTables() (models, maxTokens map[string]map[string]int64, inputTypes map[string]map[string][]string) {
	models = map[string]map[string]int64{}
	maxTokens = map[string]map[string]int64{}
	inputTypes = map[string]map[string][]string{}
	for _, id := range []string{"deepseek", "openai", "opencode", "kimi", "zhipu"} {
		preset := provider.FindProviderPreset(id)
		if preset == nil {
			continue
		}
		m := map[string]int64{}
		mt := map[string]int64{}
		it := map[string][]string{}
		for _, mid := range preset.Models {
			info, ok := provider.RegistryLookupBuiltin(id, mid)
			if !ok {
				continue
			}
			if info.ContextWindow > 0 {
				m[mid] = info.ContextWindow
			}
			if info.MaxTokens > 0 {
				mt[mid] = info.MaxTokens
			}
			inputs := info.Inputs
			if len(inputs) == 0 {
				inputs = []string{"text"}
			}
			hasImage := false
			for _, in := range inputs {
				if in == "image" {
					hasImage = true
					break
				}
			}
			if hasImage {
				it[mid] = inputs
			}
		}
		if len(m) > 0 {
			models[id] = m
		}
		if len(mt) > 0 {
			maxTokens[id] = mt
		}
		if len(it) > 0 {
			inputTypes[id] = it
		}
	}
	return models, maxTokens, inputTypes
}

// loadProviderConfig：默认值 + env key + settings.json（base_url/active/models/max_tokens）
func loadProviderConfig() *providerConfig {
	// 内置 5 家的默认模型表从 providers.json（单一事实源）派生：
	//   models     = 预设模型清单 → 真实窗口
	//   maxTokens  = 模型真实 max_tokens
	//   inputTypes = 模型真实输入模态（含 image → ["text","image"]）
	// 不再手工维护（历史：providers.go 硬编码表与 JSON 漂移，如 opencode glm-5.1 曾误写 32768）。
	models, maxTokens, inputTypes := builtinFiveDefaultTables()
	pc := &providerConfig{
		active: "deepseek",
		baseURL: map[string]string{
			"deepseek": "https://api.deepseek.com/v1",
			"openai":   "https://api.openai.com/v1",
			"opencode": "https://opencode.ai/zen/go/v1",
			// Kimi（月之暗面/Moonshot）：境内端点；境外可改 https://api.moonshot.ai/v1
			"kimi": "https://api.moonshot.cn/v1",
			// 智谱 Zhipu（ZAI/BigModel）：版本根为 /api/paas/v4（非 /v1），
			// 故 compat 的 BasePath 置 /v4，保证 /chat/completions 落在正确路径。
			"zhipu": "https://open.bigmodel.cn/api/paas/v4",
		},
		apiKey:      map[string]string{},
		keyInjected: map[string]bool{},
		models:      models,
		maxTokens:   maxTokens,
		protocol: map[string]string{
			"deepseek": protocolChatCompletions,
			"openai":   protocolChatCompletions,
			"opencode": protocolChatCompletions,
			"kimi":     protocolChatCompletions,
			"zhipu":    protocolChatCompletions,
		},
		compat: map[string]provider.OpenAICompatCapabilities{
			"deepseek": provider.FullOpenAICompatCapabilities(),
			"openai":   provider.FullOpenAICompatCapabilities(),
			"opencode": provider.FullOpenAICompatCapabilities(),
			"kimi":     provider.FullOpenAICompatCapabilities(),
			// 智谱 /v4：保守能力（tools + stream_usage，省略 reasoning_effort/
			// max_completion_tokens——GLM 用 thinking/max_tokens），BasePath=/v4 修正版本根。
			"zhipu": provider.ZhipuOpenAICompatCapabilities(),
		},
		registry:   provider.NewRegistry(), // 内置真实模型常量（providers.json 单一事实源）
		inputTypes: inputTypes,
		// OAuth 订阅登录（2026-08）：凭证存 ~/.go-code/oauth.json；flow/transport 懒构造
		authType:   map[string]string{},
		usageIncl:  map[string]bool{}, // usage 口径标注（settings usage_input_includes_cache；空 = 全自动）
		cacheTTL:   map[string]bool{}, // 缓存 TTL 标注（settings cache_ttl_1h；空 = 端点默认）
		oauthStore: auth.NewStore(""), // 默认 ~/.go-code/oauth.json（0600）
		oauthFlow:  map[string]auth.Flow{},
		oauthTrans: map[string]*auth.Transport{},
	}
	// env key（Electron main 注入）；DeepSeek 兜底 .env（resolveToken）
	if v := resolveToken(); v != "" {
		pc.apiKey["deepseek"] = v
	}
	if v := os.Getenv("OPENAI_API_KEY"); v != "" {
		pc.apiKey["openai"] = strings.TrimSpace(v)
	}
	if v := os.Getenv("OPENCODE_API_KEY"); v != "" {
		pc.apiKey["opencode"] = strings.TrimSpace(v)
	}
	if v := os.Getenv("KIMI_API_KEY"); v != "" {
		pc.apiKey["kimi"] = strings.TrimSpace(v)
	} else if v := os.Getenv("MOONSHOT_API_KEY"); v != "" {
		pc.apiKey["kimi"] = strings.TrimSpace(v)
	}
	if v := os.Getenv("ZHIPUAI_API_KEY"); v != "" {
		pc.apiKey["zhipu"] = strings.TrimSpace(v)
	}
	pc.loadSettings()
	pc.syncRegistry() // 把 settings 窗口/上限/价表/input_types 覆盖注入注册表（用户配置 > 内置常量）
	return pc
}

// loadSettings 解析 settings.json 的 provider 段（内置三卡 + 用户自定义统一按 key 遍历）。
// active 是保留键；其余每个 key 是一个 provider（base_url/api_key/protocol/models/max_tokens），
// 键名经 validProviderName 校验（跳过非法键）。内置三卡默认值在 loadProviderConfig 预置，
// 这里只覆盖显式配置；自定义 provider 在此全量加载。
// **api_key 不是主通道**（BR-08，2026-09）：key 由 Electron 保管在 ~/.go-code/keys.json
// （safeStorage 加密，0600），按需注入：启动时 spawn env 只带**当前活跃 provider** 一把，
// 保存/切换 provider 与切模型时随命令 payload 下发（set_provider / switch_model）。
// settings.json 不再写 provider key；这里**仍读** `api_key` 只为兼容迁移未完成的旧文件
// （Electron 启动迁移会把明文搬进 keys.json 并从 settings 删除）。
// loadSettings 读 settings.json + 回灌价目快照（prices.json）。
//
// 快照回灌不可省：端点自报的条件倍率（分时/限期，provider.PriceRule）**不在 settings 里**
// （那里只有四段单价），不回灌就等于每天重启后高峰时段又少算一半。
func (pc *providerConfig) loadSettings() {
	pc.loadSettingsFile()
	pc.seedEndpointPricesFromCache()
}

func (pc *providerConfig) loadSettingsFile() {
	raw, err := os.ReadFile(homeCfgPath("settings.json"))
	if err != nil {
		return
	}
	var outer struct {
		Provider map[string]json.RawMessage `json:"provider"`
	}
	if err := json.Unmarshal(raw, &outer); err != nil {
		return
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if raw, ok := outer.Provider["active"]; ok {
		var active string
		if json.Unmarshal(raw, &active) == nil && validProviderName(active) {
			pc.active = active
		}
	}
	for name, rawMsg := range outer.Provider {
		if name == "active" || !validProviderName(name) {
			continue
		}
		var p struct {
			BaseURL    string                            `json:"base_url"`
			ApiKey     string                            `json:"api_key"`
			Protocol   string                            `json:"protocol"`
			AuthType   string                            `json:"auth_type"`
			Models     map[string]int64                  `json:"models"`
			MaxTokens  map[string]int64                  `json:"max_tokens"`
			InputTypes map[string][]string               `json:"input_types"`
			Prices     map[string]provider.ModelPrice    `json:"prices"`
			Compat     provider.OpenAICompatCapabilities `json:"openai_compat"`
			Deleted    bool                              `json:"deleted"`
			// UsageInputIncludesCache usage 口径显式标注（可选）：true = 该端点 input_tokens
			// 已含缓存（OpenAI 形状网关），false = 未含（按 Anthropic 语义相加）。
			// 缺省（nil）= 自动。见 provider.Registry.UsageInputIncludesCache。
			UsageInputIncludesCache *bool `json:"usage_input_includes_cache"`
			// CacheTTL1h 缓存断点 TTL 标注（可选）：true = 1h extended TTL，false = 5m。
			// 缺省（nil）= 自动（官方端点 1h、兼容端点 5m）。见 provider.Registry.CacheTTL1h。
			CacheTTL1h *bool `json:"cache_ttl_1h"`
		}
		if json.Unmarshal(rawMsg, &p) != nil {
			continue // 坏 provider 块跳过
		}
		// 用户已删除（内置 5 家删除标记）：从内存预置表移除（重启不复活）。
		// 自定义 provider 是物理删除（settings 无此 key），不会走到这里。
		if p.Deleted {
			delete(pc.baseURL, name)
			delete(pc.apiKey, name)
			delete(pc.keyInjected, name) // 删除 = 连注入的 key 一起忘掉（重新添加不许用旧 key）
			delete(pc.models, name)
			delete(pc.maxTokens, name)
			delete(pc.inputTypes, name)
			delete(pc.protocol, name)
			delete(pc.compat, name)
			delete(pc.authType, name)
			delete(pc.usageIncl, name)
			delete(pc.cacheTTL, name)
			if pc.active == name {
				pc.active = "deepseek"
			}
			continue
		}
		if p.BaseURL != "" {
			pc.baseURL[name] = p.BaseURL
		}
		if p.ApiKey != "" && !pc.keyInjected[name] {
			// legacy：迁移未完成的 settings 明文（BR-08 迁移后 settings 不再有 key）。
			// **payload 注入值永远胜出**：settings 明文只可能是上次迁移的残留，比 keys.json 旧；
			// 拿它覆盖注入值 = 旧 key 复活（reload_settings 后立刻 401）。只有没有注入值时
			// 才采用 settings 明文（迁移未完成的兜底）。
			pc.apiKey[name] = p.ApiKey
		} else if !pc.keyInjected[name] {
			// settings 里无 key 且内存值不是 payload 注入的（用户删除/从未配置）：
			// 清内存旧值，回退 env 兜底。注入值**不删**（见 keyInjected 字段说明）。
			delete(pc.apiKey, name)
		}
		if p.Protocol == protocolResponses || p.Protocol == protocolAnthropic {
			pc.protocol[name] = p.Protocol
		} else if p.Protocol != "" {
			pc.protocol[name] = protocolChatCompletions
		}
		// auth_type（OAuth 订阅登录 2026-08）：合法值 "api_key" | "oauth"；非法回退 api_key。
		// 注意：oauth 模式仍需 preset.OAuth 支持，否则按 api_key 处理（loadSettings 无 preset 上下文，
		// 由 authFor/newProvider 在构造时二次校验）。
		if p.AuthType == "oauth" {
			pc.authType[name] = "oauth"
		} else if p.AuthType != "" {
			pc.authType[name] = "api_key"
		}
		// usage 口径标注：settings 显式配置生效；未配置则清除（回自动判定）——
		// 删除字段后必须能回到「自动」，否则旧标注会永久粘住（与 auth_type 的
		// 「空值不动」不同，这里 nil = 显式清除语义）。
		if p.UsageInputIncludesCache != nil {
			pc.usageIncl[name] = *p.UsageInputIncludesCache
		} else {
			delete(pc.usageIncl, name)
		}
		// 缓存 TTL 标注：同 usage 口径 —— nil = 显式清除（回端点默认），不能粘住旧值。
		if p.CacheTTL1h != nil {
			pc.cacheTTL[name] = *p.CacheTTL1h
		} else {
			delete(pc.cacheTTL, name)
		}
		if p.Models != nil {
			pc.models[name] = p.Models
		}
		if p.MaxTokens != nil {
			pc.maxTokens[name] = p.MaxTokens
		}
		// input_types：settings 显式配置覆盖内存表（模态门控唯一事实源；未配置保持
		// 内置默认/注册表真实模态）。前端拉取模型后 providerSave 落盘 → bridge 重启/热重载
		// 也能拿到用户勾选的模态，不再只依赖 set_provider payload。
		if p.InputTypes != nil {
			pc.inputTypes[name] = p.InputTypes
		}
		// 仅当 settings 显式含 openai_compat 时覆盖默认，保证旧配置不变。
		var compatRaw struct {
			Compat json.RawMessage `json:"openai_compat"`
		}
		if json.Unmarshal(rawMsg, &compatRaw) == nil && compatRaw.Compat != nil {
			compat := p.Compat
			if compat.BasePath == "" {
				compat.BasePath = "/v1"
			}
			pc.compat[name] = compat
		}
		// 每模型价表覆盖（Provider 设置面板配置；USD/1M tokens）：
		// 整表替换 userPriceTable（内置 priceTable 永不污染）——prices 里没有的模型 =
		// 删除覆盖回退内置价。读侧 priceFor/overrideRegistryLocked 用户价优先。
		if p.Prices != nil {
			setUserPrice(name, p.Prices)
		}
	}
}

// providerExists 该 provider 条目是否存在且未被删除（Hub 保存 profile 的校验，§5.1）。
//
// **只判存在，不判有没有 key**：内置五家的 baseURL 在构造期恒预置，deleted 的条目在
// loadSettings 里被整段移除，自定义 provider 则是 settings 里根本没有 —— 所以
// 「baseURL 里有键」= 这个 provider 还没被删。无 key 也算存在（§5.1 字面要求），
// 「有没有 key」是 UI 该标黄的运行时信息（§6.2.4 的 Exists && HasKey 在派发前判）。
func (pc *providerConfig) providerExists(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" {
		return false
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	_, ok := pc.baseURL[name]
	return ok
}

// validProviderName provider 命名校验（内置三卡 deepseek/openai/opencode 与用户自定义共用）：
// 非空、非保留键 "active"，仅字母/数字/短横/下划线且首字符为字母（与前端添加表单同规则）。
// set_provider / settings.json 解析 / provider 增删共用。
func validProviderName(name string) bool {
	if name == "" || name == "active" {
		return false
	}
	for i, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_'
		if !ok {
			return false
		}
		if i == 0 && (r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func (pc *providerConfig) setActive(name string) error {
	if !validProviderName(name) {
		return fmt.Errorf("无效 provider: %s", name)
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	pc.active = name
	return nil
}

func (pc *providerConfig) setBaseURL(name, url string) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if validProviderName(name) {
		pc.baseURL[name] = url
	}
}

// setKey 写入某 provider 的内存 key（payload 注入 / 显式清除）。标记 keyInjected：
// loadSettings 不得清掉它（见 keyInjected 字段说明）。空串 = 显式清除（回退 env 兜底）。
func (pc *providerConfig) setKey(name, key string) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !validProviderName(name) {
		return
	}
	if pc.keyInjected == nil {
		pc.keyInjected = map[string]bool{}
	}
	if key == "" {
		// 显式清空：内存旧 key 不得残留（旧 key 轮换后若不清除，
		// keyLocked 会继续返回旧值 → 401；回退 env/.env 兜底）。
		delete(pc.apiKey, name)
		delete(pc.keyInjected, name)
		return
	}
	pc.apiKey[name] = key
	pc.keyInjected[name] = true
}

// applyPayloadKey 把命令 payload 里的 api_key 应用到某 provider 的内存 key（BR-08）。
// 客户端不再把 key 持久化到 settings.json，非活跃 provider 也没有 env 兜底 —— 所以
// 「按 provider 触发、且需要 key」的命令（set_provider / switch_model / list_models /
// provider_billing）都随命令带 key。
// 语义：不带 api_key 字段 = 不动；带字符串 = 写入（空串 = 显式清除）。非字符串忽略。
func (pc *providerConfig) applyPayloadKey(payload map[string]any, provider string) {
	if provider == "" {
		return
	}
	raw, ok := payload["api_key"]
	if !ok {
		return
	}
	if key, isStr := raw.(string); isStr {
		pc.setKey(provider, key)
	}
}

func (pc *providerConfig) setCompat(name string, compat provider.OpenAICompatCapabilities) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if validProviderName(name) {
		pc.compat[name] = compat
	}
}

func parseCompatCapabilities(raw map[string]any) provider.OpenAICompatCapabilities {
	b, _ := json.Marshal(raw)
	var c provider.OpenAICompatCapabilities
	_ = json.Unmarshal(b, &c)
	return c
}

func (pc *providerConfig) providerName() string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.active
}

// isOpenCodeGateway 判定当前活跃 provider 是否走 OpenCode Go 网关
// （baseURL 域名含 opencode.ai）：该网关把 chat/completions 转发给上游思考模型
// （deepseek/glm/qwen/minimax…），全部要求 assistant 的 reasoning_content 原样回传，
// 缺失即 400 "The reasoning_content in the thinking mode must be passed back to the API"。
// 因此 buildLoop 对 opencode 网关强制 RetainReasoning=true（覆盖按模型名自动判断）。
func (pc *providerConfig) isOpenCodeGateway() bool {
	return pc.isOpenCodeGatewayFor(pc.providerName())
}

// isOpenCodeGatewayFor 指定 provider 是否走 OpenCode Go 网关（显式 provider 装配用：
// voice.llm 让语音会话的 provider ≠ 全局 active 时，仍按该会话真正的 provider 判定）。
func (pc *providerConfig) isOpenCodeGatewayFor(prov string) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if prov == "" {
		prov = pc.active
	}
	u := strings.ToLower(pc.baseURL[prov])
	return strings.Contains(u, "opencode.ai")
}

// DeepSeek 自家采样默认（宿主决策 2026-08）：构造会话 loop 时显式传入，让 DeepSeek
// 未显式指定采样参数时按 top_p=0.95 / temperature=1.0 发请求；OpenAI 保持厂商默认（不传）。
// 注意：DeepSeek 思考模式下这两个参数会被忽略（文档口径：设置不报错但不生效）。
const (
	deepseekDefaultTemperature = 1.0
	deepseekDefaultTopP        = 0.95
)

// samplingDefaults 当前活跃 provider 的采样默认（历史入口，等价 samplingDefaultsFor(providerName())）。
func (pc *providerConfig) samplingDefaults() (temperature, topP *float64) {
	return pc.samplingDefaultsFor(pc.providerName())
}

// samplingDefaultsFor 指定 provider 的采样默认（temperature/topP；nil = 厂商默认）。
//
// Hub 必须用这个而不是 samplingDefaults()：后者读全局 active，A=DeepSeek、B=Anthropic
// 同时跑时会把 A 的采样参数发给 B（方案 §6.2.1 的采样默认必须按**显式 provider**取）。
func (pc *providerConfig) samplingDefaultsFor(provider string) (temperature, topP *float64) {
	if provider != "deepseek" {
		return nil, nil
	}
	t, p := deepseekDefaultTemperature, deepseekDefaultTopP
	return &t, &p
}

// keyLocked 取某 provider 的 key：运行中 set_provider / switch_model 写入的内存值优先；
// 其次内置五卡的既定 env（boot 时 Electron 只注入**活跃 provider 一把** / .env）；最后自定义
// provider 的通用 env 兜底 GOCODE_KEY_<UPPER(name)>。
//
// 注意（BR-08）：env 里只有活跃 provider 的 key，**非活跃 provider 不再有 env 兜底** ——
// 切到别的 provider 时 key 随命令 payload 注入（Electron sendCommand 按 provider 取 keys.json）。
// 所以「payload 带 key」的路径必须真的落到 pc.apiKey（见 main.go CmdSwitchModel）。
func (pc *providerConfig) keyLocked(name string) string {
	// G2 修复：加锁读 pc.apiKey（newProvider 可能在 runLoop goroutine 并发读，
	// 与 set_provider 主线程写存在竞争窗口；-race 未触发只因实际串行）。
	pc.mu.Lock()
	k := pc.apiKey[name]
	pc.mu.Unlock()
	if k != "" {
		return k
	}
	// 预设声明的 env_keys（providers.json 单一事实源；MINIMAX_API_KEY 等）——
	// 与 loadProviderConfig 同一口径，进程内 env 变化也能生效（billing/list_models/
	// newProvider 全走这里）。按声明顺序取第一个非空：kimi = KIMI_API_KEY → MOONSHOT_API_KEY。
	if preset := pc.presetFor(name); preset != nil {
		for _, env := range preset.EnvKeys {
			if v := strings.TrimSpace(os.Getenv(env)); v != "" {
				return v
			}
		}
	}
	switch name {
	case "openai":
		return strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
	case "opencode":
		return strings.TrimSpace(os.Getenv("OPENCODE_API_KEY"))
	case "kimi":
		if v := strings.TrimSpace(os.Getenv("KIMI_API_KEY")); v != "" {
			return v
		}
		return strings.TrimSpace(os.Getenv("MOONSHOT_API_KEY"))
	case "zhipu":
		return strings.TrimSpace(os.Getenv("ZHIPUAI_API_KEY"))
	}
	if v := strings.TrimSpace(os.Getenv("DEEPSEEK_API_TOKEN")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("GOCODE_KEY_" + strings.ToUpper(name)))
}

// presetFor 解析 provider 名对应的预设：
//  1. id 精确命中（内置预设）；
//  2. base_url host 反查（用户把同一家加第二次 → minimax-token-plan2 / opencode2；
//     或自定义 id 指向同一端点）。凭证只按同一声明/同一 host 解析，不会串到别家。
//
// 不持锁调用 keyLocked 的那把锁（这里自己取一次、只读 baseURL）。
func (pc *providerConfig) presetFor(name string) *provider.ProviderPreset {
	if p := provider.FindProviderPreset(name); p != nil {
		return p
	}
	pc.mu.Lock()
	base := pc.baseURL[name]
	pc.mu.Unlock()
	pid, ok := provider.ProviderIDForBaseURL(base)
	if !ok {
		return nil
	}
	return provider.FindProviderPreset(pid)
}

// setProtocol 设置某 provider 的接入协议（set_provider 热切换；payload 兜底 settings.json 落盘时序）。
// 仅接受合法值：responses/anthropic 显式记录；其余归 chat_completions。非法值由 newProvider 拒绝构造。
func (pc *providerConfig) setProtocol(name, protocol string) {
	if !validProviderName(name) || protocol == "" {
		return
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	switch protocol {
	case protocolResponses, protocolAnthropic:
		pc.protocol[name] = protocol
	default:
		pc.protocol[name] = protocolChatCompletions
	}
}

// setAuthType 设置某 provider 的鉴权方式（oauth_login / set_provider 热切换）。
// 合法值 "api_key" | "oauth"；其余忽略。
func (pc *providerConfig) setAuthType(name, authType string) {
	if !validProviderName(name) {
		return
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	switch authType {
	case "oauth":
		pc.authType[name] = "oauth"
	case "api_key":
		pc.authType[name] = "api_key"
	}
}

// authTypeOf 取某 provider 的鉴权方式（缺省 api_key）。
func (pc *providerConfig) authTypeOf(name string) string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.authType[name] == "oauth" {
		return "oauth"
	}
	return "api_key"
}

// oauthFlowOf 取某 provider 的 OAuth flow（懒构造；无 OAuth 支持返回 nil）。
func (pc *providerConfig) oauthFlowOf(name string) auth.Flow {
	pc.mu.Lock()
	if f, ok := pc.oauthFlow[name]; ok {
		pc.mu.Unlock()
		return f
	}
	pc.mu.Unlock()

	// 锁外查预设（只读，无锁安全）
	preset := provider.FindProviderPreset(name)
	if preset == nil || preset.OAuth == nil {
		pc.mu.Lock()
		pc.oauthFlow[name] = nil // 负缓存
		pc.mu.Unlock()
		return nil
	}
	f, err := oauth.NewFlow(preset.OAuth.Flow)
	if err != nil {
		pc.mu.Lock()
		pc.oauthFlow[name] = nil
		pc.mu.Unlock()
		return nil
	}
	pc.mu.Lock()
	pc.oauthFlow[name] = f
	pc.mu.Unlock()
	return f
}

// oauthTransportOf 取某 provider 的 OAuth 注入 transport（懒构造；无 OAuth 支持返回 nil）。
// transport 把 access token 注入 HTTP 头（Bearer / Copilot 专用头），三协议子包零改动。
func (pc *providerConfig) oauthTransportOf(name string) *auth.Transport {
	pc.mu.Lock()
	if tr, ok := pc.oauthTrans[name]; ok {
		pc.mu.Unlock()
		return tr
	}
	pc.mu.Unlock()

	flow := pc.oauthFlowOf(name)
	if flow == nil {
		return nil
	}
	tr := auth.NewTransport(pc.oauthStore, flow, name, nil)
	pc.mu.Lock()
	pc.oauthTrans[name] = tr
	pc.mu.Unlock()
	return tr
}

// oauthLoggedIn 某 provider 是否已 OAuth 登录（有有效凭证）。
func (pc *providerConfig) oauthLoggedIn(name string) bool {
	cred, err := pc.oauthStore.Read(name)
	return err == nil && cred != nil && cred.Valid()
}

// providerLLMHTTPClient 统一 LLM HTTP client：ResponseHeaderTimeout = **次级兜底**
// （策略本体是 agents 层的首字预算 30s，见 agents.Config.FirstChunkTimeout —— 那个
// 计时覆盖「请求发出 → 首个 provider 事件」，且首个事件到达即解除）。
// 本层 60s 只在「等响应头」这一段生效（拿不到响应头时兜底；比首字预算宽，正常情况下
// 不会先触发，留着防 provider 侧把事件吞掉的情形）。响应头到达后流式进行中不再计时
// （长 reasoning/生成不受限）。三协议（chat-completions / responses / anthropic）全部
// 经此 client 发请求。注意：不做 client.Timeout（那是整请求总时限，会误杀健康长流式）。
const llmFirstPacketTimeout = 60 * time.Second

func llmHTTPClient(base http.RoundTripper) *http.Client {
	if base == nil {
		base = http.DefaultTransport
	}
	// 只对 *http.Transport 克隆并设 ResponseHeaderTimeout；自定义 RoundTripper
	//（OAuth/mock/日志包装）原样保留 —— 其自身超时语义由实现决定。
	if tr, ok := base.(*http.Transport); ok {
		clone := tr.Clone()
		if clone.ResponseHeaderTimeout <= 0 || clone.ResponseHeaderTimeout > llmFirstPacketTimeout {
			clone.ResponseHeaderTimeout = llmFirstPacketTimeout
		}
		return &http.Client{Transport: clone}
	}
	return &http.Client{Transport: base}
}

// newProvider 构造某 provider（三协议分发）：chat-completions / responses / anthropic。
// 依赖注入 registry（模型元数据真实常量 + settings 覆盖）。
// OAuth 模式：access token 经 auth.Transport 注入 HTTP 层（三协议子包零改动）；
// Copilot 等动态端点由 transport 的 ToAuth.BaseURL 覆盖 baseURL。
func (pc *providerConfig) newProvider(name string) provider.Provider {
	pc.mu.Lock()
	protocol := pc.protocol[name]
	baseURL := pc.baseURL[name]
	pc.mu.Unlock()

	deps := provider.Dependencies{Registry: pc.registry}

	// OAuth 订阅登录（2026-08）：auth_type=oauth 且该 provider 支持 OAuth → transport 注入
	oauthMode := pc.authTypeOf(name) == "oauth" && pc.oauthFlowOf(name) != nil
	apiKey := pc.keyLocked(name)
	if oauthMode {
		if tr := pc.oauthTransportOf(name); tr != nil {
			deps.HTTPClient = llmHTTPClient(tr)
		}
		// OAuth 模式：key 由 transport 注入（Bearer/Copilot 头），构造时传空避免 SDK
		// 侧重复 Authorization；OpenRouter（KeyInstead）除外——其登录产物就是 api_key。
		preset := provider.FindProviderPreset(name)
		if preset == nil || preset.OAuth == nil || !preset.OAuth.KeyInstead {
			apiKey = ""
		}
		// 动态 baseURL（Copilot proxy-ep）：从已存凭证解析，覆盖 settings 配置
		if cred, err := pc.oauthStore.Read(name); err == nil && cred != nil && cred.Valid() {
			if flow := pc.oauthFlowOf(name); flow != nil {
				if ma, aerr := flow.ToAuth(cred); aerr == nil && ma.BaseURL != "" {
					baseURL = ma.BaseURL
				}
			}
		}
	}

	// 非 OAuth：默认走 llmHTTPClient（含 ResponseHeaderTimeout 首包超时）。
	// OAuth 分支上面已设 deps.HTTPClient（同样带首包超时）。
	if deps.HTTPClient == nil {
		deps.HTTPClient = llmHTTPClient(nil)
	}

	proto, err := provider.ParseProtocol(protocol)
	if err != nil {
		// 非法协议（settings.json 手改/旧配置残留）：拒绝构造，返回占位 provider
		// 让上层 LLM 请求报错提示，而不是静默当 chat-completions（问题十六）。
		return provider.UnsupportedProtocolProvider(err)
	}
	switch proto {
	case provider.ProtocolAnthropic:
		// Anthropic Messages（T5 已实现）：依赖注入 registry（bridge 直接调子包，避免根包循环依赖）
		return anthropic.NewAnthropicProvider(deps, baseURL, apiKey)
	case provider.ProtocolResponses:
		// OpenAI Responses（T6 已实现）：依赖注入 registry
		return responses.NewResponsesProvider(deps, baseURL, apiKey)
	default:
		// chat-completions：依赖注入 registry（模型元数据真实常量 + settings 覆盖）
		return provider.NewOpenAIProviderWithDeps(deps, baseURL, apiKey, pc.compat[name])
	}
}

// activeProvider 构造当前活跃 provider（主 loop / 子 agent loop 共用）
func (pc *providerConfig) activeProvider() provider.Provider {
	pc.mu.Lock()
	name := pc.active
	pc.mu.Unlock()
	return pc.newProvider(name)
}

func (pc *providerConfig) defaultModel() string {
	pc.mu.Lock()
	active := pc.active
	pc.mu.Unlock()
	return pc.defaultModelIn(active)
}

// defaultModelIn 某 provider 的默认模型（与 defaultModel 同规则，但按显式 provider 解析）。
// 全局语音会话的 voice.llm 只指定 provider 时用它补齐 model，不读全局 active。
func (pc *providerConfig) defaultModelIn(prov string) string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if prov == "" {
		prov = pc.active
	}
	if prov == "deepseek" {
		return "deepseek-v4-flash-vision-exp"
	}
	// 其余 provider：取配置模型列表排序首个（与前端 defaultModelFor 一致）
	if keys := sortedModelKeys(pc.models[prov]); len(keys) > 0 {
		return keys[0]
	}
	switch prov {
	case "openai":
		return "gpt-4o"
	case "kimi":
		return "kimi-k2.6"
	case "zhipu":
		return "glm-4.6"
	}
	return "deepseek-v4-flash-vision-exp"
}

// sortedModelKeys 模型 map 的 key 升序（defaultModel 取首个用）。
func sortedModelKeys(models map[string]int64) []string {
	if len(models) == 0 {
		return nil
	}
	keys := make([]string, 0, len(models))
	for k := range models {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// windowFor 某模型上下文窗口（按活跃 Provider 取表）。兼容保留：新代码请用
// windowForIn 显式指定 Provider（问题六：跨 Provider 会话不得随 active 漂移）。
func (pc *providerConfig) windowFor(name string) int64 {
	return pc.windowForIn(pc.active, name)
}

// windowForIn 某模型在某 Provider 下的上下文窗口：
// 注册表唯一事实源（settings 显式配置经 syncRegistry/setModels Override 注入）> 默认窗口。
// 注册表 nil（测试直接构造 providerConfig）时回退旁路表（models map）。
func (pc *providerConfig) windowForIn(prov, name string) int64 {
	// settings 读取在锁外（文件 I/O 不持 pc.mu）；窗口本身按注册表/旁路表取。
	// 预算**只认用户显式配置**（agent.context_budget_tokens）：缺省 = 不设上限，
	// 用模型真实窗口。不得按 Provider 猜一个默认预算 —— 那会让 UI 里的
	// 「1M 上下文」与 harness 实际窗口（128k）对不上，看起来就是能力被偷偷砍了。
	budget := loadAgentSettings().contextBudgetTokens()

	pc.mu.Lock()
	defer pc.mu.Unlock()
	w := int64(0)
	if pc.registry != nil {
		if w = pc.registry.ContextWindowFor(prov, name); w <= 0 {
			w = defaultContextWindow
		}
	} else if v, ok := pc.models[prov][name]; ok && v > 0 {
		w = v
	} else {
		w = defaultContextWindow
	}
	if budget > 0 && w > budget {
		return budget // 软上限：模型仍支持更大窗口，但本 harness 按预算压缩
	}
	return w
}

// maxTokensFor 某模型单次输出上限：设置里显式配置优先；否则已知模型官方默认；
// 兜底 defaultMaxTokens。构造 loop 时 WithMaxTokens 取值来源（随模型切换变化）。
// 兼容保留：新代码请用 maxTokensForIn 显式指定 Provider。
func (pc *providerConfig) maxTokensFor(name string) int64 {
	return pc.maxTokensForIn(pc.active, name)
}

// maxTokensForIn 某模型在某 Provider 下的单次输出上限：
// 注册表唯一事实源（settings 显式配置经 syncRegistry/setMaxTokens Override 注入）> 默认 8192。
// 注册表 nil（测试直接构造 providerConfig）时回退旁路表（maxTokens map）。
func (pc *providerConfig) maxTokensForIn(prov, name string) int64 {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.registry != nil {
		if v := pc.registry.MaxTokensDefaultFor(prov, name); v > 0 {
			return v
		}
	} else if v, ok := pc.maxTokens[prov][name]; ok && v > 0 {
		return v
	}
	return defaultMaxTokens
}

// setUsageIncl 设置某 provider 的 usage 口径标注（nil = 清除 → 回自动判定）。
// settings.json 的持久化由前端 saveProvider 负责（与 auth_type 同范式）；本方法只做
// 内存 + 注册表热应用（下一轮请求即生效，不依赖落盘时序）。
func (pc *providerConfig) setUsageIncl(name string, inclusive *bool) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !validProviderName(name) {
		return
	}
	if inclusive == nil {
		delete(pc.usageIncl, name)
	} else {
		pc.usageIncl[name] = *inclusive
	}
	pc.overrideRegistryLocked(name)
}

// setCacheTTL1h 设置某 provider 的缓存 TTL 标注（nil = 清除 → 回端点默认）。
// 与 setUsageIncl 同范式：只做内存 + 注册表热应用，settings 持久化由前端 saveProvider 负责。
func (pc *providerConfig) setCacheTTL1h(name string, oneHour *bool) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !validProviderName(name) {
		return
	}
	if oneHour == nil {
		delete(pc.cacheTTL, name)
	} else {
		pc.cacheTTL[name] = *oneHour
	}
	pc.overrideRegistryLocked(name)
}

// cacheTTL1hOf 某 provider 的缓存 TTL 标注（第二返回值 = 是否已标注）。
func (pc *providerConfig) cacheTTL1hOf(name string) (bool, bool) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	v, ok := pc.cacheTTL[name]
	return v, ok
}

// usageInclOf 某 provider 的 usage 口径标注（第二返回值 = 是否已标注）。
func (pc *providerConfig) usageInclOf(name string) (bool, bool) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	v, ok := pc.usageIncl[name]
	return v, ok
}

// setMaxTokens 设置某 provider 的模型 max_tokens map（set_provider 命令热切换，避免
// 依赖 settings.json 落盘时序）。同时同步注册表（唯一事实源：windowForIn/maxTokensForIn
// 只查注册表，见 syncRegistry 同源逻辑）。
func (pc *providerConfig) setMaxTokens(name string, tokens map[string]int64) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if validProviderName(name) {
		pc.maxTokens[name] = tokens
		pc.overrideRegistryLocked(name)
	}
}

// setModels 设置某 provider 的模型窗口 map（set_provider 命令热切换，避免依赖
// settings.json 落盘时序——窗口改动即时生效）。同时同步注册表（唯一事实源）。
func (pc *providerConfig) setModels(name string, models map[string]int64) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if validProviderName(name) {
		pc.models[name] = models
		pc.overrideRegistryLocked(name)
	}
}

// setPrices 设置某 provider 的每模型价表覆盖（set_provider 命令热切换解析 prices payload；
// USD/1M tokens）。价表数据不入 providerConfig 旁路表——整表替换 userPriceTable
// （与内置 priceTable 分离：删除覆盖 = 表内无该模型），再 overrideRegistryLocked 注入
// 注册表 info.Cost，使事件层（FillUsageCost 走 registry.PriceFor）与宿主层
// （costUsd 走 priceFor：用户价优先）一致。调用方须先 loadSettings 落盘
// （set_provider 已保证落盘在前，payload 兜底时序）。
func (pc *providerConfig) setPrices(name string, prices map[string]provider.ModelPrice) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if !validProviderName(name) {
		return
	}
	setUserPrice(name, prices)
	pc.overrideRegistryLocked(name)
}

// setInputTypes 设置某 provider 的 input_types（set_provider 热切换解析 input_types payload；
// 前端 Provider 面板逐模型勾选图片 → ["text","image"]）。同时同步注册表（唯一事实源）。
func (pc *providerConfig) setInputTypes(name string, types map[string][]string) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if validProviderName(name) {
		pc.inputTypes[name] = types
		pc.overrideRegistryLocked(name)
	}
}

// seedEndpointPricesFromCache 用价格快照回灌注册表（仅当内存为空）。
//
// 两条快照各归各位：端点自报价进 endpointPrices（优先、含分时规则），目录进
// directoryPrices（补阶梯/思考价）。**不混存**：目录价不能冒充端点自报价 ——
// 优先级不同（手填 > 端点 > 目录），且目录价可能是为另一个产品线准备的。
// 端点指纹不符（用户换了 base_url）→ 丢弃：同名 provider 换了端点就是另一件事。
func (pc *providerConfig) seedEndpointPricesFromCache() {
	entries := loadPriceCache().Entries
	if len(entries) == 0 {
		return
	}
	pc.mu.Lock()
	bases := make(map[string]string, len(pc.baseURL))
	for name, u := range pc.baseURL {
		bases[name] = u
	}
	pc.mu.Unlock()

	seeded := map[string]map[string]provider.ModelPrice{}
	seededDir := map[string]map[string]provider.ModelPrice{}
	for name, e := range entries {
		base := bases[name]
		if base == "" {
			continue
		}
		if e.Endpoint != "" && normalizeEndpoint(base) != e.Endpoint {
			continue // 换了端点：旧快照不适用
		}
		if e.SelfReport != nil && len(e.SelfReport.Prices) > 0 {
			seeded[name] = e.SelfReport.Prices
		}
		if e.Directory != nil && len(e.Directory.Prices) > 0 {
			seededDir[name] = e.Directory.Prices
		}
	}
	if len(seeded) == 0 && len(seededDir) == 0 {
		return
	}
	pc.mu.Lock()
	if pc.endpointPrices == nil {
		pc.endpointPrices = map[string]map[string]provider.ModelPrice{}
	}
	if pc.directoryPrices == nil {
		pc.directoryPrices = map[string]map[string]provider.ModelPrice{}
	}
	for name, prices := range seeded {
		if len(pc.endpointPrices[name]) > 0 {
			continue // 本会话已经拉过（更新）→ 不回退到快照
		}
		pc.endpointPrices[name] = prices
	}
	for name, prices := range seededDir {
		if len(pc.directoryPrices[name]) > 0 {
			continue
		}
		pc.directoryPrices[name] = prices
	}
	pc.mu.Unlock()
	pc.syncRegistry()
}

// syncRegistry 把 settings 的窗口/上限/价表/input_types 覆盖注入注册表（用户配置 > 内置常量）。
// 语义：以注册表内置真实数据为基底，只覆盖用户显式设置的字段（merge，不抹掉内置能力）。
// 调用点：loadProviderConfig（启动）+ set_provider / reload_settings（热更新）。
func (pc *providerConfig) syncRegistry() {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	if pc.registry == nil {
		pc.registry = provider.NewRegistry() // 零值构造兜底（测试直接 new providerConfig）
	}
	for name := range pc.baseURL {
		pc.overrideRegistryLocked(name)
	}
}

// overrideRegistryLocked 把某 provider 的旁路表（models/maxTokens/inputTypes）覆盖注入注册表。
// 必须在 pc.mu 持锁下调用（setModels/setMaxTokens/setInputTypes/syncRegistry 共用）。
// 注册表是窗口/上限/模态的唯一事实源——windowForIn/maxTokensForIn 只查注册表，
// 旁路表仅保留「模型存在性」用途（defaultModel/hasModel/providerForModel）。
// 遍历模型集合 = models ∪ maxTokens ∪ inputTypes（用户只配模态/上限但 models 表缺该
// 模型时也覆盖注册表，避免模态/上限丢失）。
func (pc *providerConfig) overrideRegistryLocked(name string) {
	if pc.registry == nil {
		pc.registry = provider.NewRegistry()
	}
	// usage 口径标注：显式配置 → 注入注册表（provider 级，先于模型级查询）；未配置 → 清除，
	// 回「协议默认 + 响应形状」判定。nil 与 false 语义不同，必须逐次同步而不是「只写不清」。
	if v, ok := pc.usageIncl[name]; ok {
		b := v
		pc.registry.SetProviderUsageInputIncludesCache(name, &b)
	} else {
		pc.registry.SetProviderUsageInputIncludesCache(name, nil)
	}
	// 缓存 TTL 标注：同语义（未配置 → 清除，回端点默认：官方 1h / 兼容 5m）。
	if v, ok := pc.cacheTTL[name]; ok {
		b := v
		pc.registry.SetProviderCacheTTL1h(name, &b)
	} else {
		pc.registry.SetProviderCacheTTL1h(name, nil)
	}
	// 收集模型集合（并集；map 无序 → 排序保证确定性）
	seen := map[string]bool{}
	for m := range pc.models[name] {
		seen[m] = true
	}
	for m := range pc.maxTokens[name] {
		seen[m] = true
	}
	for m := range pc.inputTypes[name] {
		seen[m] = true
	}
	models := make([]string, 0, len(seen))
	for m := range seen {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, model := range models {
		// 基底：内置真实数据（窗口/上限/价/推理/模态/思考能力），用户设置只覆盖对应字段。
		// 用 RegistryLookupBuiltin（跳过 override）而非 Lookup —— Lookup 优先返回上次
		// override 残留（删价格条目后基底价错误地仍是旧用户价，无法回退内置）。
		info, builtinOK := provider.RegistryLookupBuiltin(name, model)
		if !builtinOK {
			info, _ = pc.registry.Lookup(name, model) // 非内置模型（自定义 provider 手加）：兜底当前值
			// 网关别名模型（commandcode 等把上游模型以 "deepseek/..." 形式暴露）没有内置
			// 元数据：零值 Reasoning=false 会盖掉 ShouldRetainReasoning/RequiresReasoningContent
			// 的模型名兜底 —— 既不回传推理、也不补 reasoning_content 占位，上游一旦无法
			// 自补即 400（2026-09-10 command-code-2 + deepseek/deepseek-v4.1-flash 实证：
			// 工具轮缺字段 6/6 400、空格占位 200）。按名称族补全。
			if !info.Reasoning {
				info.Reasoning = provider.AutoRetainReasoning(model)
			}
			if info.Reasoning && !info.RequiresReasoningContent {
				info.RequiresReasoningContent = provider.RequiresReasoningContentByName(model)
			}
			// 端点自描述（/models 的 limit / modalities / capabilities.reasoning）：内置表里
			// 没有这个模型时，这是**唯一真实**的窗口/上限/模态来源 —— 不补就一律
			// 128000/8192，拉完还得手改（见 modelCapabilities 注释）。
			if ep, ok := pc.endpointMeta[name][model]; ok {
				if ep.ContextWindow > 0 {
					info.ContextWindow = ep.ContextWindow
				}
				if ep.MaxTokens > 0 {
					info.MaxTokens = ep.MaxTokens
				}
				if len(ep.Inputs) > 0 {
					info.Inputs = ep.Inputs
					info.SupportsImage = containsStr(ep.Inputs, "image")
				}
				if ep.Reasoning {
					info.Reasoning = true
				}
				if len(ep.ServiceTiers) > 0 {
					info.ServiceTiers = ep.ServiceTiers
				}
			}
		}
		info.Provider = name
		info.ID = model
		// 端点指纹兜底（对齐 pi detectCompat，2026-10）：内置表没有该模型的字段名时，
		// 按 provider 名 / base_url host / 模型名 vendor 前缀推断输出上限字段名。
		// 不补这一步，自定义 provider（用户在 UI 里手加端点）的模型一律发
		// max_completion_tokens —— DeepSeek 官方对该字段**静默忽略**（实测 cap=4 仍输出
		// 85 token，没有任何报错），上限形同虚设；opendesign2 这类聚合网关则因 host
		// 命中内置 opendesign 预设而直接拿到正确口径。
		if info.MaxTokensField == "" {
			info.MaxTokensField = provider.DetectMaxTokensField(name, pc.baseURL[name], model)
		}
		if window, ok := pc.models[name][model]; ok && window > 0 {
			info.ContextWindow = window
		}
		if mt, ok := pc.maxTokens[name]; ok {
			if v, ok := mt[model]; ok && v > 0 {
				info.MaxTokens = v
			}
		}
		// 价表：用户显式覆盖（priceFor 命中 userPriceTable/内置宿主表）才写 info.Cost；
		// 未覆盖时**保留基底内置价**（RegistryLookupBuiltin 已带 providers.json 真实价，
		// 不在此抹零）。修复：此前对自定义/未覆盖模型以零值 ModelInfo 整体 Override，
		// 导致注册表 Lookup 恒优先命中 override 零值 → FillUsageCost/costUsd 全 0。
		ep, hasEP := pc.endpointPrices[name][model]
		if price, ok := priceFor(name, model); ok {
			// 归属拆分：**基础价**听用户的（手填/自动补价），**条件倍率**听端点的 ——
			// 否则「自动补价写进 settings.prices」会让 priceFor 命中，把端点的分时规则
			// 一起盖掉，高峰时段又少算一半（这条通路真实存在：拉完列表就自动回填）。
			info.Cost = withEndpointRules(provider.ModelPrice{
				Input: price.Input, CacheRead: price.CacheRead, CacheWrite: price.CacheWrite, Output: price.Output,
			}, ep, hasEP)
		} else if hasEP {
			// 端点自报价（拉模型列表时带回）：比内置表权威 —— 同一 host 的多条产品线
			// 价不同（opencode /zen 0.12 vs /zen/go 0.15），只有端点自己知道自己收多少。
			info.Cost = ep
		}
		// 目录补的是端点没有的**结构**（上下文阶梯 / 思考独立价）：
		// 端点已有阶梯时端点赢；用户手填了基础价时阶梯按比例缩放（见 ScaleTiers）。
		if dir, ok := pc.directoryPrices[name][model]; ok {
			_, hasUserPrice := priceFor(name, model)
			info.Cost = withDirectoryStructure(info.Cost, dir, hasUserPrice)
		}
		// input_types（前端透传，bridge 现开始消费）：显式配置 → 覆盖 Inputs/SupportsImage；
		// 未配置 → 保持内置真实模态
		if it, ok := pc.inputTypes[name]; ok {
			if types, ok := it[model]; ok && len(types) > 0 {
				info.Inputs = types
				info.SupportsImage = containsStr(types, "image")
			}
		}
		pc.registry.Override(info)
	}
}

// modelCapabilities 返回模型能力（注册表真实数据；未知模型走默认）—— list_models 响应附带。
// 含 cost（$/M tokens 价表：内置 providers.json 价 + 用户覆盖）—— 前端价格编辑器
// 空覆盖时回显内置价（此前不返回 → UI 只能显示占位空/0，误以为"内置价丢失"）。
// 网关别名（command-code 的 "xiaomi/mimo-*"、"deepseek/…"）走 LookupAlias 兜底：
// 否则「拉取模型列表」会把上游 1M 窗口 / 128K 输出的模型填成默认窗口 / 8192 上限
// （实测：command-code 的 xiaomi 系模型拉下来全是 128000/8192），拉完还得手改。
func (pc *providerConfig) modelCapabilities(prov string, models []string) map[string]any {
	pc.mu.Lock()
	epMeta := pc.endpointMeta[prov]
	pc.mu.Unlock()
	out := map[string]any{}
	reg := pc.registry
	if reg == nil {
		reg = provider.NewRegistry()
	}
	for _, m := range models {
		ep, hasEP := epMeta[m]
		info, ok := reg.Lookup(prov, m)
		if !ok {
			info, ok = reg.LookupAlias(prov, m)
		}
		if !ok {
			// 注册表完全没有这个模型：端点自描述（若有）比 128000/8192 的默认值真实
			caps := map[string]any{
				"inputs": []string{"text"}, "context_window": defaultContextWindow, "max_tokens": defaultMaxTokens,
			}
			// 输出模态：端点声明优先，其次按模型名推测（"inferred" 要让 UI 能标出来）。
			outs, outSrc := outputsFor(provider.ModelInfo{ID: m}, provider.ModelCatalogEntry{}, false)
			if hasEP {
				outs, outSrc = outputsFor(provider.ModelInfo{ID: m}, ep, true)
			}
			caps["outputs"], caps["output_source"] = outs, outSrc
			if hasEP {
				window, maxTok, inputs := ep.ContextWindow, ep.MaxTokens, ep.Inputs
				if window <= 0 {
					window = defaultContextWindow
				}
				if maxTok <= 0 {
					maxTok = defaultMaxTokens
				}
				if len(inputs) == 0 {
					inputs = []string{"text"}
				}
				caps["inputs"], caps["context_window"], caps["max_tokens"], caps["reasoning"] = inputs, window, maxTok, ep.Reasoning
			}
			if hasEP && ep.Cost != nil {
				// 与注册表命中的分支同口径：端点自报价也可能带条件规则（分时/档位），
				// 只回显数字会让这批模型的「此刻 ×2」和规则明细一起消失。
				caps["cost"] = priceMapAt(*ep.Cost, time.Now())
				caps["cost_source"] = "endpoint"
			}
			out[m] = caps
			continue
		}
		caps := map[string]any{
			"inputs":         info.Inputs,
			"context_window": info.ContextWindow,
			"max_tokens":     info.MaxTokens,
			"reasoning":      info.Reasoning,
		}
		// 输出模态（生图入口门控）：端点自描述 > 注册表声明 > 按名字推测 > 未知。
		// 「未知」是**可见的第三态**（output_source=none），不能显示成「仅文本」。
		outs, outSrc := outputsFor(info, provider.ModelCatalogEntry{}, false)
		if hasEP {
			outs, outSrc = outputsFor(info, ep, true)
		}
		caps["outputs"], caps["output_source"] = outs, outSrc
		// 服务档位：端点/模型声明了才下发（UI 据此渲染可选值；空 = 不支持，别显示开关）
		if tiers := reg.ServiceTiersFor(prov, m); len(tiers) > 0 {
			caps["service_tiers"] = tiers
		}
		// 价：用户手填 > 端点自报价 > 注册表（内置 + 归一兜底）。带上来源，前端才能把
		// 「这个数是哪来的」说清楚 —— 只回显数字时用户无法区分 手填/端点/目录/无价。
		if p, ok := userPriceFor(prov, m); ok {
			base, rulesSource := p, provider.ModelPrice{}
			if hasEP && ep.Cost != nil {
				rulesSource = *ep.Cost
			}
			caps["cost"] = priceMapAt(withEndpointRules(base, rulesSource, hasEP && ep.Cost != nil), time.Now())
			caps["cost_source"] = "override"
		} else if hasEP && ep.Cost != nil {
			caps["cost"] = priceMapAt(*ep.Cost, time.Now())
			caps["cost_source"] = "endpoint"
		} else if usablePrice(info.Cost) {
			caps["cost"] = priceMapAt(info.Cost, time.Now())
			caps["cost_source"] = "builtin"
		}
		out[m] = caps
	}
	return out
}

// outputsFor 生效的输出模态与来源。
//
// 优先级：端点 /models 自描述 > 注册表声明（providers.json / 用户覆盖）> 按 id 推测 > 未知。
// 端点优先的理由：它才是「当下这个 key 在这个端点上」的真实能力（同一模型名经不同代理
// 可能一个能生图一个不能）。
//
// 返回的 outs **永远非 nil**（未知时是空切片）：前端拿到 null 会当成「没这个字段」，
// 而我们要的是「明确的未知」。
func outputsFor(info provider.ModelInfo, ep provider.ModelCatalogEntry, hasEP bool) ([]string, string) {
	if hasEP && len(ep.Outputs) > 0 {
		return ep.Outputs, "endpoint"
	}
	if len(info.Outputs) > 0 {
		return info.Outputs, "declared"
	}
	if inf := provider.InferOutputsFromID(info.ID); len(inf) > 0 {
		return inf, "inferred"
	}
	return []string{}, "none"
}

// priceMap ModelPrice → 前端价表形状（USD/1M tokens）。
func priceMap(p provider.ModelPrice) map[string]any {
	return map[string]any{
		"input": p.Input, "cache_read": p.CacheRead, "cache_write": p.CacheWrite, "output": p.Output,
	}
}

// priceMapAt 同 priceMap，但带**当前生效倍率**（分时/限期价）：编辑器里显示的是基础价，
// 徽标要说清「现在按 ×2 计费」，否则用户对不上账单。
func priceMapAt(p provider.ModelPrice, now time.Time) map[string]any {
	m := priceMap(p)
	if p.HasRules() {
		m["multiplier"] = p.MultiplierAt(now, "")
		m["rules"] = priceRulesPayload(p, now, "")
	}
	return m
}

// priceRulesPayload 条件规则的**明细**（展示用）：只看得到「此刻 ×2」的时候，用户没法
// 判断这个倍率什么时候会消失（分时？限期？档位？）。这里把规则本身下发，让编辑器能写出
// 「工作日 01:00–04:00 / 06:00–10:00 UTC ×2」而不只是一个数字。
//
// active 只对**倍率**规则有意义（分时/限期/档位在「此刻」就有确定结论）；阶梯规则取决于
// 本次请求的输入规模，不在这个字段里下结论 —— 交给 UI 显示阈值，别让它假装知道。
func priceRulesPayload(p provider.ModelPrice, now time.Time, tier string) []map[string]any {
	out := make([]map[string]any, 0, len(p.Rules))
	for _, r := range p.Rules {
		item := map[string]any{"match": r.Match}
		if r.Factor != 0 {
			item["factor"] = r.Factor
			item["active"] = r.Match.MatchesContext(provider.PriceContext{At: now, Tier: tier})
		}
		if r.Tier != nil {
			item["tier"] = r.Tier
		}
		out = append(out, item)
	}
	return out
}

// usablePrice 价表是否可用（至少一个分段有价；全 0 = 无价，不是免费）。
func usablePrice(p provider.ModelPrice) bool {
	return p.Input > 0 || p.Output > 0 || p.CacheRead > 0 || p.CacheWrite > 0
}

func containsStr(ss []string, s string) bool {
	for _, v := range ss {
		if v == s {
			return true
		}
	}
	return false
}

// compatServiceTiers 端点级配置的服务档位（settings.openai_compat.service_tiers）。
// 用于**不自描述**的端点（官方 OpenAI 的 /models 不带 capabilities）：没有它就不发。
func (pc *providerConfig) compatServiceTiers(prov string) []string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.compat[prov].ServiceTiers
}

// baseURLOf 某 provider 的 base_url（价表刷新按端点匹配实时价源用）。
func (pc *providerConfig) baseURLOf(name string) string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.baseURL[name]
}

// setEndpointCatalog 记录端点自描述（价 + 窗口/上限/模态），并立刻同步注册表：
// 「拉取模型列表」之后，记账（FillUsageCost）与会话成本马上按端点价走 —— 不用重启，
// 也不用再点「从价源补价」赌一次目录匹配。
func (pc *providerConfig) setEndpointCatalog(prov string, entries []provider.ModelCatalogEntry) {
	prices := map[string]provider.ModelPrice{}
	meta := map[string]provider.ModelCatalogEntry{}
	for _, e := range entries {
		if e.ID == "" {
			continue
		}
		meta[e.ID] = e
		if e.Cost != nil {
			prices[e.ID] = *e.Cost
		}
	}
	pc.mu.Lock()
	if pc.endpointPrices == nil {
		pc.endpointPrices = map[string]map[string]provider.ModelPrice{}
	}
	if pc.endpointMeta == nil {
		pc.endpointMeta = map[string]map[string]provider.ModelCatalogEntry{}
	}
	if len(prices) == 0 {
		delete(pc.endpointPrices, prov)
	} else {
		pc.endpointPrices[prov] = prices
	}
	if len(meta) == 0 {
		delete(pc.endpointMeta, prov)
	} else {
		pc.endpointMeta[prov] = meta
	}
	pc.mu.Unlock()
	pc.syncRegistry()
}

// setDirectoryPrices 记录目录价源（models.dev / openrouter）并同步注册表：
// 阶梯与思考价立刻参与计费，不用等重启。
func (pc *providerConfig) setDirectoryPrices(prov string, prices map[string]provider.ModelPrice) {
	pc.mu.Lock()
	if pc.directoryPrices == nil {
		pc.directoryPrices = map[string]map[string]provider.ModelPrice{}
	}
	if len(prices) == 0 {
		delete(pc.directoryPrices, prov)
	} else {
		pc.directoryPrices[prov] = prices
	}
	pc.mu.Unlock()
	pc.syncRegistry()
}

// endpointPricesOf 某 provider 的端点自报价副本（refresh_prices 合并整表用）。
func (pc *providerConfig) endpointPricesOf(prov string) map[string]provider.ModelPrice {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	src := pc.endpointPrices[prov]
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]provider.ModelPrice, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// endpointPricePayload 端点自报价里**与内置价不同**的部分，合并进现有手填价整表返回。
// 前端把它写回 settings.prices（与 refresh_prices 同一条持久化路径）。与内置价相同的
// 不落盘：settings.json 不该被「本来就能从内置表得到的数」占满，也不该挡住内置价更新。
func (pc *providerConfig) endpointPricePayload(prov string) map[string]provider.ModelPrice {
	pc.mu.Lock()
	ep := pc.endpointPrices[prov]
	pc.mu.Unlock()
	if len(ep) == 0 {
		return nil
	}
	out := userPrices(prov)
	if out == nil {
		out = map[string]provider.ModelPrice{}
	}
	for m, p := range ep {
		// 只落**数字**：条件倍率（Rules）属于端点快照，不属于 settings.prices ——
		// 写进后者就等于把「哪天高峰涨价」钉死成用户意志，端点改规则后旧规则还会生效。
		flat := stripRules(p)
		if base, ok := provider.RegistryLookupBuiltin(prov, m); ok && samePrice(stripRules(base.Cost), flat) {
			continue
		}
		if cur, ok := out[m]; ok && samePrice(stripRules(cur), flat) {
			continue
		}
		out[m] = flat
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// resolvedPrices 某 provider 已配置模型的生效价 + 来源（价格编辑器回显 + 徽标用）。
// 优先级与记账同序：手填（override）> 端点自报（endpoint）> 注册表内置/兜底（builtin）。
// 只用 presets/list_models 两条路回显时，自定义 provider 的价格永远是空的 —— 用户看到
// 「默认」以为价表丢了，其实记账一直在用兜底价。
func (pc *providerConfig) resolvedPrices(prov string) map[string]any {
	models := pc.configuredModels(prov)
	pc.mu.Lock()
	ep := pc.endpointPrices[prov]
	pc.mu.Unlock()
	reg := pc.registry
	if reg == nil {
		reg = provider.NewRegistry()
	}
	out := map[string]any{}
	for _, m := range models {
		var p provider.ModelPrice
		var source string
		up, hasUser := userPriceFor(prov, m)
		ep0 := ep[m]
		switch {
		case hasUser:
			p, source = up, "override"
			if ep0.Input > 0 || ep0.Output > 0 {
				p = withEndpointRules(p, ep0, true)
			}
		case ep0.Input > 0 || ep0.Output > 0:
			p, source = ep0, "endpoint"
		default:
			rp, src, ok := reg.PriceForWithSource(prov, m)
			if !ok {
				continue // 无价：不下发，前端保持「无价」语义（不虚增 0 元）
			}
			p, source = rp, src
		}
		item := priceMapAt(p, time.Now())
		item["source"] = source
		out[m] = item
	}
	return out
}

// configuredProviders 已配置的 provider（有 base_url 或 key；排序保证确定性）。
func (pc *providerConfig) configuredProviders() []string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	seen := map[string]bool{}
	for name, u := range pc.baseURL {
		if u != "" {
			seen[name] = true
		}
	}
	for name, k := range pc.apiKey {
		if k != "" {
			seen[name] = true
		}
	}
	out := make([]string, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// samePrice 两个价表是否相等（逐字段，不含条件规则 —— 要比较规则请显式 Equal）。
// 不做容差：同源同值必然逐位相等；跨源差 1e-9 也该按「不同」处理（这里判断的是
// 「要不要落盘」，不是「贵不贵」）。
func samePrice(a, b provider.ModelPrice) bool {
	return a.Input == b.Input && a.CacheRead == b.CacheRead && a.CacheWrite == b.CacheWrite && a.Output == b.Output
}

// withDirectoryStructure 把目录价源的**结构**（阶梯 / 思考独立价）叠到基础价上。
//
//   - 基础价已有 Tier 规则（端点自报的阶梯）→ 目录不覆盖：端点赢（两个价系混算会错）。
//   - 用户手填了基础价 → 阶梯按比例缩放（「我改的是单价，不改变阶梯形状」）。
//   - 其余 → 原样挂上。
func withDirectoryStructure(base, dir provider.ModelPrice, hasUserPrice bool) provider.ModelPrice {
	// 别的价源都没有（既不是内置、也没端点自报、更没手填）：目录就是基础价 ——
	// 只挂规则不挂数字会让 priceOf 判成「无价」，整个模型掉进兜底。
	if base.Input <= 0 && base.Output <= 0 && len(base.Rules) == 0 {
		return dir
	}
	if dir.Reasoning != nil && base.Reasoning == nil {
		base.Reasoning = dir.Reasoning
	}
	if len(dir.Rules) == 0 || hasTierRules(base) {
		return base
	}
	if hasUserPrice {
		base.Rules = append(base.Rules, provider.ScaleTiers(dir, base)...)
		return base
	}
	base.Rules = append(base.Rules, dir.Rules...)
	return base
}

// hasTierRules 是否已有绝对阶梯规则（端点的阶梯优先于目录）。
func hasTierRules(p provider.ModelPrice) bool {
	for _, r := range p.Rules {
		if r.Tier != nil {
			return true
		}
	}
	return false
}

// withEndpointRules 基础价 + 端点的条件倍率。
//
// 归属是刻意的：**基础价**听用户的（手填或上次自动补价），**何时加价/折扣**听端点的 ——
// 同一份 settings.prices 里不可能有分时规则，而端点每轮刷新都会给新的。基础价自带规则
// （将来的手填分时价）时以它为准。
func withEndpointRules(base, ep provider.ModelPrice, hasEP bool) provider.ModelPrice {
	if !hasEP || len(ep.Rules) == 0 || len(base.Rules) > 0 {
		return base
	}
	base.Rules = ep.Rules
	return base
}

// stripRules 去掉条件倍率，只留四段单价（落 settings.prices 用）。
func stripRules(p provider.ModelPrice) provider.ModelPrice {
	return provider.ModelPrice{Input: p.Input, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Output: p.Output}
}

// configuredModels 已配置的模型清单（provider → models 表的 key，排序）—— 价表刷新只处理
// 用户真正在用的模型，不把整个上游模型表灌进用户价表。
func (pc *providerConfig) configuredModels(name string) []string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	out := make([]string, 0, len(pc.models[name]))
	for m := range pc.models[name] {
		out = append(out, m)
	}
	sort.Strings(out) // map 遍历无序 → 排序保证确定性
	return out
}

func (pc *providerConfig) hasModel(name string) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	_, ok := pc.models[pc.active][name]
	return ok
}

// hasModelIn 某指定 Provider 下是否有该模型（switch_model 携带显式 provider 时用）。
func (pc *providerConfig) hasModelIn(prov, name string) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	_, ok := pc.models[prov][name]
	return ok
}

// providerKnown 该 provider 是否已配置（base URL / key 任一存在）。
func (pc *providerConfig) providerKnown(prov string) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return pc.baseURL[prov] != "" || pc.apiKey[prov] != ""
}

// providerHasModels 该 provider 是否配置了模型表。空表 = 本地 vLLM 等
// 尚未拉取模型列表的端点：switch_model 应 fail-open，允许用户显式指定模型。
func (pc *providerConfig) providerHasModels(prov string) bool {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return len(pc.models[prov]) > 0
}

// allowUnlistedModel 显式 provider 的空模型表是否允许指定任意模型（本地 vLLM/Ollama）。
func (pc *providerConfig) allowUnlistedModel(prov string) bool {
	return pc.providerKnown(prov) && !pc.providerHasModels(prov)
}

// providerForModel 在所有已配置 Provider 的模型表里查找该模型所属的 Provider；找不到返回空串。
// 用于让「对话窗口切模型」不受「活跃 Provider」限制：模型来自哪个 Provider 就以它为准（并自动切活跃）。
// 有多个 Provider 配置同名模型时返回第一个（排序稳定）。
func (pc *providerConfig) providerForModel(name string) string {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	keys := make([]string, 0, len(pc.models))
	for prov := range pc.models {
		keys = append(keys, prov)
	}
	sort.Strings(keys)
	for _, prov := range keys {
		if _, ok := pc.models[prov][name]; ok {
			return prov
		}
	}
	return ""
}

// listModels 拉取某 provider 的模型目录（id + 端点自描述：价 / 窗口 / 上限 / 模态）。
// 自描述字段直接来自 GET /models —— OpenCode Zen、OpenRouter 这类网关会带 cost/pricing，
// 拿到的价即该端点第一方报价（见 provider/model_catalog.go）。
func (pc *providerConfig) listModels(name string) ([]provider.ModelCatalogEntry, error) {
	pc.mu.Lock()
	base := pc.baseURL[name]
	compat := pc.compat[name]
	pc.mu.Unlock()
	// keyLocked 自带锁（G2 修复）；不能在持 pc.mu 时调用（死锁：Mutex 不可重入）
	key := pc.keyLocked(name)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// OAuth 模式：用 OAuth 鉴权拉模型（token 经 transport 注入；OpenRouter KeyInstead 走 api_key）
	if pc.authTypeOf(name) == "oauth" && pc.oauthFlowOf(name) != nil {
		if cred, err := pc.oauthStore.Read(name); err == nil && cred != nil && cred.Valid() {
			// Copilot 特殊：模型清单来自 /models 的 Copilot 专用格式（policy 过滤 + 专用头）
			if name == "github-copilot" {
				ids, err := oauth.FetchCopilotModels(ctx, cred, "")
				return catalogFromIDs(ids), err
			}
			if tr := pc.oauthTransportOf(name); tr != nil {
				client := &http.Client{Transport: tr}
				// 动态 baseURL（Copilot proxy-ep 之外；一般无需）
				url := base
				if flow := pc.oauthFlowOf(name); flow != nil {
					if ma, aerr := flow.ToAuth(cred); aerr == nil && ma.BaseURL != "" {
						url = ma.BaseURL
					}
				}
				return provider.ListModelsCatalogWithClient(ctx, client, url, "", compat)
			}
		}
		return nil, fmt.Errorf("provider %s has not completed OAuth login (sign in from Settings)", name)
	}
	if key == "" {
		return nil, fmt.Errorf("provider %s has no API key configured (set it in Settings)", name)
	}
	return provider.ListModelsCatalog(ctx, base, key, compat)
}

// catalogFromIDs 只有 id 的模型源（Copilot 专用格式）→ 目录条目（无自描述字段）。
func catalogFromIDs(ids []string) []provider.ModelCatalogEntry {
	out := make([]provider.ModelCatalogEntry, 0, len(ids))
	for _, id := range ids {
		out = append(out, provider.ModelCatalogEntry{ID: id})
	}
	return out
}

// testConnection 测试一个待配置（未保存）的 provider 连接：用给定 baseURL + key 发
// GET /models，校验端点连通 + Key 有效；10s 超时防挂死。瞬态——不写入 providerConfig。
func (pc *providerConfig) testConnection(baseURL, apiKey string) ([]string, error) {
	if apiKey == "" {
		return nil, fmt.Errorf("no API key configured (enter it in Settings first)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return provider.ListModelsWithCapabilities(ctx, baseURL, apiKey, provider.MinimalOpenAICompatCapabilities())
}
