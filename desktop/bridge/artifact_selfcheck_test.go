package main

import "testing"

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
