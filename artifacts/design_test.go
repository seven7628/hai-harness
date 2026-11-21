package artifacts

// design_test.go —— 能力矩阵的契约（§3 / §17.2）。
//
// 断言的都是"用户能看见的档位与原因"，不是实现细节：
//   - HTML 与 SVG（HTML 壳）全量注入是 full（可编辑）；
//   - HTML / SVG partial 是 reference（能选、没有源码行号），**不可编辑**；
//   - SVG 有 HTML 壳：full（partial 时 reference）；Markdown / PDF / 图片 / React / design / slides 一律 none；
//   - `.css` 这类被 InferType 标成 html 的入口也必须是 none（NOT_A_PAGE）——
//     这是整个矩阵最容易写错的一条：`Artifact.Type == "html"` 不等于"是页面"。

import (
	"encoding/json"
	"testing"
)

// designArtifact 构造一条产物 + 版本；type 留空表示"老 manifest 没写 type"。
func designArtifact(entry, typ string) (Artifact, ArtifactVersion) {
	if typ == "" {
		typ = InferType(entry)
	}
	a := Artifact{ID: "art_1", Entry: entry, Type: typ, Latest: 1}
	v := ArtifactVersion{ArtifactID: a.ID, Version: 1, VersionID: "sha256:v1", Entry: entry}
	return a, v
}

func TestIsHTMLDocument(t *testing.T) {
	for _, entry := range []string{"index.html", "a.HTM", "pages/b.xhtml", "dir/x.HTML"} {
		if !IsHTMLDocument(entry) {
			t.Fatalf("%q 应被判为 HTML 文档", entry)
		}
	}
	// InferType 会把这些标成 html，但它们不是页面。
	for _, entry := range []string{"style.css", "logo.png", "app.tsx", "data.json", "", "index"} {
		if IsHTMLDocument(entry) {
			t.Fatalf("%q 不该被判为 HTML 文档", entry)
		}
	}
}

func TestDesignCapabilityMatrix(t *testing.T) {
	cases := []struct {
		name    string
		entry   string
		typ     string
		partial bool
		mode    DesignMode
		reason  DesignReason
		ed      bool
	}{
		// HTML：full / reference 两档，是唯一"可编辑"的入口。
		{"html full", "index.html", TypeHTML, false, DesignFull, ReasonHTMLOK, true},
		{"html full (htm)", "a.htm", TypeHTML, false, DesignFull, ReasonHTMLOK, true},
		{"html partial", "index.html", TypeHTML, true, DesignReference, ReasonHTMLPartial, false},
		// 老 manifest 没写 type：Type 为空时按 html 处理，但仍要看扩展名。
		{"html type empty", "index.html", "", false, DesignFull, ReasonHTMLOK, true},
		// Type 层先判：SVG 走壳（full/reference），未实现的类型仍是 none。
		{"svg", "logo.svg", TypeSVG, false, DesignFull, ReasonSVGOK, true},
		{"markdown", "README.md", TypeMarkdown, false, DesignNone, ReasonMarkdownUnrendered, false},
		{"pdf", "spec.pdf", TypePDF, false, DesignNone, ReasonPDFViewer, false},
		{"react", "App.tsx", TypeReact, false, DesignNone, ReasonReactNoBuild, false},
		{"design canvas", "board.json", TypeDesign, false, DesignNone, ReasonCanvasDeferred, false},
		{"slides", "deck.json", TypeSlides, false, DesignNone, ReasonSlidesDeferred, false},
		// 图片入口：InferType 给的是 html，能力判定必须自己认出它不是页面。
		{"png", "shot.png", "", false, DesignNone, ReasonImageDocument, false},
		{"jpeg", "shot.JPEG", TypeHTML, false, DesignNone, ReasonImageDocument, false},
		{"webp", "shot.webp", "", false, DesignNone, ReasonImageDocument, false},
		// 文本/二进制入口被 InferType 标成 html：一样不许进设计模式。
		{"css entry", "style.css", "", false, DesignNone, ReasonNotAPage, false},
		{"js entry", "app.js", "", false, DesignNone, ReasonNotAPage, false},
		{"json entry", "data.json", TypeHTML, false, DesignNone, ReasonNotAPage, false},
		// SVG partial 仍是 reference：能选中，但没有源码行号。
		{"svg partial", "logo.svg", TypeSVG, true, DesignReference, ReasonSVGPartial, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, v := designArtifact(tc.entry, tc.typ)
			info := DesignCapability(a, v, tc.partial)
			if info.Mode != tc.mode || info.Reason != tc.reason {
				t.Fatalf("mode/reason = %s/%s，期望 %s/%s", info.Mode, info.Reason, tc.mode, tc.reason)
			}
			if info.Editable != tc.ed {
				t.Fatalf("editable = %v，期望 %v（只有 full 可编辑）", info.Editable, tc.ed)
			}
			if info.Partial != tc.partial {
				t.Fatalf("partial = %v，期望 %v", info.Partial, tc.partial)
			}
			if info.Entry != v.Entry || info.Type != a.Type {
				t.Fatalf("entry/type 必须原样回填: %+v", info)
			}
			if info.MaxElements != SelectionMaxPerSend {
				t.Fatalf("max_elements = %d，期望与 SelectionMaxPerSend 一致（%d）", info.MaxElements, SelectionMaxPerSend)
			}
		})
	}
}

