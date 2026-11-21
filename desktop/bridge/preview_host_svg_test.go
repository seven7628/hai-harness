package main

// preview_host_svg_test.go —— SVG 入口必须走 HTML 壳（D1 §3.2）。
//
// 判据不是"能打开"（直接 image/svg+xml 也能打开），而是：
//   - Content-Type 变成 text/html（否则浏览器进 SVG 文档，Inspector 的 DOM 覆盖层/
//     选区协议都不成立）；
//   - SVG 被内联，且 data-src 的行号按**原 SVG 文件**算（不是壳的行号）；
//   - Inspector 脚本与身份属性都在，`X-Artifact-Injected: full` 让能力矩阵给 full。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

const svgHostSource = `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="60">
  <rect x="0" y="0" width="120" height="60" fill="#eee"/>
  <text x="8" y="32">Hello SVG</text>
</svg>`

func TestPreviewHostSVGShell(t *testing.T) {
	ws := t.TempDir()
	rel := "artifacts/logo.svg"
	abs := filepath.Join(ws, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(svgHostSource), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := artifacts.Open(filepath.Join(ws, ".artifacts"))
	if err != nil {
		t.Fatalf("打开版本库: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	art, _, err := st.Publish(artifacts.PublishRequest{
		WSKey: ws, Entry: rel, Type: artifacts.TypeSVG, Title: "SVG",
		Files: map[string][]byte{rel: []byte(svgHostSource)},
	})
	if err != nil {
		t.Fatalf("发布: %v", err)
	}
	h, err := NewPreviewHost(st, ws)
	if err != nil {
		t.Fatalf("起预览宿主: %v", err)
	}
	t.Cleanup(func() { _ = h.Close() })

	open, err := h.Open(art.ID, 0, "", "")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	design := artifacts.DesignCapability(open.Artifact, open.Version, open.Partial)
	if design.Mode != artifacts.DesignFull || design.Reason != artifacts.ReasonSVGOK || !design.Editable {
		t.Fatalf("SVG 壳应给 full/SVG_OK，实际 %+v", design)
	}
	u := open.URL
	resp, body := previewGet(t, nil, u, nil)
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("SVG 入口 Content-Type = %q, want text/html（否则进不了 HTML 壳）", ct)
	}
	if got := resp.Header.Get("X-Artifact-Injected"); got != "full" {
		t.Fatalf("X-Artifact-Injected = %q, want full", got)
	}
	for _, want := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"`,
		`data-src="` + rel + `:2:3"`, // rect 在原 SVG 的第 2 行，不是壳里的行号
		`/__inspector.js?nonce=`,
		`data-artifact="` + string(art.ID) + `"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("SVG 壳响应缺少 %q：\n%s", want, body)
		}
	}
}
