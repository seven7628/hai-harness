// model_catalog.go —— 端点自描述模型目录：GET /models 里带的价 / 窗口 / 上限 / 模态 / 推理。
//
// 为什么单独一层：OpenAI 兼容规范只规定 id/created/owned_by，但**聚合型网关普遍在
// /models 里自报价目**（OpenCode Zen：cost.text.input.price + cache.read，还带分时
// multipliers；OpenRouter：pricing 每 token 字符串）。端点自报价是「这个端点卖多少钱」
// 的第一方事实，比任何目录（models.dev）都权威，且**不需要把网关模型名映射回上游名** ——
// 模型 id 就是调用时用的 id。
//
// 拉模型列表时顺手解析：新模型落地即带价 + 真实窗口/上限/模态，不用等发版，也不用再点
// 「从价源补价」再赌一次目录匹配（见 desktop/bridge/price_refresh.go 的端点判定）。
package provider

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ModelCatalogEntry 端点 /models 的一条自描述。
//
// Cost=nil 表示该端点**没有**为这个模型报出可用价（≠ 免费）—— 与 ModelInfo.Cost 全 0
// 的语义一致：不知道价，交给目录/厂商族兜底，不虚增成本。
type ModelCatalogEntry struct {
	ID            string
	Cost          *ModelPrice // 基础价 + Rules（条件倍率，见 price_schedule.go）
	ContextWindow int64
	MaxTokens     int64
	Inputs        []string // ["text"] / ["text","image"]（ModelInfo.Inputs 口径）
	// Outputs 端点自描述的输出模态（2026-12-10）。nil = 端点没声明（≠ 只出文本）。
	// 两种已知形状：OpenAI 风格 modalities.output、OpenRouter 的 architecture.output_modalities。
	Outputs   []string
	Reasoning bool
	// ServiceTiers 端点声明支持的服务档位（"fast" / "priority" / …）。空 = 不声明。
	ServiceTiers []string
	// Unmodeled 端点报了本 Harness **不认识**的定价条件（如按模态分档的 factor 对象、
	// 未知的 when 谓词）。此时受影响的规则被丢弃（不猜），并把事实留在这里 ——
	// 「少算且看得见」优于「按猜的倍率算」。展示层据此提示成本可能是估算。
	Unmodeled string
}

// ListModelsCatalog 拉端点模型目录（自报价 + 能力）。与 ListModelsWithCapabilities
// 同一请求，只是不把自描述字段丢掉。
func ListModelsCatalog(ctx context.Context, baseURL, apiKey string, capabilities OpenAICompatCapabilities) ([]ModelCatalogEntry, error) {
	return listModelsCatalogWithClient(ctx, http.DefaultClient, baseURL, apiKey, capabilities)
}

// ListModelsCatalogWithClient 同 ListModelsCatalog，但用自定义 client（OAuth 注入 transport）。
func ListModelsCatalogWithClient(ctx context.Context, client *http.Client, baseURL, apiKey string, capabilities OpenAICompatCapabilities) ([]ModelCatalogEntry, error) {
	return listModelsCatalogWithClient(ctx, client, baseURL, apiKey, capabilities)
}

func listModelsCatalogWithClient(ctx context.Context, client *http.Client, baseURL, apiKey string, capabilities OpenAICompatCapabilities) ([]ModelCatalogEntry, error) {
	body, err := fetchModelsBody(ctx, client, baseURL, apiKey, capabilities)
	if err != nil {
		return nil, err
	}
	return parseModelCatalog(body)
}

