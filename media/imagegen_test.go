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

// TestOpenAIImagesBackendMaxReferences 容量声明：gpt-image 多图、dall-e-2 单图、
// dall-e-3 没有 edits 端点、未知模型不猜（0）。
func TestOpenAIImagesBackendMaxReferences(t *testing.T) {
	cases := []struct {
		model string
		want  int
	}{
		{"", 16}, // 空 = 默认 gpt-image-1
		{"gpt-image-1", 16},
		{"gpt-image-2", 16},
		{"dall-e-2", 1},
		{"dall-e-3", 0},
		{"some-custom-model", 0},
	}
	for _, tc := range cases {
		b := &OpenAIImagesBackend{ModelName: tc.model}
		if got := MaxReferences(b); got != tc.want {
			t.Errorf("model %q: MaxReferences = %d, want %d", tc.model, got, tc.want)
		}
	}
	if MaxReferences(nil) != 0 {
		t.Errorf("nil backend capacity should be 0")
	}
}

// TestOpenAIImagesBackendEdits 图生图：POST /images/edits multipart 字段与参考图文件。
func TestOpenAIImagesBackendEdits(t *testing.T) {
	refBytes := testPNG(t)
	var gotPath, gotAuth, gotCT string
	var gotModel, gotPrompt, gotN, gotSize, gotQuality, gotResponseFormat string
	var gotFileField, gotFileMime, gotFileFilename string
	var gotFileBytes []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotCT = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			w.WriteHeader(400)
			return
		}
		gotModel = r.FormValue("model")
		gotPrompt = r.FormValue("prompt")
		gotN = r.FormValue("n")
		gotSize = r.FormValue("size")
		gotQuality = r.FormValue("quality")
		gotResponseFormat = r.FormValue("response_format")
		for field, files := range r.MultipartForm.File {
			if len(files) == 0 {
				continue
			}
			gotFileField = field
			gotFileFilename = files[0].Filename
			gotFileMime = files[0].Header.Get("Content-Type")
			f, err := files[0].Open()
			if err != nil {
				t.Errorf("open uploaded file: %v", err)
				continue
			}
			gotFileBytes, _ = io.ReadAll(f)
			f.Close()
		}
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + testPNGB64 + `","revised_prompt":"make the scarf orange"}]}`))
	}))
	defer srv.Close()

	// dall-e-2：单张参考图、带 response_format=b64_json。
	b := &OpenAIImagesBackend{BaseURL: srv.URL + "/v1", APIKey: "k-test", ModelName: "dall-e-2", Client: srv.Client()}
	imgs, err := b.Generate(context.Background(), ImageGenerateRequest{
		Prompt: "make the scarf orange", Size: "512x512", Quality: "auto", N: 1,
		References: []ReferenceImage{{Data: refBytes, Mime: "image/png"}},
	}, nil)
	if err != nil {
		t.Fatalf("Generate edits: %v", err)
	}
	if gotPath != "/v1/images/edits" {
		t.Fatalf("path = %q", gotPath)
	}
	if gotAuth != "Bearer k-test" || !strings.HasPrefix(gotCT, "multipart/form-data;") {
		t.Fatalf("auth=%q content-type=%q", gotAuth, gotCT)
	}
	if gotModel != "dall-e-2" || gotPrompt != "make the scarf orange" || gotN != "1" || gotSize != "512x512" || gotQuality != "auto" {
		t.Fatalf("form fields: model=%q prompt=%q n=%q size=%q quality=%q", gotModel, gotPrompt, gotN, gotSize, gotQuality)
	}
	if gotResponseFormat != "b64_json" {
		t.Fatalf("dall-e edits should request b64_json, got %q", gotResponseFormat)
	}
	if gotFileField != "image" || gotFileMime != "image/png" || !strings.HasSuffix(gotFileFilename, ".png") {
		t.Fatalf("file part: field=%q mime=%q filename=%q", gotFileField, gotFileMime, gotFileFilename)
	}
	if string(gotFileBytes) != string(refBytes) {
		t.Fatalf("uploaded reference bytes differ (got %d, want %d)", len(gotFileBytes), len(refBytes))
	}
	if len(imgs) != 1 || imgs[0].RevisedPrompt != "make the scarf orange" || imgs[0].Mime != "image/png" {
		t.Fatalf("images = %+v", imgs)
	}
}

