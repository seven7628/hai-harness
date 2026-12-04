package tools

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"
)

type longDescTool struct {
	BaseTool
}

func (t *longDescTool) Name() string { return "long" }
func (t *longDescTool) Description() string {
	return strings.Repeat("very long tool instructions. ", 500)
}
func (t *longDescTool) Parameters() any                                   { return map[string]any{"type": "object"} }
func (t *longDescTool) CanParallel() bool                                 { return true }
func (t *longDescTool) ValidParams(context.Context, string, string) error { return nil }
func (t *longDescTool) Call(context.Context, string, string) (string, error) {
	return "", nil
}

// TestToolDescriptionClamped MCP/插件自述可能极长；schema 是缓存前缀，必须截断。
func TestToolDescriptionClamped(t *testing.T) {
	e := NewToolEngine()
	e.RegisterTool(context.Background(), &longDescTool{})
	schemas, err := e.ToolParams(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := schemas[0].Description
	if n := utf8.RuneCountInString(got); n > maxToolDescriptionRunes {
		t.Fatalf("description = %d runes > %d", n, maxToolDescriptionRunes)
	}
	if !strings.HasSuffix(got, "[truncated]") {
		t.Fatalf("description 未标记截断：…%s", got[len(got)-40:])
	}
}
