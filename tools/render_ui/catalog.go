// catalog.go 块类型**目录**（§6 的中间层：常驻只留 8 个名字，完整词表按需查）。
//
// 为什么目录是**文件**而不是 Go 里的 map：同一份词表有两个消费者 ——
//
//	· Go：`ui_catalog` 工具（模型按需查，结果是工具结果，不进 schema）；
//	· TS：`desktop/app/src/components/blocks/registry.ts` 的 `description`。
//
// 两套手写的描述必然漂移（S4 之前 registry 里就有 24 句人话描述、Go 里另有一套签名）。
// 所以 `catalog.json` 是**唯一真相**：Go 用 go:embed 读，TS 用 import 读。
//
// 三条硬纪律（改之前先读）：
//  1. **目录不进 schema**（§5）。`render_ui` 的 description 只写 8 个常驻名 + 一句
//     「完整目录调 ui_catalog」；把 28 条抄进去 = 每轮多付钱，且「加组件 0 字节」作废。
//  2. **目录不许手抄第二份**。`TestCatalogCoversVocabulary` 断言目录与 `types`+`presets`
//     的**名字集合完全相等**（多一个少一个都红）、`required` 与代码里的 props 声明相等。
//  3. **输出是工具结果，不是提示词**。全表 ≤600 token（`TestCatalogTokenBudget`）；
//     `when/whenNot` 只在**单类型**查询里展开 —— 全表每行塞两句就是把 600 撑成 1500。
package render_ui

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

//go:embed catalog.json
var catalogJSON []byte

// CatalogEntry 目录里的一条（一个类型/预设）。
//
// `Desc` ≤60 字符（`TestCatalogDescsAreShort`）；`When/WhenNot` 是**选择**的判据
// （"什么时候用这个、什么时候别用"），与签名互补：签名说形状，when 说场合。
type CatalogEntry struct {
	Name     string   `json:"name"`
	Group    string   `json:"group"`
	Desc     string   `json:"desc"`
	When     string   `json:"when"`
	WhenNot  string   `json:"whenNot"`
	Required []string `json:"required"`
}

type catalogDoc struct {
	Version int            `json:"version"`
	About   string         `json:"about"`
	Groups  []string       `json:"groups"`
	Types   []CatalogEntry `json:"types"`
}

// catalogGroups 组的**展示顺序**（预设在前：它们是默认出口，§3）。
// 与 catalog.json 的 `groups` 必须一致（`TestCatalogGroups`）。
var catalogGroups = []string{"preset", "layout", "content", "input", "status"}

// catalog 进程内唯一副本（go:embed 的字节是构建产物，解析失败 = 打包坏了，不是运行期错误）。
var (
	catalog     catalogDoc
	catalogErr  error
	catalogByID map[string]CatalogEntry
)

func init() {
	if err := json.Unmarshal(catalogJSON, &catalog); err != nil {
		catalogErr = fmt.Errorf("tools/render_ui/catalog.json 解析失败：%w", err)
		return
	}
	if err := validateCatalog(catalog); err != nil {
		catalogErr = err
		return
	}
	catalogByID = make(map[string]CatalogEntry, len(catalog.Types))
	for _, e := range catalog.Types {
		catalogByID[e.Name] = e
	}
}

// Catalog 返回目录条目的只读副本（按文件顺序：预设 → 布局 → 内容 → 输入 → 状态）。
// 解析/校验失败时返回错误（**不静默降级成空表**：空目录会让模型以为「没有块类型」）。
func Catalog() ([]CatalogEntry, error) {
	if catalogErr != nil {
		return nil, catalogErr
	}
	return append([]CatalogEntry(nil), catalog.Types...), nil
}

// validateCatalog 目录自身的形状（与代码词表的一致性由测试断言，不在这里做 ——
// init 里不该跑「目录 vs types」这种会随组件增减变化的比较）。
func validateCatalog(doc catalogDoc) error {
	if len(doc.Types) == 0 {
		return fmt.Errorf("catalog.json 是空的")
	}
	seen := make(map[string]bool, len(doc.Types))
	for _, e := range doc.Types {
		if e.Name == "" {
			return fmt.Errorf("catalog.json 有条目缺 name")
		}
		if seen[e.Name] {
			return fmt.Errorf("catalog.json 里 %s 重复", e.Name)
		}
		seen[e.Name] = true
		if e.Group == "" {
			return fmt.Errorf("catalog.json 的 %s 缺 group", e.Name)
		}
		if e.Desc == "" || e.When == "" || e.WhenNot == "" {
			return fmt.Errorf("catalog.json 的 %s 缺 desc/when/whenNot（三者都是必填：模型靠 when 选类型）", e.Name)
		}
	}
	return nil
}

