package builtin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/sandbox"
	"github.com/seven7628/hai-harness/tools"
)

func TestWrapPipelineForStatusAndParse(t *testing.T) {
	wrapped, ok := wrapPipelineForStatus("false | true")
	if !ok {
		t.Skip("bash 不可用")
	}
	if !strings.Contains(wrapped, pipelineStatusMarker) {
		t.Fatalf("wrapper 没带私标:\n%s", wrapped)
	}
	out := "hello\n\n" + pipelineStatusMarker + "0;1 0\n"
	clean, statuses, ok := parsePipelineStatus(out)
	if !ok {
		t.Fatal("parsePipelineStatus 失败")
	}
	if clean != "hello\n" {
		t.Fatalf("clean = %q, want %q", clean, "hello\n")
	}
	if len(statuses) != 2 || statuses[0] != 1 || statuses[1] != 0 {
		t.Fatalf("statuses = %v, want [1 0]", statuses)
	}
}

func TestHasTopLevelPipe(t *testing.T) {
	cases := map[string]bool{
		"a | b":                    true,
		"a || b":                   false,
		`echo "a | b"`:             false,
		"a && b | c":               true,
		"cat <<'EOF'\na | b\nEOF":  false,
		"grep x file | head -5":    true,
		"printf 'x' | cat | wc -l": true,
	}
	for cmd, want := range cases {
		if got := hasTopLevelPipe(cmd); got != want {
			t.Errorf("hasTopLevelPipe(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestBashPipelineStatusCaptured(t *testing.T) {
	tool := NewBashTool(t.TempDir(), 0, nil, nil)
	ctx := bashCtx("run-pipe", "")
	sink := &tools.ExecSink{}
	ctx = tools.WithExecSink(ctx, sink)
	out, err := tool.Call(ctx, "", `{"command":"false | true"}`)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if strings.Contains(out, pipelineStatusMarker) {
		t.Fatalf("私标泄漏进模型输出:\n%s", out)
	}
	_, code, _, _, ok := sink.Exit()
	if !ok || code != 0 {
		t.Fatalf("overall exit = %d ok=%v, want 0", code, ok)
	}
	ps := sink.Pipeline()
	if len(ps) != 2 || ps[0] != 1 || ps[1] != 0 {
		t.Fatalf("pipeline = %v, want [1 0]", ps)
	}
}

func TestBashProcessSubstitution(t *testing.T) {
	if !hasBash() {
		t.Skip("bash 不可用")
	}
	tool := NewBashTool(t.TempDir(), 0, nil, nil)
	out, err := tool.Call(bashCtx("run-ps", ""), "", `{"command":"cat <(printf ps-ok)"}`)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !strings.Contains(out, "ps-ok") {
		t.Fatalf("进程替换没有生效:\n%s", out)
	}
}

func hasBash() bool {
	return sandbox.ShellAvailable("bash")
}
func TestHighRiskHintIsReasonSpecific(t *testing.T) {
	if got := highRiskHint(`\bsudo\b`); !strings.Contains(got, "without sudo") {
		t.Fatalf("sudo 拦截应建议去掉 sudo: %q", got)
	}
	if got := highRiskHint("rm -rf target is /workspace"); !strings.Contains(got, "specific subdirectory") {
		t.Fatalf("rm 拦截应建议子目录: %q", got)
	}
}
func TestBashCdIdempotent(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	tool := NewBashTool(root, 0, nil, nil)
	ctx := bashCtx("run-cd", "")
	out0, err := tool.Call(ctx, "", `{"command":"cd sub"}`)
	if err != nil {
		t.Fatalf("纯 cd: %v", err)
	}
	if strings.Contains(out0, "cd:") {
		t.Fatalf("纯 cd 不应再执行一次 cd（会在 sub/sub 找）: %q", out0)
	}
	out, err := tool.Call(ctx, "", `{"command":"cd sub && pwd"}`)
	if err != nil {
		t.Fatalf("已在 sub 里再 cd sub 应视为幂等: %v", err)
	}
	if !strings.Contains(out, sub) {
		t.Fatalf("第二次 cd 后 pwd = %q, want %q", out, sub)
	}
}

func TestBashTimeoutForLongSuite(t *testing.T) {
	tool := NewBashTool(t.TempDir(), 0, nil, nil)
	if got := tool.TimeoutForArgs(`{"command":"go test ./..."}`); got != longSuiteBashTimeout {
		t.Fatalf("全量 go test 默认时限 = %v, want %v", got, longSuiteBashTimeout)
	}
	if got := tool.TimeoutForArgs(`{"command":"go test ./...","timeout":30}`); got != 30*time.Second {
		t.Fatalf("显式 timeout 应优先，got %v", got)
	}
	if got := tool.TimeoutForArgs(`{"command":"echo hi"}`); got != 0 {
		t.Fatalf("普通命令应走工具默认，got %v", got)
	}
}
func TestHiddenPrivilegeBlocked(t *testing.T) {
	blocked := []string{
		`sh -c 'sudo ls'`,
		`bash -c "sudo id"`,
		`eval 'sudo id'`,
		`echo x | xargs sudo id`,
		`doas id`,
		`pkexec id`,
	}
	for _, c := range blocked {
		if got := checkHighRisk(c); got == "" {
			t.Errorf("应拦截隐藏提权: %q", c)
		}
	}
	allowed := []string{
		`echo "please sudo"`,
		`sh -c 'echo sudo'`,
		`echo doas pkexec`,
	}
	for _, c := range allowed {
		if got := checkHighRisk(c); got != "" {
			t.Errorf("纯文本提权词不应拦截: %q -> %q", c, got)
		}
	}
}
