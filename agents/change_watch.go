package agents

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/fsnotify/fsnotify"
)

// 变更监听（设计文档 §8.3.5 / R22 / R23）。
//
// 定位：**watcher 只是增量通道，收尾的快照 diff 才是权威**（§8.3.2 三通道）。
// 监听存在的唯一价值是让收尾那次快照只扫「可能变过」的目录，把 2 万条目的全树遍历
// 降到几十条。因此这里的一切设计都在「别拖慢 run」与「别忘了兜底」之间取舍：
//
//   - **事件回调里只写 map，绝不 stat / 不开文件**（改这里之前先读这句）：
//     inotify/FSEvents 的回调在 watcher 自己的 goroutine 上，一次 stat 就是一次系统调用；
//     一个 `npm install` 能产生几万个事件，逐个 stat 会把这个 goroutine 变成 CPU 热点，
//     用户看到的是「首个 token 变慢」。需要 stat 的事（新目录要不要加 watch）一律
//     丢给独立 worker，回调只做一次非阻塞 send。
//   - **上限即降级**：目录 4096（超过停止递归）、事件 50000（超过置 dropped）。
//     降级不是失败：B3 的收尾逻辑看到 degraded/dropped 就直接全树 rescan（R22）。
//   - **Close 幂等**：run 的 abort/error 路径与正常路径都会 defer 一次，重复关闭必须安全。
//   - **不做 300ms 去抖**（与 §8.3.5 转载的 file_edit.go 经验不同，故意的）：那边去抖是因为
//     每个事件都要 stat + 推给前端；这里每个事件只是一次 map 写入，而「去抖」本身要起定时器、
//     攒路径、到点再跑一轮 —— 比 2-3 次 map 写入贵，且最终以收尾快照为准，重复事件无副作用。

const (
	// defaultWatchMaxDirs 监听目录数上限：数万目录的仓库把每个目录都挂上 watch，
	// inotify 句柄会打满系统额度（进而让别的进程 watch 失败），收益却几乎为零 ——
	// 超出部分靠收尾全树快照兜底。
	defaultWatchMaxDirs = 4096

	// defaultWatchMaxEvents 单次 run 的事件上限：超过说明这轮在狂写盘（构建/安装依赖），
	// 事件计数已经没有信息量，标记 dropped 让收尾走全树快照。
	defaultWatchMaxEvents = 50000

	// maxWatchDirtyDirs 脏目录表上限。脏目录只是字符串，但仍要有上限：整棵树的
	// 每个目录都脏时，用「.」（全树）一个条目表达即可，比留几万个字符串便宜。
	maxWatchDirtyDirs = 8192

	// watchDirCandBuffer 新目录候选队列长度（满即丢，见 onEvent）。
	watchDirCandBuffer = 1024
)

// WatchOpts 监听选项。零值 = 默认上限；测试用它注入小上限来验证降级路径。
type WatchOpts struct {
	// MaxDirs 监听目录数上限，0 = defaultWatchMaxDirs。
	MaxDirs int
	// MaxEvents 单 run 事件上限，0 = defaultWatchMaxEvents。
	MaxEvents int
}

// ChangeWatch 工作区变更监听器。所有导出方法对 nil 接收者安全 —— 调用方不需要
// 因为「创建失败」而到处判空（降级路径越短，越不容易在某条 return 上漏掉）。
type ChangeWatch struct {
	root      string
	w         *fsnotify.Watcher
	maxDirs   int
	maxEvents int

	mu       sync.Mutex
	dirty    map[string]bool
	events   int
	dirs     int
	dropped  bool
	degraded bool
	closed   bool

	dirCand chan string
	done    chan struct{}
	wg      sync.WaitGroup
}

