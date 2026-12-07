//go:build linux

package sandbox

// bwrap_linux.go：Linux 本地沙箱后端 —— bubblewrap（bwrap）。
//
// 为什么是 bwrap：
//   - 与 Seatbelt 同一个安全模型（最小策略 + 只罩 shell 命令，主 Agent 进程不进沙箱）；
//   - 普通用户可用（unprivileged user namespace），不需要 root/setuid；
//   - mount namespace 能表达「allow 之后 deny 子路径」（掩蔽）—— 这正是 Landlock
//     做不到的（Landlock 只做纯 allow-list，无法在放行 home 后再挖掉 ~/.go-code）。
//
// 策略翻译（与 macOS buildPolicy 一一对应）：
//
//	Seatbelt 策略                                 bwrap argv
//	(deny default)                                --ro-bind / /（根只读）
//	allow file-read* (subpath /tmp etc.)          --ro-bind / /
//	allow file-write* (subpath workspace)         --bind <workspace> <workspace>
//	allow file-write* (subpath home) [HomeWrite]  --bind <home> <home>
//	allow file-read* (subpath readOnlyExtra)      --ro-bind <p> <p>
//	deny  file-* (subpath sensitive)              --tmpfs <dir> / --ro-bind /dev/null <file>
//	allow file-* (subpath OpenSubpaths)           --bind <p> <p>（deny 之后重开）
//	allow file-read* + deny file-write* (ro)      --ro-bind <p> <p>
//	显式 deny（最后）                             再次掩蔽（最后执行 ⇒ 后挂载胜）
//
// 差异（用户可见，写在这里防误判为 bug）：
//   - Seatbelt 拒绝返回 EPERM，bwrap 是「掩蔽」：读敏感路径 = 空目录/ENOENT，
//     写只读路径 = EROFS（"Read-only file system"）。release.go 因此把 EROFS
//     也收进拦截标记；读敏感路径因 ENOENT 不会触发放行门（与 Seatbelt 不同）。
//   - 敏感路径必须**构造时已存在**才能掩蔽（mount 需要一个存在的挂载点）；
//     Seatbelt 的 deny 是运行期按路径判定。默认敏感路径只有 ~/.go-code，它总是
//     存在（bridge 自己就在写）；用户新增的路径不存在时没有秘密可读，风险可接受。

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	// bwrapBin bubblewrap 可执行文件名（发行版包管理器安装：apt/dnf/pacman/zypper）。
	bwrapBin = "bwrap"
	// bwrapProbeTimeout 构造期探测时限（真机 <50ms；内核禁止 userns 时立即失败）。
	bwrapProbeTimeout = 5 * time.Second
)

// bwrapAvailable 探测 bwrap 是否在 PATH 上。
//
// 不缓存：用户可能在运行中装上 bubblewrap，下次装配会话就该用上
// （LookPath 只是一次 PATH 扫描；Seatbelt 的 Available 同口径）。
func bwrapAvailable() bool {
	_, err := exec.LookPath(bwrapBin)
	return err == nil
}

// Bwrap Linux 本地沙箱执行后端。
type Bwrap struct {
	bin    string   // bwrap 可执行文件（构造期从 PATH 解析）
	prefix []string // 固定的 bwrap 参数前缀（不含解释器 argv）
	// home/workspace 归一化后的路径（诊断用；策略已固化在 prefix 里）。
	Home      string
	Workspace string
}

// NewBwrap 创建 Linux bubblewrap 执行后端。
//
// 与 NewSeatbelt 对齐：构造末尾用目标参数跑一次 true 做探测 —— 常见失败是
// 「内核禁止 unprivileged user namespace」（Debian 旧默认 / 容器 seccomp），
// 这种环境每条命令都会报 bwrap 启动失败；构造期发现 ⇒ 装配层降级 NoSandbox
// 并落 sandbox_status 事件，而不是让每条命令神秘失败。
func NewBwrap(workspace string, opts ...Option) (*Bwrap, error) {
	if !bwrapAvailable() {
		return nil, fmt.Errorf("%s: 未找到（Linux 沙箱依赖 bubblewrap，请先安装：apt install bubblewrap / dnf install bubblewrap）", bwrapBin)
	}
	bin, err := exec.LookPath(bwrapBin)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", bwrapBin, err)
	}
	prof, err := newProfile(workspace, opts)
	if err != nil {
		return nil, err
	}
	b := &Bwrap{
		bin:       bin,
		prefix:    buildBwrapArgs(prof),
		Home:      prof.Home,
		Workspace: prof.Workspace,
	}
	if !prof.noProbe {
		if err := b.probe(); err != nil {
			return nil, fmt.Errorf("bwrap 探测失败: %w", err)
		}
	}
	return b, nil
}

