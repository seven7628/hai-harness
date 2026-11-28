// Package sandbox 命令执行沙箱抽象：bash 工具的执行后端。
//
// 设计：Sandbox 是 bash 工具的可注入执行后端，工具本身不知道自己在沙箱里。
// nil（未注入）= NoSandbox —— 进程隔离直通执行（默认形态）：
// 独立进程组 + 最小环境白名单 + 超时杀整组，命令无法影响 agent 主进程；
// 安全实现（bwrap/firejail/Docker）在 NoSandbox 之上叠加
// 网络/目录/资源策略（全部收敛在 Run 内部）。
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// ExecSpec 一次命令执行规格。
type ExecSpec struct {
	Command string        // 原始命令行（由实现决定如何执行，如 sh -c）
	Cwd     string        // 工作目录
	Timeout time.Duration // 建议时限（<= 0 用实现默认）

	// Shell 可选：命令解释器名（"bash" / "sh"；空 = "sh"）。
	//
	// 为什么需要它：工具名是 bash，模型会写进程替换 <(…)、数组、[[ ]] 等
	// bash 专属语法；而 POSIX sh（尤其 Linux 的 dash）不支持。默认 sh 保持所有
	// 既有调用方逐字节不变；bash 工具显式设 "bash"，由实现 LookPath 探测，
	// 不可用则回退 sh（跨平台不报「找不到 bash」这种环境噪音）。
	//
	// 注意：这里只决定解释器，不改变输出/超时/进程组语义。
	Shell string
	// ExitCode/TimedOut/Canceled 可选出参：非 nil 时由实现回填命令结局（bash 工具用于把
	// 「失败/超时/取消」从纯文本升级为结构化信号）。nil = 不采集（既有调用方行为不变）。
	// Canceled 与 TimedOut 互斥：前者 = 父 ctx 被取消（用户中断/会话关闭），
	// 后者 = 时限到点。合并成一个标志会让用户中断被印成 [TIMEOUT …]（见 runExec）。
	ExitCode *int
	TimedOut *bool
	Canceled *bool

	// Stdin 可选：喂给子进程的标准输入。nil = 不接stdin（**默认，行为与本字段
	// 加入前逐字节一致**，既有实现与测试零改动）。
	//
	// 存在意义：脚本类解释器（Python / 后续的 codemode JS 运行时）需要把源码
	// 经 stdin 传入（`python -` / `node -`），而不是把源码拼进命令行 ——
	// 命令行要过 sh -c，两层转义（shell 引号/反引号/$ + 语言自身引号）任一组合
	// 都能把脚本改坏。此前本仓 run_python 因此只能「写临时文件再执行」
	//（tools/builtin/run_python.go:31-33 记录了这一限制）。
	//
	// 零值不变式是本字段的设计约束：所有现有调用方不设 Stdin，接线点只有
	// runExec 里的一个 if，行为完全不变。
	//
	// **接线点必须在 runExec**（NoSandbox/Seatbelt 共用的骨架），不能只改某一个
	// 后端的 Run：漏掉的那一侧会静默丢弃脚本源码 —— 子进程读到 EOF 当成「空脚本」
	// 跑完并返回 exit 0，调用方看到的是「成功但什么都没输出」，排查成本极高。
	// 由 TestExecSpecStdinFeedsSeatbelt 钉住（曾只接 NoSandbox）。
	Stdin io.Reader

	// OnOutput 可选：子进程的**输出增量**回调（stdout+stderr 合并，按写入顺序）。
	// nil = 不回调（**默认，行为与历史逐字节一致**）。
	//
	// 用途只有一个：宿主把「命令正在输出什么」实时给**人**看（tail -f）。它**不**改变
	// Run 的返回值语义 —— Run 仍然阻塞到子进程结束、仍返回完整输出。谁想用它给模型
	// 做增量上下文，先读 events.ToolOutput 的注释。
	//
	// 实现约束（写在这里是因为踩了就是数据竞争）：
	//   - stdout 与 stderr 各自一个拷贝协程，本回调**可能并发**调用 → 实现必须自带锁；
	//   - 本回调在拷贝协程里同步执行，**必须快速返回**（几十微秒级）；
	//     阻塞它会直接反压子进程输出，把「看日志」变成「拖慢命令」；
	//   - p 只在调用期间有效（底层缓冲会被复用）→ 需要留存就拷贝一份。
	OnOutput func(p []byte)

	// ---- 输出有界化 + 落盘（2026-11-17 新增；默认值 = 改造前行为）----

	// OutputLimit 内存里保留的字节上限（头 + 尾窗口合计）。
	// 0 = 不限（完整缓冲全部输出 = 改造前行为）。
	//
	// 为什么要有：一条输出 1 GB 的命令会把 bridge 的内存吃穿（实测 32 MB 输出
	// 要 96 MB 分配：bytes.Buffer 扩容 ~2× + String() 拷贝 1×）。而模型侧真正
	// 能看到的只有引擎截断后的 20 KB，中间那一大段从来没人看。
	// 设了上限后：内存里只留「头 + 尾」（错误信息通常在尾），中间的进落盘文件
	// 或被丢弃。
	OutputLimit int

	// OutputFile 可选：输出超过 OutputFileAfter 字节时，把**完整**输出流式写到
	// 这个文件（先写已缓冲的部分，再边跑边写）。空 = 不落盘（超窗口的中间部分丢弃）。
	//
	// 宿主用这个机制把完整输出交给模型分段读（对齐 Claude Code 的
	// <persisted-output> / OpenCode / goose 的做法）。
	OutputFile string

	// OutputHeadOnly 只要头（不要尾、不要省略标记）。
	// 脚本路径用：它的结构化 output 必须是**逐字节前缀**（脚本按顺序读），
	// 插任何标记都会污染数据。
	OutputHeadOnly bool

	// OutputFileAfter 超过多少字节才开始写 OutputFile（0 = 立即写）。
	// 低于阈值不落盘 ⇒ 避免每次命令调用都产生临时文件。
	OutputFileAfter int

	// Spilled 出参：是否真的落盘了（OutputFile 非空且输出超过 OutputFileAfter）。
	// nil = 不采集。
	Spilled *bool

	// OmittedBytes 出参：返回文本里被省略掉的字节数（中间部分）。
	// nil = 不采集。
	OmittedBytes *int64

	// TotalOutputBytes 出参：命令输出的**总**字节数（不管有没有被窗口/落盘处理）。
	// nil = 不采集。
	TotalOutputBytes *int64

	// BackgroundLog 可选：**后台模式**（StartBackground）下 stdout+stderr 的合并
	// 日志路径。空 = 不记日志（输出丢弃）—— 不推荐：模型就没有办法知道后台进程
	// 出了什么错（后台模式没有「等它结束」的那一刻可以回填结果）。
	//
	// 只对 BackgroundStarter 有意义；Run/RunArgs 忽略本字段。
	BackgroundLog string
}

