package agents

// gateway_stall_retry_test.go —— 「连续无首字」的重试治理（2026-12-07）。
//
// 报障现场（用户截图）：同一个历史会话「工作 12m21s · 2 calls」，错误行是
// 「第 3/11 次尝试失败 → 重试第 4/11 次｜首字超时：请求发出后 2m30s 内未收到模型
// 首个流事件（上游网关排队或无响应）」，已等待 6m52s。两次成功调用的耗时是 4.9s / 4.7s
// —— 说明不是上下文体积/预填，而是**同一条链路上整轮整轮地拿不到首字**。
//
// 旧行为：首字预算管单次尝试、MaxRetries=11 管次数，两者相乘 = 用户实际等待上界
// （11 × 150s ≈ 27min）。本文件钉住新策略的四条：
//  ① 连续两次满预算无首字 → 之后每次尝试降档（按原价继续空等没有意义）；
//  ② 空等累计超预算 → 主动停手，返回 GatewayStallError（文案说清次数与时长）；
//  ③ 任何一次尝试收到首字 → 账清零（不能因历史抖动提前判死一条正在恢复的链路）；
//  ④ 流内停滞（首字已到）**不**计入这张账（那是另一个病，走 StreamStallTimeout）。

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
)

// budgetProbeProvider 记录每次尝试「从进入 Stream 到 ctx 被首字看门狗取消」的实际时长
// （= 该次尝试生效的首字预算），并在 hangRounds 次之后正常回一个首字。
type budgetProbeProvider struct {
	hangRounds int
	waits      []time.Duration
	errs       []error
}

func (p *budgetProbeProvider) Stream(ctx context.Context, _ *provider.StreamRequest, handler func(e provider.StreamEvent) error) error {
	start := time.Now()
	if len(p.waits) < p.hangRounds {
		<-ctx.Done()
		p.waits = append(p.waits, time.Since(start))
		// 真实 provider 会把看门狗的 cause 翻成 FirstChunkTimeoutError（openai.go 的
		// 收尾路径）；这里直接回同样的类型，重试层的判据就是它。
		return provider.NewFirstChunkTimeoutError(0, nil)
	}
	p.waits = append(p.waits, time.Since(start))
	if err := handler(provider.LLMStartEvent{Model: "recovered"}); err != nil {
		return err
	}
	return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop, Content: "ok"})
}

// stallOnlyProvider 永远以流内停滞失败（首字已到过的等价物：错误类型不是首字超时）。
type stallOnlyProvider struct{ calls int }

func (p *stallOnlyProvider) Stream(_ context.Context, _ *provider.StreamRequest, _ func(e provider.StreamEvent) error) error {
	p.calls++
	return provider.NewStreamStallError(time.Second, nil)
}

// runWithProvider 跑一轮，返回事件列表与最终错误（经 AgentEnd 读取）。
func runWithProvider(t *testing.T, loop *AgentLoop) []events.Event {
	t.Helper()
	handler, list := collectEvents()
	loop.Run(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})}, handler)
	return *list
}

// finalErrorKind 从事件流里取最后一个 LLMError 的 ErrorKind（终态归因）。
func lastLLMError(t *testing.T, list []events.Event) *events.LLMError {
	t.Helper()
	var last *events.LLMError
	for _, e := range list {
		if le, ok := e.(*events.LLMError); ok {
			last = le
		}
	}
	if last == nil {
		t.Fatal("没有任何 LLMError 事件")
	}
	return last
}

