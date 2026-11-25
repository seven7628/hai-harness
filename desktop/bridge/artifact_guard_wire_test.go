package main

// 写守卫的**接线**测试（Artifacts V2 §8.2 / M16）。
//
// 为什么单测 artifacts/guard_test.go 不够：那里测的是纯函数（给定 scope 能不能拒），
// 而本次 review 发现的最严重的隐式状态问题是"守卫有实现、生产里没有任何 activator"
// —— Check 恒放行，整套机制等于不存在。所以这里钉的是**装配**：
//
//	① 选区提交（artifact_cmd_selection）→ 守卫激活，allowedPaths = 该版本 Files 全集；
//	② 引擎侧 SetWriteGuard 装上之后，越界写入真的被拒、选区内真的放行（真写盘）；
//	③ AgentEnd 收尾解除；会话删除也解除（sid 可复用，Guard 的 map 是常驻的）。
//
// 三条断言对应 §8.2 生命周期表的第 2/3 行与倒数第二行；缺任一条，链路上就有一段
// 是"看起来有、实际不生效"。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/tools/builtin"
	"github.com/seven7628/hai-harness/workdir"
)

// publishLanding 在工作区里发布一个 2 文件的产物，返回 (id, version, versionID)。
func publishLanding(t *testing.T, m *manager, buf *syncBuf, ws string) (string, int, string) {
	t.Helper()
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "landing/index.html",
	}))
	id, _ := pub["artifact_id"].(string)
	ver := intVal(pub, "version", 0)
	vid, _ := pub["version_id"].(string)
	if id == "" || ver == 0 || vid == "" {
		t.Fatalf("publish 响应不完整: %v", pub)
	}
	return id, ver, vid
}

// TestSelectionSubmitActivatesWriteGuard 选区提交 = 守卫的唯一 activator。
func TestSelectionSubmitActivatesWriteGuard(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	if m.writeGuard().Active(sid) {
		t.Fatal("新会话的守卫必须是未激活（§8.2 生命周期表第 1 行）")
	}

	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid,
		"refs": []any{map[string]any{
			"artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "selector": "#hero", "label": "Hero",
		}},
	}))
	if data["guard"] != true {
		t.Fatalf("选区提交后守卫应已激活（data=%v）", data)
	}
	g := m.writeGuard()
	if !g.Active(sid) {
		t.Fatal("守卫未激活：生产链路上 Check 会恒放行（这正是本次要钉住的回归）")
	}

	// allowedPaths = 选中版本的 Files 全集（工作区根相对 posix）。
	allowed := g.AllowedPaths(sid)
	if len(allowed) < 2 {
		t.Fatalf("allowedPaths = %v，应是入口目录下的全部文件", allowed)
	}
	for _, p := range allowed {
		if filepath.IsAbs(p) {
			t.Fatalf("allowedPaths 必须是根相对路径，得到绝对路径 %q", p)
		}
	}

	// 选区内放行 / 选区外拒绝 / bash 整体拒绝（§8.2 规则 2/4）。
	if blocked, reason := g.Check(sid, "write_file", []byte(`{"path":"landing/index.html"}`)); blocked {
		t.Fatalf("选区内写入被误拒: %s", reason)
	}
	if blocked, _ := g.Check(sid, "write_file", []byte(`{"path":"src/app.ts"}`)); !blocked {
		t.Fatal("选区外写入必须被拒")
	}
	if blocked, reason := g.Check(sid, "bash", []byte(`{"command":"ls"}`)); !blocked || reason == "" {
		t.Fatalf("选区任务期间 bash 必须整体拒绝（reason 要给模型看），得到 blocked=%v reason=%q", blocked, reason)
	}
	// 会话隔离：另一个 sid 不受影响。
	if g.Active("other-session") {
		t.Fatal("守卫必须 per-sid：别的会话不该被激活")
	}
}

