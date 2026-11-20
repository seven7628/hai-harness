package agents

// bench_perf_test.go —— §20.6 #6「快照 diff 收尾 ≤80ms / 2 万文件」的实测。
//
// 为什么要在本文件里重测而不是复用 artifact_snapshot_test.go 的 BenchmarkCaptureSnapshot20k：
// 那条 benchmark 只测了 **CaptureSnapshot**（遍历）。门槛说的是"收尾"，收尾 = 遍历 +
// DiffSnapshots（+ 变更折))，diff 与 foldMoves 都是 O(n) 但常数不小。只报遍历会让
// 数字偏乐观，所以这里把 capture+diff 作为一条链路测。
//
// 运行：
//
//	go test ./agents/ -run 'TestPerfGate06' -v
//	go test ./agents/ -run '^$' -bench 'CaptureDiff20k' -benchtime 3x
//
// 温度口径同 artifacts/bench_perf_test.go：OS page cache 热（数据集刚写完）；
// 丢 page cache 需要 root，做不到。hash 预算（snapshotHashBudget=10ms）是产品默认值，
// 不在这里改 —— 改了就不是"收尾"的真实成本了。

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// perfSnapTree 铺 2 万级文件（与 §20.6 #6 的数据集形状一致：artifacts/ 下 50 个目录，
// 小 html 文本文件）。n 要略小于 snapshotMaxEntries(20000)，否则快照会主动降级成
// "只扫 artifacts/ 且 Partial"——那是另一条路径，单独报。
func perfSnapTree(tb testing.TB, root string, n int) {
	tb.Helper()
	dirs := 50
	for d := 0; d < dirs; d++ {
		if err := os.MkdirAll(filepath.Join(root, "artifacts", fmt.Sprintf("d%02d", d)), 0o755); err != nil {
			tb.Fatalf("mkdir: %v", err)
		}
	}
	for i := 0; i < n; i++ {
		dir := filepath.Join(root, "artifacts", fmt.Sprintf("d%02d", i%dirs))
		p := filepath.Join(dir, fmt.Sprintf("f%05d.html", i))
		if err := os.WriteFile(p, []byte("<html><body>perf</body></html>\n"), 0o644); err != nil {
			tb.Fatalf("write %s: %v", p, err)
		}
	}
}

