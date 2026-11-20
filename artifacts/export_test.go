package artifacts_test

// export_test.go X1：导出（HTML / Markdown / ZIP）的行为契约。
//
// 两组数据源是刻意的：
//   - fake FileSource：构造"超大/缺失/注入"这些真实版本库里很难造出来的边界；
//   - 真实 Store：钉住"导出只读版本快照"（改了产物区，导出仍是旧版本的内容）。

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/seven7628/hai-harness/artifacts"
)

// ——————————————————————————— fixtures ———————————————————

// fakeSource 纯内存版本库：rel → 字节。
type fakeSource struct {
	files map[string][]byte
	err   error
	fail  string // 指定某个 rel 读取失败
}

func (f *fakeSource) ReadVersionFile(id artifacts.ArtifactID, version int, rel string) ([]byte, error) {
	if f.err != nil {
		return nil, f.err
	}
	if rel == f.fail {
		return nil, errors.New("fake: read failed")
	}
	b, ok := f.files[rel]
	if !ok {
		return nil, fmt.Errorf("fake: %s is not in the snapshot", rel)
	}
	return append([]byte(nil), b...), nil
}

const fixtureID = artifacts.ArtifactID("art_0123abcd")

// fixture 用字符串内容造一个版本，并把同样的内容放进 fakeSource。
func fixture(t *testing.T, entry, typ, title string, files map[string]string) (artifacts.Artifact, artifacts.ArtifactVersion, *fakeSource) {
	t.Helper()
	raw := make(map[string][]byte, len(files))
	for rel, content := range files {
		raw[rel] = []byte(content)
	}
	return fixtureBytes(t, entry, typ, title, raw)
}

func fixtureBytes(t *testing.T, entry, typ, title string, raw map[string][]byte) (artifacts.Artifact, artifacts.ArtifactVersion, *fakeSource) {
	t.Helper()
	hashes := make(map[string]string, len(raw))
	src := &fakeSource{files: raw}
	for rel, b := range raw {
		hashes[rel] = contentHash(b)
	}
	ver := artifacts.ArtifactVersion{
		ArtifactID: fixtureID,
		Version:    2,
		VersionID:  artifacts.VersionID(hashes),
		Entry:      entry,
		Files:      hashes,
		Kind:       artifacts.KindSnapshot,
	}
	art := artifacts.Artifact{
		ID:        fixtureID,
		WSKey:     "ws_export",
		Title:     title,
		Entry:     entry,
		Type:      typ,
		Latest:    ver.Version,
		FileCount: len(hashes),
	}
	return art, ver, src
}

func contentHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// htmlFixture 一份"被预览宿主注入过"的页面：base、data-src/data-nid、__inspector。
func htmlFixture() map[string]string {
	return map[string]string{
		"artifacts/demo/index.html": `<!doctype html>
<html><head>
<base href="/preview/">
<link rel="stylesheet" href="style.css">
<script src="/__inspector.js?v=7"></script>
<script src="app.js"></script>
<style>body{background:url(bg.png)}</style>
</head>
<body>
<div data-src="artifacts/demo/index.html" data-nid="n_ab12cd" style="background:url(bg.png)">
<img src="logo.png" data-nid="n_zz99zz" alt="logo">
</div>
</body></html>`,
		"artifacts/demo/style.css": "h1{color:#333;background:url(bg.png)}",
		"artifacts/demo/app.js":    `console.log("ok");`,
		"artifacts/demo/logo.png":  "PNG-LOGO",
		"artifacts/demo/bg.png":    "PNG-BG",
	}
}

// ——————————————————————————— HTML ———————————————————

