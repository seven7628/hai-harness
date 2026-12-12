package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/seven7628/hai-harness/core"
)

// 本文件回答一个问题：**这条 shell 命令能不能与同批其他调用并发跑？**
//
// 背景（2026-12 用户报障）：「谁说 Bash 不能并发，要看具体命令」。工具级
// CanParallel=false 让同一轮里的两条 `git diff` / `ls` 也要排队；而真正的危险
// 恰恰不在「bash 这个工具」，在「这一次命令写了什么」。开源的同构做法：
// Anthropic 官方口径「只读 + 独立资源可并行，有副作用/共享状态/顺序依赖串行」；
// Codex 用读写闸 + 工具级开关，且**未声明一律独占**。我们沿用同一条保守方向，
// 只是把判定下沉到参数。
//
// 判据 = 「能否**证明**它不改变任何共享状态」。证明不了就串行。具体：
//
//  1. 出现会改变「跑什么 / 写哪里 / 什么时候跑」的构造 ⇒ 串行：
//     重定向（> <）、后台（&）、顺序（; && ||）、命令替换（$( ) ` `）、
//     分组/子 shell（( ) { }）、多行。
//     **按引号分层判定**：单引号内全是字面量（`grep -n 'func main()' .` 里的括号
//     不是子 shell）；双引号内只额外盯命令替换与参数展开（`"$(rm -rf x)"` 会被执行）。
//  2. 按 `|`、`;`、`&&`、`||`、换行切开，**每一段**都必须命中 allowlist。
//     段内顺序由 shell 自己保证（短路语义不变），并发只发生在**命令之间** ——
//     所以 `grep a && grep b` 整条是只读的；`cat x | tee y` 的右段会写盘，不算。
//  3. 程序取 basename（`/bin/ls` 与 `ls` 同权）。**未知程序一律串行** ——
//     python / node / awk / sed / xargs / sh -c 都是「能执行任意代码」的解释器，
//     它们读起来像只读，实际什么都能干。
//  4. 个别程序按参数再收一道（`find -delete/-exec`、`rg --pre`、`fd -x`、
//     `sort -o`、`git diff --output`、`tail -f` …）—— 同名程序里藏着的写入口。
//
// 刻意**不**做的：
//   - 不按「看起来危险」猜（rm/mv 已经在 allowlist 之外，不需要再加正则黑名单）；
//   - 不解析引号/转义（宁可把 `echo "a;b"` 判成串行）；
//   - 不因为「写的是不同文件」就放行写类命令 —— 那是资源键方案（下一步），
//     不是本文件能证明的事。

// CanParallelCall 实现 tools.CallParallelizer：只读管道可并行，其余独占。
func (t *BashTool) CanParallelCall(ctx context.Context, call core.ToolCall) bool {
	var a bashArgs
	if err := json.Unmarshal([]byte(call.Arguments), &a); err != nil {
		return false
	}
	// 后台命令会把进程留在身后（且立即返回），并发语义与「跑完就结束」完全不同：
	// 一律独占，别让它在并行组里跟别人抢输出/端口。
	if a.RunInBackground {
		return false
	}
	// 当前目录要参与判定：`cd <当前目录> && <只读命令>` 是我们最常见的形态
	// （工具描述本身就建议「整步放进一条命令，如 cd dir && make」），而 cd 只有在
	// **不改会话状态**（目标 == 当前目录）时才算无害。
	return parallelSafeCommand(a.Command, t.currentCwd(ctx))
}

// parallelSafeCommand 见文件头的判据。空命令 = false（没有可并行的东西）。
func parallelSafeCommand(cmd, cwd string) bool {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return false
	}
	if rest, ok := stripNoopCd(s, cwd); ok {
		s = strings.TrimSpace(rest)
		if s == "" {
			return false
		}
	}
	stripped, ok := stripHarmlessRedirects(s)
	if !ok {
		return false
	}
	s = stripped
	segs, ok := splitPipeline(s)
	if !ok {
		return false
	}
	for _, seg := range segs {
		if strings.TrimSpace(seg) == "" {
			continue // 分隔符两侧的空段（`ls;` / 行尾换行）不算命令
		}
		if !parallelSafeSegment(seg) {
			return false
		}
	}
	return true
}

