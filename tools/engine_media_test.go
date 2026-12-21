package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

// mediaMockTool 模拟 image_gen 一类的媒体工具：往 MediaSink 里塞带 Ref 的块。
type mediaMockTool struct {
	BaseTool
	blocks []core.Content
}

func (m *mediaMockTool) ValidParams(context.Context, string, string) error { return nil }

func (m *mediaMockTool) Call(ctx context.Context, _, _ string) (string, error) {
	MediaSinkFrom(ctx).Add(m.blocks...)
	return "generated 1 image", nil
}

func mediaTestBlock(t *testing.T, bytes int64) core.Content {
	t.Helper()
	ref, err := core.NewMediaRef(
		"ab12cd34ef5678901234567890abcdef0123456789abcdef0123456789abcdef",
		"image/png", bytes, "a gray tabby cat")
	if err != nil {
		t.Fatalf("NewMediaRef: %v", err)
	}
	ref.Width, ref.Height = 1024, 1024
	return core.Content{Type: ref.Kind, Ref: &ref, MimeType: ref.Mime, Placeholder: "[generated image]", Wire: core.WireInline}
}

func lastToolResponse(t *testing.T, list *[]events.Event) *events.ToolResponse {
	t.Helper()
	var got *events.ToolResponse
	for _, ev := range *list {
		if tr, ok := ev.(*events.ToolResponse); ok {
			got = tr
		}
	}
	if got == nil {
		t.Fatal("no ToolResponse event")
	}
	return got
}

// TestEngineCarriesMediaBlocks 工具经 MediaSink 交回的媒体块：
//   - ToolResult.Blocks = text + media（引擎按 Wire 交给 agent loop 分流）
//   - ToolResponse.Media 带同一批块（事件/UI 只拿引用，不拿字节）
//   - MediaSink 只收带 Ref 的块：没 Ref 的 image 块（inline data URL）归 ImageSink
func TestEngineCarriesMediaBlocks(t *testing.T) {
	e := NewToolEngine()
	block := mediaTestBlock(t, 2048)
	tool := &mediaMockTool{BaseTool: BaseTool{Name_: "image_gen"}, blocks: []core.Content{
		block,
		{Type: core.ContentTypeImage, Content: "data:image/png;base64,AAAA"}, // 没 Ref → 不进 MediaSink
	}}
	e.RegisterTool(context.Background(), tool)
	handler, list := collectHandler()

	res, err := e.Sequence(context.Background(), []core.ToolCall{{Id: "c1", Name: "image_gen", Arguments: `{}`}}, handler)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].IsError {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(res[0].Blocks) != 2 || res[0].Blocks[1].Ref == nil || res[0].Blocks[1].Ref.ID != block.Ref.ID {
		t.Fatalf("Blocks should be [text, media]: %+v", res[0].Blocks)
	}
	tr := lastToolResponse(t, list)
	if len(tr.Media) != 1 || tr.Media[0].Ref == nil {
		t.Fatalf("ToolResponse.Media lost: %+v", tr.Media)
	}
	if len(tr.Images) != 0 {
		t.Fatalf("media block must not leak into Images: %+v", tr.Images)
	}
	if strings.Contains(tr.Result, "omitted") {
		t.Fatalf("unexpected omission note: %q", tr.Result)
	}
}

// TestEngineMediaCountGate 数量闸门：超限部分丢弃 + 文本明示（不静默）。
func TestEngineMediaCountGate(t *testing.T) {
	e := NewToolEngine(WithMaxResultMedia(1))
	b1 := mediaTestBlock(t, 1024)
	b2 := mediaTestBlock(t, 1024)
	e.RegisterTool(context.Background(), &mediaMockTool{BaseTool: BaseTool{Name_: "image_gen"}, blocks: []core.Content{b1, b2}})
	handler, list := collectHandler()

	res, err := e.Sequence(context.Background(), []core.ToolCall{{Id: "c1", Name: "image_gen", Arguments: `{}`}}, handler)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res[0].Result, "1 media item(s) omitted") {
		t.Fatalf("missing omission note: %q", res[0].Result)
	}
	var kept int
	for _, b := range res[0].Blocks {
		if core.IsMediaType(b.Type) {
			kept++
		}
	}
	if kept != 1 {
		t.Fatalf("kept media blocks = %d, want 1", kept)
	}
	tr := lastToolResponse(t, list)
	if len(tr.Media) != 1 {
		t.Fatalf("event Media count = %d, want 1", len(tr.Media))
	}
}

// TestEngineMediaBytesGate 体积闸门：按 MediaRef.Bytes 判（块里没有 data URL）。
func TestEngineMediaBytesGate(t *testing.T) {
	e := NewToolEngine(WithMaxMediaBytes(1024))
	big := mediaTestBlock(t, 4096)
	e.RegisterTool(context.Background(), &mediaMockTool{BaseTool: BaseTool{Name_: "image_gen"}, blocks: []core.Content{big}})
	handler, list := collectHandler()

	res, err := e.Sequence(context.Background(), []core.ToolCall{{Id: "c1", Name: "image_gen", Arguments: `{}`}}, handler)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res[0].Result, "1 media item(s) omitted") {
		t.Fatalf("missing omission note: %q", res[0].Result)
	}
	if len(res[0].Blocks) != 0 {
		t.Fatalf("oversize media must be dropped from Blocks: %+v", res[0].Blocks)
	}
	if tr := lastToolResponse(t, list); len(tr.Media) != 0 {
		t.Fatalf("oversize media must not reach event: %+v", tr.Media)
	}
}
