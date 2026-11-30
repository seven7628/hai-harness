// price_refresh.go —— refresh_prices 命令：用实时价源补「无价」模型，免发版。
//
// 背景（实测 2026-09-21）：内置价表是**编译期快照**（provider/providers.json 经 go:embed），
// 网关上新模型/改价必须重新发版才生效；期间这些 (provider, model) 的成本恒 0 ——
// metrics.jsonl 96,738 次调用只有 33.4% 有价，缺失几乎全在聚合型网关
// （command-code / api-codewith / opencode2 等把上游模型换名暴露的端点）。
//
// 价源（两个都实测可用；都必须自报 UA —— models.dev 会 403 掉 Python-urllib 默认 UA）：
//   - models.dev（默认）：https://models.dev/api.json，222 个 provider 的价目表。
//     provider 按 **base_url** 匹配（与 models.dev 的 provider.api 同源判定）→ 自定义名
//     同样可解析（opencode2 与 opencode-go 同 base_url，实测命中）。
//   - openrouter（自报价）：https://openrouter.ai/api/v1/models（446 个模型全带 pricing）。
//     注意 pricing 是**每 token** 的 USD 字符串 → ×1e6 换成 ModelPrice 的 USD/1M。
//
// 语义（刻意保守，避免「刷新把好数据刷坏」）：
//   - 默认只补「当前无价」的模型；已有内置价或手填价的模型不动 —— 否则会把内置价复制进
//     userPriceTable（优先级最高）固化下来，挡住未来的内置价更新。
//   - overwrite=true 才强制覆盖已有价。
//   - 只改内存（setPrices → userPriceTable + 注册表 override，即刻影响 FillUsageCost /
//     会话成本 / MaxCost 熔断 / cost_usd 注入）；**不写 settings.json** —— 该文件是
//     Electron 独占写者（见 config_patch.go 的多写者警告），命令把合成后的价表回传给
//     调用方，由前端走既有 providerSave 落盘（桥不抢写）。
//
// 响应：data = {provider, source, filled[], filled_count, skipped_count, total,
//
//	prices{模型:价}, persisted:false, note}
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/seven7628/hai-harness/provider"
)

// 实时价源与注入点（变量便于测试替换 httptest 地址）。
var (
	modelsDevPricesURL  = "https://models.dev/api.json"
	openRouterPricesURL = "https://openrouter.ai/api/v1/models"

	// priceRefreshClient 单独 client（30s 超时）：价目文件 ~4.7MB，不能挂死命令通道。
	priceRefreshClient = &http.Client{Timeout: 30 * time.Second}

	// priceRefreshUA 客户端自报身份（models.dev 拒绝默认库 UA → 403）。
	priceRefreshUA = "go-code-bridge/0.1.0"
)

// modelsDevProviderIDs go provider → models.dev provider id 的上游改名。
// 与 scripts/gen_providers_json.py 的 MODELSDEV_ID_OVERRIDES 同一口径（其余同名）。
var modelsDevProviderIDs = map[string]string{
	"qwen":      "alibaba-token-plan-cn", // token-plan.cn-beijing.maas.aliyuncs.com
	"together":  "togetherai",
	"fireworks": "fireworks-ai",
}

// livePrices 一次实时拉取的价目：模型名 → 价（USD / 1M tokens，与 ModelPrice 同单位）。
type livePrices struct {
	source  string // 例 "models.dev:opencode-go" / "openrouter"
	byModel map[string]provider.ModelPrice
}

// lookup 归一查找：原名 → 小写 → 去 vendor 前缀（网关常把上游模型暴露为 "vendor/model"）。
func (lp livePrices) lookup(model string) (provider.ModelPrice, bool) {
	cands := []string{model, strings.ToLower(model)}
	if i := strings.LastIndex(model, "/"); i >= 0 && i+1 < len(model) {
		rest := model[i+1:]
		cands = append(cands, rest, strings.ToLower(rest))
	}
	for _, c := range cands {
		if p, ok := lp.byModel[c]; ok {
			return p, true
		}
	}
	return provider.ModelPrice{}, false
}

