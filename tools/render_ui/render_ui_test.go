package render_ui

// 工具契约测试：schema 形状（永不因组件增减而变）、只读属性、结果行与可教错误。

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/seven7628/hai-harness/tools"
)

// TestSchemaShape 钉住 §5 的前提：组件清单**不在** schema 里。
//
// blocks.items 必须是空对象（any）：一旦有人为了自动补全把 type/enum 写进去，每加一个组件
// 就毁一次全量前缀缓存（AGENTS.md「Tool schemas must be byte-stable」）。TS 侧同一条断言在
// `npm run test:render-ui-schema`（还多一个 sha256 快照）。
func TestSchemaShape(t *testing.T) {
	tool := NewTool()
	if got := tool.Name(); got != "render_ui" {
		t.Fatalf("Name() = %q", got)
	}
	params, ok := tool.Parameters().(map[string]any)
	if !ok {
		t.Fatalf("Parameters() 必须是对象")
	}
	props, _ := params["properties"].(map[string]any)
	if len(props) != 2 {
		t.Fatalf("参数只能是 version + blocks 两个字段（schem 是缓存前缀，多一个字段就是每轮多付钱）：%v", keysOf(props))
	}
	blocks, _ := props["blocks"].(map[string]any)
	items, ok := blocks["items"].(map[string]any)
	if !ok {
		t.Fatalf("blocks.items 必须是 object（any），收到 %T", blocks["items"])
	}
	if len(items) != 0 {
		t.Fatalf("blocks.items 必须是空对象 {}（类型不进 schema，见 docs/agentic-ui/40-blocks.md §5），收到 %v", keysOf(items))
	}
	for _, banned := range []string{"enum", "oneOf", "anyOf", "$ref"} {
		if _, has := blocks[banned]; has {
			t.Fatalf("blocks 不能带 %q：组件类型按名字进 schema = 每次加组件毁一次前缀缓存", banned)
		}
	}
	version, _ := props["version"].(map[string]any)
	if enum, _ := version["enum"].([]any); len(enum) != 1 || enum[0] != 1 {
		t.Fatalf("version.enum 必须是 [1]，收到 %v", version["enum"])
	}
	// 描述预算：常驻 ~45 token（§6）。超过 220 字符就是每轮都在付没必要的钱。
	if n := utf8.RuneCountInString(tool.Description()); n > 220 {
		t.Fatalf("description %d 字符 > 220：%s", n, tool.Description())
	}
}

// TestReadOnlyNoApproval 只读工具**永不弹审批**（AGENTS.md：只读工具不弹卡）。
func TestReadOnlyNoApproval(t *testing.T) {
	var tool tools.Tool = NewTool()
	ro, ok := tool.(tools.ReadOnlyTool)
	if !ok || !ro.ReadOnly() {
		t.Fatal("render_ui 必须声明只读（plan 模式可见性 + 只读桶同前缀）")
	}
	if _, ok := tool.(tools.ApprovalRequired); ok {
		t.Fatal("render_ui 不能实现 ApprovalRequired：只读展示永远不该打断读者")
	}
	if _, ok := tool.(tools.MandatoryApproval); ok {
		t.Fatal("render_ui 不能实现 MandatoryApproval")
	}
}

// TestCallSuccessLine 成功 = 一行短确认（≤200 字符，模型不需要读回界面本身）。
func TestCallSuccessLine(t *testing.T) {
	tool := NewTool()
	args := `{"version":1,"blocks":[["Card",{"title":"今日"},["KeyValue",{"items":[["QPS","6.2k"]]}],["Alert",{},"一句话"]]]}`
	got, err := tool.Call(context.Background(), "render_ui", args)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if want := "rendered 3 blocks [Card, KeyValue, Alert]"; got != want {
		t.Fatalf("Call() = %q，want %q", got, want)
	}
	if n := utf8.RuneCountInString(got); n > 200 {
		t.Fatalf("结果 %d 字符 > 200", n)
	}
}

// TestCallFailureNeverSuccess 校验失败时**绝不**回一行确认（否则模型以为读者看到了）。
func TestCallFailureNeverSuccess(t *testing.T) {
	tool := NewTool()
	got, err := tool.Call(context.Background(), "render_ui", `{"version":1,"blocks":[["Chart",{}]]}`)
	if err == nil {
		t.Fatalf("非法块树必须报错，实际返回 %q", got)
	}
	if CodeOf(err) != CodeUnknownType {
		t.Fatalf("错误码 = %q，want %q: %v", CodeOf(err), CodeUnknownType, err)
	}
}

