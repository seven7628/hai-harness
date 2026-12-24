package asr

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/voice"
)

// ndjson 流式服务端：把给定行按行刷出去（\n 结尾）。
func streamNDJSONServer(t *testing.T, lines []string, inspect func(r *http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if inspect != nil {
			inspect(r)
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		for _, line := range lines {
			_, _ = io.WriteString(w, line+"\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
}

func streamReq() voice.ASRRequest {
	return voice.ASRRequest{
		InputID:    "in_stream",
		Format:     voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1, FrameMs: 20},
		PCM:        make([]byte, 3200),
		DurationMs: 100,
	}
}

// 结果侧流式：同一次请求里，服务端逐 token 吐增量，provider 必须边收边回调
// 累计文本（不是等整个响应体读完），并在 is_final 处只给一条 Final。
func TestMLXAudioStreamTranscribeEmitsDeltasIncrementally(t *testing.T) {
	firstSeen := make(chan struct{})
	var once sync.Once
	var gotStream, gotFormat, gotModel, gotLanguage string
	var formatPresent bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			return
		}
		gotStream = r.FormValue("stream")
		_, formatPresent = r.MultipartForm.Value["response_format"]
		gotFormat = r.FormValue("response_format")
		gotModel = r.FormValue("model")
		gotLanguage = r.FormValue("language")
		w.Header().Set("Content-Type", "application/x-ndjson")
		write := func(line string) {
			_, _ = io.WriteString(w, line+"\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		write(`{"text":"你好","start":null,"end":null,"is_final":false,"language":"Chinese"}`)
		// 第一条增量到客户端之前不写后面的 token：provider 若是「先读完整个响应再解析」，
		// 这里就会卡到超时，用例随之失败。
		select {
		case <-firstSeen:
		case <-time.After(3 * time.Second):
			t.Errorf("provider 没有在看到第一条增量时立刻回调（像是把响应读完了才解析）")
		}
		write(`{"text":"，请","start":null,"end":null,"is_final":false,"language":"Chinese"}`)
		write(`{"text":"用一句话","start":null,"end":null,"is_final":false,"language":"Chinese"}`)
		write(`{"text":"","start":0.0,"end":3.0,"is_final":true,"language":"Chinese"}`)
	}))
	defer srv.Close()

	p := NewMLXAudioProvider(MLXAudioConfig{
		BaseURL:  srv.URL,
		Model:    "/models/Qwen3-ASR-0.6B-8bit",
		Language: "Chinese",
	})
	var mu sync.Mutex
	var got []voice.ASRPartial
	err := p.StreamTranscribe(context.Background(), streamReq(), func(part voice.ASRPartial) {
		once.Do(func() { close(firstSeen) })
		mu.Lock()
		got = append(got, part)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("StreamTranscribe: %v", err)
	}
	if gotStream != "true" || formatPresent {
		t.Fatalf("stream=%q response_format=%q present=%v（流式请求不得带 response_format）",
			gotStream, gotFormat, formatPresent)
	}
	if gotModel != "/models/Qwen3-ASR-0.6B-8bit" || gotLanguage != "Chinese" {
		t.Fatalf("model=%q language=%q", gotModel, gotLanguage)
	}
	want := []voice.ASRPartial{
		{Text: "你好", Language: "Chinese"},
		{Text: "你好，请", Language: "Chinese"},
		{Text: "你好，请用一句话", Language: "Chinese"},
		{Text: "你好，请用一句话", Language: "Chinese", Final: true},
	}
	if len(got) != len(want) {
		t.Fatalf("partials = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("partial[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// JSON 行可能被 TCP 拆成多段到达：必须按行重组，不能按 read 边界解析。
func TestMLXAudioStreamTranscribeReassemblesSplitLines(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseMultipartForm(8 << 20)
		w.Header().Set("Content-Type", "application/x-ndjson")
		chunks := []string{
			`{"text":"你`,
			`好","is_final":false,"language":"Chinese"}` + "\n" + `{"text":"，`,
			`世界","is_final":false,"language":"Chinese"}` + "\n" + `{"text":"","is_final":tru`,
			`e,"language":"Chinese"}` + "\n",
		}
		for _, c := range chunks {
			_, _ = io.WriteString(w, c)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	defer srv.Close()
	p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m", Language: "Chinese"})
	var got []voice.ASRPartial
	if err := p.StreamTranscribe(context.Background(), streamReq(), func(part voice.ASRPartial) {
		got = append(got, part)
	}); err != nil {
		t.Fatalf("StreamTranscribe: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("partials = %+v, want 3", got)
	}
	if got[0].Text != "你好" || got[1].Text != "你好，世界" || got[2].Text != "你好，世界" || !got[2].Final {
		t.Fatalf("partials = %+v", got)
	}
}

// 空 text、重复/乱序的 is_final、空的中间行、非 JSON 行、无 is_final 的整段对象：
// 都不能产出重复/回退的累计文本，Final 只发一次。
func TestMLXAudioStreamTranscribeLineShapes(t *testing.T) {
	cases := []struct {
		name  string
		lines []string
		want  []voice.ASRPartial
	}{
		{
			name: "empty_text_and_duplicate_final_and_trailing_text",
			lines: []string{
				`{"text":"","is_final":false}`,
				`{"text":"你","is_final":false,"language":"Chinese"}`,
				`{"text":"","is_final":false}`,
				`{"text":"好","is_final":false,"language":"Chinese"}`,
				`{"text":"","is_final":true,"language":"Chinese"}`,
				`{"text":"","is_final":true,"language":"Chinese"}`,
				`{"text":"重复","is_final":false,"language":"Chinese"}`,
			},
			want: []voice.ASRPartial{
				{Text: "你", Language: "Chinese"},
				{Text: "你好", Language: "Chinese"},
				{Text: "你好", Language: "Chinese", Final: true},
			},
		},
		{
			name: "final_before_text_is_out_of_order",
			lines: []string{
				`{"text":"末","is_final":true,"language":"Chinese"}`,
				`{"text":"尾","is_final":false,"language":"Chinese"}`,
			},
			want: []voice.ASRPartial{
				{Text: "末", Language: "Chinese"},
				{Text: "末", Language: "Chinese", Final: true},
			},
		},
		{
			name: "bad_json_and_blank_lines_ignored",
			lines: []string{
				``,
				`   `,
				`not json at all`,
				`{"text":"嗯","is_final":false,"language":"Chinese"}`,
				`{"text":`,
			},
			want: []voice.ASRPartial{
				{Text: "嗯", Language: "Chinese"},
				{Text: "嗯", Language: "Chinese", Final: true},
			},
		},
		{
			name: "eof_without_is_final_still_finalizes_once",
			lines: []string{
				`{"text":"甲","is_final":false}`,
				`{"text":"乙","is_final":false}`,
			},
			want: []voice.ASRPartial{
				{Text: "甲"},
				{Text: "甲乙"},
				{Text: "甲乙", Final: true},
			},
		},
		{
			// 不支持 stream= 的模型：服务端直接吐一条整段结果对象（verbose_json 形状）。
			name: "whole_result_object_without_is_final",
			lines: []string{
				`{"text":"整段文本","language":["Chinese"],"segments":[{"text":"整段文本","start":0,"end":1}]}`,
			},
			want: []voice.ASRPartial{
				{Text: "整段文本", Language: "Chinese"},
				{Text: "整段文本", Language: "Chinese", Final: true},
			},
		},
		{
			name:  "empty_body_no_callbacks",
			lines: nil,
			want:  nil,
		},
		{
			name: "whitespace_only_delta_does_not_emit",
			lines: []string{
				`{"text":"   ","is_final":false}`,
				`{"text":"嗨","is_final":false}`,
				`{"text":"  ","is_final":false}`,
			},
			want: []voice.ASRPartial{
				{Text: "嗨"},
				{Text: "嗨", Final: true},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := streamNDJSONServer(t, tc.lines, nil)
			defer srv.Close()
			p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})
			var got []voice.ASRPartial
			if err := p.StreamTranscribe(context.Background(), streamReq(), func(part voice.ASRPartial) {
				got = append(got, part)
			}); err != nil {
				t.Fatalf("StreamTranscribe: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("partials = %+v, want %+v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("partial[%d] = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

// 流式路径的错误分类必须与非流式一致；已经回调过的文本不因后段失败而丢失。
func TestMLXAudioStreamTranscribeErrors(t *testing.T) {
	t.Run("in_band_error_line_after_deltas", func(t *testing.T) {
		srv := streamNDJSONServer(t, []string{
			`{"text":"半句","is_final":false,"language":"Chinese"}`,
			`{"error":{"message":"decode blew up","type":"RuntimeError"}}`,
		}, nil)
		defer srv.Close()
		p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})
		var got []voice.ASRPartial
		err := p.StreamTranscribe(context.Background(), streamReq(), func(part voice.ASRPartial) {
			got = append(got, part)
		})
		assertASRError(t, err, "asr_unavailable", true)
		if len(got) != 1 || got[0].Text != "半句" {
			t.Fatalf("partials = %+v, want 已回调的「半句」", got)
		}
		if err != nil && !strings.Contains(err.Error(), "decode blew up") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("in_band_error_as_plain_string", func(t *testing.T) {
		srv := streamNDJSONServer(t, []string{`{"error":"server overloaded"}`}, nil)
		defer srv.Close()
		p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})
		err := p.StreamTranscribe(context.Background(), streamReq(), func(voice.ASRPartial) {
			t.Error("no partial expected before error line")
		})
		assertASRError(t, err, "asr_unavailable", true)
		if err != nil && !strings.Contains(err.Error(), "server overloaded") {
			t.Fatalf("error = %v", err)
		}
	})

	t.Run("http_error_before_stream", func(t *testing.T) {
		cases := []struct {
			status    int
			body      string
			code      string
			retryable bool
		}{
			{404, `{"detail":"Model not found"}`, "asr_invalid_input", false},
			{422, `{"detail":{"msg":"bad"}}`, "asr_invalid_input", false},
			{500, `{"detail":"Failed to load model"}`, "asr_unavailable", true},
		}
		for _, tc := range cases {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_ = r.ParseMultipartForm(8 << 20)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})
			err := p.StreamTranscribe(context.Background(), streamReq(), func(voice.ASRPartial) {
				t.Errorf("no partial expected on HTTP %d", tc.status)
			})
			srv.Close()
			assertASRError(t, err, tc.code, tc.retryable)
		}
	})

	t.Run("unreachable_server", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		dead := srv.URL
		srv.Close()
		p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: dead, Model: "m"})
		err := p.StreamTranscribe(context.Background(), streamReq(), func(voice.ASRPartial) {})
		assertASRError(t, err, "asr_unavailable", true)
	})

	t.Run("invalid_inputs_never_hit_server", func(t *testing.T) {
		called := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
		}))
		defer srv.Close()
		calls := 0
		onPartial := func(voice.ASRPartial) { calls++ }

		// model 未配置
		p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL})
		assertASRError(t, p.StreamTranscribe(context.Background(), streamReq(), onPartial), "asr_invalid_input", false)

		// 空音频 → 不发请求、不回调
		p = NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})
		empty := voice.ASRRequest{Format: voice.AudioFormat{Codec: "pcm16", SampleRate: 16000, Channels: 1}}
		if err := p.StreamTranscribe(context.Background(), empty, onPartial); err != nil {
			t.Fatalf("empty audio: %v", err)
		}

		// 不支持的编码
		bad := streamReq()
		bad.Format.Codec = "webm"
		assertASRError(t, p.StreamTranscribe(context.Background(), bad, onPartial), "asr_invalid_input", false)

		// 超过时长上限
		p2 := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m", MaxAudioMs: 1000})
		long := streamReq()
		long.DurationMs = 2000
		assertASRError(t, p2.StreamTranscribe(context.Background(), long, onPartial), "asr_invalid_input", false)

		// nil 回调：不得 panic（打到另一个不可达地址，不污染上面的 called 断言）
		p3 := NewMLXAudioProvider(MLXAudioConfig{BaseURL: "http://127.0.0.1:1", Model: "m"})
		_ = p3.StreamTranscribe(context.Background(), streamReq(), nil)

		if called {
			t.Fatalf("server must not be called for rejected requests")
		}
		if calls != 0 {
			t.Fatalf("callbacks on rejected requests = %d, want 0", calls)
		}
	})

	t.Run("cancel_and_deadline_mid_stream", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = r.ParseMultipartForm(8 << 20)
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = io.WriteString(w, `{"text":"开头","is_final":false,"language":"Chinese"}`+"\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer func() { close(release); srv.Close() }()
		p := NewMLXAudioProvider(MLXAudioConfig{BaseURL: srv.URL, Model: "m"})

		ctx, cancel := context.WithCancel(context.Background())
		err := p.StreamTranscribe(ctx, streamReq(), func(part voice.ASRPartial) {
			if part.Text == "开头" {
				cancel()
			}
		})
		assertASRError(t, err, "asr_cancelled", false)

		tctx, tcancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
		defer tcancel()
		err = p.StreamTranscribe(tctx, streamReq(), func(voice.ASRPartial) {})
		assertASRError(t, err, "asr_timeout", true)
	})
}

// 能力协商：mlx_audio 同时给出能力位与可选流式接口。
func TestMLXAudioProviderAdvertisesStreaming(t *testing.T) {
	p := NewMLXAudioProvider(MLXAudioConfig{Model: "m"})
	if caps := p.Capabilities(); !caps.Streaming {
		t.Fatalf("mlx_audio caps.Streaming = false, want true")
	}
	sp, ok := voice.ASRStreaming(p)
	if !ok || sp == nil {
		t.Fatalf("ASRStreaming(mlx_audio) = %v, %v; want provider", sp, ok)
	}
	var _ voice.ASRStreamProvider = p
	if _, err := json.Marshal(map[string]any{"ok": true}); err != nil {
		t.Fatal(err)
	}
}