// I9 的前半段（能力 none 时绝不发 enable）由 UI 保证；这里保证 UI 拿到的是
// "可编辑 = 只有 full"，以及 JSON 形状就是 §3.3 那七个键。
func TestDesignInfoJSONShape(t *testing.T) {
	a, v := designArtifact("index.html", TypeHTML)
	b, err := json.Marshal(DesignCapability(a, v, false))
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(b, &obj); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"mode", "reason", "editable", "entry", "type", "partial", "max_elements"} {
		if _, ok := obj[k]; !ok {
			t.Fatalf("design 对象缺字段 %q: %s", k, b)
		}
	}
	if obj["mode"] != string(DesignFull) || obj["reason"] != string(ReasonHTMLOK) || obj["editable"] != true {
		t.Fatalf("full 的 JSON 不对: %s", b)
	}

	// 档位与原因必须是文档里那几个字面量（前端 i18n 按它查表）。
	none, _ := designArtifact("style.css", "")
	bn, _ := json.Marshal(DesignCapability(none, ArtifactVersion{Entry: "style.css"}, false))
	if string(bn) == "" || !json.Valid(bn) {
		t.Fatalf("none 的 JSON 不合法: %s", bn)
	}
	if got := DesignCapability(none, ArtifactVersion{Entry: "style.css"}, false).Reason; got != "NOT_A_PAGE" {
		t.Fatalf("reason 的字面量必须与文档一致，得到 %q", got)
	}
}

func TestDesignBlocked(t *testing.T) {
	a, v := designArtifact("index.html", TypeHTML)
	full := DesignCapability(a, v, false)
	blocked := DesignBlocked(full)
	if blocked.Mode != DesignNone || blocked.Reason != ReasonInspectorBlocked || blocked.Editable {
		t.Fatalf("握手失败必须降成 none(INSPECTOR_BLOCKED)，得到 %+v", blocked)
	}
	// 已经更弱的能力原样返回：不能把"PDF 只能看"说成"CSP 拦了"。
	a2, v2 := designArtifact("spec.pdf", TypePDF)
	pdf := DesignCapability(a2, v2, false)
	if got := DesignBlocked(pdf); got != pdf {
		t.Fatalf("非 full 的能力不该被改写: %+v → %+v", pdf, got)
	}
	// partial(reference) 同理：没有 Inspector 的 partial 仍然是"注入没生效"，
	// 但降级只能由宿主调用；这里保证 DesignBlocked 不做无依据的降级。
	a3, v3 := designArtifact("index.html", TypeHTML)
	ref := DesignCapability(a3, v3, true)
	if got := DesignBlocked(ref); got != ref {
		t.Fatalf("reference 不该被 DesignBlocked 改写: %+v → %+v", ref, got)
	}
}
