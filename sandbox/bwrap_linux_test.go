//go:build linux

package sandbox

// bwrap_linux_test.go：Linux 沙箱后端的回归网。
//
// 两层：
//   - 参数形状（不需要 bwrap）：掩蔽/放行的**顺序**是安全语义，顺序错了就是洞
//     （先掩蔽 .go-code 再 --bind home ⇒ 整个 home 把掩蔽盖掉）；
//   - 真实执行（需要 bwrap + 内核允许 namespace）：文件边界、carve-out、EROFS、
//     环境隔离、退出码、后台进程。CI 容器里装 bubblewrap 即可跑，缺依赖时 skip。

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// bwrapFixture 造一个隔离的 HOME + workspace（不动真实家目录）。
type bwrapFixture struct {
	home      string
	workspace string
}

func newBwrapFixture(t *testing.T) bwrapFixture {
	t.Helper()
	home := t.TempDir()
	ws := t.TempDir()
	t.Setenv("HOME", home)
	for _, dir := range []string{".go-code", ".go-code/plugins", ".go-code/runtime", ".go-code/memory", ".go-code/previews"} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel, content string) {
		p := filepath.Join(home, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".go-code/settings.json", `{"api_key":"sk-secret"}`)
	write(".go-code/plugins/ok.txt", "plugin-ok")
	write(".go-code/plugins/secret/s.txt", "plugin-secret")
	write(".go-code/previews/ro.txt", "preview-ro")
	return bwrapFixture{home: home, workspace: ws}
}

// argPairIndex 返回 `flag value` 在 argv 里的下标（找不到 = -1）。
func argPairIndex(args []string, flag, value string) int {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag && filepath.Clean(args[i+1]) == filepath.Clean(value) {
			return i
		}
	}
	return -1
}

// TestBwrapArgsOrder 参数顺序 = 策略语义：可写放行 → 默认敏感掩蔽 → carve-out 重开
// → 显式 deny（最后）。这条测试不依赖 bwrap 是否安装。
func TestBwrapArgsOrder(t *testing.T) {
	fx := newBwrapFixture(t)
	// 用 carve-out **内部**的子目录做显式 deny：命中父目录会按设计剔除 carve-out
	// （filterExplicitDenied），那样就测不到「后挂载胜」的顺序了。
	explicitDeny := filepath.Join(fx.home, ".go-code/plugins/secret")
	roRoot := t.TempDir()
	prof, err := newProfile(fx.workspace, []Option{
		WithHomeWrite(),
		WithReadOnlyPaths(roRoot),
		WithSensitivePaths([]string{explicitDeny}),
	})
	if err != nil {
		t.Fatalf("newProfile: %v", err)
	}
	args := buildBwrapArgs(prof)

	if i := argPairIndex(args, "--ro-bind", "/"); i < 0 {
		t.Fatalf("缺少根只读绑定: %v", args)
	}
	if i := argPairIndex(args, "--bind-try", fx.workspace); i < 0 {
		t.Fatalf("缺少工作区可写绑定: %v", args)
	}
	if i := argPairIndex(args, "--bind", fx.home); i < 0 {
		t.Fatalf("WithHomeWrite 应产出 home 可写绑定: %v", args)
	}
	if i := argPairIndex(args, "--ro-bind-try", roRoot); i < 0 {
		t.Fatalf("缺少只读根绑定: %v", args)
	}

	// 默认敏感掩蔽在 home 可写绑定之后（否则会被 home 盖掉）。
	homeBind := argPairIndex(args, "--bind", fx.home)
	goCodeMask := argPairIndex(args, "--tmpfs", filepath.Join(fx.home, ".go-code"))
	if goCodeMask < 0 {
		t.Fatalf("缺少 ~/.go-code 掩蔽: %v", args)
	}
	if goCodeMask < homeBind {
		t.Fatalf("掩蔽必须排在 --bind home 之后：home=%d mask=%d", homeBind, goCodeMask)
	}

	// 受管 carve-out 在掩蔽之后重开（否则读不到插件/运行时）。
	reopen := argPairIndex(args, "--bind-try", filepath.Join(fx.home, ".go-code/plugins"))
	if reopen < goCodeMask {
		t.Fatalf("carve-out 必须在掩蔽之后：mask=%d reopen=%d", goCodeMask, reopen)
	}

	// 显式 deny 命中 plugins：最后一次掩蔽必须排在 carve-out 之后（显式 deny 优先）。
	lastMask := -1
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--tmpfs" && filepath.Clean(args[i+1]) == filepath.Clean(explicitDeny) {
			lastMask = i
		}
	}
	if lastMask < reopen {
		t.Fatalf("显式 deny 必须在 carve-out 之后（后挂载胜）：reopen=%d deny=%d", reopen, lastMask)
	}

	// 只读放行子树（previews）：ro-bind，不是 bind。
	if i := argPairIndex(args, "--ro-bind-try", filepath.Join(fx.home, ".go-code/previews")); i < 0 {
		t.Fatalf("缺少 previews 只读重开: %v", args)
	}
}

