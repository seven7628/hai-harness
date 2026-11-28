package builtin

// Bash 管道状态采集（2026-11）。
//
// 目标：不改变任何管道命令的语义（不强行 pipefail），但把每一段的退出码带回来。
// 这样 `go test … | tail` 的 go test 失败不会被 tail 的 0 吞掉；而
// `grep … | head` / `go test … | grep` 里 grep 的 1（无匹配）仍按良性处理。
//
// 实现只对**前台、非脚本路径、含顶层单 |、无 heredoc** 的命令追加一段 bash
// wrapper：执行完原命令后读 PIPESTATUS，打印一行私标到 stderr，最后用原退出码
// exit。BashTool 在返回前剥掉私标并把状态放进 ExecSink。

import (
	"strconv"
	"strings"

	"github.com/seven7628/hai-harness/sandbox"
)

const pipelineStatusMarker = "__HAI_PIPELINE_STATUS__="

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
	var b strings.Builder
	b.WriteString(cmd)
	if !strings.HasSuffix(cmd, "\n") {
		b.WriteByte('\n')
	}
	b.WriteString(`__hai_ec=$? __hai_ps=("${PIPESTATUS[@]}")`)
	b.WriteByte('\n')
	b.WriteString(`printf '\n` + pipelineStatusMarker + `%s;%s\n' "$__hai_ec" "${__hai_ps[*]}"`)
	b.WriteByte('\n')
	b.WriteString(`exit "$__hai_ec"`)
	return b.String(), true
}

// parsePipelineStatus 从输出尾部剥离私标并解析各段退出码。
// 返回 clean（去掉私标后的输出）、statuses、ok。
func parsePipelineStatus(out string) (string, []int, bool) {
	idx := strings.LastIndex(out, pipelineStatusMarker)
	if idx < 0 {
		return out, nil, false
	}
	lineStart := idx
	if lineStart > 0 && out[lineStart-1] == '\n' {
		lineStart--
	}
	lineEnd := strings.IndexByte(out[idx:], '\n')
	if lineEnd < 0 {
		lineEnd = len(out)
	} else {
		lineEnd = idx + lineEnd
	}
	payload := out[idx+len(pipelineStatusMarker) : lineEnd]
	// payload = "<last-exit>;<p1> <p2> ..."
	parts := strings.SplitN(payload, ";", 2)
	if len(parts) != 2 {
		return out, nil, false
	}
	var statuses []int
	for _, f := range strings.Fields(parts[1]) {
		n, err := strconv.Atoi(f)
		if err != nil {
			return out, nil, false
		}
		statuses = append(statuses, n)
	}
	if len(statuses) == 0 {
		return out, nil, false
	}
	clean := out[:lineStart]
	if lineEnd < len(out) {
		clean += out[lineEnd+1:]
	}
	return clean, statuses, true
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