// NewChangeWatch 创建监听器。
//
// **失败不返回错误**：fsnotify 不可用（容器里的 inotify 额度、受限沙箱、只读 fs）
// 是**预期**情形，此时返回一个 Degraded 的可用对象，收尾走纯快照模式（R22）。
// error 保留在签名里是为了将来「根路径非法」这类调用方必须知道的硬错误 —— 现在
// 一律按降级处理（root 为空/不存在也只是纯快照，不会让 run 失败）。
func NewChangeWatch(root string, opts WatchOpts) (*ChangeWatch, error) {
	cw := &ChangeWatch{
		root:      root,
		maxDirs:   opts.MaxDirs,
		maxEvents: opts.MaxEvents,
		dirty:     make(map[string]bool, 8),
		dirCand:   make(chan string, watchDirCandBuffer),
		done:      make(chan struct{}),
	}
	if cw.maxDirs <= 0 {
		cw.maxDirs = defaultWatchMaxDirs
	}
	if cw.maxEvents <= 0 {
		cw.maxEvents = defaultWatchMaxEvents
	}
	if strings.TrimSpace(root) == "" {
		cw.degraded = true // 未注入工作区（SDK 独立使用）：纯快照也不会漏，因为没东西可看
		return cw, nil
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		cw.degraded = true
		return cw, nil
	}
	if fi, serr := os.Stat(abs); serr != nil || !fi.IsDir() {
		cw.degraded = true
		return cw, nil
	}
	cw.root = abs

	w, werr := fsnotify.NewWatcher()
	if werr != nil {
		cw.degraded = true
		return cw, nil
	}
	cw.w = w

	// 初始递归挂载：跳过与快照同一张忽略表（两处若用不同表，watcher 会把
	// node_modules 标脏，收尾就去扫一棵没人关心的树）。
	// 返回值不必再看：addTree 自己会把「有目录没挂上」落到 degraded 上（唯一口子，
	// 免得将来又多一个「拿到 false 却什么都不做」的调用点）。
	cw.addTree(abs)
	cw.wg.Add(2)
	go cw.loop()
	go cw.dirWorker()
	return cw, nil
}

// addTree 递归挂载 dir 及其子目录（跳过忽略表）。返回 false = 监听不完整。
//
// **任何一处挂不上都直接置 degraded**，不指望调用方看返回值（`watchNewDir` 里那处
// 就曾经把返回值丢了）：漏挂一个目录 = 那片子树**不产生任何事件**，于是它既不会进
// 脏目录表，收尾那次「只扫脏目录」也永远扫不到 —— 静默的长期漏检比多扫一遍树贵得多。
// 返回值留着只作旁证（日志/测试）。
func (cw *ChangeWatch) addTree(dir string) bool { return cw.addTreeWalk(dir, filepath.WalkDir) }

// addTreeWalk 同 addTree，遍历函数可注入。
//
// 为什么要留这个注入点：WalkDir 的「Lstat 成功、ReadDir 失败」错误分支在生产里只出现在
// 竞态窗口（权限不够时 watchDir 的 Add 往往先失败、已经置过降级），用真实目录造不出来；
// 而它一旦判断错了就是静默漏检。可测性是这条分支能不能守住的前提。
func (cw *ChangeWatch) addTreeWalk(dir string, walk func(string, fs.WalkDirFunc) error) bool {
	skipDirs := snapshotSkipDirNames()
	incomplete := false
	err := walk(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// 读不到（权限/被删/IO 错误）= 这棵子树挂不上 watch。以前这里对子目录
			// 直接 return nil（静默跳过），等于把「监听不完整」伪装成「一切正常」。
			incomplete = true
			if p == dir {
				return fs.SkipAll // 连起点都读不了：不用再往下走
			}
			return nil // 继续挂兄弟目录：局部失败不该让整轮退化成纯快照
		}
		if !d.IsDir() {
			return nil
		}
		if p != dir && skipDirs[strings.ToLower(d.Name())] {
			return fs.SkipDir
		}
		if !cw.watchDir(p) {
			incomplete = true
			return fs.SkipAll // 目录数到顶 / 已关闭：停止递归（§8.3.5），收尾全树兜底
		}
		return nil
	})
	if err != nil {
		incomplete = true
	}
	if incomplete {
		cw.markDegraded()
	}
	return !incomplete
}

