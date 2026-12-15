package media

// 媒体块的**稳定文本替身**（Placeholder）。
//
// ## 为什么这段文案必须逐字节稳定
//
// 它进历史、进压缩输入、进缓存前缀。provider 的前缀缓存认的是线上字节：
// 改一个字（哪怕只是加个空格），所有含媒体的历史消息前缀全部失效，长会话
// 一次全量重写的代价是几十万 token。所以：
//
//   - 纯函数（不读时间、不读文件、不读环境）；
//   - 有 golden 测试（media/placeholder_test.go）钉住输出；
//   - 改它 = 显式改测试 = 显式承认「这次升级会断一次缓存」。
//
// ## 为什么把 prompt 放进去
//
// 模型需要知道「自己刚才画的是什么」才能接住「再改一下」。只给 sha 等于让它瞎猜。
// 但 prompt 可能很长/带引号/带换行，所以做**确定性**归一（不是按长度启发式）：
// 折叠空白、引号换成单引号、截到 120 个 rune。

import (
	"strings"

	"github.com/seven7628/hai-harness/core"
)

// placeholderPromptMax prompt 在占位符里的最大长度（rune）。
// 定值而不是按比例：任何依赖上下文的长度都会让同一张图的文案在不同会话里不同。
const placeholderPromptMax = 120

// RenderPlaceholder 生成一条媒体块的文本替身。
//
// 形如：
//
//	[generated image · med_ab12cd34ef567890 · 1024x1024 · png · prompt="a gray tabby cat"]
//	[edited image · med_7c9e01ff00112233 · 1024x1024 · png · prompt="make the scarf orange"]
//	[tool image · med_0011… · 800x600 · jpeg]
func RenderPlaceholder(ref core.MediaRef) string {
	var b strings.Builder
	b.WriteByte('[')
	b.WriteString(sourceLabel(ref))
	b.WriteString(" · ")
	b.WriteString(ref.ID)
	if ref.Width > 0 && ref.Height > 0 {
		b.WriteString(" · ")
		b.WriteString(itoa(ref.Width))
		b.WriteByte('x')
		b.WriteString(itoa(ref.Height))
	}
	if ext := core.MediaExt(ref.Mime); ext != "" {
		b.WriteString(" · ")
		b.WriteString(ext)
	}
	if ref.Origin != nil {
		if p := normalizePrompt(ref.Origin.Prompt); p != "" {
			b.WriteString(` · prompt="`)
			b.WriteString(p)
			b.WriteByte('"')
		}
	}
	b.WriteByte(']')
	return b.String()
}

// sourceLabel 来源标签。**定值**（不要加 emoji / 大小写变化）。
func sourceLabel(ref core.MediaRef) string {
	if ref.Origin != nil {
		switch ref.Origin.Source {
		case "derived":
			return "edited image"
		case "tool":
			return "tool image"
		case "uploaded":
			return "uploaded image"
		}
	}
	return "generated image"
}

// normalizePrompt 确定性归一：折叠空白 → 双引号换单引号 → 截断。
func normalizePrompt(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, `"`, `'`)
	r := []rune(s)
	if len(r) > placeholderPromptMax {
		s = string(r[:placeholderPromptMax]) + "…"
	}
	return s
}

// itoa 小整数转字符串（避免为两处数字引 strconv 的格式分支）。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [12]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
