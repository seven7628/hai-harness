package builtin

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/media"
	"github.com/seven7628/hai-harness/tools"
)

// tinyPNGB64 1x1 PNG（无需依赖图片文件）。
const tinyPNGB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

type stubImageBackend struct {
	name     string
	model    string
	images   []media.GeneratedImage
	err      error
	progress []media.ImageGenProgress
	lastReq  media.ImageGenerateRequest
}

func (b *stubImageBackend) Name() string  { return b.name }
func (b *stubImageBackend) Model() string { return b.model }
func (b *stubImageBackend) Generate(_ context.Context, req media.ImageGenerateRequest, onProgress func(media.ImageGenProgress)) ([]media.GeneratedImage, error) {
	b.lastReq = req
	if onProgress != nil {
		onProgress(media.ImageGenProgress{Stage: "submitted"})
		onProgress(media.ImageGenProgress{Stage: "sampling", Value: 3, Max: 20})
	}
	if b.err != nil {
		return nil, b.err
	}
	return b.images, nil
}

// stubMediaStore 记录 Put 的入参并返回真实 MediaRef。
type stubMediaStore struct {
	puts   int
	origin *core.MediaOrigin
	mime   string
	alt    string
}

func (s *stubMediaStore) Put(_ context.Context, data []byte, mime, alt string, origin *core.MediaOrigin) (core.MediaRef, error) {
	s.puts++
	s.origin, s.mime, s.alt = origin, mime, alt
	ref, err := core.NewMediaRef("ab12cd34ef5678901234567890abcdef0123456789abcdef0123456789abcdef", mime, int64(len(data)), alt)
	if err != nil {
		return core.MediaRef{}, err
	}
	ref.Width, ref.Height = 64, 64
	return ref, nil
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(tinyPNGB64)
	if err != nil {
		t.Fatalf("decode tiny png: %v", err)
	}
	return b
}

func runImageGen(t *testing.T, tool *ImageGenTool, args string) (core.ToolResult, *events.ToolResponse, []events.Event) {
	t.Helper()
	eng := tools.NewToolEngine()
	eng.RegisterTool(context.Background(), tool)
	var list []events.Event
	handler := func(_ context.Context, e events.Event) { list = append(list, e) }
	ctx := events.WithToolContext(context.Background(), "run-test", 0, handler, nil, nil)
	res, err := eng.Sequence(ctx, []core.ToolCall{{Id: "c1", Name: "image_gen", Arguments: args}}, handler)
	if err != nil {
		t.Fatalf("Sequence: %v", err)
	}
	var tr *events.ToolResponse
	for _, ev := range list {
		if x, ok := ev.(*events.ToolResponse); ok {
			tr = x
		}
	}
	if len(res) != 1 || tr == nil {
		t.Fatalf("missing result/event: %+v %+v", res, list)
	}
	return res[0], tr, list
}

// TestImageGenToolSuccess 成功路径：媒体块带 Ref + Wire inline + Placeholder，
// 文本里只有 med_id、没有路径；MediaOrigin 记录来源/模型/参数。
func TestImageGenToolSuccess(t *testing.T) {
	store := &stubMediaStore{}
	backend := &stubImageBackend{
		name: "openai", model: "gpt-image-1",
		images: []media.GeneratedImage{{Data: tinyPNG(t), Mime: "image/png", RevisedPrompt: "a gray tabby cat hugging an otter"}},
	}
	tool := NewImageGenTool(store, backend)
	res, tr, list := runImageGen(t, tool, `{"prompt":"a cat","size":"1024x1024","quality":"high","n":1}`)
	if res.IsError {
		t.Fatalf("unexpected error result: %s", res.Result)
	}
	if store.puts != 1 {
		t.Fatalf("store puts = %d, want 1", store.puts)
	}
	if store.origin == nil || store.origin.Source != "generated" || store.origin.Tool != "image_gen" ||
		store.origin.Model != "gpt-image-1" || store.origin.Prompt != "a cat" || store.origin.Provider != "openai" {
		t.Fatalf("bad origin: %+v", store.origin)
	}
	if store.origin.Params["quality"] != "high" {
		t.Fatalf("params lost: %+v", store.origin.Params)
	}
	var mediaBlocks []core.Content
	for _, b := range res.Blocks {
		if core.IsMediaType(b.Type) && b.Ref != nil {
			mediaBlocks = append(mediaBlocks, b)
		}
	}
	if len(mediaBlocks) != 1 {
		t.Fatalf("media blocks = %d, want 1: %+v", len(mediaBlocks), res.Blocks)
	}
	blk := mediaBlocks[0]
	if blk.Wire != core.WireInline {
		t.Fatalf("tool-generated image should be Wire=inline, got %q", blk.Wire)
	}
	if blk.Placeholder == "" || !strings.Contains(blk.Placeholder, "med_ab12cd34ef567890") {
		t.Fatalf("placeholder missing id: %q", blk.Placeholder)
	}
	if len(tr.Media) != 1 {
		t.Fatalf("ToolResponse.Media = %d, want 1", len(tr.Media))
	}
	if !strings.Contains(res.Result, "med_ab12cd34ef567890") {
		t.Fatalf("result text missing media id: %q", res.Result)
	}
	if strings.Contains(res.Result, "/") && strings.Contains(res.Result, "Users") {
		t.Fatalf("result text must not contain paths: %q", res.Result)
	}
	// 进度：ToolOutput 尾部帧里能看到具体阶段的计数（不是百分比）。
	var sawProgress bool
	for _, ev := range list {
		if to, ok := ev.(*events.ToolOutput); ok && strings.Contains(to.Tail, "3/20") {
			sawProgress = true
		}
	}
	if !sawProgress {
		t.Fatalf("expected ToolOutput progress frame with real counts; got %d events", len(list))
	}
	if backend.lastReq.N != 1 || backend.lastReq.Size != "1024x1024" {
		t.Fatalf("request not forwarded: %+v", backend.lastReq)
	}
}

