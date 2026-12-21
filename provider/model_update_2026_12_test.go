package provider

import (
	"testing"
	"time"
)

// 2026-12 模型接入回归：DeepSeek V4.1 Flash 1214（第三方渠道）、MiniMax M4 系、
// Google Gemini 4 系、OpenAI GPT-6.1/6.2/6.3 系、Claude Fable 5.1/5.2 + Opus 5.5。
//
// 数据口径：官方文档（DeepSeek api-docs / MiniMax pricing / Google Gemini docs /
// OpenAI model pages / Anthropic pricing）+ models.dev + OpenRouter /models +
// CommandCode 实时 /provider/v1/models + OpenDesign 模型页（2026-12-20 抓取）。
//
// 注意「渠道 ID 与官方 ID 可以不同」：DeepSeek 官方 API 调用方式未变（仍是
// deepseek-v4.1-flash / deepseek-flash），1214 只体现在第三方渠道（OpenRouter 有
// 独立 id `deepseek/deepseek-v4.1-flash-1214`；opencode/CommandCode 的 id 仍是
// `deepseek-v4.1-flash` 但后端已指向 1214；OpenDesign 用 `deepseek-v4.1-flash-1214`）。

func presetHasModel(pid, model string) bool {
	p := FindProviderPreset(pid)
	if p == nil {
		return false
	}
	for _, m := range p.Models {
		if m == model {
			return true
		}
	}
	return false
}

func mustParseTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatalf("parse %s: %v", s, err)
	}
	return v
}

