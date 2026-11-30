package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/provider"
)

// TestPriceCacheRoundTrip 快照落盘 → 读回：价目与端点指纹逐字保留（含条件倍率）。
func TestPriceCacheRoundTrip(t *testing.T) {
	_, _ = testManager(t) // 隔离 HOME

	price := provider.ModelPrice{
		Input: 0.15, CacheRead: 0.003, Output: 0.6,
		Rules: []provider.PriceRule{{
			Factor: 2,
			Match:  provider.PriceMatch{Days: []time.Weekday{time.Monday}, Hours: []provider.HourRange{{From: 60, To: 240}}},
		}},
	}
	saveEndpointSnapshot("opencodeq", "https://opencode.ai/zen/go/v1", "endpoint",
		map[string]provider.ModelPrice{"deepseek-v4.1-flash": price})

	e, ok := cachedEndpointSnapshot("opencodeq", "https://opencode.ai/zen/go/v1/")
	if !ok {
		t.Fatal("快照应可读回（端点尾斜杠归一后应命中）")
	}
	if e.Source != "endpoint" || e.FetchedAt.IsZero() {
		t.Fatalf("元信息丢失: %+v", e)
	}
	got, ok := e.Prices["deepseek-v4.1-flash"]
	if !ok || !got.Equal(price) {
		t.Fatalf("价目 = %+v, want %+v（含 Rules）", got, price)
	}
	if got.MultiplierAt(time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC), "") != 2 {
		t.Error("回读后条件倍率应仍然生效")
	}

	// 换了端点 → 旧快照不适用（同名 provider 换了端点就是另一件事）
	if _, ok := cachedEndpointSnapshot("opencodeq", "https://opencode.ai/zen/v1"); ok {
		t.Fatal("端点指纹不符时不得返回旧快照")
	}
}

// TestPriceCacheCorruptQuarantined 坏文件 → 隔离为 .corrupt-<ts>，按空缓存继续（绝不在坏文件上写）。
func TestPriceCacheCorruptQuarantined(t *testing.T) {
	_, _ = testManager(t)
	path := priceCachePath()
	if err := os.MkdirAll(homeCfgPath(""), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{ 这不是 JSON"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := loadPriceCache(); len(c.Entries) != 0 {
		t.Fatalf("坏文件应按空缓存处理, got %+v", c.Entries)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("坏文件应被挪走（隔离），否则下一次写入会盖掉证据")
	}
	matches, _ := os.ReadDir(homeCfgPath(""))
	found := false
	for _, m := range matches {
		if len(m.Name()) > len("prices.json.corrupt-") && m.Name()[:len("prices.json.corrupt-")] == "prices.json.corrupt-" {
			found = true
		}
	}
	if !found {
		t.Fatal("应留下 .corrupt-<ts> 证据文件")
	}
}

// TestRefreshPricesFallsBackToStaleSnapshot 价源不可达 → 用上次快照并把「过期」说清楚，
// 而不是一句「价源不可达？」什么都没有。
func TestRefreshPricesFallsBackToStaleSnapshot(t *testing.T) {
	assertNoUserPrices(t)
	srv := respondJSON(t, modelsDevFixture)
	modelsDevPricesURL = "http://127.0.0.1:1/api.json" // 必然连不上
	t.Cleanup(func() { modelsDevPricesURL = "https://models.dev/api.json" })
	_ = srv

	pc := &providerConfig{
		baseURL: map[string]string{"opencodeq": "https://opencode.ai/zen/go/v1"},
		models:  map[string]map[string]int64{"opencodeq": {"deepseek-v4.1-flash": 1_000_000}},
	}
	m, buf := priceRefreshTestEnv(t, pc)
	old := time.Now().UTC().Add(-72 * time.Hour)
	saveDirectorySnapshot("opencodeq", "https://opencode.ai/zen/go/v1", "models.dev:opencode-go",
		map[string]provider.ModelPrice{"deepseek-v4.1-flash": {Input: 0.15, CacheRead: 0.003, Output: 0.6}})
	// 把 fetchedAt 改老：直接改文件比引入时钟注入简单（这份文件就是被测对象）
	ageCache("opencodeq", old)

	data, ok, errMsg := refreshResp(t, m, buf, map[string]any{"provider": "opencodeq"})
	if !ok {
		t.Fatalf("有快照时不应直接失败: %s", errMsg)
	}
	if data["stale"] != true {
		t.Fatalf("stale 应标 true: %v", data)
	}
	if age, _ := data["age_hours"].(float64); age < 71 || age > 73 {
		t.Fatalf("age_hours = %v, want ~72", data["age_hours"])
	}
	if data["source"] != "models.dev:opencode-go" {
		t.Fatalf("价源应沿用快照: %v", data["source"])
	}
	if data["filled_count"].(float64) != 1 {
		t.Fatalf("过期快照也应补上价: %v", data)
	}
}

// TestRefreshPricesWritesSnapshot 成功一次就落快照；下次崩了才有得降级。
func TestRefreshPricesWritesSnapshot(t *testing.T) {
	assertNoUserPrices(t)
	fakeModelsDev(t)
	pc := &providerConfig{
		baseURL: map[string]string{"opencodeq": "https://opencode.ai/zen/go/v1"},
		models:  map[string]map[string]int64{"opencodeq": {"deepseek-v4.1-flash": 1_000_000}},
	}
	m, buf := priceRefreshTestEnv(t, pc)
	if _, ok, errMsg := refreshResp(t, m, buf, map[string]any{"provider": "opencodeq"}); !ok {
		t.Fatalf("refresh_prices 失败: %s", errMsg)
	}
	e, ok := cachedDirectorySnapshot("opencodeq", "https://opencode.ai/zen/go/v1")
	if !ok {
		t.Fatal("成功刷新应写快照")
	}
	if e.Source != "models.dev:opencode-go" {
		t.Fatalf("快照价源 = %q", e.Source)
	}
	if p, has := e.Prices["deepseek-v4.1-flash"]; !has || p.Input != 0.15 {
		t.Fatalf("快照价目 = %+v", e.Prices)
	}
}

// TestEndpointSnapshotSeedsRegistryAcrossRestart 端点快照回灌：重启后分时倍率仍然生效
// （settings.json 的 prices 只有四段单价，存不下 Rules —— 不回灌就每天重启后少算一半）。
func TestEndpointSnapshotSeedsRegistryAcrossRestart(t *testing.T) {
	_, _ = testManager(t)
	peak := provider.ModelPrice{
		Input: 0.15, CacheRead: 0.003, Output: 0.6,
		Rules: []provider.PriceRule{{
			Factor: 2,
			Match:  provider.PriceMatch{Days: []time.Weekday{time.Monday}, Hours: []provider.HourRange{{From: 60, To: 240}}},
		}},
	}
	saveEndpointSnapshot("opencodeq", "https://opencode.ai/zen/go/v1", "endpoint",
		map[string]provider.ModelPrice{"deepseek-v4.1-flash": peak})

	// 「重启」：新建 providerConfig（内存里没有任何端点价）
	pc := &providerConfig{
		baseURL: map[string]string{"opencodeq": "https://opencode.ai/zen/go/v1"},
		models:  map[string]map[string]int64{"opencodeq": {"deepseek-v4.1-flash": 1_000_000}},
		apiKey:  map[string]string{},
		compat:  map[string]provider.OpenAICompatCapabilities{},
	}
	pc.seedEndpointPricesFromCache()

	p, ok := pc.registry.PriceFor("opencodeq", "deepseek-v4.1-flash")
	if !ok {
		t.Fatal("快照应回灌进注册表")
	}
	if got := p.MultiplierAt(time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC), ""); got != 2 {
		t.Fatalf("重启后分时倍率 = ×%v, want ×2", got)
	}
}

