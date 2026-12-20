package core

// FinishReason 模型本次调用的结束原因。
type FinishReason string

const (
	FinishReasonStop          FinishReason = "stop"
	FinishReasonLength        FinishReason = "length"
	FinishReasonToolCall      FinishReason = "tool_call"
	FinishReasonContentFilter FinishReason = "content_filter"
	FinishReasonAbort         FinishReason = "abort"
	FinishReasonError         FinishReason = "error"
	// FinishReasonMaxIterations 达到单次运行最大轮数护栏（MaxIterations）被截断，
	// 而非模型主动停止：任务未完成，需「继续」续跑。区别于 stop——stop 是模型
	// 自然给出最终答复结束；max_iterations 是仍在工具循环中就被护栏截断。
	FinishReasonMaxIterations FinishReason = "max_iterations"
)

// ToolCall 一次工具调用（由 LLM 发起），provider / agents / tools 共用。
type ToolCall struct {
	Id        string `json:"id"`
	Index     int64  `json:"index"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`

	// RequestId 发起该调用的请求 ID（事件自包含：工具事件可关联到具体 LLM 调用）
	RequestId string `json:"request_id,omitempty"`

	// ParentCallId 发起本次调用的外层工具调用 id（编排型工具的子调用）；空 = 顶层调用。
	//
	// 与 events.ToolContext.RunId 语义不同，不可混用：RunId 是「运行」，
	// ParentCallId 是「工具调用」—— 一次运行内可有多个顶层工具调用，
	// 各自都是自己子调用的父。用于事件归组（TUI 按 parent 嵌套渲染）
	// 与有界记录（core.NestedCallRecord）。
	ParentCallId string `json:"parent_call_id,omitempty"`

	// Depth 嵌套深度（顶层调用 = 0）。编排型工具（codemode）经 tools.ExecuteOne
	// 递归调用工具时递增。
	//
	// 与 events.ToolContext.Depth 的关系：两者必须同步，但**权威来源不同** ——
	// ToolContext.Depth 由 AgentLoop 按「运行」注入（agent_loop.go:2324），
	// 本字段按「单次运行内的工具调用嵌套」计。subagent 的 maxSpawnDepth
	// （subagent/agent_tools.go:27 = 2）管的是前者，是**独立的另一道闸**；
	// core.NestedMaxDepth 管的是后者。不接线会让脚本经 agent_spawn 绕过深度限制。
	Depth int `json:"depth,omitempty"`
}

type ToolError struct {
	Code                   string `json:"code,omitempty"`
	Changed                string `json:"changed,omitempty"` // true, false, or unknown
	Retryable              bool   `json:"retryable,omitempty"`
	RetryWithSameArguments bool   `json:"retry_with_same_arguments,omitempty"`
	NextAction             string `json:"next_action,omitempty"`
	Recovery               string `json:"recovery,omitempty"`
}

// ExecStatus 命令类工具（bash 等）的执行结局；nil = 该工具不适用/未采集。
// 存在意义：把「失败/超时/取消」从结果文本升级为结构化信号（引擎/事件/UI/指标共用），
// 同时**保留完整输出文本**（Call 不返回 error —— 否则 engine.go:659-662 会丢弃 out）。
type ExecStatus struct {
	ExitCode int  `json:"exit_code"`
	TimedOut bool `json:"timed_out,omitempty"`
	// Cwd 命令的**实际工作目录**（bash 的 cd 解析之后）。产出归属用它判断
	// 「这次调用能写到哪棵树」：工作目录之外的落盘只有在命令文本里点名时才算
	// 本 run 的（见 agents/artifacts.go 的 attributable）。空 = 未上报（非 bash /
	// 旧事件）→ 归属退回纯时间窗口。
	Cwd string `json:"cwd,omitempty"`
	// Canceled = 命令被中断（父 ctx 取消：用户中断 / 会话关闭 / 后台任务中断）而非
	// 时限到点。与 TimedOut 互斥；语义不同（取消不是命令的问题，也不该建议调大 timeout）。
	Canceled bool `json:"canceled,omitempty"`

	// Pipeline 管道各阶段的退出码（bash 工具采集；空 = 没有管道或未采集）。
	//
	// 为什么单独记：`go test ... | tail` 的整体退出码是 tail 的 0，单看 ExitCode
	// 会漏掉 build/test 阶段的失败。这里保留每一段，engine 据此在结果文本里给出
	// 逐段说明（`[exit: pipeline stage …]`）。**是否 IsError 由工具声明决定**
	// （ExecSink.ExitAsResult：bash 声明「退出码=命令结果」，脚本类工具不声明）。
	Pipeline []int `json:"pipeline_exit_codes,omitempty"`

	// Outcome 命令的归一化结局（engine 填；空 = 旧事件/非命令工具）：
	//   ok | command_failed | benign_nonzero | timeout | canceled
	//
	// 这是给指标/看板用的稳定口径：IsError 表示**这次工具调用本身是否失败**
	// （超时/取消/工具报错）；命令的非零退出是**结果**（git merge 冲突、go build
	// 失败、grep 无匹配都是结果），落在 Outcome 的 command_failed / benign_nonzero，
	// 不需要消费方再解析 Result 文本里的 [exit: …]。
	Outcome string `json:"outcome,omitempty"`
}

