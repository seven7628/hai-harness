// plugin_ref_test.go —— `/plugin:<id>` 的三段纯函数（解析 / 模型面提示 / 转录文案）。
//
// 为什么钉这里：这条命令的三种失败都是**静默**的 —— 前缀判错会让整行退化成普通文本
// （用户以为引用了，其实模型只看到一句话）；提示里少一个工具全名，模型就只会猜名字；
// 转录文案把「没有全局工具」写成「0 个工具」，用户会去查一个不存在的配置。
package main

import (
	"strings"
	"testing"
)

func TestParsePluginRef(t *testing.T) {
	for _, c := range []struct {
		raw  string
		id   string
		args string
		ok   bool
	}{
		{"plugin:lens", "lens", "", true},
		{"plugin:lens 查一下错误", "lens", "查一下错误", true},
		{"plugin:lens\t查一下", "lens", "查一下", true},
		{"plugin:", "", "", false},
		{"plugin:  正文", "", "", false}, // 名字为空 → 整条不是引用（正文也不留）
		{"mcp:github", "", "", false},
		{"lens", "", "", false},
	} {
		id, args, ok := parsePluginRef(c.raw)
		if id != c.id || args != c.args || ok != c.ok {
			t.Errorf("parsePluginRef(%q) = (%q, %q, %v)，期望 (%q, %q, %v)", c.raw, id, args, ok, c.id, c.args, c.ok)
		}
	}
}

func TestPluginGlobalToolsOnlyGlobal(t *testing.T) {
	mf := surfaceManifest{Tools: []surfaceToolDecl{
		{Name: "loglens_search", Scope: "global"},
		{Name: "private_one"}, // 缺省 scope=plugin：项目会话里不存在，提示里也不能出现
		{Name: "loglens_count", Scope: "GLOBAL"},
	}}
	got := pluginGlobalTools(mf)
	want := []string{"loglens_count", "loglens_search"} // 排序后：提示稳定，便于 diff
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("pluginGlobalTools = %v，want %v", got, want)
	}
}

// TestPluginRefModelHint 提示必须包含让模型真正能用上工具的**全部**锚点：
// 插件名、每个工具的全名（plugin__<id>__<tool>）、以及「工具不在表里」时的解释。
func TestPluginRefModelHint(t *testing.T) {
	// 只读性**只按 manifest 声明说**：这里两个工具都没声明 read_only ⇒ 提示必须说
	// 「可能有副作用」，不能替插件保证只读（2026-12 hint 清理）。
	mf := surfaceManifest{Tools: []surfaceToolDecl{
		{Name: "loglens_search", Scope: "global"},
		{Name: "repolens_file", Scope: "global", ReadOnly: true},
	}}
	hint := pluginRefModelHint("lens", "Lens 检索", mf, []string{"loglens_search", "repolens_file"}, true, false)
	for _, want := range []string{
		`"lens"`, "Lens 检索",
		"plugin__lens__loglens_search", "plugin__lens__repolens_file",
		"Declared read-only: repolens_file", "may have side effects: loglens_search",
	} {
		if !strings.Contains(hint, want) {
			t.Fatalf("提示缺 %q：\n%s", want, hint)
		}
	}
	if strings.Contains(hint, "features.surfaceTools") {
		t.Fatalf("开关打开时不该提开关：\n%s", hint)
	}

	off := pluginRefModelHint("lens", "Lens 检索", mf, []string{"loglens_search"}, false, false)
	if !strings.Contains(off, "features.surfaceTools") {
		t.Fatalf("开关关闭时必须说清「为什么工具不在表里」：\n%s", off)
	}

	// 工具很多时只列前 N 个，但要说清还有多少（否则模型以为只有这些）。
	many := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		many = append(many, "tool_"+string(rune('a'+i)))
	}
	h := pluginRefModelHint("lens", "lens", surfaceManifest{}, many, true, false)
	if !strings.Contains(h, "(+8 more)") {
		t.Fatalf("超过 %d 个工具时要写 (+N more)：\n%s", pluginRefMaxToolsShown, h)
	}

	// deferred：必须说清「不在工具表里 + 怎么找回来」，否则模型只会干瞪眼。
	deferred := pluginRefModelHint("lens", "Lens 检索", mf, []string{"loglens_search"}, true, true)
	for _, want := range []string{"deferred", "searchTools", `namespace: "lens"`, "plugin__lens__loglens_search"} {
		if !strings.Contains(deferred, want) {
			t.Fatalf("deferred 提示缺 %q：\n%s", want, deferred)
		}
	}
	if strings.Contains(deferred, "Call them directly when the question needs real data") {
		t.Fatalf("deferred 档不该再说「直接调」，那句会鼓励模型去调一个它看不见的工具：\n%s", deferred)
	}

	// 没有全局工具：不能编出工具名，直接说没什么可调。
	empty := pluginRefModelHint("lens", "lens", mf, nil, true, false)
	if strings.Contains(empty, "plugin__") || !strings.Contains(empty, "no globally registered tools") {
		t.Fatalf("没有全局工具时的提示不对：\n%s", empty)
	}
}

func TestPluginRefUIText(t *testing.T) {
	ui := pluginRefUIText("lens", "Lens 检索", []string{"a", "b"})
	for _, want := range []string{"lens", "Lens 检索", "2 个全局工具", "plugin__lens__*"} {
		if !strings.Contains(ui, want) {
			t.Fatalf("UI 文案缺 %q：%s", want, ui)
		}
	}
	none := pluginRefUIText("lens", "", nil)
	if !strings.Contains(none, "没有声明全局工具") {
		t.Fatalf("零工具时的文案必须说清原因：%s", none)
	}
}