// markDegraded 置降级（幂等）。**关闭之后不再置**：`Degraded()` 是收尾定稿时
// 「要不要全树 rescan」的唯一判据，而 Close 之后 watchDir 必然一个目录都挂不上 ——
// 把「已经关了」当成「监听不完整」，等于每个正常结束的 run 都白白全树扫一遍。
func (cw *ChangeWatch) markDegraded() {
	cw.mu.Lock()
	if !cw.closed {
		cw.degraded = true
	}
	cw.mu.Unlock()
}

// watchDir 挂一个目录；返回 false = 这个目录没挂上（目录数到顶或已关闭）。
// 降级就地置（Add 失败 / 到顶），因为「已关闭」与「挂不上」必须区分：前者不算
// 监听不完整（见 markDegraded）。
func (cw *ChangeWatch) watchDir(dir string) bool {
	cw.mu.Lock()
	if cw.closed {
		cw.mu.Unlock()
		return false
	}
	if cw.dirs >= cw.maxDirs {
		cw.degraded = true
		cw.mu.Unlock()
		return false
	}
	cw.mu.Unlock()

	if err := cw.w.Add(dir); err != nil {
		cw.mu.Lock()
		cw.degraded = true // 单目录挂不上 ⇒ 那一棵的变更看不见 ⇒ 收尾必须全树
		cw.mu.Unlock()
		return true // 继续挂别的目录：局部失败不该让整轮退化成纯快照
	}
	cw.mu.Lock()
	cw.dirs++
	cw.mu.Unlock()
	return true
}

// loop 消费 fsnotify 事件。任何一次 Events 通道关闭都视为结束（Close 的副作用）。
func (cw *ChangeWatch) loop() {
	defer cw.wg.Done()
	for {
		select {
		case <-cw.done:
			return
		case ev, ok := <-cw.w.Events:
			if !ok {
				return
			}
			cw.onEvent(ev)
		case _, ok := <-cw.w.Errors:
			if !ok {
				return
			}
			// 内核队列溢出（inotify 满 / FSEvents 丢事件）：这条通道没有任何
			// 「补齐」手段，唯一正确反应是承认监听不可信 → 收尾全树快照。
			cw.mu.Lock()
			cw.degraded = true
			cw.mu.Unlock()
		}
	}
}

// onEvent 事件回调：**只做字符串运算与 map 写入**。
// 这里出现 os.Stat / os.Open / 读文件 = 把热路径变成 IO 路径（见文件头注释）；
// 「是不是目录」由 dirWorker 在独立 goroutine 里 stat，回调只投递候选。
func (cw *ChangeWatch) onEvent(ev fsnotify.Event) {
	dir := cw.relDir(ev.Name)

	cw.mu.Lock()
	cw.events++
	if cw.events > cw.maxEvents {
		cw.dropped = true
	}
	// dropped 之后仍然记脏目录：这正是 §8.3.5 的要求（丢弃事件计数，保留「哪里脏」），
	// 也是「事件溢出后仍能全树 rescan」之所以靠谱的前提。
	if dir != "" {
		if len(cw.dirty) >= maxWatchDirtyDirs {
			cw.dirty = map[string]bool{".": true} // 脏到无法枚举 ⇒ 用全树一个条目表达
		} else {
			cw.dirty[dir] = true
		}
	}
	dropped := cw.dropped
	closed := cw.closed
	cw.mu.Unlock()

	if closed || dropped {
		return // dropped 后不再扩挂目录（成本控制）：收尾本来就会全树扫
	}
	// 新建/改名可能带来**新目录**，它下面的文件不在任何已挂 watch 里。是否目录
	// 由 worker 判定；队列满就丢 —— 丢掉的目录没有 watch，其变更只能靠全树兜底，
	// 而这里阻塞等待则是拿整个 watcher goroutine 换一个目录。
	if ev.Op&(fsnotify.Create|fsnotify.Rename) != 0 {
		select {
		case cw.dirCand <- ev.Name:
		default:
			// 队列满 = 这个（可能新建的）目录挂不上 watch，而**没有 watch 就没有事件**：
			// 它子树里的写入既不会进脏目录表，收尾那次「只扫脏目录」也永远扫不到 ——
			// 这是一条**静默**的长期漏检。所以丢弃必须等价于降级（收尾走全树 rescan，
			// R22），代价只是这一轮多扫一遍树（§6.3-1）。
			cw.markDegraded()
		}
	}
}

