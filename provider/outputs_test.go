package provider

// 输出模态（生图能力）的三态解析：声明 / 推测 / 未知。
//
// 这组测试守的是**「未知 ≠ 只出文本」**：如果哪天真把 nil 兜底成 ["text"]，
// 生图入口会永远不出现，而且用户看不到任何解释（最坏的一种坏）。

import "testing"

func TestInferOutputsFromID(t *testing.T) {
	yes := []string{
		"gpt-image-2", "gpt-image-1", "dall-e-3", "imagen-4.0",
		"gemini-3.1-flash-image-preview", "flux-1.1-pro", "stable-diffusion-3.5",
		"sdxl-turbo", "seedream-4", "qwen-image", "ideogram-v3", "nano-banana",
	}
	for _, id := range yes {
		if got := InferOutputsFromID(id); len(got) != 2 || got[1] != "image" {
			t.Fatalf("InferOutputsFromID(%q) = %v, want [text image]", id, got)
		}
	}
	no := []string{
		"gpt-5.6", "deepseek-v4.1", "claude-opus-4.7", "gemini-3.1-pro",
		"kimi-k3", "glm-5.3", "", "   ",
	}
	for _, id := range no {
		if got := InferOutputsFromID(id); got != nil {
			t.Fatalf("InferOutputsFromID(%q) = %v, want nil（宁漏不误判）", id, got)
		}
	}
}

func TestEffectiveOutputsDeclaredWins(t *testing.T) {
	// 显式声明 ["text"] 必须压过名字推测（用户/目录明确说「只出文本」）。
	m := ModelInfo{ID: "gpt-image-2", Outputs: []string{"text"}}
	if got := m.EffectiveOutputs(); len(got) != 1 || got[0] != "text" {
		t.Fatalf("declared text = %v", got)
	}
	if src := m.OutputSource(); src != "declared" {
		t.Fatalf("source = %q", src)
	}

	// 没声明 → 按名字推测，并且**来源要标成 inferred**（UI 显示「推测」）。
	m = ModelInfo{ID: "gpt-image-2"}
	if got := m.EffectiveOutputs(); len(got) != 2 {
		t.Fatalf("inferred = %v", got)
	}
	if src := m.OutputSource(); src != "inferred" {
		t.Fatalf("source = %q", src)
	}

	// 完全未知 → nil + none（不是 ["text"]）。
	m = ModelInfo{ID: "some-unknown-model"}
	if got := m.EffectiveOutputs(); got != nil {
		t.Fatalf("unknown = %v, want nil", got)
	}
	if src := m.OutputSource(); src != "none" {
		t.Fatalf("source = %q", src)
	}
}

// 端点自描述的两种已知形状都要认：OpenAI 风格 modalities.output、
// OpenRouter 的 architecture.output_modalities。
func TestParseModelCatalogOutputs(t *testing.T) {
	body := `{"data":[
		{"id":"a","modalities":{"input":["text","image"],"output":["text","image"]}},
		{"id":"b","architecture":{"output_modalities":["text","image"]}},
		{"id":"c","architecture":{"output_modalities":["text"]}},
		{"id":"d"},
		{"id":"e","modalities":{"output":["image","image"]}}
	]}`
	got, err := parseModelCatalog([]byte(body))
	if err != nil {
		t.Fatalf("parseModelCatalog: %v", err)
	}
	byID := map[string][]string{}
	for _, e := range got {
		byID[e.ID] = e.Outputs
	}
	if v := byID["a"]; len(v) != 2 || v[0] != "text" || v[1] != "image" {
		t.Fatalf("a outputs = %v", v)
	}
	if v := byID["b"]; len(v) != 2 || v[1] != "image" {
		t.Fatalf("b outputs = %v", v)
	}
	if v := byID["c"]; len(v) != 1 || v[0] != "text" {
		t.Fatalf("c outputs = %v", v)
	}
	if v := byID["d"]; v != nil {
		t.Fatalf("d outputs = %v, want nil（没声明 ≠ 只出文本）", v)
	}
	// 去重：同一模态重复出现只留一个。
	if v := byID["e"]; len(v) != 1 || v[0] != "image" {
		t.Fatalf("e outputs = %v", v)
	}
}
