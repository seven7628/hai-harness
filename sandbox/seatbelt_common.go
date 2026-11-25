package sandbox

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// defaultSensitivePaths 敏感路径默认清单（相对 home）：沙箱内强制 deny 读写。
//
// 编码场景采用 allow-by-default：home、SSH、Git credential helper、云 SDK、
// 包管理器缓存和 Keychain 默认可用，避免沙箱阻断正常开发工作流（git push、
// go mod、npm、cargo、云 CLI 等）。这里只保护 go-code 自身的配置和密钥；
// 用户若需要完全宿主等价行为，可通过 sandbox.mode=none 关闭 Seatbelt。
var defaultSensitivePaths = []string{
	".go-code", // go-code 配置：settings.json（可能含 api_key）/ keys.json
}

// defaultOpenSubpaths 敏感 deny 中的受管放行子树（相对 home，SBPL 后规则胜 ——
// 策略里置于敏感 deny 之后精确重开）。三个子树都是「受管 + 只含公开内容」：
//
//   - .go-code/plugins：受管插件目录安装 Browser Use 等组件
//     （chrome-devtools-mcp 的 node_modules / config / profile），安装、调试与日志
//     排查都要求沙箱内可读写，否则 MCP Browser Use 不可用。
//   - .go-code/runtime：受管 Python 运行时（venv + requirements.lock，见 runtime 包）。
//     不放行则沙箱内跑 venv python 直接崩（2026-09 实测）：
//     `Fatal Python error: init_import_site: Failed to import the site module`
//     —— .go-code 的 deny 罩住了运行时目录，site 模块加载失败。写权限同样必需
//     （解释器要写 __pycache__）。该目录只含解释器与 PyPI 公开库，无任何密钥。
//
// 注意：文件工具侧（tools/builtin.denyHarnessConfigPath 及其同语义副本）必须同步
// 放行同样的子树，否则「沙箱能跑但文件工具读写不了」两边行为不一致。
// .go-code 其余（settings.json 明文密钥 / sessions / events 历史）仍保持 deny 读写。
var defaultOpenSubpaths = []string{
	".go-code/plugins",
	".go-code/runtime",
	// .go-code/memory：Project Memory 目录（官方 auto memory）。官方形态是模型用
	// **标准文件工具**读写记忆，没有记忆专用工具（技术方案 §1）；不放行则 bash 侧
	// 写不了记忆，与文件工具侧行为不一致。该子树下只有记忆文件（0600），无密钥。
	".go-code/memory",
}

// defaultReadOnlyOpenSubpaths 敏感 deny 中**只读**放行的受管子树（相对 home）。
//
// 与 defaultOpenSubpaths 的差别是写：策略里先 allow file-read*，再用
// `(deny file-write* (subpath ...))` 收尾（SBPL 后规则胜）关掉写 —— 读要开、写要关，
// 否则「放行」等于把这条路径交给 shell 任意改写。
//
// .go-code/previews：预览产物缓存（R08a，conversion 服务的内容寻址目录）。
//   - 必须能读：office 预览的面板渲染走 file_preview 读 html_path
//     （bridge 的 resolveWorkspacePath 复用 denyHarnessConfigPath，不放行就
//     「转换成功但读不回」）；
//   - 必须不能写：缓存条目 = 「这份文档的预览」。能写 = 模型可以把 index.html 换成
//     任意 HTML，用户看到的是**看起来属于这份文档**的伪造内容。缓存键是内容哈希、
//     模型算得出来，所以「难猜」不是防线，只读才是。
//   - 不放 .go-code/runtime 下：那份子树属于受管 Python 运行时，升级/重装会整目录替换。
var defaultReadOnlyOpenSubpaths = []string{".go-code/previews"}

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

	// ArtifactsRoot 全局产物库根（WithArtifactsRoot；构造期归一为真实路径）。
	// 非空时策略里追加「整根读 + 整根写 + 版本库内部 deny-write」。空 = 不碰
	// （Hub 智能体 / 插件的沙箱不传，保持既有边界）。
	ArtifactsRoot  string
	artifactRootIn string // WithArtifactsRoot 的原始输入（相对 home 或绝对；构造期归一）
}