// TestStallRetryShrinksBudgetAndGivesUp：两次满预算无首字 → 降档 → 累计超预算停手。
func TestStallRetryShrinksBudgetAndGivesUp(t *testing.T) {
	p := &budgetProbeProvider{hangRounds: 99} // 一次都不恢复
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(20*time.Millisecond),
		WithStallRetryBudget(60*time.Millisecond, 5*time.Millisecond),
		WithMaxRetries(11),
		WithRetryBackoff(FixedBackoff(0)),
	)
	list := runWithProvider(t, loop)

	// ① 降档：前两次是配置值（20ms），第三次起是 5ms。
	if len(p.waits) < 3 {
		t.Fatalf("尝试次数 %d，至少要跑 3 次才能验证降档：%v", len(p.waits), p.waits)
	}
	if p.waits[0] < 15*time.Millisecond || p.waits[1] < 15*time.Millisecond {
		t.Fatalf("前两次应按配置预算 20ms 空等，实际 %v", p.waits[:2])
	}
	if p.waits[2] > 15*time.Millisecond {
		t.Fatalf("第三次应已降档到 5ms，实际 %v（全部：%v）", p.waits[2], p.waits)
	}
	// ② 提前停手：远少于 MaxRetries=11 次。
	if len(p.waits) >= 11 {
		t.Fatalf("空等预算耗尽后仍在重试：%d 次 %v", len(p.waits), p.waits)
	}

	last := lastLLMError(t, list)
	if last.WillRetry {
		t.Fatal("停手那次不能标 WillRetry（前端会继续等下一轮）")
	}
	if last.ErrorKind != provider.ErrorKindUpstreamUnavailable {
		t.Fatalf("ErrorKind = %q，want upstream_unavailable（与首字超时同档归因）", last.ErrorKind)
	}
	for _, want := range []string{"连续", "首字", "已停止重试", "稍后重试"} {
		if !strings.Contains(last.Message, want) {
			t.Fatalf("终态文案缺 %q：%s", want, last.Message)
		}
	}
	if strings.Contains(last.Message, "20ms") {
		t.Fatalf("终态文案应说策略结论，不该只重复单次预算：%s", last.Message)
	}
}

// TestStallRetryResetsOnProgress：中途拿到首字 → 账清零，重试照常按配置预算走。
func TestStallRetryResetsOnProgress(t *testing.T) {
	// 一次空等 → 成功；预算故意设得很小，若账没清零，后续抖动会被误判成耗尽。
	p := &budgetProbeProvider{hangRounds: 1}
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(20*time.Millisecond),
		WithStallRetryBudget(25*time.Millisecond, 5*time.Millisecond),
		WithMaxRetries(11),
		WithRetryBackoff(FixedBackoff(0)),
	)
	list := runWithProvider(t, loop)
	if len(p.waits) != 2 {
		t.Fatalf("应两次尝试（一次空等 + 一次成功），实际 %d：%v", len(p.waits), p.waits)
	}
	for _, e := range list {
		if le, ok := e.(*events.LLMError); ok && !le.WillRetry {
			t.Fatalf("拿到首字后不该判死：%+v", le)
		}
	}
}

// TestStallRetryIgnoresStreamStall：流内停滞（首字已到）不计入空等预算。
func TestStallRetryIgnoresStreamStall(t *testing.T) {
	p := &stallOnlyProvider{}
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(20*time.Millisecond),
		WithStallRetryBudget(5*time.Millisecond, 1*time.Millisecond), // 极小：误计入就立刻停手
		WithMaxRetries(3),
		WithRetryBackoff(FixedBackoff(0)),
	)
	end := agentEnd(t, runWithProvider(t, loop))
	if p.calls != 3 {
		t.Fatalf("流内停滞应按 MaxRetries 跑满 3 次，实际 %d 次（被当成无首字提前停手了）", p.calls)
	}
	if strings.Contains(end.Error, "连续") || strings.Contains(end.Error, "没有首字") {
		t.Fatalf("流内停滞不该用「连续无首字」的文案：%s", end.Error)
	}
	if end.ErrorKind != provider.ErrorKindUpstreamUnavailable {
		t.Fatalf("ErrorKind = %q，want upstream_unavailable", end.ErrorKind)
	}
}

// agentEnd 取事件流里的 AgentEnd（终态归因）。
func agentEnd(t *testing.T, list []events.Event) *events.AgentEnd {
	t.Helper()
	var last *events.AgentEnd
	for _, e := range list {
		if ae, ok := e.(*events.AgentEnd); ok {
			last = ae
		}
	}
	if last == nil {
		t.Fatal("没有 AgentEnd 事件")
	}
	return last
}
