package tts

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/speech"
)

func testWAV(sampleRate int, samples int) []byte {
	pcmBytes := samples * 2
	buf := make([]byte, 44+pcmBytes)
	copy(buf[0:4], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:8], uint32(36+pcmBytes))
	copy(buf[8:12], "WAVE")
	copy(buf[12:16], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:20], 16)
	binary.LittleEndian.PutUint16(buf[20:22], 1)
	binary.LittleEndian.PutUint16(buf[22:24], 1)
	binary.LittleEndian.PutUint32(buf[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(buf[28:32], uint32(sampleRate*2))
	binary.LittleEndian.PutUint16(buf[32:34], 2)
	binary.LittleEndian.PutUint16(buf[34:36], 16)
	copy(buf[36:40], "data")
	binary.LittleEndian.PutUint32(buf[40:44], uint32(pcmBytes))
	return buf
}

func TestAliyunTTSSynthesizeSuccessAndDownloadNoKeyLeak(t *testing.T) {
	wav := testWAV(24000, 2400) // 100ms
	var authHeader, workspaceHeader, bodyModel, bodyText, bodyVoice, bodyLang string
	var downloadAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			authHeader = r.Header.Get("Authorization")
			workspaceHeader = r.Header.Get("X-DashScope-WorkSpace")
			var req aliyunTTSRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode request: %v", err)
			}
			bodyModel = req.Model
			bodyText = req.Input.Text
			bodyVoice = req.Input.Voice
			bodyLang = req.Input.LanguageType
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"finish_reason": "stop",
					"audio": map[string]any{
						"url": srvURL(r) + "/audio.wav",
						"id":  "aud_1",
					},
				},
				"request_id": "req_1",
			})
		case "/audio.wav":
			downloadAuth.Store(r.Header.Get("Authorization"))
			w.Header().Set("Content-Type", "audio/wav")
			_, _ = w.Write(wav)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{
		APIKey:      "sk-test-secret",
		BaseURL:     srv.URL + "/",
		WorkspaceID: "ws_123",
	})
	res, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{
		Text: "你好，世界。",
		Voice: speech.VoiceSpec{
			Provider: "aliyun_dashscope", Model: "qwen3-tts-flash", VoiceID: "Cherry", Language: "zh-CN",
		},
		Format: "wav",
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if res.Format != "wav" || len(res.Audio) != len(wav) {
		t.Fatalf("result format=%q bytes=%d want %d", res.Format, len(res.Audio), len(wav))
	}
	if res.Duration != 100*time.Millisecond {
		t.Fatalf("duration = %v, want 100ms", res.Duration)
	}
	if authHeader != "Bearer sk-test-secret" {
		t.Fatalf("Authorization = %q", authHeader)
	}
	if workspaceHeader != "ws_123" {
		t.Fatalf("workspace header = %q", workspaceHeader)
	}
	if bodyModel != "qwen3-tts-flash" || bodyText != "你好，世界。" || bodyVoice != "Cherry" || bodyLang != "Chinese" {
		t.Fatalf("request body model=%q text=%q voice=%q lang=%q", bodyModel, bodyText, bodyVoice, bodyLang)
	}
	if got, _ := downloadAuth.Load().(string); got != "" {
		t.Fatalf("download request leaked Authorization header: %q", got)
	}
}

func srvURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

func TestAliyunTTSValidationAndErrors(t *testing.T) {
	// Missing key is a classified auth error, no network.
	p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{BaseURL: "http://127.0.0.1:1"})
	_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好"})
	var se *speech.Error
	if !errors.As(err, &se) || se.Code != speech.ErrCodeAuth || se.Retryable {
		t.Fatalf("missing key err = %v", err)
	}

	// Text limit checked before HTTP.
	p2 := NewAliyunDashScopeProvider(AliyunDashScopeConfig{APIKey: "sk-x", BaseURL: "http://127.0.0.1:1"})
	_, err = p2.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: strings.Repeat("字", 601)})
	if !errors.As(err, &se) || se.Code != speech.ErrCodeInvalidInput {
		t.Fatalf("too long err = %v", err)
	}

	cases := []struct {
		status    int
		body      string
		code      speech.ErrorCode
		retryable bool
	}{
		{401, `{"code":"InvalidApiKey","message":"bad key sk-secret"}`, speech.ErrCodeAuth, false},
		{403, `{"code":"Forbidden","message":"no access"}`, speech.ErrCodeAuth, false},
		{429, `{"code":"Throttling","message":"slow down"}`, speech.ErrCodeRateLimit, true},
		{400, `{"code":"InvalidParameter","message":"bad voice"}`, speech.ErrCodeInvalidInput, false},
		{404, `{"code":"ModelNotFound","message":"model not found"}`, speech.ErrCodeUnsupported, false},
		{500, `{"code":"InternalError","message":"oops"}`, speech.ErrCodeUnavailable, true},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{APIKey: "sk-secret", BaseURL: srv.URL})
			_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好"})
			var se *speech.Error
			if !errors.As(err, &se) {
				t.Fatalf("err = %v, want *speech.Error", err)
			}
			if se.Code != tc.code || se.Retryable != tc.retryable {
				t.Fatalf("code=%s retryable=%v, want %s/%v (%v)", se.Code, se.Retryable, tc.code, tc.retryable, err)
			}
			if strings.Contains(err.Error(), "sk-secret") {
				t.Fatalf("error leaked api key: %v", err)
			}
		})
	}
}

func TestAliyunTTSDownloadTooLargeAndStreamingUnsupported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/audio.wav" {
			_, _ = w.Write(make([]byte, 2048))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"output": map[string]any{"audio": map[string]any{"url": srvURL(r) + "/audio.wav"}},
		})
	}))
	defer srv.Close()
	p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{APIKey: "sk-x", BaseURL: srv.URL, MaxAudioBytes: 1024})
	_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好"})
	var se *speech.Error
	if !errors.As(err, &se) || se.Code != speech.ErrCodeTooLarge {
		t.Fatalf("too large err = %v", err)
	}
	if _, err := p.Stream(context.Background(), speech.TTSSynthesizeRequest{Text: "你好"}); !errors.As(err, &se) || se.Code != speech.ErrCodeUnsupported {
		t.Fatalf("Stream err = %v", err)
	}
}

func TestJoinDashScopeURL(t *testing.T) {
	cases := map[string]string{
		"https://dashscope.aliyuncs.com/":                   "https://dashscope.aliyuncs.com/api/v1/services/aigc/multimodal-generation/generation",
		"https://dashscope.aliyuncs.com/api/v1":             "https://dashscope.aliyuncs.com/api/v1/services/aigc/multimodal-generation/generation",
		"https://dashscope-intl.aliyuncs.com":               "https://dashscope-intl.aliyuncs.com/api/v1/services/aigc/multimodal-generation/generation",
		"https://dashscope.aliyuncs.com/compatible-mode/v1": "https://dashscope.aliyuncs.com/api/v1/services/aigc/multimodal-generation/generation",
	}
	for base, want := range cases {
		if got := joinDashScopeURL(base, aliyunTTSEndpoint); got != want {
			t.Errorf("join(%q) = %q, want %q", base, got, want)
		}
	}
}
