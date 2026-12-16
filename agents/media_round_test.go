package agents

// 「纯图回复」的运行时走查回归（2026-12-10）。
//
// 这套判据原本只认 round.content（2026-09 修「零交付却报成功」时立的）。加了媒体输出之后，
// 一张图正常产出、正文为空时，五处判据会连着错：
//   - 记成「全程没说一句话」（sawAssistantText）；
//   - 注入 post-tool nudge 再跑一轮（模型画完图被要求「继续」）；
//   - 空轮不回写上下文（图从历史里消失，下一轮模型不记得自己画过）；
//   - 报 OutputTruncatedError / run_silent_end（假失败）。
//
// 这个文件把「纯图回复」钉成正常交付。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"image/png"
	"testing"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
	"github.com/seven7628/hai-harness/provider"
	"github.com/seven7628/hai-harness/tools"
)

// mediaOnlyRound 一轮只产出一张图、没有任何正文。
func mediaOnlyRound(ref core.MediaRef, img []byte) func(func(provider.StreamEvent) error) error {
	return func(handler func(provider.StreamEvent) error) error {
		if err := handler(provider.LLMMediaStartEvent{
			Part: 0, Kind: core.MediaKindImage, Mime: ref.Mime,
			Origin: core.MediaOrigin{Source: "generated", Prompt: "a cat"},
		}); err != nil {
			return err
		}
		if err := handler(provider.LLMMediaPreviewEvent{Part: 0, Index: 0, Total: 2, Data: img, Mime: "image/png"}); err != nil {
			return err
		}
		if err := handler(provider.LLMMediaEndEvent{
			Part: 0, Data: img, Mime: "image/png", Width: ref.Width, Height: ref.Height,
			Origin: core.MediaOrigin{Source: "generated", Prompt: "a gray tabby cat"}, Status: "completed",
		}); err != nil {
			return err
		}
		return handler(provider.LLMEndEvent{FinishReason: core.FinishReasonStop})
	}
}

// memMediaStore 内存版媒体库（只算 sha + 构造引用，不落盘；Read 按 sha 取回内存字节）。
type memMediaStore struct {
	puts int
	data map[string][]byte
}

func (m *memMediaStore) Put(_ context.Context, data []byte, mime, alt string, _ *core.MediaOrigin) (core.MediaRef, error) {
	m.puts++
	sum := sha256.Sum256(data)
	sha := hex.EncodeToString(sum[:])
	if m.data == nil {
		m.data = map[string][]byte{}
	}
	cp := append([]byte(nil), data...)
	m.data[sha] = cp
	return core.NewMediaRef(sha, mime, int64(len(data)), alt)
}

func (m *memMediaStore) Read(sha string) ([]byte, error) {
	if b, ok := m.data[sha]; ok {
		return b, nil
	}
	return nil, core.ErrMediaMissing
}

func testMediaRef(t *testing.T) core.MediaRef {
	t.Helper()
	ref, err := core.NewMediaRef(
		"ab12cd34ef5678901234567890abcdef0123456789abcdef0123456789abcdef",
		"image/png", 1024, "一只灰猫")
	if err != nil {
		t.Fatalf("NewMediaRef: %v", err)
	}
	ref.Width, ref.Height = 1024, 1024
	ref.Origin = &core.MediaOrigin{Source: "generated", Prompt: "a gray tabby cat"}
	return ref
}

func TestMediaOnlyRoundIsADelivery(t *testing.T) {
	ref := testMediaRef(t)
	p := &captureRoundsProvider{rounds: []func(func(provider.StreamEvent) error) error{
		mediaOnlyRound(ref, tinyPNG(t)),
	}}
	store := &memMediaStore{}
	loop := NewAgentLoop(
		WithProvider(p),
		WithModel("mock-model"),
		WithToolEngine(tools.NewToolEngine()),
		WithMediaStore(store),
	)
	handler, list := collectEvents()

	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "画只猫"})},
		handler, &RunOptions{})
	if ac.Err != nil {
		t.Fatalf("run failed: %v", ac.Err)
	}

	p.mu.Lock()
	calls := p.calls
	p.mu.Unlock()
	if calls != 1 {
		t.Fatalf("纯图回复必须当轮结束（1 次请求），got %d —— 说明 post-tool nudge 被误触发", calls)
	}

	counts := map[events.EventType]int{}
	for _, e := range *list {
		counts[e.Type()]++
	}
	if counts[events.MediaStartType] != 1 || counts[events.MediaEndType] != 1 {
		t.Fatalf("媒体事件计数不对: %+v", counts)
	}
	if counts[events.MediaPreviewType] != 1 {
		t.Fatalf("预览帧应透传 1 次: %+v", counts)
	}
	// 静默结束是「没有任何交付」的信号；纯图回复不该发。
	if counts[events.RunSilentEndType] != 0 {
		t.Fatal("纯图回复被报成 run_silent_end（假失败）")
	}

	// 收尾轮只进 RunHistory（既有语义：Messages 是下一次请求的上下文，run 结束了就
	// 不再往下发）。媒体块必须在这里 —— 否则会话历史里「画过图」这件事完全消失。
	var found *core.Content
	for _, m := range ac.RunHistory {
		if m.Role != core.Assistant {
			continue
		}
		for i := range m.Content {
			if m.Content[i].Ref != nil {
				found = &m.Content[i]
			}
		}
	}
	if found == nil {
		t.Fatal("媒体块没有回写进历史 —— 下一轮模型会不记得自己画过图")
	}
	if found.Wire != core.WireRef {
		t.Fatalf("助手产出的媒体必须 Wire=ref（不重发像素），got %q", found.Wire)
	}
	if found.Placeholder == "" {
		t.Fatal("占位符为空：压缩/缓存前缀都会失去这条产出")
	}
}

