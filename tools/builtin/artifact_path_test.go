package builtin

// 产物路径契约（Artifacts V2 §1.4 / D5 / §20.1「路径契约」）：FileDiff.Path 一律是
// 「工作区根相对 + posix」，**不是模型给的原文**。
//
// 为什么这是 P0 的前置（不是洁癖）：采集器、ArtifactID、allowedPaths、data-src
// 全部假定 relPath = 工作区根相对。改造前 Diff.Path 写 `a.Path` 原文，而相对路径的
// 锚点已经是**会话级 cwd**（模型 cd 过）⇒
//
//	cd sub   && write_file("a.txt")  → 落盘 <ws>/sub/a.txt，甲卡片显示 "a.txt"
//	cd other && write_file("a.txt")  → 落盘 <ws>/other/a.txt，乙卡片也显示 "a.txt"
//
// 两条 delta 键相同 ⇒ 采集器合并成 **1 个产物**，而根目录下没有 a.txt（publish /
// 预览 / 选区 data-src 全去找错文件）；反之 run_python 的 outputs 走工作区根相对，
// 同一文件于是出 **2 个产物**。
//
// 四条断言（对应 §20.1 的四条）：
//  ① cd 到 sub 后写 a.txt → Diff.Path == "sub/a.txt"；
//  ② 两个不同子目录各写同名 a.txt → 两条 Path **不同**（不再撞键合并）；
//  ③ run_python 声明 output 与 write_file 写**同一个文件** → 两条路径字符串相等；
//  ④ 工作区外写 → Path 仍是绝对路径，不做相对化。

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools"
	"github.com/seven7628/hai-harness/workdir"
)

// TestRelRootPathContract 纯函数契约：relRoot 的四个分支（无根 / 工作区内 / 工作区外 /
// 非绝对入参）。
//
// 单测这一层的原因：集成用例走的是 resolveWriteAt 的返回值，覆盖不到「root 为空」
// （SDK 独立使用时没有工作区）与「入参本来就不是绝对路径」这两条降级路径，而
// 它们正是"宁可原样返回也不要算出假相对路径"的最后一道保险。
func TestRelRootPathContract(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "ext.txt")
	escapeTarget := filepath.Clean(filepath.Join(root, "..", "escaped.txt"))

	cases := []struct {
		name string
		ft   *FileTools
		in   string
		want string
	}{
		{
			name: "工作区内 → 根相对 posix",
			ft:   NewFileTools(root),
			in:   filepath.Join(root, "sub", "deep", "a.txt"),
			want: "sub/deep/a.txt",
		},
		{
			name: "工作区外 → 原样绝对",
			ft:   NewFileTools(root),
			in:   outside,
			want: outside,
		},
		{
			name: "点点头逃逸 → 原样绝对（不写成 ../escaped.txt）",
			ft:   NewFileTools(root),
			in:   escapeTarget,
			want: escapeTarget,
		},
		{
			name: "入参非绝对 → 原样返回（契约要求已解析路径）",
			ft:   NewFileTools(root),
			in:   "sub/a.txt",
			want: "sub/a.txt",
		},
		{
			name: "root 为空（未绑定工作区）→ 原样返回",
			ft:   &FileTools{},
			in:   filepath.Join(root, "sub", "a.txt"),
			want: filepath.Join(root, "sub", "a.txt"),
		},
		{
			name: "root 非绝对 → 原样返回（Rank 算不出可信相对路径）",
			ft:   &FileTools{root: "relative/root"},
			in:   filepath.Join(root, "sub", "a.txt"),
			want: filepath.Join(root, "sub", "a.txt"),
		},
	}
	for _, c := range cases {
		if got := c.ft.relRoot(c.in); got != c.want {
			t.Fatalf("%s: relRoot(%q) = %q, want %q", c.name, c.in, got, c.want)
		}
	}
}

// TestDiffPathIsRootRelativeAfterSessionCd ①：会话级 cwd 切到 sub 后写相对路径，
// Diff.Path 必须是 "sub/a.txt"，而不是模型原文 "a.txt"。
func TestDiffPathIsRootRelativeAfterSessionCd(t *testing.T) {
	root := t.TempDir()
	sub := mkdirUnder(t, root, "sub")
	wd := workdir.New(root)
	ft := NewFileToolsWithWorkdir(wd)
	wd.Set(workdir.MainKey, sub)

	d := callWriteFile(t, ft, context.Background(), "a.txt", "x\n", false)
	if d.Path != "sub/a.txt" {
		t.Fatalf("cd sub 后 Diff.Path = %q，want %q（原文 a.Path 泄漏 = 卡片显示假路径）", d.Path, "sub/a.txt")
	}
	// 与磁盘事实对齐：相对化对了但写错地方同样是缺陷。
	if _, err := os.Stat(filepath.Join(sub, "a.txt")); err != nil {
		t.Fatalf("文件应落在 <ws>/sub/a.txt: %v", err)
	}

	// append 分支有两处 FileDiff 构造（新建 / 追加到既有文件），两条都得同一口径。
	fresh := callWriteFile(t, ft, context.Background(), "b.txt", "one\n", true)
	if fresh.Path != "sub/b.txt" {
		t.Fatalf("append 新建的 Diff.Path = %q，want %q", fresh.Path, "sub/b.txt")
	}
	grown := callWriteFile(t, ft, context.Background(), "b.txt", "two\n", true)
	if grown.Path != "sub/b.txt" {
		t.Fatalf("append 追加的 Diff.Path = %q，want %q", grown.Path, "sub/b.txt")
	}
}

