// 块树规范 v1（S1 的 9 个只读原语）—— 编码、上限、校验。
//
// 规范：docs/agentic-ui/40-blocks.md §2（元组编码）、§3.2（原语）、§4（组合规则）、§8（降级）。
//
// 为什么校验器长这样：
//   - **元组不是对象**：`[type, props?, ...children]`，字符串子节点 = 该块的正文。
//     对象形态（`{"$":type,...}`）只为旧消息回放保留 —— 新输出只认元组（§2 最后一行）。
//   - **错误要可教**：每条拒绝都写清「哪个类型、哪一项、该写什么」，未知类型只返**那一个**
//     类型的问题（附签名），因为模型当轮就能自纠，不需要重读文档。
//   - **两端同口径**：错误码与本文件的上限被 `testdata/blocks/*.json` 钉住，Go（本包）与
//     TS（desktop/app/src/lib/blockSpec.ts）读**同一批文件**；谁放宽谁红。这是唯一的防漂移手段。
//   - **注册表不是 schema**：类型清单**永远不进**工具 schema（§5 前缀缓存）。加组件只动这里，
//     `tools` 段字节不变（`npm run test:render-ui-schema` 的快照守这条）。
package render_ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strings"
)

// 硬上限（§4：深度 ≤ 4、节点 ≤ 40、整树 ≤ 8 KB）。改一处就要同步 blockSpec.ts 与 fixture。
const (
	MaxBytes = 8192 // 整树规范化后的 UTF-8 字节
	MaxNodes = 40   // 块节点数（字符串正文不算节点）
	MaxDepth = 4    // 根节点算第 1 层
)

// 错误码（闭集，与 blockSpec.ts 的 BlockErrorCode 逐字一致）。
//
// 前端按码分流（决定画什么、给模型什么建议），所以「同一个输入在两端报同一个码」是协议，
// 不是实现细节。新增码是协议变更 —— 要同时改两端的词表与 fixture。
const (
	CodeBadShape        = "bad_shape"        // 不是元组/对象/字符串，或 type 不是非空字符串，或 version ≠ 1
	CodeTooLarge        = "too_large"        // 规范化后 > 8 KB
	CodeUnknownType     = "unknown_type"     // type 不在 S1 闭集
	CodePropsInvalid    = "props_invalid"    // props 不是对象 / 字段类型/枚举不对 / 未知字段
	CodeChildrenInvalid = "children_invalid" // 子节点类型不被该容器接受
	CodeCycle           = "cycle"            // 自引用（JSON 写不出来，但宿主/插件可以构造）
	CodeTooDeep         = "too_deep"         // 深度 > 4
	CodeTooManyNodes    = "too_many_nodes"   // 节点数 > 40
)

// Error 带稳定错误码的校验失败（与 question.ComponentError 同一套路：
// errors.As 取码，文案直接回给模型）。
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// CodeOf 取校验失败的错误码；不是校验错误返回 ""（与 question.ComponentErrorCode 同语义）。
func CodeOf(err error) string {
	if e, ok := err.(*Error); ok {
		return e.Code
	}
	return ""
}