// TestErrorsAreTeachable 错误必须写清「哪个类型、哪一项、该写什么」——模型当轮可自纠。
func TestErrorsAreTeachable(t *testing.T) {
	cases := []struct {
		name  string
		args  string
		code  string
		wants []string
	}{
		{
			// S3 起词表里已经**没有**「以后再做」的类型：24 个原语全在，所以文案不再提
			// 「交互原语在 S3」，而是把 24 个名字 + 4 个预设全列出来（模型能一次改对）。
			name:  "未知类型只报那一个类型 + 24 个原语 + 4 个预设名",
			args:  `{"version":1,"blocks":[["Chart",{}]]}`,
			code:  CodeUnknownType,
			wants: []string{"Chart", "Card", "KeyValue", "KpiCard", "Button", "Input", "Switch"},
		},
		{
			name:  "容器子类型错误精确到「谁只接受什么、收到什么」",
			args:  `{"version":1,"blocks":[["Text",{},["Card",{}]]]}`,
			code:  CodeChildrenInvalid,
			wants: []string{"Text 只接受正文文本", "收到 Card", "Card/Row/Column"},
		},
		{
			name:  "props 错误附该类型的签名",
			args:  `{"version":1,"blocks":[["Alert",{"level":"fatal"},"x"]]}`,
			code:  CodePropsInvalid,
			wants: []string{"Alert.level", "info|warn|error", "Alert { level?: info|warn|error, title?: string }"},
		},
		{
			name:  "样式逃逸要说清为什么不接受",
			args:  `{"version":1,"blocks":[["Card",{"style":{"color":"red"}}]]}`,
			code:  CodePropsInvalid,
			wants: []string{"style", "不接受任意样式"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := NewTool().ValidParams(context.Background(), "render_ui", c.args)
			if err == nil {
				t.Fatal("应当拒绝")
			}
			if got := CodeOf(err); got != c.code {
				t.Fatalf("错误码 %q ≠ %q: %v", got, c.code, err)
			}
			for _, w := range c.wants {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("文案缺 %q：%v", w, err)
				}
			}
		})
	}
}

// TestButtonPayloadBoundary Button.payload 的 2 KB 上限是**精确边界**（2048 过 / 2049 拒）。
//
// 为什么单独钉：这个值直接复用协议 §2 的 value 上限（`WIDGET_VALUE_MAX_BYTES`）。只测
// 「大一点会拒」包不住它漂移（2100 也满足「会拒」），而漂 1 字节 = 一条本可以发出去的动作
// 在读者点下去时被拒。口径与 TS 的 BLOCK_PAYLOAD_MAX_BYTES 同一条（两头都量 canonicalJson）。
func TestButtonPayloadBoundary(t *testing.T) {
	mk := func(n int) string {
		// {"blob":"…"} = 9 + n + 2 字节；n=2037 → 2048（通过），n=2038 → 2049（拒绝）。
		return `{"version":1,"blocks":[["Button",{"label":"go","action":"go","payload":{"blob":"` +
			strings.Repeat("x", n) + `"}}]]}`
	}
	if err := NewTool().ValidParams(context.Background(), name, mk(2037)); err != nil {
		t.Fatalf("chunks 恰好 2048 字节必须通过：%v", err)
	}
	err := NewTool().ValidParams(context.Background(), name, mk(2038))
	if err == nil {
		t.Fatal("payload 2049 字节必须拒绝")
	}
	if got := CodeOf(err); got != CodePropsInvalid {
		t.Fatalf("错误码 %q，want %q: %v", got, CodePropsInvalid, err)
	}
}

// TestCanonicalJSON 字节口径（8 KB 上限与实例 id 的种子都吃它）：键排序、无空白、不转义 HTML。
func TestCanonicalJSON(t *testing.T) {
	var v any
	if err := json.Unmarshal([]byte(`{"b":1,"a":"<x>","c":["s",true,null]}`), &v); err != nil {
		t.Fatal(err)
	}
	if got, want := canonicalJSON(v), `{"a":"<x>","b":1,"c":["s",true,null]}`; got != want {
		t.Fatalf("canonicalJSON = %s，want %s", got, want)
	}
}

// TestSizeBoundary 8 KB 是**拒绝**而不是截断：边界两侧各一个断言。
func TestSizeBoundary(t *testing.T) {
	mk := func(n int) string {
		b, _ := json.Marshal([]any{[]any{"Card", map[string]any{"title": strings.Repeat("a", n)}}})
		return `{"version":1,"blocks":` + string(b) + `}`
	}
	if err := NewTool().ValidParams(context.Background(), "render_ui", mk(MaxBytes-100)); err != nil {
		t.Fatalf("%d 字节左右应当通过: %v", MaxBytes-100, err)
	}
	err := NewTool().ValidParams(context.Background(), "render_ui", mk(MaxBytes+100))
	if err == nil || CodeOf(err) != CodeTooLarge {
		t.Fatalf("超限必须报 too_large，实际 %v", err)
	}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestWriteSchemaSnapshot 把工具 schema 的**字节**写到 $RENDER_UI_SCHEMA_OUT（供 TS 侧快照）。
//
// 为什么由 Go 写文件、JS 只读：Go 是 schema 的唯一真源。JS 手抄一份 = 迟早对不上，
// 快照就成了摆设（`npm run test:render-ui-schema` 算的是这份字节的 sha256）。
// 没设环境变量 = 普通 `go test` 里什么都不做（不产生副作用、不需要临时目录）。
func TestWriteSchemaSnapshot(t *testing.T) {
	out := os.Getenv("RENDER_UI_SCHEMA_OUT")
	if out == "" {
		t.Skip("RENDER_UI_SCHEMA_OUT 未设置（只有 npm run test:render-ui-schema 需要它）")
	}
	tool := NewTool()
	payload := map[string]any{
		"name":        tool.Name(),
		"description": tool.Description(),
		"parameters":  tool.Parameters(),
	}
	b, err := json.Marshal(payload) // map 键排序 → 字节稳定
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
