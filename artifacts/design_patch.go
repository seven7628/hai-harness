package artifacts

// design_patch.go —— 设计模式「直接操作」的**源码改稿**（Design Mode D2-A）。
//
// 一条 op 是用户在一个属性面板里改的一处东西（文案 / 一条样式），本文件只做一件事：
// 把 op 落到**该版本源码的字节**上，并把逆操作算出来（撤销栈在客户端，§17.6 已定：
// 服务端不保留撤销历史，版本库本身就是历史）。
//
// 五条不能含糊的纪律（改这个文件前先读）：
//  1. **只认 data-src，不猜**。`data-src` 是预览宿主注入时按**源字节偏移**算出的
//     `rel:line:col`（htmlutil.go 的 lineCol），指向元素起始标签的 `<`。改稿必须从这
//     一个偏移出发；没有 data-src（动态生成 / 页面过大 partial）就如实失败
//     （OLD_STR_NOT_FOUND），不做"按 selector 在源码里 grep 一个像样的地方"这种猜测 ——
//     猜错一次就是静默改错元素。
//  2. **一个 op 列表 = 一个事务**。本函数先全部算完再返回；任何一条失败都不产出半份
//     源码（调用方拿到 error 时 out 为 nil），落盘的事交给调用方（bridge 用临时文件 +
//     改名，失败回滚）。
//  3. **只改 inline style**（§7.4 第 1 条）。外部 CSS 规则的定位要 CDP matched styles
//     （二期），一期只承诺"元素自己有 style 属性 → 改它；没有 → 追加一条 inline"。
//     这条边界写在这里，免得下一个人以为漏了规则级编辑。
//  4. **setText 只改纯文本元素**。元素里有子元素（`<h1><span>…</span></h1>`）时直接
//     替换 innerHTML 会把结构吃掉，而逆操作也无法还原（逆操作是"文本"，不是"DOM 快照"）。
//     这类元素返回 UNSUPPORTED，让用户改外层容器或走聊天改稿。
//  5. **逆操作由服务端从源码读旧值**，不信客户端传的 old_value：客户端看到的是
//     computed style（可能来自外部样式表），拿它当旧值会把"没有 inline 属性"写成
//     `color: rgb(0,0,0)`，撤销一次就把级联样式冻成了 inline。