func fail(code, format string, args ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// 子节点策略（§4 第一条：容器声明可放的子类型）。
const (
	childrenAny  = "any"  // 任意块 + 正文
	childrenText = "text" // 只接受字符串正文（放块就是 children_invalid）
	childrenNone = "none" // 叶子：不接受任何子节点
)

type propDef struct {
	name     string
	kind     string   // string | enum | int_enum | keyvalue
	values   []string // enum 取值
	ints     []int    // int_enum 取值
	required bool
}

type typeDef struct {
	name     string
	children string
	props    []propDef
}

// 词表：S1 的 9 个只读原语。**顺序即错误信息里的顺序**（投影稳定）。
//
// 不在这里的东西（别顺手加）：`Table/List/Code/Image`（S2）、`Button/Input/…`（S3）、
// `Tabs/Tab`（S2 的 Tab 容器）。它们出现在模型输出里就是 `unknown_type` —— 见 below。
var types = []typeDef{
	{name: "Card", children: childrenAny, props: []propDef{
		{name: "title", kind: "string"}, {name: "subtitle", kind: "string"},
		{name: "gap", kind: "enum", values: []string{"s", "m", "l"}},
	}},
	{name: "Row", children: childrenAny, props: []propDef{{name: "gap", kind: "enum", values: []string{"s", "m", "l"}}}},
	{name: "Column", children: childrenAny, props: []propDef{{name: "gap", kind: "enum", values: []string{"s", "m", "l"}}}},
	{name: "Text", children: childrenText},
	{name: "Heading", children: childrenText, props: []propDef{{name: "level", kind: "int_enum", ints: []int{2, 3, 4}}}},
	{name: "Badge", children: childrenText, props: []propDef{
		{name: "tone", kind: "enum", values: []string{"neutral", "accent", "success", "warning", "danger"}},
	}},
	{name: "Divider", children: childrenNone},
	{name: "KeyValue", children: childrenNone, props: []propDef{{name: "items", kind: "keyvalue", required: true}}},
	{name: "Alert", children: childrenText, props: []propDef{
		{name: "level", kind: "enum", values: []string{"info", "warn", "error"}},
		{name: "title", kind: "string"},
	}},
}

func typeOf(name string) (typeDef, bool) {
	for _, t := range types {
		if t.name == name {
			return t, true
		}
	}
	return typeDef{}, false
}

// signature 该类型的正确签名（错误回教只返**这一个**类型的签名，§6 的错误回教层）。
func (t typeDef) signature() string {
	parts := make([]string, 0, len(t.props))
	for _, p := range t.props {
		v := "string"
		switch p.kind {
		case "enum":
			v = strings.Join(p.values, "|")
		case "int_enum":
			ss := make([]string, len(p.ints))
			for i, n := range p.ints {
				ss[i] = fmt.Sprint(n)
			}
			v = strings.Join(ss, "|")
		case "keyvalue":
			v = "[[label,value]]"
		}
		name := p.name
		if !p.required {
			name += "?"
		}
		parts = append(parts, name+": "+v)
	}
	body := "{}"
	if len(parts) > 0 {
		body = "{ " + strings.Join(parts, ", ") + " }"
	}
	return t.name + " " + body
}

// typeNames 词表名字（错误信息与工具描述共用，一处定义）。
func typeNames() string {
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = t.name
	}
	return strings.Join(names, " ")
}

// textRule 该类型对「放块子节点」的拒绝文案（§4 第一条的精确错误）。
func (t typeDef) textRule(childType string) error {
	switch t.children {
	case childrenNone:
		return fail(CodeChildrenInvalid, "%s 是叶子，不接受子节点（收到 %s）；内容放进 props 里", t.name, childType)
	case childrenText:
		return fail(CodeChildrenInvalid, "%s 只接受正文文本，收到 %s；要放块请用 Card/Row/Column", t.name, childType)
	}
	return nil
}

// ─────────────────────────── 规范化 ───────────────────────────

// Stats 一次成功校验的读数（工具结果那一行用它）。
type Stats struct {
	Nodes int      // 块节点数
	Types []string // 出现过的类型（首次出现顺序，去重）
}

// Validate 校验整棵 blocks 数组（已 JSON 解码的 any）。
//
// 校验顺序固定（TS 侧逐条照抄，否则同一份输入在两端会报不同的码）：
//  1. blocks 必须是数组 → 2. 规范化后 > 8 KB → 3. 逐节点：节点数 → 深度 → 环 → 形状 →
//     类型 → props → 子节点。
func Validate(raw json.RawMessage) (Stats, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return Stats{}, fail(CodeBadShape, "blocks 必须是数组（收到缺失）；形状：[\"Card\",{...},[\"Text\",{},\"正文\"]]")
	}
	var blocks any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&blocks); err != nil {
		return Stats{}, fail(CodeBadShape, "blocks 不是合法 JSON：%v", err)
	}
	return ValidateValue(blocks)
}