// 预览帧**永不进上下文**：它是展示层增量，与 ToolOutput 同一纪律。
func TestMediaPreviewNeverEntersContext(t *testing.T) {
	ref := testMediaRef(t)
	p := &captureRoundsProvider{rounds: []func(func(provider.StreamEvent) error) error{
		mediaOnlyRound(ref, tinyPNG(t)),
	}}
	loop := NewAgentLoop(WithProvider(p), WithModel("mock-model"),
		WithToolEngine(tools.NewToolEngine()), WithMediaStore(&memMediaStore{}))
	handler, _ := collectEvents()

	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "画只猫"})},
		handler, &RunOptions{})
	if ac.Err != nil {
		t.Fatalf("run failed: %v", ac.Err)
	}
	for _, m := range ac.Messages {
		for _, c := range m.Content {
			if c.Content != "" && len(c.Content) > 5 && c.Content[:5] == "data:" {
				t.Fatalf("上下文里出现了 data URL（预览帧泄漏）: %.40s", c.Content)
			}
		}
	}
}

// 媒体与工具调用出现在**同一轮**时，assistant 消息必须回写 Messages（下一轮请求的
// 上下文）—— 这条路径才是「模型下一轮还记不记得自己画过」的真正判据。
func TestMediaWithToolCallRoundIsWrittenBackToContext(t *testing.T) {
	ref := testMediaRef(t)
	img := tinyPNG(t)
	p := &captureRoundsProvider{rounds: []func(func(provider.StreamEvent) error) error{
		func(handler func(provider.StreamEvent) error) error {
			if err := handler(provider.LLMMediaEndEvent{
				Part: 0, Data: img, Mime: "image/png", Width: ref.Width, Height: ref.Height,
				Origin: core.MediaOrigin{Source: "generated", Prompt: "a gray tabby cat"}, Status: "completed",
			}); err != nil {
				return err
			}
			return handler(provider.LLMEndEvent{
				FinishReason: core.FinishReasonToolCall,
				ToolCalls:    []core.ToolCall{{Id: "c1", Name: "noop", Arguments: `{}`}},
			})
		},
		reminderStopRound("done"),
	}}
	eng := tools.NewToolEngine()
	eng.RegisterTool(context.Background(), reminderTestTool{name: "noop"})
	loop := NewAgentLoop(WithProvider(p), WithModel("mock-model"),
		WithToolEngine(eng), WithMediaStore(&memMediaStore{}))
	handler, _ := collectEvents()

	ac := loop.RunStream(context.Background(),
		[]core.Message{core.NewUserMessage(core.Content{Type: "text", Content: "画只猫然后查天气"})},
		handler, &RunOptions{})
	if ac.Err != nil {
		t.Fatalf("run failed: %v", ac.Err)
	}

	var found *core.Content
	for _, m := range ac.Messages {
		if m.Role != core.Assistant {
			continue
		}
		for i := range m.Content {
			if m.Content[i].Ref != nil {
				found = &m.Content[i]
			}
		}
	}
	if found == nil {
		t.Fatal("媒体+工具轮的 assistant 消息没有回写 Messages —— 下一轮模型会忘了自己画过图")
	}
	if found.Wire != core.WireRef || found.Placeholder == "" {
		t.Fatalf("回写的媒体块形态不对: %+v", found)
	}
}

// tinyPNG 一张 4×4 的合法 PNG（真解码，供预览帧与终图用）。
func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	for y := 0; y < 4; y++ {
		for x := 0; x < 4; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 30, B: 30, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}