// refreshPrices refresh_prices 命令处理：payload {provider?, source?, overwrite?}。
func (m *manager) refreshPrices(c command) {
	name := str(c.Payload, "provider")
	if name == "" {
		name = m.provCfg.providerName()
	}
	if name == "" {
		m.resp(c, false, "provider 为空", nil)
		return
	}
	overwrite := payloadBool(c.Payload, "overwrite")
	models := m.provCfg.configuredModels(name)
	baseURL := m.provCfg.baseURLOf(name)
	prices, err := fetchLivePrices(name, baseURL, str(c.Payload, "source"), models)
	// 价源不可达 → 降级到上次成功拉到的快照（带年龄）。缓存也没有才报错 ——
	// 「网络抖一下」不该让整轮补价什么都没有（旧实现只有一句「价源不可达？」）。
	stale := false
	var fetchedAt time.Time
	if err != nil {
		cached, ok := cachedDirectorySnapshot(name, baseURL)
		if !ok {
			m.resp(c, false, err.Error(), nil)
			return
		}
		prices = livePrices{source: cached.Source, byModel: cached.Prices}
		stale, fetchedAt = true, cached.FetchedAt
	}
	if !stale {
		// 成功即落快照：下次价源挂了能降级，阶梯/思考价（Rules）也靠它挺过重启。
		fetchedAt = time.Now().UTC()
		saveDirectorySnapshot(name, baseURL, prices.source, prices.byModel)
	}
	// 内存同步：阶梯价与思考独立价立刻参与计费（不用重启，也不用再点一次）。
	m.provCfg.setDirectoryPrices(name, prices.byModel)

	merged := userPrices(name)
	if merged == nil {
		merged = map[string]provider.ModelPrice{}
	}
	// 端点自报价也算「用户侧已有的价」：回传的整表要能描述**落盘后的真实状态**，
	// 否则前端拿这份表去 providerSave 会把刚写进去的端点价删掉（整表替换语义）。
	for model, p := range m.provCfg.endpointPricesOf(name) {
		if _, ok := merged[model]; !ok {
			merged[model] = p
		}
	}
	filled := make([]string, 0, len(models))
	skipped := 0
	for _, model := range models {
		p, ok := prices.lookup(model)
		if !ok {
			skipped++ // 价源里没有这个模型（自建/私有模型）
			continue
		}
		if _, hasUser := merged[model]; hasUser && !overwrite {
			skipped++ // 已有手填价：默认不动
			continue
		}
		if !overwrite {
			if _, ok := priceFor(name, model); ok {
				skipped++ // 已有内置价：默认不动（避免把内置价固化进用户价表）
				continue
			}
		}
		merged[model] = p
		filled = append(filled, model)
	}
	if len(filled) > 0 {
		m.provCfg.setPrices(name, merged) // 内存生效：userPriceTable + 注册表 override
	}
	payload := map[string]any{
		"provider":      name,
		"source":        prices.source,
		"filled":        filled,
		"filled_count":  len(filled),
		"skipped_count": skipped,
		"total":         len(models),
		// 只回传**数字**：条件倍率属于端点快照，写进 settings.prices 就等于把
		// 「哪天高峰涨价」钉死成用户意志（端点改规则后旧规则还在）。前端 providerSave
		// 拿这份整表做替换，多带一个 rules 字段就会跟着落盘。
		"prices":     flatPrices(merged),
		"persisted":  false,
		"note":       "价已即时生效（内存）；持久化请由前端经 providerSave 写 settings.json",
		"stale":      stale,
		"fetched_at": fetchedAt.Format(time.RFC3339),
	}
	if stale {
		payload["age_hours"] = cacheAgeHours(fetchedAt)
	}
	m.resp(c, true, "", payload)
}

// flatPrices 去掉条件倍率后的整表（settings.prices 的形状）。
func flatPrices(in map[string]provider.ModelPrice) map[string]provider.ModelPrice {
	out := make(map[string]provider.ModelPrice, len(in))
	for m, p := range in {
		out[m] = stripRules(p)
	}
	return out
}