// stripNoopCd 去掉开头的 `cd <字面量路径> && ` —— **仅当它不改变会话状态**
// （目标解析后与当前目录相同）。
//
// 为什么需要（自测数据）：真实会话里 92% 的 bash 命令以 `cd … && ` 开头（工具描述
// 本身就建议这么写）。不处理这层前缀，allowlist 在真机上的命中率是 0.4% —— 等于没上线。
// 但 cd 会写会话级 cwd（共享状态），所以只放行「目标就是当前目录」这一种：
// 那条 cd 是 no-op，剩下的命令才是真正被并行的那部分。
func stripNoopCd(cmd, cwd string) (string, bool) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(cmd), "cd")
	if !ok {
		return "", false
	}
	rest = strings.TrimLeft(rest, " \t")
	if rest == strings.TrimSpace(cmd)[2:] {
		// `cd` 后面没有空白（cdx 这类别的命令名），不是 cd
		return "", false
	}
	target, tail := readShellWord(rest)
	if target == "" || strings.ContainsAny(target, "$`") {
		return "", false
	}
	tail = strings.TrimSpace(tail)
	body, ok := strings.CutPrefix(tail, "&&")
	if !ok {
		return "", false // 纯 `cd X` 或 `cd X; …`：改状态/多语句，交给独占
	}
	body = strings.TrimSpace(body)
	if body == "" {
		return "", false
	}
	abs := target
	if strings.HasPrefix(abs, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			abs = filepath.Join(home, abs[2:])
		}
	}
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(cwd, abs)
	}
	if cwd == "" || filepath.Clean(abs) != filepath.Clean(cwd) {
		return "", false
	}
	return body, true
}

// readShellWord 读一个 shell 词：支持 '…' / "…" 包裹（路径含空格），否则读到空白。
// 只用于取 cd 的目标，不做完整词法分析。
func readShellWord(s string) (word, rest string) {
	if s == "" {
		return "", ""
	}
	if q := s[0]; q == '\'' || q == '"' {
		if end := strings.IndexByte(s[1:], q); end >= 0 {
			return s[1 : 1+end], s[2+end:]
		}
		return "", ""
	}
	i := 0
	for i < len(s) && s[i] != ' ' && s[i] != '\t' {
		i++
	}
	return s[:i], s[i:]
}

// sedPrintRange sed 的只读形态：`-n` + 纯数字/`$` 地址 + `p`（`sed -n '1,120p' file`）。
// 真实会话里 186/186 条 sed 调用都是这个形状；带 w/e/r 命令或 -i 的一律拒绝。
var sedPrintRange = regexp.MustCompile(`^[0-9$,+\s~]*p$`)

// sedReadOnlyArgs 只放行 `sed -n '<地址>p'`：打印行范围。
func sedReadOnlyArgs(args []string) bool {
	if len(args) < 2 {
		return false
	}
	switch args[0] {
	case "-n", "--quiet", "--silent":
	default:
		return false
	}
	if !sedPrintRange.MatchString(strings.Trim(args[1], "\"'")) {
		return false
	}
	for _, a := range args {
		if a == "-i" || strings.HasPrefix(a, "--in-place") {
			return false // 原地改写：不是只读
		}
	}
	return true
}