import (
	"bytes"
	stdhtml "html"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// 设计模式 op 的种类（D2-A 只这两个；class/move/resize 属 D3 画布）。
const (
	DesignOpSetText  = "setText"
	DesignOpSetStyle = "setStyle"
)

// DesignStyleProps setStyle 的**属性白名单**（与 inspector.js 的 STYLE_KEYS 相交，
// 只取属性面板真正展示的 5 条）。
//
// 为什么白名单在服务端也留一份：客户端的白名单是 UI 约束，服务端的是安全边界 ——
// 直接发一条 `prop: "position", value: "fixed"` 的 IPC 不该能穿过。两边都改才算加属性。
var DesignStyleProps = []string{"font-size", "color", "background-color", "margin", "padding"}

// DesignOp 一条结构化改稿 op。
//
// 定位字段（selector/data_src/tag）由预览页的 selectionInfo 给出；setText 用 text；
// setStyle 用 prop/value/remove。**旧值不在请求里**（见文件头第 5 条）。
type DesignOp struct {
	Op       string `json:"op"`
	Selector string `json:"selector,omitempty"`
	DataSrc  string `json:"data_src,omitempty"`
	Tag      string `json:"tag,omitempty"`
	Text     string `json:"text,omitempty"`
	Prop     string `json:"prop,omitempty"`
	Value    string `json:"value,omitempty"`
	// Remove=true 表示"删掉这条 inline 声明"（撤销一条原本不存在的声明时的逆操作）。
	// 不用 `value:""` 表达删除：空值在 CSS 里是非法声明，而"没有这条声明"是合法状态。
	Remove bool `json:"remove,omitempty"`
	// OldValue/OldText 只在**响应**里出现（服务端从源码读出的旧值），请求里带了也被忽略。
	OldValue string `json:"old_value,omitempty"`
	OldText  string `json:"old_text,omitempty"`
}

// DesignApplyResult 一次改稿的产出：实际生效的 op（带旧值）与它们的逆操作。
//
// Applied 与 Inverse 一一对应、顺序相同，且都已把 data_src **重算成改稿后**的行列 ——
// 撤销/重做要用新版本里的位置，用旧位置会在"改了前面那个元素"之后指到别人身上。
type DesignApplyResult struct {
	Applied []DesignOp `json:"applied"`
	Inverse []DesignOp `json:"inverse"`
	// Changed=false 表示所有 op 都没有改变字节（例如把文案改成原文案）：调用方不该发布新版本。
	Changed bool `json:"changed"`
}

// 设计改稿的错误类别（bridge 翻成 §6.7 的码，前端只按 code 分支）。
var (
	// ErrDesignTargetNotFound 定位失败：data-src 指的偏移上不是标签 / 文件里找不到那个 id。
	// 对应 OLD_STR_NOT_FOUND（"选中的内容已变化，无法定位"）。
	ErrDesignTargetNotFound = errDesign("design: target not found")
	// ErrDesignInvalidOp 请求本身不合法（未知 op、prop 不在白名单、值里带分隔符）。
	ErrDesignInvalidOp = errDesign("design: invalid op")
	// ErrDesignUnsupported 结构上做不了（对含子元素的元素 setText / 对 void 元素 setText）。
	ErrDesignUnsupported = errDesign("design: unsupported")
)

type errDesign string

func (e errDesign) Error() string { return string(e) }

// elemSpan 一个元素在源码里的字节区间（[Start,End)，半开）。
type elemSpan struct {
	Name        string
	Start       int // 起始标签的 `<`
	StartTagEnd int // 起始标签的 `>` 之后
	CloseStart  int // 结束标签的 `<`；-1 = 没有结束标签（void/自闭合/结构不完整）
	End         int // 整个元素的结束（没有结束标签时 = StartTagEnd）
}

// ParseDataSrc 解析 `rel:line:col`（htmlutil.go 注入的格式）。
//
// 从**右侧**切两刀：工作区相对路径里合法地可以含 `:`（macOS 允许），从左切会把路径
// 截断成 `artifacts/a`，然后拿一个不存在的文件去改。
func ParseDataSrc(s string) (rel string, line, col int, ok bool) {
	s = strings.TrimSpace(s)
	i := strings.LastIndexByte(s, ':')
	if i <= 0 {
		return "", 0, 0, false
	}
	j := strings.LastIndexByte(s[:i], ':')
	if j <= 0 {
		return "", 0, 0, false
	}
	col, err := strconv.Atoi(s[i+1:])
	if err != nil || col < 1 {
		return "", 0, 0, false
	}
	line, err = strconv.Atoi(s[j+1 : i])
	if err != nil || line < 1 {
		return "", 0, 0, false
	}
	rel = s[:j]
	if rel == "" {
		return "", 0, 0, false
	}
	return rel, line, col, true
}

// offsetOfLineCol 把 1 基行列换成字节偏移；越界返回 false（不是"就近"——
// 就近会把一次"版本已变"的改稿落到相邻元素上）。
func offsetOfLineCol(src []byte, line, col int) (int, bool) {
	if line < 1 || col < 1 {
		return 0, false
	}
	off := 0
	for n := 1; n < line; n++ {
		k := bytes.IndexByte(src[off:], '\n')
		if k < 0 {
			return 0, false
		}
		off += k + 1
	}
	end := off
	for end < len(src) && src[end] != '\n' {
		end++
	}
	at := off + col - 1
	if at >= len(src) || at > end {
		return 0, false
	}
	return at, true
}

// dataSrcAt 把偏移写成 `rel:line:col`（撤销/重做要用新版本里的位置）。
func dataSrcAt(rel string, src []byte, off int) string {
	line, col := newLineIndex(src).lineCol(off)
	if rel == "" {
		return strconv.Itoa(line) + ":" + strconv.Itoa(col)
	}
	return rel + ":" + strconv.Itoa(line) + ":" + strconv.Itoa(col)
}

// spanAt 从 `<` 的偏移开始，定位元素在源码里的区间。
//
// 用 x/net/html 的 tokenizer 而不是手写正则：属性值里可以合法地出现 `>`（
// `<div title="a>b">`），手写的"找第一个 >"会把它截断；tokenizer 的 Raw() 是**原样
// 字节**，所以按 Raw 长度累加就能拿到精确偏移（本文件的所有 splice 都依赖这个精度）。
func spanAt(src []byte, off int) (elemSpan, error) {
	if off < 0 || off >= len(src) || src[off] != '<' {
		return elemSpan{}, ErrDesignTargetNotFound
	}
	z := html.NewTokenizer(bytes.NewReader(src[off:]))
	tt := z.Next()
	if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
		return elemSpan{}, ErrDesignTargetNotFound
	}
	raw := z.Raw()
	name, _ := z.TagName()
	tag := strings.ToLower(string(name))
	sp := elemSpan{Name: tag, Start: off, StartTagEnd: off + len(raw), CloseStart: -1}
	sp.End = sp.StartTagEnd
	if tt == html.SelfClosingTagToken || isVoidTag(tag) {
		return sp, nil
	}
	pos := sp.StartTagEnd
	depth := 1
	for {
		cur := z.Next()
		raw := z.Raw()
		tokStart := pos
		pos += len(raw)
		switch cur {
		case html.ErrorToken:
			// EOF：没有结束标签。setStyle 仍然成立（只动起始标签），setText 会在
			// 调用处按 CloseStart<0 拒绝 —— 这里不替调用方决定。
			return sp, nil
		case html.StartTagToken:
			n, _ := z.TagName()
			if strings.ToLower(string(n)) == tag {
				depth++
			}
		case html.EndTagToken:
			n, _ := z.TagName()
			if strings.ToLower(string(n)) == tag {
				depth--
				if depth == 0 {
					sp.CloseStart = tokStart
					sp.End = pos
					return sp, nil
				}
			}
		}
	}
}

