package asr

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/voice"
)

func TestAliyunASRTranscribeSuccess(t *testing.T) {
	var gotPath, gotAuth, gotWorkspace, gotModel, gotType, gotData string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotWorkspace = r.Header.Get("X-DashScope-WorkSpace")
		var req aliyunASRRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		gotModel = req.Model
		if len(req.Messages) == 0 || len(req.Messages[0].Content) == 0 {
			t.Errorf("missing messages: %+v", req)
		} else {
			part := req.Messages[0].Content[0]
			gotType = part.Type
			if part.InputAudio != nil {
				gotData = part.InputAudio.Data
			}
		}
		if req.Stream {
			t.Errorf("stream must be false")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{"role": "assistant", "content": "你好，这是语音输入。"},
			}},
			"request_id": "req_asr_1",
		})
	}))
	defer srv.Close()
	p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{
		APIKey:      "sk-asr-secret",
		BaseURL:     srv.URL + "/compatible-mode/v1/",
		WorkspaceID: "ws_asr",
		Model:       "qwen3-asr-flash",
	})
	pcm := make([]byte, 3200) // 100ms @ 16k mono s16le
	res, err := p.Transcribe(context.Background(), voice.ASRRequest{
		InputID:    "in_1",
		Format:     voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20},
		PCM:        pcm,
		DurationMs: 100,
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if res.Text != "你好，这是语音输入。" || res.EndMs != 100 {
		t.Fatalf("result = %+v", res)
	}
	if gotPath != "/compatible-mode/v1/chat/completions" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer sk-asr-secret" || gotWorkspace != "ws_asr" || gotModel != "qwen3-asr-flash" {
		t.Fatalf("headers/model auth=%q ws=%q model=%q", gotAuth, gotWorkspace, gotModel)
	}
	if gotType != "input_audio" {
		t.Fatalf("content type = %q", gotType)
	}
	const prefix = "data:audio/wav;base64,"
	if !strings.HasPrefix(gotData, prefix) {
		t.Fatalf("data URI prefix = %q", gotData[:min(len(gotData), 40)])
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(gotData, prefix))
	if err != nil {
		t.Fatalf("decode data URI: %v", err)
	}
	if len(decoded) != 44+len(pcm) || string(decoded[0:4]) != "RIFF" || string(decoded[8:12]) != "WAVE" {
		t.Fatalf("wrapped WAV invalid: len=%d head=%q", len(decoded), decoded[:min(len(decoded), 12)])
	}
	// 16000 Hz mono
	if sr := int(decoded[24]) | int(decoded[25])<<8 | int(decoded[26])<<16 | int(decoded[27])<<24; sr != 16000 {
		t.Fatalf("wav sample rate = %d", sr)
	}
}

func TestAliyunASRContentArrayAndLanguageOption(t *testing.T) {
	var opts *aliyunASROptions
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req aliyunASRRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		opts = req.ASROptions
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "第一段"}, {"type": "text", "text": "第二段"}},
				},
			}},
		})
	}))
	defer srv.Close()
	p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{
		APIKey: "sk-x", BaseURL: srv.URL, Language: "zh-CN",
	})
	res, err := p.Transcribe(context.Background(), voice.ASRRequest{
		Format: voice.AudioFormat{Codec: "wav", SampleRate: 16000, Channels: 1},
		PCM:    []byte("not-a-riff"),
	})
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	if res.Text != "第一段\n第二段" {
		t.Fatalf("text = %q", res.Text)
	}
	if opts == nil || opts.Language != "zh" || !opts.EnableITN {
		t.Fatalf("asr_options = %+v", opts)
	}
}

func TestAliyunASRErrorsAndLimits(t *testing.T) {
	p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{BaseURL: "http://127.0.0.1:1"})
	if _, err := p.Transcribe(context.Background(), voice.ASRRequest{PCM: []byte{1, 2}}); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("missing key err = %v", err)
	}
	p2 := NewAliyunDashScopeProvider(AliyunDashScopeConfig{APIKey: "sk-x", BaseURL: "http://127.0.0.1:1"})
	if _, err := p2.Transcribe(context.Background(), voice.ASRRequest{PCM: []byte{1, 2}, DurationMs: 5*60*1000 + 1}); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("duration limit err = %v", err)
	}
	if _, err := p2.Transcribe(context.Background(), voice.ASRRequest{PCM: []byte{1, 2}, Format: voice.AudioFormat{Codec: "flac"}}); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("format err = %v", err)
	}
	// empty audio returns empty result (actor cancels as no_speech)
	res, err := p2.Transcribe(context.Background(), voice.ASRRequest{})
	if err != nil || res.Text != "" {
		t.Fatalf("empty audio res=%+v err=%v", res, err)
	}
	if _, err := p2.Transcribe(context.Background(), voice.ASRRequest{PCM: make([]byte, 10<<20+2)}); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("size limit err = %v", err)
	}

	cases := []struct {
		status int
		body   string
		want   string
	}{
		{401, `{"code":"InvalidApiKey","message":"bad key sk-secret"}`, "API key"},
		{429, `{"code":"Throttling","message":"slow down"}`, "限流"},
		{500, `{"code":"InternalError","message":"oops"}`, "HTTP 500"},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{APIKey: "sk-secret", BaseURL: srv.URL})
			_, err := p.Transcribe(context.Background(), voice.ASRRequest{PCM: []byte{1, 2}, Format: voice.AudioFormat{Codec: "pcm16"}})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "sk-secret") {
				t.Fatalf("error leaked api key: %v", err)
			}
		})
	}
}

func TestAliyunASRCapabilitiesAndURL(t *testing.T) {
	p := NewAliyunDashScopeProvider(AliyunDashScopeConfig{})
	if p.Name() != "aliyun_dashscope" {
		t.Fatalf("name = %q", p.Name())
	}
	caps := p.Capabilities()
	if caps.Streaming || caps.MaxAudioMs != 5*60*1000 {
		t.Fatalf("caps = %+v", caps)
	}
	for _, base := range []string{"https://dashscope.aliyuncs.com", "https://dashscope.aliyuncs.com/", "https://dashscope.aliyuncs.com/compatible-mode/v1", "https://dashscope.aliyuncs.com/api/v1"} {
		if got := joinAliyunURL(base, aliyunASREndpoint); got != "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions" {
			t.Errorf("join(%q) = %q", base, got)
		}
	}
}
