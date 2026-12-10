package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/tools"
	renderui "github.com/seven7628/hai-harness/tools/render_ui"
)

var catalogLineRe = regexp.MustCompile(`(?m)^\s{2}([A-Za-z_][A-Za-z0-9_]*)\(`)

// TestCodemodeModeCounts 钉住三种 codemode 档位的**外层/内层工具数**与 schema 体积：
//
//	off：全部 direct（22 个）；only：只声明 outer_tools，其余进目录（一行一个）；
//	旧 on 已停用（2026-12），与 only 同档。默认 outer 名单有 20 个名字，
//	所以 only 默认仍声明 20 个工具 + codemode（21 个 schema）—— 对基础工具**不省**
//	schema，省的是 artifact/平台/插件那批被移进目录的工具。要省基础工具 token，
//	必须自定义更小的 outer_tools。
//
// 计数是**棘轮**：加一个内置工具就必须同步改这里（2026-12 复核 B1：render_ui 入库时
// 这个断言红在 off=21，而"改个数"是唯一正确的修法 —— 跳过或放宽会让"某天少了一个工具"
// 也悄悄变绿）。
//
// 经验值（本测试数据）：目录一行 ~200 字符（~50 tok），一个 direct schema 平均 ~890
// 字符（~222 tok），codemode 教学正文 ~2.9k 字符（~730 tok）⇒ 每搬 1 个工具约省
// 170 tok，盈亏平衡在 4~5 个工具。
func TestCodemodeModeCounts(t *testing.T) {
	cases := []struct {
		name string
		cfg  string
	}{
		{"off", `{"codemode":{"enabled":false}}`},
		{"only-default", `{"codemode":{"enabled":true,"mode":"only"}}`},
		{"only-min", `{"codemode":{"enabled":true,"mode":"only","outer_tools":["bash","read_file"]}}`},
		{"only-empty", `{"codemode":{"enabled":true,"mode":"only","outer_tools":[]}}`},
		{"on", `{"codemode":{"enabled":true,"mode":"on"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, _ := testManager(t)
			home, _ := os.UserHomeDir()
			dir := filepath.Join(home, ".go-code")
			_ = os.MkdirAll(dir, 0o700)
			if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(tc.cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			bs, err := m.create(t.TempDir(), "count-"+tc.name, "")
			if err != nil {
				t.Fatal(err)
			}
			schemas, err := bs.eng.ToolParams(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			sort.Slice(schemas, func(i, j int) bool { return schemas[i].Name < schemas[j].Name })
			var names []string
			desc, params := 0, 0
			var cm string
			for _, s := range schemas {
				names = append(names, s.Name)
				desc += len(s.Description)
				b, _ := json.Marshal(s.Parameters)
				params += len(b)
				if s.Name == "codemode" {
					cm = s.Description
				}
			}
			inner := catalogLineRe.FindAllStringSubmatch(cm, -1)
			var innerNames []string
			for _, m := range inner {
				innerNames = append(innerNames, m[1])
			}
			t.Logf("CASE %-12s tools=%2d (codemode=%v) desc=%5d param=%5d total=%5d~%dtok outer=[%s] inner=%d [%s]",
				tc.name, len(names), cm != "", desc, params, desc+params, (desc+params)/4,
				strings.Join(names, ","), len(innerNames), strings.Join(innerNames, ","))
			switch tc.name {
			case "off":
				// 22 = 21 个既有内置工具 + render_ui（S1）+ ui_catalog（S4）。
				if len(names) != 22 || cm != "" {
					t.Fatalf("off: tools=%d codemode=%v, want 22/no", len(names), cm != "")
				}
			case "only-default":
				// 20 个已注册 outer + codemode；内层至少含 memory_dream/ui_inspect。
				if len(names) != 21 || cm == "" {
					t.Fatalf("only-default: tools=%d codemode=%v, want 21/yes", len(names), cm != "")
				}
				for _, want := range []string{"memory_dream", "ui_inspect"} {
					if !strings.Contains(cm, want+"(") {
						t.Fatalf("only-default 目录缺 %s", want)
					}
				}
			case "only-min":
				if len(names) != 3 || !strings.Contains(strings.Join(names, ","), "bash") ||
					!strings.Contains(strings.Join(names, ","), "read_file") {
					t.Fatalf("only-min: tools=%v, want bash/read_file/codemode", names)
				}
			case "only-empty":
				if len(names) != 1 || names[0] != "codemode" {
					t.Fatalf("only-empty: tools=%v, want [codemode]", names)
				}
			case "on":
				// 2026-12：on 已降级为 only（同一工具不得既在 tools 又在脚本里）。
				if len(names) != 21 || cm == "" {
					t.Fatalf("on(deprecated): tools=%d codemode=%v, want 21/yes", len(names), cm != "")
				}
				for _, want := range []string{"memory_dream", "ui_inspect"} {
					if !strings.Contains(cm, want+"(") {
						t.Fatalf("on(deprecated) 目录缺 %s", want)
					}
				}
			}
		})
	}
}

// TestDefaultCodemodeOuterToolsCount 出厂名单是 20 个唯一名字（注释与实现同源）。
func TestDefaultCodemodeOuterToolsCount(t *testing.T) {
	names := normalizeOuterTools(defaultCodemodeOuterTools())
	if len(names) != 20 {
		t.Fatalf("default outer_tools = %d, want 20: %v", len(names), names)
	}
	if len(names) != len(defaultCodemodeOuterTools()) {
		t.Fatalf("名单有重复：%v", defaultCodemodeOuterTools())
	}
}

// TestCodemodeRenderUIStaysOuter 钉住 render_ui 的唯一正确落点（2026-12 复核 B2）。
//
// 背景：块树靠 `render_ui` 的 **tool_use 事件**上屏，而脚本里的嵌套调用**刻意不发工具
// 事件**（tools/nested.go「不发射工具事件」、desktop/app/src/lib/codemodeBatch.ts）——
// 于是 mode:"only" 下把它放进内层目录 = 校验通过 + 模型拿到 "rendered N blocks" +
// 读者屏幕上空无一物。假成功比报错更糟，所以这条必须是棘轮：
//
//	① 在出厂 outer 名单（raw 名，大小写敏感）；
//	② 在 only 模式的**声明集**里（模型看得见、调得到）；
//	③ **不在**内层脚本目录（出现 "render_ui(" 就红）；
//	④ 暴露档位 = model-only（声明给模型、脚本不可达；引擎第二层闸也拦得住）。
func TestCodemodeRenderUIStaysOuter(t *testing.T) {
	// ① 出厂名单。
	if !containsString(defaultCodemodeOuterTools(), "render_ui") {
		t.Fatalf("render_ui 不在 defaultCodemodeOuterTools()：only 模式下它会掉进脚本目录（B2）: %v",
			defaultCodemodeOuterTools())
	}
	// ④ 档位（与 codemode 自身同档：ExposureModelOnly）。
	rt := renderui.NewTool()
	if got := tools.ToolExposureOf(rt); got != tools.ExposureModelOnly {
		t.Fatalf("render_ui 暴露档位 = %q, want %q（脚本里可编排就必然静默不上屏）", got, tools.ExposureModelOnly)
	}
	if !tools.DeclaredToModel(rt) {
		t.Fatal("render_ui 必须声明给模型（否则模型画不出界面）")
	}
	if tools.CallableFromScript(rt) {
		t.Fatal("render_ui 不得可被脚本编排（嵌套调用不发工具事件 ⇒ 块树永远不上屏）")
	}

	// ②③ 真实装配：settings.json 走 only，看模型**真正**拿到的两份东西。
	m, _ := testManager(t)
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".go-code")
	_ = os.MkdirAll(dir, 0o700)
	cfg := `{"codemode":{"enabled":true,"mode":"only"}}`
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	bs, err := m.create(t.TempDir(), "render-ui-outer", "")
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := bs.eng.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	var cm string
	for _, s := range schemas {
		declared[s.Name] = true
		if s.Name == "codemode" {
			cm = s.Description
		}
	}
	if cm == "" {
		t.Fatal("only 模式下没有 codemode 工具（装配没生效）")
	}
	if !declared["render_ui"] {
		t.Fatalf("only 模式下 render_ui 不在声明集里（模型画不出界面）: %v", sortedToolNames(declared))
	}
	for _, m := range catalogLineRe.FindAllStringSubmatch(cm, -1) {
		if m[1] == "render_ui" {
			t.Fatalf("render_ui 出现在内层脚本目录里（脚本调它 = 静默不上屏）")
		}
	}
	if strings.Contains(cm, "render_ui(") {
		t.Fatal("内层目录的正文里出现了 render_ui( —— 只允许声明在外侧")
	}
}

// TestCodemodeUICatalogStaysOuter 钉住 ui_catalog 的唯一正确落点（S4）：
//
//	① 在出厂 outer 名单（raw 名，大小写敏感）；
//	② 在 only 模式的**声明集**里（模型在「我该写什么类型」那一刻看得见）；
//	③ **不在**内层脚本目录（出现 "ui_catalog(" 就红）。
//
// 与 render_ui 的区别：ui_catalog **不渲染**，所以进脚本不会产生「假成功」——
// 它留外侧的理由是**一致性与可发现性**（与 render_ui 同一个发现路径、同一份名单），
// 而 ③ 是 only 模式的机制保证（外侧工具三件事：声明、不进目录、脚本调不到）。
func TestCodemodeUICatalogStaysOuter(t *testing.T) {
	if !containsString(defaultCodemodeOuterTools(), "ui_catalog") {
		t.Fatalf("ui_catalog 不在 defaultCodemodeOuterTools()：only 模式下模型看不到目录工具: %v",
			defaultCodemodeOuterTools())
	}
	ct := renderui.NewCatalogTool()
	if !tools.DeclaredToModel(ct) {
		t.Fatal("ui_catalog 必须声明给模型（否则「不确定类型时查一下」无从发生）")
	}
	if ro, ok := tools.Tool(ct).(tools.ReadOnlyTool); !ok || !ro.ReadOnly() {
		t.Fatal("ui_catalog 必须是只读工具（目录是编译期快照，调用不改任何东西）")
	}
	m, _ := testManager(t)
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".go-code")
	_ = os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"codemode":{"enabled":true,"mode":"only"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	bs, err := m.create(t.TempDir(), "ui-catalog-outer", "")
	if err != nil {
		t.Fatal(err)
	}
	schemas, err := bs.eng.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	var cm string
	for _, s := range schemas {
		declared[s.Name] = true
		if s.Name == "codemode" {
			cm = s.Description
		}
	}
	if !declared["ui_catalog"] {
		t.Fatalf("only 模式下 ui_catalog 不在声明集里: %v", sortedToolNames(declared))
	}
	for _, mm := range catalogLineRe.FindAllStringSubmatch(cm, -1) {
		if mm[1] == "ui_catalog" {
			t.Fatalf("ui_catalog 出现在内层脚本目录里（外侧工具三件事：声明、不进目录、脚本调不到）")
		}
	}
	if strings.Contains(cm, "ui_catalog(") {
		t.Fatal("内层目录的正文里出现了 ui_catalog( —— 只允许声明在外侧")
	}
}

// sortedToolNames 声明集排序后 join（失败信息要能一眼看出差哪几个）。
func sortedToolNames(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