// payloadBool 读 payload 布尔（兼容 bool / 数字 / 字符串三种前端写法）。
func payloadBool(m map[string]any, k string) bool {
	switch v := m[k].(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v == "1" || v == "true"
	}
	return false
}

// fetchLivePrices 拉实时价目。source: ""/"auto"（openrouter 端点优先自报价，失败落 models.dev）
// / "modelsdev" / "modelsdev:<id>"（显式钉死目录里的哪一家）/ "openrouter"。
func fetchLivePrices(provName, baseURL, source string, models []string) (livePrices, error) {
	switch {
	case source == "", source == "auto":
		if isOpenRouterEndpoint(baseURL) || provName == "openrouter" {
			if lp, err := fetchOpenRouterPrices(); err == nil {
				return lp, nil
			}
		}
		return fetchModelsDevPrices(provName, baseURL, models)
	case source == "modelsdev":
		return fetchModelsDevPrices(provName, baseURL, models)
	case strings.HasPrefix(source, "modelsdev:"):
		return fetchModelsDevByID(strings.TrimPrefix(source, "modelsdev:"))
	case source == "openrouter":
		return fetchOpenRouterPrices()
	default:
		return livePrices{}, fmt.Errorf("未知价源 %q（支持 auto / modelsdev / modelsdev:<id> / openrouter）", source)
	}
}

// fetchModelsDevPrices 拉 models.dev 全量价目，取「这个端点」对应的一段。
func fetchModelsDevPrices(provName, baseURL string, models []string) (livePrices, error) {
	data, err := fetchModelsDevData()
	if err != nil {
		return livePrices{}, err
	}
	mdID, cands := matchModelsDevProvider(data, provName, baseURL, models)
	if mdID == "" {
		if len(cands) > 0 {
			return livePrices{}, fmt.Errorf(
				"provider %s：models.dev 端点判定不唯一（base_url %q）。候选：%s —— 可用 source=modelsdev:<id> 显式指定，或手填价",
				provName, baseURL, strings.Join(cands, "、"))
		}
		return livePrices{}, fmt.Errorf("provider %s 无 models.dev 价源（base_url %q 未匹配；可用 source=openrouter 或手填价）", provName, baseURL)
	}
	return pricesFromModelsDev(data, mdID)
}

// fetchModelsDevByID 按 provider id 直取（source=modelsdev:<id>）：自动判定并列时由用户
// 显式钉死，避免每次刷新都在两个候选之间摇摆 —— 同一 host 下不同产品线价不同。
func fetchModelsDevByID(id string) (livePrices, error) {
	data, err := fetchModelsDevData()
	if err != nil {
		return livePrices{}, err
	}
	if _, ok := data[id]; !ok {
		return livePrices{}, fmt.Errorf("models.dev 无 provider %q", id)
	}
	return pricesFromModelsDev(data, id)
}

// pricesFromModelsDev 取某家 provider 的价目（USD/1M tokens；全 0 = 无价，不写入）。
func pricesFromModelsDev(data map[string]modelsDevProvider, mdID string) (livePrices, error) {
	entry, ok := data[mdID]
	if !ok || len(entry.Models) == 0 {
		return livePrices{}, fmt.Errorf("models.dev 的 %s 无模型价目", mdID)
	}
	out := livePrices{source: "models.dev:" + mdID, byModel: map[string]provider.ModelPrice{}}
	for id, m := range entry.Models {
		p, ok := m.Cost.toPrice()
		if !ok {
			continue // 免费/无价条目：不写入（保持「无价」语义，不虚增成本）
		}
		out.byModel[id] = p
		out.byModel[strings.ToLower(id)] = p
	}
	return out, nil
}

// modelsDevProvider / modelsDevModel models.dev 快照里我们消费的字段（价目 + 端点）。
type modelsDevProvider struct {
	API    string                    `json:"api"`
	Models map[string]modelsDevModel `json:"models"`
}

type modelsDevModel struct {
	Cost *modelsDevCost `json:"cost"`
}

