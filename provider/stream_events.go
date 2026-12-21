package provider

import (
	"github.com/seven7628/hai-harness/core"
	"time"
)

// StreamEvent 是 provider 层输出的 LLM 事件，描述单次模型调用的流式过程。
type StreamEvent interface {
	streamEvent()
}

type LLMStartEvent struct {
	RequestId string
	Model     string

	Timestamp time.Time
}

func (e LLMStartEvent) streamEvent() {}

type LLMContentDeltaEvent struct {
	RequestId string // 请求 ID（厂商响应 id），事件自包含标识
	Delta     string
	// Index 该请求内 content 块序号（0 起自增）：流式渲染顺序与审计用。
	// （非厂商 choices 序号——SDK 恒单 choice 恒 0，无信息量；2026-08-10 修正）
	Index int64
}

func (e LLMContentDeltaEvent) streamEvent() {}

type LLMReasoningDeltaEvent struct {
	RequestId string // 请求 ID（厂商响应 id），事件自包含标识
	Delta     string
	// Index 该请求内 reasoning 块序号（0 起自增），与 content 独立计数。
	Index int64
}

func (e LLMReasoningDeltaEvent) streamEvent() {}

type LLMToolCallStartEvent struct {
	Id    string
	Index int64
	Name  string
}

func (e LLMToolCallStartEvent) streamEvent() {}

type LLMToolCallDeltaEvent struct {
	Id    string
	Index int64
	Name  string
	Delta string // arguments 增量
}

func (e LLMToolCallDeltaEvent) streamEvent() {}

type LLMEndEvent struct {
	RequestId string
	Model     string

	Content   string
	Reasoning string
	// ReasoningSignature Anthropic thinking 块 signature（多轮 thinking 回传必需；
	// OpenAI 系为空）。2026-08 新增：anthropic 流解析填充，agents 存历史时透传。
	ReasoningSignature string
	// AssistantBlocks 原始响应内容块（thinking/text/tool_use，保持流式顺序）。
	// Anthropic 兼容端点要求原样回传（interleaved thinking）；其他协议为空。
	AssistantBlocks []core.AssistantBlock
	ToolCalls       []core.ToolCall

	FinishReason core.FinishReason

	// RawFinishReason 上游原样上报的 finish_reason（未归一）：空 = 上游没发。
	// 归一会把「缺失/stop 但有工具调用」改写成 toolCall（见 openai.go 收尾归一），
	// 原始值留在这里供归因与审计（对齐 pi 的 rawStopReason）。
	RawFinishReason string

	Usage core.Usage

	Timestamp time.Time
}

func (e LLMEndEvent) streamEvent() {}

// ————————————————— 媒体输出（2026-12-10，本阶段只有图像）—————————————————

// 关于「流式」的一句澄清，因为它决定了整套事件的形状：
//
// **图像生成的"流"是帧序列，不是字节流。**
//   - Responses 的 `response.image_generation_call.partial_image` 每帧是一个**完整的 PNG**
//     （`partial_image_b64` + `partial_image_index`），不是增量像素；
//   - Gemini 的 streamGenerateContent 里，一张图作为一个**完整 inlineData part** 到达，
//     `thought:true` 的 part 是中间过程图；
//   - 没有一个厂商按「前 N 字节 → 后 N 字节」吐图像。
//
// 所以不需要 `LLMMediaDeltaEvent`（字节分片）；需要的是
// start（开始）/ preview（第 k 帧，**替换语义**）/ end（终图引用）三个事件。
// 将来真做音频流式播放时，那是 Append 语义的**新**事件，不是改写这三个。

// LLMMediaStartEvent 一轮里出现了一个媒体产物（开始生成）。
//
// 发出时机很关键：**越早越好**。agents 层把「任何非 LLMStart 事件」记作首字
// （agent_loop.go:2244-2258），而首字预算是 90s（bridge/providers.go:147-155）。
// 一个 30-60s 的生成如果全程不吐事件，会被判 FirstChunkTimeout 并重试 —— 每次重试
// 都真的在计费。所以 Responses 适配器要在 `output_item.added` 就发本事件。
type LLMMediaStartEvent struct {
	RequestId string
	// Part 本轮内序号（0 起）。一次响应可产出多张（n>1），每张一个 Part。
	Part int64
	// Kind 本阶段恒为 core.MediaKindImage。
	Kind string
	Mime string
	// Total 本次请求声明的预览帧数（partial_images）。0 = 不知道（UI 不画百分比）。
	Total int64
	// Origin 产出溯源（模型/参数/prompt）。
	Origin core.MediaOrigin
}

func (e LLMMediaStartEvent) streamEvent() {}

// LLMMediaPreviewEvent 生成过程中的一帧预览（**原始字节**，未降采样）。
//
// 降采样由 agents 层做（media.DownscaleJPEG）：provider 只负责把厂商给的东西原样交出来，
// 展示层的预算不该写在协议翻译里。
//
// **替换语义**：客户端拿到就覆盖上一帧。与 events.ToolOutput 同一条纪律——纯展示、
// 可丢帧、不进上下文、不落盘。丢一帧不影响任何结论（终图由 End 给）。
type LLMMediaPreviewEvent struct {
	RequestId string
	Part      int64
	// Index 帧序号（0 起）。来自厂商的 partial_image_index；不提供时由适配器递增。
	Index int64
	// Total 同 StartEvent.Total。0 = 不知道。
	Total int64
	// Data 这一帧的原始图片字节（PNG/JPEG）。空 = 只更新计数。
	Data []byte
	Mime string
	// Last 最后一帧预览（随后必来 End）。
	Last bool
}

func (e LLMMediaPreviewEvent) streamEvent() {}

// LLMMediaEndEvent 一个媒体产物的终态，携带**终图原始字节**。
//
// 为什么这里可以有字节：`provider.StreamEvent` 是进程内的翻译层接口，不是公开事件契约。
// 公开契约（events.*）里只出现 core.MediaRef（见 events/media.go）。
//
// **原始字节**四个字是硬要求：MediaRef 的 sha 是内容身份，任何重编码都会让同一张图在
// 两次生成里得到不同 sha（去重失效、重新生成对不上、GC 认不出是同一份）。
type LLMMediaEndEvent struct {
	RequestId string
	Part      int64
	// Data 终图字节。Status != completed 时为空。
	Data []byte
	Mime string
	// Width/Height 由适配器填（能从厂商元数据拿到就填，拿不到 0）。
	Width, Height int
	Origin        core.MediaOrigin
	Status        string // completed | failed | refused
	Error         string
	// Code 分类码（media_refused / media_quota / media_timeout / media_unsupported /
	// media_too_large）。宿主据此给不同动作（重试 / 换模型 / 调参数）。
	Code string
}

func (e LLMMediaEndEvent) streamEvent() {}
