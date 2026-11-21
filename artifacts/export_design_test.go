package artifacts_test

// export_design_test.go D3-A Slice 5：design 的 zip 导出与格式矩阵。
//
// 这一组测试钉住的是"用户拿到包之后能看到什么"，不是实现细节：
//   - 包根 = 产物根（boards/**、design-system.json、design.json、boards.json）；
//   - HTML 条目里没有宿主写的 data-src/data-nid，其余字节一个不动；
//   - 非 HTML 资产逐字节相同（字体/图片换一个字节就等于换了一张图）；
//   - boards.json 可复现、entry 是 ZIP 内路径、空清单是 `[]` 而不是 null；
//   - design 的 html/markdown 是 UNSUPPORTED，非 design 的三列行为不变。

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// designZipFiles 一份完整的 design 产物：入口页 + 两份清单 + 两块板 + 共享资产。
func designZipFiles() map[string]string {
	return map[string]string{
		"artifacts/landing/index.html": `<!doctype html><html><body><a href="boards/home.html">home</a></body></html>`,
		"artifacts/landing/design.json": `{
  "schema": 1,
  "title": "落地页",
  "default_board": "pricing",
  "boards": [
    {"id": "pricing", "title": "定价", "order": 1, "size": {"w": 1440, "h": 1024}},
    {"id": "home", "title": "首页", "order": 0},
    {"id": "ghost", "title": "不存在的板", "order": 2}
  ]
}`,
		"artifacts/landing/design-system.json": "{\n  \"schema\": 1,\n  \"tokens\": {\"--brand\": \"#333\"}\n}\n",
		"artifacts/landing/boards/home.html": `<!doctype html>
<html><head><link rel="stylesheet" href="assets/tokens.css"></head>
<body>
<section data-nid="n_home01" class="hero" data-component="hero" data-src="artifacts/landing/boards/home.html">首页</section>
<img src="assets/logo.png" data-src='artifacts/landing/boards/home.html:3:1' data-nid="n_home02" alt="logo" />
</body></html>`,
		"artifacts/landing/boards/pricing.html":      `<html><body><h1 data-nid="n_price01">定价</h1></body></html>`,
		"artifacts/landing/boards/assets/tokens.css": ":root{--brand:#333}\n\n/* trailing newline kept */\n",
		"artifacts/landing/boards/assets/logo.png":   "\x89PNG\r\n\x1a\n\x00binary-bytes",
	}
}

func designZipFixture(t *testing.T) (artifacts.Artifact, artifacts.ArtifactVersion, *fakeSource) {
	t.Helper()
	return fixture(t, "artifacts/landing/boards/home.html", artifacts.TypeDesign, "落地页", designZipFiles())
}

// readZipEntries 把 ZIP 读成 name → bytes（同时检查没有重名条目）。
func readZipEntries(t *testing.T, path string) map[string][]byte {
	t.Helper()
	zr, err := zip.OpenReader(path)
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	defer zr.Close()
	out := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		if _, dup := out[f.Name]; dup {
			t.Fatalf("duplicate zip entry %q", f.Name)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open entry %q: %v", f.Name, err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatalf("read entry %q: %v", f.Name, err)
		}
		out[f.Name] = b
	}
	return out
}

