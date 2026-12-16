package main

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/core"
)

const uploadTinyPNGBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

func withTempAppData(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prev := appDataDirOverride
	appDataDirOverride = dir
	t.Cleanup(func() { appDataDirOverride = prev })
	return dir
}

// TestImportUserImageBlocks 用户贴的图（data URL）登记进媒体库并挂 Ref/Placeholder/Wire；
// Content 原样保留（UI/线上字节不变）；同图再发一次不重复写索引；非图片 data URL 原样跳过。
func TestImportUserImageBlocks(t *testing.T) {
	withTempAppData(t)
	dataURL := "data:image/png;base64," + uploadTinyPNGBase64

	blocks := []core.Content{
		{Type: core.ContentTypeText, Content: "把这张图改成蓝色"},
		{Type: core.ContentTypeImage, Content: dataURL, MimeType: "image/png"},
	}
	importUserImageBlocks(blocks)
	img := blocks[1]
	if img.Ref == nil {
		t.Fatalf("image block should get a Ref: %+v", img)
	}
	if img.Content != dataURL {
		t.Fatalf("Content must be kept (UI + legacy wire bytes): %q", img.Content)
	}
	if img.Wire != core.WireInline {
		t.Fatalf("Wire = %q, want inline", img.Wire)
	}
	if !strings.HasPrefix(img.Placeholder, "[uploaded image · "+img.Ref.ID) || !strings.Contains(img.Placeholder, "png") {
		t.Fatalf("placeholder = %q", img.Placeholder)
	}
	if img.Ref.Origin == nil || img.Ref.Origin.Source != "uploaded" {
		t.Fatalf("origin = %+v, want uploaded", img.Ref.Origin)
	}

	st := sharedMediaStore()
	if st == nil {
		t.Fatal("sharedMediaStore returned nil")
	}
	rec, ok := st.LookupID(img.Ref.ID)
	if !ok || rec.SHA != img.Ref.SHA256 || rec.Mime != "image/png" || rec.Origin == nil || rec.Origin.Source != "uploaded" {
		t.Fatalf("record = %+v ok=%v", rec, ok)
	}
	recs, _ := st.Records()
	before := len(recs)

	// 同一张图再发一次：复用已有资产（不重复追加索引记录）。
	again := []core.Content{{Type: core.ContentTypeImage, Content: dataURL, MimeType: "image/png"}}
	importUserImageBlocks(again)
	if again[0].Ref == nil || again[0].Ref.ID != img.Ref.ID {
		t.Fatalf("re-import ref mismatch: %+v", again[0].Ref)
	}
	// 复用记录也要带 Origin（否则占位符来源标签退化成「generated image」）。
	if again[0].Ref.Origin == nil || again[0].Ref.Origin.Source != "uploaded" {
		t.Fatalf("re-import ref origin = %+v, want uploaded", again[0].Ref.Origin)
	}
	recs, _ = st.Records()
	if len(recs) != before {
		t.Fatalf("duplicate index records written: %d → %d", before, len(recs))
	}

	// 非图片 data URL：不挂 Ref（保持旧行为，交给上游决定）。
	bad := []core.Content{{Type: core.ContentTypeImage, Content: "data:image/png;base64," + strings.Repeat("A", 64), MimeType: "image/png"}}
	importUserImageBlocks(bad)
	if bad[0].Ref != nil {
		t.Fatalf("non-image bytes must not be imported: %+v", bad[0])
	}
}

// TestImportUserImageBlocksAlreadyHasRef 已有 Ref 的块（重放/已登记）不重复处理。
func TestImportUserImageBlocksAlreadyHasRef(t *testing.T) {
	withTempAppData(t)
	dataURL := "data:image/png;base64," + uploadTinyPNGBase64
	blocks := []core.Content{{Type: core.ContentTypeImage, Content: dataURL, MimeType: "image/png"}}
	importUserImageBlocks(blocks)
	orig := *blocks[0].Ref
	blocks[0].Placeholder = "custom"
	importUserImageBlocks(blocks)
	if blocks[0].Placeholder != "custom" || *blocks[0].Ref != orig {
		t.Fatalf("already-imported block was mutated: %+v", blocks[0])
	}
}

// TestDecodeImageDataURL 只接受 base64 data URL；坏格式/非 base64 一律 false。
func TestDecodeImageDataURL(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(uploadTinyPNGBase64)
	if err != nil {
		t.Fatal(err)
	}
	if data, ok := decodeImageDataURL("data:image/png;base64," + uploadTinyPNGBase64); !ok || string(data) != string(raw) {
		t.Fatalf("decode failed: ok=%v len=%d", ok, len(data))
	}
	for _, bad := range []string{
		"", "notadata", "data:image/png,abc", "data:image/png;base64,", "data:image/png;base64,!!!",
	} {
		if _, ok := decodeImageDataURL(bad); ok {
			t.Errorf("decode(%q) should fail", bad)
		}
	}
}
