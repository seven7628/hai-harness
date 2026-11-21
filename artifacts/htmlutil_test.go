package artifacts

// htmlutil_test.go —— 注入工具的契约测试（P1 / §14.1、§10.3、§10.5）。
//
// 断言的都是"产品能看见的性质"，不是实现细节：
//   - 只追加属性 → 页面原有属性顺序与引号风格一字不动（否则页面自己的 CSS 选择器
//     `div[class=hero]` 之类仍要能命中）；
//   - 行列按**源字节**算 → 用户拿 data-src 回查源码必须落在那一行那一列；
//   - 注入只在响应里 → 这里返回的字节不进磁盘（磁盘不变由 preview_host_test 断言）；
//   - 两次注入同输入同输出 → 行号可复现；
//   - >2MB / `<frameset>` → partial，只剩 Inspector。

import (
	"bytes"
	"strings"
	"testing"
)

// 一份"手数过行列"的样例：断言用的是这里算出来的字面量，不是用被测函数算出来的。
//
//	line 1 col 1  <!DOCTYPE html>
//	line 2 col 1  <html>
//	line 3 col 1  <head>     （head 只插 Inspector，不加 data-src）
//	line 3 col 7  <title>
//	line 4 col 1  <body>
//	line 5 col 3    <div id="a">
//	line 6 col 3    <span>
const lineColSample = `<!DOCTYPE html>
<html>
<head><title>t</title></head>
<body>
  <div id="a">x</div>
  <span>y</span>
</body>
</html>
`

func TestInjectPreviewDataSrcLineCol(t *testing.T) {
	out, partial := InjectPreview([]byte(lineColSample), "index.html", "/ws_x/art_1/1/sig/", "abc123", "art_1", 1)
	if partial {
		t.Fatal("小页面不该 partial")
	}
	got := string(out)
	want := []string{
		`data-src="index.html:2:1"`, // <html>
		`data-src="index.html:3:7"`, // <title>
		`data-src="index.html:4:1"`, // <body>
		`data-src="index.html:5:3"`, // <div>
		`data-src="index.html:6:3"`, // <span>
		`data-src="index.html:8:1"`, // </html> 之前的… 见下一条断言
	}
	for _, w := range want[:5] {
		if !strings.Contains(got, w) {
			t.Fatalf("缺 %s\n---\n%s", w, got)
		}
	}
	// head 是唯一拿到注入片段、但**不**加 data-src 的起始标签。
	if strings.Contains(got, `data-src="index.html:3:1"`) {
		t.Fatalf("<head> 不该有 data-src:\n%s", got)
	}
	// 注入片段必须紧跟在 <head> 之后（base 在 Inspector 之前）。
	if !strings.Contains(got, `<head><base href="/ws_x/art_1/1/sig/"><script src="/__inspector.js?nonce=abc123" data-artifact="art_1" data-version="1" data-version-id="" data-src-base="index.html"></script>`) {
		t.Fatalf("head 注入片段不对:\n%s", got)
	}
	// 注入串里不得有换行：数一遍行数必须与原文档一致。
	if n := strings.Count(got, "\n"); n != strings.Count(lineColSample, "\n") {
		t.Fatalf("注入改变了行数: %d != %d", n, strings.Count(lineColSample, "\n"))
	}
}

func TestInjectPreviewUnquotedAndMultilineAttrs(t *testing.T) {
	src := "<html><head></head><body>\n<div class=hero id=top\n  data-x=1>hi</div>\n</body></html>"
	out, _ := InjectPreview([]byte(src), "a.html", "/b/", "n", "art_1", 1)
	got := string(out)
	// 无引号属性原样保留，data-src 追加在最后一个属性之后（不重排）。
	if !strings.Contains(got, `<div class=hero id=top
  data-x=1 data-src="a.html:2:1">`) {
		t.Fatalf("跨行/无引号属性被改动了:\n%s", got)
	}
	// 跨行属性的行列以**标签起始的 `<`** 为准（第 2 行第 1 列）。
	if !strings.Contains(got, `data-src="a.html:2:1"`) {
		t.Fatalf("跨行标签的行列不对:\n%s", got)
	}
}

func TestInjectPreviewSelfClosing(t *testing.T) {
	src := `<html><head></head><body><br/><img src=x /></body></html>`
	out, _ := InjectPreview([]byte(src), "s.html", "/b/", "n", "art_1", 1)
	got := string(out)
	if !strings.Contains(got, `<br data-src="s.html:1:26"/>`) {
		t.Fatalf("自闭合 <br/> 注入位置不对:\n%s", got)
	}
	if !strings.Contains(got, `<img src=x data-src="s.html:1:31" />`) {
		t.Fatalf("自闭合 <img … /> 注入位置不对:\n%s", got)
	}
	if strings.Contains(got, `//>`) {
		t.Fatalf("自闭合标签被破坏了:\n%s", got)
	}
}