// stripHarmlessRedirects 去掉**无害**重定向，其余重定向一律判不安全。
//
// 为什么值得单独认（自测数据）：真实命令里 37% 带 `2>/dev/null` 或 `2>&1`
// （`… 2>/dev/null`、`… 2>&1 | head`）。它们不改工作区，但 `>` 是结构字符 ——
// 不剥掉就等于把三分之一的只读命令判成串行。
//
// 只认两种：fd 复制（`2>&1`）与丢弃到 `/dev/null`；`<` 一律不安全（输入重定向/
// heredoc 的 body 可能是脚本）。目标必须是完整词：`>/dev/nullx` 是写文件，拒绝。
//
// 细节（踩过）：fd 数字紧贴 `>` 时（`2>&1` 的 2）必须**一起**去掉，否则剩下的 `2`
// 会变成前一条命令的参数（`grep x . 2` 去搜一个叫 2 的文件）。带空格的 `2 > f`
// 里 2 是参数，不去掉。
func stripHarmlessRedirects(s string) (string, bool) {
	out := make([]byte, 0, len(s))
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			out = append(out, c)
			continue
		}
		if c == '\\' {
			out = append(out, c)
			if i+1 < len(s) {
				i++
				out = append(out, s[i])
			}
			continue
		}
		if inDouble {
			if c == '"' {
				inDouble = false
			}
			out = append(out, c)
			continue
		}
		switch c {
		case '\'':
			inSingle = true
			out = append(out, c)
		case '"':
			inDouble = true
			out = append(out, c)
		case '<':
			return "", false
		case '>':
			if i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
				d := i
				for d > 0 && s[d-1] >= '0' && s[d-1] <= '9' {
					d--
				}
				if d != 0 && s[d-1] != ' ' && s[d-1] != '\t' {
					return "", false
				}
				for len(out) > 0 && out[len(out)-1] >= '0' && out[len(out)-1] <= '9' {
					out = out[:len(out)-1]
				}
			}
			j := i + 1
			if j < len(s) && s[j] == '>' {
				j++
			}
			for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
				j++
			}
			if j < len(s) && s[j] == '&' {
				d := j + 1
				for d < len(s) && s[d] >= '0' && s[d] <= '9' {
					d++
				}
				if d == j+1 {
					return "", false
				}
				i = d - 1
				out = append(out, ' ')
				continue
			}
			if strings.HasPrefix(s[j:], "/dev/null") {
				end := j + len("/dev/null")
				if end == len(s) || isRedirectBoundary(s[end]) {
					i = end - 1
					out = append(out, ' ')
					continue
				}
			}
			return "", false
		default:
			out = append(out, c)
		}
	}
	if inSingle || inDouble {
		return "", false
	}
	return string(out), true
}

func isRedirectBoundary(c byte) bool {
	switch c {
	case ' ', '\t', '\n', ';', '|', ')':
		return true
	}
	return false
}

// splitPipeline 按**未加引号**的 `|` 切段，同时拒绝结构性构造（见文件头第 1 条）。
//
// 为什么必须看引号而不是 strings.ContainsAny：`grep -n 'func main()' .`、`git log
// --format='%h %s'` 这类命令里的括号/空格是字面量，按字符一刀切会把最常见的只读命令
// 全判成串行 —— 那就等于这个功能没上线。反过来，双引号里的 “ ` “ / `$(` / `${` 仍要
// 拒绝：它们会被 shell 求值（`"$(rm -rf x)"` 是真会跑的）。
func splitPipeline(s string) ([]string, bool) {
	var segs []string
	var cur strings.Builder
	inSingle, inDouble := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inSingle {
			if c == '\'' {
				inSingle = false
			}
			cur.WriteByte(c)
			continue
		}
		// 反斜杠转义：引号内外同理，转义后的字符是**字面量**（`\"` 不会切换引号状态，
		// `\;` 不是命令分隔符）。2026-12 自测踩到：`grep -n "Role: \"tool\""` 这种
		// 常见命令原先会被判成串行。
		if c == '\\' {
			cur.WriteByte(c)
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
			continue
		}
		if inDouble {
			switch c {
			case '"':
				inDouble = false
			case '`':
				return nil, false
			case '$':
				if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '{') {
					return nil, false
				}
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case '\'':
			inSingle = true
			cur.WriteByte(c)
		case '"':
			inDouble = true
			cur.WriteByte(c)
		case '|':
			if i+1 < len(s) && s[i+1] == '&' {
				return nil, false // `|&` 把 stderr 也接进管道，等同重定向
			}
			if i+1 < len(s) && s[i+1] == '|' {
				i++ // `||`：短路分隔符，按段处理
			}
			segs = append(segs, cur.String())
			cur.Reset()
		case ';', '\n':
			segs = append(segs, cur.String())
			cur.Reset()
		case '&':
			if i+1 < len(s) && s[i+1] == '&' {
				i++ // `&&`：短路分隔符
				segs = append(segs, cur.String())
				cur.Reset()
				continue
			}
			return nil, false // 单个 `&` = 后台
		case '<', '>', '(', ')', '{', '}', '`':
			return nil, false
		case '$':
			if i+1 < len(s) && (s[i+1] == '(' || s[i+1] == '{') {
				return nil, false
			}
			cur.WriteByte(c)
		default:
			cur.WriteByte(c)
		}
	}
	if inSingle || inDouble {
		return nil, false // 引号没闭合：说不清哪些是字面量
	}
	segs = append(segs, cur.String())
	return segs, true
}

