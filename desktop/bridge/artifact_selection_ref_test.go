package main

// artifact_selection_ref_test.go —— Design Mode D0 的引用渲染与收尾语义。
//
// 三条最容易"看起来对、实际错"的地方，各自钉一条：
//  1. `<source>` 的行窗口必须来自**该版本 blob** 且是 line±3；版本哈希对不上时要明确
//     回 version_mismatch，而不是拿别的版本的源码当 old_str（模型照着改必然匹配不到）；
//  2. `<dom>` 里不能残留 `data-src`（服务时注入的定位属性，磁盘源码里没有），
//     同时 `<selection>` 要带 data_src + `<source>` 两处的定位信息；
//  3. 空 replace（用户把 chip 全删了）只能删**未发送**的引用：已发送那批的 pin 要留到
//     AgentEnd 的 TakeSent，否则 pin 永远放不掉（§5.6）。
//     顺带验 consumed 回传的是**前端自己的** key（Go 的 DedupKey 前端拼不出来）。

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

func TestSourceWindowForLineWindowAndVersionMismatch(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	lines := make([]string, 0, 12)
	for i := 1; i <= 12; i++ {
		lines = append(lines, fmt.Sprintf("<p>line %d</p>", i))
	}
	writeArtifactFile(t, ws, "artifacts/landing/index.html", strings.Join(lines, "\n"))
	id, ver, vid := publishLanding(t, m, buf, ws)

	ref := artifacts.SelectionRef{
		WSKey:     workspaceKey(ws),
		Artifact:  artifacts.ArtifactID(id),
		Version:   ver,
		VersionID: vid,
		Payload:   json.RawMessage(`{"page":"artifacts/landing/index.html","data_src":"artifacts/landing/index.html:5:1"}`),
	}
	src := m.sourceWindowFor(ref)
	if src.Error != "" {
		t.Fatalf("取了源码窗口却报错: %q", src.Error)
	}
	// line=5 → 2..8；窗口外的行不能混进来（模型会把它们当成"同一个文件的上下文"）。
	for _, want := range []string{"2: <p>line 2</p>", "5: <p>line 5</p>", "8: <p>line 8</p>"} {
		if !strings.Contains(src.Context, want) {
			t.Fatalf("源码窗口缺 %q：\n%s", want, src.Context)
		}
	}
	if strings.Contains(src.Context, "1: ") || strings.Contains(src.Context, "9: ") {
		t.Fatalf("源码窗口越界（应只有 line±3）：\n%s", src.Context)
	}
	if src.Path != "artifacts/landing/index.html" || src.Line != 5 {
		t.Fatalf("窗口定位字段不对: %+v", src)
	}

	// 版本哈希对不上 = 这条引用来自别的版本 → 明确报 version_mismatch，不给源码。
	ref.VersionID = "sha256:deadbeef"
	if bad := m.sourceWindowFor(ref); bad.Error != "version_mismatch" {
		t.Fatalf("版本不一致应回 version_mismatch，实际 %q", bad.Error)
	}
}

