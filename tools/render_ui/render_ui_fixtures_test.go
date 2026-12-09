package render_ui

// 共享 fixture（仓库根 `testdata/blocks/*.json`）驱动的校验测试。
//
// 同一批文件被两端读：Go 侧本测试、TS 侧 `desktop/app/scripts/test-block-spec.mjs`
// （`src/lib/blockSpec.ts`）。两端漂移没有任何别的信号 —— 「工具收了、组件画不出来」或
// 「前端能画、模型被拒」都只会表现成用户看到的空白，所以这里必须谁放宽谁红。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type blockFixture struct {
	Name    string          `json:"name"`
	Expect  string          `json:"expect"` // accept | reject
	Code    string          `json:"code"`   // 仅 reject：期望错误码（与 blockSpec.ts 逐字一致）
	Why     string          `json:"why"`
	Build   string          `json:"build"` // "" | "cycle"（把 payload.blocks[0] 塞进自己的子节点）
	Payload json.RawMessage `json:"payload"`
}

func loadFixtures(t *testing.T) []struct {
	file string
	blockFixture
} {
	t.Helper()
	paths, err := filepath.Glob("../../testdata/blocks/*.json")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		// 缺文件不能静默通过：那等于把防漂移这道闸门拆掉，而两端漂移没有别的信号。
		t.Fatalf("共享 fixture 缺失：../../testdata/blocks/*.json")
	}
	out := make([]struct {
		file string
		blockFixture
	}, 0, len(paths))
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		var f blockFixture
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if f.Expect != "accept" && f.Expect != "reject" {
			t.Fatalf("%s: expect 必须是 accept|reject（收到 %q）", filepath.Base(p), f.Expect)
		}
		out = append(out, struct {
			file string
			blockFixture
		}{filepath.Base(p), f})
	}
	return out
}

// TestBlockFixtures 逐条跑共享 fixture：accept 必须过、reject 必须报同一个码。
func TestBlockFixtures(t *testing.T) {
	tool := NewTool()
	ctx := context.Background()
	counts := map[string]int{}
	for _, f := range loadFixtures(t) {
		f := f
		counts[f.Expect]++
		t.Run(f.file+" · "+f.Name, func(t *testing.T) {
			var err error
			if f.Build == "cycle" {
				err = validateCycleFixture(t, f.Payload)
			} else {
				err = tool.ValidParams(ctx, name, string(f.Payload))
			}
			if f.Expect == "accept" {
				if err != nil {
					t.Fatalf("expect=accept，却拒绝: %v\nwhy: %s", err, f.Why)
				}
				return
			}
			if err == nil {
				t.Fatalf("expect=reject，却通过\nwhy: %s\n期望错误码: %s", f.Why, f.Code)
			}
			if f.Code != "" {
				if got := CodeOf(err); got != f.Code {
					t.Fatalf("错误码 %q ≠ fixture 的 %q（两端必须逐字一致）: %v", got, f.Code, err)
				}
			}
		})
	}
	if counts["accept"] == 0 || counts["reject"] == 0 {
		t.Fatalf("fixture 必须同时有 accept 与 reject：%v", counts)
	}
}

// validateCycleFixture 构造自引用树再校验（JSON 写不出环，两端各构造一次）。
func validateCycleFixture(t *testing.T, payload json.RawMessage) error {
	t.Helper()
	var args struct {
		Blocks []any `json:"blocks"`
	}
	if err := json.Unmarshal(payload, &args); err != nil || len(args.Blocks) == 0 {
		t.Fatalf("cycle fixture 的 payload 必须有 blocks[0]: %v", err)
	}
	root, ok := args.Blocks[0].([]any)
	if !ok {
		t.Fatalf("cycle fixture 的 blocks[0] 必须是数组")
	}
	cyc := append(append([]any{}, root...), nil)
	cyc[len(cyc)-1] = cyc // 自己包含自己
	_, err := ValidateValue([]any{cyc})
	return err
}

// TestBlockFixturesCoverage 守住「8 个错误码 + 9 个原语各有用例」的下限。
//
// 不是穷举（fixture 内容归实现者维护），而是防止「fixture 被删到只剩两条」时测试仍旧全绿。
func TestBlockFixturesCoverage(t *testing.T) {
	fx := loadFixtures(t)
	codes := map[string]bool{}
	for _, f := range fx {
		if f.Code != "" {
			codes[f.Code] = true
		}
	}
	all := []string{CodeBadShape, CodeTooLarge, CodeUnknownType, CodePropsInvalid,
		CodeChildrenInvalid, CodeCycle, CodeTooDeep, CodeTooManyNodes}
	missing := make([]string, 0, len(all))
	for _, c := range all {
		if !codes[c] {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		t.Errorf("fixture 缺错误码：%s（已有：%s）", strings.Join(missing, ", "), strings.Join(sortedSet(codes), ", "))
	}
	// 9 个原语必须在 accept 用例里出现过（一条就够：040 是全覆盖那条）。
	accepted := map[string]bool{}
	for _, f := range fx {
		if f.Expect != "accept" {
			continue
		}
		for _, tname := range typeNamesIn(f.Payload) {
			accepted[tname] = true
		}
	}
	for _, def := range types9 {
		if !accepted[def] {
			t.Errorf("accept fixture 缺类型 %q（S1 词表：%s）", def, typeNames())
		}
	}
	if len(fx) < 12 {
		t.Errorf("共享 fixture 至少 12 条（现在 %d）", len(fx))
	}
}

// types9 S1 的 9 个原语（与 registry 一致；这里单独列一遍是为了让「删组件」也红）。
var types9 = []string{"Card", "Row", "Column", "Text", "Heading", "Badge", "Divider", "KeyValue", "Alert"}

// typeNamesIn 从 fixture payload 里收集出现过的类型名（元组 [0] 与对象 "$"）。
func typeNamesIn(payload json.RawMessage) []string {
	var walk func(v any) []string
	walk = func(v any) []string {
		var out []string
		switch x := v.(type) {
		case []any:
			if len(x) > 0 {
				if s, ok := x[0].(string); ok {
					out = append(out, s)
				}
			}
			for _, it := range x[1:] {
				out = append(out, walk(it)...)
			}
		case map[string]any:
			if s, ok := x["$"].(string); ok {
				out = append(out, s)
			}
			for k, it := range x {
				if k == "$" {
					continue
				}
				out = append(out, walk(it)...)
			}
		}
		return out
	}
	var v any
	if err := json.Unmarshal(payload, &v); err != nil {
		return nil
	}
	// 只看 blocks：payload 的 version 不是类型名；blocks 是**节点列表**（不是节点本身）。
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	list, _ := m["blocks"].([]any)
	var out []string
	for _, it := range list {
		out = append(out, walk(it)...)
	}
	return out
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
