package agents

// 媒体 wire 形态展开的回归（2026-12-10）：存储是引用、线上按出生时冻结的 Wire。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

// storeWithBytes 把一张图存进内存媒体库并返回 ref。
func storeWithBytes(t *testing.T, data []byte) (*memMediaStore, core.MediaRef) {
	t.Helper()
	store := &memMediaStore{}
	ref, err := store.Put(context.Background(), data, "image/png", "a cat", &core.MediaOrigin{Source: "generated", Prompt: "a cat"})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	return store, ref
}

// TestMaterializeInlineBlockReadsBytes Wire=inline 的块：请求里填 data URL；原消息不被改写。
func TestMaterializeInlineBlockReadsBytes(t *testing.T) {
	img := tinyPNG(t)
	store, ref := storeWithBytes(t, img)
	loop := NewAgentLoop(WithMediaStore(store))

	block := core.Content{Type: ref.Kind, Ref: &ref, MimeType: ref.Mime, Placeholder: "[generated image]", Wire: core.WireInline}
	msg := core.Message{Role: core.Tool, ToolCallId: "c1", Content: []core.Content{{Type: core.ContentTypeText, Content: "ok"}, block}}
	out, err := loop.materializeMediaForRequest([]core.Message{msg})
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	got := out[0].Content[1]
	if !strings.HasPrefix(got.Content, "data:image/png;base64,") {
		t.Fatalf("inline block without bytes: %q", got.Content)
	}
	// 原消息（存储形态）不得被改写 —— 它是会被落盘的。
	if msg.Content[1].Content != "" {
		t.Fatalf("stored message mutated: %q", msg.Content[1].Content)
	}
	if got.Ref == nil || got.Ref.SHA256 != ref.SHA256 {
		t.Fatalf("ref lost on wire copy: %+v", got.Ref)
	}
}

// TestMaterializeRefBlockBecomesPlaceholder Wire=ref 的块：只发占位符文本，像素不重发。
func TestMaterializeRefBlockBecomesPlaceholder(t *testing.T) {
	store, ref := storeWithBytes(t, tinyPNG(t))
	loop := NewAgentLoop(WithMediaStore(store))
	ref.Width, ref.Height = 64, 64
	orig := core.Content{Type: ref.Kind, Ref: &ref, MimeType: ref.Mime, Placeholder: "[generated image · med_ab12 · 64x64]", Wire: core.WireRef}
	msg := core.Message{Role: core.Assistant, Content: []core.Content{{Type: core.ContentTypeText, Content: "画好了"}, orig}}

	out, err := loop.materializeMediaForRequest([]core.Message{msg})
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if len(out[0].Content) != 2 {
		t.Fatalf("blocks = %+v", out[0].Content)
	}
	ph := out[0].Content[1]
	if ph.Type != core.ContentTypeText || ph.Content != orig.Placeholder {
		t.Fatalf("ref block should become placeholder text: %+v", ph)
	}
	for _, c := range out[0].Content {
		if strings.HasPrefix(c.Content, "data:") {
			t.Fatalf("Wire=ref must not send bytes: %.40s", c.Content)
		}
	}
}

// TestMaterializeLegacyNoRefUnchanged 旧消息（无 Ref 的内联 data URL）逐字节不变。
func TestMaterializeLegacyNoRefUnchanged(t *testing.T) {
	loop := NewAgentLoop()
	msg := core.Message{Role: core.User, Content: []core.Content{
		{Type: core.ContentTypeText, Content: "看这张"},
		{Type: core.ContentTypeImage, Content: "data:image/png;base64,AAAA"},
	}}
	msgs := []core.Message{msg}
	out, err := loop.materializeMediaForRequest(msgs)
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	if &out[0] != &msgs[0] || out[0].Content[1].Content != "data:image/png;base64,AAAA" {
		t.Fatalf("legacy message must be passed through untouched (no copy): %+v", out[0])
	}
}

// TestMaterializeMissingAssetIsPermanent 引用还在、文件没了：硬失败（永久，不重试）。
func TestMaterializeMissingAssetIsPermanent(t *testing.T) {
	loop := NewAgentLoop(WithMediaStore(&memMediaStore{}))
	ref := testMediaRef(t)
	msg := core.Message{Role: core.Tool, ToolCallId: "c1", Content: []core.Content{
		{Type: ref.Kind, Ref: &ref, MimeType: ref.Mime, Placeholder: "[generated image]", Wire: core.WireInline},
	}}
	_, err := loop.materializeMediaForRequest([]core.Message{msg})
	if err == nil {
		t.Fatal("want error for missing asset")
	}
	if !strings.Contains(err.Error(), "media: referenced asset is not on disk") && !strings.Contains(err.Error(), ref.ID) {
		t.Fatalf("err should mention missing asset: %v", err)
	}
	if !provider.IsPermanent(err) {
		t.Fatalf("missing media must be permanent (no retry): %v", err)
	}
}

