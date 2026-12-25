package asr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

func TestMLXAudioTranscribeSuccess(t *testing.T) {
	var gotPath, gotModel, gotFormat, gotLanguage, gotFileHead string
	var gotFileLen int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
		}
		gotModel = r.FormValue("model")
		gotFormat = r.FormValue("response_format")
		gotLanguage = r.FormValue("language")
		f, _, err := r.FormFile("file")
		if err != nil {
			t.Errorf("form file: %v", err)
		} else {
			data, _ := io.ReadAll(f)
			gotFileLen = len(data)
			if len(data) >= 12 {
				gotFileHead = string(data[:4]) + "/" + string(data[8:12])
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "你好，请用一句话介绍你自己。",
			"language": []string{"Chinese"},
			"segments": []map[string]any{{"text": "你好，请用一句话介绍你自己。", "start": 0.0, "end": 3.0}},
		})
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{
		BaseURL:  srv.URL + "/",
		Model:    "/models/Qwen3-ASR-0.6B-8bit",
		Language: "zh-CN",
	})
	pcm := make([]byte, 3200)
	res, err := p.Transcribe(context.Background(), voice.ASRRequest{
		InputID:    "in_1",
		Format:     voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20},
		PCM:        pcm,
		DurationMs: 100,
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if res.Text != "你好，请用一句话介绍你自己。" {
		t.Fatalf("text = %q", res.Text)
	}
	if res.Language != "Chinese" || res.StartMs != 0 || res.EndMs != 100 {
		t.Fatalf("result = %+v", res)
	}
	if gotPath != "/v1/audio/transcriptions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotModel != "/models/Qwen3-ASR-0.6B-8bit" || gotFormat != "verbose_json" || gotLanguage != "zh-CN" {
		t.Fatalf("fields model=%q format=%q language=%q", gotModel, gotFormat, gotLanguage)
	}
	if gotFileHead != "RIFF/WAVE" || gotFileLen != 44+len(pcm) {
		t.Fatalf("uploaded wav head=%q len=%d", gotFileHead, gotFileLen)
	}
}

func TestMLXAudioTranscribeDefaultsAndLanguage(t *testing.T) {
	var gotLanguage string
	var languagePresent bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(1 << 20)
		_, present := r.MultipartForm.Value["language"]
		languagePresent = present
		if v := r.MultipartForm.Value["language"]; len(v) > 0 {
			gotLanguage = v[0]
		}
		// 非 verbose_json（缺 language 字段）也要能解析
		_ = json.NewEncoder(w).Encode(map[string]any{"text": "  hello  "})
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "mlx-community/Qwen3-ASR-0.6B-8bit", Language: "auto"})
	res, err := p.Transcribe(context.Background(), voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "wav", SampleRate: 16000, Channels: 1},
		PCM:    []byte("RIFFxxxxWAVEfmt "),
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if res.Text != "hello" || res.Language != "" {
		t.Fatalf("result = %+v", res)
	}
	if languagePresent || gotLanguage != "" {
		t.Fatalf("auto language must be omitted, got present=%v value=%q", languagePresent, gotLanguage)
	}
}

func TestMLXAudioTranscribeRejectsBadConfigAndAudio(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// model 未配置
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL})
	_, err := p.Transcribe(context.Background(), voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1}, PCM: []byte{0, 0},
	})
	assertASRError(t, err, "asr_invalid_input", false)

	// 用例 2：空音频 → 不发请求、零结果
	p = NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})
	res, err := p.Transcribe(context.Background(), voice.ASRRequest{Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1}})
	if err != nil || res.Text != "" {
		t.Fatalf("empty audio = %+v, %v", res, err)
	}

	// 不支持的编码
	_, err = p.Transcribe(context.Background(), voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "webm", SampleRate: 16000, Channels: 1}, PCM: []byte{1, 2, 3},
	})
	assertASRError(t, err, "asr_invalid_input", false)

	// 超过时长上限
	p2 := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m", MaxAudioMs: 1000})
	_, err = p2.Transcribe(context.Background(), voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1}, PCM: []byte{0, 0}, DurationMs: 2000,
	})
	assertASRError(t, err, "asr_invalid_input", false)

	if called {
		t.Fatalf("server must not be called for rejected requests")
	}
}

