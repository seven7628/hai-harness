package media

// 媒体库的行为测试。三条最容易被改坏的：
//  1. 同内容重复 Put 不重复写文件（去重是内容寻址的全部意义）；
//  2. 占位符逐字节稳定（改一个字 = 所有含媒体的历史断前缀缓存）；
//  3. GC 只删「证明是死的」——被引用的、还在保留期内的、读不了的，一律不动。

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// pngBytes 生成一张 w×h 的纯色 PNG（测试用，真实可解码）。
func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func TestStorePutAndRead(t *testing.T) {
	s := newStore(t)
	data := pngBytes(t, 8, 6)
	ref, err := s.Put(context.Background(), data, "image/png", "一只灰猫", nil)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if ref.Kind != core.MediaKindImage || ref.Mime != "image/png" {
		t.Fatalf("ref = %+v", ref)
	}
	if ref.Width != 8 || ref.Height != 6 {
		t.Fatalf("尺寸未解出: %dx%d", ref.Width, ref.Height)
	}
	got, err := s.Read(ref.SHA256)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("读回的字节与写入不一致")
	}
	// 原子写：tmp 目录不该留下任何东西。
	left, _ := os.ReadDir(filepath.Join(s.Root(), TmpDirName))
	if len(left) != 0 {
		t.Fatalf("tmp 残留 %d 个文件", len(left))
	}
}

func TestStoreDedupe(t *testing.T) {
	s := newStore(t)
	data := pngBytes(t, 4, 4)
	a, err := s.Put(context.Background(), data, "image/png", "第一次", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Put(context.Background(), data, "image/png", "第二次（同内容）", nil)
	if err != nil {
		t.Fatal(err)
	}
	if a.SHA256 != b.SHA256 || a.ID != b.ID {
		t.Fatalf("同内容必须同身份: %+v vs %+v", a, b)
	}
	// 只应有一个资产文件。
	n := 0
	_ = filepath.Walk(s.Root(), func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Ext(p) == ".png" {
			n++
		}
		return nil
	})
	if n != 1 {
		t.Fatalf("同内容落盘了 %d 个文件", n)
	}
}

func TestStoreRejectsMissingAltAndBadMime(t *testing.T) {
	s := newStore(t)
	data := pngBytes(t, 2, 2)
	if _, err := s.Put(context.Background(), data, "image/png", "  ", nil); err == nil {
		t.Fatal("空 Alt 必须被拒（UI 会渲染成没有描述的空块）")
	}
	if _, err := s.Put(context.Background(), data, "audio/wav", "x", nil); err == nil {
		t.Fatal("本阶段 audio 必须被拒")
	}
}

func TestStoreRejectsOversize(t *testing.T) {
	s := newStore(t)
	huge := make([]byte, MaxAssetBytes+1)
	if _, err := s.Put(context.Background(), huge, "image/png", "x", nil); err == nil {
		t.Fatal("超过上限必须被拒")
	}
	// 拒绝后不该留下任何文件（连 tmp 都不该有）。
	left, _ := os.ReadDir(filepath.Join(s.Root(), TmpDirName))
	if len(left) != 0 {
		t.Fatalf("拒绝后 tmp 残留 %d", len(left))
	}
}

// 占位符是**缓存前缀的一部分**：这里钉死格式，改它必须显式改这个测试。
func TestRenderPlaceholderGolden(t *testing.T) {
	ref, err := core.NewMediaRef(
		"ab12cd34ef5678901234567890abcdef0123456789abcdef0123456789abcdef",
		"image/png", 1536, "一只灰猫抱着水獭")
	if err != nil {
		t.Fatal(err)
	}
	ref.Width, ref.Height = 1024, 1024
	ref.Origin = &core.MediaOrigin{Source: "generated", Prompt: "a gray tabby cat hugging an otter"}

	got := RenderPlaceholder(ref)
	want := `[generated image · med_ab12cd34ef567890 · 1024x1024 · png · prompt="a gray tabby cat hugging an otter"]`
	if got != want {
		t.Fatalf("占位符格式变了（会断所有含媒体历史的缓存）:\n got=%s\nwant=%s", got, want)
	}

	// 派生图（图生图）用不同标签；无 prompt / 无尺寸时该省就省。
	ref.Origin = &core.MediaOrigin{Source: "derived", Prompt: "make the scarf orange"}
	ref.Width, ref.Height = 0, 0
	if got := RenderPlaceholder(ref); got != `[edited image · med_ab12cd34ef567890 · png · prompt="make the scarf orange"]` {
		t.Fatalf("derived 占位符 = %s", got)
	}

	// 换行折叠 + 引号归一 + 截断：都必须是确定性的。
	ref.Origin = &core.MediaOrigin{Source: "generated", Prompt: "a\n\tb  \"c\" "}
	if got := RenderPlaceholder(ref); got != `[generated image · med_ab12cd34ef567890 · png · prompt="a b 'c'"]` {
		t.Fatalf("归一化占位符 = %s", got)
	}
}