// TestEngineWriteGuardActuallyBlocks 引擎侧的闸：装上之后越界写入不落盘。
func TestEngineWriteGuardActuallyBlocks(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, root := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)
	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid,
		"refs": []any{map[string]any{
			"artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "selector": "#hero",
		}},
	}))

	eng := tools.NewToolEngine()
	for _, tool := range builtin.NewFileToolsWithWorkdir(workdir.New(ws)).Tools() {
		eng.RegisterTool(context.Background(), tool)
	}
	eng.SetWriteGuard(m.engineWriteGuard(sid))

	outside := filepath.Join(ws, "src", "app.ts")
	if r := eng.ExecuteOne(context.Background(),
		core.ToolCall{Id: "c1", Name: "write_file", Arguments: `{"path":"src/app.ts","content":"x"}`},
		tools.ExecuteOpts{}); !r.IsError {
		t.Fatalf("越界写入必须被闸拦下，得到 %+v", r)
	}
	if _, err := os.Stat(outside); err == nil {
		t.Fatal("被拒的调用不得落盘（闸在真正执行之前）")
	}

	// 守卫的 root 是全局产物根（allowedPaths = version.Files，全局相对）：文件工具
	// 用绝对路径写源码，归一化后必须命中同一条 entry。
	inside := `{"path":` + jsonString(filepath.Join(root, "landing", "index.html")) + `,"content":"<html>v2</html>"}`
	if r := eng.ExecuteOne(context.Background(),
		core.ToolCall{Id: "c2", Name: "write_file", Arguments: inside},
		tools.ExecuteOpts{}); r.IsError {
		t.Fatalf("选区内写入应放行，得到 %+v", r)
	}
	if b, err := os.ReadFile(filepath.Join(root, "landing", "index.html")); err != nil || string(b) != "<html>v2</html>" {
		t.Fatalf("选区内写入应真的落盘（err=%v body=%q）", err, string(b))
	}
}

// TestAgentEndAndDeleteSessionReleaseGuard 收尾两条路径都要解除守卫。
func TestAgentEndAndDeleteSessionReleaseGuard(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	activate := func() {
		t.Helper()
		artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
			"workspace": ws, "sid": sid,
			"refs": []any{map[string]any{
				"artifactId": id, "version": ver, "versionId": vid,
				"kind": "element", "selector": "#hero",
			}},
		}))
		if !m.writeGuard().Active(sid) {
			t.Fatal("前置失败：守卫未激活")
		}
	}

	// ① 根 run 的 AgentEnd → 解除（allowedPaths 保留以便审计）。
	activate()
	bs := m.get(ws, sid)
	if bs == nil {
		t.Fatal("会话不存在")
	}
	bs.emit(&events.AgentEnd{Timestamp: time.Now()})
	if m.writeGuard().Active(sid) {
		t.Fatal("AgentEnd 之后守卫必须解除")
	}

	// ② 子 agent 的 AgentEnd 不解除（否则主会话选区任务中途被放开写）。
	activate()
	bs.emit(&events.AgentEnd{Timestamp: time.Now(), ParentRunId: "run-parent", Depth: 1})
	if !m.writeGuard().Active(sid) {
		t.Fatal("子 run 的 AgentEnd 不得解除主会话的守卫")
	}

	// ③ 会话删除 → 解除（sid 可复用，Guard 的 map 常驻）。
	m.dispatch(cmd(0, "delete_session", map[string]any{"workspace": ws, "session_id": sid}))
	if m.writeGuard().Active(sid) {
		t.Fatal("会话删除后守卫必须解除（否则同 sid 重开会带着旧写范围）")
	}
}

// TestArtifactSelectionRefsProjectsPending 选区引用 → artifact_refs_get 的字段投影。
//
// 本次 review 发现 Refs 曾恒为 nil（工具永远返回空列表）：模型看不到用户刚选的元素，
// "选中 → 引用 → 编辑"断在最后一跳。这条钉住投影本身；全局注入点在 serve()
// （artifactRefsProvider = m.artifactSelectionRefs，理由同 artifactStoreProvider）。
func TestArtifactSelectionRefsProjectsPending(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	if got := m.artifactSelectionRefs(sid); len(got) != 0 {
		t.Fatalf("没有选区时应返回空，得到 %+v", got)
	}

	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid,
		"refs": []any{map[string]any{
			"artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "selector": "#hero", "text": "Hello", "label": "Hero 标题",
		}},
	}))
	got := m.artifactSelectionRefs(sid)
	if len(got) != 1 {
		t.Fatalf("应有 1 条投影，得到 %+v", got)
	}
	r := got[0]
	if r.ArtifactID != id || r.Version != ver || r.VersionID != vid || r.Kind != "element" {
		t.Fatalf("身份字段没搬对: %+v", r)
	}
	if r.Selector != "#hero" || r.Text != "Hello" || r.Label != "Hero 标题" {
		t.Fatalf("payload 投影不对（selector/text/label）: %+v", r)
	}
	// 已注入（sent）的引用不再出现在 pending 里：投影必须跟着 Pending 走，
	// 否则模型会看到"已经发过一遍"的同一元素（§9.3 D7 的重复注入）。
	m.selections.MarkSent(sid, []string{got[0].RefID})
	if got := m.artifactSelectionRefs(sid); len(got) != 0 {
		t.Fatalf("sent 之后不该再投影，得到 %+v", got)
	}
}

