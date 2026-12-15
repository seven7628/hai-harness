// catalog_test.go 目录的棘轮：**名字集合、必填、长度、token 预算、例子能否跑通**。
//
// 这一组断言的存在理由（S4）：目录是模型选类型的唯一依据，而它是**手写文本**。
// 手写文本与代码词表之间只有两种结局：一条测试盯着，或早晚漂移。五条：
//
//	① 名字集合与 `types`+`presets` **完全相等**（多一个少一个都红）；
//	② 每条都有 when/whenNot/required（when 为空 = 模型只能靠 desc 猜场合）；
//	③ desc ≤60 字符（全表 28 行 = 28 句 desc，超了就是每轮多付钱）；
//	④ 全表渲染成工具结果 ≤600 token（口径 = `lab/measure-blocks-encoding.mjs` 的 est）；
//	⑤ 每个类型的最小例子都能过 Validate（目录教的写法必须真能跑）。
package render_ui

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unicode/utf8"
)

// estTokens 与 `desktop/app/lab/measure-blocks-encoding.mjs` 的 `est` 逐字同一口径：
// ASCII 字符 /4 + CJK 字符 ×1（仓里 agents 的兜底是 chars/4，对中文低估 4 倍）。
func estTokens(s string) int {
	cjk := 0
	for _, r := range s {
		switch {
		case r >= 0x4e00 && r <= 0x9fff, // CJK 统一表意
			r >= 0x3000 && r <= 0x303f, // CJK 标点
			r >= 0xff00 && r <= 0xffef: // 全角
			cjk++
		}
	}
	ascii := utf8.RuneCountInString(s) - cjk
	tokens := ascii/4 + cjk
	if ascii%4 != 0 {
		tokens++ // 向上取整（与 JS 的 Math.ceil 同结果）
	}
	return tokens
}

// codeVocabulary 代码里的词表（原语 + 预设），按代码顺序 —— 目录必须与它相等。
func codeVocabulary() []string {
	out := make([]string, 0, len(types)+len(presets))
	for _, t := range types {
		out = append(out, t.name)
	}
	for _, p := range presets {
		out = append(out, p.name)
	}
	return out
}

// requiredOf 代码里声明的必填 props（目录的 `required` 必须与它一致）。
func requiredOf(name string) []string {
	out := []string{}
	if p, ok := presetOf(name); ok {
		for _, d := range p.props {
			if d.required {
				out = append(out, d.name)
			}
		}
		return out
	}
	def, _ := typeOf(name)
	for _, d := range def.props {
		if d.required {
			out = append(out, d.name)
		}
	}
	return out
}

// sortedCatalogNames 名字的稳定排序（测试用：比较两个集合时忽略顺序、保留可读的失败信息）。
func sortedCatalogNames(entries []CatalogEntry) []string {
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	sort.Strings(names)
	return names
}

// ① 名字集合完全相等：多一个（目录里有、代码没有 → 模型会写一个不存在的类型）红；
// 少一个（代码有、目录没有 → 模型根本不知道它存在）也红。
func TestCatalogCoversVocabulary(t *testing.T) {
	entries, err := Catalog()
	if err != nil {
		t.Fatalf("目录加载失败：%v", err)
	}
	want := codeVocabulary()
	got := sortedCatalogNames(entries)
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Fatalf("目录与代码词表不相等\n目录(%d): %s\n代码(%d): %s",
			len(got), strings.Join(got, " "), len(sortedWant), strings.Join(sortedWant, " "))
	}
	if len(want) != 28 {
		t.Fatalf("代码词表 = %d 个（24 原语 + 4 预设），目录断言的口径要跟着改", len(want))
	}
}

