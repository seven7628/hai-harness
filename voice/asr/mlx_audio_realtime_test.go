package asr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"nhooyr.io/websocket"

	"github.com/seven7628/hai-harness/voice"
)

func TestMLXRealtimeWSURL(t *testing.T) {
	cases := []struct {
		base, want string
	}{
		{"http://127.0.0.1:8000", "ws://127.0.0.1:8000/v1/realtime?model=m"},
		{"http://127.0.0.1:8000/", "ws://127.0.0.1:8000/v1/realtime?model=m"},
		{"http://127.0.0.1:8000/v1", "ws://127.0.0.1:8000/v1/realtime?model=m"},
		{"https://stt.local/v1/", "wss://stt.local/v1/realtime?model=m"},
		{"ws://127.0.0.1:9000", "ws://127.0.0.1:9000/v1/realtime?model=m"},
		{"", "ws://127.0.0.1:8000/v1/realtime?model=m"},
	}
	for _, c := range cases {
		got, err := mlxRealtimeWSURL(c.base, "m")
		if err != nil {
			t.Fatalf("base %q: %v", c.base, err)
		}
		if got != c.want {
			t.Errorf("base %q: got %q want %q", c.base, got, c.want)
		}
	}
	if _, err := mlxRealtimeWSURL("ftp://x", "m"); err == nil {
		t.Error("ftp base should be rejected")
	}
}

// fakeRealtimeServer 是最小 /v1/realtime 服务端替身：握手事件、session.update 校验、
// 收集 append 的 PCM，并可脚本化地回 delta / error 事件。
type fakeRealtimeServer struct {
	t       *testing.T
	srv     *httptest.Server
	pcmCh   chan []byte
	updCh   chan map[string]any
	control chan string // "delta:<text>" / "error:<msg>" / "close"

	// 握手应答脚本：非空时以 error 事件拒绝（"<msg>"）。
	reject string
}

func newFakeRealtimeServer(t *testing.T) *fakeRealtimeServer {
	f := &fakeRealtimeServer{
		t:       t,
		pcmCh:   make(chan []byte, 1024),
		updCh:   make(chan map[string]any, 4),
		control: make(chan string, 16),
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/realtime" {
			http.NotFound(w, r)
			return
		}
		if got := r.URL.Query().Get("model"); got != "rt-model" {
			http.Error(w, "bad model "+got, http.StatusBadRequest)
			return
		}
		c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer c.Close(websocket.StatusNormalClosure, "")
		ctx := r.Context()
		send := func(v any) {
			raw, _ := json.Marshal(v)
			_ = c.Write(ctx, websocket.MessageText, raw)
		}
		if f.reject != "" {
			send(map[string]any{"type": "error", "error": map[string]any{"message": f.reject}})
			return
		}
		send(map[string]any{"type": "session.created", "session": map[string]any{"model": "rt-model"}})
		// 控制事件转发（delta/error）在独立协程，读循环不停。
		go func() {
			for line := range f.control {
				switch {
				case strings.HasPrefix(line, "delta:"):
					send(map[string]any{"type": "conversation.item.input_audio_transcription.delta", "delta": strings.TrimPrefix(line, "delta:")})
				case strings.HasPrefix(line, "error:"):
					send(map[string]any{"type": "error", "error": map[string]any{"message": strings.TrimPrefix(line, "error:")}})
				case line == "close":
					return
				}
			}
		}()
		for {
			_, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			var msg map[string]any
			if json.Unmarshal(data, &msg) != nil {
				continue
			}
			switch msg["type"] {
			case "session.update":
				f.updCh <- msg
			case "input_audio_buffer.append":
				raw, _ := base64.StdEncoding.DecodeString(msg["audio"].(string))
				f.pcmCh <- raw
			}
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRealtimeServer) provider() *MLXAudioProvider {
	return NewMLXAudioProvider(MLXAudioConfig{
		BaseURL:       f.srv.URL,
		Model:         "whole-model",
		RealtimeModel: "rt-model",
	})
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

func TestMLXAudioRealtimeStreamsAppendOnlyPartials(t *testing.T) {
	f := newFakeRealtimeServer(t)
	p := f.provider()
	if !p.Capabilities().Realtime {
		t.Fatal("Realtime capability must be true when RealtimeModel is set")
	}
	rp, ok := voice.ASRRealtime(p)
	if !ok {
		t.Fatal("provider must negotiate ASRRealtime")
	}

	var mu sync.Mutex
	var partials []string
	sess, err := rp.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		InputID: "in1",
		Format:  voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1},
		OnPartial: func(part voice.ASRPartial) {
			mu.Lock()
			partials = append(partials, part.Text)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatalf("OpenRealtime: %v", err)
	}
	defer sess.Cancel()

	// session.update：声明 16k 输入（避免服务端按默认 24k 重采样）+ 手动模式。
	select {
	case upd := <-f.updCh:
		raw, _ := json.Marshal(upd)
		if !strings.Contains(string(raw), `"rate":16000`) || !strings.Contains(string(raw), `"turn_detection":null`) {
			t.Fatalf("bad session.update: %s", raw)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no session.update")
	}

	// Feed 的帧按序到达服务端。
	frames := [][]byte{{1, 2, 3, 4}, {5, 6, 7, 8}, {9, 10, 11, 12}}
	for _, fr := range frames {
		if err := sess.Feed(fr); err != nil {
			t.Fatalf("Feed: %v", err)
		}
	}
	var got []byte
	for range frames {
		select {
		case b := <-f.pcmCh:
			got = append(got, b...)
		case <-time.After(2 * time.Second):
			t.Fatal("append frame not received")
		}
	}
	want := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}
	if string(got) != string(want) {
		t.Fatalf("server got pcm %v want %v", got, want)
	}

	// delta 是 token 增量：provider 累加成累计文本并去重（首尾空白裁掉）。
	f.control <- "delta:你"
	f.control <- "delta:好"
	f.control <- "delta:, "
	f.control <- "delta: "
	waitFor(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(partials) >= 3
	})
	time.Sleep(30 * time.Millisecond) // 只重复空白的 delta 不应再回调
	mu.Lock()
	gotPartials := append([]string(nil), partials...)
	mu.Unlock()
	if len(gotPartials) != 3 || gotPartials[0] != "你" || gotPartials[1] != "你好" || gotPartials[2] != "你好," {
		t.Fatalf("partials = %v", gotPartials)
	}

	// Cancel 后 Feed 报错、回调不再触发（幂等）。
	sess.Cancel()
	sess.Cancel()
	if err := sess.Feed([]byte{1}); err == nil {
		t.Fatal("Feed after Cancel must fail")
	}
	f.control <- "delta:不该出现"
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(partials) != 3 {
		t.Fatalf("partial after cancel: %v", partials)
	}
}

