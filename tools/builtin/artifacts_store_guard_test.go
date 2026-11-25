package builtin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 全局产物库的**内部文件**对模型读写都拒绝，产物**源码**照常读写（迁移契约 §5）。
//
// 为什么内部读也拒绝（这不直观，但结论明确）：blobs/<hash> 是二进制、manifest.json 是
// 宿主私有格式。放开读只会培养"模型自己解析我们的私有格式"的耦合 —— 需要的信息
// 一律由 artifact_* 工具以结构化形式给出。
//
// 本文件钉四件事：
//  1. 库内部（index.json / blobs / art_*/…）相对与绝对路径都拒，错误码 ARTIFACT_STORE_READONLY；
//  2. 软链接桥（ln -s <root> innocent）逃不出去（词法判定会被它绕过）；
//  3. `<root>/<slug>/...` 产物源码照常读写（闸不能误伤模型的正经写面）；
//  4. 库外的邻居（包括名字像 `.artifacts` 的目录）不受影响。
func TestArtifactStoreRejectsReadAndWrite(t *testing.T) {
	ws := t.TempDir()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "art_00000000", "v1"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(root, "art_00000000", "v1", "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ft := NewFileTools(ws).WithArtifactsRoot(root)
	ctx := context.Background()

	// ① 库内部写 → 拒绝，且错误码打头
	_, err := toolByName(t, ft, "write_file").Call(ctx, "write_file",
		`{"path":`+jsonStr(manifest)+`,"content":"{}"}`)
	if err == nil {
		t.Fatal("write_file 改动了版本库清单（模型可以篡改版本）")
	}
	if !strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
		t.Fatalf("错误码不是 ARTIFACT_STORE_READONLY 打头: %v", err)
	}
	var roErr *ArtifactStoreReadOnlyError
	if !errors.As(err, &roErr) || roErr.Code() != ArtifactStoreReadOnlyCode {
		t.Fatalf("错误类型不对（上层无法按 code 分支）: %#v", err)
	}
	if !errors.Is(err, ErrArtifactStoreReadOnly) {
		t.Fatal("errors.Is(err, ErrArtifactStoreReadOnly) 不成立")
	}
	// 清单内容没变（拒绝必须发生在写盘之前）。
	if b, _ := os.ReadFile(manifest); string(b) != `{"version":1}` {
		t.Fatalf("被拒绝的写入居然改了磁盘: %s", b)
	}

	// ② 库内部读 → 同样拒绝
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":`+jsonStr(manifest)+`}`); err == nil || !strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
		t.Fatalf("read_file 读了版本库（应返回 ARTIFACT_STORE_READONLY）: %v", err)
	}
	// 整个库根也不许列
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":`+jsonStr(root)+`}`); err == nil || !strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
		t.Fatalf("read_file 列了版本库目录: %v", err)
	}

	// ③ 软链接桥：词法上不在库根下，真实目标在。
	link := filepath.Join(ws, "innocent")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("本环境无法建软链接: %v", err)
	}
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":"innocent/art_00000000/v1/manifest.json"}`); err == nil ||
		!strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
		t.Fatalf("软链接桥绕过了版本库闸: %v", err)
	}

	// ④ 产物源码照常读写（模型写不了产物源码 = 整个产物能力不成立）。
	if _, err := toolByName(t, ft, "write_file").Call(ctx, "write_file",
		`{"path":`+jsonStr(filepath.Join(root, "landing", "index.html"))+`,"content":"<h1>ok</h1>"}`); err != nil {
		t.Fatalf("产物源码被误伤: %v", err)
	}
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":"landing/index.html"}`); err == nil {
		t.Fatal("相对路径不该锚到全局根（它锚的是工作区根）")
	}
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":`+jsonStr(filepath.Join(root, "landing", "index.html"))+`}`); err != nil {
		t.Fatalf("产物源码读不了: %v", err)
	}
}

