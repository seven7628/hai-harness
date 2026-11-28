package sandbox

// Shell 选择：bash 工具需要 bash 语义（进程替换/数组/[[ ]]），默认 sh 不变。

import (
	"context"
	"os/exec"
	"strings"
	"testing"
)

func TestShellBashSupportsProcessSubstitution(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash 不可用")
	}
	out, err := (NoSandbox{}).Run(context.Background(), ExecSpec{
		Command: `cat <(printf 'from-process-substitution')`,
		Shell:   "bash",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "from-process-substitution") {
		t.Fatalf("bash 进程替换没有生效，输出=%q", out)
	}
}

func TestShellUnknownFallsBackToSh(t *testing.T) {
	out, err := (NoSandbox{}).Run(context.Background(), ExecSpec{
		Command: `printf 'fallback-ok'`,
		Shell:   "definitely-not-a-real-shell-xyz",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(out, "fallback-ok") {
		t.Fatalf("回退 sh 失败，输出=%q", out)
	}
}
