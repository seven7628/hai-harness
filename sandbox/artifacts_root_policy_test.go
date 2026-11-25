package sandbox

// artifacts_root_policy_test.go —— 全局产物根的沙箱写面（Phase 2 迁移契约 §5）。
//
// 为什么要钉策略文本（而不是只跑一次真实命令）：WithArtifactsRoot 的语义全在 SBPL 的
// **顺序**里 —— 先把 `<root>` 当 open subpath 重开（源码可读写），再在末尾逐条 deny
// 库内部名字（后规则胜）。顺序错了的表现是"沙箱里能把 index.json 改坏"，而那要等真
// 版本库坏掉才看得见。
//
// 不启动 seatbelt（策略字符串是纯函数），因此这个用例在 CI 的任意平台都能跑。

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSeatbeltArtifactsRootWritesSourcesOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), ".go-code", "artifacts")
	s := &Seatbelt{Home: t.TempDir(), Workspace: t.TempDir(), artifactsExtra: []string{root}}
	s.artifactsRoots = []string{root}
	s.Policy = s.buildPolicy()
	policy := s.Policy

	// 1) 根被重开（源码可读写）：allow read+write subpath root。
	if !strings.Contains(policy, `(allow file-write* (subpath "`+root+`"))`) {
		t.Fatalf("全局产物根没有被重开（源码写不了）:\n%s", policy)
	}
	// 2) 库内部逐条 deny-write。
	for _, name := range []string{"index.json", "index.journal", "LOCK", "idx", "blobs", "scratch", "exports"} {
		want := `(deny file-write* (subpath "` + filepath.Join(root, name) + `"))`
		if !strings.Contains(policy, want) {
			t.Fatalf("缺少库内部写拒绝 %s:\n%s", name, policy)
		}
	}
	// 3) art_<id>/ 用 regex 盖住（无法用 subpath 列举）。
	// 策略里用 %q 输出，反斜杠会被再转义一层（SBPL 里 #"..." 的内容才是正则本身）。
	regexRoot := strings.ReplaceAll(regexp.QuoteMeta(root), `\`, `\\`)
	if !strings.Contains(policy, `(deny file-write* (regex #"^`+regexRoot+`/art_[0-9a-f]+(/|$)"))`) {
		t.Fatalf("缺少 art_<id>/ 的写拒绝:\n%s", policy)
	}
	// 4) deny 必须排在 allow 之后（SBPL 后规则胜）。
	allowAt := strings.Index(policy, `(allow file-write* (subpath "`+root+`"))`)
	denyAt := strings.Index(policy, `(deny file-write* (subpath "`+filepath.Join(root, "index.json")+`"))`)
	if allowAt < 0 || denyAt < 0 || denyAt < allowAt {
		t.Fatalf("deny 必须在 allow 之后（allow=%d deny=%d）", allowAt, denyAt)
	}
}

func TestDefaultArtifactsRootEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HAI_ARTIFACTS_DIR", dir)
	if got := DefaultArtifactsRoot(); got != dir {
		t.Fatalf("DefaultArtifactsRoot() = %q, want %q", got, dir)
	}
}
