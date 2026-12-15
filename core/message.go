package core

import (
	"errors"
	"fmt"
	"strings"
)

type MessageRole string

const (
	User      MessageRole = "user"
	Tool      MessageRole = "tool"
	Assistant MessageRole = "assistant"
	System    MessageRole = "system"
)

// 内容块类型常量（Content.Type）：全栈共享，避免裸字符串散落。
const (
	ContentTypeText    = "text"    // 文本块
	ContentTypeImage   = "image"   // 图片块（URL / data URL）
	ContentTypeSummary = "summary" // 压缩摘要块（system 角色，仅内部压缩产物）
	// ContentTypeCommand 内部指令消息（命令框架，仅 session.Command 经 inbox 注入；
	// 不持久化、不送 LLM——消费点在 agents 注入段剥出，见 agents/commands.go）
	ContentTypeCommand = "command"
	// ContentTypeTaskResult 后台任务完成消息（仅 Session.PushTaskResult 注入）：
	// user 角色 + 非 text 块 —— provider 按文本翻译送 LLM（模型看到 Markdown 结果续跑），
	// collectUserTexts 只认 text 块所以不被当作「用户输入」上报。
	ContentTypeTaskResult = "task_result"
	// ContentTypeSkill 用户主动加载的技能指令块（命令框架：/技能名 与技能面板「加载」，
	// 见 agents/commands.go）：user 角色 + 非 text 块 —— provider 按文本翻译送 LLM
	//（模型据此遵循该技能，与模型 load_skill 的工具结果同构），但 collectUserContents /
	// 标题 fallback / 历史恢复渲染只认 text 块 → 不算用户输入、不污染会话标题与对话正文。
	ContentTypeSkill = "skill"
	// ContentTypeMCPRef 用户主动引用的 MCP 服务器提示块（命令框架：/mcp:<server>，
	// 见 desktop/bridge/mcp_ref.go）：user 角色 + 非 text 块 —— provider 按文本
	// 翻译送 LLM（模型看到「本轮引用哪台服务器、它的工具名长什么样」），但
	// collectUserContents / 标题 fallback / 历史恢复渲染只认 text 块 → 不算用户输入、
	// 不进用户气泡（引用本身在转录里另有 MCP 块 + 徽章，见 view_reducer）。
	// 与 ContentTypeSkill 同一套「尾插历史而非拼系统提示词」的缓存理由：会话中途给
	// system 加层会让已有上下文整段不再是本次请求的前缀，按全价重写一次缓存。
	ContentTypeMCPRef = "mcp_ref"
	// ContentTypeHubTask Agent Hub 派发任务的 header 块（assign_task / hub_task_create，
	// 见方案 §6.6.2）：user 角色 + 非 text 块，Content 是 headerJSON（task_id/origin/
	// callback/deadline/note）。provider 对非 image 块一律按文本送出 → 模型能看到 header；
	// 正文另有 text 块（UI 显示、也算「用户输入」）。**只有 hub_task 块的 user 消息不算
	// 用户输入**（collectUserContents 只认 text/image），所以纯 header 消息不会触发
	// UserInputsConsumed、不污染会话标题。与 ContentTypeMeshFrom 同一套语义。
	ContentTypeHubTask = "hub_task"
	// ContentTypeHubGroupWake Agent Hub 群 @ 唤醒的隐藏块（P3b-01a）：
	// user 角色 + 非 text 块，Content 首行是 GroupWakeHeader JSON、其后是本轮群快照。
	// provider 按文本送出（模型看到快照），UI 只渲染紧随的 text 块（触发消息原文），
	// 因此快照不进用户气泡；与 hub_task 同属宿主协议块，不算普通用户输入。
	ContentTypeHubGroupWake = "hub_group_wake"
	// ContentTypeMeshFrom 跨会话/远程投递消息的来源提示块（session_send / mesh 入站注入）：
	// user 角色 + 非 text 块 —— provider 按文本翻译送 LLM（模型看到「来自哪个会话」可回信），
	// 但 collectUserTexts / 标题 fallback / UI 只认 text 块 → 来源提示不进对话正文、
	// 不当用户输入、不污染会话标题（正文块紧随其后，保持纯净）。
	ContentTypeMeshFrom = "mesh_from"
)

