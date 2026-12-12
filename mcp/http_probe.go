package mcp

// 远端 MCP 的失败响应体只在 HTTP 层存在，而 mcp-go 到 401 就把响应体丢掉了 ——
// 只剩一句 `transport error: authorization required`。用户看到的就是
// 「我已经填了请求头，为什么还是鉴权失败」：真正的原因（`MCP token 已被撤销` /
// `未登录` / 额度不足…）在服务端响应体里，客户端从未展示。
//
// 这一层只做一件事：包一层 RoundTripper，记录**最近一次 4xx/5xx** 的状态码与前
// 4 KiB 响应体，供连接错误引用（见 Server.httpFailureHint）。
//
// 安全边界：
//   - 只读，不改请求；响应体原样回放着给上层（replayBody），不影响 SDK 解析；
//   - 错误里只出现状态码 + 服务端自述的一段文本 + **请求头名字**（绝不含值）；
//   - 响应体截断到 4 KiB，最终进错误前再裁到 200 字。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// httpStatusProbe 记录最近一次失败响应的状态码与响应体。
type httpStatusProbe struct {
	base http.RoundTripper // nil = http.DefaultTransport

	mu     sync.Mutex
	status int
	body   string
}

// RoundTrip 实现 http.RoundTripper：失败响应读一小段用于诊断，再把内容原样放回去。
func (p *httpStatusProbe) RoundTrip(req *http.Request) (*http.Response, error) {
	base := p.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil || resp == nil || resp.StatusCode < 400 {
		return resp, err
	}
	// 读前 4 KiB；剩下的交给上层（replayBody 先回放这段，再接原 Body）。
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	resp.Body = &replayBody{Reader: io.MultiReader(bytes.NewReader(head), resp.Body), Closer: resp.Body}
	p.mu.Lock()
	p.status = resp.StatusCode
	p.body = strings.TrimSpace(string(head))
	p.mu.Unlock()
	return resp, nil
}

// failure 最近一次失败响应的状态码与响应体（0 = 还没有失败响应）。
func (p *httpStatusProbe) failure() (int, string) {
	if p == nil {
		return 0, ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.status, p.body
}

// replayBody 把读出来的诊断片段接回原 Body：Close 仍关到底层连接。
type replayBody struct {
	io.Reader
	io.Closer
}

// httpFailureHint 把探测到的失败响应翻成一句可行动的原因（空 = 没有可说的东西）。
//
// 只陈述证据：服务端返回了什么、本次到底带没带请求头（名字可见、值不可见）。
// 不推断「token 无效」「权限不足」之类归因 —— 那由服务端响应体自己说。
func (s *Server) httpFailureHint() string {
	status, body := s.httpProbe.failure()
	if status == 0 {
		return ""
	}
	msg := humanizeErrorBody(body)
	names := sortedHeaderNames(s.cfg.Headers)
	var b strings.Builder
	fmt.Fprintf(&b, "（服务器返回 %d", status)
	if msg != "" {
		fmt.Fprintf(&b, "：%s", msg)
	}
	if len(names) > 0 {
		fmt.Fprintf(&b, " · 本次已附带请求头 %s", strings.Join(names, ", "))
	} else {
		b.WriteString(" · 本次未附带任何请求头")
	}
	b.WriteString("）")
	return b.String()
}

// humanizeErrorBody 从错误响应体里取一句人话：
// JSON 的 message/error/detail/msg，否则原文；压成单行并裁到 200 字。
func humanizeErrorBody(raw string) string {
	txt := strings.TrimSpace(raw)
	if txt == "" {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal([]byte(txt), &obj) == nil {
		for _, key := range []string{"message", "msg", "detail", "error"} {
			if v, ok := obj[key]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					txt = s
					break
				}
				// OpenAI/FastAPI 风格：{"error":{"message":"..."}}
				if m, ok := v.(map[string]any); ok {
					if s, ok := m["message"].(string); ok && strings.TrimSpace(s) != "" {
						txt = s
						break
					}
				}
			}
		}
	}
	txt = strings.Join(strings.Fields(txt), " ")
	if r := []rune(txt); len(r) > 200 {
		txt = string(r[:200]) + "…"
	}
	return strings.TrimFunc(txt, unicode.IsSpace)
}

// sortedHeaderNames 请求头名字（稳定顺序；值永远不出现）。
func sortedHeaderNames(h map[string]string) []string {
	if len(h) == 0 {
		return nil
	}
	out := make([]string, 0, len(h))
	for k := range h {
		if strings.TrimSpace(k) != "" {
			out = append(out, strings.TrimSpace(k))
		}
	}
	sort.Strings(out)
	return out
}
