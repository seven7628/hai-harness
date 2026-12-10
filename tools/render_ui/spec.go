// 块树规范 v1（S3：24 个原语 = 16 只读 + 8 交互，外加 4 个预设）—— 编码、上限、校验、预设展开。
//
// 规范：docs/agentic-ui/40-blocks.md §2（元组编码）、§3.2（原语）、§4（组合规则）、
// §7（交互与动作）、§8（降级）。
// S2 追加：§3.1 的 4 个预设**在规范化阶段展开成原语**（不是第二套渲染器）；Table/List/Code/
// Image/Tabs+Tab/Progress 是 S2 的 7 个新原语。
// S3 追加：Button/Input/Textarea/Select/Checkbox/Radio/Slider/Switch（能点的那一层）。
// 动作语义在**客户端**（点 Button → 待发送条 → 普通用户消息 + §7 尾行，`kind:"block"`）；
// 本包只负责**校验**：动作 id 的形状、collect 的树级前提、Slider 的区间。
// 没有「新事件」也没有「服务端动作处理」—— 动作就是一条普通用户消息（通道 ② 红线）。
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
	childrenTabs = "tabs" // 只接受 Tab（§4：「Tabs → 只有 Tab」，错误要精确到收到什么）
)

// propDef 一个字段的声明。`sig` 是**给人看的签名片段**（错误回教里的 `name?: 片段`）：
// 形状相同的字段（Table.cols 与 KpiCard.stats 都是 [[a,b]]）语义不同，签名必须说清。
type propDef struct {
	name     string
	kind     string   // string | enum | int_enum | pairs | pair | rows | strings | bool | range | action_id | name_id | object
	values   []string // enum 取值
	ints     []int    // int_enum 取值
	min, max int      // pairs / strings 的项数上下限、range 的数值上下界（0 = 不设）
	required bool
	sig      string // 签名片段（省略 = "string"）
}

type typeDef struct {
	name     string
	children string
	props    []propDef
	// check 跨字段校验（字段之间、或字段与子节点之间）：单字段声明表达不了的关系
	// （Table.rows 的每行宽度 = len(cols)、List 不能是空的）。
	check func(props map[string]any, children []any) error
}

// presetDef 预设：**在规范化阶段展开成原语**，不是第二套渲染器（§3.1）。
// 展开函数只吃已校验过的 props，吐出一个原语元组（根）；深度按展开后的树算。
type presetDef struct {
	name   string
	props  []propDef
	check  func(props map[string]any, _ []any) error
	expand func(props map[string]any) any
}

