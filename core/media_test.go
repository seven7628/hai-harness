package core

// 媒体引用与 wire 形态的入口校验（2026-12-10）。
//
// 这个文件守三条不变量 —— 破了都不是崩溃，而是**悄悄错**：
//  1. Alt 必填：空串在 UI 上是一个没有描述的空块，在导出里是一行空白；
//  2. 本阶段只收图像：audio/video 必须显式失败，不能落盘后再被发现；
//  3. 旧消息没有 Wire 字段 → 推导成 inline，字节与今天逐字节一致（缓存前缀不炸）。

import (
	"errors"
	"strings"
	"testing"
)

const testSHA = "ab12cd34ef5678901234567890abcdef0123456789abcdef0123456789abcdef"

func TestNewMediaRefHappyPath(t *testing.T) {
	ref, err := NewMediaRef(testSHA, "image/png", 1536, "  一只灰猫抱着水獭  ")
	if err != nil {
		t.Fatalf("NewMediaRef: %v", err)
	}
	if ref.ID != "med_ab12cd34ef567890" {
		t.Fatalf("id = %q", ref.ID)
	}
	if ref.Kind != MediaKindImage || ref.Mime != "image/png" || ref.Bytes != 1536 {
		t.Fatalf("ref = %+v", ref)
	}
	if ref.Alt != "一只灰猫抱着水獭" {
		t.Fatalf("alt 未 trim: %q", ref.Alt)
	}
}

func TestNewMediaRefRequiresAlt(t *testing.T) {
	for _, alt := range []string{"", "   ", "\n\t"} {
		if _, err := NewMediaRef(testSHA, "image/png", 1, alt); !errors.Is(err, ErrMediaNoAlt) {
			t.Fatalf("alt=%q err=%v, want ErrMediaNoAlt", alt, err)
		}
	}
}

// 大写摘要**接受并归一**（同一内容只该有一个 id），格式不合法才拒绝。
func TestNewMediaRefNormalizesUppercaseSHA(t *testing.T) {
	ref, err := NewMediaRef(strings.ToUpper(testSHA), "image/png", 1, "x")
	if err != nil {
		t.Fatalf("大写 sha 应被归一而不是拒绝: %v", err)
	}
	if ref.SHA256 != testSHA {
		t.Fatalf("sha = %q, want lowercase", ref.SHA256)
	}
}

func TestNewMediaRefRejectsBadSHA(t *testing.T) {
	cases := []string{
		"",
		"abc",
		testSHA + "0",
		strings.Repeat("g", 64),
	}
	for _, sha := range cases {
		if _, err := NewMediaRef(sha, "image/png", 1, "x"); !errors.Is(err, ErrMediaBadSHA) {
			t.Fatalf("sha=%q err=%v, want ErrMediaBadSHA", sha, err)
		}
	}
}

// 本阶段只收图像：音频/视频必须**入口**就失败，而不是落盘之后才被 Store 拒。
func TestNewMediaRefRejectsNonImageMime(t *testing.T) {
	for _, mime := range []string{"audio/wav", "video/mp4", "application/octet-stream", ""} {
		if _, err := NewMediaRef(testSHA, mime, 1, "x"); !errors.Is(err, ErrUnsupportedMime) {
			t.Fatalf("mime=%q err=%v, want ErrUnsupportedMime", mime, err)
		}
	}
}

func TestMediaExtWhitelist(t *testing.T) {
	cases := map[string]string{
		"image/png":  "png",
		"image/jpeg": "jpg",
		"image/webp": "webp",
		"image/gif":  "gif",
		"IMAGE/PNG":  "png",
		"audio/wav":  "",
		"":           "",
	}
	for mime, want := range cases {
		if got := MediaExt(mime); got != want {
			t.Fatalf("MediaExt(%q) = %q, want %q", mime, got, want)
		}
	}
}

// 旧消息没有 Wire 字段 —— 必须推导成 inline，否则历史里的图会在升级后突然不再发给模型
// （模型「失忆」），而且线上字节变了 → 前缀缓存整段作废。
func TestWireOfLegacyMessages(t *testing.T) {
	if got := WireOf(Content{Type: ContentTypeImage, Content: "data:image/png;base64,AAA"}); got != WireInline {
		t.Fatalf("legacy image wire = %q, want inline", got)
	}
	if got := WireOf(Content{Type: ContentTypeText, Content: "hi"}); got != "" {
		t.Fatalf("text wire = %q, want empty", got)
	}
	if got := WireOf(Content{Type: ContentTypeImage, Wire: WireRef}); got != WireRef {
		t.Fatalf("explicit ref wire = %q", got)
	}
}

