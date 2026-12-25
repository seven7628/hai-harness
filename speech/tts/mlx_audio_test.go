package tts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/speech"
)

func TestMLXAudioTTSSynthesizeSuccess(t *testing.T) {
	wav := testWAV(24000, 2400) // 100ms
	var gotPath, gotContentType string
	var gotBody mlxAudioTTSRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav)
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{
		BaseURL: srv.URL + "/",
		Model:   "/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit",
	})
	res, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{
		RequestID: "seg_1#1",
		Text:      "你好，我是你的软件工程助手。",
		Voice:     speech.VoiceSpec{Provider: "mlx_audio", VoiceID: "Serena", Language: "zh-CN", Instructions: "用开心一点的语气说"},
		Format:    "wav",
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if res.Format != "wav" || len(res.Audio) != len(wav) {
		t.Fatalf("result format=%q bytes=%d want %d", res.Format, len(res.Audio), len(wav))
	}
	if res.Duration < 90*time.Millisecond || res.Duration > 110*time.Millisecond {
		t.Fatalf("duration = %v (want ~100ms)", res.Duration)
	}
	if gotPath != "/v1/audio/speech" {
		t.Fatalf("path = %q", gotPath)
	}
	if !strings.HasPrefix(gotContentType, "application/json") {
		t.Fatalf("content-type = %q", gotContentType)
	}
	if gotBody.Model != "/models/Qwen3-TTS-12Hz-0.6B-CustomVoice-8bit" {
		t.Fatalf("model = %q", gotBody.Model)
	}
	if gotBody.Input != "你好，我是你的软件工程助手。" || gotBody.Voice != "Serena" {
		t.Fatalf("input/voice = %q / %q", gotBody.Input, gotBody.Voice)
	}
	if gotBody.LangCode != "chinese" || gotBody.Instruct != "用开心一点的语气说" {
		t.Fatalf("lang/instruct = %q / %q", gotBody.LangCode, gotBody.Instruct)
	}
	if gotBody.ResponseFormat != "wav" || gotBody.Stream {
		t.Fatalf("format/stream = %q / %v", gotBody.ResponseFormat, gotBody.Stream)
	}
}

func TestMLXAudioTTSDefaults(t *testing.T) {
	var gotBody mlxAudioTTSRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write(testWAV(24000, 240))
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/cfg/model"})
	// VoiceID / Language / Request.Format / req.Voice.Model 都留空
	_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好。"})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if gotBody.Model != "/cfg/model" {
		t.Fatalf("fallback model = %q", gotBody.Model)
	}
	if gotBody.Voice != "Vivian" {
		t.Fatalf("default voice = %q", gotBody.Voice)
	}
	if gotBody.LangCode != "" {
		t.Fatalf("auto language must be omitted, got %q", gotBody.LangCode)
	}
	if gotBody.ResponseFormat != "wav" {
		t.Fatalf("default format = %q", gotBody.ResponseFormat)
	}
	// req.Voice.Model 优先于 cfg.Model
	_, err = p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{
		Text: "你好。", Voice: speech.VoiceSpec{Model: "/req/model", Language: "auto"},
	})
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if gotBody.Model != "/req/model" || gotBody.LangCode != "" {
		t.Fatalf("req model/lang = %q / %q", gotBody.Model, gotBody.LangCode)
	}
}