// Sandbox 沙箱执行后端。
type Sandbox interface {
	// Run 执行命令并返回合并输出（stdout+stderr）。
	// 语义约定（与 bash 工具一致）：非零退出/超时不视为错误返回 ——
	// 输出与原因并入返回文本，模型可见后自行修正。
	Run(ctx context.Context, spec ExecSpec) (string, error)
}

// ShellAvailable 报告某个 shell 是否在 PATH 里（工具层据此决定是否追加
// bash 专属的管道状态 wrapper；不可用时退回 sh，不产生语法错误）。
func ShellAvailable(name string) bool {
	if strings.TrimSpace(name) == "" {
		return false
	}
	_, err := exec.LookPath(name)
	return err == nil
}

// shellArgv 组装「解释器 + -c + 命令」的 argv。
//
// 默认 sh：所有既有调用方（run_python / 插件 / 测试）行为不变。
// Shell="bash" 时探测 PATH；找不到就回退 sh（不把环境差异变成工具错误）。
// 其它 Shell 值按同一条 LookPath 规则处理，供未来后端复用。
func shellArgv(spec ExecSpec) []string {
	shell := strings.TrimSpace(spec.Shell)
	if shell == "" {
		shell = "sh"
	}
	if resolved, err := exec.LookPath(shell); err == nil {
		shell = resolved
	} else if shell != "sh" {
		shell = "sh"
	}
	return []string{shell, "-c", spec.Command}
}

