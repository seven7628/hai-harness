package artifacts

// closure_test.go —— 发布闭包的契约（D3-A Slice 1，实施计划 §4）。
//
// 两条口径必须能同时成立，否则"设计稿发布出去少一半文件"这种事故只会以 404 的形式
// 出现在用户屏幕上：
//   - 非 design：入口所在目录、**不递归**（Phase 1 的约定，跨目录依赖不在本切片）；
//   - design：产物根（boards/ 的父目录）**递归**（画板 + boards/assets + design.json）。
//
// 外加三条边界：入口恒被收入、软链接不跟进、200 文件 / 50MB / 200MB 上限。

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeClosureFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func closureKeys(files map[string][]byte) []string {
	out := make([]string, 0, len(files))
	for k := range files {
		out = append(out, k)
	}
	// 键的顺序不影响语义，但断言要稳定。
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// TestCollectClosureNonDesignIsEntryDirOnly 非 design 只收入口目录（含噪声过滤）。
func TestCollectClosureNonDesignIsEntryDirOnly(t *testing.T) {
	ws := t.TempDir()
	writeClosureFile(t, ws, "artifacts/report/index.html", "<h1>hi</h1>")
	writeClosureFile(t, ws, "artifacts/report/style.css", "body{}")
	writeClosureFile(t, ws, "artifacts/report/.DS_Store", "junk")
	writeClosureFile(t, ws, "artifacts/report/index.html.bak", "junk")
	writeClosureFile(t, ws, "artifacts/report/shared/util.css", "nested")
	writeClosureFile(t, ws, "artifacts/other/x.html", "other")

	files, info, err := CollectClosure(ws, "artifacts/report/index.html", TypeHTML)
	if err != nil {
		t.Fatalf("CollectClosure: %v", err)
	}
	want := []string{"artifacts/report/index.html", "artifacts/report/style.css"}
	if got := closureKeys(files); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("闭包 = %v，want %v（子目录与噪声都不收）", got, want)
	}
	if info.Root != "artifacts/report" || info.Recursive || info.Kind != "phase1-dir" {
		t.Fatalf("闭包信息不对: %+v", info)
	}
	if info.Files != 2 || info.TotalBytes == 0 {
		t.Fatalf("统计不对: %+v", info)
	}
}

// TestCollectClosureDesignRecursive design 递归产物根：boards/ 与共用资源同版发布。
func TestCollectClosureDesignRecursive(t *testing.T) {
	ws := t.TempDir()
	writeClosureFile(t, ws, "artifacts/landing/index.html", "<h1>cover</h1>")
	writeClosureFile(t, ws, "artifacts/landing/design.json", `{"schema":1}`)
	writeClosureFile(t, ws, "artifacts/landing/boards/home.html", "<h1>home</h1>")
	writeClosureFile(t, ws, "artifacts/landing/boards/pricing.html", "<h1>pricing</h1>")
	writeClosureFile(t, ws, "artifacts/landing/boards/assets/app.css", "body{}")
	writeClosureFile(t, ws, "artifacts/landing/boards/assets/font.woff2", "font")
	writeClosureFile(t, ws, "artifacts/landing/node_modules/x.js", "junk")
	writeClosureFile(t, ws, "artifacts/landing/boards/.hidden.css", "junk")

	files, info, err := CollectClosure(ws, "artifacts/landing/boards/home.html", TypeDesign)
	if err != nil {
		t.Fatalf("CollectClosure: %v", err)
	}
	want := []string{
		"artifacts/landing/boards/assets/app.css",
		"artifacts/landing/boards/assets/font.woff2",
		"artifacts/landing/boards/home.html",
		"artifacts/landing/boards/pricing.html",
		"artifacts/landing/design.json",
		"artifacts/landing/index.html",
	}
	if got := closureKeys(files); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("闭包 = %v，want %v", got, want)
	}
	if info.Root != "artifacts/landing" || !info.Recursive || info.Kind != "design-recursive" {
		t.Fatalf("闭包信息不对: %+v", info)
	}

	// 从产物根的入口页发布：同一个根、同一批文件（id 由 entry 派生，闭包不该跟着变）。
	files2, info2, err := CollectClosure(ws, "artifacts/landing/index.html", TypeDesign)
	if err != nil {
		t.Fatalf("CollectClosure(index.html): %v", err)
	}
	if info2.Root != info.Root || len(files2) != len(files) {
		t.Fatalf("两种入口得到不同的闭包: %+v vs %+v", info2, info)
	}
}