func TestMLXAudioTranscribeHTTPErrorMapping(t *testing.T) {
	cases := []struct {
		status    int
		body      string
		code      string
		retryable bool
		contains  string
	}{
		{404, `{"detail":"Model not found: 'x' is not a known HuggingFace repo or local path"}`, "asr_invalid_input", false, "model 路径"},
		{400, `{"detail":"invalid audio"}`, "asr_invalid_input", false, "invalid audio"},
		{422, `{"detail":{"msg":"bad"}}`, "asr_invalid_input", false, "bad"},
		{401, ``, "asr_auth", false, "HTTP 401"},
		{429, `{"detail":"busy"}`, "asr_rate_limit", true, "服务繁忙"},
		{500, `{"detail":"Failed to load model"}`, "asr_unavailable", true, "Failed to load model"},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})
		_, err := p.Transcribe(context.Background(), voice.ASRRequest{
			Format: voice.AudioFormat{Codec: "wav", SampleRate: 16000, Channels: 1}, PCM: []byte("RIFFxxxxWAVE"),
		})
		srv.Close()
		assertASRError(t, err, tc.code, tc.retryable)
		if err != nil && !strings.Contains(err.Error(), tc.contains) {
			t.Fatalf("status %d message %q missing %q", tc.status, err.Error(), tc.contains)
		}
	}
}

func TestMLXAudioTranscribeTransportErrors(t *testing.T) {
	// 连接失败 → asr_unavailable（可重试），提示启动本机服务
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := srv.URL
	srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: deadURL, Model: "m"})
	_, err := p.Transcribe(context.Background(), voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "wav", SampleRate: 16000, Channels: 1}, PCM: []byte("RIFFxxxxWAVE"),
	})
	assertASRError(t, err, "asr_unavailable", true)
	if err != nil && !strings.Contains(err.Error(), "127.0.0.1:8000") {
		t.Fatalf("unreachable message should hint local server: %v", err)
	}

	// context 取消 → asr_cancelled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Transcribe(ctx, voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "wav", SampleRate: 16000, Channels: 1}, PCM: []byte("RIFFxxxxWAVE"),
	})
	assertASRError(t, err, "asr_cancelled", false)

	// 服务端慢于 deadline → asr_timeout（可重试）
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = io.WriteString(w, `{"text":"late"}`)
	}))
	defer slow.Close()
	p3 := NewMLXAudioProvider(MLXAudioConfig{BaseURL: slow.URL, Model: "m"})
	tctx, tcancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer tcancel()
	_, err = p3.Transcribe(tctx, voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "wav", SampleRate: 16000, Channels: 1}, PCM: []byte("RIFFxxxxWAVE"),
	})
	assertASRError(t, err, "asr_timeout", true)
}

func TestMLXAudioProviderNameAndCaps(t *testing.T) {
	p := NewMLXAudioProvider(MLXAudioConfig{Model: "m"})
	if p.Name() != "mlx_audio" {
		t.Fatalf("name = %q", p.Name())
	}
	caps := p.Capabilities()
	// 结果侧流式（stream=true，ndjson）：能力位与 ASRStreamProvider 接口同时成立。
	if !caps.Streaming || caps.MaxAudioMs != mlxAudioASRDefaultMaxMs {
		t.Fatalf("caps = %+v", caps)
	}
	if len(caps.Formats) != 2 || caps.Formats[0] != "pcm16" || caps.Formats[1] != "wav" {
		t.Fatalf("formats = %v", caps.Formats)
	}
}

func TestMLXAudioParseLanguageVariants(t *testing.T) {
	if got := mlxASRParseLanguage(json.RawMessage(`["Chinese"]`)); got != "Chinese" {
		t.Fatalf("array parse = %q", got)
	}
	if got := mlxASRParseLanguage(json.RawMessage(`"English"`)); got != "English" {
		t.Fatalf("string parse = %q", got)
	}
	if got := mlxASRParseLanguage(nil); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func assertASRError(t *testing.T, err error, wantCode string, wantRetryable bool) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected ASRError %s, got nil", wantCode)
	}
	var ae *voice.ASRError
	if !errors.As(err, &ae) {
		t.Fatalf("error is not *voice.ASRError: %T %v", err, err)
	}
	if ae.Code != wantCode || ae.Retryable != wantRetryable {
		t.Fatalf("ASRError code=%q retryable=%v (want %q/%v): %v", ae.Code, ae.Retryable, wantCode, wantRetryable, err)
	}
}

// Prewarm 走同一条转写端点（模型懒加载，预热即把模型载入内存）；不传任何真实内容。
func TestMLXAudioASRPrewarmHitsTranscriptions(t *testing.T) {
	hits, gotFileLen := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
		} else if f, _, err := r.FormFile("file"); err == nil {
			data, _ := io.ReadAll(f)
			gotFileLen = len(data)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"text": ""})
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/models/Qwen3-ASR-0.6B-8bit"})
	var _ voice.ASRPrewarmer = p
	if err := p.Prewarm(context.Background()); err != nil {
		t.Fatalf("Prewarm: %v", err)
	}
	if hits != 1 || gotFileLen < 44 {
		t.Fatalf("hits=%d file_len=%d, want 1 hit with a wav file", hits, gotFileLen)
	}
}
