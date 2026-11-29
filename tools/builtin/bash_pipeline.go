package builtin

// Bash 管道状态采集（2026-11）。
//
// 目标：不改变命令的**控制流/退出码**语义（不强行 pipefail），但把每一段管道的
// 退出码带回来。这样 `go test … | tail` 的 go test 失败不会被 tail 的 0 吞掉；
// `grep … | head` 里 grep 的 1（无匹配）仍按良性处理。
//
// 两种形态：
//   - **单语句**：原命令后面追加一段 wrapper，执行完读 `$?`/`PIPESTATUS`；
//   - **多语句（; / 换行分隔，且通过安全门）**：每条语句后面插入一小段采集
//     `__hai_sN_ec=$? __hai_sN_ps="${PIPESTATUS[*]}"; (exit "$__hai_sN_ec")`
//     —— 用子 shell 把 `$?` 恢复成原值，所以下一条语句看到的 `$?` 与未插桩时
//     一致；**代价**是 `${PIPESTATUS[@]}` 会被这行采集覆盖（极少数脚本会读它）。
//     每条语句的状态最后一起打印成私标行，BashTool 剥掉后逐条上报。
//
// 安全门（任一命中 ⇒ 退回单语句形态，绝不改写）：
// heredoc、行继续（`\\` 换行 / 行首行尾的 | &&）、注释 `#`、子 shell/分组/数组
// （`(` `)` `{` `}` 反引号）、`;;`、复合命令关键字（if/for/while/case/function…）。
// 这些结构里的 `;`/换行不是语句边界，插桩会改变语义。

import (
	"strconv"
	"strings"

	"github.com/seven7628/hai-harness/sandbox"
	"github.com/seven7628/hai-harness/tools"
)

const pipelineStatusMarker = "__HAI_PIPELINE_STATUS__="

// pipelineRecord 一条语句的采集结果（Index = splitStatements 的下标，0 起）。
type pipelineRecord struct {
	Index    int
	Exit     int
	Statuses []int
}

// wrapPipelineForStatus 给含管道的命令追加 PIPESTATUS 采集 wrapper。
// ok=false = 不追加（无管道 / bash 不可用 / 后台 / heredoc / 行继续）。
func wrapPipelineForStatus(cmd string) (string, bool) {
	if !sandbox.ShellAvailable("bash") {
		return cmd, false
	}
	if !hasTopLevelPipe(cmd) {
		return cmd, false
	}
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || strings.HasSuffix(trimmed, "&") || strings.HasSuffix(trimmed, "\\") {
		return cmd, false
	}
	// heredoc 的正文可能包含 |，追加 wrapper 可能被当成正文；跳过（这类命令
	// 通常不是 build/test 管道，退出码本身仍可用）。
	if strings.Contains(cmd, "<<") {
		return cmd, false
	}
	if instrumentableStatements(cmd) {
		return instrumentStatements(cmd)
	}
	var b strings.Builder
	b.WriteString(cmd)
	if !strings.HasSuffix(cmd, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(`__hai_ec=$? __hai_ps=("${PIPESTATUS[@]}")`)
	b.WriteByte('\n')
	b.WriteString(`printf '\n` + pipelineStatusMarker + `%s;%s;%s\n' 0 "$__hai_ec" "${__hai_ps[*]}"`)
	b.WriteByte('\n')
	b.WriteString(`exit "$__hai_ec"`)
	return b.String(), true
}

// instrumentableStatements 命令是否属于「可以逐语句插桩」的安全子集。
//
// 判定偏保守：拿不准就 false（退回单语句采集，行为与改造前一致）。
func instrumentableStatements(cmd string) bool {
	if strings.Contains(cmd, "\\\n") { // 行继续
		return false
	}
	if strings.Contains(cmd, "#") { // 注释：`#` 后的 `;` 不是语句边界
		return false
	}
	stripped := stripShellLiterals(cmd)
	// 子 shell / 分组 / 数组 / 命令替换 / 反引号（stripShellLiterals 保留 $(…)）。
	if strings.ContainsAny(stripped, "(){}`") {
		return false
	}
	if strings.Contains(stripped, ";;") { // case 的项分隔
		return false
	}
	if hasContinuationNewline(stripped) {
		return false
	}
	// 用户自己开了 xtrace / errexit：插桩语句会出现在 trace 里，或在 `(exit N)`
	// 还原退出码时触发 errexit —— 一律退回单次 wrapper（保守）。
	for _, bad := range []string{
		"set -e", "set -o errexit", "set -x", "set -o xtrace",
	} {
		if strings.Contains(stripped, bad) {
			return false
		}
	}
	stmts := splitStatements(cmd)
	n := 0
	for _, st := range stmts {
		if strings.TrimSpace(st) == "" {
			continue
		}
		// 复合命令只在**语句开头**是保留字（`echo done` 的 done 只是参数）。
		// 只要任何一段以保留字开头 ⇒ 这些 `;` 不是语句边界，放弃插桩。
		if hasCompoundKeywordPrefix(st) {
			return false
		}
		// 用户定义的 DEBUG/其他 trap 会作用到我们插入的采集语句上。
		if firstShellWord(st) == "trap" {
			return false
		}
		n++
	}
	return n >= 2
}

// hasCompoundKeywordPrefix 语句（trim 后）是否以 shell 复合命令保留字开头。
//
// 覆盖 `if …; then …; fi` / `for …; do …; done` / `case …; esac` 被 `;` 切开后
// 的每一段：`if`/`then`/`fi`/`for`/`do`/`done`/`case`/`esac`/`else`/`elif`/
// `while`/`until`/`select`/`function`/`coproc`/`in`。
func hasCompoundKeywordPrefix(stmt string) bool {
	switch firstShellWord(stmt) {
	case "if", "then", "elif", "else", "fi", "for", "do", "done", "while", "until",
		"case", "esac", "function", "select", "coproc", "in", "time":
		return true
	}
	return false
}

// firstShellWord 语句（trim 后）的第一个单词（字母/数字/下划线）。
func firstShellWord(stmt string) string {
	s := strings.TrimSpace(stmt)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return s[:i]
	}
	return s
}

