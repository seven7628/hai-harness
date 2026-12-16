package main

// plugin_ref.go：斜杠命令 `/plugin:<id>` —— 用户点名引用一个插件的**全局工具**。
//
// 与 `/mcp:<server>`（mcp_ref.go）同构、同一条通道（前端 command → 这里 → 提示块 +
// CommandResult），区别只在「被引用的是什么」：MCP 是一台服务器，插件是一组
// `plugin__<id>__<tool>` 工具。为什么不做成「引用某一个工具」：一个插件的工具是**一起**
// 注册进引擎的（scope=global），引用粒度到插件就够了；再细只会让菜单变成工具清单，
// 而工具名本来就该由模型按需自己挑。
//
// 为什么不注入工具目录 / 不改工具表：与 mcp_ref.go 完全相同的三条理由（缓存前缀、
// 工具名恒可解析、目录抖动）。这里只补一句「这一轮点名的是哪个插件、它的工具叫什么」。
//
// 与 MCP 的一处实质差异：插件的全局工具**不需要连接状态**。声明了 web.tool_api 的
// 插件由宿主直连服务执行（surface_web_server.go），所以提示里不写「连没连上」，
// 只写「这些工具现在在不在你的工具表里」——那才是模型真正需要知道的事。

import (
	"fmt"
	"sort"
	"strings"

	"github.com/seven7628/hai-harness/tools"
)

// pluginRefPrefix `/plugin:<id>` 的命名空间前缀（斜杠已由命令通道剥掉）。
//
// 与 `mcp:` 并列而不是复用：两者指向不同的东西（一台服务器 vs 一个插件的一组工具），
// 同名时（一个插件 id 恰好等于某个 MCP 服务器名）也不该互相吞掉。
const pluginRefPrefix = "plugin:"

// pluginRefMaxToolsShown 提示里最多列几个工具名（与 MCP 的同名常量同一口径）。
const pluginRefMaxToolsShown = 12

// parsePluginRef 解析命令体（已剥前导 `/`）：`plugin:<id>[ 正文…]`。
// 未命中前缀、或 id 为空 → ok=false（调用方按未识别命令回退成普通文本）。
func parsePluginRef(raw string) (id, args string, ok bool) {
	rest, found := strings.CutPrefix(raw, pluginRefPrefix)
	if !found {
		return "", "", false
	}
	id = rest
	if i := strings.IndexAny(rest, " \t"); i >= 0 {
		id, args = rest[:i], strings.TrimSpace(rest[i+1:])
	}
	if strings.TrimSpace(id) == "" {
		return "", "", false
	}
	return id, args, true
}

// pluginGlobalTools 该插件声明为 scope=global 的工具名（排序后返回，提示稳定）。
//
// 只认 global：插件私有工具（scope 缺省）只在插件自己的虚拟 Project 里存在，
// 在项目会话里点名它们等于让模型去调一个不存在的工具。
func pluginGlobalTools(mf surfaceManifest) []string {
	out := make([]string, 0, len(mf.Tools))
	for _, t := range mf.Tools {
		if t.IsGlobal() {
			out = append(out, t.Name)
		}
	}
	sort.Strings(out)
	return out
}

// pluginToolsDeferred 这个插件的全局工具是否**不**在模型工具表里（deferred/codemode 档）。
//
// 只对「真的会生效」的档判：codemode 关掉时 surfaceToolExposure 会把它们退回 direct，
// 那时提示里就不能说「用 searchTools 找」—— 说了模型只会去找一个不存在的通道。
func pluginToolsDeferred(mf surfaceManifest, codemodeEnabled bool) bool {
	for _, t := range mf.Tools {
		if !t.IsGlobal() {
			continue
		}
		if surfaceToolExposure(t, codemodeEnabled) != tools.ExposureDirect {
			return true
		}
	}
	return false
}

