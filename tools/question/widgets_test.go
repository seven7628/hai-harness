package question

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/events"
)

// widgetFixture 是共享 fixture 的一条（仓库根 `testdata/widgets/*.json`，W1 维护）。
//
// 同一批文件被两端读：Go 侧本测试（`go test ./tools/question -run WidgetFixtures`）与
// 前端 `npm run test:widget-spec`（`desktop/app/src/lib/widgetSpec.ts`）。**这是本协议
// 唯一的防漂移手段**（docs/agentic-ui/10-protocol.md §9）：任何一边放宽/收紧，这里就红。
type widgetFixture struct {
	Name    string          `json:"name"`
	Target  string          `json:"target"` // component（围栏声明）| tool（ask_user 入参）
	Expect  string          `json:"expect"` // accept | reject
	Why     string          `json:"why"`
	Code    string          `json:"code"` // 仅 reject：期望错误码（与 widgetSpec.ts 的码表逐字一致，命中才算过）
	Payload json.RawMessage `json:"payload"`
}

// TestWidgetFixtures 逐条跑共享 fixture：target=tool 走进参校验（ValidParams），
// target=component 走同一份 ValidateComponent（组件入口与工具入口共用一套上限）。
func TestWidgetFixtures(t *testing.T) {
	const dir = "../../testdata/widgets"
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		// 缺文件不能静默通过：那等于把「防漂移」这道闸门拆掉，而两端漂移没有任何别的信号。
		t.Fatalf("共享 fixture 缺失：%s/*.json（防两套校验器漂移的唯一手段，见 docs/agentic-ui/10-protocol.md §9）", dir)
	}

	tool := NewTool(nil)
	ctx := context.Background()
	counts := map[string]int{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		var f widgetFixture
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if f.Expect != "accept" && f.Expect != "reject" {
			t.Fatalf("%s: expect 必须是 accept|reject（收到 %q）—— 少写 expect 不能默认通过", filepath.Base(p), f.Expect)
		}
		counts[f.Target+"/"+f.Expect]++

		name := filepath.Base(p) + " · " + f.Name
		t.Run(name, func(t *testing.T) {
			var err error
			switch f.Target {
			case "tool":
				err = tool.ValidParams(ctx, "", string(f.Payload))
			case "component":
				err = ValidateComponent(componentFixtureItem(t, f.Payload))
			default:
				t.Fatalf("target 必须是 tool|component（收到 %q）——新增入口要在这里显式接上", f.Target)
			}
			if f.Expect == "accept" {
				if err != nil {
					t.Fatalf("expect=accept，却拒绝: %v\nwhy: %s", err, f.Why)
				}
				return
			}
			if err == nil {
				t.Fatalf("expect=reject，却通过\nwhy: %s\n前端错误码: %s", f.Why, f.Code)
			}
			// fixture 写了 code 就必须逐字命中：前端按码分流（显示什么、给模型什么建议），
			// 两端对同一份声明报不同的码 = 同一个 bug 有两种说法。
			if f.Code != "" {
				if got := ComponentErrorCode(err); got != f.Code {
					t.Fatalf("错误码 %q ≠ fixture 的 %q（与 widgetSpec.ts 必须逐字一致）: %v", got, f.Code, err)
				}
			}
		})
	}

	// fixture 集合本身要有正反两例，否则「全绿」可能只是全都没被执行到。
	if counts["tool/accept"] == 0 || counts["tool/reject"] == 0 {
		t.Fatalf("tool fixture 必须同时有 accept 与 reject：%v", counts)
	}
}

// componentFixtureItem 把一份 ComponentSpec 适配成 events.QuestionItem。
//
// QuestionItem 只有 question/kind/spec（detail/submit 是**声明**而不是工具字段），
// 所以这里把 detail/submit 折进 spec 再交给 ValidateComponent —— 适配只发生在测试里，
// 校验规则本身与工具入口是同一份（不为了 fixture 另开一条路径）。
func componentFixtureItem(t *testing.T, payload json.RawMessage) events.QuestionItem {
	t.Helper()
	var c struct {
		Kind     string          `json:"kind"`
		Question string          `json:"question"`
		Detail   json.RawMessage `json:"detail"`
		Spec     json.RawMessage `json:"spec"`
		Submit   json.RawMessage `json:"submit"`
	}
	if err := json.Unmarshal(payload, &c); err != nil {
		t.Fatalf("component fixture payload 不是对象: %v", err)
	}
	it := events.QuestionItem{Id: "q-1", Kind: c.Kind, Question: c.Question}

	fields := map[string]json.RawMessage{}
	if spec := strings.TrimSpace(string(c.Spec)); spec != "" && spec != "null" {
		if err := json.Unmarshal(c.Spec, &fields); err != nil {
			// spec 本身不是对象：原样交给校验器，让它报「spec 必须是对象」。
			it.Spec = json.RawMessage(spec)
			return it
		}
	}
	if d := strings.TrimSpace(string(c.Detail)); d != "" && d != "null" {
		fields["detail"] = c.Detail
	}
	if s := strings.TrimSpace(string(c.Submit)); s != "" && s != "null" {
		fields["submit"] = c.Submit
	}
	if len(fields) == 0 {
		return it
	}
	merged, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("合并 spec 失败: %v", err)
	}
	it.Spec = merged
	return it
}

// TestWidgetFixturesCoverage 守住「协议 §2 的每条上限都有 fixture 挡着」这件事的**下限**：
// 至少覆盖五个 kind、选项数量两端、form 字段上限、8 KB 与 submit.mode。
//
// 不是穷举检查（fixture 内容归 W1），而是防止「fixture 被删到只剩两条」时测试仍旧全绿。
func TestWidgetFixturesCoverage(t *testing.T) {
	paths, err := filepath.Glob("../../testdata/widgets/*.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("共享 fixture 缺失：../../testdata/widgets/*.json")
	}
	kinds := map[string]bool{}
	codes := map[string]bool{}
	targets := map[string]bool{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var f widgetFixture
		if err := json.Unmarshal(raw, &f); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		targets[f.Target] = true
		if f.Code != "" {
			codes[f.Code] = true
		}
		var c struct {
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal(f.Payload, &c)
		if c.Kind != "" {
			kinds[c.Kind] = true
		}
	}
	for _, k := range []string{"choice", "multi", "confirm", "form", "text"} {
		if !kinds[k] {
			t.Errorf("fixture 缺 kind %q 的用例（新增 kind 必须过 §9 fixture）", k)
		}
	}
	if !targets["tool"] || !targets["component"] {
		t.Errorf("fixture 必须同时覆盖 tool 与 component 两条入口: %v", targets)
	}
	for _, code := range []string{"too_large", "options_count", "form_field_count", "submit_mode_invalid"} {
		if !codes[code] {
			t.Errorf("fixture 缺错误码 %q 的用例：%s", code, strings.Join(sortedKeys(codes), ", "))
		}
	}
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
