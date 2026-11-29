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
	out := "hello\n\n" + pipelineStatusMarker + "0;0;1 0\n"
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

// TestParsePipelineRecordsMulti 多条语句的私标：一次剥离、按语句回填。
func TestParsePipelineRecordsMulti(t *testing.T) {
	out := "one\ntwo\n\n" +
		pipelineStatusMarker + "0;0;1 0\n" +
		pipelineStatusMarker + "1;2;0 2\n"
	clean, recs, ok := parsePipelineRecords(out)
	if !ok {
		t.Fatal("parsePipelineRecords 失败")
	}
	if clean != "one\ntwo\n" {
		t.Fatalf("clean = %q, want %q", clean, "one\ntwo\n")
	}
	if len(recs) != 2 {
		t.Fatalf("records = %+v, want 2", recs)
	}
	if recs[0].Index != 0 || recs[0].Exit != 0 || len(recs[0].Statuses) != 2 || recs[0].Statuses[0] != 1 {
		t.Fatalf("record0 = %+v", recs[0])
	}
	if recs[1].Index != 1 || recs[1].Exit != 2 || recs[1].Statuses[0] != 0 || recs[1].Statuses[1] != 2 {
		t.Fatalf("record1 = %+v", recs[1])
	}
}

// TestInstrumentStatementsShape 多语句命令逐条插桩：每条语句一个采集 + 一个私标；
// 单语句仍是单次 wrapper（不在命令中间插桩）。
func TestInstrumentStatementsShape(t *testing.T) {
	wrapped, ok := wrapPipelineForStatus("a | b; c | d")
	if !ok {
		t.Skip("bash 不可用")
	}
	for _, want := range []string{"__hai_s0_ec", "__hai_s1_ec", pipelineStatusMarker} {
		if !strings.Contains(wrapped, want) {
			t.Fatalf("逐语句插桩缺 %q:\n%s", want, wrapped)
		}
	}
	single, ok := wrapPipelineForStatus("a | b")
	if !ok {
		t.Fatal("单语句应可包装")
	}
	if strings.Contains(single, "__hai_s0_ec") {
		t.Fatalf("单语句不应插桩:\n%s", single)
	}
}

// TestWrapSkipsUnsafeShapes 复合命令/注释/行继续/parens 一律退回单次 wrapper，
// 绝不在用户命令中间插桩（语义优先）。
func TestWrapSkipsUnsafeShapes(t *testing.T) {
	cases := []string{
		"if true; then echo x | cat; fi",
		"for i in 1 2; do echo $i | cat; done",
		"while false; do echo x | cat; done",
		"case x in a) echo | cat;; esac",
		"echo $(a | b); echo ok",
		"x=$(a | b); echo ok",
		"echo '# not a comment' | cat; echo ok",
		"a | b &&\nc | d",
		"a | b ||\nc | d",
		"a | b \\\n&& c | d",
		"set -x; a | b; c | d",
		"set -e; a | b; c | d",
		"trap 'echo t' EXIT; a | b; c | d",
	}
	for _, cmd := range cases {
		wrapped, ok := wrapPipelineForStatus(cmd)
		if !ok {
			t.Fatalf("含管道应包装: %q", cmd)
		}
		if strings.Contains(wrapped, "__hai_s0_ec") {
			t.Errorf("不安全形状不应逐语句插桩: %q\n%s", cmd, wrapped)
		}
	}
}

// TestInstrumentPreservesDollarQuestion 插桩的硬不变量：下一条语句看到的 `$?`
// 必须与未插桩时一致（否则 `false; echo $?` 会从 1 变成 0）。
func TestInstrumentPreservesDollarQuestion(t *testing.T) {
	tool := NewBashTool(t.TempDir(), 0, nil, nil)
	cases := []struct{ cmd, want string }{
		{"false; echo prev=$?", "prev=1"},
		{"false | true; echo prev=$?", "prev=0"},
		{"true | false; echo prev=$?", "prev=1"},
		{"true; true | false; echo prev=$?", "prev=1"},
	}
	for _, c := range cases {
		out, err := tool.Call(bashCtx("run-q", ""), "", `{"command":`+quoteJSON(c.cmd)+`}`)
		if err != nil {
			t.Fatalf("%q: %v", c.cmd, err)
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%q: 输出应含 %q，got:\n%s", c.cmd, c.want, out)
		}
		if strings.Contains(out, pipelineStatusMarker) {
			t.Errorf("%q: 私标泄漏:\n%s", c.cmd, out)
		}
	}
}

// TestCompoundCommandsStillWork 被安全门挡住的复合命令照常执行（插桩不介入）。
func TestCompoundCommandsStillWork(t *testing.T) {
	tool := NewBashTool(t.TempDir(), 0, nil, nil)
	out, err := tool.Call(bashCtx("run-compound", ""), "", `{"command":"for i in 1 2; do echo \"i=$i\" | cat; done"}`)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if !strings.Contains(out, "i=1") || !strings.Contains(out, "i=2") {
		t.Fatalf("for 循环输出不对:\n%s", out)
	}
}