// modelsDevCost 一家 provider 对某模型的价目。除基础四段外，models.dev 还表达三类
// **结构化定价**（2026-11 实测 327 providers / 9656 models）：
//
//	tiers[]           上下文阶梯：每条是**完整四段** + tier.size 阈值（type 只有 context）
//	context_over_200k 同义（812 个模型与 tiers 重复；tiers 优先）
//	reasoning         思考 token 独立价（标量，USD/1M）
type modelsDevCost struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	Reasoning  *float64 `json:"reasoning"`
	// Tiers 上下文阶梯（按阈值选档，整单改价）。
	Tiers []modelsDevTier `json:"tiers"`
	// ContextOver200k 旧字段：等价于一条 size=200000 的 tier（仅当没有 tiers 时使用）。
	ContextOver200k *modelsDevCost `json:"context_over_200k"`
}

// modelsDevTier 一条阶梯：完整四段 + 阈值。
type modelsDevTier struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	Reasoning  *float64 `json:"reasoning"`
	Tier       struct {
		Type string `json:"type"`
		Size int64  `json:"size"`
	} `json:"tier"`
}

// toPrice 归一成 provider.ModelPrice（基础价 + 阶梯规则 + 思考独立价）。
// 全 0 = 价源未收录（保持「无价」，不虚增 0 元成本）。
func (c *modelsDevCost) toPrice() (provider.ModelPrice, bool) {
	if c == nil {
		return provider.ModelPrice{}, false
	}
	p := provider.ModelPrice{}
	if c.Input != nil {
		p.Input = *c.Input
	}
	if c.Output != nil {
		p.Output = *c.Output
	}
	if c.CacheRead != nil {
		p.CacheRead = *c.CacheRead
	}
	if c.CacheWrite != nil {
		p.CacheWrite = *c.CacheWrite
	}
	if c.Reasoning != nil && *c.Reasoning > 0 {
		p.Reasoning = c.Reasoning
	}
	var tiers []provider.CatalogTier
	for _, t := range c.Tiers {
		if t.Tier.Size <= 0 || (t.Tier.Type != "" && t.Tier.Type != "context") {
			continue
		}
		ct := provider.CatalogTier{MinPromptTokens: t.Tier.Size, Reasoning: t.Reasoning}
		if t.Input != nil {
			ct.Input = *t.Input
		}
		if t.Output != nil {
			ct.Output = *t.Output
		}
		if t.CacheRead != nil {
			ct.CacheRead = *t.CacheRead
		}
		if t.CacheWrite != nil {
			ct.CacheWrite = *t.CacheWrite
		}
		tiers = append(tiers, ct)
	}
	if len(tiers) == 0 && c.ContextOver200k != nil {
		o := c.ContextOver200k
		ct := provider.CatalogTier{MinPromptTokens: 200_000}
		if o.Input != nil {
			ct.Input = *o.Input
		}
		if o.Output != nil {
			ct.Output = *o.Output
		}
		if o.CacheRead != nil {
			ct.CacheRead = *o.CacheRead
		}
		if o.CacheWrite != nil {
			ct.CacheWrite = *o.CacheWrite
		}
		tiers = append(tiers, ct)
	}
	p = p.WithTiers(tiers)
	if p.Input <= 0 && p.Output <= 0 && len(p.Rules) == 0 {
		return p, false
	}
	return p, true
}

