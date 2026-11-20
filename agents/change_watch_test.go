package agents

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// watcher 测试（§8.3.5 / R22 / R23）。
// 允许平台差异：断言的是「脏目录覆盖了改动所在的目录」，不是事件条数或事件类型 ——
// kqueue（darwin）与 inotify（linux）对一次写入报的事件数并不相同。

// waitFor 轮询等待条件成立（上限 2s，§8.3.5 的测试口径）。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !cond() {
		t.Fatalf("等待超时：%s", what)
	}
}

func dirtySet(w *ChangeWatch) map[string]bool {
	set := make(map[string]bool, 4)
	for _, d := range w.DirtyDirs() {
		set[d] = true
	}
	return set
}

// TestChangeWatchDetectsDirtyDirs 创建 / 修改 / 删除 / 改名都要让所在目录变脏。
func TestChangeWatchDetectsDirtyDirs(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "src", "app")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	existing := filepath.Join(sub, "index.html")
	if err := os.WriteFile(existing, []byte("<html>1</html>"), 0o644); err != nil {
		t.Fatal(err)
	}

	w, err := NewChangeWatch(root, WatchOpts{})
	if err != nil {
		t.Fatalf("NewChangeWatch: %v", err)
	}
	defer w.Close()
	if w.Degraded() {
		t.Skip("本环境无法监听（沙箱/额度限制）：纯快照模式，收尾全树 rescan 仍能检出")
	}

	// 写在工作区根
	if err := os.WriteFile(filepath.Join(root, "top.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 改既有文件
	if err := os.WriteFile(existing, []byte("<html>2</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 新建子目录并在其中写文件
	newDir := filepath.Join(root, "out2")
	if err := os.MkdirAll(newDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "a.css"), []byte("a{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 改名 + 删除
	if err := os.Rename(filepath.Join(root, "top.md"), filepath.Join(root, "top2.md")); err != nil {
		t.Fatal(err)
	}
	os.Remove(existing)

	waitFor(t, "脏目录覆盖 src/app 与 out2", func() bool {
		set := dirtySet(w)
		return (set["src/app"] || set["src"]) && (set["out2"] || set["."])
	})
	// 根目录写入/改名 → 根自己也是脏目录（"." 表示整树）。
	if set := dirtySet(w); !set["."] {
		t.Logf("提示：根目录事件未记录为 \".\"（平台差异，全树兜底仍在）：%v", set)
	}
}

// TestChangeWatchIgnoresNoiseDirs 忽略表内的目录不挂 watch（挂了就等于白扫 node_modules）。
func TestChangeWatchIgnoresNoiseDirs(t *testing.T) {
	root := t.TempDir()
	noise := filepath.Join(root, "node_modules", "pkg")
	if err := os.MkdirAll(noise, 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := NewChangeWatch(root, WatchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	if err := os.WriteFile(filepath.Join(noise, "index.js"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond) // 给平台一个「如果会报就会报」的窗口
	for d := range dirtySet(w) {
		if d == "node_modules" || d == "node_modules/pkg" || d == "." {
			t.Fatalf("噪声目录不应进入脏目录：%s", d)
		}
	}
}

// TestChangeWatchDirCapDegrades 目录数超限 → 停止递归并降级（不报错）。
func TestChangeWatchDirCapDegrades(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		if err := os.MkdirAll(filepath.Join(root, "d", string(rune('a'+i))), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w, err := NewChangeWatch(root, WatchOpts{MaxDirs: 2})
	if err != nil {
		t.Fatalf("超限必须降级而不是报错：%v", err)
	}
	defer w.Close()
	if w.Degraded() {
		return // 本环境压根起不来：降级语义同上
	}
	if !w.Degraded() {
		t.Fatalf("MaxDirs=2 且目录数 >2 时必须置 Degraded")
	}
}

// TestChangeWatchEventOverflowDropped 事件超限 → Dropped，但脏目录继续记录。
func TestChangeWatchEventOverflowDropped(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := NewChangeWatch(root, WatchOpts{MaxEvents: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.Degraded() {
		t.Skip("本环境无法监听：纯快照模式")
	}

	for i := 0; i < 5; i++ {
		p := filepath.Join(root, "sub", "f"+string(rune('0'+i))+".txt")
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "Dropped", func() bool { return w.Dropped() })
	waitFor(t, "溢出后仍记脏目录", func() bool { return dirtySet(w)["sub"] })
}

// TestChangeWatchNoRootDegrades 没有工作区/路径不存在 → 降级对象 + nil error。
func TestChangeWatchNoRootDegrades(t *testing.T) {
	w, err := NewChangeWatch("", WatchOpts{})
	if err != nil {
		t.Fatalf("空工作区应降级而非报错：%v", err)
	}
	if !w.Degraded() {
		t.Fatalf("空工作区应 Degraded")
	}
	if len(w.DirtyDirs()) != 0 {
		t.Fatalf("降级对象不应声明脏目录")
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	w2, err := NewChangeWatch(filepath.Join(t.TempDir(), "nope"), WatchOpts{})
	if err != nil || w2 == nil || !w2.Degraded() {
		t.Fatalf("不存在的根应降级：w=%v err=%v", w2, err)
	}
	w2.Close()

	// nil 接收者安全（run 里可能根本没创建）
	var nilW *ChangeWatch
	if nilW.DirtyDirs() != nil || nilW.Dropped() || !nilW.Degraded() || nilW.Close() != nil {
		t.Fatalf("nil 接收者语义不对")
	}
}

// TestChangeWatchCloseIdempotentFreezes Close 幂等，且关闭后脏目录不再增长。
func TestChangeWatchCloseIdempotentFreezes(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "w")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	w, err := NewChangeWatch(root, WatchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "首次变更", func() bool { return len(w.DirtyDirs()) > 0 })

	if err := w.Close(); err != nil {
		t.Logf("Close 返回错误（不致命）：%v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("重复 Close 必须返回 nil：%v", err)
	}
	before := len(w.DirtyDirs())

	for i := 0; i < 5; i++ {
		p := filepath.Join(sub, "b"+string(rune('0'+i))+".txt")
		if err := os.WriteFile(p, []byte("b"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if after := len(w.DirtyDirs()); after != before {
		t.Fatalf("关闭后脏目录仍在增长：%d → %d", before, after)
	}
}