// 词表：S1 的 9 个只读原语 + S2 的 7 个 + S3 的 8 个交互原语。**顺序即错误信息里的顺序**
// （投影稳定）。预设不在本表：它们先展开成这里的原语（presets）。
var types = []typeDef{
	{name: "Card", children: childrenAny, props: []propDef{
		{name: "title", kind: "string"}, {name: "subtitle", kind: "string"},
		{name: "gap", kind: "enum", values: []string{"s", "m", "l"}, sig: "s|m|l"},
	}},
	{name: "Row", children: childrenAny, props: []propDef{
		{name: "gap", kind: "enum", values: []string{"s", "m", "l"}, sig: "s|m|l"},
	}},
	{name: "Column", children: childrenAny, props: []propDef{
		{name: "gap", kind: "enum", values: []string{"s", "m", "l"}, sig: "s|m|l"},
	}},
	// childrenText 收**任意数量的字符串子节点**，它们按文档顺序各是一段正文；
	// 客户端（desktop/app 的 BlockTree）把它们用空行 join 成一条 markdown 再渲染 ——
	// 过去只渲染第一段，其余静默消失（W15-B2）。校验层不改写文本（它只判收不收）。
	{name: "Text", children: childrenText},
	{name: "Heading", children: childrenText, props: []propDef{{name: "level", kind: "int_enum", ints: []int{2, 3, 4}, sig: "2|3|4"}}},
	{name: "Badge", children: childrenText, props: []propDef{
		{name: "tone", kind: "enum", values: []string{"neutral", "accent", "success", "warning", "danger"}, sig: "neutral|accent|success|warning|danger"},
	}},
	{name: "Divider", children: childrenNone},
	{name: "KeyValue", children: childrenNone, props: []propDef{
		{name: "items", kind: "pairs", min: 1, max: 12, required: true, sig: "[[label,value]] 1-12"},
		// layout 是**呈现变体**（§2：并列变体用 prop，不新增类型）：rows = 设置页式逐行；
		// grid = 横向指标组（数值大字、无分隔线，2-4 列）。KpiCard 用 grid —— 那是 KPI 的
		// 正确密度（4 行竖排的「label 左、值紧跟」像设置页，读者要逐行扫数字）。
		{name: "layout", kind: "enum", values: []string{"rows", "grid"}, sig: "rows|grid"},
	}},
	{name: "Alert", children: childrenText, props: []propDef{
		{name: "level", kind: "enum", values: []string{"info", "warn", "error"}, sig: "info|warn|error"},
		{name: "title", kind: "string"},
	}},
	// ── S2 ────────────────────────────────────────────────────────────────
	{name: "Table", children: childrenNone, props: []propDef{
		// cols 的 `key` **可选**（S2 复核 W15-S3）：排序/筛选/渲染全按下标，key 零消费者，
		// 每张表为它白付 ~9 token。所以两种写法都收：`[label]`（省 key）与 `[key,label]`
		//（向后兼容 —— 既有 fixture 与用户会话回放里有大量两元组）。
		{name: "cols", kind: "cols", min: 1, max: 8, required: true, sig: "[[label]] 或 [[key,label]] 1-8"},
		{name: "rows", kind: "rows", required: true, sig: "[[cell,…]] 每行长度 = len(cols)"},
		{name: "sortable", kind: "bool"},
		{name: "filter", kind: "bool"},
		{name: "caption", kind: "string"},
	}, check: tableRowsWidth},
	{name: "List", children: childrenAny, props: []propDef{
		{name: "ordered", kind: "bool"},
		{name: "items", kind: "strings", min: 1, max: 12, sig: "[[text,detail?]] 1-12"},
	}, check: listNotEmpty},
	{name: "Code", children: childrenNone, props: []propDef{
		{name: "code", kind: "string", required: true},
		{name: "language", kind: "string"},
	}},
	{name: "Image", children: childrenNone, props: []propDef{
		{name: "src", kind: "string", required: true, sig: "string（URL 或工作区相对路径）"},
		// alt 必填是**无障碍硬要求**（缺了它读屏只能念文件名）：缺 alt = props_invalid。
		{name: "alt", kind: "string", required: true, sig: "string（必填，无障碍硬要求）"},
		{name: "title", kind: "string"},
	}},
	{name: "Tabs", children: childrenTabs, check: tabsNotEmpty},
	{name: "Tab", children: childrenAny, props: []propDef{{name: "label", kind: "string", required: true}}},
	{name: "Progress", children: childrenNone, props: []propDef{
		{name: "value", kind: "range", min: 0, max: 100, required: true, sig: "0-100"},
		{name: "label", kind: "string"},
	}},
	// ── S3：8 个交互原语（§3.2 的「输入」组）────────────────────────────────
	//
	// 动作 id / 键名的字符集**不用正则引擎**（Go RE2 与 JS RegExp 的细节差异不值得踩一次）：
	// actionIDOK / nameIDOK 与 TS 的 isValidActionId / isValidFieldName 手写同一组判定。
	// `payload` 是 object：own 模式下它就是动作的 data；上限 2 KB 与协议 §2 的 value 同一条。
	{name: "Button", children: childrenNone, props: []propDef{
		{name: "label", kind: "string", required: true},
		{name: "action", kind: "action_id", required: true, sig: "1-40 位 [a-z0-9-]"},
		{name: "submit", kind: "enum", values: []string{"own", "collect"}, sig: "own|collect"},
		{name: "variant", kind: "enum", values: []string{"primary", "secondary", "danger"}, sig: "primary|secondary|danger"},
		{name: "payload", kind: "object", sig: "object（≤2 KB，submit=own 时发送）"},
	}, check: buttonPayloadRule},
	{name: "Input", children: childrenNone, props: []propDef{
		{name: "name", kind: "name_id", sig: "1-24 位 [a-z][a-z0-9_-]*"},
		{name: "label", kind: "string", required: true, sig: "string（必填，<label> 关联）"},
		{name: "placeholder", kind: "string"},
		{name: "value", kind: "string"},
	}},
	{name: "Textarea", children: childrenNone, props: []propDef{
		{name: "name", kind: "name_id", sig: "1-24 位 [a-z][a-z0-9_-]*"},
		{name: "label", kind: "string", required: true, sig: "string（必填，<label> 关联）"},
		{name: "placeholder", kind: "string"},
		{name: "value", kind: "string"},
		{name: "rows", kind: "range", min: 2, max: 8, sig: "2-8"},
	}},
	{name: "Select", children: childrenNone, props: []propDef{
		{name: "name", kind: "name_id", sig: "1-24 位 [a-z][a-z0-9_-]*"},
		{name: "label", kind: "string", required: true, sig: "string（必填，<label> 关联）"},
		{name: "options", kind: "pairs", min: 1, max: 8, required: true, sig: "[[value,label]] 1-8"},
		{name: "value", kind: "string", sig: "string（缺省 = 第一项）"},
	}},
	// 勾选类：`label` 就是控件旁边那句人话（读屏念它），所以必填 —— 与 Image.alt 同一条纪律。
	{name: "Checkbox", children: childrenNone, props: []propDef{
		{name: "name", kind: "name_id", sig: "1-24 位 [a-z][a-z0-9_-]*"},
		{name: "label", kind: "string", required: true},
		{name: "checked", kind: "bool"},
	}},
	{name: "Radio", children: childrenNone, props: []propDef{
		// name 必填：没有组名的单选 = 每个选项各自独立（点一个不会取消上一个），
		// 那不是单选组，而是 N 个复选框 —— 语义错了必须报错，不能替模型猜组名。
		{name: "name", kind: "name_id", required: true, sig: "1-24 位 [a-z][a-z0-9_-]*（组名）"},
		{name: "label", kind: "string"},
		{name: "options", kind: "pairs", min: 2, max: 8, required: true, sig: "[[value,label]] 2-8"},
		{name: "value", kind: "string", sig: "string（缺省 = 第一项）"},
	}},
	{name: "Slider", children: childrenNone, props: []propDef{
		{name: "name", kind: "name_id", sig: "1-24 位 [a-z][a-z0-9_-]*"},
		{name: "label", kind: "string", required: true},
		{name: "min", kind: "range", min: -1000, max: 1000, sig: "-1000..1000（缺省 0）"},
		{name: "max", kind: "range", min: -1000, max: 1000, sig: "-1000..1000（缺省 100）"},
		{name: "step", kind: "range", min: 1, max: 100, sig: "1-100（缺省 1）"},
		{name: "value", kind: "range", min: -1000, max: 1000, sig: "min..max 的整数"},
	}, check: sliderRange},
	{name: "Switch", children: childrenNone, props: []propDef{
		{name: "name", kind: "name_id", sig: "1-24 位 [a-z][a-z0-9_-]*"},
		{name: "label", kind: "string", required: true},
		{name: "checked", kind: "bool"},
	}},
}

