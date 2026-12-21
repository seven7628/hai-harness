// upstream_cost.go —— 「上游自报费用优先，拿不到才本地折算」的唯一实现。
//
// 口径（全链路唯一，见 Registry.ApplyUsageCost）：
//
//	上游响应带回实际支出 → 用它（core.CostSourceUpstream，价表完全不参与）；
//	上游没带           → 回退注册表价表折算（FillUsageCost）。
//
// 为什么需要这一层：三协议里有两条走官方 SDK（sashabaranov/go-openai 的 chat-completions
// 与 responses），**未建模的字段在 json.Unmarshal 阶段就被丢弃**，provider 层拿不到；
// anthropic-sdk-go 则把未建模字段收进 respjson.ExtraFields。因此两条取数路径：
//
//	① 传输层尾部回看（openai chat-completions / responses）：usage 只在收尾帧，
//	   响应尾部若干 KB 内必有；在 RoundTripper 处留一个固定大小的尾部缓冲，流结束回看。
//	   不动任何 SDK 结构体、不合并既有两通道（见 openai.go 关于 SDK/minimal 通道分工的注释）。
//	② SDK 未建模字段（anthropic）：直接读 ExtraFields（见 anthropic 的 upstreamCostFromExtra）。
//
// 两条路径都写进同一个 UpstreamCost 槽位，口径因此完全一致。
package provider