// ageCache 把某 provider 的两条快照 age 到指定时刻（模拟「三天前拉的」）。
func ageCache(providerName string, at time.Time) {
	priceCacheMu.Lock()
	defer priceCacheMu.Unlock()
	c := loadPriceCache()
	e, ok := c.Entries[providerName]
	if !ok {
		return
	}
	if e.SelfReport != nil {
		e.SelfReport.FetchedAt = at
	}
	if e.Directory != nil {
		e.Directory.FetchedAt = at
	}
	c.Entries[providerName] = e
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(priceCachePath(), raw, 0o600)
}

// TestPriceCacheKeepsBothSnapshots 端点快照与目录快照**互不覆盖**。
//
// 回归：设计初稿一家 provider 只有一条快照 → 「拉完列表自动回填一次目录价」就把带
// 分时规则的端点快照顶掉了，第二天高峰时段又少算一半，而且没有任何痕迹。
func TestPriceCacheKeepsBothSnapshots(t *testing.T) {
	_, _ = testManager(t)
	peak := provider.ModelPrice{
		Input: 0.15, Output: 0.6,
		Rules: []provider.PriceRule{{Factor: 2, Match: provider.PriceMatch{Days: []time.Weekday{time.Monday}}}},
	}
	saveEndpointSnapshot("opencode", "https://opencode.ai/zen/go/v1", "endpoint",
		map[string]provider.ModelPrice{"deepseek-v4.1-flash": peak})
	saveDirectorySnapshot("opencode", "https://opencode.ai/zen/go/v1", "models.dev:opencode-go",
		map[string]provider.ModelPrice{"deepseek-v4.1-flash": {Input: 0.15, Output: 0.6}})

	ep, ok := cachedEndpointSnapshot("opencode", "https://opencode.ai/zen/go/v1")
	if !ok {
		t.Fatal("目录快照不该顶掉端点快照")
	}
	if p := ep.Prices["deepseek-v4.1-flash"]; !p.HasRules() {
		t.Fatalf("端点快照的 Rules 丢了: %+v", p)
	}
	if _, ok := cachedDirectorySnapshot("opencode", "https://opencode.ai/zen/go/v1"); !ok {
		t.Fatal("目录快照应同时存在")
	}
}
