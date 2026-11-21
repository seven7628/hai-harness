package artifacts

// designsystem.go —— Design type 的设计系统文件（D3-A Slice 3，实施计划 §2 / §17.4 / §17.9）。
//
// 磁盘位置（**canonical 在产物区**，与 §17.4 的旧写法不同，这是实施计划 §2/§12-2 的
// 有意偏差，记录在此）：
//
//	artifacts/<name>/design-system.json     规范文件：模型可写、进快照/导出、随产物走
//	.artifacts/<id>/design-system.json      版本库镜像：publish 时原子写、版本无关、不 GC
//
// 为什么 canonical 不放版本库：它是**源码**（模型要能直接写它、diff 它、导出它），而
// 版本库对模型只读（§5.3）。镜像的存在只为"源码被删/换机器/只看版本库"时仍能读到
// 这一套设计系统 —— 读取顺序永远是「源码优先、镜像兜底」。
//
// 文件形状（schema 1，逐字就是下面这份；字段名是磁盘契约，改它必须升 schema）：
//
//	{
//	  "schema": 1,
//	  "tokens": {
//	    "color":   { "bg": "#0f1115", "fg": "#e6e9ef" },
//	    "spacing": { "sm": "8px", "md": "16px" },
//	    "radius":  { "md": "8px" },
//	    "font":    { "body": "14px/1.6 -apple-system" },
//	    "shadow":  { "card": "0 1px 2px rgba(0,0,0,.2)" },
//	    "z":       { "modal": 100 }
//	  },
//	  "components": [
//	    { "id": "card", "name": "卡片", "usage": "容器；不要嵌套超过 2 层", "props": ["title", "cover"] }
//	  ]
//	}
//
// 规则（每条都有测试）：
//   - token 名 `^[a-z][a-z0-9-]{0,31}$`；值必须是**单标量**（字符串或数字），不允许
//     `!important`、不允许空值、不允许对象/数组/布尔/null。§17.4 的"不允许逗号列表"
//     **不实现**：spec 自己的示例（shadow 的 rgba(…)、font 的字体栈）就带逗号，按逗号
//     拒绝会否掉文档里的合法写法。
//   - token 分类只有六个：color / spacing / radius / font / shadow / z（实施计划 §2 加 z）。
//   - CSS 变量名是 `--<分类>-<名>`（§17.4 的 `var(--color-bg)`）：所以**同名跨分类合法**
//     （color.sm 与 spacing.sm 是两个 token），同一个分类里重名是无效 JSON 语义 → 拒绝。
//   - 组件：`id` 必填（同一个名字正则）、全表唯一；`name`/`usage`/`props` 可选；
//     未知字段一律拒绝（schema 升级是加字段的唯一路径，静默丢弃会让模型以为写进去了）。
//   - 顶层未知字段同样拒绝；schema 比自己新 → 拒绝（与 design.json / NIDRegistry 同一条理由）。
//
// 发布行为（fail closed）：design 发布时**只要**产物根下有 design-system.json 就必须
// 解析通过，否则整次发布失败（ErrDesignSystemInvalid）—— 静默发布一套坏 tokens 会让
// 之后的 `var(--x)` 全部指向不存在的名字（L6），而模型拿到的错误已经太晚。文件不存在
// 时发布行为与 Slice 2 完全一致（DesignSystemRef 为 nil）。
//
// 读取语义（命令/工具共用 LoadDesignSystem）：产物不是 design 或两处都没有文件 →
// ErrDesignSystemNotFound；文件在但解析失败 → ErrDesignSystemInvalid（错误里带路径）。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// DesignSystemFile 设计系统的文件名（产物根下，§17.4）。
	DesignSystemFile = "design-system.json"
	// designSystemSchema 本进程读得懂的 design-system.json 版本。
	designSystemSchema = 1
	// designSystemTokenMax token/组件 id 的长度上限（`^[a-z][a-z0-9-]{0,31}$`）。
	designSystemTokenMax = 32
	// designSystemValueMax 单值长度上限：超过它的"单值"必然是误用（把一整段 CSS 塞进来了）。
	designSystemValueMax = 200
	// designSystemLabelMax 组件 name 的长度上限（人读的标签，中文也算字符）。
	designSystemLabelMax = 200
	// designSystemUsageMax 组件 usage 的长度上限（一句话用法，不是文档）。
	designSystemUsageMax = 1000
	// designSystemListMax 组件 props 的条数上限。
	designSystemListMax = 64
	// designSystemPropMax 单条 prop 的长度上限。
	designSystemPropMax = 64
	// designSystemTokensMax 一份设计系统的 token 总数上限（防一份文件把上下文吃光）。
	designSystemTokensMax = 500
	// designSystemComponentsMax 组件条数上限。
	designSystemComponentsMax = 200
	// DesignSystemBudgetChars `designsystem_get` 无选择器时的输出预算：8192 字符 ≈ 2K token
	// （与 codemode 的 charsPerToken=4 同一口径，§17.9 的"≤2K token"）。
	DesignSystemBudgetChars = 8192
	// designTokenNamePattern 给错误文案用的正则字面量（判定是手写的，见 ValidDesignTokenName）。
	designTokenNamePattern = `^[a-z][a-z0-9-]{0,31}$`
)

