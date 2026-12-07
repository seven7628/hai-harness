package sandbox

import (
	"path/filepath"
	"strings"
)

// defaultSensitivePaths 敏感**目录**默认清单（相对 home）：沙箱内强制 deny 读写。
//
// 空 —— 2026-12 用户决策：~/.go-code 整体开放（见 harnesscfg 包头的理由：把整棵目录
// 挡在沙箱外，直接后果是"一条 ls 撞上拦截，然后卡在放行审批上"）。仍然 deny 的只剩
// 两个密钥文件，判据与名单只在 harnesscfg 一处（defaultSecretRegex / SecretPaths）。
//
// 目录本身仍然是**可写**的（defaultOpenSubpaths 里那一项）：受管 Python 运行时要写
// venv/__pycache__、会话与事件日志要写盘。用户仍可通过 settings 的
// sandbox.sensitive_paths 加回任意目录（WithSensitivePaths），那条路径按 subtree deny
// 处理，且显式 deny 优先（见 profile.go 的 filterExplicitDenied）。
var defaultSensitivePaths = []string{}

// defaultOpenSubpaths 默认的**读+写**放行子树（相对 home）。
//
// 现在只有一项：配置目录本身（~/.go-code）。它不是"从敏感 deny 里重开"（那层已经没有
// 了，见 defaultSensitivePaths），而是**写授权**：home 默认只读（HomeWrite 才可写），
// 而受管运行时（~/.go-code/runtime/python 的 venv ＋ __pycache__）、会话/事件日志、
// plugins、memory 都要求命令能写。少了这一条，沙箱内跑 venv python 会直接崩
// （`Fatal Python error: init_import_site`，2026-09 实测）—— 而 2026-12 的真链路测试
// （refextract_real_test / readOnlyConvertSandbox）把它重新暴露出来。
//
// 密钥文件（settings.json* / keys.json*）由 SecretRegex 在**最后**再 deny 一次，
// 所以这里放开整棵目录不会把密钥打开。
var defaultOpenSubpaths = []string{".go-code"}

// defaultReadOnlyOpenSubpaths 读放行、写拒绝的子树（机制见 profile.go）。
//
// 默认空：2026-12 用户决策把 ~/.go-code 整体开放，previews（预览缓存）也不再"读开写关"
// —— 此前只读的理由是防伪造预览，属于"目录级过滤"，与本次决策冲突。
var defaultReadOnlyOpenSubpaths = []string{}

// deviceReadPaths / deviceWritePaths 常规 shell 运行必需设备白名单（2026-08-28 误伤修复）。
// 实测：bash 进程替换 <(...) 读 /dev/fd/N —— brew.sh 等脚本依赖，缺省默认全拒会直接
// EPERM（`brew --version` 都跑不起来）；/dev/stdin|out|err 是 /dev/fd/* 的符号链接，
// subpath /dev/fd 一并覆盖。/dev/null、urandom/random（openssl/python os.urandom 等）、
// zero、tty 为解释器/工具链常见依赖，虽由 system.sb 兜底放行，仍显式声明（自文档化、
// 防 system.sb 版本漂移）。只放行白名单设备，不放开 /dev 全局（防裸盘 /dev/disk* 读取外泄）。
var deviceReadPaths = []string{
	"/dev/fd",
	"/dev/null",
	"/dev/urandom",
	"/dev/random",
	"/dev/zero",
	"/dev/tty",
}

var deviceWritePaths = []string{
	"/dev/fd", // 写 /dev/fd/1|2 = stdout/stderr（如 `echo x > /dev/stderr`）
	"/dev/null",
	"/dev/tty",
}

// systemReadPaths macOS 系统/工具链运行必需路径：bash/python/git/npm 解释器+动态库、
// CA 证书/时区、homebrew 工具。只读（file-read*）；写权限仅限 workspace + 临时目录。
// brew/conda 路径各用户不同 → 策略运行时注入，不硬编码；toolchain 兼容优先（用户决策：
// 不做二进制白名单）。
var systemReadPaths = []string{
	"/System/Library",
	"/System/Volumes/Preboot/Cryptexes/App/System",
	"/Library",
	"/usr",
	"/bin",
	"/sbin",
	"/opt/homebrew",
	"/opt/local",
	"/Applications",
	// /var /tmp /etc 是 /private/* 符号链接；内核按 syscall 传入的字面路径检查，
	// 故双份放行（程序可能传任一种形态）。
	"/private/tmp",
	"/private/var",
	"/private/etc",
	"/private/var/run",
	"/tmp",
	"/var",
	"/etc",
	"/Volumes",
}