// NoSandbox 进程隔离直通执行（默认形态）。
//
// 隔离措施（防命令影响 agent 主进程）：
//   - 独立进程组（Setpgid）：超时/取消时 kill 整个进程组 —— 命令 fork 的
//     孙进程一并清理，不留残留；命令信号也无法穿透到主进程
//   - 最小环境白名单（PATH/HOME/代理）：agent 进程的密钥/token 等
//     环境变量不泄漏给命令
//   - 命令在独立子进程中运行（exec 天然隔离）：主进程崩溃不受命令影响
type NoSandbox struct{}

// Run 执行 shell 命令（进程隔离语义：非零退出并入文本返回）。
func (NoSandbox) Run(ctx context.Context, spec ExecSpec) (string, error) {
	argv := shellArgv(spec)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = spec.Cwd
	cmd.Env = isolatedEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 独立进程组
	return runExec(ctx, cmd, spec)
}

// Start 起一个**长期存活**的进程（协议由调用方定；见 Process）。
//
// 与 Run 的差别：Run 等进程结束并返回合并输出；Start 只负责把进程拉起来并把管道
// 交给调用方 ⇒ 常驻转换器（省掉每次重新 import 依赖）这类用法才成立。
//
// 与 Run 一样的隔离：独立进程组 + 最小环境白名单（密钥/token 不泄漏给子进程）。
func (NoSandbox) Start(ctx context.Context, spec ExecSpec) (Process, error) {
	return startProcProcess(ctx, shellArgv(spec), spec.Cwd, isolatedEnv())
}

// RunArgs 以 argv 形式执行外部命令（不经 sh -c），复用 runExec 的既有语义：
// 独立进程组 + 超时/取消杀整组（含孙进程）+ 输出合并 + 结局回填。
//
// 为什么需要它（R08d）：soffice 的参数里带 `-env:UserInstallation=file://<profile>`，
// profile 路径来自临时目录（可能含空格/中文）。拼 `sh -c` 要过两层转义（shell 引号 +
// LibreOffice 自己的 file URL 解析），argv 直传没有这一层 —— 而**进程纪律不另写一套**：
// kill(-pgid) 的升级、有界等待、部分输出说明全在 runExec 里，这里只是换了个启动方式。
//
// 不用 exec.CommandContext 的原因与 NoSandbox.Run 相同：CommandContext 在 ctx 结束时
// 只杀**父 pid**，留下 soffice.bin 孤儿并占住 profile；runExec 的 cctx 分支杀整组，
// 才是这里「必须可取消」的真实实现（00-conventions §1.4 的意图，不是那一行的字面形态）。
func RunArgs(ctx context.Context, bin string, args []string, spec ExecSpec) (string, error) {
	cmd := exec.Command(bin, args...)
	cmd.Dir = spec.Cwd
	cmd.Env = isolatedEnv()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 独立进程组
	return runExec(ctx, cmd, spec)
}

// backendSelector 运行期按选择器切换执行后端：会话状态（如权限模式）动态变化时
// 无需重建工具/loop，每次 Run 重新选择。picker 必须并发安全（多会话共享同名 loop
// 的后端时可能被并行调用）。
type backendSelector struct {
	pick func() Sandbox
}

// Run 每次调用经 pick 选择后端执行；pick 返回 nil → NoSandbox 直通兜底。
func (b backendSelector) Run(ctx context.Context, spec ExecSpec) (string, error) {
	sb := b.pick()
	if sb == nil {
		sb = NoSandbox{}
	}
	return sb.Run(ctx, spec)
}

// WithBackendSelector 按运行期选择器包装 Sandbox（如按会话权限模式切换
// 沙箱/直通）。pick 每次 Run 调用且需并发安全。
func WithBackendSelector(pick func() Sandbox) Sandbox {
	return backendSelector{pick: pick}
}