// DesignTokenCategories 规范分类顺序（输出、截断、摘要都按它，保证确定性）。
var DesignTokenCategories = []string{"color", "spacing", "radius", "font", "shadow", "z"}

// 两类失败必须分开：前者是"没有设计系统"（模型该去建一个），后者是"有但坏了"
// （模型该去修文件）。合并成一个码会让 404 与 500 在模型眼里变成同一件事。
var (
	// ErrDesignSystemNotFound 产物没有设计系统（不是 design 类型，或两处都没有文件）。
	ErrDesignSystemNotFound = errors.New("design system not found")
	// ErrDesignSystemInvalid 文件在，但解析/校验失败（fail closed 的唯一原因）。
	ErrDesignSystemInvalid = errors.New("design system invalid")
)

// DesignToken 一个 token（单值）。
//
// Value 用 json.RawMessage 而不是 string：z 分类是数字，重新编码成字符串会把它变成
// "100"（CSS 里能用，但工具/UI 再解析一次才知道它是数字）。原样转发字节最诚实。
type DesignToken struct {
	Category string          `json:"category"`
	Name     string          `json:"name"`
	Value    json.RawMessage `json:"value"`
	// Var 是这个 token 的 CSS 变量名（`--color-bg`，§17.4）。由分类+名推导，不落盘。
	Var string `json:"var"`
}

// DesignComponent 一个组件条目（§17.4 的形状）。
type DesignComponent struct {
	ID    string   `json:"id"`
	Name  string   `json:"name,omitempty"`
	Usage string   `json:"usage,omitempty"`
	Props []string `json:"props,omitempty"`
}

// DesignSystem 解析后的设计系统（只读模型；**不**用于回写文件）。
type DesignSystem struct {
	Schema     int
	Tokens     map[string]map[string]json.RawMessage
	Components []DesignComponent
}

// DesignSystemRef 设计系统的紧凑摘要（进 Artifact / `artifact_cmd_get`）。
//
// 为什么是"摘要"而不是整份文件：管理页/抽屉只需要"有没有、几类、多少个、变没变"，
// 一份几百 token 的设计系统塞进列表响应会让每屏多出几十 KB。
type DesignSystemRef struct {
	Schema int    `json:"schema"`
	Path   string `json:"path"` // 工作区相对 posix（规范位置）
	Hash   string `json:"hash"` // sha256(规范字节)：文件变即失效（§17.9 的摘要缓存口径）
	Tokens int    `json:"tokens"`
	// TokenCounts 六个分类恒在（含 0）：形状稳定，前端不必判空。
	TokenCounts map[string]int `json:"token_counts"`
	Components  int            `json:"components"`
}

// DesignSystemSource 一次读取的结果（原始字节 + 位置 + 是否来自镜像）。
type DesignSystemSource struct {
	Path   string // 工作区相对 posix（规范位置，即使读的是镜像也是它）
	Bytes  []byte // 规范字节（镜像就是这份的副本）
	Hash   string // sha256(Bytes)
	Mirror bool   // true = 源码缺失，读的是 store 镜像
}

// DesignSystemEnvelope 三种读取结果（全量 / 单 token / 单组件）共用的信封。
type DesignSystemEnvelope struct {
	ArtifactID     string   `json:"artifact_id"`
	Schema         int      `json:"schema"`
	Path           string   `json:"path"`
	Hash           string   `json:"hash"`
	TokenCount     int      `json:"token_count"`
	ComponentCount int      `json:"component_count"`
	Truncated      bool     `json:"truncated"`
	Warnings       []string `json:"warnings"`
}

