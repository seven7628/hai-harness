package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/workdir"
)

// TestFileToolsDescribeStaysStatic 文件工具描述必须**静态**且带 cwd 指引。
//
// 设计修正（2026-12）：描述里不再拼具体 cwd —— tools 是前缀缓存第一段，一次 cd
// 就会让整段 system+历史失效（实测 140k→9.8k）。具体目录由 bash 结果回执 /
// read_file 的 not-found 提示承载；描述只保留静态指引，字节不随 cwd 变。
func TestFileToolsDescribeStaysStatic(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "desktop", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	wd := workdir.New(root)
	wd.Set(workdir.MainKey, sub)
	f := NewFileToolsWithWorkdir(wd)
	ctx := context.Background()
	for _, tl := range f.Tools() {
		name := tl.Name()
		if name != "read_file" && name != "write_file" && name != "edit_file" && name != "glob" && name != "grep" {
			continue
		}
		cd, ok := tl.(tools.ContextDescriber)
		if !ok {
			t.Fatalf("%s 未实现 ContextDescriber", name)
		}
		got := cd.DescribeFor(ctx)
		if strings.Contains(got, "Working directory: ") {
			t.Errorf("%s 描述不得含动态 cwd（会打断前缀缓存）:\n%s", name, got)
		}
		if !strings.Contains(got, "Relative paths resolve against the session working directory") {
			t.Errorf("%s 描述缺少静态 cwd 指引:\n%s", name, got)
		}
	}
}

func TestDuplicateCwdPathHint(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "desktop", "app")
	target := filepath.Join(cwd, "src", "x.ts")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(cwd, "desktop", "app", "src", "x.ts")
	hint := duplicateCwdPathHint(bad, cwd)
	if !strings.Contains(hint, target) {
		t.Fatalf("重复前缀建议 = %q, want 包含 %q", hint, target)
	}
	if hint := duplicateCwdPathHint(filepath.Join(cwd, "src", "missing.ts"), cwd); hint != "" {
		t.Fatalf("普通缺失文件不该给重复前缀建议: %q", hint)
	}
}
func TestReadFileNotFoundMentionsCwd(t *testing.T) {
	root := t.TempDir()
	f := NewFileTools(root)
	var read tools.Tool
	for _, tl := range f.Tools() {
		if tl.Name() == "read_file" {
			read = tl
		}
	}
	if read == nil {
		t.Fatal("read_file 未注册")
	}
	_, err := read.Call(context.Background(), "", `{"path":"missing.txt"}`)
	if err == nil {
		t.Fatal("缺失文件应报错")
	}
	if !strings.Contains(err.Error(), "current directory: "+root) {
		t.Fatalf("错误应带当前 cwd %q: %v", root, err)
	}
}
