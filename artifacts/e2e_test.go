package artifacts_test

// E1：Go 侧端到端（store ↔ 命令面 ↔ 检测产出的形状）
//
// 为什么要有这一层：`store_test.go` 测的是存储内部（哈希/日志/对账），
// `artifact_commands_test.go` 测的是命令参数解析；两者都绿也不代表「一条真实 run
// 产出的文件 → 发布 → 列表 → 改标题 → 删除 → 重启」这条链是通的。
// 本文件只走**公开 API**，并且刻意模拟"文件是 bash 写出来的"（os.WriteFile），
// 以钉住「发布不依赖工具 hook」这个前提（§8.3 / D13）。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

// writeWorkspaceFile 模拟"任意进程写盘"：不经过任何工具，也不产生结构化 Diff。
func writeWorkspaceFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", rel, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// readAllUnder 把一批相对路径读成 Files（模拟发布时的"快照当前盘上内容"）。
func readAllUnder(t *testing.T, root string, rels ...string) map[string][]byte {
	t.Helper()
	out := make(map[string][]byte, len(rels))
	for _, rel := range rels {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		out[rel] = b
	}
	return out
}

const e2eWSKey = "ws_e2e"

func TestE1PublishListRenameDeleteAndRestart(t *testing.T) {
	root := t.TempDir()
	store, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("open: %v", err)
	}

	// —— ① 模拟 bash 生成的页面（两个文件：入口 + 依赖）——
	writeWorkspaceFile(t, root, "artifacts/demo/index.html", "<!doctype html><link rel=stylesheet href=style.css><h1>你好</h1>")
	writeWorkspaceFile(t, root, "artifacts/demo/style.css", "h1{color:#333}")

	art, ver, err := store.Publish(artifacts.PublishRequest{
		WSKey:      e2eWSKey,
		Entry:      "artifacts/demo/index.html",
		Type:       "html",
		Title:      "演示页",
		Files:      readAllUnder(t, root, "artifacts/demo/index.html", "artifacts/demo/style.css"),
		DeclaredBy: "tool",
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if art.ID == "" || ver.Version != 1 || ver.VersionID == "" {
		t.Fatalf("bad publish result: %+v %+v", art, ver)
	}
	if art.FileCount != 2 {
		t.Fatalf("file_count = %d, want 2", art.FileCount)
	}

	// —— ② 列表能看见（管理页读的就是这条）——
	list, err := store.List(e2eWSKey)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 || list[0].ID != art.ID || list[0].Title != "演示页" {
		t.Fatalf("list = %+v", list)
	}

	// —— ③ 同内容重复 publish 必须幂等（脚本重复发布会刷版本号）——
	_, ver2, err := store.Publish(artifacts.PublishRequest{
		WSKey: e2eWSKey, Entry: "artifacts/demo/index.html", Type: "html", Title: "演示页",
		Files: readAllUnder(t, root, "artifacts/demo/index.html", "artifacts/demo/style.css"),
	})
	if err != nil {
		t.Fatalf("republish: %v", err)
	}
	if ver2.Version != 1 || ver2.VersionID != ver.VersionID {
		t.Fatalf("重复发布应幂等：got v%d %s, want v1 %s", ver2.Version, ver2.VersionID, ver.VersionID)
	}

	// —— ④ 改标题：只改元数据，ID 不变 ——
	if err := store.Rename(art.ID, "演示页（改）"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	got, err := store.Get(art.ID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Title != "演示页（改）" || got.ID != art.ID || got.Entry != "artifacts/demo/index.html" {
		t.Fatalf("rename 语义错：%+v", got)
	}

	// —— ⑤ 封面：写入后能读回（管理页卡片依赖这条）——
	coverBytes := []byte("\x89PNG\r\n\x1a\nnot-really-a-png-but-bytes")
	hash, err := store.PutCover(art.ID, 1, coverBytes, "png")
	if err != nil {
		t.Fatalf("put cover: %v", err)
	}
	if hash == "" {
		t.Fatal("cover hash 为空")
	}
	back, err := store.CoverBytes(art.ID, 1)
	if err != nil || string(back) != string(coverBytes) {
		t.Fatalf("cover roundtrip: %q %v", back, err)
	}

	// —— ⑥ 重启：关掉再打开，列表/版本/封面都还在（§5.7 对账 + 回放）——
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	store2, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer store2.Close()

	list2, err := store2.List(e2eWSKey)
	if err != nil || len(list2) != 1 {
		t.Fatalf("restart list = %+v, %v", list2, err)
	}
	if list2[0].Title != "演示页（改）" || list2[0].Latest != 1 {
		t.Fatalf("restart artifact = %+v", list2[0])
	}
	if list2[0].CoverHash == "" {
		t.Fatalf("restart 丢了 cover_hash: %+v", list2[0])
	}
	if b, err := store2.CoverBytes(art.ID, 1); err != nil || len(b) == 0 {
		t.Fatalf("restart cover: %v", err)
	}
	vers, err := store2.Versions(art.ID)
	if err != nil || len(vers) != 1 {
		t.Fatalf("restart versions = %d, %v", len(vers), err)
	}

	// —— ⑦ 删除：默认**不动源码** ——
	if err := store2.Delete(art.ID, false, nil); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts/demo/index.html")); err != nil {
		t.Fatalf("删除产物不应删源码: %v", err)
	}
	if _, err := store2.Get(art.ID); err == nil {
		t.Fatal("删除后 Get 仍成功")
	}
	list3, err := store2.List(e2eWSKey)
	if err != nil || len(list3) != 0 {
		t.Fatalf("删除后列表应为空：%+v %v", list3, err)
	}
}

// TestE1DeleteFilesRemovesSourceWhenAsked 验证"同时删除源码"这条显式选项。
func TestE1DeleteFilesRemovesSourceWhenAsked(t *testing.T) {
	root := t.TempDir()
	store, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()

	writeWorkspaceFile(t, root, "artifacts/solo/index.html", "<h1>solo</h1>")
	art, _, err := store.Publish(artifacts.PublishRequest{
		WSKey: e2eWSKey, Entry: "artifacts/solo/index.html", Type: "html", Title: "solo",
		Files: readAllUnder(t, root, "artifacts/solo/index.html"),
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	removeSource := func(rel string) error {
		return os.Remove(filepath.Join(root, filepath.FromSlash(rel)))
	}
	if err := store.Delete(art.ID, true, removeSource); err != nil {
		t.Fatalf("delete(files): %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts/solo/index.html")); !os.IsNotExist(err) {
		t.Fatalf("应删除源码，stat err=%v", err)
	}
}

// TestE1OutsideWorkspaceEntryRejected 入口必须是工作区内的产物区路径（§6.7 ENTRY_OUTSIDE）。
func TestE1OutsideWorkspaceEntryRejected(t *testing.T) {
	root := t.TempDir()
	store, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer store.Close()

	_, _, err = store.Publish(artifacts.PublishRequest{
		WSKey: e2eWSKey, Entry: "../escape.html", Files: map[string][]byte{"../escape.html": []byte("x")},
	})
	if err == nil {
		t.Fatal("越界入口应被拒")
	}
	msg := strings.ToLower(err.Error())
	if !strings.Contains(msg, "outside") && !strings.Contains(msg, "entry") &&
		!strings.Contains(msg, "escape") && !strings.Contains(msg, "workspace") {
		t.Fatalf("错误信息应可判读（outside/entry/escape）: %v", err)
	}
}
