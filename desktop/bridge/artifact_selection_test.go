package main

// artifact_selection_test.go —— 选区引用（V2 §5.4 / §9.3 / §12.2 M10+M11，W2-G4）。
//
// 四条必须钉住的语义：
//  1. `artifact_cmd_selection` 只写引用表（正文不在这里拼）；
//  2. 注入**恰好一次**：同一批 refs 连续两次 ask，第二次没有 <selection> 块；
//  3. AgentEnd 只清 sent，pending 必须活下来（清了就是「我明明选了却没生效」）；
//  4. 三条发送路径都要注入（ask / ask_batch / agent_send）—— 只覆盖第一条会让
//     发给子 agent 的选区静默丢失（§9.3 表格）。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/artifacts"
	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/subagent"
)

// selectionPayload 造一条 chip 上报的 payload（字段名与前端一致：驼峰）。
func selectionChip(selector, text string) map[string]any {
	return map[string]any{
		"artifactId": "art_3f9a2c1b",
		"version":    3,
		"versionId":  "sha256:9c1e2f",
		"kind":       "element",
		"selector":   selector,
		"text":       text,
		"label":      "Hero 标题",
	}
}

func TestArtifactSelectionCommandStoresRefs(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)

	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws,
		"sid":       sid,
		"refs":      []any{selectionChip("#hero", "Hello"), selectionChip("#nav", "Menu")},
	}))
	if got := intVal(data, "count", 0); got != 2 {
		t.Fatalf("count = %d, want 2（data=%v）", got, data)
	}
	if got := data["ok"]; got != true {
		t.Fatalf("data.ok = %v", got)
	}

	// 同一元素的新版本（去重键不含 version）→ 仍是 2 条，不新增。
	data = artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws,
		"sid":       sid,
		"refs":      []any{selectionChip("#hero", "Hello v4")},
	}))
	if got := intVal(data, "count", 0); got != 2 {
		t.Fatalf("同元素重报后 count = %d, want 2", got)
	}
	refs := m.selections.Refs(sid)
	if len(refs) != 2 || refs[0].Version != 3 {
		t.Fatalf("refs = %+v", refs)
	}

	// 缺 sid / 缺 refs / 一条都不合法 → BAD_REQUEST（不是静默空操作）。
	if resp := artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{"refs": []any{selectionChip("#a", "x")}}); artifactCode(resp) != codeArtifactBadRequest {
		t.Fatalf("缺 sid 应回 BAD_REQUEST: %v", resp)
	}
	if resp := artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{"sid": sid}); artifactCode(resp) != codeArtifactBadRequest {
		t.Fatalf("缺 refs 应回 BAD_REQUEST: %v", resp)
	}
	if resp := artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"sid": sid, "refs": []any{map[string]any{"kind": "element", "selector": "#x"}}, // 缺 artifactId
	}); artifactCode(resp) != codeArtifactBadRequest {
		t.Fatalf("全不合法应回 BAD_REQUEST: %v", resp)
	}
	// 会话隔离：另一个 sid 的引用不串。
	if n := len(m.selections.Pending("other-session")); n != 0 {
		t.Fatalf("引用表必须按会话隔离，other-session 有 %d 条", n)
	}
}

func TestArtifactSelectionCapsAtEightWithWarning(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)

	refs := make([]any, 0, 9)
	for i := 0; i < 9; i++ {
		chip := selectionChip("#n"+string(rune('a'+i)), "x")
		refs = append(refs, chip)
	}
	resp := artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "refs": refs,
	})
	data := artifactRespData(t, resp)
	if got := intVal(data, "count", 0); got != 8 {
		t.Fatalf("超过 8 条应替换最早的一条，count = %d, want 8", got)
	}
	warnings, _ := data["warnings"].([]any)
	if len(warnings) == 0 {
		t.Fatalf("超上限必须在 warnings 说明（不是静默丢弃）: %v", data)
	}
	joined := ""
	for _, w := range warnings {
		if s, ok := w.(string); ok {
			joined += s + " "
		}
	}
	if !strings.Contains(joined, "8") && !strings.Contains(joined, "上限") {
		t.Fatalf("warnings 应说清是 8 条上限: %v", warnings)
	}
	if m.selections.MaxPerSend() != 8 {
		t.Fatalf("MaxPerSend = %d", m.selections.MaxPerSend())
	}
}

