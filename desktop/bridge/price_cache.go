// price_cache.go —— 价目快照缓存（~/.go-code/prices.json）。
//
// 为什么需要它（三件事现有链路都做不到）：
//
//	① 价源不可达时没有退路。refresh_prices 失败就只剩一句「价源不可达？」—— 事实是
//	   上一次成功拉到的价目还在，只是没地方存。这里存下来，失败时降级成「用 N 天前的快照」。
//	② 条件倍率（multipliers）无处持久化。settings.json 的 prices 只存四段单价，端点自报的
//	   分时/限期规则（provider.PriceRule）重启即丢 → 高峰时段第二天开始就又少算一半。
//	   端点快照里的价带着 Rules，启动时回灌注册表。
//	③ 「这批价是什么时候、从哪薅来的」无从回答。每条快照带 source + fetched_at，
//	   报表/UI 才能说清口径（而不是只有一个数字）。
//
// 一家 provider 有**两条互不覆盖**的快照（这是刻意的结构，不是过度设计）：
//
//	endpoint   端点自报价（GET /models 的 cost）。权威、带 Rules；启动时回灌注册表。
//	directory  目录价源（models.dev:<id> / openrouter）。覆盖广；只在 refresh_prices
//	           失败时当降级来源。
//
// 合成一条会出事：拉一次目录就把端点快照（含分时规则）覆盖掉 —— 而「端点只报了一部分价」
// 时两条快照是同时存在的。
//
// 边界：**缓存不是用户意志**。用户手填价在 settings.json（prices），永远优先；缓存只回答
// 「价源上次说了什么」，可以整体过期、可以随时被下一次刷新覆盖。两者不混写。
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/provider"
)

// priceCacheSchema 缓存文件结构版本。结构变更时 +1，旧文件按空缓存处理（不迁移：
// 里面的东西随时可以从价源重拉，丢一天的价目比写迁移代码划算）。
const priceCacheSchema = 1

// priceCacheMaxAge 超过这个年龄的快照在写入时顺手裁掉（文件不无限长大）。
const priceCacheMaxAge = 180 * 24 * time.Hour

// priceSnapshot 一次成功拉取的价目（来源 + 时刻 + 价表）。
type priceSnapshot struct {
	Source    string                         `json:"source"` // models.dev:<id> / openrouter / endpoint
	FetchedAt time.Time                      `json:"fetched_at"`
	Prices    map[string]provider.ModelPrice `json:"prices"`
}

// priceCacheEntry 一家 provider 的快照集合。
type priceCacheEntry struct {
	Provider string `json:"provider"`
	// Endpoint 拉这些价目时的 base_url（归一后）。换了端点 → 旧价不适用，读时直接作废。
	Endpoint   string         `json:"endpoint"`
	SelfReport *priceSnapshot `json:"self_report,omitempty"`
	Directory  *priceSnapshot `json:"directory_snapshot,omitempty"`
}

// priceCache 落盘的快照集合（provider → entry）。
type priceCache struct {
	SchemaVersion int                        `json:"schema_version"`
	Entries       map[string]priceCacheEntry `json:"entries"`
}

// priceCacheMu 串行化读写：refresh_prices 与 list_models 可能并发落快照。
var priceCacheMu sync.Mutex

func priceCachePath() string { return homeCfgPath("prices.json") }

// loadPriceCache 读快照文件。不存在 → 空缓存；损坏 → 隔离成 .corrupt-<ts> 后空缓存
// （与 settings-store 的坏文件策略一致：**绝不在坏文件上继续写**，先留证据再说）。
func loadPriceCache() *priceCache {
	empty := &priceCache{SchemaVersion: priceCacheSchema, Entries: map[string]priceCacheEntry{}}
	path := priceCachePath()
	raw, err := os.ReadFile(path)
	if err != nil {
		return empty
	}
	var c priceCache
	if err := json.Unmarshal(raw, &c); err != nil || c.SchemaVersion != priceCacheSchema {
		_, _ = fmt.Fprintf(os.Stderr, "prices: 缓存损坏或版本不符（%v），隔离为 .corrupt\n", err)
		_ = os.Rename(path, fmt.Sprintf("%s.corrupt-%s", path, time.Now().UTC().Format("20060102T150405")))
		return empty
	}
	if c.Entries == nil {
		c.Entries = map[string]priceCacheEntry{}
	}
	return &c
}

