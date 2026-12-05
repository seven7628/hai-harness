package hooks

import (
	"context"
	"path/filepath"
	"testing"
)

// TestHookRunsInProjectDir hook 子进程的工作目录必须是本次派发的项目目录：
// 相对路径（gofmt ./...、cat .env）依赖它；继承 bridge 进程的 cwd 会写错地方。
func TestHookRunsInProjectDir(t *testing.T) {
	dir := t.TempDir()
	newRunner := func(cmd string) *Runner {
		return NewRunner(&Config{Events: map[Event][]Group{
			EventPreToolUse: {{scope: scopeUser, Hooks: []Handler{{
				Type: "command", Name: "cwd-check", Command: cmd,
			}}}},
		}}, nil, nil)
	}
	dispatch := func(r *Runner, cwd string) HookRun {
		out := r.Dispatch(context.Background(), EventPreToolUse, Payload{
			Cwd: cwd, SessionID: "s1", Owner: "workspace:" + dir, HookEventName: "PreToolUse",
		}, MatchValue{ToolName: "bash"})
		if len(out.Runs) != 1 {
			t.Fatalf("runs = %d, want 1", len(out.Runs))
		}
		return out.Runs[0]
	}

	// 用 pwd -P 比较：macOS 的 /var → /private/var 是符号链接，字符串直接比会假失败。
	got := dispatch(newRunner(`test "$(pwd -P)" = "$(cd "$GOCODE_PROJECT_DIR" && pwd -P)"`), dir)
	if got.ExitCode != 0 || (got.Status != "ok" && got.Status != "ok_no_output") {
		t.Fatalf("hook cwd mismatch: status=%s exit=%d", got.Status, got.ExitCode)
	}

	// 目录不存在：不设 Dir（继承进程 cwd），命令照常执行，不因项目被删拖死会话。
	got = dispatch(newRunner("true"), filepath.Join(dir, "missing"))
	if got.ExitCode != 0 || got.Status == "error" {
		t.Fatalf("missing cwd must fall back: %+v", got)
	}
}