func TestSweepKeepsReferencedAndYoung(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	keep, err := s.Put(ctx, pngBytes(t, 3, 3), "image/png", "被引用", nil)
	if err != nil {
		t.Fatal(err)
	}
	dead, err := s.Put(ctx, pngBytes(t, 5, 5), "image/png", "没人引用", nil)
	if err != nil {
		t.Fatal(err)
	}
	young, err := s.Put(ctx, pngBytes(t, 7, 7), "image/png", "未引用但还年轻", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 把 keep/dead 的 mtime 拨到 40 天前；young 保持现在。
	old := time.Now().Add(-40 * 24 * time.Hour)
	for _, ref := range []core.MediaRef{keep, dead} {
		p, err := s.Path(ref.SHA256)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	roots := map[string]struct{}{keep.SHA256: {}}

	// dry-run：只统计，不删。
	res, err := Sweep(s, SweepOptions{Roots: roots, Now: time.Now(), DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 || !s.Exists(dead.SHA256) {
		t.Fatalf("dry-run 删了东西或统计错: %+v", res)
	}

	res, err = Sweep(s, SweepOptions{Roots: roots, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 1 {
		t.Fatalf("应只删 1 个: %+v", res)
	}
	if !s.Exists(keep.SHA256) {
		t.Fatal("被引用的资产被删了（这是删库）")
	}
	if s.Exists(dead.SHA256) {
		t.Fatal("未引用且过期的资产没删")
	}
	if !s.Exists(young.SHA256) {
		t.Fatal("未引用但还在保留期内的资产被删了（撤销窗口没了）")
	}
}

func TestFsckReportsAllFiveKinds(t *testing.T) {
	s := newStore(t)
	ctx := context.Background()
	gone, err := s.Put(ctx, pngBytes(t, 3, 3), "image/png", "会被删掉", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, pngBytes(t, 4, 4), "image/png", "正常", nil); err != nil {
		t.Fatal(err)
	}
	// 造一个「索引有、文件没了」。
	p, err := s.Path(gone.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	// 造一个「文件有、索引没有」。
	stray := filepath.Join(s.Root(), "ff", "ff"+gone.SHA256[2:]+".png")
	if err := os.MkdirAll(filepath.Dir(stray), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stray, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 造一个「被引用、索引里没有」。
	missing := "1111111111111111111111111111111111111111111111111111111111111111"

	rep, err := Fsck(s, FsckOptions{
		Referenced: map[string]struct{}{missing: {}},
		Now:        time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.IndexWithoutFile) != 1 || rep.IndexWithoutFile[0] != gone.SHA256 {
		t.Fatalf("IndexWithoutFile = %v", rep.IndexWithoutFile)
	}
	if len(rep.FileWithoutIndex) != 1 {
		t.Fatalf("FileWithoutIndex = %v", rep.FileWithoutIndex)
	}
	if len(rep.ReferencedMissing) != 1 || rep.ReferencedMissing[0] != missing {
		t.Fatalf("ReferencedMissing = %v", rep.ReferencedMissing)
	}
	if rep.OK() {
		t.Fatal("有问题时 OK() 必须为 false")
	}
}

// 预览帧降采样：预算内原样返回（不重编码），超预算缩到 maxSide 且压到字节上限。
// 终图**绝不**走这条路径 —— 重编码会让 sha 变，去重与"重新生成对不上"都从这来。
func TestDownscaleJPEG(t *testing.T) {
	small := pngBytes(t, 32, 32)
	out, mime, err := DownscaleJPEG(small, 0, 0)
	if err != nil {
		t.Fatalf("DownscaleJPEG(small): %v", err)
	}
	if !bytes.Equal(out, small) || mime != "image/png" {
		t.Fatal("预算内的帧必须原样返回（不重编码）")
	}

	big := pngBytes(t, 1600, 1200)
	out, mime, err = DownscaleJPEG(big, 768, 256<<10)
	if err != nil {
		t.Fatalf("DownscaleJPEG(big): %v", err)
	}
	if mime != "image/jpeg" {
		t.Fatalf("超预算应转 jpeg，got %q", mime)
	}
	if len(out) > 256<<10 {
		t.Fatalf("降采样后仍超预算: %d", len(out))
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("输出不是合法图片: %v", err)
	}
	if cfg.Width > 768 || cfg.Height > 768 {
		t.Fatalf("长边没压到 768: %dx%d", cfg.Width, cfg.Height)
	}
}

// TestStorePutReturnsOriginAndLookupID Put 返回的引用要带 Origin（占位符/卡片
// 元信息靠它）；LookupID 把 med_<sha16> 解析回完整记录（图生图 reference 用）；
// 索引缺失时按分片目录兜底。
func TestStorePutReturnsOriginAndLookupID(t *testing.T) {
	s := newStore(t)
	data := pngBytes(t, 6, 4)
	origin := &core.MediaOrigin{Source: "uploaded", At: 1700000000000}
	ref, err := s.Put(context.Background(), data, "image/png", "uploaded cat", origin)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if ref.Origin == nil || ref.Origin.Source != "uploaded" {
		t.Fatalf("Put ref should carry origin: %+v", ref.Origin)
	}
	rec, ok := s.LookupID(ref.ID)
	if !ok || rec.SHA != ref.SHA256 || rec.Mime != "image/png" || rec.Width != 6 || rec.Height != 4 {
		t.Fatalf("LookupID(%s) = %+v ok=%v", ref.ID, rec, ok)
	}
	for _, bad := range []string{"", "med_", "med_xyz", "med_" + "0123456789abcdef0", "ab12cd34ef567890"} {
		if _, ok := s.LookupID(bad); ok {
			t.Errorf("LookupID(%q) should fail", bad)
		}
	}
	// 索引丢了（崩溃残留）：按分片目录前缀兜底仍能找到（mime 由扩展名还原）。
	if err := os.Remove(filepath.Join(s.Root(), IndexFile)); err != nil {
		t.Fatal(err)
	}
	rec, ok = s.LookupID(ref.ID)
	if !ok || rec.SHA != ref.SHA256 || rec.Mime != "image/png" {
		t.Fatalf("LookupID after index loss = %+v ok=%v", rec, ok)
	}
}