// TestDiffPathDistinguishesSameNameInTwoDirs ②：两个子目录各写同名 a.txt ⇒ 两条 Path
// 必须不同。改造前两条都是 "a.txt" ⇒ 采集器按键合并 ⇒ 用户看到 1 个产物。
func TestDiffPathDistinguishesSameNameInTwoDirs(t *testing.T) {
	root := t.TempDir()
	sub := mkdirUnder(t, root, "sub")
	other := mkdirUnder(t, root, "other")
	wd := workdir.New(root)
	ft := NewFileToolsWithWorkdir(wd)

	wd.Set(workdir.MainKey, sub)
	first := callWriteFile(t, ft, context.Background(), "a.txt", "one\n", false)
	wd.Set(workdir.MainKey, other)
	second := callWriteFile(t, ft, context.Background(), "a.txt", "two\n", false)

	if first.Path == second.Path {
		t.Fatalf("两个目录的同名文件给出了同一条 Path %q —— 采集器会把它们合并成 1 个产物", first.Path)
	}
	if first.Path != "sub/a.txt" || second.Path != "other/a.txt" {
		t.Fatalf("Path = %q / %q，want sub/a.txt / other/a.txt", first.Path, second.Path)
	}
	for _, p := range []string{filepath.Join(sub, "a.txt"), filepath.Join(other, "a.txt")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("两次写应各落一个文件：%v", err)
		}
	}
}

// TestRunPythonAndWriteFileAgreeOnPath ③：run_python 声明的 output 与 write_file 写
// **同一个文件** ⇒ 两条链路给出的路径字符串逐字相同（否则同一文件出 2 个产物）。
func TestRunPythonAndWriteFileAgreeOnPath(t *testing.T) {
	ws := t.TempDir()
	sub := mkdirUnder(t, ws, "sub")
	target := filepath.Join(sub, "a.txt")

	byWrite := callWriteFile(t, NewFileTools(ws), context.Background(), "sub/a.txt", "hi\n", false)

	// run_python 侧：假执行后端在 Run 时把文件写进磁盘（模拟脚本落盘副作用），
	// 工具执行后从磁盘读回算 Path —— 不依赖本机装没装 python3。
	sbx := &rpRecordingSandbox{out: "ok"}
	rpWriteOnRun(t, sbx, target, "hi\n")
	rp := NewRunPythonTool(ws, rpStubRuntime(t), sbx)
	sink := &tools.DiffSink{}
	rctx := tools.WithDiffSink(context.Background(), sink)
	if _, err := rp.Call(rctx, "run_python", `{"script":"print(1)","outputs":["sub/a.txt"]}`); err != nil {
		t.Fatalf("run_python 调用失败: %v", err)
	}
	byPython, ok := sink.Diff()
	if !ok || byPython == nil {
		t.Fatal("run_python 声明了存在的产物却没上报 diff")
	}

	if byWrite.Path != byPython.Path {
		t.Fatalf("同一文件两条链路路径不一致：write_file=%q run_python=%q（= 2 个产物）",
			byWrite.Path, byPython.Path)
	}
	if byWrite.Path != "sub/a.txt" {
		t.Fatalf("Path = %q，want %q", byWrite.Path, "sub/a.txt")
	}
}

// TestDiffPathKeepsAbsoluteOutsideWorkspace ④：工作区外的写保留**绝对路径**，不相对化
// （宿主据此标注「工作区外」；采集器侧不打 ArtifactID）。
func TestDiffPathKeepsAbsoluteOutsideWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "memory", "topic.md")

	d := callWriteFile(t, NewFileTools(root), context.Background(), outside, "x\n", false)

	want := filepath.ToSlash(outside)
	if d.Path != want {
		t.Fatalf("工作区外 Diff.Path = %q，want %q（绝对路径原样保留）", d.Path, want)
	}
	if !filepath.IsAbs(outside) || strings.HasPrefix(d.Path, "..") {
		t.Fatalf("工作区外不得给出相对形式：%q", d.Path)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("工作区外的绝对路径应真的写成: %v", err)
	}
}

// mkdirUnder 在 root 下造一个子目录并返回其绝对路径。
func mkdirUnder(t *testing.T, root, name string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatalf("造目录 %s 失败: %v", p, err)
	}
	return p
}

// callWriteFile 直调 write_file 并取回**本次调用**的 diff。
//
// 走 ctx 槽（tools.DiffSink）而不是工具实例字段：那才是 engine 的读取路径，也是
// 主 agent × 子 agent 并发时不会串味的那份（见 tools/diff_sink.go）。
func callWriteFile(t *testing.T, ft *FileTools, ctx context.Context, path, content string, appendMode bool) *core.FileDiff {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"path": path, "content": content, "append": appendMode})
	if err != nil {
		t.Fatal(err)
	}
	sink := &tools.DiffSink{}
	if _, err := writeToolOf(t, ft).Call(tools.WithDiffSink(ctx, sink), "write_file", string(raw)); err != nil {
		t.Fatalf("write_file(%q) 失败: %v", path, err)
	}
	d, ok := sink.Diff()
	if !ok || d == nil {
		t.Fatalf("write_file(%q) 没上报 diff", path)
	}
	return d
}