// TestCollectClosureBounds 三条上限都必须是硬失败（不是"收前 N 个"）。
func TestCollectClosureBounds(t *testing.T) {
	ws := t.TempDir()
	for _, name := range []string{"a.html", "b.html", "c.html"} {
		writeClosureFile(t, ws, "artifacts/d/boards/"+name, "<p>x</p>")
	}
	cases := []struct {
		name string
		opts ClosureOptions
	}{
		{"files", ClosureOptions{Recursive: true, MaxFiles: 2}},
		{"file bytes", ClosureOptions{Recursive: true, MaxFileBytes: 3}},
		{"total bytes", ClosureOptions{Recursive: true, MaxTotalBytes: 10}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := CollectClosureWith(ws, "artifacts/d/boards/a.html", TypeDesign, tc.opts)
			if !errors.Is(err, ErrClosureTooLarge) {
				t.Fatalf("want ErrClosureTooLarge, got %v", err)
			}
		})
	}
}

// TestCollectClosureRejectsEscapes 入口越界与"入口不是文件"都要失败。
func TestCollectClosureRejectsEscapes(t *testing.T) {
	ws := t.TempDir()
	writeClosureFile(t, ws, "artifacts/d/index.html", "<p>x</p>")
	if _, _, err := CollectClosure(ws, "../etc/passwd", TypeHTML); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("越界入口应报 ErrInvalidPath，得到 %v", err)
	}
	if _, _, err := CollectClosure(ws, "artifacts/d/missing.html", TypeHTML); !errors.Is(err, ErrEntryMissing) {
		t.Fatalf("不存在的入口应报 ErrEntryMissing，得到 %v", err)
	}
	if _, _, err := CollectClosure(ws, "artifacts/d", TypeHTML); !errors.Is(err, ErrEntryMissing) {
		t.Fatalf("目录当入口应报 ErrEntryMissing，得到 %v", err)
	}
}

// TestClosureNoiseRules 噪声规则只有一份实现（promote 与闭包共用）。
func TestClosureNoiseRules(t *testing.T) {
	for _, name := range []string{".DS_Store", ".env", "Thumbs.db", "x~", "a.swp", "b.tmp", "c.bak"} {
		if !IsClosureNoiseFile(name) {
			t.Fatalf("%q 应被判为噪声文件", name)
		}
	}
	for _, name := range []string{"index.html", "design.json", "app.css", "tokens.json"} {
		if IsClosureNoiseFile(name) {
			t.Fatalf("%q 不该被判为噪声文件", name)
		}
	}
	for _, name := range []string{".git", "node_modules", "dist", "build"} {
		if !IsClosureNoiseDir(name) {
			t.Fatalf("%q 应被判为噪声目录", name)
		}
	}
	if IsClosureNoiseDir("boards") || IsClosureNoiseDir("assets") {
		t.Fatal("boards/assets 是产物内容，不是噪声目录")
	}
}

// TestCollectClosureSkipsSymlinks 闭包范围不能由磁盘上的链接决定（§6.3 逃逸面）。
func TestCollectClosureSkipsSymlinks(t *testing.T) {
	ws := t.TempDir()
	writeClosureFile(t, ws, "artifacts/d/boards/home.html", "<p>x</p>")
	writeClosureFile(t, ws, "outside/secret.css", "secret")
	link := filepath.Join(ws, "artifacts/d/boards/assets-link.css")
	if err := os.Symlink(filepath.Join(ws, "outside/secret.css"), link); err != nil {
		t.Skipf("symlink 不可用: %v", err)
	}
	files, _, err := CollectClosure(ws, "artifacts/d/boards/home.html", TypeDesign)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["artifacts/d/boards/assets-link.css"]; ok {
		t.Fatal("软链接被收进了闭包（闭包范围不能由链接决定）")
	}
}