// pluginRefModelHint 模型面提示（英文，与本仓其它模型面文本一致）。
//
// 四条信息：点名的是哪个插件、工具在引擎里的**全名**、它们此刻在不在工具表里、
// 以及（藏起来时）怎么找回来。少写「在不在」这一条，模型会去调一个它看不见的名字
// —— 那不是错叫，是提示没说清。
func pluginRefModelHint(id, name string, mf surfaceManifest, tools []string, registered, deferred bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The user is referencing the plugin %q", id)
	if n := strings.TrimSpace(name); n != "" && n != id {
		fmt.Fprintf(&b, " (%s)", n)
	}
	b.WriteString(" and its global tools for this turn.\n")

	if len(tools) == 0 {
		b.WriteString("This plugin declares no globally registered tools — nothing to call; answer from the conversation.\n")
		return b.String()
	}

	b.WriteString("Tool names (use these exact names): ")
	shown := tools
	if len(shown) > pluginRefMaxToolsShown {
		shown = shown[:pluginRefMaxToolsShown]
	}
	for i, t := range shown {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("`" + pluginToolName(id, t) + "`")
	}
	if len(tools) > len(shown) {
		fmt.Fprintf(&b, " (+%d more)", len(tools)-len(shown))
	}
	b.WriteString(".\n")
	// 副作用只按 manifest 的 read_only 声明说（2026-12 hint 清理）：旧文案无条件断言
	// "They are read-only" —— 而 manifest 允许 read_only:false + scope:global，宿主的审批
	// 也按 decl.ReadOnly 区分。替插件保证只读，模型就会以为调用无副作用、不用交代。
	b.WriteString(pluginToolEffects(mf, shown))

	if deferred {
		// deferred 档：不进工具表、也不进 codemode 描述，只能现查。三个锚点缺一不可 ——
		// 查什么词、按哪个 namespace 过滤、以及「知道名字也能直呼」（引擎里可解析）。
		fmt.Fprintf(&b, "They are deferred (not in your tool list). Find them with "+
			"searchTools(%q, {namespace: %q}) inside codemode, or call them directly by name if you already know it.\n",
			id, id)
	} else {
		b.WriteString("Call them directly when the question needs real data instead of guessing.\n")
	}

	if !registered {
		b.WriteString("Note: these tools are currently NOT in your tool list because the host feature switch " +
			"`features.surfaceTools` is off. Tell the user to enable it (Settings → Surfaces) instead of pretending to query.\n")
	}
	return b.String()
}

// pluginToolEffects 按 manifest 的 read_only 声明给一句**事实**（缺失的声明不算只读）。
// 只覆盖**列给模型的那几个**工具（shown），避免提示被长清单撑开。
func pluginToolEffects(mf surfaceManifest, shown []string) string {
	if len(shown) == 0 {
		return ""
	}
	declared := make(map[string]bool, len(mf.Tools))
	for _, t := range mf.Tools {
		declared[t.Name] = t.ReadOnly
	}
	var roNames, rwNames []string
	for _, name := range shown {
		if declared[name] {
			roNames = append(roNames, name)
			continue
		}
		rwNames = append(rwNames, name) // 未声明 read_only = 可能有副作用（保守）
	}
	switch {
	case len(rwNames) == 0:
		return "Their manifest declares all of these read-only (read_only: true).\n"
	case len(roNames) == 0:
		return "Their manifest does not declare them read-only — they may have side effects, and the usual approval policy applies.\n"
	default:
		return fmt.Sprintf("Declared read-only: %s; may have side effects: %s.\n",
			strings.Join(roNames, ", "), strings.Join(rwNames, ", "))
	}
}

// pluginRefUIText 转录里那个块显示的正文（中文，给人看）：引用事实 + 工具数。
//
// 与模型面提示分开的理由同 mcpRefUIText：CommandResult 只走 UI，不进 LLM 上下文。
func pluginRefUIText(id, name string, tools []string) string {
	var b strings.Builder
	label := strings.TrimSpace(name)
	if label == "" || label == id {
		fmt.Fprintf(&b, "已引用插件 %s", id)
	} else {
		fmt.Fprintf(&b, "已引用插件 %s（%s）", id, label)
	}
	if len(tools) > 0 {
		fmt.Fprintf(&b, "，%d 个全局工具（plugin__%s__*）", len(tools), id)
	} else {
		b.WriteString("，但它没有声明全局工具")
	}
	b.WriteString("。本轮由模型自行决定是否调用这些工具。")
	return b.String()
}