// TestSelectionNotMarkedWhenSendFails 入队失败不得吞掉引用（P1，本轮 review 修正）。
//
// 语义：injectSelection 只**取块**，MarkSent 由调用方在入队成功后做。若 Ask 失败
// （会话已停 / 审批拒绝 / 子任务已结束），这些 refs 必须仍是 pending —— 否则 AgentEnd
// 的 ClearSent 会把它们清掉，用户看到 chip 消失、下一条消息不带选区，且无任何提示。
func TestSelectionNotMarkedWhenSendFails(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid,
		"refs": []any{map[string]any{
			"artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "selector": "#hero", "label": "Hero",
		}},
	}))

	// 只注入、不标记 = "Ask 失败"的那条路径。
	out, ids := m.injectSelection(sid, "改标题")
	if !strings.Contains(out, "<selection ") || len(ids) != 1 {
		t.Fatalf("应取出 1 条选区块: out=%q ids=%v", out, ids)
	}
	if len(m.selections.Pending(sid)) != 1 {
		t.Fatal("没标记之前 pending 必须保持 1 条")
	}

	// AgentEnd 的收尾只清 sent —— 没送出去的必须留着。
	bs := m.get(ws, sid)
	bs.emit(&events.AgentEnd{RunId: "r1", Timestamp: time.Now()})
	if len(m.selections.Pending(sid)) != 1 {
		t.Fatal("发送失败的那条引用不能在 AgentEnd 被清掉")
	}

	// 重发时还能带上（同一元素不会因为"失败过一次"就消失）。
	out2, ids2 := m.injectSelection(sid, "改标题")
	if !strings.Contains(out2, "<selection ") || len(ids2) != 1 {
		t.Fatalf("重发应再次带上选区: out=%q", out2)
	}
	m.selections.MarkSent(sid, ids2)
	if len(m.selections.Pending(sid)) != 0 {
		t.Fatal("MarkSent 之后 pending 应清空")
	}
}

// TestSelectionPinsAndReleasesVersion 选区引用的版本 pin（§5.6）：引用期间不被回收，
// run 收尾释放。
//
// 不 pin 的后果是**不可恢复**的：用户选中 v1，产物再发布 10 次 → prune 把 v1 删掉 →
// 详情抽屉/预览/导出全变 VERSION_GONE。Store 的 SetVersionReferenced 早就存在，
// 但全仓没有调用点 —— 这条测试钉的就是"接上了没有"。
func TestSelectionPinsAndReleasesVersion(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws, _ := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	id, ver, vid := publishLanding(t, m, buf, ws)

	st, err := m.artifactStore(ws)
	if err != nil || st == nil {
		t.Fatalf("取版本库失败: %v", err)
	}
	// 前置：v1 还没被 pin（新发布的版本不需要保护，它是最新一版）。
	if _, err := os.Stat(filepath.Join(st.Root(), string(id), "v1", "pinned")); err == nil {
		t.Fatal("前置失败：v1 不该已经有 pin 标记")
	}

	artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_selection", map[string]any{
		"workspace": ws, "sid": sid,
		"refs": []any{map[string]any{
			"artifactId": id, "version": ver, "versionId": vid,
			"kind": "element", "selector": "#hero", "label": "Hero",
		}},
	}))
	if _, err := os.Stat(filepath.Join(st.Root(), string(id), "v1", "pinned")); err != nil {
		t.Fatalf("选区提交后 v1 必须被 pin（否则第 11 次 publish 后引用失效）: %v", err)
	}

	// 真正发送过一次（MarkSent）→ AgentEnd 收尾释放 pin。
	out, ids := m.injectSelection(sid, "改标题")
	if !strings.Contains(out, "<selection ") || len(ids) != 1 {
		t.Fatalf("前置失败：应取到 1 条选区块（out=%q ids=%v）", out, ids)
	}
	m.selections.MarkSent(sid, ids)
	bs := m.get(ws, sid)
	bs.emit(&events.AgentEnd{RunId: "r1", Timestamp: time.Now()})
	if _, err := os.Stat(filepath.Join(st.Root(), string(id), "v1", "pinned")); !os.IsNotExist(err) {
		t.Fatalf("run 收尾后 pin 必须释放（否则保留策略失效、版本只增不减）: %v", err)
	}
	// 未发送的 chip 不影响 pin 的释放语义：它们仍 pending，下一轮发送时会重新 pin。
	if n := len(m.selections.Pending(sid)); n != 0 {
		t.Fatalf("已发送的引用收尾后应清空，剩 %d", n)
	}
}
