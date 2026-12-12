package tools

import (
	"context"

	"github.com/seven7628/hai-harness/core"
)

// CallParallelizer 可选接口：按**本次调用的参数**决定能否与同批其他调用并发执行。
//
// 为什么需要它（2026-12 用户报障「谁说 Bash 不能并发，要看具体命令」）：
// CanParallel() 是工具级静态声明，看不见参数 —— bash 只能一刀切 false，于是同一轮里
// 两条 `git diff` / `ls` 也要排队；反过来，工具级 true 又把「这次调用其实在写盘」
// 变成盲区。判定粒度必须下沉到调用。
//
// 语义与 CanParallel() 的关系：
//   - 实现本接口 ⇒ **它说了算**（返回值就是本次调用的并发判定）；
//   - 未实现 ⇒ 退回 CanParallel()（零行为变化）。
//
// 实现纪律：只有**能证明本次调用没有副作用、也不依赖批内其他调用的顺序**时才返回
// true；证明不了就 false。MCP 的 readOnlyHint 一类注解是「不可信的 hint」，不能当保证
// （规范原话），所以基于它的实现只能保守。
type CallParallelizer interface {
	CanParallelCall(ctx context.Context, call core.ToolCall) bool
}

// ToolCanParallel 统一的并发判定入口：调用级接口优先，未实现则用工具级声明。
//
// 引擎的 runBatch、agents 的分桶、codemode 脚本内的串行门**必须都走这里** ——
// 三处各写一份「先问接口再退回 CanParallel」迟早漂移（脚本里能并行、外层不能，
// 或者反过来：外层并行、脚本串行，同一条命令两种调度）。
func ToolCanParallel(ctx context.Context, t Tool, call core.ToolCall) bool {
	if t == nil {
		return false
	}
	if p, ok := t.(CallParallelizer); ok {
		return p.CanParallelCall(ctx, call)
	}
	return t.CanParallel()
}

// CallResourceKeyer 可选接口：声明本次调用会**写**哪些资源（绝对路径级）。
//
// 与 CallParallelizer 的分工：CanParallelCall 回答「和谁一起跑都安全吗」；
// 本接口回答「只和哪些调用冲突」。声明了键的写调用可以与**不冲突**的写调用并发
// （`write_file a.txt` 与 `write_file b.txt` 不必互相排队）；未声明（nil/空）=
// 通配 = 与任何写调用冲突 —— bash / 脚本 / 插件这类「能写任何地方」的调用就该是通配。
//
// 为什么需要它（2026-12）：旧规则里写类工具一律串行，两个毫不相干的文件也要排队；
// 而真正危险的那对（`edit_file a.go` 与 `bash: sed -i a.go`）反而没有闸 —— 闸口位置
// 错了。按资源键判定把这两件事一起修掉。
type CallResourceKeyer interface {
	WriteResourceKeys(ctx context.Context, call core.ToolCall) []string
}

// CallWriteResources 取本次调用的写资源键；nil = 未声明 = 通配。
func CallWriteResources(ctx context.Context, t Tool, call core.ToolCall) []string {
	if t == nil {
		return nil
	}
	if k, ok := t.(CallResourceKeyer); ok {
		return k.WriteResourceKeys(ctx, call)
	}
	return nil
}

// ResourcesConflict 两次写调用是否必须串行：任一未声明资源（通配）⇒ 冲突；
// 否则看键是否相交。方向保守：拿不到键就当「可能写同一处」。
func ResourcesConflict(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(a))
	for _, k := range a {
		set[k] = struct{}{}
	}
	for _, k := range b {
		if _, ok := set[k]; ok {
			return true
		}
	}
	return false
}
