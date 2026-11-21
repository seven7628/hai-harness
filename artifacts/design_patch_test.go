package artifacts

// design_patch_test.go —— 设计模式源码改稿（D2-A）的纯函数契约。
//
// 每条用例对应 design_patch.go 文件头的一条纪律：
//   - 只认 data-src（没有就失败，不猜）；
//   - 一个 op 列表 = 一个事务（失败不产出半份源码）；
//   - 只改 inline style；
//   - setText 只改纯文本元素；
//   - 逆操作由服务端从源码读旧值（没有 inline 声明 → remove）。

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const designDoc = `<html>
<head><style>.hero { color: blue; }</style></head>
<body>
  <h1 id="title" class="hero">Hello</h1>
  <p id="sub">A paragraph &amp; more</p>
  <div id="card" style="color: red; padding: 4px">
    <span id="inner">nested</span>
  </div>
  <img id="pic" src="a.png" alt="x">
</body>
</html>
`

// lineColOf 测试用：找一段子串在源码里的行列（1 基，字节列）。
func lineColOf(t *testing.T, src []byte, needle string) (int, int) {
	t.Helper()
	at := bytes.Index(src, []byte(needle))
	if at < 0 {
		t.Fatalf("源码里没有 %q", needle)
	}
	ix := newLineIndex(src)
	line, col := ix.lineCol(at)
	return line, col
}

func dataSrcOf(t *testing.T, src []byte, rel, needle string) string {
	t.Helper()
	line, col := lineColOf(t, src, needle)
	return rel + ":" + itoa(line) + ":" + itoa(col)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestParseDataSrc(t *testing.T) {
	cases := []struct {
		in   string
		rel  string
		line int
		col  int
		ok   bool
	}{
		{"artifacts/a/index.html:12:5", "artifacts/a/index.html", 12, 5, true},
		// 路径里带冒号（macOS 允许）：必须从右侧切，否则会改到一个不存在的文件。
		{"artifacts/a/we:ird.html:3:1", "artifacts/a/we:ird.html", 3, 1, true},
		{"", "", 0, 0, false},
		{"artifacts/a/index.html", "", 0, 0, false},
		{"artifacts/a/index.html:0:1", "", 0, 0, false},
		{"artifacts/a/index.html:1:x", "", 0, 0, false},
	}
	for _, c := range cases {
		rel, line, col, ok := ParseDataSrc(c.in)
		if ok != c.ok || rel != c.rel || line != c.line || col != c.col {
			t.Fatalf("ParseDataSrc(%q) = (%q,%d,%d,%v)，期望 (%q,%d,%d,%v)",
				c.in, rel, line, col, ok, c.rel, c.line, c.col, c.ok)
		}
	}
}

func TestApplyDesignOpsSetText(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	out, res, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: ds, Tag: "h1", Selector: "#title", Text: "新标题"},
	})
	if err != nil {
		t.Fatalf("setText 失败: %v", err)
	}
	if !strings.Contains(string(out), `<h1 id="title" class="hero">新标题</h1>`) {
		t.Fatalf("文案没有落到源码里:\n%s", out)
	}
	// 只改了文案：标签、class、其它行一字不差。
	if strings.Count(string(out), "\n") != strings.Count(designDoc, "\n") {
		t.Fatalf("setText 不该增删行（行号会整体漂移）")
	}
	if !res.Changed || len(res.Applied) != 1 || len(res.Inverse) != 1 {
		t.Fatalf("结果形状不对: %+v", res)
	}
	if res.Applied[0].OldText != "Hello" {
		t.Fatalf("旧文案必须由服务端从源码读出: %q", res.Applied[0].OldText)
	}
	inv := res.Inverse[0]
	if inv.Op != DesignOpSetText || inv.Text != "Hello" {
		t.Fatalf("逆操作应是 setText(Hello): %+v", inv)
	}
	// 逆操作要指到**新版本**里的位置（同一个元素，起始标签偏移不变）。
	if inv.DataSrc != ds {
		t.Fatalf("逆操作的 data_src 应指向新源码里的同一元素: %q vs %q", inv.DataSrc, ds)
	}
}

func TestApplyDesignOpsEscapesText(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	out, _, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: ds, Text: `a < b & "c"`},
	})
	if err != nil {
		t.Fatalf("setText 失败: %v", err)
	}
	if !strings.Contains(string(out), `a &lt; b &amp; &#34;c&#34;`) {
		t.Fatalf("文案必须 HTML 转义（否则会把标签结构写坏）:\n%s", out)
	}
}

