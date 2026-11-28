package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// TestEngineRepairsArgumentsBeforeExecution 证明 repair 不是只存在于单元函数：
// 引擎在 ValidParams/Call 之前真的改写了参数，工具拿到的是修复后的 JSON。
func TestEngineRepairsArgumentsBeforeExecution(t *testing.T) {
	e := NewToolEngine()
	m := &mockTool{name: "echo"}
	e.RegisterTool(context.Background(), m)
	res, err := e.Sequence(context.Background(), []core.ToolCall{{
		Id: "c1", Name: "echo", Arguments: `{'a': 'b'}`,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 {
		t.Fatalf("results = %d", len(res))
	}
	if got := res[0].Result; !strings.Contains(got, `{"a":"b"}`) && !strings.Contains(got, `{"a": "b"}`) {
		t.Fatalf("工具未拿到修复后的参数: %q", got)
	}
}

// TestEngineRejectsTruncatedSideEffectArgs 截断补全不能用于有副作用的工具。
func TestEngineRejectsTruncatedSideEffectArgs(t *testing.T) {
	e := NewToolEngine()
	e.RegisterTool(context.Background(), &mockTool{name: "write_file"})
	res, err := e.Sequence(context.Background(), []core.ToolCall{{
		Id: "c1", Name: "write_file", Arguments: `{"path":"x"`,
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || !res[0].IsError {
		t.Fatalf("截断的 write_file 参数应被拒绝: %+v", res)
	}
	if !strings.Contains(res[0].Result, "truncated") {
		t.Fatalf("错误应说明 truncated: %q", res[0].Result)
	}
}
