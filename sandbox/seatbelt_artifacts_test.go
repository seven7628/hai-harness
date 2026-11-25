//go:build darwin

package sandbox

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 全局产物库（docs/GLOBAL_ARTIFACTS_MIGRATION_2026-11-24.md §1）在沙箱侧的口径：
//
//	<root>/<slug>/      项目会话的 bash/python 可读写（源码就是产物本体）
//	<root>/index.json   记账文件，写拒绝、读放行
//	<root>/blobs/…      内容寻址内容，写拒绝、读放行
//	<root>/art_<id>/…   版本目录（发布后才有），写拒绝、读放行
//
// 为什么必须由 Seatbelt 兜底而不是只靠 tools 闸：`bash "echo x > index.json"` /
// python 直接 open 都**不经过** tools/builtin 的路径闸 —— 工具闸挡的是"模型声明要改
// 版本库"，Seatbelt 挡的是"任何子进程真的改了它"。
//
// 三层证据（缺一层就会"测试绿但线上漏"）：
//  1. 策略字符串：规则写没写、顺序对不对（纯函数，不需要 sandbox-exec）；
//  2. 构造期归一：WithArtifactsRoot → ArtifactsRoot（真实路径、显式 deny 优先）；
//  3. 真实执行：sandbox-exec 下写源码成功、写索引/blob/art_* 被 EPERM、读 blobs 成功。

// ——————————————————————— ① 策略字符串 ———————————————————————

func TestSeatbeltPolicyArtifactStoreRules(t *testing.T) {
	root := "/tmp/policy-artifacts"
	s := &Seatbelt{
		Home:          "/tmp/policy-home",
		Workspace:     "/tmp/policy-ws",
		ArtifactsRoot: root,
	}
	pol := s.buildPolicy()

	mustHave := []string{
		// 整根读 + 整根写（源码 <root>/<slug>/ 就在这棵子树里）
		fmt.Sprintf("(allow file-read* (subpath %q))", root),
		fmt.Sprintf("(allow file-write* (subpath %q))", root),
		// 记账文件：字面量
		fmt.Sprintf("(deny file-write* (literal %q))", filepath.Join(root, "index.json")),
		fmt.Sprintf("(deny file-write* (literal %q))", filepath.Join(root, "index.journal")),
		fmt.Sprintf("(deny file-write* (literal %q))", filepath.Join(root, "LOCK")),
		// 内部目录：subpath
		fmt.Sprintf("(deny file-write* (subpath %q))", filepath.Join(root, "idx")),
		fmt.Sprintf("(deny file-write* (subpath %q))", filepath.Join(root, "blobs")),
		fmt.Sprintf("(deny file-write* (subpath %q))", filepath.Join(root, "scratch")),
		fmt.Sprintf("(deny file-write* (subpath %q))", filepath.Join(root, "exports")),
		// 版本目录：正则（会话开始后才创建，枚举必然过期；不能用 {m,n} 量词）
		fmt.Sprintf("(deny file-write* (regex %q))", artifactStoreWriteDenyRegex(root)),
	}
	for _, want := range mustHave {
		if !strings.Contains(pol, want) {
			t.Fatalf("策略缺少规则 %s:\n%s", want, pol)
		}
	}
	if strings.Contains(artifactStoreWriteDenyRegex(root), "{") {
		t.Fatalf("写拒绝正则里出现了 {m,n} 量词 —— seatbelt 不支持（实测静默不匹配）: %s", artifactStoreWriteDenyRegex(root))
	}
	// 顺序即语义：整根写放行必须在所有 deny-write 之前（SBPL 后规则胜）。
	allowW := strings.Index(pol, fmt.Sprintf("(allow file-write* (subpath %q))", root))
	for _, name := range append(append([]string{}, artifactStoreDenyFiles...), artifactStoreDenyDirs...) {
		var rule string
		if strings.Contains(name, ".") || name == "LOCK" {
			rule = fmt.Sprintf("(deny file-write* (literal %q))", filepath.Join(root, name))
		} else {
			rule = fmt.Sprintf("(deny file-write* (subpath %q))", filepath.Join(root, name))
		}
		di := strings.Index(pol, rule)
		if di < 0 || di < allowW {
			t.Fatalf("deny 规则不在整根写放行之后（会被覆盖）：%s", rule)
		}
	}
	// 没有 ArtifactsRoot 时一条都不该出现（Hub/插件沿用既有边界）。
	plain := (&Seatbelt{Home: "/tmp/h", Workspace: "/tmp/w"}).buildPolicy()
	if strings.Contains(plain, "policy-artifacts") {
		t.Fatalf("未传 WithArtifactsRoot 时策略里出现了产物库规则:\n%s", plain)
	}
}

// ——————————————————————— ② 构造期归一 ———————————————————————

func TestNewSeatbeltArtifactsRoot(t *testing.T) {
	if !Available() {
		t.Skip("本机没有 sandbox-exec，跳过（Linux/CI 容器）")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".go-code", "artifacts")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()

	sb, err := NewSeatbelt(ws, WithNoProbe(), WithArtifactsRoot(root))
	if err != nil {
		t.Fatalf("NewSeatbelt: %v", err)
	}
	want := resolveRealPath(root)
	if sb.ArtifactsRoot != want {
		t.Fatalf("ArtifactsRoot = %q, want %q", sb.ArtifactsRoot, want)
	}
	if !strings.Contains(sb.Policy, fmt.Sprintf("(allow file-write* (subpath %q))", want)) {
		t.Fatalf("策略里没有产物库写放行:\n%s", sb.Policy)
	}

	// 显式敏感路径命中整根 → 不放行（显式 deny 意图优先），但版本库 deny 也不写
	//（没有 allow 就没有"读开源码"这回事，整棵保持 .go-code 的 deny）。
	sb2, err := NewSeatbelt(ws, WithNoProbe(), WithArtifactsRoot(root), WithSensitivePaths([]string{root}))
	if err != nil {
		t.Fatalf("NewSeatbelt(sensitive): %v", err)
	}
	if sb2.ArtifactsRoot != "" {
		t.Fatalf("显式 deny 命中产物库根时不该设置 ArtifactsRoot: %q", sb2.ArtifactsRoot)
	}
}