// requireBwrap 起一个真实后端；环境不支持（没装 / 内核禁 namespace）→ skip。
func requireBwrap(t *testing.T, workspace string, opts ...Option) *Bwrap {
	t.Helper()
	if !bwrapAvailable() {
		t.Skip("bwrap 未安装")
	}
	sb, err := NewBwrap(workspace, opts...)
	if err != nil {
		t.Skipf("bwrap 不可用（内核/容器限制）: %v", err)
	}
	return sb
}

// TestBwrapFilesystemBoundary 真实执行的边界：工作区可写、敏感路径读不到、
// 受管 carve-out 可读写、根只读（EROFS）、/tmp 可写、环境不泄漏。
func TestBwrapFilesystemBoundary(t *testing.T) {
	fx := newBwrapFixture(t)
	sb := requireBwrap(t, fx.workspace, WithHomeWrite())

	// run 返回输出 + 退出码。注意沙箱语义：非零退出**不**是 Go error（命令跑起来了、
	// 结局并入文本），所以「被拒」要靠退出码断言，不能靠 err != nil。
	run := func(cmd string) (string, int) {
		code := 0
		out, _ := sb.Run(context.Background(), ExecSpec{Command: cmd, Cwd: fx.workspace, ExitCode: &code})
		return out, code
	}

	// 1) 工作区可写。
	if out, code := run("echo hi > inside.txt && cat inside.txt"); code != 0 || !strings.Contains(out, "hi") {
		t.Fatalf("工作区写入失败: out=%q code=%d", out, code)
	}

	// 2) 敏感路径（~/.go-code）被掩蔽：读不到真实内容。
	out, code := run("cat \"$HOME/.go-code/settings.json\"")
	if code == 0 {
		t.Fatalf("应读不到 ~/.go-code/settings.json，实际成功: %q", out)
	}
	if strings.Contains(out, "sk-secret") {
		t.Fatalf("敏感内容泄漏: %q", out)
	}

	// 3) 受管 carve-out 重开：plugins 可读。
	if out, code := run("cat \"$HOME/.go-code/plugins/ok.txt\""); code != 0 || !strings.Contains(out, "plugin-ok") {
		t.Fatalf("carve-out plugins 应可读: out=%q code=%d", out, code)
	}

	// 3b) carve-out 可写（受管插件目录是读写放行）。
	if out, code := run("echo new > \"$HOME/.go-code/plugins/new.txt\" && cat \"$HOME/.go-code/plugins/new.txt\""); code != 0 || !strings.Contains(out, "new") {
		t.Fatalf("carve-out plugins 应可写: out=%q code=%d", out, code)
	}

	// 3c) previews 只读放行：读得到，写不进去（ro-bind）。
	if out, code := run("cat \"$HOME/.go-code/previews/ro.txt\""); code != 0 || !strings.Contains(out, "preview-ro") {
		t.Fatalf("previews 应可读: out=%q code=%d", out, code)
	}
	if out, code := run("echo x > \"$HOME/.go-code/previews/new.txt\""); code == 0 {
		t.Fatalf("previews 应只读: out=%q", out)
	}

	// 4) 根只读：写 /etc 必须 EROFS（即使以 root 运行）。
	if out, code := run("touch /etc/hai-bwrap-escape"); code == 0 {
		t.Fatalf("根应只读，实际写入成功: %q", out)
	}

	// 5) /tmp 可写（isolatedEnv 的 TMPDIR=/tmp 依赖它）。
	if out, code := run(`f=$(mktemp) && echo x > "$f" && rm -f "$f"`); code != 0 {
		t.Fatalf("/tmp 应可写: out=%q code=%d", out, code)
	}

	// 6) 退出码回填（ExecSpec 按值传，结局经指针出参；非零退出不是 Go error）。
	exitCode := 0
	spec := ExecSpec{Command: "exit 7", Cwd: fx.workspace, ExitCode: &exitCode}
	_, _ = sb.Run(context.Background(), spec)
	if exitCode != 7 {
		t.Fatalf("ExitCode = %d, want 7", exitCode)
	}

	// 6b) 进程替换 <(…)：bwrap 的 --dev 必须提供 /dev/fd -> /proc/self/fd
	//（Seatbelt 侧为这条专门放行过 device 白名单，Linux 这里同一条契约）。
	if _, lookErr := exec.LookPath("bash"); lookErr == nil {
		code := 0
		out, _ := sb.Run(context.Background(), ExecSpec{
			Command:  `cat <(echo process-sub-ok)`,
			Cwd:      fx.workspace,
			Shell:    "bash",
			ExitCode: &code,
		})
		if code != 0 || !strings.Contains(out, "process-sub-ok") {
			t.Fatalf("bash 进程替换在沙箱内应可用: out=%q code=%d", out, code)
		}
	}

	// 7) 环境白名单：agent 的密钥不进沙箱。
	t.Setenv("HAI_SECRET_TOKEN", "top-secret")
	if out, code := run(`echo "token=[$HAI_SECRET_TOKEN]"`); code != 0 || strings.Contains(out, "top-secret") {
		t.Fatalf("环境变量泄漏: out=%q code=%d", out, code)
	}
}