func TestModelUpdateDeepSeekV41Flash1214(t *testing.T) {
	r := NewRegistry()

	// OpenRouter：独立 id deepseek/deepseek-v4.1-flash-1214（官方 off-peak 价）。
	info, ok := r.Lookup("openrouter", "deepseek/deepseek-v4.1-flash-1214")
	if !ok {
		t.Fatal("openrouter/deepseek/deepseek-v4.1-flash-1214 缺失")
	}
	if info.ContextWindow != 1048576 || info.MaxTokens != 943718 {
		t.Errorf("openrouter 1214 窗口/上限 = %d/%d, want 1048576/943718", info.ContextWindow, info.MaxTokens)
	}
	if !info.Reasoning || !info.RequiresReasoningContent || info.ThinkingFormat != "openrouter" {
		t.Errorf("openrouter 1214 思考语义 = %+v", info)
	}
	if p, ok := r.PriceFor("openrouter", "deepseek/deepseek-v4.1-flash-1214"); !ok || p.Input != 0.15 || p.Output != 0.6 || p.CacheRead != 0.003 {
		t.Errorf("openrouter 1214 价 = %+v (ok=%v), want 0.15/0.003/0.6", p, ok)
	}
	if got := r.MapEffort("openrouter", "deepseek/deepseek-v4.1-flash-1214", ReasoningEffortLevelMax); got != ReasoningEffortLevelMax {
		t.Errorf("openrouter 1214 max = %s, want max", got)
	}

	// opencode：id 不变（deepseek-v4.1-flash 即 1214），另有 fast 变体（Go 目录）。
	if info, ok := r.Lookup("opencode", "deepseek-v4.1-flash"); !ok || info.ContextWindow != 1000000 || info.MaxTokens != 384000 {
		t.Errorf("opencode/deepseek-v4.1-flash 元数据 = %+v (ok=%v)", info, ok)
	}
	fast, ok := r.Lookup("opencode", "deepseek-v4.1-flash-fast")
	if !ok {
		t.Fatal("opencode/deepseek-v4.1-flash-fast 缺失")
	}
	if fast.ContextWindow != 1000000 || fast.MaxTokens != 384000 {
		t.Errorf("opencode 1214 fast 窗口/上限 = %d/%d", fast.ContextWindow, fast.MaxTokens)
	}
	if p, ok := r.PriceFor("opencode", "deepseek-v4.1-flash-fast"); !ok || p.Input != 0.3 || p.Output != 1.2 || p.CacheRead != 0.006 {
		t.Errorf("opencode 1214 fast 价 = %+v (ok=%v), want 0.3/0.006/1.2", p, ok)
	}
	if !presetHasModel("opencode", "deepseek-v4.1-flash-fast") {
		t.Error("opencode 预设缺 deepseek-v4.1-flash-fast")
	}

	// OpenDesign：独立 id deepseek-v4.1-flash-1214，chat-completions 口径（max_tokens）。
	od, ok := r.Lookup("opendesign", "deepseek-v4.1-flash-1214")
	if !ok {
		t.Fatal("opendesign/deepseek-v4.1-flash-1214 缺失")
	}
	if od.MaxTokensField != "max_tokens" || od.ThinkingFormat != "deepseek" || !od.RequiresReasoningContent {
		t.Errorf("opendesign 1214 元数据 = %+v", od)
	}
	if !od.SupportsImage {
		t.Error("opendesign 1214 应支持图片输入")
	}
	if got := r.MaxTokensFieldFor("opendesign", "deepseek-v4.1-flash-1214"); got != "max_tokens" {
		t.Errorf("opendesign 1214 字段名 = %q, want max_tokens", got)
	}
	if got := r.MapEffort("opendesign", "deepseek-v4.1-flash-1214", ReasoningEffortLevelMax); got != ReasoningEffortLevelMax {
		t.Errorf("opendesign 1214 max = %s, want max", got)
	}
	if !presetHasModel("opendesign", "deepseek-v4.1-flash-1214") {
		t.Error("opendesign 预设缺 deepseek-v4.1-flash-1214")
	}

	// CommandCode 等自建聚合网关（无内置 provider 条目）：别名解析 + 价表兜底 + 分时规则。
	if info, ok := r.LookupAlias("command-code", "deepseek/deepseek-v4.1-flash"); !ok {
		t.Error("command-code 别名 deepseek/deepseek-v4.1-flash 未解析到内置元数据")
	} else if info.ContextWindow != 1000000 || info.MaxTokens != 384000 {
		t.Errorf("command-code 别名窗口/上限 = %d/%d, want 1000000/384000", info.ContextWindow, info.MaxTokens)
	}
	if p, ok := r.PriceFor("command-code", "deepseek/deepseek-v4.1-flash"); !ok || p.Input != 0.15 || p.Output != 0.6 {
		t.Errorf("command-code 别名价 = %+v (ok=%v), want 0.15/0.6", p, ok)
	}
	p, ok := r.PriceFor("command-code", "deepseek/deepseek-v4.1-flash")
	if !ok {
		t.Fatal("command-code 别名无价")
	}
	if got := p.MultiplierAt(mustParseTime(t, "2026-12-17T02:00:00Z"), ""); got != 2 {
		t.Errorf("command-code 1214 高峰倍率 = %v, want 2", got)
	}
	if got := p.MultiplierAt(mustParseTime(t, "2026-12-17T05:00:00Z"), ""); got != 1 {
		t.Errorf("command-code 1214 非高峰倍率 = %v, want 1", got)
	}

	// 官方 DeepSeek 调用方式不变：deepseek 预设不新增 1214 名。
	if presetHasModel("deepseek", "deepseek-v4.1-flash-1214") {
		t.Error("deepseek 官方预设不应出现 deepseek-v4.1-flash-1214（官方 API 调用方式未变）")
	}
}

