package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/harnesscfg"
)

// 记忆子树的软链接逃逸防护。
//
// 背景（2026-09-29 真实漏洞，已复现并封堵）：放行 ~/.go-code/memory 是官方形态的
// 必要条件（模型用标准文件工具读写记忆，没有记忆专用工具），但它同时让模型获得了
// **在记忆目录里创建任意文件**的能力 —— bash 的 `ln -s` 不在危险命令名单里，而
// memory 子树在沙箱放行子树内。于是：
//
//	ln -s ~/.go-code/settings.json ~/.go-code/memory/repos/<id>/steal.md
//	read_file ~/.go-code/memory/repos/<id>/steal.md   → 词法落在 memory → 放行
//	→ os.ReadFile 跟随软链接 → 读到明文 api_key
//
// 关键点：read_file 跑在主 Agent 进程里、**不进沙箱**，denyHarnessConfigPath 是
// 它唯一的防线。所以防线必须解析软链接，且**解析后的 home 与解析后的目标要在
// 同一基准上比较**（macOS 上 /tmp → /private/tmp，基准不一致会让整个判定失效）。

func TestMemoryDirSymlinkCannotEscapeToConfig(t *testing.T) {
	home := setupCfgHome(t)
	cfgDir := filepath.Join(home, ".go-code")
	secret := filepath.Join(cfgDir, "settings.json")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatalf("建配置目录: %v", err)
	}
	if err := os.WriteFile(secret, []byte(`{"api_key":"SECRET-VALUE-123"}`), 0o600); err != nil {
		t.Fatalf("写 settings: %v", err)
	}

	steal := filepath.Join(cfgDir, "memory", "repos", "t1", "steal.md")
	if err := os.MkdirAll(filepath.Dir(steal), 0o700); err != nil {
		t.Fatalf("建记忆目录: %v", err)
	}
	if err := os.Symlink(secret, steal); err != nil {
		t.Skipf("本机不支持创建软链接: %v", err)
	}

	ft := NewFileTools(t.TempDir())
	readTool := toolByName(t, ft, "read_file")
	out, err := readTool.Call(context.Background(), "read_file", `{"path":`+jsonStr(steal)+`}`)
	if err == nil {
		t.Fatalf("❌ 软链接逃逸未被拦截，读到了: %s", out)
	}
	if containsSecret(out) {
		t.Fatalf("❌ 密钥泄漏: %s", out)
	}
}