// TestImageGenToolFailureCodes 失败面：分类码进 ToolError（模型可据此改参数重试）。
func TestImageGenToolFailureCodes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"refused", &media.ImageBackendError{Backend: "openai", Status: 400, Sentry: core.ErrMediaRefused}, "media_refused"},
		{"quota", &media.ImageBackendError{Backend: "openai", Status: 429, Sentry: core.ErrMediaQuota}, "media_quota"},
		{"timeout", &media.ImageBackendError{Backend: "openai", Sentry: core.ErrMediaTimeout}, "media_timeout"},
		{"too_large", &media.ImageBackendError{Backend: "openai", Sentry: core.ErrMediaTooLarge}, "media_too_large"},
		{"unsupported", &media.ImageBackendError{Backend: "openai", Sentry: core.ErrUnsupportedMime}, "media_unsupported"},
		{"unclassified", errors.New("boom"), "media_generation_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			backend := &stubImageBackend{name: "openai", model: "gpt-image-1", err: tc.err}
			res, tr, _ := runImageGen(t, NewImageGenTool(&stubMediaStore{}, backend), `{"prompt":"a cat"}`)
			if !res.IsError {
				t.Fatalf("want IsError, got %+v", res)
			}
			if res.ToolError == nil || res.ToolError.Code != tc.code {
				t.Fatalf("ToolError = %+v, want code %s (result: %s)", res.ToolError, tc.code, res.Result)
			}
			if tr.ErrorCode != tc.code {
				t.Fatalf("event ErrorCode = %q, want %q", tr.ErrorCode, tc.code)
			}
		})
	}
}

// TestImageGenToolNoBackend 后端未装配：如实报 media_unsupported，不静默空成功。
func TestImageGenToolNoBackend(t *testing.T) {
	res, _, _ := runImageGen(t, NewImageGenTool(nil, nil), `{"prompt":"a cat"}`)
	if !res.IsError || res.ToolError == nil || res.ToolError.Code != "media_unsupported" {
		t.Fatalf("want media_unsupported, got %+v / %+v", res, res.ToolError)
	}
}

// TestImageGenToolValidParams 参数校验：空 prompt、越界 n 走 invalid_arguments。
func TestImageGenToolValidParams(t *testing.T) {
	tool := NewImageGenTool(&stubMediaStore{}, &stubImageBackend{name: "openai"})
	eng := tools.NewToolEngine()
	eng.RegisterTool(context.Background(), tool)
	cases := []struct{ args, code string }{
		{`{"prompt":""}`, "missing_required_argument"},
		{`{"prompt":"x","n":9}`, "invalid_arguments"},
		{`{"prompt":"x","size":"huge"}`, "invalid_arguments"},
		{`{"prompt":"x","quality":"ultra"}`, "invalid_arguments"},
	}
	for _, tc := range cases {
		res, err := eng.Sequence(context.Background(), []core.ToolCall{{Id: "c", Name: "image_gen", Arguments: tc.args}}, func(context.Context, events.Event) {})
		if err != nil {
			t.Fatal(err)
		}
		if !res[0].IsError || res[0].ToolError == nil || res[0].ToolError.Code != tc.code {
			t.Fatalf("args %s: want %s, got %+v / %+v", tc.args, tc.code, res[0], res[0].ToolError)
		}
	}
}