// 取消/超时路径的时间预算（C8，2026-09-18）。为什么这三个常量缺一不可 —— 事故机制：
// cmd.Stdout/cmd.Stderr 是 io.Writer（&out）⇒ os/exec 会建 os.Pipe + 拷贝协程，Wait()
// 只有在**管道写端全部关闭**后才返回（栈顶 os/exec.(*Cmd).awaitGoroutines ← Wait）。
// 而 kill(-pgid) 会漏掉与 kill 并发的 fork 子进程（逃逸机制见
// seatbelt_cancel_darwin_test.go 中 killGroupByTag 的说明）：逃逸者握着写端 ⇒
// Wait() 永不返回 ⇒ 旧代码的 `<-done` 无限阻塞 ⇒ runExec 不返回。实测挂起 602s，
// 且挂住的正是超时/取消路径 —— 上层超时救不了（上层也在等 runExec 返回）。
//
//	waitDelayAfterKill = 3s
//	  子进程退出后管道仍开着时，只再等这么久，之后由 Go 强制关掉管道让 Wait() 返回
//	  （Go 1.20+ 的 Cmd.WaitDelay）。这是「管道被逃逸后代占着」的**根治**手段：把旧
//	  行为「无限期等管道 EOF」换成「有界等待 + 截断」。注意其计时器起算点是
//	  「Wait 观察到子进程已退出」或「绑定的 ctx 结束」；本包的 cmd 由 exec.Command
//	  创建（未绑 ctx）⇒ 子进程自己**不退出**时 WaitDelay 不生效 —— 所以下面两层预算
//	  是必需的兜底，不是冗余。
//	killWaitBudget = 4s
//	  首次 kill(-pgid) 之后等命令结束的预算（> WaitDelay：正常有逃逸者时 WaitDelay
//	  先到、命令在预算内结束、不触发升级；无逃逸者时命令立刻结束，取消路径不额外变慢）。
//	killEscalationWait = 2s
//	  升级（再杀组 + 杀 pid）后**最后**一个预算，用完即带部分输出返回。
//
// 不变量（本文件唯一的硬保证）：runExec 必定在
// timeout + killWaitBudget + killEscalationWait 内返回；正常取消/超时的实际返回时间
// ≈ timeout + WaitDelay（有逃逸者持管道）或 ≈ timeout（无逃逸者）。
const (
	waitDelayAfterKill = 3 * time.Second
	killWaitBudget     = 4 * time.Second
	killEscalationWait = 2 * time.Second
	// killFailedMark 极端分支（升级后命令仍未结束）在返回文本里的专属标记：调用方/审计
	// 据此区分「已杀干净」与「可能还有逃逸后代在跑，返回的是部分输出」。
	killFailedMark = "[KILL FAILED — descendant may still be running]"
)

