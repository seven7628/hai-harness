package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/tools"
)

// TestBashClassificationThroughEngine 端到端钉住「哪些非零退出算失败」：
//   - grep 无匹配 / echo && grep 无匹配 / grep|head 不算失败；
//   - 管道里 false 段失败算失败（整体 true 的 0 不能掩盖）。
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
		{"pipeline stage fails", `false | true`, true, "command_failed"},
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
