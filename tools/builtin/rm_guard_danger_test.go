package builtin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNewGuardBlocks(t *testing.T) {
	// 隔离的临时家目录：`<home>/workspace/go-code` 会被拦是因为它是**仓库根**
	// （本机恰好就是本仓库）；不造 .git 的话，Linux 上这个路径不存在 ⇒ 本来就不该拦。
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "workspace", "go-code")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Logf("临时 HOME = %s", home)

	// 事故复现（这些曾全部放行）。路径全部相对临时 home 构造，macOS/Linux 同一条判据。
	blocked := []string{
		"rm -rf " + repo,
		"rm -rf ~/workspace/go-code",
		"rm -rf $HOME/workspace/go-code",
		"rm -rf " + home + "/cybertron-gogroup",
		"rm -rf ~/Desktop",
		"rm -rf ~/.go-code",
		"rm -rf ~/Documents",
		"find " + home + " -maxdepth 2 -name go-code -exec rm -rf {} +",
		"find ~ -name '*.log' -delete",
	}
	for _, c := range blocked {
		r := checkHighRisk(c)
		if r == "" {
			t.Errorf("❌ 应拦截但放行了: %q", c)
		} else {
			t.Logf("✅ 拦截 %q → %s", c, r)
		}
	}

	allowed := []string{
		"rm -rf dist/",
		"rm -rf build/ tmp/",
		"rm old.txt",
		"rm -rf .git/",
		"rm -rf /tmp/foo",
		"rm -rf ~/.cache/go-build",
		"rm -rf ~/Library/Caches/foo",
		"find ./dist -name '*.map' -delete",
		"echo hi",
		"ls -la",
	}
	for _, c := range allowed {
		if r := checkHighRisk(c); r != "" {
			t.Errorf("❌ 应放行但拦截了: %q → %s", c, r)
		} else {
			t.Logf("✅ 放行 %q", c)
		}
	}
}

func TestGuardBlocksRepoRoot(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "myrepo")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if r := checkHighRisk("rm -rf " + repo); r == "" {
		t.Errorf("❌ 仓库根应被拦截: %q", repo)
	} else {
		t.Logf("✅ 仓库根被拦截: %s", r)
	}
	// 非仓库的普通目录应放行
	plain := filepath.Join(dir, "plain")
	os.MkdirAll(plain, 0o755)
	if r := checkHighRisk("rm -rf " + plain); r != "" {
		t.Errorf("❌ 普通目录应放行: %s", r)
	} else {
		t.Logf("✅ 普通目录放行")
	}
}