func TestApplyDesignOpsSetStyleExisting(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<div id="card"`)
	out, res, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetStyle, DataSrc: ds, Prop: "color", Value: "rgb(0, 128, 0)"},
	})
	if err != nil {
		t.Fatalf("setStyle 失败: %v", err)
	}
	if !strings.Contains(string(out), `style="color: rgb(0, 128, 0); padding: 4px"`) {
		t.Fatalf("已有声明必须**原地**替换（不能重排）:\n%s", out)
	}
	if res.Applied[0].OldValue != "red" || res.Inverse[0].Value != "red" || res.Inverse[0].Remove {
		t.Fatalf("旧值应来自源码的 inline 声明: %+v / %+v", res.Applied[0], res.Inverse[0])
	}
}

func TestApplyDesignOpsSetStyleAddsAndRemoves(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	out, res, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetStyle, DataSrc: ds, Prop: "font-size", Value: "32px"},
	})
	if err != nil {
		t.Fatalf("setStyle 失败: %v", err)
	}
	if !strings.Contains(string(out), `<h1 id="title" class="hero" style="font-size: 32px">`) {
		t.Fatalf("没有 style 属性时应追加一条（不动原有属性顺序）:\n%s", out)
	}
	// 原来没有 inline 声明 → 逆操作是 remove，而不是把 computed 值写死。
	if !res.Inverse[0].Remove || res.Inverse[0].Value != "" {
		t.Fatalf("没有 inline 旧值时逆操作必须是 remove: %+v", res.Inverse[0])
	}
	// 撤销（remove）后必须**字节级**回到原样 —— 重做要复用原来的 data_src。
	back, res2, err := ApplyDesignOps(out, "artifacts/x/index.html", res.Inverse)
	if err != nil {
		t.Fatalf("撤销失败: %v", err)
	}
	if !bytes.Equal(back, src) {
		t.Fatalf("撤销后源码必须与原文一致:\n%q\n%q", back, src)
	}
	if !res2.Changed {
		t.Fatalf("撤销是一次真实改动（Changed 必须为 true）")
	}
	// 再撤一次（声明已经不存在）→ 幂等，不算改动。
	_, res3, err := ApplyDesignOps(back, "artifacts/x/index.html", res.Inverse)
	if err != nil {
		t.Fatalf("重复撤销失败: %v", err)
	}
	if res3.Changed {
		t.Fatalf("撤销一个已经不存在的东西不该算改动")
	}
}

func TestApplyDesignOpsMultipleOpsOneElement(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	out, res, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: ds, Text: "Hello again"},
		{Op: DesignOpSetStyle, DataSrc: ds, Prop: "color", Value: "#123456"},
		{Op: DesignOpSetStyle, DataSrc: ds, Prop: "margin", Value: "0 0 8px"},
	})
	if err != nil {
		t.Fatalf("多 op 失败: %v", err)
	}
	if !strings.Contains(string(out), `<h1 id="title" class="hero" style="color: #123456; margin: 0 0 8px">Hello again</h1>`) {
		t.Fatalf("同元素的多条 op 必须合成一次替换:\n%s", out)
	}
	if len(res.Applied) != 3 || len(res.Inverse) != 3 {
		t.Fatalf("applied/inverse 必须与 op 一一对应: %+v", res)
	}
	// 逆操作按**反序**重放也不该破坏结构（这里直接正序应用，验证字节可逆）。
	back, _, err := ApplyDesignOps(out, "artifacts/x/index.html", res.Inverse)
	if err != nil {
		t.Fatalf("撤销失败: %v", err)
	}
	if !bytes.Equal(back, src) {
		t.Fatalf("撤销后应回到原文:\n%q\n%q", back, src)
	}
}

func TestApplyDesignOpsMultipleElementsRecomputesDataSrc(t *testing.T) {
	// 单行文档：改前一个元素会把它**同一行**后面的元素列号推后，所以逆操作的
	// data_src 必须重算 —— 用旧位置撤销会改到别人身上。
	src := []byte(`<div id="a">A</div><div id="b">B</div>`)
	dsA := dataSrcOf(t, src, "artifacts/x/index.html", `<div id="a"`)
	dsB := dataSrcOf(t, src, "artifacts/x/index.html", `<div id="b"`)
	out, res, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetStyle, DataSrc: dsA, Prop: "padding", Value: "2px"},
		{Op: DesignOpSetStyle, DataSrc: dsB, Prop: "color", Value: "green"},
	})
	if err != nil {
		t.Fatalf("多元素失败: %v", err)
	}
	if !strings.Contains(string(out), `<div id="b" style="color: green">`) {
		t.Fatalf("第二个元素没改到:\n%s", out)
	}
	if res.Inverse[1].DataSrc == dsB {
		t.Fatalf("逆操作的 data_src 还是旧位置（前面元素的插入把 %s 推后了）: %+v", dsB, res.Inverse[1])
	}
	back, _, err := ApplyDesignOps(out, "artifacts/x/index.html", res.Inverse)
	if err != nil {
		t.Fatalf("撤销失败: %v", err)
	}
	if !bytes.Equal(back, src) {
		t.Fatalf("撤销后应回到原文:\n%q\n%q", back, src)
	}
}

func TestApplyDesignOpsMissingTarget(t *testing.T) {
	src := []byte(designDoc)
	// 行号漂到文件末尾之外。
	_, _, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: "artifacts/x/index.html:999:1", Text: "x"},
	})
	if !errors.Is(err, ErrDesignTargetNotFound) {
		t.Fatalf("越界 data-src 必须是 TARGET_NOT_FOUND，实际 %v", err)
	}
	// 偏移上不是标签（指到文本里）。
	line, col := lineColOf(t, src, "Hello")
	_, _, err = ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: "artifacts/x/index.html:" + itoa(line) + ":" + itoa(col), Text: "x"},
	})
	if !errors.Is(err, ErrDesignTargetNotFound) {
		t.Fatalf("指到文本里的 data-src 必须是 TARGET_NOT_FOUND，实际 %v", err)
	}
	// tag 对不上（行号漂移的最后一道保险）。
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	_, _, err = ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: ds, Tag: "h2", Text: "x"},
	})
	if !errors.Is(err, ErrDesignTargetNotFound) {
		t.Fatalf("tag 不符必须是 TARGET_NOT_FOUND，实际 %v", err)
	}
	// 只有 selector（没有 data-src）且 id 不存在。
	_, _, err = ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, Selector: "#nope", Text: "x"},
	})
	if !errors.Is(err, ErrDesignTargetNotFound) {
		t.Fatalf("找不到 id 必须是 TARGET_NOT_FOUND，实际 %v", err)
	}
}

func TestApplyDesignOpsNoPartialResult(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	out, _, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: ds, Text: "changed"},
		{Op: DesignOpSetStyle, DataSrc: "artifacts/x/index.html:999:1", Prop: "color", Value: "red"},
	})
	if err == nil {
		t.Fatalf("第二条 op 定位失败时整批必须失败")
	}
	if out != nil {
		t.Fatalf("失败时不能返回半份源码: %q", out)
	}
	if !bytes.Equal(src, []byte(designDoc)) {
		t.Fatalf("失败不该改动输入")
	}
}

func TestApplyDesignOpsRejectsUnsupported(t *testing.T) {
	src := []byte(designDoc)
	// 含子元素的元素：setText 会把结构吃掉（逆操作也还原不了）。
	dsCard := dataSrcOf(t, src, "artifacts/x/index.html", `<div id="card"`)
	_, _, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: dsCard, Text: "flat"},
	})
	if !errors.Is(err, ErrDesignUnsupported) {
		t.Fatalf("含子元素的 setText 必须是 UNSUPPORTED，实际 %v", err)
	}
	// void 元素（img）：没有"文案"可改。
	dsImg := dataSrcOf(t, src, "artifacts/x/index.html", `<img id="pic"`)
	_, _, err = ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: dsImg, Text: "x"},
	})
	if !errors.Is(err, ErrDesignUnsupported) {
		t.Fatalf("void 元素的 setText 必须是 UNSUPPORTED，实际 %v", err)
	}
	// void 元素的 setStyle 是成立的（只动起始标签）。
	out, _, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetStyle, DataSrc: dsImg, Prop: "margin", Value: "0"},
	})
	if err != nil {
		t.Fatalf("void 元素的 setStyle 应成功: %v", err)
	}
	if !strings.Contains(string(out), `<img id="pic" src="a.png" alt="x" style="margin: 0">`) {
		t.Fatalf("void 元素的属性追加位置不对:\n%s", out)
	}
}

func TestApplyDesignOpsRejectsBadStyle(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	for _, op := range []DesignOp{
		{Op: DesignOpSetStyle, DataSrc: ds, Prop: "position", Value: "fixed"},             // 不在白名单
		{Op: DesignOpSetStyle, DataSrc: ds, Prop: "color", Value: "red; position: fixed"}, // 注入第二条声明
		{Op: DesignOpSetStyle, DataSrc: ds, Prop: "color", Value: ""},                     // 空值
		{Op: "setClass", DataSrc: ds},                                                     // D3 的 op
	} {
		if _, _, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{op}); !errors.Is(err, ErrDesignInvalidOp) {
			t.Fatalf("op %+v 应被拒绝为 INVALID，实际 %v", op, err)
		}
	}
}

func TestApplyDesignOpsNoChange(t *testing.T) {
	src := []byte(designDoc)
	ds := dataSrcOf(t, src, "artifacts/x/index.html", `<h1 id="title"`)
	out, res, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetText, DataSrc: ds, Text: "Hello"},
	})
	if err != nil {
		t.Fatalf("无改动不该报错: %v", err)
	}
	if res.Changed || !bytes.Equal(out, src) {
		t.Fatalf("改成原文案必须 Changed=false（不发布空版本）")
	}
}

func TestApplyDesignOpsSelectorFallback(t *testing.T) {
	// 没有 data-src（例如 partial 页面/动态元素）时，`#id` 是唯一允许的降级定位。
	src := []byte(designDoc)
	out, _, err := ApplyDesignOps(src, "artifacts/x/index.html", []DesignOp{
		{Op: DesignOpSetStyle, Selector: "#sub", Prop: "padding", Value: "8px"},
	})
	if err != nil {
		t.Fatalf("#id 降级定位失败: %v", err)
	}
	if !strings.Contains(string(out), `<p id="sub" style="padding: 8px">`) {
		t.Fatalf("降级定位没改到元素:\n%s", out)
	}
}