func TestMLXAudioTTSLanguageMapping(t *testing.T) {
	cases := map[string]string{
		"":                "",
		"auto":            "",
		"zh":              "chinese",
		"zh-CN":           "chinese",
		"Chinese":         "chinese",
		"en":              "english",
		"en-US":           "english",
		"ja-JP":           "japanese",
		"ko":              "korean",
		"de":              "german",
		"fr":              "french",
		"ru":              "russian",
		"pt":              "portuguese",
		"es":              "spanish",
		"it":              "italian",
		"beijing_dialect": "beijing_dialect",
		"sichuan_dialect": "sichuan_dialect",
	}
	for in, want := range cases {
		if got := mlxAudioTTSLanguage(in); got != want {
			t.Fatalf("mlxAudioTTSLanguage(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestMLXAudioTTSRejectsBadInput(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("server must not be called")
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/model"})

	_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "   "})
	assertTTSError(t, err, speech.ErrCodeInvalidInput, false)

	_, err = p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: strings.Repeat("字", mlxAudioTTSMaxTextRunes+1)})
	assertTTSError(t, err, speech.ErrCodeInvalidInput, false)

	pNoModel := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL})
	_, err = pNoModel.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好。"})
	assertTTSError(t, err, speech.ErrCodeInvalidInput, false)
	if !strings.Contains(err.Error(), "model 未配置") {
		t.Fatalf("missing model message = %v", err)
	}

	// 流式同样先做入参校验（不打服务端）：空文本 / 超长文本都是 invalid_input。
	st, err := p.Stream(context.Background(), speech.TTSSynthesizeRequest{Text: "  "})
	if err == nil || st != nil {
		t.Fatalf("Stream(empty) must fail explicitly, got %v, %v", st, err)
	}
	assertTTSError(t, err, speech.ErrCodeInvalidInput, false)
	st, err = p.Stream(context.Background(), speech.TTSSynthesizeRequest{Text: strings.Repeat("字", mlxAudioTTSMaxTextRunes+1)})
	if err == nil || st != nil {
		t.Fatalf("Stream(too long) must fail explicitly, got %v, %v", st, err)
	}
	assertTTSError(t, err, speech.ErrCodeInvalidInput, false)
}

func TestMLXAudioTTSHTTPErrorMapping(t *testing.T) {
	cases := []struct {
		status    int
		body      string
		code      speech.ErrorCode
		retryable bool
		contains  string
	}{
		{404, `{"detail":"model not found"}`, speech.ErrCodeUnsupported, false, "model 路径"},
		{400, `{"detail":"invalid input"}`, speech.ErrCodeInvalidInput, false, "invalid input"},
		{422, `{"detail":[{"msg":"bad","type":"x"}]}`, speech.ErrCodeInvalidInput, false, "bad"},
		{401, ``, speech.ErrCodeAuth, false, "HTTP 401"},
		{429, `{"detail":"busy"}`, speech.ErrCodeRateLimit, true, "HTTP 429"},
		{500, `{"detail":"Failed to load model"}`, speech.ErrCodeUnavailable, true, "Failed to load model"},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/m"})
		_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好。"})
		srv.Close()
		assertTTSError(t, err, tc.code, tc.retryable)
		if err != nil && !strings.Contains(err.Error(), tc.contains) {
			t.Fatalf("status %d message %q missing %q", tc.status, err.Error(), tc.contains)
		}
	}
}

func TestMLXAudioTTSTransportErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := srv.URL
	srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: deadURL, Model: "/m"})
	_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好。"})
	assertTTSError(t, err, speech.ErrCodeUnavailable, true)
	if err != nil && !strings.Contains(err.Error(), "127.0.0.1:8000") {
		t.Fatalf("unreachable message should hint local server: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = p.Synthesize(ctx, speech.TTSSynthesizeRequest{Text: "你好。"})
	assertTTSError(t, err, speech.ErrCodeCancelled, false)

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write(testWAV(24000, 240))
	}))
	defer slow.Close()
	p3 := NewMLXAudioProvider(MLXAudioConfig{BaseURL: slow.URL, Model: "/m"})
	tctx, tcancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer tcancel()
	_, err = p3.Synthesize(tctx, speech.TTSSynthesizeRequest{Text: "你好。"})
	assertTTSError(t, err, speech.ErrCodeTimeout, true)
}

func TestMLXAudioTTSAudioTooLarge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(testWAV(24000, 2400))
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/m", MaxAudioBytes: 512})
	_, err := p.Synthesize(context.Background(), speech.TTSSynthesizeRequest{Text: "你好。"})
	assertTTSError(t, err, speech.ErrCodeTooLarge, false)
}

func TestMLXAudioTTSNameAndCaps(t *testing.T) {
	p := NewMLXAudioProvider(MLXAudioConfig{})
	if p.Name() != "mlx_audio" {
		t.Fatalf("name = %q", p.Name())
	}
	caps := p.Capabilities()
	if !caps.Streaming || !caps.Instructions || caps.MaxTextRunes != mlxAudioTTSMaxTextRunes {
		t.Fatalf("caps = %+v", caps)
	}
	if len(caps.Formats) != 1 || caps.Formats[0] != "wav" || len(caps.SampleRates) != 1 || caps.SampleRates[0] != 24000 {
		t.Fatalf("formats/rates = %v / %v", caps.Formats, caps.SampleRates)
	}
}