// TestOpenAIImagesBackendEditsMultiple gpt-image 多图：字段名是 image[]（OpenAI 数组约定），
// 且 gpt-image-* 不发 response_format。
func TestOpenAIImagesBackendEditsMultiple(t *testing.T) {
	refBytes := testPNG(t)
	var fileFields []string
	var responseFormat string
	var nFields int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/images/edits" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			t.Errorf("ParseMultipartForm: %v", err)
			w.WriteHeader(400)
			return
		}
		for field, files := range r.MultipartForm.File {
			for range files {
				fileFields = append(fileFields, field)
				nFields++
			}
		}
		responseFormat = r.FormValue("response_format")
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + testPNGB64 + `"}]}`))
	}))
	defer srv.Close()
	b := &OpenAIImagesBackend{BaseURL: srv.URL, ModelName: "gpt-image-1", Client: srv.Client()}
	_, err := b.Generate(context.Background(), ImageGenerateRequest{
		Prompt: "combine", References: []ReferenceImage{{Data: refBytes}, {Data: refBytes}},
	}, nil)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if nFields != 2 {
		t.Fatalf("expected 2 uploaded files, got %d (%v)", nFields, fileFields)
	}
	for _, f := range fileFields {
		if f != "image[]" {
			t.Fatalf("multi-reference field = %q, want image[]", f)
		}
	}
	if responseFormat != "" {
		t.Fatalf("gpt-image-* must not send response_format, got %q", responseFormat)
	}
}

