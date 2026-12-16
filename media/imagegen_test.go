package media

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

const testPNGB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func testPNG(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(testPNGB64)
	if err != nil {
		t.Fatalf("decode test png: %v", err)
	}
	return b
}

// TestOpenAIImagesBackendGenerate 成功路径：请求体字段、Bearer 头、b64 解码。
func TestOpenAIImagesBackendGenerate(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + testPNGB64 + `","revised_prompt":"a gray tabby cat"}]}`))
	}))
	defer srv.Close()

	b := &OpenAIImagesBackend{BaseURL: srv.URL + "/v1", APIKey: "k-test", ModelName: "gpt-image-1", Client: srv.Client()}
	imgs, err := b.Generate(context.Background(), ImageGenerateRequest{Prompt: "a cat", Size: "1024x1024", Quality: "high", N: 2}, nil)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if gotPath != "/v1/images/generations" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer k-test" {
		t.Fatalf("auth = %q", gotAuth)
	}
	if gotBody["model"] != "gpt-image-1" || gotBody["prompt"] != "a cat" || gotBody["n"] != float64(2) ||
		gotBody["size"] != "1024x1024" || gotBody["quality"] != "high" {
		t.Fatalf("body = %+v", gotBody)
	}
	if _, has := gotBody["response_format"]; has {
		t.Fatalf("gpt-image-* must not send response_format: %+v", gotBody)
	}
	if len(imgs) != 1 || imgs[0].Mime != "image/png" || len(imgs[0].Data) == 0 || imgs[0].RevisedPrompt != "a gray tabby cat" {
		t.Fatalf("images = %+v", imgs)
	}
}

// TestOpenAIImagesBackendErrorClassification 分类：内容审核 → refused；配额 → quota；429 → quota。
func TestOpenAIImagesBackendErrorClassification(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   error
	}{
		{400, `{"error":{"code":"content_policy_violation","message":"Your request was rejected by our safety system."}}`, core.ErrMediaRefused},
		{402, `{"error":{"code":"billing_hard_limit_reached","message":"billing"}}`, core.ErrMediaQuota},
		{429, `{"error":{"code":"rate_limit_exceeded"}}`, core.ErrMediaQuota},
		{504, `gateway timeout`, core.ErrMediaTimeout},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		b := &OpenAIImagesBackend{BaseURL: srv.URL, ModelName: "gpt-image-1", Client: srv.Client()}
		_, err := b.Generate(context.Background(), ImageGenerateRequest{Prompt: "x"}, nil)
		if err == nil || !errors.Is(err, tc.want) {
			t.Fatalf("status %d: err = %v, want %v", tc.status, err, tc.want)
		}
		var be *ImageBackendError
		if !errors.As(err, &be) {
			t.Fatalf("status %d: err should be *ImageBackendError: %v", tc.status, err)
		}
		srv.Close()
	}
}

// TestComfyUIBackendGenerate ComfyUI 全流程：object_info → prompt → history（先空后到）→ view。
func TestComfyUIBackendGenerate(t *testing.T) {
	pngBytes := testPNG(t)
	var historyCalls atomic.Int32
	var gotWorkflow map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/object_info/CheckpointLoaderSimple":
			_, _ = w.Write([]byte(`{"CheckpointLoaderSimple":{"input":{"required":{"ckpt_name":[["sd.safetensors"],{}]}}}}`))
		case r.URL.Path == "/prompt":
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Prompt map[string]any `json:"prompt"`
			}
			_ = json.Unmarshal(raw, &body)
			gotWorkflow = body.Prompt
			_, _ = w.Write([]byte(`{"prompt_id":"p1","number":1,"node_errors":{}}`))
		case r.URL.Path == "/history/p1":
			if historyCalls.Add(1) == 1 {
				_, _ = w.Write([]byte(`{}`))
				return
			}
			_, _ = w.Write([]byte(`{"p1":{"outputs":{"9":{"images":[{"filename":"a.png","subfolder":"","type":"output"}]}},"status":{"status_str":"success","completed":true}}}`))
		case r.URL.Path == "/view":
			if r.URL.Query().Get("filename") != "a.png" {
				t.Errorf("bad /view query: %s", r.URL.RawQuery)
			}
			_, _ = w.Write(pngBytes)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	b := &ComfyUIBackend{BaseURL: srv.URL, Steps: 12, Seed: 42, PollInterval: 5 * time.Millisecond, Client: srv.Client()}
	var stages []string
	imgs, err := b.Generate(context.Background(), ImageGenerateRequest{Prompt: "a cat", Size: "512x512", N: 1}, func(p ImageGenProgress) {
		stages = append(stages, p.Stage)
	})
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(imgs) != 1 || imgs[0].Mime != "image/png" || len(imgs[0].Data) == 0 {
		t.Fatalf("images = %+v", imgs)
	}
	if len(stages) < 3 || stages[0] != "submitted" || stages[1] != "sampling" || stages[len(stages)-1] != "saving" {
		t.Fatalf("stages = %v", stages)
	}
	if historyCalls.Load() < 2 {
		t.Fatalf("expected polling (>=2 history calls), got %d", historyCalls.Load())
	}
	// 工作流：checkpoint 自动取自 object_info；尺寸/步数/seed 落到节点上。
	if ckpt := workflowCheckpoint(gotWorkflow); ckpt != "sd.safetensors" {
		t.Fatalf("checkpoint = %q, workflow = %+v", ckpt, gotWorkflow)
	}
	if got := workflowInput(gotWorkflow, "5", "width"); got != float64(512) {
		t.Fatalf("width = %v", got)
	}
	if got := workflowInput(gotWorkflow, "3", "steps"); got != float64(12) {
		t.Fatalf("steps = %v", got)
	}
}

// TestComfyUIExecutionError ComfyUI 执行失败：错误里要有可读原因（不空话）。
func TestComfyUIExecutionError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prompt":
			_, _ = w.Write([]byte(`{"prompt_id":"p1"}`))
		case "/history/p1":
			_, _ = w.Write([]byte(`{"p1":{"outputs":{},"status":{"status_str":"error","completed":true,"messages":[["execution_error",{"exception_message":"CUDA out of memory"}]]}}}`))
		}
	}))
	defer srv.Close()
	b := &ComfyUIBackend{BaseURL: srv.URL, Checkpoint: "sd.safetensors", PollInterval: 5 * time.Millisecond, Client: srv.Client()}
	_, err := b.Generate(context.Background(), ImageGenerateRequest{Prompt: "x"}, nil)
	if err == nil || !strings.Contains(err.Error(), "CUDA out of memory") {
		t.Fatalf("err = %v", err)
	}
	if !errors.Is(err, core.ErrMediaQuota) {
		t.Fatalf("OOM should classify as quota/oom sentinel: %v", err)
	}
}

func workflowCheckpoint(wf map[string]any) string {
	node, _ := wf["4"].(map[string]any)
	inputs, _ := node["inputs"].(map[string]any)
	s, _ := inputs["ckpt_name"].(string)
	return s
}

func workflowInput(wf map[string]any, node, key string) any {
	n, _ := wf[node].(map[string]any)
	in, _ := n["inputs"].(map[string]any)
	return in[key]
}