// DesignSystemSnapshot 无选择器时的完整读模型（受预算裁剪）。
type DesignSystemSnapshot struct {
	DesignSystemEnvelope
	// Tokens 六个分类恒在（空分类是 {}，不是 null）：前端/脚本直接遍历。
	Tokens map[string]map[string]json.RawMessage `json:"tokens"`
	// Components 空数组是 []，不是 null（与 verify/runtime_errors 同一条）。
	Components []DesignComponent `json:"components"`
}

// DesignSystemTokenResult 单个 token 的读模型（§17.9 的 `{ok, token}`）。
type DesignSystemTokenResult struct {
	DesignSystemEnvelope
	Token DesignToken `json:"token"`
}

// DesignSystemComponentResult 单个组件的读模型。
type DesignSystemComponentResult struct {
	DesignSystemEnvelope
	Component DesignComponent `json:"component"`
}

// ValidDesignTokenName `^[a-z][a-z0-9-]{0,31}$`（token 名与组件 id 同一条规则）。
//
// 手写而不是 regexp：它会对每个 token 跑一次，而规则只有三条（首字母、字符集、长度）。
// 小写是硬要求：这个名字要变成 CSS 变量（`--color-bg`），而 CSS 变量大小写敏感。
func ValidDesignTokenName(s string) bool {
	if s == "" || len(s) > designSystemTokenMax {
		return false
	}
	if s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' {
			continue
		}
		return false
	}
	return true
}

// validDesignTokenCategory 六个规范分类之一。
func validDesignTokenCategory(cat string) bool {
	for _, c := range DesignTokenCategories {
		if c == cat {
			return true
		}
	}
	return false
}

// invalidf 包一层 ErrDesignSystemInvalid（调用方用 errors.Is 分流，不解析文案）。
func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDesignSystemInvalid, fmt.Sprintf(format, args...))
}

// DesignSystemPathFor 产物根下的规范文件路径（工作区相对 posix；root 可为空）。
func DesignSystemPathFor(root string) string {
	r := strings.TrimSpace(strings.ReplaceAll(root, "\\", "/"))
	if r == "" || r == "." || r == "/" {
		return DesignSystemFile
	}
	return path.Join(strings.TrimPrefix(r, "/"), DesignSystemFile)
}

// DesignSystemHash 规范字节的 sha256（十六进制）。摘要在 Artifact 里就是它。
func DesignSystemHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ParseDesignSystem 解析并校验 design-system.json（形状见文件头）。
//
// 为什么不用 json.Unmarshal 一把梭：它**静默接受重复键**（后者覆盖前者）。一份
// `{"color":{"bg":"#000","bg":"#fff"}}` 会被当成只有一个 bg，模型却以为自己定义了两条 ——
// 这种"看起来成功、实际丢了一条"正是本文件要拦的东西。所以走 token 流自己收键。
func ParseDesignSystem(b []byte) (DesignSystem, error) {
	ds := DesignSystem{Tokens: map[string]map[string]json.RawMessage{}, Components: []DesignComponent{}}
	dec := json.NewDecoder(bytes.NewReader(b))
	fields, order, err := decodeJSONObject(dec)
	if err != nil {
		return ds, invalidf("malformed JSON: %v", err)
	}
	for _, k := range order {
		switch k {
		case "schema", "tokens", "components":
		default:
			return ds, invalidf("unknown top-level field %q (allowed: schema, tokens, components)", k)
		}
	}
	if raw, ok := fields["schema"]; ok {
		var n int
		if err := json.Unmarshal(raw, &n); err != nil {
			return ds, invalidf("schema must be an integer (got %s)", strings.TrimSpace(string(raw)))
		}
		if n > designSystemSchema {
			return ds, invalidf("schema %d is newer than this build understands (%d)", n, designSystemSchema)
		}
		if n < 0 {
			return ds, invalidf("schema %d is not valid", n)
		}
		ds.Schema = n
	}
	if ds.Schema == 0 {
		// 缺 schema 按 1 读（与 ParseDesignManifest 同一条宽容），但**不**接受更大的版本。
		ds.Schema = designSystemSchema
	}
	if raw, ok := fields["tokens"]; ok {
		tokens, terr := parseDesignTokens(raw)
		if terr != nil {
			return ds, terr
		}
		ds.Tokens = tokens
	}
	if raw, ok := fields["components"]; ok {
		comps, cerr := parseDesignComponents(raw)
		if cerr != nil {
			return ds, cerr
		}
		ds.Components = comps
	}
	// 顶层对象之后还有内容 = 不是一份文件（拼接/截断都会长这样）。
	if tok, terr := dec.Token(); terr != io.EOF {
		return ds, invalidf("unexpected trailing content after the top-level object: %v", tok)
	}
	return ds, nil
}