// ①-b 每条都有 when/whenNot/required，且 required 与代码声明逐字一致。
func TestCatalogEntriesComplete(t *testing.T) {
	entries, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.TrimSpace(e.When) == "" || strings.TrimSpace(e.WhenNot) == "" {
			t.Errorf("%s: when/whenNot 必填（模型靠它们选类型，不靠 desc）", e.Name)
		}
		if e.Required == nil {
			t.Errorf("%s: required 必须是数组（没有必填就写 []，不能省 —— 省了分不清「没有」和「忘了」）", e.Name)
		}
		want := requiredOf(e.Name)
		if !reflect.DeepEqual(e.Required, want) {
			t.Errorf("%s: required = %v，代码词表是 %v（目录与 props 声明漂移了）", e.Name, e.Required, want)
		}
		if !isCatalogGroup(e.Group) {
			t.Errorf("%s: group = %q 不在 %v 里", e.Name, e.Group, catalogGroups)
		}
	}
}

// ③ desc ≤60 字符（按 rune 数，不按字节：中文一个字算一个）。
func TestCatalogDescsAreShort(t *testing.T) {
	entries, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if n := utf8.RuneCountInString(e.Desc); n > 60 {
			t.Errorf("%s: desc = %d 字符 > 60：%s", e.Name, n, e.Desc)
		}
	}
}

// ④ 全表 ≤600 token。这是「目录是工具结果、不是提示词」那条设计的成本上限：
// 28 行一次查完，模型不必分组查 5 次（5 次 = 5 个工具结果，更贵）。
func TestCatalogTokenBudget(t *testing.T) {
	out, err := NewCatalogTool().Call(context.Background(), catalogToolName, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	n := estTokens(out)
	t.Logf("全表 %d 字符 / %d token", utf8.RuneCountInString(out), n)
	byGroup := map[string]int{}
	entries, _ := Catalog()
	for _, e := range entries {
		byGroup[e.Group] += estTokens(catalogLine(e)) + 1 // +1 = 换行
	}
	for _, g := range catalogGroups {
		t.Logf("  %-8s %2d 个 ~%3d token", g, len(entriesInGroup(entries, g)), byGroup[g])
	}
	if n > 600 {
		t.Fatalf("全表 = %d token > 600（每行再长一点就变成「常驻又搬家了」）：\n%s", n, out)
	}
}

// ⑤ 目录给的例子必须**真能跑通**（否则目录在教模型写一个会被拒的元组）。
func TestCatalogExamplesAreValid(t *testing.T) {
	entries, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		ex, err := catalogExample(e.Name)
		if err != nil {
			t.Fatalf("%s: 生成例子失败：%v", e.Name, err)
		}
		var blocks []any
		if err := json.Unmarshal([]byte(ex), &blocks); err != nil {
			t.Fatalf("%s: 例子不是合法 JSON：%v\n%s", e.Name, err, ex)
		}
		wrapped, _ := json.Marshal([]any{blocks}) // Validate 吃的是 blocks 数组本身（不是 {version,blocks} 外壳）
		if _, err := Validate(wrapped); err != nil {
			t.Fatalf("%s: 目录里的例子被自己的校验器拒了：%v\n%s", e.Name, err, ex)
		}
	}
}

