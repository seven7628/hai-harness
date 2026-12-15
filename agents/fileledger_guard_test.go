package agents

import (
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// 这三条用例钉住重复调用守卫的**真相边界**（2026-12 用户报障的形态）：
// 守卫 detail 里写过 "no file/todo change happened since"，但它的状态变更判据
// 只认 write_file / edit_file / todo_* —— 用 bash 改文件（sed -i / git apply /
// 代码生成器）它看不见。于是「同一轮里 go build 失败 → bash 修好 → 下一轮原样重跑」
// 会被拦下，还被告知「什么都没变」：hint 断言了我们没有证据的事实，模型只能改参数瞎试。
//
// 规则（用户 2026-12 的原话）：**hint 不能明确指导决策，就不如不说** ——
// 只陈述本次可验证的事实，证明不了的部分删掉。

// failingBuild 是被重复的那条失败调用。
func failingBuild() core.ToolCall {
	return core.ToolCall{Id: "1", Name: "bash", Arguments: `{"command":"go build ./..."}`}
}

// shellEdit 是一条「用 shell 改工作区」的成功调用（旧判据的盲区）。
func shellEdit() core.ToolCall {
	return core.ToolCall{Id: "2", Name: "bash", Arguments: `{"command":"sed -i s/a/b/ x.go"}`}
}

// TestGuardDoesNotBlockAfterShellEdit：失败与**成功的 shell 修复**在同一个工具轮里
// ⇒ 局面可能已经变了 ⇒ 不许拦。
//
// 为什么强调「同一轮」：守卫只认紧邻的上一轮工具轮（blockedIn 要求 f.round == round-1），
// 跨轮的失败天然过期；真正会误杀的是同一轮里「先失败、后修复」的组合，以及同一轮里
// 被 promote 的后台任务改了文件。
func TestGuardDoesNotBlockAfterShellEdit(t *testing.T) {
	ac := &AgentContext{failures: newFailureLedger()}

	ac.toolRound = 1
	build, edit := failingBuild(), shellEdit()
	recordToolOutcomes(ac, []core.ToolCall{build, edit}, []core.ToolResult{
		{Id: build.Id, IsError: true, Result: "FAIL ./... [build failed]"},
		{Id: edit.Id, Result: ""}, // sed -i 成功
	}, map[string]bool{"bash": false})

	ac.toolRound = 2
	if prev, blocked := ac.failures.blockedIn(toolCallKey("bash", build.Arguments), 2); blocked {
		t.Fatalf("同一轮里 shell 已经改了工作区，仍拦下原样重跑；模型会收到「%s」——这是在断言我们没看见的事",
			prev.blockedResult("x").Result)
	}
}

// TestGuardStillBlocksPureRepeat：中间**什么都没跑**时守卫仍然生效（不能为修误杀把守卫废掉），
// 且文案只能陈述可验证事实。
func TestGuardStillBlocksPureRepeat(t *testing.T) {
	ac := &AgentContext{failures: newFailureLedger()}

	ac.toolRound = 1
	build := failingBuild()
	recordToolOutcomes(ac, []core.ToolCall{build}, []core.ToolResult{
		{Id: build.Id, IsError: true, Result: "FAIL ./... [build failed]"},
	}, map[string]bool{"bash": false})

	ac.toolRound = 2
	prev, blocked := ac.failures.blockedIn(toolCallKey("bash", build.Arguments), 2)
	if !blocked {
		t.Fatal("紧邻上一轮的同一个失败调用应当被拦（守卫的基本盘）")
	}
	msg := prev.blockedResult("x").Result
	// 断言了不可验证事实的老措辞：模型据此以为「环境/依赖没变」，于是不再检查文件状态。
	for _, overclaim := range []string{"no file/todo change", "nothing changed", "will fail the same way"} {
		if strings.Contains(msg, overclaim) {
			t.Fatalf("守卫文案断言了不可验证的事实 %q：\n%s", overclaim, msg)
		}
	}
	if !strings.Contains(msg, "already failed in the immediately preceding tool round") {
		t.Fatalf("守卫文案必须保留可验证的那半句：\n%s", msg)
	}
}

// TestGuardKeepsTeethAfterReadOnlyCall：只读调用（read_file）成功**不算**局面变了 ——
// 否则模型只要每次重试前读一个文件就能绕过守卫。
func TestGuardKeepsTeethAfterReadOnlyCall(t *testing.T) {
	ac := &AgentContext{failures: newFailureLedger()}

	ac.toolRound = 1
	build := failingBuild()
	read := core.ToolCall{Id: "3", Name: "read_file", Arguments: `{"path":"x.go"}`}
	recordToolOutcomes(ac, []core.ToolCall{build, read}, []core.ToolResult{
		{Id: build.Id, IsError: true, Result: "FAIL ./... [build failed]"},
		{Id: read.Id, Result: "package x"},
	}, map[string]bool{"bash": false, "read_file": true})

	ac.toolRound = 2
	if _, blocked := ac.failures.blockedIn(toolCallKey("bash", build.Arguments), 2); !blocked {
		t.Fatal("只读调用不该清除失败账本（read_file 成功 ≠ 工作区变了）")
	}
}