import (
	"bytes"
	"context"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// upstreamCostTailMax 传输层尾部回看缓冲上限（字节）。
// usage 收尾帧只有几百字节，16KB 足以覆盖「最后一个 usage 对象完整落在缓冲里」，
// 且不随响应体大小增长（长回答/长思考同样只留尾部）。
const upstreamCostTailMax = 16 << 10

// UpstreamCostKeys 上游可能用来报「这一笔实际花了多少钱」的键（USD）。
// 只认这几个明确的名字，不做模糊匹配 —— 认错一个键就等于把金额算错若干倍，
// 宁可判「上游没报」而回退本地价表（那是可解释的估算）。
// 依据：OpenRouter usage.cost（实测为 credits=USD）；其余为聚合网关常见变体。
var UpstreamCostKeys = []string{
	"cost",
	"total_cost",
	"cost_usd",
	"total_cost_usd",
}

// upstreamCostRe 从响应尾部抓金额：键 + JSON 数字（容忍字符串形态）。
// 键名带引号做边界，故 "cost_details" 不会被 "cost" 命中。
var upstreamCostRe = regexp.MustCompile(
	`"(?:` + strings.Join(UpstreamCostKeys, "|") + `)"\s*:\s*"?(-?[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?)"?`)

// UpstreamCost 本轮调用的「上游自报费用」槽位。并发安全（传输层读、主流程写）。
//
// 零值可用；nil 安全（所有方法对 nil 接收者返回「上游没报」）。
type UpstreamCost struct {
	mu sync.Mutex

	// tail 响应尾部回看缓冲（传输层路径）。
	tail []byte

	// micro 显式写入的金额（SDK 未建模字段路径）；has 标记是否写过。
	// 显式写入优先于尾部回看 —— 前者是协议层直接读到的字段，后者是字节扫描的兜底。
	micro int64
	has   bool

	// requestedTier 本轮**请求时**实际发出去的 service_tier（"" = 没发）。
	// 用途：响应不回显时按它计费 —— 发了 priority 却按默认价算，等于每笔少算一倍。
	requestedTier string

	// reportedTier 协议层从**响应结构体**读到的档位（SDK 已建模的字段，如 Anthropic
	// `usage.service_tier` = standard|priority）。与尾部回看是两条取数路径：SDK 建模字段
	// 只有在 Transport 被包装时才进得了 tail，没包装的客户端只能靠它。
	reportedTier string
}

// NewUpstreamCost 新建槽位（协议层不需要 ctx 时用，如 anthropic 的 ExtraFields 路径）。
func NewUpstreamCost() *UpstreamCost { return &UpstreamCost{} }

type upstreamCostCtxKey struct{}

// WithUpstreamCost 把槽位挂到 ctx 上（传输层从 ctx 取）。
func WithUpstreamCost(ctx context.Context) (context.Context, *UpstreamCost) {
	c := NewUpstreamCost()
	return context.WithValue(ctx, upstreamCostCtxKey{}, c), c
}

// UpstreamCostFromContext 取 ctx 上的槽位（无则 nil = 不采集）。
func UpstreamCostFromContext(ctx context.Context) *UpstreamCost {
	c, _ := ctx.Value(upstreamCostCtxKey{}).(*UpstreamCost)
	return c
}

// SetMicro 显式记下上游报的费用（µUSD）。
func (c *UpstreamCost) SetMicro(micro int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.has || micro > c.micro {
		// 同一轮可能多帧都带（message_start 与 message_delta）：取更大的那个 ——
		// 累积型上报只增不减，取最大即最终值，也避免早帧的 0 覆盖后帧的实际值。
		c.micro, c.has = micro, true
	}
}

// CostMicro 本轮上游自报费用（µUSD）。ok=false 表示**上游没报**（≠「报了 0」）。
func (c *UpstreamCost) CostMicro() (int64, bool) {
	if c == nil {
		return 0, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.has {
		return c.micro, true
	}
	return upstreamCostFromTail(c.tail)
}

// upstreamTierRe 从响应尾部抓服务档位（OpenAI 的 chat/responses 响应都回显
// `service_tier`；流式只有收尾帧带，16KB 尾部足够）。
// 键名带引号做边界，故不会命中 `service_tier_preference` 之类的长键。
var upstreamTierRe = regexp.MustCompile(`"service_tier"\s*:\s*"([^"]*)"`)

// SetRequestedTier 记下本轮实际发出的档位（空 = 没发）。
func (c *UpstreamCost) SetRequestedTier(tier string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requestedTier = tier
}

// SetReportedTier 记下协议层从响应结构体读到的档位（空值忽略）。
func (c *UpstreamCost) SetReportedTier(tier string) {
	if c == nil {
		return
	}
	tier = strings.TrimSpace(tier)
	if tier == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reportedTier = tier
}

// ServiceTier 本轮**实际生效**的档位。优先级从「离服务端更近」到「我们自己的记录」：
//
//	① 尾部回看（流里最后一个回显，最新）② 响应结构体字段（SDK 已建模，如 anthropic
//	usage.service_tier）③ 请求时记录的值（服务端不回显不代表没生效）。
//
// 都没有 = ""（= 按基础价，与「没发档位」等价）。
func (c *UpstreamCost) ServiceTier() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := serviceTierFromTail(c.tail); t != "" {
		return t
	}
	if c.reportedTier != "" {
		return c.reportedTier
	}
	return c.requestedTier
}

// serviceTierFromTail 取最后一个非空的 service_tier（流式收尾帧为准）。
func serviceTierFromTail(tail []byte) string {
	ms := upstreamTierRe.FindAllSubmatch(tail, -1)
	for i := len(ms) - 1; i >= 0; i-- {
		if v := strings.TrimSpace(string(ms[i][1])); v != "" {
			return v
		}
	}
	return ""
}

// record 累积响应尾部（只保留最后 upstreamCostTailMax 字节）。
func (c *UpstreamCost) record(p []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(p) >= upstreamCostTailMax {
		c.tail = append(c.tail[:0], p[len(p)-upstreamCostTailMax:]...)
		return
	}
	if drop := len(c.tail) + len(p) - upstreamCostTailMax; drop > 0 {
		c.tail = append(c.tail[:0], c.tail[drop:]...)
	}
	c.tail = append(c.tail, p...)
}

// upstreamCostFromTail 在尾部缓冲里定位**最后一个 usage 对象**并取其费用字段。
// 取最后一个：中间帧的 usage 多为 null，且部分网关逐帧累积上报（最后一个才完整）。
func upstreamCostFromTail(tail []byte) (int64, bool) {
	if len(tail) == 0 {
		return 0, false
	}
	i := bytes.LastIndex(tail, []byte(`"usage"`))
	if i < 0 {
		return 0, false
	}
	m := upstreamCostRe.FindSubmatch(tail[i:])
	if m == nil {
		return 0, false
	}
	return UsdToMicro(string(m[1]))
}

// UsdToMicro 把上游报的美元金额（JSON 数字，或带引号的字符串）换成 µUSD 面额。
// 拒绝负值/NaN/Inf：负值是**哨兵**（如 openrouter/auto 的 -1000000 价目），
// 不是「倒贴钱」；宁可判「上游没报」走本地价表，也不把哨兵写进账。
func UsdToMicro(raw string) (int64, bool) {
	s := strings.TrimSpace(raw)
	// 带引号的字符串形态：尾部回看的正则已剥掉，SDK 未建模字段（ExtraFields.Raw）
	// 给的是原样 JSON token（字符串带头尾引号）→ 这里统一剥一层。
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	if s == "" || s == "null" {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, false
	}
	return int64(math.Round(f * 1e6)), true
}

// upstreamCostTransport 在传输层给响应体挂尾部回看（不改变任何既有语义）。
type upstreamCostTransport struct{ base http.RoundTripper }

// Unwrap 暴露被包装的 transport —— 调用方/测试要按类型断言既有 transport 时必须穿过本层。
func (t *upstreamCostTransport) Unwrap() http.RoundTripper { return t.base }

// BaseTransport 剥掉本包在各层加的响应体包装（尾部回看 / 思考字段归一化），
// 返回原始 transport（不是本包包装则原样返回）。
// 用途：需要在包装后仍按类型断言既有 transport 的调用方（如 *openCodeGatewayTransport 的
// 网关准入检查）。
func BaseTransport(rt http.RoundTripper) http.RoundTripper {
	switch t := rt.(type) {
	case *upstreamCostTransport:
		return BaseTransport(t.base)
	case *reasoningStreamTransport:
		return BaseTransport(t.base)
	case *retryHintTransport:
		return BaseTransport(t.base)
	}
	return rt
}

func (t *upstreamCostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := UpstreamCostFromContext(req.Context())
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	// 未挂槽位（绝大多数调用：标题生成、压缩、探活等旁路）→ 一个字节都不多读。
	if err != nil || rec == nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	resp.Body = &upstreamCostBody{ReadCloser: resp.Body, rec: rec}
	return resp, nil
}

type upstreamCostBody struct {
	io.ReadCloser
	rec *UpstreamCost
}

func (b *upstreamCostBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.rec.record(p[:n])
	}
	return n, err
}

