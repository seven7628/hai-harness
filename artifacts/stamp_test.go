package artifacts

// stamp_test.go —— stamping 的契约测试（D3-A Slice 0，§17.5 / 实施计划 §3）。
//
// 断言的都是"产品能看见的性质"：
//   - 首次发布：body 内每个元素都拿到合法 nid，head/html 骨架不拿；
//   - 同一份 files + 同一份注册表 → 逐字节相同的输出（版本库幂等判据是内容哈希）；
//   - 改一个文本节点不换任何 nid；改 class 不连累兄弟；
//   - 已有合法 data-nid 原样保留，绝不重编号；
//   - 超限文件原样保留 + 进 Skipped，且**不做墓碑**（"没看见" ≠ "被删了"）；
//   - 除插入的 data-nid 之外字节逐字相同（注释/实体/属性顺序/自闭合风格/行数）；
//   - 删掉的元素被墓碑化，同指纹的新元素拿到新 id（旧引用不会指向新元素）；
//   - 只有 boards/**/*.html|htm 被戳。

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

const (
	// stampRoot 产物根（`artifacts/<name>/`），不是工作区根：`boards/` 在它下面。
	stampRoot = "/ws/artifacts/demo"
	// stampDoc 一份手数过的画板：body 里 3 个元素（div/h1/p），head 里 2 个（meta/title）。
	// 后者是"只戳 body 内元素"的反例，缺了它们这条断言就退化成"数一数有几个 data-nid"。
	stampDoc = `<!DOCTYPE html>
<html>
<head><meta charset="utf-8"><title>Home</title></head>
<body>
  <div class="hero">
    <h1>Hello</h1>
    <p>world &amp; co</p>
  </div>
</body>
</html>
`
)

// nidAttrRe 匹配 stamping 插入的那个属性（剥离用）。只认合法格式：非法值不是我们写的，
// 不该被这条测试"顺手"抹掉。
var nidAttrRe = regexp.MustCompile(` data-nid="n_[0-9a-z]{6}"`)

// ————————————————————————————— 测试辅助 —————————————————————————————

// nidAttrs 按出现顺序返回所有 data-nid 的值。
func nidAttrs(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	z := html.NewTokenizer(bytes.NewReader(b))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return out
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		_, hasAttr := z.TagName()
		for hasAttr {
			k, v, more := z.TagAttr()
			if string(k) == nidAttrName {
				out = append(out, string(v))
			}
			hasAttr = more
		}
	}
}

// parseDoc / findElement / bodyDescendants 用 **DOM 解析**独立实现同一件事：
// 拿被测的 tokenizer 去验证被测的 tokenizer，会把"两边一起错"变成绿灯。
// （取属性值用 export.go 里已有的 attrVal，大小写不敏感。）
func parseDoc(t *testing.T, b []byte) *html.Node {
	t.Helper()
	doc, err := html.Parse(bytes.NewReader(b))
	if err != nil {
		t.Fatalf("html.Parse: %v", err)
	}
	return doc
}

func findElement(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if got := findElement(c, tag); got != nil {
			return got
		}
	}
	return nil
}

// bodyDescendants body 内的全部元素（不含 body 自己），文档顺序。
func bodyDescendants(t *testing.T, b []byte) []*html.Node {
	t.Helper()
	body := findElement(parseDoc(t, b), "body")
	if body == nil {
		t.Fatalf("文档里没有 body:\n%s", b)
	}
	var out []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type != html.ElementNode {
				continue
			}
			out = append(out, c)
			walk(c)
		}
	}
	walk(body)
	return out
}

// ————————————————————————————— 用例 —————————————————————————————