// decodeJSONObject 收一个 JSON 对象（键→原始值 + 出现顺序），**重复键报错**。
func decodeJSONObject(dec *json.Decoder) (map[string]json.RawMessage, []string, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, nil, fmt.Errorf("expected a JSON object, got %v", tok)
	}
	out := map[string]json.RawMessage{}
	order := make([]string, 0, 8)
	for dec.More() {
		kt, kerr := dec.Token()
		if kerr != nil {
			return nil, nil, kerr
		}
		key, ok := kt.(string)
		if !ok {
			return nil, nil, fmt.Errorf("expected an object key, got %v", kt)
		}
		if _, dup := out[key]; dup {
			return nil, nil, fmt.Errorf("duplicate key %q", key)
		}
		var raw json.RawMessage
		if derr := dec.Decode(&raw); derr != nil {
			return nil, nil, derr
		}
		out[key] = raw
		order = append(order, key)
	}
	if _, err := dec.Token(); err != nil { // '}'
		return nil, nil, err
	}
	return out, order, nil
}

// decodeJSONArray 收一个 JSON 数组（原始元素）。
func decodeJSONArray(dec *json.Decoder) ([]json.RawMessage, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return nil, fmt.Errorf("expected a JSON array, got %v", tok)
	}
	out := []json.RawMessage{}
	for dec.More() {
		var raw json.RawMessage
		if derr := dec.Decode(&raw); derr != nil {
			return nil, derr
		}
		out = append(out, raw)
	}
	if _, err := dec.Token(); err != nil { // ']'
		return nil, err
	}
	return out, nil
}

// decodeRawObject 把一个原始值当对象再收一次（组件条目用：同样要抓重复键）。
func decodeRawObject(raw json.RawMessage) (map[string]json.RawMessage, []string, error) {
	return decodeJSONObject(json.NewDecoder(bytes.NewReader(raw)))
}

// parseDesignTokens 解析 tokens 分类表。
func parseDesignTokens(raw json.RawMessage) (map[string]map[string]json.RawMessage, error) {
	out := map[string]map[string]json.RawMessage{}
	cats, order, err := decodeJSONObject(json.NewDecoder(bytes.NewReader(raw)))
	if err != nil {
		return nil, invalidf("tokens: %v", err)
	}
	total := 0
	for _, cat := range order {
		if !validDesignTokenCategory(cat) {
			return nil, invalidf("tokens: unknown category %q (allowed: %s)", cat, strings.Join(DesignTokenCategories, ", "))
		}
		names, nameOrder, nerr := decodeJSONObject(json.NewDecoder(bytes.NewReader(cats[cat])))
		if nerr != nil {
			return nil, invalidf("tokens.%s: %v", cat, nerr)
		}
		m := make(map[string]json.RawMessage, len(names))
		for _, name := range nameOrder {
			if !ValidDesignTokenName(name) {
				return nil, invalidf("tokens.%s: token name %q does not match %s", cat, name, designTokenNamePattern)
			}
			if verr := validateDesignTokenValue(names[name]); verr != nil {
				return nil, invalidf("tokens.%s.%s: %v", cat, name, verr)
			}
			m[name] = names[name]
			total++
			if total > designSystemTokensMax {
				return nil, invalidf("tokens: more than %d tokens", designSystemTokensMax)
			}
		}
		out[cat] = m
	}
	return out, nil
}

// validateDesignTokenValue 单标量 + 长度/控制字符/!important（见文件头的规则）。
func validateDesignTokenValue(raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return fmt.Errorf("value is not valid JSON: %v", err)
	}
	switch val := v.(type) {
	case string:
		s := strings.TrimSpace(val)
		if s == "" {
			return errors.New("value is empty")
		}
		if len([]rune(s)) > designSystemValueMax {
			return fmt.Errorf("value is longer than %d characters", designSystemValueMax)
		}
		if strings.Contains(strings.ToLower(s), "!important") {
			return errors.New("value must not contain !important (tokens are single values)")
		}
		for _, r := range s {
			if r < 0x20 || r == 0x7f {
				return errors.New("value contains a control character")
			}
		}
	case float64:
		// 数字是合法的单值（z 分类的 `"modal": 100`）；不额外约束范围。
	default:
		return errors.New("value must be a string or a number (one scalar per token)")
	}
	return nil
}