// WrapUpstreamCostClient 就地把客户端包上尾部回看（保留既有 Transport / Timeout / Jar）。
// nil 进 nil 出（调用方据此保持「没传 client 就不动默认客户端」的既有行为）。
func WrapUpstreamCostClient(c *http.Client) *http.Client {
	if c == nil {
		return nil
	}
	if _, done := c.Transport.(*upstreamCostTransport); done {
		return c
	}
	base := c.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	out := *c
	out.Transport = &upstreamCostTransport{base: base}
	return &out
}

// ApplyUsageCost 计费口径的**唯一入口**：上游自报费用优先，拿不到才按注册表价表折算。
//
// 只在四处调用（三协议、成功与失败路径各自收口）：openai chat-completions、responses、
// anthropic。改口径只改这里。
// estimateCost 按价目表估算「如果按 list price 付费」的金额（µUSD）。
// 上游自报金额时仍需要它：实收为 0（订阅/额度端点）不代表这笔没有价值 ——
// 用户配的价目就是想看「这些 token 值多少钱」。
func (r *Registry) estimateCost(provider, model string, u *core.Usage, tier string) (int64, bool) {
	cp := *u
	cp.Cost = core.Cost{}
	r.FillUsageCostAt(provider, model, &cp, time.Now(), tier)
	if !cp.Cost.Priced || cp.Cost.Total <= 0 {
		return 0, false
	}
	return cp.Cost.Total, true
}

func (r *Registry) ApplyUsageCost(provider, model string, u *core.Usage, up *UpstreamCost) {
	if u == nil {
		return
	}
	// 总输入归一（历史坏行防御）：显式标注「已含缓存」/形状自报却把未命中段写进
	// Input 时，会出现 CacheRead+CacheWrite > Input —— 不可能小于缓存部分。按
	// EffectiveInput 把缓存补回并把 TotalTokens 对齐；正常记录无变化（幂等）。
	// 放在最前面：上游自报费用的早退路径也要带着修正后的 Input 进入事件/指标/视图。
	if eff := u.EffectiveInput(); eff != u.Input {
		u.Input = eff
		u.TotalTokens = u.Input + u.Output
	}
	if micro, ok := up.CostMicro(); ok {
		// 只填 Total：上游报的是「这一笔一共扣了多少」，多数不给维度拆分，
		// 按价表反推四段等于用估算冒充实收（见 core.CostSourceUpstream 注释）。
		u.Cost = core.Cost{Total: micro, Priced: true, Source: core.CostSourceUpstream}
		// 同时给「按价目表应付」的估算：订阅/额度端点（OpenCode Zen Go 等）每笔都回
		// cost=0，只剩一个 0 的话用户配的价目等于白填，报表里所有调用都「免费」。
		// 两个数各归各：Total 是实收（可能 0），ListTotal 是清单价。
		if est, ok := r.estimateCost(provider, model, u, up.ServiceTier()); ok {
			u.Cost.ListTotal = est
		}
		return
	}
	// 档位参与计费：端点的倍率规则只在**本轮真的用了该档位**时才命中
	//（priority ×2 / flex ×0.5）。tier 取响应回显，取不到用请求时记录的。
	r.FillUsageCostAt(provider, model, u, time.Now(), up.ServiceTier())
}