func TestStampAllocatesNIDsOnFirstPublish(t *testing.T) {
	reg := NewNIDRegistry()
	files := map[string][]byte{
		"boards/home.html":    []byte(stampDoc),
		"boards/pricing.html": []byte(`<!DOCTYPE html><html><body><div>pricing</div></body></html>`),
	}
	out, info, err := StampFiles(files, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("StampFiles: %v", err)
	}
	// home 3 个 + pricing 1 个
	if info.Allocated != 4 || info.Reused != 0 || info.Tombstoned != 0 || info.Files != 2 {
		t.Fatalf("计数不对: %+v", info)
	}
	if len(info.Skipped) != 0 {
		t.Fatalf("不该有跳过: %v", info.Skipped)
	}

	home := out["boards/home.html"]
	elems := bodyDescendants(t, home)
	if len(elems) != 3 {
		t.Fatalf("样例应含 3 个 body 元素，实得 %d", len(elems))
	}
	for _, n := range elems {
		if nid := attrVal(n, nidAttrName); !validNID(nid) {
			t.Fatalf("<%s> 的 data-nid %q 不合法", n.Data, nid)
		}
	}

	// html/head/title/meta 是文档骨架，不是设计元素。
	doc := parseDoc(t, home)
	if n := findElement(doc, "html"); n == nil || attrVal(n, nidAttrName) != "" {
		t.Fatalf("<html> 不该有 data-nid")
	}
	head := findElement(doc, "head")
	if head == nil {
		t.Fatal("样例应有 head")
	}
	for _, tag := range []string{"head", "title", "meta"} {
		if n := findElement(doc, tag); n != nil && attrVal(n, nidAttrName) != "" {
			t.Fatalf("<%s> 不该有 data-nid", tag)
		}
	}

	// 注册表：每个 nid 一条，归属文件与版本号都写进去了。
	if len(reg.NIDs) != 4 {
		t.Fatalf("注册表 %d 条，want 4", len(reg.NIDs))
	}
	for nid, rec := range reg.NIDs {
		if !validNID(nid) || rec.File == "" || rec.First != 1 || rec.Last != 1 || rec.Deleted {
			t.Fatalf("%s 的记录不对: %+v", nid, rec)
		}
	}
	for _, nid := range nidAttrs(t, home) {
		if reg.NIDs[nid].File != "boards/home.html" {
			t.Fatalf("%s 的归属文件是 %q", nid, reg.NIDs[nid].File)
		}
	}

	// 纯函数：入参 map 与字节都不被改写。
	if !bytes.Equal(files["boards/home.html"], []byte(stampDoc)) {
		t.Fatal("StampFiles 改了入参的字节")
	}
}

// 两块画板的 body 结构一模一样（模板复制的常见情形）：指纹相同，但 nid 必须不同。
// 结构路径只在一份文档内唯一，所以 lookup 必须按文件限定 —— 共用一个 nid 会让一个
// nid 指向两个位置，画布上的选中会"随机"落到其中一页。
func TestStampSameMarkupGetsDistinctNIDs(t *testing.T) {
	reg := NewNIDRegistry()
	doc := []byte(`<html><body><div class="card"><h2>t</h2></div></body></html>`)
	out, info, err := StampFiles(map[string][]byte{"boards/a.html": doc, "boards/b.html": doc}, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("StampFiles: %v", err)
	}
	if info.Allocated != 4 {
		t.Fatalf("应分配 4 个 nid（2 块 × 2 个元素），实得 %d", info.Allocated)
	}
	a := nidAttrs(t, out["boards/a.html"])
	b := nidAttrs(t, out["boards/b.html"])
	if len(a) != 2 || len(b) != 2 {
		t.Fatalf("nid 数不对: %v / %v", a, b)
	}
	for i := range a {
		if a[i] == b[i] {
			t.Fatalf("第 %d 个元素在两块画板上共用了 nid %s", i, a[i])
		}
		if reg.NIDs[a[i]].File != "boards/a.html" || reg.NIDs[b[i]].File != "boards/b.html" {
			t.Fatalf("归属文件不对: %v", reg.NIDs)
		}
	}
}

