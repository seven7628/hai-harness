package tools

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// 三处调度点（引擎 runBatch / agents 分桶 / codemode 串行门）共用 ToolCanParallel，
// 语义只有一条：**调用级接口说了算，否则退回工具级声明**。这里把它钉死，
// 免得哪天某处又直接写 t.CanParallel()，让「按具体命令」在那一层悄悄失效。
type parStub struct{ BaseTool }

func (s *parStub) ValidParams(context.Context, string, string) error { return nil }
func (s *parStub) BeforeCall(context.Context, core.ToolCall) BeforeToolCallResponse {
	return BeforeToolCallResponse{}
}
func (s *parStub) Call(context.Context, string, string) (string, error) { return "", nil }
func (s *parStub) AfterCall(context.Context, core.ToolCall)             {}

// perCallStub 在静态声明之上加调用级判定（bash 的形态）。
type perCallStub struct {
	parStub
	perCall func(core.ToolCall) bool
}

func (p *perCallStub) CanParallelCall(_ context.Context, c core.ToolCall) bool {
	return p.perCall(c)
}

func TestToolCanParallel(t *testing.T) {
	ctx := context.Background()
	staticSerial := &parStub{BaseTool{Name_: "write_x", CanParallel_: false}}
	staticPar := &parStub{BaseTool{Name_: "read_x", CanParallel_: true}}

	if ToolCanParallel(ctx, staticSerial, core.ToolCall{Name: "write_x"}) {
		t.Fatal("未实现接口时按工具级声明：false 仍是 false")
	}
	if !ToolCanParallel(ctx, staticPar, core.ToolCall{Name: "read_x"}) {
		t.Fatal("未实现接口时按工具级声明：true 仍是 true")
	}

	// 接口优先：工具级 false 也能按本次命令放行（bash 的形态）。
	perCall := &perCallStub{
		parStub: parStub{BaseTool{Name_: "bash", CanParallel_: false}},
		perCall: func(c core.ToolCall) bool { return c.Arguments == `{"command":"git status"}` },
	}
	if !ToolCanParallel(ctx, perCall, core.ToolCall{Name: "bash", Arguments: `{"command":"git status"}`}) {
		t.Fatal("接口返回 true 时必须并行（工具级 false 不该盖掉它）")
	}
	if ToolCanParallel(ctx, perCall, core.ToolCall{Name: "bash", Arguments: `{"command":"go build ./..."}`}) {
		t.Fatal("接口返回 false 时必须独占（工具级 true 也不该放宽它）")
	}

	if ToolCanParallel(ctx, nil, core.ToolCall{Name: "x"}) {
		t.Fatal("nil 工具按独占处理")
	}
}
func TestResourcesConflict(t *testing.T) {
	cases := []struct {
		a, b []string
		want bool
	}{
		{nil, nil, true},                             // 都没声明 = 两个通配
		{nil, []string{"/a"}, true},                  // 通配 vs 具体
		{[]string{"/a"}, []string{"/b"}, false},      // 不同文件：可并发
		{[]string{"/a", "/c"}, []string{"/c"}, true}, // 有一个相交就冲突
		{[]string{"/a"}, []string{"/a"}, true},       // 同一文件
		{[]string{}, []string{"/a"}, true},           // 空 = 未声明 = 通配
	}
	for _, c := range cases {
		if got := ResourcesConflict(c.a, c.b); got != c.want {
			t.Errorf("ResourcesConflict(%v,%v) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