// runExec 命令执行公共骨架（NoSandbox / Seatbelt 共用）：独立进程组 + 超时/取消
// 杀整组（含孙进程），非零退出/超时原因并入返回文本不视为错误（bash 工具语义）。
// 命令结局（退出码/超时/取消）经 spec.ExitCode/spec.TimedOut/spec.Canceled 可选回填
// （nil = 不采集）。
// 时限语义（别让调用方自叠快照定时器——promote 后台任务要求「动态解除时限」）：
//   - timeout < 0 → 不限时：仅随 ctx 取消（bash 命令被 promote 为后台后不设时限）；
//   - timeout == 0 且 ctx 已有 deadline → 跟随 ctx（引擎 liftableTimeout 管理，
//     中途 Lift 后 deadline 消失、Done 不再因时限关闭 → 命令自然跑完）；
//   - 否则以 timeout 兜底（<=0 → 默认 30s）。
func runExec(ctx context.Context, cmd *exec.Cmd, spec ExecSpec) (string, error) {
	timeout := spec.Timeout
	var cctx context.Context
	var cancel context.CancelFunc
	switch {
	case timeout < 0:
		cctx, cancel = context.WithCancel(ctx) // 不限时：随显式取消/会话 ctx
	case timeout == 0:
		if _, ok := ctx.Deadline(); ok {
			cctx = ctx // 调用方已设时限：跟随 ctx（lift 可动态解除）
		} else {
			timeout = 30 * time.Second
			cctx, cancel = context.WithTimeout(ctx, timeout)
		}
	default:
		cctx, cancel = context.WithTimeout(ctx, timeout)
	}
	if cancel != nil {
		defer cancel()
	}

	// 输出走有界缓冲：极端分支会在 cmd.Wait 的拷贝协程仍在往管道读/写时取部分
	// 输出，无锁会构成数据竞争（见 outputBuffer 注释）。
	out := newOutputBuffer(spec.OutputLimit, spec.OutputFile, spec.OutputFileAfter, spec.OutputHeadOnly)
	defer func() {
		// 收尾顺序：先关落盘文件（调用方随后可安全读它），再回填出参。
		out.finish()
		if spec.Spilled != nil {
			*spec.Spilled = out.didSpill()
		}
		if spec.OmittedBytes != nil {
			*spec.OmittedBytes = out.omittedBytes()
		}
		if spec.TotalOutputBytes != nil {
			*spec.TotalOutputBytes = out.totalBytes()
		}
	}()
	// 输出接线：默认（OnOutput == nil）就是历史行为 —— 两条流直接写同一个缓冲区。
	// 有 OnOutput 时先落缓冲（最终结果仍以缓冲区为准），再把**同一批字节**喂给回调。
	// 为什么用 writerFunc 而不是包一层 TeeWriter：TeeWriter 会引入第二条写路径的锁序
	// 问题，而这里只需要「写完之后顺带通知一下」。
	writeStdout := io.Writer(out)
	writeStderr := io.Writer(out)
	if spec.OnOutput != nil {
		hook := writerFunc(func(p []byte) (int, error) {
			n, err := out.Write(p)
			if n > 0 {
				spec.OnOutput(p[:n])
			}
			return n, err
		})
		writeStdout, writeStderr = hook, hook
	}
	cmd.Stdout = writeStdout
	cmd.Stderr = writeStderr
	// ExecSpec.Stdin 的统一接线点（两个后端共用本骨架）：nil = 不碰 cmd.Stdin
	// （os/exec 把子进程 stdin 接到 /dev/null，即本字段加入前的行为）。
	if spec.Stdin != nil {
		cmd.Stdin = spec.Stdin
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// 管道挂起的根治（见上面常量注释的 waitDelayAfterKill）：Start 成功后设置。
	cmd.WaitDelay = waitDelayAfterKill
	// 执行作用域登记（应用关闭时收掉在飞的组 ⇒ 我们不留下孤儿）。
	// 组长 pid == pgid（Setpgid）⇒ 登记表里的 pid 可直接用于 kill(-pid)。
	registerLiveGroup(cmd.Process.Pid)
	defer unregisterLiveGroup(cmd.Process.Pid)
	// cgroup v2 兜底（Linux 专属；不可用就静默降级）：把子进程放进我们的 cgroup
	// ⇒ 它的后代继承 ⇒ 应用退出时一次 cgroup.kill 连 setsid 逃逸者也一起收
	// （进程组杀够不着的那一类）。
	cgroupAttach(cmd.Process.Pid)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		// 命令结束 ⇒ **收掉它留下的进程组**（执行作用域收尾）。
		//
		// 改造前这里直接返回 ⇒ 一条 `cmd &` 成功结束后，它 fork 的后台进程
		// 就地变孤儿（PPID=1、继续烧 CPU）—— 本机 100 个孤儿 Chrome 的成因。
		// 语义对齐 systemd 的 KillMode=control-group（默认「不留残余」）。
		//
		// 异步执行（不拖慢返回）：收组只投递信号就返回，宽限期在后台协程里。
		// 后台常驻进程（run_in_background）走的是**另一个进程组** ⇒ 不受影响。
		reapProcGroup(cmd.Process.Pid)
		// ErrWaitDelay：进程**已成功退出**，只是输出管道被进程组外的后代占着（Go 仅在
		// 进程成功退出时返回它，见 os/exec.Cmd.Wait 文档）。旧行为是无限期等管道 EOF
		// —— 那正是本事故机制的一半；现在改成「有界等待 + 明说输出可能被截断」：
		// 不得把成功命令印成失败（ExitCode 仍取真实的 0）。
		if errors.Is(err, exec.ErrWaitDelay) {
			if spec.ExitCode != nil {
				*spec.ExitCode = 0
			}
			return fmt.Sprintf("%s\n[exit: 0；%v —— 输出可能被进程组外的后代截断]", strings.TrimSpace(out.String()), err), nil
		}
		if err != nil {
			// 非零退出：输出与原因并入文本（模型可见后自行修正）。
			// 结局回填：*exec.ExitError 给出真实退出码；被信号杀死时 ExitCode() == -1，
			// 照实回填（调用方据此判定失败）。
			if spec.ExitCode != nil {
				code := -1
				var ee *exec.ExitError
				if errors.As(err, &ee) && ee.ProcessState != nil {
					code = ee.ProcessState.ExitCode()
				}
				*spec.ExitCode = code
			}
			return fmt.Sprintf("%s\n[exit: %v]", strings.TrimSpace(out.String()), err), nil
		}
		if spec.ExitCode != nil {
			*spec.ExitCode = 0
		}
		return out.String(), nil
	case <-cctx.Done():
		// 超时/取消：杀整个进程组（含孙进程），再等待收集输出。
		// 结局回填：TimedOut/Canceled + ExitCode=-1 —— 返回的是**部分输出**且命令未完成，
		// 调用方必须据此把它判为失败（否则模型会把截断的中间结果当完整结果）。
		// 超时与取消必须分开（cctx.Err()）：context.Canceled = 父 ctx 被取消
		//（用户中断 / 会话关闭 / 后台任务被中断）；DeadlineExceeded = 时限到点。
		// 两者对模型是不同的事实（前者不是命令的问题，也不该建议「调大 timeout」）。
		// 注意 timeout < 0（后台不限时）时 cctx 由 context.WithCancel 派生 → 取消即
		// Canceled；ctx 自身带 deadline 的情形仍归 DeadlineExceeded。
		//
		// 有界性（唯一不变量）：本分支必定在 killWaitBudget + killEscalationWait 内返回，
		// 即 runExec 最坏返回时间 = timeout + 4s + 2s（见文件头常量注释）。旧代码在这里
		// `_ = syscall.Kill(...)` 吞掉杀进程错误、紧接着 `<-done` **无任何上界** ——
		// 逃逸后代持着管道写端时 Wait 永不返回 ⇒ runExec 永久挂起（实测 602s）。
		firstErr := killProcGroup(cmd.Process.Pid)
		o := awaitExit(done, killWaitBudget, killEscalationWait, func() error {
			// 升级：再杀一次组（单次 kill(-pgid) 会漏掉与 kill 并发的 fork 子进程，也
			// 漏掉已换组的后代）+ 直接杀 pid。
			return escalateKill(cmd.Process.Pid, cmd.Process)
		})
		note := ""
		if o.Escalated {
			note += fmt.Sprintf("\n[kill: 杀组后 %v 命令仍未结束 → 已升级（再杀组 + 杀 pid）]", killWaitBudget)
		}
		if o.Failed {
			note += "\n" + killFailedMark + "：已带部分输出返回，不在此处等待"
		}
		if why := killErrNote(firstErr, o.EscErr); why != "" {
			note += " " + why
		}
		if spec.Canceled != nil {
			*spec.Canceled = cctx.Err() == context.Canceled
		}
		if spec.TimedOut != nil {
			*spec.TimedOut = cctx.Err() == context.DeadlineExceeded
		}
		if spec.ExitCode != nil {
			*spec.ExitCode = -1
		}
		return fmt.Sprintf("%s\n[exit: %v]%s", strings.TrimSpace(out.String()), cctx.Err(), note), nil
	}
}

