package billing

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed presets.json
var presetsJSON []byte

// WindowSpec 窗口字段声明。支持两种形状：
//   - map（OpenCode Zen）：`{"rolling":{"percent":0,"status":"ok","resetsAt":"…"}, …}`
//   - list（GLM / MiniMax / Claude）：`[{type:"…", percentage:12, nextResetTime:…}, …]`
//
// 字段值都是「路径或字段名」，`a|b` 表示按顺序取第一个存在的（各厂商命名不统一）。
type WindowSpec struct {
	Path    string            `json:"path"`
	Mode    string            `json:"mode"` // map（默认）| list
	Key     string            `json:"key"`  // list 模式：每个元素里取 key 的字段
	Percent string            `json:"percent"`
	Status  string            `json:"status"`
	Reset   string            `json:"reset"`
	Labels  map[string]string `json:"labels"` // 窗口 key → 展示名（rolling→5h 等）
	// Scale 读数的刻度：""/percent = 0..100（默认），fraction = 0..1（上游给的是比例而不是百分比）。
	// **必须显式声明**：按「值 ≤1 就乘 100」猜会在 1% 上翻车 —— OpenCode 的 percent 是
	// 「0..100 的整数」（docs/console/go#usage），刚用 1% 时正好返回 1，放大成 100% 就是
	// 「没怎么用却满额」。1% 与满额在数值上本来就无法区分。
	Scale string `json:"scale,omitempty"`
	// Invert 上游给的是「剩余百分比」而不是「已用」（Copilot / MiniMax）：取 100-x。
	// 不做这个转换的后果是**方向反了**——满额时显示 100%，正好与真实情况相反。
	Invert bool `json:"invert,omitempty"`
	// Items 一行（list 元素 / map 值）里的多个窗口。MiniMax 的 model_remains 每行同时
	// 带「5h（current_interval_*）」与「weekly（current_weekly_*）」两套字段。声明 items 后
	// 顶层 Percent/Status/Reset 不再使用，每个 item 各自展开成一个 Window（Key 前缀 =
	// item.Key，行 key 作为后缀，如 5h:general）。某行没有该窗口的字段（M Plan 的 video
	// 只有周窗）时**跳过**该 item，不伪造一个「读数缺失」的窗口。
	Items []WindowItem `json:"items,omitempty"`
}

// WindowItem 多窗口行里的一个窗口（见 WindowSpec.Items）。
type WindowItem struct {
	Key     string `json:"key"`             // 窗口键（display/排序用；空 = wN）
	Label   string `json:"label,omitempty"` // 展示名（空 = 沿用行标签）
	Percent string `json:"percent"`         // 百分比路径（scale/invert 同 WindowSpec）
	Status  string `json:"status,omitempty"`
	Reset   string `json:"reset,omitempty"`
}

// Preset 一家 provider 的查询声明（presets.json 的一条）。
type Preset struct {
	ID     string `json:"id,omitempty"`
	Shape  string `json:"shape"` // balance | quota | openai_dashboard | report
	Source string `json:"source"`
	// Host 允许发凭证的 host。与 base_url 的 host 不一致时**不发送**（见包注释规则 1）。
	Host string `json:"host,omitempty"`
	Path string `json:"path,omitempty"`
	// Paths openai_dashboard 专用：[subscription, usage]。
	Paths []string `json:"paths,omitempty"`
	Auth  string   `json:"auth,omitempty"` // bearer（默认）| raw | x-api-key | oauth | none
	Unit  string   `json:"unit,omitempty"` // "" | cents（new-api 的 total_usage 是分）
	// LimitSentinel 哨兵阈值：>= 它视为「无限」（new-api 用 1e8 表示不限额）。
	LimitSentinel float64 `json:"limit_sentinel,omitempty"`
	// VerifiedBy 证据等级：live（本机实测）/ docs（官方文档）/ reference（同源参考实现，未实测）。
	// 非 live 的在 UI 上标「实验」—— 端点随时可能变。
	VerifiedBy string `json:"verified_by,omitempty"`

	// —— 字段路径（balance / report 形状）——
	Balance         string `json:"balance,omitempty"` // 剩余
	Limit           string `json:"limit,omitempty"`
	Used            string `json:"used,omitempty"`
	Currency        string `json:"currency,omitempty"`         // 币种字段路径；`$CNY` 前缀表示字面量
	CurrencyDefault string `json:"currency_default,omitempty"` // 响应无币种时的默认值（默认 USD）

	Windows *WindowSpec `json:"windows,omitempty"`
}

func (p Preset) kind() Kind {
	switch p.Shape {
	case "balance", "openai_dashboard":
		return KindBalance
	case "quota":
		return KindQuota
	case "report":
		return KindReport
	}
	return KindNone
}

