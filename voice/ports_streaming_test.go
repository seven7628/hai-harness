package voice

import (
	"context"
	"testing"
)

// onlyCapsProvider 只声称支持流式（能力位 true）却没有可选接口。
type onlyCapsProvider struct{ testASR }

func (p *onlyCapsProvider) Capabilities() ASRCapabilities {
	return ASRCapabilities{Streaming: true, MaxAudioMs: 300000}
}

// onlyIfaceProvider 实现了可选接口但能力位是 false（例如能力位被配置关掉了）。
type onlyIfaceProvider struct{ testASR }

func (p *onlyIfaceProvider) StreamTranscribe(ctx context.Context, req ASRRequest, onPartial func(ASRPartial)) error {
	onPartial(ASRPartial{Text: "不该被走到"})
	return nil
}

// fullStreamProvider 能力位与接口都成立。
type fullStreamProvider struct{ testASR }

func (p *fullStreamProvider) Capabilities() ASRCapabilities {
	return ASRCapabilities{Streaming: true, MaxAudioMs: 300000}
}

func (p *fullStreamProvider) StreamTranscribe(ctx context.Context, req ASRRequest, onPartial func(ASRPartial)) error {
	onPartial(ASRPartial{Text: "流式"})
	return nil
}

// 能力协商唯一入口：能力位与可选接口两者都要成立，缺一不可（否则退回原有整段转写）。
func TestASRStreamingCapabilityNegotiation(t *testing.T) {
	if sp, ok := ASRStreaming(nil); ok || sp != nil {
		t.Fatalf("nil provider = %v, %v; want none", sp, ok)
	}
	if sp, ok := ASRStreaming(newFakeASR("x")); ok || sp != nil {
		t.Fatalf("plain provider = %v, %v; want none", sp, ok)
	}
	if sp, ok := ASRStreaming(&onlyCapsProvider{testASR: *newFakeASR("x")}); ok || sp != nil {
		t.Fatalf("capability-only provider = %v, %v; want none（没有接口不得走流式）", sp, ok)
	}
	if sp, ok := ASRStreaming(&onlyIfaceProvider{testASR: *newFakeASR("x")}); ok || sp != nil {
		t.Fatalf("interface-only provider = %v, %v; want none（能力位没开不得走流式）", sp, ok)
	}
	sp, ok := ASRStreaming(&fullStreamProvider{testASR: *newFakeASR("x")})
	if !ok || sp == nil {
		t.Fatalf("full provider = %v, %v; want provider", sp, ok)
	}
}
