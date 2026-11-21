package main

// preview_eval_test.go —— 求值通道的请求/应答（不碰 Electron：用 fake 渲染层回包）。
//
// 钉三件事：① 事件真的发出去且带 id/src_path/expr；② 回包按 id 交付给等待者；
// ③ 没人回包时**超时失败**（工具必须能退出，不能把 run 挂住）。

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestPreviewEvalRoundTrip(t *testing.T) {
	m, buf := artifactTestManager(t)

	done := make(chan error, 1)
	var got json.RawMessage
	go func() {
		v, err := m.evalInPreview(context.Background(), "artifact:art_1@v2", `1+1`)
		got = v
		done <- err
	}()

	// 等事件（fake 的"渲染层"从这里拿 id，再回命令）。
	var ev map[string]any
	deadline := time.Now().Add(2 * time.Second)
	for ev == nil && time.Now().Before(deadline) {
		for _, line := range readLines(buf) {
			if line["event_type"] == "preview_eval_request" {
				ev = line
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ev == nil {
		t.Fatal("没有发出 preview_eval_request 事件")
	}
	if ev["src_path"] != "artifact:art_1@v2" || ev["expr"] != "1+1" || ev["id"] == "" {
		t.Fatalf("事件字段不对: %v", ev)
	}

	// 回包（模拟渲染层把 executeJavaScript 的结果交回来）。
	resp := artifactCall(t, m, buf, "artifact_cmd_preview_eval_result", map[string]any{
		"id": ev["id"], "value": map[string]any{"found": true, "nid": "n_ab12cd"},
	})
	if data := artifactRespData(t, resp); data["delivered"] != true {
		t.Fatalf("回包没有被交付: %v", data)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("求值失败: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待者没有被唤醒")
	}
	if string(got) == "" || !strings.Contains(string(got), "n_ab12cd") {
		t.Fatalf("返回值不对: %s", got)
	}

	// 迟到的重复回包：不 panic、不误交付。
	data := artifactRespData(t, artifactCall(t, m, buf, "artifact_cmd_preview_eval_result", map[string]any{
		"id": ev["id"], "value": map[string]any{"x": 1},
	}))
	if data["delivered"] != false {
		t.Fatalf("重复回包不该再交付: %v", data)
	}
}

func TestPreviewEvalTimesOutWithoutResponder(t *testing.T) {
	m, _ := artifactTestManager(t)
	old := previewEvalTimeout
	previewEvalTimeout = 120 * time.Millisecond // 测试里缩短，别等 5s
	defer func() { previewEvalTimeout = old }()

	start := time.Now()
	_, err := m.evalInPreview(context.Background(), "", `1`)
	if err == nil {
		t.Fatal("没人回包时必须超时失败（否则工具会把 run 挂住）")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("超时太久: %v", time.Since(start))
	}
	// 超时后表里不留悬挂请求。
	m.previewEval.mu.Lock()
	n := len(m.previewEval.pending)
	m.previewEval.mu.Unlock()
	if n != 0 {
		t.Fatalf("超时后仍有 %d 个悬挂请求", n)
	}
}