// parallelSafeSegment 判定管道的单段：`[ENV=VAL ...] program [args...]`。
func parallelSafeSegment(seg string) bool {
	fields := strings.Fields(seg)
	if len(fields) == 0 {
		return false
	}
	i := 0
	for i < len(fields) && isEnvAssignment(fields[i]) {
		i++
	}
	if i >= len(fields) {
		return false // 只有赋值、没有命令
	}
	prog := filepath.Base(fields[i])
	args := fields[i+1:]
	rule, ok := readOnlyBashCommands[prog]
	if !ok {
		return false // 未知程序：证明不了 → 串行
	}
	return rule == nil || rule(args)
}

// isEnvAssignment 识别 `FOO=bar` 形态（`FOO=bar grep x` 是合法的只读前缀）。
func isEnvAssignment(f string) bool {
	eq := strings.IndexByte(f, '=')
	if eq <= 0 {
		return false
	}
	for i, r := range f[:eq] {
		switch {
		case r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'):
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

// readOnlyBashCommands 只读命令 allowlist（nil = 参数不限）。
//
// 入选标准只有一条：**跑起来只会读、并把结果写到 stdout/stderr**。所以：
// 文件查看/统计、文本过滤、哈希、进程与路径查询、git/go 的只读子命令在里面；
// 解释器（python/node/ruby/perl/awk/sed/sh）、包管理器、构建器、网络客户端、
// 一切写盘命令都在外面 —— 它们要么能执行任意代码，要么明确改工作区。
//
// 维护规则：加一个名字之前先回答「它有没有哪个参数会写盘 / 起进程 / 连网络」；
// 答不上来就别加（少并行一条命令，代价是毫秒；交错写一个文件，代价是一轮返工）。
var readOnlyBashCommands = map[string]func(args []string) bool{
	// 目录与文件查看
	"ls": nil, "pwd": nil, "cat": nil, "head": nil, "tail": tailArgsOK,
	"wc": nil, "stat": nil, "file": nil, "du": nil, "df": nil, "tree": noOutputFlag,
	"realpath": nil, "readlink": nil, "basename": nil, "dirname": nil, "lsattr": nil,
	// 文本/字节处理（都只写 stdout）
	"echo": nil, "printf": nil, "true": nil, "false": nil, "date": nil,
	"grep": nil, "egrep": nil, "fgrep": nil, "rg": noExecFlag, "fd": noExecFlag, "fdfind": noExecFlag,
	"find": noFindWriteAction, "diff": nil, "cmp": nil, "comm": nil, "join": nil,
	"cut": nil, "tr": nil, "sort": noOutputFlag, "uniq": nil, "nl": nil, "rev": nil,
	"sed":  sedReadOnlyArgs,
	"fold": nil, "paste": nil, "column": nil, "jq": nil,
	"xxd": nil, "hexdump": nil, "od": nil,
	// 哈希/编码
	"md5sum": nil, "shasum": nil, "sha256sum": nil, "cksum": nil, "base64": nil,
	// 环境查询
	"uname": nil, "whoami": nil, "hostname": nil, "id": nil, "printenv": nil,
	"which": nil, "ps": nil, "pgrep": nil, "uptime": nil,
	// 版本控制/构建系统的**只读**子命令（见 gitReadOnlyArgs / goReadOnlyArgs）
	"git": gitReadOnlyArgs, "go": goReadOnlyArgs,
}

// noOutputFlag 拒 `-o <file>` / `--output[=]<file>`（sort / tree / diff 一类程序里
// 藏着的写盘入口）。
func noOutputFlag(args []string) bool {
	for _, a := range args {
		switch {
		case a == "-o" || a == "--output":
			return false
		case strings.HasPrefix(a, "--output="):
			return false
		case strings.HasPrefix(a, "-o") && len(a) > 2: // -ofile
			return false
		}
	}
	return true
}

// noExecFlag 拒 `rg --pre` / `fd -x|--exec` 一类「把匹配结果交给外部程序」的参数。
// 这些参数让只读程序长出执行能力，是 allowlist 最容易被绕过的地方。
func noExecFlag(args []string) bool {
	for _, a := range args {
		switch {
		case a == "-x" || a == "-X", a == "--exec", a == "--exec-batch",
			a == "--pre", strings.HasPrefix(a, "--pre="),
			strings.HasPrefix(a, "--pre-glob"):
			return false
		}
	}
	return true
}

// noFindWriteAction 拒 find 的删除/执行/落盘动作（其余 -name/-type/-newer 都只读）。
func noFindWriteAction(args []string) bool {
	for _, a := range args {
		switch a {
		case "-delete", "-exec", "-execdir", "-ok", "-okdir",
			"-fprint", "-fprint0", "-fprintf", "-fls":
			return false
		}
	}
	return true
}

// tailArgsOK 拒 `-f/-F/--follow`（永不返回，会把并行槽位占死到超时）。
func tailArgsOK(args []string) bool {
	for _, a := range args {
		if a == "-f" || a == "-F" || strings.HasPrefix(a, "--follow") {
			return false
		}
		// 组合短选项（-nf 20 / -5f）
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a, "fF") {
			return false
		}
	}
	return true
}

// gitReadOnlyArgs 只放行 git 的**列举/查看**子命令。
//
// `-C <dir>` 等带值的全局选项先吃掉（否则 `git -C x status` 会被当成子命令 "-C"）。
// `--output` 是 git 里少数直接写文件的选项，一律拒。
func gitReadOnlyArgs(args []string) bool {
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" ||
			a == "--namespace" || a == "--exec-path":
			i += 2
			continue
		case strings.HasPrefix(a, "-"):
			i++
			continue
		}
		break
	}
	if i >= len(args) {
		return false // 只有全局选项：不并行（没有意义）
	}
	sub, rest := args[i], args[i+1:]
	for _, a := range rest {
		if a == "--output" || strings.HasPrefix(a, "--output=") {
			return false
		}
	}
	switch sub {
	case "status", "log", "diff", "show", "rev-parse", "describe", "blame", "shortlog",
		"ls-files", "ls-tree", "cat-file", "name-rev", "show-ref", "for-each-ref",
		"whatchanged", "count-objects", "grep", "version":
		return true
	case "remote":
		return len(rest) == 1 && (rest[0] == "-v" || rest[0] == "--verbose" || rest[0] == "show")
	case "stash":
		return len(rest) > 0 && (rest[0] == "list" || rest[0] == "show")
	case "tag":
		return len(rest) == 0 || (len(rest) == 1 && (rest[0] == "-l" || rest[0] == "--list"))
	case "branch":
		return branchListOnly(rest)
	case "config":
		return len(rest) > 0 && (strings.HasPrefix(rest[0], "--get") || rest[0] == "-l" || rest[0] == "--list")
	}
	return false
}

