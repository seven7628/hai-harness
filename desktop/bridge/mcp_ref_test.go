package main

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/mcp"
)

// TestParseMCPRef /mcp:<server> 的切分：前缀、名字、正文三段，以及所有「不该当成
// MCP 引用」的形态（技能名、空名字、只有前缀）。
//
// 为什么会走错：命令通道给的是「剥掉前导 / 的整行」，而正文可以跟在同一行
// （/mcp:github 查一下 issue）—— 按整行查表必然 miss（技能名 at 2026-09 踩过同一个坑）。
func TestParseMCPRef(t *testing.T) {
	cases := []struct {
		raw    string
		server string
		args   string
		ok     bool
	}{
		{raw: "mcp:github", server: "github", ok: true},
		{raw: "mcp:github 帮我查一下 issue 42", server: "github", args: "帮我查一下 issue 42", ok: true},
		{raw: "mcp:my-server\targs here", server: "my-server", args: "args here", ok: true},
		{raw: "mcp:", ok: false},       // 只有前缀：不是引用
		{raw: "mcp: 缺名字", ok: false},   // 名字为空
		{raw: "anysearch", ok: false},  // 技能名不受影响
		{raw: "MCP:github", ok: false}, // 大小写敏感：菜单里恒是小写前缀
		{raw: "mcp", ok: false},        // 裸前缀
		{raw: "mcp github", ok: false}, // 少了个冒号
	}
	for _, c := range cases {
		server, args, ok := parseMCPRef(c.raw)
		if ok != c.ok || server != c.server || args != c.args {
			t.Errorf("parseMCPRef(%q) = (%q, %q, %v)，期望 (%q, %q, %v)",
				c.raw, server, args, ok, c.server, c.args, c.ok)
		}
	}
}

// TestMCPRefStatus 按名取状态：找不到时区分「没有这台服务器」与「有但未启用」
// ——调用方对两者的处理相同（文本回退），但状态判定不能靠零值蒙对。
func TestMCPRefStatus(t *testing.T) {
	list := []mcp.ServerStatus{
		{Name: "github", Enabled: true, State: "connected", ToolCount: 12},
		{Name: "off", Enabled: false},
	}
	if st, ok := mcpRefStatus(list, "github"); !ok || st.ToolCount != 12 {
		t.Fatalf("github: ok=%v st=%+v", ok, st)
	}
	if st, ok := mcpRefStatus(list, "off"); !ok || st.Enabled {
		t.Fatalf("off: ok=%v enabled=%v", ok, st.Enabled)
	}
	if _, ok := mcpRefStatus(list, "nope"); ok {
		t.Fatal("不存在的服务器不该命中")
	}
}

// TestMCPRefModelHint 模型面提示必须包含让模型真正能用上工具的**全部**锚点：
// 服务器名、工具名前缀、已知工具名（截断）、codemode 时的检索通道、异常状态。
func TestMCPRefModelHint(t *testing.T) {
	st := mcp.ServerStatus{Name: "github", Enabled: true, State: "connected", ToolCount: 12}
	tools := []string{
		"mcp__github__create_issue", "mcp__github__get_issue", "mcp__github__list_issues",
		"mcp__github__search_issues", "mcp__github__create_pr", "mcp__github__get_pr",
		"mcp__github__list_prs", "mcp__github__merge_pr", "mcp__github__review_pr",
	}

	hint := mcpRefModelHint("github", st, tools, true)
	for _, want := range []string{`"github"`, "mcp__github__<tool>", "mcp__github__create_issue", "searchTools"} {
		if !strings.Contains(hint, want) {
			t.Errorf("提示缺 %q：\n%s", want, hint)
		}
	}
	// 截断：只列前 8 个，余下用 (+N more) 交代 —— 不静默少列。
	if strings.Contains(hint, "mcp__github__review_pr") {
		t.Errorf("超出上限的工具不该出现在提示里：\n%s", hint)
	}
	if !strings.Contains(hint, "(+1 more)") {
		t.Errorf("被截掉的工具数要交代：\n%s", hint)
	}
	// codemode 关闭：不该提 searchTools（那个工具根本不在工具表里）。
	if plain := mcpRefModelHint("github", st, tools, false); strings.Contains(plain, "searchTools") {
		t.Errorf("codemode 关闭时不得提 searchTools：\n%s", plain)
	}
	// 连接失败：如实交代，避免模型把连接失败当成「工具不存在」去猜别的名字。
	bad := mcpRefModelHint("github", mcp.ServerStatus{Name: "github", Enabled: true, State: "error", Error: "spawn npx: not found"}, nil, false)
	if !strings.Contains(bad, "connection failed") || !strings.Contains(bad, "spawn npx: not found") {
		t.Errorf("连接失败要进提示：\n%s", bad)
	}
	// idle（还没连过）= 正常起点，首次调用会惰性建连 —— 不许写进提示，
	// 否则模型会以为工具不可用而转去找别的路径。
	idle := mcpRefModelHint("github", mcp.ServerStatus{Name: "github", Enabled: true, State: "idle"}, nil, false)
	if strings.Contains(idle, "failed") || strings.Contains(idle, "idle") {
		t.Errorf("idle 不该被写成异常：\n%s", idle)
	}
	// 没拿到工具名（2s 内没连上）也要给出名字约定 —— 提示不依赖连接成功。
	if !strings.Contains(bad, "mcp__github__<tool>") {
		t.Errorf("无工具名时仍要给命名约定：\n%s", bad)
	}
}

// TestMCPRefUIText 转录文案是给人看的：引用事实 + 工具数 + 异常都要在，且不泄露
// 模型面英文指令（两个受众两套文案）。
func TestMCPRefUIText(t *testing.T) {
	ok := mcpRefUIText("github", mcp.ServerStatus{Name: "github", State: "connected", ToolCount: 12})
	if !strings.Contains(ok, "github") || !strings.Contains(ok, "12 个工具") {
		t.Errorf("UI 文案缺服务器/工具数：%s", ok)
	}
	if strings.Contains(ok, "searchTools") {
		t.Errorf("UI 文案不该出现模型面指令：%s", ok)
	}
	bad := mcpRefUIText("github", mcp.ServerStatus{Name: "github", State: "error", Error: "boom"})
	if !strings.Contains(bad, "连接失败") || !strings.Contains(bad, "boom") {
		t.Errorf("连接失败要进 UI 文案：%s", bad)
	}
	if idle := mcpRefUIText("github", mcp.ServerStatus{Name: "github", State: "idle"}); strings.Contains(idle, "idle") {
		t.Errorf("idle 不该被写进 UI 文案：%s", idle)
	}
}