func TestStampIsDeterministicForSameInput(t *testing.T) {
	reg := NewNIDRegistry()
	files := map[string][]byte{
		"boards/home.html":  []byte(stampDoc),
		"boards/about.html": []byte(`<html><body><section><h2>a</h2><h2>b</h2></section></body></html>`),
	}
	out1, info1, err := StampFiles(files, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("第一次 StampFiles: %v", err)
	}
	// 第二次：同一份**原始** files + 同一份（已被第一次更新的）注册表。
	out2, info2, err := StampFiles(files, stampRoot, reg, 2, StampOptions{})
	if err != nil {
		t.Fatalf("第二次 StampFiles: %v", err)
	}
	for p := range files {
		if !bytes.Equal(out1[p], out2[p]) {
			t.Fatalf("%s 两次输出不同:\n--- 1 ---\n%s\n--- 2 ---\n%s", p, out1[p], out2[p])
		}
	}
	if info2.Allocated != 0 {
		t.Fatalf("第二次不该分配新 nid（分配了 %d 个）", info2.Allocated)
	}
	if info2.Reused != info1.Allocated {
		t.Fatalf("第二次 Reused=%d，want %d", info2.Reused, info1.Allocated)
	}
	if info2.Tombstoned != 0 {
		t.Fatalf("第二次墓碑了 %d 条，want 0", info2.Tombstoned)
	}
}

func TestStampKeepsNIDsAcrossEdits(t *testing.T) {
	reg := NewNIDRegistry()
	const file = "boards/home.html"
	out1, _, err := StampFiles(map[string][]byte{file: []byte(stampDoc)}, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("第一次 StampFiles: %v", err)
	}
	before := nidAttrs(t, out1[file])
	if len(before) != 3 {
		t.Fatalf("应分配 3 个 nid，实得 %d", len(before))
	}

	// 只改一个文本节点：文本不进指纹，所以没有任何元素该换 id。
	edited := bytes.Replace(out1[file], []byte("Hello"), []byte("Hello, 世界"), 1)
	if bytes.Equal(edited, out1[file]) {
		t.Fatal("测试自身无效：文本没被改")
	}
	out2, info2, err := StampFiles(map[string][]byte{file: edited}, stampRoot, reg, 2, StampOptions{})
	if err != nil {
		t.Fatalf("第二次 StampFiles: %v", err)
	}
	if got := nidAttrs(t, out2[file]); !slices.Equal(got, before) {
		t.Fatalf("文本编辑换了 nid: %v → %v", before, got)
	}
	if info2.Allocated != 0 || info2.Reused != 3 || info2.Tombstoned != 0 {
		t.Fatalf("计数不对: %+v", info2)
	}
}

func TestStampRespectsAuthoredNIDs(t *testing.T) {
	reg := NewNIDRegistry()
	const file = "boards/a.html"
	const doc = `<html><body><div data-nid="n_abc123">a</div><span data-nid="NOPE">b</span></body></html>`
	out, info, err := StampFiles(map[string][]byte{file: []byte(doc)}, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("StampFiles: %v", err)
	}
	got := string(out[file])

	// 合法作者 id：一个字节都不动（不重编号、不追加第二个属性）。
	if !strings.Contains(got, `<div data-nid="n_abc123">a</div>`) {
		t.Fatalf("合法作者 nid 被改动了:\n%s", got)
	}
	// 非法值：只追加（stamping 不改写已有属性），所以源码里会出现两个 data-nid。
	// 已知后果写在这里：浏览器取第一个（非法那个），这个元素在画布上暂时选不中；
	// 下一次 stamp 会读到追加的合法值并认领，所以属性不会无限增长。
	if !regexp.MustCompile(`<span data-nid="NOPE" data-nid="n_[0-9a-z]{6}">`).MatchString(got) {
		t.Fatalf("非法作者 nid 应被追加一个合法值:\n%s", got)
	}
	if n := len(nidAttrs(t, out[file])); n != 3 {
		t.Fatalf("data-nid 数 %d，want 3", n)
	}
	if info.Reused != 1 || info.Allocated != 1 {
		t.Fatalf("计数不对: %+v", info)
	}

	// 作者 id 被收编：不收编的话，下一次 stamp 会把它当"本次未出现"而墓碑化。
	rec, ok := reg.NIDs["n_abc123"]
	if !ok || rec.File != file || rec.Deleted || rec.First != 1 {
		t.Fatalf("n_abc123 没有被收编: %+v (ok=%v)", rec, ok)
	}

	// 再 stamp 一次：非法值那次追加的合法 id 必须被认领，不能再追加一个。
	out2, info2, err := StampFiles(map[string][]byte{file: out[file]}, stampRoot, reg, 2, StampOptions{})
	if err != nil {
		t.Fatalf("第二次 StampFiles: %v", err)
	}
	if !bytes.Equal(out2[file], out[file]) {
		t.Fatalf("第二次 stamp 又改了字节（追加失控）:\n%s", out2[file])
	}
	if info2.Allocated != 0 {
		t.Fatalf("第二次又分配了 %d 个 nid", info2.Allocated)
	}
}

