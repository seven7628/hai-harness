package provider

import (
	"testing"

	"github.com/seven7628/hai-harness/core"
)

// ApplyUsageCost 是计费/收尾的唯一入口：它也要把历史坏行（被误标「已含缓存」导致
// Input 只是未命中段）归一为总输入 —— 否则事件里仍是 Input=1206 / CacheRead=434432，
// 状态栏累计命中率被夹成 100%。正常记录不变。
func TestApplyUsageCostNormalizesImpossibleInput(t *testing.T) {
	reg := NewRegistry()
	u := &core.Usage{Input: 1206, CacheRead: 434432, Output: 100}
	reg.ApplyUsageCost("unknown-provider", "unknown-model", u, NewUpstreamCost())
	if u.Input != 435638 {
		t.Fatalf("坏行 Input = %d, want 435638", u.Input)
	}
	if u.TotalTokens != 435738 {
		t.Fatalf("TotalTokens = %d, want Input+Output=435738", u.TotalTokens)
	}

	normal := &core.Usage{Input: 166201, CacheRead: 164608, Output: 1000, TotalTokens: 167201}
	reg.ApplyUsageCost("unknown-provider", "unknown-model", normal, NewUpstreamCost())
	if normal.Input != 166201 || normal.TotalTokens != 167201 {
		t.Fatalf("正常行被改动: %+v", normal)
	}
}