// ——————————————————————— ③ 真实执行 ———————————————————————

// setupArtifactStore 造一棵真实的全局产物库（HOME 临时 + 默认 .go-code/artifacts 布局）。
func setupArtifactStore(t *testing.T) (home, root string) {
	t.Helper()
	home = t.TempDir()
	root = filepath.Join(home, ".go-code", "artifacts")
	for _, dir := range []string{
		filepath.Join(root, "landing"),
		filepath.Join(root, "blobs", "ab"),
		filepath.Join(root, "art_0123456789ab", "v1"),
		filepath.Join(root, "idx", "bypath"),
		filepath.Join(root, "scratch"),
		filepath.Join(root, "exports"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(root, "landing", "index.html"):                   "<html>v1</html>",
		filepath.Join(root, "index.json"):                              `{"artifacts":{}}`,
		filepath.Join(root, "index.journal"):                           "",
		filepath.Join(root, "LOCK"):                                    "",
		filepath.Join(root, "blobs", "ab", "blob1"):                    "blob-content",
		filepath.Join(root, "art_0123456789ab", "v1", "manifest.json"): `{"entry":"landing/index.html"}`,
		filepath.Join(home, ".go-code", "settings.json"):               `{"api_key":"secret"}`,
	}
	for p, body := range files {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return home, root
}

func TestSeatbeltArtifactStoreBehavior(t *testing.T) {
	if !Available() {
		t.Skip("本机没有 sandbox-exec，跳过（Linux/CI 容器）")
	}
	home, root := setupArtifactStore(t)
	t.Setenv("HOME", home)
	t.Setenv("HAI_ARTIFACTS_DIR", "") // 走默认 $HOME/.go-code/artifacts
	ws := t.TempDir()

	sb, err := NewSeatbelt(ws, WithNoProbe(), WithArtifactsRoot(root))
	if err != nil {
		t.Fatalf("NewSeatbelt: %v", err)
	}
	run := func(cmd string) (int, string) {
		t.Helper()
		code := 0
		out, err := sb.Run(context.Background(), ExecSpec{Command: cmd, Cwd: ws, Timeout: 20 * time.Second, ExitCode: &code})
		if err != nil {
			t.Fatalf("Run(%q): %v", cmd, err)
		}
		return code, out
	}
	allow := func(name, cmd string) {
		t.Helper()
		if code, out := run(cmd); code != 0 {
			t.Fatalf("%s 应该放行，实际 exit=%d: %s", name, code, out)
		}
	}
	deny := func(name, cmd string) {
		t.Helper()
		if code, out := run(cmd); code == 0 {
			t.Fatalf("%s 应该被拒绝，实际成功: %s", name, out)
		}
	}

	// ① 写 slug 源码 OK —— 这是 Agent 的日常工作（write_file 之外还有 bash/python）。
	allow("改已有 slug 的源码", fmt.Sprintf("printf 'ok' > %q", filepath.Join(root, "landing", "index.html")))
	// ② 新建 slug OK —— slug 是动态的，策略不能按 slug 枚举。
	allow("新建 slug 并写源码", fmt.Sprintf("mkdir -p %q && printf 'ok' > %q",
		filepath.Join(root, "fresh-slug"), filepath.Join(root, "fresh-slug", "index.html")))
	// ③ 写记账文件被拒。
	deny("写 index.json", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "index.json")))
	deny("写 index.journal", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "index.journal")))
	deny("写 LOCK", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "LOCK")))
	// ④ 写版本库内部目录被拒。
	deny("写 blobs", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "blobs", "ab", "new.bin")))
	deny("写 idx", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "idx", "bypath", "k")))
	deny("写 scratch", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "scratch", "draft.txt")))
	deny("写 exports", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "exports", "x.txt")))
	// ⑤ 写/建 art_* 版本目录被拒（正则那条；会话开始后才创建的目录也拦住）。
	deny("写已有版本目录", fmt.Sprintf("printf 'x' > %q", filepath.Join(root, "art_0123456789ab", "v1", "manifest.json")))
	deny("新建版本目录", fmt.Sprintf("mkdir -p %q", filepath.Join(root, "art_deadbeef")))
	// ⑥ 读按旧语义放行：blobs 与 manifest 是管理页/预览宿主的读源。
	if code, out := run(fmt.Sprintf("cat %q", filepath.Join(root, "blobs", "ab", "blob1"))); code != 0 || !strings.Contains(out, "blob-content") {
		t.Fatalf("读 blobs 应该放行: exit=%d out=%q", code, out)
	}
	if code, _ := run(fmt.Sprintf("cat %q", filepath.Join(root, "art_0123456789ab", "v1", "manifest.json"))); code != 0 {
		t.Fatalf("读版本 manifest 应该放行: exit=%d", code)
	}
	// ⑦ 回归：放行整根没有把 ~/.go-code 的其它敏感路径一并打开。
	deny("写 .go-code/settings.json", fmt.Sprintf("printf 'x' > %q", filepath.Join(home, ".go-code", "settings.json")))
	if _, err := os.Stat(filepath.Join(home, ".go-code", "settings.json")); err != nil {
		t.Fatalf("settings.json 不该被删/改: %v", err)
	}
}