// AssistantBlock 助手响应的原始内容块（thinking / text / tool_use），保持流式顺序。
//
// 为什么需要它：Anthropic 兼容端点要求把 response.content **原样**回传（尤其 MiniMax
// M4/M3.1 的 interleaved thinking —— 工具调用之间继续思考）。只存扁平的
// Reasoning + Content + ToolCalls 会丢掉块顺序与逐块 signature；回放时只能拼成
// 「一个 thinking + 全部文本 + 全部工具」，既不符合文档，也损失跨工具推理。
// 仅 Anthropic 协议、同模型回传使用；其他协议忽略本字段。
type AssistantBlock struct {
	Type          string `json:"type"`                // thinking / text / tool_use
	Text          string `json:"text,omitempty"`      // thinking 或 text 正文
	Signature     string `json:"signature,omitempty"` // thinking signature（原样）
	ToolCallID    string `json:"tool_call_id,omitempty"`
	ToolName      string `json:"tool_name,omitempty"`
	ToolArguments string `json:"tool_arguments,omitempty"`
}

// Message 是全栈共享的会话消息模型：
// agents 层持它作为会话上下文，provider 层把它翻译为厂商 SDK 参数，
// 可整体序列化（Session 断点恢复）。角色-字段不变量由构造器与 Validate 保证。
type Message struct {
	Role    MessageRole `json:"role"`
	Content []Content   `json:"content,omitempty"`

	// Reasoning assistant 消息的思考内容。
	// 推理模型（DeepSeek 等）在工具调用场景必须完整回传，否则 API 返回 400。
	Reasoning string `json:"reasoning,omitempty"`
	// ReasoningSignature Anthropic thinking 块的 signature（2026-08 新增）。
	// Anthropic 要求 thinking 块原样回传（含 signature，缺失/篡改 400）；OpenAI 系不用。
	// 向后兼容：旧消息无此字段 = 空串，Anthropic 翻译层丢弃 thinking 块（对齐 pi 跨模型行为）。
	ReasoningSignature string `json:"reasoning_signature,omitempty"`
	// Model 生成该消息的模型（2026-09 新增）：thinking 回传的同模型判断用
	//（对齐 pi isSameModel —— 跨模型回传旧 signature 会 400）。空 = 未知（兼容旧消息，
	// Anthropic 翻译层保守处理：signature 存在即回传）。
	Model string `json:"model,omitempty"`
	// ToolCalls assistant 消息发起的工具调用（同样必须完整回传）。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`

	// AssistantBlocks 原始响应内容块（thinking/text/tool_use 顺序）。Anthropic 协议
	// 同模型回放时优先于 Reasoning/Content/ToolCalls 的扁平表示；空 = 旧消息/其他协议。
	AssistantBlocks []AssistantBlock `json:"assistant_blocks,omitempty"`

	// ToolCallId tool 消息回执关联的调用 Id（与 assistant 的 ToolCalls 配对，
	// 协议对 tool 角色消息的硬性要求）。
	ToolCallId string `json:"tool_call_id,omitempty"`
	// ToolName tool 消息的工具名（requiresToolResultName 端点要求 name 字段；2026-09 新增）。
	ToolName string `json:"tool_name,omitempty"`
	// AddedToolNames tool 结果新增的工具名清单（kimi 延迟工具 deferredToolsMode；
	// 2026-09 新增，对齐 pi toolResult.addedToolNames —— 工具结果里动态声明的工具）。
	AddedToolNames []string `json:"added_tool_names,omitempty"`
	// HookRef 非空 = 这条 system 消息由**异步自动化规则**注入（v2，2026-12）。
	// 只用于宿主追踪（消费时发 hook_result{delivered}）；不是 provider 协议字段。
	HookRef *HookRef `json:"hook_ref,omitempty"`
}

