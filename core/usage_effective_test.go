package core

import "testing"

// EffectiveInput：正常记录（Input 已是总输入）原样返回；历史「已含缓存」误标坏行
// （CacheRead+CacheWrite > Input）把缓存补回，避免命中率 >100%。
func TestEffectiveInputRepairsImpossibleRows(t *testing.T) {
	if got := (Usage{Input: 166201, CacheRead: 164608, CacheWrite: 0}).EffectiveInput(); got != 166201 {
		t.Fatalf("正常行被改动: %d", got)
	}
	if got := (Usage{Input: 1206, CacheRead: 434432}).EffectiveInput(); got != 435638 {
		t.Fatalf("坏行 EffectiveInput = %d, want 435638", got)
	}
	if got := (Usage{Input: 100, CacheRead: 200, CacheWrite: 300}).EffectiveInput(); got != 600 {
		t.Fatalf("坏行（含 cacheWrite）EffectiveInput = %d, want 600", got)
	}
	// 幂等：修正后的行再算一次不变
	fixed := Usage{Input: 435638, CacheRead: 434432}
	if fixed.EffectiveInput() != 435638 {
		t.Fatalf("修正后行被再次改动: %d", fixed.EffectiveInput())
	}
}

func TestCacheMissUsesEffectiveInput(t *testing.T) {
	if got := (Usage{Input: 1206, CacheRead: 434432}).CacheMiss(); got != 1206 {
		t.Fatalf("坏行 CacheMiss = %d, want 未命中段 1206", got)
	}
	if got := (Usage{Input: 100, CacheRead: 200, CacheWrite: 300}).CacheMiss(); got != 100 {
		t.Fatalf("坏行（含 cacheWrite）CacheMiss = %d, want 100", got)
	}
	if got := (Usage{Input: 166201, CacheRead: 164608}).CacheMiss(); got != 1593 {
		t.Fatalf("正常行 CacheMiss = %d, want 1593", got)
	}
}