// TestBwrapExplicitDenyWins 显式敏感路径命中 carve-out 时，显式 deny 必须胜出
// （与 SBPL「后规则胜」同语义）。
func TestBwrapExplicitDenyWins(t *testing.T) {
	fx := newBwrapFixture(t)
	deny := filepath.Join(fx.home, ".go-code/plugins/secret")
	sb := requireBwrap(t, fx.workspace, WithSensitivePaths([]string{deny}))

	code := 0
	out, _ := sb.Run(context.Background(), ExecSpec{
		Command:  `cat "$HOME/.go-code/plugins/secret/s.txt"`,
		Cwd:      fx.workspace,
		ExitCode: &code,
	})
	if code == 0 || strings.Contains(out, "plugin-secret") {
		t.Fatalf("显式 deny 应压过默认 carve-out: out=%q code=%d", out, code)
	}
	// 同一父目录的其它内容仍可读（deny 只命中子目录，不误伤 carve-out）。
	code = 0
	out, _ = sb.Run(context.Background(), ExecSpec{
		Command:  `cat "$HOME/.go-code/plugins/ok.txt"`,
		Cwd:      fx.workspace,
		ExitCode: &code,
	})
	if code != 0 || !strings.Contains(out, "plugin-ok") {
		t.Fatalf("carve-out 其余内容应仍可读: out=%q code=%d", out, code)
	}
}

// TestBwrapBackground 后台能力：能起、有 pid、能杀。
func TestBwrapBackground(t *testing.T) {
	fx := newBwrapFixture(t)
	sb := requireBwrap(t, fx.workspace)

	bg, err := sb.StartBackground(context.Background(), ExecSpec{
		Command:       "sleep 30",
		Cwd:           fx.workspace,
		BackgroundLog: filepath.Join(t.TempDir(), "bg.log"),
	})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	if bg.Pid() <= 0 {
		t.Fatalf("后台进程 pid = %d", bg.Pid())
	}
	if err := bg.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}
}

// TestNewDispatchesToBwrap Linux 上 New() 必须分发到 bwrap（不是返回 nil/NoSandbox）。
func TestNewDispatchesToBwrap(t *testing.T) {
	if !bwrapAvailable() {
		t.Skip("bwrap 未安装")
	}
	fx := newBwrapFixture(t)
	sb, err := New(fx.workspace, WithNoProbe())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, ok := sb.(*Bwrap); !ok {
		t.Fatalf("New 返回 %T，want *Bwrap", sb)
	}
	if BackendName() != "bubblewrap" {
		t.Fatalf("BackendName = %q", BackendName())
	}
}

// TestBwrapBackgroundPidIsVisibleToLaterCalls 后台进程的 pid 在**另一次**执行里
// 仍然有效（`kill <pid>` 能停掉它）。
//
// 这条钉住「不 --unshare-pid」的决策：Seatbelt 没有 PID 命名空间，run_in_background
// 返回的 pid 之后要在新的 bash 调用里 kill/ps。开了 pidns 第二次调用就是新的 pid
// 空间，kill 会变成 No such process —— 功能回归，模型会以为杀掉了其实没有。
func TestBwrapBackgroundPidIsVisibleToLaterCalls(t *testing.T) {
	fx := newBwrapFixture(t)
	sb := requireBwrap(t, fx.workspace)

	bg, err := sb.StartBackground(context.Background(), ExecSpec{
		Command:       "sleep 60",
		Cwd:           fx.workspace,
		BackgroundLog: filepath.Join(t.TempDir(), "bg.log"),
	})
	if err != nil {
		t.Fatalf("StartBackground: %v", err)
	}
	pid := bg.Pid()
	// 另一次执行：pid 必须存在且可杀（SIGTERM 由 bwrap 转发给子进程）。
	code := 0
	out, _ := sb.Run(context.Background(), ExecSpec{
		Command:  `kill -TERM ` + strconv.Itoa(pid),
		Cwd:      fx.workspace,
		ExitCode: &code,
	})
	if code != 0 {
		t.Fatalf("另一次执行里杀后台进程失败: out=%q code=%d", out, code)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return // 已退出
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("后台进程 %d 在 SIGTERM 后仍存活", pid)
}
