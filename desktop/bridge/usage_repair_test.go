package main

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/session"
)

func TestUsageFromCoreNormalizesLegacyBadRow(t *testing.T) {
	bad := usageFromCore(core.Usage{Input: 1206, CacheRead: 434432, Output: 10})
	if bad.Input != 435638 {
		t.Fatalf("usageFromCore bad Input = %d, want 435638", bad.Input)
	}
	normal := usageFromCore(core.Usage{Input: 166201, CacheRead: 164608, Output: 10})
	if normal.Input != 166201 {
		t.Fatalf("usageFromCore normal Input = %d, want 166201", normal.Input)
	}
}

func TestRepairLegacyCheckpointUsageBodyOnly(t *testing.T) {
	cp := &Checkpoint{
		TurnsTotal: 2,
		Turns: []Turn{
			{Model: "m", Input: 1206, CacheRead: 434432, Output: 10, RequestID: "bad"},
			{Model: "m", Input: 166201, CacheRead: 164608, Output: 20, RequestID: "ok"},
		},
		Usage:         Usage{Input: 167407, Output: 30, CacheRead: 599040},
		LifetimeUsage: Usage{Input: 167407, Output: 30, CacheRead: 599040},
	}
	repairLegacyCheckpointUsage(cp, "")
	if !cp.UsageInputNormalized {
		t.Fatal("迁移后应置位 UsageInputNormalized")
	}
	// 坏行把缓存 434432 补回 Input；累计 Input 同步增量
	if cp.Usage.Input != 167407+434432 {
		t.Fatalf("Usage.Input = %d, want %d", cp.Usage.Input, 167407+434432)
	}
	if cp.Usage.CacheRead != 599040 {
		t.Fatalf("Usage.CacheRead 不应变: %d", cp.Usage.CacheRead)
	}
	if cp.LifetimeUsage.Input != 167407+434432 {
		t.Fatalf("LifetimeUsage.Input 同步修正失败: %d", cp.LifetimeUsage.Input)
	}
	if cp.Turns[0].Input != 435638 {
		t.Fatalf("body 坏轮 Input = %d, want 435638", cp.Turns[0].Input)
	}
	if cp.Turns[1].Input != 166201 {
		t.Fatalf("正常轮被改动: %d", cp.Turns[1].Input)
	}
	// 幂等：再调一次不再变
	before := cp.Usage
	repairLegacyCheckpointUsage(cp, "")
	if cp.Usage != before {
		t.Fatalf("重复迁移改变了 usage: %+v -> %+v", before, cp.Usage)
	}
}

// 截断会话（TurnsTotal > body 窗口）：坏行只在 <record>.turns 日志前缀里，也要修正；
// 日志可以领先 record 提交（尾部多出未入 record 的轮次），不能简单取尾部 total 条。
func TestRepairLegacyCheckpointUsageFromTurnLog(t *testing.T) {
	raw := []Turn{
		{Model: "m", Input: 166201, CacheRead: 164608, Output: 20, RequestID: "t0"}, // 只在日志里（normal）
		{Model: "m", Input: 1206, CacheRead: 434432, Output: 10, RequestID: "t1"},   // 坏行（日志 + body）
		{Model: "m", Input: 50000, CacheRead: 49000, Output: 5, RequestID: "t2"},    // 正常（日志 + body）
		{Model: "m", Input: 77777, CacheRead: 70000, Output: 7, RequestID: "t3"},    // 未提交的日志尾巴
	}
	rawJSON, err := json.Marshal(raw[:3])
	if err != nil {
		t.Fatal(err)
	}
	recordPath := filepath.Join(t.TempDir(), "s-1.record.json")
	if err := session.AppendTurnChunk(recordPath, rawJSON, 3); err != nil {
		t.Fatal(err)
	}
	// 额外追加一条未经 record 提交的日志尾巴（模拟日志先写、record 未落）
	tailJSON, _ := json.Marshal(raw[3:])
	if err := session.AppendTurnChunk(recordPath, tailJSON, 1); err != nil {
		t.Fatal(err)
	}

	committed := raw[:3]
	cp := &Checkpoint{
		TurnsTotal: 3,
		Turns:      append([]Turn(nil), committed[1:]...), // body 只留尾部窗口
		Usage: Usage{
			Input:     committed[0].Input + committed[1].Input + committed[2].Input,
			Output:    35,
			CacheRead: committed[0].CacheRead + committed[1].CacheRead + committed[2].CacheRead,
		},
		LifetimeUsage: Usage{
			Input:     committed[0].Input + committed[1].Input + committed[2].Input,
			Output:    35,
			CacheRead: committed[0].CacheRead + committed[1].CacheRead + committed[2].CacheRead,
		},
	}
	repairLegacyCheckpointUsage(cp, recordPath)
	wantInput := committed[0].Input + 435638 + committed[2].Input
	if cp.Usage.Input != wantInput {
		t.Fatalf("Usage.Input = %d, want %d", cp.Usage.Input, wantInput)
	}
	if cp.LifetimeUsage.Input != wantInput {
		t.Fatalf("LifetimeUsage.Input = %d, want %d", cp.LifetimeUsage.Input, wantInput)
	}
	if cp.Turns[0].Input != 435638 {
		t.Fatalf("body 坏轮 Input = %d, want 435638", cp.Turns[0].Input)
	}
	if cp.Turns[1].Input != 50000 {
		t.Fatalf("正常轮被改动: %d", cp.Turns[1].Input)
	}
}

// clear 代际：usage 与 lifetime 不同值（lifetime 含上一代），只修当前代 usage，不把增量
// 同步到 lifetime（否则 lifetime 多算）。
func TestRepairLegacyCheckpointUsageLeavesDifferentLifetime(t *testing.T) {
	cp := &Checkpoint{
		TurnsTotal: 1,
		Turns:      []Turn{{Model: "m", Input: 1206, CacheRead: 434432, Output: 10, RequestID: "bad"}},
		Usage:      Usage{Input: 1206, Output: 10, CacheRead: 434432},
		LifetimeUsage: Usage{
			Input: 1206 + 999999, Output: 10 + 5, CacheRead: 434432 + 100,
		},
	}
	repairLegacyCheckpointUsage(cp, "")
	if cp.Usage.Input != 435638 {
		t.Fatalf("Usage.Input = %d, want 435638", cp.Usage.Input)
	}
	if cp.LifetimeUsage.Input != 1206+999999 {
		t.Fatalf("lifetime 与 usage 不同值不应被同步改动: %d", cp.LifetimeUsage.Input)
	}
}