// ValidateValue 校验**已解码**的 blocks 值（宿主/测试用：环只能这样构造 —— JSON 写不出来）。
// 与 Validate 是同一条路径：只是省掉解码，规则一字不改。
func ValidateValue(blocks any) (Stats, error) {
	arr, ok := blocks.([]any)
	if !ok {
		return Stats{}, fail(CodeBadShape, "blocks 必须是数组（收到 %s）；形状：[\"Card\",{...},[\"Text\",{},\"正文\"]]", jsonKind(blocks))
	}
	// 空树是**形状错误**，不是「画成了 0 块」（2026-12 复核 S2）：两端过去都接受 []，
	// 工具回 "rendered 0 blocks []"、前端 `return null` —— 模型以为画了，屏幕上空无一物。
	// 与 S1 的「绝不空白」同一条纪律：要么说清哪里错，要么真的画出东西。
	if len(arr) == 0 {
		return Stats{}, fail(CodeBadShape, "blocks 至少要有 1 个块（收到空数组）；一次 render_ui 画一块界面，没有内容就别调用")
	}
	if canon, ok := canonicalJSONSafe(arr); ok && len(canon) > MaxBytes {
		// 环/超深时 ok=false：跳过字节检查，让逐节点校验报 cycle / too_deep（错误码优先于预算）。
		return Stats{}, fail(CodeTooLarge, "整树 %d 字节 > %d；拆成多张卡片、或把长正文换成一句话摘要", len(canon), MaxBytes)
	}
	w := &walker{stats: Stats{Types: []string{}}, seen: map[uintptr]string{}}
	for _, n := range arr {
		if err := w.node(n, 1); err != nil {
			return Stats{}, err
		}
	}
	return w.stats, nil
}

type walker struct {
	stats Stats
	seen  map[uintptr]string // 路径上的容器身份（环检测）
}