func TestRenderSelectionRefIncludesSourceAndStripsDataSrc(t *testing.T) {
	ref := artifacts.SelectionRef{
		Kind:      "element",
		Artifact:  "art_1",
		Version:   3,
		VersionID: "sha256:abc",
		Label:     "h1 #hero",
		Payload: json.RawMessage(`{
			"page": "artifacts/landing/index.html",
			"data_src": "artifacts/landing/index.html:5:1",
			"selector": "#hero",
			"outer_html": "<h1 id=\"hero\" data-src=\"artifacts/landing/index.html:5:1\">hello</h1>",
			"styles": {"font-size": "18px"},
			"viewport": {"w": 1280, "h": 800, "dpr": 2},
			"theme": "dark"
		}`),
	}
	src := &selectionSource{Path: "artifacts/landing/index.html", Line: 5, Col: 1, Context: "5: <h1 id=\"hero\" data-src=\"artifacts/landing/index.html:5:1\">hello</h1>\n"}
	out := renderSelectionRef(ref, src)

	for _, want := range []string{
		`data_src="artifacts/landing/index.html:5:1"`, // 属性上的定位（模型据此回写 old_str）
		`<source path=`,                              // 唯一可信的源码窗口
		`line="5"`, `col="1"`,
		`<styles>`, `"font-size":"18px"`,
		`viewport="1280x800"`, `theme="dark"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("引用块缺 %q：\n%s", want, out)
		}
	}
	// `<dom>` 里必须剥掉 data-src：磁盘源码没有它，模型照抄 old_str 一定匹配不到。
	open := strings.Index(out, "<dom ")
	closeTag := strings.Index(out, "</dom>")
	if open < 0 || closeTag < open {
		t.Fatalf("缺 <dom> 块：\n%s", out)
	}
	// 只检查标签**内容**：开标签上的 `injected_removed="data-src"` 是给模型的说明，
		// 允许出现；元素属性里出现才说明 StripInjectedAttrs 失效。
	body := out[strings.Index(out[open:], ">")+open+1 : closeTag]
	if strings.Contains(body, "data-src") {
		t.Fatalf("<dom> 里残留了 data-src（会让 old_str 匹配失败）：\n%s", body)
	}
}

func TestEmptyReplaceKeepsSentRefsAndEchoesFrontendKey(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "replace": true,
		"refs": []any{
			map[string]any{"artifactId": id, "version": ver, "versionId": vid, "kind": "element", "selector": "#a", "key": "front:element:index.html:#a"},
			map[string]any{"artifactId": id, "version": ver, "versionId": vid, "kind": "element", "selector": "#b", "key": "front:element:index.html:#b"},
		},
	}))
	pending := m.selections.Pending(sid)
	if len(pending) != 2 {
		t.Fatalf("应落表 2 条引用，实际 %d", len(pending))
	}
	// 只消费第一条（模拟它已经随消息进过上下文）。
	first := pending[0]
	var payload struct {
		Key string `json:"key"`
	}
	_ = json.Unmarshal(first.Payload, &payload)
	if payload.Key == "" {
		t.Fatal("前端 key 没进 payload（consumed 就失去精确匹配的依据）")
	}
	m.markSelectionSent(sid, "ask", []string{first.RefID})

	// consumed 事件必须回**前端**的 key：Go 的 DedupKey 是 `\x00` 分隔的，前端拼不出来。
	var consumed map[string]any
	for _, line := range readLines(buf) {
		if line["event_type"] == "artifact_selection_consumed" {
			consumed = line
		}
	}
	if consumed == nil {
		t.Fatal("没有发 artifact_selection_consumed 事件")
	}
	items, _ := consumed["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("consumed items = %d, want 1", len(items))
	}
	item, _ := items[0].(map[string]any)
	if item["key"] != payload.Key {
		t.Fatalf("consumed key = %v, want 前端 key %q", item["key"], payload.Key)
	}

	// 空 replace：用户把 chip 全删了。已发送的那条必须留下（pin 留到 AgentEnd）。
	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "replace": true, "refs": []any{},
	}))
	if data["cleared"] != true {
		t.Fatalf("空 replace 应回 cleared=true: %v", data)
	}
	left := m.selections.Refs(sid)
	if len(left) != 1 {
		t.Fatalf("空 replace 后应只剩已发送的 1 条，实际 %d", len(left))
	}
	if !left[0].Sent || left[0].RefID != first.RefID {
		t.Fatalf("保留下来的不是已发送那条: %+v", left[0])
	}
	// TakeSent 还能拿到它 → AgentEnd 的 pin 释放不会漏。
	if took := m.selections.TakeSent(sid); len(took) != 1 || took[0].RefID != first.RefID {
		t.Fatalf("TakeSent = %+v, want 已发送的那条（pin 释放依赖它）", took)
	}
}