// namedControls 会参与 `submit:"collect"` 收集的控件（Button 自己不是数据源）。
// 与 TS 的 BLOCK_NAMED_CONTROLS 同一张名单：collect 的树级前提靠它数。
var namedControls = map[string]bool{
	"Input": true, "Textarea": true, "Select": true, "Checkbox": true, "Radio": true, "Slider": true, "Switch": true,
}

// isValidActionID 动作 id：1-40 位 [a-z0-9-]（与 TS 的 isValidActionId 逐字同一组字符判定）。
func isValidActionID(v any) bool {
	s, ok := v.(string)
	if !ok || len(s) < 1 || len(s) > 40 {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			continue
		}
		return false
	}
	return true
}

// isValidFieldName 收集键（name）：首字母小写字母，其余 [a-z0-9_-]，1-24 位。
func isValidFieldName(v any) bool {
	s, ok := v.(string)
	if !ok || len(s) < 1 || len(s) > 24 {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if r >= 'a' && r <= 'z' {
				continue
			}
			return false
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			continue
		}
		return false
	}
	return true
}

// maxPayloadBytes Button.payload 的序列化上限（协议 §2 的 value 上限：2 KB）。
// 与 TS 的 BLOCK_PAYLOAD_MAX_BYTES 同一条 ── 在校验期拒，模型当轮能改。
const maxPayloadBytes = 2048

// 预设（模型首选，一行出结果）：展开后走同一条校验/渲染/a11y 路径。
var presets = []presetDef{
	{name: "KpiCard", props: []propDef{
		{name: "title", kind: "string"},
		{name: "subtitle", kind: "string"},
		{name: "stats", kind: "pairs", min: 1, max: 8, required: true, sig: "[[label,value]] 1-8"},
		{name: "alert", kind: "pair", sig: "[level,text]"},
	}, expand: expandKpiCard},
	{name: "LogTable", props: []propDef{
		{name: "title", kind: "string"},
		// 与 Table.cols 同一张表：预设展开后就是它，两处口径不能分叉。
		{name: "cols", kind: "cols", min: 1, max: 8, required: true, sig: "[[label]] 或 [[key,label]] 1-8"},
		{name: "rows", kind: "rows", required: true, sig: "[[cell,…]] 每行长度 = len(cols)"},
	}, check: tableRowsWidth, expand: expandLogTable},
	{name: "Compare", props: []propDef{
		{name: "title", kind: "string"},
		{name: "items", kind: "pairs", min: 2, max: 4, required: true, sig: "[[title,md]] 2-4"},
	}, expand: expandCompare},
	{name: "Steps", props: []propDef{
		{name: "title", kind: "string"},
		{name: "steps", kind: "strings", min: 1, max: 8, required: true, sig: "[[label,detail?]] 1-8"},
	}, expand: expandSteps},
}