// parseDesignComponents 解析 components 数组。
func parseDesignComponents(raw json.RawMessage) ([]DesignComponent, error) {
	items, err := decodeJSONArray(json.NewDecoder(bytes.NewReader(raw)))
	if err != nil {
		return nil, invalidf("components: %v", err)
	}
	if len(items) > designSystemComponentsMax {
		return nil, invalidf("components: more than %d entries", designSystemComponentsMax)
	}
	out := make([]DesignComponent, 0, len(items))
	seen := make(map[string]int, len(items))
	for i, item := range items {
		c, cerr := parseDesignComponent(item, i)
		if cerr != nil {
			return nil, cerr
		}
		if prev, dup := seen[c.ID]; dup {
			return nil, invalidf("components[%d].id %q duplicates components[%d]", i, c.ID, prev)
		}
		seen[c.ID] = i
		out = append(out, c)
	}
	return out, nil
}

func parseDesignComponent(raw json.RawMessage, idx int) (DesignComponent, error) {
	var c DesignComponent
	fields, order, err := decodeRawObject(raw)
	if err != nil {
		return c, invalidf("components[%d]: %v", idx, err)
	}
	for _, k := range order {
		switch k {
		case "id", "name", "usage", "props":
		default:
			return c, invalidf("components[%d]: unknown field %q (allowed: id, name, usage, props)", idx, k)
		}
	}
	idRaw, ok := fields["id"]
	if !ok {
		return c, invalidf("components[%d].id is required", idx)
	}
	if err := json.Unmarshal(idRaw, &c.ID); err != nil {
		return c, invalidf("components[%d].id must be a string", idx)
	}
	if !ValidDesignTokenName(c.ID) {
		return c, invalidf("components[%d].id %q does not match %s", idx, c.ID, designTokenNamePattern)
	}
	if raw, ok := fields["name"]; ok {
		if err := json.Unmarshal(raw, &c.Name); err != nil {
			return c, invalidf("components[%d].name must be a string", idx)
		}
		if len([]rune(c.Name)) > designSystemLabelMax {
			return c, invalidf("components[%d].name is longer than %d characters", idx, designSystemLabelMax)
		}
	}
	if raw, ok := fields["usage"]; ok {
		if err := json.Unmarshal(raw, &c.Usage); err != nil {
			return c, invalidf("components[%d].usage must be a string", idx)
		}
		if len([]rune(c.Usage)) > designSystemUsageMax {
			return c, invalidf("components[%d].usage is longer than %d characters", idx, designSystemUsageMax)
		}
	}
	if raw, ok := fields["props"]; ok {
		if err := json.Unmarshal(raw, &c.Props); err != nil {
			return c, invalidf("components[%d].props must be an array of strings", idx)
		}
		if len(c.Props) > designSystemListMax {
			return c, invalidf("components[%d].props has more than %d entries", idx, designSystemListMax)
		}
		for j, p := range c.Props {
			if strings.TrimSpace(p) == "" || len([]rune(p)) > designSystemPropMax {
				return c, invalidf("components[%d].props[%d] must be a non-empty string of at most %d characters", idx, j, designSystemPropMax)
			}
		}
	}
	return c, nil
}

// TokenCount token 总数。
func (d DesignSystem) TokenCount() int {
	n := 0
	for _, m := range d.Tokens {
		n += len(m)
	}
	return n
}

// TokenCounts 六个分类的数量（恒在，含 0）。
func (d DesignSystem) TokenCounts() map[string]int {
	out := make(map[string]int, len(DesignTokenCategories))
	for _, cat := range DesignTokenCategories {
		out[cat] = len(d.Tokens[cat])
	}
	return out
}

// Token 按分类+名取一个 token。
func (d DesignSystem) Token(category, name string) (DesignToken, bool) {
	raw, ok := d.Tokens[category][name]
	if !ok {
		return DesignToken{}, false
	}
	return DesignToken{Category: category, Name: name, Value: raw, Var: designTokenVar(category, name)}, true
}