func TestStampStructuralPathIgnoresClassChanges(t *testing.T) {
	// 规则的两半分开断言：class 进**指纹**（属性），不进**路径**（只数同标签兄弟）。
	base := fingerprint("div", [][2]string{{"class", "a"}}, "div[0]")
	if base == fingerprint("div", [][2]string{{"class", "b"}}, "div[0]") {
		t.Fatal("class 是属性，必须进指纹")
	}
	if base != fingerprint("div", [][2]string{{"class", "a"}}, "div[0]") {
		t.Fatal("同 tag/属性/路径的指纹必须相同")
	}
	if fingerprint("div", [][2]string{{"id", "x"}, {"class", "a"}}, "div[0]") !=
		fingerprint("div", [][2]string{{"class", "a"}, {"id", "x"}}, "div[0]") {
		t.Fatal("属性顺序不该改变指纹")
	}
	if fingerprint("div", [][2]string{{"data-nid", "n_abc123"}, {"class", "a"}}, "div[0]") != base {
		t.Fatal("data-nid 不该进指纹（否则换 id → 换指纹 → 再换 id）")
	}

	reg := NewNIDRegistry()
	const file = "boards/home.html"
	v1 := []byte(`<html><body><div class="a">1</div><div class="b">2</div><div class="c">3</div></body></html>`)
	out1, _, err := StampFiles(map[string][]byte{file: v1}, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("第一次 StampFiles: %v", err)
	}
	before := nidAttrs(t, out1[file])
	if len(before) != 3 {
		t.Fatalf("应分配 3 个 nid，实得 %d", len(before))
	}

	// 模拟"模型整份重写了画板、丢了 data-nid"，同时改了第一个元素的 class：
	// 没被改过的兄弟必须靠结构路径拿回原来的 nid —— 路径不看 class，所以不会错位。
	stripped := nidAttrRe.ReplaceAll(out1[file], nil)
	v2 := bytes.Replace(stripped, []byte(`class="a"`), []byte(`class="alpha"`), 1)
	out2, info2, err := StampFiles(map[string][]byte{file: v2}, stampRoot, reg, 2, StampOptions{})
	if err != nil {
		t.Fatalf("第二次 StampFiles: %v", err)
	}
	after := nidAttrs(t, out2[file])
	if len(after) != 3 {
		t.Fatalf("应分配 3 个 nid，实得 %d", len(after))
	}
	if after[1] != before[1] || after[2] != before[2] {
		t.Fatalf("改第一个元素的 class 连累了兄弟: %v → %v", before, after)
	}
	if after[0] == before[0] {
		t.Fatalf("自己改了 class 的元素指纹变了，应拿到新 nid（仍是 %s）", after[0])
	}
	if info2.Allocated != 1 || info2.Reused != 2 {
		t.Fatalf("计数不对: %+v", info2)
	}
}