// 门面函数的行为要能被单测直接钉住（bridge 侧也用它做统一判定）。
func TestDenyArtifactStorePath(t *testing.T) {
	root := "/tmp/artifacts-guard"
	cases := []struct {
		path   string
		expect bool
	}{
		{root, true},
		{filepath.Join(root, "index.json"), true},
		{filepath.Join(root, "index.journal"), true},
		{filepath.Join(root, "LOCK"), true},
		{filepath.Join(root, "blobs", "ab", "abcd"), true},
		{filepath.Join(root, "idx", "bypath", "x.json"), true},
		{filepath.Join(root, "scratch", "draft", "a.txt"), true},
		{filepath.Join(root, "exports", "a.html"), true},
		{filepath.Join(root, "art_00000000", "v1", "manifest.json"), true},
		{filepath.Join(root, "landing", "index.html"), false}, // 产物源码：放行
		{filepath.Join(root, "landing", "boards", "home.html"), false},
		{root + "x", false}, // 前缀相同但不是它
		{"/tmp/ws-guard/.artifactsx", false},
		{"/tmp/ws-guard", false},
	}
	for _, c := range cases {
		err := denyArtifactStorePath(root, c.path, PathWrite)
		if c.expect && err == nil {
			t.Fatalf("%s 应被拒绝", c.path)
		}
		if !c.expect && err != nil {
			t.Fatalf("%s 不应被拒绝: %v", c.path, err)
		}
	}
	// 没有全局根时（库的独立用法）不做该判定，不能凭空拒绝一切。
	if err := denyArtifactStorePath("", filepath.Join(root, "index.json"), PathWrite); err != nil {
		t.Fatalf("空 root 不该触发版本库闸: %v", err)
	}
}

// 生产形态：全局根在 `~/.go-code/artifacts`（受保护配置目录之下）。
//
// 这条用例钉的是"两档判定不能互相覆盖"：<root>/<slug>/... 必须绕过 ~/.go-code 的
// 配置保护（否则模型写不了产物源码），而库内部仍要被 ARTIFACT_STORE_READONLY 拦住
// （否则 write_file 可以改坏 index.json / blob）。
func TestArtifactSourceWritableUnderHomeConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := filepath.Join(home, ".go-code", "artifacts")
	ws := t.TempDir()
	ft := NewFileTools(ws).WithArtifactsRoot(root)
	ctx := context.Background()

	write := func(rel string) error {
		_, err := toolByName(t, ft, "write_file").Call(ctx, "write_file",
			`{"path":`+jsonStr(filepath.Join(root, rel))+`,"content":"x"}`)
		return err
	}

	// 产物源码：可写（含新目录，write_file 自己建父目录）。
	if err := write(filepath.Join("landing", "index.html")); err != nil {
		t.Fatalf("产物源码写不了（~/.go-code 保护误伤）: %v", err)
	}
	// 库内部：全部拒绝。
	for _, rel := range []string{
		"index.json", "index.journal", "LOCK",
		filepath.Join("idx", "bypath", "x.json"),
		filepath.Join("blobs", "ab", "abcd"),
		filepath.Join("scratch", "draft", "a.txt"),
		filepath.Join("exports", "a.html"),
		filepath.Join("art_01234567", "v1", "manifest.json"),
	} {
		err := write(rel)
		if err == nil || !strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
			t.Fatalf("库内部 %s 应被 ARTIFACT_STORE_READONLY 拒绝，得到 %v", rel, err)
		}
	}
	// 没有 ArtifactsRoot 的装配（Hub）仍然整段保护 ~/.go-code：源码也写不了。
	plain := NewFileTools(ws)
	if _, err := toolByName(t, plain, "write_file").Call(ctx, "write_file",
		`{"path":`+jsonStr(filepath.Join(root, "landing", "hub.html"))+`,"content":"x"}`); err == nil {
		t.Fatal("未注入 ArtifactsRoot 的装配不该能写 ~/.go-code/artifacts")
	}
}
