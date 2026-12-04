package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// TestToolInputSchemaByteStable tools 是 Anthropic 前缀缓存的第一段：同一份 schema
// 在任何一次序列化里都必须得到相同字节（Go map 的随机迭代序曾让该前缀恒 miss）。
func TestToolInputSchemaByteStable(t *testing.T) {
	params := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"zeta":  map[string]any{"type": "string", "description": "z"},
			"alpha": map[string]any{"type": "integer", "minimum": 1},
			"mid":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		},
		"required": []any{"zeta", "alpha"},
	}
	tools := []core.ToolSchema{{Name: "demo", Description: "d", Parameters: params}}
	var first string
	for i := 0; i < 50; i++ {
		b, err := json.Marshal(translateTools(tools, true, false))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = string(b)
			continue
		}
		if string(b) != first {
			t.Fatalf("第 %d 次序列化字节不同（tools 前缀会恒 miss）：\n%s\n%s", i, first, b)
		}
	}
}