func TestStampSkipsOversizeFileAndReports(t *testing.T) {
	const file = "boards/a.html"
	threeDivs := []byte(`<html><body><div>1</div><div>2</div><div>3</div></body></html>`)
	twoBoards := map[string][]byte{
		"boards/a.html": []byte(`<html><body><div>a</div></body></html>`),
		"boards/b.html": []byte(`<html><body><div>b</div></body></html>`),
	}

	tests := []struct {
		name        string
		opts        StampOptions
		files       map[string][]byte
		wantSkipped []string
		wantFiles   int
	}{
		{
			name: "超字节上限", opts: StampOptions{MaxFileBytes: 32},
			files: map[string][]byte{file: threeDivs}, wantSkipped: []string{file},
		},
		{
			name: "超元素上限", opts: StampOptions{MaxElements: 2},
			files: map[string][]byte{file: threeDivs}, wantSkipped: []string{file},
		},
		{
			// 排序后只戳前 MaxFiles 个：顺序必须可复现，否则每次 publish 换一批文件。
			name: "超文件数上限", opts: StampOptions{MaxFiles: 1},
			files: twoBoards, wantSkipped: []string{"boards/b.html"}, wantFiles: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewNIDRegistry()
			out, info, err := StampFiles(tc.files, stampRoot, reg, 1, tc.opts)
			if err != nil {
				t.Fatalf("StampFiles: %v", err)
			}
			if !slices.Equal(info.Skipped, tc.wantSkipped) {
				t.Fatalf("Skipped=%v，want %v", info.Skipped, tc.wantSkipped)
			}
			if info.Files != tc.wantFiles {
				t.Fatalf("Files=%d，want %d", info.Files, tc.wantFiles)
			}
			for _, p := range tc.wantSkipped {
				if !bytes.Equal(out[p], tc.files[p]) {
					t.Fatalf("%s 跳过后必须原样保留", p)
				}
				if strings.Contains(string(out[p]), nidAttrName) {
					t.Fatalf("%s 跳过后不该有 data-nid", p)
				}
				for nid, rec := range reg.NIDs {
					if rec.File == p {
						t.Fatalf("跳过的 %s 不该有登记（%s）", p, nid)
					}
				}
			}
		})
	}

	// 已经 stamp 过的文件下一版变成超限：不许墓碑。"没看见"不等于"被删了"，
	// 一次超限把整块画板的 nid 墓碑化是不可逆的损失（那些 id 永远不会再分配）。
	t.Run("跳过的文件不做墓碑", func(t *testing.T) {
		reg := NewNIDRegistry()
		if _, info, err := StampFiles(map[string][]byte{file: threeDivs}, stampRoot, reg, 1, StampOptions{}); err != nil {
			t.Fatalf("第一次 StampFiles: %v", err)
		} else if info.Allocated != 3 {
			t.Fatalf("第一次分配 %d 个 nid，want 3", info.Allocated)
		}
		out, info, err := StampFiles(map[string][]byte{file: threeDivs}, stampRoot, reg, 2, StampOptions{MaxFileBytes: 16})
		if err != nil {
			t.Fatalf("第二次 StampFiles: %v", err)
		}
		if info.Tombstoned != 0 {
			t.Fatalf("跳过的文件墓碑了 %d 条，want 0", info.Tombstoned)
		}
		if !bytes.Equal(out[file], threeDivs) {
			t.Fatal("跳过的文件必须原样保留")
		}
		for nid, rec := range reg.NIDs {
			if rec.Deleted {
				t.Fatalf("%s 被误墓碑化", nid)
			}
		}
	})
}