type presetsFile struct {
	SchemaVersion int               `json:"schema_version"`
	Presets       map[string]Preset `json:"presets"`
	Generic       []Preset          `json:"generic"`
}

var (
	presetsOnce sync.Once
	presetsByID map[string]Preset
	generic     []Preset
	presetsErr  error
)

func loadPresets() {
	presetsOnce.Do(func() {
		var f presetsFile
		if err := json.Unmarshal(presetsJSON, &f); err != nil {
			presetsErr = fmt.Errorf("billing/presets.json 解析失败: %w", err)
			return
		}
		presetsByID = f.Presets
		generic = f.Generic
	})
}

// PresetFor 按 provider id 取声明（不校验 host —— 调用方用 Fetch，host 校验在那边）。
func PresetFor(providerID string) (Preset, bool) {
	loadPresets()
	if presetsErr != nil {
		return Preset{}, false
	}
	p, ok := presetsByID[strings.ToLower(strings.TrimSpace(providerID))]
	return p, ok
}

// Presets 全部声明（排障 / 文档用）。
func Presets() map[string]Preset {
	loadPresets()
	out := make(map[string]Preset, len(presetsByID))
	for k, v := range presetsByID {
		out[k] = v
	}
	return out
}

func presetFor(providerID string) (Preset, bool) { return PresetFor(providerID) }

// PresetForHost 按 base_url 的 host 复用声明。
//
// 为什么需要：同一家可以被加多次（opencode / opencode2 / opencode3，各自配不同 key、再改显示名）。
// PresetFor 只在预设 id 与 settings 里的 provider id 恰好相等时命中，换个 id 就查不到额度 ——
// 而「同一个 host」是唯一敢复用声明的判据：它同时就是安全规则本身（凭证只发自家 host）。
//
// 多条声明共用同一 host 时：优先 id 是 provider id 前缀的那条（opencode2 → opencode，取最长前缀），
// 否则放弃 —— 猜错口径会把别家产品的额度显示成你的，比「不支持」糟得多。
//
// 与 provider.ProviderIDForBaseURL 是同一心智模型（那里的三道指纹是协议形状，这里只认 billing 声明），
// 不直接调它：billing 只应认识自己的 presets.json，反向耦合会让「加一条声明」变成改两个包。
func PresetForHost(host, providerID string) (Preset, bool) {
	loadPresets()
	if presetsErr != nil {
		return Preset{}, false
	}
	host = strings.ToLower(strings.TrimSpace(host))
	id := strings.ToLower(strings.TrimSpace(providerID))
	if host == "" {
		return Preset{}, false
	}
	var ids []string
	for k, p := range presetsByID {
		if strings.EqualFold(strings.TrimSpace(p.Host), host) {
			ids = append(ids, k)
		}
	}
	switch len(ids) {
	case 0:
		return Preset{}, false
	case 1:
		return presetsByID[ids[0]], true
	}
	sort.Strings(ids)
	best := ""
	for _, k := range ids {
		if id != "" && strings.HasPrefix(id, k) && len(k) > len(best) {
			best = k
		}
	}
	if best == "" {
		return Preset{}, false
	}
	return presetsByID[best], true
}

// resolvePreset 决定这次抓取用哪条声明：
//  1. id 精确命中且 host 一致（正常路径 —— 内置那几家）；
//  2. 否则按 host 复用（用户把同一家加成 opencode2/opencode3 这种）；
//  3. 都没有 → 调用方走 generic 探测。
func resolvePreset(providerID, host string) (Preset, bool) {
	if p, ok := presetFor(providerID); ok && strings.EqualFold(strings.TrimSpace(p.Host), host) {
		return p, true
	}
	return PresetForHost(host, providerID)
}

// genericPreset 未声明 provider 的同 origin 探测（new-api / one-api 家族）。
func genericPreset() (Preset, bool) {
	loadPresets()
	for _, p := range generic {
		if p.Shape == "openai_dashboard" {
			return p, true
		}
	}
	return Preset{}, false
}

// —— 路径取值 ——

// lookup 按 `a.b[0].c` 取值；path 为空返回 nil。
// 也支持 `a|b`：依次尝试，返回第一个存在且非 nil 的。
func lookup(doc any, path string) any {
	if path == "" {
		return nil
	}
	for _, alt := range strings.Split(path, "|") {
		if v := lookupOne(doc, strings.TrimSpace(alt)); v != nil {
			return v
		}
	}
	return nil
}