// 媒体计量必须进 Add / IsZero：否则「只画图不说话」的一轮会被当成空轮丢掉，
// 成本与张数在会话累计里凭空消失。
func TestUsageMediaAccumulates(t *testing.T) {
	var u Usage
	u = u.Add(Usage{Media: &MediaUsage{Images: 2, ImagePixels: 2048 * 1024}})
	if u.Media == nil || u.Media.Images != 2 || u.Media.ImagePixels != 2048*1024 {
		t.Fatalf("first add = %+v", u.Media)
	}
	u = u.Add(Usage{Media: &MediaUsage{Images: 1, ImagePixels: 1024 * 1024}})
	if u.Media.Images != 3 || u.Media.ImagePixels != 3072*1024 {
		t.Fatalf("second add = %+v", u.Media)
	}
	if u.IsZero() {
		t.Fatal("有媒体计量的 Usage 不是零值")
	}
	// 空轮（无媒体）不能把已累计的媒体抹掉。
	u = u.Add(Usage{})
	if u.Media == nil || u.Media.Images != 3 {
		t.Fatalf("empty round erased media: %+v", u.Media)
	}
}

func TestCostAddSumsMedia(t *testing.T) {
	var c Cost
	c = c.Add(Cost{Media: 12_000, Total: 12_000, Priced: true, Source: CostSourceBuiltin})
	c = c.Add(Cost{Media: 8_000, Total: 8_000, Priced: true, Source: CostSourceBuiltin})
	if c.Media != 20_000 || c.Total != 20_000 {
		t.Fatalf("cost = %+v", c)
	}
	// 纯媒体成本不能被当成「空 Cost」丢掉（empty 判定要含 Media）。
	var d Cost
	d = d.Add(Cost{Media: 5, Priced: true})
	if d.Media != 5 || !d.Priced {
		t.Fatalf("media-only cost = %+v", d)
	}
}

func TestIsMediaType(t *testing.T) {
	for _, typ := range []string{MediaKindImage, MediaKindAudio, MediaKindVideo} {
		if !IsMediaType(typ) {
			t.Fatalf("%q 应该是媒体类型", typ)
		}
	}
	for _, typ := range []string{ContentTypeText, ContentTypeSummary, ""} {
		if IsMediaType(typ) {
			t.Fatalf("%q 不应该是媒体类型", typ)
		}
	}
}

// 音频引用构造器（P1）：与图像白名单分离 —— media.Store/MediaExt 仍只认图像。
func TestNewAudioRef(t *testing.T) {
	ref, err := NewAudioRef(testSHA, "audio/wav", 3200, 1200, "  朗读片段  ")
	if err != nil {
		t.Fatalf("NewAudioRef: %v", err)
	}
	if ref.Kind != MediaKindAudio || ref.Mime != "audio/wav" || ref.Bytes != 3200 || ref.DurationMs != 1200 {
		t.Fatalf("ref = %+v", ref)
	}
	if ref.ID != "med_ab12cd34ef567890" || ref.Alt != "朗读片段" || !IsAudioRef(ref) {
		t.Fatalf("audio ref identity/alt = %+v", ref)
	}
	if _, err := NewAudioRef(testSHA, "image/png", 1, 0, "x"); !errors.Is(err, ErrUnsupportedMime) {
		t.Fatalf("image mime in NewAudioRef err = %v, want ErrUnsupportedMime", err)
	}
	if _, err := NewAudioRef(testSHA, "audio/wav", 1, 0, ""); !errors.Is(err, ErrMediaNoAlt) {
		t.Fatalf("empty alt err = %v, want ErrMediaNoAlt", err)
	}
	if _, err := NewAudioRef("bad", "audio/wav", 1, 0, "x"); !errors.Is(err, ErrMediaBadSHA) {
		t.Fatalf("bad sha err = %v, want ErrMediaBadSHA", err)
	}
	// 图像入口仍拒绝音频（media.Store 的约束不变）。
	if _, err := NewMediaRef(testSHA, "audio/wav", 1, "x"); !errors.Is(err, ErrUnsupportedMime) {
		t.Fatalf("NewMediaRef(audio) err = %v, want ErrUnsupportedMime", err)
	}
	if got := MediaExt("audio/wav"); got != "" {
		t.Fatalf("MediaExt(audio/wav) = %q, want empty", got)
	}
}
