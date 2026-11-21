package artifacts

import (
	"bytes"
	"strings"
	"testing"
)

const svgTestSource = `<?xml version="1.0"?>
<svg xmlns="http://www.w3.org/2000/svg" width="200" height="100">
  <rect x="1" y="2" width="10" height="10"/>
  <text x="4" y="20">Hi</text>
</svg>`

func TestInjectSourceAttrsKeepsSVGLineNumbers(t *testing.T) {
	out := string(InjectSourceAttrs([]byte(svgTestSource), "artifacts/logo.svg"))
	if !strings.Contains(out, `data-src="artifacts/logo.svg:3:3"`) {
		t.Fatalf("rect 的 data-src 行号不对（应为原 SVG 第 3 行）：%s", out)
	}
	if !strings.Contains(out, `data-src="artifacts/logo.svg:4:3"`) {
		t.Fatalf("text 的 data-src 行号不对（应为原 SVG 第 4 行）：%s", out)
	}
	if !strings.Contains(out, `<rect x="1" y="2" width="10" height="10"`) {
		t.Fatalf("原有属性必须一字不动：%s", out)
	}
}

func TestSVGPreviewShellInjectsInspectorAndSourceAttrs(t *testing.T) {
	out, partial := SVGPreviewShell([]byte(svgTestSource), PreviewIdentity{
		Rel: "artifacts/logo.svg", BaseURL: "/ws/art_1/1/sig/", Nonce: "n1",
		ArtifactID: "art_1", Version: 1, VersionID: "vid1",
	})
	if partial {
		t.Fatal("小 SVG 不该是 partial")
	}
	s := string(out)
	for _, want := range []string{
		`<!doctype html>`, `<svg xmlns="http://www.w3.org/2000/svg"`,
		`data-src="artifacts/logo.svg:3:3"`,
		`/__inspector.js?nonce=n1`,
		`data-artifact="art_1"`, `data-version-id="vid1"`,
		`data-src-base="artifacts/logo.svg"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("SVG 壳缺少 %q：%s", want, s)
		}
	}
}

func TestSVGPreviewShellPartialSkipsSourceAttrs(t *testing.T) {
	big := []byte(`<svg xmlns="http://www.w3.org/2000/svg">` + strings.Repeat("x", previewInjectMaxBytes+1) + `</svg>`)
	out, partial := SVGPreviewShell(big, PreviewIdentity{Rel: "big.svg", ArtifactID: "art_1", Version: 1})
	if !partial {
		t.Fatal("超过 2MB 的 SVG 必须是 partial")
	}
	if bytes.Contains(out, []byte(`data-src="big.svg`)) {
		t.Fatal("partial 壳不该注入 data-src（与 HTML partial 同义）")
	}
	if !bytes.Contains(out, []byte(`/__inspector.js`)) {
		t.Fatal("partial 壳仍要注入 Inspector（只是没有源码行号）")
	}
}
