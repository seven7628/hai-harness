package tools

import (
	"strings"
	"testing"
)

func TestBenignNonZeroExit(t *testing.T) {
	cases := []struct {
		name     string
		cmd      string
		code     int
		out      string
		pipeline []int
		want     bool
	}{
		{"grep no match", "grep -n x file", 1, "", nil, true},
		{"grep after echo", `echo "===" && grep -n x file`, 1, "", nil, true},
		{"git diff --exit-code", "git diff --exit-code", 1, "", nil, true},
		{"git grep no match", "git grep x", 1, "", nil, true},
		{"git status failure", "git status", 1, "", nil, false},
		{"command -v missing", "command -v nope", 1, "", nil, true},
		{"cd missing before grep", "cd missing && grep x file", 1, "cd: missing: No such file or directory", nil, false},
		{"go test piped to tail", "go test ./... | tail -20", 0, "FAIL", []int{1, 0}, false},
		{"go test piped to grep no match", "go test ./... | grep FAIL", 1, "", []int{0, 1}, true},
		{"grep piped to head (overall 0)", "grep x file | head -5", 0, "", []int{1, 0}, false},
		{"cat missing piped to grep", "cat missing | grep x", 1, "cat: missing: No such file or directory", []int{1, 1}, false},
		{"exit 2 is not benign", "grep -n x file", 2, "", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := benignNonZeroExit(c.cmd, c.code, c.out, c.pipeline); got != c.want {
				t.Fatalf("benignNonZeroExit(%q, %d, %q, %v) = %v, want %v", c.cmd, c.code, c.out, c.pipeline, got, c.want)
			}
		})
	}
}

func TestPipelineFailure(t *testing.T) {
	cases := []struct {
		name     string
		cmd      string
		statuses []int
		want     bool
	}{
		{"go test fails, tail succeeds", "go test ./... | tail -20", []int{1, 0}, true},
		{"go test passes, grep no match", "go test ./... | grep FAIL", []int{0, 1}, false},
		{"grep no match, head succeeds", "grep -n x file | head -5", []int{1, 0}, false},
		{"cat missing, grep fails", "cat missing | grep x", []int{1, 1}, true},
		{"all ok", "go test ./... | tail -20", []int{0, 0}, false},
		{"status count mismatch", "go test ./... | tail -20", []int{1}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := pipelineFailure(c.cmd, c.statuses)
			if got != c.want {
				t.Fatalf("pipelineFailure(%q, %v) = %v, want %v", c.cmd, c.statuses, got, c.want)
			}
		})
	}
}

func TestLastPipelineStages(t *testing.T) {
	got := LastPipelineStages("cd /tmp && go test ./... 2>&1 | tail -20")
	if len(got) != 2 {
		t.Fatalf("stages = %v, want 2", got)
	}
	if !strings.HasPrefix(got[0], "go test") || got[1] != "tail -20" {
		t.Fatalf("stages = %v, want [go test… tail -20]", got)
	}
}

// TestPipelineFailureMessageNamesStage 说明里必须能区分「哪一条命令」失败：
// 同一条复合命令里可能有两条 `git …` 管道（git status / git merge），只写
// "stage 1 (git)" 会产生歧义；同时要写明整体退出码来自哪一段（tail 的 0 不是成功）。
func TestPipelineFailureMessageNamesStage(t *testing.T) {
	cmd := `cd /tmp && git status --short | head -3; echo "=== merge ===" && git merge --no-ff fix/x -m "merge x" 2>&1 | tail -8`
	bad, msg := pipelineFailure(cmd, []int{1, 0})
	if !bad {
		t.Fatal("git merge 段失败应判为失败")
	}
	for _, want := range []string{"git merge", "overall exit 0 (tail)", "only the last top-level pipeline was inspected"} {
		if !strings.Contains(msg, want) {
			t.Errorf("说明缺 %q: %s", want, msg)
		}
	}
}

func TestPipelineFailureMessageSinglePipeline(t *testing.T) {
	bad, msg := pipelineFailure("go test ./... 2>&1 | tail -20", []int{1, 0})
	if !bad {
		t.Fatal("go test 段失败应判为失败")
	}
	if !strings.Contains(msg, "go test") || !strings.Contains(msg, "overall exit 0 (tail)") {
		t.Errorf("说明应含失败段与整体来源: %s", msg)
	}
	if strings.Contains(msg, "only the last") {
		t.Errorf("单管道不应出现「只检查最后一条」: %s", msg)
	}
}

func TestPipelinesInCommand(t *testing.T) {
	cases := map[string]int{
		"go test ./... | tail -20": 1,
		"grep x f | head -5":       1,
		`a | b; c | d`:             2,
		`a | b && c | d`:           2,
		`echo "a | b"; echo ok`:    0,
		`echo "a | b" | cat`:       1,
		"a || b":                   0,
		"make 2>&1 | tail -5; npm test 2>&1 | tail -5; echo done": 2,
	}
	for cmd, want := range cases {
		if got := pipelinesInCommand(cmd); got != want {
			t.Errorf("pipelinesInCommand(%q) = %d, want %d", cmd, got, want)
		}
	}
}

func TestStageProgramAddsSubcommand(t *testing.T) {
	cases := map[string]string{
		"git merge --no-ff x":    "git merge",
		"go test ./...":          "go test",
		"env FOO=1 git status":   "git status",
		"tail -8":                "tail",
		"grep TODO file":         "grep",
		"/usr/bin/npm run build": "npm run",
		"cat file":               "cat",
	}
	for stage, want := range cases {
		if got := stageProgram(stage); got != want {
			t.Errorf("stageProgram(%q) = %q, want %q", stage, got, want)
		}
	}
}
