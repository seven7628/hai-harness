package main

// 真实内置工具经 codemode 执行的冒烟回归。
//
// 为什么单列：codemode 的多数执行测试用 stub 工具（只验证传输/计费/超时），
// 这里走**生产装配出来的引擎**（testManager → 真 bash/grep/glob/read_file 注册表），
// 用真 node 跑一段脚本调三个只读文件工具，确认「目录里能查到」与「真能调到」不是两回事。
//
// 只选无审批、无副作用的三个工具：bash/write_file 需要审批，todo_* 的快照链路
// 已有自己的端到端用例（tools/builtin/codemode/todo_snapshot_e2e_test.go）。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func TestCodemodeOnlyExecutesRealFileTools(t *testing.T) {
	requireNodeForSurfaces(t)

	m, _ := testManager(t)
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".go-code")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// only + 空 outer：三个基础工具全部进脚本目录（最严格的那一档）。
	if err := os.WriteFile(filepath.Join(dir, "settings.json"),
		[]byte(`{"codemode":{"enabled":true,"mode":"only","outer_tools":[]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	ws := t.TempDir()
	bs, err := m.create(ws, "codemode-real-exec", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "a.txt"), []byte("hello needle\nsecond line\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	code := fmt.Sprintf(`const base = %q;
const r = await tools.read_file({path: base + "/a.txt"});
const g = await tools.grep({pattern: "needle", path: base});
const gl = await tools.glob({pattern: "*.txt", path: base});
return JSON.stringify({read: r.length > 0, grep: g.length > 0, glob: gl.length > 0});`, ws)
	args, _ := json.Marshal(map[string]string{"code": code})
	results, err := bs.eng.RunBatch(context.Background(),
		[]core.ToolCall{{Id: "cm-real", Name: "codemode", Arguments: string(args)}},
		func(context.Context, events.Event) {}, map[string]bool{"cm-real": true}, nil, 0)
	if err != nil {
		t.Fatalf("RunBatch: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	if results[0].IsError {
		t.Fatalf("codemode 执行失败：%s", results[0].Result)
	}
	got := make(map[string]bool, len(results[0].NestedCalls))
	for _, nc := range results[0].NestedCalls {
		got[nc.Name] = !nc.IsError
		t.Logf("nested %s error=%v result=%s", nc.Name, nc.IsError, nc.Result)
	}
	for _, want := range []string{"read_file", "grep", "glob"} {
		if !got[want] {
			t.Fatalf("脚本没有成功调到 %s：nested=%+v\n结果：%s", want, results[0].NestedCalls, results[0].Result)
		}
	}
}