// isVoidTag HTML 的空元素：没有结束标签，也没有内容。
func isVoidTag(name string) bool {
	switch name {
	case "area", "base", "br", "col", "embed", "hr", "img", "input",
		"link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

// innerIsPlainText 元素的内容是不是**纯文本**（没有子元素/注释）。
//
// 判据刻意严格：setText 的逆操作是"文本"，元素里有结构就没法还原（文件头第 4 条）。
func innerIsPlainText(inner []byte) bool {
	z := html.NewTokenizer(bytes.NewReader(inner))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return true // EOF = 全是文本
		case html.TextToken:
			continue
		default:
			return false
		}
	}
}

// locate 把一条 op 定位到源码里的元素区间。
//
// 优先级：data_src（精确字节位置）> `#id` 选择器（唯一，可在源码里搜到）。
// 其余选择器形态（`section > div:nth-of-type(2)`）**刻意不支持**：在源码里实现 CSS
// 匹配等于重写一个选择器引擎，而猜错的代价是改错元素。
func locate(src []byte, op DesignOp) (elemSpan, error) {
	if _, line, col, ok := ParseDataSrc(op.DataSrc); ok {
		off, ok := offsetOfLineCol(src, line, col)
		if !ok {
			return elemSpan{}, ErrDesignTargetNotFound
		}
		sp, err := spanAt(src, off)
		if err != nil {
			return elemSpan{}, err
		}
		// tag 只在两边都非空时校验：它是"这个偏移上应该是谁"的最后一道便宜保险
		//（行号漂移时能立刻发现，而不是改到隔壁标签上）。
		if op.Tag != "" && sp.Name != "" && !strings.EqualFold(op.Tag, sp.Name) {
			return elemSpan{}, ErrDesignTargetNotFound
		}
		return sp, nil
	}
	if id, ok := idSelector(op.Selector); ok {
		off, ok := findElementByID(src, id)
		if !ok {
			return elemSpan{}, ErrDesignTargetNotFound
		}
		return spanAt(src, off)
	}
	return elemSpan{}, ErrDesignTargetNotFound
}