// killProcGroup 杀命令的整个进程组。包级变量 = 测试注入点（kill_bound_test.go 的
// 「组杀失败 → 升级」用例）；生产路径恒为 killGroup。
var killProcGroup = killGroup

// killGroup 杀 pid 所在进程组：先 kill(-pid, SIGKILL)（整组，含命令 fork 的孙进程），
// 失败再回退 kill(pid, SIGKILL)（pgid 已不存在 / 该 pid 不是组长这类 ESRCH 情形的兜底）。
// 返回 nil = 至少一刀投递成功；非 nil = 目标可能还活着，错误里带两刀各自的真实原因
// （errors.Is(err, syscall.ESRCH) 可判「本来就不存在」）。旧代码是 `_ =` 吞错：杀失败
// 无人知晓，紧接着就是无限等 Wait —— 禁止再出现吞错。
func killGroup(pid int) error { return killGroupWith(syscall.Kill, pid) }

// killGroupWith killGroup 的可注入形态（kill 生产值 = syscall.Kill）：纯函数，便于
// 不依赖真实进程验证「组杀失败 → 回退杀 pid」的升级路径。
func killGroupWith(kill func(pid int, sig syscall.Signal) error, pid int) error {
	if pid <= 0 {
		return fmt.Errorf("sandbox: 拒绝杀非法 pid %d", pid)
	}
	gerr := kill(-pid, syscall.SIGKILL)
	if gerr == nil {
		return nil
	}
	if perr := kill(pid, syscall.SIGKILL); perr != nil {
		return fmt.Errorf("kill(-%d): %w; kill(%d): %w", pid, gerr, pid, perr)
	}
	return nil
}

