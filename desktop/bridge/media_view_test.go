package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
	"github.com/seven7628/hai-harness/events"
)

func testMediaRefView() core.MediaRef {
	ref, err := core.NewMediaRef(
		"ab12cd34ef5678901234567890abcdef0123456789abcdef0123456789abcdef",
		"image/png", 1024, "一只灰猫")
	if err != nil {
		panic(err)
	}
	ref.Width, ref.Height = 1024, 1024
	ref.Origin = &core.MediaOrigin{Source: "generated", Tool: "image_generation", Model: "gpt-image-2", Prompt: "a cat"}
	return ref
}

// TestReducerMediaLifecycle 三个媒体事件 → media 块：生成中 → 预览计数 → 终图引用。
func TestReducerMediaLifecycle(t *testing.T) {
	r := NewViewReducer()
	ts := time.Now().Add(-time.Minute)
	mustApply(t, r, &events.MediaStart{
		RunId: "run-1", RequestId: "req-1", Part: 0, Kind: core.MediaKindImage,
		Mime: "image/png", Total: 3, Timestamp: ts, EventType: events.MediaStartType,
	})
	mustApply(t, r, &events.MediaPreview{
		RunId: "run-1", RequestId: "req-1", Part: 0, Index: 0, Total: 3,
		Data: "data:image/jpeg;base64,AAAA", Timestamp: ts.Add(time.Second), EventType: events.MediaPreviewType,
	})
	mustApply(t, r, &events.MediaPreview{
		RunId: "run-1", RequestId: "req-1", Part: 0, Index: 2, Total: 3,
		Data: "data:image/jpeg;base64,BBBB", Last: true, Timestamp: ts.Add(2 * time.Second), EventType: events.MediaPreviewType,
	})
	// 乱序（更小序号）丢弃
	mustApply(t, r, &events.MediaPreview{
		RunId: "run-1", RequestId: "req-1", Part: 0, Index: 1, Total: 3,
		Data: "data:image/jpeg;base64,CCCC", Timestamp: ts.Add(3 * time.Second), EventType: events.MediaPreviewType,
	})
	ref := testMediaRefView()
	mustApply(t, r, &events.MediaEnd{
		RunId: "run-1", RequestId: "req-1", Part: 0, Media: &ref, Status: "completed",
		Timestamp: ts.Add(4 * time.Second), EventType: events.MediaEndType,
	})
	cp := r.Snapshot()
	if len(cp.Blocks) != 1 {
		t.Fatalf("blocks = %d, want 1", len(cp.Blocks))
	}
	b := cp.Blocks[0]
	if b.Kind != blockKindMedia || b.Status != statusDone || b.MediaRef == nil || b.MediaRef.ID != ref.ID {
		t.Fatalf("bad media block: %+v", b)
	}
	if b.MediaPreviewIndex != 2 || b.MediaPreviewTotal != 3 {
		t.Fatalf("preview counters = %d/%d, want 2/3", b.MediaPreviewIndex, b.MediaPreviewTotal)
	}
	if b.DurMs <= 0 {
		t.Fatalf("durMs = %d, want > 0", b.DurMs)
	}
	// **预览帧 data URL 不得出现在 checkpoint 里**（体积纪律）。
	raw, err := r.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "data:image/jpeg") {
		t.Fatalf("preview data URL leaked into checkpoint")
	}
}

// TestReducerMediaPreviewAfterEndIgnored 顺序守卫：end 之后的 preview 不得把块打回生成中。
func TestReducerMediaPreviewAfterEndIgnored(t *testing.T) {
	r := NewViewReducer()
	ts := time.Now()
	mustApply(t, r, &events.MediaStart{RunId: "run-1", RequestId: "req-1", Part: 0, Kind: core.MediaKindImage, Timestamp: ts, EventType: events.MediaStartType})
	ref := testMediaRefView()
	mustApply(t, r, &events.MediaEnd{RunId: "run-1", RequestId: "req-1", Part: 0, Media: &ref, Status: "completed", Timestamp: ts.Add(time.Second), EventType: events.MediaEndType})
	mustApply(t, r, &events.MediaPreview{RunId: "run-1", RequestId: "req-1", Part: 0, Index: 0, Data: "data:image/jpeg;base64,AAAA", Timestamp: ts.Add(2 * time.Second), EventType: events.MediaPreviewType})
	b := r.Snapshot().Blocks[0]
	if b.Status != statusDone || b.MediaPreviewIndex != -1 {
		t.Fatalf("preview after end must be dropped: %+v", b)
	}
}

// TestReducerMediaFailed 失败面：分类码进块（UI 据此给动作）。
func TestReducerMediaFailed(t *testing.T) {
	r := NewViewReducer()
	ts := time.Now()
	mustApply(t, r, &events.MediaStart{RunId: "run-1", RequestId: "req-1", Part: 0, Kind: core.MediaKindImage, Timestamp: ts, EventType: events.MediaStartType})
	mustApply(t, r, &events.MediaEnd{
		RunId: "run-1", RequestId: "req-1", Part: 0, Status: "failed",
		Error: "upstream refused", ErrorCode: "media_refused", Timestamp: ts.Add(time.Second), EventType: events.MediaEndType,
	})
	b := r.Snapshot().Blocks[0]
	if b.Status != statusFailed || b.MediaErrorCode != "media_refused" || b.MediaError != "upstream refused" {
		t.Fatalf("bad failed block: %+v", b)
	}
}

// TestReducerMediaNormalizeForRestore 重启收敛（D5）：生成中的媒体块必须收敛成 failed{interrupted}。
func TestReducerMediaNormalizeForRestore(t *testing.T) {
	r := NewViewReducer()
	mustApply(t, r, &events.MediaStart{RunId: "run-1", RequestId: "req-1", Part: 0, Kind: core.MediaKindImage, Timestamp: time.Now(), EventType: events.MediaStartType})
	cp := r.Snapshot()
	r2 := NewViewReducer()
	if err := r2.Restore(cp); err != nil {
		t.Fatal(err)
	}
	r2.NormalizeForRestore()
	b := r2.Snapshot().Blocks[0]
	if b.Status != statusFailed || b.MediaErrorCode != "interrupted" {
		t.Fatalf("media block should normalize to failed{interrupted}: %+v", b)
	}
}

// TestReducerToolResponseMedia ToolResponse.Media → tool 块只有引用（无字节）。
func TestReducerToolResponseMedia(t *testing.T) {
	r := NewViewReducer()
	ts := time.Now()
	mustApply(t, r, evToolStart(t, "run-1", "call-1", "image_gen", "{}", ts))
	ref := testMediaRefView()
	mustApply(t, r, &events.ToolResponse{
		RunId: "run-1", Id: "call-1", Name: "image_gen", Result: "ok",
		Media:     []core.Content{{Type: core.MediaKindImage, Ref: &ref, MimeType: ref.Mime}},
		Timestamp: ts.Add(time.Second), EventType: events.ToolRunEndType,
	})
	var b *Block
	for i := range r.Snapshot().Blocks {
		if r.Snapshot().Blocks[i].Kind == blockKindTool {
			x := r.Snapshot().Blocks[i]
			b = &x
		}
	}
	if b == nil || len(b.Media) != 1 || b.Media[0].ID != ref.ID || b.Media[0].Origin == nil || b.Media[0].Origin.Model != "gpt-image-2" {
		t.Fatalf("tool media refs lost: %+v", b)
	}
	raw, _ := json.Marshal(b)
	if strings.Contains(string(raw), "sha256") == false {
		t.Fatalf("expected sha in checkpoint media ref: %s", raw)
	}
}