func TestStampPreservesBytesOutsideInsertedAttrs(t *testing.T) {
	reg := NewNIDRegistry()
	const file = "boards/quirky.html"
	// 每一行都是一个真实的"会被重新序列化改坏"的写法。
	const quirky = "<!DOCTYPE html>\n" +
		"<html>\n" +
		"<head><meta charset=utf-8><title>q</title></head>\n" +
		"<body>\n" +
		"<!-- 注释：不要动我 -->\n" +
		"<div class=hero id=top data-x='1'>\n" +
		"  <span>a &amp; b &lt;c&gt;</span>\n" +
		"  <br/>\n" +
		"  <img src=x />\n" +
		"  <div >tail</div>\n" +
		"</div>\n" +
		"</body>\n" +
		"</html>"

	out, info, err := StampFiles(map[string][]byte{file: []byte(quirky)}, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("StampFiles: %v", err)
	}
	if info.Allocated != 5 {
		t.Fatalf("应戳 5 个元素（div/span/br/img/div），实得 %d", info.Allocated)
	}
	got := string(out[file])

	// 最强的一条：把插入的属性剥掉，必须与输入**逐字节**相同。
	if stripped := nidAttrRe.ReplaceAll(out[file], nil); !bytes.Equal(stripped, []byte(quirky)) {
		t.Fatalf("除插入的 data-nid 之外字节必须相同:\n--- got ---\n%s\n--- want ---\n%s", stripped, quirky)
	}
	// 不插换行：行列映射按源字节算，多一行会让其后所有坐标漂移。
	if strings.Count(got, "\n") != strings.Count(quirky, "\n") {
		t.Fatalf("行数变了: %d != %d", strings.Count(got, "\n"), strings.Count(quirky, "\n"))
	}
	// 具体形态（每条都是一种会被"重新序列化"改坏的写法）。
	for _, want := range []string{
		"<!-- 注释：不要动我 -->",                               // 注释原样
		"a &amp; b &lt;c&gt;",                            // 实体不被解码/重编码
		`<div class=hero id=top data-x='1' data-nid="n_`, // 无引号/单引号风格与属性顺序
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("缺 %q:\n%s", want, got)
		}
	}
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`<br data-nid="n_[0-9a-z]{6}"/>`),         // 自闭合：插在 / 之前
		regexp.MustCompile(`<img src=x data-nid="n_[0-9a-z]{6}" />`), // 插在末尾空白之前
		regexp.MustCompile(`<div data-nid="n_[0-9a-z]{6}" >tail`),    // `<div >` 的空白保留
	} {
		if !re.MatchString(got) {
			t.Fatalf("形态 %s 没保留:\n%s", re, got)
		}
	}
}

func TestStampTombstonesRemovedElements(t *testing.T) {
	reg := NewNIDRegistry()
	const file = "boards/home.html"
	v1 := []byte(`<html><body><div>1</div><div>2</div><div>3</div></body></html>`)
	out1, info1, err := StampFiles(map[string][]byte{file: v1}, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("第一次 StampFiles: %v", err)
	}
	if info1.Allocated != 3 {
		t.Fatalf("第一次分配 %d 个 nid，want 3", info1.Allocated)
	}
	nids := nidAttrs(t, out1[file])
	if len(nids) != 3 {
		t.Fatalf("应分配 3 个 nid，实得 %d", len(nids))
	}
	gone := nids[2]

	// 第 2 版：删掉最后一个元素（删中间那个会让后面的兄弟换路径，那是另一条规则）。
	v2 := []byte(fmt.Sprintf(`<html><body><div data-nid="%s">1</div><div data-nid="%s">2</div></body></html>`, nids[0], nids[1]))
	out2, info2, err := StampFiles(map[string][]byte{file: v2}, stampRoot, reg, 2, StampOptions{})
	if err != nil {
		t.Fatalf("第二次 StampFiles: %v", err)
	}
	if info2.Tombstoned != 1 {
		t.Fatalf("第二次墓碑 %d 条，want 1", info2.Tombstoned)
	}
	if !reg.NIDs[gone].Deleted {
		t.Fatalf("被删元素的 %s 应墓碑化", gone)
	}
	if got := nidAttrs(t, out2[file]); !slices.Equal(got, nids[:2]) {
		t.Fatalf("活着的元素换了 nid: %v → %v", nids[:2], got)
	}

	// 第 3 版：同一位置重新加一个**一模一样**的 div（指纹与墓碑那条相同）。
	// 必须拿到新 id —— 否则"上一版引用了 n_xxx"会悄悄指向一个新建元素。
	v3 := []byte(fmt.Sprintf(`<html><body><div data-nid="%s">1</div><div data-nid="%s">2</div><div>3</div></body></html>`, nids[0], nids[1]))
	out3, info3, err := StampFiles(map[string][]byte{file: v3}, stampRoot, reg, 3, StampOptions{})
	if err != nil {
		t.Fatalf("第三次 StampFiles: %v", err)
	}
	if info3.Allocated != 1 || info3.Reused != 2 {
		t.Fatalf("计数不对: %+v", info3)
	}
	fresh := nidAttrs(t, out3[file])
	if len(fresh) != 3 {
		t.Fatalf("应分配 3 个 nid，实得 %d", len(fresh))
	}
	if fresh[2] == gone {
		t.Fatalf("墓碑化的 %s 被重新分配（旧引用会指向新元素）", gone)
	}
	if !reg.NIDs[gone].Deleted {
		t.Fatalf("%s 被复活了", gone)
	}
	if reg.NIDs[fresh[2]].FP != reg.NIDs[gone].FP {
		t.Fatalf("测试前提失效：新元素的指纹应与被删元素相同（%s vs %s）",
			reg.NIDs[fresh[2]].FP, reg.NIDs[gone].FP)
	}
}