func TestExportHTMLInlinesLocalAssetsAndStripsInjection(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "Demo 页面", htmlFixture())
	dst := filepath.Join(t.TempDir(), "out.html")

	res, err := artifacts.ExportHTML(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportHTML: %v", err)
	}
	if res.Path != dst || !filepath.IsAbs(res.Path) {
		t.Fatalf("Path = %q, want absolute %q", res.Path, dst)
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	if res.Bytes != int64(len(b)) || res.Bytes == 0 {
		t.Fatalf("Bytes = %d, file = %d", res.Bytes, len(b))
	}
	got := string(b)

	// 约束 2：注入痕迹一个都不能留。
	for _, banned := range []string{"data-src", "data-nid", "__inspector", "<base"} {
		if strings.Contains(got, banned) {
			t.Errorf("exported html still contains %q:\n%s", banned, got)
		}
	}
	// 资源已内联：CSS/JS 变成内联节点，图片变成 data URL。
	for _, want := range []string{
		"h1{color:#333",
		`console.log("ok")`,
		"data:image/png;base64,",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("exported html missing %q:\n%s", want, got)
		}
	}
	for _, gone := range []string{`src="app.js"`, `href="style.css"`, `src="logo.png"`} {
		if strings.Contains(got, gone) {
			t.Errorf("exported html still references %q:\n%s", gone, got)
		}
	}
	// 外链 CSS 变 <style>，页面自带的 <style> 保留 → 两个 style 元素。
	if n := strings.Count(got, "<style"); n != 2 {
		t.Errorf("style elements = %d, want 2:\n%s", n, got)
	}
	// CSS 与 style 属性里的 url(...) 也必须内联（本夹具全为本地小图；
	// style 属性里的引号会被 HTML 转义成 &#34;，所以只数 url( 本身）。
	if n := strings.Count(got, "url("); n != 3 {
		t.Errorf("inlined css urls = %d, want 3:\n%s", n, got)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings = %v, want none (all references are local and small)", res.Warnings)
	}
}

func TestExportHTMLDegradesOversizeImageAndMissingAsset(t *testing.T) {
	big := bytes.Repeat([]byte("x"), 513*1024)
	files := map[string][]byte{
		"artifacts/demo/index.html": []byte(`<img src="big.png" alt="b"><link rel="stylesheet" href="gone.css">`),
		"artifacts/demo/big.png":    big,
	}
	art, ver, src := fixtureBytes(t, "artifacts/demo/index.html", artifacts.TypeHTML, "big", files)
	dst := filepath.Join(t.TempDir(), "out.html")

	res, err := artifacts.ExportHTML(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportHTML: %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	got := string(b)
	if !strings.Contains(got, `src="big.png"`) {
		t.Errorf("oversize image should keep its relative reference:\n%s", got)
	}
	if !strings.Contains(got, `href="gone.css"`) {
		t.Errorf("missing stylesheet should keep its reference:\n%s", got)
	}
	joined := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joined, "512KB") {
		t.Errorf("warnings should mention the 512KB inlining limit: %v", res.Warnings)
	}
	if !strings.Contains(joined, "gone.css") {
		t.Errorf("warnings should mention the missing stylesheet: %v", res.Warnings)
	}
}

func TestExportHTMLTooLargeSource(t *testing.T) {
	huge := make([]byte, (50<<20)+1)
	files := map[string][]byte{"artifacts/demo/index.html": huge}
	art, ver, src := fixtureBytes(t, "artifacts/demo/index.html", artifacts.TypeHTML, "huge", files)
	dst := filepath.Join(t.TempDir(), "out.html")

	if _, err := artifacts.ExportHTML(src, art, ver, dst); !errors.Is(err, artifacts.ErrTooLarge) {
		t.Fatalf("ExportHTML error = %v, want ErrTooLarge", err)
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("failed export left a half-written file at %s", dst)
	}
}

func TestExportHTMLEntryNotInSnapshotIsCorrupt(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "x", map[string]string{
		"artifacts/demo/other.html": "<h1>x</h1>",
	})
	if _, err := artifacts.ExportHTML(src, art, ver, filepath.Join(t.TempDir(), "o.html")); !errors.Is(err, artifacts.ErrVersionCorrupt) {
		t.Fatalf("error = %v, want ErrVersionCorrupt", err)
	}
}

// ——————————————————————————— ZIP ———————————————————

func TestExportZipEntriesEqualVersionFiles(t *testing.T) {
	files := map[string]string{
		"artifacts/demo/index.html":   "<h1>hi</h1>",
		"artifacts/demo/style.css":    "h1{}",
		"artifacts/demo/sub/app.js":   "1;",
		"artifacts/other/outside.txt": "outside", // 入口目录之外：保留工作区相对路径
	}
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "demo", files)
	dst := filepath.Join(t.TempDir(), "demo.zip")

	res, err := artifacts.ExportZip(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	if res.Bytes <= 0 {
		t.Fatalf("Bytes = %d, want > 0", res.Bytes)
	}
	zr, err := zip.OpenReader(dst)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	if len(zr.File) != len(ver.Files) {
		t.Fatalf("zip entries = %d, want %d (= len(ver.Files))", len(zr.File), len(ver.Files))
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %s: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read entry %s: %v", f.Name, err)
		}
		got[f.Name] = string(b)
	}
	want := map[string]string{
		"index.html":                  "<h1>hi</h1>",
		"style.css":                   "h1{}",
		"sub/app.js":                  "1;",
		"artifacts/other/outside.txt": "outside",
	}
	for name, content := range want {
		if got[name] != content {
			t.Errorf("zip entry %q = %q, want %q (entries: %v)", name, got[name], content, keysOf(got))
		}
	}
}