// TestOpenAIImagesBackendEditsCapacity dall-e-3 无 edits 端点：请求前就拒绝（media_unsupported），
// 不发 HTTP；超过容量的参考图张数同样在请求前拒绝。
func TestOpenAIImagesBackendEditsCapacity(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"data":[{"b64_json":"` + testPNGB64 + `"}]}`))
	}))
	defer srv.Close()
	refPNG := testPNG(t)

	b3 := &OpenAIImagesBackend{BaseURL: srv.URL, ModelName: "dall-e-3", Client: srv.Client()}
	_, err := b3.Generate(context.Background(), ImageGenerateRequest{Prompt: "x", References: []ReferenceImage{{Data: refPNG}}}, nil)
	if err == nil || !errors.Is(err, core.ErrMediaUnsupportedMod) {
		t.Fatalf("dall-e-3 edits err = %v, want unsupported", err)
	}
	// 拒绝在发请求之前发生：没有打到上游。
	if hits.Load() != 0 {
		t.Fatalf("unsupported edits must not call upstream, hits=%d", hits.Load())
	}

	// 非图片参考图：拒绝（不把文本当 png 传上去）。
	b1 := &OpenAIImagesBackend{BaseURL: srv.URL, ModelName: "gpt-image-1", Client: srv.Client()}
	_, err = b1.Generate(context.Background(), ImageGenerateRequest{Prompt: "x", References: []ReferenceImage{{Data: []byte("not an image")}}}, nil)
	if err == nil || !errors.Is(err, core.ErrUnsupportedMime) {
		t.Fatalf("non-image reference err = %v, want unsupported mime", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("invalid reference must not call upstream, hits=%d", hits.Load())
	}
}

// TestComfyUIBackendImg2Img 图生图：上传参考图 → LoadImage/ImageScale/VAEEncode/KSampler(denoise)。
func TestComfyUIBackendImg2Img(t *testing.T) {
	pngBytes := testPNG(t)
	var gotUploadName, gotUploadField, gotUploadMime string
	var gotUploadBytes []byte
	var gotWorkflow map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload/image":
			if err := r.ParseMultipartForm(16 << 20); err != nil {
				t.Errorf("upload ParseMultipartForm: %v", err)
				w.WriteHeader(400)
				return
			}
			for field, files := range r.MultipartForm.File {
				if len(files) == 0 {
					continue
				}
				gotUploadField = field
				gotUploadName = files[0].Filename
				gotUploadMime = files[0].Header.Get("Content-Type")
				f, _ := files[0].Open()
				gotUploadBytes, _ = io.ReadAll(f)
				f.Close()
			}
			_, _ = w.Write([]byte(`{"name":"` + gotUploadName + `","subfolder":"","type":"input"}`))
		case "/prompt":
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Prompt map[string]any `json:"prompt"`
			}
			_ = json.Unmarshal(raw, &body)
			gotWorkflow = body.Prompt
			_, _ = w.Write([]byte(`{"prompt_id":"p2"}`))
		case "/history/p2":
			_, _ = w.Write([]byte(`{"p2":{"outputs":{"9":{"images":[{"filename":"b.png","subfolder":"","type":"output"}]}},"status":{"status_str":"success","completed":true}}}`))
		case "/view":
			_, _ = w.Write(pngBytes)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	b := &ComfyUIBackend{BaseURL: srv.URL, Checkpoint: "sd.safetensors", Steps: 10, Seed: 7, PollInterval: 5 * time.Millisecond, Client: srv.Client()}
	imgs, err := b.Generate(context.Background(), ImageGenerateRequest{
		Prompt: "make it blue", Size: "512x768", N: 2,
		References: []ReferenceImage{{Data: pngBytes, Mime: "image/png"}},
	}, nil)
	if err != nil {
		t.Fatalf("Generate img2img: %v", err)
	}
	if len(imgs) != 1 || imgs[0].Mime != "image/png" {
		t.Fatalf("images = %+v", imgs)
	}
	if gotUploadField != "image" || gotUploadMime != "image/png" || !strings.HasPrefix(gotUploadName, "hai-ref-") || !strings.HasSuffix(gotUploadName, ".png") {
		t.Fatalf("upload: field=%q mime=%q name=%q", gotUploadField, gotUploadMime, gotUploadName)
	}
	if string(gotUploadBytes) != string(pngBytes) {
		t.Fatalf("uploaded bytes differ")
	}
	// 节点图：LoadImage 用上传返回的名字；ImageScale 对齐请求尺寸；VAEEncode 从参考图编码。
	if cls := workflowNode(gotWorkflow, "10")["class_type"]; cls != "LoadImage" {
		t.Fatalf("node 10 class_type = %v", cls)
	}
	if img := workflowInput(gotWorkflow, "10", "image"); img != gotUploadName {
		t.Fatalf("LoadImage.image = %v, want %q", img, gotUploadName)
	}
	if cls := workflowNode(gotWorkflow, "12")["class_type"]; cls != "VAEEncode" {
		t.Fatalf("node 12 class_type = %v", cls)
	}
	if w := workflowInput(gotWorkflow, "11", "width"); w != float64(512) {
		t.Fatalf("ImageScale.width = %v", w)
	}
	if h := workflowInput(gotWorkflow, "11", "height"); h != float64(768) {
		t.Fatalf("ImageScale.height = %v", h)
	}
	// n=2 → RepeatLatentBatch，KSampler 吃它的输出。
	if cls := workflowNode(gotWorkflow, "13")["class_type"]; cls != "RepeatLatentBatch" {
		t.Fatalf("node 13 class_type = %v (batch > 1 should repeat latents)", cls)
	}
	latent, _ := workflowInput(gotWorkflow, "3", "latent_image").([]any)
	if len(latent) != 2 || latent[0] != "13" {
		t.Fatalf("KSampler.latent_image = %v, want [13 0]", latent)
	}
	denoise, _ := workflowInput(gotWorkflow, "3", "denoise").(float64)
	if denoise <= 0 || denoise >= 1 {
		t.Fatalf("img2img KSampler.denoise = %v, want in (0,1)", denoise)
	}
	if got := b.MaxReferences(); got != 1 {
		t.Fatalf("MaxReferences = %d, want 1", got)
	}
}

// TestComfyUIBackendImg2ImgCapacity ComfyUI 适配器只支持单图：直接传 2 张要显式报错，
// 不悄悄只用第一张。
func TestComfyUIBackendImg2ImgCapacity(t *testing.T) {
	b := &ComfyUIBackend{BaseURL: "http://127.0.0.1:1", Checkpoint: "sd.safetensors"}
	_, err := b.Generate(context.Background(), ImageGenerateRequest{
		Prompt: "x", References: []ReferenceImage{{Data: testPNG(t)}, {Data: testPNG(t)}},
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "at most 1 reference") {
		t.Fatalf("err = %v, want explicit capacity error", err)
	}
}

func workflowNode(wf map[string]any, id string) map[string]any {
	n, _ := wf[id].(map[string]any)
	return n
}

// TestComfyUIBackendImg2ImgDefaultSize 未指定尺寸：沿用参考图比例（缩进 SD 范围、8 的倍数）。
func TestComfyUIBackendImg2ImgDefaultSize(t *testing.T) {
	pngBytes := testPNG(t) // 1x1 夹具 → 夹到下限/8 的倍数 = 64x64
	var gotWorkflow map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/upload/image":
			_ = r.ParseMultipartForm(16 << 20)
			_, _ = w.Write([]byte(`{"name":"hai-ref.png","subfolder":"","type":"input"}`))
		case "/prompt":
			raw, _ := io.ReadAll(r.Body)
			var body struct {
				Prompt map[string]any `json:"prompt"`
			}
			_ = json.Unmarshal(raw, &body)
			gotWorkflow = body.Prompt
			_, _ = w.Write([]byte(`{"prompt_id":"p3"}`))
		case "/history/p3":
			_, _ = w.Write([]byte(`{"p3":{"outputs":{"9":{"images":[{"filename":"c.png","subfolder":"","type":"output"}]}},"status":{"status_str":"success","completed":true}}}`))
		case "/view":
			_, _ = w.Write(pngBytes)
		}
	}))
	defer srv.Close()
	b := &ComfyUIBackend{BaseURL: srv.URL, Checkpoint: "sd.safetensors", PollInterval: 5 * time.Millisecond, Client: srv.Client()}
	if _, err := b.Generate(context.Background(), ImageGenerateRequest{
		Prompt: "x", References: []ReferenceImage{{Data: pngBytes, Mime: "image/png"}},
	}, nil); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if w := workflowInput(gotWorkflow, "11", "width"); w != float64(64) {
		t.Fatalf("default width = %v, want 64", w)
	}
	if h := workflowInput(gotWorkflow, "11", "height"); h != float64(64) {
		t.Fatalf("default height = %v, want 64", h)
	}
}