// buildBwrapArgs 把归一化 profile 翻译成 bwrap 参数前缀。
//
// 挂载顺序 = 语义顺序（后挂载胜，与 SBPL「后规则胜」同构）：根只读 → 可写
// 放行 → 默认敏感掩蔽 → 受管 carve-out 重开 → 显式 deny（最后）。顺序错了
// 就是安全洞（例如先掩蔽 .go-code、再 --bind home，掩蔽会被整个 home 盖掉）。
func buildBwrapArgs(p *Seatbelt) []string {
	args := []string{
		// bwrap 进程随 bridge 退出（背景进程也不留孤儿；应用关闭本就会统一收组）。
		"--die-with-parent",
		// 命名空间隔离（网络不隔离：与 Seatbelt 的 allow network-* 一致，
		// npm install / go mod download / git fetch 必须能用）。
		//
		// **刻意不 --unshare-pid**：Seatbelt 没有 PID 命名空间，模型看到的 pid 与
		// 宿主一致 —— run_in_background 返回的 pid 之后要在**另一次** bash 调用里
		// `kill`/`ps`（每次调用是新的 bwrap 进程）。开了 pidns，第二次调用会看到
		// 全新的 pid 空间：kill 一个宿主 pid = 「No such process」（或更糟，撞上
		// 沙箱内的同名 pid）。隔离收益抵不上「后台进程杀不掉」这条功能回归。
		"--unshare-uts",
		"--unshare-ipc",
		// 根只读：系统/工具链（/usr、/etc、动态库、证书）都在这里，读放行。
		"--ro-bind", "/", "/",
		// 最小设备集（/dev/null、zero、urandom、tty、fd/stdin/stdout/stderr 符号链接）
		// 与独立 /proc（进程替换 <(…) 依赖 /dev/fd → /proc/self/fd）。
		"--dev", "/dev",
		"--proc", "/proc",
		// 临时目录：与 isolatedEnv 的 TMPDIR=/tmp 一致，可读写。
		"--bind", "/tmp", "/tmp",
	}
	// home 可写（用户级包安装 pip/npm/go/cargo）；默认 home 仍是只读。
	// 必须放在敏感掩蔽**之前** —— 否则会盖掉后面的掩蔽。
	if p.HomeWrite {
		args = append(args, "--bind", p.Home, p.Home)
	}
	// 工作区可写。
	args = append(args, "--bind-try", p.Workspace, p.Workspace)
	// 只读根（tools.bash_roots / policy.workspace_roots）：读放行、写不放行。
	// 排在敏感 deny 之前 ⇒ 若某个根落在敏感路径里，deny（后面的掩蔽）仍然胜出。
	for _, root := range p.readOnlyExtra {
		args = append(args, "--ro-bind-try", root, root)
	}
	// 默认敏感路径掩蔽（deny 读+写）：目录用私有 tmpfs（空 ⇒ 读不到、写进沙箱），
	// 文件用 /dev/null（读为空）。显式敏感路径留到最后再掩一次。
	defaultSensitive := p.Sensitive
	if n := len(p.explicitSensitive); n > 0 && n <= len(p.Sensitive) {
		defaultSensitive = p.Sensitive[:len(p.Sensitive)-n]
	}
	args = maskPaths(args, defaultSensitive)
	// 受管放行子树（默认 ~/.go-code/{plugins,runtime,memory}）：deny 之后重开，
	// 对应 SBPL 的后置 allow。挂载点由 bwrap 在 tmpfs 里按需创建。
	for _, sub := range p.OpenSubpaths {
		args = append(args, "--bind-try", sub, sub)
	}
	// 只读放行子树（默认 ~/.go-code/previews）：读开、写关（ro-bind 天然两者都满足）。
	// 放在 OpenSubpaths 之后：即使前者误覆盖父目录，这里仍然把写关掉。
	for _, sub := range p.ReadOnlySubpaths {
		args = append(args, "--ro-bind-try", sub, sub)
	}
	// 密钥文件掩蔽（~/.go-code/settings.json* / keys.json*）：2026-12 用户决策 ——
	// .go-code 整体开放，只剩这两个文件。bwrap 没有 SBPL 的 regex 过滤器，只能按
	// **构造期**存在的具体文件掩蔽（掩蔽点必须存在，否则 bwrap 报错）：之后新建的
	// 备份要等下一次会话重建后端才被覆盖 —— 这是 Linux 侧的已知窄口，宁可留口也不要
	// 一个会随机启动失败的沙箱。
	args = maskPaths(args, p.SecretFiles)
	// 显式 deny 最后（用户明确拒绝的路径必须压过任何后置放行）。
	return maskPaths(args, p.explicitSensitive)
}

