package tools

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// ExecSink 单次调用的命令执行结局收集槽（每次调用独立，放 ctx；与 ImageSink 同范式，
// 理由见 tools/types.go:70-77：工具实例在注册表里共享，并行批下暂存字段会张冠李戴）。
type ExecSink struct {
	mu       sync.Mutex
	set      bool
	cmd      string
	cwd      string
	exitCode int
	timedOut bool
	canceled bool
	// pipeline 管道各阶段退出码（bash 工具 wrapper 采集；nil = 没有管道/未采集）。
	// 多语句命令时 = 最后一条语句的分段状态（兼容旧调用方；逐条状态见 pipelineRecords）。
	pipeline []int
	// pipelineRecords 逐语句的管道结局（bash 多语句采集；单语句时一条）。
	pipelineRecords []PipelineRecord
	// exitAsResult 非零退出是**命令结果**而非工具调用失败（见 SetExitAsResult）。
	exitAsResult bool
}

// SetExit 由命令类工具在 Call 内调用（命令结束后一次）。
// timedOut 与 canceled 互斥（见 sandbox.ExecSpec.Canceled）：前者 = 时限到点，
// 后者 = 父 ctx 被取消（用户中断/会话关闭）；两者都必须判失败（输出是部分输出）。
func (s *ExecSink) SetExit(cmd string, exitCode int, timedOut, canceled bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.set, s.cmd, s.exitCode, s.timedOut, s.canceled = true, cmd, exitCode, timedOut, canceled
	s.mu.Unlock()
}

// SetExitAsResult 标记「退出码是命令结果，不是工具调用失败」。
//
// bash 工具会设它：bash 的契约是「执行命令并返回输出 + 退出码」—— git merge 冲突（1）、
// go build 失败（1）、grep 无匹配（1）都是**命令的结果**，工具本身已经完成了该做的事。
// 把它们标成 IsError 会让模型以为工具坏了/要换调用方式，也会让 UI 把一次正常调用
// 画成错误；退出码仍在 ExecStatus 与输出文本里（`[exit: …]`），信息不丢。
//
// codemode **不设**：脚本进程非零退出通常意味着这次编排没有兑现（见 codemode/bridge.go
// writeExecStatus 的注释），那是工具调用失败。
func (s *ExecSink) SetExitAsResult(v bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.exitAsResult = v
	s.mu.Unlock()
}

// ExitAsResult 读取「退出码是否只是命令结果」（默认 false）。
func (s *ExecSink) ExitAsResult() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.exitAsResult
}

// PipelineRecord 一条顶层语句的管道结局（bash 逐语句采集）。
type PipelineRecord struct {
	Index    int    // 语句下标（原命令按 ; / 换行切分的序号，0 起）
	Command  string // 该语句文本（说明文案点名用）
	ExitCode int    // 该语句的 $?
	Statuses []int  // 该语句结束时的 PIPESTATUS
}

// SetPipelineRecords 记录**逐语句**的管道结局（与 SetPipeline 二选一）。
//
// 为什么需要：PIPESTATUS 只在命令末尾可读，一条 `a | b; c | d` 的末尾状态属于
// 最后一条语句；bash 工具在每条语句后插桩采集（见 builtin/bash_pipeline.go），
// 这里把逐条结果交给引擎，由引擎逐条生成说明。同时把 pipeline 设为最后一条的
// 状态，旧调用方（benignNonZeroExit 等）行为不变。
func (s *ExecSink) SetPipelineRecords(recs []PipelineRecord) {
	if s == nil || len(recs) == 0 {
		return
	}
	s.mu.Lock()
	s.pipelineRecords = append([]PipelineRecord(nil), recs...)
	s.pipeline = append([]int(nil), recs[len(recs)-1].Statuses...)
	s.mu.Unlock()
}

// PipelineRecords 读取逐语句结局（nil = 未采集/非 bash）。
func (s *ExecSink) PipelineRecords() []PipelineRecord {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]PipelineRecord(nil), s.pipelineRecords...)
}

// SetPipeline 记录管道各阶段的退出码（命令结束后一次；nil = 无管道/未采集）。
// 与 SetExit 分开：只有真正识别到管道并采集成功的调用才有值，非管道命令保持 nil。
func (s *ExecSink) SetPipeline(statuses []int) {
	if s == nil || len(statuses) == 0 {
		return
	}
	s.mu.Lock()
	s.pipeline = append([]int(nil), statuses...)
	s.mu.Unlock()
}