func TestStampOnlyBoardFiles(t *testing.T) {
	reg := NewNIDRegistry()
	files := map[string][]byte{
		"index.html":              []byte(`<html><body><div>root</div></body></html>`),
		"boards/home.html":        []byte(`<html><body><div>home</div></body></html>`),
		"boards/nested/extra.htm": []byte(`<html><body><div>extra</div></body></html>`),
		"boards/tokens.css":       []byte(`body{color:red}`),
		"boards/notes.txt":        []byte(`not html`),
	}
	out, info, err := StampFiles(files, stampRoot, reg, 1, StampOptions{})
	if err != nil {
		t.Fatalf("StampFiles: %v", err)
	}
	if info.Files != 2 {
		t.Fatalf("Files=%d，want 2（boards/home.html + boards/nested/extra.htm）", info.Files)
	}
	for _, p := range []string{"index.html", "boards/tokens.css", "boards/notes.txt"} {
		if !bytes.Equal(out[p], files[p]) {
			t.Fatalf("%s 不是画板，不该被改", p)
		}
	}
	for _, p := range []string{"boards/home.html", "boards/nested/extra.htm"} {
		if n := len(nidAttrs(t, out[p])); n != 1 {
			t.Fatalf("%s 应戳 1 个元素，实得 %d", p, n)
		}
	}

	tests := []struct {
		p, root string
		want    bool
	}{
		{"boards/home.html", stampRoot, true},
		{stampRoot + "/boards/home.html", stampRoot, true},
		{"boards/nested/extra.HTM", stampRoot, true},
		{"boards/home.xhtml", stampRoot, false},
		{"boards/home.html.bak", stampRoot, false},
		{"boards/tokens.css", stampRoot, false},
		{"index.html", stampRoot, false},
		{"boards/../index.html", stampRoot, false},
		{"../boards/home.html", stampRoot, false},
		{stampRoot + "/index.html", stampRoot, false},
		{"/other/boards/home.html", stampRoot, false},
		{"", stampRoot, false},
	}
	for _, tc := range tests {
		if got := isBoardFile(tc.p, tc.root); got != tc.want {
			t.Fatalf("isBoardFile(%q, %q) = %v，want %v", tc.p, tc.root, got, tc.want)
		}
	}
}

func TestStampRequiresRegistry(t *testing.T) {
	files := map[string][]byte{"boards/home.html": []byte(stampDoc)}
	if _, _, err := StampFiles(files, stampRoot, nil, 1, StampOptions{}); err == nil {
		t.Fatal("nil 注册表必须报错（空注册表会让墓碑与指纹静默失效）")
	}
	// 版本号是 First/Last 的来源，0/负数会让墓碑的"旧版本重放"保护失效。
	if _, _, err := StampFiles(files, stampRoot, NewNIDRegistry(), 0, StampOptions{}); err == nil {
		t.Fatal("version < 1 必须报错")
	}
}