// maskPaths 追加掩蔽参数：存在的目录 → 私有 tmpfs；存在的文件 → /dev/null；
// 不存在 → 跳过（没有掩蔽点；见文件头「差异」）。
func maskPaths(args, paths []string) []string {
	for _, p := range paths {
		fi, err := os.Stat(p) // 跟随符号链接：掩蔽目标目录本身
		if err != nil {
			continue
		}
		if fi.IsDir() {
			args = append(args, "--tmpfs", p)
		} else {
			args = append(args, "--ro-bind", "/dev/null", p)
		}
	}
	return args
}

// probe 用目标参数跑一次 true：argv 里的挂载点不存在/内核禁止 namespace 都会在这里失败。
func (b *Bwrap) probe() error {
	trueBin, err := exec.LookPath("true")
	if err != nil {
		trueBin = "/bin/true"
	}
	ctx, cancel := context.WithTimeout(context.Background(), bwrapProbeTimeout)
	defer cancel()
	argv := append(append([]string{}, b.prefix...), trueBin)
	cmd := exec.CommandContext(ctx, b.bin, argv...)
	cmd.Env = isolatedEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if ctx.Err() != nil {
			return fmt.Errorf("探测超时: %v", ctx.Err())
		}
		if detail == "" {
			return err
		}
		return fmt.Errorf("%v（%s）", err, detail)
	}
	return nil
}

// bwrapArgv 拼出一次执行的完整 argv（bwrap 前缀 + 解释器 argv）。
func (b *Bwrap) bwrapArgv(spec ExecSpec) []string {
	argv := make([]string, 0, len(b.prefix)+3)
	argv = append(argv, b.prefix...)
	return append(argv, shellArgv(spec)...)
}

// Run 在 bubblewrap 沙箱内执行 shell 命令；语义与 NoSandbox/Seatbelt 完全对齐
// （含 ExecSpec.ExitCode/TimedOut/Canceled 结局回填）。
func (b *Bwrap) Run(ctx context.Context, spec ExecSpec) (string, error) {
	cmd := exec.Command(b.bin, b.bwrapArgv(spec)...)
	cmd.Dir = spec.Cwd
	cmd.Env = isolatedEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return runExec(ctx, cmd, spec)
}

// Start 起一个长期存活的进程（同一套策略/进程组/最小环境；stderr 继承父进程）。
func (b *Bwrap) Start(ctx context.Context, spec ExecSpec) (Process, error) {
	return startProcProcess(ctx, append([]string{b.bin}, b.bwrapArgv(spec)...), spec.Cwd, isolatedEnv())
}

// StartBackground 起一个后台常驻进程（同一套策略；stdout/stderr 合并进日志文件）。
func (b *Bwrap) StartBackground(ctx context.Context, spec ExecSpec) (BackgroundProc, error) {
	return startBackgroundProcess(ctx, append([]string{b.bin}, b.bwrapArgv(spec)...), spec.Cwd, isolatedEnv(), spec.BackgroundLog)
}
