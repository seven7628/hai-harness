package agents

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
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

// TestChangeWatchDirQueueFullDegrades 新目录候选队列满时**丢掉候选也必须置降级**
// （验收报告 §6.3-1）。
//
// 为什么直接投递而不是灌 1024 个事件：候选队列长度就是结构体字段 dirCand，
// 不起 dirWorker 就能确定性地让队列保持「满」；灌事件测到的是 kqueue/inotify 的
// 快慢与 worker 的调度，不是这条分支。丢目录的后果必须看住：没有 watch 就没有事件，
// 那片子树既不进脏目录表，收尾那次「只扫脏目录」也永远扫不到。
func TestChangeWatchDirQueueFullDegrades(t *testing.T) {
	root := t.TempDir()
	newWatch := func() *ChangeWatch {
		return &ChangeWatch{
			root:      root,
			maxDirs:   defaultWatchMaxDirs,
			maxEvents: defaultWatchMaxEvents,
			dirty:     map[string]bool{},
			dirCand:   make(chan string, 1), // 只留一格：第二次投递必然走 default
			done:      make(chan struct{}),
		}
	}
	ev := fsnotify.Event{Name: filepath.Join(root, "out", "page.html"), Op: fsnotify.Create}

	// 对照组：队列有空位 → 投递成功且不降级（防「一律降级」把全树 rescan 变成常态）。
	roomy := newWatch()
	roomy.onEvent(ev)
	if roomy.Degraded() {
		t.Fatal("候选队列有空位时不应置 Degraded")
	}
	if got := len(roomy.dirCand); got != 1 {
		t.Fatalf("候选应已投递进队列，实际 %d", got)
	}

	// 主用例：队列满 → 候选被丢 → 必须降级。
	full := newWatch()
	full.dirCand <- filepath.Join(root, "occupied")
	full.onEvent(ev)
	if !full.Degraded() {
		t.Fatal("候选队列满时静默丢目录 = 监听不完整，必须置 Degraded（否则收尾只扫脏目录，永久漏检）")
	}
	// 降级不等于丢掉已经拿到的信息：事件本身的脏目录照样记录。
	if !dirtySet(full)["out"] {
		t.Fatalf("事件本身的脏目录仍应记录：%v", dirtySet(full))
	}
	// 关闭之后再发生同样的事不该继续「降级」（Close 后 Degraded 只用于定稿，见 markDegraded）。
	full.mu.Lock()
	full.closed = true
	full.mu.Unlock()
	full.degraded = false
	full.onEvent(ev)
	if full.Degraded() {
		t.Fatal("关闭后的事件不应把 Degraded 又置回 true（会让每条正常结束的 run 都全树 rescan）")
	}
}

// TestChangeWatchUnreadableTreeDegrades 子树读不到 ⇒ 那棵子树挂不上 watch ⇒ 必须降级
// （验收报告 §6.3-2）。
//
// 这条只钉**契约**（读不到就降级），不区分是哪一层发现的：kqueue/inotify 对 000 目录
// 的 Add 会先失败（watchDir 已有降级），而「Lstat 成功、ReadDir 失败」的窗口由
// TestChangeWatchAddTreeFailureDegrades 注入覆盖。两者都漏 = 那棵子树的写入永久看不见
// （没有 watch 就没有事件、也没有脏目录），正是「静默漏检」的教科书形态。
func TestChangeWatchUnreadableTreeDegrades(t *testing.T) {
	// 环境探测：不能监听的环境（沙箱/inotify 额度）测不出这条，别假绿。
	probe, err := NewChangeWatch(t.TempDir(), WatchOpts{})
	if err != nil {
		t.Fatalf("NewChangeWatch: %v", err)
	}
	envDegraded := probe.Degraded()
	_ = probe.Close()
	if envDegraded {
		t.Skip("本环境无法监听（沙箱/额度限制）：降级语义由构造期已覆盖")
	}

	lock := func(dir string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) }) // 否则 t.TempDir 清理进不去
		if _, rerr := os.ReadDir(dir); rerr == nil {
			os.Chmod(dir, 0o755)
			t.Skip("本环境读得到 000 目录（root/平台忽略权限位）：造不出「子树读不到」")
		}
	}

	// ① 初始挂载时就有读不到的子树。
	root := t.TempDir()
	lock(filepath.Join(root, "locked"))
	w, err := NewChangeWatch(root, WatchOpts{})
	if err != nil {
		t.Fatalf("NewChangeWatch: %v", err)
	}
	if !w.Degraded() {
		_ = w.Close()
		t.Fatalf("初始挂载读不到子树必须置 Degraded（否则该子树的变更永久漏检）")
	}
	_ = w.Close()

	// ② 运行中新建的不可读目录：走 watchNewDir → addTree（返回值曾经在这里被丢弃）。
	fresh := t.TempDir()
	w2, err := NewChangeWatch(fresh, WatchOpts{})
	if err != nil {
		t.Fatalf("NewChangeWatch: %v", err)
	}
	defer w2.Close()
	if w2.Degraded() {
		t.Fatalf("干净根不应降级（环境已探测可监听）")
	}
	late := filepath.Join(fresh, "late")
	lock(late)
	w2.watchNewDir(late) // 生产路径：dirWorker 收到候选后调的同一个函数
	if !w2.Degraded() {
		t.Fatalf("运行中新建的不可读目录必须置 Degraded")
	}
}