func sortedZipNames(entries map[string][]byte) []string {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestExportDesignZipBundlesBoardsAndStripsHostAttrs(t *testing.T) {
	art, ver, src := designZipFixture(t)
	dst := filepath.Join(t.TempDir(), "landing.zip")

	res, err := artifacts.ExportZip(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	if info, err := os.Stat(res.Path); err != nil || info.Size() != res.Bytes {
		t.Fatalf("stat %s: %v (bytes=%d)", res.Path, err, res.Bytes)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("warnings = %v, want none", res.Warnings)
	}

	entries := readZipEntries(t, dst)
	want := []string{
		"boards.json",
		"boards/assets/logo.png",
		"boards/assets/tokens.css",
		"boards/home.html",
		"boards/pricing.html",
		"design-system.json",
		"design.json",
	}
	if got := sortedZipNames(entries); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("zip entries =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// 入口页不是画板。
	if _, ok := entries["index.html"]; ok {
		t.Fatal("root index.html is not a board and must not be exported")
	}

	// HTML 条目：宿主注入的 data-src 与 stamping 的 data-nid 都剥掉，其余字节原样。
	// 期望值是"源文件删掉那两个属性"，所以这同时钉住了"不重排属性/不统一引号"。
	wantHome := `<!doctype html>
<html><head><link rel="stylesheet" href="assets/tokens.css"></head>
<body>
<section class="hero" data-component="hero">首页</section>
<img src="assets/logo.png" alt="logo" />
</body></html>`
	if got := string(entries["boards/home.html"]); got != wantHome {
		t.Fatalf("boards/home.html =\n%s\nwant\n%s", got, wantHome)
	}
	if got, want := string(entries["boards/pricing.html"]), `<html><body><h1>定价</h1></body></html>`; got != want {
		t.Fatalf("boards/pricing.html = %q, want %q", got, want)
	}
	for name, b := range entries {
		if !strings.HasSuffix(name, ".html") {
			continue
		}
		for _, banned := range []string{"data-src", "data-nid"} {
			if strings.Contains(string(b), banned) {
				t.Errorf("%s still contains %q:\n%s", name, banned, b)
			}
		}
	}

	// 非 HTML 资产逐字节保留（含 \r\n、NUL、尾随空行）。
	verbatim := map[string]string{
		"boards/assets/tokens.css": "artifacts/landing/boards/assets/tokens.css",
		"boards/assets/logo.png":   "artifacts/landing/boards/assets/logo.png",
		"design.json":              "artifacts/landing/design.json",
		"design-system.json":       "artifacts/landing/design-system.json",
	}
	source := designZipFiles()
	for name, rel := range verbatim {
		if got, want := string(entries[name]), source[rel]; got != want {
			t.Errorf("%s was modified by export:\ngot  %q\nwant %q", name, got, want)
		}
	}

	// boards.json：文件事实（home/pricing）+ design.json 标注（标题/顺序/尺寸），
	// ghost 在清单里但文件不存在 → 不出现；entry 是 ZIP 内路径。
	raw := entries["boards.json"]
	if !strings.Contains(string(raw), `"boards": [`) {
		t.Fatalf("boards.json should carry a boards array:\n%s", raw)
	}
	var man struct {
		Schema       int               `json:"schema"`
		Title        string            `json:"title"`
		DefaultBoard string            `json:"default_board"`
		Boards       []artifacts.Board `json:"boards"`
	}
	if err := json.Unmarshal(raw, &man); err != nil {
		t.Fatalf("parse boards.json: %v\n%s", err, raw)
	}
	if man.Schema != 1 || man.Title != "落地页" || man.DefaultBoard != "pricing" {
		t.Fatalf("boards.json header = %+v", man)
	}
	if len(man.Boards) != 2 {
		t.Fatalf("boards = %+v, want home+pricing (ghost has no file)", man.Boards)
	}
	home, pricing := man.Boards[0], man.Boards[1]
	if home.ID != "home" || home.Title != "首页" || home.Entry != "boards/home.html" || home.Order != 0 || home.Size != nil {
		t.Errorf("home = %+v", home)
	}
	if pricing.ID != "pricing" || pricing.Title != "定价" || pricing.Entry != "boards/pricing.html" || pricing.Order != 1 {
		t.Errorf("pricing = %+v", pricing)
	}
	if pricing.Size == nil || pricing.Size.W != 1440 || pricing.Size.H != 1024 {
		t.Errorf("pricing size = %+v, want 1440x1024", pricing.Size)
	}
}

func TestExportDesignZipBoardsManifestIsDeterministic(t *testing.T) {
	art, ver, src := designZipFixture(t)
	dir := t.TempDir()

	first := readZipEntries(t, mustExportZip(t, src, art, ver, filepath.Join(dir, "a.zip")))["boards.json"]
	second := readZipEntries(t, mustExportZip(t, src, art, ver, filepath.Join(dir, "b.zip")))["boards.json"]
	if string(first) != string(second) {
		t.Fatalf("boards.json is not deterministic:\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
	// 字段顺序也固定（schema → title → default_board → boards），便于 diff。
	if !strings.HasPrefix(string(first), "{\n  \"schema\": 1,\n  \"title\": \"落地页\",\n  \"default_board\": \"pricing\",\n  \"boards\": [") {
		t.Fatalf("boards.json shape changed:\n%s", first)
	}
}

func TestExportDesignZipDerivesBoardsWithoutDesignJSON(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/plain/boards/b.html", artifacts.TypeDesign, "plain", map[string]string{
		"artifacts/plain/boards/b.html":       `<html><body>b</body></html>`,
		"artifacts/plain/boards/a.html":       `<html><body>a</body></html>`,
		"artifacts/plain/design-system.json":  "{\"schema\":1}\n",
		"artifacts/plain/boards/assets/x.css": "x{}",
	})
	entries := readZipEntries(t, mustExportZip(t, src, art, ver, filepath.Join(t.TempDir(), "plain.zip")))
	want := `{
  "schema": 1,
  "boards": [
    {
      "id": "a",
      "entry": "boards/a.html"
    },
    {
      "id": "b",
      "entry": "boards/b.html"
    }
  ]
}
`
	if got := string(entries["boards.json"]); got != want {
		t.Fatalf("boards.json =\n%s\nwant\n%s", got, want)
	}
	if _, ok := entries["design.json"]; ok {
		t.Fatal("design.json should not be invented when the snapshot has none")
	}
}

func TestExportDesignZipEmptyBoardsIsArrayNotNull(t *testing.T) {
	// 入口页在产物根、没有 boards/：清单必须是 `[]`，不能是 null。
	art, ver, src := fixture(t, "artifacts/empty/index.html", artifacts.TypeDesign, "empty", map[string]string{
		"artifacts/empty/index.html": `<html><body>cover</body></html>`,
	})
	entries := readZipEntries(t, mustExportZip(t, src, art, ver, filepath.Join(t.TempDir(), "empty.zip")))
	if got, want := sortedZipNames(entries), []string{"boards.json"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("zip entries = %v, want %v", got, want)
	}
	if got, want := string(entries["boards.json"]), "{\n  \"schema\": 1,\n  \"boards\": []\n}\n"; got != want {
		t.Fatalf("boards.json = %q, want %q", got, want)
	}
}

func TestExportDesignZipDegradesOnBrokenManifest(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/broken/boards/a.html", artifacts.TypeDesign, "broken", map[string]string{
		"artifacts/broken/boards/a.html": `<html><body>a</body></html>`,
		"artifacts/broken/design.json":   `{not json`,
	})
	dst := filepath.Join(t.TempDir(), "broken.zip")
	res, err := artifacts.ExportZip(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "design.json") {
		t.Fatalf("warnings = %v, want one about design.json", res.Warnings)
	}
	entries := readZipEntries(t, dst)
	if string(entries["design.json"]) != `{not json` {
		t.Fatalf("broken design.json should still be copied verbatim: %q", entries["design.json"])
	}
	var man struct {
		Boards []artifacts.Board `json:"boards"`
	}
	if err := json.Unmarshal(entries["boards.json"], &man); err != nil {
		t.Fatalf("parse boards.json: %v", err)
	}
	if len(man.Boards) != 1 || man.Boards[0].ID != "a" || man.Boards[0].Entry != "boards/a.html" {
		t.Fatalf("boards = %+v, want the file-derived board a", man.Boards)
	}
}

func TestExportDesignZipReplacesStaleBoardsManifest(t *testing.T) {
	// 产物根自带一个 boards.json（例如上一次导出被拷回工作区）：包里的那份必须是
	// 生成的，且只有一条同名条目。
	art, ver, src := fixture(t, "artifacts/stale/boards/a.html", artifacts.TypeDesign, "stale", map[string]string{
		"artifacts/stale/boards/a.html": `<html><body>a</body></html>`,
		"artifacts/stale/boards.json":   `{"schema":1,"boards":[{"id":"gone","entry":"boards/gone.html"}]}`,
	})
	dst := filepath.Join(t.TempDir(), "stale.zip")
	res, err := artifacts.ExportZip(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "boards.json") {
		t.Fatalf("warnings = %v, want one about replacing boards.json", res.Warnings)
	}
	entries := readZipEntries(t, dst)
	var man struct {
		Boards []artifacts.Board `json:"boards"`
	}
	if err := json.Unmarshal(entries["boards.json"], &man); err != nil {
		t.Fatalf("parse boards.json: %v", err)
	}
	if len(man.Boards) != 1 || man.Boards[0].ID != "a" {
		t.Fatalf("boards = %+v, want the generated manifest (not the stale one)", man.Boards)
	}
}

func TestExportDesignZipSkipsUnsafePaths(t *testing.T) {
	// 产物根之外的 boards 不能因为路径里有 boards/ 就混进包；未归一化的键（zip-slip 面）
	// 直接丢弃并留 warning —— 导出包里出现 ../ 是任何情况下都不能接受的。
	art, ver, src := fixture(t, "artifacts/path/boards/a.html", artifacts.TypeDesign, "path", map[string]string{
		"artifacts/path/boards/a.html":          `<html><body>a</body></html>`,
		"artifacts/other/boards/ghost.html":     `<html><body data-nid="n_ghost">ghost</body></html>`,
		"artifacts/path/boards/../../evil.html": `<script>alert(1)</script>`,
	})
	dst := filepath.Join(t.TempDir(), "path.zip")
	res, err := artifacts.ExportZip(src, art, ver, dst)
	if err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	entries := readZipEntries(t, dst)
	if got, want := sortedZipNames(entries), []string{"boards.json", "boards/a.html"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("zip entries = %v, want %v", got, want)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "evil.html") {
		t.Fatalf("warnings = %v, want one about the unsafe path", res.Warnings)
	}
	for name := range entries {
		if name != "boards.json" && !strings.HasPrefix(name, "boards/") {
			t.Errorf("zip entry %q is not under the artifact root", name)
		}
		if strings.Contains(name, "..") || strings.Contains(name, "ghost") {
			t.Errorf("zip entry %q escaped the artifact root", name)
		}
	}
}

func TestExportDesignHTMLUnsupported(t *testing.T) {
	art, ver, src := designZipFixture(t)
	dst := filepath.Join(t.TempDir(), "landing.html")

	_, err := artifacts.ExportHTML(src, art, ver, dst)
	if !errors.Is(err, artifacts.ErrUnsupported) {
		t.Fatalf("ExportHTML(design) error = %v, want ErrUnsupported", err)
	}
	if !strings.Contains(err.Error(), "zip") {
		t.Fatalf("error should point at zip, got %q", err)
	}
	if _, statErr := os.Stat(dst); statErr == nil {
		t.Fatalf("unsupported export wrote %s", dst)
	}

	// 命令面/工具面走的是 ExportSnapshot：同一条格式矩阵结论。
	dir := t.TempDir()
	if _, err := artifacts.ExportSnapshot(src, art, ver, artifacts.ExportFormatHTML, dir); !errors.Is(err, artifacts.ErrUnsupported) {
		t.Fatalf("ExportSnapshot(design, html) error = %v, want ErrUnsupported", err)
	}
	if _, err := artifacts.ExportSnapshot(src, art, ver, artifacts.ExportFormatMarkdown, dir); !errors.Is(err, artifacts.ErrUnsupported) {
		t.Fatalf("ExportSnapshot(design, markdown) error = %v, want ErrUnsupported", err)
	}
	if names, err := os.ReadDir(dir); err != nil || len(names) != 0 {
		t.Fatalf("unsupported exports left files: %v (%v)", names, err)
	}

	// 同一条路径上非 design 的 html 仍然可用（格式矩阵不能误伤）。
	htmlArt, htmlVer, htmlSrc := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "Demo", htmlFixture())
	if _, err := artifacts.ExportSnapshot(htmlSrc, htmlArt, htmlVer, artifacts.ExportFormatHTML, dir); err != nil {
		t.Fatalf("non-design html export broke: %v", err)
	}
}

