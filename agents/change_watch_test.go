package agents

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

// watcher 测试（§8.3.5 / R22 / R23）。
// 允许平台差异：断言的是「脏目录覆盖了改动所在的目录」，不是事件条数或事件类型 ——
// kqueue（darwin）与 inotify（linux）对一次写入报的事件数并不相同。

// waitFor 轮询等待条件成立（上限 10s，§8.3.5 的测试口径）。
//
// 死线从 2s 放宽到 10s（2026-12）：条件本身是「inotify/kqueue 把事件送到」，而 CI 上
// `go test` 同时跑 9 个包、runner 又只有 2 核，事件排队一两秒是常态 —— 2s 死线会把
// 「机器慢」报成「检测器坏了」（2026-12-11 的 main 连红两次，同一提交第三次全绿）。
// 放宽只影响失败诊断的等待时长，不改变任何断言：条件不成立仍然失败，只是给它足够时间。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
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
	if w.Degraded() {
		// 纯快照模式（darwin 平台策略 / 沙箱）：没有事件通道，这条用例的前提不存在。
		// 「关闭后不再增长」在纯快照下是恒真的（DirtyDirs 永远为空），跳过而不是假绿。
		_ = w.Close()
		t.Skip("本平台/环境不建 watcher（纯快照模式）：Close 语义由 nil/降级用例覆盖")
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

// —— 平台策略 / 条目预算 / harness 运行态目录 ——
//
// 背景（2026-11）：Artifact Design 的 Ask 改页面时报 `session record corrupt`，真因是
// ChangeWatch 在 darwin 上递归挂 kqueue（每个目录内**每个文件**一个 fd），主工作区含
// `.go-code/worktrees` 时把进程 fd 打满，随后 session record 的 os.Open 失败。
// 监听只是收尾快照的增量优化，所以 darwin 直接不建 watcher；Linux 保留递归 + 条目预算。

// withChangeWatchSupported 临时改写平台策略（测试独占，不并发）。
func withChangeWatchSupported(t *testing.T, supported bool) {
	t.Helper()
	old := changeWatchSupported
	changeWatchSupported = supported
	t.Cleanup(func() { changeWatchSupported = old })
}

// TestChangeWatchPlatformPolicyDarwin darwin 上默认**不建 watcher**：NewChangeWatch 直接
// 回一个 Degraded 的纯快照对象，收尾靠 start↔end 快照 diff 发现变更。
func TestChangeWatchPlatformPolicyDarwin(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("只在 darwin 上验证平台策略（其他平台保留递归监听）")
	}
	root := t.TempDir()

	before, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("CaptureSnapshot: %v", err)
	}

	w, err := NewChangeWatch(root, WatchOpts{})
	if err != nil {
		t.Fatalf("平台策略不得报错（降级不是失败）：%v", err)
	}
	defer w.Close()
	if w.w != nil {
		t.Fatalf("darwin 上不应建 fsnotify watcher（kqueue 按目录内文件数开 fd）")
	}
	if !w.Degraded() {
		t.Fatalf("darwin 上必须是 Degraded（收尾走全树快照）")
	}
	if w.Dropped() {
		t.Fatalf("Dropped 是「事件溢出」，纯快照模式不该置它")
	}
	if w.Dirs() != 0 || w.Entries() != 0 {
		t.Fatalf("平台策略关闭时不应挂任何目录：dirs=%d entries=%d", w.Dirs(), w.Entries())
	}

	// 收尾仍能靠快照发现变更（Degraded 只是让收尾扫全树，不是丢掉检测能力）。
	if err := os.MkdirAll(filepath.Join(root, "artifacts", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "artifacts", "x", "index.html"), []byte("<html>after</html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	after, err := CaptureSnapshot(root, SnapshotOpts{})
	if err != nil {
		t.Fatalf("CaptureSnapshot: %v", err)
	}
	changes := DiffSnapshotsDetail(before, after).Changes
	found := false
	for _, c := range changes {
		if c.Path == "artifacts/x/index.html" && c.Kind == ChangeCreated {
			found = true
		}
	}
	if !found {
		t.Fatalf("纯快照模式必须仍能发现新产物：%v", changes)
	}
}

// TestChangeWatchDisabledOpt 显式 Disabled 在任何平台都等于纯快照模式，且 Close 幂等。
func TestChangeWatchDisabledOpt(t *testing.T) {
	root := t.TempDir()
	w, err := NewChangeWatch(root, WatchOpts{Disabled: true})
	if err != nil {
		t.Fatalf("NewChangeWatch: %v", err)
	}
	if w.w != nil {
		t.Fatalf("Disabled 时不应建 watcher")
	}
	if !w.Degraded() {
		t.Fatalf("Disabled 必须是 Degraded（收尾全树快照）")
	}
	if got := w.DirtyDirs(); got != nil {
		t.Fatalf("纯快照模式不应声明脏目录：%v", got)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("重复 Close 必须返回 nil：%v", err)
	}
}

// TestChangeWatchSkipsHarnessRuntimeDirs `.go-code` 这类 harness 运行态目录不进监听也不进快照
// —— 但**根自身**是 .go-code 时不能被误跳（worktree 布局就是这样）。
func TestChangeWatchSkipsHarnessRuntimeDirs(t *testing.T) {
	skip := snapshotSkipDirNames()
	if !skip[".go-code"] {
		t.Fatalf("监听/快照的忽略表必须包含 .go-code（否则 worktrees 会被整棵扫进去）")
	}
	root := "/ws"
	cases := []struct {
		p    string
		want bool
	}{
		{"/ws/.go-code", true},
		// 判定口径是「这一段路径自己的名字」（与原 WalkDir 回调里的 d.Name() 一致）：
		// 更深的目录不靠这里拦 —— 遍历在 .go-code 那一层就 SkipDir 了（见下面的挂载用例）。
		{"/ws/.go-code/worktrees/wt", false},
		{"/ws/GO-CODE", false}, // 名字近似但不是运行态目录
		{"/ws/src", false},
		{"/ws", false}, // 根自身永不跳
	}
	for _, c := range cases {
		if got := skipWatchSubdir(root, c.p, skip); got != c.want {
			t.Fatalf("skipWatchSubdir(%q) = %v，期望 %v", c.p, got, c.want)
		}
	}
	// worktree 自身作为 root：根是 .go-code 时照常工作（不能被忽略表吃掉）。
	// 注意忽略表是**名字级**的（与原 WalkDir 回调同口径），表达不了 `.go-code/worktrees`
	// 这种路径级规则：把工作区设成 .go-code 自身时，它的子目录按各自名字判定。
	wtRoot := "/ws/.go-code"
	if skipWatchSubdir(wtRoot, wtRoot, skip) {
		t.Fatalf("root 自身是 .go-code 时不得跳过（否则一个目录都不挂）")
	}
	if skipWatchSubdir(wtRoot, "/ws/.go-code/.go-code", skip) != true {
		t.Fatalf("名字仍然命中忽略表的子目录应跳过")
	}
}

// TestChangeWatchSkipsGoCodeSubtreeInMount 真目录上验证：`.go-code` 子树里的目录不会被挂上。
// （用真实 watcher，所以目录数刻意压到很小 —— 这条验的是忽略表，不是规模。）
func TestChangeWatchSkipsGoCodeSubtreeInMount(t *testing.T) {
	withChangeWatchSupported(t, true)
	root := t.TempDir()
	for _, d := range []string{"src/app", ".go-code/worktrees/wt/deep", "node_modules/pkg"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.FromSlash(d)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w, err := NewChangeWatch(root, WatchOpts{})
	if err != nil {
		t.Fatalf("NewChangeWatch: %v", err)
	}
	defer w.Close()
	if w.w == nil {
		t.Skip("本环境起不了 fsnotify：忽略表逻辑已由 skipWatchSubdir 单测覆盖")
	}
	for _, p := range w.w.WatchList() {
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, ".go-code") || strings.HasPrefix(rel, "node_modules") {
			t.Fatalf("运行态/噪声目录不应被挂 watch：%s（全部：%v）", rel, w.w.WatchList())
		}
	}
	if want := "src/app"; !containsWatchRoot(w.w.WatchList(), filepath.Join(root, "src", "app")) {
		t.Fatalf("正常目录应被挂上（%s）：%v", want, w.w.WatchList())
	}
}

func containsWatchRoot(list []string, want string) bool {
	for _, p := range list {
		if p == want {
			return true
		}
	}
	return false
}

// TestChangeWatchEntryBudget 目录里文件很多时，条目预算必须生效：dirs/entries 不超预算太多，
// 并且置 Degraded（收尾全树兜底）。不依赖真实 fd 数，只断言对象状态。
func TestChangeWatchEntryBudget(t *testing.T) {
	withChangeWatchSupported(t, true) // 强制打开递归监听，才能在 darwin 上也验预算逻辑
	root := t.TempDir()
	const dirs, filesPerDir = 8, 12
	for i := 0; i < dirs; i++ {
		d := filepath.Join(root, fmt.Sprintf("d%02d", i))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < filesPerDir; j++ {
			if err := os.WriteFile(filepath.Join(d, fmt.Sprintf("f%02d.txt", j)), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	const budget = 20
	w, err := NewChangeWatch(root, WatchOpts{MaxEntries: budget})
	if err != nil {
		t.Fatalf("超预算必须降级而不是报错：%v", err)
	}
	defer w.Close()
	if w.w == nil {
		t.Skip("本环境起不了 fsnotify：预算逻辑的判定点由下面的纯状态断言覆盖")
	}
	if !w.Degraded() {
		t.Fatalf("条目超预算必须置 Degraded（否则收尾只扫脏目录，永久漏检）")
	}
	// entries 允许超出「最后一个目录的子项数」：预算是「加完再看」—— 关键是不能无上限地挂。
	if got := w.Entries(); got > budget+filesPerDir+2 {
		t.Fatalf("条目数必须停在预算附近：entries=%d budget=%d", got, budget)
	}
	if got := w.Dirs(); got >= dirs+1 {
		t.Fatalf("超预算后应停止递归，实际挂了 %d 个目录（根 + %d 个子目录）", got, dirs)
	}
	if w.w != nil && len(w.w.WatchList()) > w.Dirs() {
		t.Fatalf("WatchList 不应多于记账的目录数：%d > %d", len(w.w.WatchList()), w.Dirs())
	}
}

// TestWatchEntryBudgetZeroMeansUnlimited 手工构造的最小对象（maxEntries=0）不应被预算卡住
// —— 那些用例只关心 addTree 的其它分支。
func TestWatchEntryBudgetZeroMeansUnlimited(t *testing.T) {
	withChangeWatchSupported(t, true)
	root := t.TempDir()
	for i := 0; i < 3; i++ {
		if err := os.MkdirAll(filepath.Join(root, fmt.Sprintf("s%d", i)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	w, err := NewChangeWatch(root, WatchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if w.maxEntries <= 0 {
		t.Fatalf("默认必须给出条目预算：%d", w.maxEntries)
	}
	if w.Degraded() {
		t.Fatalf("这么小的树不该降级：dirs=%d entries=%d", w.Dirs(), w.Entries())
	}
}

// TestChangeWatchSkipsGoCodeCreatedLater 运行中新出现的 `.go-code` 目录由父目录事件触发
// 单独 addTree；此时判定必须仍以**工作区根**为基准，不能把 `.go-code` 自己当根而绕过忽略表。
// 否则一次 `mkdir .go-code` 就会把整个 harness 运行态重新挂上（fd 爆炸的回归口）。
func TestChangeWatchSkipsGoCodeCreatedLater(t *testing.T) {
	withChangeWatchSupported(t, true)
	root := t.TempDir()
	sub := filepath.Join(root, ".go-code", "worktrees", "wt")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cw := &ChangeWatch{
		root:       root,
		maxDirs:    10,
		maxEvents:  10,
		maxEntries: 100,
		dirty:      map[string]bool{},
		dirCand:    make(chan string, 1),
		done:       make(chan struct{}),
	}
	// 等价于运行中收到 `.go-code` 的 create 事件后调用 addTree(.go-code)：
	// 判定基准必须是 cw.root，不能是本次遍历的起点。
	if !cw.addTree(filepath.Join(root, ".go-code")) {
		t.Fatal("跳过 .go-code 不应算监听不完整")
	}
	if cw.Dirs() != 0 {
		t.Fatalf("后来创建的 .go-code 不得挂 watch：dirs=%d", cw.Dirs())
	}
	if cw.Degraded() {
		t.Fatalf("正常跳过忽略目录不应降级")
	}
}