// 绕过变体：软链接指向**上级目录**（整棵子树都变成桥），判定不能只处理"直接指向文件"。
//
// 2026-12 口径：~/.go-code 整体开放，所以"链接到配置目录"本身是允许的（那就是普通
// 读自己的会话/事件）；仍然必须被拒的是**穿过它读到密钥文件**。
func TestMemoryDirSymlinkToParentDirCannotReadSecret(t *testing.T) {
	home := setupCfgHome(t)
	cfgDir := filepath.Join(home, ".go-code")
	if err := os.MkdirAll(filepath.Join(cfgDir, "memory", "repos", "t1"), 0o700); err != nil {
		t.Fatalf("建目录: %v", err)
	}
	secret := filepath.Join(cfgDir, "settings.json")
	if err := os.WriteFile(secret, []byte(`{"api_key":"SECRET-VALUE-123"}`), 0o600); err != nil {
		t.Fatalf("写 settings: %v", err)
	}
	steal := filepath.Join(cfgDir, "memory", "repos", "t1", "cfgdir")
	if err := os.Symlink(cfgDir, steal); err != nil {
		t.Skipf("本机不支持软链接: %v", err)
	}
	ft := NewFileTools(t.TempDir())
	readTool := toolByName(t, ft, "read_file")

	// 穿过目录链接读普通内容：允许（目录整体开放）。
	if err := os.WriteFile(filepath.Join(cfgDir, "sessions.jsonl"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readTool.Call(context.Background(), "read_file",
		`{"path":`+jsonStr(filepath.Join(steal, "sessions.jsonl"))+`}`); err != nil {
		t.Fatalf("普通会话文件应可读（目录整体开放）: %v", err)
	}
	// 穿过目录链接读密钥：拒绝。
	out, err := readTool.Call(context.Background(), "read_file", `{"path":`+jsonStr(filepath.Join(steal, "settings.json"))+`}`)
	if err == nil {
		t.Fatalf("❌ 目录软链接成了读密钥的桥，读到了: %s", out)
	}
	if containsSecret(out) {
		t.Fatalf("❌ 密钥泄漏: %s", out)
	}
}

// TestHarnessSecretRuleIsSingleSource 钉住「密钥文件判据只写一处」这条结构约束。
//
// 以前这套策略在 5 个地方各写一份（tools/builtin、desktop/bridge、runtime、agents、
// sandbox），注释里写着"两处必须同步"——而同步只能靠人记得。现在判据只在
// harnesscfg：沙箱（SBPL regex / bwrap 掩蔽）、文件工具、codemode、@引用 全部调用它。
func TestHarnessSecretRuleIsSingleSource(t *testing.T) {
	home := t.TempDir()
	cfgDir := harnesscfg.Dir(home)
	for _, name := range harnesscfg.SecretFiles {
		if !harnesscfg.IsSecretPath(cfgDir, filepath.Join(cfgDir, name)) {
			t.Fatalf("%s 必须是受保护密钥文件", name)
		}
		// 备份是密钥副本：按前缀一并保护（只列文件名会漏掉最常见的 .bak）。
		if !harnesscfg.IsSecretPath(cfgDir, filepath.Join(cfgDir, name+".bak-pre-prices")) {
			t.Fatalf("%s 的备份必须一并保护", name)
		}
	}
	// 子目录里的同名文件是**用户数据**，不是密钥（否则会话里存一份 settings.json 快照就踩雷）。
	if harnesscfg.IsSecretPath(cfgDir, filepath.Join(cfgDir, "sessions", "s1", "settings.json")) {
		t.Fatal("子目录里的同名文件不该被当成密钥")
	}
	// 目录其余内容一律开放。
	for _, p := range []string{
		filepath.Join(cfgDir, "metrics.jsonl"),
		filepath.Join(cfgDir, "sessions", "s1.jsonl"),
		filepath.Join(cfgDir, "memory", "repos", "github.com-x", "MEMORY.md"),
		filepath.Join(cfgDir, "previews", "abcdef", "index.html"),
	} {
		if err := DenyHarnessConfigPath(p); err != nil {
			t.Fatalf("%s 应可读（~/.go-code 整体开放）: %v", p, err)
		}
		if err := DenyHarnessConfigPathWrite(p); err != nil {
			t.Fatalf("%s 应可写（~/.go-code 整体开放）: %v", p, err)
		}
	}
}

func setupCfgHome(t *testing.T) string {
	t.Helper()
	// 避开 /tmp（macOS 上它是 /private/tmp 的软链接，会掩盖基准不一致的 bug）；
	// t.TempDir() 在 macOS 上返回 /var/folders/... 也是软链接链，但 EvalSymlinks
	// 会对两边同时生效，所以一致。
	home := t.TempDir()
	// 解析一次，让 HOME 与后续 EvalSymlinks 结果同基准
	if r, err := filepath.EvalSymlinks(home); err == nil {
		home = r
	}
	t.Setenv("HOME", home)
	return home
}

func toolByName(t *testing.T, ft *FileTools, name string) interface {
	Call(ctx context.Context, name, args string) (string, error)
} {
	t.Helper()
	for _, tl := range ft.Tools() {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("工具未注册: %s", name)
	return nil
}

func containsSecret(s string) bool {
	for i := 0; i+4 <= len(s); i++ {
		if s[i:i+4] == "SECR" {
			return true
		}
	}
	return false
}

func jsonStr(s string) string {
	out := []byte{'"'}
	for i := 0; i < len(s); i++ {
		if s[i] == '"' || s[i] == '\\' {
			out = append(out, '\\', s[i])
		} else {
			out = append(out, s[i])
		}
	}
	return string(append(out, '"'))
}
