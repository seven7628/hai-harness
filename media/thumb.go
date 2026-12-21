package media

// 预览帧的降采样（**只用于展示**，绝不用于终图）。
//
// 为什么需要：厂商给的 partial 是整幅 PNG（1-2MB base64），三帧就是 6MB 走 stdio
// （bridge ↔ 渲染进程是 NDJSON）。预览帧是"正在画"的视觉反馈，256KiB 完全够。
//
// 为什么不能顺手拿它当终图：`MediaRef` 的 sha 是内容身份。重编码会让同一张图在两次
// 生成里得到不同 sha —— 去重失效、重新生成对不上、GC 认不出是同一份。
//
// 只用标准库（image/jpeg + 最近邻采样）：为预览引一个 resize 依赖不值得，
// 而最近邻在这种「缩到 1/4 再模糊显示」的场景里肉眼无差别。

import (
	"bytes"
	"image"
	"image/jpeg"

	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
)

// 预览帧预算（与设计文档 §4.3 一致）。
const (
	PreviewMaxSide  = 768
	PreviewMaxBytes = 256 << 10
)

// DownscaleJPEG 把一帧预览压到预算内。返回 (字节, mime)。
//
// 原图已经在预算内 → **原样返回**（不重编码，省一次解码/编码，也避免无谓的有损）。
// 解码失败 → 返回错误（调用方决定是丢弃这一帧还是发一个空帧）。
func DownscaleJPEG(data []byte, maxSide, maxBytes int) ([]byte, string, error) {
	if maxSide <= 0 {
		maxSide = PreviewMaxSide
	}
	if maxBytes <= 0 {
		maxBytes = PreviewMaxBytes
	}
	img, format, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= maxSide && h <= maxSide && len(data) <= maxBytes {
		mime := "image/png"
		if format == "jpeg" {
			mime = "image/jpeg"
		} else if format == "gif" {
			mime = "image/gif"
		}
		return data, mime, nil
	}

	// 等比缩到长边 maxSide（最近邻）。
	scale := float64(maxSide) / float64(maxInt(w, h))
	nw, nh := int(float64(w)*scale), int(float64(h)*scale)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := b.Min.Y + y*h/nh
		for x := 0; x < nw; x++ {
			sx := b.Min.X + x*w/nw
			dst.Set(x, y, img.At(sx, sy))
		}
	}

	// 质量阶梯：先 80，超预算再降。三次都不行就用最低那次的输出（宁可糊一点，
	// 也不要让一帧预览把主进程的 NDJSON 撑爆）。
	var out bytes.Buffer
	for _, q := range []int{80, 60, 45} {
		out.Reset()
		if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: q}); err != nil {
			return nil, "", err
		}
		if out.Len() <= maxBytes {
			break
		}
	}
	return out.Bytes(), "image/jpeg", nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
