// service_tier.go —— 服务档位（latency tier）的解析与门控。
//
// 协议依据（盲写，只认官方 schema，不凭印象）：
//
//	OpenAI Chat Completions / Responses 的请求体顶层字段 `service_tier`，
//	枚举 auto | default | flex | priority（sashabaranov/go-openai v1.42.0 由官方
//	OpenAPI 生成：chat.go:453 `type ServiceTier string` 及四个常量；响应体
//	chat.go:494 / response.go:144 回显同一字段）。语义：flex = 更慢更便宜，
//	priority = 更快更贵，auto = 由服务端决定。
//
//	聚合网关可以自报别的取值（OpenCode Zen 在 /models 的
//	`capabilities.service_tier` 里声明 `["fast"]`）。所以这里**不写死枚举**：
//	档位是端点的能力，不是我们的知识。
//
// 门控规则（宁可少发，不可乱发）：
//
//  1. 用户没选（want == ""）        → 不发，行为与引入本功能前完全一致；
//  2. 端点/模型声明了可选档位        → 只能发声明里的值（大小写不敏感，回填声明值）；
//  3. 端点没声明但 openai_compat 配了 → 用配置（给不自描述的官方端点留口子）；
//  4. 两者都没有                    → 不发（严格端点对未知字段可能 400）。
package provider

import "strings"

// StandardServiceTiers OpenAI 规范定义的取值。仅用于 UI 建议与文档，
// **不参与门控** —— 能不能发由端点声明决定。
var StandardServiceTiers = []string{"auto", "default", "flex", "priority"}

// ResolveServiceTier 决定这一轮实际发什么档位。返回 "" = 不发。
// note 非空表示「用户选了档位但发不出去」，调用方应把它作为可见提示（不是静默丢弃）。
func ResolveServiceTier(want string, declared, configured []string) (tier, note string) {
	want = strings.TrimSpace(want)
	if want == "" {
		return "", ""
	}
	allowed := declared
	if len(allowed) == 0 {
		allowed = configured
	}
	if len(allowed) == 0 {
		return "", "该模型/端点未声明支持服务档位（service_tier），本次未发送；可在 Provider 设置的兼容项里显式声明"
	}
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimSpace(a), want) {
			return strings.TrimSpace(a), ""
		}
	}
	return "", "档位 " + want + " 不在该模型声明的可选值（" + strings.Join(allowed, "/") + "）里，本次未发送"
}