// ——————————————————————————— Markdown ———————————————————

func TestExportMarkdownEntryCopiesImagesAndRewritesRefs(t *testing.T) {
	files := map[string]string{
		"artifacts/post/post.md":      "# 标题\n\n![logo](img/logo.png)\n\n<img src=\"img/logo.png\" alt=\"again\">\n",
		"artifacts/post/img/logo.png": "PNG-LOGO",
	}
	art, ver, src := fixture(t, "artifacts/post/post.md", artifacts.TypeMarkdown, "镜像", files)
	dst := filepath.Join(t.TempDir(), "doc.md")

	res, err := artifacts.ExportMarkdown(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportMarkdown: %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read md: %v", err)
	}
	got := string(b)
	if !strings.HasPrefix(got, "# 标题") {
		t.Errorf("markdown entry must be copied verbatim, got:\n%s", got)
	}
	if !strings.Contains(got, "![logo](doc_assets/logo.png)") {
		t.Errorf("markdown image ref not rewritten:\n%s", got)
	}
	if !strings.Contains(got, `src="doc_assets/logo.png"`) {
		t.Errorf("inline html img not rewritten:\n%s", got)
	}
	copied, err := os.ReadFile(filepath.Join(filepath.Dir(dst), "doc_assets", "logo.png"))
	if err != nil {
		t.Fatalf("asset not copied: %v", err)
	}
	if string(copied) != "PNG-LOGO" {
		t.Errorf("copied asset = %q", copied)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings = %v, want none (lossless copy)", res.Warnings)
	}
}

func TestExportMarkdownFromHTMLIsLossyAndWarns(t *testing.T) {
	files := map[string]string{
		"artifacts/demo/index.html": `<html><head><style>h1{color:red}</style></head><body>
<h1>标题</h1><p>正文 <a href="https://example.com">链接</a></p>
<ul><li>一</li><li>二</li></ul>
<img src="pic.png" alt="图">
<script>var x = 1;</script></body></html>`,
		"artifacts/demo/pic.png": "PNG-PIC",
	}
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "页面", files)
	dst := filepath.Join(t.TempDir(), "page.md")

	res, err := artifacts.ExportMarkdown(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportMarkdown: %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read md: %v", err)
	}
	got := string(b)
	for _, want := range []string{"# 标题", "[链接](https://example.com)", "- 一", "![图](page_assets/pic.png)"} {
		if !strings.Contains(got, want) {
			t.Errorf("converted markdown missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "var x") || strings.Contains(got, "color:red") {
		t.Errorf("script/style must not leak into markdown:\n%s", got)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("lossy HTML→Markdown must return warnings")
	}
	if joined := strings.Join(res.Warnings, "\n"); !strings.Contains(joined, "有损转换") {
		t.Fatalf("warnings = %v, want a 有损转换 note", res.Warnings)
	}
}

func TestExportMarkdownDesignUnsupported(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/board/index.html", artifacts.TypeDesign, "画板", map[string]string{
		"artifacts/board/index.html": "<div></div>",
	})
	if _, err := artifacts.ExportMarkdown(src, art, ver, filepath.Join(t.TempDir(), "b.md")); !errors.Is(err, artifacts.ErrUnsupported) {
		t.Fatalf("error = %v, want ErrUnsupported", err)
	}
}

// ——————————————————————————— 文件名 ———————————————————

func TestExportFileNameSanitizesTitle(t *testing.T) {
	art, ver, _ := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML,
		`a/b\c:d*e?f"g<h>i|j`, map[string]string{"artifacts/demo/index.html": "<h1/>"})
	ver.VersionID = strings.Repeat("ab", 32) // 前 8 位 = abababab

	got := artifacts.ExportFileName(art, ver, ".html")
	if got != "abcdefghij-abababab.html" {
		t.Fatalf("ExportFileName = %q, want %q", got, "abcdefghij-abababab.html")
	}
	for _, bad := range []string{"/", "\\", ":", "*", "?", `"`, "<", ">", "|"} {
		if strings.Contains(got, bad) {
			t.Errorf("filename %q still contains %q", got, bad)
		}
	}
}

