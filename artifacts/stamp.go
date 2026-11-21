package artifacts

// stamp.go —— Design type 的 stamping（D3-A Slice 0，§17.5 / 实施计划 §3）。
//
// 做什么：给每块画板（`boards/**/*.html|htm`）的**每个 body 内元素**补一个稳定的
// `data-nid`，并把 nid ↔ 指纹 的对应关系记进注册表（nid.go）。
//
// 六条纪律（改这个文件前先读）：
//  1. **字节保真**：只走 `html.Tokenizer` + `withAttr`，**只追加**一个属性。不重新
//     序列化、不插换行、不动引号/属性顺序/注释/实体/自闭合写法。理由不是洁癖：版本库
//     的幂等判据是内容哈希（§5.5），多一个字节就是"内容变了"，会凭空多出版本；而行列
//     映射（§14.1）按源字节算，插一个换行会让其后所有坐标漂移。
//  2. **只戳 body 内元素**：`<html>/<head>/<title>/<meta>` 是文档骨架，不是设计元素。
//     给它们发 nid 只会让画布上出现"选不中但能选到"的幽灵条目。
//  3. **已有合法 `data-nid` 一律尊重**，绝不重编号；已墓碑化的 id 绝不复活（nid.go）。
//  4. **确定性**：同一份 files + 同一份注册表 → 逐字节相同的输出。分配顺序因此必须
//     只依赖"排序后的文件列表 + 文档顺序"，不能依赖 map 迭代顺序。
//  5. **上限内才做**：单文件 2MB / 2000 元素 / 200 文件。超限的文件**原样保留**并进
//     `StampInfo.Skipped`；跳过不等于删除，所以**不给它做墓碑**（见 nid.go tombstoneFile）。
//  6. **不碰版本库**：本文件是纯函数（输入 files + 注册表，输出新 files + 计数），
//     落盘/发布顺序由 Slice 1 的 PublishStamped 决定（§3）。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

const (
	// nidAttrName stamping 写的属性名。固定是契约（inspector.js / selection.go /
	// export.go 的剥离表都按这个字符串认），改名等于让画布上所有选区失效。
	nidAttrName = "data-nid"

	// 默认上限（计划 §3）。0 值 = 用默认值：调用方只想改其中一项时不必把三项都写出来。
	stampMaxFileBytes = 2 << 20 // 2MB
	stampMaxElements  = 2000
	stampMaxFiles     = 200
)

// ErrNoNIDRegistry StampFiles 收到 nil 注册表。
//
// 为什么 nil 是错误而不是"内部建一个空的"：空注册表 = 没有墓碑、没有指纹，等于把
// "删掉的 id 永不复用"这条保证当场作废。调用方必须显式给出它读到的（或新建的）注册表。
var ErrNoNIDRegistry = errors.New("artifacts: stamping needs a NID registry")

// StampOptions stamping 的上限（0 值取默认）。
type StampOptions struct {
	MaxFileBytes int // 单文件字节上限
	MaxElements  int // 单文件 body 内元素上限
	MaxFiles     int // 单次 stamp 的文件数上限
}

// withDefaults 补齐 0 值。负数也按默认处理：调用方算出来的 `-1` 不该变成"什么都跳过"。
func (o StampOptions) withDefaults() StampOptions {
	if o.MaxFileBytes <= 0 {
		o.MaxFileBytes = stampMaxFileBytes
	}
	if o.MaxElements <= 0 {
		o.MaxElements = stampMaxElements
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = stampMaxFiles
	}
	return o
}

// StampInfo 一次 stamping 的计数（进 `ArtifactVersion.Stamp`，§2）。
//
// Reused 包含两种"没变"：源码里本来就有的合法 nid（模型写的），和上一版分配过、
// 这次按指纹找回的。两者对用户是同一件事 —— 这个元素还是原来那个。
//
// Skipped 初始化成**空切片**而不是 nil：它要进 JSON，`null` 与 `[]` 对前端是两种类型
// （§4 的 lint 输出同样定过这条：空数组不是 null）。
type StampInfo struct {
	Allocated  int      `json:"allocated"`
	Reused     int      `json:"reused"`
	Tombstoned int      `json:"tombstoned"`
	Skipped    []string `json:"skipped"`
	Files      int      `json:"files"`
}