// idSelector 只接受 `#id` / `tag#id` 两种形态。
func idSelector(sel string) (string, bool) {
	sel = strings.TrimSpace(sel)
	if sel == "" {
		return "", false
	}
	if sel[0] == '#' {
		if len(sel) < 2 || strings.ContainsAny(sel[1:], " >+~[.:#") {
			return "", false
		}
		return sel[1:], true
	}
	i := strings.IndexByte(sel, '#')
	if i <= 0 || i == len(sel)-1 || strings.ContainsAny(sel[:i], " >+~[.:") {
		return "", false
	}
	id := sel[i+1:]
	if strings.ContainsAny(id, " >+~[.:#") {
		return "", false
	}
	return id, true
}

// findElementByID 在源码里找 `id="<id>"`（单/双引号）并回溯到它所在标签的 `<`。
func findElementByID(src []byte, id string) (int, bool) {
	if id == "" || strings.ContainsAny(id, "\"'<>") {
		return 0, false
	}
	for _, q := range []string{`"`, `'`} {
		needle := []byte("id=" + q + id + q)
		at := 0
		for {
			k := bytes.Index(src[at:], needle)
			if k < 0 {
				break
			}
			pos := at + k
			at = pos + len(needle)
			lt := bytes.LastIndexByte(src[:pos], '<')
			if lt < 0 {
				continue
			}
			// 必须落在起始标签内部（`</div id="x">` 之类不算），且回溯到的 `<` 就是标签起点。
			if _, err := spanAt(src, lt); err == nil {
				return lt, true
			}
		}
	}
	return 0, false
}

// attrSpan 一个属性在起始标签原始字节里的区间（值区间不含引号）。
type attrSpan struct {
	Name               string
	NameStart, NameEnd int
	ValStart, ValEnd   int // 无值时都是 -1
	HasValue           bool
}

// scanAttrs 扫描起始标签（raw[0] == '<'，到 `>` 为止）的属性，返回它们的位置与 `>` 的下标。
//
// 为什么要位置而不是 name→value 的 map：改一条 inline 声明必须**原地替换**值区间，
// 重建整个标签会改掉引号风格、属性顺序、`/` 前空白，diff 里变成"整行都变了"。
func scanAttrs(raw []byte) (attrs []attrSpan, closeAt int) {
	closeAt = -1
	i := 1
	for i < len(raw) && !isHTMLSpace(raw[i]) && raw[i] != '>' && raw[i] != '/' {
		i++ // 跳过标签名
	}
	for i < len(raw) {
		for i < len(raw) && isHTMLSpace(raw[i]) {
			i++
		}
		if i >= len(raw) {
			return attrs, closeAt
		}
		if raw[i] == '>' {
			return attrs, i
		}
		if raw[i] == '/' { // 自闭合的斜杠
			i++
			continue
		}
		nameStart := i
		for i < len(raw) && !isHTMLSpace(raw[i]) && raw[i] != '=' && raw[i] != '>' && raw[i] != '/' {
			i++
		}
		a := attrSpan{Name: strings.ToLower(string(raw[nameStart:i])), NameStart: nameStart, NameEnd: i, ValStart: -1, ValEnd: -1}
		j := i
		for j < len(raw) && isHTMLSpace(raw[j]) {
			j++
		}
		if j < len(raw) && raw[j] == '=' {
			j++
			for j < len(raw) && isHTMLSpace(raw[j]) {
				j++
			}
			if j < len(raw) && (raw[j] == '"' || raw[j] == '\'') {
				q := raw[j]
				j++
				a.ValStart = j
				for j < len(raw) && raw[j] != q {
					j++
				}
				a.ValEnd = j
				a.HasValue = true
				if j < len(raw) {
					j++ // 跳过闭合引号
				}
			} else {
				a.ValStart = j
				for j < len(raw) && !isHTMLSpace(raw[j]) && raw[j] != '>' {
					j++
				}
				a.ValEnd = j
				a.HasValue = true
			}
			i = j
		}
		attrs = append(attrs, a)
	}
	return attrs, closeAt
}