func TestModelUpdateMiniMaxM4(t *testing.T) {
	r := NewRegistry()

	for _, prov := range []string{"minimax", "minimax-token-plan"} {
		hs, ok := r.Lookup(prov, "MiniMax-M4-Highspeed")
		if !ok {
			t.Fatalf("%s: 缺 MiniMax-M4-Highspeed", prov)
		}
		if hs.ContextWindow != 1_000_000 || hs.MaxTokens != 262_144 {
			t.Errorf("%s M4-Highspeed 窗口/上限 = %d/%d", prov, hs.ContextWindow, hs.MaxTokens)
		}
		if !hs.Reasoning || !hs.ThinkingForceOn || !hs.CompatAdaptiveThinking {
			t.Errorf("%s M4-Highspeed 思考语义 = %+v", prov, hs)
		}
		if hs.SupportsTemperature == nil || *hs.SupportsTemperature {
			t.Errorf("%s M4-Highspeed 应声明 temperature=false", prov)
		}
		if p, ok := r.PriceFor(prov, "MiniMax-M4-Highspeed"); !ok || p.Input != 1.6 || p.Output != 6.2 || p.CacheRead != 0.1 {
			t.Errorf("%s M4-Highspeed 价 = %+v (ok=%v), want 1.6/0.1/6.2", prov, p, ok)
		}
		if !presetHasModel(prov, "MiniMax-M4-Highspeed") {
			t.Errorf("%s 预设缺 MiniMax-M4-Highspeed", prov)
		}

		// MiniMax 转售的 DeepSeek-Flash（当前即 DeepSeek-V4.1-Flash-1214）：自带分时价。
		dsf, ok := r.Lookup(prov, "DeepSeek-Flash")
		if !ok {
			t.Fatalf("%s: 缺 DeepSeek-Flash", prov)
		}
		if dsf.ContextWindow != 1_000_000 || dsf.MaxTokens != 393_216 {
			t.Errorf("%s DeepSeek-Flash 窗口/上限 = %d/%d", prov, dsf.ContextWindow, dsf.MaxTokens)
		}
		if !dsf.Reasoning || !dsf.CompatAdaptiveThinking {
			t.Errorf("%s DeepSeek-Flash 思考语义 = %+v", prov, dsf)
		}
		if !dsf.SupportsImage {
			t.Errorf("%s DeepSeek-Flash 应支持图片输入", prov)
		}
		p, ok := r.PriceFor(prov, "DeepSeek-Flash")
		if !ok || p.Input != 0.15 || p.Output != 0.6 || p.CacheRead != 0.003 {
			t.Errorf("%s DeepSeek-Flash 价 = %+v (ok=%v), want 0.15/0.003/0.6", prov, p, ok)
		}
		if !ok {
			continue
		}
		if got := p.MultiplierAt(mustParseTime(t, "2026-12-17T02:00:00Z"), ""); got != 2 {
			t.Errorf("%s DeepSeek-Flash 高峰倍率 = %v, want 2", prov, got)
		}
		if got := p.MultiplierAt(mustParseTime(t, "2026-12-17T05:00:00Z"), ""); got != 1 {
			t.Errorf("%s DeepSeek-Flash 非高峰倍率 = %v, want 1", prov, got)
		}
		if !presetHasModel(prov, "DeepSeek-Flash") {
			t.Errorf("%s 预设缺 DeepSeek-Flash", prov)
		}
	}

	// opencode（Go 目录）：minimax-m4。
	oc, ok := r.Lookup("opencode", "minimax-m4")
	if !ok {
		t.Fatal("opencode/minimax-m4 缺失")
	}
	if oc.ContextWindow != 1_000_000 || oc.MaxTokens != 262_144 {
		t.Errorf("opencode minimax-m4 窗口/上限 = %d/%d", oc.ContextWindow, oc.MaxTokens)
	}
	if p, ok := r.PriceFor("opencode", "minimax-m4"); !ok || p.Input != 0.8 || p.Output != 3.1 || p.CacheRead != 0.05 {
		t.Errorf("opencode minimax-m4 价 = %+v (ok=%v)", p, ok)
	}
	if !presetHasModel("opencode", "minimax-m4") {
		t.Error("opencode 预设缺 minimax-m4")
	}

	// OpenRouter：minimax/minimax-m4（平台路由形状）。
	or, ok := r.Lookup("openrouter", "minimax/minimax-m4")
	if !ok {
		t.Fatal("openrouter/minimax/minimax-m4 缺失")
	}
	if or.ContextWindow != 1048576 || or.MaxTokens != 524288 {
		t.Errorf("openrouter minimax-m4 窗口/上限 = %d/%d, want 1048576/524288", or.ContextWindow, or.MaxTokens)
	}
	if or.ThinkingFormat != "openrouter" {
		t.Errorf("openrouter minimax-m4 thinking_format = %q, want openrouter", or.ThinkingFormat)
	}
	if got := r.MapEffort("openrouter", "minimax/minimax-m4", ReasoningEffortLevelMax); got != ReasoningEffortLevelMax {
		t.Errorf("openrouter minimax-m4 max = %s, want max", got)
	}

	// OpenDesign：minimax-m4。
	od, ok := r.Lookup("opendesign", "minimax-m4")
	if !ok {
		t.Fatal("opendesign/minimax-m4 缺失")
	}
	if od.MaxTokensField != "max_tokens" || !od.Reasoning {
		t.Errorf("opendesign minimax-m4 元数据 = %+v", od)
	}

	// CommandCode 等自建网关别名：minimax/minimax-m4 → 内置 minimax/MiniMax-M4。
	if info, ok := r.LookupAlias("command-code", "minimax/minimax-m4"); !ok || info.ContextWindow != 1_000_000 {
		t.Errorf("command-code 别名 minimax/minimax-m4 = %+v (ok=%v)", info, ok)
	}
	if p, ok := r.PriceFor("command-code", "minimax/minimax-m4"); !ok || p.Input != 0.8 || p.Output != 3.1 {
		t.Errorf("command-code 别名 minimax-m4 价 = %+v (ok=%v)", p, ok)
	}
}