// Pipeline 读取管道各阶段退出码（无管道/未采集 = nil）。
func (s *ExecSink) Pipeline() []int {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int(nil), s.pipeline...)
}

// SetCwd 上报命令的实际工作目录（bash 的 cd 解析之后；其他工具可不上报）。
// 与 SetExit 分开而不是加参数：cwd 是**归属增强**，缺失时归属退回纯时间窗口，
// 不能让非 bash 工具被迫传一个它们没有的值。
func (s *ExecSink) SetCwd(cwd string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cwd = cwd
	s.mu.Unlock()
}

// Cwd 读取命令的实际工作目录（未上报 = 空）。
func (s *ExecSink) Cwd() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cwd
}

// Exit 读取（engine 在 Call 返回后读取）。ok=false 表示该工具未上报（非命令类）。
func (s *ExecSink) Exit() (cmd string, exitCode int, timedOut, canceled, ok bool) {
	if s == nil {
		return "", 0, false, false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmd, s.exitCode, s.timedOut, s.canceled, s.set
}

type execSinkKey struct{}

func WithExecSink(ctx context.Context, s *ExecSink) context.Context {
	return context.WithValue(ctx, execSinkKey{}, s)
}

// ExecSinkFrom 取出本次调用的执行结局槽；未注入（直接调用/单测）返回 nil（nil 安全）。
func ExecSinkFrom(ctx context.Context) *ExecSink {
	s, _ := ctx.Value(execSinkKey{}).(*ExecSink)
	return s
}

// benignNonZeroExit 判断「非零退出是正常结果」的命令：退出码 1 对这些命令表示
// 「无匹配 / 有差异 / 未找到」而非失败（grep 无匹配、diff 有差异、test 为假、
// which 没找到）。只豁免 1：exit 2 对 grep 是真实错误，exit 1 对 go build 是
// 编译失败——都必须判为失败。
//
// 2026-11 扩展（真实日志驱动）：
//   - 不再只看**第一个** token：`echo … && grep …`、`cd … && grep …` 的最后一段
//     才是退出码来源；
//   - 支持 `git diff --exit-code/--quiet`、`git grep` 这类「1 = 有差异/无匹配」；
//   - 有管道状态时按**每一段**判定：`go test | tail` 的 go 段失败必须报错，
//     `grep | head` 的 grep 段 1 是良性；
//   - 输出里出现 `No such file` / `command not found` 等硬错误时不豁免——
//     `cd 缺失 && grep` 的 exit 1 不是 grep 的“无匹配”。
func benignNonZeroExit(cmd string, exitCode int, output string, pipeline []int) bool {
	if exitCode != 1 {
		return false
	}
	if hasHardCommandError(output) {
		return false
	}
	stages := LastPipelineStages(cmd)
	if len(pipeline) > 0 && len(stages) == len(pipeline) {
		nonzero := false
		for i, code := range pipeline {
			if code == 0 {
				continue
			}
			nonzero = true
			if !benignStage(stages[i]) {
				return false
			}
		}
		return nonzero
	}
	// 没有逐段状态：按 shell 语义只看最后一段（`a | b` 的退出码是 b）。
	last := lastCommandSegment(cmd)
	if idx := lastTopLevelPipe(last); idx >= 0 {
		last = last[idx+1:]
	}
	return benignStage(last)
}

// pipelineFailure 判断管道里是否有**非良性**阶段失败，并生成给模型看的一行说明。
//
// 与 benignNonZeroExit 的分工：本函数看每一段（PIPESTATUS），解决
// `go test | tail` 整体 exit 0 的漏报；benignNonZeroExit 处理整体 exit 1 的
// 豁免（`go test | grep` 的 grep 无匹配）。
//
// **作用域**：PIPESTATUS 是 bash 的单个全局值，命令结束时只剩**最后一条**顶层
// 管道的各段退出码 —— 前面的语句（`a | b; c | d` 的 `a | b`）拿不到。所以：
// **不判 IsError**：这里只产出给模型看的说明。命令的退出码/段退出码是**结果**，
// 不是「工具调用失败」——是否把调用画成错误由 ExecSink.ExitAsResult 决定（bash 设 true）。
//
//   - 说明里写清失败段 + 整体退出码的**来源段**（`overall exit 0 (tail)`），
//     否则 `git merge | tail` 的 "stage 1 (git)" 在一串 git 命令里有歧义；
//   - 命令含多条管道时补一句「只检查了最后一条」，读者知道前面的失败不会被报。
//
// 为什么不逐条语句插桩：那会在语句之间插入命令，改变 `$?`/`PIPESTATUS` 的可见值
// （用户写 `false; echo $?` 会突然变成 0）。宁可少报一条，不能改命令语义。
func pipelineFailure(cmd string, statuses []int) (bool, string) {
	return pipelineFailureMsg(cmd, statuses, "")
}

// pipelineFailureMsg 同 pipelineFailure，prefix 用于多语句命令点名（`statement 2: `）。
func pipelineFailureMsg(cmd string, statuses []int, prefix string) (bool, string) {
	stages := LastPipelineStages(cmd)
	// 单条命令（非管道语句）不产生「pipeline stage」说明：多语句采集里每条语句
	// 都会上报一段状态，非管道语句的 PIPESTATUS 只有 [exit]，不是管道失败。
	if len(statuses) == 0 || len(stages) < 2 || len(stages) != len(statuses) {
		return false, ""
	}
	// `! a | b`：整体状态被取反，段状态不能当失败（否则 `! false | head` 会误报）。
	if len(stages[0]) > 0 && strings.HasPrefix(strings.TrimSpace(stages[0]), "!") {
		fields := strings.Fields(strings.TrimSpace(stages[0]))
		if len(fields) > 0 && fields[0] == "!" {
			return false, ""
		}
	}
	last := len(statuses) - 1
	for i, code := range statuses {
		if code == 0 {
			continue
		}
		if code == 1 && benignStage(stages[i]) {
			continue
		}
		// 归因歧义：最后一根管道被**同段数的前置管道**用 &&/|| 保护时，PIPESTATUS
		// 可能来自前置那根（它失败 ⇒ 短路 ⇒ 最后一根没跑）。这时不报程序名 ——
		// 「乱记一个错的失败段」比「说不知道」更糟（用户 2026-11 要求）。
		if pipelineAttributionAmbiguous(cmd, len(stages)) {
			return true, fmt.Sprintf("\n[exit: %spipeline failed (stage exit codes %s; overall exit %d); stage name omitted: a preceding &&/|| pipeline may be the source",
				prefix, joinInts(statuses), statuses[last]) + "]"
		}
		msg := fmt.Sprintf("\n[exit: %spipeline stage %d (%s) exited %d; overall exit %d (%s)",
			prefix, i+1, stageProgram(stages[i]), code, statuses[last], stageProgram(stages[last]))
		if pipelinesInCommand(cmd) > 1 {
			msg += "; only the last top-level pipeline was inspected"
		}
		return true, msg + "]"
	}
	return false, ""
}

// pipelineAttributionAmbiguous 判断最后一根管道的分段状态是否可能来自前置管道。
//
// 判据（宁少报、不误报）：
//   - 只看**最后一个顶层语句**（`;`/换行之后），语句之前的管道不参与 —— 它们
//     执行完就被后面的语句覆盖了；
//   - 语句内按顶层 &&/|| 切成链段；最后一链段是目标管道；
//   - 链段里任一**前置**段含同段数的管道 ⇒ 它失败时目标段不会执行，PIPESTATUS
//     却是它的 ⇒ 无法归因，返回 true。
//
// 例：`git merge | tail` 前面的 `echo`（无管道）不构成歧义；
// `git status | head && git merge | tail` 两段都是 2 段管道 ⇒ 歧义。
func pipelineAttributionAmbiguous(cmd string, stages int) bool {
	if stages < 2 {
		return false
	}
	stmt := lastStatement(cmd)
	segs := chainSegments(stmt)
	lastNonEmpty := -1
	for i, seg := range segs {
		if strings.TrimSpace(seg) != "" {
			lastNonEmpty = i
		}
	}
	for i := 0; i < lastNonEmpty; i++ {
		if pipelineStageCount(segs[i]) == stages {
			return true
		}
	}
	return false
}

// pipelineStageCount 段内顶层单 | 的段数（0 = 不是管道）。
func pipelineStageCount(seg string) int {
	parts := splitTopLevel(seg, '|')
	n := 0
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			n++
		}
	}
	if n <= 1 {
		return 0
	}
	return n
}

