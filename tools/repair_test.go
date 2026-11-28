package tools

import "testing"

func TestRepairArgumentsSyntax(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`{"path": "a"}`, `{"path": "a"}`},
		{`{'path': 'a'}`, `{"path": "a"}`},
		{`{"path": "a",}`, `{"path": "a"}`},
		{`{"path": "a"`, `{"path": "a"}`},
		{`{"a": [1, 2,]}`, `{"a": [1, 2]}`},
	}
	for _, c := range cases {
		if got := RepairArguments(c.in); got != c.want {
			t.Errorf("RepairArguments(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRepairArgumentsTruncationFlag(t *testing.T) {
	if _, truncated := RepairArgumentsWithInfo(`{"path": "a"`); !truncated {
		t.Error("缺右括号应标记为 truncated")
	}
	if _, truncated := RepairArgumentsWithInfo(`{"path": "a",}`); truncated {
		t.Error("尾逗号不是 truncation")
	}
	if _, truncated := RepairArgumentsWithInfo(`{'path': 'a'}`); truncated {
		t.Error("单引号不是 truncation")
	}
}

func TestTruncatedRepairUnsafe(t *testing.T) {
	for _, name := range []string{"bash", "write_file", "edit_file", "run_python"} {
		if !truncatedRepairUnsafe(name) {
			t.Errorf("%s 应拒绝截断补全", name)
		}
	}
	for _, name := range []string{"read_file", "grep", "glob"} {
		if truncatedRepairUnsafe(name) {
			t.Errorf("%s 只读工具不应拒绝截断补全", name)
		}
	}
}
