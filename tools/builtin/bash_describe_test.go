package builtin

// bash 的**模型可见 cwd 载体**测试。
//
// 设计（2026-12 修正）：cwd **不再**进工具描述。tools 是前缀缓存的第一段，
// 描述每请求重建，任何 cd 都会让整段 system+历史缓存失效（实测 cache_read
// 140k → 9.8k）。cwd 由**工具结果**里的 "Working directory is now <dir>" 回执承载：
// 位置在尾部、只增加新 token，不改变历史前缀。
//
// 首轮起点由 system 的 Current Workspace 给出；压缩后仍可从后续 cd 回执得知。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/workdir"
)

// TestDescribeForIsStatic 工具描述不随 cwd 变化（缓存不变量）。
func TestDescribeForIsStatic(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wd := workdir.New(root)
	tool := NewBashTool(wd.Root(), 0, nil, nil)
	tool.wd = wd

	ctx := context.Background()
	before := tool.DescribeFor(ctx)
	wd.Set(workdir.MainKey, sub)
	after := tool.DescribeFor(ctx)
	if before != after {
		t.Fatalf("描述随 cwd 变化（会打断前缀缓存）：\nbefore=%s\nafter=%s", before, after)
	}
	if strings.Contains(after, "Working directory: ") {
		t.Fatalf("描述里不该出现动态 cwd：\n%s", after)
	}
}

// TestDescribeForPerCaller 不同分区拿到的描述必须**逐字相同**。
func TestDescribeForPerCaller(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wd := workdir.New(root)
	tool := NewBashTool(wd.Root(), 0, nil, nil)
	tool.wd = wd

	wd.Set(workdir.MainKey, root)
	wd.Set("task-1", sub)
	mainDesc := tool.DescribeFor(workdir.WithKey(context.Background(), workdir.MainKey))
	subDesc := tool.DescribeFor(workdir.WithKey(context.Background(), "task-1"))
	if mainDesc != subDesc {
		t.Fatalf("主/子 agent 描述不一致（分区 cwd 不得进 schema）：\nmain=%s\nsub=%s", mainDesc, subDesc)
	}
}

// TestBashResultCarriesCwdNotice cd 生效时，**工具结果**里回执新目录。
func TestBashResultCarriesCwdNotice(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wd := workdir.New(root)
	tool := NewBashTool(wd.Root(), 0, nil, nil)
	tool.wd = wd
	ctx := bashCtx("run-1", "")

	out, err := tool.Call(ctx, "", `{"command":"cd `+sub+` && echo hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Working directory is now "+sub) {
		t.Fatalf("结果里没有 cwd 回执：\n%s", out)
	}
	if got := wd.Current(workdir.MainKey); got != sub {
		t.Fatalf("cwd 没写回会话状态：%q, want %q", got, sub)
	}
}

// TestBashResultCarriesResetNotice 越界 ⇒ 回执重置（Claude Code 同款语义）。
func TestBashResultCarriesResetNotice(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	wd := workdir.New(root)
	tool := NewBashTool(wd.Root(), 0, nil, nil)
	tool.wd = wd
	ctx := bashCtx("run-1", "")

	out, err := tool.Call(ctx, "", `{"command":"cd `+outside+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Working directory was reset to "+root) {
		t.Fatalf("结果里没有重置回执：\n%s", out)
	}
	if got := wd.Current(workdir.MainKey); got != root {
		t.Fatalf("越界后 cwd 没回到根：%q, want %q", got, root)
	}
}