// updatePriceCache 读-改-写一条 provider 记录（整文件原子替换）。mutate 里按需填
// SelfReport / Directory。失败只记日志：缓存写不进去不该把「补价成功」
// 这个事实变成错误。
func updatePriceCache(providerName, endpoint string, mutate func(e *priceCacheEntry)) {
	if providerName == "" {
		return
	}
	priceCacheMu.Lock()
	defer priceCacheMu.Unlock()
	c := loadPriceCache()
	e := c.Entries[providerName]
	e.Provider = providerName
	ep := normalizeEndpoint(endpoint)
	// 换了端点 → 旧快照整体作废，而不是把新指纹盖到旧价上（否则下次启动会拿
	// 另一个产品线的价当自己的）。
	if e.Endpoint != "" && ep != "" && e.Endpoint != ep {
		e.SelfReport = nil
		e.Directory = nil
	}
	if ep != "" {
		e.Endpoint = ep
	}
	mutate(&e)
	if (e.SelfReport == nil || len(e.SelfReport.Prices) == 0) && (e.Directory == nil || len(e.Directory.Prices) == 0) {
		delete(c.Entries, providerName) // 两边都空：不留空壳
	} else {
		c.Entries[providerName] = e
	}

	cutoff := time.Now().UTC().Add(-priceCacheMaxAge)
	for name, entry := range c.Entries {
		if snapshotExpired(entry.SelfReport, cutoff) && snapshotExpired(entry.Directory, cutoff) {
			delete(c.Entries, name)
		}
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return
	}
	path := priceCachePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return
	}
	_ = os.Rename(tmp, path) // 原子替换：读者永远看不到半个文件
}

func snapshotExpired(s *priceSnapshot, cutoff time.Time) bool {
	return s != nil && s.FetchedAt.Before(cutoff)
}

// saveEndpointSnapshot 记下端点自报价（带 Rules）。启动时靠它回灌注册表。
func saveEndpointSnapshot(providerName, endpoint, source string, prices map[string]provider.ModelPrice) {
	if len(prices) == 0 {
		return
	}
	updatePriceCache(providerName, endpoint, func(e *priceCacheEntry) {
		e.SelfReport = &priceSnapshot{Source: source, FetchedAt: time.Now().UTC(), Prices: prices}
	})
}

// saveDirectorySnapshot 记下目录价源（models.dev / openrouter）。只作 refresh 的降级来源。
func saveDirectorySnapshot(providerName, endpoint, source string, prices map[string]provider.ModelPrice) {
	if len(prices) == 0 {
		return
	}
	updatePriceCache(providerName, endpoint, func(e *priceCacheEntry) {
		e.Directory = &priceSnapshot{Source: source, FetchedAt: time.Now().UTC(), Prices: prices}
	})
}

// cachedSnapshot 读某 provider 的一条快照。端点指纹不符（用户换了 base_url）→ 不返回：
// 同名 provider 换了端点就是另一件事，旧价拿来用只会算错。
func cachedSnapshot(providerName, endpoint string, pick func(priceCacheEntry) *priceSnapshot) (priceSnapshot, bool) {
	priceCacheMu.Lock()
	defer priceCacheMu.Unlock()
	e, ok := loadPriceCache().Entries[providerName]
	if !ok {
		return priceSnapshot{}, false
	}
	if endpoint != "" && e.Endpoint != "" && normalizeEndpoint(endpoint) != e.Endpoint {
		return priceSnapshot{}, false
	}
	s := pick(e)
	if s == nil || len(s.Prices) == 0 {
		return priceSnapshot{}, false
	}
	return *s, true
}

// cachedEndpointSnapshot 端点自报价快照（启动回灌用）。
func cachedEndpointSnapshot(providerName, endpoint string) (priceSnapshot, bool) {
	return cachedSnapshot(providerName, endpoint, func(e priceCacheEntry) *priceSnapshot { return e.SelfReport })
}

// cachedDirectorySnapshot 目录价源快照（refresh 失败时降级用）。
func cachedDirectorySnapshot(providerName, endpoint string) (priceSnapshot, bool) {
	return cachedSnapshot(providerName, endpoint, func(e priceCacheEntry) *priceSnapshot { return e.Directory })
}

// cacheAgeHours 快照年龄（小时，保留一位小数）。0 = 刚写的。
func cacheAgeHours(t time.Time) float64 {
	if t.IsZero() {
		return 0
	}
	return float64(int(time.Since(t).Hours()*10)) / 10
}