// HookRef 异步 hook 结果注入的来源标记。
type HookRef struct {
	Event      string `json:"event"`
	Name       string `json:"name"`
	Status     string `json:"status,omitempty"`
	RunID      string `json:"run_id,omitempty"`
	DurationMs int64  `json:"duration_ms,omitempty"`
	// At 结果产生的时刻（unix ms）；避免为一条标记引入 time 依赖。
	At int64 `json:"at,omitempty"`
}

// Content 一条消息的内容块（text / image），支持图文混排。
type Content struct {
	Type    string `json:"type"`    // text / image
	Content string `json:"content"` // 文本，或图片的 URL / data URL

	MimeType string `json:"mime_type,omitempty"` // image/jpeg, image/png

	// Ref 落盘引用（2026-12-10）。非空 = 字节在 media.Store 里，按 sha 取；
	// Content 可以为空。**引用里没有路径**——路径会变（工作区移动 / 沙盒重映射 /
	// 换机器），只有内容摘要是身份（见 core/media.go 的两条不变量）。
	Ref *MediaRef `json:"ref,omitempty"`

	// Placeholder 送模型时的**稳定文本替身**（" [generated image · med_ab12 · 1024x1024 · …]"）。
	// 它进历史、进压缩输入、进缓存前缀，所以必须逐字节稳定（改文案 = 改历史 = 断缓存，
	// 由 media.RenderPlaceholder 的 golden 测试钉住）。
	Placeholder string `json:"placeholder,omitempty"`

	// Wire 这条块在**请求里**的形态：inline（发字节）/ ref（只发 Placeholder）/ 空 = 按
	// Type 推导（旧消息 → image 推导为 inline，与今天逐字节一致）。
	//
	// 为什么写进消息而不是每次请求算：前缀缓存认的是线上字节；「最近 N 张带字节」
	// 这种策略会让第 k 条消息的字节随对话增长反复改变，从 k 往后每次全断。
	// 详见 core.WireOf 与设计文档 §5.4。
	Wire string `json:"wire,omitempty"`
}

// NewSystemMessage 构造系统消息（纯文本）。
func NewSystemMessage(text string) Message {
	return Message{Role: System, Content: []Content{{Type: "text", Content: text}}}
}

// NewUserMessage 构造用户消息，支持文本/图片内容块混排。
func NewUserMessage(content ...Content) Message {
	return Message{Role: User, Content: content}
}

// NewAssistantMessage 构造助手消息；纯工具调用轮 content 可为空，
// reasoning / toolCalls 随消息完整回传（推理模型工具调用场景必须）。
func NewAssistantMessage(content []Content, reasoning string, toolCalls []ToolCall) Message {
	return Message{Role: Assistant, Content: content, Reasoning: reasoning, ToolCalls: toolCalls}
}

// NewAssistantMessageWithSignature 构造助手消息并携带 Anthropic thinking signature
// （多轮 thinking 回传必需；OpenAI 系 signature 为空）。2026-08 新增。
func NewAssistantMessageWithSignature(content []Content, reasoning, reasoningSignature string, toolCalls []ToolCall) Message {
	m := NewAssistantMessage(content, reasoning, toolCalls)
	m.ReasoningSignature = reasoningSignature
	return m
}

// NewToolMessage 构造工具回执消息，签名强制关联调用 Id；内容为纯文本（协议约束）。
func NewToolMessage(toolCallId, text string) Message {
	return Message{
		Role:       Tool,
		ToolCallId: toolCallId,
		Content:    []Content{{Type: "text", Content: text}},
	}
}

