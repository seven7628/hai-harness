package main

// Hub 时间线的媒体卡片来源（P3，2026-12-16）。
//
// Hue 智能体（DM / 群）的 run 里可能产出媒体：image_gen 工具的 ToolResponse.Media
// （引用块）或 Responses hosted image_generation 的 LLMMediaEnd（终图）。这些引用在
// emit 里按**根 run** 收集，AgentEnd 收尾时挂到本轮回复消息的 `Media` 字段上（见
// finishHubReply），前端随 hub_message / 历史页直接渲染卡片（MediaCard）。
//
// 只在 emit 的 dispatchMu 内读写（run goroutine 单线程顺序）。子 agent 的媒体不
// 进主时间线（ToolResponse/LLMMediaEnd 带 AgentTaskId 的忽略）；子会话自己在 Hub
// 里（如果打开）走它自己的消息。

import "github.com/seven7628/hai-harness/core"

// addHubRunMedia 收集本轮根 run 产出的媒体引用（按 sha 去重，顺序保留）。
func (bs *bridgeSession) addHubRunMedia(refs ...core.MediaRef) {
	for _, r := range refs {
		if r.SHA256 == "" {
			continue
		}
		dup := false
		for _, cur := range bs.hubRunMedia {
			if cur.SHA256 == r.SHA256 {
				dup = true
				break
			}
		}
		if !dup {
			bs.hubRunMedia = append(bs.hubRunMedia, r)
		}
	}
}

// takeHubRunMedia 取走本轮收集的媒体（收尾时调用一次；清空）。
func (bs *bridgeSession) takeHubRunMedia() []core.MediaRef {
	m := bs.hubRunMedia
	bs.hubRunMedia = nil
	return m
}
