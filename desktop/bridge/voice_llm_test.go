package main

import (
	"strings"
	"testing"
)

// 语音助手专用 LLM（voice.llm）：空字段跟随全局；非法值不静默 —— 回落到能用的值并留 problem。
func TestResolveVoiceLLM(t *testing.T) {
	m, _ := testManager(t)
	m.provCfg.setBaseURL("deepseek", "https://api.deepseek.com/v1")
	m.provCfg.setBaseURL("openai", "https://api.openai.com/v1")
	_ = m.provCfg.setActive("deepseek")
	globalProv, globalModel := m.provCfg.providerName(), m.preferredModel()

	t.Run("空配置跟随全局", func(t *testing.T) {
		prov, model, effort, probs := m.resolveVoiceLLM(voiceLLMConfig{}, globalProv, globalModel)
		if prov != globalProv || model != globalModel || effort != "" || len(probs) != 0 {
			t.Fatalf("空配置应跟随全局: got (%q,%q,%q) probs=%v; want (%q,%q,\"\",nil)", prov, model, effort, probs, globalProv, globalModel)
		}
	})

	t.Run("显式 provider+model+effort 生效", func(t *testing.T) {
		prov, model, effort, probs := m.resolveVoiceLLM(voiceLLMConfig{Provider: "openai", Model: "gpt-4o", Effort: "none"}, globalProv, globalModel)
		if prov != "openai" || model != "gpt-4o" || effort != "none" || len(probs) != 0 {
			t.Fatalf("got (%q,%q,%q) probs=%v", prov, model, effort, probs)
		}
	})

	t.Run("provider 不存在回退全局并留痕", func(t *testing.T) {
		prov, _, _, probs := m.resolveVoiceLLM(voiceLLMConfig{Provider: "does-not-exist"}, globalProv, globalModel)
		if prov != globalProv {
			t.Fatalf("provider = %q, want global %q", prov, globalProv)
		}
		if len(probs) != 1 || !strings.Contains(probs[0], "does-not-exist") {
			t.Fatalf("应留下 voice_llm_invalid problem，got %v", probs)
		}
	})

	t.Run("model 不属于指定 provider 改用它默认并留痕", func(t *testing.T) {
		prov, model, _, probs := m.resolveVoiceLLM(voiceLLMConfig{Provider: "openai", Model: "deepseek-v4-flash-vision-exp"}, globalProv, globalModel)
		if prov != "openai" {
			t.Fatalf("provider = %q, want openai", prov)
		}
		want := m.provCfg.defaultModelIn("openai")
		if model != want {
			t.Fatalf("model = %q, want %q", model, want)
		}
		if len(probs) != 1 {
			t.Fatalf("应留下 problem，got %v", probs)
		}
	})

	t.Run("只钉 provider 用它的默认模型（不把全局模型挂过去）", func(t *testing.T) {
		prov, model, _, probs := m.resolveVoiceLLM(voiceLLMConfig{Provider: "openai"}, globalProv, globalModel)
		if prov != "openai" || model != m.provCfg.defaultModelIn("openai") || len(probs) != 0 {
			t.Fatalf("got (%q,%q) probs=%v", prov, model, probs)
		}
	})

	t.Run("非法 effort 留痕且不改档位", func(t *testing.T) {
		_, _, effort, probs := m.resolveVoiceLLM(voiceLLMConfig{Effort: "turbo"}, globalProv, globalModel)
		if effort != "" {
			t.Fatalf("非法 effort 应忽略，got %q", effort)
		}
		if len(probs) != 1 || !strings.Contains(probs[0], "turbo") {
			t.Fatalf("应留下 problem，got %v", probs)
		}
	})
}
