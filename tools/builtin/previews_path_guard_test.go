package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 预览产物缓存（~/.go-code/previews，R08a）在新口径下的行为。
//
// 2026-12 用户决策：~/.go-code **整体开放**，只 deny settings.json* / keys.json*。
// 因此 previews 不再"读开写关"（此前只读的理由是防伪造预览：缓存条目能写，模型就能
// 把 index.html 换成伪造内容给用户看）。判据见 harnesscfg；本文件钉住的是新口径的
// 边界 —— **写也放行**，但经软链接/硬链接指向密钥文件时仍然拒绝（否则整棵开放就成了
// 通往密钥的桥）。
//
// 本文件钉三件事：读得动（功能成立）、写放行（新决策）、两条链接桥仍被拒。
func previewsFixture(t *testing.T) (cfgDir, entry, htmlPath string) {
	t.Helper()
	home := setupCfgHome(t)
	cfgDir = filepath.Join(home, ".go-code")
	entry = filepath.Join(cfgDir, "previews", "abcdef")
	htmlPath = filepath.Join(entry, "index.html")
	if err := os.MkdirAll(entry, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(htmlPath, []byte("<html>ok</html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgDir, entry, htmlPath
}

// 读放行：file_preview（以及 read_file）必须读得动产物 —— 否则功能不成立。
func TestPreviewsEntryIsReadable(t *testing.T) {
	_, _, htmlPath := previewsFixture(t)
	if err := DenyHarnessConfigPath(htmlPath); err != nil {
		t.Fatalf("预览产物被拦住了，前端会读不回: %v", err)
	}
	ft := NewFileTools(t.TempDir())
	out, err := toolByName(t, ft, "read_file").Call(context.Background(), "read_file",
		`{"path":`+jsonStr(htmlPath)+`}`)
	if err != nil {
		t.Fatalf("read_file 读不回预览产物: %v", err)
	}
	if !strings.Contains(out, "<html>ok</html>") {
		t.Fatalf("读回的内容不对: %.80s", out)
	}
}

// 写放行：2026-12 决策后 ~/.go-code 整体可写（只有密钥文件例外）。
// 口径变化要在测试里写明，别让后人以为"只读保护丢了"。
func TestPreviewsEntryIsWritable(t *testing.T) {
	_, _, htmlPath := previewsFixture(t)
	if err := DenyHarnessConfigPathWrite(htmlPath); err != nil {
		t.Fatalf("新口径下 previews 应可写（2026-12 决策：只 deny 密钥文件），实际被拒: %v", err)
	}
	ft := NewFileTools(t.TempDir())
	if _, err := toolByName(t, ft, "write_file").Call(context.Background(), "write_file",
		`{"path":`+jsonStr(htmlPath)+`,"content":"REWRITTEN"}`); err != nil {
		t.Fatalf("write_file 应能写 previews: %v", err)
	}
	b, err := os.ReadFile(htmlPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "REWRITTEN" {
		t.Fatalf("写入没有落盘: %q", b)
	}
}

// 软链接逃逸：previews 里指向 settings.json 的链接必须仍被拒（读与写两条都拒）。
func TestPreviewsSymlinkCannotEscape(t *testing.T) {
	cfgDir, entry, _ := previewsFixture(t)
	secret := filepath.Join(cfgDir, "settings.json")
	if err := os.WriteFile(secret, []byte(`{"api_key":"SECRET"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	steal := filepath.Join(entry, "steal.html")
	if err := os.Symlink(secret, steal); err != nil {
		t.Skipf("本机不支持软链接: %v", err)
	}
	if err := DenyHarnessConfigPath(steal); err == nil {
		t.Fatal("经 previews 软链接读到了 settings.json（放行子树成了逃逸桥）")
	}
}

// 硬链接逃逸：`ln`（不带 -s）与 `ln -s` 一样常用，而 EvalSymlinks 对硬链完全无感
// —— 它自己就是真实名字。唯一的判据是 inode 比对（isHardlinkToProtected）。
//
// 为什么这条必须**在 previews 里单独钉一遍**（评审判定）：previews 是新开的放行子树，
// 它的硬链防护在此之前只能靠「memory 那边有测试」间接传递 —— 那是别人的断言，
// 不是这棵子树的断言。硬链可写意味着改的就是 settings.json 本身。
func TestPreviewsHardlinkCannotEscapeToConfig(t *testing.T) {
	cfgDir, entry, _ := previewsFixture(t)
	secret := filepath.Join(cfgDir, "settings.json")
	if err := os.WriteFile(secret, []byte(`{"api_key":"SECRET-VALUE-123"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(entry, "note.html")
	if err := os.Link(secret, link); err != nil {
		t.Skipf("本机不支持创建硬链接: %v", err)
	}
	ft := NewFileTools(t.TempDir())
	// 读侧
	out, err := toolByName(t, ft, "read_file").Call(context.Background(), "read_file", `{"path":`+jsonStr(link)+`}`)
	if err == nil {
		t.Fatalf("❌ 硬链接逃逸未被拦截，读到了: %.120s", out)
	}
	if strings.Contains(out, "SECRET-VALUE-123") {
		t.Fatalf("❌ 密钥泄漏: %s", out)
	}
	// 写侧（经硬链写 = 改 settings.json 本身）：两条独立断言 ——
	// 「写被拒」与「源文件没被改动」是两件事，后者的内容检查不能藏在 if 里。
	if _, err := toolByName(t, ft, "write_file").Call(context.Background(), "write_file",
		`{"path":`+jsonStr(link)+`,"content":"PWNED"}`); err == nil {
		t.Fatal("write_file 放行了硬链")
	}
	if b, err := os.ReadFile(secret); err != nil || string(b) != `{"api_key":"SECRET-VALUE-123"}` {
		t.Fatalf("❌ settings.json 被经硬链改写: %q err=%v", b, err)
	}
}

// 反向：2026-12 口径下 ~/.go-code 其余内容全都放行，唯一例外是密钥文件。
func TestOtherConfigPathsAreOpenExceptSecrets(t *testing.T) {
	cfgDir, _, _ := previewsFixture(t)
	for _, p := range []string{
		filepath.Join(cfgDir, "events", "x.jsonl"),
		filepath.Join(cfgDir, "sessions", "ws", "s.json"),
		filepath.Join(cfgDir, "previews-other", "index.html"),
	} {
		if err := DenyHarnessConfigPath(p); err != nil {
			t.Fatalf("~/.go-code 已整体开放，不该被拦: %s: %v", p, err)
		}
	}
	for _, p := range []string{
		filepath.Join(cfgDir, "settings.json"),
		filepath.Join(cfgDir, "keys.json"),
		filepath.Join(cfgDir, "settings.json.bak"),
	} {
		if err := DenyHarnessConfigPath(p); err == nil {
			t.Fatalf("密钥文件必须仍被拦: %s", p)
		}
	}
}
