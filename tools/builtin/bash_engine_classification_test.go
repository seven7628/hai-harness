package builtin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools"
)

// TestBashClassificationThroughEngine 端到端钉住 bash 的结局分类：
//   - bash 的非零退出**不判 IsError**（退出码是命令结果，见 ExecSink.ExitAsResult）；
//   - Outcome 仍区分 ok / benign_nonzero / command_failed —— UI/遥测/模型输出用的就是它；
//   - 管道里 false 段失败（整体 0）也要记 command_failed + 说明（不能掩盖）。
//
// 为什么不能标 IsError：git merge 冲突、go build 失败、grep 无匹配都是**命令跑完的
// 结果**，工具调用本身是成功的；标成 IsError 会让模型换调用方式/重试，也会让 UI 把
// 正常调用画成错误（用户 2026-11 报障）。
func TestBashClassificationThroughEngine(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "file.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := NewBashTool(root, 0, nil, nil)
	e := tools.NewToolEngine()
	e.RegisterTool(context.Background(), tool)

	cases := []struct {
		name        string
		cmd         string
		want        bool
		wantOutcome string
	}{
		{"grep no match", `grep -n needle file.txt`, false, "benign_nonzero"},
		{"echo then grep no match", `echo "===" && grep -n needle file.txt`, false, "benign_nonzero"},
		{"grep piped to head", `grep -n needle file.txt | head -5`, false, "ok"},
		{"pipeline stage fails", `false | true`, false, "command_failed"},
		{"plain non-zero exit", `exit 3`, false, "command_failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := e.Sequence(bashCtx("run-classify", ""), []core.ToolCall{{
				Id: "c1", Name: "bash", Arguments: `{"command":` + quoteJSON(c.cmd) + `}`,
			}}, nil)
			if err != nil {
				t.Fatalf("Sequence: %v", err)
			}
			if len(res) != 1 {
				t.Fatalf("results = %d", len(res))
			}
			if res[0].IsError != c.want {
				t.Fatalf("%q IsError = %v, want %v (result=%q)", c.cmd, res[0].IsError, c.want, res[0].Result)
			}
			if res[0].Exec == nil {
				t.Fatalf("%q 缺少 ExecStatus", c.cmd)
			}
			if res[0].Exec.Outcome != c.wantOutcome {
				t.Fatalf("%q Outcome = %q, want %q", c.cmd, res[0].Exec.Outcome, c.wantOutcome)
			}
		})
	}
}

func quoteJSON(s string) string {
	b := make([]byte, 0, len(s)+2)
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\', '"':
			b = append(b, '\\', s[i])
		case '\n':
			b = append(b, '\\', 'n')
		default:
			b = append(b, s[i])
		}
	}
	b = append(b, '"')
	return string(b)
}

