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

// TestFileToolsDescribeCurrentCwd 文件工具描述必须带当前 cwd（与 bash/run_python 同口径）。
// 回归：模型 cd 到 desktop/app 后，read_file 描述里仍只说“相对当前目录”，于是多拼
// 一层 desktop/app，产生 51 条路径重复失败。
func TestFileToolsDescribeCurrentCwd(t *testing.T) {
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
		if got := cd.DescribeFor(ctx); !strings.Contains(got, "Working directory: "+sub) {
			t.Errorf("%s 描述缺少当前 cwd:\n%s", name, got)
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