func typeOf(name string) (typeDef, bool) {
	for _, t := range types {
		if t.name == name {
			return t, true
		}
	}
	return typeDef{}, false
}

func presetOf(name string) (presetDef, bool) {
	for _, p := range presets {
		if p.name == name {
			return p, true
		}
	}
	return presetDef{}, false
}

// defaultSig 没有显式 sig 时按 kind 给一个人话签名（W15-S4）。
//
// 为什么不能一律写 "string"：错误回教里 `sortable?: string` 会让模型把布尔写成
// `"yes"` —— 签名是**教具**，写错了就是教错。范围同理：`value?: string` 会被读成
// 「随便一个字符串」。TS 侧 buildSignature 用同一组兜底值（两端文案逐字同源）。
func defaultSig(p propDef) string {
	switch p.kind {
	case "bool":
		return "true|false"
	case "range":
		return fmt.Sprintf("%d-%d", p.min, p.max)
	default:
		return "string"
	}
}

// buildSignature 签名字符串（错误回教只返**这一个**类型的签名，§6 的错误回教层）。
func buildSignature(owner string, defs []propDef) string {
	parts := make([]string, 0, len(defs))
	for _, p := range defs {
		v := p.sig
		if v == "" {
			v = defaultSig(p)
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
	return owner + " " + body
}

func (t typeDef) signature() string   { return buildSignature(t.name, t.props) }
func (p presetDef) signature() string { return buildSignature(p.name, p.props) }

// typeNames 原语词表名字（错误信息用，一处定义）。
func typeNames() string {
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = t.name
	}
	return strings.Join(names, " ")
}

// presetNames 预设名字（错误信息用：写错成预设时模型能看出「这是糖，不是原语」）。
func presetNames() string {
	names := make([]string, len(presets))
	for i, p := range presets {
		names[i] = p.name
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
	case childrenTabs:
		if childType == "Tab" {
			return nil
		}
		return fail(CodeChildrenInvalid, "Tabs 只接受 Tab（收到 %s）；每个页签写 [\"Tab\",{\"label\":\"…\"},内容]", childType)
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
//  1. blocks 必须是数组 → 2. **写入形态**规范化后 > 8 KB → 3. 逐节点：形状 → 预设展开 →
//     节点数 → 深度 → 环 → 类型 → props → 跨字段 → 子节点。
//
// 两条与 S1 不同的顺序决定（S2，两端同改）：
//
//	· **字节按模型写的树算**（预设未展开）：这是它真正付的 token 与真正能自纠的原文；
//	  展开只影响节点数/深度（读者屏幕上真正多出来的结构）。
//	· **形状先于节点数**：预设必须先认出名字才能展开（未展开就数节点会凭空多算一格）。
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
	// 树级复核（S3）：`collect` 却没有任何可收集的控件 = 一个按下去只能发出 {} 的按钮。
	// 只在工具路径（ValidateValue 即 strict 口径）报错；渲染路径由客户端宽容处理。
	if w.collect > 0 && w.named == 0 {
		return Stats{}, fail(CodePropsInvalid,
			"Button(submit:\"collect\") 需要同一棵树里至少一个带 name 的输入控件（Input/Textarea/Select/Checkbox/Radio/Slider/Switch）；现在一个都没有，点下去只会发出空对象。改成 submit:\"own\" 并用 payload，或者给输入控件加 name")
	}
	return w.stats, nil
}

type walker struct {
	stats Stats
	seen  map[uintptr]string // 路径上的容器身份（环检测）
	// S3：collect 的树级前提（整棵树只看一遍，见 ValidateValue 的尾巴）。
	collect int // submit:"collect" 的 Button 数
	named   int // 带 name 的输入控件数（collect 的数据源）
}

func (w *walker) node(raw any, depth int) error {
	// 形状先解：预设要先认出名字才能展开（展开发生在**同一 depth**，预设本身不算节点）。
	name, props, children, err := parseNode(raw)
	if err != nil {
		return err
	}
	if p, ok := presetOf(name); ok {
		if len(children) > 0 {
			return fail(CodeChildrenInvalid, "%s 是预设（会展开成原语），不接受子节点；内容写进 props（如 stats/items/steps）", name)
		}
		if perr := validateProps(name, p.props, props); perr != nil {
			return perr
		}
		if p.check != nil {
			if cerr := p.check(props, nil); cerr != nil {
				return cerr
			}
		}
		// 原地展开：根原语顶替预设（同一层），子树各占一层 —— 深度按读者真正看到的结构算。
		return w.node(p.expand(props), depth)
	}
	// 节点数先判：多画一个块是预算问题，不是形状问题。
	w.stats.Nodes++
	if w.stats.Nodes > MaxNodes {
		return fail(CodeTooManyNodes, "块节点 %d 个 > %d；把并列内容合并成一条 KeyValue，或拆成两次 render_ui", w.stats.Nodes, MaxNodes)
	}
	if depth > MaxDepth {
		return fail(CodeTooDeep, "深度 %d > %d；拆掉一层包装（Card 里直接放内容，不必再套 Column；预设展开也会各占一层 —— Compare 展开就是 4 层，只能放根层）", depth, MaxDepth)
	}
	if key, ok := containerID(raw); ok {
		if hint, seen := w.seen[key]; seen {
			return fail(CodeCycle, "块树里有自引用（%s 直接或间接包含自己）—— JSON 写不出环，检查是不是把同一个数组对象塞进了自己的子节点", hint)
		}
		w.seen[key] = "块节点"
		defer delete(w.seen, key)
	}

	def, ok := typeOf(name)
	if !ok {
		return fail(CodeUnknownType, "未知类型 %s；原语：%s；预设（展开成原语）：%s", name, typeNames(), presetNames())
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
	if err := validateProps(def.name, def.props, props); err != nil {
		return err
	}
	// S3：collect 的树级前提只需要这两个计数（与 TS 的 WalkState.collect/named 同构）。
	if name == "Button" {
		if submit, _ := props["submit"].(string); submit == "collect" {
			w.collect++
		}
	}
	if namedControls[name] {
		if s, _ := props["name"].(string); s != "" {
			w.named++
		}
	}
	if def.check != nil {
		if err := def.check(props, children); err != nil {
			return err
		}
	}
	for _, c := range children {
		if _, ok := c.(string); ok {
			// 字符串子节点 = 正文。哪些容器收它，与「收哪种块」是同一条策略（children）：
			// none = 叶子、tabs = 只收 Tab，两者都必须拒（W15-B2：过去 tabs 直接 continue
			// 掉了字符串，模型拿到「成功」、读者看到一条空页签条）。
			if def.children == childrenNone || def.children == childrenTabs {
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
//
// 两处调用：原语（owner = 类型名，defs = 类型表）与预设（owner = 预设名）。规则只有一份 ——
// 预设的 props 校验不能是第二套实现（否则「糖」与「原语」会漂成两种口径）。
func validateProps(owner string, defs []propDef, props map[string]any) error {
	sig := buildSignature(owner, defs)
	known := map[string]propDef{}
	for _, p := range defs {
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
			return fail(CodePropsInvalid, "%s 没有 %q 这个 prop%s。签名：%s", owner, k, hint, sig)
		}
		if err := validateProp(owner, sig, pd, v); err != nil {
			return err
		}
	}
	for _, pd := range defs {
		if pd.required && props[pd.name] == nil {
			return fail(CodePropsInvalid, "%s 缺必填 prop %q。签名：%s", owner, pd.name, sig)
		}
	}
	return nil
}

func validateProp(owner, sig string, pd propDef, v any) error {
	switch pd.kind {
	case "string":
		if _, ok := v.(string); !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是字符串，收到 %s。签名：%s", owner, pd.name, jsonKind(v), sig)
		}
	case "bool":
		if _, ok := v.(bool); !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是布尔值（true/false），收到 %s。签名：%s", owner, pd.name, jsonKind(v), sig)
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
			return fail(CodePropsInvalid, "%s.%s 只能是 %s，收到 %s。签名：%s", owner, pd.name, strings.Join(pd.values, "|"), jsonText(v), sig)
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
			return fail(CodePropsInvalid, "%s.%s 只能是 %s，收到 %s。签名：%s", owner, pd.name, strings.Join(ss, "|"), jsonText(v), sig)
		}
	case "range":
		n, ok := toInt(v)
		if !ok || n < pd.min || n > pd.max {
			return fail(CodePropsInvalid, "%s.%s 必须是 %d-%d 的整数，收到 %s。签名：%s", owner, pd.name, pd.min, pd.max, jsonText(v), sig)
		}
	case "pair":
		if _, ok := stringPair(v); !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是 [a,b] 两项字符串，收到 %s。签名：%s", owner, pd.name, jsonText(v), sig)
		}
	case "pairs":
		items, ok := v.([]any)
		if !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是数组 [[a,b],…]，收到 %s。签名：%s", owner, pd.name, jsonKind(v), sig)
		}
		if len(items) < pd.min || (pd.max > 0 && len(items) > pd.max) {
			return fail(CodePropsInvalid, "%s.%s 的项数必须在 %d-%d，收到 %d。签名：%s", owner, pd.name, pd.min, pd.max, len(items), sig)
		}
		for i, it := range items {
			if _, ok := stringPair(it); !ok {
				return fail(CodePropsInvalid, "%s.%s[%d] 必须是 [a,b] 两项字符串，收到 %s。签名：%s", owner, pd.name, i, jsonText(it), sig)
			}
		}
	case "strings":
		items, ok := v.([]any)
		if !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是数组 [[text,detail?],…]，收到 %s。签名：%s", owner, pd.name, jsonKind(v), sig)
		}
		if len(items) < pd.min || (pd.max > 0 && len(items) > pd.max) {
			return fail(CodePropsInvalid, "%s.%s 的项数必须在 %d-%d，收到 %d。签名：%s", owner, pd.name, pd.min, pd.max, len(items), sig)
		}
		for i, it := range items {
			row, ok := it.([]any)
			if !ok || len(row) < 1 || len(row) > 2 {
				return fail(CodePropsInvalid, "%s.%s[%d] 必须是 [text] 或 [text,detail]，收到 %s。签名：%s", owner, pd.name, i, jsonText(it), sig)
			}
			for j, cell := range row {
				if _, ok := cell.(string); !ok {
					return fail(CodePropsInvalid, "%s.%s[%d][%d] 必须是字符串，收到 %s。签名：%s", owner, pd.name, i, j, jsonKind(cell), sig)
				}
			}
		}
	case "action_id":
		if !isValidActionID(v) {
			return fail(CodePropsInvalid, "%s.%s 必须是 1-40 位小写字母/数字/连字符（如 \"retry\"），收到 %s。签名：%s", owner, pd.name, jsonText(v), sig)
		}
	case "name_id":
		if !isValidFieldName(v) {
			return fail(CodePropsInvalid, "%s.%s 必须是 1-24 位小写字母开头的键名（如 \"issue\"），收到 %s。签名：%s", owner, pd.name, jsonText(v), sig)
		}
	case "object":
		obj, ok := v.(map[string]any)
		if !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是对象 {}（键值对），收到 %s。签名：%s", owner, pd.name, jsonKind(v), sig)
		}
		// 2 KB 与协议 §2 的 value 上限同一条（TS: BLOCK_PAYLOAD_MAX_BYTES）。
		if n := len(canonicalJSON(obj)); n > maxPayloadBytes {
			return fail(CodePropsInvalid, "%s.%s 序列化后 %d 字节 > %d；把 payload 换成几个短键（长正文写进 Text 块）", owner, pd.name, n, maxPayloadBytes)
		}
	case "cols":
		// 表头：`[label]` 或 `[key,label]`（key 可选，见 Table.cols 的注释）。
		// 与 pairs 的差别只有一处：一元组合法，key 由客户端补成下标字符串。
		defs, ok := v.([]any)
		if !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是数组 [[label],…] 或 [[key,label],…]，收到 %s。签名：%s", owner, pd.name, jsonKind(v), sig)
		}
		if len(defs) < pd.min || (pd.max > 0 && len(defs) > pd.max) {
			return fail(CodePropsInvalid, "%s.%s 的项数必须在 %d-%d，收到 %d。签名：%s", owner, pd.name, pd.min, pd.max, len(defs), sig)
		}
		for i, it := range defs {
			row, ok := it.([]any)
			if !ok || len(row) < 1 || len(row) > 2 {
				return fail(CodePropsInvalid, "%s.%s[%d] 必须是 [label] 或 [key,label]，收到 %s。签名：%s", owner, pd.name, i, jsonText(it), sig)
			}
			for j, cell := range row {
				if _, ok := cell.(string); !ok {
					return fail(CodePropsInvalid, "%s.%s[%d][%d] 必须是字符串，收到 %s。签名：%s", owner, pd.name, i, j, jsonKind(cell), sig)
				}
			}
		}
	case "rows":
		rows, ok := v.([]any)
		if !ok {
			return fail(CodePropsInvalid, "%s.%s 必须是数组 [[cell,…],…]，收到 %s。签名：%s", owner, pd.name, jsonKind(v), sig)
		}
		for i, it := range rows {
			row, ok := it.([]any)
			if !ok {
				return fail(CodePropsInvalid, "%s.%s[%d] 必须是 [[cell,…]]，收到 %s。签名：%s", owner, pd.name, i, jsonText(it), sig)
			}
			for j, cell := range row {
				if _, ok := cell.(string); !ok {
					return fail(CodePropsInvalid, "%s.%s[%d][%d] 必须是字符串，收到 %s。签名：%s", owner, pd.name, i, j, jsonKind(cell), sig)
				}
			}
		}
	}
	return nil
}