// fetchModelsDevData 拉 models.dev 全量快照（~4.7MB，按调用现拉；无本地缓存）。
func fetchModelsDevData() (map[string]modelsDevProvider, error) {
	body, err := priceRefreshGet(modelsDevPricesURL)
	if err != nil {
		return nil, err
	}
	var data map[string]modelsDevProvider
	if err := json.Unmarshal(body, &data); err != nil {
		return nil, fmt.Errorf("models.dev 响应解析失败: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("models.dev 价目为空")
	}
	return data, nil
}

// matchModelsDevProvider 在 models.dev 全量里挑出「这个端点」对应的那一家。
//
// 为什么不再比字符串（2026-11 补价失败的根因）：以前判据是 `provider.api` 与本地
// base_url **归一后完全相等**，而 opencode 把 api 从 `…/zen/go/v1` 改写成
// `…/inference/go/openai/v1` → 一条产品线整链断掉，用户看到的是「价源不可达？」。
// 端点身份要按结构判：
//
//	① 完全同源（归一后相等）—— 仍最权威，命中即用；
//	② 同 host + **已配置模型命中数**（同一 host 常有多条产品线，模型集合最像的那条才对）；
//	③ 路径词元重叠（/zen/go/v1 vs /inference/go/openai/v1 共享 "go"；vs /inference/openai/v1 只剩 v1）；
//	④ 同名 / 改名表（modelsDevProviderIDs）；
//	⑤ 仍并列 → **不猜**，返回候选让调用方报错（价错比无价更糟）。
func matchModelsDevProvider(data map[string]modelsDevProvider, provName, baseURL string, models []string) (string, []string) {
	want := normalizeEndpoint(baseURL)
	wantHost := endpointHost(baseURL)
	wantToks := pathTokens(baseURL)
	alias := modelsDevProviderIDs[provName]

	type cand struct {
		id      string
		exact   bool
		hits    int
		pathOv  int
		nameHit bool
	}
	var cands []cand
	for id, p := range data {
		c := cand{
			id:      id,
			nameHit: strings.EqualFold(id, provName) || (alias != "" && strings.EqualFold(id, alias)),
		}
		if want != "" && normalizeEndpoint(p.API) == want {
			c.exact = true
		}
		hostHit := wantHost != "" && endpointHost(p.API) == wantHost
		if !c.exact && !hostHit && !c.nameHit {
			continue
		}
		c.hits = modelHits(p.Models, models)
		c.pathOv = tokenOverlap(wantToks, pathTokens(p.API))
		cands = append(cands, c)
	}
	if len(cands) == 0 {
		return "", nil
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.exact != b.exact {
			return a.exact
		}
		if a.hits != b.hits {
			return a.hits > b.hits
		}
		if a.pathOv != b.pathOv {
			return a.pathOv > b.pathOv
		}
		if a.nameHit != b.nameHit {
			return a.nameHit
		}
		return a.id < b.id // 排序确定性（同分并列在下面被判为「不唯一」）
	})
	best := cands[0]
	for _, c := range cands[1:] {
		if c.exact == best.exact && c.hits == best.hits && c.pathOv == best.pathOv && c.nameHit == best.nameHit {
			ids := make([]string, 0, len(cands))
			for _, cc := range cands {
				ids = append(ids, cc.id)
			}
			sort.Strings(ids)
			return "", ids
		}
	}
	return best.id, nil
}

// modelHits 已配置模型在候选价目里的命中数（容忍网关的 vendor 前缀写法）。
func modelHits(ms map[string]modelsDevModel, models []string) int {
	if len(ms) == 0 || len(models) == 0 {
		return 0
	}
	fold := make(map[string]bool, len(ms))
	for id := range ms {
		fold[strings.ToLower(id)] = true
	}
	n := 0
	for _, m := range models {
		m = strings.TrimSpace(m)
		if fold[strings.ToLower(m)] {
			n++
			continue
		}
		if i := strings.LastIndex(m, "/"); i >= 0 && fold[strings.ToLower(m[i+1:])] {
			n++
		}
	}
	return n
}

// endpointHost URL → host（小写、去端口）。解析失败返回 ""。
func endpointHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// pathTokens URL 路径切词（忽略版本号与通用词）：通用词每条产品线都有，放进来只会稀释差异。
func pathTokens(raw string) []string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return nil
	}
	parts := strings.FieldsFunc(strings.ToLower(u.Path), func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == '.'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		switch p {
		case "", "v1", "v2", "v3", "v4", "api", "openai", "compatible":
			continue
		}
		out = append(out, p)
	}
	return out
}

// tokenOverlap 两个词元集合的交集大小。
func tokenOverlap(a, b []string) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	set := make(map[string]bool, len(b))
	for _, t := range b {
		set[t] = true
	}
	n := 0
	for _, t := range a {
		if set[t] {
			n++
		}
	}
	return n
}

