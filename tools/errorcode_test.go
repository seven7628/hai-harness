package tools

import "testing"

func TestFallbackErrorCode(t *testing.T) {
	cases := map[string]string{
		"选区任务只允许修改选中的文件":                                            "policy_block",
		"bash: high-risk command rejected: \\bsudo\\b":              "policy_block",
		"bash: background start failed: 当前执行后端不支持后台运行":              "unsupported_capability",
		"open /dev/null: too many open files":                       "resource_exhausted",
		"sh: -c: line 0: syntax error near unexpected token":        "shell_syntax",
		`todo: id "t1" not found (current ids: t2, t3)`:             "stale_id",
		"agent_send: task task-x already finished":                  "task_finished",
		"TaskOutput: promoted tool task \"tooltask-x\" not found":   "task_not_found",
		"invalid params: agent_spawn: name too long (max 40 chars)": "invalid_params",
		"ModuleNotFoundError: No module named 'numpy'":              "missing_dependency",
		"git_worktree: 当前工作区不是 git 仓库":                              "git_error",
		"read_file: file not found: /x":                             "file_not_found",
		"unknown tool \"surface_list\"":                             "unknown_tool",
		"something else":                                            "unclassified",
	}
	for input, want := range cases {
		if got := fallbackErrorCode(input); got != want {
			t.Errorf("fallbackErrorCode(%q) = %q, want %q", input, got, want)
		}
	}
}