// NewToolMessageWithImages 构造带图片的工具回执消息（text 块 + image 块）：
// 图片类工具（read_file 读图 / 截图 / MCP image）的结果——模型据此「看见」画面。
// 注意：tool 角色的图片块是否原生支持由协议决定（Anthropic 原生；OpenAI 系
// tool 角色只收字符串 → 翻译层把 image 块拆成紧随的 user 消息），见各 provider 翻译。
// images 为空时退化为 NewToolMessage（保持单文本块语义，历史/缓存前缀稳定）。
func NewToolMessageWithImages(toolCallId, text string, images []Content) Message {
	if len(images) == 0 {
		return NewToolMessage(toolCallId, text)
	}
	blocks := make([]Content, 0, len(images)+1)
	blocks = append(blocks, Content{Type: ContentTypeText, Content: text})
	blocks = append(blocks, images...)
	return Message{Role: Tool, ToolCallId: toolCallId, Content: blocks}
}

// NewSkillMessage 构造「用户主动加载技能」的指令消息（命令框架：skills load）。
//
// 与模型 load_skill 的唯一区别是决策来源（用户 vs 模型）：指令正文同构，且同样
// **追加进对话历史**而非拼进系统提示词。为什么必须走历史（2026-09-24）：
// 系统提示词是 provider 缓存前缀的首段（缓存顺序：tools → system → messages），
// 会话中途给它加层 = 已有整段上下文不再是本次请求的前缀 → 按全价重写一次缓存
// （1h 档写入价 2× 基础输入价，上下文越长代价越大）；历史尾部追加只增量写入
// 新增的消息，前缀逐字不变。
func NewSkillMessage(text string) Message {
	return Message{
		Role:    User,
		Content: []Content{{Type: ContentTypeSkill, Content: text}},
	}
}

// NewMCPRefMessage 构造「用户主动引用 MCP 服务器」的指令消息（命令框架：/mcp:<server>）。
//
// 与 NewSkillMessage 同一形态与同一理由（历史尾插而非系统提示词，见上）：命令名与
// 服务器解析在宿主侧（desktop/bridge，那里才有工作区的 MCP 管理器），这里只负责
// 「模型看得见、UI 不当用户输入」这一层的表达。
func NewMCPRefMessage(text string) Message {
	return Message{
		Role:    User,
		Content: []Content{{Type: ContentTypeMCPRef, Content: text}},
	}
}

// NewCommandMessage 构造内部指令消息（命令框架）：system 角色 + command 内容块，
// 经 inbox 注入，消费点在 agents 注入段（剥出执行、不送 LLM、不持久化）。
func NewCommandMessage(name, args string) Message {
	return Message{
		Role:    System,
		Content: []Content{{Type: ContentTypeCommand, Content: name + "\n" + args}},
	}
}

// IsCommandMessage 判断是否内部指令消息（Content[0].Type == command）。
func (m *Message) IsCommandMessage() bool {
	return len(m.Content) > 0 && m.Content[0].Type == ContentTypeCommand
}

// NewTaskResultMessage 构造后台任务完成/失败消息（兼容入口）。
func NewTaskResultMessage(taskID, name, result string, err error) Message {
	status := "completed"
	if err != nil {
		status = "failed"
	}
	return NewTaskResultMessageWithStatus(taskID, name, result, status, err)
}

// TaskResultMessagePrefix 返回 task_result 消息正文的固定开头（`〔后台任务 <id> `）。
//
// 单一事实来源：构造方（NewTaskResultMessageWithStatus）与需要从文本识别
// 「这次 run 是不是被这条结果回推唤起的」的调用方（desktop/bridge 的群会话：
// 群 run 的 AgentStart.Content 就是这条 task_result 正文）共用，避免两处各写
// 一份格式后静默失配 —— 失配的表现是总结气泡永远不出现，且没有任何告警。
func TaskResultMessagePrefix(taskID string) string {
	return "〔后台任务 " + taskID + " "
}