// stringPair [a,b] 两项字符串（pair / pairs 共用；pairs 的每项也是它）。
func stringPair(v any) ([]string, bool) {
	pair, ok := v.([]any)
	if !ok || len(pair) != 2 {
		return nil, false
	}
	out := make([]string, 2)
	for i, cell := range pair {
		s, ok := cell.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}

// tableRowsWidth Table/LogTable 的跨字段规则：每行宽度必须等于列数。
//
// 为什么必须校验：行按 cols 顺序铺，短一行会让**整张表错位**（读者把「P95」读成「QPS」），
// 而错位在屏幕上看不出是数据错还是渲染错。错误里带上并列的两侧，模型当轮能改对。
func tableRowsWidth(props map[string]any, _ []any) error {
	cols, ok := props["cols"].([]any)
	if !ok {
		return nil // 缺 cols：交给 required 那条报（顺序：单字段先于跨字段）
	}
	rows, ok := props["rows"].([]any)
	if !ok {
		return nil
	}
	for i, it := range rows {
		row, ok := it.([]any)
		if !ok {
			continue // 形状错误交给 rows 那条
		}
		if len(row) != len(cols) {
			return fail(CodePropsInvalid, "rows[%d] 有 %d 列，cols 有 %d 列；每行必须按 cols 顺序给同样多的单元格", i, len(row), len(cols))
		}
	}
	return nil
}

// buttonPayloadRule Button 的跨字段规则：submit:"collect" 与 payload 互斥。
//
// 为什么必须拒：collect 的 data 由整棵树的输入值生成，payload 无处可放 —— 静默丢掉
// 等于替模型改它想说的话，而模型会以为 payload 已经发出去了。
func buttonPayloadRule(props map[string]any, _ []any) error {
	if submit, _ := props["submit"].(string); submit != "collect" {
		return nil
	}
	if v, ok := props["payload"]; ok && v != nil {
		return fail(CodePropsInvalid, "Button(submit:\"collect\") 不接受 payload：collect 的 data 来自整棵树的输入值；要发固定 payload 请写 submit:\"own\"")
	}
	return nil
}

// sliderRange Slider 的跨字段规则：min < max、step ≤ 区间宽、value ∈ [min,max]。
//
// 为什么必须校验：越界的 value 会被 <input type="range"> 静默夹到边界，读者看到的数字
// 就不是模型（或声明）给的那个，而屏幕上没有任何东西说明「它被改了」。
// 缺省值与渲染层同一条口径（min=0 / max=100 / step=1）。
func sliderRange(props map[string]any, _ []any) error {
	min, max, step := 0, 100, 1
	if n, ok := toInt(props["min"]); ok {
		min = n
	}
	if n, ok := toInt(props["max"]); ok {
		max = n
	}
	if n, ok := toInt(props["step"]); ok {
		step = n
	}
	if min >= max {
		return fail(CodePropsInvalid, "Slider 的 min(%d) 必须小于 max(%d)；反向区间没有可拖动的范围", min, max)
	}
	if step > max-min {
		return fail(CodePropsInvalid, "Slider 的 step(%d) 大于区间宽度 %d；这样滑块只剩一个位置", step, max-min)
	}
	if n, ok := toInt(props["value"]); ok && props["value"] != nil && (n < min || n > max) {
		return fail(CodePropsInvalid, "Slider 的 value(%d) 不在 %d-%d 之内；越界值会被浏览器静默夹到边界，读者看到的数字就不是你声明的那个", n, min, max)
	}
	return nil
}

// listNotEmpty 空 List = 屏幕上什么都没有（§8「绝不空白」）——要么给 items，要么给正文子节点。
func listNotEmpty(props map[string]any, children []any) error {
	if len(children) > 0 {
		return nil
	}
	if items, ok := props["items"].([]any); ok && len(items) > 0 {
		return nil
	}
	return fail(CodePropsInvalid, "List 是空的：给 items:[[text,…]] 或字符串子节点（列表项）；空列表在屏幕上什么都不显示")
}

// tabsNotEmpty 空 Tabs = 一条什么都没有的页签条（§8「绝不空白」，与空 List 同一条纪律）。
//
// 为什么是 props_invalid 而不是 children_invalid：问题是「一个页签都没有」（= 容器空），
// 不是「给错了哪一种子节点」。`["Tabs",{},"正文"]` 才是后者（children_invalid）——
// 两种病两种药，模型才知道该加 Tab 还是该改成 Text。
func tabsNotEmpty(_ map[string]any, children []any) error {
	if len(children) > 0 {
		return nil
	}
	return fail(CodePropsInvalid, "Tabs 是空的：至少给一个 [\"Tab\",{\"label\":\"…\"},内容]；空页签条在屏幕上只剩一条横线")
}

// ─────────────────────────── 预设展开 ───────────────────────────
//
// 预设（KpiCard/LogTable/Compare/Steps）是**糖**，不是第二套渲染器：这里把它们展开成原语
// 元组，之后的校验/渲染/a11y 全走原语那条路。两条纪律：
//   · 展开拓扑固定（同一个预设永远长出同一棵树）——否则「同一个信息永远同一个长相」失效；
//   · 只有通过预设自己的 props 校验才展开（非法 props 报的是 `KpiCard.stats …`，
//     不是展开后的 `KeyValue.items …` —— 错误必须指着模型写的那一行）。
//
// TS 侧 `expandPresets` 与本文件的函数逐字同构；`testdata/blocks/300-*.json` 的 `expandsTo`
// 让「预设展开结果 === 手写原语」成为逐字节断言（`canonicalJson` 相等）。

func presetCardProps(props map[string]any) map[string]any {
	card := map[string]any{}
	for _, k := range []string{"title", "subtitle"} {
		if v := props[k]; v != nil {
			card[k] = v
		}
	}
	return card
}

func expandKpiCard(props map[string]any) any {
	kids := []any{[]any{"KeyValue", map[string]any{"items": props["stats"], "layout": "grid"}}}
	if pair, ok := stringPair(props["alert"]); ok {
		kids = append(kids, []any{"Alert", map[string]any{"level": pair[0]}, pair[1]})
	}
	return append([]any{"Card", presetCardProps(props)}, kids...)
}

func expandLogTable(props map[string]any) any {
	table := map[string]any{"cols": props["cols"], "rows": props["rows"], "sortable": true, "filter": true}
	return []any{"Card", presetCardProps(props), []any{"Table", table}}
}

func expandCompare(props map[string]any) any {
	row := []any{"Row", map[string]any{}}
	if items, ok := props["items"].([]any); ok {
		for _, it := range items {
			if pair, ok := stringPair(it); ok {
				row = append(row,
					[]any{"Column", map[string]any{},
						[]any{"Heading", map[string]any{"level": 3}, pair[0]},
						[]any{"Text", map[string]any{}, pair[1]},
					})
			}
		}
	}
	return []any{"Card", presetCardProps(props), row}
}

func expandSteps(props map[string]any) any {
	list := map[string]any{"ordered": true}
	if steps := props["steps"]; steps != nil {
		list["items"] = steps
	}
	return []any{"Card", presetCardProps(props), []any{"List", list}}
}

// ExpandPresets 递归展开整棵**原始**元组树（不校验、不改写 props 值），供「预设只是糖」的
// 逐字节断言使用。形状非法的节点原样返回（校验是 ValidateValue 的活，这里不抢它的错误码）。
func ExpandPresets(blocks []any) []any {
	out := make([]any, 0, len(blocks))
	for _, b := range blocks {
		out = append(out, expandPresetValue(b))
	}
	return out
}

func expandPresetValue(raw any) any {
	name, props, children, err := parseNode(raw)
	if err != nil {
		return raw
	}
	if p, ok := presetOf(name); ok {
		okProps := validateProps(name, p.props, props) == nil && (p.check == nil || p.check(props, nil) == nil)
		if len(children) == 0 && okProps {
			return expandPresetValue(p.expand(props))
		}
		return raw
	}
	kids := make([]any, 0, len(children))
	for _, c := range children {
		if _, isStr := c.(string); isStr {
			kids = append(kids, c)
			continue
		}
		kids = append(kids, expandPresetValue(c))
	}
	switch v := raw.(type) {
	case []any: // 元组：保留 props 槽口的有无（null 也保留），子节点换成展开后的
		out := []any{v[0]}
		if len(v) > 1 {
			out = append(out, v[1])
		}
		return append(out, kids...)
	case map[string]any: // 对象形态（旧消息回放）："$" + 其余 props + children
		out := map[string]any{"$": v["$"]}
		for k, pv := range v {
			if k == "$" || k == "children" {
				continue
			}
			out[k] = pv
		}
		if _, hadChildren := v["children"]; hadChildren || len(kids) > 0 {
			out["children"] = kids
		}
		return out
	}
	return raw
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
	case int: // 预设展开会插入 Go int（如 Compare 的 Heading.level=3）
		return n, true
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
