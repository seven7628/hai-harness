package agents

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/seven7628/hai-harness/core"
)

// 变更检测测试矩阵（设计文档 §8.3.8 的十条，表驱动）。
//
// 这张矩阵存在的意义：**「谁写的」不该影响「写没写」**。每一行都是一条曾经会漏的
// 发现路径（bash / 脚本 / rm / mv / 外部改写 / 事件溢出 / 监听不可用 / 巨型工作区），
// 漏了的表现是「用户以为什么都没生成」——静默、不可排查，所以必须逐条钉死。
type detectMatrixCase struct {
	id   string // §8.3.8 编号
	name string
	// act 制造本轮变更，返回收尾时快照用的选项（模拟生产里的 rescan 范围决策）。
	act func(t *testing.T, h *detectHarness) SnapshotOpts
	// want 断言产物清单（items 已按 §8.3.2 合并完毕）。
	want func(t *testing.T, h *detectHarness, items []core.Artifact)
}

func wantPaths(names ...string) func(*testing.T, *detectHarness, []core.Artifact) {
	return func(t *testing.T, _ *detectHarness, items []core.Artifact) {
		t.Helper()
		if len(items) != len(names) {
			t.Fatalf("产物条数不对：got %v want %v", pathsOf(items), names)
		}
		for _, n := range names {
			if artifactByPath(items, n) == nil {
				t.Fatalf("缺少 %s：got %v", n, pathsOf(items))
			}
		}
	}
}