// StampFiles 给 `files` 里的画板补 `data-nid`，返回**新的** map 与计数。
//
// 参数：
//   - files：产物内相对 posix 路径 → 原始字节（绝对路径也接受，见 isBoardFile）；
//   - root：**产物根**（`artifacts/<name>/` 那一层，不是工作区根）—— `boards/` 在它下面；
//   - reg：注册表（nil → ErrNoNIDRegistry）。本函数**就地**更新它（分配/收编/墓碑），
//     是否落盘由调用方决定；
//   - version：本次发布的版本号，写进 NIDRecord.First/Last。
//
// 返回的 map 是**新 map**（不改调用方的 map）：纯函数的边界。非画板文件与超限文件在
// 返回 map 里是原始字节（同一个 slice），未改动的文件不会被复制。
func StampFiles(files map[string][]byte, root string, reg *NIDRegistry, version int, opts StampOptions) (map[string][]byte, StampInfo, error) {
	if reg == nil {
		return nil, StampInfo{}, ErrNoNIDRegistry
	}
	if version < 1 {
		// First/Last 是版本号，0/负数会让"用旧版本重放"的墓碑保护（tombstoneFile）失效。
		return nil, StampInfo{}, fmt.Errorf("artifacts: stamp version must be >= 1, got %d", version)
	}
	opts = opts.withDefaults()
	reg.ensure()

	out := make(map[string][]byte, len(files))
	for p, b := range files {
		out[p] = b
	}
	info := StampInfo{Skipped: []string{}}

	// 排序后再处理：nid 的分配顺序 = 文件顺序 × 文档顺序，两者都必须可复现，
	// 否则"同一份输入两次 publish"会分配出两组不同的 id。
	boards := make([]string, 0, len(files))
	for p := range files {
		if isBoardFile(p, root) {
			boards = append(boards, p)
		}
	}
	sort.Strings(boards)

	for _, p := range boards {
		if info.Files >= opts.MaxFiles {
			info.Skipped = append(info.Skipped, p)
			continue
		}
		src := files[p]
		if len(src) > opts.MaxFileBytes {
			info.Skipped = append(info.Skipped, p)
			continue
		}
		// 元素数要在**分配之前**数：先分配再发现超限的话，注册表里会多出一批
		// "属于一个没被写出的文件"的登记，下一次 stamp 会把它们全部墓碑化。
		if countBodyElements(src) > opts.MaxElements {
			info.Skipped = append(info.Skipped, p)
			continue
		}

		seen := make(map[string]bool, 16)
		out[p] = stampBodyElements(src, p, reg, version, &info, seen)
		info.Files++
		// 只有真正扫过的文件才做墓碑：跳过 = 没看过内容，"没看见"不等于"被删了"。
		info.Tombstoned += reg.tombstoneFile(p, seen, version)
	}
	return out, info, nil
}