// TokenLookup 一次 token 选择器的结果。
//
// Candidates 非空且 Found=false 表示**歧义**（裸名在多个分类下同名）：调用方该把候选
// 回给模型让它写成 `color.fg`，而不是猜一个。
type TokenLookup struct {
	Token      DesignToken
	Found      bool
	Candidates []string
}

// LookupToken 按选择器找 token：`color.fg`（分类.名）、裸名 `fg`（唯一时）、
// 或 CSS 变量写法 `--color-fg`（§17.4 的 var(--color-bg) 原样贴进来也能用）。
func (d DesignSystem) LookupToken(sel string) TokenLookup {
	s := strings.TrimSpace(sel)
	cssVar := strings.HasPrefix(s, "--")
	s = strings.TrimPrefix(s, "--")
	if s == "" {
		return TokenLookup{}
	}
	if i := strings.IndexByte(s, '.'); i > 0 && i < len(s)-1 {
		if t, ok := d.Token(s[:i], s[i+1:]); ok {
			return TokenLookup{Token: t, Found: true}
		}
		return TokenLookup{}
	}
	// CSS 变量原文（`--color-bg`）：分类前缀是 `--<分类>-`，名字里也可能有 `-`，
	// 所以按"已知分类 + 第一个分隔符"拆，而不是按最后一个 `-` 拆。
	if cssVar {
		for _, cat := range DesignTokenCategories {
			if !strings.HasPrefix(s, cat+"-") {
				continue
			}
			if t, ok := d.Token(cat, s[len(cat)+1:]); ok {
				return TokenLookup{Token: t, Found: true}
			}
		}
	}
	found := make([]DesignToken, 0, 2)
	for _, cat := range DesignTokenCategories {
		if t, ok := d.Token(cat, s); ok {
			found = append(found, t)
		}
	}
	switch len(found) {
	case 0:
		return TokenLookup{}
	case 1:
		return TokenLookup{Token: found[0], Found: true}
	default:
		ids := make([]string, 0, len(found))
		for _, t := range found {
			ids = append(ids, t.Category+"."+t.Name)
		}
		return TokenLookup{Candidates: ids}
	}
}

// Component 按 id 取组件。
func (d DesignSystem) Component(id string) (DesignComponent, bool) {
	for _, c := range d.Components {
		if c.ID == id {
			return c, true
		}
	}
	return DesignComponent{}, false
}

// designTokenVar CSS 变量名 `--<分类>-<名>`（§17.4 的 var(--color-bg)）。
func designTokenVar(category, name string) string {
	return "--" + category + "-" + name
}

// DesignSystemRefFor 构造紧凑摘要（path 是工作区相对 posix 的规范位置）。
func DesignSystemRefFor(relPath string, raw []byte, ds DesignSystem) *DesignSystemRef {
	return &DesignSystemRef{
		Schema:      ds.Schema,
		Path:        relPath,
		Hash:        DesignSystemHash(raw),
		Tokens:      ds.TokenCount(),
		TokenCounts: ds.TokenCounts(),
		Components:  len(ds.Components),
	}
}

// DesignSystemFromFiles 从一次发布的文件集合里取 design-system.json（产物根下）。
//
// 返回 ok=false 表示文件不存在 —— **不是错误**：没有设计系统是合法状态（§17.4）。
func DesignSystemFromFiles(files map[string][]byte, root string) (DesignSystem, []byte, bool, error) {
	rel := DesignSystemPathFor(root)
	raw, ok := files[rel]
	if !ok {
		return DesignSystem{}, nil, false, nil
	}
	ds, err := ParseDesignSystem(raw)
	if err != nil {
		return DesignSystem{}, nil, false, fmt.Errorf("%s: %w", rel, err)
	}
	return ds, raw, true, nil
}