// hasContinuationNewline 行尾是 | && \，或下一行以 | && 开头 ⇒ 换行不是语句边界。
func hasContinuationNewline(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '\n' {
			continue
		}
		j := i - 1
		for j >= 0 && (s[j] == ' ' || s[j] == '\t') {
			j--
		}
		if j >= 0 && (s[j] == '|' || s[j] == '&' || s[j] == '\\') {
			return true
		}
		k := i + 1
		for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
			k++
		}
		if k < len(s) && (s[k] == '|' || s[k] == '&') {
			return true
		}
	}
	return false
}

// splitStatements 按顶层 ; / 换行切语句（引号感知，转义对跳过）。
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

// instrumentStatements 逐语句插桩：语句 + 采集 + `$?` 恢复，最后统一打印私标。
//
// 采集行是**单个简单命令的两个赋值**（展开发生在执行前 ⇒ `$?` 与 PIPESTATUS
// 同时正确），随后 `(exit "$ec")` 把 `$?` 还原 —— 下一条语句看到的退出码与
// 未插桩时完全一致。
func instrumentStatements(cmd string) (string, bool) {
	stmts := splitStatements(cmd)
	var b strings.Builder
	var idxs []int
	for i, st := range stmts {
		if strings.TrimSpace(st) == "" {
			continue
		}
		b.WriteString(st)
		b.WriteByte('\n')
		n := strconv.Itoa(i)
		b.WriteString("__hai_s" + n + `_ec=$? __hai_s` + n + `_ps="${PIPESTATUS[*]}"; (exit "$__hai_s` + n + `_ec")`)
		b.WriteByte('\n')
		idxs = append(idxs, i)
	}
	if len(idxs) < 2 {
		return cmd, false
	}
	for k, i := range idxs {
		n := strconv.Itoa(i)
		prefix := ""
		if k == 0 {
			prefix = `\n` // 与命令输出隔开（BashTool 剥离时一并去掉）
		}
		b.WriteString("printf '" + prefix + pipelineStatusMarker + "%s;%s;%s\\n' " + n +
			` "$__hai_s` + n + `_ec" "$__hai_s` + n + `_ps"`)
		b.WriteByte('\n')
	}
	b.WriteString(`exit "$__hai_s` + strconv.Itoa(idxs[len(idxs)-1]) + `_ec"`)
	return b.String(), true
}

