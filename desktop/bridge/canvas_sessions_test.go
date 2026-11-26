// canvas_sessions_test.go —— 产物会话（画布会话）的归属与自愈。
//
// 三条被 bug 逼出来的断言：
//  1. 一个产物只对应一个会话：重复取 = 同一个 sid（不是每问一句新开一个会话）；
//  2. 绑定跟着产物走，且**跨进程重启**有效（磁盘上那张表才是真相，内存只是缓存）；
//  3. 会话被删 / 工作区没了 → 绑定自愈（下一次取会新建并如实回报 replaced）。
//
// 另一条同样重要：取/建**不许**动用户的 activeSessionId —— 画布 Ask 不能把用户从画布
// 带走。桥侧没有 activeSessionId 这个概念（那是前端状态），所以这里的判据是
// 「命令不返回激活语义 + 前端用 targeted send」，本文件只能钉住前半段（回执形状）。
package main

import (
	"encoding/json"
	"os"
	"testing"
)

// canvasReset 清掉全局绑定表（包级单例，测试之间必须隔离），并把 appDataDir 指到临时
// 目录 —— 绑定表落在 ~/.go-code 下，不隔离的话用例会去读写真实用户配置。
func canvasReset(t *testing.T) {
	t.Helper()
	prev := appDataDirOverride
	if prev == "" {
		appDataDirOverride = t.TempDir()
	}
	resetCanvasSessionsForTest()
	t.Cleanup(func() {
		resetCanvasSessionsForTest()
		appDataDirOverride = prev
	})
}

func TestCanvasSessionStoreRoundTrip(t *testing.T) {
	canvasReset(t)
	canvasSessions.bind("art_board", "s1", "/w", "画布 · 设计评审板")

	b, ok := canvasSessions.get("art_board")
	if !ok || b.SessionID != "s1" || b.Workspace != "/w" {
		t.Fatalf("绑定读回不一致: %+v ok=%v", b, ok)
	}
	if got := canvasSessions.artifactOf("s1"); got != "art_board" {
		t.Fatalf("反查失败: %q", got)
	}

	// 磁盘上是唯一真相：清掉内存缓存后仍要读得到（= 进程重启后仍然有效）。
	data, err := os.ReadFile(canvasSessionsFile())
	if err != nil {
		t.Fatalf("绑定表没有落盘: %v", err)
	}
	var f canvasSessionsFileData
	if json.Unmarshal(data, &f) != nil || f.Bindings["art_board"].SessionID != "s1" {
		t.Fatalf("落盘形状不对: %s", string(data))
	}
	canvasSessions.mu.Lock()
	canvasSessions.cache = nil
	canvasSessions.loaded = false
	canvasSessions.mu.Unlock()
	if b2, ok := canvasSessions.get("art_board"); !ok || b2.SessionID != "s1" || b2.Title != "画布 · 设计评审板" {
		t.Fatalf("重启后绑定丢失: %+v ok=%v", b2, ok)
	}
}

func TestCanvasSessionCommandCreatesOnceAndTitles(t *testing.T) {
	canvasReset(t)
	m, buf := testManager(t)
	ws := t.TempDir()

	first := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws, "artifact_id": "art_board", "title": "画布 · 首页改版",
	}))
	sid, _ := first["session_id"].(string)
	if sid == "" || first["created"] != true {
		t.Fatalf("首次取应新建会话: %v", first)
	}
	if first["replaced"] != false {
		t.Fatalf("没有旧绑定，不该报 replaced: %v", first)
	}
	if b, ok := canvasSessions.get("art_board"); !ok || b.SessionID != sid {
		t.Fatalf("绑定没写: %+v ok=%v", b, ok)
	}
	// 标题 = 画布名（手动标题优先于「首条输入截断」）。
	if got := sessionManualTitles.get(workspaceKey(ws), sid); got != "画布 · 首页改版" {
		t.Fatalf("会话标题不是画布名: %q", got)
	}
	// 左栏可见的前提：list 回执里这个会话必须带 canvas_artifact 标。
	if art := canvasSessions.artifactOf(sid); art != "art_board" {
		t.Fatalf("list 用的反查失败: %q", art)
	}
	list, _ := first["sessions"].([]any)
	if !hasCanvasMark(list, sid, "art_board") {
		t.Fatalf("会话列表里没有画布标: %v", list)
	}

	// 第二次取：同一个 sid，不许再建。
	second := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws, "artifact_id": "art_board", "title": "画布 · 首页改版",
	}))
	if second["session_id"] != sid || second["created"] != false {
		t.Fatalf("重复取应复用同一会话: %v", second)
	}

	// 板改名 → 会话名跟着改，身份不变。
	third := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws, "artifact_id": "art_board", "title": "画布 · 第二版",
	}))
	if third["session_id"] != sid || third["title"] != "画布 · 第二版" {
		t.Fatalf("改名不该换会话: %v", third)
	}
	if got := sessionManualTitles.get(workspaceKey(ws), sid); got != "画布 · 第二版" {
		t.Fatalf("手动标题没更新: %q", got)
	}

	// 不同的产物 = 不同的会话（一块板上引用多个产物时不能串）。
	other := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws, "artifact_id": "art_other", "title": "画布 · 另一个",
	}))
	if other["session_id"] == sid {
		t.Fatalf("两个产物共用了同一个会话: %v", other)
	}
}

