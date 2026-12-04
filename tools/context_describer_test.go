package tools

// 引擎侧的 cwd 描述通道测试（tools.ContextDescriber）。
//
// 来源：docs/AGENT_CWD_DESIGN_2026-11-19.md §12.4 / §15.2 ②
// + /private/tmp/patch_cwd_v3b.py 的 §12.4 代码块。
//
// 不变式：ToolParams(ctx) 每请求重建 schema，**优先**用 DescribeFor(ctx)。
// ⚠️ DescribeFor 的返回值必须与调用方**状态无关**（静态字节）：tools 是前缀缓存
// 第一段，cwd 这类每请求变化的值一旦进 schema，一次 cd 就会让整段历史失效。
// 动态 cwd 只走工具结果（bash 的 "Working directory is now …" 回执）。

import (
	"context"
	"strings"
	"testing"
)

// ctxDescTool 实现 ContextDescriber，用来钉住「引擎优先用 ctx 版描述」。
type ctxDescTool struct {
	BaseTool
}

func (d *ctxDescTool) Name() string                                      { return "ctxdesc" }
func (d *ctxDescTool) Description() string                               { return "static" }
func (d *ctxDescTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (d *ctxDescTool) CanParallel() bool                                 { return false }
func (d *ctxDescTool) DescribeFor(context.Context) string                { return "ctx-aware" }
func (d *ctxDescTool) ValidParams(context.Context, string, string) error { return nil }
func (d *ctxDescTool) Call(context.Context, string, string) (string, error) {
	return "", nil
}

// TestToolParamsPrefersContextDescriber 引擎优先用 ctx 版描述。
func TestToolParamsPrefersContextDescriber(t *testing.T) {
	e := NewToolEngine()
	e.RegisterTool(context.Background(), &ctxDescTool{})
	schemas, err := e.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(schemas) != 1 {
		t.Fatalf("schema 数 = %d, want 1", len(schemas))
	}
	if !strings.Contains(schemas[0].Description, "ctx-aware") {
		t.Fatalf("引擎没优先用 DescribeFor：%q", schemas[0].Description)
	}
	if got := schemas[0].Name; got != "ctxdesc" {
		t.Fatalf("name = %q", got)
	}
}