func lookupOne(doc any, path string) any {
	cur := doc
	for _, seg := range strings.Split(path, ".") {
		if seg == "" {
			continue
		}
		// 段内可能有多个下标：limits[0][1]
		for {
			name, idx, rest := splitIndex(seg)
			if name != "" {
				m, ok := cur.(map[string]any)
				if !ok {
					return nil
				}
				cur = m[name]
			}
			if idx >= 0 {
				arr, ok := cur.([]any)
				if !ok || idx >= len(arr) {
					return nil
				}
				cur = arr[idx]
			}
			if rest == "" {
				break
			}
			seg = rest
		}
		if cur == nil {
			return nil
		}
	}
	return cur
}

// splitIndex 把 "limits[0]" 拆成 ("limits", 0, "")；"a[0][1]" → ("a",0,"[1]")。
func splitIndex(seg string) (name string, idx int, rest string) {
	idx = -1
	i := strings.IndexByte(seg, '[')
	if i < 0 {
		return seg, -1, ""
	}
	name = seg[:i]
	j := strings.IndexByte(seg[i:], ']')
	if j < 0 {
		return seg, -1, ""
	}
	if n, err := strconv.Atoi(seg[i+1 : i+j]); err == nil {
		idx = n
	}
	return name, idx, seg[i+j+1:]
}

// asFloat 数字归一：JSON 里的金额可能是字符串（DeepSeek 实测 "−0.02"）或整数。
func asFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	}
	return 0, false
}

func asString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case json.Number:
		return x.String()
	}
	return ""
}

// asTime 重置时间：RFC3339 字符串 / unix 秒 / unix 毫秒。
func asTime(v any) *time.Time {
	if v == nil {
		return nil
	}
	if f, ok := asFloat(v); ok {
		if f > 1e12 { // 毫秒
			f /= 1000
		}
		t := time.Unix(int64(f), 0)
		return &t
	}
	s := strings.TrimSpace(asString(v))
	if s == "" {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return &t
		}
	}
	return nil
}

// parseBalance A 形状：余额（+ 可选 limit/used）。
func parseBalance(snap *Snapshot, p Preset, doc any) error {
	cur := currencyOf(p, doc)
	if v, ok := asFloat(lookup(doc, p.Balance)); ok {
		snap.Balance = &Money{Amount: v, Currency: cur}
		snap.Currency = cur
	}
	if v, ok := asFloat(lookup(doc, p.Used)); ok {
		snap.Used = &Money{Amount: convertUnit(v, p.Unit), Currency: cur}
	}
	if v, ok := asFloat(lookup(doc, p.Limit)); ok {
		if p.LimitSentinel <= 0 || v < p.LimitSentinel {
			snap.Limit = &Money{Amount: convertUnit(v, p.Unit), Currency: cur}
		}
	}
	// 三家都没取到 = 字段路径已变（端点存在但形状变了）。
	if snap.Balance == nil && snap.Used == nil && snap.Limit == nil {
		return &FetchError{Code: ErrCodeEndpointChanged, Err: fmt.Errorf("响应中没有可识别的金额字段（%s）", p.Source)}
	}
	return nil
}

// parseQuota B 形状：窗口百分比。
func parseQuota(snap *Snapshot, p Preset, doc any) error {
	if p.Windows == nil {
		return &FetchError{Code: ErrCodeEndpointChanged, Err: fmt.Errorf("%s 声明缺少 windows", p.Source)}
	}
	// MiniMax 这类端点把业务错误塞在 HTTP 200 的 base_resp 里（鉴权失败 = 1004）：
	// 不先分流就会落到「响应中没有 model_remains」→ UI 显示「接口已变更」，把
	// 「这把 key 没有 Token Plan 额度权限」误报成端点改版。
	if code, msg, ok := baseRespFailure(doc); ok {
		err := fmt.Errorf("%s: base_resp.status_code=%d %s", p.Source, code, msg)
		switch code {
		case 1002: // 触发限流
			return &FetchError{Code: ErrCodeRateLimited, Err: err}
		case 1004, 1008: // 鉴权失败 / 余额（或无套餐额度）不足
			return &FetchError{Code: ErrCodeUnauthorized, Err: err}
		default:
			return &FetchError{Code: ErrCodeEndpointChanged, Err: err}
		}
	}
	w := p.Windows
	node := lookup(doc, w.Path)
	if node == nil {
		return &FetchError{Code: ErrCodeEndpointChanged, Err: fmt.Errorf("响应中没有 %s", w.Path)}
	}
	switch w.Mode {
	case "list":
		arr, ok := node.([]any)
		if !ok {
			return &FetchError{Code: ErrCodeEndpointChanged, Err: fmt.Errorf("%s 不是数组", w.Path)}
		}
		for i, el := range arr {
			key := strings.TrimSpace(asString(lookup(el, w.Key)))
			if key == "" {
				key = "w" + strconv.Itoa(i)
			}
			snap.Windows = append(snap.Windows, windowsFrom(el, w, key)...)
		}
	default: // map
		m, ok := node.(map[string]any)
		if !ok {
			return &FetchError{Code: ErrCodeEndpointChanged, Err: fmt.Errorf("%s 不是对象", w.Path)}
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys) // 固定顺序（rolling < weekly < monthly 按字母序恰好是 5h/week/month 的常见顺序）
		for _, k := range keys {
			snap.Windows = append(snap.Windows, windowsFrom(m[k], w, k)...)
		}
	}
	if len(snap.Windows) == 0 {
		return &FetchError{Code: ErrCodeEndpointChanged, Err: fmt.Errorf("%s 窗口为空", p.Source)}
	}
	snap.Kind = KindQuota
	return nil
}

