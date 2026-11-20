package agents

// E3：跨泳道验收（检测 → 变更清单 → 发布 → 管理页数据 → 改标题 → 删除）
//
// 为什么放在 agents 包内（而不是 artifacts_test）：这条链的起点是**检测器**，
// 而 collector/absorbChanges 是包内类型。E3 要证明的正是两件事拼起来是通的：
//   ① §8.3：bash 写出来的文件**不需要**经过工具 hook 也能进「本次改动」；
//   ② §3.1：会话卡片和管理页读的是**同一个** ArtifactID / 版本库，不是两份数据。
//
// 不依赖 LLM、不依赖 Electron：用"直接写盘"模拟 bash，用公开的 store API 模拟命令面。
// 端到端里唯一没覆盖的是 UI 渲染与原生截图，那两条由 E2（Playwright）与 C5 负责。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/seven7628/hai-harness/artifacts"
)

func writeFlowFile(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

func TestE3BashArtifactReachesCardAndStore(t *testing.T) {
	root := t.TempDir()

	// —— ① run 开始：拍快照（§8.3.3）——
	start, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("start snapshot: %v", err)
	}

	// —— ② 模拟 bash 生成页面：**不经过任何工具**，没有结构化 Diff ——
	writeFlowFile(t, root, "artifacts/demo/index.html", "<!doctype html><h1>bash 产物</h1>")
	writeFlowFile(t, root, "artifacts/demo/style.css", "h1{color:#111}")

	// —— ③ run 结束：rescan + diff + 并入采集器（§8.3.6）——
	end, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("end snapshot: %v", err)
	}
	changes := DiffSnapshots(start, end)
	if len(changes) == 0 {
		t.Fatal("检测不到 bash 写入 —— 这正是 hook-only 方案的缺口")
	}

	c := newArtifactCollector(root)
	c.absorbChanges(changes, root)
	items, truncated := c.collect()
	if truncated {
		t.Fatal("两个文件不该触发截断")
	}
	// 变更清单（会话卡片的数据）里必须有这两个相对路径。
	got := map[string]bool{}
	for _, it := range items {
		got[it.Path] = true
	}
	for _, want := range []string{"artifacts/demo/index.html", "artifacts/demo/style.css"} {
		if !got[want] {
			t.Fatalf("变更清单缺 %s；实得 %+v", want, items)
		}
	}

	// —— ④ 发布到版本库（命令面 artifact_cmd_publish 的内核）——
	store, err := artifacts.Open(root)
	if err != nil {
		t.Fatalf("store open: %v", err)
	}
	files := map[string][]byte{}
	for _, rel := range []string{"artifacts/demo/index.html", "artifacts/demo/style.css"} {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		files[rel] = b
	}
	art, ver, err := store.Publish(artifacts.PublishRequest{
		WSKey: "ws_e3", Entry: "artifacts/demo/index.html", Type: "html", Title: "bash 产物",
		Files: files, DeclaredBy: "score",
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	if ver.Version != 1 || art.FileCount != 2 {
		t.Fatalf("publish: %+v / %+v", art, ver)
	}

	// —— ⑤ 管理页列表：同一个 ArtifactID、入口与文件数都在 ——
	list, err := store.List("ws_e3")
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if list[0].ID != art.ID || list[0].Entry != "artifacts/demo/index.html" || list[0].Title != "bash 产物" {
		t.Fatalf("管理页数据不对: %+v", list[0])
	}

	// —— ⑥ 改标题（管理页重命名）→ 会话卡片标题同源（同一个 Artifact）——
	if err := store.Rename(art.ID, "bash 产物（改）"); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if got, _ := store.Get(art.ID); got.Title != "bash 产物（改）" {
		t.Fatalf("rename 未生效: %+v", got)
	}

	// —— ⑦ 删除（管理页）→ 卡片消失，但 bash 写的源码保留（默认语义）——
	if err := store.Delete(art.ID, false, nil); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if l, _ := store.List("ws_e3"); len(l) != 0 {
		t.Fatalf("删除后列表非空: %+v", l)
	}
	if _, err := os.Stat(filepath.Join(root, "artifacts/demo/index.html")); err != nil {
		t.Fatalf("删除产物不应删源码: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}