// lastStatement 最后一个顶层语句（只按 ; / 换行切，不切 &&/||）。
func lastStatement(cmd string) string {
	segs := splitStatements(cmd)
	for i := len(segs) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(segs[i]); s != "" {
			return s
		}
	}
	return ""
}

// splitStatements 按顶层 ; / 换行切（引号感知）。
func splitStatements(cmd string) []string {
	var out []string
	start := 0
	inS, inD := false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case c == '\\' && !inS:
			i++
		case c == '\'' && !inD:
			inS = !inS
		case c == '"' && !inS:
			inD = !inD
		case !inS && !inD && (c == ';' || c == '\n'):
			out = append(out, cmd[start:i])
			start = i + 1
		}
	}
	return append(out, cmd[start:])
}

// chainSegments 按顶层 && / || 切链段（引号感知）。
func chainSegments(stmt string) []string {
	var out []string
	start := 0
	inS, inD := false, false
	for i := 0; i < len(stmt); i++ {
		c := stmt[i]
		switch {
		case c == '\\' && !inS:
			i++
		case c == '\'' && !inD:
			inS = !inS
		case c == '"' && !inS:
			inD = !inD
		case !inS && !inD && c == '&' && i+1 < len(stmt) && stmt[i+1] == '&':
			out = append(out, stmt[start:i])
			i++
			start = i + 1
		case !inS && !inD && c == '|' && i+1 < len(stmt) && stmt[i+1] == '|':
			out = append(out, stmt[start:i])
			i++
			start = i + 1
		}
	}
	return append(out, stmt[start:])
}