func (w *walker) node(raw any, depth int) error {
	// 节点数先判：多画一个块是预算问题，不是形状问题。
	w.stats.Nodes++
	if w.stats.Nodes > MaxNodes {
		return fail(CodeTooManyNodes, "块节点 %d 个 > %d；把并列内容合并成一条 KeyValue，或拆成两次 render_ui", w.stats.Nodes, MaxNodes)
	}
	if depth > MaxDepth {
		return fail(CodeTooDeep, "深度 %d > %d；拆掉一层包装（Card 里直接放内容，不必再套 Column）", depth, MaxDepth)
	}
	if key, ok := containerID(raw); ok {
		if hint, seen := w.seen[key]; seen {
			return fail(CodeCycle, "块树里有自引用（%s 直接或间接包含自己）—— JSON 写不出环，检查是不是把同一个数组对象塞进了自己的子节点", hint)
		}
		w.seen[key] = "块节点"
		defer delete(w.seen, key)
	}

	name, props, children, err := parseNode(raw)
	if err != nil {
		return err
	}
	def, ok := typeOf(name)
	if !ok {
		return fail(CodeUnknownType, "未知类型 %s；S1 只有 %s（Tabs/Tab、Table/List/Code/Image 与 Button/Input 等分别在 S2/S3）", name, typeNames())
	}
	// 首次出现的类型记进读数（工具结果那一行 `[Card, KeyValue, Alert]`）。
	seenType := false
	for _, t := range w.stats.Types {
		if t == name {
			seenType = true
			break
		}
	}
	if !seenType {
		w.stats.Types = append(w.stats.Types, name)
	}
	if err := validateProps(def, props); err != nil {
		return err
	}
	for _, c := range children {
		if _, ok := c.(string); ok {
			if def.children == childrenNone {
				return def.textRule("一段正文")
			}
			continue
		}
		if err := def.textRule(describeChild(c)); err != nil {
			return err
		}
		if err := w.node(c, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// parseNode 把两种形态归一成 (type, props, children)。
//
// 元组：`[type]` / `[type, props]` / `[type, props, ...children]`；`props` 槽口缺省（`null`）
// 或**直接写了子节点**（多省了一层）都能纠 —— 模型最常犯的就是这两种。
// 对象：`{"$": type, children?: [...], ...其余键就是 props}`（只用于旧消息回放）。
func parseNode(raw any) (string, map[string]any, []any, error) {
	switch v := raw.(type) {
	case []any:
		if len(v) == 0 {
			return "", nil, nil, fail(CodeBadShape, "空数组不是块；形状：[\"Card\",{...},[\"Text\",{},\"正文\"]]")
		}
		name, ok := v[0].(string)
		if !ok || strings.TrimSpace(name) == "" {
			return "", nil, nil, fail(CodeBadShape, "块的第 0 项必须是类型名（如 \"Card\"），收到 %s", jsonKind(v[0]))
		}
		props := map[string]any{}
		rest := v[1:]
		if len(rest) > 0 {
			if p, ok := rest[0].(map[string]any); ok {
				props, rest = p, rest[1:]
			} else if rest[0] == nil {
				rest = rest[1:]
			} // else：props 槽口直接写了子节点 → 当子节点用（糖）
		}
		return strings.TrimSpace(name), props, rest, nil
	case map[string]any:
		name, _ := v["$"].(string)
		if strings.TrimSpace(name) == "" {
			return "", nil, nil, fail(CodeBadShape, "对象形态必须带 \"$\" 类型名（如 {\"$\":\"Card\",\"title\":\"…\"}）；新输出请写元组 [\"Card\",{...}]")
		}
		props := map[string]any{}
		for k, pv := range v {
			if k == "$" || k == "children" {
				continue
			}
			props[k] = pv
		}
		var children []any
		switch c := v["children"].(type) {
		case nil:
		case []any:
			children = c
		case string:
			children = []any{c}
		default:
			return "", nil, nil, fail(CodeBadShape, "%s.children 必须是数组或字符串，收到 %s", name, jsonKind(c))
		}
		return strings.TrimSpace(name), props, children, nil
	case string:
		return "", nil, nil, fail(CodeBadShape, "顶层每一项都必须是块（收到一段正文 %q）；正文只能作为块的子节点", truncate(v, 32))
	default:
		return "", nil, nil, fail(CodeBadShape, "块必须是元组（数组）或对象，收到 %s", jsonKind(raw))
	}
}

// validateProps 逐字段校验（未知字段一律拒绝：静默丢弃等于替模型改它想说的话）。
func validateProps(def typeDef, props map[string]any) error {
	allowed := make([]string, 0, len(def.props))
	known := map[string]propDef{}
	for _, p := range def.props {
		allowed = append(allowed, p.name)
		known[p.name] = p
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := props[k]
		if v == nil {
			continue // null = 缺省（与 TS 的 `undefined/null 同义`）
		}
		pd, ok := known[k]
		if !ok {
			hint := ""
			switch k {
			case "style", "className", "class", "width", "color", "css":
				hint = "；不接受任意样式（这是「看起来永远像同一个产品」的前置条件）"
			}
			return fail(CodePropsInvalid, "%s 没有 %q 这个 prop%s。签名：%s", def.name, k, hint, def.signature())
		}
		if err := validateProp(def, pd, v); err != nil {
			return err
		}
	}
	for _, pd := range def.props {
		if pd.required && props[pd.name] == nil {
			return fail(CodePropsInvalid, "%s 缺必填 prop %q。签名：%s", def.name, pd.name, def.signature())
		}
	}
	return nil
}

func validateProp(def typeDef, pd propDef, v any) error {
	switch pd.kind {
	case "string":
		if _, ok := v.(string); !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是字符串，收到 %s。签名：%s", def.name, pd.name, jsonKind(v), def.signature())
		}
	case "enum":
		s, ok := v.(string)
		hit := false
		for _, want := range pd.values {
			if s == want {
				hit = true
			}
		}
		if !ok || !hit {
			return fail(CodePropsInvalid, "%s.%s 只能是 %s，收到 %s。签名：%s", def.name, pd.name, strings.Join(pd.values, "|"), jsonText(v), def.signature())
		}
	case "int_enum":
		n, ok := toInt(v)
		hit := false
		for _, want := range pd.ints {
			if n == want {
				hit = true
			}
		}
		if !ok || !hit {
			ss := make([]string, len(pd.ints))
			for i, x := range pd.ints {
				ss[i] = fmt.Sprint(x)
			}
			return fail(CodePropsInvalid, "%s.%s 只能是 %s，收到 %s。签名：%s", def.name, pd.name, strings.Join(ss, "|"), jsonText(v), def.signature())
		}
	case "keyvalue":
		items, ok := v.([]any)
		if !ok {
			return fail(CodePropsInvalid, "%s.items 必须是数组 [[label,value],…]，收到 %s。签名：%s", def.name, jsonKind(v), def.signature())
		}
		if len(items) == 0 || len(items) > 12 {
			return fail(CodePropsInvalid, "%s.items 必须是 1-12 项，收到 %d。签名：%s", def.name, len(items), def.signature())
		}
		for i, it := range items {
			pair, ok := it.([]any)
			if !ok || len(pair) != 2 {
				return fail(CodePropsInvalid, "%s.items[%d] 必须是 [label,value] 两项，收到 %s。签名：%s", def.name, i, jsonText(it), def.signature())
			}
			for j, cell := range pair {
				if _, ok := cell.(string); !ok {
					return fail(CodePropsInvalid, "%s.items[%d][%d] 必须是字符串，收到 %s。签名：%s", def.name, i, j, jsonKind(cell), def.signature())
				}
			}
		}
	}
	return nil
}

// describeChild 给「收到 X」用的类型名（拒绝文案里说类型，不说 JSON）。
func describeChild(raw any) string {
	name, _, _, err := parseNode(raw)
	if err != nil || name == "" {
		return jsonKind(raw)
	}
	return name
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		// UseNumber 让 3 / 3.0 / 3e0 都停在原始词法上：先按整数读（快路径），
		// 读不动再按浮点读并要求**整值**（3.0 是合法整数的另一种写法，3.5 不是）。
		// 只试 Int64 会把 `{"level":3.0}` 判成 props_invalid，而 TS 侧 Number.isInteger(3.0)
		// 是 true —— 两端对同一份输入报不同的结果，正是共享 fixture 要防的漂移（S3）。
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		f, err := n.Float64()
		if err != nil || f != math.Trunc(f) {
			return 0, false
		}
		return int(f), true
	case float64:
		if n != float64(int(n)) {
			return 0, false
		}
		return int(n), true
	}
	return 0, false
}

// containerID 容器的身份（只有 map/slice 能取地址；标量/空容器不参与环检测）。
//
// 空容器直接跳过：多个 {} / [] 是同一份零值的不同副本，按地址判会假阳。
func containerID(raw any) (uintptr, bool) {
	rv := reflect.ValueOf(raw)
	switch rv.Kind() {
	case reflect.Slice:
		if rv.Len() == 0 {
			return 0, false
		}
		return rv.Pointer(), true
	case reflect.Map:
		if rv.Len() == 0 {
			return 0, false
		}
		return rv.Pointer(), true
	}
	return 0, false
}

func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "布尔值"
	case string:
		return "字符串"
	case json.Number, float64, int:
		return "数字"
	case []any:
		return "数组"
	case map[string]any:
		return "对象"
	}
	return fmt.Sprintf("%T", v)
}

