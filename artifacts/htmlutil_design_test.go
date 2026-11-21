package artifacts

// htmlutil_design_test.go —— Design Mode 对注入工具的三处改造（§17.4）。
//
// 三条契约：
//   - 注入片段带上 data-version-id（Inspector 的 cfg.versionId 从它读）；
//   - partial 的判定只有一份实现（InjectionPartial），宿主算 design.partial 与
//     注入器写不写 data-src 必须同源；
//   - StripInjectedAttrs 只去 data-src，属性顺序与文本/注释一字不动。

import (
	"strings"
	"testing"
)

func TestPreviewHeadSnippetCarriesVersionID(t *testing.T) {
	out, partial := InjectPreviewWithIdentity([]byte(lineColSample), PreviewIdentity{
		Rel:        "index.html",
		BaseURL:    "/ws_x/art_1/3/sig/",
		Nonce:      "n0nce",
		ArtifactID: "art_1",
		Version:    3,
		VersionID:  "sha256:abcd",
	})
	if partial {
		t.Fatal("小页面不该 partial")
	}
	got := string(out)
	if !strings.Contains(got, `data-version-id="sha256:abcd"`) {
		t.Fatalf("注入片段缺 data-version-id:\n%s", got)
	}
	// 顺序固定：artifact → version → version-id → src-base（前端/文档按这个顺序读）。
	want := `data-artifact="art_1" data-version="3" data-version-id="sha256:abcd" data-src-base="index.html"`
	if !strings.Contains(got, want) {
		t.Fatalf("script 属性顺序不对:\n%s", got)
	}
	// 注入串不得含换行（行号映射的前提，见文件头第 2 条纪律）。
	if n := strings.Count(got, "\n"); n != strings.Count(lineColSample, "\n") {
		t.Fatalf("注入改变了行数: %d != %d", n, strings.Count(lineColSample, "\n"))
	}
	// 老签名仍然可用（薄壳），只是没有 version-id。
	old, _ := InjectPreview([]byte(lineColSample), "index.html", "/b/", "n", "art_1", 1)
	if !strings.Contains(string(old), `data-version-id=""`) {
		t.Fatalf("老签名应留空 data-version-id:\n%s", old)
	}
}

func TestInjectionPartial(t *testing.T) {
	if InjectionPartial([]byte(lineColSample)) {
		t.Fatal("小页面不是 partial")
	}
	if !InjectionPartial([]byte(`<html><frameset><frame src="a"></frameset></html>`)) {
		t.Fatal("frameset 必须判成 partial")
	}
	big := []byte(`<html><head></head><body>` + strings.Repeat("<p>x</p>", 300_000) + `</body></html>`)
	if !InjectionPartial(big) {
		t.Fatalf("超过 %d 字节必须 partial", previewInjectMaxBytes)
	}
	// 与注入器的第二个返回值同源：两处判定不一致会让"注入写了 data-src，能力却说
	// 没有行号"这种自相矛盾的状态出现。
	for _, src := range [][]byte{[]byte(lineColSample), big, []byte(`<frameset></frameset>`)} {
		_, partial := InjectPreviewWithIdentity(src, PreviewIdentity{Rel: "a.html"})
		if partial != InjectionPartial(src) {
			t.Fatalf("InjectionPartial 与注入结果不一致: %v != %v", partial, InjectionPartial(src))
		}
	}
}

func TestStripInjectedAttrs(t *testing.T) {
	src := `<div class="hero" data-src="index.html:5:3" data-nid="n1" id="top"><span>a &amp; b</span><!-- 注释 data-src="x" --></div>`
	got := StripInjectedAttrs(src)
	want := `<div class="hero" data-nid="n1" id="top"><span>a &amp; b</span><!-- 注释 data-src="x" --></div>`
	if got != want {
		t.Fatalf("只该去掉 data-src，其余一字不动:\n got=%s\nwant=%s", got, want)
	}
	// 文本里长得像注入属性的内容不动（script 正文是 TextToken）。
	js := `<script>var s = '<div data-src="x">';</script>`
	if StripInjectedAttrs(js) != js {
		t.Fatalf("script 正文被改动了: %s", StripInjectedAttrs(js))
	}
	// 名字相近的注入属性不能被误删（<script> 上的 data-src-base / data-version-id）。
	head := `<script src="/__inspector.js" data-artifact="art_1" data-version="3" data-version-id="sha256:x" data-src-base="index.html"></script>`
	if StripInjectedAttrs(head) != head {
		t.Fatalf("注入脚本的其它属性被删了: %s", StripInjectedAttrs(head))
	}
	// 自闭合标签：去掉 data-src 后仍是合法自闭合。
	if got := StripInjectedAttrs(`<img src="a.png" data-src="i.html:1:2" />`); got != `<img src="a.png" />` {
		t.Fatalf("自闭合标签不对: %s", got)
	}
	// 整份注入结果回剥 = 原文档 + 那段注入的 head 片段（属性顺序不变 ⇒ 可以逐字节比）。
	id := PreviewIdentity{
		Rel: "index.html", BaseURL: "/b/", Nonce: "n1",
		ArtifactID: "art_1", Version: 1, VersionID: "sha256:x",
	}
	injected, _ := InjectPreviewWithIdentity([]byte(lineColSample), id)
	// 注入片段本身不含 data-src，所以"剥掉 data-src 的注入结果"就是"原文档 + 注入片段"。
	wantInjected := strings.Replace(lineColSample, "<head>", "<head>"+previewHeadSnippet(id), 1)
	if back := StripInjectedAttrs(string(injected)); back != wantInjected {
		t.Fatalf("回剥后应与原文档一致:\n got=%q\nwant=%q", back, wantInjected)
	}
}