// LoadDesignSystem 读一个产物的设计系统：**规范源码优先，store 镜像兜底**。
//
// wsRoot 为空（工具没有工作区根）时只读镜像；st 为 nil（SDK/测试装配）时只读源码。
// 错误：ErrDesignSystemNotFound（不是 design / 两处都没有）/ ErrDesignSystemInvalid（坏）。
func LoadDesignSystem(wsRoot string, st *Store, a Artifact) (DesignSystem, DesignSystemSource, error) {
	var zero DesignSystem
	if a.Type != TypeDesign {
		return zero, DesignSystemSource{}, fmt.Errorf("%w: %s is not a design artifact (type %q)",
			ErrDesignSystemNotFound, a.ID, a.Type)
	}
	rel, err := NormalizeRel(DesignSystemPathFor(ArtifactRootFor(a.Entry, a.Type)))
	if err != nil {
		return zero, DesignSystemSource{}, fmt.Errorf("artifacts: design system path: %w", err)
	}
	if strings.TrimSpace(wsRoot) != "" {
		abs := filepath.Join(wsRoot, filepath.FromSlash(rel))
		raw, rerr := os.ReadFile(abs)
		switch {
		case rerr == nil:
			ds, perr := ParseDesignSystem(raw)
			if perr != nil {
				return zero, DesignSystemSource{}, fmt.Errorf("%s: %w", rel, perr)
			}
			return ds, DesignSystemSource{Path: rel, Bytes: raw, Hash: DesignSystemHash(raw)}, nil
		case !errors.Is(rerr, fs.ErrNotExist):
			return zero, DesignSystemSource{}, fmt.Errorf("artifacts: read %s: %w", rel, rerr)
		}
	}
	if st != nil {
		raw, merr := st.ReadDesignSystemMirror(a.ID)
		if merr == nil {
			ds, perr := ParseDesignSystem(raw)
			if perr != nil {
				return zero, DesignSystemSource{}, fmt.Errorf("%s (store mirror): %w", rel, perr)
			}
			return ds, DesignSystemSource{Path: rel, Bytes: raw, Hash: DesignSystemHash(raw), Mirror: true}, nil
		}
		if !errors.Is(merr, ErrDesignSystemNotFound) {
			return zero, DesignSystemSource{}, merr
		}
	}
	return zero, DesignSystemSource{}, fmt.Errorf("%w: %s", ErrDesignSystemNotFound, rel)
}

// designSystemEnvelope 三种读取结果共用的信封（warnings 恒为 []）。
func designSystemEnvelope(id ArtifactID, file DesignSystemSource, ds DesignSystem) DesignSystemEnvelope {
	return DesignSystemEnvelope{
		ArtifactID:     string(id),
		Schema:         ds.Schema,
		Path:           file.Path,
		Hash:           file.Hash,
		TokenCount:     ds.TokenCount(),
		ComponentCount: len(ds.Components),
		Warnings:       []string{},
	}
}

// BuildDesignSystemSnapshot 无选择器时的完整读模型：全部 tokens + 全部 components，
// 超出 budgetChars（≈ budgetChars/4 token）时**先丢组件、再丢 token**，并如实回报
// truncated + warnings。
//
// 为什么先丢组件：tokens 是设计系统的最小骨架（颜色/间距/字号），组件条目带 usage
// 长文；骨架缺一条会让 `var(--x)` 的合法性判断失真，组件缺一条只是少一个示例。
func BuildDesignSystemSnapshot(id ArtifactID, file DesignSystemSource, ds DesignSystem, budgetChars int) DesignSystemSnapshot {
	if budgetChars <= 0 {
		budgetChars = DesignSystemBudgetChars
	}
	snap := DesignSystemSnapshot{
		DesignSystemEnvelope: designSystemEnvelope(id, file, ds),
		Tokens:               copyDesignTokens(ds.Tokens),
		Components:           append([]DesignComponent{}, ds.Components...),
	}
	totalTokens, totalComponents := ds.TokenCount(), len(ds.Components)
	droppedTokens, droppedComponents := 0, 0
	// 每次只丢一条：上限 = 全部条目 + 2，保证循环必然终止（即使 envelope 本身超预算）。
	for i := 0; i < totalTokens+totalComponents+2; i++ {
		b, err := json.Marshal(snap)
		if err != nil || len(b) <= budgetChars {
			break
		}
		if n := len(snap.Components); n > 0 {
			snap.Components = snap.Components[:n-1]
			droppedComponents++
			continue
		}
		if !dropLastDesignToken(snap.Tokens) {
			break
		}
		droppedTokens++
	}
	if droppedComponents > 0 {
		snap.Truncated = true
		snap.Warnings = append(snap.Warnings, fmt.Sprintf(
			"components truncated: %d of %d kept (output budget %d chars ≈ %d tokens)",
			len(snap.Components), totalComponents, budgetChars, budgetChars/4))
	}
	if droppedTokens > 0 {
		snap.Truncated = true
		snap.Warnings = append(snap.Warnings, fmt.Sprintf(
			"tokens truncated: %d of %d dropped (output budget %d chars ≈ %d tokens)",
			droppedTokens, totalTokens, budgetChars, budgetChars/4))
	}
	return snap
}