// ToolResult 一次工具执行结果，Id 与 ToolCall.Id 对应。
type ToolResult struct {
	Id        string
	Result    string
	IsError   bool
	ToolError *ToolError

	// Exec 命令类工具的执行结局（bash 等经 ExecSink 旁路上报；nil = 不适用）。
	// 与 IsError 的关系：TimedOut/Canceled → IsError=true；非零退出/管道段失败
	// 只在工具**未**声明 ExitAsResult 时判 IsError（bash 声明了：退出码是命令结果）。
	// 无论哪种，Result 都是**完整命令输出**（不走 error 返回，见 ExecStatus 注释）。
	Exec *ExecStatus

	// Blocks 结果的完整内容块（text + image，可选）：图片类工具（read_file 读图 /
	// 截图 / MCP image 内容）把图像随文本一起回传，模型据此「看见」画面。
	// 语义（与 Result 的关系）：
	//   - nil/空 = 纯文本结果（绝大多数工具；Result 即全部内容，向后兼容）；
	//   - 非空 = 权威内容块，首个 text 块即 Result 文本（Result 保留为文本投影，
	//     供事件日志 / UI / 截断统计使用，不重复送两个 text 块）。
	// 消费方：AgentLoop 构造 tool 消息（文本 + 图片块）；
	// provider 翻译层按协议投放（Anthropic 原生 tool_result 图片；
	// OpenAI 系 tool 角色不支持图片 → 拆成紧随的 user 消息，见 translate）。
	// 非视觉模型由 provider.DowngradeImages 降级为占位文本（同 user 消息语义）。
	Blocks []Content

	// Usage 本次执行的用量（子 agent 类工具回传子运行用量，成本传导给父结算）
	Usage Usage

	// NestedCalls 本次调用**内部**发生的嵌套调用的有界记录（仅编排型工具填充，
	// 普通工具恒为 nil）。codemode 一次调用内跑 N 次工具调用时，这里是 N 条摘要。
	//
	// 不进 transcript —— 模型只看得到 codemode 脚本自身的输出，嵌套中间结果
	// 不产生对话条目（这是 codemode 的主要收益来源，见设计文档 §1）。
	// 消费方：UI 展开显示、TUI 按 parent 归组渲染、HTML 导出。
	//
	// 计费口径：嵌套调用的 usage 由 core.NestedRecorder **独立累加**并合入本
	// 结果的 Usage；AgentLoop 的父累加路径（agent_loop.go:2370）不做改动——
	// 嵌套调用从不经过 runBatch 的返回值，不会在那里被二次累加。
	NestedCalls []NestedCallRecord

	// HostOps 本次调用**内部**发起的宿主保留操作计数（仅编排型工具填充，普通工具
	// 恒为零值）。保留操作（codemode 的 searchTools/describeTool）按定义不是工具调用，
	// 故**不进** NestedCalls —— 那一项对「纯检索脚本」恒为空，无法据此区分脚本形态。
	//
	// 消费方：宿主渲染「Codemode Search / Codemode Execute」档位（desktop/app 的
	// codemodeTier）。不进 transcript、不影响计费。
	HostOps HostOps

	// Structured 结构化结果原文（实现 tools.OutputSchemaProvider 的工具产出；
	// nil = 无结构化结果，退回文本路径）。
	//
	// 消费方：编排路径（codemode 的脚本内 tools.x(...) 拿到对象而非拼接文本，
	// 这是脚本里能做过滤/聚合的前提）。**不进模型上下文**——模型路径仍读 Result。
	// 取值时机：引擎在 Call 成功返回后读取（工具在 Call 内暂存），与 Usage/Diff 同构。
	Structured []byte
}