// catalogModel /models 的一条原始记录（只建模我们消费的字段，其余忽略）。
type catalogModel struct {
	ID         string          `json:"id"`
	Limit      catalogLimit    `json:"limit"`
	Modalities catalogModality `json:"modalities"`
	// Architecture OpenRouter 形状：模态在 architecture 里，不在 modalities。
	Architecture struct {
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	Capability struct {
		Reasoning struct {
			Supported bool `json:"supported"`
		} `json:"reasoning"`
		// ServiceTier 端点声明支持的服务档位（如 OpenCode Zen 的 ["fast"]）。
		// 空 = 不声明 → 默认不发 service_tier（门控见 service_tier.go）。
		ServiceTier []string `json:"service_tier"`
	} `json:"capabilities"`
	Cost    json.RawMessage `json:"cost"`    // Zen 形状：{text:{input:{price,cache:{read}},output:{price}}}
	Pricing json.RawMessage `json:"pricing"` // OpenRouter 形状：{prompt,completion,input_cache_read} 每 token
}

type catalogLimit struct {
	Context int64 `json:"context"`
	Output  int64 `json:"output"`
}

type catalogModality struct {
	Input  []string `json:"input"`
	Output []string `json:"output"`
}

// catalogCost Zen 自报价（USD / 1M tokens，与 ModelPrice 同单位）。
type catalogCost struct {
	Text struct {
		Input struct {
			Price flexFloat `json:"price"`
			Cache struct {
				Read  flexFloat `json:"read"`
				Write flexFloat `json:"write"`
			} `json:"cache"`
		} `json:"input"`
		Output struct {
			Price flexFloat `json:"price"`
		} `json:"output"`
	} `json:"text"`
	// Multipliers 条件倍率（OpenCode Zen 的 multipliers；见 price_schedule.go 的三类语义）。
	Multipliers []json.RawMessage `json:"multipliers"`
}

// catalogPricing OpenRouter 自报价（**每 token** 的 USD 字符串）。
type catalogPricing struct {
	Prompt          string `json:"prompt"`
	Completion      string `json:"completion"`
	InputCacheRead  string `json:"input_cache_read"`
	InputCacheWrite string `json:"input_cache_write"`
}

// flexFloat 容忍「数字 / 数字字符串」两种写法；认不出就记 0（= 该段无价），
// 不因为一个字段的形态怪就整表解析失败 —— 价目是锦上添花，模型列表本身不能丢。
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		*f = flexFloat(v)
		return nil
	}
	*f = 0
	return nil
}

