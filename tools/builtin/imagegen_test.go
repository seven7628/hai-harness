package builtin

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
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
	maxRefs  int // 0 = 不支持参考图（ReferenceCapacity 未声明时的同值）
	images   []media.GeneratedImage
	err      error
	progress []media.ImageGenProgress
	lastReq  media.ImageGenerateRequest
}

func (b *stubImageBackend) Name() string       { return b.name }
func (b *stubImageBackend) Model() string      { return b.model }
func (b *stubImageBackend) MaxReferences() int { return b.maxRefs }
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

func (s *stubMediaStore) LookupID(string) (media.Record, bool) { return media.Record{}, false }
func (s *stubMediaStore) Read(string) ([]byte, error)          { return nil, core.ErrMediaMissing }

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

// newRealMediaStore 打开临时目录的真实媒体库（引用解析/落盘走真实现）。
func newRealMediaStore(t *testing.T) *media.Store {
	t.Helper()
	st, err := media.Open(t.TempDir())
	if err != nil {
		t.Fatalf("media.Open: %v", err)
	}
	return st
}

// TestImageGenToolReferenceByMediaID 图生图：reference 传 med_<id>（上一轮产出/用户上传
// 占位符给出的 id）→ 字节读回传给后端；Origin 标 derived + reference sha。
func TestImageGenToolReferenceByMediaID(t *testing.T) {
	st := newRealMediaStore(t)
	ref, err := st.Put(context.Background(), tinyPNG(t), "image/png", "uploaded cat", &core.MediaOrigin{Source: "uploaded"})
	if err != nil {
		t.Fatalf("Put reference: %v", err)
	}
	backend := &stubImageBackend{
		name: "openai", model: "gpt-image-1", maxRefs: 16,
		images: []media.GeneratedImage{{Data: tinyPNG(t), Mime: "image/png", RevisedPrompt: "a blue cat"}},
	}
	tool := NewImageGenTool(st, backend)
	res, _, _ := runImageGen(t, tool, `{"prompt":"make it blue","reference":["`+ref.ID+`"]}`)
	if res.IsError {
		t.Fatalf("unexpected error result: %s", res.Result)
	}
	if len(backend.lastReq.References) != 1 {
		t.Fatalf("backend references = %d, want 1", len(backend.lastReq.References))
	}
	if string(backend.lastReq.References[0].Data) != string(tinyPNG(t)) {
		t.Fatalf("reference bytes were not forwarded")
	}
	if backend.lastReq.References[0].Mime != "image/png" {
		t.Fatalf("reference mime = %q", backend.lastReq.References[0].Mime)
	}
	if !strings.Contains(res.Result, "Edited 1 image(s)") || !strings.Contains(res.Result, ref.ID) {
		t.Fatalf("result text should mention edit + reference id: %q", res.Result)
	}
	// 产出落到库里：读回顾记录检查 Origin（输入/输出夹具同字节 → 同一 sha，
	// 以最后一条记录为准；origin 由本次 Put 写入）。
	recs, err := st.Records()
	if err != nil {
		t.Fatalf("Records: %v", err)
	}
	var outRec *media.Record
	for i := range recs {
		if recs[i].Origin != nil && recs[i].Origin.Source == "derived" {
			outRec = &recs[i]
		}
	}
	if outRec == nil {
		t.Fatalf("no derived origin recorded: %+v", recs)
	}
	if outRec.Origin.Source != "derived" || outRec.Origin.Reference != ref.SHA256 {
		t.Fatalf("origin = %+v, want derived with reference %s", outRec.Origin, ref.SHA256)
	}
	if outRec.Origin.Params["reference"] != ref.ID {
		t.Fatalf("origin params reference = %q, want %q", outRec.Origin.Params["reference"], ref.ID)
	}
}

// TestImageGenToolReferenceByWorkspacePath 图生图：reference 传工作区内的图片路径；
// 逃逸（.. / 绝对路径出界 / 软链出界）一律拒绝（invalid_arguments）。
func TestImageGenToolReferenceByWorkspacePath(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	png := tinyPNG(t)
	if err := os.WriteFile(filepath.Join(ws, "assets", "cat.png"), png, 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, png, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(ws, "assets", "link.png")); err != nil {
		t.Fatal(err)
	}

	st := newRealMediaStore(t)
	backend := &stubImageBackend{name: "openai", model: "gpt-image-1", maxRefs: 16,
		images: []media.GeneratedImage{{Data: png, Mime: "image/png"}}}
	tool := NewImageGenTool(st, backend).WithWorkspaceRoot(ws)

	res, _, _ := runImageGen(t, tool, `{"prompt":"restyle","reference":["assets/cat.png"]}`)
	if res.IsError {
		t.Fatalf("workspace reference failed: %s", res.Result)
	}
	if len(backend.lastReq.References) != 1 || string(backend.lastReq.References[0].Data) != string(png) {
		t.Fatalf("workspace reference bytes not forwarded: %+v", backend.lastReq.References)
	}
	// Origin.Reference 是文件内容的 sha（与 med 引用同一口径）。
	recs, _ := st.Records()
	var sawRef bool
	for _, r := range recs {
		if r.Origin != nil && r.Origin.Source == "derived" {
			if r.Origin.Reference != sha256Hex(png) {
				t.Fatalf("origin.Reference = %q, want sha of file bytes", r.Origin.Reference)
			}
			sawRef = true
		}
	}
	if !sawRef {
		t.Fatalf("derived origin not recorded")
	}

	for _, bad := range []string{"../secret.png", outside, "assets/link.png", "assets/missing.png"} {
		res, _, _ := runImageGen(t, tool, `{"prompt":"restyle","reference":["`+bad+`"]}`)
		if !res.IsError || res.ToolError == nil || res.ToolError.Code != "invalid_arguments" {
			t.Fatalf("reference %q: want invalid_arguments, got %+v / %+v", bad, res, res.ToolError)
		}
	}
}