// ImageBlocks 返回结果中的图片块（无则 nil）。
func (r ToolResult) ImageBlocks() []Content {
	var out []Content
	for _, c := range r.Blocks {
		if c.Type == ContentTypeImage {
			out = append(out, c)
		}
	}
	return out
}

// ToolSchema 厂商无关的工具描述，由 provider 实现翻译为 SDK 格式。
type ToolSchema struct {
	Name        string
	Description string
	Parameters  any // JSON Schema 格式，由工具自行定义
}

// FileDiff 一次工具调用对单个文件的变更描述（实现了 ToolDiffProvider 的工具执行时产出：
// write/edit 类 —— 产物路径由工具的结构化 Diff 提供，
// 脚本源码与 stdout 都推不出可靠路径）。
// 宿主 UI 据此渲染 +/- 变更；经 ToolResponse.Diff 在事件层携带，不进入 LLM 上下文。
// 信息源头原则：工具执行时是唯一同时持有旧/新内容的点，宿主无法从事件推导
// （ToolResponse 不带旧内容），故由工具侧产出。
type FileDiff struct {
	Path      string `json:"path"`                // 变更文件路径（相对工作区根）
	Added     int    `json:"added"`               // 新增行数
	Removed   int    `json:"removed"`             // 删除行数
	Unified   string `json:"unified,omitempty"`   // unified diff 文本（有界，超阈值截断）
	Truncated bool   `json:"truncated,omitempty"` // 大 diff 已截断（仅保留统计）

	// Created 本次调用**创建**了该文件（此前不存在）。判定源同 FileDiff 本身：
	// 工具执行时是唯一同时持有旧/新内容的点（如 write_file 覆盖分支的 lock==nil）。
	// 不能用 Removed==0 推断——向既有文件纯插入内容（加一个函数）同样是 +N -0。
	// 消费方：Artifact.Kind（新建/修改徽标）。不影响既有 UI 渲染。
	Created bool `json:"created,omitempty"`

	// Size / Lines / SHA256 落盘后的事实（产物汇总用，见 Artifact）。
	// 由工具从**内存中的最终内容**算出——写的那一刻工具已持有完整新内容，
	// 故零额外 IO（不读磁盘）。Size=字节数；Lines=换行数（二进制为 0）；
	// SHA256=内容指纹（前 16 字节 hex，超 maxHashBytes 为空）。
	// 注意：对既有文件做 append 时 content 仅为增量，Size/Lines 留空（语义见工具侧）。
	Size   int64  `json:"size,omitempty"`
	Lines  int64  `json:"lines,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
}

// Artifact 一个产出文件（本轮运行中由 write/edit 类工具创建或修改）。
//
// 与 FileDiff 的关系：FileDiff 描述「单次工具调用对单个文件的变更」；
// Artifact 是「整轮运行的成果汇总」——同路径多次编辑合并为一条
// （± 行数累加；size/lines/指纹取最后一次，代表最终落盘状态）。
// 两者同源（都出自工具执行点），消费方不同：FileDiff 喂行内 diff 渲染，
// Artifact 喂运行结束后的产出卡片（对标云端产品的 artifacts 卡片）。
//
// 生命周期：per-Run 采集（agents 层）→ 随 AgentEnd 事件发给宿主 → 宿主渲染。
// 不进入 LLM 上下文（同 FileDiff：给宿主看的，模型看不到）。
type Artifact struct {
	// Name 文件名（basename）。冗余存一份，避免客户端做路径解析
	//（分隔符差异、Windows 反斜杠等）。
	Name string `json:"name"`

	// Path 展示路径：工作区内 → 工作区相对路径（如 out/data.csv）；
	// 工作区外 → 绝对路径（write_file 支持绝对路径）。
	// 客户端按「以 / 开头即绝对」的既有约定还原绝对路径（本地客户端直接用）。
	Path string `json:"path"`

	// Kind created（本次运行首次创建）| modified（修改既有文件）。见 ArtifactKind*。
	Kind string `json:"kind"`

	// Added/Removed 本路径累计 +/− 行数（同路径多次编辑求和）——diff 汇总，
	// 用户据此一眼看出改动规模。
	Added   int `json:"added,omitempty"`
	Removed int `json:"removed,omitempty"`

	// Size 落盘字节数；Lines 文本行数（二进制为 0）。
	// 由工具从内存中的最终内容算出（零额外 IO）。对既有文件的 append 为空。
	Size  int64 `json:"size,omitempty"`
	Lines int64 `json:"lines,omitempty"`

	// SHA256 内容指纹（前 16 字节 hex，128 bit）。用途：
	//  1) 同内容去重（两个路径内容一致时宿主标注「与 X 相同」）；
	//  2) 变更判定（重放/恢复时对比历史指纹，判断产物是否又被改过）。
	// 超 maxArtifactHashBytes 的大文件为空（哈希收益低、CPU 成本高）。
	SHA256 string `json:"sha256,omitempty"`
}

// Artifact.Kind 取值。
const (
	ArtifactKindCreated  = "created"
	ArtifactKindModified = "modified"
)

// Usage 单轮模型调用用量。语义（三协议统一）：
//   - Input = 总输入 token（含缓存命中/写入；Anthropic 协议在 provider 层归一）
//   - CacheRead / CacheWrite = 其中命中缓存/写入缓存的部分（未命中段用 CacheMiss()）
//   - Output = 总输出 token（含 Reasoning，Reasoning ⊆ Output）
//   - TotalTokens = 处理量口径 = Input + Output。**计费量当前与之同值**（四段各按自身单价
//     计费，没有不计费的 token 类），故不另立 BillableTokens 字段 —— 若未来出现免费/不计费
//     的 token 类（如某些网关的免费缓存读），两者才会分叉，届时再加字段并说明口径。
//   - Cost = 本轮实际支出金额（µUSD，provider 按价表填充）
type Usage struct {
	Input      int64
	Output     int64
	CacheRead  int64
	CacheWrite int64

	// CacheWrite1h ⊆ CacheWrite：按 1h extended TTL 写入的部分（Anthropic 专用；
	// 0 = 未知/不适用）。**仅 token 维度拆分** —— 成本侧仍按既有规则（价表 cache_write，
	// 1h 时由 provider 按 2× 输入价修正）；价格表形态变更随「分层计价统一设计」一并处理。
	CacheWrite1h int64

	Reasoning   int64
	TotalTokens int64

	// Details 模态/预测明细（仅上游提供时非 nil；纯文本轮恒 nil —— 不伪造 0）。
	// 约定见 UsageDetails：**上游不报就不填**。
	Details *UsageDetails

	// Media 媒体计量（2026-12-10，本阶段只有图像）：张数 / 像素数。
	// 与 token 是**两个计量单位**，不是四个价格维度之一 —— 一张图 1024² 与 4K 的价差
	// 是「量」的变化，不是「阶梯/时段/档位」。nil = 这一轮没有媒体产出（不伪造 0）。
	Media *MediaUsage `json:"media,omitempty"`

	// ReasoningSummarized 标记本轮 reasoning 是「摘要形态」（Anthropic display=summarized）：
	// Output/Reasoning 记的是完整思考 token 量，但流里只到摘要文本 —— 生成这些 token 的
	// 时间不在「首个流式 token 之后」的窗口里。展示层（tokens/s 分母）据此改用整轮耗时，
	// 否则分子含全部思考、分母只剩正文窗口 → 速度虚高数倍（三方协议里只有 Anthropic 会置位）。
	ReasoningSummarized bool

	// InputSemantics 本轮 Input 口径的判定来源（自证字段，取值见 UsageSemantics* 常量）。
	// 用途：端点违背所声明协议时（如 Anthropic 端点回 OpenAI 形状计数），事后能从事后
	// 数据判断「是端点错了还是本地判错了」，不必重放请求。空 = 未标注（第三方构造的
	// Usage / 旧数据）。
	InputSemantics string `json:"InputSemantics,omitempty"`

	Cost Cost
}

// Usage.InputSemantics 取值：Input 是否已含缓存命中/写入 + 该判定从哪来。
// 判定优先级（见 provider/anthropic 的三级判定）：注册表标注 > 响应自报形状 > 协议默认。
const (
	UsageSemanticsAnnotationInclusive = "annotation:inclusive" // 注册表标注：已含（OpenAI 语义）
	UsageSemanticsAnnotationExclusive = "annotation:exclusive" // 注册表标注：未含（Anthropic 语义）
	UsageSemanticsShapeInclusive      = "shape:inclusive"      // 响应形状嗅探：已含（OpenAI 形状网关）
	UsageSemanticsProtocolOpenAI      = "protocol:openai"      // chat-completions 协议默认：已含
	UsageSemanticsProtocolResponses   = "protocol:responses"   // Responses 协议默认：已含
	UsageSemanticsProtocolAnthropic   = "protocol:anthropic"   // Anthropic 协议默认：未含（总输入 = input + cache_read + cache_write）
)

// Add 值语义相加（逐段累加；Cost 一并累加）。**累加口径的唯一实现** ——
// agents.AgentContext.addUsage / session.addUsage / 压缩器累计失败尝试用量都走它，
// 避免字段新增时多处漂移。
//
// 口径标记（InputSemantics / ReasoningSummarized）不参与求和：它们是**单轮**的判定来源
// 标记，跨轮聚合后没有单一含义（展示层要看单轮就看 LLMEnd.Usage）。
func (u Usage) Add(v Usage) Usage {
	// 空轮（普通工具结果恒零值）不参与累加：否则会把上一轮的有价性 AND 成无价，
	// 让 AgentEnd.Usage.Cost.Priced 在「调用过工具」的 run 上恒 false（P2-04 复审 B1）。
	if v.emptyRound() {
		return u
	}
	u.Input += v.Input
	u.Output += v.Output
	u.CacheRead += v.CacheRead
	u.CacheWrite += v.CacheWrite
	u.CacheWrite1h += v.CacheWrite1h
	u.Reasoning += v.Reasoning
	u.TotalTokens += v.TotalTokens
	u.Details = addDetails(u.Details, v.Details)
	u.Media = addMediaUsage(u.Media, v.Media)
	u.Cost = u.Cost.Add(v.Cost)
	return u
}

// emptyRound 是否真空轮：无 token、无成本、无来源、无明细。有 token 但无价
// （Source=none/explicit_zero）不是空轮，仍须参与 AND 以保持「未知 ≠ 0」。
func (u Usage) emptyRound() bool {
	return u.IsZero() && !u.Cost.Priced && u.Cost.Source == "" && u.Details == nil
}

// addDetails 明细相加：两边都 nil → nil（保持「没有信息」而不是伪造一个全 0 结构）。
func addDetails(a, b *UsageDetails) *UsageDetails {
	if a == nil && b == nil {
		return nil
	}
	var out UsageDetails
	if a != nil {
		out = *a
	}
	if b != nil {
		out.InputAudio += b.InputAudio
		out.OutputAudio += b.OutputAudio
		out.InputImage += b.InputImage
		out.PredictionAccepted += b.PredictionAccepted
		out.PredictionRejected += b.PredictionRejected
	}
	return &out
}

// Add 成本逐段相加（**只加数值段**）。
// Priced/Source 是单轮口径标记：跨轮聚合后无法用单一值表达（一轮有价一轮无价），
// 因此聚合结果恒为零值 —— 需要「这一笔有没有价」看单轮 Usage.Cost（metrics 按行统计）。
func (c Cost) Add(v Cost) Cost {
	empty := c.Input == 0 && c.Output == 0 && c.Reasoning == 0 && c.CacheRead == 0 &&
		c.CacheWrite == 0 && c.Media == 0 && c.Total == 0 && c.ListTotal == 0 &&
		!c.Priced && c.Source == ""
	if empty {
		return v // 首次累加：保留 Priced/Source（零值 AND 会把有价抹成无价）
	}
	// 跨轮聚合的有价性：所有轮次都有价才是有价；来源一致才保留 Source。
	priced := c.Priced && v.Priced
	source := c.Source
	if source != v.Source {
		source = ""
	}
	c.Input += v.Input
	c.Output += v.Output
	c.Reasoning += v.Reasoning
	c.CacheRead += v.CacheRead
	c.CacheWrite += v.CacheWrite
	c.Media += v.Media
	c.Total += v.Total
	c.ListTotal += v.ListTotal
	c.Priced = priced
	c.Source = source
	return c
}

// MediaUsage 媒体计量（本阶段只有图像）。
//
// 约定与 UsageDetails 一致：**上游不报就不填**。nil 表示「这一轮没有媒体产出」，
// 不是「产出了 0 张」——两者在展示与计价上完全不同（后者是错误）。
type MediaUsage struct {
	// Images 张数。
	Images int64
	// ImagePixels 像素总数（不是百万像素：除法留在计价处，避免这里先丢精度）。
	// 上游不报尺寸时为 0（计价按张数兜底，不猜）。
	ImagePixels int64
}

// isZero 无媒体计量（nil 或全 0 都算）。
func (m *MediaUsage) isZero() bool {
	return m == nil || (m.Images == 0 && m.ImagePixels == 0)
}

// addMediaUsage 相加：两边都 nil → nil（保持「没有信息」而不是伪造全 0 结构）。
func addMediaUsage(a, b *MediaUsage) *MediaUsage {
	if a == nil && b == nil {
		return nil
	}
	var out MediaUsage
	if a != nil {
		out = *a
	}
	if b != nil {
		out.Images += b.Images
		out.ImagePixels += b.ImagePixels
	}
	return &out
}

// UsageDetails 上游 usage 明细里本 Harness 建模的附加维度（2026-09-23 补齐）。
//
// 约定：**上游不报就不填** —— nil（或字段 0）表示「没有这个信息」，不表示「0 个 token」。
// 例：图片输入 token 当前 SDK 不上报，InputImage 恒 0（字段留给会报的网关/后续 SDK）。
// 只建模「会影响成本归因」的维度，不做上游字段全集搬运。
type UsageDetails struct {
	InputAudio         int64 // 输入音频 token（OpenAI prompt_tokens_details.audio_tokens）
	OutputAudio        int64 // 输出音频 token（completion_tokens_details.audio_tokens）
	InputImage         int64 // 输入图片 token（当前 SDK 不上报 → 恒 0）
	PredictionAccepted int64 // 预测输出被采纳（accepted_prediction_tokens，按输出价计费）
	PredictionRejected int64 // 预测输出被拒（rejected_prediction_tokens，通常不计费）
}

// EffectiveInput 用于展示/累加的**总输入** token。
//
// 正常记录里 Input 已经符合契约（含缓存命中/写入，Anthropic 协议在 provider 层归一）。
// 但历史记录在端点计数形状误判（显式标注「已含缓存」而端点其实返回未命中段）时，
// 会出现 CacheRead+CacheWrite > Input 的不可能行。对这类行把缓存量补回，保证命中率
// 与上下文占用不再超过 100%；正常行原样返回（幂等）。
func (u Usage) EffectiveInput() int64 {
	cache := u.CacheRead + u.CacheWrite
	if u.Input < cache {
		return u.Input + cache
	}
	return u.Input
}

// CacheMiss 未命中缓存的输入 token（= EffectiveInput - CacheRead - CacheWrite，下限 0）。
// 这是成本里按**全价**计费的那一段，也是「本轮新读入的上下文」量 —— 此前 provider 与
// bridge 各自手算一遍，现收进这里（口径唯一）。正常记录即 Input - CacheRead - CacheWrite；
// 历史坏行（CacheRead+CacheWrite > Input）用 EffectiveInput 补回，miss = 原始未命中段。
func (u Usage) CacheMiss() int64 {
	miss := u.EffectiveInput() - u.CacheRead - u.CacheWrite
	if miss < 0 {
		return 0
	}
	return miss
}

// IsZero 是否无任何用量/成本（宿主据此决定是否携带 usage 字段：全零 = 无信息，
// 带出去只会多一个空白展示位，如不花模型钱的普通后台工具任务）。
// 只比数值段：Priced/Source/InputSemantics/Details 是口径与明细标记而非用量本身 ——
// 零 token 的无价调用仍是「无用量」。
func (u Usage) IsZero() bool {
	return u.Input == 0 && u.Output == 0 && u.CacheRead == 0 && u.CacheWrite == 0 &&
		u.CacheWrite1h == 0 && u.Reasoning == 0 && u.TotalTokens == 0 &&
		u.Media.isZero() &&
		u.Cost.Input == 0 && u.Cost.Output == 0 && u.Cost.Reasoning == 0 &&
		u.Cost.CacheRead == 0 && u.Cost.CacheWrite == 0 && u.Cost.Total == 0 &&
		u.Cost.Media == 0
}

// Cost 单次 LLM 调用（每轮）的实际支出金额，单位 µUSD（1e-6 USD，int64）。
// 由 provider 层按价表（ModelPrice：每百万 token 单价）折算并填充：
//   - Input = 未命中输入 × 全价；CacheRead = 命中 × 低价；CacheWrite = 写入 × 写价；
//     Output = 输出 × 输出价；Total = 四段之和。
//   - Reasoning 是 Output 的**拆分视图**（思考部分按输出价折出），**不参与 Total 求和**
//     —— 它回答「思考花了多少钱」，与 Output 相加会双计。
//
// 逐轮累计（agents.addUsage → Session.Usage.Cost）→ 持久化（State.Cost）→
// 子 agent 回传（ToolResult.Usage）→ MaxCost 熔断（budgetExceeded）。
type Cost struct {
	Input  int64
	Output int64
	// Reasoning ⊆ Output：思考部分成本（视图，勿与 Output 相加）。
	Reasoning  int64
	CacheRead  int64
	CacheWrite int64
	Total      int64
	// Media 媒体产出的成本（µUSD，2026-12-10）。**已含在 Total 里**，单独一列是为了
	// 让报表能回答「这个月画图花了多少」。与 token 四段的关系：并列，不是子集。
	Media int64

	// Priced 是否命中**可用**价表。false = 无价 —— 此时 Cost 全 0 表示「不知道花了多少」
	// 而非「免费」，报表/展示据此把两者分开（否则静默少算：2026-09 实测 96,738 次调用
	// 仅 33.4% 有价）。
	Priced bool `json:"Priced"`
	// Source 价表来源（CostSource* 常量）。explicit_zero = 价表有条目但价全 0
	//（内置数据里 68 个模型如此，真实语义是「价源未收录/未知价」，不是免费）。
	Source string `json:"Source,omitempty"`
	// ListTotal 按**价目表**应付的金额（µUSD）：与 Total 同时存在、含义不同。
	//   - Total 是**实收**（上游自报优先）；
	//   - ListTotal 是「如果按 list price 付费」的估算。
	// 为什么需要两个：订阅/额度端点（OpenCode Zen 的 Go 计划等）每笔都回 cost=0，
	// 只剩一个 0 的话用户配的价目等于白填、报表里所有调用都「免费」。
	// 本地价目折算时两者相等（同一笔钱，没有估算/实收之分）。
	ListTotal int64 `json:"ListTotal,omitempty"`
	// Rule 本轮命中的定价规则摘要（"tier≥272000" / "×2" / "tier≥272000 + ×2"）。
	// 空 = 只用了基础价。用途：报表/UI 回答「这一笔为什么是这个价」——
	// Source 只说价从哪来，说不了用了哪一档。
	Rule string `json:"Rule,omitempty"`
}

// Cost.Source 取值。
const (
	CostSourceBuiltin      = "builtin"       // providers.json 内置价
	CostSourceOverride     = "override"      // override 表：用户手填价 / 宿主价 / 价源补价
	CostSourceExplicitZero = "explicit_zero" // 有条目但价全 0（未知价，非免费）
	CostSourceNone         = "none"          // 无条目
	// CostSourceUpstream 上游响应**自报的实收费用**（Provider 层带回，见 provider.ApplyUsageCost）。
	// 与上面几个的本质区别：那些是「本地按价表估算」，这个是「上游说实际扣了多少」—— 权威，
	// 且**不可复现**（重放同一 token 数不会再问上游要一次价）。展示/报表据此可以分开统计。
	//
	// 注意：这是唯一允许「Total > 0 而四段全 0」的来源 —— 上游通常只报总额，不拆维度，
	// 此时不伪造分摊（四段留 0，只有 Total 有意义）。
	CostSourceUpstream = "upstream"
)