func TestInjectPreviewNoHead(t *testing.T) {
	// 完全没有 <head>：补最小 head，且必须在页面内容之前。
	out, _ := InjectPreview([]byte(`<div>x</div>`), "n.html", "/base/", "z", "art_1", 2)
	got := string(out)
	if !strings.HasPrefix(got, `<head><base href="/base/">`) {
		t.Fatalf("无 head 时没有补最小 head:\n%s", got)
	}
	if !strings.Contains(got, `data-artifact="art_1" data-version="2"`) {
		t.Fatalf("补的 head 缺身份属性:\n%s", got)
	}
	if strings.Index(got, "<head>") > strings.Index(got, "<div") {
		t.Fatalf("补的 head 落在了内容之后:\n%s", got)
	}

	// 有 doctype：head 必须排在 doctype 之后（否则浏览器进 quirks 模式，页面变形）。
	out2, _ := InjectPreview([]byte("<!DOCTYPE html>\n<html><body>x</body></html>"), "d.html", "/base/", "z", "art_1", 1)
	got2 := string(out2)
	if !strings.HasPrefix(got2, "<!DOCTYPE html>") {
		t.Fatalf("doctype 被破坏了:\n%s", got2)
	}
	if strings.Index(got2, "<head>") > strings.Index(got2, "<html") {
		t.Fatalf("head 应插在 doctype 之后、<html> 之前:\n%s", got2)
	}
}

func TestInjectPreviewPartialBySize(t *testing.T) {
	// >2MB：只注入 Inspector，不注入 data-src（§10.5）。
	big := []byte(`<html><head></head><body>` + strings.Repeat("<p>x</p>", 300_000) + `</body></html>`)
	if len(big) <= previewInjectMaxBytes {
		t.Fatalf("样例只有 %d 字节，没超过门槛", len(big))
	}
	out, partial := InjectPreview(big, "big.html", "/b/", "n", "art_1", 1)
	if !partial {
		t.Fatal(">2MB 应 partial")
	}
	got := string(out)
	if strings.Contains(got, "data-src=") {
		t.Fatal("partial 时不该注入 data-src")
	}
	if !strings.Contains(got, `/__inspector.js?nonce=n`) {
		t.Fatal("partial 时仍必须注入 Inspector")
	}
	if n := strings.Count(got, "\n"); n != strings.Count(string(big), "\n") {
		t.Fatalf("注入改变了行数: %d != %d", n, strings.Count(string(big), "\n"))
	}
}

func TestInjectPreviewPartialByFrameset(t *testing.T) {
	src := `<!DOCTYPE html><html><head><title>f</title></head><frameset cols="1*"><frame src="a.html"></frameset></html>`
	out, partial := InjectPreview([]byte(src), "f.html", "/b/", "n", "art_1", 1)
	if !partial {
		t.Fatal("含 <frameset> 应 partial")
	}
	if strings.Contains(string(out), "data-src=") {
		t.Fatalf("frameset 文档不该注入 data-src:\n%s", out)
	}
	if !strings.Contains(string(out), `/__inspector.js`) {
		t.Fatal("frameset 文档仍必须注入 Inspector")
	}
}

func TestInjectPreviewReproducible(t *testing.T) {
	src := []byte(lineColSample)
	orig := append([]byte(nil), src...)
	a, pa := InjectPreview(src, "index.html", "/base/", "n0", "art_1", 3)
	b, pb := InjectPreview(src, "index.html", "/base/", "n0", "art_1", 3)
	if pa != pb {
		t.Fatalf("partial 不一致: %v %v", pa, pb)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("同输入两次注入结果不同（行号不可复现）")
	}
	// 源字节不得被就地改动（注入只发生在响应里）。
	if !bytes.Equal(src, orig) {
		t.Fatal("InjectPreview 就地修改了源字节")
	}
}

func TestWithAttrAppendOnly(t *testing.T) {
	cases := []struct{ raw, want string }{
		{`<div class=hero>`, `<div class=hero data-src="a:1:1">`},
		{`<div class="hero" id=t>`, `<div class="hero" id=t data-src="a:1:1">`},
		{`<div >`, `<div data-src="a:1:1" >`},
		{`<br/>`, `<br data-src="a:1:1"/>`},
		{`<br />`, `<br data-src="a:1:1" />`},
		{`<input name=x />`, `<input name=x data-src="a:1:1" />`},
		{`<a title="a>b">`, `<a title="a>b" data-src="a:1:1">`},
	}
	for _, c := range cases {
		if got := string(withAttr([]byte(c.raw), "data-src", "a:1:1")); got != c.want {
			t.Fatalf("withAttr(%q) = %q, want %q", c.raw, got, c.want)
		}
	}
	// 值里的引号/& 必须转义（否则注入会把标签写坏）。
	if got := string(withAttr([]byte(`<div>`), "data-src", `a"b&c`)); !strings.Contains(got, `data-src="a&#34;b&amp;c"`) {
		t.Fatalf("属性值没转义: %s", got)
	}
}

func TestLineIndex(t *testing.T) {
	src := []byte("ab\ncd\n\nef")
	ix := newLineIndex(src)
	cases := []struct {
		off, line, col int
	}{
		{0, 1, 1}, {1, 1, 2}, {2, 1, 3}, // 换行本身属于上一行末列
		{3, 2, 1}, {5, 2, 3},
		{6, 3, 1},
		{7, 4, 1}, {9, 4, 3},
		{999, 4, 993}, // 越界不 panic，按末行推列
	}
	for _, c := range cases {
		if l, col := ix.lineCol(c.off); l != c.line || col != c.col {
			t.Fatalf("lineCol(%d) = %d:%d, want %d:%d", c.off, l, col, c.line, c.col)
		}
	}
}
