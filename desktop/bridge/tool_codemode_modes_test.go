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
)

var catalogLineRe = regexp.MustCompile(`(?m)^\s{2}([A-Za-z_][A-Za-z0-9_]*)\(`)

// TestCodemodeModeCounts 钉住三种 codemode 档位的**外层/内层工具数**与 schema 体积：
//
//	off：全部 direct；only：只声明 outer_tools，其余进目录（一行一个）；
//	旧 on 已停用（2026-12），与 only 同档。默认 outer 名单有 18 个名字，
//	所以 only 默认仍声明 18 个工具 + codemode —— 对基础工具**不省** schema，省的是
//	artifact/平台/插件那批被移进目录的工具。要省基础工具 token，必须自定义更小的 outer_tools。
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
				if len(names) != 20 || cm != "" {
					t.Fatalf("off: tools=%d codemode=%v, want 20/no", len(names), cm != "")
				}
			case "only-default":
				// 18 个已注册 outer + codemode；内层至少含 memory_dream/ui_inspect。
				if len(names) != 19 || cm == "" {
					t.Fatalf("only-default: tools=%d codemode=%v, want 19/yes", len(names), cm != "")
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
				if len(names) != 19 || cm == "" {
					t.Fatalf("on(deprecated): tools=%d codemode=%v, want 19/yes", len(names), cm != "")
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

// TestDefaultCodemodeOuterToolsCount 出厂名单是 18 个唯一名字（注释与实现同源）。
func TestDefaultCodemodeOuterToolsCount(t *testing.T) {
	names := normalizeOuterTools(defaultCodemodeOuterTools())
	if len(names) != 18 {
		t.Fatalf("default outer_tools = %d, want 18: %v", len(names), names)
	}
	if len(names) != len(defaultCodemodeOuterTools()) {
		t.Fatalf("名单有重复：%v", defaultCodemodeOuterTools())
	}
}
