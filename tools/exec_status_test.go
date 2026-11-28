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