// parseModelCatalog 解析 /models 响应（{data:[…]}；部分网关直接给数组）。
func parseModelCatalog(body []byte) ([]ModelCatalogEntry, error) {
	var list struct {
		Data []catalogModel `json:"data"`
	}
	rows := []catalogModel(nil)
	if err := json.Unmarshal(body, &list); err != nil {
		// 少数兼容端点直接返回数组（非 OpenAI 信封）—— 再试一次，仍失败才算解析错误。
		var bare []catalogModel
		if berr := json.Unmarshal(body, &bare); berr != nil {
			return nil, err
		}
		rows = bare
	} else {
		rows = list.Data
	}
	out := make([]ModelCatalogEntry, 0, len(rows))
	for _, m := range rows {
		if m.ID == "" {
			continue
		}
		cost, unmodeled := m.cost()
		out = append(out, ModelCatalogEntry{
			ID:            m.ID,
			Cost:          cost,
			ContextWindow: m.Limit.Context,
			MaxTokens:     m.Limit.Output,
			Inputs:        m.inputs(),
			Outputs:       m.outputs(),
			Reasoning:     m.Capability.Reasoning.Supported,
			ServiceTiers:  m.Capability.ServiceTier,
			Unmodeled:     unmodeled,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// cost 取端点自报价（两种已知形状），拿不到返回 nil。
func (m catalogModel) cost() (*ModelPrice, string) {
	p := ModelPrice{}
	unmodeled := ""
	if len(m.Cost) > 0 {
		var c catalogCost
		if err := json.Unmarshal(m.Cost, &c); err == nil {
			p.Input = float64(c.Text.Input.Price)
			p.CacheRead = float64(c.Text.Input.Cache.Read)
			p.CacheWrite = float64(c.Text.Input.Cache.Write)
			p.Output = float64(c.Text.Output.Price)
			rules, note := parsePriceRules(c.Multipliers)
			p.Rules = rules
			unmodeled = note
		}
	}
	if p.Input <= 0 && p.Output <= 0 && len(m.Pricing) > 0 {
		var pr catalogPricing
		if err := json.Unmarshal(m.Pricing, &pr); err == nil {
			p.Input = perTokenToPerMillion(pr.Prompt)
			p.Output = perTokenToPerMillion(pr.Completion)
			p.CacheRead = perTokenToPerMillion(pr.InputCacheRead)
			p.CacheWrite = perTokenToPerMillion(pr.InputCacheWrite)
		}
	}
	if p.Input <= 0 && p.Output <= 0 {
		return nil, unmodeled // 端点没报价 / 全 0（免费条目）：保持「无价」语义
	}
	return &p, unmodeled
}

// parsePriceRules 把端点的 multipliers 解析成归一化条件树（见 price_schedule.go）。
//
// 原则：**认识的规则全接，不认识的条件整条丢弃并留痕** —— 按猜的倍率计费比少算更难发现
// （少算至少报表里看得见「有未建模条件」）。
func parsePriceRules(raws []json.RawMessage) ([]PriceRule, string) {
	if len(raws) == 0 {
		return nil, ""
	}
	var (
		rules []PriceRule
		notes []string
	)
	for _, raw := range raws {
		rule, ok, note := parsePriceRule(raw)
		if note != "" {
			notes = append(notes, note)
		}
		if ok {
			rules = append(rules, rule)
		}
	}
	return rules, strings.Join(notes, "；")
}

// parsePriceRule 单条 {"when": …, "factor": …}。
func parsePriceRule(raw json.RawMessage) (PriceRule, bool, string) {
	var one struct {
		When   json.RawMessage `json:"when"`
		Factor json.RawMessage `json:"factor"`
	}
	if err := json.Unmarshal(raw, &one); err != nil {
		return PriceRule{}, false, "multiplier 无法解析"
	}
	factor, note := parseFactor(one.Factor)
	if factor <= 0 {
		return PriceRule{}, false, firstNonEmpty(note, "multiplier 缺少有效 factor")
	}
	match, ok, note := parsePriceWhen(one.When)
	if !ok {
		return PriceRule{}, false, note
	}
	return PriceRule{Match: match, Factor: factor}, true, ""
}

// parseFactor factor 可能是数字（2）或按模态分档的对象（{"text": 2}）。
// 后者只认 text；其它模态有不同倍率时留痕（本 Harness 计费是单一价向量，拆不了）。
func parseFactor(raw json.RawMessage) (float64, string) {
	if len(raw) == 0 {
		return 0, "multiplier 缺少 factor"
	}
	var f float64
	if err := json.Unmarshal(raw, &f); err == nil {
		return f, ""
	}
	var byModality map[string]float64
	if err := json.Unmarshal(raw, &byModality); err != nil {
		return 0, "multiplier 的 factor 形态不认识"
	}
	text, hasText := byModality["text"]
	note := ""
	if !hasText && len(byModality) > 0 {
		for _, v := range byModality {
			text = v
			break
		}
	}
	for k, v := range byModality {
		if k != "text" && v != text {
			note = "multiplier 按模态分档（factor." + k + " 与 text 不同）"
			break
		}
	}
	return text, note
}

// parsePriceWhen 条件树：utc_days / utc_hours / date / service_tier 为标量谓词，
// all 为合取、any 为析取；未知谓词 → 整条规则丢弃并留痕。
func parsePriceWhen(raw json.RawMessage) (PriceMatch, bool, string) {
	var m PriceMatch
	if len(raw) == 0 {
		return m, true, "" // 无条件 = 恒成立（罕见，但语义明确）
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return m, false, "multiplier 的 when 无法解析"
	}
	for key, val := range fields {
		switch key {
		case "utc_days":
			var d struct {
				In []string `json:"in"`
			}
			if json.Unmarshal(val, &d) != nil {
				return m, false, "multiplier 的 utc_days 无法解析"
			}
			for _, name := range d.In {
				if wd, ok := weekdayByName(name); ok {
					m.Days = append(m.Days, wd)
				}
			}
		case "utc_hours":
			r, ok := parseHourRange(val)
			if !ok {
				return m, false, "multiplier 的 utc_hours 无法解析"
			}
			m.Hours = append(m.Hours, r)
		case "date":
			var d struct {
				GTE string `json:"gte"`
				LT  string `json:"lt"`
			}
			if json.Unmarshal(val, &d) != nil {
				return m, false, "multiplier 的 date 无法解析"
			}
			m.DateFrom, m.DateTo = d.GTE, d.LT
		case "service_tier":
			var d struct {
				Equals string `json:"equals"`
			}
			if json.Unmarshal(val, &d) != nil {
				return m, false, "multiplier 的 service_tier 无法解析"
			}
			m.ServiceTier = d.Equals
		case "all", "any":
			var items []json.RawMessage
			if json.Unmarshal(val, &items) != nil {
				return m, false, "multiplier 的 " + key + " 无法解析"
			}
			for _, item := range items {
				sub, ok, note := parsePriceWhen(item)
				if !ok {
					return m, false, note
				}
				if key == "all" {
					m.All = append(m.All, sub)
				} else {
					m.Any = append(m.Any, sub)
				}
			}
		default:
			return m, false, "multiplier 的 when." + key + " 未建模"
		}
	}
	return m, true, ""
}

// parseHourRange "01:00" → 分钟；缺 gte/lt 表示该端不限（端点用 all 里两条拼一个区间）。
func parseHourRange(raw json.RawMessage) (HourRange, bool) {
	var d struct {
		GTE string `json:"gte"`
		LT  string `json:"lt"`
	}
	if json.Unmarshal(raw, &d) != nil {
		return HourRange{}, false
	}
	r := HourRange{From: -1, To: -1}
	if d.GTE != "" {
		v, ok := parseClockMinute(d.GTE)
		if !ok {
			return HourRange{}, false
		}
		r.From = v
	}
	if d.LT != "" {
		v, ok := parseClockMinute(d.LT)
		if !ok {
			return HourRange{}, false
		}
		r.To = v
	}
	return r, true
}

// parseClockMinute "HH:MM" / "HH:MM:SS" → 当天分钟数。
func parseClockMinute(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	t, err := time.Parse("15:04", s)
	if err != nil {
		t, err = time.Parse("15:04:05", s)
		if err != nil {
			return 0, false
		}
	}
	return t.Hour()*60 + t.Minute(), true
}

func weekdayByName(s string) (time.Weekday, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "sun", "sunday":
		return time.Sunday, true
	case "mon", "monday":
		return time.Monday, true
	case "tue", "tuesday":
		return time.Tuesday, true
	case "wed", "wednesday":
		return time.Wednesday, true
	case "thu", "thursday":
		return time.Thursday, true
	case "fri", "friday":
		return time.Friday, true
	case "sat", "saturday":
		return time.Saturday, true
	}
	return 0, false
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// inputs 模态归一（端点给 "image/png" 这类 MIME，ModelInfo.Inputs 用 "text"/"image"）。
func (m catalogModel) inputs() []string {
	if len(m.Modalities.Input) == 0 {
		return nil
	}
	out := []string{"text"}
	for _, in := range m.Modalities.Input {
		if strings.HasPrefix(strings.ToLower(in), "image") {
			out = append(out, "image")
			break
		}
	}
	return out
}

// outputs 输出模态归一：modalities.output ∪ architecture.output_modalities。
// 端点没声明 → nil（**不要**兜底成 ["text"]：那会把「不知道」说成「只出文本」）。
func (m catalogModel) outputs() []string {
	raw := append([]string{}, m.Modalities.Output...)
	raw = append(raw, m.Architecture.OutputModalities...)
	if len(raw) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(raw))
	for _, o := range raw {
		o = strings.ToLower(strings.TrimSpace(o))
		var norm string
		switch {
		case strings.HasPrefix(o, "image"):
			norm = "image"
		case strings.HasPrefix(o, "text"):
			norm = "text"
		default:
			continue // audio/video 等本阶段不建模，忽略（不猜）
		}
		if !seen[norm] {
			seen[norm] = true
			out = append(out, norm)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// perTokenToPerMillion 每 token 的 USD（字符串）→ USD/1M tokens。解析失败按 0。
func perTokenToPerMillion(s string) float64 {
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v * 1e6
}