// styleDecl 一条 inline 声明（保序，值不带首尾空白）。
type styleDecl struct {
	Prop  string
	Value string
}

// parseStyleValue 解析 inline style 的值。
//
// 只按 `;` 切：`background: url(data:…;base64,…)` 这类值会被切坏，但白名单里的 5 条
// （字号/颜色/背景色/margin/padding）不会出现 data URI —— 这是刻意收窄的取舍。
func parseStyleValue(v string) []styleDecl {
	out := make([]styleDecl, 0, 4)
	for _, part := range strings.Split(v, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k := strings.IndexByte(part, ':')
		if k <= 0 {
			continue
		}
		out = append(out, styleDecl{Prop: strings.ToLower(strings.TrimSpace(part[:k])), Value: strings.TrimSpace(part[k+1:])})
	}
	return out
}

// formatStyleValue 把声明列表写回 inline style（`p: v; q: w`）。
func formatStyleValue(decls []styleDecl) string {
	parts := make([]string, 0, len(decls))
	for _, d := range decls {
		parts = append(parts, d.Prop+": "+d.Value)
	}
	return strings.Join(parts, "; ")
}

// setStyleInTag 在起始标签的原始字节上设置/删除一条 inline 声明。
//
// 返回新的标签字节与**旧值**（oldHad=false 表示原本没有这条 inline 声明 ——
// 逆操作因此是 remove 而不是"写回一个 computed 值"）。
func setStyleInTag(raw []byte, prop, value string, remove bool) (out []byte, oldValue string, oldHad bool, err error) {
	attrs, closeAt := scanAttrs(raw)
	if closeAt < 0 {
		return nil, "", false, ErrDesignInvalidOp // 不是完整标签
	}
	var style *attrSpan
	for i := range attrs {
		if attrs[i].Name == "style" {
			style = &attrs[i]
			break
		}
	}
	decls := []styleDecl{}
	if style != nil && style.HasValue {
		decls = parseStyleValue(string(raw[style.ValStart:style.ValEnd]))
	}
	idx := -1
	for i := range decls {
		if decls[i].Prop == prop {
			idx = i
			break
		}
	}
	if idx >= 0 {
		oldValue, oldHad = decls[idx].Value, true
	}
	switch {
	case remove && idx >= 0:
		decls = append(decls[:idx], decls[idx+1:]...)
	case remove:
		return raw, "", false, nil // 本来就没有这条声明：无操作（幂等）
	case idx >= 0:
		decls[idx].Value = value
	default:
		decls = append(decls, styleDecl{Prop: prop, Value: value})
	}
	newVal := formatStyleValue(decls)
	if newVal == "" && style == nil {
		return raw, oldValue, oldHad, nil
	}
	var b bytes.Buffer
	switch {
	case style != nil && newVal == "":
		// 整条 style 属性删掉（连同它前面那段空白），而不是留一个 `style=""`：
		// 空属性会让下一次 diff 看起来像"什么都没改"，也让逆操作多一种形态。
		cut := style.NameStart
		for cut > 0 && isHTMLSpace(raw[cut-1]) {
			cut--
		}
		b.Write(raw[:cut])
		b.Write(raw[closeAt:])
	case style != nil && style.HasValue:
		b.Write(raw[:style.ValStart])
		b.WriteString(stdhtml.EscapeString(newVal))
		b.Write(raw[style.ValEnd:])
	case style != nil:
		// `style` 存在但没有值（`<div style>`）：补一个带引号的值。
		b.Write(raw[:style.NameEnd])
		b.WriteString(`="`)
		b.WriteString(stdhtml.EscapeString(newVal))
		b.WriteString(`"`)
		b.Write(raw[style.NameEnd:])
	default:
		// 追加在 `>`（或自闭合的 `/`）之前，保留原有空白与斜杠。
		ins := closeAt
		for ins > 0 && isHTMLSpace(raw[ins-1]) {
			ins--
		}
		if ins > 0 && raw[ins-1] == '/' {
			ins--
			for ins > 0 && isHTMLSpace(raw[ins-1]) {
				ins--
			}
		}
		b.Write(raw[:ins])
		b.WriteString(` style="`)
		b.WriteString(stdhtml.EscapeString(newVal))
		b.WriteString(`"`)
		b.Write(raw[ins:])
	}
	return b.Bytes(), oldValue, oldHad, nil
}