func TestModelUpdateGoogleGemini4(t *testing.T) {
	r := NewRegistry()

	// Google 预设：Gemini API 的 OpenAI 兼容端点（chat_completions / Bearer key）。
	preset := FindProviderPreset("google")
	if preset == nil {
		t.Fatal("google 预设缺失")
	}
	if preset.BaseURL != "https://generativelanguage.googleapis.com/v1beta/openai/" {
		t.Errorf("google base_url = %q", preset.BaseURL)
	}
	if preset.Protocol != ProtocolChatCompletions {
		t.Errorf("google protocol = %q, want chat_completions", preset.Protocol)
	}
	if len(preset.EnvKeys) < 2 || preset.EnvKeys[0] != "GEMINI_API_KEY" || preset.EnvKeys[1] != "GOOGLE_API_KEY" {
		t.Errorf("google env_keys = %v", preset.EnvKeys)
	}
	for _, mid := range []string{"gemini-4-carbon", "gemini-4-neon", "gemini-helium", "gemini-4-hydrogen"} {
		if !presetHasModel("google", mid) {
			t.Errorf("google 预设缺 %s", mid)
		}
		info, ok := r.Lookup("google", mid)
		if !ok {
			t.Fatalf("google/%s 缺失", mid)
		}
		if info.ContextWindow != 1048576 || info.MaxTokens != 65536 {
			t.Errorf("google/%s 窗口/上限 = %d/%d, want 1048576/65536", mid, info.ContextWindow, info.MaxTokens)
		}
		if info.Protocol != ProtocolChatCompletions || info.MaxTokensField != "max_tokens" {
			t.Errorf("google/%s 协议/字段名 = %s/%q", mid, info.Protocol, info.MaxTokensField)
		}
		if !info.Reasoning || !info.SupportsImage {
			t.Errorf("google/%s 应 reasoning + 图片输入: %+v", mid, info)
		}
		// 基础档必须原样透传（不得因缺 low/medium/high 被 clamp 到 xhigh）
		if got := r.MapEffort("google", mid, ReasoningEffortLevelHigh); got != ReasoningEffortLevelHigh {
			t.Errorf("google/%s high = %s, want high", mid, got)
		}
	}
	if got := r.MapEffort("google", "gemini-helium", ReasoningEffortLevelMinimal); got != ReasoningEffortLevelMinimal {
		t.Errorf("google gemini-helium minimal = %s, want minimal", got)
	}
	if got := r.MapEffort("google", "gemini-4-hydrogen", ReasoningEffortLevelXHigh); got != ReasoningEffortLevelXHigh {
		t.Errorf("google gemini-4-hydrogen xhigh = %s, want xhigh", got)
	}
	if p, ok := r.PriceFor("google", "gemini-4-neon"); !ok || p.Input != 3 || p.Output != 15 || p.CacheRead != 0.15 {
		t.Errorf("google gemini-4-neon 价 = %+v (ok=%v), want 3/0.15/15", p, ok)
	}
	if p, ok := r.PriceFor("google", "gemini-4-carbon"); !ok || p.Input != 4 || p.Output != 20 || p.CacheRead != 0.2 {
		t.Errorf("google gemini-4-carbon 价 = %+v (ok=%v), want 4/0.2/20", p, ok)
	}
	// gemini-4-argon 在 Google 端已弃用（新项目不能调用）→ 不进预设，但保留元数据供中继渠道别名解析。
	if presetHasModel("google", "gemini-4-argon") {
		t.Error("google 预设不应含已弃用的 gemini-4-argon")
	}
	if _, ok := r.Lookup("google", "gemini-4-argon"); !ok {
		t.Error("google/gemini-4-argon 元数据缺失（中继渠道仍有该 id）")
	}

	// 端点指纹：Google 兼容端点 → google / max_tokens。
	if got, _ := ProviderIDForBaseURL("https://generativelanguage.googleapis.com/v1beta/openai/"); got != "google" {
		t.Errorf("ProviderIDForBaseURL(google) = %q, want google", got)
	}
	if got := DetectMaxTokensField("google", "https://generativelanguage.googleapis.com/v1beta/openai/", "gemini-4-carbon"); got != "max_tokens" {
		t.Errorf("DetectMaxTokensField(google) = %q, want max_tokens", got)
	}

	// 第三方渠道的 Gemini 4 条目。
	channels := []struct {
		prov, mid string
	}{
		{"opencode", "gemini-4-argon"},
		{"opencode", "gemini-4-carbon"},
		{"opencode", "gemini-4-hydrogen"},
		{"opencode", "gemini-4-neon"},
		{"opencode", "gemini-helium"},
		{"openrouter", "google/gemini-4-argon"},
		{"openrouter", "google/gemini-4-carbon"},
		{"openrouter", "google/gemini-4-hydrogen"},
		{"openrouter", "google/gemini-4-neon"},
		{"openrouter", "google/gemini-helium"},
		{"github-copilot", "gemini-4-carbon"},
		{"github-copilot", "gemini-4-hydrogen"},
		{"github-copilot", "gemini-4-neon"},
		{"github-copilot", "gemini-helium"},
		{"opendesign", "gemini-4-argon"},
		{"opendesign", "gemini-4-carbon"},
		{"opendesign", "gemini-4-hydrogen"},
		{"opendesign", "gemini-4-neon"},
	}
	for _, c := range channels {
		info, ok := r.Lookup(c.prov, c.mid)
		if !ok {
			t.Errorf("%s/%s 缺失", c.prov, c.mid)
			continue
		}
		if info.ContextWindow <= 0 || info.MaxTokens <= 0 || !info.Reasoning || !info.SupportsImage {
			t.Errorf("%s/%s 元数据不全: %+v", c.prov, c.mid, info)
		}
	}
	if info, ok := r.Lookup("openrouter", "google/gemini-4-neon"); !ok || info.ThinkingFormat != "openrouter" {
		t.Errorf("openrouter google/gemini-4-neon thinking_format = %q, want openrouter", info.ThinkingFormat)
	}
	if !presetHasModel("opencode", "gemini-4-argon") {
		t.Error("opencode 预设缺 gemini-4-argon")
	}

	// CommandCode 别名 google/gemini-4-* → google 供应商条目（vendor 前缀解析）。
	if info, ok := r.LookupAlias("command-code", "google/gemini-4-neon"); !ok || info.ContextWindow != 1048576 {
		t.Errorf("command-code 别名 google/gemini-4-neon = %+v (ok=%v)", info, ok)
	}
	if p, ok := r.PriceFor("command-code", "google/gemini-4-neon"); !ok || p.Input != 3 || p.Output != 15 {
		t.Errorf("command-code 别名 google/gemini-4-neon 价 = %+v (ok=%v)", p, ok)
	}
}