// mediaToolStub 工具：把一个带 Ref 的媒体块经 MediaSink 交回引擎（模拟 image_gen）。
type mediaToolStub struct {
	ref       core.MediaRef
	imgLength int
}

func (mediaToolStub) Name() string                                      { return "draw" }
func (mediaToolStub) Description() string                               { return "draw" }
func (mediaToolStub) Parameters() any                                   { return map[string]any{"type": "object"} }
func (mediaToolStub) CanParallel() bool                                 { return false }
func (mediaToolStub) ValidParams(context.Context, string, string) error { return nil }
func (mediaToolStub) BeforeCall(context.Context, core.ToolCall) tools.BeforeToolCallResponse {
	return tools.BeforeToolCallResponse{}
}
func (t mediaToolStub) Call(ctx context.Context, _, _ string) (string, error) {
	block := core.Content{
		Type: t.ref.Kind, Ref: &t.ref, MimeType: t.ref.Mime,
		Placeholder: "[generated image]", Wire: core.WireInline,
	}
	tools.MediaSinkFrom(ctx).Add(block)
	return "drew an image", nil
}
func (mediaToolStub) AfterCall(context.Context, core.ToolCall) {}

// TestToolProducedMediaGoesOutInlineEndToEnd 工具产出（Wire=inline）→ tool 消息只存引用 →
// 下一轮请求组装时从媒体库读出字节，发 data URL（模型能看见它刚画的图）。
func TestToolProducedMediaGoesOutInlineEndToEnd(t *testing.T) {
	img := tinyPNG(t)
	store, ref := storeWithBytes(t, img)
	p := &captureRoundsProvider{rounds: []func(func(provider.StreamEvent) error) error{
		reminderToolRound("draw", "c1"),
		reminderStopRound("done"),
	}}
	eng := tools.NewToolEngine()
	eng.RegisterTool(context.Background(), mediaToolStub{ref: ref})
	loop := NewAgentLoop(WithProvider(p), WithModel("mock-model"), WithToolEngine(eng), WithMediaStore(store))
	handler, _ := collectEvents()

	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "画只猫"})},
		handler, &RunOptions{})
	if ac.Err != nil {
		t.Fatalf("run failed: %v", ac.Err)
	}
	if len(p.requests) < 2 {
		t.Fatalf("expected 2 requests, got %d", len(p.requests))
	}
	// 第二轮请求里必须有一条 tool 消息，其 image 块的 Content 是 data URL。
	found := false
	for _, m := range p.requests[1].Messages {
		if m.Role != core.Tool {
			continue
		}
		for _, c := range m.Content {
			if core.IsMediaType(c.Type) && strings.HasPrefix(c.Content, "data:image/png;base64,") {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("second request missing inline media bytes: %+v", p.requests[1].Messages)
	}
}

// TestToolProducedMediaStoredAsRef 历史里那条 tool 消息只存引用（不落 data URL）。
func TestToolProducedMediaStoredAsRef(t *testing.T) {
	img := tinyPNG(t)
	store, ref := storeWithBytes(t, img)
	if got := shaOf(img); got != ref.SHA256 {
		t.Fatalf("sha mismatch: store=%s local=%s", ref.SHA256, got)
	}
	p := &captureRoundsProvider{rounds: []func(func(provider.StreamEvent) error) error{
		reminderToolRound("draw", "c1"),
		reminderStopRound("done"),
	}}
	eng := tools.NewToolEngine()
	eng.RegisterTool(context.Background(), mediaToolStub{ref: ref})
	loop := NewAgentLoop(WithProvider(p), WithModel("mock-model"), WithToolEngine(eng), WithMediaStore(store))
	handler, _ := collectEvents()

	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "画只猫"})},
		handler, &RunOptions{})
	if ac.Err != nil {
		t.Fatalf("run failed: %v", ac.Err)
	}
	for _, m := range ac.Messages {
		if m.Role != core.Tool {
			continue
		}
		for _, c := range m.Content {
			if core.IsMediaType(c.Type) {
				if c.Ref == nil || c.Ref.SHA256 != ref.SHA256 {
					t.Fatalf("stored tool media block lost ref: %+v", c)
				}
				if c.Content != "" {
					t.Fatalf("stored tool media block must not inline bytes: %.40s", c.Content)
				}
			}
		}
	}
}

