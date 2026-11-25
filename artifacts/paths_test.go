package artifacts

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ——————————————————————— 全局根（§1） ———————————————————————

// $HAI_ARTIFACTS_DIR 优先于 $HOME，且两边空白都要吃掉：环境变量里带换行/空格是
// 真实会发生的（shell 包装脚本、CI 变量），"看起来设了、其实拼出一个带空格的目录"
// 会让版本库悄悄落在另一个路径上。
func TestDefaultGlobalRootPrefersEnvOverride(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "portable")
	t.Setenv(EnvArtifactsDir, "  "+dir+"\n")
	t.Setenv("HOME", filepath.Join(t.TempDir(), "home"))
	got, err := DefaultGlobalRoot()
	if err != nil {
		t.Fatalf("DefaultGlobalRoot: %v", err)
	}
	if got != dir {
		t.Fatalf("HAI_ARTIFACTS_DIR 应优先且去空白: got %q want %q", got, dir)
	}
	if _, err := os.Stat(got); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DefaultGlobalRoot 只解析路径、不该建目录: stat err = %v", err)
	}
}

// 没设覆盖变量时回落到 $HOME/.go-code/artifacts（E2E 靠临时 HOME 天然隔离）。
func TestDefaultGlobalRootFallsBackToHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv(EnvArtifactsDir, "")
	t.Setenv("HOME", home)
	got, err := DefaultGlobalRoot()
	if err != nil {
		t.Fatalf("DefaultGlobalRoot: %v", err)
	}
	if want := GlobalRootForHome(home); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	// 覆盖变量为空串 = 没设（不能变成"根是空字符串"）。
	if !strings.HasSuffix(got, filepath.Join(".go-code", "artifacts")) {
		t.Fatalf("全局根应形如 $HOME/.go-code/artifacts，实际 %q", got)
	}
}

// HOME 取不到时必须报错而不是拼相对路径：`<cwd>/.go-code/artifacts` 会跟着 cwd 漂移，
// 表现为"换了个目录产物就全没了"。
func TestDefaultGlobalRootWithoutHome(t *testing.T) {
	t.Setenv(EnvArtifactsDir, "")
	t.Setenv("HOME", "")
	if _, err := DefaultGlobalRoot(); !errors.Is(err, ErrNoHome) {
		t.Fatalf("HOME 为空应返回 ErrNoHome，实际 %v", err)
	}
}

// GlobalRootForHome 是纯函数（E2E 拼临时 HOME 用）：空 home 返回空串，由调用方决定报错。
func TestGlobalRootForHome(t *testing.T) {
	if got, want := GlobalRootForHome("/home/u"), filepath.Join("/home/u", ".go-code", "artifacts"); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got, want := GlobalRootForHome("  /home/u  "), filepath.Join("/home/u", ".go-code", "artifacts"); got != want {
		t.Fatalf("两侧空白应被去掉: got %q want %q", got, want)
	}
	if got := GlobalRootForHome(""); got != "" {
		t.Fatalf("空 home 应返回空串，实际 %q", got)
	}
	if got := GlobalRootForHome("   "); got != "" {
		t.Fatalf("全空白 home 应返回空串，实际 %q", got)
	}
}

// ——————————————————————— entry 校验（§1/§8） ———————————————————————

// 合法的全局 entry：至少 `<slug>/<file>` 两层、slug 满足 `[a-z0-9][a-z0-9-]{0,63}`。
func TestValidateArtifactEntryAccepts(t *testing.T) {
	valid := []string{
		"landing/index.html",
		"board/board.json",
		"a/b",
		"landing/boards/home.html", // 产物内的嵌套路径
		"board-2/index.html",
		"0a/x.svg",
		"art/x",                             // "art" 本身不是保留名，"art_" 才是前缀
		strings.Repeat("a", 64) + "/i.html", // slug 长度上界（64）含在内
	}
	for _, entry := range valid {
		if err := ValidateArtifactEntry(entry); err != nil {
			t.Errorf("%q 应合法，实际 err = %v", entry, err)
		}
	}
}