// 单类型输出：签名（buildSignature）+ when/whenNot + 例子；预设还要给展开深度。
func TestCatalogDetail(t *testing.T) {
	out, err := CatalogDetail("Compare")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Compare（preset）", "签名: Compare {", "when:", "whenNot:", "例: [\"Compare\"", "深 4"} {
		if !strings.Contains(out, want) {
			t.Fatalf("Compare 详情缺 %q：\n%s", want, out)
		}
	}
	card, err := CatalogDetail("Card")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(card, "展开:") {
		t.Fatalf("Card 是原语，不该有「展开」行：\n%s", card)
	}
	if !strings.Contains(card, "子节点: any") {
		t.Fatalf("Card 的子节点策略必须是 any：\n%s", card)
	}
}

// 参数错误要**可教**：未知类型给全表名单，未知分组给组名，两个都给要拒绝（歧义不静默）。
func TestCatalogToolArgs(t *testing.T) {
	tool := NewCatalogTool()
	ctx := context.Background()
	if _, err := tool.Call(ctx, catalogToolName, `{"type":"Foo"}`); err == nil || CodeOf(err) != CodeUnknownType {
		t.Fatalf("未知类型必须报 %s，实际 %v", CodeUnknownType, err)
	} else if !strings.Contains(err.Error(), "KpiCard") {
		t.Fatalf("未知类型的错误必须给可用名单：%v", err)
	}
	if _, err := tool.Call(ctx, catalogToolName, `{"group":"nope"}`); err == nil || !strings.Contains(err.Error(), "layout") {
		t.Fatalf("未知分组必须列组名：%v", err)
	}
	if _, err := tool.Call(ctx, catalogToolName, `{"type":"Card","group":"layout"}`); err == nil {
		t.Fatal("type+group 同时给必须拒绝（静默取其一 = 模型以为在看分组）")
	}
	out, err := tool.Call(ctx, catalogToolName, `{"group":"input"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "KpiCard") || !strings.Contains(out, "Button") {
		t.Fatalf("group 过滤没生效：\n%s", out)
	}
	if strings.Contains(out, "[preset]") {
		t.Fatalf("单组输出不该带别的组头：\n%s", out)
	}
}

// TestWriteCatalogSnapshot 把工具的三类输出写到 $RENDER_UI_CATALOG_OUT（供 TS 侧
// `test-render-ui-catalog.mjs` 读**同一份**字节：目录渲染只有 Go 一个实现，JS 不重写）。
//
// 与 `TestWriteSchemaSnapshot` 同一手段（Go 写、JS 只读原始字节）：没设环境变量 =
// 普通 `go test` 里什么都不做。
func TestWriteCatalogSnapshot(t *testing.T) {
	out := os.Getenv("RENDER_UI_CATALOG_OUT")
	if out == "" {
		t.Skip("RENDER_UI_CATALOG_OUT 未设置（只有 npm run test:render-ui-catalog 需要它）")
	}
	tool := NewCatalogTool()
	ctx := context.Background()
	full, err := tool.Call(ctx, catalogToolName, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string]string{}
	for _, g := range catalogGroups {
		text, err := tool.Call(ctx, catalogToolName, `{"group":"`+g+`"}`)
		if err != nil {
			t.Fatal(err)
		}
		groups[g] = text
	}
	entries, err := Catalog()
	if err != nil {
		t.Fatal(err)
	}
	details := map[string]string{}
	for _, e := range entries {
		text, err := CatalogDetail(e.Name)
		if err != nil {
			t.Fatal(err)
		}
		details[e.Name] = text
	}
	payload := map[string]any{
		"full":      full,
		"groups":    groups,
		"details":   details,
		"names":     sortedCatalogNames(entries),
		"tool_desc": tool.Description(), // 常驻成本的一项（test-render-ui-budget ④ 读它）
	}
	b, err := json.Marshal(payload) // map 键排序 → 字节稳定
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

// too_deep 的文案必须说清**预设也占层**（S4）。
//
// 模型最常踩的坑不是「手写了 5 层 Card」，而是「Card 里放一个 Compare」——
// Compare 展开成 Card>Row>Column>Heading 正好 4 层，套在任何容器里都是 5 层。
// 报「深度 5 > 4」而不同时说这条，模型只会继续拆 Card，改三次还是红的。
func TestTooDeepMessageNamesPresetDepth(t *testing.T) {
	tree := []any{[]any{"Card", map[string]any{}, []any{"Compare", map[string]any{
		"items": []any{[]any{"A", "a"}, []any{"B", "b"}},
	}}}}
	raw, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Validate(raw); CodeOf(err) != CodeTooDeep {
		t.Fatalf("Card>Compare 应当是 %s，实际 %v", CodeTooDeep, err)
	} else if !strings.Contains(err.Error(), "Compare 展开就是 4 层") {
		t.Fatalf("too_deep 的文案必须点名预设占层（否则模型只会继续拆 Card）：%v", err)
	}
}