// stampBodyElements 一份文件的 stamping：逐 token 抄字节，只在需要的地方追加属性。
func stampBodyElements(src []byte, file string, reg *NIDRegistry, version int, info *StampInfo, seen map[string]bool) []byte {
	var buf bytes.Buffer
	// 先给一点余量（一个 data-nid 属性约 22 字节）；元素多时 bytes.Buffer 按倍数扩容，
	// 总代价仍是摊销 O(n)，所以这里不需要精确预估。
	buf.Grow(len(src) + 64)
	w := newHTMLWalker(src)

	for {
		tok, ok := w.next()
		if !ok {
			break
		}
		if !tok.isElement {
			buf.Write(tok.raw)
			continue
		}
		fp := fingerprint(tok.tag, tok.attrs, tok.path)

		// ① 源码里已有合法 data-nid：认领，字节一个都不动（不重编号、不重复追加）。
		if validNID(tok.nid) {
			if _, ok := reg.adopt(tok.nid, fp, file, version); ok {
				seen[tok.nid] = true
				info.Reused++
				buf.Write(tok.raw)
				continue
			}
			// 墓碑化 / 跨文件重号：adopt 拒绝。**字节保真优先** —— 我们不改写已有属性，
			// 也不追加第二个 data-nid（那会让浏览器取第一个、源码里出现两个同名字段）。
			// 这个元素本次没有可用身份，如实不计入 Reused/Allocated；L5 那类 lint 会报出来。
			buf.Write(tok.raw)
			continue
		}

		// ② 没有 nid：先按指纹找上一版那个元素，找不到才分配。
		nid, found := reg.lookup(fp, file)
		if found {
			info.Reused++
		} else {
			nid = reg.allocate(fp, file, version)
			info.Allocated++
		}
		seen[nid] = true
		buf.Write(withAttr(tok.raw, nidAttrName, nid))
	}
	// 尾部（含 tokenizer 未消费的残片）原样带出：绝不丢字节。
	buf.Write(src[w.consumed:])
	return buf.Bytes()
}

// fingerprint 元素指纹：`sha256(tag \x00 sorted(k=v) \x00 structuralPath)[:16]`。
//
// 三部分各自的作用：
//   - tag：`<div>` 换成 `<span>` 是不同元素；
//   - 属性集合（去掉 data-nid、排序）：`id`/`class`/`href` 是"这是哪个元素"的实质信息；
//     排序是为了"属性顺序变了不算变"——模型重排属性不该换 id；
//   - structuralPath：属性完全相同的兄弟只能靠位置区分。
//
// 属性值用 tokenizer **解码后**的值（`&amp;` → `&`）：同一份 DOM 换个实体写法还是
// 同一个元素。截断到 16 hex（64 bit）：碰撞面是单个产物的千级元素，而 64 位十六进制
// 的指纹会让 nid.json 变成一份没人愿意读的大文件。
func fingerprint(tag string, attrs [][2]string, structuralPath string) string {
	pairs := make([]string, 0, len(attrs))
	for _, kv := range attrs {
		if kv[0] == nidAttrName {
			continue // 身份本身不进指纹：否则"换 id → 换指纹 → 再换 id"
		}
		pairs = append(pairs, kv[0]+"="+kv[1])
	}
	sort.Strings(pairs)
	sum := sha256.Sum256([]byte(strings.ToLower(tag) + "\x00" + strings.Join(pairs, "\x00") + "\x00" + structuralPath))
	return hex.EncodeToString(sum[:])[:16]
}

// isBoardFile 判断一个文件是不是画板：在 `root/boards/` 之下（可再嵌套），扩展名
// `.html`/`.htm`（大小写不敏感）。
//
// root 是**产物根**（`artifacts/<name>/`）：真实布局是 `artifacts/<name>/boards/home.html`，
// 而 stamping 的输入键是产物内相对路径（`boards/home.html`），两者都要能判。
//
// 为什么只认 `boards/`：产物根下的 `index.html` 是设计稿的入口页（可能是导航/封面），
// 它不是画板；给它发 nid 会让画布上多出一块"其实是入口"的板子。
func isBoardFile(p, root string) bool {
	if p == "" {
		return false
	}
	rel := filepath.ToSlash(p)
	if filepath.IsAbs(p) {
		r, err := filepath.Rel(root, p)
		if err != nil {
			return false // 相对根/绝对路径混着传：判不了，如实说"不是"
		}
		rel = filepath.ToSlash(r)
	} else if root != "" && !filepath.IsAbs(root) {
		// 相对键 + 相对根：调用方（版本库）给的是**工作区相对**路径，根是它前面那一段
		// （`artifacts/demo/boards/home.html` + `artifacts/demo`）。Slice 0 的调用方给的是
		// "产物内相对"路径 + 绝对根，走不到这里 —— 两种坐标系都要认，否则 store 侧
		// 一块画板都戳不到（isBoardFile 恒 false，stamp 静默变成空操作）。
		r := filepath.ToSlash(filepath.Clean(root))
		if r != "." && r != "" && strings.HasPrefix(rel, r+"/") {
			rel = rel[len(r)+1:]
		}
	}
	rel = path.Clean(rel) // `./boards/x.html` → `boards/x.html`
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return false
	}
	if !strings.HasPrefix(rel, "boards/") {
		return false
	}
	switch strings.ToLower(path.Ext(rel)) {
	case ".html", ".htm":
		return true
	}
	return false
}