func TestCanvasSessionSelfHealsDeadBinding(t *testing.T) {
	canvasReset(t)
	m, buf := testManager(t)
	ws := t.TempDir()

	// 绑一个不存在的会话（用户删了会话 / 目录被清 / 手改坏了文件）。
	canvasSessions.bind("art_board", "s_gone", ws, "画布 · 旧")

	r := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws, "artifact_id": "art_board", "title": "画布 · 旧",
	}))
	sid, _ := r["session_id"].(string)
	if sid == "" || sid == "s_gone" {
		t.Fatalf("死绑定没有自愈: %v", r)
	}
	if r["created"] != true || r["replaced"] != true {
		t.Fatalf("自愈必须如实回报 created+replaced: %v", r)
	}

	// 工作区目录被删（项目没了）同样自愈，且落到**调用方给的工作区**。
	ws2 := t.TempDir()
	canvasSessions.bind("art_board2", "s_x", "/nope/does-not-exist", "画布 · 无主")
	r2 := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws2, "artifact_id": "art_board2", "title": "画布 · 无主",
	}))
	if r2["workspace"] != ws2 {
		t.Fatalf("工作区失效时应落到调用方的工作区: %v", r2)
	}
}

func TestCanvasSessionRejectsEmptyArgs(t *testing.T) {
	canvasReset(t)
	m, buf := testManager(t)
	if r := artifactCall(t, m, buf, "canvas_session", map[string]any{"workspace": t.TempDir()}); r["ok"] == true {
		t.Fatal("缺 artifact_id 应失败（否则会凭空建一个空会话）")
	}
	if r := artifactCall(t, m, buf, "canvas_session", map[string]any{"artifact_id": "a"}); r["ok"] == true {
		t.Fatal("缺 workspace 应失败")
	}
	if _, ok := canvasSessions.get(""); ok {
		t.Fatal("空 artifactId 不许写进绑定表")
	}
}

func TestDeleteSessionUnbindsCanvas(t *testing.T) {
	canvasReset(t)
	m, buf := testManager(t)
	ws := t.TempDir()
	r := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws, "artifact_id": "art_board", "title": "画布",
	}))
	sid, _ := r["session_id"].(string)

	artifactCall(t, m, buf, "delete_session", map[string]any{"workspace": ws, "session_id": sid})
	if b, ok := canvasSessions.get("art_board"); ok {
		t.Fatalf("删会话后绑定应作废（否则画布永远指向一个死 id）: %+v", b)
	}

	// 删完再取 = 新会话。
	r2 := artifactRespData(t, artifactCall(t, m, buf, "canvas_session", map[string]any{
		"workspace": ws, "artifact_id": "art_board", "title": "画布",
	}))
	if r2["session_id"] == sid || r2["created"] != true {
		t.Fatalf("删后应重建: %v", r2)
	}
}

func hasCanvasMark(list []any, sid, artifactID string) bool {
	for _, raw := range list {
		it, _ := raw.(map[string]any)
		if it["id"] != sid {
			continue
		}
		v, _ := it["canvas_artifact"].(string)
		return v == artifactID
	}
	return false
}