// parsePipelineRecords 剥离所有私标行并解析逐语句结果。
// 返回 clean（去掉私标后的输出）、records（按语句顺序）、ok。
//
// 私标块前面有一个我们加的额外换行（让标记从行首开始）：剥离时连同它一起去掉，
// 使 clean 与「原命令输出」逐字节一致。
func parsePipelineRecords(out string) (string, []pipelineRecord, bool) {
	if !strings.Contains(out, pipelineStatusMarker) {
		return out, nil, false
	}
	var kept []byte
	var recs []pipelineRecord
	firstMarker := false
	for i := 0; i < len(out); {
		j := strings.IndexByte(out[i:], '\n')
		end := len(out)
		if j >= 0 {
			end = i + j + 1
		}
		line := out[i:end]
		trimmed := strings.TrimSuffix(line, "\n")
		if !strings.HasPrefix(trimmed, pipelineStatusMarker) {
			kept = append(kept, line...)
			i = end
			continue
		}
		payload := strings.TrimPrefix(trimmed, pipelineStatusMarker)
		parts := strings.SplitN(payload, ";", 3)
		if len(parts) != 3 {
			return out, nil, false
		}
		idx, err1 := strconv.Atoi(parts[0])
		ec, err2 := strconv.Atoi(parts[1])
		if err1 != nil || err2 != nil {
			return out, nil, false
		}
		var statuses []int
		for _, f := range strings.Fields(parts[2]) {
			n, err := strconv.Atoi(f)
			if err != nil {
				return out, nil, false
			}
			statuses = append(statuses, n)
		}
		if len(statuses) == 0 {
			return out, nil, false
		}
		if !firstMarker {
			firstMarker = true
			// 去掉私标块前的那一个换行（我们打印时加的），恢复原输出。
			if n := len(kept); n > 0 && kept[n-1] == '\n' {
				kept = kept[:n-1]
			}
		}
		recs = append(recs, pipelineRecord{Index: idx, Exit: ec, Statuses: statuses})
		i = end
	}
	if len(recs) == 0 {
		return out, nil, false
	}
	return string(kept), recs, true
}

// parsePipelineStatus 兼容旧调用：返回最后一条语句的分段退出码。
func parsePipelineStatus(out string) (string, []int, bool) {
	clean, recs, ok := parsePipelineRecords(out)
	if !ok {
		return out, nil, false
	}
	return clean, recs[len(recs)-1].Statuses, true
}

// hasTopLevelPipe 判断命令里是否有顶层单 |（排除 ||；引号/heredoc 里的不算）。
func hasTopLevelPipe(cmd string) bool {
	s := stripShellLiterals(cmd)
	for i := 0; i < len(s); i++ {
		if s[i] != '|' {
			continue
		}
		if (i+1 < len(s) && s[i+1] == '|') || (i > 0 && s[i-1] == '|') {
			continue
		}
		return true
	}
	return false
}

// pipelineRecords 把采集结果映射成引擎可用的「逐语句」记录。
//
// 语句文本来自 splitStatements(cmd)（同一套切分，插桩与还原共用一份规则）；
// Index 越界/空语句直接跳过 —— 宁可少报，不把状态挂到别的语句上。
func pipelineRecords(cmd string, records []pipelineRecord) []tools.PipelineRecord {
	if len(records) == 0 {
		return nil
	}
	stmts := splitStatements(cmd)
	out := make([]tools.PipelineRecord, 0, len(records))
	for _, rec := range records {
		if rec.Index < 0 || rec.Index >= len(stmts) {
			continue
		}
		stmt := strings.TrimSpace(stmts[rec.Index])
		if stmt == "" {
			continue
		}
		out = append(out, tools.PipelineRecord{
			Index:    rec.Index,
			Command:  stmt,
			ExitCode: rec.Exit,
			Statuses: rec.Statuses,
		})
	}
	return out
}