// windowFrom 单窗口形状（未声明 Items）：key 即行 key。
func windowFrom(el any, w *WindowSpec, key string) Window {
	label := w.Labels[key]
	if label == "" {
		label = key
	}
	return windowFromPaths(el, w, key, label, w.Percent, w.Status, w.Reset)
}

// windowFromPaths 按具体字段路径构造一个窗口（Items / 单窗口共用）。
func windowFromPaths(el any, w *WindowSpec, key, label, percentPath, statusPath, resetPath string) Window {
	out := Window{Key: key, Label: label}
	if v, ok := asFloat(lookup(el, percentPath)); ok {
		// 刻度由声明给：只有写 scale=fraction 才乘 100（0..1 上游）。
		// 旧版按数值猜（v<=1 即 0..1），把「刚用 1%」的窗口放大成 100% —— 那是满额的样子。
		if w.Scale == "fraction" {
			v *= 100
		}
		if w.Invert {
			v = 100 - v
		}
		if v < 0 {
			v = 0
		}
		if v > 100 {
			v = 100
		}
		out.Percent = &v
	}
	if statusPath != "" {
		out.Status = strings.TrimSpace(asString(lookup(el, statusPath)))
	}
	if resetPath != "" {
		out.ResetsAt = asTime(lookup(el, resetPath))
	}
	return out
}

// windowsFrom 一行 → 一个或多个窗口（WindowSpec.Items）。
func windowsFrom(el any, w *WindowSpec, rowKey string) []Window {
	rowLabel := w.Labels[rowKey]
	if rowLabel == "" {
		rowLabel = rowKey
	}
	if len(w.Items) == 0 {
		return []Window{windowFrom(el, w, rowKey)}
	}
	out := make([]Window, 0, len(w.Items))
	for i, it := range w.Items {
		// 字段不存在 = 该行没有这个窗口（不是「上游没报读数」）→ 跳过。
		// 字段存在但值不可解析（字符串/ null）才保留 Percent=nil 的「读数缺失」语义。
		if it.Percent == "" || lookup(el, it.Percent) == nil {
			continue
		}
		key := strings.TrimSpace(it.Key)
		if key == "" {
			key = "w" + strconv.Itoa(i)
		}
		label := strings.TrimSpace(it.Label)
		if label == "" {
			label = rowLabel
		} else if rowLabel != "" && !strings.EqualFold(rowLabel, label) {
			label = rowLabel + " · " + label
		}
		out = append(out, windowFromPaths(el, w, key+":"+rowKey, label,
			it.Percent, it.Status, it.Reset))
	}
	return out
}

// baseRespFailure 识别「HTTP 200 + base_resp.status_code != 0」的业务错误信封
// （MiniMax / 部分国内平台）。返回 code、status_msg。
func baseRespFailure(doc any) (int, string, bool) {
	m, ok := doc.(map[string]any)
	if !ok {
		return 0, "", false
	}
	br, ok := m["base_resp"].(map[string]any)
	if !ok {
		return 0, "", false
	}
	code, ok := asFloat(br["status_code"])
	if !ok || code == 0 {
		return 0, "", false
	}
	return int(code), strings.TrimSpace(asString(br["status_msg"])), true
}

func currencyOf(p Preset, doc any) string {
	if p.Currency != "" {
		if strings.HasPrefix(p.Currency, "$") { // 字面量（如 $CNY）
			return strings.TrimPrefix(p.Currency, "$")
		}
		if s := strings.TrimSpace(asString(lookup(doc, p.Currency))); s != "" {
			return strings.ToUpper(s)
		}
	}
	if p.CurrencyDefault != "" {
		return p.CurrencyDefault
	}
	return "USD"
}

func convertUnit(v float64, unit string) float64 {
	if unit == "cents" {
		return v / 100
	}
	return v
}