func TestModelUpdateOpenAIGPT6Series(t *testing.T) {
	r := NewRegistry()

	want := map[string]struct {
		in, cr, cw, out float64
		context         int64
		allowNone       bool
	}{
		"gpt-6.1-terra": {1, 0.05, 1.25, 5, 1050000, true},
		"gpt-6.2-astra": {8, 0.4, 10, 40, 1050000, false},
		"gpt-6.2-sol":   {2, 0.1, 2.5, 10, 1050000, false},
		"gpt-6.3-astra": {8, 0.4, 10, 40, 1050000, false},
	}
	for mid, w := range want {
		info, ok := r.Lookup("openai", mid)
		if !ok {
			t.Fatalf("openai/%s 缺失", mid)
		}
		if info.ContextWindow != w.context || info.MaxTokens != 128000 {
			t.Errorf("openai/%s 窗口/上限 = %d/%d, want %d/128000", mid, info.ContextWindow, info.MaxTokens, w.context)
		}
		if info.Protocol != ProtocolResponses || info.MaxTokensField != "max_output_tokens" {
			t.Errorf("openai/%s 协议/字段名 = %s/%q", mid, info.Protocol, info.MaxTokensField)
		}
		if !info.Reasoning || !info.SupportsImage {
			t.Errorf("openai/%s 应 reasoning + 图片输入", mid)
		}
		if p, ok := r.PriceFor("openai", mid); !ok || p.Input != w.in || p.CacheRead != w.cr || p.CacheWrite != w.cw || p.Output != w.out {
			t.Errorf("openai/%s 价 = %+v (ok=%v), want %v/%v/%v/%v", mid, p, ok, w.in, w.cr, w.cw, w.out)
		}
		if got := r.MapEffort("openai", mid, ReasoningEffortLevelHigh); got != ReasoningEffortLevelHigh {
			t.Errorf("openai/%s high = %s, want high", mid, got)
		}
		if w.allowNone {
			if got := r.MapEffort("openai", mid, ReasoningEffortLevelNone); got != ReasoningEffortLevelNone {
				t.Errorf("openai/%s none = %s, want none", mid, got)
			}
		}
		if !presetHasModel("openai", mid) {
			t.Errorf("openai 预设缺 %s", mid)
		}

		// github-copilot（responses 口径）
		if ci, ok := r.Lookup("github-copilot", mid); !ok || ci.Protocol != ProtocolResponses || ci.ContextWindow != 1050000 {
			t.Errorf("github-copilot/%s = %+v (ok=%v)", mid, ci, ok)
		}
		// opendesign（chat-completions 口径）
		if od, ok := r.Lookup("opendesign", mid); !ok || od.MaxTokensField != "max_tokens" {
			t.Errorf("opendesign/%s = %+v (ok=%v)", mid, od, ok)
		}
	}

	// opencode：GPT-6.1 Sol / 6.2 Astra / 6.2 Sol / 6.3 Astra（responses 口径）。
	for _, mid := range []string{"gpt-6.1-sol", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.3-astra"} {
		info, ok := r.Lookup("opencode", mid)
		if !ok {
			t.Errorf("opencode/%s 缺失", mid)
			continue
		}
		if info.Protocol != ProtocolResponses || info.ContextWindow != 1050000 || info.MaxTokens != 128000 {
			t.Errorf("opencode/%s = %+v", mid, info)
		}
	}

	// openrouter：base + pro 变体。
	for _, mid := range []string{
		"openai/gpt-6.1-terra", "openai/gpt-6.1-terra-pro",
		"openai/gpt-6.2-astra", "openai/gpt-6.2-astra-pro",
		"openai/gpt-6.2-sol", "openai/gpt-6.2-sol-pro",
		"openai/gpt-6.3-astra",
	} {
		info, ok := r.Lookup("openrouter", mid)
		if !ok {
			t.Errorf("openrouter/%s 缺失", mid)
			continue
		}
		if info.ContextWindow != 1050000 || info.MaxTokens != 128000 || info.ThinkingFormat != "openrouter" {
			t.Errorf("openrouter/%s = %+v", mid, info)
		}
	}

	// openai-codex：订阅侧同样补齐 6.x（上下文按 Codex 口径）。
	codex := map[string]int64{
		"gpt-6-astra":   272000,
		"gpt-6-luna":    272000,
		"gpt-6-sol":     272000,
		"gpt-6.1-sol":   500000,
		"gpt-6.1-terra": 500000,
		"gpt-6.2-astra": 272000,
		"gpt-6.2-sol":   500000,
		"gpt-6.3-astra": 272000,
	}
	for mid, ctx := range codex {
		info, ok := r.Lookup("openai-codex", mid)
		if !ok {
			t.Errorf("openai-codex/%s 缺失", mid)
			continue
		}
		if info.ContextWindow != ctx || info.MaxTokens != 128000 {
			t.Errorf("openai-codex/%s 窗口/上限 = %d/%d, want %d/128000", mid, info.ContextWindow, info.MaxTokens, ctx)
		}
	}
}