// fetchOpenRouterPrices 拉 OpenRouter 自报价（公开端点，无需鉴权）。
// pricing 是**每 token** 的 USD 字符串（如 "0.00000015"）→ ×1e6 = USD/1M tokens。
func fetchOpenRouterPrices() (livePrices, error) {
	body, err := priceRefreshGet(openRouterPricesURL)
	if err != nil {
		return livePrices{}, err
	}
	var d struct {
		Data []struct {
			ID      string `json:"id"`
			Pricing struct {
				Prompt          string `json:"prompt"`
				Completion      string `json:"completion"`
				InputCacheRead  string `json:"input_cache_read"`
				InputCacheWrite string `json:"input_cache_write"`
				// Overrides 上下文阶梯（88/472 个模型有）：min_prompt_tokens + 每 token 完整四段。
				Overrides []struct {
					MinPromptTokens int    `json:"min_prompt_tokens"`
					Prompt          string `json:"prompt"`
					Completion      string `json:"completion"`
					InputCacheRead  string `json:"input_cache_read"`
					InputCacheWrite string `json:"input_cache_write"`
				} `json:"overrides"`
			} `json:"pricing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &d); err != nil {
		return livePrices{}, fmt.Errorf("openrouter 响应解析失败: %w", err)
	}
	if len(d.Data) == 0 {
		return livePrices{}, fmt.Errorf("openrouter 价目为空")
	}
	out := livePrices{source: "openrouter", byModel: map[string]provider.ModelPrice{}}
	for _, m := range d.Data {
		if m.ID == "" {
			continue
		}
		p := provider.ModelPrice{
			Input:      perTokenToPerMillion(m.Pricing.Prompt),
			Output:     perTokenToPerMillion(m.Pricing.Completion),
			CacheRead:  perTokenToPerMillion(m.Pricing.InputCacheRead),
			CacheWrite: perTokenToPerMillion(m.Pricing.InputCacheWrite),
		}
		var tiers []provider.CatalogTier
		for _, o := range m.Pricing.Overrides {
			if o.MinPromptTokens <= 0 {
				continue
			}
			tiers = append(tiers, provider.CatalogTier{
				MinPromptTokens: int64(o.MinPromptTokens),
				Input:           perTokenToPerMillion(o.Prompt),
				Output:          perTokenToPerMillion(o.Completion),
				CacheRead:       perTokenToPerMillion(o.InputCacheRead),
				CacheWrite:      perTokenToPerMillion(o.InputCacheWrite),
			})
		}
		p = p.WithTiers(tiers)
		if p.Input <= 0 && p.Output <= 0 && len(p.Rules) == 0 {
			continue // ":free" 等免费条目
		}
		out.byModel[m.ID] = p
		out.byModel[strings.ToLower(m.ID)] = p
	}
	return out, nil
}

// perTokenToPerMillion 每 token 的 USD（字符串）→ USD/1M tokens。解析失败按 0（不计费）。
func perTokenToPerMillion(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v * 1e6
}

// isOpenRouterEndpoint 端点是否 OpenRouter（判据是 base_url 而非 provider 名 —— 同一端点
// 可配成自定义名）。
func isOpenRouterEndpoint(baseURL string) bool {
	return strings.Contains(strings.ToLower(baseURL), "openrouter.ai")
}

// normalizeEndpoint 端点归一（协议无关、去尾斜杠、小写）：base_url 与 models.dev 的
// provider.api 未必逐字相同（一个带 /v1、一个不带），故只比 host+path 的归一形式。
func normalizeEndpoint(u string) string {
	s := strings.ToLower(strings.TrimSpace(u))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	return strings.TrimRight(s, "/")
}

// priceRefreshGet 拉价目文件（自报 UA；限制读取体积防异常端点刷爆内存）。
func priceRefreshGet(url string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", priceRefreshUA)
	resp, err := priceRefreshClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("拉取 %s 失败: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("拉取 %s 失败: HTTP %d", url, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20)) // 上限 32MB
	if err != nil {
		return nil, fmt.Errorf("读取 %s 响应失败: %w", url, err)
	}
	return body, nil
}