// —— 全局产物库（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1）——
//
// 项目会话的 bash/python 必须能改产物**源码**（<root>/<slug>/），但**不能**改版本库
// 内部：索引/清单/内容寻址 blob 是 store 的唯一事实源，模型绕过 tools 闸直接写盘会让
// 版本哈希与索引漂移（旧实现用 <ws>/.artifacts 只读挡住，迁移后那一条已失效）。
//
// 为什么是「整根读写 + 内部 deny」而不是「逐 slug 放行」：slug 是动态的（Agent 每次
// 建产物都会新增），策略在会话开始时就编译好了；逐 slug 放行会让"刚建的 slug 不可写"。
// 反过来把艺术目录写死成 deny 更稳：新版本目录天然落在 art_* 正则里。
var (
	// 版本库里的**文件**（字面量 deny-write）：索引、日志、锁。
	artifactStoreDenyFiles = []string{"index.json", "index.journal", "LOCK"}
	// 版本库里的**内部目录**（subpath deny-write）：内容寻址 blob / 路径索引 /
	// 草稿区 / 导出缓存。exports 也 deny：导出是 store 写的产物，不是模型的编辑区。
	artifactStoreDenyDirs = []string{"idx", "blobs", "scratch", "exports"}
)

// DefaultArtifactsRoot 全局产物库根的默认口径，与 bridge 的
// artifacts.DefaultGlobalRoot() 同源：$HAI_ARTIFACTS_DIR 优先，否则 $HOME/.go-code/artifacts。
//
// 装配方（Phase 2 的 bridge）应当把它传给 WithArtifactsRoot；测试可改 HOME/环境变量
// 把它隔离到临时目录。空 HOME 且无环境变量时回空串（调用方据此不加规则）。
func DefaultArtifactsRoot() string {
	if v := strings.TrimSpace(os.Getenv("HAI_ARTIFACTS_DIR")); v != "" {
		if abs, err := filepath.Abs(v); err == nil {
			return abs
		}
		return filepath.Clean(v)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, ".go-code", "artifacts")
}

// WithArtifactsRoot 项目会话专用：把全局产物库根纳入策略。
//
// 效果（策略顺序见 buildPolicy）：
//   - <root> 整棵 file-read* + file-write* 放行（它通常在 ~/.go-code 的敏感 deny 之下，
//     必须后置重开，否则 Agent 读不到自己刚写的源码）；
//   - 版本库内部 deny-write：index.json / index.journal / LOCK（字面量）、
//     idx / blobs / scratch / exports（subpath）、art_* 版本目录（正则）。
//
// 只给**项目会话**传：Hub 智能体/插件的沙箱沿用既有边界，不获得全局写。
// 与 WithSensitivePaths 冲突时显式 deny 优先（构造期剔除，整根不加任何放行）。
func WithArtifactsRoot(root string) SeatbeltOption {
	return func(s *Seatbelt) {
		if strings.TrimSpace(root) != "" {
			s.artifactRootIn = root
		}
	}
}

// artifactStoreWriteDenyRegex 版本库内部的「按名」写拒绝：art_<id> 版本目录与
// index.json/index.journal 的临时/备份变体（store 原子写用的是 rename，临时文件名
// 带后缀，只 deny 字面量会漏掉它们）。
//
// 用正则而不是枚举：art_* 目录在会话开始后才会被创建（发布新版本），枚举必然过期。
// 正则语法按 seatbelt 实测的口径写 —— 支持 `+`/`()`/`?`/`^`/`$`，**不支持** `{m,n}`
// 量词（实测 `art_[a-z0-9]{1,64}` 静默不匹配，见 2026-11-24 的探测）。
func artifactStoreWriteDenyRegex(root string) string {
	return `^` + regexp.QuoteMeta(root) + `/(art_[A-Za-z0-9]+(/.*)?|index\.(json|journal)(\..*)?|LOCK(\..*)?)$`
}

// SeatbeltOption 构造选项。
type SeatbeltOption func(*Seatbelt)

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
//  2. Sensitive 路径强制 deny 读+写（.ssh/.aws/.go-code 等私钥/凭证目录不受 home 放宽影响）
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

// seatbeltBlockMarkers 沙箱拦截标记。Seatbelt 拒绝访问返回 EPERM(1)，与普通程序
// 错误码一样 —— 只能靠 stderr 关键字区分「业务代码报错」还是「被沙箱拦截」。
// 中英文都收录：中文 macOS 把 EPERM 本地化为「操作不被允许」「权限被拒绝」，
// 只匹配英文会漏判 → 放行门不触发 → 命令静默失败（实测 hdiutil 报中文即如此）。
var seatbeltBlockMarkers = []string{
	"Operation not permitted",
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