// ————————————————————————— token 遍历与结构路径 —————————————————————————

// htmlWalker tokenizer 之上的一层：给出"这个 token 是不是该拿 nid 的元素、它的结构
// 路径是什么"。两遍扫描（计数 / 打戳）共用它，保证"什么算元素"只有一处定义 ——
// 分两处写的话，上限判定和真正打戳的集合会悄悄错位（比如一处算上 body、一处不算）。
type htmlWalker struct {
	z        *html.Tokenizer
	consumed int
	stack    []nidFrame
	inBody   bool
}

// nidFrame 结构路径的一层：这个元素的孩子按标签名各自计数。
type nidFrame struct {
	tag    string
	path   string
	counts map[string]int
}

// walkToken 一个 token 的视图。
type walkToken struct {
	tt        html.TokenType
	raw       []byte // tokenizer 的原始字节（抄进输出用）
	start     int    // token 起始字节偏移（算行列用）
	tag       string // 小写标签名
	attrs     [][2]string
	nid       string // 源码里已有的 data-nid（可能非法；由调用方校验）
	path      string // 结构路径（只有 body 内元素有）
	isElement bool   // 该拿 nid 的元素
}

func newHTMLWalker(src []byte) *htmlWalker {
	return &htmlWalker{z: html.NewTokenizer(bytes.NewReader(src))}
}

// next 下一个 token；false 表示结束（此后 w.consumed 之后的字节是未消费的尾部）。
func (w *htmlWalker) next() (walkToken, bool) {
	tt := w.z.Next()
	if tt == html.ErrorToken {
		return walkToken{}, false
	}
	raw := w.z.Raw()
	tok := walkToken{tt: tt, raw: raw, start: w.consumed}
	// 先记起始偏移再消费：反过来就是整份行列偏 1（与 htmlutil.go 的注入器同一条坑）。
	// 用 start 反推而不是 `+= len(raw)`：这条等式一旦不成立，就说明 token 偏移已经漂了，
	// 而漂了的偏移会让 nidmap 的 line/col 全部指错位置。
	w.consumed = tok.start + len(raw)

	switch tt {
	case html.StartTagToken, html.SelfClosingTagToken:
		name, hasAttr := w.z.TagName()
		tag := strings.ToLower(string(name))
		attrs := make([][2]string, 0, 8)
		nid := ""
		for hasAttr {
			k, v, more := w.z.TagAttr()
			key := strings.ToLower(string(k))
			if key == nidAttrName {
				// 取第一个**合法**值（浏览器的 getAttribute 取第一个属性，而源码里我们
				// 追加的合法值总是在已有值之后）。都不合法时留第一个原文，仅用于诊断。
				//
				// 这条规则同时保证"追加不会失控"：一个 `<span data-nid="NOPE">` 被追加成
				// `<span data-nid="NOPE" data-nid="n_xxxxxx">` 之后，下一次 stamp 读到的是
				// 合法那个，于是认领、不再追加。
				if validNID(string(v)) || nid == "" {
					nid = string(v)
				}
				hasAttr = more
				continue
			}
			attrs = append(attrs, [2]string{key, string(v)})
			hasAttr = more
		}
		tok.tag, tok.attrs, tok.nid = tag, attrs, nid

		if tt == html.StartTagToken && tag == "body" {
			// body 本身不打戳：它是文档容器，不是设计元素（也给 nidmap 省一条永远不变的记录）。
			w.inBody = true
			w.stack = w.stack[:0]
			w.stack = append(w.stack, nidFrame{tag: "body", counts: map[string]int{}})
			return tok, true
		}
		if !w.inBody {
			return tok, true // html/head/title/meta…：文档骨架，不发 nid
		}
		tok.path = w.childPath(tag)
		tok.isElement = true
		// 自闭合与 void 元素不进栈：`<br>` 若进栈，它后面所有兄弟都会变成它的孩子，
		// 于是"在段落里插一个 <br>"会重排后面整段元素的路径。
		if tt == html.StartTagToken && !isVoidElement(tag) {
			w.stack = append(w.stack, nidFrame{tag: tag, path: tok.path, counts: map[string]int{}})
		}
	case html.EndTagToken:
		name, _ := w.z.TagName()
		tag := strings.ToLower(string(name))
		tok.tag = tag
		if tag == "body" {
			w.inBody = false
			w.stack = w.stack[:0]
			return tok, true
		}
		if w.inBody {
			w.popTo(tag)
		}
	}
	return tok, true
}