// BuildDesignSystemTokenResult 单个 token 的读模型。
func BuildDesignSystemTokenResult(id ArtifactID, file DesignSystemSource, ds DesignSystem, tok DesignToken) DesignSystemTokenResult {
	return DesignSystemTokenResult{DesignSystemEnvelope: designSystemEnvelope(id, file, ds), Token: tok}
}

// BuildDesignSystemComponentResult 单个组件的读模型。
func BuildDesignSystemComponentResult(id ArtifactID, file DesignSystemSource, ds DesignSystem, c DesignComponent) DesignSystemComponentResult {
	return DesignSystemComponentResult{DesignSystemEnvelope: designSystemEnvelope(id, file, ds), Component: c}
}

// ——————————————————— store 镜像（版本无关，实施计划 §2） ———————————————————

// designSystemMirrorPath 镜像的绝对路径（`<store-root>/<id>/design-system.json`）。
//
// 为什么不进 `v<N>/`：设计系统是"这套设计稿的事实"，不随版本走（§17.4）。放进版本
// 目录会变成每版一份副本，而保留策略一回收，最老的那份事实就跟着没了。
func (s *Store) designSystemMirrorPath(id ArtifactID) string {
	return filepath.Join(s.root, string(id), DesignSystemFile)
}

// DesignSystemMirrorPath 镜像的绝对路径（宿主/测试读它时不必自己拼目录结构）。
func (s *Store) DesignSystemMirrorPath(id ArtifactID) string { return s.designSystemMirrorPath(id) }

// ReadDesignSystemMirror 读镜像（不存在 → ErrDesignSystemNotFound）。
//
// 镜像只是**兜底**：读取顺序永远是「产物区源码优先」（LoadDesignSystem），它解决的是
// "源码被删/换机器/只有版本库"时仍能读到这一套设计系统。
func (s *Store) ReadDesignSystemMirror(id ArtifactID) ([]byte, error) {
	b, err := os.ReadFile(s.designSystemMirrorPath(id))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrDesignSystemNotFound
		}
		return nil, fmt.Errorf("artifacts: read design system mirror for %s: %w", id, err)
	}
	return b, nil
}

// syncDesignSystemMirror 把规范字节写进镜像（b 为空 = 源码里没有这个文件 → 删掉旧镜像）。
//
// 为什么"没有就删"：镜像与规范文件必须同一个事实。源码删掉 design-system.json 之后
// 留着旧镜像，`designsystem_get` 会继续吐出一套已经不存在于产物里的 token —— 模型据此
// 改稿，发布出去的 `var(--x)` 全部指向不存在的名字。
func (s *Store) syncDesignSystemMirror(id ArtifactID, b []byte) error {
	p := s.designSystemMirrorPath(id)
	if len(b) == 0 {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("artifacts: remove design system mirror for %s: %w", id, err)
		}
		return nil
	}
	if err := s.writeAtomic(p, b); err != nil {
		return fmt.Errorf("artifacts: write design system mirror for %s: %w", id, err)
	}
	return nil
}

// copyDesignTokens 深拷贝成"六个分类恒在"的形状（快照会就地裁剪，不能改解析结果）。
func copyDesignTokens(tokens map[string]map[string]json.RawMessage) map[string]map[string]json.RawMessage {
	out := make(map[string]map[string]json.RawMessage, len(DesignTokenCategories))
	for _, cat := range DesignTokenCategories {
		src := tokens[cat]
		m := make(map[string]json.RawMessage, len(src))
		for k, v := range src {
			m[k] = v
		}
		out[cat] = m
	}
	return out
}

// dropLastDesignToken 按分类倒序、分类内按名字倒序丢一条（确定性裁剪）。
func dropLastDesignToken(tokens map[string]map[string]json.RawMessage) bool {
	for i := len(DesignTokenCategories) - 1; i >= 0; i-- {
		cat := DesignTokenCategories[i]
		m := tokens[cat]
		if len(m) == 0 {
			continue
		}
		names := make([]string, 0, len(m))
		for n := range m {
			names = append(names, n)
		}
		sort.Strings(names)
		delete(m, names[len(names)-1])
		return true
	}
	return false
}
