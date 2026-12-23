package asr

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

func TestFakeProviderDefaultAndScripted(t *testing.T) {
	p := NewFakeProvider().WithDefaultText("默认转写").WithLanguage("zh-CN")
	res, err := p.Transcribe(context.Background(), voice.ASRRequest{InputID: "i1", PCM: []byte{1, 2, 3}})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text != "默认转写" || res.Language != "zh-CN" {
		t.Fatalf("res = %+v", res)
	}
	conf := 0.9
	p.Enqueue(ScriptedResult{Text: "脚本结果", Confidence: &conf, StartMs: 10, EndMs: 90})
	res, err = p.Transcribe(context.Background(), voice.ASRRequest{InputID: "i2", PCM: []byte{1}})
	if err != nil || res.Text != "脚本结果" || res.Confidence == nil || *res.Confidence != 0.9 {
		t.Fatalf("scripted res = %+v err=%v", res, err)
	}
	if p.Calls() != 2 || len(p.Requests()) != 2 {
		t.Fatalf("calls=%d requests=%d", p.Calls(), len(p.Requests()))
	}
}

func TestFakeProviderErrorsAndContextCancel(t *testing.T) {
	p := NewFakeProvider().Enqueue(ScriptedResult{Err: errors.New("asr down")})
	if _, err := p.Transcribe(context.Background(), voice.ASRRequest{PCM: []byte{1}}); err == nil {
		t.Fatal("expected error")
	}
	p.Enqueue(ScriptedResult{Text: "slow", Delay: 200 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.Transcribe(ctx, voice.ASRRequest{PCM: []byte{1}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}
