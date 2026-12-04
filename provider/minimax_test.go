package provider

import (
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// TestMiniMaxTokenPlanCapabilities 钉住 MiniMax 三代模型在两个 provider（io 直连 /
// Token Plan 国内端点）上的元数据：窗口、输出上限、模态、思考语义。
//
// 依据（2026-12 抓取）：
//   - https://platform.minimax.io/docs/api-reference/text-anthropic-api
//   - https://platform.minimax.io/docs/pricing/overview
//   - models.dev minimax/MiniMax-M4、MiniMax-M3.1-Flash、MiniMax-M3
func TestMiniMaxTokenPlanCapabilities(t *testing.T) {
	reg := NewRegistry()
	for _, prov := range []string{"minimax", "minimax-token-plan"} {
		m4, ok := reg.Lookup(prov, "MiniMax-M4")
		if !ok {
			t.Fatalf("%s: 缺 MiniMax-M4", prov)
		}
		if m4.ContextWindow != 1_000_000 || m4.MaxTokens != 262_144 {
			t.Errorf("%s M4 窗口/上限 = %d/%d, want 1000000/262144", prov, m4.ContextWindow, m4.MaxTokens)
		}
		if !m4.Reasoning || !m4.ThinkingForceOn || !m4.CompatAdaptiveThinking {
			t.Errorf("%s M4 思考语义 = reasoning=%v force_on=%v compat_adaptive=%v",
				prov, m4.Reasoning, m4.ThinkingForceOn, m4.CompatAdaptiveThinking)
		}
		if m4.SupportsTemperature == nil || *m4.SupportsTemperature {
			t.Errorf("%s M4 应声明 temperature=false（官方忽略该参数）", prov)
		}
		if got := strings.Join(m4.Inputs, ","); got != "text,image" {
			t.Errorf("%s M4 inputs = %s", prov, got)
		}
		if m4.SupportsCacheControl == nil || *m4.SupportsCacheControl {
			t.Errorf("%s M4 应关闭显式 cache_control（MiniMax 自动前缀缓存）", prov)
		}
		if !containsEffort(m4.ThinkingSupportedEfforts, ReasoningEffortLevelMax) ||
			!containsEffort(m4.ThinkingSupportedEfforts, ReasoningEffortLevelLow) {
			t.Errorf("%s M4 efforts = %v, want low..max", prov, m4.ThinkingSupportedEfforts)
		}

		flash, ok := reg.Lookup(prov, "MiniMax-M3.1-Flash")
		if !ok {
			t.Fatalf("%s: 缺 MiniMax-M3.1-Flash", prov)
		}
		if flash.ContextWindow != 1_000_000 || flash.MaxTokens != 524_288 {
			t.Errorf("%s Flash 窗口/上限 = %d/%d", prov, flash.ContextWindow, flash.MaxTokens)
		}
		if !flash.ThinkingForceOn || !flash.CompatAdaptiveThinking {
			t.Errorf("%s Flash 应 always-think（force_on + compat adaptive）", prov)
		}
		if flash.SupportsCacheControl == nil || *flash.SupportsCacheControl {
			t.Errorf("%s Flash 应关闭显式 cache_control", prov)
		}

		m3, ok := reg.Lookup(prov, "MiniMax-M3")
		if !ok {
			t.Fatalf("%s: 缺 MiniMax-M3", prov)
		}
		if m3.ContextWindow != 1_000_000 || m3.MaxTokens != 524_288 {
			t.Errorf("%s M3 窗口/上限 = %d/%d, want 1000000/524288", prov, m3.ContextWindow, m3.MaxTokens)
		}
		if m3.ThinkingForceOn {
			t.Errorf("%s M3 不该 force-on（官方允许 disabled）", prov)
		}
		if !m3.ThinkingToggleOnly || !m3.CompatAdaptiveThinking {
			t.Errorf("%s M3 应 toggle-only + compat adaptive（adaptive 开，无 effort）", prov)
		}
		if m3.SupportsCacheControl == nil || *m3.SupportsCacheControl {
			t.Errorf("%s M3 应关闭显式 cache_control", prov)
		}
		if reg.SupportsCompatAdaptiveThinking(prov, "MiniMax-M3") != true {
			t.Errorf("%s M3 应声明兼容端点 adaptive", prov)
		}
	}

	// 预设：Token Plan 端点 + env 变量名（用户要求 MINIMAX_API_KEY 即可接通）。
	preset := FindProviderPreset("minimax-token-plan")
	if preset == nil {
		t.Fatal("缺 minimax-token-plan 预设")
	}
	if preset.BaseURL != "https://api.minimax.cn/anthropic" {
		t.Errorf("Token Plan base_url = %q", preset.BaseURL)
	}
	if preset.Protocol != ProtocolAnthropic {
		t.Errorf("Token Plan protocol = %q, want anthropic", preset.Protocol)
	}
	if len(preset.EnvKeys) == 0 || preset.EnvKeys[0] != "MINIMAX_API_KEY" {
		t.Errorf("Token Plan env_keys = %v, want MINIMAX_API_KEY", preset.EnvKeys)
	}
	for _, m := range []string{"MiniMax-M4", "MiniMax-M3.1-Flash", "MiniMax-M3"} {
		found := false
		for _, pm := range preset.Models {
			if pm == m {
				found = true
			}
		}
		if !found {
			t.Errorf("Token Plan 预设缺模型 %s: %v", m, preset.Models)
		}
	}
}

func containsEffort(list []ReasoningEffortLevel, want ReasoningEffortLevel) bool {
	for _, e := range list {
		if e == want {
			return true
		}
	}
	return false
}

// TestMiniMaxPricing 价目表 + 两条条件规则：
//   - M4 0.80 / 3.10 / cache 0.05，M3.1-Flash 0.15 / 0.60 / 0.015；
//   - M3 基础 0.30 / 1.20 / 0.06，>512k 整单 0.60 / 2.40 / 0.12；
//   - M3 priority = 标准的 1.5×（与阶梯相乘，不叠加错序）。
func TestMiniMaxPricing(t *testing.T) {
	reg := NewRegistry()
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatalf("parse %s: %v", s, err)
		}
		return v
	}

	samples := []struct {
		provider, model          string
		input, cacheRead, output float64
	}{
		{"minimax", "MiniMax-M4", 0.8, 0.05, 3.1},
		{"minimax", "MiniMax-M3.1-Flash", 0.15, 0.015, 0.6},
		{"minimax", "MiniMax-M3", 0.3, 0.06, 1.2},
		// Token Plan 与直连同价（套餐是按量额度，不改变单价口径）
		{"minimax-token-plan", "MiniMax-M4", 0.8, 0.05, 3.1},
	}
	for _, s := range samples {
		p, ok := reg.PriceFor(s.provider, s.model)
		if !ok {
			t.Errorf("%s/%s 无价", s.provider, s.model)
			continue
		}
		if p.Input != s.input || p.CacheRead != s.cacheRead || p.Output != s.output {
			t.Errorf("%s/%s = %+v, want %v/%v/%v", s.provider, s.model, p, s.input, s.cacheRead, s.output)
		}
	}

	// 基础档（≤512k）：M3 0.30 / 1.20
	p, ok := reg.PriceFor("minimax", "MiniMax-M3")
	if !ok || len(p.Rules) < 2 {
		t.Fatalf("M3 rules = %+v", p.Rules)
	}
	if got := p.MultiplierAt(at("2026-12-04T03:00:00Z"), ""); got != 1 {
		t.Errorf("M3 默认档倍率 = %v, want 1", got)
	}
	if got := p.MultiplierAt(at("2026-12-04T03:00:00Z"), "priority"); got != 1.5 {
		t.Errorf("M3 priority 倍率 = %v, want 1.5", got)
	}

	// 阶梯：600k 总输入（100k 命中）整单按 0.60/0.12/2.40 计。
	u := &core.Usage{Input: 600_000, CacheRead: 100_000, Output: 100_000}
	reg.FillUsageCostAt("minimax", "MiniMax-M3", u, at("2026-12-04T03:00:00Z"), "")
	if u.Cost.Input != 300_000 || u.Cost.CacheRead != 12_000 || u.Cost.Output != 240_000 {
		t.Errorf("M3 >512k 分段 = %+v, want input=300000 cache=12000 output=240000", u.Cost)
	}
	if u.Cost.Total != 552_000 {
		t.Errorf("M3 >512k total = %d, want 552000", u.Cost.Total)
	}
	if u.Cost.Rule == "" {
		t.Error("M3 >512k 应记录命中的阶梯规则")
	}

	// priority：先选阶梯再乘 1.5（300000→449999、12000→18000、240000→359999）。
	// 末位差 1 是既有 µUSD 截断（int64(float64(tokens)*price)，2.4×1.5 在 float64 里
	// 是 3.5999…96）—— 不是这张价表的问题，不在本 PR 改全局计费取整。
	u2 := &core.Usage{Input: 600_000, CacheRead: 100_000, Output: 100_000}
	reg.FillUsageCostAt("minimax", "MiniMax-M3", u2, at("2026-12-04T03:00:00Z"), "priority")
	if u2.Cost.Input != 449_999 || u2.Cost.CacheRead != 18_000 || u2.Cost.Output != 359_999 {
		t.Errorf("M3 priority 分段 = %+v, want 449999/18000/359999", u2.Cost)
	}
	if u2.Cost.Total != 827_998 {
		t.Errorf("M3 priority total = %d, want 827998", u2.Cost.Total)
	}

	// M4 没有条件规则：priority 不误乘。
	p4, _ := reg.PriceFor("minimax", "MiniMax-M4")
	if got := p4.MultiplierAt(at("2026-12-04T03:00:00Z"), "priority"); got != 1 {
		t.Errorf("M4 priority 倍率 = %v, want 1（官方未声明 priority 档）", got)
	}
}
