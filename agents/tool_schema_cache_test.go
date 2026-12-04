package agents

import (
	"context"
	"testing"

	"github.com/seven7628/hai-harness/tools"
)

type cacheProbeTool struct {
	tools.BaseTool
	name string
}

func (t *cacheProbeTool) Name() string                                      { return t.name }
func (t *cacheProbeTool) Description() string                               { return "probe" }
func (t *cacheProbeTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (t *cacheProbeTool) CanParallel() bool                                 { return true }
func (t *cacheProbeTool) ValidParams(context.Context, string, string) error { return nil }
func (t *cacheProbeTool) Call(context.Context, string, string) (string, error) {
	return "", nil
}

// TestFrozenToolSchemasPerRun 运行期注册工具不得改变本 Run 的 schema（缓存前缀）。
func TestFrozenToolSchemasPerRun(t *testing.T) {
	eng := tools.NewToolEngine()
	eng.RegisterTool(context.Background(), &cacheProbeTool{name: "a"})
	a := NewAgentLoop(WithToolEngine(eng))
	ac := &AgentContext{}
	ctx := context.Background()

	first := a.frozenToolSchemas(ctx, ac)
	if len(first) != 1 || first[0].Name != "a" {
		t.Fatalf("首次快照 = %+v, want [a]", first)
	}
	eng.RegisterTool(context.Background(), &cacheProbeTool{name: "b"})
	second := a.frozenToolSchemas(ctx, ac)
	if len(second) != 1 || second[0].Name != "a" {
		t.Fatalf("运行期注册后快照变了（会打断前缀缓存）：%+v", second)
	}
	if &first[0] != &second[0] {
		t.Fatal("快照未复用（应返回同一底层切片）")
	}
}

// TestComposeSystemPromptStable 同一配置重复组装必须逐字相同（system 是缓存前缀）。
func TestComposeSystemPromptStable(t *testing.T) {
	a := NewAgentLoop(
		WithBaseSystemPrompt("base contract"),
		WithSystemPrompt("product layer"),
		WithWorkingDir("/workspace/demo"),
	)
	first := a.SystemPromptText()
	for i := 0; i < 5; i++ {
		if got := a.SystemPromptText(); got != first {
			t.Fatalf("第 %d 次组装不同（system 前缀会失效）：\n%s\n%s", i, first, got)
		}
	}
}