// 非法 entry 逐条覆盖：每一类都是 §8 明令禁止的越界，分开断言是为了失败信息能指到规则。
func TestValidateArtifactEntryRejects(t *testing.T) {
	cases := []struct {
		entry string
		why   string
	}{
		{"", "空 entry"},
		{"   ", "全空白"},
		{"index.html", "单层（落在库内部命名空间）"},
		{"landing/", "只有 slug"},
		{"/landing/index.html", "绝对路径"},
		{"../landing/index.html", "上跳"},
		{"landing/../../etc/passwd", "越出全局根"},
		{`landing\index.html`, "反斜杠不是 posix"},
		{"Landing/index.html", "slug 大写"},
		{"-landing/index.html", "slug 以 - 开头"},
		{"_landing/index.html", "slug 下划线"},
		{"lan ding/index.html", "slug 空格"},
		{"landing.md/index.html", "slug 带点"},
		{".hidden/index.html", "slug 以 . 开头"},
		{strings.Repeat("a", 65) + "/i.html", "slug 超长（65）"},
		{"index.json/x.html", "保留名 index.json"},
		{"index.journal/x.html", "保留名 index.journal"},
		{"idx/x.html", "保留名 idx"},
		{"blobs/x.html", "保留名 blobs"},
		{"scratch/x.html", "保留名 scratch"},
		{"exports/x.html", "保留名 exports"},
		{"LOCK/x.html", "保留名 LOCK"},
		{"art_0123abcd/index.html", "art_ 前缀（id 命名空间）"},
	}
	for _, tc := range cases {
		err := ValidateArtifactEntry(tc.entry)
		if !errors.Is(err, ErrInvalidEntry) {
			t.Errorf("%s（%q）应被拒，实际 err = %v", tc.why, tc.entry, err)
		}
	}
}

// 越界类错误要同时包住 ErrInvalidPath：调用方靠它区分"坐标逃逸"与"slug 不合规"
// （两种错误的用户提示完全不同：一个是越权，一个是命名）。
func TestValidateArtifactEntryKeepsInvalidPath(t *testing.T) {
	for _, entry := range []string{"../x/y", "/x/y", "a/../../b"} {
		err := ValidateArtifactEntry(entry)
		if !errors.Is(err, ErrInvalidEntry) || !errors.Is(err, ErrInvalidPath) {
			t.Errorf("%q: 应同时是 ErrInvalidEntry 与 ErrInvalidPath，实际 %v", entry, err)
		}
	}
}

// ArtifactSlug 取首段，并且先校验整条 entry（slug 合法 ≠ entry 合法）。
func TestArtifactSlug(t *testing.T) {
	ok := map[string]string{
		"landing/index.html":       "landing",
		"board-2/boards/home.html": "board-2",
		"a/b":                      "a",
		"landing/./index.html":     "landing",
	}
	for entry, want := range ok {
		got, err := ArtifactSlug(entry)
		if err != nil {
			t.Fatalf("ArtifactSlug(%q): %v", entry, err)
		}
		if got != want {
			t.Fatalf("ArtifactSlug(%q) = %q want %q", entry, got, want)
		}
	}
	for _, entry := range []string{"", "index.html", "../a/b", "art_0123abcd/x", "LOCK/x", "Landing/index.html"} {
		if got, err := ArtifactSlug(entry); err == nil {
			t.Fatalf("ArtifactSlug(%q) 应报错，实际返回 %q", entry, got)
		}
	}
}

// 校验器不能改 NormalizeRel 的旧行为：旧产物（单层 entry）仍必须能归一化/被读写。
// 新规则只在新写入口上生效，否则存量库会在读路径上集体失效。
func TestValidateArtifactEntryDoesNotTightenNormalizeRel(t *testing.T) {
	if got, err := NormalizeRel("index.html"); err != nil || got != "index.html" {
		t.Fatalf("NormalizeRel 的单层行为被改了: %q, %v", got, err)
	}
	if err := ValidateArtifactEntry("index.html"); err == nil {
		t.Fatal("单层 entry 应被 ValidateArtifactEntry 拒绝（规则不同源是刻意的）")
	}
}