// ─────────────────────────── 渲染（工具结果） ───────────────────────────

// CatalogTable 紧凑全表：一行一个类型（名字 — 一句话 · 必填 · when）。
//
// `group` 非空 = 只看一组。输出**纯文本**：没有 JSON 外壳、没有 schema，模型扫一眼就能选。
// 空组/未知组的处理在调用方（ui_catalog 的 Call），这里只负责把给定条目排干净。
func CatalogTable(entries []CatalogEntry) string {
	var b strings.Builder
	first := true
	for _, g := range catalogGroups {
		group := entriesInGroup(entries, g)
		if len(group) == 0 {
			continue
		}
		if !first {
			b.WriteByte('\n')
		}
		first = false
		b.WriteString("[" + g + "]\n")
		for _, e := range group {
			b.WriteString(catalogLine(e))
			b.WriteByte('\n')
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// catalogLine 全表的一行：`Name — desc · 必填: a,b · when: …`。
//
// 「必填: -」而不是省略这一段：省略会让「没有必填 props」和「忘了写」长得一样。
func catalogLine(e CatalogEntry) string {
	req := "-"
	if len(e.Required) > 0 {
		req = strings.Join(e.Required, ",")
	}
	return e.Name + " — " + e.Desc + " · 必填: " + req + " · when: " + e.When
}

func entriesInGroup(entries []CatalogEntry, group string) []CatalogEntry {
	out := make([]CatalogEntry, 0, len(entries))
	for _, e := range entries {
		if e.Group == group {
			out = append(out, e)
		}
	}
	return out
}

// CatalogDetail 单个类型的详情：签名（buildSignature，与错误回教同一份）+ when/whenNot +
// 子节点策略 + 一个**可直接运行**的最小例子（`TestCatalogExamplesAreValid` 逐条校验）。
//
// 为什么不返 JSON Schema：签名是人话（`stats: [[label,value]] 1-8`），比 schema 短一个量级，
// 而且与「写错了」时的错误文案逐字同源（模型两次看到同一句话，第二次才记得住）。
func CatalogDetail(name string) (string, error) {
	if catalogErr != nil {
		return "", catalogErr
	}
	e, ok := catalogByID[name]
	if !ok {
		return "", fail(CodeUnknownType, "未知类型 %s；可用：%s（ui_catalog 不传参看全表，或 group=layout 分组看）",
			name, catalogNameList())
	}
	sig, children, expand, err := catalogSignature(name)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(name + "（" + e.Group + "）\n")
	b.WriteString("签名: " + sig + "\n")
	b.WriteString("子节点: " + children + "\n")
	if expand != "" {
		b.WriteString("展开: " + expand + "\n")
	}
	b.WriteString("when: " + e.When + "\n")
	b.WriteString("whenNot: " + e.WhenNot + "\n")
	ex, err := catalogExample(name)
	if err != nil {
		return "", err
	}
	b.WriteString("例: " + ex)
	return b.String(), nil
}

// catalogSignature 签名 + 子节点策略 + （预设）展开形状 —— 全部从代码词表取，不手抄。
func catalogSignature(name string) (sig, children, expand string, err error) {
	if p, ok := presetOf(name); ok {
		return p.signature(), "无（预设不接受子节点，内容写进 props）", presetExpansionShape(p), nil
	}
	def, ok := typeOf(name)
	if !ok {
		return "", "", "", fail(CodeUnknownType, "未知类型 %s；可用：%s", name, catalogNameList())
	}
	switch def.children {
	case childrenAny:
		children = "any（块 + 正文）"
	case childrenText:
		children = "text（只接受正文）"
	case childrenTabs:
		children = "只接受 Tab"
	default:
		children = "无（叶子）"
	}
	return def.signature(), children, "", nil
}

// presetExpansionShape 预设展开后的形状摘要 + 深度（如 `Card>Row>Column>Heading…（深 4）`）。
//
// 为什么要它：预设**各占几层**是模型最容易踩的坑（`Compare` 展开到第 4 层，再套一层
// Card 就是 too_deep 5）。这句话必须与展开函数同源，所以由 expand 的输出算，不手写。
func presetExpansionShape(p presetDef) string {
	props := minimalProps(p.props)
	root := p.expand(props)
	names, depth := deepestPath(root)
	shape := strings.Join(names, ">")
	if depth >= MaxDepth {
		shape += fmt.Sprintf("（深 %d，只能放根层）", depth)
	} else {
		shape += fmt.Sprintf("（深 %d）", depth)
	}
	return shape
}

// deepestPath 沿「第一个块子节点」走到最深，返回路径上的类型名与深度。
func deepestPath(raw any) ([]string, int) {
	var names []string
	depth := 0
	cur := raw
	for {
		name, _, children, err := parseNode(cur)
		if err != nil {
			break
		}
		names = append(names, name)
		depth++
		var next any
		for _, c := range children {
			if _, isStr := c.(string); isStr {
				continue
			}
			next = c
			break
		}
		if next == nil {
			break
		}
		cur = next
	}
	return names, depth
}

// catalogNameList 全部名字（错误信息用：模型拿到「有哪些」比拿到「没有这个」有用得多）。
func catalogNameList() string {
	names := make([]string, 0, len(catalog.Types))
	for _, e := range catalog.Types {
		names = append(names, e.Name)
	}
	return strings.Join(names, " ")
}

// CatalogGroups 组名（TS/文档共用一份顺序）。
func CatalogGroups() []string {
	return append([]string(nil), catalogGroups...)
}

// catalogExample 一个**能直接跑通**的最小例子（只写必填 props + 该类型必需的子节点）。
//
// 为什么由代码生成而不是在 JSON 里手写 28 个例子：手写的例子会在 props 词表变化时
// 静默过期（变成「目录教模型写一个会被拒的元组」），而生成式的例子由 props 声明驱动，
// 且 `TestCatalogExamplesAreValid` 逐条过 Validate —— 目录与校验器不可能分叉。
func catalogExample(name string) (string, error) {
	var props map[string]any
	if p, ok := presetOf(name); ok {
		props = minimalProps(p.props)
	} else if def, ok := typeOf(name); ok {
		props = minimalProps(def.props)
	} else {
		return "", fail(CodeUnknownType, "未知类型 %s", name)
	}
	node := []any{name, props}
	switch {
	case name == "Tabs":
		// 空 Tabs 是 props_invalid（§8 绝不空白）：例子必须自带一个 Tab。
		node = append(node, []any{"Tab", map[string]any{"label": "页签一"}, "正文"})
	case name == "List":
		// List 的树级规则：items 或正文至少一样（列表项）。
		node = append(node, "要点")
	default:
		if def, ok := typeOf(name); ok && def.children == childrenText {
			node = append(node, "正文")
		}
	}
	b, err := json.Marshal(node)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// minimalProps 只写必填 props（缺省值不写：省字符，且与「缺省即合理」一致）。
func minimalProps(defs []propDef) map[string]any {
	out := make(map[string]any)
	for _, p := range defs {
		if p.required {
			out[p.name] = exampleValue(p)
		}
	}
	return out
}

// exampleValue 按 kind 生成一个**类型正确**的占位值（形状对了，模型才知道该写什么）。
func exampleValue(p propDef) any {
	switch p.kind {
	case "enum":
		if len(p.values) > 0 {
			return p.values[0]
		}
	case "int_enum":
		if len(p.ints) > 0 {
			return p.ints[0]
		}
	case "pairs":
		// 项数下限要满足（Radio.options 是 2-8）：只写一条会被 props_invalid 拒掉。
		n := p.min
		if n < 1 {
			n = 1
		}
		pairs := make([]any, 0, n)
		for i := 0; i < n; i++ {
			// 第一格是键/值（A/B/…），第二格是给人看的那半（说明/标签）—— 两格相同会让
			// 「[[label,value]]」看起来像一个重复的占位符，模型容易只写一格。
			pairs = append(pairs, []any{fmt.Sprintf("%c", 'A'+i%26), "…"})
		}
		return pairs
	case "pair":
		return []any{"A", "B"}
	case "cols":
		return []any{[]any{"列"}}
	case "rows":
		return []any{[]any{"…"}}
	case "strings":
		return []any{[]any{"…"}}
	case "bool":
		return true
	case "range":
		return p.min
	case "action_id":
		return "retry"
	case "name_id":
		return "field"
	case "object":
		return map[string]any{}
	}
	return "…"
}
