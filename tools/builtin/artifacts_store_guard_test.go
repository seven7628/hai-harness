package builtin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 版本库（<ws>/.artifacts/）对模型**读写都**拒绝（§12.2 M18）。
//
// 为什么读也拒绝（这不直观，但结论明确）：blobs/<hash> 是二进制、manifest.json 是
// 宿主私有格式。放开读只会培养"模型自己解析我们的私有格式"的耦合 —— 需要的信息
// 一律由 artifact_* 工具以结构化形式给出。所以"读放行"不是方便，是负债。
//
// 本文件钉四件事：
//  1. 相对路径写 → 被拒，且错误码打头是 ARTIFACT_STORE_READONLY；
//  2. 绝对路径读 → 同样被拒（两条分支一个判据，与 denyHarnessConfigPath 同因）；
//  3. 软链接桥（ln -s .artifacts x）逃不出去（词法判定会被它绕过）；
//  4. 工作区其它路径（尤其是 artifacts/ 产物区）照常读写 —— 闸不能误伤邻居。
func TestArtifactStoreRejectsReadAndWrite(t *testing.T) {
	ws := t.TempDir()
	store := filepath.Join(ws, ".artifacts")
	if err := os.MkdirAll(filepath.Join(store, "art_00000000", "v1"), 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(store, "art_00000000", "v1", "manifest.json")
	if err := os.WriteFile(manifest, []byte(`{"version":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ft := NewFileTools(ws)
	ctx := context.Background()

	// ① 相对路径写 → 拒绝，且错误码打头
	_, err := toolByName(t, ft, "write_file").Call(ctx, "write_file",
		`{"path":".artifacts/art_00000000/v1/manifest.json","content":"{}"}`)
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

	// ② 绝对路径读 → 同样拒绝
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":`+jsonStr(manifest)+`}`); err == nil || !strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
		t.Fatalf("read_file 读了版本库（应返回 ARTIFACT_STORE_READONLY）: %v", err)
	}
	// 整个 .artifacts 目录本身也不许列
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":".artifacts"}`); err == nil || !strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
		t.Fatalf("read_file 列了版本库目录: %v", err)
	}

	// ③ 软链接桥：词法上不在 .artifacts 下，真实目标在。
	link := filepath.Join(ws, "innocent")
	if err := os.Symlink(store, link); err != nil {
		t.Skipf("本环境无法建软链接: %v", err)
	}
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":"innocent/art_00000000/v1/manifest.json"}`); err == nil ||
		!strings.HasPrefix(err.Error(), ArtifactStoreReadOnlyCode) {
		t.Fatalf("软链接桥绕过了版本库闸: %v", err)
	}

	// ④ 邻居不受影响：产物区（artifacts/）照常读写。
	if _, err := toolByName(t, ft, "write_file").Call(ctx, "write_file",
		`{"path":"artifacts/landing/index.html","content":"<h1>ok</h1>"}`); err != nil {
		t.Fatalf("产物区被误伤（模型写不了产物区 = V2 整个不成立）: %v", err)
	}
	if _, err := toolByName(t, ft, "read_file").Call(ctx, "read_file",
		`{"path":"artifacts/landing/index.html"}`); err != nil {
		t.Fatalf("产物区读不了: %v", err)
	}
}

// 门面函数的行为要能被单测直接钉住（bridge 侧也用它做统一判定）。
func TestDenyArtifactStorePath(t *testing.T) {
	ws := "/tmp/ws-guard"
	store := filepath.Join(ws, ".artifacts")
	cases := []struct {
		path   string
		expect bool
	}{
		{store, true},
		{filepath.Join(store, "index.json"), true},
		{filepath.Join(store, "blobs", "ab", "abcd"), true},
		{filepath.Join(ws, ".artifactsx"), false}, // 前缀相同但不是它
		{filepath.Join(ws, "artifacts", "index.html"), false},
		{ws, false},
	}
	for _, c := range cases {
		err := denyArtifactStorePath(ws, c.path, PathWrite)
		if c.expect && err == nil {
			t.Fatalf("%s 应被拒绝", c.path)
		}
		if !c.expect && err != nil {
			t.Fatalf("%s 不应被拒绝: %v", c.path, err)
		}
	}
	// 没有 workspace 时（库的独立用法）不做该判定，不能凭空拒绝一切。
	if err := denyArtifactStorePath("", store, PathWrite); err != nil {
		t.Fatalf("空 root 不该触发版本库闸: %v", err)
	}
}