func jsonText(v any) string { return truncate(string(canonicalJSON(v)), 60) }

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// canonicalJSON 键排序 + 无空白的规范化 JSON（字节口径的唯一实现，TS 侧同口径）。
//
// 为什么不直接用 json.Marshal：Go 的 map 键序稳定（排序）但会转义 <>&，TS 的
// JSON.stringify 保留插入序 —— 两端对**同一份输入**必须算出同一个字节数，所以两边都写
// 「排序键 + 不转义 HTML」。8 KB 上限、`deriveBlockTreeId` 的种子都吃这一个函数。
//
// 环/超深**不 panic 也不爆栈**：序列化器自带路径身份与深度上限，遇到就返回 ok=false，
// 由调用方跳过字节检查、交给逐节点校验报 `cycle` / `too_deep`（顺序见 Validate 注释）。
func canonicalJSON(v any) string {
	s, _ := canonicalJSONSafe(v)
	return s
}

func canonicalJSONSafe(v any) (string, bool) {
	var b strings.Builder
	ok := writeCanonical(&b, v, 0, map[uintptr]bool{})
	return b.String(), ok
}

func writeCanonical(b *strings.Builder, v any, depth int, path map[uintptr]bool) bool {
	if depth > MaxDepth+2 {
		return false
	}
	switch x := v.(type) {
	case []any:
		id, has := containerID(x)
		if has {
			if path[id] {
				return false
			}
			path[id] = true
			defer delete(path, id)
		}
		b.WriteByte('[')
		for i, it := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if !writeCanonical(b, it, depth+1, path) {
				return false
			}
		}
		b.WriteByte(']')
	case map[string]any:
		id, has := containerID(x)
		if has {
			if path[id] {
				return false
			}
			path[id] = true
			defer delete(path, id)
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(quoteString(k))
			b.WriteByte(':')
			if !writeCanonical(b, x[k], depth+1, path) {
				return false
			}
		}
		b.WriteByte('}')
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		b.WriteString(quoteString(x))
	case json.Number:
		b.WriteString(x.String())
	case float64:
		enc, _ := json.Marshal(x)
		b.Write(enc)
	case int:
		fmt.Fprintf(b, "%d", x)
	default:
		enc, _ := json.Marshal(x)
		b.Write(enc)
	}
	return true
}

// quoteString 与 JS `JSON.stringify(string)` 同口径（不转义 <>&，保留非 ASCII）。
func quoteString(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}
