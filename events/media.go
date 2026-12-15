package events

// 媒体输出事件（2026-12-10，本阶段只有图像）。
//
// ## 三个事件，不是四个
//
// 图像生成的「流」是**帧序列**，不是字节流：Responses 的 partial 每帧是一张完整 PNG，
// Gemini 的每个 inlineData 是一张完整图。没有任何厂商按「前 N 字节 → 后 N 字节」吐图像。
// 所以：start（开始）/ preview（第 k 帧，**替换语义**）/ end（终图引用）三个事件就够，
// 不需要 MediaDelta。将来真做音频流式播放时，那是一个 Append 语义的**新**事件。
//
// ## 两个事件不落盘
//
// `LLMMediaPreview` 与 `content_chunk` / `reasoning_chunk` / `tool_output` 同类：
// 纯展示层增量、可重建、不进模型上下文。落盘只会让事件日志按「生成了多久」线性膨胀。
// 见 desktop/bridge/main.go 的 isStreamingChunkType。

import (
	"time"

	"github.com/seven7628/hai-harness/core"
)

// MediaStart 一个媒体产物开始生成。
//
// 发出时机影响**计费**：agents 把「任何非 LLMStart 事件」记作首字，首字预算默认 90s
// （desktop/bridge/providers.go 的 firstChunkTimeout）。一个 30-60s 的生成若全程不吐事件，
// 会被判 FirstChunkTimeout 并自动重试 —— 每次重试都是真金白银。所以 provider 适配器
// 要在最早可观测点发本事件（Responses：output_item.added）。
type MediaStart struct {
	RunId string `json:"run_id,omitempty"`
	// AgentTaskId 子智能体身份（`task-xxx`）；空 = 主会话自己的事件。
	AgentTaskId string `json:"agent_task_id,omitempty"`
	RequestId   string `json:"request_id,omitempty"`
	// Part 本轮内序号（0 起）。一次响应可产出多张图，每张一个 Part。
	Part int64 `json:"part"`
	// Kind 本阶段恒为 "image"。
	Kind string `json:"kind"`
	Mime string `json:"mime,omitempty"`
	// Total 本次请求声明的预览帧数（partial_images）。0 = 不知道（UI 不画百分比）。
	Total  int64            `json:"total,omitempty"`
	Origin core.MediaOrigin `json:"origin"`
	// Timestamp 开始时刻（UI 的「已用时」以它为起点）。
	Timestamp time.Time `json:"timestamp"`

	EventType EventType `json:"event_type"`
}

func (m *MediaStart) Type() EventType { return m.EventType }

// MediaPreview 生成过程中的一帧预览。
//
// **替换语义**：客户端拿到就覆盖上一帧，不追加。乱序/重复用 Index 丢弃（「更大才采纳」）。
// 丢一帧不影响任何结论 —— 终图由 MediaEnd 给。
type MediaPreview struct {
	RunId       string `json:"run_id,omitempty"`
	AgentTaskId string `json:"agent_task_id,omitempty"`
	RequestId   string `json:"request_id,omitempty"`
	Part        int64  `json:"part"`
	// Index 帧序号（0 起）。客户端只采纳比当前大的 Index。
	Index int64 `json:"index"`
	// Total 声明的总帧数；0 = 不知道。
	Total int64 `json:"total,omitempty"`
	// Data 降采样后的预览图（data URL，≤256KiB）。空 = 只更新计数。
	Data string `json:"data,omitempty"`
	// Last 最后一帧预览（随后必来 MediaEnd）。UI 据此去掉模糊/骨架。
	Last bool `json:"last,omitempty"`

	Timestamp time.Time `json:"timestamp"`
	EventType EventType `json:"event_type"`
}

func (m *MediaPreview) Type() EventType { return m.EventType }

// MediaEnd 一个媒体产物的终态。**只有引用，没有字节。**
//
// Status 非 completed 时 Media 为零值，Error 带分类码（media_refused / media_quota /
// media_timeout / media_unsupported / media_too_large）。宿主据此给不同动作，
// 而不是一句笼统的「生成失败」。
type MediaEnd struct {
	RunId       string         `json:"run_id,omitempty"`
	AgentTaskId string         `json:"agent_task_id,omitempty"`
	RequestId   string         `json:"request_id,omitempty"`
	Part        int64          `json:"part"`
	Media       *core.MediaRef `json:"media,omitempty"`
	Status      string         `json:"status"` // completed | failed | refused
	Error       string         `json:"error,omitempty"`
	// ErrorCode 分类码（与 provider 的 ErrMedia* 对应），空 = 无错误。
	ErrorCode string `json:"error_code,omitempty"`

	Timestamp time.Time `json:"timestamp"`
	EventType EventType `json:"event_type"`
}

func (m *MediaEnd) Type() EventType { return m.EventType }
