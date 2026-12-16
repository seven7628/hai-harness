package builtin

import (
	"context"
	"encoding/json"

	"github.com/seven7628/hai-harness/core"
)

// 写类文件工具的**资源键**声明（tools.CallResourceKeyer）。
//
// 为什么单独一个文件：这份声明只服务调度层（引擎按资源冲突排队），与工具本身的读写
// 逻辑无关；放在 builtin.go 里会让「文本修复」和「调度」两类改动混在同一个 diff 里。
//
// 语义：键 = 解析后的**绝对路径**。两个写调用键不相交 ⇒ 可以并发；相交 ⇒ 串行。
// 解析失败（越界/只读子树）返回 nil = 通配（保守：与任何写调用冲突）。

// WriteResourceKeys write_file 的写资源 = 目标文件的绝对路径。
func (t *writeFileTool) WriteResourceKeys(ctx context.Context, call core.ToolCall) []string {
	var a writeArgs
	if err := json.Unmarshal([]byte(call.Arguments), &a); err != nil || a.Path == "" {
		return nil
	}
	abs, err := t.resolveWriteAt(ctx, a.Path)
	if err != nil {
		return nil
	}
	return []string{abs}
}

// WriteResourceKeys edit_file 的写资源 = 被编辑文件的绝对路径。
func (t *editFileTool) WriteResourceKeys(ctx context.Context, call core.ToolCall) []string {
	var a editArgs
	if err := json.Unmarshal([]byte(call.Arguments), &a); err != nil || a.Path == "" {
		return nil
	}
	abs, err := t.resolveWriteAt(ctx, a.Path)
	if err != nil {
		return nil
	}
	return []string{abs}
}