// Seatbelt macOS sandbox-exec（Seatbelt）执行后端。
//
// 强制访问控制，非虚拟机/非 chroot：只拦截本进程（及其后代）的系统调用，
// 进程仍跑在本机用户与本机内核；主 Agent 进程不进沙箱，只罩 shell 命令。
type Seatbelt struct {
	Workspace string   // 允许读写的根
	Home      string   // 允许读；WriteHome=true 时允许写（用户级包安装：pip/npm/go/cargo）
	Sensitive []string // 强制 deny file-read*/file-write* 的绝对路径（默认 = home 下 defaultSensitivePaths + options）
	HomeWrite bool     // 允许写入 home（用户级包安装放行）；敏感路径仍 deny-write 兜底
	// OpenSubpaths 敏感 deny 中的放行子树（绝对路径，策略里置于 deny 之后重开）：
	// 默认 = home 下 defaultOpenSubpaths（受管插件目录 + 受管运行时目录）。用户经
	// WithSensitivePaths 显式 deny 命中放行子树（相等或父目录）时剔除 —— 显式 deny
	// 意图优先。
	OpenSubpaths []string
	// ReadOnlySubpaths 只读放行子树（绝对路径）：allow file-read* + 末尾 deny file-write*。
	// 默认 = home 下 defaultReadOnlyOpenSubpaths（预览产物缓存）。与 OpenSubpaths 不相交。
	ReadOnlySubpaths []string
	Policy           string // 编译好的 SBPL 策略（NewSeatbelt 构造时生成并探测）

	noProbe       bool     // WithNoProbe：跳过构造期探测（测试/CI）
	userSensitive []string // WithSensitivePaths 注入的显式敏感路径（相对 home 或绝对；构造期归一）
	// explicitSensitive 归一化后的**显式**敏感路径（默认 .go-code 不在内）。
	// 用途：在策略末尾（所有 allow 之后）再 deny 一次 —— 显式 deny 必须压过
	// 任何后置的 allow（OpenSubpaths 可能整棵重开，见 buildPolicy）。
	explicitSensitive []string
	openExtra         []string // WithOpenSubpaths 注入的额外放行子树（绝对路径；构造期归一）
	readOnlyExtra     []string // WithReadOnlyPaths 注入的只读子树（读放行、写不放行）

	// SecretRegex 只 deny 读写的**密钥文件**（POSIX 正则，绝对路径锚定）。
	// 默认由 harnesscfg.SecretPathRegex 生成：~/.go-code/settings.json* / keys.json*
	// （备份一并覆盖）。2026-12 用户决策：.go-code 整体开放，只留这两个文件。
	// 策略里**最后**发：任何后置 allow（home 可写、carve-out、readOnlyExtra）都不能
	// 把它重新打开。
	SecretRegex string
	// SecretFiles 与 SecretRegex 同一判据的具体路径（当前存在的），供按挂载掩蔽的
	// 后端（bubblewrap 用 --ro-bind /dev/null）使用 —— 掩蔽点必须存在。
	SecretFiles []string
}

// 构造选项类型定义在 profile.go（Option + 兼容别名 SeatbeltOption）。

// WithSensitivePaths 追加敏感 deny 路径（绝对路径，或相对 home 的子路径）。
// 显式 deny 命中默认放行子树（defaultOpenSubpaths）时该放行被剔除。
func WithSensitivePaths(paths []string) SeatbeltOption {
	return func(s *Seatbelt) {
		for _, p := range paths {
			if p != "" {
				s.userSensitive = append(s.userSensitive, p)
			}
		}
	}
}