func writeAt(t *testing.T, h *detectHarness, rel, content string) string {
	t.Helper()
	p := filepath.Join(h.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

var detectMatrix = []detectMatrixCase{
	{
		id:   "①",
		name: "bash 重定向写入",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			writeAt(t, h, "a.html", "hi\n")
			return SnapshotOpts{}
		},
		want: func(t *testing.T, _ *detectHarness, items []core.Artifact) {
			got := artifactByPath(items, "a.html")
			if got == nil || got.Kind != core.ArtifactKindCreated {
				t.Fatalf("bash 写入应检出为 created：%v", pathsOf(items))
			}
			if got.Size != int64(len("hi\n")) {
				t.Fatalf("size 应以盘为准：%d", got.Size)
			}
		},
	},
	{
		id:   "②",
		name: "run_python 未声明 outputs",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			writeAt(t, h, "artifacts/report/data.json", `{"ok":true}`)
			return SnapshotOpts{}
		},
		want: wantPaths("artifacts/report/data.json"),
	},
	{
		id:   "③",
		name: "rm 删除",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			writeAt(t, h, "gone.html", "<html>bye</html>")
			h.snap = mustSnapshot(t, h.root, SnapshotOpts{}) // 先让它进开始快照
			if err := os.Remove(filepath.Join(h.root, "gone.html")); err != nil {
				t.Fatal(err)
			}
			return SnapshotOpts{}
		},
		want: func(t *testing.T, _ *detectHarness, items []core.Artifact) {
			if len(items) != 0 {
				t.Fatalf("删除不应进产出清单：%v", pathsOf(items))
			}
		},
	},
	{
		id:   "④",
		name: "mv 改名（同 inode）",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			p := writeAt(t, h, "v1.html", "<html>1</html>")
			h.snap = mustSnapshot(t, h.root, SnapshotOpts{})
			if err := os.Rename(p, filepath.Join(h.root, "v2.html")); err != nil {
				t.Fatal(err)
			}
			return SnapshotOpts{}
		},
		want: func(t *testing.T, _ *detectHarness, items []core.Artifact) {
			if len(items) != 1 || artifactByPath(items, "v2.html") == nil {
				t.Fatalf("改名应折成一条（新路径）：%v", pathsOf(items))
			}
		},
	},
	{
		id:   "⑤",
		name: "同大小同 mtime 快速改写",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			p := writeAt(t, h, "page.md", "aa\n")
			h.snap = mustSnapshot(t, h.root, SnapshotOpts{})
			if err := os.WriteFile(p, []byte("bb\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			mt := time.Unix(0, h.snap.Entries["page.md"].MTime)
			if err := os.Chtimes(p, mt, mt); err != nil {
				t.Fatal(err)
			}
			return SnapshotOpts{}
		},
		want: func(t *testing.T, _ *detectHarness, items []core.Artifact) {
			got := artifactByPath(items, "page.md")
			if got == nil || got.Kind != core.ArtifactKindModified {
				t.Fatalf("小文件 hash 通道失效：%v", pathsOf(items))
			}
		},
	},
	{
		id:   "⑥",
		name: "忽略目录里的写入",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			for _, rel := range []string{"node_modules/x/i.js", "dist/x.html", "build/x.css", ".cache/x"} {
				writeAt(t, h, rel, "noise")
			}
			return SnapshotOpts{}
		},
		want: func(t *testing.T, _ *detectHarness, items []core.Artifact) {
			if len(items) != 0 {
				t.Fatalf("忽略目录不应产出：%v", pathsOf(items))
			}
		},
	},
	{
		id:   "⑦",
		name: "watcher 创建失败（纯快照）",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			w, err := NewChangeWatch("", WatchOpts{})
			if err != nil {
				t.Fatalf("降级不应报错：%v", err)
			}
			t.Cleanup(func() { _ = w.Close() })
			if !w.Degraded() {
				t.Fatalf("用例前提：watcher 应降级")
			}
			writeAt(t, h, "snap-only.html", "<html>")
			// 生产逻辑：降级 → 不用脏目录 → 全树 rescan
			return SnapshotOpts{OnlyDirs: w.DirtyDirs()}
		},
		want: wantPaths("snap-only.html"),
	},
	{
		id:   "⑧",
		name: "事件溢出后全树 rescan 兜底",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			w, err := NewChangeWatch(h.root, WatchOpts{MaxEvents: 1})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = w.Close() })
			for i := 0; i < 4; i++ {
				writeAt(t, h, fmt.Sprintf("deep/d%d/x.html", i), "<html>")
			}
			if !w.Degraded() {
				waitFor(t, "事件溢出", func() bool { return w.Dropped() })
			}
			if !w.Degraded() && !w.Dropped() {
				return SnapshotOpts{OnlyDirs: w.DirtyDirs()}
			}
			return SnapshotOpts{} // 溢出/降级 → 全树
		},
		want: func(t *testing.T, _ *detectHarness, items []core.Artifact) {
			if len(items) != 4 {
				t.Fatalf("溢出兜底漏了具体路径：%v", pathsOf(items))
			}
		},
	},
	{
		id:   "⑨",
		name: "2 万条目上限 → partial",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			// 用极小的上限验证降级分支（真铺 2 万条的耗时由下面的预算用例覆盖）
			old := snapshotMaxEntries
			snapshotMaxEntries = 3
			t.Cleanup(func() { snapshotMaxEntries = old })
			for i := 0; i < 6; i++ {
				writeAt(t, h, fmt.Sprintf("misc/f%d.txt", i), "x")
			}
			writeAt(t, h, "artifacts/keep.html", "<html>")
			return SnapshotOpts{}
		},
		want: func(t *testing.T, h *detectHarness, items []core.Artifact) {
			rescan, err := CaptureSnapshot(h.root, SnapshotOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if !rescan.Partial {
				t.Fatalf("超限必须标 Partial")
			}
			if len(items) != 1 || artifactByPath(items, "artifacts/keep.html") == nil {
				t.Fatalf("降级后只应看见 artifacts/ 前缀：%v", pathsOf(items))
			}
		},
	},
	{
		id:   "⑩",
		name: ".artifacts/ 自身写入不检出",
		act: func(t *testing.T, h *detectHarness) SnapshotOpts {
			writeAt(t, h, ".artifacts/versions/v1/index.html", "<html>ver</html>")
			writeAt(t, h, ".artifacts/index.json", "{}")
			return SnapshotOpts{}
		},
		want: func(t *testing.T, _ *detectHarness, items []core.Artifact) {
			if len(items) != 0 {
				t.Fatalf("版本库自身写入不应产出（会自激）：%v", pathsOf(items))
			}
		},
	},
}