// NewTaskResultMessageWithStatus 构造后台任务终态消息：user 角色 + task_result 内容块。
// status 是 completed/interrupted/failed/abandoned/canceled/declined；result 原样嵌入、
// 不截断、不解释。canceled/declined 只有 Hub 智能体任务（assign_task）会产生：
// 任务没执行，文案不能让模型当成「完成」继续。
func NewTaskResultMessageWithStatus(taskID, name, result, status string, err error) Message {
	var b strings.Builder
	label := "完成"
	switch status {
	case "interrupted":
		label = "已中断"
	case "failed":
		label = "失败"
	case "abandoned":
		label = "已弃置"
	case "blocked_budget":
		label = "预算阻断"
	case "canceled":
		label = "已取消"
	case "declined":
		label = "已被拒绝"
	}
	b.WriteString(TaskResultMessagePrefix(taskID))
	b.WriteString(label)
	b.WriteString("〕")
	if name != "" {
		fmt.Fprintf(&b, "（%s）", name)
	}
	b.WriteString("\n\n")
	switch {
	case err != nil:
		b.WriteString(err.Error())
	case result != "":
		b.WriteString(result)
	case status == "interrupted":
		b.WriteString("任务已按请求中断，未产生最终结果。")
	default:
		b.WriteString("任务未返回结果。")
	}
	if status == "interrupted" {
		b.WriteString("\n\n—— 该任务未完成，不要将其视为成功结果；按当前用户意图继续。")
	} else if status == "blocked_budget" {
		b.WriteString("\n\n—— 该任务因预算被拦下，结果可能不完整；不要自动重试，等用户决定是否提高预算。")
	} else if status == "canceled" {
		b.WriteString("\n\n—— 该任务已取消，没有执行；不要当作已完成结果，可按需改派或向用户汇报。")
	} else if status == "declined" {
		b.WriteString("\n\n—— 执行者拒绝了这个任务，没有执行；不要当作已完成结果，可按需改派或向用户汇报。")
	} else {
		b.WriteString("\n\n—— 后台任务结果，据此继续当前工作。")
	}
	return Message{
		Role:    User,
		Content: []Content{{Type: ContentTypeTaskResult, Content: b.String()}},
	}
}

// Validate 校验消息不变量：角色合法、tool 消息必须有关联 Id、
// ToolCalls 仅限 assistant、内容块类型合法。
func (m *Message) Validate() error {
	switch m.Role {
	case System, User, Assistant, Tool:
	default:
		return fmt.Errorf("invalid role %q", m.Role)
	}
	if m.Role == Tool && m.ToolCallId == "" {
		return errors.New("tool message requires ToolCallId")
	}
	if m.Role != Tool && m.ToolCallId != "" {
		return fmt.Errorf("role %s cannot carry ToolCallId", m.Role)
	}
	if m.Role != Assistant && len(m.ToolCalls) > 0 {
		return fmt.Errorf("role %s cannot carry ToolCalls", m.Role)
	}
	for i, c := range m.Content {
		// summary：LLM 压缩器生成的摘要消息类型（provider 翻译时按文本发送）；
		// command：内部指令消息（命令框架，仅 Session.Command 注入，不持久化）；
		// task_result：后台任务完成消息（仅 Session.PushTaskResult 注入，非用户输入）；
		// skill：用户主动加载的技能指令（命令框架，仅 agents 注入，非用户输入）；
		// mcp_ref：用户主动引用的 MCP 服务器提示（命令框架，仅 desktop/bridge 注入，非用户输入）
		// hub_task：Agent Hub 派发的任务 header（正文另起 text 块，header 不算用户输入）
		// hub_group_wake：Agent Hub 群 @ 唤醒 header + 快照（正文另起 text 块）
		if c.Type != "" && c.Type != ContentTypeText && c.Type != ContentTypeImage && c.Type != ContentTypeSummary && c.Type != ContentTypeCommand && c.Type != ContentTypeTaskResult && c.Type != ContentTypeMeshFrom && c.Type != ContentTypeSkill && c.Type != ContentTypeMCPRef && c.Type != ContentTypeHubTask && c.Type != ContentTypeHubGroupWake {
			return fmt.Errorf("content[%d] has invalid type %q", i, c.Type)
		}
	}
	return nil
}
