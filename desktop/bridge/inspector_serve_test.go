package main

// inspector_serve_test.go —— P4：页面侧 Inspector 的"编进去了 + 发得出去"。
//
// 这里**不**测 JS 行为（那要真浏览器），只守三条会被静默破坏的契约：
//  1. go:embed 真的把 assets 编进了二进制（删文件/改包名会立刻红）；
//  2. 内容里带着页面侧协议的关键标记（enable/disable、20 上限、拒绝原因、Shadow DOM）；
//  3. 路由 /__inspector.js 下发的字节与注入的 script src 对得上（同源 + nonce 一致）。

import (
	"net/http"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

func TestInspectorScriptEmbedded(t *testing.T) {
	js := artifacts.InspectorScript()
	if len(js) == 0 {
		t.Fatal("inspector.js 没被 embed 进来")
	}
	if len(js) < 4096 {
		t.Fatalf("inspector.js 只有 %d 字节，像是被截断/换成了占位", len(js))
	}
	src := string(js)
	// 契约标记：缺任何一个都说明实现被换掉了。
	for _, want := range []string{
		"'use strict'",
		"__HAI_ARTIFACT__",      // 身份来源（§10.3）
		"__HAI_BINDING__",       // 上报出口 ①（CDP binding）
		"postMessage",           // 上报出口 ②（父窗口）
		"inspector_enable",      // 引用模式默认关：只能被显式打开
		"inspector_disable",     // 关闭后页面必须恢复交互
		"selection_rejected",    // 超 20 个拒绝
		"'too_many'",            // 拒绝原因（前端按它提示"请缩小范围"）
		"attachShadow",          // 高亮走 Shadow DOM，不改页面样式
		"data-src",              // payload 必须带源码定位
		"MAX_ELEMENTS = 20",     // §14.9 的选择上限
		"DRAG_THRESHOLD = 4",    // §14.9 的位移阈值
		"MAX_OUTER_HTML = 2048", // 单引用 ≤2KB
		"MAX_TEXT = 300",        // 文本 ≤300 字
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("inspector.js 缺契约标记 %q", want)
		}
	}
	// 默认关：安装时不能自行 enable。
	if strings.Contains(src, "setEnabled(true);\n})();") {
		t.Fatal("Inspector 安装时把自己 enable 了（引用模式必须默认关）")
	}
}

func TestInspectorServedSameOrigin(t *testing.T) {
	h, id, _, _ := previewFixture(t)
	// ① 端点本身：同源、JS MIME 带 charset、no-store。
	u := "http://127.0.0.1:" + previewPort(t, h) + previewInspectorPath + "?nonce=abc"
	resp, body := previewGet(t, nil, u, nil)
	if resp.StatusCode != 200 {
		t.Fatalf("inspector 端点 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/javascript; charset=utf-8" {
		t.Fatalf("inspector Content-Type = %q", got)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("inspector 必须 no-store: %q", resp.Header.Get("Cache-Control"))
	}
	if !strings.Contains(body, "__HAI_ARTIFACT__") {
		t.Fatal("下发的脚本内容不对")
	}
	if body != string(artifacts.InspectorScript()) {
		t.Fatal("下发的字节与 embed 内容不一致")
	}

	// ② 注入的页面必须指向同一个端点（路径常量只有一处，改了一边就会红）。
	page, _, _, err := h.URL(id, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	htmResp, html := previewGet(t, nil, page, nil)
	if htmResp.StatusCode != 200 {
		t.Fatalf("预览页 %d", htmResp.StatusCode)
	}
	if !strings.Contains(html, `/__inspector.js?nonce=`) {
		t.Fatalf("页面没有引用 Inspector:\n%s", html)
	}
	// nonce 每次响应不同（§10.4 加固第 8 条），但必须非空且进了 query。
	if !strings.Contains(html, `src="/__inspector.js?nonce=`) {
		t.Fatalf("nonce 没进 query:\n%s", html)
	}
	// 跨源请求必须被拒（Inspector 也不例外，它同样暴露内部状态）。
	if resp, _ := previewGet(t, nil, u, func(r *http.Request) {
		r.Header.Set("Origin", "https://evil.example")
	}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("跨源取 inspector 应该 403，实际 %d", resp.StatusCode)
	}
}
