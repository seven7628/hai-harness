package artifacts

// htmlutil.go —— 预览注入工具（§14.1 / §10.3 的逐字实现，N12）。
//
// 三条不改的纪律（改这个文件前先读）：
//  1. **只改响应，不改磁盘**：这里输入的是 blob 里的原始字节，输出只发往浏览器；
//     `os.ReadFile` 出来的内容永远原样保留（§20.2 有断言）。
//  2. **注入串不得含换行**：行/列由「源字节偏移」换算而来，插入一个换行会让其后
//     所有 token 的行号整体漂移；本文件所有注入片段都是单行（见 singleLine）。
//  3. **只追加、不重排**（withAttr）：同一份源两次注入必须字节相同，否则行号不可复现，
//     用户拿着 `data-src` 回查源码会指到别的行。

import (
	"bytes"
	"fmt"
	stdhtml "html"
	"sort"

	"golang.org/x/net/html"
)

const (
	// previewInjectMaxBytes 单个 HTML 页面的 `data-src` 注入上限（§10.5）。
	// 超过就只注入 Inspector 并标 partial：2MB 的页面逐 token 注入会把响应时间
	// 从毫秒推到百毫秒级，而那时行号映射的收益已经很小（这种页面多是生成物）。
	previewInjectMaxBytes = 2 << 20
	// inspectorScriptPath Inspector 的固定同源路径（§10.3）。写死是契约：
	// 注入器与 HTTP 路由各写一份的话，改路径就会变成"页面里有个 404 的 script"。
	inspectorScriptPath = "/__inspector.js"
)

// lineIndex 预计算的「每行起始字节偏移」表，用于把源字节偏移换算成 1 基行列号。
//
// 为什么不边扫边数：tokenizer 不提供偏移，而每个 token 都要问一次「我在这行的第几列」；
// 每 token 重扫一遍前缀是 O(n²)。预计算一次 + 二分是 O(n + k log n)。
type lineIndex struct {
	// starts[i] = 第 i+1 行第一个字节的偏移。starts[0] 恒为 0。
	starts []int
}