func TestSelectionInjectExactlyOnce(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)

	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws,
		"sid":       sid,
		"refs":      []any{selectionChip("#hero", "Hello")},
	}))

	const instruction = "把标题改成更正式的措辞"
	first := injectAndMark(m, sid, instruction)
	if !strings.Contains(first, `<selection kind="element"`) {
		t.Fatalf("注入块缺 <selection>: %q", first)
	}
	if !strings.Contains(first, `version_id="sha256:9c1e2f"`) || !strings.Contains(first, `artifact="art_3f9a2c1b"`) {
		t.Fatalf("注入块缺 version_id/artifact 属性: %q", first)
	}
	if !strings.Contains(first, "Hello") {
		t.Fatalf("注入块缺 outer_html/text 正文: %q", first)
	}
	if !strings.Contains(first, "<user_instruction>\n"+instruction+"\n</user_instruction>") {
		t.Fatalf("用户指令必须单独包在 <user_instruction> 内（§9.1）: %q", first)
	}
	if n := strings.Count(first, "<selection "); n != 1 {
		t.Fatalf("<selection> 出现 %d 次，want 1", n)
	}
	if n := strings.Count(first, "<user_instruction>"); n != 1 {
		t.Fatalf("<user_instruction> 出现 %d 次，want 1", n)
	}
	if !strings.HasPrefix(first, "<selection ") {
		t.Fatalf("选区块必须在正文之前: %q", first)
	}

	// 第二次：同一批 refs 已标 sent → 原样返回（不重复注入）。
	second := injectAndMark(m, sid, instruction)
	if second != instruction {
		t.Fatalf("同一批 refs 第二次注入必须为空操作，得到 %q", second)
	}
	if len(m.selections.Pending(sid)) != 0 {
		t.Fatal("注入后 pending 必须清空（MarkSent）")
	}

	// 无 pending → 连包装都不加（零成本路径）。
	if got := injectAndMark(m, sid, "hi"); got != "hi" {
		t.Fatalf("无 pending 时应原样返回: %q", got)
	}
}

func TestSelectionMultipleRefsOrderedByCreatedAt(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)

	for i, sel := range []string{"#second", "#first"} {
		// 直接写 store：控制 created_at，验证拼接顺序（真实路径由命令写）。
		if _, err := m.selections.Add(sid, newSelectionRefForTest(sel, time.Now().Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatal(err)
		}
	}
	out := injectAndMark(m, sid, "hi")
	if strings.Index(out, "#second") > strings.Index(out, "#first") {
		t.Fatalf("多个引用应按 created_at 升序拼接: %q", out)
	}
}

func TestSelectionSurvivesAgentEndAndClearsOnDelete(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)
	if bs == nil {
		t.Fatal("session not found")
	}
	if bs.selections == nil {
		t.Fatal("bridgeSession 未接线选区表（m.create 里必须指向 manager 的同一份）")
	}

	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "refs": []any{selectionChip("#hero", "Hello")},
	}))
	if got := injectAndMark(m, sid, "改标题"); !strings.Contains(got, "<selection ") {
		t.Fatalf("首轮应注入: %q", got)
	}
	// 运行期间用户又选了一个、还没发送。
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "refs": []any{selectionChip("#new", "New")},
	}))

	// AgentEnd：只清已发送的，pending 必须留着。
	bs.emit(&events.AgentEnd{
		RunId: "r1", Content: "done", FinishReason: core.FinishReasonStop,
		Timestamp: time.Now(), EventType: events.AgentEndType,
	})
	pending := m.selections.Pending(sid)
	if len(pending) != 1 {
		t.Fatalf("AgentEnd 后 pending = %d, want 1（只清 sent，不清 pending）", len(pending))
	}
	if pending[0].Label != "Hero 标题" {
		t.Fatalf("留下的必须是最新那个未发送引用: %+v", pending[0])
	}
	// 下一轮仍能注入未被吞掉的那条。
	if got := injectAndMark(m, sid, "继续改"); !strings.Contains(got, "New") {
		t.Fatalf("AgentEnd 后 pending 应仍可注入: %q", got)
	}

	// 会话删除 → 无条件全清。
	m.selections.Add(sid, newSelectionRefForTest("#left", time.Now()))
	if len(m.selections.Pending(sid)) == 0 {
		t.Fatal("准备数据失败")
	}
	m.dispatch(cmd(99, "delete_session", map[string]any{"workspace": ws, "session_id": sid}))
	if got := len(m.selections.Refs(sid)); got != 0 {
		t.Fatalf("删除会话后引用表应清空，剩 %d 条", got)
	}
}

