// Package asr provides offline ASR provider adapters for tests (P2).
// The real Aliyun Bailian adapter is added only after the offline pipeline is green.
package asr

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

type ScriptedResult struct {
	Text       string
	Language   string
	Confidence *float64
	Delay      time.Duration
	Err        error
	StartMs    int64
	EndMs      int64
}

// FakeProvider is a deterministic in-process ASR provider. It supports a
// scripted queue (to test empty/noise, errors, timeouts, retries) and a
// default transcript otherwise.
type FakeProvider struct {
	mu          sync.Mutex
	name        string
	defaultText string
	language    string
	delay       time.Duration
	queue       []ScriptedResult
	calls       int
	requests    []voice.ASRRequest
}

func NewFakeProvider() *FakeProvider {
	return &FakeProvider{
		name:        "fake",
		defaultText: "你好，这是语音输入测试。",
		language:    "zh-CN",
	}
}

func (f *FakeProvider) WithName(name string) *FakeProvider {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.name = name
	return f
}

func (f *FakeProvider) WithDefaultText(text string) *FakeProvider {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.defaultText = text
	return f
}

func (f *FakeProvider) WithLanguage(lang string) *FakeProvider {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.language = lang
	return f
}

func (f *FakeProvider) WithDelay(d time.Duration) *FakeProvider {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delay = d
	return f
}

func (f *FakeProvider) Enqueue(res ...ScriptedResult) *FakeProvider {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queue = append(f.queue, res...)
	return f
}

func (f *FakeProvider) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *FakeProvider) Requests() []voice.ASRRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]voice.ASRRequest(nil), f.requests...)
}

func (f *FakeProvider) Name() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.name
}

func (f *FakeProvider) Capabilities() voice.ASRCapabilities {
	return voice.ASRCapabilities{
		Streaming:  false,
		MaxAudioMs: 5 * 60 * 1000,
		Formats:    []string{"pcm16", "wav", "webm", "ogg"},
	}
}

func (f *FakeProvider) Transcribe(ctx context.Context, req voice.ASRRequest) (voice.ASRResult, error) {
	f.mu.Lock()
	f.calls++
	f.requests = append(f.requests, req)
	var scripted *ScriptedResult
	if len(f.queue) > 0 {
		r := f.queue[0]
		f.queue = f.queue[1:]
		scripted = &r
	}
	defText := f.defaultText
	lang := f.language
	delay := f.delay
	f.mu.Unlock()

	if scripted != nil {
		if scripted.Delay > 0 {
			delay = scripted.Delay
		}
		if delay > 0 {
			t := time.NewTimer(delay)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return voice.ASRResult{}, ctx.Err()
			case <-t.C:
			}
		}
		if scripted.Err != nil {
			return voice.ASRResult{}, scripted.Err
		}
		if scripted.Text == "" {
			return voice.ASRResult{}, errors.New("asr: empty scripted transcript")
		}
		l := scripted.Language
		if l == "" {
			l = lang
		}
		return voice.ASRResult{
			Text:       scripted.Text,
			Language:   l,
			Confidence: scripted.Confidence,
			StartMs:    scripted.StartMs,
			EndMs:      scripted.EndMs,
		}, nil
	}
	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return voice.ASRResult{}, ctx.Err()
		case <-t.C:
		}
	}
	if len(req.PCM) == 0 {
		return voice.ASRResult{}, nil
	}
	return voice.ASRResult{Text: defText, Language: lang, StartMs: 0, EndMs: req.DurationMs}, nil
}
