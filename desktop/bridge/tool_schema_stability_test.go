package main

// 工具 schema 的**前缀缓存不变量**回归。
//
// tools 是 provider 缓存前缀的第一段；schema 字节只要随会话状态变化，工具表之后的
// system 与全部对话都无法命中。历史上 bash / read_file / grep / glob / write_file /
// edit_file 的描述都拼了「当前工作目录」，于是模型每次 `cd` 都让下一轮请求的
// cache_read 从 ~140k 掉到 9.8k（整段历史按全价重读）。cwd 现在只走工具结果的
// cd 回执；本测试钉住「cd 前后 ToolParams 逐字节相同」。

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/workdir"
)

func TestToolSchemasStableAcrossCwdChange(t *testing.T) {
	m, _ := testManager(t)
	ws := t.TempDir()
	bs, err := m.create(ws, "schema-stable", "")
	if err != nil {
		t.Fatalf("create 会话失败: %v", err)
	}
	sub := filepath.Join(ws, "desktop", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := workdir.WithKey(context.Background(), workdir.MainKey)

	before, err := bs.eng.ToolParams(ctx)
	if err != nil {
		t.Fatalf("ToolParams(before): %v", err)
	}
	bs.wd.Set(workdir.MainKey, sub)
	after, err := bs.eng.ToolParams(ctx)
	if err != nil {
		t.Fatalf("ToolParams(after): %v", err)
	}

	b1, err := json.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := json.Marshal(after)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatalf("cd 后工具 schema 变了（前缀缓存会整段失效）：\nbefore=%s\nafter=%s", b1, b2)
	}
}