// childPath 结构路径：从 `<body>` 起，只用**同标签兄弟序号**（§17.5 第 2 条）。
//
// 格式：`div[0]/p[1]/span[0]`，第一段是 body 的直接孩子（body 自己不出现在路径里：
// 每份文档只有一个 body，写进去只是让所有路径多一个固定前缀）。
//
// 为什么忽略 class：class 是设计稿里最常被改的东西（换主题、加状态）。路径里带上
// class，改一个 div 的 class 就会让它后面所有兄弟的路径整体错位，于是它们的 nid 全部
// 重新分配 —— 用户看到的是"改了个颜色，选中全丢了"。class 仍然进**指纹**（它是属性），
// 所以真换了 class 的那个元素自己会换指纹，但它不连累别人。
func (w *htmlWalker) childPath(tag string) string {
	parent := &w.stack[len(w.stack)-1]
	idx := parent.counts[tag]
	parent.counts[tag] = idx + 1
	seg := tag + "[" + strconv.Itoa(idx) + "]"
	if parent.path == "" {
		return seg
	}
	return parent.path + "/" + seg
}

// popTo 处理结束标签。tokenizer 不是树构建器：`<p>a<p>b` 不会自动闭合，`</div>` 也
// 可能关掉一个从没打开过的标签。规则是"栈里能对上就弹到它，对不上就当没看见" ——
// 宁可让路径退化成平铺，也不要因为一个野结束标签清空整栈（那会让后面所有元素都变成
// 顶层元素，nid 大面积重排）。
//
// 已知取舍：`<p>`/`<li>` 的隐式闭合不做（那需要一张 HTML 自动闭合表）。隐式闭合的
// 文档里，第二个 `<li>` 的路径会是 `li[0]/li[0]` 而不是 `li[1]`。它仍然是确定的、
// 稳定的 —— 只有"在同一个列表里插入元素"时才会让后面的兄弟换 nid。
func (w *htmlWalker) popTo(tag string) {
	for i := len(w.stack) - 1; i >= 0; i-- {
		if w.stack[i].tag == tag {
			w.stack = w.stack[:i]
			return
		}
	}
}

// isVoidElement HTML 的空元素（永远没有结束标签）。列表来自 HTML 规范，只收会影响
// 结构路径的那些常见标签；漏一个的后果是"它后面的兄弟变成它的孩子"，所以宁全勿缺。
func isVoidElement(tag string) bool {
	switch tag {
	case "area", "base", "br", "col", "embed", "hr", "img", "input",
		"link", "meta", "param", "source", "track", "wbr":
		return true
	}
	return false
}

// countBodyElements 数一份文档 body 内的元素个数（与 stampBodyElements 用同一套判定）。
func countBodyElements(src []byte) int {
	w := newHTMLWalker(src)
	n := 0
	for {
		tok, ok := w.next()
		if !ok {
			return n
		}
		if tok.isElement {
			n++
		}
	}
}