func TestExportFileNameTruncatesTo80Runes(t *testing.T) {
	title := strings.Repeat("文", 200)
	art, ver, _ := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, title,
		map[string]string{"artifacts/demo/index.html": "<h1/>"})
	got := artifacts.ExportFileName(art, ver, "md")
	stem := strings.TrimSuffix(got, filepath.Ext(got))
	stem = strings.TrimSuffix(stem, "-"+ver.VersionID[:8])
	if n := utf8.RuneCountInString(stem); n != 80 {
		t.Fatalf("title runes = %d, want 80 (%q)", n, stem)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("filename is not valid UTF-8: %q", got)
	}
}

func TestExportFileNameFallsBackToEntryDir(t *testing.T) {
	art, ver, _ := fixture(t, "artifacts/landing/index.html", artifacts.TypeHTML, "   ",
		map[string]string{"artifacts/landing/index.html": "<h1/>"})
	if got := artifacts.ExportFileName(art, ver, "zip"); !strings.HasPrefix(got, "landing-") {
		t.Fatalf("ExportFileName = %q, want prefix landing-", got)
	}
}

// ——————————————————————————— 真实 Store ———————————————————

func TestExportFromRealStoreReadsOnlySnapshot(t *testing.T) {
	root := t.TempDir()
	store, err := artifacts.Open(filepath.Join(root, ".artifacts"), artifacts.WithGCInterval(0))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	art, ver, err := store.Publish(artifacts.PublishRequest{
		WSKey:      "ws_real",
		Entry:      "artifacts/site/index.html",
		Type:       artifacts.TypeHTML,
		Title:      "站点",
		DeclaredBy: artifacts.DeclaredByTool,
		Files: map[string][]byte{
			"artifacts/site/index.html": []byte(`<link rel="stylesheet" href="style.css"><img src="i.png">`),
			"artifacts/site/style.css":  []byte("body{margin:0}"),
			"artifacts/site/i.png":      []byte("PNG"),
		},
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}

	// ReadVersionFile：命中 / 缺失 / 逃逸 / 版本不存在，四种口径都要对。
	if b, err := store.ReadVersionFile(art.ID, ver.Version, "artifacts/site/style.css"); err != nil || string(b) != "body{margin:0}" {
		t.Fatalf("ReadVersionFile = %q, %v", b, err)
	}
	// 语义澄清（合并时统一）：文件不在版本里 ≠ 版本被回收。前者是 404 该资源，
	// 后者才是 410；混用会让「页面里少一张图」看起来像「版本坏了」。
	if _, err := store.ReadVersionFile(art.ID, ver.Version, "artifacts/site/nope.css"); !errors.Is(err, artifacts.ErrFileNotFound) {
		t.Fatalf("missing file error = %v, want ErrFileNotFound", err)
	}
	if _, err := store.ReadVersionFile(art.ID, ver.Version, "../escape.css"); !errors.Is(err, artifacts.ErrInvalidPath) {
		t.Fatalf("escape error = %v, want ErrInvalidPath", err)
	}
	if _, err := store.ReadVersionFile(art.ID, 99, "artifacts/site/style.css"); !errors.Is(err, artifacts.ErrVersionNotFound) {
		t.Fatalf("missing version error = %v, want ErrVersionNotFound", err)
	}

	dst := filepath.Join(t.TempDir(), "site.html")
	res, err := artifacts.ExportHTML(store, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportHTML(store): %v", err)
	}
	b, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	got := string(b)
	if !strings.Contains(got, "body{margin:0}") || !strings.Contains(got, "data:image/png;base64,") {
		t.Fatalf("store export did not inline the snapshot files:\n%s", got)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", res.Warnings)
	}
}

func TestExportFailsCleanlyWhenDestinationUnwritable(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "demo",
		map[string]string{"artifacts/demo/index.html": "<h1>x</h1>"})
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a dir"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	dst := filepath.Join(blocker, "out.html")
	if _, err := artifacts.ExportHTML(src, art, ver, dst); err == nil {
		t.Fatal("ExportHTML into a path under a regular file should fail")
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatalf("failed export left %s", dst)
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
