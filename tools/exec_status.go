package tools

import (
	"context"
	"fmt"
	"path/filepath"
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
	pipeline []int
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
func pipelineFailure(cmd string, statuses []int) (bool, string) {
	stages := LastPipelineStages(cmd)
	if len(statuses) == 0 || len(stages) != len(statuses) {
		return false, ""
	}
	for i, code := range statuses {
		if code == 0 {
			continue
		}
		if code == 1 && benignStage(stages[i]) {
			continue
		}
		prog := stageProgram(stages[i])
		return true, fmt.Sprintf("\n[exit: pipeline stage %d (%s) exited %d; overall exit %d]",
			i+1, prog, code, statuses[len(statuses)-1])
	}
	return false, ""
}

// stageProgram 取管道单段的程序名（跳过 env 赋值 / time / command 前缀）。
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
	return filepath.Base(strings.Trim(fields[0], `"'`))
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
	segs = append(segs, cmd[start:])
	for i := len(segs) - 1; i >= 0; i-- {
		if s := strings.TrimSpace(segs[i]); s != "" {
			return s
		}
	}
	return ""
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