// killOutcome awaitExit 的结果。
type killOutcome struct {
	Escalated bool  // 首次预算内没等到命令结束 → 走过升级分支
	Failed    bool  // 升级后仍未结束：调用方必须带部分输出返回（不得再等）
	EscErr    error // 升级分支杀进程的错误（nil = 无错或只有「已不存在」这类无害错）
}

// awaitExit 用**有界**时间等命令结束（done = cmd.Wait 的结果通道）：budget 内就绪 →
// 直接返回；否则调 escalate()（升级杀进程）后再等 grant；仍不就绪 → Failed=true，由
// 调用方带部分输出返回。
// 不变量：本函数必定在 budget + grant 内返回 —— 旧代码在对应位置 `<-done` 没有任何
// 上界，这正是 2026-09-18 那次 602s 挂起的直接落点。
func awaitExit(done <-chan error, budget, grant time.Duration, escalate func() error) killOutcome {
	select {
	case <-done:
		return killOutcome{}
	case <-time.After(budget):
	}
	escErr := escalate()
	select {
	case <-done:
		return killOutcome{Escalated: true, EscErr: escErr}
	case <-time.After(grant):
		return killOutcome{Escalated: true, Failed: true, EscErr: escErr}
	}
}

// escalateKill 升级杀法：再杀一次进程组 + 直接杀 pid（组杀会漏掉与 kill 并发的 fork
// 子进程，也会漏掉已 setsid 换组的后代）。「组/进程已不存在」不算错误（命令可能刚好在
// 这之间自己退出了）—— 但其余错误一律上报，不吞。
func escalateKill(pid int, proc *os.Process) error {
	var errs []error
	if err := killProcGroup(pid); err != nil && !errors.Is(err, syscall.ESRCH) {
		errs = append(errs, err)
	}
	if err := proc.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// killErrNote 把杀进程失败的原因格式化成一行可审计文本；「已不存在/已回收」不算失败
// （返回空串）—— 那只是命令恰好自己退出了，不是杀失败。
func killErrNote(errs ...error) string {
	var msgs []string
	for _, err := range errs {
		if err == nil || errors.Is(err, syscall.ESRCH) || errors.Is(err, os.ErrProcessDone) {
			continue
		}
		msgs = append(msgs, err.Error())
	}
	if len(msgs) == 0 {
		return ""
	}
	return "(" + strings.Join(msgs, "; ") + ")"
}

// writerFunc 把函数当 io.Writer 用（os/exec 输出接线需要）。
// 并发安全的输出缓冲见 output.go 的 outputBuffer（极端分支会在 cmd.Wait 的
// 拷贝协程**仍在读写输出管道**的同时取部分输出 —— 无锁会构成数据竞争）。
type writerFunc func(p []byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// isolatedEnv 最小环境白名单：PATH/HOME/LANG/TERM/TMPDIR + 代理变量。
// agent 进程的全部其他环境变量（可能含密钥/token）不传给命令。
func isolatedEnv() []string {
	// 容量一次给足（5 个固定项 + 6 个代理变量 + 1 个执行标记）：append 扩容会**整体拷贝**，
	// 实测原来 3 次分配 / 1128 B ⇒ 改成 1 次分配 / 约 640 B（第 4 轮爬山第 9 步）。
	env := make([]string, 0, 12)
	env = append(env,
		"PATH="+os.Getenv("PATH"),
		"HOME="+os.Getenv("HOME"),
		"LANG=C.UTF-8",
		"TERM=dumb",
		// 显式 TMPDIR=/tmp（沙箱内外统一）：无 TMPDIR 时 mktemp/go build/python tempfile
		// 等无法生产临时文件（2026-08-17 用户反馈"无法访问 /tmp"）。也不继承 agent 的
		// TMPDIR —— macOS 默认 /var/folders/... 在 Seatbelt 沙箱内未放行写 → EPERM。
		// /tmp 在 NoSandbox 全局可写、Seatbelt 已放行 file-write*（见 seatbelt_darwin.go）。
		"TMPDIR=/tmp",
		// 执行标记（逃逸者兜底的认领依据；见 orphan.go）：后代继承它 ⇒ setsid /
		// 双重 fork 逃出去的进程仍带标记 ⇒ 清扫器能认领并收掉它。
		execIDEnvVar+"="+newExecID(),
	)
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}
