package main

// mcp_ref.go：斜杠命令 `/mcp:<server>` —— 用户点名引用一台 MCP 服务器。
//
// 定位（用户 2026-11 需求）：输入框的 `/` 菜单此前只有「技能 + 内置」，想用某台
// MCP 的工具只能靠模型自己猜。引用做成**一段提示词**：把「本轮点名的是哪台服务器、
// 它的工具名长什么样」作为一条 mcp_ref 内容块尾插进对话历史，模型据此自行决定
// 要不要调、调哪个 —— 不动工具表。
//
// 为什么不注入工具目录 / 不把工具临时提升为 direct：
//  1. 工具表是 provider 缓存前缀的第一段（顺序 tools → system → messages），
//     会话中途按消息改它 = 已有整段上下文不再是本次请求的前缀，按全价重写一次缓存
//     （1h 档写入价 2× 基础输入价，上下文越长越贵）。这与 deferred 档的存在理由同一个。
//  2. 不需要：mcp 工具的引擎名 mcp__<server>__<tool> 在引擎里**恒可解析**（GetTool 只
//     看注册表与策略，不看 exposure），所以模型在历史里看到名字就能直呼；codemode 开启
//     时还能用 searchTools(query,{namespace}) / describeTool 现查。
//  3. 目录文本随 MCP 连接抖动（工具增减）→ 每句话都是一次前缀击穿；一句「引用哪台」
//     是稳定的。
//
// 通道：与 /技能名 同一条（前端 command 通道 → 这里），产生的是 core.NewMCPRefMessage
// （user 角色 + 非 text 块：模型看得见、不算用户输入、不进用户气泡），并另发一条
// CommandResult 让转录画出 MCP 块（见 view_reducer 的 mcp: 分支）。UI 文案与模型面
// 文案刻意分开：一个是中文给人看，一个是英文给模型看。

import (
	"fmt"
	"strings"

	"github.com/seven7628/hai-harness/mcp"
)

// mcpRefPrefix `/mcp:<server>` 的命名空间前缀（斜杠已由命令通道剥掉）。
//
// 为什么带冒号：技能名是裸名字（/anysearch），服务器名若直接当命令用，重名时会与技能
// 抢同一个 token；`mcp:` 是保留命名空间，永不会与技能/内置命令相撞，且与引擎内工具名
// mcp__<server>__<tool> 同源，读起来一致。
const mcpRefPrefix = "mcp:"

// mcpRefMaxToolsShown 提示里最多列几个工具名。
//
// 只用来给模型一个「这台服务器大概管什么」的抓手（名字本身就是检索线索）；列全了
// 就回到「目录进上下文」的老问题（token + 抖动）。
const mcpRefMaxToolsShown = 8

// parseMCPRef 解析命令体（已剥前导 `/`）：`mcp:<server>[ 正文…]`。
// 未命中前缀、或名字为空 → ok=false（调用方按未识别命令回退成普通文本）。
func parseMCPRef(raw string) (server, args string, ok bool) {
	rest, found := strings.CutPrefix(raw, mcpRefPrefix)
	if !found {
		return "", "", false
	}
	// 名称与正文按首个空白切分（空格或 Tab —— 与 /技能名 同一口径）：
	// 菜单插入的是 `/mcp:<server> `，用户接着敲的就是正文。
	server = rest
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		server, args = rest[:i], strings.TrimSpace(rest[i+1:])
	}
	if strings.TrimSpace(server) == "" {
		return "", "", false
	}
	return server, args, true
}

// mcpRefStatus 在状态快照里按名找一台服务器（找不到 ok=false）。
func mcpRefStatus(list []mcp.ServerStatus, name string) (mcp.ServerStatus, bool) {
	for _, st := range list {
		if st.Name == name {
			return st, true
		}
	}
	return mcp.ServerStatus{}, false
}

// mcpRefModelHint 模型面提示（英文，与本仓其它模型面文本一致）。
//
// 三条信息，一条都不许省：
//  1. 本轮点名的是哪台服务器（否则模型不知道自己为什么突然要换工具）；
//  2. 工具名长什么样（mcp__<server>__<tool>）—— 这是模型**唯一**能据此直呼的锚点；
//  3. 工具不在工具表里时怎么找回来（codemode 的 searchTools/describeTool）——
//     deferred 档的 MCP 工具不进 ToolParams，不写这句等于让模型以为工具不存在。
//
// 不列完整目录：名字是最有效的检索线索，正文长度属于「每轮都进请求」的固定成本。
func mcpRefModelHint(name string, st mcp.ServerStatus, tools []string, codemode bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "MCP reference: the user asked to use MCP server %q for this task. Its tools are named ", name)
	fmt.Fprintf(&b, "mcp__%s__<tool>; call them by that exact name whenever they are the right tool ", name)
	b.WriteString("(the server name is part of the tool name, so never invent a tool from another server).")

	if len(tools) > 0 {
		shown := tools
		if len(shown) > mcpRefMaxToolsShown {
			shown = shown[:mcpRefMaxToolsShown]
		}
		fmt.Fprintf(&b, "\nKnown tools: %s", strings.Join(shown, ", "))
		if len(tools) > len(shown) {
			fmt.Fprintf(&b, " (+%d more)", len(tools)-len(shown))
		}
		b.WriteString(".")
	}

	if codemode {
		fmt.Fprintf(&b, "\nIf these tools are not in your tool list, they are deferred: find them with "+
			"searchTools(\"%s\", {namespace: %q}) inside codemode, or call them directly by name.", name, name)
	}

	// 只有**连接失败**才说：idle 是「还没连过」（首次调用会惰性建连），把它当异常写进
	// 提示会让模型以为工具不可用、转去找别的路径。error 才需要它如实说明而不是反复猜名字
	//（会话中途重连成功则后续轮次照常可用）。
	if st.State == "error" {
		msg := "\nServer connection failed right now"
		if st.Error != "" {
			msg += ": " + st.Error
		}
		b.WriteString(msg + " — a call may fail; report the failure instead of switching to an unrelated tool.")
	}
	return b.String()
}

// mcpRefUIText 转录里那个 MCP 块显示的正文（中文，给人看）：引用事实 + 工具数 + 异常。
//
// 与模型面提示分开的理由：CommandResult 只走 UI（不进 LLM 上下文），而提示文本是
// 英文的模型面指令 —— 混用会让用户在转录里读到一段写给模型看的话。
func mcpRefUIText(name string, st mcp.ServerStatus) string {
	var b strings.Builder
	fmt.Fprintf(&b, "已引用 MCP 服务器 %s（工具名 mcp__%s__*）", name, name)
	if st.ToolCount > 0 {
		fmt.Fprintf(&b, "，%d 个工具", st.ToolCount)
	}
	// idle 不写：那是「还没连过」，首次调用会自己建连，写出来只会让人以为坏了。
	if st.State == "error" {
		b.WriteString("；连接失败")
		if st.Error != "" {
			fmt.Fprintf(&b, "（%s）", st.Error)
		}
	}
	b.WriteString("。本轮由模型自行决定是否调用这些工具。")
	return b.String()
}