// joinInts 用空格拼退出码数组（说明文案用）。
func joinInts(xs []int) string {
	parts := make([]string, len(xs))
	for i, x := range xs {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, " ")
}

// subcommandPrograms 「程序名 + 子命令」才能区分是哪条命令的 CLI。
//
// 为什么需要：`git status | head; git merge | tail` 两条管道的第一段都是
// `git`，只报 "stage 1 (git)" 读者无法判断是哪一条。这些 CLI 的第二个 token
// 是子命令（git merge / go test / npm run），拼上就没有歧义；grep/cat 这类
// 第二个 token 是参数，拼上反而误导（"grep TODO"）。
var subcommandPrograms = map[string]bool{
	"git": true, "go": true, "npm": true, "pnpm": true, "yarn": true, "bun": true,
	"cargo": true, "rustup": true, "docker": true, "kubectl": true, "helm": true,
	"gh": true, "dotnet": true, "swift": true, "xcodebuild": true, "gradle": true,
	"mvn": true, "terraform": true, "make": true,
}

// stageProgram 取管道单段的程序名（跳过 env 赋值 / time / command 前缀）；
// 已知 CLI 再带一个子命令（`git merge`、`go test`）。
func stageProgram(stage string) string {
	fields := strings.Fields(strings.TrimSpace(stage))
	for len(fields) > 0 {
		f := fields[0]
		if (strings.Contains(f, "=") && !strings.HasPrefix(f, "-")) || f == "time" || f == "command" || f == "env" {
			fields = fields[1:]
			continue
		}
		break
	}
	if len(fields) == 0 {
		return "?"
	}
	prog := filepath.Base(strings.Trim(fields[0], `"'`))
	if subcommandPrograms[prog] && len(fields) > 1 {
		if sub := fields[1]; isSubcommandToken(sub) {
			return prog + " " + sub
		}
	}
	return prog
}

// isSubcommandToken 子命令形态：字母开头、只含字母/数字/:_-（排除 flag、路径、通配）。
func isSubcommandToken(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == ':' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

// hasHardCommandError 输出里出现“命令本身没跑起来/路径不存在”的硬错误时，
// 不允许把 exit 1 当成 grep 的“无匹配”。只匹配错误行，避免把 grep 结果正文误判。
func hasHardCommandError(output string) bool {
	for _, line := range strings.Split(output, "\n") {
		l := strings.ToLower(line)
		if strings.Contains(l, "no such file or directory") ||
			strings.Contains(l, "command not found") ||
			strings.Contains(l, "permission denied") ||
			strings.Contains(l, "operation not permitted") ||
			strings.Contains(l, "syntax error") ||
			strings.Contains(l, "fatal:") ||
			strings.HasPrefix(l, "cd: ") {
			return true
		}
	}
	return false
}

// benignStage 判断管道中的单段程序：exit 1 是否表示“正常结果”。
func benignStage(stage string) bool {
	fields := strings.Fields(strings.TrimSpace(stage))
	// 跳过环境变量赋值 / 前缀词（time、command、env）。
	for len(fields) > 0 {
		f := fields[0]
		if strings.Contains(f, "=") && !strings.HasPrefix(f, "-") {
			fields = fields[1:]
			continue
		}
		if f == "command" && len(fields) > 1 && fields[1] == "-v" {
			return true // command -v 没找到 = exit 1，正常查询结果
		}
		if f == "time" || f == "command" || f == "env" {
			fields = fields[1:]
			continue
		}
		break
	}
	if len(fields) == 0 {
		return false
	}
	prog := filepath.Base(strings.Trim(fields[0], `"'`))
	switch prog {
	case "grep", "egrep", "fgrep", "rg", "rgrep", "diff", "cmp", "test", "[", "[[":
		return true
	case "pgrep", "lsof", "which":
		return true
	case "git":
		return benignGit(fields[1:])
	}
	return false
}

// benignGit git 的 exit 1 语义：diff 有差异 / grep 无匹配。
// --exit-code / --quiet / --no-index 都可能是“有差异”，grep 无匹配也是 1；
// 其它 git 子命令的 1 不豁免（如 show 失败、rev-parse 失败需要模型看到）。
func benignGit(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "diff", "grep":
		return true
	}
	return false
}

