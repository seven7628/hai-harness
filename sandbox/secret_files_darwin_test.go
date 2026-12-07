//go:build darwin

package sandbox

// secret_files_darwin_test.go —— 2026-12 用户决策的真机验收：
// ~/.go-code **整体开放**（会话历史/事件/指标都在里面，模型要能读），
// 只 deny 配置目录直属的 settings.json* / keys.json*。
//
// 为什么必须真跑 sandbox-exec：策略是拼出来的 SBPL，顺序即语义。正则写错、位置写错
// （放在 home 写放行之前）都不会报错，只会静默放行 —— 而这里静默放行的东西是 api_key。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultPolicyOpensHarnessDirButDeniesSecrets(t *testing.T) {
	if !Available() {
		t.Skip("sandbox-exec 不可用")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfgDir := filepath.Join(home, ".go-code")
	if err := os.MkdirAll(filepath.Join(cfgDir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	// 普通数据（必须可读）与密钥文件（必须 deny，含备份）。
	plain := filepath.Join(cfgDir, "sessions", "s1.jsonl")
	if err := os.WriteFile(plain, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := map[string]string{
		filepath.Join(cfgDir, "settings.json"):                `{"api_key":"SECRET-A"}`,
		filepath.Join(cfgDir, "settings.json.bak-pre-prices"): `{"api_key":"SECRET-B"}`,
		filepath.Join(cfgDir, "keys.json"):                    `{"k":"SECRET-C"}`,
	}
	for p, body := range secrets {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sb, err := NewSeatbelt(t.TempDir(), WithHomeWrite())
	if err != nil {
		t.Fatalf("NewSeatbelt: %v", err)
	}
	run := func(cmd string) string {
		out, _ := sb.Run(t.Context(), ExecSpec{Command: cmd})
		return out
	}
	// 1) 目录里的普通数据可读。
	if out := run("cat " + plain); !strings.Contains(out, "hello") {
		t.Fatalf("~/.go-code 已整体开放，普通数据应可读；实际: %q", out)
	}
	// 2) 三个密钥文件都读不到（含备份）。
	for p, body := range secrets {
		out := run("cat " + p)
		if strings.Contains(out, body) {
			t.Fatalf("密钥泄漏：%s 的内容出现在沙箱输出里: %q", p, out)
		}
		if !IsSeatbeltBlocked(out) {
			t.Fatalf("%s 应被沙箱拦截，实际输出: %q", p, out)
		}
	}
	// 3) 密钥文件也不能被写（写入等价于投毒：下一次启动会读它）。
	if out := run("echo pwned > " + filepath.Join(cfgDir, "keys.json")); !IsSeatbeltBlocked(out) {
		t.Fatalf("keys.json 应禁止写，实际输出: %q", out)
	}
}