func TestExportZipNonDesignStillPacksSnapshot(t *testing.T) {
	art, ver, src := fixture(t, "artifacts/demo/index.html", artifacts.TypeHTML, "Demo", htmlFixture())
	dst := filepath.Join(t.TempDir(), "demo.zip")
	if _, err := artifacts.ExportZip(src, art, ver, dst); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	entries := readZipEntries(t, dst)
	want := []string{"app.js", "bg.png", "index.html", "logo.png", "style.css"}
	if got := sortedZipNames(entries); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("zip entries = %v, want %v", got, want)
	}
	if _, ok := entries["boards.json"]; ok {
		t.Fatal("non-design zip must not gain a boards.json")
	}
	// 非 design 的 zip 保持原样（不剥属性）：条目字节 = 版本字节。
	if got := string(entries["index.html"]); got != htmlFixture()["artifacts/demo/index.html"] {
		t.Fatalf("non-design zip rewrote index.html:\n%s", got)
	}
}

func mustExportZip(t *testing.T, src artifacts.FileSource, art artifacts.Artifact, ver artifacts.ArtifactVersion, dst string) string {
	t.Helper()
	if _, err := artifacts.ExportZip(src, art, ver, dst); err != nil {
		t.Fatalf("ExportZip: %v", err)
	}
	return dst
}