func TestMLXAudioRealtimeRejectsNonStreamingModel(t *testing.T) {
	f := newFakeRealtimeServer(t)
	f.reject = "model 'qwen3' does not support streaming"
	rp, ok := voice.ASRRealtime(f.provider())
	if !ok {
		t.Fatal("expected realtime negotiation")
	}
	_, err := rp.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1},
	})
	if err == nil {
		t.Fatal("expected error for non-streaming model")
	}
	code, retryable, ok := voice.ASRErrorInfo(err)
	if !ok || code != "asr_invalid_input" || retryable {
		t.Fatalf("err code=%q retryable=%v ok=%v err=%v", code, retryable, ok, err)
	}
	if !strings.Contains(err.Error(), "does not support streaming") {
		t.Fatalf("error should carry server message: %v", err)
	}
}

func TestMLXAudioRealtimeRequiresRealtimeModel(t *testing.T) {
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: "http://127.0.0.1:8000", Model: "whole-model"})
	if p.Capabilities().Realtime {
		t.Fatal("Realtime capability must be false without RealtimeModel")
	}
	if _, ok := voice.ASRRealtime(p); ok {
		t.Fatal("ASRRealtime must not negotiate without RealtimeModel")
	}
	// 直接调用仍给出可执行的配置错误（不静默回落）。
	_, err := p.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1},
	})
	if err == nil {
		t.Fatal("expected config error")
	}
	if code, _, _ := voice.ASRErrorInfo(err); code != "asr_invalid_input" {
		t.Fatalf("code = %q, want asr_invalid_input", code)
	}
}

func TestMLXAudioRealtimeFormatValidation(t *testing.T) {
	f := newFakeRealtimeServer(t)
	rp, _ := voice.ASRRealtime(f.provider())
	if _, err := rp.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 2},
	}); err == nil {
		t.Fatal("stereo must be rejected")
	}
	if _, err := rp.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		Format: voice.AudioFormat{Codec: "wav", SampleRate: 16000, Channels: 1},
	}); err == nil {
		t.Fatal("wav must be rejected")
	}
}

func TestMLXAudioRealtimeServerErrorStopsSession(t *testing.T) {
	f := newFakeRealtimeServer(t)
	rp, _ := voice.ASRRealtime(f.provider())
	sess, err := rp.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1},
	})
	if err != nil {
		t.Fatalf("OpenRealtime: %v", err)
	}
	defer sess.Cancel()
	f.control <- "error:decoder crashed"
	waitFor(t, func() bool {
		return sess.Feed([]byte{1, 2}) != nil
	})
	// 错误应可分类（asr_unavailable）且带服务端消息。
	inner := sess.(*mlxRealtimeSession)
	code, _, ok := voice.ASRErrorInfo(inner.Err())
	if !ok || code != "asr_unavailable" {
		t.Fatalf("session err = %v (code=%q ok=%v)", inner.Err(), code, ok)
	}
	if !strings.Contains(inner.Err().Error(), "decoder crashed") {
		t.Fatalf("session err should carry server message: %v", inner.Err())
	}
}

// RealtimeBaseURL 与 BaseURL 分开配（本机：整段在 mlx 8000，流式在 X-ASR sidecar 8001）。
func TestMLXAudioRealtimeUsesRealtimeBaseURL(t *testing.T) {
	f := newFakeRealtimeServer(t)
	p := NewMLXAudioProvider(MLXAudioConfig{
		BaseURL:         "http://127.0.0.1:1", // 整段端点不可达也没关系：流式走 RealtimeBaseURL
		Model:           "whole-model",
		RealtimeModel:   "rt-model",
		RealtimeBaseURL: f.srv.URL,
	})
	rp, ok := voice.ASRRealtime(p)
	if !ok {
		t.Fatal("expected realtime negotiation")
	}
	sess, err := rp.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1},
	})
	if err != nil {
		t.Fatalf("OpenRealtime via RealtimeBaseURL: %v", err)
	}
	sess.Cancel()
}

func TestMLXAudioRealtimeDialFailureIsRetryable(t *testing.T) {
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: "http://127.0.0.1:1", RealtimeModel: "rt-model"})
	_, err := p.OpenRealtime(context.Background(), voice.ASRRealtimeOptions{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1},
	})
	if err == nil {
		t.Fatal("expected dial failure")
	}
	code, retryable, ok := voice.ASRErrorInfo(err)
	if !ok || code != "asr_unavailable" || !retryable {
		t.Fatalf("code=%q retryable=%v ok=%v err=%v", code, retryable, ok, err)
	}
}
