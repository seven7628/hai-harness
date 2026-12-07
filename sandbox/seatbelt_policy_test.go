//go:build darwin

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 预览产物缓存（~/.go-code/previews）在沙箱侧必须是「读开、写关」。
//
// 为什么审这条字符串：策略是拼出来的 SBPL，**顺序即语义**（后规则胜）。写错位置的
// 后果不是报错而是静默放行 —— 例如把只读子树也塞进 OpenSubpaths，读能过、写也能过，
// 一切看起来都正常，直到有人在缓存里换掉 index.html。
//
// 断言对象是 buildPolicy 的输出（纯函数），不起子进程、不依赖 sandbox-exec 可用。
func TestSeatbeltPolicyMakesPreviewsReadOnly(t *testing.T) {
	home := "/tmp/policy-home"
	previews := "/tmp/policy-home/.go-code/previews"
	s := &Seatbelt{
		Home:             home,
		Workspace:        "/tmp/policy-ws",
		Sensitive:        []string{"/tmp/policy-home/.go-code"},
		OpenSubpaths:     []string{"/tmp/policy-home/.go-code/plugins"},
		ReadOnlySubpaths: []string{previews},
	}
	pol := s.buildPolicy()

	readAllow := `(allow file-read* (subpath "` + previews + `"))`
	writeDeny := `(deny file-write* (subpath "` + previews + `"))`
	if !strings.Contains(pol, readAllow) {
		t.Fatalf("策略里没有 previews 的读放行（前端会读不回产物）:\n%s", pol)
	}
	if !strings.Contains(pol, writeDeny) {
		t.Fatalf("策略里没有 previews 的写拒绝（bash 可以改写缓存 = 伪造预览）:\n%s", pol)
	}
	// 顺序即语义：写拒绝必须在读放行之后，且之后不能再出现任何 allow file-write*。
	di := strings.Index(pol, writeDeny)
	if ri := strings.Index(pol, readAllow); ri > di {
		t.Fatalf("deny 写在 allow 之前，SBPL 后规则胜会让它失效")
	}
	if tail := pol[di:]; strings.Contains(tail, "(allow file-write*") {
		t.Fatalf("previews 的写拒绝之后还有 file-write 放行（后规则胜 → 写又被打开）:\n%s", tail)
	}
	// 不相交是前提：previews 若同时出现在读写放行里，"只读"就自相矛盾。
	for _, p := range s.ReadOnlySubpaths {
		if strings.Contains(pol, `(allow file-write* (subpath "`+p+`"))`) {
			t.Fatalf("只读子树 %s 同时被读写放行", p)
		}
	}
}

// 默认策略的口径（2026-12 用户决策）：**不 deny 任何目录**，只 deny 配置目录直属的
// 两个密钥文件（settings.json* / keys.json*），且那条 deny 必须是策略里**最后**一条
// —— home 可写时，更早的 deny 会被后面的 allow file-write* 覆盖掉。
//
// 断言对象是 buildPolicy 的输出（纯函数），不起子进程；真跑 sandbox-exec 的验收在
// open_subpaths_test.go 的 TestDefaultPolicyOpensHarnessDirButDeniesSecrets。
func TestDefaultPolicyOnlyDeniesSecretFiles(t *testing.T) {
	if len(defaultSensitivePaths) != 0 {
		t.Fatalf("默认敏感目录清单应为空（~/.go-code 整体开放），实际: %v", defaultSensitivePaths)
	}
	// 目录本身仍要**可写**（受管 Python 运行时的 venv/__pycache__、会话/事件日志）：
	// home 默认只读，靠这一项给写授权。只读 carve-out 为空（previews 也放开了）。
	if len(defaultOpenSubpaths) != 1 || defaultOpenSubpaths[0] != ".go-code" {
		t.Fatalf("默认写授权应只有配置目录本身，实际: %v", defaultOpenSubpaths)
	}
	if len(defaultReadOnlyOpenSubpaths) != 0 {
		t.Fatalf("默认只读 carve-out 应为空，实际: %v", defaultReadOnlyOpenSubpaths)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".go-code"), 0o700); err != nil {
		t.Fatal(err)
	}
	sb, err := NewSeatbelt(t.TempDir(), WithHomeWrite(), WithNoProbe())
	if err != nil {
		t.Fatalf("NewSeatbelt: %v", err)
	}
	pol := sb.Policy
	secretDeny := fmt.Sprintf("(deny file-read* file-write* (regex %q))", sb.SecretRegex)
	di := strings.Index(pol, secretDeny)
	if di < 0 {
		t.Fatalf("策略里没有密钥文件 deny（settings.json/keys.json 会可读）:\n%s", pol)
	}
	// home 的写放行必须排在它之前，否则 deny 形同虚设。
	hw := strings.Index(pol, fmt.Sprintf("(allow file-write* (subpath %q))", resolveRealPath(home)))
	if hw < 0 || hw > di {
		t.Fatalf("密钥 deny 必须排在 home 写放行之后（hw=%d deny=%d）", hw, di)
	}
	// deny 之后不许再有 file-write 放行。
	if tail := pol[di+len(secretDeny):]; strings.Contains(tail, "(allow file-write*") {
		t.Fatalf("密钥 deny 之后仍有写放行（后规则胜 → 又被打开）:\n%s", tail)
	}
	if len(sb.SecretFiles) == 0 {
		t.Skip("本机没有密钥文件可枚举（SecretFiles 由存在的文件构成）")
	}
}
