package harnesscfg

import (
	"regexp"
	"testing"
)

// 判据本身的自测：这是"沙箱 / 文件工具 / codemode / @引用"共用的唯一实现，
// 它错了四个后端会一起错（而且错的方向是静默放行密钥）。
func TestIsSecretPath(t *testing.T) {
	cfg := "/home/u/.go-code"
	secret := []string{
		"/home/u/.go-code/settings.json",
		"/home/u/.go-code/keys.json",
		"/home/u/.go-code/settings.json.bak",
		"/home/u/.go-code/settings.json.bak-pre-prices",
	}
	for _, p := range secret {
		if !IsSecretPath(cfg, p) {
			t.Errorf("%s 应受保护", p)
		}
	}
	open := []string{
		// 目录其余内容整体开放（2026-12 用户决策）：会话/事件/指标/记忆/插件/运行时/缓存。
		"/home/u/.go-code/sessions/s1.jsonl",
		"/home/u/.go-code/events/x/s1.jsonl",
		"/home/u/.go-code/metrics.jsonl",
		"/home/u/.go-code/memory/repos/r/MEMORY.md",
		"/home/u/.go-code/plugins/browser/package.json",
		"/home/u/.go-code/runtime/python/venv/bin/python",
		"/home/u/.go-code/previews/abc/index.html",
		"/home/u/.go-code",
		// 子目录里的同名文件是用户数据，不是密钥。
		"/home/u/.go-code/sessions/s1/settings.json",
		"/home/u/.go-code/settings.json.dir/x",
		// 前缀陷阱。
		"/home/u/.go-codeevil/keys.json",
		"/home/u/.go-code-2/settings.json",
	}
	for _, p := range open {
		if IsSecretPath(cfg, p) {
			t.Errorf("%s 不该受保护", p)
		}
	}
}

// SecretPathRegex 与 IsSecretPath 必须同判据：前者给 SBPL，后者给 Go 侧。
// （Go 的 RE2 与 sandbox 的 POSIX ERE 在"锚定 + 转义 + 交替"这一个子集上一致，
// 真机验收在 sandbox/secret_files_darwin_test.go。）
func TestSecretPathRegexMatchesSameSet(t *testing.T) {
	cfg := "/home/u/.go-code"
	re := regexp.MustCompile(SecretPathRegex("/home/u"))
	cases := map[string]bool{
		"/home/u/.go-code/settings.json":             true,
		"/home/u/.go-code/settings.json.bak-pre-x":   true,
		"/home/u/.go-code/keys.json":                 true,
		"/home/u/.go-code/sessions/s1/settings.json": false,
		"/home/u/.go-code/metrics.jsonl":             false,
		"/home/u/.go-codeevil/keys.json":             false,
		"/home/u/.go-code/settings.jsonx":            false,
		"/home/u/.go-code/previews/a/index.html":     false,
	}
	for p, want := range cases {
		if got := re.MatchString(p); got != want {
			t.Errorf("%s: regex=%v, 期望 %v (pattern=%s)", p, got, want, re.String())
		}
		if want != IsSecretPath(cfg, p) {
			t.Errorf("%s: regex 与 IsSecretPath 判据不一致", p)
		}
	}
}