// fakeDirEntry 注入遍历时用的最小 DirEntry：addTree 的回调只读 Name/IsDir。
type fakeDirEntry struct {
	name string
	dir  bool
}

func (e fakeDirEntry) Name() string               { return e.name }
func (e fakeDirEntry) IsDir() bool                { return e.dir }
func (e fakeDirEntry) Type() fs.FileMode          { return 0 }
func (e fakeDirEntry) Info() (fs.FileInfo, error) { return nil, fs.ErrNotExist }

// TestChangeWatchAddTreeFailureDegrades addTree 自己必须把「挂不全」落到 degraded 上
// （验收报告 §6.3-2：以前 watchNewDir 把 addTree 的返回值直接丢了）。
//
// 用注入遍历而不是真实目录：生产里这条错误分支只出现在「Lstat 成功、ReadDir 失败」
// 的竞态窗口（权限不够时 Add 先失败，走的是另一条降级），真实目录造不出来。
// 不启动 loop/dirWorker，整个用例单 goroutine —— 注入不牵涉任何并发状态。
func TestChangeWatchAddTreeFailureDegrades(t *testing.T) {
	newBare := func(t *testing.T, root string) *ChangeWatch {
		t.Helper()
		fw, err := fsnotify.NewWatcher()
		if err != nil {
			t.Skipf("本环境起不了 fsnotify：%v", err)
		}
		t.Cleanup(func() { _ = fw.Close() })
		return &ChangeWatch{
			root:      root,
			w:         fw,
			maxDirs:   defaultWatchMaxDirs,
			maxEvents: defaultWatchMaxEvents,
			dirty:     map[string]bool{},
			dirCand:   make(chan string, 1),
			done:      make(chan struct{}),
		}
	}

	// 对照组：目录全部挂上 → 返回 true 且不降级（防「一律降级」）。
	okRoot := t.TempDir()
	okCW := newBare(t, okRoot)
	cleanWalk := func(_ string, fn fs.WalkDirFunc) error {
		return fn(okRoot, fakeDirEntry{name: filepath.Base(okRoot), dir: true}, nil)
	}
	if !okCW.addTreeWalk(okRoot, cleanWalk) {
		t.Fatal("全部挂上时应返回 true")
	}
	if okCW.Degraded() {
		t.Fatal("全部挂上时不应降级")
	}

	// ① 起点就读不到（工作区在运行中被删/权限被改）。
	rootCW := newBare(t, t.TempDir())
	rootErrWalk := func(_ string, fn fs.WalkDirFunc) error {
		return fn(rootCW.root, fakeDirEntry{name: "root", dir: true}, fs.ErrPermission)
	}
	if rootCW.addTreeWalk(rootCW.root, rootErrWalk) {
		t.Fatal("遍历报错必须返回 false")
	}
	if !rootCW.Degraded() {
		t.Fatal("遍历报错必须置 Degraded（否则那片区域静默漏检）")
	}

	// ② 子目录读不到：父目录挂上了，子树没有 —— 最容易被当成「一切正常」的形态。
	subCW := newBare(t, t.TempDir())
	sub := filepath.Join(subCW.root, "locked")
	subErrWalk := func(_ string, fn fs.WalkDirFunc) error {
		if err := fn(subCW.root, fakeDirEntry{name: filepath.Base(subCW.root), dir: true}, nil); err != nil {
			return err
		}
		// 真实 WalkDir 对「Lstat 成功、ReadDir 失败」的子目录正是这样回调的。
		return fn(sub, fakeDirEntry{name: "locked", dir: true}, fs.ErrPermission)
	}
	if subCW.addTreeWalk(subCW.root, subErrWalk) {
		t.Fatal("子树读不到必须返回 false")
	}
	if !subCW.Degraded() {
		t.Fatal("子树读不到必须置 Degraded")
	}
	if len(subCW.DirtyDirs()) != 0 {
		t.Fatalf("降级对象不应凭空声明脏目录：%v", subCW.DirtyDirs())
	}

	// ③ 已经 Close 的监听器不再「降级」：Close 之后 watchDir 必然挂不上，
	//    把它当监听不完整 = 每条正常结束的 run 都白白全树 rescan。
	closedCW := newBare(t, t.TempDir())
	closedCW.mu.Lock()
	closedCW.closed = true
	closedCW.mu.Unlock()
	closedCW.addTree(closedCW.root)
	if closedCW.Degraded() {
		t.Fatal("Close 之后不应再置 Degraded（收尾的 Degraded 判定只用于定稿）")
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