// TestImageGenToolReferenceParamsNormalized Origin.Params 只记对外标识：传工作区内的
// 绝对路径时折算成相对路径 —— 本机绝对路径不进事件/会话（跨机器可读）。
func TestImageGenToolReferenceParamsNormalized(t *testing.T) {
	ws := t.TempDir()
	if err := os.MkdirAll(filepath.Join(ws, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	abs := filepath.Join(ws, "assets", "cat.png")
	png := tinyPNG(t)
	if err := os.WriteFile(abs, png, 0o644); err != nil {
		t.Fatal(err)
	}
	st := newRealMediaStore(t)
	backend := &stubImageBackend{name: "openai", model: "gpt-image-1", maxRefs: 16,
		images: []media.GeneratedImage{{Data: png, Mime: "image/png"}}}
	tool := NewImageGenTool(st, backend).WithWorkspaceRoot(ws)
	res, _, _ := runImageGen(t, tool, `{"prompt":"restyle","reference":["`+abs+`"]}`)
	if res.IsError {
		t.Fatalf("absolute in-workspace reference failed: %s", res.Result)
	}
	recs, err := st.Records()
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, r := range recs {
		if r.Origin != nil && r.Origin.Source == "derived" {
			got = r.Origin.Params["reference"]
		}
	}
	if got != "assets/cat.png" {
		t.Fatalf("origin params reference = %q, want workspace-relative assets/cat.png", got)
	}
	// 只有工作区内的相对形态进 Origin（全量记录里不得出现本机绝对路径）。
	for _, r := range recs {
		if r.Origin != nil && strings.Contains(r.Origin.Params["reference"], ws) {
			t.Fatalf("absolute workspace path leaked into origin params: %q", r.Origin.Params["reference"])
		}
	}
}

// TestImageGenToolReferenceCapacity 容量闸：后端不支持编辑 → media_unsupported；
// 超过后端容量 → invalid_arguments；未知 med id → invalid_arguments；文件丢了 → media_missing。
func TestImageGenToolReferenceCapacity(t *testing.T) {
	st := newRealMediaStore(t)
	png := tinyPNG(t)
	ref, err := st.Put(context.Background(), png, "image/png", "cat", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 后端容量 0（如 dall-e-3 / 未声明容量的实现）→ media_unsupported，参数层就拦住。
	noEdit := &stubImageBackend{name: "openai", model: "dall-e-3", maxRefs: 0,
		images: []media.GeneratedImage{{Data: png, Mime: "image/png"}}}
	res, _, _ := runImageGen(t, NewImageGenTool(st, noEdit), `{"prompt":"x","reference":["`+ref.ID+`"]}`)
	if !res.IsError || res.ToolError == nil || res.ToolError.Code != "media_unsupported" {
		t.Fatalf("no-edit backend: want media_unsupported, got %+v / %+v", res, res.ToolError)
	}
	if len(noEdit.lastReq.References) != 0 {
		t.Fatalf("unsupported backend must not be called")
	}

	// 容量 1 但传 2 张 → invalid_arguments（不悄悄只用第一张）。
	oneRef := &stubImageBackend{name: "comfyui", model: "sd", maxRefs: 1,
		images: []media.GeneratedImage{{Data: png, Mime: "image/png"}}}
	res, _, _ = runImageGen(t, NewImageGenTool(st, oneRef), `{"prompt":"x","reference":["`+ref.ID+`","`+ref.ID+`"]}`)
	if !res.IsError || res.ToolError == nil || res.ToolError.Code != "invalid_arguments" {
		t.Fatalf("over capacity: want invalid_arguments, got %+v / %+v", res, res.ToolError)
	}

	// 未知 med id → invalid_arguments（模型可改正）。
	capable := &stubImageBackend{name: "openai", model: "gpt-image-1", maxRefs: 16,
		images: []media.GeneratedImage{{Data: png, Mime: "image/png"}}}
	res, _, _ = runImageGen(t, NewImageGenTool(st, capable), `{"prompt":"x","reference":["med_0000000000000000"]}`)
	if !res.IsError || res.ToolError == nil || res.ToolError.Code != "invalid_arguments" {
		t.Fatalf("unknown id: want invalid_arguments, got %+v / %+v", res, res.ToolError)
	}

	// 文件从库里消失 → media_missing（不静默当文生图）。
	if err := os.Remove(filepath.Join(st.Root(), ref.SHA256[:2], ref.SHA256+".png")); err != nil {
		t.Fatalf("remove asset: %v", err)
	}
	res, _, _ = runImageGen(t, NewImageGenTool(st, capable), `{"prompt":"x","reference":["`+ref.ID+`"]}`)
	if !res.IsError || res.ToolError == nil || res.ToolError.Code != "media_missing" {
		t.Fatalf("missing bytes: want media_missing, got %+v / %+v", res, res.ToolError)
	}
}

// TestImageGenToolReferenceSchema schema 带 reference 参数（模型看得到它才能用图生图）。
func TestImageGenToolReferenceSchema(t *testing.T) {
	tool := NewImageGenTool(&stubMediaStore{}, &stubImageBackend{name: "openai"})
	params, ok := tool.Parameters().(map[string]any)
	if !ok {
		t.Fatalf("Parameters type = %T", tool.Parameters())
	}
	props, _ := params["properties"].(map[string]any)
	if _, has := props["reference"]; !has {
		t.Fatalf("schema missing reference param: %+v", props)
	}
}
