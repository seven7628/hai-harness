package agents

// gateway_stall_retry_test.go —— 2026-12 客户端类重试口径的钉子。
//
// 取代早期「11 次 + 首字降档 + 空等总预算」的复杂治理。新规则只有三条：
//  ① 一个事件都没等到（FirstChunkTimeout / StreamStall）最多试 **2 次**；
//  ② 其余可重试错误（transport / 429 / 5xx）走满 MaxRetries（bridge 装配 3）；
//  ③ **已经产出任何语义增量后不再自动重试**（重试会丢弃已生成内容、重发整份 prompt）。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
)

// scriptedProvider 每次调用执行 fn；记录调用次数。
type scriptedProvider struct {
	calls int
	fn    func(ctx context.Context, handler func(provider.StreamEvent) error) error
}

func (p *scriptedProvider) Stream(ctx context.Context, _ *provider.StreamRequest, handler func(e provider.StreamEvent) error) error {
	p.calls++
	return p.fn(ctx, handler)
}

// runWithProvider 跑一轮，返回事件列表。
func runWithProvider(t *testing.T, loop *AgentLoop) []events.Event {
	t.Helper()
	handler, list := collectEvents()
	loop.Run(context.Background(), []core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "hi"})}, handler)
	return *list
}

// lastLLMError 从事件流里取最后一个 LLMError。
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

// TestNoFirstEventStopsAfterTwoAttempts：一个事件都没等到 → 只重试一次（共 2 次），
// 即使 MaxRetries 更大也不继续空等（客户端类：连接/首事件失败一次就够）。
func TestNoFirstEventStopsAfterTwoAttempts(t *testing.T) {
	p := &scriptedProvider{fn: func(context.Context, func(provider.StreamEvent) error) error {
		return provider.NewFirstChunkTimeoutError(90*time.Second, nil)
	}}
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(90*time.Second),
		WithMaxRetries(5),
		WithRetryBackoff(FixedBackoff(0)),
	)
	list := runWithProvider(t, loop)
	if p.calls != 2 {
		t.Fatalf("无首事件应按 2 次封顶，实际 %d 次", p.calls)
	}
	last := lastLLMError(t, list)
	if last.WillRetry {
		t.Fatal("第 2 次失败不能再标 WillRetry")
	}
	if last.ErrorKind != provider.ErrorKindUpstreamUnavailable {
		t.Fatalf("ErrorKind = %q，want upstream_unavailable", last.ErrorKind)
	}
}

// TestStreamStallWithoutOutputAlsoStopsAtTwo：流内停滞但从未产出增量，同样只试 2 次。
func TestStreamStallWithoutOutputAlsoStopsAtTwo(t *testing.T) {
	p := &scriptedProvider{fn: func(context.Context, func(provider.StreamEvent) error) error {
		return provider.NewStreamStallError(time.Second, nil)
	}}
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(0), // 不启用首事件闸，走 stall 归因
		WithMaxRetries(5),
		WithRetryBackoff(FixedBackoff(0)),
	)
	runWithProvider(t, loop)
	if p.calls != 2 {
		t.Fatalf("没有增量时 stall 应 2 次封顶，实际 %d 次", p.calls)
	}
}

// TestTransportErrorUsesAllAttempts：非「无事件」类错误（transport / 5xx / 429）
// 按 MaxRetries 跑满 —— 这类错误换条路仍可能成功。
func TestTransportErrorUsesAllAttempts(t *testing.T) {
	p := &scriptedProvider{fn: func(context.Context, func(provider.StreamEvent) error) error {
		return errors.New("dial tcp: i/o timeout")
	}}
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(0),
		WithMaxRetries(3),
		WithRetryBackoff(FixedBackoff(0)),
	)
	runWithProvider(t, loop)
	if p.calls != 3 {
		t.Fatalf("transport 错误应按 MaxRetries=3 跑满，实际 %d 次", p.calls)
	}
}

// TestPartialOutputSuppressesRetry：已经产出正文/思考/工具参数后中断 → **不自动重试**，
// 事件带 partial_output 标记，文案说明为什么没有重试。
func TestPartialOutputSuppressesRetry(t *testing.T) {
	p := &scriptedProvider{fn: func(_ context.Context, handler func(provider.StreamEvent) error) error {
		if err := handler(provider.LLMStartEvent{Model: "m"}); err != nil {
			return err
		}
		if err := handler(provider.LLMContentDeltaEvent{Delta: "半句话"}); err != nil {
			return err
		}
		return provider.NewStreamStallError(time.Second, nil)
	}}
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(0),
		WithMaxRetries(3),
		WithRetryBackoff(FixedBackoff(0)),
	)
	list := runWithProvider(t, loop)
	if p.calls != 1 {
		t.Fatalf("已产出内容后不得自动重试，实际 %d 次", p.calls)
	}
	last := lastLLMError(t, list)
	if last.WillRetry {
		t.Fatal("已产出内容后不能标 WillRetry")
	}
	if !last.PartialOutput {
		t.Fatal("事件应标 partial_output=true（前端据此把重试交给用户）")
	}
	if !strings.Contains(last.Message, "未自动重试") {
		t.Fatalf("文案应说明未自动重试的原因: %s", last.Message)
	}
}

// TestCancelAfterDeltaIsNotPartialSuppression：取消（用户中断/会话关闭）也可能发生在
// 已产出内容之后，但它不是「宿主为了保住已生成内容而拒绝重试」——不能标 partial、
// 不能追加「未自动重试」的文案（文案归因由 aborted/canceled 分支负责）。
func TestCancelAfterDeltaIsNotPartialSuppression(t *testing.T) {
	p := &scriptedProvider{fn: func(_ context.Context, handler func(provider.StreamEvent) error) error {
		if err := handler(provider.LLMStartEvent{Model: "m"}); err != nil {
			return err
		}
		if err := handler(provider.LLMContentDeltaEvent{Delta: "半句话"}); err != nil {
			return err
		}
		return context.Canceled
	}}
	loop := NewAgentLoop(
		WithProvider(p),
		WithFirstChunkTimeout(0),
		WithMaxRetries(3),
		WithRetryBackoff(FixedBackoff(0)),
	)
	list := runWithProvider(t, loop)
	last := lastLLMError(t, list)
	if last.PartialOutput {
		t.Fatal("取消不得标记 partial_output（那是策略性不重试，不是取消）")
	}
	if strings.Contains(last.Message, "未自动重试") {
		t.Fatalf("取消文案不得追加「未自动重试」: %s", last.Message)
	}
	if last.ErrorKind != provider.ErrorKindCanceled {
		t.Fatalf("ErrorKind = %q，want canceled", last.ErrorKind)
	}
}