// LastPipelineStages 取命令**最后一个顶层命令段**的管道各段命令文本（含参数）。
// 只做词法级切分（引号内的分隔符不切），足够把 PIPESTATUS 映射到程序名；
// 结构不匹配时调用方会放弃逐段判定，退回 exit code 语义。
func LastPipelineStages(cmd string) []string {
	last := lastCommandSegment(cmd)
	if strings.TrimSpace(last) == "" {
		return nil
	}
	parts := splitTopLevel(last, '|')
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		// 跳过 || 产生的空段（splitTopLevel 只在单 | 处切）。
		if p == "" {
			continue
		}
		out = append(out, p)
	}
	return out
}

// lastCommandSegment 取顶层 && / || / ; / 换行之后的最后一段（引号感知）。
func lastCommandSegment(cmd string) string {
	segs := commandSegments(cmd)
	for i := len(segs) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(segs[i]); s != "" {
			return s
		}
	}
	return ""
}

// commandSegments 按顶层 && / || / ; / 换行切段（引号感知）。
func commandSegments(cmd string) []string {
	var segs []string
	start := 0
	inS, inD := false, false
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case c == '\\' && !inS:
			i++ // 跳过转义对
		case c == '\'' && !inD:
			inS = !inS
		case c == '"' && !inS:
			inD = !inD
		case !inS && !inD && (c == ';' || c == '\n'):
			segs = append(segs, cmd[start:i])
			start = i + 1
		case !inS && !inD && c == '&' && i+1 < len(cmd) && cmd[i+1] == '&':
			segs = append(segs, cmd[start:i])
			i++
			start = i + 1
		case !inS && !inD && c == '|' && i+1 < len(cmd) && cmd[i+1] == '|':
			segs = append(segs, cmd[start:i])
			i++
			start = i + 1
		}
	}
	return append(segs, cmd[start:])
}

// pipelinesInCommand 统计含顶层单 | 的语句条数（只用于说明「检查了哪一条」）。
func pipelinesInCommand(cmd string) int {
	n := 0
	for _, seg := range commandSegments(cmd) {
		if lastTopLevelPipe(seg) >= 0 {
			n++
		}
	}
	return n
}

// lastTopLevelPipe 返回最后一个顶层单 | 的位置（-1 = 没有）；|| 不算。
func lastTopLevelPipe(s string) int {
	inS, inD := false, false
	last := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && !inS:
			i++
		case c == '\'' && !inD:
			inS = !inS
		case c == '"' && !inS:
			inD = !inD
		case !inS && !inD && c == '|':
			if i+1 < len(s) && s[i+1] == '|' {
				i++
				continue
			}
			if i > 0 && s[i-1] == '|' {
				continue
			}
			last = i
		}
	}
	return last
}

// splitTopLevel 按顶层分隔符切分（引号感知；单 | 支持）。
func splitTopLevel(s string, sep byte) []string {
	var out []string
	start := 0
	inS, inD := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\\' && !inS:
			i++
		case c == '\'' && !inD:
			inS = !inS
		case c == '"' && !inS:
			inD = !inD
		case !inS && !inD && c == sep:
			if sep == '|' && ((i+1 < len(s) && s[i+1] == '|') || (i > 0 && s[i-1] == '|')) {
				continue
			}
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}
