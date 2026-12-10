package render_ui

// 共享 fixture（仓库根 `testdata/blocks/*.json`）驱动的校验测试。
//
// 同一批文件被两端读：Go 侧本测试、TS 侧 `desktop/app/scripts/test-block-spec.mjs`
// （`src/lib/blockSpec.ts`）。两端漂移没有任何别的信号 —— 「工具收了、组件画不出来」或
// 「前端能画、模型被拒」都只会表现成用户看到的空白，所以这里必须谁放宽谁红。

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

type blockFixture struct {
	Name   string `json:"name"`
	Expect string `json:"expect"` // accept | reject
	Code   string `json:"code"`   // 仅 reject：期望错误码（与 blockSpec.ts 逐字一致）
	Why    string `json:"why"`
	Build  string `json:"build"` // "" | "cycle"（把 payload.blocks[0] 塞进自己的子节点）
	// ExpandsTo 只有「预设只是糖」那条 fixture 带：手写等价原语树。展开结果必须与它
	// **逐字节**相同（canonicalJson 相等），否则「预设」就变成了第二套渲染器。
	ExpandsTo json.RawMessage `json:"expandsTo"`
	Payload   json.RawMessage `json:"payload"`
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

// TestBlockFixturesCoverage 守住「8 个错误码 + 24 个原语 + 4 个预设各有用例」的下限。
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
	// 24 个原语（S3：16 只读 + 8 交互）必须在 accept 用例里出现过（一条就够：045/046 是
	// 全覆盖的那两条）。名单从 `types` 派生，数量单独钉 —— 见 wantPrimitives 的注释。
	accepted := map[string]bool{}
	for _, f := range fx {
		if f.Expect != "accept" {
			continue
		}
		for _, tname := range typeNamesIn(f.Payload) {
			accepted[tname] = true
		}
	}
	if got := len(primitiveNames()); got != wantPrimitives {
		t.Errorf("代码词表 %d 个原语 ≠ %d（S3：16 只读 + 8 交互）；加/删原语要同时改 fixture 与这个数",
			got, wantPrimitives)
	}
	for _, def := range primitiveNames() {
		if !accepted[def] {
			t.Errorf("accept fixture 缺类型 %q（S3 的 %d 个原语：%s）", def, wantPrimitives, typeNames())
		}
	}
	// 4 个预设也必须各有一条 accept 用例（夹具里出现即可 —— 展开等价另有一条断言）。
	presetSeen := map[string]bool{}
	for _, f := range fx {
		for _, tname := range typeNamesIn(f.Payload) {
			presetSeen[tname] = true
		}
	}
	for _, p := range presets {
		if !presetSeen[p.name] {
			t.Errorf("accept fixture 缺预设 %q（预设不是第二套渲染器，但必须有糖的用例）", p.name)
		}
	}
	if len(fx) < 12 {
		t.Errorf("共享 fixture 至少 12 条（现在 %d）", len(fx))
	}
}

// wantPrimitives S3 的原语数 = 16 只读（S1 9 + S2 7）+ 8 交互。
//
// 为什么名单派生、数量却单独钉一个数：覆盖下限若**只**从 `types` 派生，删掉一个组件就只会
// 让 `types` 少一项，覆盖断言照样绿（「拿词表校验词表」是空断言）。这个常量是「删组件也
// 必须改测试」的那一半；另一半是 catalog_test 的 28 个名字（目录 ⇄ 代码词表相等）。
const wantPrimitives = 24

// primitiveNames 覆盖下限用的原语名 —— **从 `types`（spec.go 的唯一词表）派生**，不再手抄
// 第二份。手抄的那份在 S3 加了 8 个交互原语后没跟上：删掉 `046-all-interactive-types.json`
// 时 Go 侧仍然全绿，只有 TS 侧（blockSpec.ts 的 24 个）红了 —— 防漂移的闸门缺了一半。
func primitiveNames() []string {
	out := make([]string, 0, len(types))
	for _, t := range types {
		out = append(out, t.name)
	}
	return out
}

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
			// 从下标 1 起（x 可能为空数组：先切片再遍历会 panic —— fixture 里
			// Table/List 的空 items 就是这种）。
			for i, it := range x {
				if i == 0 {
					continue
				}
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

// TestPresetExpansionIsSugar 预设只是糖：展开结果与**手写等价原语**逐字节相同。
//
// 这条断言的意图（§11 风险表「预设不够用导致模型硬套」的反面）：预设不能偷偷长成第二套
// 渲染器 —— 它的全部语义都必须是原语的那棵树。用 canonicalJson 比，因为那才是字节口径
// （8 KB 上限与实例 id 的种子）；比「肉眼一样」不算数。
//
// 夹具形如 `{"payload":{…预设…},"expandsTo":{"blocks":[…原语…]}}`；同一份文件被 TS 侧
// `npm run test:block-spec` 读（两端各断言一次，防止一侧改了展开拓扑）。
func TestPresetExpansionIsSugar(t *testing.T) {
	checked := 0
	for _, f := range loadFixtures(t) {
		if len(f.ExpandsTo) == 0 {
			continue
		}
		checked++
		var src, want struct {
			Blocks []any `json:"blocks"`
		}
		decode := func(raw json.RawMessage, into any) {
			t.Helper()
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber() // 与 Validate 同口径：数字停在原始词法上
			if err := dec.Decode(into); err != nil {
				t.Fatalf("%s: %v", f.file, err)
			}
		}
		decode(f.Payload, &src)
		decode(f.ExpandsTo, &want)
		got := canonicalJSON(ExpandPresets(src.Blocks))
		exp := canonicalJSON(want.Blocks)
		if got != exp {
			t.Fatalf("%s · %s：展开结果与手写原语不是逐字节相同\n展开: %s\n手写: %s", f.file, f.Name, got, exp)
		}
		// 糖不能绕过校验：带预设的入参必须照样过工具校验（节点数/深度按展开后的算）。
		if err := NewTool().ValidParams(context.Background(), name, string(f.Payload)); err != nil {
			t.Fatalf("%s：带预设的树应当通过校验，实际失败: %v", f.file, err)
		}
	}
	if checked == 0 {
		t.Fatal("共享 fixture 缺 expandsTo：预设糖的逐字节断言必须存在")
	}
}