// TestMLXAudioTTSStreamUnits 流式响应 = 连续到达的独立 WAV 单元（本机服务每个
// streaming_interval 一片），Provider 必须按 RIFF 边界切开、每片标 Standalone。
func TestMLXAudioTTSStreamUnits(t *testing.T) {
	unit1 := testWAV(24000, 2400) // 100ms
	unit2 := testWAV(24000, 4800) // 200ms
	unit3 := testWAV(24000, 1200) // 50ms
	var gotBody mlxAudioTTSRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "audio/wav")
		fl, _ := w.(http.Flusher)
		for _, u := range [][]byte{unit1, unit2, unit3} {
			_, _ = w.Write(u)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/models/qwen3-tts"})
	st, err := p.Stream(context.Background(), speech.TTSSynthesizeRequest{
		RequestID: "seg_1#1", Text: "你好，我是你的软件工程助手。",
		Voice: speech.VoiceSpec{VoiceID: "Serena", Language: "zh-CN"}, Format: "mp3",
	})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer st.Close()
	if !gotBody.Stream || gotBody.ResponseFormat != "wav" {
		t.Fatalf("request stream=%v format=%q, want true/wav", gotBody.Stream, gotBody.ResponseFormat)
	}
	want := [][]byte{unit1, unit2, unit3}
	got := 0
	for {
		ev, rerr := st.Recv()
		if len(ev.AudioDelta) > 0 {
			if !ev.Standalone {
				t.Fatalf("delta %d not standalone", got)
			}
			if got >= len(want) || !bytes.Equal(ev.AudioDelta, want[got]) {
				t.Fatalf("delta %d = %d bytes (want %d bytes, byte-identical)", got, len(ev.AudioDelta), len(want[min(got, len(want)-1)]))
			}
			got++
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				t.Fatalf("Recv: %v", rerr)
			}
			break
		}
		if ev.IsFinal {
			break
		}
	}
	if got != len(want) {
		t.Fatalf("units = %d, want %d", got, len(want))
	}
}

// TestMLXAudioTTSStreamTruncatedUnit：服务端在单元中途断开 → 报错，不把半截 WAV 当正常结束。
func TestMLXAudioTTSStreamTruncatedUnit(t *testing.T) {
	wav := testWAV(24000, 2400)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(wav[:len(wav)-100])
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/models/qwen3-tts"})
	st, err := p.Stream(context.Background(), speech.TTSSynthesizeRequest{Text: "你好。", Format: "wav"})
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	defer st.Close()
	for {
		ev, rerr := st.Recv()
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				t.Fatalf("truncated stream ended as clean EOF (half WAV must surface as an error)")
			}
			return
		}
		if ev.IsFinal {
			t.Fatalf("truncated stream reported IsFinal")
		}
	}
}

func assertTTSError(t *testing.T, err error, wantCode speech.ErrorCode, wantRetryable bool) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected speech error %s, got nil", wantCode)
	}
	var se *speech.Error
	if !errors.As(err, &se) {
		t.Fatalf("error is not *speech.Error: %T %v", err, err)
	}
	if se.Code != wantCode || se.Retryable != wantRetryable {
		t.Fatalf("speech error code=%q retryable=%v (want %q/%v): %v", se.Code, se.Retryable, wantCode, wantRetryable, err)
	}
}

// Prewarm 走流式端点只取首片就收手（载入模型 + 热首片路径，不占满一整段合成）。
func TestMLXAudioTTSPrewarmStreamsAndStopsAtFirstUnit(t *testing.T) {
	unit := testWAV(24000, 2400)
	var gotBody mlxAudioTTSRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(unit)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		<-r.Context().Done()
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "/models/qwen3-tts", DefaultVoice: "Serena"})
	var _ speech.TTSPrewarmer = p
	if err := p.Prewarm(context.Background()); err != nil {
		t.Fatalf("Prewarm: %v", err)
	}
	if !gotBody.Stream || gotBody.ResponseFormat != "wav" || gotBody.Voice != "Serena" {
		t.Fatalf("prewarm request = %+v, want stream wav with default voice", gotBody)
	}
}