// branchListOnly `git branch` 只有「列举」形态是只读的：-d/-D/-m/-M/-c/-C/-f/-u
// 以及 --set-upstream-to 都会改 refs。
func branchListOnly(args []string) bool {
	if len(args) == 0 {
		return true
	}
	listOnly := map[string]bool{
		"-l": true, "--list": true, "-a": true, "--all": true, "-r": true, "--remotes": true,
		"-v": true, "-vv": true, "--verbose": true, "--no-color": true, "--color": true,
		"-n": true,
	}
	for _, a := range args {
		if listOnly[a] || strings.HasPrefix(a, "--color=") || strings.HasPrefix(a, "--sort=") {
			continue
		}
		return false
	}
	return true
}

// goReadOnlyArgs 只放行 go 的查询子命令。
//
// 刻意不含 build/test/run/generate/get/mod/install：它们写构建产物、改 go.mod/go.sum
// （`go test` 还会跑被测代码 —— 那已经不是「只读」了）。
func goReadOnlyArgs(args []string) bool {
	for _, a := range args {
		if a == "-o" || strings.HasPrefix(a, "-o") || strings.HasPrefix(a, "--output") {
			return false
		}
	}
	sub, rest := "", []string(nil)
	for i, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		sub, rest = a, args[i+1:]
		break
	}
	switch sub {
	case "version", "list", "doc", "help":
		return true
	case "env":
		// `go env -w/-u` 会写 go env 配置文件（改的是真实的构建环境），不是只读。
		for _, a := range rest {
			switch a {
			case "-w", "-u", "--write", "--unset":
				return false
			}
		}
		return true
	}
	return false
}