// TestBashPipelineNotices 多管道命令的**归因**质量（用户 2026-11：
// 「多管道应该捕获真实异常，而不是乱记」）。
//
// 三条契约：
//  1. 复合命令里最后一根管道的失败要**点名**（`false | tail` 的 false）；
//  2. 归因不清时（最后一根被同段数前置管道用 &&/|| 保护）**不猜程序名**；
//  3. 前一条语句里的管道失败抓不到（PIPESTATUS 只剩最后一条命令的）——
//     但绝不能把它记到别的管道头上。
func TestBashPipelineNotices(t *testing.T) {
	root := t.TempDir()
	tool := NewBashTool(root, 0, nil, nil)
	e := tools.NewToolEngine()
	e.RegisterTool(context.Background(), tool)

	cases := []struct {
		name    string
		cmd     string
		want    []string
		notWant []string
	}{
		{
			name: "last pipeline of a compound command is named",
			cmd:  `echo hi | cat; echo "===" && false 2>&1 | tail -1`,
			want: []string{"statement 2: pipeline stage 1 (false)"},
		},
		{
			name:    "ambiguous && chain does not guess a program",
			cmd:     `true | false && echo x | cat`,
			want:    []string{"stage name omitted", "stage exit codes 0 1"},
			notWant: []string{"(cat)"},
		},
		{
			// 逐语句采集（2026-11）：前一条语句的管道失败也要报 —— 这是本次的核心目标。
			name: "earlier statement pipeline is captured",
			cmd:  `false | true; echo done`,
			want: []string{"statement 1: pipeline stage 1 (false)", "done"},
		},
		{
			// 非管道语句（`false`）不产生「pipeline stage」说明 —— 那只是退出码，
			// 在输出/ExecStatus 里，不该伪装成管道失败。
			name:    "non-pipeline statements produce no pipeline notice",
			cmd:     `false; echo ok`,
			want:    []string{"ok"},
			notWant: []string{"pipeline stage", "stage name omitted"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := e.Sequence(bashCtx("run-pipeline", ""), []core.ToolCall{{
				Id: "c1", Name: "bash", Arguments: `{"command":` + quoteJSON(c.cmd) + `}`,
			}}, nil)
			if err != nil {
				t.Fatalf("Sequence: %v", err)
			}
			if len(res) != 1 {
				t.Fatalf("results = %d", len(res))
			}
			if res[0].IsError {
				t.Fatalf("bash 退出码是结果，不应判 IsError（cmd=%q）", c.cmd)
			}
			for _, w := range c.want {
				if !strings.Contains(res[0].Result, w) {
					t.Errorf("结果缺 %q:\n%s", w, res[0].Result)
				}
			}
			for _, nw := range c.notWant {
				if strings.Contains(res[0].Result, nw) {
					t.Errorf("结果不应含 %q:\n%s", nw, res[0].Result)
				}
			}
		})
	}
}

// TestBashPipelineNamesGitMergeInCompoundCommand 端到端复现用户 2026-11 的命令形状：
//
//	git status --short | head -3; echo "=== merge ===" && git merge ... 2>&1 | tail -8
//
// 说明必须点名 `git merge`（而不是笼统的 `git`），并声明只检查了最后一条管道。
func TestBashPipelineNamesGitMergeInCompoundCommand(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用")
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=a@b", "-c", "user.name=a", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	e := tools.NewToolEngine()
	e.RegisterTool(context.Background(), NewBashTool(dir, 0, nil, nil))
	command := `git status --short | head -3; echo "=== merge ===" && git merge --no-ff nope -m "merge demo" 2>&1 | tail -4`
	res, err := e.Sequence(bashCtx("run-merge", ""), []core.ToolCall{{
		Id: "c1", Name: "bash", Arguments: `{"command":` + quoteJSON(command) + `}`,
	}}, nil)
	if err != nil {
		t.Fatalf("Sequence: %v", err)
	}
	if len(res) != 1 {
		t.Fatalf("results = %d", len(res))
	}
	if res[0].IsError {
		t.Fatal("git merge 冲突是命令结果，不应判 IsError")
	}
	for _, want := range []string{"statement 2: pipeline stage 1 (git merge)"} {
		if !strings.Contains(res[0].Result, want) {
			t.Errorf("结果缺 %q:\n%s", want, res[0].Result)
		}
	}
	if strings.Contains(res[0].Result, "(git status)") {
		t.Errorf("不应把失败归到前一条语句的 git status:\n%s", res[0].Result)
	}
}

// TestBashPipelineOrChainAmbiguous `||` 链：最后一根没跑时也不能猜程序名。
func TestBashPipelineOrChainAmbiguous(t *testing.T) {
	e := tools.NewToolEngine()
	e.RegisterTool(context.Background(), NewBashTool(t.TempDir(), 0, nil, nil))
	// false | true 整体 0 ⇒ || 右侧不执行 ⇒ PIPESTATUS 来自左侧（含 1）。
	command := `false | true || echo x | cat`
	res, err := e.Sequence(bashCtx("run-or", ""), []core.ToolCall{{
		Id: "c1", Name: "bash", Arguments: `{"command":` + quoteJSON(command) + `}`,
	}}, nil)
	if err != nil {
		t.Fatalf("Sequence: %v", err)
	}
	got := res[0].Result
	if !strings.Contains(got, "stage name omitted") {
		t.Fatalf("|| 链归因不清时应省略程序名:\n%s", got)
	}
	if strings.Contains(got, "(cat)") {
		t.Fatalf("不应猜一个没跑的程序名:\n%s", got)
	}
}