// newLineIndex 扫一遍源，记录每个 `\n` 之后那一行的起始偏移。
func newLineIndex(src []byte) *lineIndex {
	starts := make([]int, 1, 1+len(src)/32)
	starts[0] = 0
	for i, b := range src {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return &lineIndex{starts: starts}
}

// lineCol 把字节偏移换算成 1 基 (line, col)；越界偏移按就近行处理（不 panic）。
//
// col 是**字节**列（与 §14.1「由源字节偏移换算」一致）：中日韩字符占 3 字节，
// 于是"视觉第 2 列"的汉字在编辑器里是第 4 列。这个口径必须与写 `data-src` 的
// 一侧、以及读它做 patch 的一侧相同，宁可全链路统一按字节。
func (ix *lineIndex) lineCol(off int) (line, col int) {
	if off < 0 {
		off = 0
	}
	if len(ix.starts) == 0 {
		return 1, off + 1
	}
	// 找最后一个 starts[i] <= off
	i := sort.Search(len(ix.starts), func(i int) bool { return ix.starts[i] > off }) - 1
	if i < 0 {
		i = 0
	}
	return i + 1, off - ix.starts[i] + 1
}

// withAttr 在起始标签的 `>` 前**只追加**一个属性，不重排、不改引号风格。
//
// 支持的形态（都是真实产物里会出现的写法）：
//   - 无引号属性 `<div class=hero>`：追加在最后一个属性之后；
//   - 带引号属性、属性值里含 `>`：以标签**最后一个** `>` 为界，不会被属性值骗到；
//   - 自闭合 `<br/>` / `<img src=x />`：追加在 `/` 之前，保持合法自闭合；
//   - 标签末尾有空白 `<div >`：追加在空白之前（`<div data-src="…">`）。
//
// 不做事（刻意的）：
//   - 不检查同名属性是否已存在。页面自己的 `data-src`（懒加载库常见）会因此出现两次，
//     浏览器取**第一个**（即页面自己的），我们的映射拿不到 —— 这是 §14.1 固定属性名
//     带来的已知取舍，写在这里以免下一个人以为是漏了去重；
//   - 不改写 `'` 引号、不排序、不补 `/`。
func withAttr(raw []byte, name, val string) []byte {
	if len(raw) == 0 {
		return raw
	}
	end := len(raw) - 1
	for end >= 0 && raw[end] != '>' {
		end--
	}
	if end < 0 {
		return raw // 不是完整标签（防御：调用方只会传 StartTagToken 的 Raw）
	}
	// 末尾的空白与自闭合斜杠都留在原处：只把属性插在它们**之前**，
	// 于是 `<br />` → `<br data-src="…" />`、`<div >` → `<div data-src="…" >`，
	// 一个原有字节都不丢（"只追加"的字面含义）。
	i := end
	for i > 0 && isHTMLSpace(raw[i-1]) {
		i--
	}
	if i > 0 && raw[i-1] == '/' {
		i--
		for i > 0 && isHTMLSpace(raw[i-1]) {
			i--
		}
	}
	out := make([]byte, 0, len(raw)+len(name)+len(val)+4)
	out = append(out, raw[:i]...)
	out = append(out, ' ')
	out = append(out, name...)
	out = append(out, '=', '"')
	out = append(out, singleLine(stdhtml.EscapeString(val))...)
	out = append(out, '"')
	out = append(out, raw[i:]...)
	return out
}

// InjectPreview 把磁盘 HTML 转成「发给浏览器」的副本：注入 Inspector、base href、data-src。
//
// 参数：
//   - rel 该文件在工作区里的相对路径（posix）。它就是 data-src 的前缀，也是
//     Inspector 的 data-src-base —— 必须是**文件自己的**路径（子文档各自注入，§14.1 约束 2）；
//   - baseURL 写进 `<base href>`；`/<wsKey>/<id>/<v>/<sig>/` 这种路径形态即可（§10.3）；
//   - nonce 本次响应的随机串，写进 script src 的 query（§10.4 加固第 8 条）；
//   - artID / ver 写进 data-artifact / data-version。
//
// 返回值 partial 表示「只注入了 Inspector，没有注入 data-src」，调用方必须把它
// 变成响应头 `X-Artifact-Injected: partial`（§10.5）。两种触发条件：
// 源 > 2MB，或页面含 `<frameset>`（框选/行号映射在这种文档上没有意义）。
//
// 无 `<head>` 的文档会补一个最小 head。插入点取「文档最前」，但会跳过 BOM 与
// `<!DOCTYPE …>`：把 head 放到 doctype 之前会让浏览器进入 quirks 模式，页面会整体变形，
// 那是比"缺 head"严重得多的问题。
func InjectPreview(src []byte, rel, baseURL, nonce, artID string, ver int) (out []byte, partial bool) {
	partial = len(src) > previewInjectMaxBytes || containsFrameset(src)
	snip := []byte(previewHeadSnippet(baseURL, nonce, artID, ver, rel))
	ix := newLineIndex(src)

	var buf bytes.Buffer
	buf.Grow(len(src) + len(snip) + 64)
	z := html.NewTokenizer(bytes.NewReader(src))
	consumed := 0
	sawHead := false

	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			// 尾部（含 tokenizer 的 "raw 未消费" 残片）原样带出，绝不丢字节。
			buf.Write(src[consumed:])
			break
		}
		raw := z.Raw()
		// 先记 token 的**起始偏移**再消费 —— 反过来就是整份行号偏 1（§14.1 修正）。
		tokStart := consumed
		consumed += len(raw)

		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			if tt == html.StartTagToken && !sawHead {
				if name, _ := z.TagName(); string(name) == "head" {
					sawHead = true
					buf.Write(raw)
					buf.Write(snip)
					continue
				}
			}
			if partial {
				buf.Write(raw)
				continue
			}
			line, col := ix.lineCol(tokStart)
			buf.Write(withAttr(raw, "data-src", fmt.Sprintf("%s:%d:%d", rel, line, col)))
		default:
			// 文本 / 注释 / doctype / 结束标签：一律原样。
			// `<script>` 与 `<style>` 的正文在这里就是 TextToken，因此永远不会被注入
			// （只处理 StartTagToken 的规则由这个分支保证）。
			buf.Write(raw)
		}
	}

	if sawHead {
		return buf.Bytes(), partial
	}
	at := headInsertOffset(src)
	// 无 head 时补一个**最小 head**（片段本身只是 base+script，必须有 head 包着，
	// 否则它们会落进 body，base 在 body 里被忽略）。
	block := make([]byte, 0, len(snip)+13)
	block = append(block, "<head>"...)
	block = append(block, snip...)
	block = append(block, "</head>"...)
	body := buf.Bytes()
	merged := make([]byte, 0, len(body)+len(block))
	merged = append(merged, body[:at]...)
	merged = append(merged, block...)
	merged = append(merged, body[at:]...)
	return merged, partial
}