// validateStyleOp 校验 prop/value。值的字符集刻意很窄：
//
//   - `;` 会切出第二条声明（op 模型是"一条声明一处改"，不是整段 CSS）；
//   - `{}<>` 会破坏标签/样式表结构；
//   - 换行会把行号映射整体顶偏（data-src 是行:列）。
func validateStyleOp(op DesignOp) error {
	prop := strings.ToLower(strings.TrimSpace(op.Prop))
	ok := false
	for _, p := range DesignStyleProps {
		if p == prop {
			ok = true
			break
		}
	}
	if !ok {
		return ErrDesignInvalidOp
	}
	if op.Remove {
		return nil
	}
	v := strings.TrimSpace(op.Value)
	if v == "" || len(v) > 200 || strings.ContainsAny(v, ";{}<>\n\r") {
		return ErrDesignInvalidOp
	}
	return nil
}

// ApplyDesignOps 把一批 op 落到一份源码上（纯函数：不碰磁盘，失败不产出半份结果）。
//
// rel 是这份源码的工作区相对路径，只用于把 applied/inverse 的 data_src 写全
// （空串 = 只写 `line:col`，调用方自己补前缀）。
//
// 顺序无关的两种改法在这里统一：
//   - 先按元素分组（同一元素的 setText+setStyle 合成一次 splice）；
//   - 再从后往前替换，前面的偏移不受影响；
//   - 任何两个元素区间重叠 → BAD_REQUEST（同一次请求里改父子元素没有确定语义）。
func ApplyDesignOps(src []byte, rel string, ops []DesignOp) ([]byte, DesignApplyResult, error) {
	res := DesignApplyResult{}
	if len(ops) == 0 {
		return nil, res, ErrDesignInvalidOp
	}
	type group struct {
		sp   elemSpan
		ops  []DesignOp
		text *string
	}
	groups := make([]*group, 0, len(ops))
	byStart := map[int]*group{}
	for _, op := range ops {
		switch op.Op {
		case DesignOpSetText:
			if strings.ContainsRune(op.Text, '\x00') {
				return nil, res, ErrDesignInvalidOp
			}
		case DesignOpSetStyle:
			if err := validateStyleOp(op); err != nil {
				return nil, res, err
			}
		default:
			return nil, res, ErrDesignInvalidOp
		}
		sp, err := locate(src, op)
		if err != nil {
			return nil, res, err
		}
		g := byStart[sp.Start]
		if g == nil {
			g = &group{sp: sp}
			byStart[sp.Start] = g
			groups = append(groups, g)
		}
		g.ops = append(g.ops, op)
		if op.Op == DesignOpSetText {
			t := op.Text
			g.text = &t
		}
	}

	// 从后往前：先校验重叠（用原始偏移判 —— 后面的替换不影响前面的区间）。
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].sp.Start < groups[j].sp.Start })
	for i := 0; i+1 < len(groups); i++ {
		if groups[i].sp.End > groups[i+1].sp.Start {
			return nil, res, ErrDesignInvalidOp // 父子/嵌套改同一次请求：语义不确定
		}
	}

	out := src
	// 每个元素的 delta（新长度 − 旧长度），供后面的 data_src 重算。
	deltas := make([]struct {
		start, delta int
	}, 0, len(groups))
	for i := len(groups) - 1; i >= 0; i-- {
		g := groups[i]
		if g.text != nil && g.sp.CloseStart < 0 {
			return nil, res, ErrDesignUnsupported // void/无结束标签：没有"文案"可改
		}
		newTag := out[g.sp.Start:g.sp.StartTagEnd]
		styleOld := map[string]string{}
		styleHad := map[string]bool{}
		for _, op := range g.ops {
			if op.Op != DesignOpSetStyle {
				continue
			}
			prop := strings.ToLower(strings.TrimSpace(op.Prop))
			var err error
			var oldV string
			var had bool
			newTag, oldV, had, err = setStyleInTag(newTag, prop, strings.TrimSpace(op.Value), op.Remove)
			if err != nil {
				return nil, res, err
			}
			if _, seen := styleOld[prop]; !seen {
				styleOld[prop], styleHad[prop] = oldV, had
			}
		}
		oldText := ""
		if g.text != nil {
			inner := out[g.sp.StartTagEnd:g.sp.CloseStart]
			if !innerIsPlainText(inner) {
				return nil, res, ErrDesignUnsupported
			}
			oldText = stdhtml.UnescapeString(string(inner))
		}
		var repl bytes.Buffer
		repl.Write(newTag)
		if g.text != nil {
			repl.WriteString(stdhtml.EscapeString(*g.text))
			repl.Write(out[g.sp.CloseStart:g.sp.End])
		} else {
			repl.Write(out[g.sp.StartTagEnd:g.sp.End])
		}
		next := make([]byte, 0, len(out)-(g.sp.End-g.sp.Start)+repl.Len())
		next = append(next, out[:g.sp.Start]...)
		next = append(next, repl.Bytes()...)
		next = append(next, out[g.sp.End:]...)
		out = next
		deltas = append(deltas, struct{ start, delta int }{g.sp.Start, repl.Len() - (g.sp.End - g.sp.Start)})

		// 记录 applied / inverse（data_src 在最后统一按新源码重算）。
		for _, op := range g.ops {
			app := op
			inv := DesignOp{Selector: op.Selector, Tag: op.Tag}
			switch op.Op {
			case DesignOpSetText:
				app.Text = *g.text
				app.OldText = oldText
				inv.Op = DesignOpSetText
				inv.Text = oldText
			case DesignOpSetStyle:
				prop := strings.ToLower(strings.TrimSpace(op.Prop))
				app.Prop, app.Value, app.Remove = prop, strings.TrimSpace(op.Value), op.Remove
				app.OldValue = styleOld[prop]
				inv.Op = DesignOpSetStyle
				inv.Prop = prop
				if styleHad[prop] {
					inv.Value = styleOld[prop]
				} else {
					inv.Remove = true
				}
			}
			res.Applied = append(res.Applied, app)
			res.Inverse = append(res.Inverse, inv)
		}
	}
	res.Changed = !bytes.Equal(out, src)
	// data_src 重算：delta 只累加"完全在目标之前结束"的那几次替换。
	for i := range res.Applied {
		sp, err := locate(src, res.Applied[i])
		if err != nil {
			return nil, res, err
		}
		newOff := sp.Start
		for _, d := range deltas {
			if d.start < sp.Start {
				newOff += d.delta
			}
		}
		ds := dataSrcAt(rel, out, newOff)
		res.Applied[i].DataSrc = ds
		res.Inverse[i].DataSrc = ds
	}
	return out, res, nil
}