// WithHomeWrite 允许写入 home 目录（用户级包安装：pip user-site、npm/nvm、~/go、
// ~/.cargo、~/.gem 等）。风险权衡：home 可写后，持久化安全交给
//  1. bash 静态高危命令拦截（rm -rf 家目录/根、sudo、磁盘操作、curl|sh 等）
//  2. Sensitive 路径强制 deny 读+写（用户配置的 .ssh/.aws 等目录）+ 密钥文件 deny
//     （~/.go-code/settings.json / keys.json，见 harnesscfg）不受 home 放宽影响
//  3. WithRelease 放行门（命中拦截时需用户确认才绕过沙箱重跑）
func WithHomeWrite() SeatbeltOption {
	return func(s *Seatbelt) { s.HomeWrite = true }
}

// WithOpenSubpaths 在敏感 deny 之后**重开**指定子树（读+写）。
//
// 用途：工作区本身就位于某个敏感路径之下时（Agent Hub 的智能体 home 在
// ~/.go-code/hub/agents/<id>，而 ~/.go-code 因含 settings/密钥被整段 deny），
// 不重开的话智能体连自己的 home 都读不了写不了 —— 沙箱会把正常功能一起关掉。
// SBPL 后规则胜，所以这些 allow 必须排在 deny 之后（buildPolicy 已保证）。
// 与 WithSensitivePaths 冲突时显式 deny 优先（构造期剔除）。
func WithOpenSubpaths(paths ...string) SeatbeltOption {
	return func(s *Seatbelt) {
		for _, p := range paths {
			if p != "" {
				s.openExtra = append(s.openExtra, p)
			}
		}
	}
}

// WithReadOnlyPaths 追加**只读**放行子树：file-read* 放行，file-write* 不放行。
//
// 用途：Agent Hub 的 tools.bash_roots —— 智能体能看用户指定的额外目录（如
// ~/hai-workspaces），但不能改（要改就派任务给工作区会话，§6.3.1）。
func WithReadOnlyPaths(paths ...string) SeatbeltOption {
	return func(s *Seatbelt) {
		for _, p := range paths {
			if p != "" {
				s.readOnlyExtra = append(s.readOnlyExtra, p)
			}
		}
	}
}

// WithNoProbe 跳过构造期策略探测（测试/CI；生产保留探测防 SIGABRT 静默）。
func WithNoProbe() SeatbeltOption {
	return func(s *Seatbelt) { s.noProbe = true }
}

// resolveHome 解析为绝对路径：相对路径按 home 展开。
func resolveHome(home, p string) string {
	// "~" / "~/x" 按 home 展开：配置里写 "~/data" 是常见写法，旧实现会拼成
	// "$HOME/~/data" 静默失效（P1-01 复核发现）。
	if p == "~" {
		return filepath.Clean(home)
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(home, p)
}

// resolveRealPath 归一化到真实路径（EvalSymlinks）。seatbelt 按 VFS 解析后的真实
// vnode 路径检查过滤条件 —— /var fold → /private/var，字面符号链接路径匹配不上。
// 路径不存在时回退字面（如新工作区尚未建目录、.kube 尚未存在）。
func resolveRealPath(p string) string {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real
	}
	return p
}

// seatbeltBlockMarkers 沙箱拦截标记（后端无关：Seatbelt 与 bubblewrap 共用）。
//
// Seatbelt 拒绝访问返回 EPERM(1)，与普通程序错误码一样 —— 只能靠 stderr 关键字
// 区分「业务代码报错」还是「被沙箱拦截」。中英文都收录：中文 macOS 把 EPERM
// 本地化为「操作不被允许」「权限被拒绝」，只匹配英文会漏判 → 放行门不触发 →
// 命令静默失败（实测 hdiutil 报中文即如此）。
//
// Linux（bubblewrap）补 "Read-only file system"：掩蔽策略下写只读路径返回
// EROFS，与 EPERM 一样只是普通 errno。**刻意不收 "Permission denied"/EACCES**：
// 那是业务命令最常见的错误（文件模式、git 权限、测试失败），收进来会让放行门
// 频繁误弹。读敏感路径在 bwrap 下是空目录/ENOENT，本来就不会命中标记。
var seatbeltBlockMarkers = []string{
	"Operation not permitted",
	"Read-only file system",
	"deny file-",
	"deny network-",
	"操作不被允许",
	"权限被拒绝",
}

// IsSeatbeltBlocked 探测输出是否含沙箱拦截标记。
func IsSeatbeltBlocked(out string) bool {
	for _, m := range seatbeltBlockMarkers {
		if strings.Contains(out, m) {
			return true
		}
	}
	return false
}