func perfSnapPct(samples []time.Duration) (p50, p95 time.Duration) {
	if len(samples) == 0 {
		return 0, 0
	}
	s := append([]time.Duration(nil), samples...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	at := func(p float64) time.Duration {
		i := int(p*float64(len(s))+0.5) - 1
		if i < 0 {
			i = 0
		}
		if i >= len(s) {
			i = len(s) - 1
		}
		return s[i]
	}
	return at(0.5), at(0.95)
}

func perfSnapDur(d time.Duration) string {
	return fmt.Sprintf("%.2fms", float64(d)/float64(time.Millisecond))
}

// perfSnapSkipUnlessEnabled 同 artifacts 包内的同名开关：默认跳过，只有显式做
// §20.6 门槛验收时才跑（2 万文件的遍历要几秒到几十秒）。
func perfSnapSkipUnlessEnabled(tb testing.TB) {
	tb.Helper()
	if strings.TrimSpace(os.Getenv("PERF_LAB")) == "" {
		tb.Skip("§20.6 性能门槛实测：设 PERF_LAB=1 才运行（数据集构造很重）")
	}
}

// TestPerfGate06SnapshotDiff §20.6 #6：AgentEnd 收尾（快照 diff）≤80ms @ 2 万文件。
//
// 三个口径：
//  1. full：全树 rescan + diff —— 没有 watcher 时的最坏路径；
//  2. scoped：只 rescan 一个脏目录 + diff —— 有 watcher 时的常态路径（§8.3.5）；
//  3. degrade：条目数超过 snapshotMaxEntries → 降级只扫 artifacts/（Partial）的成本，
//     顺便验证"降级不等于 0 成本"。
func TestPerfGate06SnapshotDiff(t *testing.T) {
	perfSnapSkipUnlessEnabled(t)
	n := 19900 // 略低于 snapshotMaxEntries：踩在门槛规模上，但不触发降级

	root := t.TempDir()
	perfSnapTree(t, root, n)

	old, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("CaptureSnapshot: %v", err)
	}
	if old.Partial || len(old.Entries) < n {
		t.Fatalf("基线快照不完整: partial=%v entries=%d", old.Partial, len(old.Entries))
	}

	// 改 1 个文件：让 diff 有东西可报（否则测的只是"空 diff"的最优情形）。
	if err := os.WriteFile(filepath.Join(root, "artifacts", "d07", "f00007.html"), []byte("<html><body>perf-CHANGED</body></html>\n"), 0o644); err != nil {
		t.Fatalf("write changed: %v", err)
	}

	const iters = 10
	var fullCap, fullDiff, fullAll []time.Duration
	var scopedCap, scopedDiff, scopedAll []time.Duration
	for i := 0; i < iters; i++ {
		t0 := time.Now()
		fresh, err := CaptureSnapshot(root, SnapshotOpts{})
		t1 := time.Now()
		if err != nil {
			t.Fatalf("CaptureSnapshot: %v", err)
		}
		changes := DiffSnapshots(old, fresh)
		t2 := time.Now()
		if len(changes) == 0 {
			t.Fatal("diff 应至少报出 1 条 modified")
		}
		fullCap = append(fullCap, t1.Sub(t0))
		fullDiff = append(fullDiff, t2.Sub(t1))
		fullAll = append(fullAll, t2.Sub(t0))

		s0 := time.Now()
		scoped, err := CaptureSnapshot(root, SnapshotOpts{OnlyDirs: []string{"artifacts/d07"}})
		s1 := time.Now()
		if err != nil {
			t.Fatalf("CaptureSnapshot scoped: %v", err)
		}
		sch := DiffSnapshots(old, scoped)
		s2 := time.Now()
		scopedCap = append(scopedCap, s1.Sub(s0))
		scopedDiff = append(scopedDiff, s2.Sub(s1))
		scopedAll = append(scopedAll, s2.Sub(s0))
		if len(sch) == 0 {
			t.Fatal("scoped diff 应报出 1 条 modified")
		}
	}

	capP50, capP95 := perfSnapPct(fullCap)
	difP50, difP95 := perfSnapPct(fullDiff)
	allP50, allP95 := perfSnapPct(fullAll)
	t.Logf("PERF #6 full entries=%d iters=%d capture p50=%s p95=%s | diff p50=%s p95=%s | capture+diff p50=%s p95=%s",
		len(old.Entries), iters, perfSnapDur(capP50), perfSnapDur(capP95), perfSnapDur(difP50), perfSnapDur(difP95), perfSnapDur(allP50), perfSnapDur(allP95))

	scP50, scP95 := perfSnapPct(scopedAll)
	scCapP50, _ := perfSnapPct(scopedCap)
	scDifP50, _ := perfSnapPct(scopedDiff)
	scopedEntries := len(mustScopedSnap(t, root).Entries)
	t.Logf("PERF #6 scoped(artifacts/d07, %d entries) capture=%s diff=%s total p50=%s p95=%s",
		scopedEntries, perfSnapDur(scCapP50), perfSnapDur(scDifP50), perfSnapDur(scP50), perfSnapDur(scP95))

	// 降级路径：把上限临时压到 N 以下（等价于"工作区真到 2 万条"），看降级本身的成本。
	prevCap := snapshotMaxEntries
	snapshotMaxEntries = 1000
	defer func() { snapshotMaxEntries = prevCap }()
	d0 := time.Now()
	degraded, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("CaptureSnapshot degraded: %v", err)
	}
	t.Logf("PERF #6 degrade(limit=1000, partial=%v, entries=%d) = %s",
		degraded.Partial, len(degraded.Entries), perfSnapDur(time.Since(d0)))
}

// mustScopedSnap 只是为了让上面那行的条目数不是编造的：真取一次 scoped 快照的条目数。
func mustScopedSnap(tb testing.TB, root string) Snapshot {
	tb.Helper()
	s, err := CaptureSnapshot(root, SnapshotOpts{OnlyDirs: []string{"artifacts/d07"}})
	if err != nil {
		tb.Fatalf("CaptureSnapshot scoped: %v", err)
	}
	return s
}

// BenchmarkCaptureDiff20k capture + diff 一条链路的 ns/op（门槛 80ms）。
func BenchmarkCaptureDiff20k(b *testing.B) {
	root := b.TempDir()
	perfSnapTree(b, root, 19900)
	old, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		b.Fatalf("baseline snapshot: %v", err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		fresh, err := CaptureSnapshot(root, SnapshotOpts{})
		if err != nil {
			b.Fatalf("CaptureSnapshot: %v", err)
		}
		changes := DiffSnapshots(old, fresh)
		if len(changes) != 0 {
			b.Fatalf("空集 diff 居然有变更: %d", len(changes))
		}
	}
	b.ReportMetric(float64(b.Elapsed().Milliseconds())/float64(max(b.N, 1)), "ms/op")
}
