package artifacts

// svg.go —— SVG 入口的 HTML 壳（D1 §3.2 / §17.4）。
//
// 为什么需要壳：SVG 以 `image/svg+xml` 直接加载时是**独立文档**，Inspector 能装进去，
// 但浏览器的 SVG 文档没有 HTML 的 `<head>` 注入点，`data-src` 也无处安放；而设计模式
// 要的是"点 <path>/<text> → 引用到源码行"。壳做三件事：
//  1. 把 SVG **原样内联**进一个最小 HTML 文档（不重排、不转义，只追加 data-src）；
//  2. 在包装前先给 SVG 源里的每个开始标签加 `data-src`，行列仍按**原 SVG 文件**算；
//  3. 注入 Inspector 脚本与 `<base>`，让预览宿主/选区协议完全复用 HTML 那条链路。
//
// 三条纪律：
//   - 不 trim、不重排 SVG 源：任何换行变化都会让 data-src 行号整体漂移；
//   - partial（>2MB）只包壳、不加 data-src：与 HTML 的 partial 同义（可选中、无源码行号）；
//   - 壳里的 CSS 只负责"把 SVG 摆正"，不改 SVG 内部样式（不写全局选择器）。

import (
	"bytes"
	"fmt"

	"golang.org/x/net/html"
)

// InjectSourceAttrs 给 XML/SVG 源里的开始标签加 `data-src`（只加这一个属性）。
//
// 与 InjectPreviewWithIdentity 的 data-src 部分同一口径：偏移取 token 起始字节，
// 行列 1 基、列按字节；`<script>`/`<style>` 的正文是 TextToken，不会被注入。
// 它**不**插 head/Inspector —— SVG 壳自己负责包装。
func InjectSourceAttrs(src []byte, rel string) []byte {
	ix := newLineIndex(src)
	var buf bytes.Buffer
	buf.Grow(len(src) + 64)
	z := html.NewTokenizer(bytes.NewReader(src))
	consumed := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			buf.Write(src[consumed:])
			break
		}
		raw := z.Raw()
		start := consumed
		consumed += len(raw)
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			buf.Write(raw)
			continue
		}
		line, col := ix.lineCol(start)
		buf.Write(withAttr(raw, "data-src", fmt.Sprintf("%s:%d:%d", rel, line, col)))
	}
	return buf.Bytes()
}

// SVGPreviewShell 把一份 SVG 源包成可注入 Inspector 的 HTML 文档。
//
// partial=true 时只包壳、不写 data-src（与 HTML 的 partial 同义）。返回的 partial
// 与 InjectionPartial 同源，调用方据此写 `X-Artifact-Injected` 并降 Design 能力。
func SVGPreviewShell(src []byte, id PreviewIdentity) (out []byte, partial bool) {
	partial = InjectionPartial(src)
	body := src
	if !partial {
		body = InjectSourceAttrs(src, id.Rel)
	}
	var b bytes.Buffer
	b.Grow(len(body) + 512)
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8">`)
	b.WriteString(previewHeadSnippet(id))
	// 只摆位置：SVG 自己的 width/height/viewBox 仍是它的作者说了算。
	b.WriteString(`<style>html,body{margin:0;height:100%;background:#fff}body{display:flex;align-items:center;justify-content:center}svg{display:block;max-width:100%;max-height:100%}</style>`)
	b.WriteString(`</head><body>`)
	b.Write(body)
	b.WriteString(`</body></html>`)
	return b.Bytes(), partial
}
