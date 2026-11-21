package main

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

func artifactsID(s string) artifacts.ArtifactID { return artifacts.ArtifactID(s) }

// TestSelfCheckCollectsAndDedupes 自检采集：去重、截断、按版本隔离。
//
// 采集端的两个失败模式都很安静：①同一条报错每次 reload 都重报，抽屉里堆十条一样的；
// ②不按版本分开 —— 用户切到 v2（已修好）仍看到 v1 的错，以为没修。
func TestSelfCheckCollectsAndDedupes(t *testing.T) {
	m, _ := artifactTestManager(t)
	const (
		ws = "/mock/ws"
		id = "art_selfcheck"
	)
	msg := func(version int, text string) PreviewRuntimeError {
		return PreviewRuntimeError{
			ArtifactID: id, Version: version,
			Raw: []byte(`{"type":"runtime_error","payload":{"kind":"error","message":"` + text + `"}}`),
		}
	}
	m.rememberRuntimeError(ws, msg(1, "ReferenceError: a is not defined"))
	m.rememberRuntimeError(ws, msg(1, "ReferenceError: a is not defined")) // 重复
	m.rememberRuntimeError(ws, msg(1, "TypeError: b is null"))
	m.rememberRuntimeError(ws, msg(2, "TypeError: c is null"))

	v1 := m.runtimeErrorsOf(ws, id, 1)
	if len(v1) != 2 {
		t.Fatalf("v1 应去重后保留 2 条，实际 %d：%+v", len(v1), v1)
	}
	if v1[0].Message == v1[1].Message {
		t.Fatalf("去重失败：%+v", v1)
	}
	if v1[0].Kind != "error" || v1[0].At == 0 {
		t.Fatalf("条目字段不全：%+v", v1[0])
	}
	if got := m.runtimeErrorsOf(ws, id, 2); len(got) != 1 {
		t.Fatalf("版本必须隔离：v2 应只有 1 条，实际 %d", len(got))
	}
	// 空版本 / 没报错 → 空切片（不是 nil：前端直接 length）
	if got := m.runtimeErrorsOf(ws, id, 0); got == nil || len(got) != 0 {
		t.Fatalf("version=0 应返回空切片，实际 %#v", got)
	}
	if got := m.runtimeErrorsOf("/other", id, 1); len(got) != 0 {
		t.Fatalf("工作区必须隔离，实际 %d", len(got))
	}
	// 上限：超过 selfCheckMaxPerArtifact 时丢最旧的，保留最新的
	for i := 0; i < selfCheckMaxPerArtifact+5; i++ {
		m.rememberRuntimeError(ws, msg(3, "err-"+string(rune('a'+i))))
	}
	if n := len(m.runtimeErrorsOf(ws, id, 3)); n > selfCheckMaxPerArtifact {
		t.Fatalf("上限失效：%d 条", n)
	}
}

// TestSelfCheckFeedbackLoop 自检回灌（§15 第二半）：有报错才回灌、最多两轮、正文含事实。
func TestSelfCheckFeedbackLoop(t *testing.T) {
	m, buf := artifactTestManager(t)
	ws := artifactWorkspaceFixture(t)
	sid := newSessionID(t, m, buf, ws)
	_, _, _ = publishLanding(t, m, buf, ws)

	// publish 命令没带 session_id（publishLanding 的 payload 里没有）→ 不该登记回灌。
	if got := m.selfCheckFeedbackFor(sid); got != "" {
		t.Fatalf("没登记时不该回灌: %q", got)
	}

	// 带 session_id 发布一次 → 登记观察；没有报错 → 仍不回灌。
	pub := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_publish", map[string]any{
		"workspace": ws, "entry": "artifacts/landing/index.html", "session_id": sid,
	}))
	pubID, _ := pub["artifact_id"].(string)
	pubVer := intVal(pub, "version", 0)
	if pubID == "" || pubVer == 0 {
		t.Fatalf("publish 响应不完整: %v", pub)
	}
	if got := m.selfCheckFeedbackFor(sid); got != "" {
		t.Fatalf("没有运行时报错时不该回灌: %q", got)
	}

	// 采集一条报错 → 回灌一次；同一版本最多两轮。
	m.rememberRuntimeError(ws, PreviewRuntimeError{
		ArtifactID: artifactsID(pubID), Version: pubVer,
		Raw: []byte(`{"type":"runtime_error","payload":{"kind":"error","message":"ReferenceError: x is not defined"}}`),
	})
	first := m.selfCheckFeedbackFor(sid)
	if first == "" {
		t.Fatal("有报错时必须回灌")
	}
	if !strings.Contains(first, "ReferenceError") || !strings.Contains(first, pubID) {
		t.Fatalf("回灌正文要带事实（产物 id + 报错原文）：%q", first)
	}
	if !strings.Contains(first, "artifact_publish") {
		t.Fatalf("回灌正文要告诉模型怎么修（改源码后重新 publish）：%q", first)
	}
	second := m.selfCheckFeedbackFor(sid)
	if second == "" {
		t.Fatal("第二轮回灌仍应发生（§15：≤2 轮）")
	}
	if third := m.selfCheckFeedbackFor(sid); third != "" {
		t.Fatalf("超过 2 轮必须停手（否则会话在发布→报错→回灌里无限循环）：%q", third)
	}
	// 别的会话不受影响。
	if got := m.selfCheckFeedbackFor("other-session"); got != "" {
		t.Fatalf("别的会话不该拿到回灌: %q", got)
	}
}
