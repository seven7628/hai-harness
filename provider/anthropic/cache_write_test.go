package anthropic

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
)

// TestAnthropicCacheWriteBilledByTTL 缓存写入按**实际 TTL 档位**计价：
// 5m 档 = 价表的 cache_write（官方 1.25× 输入价），1h extended TTL = 2× 基础输入价。
//
// 这条链有三个容易断的地方：① 只有本轮断点真的走 1h 才记 CacheWrite1h；
// ② 计费要按 1h 量拆分（以前是在 provider 收尾时"事后加价"，metrics 重算历史拿不到）；
// ③ compat 端点（第三方兼容层）只支持 5m，不能按 1h 算 —— 否则每笔都多收 60%。
//
// 官方端点用改写 transport 打到本地 server（baseURL 保持 api.anthropic.com，
// 否则构造期会被判为 compat —— 那正是本用例要区分的两条路径）。
func TestAnthropicCacheWriteBilledByTTL(t *testing.T) {
	const payload = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"role\":\"assistant\",\"model\":\"m\",\"content\":[],\"usage\":{\"input_tokens\":10,\"cache_creation_input_tokens\":1000,\"output_tokens\":1}}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hi\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"input_tokens\":10,\"cache_creation_input_tokens\":1000,\"output_tokens\":100}}\n\n" +
		"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, payload)
	}))
	defer srv.Close()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	reg := provider.NewRegistry()
	reg.Override(provider.ModelInfo{
		Provider: "anthropic", ID: "claude-opus-4-7",
		Cost: provider.ModelPrice{Input: 5, CacheRead: 0.5, CacheWrite: 6.25, Output: 25},
	})

	run := func(baseURL string, client *http.Client) *core.Usage {
		t.Helper()
		p := NewAnthropicProvider(provider.Dependencies{Registry: reg, HTTPClient: client}, baseURL, "k")
		var got *core.Usage
		err := p.Stream(context.Background(), &provider.StreamRequest{
			Provider: "anthropic", Model: "claude-opus-4-7",
			Messages: []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})},
		}, func(e provider.StreamEvent) error {
			if v, ok := e.(provider.LLMEndEvent); ok {
				u := v.Usage
				got = &u
			}
			return nil
		})
		if err != nil {
			t.Fatalf("Stream(%s): %v", baseURL, err)
		}
		if got == nil {
			t.Fatalf("Stream(%s): 未收到 LLMEndEvent", baseURL)
		}
		return got
	}

	// ① 官方端点 → 1h TTL：1000 写入 × 2×5 = 10000 µUSD
	official := run("https://api.anthropic.com", &http.Client{Transport: rewriteHost{target: target}})
	if official.CacheWrite1h != 1000 {
		t.Fatalf("官方端点 CacheWrite1h = %d, want 1000（断点走 1h）", official.CacheWrite1h)
	}
	if official.Cost.CacheWrite != 10_000 {
		t.Fatalf("官方端点写入成本 = %d, want 10000（1000 × 2×基础输入价 5）", official.Cost.CacheWrite)
	}
	// 输入段不受影响：10 未命中 × 5 = 50
	if official.Cost.Input != 50 {
		t.Fatalf("输入成本 = %d, want 50", official.Cost.Input)
	}

	// ② 兼容端点 → 5m TTL：1000 × 6.25 = 6250 µUSD（不能按 1h 多收）
	compat := run(srv.URL, srv.Client())
	if compat.CacheWrite1h != 0 {
		t.Fatalf("兼容端点 CacheWrite1h = %d, want 0（兼容层只有 5m）", compat.CacheWrite1h)
	}
	if compat.Cost.CacheWrite != 6_250 {
		t.Fatalf("兼容端点写入成本 = %d, want 6250（1000 × cache_write 6.25）", compat.Cost.CacheWrite)
	}
}

// rewriteHost 把请求打到本地 server，URL 的 host 保持不变 —— 让构造期仍按官方端点
// 判定（compat=false），从而走到 1h TTL 那条路径。
type rewriteHost struct{ target *url.URL }

func (r rewriteHost) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.URL.Scheme = r.target.Scheme
	out.URL.Host = r.target.Host
	return http.DefaultTransport.RoundTrip(out)
}