func TestModelUpdateClaude55AndFable(t *testing.T) {
	r := NewRegistry()

	// Anthropic 官方：Fable 5.2 / 5.1（当前 latest 阵容）；Opus 5.5 等原有条目保留。
	costs := map[string][4]float64{
		"claude-fable-5-1": {10, 0.25, 12.5, 50},
		"claude-fable-5-2": {8, 0.2, 10, 40},
	}
	for mid, c := range costs {
		info, ok := r.Lookup("anthropic", mid)
		if !ok {
			t.Fatalf("anthropic/%s 缺失", mid)
		}
		if info.ContextWindow != 1000000 || info.MaxTokens != 128000 {
			t.Errorf("anthropic/%s 窗口/上限 = %d/%d", mid, info.ContextWindow, info.MaxTokens)
		}
		if !info.Reasoning || info.Protocol != ProtocolAnthropic || !r.SupportsAdaptiveThinking("anthropic", mid) {
			t.Errorf("anthropic/%s 思考语义/协议 = %+v", mid, info)
		}
		if p, ok := r.PriceFor("anthropic", mid); !ok || p.Input != c[0] || p.CacheRead != c[1] || p.CacheWrite != c[2] || p.Output != c[3] {
			t.Errorf("anthropic/%s 价 = %+v (ok=%v)", mid, p, ok)
		}
		if got := r.MapEffort("anthropic", mid, ReasoningEffortLevelHigh); got != ReasoningEffortLevelHigh {
			t.Errorf("anthropic/%s high = %s, want high", mid, got)
		}
		if !presetHasModel("anthropic", mid) {
			t.Errorf("anthropic 预设缺 %s", mid)
		}
	}
	for _, mid := range []string{"claude-opus-5-5", "claude-sonnet-5-5", "claude-haiku-5-5"} {
		if _, ok := r.Lookup("anthropic", mid); !ok {
			t.Errorf("anthropic/%s 缺失（5.5 应在）", mid)
		}
		if !presetHasModel("anthropic", mid) {
			t.Errorf("anthropic 预设缺 %s", mid)
		}
	}

	// opencode 渠道的 Claude 5.5 / Fable 条目：只做注册表元数据（供 list_models 解析），
	// **不进预设清单** —— defaultModel 取预设模型排序首个，claude-* 字母序在
	// deepseek-v4-flash 之前，加进去会把 opencode 默认模型变成 claude-fable-5-1。
	oc := map[string][4]float64{
		"claude-opus-5-5":   {4, 0.2, 5, 20},
		"claude-sonnet-5-5": {2, 0.1, 2.5, 10},
		"claude-fable-5-1":  {10, 0.25, 12.5, 50},
		"claude-fable-5-2":  {8, 0.2, 10, 40},
	}
	for mid, c := range oc {
		info, ok := r.Lookup("opencode", mid)
		if !ok {
			t.Errorf("opencode/%s 缺失", mid)
			continue
		}
		if info.ContextWindow != 1000000 || info.MaxTokens != 128000 {
			t.Errorf("opencode/%s 窗口/上限 = %d/%d", mid, info.ContextWindow, info.MaxTokens)
		}
		if p, ok := r.PriceFor("opencode", mid); !ok || p.Input != c[0] || p.CacheRead != c[1] || p.CacheWrite != c[2] || p.Output != c[3] {
			t.Errorf("opencode/%s 价 = %+v (ok=%v)", mid, p, ok)
		}
		if presetHasModel("opencode", mid) {
			t.Errorf("opencode 预设不应含 %s（会改掉默认模型 deepseek-v4-flash）", mid)
		}
	}

	// openrouter / github-copilot / opendesign 的 Fable 5.1/5.2 + Opus 5.5。
	for _, mid := range []string{"anthropic/claude-fable-5.1", "anthropic/claude-fable-5.2"} {
		info, ok := r.Lookup("openrouter", mid)
		if !ok {
			t.Errorf("openrouter/%s 缺失", mid)
			continue
		}
		if info.ContextWindow != 1000000 || info.MaxTokens != 128000 || info.ThinkingFormat != "openrouter" {
			t.Errorf("openrouter/%s = %+v", mid, info)
		}
	}
	for _, mid := range []string{"claude-fable-5.1", "claude-fable-5.2"} {
		if info, ok := r.Lookup("github-copilot", mid); !ok || info.Protocol != ProtocolAnthropic || info.ContextWindow != 1000000 {
			t.Errorf("github-copilot/%s = %+v (ok=%v)", mid, info, ok)
		}
	}
	for _, mid := range []string{"claude-opus-5.5", "claude-sonnet-5.5", "claude-fable-5.1", "claude-fable-5.2"} {
		if info, ok := r.Lookup("opendesign", mid); !ok || info.MaxTokensField != "max_tokens" || !info.Reasoning {
			t.Errorf("opendesign/%s = %+v (ok=%v)", mid, info, ok)
		}
	}

	// CommandCode 别名（无 vendor 前缀 → 全局按名命中 anthropic 条目）。
	if info, ok := r.LookupAlias("command-code", "claude-opus-5-5"); !ok || info.ContextWindow != 1000000 {
		t.Errorf("command-code 别名 claude-opus-5-5 = %+v (ok=%v)", info, ok)
	}
	if p, ok := r.PriceFor("command-code", "claude-opus-5-5"); !ok || p.Input != 4 || p.Output != 20 {
		t.Errorf("command-code 别名 claude-opus-5-5 价 = %+v (ok=%v)", p, ok)
	}
}
