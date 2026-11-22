package main

// artifact_selection_e2e_test.go —— 选区链路的 Go 侧端到端（预览宿主 → 事件 → 引用表 → 注入）。
//
// 覆盖的是"跨进程边界"的三段，单测各自的入口都测不到连起来的样子：
//  1. **页面 → 宿主**：POST 到已验签的文档路径（携带视图 Cookie），宿主把消息交给 sink；
//  2. **宿主 → 渲染层**：manager 把它写成一条 `artifact_selection` 事件（前端 chip 的数据源）；
//  3. **引用表 → 正文**：`artifact_cmd_selection` 落表后，`injectSelection` 产出
//     `<selection …>` 块（模型最终看到的东西）。
//
// 浏览器侧的"真的用鼠标选中元素"不在 Go 测试里（那是 e2e 探针的事）；这里钉的是
// 协议与接线，任何一段静默丢失都会红。

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSelectionE2EFromPreviewToInjection(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	// 1) 取预览首跳（与前端同一条命令）。
	pv := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_preview", map[string]any{
		"workspace": ws, "id": id,
	}))
	rawURL, _ := pv["url"].(string)
	if rawURL == "" {
		t.Fatalf("preview 没回 url: %v", pv)
	}
	if _, err := url.Parse(rawURL); err != nil {
		t.Fatalf("url 非法: %v", err)
	}

	// 2) 用带 Cookie jar 的 client 打开文档（首跳会下发视图 Cookie），再用**同一 jar**
	//    向同一路径 POST 选区 —— 与页面里的 fetch 行为逐字一致。
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 5 * time.Second, Jar: jar}
	doc, err := client.Get(rawURL)
	if err != nil {
		t.Fatalf("GET 预览: %v", err)
	}
	body, _ := io.ReadAll(doc.Body)
	doc.Body.Close()
	if doc.StatusCode != http.StatusOK || !strings.Contains(string(body), "__inspector.js") {
		t.Fatalf("预览文档异常: %d（注入缺失？）", doc.StatusCode)
	}

	msg := `{"v":1,"type":"selection_changed","seq":1,"payload":{"artifactId":"` + id + `","version":` +
		"1" + `,"kind":"element","refs":[{"kind":"element","selector":"#hero","tag":"h1","text":"标题"}]}}`
	req, err := http.NewRequest(http.MethodPost, strings.SplitN(rawURL, "?", 2)[0], strings.NewReader(msg))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(previewSelectionHeader, "1")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST 选区: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("选区上报 = %d, want 204", resp.StatusCode)
	}

	// 3) 渲染层应收到一条 artifact_selection 事件（前端 chip 的唯一来源）。
	var ev map[string]any
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, line := range readLines(buf) {
			if line["event_type"] == "artifact_selection" {
				ev = line
			}
		}
		if ev != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if ev == nil {
		t.Fatal("渲染层没有收到 artifact_selection 事件（宿主 → bridge 这一段断了）")
	}
	if ev["workspace"] != ws || ev["artifact"] != id || ev["version"] != float64(1) {
		t.Fatalf("事件字段不对: %v", ev)
	}
	if want := "artifact:" + id + "@v1"; ev["src_path"] != want {
		t.Fatalf("src_path = %v, want %s（Board FocusView 的 DOM 选区映射靠它）", ev["src_path"], want)
	}

	// 4) 前端提交 chip（replace）→ 引用表 → 注入正文。
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "replace": true,
		"refs": []any{map[string]any{
			"artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "selector": "#hero", "text": "标题", "label": "Hero",
		}},
	}))
	text, ids := m.injectSelection(sid, "把标题改大一点")
	if len(ids) != 1 {
		t.Fatalf("注入应消费 1 条引用，得到 %d", len(ids))
	}
	// §9.1 的正文是元素内容（有 outer_html 就用它，否则退 text）；selector 不在正文里 ——
	// 模型靠标签 + 内容定位，不靠 CSS 选择器（页面结构可能被模型改过）。
	for _, want := range []string{"<selection ", `kind="element"`, `artifact="` + id + `"`, "标题"} {
		if !strings.Contains(text, want) {
			t.Fatalf("注入正文缺少 %q：\n%s", want, text)
		}
	}
	if strings.Index(text, "<selection ") > strings.Index(text, "<user_instruction>") {
		t.Fatal("选区块必须在用户正文之前（§9.3）")
	}
}

// TestSelectionInjectionCarriesSource 钉住 D0 的判据：模型拿到的正文必须同时有
// data_src / page / version_id / <source>，而 <dom> 里不能有服务时注入的 data-src。
//
// 为什么单独一条：B 流的 sourceWindowFor 读的是**版本 blob**（不是磁盘），
// renderSelectionRef 又要剥掉注入属性；两件事任一断掉，模型都会照抄一个源码里
// 不存在的属性做 old_str，最后只会得到 OLD_STR_NOT_FOUND。
func TestSelectionInjectionCarriesSource(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "replace": true,
		"refs": []any{map[string]any{
			"ref_id": "ref_e2e_source", "artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "page": "artifacts/landing/index.html",
			"selector": "#hero", "label": "Hero",
			"dataSrc":   "artifacts/landing/index.html:1:1",
			"outerHtml": `<h1 id="hero" data-src="artifacts/landing/index.html:1:1">标题</h1>`,
			"styles":    map[string]any{"font-size": "32px", "color": "rgb(0, 0, 0)"},
			"text":      "标题",
		}},
	}))

	text, ids := m.injectSelection(sid, "把标题改大一点")
	if len(ids) != 1 || ids[0] != "ref_e2e_source" {
		t.Fatalf("注入应消费前端传的 ref_id，得到 %v", ids)
	}
	for _, want := range []string{
		`<selection `,
		`version_id="` + vid + `"`,
		`data_src="artifacts/landing/index.html:1:1"`,
		`page="artifacts/landing/index.html"`,
		`<source path="artifacts/landing/index.html" line="1"`,
		`<styles>`,
		`<dom injected_removed="data-src">`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("注入正文缺少 %q：\n%s", want, text)
		}
	}
	start := strings.Index(text, "<dom")
	end := strings.Index(text, "</dom>")
	if start < 0 || end < start {
		t.Fatalf("没有 <dom> 段：\n%s", text)
	}
	if strings.Contains(text[start:end], "data-src=") {
		t.Fatalf("<dom> 里仍带注入的 data-src（模型会照抄）：\n%s", text[start:end])
	}
}