// dirWorker 新目录挂载 worker：唯一允许 stat 的地方（不在回调里做，见 onEvent）。
func (cw *ChangeWatch) dirWorker() {
	defer cw.wg.Done()
	for {
		select {
		case <-cw.done:
			return
		case p := <-cw.dirCand:
			cw.watchNewDir(p)
		}
	}
}

// watchNewDir 若 p 确实是目录则递归挂载。
// 这里 stat 一次是必要的：fsnotify 的事件不区分文件与目录，而 watchDir 一个普通
// 文件会失败（进而在到处都留一个 degraded）。放在 worker 里，热路径不受影响。
func (cw *ChangeWatch) watchNewDir(p string) {
	fi, err := os.Lstat(p)
	if err != nil || !fi.IsDir() {
		return // 竞态删除/普通文件：忽略（它不是目录，其变更已由父目录 watch 覆盖）
	}
	cw.mu.Lock()
	closed, dropped := cw.closed, cw.dropped
	cw.mu.Unlock()
	if closed || dropped {
		return
	}
	// 失败已在 addTree 内部置 degraded（含「子目录读不到」），这里不看返回值。
	cw.addTree(p)
}

// relDir 把绝对路径变成「工作区根相对 posix 的目录」；工作区外返回空串。
// 纯字符串运算 —— 不 EvalSymlinks、不 Clean 磁盘状态，就是为了能在回调里调。
func (cw *ChangeWatch) relDir(p string) string {
	sep := string(filepath.Separator)
	rel := ""
	switch {
	case p == cw.root:
		return "."
	case strings.HasPrefix(p, cw.root+sep):
		rel = p[len(cw.root)+1:]
	default:
		return ""
	}
	d := path.Dir(filepath.ToSlash(rel))
	if d == "" {
		d = "."
	}
	return d
}

// DirtyDirs 脏目录（工作区根相对 posix，已去重排序）。"." = 整棵树都脏。
// 返回的是副本：调用方（收尾 rescan）在自己的 goroutine 上用，不能与 watcher 共享 map。
func (cw *ChangeWatch) DirtyDirs() []string {
	if cw == nil {
		return nil
	}
	cw.mu.Lock()
	defer cw.mu.Unlock()
	if len(cw.dirty) == 0 {
		return nil
	}
	out := make([]string, 0, len(cw.dirty))
	for d := range cw.dirty {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// Dropped 事件数是否超过上限（收尾必须全树 rescan，R22）。
func (cw *ChangeWatch) Dropped() bool {
	if cw == nil {
		return false
	}
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return cw.dropped
}

// Degraded 监听是否不完整或根本起不来（纯快照模式；收尾同样全树 rescan）。
func (cw *ChangeWatch) Degraded() bool {
	if cw == nil {
		return true // nil = 没有监听器 = 只能靠快照
	}
	cw.mu.Lock()
	defer cw.mu.Unlock()
	return cw.degraded
}

// Close 停止监听。幂等且可重入：run 的 defer 与「定稿前先停事件」会各调一次。
func (cw *ChangeWatch) Close() error {
	if cw == nil {
		return nil
	}
	cw.mu.Lock()
	if cw.closed {
		cw.mu.Unlock()
		return nil
	}
	cw.closed = true
	cw.mu.Unlock()

	close(cw.done)
	var err error
	if cw.w != nil {
		err = cw.w.Close() // 关掉底层 watcher：Events/Errors 通道关闭 → loop/dirWorker 退出
	}
	cw.wg.Wait()
	return err
}