func TestSelectionInjectionOnAllSendPaths(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := t.TempDir()
	sid := newSessionID(t, m, buf, ws)
	bs := m.get(ws, sid)
	if bs == nil {
		t.Fatal("session not found")
	}
	submit := func(sel string) {
		t.Helper()
		artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
			"workspace": ws, "sid": sid, "refs": []any{selectionChip(sel, "body")},
		}))
		if len(m.selections.Pending(sid)) == 0 {
			t.Fatalf("提交后应有 pending（%s）", sel)
		}
	}
	// 注入即标记 sent —— 因此「pending 变空」就是「这条路径真的走了注入」的判据
	//（注入函数本身的正文形态由 TestSelectionInjectExactlyOnce 逐字断言）。
	consumed := func(path string) {
		t.Helper()
		if got := len(m.selections.Pending(sid)); got != 0 {
			t.Fatalf("%s 路径没有注入选区（pending 仍 %d 条）", path, got)
		}
	}

	// ① 普通 ask
	submit("#ask")
	m.dispatch(cmd(11, "ask", map[string]any{"workspace": ws, "session_id": sid, "text": "改标题"}))
	consumed("ask")

	// ② 批量/队列
	submit("#batch")
	m.dispatch(cmd(12, "ask_batch", map[string]any{
		"workspace": ws, "session_id": sid,
		"messages": []any{map[string]any{"content": []any{
			map[string]any{"type": "text", "content": "批量改标题"},
		}}},
	}))
	consumed("ask_batch")

	// ③ 发给子 agent（不覆盖这条 → 选区静默丢失）
	release := make(chan struct{})
	task, err := bs.s.Registry().Start(context.Background(), "review",
		func(_ context.Context, _ *subagent.Task) (string, core.Usage, error) {
			<-release
			return "done", core.Usage{}, nil
		})
	if err != nil {
		t.Fatal(err)
	}
	submit("#subagent")
	m.dispatch(cmd(13, "agent_send", map[string]any{
		"workspace": ws, "session_id": sid, "task_id": task.ID, "text": "把这个也改掉",
	}))
	consumed("agent_send")
	close(release)
	if _, err := bs.s.Registry().Wait(task.ID); err != nil {
		t.Fatalf("等任务结束: %v", err)
	}
}

// newSelectionRefForTest 造一条可控 created_at 的引用（只给顺序/清理类用例用）。
// injectAndMark 模拟**生产调用点**的两步（注入 → 入队成功后 MarkSent）。
//
// 为什么测试不能只调 injectSelection：本轮 review 之前 injectSelection 自己 mark，
// 于是"入队失败也标已发送"这个 bug 无处暴露。拆开之后，生产路径的语义是
// "注入 → 发送成功 → 标记"，测试必须照抄这条序，否则测的还是错的形状。
func injectAndMark(m *manager, sid, text string) string {
	out, ids := m.injectSelection(sid, text)
	m.selections.MarkSent(sid, ids)
	return out
}

func newSelectionRefForTest(selector string, at time.Time) artifacts.SelectionRef {
	payload, _ := json.Marshal(map[string]any{"selector": selector, "text": "x"})
	return artifacts.SelectionRef{
		Artifact:  "art_3f9a2c1b",
		Version:   1,
		VersionID: "sha256:v1",
		Kind:      "element",
		Payload:   payload,
		Label:     selector,
		CreatedAt: at,
	}
}

// TestArtifactSelectionReplaceIsFullState 前端 chip 列表是**全量真值**（S1）。
//
// 增量上报（只 Add）时，用户删掉的 chip 仍留在引用表里 → 下一条消息照样带着它注入，
// 模型于是改了一个"用户已经取消"的元素。replace=true 让"本次上报 = 现在是这些"。
func TestArtifactSelectionReplaceIsFullState(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	chip := func(sel string) map[string]any {
		return map[string]any{
			"artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "selector": sel, "label": sel,
		}
	}
	// 先报两条（增量）
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "refs": []any{chip("#a"), chip("#b")},
	}))
	if n := len(m.selections.Pending(sid)); n != 2 {
		t.Fatalf("前置：pending = %d, want 2", n)
	}
	// 用户删掉 #a → 全量重报只剩 #b
	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "replace": true,
		"refs": []any{chip("#b")},
	}))
	if data["count"] != float64(1) {
		t.Fatalf("replace 后 count = %v, want 1", data["count"])
	}
	pending := m.selections.Pending(sid)
	if len(pending) != 1 {
		t.Fatalf("replace 后 pending = %d, want 1（#a 必须被删掉）", len(pending))
	}
	if !strings.Contains(pending[0].Label, "#b") {
		t.Fatalf("留下的必须是 #b: %+v", pending[0])
	}
	// 空 + replace = 清空（用户把 chip 全删了）
	artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid, "replace": true, "refs": []any{},
	})
	if n := len(m.selections.Pending(sid)); n != 0 {
		t.Fatalf("replace + 空 refs 应清空，剩 %d 条", n)
	}
}