func shaOf(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// TestImageOutputRequestGate 图像输出门控：WithImageOutput(true) 才有 Output；
// 关着时 Output 为 nil（请求字节与今天完全相同，provider golden 单测钉住）。
func TestImageOutputRequestGate(t *testing.T) {
	run := func(on bool, p *captureRoundsProvider) *provider.StreamRequest {
		opts := []Option{WithProvider(p), WithModel("mock-model")}
		if on {
			opts = append(opts, WithImageOutput(true))
		}
		loop := NewAgentLoop(opts...)
		handler, _ := collectEvents()
		ac := loop.RunStream(context.Background(),
			[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "画只猫"})},
			handler, &RunOptions{})
		if ac.Err != nil {
			t.Fatalf("run failed: %v", ac.Err)
		}
		if len(p.requests) == 0 {
			t.Fatal("no request captured")
		}
		return p.requests[0]
	}
	pOn := &captureRoundsProvider{rounds: []func(func(provider.StreamEvent) error) error{reminderStopRound("ok")}}
	reqOn := run(true, pOn)
	if reqOn.Output == nil || reqOn.Output.Image == nil || reqOn.Output.Image.PartialImages != 2 {
		t.Fatalf("image output request not attached: %+v", reqOn.Output)
	}
	pOff := &captureRoundsProvider{rounds: []func(func(provider.StreamEvent) error) error{reminderStopRound("ok")}}
	reqOff := run(false, pOff)
	if reqOff.Output != nil {
		t.Fatalf("Output must be nil when image output is off: %+v", reqOff.Output)
	}
}

// TestMaterializeUserUploadGetsMedLabel 用户消息里带 Ref 的图片（P2 图生图）：线上在
// 图片前补一行带 med_id 的占位符标签（模型据此把它作为 image_gen 的 reference）；
// 工具消息不加标签（结果文本里已有 med_id）；旧内联图（无 Ref）逐字节不变。
func TestMaterializeUserUploadGetsMedLabel(t *testing.T) {
	store, ref := storeWithBytes(t, tinyPNG(t))
	loop := NewAgentLoop(WithMediaStore(store))
	imgBlock := core.Content{
		Type: ref.Kind, Ref: &ref, MimeType: ref.Mime,
		Placeholder: "[uploaded image · " + ref.ID + " · 64x64 · png]",
		Wire:        core.WireInline,
		Content:     "data:image/png;base64,AAAA", // 用户上传保留内联 data URL
	}
	userMsg := core.Message{Role: core.User, Content: []core.Content{
		{Type: core.ContentTypeText, Content: "改成蓝色"}, imgBlock,
	}}
	toolMsg := core.Message{Role: core.Tool, ToolCallId: "c1", Content: []core.Content{
		{Type: core.ContentTypeText, Content: "Generated 1 image(s)."}, imgBlock,
	}}
	out, err := loop.materializeMediaForRequest([]core.Message{userMsg, toolMsg})
	if err != nil {
		t.Fatalf("materialize: %v", err)
	}
	// 用户消息：text → 占位符标签 → 图片（data URL 原样保留）。
	ub := out[0].Content
	if len(ub) != 3 {
		t.Fatalf("user blocks = %d, want 3: %+v", len(ub), ub)
	}
	if ub[0].Content != "改成蓝色" || ub[1].Type != core.ContentTypeText || !strings.Contains(ub[1].Content, ref.ID) {
		t.Fatalf("user label missing med id: %+v", ub)
	}
	if ub[2].Content != "data:image/png;base64,AAAA" {
		t.Fatalf("user image content changed: %q", ub[2].Content)
	}
	// 工具消息：只有原文 + 图片，不额外加标签（TextBlocks() 会把占位符当正文）。
	if len(out[1].Content) != 2 {
		t.Fatalf("tool blocks = %d, want 2: %+v", len(out[1].Content), out[1].Content)
	}
	// 存储形态消息未被改写。
	if len(userMsg.Content) != 2 || userMsg.Content[1].Content != "data:image/png;base64,AAAA" {
		t.Fatalf("stored user message mutated: %+v", userMsg.Content)
	}
}