// previewHeadSnippet 拼 `<base>` + Inspector `<script>` 两个标签，**单行、无换行**。
//
// 顺序固定（§10.3：base 在 Inspector 之前）：Inspector 是绝对路径同源脚本，
// 不依赖 base，但页面自己的相对资源依赖它，所以 base 必须排在最前。
func previewHeadSnippet(baseURL, nonce, artID string, ver int, rel string) string {
	return fmt.Sprintf(`<base href="%s"><script src="%s?nonce=%s" data-artifact="%s" data-version="%d" data-src-base="%s"></script>`,
		singleLine(stdhtml.EscapeString(baseURL)),
		inspectorScriptPath,
		singleLine(stdhtml.EscapeString(nonce)),
		singleLine(stdhtml.EscapeString(artID)),
		ver,
		singleLine(stdhtml.EscapeString(rel)),
	)
}

// headInsertOffset 无 head 时的插入点：跳过 BOM 与前导 `<!DOCTYPE …>`。
func headInsertOffset(src []byte) int {
	i := 0
	if bytes.HasPrefix(src, []byte("\xef\xbb\xbf")) {
		i = 3
	}
	for i < len(src) && isHTMLSpace(src[i]) {
		i++
	}
	if hasPrefixFold(src[i:], "<!doctype") {
		if j := bytes.IndexByte(src[i:], '>'); j >= 0 {
			i += j + 1
		}
	}
	if i > len(src) {
		i = len(src)
	}
	return i
}

// containsFrameset 判断文档是否含 `<frameset>`（大小写不敏感，ASCII 折叠，不复制整份源）。
func containsFrameset(src []byte) bool {
	const needle = "<frameset"
	n := len(needle)
	for i := 0; i+n <= len(src); i++ {
		if src[i] != '<' {
			continue
		}
		if hasPrefixFold(src[i:i+n], needle) {
			return true
		}
	}
	return false
}

// hasPrefixFold 大小写不敏感的 ASCII 前缀判定（needle 必须是小写）。
func hasPrefixFold(b []byte, needle string) bool {
	if len(b) < len(needle) {
		return false
	}
	for i := 0; i < len(needle); i++ {
		c := b[i]
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != needle[i] {
			return false
		}
	}
	return true
}

// singleLine 把行内片段里的换行/制表符压成空格，保证注入串不含换行（§14.1 关键点 4）。
func singleLine(s string) string {
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' {
			out := make([]rune, 0, len(s))
			for _, r2 := range s {
				if r2 == '\n' || r2 == '\r' || r2 == '\t' {
					r2 = ' '
				}
				out = append(out, r2)
			}
			return string(out)
		}
	}
	return s
}

// isHTMLSpace 与 html tokenizer 的空白集合一致（`\f` 也算）。
func isHTMLSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\r', '\f':
		return true
	}
	return false
}