func TestChangeDetectionMatrix(t *testing.T) {
	for _, tc := range detectMatrix {
		t.Run(tc.id+tc.name, func(t *testing.T) {
			h := newDetectHarness(t)
			opts := tc.act(t, h)
			items := h.settleWith(opts)
			tc.want(t, h, items)
		})
	}
}

// TestChangeDetectionPartialNoFalseDelete Partial 快照不能把「没扫到」报成「删掉了」
// （否则一次超限降级会让用户看到「本次删除了整棵树」）。
func TestChangeDetectionPartialNoFalseDelete(t *testing.T) {
	root := t.TempDir()
	writeAt(t, &detectHarness{t: t, root: root}, "notes.txt", "hi")
	writeAt(t, &detectHarness{t: t, root: root}, "artifacts/a.html", "<html>")
	full := mustSnapshot(t, root, SnapshotOpts{})

	partial := Snapshot{
		Entries: map[string]SnapEntry{"artifacts/a.html": full.Entries["artifacts/a.html"]},
		Partial: true,
		scope:   []string{"artifacts"},
	}
	for _, c := range DiffSnapshots(full, partial) {
		if c.Kind == ChangeDeleted {
			t.Fatalf("Partial 快照误报删除：%+v", c)
		}
	}
}

// TestChangeDetection20kBudget 2 万条目 ≤80ms（§8.3.3 预算 / R23）。
//
// 断言写法说明：真正要钉的不变量是「**读内容**的开销被预算封顶」，不是某个绝对毫秒数 ——
// 绝对耗时跟机器/文件系统（APFS、CI 共享盘）强相关，写成硬断言只会在别人的机器上乱红。
// 所以先测「纯遍历基线」（hash 预算置 0），再断言带 hash 的总耗时 ≤ 基线 + 3×预算：
// 一旦哪天有人把 hash 改成「每个小文件都读一遍」，总耗时就会从 ~75ms 跳到秒级而失败。
// 绝对 80ms 目标由 BenchmarkCaptureSnapshot20k 盯（bench 环境可控）。
func TestChangeDetection20kBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("-short：跳过 2 万文件预算用例")
	}
	root := t.TempDir()
	const files = 19900
	for i := 0; i < files; i++ {
		dir := filepath.Join(root, "artifacts", fmt.Sprintf("d%02d", i%50))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, fmt.Sprintf("f%05d.html", i))
		if err := os.WriteFile(p, []byte("<html>body</html>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	measure := func() time.Duration {
		best := time.Duration(1<<62 - 1)
		// 取两次的最小值：第一次常带着冷缓存/调度噪声，单次测量在 CI 上不够稳。
		for i := 0; i < 2; i++ {
			start := time.Now()
			snap, err := CaptureSnapshot(root, SnapshotOpts{})
			if err != nil || snap.Partial || len(snap.Entries) != files {
				t.Fatalf("快照不符合预期：err=%v partial=%v n=%d", err, snap.Partial, len(snap.Entries))
			}
			if d := time.Since(start); d < best {
				best = d
			}
		}
		return best
	}

	oldBudget := snapshotHashBudget
	snapshotHashBudget = 0 // 纯遍历基线（hash 通道关闭）
	baseline := measure()
	snapshotHashBudget = oldBudget
	withHash := measure()

	t.Logf("2 万条目：纯遍历 %v，带 hash 预算 %v（设计预算 80ms）", baseline, withHash)
	if baseline > 80*time.Millisecond {
		t.Skipf("环境遍历基线 %v 已超 80ms：本机无法验证预算（不作为失败）", baseline)
	}
	if limit := baseline + 3*snapshotHashBudget; withHash > limit {
		t.Fatalf("带 hash 的收尾 %v 超过 基线+3×预算 %v：hash 通道已失控（会拖死 AgentEnd）", withHash, limit)
	}
}
